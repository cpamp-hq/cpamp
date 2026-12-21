package governance_test

import (
	"context"
	"errors"
	"math"
	"slices"
	"sync"
	"testing"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/identity"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/resourcepolicy"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/governance"
)

func TestStage3PolicyCRUDModelAccessLifecycleAndFC01Rejection(t *testing.T) {
	ctx := context.Background()
	_, _, svc, nowMS := openGovernanceTestEnv(t)

	rolling5h := governance.WindowInput{Kind: resourcepolicy.WindowRolling, DurationMS: new(int64(5 * 60 * 60 * 1000))}
	fixed24h := governance.WindowInput{Kind: resourcepolicy.WindowFixed, DurationMS: new(int64(24 * 60 * 60 * 1000)), AnchorAtMS: new(int64(1700000000000))}

	badSpecs := []struct {
		name string
		req  governance.CreatePolicyRequest
	}{
		{
			name: "hard token rejected",
			req: governance.CreatePolicyRequest{
				Name: "Bad Hard Token",
				Rules: []governance.QuotaRuleInput{{
					Metric:      resourcepolicy.MetricToken,
					Enforcement: resourcepolicy.EnforcementHard,
					Action:      resourcepolicy.ActionReject,
					Durability:  resourcepolicy.DurabilityRuntimeLocal,
					LimitValue:  1000,
					Window:      rolling5h,
				}},
			},
		},
		{
			name: "hard request missing action reject",
			req: governance.CreatePolicyRequest{
				Name: "Bad Hard Action",
				Rules: []governance.QuotaRuleInput{{
					Metric:      resourcepolicy.MetricRequest,
					Enforcement: resourcepolicy.EnforcementHard,
					Durability:  resourcepolicy.DurabilityRuntimeLocal,
					LimitValue:  100,
					Window:      rolling5h,
				}},
			},
		},
		{
			name: "hard request missing durability",
			req: governance.CreatePolicyRequest{
				Name: "Bad Hard Durability",
				Rules: []governance.QuotaRuleInput{{
					Metric:      resourcepolicy.MetricRequest,
					Enforcement: resourcepolicy.EnforcementHard,
					Action:      resourcepolicy.ActionReject,
					LimitValue:  100,
					Window:      rolling5h,
				}},
			},
		},
		{
			name: "observed request with runtime_local rejected",
			req: governance.CreatePolicyRequest{
				Name: "Bad Observed Durability",
				Rules: []governance.QuotaRuleInput{{
					Metric:      resourcepolicy.MetricRequest,
					Enforcement: resourcepolicy.EnforcementObserved,
					Action:      resourcepolicy.ActionNotify,
					Durability:  resourcepolicy.DurabilityRuntimeLocal,
					LimitValue:  100,
					Window:      rolling5h,
				}},
			},
		},
		{
			name: "invalid modelAccess duplicate",
			req: governance.CreatePolicyRequest{
				Name: "Bad ModelAccess",
				ModelAccess: &governance.ModelAccessInput{
					Mode:   resourcepolicy.ModelAccessAllowlist,
					Models: []string{"gpt-6-astra", "gpt-6-astra"},
				},
			},
		},
	}
	for _, tc := range badSpecs {
		if _, err := svc.CreatePolicy(ctx, tc.req); !errors.Is(err, governance.ErrInvalidInput) {
			t.Fatalf("%s: err = %v, want ErrInvalidInput", tc.name, err)
		}
	}

	// Create policy with observed + hard(runtime_local) + hard(crash_durable) + modelAccess (auto RuleID).
	created, err := svc.CreatePolicy(ctx, governance.CreatePolicyRequest{
		Name: "Stage3 Policy",
		Rules: []governance.QuotaRuleInput{
			{
				Metric:     resourcepolicy.MetricToken,
				LimitValue: 50_000,
				Window:     fixed24h,
			},
			{
				Metric:      resourcepolicy.MetricRequest,
				Enforcement: resourcepolicy.EnforcementHard,
				Action:      resourcepolicy.ActionReject,
				Durability:  resourcepolicy.DurabilityRuntimeLocal,
				LimitValue:  50,
				Window:      rolling5h,
			},
			{
				Metric:      resourcepolicy.MetricRequest,
				Enforcement: resourcepolicy.EnforcementHard,
				Action:      resourcepolicy.ActionReject,
				Durability:  resourcepolicy.DurabilityCrashDurable,
				LimitValue:  200,
				Window:      fixed24h,
			},
		},
		ModelAccess: &governance.ModelAccessInput{
			Mode:                 resourcepolicy.ModelAccessAllowlist,
			Models:               []string{"gpt-6-astra", "claude-4-sonnet"},
			DenyReservedPrefixes: true,
		},
	})
	if err != nil {
		t.Fatalf("CreatePolicy: %v", err)
	}
	if created.ModelAccess == nil || created.ModelAccess.RuleID.Validate() != nil {
		t.Fatalf("expected auto-assigned ModelAccess.RuleID, got %+v", created.ModelAccess)
	}
	origMARuleID := created.ModelAccess.RuleID
	if created.Rules[0].Enforcement != resourcepolicy.EnforcementObserved || created.Rules[0].Durability != resourcepolicy.DurabilityNone {
		t.Fatalf("rule[0] unexpected: %+v", created.Rules[0])
	}
	if created.Rules[1].Enforcement != resourcepolicy.EnforcementHard || created.Rules[1].Durability != resourcepolicy.DurabilityRuntimeLocal {
		t.Fatalf("rule[1] unexpected: %+v", created.Rules[1])
	}
	if created.Rules[2].Enforcement != resourcepolicy.EnforcementHard || created.Rules[2].Durability != resourcepolicy.DurabilityCrashDurable {
		t.Fatalf("rule[2] unexpected: %+v", created.Rules[2])
	}

	// Non-deletion edit omitting ModelAccess.RuleID preserves origMARuleID.
	*nowMS += 1000
	updated, err := svc.UpdatePolicy(ctx, string(created.ID), governance.UpdatePolicyRequest{
		ExpectedRevision: created.Revision,
		Name:             "Stage3 Policy",
		Rules: []governance.QuotaRuleInput{
			{ID: created.Rules[0].ID, Metric: resourcepolicy.MetricToken, LimitValue: 50_000, Window: fixed24h},
			{ID: created.Rules[1].ID, Metric: resourcepolicy.MetricRequest, Enforcement: resourcepolicy.EnforcementHard, Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityRuntimeLocal, LimitValue: 50, Window: rolling5h},
			{ID: created.Rules[2].ID, Metric: resourcepolicy.MetricRequest, Enforcement: resourcepolicy.EnforcementHard, Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityCrashDurable, LimitValue: 200, Window: fixed24h},
		},
		ModelAccess: &governance.ModelAccessInput{
			Mode:                 resourcepolicy.ModelAccessDenylist,
			Models:               []string{"legacy-model"},
			DenyReservedPrefixes: true,
		},
	})
	if err != nil {
		t.Fatalf("UpdatePolicy preserve ModelAccess RuleID: %v", err)
	}
	if updated.ModelAccess == nil || updated.ModelAccess.RuleID != origMARuleID {
		t.Fatalf("ModelAccess.RuleID changed on non-deletion edit: got %+v, want %s", updated.ModelAccess, origMARuleID)
	}

	// Deleting ModelAccess retires origMARuleID.
	*nowMS += 1000
	removed, err := svc.UpdatePolicy(ctx, string(created.ID), governance.UpdatePolicyRequest{
		ExpectedRevision: updated.Revision,
		Name:             "Stage3 Policy",
		Rules: []governance.QuotaRuleInput{
			{ID: created.Rules[1].ID, Metric: resourcepolicy.MetricRequest, Enforcement: resourcepolicy.EnforcementHard, Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityRuntimeLocal, LimitValue: 50, Window: rolling5h},
		},
		ModelAccess: nil,
	})
	if err != nil {
		t.Fatalf("UpdatePolicy delete ModelAccess: %v", err)
	}
	if removed.ModelAccess != nil {
		t.Fatalf("expected ModelAccess nil after removal, got %+v", removed.ModelAccess)
	}

	// Reusing retired origMARuleID is rejected with ErrRuleIDRetired.
	*nowMS += 1000
	if _, err := svc.UpdatePolicy(ctx, string(created.ID), governance.UpdatePolicyRequest{
		ExpectedRevision: removed.Revision,
		Name:             "Stage3 Policy",
		Rules: []governance.QuotaRuleInput{
			{ID: created.Rules[1].ID, Metric: resourcepolicy.MetricRequest, Enforcement: resourcepolicy.EnforcementHard, Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityRuntimeLocal, LimitValue: 50, Window: rolling5h},
		},
		ModelAccess: &governance.ModelAccessInput{
			RuleID: origMARuleID,
			Mode:   resourcepolicy.ModelAccessAllowlist,
			Models: []string{"gpt-6-astra"},
		},
	}); !errors.Is(err, governance.ErrRuleIDRetired) {
		t.Fatalf("reusing retired ModelAccess.RuleID: err = %v, want ErrRuleIDRetired", err)
	}

	// Re-adding ModelAccess without RuleID assigns a brand-new RuleID distinct from retired one.
	readded, err := svc.UpdatePolicy(ctx, string(created.ID), governance.UpdatePolicyRequest{
		ExpectedRevision: removed.Revision,
		Name:             "Stage3 Policy",
		Rules: []governance.QuotaRuleInput{
			{ID: created.Rules[1].ID, Metric: resourcepolicy.MetricRequest, Enforcement: resourcepolicy.EnforcementHard, Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityRuntimeLocal, LimitValue: 50, Window: rolling5h},
		},
		ModelAccess: &governance.ModelAccessInput{
			Mode:   resourcepolicy.ModelAccessAllowlist,
			Models: []string{"gpt-6-astra"},
		},
	})
	if err != nil {
		t.Fatalf("re-adding ModelAccess: %v", err)
	}
	if readded.ModelAccess == nil || readded.ModelAccess.RuleID == origMARuleID || readded.ModelAccess.RuleID.Validate() != nil {
		t.Fatalf("re-added ModelAccess.RuleID = %+v, want fresh valid ID != %s", readded.ModelAccess, origMARuleID)
	}
}

func TestStage3EffectivePolicyDistinguishesDurabilitiesModelAccessAndRestoreEpoch(t *testing.T) {
	ctx := context.Background()
	db, keys, svc, nowMS := openGovernanceTestEnv(t)
	anchor := int64(1700000000000)
	if _, err := db.Exec(`insert into settings (key, value, updated_at_ms) values ('fresh_usage_collection_started_at_ms', '1', 1)`); err != nil {
		t.Fatalf("seed collection start: %v", err)
	}
	*nowMS = anchor + 2*60*60*1000 // 2h after anchor

	reqID, _ := identity.NewAPIKeyID()
	keyRes, _, err := keys.CreateNamed(ctx, string(reqID), "Stage3 Effective Key")
	if err != nil {
		t.Fatalf("CreateNamed: %v", err)
	}
	keyID := keyRes.Key.ID

	ev1TS := anchor + 30*60*1000
	ev2TS := anchor + 90*60*1000
	if _, err := db.Exec(`insert into usage_events(id,event_hash,timestamp_ms,timestamp,model,total_tokens,failed,created_at_ms)
		values (1,'ev-s3-1',?,'2023-11-14T22:43:20Z','m',300,0,1),
		       (2,'ev-s3-2',?,'2023-11-14T23:43:20Z','m',450,0,1)`, ev1TS, ev2TS); err != nil {
		t.Fatalf("insert usage_events: %v", err)
	}
	if _, err := db.Exec(`insert into gateway_usage_identity_projection_v1
		(usage_event_id,event_hash,evidence_timestamp_ms,api_key_state,api_key_id,credential_state,schema_version,projected_at_ms)
		values (1,'ev-s3-1',?,'mapped',?,'unknown',1,1),
		       (2,'ev-s3-2',?,'mapped',?,'unknown',1,1)`, ev1TS, keyID, ev2TS, keyID); err != nil {
		t.Fatalf("insert projection rows: %v", err)
	}
	if _, err := db.Exec(`update gateway_usage_identity_projection_state set status='ready', last_processed_event_id=2, binding_revision=0 where state_name='canonical_identity_v1'`); err != nil {
		t.Fatalf("update projection state: %v", err)
	}

	rolling5h := governance.WindowInput{Kind: resourcepolicy.WindowRolling, DurationMS: new(int64(5 * 60 * 60 * 1000))}
	fixed24h := governance.WindowInput{Kind: resourcepolicy.WindowFixed, DurationMS: new(int64(24 * 60 * 60 * 1000)), AnchorAtMS: &anchor}

	pol, err := svc.CreatePolicy(ctx, governance.CreatePolicyRequest{
		Name: "Mixed Diagnostic Policy",
		Rules: []governance.QuotaRuleInput{
			{
				Metric:     resourcepolicy.MetricToken,
				LimitValue: 1000,
				Window:     fixed24h,
			},
			{
				Metric:      resourcepolicy.MetricRequest,
				Enforcement: resourcepolicy.EnforcementHard,
				Action:      resourcepolicy.ActionReject,
				Durability:  resourcepolicy.DurabilityRuntimeLocal,
				LimitValue:  50,
				Window:      rolling5h,
			},
			{
				Metric:      resourcepolicy.MetricRequest,
				Enforcement: resourcepolicy.EnforcementHard,
				Action:      resourcepolicy.ActionReject,
				Durability:  resourcepolicy.DurabilityCrashDurable,
				LimitValue:  200,
				Window:      fixed24h,
			},
		},
		ModelAccess: &governance.ModelAccessInput{
			Mode:                 resourcepolicy.ModelAccessAllowlist,
			Models:               []string{"gpt-6-astra", "claude-4-sonnet"},
			DenyReservedPrefixes: true,
		},
	})
	if err != nil {
		t.Fatalf("CreatePolicy: %v", err)
	}
	if _, err := svc.BindKeyPolicy(ctx, string(keyID), governance.BindKeyPolicyRequest{PolicyID: pol.ID}); err != nil {
		t.Fatalf("BindKeyPolicy: %v", err)
	}

	eff, err := svc.GetKeyEffectivePolicy(ctx, keyID, *nowMS)
	if err != nil {
		t.Fatalf("GetKeyEffectivePolicy: %v", err)
	}
	if eff.RestoreEpoch != 1 {
		t.Fatalf("initial RestoreEpoch = %d, want 1", eff.RestoreEpoch)
	}
	if eff.ModelAccess == nil {
		t.Fatal("expected non-nil eff.ModelAccess")
	}
	if eff.ModelAccess.RuleID != pol.ModelAccess.RuleID ||
		eff.ModelAccess.Mode != resourcepolicy.ModelAccessAllowlist ||
		!eff.ModelAccess.DenyReservedPrefixes ||
		eff.ModelAccess.Scope != governance.ModelAccessScopeEntryRequestedModel ||
		!slices.Equal(eff.ModelAccess.Models, []string{"gpt-6-astra", "claude-4-sonnet"}) {
		t.Fatalf("unexpected eff.ModelAccess = %+v", eff.ModelAccess)
	}
	if len(eff.QuotaRules) != 3 {
		t.Fatalf("len(eff.QuotaRules) = %d, want 3", len(eff.QuotaRules))
	}

	// Rule 0: observed token rule -> complete Manager observation.
	r0 := eff.QuotaRules[0]
	if r0.Enforcement != resourcepolicy.EnforcementObserved || r0.Action != resourcepolicy.ActionNotify || r0.Durability != resourcepolicy.DurabilityNone {
		t.Fatalf("rule[0] enforcement/action/durability = (%q, %q, %q), want (observed, notify, none)", r0.Enforcement, r0.Action, r0.Durability)
	}
	if r0.CoverageStatus != governance.CoverageStatusComplete || r0.Used == nil || *r0.Used != 750 || r0.Remaining == nil || *r0.Remaining != 250 {
		t.Fatalf("rule[0] observation unexpected: %+v", r0)
	}

	// Rule 1: hard + runtime_local -> strictly distinguished from observed and crash_durable; never conflated with usage_events.
	r1 := eff.QuotaRules[1]
	if r1.Enforcement != resourcepolicy.EnforcementHard || r1.Action != resourcepolicy.ActionReject || r1.Durability != resourcepolicy.DurabilityRuntimeLocal {
		t.Fatalf("rule[1] enforcement/action/durability = (%q, %q, %q), want (hard, reject, runtime_local)", r1.Enforcement, r1.Action, r1.Durability)
	}
	if r1.CoverageStatus != governance.CoverageStatusUnavailable || r1.CoverageReason != "ingress_runtime_local_enforced" || r1.Used != nil || r1.Remaining != nil {
		t.Fatalf("rule[1] hard runtime_local coverage unexpected: %+v", r1)
	}
	if r1.WindowStartMS == nil || r1.WindowEndMS == nil {
		t.Fatalf("rule[1] expected live rolling window bounds, got %+v", r1)
	}

	// Rule 2: hard + crash_durable -> strictly distinguished from runtime_local; fixed window nextResetAtMs populated.
	r2 := eff.QuotaRules[2]
	if r2.Enforcement != resourcepolicy.EnforcementHard || r2.Action != resourcepolicy.ActionReject || r2.Durability != resourcepolicy.DurabilityCrashDurable {
		t.Fatalf("rule[2] enforcement/action/durability = (%q, %q, %q), want (hard, reject, crash_durable)", r2.Enforcement, r2.Action, r2.Durability)
	}
	if r2.CoverageStatus != governance.CoverageStatusUnavailable || r2.CoverageReason != "ingress_crash_durable_enforced" || r2.Used != nil || r2.Remaining != nil {
		t.Fatalf("rule[2] hard crash_durable coverage unexpected: %+v", r2)
	}
	if r2.NextResetAtMS == nil || *r2.NextResetAtMS != anchor+24*60*60*1000 {
		t.Fatalf("rule[2] NextResetAtMS = %v, want %d", r2.NextResetAtMS, anchor+24*60*60*1000)
	}

	// BumpRestoreEpoch atomically increments restoreEpoch and governanceRevision, reflected in EffectivePolicy.
	prevRev := eff.GovernanceRevision
	*nowMS += 5000
	bumped, err := svc.BumpRestoreEpoch(ctx)
	if err != nil {
		t.Fatalf("BumpRestoreEpoch: %v", err)
	}
	if bumped.RestoreEpoch != 2 || bumped.GovernanceRevision != prevRev+1 || bumped.EnforcementStatus != governance.EnforcementStatusPending {
		t.Fatalf("bumped = %+v, want restoreEpoch=2 revision=%d pending", bumped, prevRev+1)
	}
	effAfter, err := svc.GetKeyEffectivePolicy(ctx, keyID, *nowMS)
	if err != nil {
		t.Fatalf("GetKeyEffectivePolicy after bump: %v", err)
	}
	if effAfter.RestoreEpoch != 2 || effAfter.GovernanceRevision != prevRev+1 {
		t.Fatalf("effAfter = (restoreEpoch=%d, rev=%d), want (2, %d)", effAfter.RestoreEpoch, effAfter.GovernanceRevision, prevRev+1)
	}

	// Disabling policy omits ModelAccess and QuotaRules from effective view.
	if _, err := svc.SetPolicyState(ctx, string(pol.ID), governance.SetPolicyStateRequest{ExpectedRevision: pol.Revision, State: resourcepolicy.StateDisabled}); err != nil {
		t.Fatalf("SetPolicyState disabled: %v", err)
	}
	effDisabled, err := svc.GetKeyEffectivePolicy(ctx, keyID, *nowMS)
	if err != nil {
		t.Fatalf("GetKeyEffectivePolicy disabled: %v", err)
	}
	if effDisabled.ModelAccess != nil || len(effDisabled.QuotaRules) != 0 {
		t.Fatalf("disabled policy must not project ModelAccess or QuotaRules: %+v", effDisabled)
	}
}

func TestStage3BumpRestoreEpochFreshDBAndConcurrentMonotonic(t *testing.T) {
	ctx := context.Background()
	_, _, svc, _ := openGovernanceTestEnv(t)

	// Fresh DB with no governance_policy_state row bumps from default (1,1) -> (2,2).
	first, err := svc.BumpRestoreEpoch(ctx)
	if err != nil {
		t.Fatalf("first BumpRestoreEpoch: %v", err)
	}
	if first.RestoreEpoch != 2 || first.GovernanceRevision != 2 {
		t.Fatalf("first bump = %+v, want (restoreEpoch=2, revision=2)", first)
	}

	// Concurrent bumps under -race produce unique strictly monotonic pairs.
	const workers = 8
	var wg sync.WaitGroup
	results := make([]governance.RestoreEpochView, workers)
	errs := make([]error, workers)
	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			results[idx], errs[idx] = svc.BumpRestoreEpoch(ctx)
		}(i)
	}
	wg.Wait()

	seenEpochs := make(map[uint64]bool, workers)
	seenRevs := make(map[int64]bool, workers)
	for i := range workers {
		if errs[i] != nil {
			t.Fatalf("concurrent BumpRestoreEpoch[%d] failed: %v", i, errs[i])
		}
		if seenEpochs[results[i].RestoreEpoch] {
			t.Fatalf("duplicate restoreEpoch %d", results[i].RestoreEpoch)
		}
		if seenRevs[results[i].GovernanceRevision] {
			t.Fatalf("duplicate governanceRevision %d", results[i].GovernanceRevision)
		}
		seenEpochs[results[i].RestoreEpoch] = true
		seenRevs[results[i].GovernanceRevision] = true
	}
	for want := uint64(3); want <= 2+workers; want++ {
		if !seenEpochs[want] {
			t.Fatalf("missing restoreEpoch %d in concurrent results", want)
		}
	}
}

func TestStage3BumpRestoreEpochMinRestoreEpochJumpAndValidation(t *testing.T) {
	ctx := context.Background()
	_, _, svc, _ := openGovernanceTestEnv(t)

	// Invalid minRestoreEpoch values fail with ErrInvalidInput without mutating state.
	for _, bad := range []uint64{0, 1, uint64(math.MaxInt64) + 1} {
		if _, err := svc.BumpRestoreEpoch(ctx, bad); !errors.Is(err, governance.ErrInvalidInput) {
			t.Fatalf("BumpRestoreEpoch(%d) err = %v, want ErrInvalidInput", bad, err)
		}
	}
	if _, err := svc.BumpRestoreEpoch(ctx, 2, 3); !errors.Is(err, governance.ErrInvalidInput) {
		t.Fatalf("BumpRestoreEpoch(2, 3) err = %v, want ErrInvalidInput", err)
	}

	// Multi-epoch jump from initial epoch 1 directly to 5.
	jumped, err := svc.BumpRestoreEpoch(ctx, 5)
	if err != nil {
		t.Fatalf("BumpRestoreEpoch(5): %v", err)
	}
	if jumped.RestoreEpoch != 5 || jumped.GovernanceRevision != 2 {
		t.Fatalf("jumped = %+v, want (restoreEpoch=5, revision=2)", jumped)
	}

	// Next plain bump advances monotonically 5 -> 6.
	next, err := svc.BumpRestoreEpoch(ctx)
	if err != nil {
		t.Fatalf("BumpRestoreEpoch(): %v", err)
	}
	if next.RestoreEpoch != 6 || next.GovernanceRevision != 3 {
		t.Fatalf("next = %+v, want (restoreEpoch=6, revision=3)", next)
	}

	// Lower or equal minRestoreEpoch never regresses or stalls (strictly monotonic max(cur+1, min)).
	lower, err := svc.BumpRestoreEpoch(ctx, 3)
	if err != nil {
		t.Fatalf("BumpRestoreEpoch(3): %v", err)
	}
	if lower.RestoreEpoch != 7 || lower.GovernanceRevision != 4 {
		t.Fatalf("lower = %+v, want (restoreEpoch=7, revision=4)", lower)
	}
	equal, err := svc.BumpRestoreEpoch(ctx, 7)
	if err != nil {
		t.Fatalf("BumpRestoreEpoch(7): %v", err)
	}
	if equal.RestoreEpoch != 8 || equal.GovernanceRevision != 5 {
		t.Fatalf("equal = %+v, want (restoreEpoch=8, revision=5)", equal)
	}
}
