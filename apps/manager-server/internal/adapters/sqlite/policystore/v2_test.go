package policystore_test

import (
	"errors"
	"sync"
	"testing"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/resourcepolicy"
	ports "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/ports/policystore"
)

func TestPolicyStoreV2MultiWindowRuleRetirementAndDeleteProtection(t *testing.T) {
	_, store, idRepo := open(t)
	policyID, _ := resourcepolicy.NewPolicyID()
	r5h, _ := resourcepolicy.NewRuleID()
	r24h, _ := resourcepolicy.NewRuleID()
	r7d, _ := resourcepolicy.NewRuleID()
	rRPM, _ := resourcepolicy.NewRuleID()

	dur5h := int64(5 * 3600 * 1000)
	dur24h := int64(24 * 3600 * 1000)
	dur7d := int64(7 * 24 * 3600 * 1000)

	initial := resourcepolicy.QuotaPolicy{
		ID:       policyID,
		Name:     "Tier A",
		Revision: resourcepolicy.InitialRevision,
		State:    resourcepolicy.StateActive,
		PolicySpec: resourcepolicy.PolicySpec{
			Enforcement: resourcepolicy.EnforcementObserved,
			Action:      resourcepolicy.ActionNotify,
			Rules: []resourcepolicy.QuotaRule{
				{ID: r5h, Metric: resourcepolicy.MetricRequest, LimitValue: 50, Window: resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowRolling, DurationMS: &dur5h}},
				{ID: r24h, Metric: resourcepolicy.MetricRequest, LimitValue: 200, Window: resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowRolling, DurationMS: &dur24h}},
				{ID: r7d, Metric: resourcepolicy.MetricRequest, LimitValue: 1000, Window: resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowRolling, DurationMS: &dur7d}},
			},
			Traffic: &resourcepolicy.TrafficSpec{RPM: 60, Burst: 10, RPMRuleID: rRPM},
		},
		CreatedAtMS: 1000,
		UpdatedAtMS: 1000,
	}
	if err := store.CreatePolicy(ctx, initial); err != nil {
		t.Fatalf("CreatePolicy v2: %v", err)
	}

	loaded, err := store.LoadPolicy(ctx, policyID)
	if err != nil {
		t.Fatalf("LoadPolicy v2: %v", err)
	}
	if loaded.Name != "Tier A" || len(loaded.Rules) != 3 || loaded.Traffic == nil || loaded.Traffic.RPM != 60 || loaded.Traffic.RPMRuleID != rRPM {
		t.Fatalf("loaded mismatch: %+v", loaded)
	}

	// Update keeping r5h (limit adjusted) and r24h, removing r7d -> r7d must be retired.
	updated, err := store.UpdatePolicy(ctx, policyID, loaded.Revision, "Tier A+", resourcepolicy.PolicySpec{
		Enforcement: resourcepolicy.EnforcementObserved,
		Action:      resourcepolicy.ActionNotify,
		Rules: []resourcepolicy.QuotaRule{
			{ID: r5h, Metric: resourcepolicy.MetricRequest, LimitValue: 75, Window: resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowRolling, DurationMS: &dur5h}},
			{ID: r24h, Metric: resourcepolicy.MetricRequest, LimitValue: 200, Window: resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowRolling, DurationMS: &dur24h}},
		},
		Traffic: &resourcepolicy.TrafficSpec{RPM: 90, Burst: 15, RPMRuleID: rRPM},
	}, 2000)
	if err != nil {
		t.Fatalf("UpdatePolicy: %v", err)
	}
	if updated.Revision != 2 || updated.Name != "Tier A+" || len(updated.Rules) != 2 || updated.Rules[0].ID != r5h {
		t.Fatalf("unexpected updated policy: %+v", updated)
	}

	retired, err := store.ListRetiredRuleIDs(ctx, policyID)
	if err != nil || len(retired) != 1 || retired[0] != r7d {
		t.Fatalf("retired rule IDs = %v, %v; want [%s]", retired, err, r7d)
	}

	// Attempting to reuse retired RuleID r7d must be rejected.
	_, err = store.UpdatePolicy(ctx, policyID, updated.Revision, "Tier A+", resourcepolicy.PolicySpec{
		Enforcement: resourcepolicy.EnforcementObserved,
		Action:      resourcepolicy.ActionNotify,
		Rules: []resourcepolicy.QuotaRule{
			{ID: r5h, Metric: resourcepolicy.MetricRequest, LimitValue: 75, Window: resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowRolling, DurationMS: &dur5h}},
			{ID: r7d, Metric: resourcepolicy.MetricRequest, LimitValue: 999, Window: resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowRolling, DurationMS: &dur7d}},
		},
	}, 3000)
	if !errors.Is(err, ports.ErrRuleIDRetired) {
		t.Fatalf("reusing retired RuleID err = %v, want ErrRuleIDRetired", err)
	}

	// Bind an API key -> DeletePolicy must fail with ErrPolicyInUse until unbound.
	keyID := seedKey(t, idRepo, "sk-v2-bound-key").ID
	if _, err := store.UpsertBinding(ctx, keyID, policyID, true, 4000); err != nil {
		t.Fatalf("UpsertBinding: %v", err)
	}
	if count, err := store.CountBindingsByPolicy(ctx, policyID); err != nil || count != 1 {
		t.Fatalf("CountBindingsByPolicy = %d, %v; want 1", count, err)
	}
	if err := store.DeletePolicy(ctx, policyID, 5000); !errors.Is(err, ports.ErrPolicyInUse) {
		t.Fatalf("DeletePolicy while bound err = %v, want ErrPolicyInUse", err)
	}
	if err := store.UnbindAPIKey(ctx, keyID, 6000); err != nil {
		t.Fatalf("UnbindAPIKey: %v", err)
	}
	if err := store.DeletePolicy(ctx, policyID, 7000); err != nil {
		t.Fatalf("DeletePolicy after unbind: %v", err)
	}
	if _, err := store.LoadPolicy(ctx, policyID); !errors.Is(err, ports.ErrNotFound) {
		t.Fatalf("LoadPolicy after delete err = %v, want ErrNotFound", err)
	}
}
func TestPolicyStoreV2ConcurrentCASUpdate(t *testing.T) {
	_, store, _ := open(t)
	policyID, _ := resourcepolicy.NewPolicyID()
	r1, _ := resourcepolicy.NewRuleID()
	dur := int64(3600 * 1000)
	if err := store.CreatePolicy(ctx, resourcepolicy.QuotaPolicy{
		ID:       policyID,
		Name:     "Race",
		Revision: resourcepolicy.InitialRevision,
		State:    resourcepolicy.StateActive,
		PolicySpec: resourcepolicy.PolicySpec{
			Enforcement: resourcepolicy.EnforcementObserved,
			Action:      resourcepolicy.ActionNotify,
			Rules:       []resourcepolicy.QuotaRule{{ID: r1, Metric: resourcepolicy.MetricRequest, LimitValue: 10, Window: resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowRolling, DurationMS: &dur}}},
		},
		CreatedAtMS: 1000,
		UpdatedAtMS: 1000,
	}); err != nil {
		t.Fatalf("CreatePolicy: %v", err)
	}

	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for i := range 2 {
		wg.Add(1)
		go func(limit int64) {
			defer wg.Done()
			_, err := store.UpdatePolicy(ctx, policyID, 1, "Race", resourcepolicy.PolicySpec{
				Enforcement: resourcepolicy.EnforcementObserved,
				Action:      resourcepolicy.ActionNotify,
				Rules:       []resourcepolicy.QuotaRule{{ID: r1, Metric: resourcepolicy.MetricRequest, LimitValue: limit, Window: resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowRolling, DurationMS: &dur}}},
			}, 2000+limit)
			errs <- err
		}(int64(20 + i*10))
	}
	wg.Wait()
	close(errs)

	successes, conflicts := 0, 0
	for err := range errs {
		if err == nil {
			successes++
		} else if errors.Is(err, ports.ErrRevisionConflict) {
			conflicts++
		} else {
			t.Fatalf("unexpected concurrent error: %v", err)
		}
	}
	if successes != 1 || conflicts != 1 {
		t.Fatalf("concurrent CAS outcomes = %d successes, %d conflicts; want 1 and 1", successes, conflicts)
	}
}

func TestPolicyStoreV2PureRuleReorderPersistsPositionsAndIncrementsRevision(t *testing.T) {
	db, store, _ := open(t)
	policyID, _ := resourcepolicy.NewPolicyID()
	r5h, _ := resourcepolicy.NewRuleID()
	r24h, _ := resourcepolicy.NewRuleID()
	r7d, _ := resourcepolicy.NewRuleID()

	dur5h := int64(5 * 3600 * 1000)
	dur24h := int64(24 * 3600 * 1000)
	dur7d := int64(7 * 24 * 3600 * 1000)

	rule5h := resourcepolicy.QuotaRule{ID: r5h, Metric: resourcepolicy.MetricRequest, LimitValue: 50, Window: resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowRolling, DurationMS: &dur5h}}
	rule24h := resourcepolicy.QuotaRule{ID: r24h, Metric: resourcepolicy.MetricRequest, LimitValue: 200, Window: resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowRolling, DurationMS: &dur24h}}
	rule7d := resourcepolicy.QuotaRule{ID: r7d, Metric: resourcepolicy.MetricRequest, LimitValue: 1000, Window: resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowRolling, DurationMS: &dur7d}}

	if err := store.CreatePolicy(ctx, resourcepolicy.QuotaPolicy{
		ID:       policyID,
		Name:     "Ordered Plan",
		Revision: resourcepolicy.InitialRevision,
		State:    resourcepolicy.StateActive,
		PolicySpec: resourcepolicy.PolicySpec{
			Enforcement: resourcepolicy.EnforcementObserved,
			Action:      resourcepolicy.ActionNotify,
			Rules:       []resourcepolicy.QuotaRule{rule5h, rule24h, rule7d},
		},
		CreatedAtMS: 1000,
		UpdatedAtMS: 1000,
	}); err != nil {
		t.Fatalf("CreatePolicy: %v", err)
	}

	// Pure reorder: identical name, enforcement, action, traffic, and rule contents,
	// only changing rule slice order [r5h, r24h, r7d] -> [r7d, r5h, r24h].
	reorderedSpec := resourcepolicy.PolicySpec{
		Enforcement: resourcepolicy.EnforcementObserved,
		Action:      resourcepolicy.ActionNotify,
		Rules:       []resourcepolicy.QuotaRule{rule7d, rule5h, rule24h},
	}
	updated, err := store.UpdatePolicy(ctx, policyID, 1, "Ordered Plan", reorderedSpec, 2000)
	if err != nil {
		t.Fatalf("UpdatePolicy reorder: %v", err)
	}
	if updated.Revision != 2 {
		t.Fatalf("reordered policy revision = %d, want 2", updated.Revision)
	}

	loaded, err := store.LoadPolicy(ctx, policyID)
	if err != nil {
		t.Fatalf("LoadPolicy after reorder: %v", err)
	}
	if loaded.Revision != 2 || len(loaded.Rules) != 3 ||
		loaded.Rules[0].ID != r7d || loaded.Rules[1].ID != r5h || loaded.Rules[2].ID != r24h {
		t.Fatalf("loaded rule order = [%s, %s, %s] rev=%d, want [%s, %s, %s] rev=2",
			loaded.Rules[0].ID, loaded.Rules[1].ID, loaded.Rules[2].ID, loaded.Revision, r7d, r5h, r24h)
	}

	// Verify persisted position column directly.
	rows, err := db.QueryContext(ctx, `select rule_id, position from gateway_quota_policy_rules_v2 where policy_id = ? order by position asc`, policyID)
	if err != nil {
		t.Fatalf("query positions: %v", err)
	}
	defer rows.Close()
	wantOrder := []resourcepolicy.RuleID{r7d, r5h, r24h}
	idx := 0
	for rows.Next() {
		var gotID resourcepolicy.RuleID
		var pos int
		if err := rows.Scan(&gotID, &pos); err != nil {
			t.Fatalf("scan position: %v", err)
		}
		if idx >= len(wantOrder) || gotID != wantOrder[idx] || pos != idx {
			t.Fatalf("row %d = (%s, pos=%d), want (%s, pos=%d)", idx, gotID, pos, wantOrder[idx], idx)
		}
		idx++
	}
	if idx != 3 {
		t.Fatalf("persisted rule rows = %d, want 3", idx)
	}
	if retired, err := store.ListRetiredRuleIDs(ctx, policyID); err != nil || len(retired) != 0 {
		t.Fatalf("pure reorder must not retire any rule IDs: %v (%v)", retired, err)
	}

	// Submitting the exact same order again remains an idempotent no-op.
	noop, err := store.UpdatePolicy(ctx, policyID, 2, "Ordered Plan", reorderedSpec, 3000)
	if err != nil {
		t.Fatalf("UpdatePolicy idempotent same-order: %v", err)
	}
	if noop.Revision != 2 {
		t.Fatalf("same-order update incremented revision to %d, want 2", noop.Revision)
	}
}
