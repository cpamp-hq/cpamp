package ingress

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	_ "time/tzdata"
	"unicode"
	"unicode/utf8"
)

const (
	QuotaEnforcementHard = "hard"

	QuotaDurabilityRuntimeLocal = "runtime_local"
	QuotaDurabilityCrashDurable = "crash_durable"

	QuotaScopeTypeKey  = "key"
	QuotaScopeTypePool = "pool"

	QuotaWindowKindFixed       = "fixed"
	QuotaWindowKindRolling     = "rolling"
	QuotaWindowKindLifetime    = "lifetime"
	QuotaWindowKindFirstUse    = "first_use"
	MaxRequestQuotaRules       = 16
	MaxHardRollingRequestLimit = int64(10_000)
	MaxQuotaWindowDurationMs   = int64(366 * 24 * time.Hour / time.Millisecond)
	MaxQuotaCalendarMonths     = 12

	runtimeQuotaShards = 64
)

// ErrQuotaWindowUnresolvable is returned when a quota window cannot be resolved
// at a given reference timestamp.
var ErrQuotaWindowUnresolvable = errors.New("quota window unresolvable")

// QuotaWindowSpec describes a fixed or rolling request quota window.
type QuotaWindowSpec struct {
	Kind           string `json:"kind"`
	DurationMs     int64  `json:"durationMs,omitempty"`
	CalendarMonths int64  `json:"calendarMonths,omitempty"`
	AnchorMs       int64  `json:"anchorMs,omitempty"`
	Timezone       string `json:"timezone,omitempty"`
}

// KeyRequestQuotaRule defines one hard request quota rule for a client API key.
type KeyRequestQuotaRule struct {
	RuleID           string          `json:"ruleId"`
	Enforcement      string          `json:"enforcement"`
	Durability       string          `json:"durability"`
	Limit            int64           `json:"limit"`
	ModelSelector    string          `json:"modelSelector,omitempty"`
	FirstUseAnchorMs int64           `json:"firstUseAnchorMs,omitempty"`
	Window           QuotaWindowSpec `json:"window"`
}

// KeyRequestQuotaSpec defines the set of hard request quota rules bound to a key.
type KeyRequestQuotaSpec struct {
	PolicyID       string                `json:"policyId"`
	PolicyRevision int64                 `json:"policyRevision"`
	Rules          []KeyRequestQuotaRule `json:"rules"`
}

// ResolvedQuotaWindow represents the half-open window [StartMs, EndMs).
type ResolvedQuotaWindow struct {
	StartMs int64
	EndMs   int64
}

type compiledQuotaRule struct {
	rule       KeyRequestQuotaRule
	location   *time.Location
	windowHash uint64
}

type compiledRequestQuota struct {
	policyID        string
	policyRevision  int64
	rules           []compiledQuotaRule
	hasDurable      bool
	hasRuntimeLocal bool
	hasModelScoped  bool
}

func computeQuotaWindowHash(w QuotaWindowSpec) uint64 {
	var h uint64 = 14695981039346656037
	writeByte := func(b byte) {
		h ^= uint64(b)
		h *= 1099511628211
	}
	writeStr := func(s string) {
		for i := range len(s) {
			writeByte(s[i])
		}
		writeByte(0)
	}
	writeInt64 := func(v int64) {
		u := uint64(v)
		for range 8 {
			writeByte(byte(u))
			u >>= 8
		}
	}
	writeStr(w.Kind)
	writeInt64(w.DurationMs)
	writeInt64(w.CalendarMonths)
	writeInt64(w.AnchorMs)
	writeStr(w.Timezone)
	if h == 0 {
		return 1
	}
	return h
}
func isValidRuleID(id string) bool {
	if len(id) != 32 {
		return false
	}
	for i := range len(id) {
		c := id[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func isValidPolicyIDField(id string) bool {
	if id == "" || !utf8.ValidString(id) {
		return false
	}
	for _, r := range id {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func validateQuotaWindow(w QuotaWindowSpec) (*time.Location, error) {
	switch w.Kind {
	case QuotaWindowKindRolling:
		if w.DurationMs <= 0 || w.DurationMs > MaxQuotaWindowDurationMs {
			return nil, fmt.Errorf("rolling window durationMs %d must be in (0, %d]", w.DurationMs, MaxQuotaWindowDurationMs)
		}
		if w.CalendarMonths != 0 {
			return nil, fmt.Errorf("rolling window calendarMonths must be 0, got %d", w.CalendarMonths)
		}
		if w.AnchorMs != 0 {
			return nil, fmt.Errorf("rolling window anchorMs must be 0, got %d", w.AnchorMs)
		}
		if w.Timezone != "" {
			return nil, fmt.Errorf("rolling window must not specify timezone %q", w.Timezone)
		}
		return nil, nil

	case QuotaWindowKindFixed:
		if w.AnchorMs <= 0 {
			return nil, fmt.Errorf("fixed window requires positive anchorMs, got %d", w.AnchorMs)
		}
		return validateDurationOrCalendarWindow("fixed", w)

	case QuotaWindowKindLifetime:
		if w.DurationMs != 0 || w.CalendarMonths != 0 || w.AnchorMs != 0 || w.Timezone != "" {
			return nil, errors.New("lifetime window must not specify durationMs, calendarMonths, anchorMs, or timezone")
		}
		return nil, nil

	case QuotaWindowKindFirstUse:
		if w.AnchorMs != 0 {
			return nil, fmt.Errorf("first_use window anchorMs must be 0, got %d", w.AnchorMs)
		}
		return validateDurationOrCalendarWindow("first_use", w)

	default:
		return nil, fmt.Errorf("unsupported quota window kind %q", w.Kind)
	}
}

func validateDurationOrCalendarWindow(kindLabel string, w QuotaWindowSpec) (*time.Location, error) {
	if w.DurationMs < 0 || w.CalendarMonths < 0 {
		return nil, fmt.Errorf("%s window durationMs and calendarMonths must not be negative", kindLabel)
	}
	hasDuration := w.DurationMs > 0
	hasCalendar := w.CalendarMonths > 0
	if hasDuration == hasCalendar {
		return nil, fmt.Errorf("%s window requires exactly one of durationMs > 0 or calendarMonths in [1, 12]", kindLabel)
	}
	if hasDuration {
		if w.DurationMs > MaxQuotaWindowDurationMs {
			return nil, fmt.Errorf("%s window durationMs %d exceeds maximum %d", kindLabel, w.DurationMs, MaxQuotaWindowDurationMs)
		}
		if w.Timezone != "" {
			if kindLabel == QuotaWindowKindFirstUse {
				return nil, fmt.Errorf("first_use duration window must not specify timezone %q", w.Timezone)
			}
			if w.Timezone == "Local" {
				return nil, fmt.Errorf("%s window timezone must be a valid IANA timezone, not Local", kindLabel)
			}
			if _, err := time.LoadLocation(w.Timezone); err != nil {
				return nil, fmt.Errorf("%s window invalid IANA timezone %q: %w", kindLabel, w.Timezone, err)
			}
		}
		return nil, nil
	}
	if w.CalendarMonths < 1 || w.CalendarMonths > MaxQuotaCalendarMonths {
		return nil, fmt.Errorf("%s window calendarMonths %d must be in [1, %d]", kindLabel, w.CalendarMonths, MaxQuotaCalendarMonths)
	}
	if w.Timezone == "" || w.Timezone == "Local" {
		return nil, fmt.Errorf("%s calendar window requires a valid IANA timezone, got %q", kindLabel, w.Timezone)
	}
	loc, err := time.LoadLocation(w.Timezone)
	if err != nil {
		return nil, fmt.Errorf("%s calendar window invalid IANA timezone %q: %w", kindLabel, w.Timezone, err)
	}
	return loc, nil
}

func validateAndCompileQuotaRuleList(scopeDesc string, raw []KeyRequestQuotaRule, allowEmpty bool) ([]KeyRequestQuotaRule, []compiledQuotaRule, bool, bool, error) {
	if !allowEmpty && len(raw) < 1 {
		return nil, nil, false, false, fmt.Errorf("%s rules count %d must be in [1, %d]", scopeDesc, len(raw), MaxRequestQuotaRules)
	}
	if len(raw) > MaxRequestQuotaRules {
		return nil, nil, false, false, fmt.Errorf("%s rules count %d exceeds maximum %d", scopeDesc, len(raw), MaxRequestQuotaRules)
	}
	if len(raw) == 0 {
		return nil, nil, false, false, nil
	}
	norm := make([]KeyRequestQuotaRule, len(raw))
	compiled := make([]compiledQuotaRule, len(raw))
	seenRuleIDs := make(map[string]struct{}, len(raw))
	hasDurable := false
	hasModelScoped := false
	for i, r := range raw {
		if !isValidRuleID(r.RuleID) {
			return nil, nil, false, false, fmt.Errorf("%s rule[%d] has invalid ruleId %q", scopeDesc, i, r.RuleID)
		}
		if _, dup := seenRuleIDs[r.RuleID]; dup {
			return nil, nil, false, false, fmt.Errorf("%s contains duplicate ruleId %q", scopeDesc, r.RuleID)
		}
		seenRuleIDs[r.RuleID] = struct{}{}

		if r.Enforcement != QuotaEnforcementHard {
			return nil, nil, false, false, fmt.Errorf("%s rule %q has unsupported enforcement %q", scopeDesc, r.RuleID, r.Enforcement)
		}
		switch r.Durability {
		case QuotaDurabilityRuntimeLocal:
		case QuotaDurabilityCrashDurable:
			hasDurable = true
		default:
			return nil, nil, false, false, fmt.Errorf("%s rule %q has invalid durability %q", scopeDesc, r.RuleID, r.Durability)
		}
		if r.Limit < 0 {
			return nil, nil, false, false, fmt.Errorf("%s rule %q has negative limit %d", scopeDesc, r.RuleID, r.Limit)
		}
		if r.Enforcement == QuotaEnforcementHard && r.Window.Kind == QuotaWindowKindRolling && r.Limit > MaxHardRollingRequestLimit {
			return nil, nil, false, false, fmt.Errorf(
				"%s rule %q rolling hard limit %d exceeds maximum %d",
				scopeDesc, r.RuleID, r.Limit, MaxHardRollingRequestLimit,
			)
		}
		if strings.TrimSpace(r.ModelSelector) != "" {
			canon, err := CanonicalizeRequestedModel(r.ModelSelector)
			if err != nil {
				return nil, nil, false, false, fmt.Errorf("%s rule %q modelSelector %q: %w", scopeDesc, r.RuleID, r.ModelSelector, err)
			}
			r.ModelSelector = canon
			hasModelScoped = true
		} else {
			r.ModelSelector = ""
		}
		if r.FirstUseAnchorMs < 0 {
			return nil, nil, false, false, fmt.Errorf("%s rule %q has negative firstUseAnchorMs %d", scopeDesc, r.RuleID, r.FirstUseAnchorMs)
		}
		if r.FirstUseAnchorMs != 0 && r.Window.Kind != QuotaWindowKindFirstUse {
			return nil, nil, false, false, fmt.Errorf("%s rule %q firstUseAnchorMs is only valid for first_use windows", scopeDesc, r.RuleID)
		}
		r.Window.Timezone = strings.TrimSpace(r.Window.Timezone)
		loc, err := validateQuotaWindow(r.Window)
		if err != nil {
			return nil, nil, false, false, fmt.Errorf("%s rule %q invalid window: %w", scopeDesc, r.RuleID, err)
		}
		norm[i] = r
		compiled[i] = compiledQuotaRule{
			rule:       r,
			location:   loc,
			windowHash: computeQuotaWindowHash(r.Window),
		}
	}
	return norm, compiled, hasDurable, hasModelScoped, nil
}

func validateAndCompileKeyRequestQuota(keyID string, raw *KeyRequestQuotaSpec) (*KeyRequestQuotaSpec, *compiledRequestQuota, error) {
	if raw == nil {
		return nil, nil, nil
	}
	policyID := strings.TrimSpace(raw.PolicyID)
	if !isValidPolicyIDField(policyID) {
		return nil, nil, fmt.Errorf("policy snapshot key %q requestQuota missing valid policyId", keyID)
	}
	if raw.PolicyRevision < 0 {
		return nil, nil, fmt.Errorf("policy snapshot key %q has negative requestQuota.policyRevision %d", keyID, raw.PolicyRevision)
	}
	normRules, compiledRules, hasDurable, hasModelScoped, err := validateAndCompileQuotaRuleList(
		fmt.Sprintf("policy snapshot key %q requestQuota", keyID),
		raw.Rules,
		false,
	)
	if err != nil {
		return nil, nil, err
	}
	spec := &KeyRequestQuotaSpec{
		PolicyID:       policyID,
		PolicyRevision: raw.PolicyRevision,
		Rules:          normRules,
	}
	hasRuntimeLocal := false
	for _, cr := range compiledRules {
		if cr.rule.Durability == QuotaDurabilityRuntimeLocal {
			hasRuntimeLocal = true
			break
		}
	}
	compiled := &compiledRequestQuota{
		policyID:        policyID,
		policyRevision:  raw.PolicyRevision,
		rules:           compiledRules,
		hasDurable:      hasDurable,
		hasRuntimeLocal: hasRuntimeLocal,
		hasModelScoped:  hasModelScoped,
	}
	return spec, compiled, nil
}

func cloneKeyRequestQuota(src *KeyRequestQuotaSpec) *KeyRequestQuotaSpec {
	if src == nil {
		return nil
	}
	cp := *src
	cp.Rules = slices.Clone(src.Rules)
	return &cp
}

// ResolveQuotaWindow resolves the half-open window [StartMs, EndMs) containing
// referenceMs with semantics identical to Manager's resourcepolicy.ResolveWindow.
func ResolveQuotaWindow(spec QuotaWindowSpec, referenceMs int64) (ResolvedQuotaWindow, error) {
	loc, err := validateQuotaWindow(spec)
	if err != nil {
		return ResolvedQuotaWindow{}, ErrQuotaWindowUnresolvable
	}
	if spec.Kind == QuotaWindowKindFirstUse {
		win, _, err := resolveFirstUseQuotaWindow(spec, loc, referenceMs, referenceMs)
		return win, err
	}
	return resolveQuotaWindowWithLoc(spec, loc, referenceMs)
}

func resolveFirstUseQuotaWindow(spec QuotaWindowSpec, loc *time.Location, anchorMs, referenceMs int64) (ResolvedQuotaWindow, int64, error) {
	if referenceMs <= 0 {
		return ResolvedQuotaWindow{}, 0, ErrQuotaWindowUnresolvable
	}
	effectiveAnchor := anchorMs
	if effectiveAnchor <= 0 {
		effectiveAnchor = referenceMs
	}
	fixedSpec := QuotaWindowSpec{
		Kind:           QuotaWindowKindFixed,
		DurationMs:     spec.DurationMs,
		CalendarMonths: spec.CalendarMonths,
		AnchorMs:       effectiveAnchor,
		Timezone:       spec.Timezone,
	}
	win, err := resolveQuotaWindowWithLoc(fixedSpec, loc, referenceMs)
	if err != nil {
		return ResolvedQuotaWindow{}, 0, err
	}
	return win, effectiveAnchor, nil
}

func resolveQuotaWindowWithLoc(spec QuotaWindowSpec, loc *time.Location, referenceMs int64) (ResolvedQuotaWindow, error) {
	if referenceMs <= 0 {
		return ResolvedQuotaWindow{}, ErrQuotaWindowUnresolvable
	}
	if spec.Kind == QuotaWindowKindLifetime {
		return ResolvedQuotaWindow{StartMs: 0, EndMs: math.MaxInt64}, nil
	}
	var start, end int64
	switch {
	case spec.Kind == QuotaWindowKindRolling:
		if referenceMs == math.MaxInt64 {
			return ResolvedQuotaWindow{}, ErrQuotaWindowUnresolvable
		}
		end = referenceMs + 1
		if spec.DurationMs >= end {
			return ResolvedQuotaWindow{}, ErrQuotaWindowUnresolvable
		}
		start = end - spec.DurationMs
	case spec.DurationMs > 0:
		duration, anchor := spec.DurationMs, spec.AnchorMs
		if referenceMs < anchor {
			difference := uint64(anchor) - uint64(referenceMs)
			cycles := (difference + uint64(duration) - 1) / uint64(duration)
			if cycles > uint64(math.MaxInt64)/uint64(duration) {
				return ResolvedQuotaWindow{}, ErrQuotaWindowUnresolvable
			}
			start = anchor - int64(cycles*uint64(duration))
		} else {
			cycles := (referenceMs - anchor) / duration
			if cycles > (math.MaxInt64-anchor)/duration {
				return ResolvedQuotaWindow{}, ErrQuotaWindowUnresolvable
			}
			start = anchor + cycles*duration
		}
		if start > math.MaxInt64-duration {
			return ResolvedQuotaWindow{}, ErrQuotaWindowUnresolvable
		}
		end = start + duration
	default:
		return resolveCalendarQuotaWindow(spec, loc, referenceMs)
	}
	if start <= 0 || end <= start {
		return ResolvedQuotaWindow{}, ErrQuotaWindowUnresolvable
	}
	return ResolvedQuotaWindow{StartMs: start, EndMs: end}, nil
}

func resolveCalendarQuotaWindow(spec QuotaWindowSpec, loc *time.Location, referenceMs int64) (ResolvedQuotaWindow, error) {
	if loc == nil {
		var err error
		loc, err = time.LoadLocation(spec.Timezone)
		if err != nil {
			return ResolvedQuotaWindow{}, ErrQuotaWindowUnresolvable
		}
	}
	anchor := time.UnixMilli(spec.AnchorMs).In(loc)
	reference := time.UnixMilli(referenceMs).In(loc)
	anchorMonth := int64(anchor.Year())*12 + int64(anchor.Month()) - 1
	referenceMonth := int64(reference.Year())*12 + int64(reference.Month()) - 1
	months := spec.CalendarMonths
	cycle := quotaFloorDiv(referenceMonth-anchorMonth, months)
	boundary := func(index int64) (int64, bool) {
		if index > 0 && index > math.MaxInt64/months || index < 0 && index < math.MinInt64/months {
			return 0, false
		}
		offset := index * months
		if offset > 0 && anchorMonth > math.MaxInt64-offset || offset < 0 && anchorMonth < math.MinInt64-offset {
			return 0, false
		}
		monthIndex := anchorMonth + offset
		year := quotaFloorDiv(monthIndex, 12)
		if year > math.MaxInt32 || year < math.MinInt32 {
			return 0, false
		}
		month := time.Month(monthIndex - year*12 + 1)
		day := anchor.Day()
		last := time.Date(int(year), month+1, 0, 12, 0, 0, 0, loc).Day()
		if day > last {
			day = last
		}
		date := time.Date(int(year), month, day, anchor.Hour(), anchor.Minute(), anchor.Second(), anchor.Nanosecond(), loc)
		ms := date.UnixMilli()
		if ms <= 0 || !time.UnixMilli(ms).Equal(date) {
			return 0, false
		}
		return ms, true
	}
	// Month arithmetic narrows the answer to one cycle; DST and day clamping
	// may move a boundary across the reference within that cycle.
	for range 3 {
		start, ok := boundary(cycle)
		if !ok || cycle == math.MaxInt64 {
			return ResolvedQuotaWindow{}, ErrQuotaWindowUnresolvable
		}
		end, ok := boundary(cycle + 1)
		if !ok || end <= start {
			return ResolvedQuotaWindow{}, ErrQuotaWindowUnresolvable
		}
		if referenceMs < start {
			cycle--
			continue
		}
		if referenceMs >= end {
			cycle++
			continue
		}
		return ResolvedQuotaWindow{StartMs: start, EndMs: end}, nil
	}
	return ResolvedQuotaWindow{}, ErrQuotaWindowUnresolvable
}

func quotaFloorDiv(a, b int64) int64 {
	q, r := a/b, a%b
	if r < 0 {
		q--
	}
	return q
}

func quotaRetryAfterSecondsFixed(windowEndMs, nowMs int64) int {
	waitMs := windowEndMs - nowMs
	if waitMs <= 0 {
		return 1
	}
	secs := (waitMs + 999) / 1000
	if secs < 1 {
		return 1
	}
	if secs > math.MaxInt32 {
		return math.MaxInt32
	}
	return int(secs)
}

func quotaRetryAfterSecondsRolling(timestamps []int64, limit, durationMs, nowMs int64) int {
	if limit <= 0 {
		secs := (durationMs + 999) / 1000
		if secs < 1 {
			return 1
		}
		if secs > math.MaxInt32 {
			return math.MaxInt32
		}
		return int(secs)
	}
	if int64(len(timestamps)) < limit {
		return 1
	}
	// Release happens when the oldest timestamp whose expiration lowers used
	// strictly below limit falls out of [now - durationMs + 1, now + 1).
	releaseIdx := len(timestamps) - int(limit)
	if releaseIdx < 0 {
		releaseIdx = 0
	}
	releaseAtMs := timestamps[releaseIdx] + durationMs
	waitMs := releaseAtMs - nowMs
	if waitMs <= 0 {
		return 1
	}
	secs := (waitMs + 999) / 1000
	if secs < 1 {
		return 1
	}
	if secs > math.MaxInt32 {
		return math.MaxInt32
	}
	return int(secs)
}

func pruneRollingTimestampsInPlace(ts []int64, windowStartMs int64) []int64 {
	if len(ts) == 0 {
		return nil
	}
	firstActive := 0
	for firstActive < len(ts) && ts[firstActive] < windowStartMs {
		firstActive++
	}
	if firstActive == 0 {
		return ts
	}
	remaining := len(ts) - firstActive
	if remaining == 0 {
		return nil
	}
	copy(ts, ts[firstActive:])
	ts = ts[:remaining]
	// Reclaim backing memory if slice shrank drastically.
	if cap(ts) > 64 && remaining*4 < cap(ts) {
		shrunk := make([]int64, remaining)
		copy(shrunk, ts)
		return shrunk
	}
	return ts
}

func filterRollingTimestampsCopy(ts []int64, windowStartMs int64) []int64 {
	if len(ts) == 0 {
		return nil
	}
	firstActive := 0
	for firstActive < len(ts) && ts[firstActive] < windowStartMs {
		firstActive++
	}
	if firstActive >= len(ts) {
		return nil
	}
	out := make([]int64, len(ts)-firstActive)
	copy(out, ts[firstActive:])
	return out
}

type quotaCounterKey struct {
	scopeType string
	scopeID   string
	policyID  string
	ruleID    string
}

type runtimeQuotaCounter struct {
	kind             string
	windowStartMs    int64
	windowEndMs      int64
	count            int64
	timestamps       []int64
	firstUseAnchorMs int64
	windowHash       uint64
}

type runtimeQuotaShard struct {
	mu      sync.Mutex
	entries map[quotaCounterKey]*runtimeQuotaCounter
}

type runtimeQuotaTracker struct {
	shards [runtimeQuotaShards]runtimeQuotaShard
}

func newRuntimeQuotaTracker() *runtimeQuotaTracker {
	t := &runtimeQuotaTracker{}
	for i := range t.shards {
		t.shards[i].entries = make(map[quotaCounterKey]*runtimeQuotaCounter)
	}
	return t
}

func shardIdxForScope(scopeType, scopeID string) int {
	var h uint32 = 2166136261
	for i := range len(scopeType) {
		h ^= uint32(scopeType[i])
		h *= 16777619
	}
	h ^= uint32(':')
	h *= 16777619
	for i := range len(scopeID) {
		h ^= uint32(scopeID[i])
		h *= 16777619
	}
	return int(h & (runtimeQuotaShards - 1))
}

func (t *runtimeQuotaTracker) shardForScope(scopeType, scopeID string) *runtimeQuotaShard {
	return &t.shards[shardIdxForScope(scopeType, scopeID)]
}

func (t *runtimeQuotaTracker) resetAll() {
	if t == nil {
		return
	}
	for i := range t.shards {
		shard := &t.shards[i]
		shard.mu.Lock()
		clear(shard.entries)
		shard.mu.Unlock()
	}
}

type durableRetainIndex struct {
	liveKeyIDs         map[string]struct{}
	livePolicyRuleKeys map[string]struct{}
	livePoolRuleKeys   map[string]struct{}
}

func (r *durableRetainIndex) shouldRetain(ck quotaCounterKey) bool {
	if r == nil {
		return true
	}
	scopeType := ck.scopeType
	if scopeType == "" {
		scopeType = QuotaScopeTypeKey
	}
	if scopeType == QuotaScopeTypePool {
		_, ok := r.livePoolRuleKeys[ck.scopeID+":"+ck.ruleID]
		return ok
	}
	if _, ok := r.liveKeyIDs[ck.scopeID]; !ok {
		return false
	}
	_, ok := r.livePolicyRuleKeys[ck.policyID+":"+ck.ruleID]
	return ok
}

func (t *runtimeQuotaTracker) pruneKeys(
	keepRuntime map[quotaCounterKey]uint64,
	keepDurable map[quotaCounterKey]uint64,
	retain *durableRetainIndex,
) {
	if t == nil {
		return
	}
	for i := range t.shards {
		shard := &t.shards[i]
		shard.mu.Lock()
		if retain == nil {
			for k, st := range shard.entries {
				if st == nil {
					delete(shard.entries, k)
					continue
				}
				if wantHash, activeRuntime := keepRuntime[k]; activeRuntime {
					if st.windowHash != 0 && wantHash != 0 && st.windowHash != wantHash {
						delete(shard.entries, k)
					}
					continue
				}
				if _, activeDurable := keepDurable[k]; activeDurable {
					delete(shard.entries, k)
					continue
				}
				if st.kind == QuotaWindowKindLifetime || st.kind == QuotaWindowKindFirstUse {
					continue
				}
				delete(shard.entries, k)
			}
		} else {
			for k, st := range shard.entries {
				if st == nil {
					delete(shard.entries, k)
					continue
				}
				if wantHash, activeRuntime := keepRuntime[k]; activeRuntime {
					if st.windowHash != 0 && wantHash != 0 && st.windowHash != wantHash {
						delete(shard.entries, k)
					}
					continue
				}
				if _, activeDurable := keepDurable[k]; activeDurable {
					delete(shard.entries, k)
					continue
				}
				if !retain.shouldRetain(k) {
					delete(shard.entries, k)
				}
			}
		}
		shard.mu.Unlock()
	}
}

type quotaRulePlan struct {
	counterKey     quotaCounterKey
	poolID         string
	policyRevision int64
	compiled       compiledQuotaRule
	window         ResolvedQuotaWindow
	evalNowMs      int64
	firstUseAnchor int64
	used           int64
	shardIdx       int
}
type quotaViolation struct {
	poolID         string
	ruleID         string
	policyRevision int64
	durability     string
	limit          int64
	used           int64
	windowStartMs  int64
	windowEndMs    int64
	retryAfter     int
	requestedModel string
}

func sameQuotaWindowSpec(stKind string, stWindowHash uint64, cr compiledQuotaRule) bool {
	if stKind != "" && stKind != cr.rule.Window.Kind {
		return false
	}
	return stWindowHash == 0 || cr.windowHash == 0 || stWindowHash == cr.windowHash
}

func clampFixedHighWaterWindow(
	stWindowStartMs, stWindowEndMs, firstUseAnchorMs int64,
	cr compiledQuotaRule,
	window ResolvedQuotaWindow,
	nowMs int64,
) (ResolvedQuotaWindow, int64) {
	if stWindowStartMs > 0 && nowMs < stWindowEndMs && window.StartMs < stWindowStartMs {
		evalNowMs := max(nowMs, stWindowStartMs)
		if stWindowEndMs > stWindowStartMs && evalNowMs < stWindowEndMs {
			return ResolvedQuotaWindow{StartMs: stWindowStartMs, EndMs: stWindowEndMs}, evalNowMs
		}
		if cr.rule.Window.Kind == QuotaWindowKindFirstUse {
			if reWin, _, err := resolveFirstUseQuotaWindow(cr.rule.Window, cr.location, firstUseAnchorMs, evalNowMs); err == nil && reWin.StartMs >= stWindowStartMs {
				return reWin, evalNowMs
			}
		} else {
			if reWin, err := resolveQuotaWindowWithLoc(cr.rule.Window, cr.location, evalNowMs); err == nil && reWin.StartMs >= stWindowStartMs {
				return reWin, evalNowMs
			}
		}
		if stWindowEndMs > stWindowStartMs {
			return ResolvedQuotaWindow{StartMs: stWindowStartMs, EndMs: stWindowEndMs}, evalNowMs
		}
		return window, evalNowMs
	}
	return window, nowMs
}

func clampRollingHighWater(
	timestamps []int64,
	cr compiledQuotaRule,
	window ResolvedQuotaWindow,
	nowMs int64,
) (ResolvedQuotaWindow, int64) {
	if n := len(timestamps); n > 0 && nowMs < timestamps[n-1] {
		evalNowMs := timestamps[n-1]
		if reWin, err := resolveQuotaWindowWithLoc(cr.rule.Window, cr.location, evalNowMs); err == nil {
			return reWin, evalNowMs
		}
		return window, evalNowMs
	}
	return window, nowMs
}

// evaluateRuntimeRuleLocked inspects one runtime_local rule under shard.mu without mutating state.
func evaluateRuntimeRuleLocked(
	shard *runtimeQuotaShard,
	ck quotaCounterKey,
	cr compiledQuotaRule,
	window ResolvedQuotaWindow,
	evalNowMs int64,
	policyRevision int64,
	poolID string,
) (used int64, violation *quotaViolation) {
	st := shard.entries[ck]
	switch cr.rule.Window.Kind {
	case QuotaWindowKindRolling:
		var active []int64
		if st != nil && sameQuotaWindowSpec(st.kind, st.windowHash, cr) {
			window, evalNowMs = clampRollingHighWater(st.timestamps, cr, window, evalNowMs)
			active = activeRollingSlice(st.timestamps, window.StartMs)
		}
		used = int64(len(active))
		if used >= cr.rule.Limit {
			return used, &quotaViolation{
				poolID:         poolID,
				ruleID:         cr.rule.RuleID,
				policyRevision: policyRevision,
				durability:     cr.rule.Durability,
				limit:          cr.rule.Limit,
				used:           used,
				windowStartMs:  window.StartMs,
				windowEndMs:    window.EndMs,
				retryAfter:     quotaRetryAfterSecondsRolling(active, cr.rule.Limit, cr.rule.Window.DurationMs, evalNowMs),
				requestedModel: cr.rule.ModelSelector,
			}
		}
		return used, nil
	case QuotaWindowKindLifetime:
		if st != nil && sameQuotaWindowSpec(st.kind, st.windowHash, cr) {
			used = st.count
		}
		if used >= cr.rule.Limit {
			return used, &quotaViolation{
				poolID:         poolID,
				ruleID:         cr.rule.RuleID,
				policyRevision: policyRevision,
				durability:     cr.rule.Durability,
				limit:          cr.rule.Limit,
				used:           used,
				windowStartMs:  window.StartMs,
				windowEndMs:    window.EndMs,
				retryAfter:     0,
				requestedModel: cr.rule.ModelSelector,
			}
		}
		return used, nil
	case QuotaWindowKindFirstUse:
		if st != nil && sameQuotaWindowSpec(st.kind, st.windowHash, cr) {
			window, evalNowMs = clampFixedHighWaterWindow(st.windowStartMs, st.windowEndMs, st.firstUseAnchorMs, cr, window, evalNowMs)
			if st.windowStartMs == window.StartMs && st.windowEndMs == window.EndMs {
				used = st.count
			}
		}
		if used >= cr.rule.Limit {
			return used, &quotaViolation{
				poolID:         poolID,
				ruleID:         cr.rule.RuleID,
				policyRevision: policyRevision,
				durability:     cr.rule.Durability,
				limit:          cr.rule.Limit,
				used:           used,
				windowStartMs:  window.StartMs,
				windowEndMs:    window.EndMs,
				retryAfter:     quotaRetryAfterSecondsFixed(window.EndMs, evalNowMs),
				requestedModel: cr.rule.ModelSelector,
			}
		}
		return used, nil
	default:
		// Fixed / calendar window.
		if st != nil && sameQuotaWindowSpec(st.kind, st.windowHash, cr) {
			window, evalNowMs = clampFixedHighWaterWindow(st.windowStartMs, st.windowEndMs, 0, cr, window, evalNowMs)
			if st.windowStartMs == window.StartMs && st.windowEndMs == window.EndMs {
				used = st.count
			}
		}
		if used >= cr.rule.Limit {
			return used, &quotaViolation{
				poolID:         poolID,
				ruleID:         cr.rule.RuleID,
				policyRevision: policyRevision,
				durability:     cr.rule.Durability,
				limit:          cr.rule.Limit,
				used:           used,
				windowStartMs:  window.StartMs,
				windowEndMs:    window.EndMs,
				retryAfter:     quotaRetryAfterSecondsFixed(window.EndMs, evalNowMs),
				requestedModel: cr.rule.ModelSelector,
			}
		}
		return used, nil
	}
}

// commitRuntimePlansLocked increments all runtime_local plans under all needed shard locks.
func commitRuntimePlansLocked(tracker *runtimeQuotaTracker, plans []quotaRulePlan, nowMs int64) {
	for _, p := range plans {
		if p.compiled.rule.Durability != QuotaDurabilityRuntimeLocal {
			continue
		}
		shard := &tracker.shards[p.shardIdx]
		ck := p.counterKey
		prev := shard.entries[ck]
		sameSpec := prev != nil && sameQuotaWindowSpec(prev.kind, prev.windowHash, p.compiled)
		st := prev
		if st == nil {
			st = &runtimeQuotaCounter{}
			shard.entries[ck] = st
		}
		planNowMs := p.evalNowMs
		if planNowMs == 0 {
			planNowMs = nowMs
		}
		switch p.compiled.rule.Window.Kind {
		case QuotaWindowKindRolling:
			if sameSpec {
				win, effNowMs := clampRollingHighWater(st.timestamps, p.compiled, p.window, planNowMs)
				st.timestamps = pruneRollingTimestampsInPlace(st.timestamps, win.StartMs)
				st.timestamps = append(st.timestamps, effNowMs)
				if n := len(st.timestamps); n >= 2 && st.timestamps[n-1] < st.timestamps[n-2] {
					slices.Sort(st.timestamps)
				}
			} else {
				st.timestamps = []int64{planNowMs}
			}
			st.kind = QuotaWindowKindRolling
			st.windowHash = p.compiled.windowHash
			st.windowStartMs = 0
			st.windowEndMs = 0
			st.count = 0
			st.firstUseAnchorMs = 0
		case QuotaWindowKindLifetime:
			if sameSpec {
				st.count++
			} else {
				st.count = 1
			}
			st.kind = QuotaWindowKindLifetime
			st.windowHash = p.compiled.windowHash
			st.timestamps = nil
			st.windowStartMs = 0
			st.windowEndMs = 0
			st.firstUseAnchorMs = 0
		case QuotaWindowKindFirstUse:
			st.timestamps = nil
			anchor := p.firstUseAnchor
			win := p.window
			if sameSpec {
				if st.windowStartMs > 0 && st.firstUseAnchorMs > 0 {
					anchor = st.firstUseAnchorMs
				}
				win, _ = clampFixedHighWaterWindow(st.windowStartMs, st.windowEndMs, anchor, p.compiled, win, planNowMs)
				if st.windowStartMs == win.StartMs && st.windowEndMs == win.EndMs {
					st.count++
				} else {
					st.windowStartMs = win.StartMs
					st.windowEndMs = win.EndMs
					st.count = 1
				}
			} else {
				st.windowStartMs = win.StartMs
				st.windowEndMs = win.EndMs
				st.count = 1
			}
			st.firstUseAnchorMs = anchor
			st.kind = QuotaWindowKindFirstUse
			st.windowHash = p.compiled.windowHash
		default:
			st.timestamps = nil
			st.firstUseAnchorMs = 0
			win := p.window
			if sameSpec {
				win, _ = clampFixedHighWaterWindow(st.windowStartMs, st.windowEndMs, 0, p.compiled, win, planNowMs)
				if st.windowStartMs == win.StartMs && st.windowEndMs == win.EndMs {
					st.count++
				} else {
					st.windowStartMs = win.StartMs
					st.windowEndMs = win.EndMs
					st.count = 1
				}
			} else {
				st.windowStartMs = win.StartMs
				st.windowEndMs = win.EndMs
				st.count = 1
			}
			st.kind = QuotaWindowKindFixed
			st.windowHash = p.compiled.windowHash
		}
	}
}

func resolveRulePlanMonotonic(
	base quotaRulePlan,
	commitNowMs int64,
	hasExisting bool,
	stKind string,
	stWindowHash uint64,
	stStartMs int64,
	stEndMs int64,
	stFirstUseAnchorMs int64,
	stTimestamps []int64,
) (quotaRulePlan, error) {
	cr := base.compiled
	sameSpec := hasExisting && sameQuotaWindowSpec(stKind, stWindowHash, cr)
	evalNowMs := commitNowMs

	switch cr.rule.Window.Kind {
	case QuotaWindowKindRolling:
		if sameSpec && len(stTimestamps) > 0 {
			if highWaterMs := stTimestamps[len(stTimestamps)-1]; evalNowMs < highWaterMs {
				evalNowMs = highWaterMs
			}
		}
		win, err := resolveQuotaWindowWithLoc(cr.rule.Window, cr.location, evalNowMs)
		if err != nil {
			return quotaRulePlan{}, err
		}
		base.window = win
		base.evalNowMs = evalNowMs
		return base, nil
	case QuotaWindowKindLifetime:
		win, err := resolveQuotaWindowWithLoc(cr.rule.Window, cr.location, evalNowMs)
		if err != nil {
			return quotaRulePlan{}, err
		}
		base.window = win
		base.evalNowMs = evalNowMs
		return base, nil
	case QuotaWindowKindFirstUse:
		var anchor int64
		if sameSpec && stStartMs > 0 && stFirstUseAnchorMs > 0 {
			// Once an execution anchor is established under the same window spec,
			// keep it immutable across ordinary snapshot refreshes.
			anchor = stFirstUseAnchorMs
		} else if cr.rule.FirstUseAnchorMs > 0 {
			anchor = cr.rule.FirstUseAnchorMs
		}
		win, effectiveAnchor, err := resolveFirstUseQuotaWindow(cr.rule.Window, cr.location, anchor, evalNowMs)
		if err != nil {
			return quotaRulePlan{}, err
		}
		if sameSpec && commitNowMs < stEndMs && win.StartMs < stStartMs {
			win, evalNowMs = clampFixedHighWaterWindow(stStartMs, stEndMs, effectiveAnchor, cr, win, commitNowMs)
		}
		base.window = win
		base.evalNowMs = evalNowMs
		base.firstUseAnchor = effectiveAnchor
		return base, nil
	default:
		// Fixed / calendar window: resolve under lock and enforce strict monotonic
		// progression against any existing counter for the same window specification.
		win, err := resolveQuotaWindowWithLoc(cr.rule.Window, cr.location, evalNowMs)
		if err != nil {
			return quotaRulePlan{}, err
		}
		if sameSpec && commitNowMs < stEndMs && win.StartMs < stStartMs {
			win, evalNowMs = clampFixedHighWaterWindow(stStartMs, stEndMs, 0, cr, win, commitNowMs)
		}
		base.window = win
		base.evalNowMs = evalNowMs
		return base, nil
	}
}

func advanceAtomicMax(dst *atomic.Int64, candidate int64) int64 {
	for {
		cur := dst.Load()
		if candidate <= cur {
			return cur
		}
		if dst.CompareAndSwap(cur, candidate) {
			return candidate
		}
	}
}

func (s *PolicyStore) commitRateBucketsDecision(
	trafficParams jointTrafficParams,
	keyID string,
	keyDigest string,
	snapshotRevision int64,
) (committedRateTokens, *PolicyDecision, bool) {
	if s.limiter == nil {
		return committedRateTokens{}, nil, false
	}
	tok, res := s.limiter.commitRateBuckets(trafficParams)
	if res.staleRevision {
		return committedRateTokens{}, nil, true
	}
	if !res.allowed {
		return committedRateTokens{}, &PolicyDecision{
			Allowed:           false,
			StatusCode:        res.statusCode,
			ErrorCode:         res.errorCode,
			Message:           res.message,
			RuleID:            res.ruleID,
			PolicyRevision:    res.policyRevision,
			RetryAfterSeconds: res.retryAfterSeconds,
			RequestedModel:    res.requestedModel,
			KeyID:             keyID,
			KeyDigest:         keyDigest,
			Revision:          snapshotRevision,
		}, false
	}
	return tok, nil, false
}

func (s *PolicyStore) admitZeroHardPlans(
	compiled *compiledPolicySnapshot,
	ck *compiledKey,
	trafficParams jointTrafficParams,
) (denied *PolicyDecision, staleRevision bool, staleQuota bool) {
	keyID := ""
	keyDigest := ""
	if ck != nil {
		keyID = ck.entry.KeyID
		keyDigest = ck.entry.KeyDigest
	}
	snapshotRevision := compiled.snapshot.Revision
	firstHardPoolID, firstHardRuleID, firstHardPolicyRev := firstHardRuleMeta(ck)

	if hook := s.testBeforeQuotaLock; hook != nil {
		hook()
	}

	// Lock ordering invariant:
	//   quotaTransitionMu.RLock -> trafficLimiter locks.
	s.quotaTransitionMu.RLock()
	defer s.quotaTransitionMu.RUnlock()

	if hook := s.testInsideQuotaRLock; hook != nil {
		hook()
	}

	active := s.current.Load()
	if active == nil ||
		active.restoreEpoch != compiled.restoreEpoch ||
		active.installationID != compiled.installationID ||
		active.generation != compiled.generation {
		return &PolicyDecision{
			Allowed:        false,
			StatusCode:     http.StatusServiceUnavailable,
			ErrorCode:      "policy_generation_mismatch",
			Message:        "governance policy epoch or scope transitioned during admission",
			PoolID:         firstHardPoolID,
			RuleID:         firstHardRuleID,
			PolicyRevision: firstHardPolicyRev,
			KeyID:          keyID,
			KeyDigest:      keyDigest,
			Revision:       snapshotRevision,
		}, false, false
	}
	if active != compiled ||
		s.quotaStateVersion != compiled.stateVersion ||
		active.stateVersion != compiled.stateVersion ||
		active.snapshot.Revision != compiled.snapshot.Revision ||
		active.snapshot.PublicationVersion != compiled.snapshot.PublicationVersion {
		return nil, true, true
	}
	if s.hasRollbackFault() {
		dec := s.rollbackFaultDecision(keyID, keyDigest, snapshotRevision, ck)
		return &dec, false, false
	}
	if s.durableState != nil && s.durableState.hasPendingRevisionBarrier() {
		dec := s.pendingRevisionBarrierDecision(keyID, keyDigest, snapshotRevision, ck)
		return &dec, false, false
	}

	commitNow := s.now()
	expiryNowMs := compiled.effectiveExpiryNowMs(commitNow, s.monoClock)
	if expiryNowMs >= compiled.snapshot.ExpiresAtMs {
		return &PolicyDecision{
			Allowed:    false,
			StatusCode: http.StatusServiceUnavailable,
			ErrorCode:  "policy_snapshot_expired",
			Message:    "governance policy snapshot has expired",
			KeyID:      keyID,
			KeyDigest:  keyDigest,
			Revision:   snapshotRevision,
		}, false, false
	}
	if ck != nil && ck.entry.ExpiresAtMs > 0 && expiryNowMs >= ck.entry.ExpiresAtMs {
		return &PolicyDecision{
			Allowed:    false,
			StatusCode: http.StatusForbidden,
			ErrorCode:  "client_key_expired",
			Message:    "API key has expired",
			KeyID:      keyID,
			KeyDigest:  keyDigest,
			Revision:   snapshotRevision,
		}, false, false
	}
	trafficParams.now = commitNow

	tok, rateDenied, stale := s.commitRateBucketsDecision(trafficParams, keyID, keyDigest, snapshotRevision)
	if stale {
		return nil, true, false
	}
	if rateDenied != nil {
		return rateDenied, false, false
	}
	if activeAfter := s.current.Load(); activeAfter != compiled || s.quotaStateVersion != compiled.stateVersion {
		if s.limiter != nil {
			s.limiter.refundRateBuckets(tok, trafficParams.now)
		}
		return nil, true, true
	}
	return nil, false, false
}

func (s *PolicyStore) admitRequestQuota(
	r *http.Request,
	compiled *compiledPolicySnapshot,
	ck *compiledKey,
	canonicalModel string,
	isCatalogList bool,
	trafficParams jointTrafficParams,
) (denied *PolicyDecision, staleRevision bool, staleQuota bool) {
	if ck == nil || !ck.hasAnyHardQuota {
		return s.admitZeroHardPlans(compiled, ck, trafficParams)
	}
	keyID := ck.entry.KeyID
	keyDigest := ck.entry.KeyDigest
	snapshotRevision := compiled.snapshot.Revision

	firstHardPoolID, firstHardRuleID, firstHardPolicyRev := firstHardRuleMeta(ck)

	// Hard request quota rules do not support WebSocket upgrades because
	// multi-turn frames over a single hijacked connection cannot be metered per request.
	if isTrueWebSocketUpgrade(r) {
		return &PolicyDecision{
			Allowed:        false,
			StatusCode:     http.StatusForbidden,
			ErrorCode:      "governance_ws_unsupported_for_request_quota",
			Message:        "WebSocket upgrade is not supported for API keys with hard request quota rules",
			PoolID:         firstHardPoolID,
			RuleID:         firstHardRuleID,
			PolicyRevision: firstHardPolicyRev,
			KeyID:          keyID,
			KeyDigest:      keyDigest,
			Revision:       snapshotRevision,
		}, false, false
	}

	// Build filtered plans across personal rules + ALL attached pool rules.
	var plans []quotaRulePlan
	hasDurable := false
	var firstDurPoolID, firstDurRuleID string
	var firstDurPolicyRev int64

	appendRules := func(scopeType, scopeID, policyID string, policyRev int64, poolID string, rules []compiledQuotaRule) {
		for _, cr := range rules {
			if cr.rule.ModelSelector != "" {
				if isCatalogList {
					continue
				}
				if canonicalModel != cr.rule.ModelSelector {
					continue
				}
			}
			if cr.rule.Durability == QuotaDurabilityCrashDurable && !hasDurable {
				hasDurable = true
				firstDurPoolID = poolID
				firstDurRuleID = cr.rule.RuleID
				firstDurPolicyRev = policyRev
			}
			plans = append(plans, quotaRulePlan{
				counterKey: quotaCounterKey{
					scopeType: scopeType,
					scopeID:   scopeID,
					policyID:  policyID,
					ruleID:    cr.rule.RuleID,
				},
				poolID:         poolID,
				policyRevision: policyRev,
				compiled:       cr,
				shardIdx:       shardIdxForScope(scopeType, scopeID),
			})
		}
	}

	if ck.requestQuota != nil {
		appendRules(QuotaScopeTypeKey, keyID, ck.requestQuota.policyID, ck.requestQuota.policyRevision, "", ck.requestQuota.rules)
	}
	for _, pool := range ck.pools {
		if len(pool.requestQuota) > 0 {
			appendRules(QuotaScopeTypePool, pool.poolID, pool.poolID, pool.poolRevision, pool.poolID, pool.requestQuota)
		}
	}

	if len(plans) == 0 {
		return s.admitZeroHardPlans(compiled, ck, trafficParams)
	}

	// Fail closed immediately if a live rollback fault is latched or if any applicable rule
	// requires crash-durable state when no durable state directory is configured.
	if s.hasRollbackFault() {
		dec := s.rollbackFaultDecision(keyID, keyDigest, snapshotRevision, ck)
		return &dec, false, false
	}
	if hasDurable && s.durableState == nil {
		return &PolicyDecision{
			Allowed:        false,
			StatusCode:     http.StatusServiceUnavailable,
			ErrorCode:      "durable_quota_state_unavailable",
			Message:        "durable quota state directory is not configured",
			PoolID:         firstDurPoolID,
			RuleID:         firstDurRuleID,
			PolicyRevision: firstDurPolicyRev,
			KeyID:          keyID,
			KeyDigest:      keyDigest,
			Revision:       snapshotRevision,
		}, false, false
	}

	if hook := s.testBeforeQuotaLock; hook != nil {
		hook()
	}

	// Lock ordering invariant:
	//   quotaTransitionMu.RLock -> durableState.mu -> runtimeQuota.shards[sorted asc].mu -> trafficLimiter locks.
	s.quotaTransitionMu.RLock()
	defer s.quotaTransitionMu.RUnlock()

	if hook := s.testInsideQuotaRLock; hook != nil {
		hook()
	}

	active := s.current.Load()
	if active == nil ||
		active.restoreEpoch != compiled.restoreEpoch ||
		active.installationID != compiled.installationID ||
		active.generation != compiled.generation {
		return &PolicyDecision{
			Allowed:        false,
			StatusCode:     http.StatusServiceUnavailable,
			ErrorCode:      "policy_generation_mismatch",
			Message:        "governance policy epoch or scope transitioned during admission",
			PoolID:         firstHardPoolID,
			RuleID:         firstHardRuleID,
			PolicyRevision: firstHardPolicyRev,
			KeyID:          keyID,
			KeyDigest:      keyDigest,
			Revision:       snapshotRevision,
		}, false, false
	}
	if active != compiled ||
		s.quotaStateVersion != compiled.stateVersion ||
		active.stateVersion != compiled.stateVersion ||
		active.snapshot.Revision != compiled.snapshot.Revision ||
		active.snapshot.PublicationVersion != compiled.snapshot.PublicationVersion {
		return nil, true, true
	}

	if s.durableState != nil && s.durableState.hasPendingRevisionBarrier() {
		barrierPoolID, barrierRuleID, barrierPolicyRev := firstDurPoolID, firstDurRuleID, firstDurPolicyRev
		if barrierRuleID == "" {
			barrierPoolID, barrierRuleID, barrierPolicyRev = firstHardPoolID, firstHardRuleID, firstHardPolicyRev
		}
		return &PolicyDecision{
			Allowed:        false,
			StatusCode:     http.StatusServiceUnavailable,
			ErrorCode:      "durable_quota_state_unavailable",
			Message:        "durable quota state revision sync pending",
			PoolID:         barrierPoolID,
			RuleID:         barrierRuleID,
			PolicyRevision: barrierPolicyRev,
			KeyID:          keyID,
			KeyDigest:      keyDigest,
			Revision:       snapshotRevision,
		}, false, false
	}

	if s.hasRollbackFault() {
		dec := s.rollbackFaultDecision(keyID, keyDigest, snapshotRevision, ck)
		return &dec, false, false
	}
	if hasDurable {
		s.durableState.mu.Lock()
		defer s.durableState.mu.Unlock()
		if err := s.durableState.usableLocked(); err != nil {
			return &PolicyDecision{
				Allowed:        false,
				StatusCode:     http.StatusServiceUnavailable,
				ErrorCode:      "durable_quota_state_unavailable",
				Message:        "durable quota state is unavailable",
				PoolID:         firstDurPoolID,
				RuleID:         firstDurRuleID,
				PolicyRevision: firstDurPolicyRev,
				KeyID:          keyID,
				KeyDigest:      keyDigest,
				Revision:       snapshotRevision,
			}, false, false
		}
		if !s.durableState.matchesActiveSnapshotLocked(compiled.installationID, compiled.generation, compiled.restoreEpoch, snapshotRevision) {
			return &PolicyDecision{
				Allowed:        false,
				StatusCode:     http.StatusServiceUnavailable,
				ErrorCode:      "durable_quota_state_unavailable",
				Message:        "durable quota state revision, epoch, or scope mismatch",
				PoolID:         firstDurPoolID,
				RuleID:         firstDurRuleID,
				PolicyRevision: firstDurPolicyRev,
				KeyID:          keyID,
				KeyDigest:      keyDigest,
				Revision:       snapshotRevision,
			}, false, false
		}
	}

	// Collect distinct runtime shard indices in strictly ascending order to prevent deadlocks
	// when joint plans span key + multiple shared pools.
	shardIndices := make([]int, 0, len(plans))
	for _, p := range plans {
		if p.compiled.rule.Durability == QuotaDurabilityRuntimeLocal {
			shardIndices = append(shardIndices, p.shardIdx)
		}
	}
	if len(shardIndices) > 1 {
		slices.Sort(shardIndices)
		shardIndices = slices.Compact(shardIndices)
	}
	for _, idx := range shardIndices {
		s.runtimeQuota.shards[idx].mu.Lock()
	}
	defer func() {
		for i := len(shardIndices) - 1; i >= 0; i-- {
			s.runtimeQuota.shards[shardIndices[i]].mu.Unlock()
		}
	}()

	// Sample fresh timestamp strictly inside ALL quota locks so window boundaries and
	// rolling timestamps progress monotonically without stale pre-lock window overwrites.
	commitNow := s.now()
	rawNowMs := commitNow.UnixMilli()
	expiryNowMs := compiled.effectiveExpiryNowMs(commitNow, s.monoClock)
	if expiryNowMs >= compiled.snapshot.ExpiresAtMs {
		return &PolicyDecision{
			Allowed:    false,
			StatusCode: http.StatusServiceUnavailable,
			ErrorCode:  "policy_snapshot_expired",
			Message:    "governance policy snapshot has expired",
			KeyID:      keyID,
			KeyDigest:  keyDigest,
			Revision:   snapshotRevision,
		}, false, false
	}
	if ck != nil && ck.entry.ExpiresAtMs > 0 && expiryNowMs >= ck.entry.ExpiresAtMs {
		return &PolicyDecision{
			Allowed:    false,
			StatusCode: http.StatusForbidden,
			ErrorCode:  "client_key_expired",
			Message:    "API key has expired",
			KeyID:      keyID,
			KeyDigest:  keyDigest,
			Revision:   snapshotRevision,
		}, false, false
	}
	effectiveNowMs := advanceAtomicMax(&s.clockHighWaterMs, rawNowMs)
	if hasDurable {
		if s.durableState.clockHighWaterMs > effectiveNowMs {
			effectiveNowMs = advanceAtomicMax(&s.clockHighWaterMs, s.durableState.clockHighWaterMs)
		}
		if effectiveNowMs > s.durableState.clockHighWaterMs {
			s.durableState.clockHighWaterMs = effectiveNowMs
		}
	}
	trafficParams.now = commitNow

	// Phase 1: All-or-nothing evaluation across ALL personal + pool rules (runtime_local + crash_durable).
	// No counter or rate bucket is mutated until every rule has room.
	for i := range plans {
		base := plans[i]
		var (
			hasExisting      bool
			stKind           string
			stHash           uint64
			stStart          int64
			stEnd            int64
			stFirstUseAnchor int64
			stTS             []int64
		)
		if base.compiled.rule.Durability == QuotaDurabilityCrashDurable {
			if st := s.durableState.entries[base.counterKey]; st != nil {
				hasExisting = true
				stKind = st.kind
				stHash = st.windowHash
				stStart = st.windowStartMs
				stEnd = st.windowEndMs
				stFirstUseAnchor = st.firstUseAnchorMs
				stTS = st.timestamps
			}
		} else {
			shard := &s.runtimeQuota.shards[base.shardIdx]
			if st := shard.entries[base.counterKey]; st != nil {
				hasExisting = true
				stKind = st.kind
				stHash = st.windowHash
				stStart = st.windowStartMs
				stEnd = st.windowEndMs
				stFirstUseAnchor = st.firstUseAnchorMs
				stTS = st.timestamps
			}
		}
		plan, err := resolveRulePlanMonotonic(base, effectiveNowMs, hasExisting, stKind, stHash, stStart, stEnd, stFirstUseAnchor, stTS)
		if err != nil {
			return &PolicyDecision{
				Allowed:        false,
				StatusCode:     http.StatusServiceUnavailable,
				ErrorCode:      "quota_window_unresolvable",
				Message:        "unable to resolve request quota window",
				PoolID:         base.poolID,
				RuleID:         base.compiled.rule.RuleID,
				PolicyRevision: base.policyRevision,
				KeyID:          keyID,
				KeyDigest:      keyDigest,
				Revision:       snapshotRevision,
			}, false, false
		}
		plans[i] = plan
		p := &plans[i]
		var violation *quotaViolation
		if p.compiled.rule.Durability == QuotaDurabilityCrashDurable {
			p.used, violation = s.durableState.evaluateRuleLocked(p.counterKey, p.compiled, p.window, p.evalNowMs, p.policyRevision, p.poolID)
		} else {
			shard := &s.runtimeQuota.shards[p.shardIdx]
			p.used, violation = evaluateRuntimeRuleLocked(shard, p.counterKey, p.compiled, p.window, p.evalNowMs, p.policyRevision, p.poolID)
		}
		if violation != nil {
			s.rejectedQuota.Add(1)
			errCode := "quota_exceeded"
			msg := "request quota limit exceeded"
			if violation.poolID != "" {
				errCode = "shared_pool_quota_exceeded"
				msg = "shared pool request quota limit exceeded"
				s.rejectedSharedPoolQuota.Add(1)
			}
			limitVal := violation.limit
			usedVal := violation.used
			return &PolicyDecision{
				Allowed:           false,
				StatusCode:        http.StatusTooManyRequests,
				ErrorCode:         errCode,
				Message:           msg,
				PoolID:            violation.poolID,
				RuleID:            violation.ruleID,
				PolicyRevision:    violation.policyRevision,
				RetryAfterSeconds: violation.retryAfter,
				Durability:        violation.durability,
				QuotaLimit:        &limitVal,
				QuotaUsed:         &usedVal,
				WindowStartMs:     violation.windowStartMs,
				WindowEndMs:       violation.windowEndMs,
				RequestedModel:    violation.requestedModel,
				KeyID:             keyID,
				KeyDigest:         keyDigest,
				Revision:          snapshotRevision,
			}, false, false
		}
	}

	// Phase 2: Check and commit ALL RPM/RPS rate buckets (Global, Per-IP, Key, Per-Model)
	// only after ALL hard quota checks have passed so denied requests consume zero tokens.
	committedTok, rateDenied, stale := s.commitRateBucketsDecision(trafficParams, keyID, keyDigest, snapshotRevision)
	if stale {
		return nil, true, false
	}
	if rateDenied != nil {
		return rateDenied, false, false
	}
	if activeAfter := s.current.Load(); activeAfter != compiled || s.quotaStateVersion != compiled.stateVersion {
		if s.limiter != nil {
			s.limiter.refundRateBuckets(committedTok, trafficParams.now)
		}
		return nil, true, true
	}
	// Phase 3: Commit ALL crash_durable rules (personal + pools) in ONE atomic write,
	// refunding committed RPM/RPS tokens if pre-rename durable persistence fails.
	if hasDurable {
		if err := s.durableState.commitPlansLocked(plans, effectiveNowMs); err != nil {
			if !errors.Is(err, errDurablePostRenameSync) && s.limiter != nil {
				s.limiter.refundRateBuckets(committedTok, trafficParams.now)
			}
			errCode := "durable_quota_state_unavailable"
			errMsg := "failed to persist durable quota state"
			if errors.Is(err, errDurableQuotaCapacityExceeded) {
				errCode = "durable_quota_capacity_exceeded"
				errMsg = "durable quota state exceeds maximum capacity"
			}
			return &PolicyDecision{
				Allowed:        false,
				StatusCode:     http.StatusServiceUnavailable,
				ErrorCode:      errCode,
				Message:        errMsg,
				PoolID:         firstDurPoolID,
				RuleID:         firstDurRuleID,
				PolicyRevision: firstDurPolicyRev,
				KeyID:          keyID,
				KeyDigest:      keyDigest,
				Revision:       snapshotRevision,
			}, false, false
		}
	}

	// Phase 4: Commit ALL runtime_local rules (personal + pools) in memory.
	if len(shardIndices) > 0 {
		commitRuntimePlansLocked(s.runtimeQuota, plans, effectiveNowMs)
	}
	return nil, false, false
}

func firstHardRuleMeta(ck *compiledKey) (poolID, ruleID string, policyRev int64) {
	if ck == nil {
		return "", "", 0
	}
	if ck.requestQuota != nil && len(ck.requestQuota.rules) > 0 {
		return "", ck.requestQuota.rules[0].rule.RuleID, ck.requestQuota.policyRevision
	}
	for _, p := range ck.pools {
		if len(p.requestQuota) > 0 {
			return p.poolID, p.requestQuota[0].rule.RuleID, p.poolRevision
		}
	}
	return "", "", 0
}
