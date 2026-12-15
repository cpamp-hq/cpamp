package policystore_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/resourcepolicy"
	ports "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/ports/policystore"
)

func TestPolicyStoreStage3HardQuotaAndModelAccessRoundTripAndRetirement(t *testing.T) {
	ctx := context.Background()
	_, store, _ := open(t)
	policyID, err := resourcepolicy.NewPolicyID()
	if err != nil {
		t.Fatal(err)
	}
	rObs, err := resourcepolicy.NewRuleID()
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
	maRuleID, err := resourcepolicy.NewRuleID()
	if err != nil {
		t.Fatal(err)
	}

	spec := resourcepolicy.PolicySpec{
		Enforcement: resourcepolicy.EnforcementObserved,
		Action:      resourcepolicy.ActionNotify,
		Rules: []resourcepolicy.QuotaRule{
			{
				ID:          rObs,
				Metric:      resourcepolicy.MetricToken,
				Enforcement: resourcepolicy.EnforcementObserved,
				Action:      resourcepolicy.ActionNotify,
				Durability:  resourcepolicy.DurabilityNone,
				LimitValue:  50_000,
				Window:      resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowRolling, DurationMS: new(int64(3600_000))},
			},
			{
				ID:          rLocal,
				Metric:      resourcepolicy.MetricRequest,
				Enforcement: resourcepolicy.EnforcementHard,
				Action:      resourcepolicy.ActionReject,
				Durability:  resourcepolicy.DurabilityRuntimeLocal,
				LimitValue:  25,
				Window:      resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowRolling, DurationMS: new(int64(18_000_000))},
			},
			{
				ID:          rDurable,
				Metric:      resourcepolicy.MetricRequest,
				Enforcement: resourcepolicy.EnforcementHard,
				Action:      resourcepolicy.ActionReject,
				Durability:  resourcepolicy.DurabilityCrashDurable,
				LimitValue:  100,
				Window: resourcepolicy.WindowSpec{
					Kind:       resourcepolicy.WindowFixed,
					DurationMS: new(int64(86_400_000)),
					AnchorAtMS: new(int64(1700000000000)),
				},
			},
		},
		ModelAccess: &resourcepolicy.ModelAccessSpec{
			RuleID:               maRuleID,
			Mode:                 resourcepolicy.ModelAccessAllowlist,
			Models:               []string{"gpt-6-astra", "claude-4-sonnet"},
			DenyReservedPrefixes: true,
		},
	}

	created := resourcepolicy.QuotaPolicy{
		ID:          policyID,
		Name:        "Stage3 Mixed",
		Revision:    1,
		State:       resourcepolicy.StateActive,
		PolicySpec:  spec,
		CreatedAtMS: 1000,
		UpdatedAtMS: 1000,
	}
	if err := store.CreatePolicy(ctx, created); err != nil {
		t.Fatalf("CreatePolicy: %v", err)
	}

	loaded, err := store.LoadPolicy(ctx, policyID)
	if err != nil {
		t.Fatalf("LoadPolicy: %v", err)
	}
	if len(loaded.Rules) != 3 {
		t.Fatalf("loaded rules = %d, want 3", len(loaded.Rules))
	}
	if loaded.Rules[0].Enforcement != resourcepolicy.EnforcementObserved || loaded.Rules[0].Durability != resourcepolicy.DurabilityNone {
		t.Fatalf("rule[0] = %+v, want observed/none", loaded.Rules[0])
	}
	if loaded.Rules[1].Enforcement != resourcepolicy.EnforcementHard || loaded.Rules[1].Action != resourcepolicy.ActionReject || loaded.Rules[1].Durability != resourcepolicy.DurabilityRuntimeLocal {
		t.Fatalf("rule[1] = %+v, want hard/reject/runtime_local", loaded.Rules[1])
	}
	if loaded.Rules[2].Enforcement != resourcepolicy.EnforcementHard || loaded.Rules[2].Action != resourcepolicy.ActionReject || loaded.Rules[2].Durability != resourcepolicy.DurabilityCrashDurable {
		t.Fatalf("rule[2] = %+v, want hard/reject/crash_durable", loaded.Rules[2])
	}
	if loaded.ModelAccess == nil || loaded.ModelAccess.RuleID != maRuleID || loaded.ModelAccess.Mode != resourcepolicy.ModelAccessAllowlist || !loaded.ModelAccess.DenyReservedPrefixes || !slices.Equal(loaded.ModelAccess.Models, []string{"gpt-6-astra", "claude-4-sonnet"}) {
		t.Fatalf("loaded ModelAccess = %+v", loaded.ModelAccess)
	}

	// Idempotent no-op update (even with empty observed defaults) does not increment revision.
	noopSpec := spec
	noopSpec.Rules = slices.Clone(spec.Rules)
	noopSpec.Rules[0].Enforcement = ""
	noopSpec.Rules[0].Action = ""
	noopSpec.Rules[0].Durability = ""
	noop, err := store.UpdatePolicy(ctx, policyID, 1, "Stage3 Mixed", noopSpec, 2000)
	if err != nil {
		t.Fatalf("UpdatePolicy noop: %v", err)
	}
	if noop.Revision != 1 {
		t.Fatalf("noop update bumped revision to %d, want 1", noop.Revision)
	}

	// Mutating rule durability (runtime_local -> crash_durable) and ModelAccess bumps revision.
	mutated := spec
	mutated.Rules = slices.Clone(spec.Rules)
	mutated.Rules[1].Durability = resourcepolicy.DurabilityCrashDurable
	mutated.ModelAccess = &resourcepolicy.ModelAccessSpec{
		RuleID:               maRuleID,
		Mode:                 resourcepolicy.ModelAccessDenylist,
		Models:               []string{"legacy-model"},
		DenyReservedPrefixes: false,
	}
	rev2, err := store.UpdatePolicy(ctx, policyID, 1, "Stage3 Mixed", mutated, 3000)
	if err != nil {
		t.Fatalf("UpdatePolicy mutate durability/modelAccess: %v", err)
	}
	if rev2.Revision != 2 || rev2.Rules[1].Durability != resourcepolicy.DurabilityCrashDurable || rev2.ModelAccess.Mode != resourcepolicy.ModelAccessDenylist {
		t.Fatalf("rev2 unexpected: %+v", rev2)
	}

	// Removing ModelAccess retires maRuleID.
	removedMA := mutated
	removedMA.ModelAccess = nil
	rev3, err := store.UpdatePolicy(ctx, policyID, 2, "Stage3 Mixed", removedMA, 4000)
	if err != nil {
		t.Fatalf("UpdatePolicy remove ModelAccess: %v", err)
	}
	if rev3.Revision != 3 || rev3.ModelAccess != nil {
		t.Fatalf("rev3 unexpected: %+v", rev3)
	}

	// Attempting to reuse retired maRuleID as ModelAccess.RuleID fails with ErrRuleIDRetired.
	reuseOnMA := removedMA
	reuseOnMA.ModelAccess = &resourcepolicy.ModelAccessSpec{
		RuleID: maRuleID,
		Mode:   resourcepolicy.ModelAccessAllowlist,
		Models: []string{"gpt-6-astra"},
	}
	if _, err := store.UpdatePolicy(ctx, policyID, 3, "Stage3 Mixed", reuseOnMA, 5000); !errors.Is(err, ports.ErrRuleIDRetired) {
		t.Fatalf("reusing retired maRuleID on ModelAccess: err = %v, want ErrRuleIDRetired", err)
	}

	// Attempting to reuse retired maRuleID as a QuotaRule.ID also fails with ErrRuleIDRetired.
	reuseOnQuota := removedMA
	reuseOnQuota.Rules = append(slices.Clone(removedMA.Rules), resourcepolicy.QuotaRule{
		ID:          maRuleID,
		Metric:      resourcepolicy.MetricRequest,
		Enforcement: resourcepolicy.EnforcementHard,
		Action:      resourcepolicy.ActionReject,
		Durability:  resourcepolicy.DurabilityRuntimeLocal,
		LimitValue:  10,
		Window:      resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowRolling, DurationMS: new(int64(60_000))},
	})
	if _, err := store.UpdatePolicy(ctx, policyID, 3, "Stage3 Mixed", reuseOnQuota, 6000); !errors.Is(err, ports.ErrRuleIDRetired) {
		t.Fatalf("reusing retired maRuleID on QuotaRule: err = %v, want ErrRuleIDRetired", err)
	}
}
