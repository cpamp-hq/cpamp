package resourcepolicy

import (
	"errors"
	"strings"
	"testing"
)

func s3RuleID(t *testing.T) RuleID {
	t.Helper()
	id, err := NewRuleID()
	if err != nil {
		t.Fatalf("NewRuleID: %v", err)
	}
	return id
}

func TestStage3FC01EnforcementDurabilityMetricMatrix(t *testing.T) {
	rolling5h := WindowSpec{Kind: WindowRolling, DurationMS: new(int64(5 * 60 * 60 * 1000))}
	fixed24h := WindowSpec{Kind: WindowFixed, DurationMS: new(int64(24 * 60 * 60 * 1000)), AnchorAtMS: new(int64(1700000000000))}
	r1 := s3RuleID(t)
	r2 := s3RuleID(t)
	r3 := s3RuleID(t)

	validCases := []struct {
		name string
		rule QuotaRule
	}{
		{
			name: "observed default empty fields request",
			rule: QuotaRule{ID: r1, Metric: MetricRequest, LimitValue: 100, Window: rolling5h},
		},
		{
			name: "observed explicit fields token",
			rule: QuotaRule{ID: r1, Metric: MetricToken, LimitValue: 10000, Window: rolling5h, Enforcement: EnforcementObserved, Action: ActionNotify, Durability: DurabilityNone},
		},
		{
			name: "observed explicit fields cost",
			rule: QuotaRule{ID: r1, Metric: MetricCost, LimitValue: 500000, Window: fixed24h, Enforcement: EnforcementObserved, Action: ActionNotify, Durability: DurabilityNone},
		},
		{
			name: "hard request reject runtime_local rolling",
			rule: QuotaRule{ID: r1, Metric: MetricRequest, LimitValue: 100, Window: rolling5h, Enforcement: EnforcementHard, Action: ActionReject, Durability: DurabilityRuntimeLocal},
		},
		{
			name: "hard request reject crash_durable fixed",
			rule: QuotaRule{ID: r1, Metric: MetricRequest, LimitValue: 500, Window: fixed24h, Enforcement: EnforcementHard, Action: ActionReject, Durability: DurabilityCrashDurable},
		},
		{
			name: "hard rolling runtime_local at exact MaxHardRollingRequestLimit boundary",
			rule: QuotaRule{ID: r1, Metric: MetricRequest, LimitValue: MaxHardRollingRequestLimit, Window: rolling5h, Enforcement: EnforcementHard, Action: ActionReject, Durability: DurabilityRuntimeLocal},
		},
		{
			name: "hard rolling crash_durable at exact MaxHardRollingRequestLimit boundary",
			rule: QuotaRule{ID: r1, Metric: MetricRequest, LimitValue: MaxHardRollingRequestLimit, Window: rolling5h, Enforcement: EnforcementHard, Action: ActionReject, Durability: DurabilityCrashDurable},
		},
		{
			name: "hard fixed runtime_local above rolling cap",
			rule: QuotaRule{ID: r1, Metric: MetricRequest, LimitValue: 1_000_000, Window: fixed24h, Enforcement: EnforcementHard, Action: ActionReject, Durability: DurabilityRuntimeLocal},
		},
		{
			name: "hard fixed crash_durable above rolling cap",
			rule: QuotaRule{ID: r1, Metric: MetricRequest, LimitValue: 1_000_000, Window: fixed24h, Enforcement: EnforcementHard, Action: ActionReject, Durability: DurabilityCrashDurable},
		},
		{
			name: "observed rolling request above hard rolling cap",
			rule: QuotaRule{ID: r1, Metric: MetricRequest, LimitValue: 1_000_000, Window: rolling5h, Enforcement: EnforcementObserved, Action: ActionNotify, Durability: DurabilityNone},
		},
		{
			name: "observed rolling token above hard rolling cap",
			rule: QuotaRule{ID: r1, Metric: MetricToken, LimitValue: 1_000_000, Window: rolling5h, Enforcement: EnforcementObserved, Action: ActionNotify, Durability: DurabilityNone},
		},
	}
	for _, tc := range validCases {
		t.Run("valid/"+tc.name, func(t *testing.T) {
			if err := tc.rule.Validate(); err != nil {
				t.Fatalf("rule.Validate() = %v, want nil", err)
			}
			spec := PolicySpec{Enforcement: EnforcementObserved, Action: ActionNotify, Rules: []QuotaRule{tc.rule}}
			if err := spec.Validate(); err != nil {
				t.Fatalf("spec.Validate() = %v, want nil", err)
			}
		})
	}

	invalidCases := []struct {
		name string
		rule QuotaRule
	}{
		{
			name: "hard token runtime_local forbidden (QU-10 HOLD)",
			rule: QuotaRule{ID: r1, Metric: MetricToken, LimitValue: 1000, Window: rolling5h, Enforcement: EnforcementHard, Action: ActionReject, Durability: DurabilityRuntimeLocal},
		},
		{
			name: "hard token crash_durable forbidden (QU-10 HOLD)",
			rule: QuotaRule{ID: r1, Metric: MetricToken, LimitValue: 1000, Window: fixed24h, Enforcement: EnforcementHard, Action: ActionReject, Durability: DurabilityCrashDurable},
		},
		{
			name: "hard cost runtime_local forbidden",
			rule: QuotaRule{ID: r1, Metric: MetricCost, LimitValue: 1000, Window: rolling5h, Enforcement: EnforcementHard, Action: ActionReject, Durability: DurabilityRuntimeLocal},
		},
		{
			name: "hard cost crash_durable forbidden",
			rule: QuotaRule{ID: r1, Metric: MetricCost, LimitValue: 1000, Window: fixed24h, Enforcement: EnforcementHard, Action: ActionReject, Durability: DurabilityCrashDurable},
		},
		{
			name: "hard request with notify action rejected",
			rule: QuotaRule{ID: r1, Metric: MetricRequest, LimitValue: 100, Window: rolling5h, Enforcement: EnforcementHard, Action: ActionNotify, Durability: DurabilityRuntimeLocal},
		},
		{
			name: "hard request with empty action (defaults notify) rejected",
			rule: QuotaRule{ID: r1, Metric: MetricRequest, LimitValue: 100, Window: rolling5h, Enforcement: EnforcementHard, Durability: DurabilityRuntimeLocal},
		},
		{
			name: "hard request with none durability rejected",
			rule: QuotaRule{ID: r1, Metric: MetricRequest, LimitValue: 100, Window: rolling5h, Enforcement: EnforcementHard, Action: ActionReject, Durability: DurabilityNone},
		},
		{
			name: "hard request with empty durability (defaults none) rejected",
			rule: QuotaRule{ID: r1, Metric: MetricRequest, LimitValue: 100, Window: rolling5h, Enforcement: EnforcementHard, Action: ActionReject},
		},
		{
			name: "hard request with unknown durability rejected",
			rule: QuotaRule{ID: r1, Metric: MetricRequest, LimitValue: 100, Window: rolling5h, Enforcement: EnforcementHard, Action: ActionReject, Durability: Durability("memory")},
		},
		{
			name: "hard request without RuleID (v1) rejected",
			rule: QuotaRule{Metric: MetricRequest, LimitValue: 100, Window: rolling5h, Enforcement: EnforcementHard, Action: ActionReject, Durability: DurabilityRuntimeLocal},
		},
		{
			name: "observed request with reject action rejected",
			rule: QuotaRule{ID: r1, Metric: MetricRequest, LimitValue: 100, Window: rolling5h, Enforcement: EnforcementObserved, Action: ActionReject, Durability: DurabilityNone},
		},
		{
			name: "empty enforcement with reject action rejected",
			rule: QuotaRule{ID: r1, Metric: MetricRequest, LimitValue: 100, Window: rolling5h, Action: ActionReject},
		},
		{
			name: "observed request with runtime_local durability rejected",
			rule: QuotaRule{ID: r1, Metric: MetricRequest, LimitValue: 100, Window: rolling5h, Enforcement: EnforcementObserved, Action: ActionNotify, Durability: DurabilityRuntimeLocal},
		},
		{
			name: "observed request with crash_durable durability rejected",
			rule: QuotaRule{ID: r1, Metric: MetricRequest, LimitValue: 100, Window: rolling5h, Enforcement: EnforcementObserved, Action: ActionNotify, Durability: DurabilityCrashDurable},
		},
		{
			name: "empty enforcement with runtime_local durability rejected",
			rule: QuotaRule{ID: r1, Metric: MetricRequest, LimitValue: 100, Window: rolling5h, Durability: DurabilityRuntimeLocal},
		},
		{
			name: "unknown enforcement soft rejected",
			rule: QuotaRule{ID: r1, Metric: MetricRequest, LimitValue: 100, Window: rolling5h, Enforcement: Enforcement("soft"), Action: ActionReject, Durability: DurabilityRuntimeLocal},
		},
	}
	for _, tc := range invalidCases {
		t.Run("invalid/"+tc.name, func(t *testing.T) {
			if err := tc.rule.Validate(); !errors.Is(err, ErrInvalidPolicy) {
				t.Fatalf("rule.Validate() = %v, want ErrInvalidPolicy", err)
			}
			spec := PolicySpec{Enforcement: EnforcementObserved, Action: ActionNotify, Rules: []QuotaRule{tc.rule}}
			if err := spec.Validate(); !errors.Is(err, ErrInvalidPolicy) {
				t.Fatalf("spec.Validate() = %v, want ErrInvalidPolicy", err)
			}
		})
	}

	// Mixed policy with observed + hard(runtime_local) + hard(crash_durable) + traffic + modelAccess is valid.
	mixed := PolicySpec{
		Enforcement: EnforcementObserved,
		Action:      ActionNotify,
		Rules: []QuotaRule{
			{ID: r1, Metric: MetricToken, LimitValue: 100000, Window: fixed24h, Enforcement: EnforcementObserved, Action: ActionNotify, Durability: DurabilityNone},
			{ID: r2, Metric: MetricRequest, LimitValue: 50, Window: rolling5h, Enforcement: EnforcementHard, Action: ActionReject, Durability: DurabilityRuntimeLocal},
			{ID: r3, Metric: MetricRequest, LimitValue: 200, Window: fixed24h, Enforcement: EnforcementHard, Action: ActionReject, Durability: DurabilityCrashDurable},
		},
		Traffic: &TrafficSpec{
			RPM:       60,
			RPMRuleID: s3RuleID(t),
		},
		ModelAccess: &ModelAccessSpec{
			RuleID:               s3RuleID(t),
			Mode:                 ModelAccessAllowlist,
			Models:               []string{"gpt-6-astra", "claude-4-sonnet"},
			DenyReservedPrefixes: true,
		},
	}
	if err := mixed.Validate(); err != nil {
		t.Fatalf("mixed stage3 spec Validate() = %v", err)
	}
}

func TestStage3HardRollingRequestLimitCeiling(t *testing.T) {
	if MaxHardRollingRequestLimit != 10_000 {
		t.Fatalf("MaxHardRollingRequestLimit = %d, want 10000", MaxHardRollingRequestLimit)
	}
	rolling5h := WindowSpec{Kind: WindowRolling, DurationMS: new(int64(5 * 60 * 60 * 1000))}
	r1 := s3RuleID(t)
	for _, dur := range []Durability{DurabilityRuntimeLocal, DurabilityCrashDurable} {
		okRule := QuotaRule{
			ID: r1, Metric: MetricRequest, LimitValue: MaxHardRollingRequestLimit,
			Window: rolling5h, Enforcement: EnforcementHard, Action: ActionReject, Durability: dur,
		}
		if err := okRule.Validate(); err != nil {
			t.Fatalf("hard rolling %s at ceiling %d rejected: %v", dur, MaxHardRollingRequestLimit, err)
		}
		overRule := okRule
		overRule.LimitValue = MaxHardRollingRequestLimit + 1
		if err := overRule.Validate(); !errors.Is(err, ErrInvalidPolicy) {
			t.Fatalf("hard rolling %s at %d err = %v, want ErrInvalidPolicy", dur, overRule.LimitValue, err)
		}
	}
}

func TestStage3ModelAccessSpecValidationAndCombinations(t *testing.T) {
	maRuleID := s3RuleID(t)
	rpmRuleID := s3RuleID(t)
	quotaRuleID := s3RuleID(t)

	// Valid ModelAccess-only policy (allowlist, denylist, empty models with denyReservedPrefixes).
	for _, ma := range []*ModelAccessSpec{
		{RuleID: maRuleID, Mode: ModelAccessAllowlist, Models: []string{"gpt-6-astra", "claude-4-sonnet"}, DenyReservedPrefixes: true},
		{RuleID: maRuleID, Mode: ModelAccessDenylist, Models: []string{"legacy-model"}, DenyReservedPrefixes: false},
		{RuleID: maRuleID, Mode: ModelAccessDenylist, Models: []string{}, DenyReservedPrefixes: true},
		{RuleID: maRuleID, Mode: ModelAccessAllowlist, Models: []string{strings.Repeat("a", MaxModelNameLength)}, DenyReservedPrefixes: false},
	} {
		spec := PolicySpec{Enforcement: EnforcementObserved, Action: ActionNotify, ModelAccess: ma}
		if !spec.IsV2() {
			t.Fatalf("ModelAccess-only spec must report IsV2()=true")
		}
		if err := spec.Validate(); err != nil {
			t.Fatalf("valid modelAccess spec %+v failed: %v", ma, err)
		}
	}

	// Exact boundary: 256 unique models allowed, 257 rejected.
	maxModels := make([]string, MaxModelAccessEntries)
	for i := range maxModels {
		maxModels[i] = "model-" + strings.Repeat("0", 3) + string(rune('a'+i%26)) + string(rune('a'+(i/26)%26))
	}
	if err := (ModelAccessSpec{RuleID: maRuleID, Mode: ModelAccessAllowlist, Models: maxModels}).Validate(); err != nil {
		t.Fatalf("256 unique models failed: %v", err)
	}
	tooMany := append(append([]string{}, maxModels...), "model-overflow")
	if err := (ModelAccessSpec{RuleID: maRuleID, Mode: ModelAccessAllowlist, Models: tooMany}).Validate(); !errors.Is(err, ErrInvalidPolicy) {
		t.Fatalf("257 models err = %v, want ErrInvalidPolicy", err)
	}

	invalidMA := []struct {
		name string
		ma   ModelAccessSpec
	}{
		{"missing ruleID", ModelAccessSpec{Mode: ModelAccessAllowlist, Models: []string{"gpt-6"}}},
		{"malformed ruleID", ModelAccessSpec{RuleID: "not-hex", Mode: ModelAccessAllowlist, Models: []string{"gpt-6"}}},
		{"invalid mode", ModelAccessSpec{RuleID: maRuleID, Mode: ModelAccessMode("blocklist"), Models: []string{"gpt-6"}}},
		{"empty model entry", ModelAccessSpec{RuleID: maRuleID, Mode: ModelAccessAllowlist, Models: []string{""}}},
		{"leading whitespace", ModelAccessSpec{RuleID: maRuleID, Mode: ModelAccessAllowlist, Models: []string{" gpt-6"}}},
		{"trailing whitespace", ModelAccessSpec{RuleID: maRuleID, Mode: ModelAccessAllowlist, Models: []string{"gpt-6 "}}},
		{"control char newline", ModelAccessSpec{RuleID: maRuleID, Mode: ModelAccessAllowlist, Models: []string{"gpt-6\n"}}},
		{"control char tab", ModelAccessSpec{RuleID: maRuleID, Mode: ModelAccessAllowlist, Models: []string{"gpt\t6"}}},
		{"control char nul", ModelAccessSpec{RuleID: maRuleID, Mode: ModelAccessAllowlist, Models: []string{"gpt\x006"}}},
		{"exceeds 128 bytes", ModelAccessSpec{RuleID: maRuleID, Mode: ModelAccessAllowlist, Models: []string{strings.Repeat("x", MaxModelNameLength+1)}}},
		{"duplicate entries", ModelAccessSpec{RuleID: maRuleID, Mode: ModelAccessAllowlist, Models: []string{"gpt-6", "gpt-6"}}},
		{"invalid utf8", ModelAccessSpec{RuleID: maRuleID, Mode: ModelAccessAllowlist, Models: []string{string([]byte{0xff, 0xfe})}}},
		{"case-folded duplicate allowlist", ModelAccessSpec{RuleID: maRuleID, Mode: ModelAccessAllowlist, Models: []string{"gpt-5.4", "GPT-5.4"}}},
		{"case-folded duplicate denylist", ModelAccessSpec{RuleID: maRuleID, Mode: ModelAccessDenylist, Models: []string{"Claude-4-Sonnet", "claude-4-sonnet"}}},
	}
	for _, tc := range invalidMA {
		t.Run("invalidMA/"+tc.name, func(t *testing.T) {
			if err := tc.ma.Validate(); !errors.Is(err, ErrInvalidPolicy) {
				t.Fatalf("ModelAccessSpec.Validate() = %v, want ErrInvalidPolicy", err)
			}
		})
	}

	// RuleID collisions between ModelAccess and Rules or Traffic must fail.
	collisionWithRule := PolicySpec{
		Enforcement: EnforcementObserved,
		Action:      ActionNotify,
		Rules: []QuotaRule{
			{ID: quotaRuleID, Metric: MetricRequest, LimitValue: 10, Window: WindowSpec{Kind: WindowRolling, DurationMS: new(int64(60_000))}},
		},
		ModelAccess: &ModelAccessSpec{
			RuleID: quotaRuleID,
			Mode:   ModelAccessAllowlist,
			Models: []string{"gpt-6"},
		},
	}
	if err := collisionWithRule.Validate(); !errors.Is(err, ErrInvalidPolicy) {
		t.Fatalf("ModelAccess colliding with QuotaRule ID: err = %v, want ErrInvalidPolicy", err)
	}

	collisionWithTraffic := PolicySpec{
		Enforcement: EnforcementObserved,
		Action:      ActionNotify,
		Traffic:     &TrafficSpec{RPM: 60, RPMRuleID: rpmRuleID},
		ModelAccess: &ModelAccessSpec{
			RuleID: rpmRuleID,
			Mode:   ModelAccessDenylist,
			Models: []string{"legacy"},
		},
	}
	if err := collisionWithTraffic.Validate(); !errors.Is(err, ErrInvalidPolicy) {
		t.Fatalf("ModelAccess colliding with Traffic RuleID: err = %v, want ErrInvalidPolicy", err)
	}

	// ModelAccess with v1 rule (empty RuleID) must fail.
	mixedV1RuleWithModelAccess := PolicySpec{
		Enforcement: EnforcementObserved,
		Action:      ActionNotify,
		Rules: []QuotaRule{
			{Metric: MetricRequest, LimitValue: 10, Window: WindowSpec{Kind: WindowRolling, DurationMS: new(int64(60_000))}},
		},
		ModelAccess: &ModelAccessSpec{
			RuleID: maRuleID,
			Mode:   ModelAccessAllowlist,
			Models: []string{"gpt-6"},
		},
	}
	if err := mixedV1RuleWithModelAccess.Validate(); !errors.Is(err, ErrInvalidPolicy) {
		t.Fatalf("ModelAccess with empty RuleID quota rule: err = %v, want ErrInvalidPolicy", err)
	}

	// Traffic + ModelAccess without quota rules is valid.
	trafficAndMA := PolicySpec{
		Enforcement: EnforcementObserved,
		Action:      ActionNotify,
		Traffic:     &TrafficSpec{RPM: 60, RPMRuleID: rpmRuleID},
		ModelAccess: &ModelAccessSpec{RuleID: maRuleID, Mode: ModelAccessAllowlist, Models: []string{"gpt-6"}},
	}
	if err := trafficAndMA.Validate(); err != nil {
		t.Fatalf("Traffic + ModelAccess spec failed: %v", err)
	}

	// All three empty fails.
	allEmpty := PolicySpec{Enforcement: EnforcementObserved, Action: ActionNotify}
	if err := allEmpty.Validate(); !errors.Is(err, ErrInvalidPolicy) {
		t.Fatalf("all-empty spec err = %v, want ErrInvalidPolicy", err)
	}
}
