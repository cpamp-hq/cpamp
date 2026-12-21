package governance_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	sqlitedecisions "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/adapters/sqlite/decisionstore"
	sqliteobs "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/adapters/sqlite/quotaobservation"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/application/quotaevaluation"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/identity"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/resourcepolicy"
	keyrepo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/freshkeys"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/sqlite"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/security"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/freshkeys"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/governance"
)

func openGovernanceTestEnv(t *testing.T) (*sql.DB, *freshkeys.Service, *governance.Service, *int64) {
	t.Helper()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "gov.sqlite"))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := sqlite.Migrate(db); err != nil {
		t.Fatalf("sqlite.Migrate: %v", err)
	}
	protector, err := security.NewProtector([]byte("governance-service-test-key-32!!"))
	if err != nil {
		t.Fatalf("security.NewProtector: %v", err)
	}
	nowMS := int64(1_700_000_000_000)
	keys := freshkeys.New(keyrepo.New(db), protector, freshkeys.WithClock(func() int64 { return nowMS }))
	gov := governance.New(db, governance.WithClock(func() int64 { return nowMS }))
	return db, keys, gov, &nowMS
}

func TestGovernancePolicyCRUDRuleIDRetentionRetirementAndDeleteGuard(t *testing.T) {
	ctx := context.Background()
	_, keys, gov, nowMS := openGovernanceTestEnv(t)

	dur5h := int64(5 * 3600 * 1000)
	dur24h := int64(24 * 3600 * 1000)
	dur7d := int64(7 * 24 * 3600 * 1000)

	// Create policy without supplying RuleIDs -> auto-assigned for quota and traffic rules.
	created, err := gov.CreatePolicy(ctx, governance.CreatePolicyRequest{
		Name: "  Standard Multi-Window  ",
		Rules: []governance.QuotaRuleInput{
			{Metric: resourcepolicy.MetricRequest, LimitValue: 100, Window: governance.WindowInput{Kind: resourcepolicy.WindowRolling, DurationMS: &dur5h}},
			{Metric: resourcepolicy.MetricRequest, LimitValue: 400, Window: governance.WindowInput{Kind: resourcepolicy.WindowRolling, DurationMS: &dur24h}},
			{Metric: resourcepolicy.MetricToken, LimitValue: 500_000, Window: governance.WindowInput{Kind: resourcepolicy.WindowRolling, DurationMS: &dur7d}},
		},
		Traffic: &governance.TrafficInput{
			RPM:                 60,
			Burst:               10,
			MaxConcurrent:       4,
			MaxRequestBodyBytes: 1 << 20,
		},
	})
	if err != nil {
		t.Fatalf("CreatePolicy: %v", err)
	}
	if created.Name != "Standard Multi-Window" || created.Revision != 1 || len(created.Rules) != 3 {
		t.Fatalf("unexpected created policy: %+v", created)
	}
	for i, r := range created.Rules {
		if err := r.ID.Validate(); err != nil {
			t.Fatalf("rule %d RuleID invalid: %v", i, err)
		}
	}
	if created.Traffic == nil || created.Traffic.RPMRuleID.Validate() != nil || created.Traffic.ConcurrencyRuleID.Validate() != nil || created.Traffic.BodySizeRuleID.Validate() != nil {
		t.Fatalf("expected auto-assigned traffic RuleIDs: %+v", created.Traffic)
	}

	origRule0 := created.Rules[0].ID
	removedRule1 := created.Rules[1].ID
	origRule2 := created.Rules[2].ID
	origRPMRule := created.Traffic.RPMRuleID

	// Update: edit rule 0 limit (keep ID), remove rule 1 (retires removedRule1),
	// keep rule 2, add a brand-new 4th rule (auto-assigned ID), keep RPM (preserving origRPMRule).
	*nowMS += 1000
	updated, err := gov.UpdatePolicy(ctx, string(created.ID), governance.UpdatePolicyRequest{
		ExpectedRevision: created.Revision,
		Name:             "Standard Multi-Window v2",
		Rules: []governance.QuotaRuleInput{
			{ID: origRule0, Metric: resourcepolicy.MetricRequest, LimitValue: 150, Window: governance.WindowInput{Kind: resourcepolicy.WindowRolling, DurationMS: &dur5h}},
			{ID: origRule2, Metric: resourcepolicy.MetricToken, LimitValue: 500_000, Window: governance.WindowInput{Kind: resourcepolicy.WindowRolling, DurationMS: &dur7d}},
			{Metric: resourcepolicy.MetricRequest, LimitValue: 2000, Window: governance.WindowInput{Kind: resourcepolicy.WindowRolling, DurationMS: &dur7d}},
		},
		Traffic: &governance.TrafficInput{RPM: 120, Burst: 20},
	})
	if err != nil {
		t.Fatalf("UpdatePolicy: %v", err)
	}
	if updated.Revision != 2 || len(updated.Rules) != 3 {
		t.Fatalf("unexpected updated policy: %+v", updated)
	}
	if updated.Rules[0].ID != origRule0 || updated.Rules[1].ID != origRule2 {
		t.Fatalf("non-deleted RuleIDs must be preserved: got %s, %s", updated.Rules[0].ID, updated.Rules[1].ID)
	}
	if updated.Rules[2].ID == "" || updated.Rules[2].ID == removedRule1 {
		t.Fatalf("new rule must receive fresh non-retired RuleID: %s", updated.Rules[2].ID)
	}
	if updated.Traffic == nil || updated.Traffic.RPMRuleID != origRPMRule {
		t.Fatalf("existing RPM RuleID must be preserved: got %+v, want %s", updated.Traffic, origRPMRule)
	}

	// Stale expectedRevision returns ErrRevisionConflict.
	if _, err := gov.UpdatePolicy(ctx, string(created.ID), governance.UpdatePolicyRequest{
		ExpectedRevision: 1,
		Name:             "Stale",
		Rules:            []governance.QuotaRuleInput{{ID: origRule0, Metric: resourcepolicy.MetricRequest, LimitValue: 10, Window: governance.WindowInput{Kind: resourcepolicy.WindowRolling, DurationMS: &dur5h}}},
	}); !errors.Is(err, governance.ErrRevisionConflict) {
		t.Fatalf("stale update err = %v, want ErrRevisionConflict", err)
	}

	// Reusing retired RuleID must be rejected.
	if _, err := gov.UpdatePolicy(ctx, string(created.ID), governance.UpdatePolicyRequest{
		ExpectedRevision: updated.Revision,
		Name:             "Reuse Retired",
		Rules: []governance.QuotaRuleInput{
			{ID: removedRule1, Metric: resourcepolicy.MetricRequest, LimitValue: 10, Window: governance.WindowInput{Kind: resourcepolicy.WindowRolling, DurationMS: &dur5h}},
		},
	}); !errors.Is(err, governance.ErrRuleIDRetired) {
		t.Fatalf("retired RuleID reuse err = %v, want ErrRuleIDRetired", err)
	}

	// Bind key -> DeletePolicy returns ErrPolicyInUse; unbind -> DeletePolicy succeeds.
	reqID, _ := identity.NewAPIKeyID()
	keyRes, _, err := keys.CreateNamed(ctx, string(reqID), "Bound Key")
	if err != nil {
		t.Fatalf("CreateNamed: %v", err)
	}
	binding, err := gov.BindKeyPolicy(ctx, string(keyRes.Key.ID), governance.BindKeyPolicyRequest{PolicyID: created.ID})
	if err != nil || !binding.Enabled || binding.PolicyID != created.ID {
		t.Fatalf("BindKeyPolicy = %+v, %v", binding, err)
	}
	if err := gov.DeletePolicy(ctx, string(created.ID)); !errors.Is(err, governance.ErrPolicyInUse) {
		t.Fatalf("DeletePolicy while bound err = %v, want ErrPolicyInUse", err)
	}
	if err := gov.UnbindKeyPolicy(ctx, string(keyRes.Key.ID)); err != nil {
		t.Fatalf("UnbindKeyPolicy: %v", err)
	}
	if err := gov.DeletePolicy(ctx, string(created.ID)); err != nil {
		t.Fatalf("DeletePolicy after unbind: %v", err)
	}
}

func TestGetKeyEffectivePolicyDiagnosticsCoverageAndStates(t *testing.T) {
	ctx := context.Background()
	db, keys, gov, nowMS := openGovernanceTestEnv(t)

	// Create a client key.
	reqID, _ := identity.NewAPIKeyID()
	keyRes, _, err := keys.CreateNamed(ctx, string(reqID), "Diag Key")
	if err != nil {
		t.Fatalf("CreateNamed: %v", err)
	}
	keyID := keyRes.Key.ID

	// 1. Unbound active key -> enforcementStatus="unset", empty quotaRules.
	unbound, err := gov.GetKeyEffectivePolicy(ctx, keyID, *nowMS)
	if err != nil {
		t.Fatalf("unbound GetKeyEffectivePolicy: %v", err)
	}
	if unbound.Lifecycle != "active" || unbound.EnforcementStatus != governance.EnforcementStatusUnset || unbound.Binding != nil || len(unbound.QuotaRules) != 0 {
		t.Fatalf("unexpected unbound view: %+v", unbound)
	}

	// 2. Paused key (still unbound) -> lifecycle="paused", enforcementStatus="pending".
	if _, err := keys.Pause(ctx, string(keyID)); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	pausedView, err := gov.GetKeyEffectivePolicy(ctx, keyID, *nowMS)
	if err != nil {
		t.Fatalf("paused GetKeyEffectivePolicy: %v", err)
	}
	if !pausedView.Paused || pausedView.Lifecycle != "paused" || pausedView.EnforcementStatus != governance.EnforcementStatusPending {
		t.Fatalf("unexpected paused view: %+v", pausedView)
	}
	if _, err := keys.Resume(ctx, string(keyID)); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if _, err := db.Exec(`insert into settings (key, value, updated_at_ms) values ('fresh_usage_collection_started_at_ms', '1', 1)`); err != nil {
		t.Fatalf("seed collection start: %v", err)
	}

	// 3. Bind a multi-window policy (5h rolling request, 24h fixed request, 24h fixed token, monthly cost) + traffic.
	dur5h := int64(5 * 3600 * 1000)
	dur24h := int64(24 * 3600 * 1000)
	anchor := *nowMS - 3600*1000
	policy, err := gov.CreatePolicy(ctx, governance.CreatePolicyRequest{
		Name: "Diag Policy",
		Rules: []governance.QuotaRuleInput{
			{Metric: resourcepolicy.MetricRequest, LimitValue: 2, Window: governance.WindowInput{Kind: resourcepolicy.WindowRolling, DurationMS: &dur5h}},
			{Metric: resourcepolicy.MetricRequest, LimitValue: 10, Window: governance.WindowInput{Kind: resourcepolicy.WindowFixed, DurationMS: &dur24h, AnchorAtMS: &anchor}},
			{Metric: resourcepolicy.MetricToken, LimitValue: 1000, Window: governance.WindowInput{Kind: resourcepolicy.WindowFixed, DurationMS: &dur24h, AnchorAtMS: &anchor}},
			{Metric: resourcepolicy.MetricCost, LimitValue: 5_000_000, Window: governance.WindowInput{Kind: resourcepolicy.WindowFixed, CalendarMonths: new(int64(1)), AnchorAtMS: &anchor, Timezone: "UTC"}},
		},
		Traffic: &governance.TrafficInput{RPM: 30, Burst: 5, MaxConcurrent: 3, MaxRequestBodyBytes: 512 * 1024},
	})
	if err != nil {
		t.Fatalf("CreatePolicy: %v", err)
	}
	if _, err := gov.BindKeyPolicy(ctx, string(keyID), governance.BindKeyPolicyRequest{PolicyID: policy.ID}); err != nil {
		t.Fatalf("BindKeyPolicy: %v", err)
	}

	// 4. Projection is still 'pending' -> unknown coverage MUST NOT fake used=0!
	pendingProj, err := gov.GetKeyEffectivePolicy(ctx, keyID, *nowMS)
	if err != nil {
		t.Fatalf("pending projection GetKeyEffectivePolicy: %v", err)
	}
	if pendingProj.EnforcementStatus != governance.EnforcementStatusPending || pendingProj.Traffic == nil || pendingProj.Traffic.RPM != 30 {
		t.Fatalf("unexpected pending projection view header: %+v", pendingProj)
	}
	if len(pendingProj.QuotaRules) != 4 {
		t.Fatalf("quotaRules = %d, want 4", len(pendingProj.QuotaRules))
	}
	for i := range 3 {
		r := pendingProj.QuotaRules[i]
		if r.CoverageStatus != governance.CoverageStatusUnknown || r.Used != nil || r.Remaining != nil {
			t.Fatalf("rule %d must report unknown with nil used/remaining when projection pending: %+v", i, r)
		}
	}
	if pendingProj.QuotaRules[3].CoverageStatus != governance.CoverageStatusUnavailable || pendingProj.QuotaRules[3].Used != nil {
		t.Fatalf("cost rule must report unavailable with nil used: %+v", pendingProj.QuotaRules[3])
	}

	// 5. Mark projection ready with 2 usage events -> complete coverage + exact used/remaining + nextResetAtMs + recentDecisions!
	ev1TS := *nowMS - 10_000
	ev2TS := *nowMS - 5_000
	if _, err := db.Exec(`insert into usage_events(id,event_hash,timestamp_ms,timestamp,model,total_tokens,failed,created_at_ms)
		values (1,'h1',?,'2023-11-14T22:13:10Z','m',300,0,1),
		       (2,'h2',?,'2023-11-14T22:13:15Z','m',450,0,1)`, ev1TS, ev2TS); err != nil {
		t.Fatalf("insert usage_events: %v", err)
	}
	if _, err := db.Exec(`insert into gateway_usage_identity_projection_v1
		(usage_event_id,event_hash,evidence_timestamp_ms,api_key_state,api_key_id,credential_state,schema_version,projected_at_ms)
		values (1,'h1',?,'mapped',?,'unknown',1,1),
		       (2,'h2',?,'mapped',?,'unknown',1,1)`, ev1TS, keyID, ev2TS, keyID); err != nil {
		t.Fatalf("insert projection rows: %v", err)
	}
	if _, err := db.Exec(`update gateway_usage_identity_projection_state set status='ready', last_processed_event_id=2, binding_revision=0 where state_name='canonical_identity_v1'`); err != nil {
		t.Fatalf("update projection state: %v", err)
	}

	// Run evaluator so recentDecisions are populated too.
	eval := quotaevaluation.New(sqliteobs.New(db), sqlitedecisions.New(db))
	if _, err := eval.EvaluateUsageEvent(ctx, 2, *nowMS-1000); err != nil {
		t.Fatalf("EvaluateUsageEvent: %v", err)
	}

	readyView, err := gov.GetKeyEffectivePolicy(ctx, keyID, *nowMS)
	if err != nil {
		t.Fatalf("ready GetKeyEffectivePolicy: %v", err)
	}
	// Rule 0: 5h rolling request (limit 2, used 2, remaining 0, thresholdReached=true, nextResetAtMs = ev1TS + dur5h).
	r0 := readyView.QuotaRules[0]
	if r0.CoverageStatus != governance.CoverageStatusComplete || r0.Used == nil || *r0.Used != 2 || r0.Remaining == nil || *r0.Remaining != 0 || !r0.ThresholdReached {
		t.Fatalf("rule 0 mismatch: %+v", r0)
	}
	if r0.NextResetAtMS == nil || *r0.NextResetAtMS != ev1TS+dur5h {
		t.Fatalf("rule 0 nextResetAtMs = %v, want %d", r0.NextResetAtMS, ev1TS+dur5h)
	}
	// Rule 1: 24h fixed request (limit 10, used 2, remaining 8, nextResetAtMs = anchor + dur24h).
	r1 := readyView.QuotaRules[1]
	if r1.CoverageStatus != governance.CoverageStatusComplete || r1.Used == nil || *r1.Used != 2 || r1.Remaining == nil || *r1.Remaining != 8 || r1.ThresholdReached {
		t.Fatalf("rule 1 mismatch: %+v", r1)
	}
	if r1.NextResetAtMS == nil || *r1.NextResetAtMS != anchor+dur24h {
		t.Fatalf("rule 1 nextResetAtMs = %v, want %d", r1.NextResetAtMS, anchor+dur24h)
	}
	// Rule 2: 24h fixed token (limit 1000, used 750, remaining 250).
	r2 := readyView.QuotaRules[2]
	if r2.CoverageStatus != governance.CoverageStatusComplete || r2.Used == nil || *r2.Used != 750 || r2.Remaining == nil || *r2.Remaining != 250 {
		t.Fatalf("rule 2 mismatch: %+v", r2)
	}
	if len(readyView.RecentDecisions) != 4 {
		t.Fatalf("recentDecisions = %d, want 4", len(readyView.RecentDecisions))
	}

	// 6. Add a successful 0-token event -> token rule MUST switch to incomplete with nil used/remaining!
	ev3TS := *nowMS - 1000
	if _, err := db.Exec(`insert into usage_events(id,event_hash,timestamp_ms,timestamp,model,total_tokens,failed,created_at_ms)
		values (3,'h3',?,'2023-11-14T22:13:19Z','m',0,0,1)`, ev3TS); err != nil {
		t.Fatalf("insert zero-token event: %v", err)
	}
	if _, err := db.Exec(`insert into gateway_usage_identity_projection_v1
		(usage_event_id,event_hash,evidence_timestamp_ms,api_key_state,api_key_id,credential_state,schema_version,projected_at_ms)
		values (3,'h3',?,'mapped',?,'unknown',1,1)`, ev3TS, keyID); err != nil {
		t.Fatalf("insert projection 3: %v", err)
	}
	if _, err := db.Exec(`update gateway_usage_identity_projection_state set last_processed_event_id=3 where state_name='canonical_identity_v1'`); err != nil {
		t.Fatalf("update projection state: %v", err)
	}
	incompleteView, err := gov.GetKeyEffectivePolicy(ctx, keyID, *nowMS, governance.WithEnforcementStatus(governance.EnforcementStatusDisabled))
	if err != nil {
		t.Fatalf("incomplete GetKeyEffectivePolicy: %v", err)
	}
	if incompleteView.EnforcementStatus != governance.EnforcementStatusDisabled {
		t.Fatalf("enforcementStatus = %q, want disabled", incompleteView.EnforcementStatus)
	}
	if tokRule := incompleteView.QuotaRules[2]; tokRule.CoverageStatus != governance.CoverageStatusIncomplete || tokRule.Used != nil || tokRule.Remaining != nil {
		t.Fatalf("token rule with 0-token success must report incomplete + nil used/remaining: %+v", tokRule)
	}
}
