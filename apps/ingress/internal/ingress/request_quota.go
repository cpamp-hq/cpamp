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

	QuotaWindowKindFixed   = "fixed"
	QuotaWindowKindRolling = "rolling"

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
	RuleID      string          `json:"ruleId"`
	Enforcement string          `json:"enforcement"`
	Durability  string          `json:"durability"`
	Limit       int64           `json:"limit"`
	Window      QuotaWindowSpec `json:"window"`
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
		if w.DurationMs < 0 || w.CalendarMonths < 0 {
			return nil, errors.New("fixed window durationMs and calendarMonths must not be negative")
		}
		hasDuration := w.DurationMs > 0
		hasCalendar := w.CalendarMonths > 0
		if hasDuration == hasCalendar {
			return nil, errors.New("fixed window requires exactly one of durationMs > 0 or calendarMonths in [1, 12]")
		}
		if hasDuration {
			if w.DurationMs > MaxQuotaWindowDurationMs {
				return nil, fmt.Errorf("fixed window durationMs %d exceeds maximum %d", w.DurationMs, MaxQuotaWindowDurationMs)
			}
			if w.Timezone != "" {
				if w.Timezone == "Local" {
					return nil, errors.New("fixed window timezone must be a valid IANA timezone, not Local")
				}
				if _, err := time.LoadLocation(w.Timezone); err != nil {
					return nil, fmt.Errorf("fixed window invalid IANA timezone %q: %w", w.Timezone, err)
				}
			}
			return nil, nil
		}
		// Calendar months fixed window.
		if w.CalendarMonths < 1 || w.CalendarMonths > MaxQuotaCalendarMonths {
			return nil, fmt.Errorf("fixed window calendarMonths %d must be in [1, %d]", w.CalendarMonths, MaxQuotaCalendarMonths)
		}
		if w.Timezone == "" || w.Timezone == "Local" {
			return nil, fmt.Errorf("fixed calendar window requires a valid IANA timezone, got %q", w.Timezone)
		}
		loc, err := time.LoadLocation(w.Timezone)
		if err != nil {
			return nil, fmt.Errorf("fixed calendar window invalid IANA timezone %q: %w", w.Timezone, err)
		}
		return loc, nil

	default:
		return nil, fmt.Errorf("unsupported quota window kind %q", w.Kind)
	}
}

func validateAndCompileKeyRequestQuota(keyID string, raw *KeyRequestQuotaSpec) (*KeyRequestQuotaSpec, *compiledRequestQuota, error) {
	if raw == nil {
		return nil, nil, nil
	}
	spec := &KeyRequestQuotaSpec{
		PolicyID:       strings.TrimSpace(raw.PolicyID),
		PolicyRevision: raw.PolicyRevision,
		Rules:          make([]KeyRequestQuotaRule, len(raw.Rules)),
	}
	if !isValidPolicyIDField(spec.PolicyID) {
		return nil, nil, fmt.Errorf("policy snapshot key %q requestQuota missing valid policyId", keyID)
	}
	if spec.PolicyRevision < 0 {
		return nil, nil, fmt.Errorf("policy snapshot key %q has negative requestQuota.policyRevision %d", keyID, spec.PolicyRevision)
	}
	if len(raw.Rules) < 1 || len(raw.Rules) > MaxRequestQuotaRules {
		return nil, nil, fmt.Errorf("policy snapshot key %q requestQuota rules count %d must be in [1, %d]", keyID, len(raw.Rules), MaxRequestQuotaRules)
	}

	compiled := &compiledRequestQuota{
		policyID:       spec.PolicyID,
		policyRevision: spec.PolicyRevision,
		rules:          make([]compiledQuotaRule, len(raw.Rules)),
	}
	seenRuleIDs := make(map[string]struct{}, len(raw.Rules))
	for i, r := range raw.Rules {
		if !isValidRuleID(r.RuleID) {
			return nil, nil, fmt.Errorf("policy snapshot key %q requestQuota rule[%d] has invalid ruleId %q", keyID, i, r.RuleID)
		}
		if _, dup := seenRuleIDs[r.RuleID]; dup {
			return nil, nil, fmt.Errorf("policy snapshot key %q requestQuota contains duplicate ruleId %q", keyID, r.RuleID)
		}
		seenRuleIDs[r.RuleID] = struct{}{}

		if r.Enforcement != QuotaEnforcementHard {
			return nil, nil, fmt.Errorf("policy snapshot key %q requestQuota rule %q has unsupported enforcement %q", keyID, r.RuleID, r.Enforcement)
		}
		switch r.Durability {
		case QuotaDurabilityRuntimeLocal:
			compiled.hasRuntimeLocal = true
		case QuotaDurabilityCrashDurable:
			compiled.hasDurable = true
		default:
			return nil, nil, fmt.Errorf("policy snapshot key %q requestQuota rule %q has invalid durability %q", keyID, r.RuleID, r.Durability)
		}
		if r.Limit < 0 {
			return nil, nil, fmt.Errorf("policy snapshot key %q requestQuota rule %q has negative limit %d", keyID, r.RuleID, r.Limit)
		}
		if r.Enforcement == QuotaEnforcementHard && r.Window.Kind == QuotaWindowKindRolling && r.Limit > MaxHardRollingRequestLimit {
			return nil, nil, fmt.Errorf(
				"policy snapshot key %q requestQuota rule %q rolling hard limit %d exceeds maximum %d",
				keyID, r.RuleID, r.Limit, MaxHardRollingRequestLimit,
			)
		}
		r.Window.Timezone = strings.TrimSpace(r.Window.Timezone)
		loc, err := validateQuotaWindow(r.Window)
		if err != nil {
			return nil, nil, fmt.Errorf("policy snapshot key %q requestQuota rule %q invalid window: %w", keyID, r.RuleID, err)
		}
		spec.Rules[i] = r
		compiled.rules[i] = compiledQuotaRule{
			rule:       r,
			location:   loc,
			windowHash: computeQuotaWindowHash(r.Window),
		}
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
	return resolveQuotaWindowWithLoc(spec, loc, referenceMs)
}

func resolveQuotaWindowWithLoc(spec QuotaWindowSpec, loc *time.Location, referenceMs int64) (ResolvedQuotaWindow, error) {
	if referenceMs <= 0 {
		return ResolvedQuotaWindow{}, ErrQuotaWindowUnresolvable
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
	keyID    string
	policyID string
	ruleID   string
}

type runtimeQuotaCounter struct {
	kind          string
	windowStartMs int64
	windowEndMs   int64
	count         int64
	timestamps    []int64
	windowHash    uint64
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

func (t *runtimeQuotaTracker) shardFor(keyID string) *runtimeQuotaShard {
	var h uint32 = 2166136261
	for i := range len(keyID) {
		h ^= uint32(keyID[i])
		h *= 16777619
	}
	return &t.shards[h&(runtimeQuotaShards-1)]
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

func (t *runtimeQuotaTracker) pruneKeys(keep map[quotaCounterKey]uint64) {
	if t == nil {
		return
	}
	for i := range t.shards {
		shard := &t.shards[i]
		shard.mu.Lock()
		if len(keep) == 0 {
			clear(shard.entries)
		} else {
			for k, st := range shard.entries {
				wantHash, ok := keep[k]
				if !ok || st == nil || (st.windowHash != 0 && wantHash != 0 && st.windowHash != wantHash) {
					delete(shard.entries, k)
				}
			}
		}
		shard.mu.Unlock()
	}
}

type quotaRulePlan struct {
	compiled  compiledQuotaRule
	window    ResolvedQuotaWindow
	evalNowMs int64
	used      int64
}
type quotaViolation struct {
	ruleID         string
	policyRevision int64
	durability     string
	limit          int64
	used           int64
	windowStartMs  int64
	windowEndMs    int64
	retryAfter     int
}

// evaluateRuntimeRuleLocked inspects one runtime_local rule under shard.mu without mutating state.
func evaluateRuntimeRuleLocked(
	shard *runtimeQuotaShard,
	keyID string,
	policyID string,
	cr compiledQuotaRule,
	window ResolvedQuotaWindow,
	evalNowMs int64,
	policyRevision int64,
) (used int64, violation *quotaViolation) {
	ck := quotaCounterKey{keyID: keyID, policyID: policyID, ruleID: cr.rule.RuleID}
	st := shard.entries[ck]
	if cr.rule.Window.Kind == QuotaWindowKindRolling {
		var active []int64
		if st != nil && st.kind == QuotaWindowKindRolling &&
			(st.windowHash == 0 || cr.windowHash == 0 || st.windowHash == cr.windowHash) {
			active = activeRollingSlice(st.timestamps, window.StartMs)
		}
		used = int64(len(active))
		if used >= cr.rule.Limit {
			return used, &quotaViolation{
				ruleID:         cr.rule.RuleID,
				policyRevision: policyRevision,
				durability:     cr.rule.Durability,
				limit:          cr.rule.Limit,
				used:           used,
				windowStartMs:  window.StartMs,
				windowEndMs:    window.EndMs,
				retryAfter:     quotaRetryAfterSecondsRolling(active, cr.rule.Limit, cr.rule.Window.DurationMs, evalNowMs),
			}
		}
		return used, nil
	}

	// Fixed / calendar window.
	if st != nil && st.kind == QuotaWindowKindFixed &&
		(st.windowHash == 0 || cr.windowHash == 0 || st.windowHash == cr.windowHash) &&
		st.windowStartMs == window.StartMs && st.windowEndMs == window.EndMs {
		used = st.count
	}
	if used >= cr.rule.Limit {
		return used, &quotaViolation{
			ruleID:         cr.rule.RuleID,
			policyRevision: policyRevision,
			durability:     cr.rule.Durability,
			limit:          cr.rule.Limit,
			used:           used,
			windowStartMs:  window.StartMs,
			windowEndMs:    window.EndMs,
			retryAfter:     quotaRetryAfterSecondsFixed(window.EndMs, evalNowMs),
		}
	}
	return used, nil
}

// commitRuntimeRulesLocked increments all runtime_local rules in plans under shard.mu.
func commitRuntimeRulesLocked(shard *runtimeQuotaShard, keyID, policyID string, plans []quotaRulePlan) {
	for _, p := range plans {
		if p.compiled.rule.Durability != QuotaDurabilityRuntimeLocal {
			continue
		}
		ck := quotaCounterKey{keyID: keyID, policyID: policyID, ruleID: p.compiled.rule.RuleID}
		st := shard.entries[ck]
		if st == nil {
			st = &runtimeQuotaCounter{}
			shard.entries[ck] = st
		}
		if p.compiled.rule.Window.Kind == QuotaWindowKindRolling {
			if st.kind == QuotaWindowKindRolling &&
				(st.windowHash == 0 || p.compiled.windowHash == 0 || st.windowHash == p.compiled.windowHash) {
				st.timestamps = pruneRollingTimestampsInPlace(st.timestamps, p.window.StartMs)
				st.timestamps = append(st.timestamps, p.evalNowMs)
			} else {
				st.timestamps = []int64{p.evalNowMs}
			}
			st.kind = QuotaWindowKindRolling
			st.windowHash = p.compiled.windowHash
			st.windowStartMs = 0
			st.windowEndMs = 0
			st.count = 0
		} else {
			st.timestamps = nil
			if st.kind == QuotaWindowKindFixed &&
				(st.windowHash == 0 || p.compiled.windowHash == 0 || st.windowHash == p.compiled.windowHash) &&
				st.windowStartMs == p.window.StartMs && st.windowEndMs == p.window.EndMs {
				st.count++
			} else {
				st.windowStartMs = p.window.StartMs
				st.windowEndMs = p.window.EndMs
				st.count = 1
			}
			st.kind = QuotaWindowKindFixed
			st.windowHash = p.compiled.windowHash
		}
	}
}

func resolveRulePlanMonotonic(
	cr compiledQuotaRule,
	commitNowMs int64,
	hasExisting bool,
	stKind string,
	stWindowHash uint64,
	stStartMs int64,
	stEndMs int64,
	stTimestamps []int64,
) (quotaRulePlan, error) {
	sameWindowSpec := stWindowHash == 0 || cr.windowHash == 0 || stWindowHash == cr.windowHash
	evalNowMs := commitNowMs

	if cr.rule.Window.Kind == QuotaWindowKindRolling {
		if hasExisting && stKind == QuotaWindowKindRolling && sameWindowSpec && len(stTimestamps) > 0 {
			if highWaterMs := stTimestamps[len(stTimestamps)-1]; evalNowMs < highWaterMs {
				evalNowMs = highWaterMs
			}
		}
		win, err := resolveQuotaWindowWithLoc(cr.rule.Window, cr.location, evalNowMs)
		if err != nil {
			return quotaRulePlan{}, err
		}
		return quotaRulePlan{
			compiled:  cr,
			window:    win,
			evalNowMs: evalNowMs,
		}, nil
	}

	// Fixed / calendar window: resolve under lock and enforce strict monotonic
	// progression against any existing counter for the same window specification.
	win, err := resolveQuotaWindowWithLoc(cr.rule.Window, cr.location, evalNowMs)
	if err != nil {
		return quotaRulePlan{}, err
	}
	if hasExisting && stKind == QuotaWindowKindFixed && sameWindowSpec && commitNowMs < stEndMs && win.StartMs < stStartMs {
		evalNowMs = max(commitNowMs, stStartMs)
		reWin, reErr := resolveQuotaWindowWithLoc(cr.rule.Window, cr.location, evalNowMs)
		if reErr != nil {
			return quotaRulePlan{}, reErr
		}
		if reWin.StartMs >= stStartMs {
			win = reWin
		} else {
			win = ResolvedQuotaWindow{StartMs: stStartMs, EndMs: stEndMs}
		}
	}
	return quotaRulePlan{
		compiled:  cr,
		window:    win,
		evalNowMs: evalNowMs,
	}, nil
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

func (s *PolicyStore) admitRequestQuota(
	r *http.Request,
	compiled *compiledPolicySnapshot,
	keyID string,
	keyDigest string,
	keyTraffic *KeyTrafficLimits,
	quota *compiledRequestQuota,
) (denied *PolicyDecision, staleSnapshot bool) {
	if quota == nil || len(quota.rules) == 0 {
		return nil, false
	}
	snapshotRevision := compiled.snapshot.Revision

	// Hard request quota rules do not support WebSocket upgrades because
	// multi-turn frames over a single hijacked connection cannot be metered per request.
	if isWebSocketUpgrade(r) {
		return &PolicyDecision{
			Allowed:        false,
			StatusCode:     http.StatusForbidden,
			ErrorCode:      "governance_ws_unsupported_for_request_quota",
			Message:        "WebSocket upgrade is not supported for API keys with hard request quota rules",
			RuleID:         quota.rules[0].rule.RuleID,
			PolicyRevision: quota.policyRevision,
			KeyID:          keyID,
			KeyDigest:      keyDigest,
			Revision:       snapshotRevision,
		}, false
	}

	if hook := s.testBeforeQuotaLock; hook != nil {
		hook()
	}

	// Lock ordering invariant:
	//   quotaTransitionMu.RLock -> durableState.mu -> runtimeQuota.shard.mu -> trafficLimiter.shard.mu.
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
			RuleID:         quota.rules[0].rule.RuleID,
			PolicyRevision: quota.policyRevision,
			KeyID:          keyID,
			KeyDigest:      keyDigest,
			Revision:       snapshotRevision,
		}, false
	}
	if s.quotaStateVersion != compiled.stateVersion ||
		active.stateVersion != compiled.stateVersion ||
		active.snapshot.Revision != compiled.snapshot.Revision {
		return nil, true
	}

	if s.durableState != nil && s.durableState.hasPendingRevisionBarrier() {
		return &PolicyDecision{
			Allowed:        false,
			StatusCode:     http.StatusServiceUnavailable,
			ErrorCode:      "durable_quota_state_unavailable",
			Message:        "durable quota state revision sync pending",
			RuleID:         firstDurableRuleID(quota.rules),
			PolicyRevision: quota.policyRevision,
			KeyID:          keyID,
			KeyDigest:      keyDigest,
			Revision:       snapshotRevision,
		}, false
	}

	if quota.hasDurable {
		if p := s.rollbackErr.Load(); p != nil && *p != "" {
			return &PolicyDecision{
				Allowed:        false,
				StatusCode:     http.StatusServiceUnavailable,
				ErrorCode:      "durable_quota_state_unavailable",
				Message:        "durable quota state unavailable due to rollback detection",
				RuleID:         firstDurableRuleID(quota.rules),
				PolicyRevision: quota.policyRevision,
				KeyID:          keyID,
				KeyDigest:      keyDigest,
				Revision:       snapshotRevision,
			}, false
		}
		if s.durableState == nil {
			return &PolicyDecision{
				Allowed:        false,
				StatusCode:     http.StatusServiceUnavailable,
				ErrorCode:      "durable_quota_state_unavailable",
				Message:        "durable quota state directory is not configured",
				RuleID:         firstDurableRuleID(quota.rules),
				PolicyRevision: quota.policyRevision,
				KeyID:          keyID,
				KeyDigest:      keyDigest,
				Revision:       snapshotRevision,
			}, false
		}
		s.durableState.mu.Lock()
		defer s.durableState.mu.Unlock()
		if err := s.durableState.usableLocked(); err != nil {
			return &PolicyDecision{
				Allowed:        false,
				StatusCode:     http.StatusServiceUnavailable,
				ErrorCode:      "durable_quota_state_unavailable",
				Message:        "durable quota state is unavailable",
				RuleID:         firstDurableRuleID(quota.rules),
				PolicyRevision: quota.policyRevision,
				KeyID:          keyID,
				KeyDigest:      keyDigest,
				Revision:       snapshotRevision,
			}, false
		}
		if !s.durableState.matchesActiveSnapshotLocked(compiled.installationID, compiled.generation, compiled.restoreEpoch, snapshotRevision) {
			return &PolicyDecision{
				Allowed:        false,
				StatusCode:     http.StatusServiceUnavailable,
				ErrorCode:      "durable_quota_state_unavailable",
				Message:        "durable quota state revision, epoch, or scope mismatch",
				RuleID:         firstDurableRuleID(quota.rules),
				PolicyRevision: quota.policyRevision,
				KeyID:          keyID,
				KeyDigest:      keyDigest,
				Revision:       snapshotRevision,
			}, false
		}
	}

	var shard *runtimeQuotaShard
	if quota.hasRuntimeLocal {
		shard = s.runtimeQuota.shardFor(keyID)
		shard.mu.Lock()
		defer shard.mu.Unlock()
	}

	// Sample fresh timestamp strictly UNDER the quota locks so window selection and
	// pruning cannot regress behind an already-committed window or rolling timestamp.
	commitNow := s.now()
	rawNowMs := commitNow.UnixMilli()
	effectiveNowMs := advanceAtomicMax(&s.clockHighWaterMs, rawNowMs)
	if quota.hasDurable {
		if s.durableState.clockHighWaterMs > effectiveNowMs {
			effectiveNowMs = advanceAtomicMax(&s.clockHighWaterMs, s.durableState.clockHighWaterMs)
		}
		if effectiveNowMs > s.durableState.clockHighWaterMs {
			s.durableState.clockHighWaterMs = effectiveNowMs
		}
	}
	plans := make([]quotaRulePlan, len(quota.rules))
	for i, cr := range quota.rules {
		ck := quotaCounterKey{keyID: keyID, policyID: quota.policyID, ruleID: cr.rule.RuleID}
		var (
			hasExisting bool
			stKind      string
			stHash      uint64
			stStart     int64
			stEnd       int64
			stTS        []int64
		)
		if cr.rule.Durability == QuotaDurabilityCrashDurable {
			if st := s.durableState.entries[ck]; st != nil {
				hasExisting = true
				stKind = st.kind
				stHash = st.windowHash
				stStart = st.windowStartMs
				stEnd = st.windowEndMs
				stTS = st.timestamps
			}
		} else if shard != nil {
			if st := shard.entries[ck]; st != nil {
				hasExisting = true
				stKind = st.kind
				stHash = st.windowHash
				stStart = st.windowStartMs
				stEnd = st.windowEndMs
				stTS = st.timestamps
			}
		}
		plan, err := resolveRulePlanMonotonic(cr, effectiveNowMs, hasExisting, stKind, stHash, stStart, stEnd, stTS)
		if err != nil {
			return &PolicyDecision{
				Allowed:        false,
				StatusCode:     http.StatusServiceUnavailable,
				ErrorCode:      "quota_window_unresolvable",
				Message:        "unable to resolve request quota window",
				RuleID:         cr.rule.RuleID,
				PolicyRevision: quota.policyRevision,
				KeyID:          keyID,
				KeyDigest:      keyDigest,
				Revision:       snapshotRevision,
			}, false
		}
		plans[i] = plan
	}

	// Phase 1: All-or-nothing read-only evaluation across ALL rules (runtime_local + crash_durable).
	// No counter or RPM bucket is mutated until every rule has room.
	for i := range plans {
		p := &plans[i]
		var violation *quotaViolation
		if p.compiled.rule.Durability == QuotaDurabilityCrashDurable {
			p.used, violation = s.durableState.evaluateRuleLocked(keyID, quota.policyID, p.compiled, p.window, p.evalNowMs, quota.policyRevision)
		} else {
			p.used, violation = evaluateRuntimeRuleLocked(shard, keyID, quota.policyID, p.compiled, p.window, p.evalNowMs, quota.policyRevision)
		}
		if violation != nil {
			s.rejectedQuota.Add(1)
			limitVal := violation.limit
			usedVal := violation.used
			return &PolicyDecision{
				Allowed:           false,
				StatusCode:        http.StatusTooManyRequests,
				ErrorCode:         "quota_exceeded",
				Message:           "request quota limit exceeded",
				RuleID:            violation.ruleID,
				PolicyRevision:    violation.policyRevision,
				RetryAfterSeconds: violation.retryAfter,
				Durability:        violation.durability,
				QuotaLimit:        &limitVal,
				QuotaUsed:         &usedVal,
				WindowStartMs:     violation.windowStartMs,
				WindowEndMs:       violation.windowEndMs,
				KeyID:             keyID,
				KeyDigest:         keyDigest,
				Revision:          snapshotRevision,
			}, false
		}
	}

	// Phase 1.5: Atomically charge RPM token only after version match AND quota room are verified.
	if s.limiter != nil && keyTraffic != nil && keyTraffic.RPM > 0 {
		rpmRes := s.limiter.commitRPM(keyID, keyTraffic, compiled.scopeEpoch, uint64(snapshotRevision), compiled.appliedAt, commitNow)
		if !rpmRes.allowed {
			if rpmRes.staleRevision {
				return nil, true
			}
			return &PolicyDecision{
				Allowed:           false,
				StatusCode:        rpmRes.statusCode,
				ErrorCode:         rpmRes.errorCode,
				Message:           rpmRes.message,
				RuleID:            rpmRes.ruleID,
				PolicyRevision:    rpmRes.policyRevision,
				RetryAfterSeconds: rpmRes.retryAfterSeconds,
				KeyID:             keyID,
				KeyDigest:         keyDigest,
				Revision:          snapshotRevision,
			}, false
		}
	}

	// Phase 2: Commit crash_durable rules to disk first. If durable persistence
	// fails pre-rename, refund RPM and leave neither durable nor runtime_local mutated.
	if quota.hasDurable {
		if err := s.durableState.commitRulesLocked(keyID, quota.policyID, plans, effectiveNowMs); err != nil {
			if !errors.Is(err, errDurablePostRenameSync) && s.limiter != nil {
				s.limiter.refundRPM(keyID, keyTraffic, commitNow)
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
				RuleID:         firstDurableRuleID(quota.rules),
				PolicyRevision: quota.policyRevision,
				KeyID:          keyID,
				KeyDigest:      keyDigest,
				Revision:       snapshotRevision,
			}, false
		}
	}

	// Phase 3: Commit runtime_local rules in memory.
	if quota.hasRuntimeLocal && shard != nil {
		commitRuntimeRulesLocked(shard, keyID, quota.policyID, plans)
	}
	return nil, false
}

func firstDurableRuleID(rules []compiledQuotaRule) string {
	for _, r := range rules {
		if r.rule.Durability == QuotaDurabilityCrashDurable {
			return r.rule.RuleID
		}
	}
	if len(rules) > 0 {
		return rules[0].rule.RuleID
	}
	return ""
}
