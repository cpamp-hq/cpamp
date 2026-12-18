package resourcepolicy

import (
	"errors"
	"slices"
	"testing"
)

func TestStage5BTrafficQueueValidation(t *testing.T) {
	rConc, _ := NewRuleID()
	rMod, _ := NewRuleID()

	validPerKey := TrafficSpec{
		MaxConcurrent:     4,
		ConcurrencyRuleID: rConc,
		QueueMaxDepth:     32,
		QueueTimeoutMs:    5_000,
	}
	if err := validPerKey.Validate(); err != nil {
		t.Fatalf("valid per-key queue failed: %v", err)
	}
	if validPerKey.IsZero() || !validPerKey.HasLimits() {
		t.Fatalf("expected non-zero traffic with limits")
	}

	validViaModelConcurrency := TrafficSpec{
		QueueMaxDepth:  MaxQueueDepth,
		QueueTimeoutMs: MaxQueueTimeoutMS,
		ModelLimits: []ModelTrafficSpec{
			{RuleID: rMod, Model: "gpt-4o", MaxConcurrent: 2},
		},
	}
	if err := validViaModelConcurrency.Validate(); err != nil {
		t.Fatalf("valid model-concurrency queue failed: %v", err)
	}

	queueOnlyIsNotZero := TrafficSpec{QueueMaxDepth: 10}
	if queueOnlyIsNotZero.IsZero() {
		t.Fatal("TrafficSpec.IsZero must be false when QueueMaxDepth > 0")
	}
	if !queueOnlyIsNotZero.HasLimits() {
		t.Fatal("TrafficSpec.HasLimits must be true when QueueMaxDepth > 0")
	}
	timeoutOnlyIsNotZero := TrafficSpec{QueueTimeoutMs: 1000}
	if timeoutOnlyIsNotZero.IsZero() {
		t.Fatal("TrafficSpec.IsZero must be false when QueueTimeoutMs > 0")
	}
	if !timeoutOnlyIsNotZero.HasLimits() {
		t.Fatal("TrafficSpec.HasLimits must be true when QueueTimeoutMs > 0")
	}

	invalidCases := []struct {
		name string
		spec TrafficSpec
	}{
		{"negative depth", TrafficSpec{MaxConcurrent: 2, ConcurrencyRuleID: rConc, QueueMaxDepth: -1, QueueTimeoutMs: 1000}},
		{"negative timeout", TrafficSpec{MaxConcurrent: 2, ConcurrencyRuleID: rConc, QueueMaxDepth: 4, QueueTimeoutMs: -1}},
		{"depth without timeout", TrafficSpec{MaxConcurrent: 2, ConcurrencyRuleID: rConc, QueueMaxDepth: 4}},
		{"timeout without depth", TrafficSpec{MaxConcurrent: 2, ConcurrencyRuleID: rConc, QueueTimeoutMs: 1000}},
		{"depth exceeds max", TrafficSpec{MaxConcurrent: 2, ConcurrencyRuleID: rConc, QueueMaxDepth: MaxQueueDepth + 1, QueueTimeoutMs: 1000}},
		{"timeout exceeds max", TrafficSpec{MaxConcurrent: 2, ConcurrencyRuleID: rConc, QueueMaxDepth: 4, QueueTimeoutMs: MaxQueueTimeoutMS + 1}},
		{"no concurrency limit", TrafficSpec{RPM: 100, QueueMaxDepth: 4, QueueTimeoutMs: 1000}},
		{"model limit without concurrency", TrafficSpec{QueueMaxDepth: 4, QueueTimeoutMs: 1000, ModelLimits: []ModelTrafficSpec{{RuleID: rMod, Model: "gpt-4o", RPM: 10}}}},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.spec.Validate(); !errors.Is(err, ErrInvalidPolicy) {
				t.Fatalf("expected ErrInvalidPolicy for %s, got %v", tc.name, err)
			}
		})
	}
}

func TestStage5BGlobalTrafficQueueValidation(t *testing.T) {
	validGlobal := GlobalTrafficSpec{
		MaxConcurrentRequests: 64,
		QueueMaxDepth:         MaxGlobalQueueDepth,
		QueueTimeoutMs:        MaxQueueTimeoutMS,
	}
	if err := validGlobal.Validate(); err != nil {
		t.Fatalf("valid global queue failed: %v", err)
	}
	if validGlobal.IsZero() {
		t.Fatal("GlobalTrafficSpec.IsZero must be false")
	}

	validGlobalIPConc := GlobalTrafficSpec{
		IPMaxConcurrent: 8,
		QueueMaxDepth:   64,
		QueueTimeoutMs:  3_000,
	}
	if err := validGlobalIPConc.Validate(); err != nil {
		t.Fatalf("valid global IP-concurrency queue failed: %v", err)
	}

	if (&GlobalTrafficSpec{QueueMaxDepth: 1}).IsZero() {
		t.Fatal("GlobalTrafficSpec.IsZero must inspect QueueMaxDepth")
	}
	if (&GlobalTrafficSpec{QueueTimeoutMs: 1}).IsZero() {
		t.Fatal("GlobalTrafficSpec.IsZero must inspect QueueTimeoutMs")
	}

	invalidCases := []struct {
		name string
		spec GlobalTrafficSpec
	}{
		{"negative depth", GlobalTrafficSpec{MaxConcurrentRequests: 10, QueueMaxDepth: -1, QueueTimeoutMs: 1000}},
		{"negative timeout", GlobalTrafficSpec{MaxConcurrentRequests: 10, QueueMaxDepth: 10, QueueTimeoutMs: -1}},
		{"depth without timeout", GlobalTrafficSpec{MaxConcurrentRequests: 10, QueueMaxDepth: 10}},
		{"timeout without depth", GlobalTrafficSpec{MaxConcurrentRequests: 10, QueueTimeoutMs: 1000}},
		{"depth exceeds global max", GlobalTrafficSpec{MaxConcurrentRequests: 10, QueueMaxDepth: MaxGlobalQueueDepth + 1, QueueTimeoutMs: 1000}},
		{"timeout exceeds max", GlobalTrafficSpec{MaxConcurrentRequests: 10, QueueMaxDepth: 10, QueueTimeoutMs: MaxQueueTimeoutMS + 1}},
		{"no global or IP concurrency", GlobalTrafficSpec{GlobalRPM: 100, QueueMaxDepth: 10, QueueTimeoutMs: 1000}},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.spec.Validate(); !errors.Is(err, ErrInvalidPolicy) {
				t.Fatalf("expected ErrInvalidPolicy for %s, got %v", tc.name, err)
			}
		})
	}
}

func TestStage5BScheduleAccessNormalizationAndValidation(t *testing.T) {
	rSched, _ := NewRuleID()

	// Valid daytime, full-day, evening-to-24:00, and cross-midnight windows with unsorted/duplicate days.
	norm, err := NormalizeScheduleAccessSpec(ScheduleAccessSpec{
		RuleID:   rSched,
		Mode:     " AllowList ",
		Timezone: " Asia/Shanghai ",
		Windows: []ScheduleWindowSpec{
			{Days: []int{5, 1, 3, 1}, StartMinute: 540, EndMinute: 1080},
			{Days: []int{0, 6}, StartMinute: 0, EndMinute: 1440},
			{Days: []int{2}, StartMinute: 1320, EndMinute: 1440},
			{Days: []int{4}, StartMinute: 1320, EndMinute: 360},
		},
	})
	if err != nil {
		t.Fatalf("NormalizeScheduleAccessSpec valid: %v", err)
	}
	if norm.Mode != ScheduleAccessModeAllowlist || norm.Timezone != "Asia/Shanghai" {
		t.Fatalf("unexpected normalized header: %+v", norm)
	}
	if !slices.Equal(norm.Windows[0].Days, []int{1, 3, 5}) {
		t.Fatalf("expected sorted unique days [1 3 5], got %v", norm.Windows[0].Days)
	}

	invalidCases := []struct {
		name string
		spec ScheduleAccessSpec
	}{
		{"missing ruleId", ScheduleAccessSpec{Mode: ScheduleAccessModeAllowlist, Timezone: "UTC", Windows: []ScheduleWindowSpec{{Days: []int{1}, StartMinute: 0, EndMinute: 60}}}},
		{"bad mode", ScheduleAccessSpec{RuleID: rSched, Mode: "block", Timezone: "UTC", Windows: []ScheduleWindowSpec{{Days: []int{1}, StartMinute: 0, EndMinute: 60}}}},
		{"empty timezone", ScheduleAccessSpec{RuleID: rSched, Mode: ScheduleAccessModeAllowlist, Timezone: "", Windows: []ScheduleWindowSpec{{Days: []int{1}, StartMinute: 0, EndMinute: 60}}}},
		{"Local timezone rejected", ScheduleAccessSpec{RuleID: rSched, Mode: ScheduleAccessModeAllowlist, Timezone: "Local", Windows: []ScheduleWindowSpec{{Days: []int{1}, StartMinute: 0, EndMinute: 60}}}},
		{"lowercase local rejected", ScheduleAccessSpec{RuleID: rSched, Mode: ScheduleAccessModeAllowlist, Timezone: "local", Windows: []ScheduleWindowSpec{{Days: []int{1}, StartMinute: 0, EndMinute: 60}}}},
		{"unknown IANA timezone", ScheduleAccessSpec{RuleID: rSched, Mode: ScheduleAccessModeAllowlist, Timezone: "Mars/Olympus", Windows: []ScheduleWindowSpec{{Days: []int{1}, StartMinute: 0, EndMinute: 60}}}},
		{"empty windows", ScheduleAccessSpec{RuleID: rSched, Mode: ScheduleAccessModeDenylist, Timezone: "UTC"}},
		{"too many windows", ScheduleAccessSpec{RuleID: rSched, Mode: ScheduleAccessModeDenylist, Timezone: "UTC", Windows: make([]ScheduleWindowSpec, MaxScheduleAccessWindows+1)}},
		{"empty days", ScheduleAccessSpec{RuleID: rSched, Mode: ScheduleAccessModeAllowlist, Timezone: "UTC", Windows: []ScheduleWindowSpec{{Days: nil, StartMinute: 0, EndMinute: 60}}}},
		{"day out of range low", ScheduleAccessSpec{RuleID: rSched, Mode: ScheduleAccessModeAllowlist, Timezone: "UTC", Windows: []ScheduleWindowSpec{{Days: []int{-1}, StartMinute: 0, EndMinute: 60}}}},
		{"day out of range high", ScheduleAccessSpec{RuleID: rSched, Mode: ScheduleAccessModeAllowlist, Timezone: "UTC", Windows: []ScheduleWindowSpec{{Days: []int{7}, StartMinute: 0, EndMinute: 60}}}},
		{"unsorted days on raw Validate", ScheduleAccessSpec{RuleID: rSched, Mode: ScheduleAccessModeAllowlist, Timezone: "UTC", Windows: []ScheduleWindowSpec{{Days: []int{3, 1}, StartMinute: 0, EndMinute: 60}}}},
		{"duplicate days on raw Validate", ScheduleAccessSpec{RuleID: rSched, Mode: ScheduleAccessModeAllowlist, Timezone: "UTC", Windows: []ScheduleWindowSpec{{Days: []int{2, 2}, StartMinute: 0, EndMinute: 60}}}},
		{"startMinute negative", ScheduleAccessSpec{RuleID: rSched, Mode: ScheduleAccessModeAllowlist, Timezone: "UTC", Windows: []ScheduleWindowSpec{{Days: []int{1}, StartMinute: -1, EndMinute: 60}}}},
		{"startMinute 1440", ScheduleAccessSpec{RuleID: rSched, Mode: ScheduleAccessModeAllowlist, Timezone: "UTC", Windows: []ScheduleWindowSpec{{Days: []int{1}, StartMinute: 1440, EndMinute: 60}}}},
		{"endMinute 0 rejected", ScheduleAccessSpec{RuleID: rSched, Mode: ScheduleAccessModeAllowlist, Timezone: "UTC", Windows: []ScheduleWindowSpec{{Days: []int{1}, StartMinute: 1320, EndMinute: 0}}}},
		{"endMinute 1441", ScheduleAccessSpec{RuleID: rSched, Mode: ScheduleAccessModeAllowlist, Timezone: "UTC", Windows: []ScheduleWindowSpec{{Days: []int{1}, StartMinute: 0, EndMinute: 1441}}}},
		{"equal start and end", ScheduleAccessSpec{RuleID: rSched, Mode: ScheduleAccessModeAllowlist, Timezone: "UTC", Windows: []ScheduleWindowSpec{{Days: []int{1}, StartMinute: 540, EndMinute: 540}}}},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.spec.Validate(); !errors.Is(err, ErrInvalidPolicy) {
				t.Fatalf("expected ErrInvalidPolicy for %s, got %v", tc.name, err)
			}
		})
	}
}

func TestStage5BAnomalyIPBanAndGlobalAccessDistinctRuleIDs(t *testing.T) {
	rIP, _ := NewRuleID()
	rEP, _ := NewRuleID()
	rSched, _ := NewRuleID()
	rBan, _ := NewRuleID()

	normBan, err := NormalizeAnomalyIPBanSpec(AnomalyIPBanSpec{
		RuleID:             rBan,
		Enabled:            true,
		FailureThreshold:   20,
		WindowSeconds:      60,
		BanDurationSeconds: 300,
		MaxTrackedIPs:      512,
		ExemptCIDRs:        []string{" 10.0.0.5/8 ", "::ffff:192.168.1.9", "10.1.2.3/8"},
	})
	if err != nil {
		t.Fatalf("NormalizeAnomalyIPBanSpec valid: %v", err)
	}
	if !slices.Equal(normBan.ExemptCIDRs, []string{"10.0.0.0/8", "192.168.1.9"}) {
		t.Fatalf("normalized exemptCidrs = %v", normBan.ExemptCIDRs)
	}

	ga := GlobalAccessSpec{
		IPAccess:       &IPAccessSpec{RuleID: rIP, Mode: IPAccessDenylist, CIDRs: []string{"203.0.113.0/24"}},
		EndpointAccess: &EndpointAccessSpec{RuleID: rEP, Mode: EndpointAccessDenylist, Protocols: []string{"openai_audio"}},
		ScheduleAccess: &ScheduleAccessSpec{
			RuleID:   rSched,
			Mode:     ScheduleAccessModeAllowlist,
			Timezone: "UTC",
			Windows:  []ScheduleWindowSpec{{Days: []int{1, 2, 3, 4, 5}, StartMinute: 540, EndMinute: 1080}},
		},
		AnomalyIPBan: &normBan,
	}
	if err := ga.Validate(); err != nil {
		t.Fatalf("valid 4-subspec GlobalAccessSpec failed: %v", err)
	}
	if ga.IsZero() {
		t.Fatal("GlobalAccessSpec.IsZero must be false")
	}

	// Duplicate RuleIDs across any pair of GlobalAccessSpec sub-specs must be rejected.
	dupSched := ga
	dupSched.ScheduleAccess = &ScheduleAccessSpec{
		RuleID:   rIP,
		Mode:     ScheduleAccessModeAllowlist,
		Timezone: "UTC",
		Windows:  []ScheduleWindowSpec{{Days: []int{1}, StartMinute: 0, EndMinute: 60}},
	}
	if err := dupSched.Validate(); !errors.Is(err, ErrInvalidPolicy) {
		t.Fatalf("duplicate global schedule/ip ruleId err = %v, want ErrInvalidPolicy", err)
	}
	dupBan := ga
	dupBan.AnomalyIPBan = &AnomalyIPBanSpec{
		RuleID:             rSched,
		Enabled:            true,
		FailureThreshold:   5,
		WindowSeconds:      60,
		BanDurationSeconds: 60,
	}
	if err := dupBan.Validate(); !errors.Is(err, ErrInvalidPolicy) {
		t.Fatalf("duplicate global ban/schedule ruleId err = %v, want ErrInvalidPolicy", err)
	}

	// PolicySpec schedule-only is valid v2 and enforces RuleID uniqueness.
	pol := PolicySpec{
		Enforcement: EnforcementObserved,
		Action:      ActionNotify,
		ScheduleAccess: &ScheduleAccessSpec{
			RuleID:   rSched,
			Mode:     ScheduleAccessModeDenylist,
			Timezone: "America/New_York",
			Windows:  []ScheduleWindowSpec{{Days: []int{0, 6}, StartMinute: 0, EndMinute: 1440}},
		},
	}
	if !pol.IsV2() {
		t.Fatal("PolicySpec with ScheduleAccess must report IsV2() == true")
	}
	if !slices.Equal(pol.AllRuleIDs(), []RuleID{rSched}) {
		t.Fatalf("AllRuleIDs = %v, want [%s]", pol.AllRuleIDs(), rSched)
	}
	if err := pol.Validate(); err != nil {
		t.Fatalf("schedule-only PolicySpec failed: %v", err)
	}
	pol.IPAccess = &IPAccessSpec{RuleID: rSched, Mode: IPAccessAllowlist, CIDRs: []string{"10.0.0.0/8"}}
	if err := pol.Validate(); !errors.Is(err, ErrInvalidPolicy) {
		t.Fatalf("duplicate policy schedule/ip ruleId err = %v, want ErrInvalidPolicy", err)
	}

	// AnomalyIPBan boundary rejections.
	invalidBans := []AnomalyIPBanSpec{
		{RuleID: rBan, Enabled: true, FailureThreshold: 0, WindowSeconds: 60, BanDurationSeconds: 60},
		{RuleID: rBan, Enabled: true, FailureThreshold: MaxAnomalyFailureThreshold + 1, WindowSeconds: 60, BanDurationSeconds: 60},
		{RuleID: rBan, Enabled: true, FailureThreshold: 5, WindowSeconds: 0, BanDurationSeconds: 60},
		{RuleID: rBan, Enabled: true, FailureThreshold: 5, WindowSeconds: MaxAnomalyWindowSeconds + 1, BanDurationSeconds: 60},
		{RuleID: rBan, Enabled: true, FailureThreshold: 5, WindowSeconds: 60, BanDurationSeconds: 0},
		{RuleID: rBan, Enabled: true, FailureThreshold: 5, WindowSeconds: 60, BanDurationSeconds: MaxAnomalyBanDurationSeconds + 1},
		{RuleID: rBan, Enabled: true, FailureThreshold: 5, WindowSeconds: 60, BanDurationSeconds: 60, MaxTrackedIPs: 63},
		{RuleID: rBan, Enabled: true, FailureThreshold: 5, WindowSeconds: 60, BanDurationSeconds: 60, MaxTrackedIPs: 4097},
		{RuleID: rBan, Enabled: true, FailureThreshold: 5, WindowSeconds: 60, BanDurationSeconds: 60, ExemptCIDRs: []string{"not-a-cidr"}},
	}
	for i, bad := range invalidBans {
		if err := bad.Validate(); !errors.Is(err, ErrInvalidPolicy) {
			t.Fatalf("case %d: expected ErrInvalidPolicy, got %v", i, err)
		}
	}
}
