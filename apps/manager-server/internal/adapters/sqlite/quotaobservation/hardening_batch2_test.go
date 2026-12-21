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

func openBatch2ObsDB(t *testing.T) (*sql.DB, identity.APIKeyID, identity.APIKeyID) {
	t.Helper()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "batch2_obs.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := sqlite.Migrate(db); err != nil {
		t.Fatal(err)
	}
	k1, _ := identity.NewAPIKeyID()
	k2, _ := identity.NewAPIKeyID()
	for _, k := range []identity.APIKeyID{k1, k2} {
		if _, err := db.Exec(`insert into gateway_api_key_identities (id, revision, lifecycle, created_at_ms, updated_at_ms)
			values (?, 1, 'active', 1000, 1000)`, string(k)); err != nil {
			t.Fatal(err)
		}
	}
	return db, k1, k2
}

func seedStaleProjectionEvent(t *testing.T, db *sql.DB, evID int64, state, sourceHash string, tsMS, tokens int64, model string) {
	t.Helper()
	h := sha256.Sum256([]byte(fmt.Sprintf("obs-batch2-%d-%s-%d", evID, sourceHash, tsMS)))
	evHash := hex.EncodeToString(h[:])
	if _, err := db.Exec(`insert into usage_events (id, event_hash, timestamp_ms, timestamp, model, requested_model, total_tokens, failed, created_at_ms)
		values (?, ?, ?, '2026-01-01T00:00:00Z', ?, ?, ?, 0, ?)`, evID, evHash, tsMS, model, model, tokens, tsMS); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`insert into gateway_usage_identity_projection_v1
		(usage_event_id, event_hash, evidence_timestamp_ms, api_key_state, api_key_id, api_key_source_hash, credential_state, schema_version, projected_at_ms)
		values (?, ?, ?, ?, null, ?, 'unknown', 1, ?)`, evID, evHash, tsMS, state, sourceHash, tsMS+1); err != nil {
		t.Fatal(err)
	}
}

func TestObserveMemberScopesCountsSoleOwnerStaleAndFlagsMultiOwnerAndPreRetirementStale(t *testing.T) {
	ctx := context.Background()
	db, k1, k2 := openBatch2ObsDB(t)

	soleHashSum := sha256.Sum256([]byte("sole-retired-secret"))
	soleHash := hex.EncodeToString(soleHashSum[:])
	sharedHashSum := sha256.Sum256([]byte("shared-multi-owner-secret"))
	sharedHash := hex.EncodeToString(sharedHashSum[:])

	// Sole-owned retired hash on k1 (retired at 5000).
	if _, err := db.Exec(`insert into gateway_api_key_source_bindings
		(api_key_id, runtime_identity, api_key_hash, first_seen_at_ms, last_seen_at_ms, retired_at_ms)
		values (?, 'rt-1', ?, 1000, 4999, 5000)`, string(k1), soleHash); err != nil {
		t.Fatal(err)
	}
	// Multi-owner hash shared between k1 and k2 (retired at 5000).
	if _, err := db.Exec(`insert into gateway_api_key_source_bindings
		(api_key_id, runtime_identity, api_key_hash, first_seen_at_ms, last_seen_at_ms, retired_at_ms)
		values (?, 'rt-1', ?, 1000, 4999, 5000), (?, 'rt-2', ?, 1000, 4999, 5000)`,
		string(k1), sharedHash, string(k2), sharedHash); err != nil {
		t.Fatal(err)
	}

	// Post-retirement in-flight stale events on soleHash -> attributed to k1!
	seedStaleProjectionEvent(t, db, 1, "stale", soleHash, 5100, 400, "gpt-4o")
	seedStaleProjectionEvent(t, db, 2, "stale", soleHash, 5500, 600, "gpt-4o")

	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	obs, err := sqliteobs.ObservePoolTx(ctx, tx, []identity.APIKeyID{k1}, resourcepolicy.MetricToken, "gpt-4o", 2, 4000, 7000)
	if err != nil {
		t.Fatal(err)
	}
	if obs.Count != 2 || obs.TokenSum == nil || *obs.TokenSum != 1000 || obs.IdentityIncomplete {
		t.Fatalf("sole-owner stale observation = %+v, want count=2 tokens=1000 identityIncomplete=false", obs)
	}
	recMS, ok, err := sqliteobs.ComputeRollingRecoveryAtMSTx(ctx, tx, []identity.APIKeyID{k1}, resourcepolicy.MetricToken, "gpt-4o", 900, 10_000, 2, 4000, 7000)
	if err != nil || !ok || recMS != 5100+10_000 {
		t.Fatalf("rolling recovery with stale = (%d, %v, %v), want (%d, true, nil)", recMS, ok, err, 5100+10_000)
	}
	earliest, err := sqliteobs.EarliestUsageTimestampTx(ctx, tx, []identity.APIKeyID{k1}, "gpt-4o", 2)
	if err != nil || !earliest.Found || earliest.TimestampMS != 5100 || earliest.Incomplete() {
		t.Fatalf("earliest with sole-owner stale = %+v, want ts=5100 complete", earliest)
	}
	_ = tx.Rollback()

	// Multi-owner stale event -> MUST NOT attribute silently; sets IdentityIncomplete!
	seedStaleProjectionEvent(t, db, 3, "stale", sharedHash, 5200, 100, "gpt-4o")
	tx2, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	obsMulti, err := sqliteobs.ObservePoolTx(ctx, tx2, []identity.APIKeyID{k2}, resourcepolicy.MetricToken, "gpt-4o", 3, 4000, 7000)
	if err != nil {
		t.Fatal(err)
	}
	if !obsMulti.IdentityIncomplete || obsMulti.Count != 0 {
		t.Fatalf("multi-owner stale observation = %+v, want identityIncomplete=true count=0", obsMulti)
	}
	earliestMulti, err := sqliteobs.EarliestUsageTimestampTx(ctx, tx2, []identity.APIKeyID{k2}, "gpt-4o", 3)
	if err != nil || !earliestMulti.HasIdentityIncomplete || !earliestMulti.Incomplete() {
		t.Fatalf("multi-owner earliest = %+v, want HasIdentityIncomplete=true", earliestMulti)
	}
	_ = tx2.Rollback()

	// Pre-retirement unexplained stale event on soleHash (ts=4500 < retiredAt=5000) -> IdentityIncomplete!
	seedStaleProjectionEvent(t, db, 4, "stale", soleHash, 4500, 100, "gpt-4o")
	tx3, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	obsPre, err := sqliteobs.ObservePoolTx(ctx, tx3, []identity.APIKeyID{k1}, resourcepolicy.MetricToken, "gpt-4o", 4, 4000, 7000)
	if err != nil {
		t.Fatal(err)
	}
	if !obsPre.IdentityIncomplete {
		t.Fatalf("pre-retirement stale observation = %+v, want identityIncomplete=true", obsPre)
	}
	earliestPre, err := sqliteobs.EarliestUsageTimestampTx(ctx, tx3, []identity.APIKeyID{k1}, "gpt-4o", 4)
	if err != nil || !earliestPre.HasIdentityIncomplete {
		t.Fatalf("pre-retirement stale earliest = %+v, want HasIdentityIncomplete=true", earliestPre)
	}
	_ = tx3.Rollback()
}
