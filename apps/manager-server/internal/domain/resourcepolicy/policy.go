package resourcepolicy

import (
	"errors"
	"fmt"
	"math"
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

const (
	StateActive   State = "active"
	StateDisabled State = "disabled"

	EnforcementObserved Enforcement = "observed"
	EnforcementHard     Enforcement = "hard"

	ActionNotify Action = "notify"
	ActionReject Action = "reject"

	DurabilityNone         Durability = "none"
	DurabilityRuntimeLocal Durability = "runtime_local"
	DurabilityCrashDurable Durability = "crash_durable"

	ModelAccessAllowlist ModelAccessMode = "allowlist"
	ModelAccessDenylist  ModelAccessMode = "denylist"

	MetricRequest Metric = "request"
	MetricToken   Metric = "token"
	MetricCost    Metric = "cost" // limit_value is in micro-USD (1 USD = 1,000,000).

	WindowRolling WindowKind = "rolling"
	WindowFixed   WindowKind = "fixed"

	MaxWindowDurationMS        int64 = 366 * 24 * 60 * 60 * 1000
	MaxCalendarMonths          int64 = 12
	MaxRulesV2                 int   = 16
	MaxPolicyNameLength        int   = 128
	MaxTrafficRequestBodyBytes int64 = 512 << 20
	MaxHardRollingRequestLimit int64 = 10_000
	MaxModelAccessEntries      int   = 256
	MaxModelNameLength         int   = 128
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
	default:
		return fmt.Errorf("%w: unknown window kind %q", ErrInvalidPolicy, w.Kind)
	}
	return nil
}

type QuotaRule struct {
	ID          RuleID
	Metric      Metric
	LimitValue  int64
	Window      WindowSpec
	Enforcement Enforcement
	Action      Action
	Durability  Durability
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

// TrafficSpec carries per-key ingress traffic limits enforced at the gateway
// boundary (CG-03). All limit fields are non-negative; zero disables that limit.
type TrafficSpec struct {
	RPM                 int    `json:"rpm,omitempty"`
	Burst               int    `json:"burst,omitempty"`
	MaxConcurrent       int    `json:"maxConcurrent,omitempty"`
	MaxRequestBodyBytes int64  `json:"maxRequestBodyBytes,omitempty"`
	RPMRuleID           RuleID `json:"rpmRuleId,omitempty"`
	ConcurrencyRuleID   RuleID `json:"concurrencyRuleId,omitempty"`
	BodySizeRuleID      RuleID `json:"bodySizeRuleId,omitempty"`
}

func (t *TrafficSpec) IsZero() bool {
	return t == nil || (t.RPM == 0 && t.Burst == 0 && t.MaxConcurrent == 0 && t.MaxRequestBodyBytes == 0 &&
		t.RPMRuleID == "" && t.ConcurrencyRuleID == "" && t.BodySizeRuleID == "")
}

func (t *TrafficSpec) HasLimits() bool {
	return t != nil && (t.RPM > 0 || t.Burst > 0 || t.MaxConcurrent > 0 || t.MaxRequestBodyBytes > 0)
}

func (t *TrafficSpec) RuleIDs() []RuleID {
	if t == nil {
		return nil
	}
	ids := make([]RuleID, 0, 3)
	if t.RPMRuleID != "" {
		ids = append(ids, t.RPMRuleID)
	}
	if t.ConcurrencyRuleID != "" {
		ids = append(ids, t.ConcurrencyRuleID)
	}
	if t.BodySizeRuleID != "" {
		ids = append(ids, t.BodySizeRuleID)
	}
	return ids
}

func (t TrafficSpec) Validate() error {
	if t.RPM < 0 || t.Burst < 0 || t.MaxConcurrent < 0 || t.MaxRequestBodyBytes < 0 {
		return fmt.Errorf("%w: traffic limits must be non-negative", ErrInvalidPolicy)
	}
	if t.Burst > 0 && t.RPM <= 0 {
		return fmt.Errorf("%w: traffic burst requires positive rpm", ErrInvalidPolicy)
	}
	if t.MaxRequestBodyBytes > MaxTrafficRequestBodyBytes {
		return fmt.Errorf("%w: maxRequestBodyBytes exceeds %d bytes", ErrInvalidPolicy, MaxTrafficRequestBodyBytes)
	}
	if t.RPMRuleID != "" && t.RPM == 0 {
		return fmt.Errorf("%w: rpmRuleId requires positive rpm", ErrInvalidPolicy)
	}
	if t.ConcurrencyRuleID != "" && t.MaxConcurrent == 0 {
		return fmt.Errorf("%w: concurrencyRuleId requires positive maxConcurrent", ErrInvalidPolicy)
	}
	if t.BodySizeRuleID != "" && t.MaxRequestBodyBytes == 0 {
		return fmt.Errorf("%w: bodySizeRuleId requires positive maxRequestBodyBytes", ErrInvalidPolicy)
	}
	seen := make(map[RuleID]bool, 3)
	for _, id := range []RuleID{t.RPMRuleID, t.ConcurrencyRuleID, t.BodySizeRuleID} {
		if id == "" {
			continue
		}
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

type PolicySpec struct {
	Enforcement Enforcement
	Action      Action
	Rules       []QuotaRule
	Traffic     *TrafficSpec
	ModelAccess *ModelAccessSpec
}

// IsV2 reports whether the specification uses v2 RuleID / TrafficSpec / ModelAccessSpec semantics.
func (s PolicySpec) IsV2() bool {
	if s.Traffic != nil || s.ModelAccess != nil {
		return true
	}
	for _, rule := range s.Rules {
		if rule.ID != "" {
			return true
		}
	}
	return false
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
	if withID == 0 && s.Traffic == nil && s.ModelAccess == nil {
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
	// v2 validation: RuleID-addressed rules, TrafficSpec, and/or ModelAccessSpec.
	seenRuleIDs := make(map[RuleID]bool, len(s.Rules)+4)
	if s.Traffic != nil {
		if err := s.Traffic.Validate(); err != nil {
			return err
		}
		for _, id := range s.Traffic.RuleIDs() {
			seenRuleIDs[id] = true
		}
	}
	if s.ModelAccess != nil {
		if err := s.ModelAccess.Validate(); err != nil {
			return err
		}
		if seenRuleIDs[s.ModelAccess.RuleID] {
			return fmt.Errorf("%w: duplicate rule_id %q", ErrInvalidPolicy, s.ModelAccess.RuleID)
		}
		seenRuleIDs[s.ModelAccess.RuleID] = true
	}
	if len(s.Rules) > MaxRulesV2 {
		return fmt.Errorf("%w: at most %d quota rules are supported", ErrInvalidPolicy, MaxRulesV2)
	}
	hasTraffic := s.Traffic != nil && s.Traffic.HasLimits()
	hasModelAccess := s.ModelAccess != nil
	if len(s.Rules) == 0 && !hasTraffic && !hasModelAccess {
		return fmt.Errorf("%w: policy must define at least one quota rule, traffic limit, or model access rule", ErrInvalidPolicy)
	}
	for _, rule := range s.Rules {
		if rule.ID == "" {
			return fmt.Errorf("%w: v2 quota rule requires a valid RuleID", ErrInvalidPolicy)
		}
		if err := rule.ValidateWithDefaults(s.Enforcement, s.Action); err != nil {
			return err
		}
		if seenRuleIDs[rule.ID] {
			return fmt.Errorf("%w: duplicate rule_id %q", ErrInvalidPolicy, rule.ID)
		}
		seenRuleIDs[rule.ID] = true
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
