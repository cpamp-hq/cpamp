package resourcepolicy

import (
	"errors"
	"strings"
	"testing"
)

func TestRuleIDLifecycleAndValidation(t *testing.T) {
	id, err := NewRuleID()
	if err != nil {
		t.Fatalf("NewRuleID: %v", err)
	}
	if err := id.Validate(); err != nil {
		t.Fatalf("generated RuleID invalid: %v", err)
	}
	parsed, err := ParseRuleID(id.String())
	if err != nil || parsed != id {
		t.Fatalf("ParseRuleID(%q) = %q, %v; want %q", id, parsed, err, id)
	}

	for _, bad := range []string{
		"",
		"short",
		strings.Repeat("A", 32),
		strings.Repeat("g", 32),
		strings.Repeat("a", 31),
		strings.Repeat("a", 33),
		"0123456789abcdef0123456789abcde ",
	} {
		if _, err := ParseRuleID(bad); !errors.Is(err, ErrInvalidRuleID) {
			t.Fatalf("ParseRuleID(%q) err = %v, want ErrInvalidRuleID", bad, err)
		}
	}
}

func TestTrafficSpecValidation(t *testing.T) {
	r1, _ := NewRuleID()
	r2, _ := NewRuleID()
	r3, _ := NewRuleID()

	valid := TrafficSpec{
		RPM:                 60,
		Burst:               10,
		MaxConcurrent:       4,
		MaxRequestBodyBytes: 1 << 20,
		RPMRuleID:           r1,
		ConcurrencyRuleID:   r2,
		BodySizeRuleID:      r3,
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid TrafficSpec rejected: %v", err)
	}

	cases := map[string]TrafficSpec{
		"negative rpm":         {RPM: -1},
		"negative burst":       {RPM: 10, Burst: -1},
		"negative concurrent":  {MaxConcurrent: -1},
		"negative body bytes":  {MaxRequestBodyBytes: -1},
		"burst without rpm":    {Burst: 5},
		"body exceeds 512 MiB": {MaxRequestBodyBytes: MaxTrafficRequestBodyBytes + 1},
		"bad rpm rule id":      {RPM: 10, RPMRuleID: "bad"},
		"dangling rpm rule id": {RPMRuleID: r1},
		"dangling conc rule":   {ConcurrencyRuleID: r1},
		"dangling body rule":   {BodySizeRuleID: r1},
		"duplicate rule ids":   {RPM: 10, MaxConcurrent: 2, RPMRuleID: r1, ConcurrencyRuleID: r1},
	}
	for name, spec := range cases {
		if err := spec.Validate(); !errors.Is(err, ErrInvalidPolicy) {
			t.Fatalf("case %q: err = %v, want ErrInvalidPolicy", name, err)
		}
	}
}

func TestPolicySpecV2MultiWindowAndBoundaries(t *testing.T) {
	id, _ := NewPolicyID()
	r5h, _ := NewRuleID()
	r24h, _ := NewRuleID()
	r7d, _ := NewRuleID()
	rtok24h, _ := NewRuleID()
	rtokMonth, _ := NewRuleID()
	rRPM, _ := NewRuleID()

	fiveHours := int64(5 * 60 * 60 * 1000)
	day := int64(24 * 60 * 60 * 1000)
	week := int64(7 * 24 * 60 * 60 * 1000)
	anchor := int64(1_700_000_000_000)
	oneMonth := int64(1)

	multiWindowPolicy := QuotaPolicy{
		ID:       id,
		Name:     "Multi-window standard plan",
		Revision: InitialRevision,
		State:    StateActive,
		PolicySpec: PolicySpec{
			Enforcement: EnforcementObserved,
			Action:      ActionNotify,
			Rules: []QuotaRule{
				{ID: r5h, Metric: MetricRequest, LimitValue: 100, Window: WindowSpec{Kind: WindowRolling, DurationMS: &fiveHours}},
				{ID: r24h, Metric: MetricRequest, LimitValue: 400, Window: WindowSpec{Kind: WindowFixed, DurationMS: &day, AnchorAtMS: &anchor}},
				{ID: r7d, Metric: MetricRequest, LimitValue: 2000, Window: WindowSpec{Kind: WindowRolling, DurationMS: &week}},
				{ID: rtok24h, Metric: MetricToken, LimitValue: 500_000, Window: WindowSpec{Kind: WindowRolling, DurationMS: &day}},
				{ID: rtokMonth, Metric: MetricToken, LimitValue: 10_000_000, Window: WindowSpec{Kind: WindowFixed, CalendarMonths: &oneMonth, AnchorAtMS: &anchor, Timezone: "Asia/Shanghai"}},
			},
			Traffic: &TrafficSpec{RPM: 60, Burst: 10, RPMRuleID: rRPM},
		},
		CreatedAtMS: 1000,
		UpdatedAtMS: 1000,
	}
	if err := multiWindowPolicy.Validate(); err != nil {
		t.Fatalf("multi-window v2 policy rejected: %v", err)
	}
	if !multiWindowPolicy.IsV2() {
		t.Fatal("expected IsV2() == true")
	}

	// Traffic-only v2 policy (0 quota rules).
	trafficOnly := multiWindowPolicy
	trafficOnly.Rules = nil
	if err := trafficOnly.Validate(); err != nil {
		t.Fatalf("traffic-only v2 policy rejected: %v", err)
	}

	// Reject mixing empty and non-empty RuleIDs.
	mixed := multiWindowPolicy
	mixed.Traffic = nil
	mixed.Rules = []QuotaRule{
		{ID: r5h, Metric: MetricRequest, LimitValue: 10, Window: WindowSpec{Kind: WindowRolling, DurationMS: &fiveHours}},
		{Metric: MetricToken, LimitValue: 100, Window: WindowSpec{Kind: WindowRolling, DurationMS: &day}},
	}
	if err := mixed.Validate(); !errors.Is(err, ErrInvalidPolicy) {
		t.Fatalf("mixed empty/non-empty RuleID: err = %v, want ErrInvalidPolicy", err)
	}

	// Reject Traffic with empty quota RuleID.
	trafficWithV1Rule := multiWindowPolicy
	trafficWithV1Rule.Rules = []QuotaRule{
		{Metric: MetricRequest, LimitValue: 10, Window: WindowSpec{Kind: WindowRolling, DurationMS: &fiveHours}},
	}
	if err := trafficWithV1Rule.Validate(); !errors.Is(err, ErrInvalidPolicy) {
		t.Fatalf("traffic with empty quota RuleID: err = %v, want ErrInvalidPolicy", err)
	}

	// Reject RuleID collision between quota rule and traffic rule.
	collision := multiWindowPolicy
	collision.Rules = []QuotaRule{
		{ID: rRPM, Metric: MetricRequest, LimitValue: 10, Window: WindowSpec{Kind: WindowRolling, DurationMS: &fiveHours}},
	}
	if err := collision.Validate(); !errors.Is(err, ErrInvalidPolicy) {
		t.Fatalf("quota/traffic RuleID collision: err = %v, want ErrInvalidPolicy", err)
	}

	// Reject hard/soft enforcement on quota policies.
	for _, enf := range []Enforcement{"hard", "soft"} {
		badEnf := multiWindowPolicy
		badEnf.Enforcement = enf
		if err := badEnf.Validate(); !errors.Is(err, ErrInvalidPolicy) {
			t.Fatalf("enforcement %q: err = %v, want ErrInvalidPolicy", enf, err)
		}
	}

	// Reject > 16 v2 rules.
	tooMany := multiWindowPolicy
	tooMany.Rules = nil
	for range MaxRulesV2 + 1 {
		rid, _ := NewRuleID()
		tooMany.Rules = append(tooMany.Rules, QuotaRule{
			ID:         rid,
			Metric:     MetricRequest,
			LimitValue: 10,
			Window:     WindowSpec{Kind: WindowRolling, DurationMS: &fiveHours},
		})
	}
	if err := tooMany.Validate(); !errors.Is(err, ErrInvalidPolicy) {
		t.Fatalf(">16 rules: err = %v, want ErrInvalidPolicy", err)
	}

	// Window upper bounds.
	tooLongDur := MaxWindowDurationMS + 1
	tooManyMonths := MaxCalendarMonths + 1
	for name, win := range map[string]WindowSpec{
		"rolling > 366d":  {Kind: WindowRolling, DurationMS: &tooLongDur},
		"fixed > 366d":    {Kind: WindowFixed, DurationMS: &tooLongDur, AnchorAtMS: &anchor},
		"calendar > 12mo": {Kind: WindowFixed, CalendarMonths: &tooManyMonths, AnchorAtMS: &anchor, Timezone: "UTC"},
	} {
		if err := win.Validate(); !errors.Is(err, ErrInvalidPolicy) {
			t.Fatalf("%s: err = %v, want ErrInvalidPolicy", name, err)
		}
	}

	// Policy name bounds.
	longName := multiWindowPolicy
	longName.Name = strings.Repeat("x", MaxPolicyNameLength+1)
	if err := longName.Validate(); !errors.Is(err, ErrInvalidPolicy) {
		t.Fatalf("overlong policy name: err = %v, want ErrInvalidPolicy", err)
	}
	ctrlName := multiWindowPolicy
	ctrlName.Name = "bad\nname"
	if err := ctrlName.Validate(); !errors.Is(err, ErrInvalidPolicy) {
		t.Fatalf("control char policy name: err = %v, want ErrInvalidPolicy", err)
	}
}
