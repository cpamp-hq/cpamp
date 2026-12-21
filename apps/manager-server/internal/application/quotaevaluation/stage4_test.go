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
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/adapters/sqlite/identityusage"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/adapters/sqlite/policystore"
	sqliteobs "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/adapters/sqlite/quotaobservation"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/application/quotaevaluation"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/identity"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/resourcepolicy"
	identityusageports "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/ports/identityusage"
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
	if _, err := db.Exec(`insert into settings (key, value, updated_at_ms) values ('fresh_usage_collection_started_at_ms', '1', 1)`); err != nil {
		t.Fatal(err)
	}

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
	wm, res := evalAt(12_000, quotaevaluation.UsageFreshnessSnapshot{Present: true, Phase: "running", LastSuccessfulPollAt: 12_000})
	if wm.State != "current" || !res.Blocked || res.State != "blocked" || res.Reason != "soft_quota_exceeded" || res.CoverageStatus != "complete" || res.ResumesAtMS != 15_000 {
		t.Fatalf("exceeded complete: wm=%+v res=%+v", wm, res)
	}

	// 2. Time-driven recovery at now=15000 (window [5001, 15001)): ts=5000 rolled off, used=500 < 1000 -> NOT blocked, zero new events!
	wm2, res2 := evalAt(15_000, quotaevaluation.UsageFreshnessSnapshot{Present: true, Phase: "running", LastSuccessfulPollAt: 15_000})
	if wm2.State != "current" || res2.Blocked || res2.Used != 500 {
		t.Fatalf("time-driven recovery at 15000: wm=%+v res=%+v", wm2, res2)
	}

	// 3. Disconnected while ALREADY exceeded at now=12000 -> LOWER-BOUND "blocked", resumesAtMs MUST be 0!
	wm3, res3 := evalAt(12_000, quotaevaluation.UsageFreshnessSnapshot{Present: true, Phase: "stopped"})
	if wm3.State != "disconnected" || !res3.Blocked || res3.State != "blocked" || res3.Reason != "soft_quota_exceeded" || res3.ResumesAtMS != 0 {
		t.Fatalf("disconnected while exceeded: wm=%+v res=%+v", wm3, res3)
	}

	// 4. Pending within lag stays current.
	wmWithin, resWithin := evalAt(15_000, quotaevaluation.UsageFreshnessSnapshot{Present: true, Phase: "running", LastSuccessfulPollAt: 15_000, PendingItems: 5, PendingSince: 1000})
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
	if _, err := db.Exec(`insert into settings (key, value, updated_at_ms) values ('fresh_usage_collection_started_at_ms', '1', 1)`); err != nil {
		t.Fatal(err)
	}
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
		SubjectType:                            "key",
		SubjectID:                              string(kID),
		APIKeyIDs:                              []identity.APIKeyID{kID},
		AllMembersNativeAndBornAfterCollection: true,
		MinMemberCreatedAtMS:                   1000,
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

	resUnder := evalFirst(1000, quotaevaluation.UsageFreshnessSnapshot{Present: true, Phase: "running", LastSuccessfulPollAt: baseTS})
	if resUnder.SeedAnchor != nil || !resUnder.Blocked || resUnder.State != quotaevaluation.SoftHoldStateCoverageBlocked || resUnder.CoverageStatus != quotaevaluation.CoverageIncomplete || resUnder.ResumesAtMS != 0 {
		t.Fatalf("incomplete pre-anchor under limit = %+v, want SeedAnchor=nil and coverage_blocked", resUnder)
	}
	resOver := evalFirst(300, quotaevaluation.UsageFreshnessSnapshot{Present: true, Phase: "running", LastSuccessfulPollAt: baseTS})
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
		wm, err := quotaevaluation.EvaluateUsageWatermarkTx(ctx, tx, baseTS, quotaevaluation.UsageFreshnessSnapshot{Present: true, Phase: "running", LastSuccessfulPollAt: baseTS})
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

func TestStage4FirstUseNotStartedProvenVsIncompleteAndPoolBirth(t *testing.T) {
	ctx := context.Background()
	dur := int64(60_000)
	rFirst, _ := resourcepolicy.NewRuleID()
	rule := resourcepolicy.QuotaRule{
		ID: rFirst, Metric: resourcepolicy.MetricToken, LimitValue: 1000,
		Window:        resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowFirstUse, DurationMS: &dur},
		ModelSelector: "gpt-4o",
		Enforcement:   resourcepolicy.EnforcementSoft, Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityNone,
	}

	t.Run("no_matching_event_but_unknown_model_row_present_key_and_pool", func(t *testing.T) {
		db, k1 := openSoftQuotaTestDB(t)
		k2, _ := identity.NewAPIKeyID()
		if _, err := db.Exec(`insert into gateway_api_key_identities (id, revision, lifecycle, created_at_ms, updated_at_ms) values (?, 1, 'active', 2000, 2000)`, string(k2)); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`insert into settings (key, value, updated_at_ms) values (?, '1500', 1500)`, sqlite.FreshUsageCollectionStartedAtMSKey); err != nil {
			t.Fatal(err)
		}
		// Update k1 created_at_ms >= 1500 so both keys are native and born after collection start.
		if _, err := db.Exec(`update gateway_api_key_identities set created_at_ms = 2000 where id = ?`, string(k1)); err != nil {
			t.Fatal(err)
		}
		// Seed legacy/unknown requested_model="" row on k1 (even though u.model="gpt-4o").
		h := sha256.Sum256([]byte("unknown-model-ev-1"))
		evHash := hex.EncodeToString(h[:])
		if _, err := db.Exec(`insert into usage_events (id, event_hash, timestamp_ms, timestamp, model, requested_model, total_tokens, failed, created_at_ms)
			values (1, ?, 2500, '2026-01-01T00:00:00Z', 'gpt-4o', '', 500, 0, 2500)`, evHash); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`insert into gateway_usage_identity_projection_v1
			(usage_event_id, event_hash, evidence_timestamp_ms, api_key_state, api_key_id, credential_state, schema_version, projected_at_ms)
			values (1, ?, 2500, 'mapped', ?, 'unknown', 1, 2501)`, evHash, string(k1)); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`update gateway_usage_identity_projection_state set last_processed_event_id = 1 where state_name='canonical_identity_v1'`); err != nil {
			t.Fatal(err)
		}

		tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		nowMS := int64(5000)
		wm, err := quotaevaluation.EvaluateUsageWatermarkTx(ctx, tx, nowMS, quotaevaluation.UsageFreshnessSnapshot{
			Present: true, Phase: "running", LastSuccessfulPollAt: nowMS, MaxFreshnessLagMS: 60_000,
		})
		if err != nil {
			t.Fatal(err)
		}

		resKey, err := quotaevaluation.EvaluateSoftRuleTx(ctx, tx, quotaevaluation.SoftRuleEvalInput{
			SubjectType: "key", SubjectID: string(k1), APIKeyIDs: []identity.APIKeyID{k1},
			AllMembersNativeAndBornAfterCollection: true, MinMemberCreatedAtMS: 2000,
			Rule: rule, NowMS: nowMS, EvalWatermark: wm,
		})
		if err != nil {
			t.Fatal(err)
		}
		if !resKey.Blocked || resKey.State != quotaevaluation.SoftHoldStateCoverageBlocked || resKey.Reason != "model_evidence_incomplete" || resKey.SeedAnchor != nil || resKey.ResumesAtMS != 0 {
			t.Fatalf("key with unknown model row = %+v, want coverage_blocked(model_evidence_incomplete)", resKey)
		}

		poolID, _ := resourcepolicy.NewPoolID()
		resPool, err := quotaevaluation.EvaluateSoftRuleTx(ctx, tx, quotaevaluation.SoftRuleEvalInput{
			SubjectType: "pool", SubjectID: string(poolID), APIKeyIDs: []identity.APIKeyID{k1, k2},
			Rule: rule, NowMS: nowMS, EvalWatermark: wm,
		})
		if err != nil {
			t.Fatal(err)
		}
		if !resPool.Blocked || resPool.State != quotaevaluation.SoftHoldStateCoverageBlocked || resPool.Reason != "model_evidence_incomplete" || resPool.SeedAnchor != nil || resPool.ResumesAtMS != 0 {
			t.Fatalf("pool with unknown model row = %+v, want coverage_blocked(model_evidence_incomplete)", resPool)
		}
	})

	t.Run("projection_orphan_row_blocks_not_started_key_and_pool", func(t *testing.T) {
		db, k1 := openSoftQuotaTestDB(t)
		k2, _ := identity.NewAPIKeyID()
		if _, err := db.Exec(`insert into gateway_api_key_identities (id, revision, lifecycle, created_at_ms, updated_at_ms) values (?, 1, 'active', 2000, 2000)`, string(k2)); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`insert into settings (key, value, updated_at_ms) values (?, '1500', 1500)`, sqlite.FreshUsageCollectionStartedAtMSKey); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`update gateway_api_key_identities set created_at_ms = 2000 where id = ?`, string(k1)); err != nil {
			t.Fatal(err)
		}
		h := sha256.Sum256([]byte("orphan-not-started"))
		if _, err := db.Exec(`insert into gateway_usage_identity_projection_v1
			(usage_event_id, event_hash, evidence_timestamp_ms, api_key_state, api_key_id, credential_state, schema_version, projected_at_ms)
			values (1, ?, 2500, 'mapped', ?, 'unknown', 1, 2501)`, hex.EncodeToString(h[:]), string(k1)); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`update gateway_usage_identity_projection_state set last_processed_event_id = 1 where state_name='canonical_identity_v1'`); err != nil {
			t.Fatal(err)
		}

		tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		nowMS := int64(5000)
		wm, err := quotaevaluation.EvaluateUsageWatermarkTx(ctx, tx, nowMS, quotaevaluation.UsageFreshnessSnapshot{
			Present: true, Phase: "running", LastSuccessfulPollAt: nowMS, MaxFreshnessLagMS: 60_000,
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			subType string
			subID   string
			keys    []identity.APIKeyID
		}{
			{"key", string(k1), []identity.APIKeyID{k1}},
			{"pool", func() string { p, _ := resourcepolicy.NewPoolID(); return string(p) }(), []identity.APIKeyID{k1, k2}},
		} {
			res, err := quotaevaluation.EvaluateSoftRuleTx(ctx, tx, quotaevaluation.SoftRuleEvalInput{
				SubjectType: tc.subType, SubjectID: tc.subID, APIKeyIDs: tc.keys,
				AllMembersNativeAndBornAfterCollection: true, MinMemberCreatedAtMS: 2000,
				Rule: rule, NowMS: nowMS, EvalWatermark: wm,
			})
			if err != nil {
				t.Fatal(err)
			}
			if !res.Blocked || res.State != quotaevaluation.SoftHoldStateCoverageBlocked || res.Reason != "usage_source_incomplete" || res.SeedAnchor != nil || res.ResumesAtMS != 0 {
				t.Fatalf("%s with orphan row = %+v, want coverage_blocked(usage_source_incomplete)", tc.subType, res)
			}
		}
	})

	t.Run("candidate_anchor_with_missing_pre_anchor_evidence_never_emits_seed", func(t *testing.T) {
		db, k1 := openSoftQuotaTestDB(t)
		if _, err := db.Exec(`insert into settings (key, value, updated_at_ms) values (?, '1500', 1500)`, sqlite.FreshUsageCollectionStartedAtMSKey); err != nil {
			t.Fatal(err)
		}
		// Key born BEFORE collection start (1000 < 1500), even though event is after collection start (3000).
		seedProjectedUsage(t, db, 1, k1, 3000, 400, "gpt-4o")
		tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		nowMS := int64(5000)
		wm, err := quotaevaluation.EvaluateUsageWatermarkTx(ctx, tx, nowMS, quotaevaluation.UsageFreshnessSnapshot{
			Present: true, Phase: "running", LastSuccessfulPollAt: nowMS, MaxFreshnessLagMS: 60_000,
		})
		if err != nil {
			t.Fatal(err)
		}
		res, err := quotaevaluation.EvaluateSoftRuleTx(ctx, tx, quotaevaluation.SoftRuleEvalInput{
			SubjectType: "key", SubjectID: string(k1), APIKeyIDs: []identity.APIKeyID{k1},
			AllMembersNativeAndBornAfterCollection: false, MinMemberCreatedAtMS: 1000,
			Rule: rule, NowMS: nowMS, EvalWatermark: wm,
		})
		if err != nil {
			t.Fatal(err)
		}
		if res.SeedAnchor != nil || !res.Blocked || res.State != quotaevaluation.SoftHoldStateCoverageBlocked || res.Reason != "collection_started_after_window" {
			t.Fatalf("candidate anchor with pre-collection birth = %+v, want SeedAnchor=nil coverage_blocked(collection_started_after_window)", res)
		}
	})

	t.Run("unused_native_key_and_pool_born_after_collection_vs_collection_started_after_floor", func(t *testing.T) {
		db, k1 := openSoftQuotaTestDB(t)
		if _, err := db.Exec(`insert into settings (key, value, updated_at_ms) values (?, '2000', 2000)`, sqlite.FreshUsageCollectionStartedAtMSKey); err != nil {
			t.Fatal(err)
		}
		tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		nowMS := int64(5000)
		wm, err := quotaevaluation.EvaluateUsageWatermarkTx(ctx, tx, nowMS, quotaevaluation.UsageFreshnessSnapshot{
			Present: true, Phase: "running", LastSuccessfulPollAt: nowMS, MaxFreshnessLagMS: 60_000,
		})
		if err != nil {
			t.Fatal(err)
		}

		// Native key born at 3000 >= 2000: proven not started -> clear & complete!
		resClean, err := quotaevaluation.EvaluateSoftRuleTx(ctx, tx, quotaevaluation.SoftRuleEvalInput{
			SubjectType: "key", SubjectID: string(k1), APIKeyIDs: []identity.APIKeyID{k1},
			AllMembersNativeAndBornAfterCollection: true, MinMemberCreatedAtMS: 3000,
			Rule: rule, NowMS: nowMS, EvalWatermark: wm,
		})
		if err != nil {
			t.Fatal(err)
		}
		if resClean.Blocked || resClean.CoverageStatus != quotaevaluation.CoverageComplete || resClean.SeedAnchor != nil {
			t.Fatalf("unused native key born after collection = %+v, want clear/complete", resClean)
		}

		// Even if caller passed MinMemberCreatedAtMS=1500 < CollectionStartedAtMS=2000, CollectionStartedAtMS > coverageFloor catches it!
		resBeforeCol, err := quotaevaluation.EvaluateSoftRuleTx(ctx, tx, quotaevaluation.SoftRuleEvalInput{
			SubjectType: "key", SubjectID: string(k1), APIKeyIDs: []identity.APIKeyID{k1},
			AllMembersNativeAndBornAfterCollection: true, MinMemberCreatedAtMS: 1500,
			Rule: rule, NowMS: nowMS, EvalWatermark: wm,
		})
		if err != nil {
			t.Fatal(err)
		}
		if !resBeforeCol.Blocked || resBeforeCol.State != quotaevaluation.SoftHoldStateCoverageBlocked || resBeforeCol.Reason != "collection_started_after_window" {
			t.Fatalf("unused key with floor < collection start = %+v, want coverage_blocked(collection_started_after_window)", resBeforeCol)
		}

		// Empty pool (0 members -> allNative=true, minCreated=0) when CollectionStartedAtMS=2000 > 0 -> collection_started_after_window!
		allNative, minCreated := quotaevaluation.EvaluatePoolMemberBirth(nil, 2000)
		if !allNative || minCreated != 0 {
			t.Fatalf("EvaluatePoolMemberBirth(nil) = (%v, %d), want (true, 0)", allNative, minCreated)
		}
		emptyPoolID, _ := resourcepolicy.NewPoolID()
		resEmptyPool, err := quotaevaluation.EvaluateSoftRuleTx(ctx, tx, quotaevaluation.SoftRuleEvalInput{
			SubjectType: "pool", SubjectID: string(emptyPoolID), APIKeyIDs: nil,
			Rule: rule, NowMS: nowMS, EvalWatermark: wm,
		})
		if err != nil {
			t.Fatal(err)
		}
		if !resEmptyPool.Blocked || resEmptyPool.State != quotaevaluation.SoftHoldStateCoverageBlocked || resEmptyPool.Reason != "collection_started_after_window" {
			t.Fatalf("empty pool with collectionStarted=2000 = %+v, want coverage_blocked(collection_started_after_window)", resEmptyPool)
		}
	})

	t.Run("earliest_event_before_min_member_created_reverts_floor_to_zero", func(t *testing.T) {
		db, k1 := openSoftQuotaTestDB(t)
		nowMS := int64(1_760_000_000_000)
		dur1d := int64(86_400_000)
		if _, err := db.Exec(`insert into settings (key, value, updated_at_ms) values (?, ?, ?)`,
			sqlite.FreshUsageCollectionStartedAtMSKey, fmt.Sprintf("%d", nowMS-100_000), nowMS); err != nil {
			t.Fatal(err)
		}
		evTS := nowMS - 5_000
		if _, err := db.Exec(`insert into usage_events (id,event_hash,timestamp_ms,timestamp,model,requested_model,total_tokens,failed,created_at_ms)
			values (1, 'h-pre-birth', ?, '2026-01-01T00:00:00Z', 'gpt-4o', 'gpt-4o', 100, 0, ?)`, evTS, evTS); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`insert into gateway_usage_identity_projection_v1
			(usage_event_id,event_hash,evidence_timestamp_ms,api_key_state,api_key_id,credential_state,schema_version,projected_at_ms)
			values (1, 'h-pre-birth', ?, 'mapped', ?, 'unknown', 1, ?)`, evTS, k1, evTS); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`insert into usage_archive_deleted_coverage_daily (utc_day, deleted_event_count, min_timestamp_ms, max_timestamp_ms) values (?, 1, ?, ?)`,
			(nowMS-50_000)/dur1d, nowMS-50_000, nowMS-40_000); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`update gateway_usage_identity_projection_state set status='ready', last_processed_event_id=1 where state_name='canonical_identity_v1'`); err != nil {
			t.Fatal(err)
		}
		tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		wm, err := quotaevaluation.EvaluateUsageWatermarkTx(ctx, tx, nowMS, quotaevaluation.UsageFreshnessSnapshot{
			Present: true, Phase: "running", LastSuccessfulPollAt: nowMS, MaxFreshnessLagMS: 60_000,
		})
		if err != nil {
			t.Fatal(err)
		}
		rID, _ := resourcepolicy.NewRuleID()
		rule := resourcepolicy.QuotaRule{
			ID: rID, Metric: resourcepolicy.MetricRequest, LimitValue: 10, ModelSelector: "gpt-4o",
			Window:      resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowFirstUse, DurationMS: &dur1d},
			Enforcement: resourcepolicy.EnforcementSoft, Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityNone,
		}
		res, err := quotaevaluation.EvaluateSoftRuleTx(ctx, tx, quotaevaluation.SoftRuleEvalInput{
			SubjectType: "key", SubjectID: string(k1), APIKeyIDs: []identity.APIKeyID{k1},
			AllMembersNativeAndBornAfterCollection: true, MinMemberCreatedAtMS: nowMS,
			Rule: rule, NowMS: nowMS, EvalWatermark: wm,
		})
		if err != nil {
			t.Fatal(err)
		}
		if !res.PreAnchorIncomplete || res.SeedAnchor != nil || res.State != quotaevaluation.SoftHoldStateCoverageBlocked {
			t.Fatalf("event predating minMemberCreatedAtMS with archive gap = %+v, want preAnchorIncomplete + coverage_blocked", res)
		}
	})
}

func TestStage4WatermarkCollectorPollProofAndStaleness(t *testing.T) {
	db, kID := openSoftQuotaTestDB(t)
	ctx := context.Background()
	if _, err := db.Exec(`insert into settings (key, value, updated_at_ms) values (?, '1000', 1000)`, sqlite.FreshUsageCollectionStartedAtMSKey); err != nil {
		t.Fatal(err)
	}

	rID, _ := resourcepolicy.NewRuleID()
	dur := int64(60_000)
	rule := resourcepolicy.QuotaRule{
		ID: rID, Metric: resourcepolicy.MetricRequest, LimitValue: 10,
		Window:      resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowRolling, DurationMS: &dur},
		Enforcement: resourcepolicy.EnforcementSoft, Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityNone,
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
			SubjectType: "key", SubjectID: string(kID), APIKeyIDs: []identity.APIKeyID{kID},
			AllMembersNativeAndBornAfterCollection: true, MinMemberCreatedAtMS: 2000,
			Rule: rule, NowMS: nowMS, EvalWatermark: wm,
		})
		if err != nil {
			t.Fatal(err)
		}
		return wm.Watermark, res
	}

	// 1. Running collector before first poll within lag -> warming (collector_awaiting_first_poll) & coverage_blocked.
	wmWarm, resWarm := evalAt(35_000, quotaevaluation.UsageFreshnessSnapshot{
		Present: true, Phase: "running", StartedAt: 10_000, MaxFreshnessLagMS: 60_000,
	})
	if wmWarm.State != "warming" || wmWarm.Reason != "collector_awaiting_first_poll" || !resWarm.Blocked || resWarm.State != quotaevaluation.SoftHoldStateCoverageBlocked {
		t.Fatalf("awaiting first poll = wm:%+v res:%+v", wmWarm, resWarm)
	}

	// 1b. Running collector with zero StartedAt and zero poll proof must fail closed as warming (collector_awaiting_first_poll).
	wmZeroProof, resZeroProof := evalAt(35_000, quotaevaluation.UsageFreshnessSnapshot{
		Present: true, Phase: "running", MaxFreshnessLagMS: 60_000,
	})
	if wmZeroProof.State != quotaevaluation.WatermarkStateWarming || wmZeroProof.Reason != "collector_awaiting_first_poll" ||
		!resZeroProof.Blocked || resZeroProof.State != quotaevaluation.SoftHoldStateCoverageBlocked {
		t.Fatalf("running with zero poll proof and zero StartedAt = wm:%+v res:%+v", wmZeroProof, resZeroProof)
	}

	// 2. Running collector with 0 pending items and stale StartedAt (> maxLag) -> lagging (collector_poll_stale).
	wmInitStale, resInitStale := evalAt(80_000, quotaevaluation.UsageFreshnessSnapshot{
		Present: true, Phase: "running", StartedAt: 10_000, PendingItems: 0, MaxFreshnessLagMS: 60_000,
	})
	if wmInitStale.State != "lagging" || wmInitStale.Reason != "collector_poll_stale" || !resInitStale.Blocked || resInitStale.State != quotaevaluation.SoftHoldStateCoverageBlocked {
		t.Fatalf("stalled initial poll = wm:%+v res:%+v", wmInitStale, resInitStale)
	}

	// 3. Idle empty successful poll advances LastSuccessfulPollAt -> stays current!
	wmIdleOK, resIdleOK := evalAt(120_000, quotaevaluation.UsageFreshnessSnapshot{
		Present: true, Phase: "running", StartedAt: 10_000, LastSuccessfulPollAt: 100_000, PendingItems: 0, MaxFreshnessLagMS: 60_000,
	})
	if wmIdleOK.State != "current" || resIdleOK.Blocked {
		t.Fatalf("idle healthy poll = wm:%+v res:%+v", wmIdleOK, resIdleOK)
	}

	// 4. Stalled collector with 0 pending items when LastSuccessfulPollAt is stale -> lagging & coverage_blocked!
	wmStale, resStale := evalAt(200_000, quotaevaluation.UsageFreshnessSnapshot{
		Present: true, Phase: "running", StartedAt: 10_000, LastSuccessfulPollAt: 100_000, PendingItems: 0, MaxFreshnessLagMS: 60_000,
	})
	if wmStale.State != "lagging" || wmStale.Reason != "collector_poll_stale" || !resStale.Blocked || resStale.State != quotaevaluation.SoftHoldStateCoverageBlocked {
		t.Fatalf("stalled poll with 0 pending = wm:%+v res:%+v", wmStale, resStale)
	}

	// 5. Prior-run SQLite fresh_usage_last_observed_at_ms must NOT keep a restarted run current before its own first poll/PONG.
	if _, err := db.Exec(`insert into settings (key, value, updated_at_ms) values (?, '180000', 180000)`, sqlite.FreshUsageLastObservedAtMSKey); err != nil {
		t.Fatal(err)
	}
	wmSQLFresh, resSQLFresh := evalAt(200_000, quotaevaluation.UsageFreshnessSnapshot{
		Present: true, Phase: "running", StartedAt: 195_000, LastSuccessfulPollAt: 0, MaxFreshnessLagMS: 60_000,
	})
	if wmSQLFresh.State != quotaevaluation.WatermarkStateWarming || wmSQLFresh.Reason != "collector_awaiting_first_poll" ||
		!resSQLFresh.Blocked || resSQLFresh.State != quotaevaluation.SoftHoldStateCoverageBlocked {
		t.Fatalf("prior-run sql last observed within lag = wm:%+v res:%+v, want warming(collector_awaiting_first_poll)+coverage_blocked", wmSQLFresh, resSQLFresh)
	}

	// 6. Disconnect -> disconnected; Recovery -> current!
	wmDisc, resDisc := evalAt(205_000, quotaevaluation.UsageFreshnessSnapshot{
		Present: true, Phase: "stopped", StartedAt: 195_000, LastSuccessfulPollAt: 202_000, MaxFreshnessLagMS: 60_000,
	})
	if wmDisc.State != "disconnected" || !resDisc.Blocked || resDisc.State != quotaevaluation.SoftHoldStateCoverageBlocked {
		t.Fatalf("disconnected = wm:%+v res:%+v", wmDisc, resDisc)
	}
	wmRecov, resRecov := evalAt(210_000, quotaevaluation.UsageFreshnessSnapshot{
		Present: true, Phase: "running", StartedAt: 206_000, LastSuccessfulPollAt: 209_000, MaxFreshnessLagMS: 60_000,
	})
	if wmRecov.State != "current" || resRecov.Blocked {
		t.Fatalf("recovered = wm:%+v res:%+v", wmRecov, resRecov)
	}
}

func TestStage4WatermarkCrossRunLivenessProof(t *testing.T) {
	setup := func(t *testing.T) (func(int64, quotaevaluation.UsageFreshnessSnapshot) (quotaevaluation.UsageWatermark, quotaevaluation.SoftRuleEvaluation), *sql.DB) {
		t.Helper()
		db, kID := openSoftQuotaTestDB(t)
		ctx := context.Background()
		if _, err := db.Exec(`insert into settings (key, value, updated_at_ms) values (?, '1000', 1000)`, sqlite.FreshUsageCollectionStartedAtMSKey); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`insert into settings (key, value, updated_at_ms) values (?, '180000', 180000)`, sqlite.FreshUsageLastObservedAtMSKey); err != nil {
			t.Fatal(err)
		}
		rID, _ := resourcepolicy.NewRuleID()
		dur := int64(60_000)
		rule := resourcepolicy.QuotaRule{
			ID: rID, Metric: resourcepolicy.MetricRequest, LimitValue: 10,
			Window:      resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowRolling, DurationMS: &dur},
			Enforcement: resourcepolicy.EnforcementSoft, Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityNone,
		}
		evalAt := func(nowMS int64, snap quotaevaluation.UsageFreshnessSnapshot) (quotaevaluation.UsageWatermark, quotaevaluation.SoftRuleEvaluation) {
			t.Helper()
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
				SubjectType: "key", SubjectID: string(kID), APIKeyIDs: []identity.APIKeyID{kID},
				AllMembersNativeAndBornAfterCollection: true, MinMemberCreatedAtMS: 2000,
				Rule: rule, NowMS: nowMS, EvalWatermark: wm,
			})
			if err != nil {
				t.Fatal(err)
			}
			return wm.Watermark, res
		}
		return evalAt, db
	}

	t.Run("prior_run_sqlite_timestamp_within_lag_fails_closed_as_warming", func(t *testing.T) {
		evalAt, _ := setup(t)
		wm, res := evalAt(200_000, quotaevaluation.UsageFreshnessSnapshot{
			Present: true, Phase: "running", StartedAt: 195_000, LastSuccessfulPollAt: 0, MaxFreshnessLagMS: 60_000,
		})
		if wm.State != quotaevaluation.WatermarkStateWarming || wm.Reason != "collector_awaiting_first_poll" ||
			!res.Blocked || res.State != quotaevaluation.SoftHoldStateCoverageBlocked {
			t.Fatalf("got wm:%+v res:%+v, want warming(collector_awaiting_first_poll)+coverage_blocked", wm, res)
		}
	})

	t.Run("prior_run_sqlite_timestamp_transitions_to_lagging_past_max_lag", func(t *testing.T) {
		evalAt, _ := setup(t)
		wm, res := evalAt(260_000, quotaevaluation.UsageFreshnessSnapshot{
			Present: true, Phase: "running", StartedAt: 195_000, LastSuccessfulPollAt: 0, MaxFreshnessLagMS: 60_000,
		})
		if wm.State != quotaevaluation.WatermarkStateLagging || wm.Reason != "collector_poll_stale" ||
			!res.Blocked || res.State != quotaevaluation.SoftHoldStateCoverageBlocked {
			t.Fatalf("got wm:%+v res:%+v, want lagging(collector_poll_stale)+coverage_blocked", wm, res)
		}
	})

	t.Run("prior_run_poll_timestamp_predating_started_at_fails_closed", func(t *testing.T) {
		evalAt, _ := setup(t)
		wmWarm, resWarm := evalAt(200_000, quotaevaluation.UsageFreshnessSnapshot{
			Present: true, Phase: "running", StartedAt: 195_000, LastSuccessfulPollAt: 180_000, MaxFreshnessLagMS: 60_000,
		})
		if wmWarm.State != quotaevaluation.WatermarkStateWarming || wmWarm.Reason != "collector_awaiting_first_poll" ||
			!resWarm.Blocked || resWarm.State != quotaevaluation.SoftHoldStateCoverageBlocked {
			t.Fatalf("pre-start poll within lag = wm:%+v res:%+v, want warming(collector_awaiting_first_poll)+coverage_blocked", wmWarm, resWarm)
		}
		wmLag, resLag := evalAt(260_000, quotaevaluation.UsageFreshnessSnapshot{
			Present: true, Phase: "running", StartedAt: 195_000, LastSuccessfulPollAt: 180_000, MaxFreshnessLagMS: 60_000,
		})
		if wmLag.State != quotaevaluation.WatermarkStateLagging || wmLag.Reason != "collector_poll_stale" ||
			!resLag.Blocked || resLag.State != quotaevaluation.SoftHoldStateCoverageBlocked {
			t.Fatalf("pre-start poll past lag = wm:%+v res:%+v, want lagging(collector_poll_stale)+coverage_blocked", wmLag, resLag)
		}
	})

	t.Run("same_ms_start_and_first_poll_and_subsequent_poll_become_current", func(t *testing.T) {
		evalAt, _ := setup(t)
		wmSameMS, resSameMS := evalAt(200_000, quotaevaluation.UsageFreshnessSnapshot{
			Present: true, Phase: "running", StartedAt: 195_000, LastSuccessfulPollAt: 195_000, MaxFreshnessLagMS: 60_000,
		})
		if wmSameMS.State != quotaevaluation.WatermarkStateCurrent || resSameMS.Blocked {
			t.Fatalf("same-ms start+poll = wm:%+v res:%+v, want current and unblocked", wmSameMS, resSameMS)
		}
		wmNextPoll, resNextPoll := evalAt(205_000, quotaevaluation.UsageFreshnessSnapshot{
			Present: true, Phase: "running", StartedAt: 195_000, LastSuccessfulPollAt: 201_000, MaxFreshnessLagMS: 60_000,
		})
		if wmNextPoll.State != quotaevaluation.WatermarkStateCurrent || resNextPoll.Blocked {
			t.Fatalf("new run poll proof = wm:%+v res:%+v, want current and unblocked", wmNextPoll, resNextPoll)
		}
	})
}

func TestStage4WatermarkSealedUnreplayedGap(t *testing.T) {
	ctx := context.Background()
	db, _ := openSoftQuotaTestDB(t)

	const collectingAt = int64(200_000)
	if _, err := db.ExecContext(ctx, `insert or replace into settings(key, value, updated_at_ms) values (?, ?, ?)`,
		sqlite.FreshUsageCollectionStartedAtMSKey, "200000", collectingAt); err != nil {
		t.Fatalf("seed collection start: %v", err)
	}
	if _, err := db.ExecContext(ctx, `insert or replace into settings(key, value, updated_at_ms) values (?, ?, ?)`,
		sqlite.FreshUsageUnreplayedGapKey, "1", collectingAt); err != nil {
		t.Fatalf("seed unreplayed gap: %v", err)
	}

	eval := func(t *testing.T) quotaevaluation.WatermarkEvaluation {
		t.Helper()
		tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			t.Fatalf("begin tx: %v", err)
		}
		defer tx.Rollback()
		wm, err := quotaevaluation.EvaluateUsageWatermarkTx(ctx, tx, collectingAt+5_000, quotaevaluation.UsageFreshnessSnapshot{
			Present: true, Phase: "running", StartedAt: collectingAt, LastSuccessfulPollAt: collectingAt, MaxFreshnessLagMS: 60_000,
		})
		if err != nil {
			t.Fatalf("EvaluateUsageWatermarkTx: %v", err)
		}
		return wm
	}

	// 1. Unsealed gap fails closed as gap(unreplayed_usage_gap).
	if wm := eval(t); wm.Watermark.State != quotaevaluation.WatermarkStateGap || wm.Watermark.Reason != "unreplayed_usage_gap" {
		t.Fatalf("unsealed gap = %+v, want gap(unreplayed_usage_gap)", wm.Watermark)
	}

	// 2. Seal timestamp mismatching collectionStartedAtMS still fails closed.
	if _, err := db.ExecContext(ctx, `insert or replace into settings(key, value, updated_at_ms) values (?, ?, ?)`,
		sqlite.FreshUsageUnreplayedGapSealedAtKey, "190000", collectingAt); err != nil {
		t.Fatalf("seed stale seal: %v", err)
	}
	if wm := eval(t); wm.Watermark.State != quotaevaluation.WatermarkStateGap || wm.Watermark.Reason != "unreplayed_usage_gap" {
		t.Fatalf("mismatched seal = %+v, want gap(unreplayed_usage_gap)", wm.Watermark)
	}

	// 3. Seal timestamp matching collectionStartedAtMS clears pending gap to current.
	if _, err := db.ExecContext(ctx, `insert or replace into settings(key, value, updated_at_ms) values (?, ?, ?)`,
		sqlite.FreshUsageUnreplayedGapSealedAtKey, "200000", collectingAt); err != nil {
		t.Fatalf("seed matching seal: %v", err)
	}
	if wm := eval(t); wm.Watermark.State != quotaevaluation.WatermarkStateCurrent || wm.Watermark.Reason != "current" {
		t.Fatalf("sealed gap = %+v, want current", wm.Watermark)
	}

	// 4. End-to-end: after a gap is sealed at T1, a clean restart at T2 with changed
	// incarnation advances collectionStartedAtMS to T2 while keeping the seal intact,
	// so EvaluateUsageWatermarkTx stays current and a T2+15s heartbeat preserves T2.
	repo := identityusage.New(db)
	const (
		t1      = int64(300_000)
		t2      = int64(310_000)
		t2Heart = int64(325_000)
	)
	if err := repo.RecordObservedCollectionStart(ctx, identityusageports.ObservedCollectionStart{
		ObservedAtMS:       t1,
		RetainedQueue:      true,
		Transport:          "subscribe",
		SourceID:           "sub-src-1",
		TargetID:           "target-1",
		Incarnation:        "0|rt-1|1|||0",
		RetentionBudgetMS:  45_000,
		ObservedDisableSeq: 0,
		HasDisableSeq:      true,
		InitialRunObserve:  true,
		ForceGapAdvance:    true,
	}); err != nil {
		t.Fatalf("seed forced gap at T1: %v", err)
	}
	if err := repo.RecordObservedCollectionStart(ctx, identityusageports.ObservedCollectionStart{
		ObservedAtMS:       t2,
		RetainedQueue:      true,
		Transport:          "subscribe",
		SourceID:           "sub-src-1",
		TargetID:           "target-1",
		Incarnation:        "0|rt-1|2|||0",
		RetentionBudgetMS:  45_000,
		ObservedDisableSeq: 0,
		HasDisableSeq:      true,
		InitialRunObserve:  true,
	}); err != nil {
		t.Fatalf("clean restart with changed incarnation at T2: %v", err)
	}
	evalAt := func(t *testing.T, nowMS, startedAt, pollAt int64) quotaevaluation.WatermarkEvaluation {
		t.Helper()
		tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			t.Fatalf("begin tx: %v", err)
		}
		defer tx.Rollback()
		wm, err := quotaevaluation.EvaluateUsageWatermarkTx(ctx, tx, nowMS, quotaevaluation.UsageFreshnessSnapshot{
			Present: true, Phase: "running", StartedAt: startedAt, LastSuccessfulPollAt: pollAt, MaxFreshnessLagMS: 60_000,
		})
		if err != nil {
			t.Fatalf("EvaluateUsageWatermarkTx: %v", err)
		}
		return wm
	}
	wmT2 := evalAt(t, t2+5_000, t2, t2)
	if wmT2.Watermark.State != quotaevaluation.WatermarkStateCurrent || wmT2.CollectionStartedAtMS != t2 {
		t.Fatalf("after T2 restart = state:%s reason:%s collectingAt:%d, want current at %d",
			wmT2.Watermark.State, wmT2.Watermark.Reason, wmT2.CollectionStartedAtMS, t2)
	}
	if err := repo.RecordObservedCollectionStart(ctx, identityusageports.ObservedCollectionStart{
		ObservedAtMS:       t2Heart,
		RetainedQueue:      true,
		Transport:          "subscribe",
		SourceID:           "sub-src-1",
		TargetID:           "target-1",
		Incarnation:        "0|rt-1|2|||0",
		RetentionBudgetMS:  45_000,
		ObservedDisableSeq: 0,
		HasDisableSeq:      true,
		InitialRunObserve:  false,
	}); err != nil {
		t.Fatalf("heartbeat at T2+15s: %v", err)
	}
	wmHeart := evalAt(t, t2Heart+1_000, t2, t2Heart)
	if wmHeart.Watermark.State != quotaevaluation.WatermarkStateCurrent || wmHeart.CollectionStartedAtMS != t2 {
		t.Fatalf("after T2+15s heartbeat = state:%s reason:%s collectingAt:%d, want current preserving %d",
			wmHeart.Watermark.State, wmHeart.Watermark.Reason, wmHeart.CollectionStartedAtMS, t2)
	}
}
