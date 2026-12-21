package resourcepolicy

import (
	"errors"
	"fmt"
	"math"
	"net/netip"
	"path"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/identity"
)

type Revision uint64

const InitialRevision Revision = 1

type State string
type Enforcement string
type Action string
type Durability string
type Metric string
type WindowKind string
type ModelAccessMode string
type IPAccessMode string
type EndpointAccessMode string

const (
	StateActive   State = "active"
	StateDisabled State = "disabled"

	EnforcementObserved Enforcement = "observed"
	EnforcementSoft     Enforcement = "soft"
	EnforcementHard     Enforcement = "hard"

	ActionNotify Action = "notify"
	ActionReject Action = "reject"

	DurabilityNone         Durability = "none"
	DurabilityRuntimeLocal Durability = "runtime_local"
	DurabilityCrashDurable Durability = "crash_durable"

	ModelAccessAllowlist ModelAccessMode = "allowlist"
	ModelAccessDenylist  ModelAccessMode = "denylist"

	IPAccessAllowlist IPAccessMode = "allowlist"
	IPAccessDenylist  IPAccessMode = "denylist"

	EndpointAccessAllowlist EndpointAccessMode = "allowlist"
	EndpointAccessDenylist  EndpointAccessMode = "denylist"

	MetricRequest Metric = "request"
	MetricToken   Metric = "token"
	MetricCost    Metric = "cost" // limit_value is in micro-USD (1 USD = 1,000,000).

	WindowRolling  WindowKind = "rolling"
	WindowFixed    WindowKind = "fixed"
	WindowLifetime WindowKind = "lifetime"
	WindowFirstUse WindowKind = "first_use"

	MaxWindowDurationMS        int64 = 366 * 24 * 60 * 60 * 1000
	MaxCalendarMonths          int64 = 12
	MaxRulesV2                 int   = 16
	MaxPoolRules               int   = MaxRulesV2
	MaxPolicyNameLength        int   = 128
	MaxPoolNameLength          int   = 128
	MaxPoolsPerKey             int   = 8
	MaxMembersPerPool          int   = 1024
	MaxTrafficRequestBodyBytes int64 = 512 << 20
	MaxHardRollingRequestLimit int64 = 10_000
	MaxModelAccessEntries      int   = 256
	MaxModelNameLength         int   = 128
	MaxIPAccessEntries         int   = 256
	MaxEndpointProtocols       int   = 32
	MaxEndpointPaths           int   = 64
	MaxEndpointPathLength      int   = 256
	MaxModelTrafficLimits      int   = 32
)

var (
	ErrInvalidPolicy  = errors.New("invalid quota policy")
	ErrInvalidBinding = errors.New("invalid API-key policy binding")
)

// WindowSpec describes a window without calculating its boundaries.
// An elapsed duration uses DurationMS; a calendar month uses CalendarMonths.
type WindowSpec struct {
	Kind           WindowKind
	DurationMS     *int64
	CalendarMonths *int64
	AnchorAtMS     *int64
	Timezone       string
}

func (w WindowSpec) Validate() error {
	switch w.Kind {
	case WindowRolling:
		if w.DurationMS == nil || *w.DurationMS <= 0 || *w.DurationMS > MaxWindowDurationMS || w.CalendarMonths != nil || w.AnchorAtMS != nil || w.Timezone != "" {
			return fmt.Errorf("%w: invalid rolling duration window", ErrInvalidPolicy)
		}
	case WindowFixed:
		if w.AnchorAtMS == nil || *w.AnchorAtMS <= 0 {
			return fmt.Errorf("%w: fixed window requires a positive anchor", ErrInvalidPolicy)
		}
		if w.DurationMS != nil && *w.DurationMS > 0 && *w.DurationMS <= MaxWindowDurationMS && w.CalendarMonths == nil && w.Timezone == "" {
			return nil
		}
		if w.DurationMS == nil && w.CalendarMonths != nil && *w.CalendarMonths > 0 && *w.CalendarMonths <= MaxCalendarMonths && w.Timezone != "" && w.Timezone != "Local" {
			if _, err := time.LoadLocation(w.Timezone); err == nil {
				return nil
			}
		}
		return fmt.Errorf("%w: invalid fixed duration or calendar window", ErrInvalidPolicy)
	case WindowLifetime:
		if w.DurationMS != nil || w.CalendarMonths != nil || w.AnchorAtMS != nil || w.Timezone != "" {
			return fmt.Errorf("%w: lifetime window must not set duration, calendarMonths, anchorAtMs, or timezone", ErrInvalidPolicy)
		}
	case WindowFirstUse:
		if w.AnchorAtMS != nil {
			return fmt.Errorf("%w: first_use window must not set anchorAtMs", ErrInvalidPolicy)
		}
		if w.DurationMS != nil && *w.DurationMS > 0 && *w.DurationMS <= MaxWindowDurationMS && w.CalendarMonths == nil && w.Timezone == "" {
			return nil
		}
		if w.DurationMS == nil && w.CalendarMonths != nil && *w.CalendarMonths > 0 && *w.CalendarMonths <= MaxCalendarMonths && w.Timezone != "" && w.Timezone != "Local" {
			if _, err := time.LoadLocation(w.Timezone); err == nil {
				return nil
			}
		}
		return fmt.Errorf("%w: invalid first_use duration or calendar window", ErrInvalidPolicy)
	default:
		return fmt.Errorf("%w: unknown window kind %q", ErrInvalidPolicy, w.Kind)
	}
	return nil
}

type QuotaRule struct {
	ID            RuleID
	Metric        Metric
	LimitValue    int64
	Window        WindowSpec
	ModelSelector string
	Enforcement   Enforcement
	Action        Action
	Durability    Durability
}

// EffectiveEnforcement resolves an omitted per-rule enforcement to the policy
// default, falling back to EnforcementObserved.
func (r QuotaRule) EffectiveEnforcement(policyDefault Enforcement) Enforcement {
	if r.Enforcement != "" {
		return r.Enforcement
	}
	if policyDefault != "" {
		return policyDefault
	}
	return EnforcementObserved
}

// EffectiveAction resolves an omitted per-rule action to the policy default,
// falling back to ActionNotify.
func (r QuotaRule) EffectiveAction(policyDefault Action) Action {
	if r.Action != "" {
		return r.Action
	}
	if policyDefault != "" {
		return policyDefault
	}
	return ActionNotify
}

// EffectiveDurability resolves an omitted per-rule durability to DurabilityNone.
func (r QuotaRule) EffectiveDurability() Durability {
	if r.Durability != "" {
		return r.Durability
	}
	return DurabilityNone
}

func (r QuotaRule) Validate() error {
	return r.ValidateWithDefaults(EnforcementObserved, ActionNotify)
}

// ValidateWithDefaults enforces the FC-01 legal enforcement x action x durability x metric matrix.
func (r QuotaRule) ValidateWithDefaults(policyEnforcement Enforcement, policyAction Action) error {
	if r.ID != "" {
		if err := r.ID.Validate(); err != nil {
			return fmt.Errorf("%w: %v", ErrInvalidPolicy, err)
		}
	}
	switch r.Metric {
	case MetricRequest, MetricToken, MetricCost:
	default:
		return fmt.Errorf("%w: unsupported metric %q", ErrInvalidPolicy, r.Metric)
	}
	if r.LimitValue <= 0 {
		return fmt.Errorf("%w: limit_value must be positive", ErrInvalidPolicy)
	}
	if r.ModelSelector != "" {
		canonical, err := CanonicalizeRequestedModel(r.ModelSelector)
		if err != nil {
			return err
		}
		if canonical != r.ModelSelector {
			return fmt.Errorf("%w: modelSelector %q must be canonical (%q)", ErrInvalidPolicy, r.ModelSelector, canonical)
		}
	}
	enf := r.EffectiveEnforcement(policyEnforcement)
	act := r.EffectiveAction(policyAction)
	dur := r.EffectiveDurability()
	switch enf {
	case EnforcementObserved:
		if act != ActionNotify {
			return fmt.Errorf("%w: observed rule requires action %q, got %q", ErrInvalidPolicy, ActionNotify, act)
		}
		if dur != DurabilityNone {
			return fmt.Errorf("%w: observed rule requires durability %q, got %q", ErrInvalidPolicy, DurabilityNone, dur)
		}
	case EnforcementSoft:
		if r.ID == "" {
			return fmt.Errorf("%w: soft quota rule requires a valid RuleID", ErrInvalidPolicy)
		}
		if r.Metric != MetricRequest && r.Metric != MetricToken {
			return fmt.Errorf("%w: soft enforcement is only supported for request and token metrics, got %q", ErrInvalidPolicy, r.Metric)
		}
		if act != ActionReject {
			return fmt.Errorf("%w: soft rule requires action %q, got %q", ErrInvalidPolicy, ActionReject, act)
		}
		if dur != DurabilityNone {
			return fmt.Errorf("%w: soft rule requires durability %q, got %q", ErrInvalidPolicy, DurabilityNone, dur)
		}
	case EnforcementHard:
		if r.ID == "" {
			return fmt.Errorf("%w: hard quota rule requires a valid RuleID", ErrInvalidPolicy)
		}
		if r.Metric != MetricRequest {
			return fmt.Errorf("%w: hard enforcement is only supported for metric %q, got %q", ErrInvalidPolicy, MetricRequest, r.Metric)
		}
		if act != ActionReject {
			return fmt.Errorf("%w: hard rule requires action %q, got %q", ErrInvalidPolicy, ActionReject, act)
		}
		if dur != DurabilityRuntimeLocal && dur != DurabilityCrashDurable {
			return fmt.Errorf("%w: hard rule requires durability %q or %q, got %q", ErrInvalidPolicy, DurabilityRuntimeLocal, DurabilityCrashDurable, dur)
		}
		if r.Window.Kind == WindowRolling && r.LimitValue > MaxHardRollingRequestLimit {
			return fmt.Errorf("%w: hard rolling request quota limit %d exceeds maximum %d", ErrInvalidPolicy, r.LimitValue, MaxHardRollingRequestLimit)
		}
	default:
		return fmt.Errorf("%w: unsupported rule enforcement %q", ErrInvalidPolicy, enf)
	}
	return r.Window.Validate()
}

// ModelTrafficSpec carries per-model ingress traffic limits within TrafficSpec.
type ModelTrafficSpec struct {
	RuleID        RuleID `json:"ruleId"`
	Model         string `json:"model"`
	RPM           int    `json:"rpm,omitempty"`
	Burst         int    `json:"burst,omitempty"`
	RPS           int    `json:"rps,omitempty"`
	RPSBurst      int    `json:"rpsBurst,omitempty"`
	MaxConcurrent int    `json:"maxConcurrent,omitempty"`
}

func (m ModelTrafficSpec) Validate() error {
	if err := m.RuleID.Validate(); err != nil {
		return fmt.Errorf("%w: invalid modelLimits ruleId: %v", ErrInvalidPolicy, err)
	}
	canonical, err := CanonicalizeRequestedModel(m.Model)
	if err != nil {
		return err
	}
	if canonical != m.Model {
		return fmt.Errorf("%w: modelLimits model %q must be canonical (%q)", ErrInvalidPolicy, m.Model, canonical)
	}
	if m.RPM < 0 || m.Burst < 0 || m.RPS < 0 || m.RPSBurst < 0 || m.MaxConcurrent < 0 {
		return fmt.Errorf("%w: modelLimits values must be non-negative", ErrInvalidPolicy)
	}
	if m.Burst > 0 && m.RPM <= 0 {
		return fmt.Errorf("%w: modelLimits burst requires positive rpm", ErrInvalidPolicy)
	}
	if m.RPSBurst > 0 && m.RPS <= 0 {
		return fmt.Errorf("%w: modelLimits rpsBurst requires positive rps", ErrInvalidPolicy)
	}
	if m.RPM == 0 && m.RPS == 0 && m.MaxConcurrent == 0 {
		return fmt.Errorf("%w: modelLimits entry %q must set at least one limit", ErrInvalidPolicy, m.Model)
	}
	return nil
}

// TrafficSpec carries per-key ingress traffic limits enforced at the gateway
// boundary (CG-03 / Stage 4 RG-02). All limit fields are non-negative; zero disables that limit.
type TrafficSpec struct {
	RPM                 int                `json:"rpm,omitempty"`
	Burst               int                `json:"burst,omitempty"`
	RPS                 int                `json:"rps,omitempty"`
	RPSBurst            int                `json:"rpsBurst,omitempty"`
	MaxConcurrent       int                `json:"maxConcurrent,omitempty"`
	MaxWSConnections    int                `json:"maxWsConnections,omitempty"`
	MaxRequestBodyBytes int64              `json:"maxRequestBodyBytes,omitempty"`
	QueueMaxDepth       int                `json:"queueMaxDepth,omitempty"`
	QueueTimeoutMs      int                `json:"queueTimeoutMs,omitempty"`
	RPMRuleID           RuleID             `json:"rpmRuleId,omitempty"`
	RPSRuleID           RuleID             `json:"rpsRuleId,omitempty"`
	ConcurrencyRuleID   RuleID             `json:"concurrencyRuleId,omitempty"`
	WSConnectionsRuleID RuleID             `json:"wsConnectionsRuleId,omitempty"`
	BodySizeRuleID      RuleID             `json:"bodySizeRuleId,omitempty"`
	ModelLimits         []ModelTrafficSpec `json:"modelLimits,omitempty"`
}

func (t *TrafficSpec) IsZero() bool {
	return t == nil || (t.RPM == 0 && t.Burst == 0 && t.RPS == 0 && t.RPSBurst == 0 &&
		t.MaxConcurrent == 0 && t.MaxWSConnections == 0 && t.MaxRequestBodyBytes == 0 &&
		t.QueueMaxDepth == 0 && t.QueueTimeoutMs == 0 &&
		t.RPMRuleID == "" && t.RPSRuleID == "" && t.ConcurrencyRuleID == "" &&
		t.WSConnectionsRuleID == "" && t.BodySizeRuleID == "" && len(t.ModelLimits) == 0)
}

func (t *TrafficSpec) HasLimits() bool {
	return t != nil && (t.RPM > 0 || t.Burst > 0 || t.RPS > 0 || t.RPSBurst > 0 ||
		t.MaxConcurrent > 0 || t.MaxWSConnections > 0 || t.MaxRequestBodyBytes > 0 ||
		t.QueueMaxDepth > 0 || t.QueueTimeoutMs > 0 ||
		len(t.ModelLimits) > 0)
}

func (t *TrafficSpec) RuleIDs() []RuleID {
	if t == nil {
		return nil
	}
	ids := make([]RuleID, 0, 5+len(t.ModelLimits))
	for _, id := range []RuleID{t.RPMRuleID, t.RPSRuleID, t.ConcurrencyRuleID, t.WSConnectionsRuleID, t.BodySizeRuleID} {
		if id != "" {
			ids = append(ids, id)
		}
	}
	for _, ml := range t.ModelLimits {
		if ml.RuleID != "" {
			ids = append(ids, ml.RuleID)
		}
	}
	return ids
}

func (t TrafficSpec) Validate() error {
	if t.RPM < 0 || t.Burst < 0 || t.RPS < 0 || t.RPSBurst < 0 ||
		t.MaxConcurrent < 0 || t.MaxWSConnections < 0 || t.MaxRequestBodyBytes < 0 ||
		t.QueueMaxDepth < 0 || t.QueueTimeoutMs < 0 {
		return fmt.Errorf("%w: traffic limits must be non-negative", ErrInvalidPolicy)
	}
	if t.Burst > 0 && t.RPM <= 0 {
		return fmt.Errorf("%w: traffic burst requires positive rpm", ErrInvalidPolicy)
	}
	if t.RPSBurst > 0 && t.RPS <= 0 {
		return fmt.Errorf("%w: traffic rpsBurst requires positive rps", ErrInvalidPolicy)
	}
	if t.MaxRequestBodyBytes > MaxTrafficRequestBodyBytes {
		return fmt.Errorf("%w: maxRequestBodyBytes exceeds %d bytes", ErrInvalidPolicy, MaxTrafficRequestBodyBytes)
	}
	if t.QueueMaxDepth > MaxQueueDepth {
		return fmt.Errorf("%w: queueMaxDepth exceeds %d", ErrInvalidPolicy, MaxQueueDepth)
	}
	if t.QueueTimeoutMs > MaxQueueTimeoutMS {
		return fmt.Errorf("%w: queueTimeoutMs exceeds %d ms", ErrInvalidPolicy, MaxQueueTimeoutMS)
	}
	if (t.QueueMaxDepth > 0) != (t.QueueTimeoutMs > 0) {
		return fmt.Errorf("%w: queueMaxDepth and queueTimeoutMs must both be positive when queueing is enabled", ErrInvalidPolicy)
	}
	if t.QueueMaxDepth > 0 {
		hasConcurrency := t.MaxConcurrent > 0
		if !hasConcurrency {
			for _, ml := range t.ModelLimits {
				if ml.MaxConcurrent > 0 {
					hasConcurrency = true
					break
				}
			}
		}
		if !hasConcurrency {
			return fmt.Errorf("%w: traffic queueMaxDepth requires maxConcurrent or a modelLimits maxConcurrent", ErrInvalidPolicy)
		}
	}
	if t.RPMRuleID != "" && t.RPM == 0 {
		return fmt.Errorf("%w: rpmRuleId requires positive rpm", ErrInvalidPolicy)
	}
	if t.RPSRuleID != "" && t.RPS == 0 {
		return fmt.Errorf("%w: rpsRuleId requires positive rps", ErrInvalidPolicy)
	}
	if t.ConcurrencyRuleID != "" && t.MaxConcurrent == 0 {
		return fmt.Errorf("%w: concurrencyRuleId requires positive maxConcurrent", ErrInvalidPolicy)
	}
	if t.WSConnectionsRuleID != "" && t.MaxWSConnections == 0 {
		return fmt.Errorf("%w: wsConnectionsRuleId requires positive maxWsConnections", ErrInvalidPolicy)
	}
	if t.BodySizeRuleID != "" && t.MaxRequestBodyBytes == 0 {
		return fmt.Errorf("%w: bodySizeRuleId requires positive maxRequestBodyBytes", ErrInvalidPolicy)
	}
	if len(t.ModelLimits) > MaxModelTrafficLimits {
		return fmt.Errorf("%w: modelLimits supports at most %d entries", ErrInvalidPolicy, MaxModelTrafficLimits)
	}
	seenModels := make(map[string]struct{}, len(t.ModelLimits))
	for _, ml := range t.ModelLimits {
		if err := ml.Validate(); err != nil {
			return err
		}
		if _, dup := seenModels[ml.Model]; dup {
			return fmt.Errorf("%w: duplicate modelLimits entry for %q", ErrInvalidPolicy, ml.Model)
		}
		seenModels[ml.Model] = struct{}{}
	}
	seen := make(map[RuleID]bool, 5+len(t.ModelLimits))
	for _, id := range t.RuleIDs() {
		if err := id.Validate(); err != nil {
			return fmt.Errorf("%w: invalid traffic rule id: %v", ErrInvalidPolicy, err)
		}
		if seen[id] {
			return fmt.Errorf("%w: duplicate traffic rule id %q", ErrInvalidPolicy, id)
		}
		seen[id] = true
	}
	return nil
}

// ModelAccessSpec carries per-key entry requested-model access rules enforced
// at the Ingress gateway boundary (CG-06).
type ModelAccessSpec struct {
	RuleID               RuleID          `json:"ruleId,omitempty"`
	Mode                 ModelAccessMode `json:"mode"`
	Models               []string        `json:"models"`
	DenyReservedPrefixes bool            `json:"denyReservedPrefixes"`
}

func (m ModelAccessSpec) Validate() error {
	if err := m.RuleID.Validate(); err != nil {
		return fmt.Errorf("%w: invalid modelAccess ruleId: %v", ErrInvalidPolicy, err)
	}
	switch m.Mode {
	case ModelAccessAllowlist, ModelAccessDenylist:
	default:
		return fmt.Errorf("%w: unsupported modelAccess mode %q", ErrInvalidPolicy, m.Mode)
	}
	if len(m.Models) > MaxModelAccessEntries {
		return fmt.Errorf("%w: modelAccess supports at most %d models", ErrInvalidPolicy, MaxModelAccessEntries)
	}
	seen := make(map[string]struct{}, len(m.Models))
	for _, model := range m.Models {
		if !utf8.ValidString(model) {
			return fmt.Errorf("%w: modelAccess entry must be valid UTF-8", ErrInvalidPolicy)
		}
		if model == "" || strings.TrimSpace(model) != model {
			return fmt.Errorf("%w: modelAccess entry must be non-empty without leading or trailing whitespace", ErrInvalidPolicy)
		}
		if len(model) > MaxModelNameLength {
			return fmt.Errorf("%w: modelAccess entry exceeds %d bytes", ErrInvalidPolicy, MaxModelNameLength)
		}
		for _, r := range model {
			if unicode.IsControl(r) {
				return fmt.Errorf("%w: modelAccess entry must not contain control characters", ErrInvalidPolicy)
			}
		}
		folded := strings.ToLower(model)
		if _, dup := seen[folded]; dup {
			return fmt.Errorf("%w: duplicate modelAccess entry %q", ErrInvalidPolicy, model)
		}
		seen[folded] = struct{}{}
	}
	return nil
}

// IPAccessSpec carries IP / CIDR allowlist or denylist access rules.
type IPAccessSpec struct {
	RuleID RuleID       `json:"ruleId"`
	Mode   IPAccessMode `json:"mode"`
	CIDRs  []string     `json:"cidrs"`
}

func parseIPAccessEntry(raw string) (canonical string, key netip.Prefix, err error) {
	if !utf8.ValidString(raw) || hasControlRune(raw) {
		return "", netip.Prefix{}, fmt.Errorf("%w: ipAccess entry contains invalid UTF-8 or control characters", ErrInvalidPolicy)
	}
	if raw == "" || strings.TrimSpace(raw) != raw {
		return "", netip.Prefix{}, fmt.Errorf("%w: ipAccess entry must be non-empty without leading or trailing whitespace", ErrInvalidPolicy)
	}
	if strings.Contains(raw, "/") {
		pfx, err := netip.ParsePrefix(raw)
		if err != nil || !pfx.IsValid() || pfx.Addr().Zone() != "" {
			return "", netip.Prefix{}, fmt.Errorf("%w: invalid ipAccess CIDR %q", ErrInvalidPolicy, raw)
		}
		if pfx.Addr().Is4In6() {
			bits := pfx.Bits() - 96
			if bits < 0 {
				return "", netip.Prefix{}, fmt.Errorf("%w: invalid IPv4-mapped CIDR %q", ErrInvalidPolicy, raw)
			}
			pfx = netip.PrefixFrom(pfx.Addr().Unmap(), bits)
		}
		masked := pfx.Masked()
		return masked.String(), masked, nil
	}
	addr, err := netip.ParseAddr(raw)
	if err != nil || !addr.IsValid() || addr.Zone() != "" {
		return "", netip.Prefix{}, fmt.Errorf("%w: invalid ipAccess address %q", ErrInvalidPolicy, raw)
	}
	unmapped := addr.Unmap()
	pfx := netip.PrefixFrom(unmapped, unmapped.BitLen())
	return unmapped.String(), pfx, nil
}

// NormalizeIPAccessSpec trims, parses, masks, and deduplicates CIDRs before validation.
func NormalizeIPAccessSpec(spec IPAccessSpec) (IPAccessSpec, error) {
	out := IPAccessSpec{
		RuleID: spec.RuleID,
		Mode:   IPAccessMode(strings.ToLower(strings.TrimSpace(string(spec.Mode)))),
		CIDRs:  make([]string, 0, len(spec.CIDRs)),
	}
	seen := make(map[netip.Prefix]struct{}, len(spec.CIDRs))
	for _, raw := range spec.CIDRs {
		canon, pfx, err := parseIPAccessEntry(strings.TrimSpace(raw))
		if err != nil {
			return IPAccessSpec{}, err
		}
		if _, dup := seen[pfx]; dup {
			continue
		}
		seen[pfx] = struct{}{}
		out.CIDRs = append(out.CIDRs, canon)
	}
	if err := out.Validate(); err != nil {
		return IPAccessSpec{}, err
	}
	return out, nil
}

func (i IPAccessSpec) Validate() error {
	if err := i.RuleID.Validate(); err != nil {
		return fmt.Errorf("%w: invalid ipAccess ruleId: %v", ErrInvalidPolicy, err)
	}
	switch i.Mode {
	case IPAccessAllowlist, IPAccessDenylist:
	default:
		return fmt.Errorf("%w: unsupported ipAccess mode %q", ErrInvalidPolicy, i.Mode)
	}
	if len(i.CIDRs) > MaxIPAccessEntries {
		return fmt.Errorf("%w: ipAccess supports at most %d entries", ErrInvalidPolicy, MaxIPAccessEntries)
	}
	if i.Mode == IPAccessDenylist && len(i.CIDRs) == 0 {
		return fmt.Errorf("%w: ipAccess denylist requires at least 1 CIDR entry", ErrInvalidPolicy)
	}
	seen := make(map[netip.Prefix]struct{}, len(i.CIDRs))
	for _, raw := range i.CIDRs {
		_, pfx, err := parseIPAccessEntry(raw)
		if err != nil {
			return err
		}
		if _, dup := seen[pfx]; dup {
			return fmt.Errorf("%w: duplicate ipAccess entry %q", ErrInvalidPolicy, raw)
		}
		seen[pfx] = struct{}{}
	}
	return nil
}

var validEndpointProtocols = map[string]struct{}{
	"openai_chat":            {},
	"openai_responses":       {},
	"openai_responses_ws":    {},
	"openai_completions":     {},
	"openai_embeddings":      {},
	"openai_images":          {},
	"openai_audio":           {},
	"openai_models":          {},
	"anthropic_messages":     {},
	"gemini_generate":        {},
	"gemini_models":          {},
	"websocket":              {},
	"cpa_special_ungoverned": {},
}

// ValidEndpointProtocols returns a sorted copy of the canonical endpoint protocol names.
func ValidEndpointProtocols() []string {
	out := make([]string, 0, len(validEndpointProtocols))
	for p := range validEndpointProtocols {
		out = append(out, p)
	}
	slices.Sort(out)
	return out
}

// UngovernedSpecialPaths lists CPA special ungoverned paths targeted by denyUngovernedSpecialPaths.
var UngovernedSpecialPaths = []string{
	"/v1/live",
	"/v1/realtime",
	"/v1/realtime/*",
	"/v1/alpha/search",
	"/backend-api/codex/alpha/search",
	"/muse-code/*",
	"/v1/tunnel",
	"/v1/decisions",
	"/v1beta/interactions",
	"/v1beta/interactions/*",
	"/v1/videos",
	"/v1/videos/*",
	"/openai/v1/videos",
	"/openai/v1/videos/*",
	"/v1/files",
	"/v1/files/*",
}

// EndpointAccessSpec carries protocol and endpoint path access controls.
type EndpointAccessSpec struct {
	RuleID                     RuleID             `json:"ruleId"`
	Mode                       EndpointAccessMode `json:"mode"`
	Protocols                  []string           `json:"protocols,omitempty"`
	Endpoints                  []string           `json:"endpoints,omitempty"`
	DenyUngovernedSpecialPaths bool               `json:"denyUngovernedSpecialPaths,omitempty"`
}

func validateEndpointPathPattern(ep string) error {
	if !utf8.ValidString(ep) || hasControlRune(ep) {
		return fmt.Errorf("%w: endpointAccess path contains invalid UTF-8 or control characters", ErrInvalidPolicy)
	}
	if ep == "" || strings.TrimSpace(ep) != ep {
		return fmt.Errorf("%w: endpointAccess path must be non-empty without whitespace padding", ErrInvalidPolicy)
	}
	if len(ep) > MaxEndpointPathLength {
		return fmt.Errorf("%w: endpointAccess path exceeds %d bytes", ErrInvalidPolicy, MaxEndpointPathLength)
	}
	if !strings.HasPrefix(ep, "/") {
		return fmt.Errorf("%w: endpointAccess path %q must start with /", ErrInvalidPolicy, ep)
	}
	if strings.ContainsAny(ep, "?#\\") || strings.Contains(ep, "//") {
		return fmt.Errorf("%w: endpointAccess path %q contains forbidden characters", ErrInvalidPolicy, ep)
	}
	lower := strings.ToLower(ep)
	if strings.Contains(lower, "%2f") || strings.Contains(lower, "%5c") || strings.Contains(lower, "%00") {
		return fmt.Errorf("%w: endpointAccess path %q contains encoded slash or null byte", ErrInvalidPolicy, ep)
	}
	if len(ep) > 1 && strings.HasSuffix(ep, "/") {
		return fmt.Errorf("%w: endpointAccess path %q must not end with /", ErrInvalidPolicy, ep)
	}
	if strings.Contains(ep, "*") {
		if !strings.HasSuffix(ep, "/*") || strings.Count(ep, "*") != 1 {
			return fmt.Errorf("%w: endpointAccess wildcard in %q is only allowed as trailing /*", ErrInvalidPolicy, ep)
		}
		base := strings.TrimSuffix(ep, "/*")
		if base == "" || path.Clean(base) != base {
			return fmt.Errorf("%w: endpointAccess prefix %q is invalid", ErrInvalidPolicy, ep)
		}
	} else if path.Clean(ep) != ep {
		return fmt.Errorf("%w: endpointAccess path %q is not clean", ErrInvalidPolicy, ep)
	}
	for _, seg := range strings.Split(ep[1:], "/") {
		if seg == "." || seg == ".." {
			return fmt.Errorf("%w: endpointAccess path %q must not contain dot segments", ErrInvalidPolicy, ep)
		}
	}
	return nil
}

// NormalizeEndpointAccessSpec trims, normalizes, and deduplicates protocols and paths before validation.
func NormalizeEndpointAccessSpec(spec EndpointAccessSpec) (EndpointAccessSpec, error) {
	out := EndpointAccessSpec{
		RuleID:                     spec.RuleID,
		Mode:                       EndpointAccessMode(strings.ToLower(strings.TrimSpace(string(spec.Mode)))),
		Protocols:                  make([]string, 0, len(spec.Protocols)),
		Endpoints:                  make([]string, 0, len(spec.Endpoints)),
		DenyUngovernedSpecialPaths: spec.DenyUngovernedSpecialPaths,
	}
	seenProto := make(map[string]struct{}, len(spec.Protocols))
	for _, p := range spec.Protocols {
		norm := strings.ToLower(strings.TrimSpace(p))
		if norm == "" {
			return EndpointAccessSpec{}, fmt.Errorf("%w: endpointAccess protocol must not be empty", ErrInvalidPolicy)
		}
		if _, dup := seenProto[norm]; dup {
			continue
		}
		seenProto[norm] = struct{}{}
		out.Protocols = append(out.Protocols, norm)
	}
	seenPath := make(map[string]struct{}, len(spec.Endpoints))
	for _, ep := range spec.Endpoints {
		norm := strings.TrimSpace(ep)
		if len(norm) > 1 && strings.HasSuffix(norm, "/") {
			norm = strings.TrimRight(norm, "/")
			if norm == "" {
				norm = "/"
			}
		}
		if err := validateEndpointPathPattern(norm); err != nil {
			return EndpointAccessSpec{}, err
		}
		if _, dup := seenPath[norm]; dup {
			continue
		}
		seenPath[norm] = struct{}{}
		out.Endpoints = append(out.Endpoints, norm)
	}
	if err := out.Validate(); err != nil {
		return EndpointAccessSpec{}, err
	}
	return out, nil
}

func (e EndpointAccessSpec) Validate() error {
	if err := e.RuleID.Validate(); err != nil {
		return fmt.Errorf("%w: invalid endpointAccess ruleId: %v", ErrInvalidPolicy, err)
	}
	switch e.Mode {
	case EndpointAccessAllowlist, EndpointAccessDenylist:
	default:
		return fmt.Errorf("%w: unsupported endpointAccess mode %q", ErrInvalidPolicy, e.Mode)
	}
	if len(e.Protocols) > MaxEndpointProtocols {
		return fmt.Errorf("%w: endpointAccess supports at most %d protocols", ErrInvalidPolicy, MaxEndpointProtocols)
	}
	seenProto := make(map[string]struct{}, len(e.Protocols))
	for _, p := range e.Protocols {
		if _, ok := validEndpointProtocols[p]; !ok {
			return fmt.Errorf("%w: unknown endpointAccess protocol %q", ErrInvalidPolicy, p)
		}
		if _, dup := seenProto[p]; dup {
			return fmt.Errorf("%w: duplicate endpointAccess protocol %q", ErrInvalidPolicy, p)
		}
		seenProto[p] = struct{}{}
	}
	if len(e.Endpoints) > MaxEndpointPaths {
		return fmt.Errorf("%w: endpointAccess supports at most %d endpoints", ErrInvalidPolicy, MaxEndpointPaths)
	}
	seenPath := make(map[string]struct{}, len(e.Endpoints))
	for _, ep := range e.Endpoints {
		if err := validateEndpointPathPattern(ep); err != nil {
			return err
		}
		if _, dup := seenPath[ep]; dup {
			return fmt.Errorf("%w: duplicate endpointAccess endpoint %q", ErrInvalidPolicy, ep)
		}
		seenPath[ep] = struct{}{}
	}
	if e.Mode == EndpointAccessDenylist && len(e.Protocols) == 0 && len(e.Endpoints) == 0 && !e.DenyUngovernedSpecialPaths {
		return fmt.Errorf("%w: endpointAccess denylist requires at least one protocol, endpoint, or denyUngovernedSpecialPaths", ErrInvalidPolicy)
	}
	return nil
}

type PolicySpec struct {
	Enforcement    Enforcement
	Action         Action
	Rules          []QuotaRule
	Traffic        *TrafficSpec
	ModelAccess    *ModelAccessSpec
	IPAccess       *IPAccessSpec
	EndpointAccess *EndpointAccessSpec
	ScheduleAccess *ScheduleAccessSpec
}

// IsV2 reports whether the specification uses v2+ RuleID / TrafficSpec / ACL semantics.
func (s PolicySpec) IsV2() bool {
	if s.Traffic != nil || s.ModelAccess != nil || s.IPAccess != nil || s.EndpointAccess != nil || s.ScheduleAccess != nil {
		return true
	}
	for _, rule := range s.Rules {
		if rule.ID != "" {
			return true
		}
	}
	return false
}

// AllRuleIDs returns every non-empty RuleID referenced across quota rules,
// traffic limits, model access, IP access, endpoint access, and schedule access.
func (s PolicySpec) AllRuleIDs() []RuleID {
	ids := make([]RuleID, 0, len(s.Rules)+9)
	for _, rule := range s.Rules {
		if rule.ID != "" {
			ids = append(ids, rule.ID)
		}
	}
	if s.Traffic != nil {
		ids = append(ids, s.Traffic.RuleIDs()...)
	}
	if s.ModelAccess != nil && s.ModelAccess.RuleID != "" {
		ids = append(ids, s.ModelAccess.RuleID)
	}
	if s.IPAccess != nil && s.IPAccess.RuleID != "" {
		ids = append(ids, s.IPAccess.RuleID)
	}
	if s.EndpointAccess != nil && s.EndpointAccess.RuleID != "" {
		ids = append(ids, s.EndpointAccess.RuleID)
	}
	if s.ScheduleAccess != nil && s.ScheduleAccess.RuleID != "" {
		ids = append(ids, s.ScheduleAccess.RuleID)
	}
	return ids
}

func (s PolicySpec) Validate() error {
	if s.Enforcement != EnforcementObserved || s.Action != ActionNotify {
		return fmt.Errorf("%w: only observed/notify is supported at policy default level", ErrInvalidPolicy)
	}
	withID := 0
	for _, rule := range s.Rules {
		if rule.ID != "" {
			withID++
		}
	}
	if withID > 0 && withID < len(s.Rules) {
		return fmt.Errorf("%w: cannot mix rules with and without RuleID", ErrInvalidPolicy)
	}
	if withID == 0 && s.Traffic == nil && s.ModelAccess == nil && s.IPAccess == nil && s.EndpointAccess == nil && s.ScheduleAccess == nil {
		if len(s.Rules) < 1 || len(s.Rules) > 3 {
			return fmt.Errorf("%w: expected 1 to 3 rules", ErrInvalidPolicy)
		}
		seen := make(map[Metric]bool, len(s.Rules))
		for _, rule := range s.Rules {
			if err := rule.ValidateWithDefaults(s.Enforcement, s.Action); err != nil {
				return err
			}
			if seen[rule.Metric] {
				return fmt.Errorf("%w: duplicate metric %q", ErrInvalidPolicy, rule.Metric)
			}
			seen[rule.Metric] = true
		}
		return nil
	}
	// v2+ validation: RuleID-addressed rules, TrafficSpec, ModelAccessSpec, IPAccessSpec, EndpointAccessSpec, and/or ScheduleAccessSpec.
	seenRuleIDs := make(map[RuleID]bool, len(s.Rules)+9)
	addUniqueRuleID := func(id RuleID) error {
		if seenRuleIDs[id] {
			return fmt.Errorf("%w: duplicate rule_id %q", ErrInvalidPolicy, id)
		}
		seenRuleIDs[id] = true
		return nil
	}
	if s.Traffic != nil {
		if err := s.Traffic.Validate(); err != nil {
			return err
		}
		for _, id := range s.Traffic.RuleIDs() {
			if err := addUniqueRuleID(id); err != nil {
				return err
			}
		}
	}
	if s.ModelAccess != nil {
		if err := s.ModelAccess.Validate(); err != nil {
			return err
		}
		if err := addUniqueRuleID(s.ModelAccess.RuleID); err != nil {
			return err
		}
	}
	if s.IPAccess != nil {
		if err := s.IPAccess.Validate(); err != nil {
			return err
		}
		if err := addUniqueRuleID(s.IPAccess.RuleID); err != nil {
			return err
		}
	}
	if s.EndpointAccess != nil {
		if err := s.EndpointAccess.Validate(); err != nil {
			return err
		}
		if err := addUniqueRuleID(s.EndpointAccess.RuleID); err != nil {
			return err
		}
	}
	if s.ScheduleAccess != nil {
		if err := s.ScheduleAccess.Validate(); err != nil {
			return err
		}
		if err := addUniqueRuleID(s.ScheduleAccess.RuleID); err != nil {
			return err
		}
	}
	if len(s.Rules) > MaxRulesV2 {
		return fmt.Errorf("%w: at most %d quota rules are supported", ErrInvalidPolicy, MaxRulesV2)
	}
	hasTraffic := s.Traffic != nil && s.Traffic.HasLimits()
	hasAccess := s.ModelAccess != nil || s.IPAccess != nil || s.EndpointAccess != nil || s.ScheduleAccess != nil
	if len(s.Rules) == 0 && !hasTraffic && !hasAccess {
		return fmt.Errorf("%w: policy must define at least one quota rule, traffic limit, or access rule", ErrInvalidPolicy)
	}
	for _, rule := range s.Rules {
		if rule.ID == "" {
			return fmt.Errorf("%w: v2 quota rule requires a valid RuleID", ErrInvalidPolicy)
		}
		if err := rule.ValidateWithDefaults(s.Enforcement, s.Action); err != nil {
			return err
		}
		if err := addUniqueRuleID(rule.ID); err != nil {
			return err
		}
	}
	return nil
}

type QuotaPolicy struct {
	ID       PolicyID
	Name     string
	Revision Revision
	State    State
	PolicySpec
	CreatedAtMS int64
	UpdatedAtMS int64
}

func ValidatePolicyName(name string) error {
	if !utf8.ValidString(name) {
		return fmt.Errorf("%w: policy name must be valid UTF-8", ErrInvalidPolicy)
	}
	if utf8.RuneCountInString(name) > MaxPolicyNameLength || utf8.RuneCountInString(strings.TrimSpace(name)) > MaxPolicyNameLength {
		return fmt.Errorf("%w: policy name exceeds %d characters", ErrInvalidPolicy, MaxPolicyNameLength)
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return fmt.Errorf("%w: policy name must not contain control characters", ErrInvalidPolicy)
		}
	}
	return nil
}

func (p QuotaPolicy) Validate() error {
	if err := p.ID.Validate(); err != nil {
		return err
	}
	if err := ValidatePolicyName(p.Name); err != nil {
		return err
	}
	if p.Revision < 1 || p.Revision > math.MaxInt64 {
		return fmt.Errorf("%w: revision out of range", ErrInvalidPolicy)
	}
	if p.State != StateActive && p.State != StateDisabled {
		return fmt.Errorf("%w: unsupported state %q", ErrInvalidPolicy, p.State)
	}
	if p.CreatedAtMS <= 0 || p.UpdatedAtMS < p.CreatedAtMS {
		return fmt.Errorf("%w: invalid timestamps", ErrInvalidPolicy)
	}
	return p.PolicySpec.Validate()
}

// PolicyBinding has one stable slot per Canonical APIKeyID. It contains no
// source key, alias, runtime identity, or credential information.
type PolicyBinding struct {
	APIKeyID    identity.APIKeyID
	PolicyID    PolicyID
	Revision    Revision
	Enabled     bool
	CreatedAtMS int64
	UpdatedAtMS int64
}

func (b PolicyBinding) Validate() error {
	if err := b.APIKeyID.Validate(); err != nil {
		return err
	}
	if err := b.PolicyID.Validate(); err != nil {
		return err
	}
	if b.Revision < 1 || b.Revision > math.MaxInt64 || b.CreatedAtMS <= 0 || b.UpdatedAtMS < b.CreatedAtMS {
		return ErrInvalidBinding
	}
	return nil
}
