package labs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	sqliterepo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/sqlite"
)

func openTestSQLite(t *testing.T) (*sql.DB, string) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "manager.sqlite")
	db, err := sqliterepo.Open(dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db, dbPath
}

func TestRepositoryDefaultUnwrittenStateAndManagerConfigIsolation(t *testing.T) {
	db, _ := openTestSQLite(t)
	ctx := context.Background()

	const sentinelManagerConfig = `{"cpaConnection":{"cpaBaseUrl":"http://127.0.0.1:8317"},"unknown_top":{"keep":true}}`
	if _, err := db.ExecContext(
		ctx,
		`insert into settings(key, value, updated_at_ms) values(?, ?, ?)`,
		"manager_config_v1",
		sentinelManagerConfig,
		int64(12345),
	); err != nil {
		t.Fatalf("seed manager_config_v1: %v", err)
	}

	repo := New(db)
	rec, found, err := repo.Get(ctx, "demo_feature")
	if err != nil {
		t.Fatalf("Get unwritten: %v", err)
	}
	if found {
		t.Fatalf("expected found=false for unwritten feature, got true")
	}
	if rec.SchemaVersion != CurrentSchemaVersion || rec.Revision != 0 || rec.Enabled || string(rec.Config) != "{}" || rec.UpdatedAtMS != 0 {
		t.Fatalf("unexpected default record: %+v config=%s", rec, string(rec.Config))
	}

	updated, err := repo.SetEnabled(ctx, "demo_feature", true, 0)
	if err != nil {
		t.Fatalf("SetEnabled(0->1): %v", err)
	}
	if updated.Revision != 1 || !updated.Enabled || string(updated.Config) != "{}" || updated.SchemaVersion != CurrentSchemaVersion || updated.UpdatedAtMS <= 0 {
		t.Fatalf("unexpected updated record: %+v config=%s", updated, string(updated.Config))
	}

	updated, err = repo.SetConfig(ctx, "demo_feature", json.RawMessage(`{"mode":"strict","limit":10}`), 1)
	if err != nil {
		t.Fatalf("SetConfig(1->2): %v", err)
	}
	if updated.Revision != 2 || !updated.Enabled || string(updated.Config) != `{"mode":"strict","limit":10}` {
		t.Fatalf("unexpected config record: %+v config=%s", updated, string(updated.Config))
	}

	// Verify stored under isolated key labs.feature.<id>.v1 and manager_config_v1 untouched.
	var storedKeyCount int
	if err := db.QueryRowContext(ctx, `select count(*) from settings where key = ?`, "labs.feature.demo_feature.v1").Scan(&storedKeyCount); err != nil {
		t.Fatalf("query labs key: %v", err)
	}
	if storedKeyCount != 1 {
		t.Fatalf("expected 1 row for labs.feature.demo_feature.v1, got %d", storedKeyCount)
	}

	var managerCfgValue string
	var managerCfgTS int64
	if err := db.QueryRowContext(ctx, `select value, updated_at_ms from settings where key = 'manager_config_v1'`).Scan(&managerCfgValue, &managerCfgTS); err != nil {
		t.Fatalf("read manager_config_v1: %v", err)
	}
	if managerCfgValue != sentinelManagerConfig || managerCfgTS != 12345 {
		t.Fatalf("manager_config_v1 was modified: value=%q ts=%d", managerCfgValue, managerCfgTS)
	}
}

func TestRepositoryCASConflictAndUnknownConfigFieldPreservation(t *testing.T) {
	db, _ := openTestSQLite(t)
	ctx := context.Background()
	repo := New(db)

	// Non-zero expectedRevision on unwritten feature must fail with 409 conflict.
	_, err := repo.SetEnabled(ctx, "alpha-1", true, 1)
	if !errors.Is(err, ErrRevisionConflict) {
		t.Fatalf("expected ErrRevisionConflict on unwritten expectedRevision=1, got %v", err)
	}
	var conflict *RevisionConflictError
	if !errors.As(err, &conflict) || conflict.Expected != 1 || conflict.Actual != 0 {
		t.Fatalf("unexpected conflict details: %+v", conflict)
	}

	// Seed a row containing unknown config fields and an unknown top-level field
	// (simulating a newer build writing extra fields).
	const seededRow = `{"schema_version":1,"revision":3,"enabled":false,"config":{"known":"v1","future_nested":{"flag":true,"weights":[1,2,3]}},"updated_at_ms":5000,"future_meta":{"owner":"v2.next"}}`
	if _, err := db.ExecContext(
		ctx,
		`insert into settings(key, value, updated_at_ms) values(?, ?, ?)`,
		"labs.feature.alpha-1.v1",
		seededRow,
		int64(5000),
	); err != nil {
		t.Fatalf("seed labs row: %v", err)
	}

	// Stale expectedRevision fails without mutating row.
	if _, err := repo.SetEnabled(ctx, "alpha-1", true, 2); !errors.Is(err, ErrRevisionConflict) {
		t.Fatalf("expected ErrRevisionConflict for stale revision 2, got %v", err)
	}

	// Matching revision toggles enabled while preserving unknown config & top-level fields.
	rec, err := repo.SetEnabled(ctx, "alpha-1", true, 3)
	if err != nil {
		t.Fatalf("SetEnabled(3->4): %v", err)
	}
	if rec.Revision != 4 || !rec.Enabled {
		t.Fatalf("unexpected record after SetEnabled: %+v", rec)
	}
	if string(rec.Config) != `{"known":"v1","future_nested":{"flag":true,"weights":[1,2,3]}}` {
		t.Fatalf("SetEnabled altered config: got %s", string(rec.Config))
	}

	// Verify unknown top-level field also survived in SQLite.
	var rawAfter string
	if err := db.QueryRowContext(ctx, `select value from settings where key = 'labs.feature.alpha-1.v1'`).Scan(&rawAfter); err != nil {
		t.Fatalf("scan stored row: %v", err)
	}
	if !strings.Contains(rawAfter, `"future_meta":{"owner":"v2.next"}`) {
		t.Fatalf("unknown top-level field was lost: %s", rawAfter)
	}

	// Stale SetConfig fails without mutating enabled or config.
	if _, err := repo.SetConfig(ctx, "alpha-1", json.RawMessage(`{"known":"v2"}`), 3); !errors.Is(err, ErrRevisionConflict) {
		t.Fatalf("expected ErrRevisionConflict for stale SetConfig, got %v", err)
	}

	// Matching SetConfig updates config while leaving enabled=true intact.
	rec, err = repo.SetConfig(ctx, "alpha-1", json.RawMessage(`{"known":"v2"}`), 4)
	if err != nil {
		t.Fatalf("SetConfig(4->5): %v", err)
	}
	if rec.Revision != 5 || !rec.Enabled || string(rec.Config) != `{"known":"v2"}` {
		t.Fatalf("unexpected record after SetConfig: %+v config=%s", rec, string(rec.Config))
	}
}

func TestRepositorySetEnabledSeedsDefaultConfigOnlyWhenAbsent(t *testing.T) {
	db, _ := openTestSQLite(t)
	ctx := context.Background()
	repo := New(db)

	rec, err := repo.SetEnabled(ctx, "seeded", true, 0, json.RawMessage(`{"timeout_ms":5000}`))
	if err != nil {
		t.Fatalf("SetEnabled absent with defaultConfig: %v", err)
	}
	if string(rec.Config) != `{"timeout_ms":5000}` || rec.Revision != 1 {
		t.Fatalf("expected seeded defaultConfig, got %s rev=%d", string(rec.Config), rec.Revision)
	}

	rec, err = repo.SetConfig(ctx, "seeded", json.RawMessage(`{"timeout_ms":9000,"extra":"keep"}`), 1)
	if err != nil {
		t.Fatalf("SetConfig: %v", err)
	}

	// Subsequent SetEnabled must NOT overwrite stored config with defaultConfig.
	rec, err = repo.SetEnabled(ctx, "seeded", false, 2, json.RawMessage(`{"timeout_ms":5000}`))
	if err != nil {
		t.Fatalf("SetEnabled existing with defaultConfig: %v", err)
	}
	if rec.Enabled || rec.Revision != 3 || string(rec.Config) != `{"timeout_ms":9000,"extra":"keep"}` {
		t.Fatalf("expected stored config preserved, got enabled=%v rev=%d config=%s", rec.Enabled, rec.Revision, string(rec.Config))
	}
}

func TestRepositoryConcurrentCASOnlyOneWinner(t *testing.T) {
	db, _ := openTestSQLite(t)
	ctx := context.Background()
	repo := New(db)

	const workers = 8
	start := make(chan struct{})
	var wins atomic.Int32
	var conflicts atomic.Int32
	var otherErrs atomic.Int32

	var wg sync.WaitGroup
	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			_, err := repo.SetEnabled(ctx, "concurrent_feature", idx%2 == 0, 0)
			switch {
			case err == nil:
				wins.Add(1)
			case errors.Is(err, ErrRevisionConflict):
				conflicts.Add(1)
			default:
				otherErrs.Add(1)
				t.Errorf("worker %d unexpected error: %v", idx, err)
			}
		}(i)
	}
	close(start)
	wg.Wait()

	if wins.Load() != 1 || conflicts.Load() != workers-1 || otherErrs.Load() != 0 {
		t.Fatalf("concurrent CAS counts: wins=%d conflicts=%d other=%d", wins.Load(), conflicts.Load(), otherErrs.Load())
	}

	// Second round from revision 1 with concurrent SetConfig writers.
	start2 := make(chan struct{})
	wins.Store(0)
	conflicts.Store(0)
	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start2
			cfg := json.RawMessage(`{"worker":` + string(rune('0'+idx)) + `}`)
			_, err := repo.SetConfig(ctx, "concurrent_feature", cfg, 1)
			switch {
			case err == nil:
				wins.Add(1)
			case errors.Is(err, ErrRevisionConflict):
				conflicts.Add(1)
			default:
				otherErrs.Add(1)
				t.Errorf("config worker %d unexpected error: %v", idx, err)
			}
		}(i)
	}
	close(start2)
	wg.Wait()

	if wins.Load() != 1 || conflicts.Load() != workers-1 || otherErrs.Load() != 0 {
		t.Fatalf("concurrent SetConfig CAS counts: wins=%d conflicts=%d other=%d", wins.Load(), conflicts.Load(), otherErrs.Load())
	}
}

func TestRepositoryRollbackOnTransactionErrorAndReopenRecovery(t *testing.T) {
	db, dbPath := openTestSQLite(t)
	ctx := context.Background()
	repo := New(db)

	rec, err := repo.SetEnabled(ctx, "durable_feature", true, 0)
	if err != nil {
		t.Fatalf("initial SetEnabled: %v", err)
	}
	rec, err = repo.SetConfig(ctx, "durable_feature", json.RawMessage(`{"endpoint":"https://example.invalid"}`), rec.Revision)
	if err != nil {
		t.Fatalf("initial SetConfig: %v", err)
	}

	// Install a temporary trigger that aborts updates to force a transaction rollback.
	if _, err := db.ExecContext(ctx, `
		create trigger abort_labs_update before update on settings
		when new.key = 'labs.feature.durable_feature.v1'
		begin
			select raise(abort, 'forced rollback');
		end;
	`); err != nil {
		t.Fatalf("create trigger: %v", err)
	}

	if _, err := repo.SetEnabled(ctx, "durable_feature", false, rec.Revision); err == nil {
		t.Fatal("expected error from abort trigger, got nil")
	}

	// Remove trigger and verify state was rolled back intact.
	if _, err := db.ExecContext(ctx, `drop trigger abort_labs_update`); err != nil {
		t.Fatalf("drop trigger: %v", err)
	}
	afterAbort, found, err := repo.Get(ctx, "durable_feature")
	if err != nil || !found {
		t.Fatalf("Get after rollback: found=%v err=%v", found, err)
	}
	if afterAbort.Revision != rec.Revision || !afterAbort.Enabled || string(afterAbort.Config) != string(rec.Config) {
		t.Fatalf("state drifted after rollback: got %+v want %+v", afterAbort, rec)
	}

	// Close and reopen SQLite DB to verify full persistence recovery.
	if err := db.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}
	reopened, err := sqliterepo.Open(dbPath)
	if err != nil {
		t.Fatalf("reopen db: %v", err)
	}
	t.Cleanup(func() { _ = reopened.Close() })

	reopenedRepo := New(reopened)
	recovered, found, err := reopenedRepo.Get(ctx, "durable_feature")
	if err != nil || !found {
		t.Fatalf("Get after reopen: found=%v err=%v", found, err)
	}
	if recovered.Revision != rec.Revision ||
		recovered.Enabled != rec.Enabled ||
		recovered.UpdatedAtMS != rec.UpdatedAtMS ||
		string(recovered.Config) != string(rec.Config) ||
		recovered.SchemaVersion != CurrentSchemaVersion {
		t.Fatalf("recovered record mismatch: got %+v config=%s, want %+v config=%s",
			recovered, string(recovered.Config), rec, string(rec.Config))
	}

	listed, err := reopenedRepo.ListByIDs(ctx, []string{"durable_feature", "never_written"})
	if err != nil {
		t.Fatalf("ListByIDs: %v", err)
	}
	if len(listed) != 1 || listed["durable_feature"].Revision != rec.Revision {
		t.Fatalf("unexpected ListByIDs result: %+v", listed)
	}
}

func TestRepositoryValidationAndCorruptRows(t *testing.T) {
	db, _ := openTestSQLite(t)
	ctx := context.Background()
	repo := New(db)

	badIDs := []string{"", "Upper", "../escape", "a/b", "a;b", "a.b", "_leading", "-leading", strings.Repeat("a", 65)}
	for _, id := range badIDs {
		if _, _, err := repo.Get(ctx, id); !errors.Is(err, ErrInvalidFeatureID) {
			t.Fatalf("Get(%q): expected ErrInvalidFeatureID, got %v", id, err)
		}
		if _, err := repo.SetEnabled(ctx, id, true, 0); !errors.Is(err, ErrInvalidFeatureID) {
			t.Fatalf("SetEnabled(%q): expected ErrInvalidFeatureID, got %v", id, err)
		}
		if _, err := repo.SetConfig(ctx, id, json.RawMessage(`{}`), 0); !errors.Is(err, ErrInvalidFeatureID) {
			t.Fatalf("SetConfig(%q): expected ErrInvalidFeatureID, got %v", id, err)
		}
	}

	badConfigs := []string{"", "null", "[]", `"str"`, "123", "{bad", `{}{}`, "true"}
	for _, raw := range badConfigs {
		if _, err := repo.SetConfig(ctx, "valid_id", json.RawMessage(raw), 0); !errors.Is(err, ErrInvalidConfig) {
			t.Fatalf("SetConfig(%q): expected ErrInvalidConfig, got %v", raw, err)
		}
	}

	// Corrupt stored record must fail closed and never be overwritten.
	if _, err := db.ExecContext(
		ctx,
		`insert into settings(key, value, updated_at_ms) values(?, ?, ?)`,
		"labs.feature.corrupt_one.v1",
		`{"schema_version":99,"revision":1,"enabled":true,"config":{},"updated_at_ms":1}`,
		int64(1),
	); err != nil {
		t.Fatalf("insert corrupt row: %v", err)
	}
	if _, _, err := repo.Get(ctx, "corrupt_one"); !errors.Is(err, ErrCorruptRecord) {
		t.Fatalf("expected ErrCorruptRecord on Get, got %v", err)
	}
	if _, err := repo.SetEnabled(ctx, "corrupt_one", false, 1); !errors.Is(err, ErrCorruptRecord) {
		t.Fatalf("expected ErrCorruptRecord on SetEnabled, got %v", err)
	}
}

func TestRepositoryVerbatimRawPreservationAcrossSetEnabled(t *testing.T) {
	db, _ := openTestSQLite(t)
	ctx := context.Background()
	repo := New(db)

	const (
		rawConfig    = `{  "html": "a<b>&c",   "nested" : { "x" : 1 , "y" : "<tag>&" }  }`
		rawExtraMeta = `{  "note": "x<y&z",  "ver" : 2  }`
	)
	seeded := `{"schema_version":1,"revision":3,"enabled":false,"config":` + rawConfig + `,"updated_at_ms":5000,"future_meta":` + rawExtraMeta + `}`
	if _, err := db.ExecContext(
		ctx,
		`insert into settings(key, value, updated_at_ms) values(?, ?, ?)`,
		"labs.feature.verbatim_lab.v1",
		seeded,
		int64(5000),
	); err != nil {
		t.Fatalf("seed verbatim row: %v", err)
	}

	returned, err := repo.SetEnabled(ctx, "verbatim_lab", true, 3)
	if err != nil {
		t.Fatalf("SetEnabled: %v", err)
	}
	if string(returned.Config) != rawConfig {
		t.Fatalf("returned config was modified:\ngot:  %s\nwant: %s", string(returned.Config), rawConfig)
	}

	loaded, found, err := repo.Get(ctx, "verbatim_lab")
	if err != nil || !found {
		t.Fatalf("Get after SetEnabled: found=%v err=%v", found, err)
	}
	if string(loaded.Config) != string(returned.Config) {
		t.Fatalf("returned config differs from Get:\nreturned: %s\nloaded:   %s", string(returned.Config), string(loaded.Config))
	}

	var storedRaw string
	if err := db.QueryRowContext(ctx, `select value from settings where key = 'labs.feature.verbatim_lab.v1'`).Scan(&storedRaw); err != nil {
		t.Fatalf("query stored raw: %v", err)
	}
	if !strings.Contains(storedRaw, `"config":`+rawConfig) {
		t.Fatalf("stored config bytes were altered:\n%s", storedRaw)
	}
	if !strings.Contains(storedRaw, `"future_meta":`+rawExtraMeta) {
		t.Fatalf("stored unknown top-level bytes were altered:\n%s", storedRaw)
	}
}

func TestRepositoryRejectsExcessiveConfigDepthAndDuplicateTopLevelKeys(t *testing.T) {
	db, _ := openTestSQLite(t)
	ctx := context.Background()
	repo := New(db)

	// Seed valid revision 1 first.
	initial, err := repo.SetConfig(ctx, "depth_lab", json.RawMessage(`{"ok":true}`), 0)
	if err != nil {
		t.Fatalf("initial SetConfig: %v", err)
	}

	// Build a JSON object nested beyond MaxConfigDepth.
	var deep strings.Builder
	for range MaxConfigDepth + 5 {
		deep.WriteString(`{"a":`)
	}
	deep.WriteString(`1`)
	for range MaxConfigDepth + 5 {
		deep.WriteString(`}`)
	}
	if _, err := repo.SetConfig(ctx, "depth_lab", json.RawMessage(deep.String()), initial.Revision); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("deep config: want ErrInvalidConfig, got %v", err)
	}
	// Prior bytes and revision must remain intact.
	after, found, err := repo.Get(ctx, "depth_lab")
	if err != nil || !found || after.Revision != initial.Revision || string(after.Config) != `{"ok":true}` {
		t.Fatalf("rejected deep config mutated state: found=%v err=%v rec=%+v cfg=%s", found, err, after, string(after.Config))
	}

	// Duplicate top-level keys in stored JSON must fail closed with ErrCorruptRecord
	// on Get, ListByIDs, SetEnabled, and SetConfig.
	dupRow := `{"schema_version":1,"revision":1,"revision":2,"enabled":false,"config":{},"updated_at_ms":100}`
	if _, err := db.ExecContext(
		ctx,
		`insert into settings(key, value, updated_at_ms) values(?, ?, ?)`,
		"labs.feature.dup_key_lab.v1",
		dupRow,
		int64(100),
	); err != nil {
		t.Fatalf("seed dup_key_lab: %v", err)
	}
	if _, _, err := repo.Get(ctx, "dup_key_lab"); !errors.Is(err, ErrCorruptRecord) {
		t.Fatalf("Get dup_key_lab: want ErrCorruptRecord, got %v", err)
	}
	if _, err := repo.ListByIDs(ctx, []string{"dup_key_lab"}); !errors.Is(err, ErrCorruptRecord) {
		t.Fatalf("ListByIDs dup_key_lab: want ErrCorruptRecord, got %v", err)
	}
	if _, err := repo.SetEnabled(ctx, "dup_key_lab", true, 2); !errors.Is(err, ErrCorruptRecord) {
		t.Fatalf("SetEnabled dup_key_lab: want ErrCorruptRecord, got %v", err)
	}
	if _, err := repo.SetConfig(ctx, "dup_key_lab", json.RawMessage(`{}`), 2); !errors.Is(err, ErrCorruptRecord) {
		t.Fatalf("SetConfig dup_key_lab: want ErrCorruptRecord, got %v", err)
	}
}

func TestRepositoryMixedContentionAcrossSeparateDBHandles(t *testing.T) {
	db1, dbPath := openTestSQLite(t)
	db2, err := sqliterepo.Open(dbPath)
	if err != nil {
		t.Fatalf("open second sqlite handle: %v", err)
	}
	t.Cleanup(func() { _ = db2.Close() })

	repo1 := New(db1)
	repo2 := New(db2)
	ctx := context.Background()

	if _, err := repo1.SetEnabled(ctx, "cross_handle", false, 0); err != nil {
		t.Fatalf("seed cross_handle: %v", err)
	}

	start := make(chan struct{})
	var wins atomic.Int32
	var conflicts atomic.Int32
	var other atomic.Int32
	var wg sync.WaitGroup

	for i := range 6 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			r := repo1
			if idx%2 == 1 {
				r = repo2
			}
			var writeErr error
			if idx%2 == 0 {
				_, writeErr = r.SetEnabled(ctx, "cross_handle", true, 1)
			} else {
				_, writeErr = r.SetConfig(ctx, "cross_handle", json.RawMessage(`{"writer":1}`), 1)
			}
			switch {
			case writeErr == nil:
				wins.Add(1)
			case errors.Is(writeErr, ErrRevisionConflict):
				conflicts.Add(1)
			default:
				other.Add(1)
				t.Errorf("worker %d unexpected err: %v", idx, writeErr)
			}
		}(i)
	}
	close(start)
	wg.Wait()

	if wins.Load() != 1 || conflicts.Load() != 5 || other.Load() != 0 {
		t.Fatalf("cross-handle CAS: wins=%d conflicts=%d other=%d", wins.Load(), conflicts.Load(), other.Load())
	}
}
