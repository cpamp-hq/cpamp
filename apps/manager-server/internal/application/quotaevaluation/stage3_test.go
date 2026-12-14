package quotaevaluation

import (
	"context"
	"testing"

	decisions "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/adapters/sqlite/decisionstore"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/adapters/sqlite/policystore"
	observation "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/adapters/sqlite/quotaobservation"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/gatewaydecision"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/resourcepolicy"
)

func TestStage3EvaluatorSkipsHardRulesAndEvaluatesObservedOnly(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	sink := &recordingNotifySink{}
	f.e = New(observation.New(f.db), decisions.New(f.db)).WithNotifySink(sink)
	policies := policystore.New(f.db)

	anchor := int64(1_700_000_000_000)

	// 1) Policy containing ONLY hard request rules (both runtime_local and crash_durable).
	hardOnlyID, err := resourcepolicy.NewPolicyID()
	if err != nil {
		t.Fatal(err)
	}
	rLocal, err := resourcepolicy.NewRuleID()
	if err != nil {
		t.Fatal(err)
	}
	rDurable, err := resourcepolicy.NewRuleID()
	if err != nil {
		t.Fatal(err)
	}
	if err := policies.CreatePolicy(ctx, resourcepolicy.QuotaPolicy{
		ID:       hardOnlyID,
		Name:     "Hard Only",
		Revision: 1,
		State:    resourcepolicy.StateActive,
		PolicySpec: resourcepolicy.PolicySpec{
			Enforcement: resourcepolicy.EnforcementObserved,
			Action:      resourcepolicy.ActionNotify,
			Rules: []resourcepolicy.QuotaRule{
				{
					ID:          rLocal,
					Metric:      resourcepolicy.MetricRequest,
					Enforcement: resourcepolicy.EnforcementHard,
					Action:      resourcepolicy.ActionReject,
					Durability:  resourcepolicy.DurabilityRuntimeLocal,
					LimitValue:  1,
					Window:      resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowRolling, DurationMS: new(int64(60_000))},
				},
				{
					ID:          rDurable,
					Metric:      resourcepolicy.MetricRequest,
					Enforcement: resourcepolicy.EnforcementHard,
					Action:      resourcepolicy.ActionReject,
					Durability:  resourcepolicy.DurabilityCrashDurable,
					LimitValue:  1,
					Window:      resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowFixed, DurationMS: new(int64(86_400_000)), AnchorAtMS: &anchor},
				},
			},
		},
		CreatedAtMS: 1000,
		UpdatedAtMS: 1000,
	}); err != nil {
		t.Fatalf("CreatePolicy hardOnly: %v", err)
	}
	if _, err := policies.UpsertBinding(ctx, keyA, hardOnlyID, true, 1000); err != nil {
		t.Fatalf("UpsertBinding hardOnly: %v", err)
	}

	f.event(1, "ev-hard-1", anchor+10_000, 100, 0, "mapped", keyA)
	res1 := f.evaluate(1, anchor+10_500)
	if res1.Status != StatusSkipped || res1.Reason != "no_observed_quota_rules" {
		t.Fatalf("hardOnly result = %+v, want skipped/no_observed_quota_rules", res1)
	}
	if len(res1.Events) != 0 || len(sink.snapshot()) != 0 {
		t.Fatalf("hardOnly emitted events=%d notifications=%d, want 0/0", len(res1.Events), len(sink.snapshot()))
	}

	// 2) Policy with MIXED hard request rule + observed token rule:
	// Evaluator evaluates ONLY the observed token rule and emits no decision for the hard request rule.
	mixedID, err := resourcepolicy.NewPolicyID()
	if err != nil {
		t.Fatal(err)
	}
	rHardReq, err := resourcepolicy.NewRuleID()
	if err != nil {
		t.Fatal(err)
	}
	rObsTok, err := resourcepolicy.NewRuleID()
	if err != nil {
		t.Fatal(err)
	}
	maRuleID, err := resourcepolicy.NewRuleID()
	if err != nil {
		t.Fatal(err)
	}
	if err := policies.CreatePolicy(ctx, resourcepolicy.QuotaPolicy{
		ID:       mixedID,
		Name:     "Mixed Hard + Observed",
		Revision: 1,
		State:    resourcepolicy.StateActive,
		PolicySpec: resourcepolicy.PolicySpec{
			Enforcement: resourcepolicy.EnforcementObserved,
			Action:      resourcepolicy.ActionNotify,
			Rules: []resourcepolicy.QuotaRule{
				{
					ID:          rHardReq,
					Metric:      resourcepolicy.MetricRequest,
					Enforcement: resourcepolicy.EnforcementHard,
					Action:      resourcepolicy.ActionReject,
					Durability:  resourcepolicy.DurabilityCrashDurable,
					LimitValue:  1,
					Window:      resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowFixed, DurationMS: new(int64(86_400_000)), AnchorAtMS: &anchor},
				},
				{
					ID:          rObsTok,
					Metric:      resourcepolicy.MetricToken,
					Enforcement: resourcepolicy.EnforcementObserved,
					Action:      resourcepolicy.ActionNotify,
					Durability:  resourcepolicy.DurabilityNone,
					LimitValue:  50,
					Window:      resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowFixed, DurationMS: new(int64(86_400_000)), AnchorAtMS: &anchor},
				},
			},
			ModelAccess: &resourcepolicy.ModelAccessSpec{
				RuleID: maRuleID,
				Mode:   resourcepolicy.ModelAccessAllowlist,
				Models: []string{"gpt-6-astra"},
			},
		},
		CreatedAtMS: 2000,
		UpdatedAtMS: 2000,
	}); err != nil {
		t.Fatalf("CreatePolicy mixed: %v", err)
	}
	if _, err := policies.UpsertBinding(ctx, keyA, mixedID, true, 2000); err != nil {
		t.Fatalf("UpsertBinding mixed: %v", err)
	}

	f.event(2, "ev-mixed-1", anchor+20_000, 120, 0, "mapped", keyA)
	res2 := f.evaluate(2, anchor+20_500)
	if res2.Status != StatusEvaluated || len(res2.Events) != 1 {
		t.Fatalf("mixed result = %+v, want evaluated with exactly 1 observed event", res2)
	}
	got := res2.Events[0]
	if got.RuleID != rObsTok || got.Metric != resourcepolicy.MetricToken || got.Enforcement != resourcepolicy.EnforcementObserved || got.Action != resourcepolicy.ActionNotify || got.Outcome != gatewaydecision.OutcomeNotifyRequired {
		t.Fatalf("unexpected mixed observed decision: %+v", got)
	}
	if len(sink.snapshot()) != 1 {
		t.Fatalf("sink notifications = %d, want 1 (only for observed token rule)", len(sink.snapshot()))
	}

	// 3) ModelAccess-only policy (0 quota rules) is cleanly skipped as no_quota_rules.
	maOnlyID, err := resourcepolicy.NewPolicyID()
	if err != nil {
		t.Fatal(err)
	}
	maOnlyRule, err := resourcepolicy.NewRuleID()
	if err != nil {
		t.Fatal(err)
	}
	if err := policies.CreatePolicy(ctx, resourcepolicy.QuotaPolicy{
		ID:       maOnlyID,
		Name:     "ModelAccess Only",
		Revision: 1,
		State:    resourcepolicy.StateActive,
		PolicySpec: resourcepolicy.PolicySpec{
			Enforcement: resourcepolicy.EnforcementObserved,
			Action:      resourcepolicy.ActionNotify,
			ModelAccess: &resourcepolicy.ModelAccessSpec{
				RuleID: maOnlyRule,
				Mode:   resourcepolicy.ModelAccessDenylist,
				Models: []string{"legacy-model"},
			},
		},
		CreatedAtMS: 3000,
		UpdatedAtMS: 3000,
	}); err != nil {
		t.Fatalf("CreatePolicy maOnly: %v", err)
	}
	if _, err := policies.UpsertBinding(ctx, keyA, maOnlyID, true, 3000); err != nil {
		t.Fatalf("UpsertBinding maOnly: %v", err)
	}
	f.event(3, "ev-ma-only-1", anchor+30_000, 10, 0, "mapped", keyA)
	res3 := f.evaluate(3, anchor+30_500)
	if res3.Status != StatusSkipped || res3.Reason != "no_quota_rules" {
		t.Fatalf("maOnly result = %+v, want skipped/no_quota_rules", res3)
	}
}
