package quotaobservation_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"testing"

	sqliteobs "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/adapters/sqlite/quotaobservation"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/identity"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/resourcepolicy"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/sqlite"
)

func openObsStage4TestDB(t *testing.T) (*sql.DB, func(int) identity.APIKeyID) {
	t.Helper()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "obs_stage4.db"))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := sqlite.Migrate(db); err != nil {
		t.Fatalf("sqlite.Migrate: %v", err)
	}
	makeKey := func(i int) identity.APIKeyID {
		kID, err := identity.NewAPIKeyID()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`insert into gateway_api_key_identities (id, revision, lifecycle, created_at_ms, updated_at_ms)
			values (?, 1, 'active', ?, ?)`, string(kID), int64(1000+i), int64(1000+i)); err != nil {
			t.Fatalf("insert identity: %v", err)
		}
		return kID
	}
	return db, makeKey
}

func insertProjectedUsageEvent(t *testing.T, db *sql.DB, id int64, keyID identity.APIKeyID, tsMS int64, tokens int64, requestedModel, model string) {
	t.Helper()
	hashBytes := sha256.Sum256([]byte(fmt.Sprintf("ev-%d-%s-%d", id, keyID, tsMS)))
	evHash := hex.EncodeToString(hashBytes[:])
	if _, err := db.Exec(`insert into usage_events
		(id, event_hash, timestamp_ms, timestamp, model, requested_model, total_tokens, failed, created_at_ms)
		values (?, ?, ?, '2026-01-01T00:00:00Z', ?, ?, ?, 0, ?)`,
		id, evHash, tsMS, model, requestedModel, tokens, tsMS); err != nil {
		t.Fatalf("insert usage_event %d: %v", id, err)
	}
	if _, err := db.Exec(`insert into gateway_usage_identity_projection_v1
		(usage_event_id, event_hash, evidence_timestamp_ms, api_key_state, api_key_id, credential_state, schema_version, projected_at_ms)
		values (?, ?, ?, 'mapped', ?, 'unknown', 1, ?)`,
		id, evHash, tsMS, string(keyID), tsMS+1); err != nil {
		t.Fatalf("insert projection %d: %v", id, err)
	}
}

func TestStage4ObserveModelPoolRollingRecoveryArchiveAndEarliest(t *testing.T) {
	db, makeKey := openObsStage4TestDB(t)
	ctx := context.Background()
	k1 := makeKey(1)
	k2 := makeKey(2)

	// Event 1: k1 uses models/GPT-4o(high) -> canonical "gpt-4o", 300 tokens at ts=1000
	insertProjectedUsageEvent(t, db, 1, k1, 1000, 300, "models/GPT-4o(high)", "gpt-4o")
	// Event 2: k1 uses gpt-4o at ts=1000, 200 tokens (same ms bucket!)
	insertProjectedUsageEvent(t, db, 2, k1, 1000, 200, "gpt-4o", "gpt-4o")
	// Event 3: k2 uses claude-fable-5-dd-o4-tpg (reverse of "gpt-4o") -> 400 tokens at ts=2000
	insertProjectedUsageEvent(t, db, 3, k2, 2000, 400, "claude-fable-5-dd-o4-tpg", "")
	// Event 4: k2 uses claude-4-sonnet -> 900 tokens at ts=2500
	insertProjectedUsageEvent(t, db, 4, k2, 2500, 900, "claude-4-sonnet", "claude-4-sonnet")
	// Event 5: k1 has empty model -> should set ModelIncomplete=true when modelSelector != ""
	insertProjectedUsageEvent(t, db, 5, k1, 3000, 100, "", "")

	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()

	// Single-key model observation: k1 gpt-4o should sum 300+200=500 and flag ModelIncomplete due to Event 5.
	obs1, err := sqliteobs.ObserveModelTx(ctx, tx, k1, resourcepolicy.MetricToken, "gpt-4o", 5, 500, 3500)
	if err != nil {
		t.Fatalf("ObserveModelTx: %v", err)
	}
	if obs1.Count != 2 || obs1.TokenSum == nil || *obs1.TokenSum != 500 || !obs1.ModelIncomplete {
		t.Fatalf("obs1 = %+v (sum=%v)", obs1, obs1.TokenSum)
	}

	// Pool observation across [k1, k2, k1] deduplicates usage_events.id and sums gpt-4o across k1+k2 = 300+200+400=900.
	obsPool, err := sqliteobs.ObservePoolTx(ctx, tx, []identity.APIKeyID{k1, k2, k1}, resourcepolicy.MetricToken, "gpt-4o", 5, 500, 3500)
	if err != nil {
		t.Fatalf("ObservePoolTx: %v", err)
	}
	if obsPool.Count != 3 || obsPool.TokenSum == nil || *obsPool.TokenSum != 900 || !obsPool.ModelIncomplete {
		t.Fatalf("obsPool = %+v", obsPool)
	}

	// Pool observation without model filter across [k1, k2] up to event 4 (all models known): 300+200+400+900 = 1800, complete.
	obsAll, err := sqliteobs.ObservePoolTx(ctx, tx, []identity.APIKeyID{k1, k2}, resourcepolicy.MetricToken, "", 4, 500, 3500)
	if err != nil {
		t.Fatalf("ObservePoolTx all: %v", err)
	}
	if obsAll.Count != 4 || *obsAll.TokenSum != 1800 || obsAll.ModelIncomplete || obsAll.TokenIncomplete {
		t.Fatalf("obsAll = %+v", obsAll)
	}

	// ComputeRollingRecoveryAtMSTx with limit=800, duration=5000 across events 1..3 (gpt-4o, total=900):
	// Dropping ts=1000 (events 1+2 = 500 tokens) drops remaining from 900 to 400 < 800 -> resumes at 1000 + 5000 = 6000!
	resumes1, ok1, err := sqliteobs.ComputeRollingRecoveryAtMSTx(ctx, tx, []identity.APIKeyID{k1, k2}, resourcepolicy.MetricToken, "gpt-4o", 800, 5000, 4, 500, 3500)
	if err != nil || !ok1 || resumes1 != 6000 {
		t.Fatalf("ComputeRollingRecoveryAtMSTx case 1 = (%d, %v, %v), want (6000, true, nil)", resumes1, ok1, err)
	}
	// With limit=300, total=900: dropping ts=1000 leaves 400 >= 300, must also drop ts=2000 -> resumes at 2000 + 5000 = 7000!
	resumes2, ok2, err := sqliteobs.ComputeRollingRecoveryAtMSTx(ctx, tx, []identity.APIKeyID{k1, k2}, resourcepolicy.MetricToken, "gpt-4o", 300, 5000, 4, 500, 3500)
	if err != nil || !ok2 || resumes2 != 7000 {
		t.Fatalf("ComputeRollingRecoveryAtMSTx case 2 = (%d, %v, %v), want (7000, true, nil)", resumes2, ok2, err)
	}

	// EarliestUsageTimestampTx: k2 overall vs k2 gpt-4o vs k2 claude-4-sonnet.
	earliestAll, foundAll, err := sqliteobs.EarliestUsageTimestampTx(ctx, tx, []identity.APIKeyID{k2}, "", 5)
	if err != nil || !foundAll || earliestAll != 2000 {
		t.Fatalf("EarliestUsageTimestampTx k2 all = (%d, %v, %v)", earliestAll, foundAll, err)
	}
	earliestSonnet, foundSonnet, err := sqliteobs.EarliestUsageTimestampTx(ctx, tx, []identity.APIKeyID{k2}, "claude-4-sonnet", 5)
	if err != nil || !foundSonnet || earliestSonnet != 2500 {
		t.Fatalf("EarliestUsageTimestampTx k2 sonnet = (%d, %v, %v)", earliestSonnet, foundSonnet, err)
	}
	// highWater <= 0 must return (0, false, nil) matching ObservePoolTx u.id <= highWater bound.
	if earliestZero, foundZero, err := sqliteobs.EarliestUsageTimestampTx(ctx, tx, []identity.APIKeyID{k2}, "", 0); err != nil || foundZero || earliestZero != 0 {
		t.Fatalf("EarliestUsageTimestampTx highWater=0 = (%d, %v, %v), want (0, false, nil)", earliestZero, foundZero, err)
	}

	// Multi-chunk pool test (> 500 keys) verifies no SQLite bind limit failure.
	manyKeys := make([]identity.APIKeyID, 0, 510)
	manyKeys = append(manyKeys, k1)
	for i := range 509 {
		manyKeys = append(manyKeys, makeKey(100+i))
	}
	obsChunked, err := sqliteobs.ObservePoolTx(ctx, tx, manyKeys, resourcepolicy.MetricRequest, "", 4, 500, 3500)
	if err != nil || obsChunked.Count != 2 {
		t.Fatalf("chunked ObservePoolTx = (%+v, %v), want Count=2", obsChunked, err)
	}
	_ = tx.Rollback()

	// Archive deleted coverage overlap test.
	if _, err := db.Exec(`insert into usage_archive_deleted_coverage_daily (utc_day, deleted_event_count, min_timestamp_ms, max_timestamp_ms)
		values (20454, 3, 1500, 1800)`); err != nil {
		t.Fatalf("insert archive deleted coverage: %v", err)
	}
	tx2, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tx2.Rollback()
	if overlap, err := sqliteobs.HasArchiveDeletedCoverageTx(ctx, tx2, 1000, 1500); err != nil || overlap {
		t.Fatalf("non-overlapping [1000, 1500) = (%v, %v), want false", overlap, err)
	}
	if overlap, err := sqliteobs.HasArchiveDeletedCoverageTx(ctx, tx2, 1000, 1501); err != nil || !overlap {
		t.Fatalf("overlapping [1000, 1501) = (%v, %v), want true", overlap, err)
	}
	if overlap, err := sqliteobs.HasArchiveDeletedCoverageTx(ctx, tx2, 1800, 2000); err != nil || !overlap {
		t.Fatalf("overlapping [1800, 2000) = (%v, %v), want true (max_timestamp_ms == 1800 >= 1800)", overlap, err)
	}
	if overlap, err := sqliteobs.HasArchiveDeletedCoverageTx(ctx, tx2, 1801, 2000); err != nil || overlap {
		t.Fatalf("non-overlapping [1801, 2000) = (%v, %v), want false", overlap, err)
	}
}

func TestStage4ObservePoolPreservesLowerBoundOnMissingSource(t *testing.T) {
	db, makeKey := openObsStage4TestDB(t)
	ctx := context.Background()
	k1 := makeKey(10)

	// Event 1 is present with 1200 tokens; event 2 is projected-only (missing from usage_events).
	insertProjectedUsageEvent(t, db, 1, k1, 1000, 1200, "gpt-4o", "gpt-4o")
	hMissing := sha256.Sum256([]byte("missing-ev-2"))
	if _, err := db.Exec(`insert into gateway_usage_identity_projection_v1
		(usage_event_id, event_hash, evidence_timestamp_ms, api_key_state, api_key_id, credential_state, schema_version, projected_at_ms)
		values (2, ?, 2000, 'mapped', ?, 'unknown', 1, 2001)`, hex.EncodeToString(hMissing[:]), string(k1)); err != nil {
		t.Fatalf("insert orphan projection: %v", err)
	}

	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()

	obs, err := sqliteobs.ObservePoolTx(ctx, tx, []identity.APIKeyID{k1}, resourcepolicy.MetricToken, "gpt-4o", 2, 500, 2500)
	if err != sqliteobs.ErrSourceIncomplete {
		t.Fatalf("ObservePoolTx err = %v, want ErrSourceIncomplete", err)
	}
	if obs.Overflow || obs.Count != 1 || obs.TokenSum == nil || *obs.TokenSum != 1200 {
		t.Fatalf("ObservePoolTx lower bound lost: %+v", obs)
	}
}
