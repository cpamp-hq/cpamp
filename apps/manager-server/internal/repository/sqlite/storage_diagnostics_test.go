package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestClassifyStorageObjectCoversAllMigratedTables(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "schema-classify.sqlite")
	db, waitClosed, err := OpenTracked(dbPath)
	if err != nil {
		t.Fatalf("OpenTracked: %v", err)
	}
	defer func() {
		_ = db.Close()
		waitClosed()
	}()

	diag, err := InspectSQLiteStorage(context.Background(), db, DBStatInspectOptions{})
	if err != nil {
		t.Fatalf("InspectSQLiteStorage: %v", err)
	}
	if diag.DBStat.Status != StorageStatusComplete || !diag.DBStat.Available {
		t.Fatalf("expected complete dbstat, got status=%q available=%v reason=%q", diag.DBStat.Status, diag.DBStat.Available, diag.DBStat.ReasonCode)
	}

	var unclassified []string
	for _, obj := range diag.DBStat.Objects {
		if obj.Category == StorageCategoryOtherUnclassified {
			unclassified = append(unclassified, fmt.Sprintf("%s (kind=%s owner=%s)", obj.Name, obj.Kind, obj.OwnerTable))
		}
	}
	if len(unclassified) > 0 {
		t.Fatalf("built-in CPAMP schema objects fell into other_unclassified: %v", unclassified)
	}
}

func TestInspectSQLiteStorageEmptyAndPopulatedNoDoubleCounting(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "storage-diag.sqlite")
	db, waitClosed, err := OpenTracked(dbPath)
	if err != nil {
		t.Fatalf("OpenTracked: %v", err)
	}
	defer func() {
		_ = db.Close()
		waitClosed()
	}()

	// Case A: Empty migrated database
	emptyDiag, err := InspectSQLiteStorage(context.Background(), db, DBStatInspectOptions{})
	if err != nil {
		t.Fatalf("InspectSQLiteStorage(empty): %v", err)
	}
	assertStorageInvariants(t, emptyDiag)
	if emptyDiag.Files.Status != StorageStatusComplete || emptyDiag.Files.MainDB.LogicalBytes == nil || *emptyDiag.Files.MainDB.LogicalBytes <= 0 {
		t.Fatalf("unexpected empty file breakdown: %#v", emptyDiag.Files)
	}
	if runtime.GOOS != "windows" && !emptyDiag.Files.AllocationSupported {
		t.Fatalf("expected unix allocation_supported=true, got false")
	}

	// Case B, C, D, P: Add raw events, projection + FTS, custom unclassified table + autoindex + regular index
	ctx := context.Background()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	payload := strings.Repeat("x", 1024)
	for i := 1; i <= 200; i++ {
		ts := int64(1700000000000 + i*1000)
		hash := fmt.Sprintf("evt-hash-%06d", i)
		if _, err := tx.ExecContext(ctx, `
			insert into usage_events (
				event_hash, timestamp_ms, timestamp, model, provider, source, auth_index,
				input_tokens, output_tokens, total_tokens, failed, raw_json, created_at_ms
			) values (?, ?, '2026-01-01T00:00:00Z', 'gpt-test', 'openai', 'src', 'auth-1', 100, 50, 150, 0, ?, ?)`,
			hash, ts, payload, ts); err != nil {
			_ = tx.Rollback()
			t.Fatalf("insert usage_events[%d]: %v", i, err)
		}
		if _, err := tx.ExecContext(ctx, `
			insert into usage_monitoring_event_projection_v1 (
				event_id, timestamp_ms, search_text, account_key, provider, executor_type,
				model, analytics_model, resolved_model, auth_index, source, source_hash,
				api_key_hash, account_snapshot, auth_label_snapshot, auth_file_snapshot,
				auth_provider_snapshot, auth_project_id_snapshot, reasoning_effort, service_tier,
				failed, input_tokens, output_tokens, reasoning_tokens, cached_tokens,
				cache_tokens, cache_read_tokens, cache_creation_tokens,
				normalized_total_input_tokens, total_tokens, header_quota_plan_type,
				header_error_kind, header_error_code, header_trace_id, updated_at_ms
			) values (
				?, ?, ?, 'acct-1', 'openai', 'codex',
				'gpt-test', 'gpt-test', 'gpt-test', 'auth-1', 'src', 'src-hash',
				'key-hash', 'acct-snap', 'label-snap', 'file-snap',
				'openai', '', '', '',
				0, 100, 50, 0, 0,
				0, 0, 0,
				100, 150, '',
				'', '', '', ?
			)`,
			i, ts, fmt.Sprintf("searchable-token-%04d model-gpt-test %s", i, strings.Repeat("abc ", 20)), ts); err != nil {
			_ = tx.Rollback()
			t.Fatalf("insert projection[%d]: %v", i, err)
		}
	}
	if _, err := tx.ExecContext(ctx, `
		create table custom_unclassified_notes (
			id integer primary key,
			code text unique not null,
			body text not null
		);
		create index idx_custom_unclassified_notes_body on custom_unclassified_notes(body);
	`); err != nil {
		_ = tx.Rollback()
		t.Fatalf("create custom table: %v", err)
	}
	for i := 1; i <= 40; i++ {
		if _, err := tx.ExecContext(ctx, `insert into custom_unclassified_notes (code, body) values (?, ?)`,
			fmt.Sprintf("code-%03d", i), strings.Repeat("note-", 100)); err != nil {
			_ = tx.Rollback()
			t.Fatalf("insert custom row: %v", err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}

	// Capture WAL & row counts BEFORE diagnostics to prove zero mutation.
	var beforeEventCount int64
	if err := db.QueryRowContext(ctx, `select count(*) from usage_events`).Scan(&beforeEventCount); err != nil {
		t.Fatalf("count before: %v", err)
	}

	diag, err := InspectSQLiteStorage(ctx, db, DBStatInspectOptions{})
	if err != nil {
		t.Fatalf("InspectSQLiteStorage(populated): %v", err)
	}
	assertStorageInvariants(t, diag)

	// Verify WAL unmerged bytes (Case F)
	if diag.Files.WAL.LogicalBytes == nil || *diag.Files.WAL.LogicalBytes <= 0 {
		t.Fatalf("expected non-zero WAL bytes before checkpoint, got %#v", diag.Files.WAL)
	}

	// Verify object kinds: table, index, auto_index, fts_shadow, system_table (Cases C, D)
	seenKinds := make(map[string]int)
	var seenCustomTable, seenCustomIndex, seenCustomAutoIndex, seenFTSShadow bool
	for _, obj := range diag.DBStat.Objects {
		seenKinds[obj.Kind]++
		if obj.Name == "usage_monitoring_event_search_v1" {
			t.Fatalf("virtual table usage_monitoring_event_search_v1 must not appear alongside shadow tables")
		}
		if obj.Kind == StorageObjectKindFTSShadow && obj.OwnerTable == "usage_monitoring_event_search_v1" {
			seenFTSShadow = true
			if obj.Category != StorageCategoryFTSSearch {
				t.Fatalf("FTS shadow %s category = %q, want %q", obj.Name, obj.Category, StorageCategoryFTSSearch)
			}
		}
		if obj.Name == "custom_unclassified_notes" {
			seenCustomTable = true
			if obj.Kind != StorageObjectKindTable || obj.Category != StorageCategoryOtherUnclassified {
				t.Fatalf("custom table classification = %#v", obj)
			}
		}
		if obj.Name == "idx_custom_unclassified_notes_body" {
			seenCustomIndex = true
			if obj.Kind != StorageObjectKindIndex || obj.OwnerTable != "custom_unclassified_notes" || obj.Category != StorageCategoryOtherUnclassified {
				t.Fatalf("custom index classification = %#v", obj)
			}
		}
		if strings.HasPrefix(obj.Name, "sqlite_autoindex_custom_unclassified_notes_") {
			seenCustomAutoIndex = true
			if obj.Kind != StorageObjectKindAutoIndex || obj.OwnerTable != "custom_unclassified_notes" || obj.Category != StorageCategoryOtherUnclassified {
				t.Fatalf("custom autoindex classification = %#v", obj)
			}
		}
	}
	if !seenFTSShadow || !seenCustomTable || !seenCustomIndex || !seenCustomAutoIndex {
		t.Fatalf("missing expected object kinds: fts=%v customTable=%v customIndex=%v customAutoIndex=%v kinds=%v",
			seenFTSShadow, seenCustomTable, seenCustomIndex, seenCustomAutoIndex, seenKinds)
	}

	// Case E: Create freelist pages by deleting rows without VACUUM.
	if _, err := db.ExecContext(ctx, `delete from usage_events where id <= 150`); err != nil {
		t.Fatalf("delete events to produce freelist: %v", err)
	}
	afterDeleteDiag, err := InspectSQLiteStorage(ctx, db, DBStatInspectOptions{})
	if err != nil {
		t.Fatalf("InspectSQLiteStorage(after delete): %v", err)
	}
	assertStorageInvariants(t, afterDeleteDiag)
	if afterDeleteDiag.Pages.FreelistCount == nil || *afterDeleteDiag.Pages.FreelistCount <= 0 {
		t.Fatalf("expected freelist_count > 0 after bulk delete without VACUUM, got %#v", afterDeleteDiag.Pages)
	}
	if afterDeleteDiag.Pages.ReusableFreeBytes == nil || *afterDeleteDiag.Pages.ReusableFreeBytes != *afterDeleteDiag.Pages.FreelistCount**afterDeleteDiag.Pages.PageSize {
		t.Fatalf("reusable_free_bytes mismatch: %#v", afterDeleteDiag.Pages)
	}
	// Verify diagnostic scan itself did not mutate event rows.
	var afterEventCount int64
	if err := db.QueryRowContext(ctx, `select count(*) from usage_events`).Scan(&afterEventCount); err != nil {
		t.Fatalf("count after: %v", err)
	}
	if afterEventCount != beforeEventCount-150 {
		t.Fatalf("unexpected row count mutation: got %d want %d", afterEventCount, beforeEventCount-150)
	}
}

func TestInspectSQLiteStorageDBStatUnavailableGracefulDegrade(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "no-dbstat.sqlite")
	db, waitClosed, err := OpenTracked(dbPath)
	if err != nil {
		t.Fatalf("OpenTracked: %v", err)
	}
	defer func() {
		_ = db.Close()
		waitClosed()
	}()

	diag, err := InspectSQLiteStorage(context.Background(), db, DBStatInspectOptions{
		ForceDBStatUnavailable: true,
	})
	if err != nil {
		t.Fatalf("InspectSQLiteStorage(ForceDBStatUnavailable): %v", err)
	}
	if diag.Files.Status != StorageStatusComplete || diag.Pages.Status != StorageStatusComplete {
		t.Fatalf("expected base files/pages complete when dbstat unavailable, got files=%q pages=%q", diag.Files.Status, diag.Pages.Status)
	}
	if diag.DBStat.Status != StorageStatusUnavailable || diag.DBStat.Available {
		t.Fatalf("expected dbstat unavailable, got %#v", diag.DBStat)
	}
	if diag.Pages.UnattributedPageBytes != nil {
		t.Fatalf("unattributed_page_bytes must be nil when dbstat is unavailable, got %v", *diag.Pages.UnattributedPageBytes)
	}
}

func TestInspectSQLiteStorageCancellationAndTimeout(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "cancel.sqlite")
	db, waitClosed, err := OpenTracked(dbPath)
	if err != nil {
		t.Fatalf("OpenTracked: %v", err)
	}
	defer func() {
		_ = db.Close()
		waitClosed()
	}()

	// Deterministic cancellation via PerObjectHook
	cancelCtx, cancel := context.WithCancel(context.Background())
	var seen int
	diag, err := InspectSQLiteStorage(cancelCtx, db, DBStatInspectOptions{
		PerObjectHook: func(_ context.Context, _ string) error {
			seen++
			if seen == 3 {
				cancel()
			}
			return nil
		},
	})
	if err != nil {
		t.Fatalf("InspectSQLiteStorage(cancel) returned unexpected err=%v", err)
	}
	if diag.DBStat.Status != StorageStatusCancelled {
		t.Fatalf("expected dbstat status cancelled, got %q", diag.DBStat.Status)
	}
	if diag.DBStat.ScannedObjectCount == nil || diag.DBStat.TotalObjectCount == nil || *diag.DBStat.ScannedObjectCount >= *diag.DBStat.TotalObjectCount {
		t.Fatalf("expected early stop on cancel, scanned=%v total=%v", diag.DBStat.ScannedObjectCount, diag.DBStat.TotalObjectCount)
	}

	// Deterministic timeout
	timeoutCtx, timeoutCancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer timeoutCancel()
	diagTimeout, err := InspectSQLiteStorage(timeoutCtx, db, DBStatInspectOptions{
		PerObjectHook: func(ctx context.Context, _ string) error {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(50 * time.Millisecond):
				return nil
			}
		},
	})
	if err != nil {
		t.Fatalf("InspectSQLiteStorage(timeout) returned unexpected err=%v", err)
	}
	if diagTimeout.DBStat.Status != StorageStatusTimeout {
		t.Fatalf("expected dbstat status timeout, got %q", diagTimeout.DBStat.Status)
	}
}

func TestInspectSQLiteStorageLiveWriteSnapshotShiftNullsUnattributed(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "live-shift.sqlite")
	db, waitClosed, err := OpenTracked(dbPath)
	if err != nil {
		t.Fatalf("OpenTracked: %v", err)
	}
	defer func() {
		_ = db.Close()
		waitClosed()
	}()

	var wroteOnce bool
	diag, err := InspectSQLiteStorage(context.Background(), db, DBStatInspectOptions{
		PerObjectHook: func(_ context.Context, _ string) error {
			if !wroteOnce {
				wroteOnce = true
				_, execErr := db.Exec(`insert into settings (key, value, updated_at_ms) values ('diag_shift_test', 'v1', 1)`)
				return execErr
			}
			return nil
		},
	})
	if err != nil {
		t.Fatalf("InspectSQLiteStorage: %v", err)
	}
	if diag.DBStat.SnapshotConsistent {
		t.Fatalf("expected SnapshotConsistent=false when external write commits mid-scan")
	}
	if !diag.LiveWriteShift {
		t.Fatalf("expected LiveWriteShift=true when data_version changes mid-scan")
	}
	if diag.Pages.UnattributedPageBytes != nil {
		t.Fatalf("expected UnattributedPageBytes=nil on cross-snapshot shift, got %d", *diag.Pages.UnattributedPageBytes)
	}
}

func TestInspectSQLiteStorageInMemoryMarksFilesUnavailableWithoutZeroing(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("open memory db: %v", err)
	}
	defer db.Close()
	if _, err := db.Exec(`create table sample (id integer primary key, v text)`); err != nil {
		t.Fatalf("create table: %v", err)
	}

	diag, err := InspectSQLiteStorage(context.Background(), db, DBStatInspectOptions{})
	if err != nil {
		t.Fatalf("InspectSQLiteStorage(memory): %v", err)
	}
	if diag.Files.Status != StorageStatusUnavailable || diag.Files.MainDB.LogicalBytes != nil || diag.Files.TotalLogicalBytes != nil {
		t.Fatalf("in-memory files must remain nil/unavailable rather than 0, got %#v", diag.Files)
	}
	if diag.DBStat.Status != StorageStatusComplete || diag.DBStat.AttributedBytes <= 0 {
		t.Fatalf("expected dbstat complete on in-memory db, got %#v", diag.DBStat)
	}
}

func assertStorageInvariants(t *testing.T, diag SQLiteStorageDiagnostics) {
	t.Helper()
	if diag.DBStat.Status != StorageStatusComplete {
		t.Fatalf("expected complete dbstat, got %q (%q)", diag.DBStat.Status, diag.DBStat.ReasonCode)
	}
	var sumObjects int64
	for _, obj := range diag.DBStat.Objects {
		sumObjects += obj.TotalBytes
	}
	if sumObjects != diag.DBStat.AttributedBytes {
		t.Fatalf("sum(objects)=%d != attributed_bytes=%d", sumObjects, diag.DBStat.AttributedBytes)
	}
	var sumCategories int64
	for _, cat := range diag.DBStat.Categories {
		sumCategories += cat.TotalBytes
		if cat.TableBytes+cat.IndexBytes+cat.AutoIndexBytes+cat.FTSBytes != cat.TotalBytes {
			t.Fatalf("category %s sub-bytes mismatch: %#v", cat.Category, cat)
		}
	}
	if sumCategories != diag.DBStat.AttributedBytes {
		t.Fatalf("sum(categories)=%d != attributed_bytes=%d", sumCategories, diag.DBStat.AttributedBytes)
	}
	var sumKinds int64
	for _, k := range diag.DBStat.ByKind {
		sumKinds += k.TotalBytes
	}
	if sumKinds != diag.DBStat.AttributedBytes {
		t.Fatalf("sum(by_kind)=%d != attributed_bytes=%d", sumKinds, diag.DBStat.AttributedBytes)
	}
	if diag.DBStat.DataSplit == nil {
		t.Fatalf("expected non-nil data_split")
	}
	split := diag.DBStat.DataSplit
	if split.RawEventsBytes+split.DerivedDataBytes+split.OtherOperationalBytes != diag.DBStat.AttributedBytes {
		t.Fatalf("data_split mismatch: %#v attributed=%d", split, diag.DBStat.AttributedBytes)
	}
	if diag.Pages.LogicalPageBytes != nil && diag.Pages.UsedPageBytes != nil && diag.Pages.ReusableFreeBytes != nil {
		if *diag.Pages.UsedPageBytes+*diag.Pages.ReusableFreeBytes != *diag.Pages.LogicalPageBytes {
			t.Fatalf("used + free != logical_page_bytes: %#v", diag.Pages)
		}
	}
}
