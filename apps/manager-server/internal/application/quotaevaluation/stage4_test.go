package quotaevaluation_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"math"
	"path/filepath"
	"testing"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/adapters/sqlite/decisionstore"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/adapters/sqlite/policystore"
	sqliteobs "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/adapters/sqlite/quotaobservation"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/application/quotaevaluation"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/identity"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/resourcepolicy"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/sqlite"
)

func openSoftQuotaTestDB(t *testing.T) (*sql.DB, identity.APIKeyID) {
	t.Helper()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "soft_quota.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := sqlite.Migrate(db); err != nil {
		t.Fatal(err)
	}
	kID, _ := identity.NewAPIKeyID()
	if _, err := db.Exec(`insert into gateway_api_key_identities (id, revision, lifecycle, created_at_ms, updated_at_ms)
		values (?, 1, 'active', 1000, 1000)`, string(kID)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`update gateway_usage_identity_projection_state set status='ready', last_processed_event_id=0, binding_revision=0 where state_name='canonical_identity_v1'`); err != nil {
		t.Fatal(err)
	}
	return db, kID
}

func seedProjectedUsage(t *testing.T, db *sql.DB, id int64, kID identity.APIKeyID, tsMS, tokens int64, model string) {
	t.Helper()
	h := sha256.Sum256([]byte(fmt.Sprintf("ev-%d-%s-%d", id, kID, tsMS)))
	evHash := hex.EncodeToString(h[:])
	if _, err := db.Exec(`insert into usage_events (id, event_hash, timestamp_ms, timestamp, model, requested_model, total_tokens, failed, created_at_ms)
		values (?, ?, ?, '2026-01-01T00:00:00Z', ?, ?, ?, 0, ?)`, id, evHash, tsMS, model, model, tokens, tsMS); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`insert into gateway_usage_identity_projection_v1
		(usage_event_id, event_hash, evidence_timestamp_ms, api_key_state, api_key_id, credential_state, schema_version, projected_at_ms)
		values (?, ?, ?, 'mapped', ?, 'unknown', 1, ?)`, id, evHash, tsMS, string(kID), tsMS+1); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`update gateway_usage_identity_projection_state set last_processed_event_id = max(last_processed_event_id, ?) where state_name='canonical_identity_v1'`, id); err != nil {
		t.Fatal(err)
	}
}

func TestStage4WatermarkStatesAndLowerBoundVsCoverageBlocked(t *testing.T) {
	db, kID := openSoftQuotaTestDB(t)
	ctx := context.Background()

	// Seed 2 events totaling 1200 tokens at ts=5000 and ts=6000.
	seedProjectedUsage(t, db, 1, kID, 5000, 700, "gpt-4o")
	seedProjectedUsage(t, db, 2, kID, 6000, 500, "gpt-4o")

	rID, _ := resourcepolicy.NewRuleID()
	dur := int64(10_000)
	rule := resourcepolicy.QuotaRule{
		ID:            rID,
		Metric:        resourcepolicy.MetricToken,
		LimitValue:    1000,
		Window:        resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowRolling, DurationMS: &dur},
		ModelSelector: "gpt-4o",
		Enforcement:   resourcepolicy.EnforcementSoft,
		Action:        resourcepolicy.ActionReject,
		Durability:    resourcepolicy.DurabilityNone,
	}

	evalAt := func(nowMS int64, snap quotaevaluation.UsageFreshnessSnapshot) (quotaevaluation.UsageWatermark, quotaevaluation.SoftRuleEvaluation) {
		tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		wm, err := quotaevaluation.EvaluateUsageWatermarkTx(ctx, tx, nowMS, snap)
		if err != nil {
			t.Fatal(err)
		}
		res, err := quotaevaluation.EvaluateSoftRuleTx(ctx, tx, quotaevaluation.SoftRuleEvalInput{
			SubjectType:   "key",
			SubjectID:     string(kID),
			APIKeyIDs:     []identity.APIKeyID{kID},
			Rule:          rule,
			NowMS:         nowMS,
			EvalWatermark: wm,
		})
		if err != nil {
			t.Fatal(err)
		}
		return wm.Watermark, res
	}

	// 1. Current & exceeded at now=12000 (window [2001, 12001)): used=1200 >= 1000 -> blocked with exact resumesAtMs = 5000+10000 = 15000!
	wm, res := evalAt(12_000, quotaevaluation.UsageFreshnessSnapshot{Present: true, Phase: "running"})
	if wm.State != "current" || !res.Blocked || res.State != "blocked" || res.Reason != "soft_quota_exceeded" || res.CoverageStatus != "complete" || res.ResumesAtMS != 15_000 {
		t.Fatalf("exceeded complete: wm=%+v res=%+v", wm, res)
	}

	// 2. Time-driven recovery at now=15000 (window [5001, 15001)): ts=5000 rolled off, used=500 < 1000 -> NOT blocked, zero new events!
	wm2, res2 := evalAt(15_000, quotaevaluation.UsageFreshnessSnapshot{Present: true, Phase: "running"})
	if wm2.State != "current" || res2.Blocked || res2.Used != 500 {
		t.Fatalf("time-driven recovery at 15000: wm=%+v res=%+v", wm2, res2)
	}

	// 3. Disconnected while ALREADY exceeded at now=12000 -> LOWER-BOUND "blocked", resumesAtMs MUST be 0!
	wm3, res3 := evalAt(12_000, quotaevaluation.UsageFreshnessSnapshot{Present: true, Phase: "stopped"})
	if wm3.State != "disconnected" || !res3.Blocked || res3.State != "blocked" || res3.Reason != "soft_quota_exceeded" || res3.ResumesAtMS != 0 {
		t.Fatalf("disconnected while exceeded: wm=%+v res=%+v", wm3, res3)
	}

	// 4. Pending within lag stays current.
	wmWithin, resWithin := evalAt(15_000, quotaevaluation.UsageFreshnessSnapshot{Present: true, Phase: "running", PendingItems: 5, PendingSince: 1000})
	if wmWithin.State != "current" || resWithin.Blocked {
		t.Fatalf("within lag: wm=%+v res=%+v", wmWithin, resWithin)
	}

	// 5. Disconnected / warming / gap / lagging while below limit at now=15000 (used=500 < 1000) -> "coverage_blocked" with resumesAtMs = 0!
	for _, tc := range []struct {
		name      string
		snap      quotaevaluation.UsageFreshnessSnapshot
		wantState string
	}{
		{"warming", quotaevaluation.UsageFreshnessSnapshot{Present: true, Phase: "awaiting_runtime"}, "warming"},
		{"disconnected", quotaevaluation.UsageFreshnessSnapshot{Present: true, Phase: "stopped"}, "disconnected"},
		{"lagging_pending", quotaevaluation.UsageFreshnessSnapshot{Present: true, Phase: "running", PendingItems: 5, PendingSince: 1000, MaxFreshnessLagMS: 5000}, "lagging"},
		{"gap_continuity", quotaevaluation.UsageFreshnessSnapshot{Present: true, Phase: "running", SourceContinuityRisk: true}, "gap"},
		{"unknown_phase", quotaevaluation.UsageFreshnessSnapshot{Present: true, Phase: "weird"}, "unknown"},
	} {
		wmi, resi := evalAt(15_000, tc.snap)
		if wmi.State != tc.wantState || !resi.Blocked || resi.State != "coverage_blocked" || resi.ResumesAtMS != 0 {
			t.Fatalf("%s below limit: wm=%+v res=%+v", tc.name, wmi, resi)
		}
	}
}

func TestStage4SoftLifetimeAndFirstUseAnchorDerivation(t *testing.T) {
	db, kID := openSoftQuotaTestDB(t)
	ctx := context.Background()
	seedProjectedUsage(t, db, 1, kID, 8000, 600, "gpt-4o")

	rFirst, _ := resourcepolicy.NewRuleID()
	rLife, _ := resourcepolicy.NewRuleID()
	dur := int64(5000)

	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	wm, err := quotaevaluation.EvaluateUsageWatermarkTx(ctx, tx, 10_000, quotaevaluation.UsageFreshnessSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	// first_use rule with limit 500: derives firstUseAnchorMS=8000 from event 1, window [8000, 13000), used=600 >= 500 -> blocked resumesAtMs=13000!
	resFirst, err := quotaevaluation.EvaluateSoftRuleTx(ctx, tx, quotaevaluation.SoftRuleEvalInput{
		SubjectType: "key",
		SubjectID:   string(kID),
		APIKeyIDs:   []identity.APIKeyID{kID},
		Rule: resourcepolicy.QuotaRule{
			ID: rFirst, Metric: resourcepolicy.MetricToken, LimitValue: 500,
			Window:        resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowFirstUse, DurationMS: &dur},
			ModelSelector: "gpt-4o", Enforcement: resourcepolicy.EnforcementSoft, Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityNone,
		},
		NowMS:         10_000,
		EvalWatermark: wm,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !resFirst.Blocked || resFirst.FirstUseAnchorMS != 8000 || resFirst.ResumesAtMS != 13_000 || resFirst.SeedAnchor == nil {
		t.Fatalf("resFirst = %+v", resFirst)
	}

	// lifetime rule with limit 500: window [0, MaxInt64), blocked with resumesAtMs = 0!
	resLife, err := quotaevaluation.EvaluateSoftRuleTx(ctx, tx, quotaevaluation.SoftRuleEvalInput{
		SubjectType: "key",
		SubjectID:   string(kID),
		APIKeyIDs:   []identity.APIKeyID{kID},
		Rule: resourcepolicy.QuotaRule{
			ID: rLife, Metric: resourcepolicy.MetricToken, LimitValue: 500,
			Window:      resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowLifetime},
			Enforcement: resourcepolicy.EnforcementSoft, Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityNone,
		},
		NowMS:         10_000,
		EvalWatermark: wm,
	})
	_ = tx.Rollback()
	if err != nil {
		t.Fatal(err)
	}
	if !resLife.Blocked || resLife.WindowStartMS != 0 || resLife.WindowEndMS != math.MaxInt64 || resLife.ResumesAtMS != 0 {
		t.Fatalf("resLife = %+v", resLife)
	}

	// Persist derived seed anchor and verify uncached earliest deletion doesn't shift anchor.
	ps := policystore.New(db)
	if _, err := ps.EnsureFirstUseAnchor(ctx, resFirst.SeedAnchor.SubjectType, resFirst.SeedAnchor.SubjectID, resFirst.SeedAnchor.Basis, resFirst.SeedAnchor.FirstUsedAtMS, 10_000); err != nil {
		t.Fatal(err)
	}
}

func TestStage4EvaluatorModelScopedFirstUseSkipsUnrelatedModelEvent(t *testing.T) {
	db, kID := openSoftQuotaTestDB(t)
	ctx := context.Background()
	ps := policystore.New(db)
	ds := decisionstore.New(db)
	obs := sqliteobs.New(db)

	pID, _ := resourcepolicy.NewPolicyID()
	rID, _ := resourcepolicy.NewRuleID()
	dur := int64(3_600_000)
	policy := resourcepolicy.QuotaPolicy{
		ID:       pID,
		Name:     "Model FirstUse Observed",
		Revision: resourcepolicy.InitialRevision,
		State:    resourcepolicy.StateActive,
		PolicySpec: resourcepolicy.PolicySpec{
			Enforcement: resourcepolicy.EnforcementObserved,
			Action:      resourcepolicy.ActionNotify,
			Rules: []resourcepolicy.QuotaRule{
				{
					ID: rID, Metric: resourcepolicy.MetricToken, LimitValue: 1000,
					Window:        resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowFirstUse, DurationMS: &dur},
					ModelSelector: "gpt-4o",
					Enforcement:   resourcepolicy.EnforcementObserved, Action: resourcepolicy.ActionNotify, Durability: resourcepolicy.DurabilityNone,
				},
			},
		},
		CreatedAtMS: 1000,
		UpdatedAtMS: 1000,
	}
	if err := ps.CreatePolicy(ctx, policy); err != nil {
		t.Fatalf("CreatePolicy: %v", err)
	}
	if err := ps.BindAPIKey(ctx, resourcepolicy.PolicyBinding{
		APIKeyID: kID, PolicyID: pID, Revision: resourcepolicy.InitialRevision, Enabled: true, CreatedAtMS: 1000, UpdatedAtMS: 1000,
	}); err != nil {
		t.Fatalf("BindAPIKey: %v", err)
	}

	// Event 1 is for claude-4-sonnet (unrelated to gpt-4o); must NOT anchor or emit a decision.
	seedProjectedUsage(t, db, 1, kID, 5000, 400, "claude-4-sonnet")
	eval := quotaevaluation.New(obs, ds)
	res1, err := eval.EvaluateUsageEvent(ctx, 1, 5001)
	if err != nil {
		t.Fatalf("EvaluateUsageEvent(1): %v", err)
	}
	if len(res1.Events) != 0 {
		t.Fatalf("unrelated model event emitted %d decisions, want 0", len(res1.Events))
	}

	// Event 2 is for gpt-4o; must anchor at 8000 and emit a decision with WindowStartMS == 8000.
	seedProjectedUsage(t, db, 2, kID, 8000, 1200, "gpt-4o")
	res2, err := eval.EvaluateUsageEvent(ctx, 2, 8001)
	if err != nil {
		t.Fatalf("EvaluateUsageEvent(2): %v", err)
	}
	if len(res2.Events) != 1 || res2.Events[0].WindowStartMS == nil || *res2.Events[0].WindowStartMS != 8000 {
		t.Fatalf("gpt-4o event decisions = %+v, want 1 event anchored at 8000", res2.Events)
	}
}

func TestStage4FirstUseAnchorNotPersistedOnIncompletePreAnchorAndMissingSourceLowerBound(t *testing.T) {
	db, kID := openSoftQuotaTestDB(t)
	ctx := context.Background()
	baseTS := int64(1_760_000_000_000)
	dur := int64(60_000)
	rFirst, _ := resourcepolicy.NewRuleID()
	rRoll, _ := resourcepolicy.NewRuleID()

	// Pre-anchor archive deleted coverage at [baseTS-5000, baseTS-4000), earliest event at baseTS-1000 (tokens=400 < limit=1000).
	if _, err := db.Exec(`insert into usage_archive_deleted_coverage_daily (utc_day, deleted_event_count, min_timestamp_ms, max_timestamp_ms) values (?, 1, ?, ?)`,
		(baseTS-5000)/86_400_000, baseTS-5000, baseTS-4000); err != nil {
		t.Fatal(err)
	}
	seedProjectedUsage(t, db, 1, kID, baseTS-1000, 400, "gpt-4o")

	evalFirst := func(limit int64, snap quotaevaluation.UsageFreshnessSnapshot) quotaevaluation.SoftRuleEvaluation {
		tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		wm, err := quotaevaluation.EvaluateUsageWatermarkTx(ctx, tx, baseTS, snap)
		if err != nil {
			t.Fatal(err)
		}
		res, err := quotaevaluation.EvaluateSoftRuleTx(ctx, tx, quotaevaluation.SoftRuleEvalInput{
			SubjectType: "key",
			SubjectID:   string(kID),
			APIKeyIDs:   []identity.APIKeyID{kID},
			Rule: resourcepolicy.QuotaRule{
				ID: rFirst, Metric: resourcepolicy.MetricToken, LimitValue: limit,
				Window: resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowFirstUse, DurationMS: &dur}, ModelSelector: "gpt-4o",
				Enforcement: resourcepolicy.EnforcementSoft, Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityNone,
			},
			NowMS:         baseTS,
			EvalWatermark: wm,
		})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}

	resUnder := evalFirst(1000, quotaevaluation.UsageFreshnessSnapshot{Present: true, Phase: "running"})
	if resUnder.SeedAnchor != nil || !resUnder.Blocked || resUnder.State != quotaevaluation.SoftHoldStateCoverageBlocked || resUnder.CoverageStatus != quotaevaluation.CoverageIncomplete || resUnder.ResumesAtMS != 0 {
		t.Fatalf("incomplete pre-anchor under limit = %+v, want SeedAnchor=nil and coverage_blocked", resUnder)
	}
	resOver := evalFirst(300, quotaevaluation.UsageFreshnessSnapshot{Present: true, Phase: "running"})
	if resOver.SeedAnchor != nil || !resOver.Blocked || resOver.State != quotaevaluation.SoftHoldStateBlocked || resOver.CoverageStatus != quotaevaluation.CoverageIncomplete || resOver.ResumesAtMS != 0 {
		t.Fatalf("incomplete pre-anchor lower-bound over limit = %+v, want SeedAnchor=nil and blocked(resumesAtMs=0)", resOver)
	}

	// Missing source row (id=2 projected-only without usage_events) while committed id=1 (400 tokens) vs limit:
	// lower-bound exceeded (>=300) -> blocked (incomplete, resumesAtMs=0); below limit (<1000) -> coverage_blocked!
	hMiss := sha256.Sum256([]byte("missing-src-2"))
	if _, err := db.Exec(`insert into gateway_usage_identity_projection_v1
		(usage_event_id, event_hash, evidence_timestamp_ms, api_key_state, api_key_id, credential_state, schema_version, projected_at_ms)
		values (2, ?, ?, 'mapped', ?, 'unknown', 1, ?)`, hex.EncodeToString(hMiss[:]), baseTS-500, string(kID), baseTS-499); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`update gateway_usage_identity_projection_state set last_processed_event_id = 2 where state_name='canonical_identity_v1'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`delete from usage_archive_deleted_coverage_daily`); err != nil {
		t.Fatal(err)
	}

	evalRoll := func(limit int64) quotaevaluation.SoftRuleEvaluation {
		tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		wm, err := quotaevaluation.EvaluateUsageWatermarkTx(ctx, tx, baseTS, quotaevaluation.UsageFreshnessSnapshot{Present: true, Phase: "running"})
		if err != nil {
			t.Fatal(err)
		}
		res, err := quotaevaluation.EvaluateSoftRuleTx(ctx, tx, quotaevaluation.SoftRuleEvalInput{
			SubjectType: "key",
			SubjectID:   string(kID),
			APIKeyIDs:   []identity.APIKeyID{kID},
			Rule: resourcepolicy.QuotaRule{
				ID: rRoll, Metric: resourcepolicy.MetricToken, LimitValue: limit,
				Window: resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowRolling, DurationMS: &dur}, ModelSelector: "gpt-4o",
				Enforcement: resourcepolicy.EnforcementSoft, Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityNone,
			},
			NowMS:         baseTS,
			EvalWatermark: wm,
		})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	missOver := evalRoll(300)
	if !missOver.Blocked || missOver.State != quotaevaluation.SoftHoldStateBlocked || missOver.Reason != "soft_quota_exceeded" ||
		missOver.CoverageStatus != quotaevaluation.CoverageIncomplete || missOver.Used != 400 || missOver.ResumesAtMS != 0 {
		t.Fatalf("missing source over lower bound = %+v, want blocked/soft_quota_exceeded/incomplete/used=400/resumesAtMs=0", missOver)
	}
	missUnder := evalRoll(1000)
	if !missUnder.Blocked || missUnder.State != quotaevaluation.SoftHoldStateCoverageBlocked || missUnder.Reason != "usage_source_incomplete" ||
		missUnder.CoverageStatus != quotaevaluation.CoverageIncomplete || missUnder.ResumesAtMS != 0 {
		t.Fatalf("missing source under lower bound = %+v, want coverage_blocked/usage_source_incomplete", missUnder)
	}
}
