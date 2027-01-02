package usage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/config"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/http/middleware"
	sqliterepo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/sqlite"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/store"
	usageparser "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/usage"
)

func newStorageDiagTestStore(t *testing.T) (*store.Store, config.Config) {
	t.Helper()
	dir := t.TempDir()
	cfg := config.Config{
		DBPath:          filepath.Join(dir, "usage.sqlite"),
		DataDir:         dir,
		UsageArchiveDir: filepath.Join(dir, "usage-archives"),
		DataKey:         strings.Repeat("a", 64),
	}
	st, err := store.Open(cfg.DBPath)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st, cfg
}

func makeDiagEvent(i int, tsMS int64) usageparser.Event {
	return usageparser.Event{
		EventHash:    fmt.Sprintf("%064x", i),
		TimestampMS:  tsMS,
		Timestamp:    time.UnixMilli(tsMS).UTC().Format(time.RFC3339Nano),
		Model:        "gpt-5-mini",
		Provider:     "openai",
		Source:       "acct-a",
		AuthIndex:    "auth-1",
		APIKeyHash:   "sk-diag-hash",
		InputTokens:  120,
		OutputTokens: 45,
		TotalTokens:  165,
		RawJSON:      fmt.Sprintf(`{"id":"%06d","payload":"%s"}`, i, strings.Repeat("p", 256)),
	}
}

func TestStorageDiagnosticsSnapshotDoesNotTriggerScan(t *testing.T) {
	st, cfg := newStorageDiagTestStore(t)
	var hookCalls atomic.Int32
	svc := New(st,
		WithArchive(ArchiveConfig{Directory: cfg.UsageArchiveDir}),
		WithStorageDiagnostics(StorageDiagnosticsConfig{
			PerObjectHook: func(context.Context, string) error {
				hookCalls.Add(1)
				return nil
			},
		}),
	)

	snap := svc.StorageDiagnosticsSnapshot(context.Background())
	if !snap.Supported || snap.InProgress || snap.LastReport != nil {
		t.Fatalf("unexpected initial snapshot: %#v", snap)
	}
	if hookCalls.Load() != 0 {
		t.Fatalf("StorageDiagnosticsSnapshot must never scan dbstat, hookCalls=%d", hookCalls.Load())
	}
}

func TestStorageDiagnosticsArchivesAndNonOverlappingTotals(t *testing.T) {
	st, cfg := newStorageDiagTestStore(t)
	ctx := context.Background()
	baseTS := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC).UnixMilli()
	events := make([]usageparser.Event, 0, 20)
	for i := 1; i <= 20; i++ {
		events = append(events, makeDiagEvent(i, baseTS+int64(i)*1000))
	}
	if _, err := st.InsertEvents(ctx, events); err != nil {
		t.Fatalf("InsertEvents: %v", err)
	}

	svc := New(st, WithArchive(ArchiveConfig{Directory: cfg.UsageArchiveDir}))

	// Case H1: Archive directory does not exist yet (no runs) -> 0 bytes, complete.
	reportBefore, err := svc.RunStorageDiagnostics(ctx)
	if err != nil {
		t.Fatalf("RunStorageDiagnostics(no archive dir): %v", err)
	}
	if reportBefore.Status != sqliterepo.StorageStatusComplete || reportBefore.Source != StorageReportSourceLive {
		t.Fatalf("unexpected reportBefore: status=%q source=%q", reportBefore.Status, reportBefore.Source)
	}
	if reportBefore.Archives.DirectoryExists || reportBefore.Archives.TotalLogicalBytes == nil || *reportBefore.Archives.TotalLogicalBytes != 0 {
		t.Fatalf("expected missing archive dir to report 0 logical bytes with DirectoryExists=false: %#v", reportBefore.Archives)
	}
	if !reportBefore.Totals.CombinedScopeComplete || reportBefore.Totals.CombinedLogicalBytes == nil ||
		*reportBefore.Totals.CombinedLogicalBytes != *reportBefore.Totals.SQLiteFilesLogicalBytes {
		t.Fatalf("unexpected combined total before archive: %#v", reportBefore.Totals)
	}

	// Case G & K: Create & publish an archive run so real manifest + gzip segment exist on disk.
	created, err := svc.CreateArchive(ctx, baseTS+15_000)
	if err != nil {
		t.Fatalf("CreateArchive: %v", err)
	}
	resumed, err := svc.ResumeArchive(ctx, created.Run.ID)
	if err != nil {
		t.Fatalf("ResumeArchive: %v", err)
	}
	if resumed.Run.Status != "archived" {
		t.Fatalf("expected archived run, got %q", resumed.Run.Status)
	}

	// Also place an untracked temp file inside the run dir and verify it is counted safely without reading content.
	tempPath := filepath.Join(cfg.UsageArchiveDir, created.Run.ID, ".archive-tmp-leftover")
	if err := os.WriteFile(tempPath, []byte("tmp-bytes"), 0o600); err != nil {
		t.Fatalf("write temp file: %v", err)
	}

	reportWithArchive, err := svc.RunStorageDiagnostics(ctx)
	if err != nil {
		t.Fatalf("RunStorageDiagnostics(with archive): %v", err)
	}
	if reportWithArchive.Status != sqliterepo.StorageStatusComplete {
		t.Fatalf("expected complete report, got %q warnings=%#v", reportWithArchive.Status, reportWithArchive.Warnings)
	}
	if !reportWithArchive.Archives.DirectoryExists || reportWithArchive.Archives.ManagedFileCount == nil || *reportWithArchive.Archives.ManagedFileCount < 3 {
		t.Fatalf("expected >= 3 archive files (manifest + segment + temp), got %#v", reportWithArchive.Archives)
	}
	if reportWithArchive.Archives.TempFileCount == nil || *reportWithArchive.Archives.TempFileCount != 1 {
		t.Fatalf("expected temp_file_count=1, got %#v", reportWithArchive.Archives)
	}
	if reportWithArchive.Archives.TotalLogicalBytes == nil || *reportWithArchive.Archives.TotalLogicalBytes <= 0 {
		t.Fatalf("expected positive archive bytes, got %#v", reportWithArchive.Archives)
	}
	if reportWithArchive.Totals.CombinedLogicalBytes == nil ||
		*reportWithArchive.Totals.CombinedLogicalBytes != *reportWithArchive.Totals.SQLiteFilesLogicalBytes+*reportWithArchive.Totals.ArchiveFilesLogicalBytes {
		t.Fatalf("combined total mismatch: %#v", reportWithArchive.Totals)
	}

	// Verify cached snapshot preserves Source="cached"
	cached := svc.StorageDiagnosticsSnapshot(ctx)
	if cached.LastReport == nil || cached.LastReport.Source != StorageReportSourceCached || cached.LastReport.ScanID != reportWithArchive.ScanID {
		t.Fatalf("unexpected cached snapshot: %#v", cached)
	}

	// Case H2: Symlink inside archive directory must NEVER be followed (marks partial + skipped_entry_count > 0)
	outsideFile := filepath.Join(t.TempDir(), "outside-secret.bin")
	if err := os.WriteFile(outsideFile, make([]byte, 4096), 0o600); err != nil {
		t.Fatalf("write outside file: %v", err)
	}
	symlinkPath := filepath.Join(cfg.UsageArchiveDir, created.Run.ID, "escape.jsonl.gz")
	if err := os.Symlink(outsideFile, symlinkPath); err != nil {
		t.Fatalf("create symlink: %v", err)
	}
	reportSymlink, err := svc.RunStorageDiagnostics(ctx)
	if err != nil {
		t.Fatalf("RunStorageDiagnostics(symlink): %v", err)
	}
	if reportSymlink.Archives.Status != sqliterepo.StorageStatusPartial || reportSymlink.Archives.SkippedEntryCount < 1 {
		t.Fatalf("expected symlink skipped & partial status, got %#v", reportSymlink.Archives)
	}
	if *reportSymlink.Archives.TotalLogicalBytes != *reportWithArchive.Archives.TotalLogicalBytes {
		t.Fatalf("symlink target bytes leaked into archive total: before=%d after=%d",
			*reportWithArchive.Archives.TotalLogicalBytes, *reportSymlink.Archives.TotalLogicalBytes)
	}
	if reportSymlink.Totals.CombinedScopeComplete {
		t.Fatalf("combined_scope_complete must be false when archives are partial")
	}

	// Case H3: Unreadable archive directory (Unix) -> unavailable with nil TotalLogicalBytes (not 0!)
	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		if err := os.Chmod(cfg.UsageArchiveDir, 0o000); err != nil {
			t.Fatalf("chmod 0000: %v", err)
		}
		defer func() { _ = os.Chmod(cfg.UsageArchiveDir, 0o700) }()
		reportUnreadable, err := svc.RunStorageDiagnostics(ctx)
		if err != nil {
			t.Fatalf("RunStorageDiagnostics(unreadable): %v", err)
		}
		if reportUnreadable.Archives.Status != sqliterepo.StorageStatusUnavailable {
			t.Fatalf("expected archives unavailable on chmod 0000, got %#v", reportUnreadable.Archives)
		}
		if reportUnreadable.Archives.TotalLogicalBytes != nil {
			t.Fatalf("unreadable archive dir must report nil TotalLogicalBytes (unknown), not %d", *reportUnreadable.Archives.TotalLogicalBytes)
		}
		if reportUnreadable.Totals.CoverageScope != StorageCoverageSQLiteOnly {
			t.Fatalf("expected sqlite_only coverage scope, got %q", reportUnreadable.Totals.CoverageScope)
		}
	}
}

func TestStorageDiagnosticsConcurrencyCancelTimeoutAndMaintenanceConflict(t *testing.T) {
	st, cfg := newStorageDiagTestStore(t)
	ctx := context.Background()

	// Seed a successful cached report first so we can prove failed/cancelled scans do NOT overwrite cache.
	baseSvc := New(st, WithArchive(ArchiveConfig{Directory: cfg.UsageArchiveDir}))
	initialReport, err := baseSvc.RunStorageDiagnostics(ctx)
	if err != nil || initialReport.Status != sqliterepo.StorageStatusComplete {
		t.Fatalf("initial scan: report=%#v err=%v", initialReport, err)
	}

	// Case L & M: Concurrent trigger rejected with ErrStorageDiagnosticsScanInProgress; Cancel stops first scan cleanly.
	started := make(chan struct{})
	release := make(chan struct{})
	var startedOnce sync.Once
	svc := New(st,
		WithArchive(ArchiveConfig{Directory: cfg.UsageArchiveDir}),
		WithStorageDiagnostics(StorageDiagnosticsConfig{
			Timeout: 5 * time.Second,
			PerObjectHook: func(scanCtx context.Context, _ string) error {
				startedOnce.Do(func() { close(started) })
				select {
				case <-scanCtx.Done():
					return scanCtx.Err()
				case <-release:
					return nil
				}
			},
		}),
	)
	// Seed cache on svc directly via a clean run? No, use a switchable gate:
	close(release)
	seeded, err := svc.RunStorageDiagnostics(ctx)
	if err != nil || seeded.Status != sqliterepo.StorageStatusComplete {
		t.Fatalf("seeded scan: %v", err)
	}

	// Re-arm gate for concurrent + cancel test
	started2 := make(chan struct{})
	var once2 sync.Once
	svc.storageDiagnostics.mu.Lock()
	svc.storageDiagnostics.cfg.PerObjectHook = func(scanCtx context.Context, _ string) error {
		once2.Do(func() { close(started2) })
		<-scanCtx.Done()
		return scanCtx.Err()
	}
	svc.storageDiagnostics.mu.Unlock()

	var firstReport StorageDiagnosticsReport
	var firstErr error
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		firstReport, firstErr = svc.RunStorageDiagnostics(ctx)
	}()

	<-started2

	// Concurrent 2nd trigger must be rejected immediately without spawning a 2nd scan.
	if _, err := svc.RunStorageDiagnostics(ctx); !errors.Is(err, ErrStorageDiagnosticsScanInProgress) {
		t.Fatalf("expected ErrStorageDiagnosticsScanInProgress, got %v", err)
	}

	// Scan-ID-bound cancel: mismatched scan_id must NOT cancel the active scan.
	activeSnap := svc.StorageDiagnosticsSnapshot(ctx)
	if !activeSnap.InProgress || activeSnap.RunningScanID == "" {
		t.Fatalf("expected in-progress snapshot with scan_id, got %#v", activeSnap)
	}
	wrongCancel := svc.CancelStorageDiagnostics("scan-wrong-id")
	if wrongCancel.Cancelled || !wrongCancel.InProgress {
		t.Fatalf("mismatched scan_id must not cancel active scan, got %#v", wrongCancel)
	}

	// Matching scan_id cancels active scan explicitly.
	cancelRes := svc.CancelStorageDiagnostics(activeSnap.RunningScanID)
	if !cancelRes.Cancelled {
		t.Fatalf("expected Cancelled=true, got %#v", cancelRes)
	}
	wg.Wait()

	if firstErr != nil {
		t.Fatalf("expected cancelled report (nil err), got err=%v", firstErr)
	}
	if firstReport.Status != sqliterepo.StorageStatusCancelled || firstReport.ReasonCode != "user_cancelled" {
		t.Fatalf("expected user_cancelled report, got status=%q reason=%q", firstReport.Status, firstReport.ReasonCode)
	}

	// Cached report must still be the earlier successful scan (NOT overwritten by cancelled scan!).
	snap := svc.StorageDiagnosticsSnapshot(ctx)
	if snap.LastReport == nil || snap.LastReport.ScanID != seeded.ScanID || snap.LastReport.Status != sqliterepo.StorageStatusComplete {
		t.Fatalf("cancelled scan must not overwrite last successful cache: %#v", snap.LastReport)
	}

	// Heavy maintenance conflict (derived maintenance active)
	svc.SetStorageDiagnosticsMaintenanceCheck(func(context.Context) (bool, string, error) {
		return true, "derived_maintenance_active", nil
	})
	if _, err := svc.RunStorageDiagnostics(ctx); !errors.Is(err, ErrStorageDiagnosticsMaintenanceActive) {
		t.Fatalf("expected ErrStorageDiagnosticsMaintenanceActive, got %v", err)
	}
	svc.SetStorageDiagnosticsMaintenanceCheck(nil)

	// Historical backfill in 'verifying' state must also conflict.
	rawDB, openErr := sql.Open("sqlite", cfg.DBPath)
	if openErr != nil {
		t.Fatalf("sql.Open: %v", openErr)
	}
	defer rawDB.Close()
	if _, err := rawDB.ExecContext(ctx, `
		insert into upgrade_historical_backfill (
			id, status, source_path, source_db_sha256, source_fingerprint, updated_at_ms
		) values (1, 'verifying', '/tmp/src.db', 'sha', 'fp', 2)
	`); err != nil {
		t.Fatalf("insert verifying backfill: %v", err)
	}
	if _, err := svc.RunStorageDiagnostics(ctx); !errors.Is(err, ErrStorageDiagnosticsMaintenanceActive) {
		t.Fatalf("expected ErrStorageDiagnosticsMaintenanceActive for verifying backfill, got %v", err)
	}
	if _, err := rawDB.ExecContext(ctx, `delete from upgrade_historical_backfill where id = 1`); err != nil {
		t.Fatalf("cleanup backfill: %v", err)
	}

	// Preemption: starting maintenance cancels an in-flight scan with preempted_by_maintenance.
	started3 := make(chan struct{})
	var once3 sync.Once
	svc.storageDiagnostics.mu.Lock()
	svc.storageDiagnostics.cfg.PerObjectHook = func(scanCtx context.Context, _ string) error {
		once3.Do(func() { close(started3) })
		<-scanCtx.Done()
		return scanCtx.Err()
	}
	svc.storageDiagnostics.mu.Unlock()
	var preemptReport StorageDiagnosticsReport
	var preemptErr error
	wg.Add(1)
	go func() {
		defer wg.Done()
		preemptReport, preemptErr = svc.RunStorageDiagnostics(ctx)
	}()
	<-started3
	svc.PreemptStorageDiagnosticsForMaintenance()
	wg.Wait()
	if preemptErr != nil || preemptReport.Status != sqliterepo.StorageStatusCancelled || preemptReport.ReasonCode != "preempted_by_maintenance" {
		t.Fatalf("expected preempted_by_maintenance cancellation, got report=%#v err=%v", preemptReport, preemptErr)
	}

	// TrialHold conflict
	middleware.EngageProcessTrialHold()
	defer middleware.ReleaseProcessTrialHold()
	if _, err := svc.RunStorageDiagnostics(ctx); !errors.Is(err, ErrStorageDiagnosticsTrialHoldActive) {
		t.Fatalf("expected ErrStorageDiagnosticsTrialHoldActive, got %v", err)
	}
}

func TestStorageDiagnosticsConcurrentLiveWritesNoInterference(t *testing.T) {
	st, cfg := newStorageDiagTestStore(t)
	ctx := context.Background()
	baseTS := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC).UnixMilli()

	// Seed initial events
	seed := make([]usageparser.Event, 0, 200)
	for i := 1; i <= 200; i++ {
		seed = append(seed, makeDiagEvent(i, baseTS+int64(i)*1000))
	}
	if _, err := st.InsertEvents(ctx, seed); err != nil {
		t.Fatalf("seed InsertEvents: %v", err)
	}

	svc := New(st, WithArchive(ArchiveConfig{Directory: cfg.UsageArchiveDir}))

	// Run concurrent collector-like writers alongside storage diagnostics scan.
	var writeErrors atomic.Int32
	var writtenCount atomic.Int64
	stopWriters := make(chan struct{})
	var writerWG sync.WaitGroup
	writerWG.Add(1)
	go func() {
		defer writerWG.Done()
		seq := 1000
		for {
			select {
			case <-stopWriters:
				return
			default:
			}
			batch := []usageparser.Event{
				makeDiagEvent(seq, baseTS+int64(seq)*1000),
				makeDiagEvent(seq+1, baseTS+int64(seq+1)*1000),
			}
			seq += 2
			res, err := st.InsertEvents(ctx, batch)
			if err != nil {
				writeErrors.Add(1)
				return
			}
			writtenCount.Add(int64(res.Inserted))
			time.Sleep(2 * time.Millisecond)
		}
	}()

	report, err := svc.RunStorageDiagnostics(ctx)
	close(stopWriters)
	writerWG.Wait()

	if err != nil {
		t.Fatalf("RunStorageDiagnostics during live writes: %v", err)
	}
	if writeErrors.Load() != 0 {
		t.Fatalf("concurrent writer encountered %d errors during diagnostics scan", writeErrors.Load())
	}
	if report.Status != sqliterepo.StorageStatusComplete && report.Status != sqliterepo.StorageStatusPartial {
		t.Fatalf("unexpected report status during live writes: %q", report.Status)
	}
	events, _, err := st.Counts(ctx)
	if err != nil {
		t.Fatalf("Counts: %v", err)
	}
	if events != 200+writtenCount.Load() {
		t.Fatalf("event conservation mismatch: db=%d want=%d", events, 200+writtenCount.Load())
	}
}

func TestStorageDiagnosticsArchiveOverlapHardLinkAndBoundedStreaming(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "usage.sqlite")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	// Point archive dir directly at DB parent dir to prove live SQLite files are
	// excluded from archive totals (zero double-counting).
	runDir := filepath.Join(dir, "20260701T000000Z-aaaa1111")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatalf("mkdir runDir: %v", err)
	}
	segPath := filepath.Join(runDir, "segment-0001.jsonl.gz")
	payload := make([]byte, 16384)
	if err := os.WriteFile(segPath, payload, 0o600); err != nil {
		t.Fatalf("write seg: %v", err)
	}
	// Hard-link the live SQLite DB under a different archive filename to prove
	// device/inode matching excludes SQLite aliases (even with custom Unix FileInfo).
	dbAliasPath := filepath.Join(runDir, "segment-db-alias.jsonl.gz")
	if err := os.Link(dbPath, dbAliasPath); err != nil {
		t.Fatalf("os.Link(dbPath): %v", err)
	}

	// Hard-link the same segment to verify physical allocated_bytes are not double-counted.
	hardLinkPath := filepath.Join(runDir, "segment-0002.jsonl.gz")
	if err := os.Link(segPath, hardLinkPath); err != nil {
		t.Fatalf("os.Link: %v", err)
	}

	svc := New(st, WithArchive(ArchiveConfig{Directory: dir}))
	report, err := svc.RunStorageDiagnostics(ctx)
	if err != nil {
		t.Fatalf("RunStorageDiagnostics: %v", err)
	}
	if report.Archives.ManagedFileCount == nil || *report.Archives.ManagedFileCount != 2 {
		t.Fatalf("expected only the 2 archive files (excluding SQLite DB/WAL/SHM), got %#v", report.Archives)
	}
	if report.Archives.TotalLogicalBytes == nil || *report.Archives.TotalLogicalBytes != int64(len(payload)*2) {
		t.Fatalf("unexpected archive logical bytes: %#v", report.Archives.TotalLogicalBytes)
	}
	if report.Archives.TotalAllocatedBytes != nil && *report.Archives.TotalAllocatedBytes > int64(len(payload)+8192) {
		t.Fatalf("hard-linked archive file double-counted physical allocation: allocated=%d", *report.Archives.TotalAllocatedBytes)
	}

	// Bounded streaming ReadDir cap
	svcCapped := New(st,
		WithArchive(ArchiveConfig{Directory: runDir}),
		WithStorageDiagnostics(StorageDiagnosticsConfig{MaxArchiveEntries: 1}),
	)
	cappedReport, err := svcCapped.RunStorageDiagnostics(ctx)
	if err != nil {
		t.Fatalf("RunStorageDiagnostics(capped): %v", err)
	}
	if !cappedReport.Archives.Truncated || cappedReport.Archives.Status != sqliterepo.StorageStatusPartial {
		t.Fatalf("expected truncated partial archive scan at cap=1, got %#v", cappedReport.Archives)
	}
}
