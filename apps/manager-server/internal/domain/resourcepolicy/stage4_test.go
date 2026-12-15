package resourcepolicy

import (
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/identity"
)

func TestStage4CanonicalizeRequestedModel(t *testing.T) {
	reverse := func(s string) string {
		r := []rune(s)
		for i, j := 0, len(r)-1; i < j; i, j = i+1, j-1 {
			r[i], r[j] = r[j], r[i]
		}
		return string(r)
	}

	validCases := []struct {
		raw  string
		want string
	}{
		{"gpt-4o", "gpt-4o"},
		{"  GPT-4o (high) ", "gpt-4o"},
		{"models/models/Gemini-2.5-Pro(medium)", "gemini-2.5-pro"},
		{"claude-fable-5-dd-" + reverse("claude-4-sonnet(low)"), "claude-4-sonnet"},
		{"claude-fable-5-dd-" + reverse("claude-4-sonnet (low)"), "claude-4-sonnet"},
		{"claude-fable-5-dd-" + reverse("models/Claude-4-Opus"), "claude-4-opus"},
		{"openai/gpt-image-1.5", "gpt-image-1.5"},
		{"xai/grok-imagine-image-2.0(high)", "grok-imagine-image-2.0"},
		{"tts-1", "grok-tts"},
		{"xai/tts-1-hd", "grok-tts"},
		{"grok/gpt-4o-mini-tts", "grok-tts"},
		{"x-ai/grok-voice-tts-1.0", "grok-voice-tts-1.0"},
		{"openai/gpt-4o", "openai/gpt-4o"},
	}
	for _, tc := range validCases {
		got, err := CanonicalizeRequestedModel(tc.raw)
		if err != nil {
			t.Fatalf("CanonicalizeRequestedModel(%q) unexpected error: %v", tc.raw, err)
		}
		if got != tc.want {
			t.Fatalf("CanonicalizeRequestedModel(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}

	invalidCases := []string{
		"",
		"   ",
		"auto",
		"AUTO(high)",
		"models/auto",
		"xai/auto",
		"claude-fable-5-dd-" + reverse("auto"),
		"cpamp/internal",
		"CPAMP/secret",
		"models/cpamp/foo",
		"claude-fable-5-dd-" + reverse("cpamp/hidden"),
		"gpt-4o(high)(low)",
		"(high)",
		"models/",
		"foo\nbar",
		"/gpt-4o",
		"gpt-4o/",
		"a//b",
		strings.Repeat("a", MaxModelSelectorLength+1),
		"models/" + strings.Repeat("a", MaxModelSelectorLength) + "(high)",
		"gpt-4o (//)",
		`gpt-4o (\)`,
		"claude-fable-5-dd-)//( o4-tpg",
		"\ngpt-4o",
		"\tgpt-4o",
		"gpt 4o",
		"gpt 4o (high)",
		"claude-fable-5-dd-" + reverse("gpt 4o"),
	}
	for _, raw := range invalidCases {
		if got, err := CanonicalizeRequestedModel(raw); err == nil {
			t.Fatalf("CanonicalizeRequestedModel(%q) = %q, want error", raw, got)
		}
	}
}

func TestStage4FC01SoftAndHardMatrix(t *testing.T) {
	r1, _ := NewRuleID()
	r2, _ := NewRuleID()
	dur := int64(3_600_000)

	// Valid soft rules: request and token with action=reject and durability=none.
	for _, metric := range []Metric{MetricRequest, MetricToken} {
		rule := QuotaRule{
			ID:            r1,
			Metric:        metric,
			LimitValue:    1000,
			Window:        WindowSpec{Kind: WindowRolling, DurationMS: &dur},
			ModelSelector: "gpt-4o",
			Enforcement:   EnforcementSoft,
			Action:        ActionReject,
			Durability:    DurabilityNone,
		}
		if err := rule.Validate(); err != nil {
			t.Fatalf("valid soft %s rule failed: %v", metric, err)
		}
	}

	// Invalid soft rules: cost, non-reject, non-none durability, missing RuleID, non-canonical modelSelector.
	invalidRules := []struct {
		name string
		rule QuotaRule
	}{
		{"soft_cost", QuotaRule{ID: r1, Metric: MetricCost, LimitValue: 100, Window: WindowSpec{Kind: WindowRolling, DurationMS: &dur}, Enforcement: EnforcementSoft, Action: ActionReject, Durability: DurabilityNone}},
		{"soft_notify", QuotaRule{ID: r1, Metric: MetricToken, LimitValue: 100, Window: WindowSpec{Kind: WindowRolling, DurationMS: &dur}, Enforcement: EnforcementSoft, Action: ActionNotify, Durability: DurabilityNone}},
		{"soft_runtime_local", QuotaRule{ID: r1, Metric: MetricToken, LimitValue: 100, Window: WindowSpec{Kind: WindowRolling, DurationMS: &dur}, Enforcement: EnforcementSoft, Action: ActionReject, Durability: DurabilityRuntimeLocal}},
		{"soft_crash_durable", QuotaRule{ID: r1, Metric: MetricRequest, LimitValue: 100, Window: WindowSpec{Kind: WindowRolling, DurationMS: &dur}, Enforcement: EnforcementSoft, Action: ActionReject, Durability: DurabilityCrashDurable}},
		{"soft_missing_id", QuotaRule{Metric: MetricToken, LimitValue: 100, Window: WindowSpec{Kind: WindowRolling, DurationMS: &dur}, Enforcement: EnforcementSoft, Action: ActionReject, Durability: DurabilityNone}},
		{"hard_token", QuotaRule{ID: r2, Metric: MetricToken, LimitValue: 100, Window: WindowSpec{Kind: WindowRolling, DurationMS: &dur}, Enforcement: EnforcementHard, Action: ActionReject, Durability: DurabilityRuntimeLocal}},
		{"hard_cost", QuotaRule{ID: r2, Metric: MetricCost, LimitValue: 100, Window: WindowSpec{Kind: WindowRolling, DurationMS: &dur}, Enforcement: EnforcementHard, Action: ActionReject, Durability: DurabilityCrashDurable}},
		{"non_canonical_model_selector", QuotaRule{ID: r1, Metric: MetricToken, LimitValue: 100, Window: WindowSpec{Kind: WindowRolling, DurationMS: &dur}, ModelSelector: "GPT-4o(high)", Enforcement: EnforcementSoft, Action: ActionReject, Durability: DurabilityNone}},
		{"auto_model_selector", QuotaRule{ID: r1, Metric: MetricToken, LimitValue: 100, Window: WindowSpec{Kind: WindowRolling, DurationMS: &dur}, ModelSelector: "auto", Enforcement: EnforcementSoft, Action: ActionReject, Durability: DurabilityNone}},
	}
	for _, tc := range invalidRules {
		if err := tc.rule.Validate(); !errors.Is(err, ErrInvalidPolicy) {
			t.Fatalf("%s: err = %v, want ErrInvalidPolicy", tc.name, err)
		}
	}
}

func TestStage4LifetimeAndFirstUseWindows(t *testing.T) {
	dur := int64(24 * 60 * 60 * 1000)
	months := int64(1)
	anchor := int64(1_700_000_000_000)

	// Lifetime window resolves to [0, MaxInt64).
	lifetimeSpec := WindowSpec{Kind: WindowLifetime}
	if err := lifetimeSpec.Validate(); err != nil {
		t.Fatalf("lifetime Validate: %v", err)
	}
	w, started, err := ResolveWindowWithAnchor(lifetimeSpec, anchor+5000, 0)
	if err != nil || !started || w.StartMS != 0 || w.EndMS != math.MaxInt64 {
		t.Fatalf("lifetime ResolveWindowWithAnchor = (%+v, %v, %v), want ([0, MaxInt64), true, nil)", w, started, err)
	}
	if wLegacy, err := ResolveWindow(lifetimeSpec, anchor+5000); err != nil || wLegacy != w {
		t.Fatalf("lifetime ResolveWindow = (%+v, %v), want %+v", wLegacy, err, w)
	}

	// Invalid lifetime with duration/anchor.
	if err := (WindowSpec{Kind: WindowLifetime, DurationMS: &dur}).Validate(); err == nil {
		t.Fatalf("lifetime with duration should fail")
	}
	if err := (WindowSpec{Kind: WindowLifetime, AnchorAtMS: &anchor}).Validate(); err == nil {
		t.Fatalf("lifetime with anchor should fail")
	}

	// FirstUse duration window: unanchored vs anchored.
	firstUseDur := WindowSpec{Kind: WindowFirstUse, DurationMS: &dur}
	if err := firstUseDur.Validate(); err != nil {
		t.Fatalf("first_use duration Validate: %v", err)
	}
	w0, started0, err0 := ResolveWindowWithAnchor(firstUseDur, anchor+1000, 0)
	if err0 != nil || started0 || w0 != (ResolvedWindow{}) {
		t.Fatalf("unanchored first_use = (%+v, %v, %v), want (zero, false, nil)", w0, started0, err0)
	}
	if _, err := ResolveWindow(firstUseDur, anchor+1000); !errors.Is(err, ErrWindowUnresolvable) {
		t.Fatalf("ResolveWindow(first_use) without anchor = %v, want ErrWindowUnresolvable", err)
	}
	w1, started1, err1 := ResolveWindowWithAnchor(firstUseDur, anchor+5000, anchor)
	if err1 != nil || !started1 || w1.StartMS != anchor || w1.EndMS != anchor+dur {
		t.Fatalf("anchored first_use = (%+v, %v, %v), want ([%d, %d), true, nil)", w1, started1, err1, anchor, anchor+dur)
	}

	// FirstUse calendar window anchored to UTC.
	firstUseCal := WindowSpec{Kind: WindowFirstUse, CalendarMonths: &months, Timezone: "UTC"}
	if err := firstUseCal.Validate(); err != nil {
		t.Fatalf("first_use calendar Validate: %v", err)
	}
	jan15 := time.Date(2026, 1, 15, 8, 0, 0, 0, time.UTC).UnixMilli()
	feb02 := time.Date(2026, 2, 2, 0, 0, 0, 0, time.UTC).UnixMilli()
	feb15 := time.Date(2026, 2, 15, 8, 0, 0, 0, time.UTC).UnixMilli()
	wc, startedC, errC := ResolveWindowWithAnchor(firstUseCal, feb02, jan15)
	if errC != nil || !startedC || wc.StartMS != jan15 || wc.EndMS != feb15 {
		t.Fatalf("anchored first_use calendar = (%+v, %v, %v), want [%d, %d)", wc, startedC, errC, jan15, feb15)
	}

	// Invalid first_use with anchorAtMs pre-set.
	if err := (WindowSpec{Kind: WindowFirstUse, DurationMS: &dur, AnchorAtMS: &anchor}).Validate(); err == nil {
		t.Fatalf("first_use with anchorAtMs should fail")
	}
}

func TestStage4IPAccessEndpointAccessTrafficAndPoolValidation(t *testing.T) {
	rIP, _ := NewRuleID()
	rEP, _ := NewRuleID()
	rRPS, _ := NewRuleID()
	rWS, _ := NewRuleID()
	rMod, _ := NewRuleID()
	rQuota, _ := NewRuleID()
	pID, _ := NewPoolID()
	keyID, _ := identity.NewAPIKeyID()

	ipNorm, err := NormalizeIPAccessSpec(IPAccessSpec{
		RuleID: rIP,
		Mode:   IPAccessAllowlist,
		CIDRs:  []string{" 192.168.1.42/24 ", "10.0.0.5", "10.0.0.5/32", "2001:db8::1/64"},
	})
	if err != nil {
		t.Fatalf("NormalizeIPAccessSpec: %v", err)
	}
	if len(ipNorm.CIDRs) != 3 || ipNorm.CIDRs[0] != "192.168.1.0/24" || ipNorm.CIDRs[1] != "10.0.0.5" || ipNorm.CIDRs[2] != "2001:db8::/64" {
		t.Fatalf("unexpected normalized CIDRs: %+v", ipNorm.CIDRs)
	}
	if err := (IPAccessSpec{RuleID: rIP, Mode: IPAccessDenylist, CIDRs: nil}).Validate(); err == nil {
		t.Fatalf("empty ipAccess denylist should fail")
	}
	if err := (IPAccessSpec{RuleID: rIP, Mode: IPAccessAllowlist, CIDRs: nil}).Validate(); err != nil {
		t.Fatalf("empty ipAccess allowlist should be valid (deny-all): %v", err)
	}

	epNorm, err := NormalizeEndpointAccessSpec(EndpointAccessSpec{
		RuleID:                     rEP,
		Mode:                       EndpointAccessAllowlist,
		Protocols:                  []string{" OpenAI_Chat ", "openai_chat", "anthropic_messages"},
		Endpoints:                  []string{" /v1/chat/completions/ ", "/v1/realtime/*"},
		DenyUngovernedSpecialPaths: true,
	})
	if err != nil {
		t.Fatalf("NormalizeEndpointAccessSpec: %v", err)
	}
	if len(epNorm.Protocols) != 2 || epNorm.Endpoints[0] != "/v1/chat/completions" || epNorm.Endpoints[1] != "/v1/realtime/*" {
		t.Fatalf("unexpected normalized endpointAccess: %+v", epNorm)
	}
	for _, badPath := range []string{"v1/chat", "/v1/../secret", "/v1/./chat", "/v1/chat?foo=1", "/*", "/v1/%2fsecret", "/v1/%5csecret", "/v1/%00", "/v1/*/foo", "/v1/*/*", "/v1//chat"} {
		if err := (EndpointAccessSpec{RuleID: rEP, Mode: EndpointAccessAllowlist, Endpoints: []string{badPath}}).Validate(); err == nil {
			t.Fatalf("bad endpoint %q should fail validation", badPath)
		}
	}
	if err := (EndpointAccessSpec{RuleID: rEP, Mode: EndpointAccessAllowlist, Protocols: []string{"grpc_unknown"}}).Validate(); err == nil {
		t.Fatalf("unknown protocol should fail validation")
	}

	spec := PolicySpec{
		Enforcement: EnforcementObserved,
		Action:      ActionNotify,
		Rules: []QuotaRule{
			{ID: rQuota, Metric: MetricToken, LimitValue: 5000, Window: WindowSpec{Kind: WindowLifetime}, ModelSelector: "gpt-4o", Enforcement: EnforcementSoft, Action: ActionReject, Durability: DurabilityNone},
		},
		Traffic: &TrafficSpec{
			RPS:                 10,
			RPSBurst:            20,
			RPSRuleID:           rRPS,
			MaxWSConnections:    3,
			WSConnectionsRuleID: rWS,
			ModelLimits: []ModelTrafficSpec{
				{RuleID: rMod, Model: "gpt-4o", RPM: 60, Burst: 10},
			},
		},
		IPAccess:       &ipNorm,
		EndpointAccess: &epNorm,
	}
	if err := spec.Validate(); err != nil {
		t.Fatalf("PolicySpec Stage4 Validate: %v", err)
	}
	if len(spec.AllRuleIDs()) != 6 {
		t.Fatalf("AllRuleIDs len = %d, want 6", len(spec.AllRuleIDs()))
	}

	// Cross-field duplicate RuleID MUST fail.
	dupSpec := spec
	dupIP := ipNorm
	dupIP.RuleID = rRPS
	dupSpec.IPAccess = &dupIP
	if err := dupSpec.Validate(); !errors.Is(err, ErrInvalidPolicy) {
		t.Fatalf("duplicate RuleID across Traffic & IPAccess: err = %v, want ErrInvalidPolicy", err)
	}

	// Pool and PoolMembership validation.
	pool := SharedQuotaPool{
		ID:       pID,
		Name:     "Team Shared Pool",
		Revision: InitialRevision,
		State:    StateActive,
		Rules: []QuotaRule{
			{ID: rQuota, Metric: MetricToken, LimitValue: 100000, Window: WindowSpec{Kind: WindowLifetime}, Enforcement: EnforcementSoft, Action: ActionReject, Durability: DurabilityNone},
		},
		CreatedAtMS: 1000,
		UpdatedAtMS: 1000,
	}
	if err := pool.Validate(); err != nil {
		t.Fatalf("SharedQuotaPool.Validate: %v", err)
	}
	// Shared pools must reject non-enforceable observed rules and cost rules.
	obsPool := pool
	obsPool.Rules = []QuotaRule{
		{ID: rQuota, Metric: MetricRequest, LimitValue: 100, Window: WindowSpec{Kind: WindowLifetime}, Enforcement: EnforcementObserved, Action: ActionNotify, Durability: DurabilityNone},
	}
	if err := obsPool.Validate(); !errors.Is(err, ErrInvalidPolicy) {
		t.Fatalf("SharedQuotaPool.Validate observed rule = %v, want ErrInvalidPolicy", err)
	}
	costPool := pool
	costPool.Rules = []QuotaRule{
		{ID: rQuota, Metric: MetricCost, LimitValue: 100, Window: WindowSpec{Kind: WindowLifetime}, Enforcement: EnforcementSoft, Action: ActionReject, Durability: DurabilityNone},
	}
	if err := costPool.Validate(); !errors.Is(err, ErrInvalidPolicy) {
		t.Fatalf("SharedQuotaPool.Validate cost rule = %v, want ErrInvalidPolicy", err)
	}
	if err := (PoolMembership{PoolID: pID, APIKeyID: keyID, CreatedAtMS: 1000}).Validate(); err != nil {
		t.Fatalf("PoolMembership.Validate: %v", err)
	}
}
