package usage

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/http/middleware"
	sqliterepo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/sqlite"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/usagearchive"
)

const (
	defaultStorageDiagnosticsTimeout    = 30 * time.Second
	defaultStorageDiagnosticsMaxObjects = sqliterepo.DefaultDBStatMaxObjects
	defaultArchiveScanMaxEntries        = 20_000
	defaultArchiveScanMaxDepth          = 4
	archiveReadDirBatchSize             = 256

	StorageDiagnosticsSourceLive     = "live"
	StorageDiagnosticsSourceCached   = "cached"
	StorageReportSourceLive          = StorageDiagnosticsSourceLive
	StorageReportSourceCached        = StorageDiagnosticsSourceCached
	StorageCoverageSQLiteOnly        = "sqlite_only"
	StorageCoverageSQLiteAndArchives = "sqlite_and_archives"
)

var (
	ErrStorageDiagnosticsScanInProgress    = errors.New("storage diagnostics scan already in progress")
	ErrStorageDiagnosticsMaintenanceActive = errors.New("heavy database or archive maintenance is currently active")
	ErrStorageDiagnosticsTrialHoldActive   = errors.New("upgrade trial hold is active")
	ErrStorageDiagnosticsUnavailable       = errors.New("storage diagnostics unavailable")

	errStorageDiagUserCancelled     = errors.New("storage diagnostics cancelled by user")
	errStorageDiagPreemptedByMaint  = errors.New("storage diagnostics preempted by maintenance")
)

// StorageDiagnosticsConfig configures bounds and coordination hooks for
// read-only storage diagnostics.
type StorageDiagnosticsConfig struct {
	Timeout                time.Duration
	MaxObjects             int
	MaxArchiveEntries      int
	MaxArchiveDepth        int
	ForceDBStatUnavailable bool
	HeavyMaintenanceActive func(context.Context) (bool, string, error)
	PerObjectHook          func(context.Context, string) error
	Now                    func() time.Time
}

// StorageDiagnosticsEnvelope is returned by GET .../storage-diagnostics without
// starting a scan.
type StorageDiagnosticsEnvelope struct {
	Supported          bool                      `json:"supported"`
	InProgress         bool                      `json:"in_progress"`
	RunningScanID      string                    `json:"running_scan_id,omitempty"`
	RunningStartedAtMS int64                     `json:"running_started_at_ms,omitempty"`
	LastReport         *StorageDiagnosticsReport `json:"last_report"`
}

// StorageDiagnosticsCancelResult is returned by POST .../storage-diagnostics/cancel.
type StorageDiagnosticsCancelResult struct {
	Cancelled  bool   `json:"cancelled"`
	InProgress bool   `json:"in_progress"`
	ScanID     string `json:"scan_id,omitempty"`
}

// StorageDiagnosticNotice conveys sanitized, machine-readable warnings/degradations.
type StorageDiagnosticNotice struct {
	Section string `json:"section"`
	Code    string `json:"code"`
}

// StorageScanScope summarizes what the diagnostic run covered.
// ScannedObjects and TotalObjects are nil when dbstat was unavailable so callers
// never confuse unavailable metrics with 0 / 0.
type StorageScanScope struct {
	SQLiteFilesInspected bool `json:"sqlite_files_inspected"`
	SQLitePagesInspected bool `json:"sqlite_pages_inspected"`
	DBStatInspected      bool `json:"dbstat_inspected"`
	ArchivesInspected    bool `json:"archives_inspected"`
	ScannedObjects       *int `json:"scanned_objects,omitempty"`
	TotalObjects         *int `json:"total_objects,omitempty"`
	ScannedArchiveFiles  *int `json:"scanned_archive_files,omitempty"`
}

// ArchiveStatusBucket groups managed archive files on disk by reliable run status.
type ArchiveStatusBucket struct {
	Status         string `json:"status"`
	RunCount       int    `json:"run_count"`
	FileCount      int    `json:"file_count"`
	LogicalBytes   int64  `json:"logical_bytes"`
	AllocatedBytes *int64 `json:"allocated_bytes,omitempty"`
}

// ArchiveFilesBreakdown summarizes managed archive files separately from SQLite files.
// Never contains filesystem paths or file contents.
type ArchiveFilesBreakdown struct {
	Status                   string                `json:"status"` // "complete" | "partial" | "not_found" | "unconfigured" | "unavailable" | "timeout" | "cancelled"
	ReasonCode               string                `json:"reason_code,omitempty"`
	Configured               bool                  `json:"configured"`
	DirectoryExists          bool                  `json:"directory_exists"`
	AllocationSupported      bool                  `json:"allocation_supported"`
	ManagedFileCount         *int64                `json:"managed_file_count"`
	ManifestFileCount        *int64                `json:"manifest_file_count"`
	SegmentFileCount         *int64                `json:"segment_file_count"`
	TempFileCount            *int64                `json:"temp_file_count"`
	OtherFileCount           *int64                `json:"other_file_count"`
	SkippedEntryCount        int64                 `json:"skipped_entry_count"`
	Truncated                bool                  `json:"truncated"`
	TotalLogicalBytes        *int64                `json:"total_logical_bytes"`
	TotalAllocatedBytes      *int64                `json:"total_allocated_bytes,omitempty"`
	TempLogicalBytes         *int64                `json:"temp_logical_bytes"`
	RecordedRunCount         *int64                `json:"recorded_run_count,omitempty"`
	RecordedDeletedEventCnt  *int64                `json:"recorded_deleted_event_count,omitempty"`
	RecordedCompressedBytes  *int64                `json:"recorded_compressed_bytes,omitempty"`
	RecordedUncompressedByte *int64                `json:"recorded_uncompressed_bytes,omitempty"`
	ByStatus                 []ArchiveStatusBucket `json:"by_status"`
}

// StorageTotalsSummary presents explicit non-overlapping top-level totals.
type StorageTotalsSummary struct {
	SQLiteFilesLogicalBytes    *int64 `json:"sqlite_files_logical_bytes"`
	SQLiteFilesAllocatedBytes  *int64 `json:"sqlite_files_allocated_bytes,omitempty"`
	ArchiveFilesLogicalBytes   *int64 `json:"archive_files_logical_bytes"`
	ArchiveFilesAllocatedBytes *int64 `json:"archive_files_allocated_bytes,omitempty"`
	CombinedLogicalBytes       *int64 `json:"combined_logical_bytes"`
	CombinedAllocatedBytes     *int64 `json:"combined_allocated_bytes,omitempty"`
	CoverageScope              string `json:"coverage_scope"` // "sqlite_and_archives" | "sqlite_only" | "partial" | "unavailable"
	CombinedScopeComplete      bool   `json:"combined_scope_complete"`
}

// StorageDiagnosticsReport is the complete read-only diagnostics snapshot.
type StorageDiagnosticsReport struct {
	ScanID        string                          `json:"scan_id"`
	Status        string                          `json:"status"` // complete | partial | unavailable | timeout | cancelled | failed
	Source        string                          `json:"source"` // live | cached
	ReasonCode    string                          `json:"reason_code,omitempty"`
	StartedAtMS   int64                           `json:"started_at_ms"`
	CompletedAtMS int64                           `json:"completed_at_ms"`
	DurationMS    int64                           `json:"duration_ms"`
	Scope         StorageScanScope                `json:"scope"`
	Warnings      []StorageDiagnosticNotice       `json:"warnings,omitempty"`
	SQLiteFiles   sqliterepo.SQLiteFilesBreakdown `json:"sqlite_files"`
	SQLitePages   sqliterepo.SQLitePagesBreakdown `json:"sqlite_pages"`
	DBStat        sqliterepo.DBStatBreakdown      `json:"dbstat"`
	Archives      ArchiveFilesBreakdown           `json:"archives"`
	Totals        StorageTotalsSummary            `json:"totals"`
}

type activeStorageScan struct {
	scanID      string
	startedAtMS int64
	cancel      context.CancelCauseFunc
}

type storageDiagnosticsManager struct {
	mu         sync.Mutex
	cfg        StorageDiagnosticsConfig
	active     *activeStorageScan
	lastReport *StorageDiagnosticsReport
}

func int64Ptr(v int64) *int64 { return &v }
func intPtr(v int) *int       { return &v }

func newStorageDiagnosticsManager(cfg StorageDiagnosticsConfig) *storageDiagnosticsManager {
	if cfg.Timeout <= 0 {
		cfg.Timeout = defaultStorageDiagnosticsTimeout
	}
	if cfg.MaxObjects <= 0 {
		cfg.MaxObjects = defaultStorageDiagnosticsMaxObjects
	}
	if cfg.MaxArchiveEntries <= 0 {
		cfg.MaxArchiveEntries = defaultArchiveScanMaxEntries
	}
	if cfg.MaxArchiveDepth <= 0 {
		cfg.MaxArchiveDepth = defaultArchiveScanMaxDepth
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &storageDiagnosticsManager{cfg: cfg}
}

// WithStorageDiagnostics configures bounds and coordination hooks for storage diagnostics.
func WithStorageDiagnostics(cfg StorageDiagnosticsConfig) Option {
	return func(s *Service) {
		s.storageDiagnostics = newStorageDiagnosticsManager(cfg)
	}
}

// SetStorageDiagnosticsMaintenanceCheck registers a heavy-maintenance active predicate
// (for example DerivedMaintenance.Active) after service construction.
func (s *Service) SetStorageDiagnosticsMaintenanceCheck(check func(context.Context) (bool, string, error)) {
	if s == nil {
		return
	}
	mgr := s.ensureStorageDiagnosticsManager()
	mgr.mu.Lock()
	mgr.cfg.HeavyMaintenanceActive = check
	mgr.mu.Unlock()
}

func (s *Service) ensureStorageDiagnosticsManager() *storageDiagnosticsManager {
	if s.storageDiagnostics == nil {
		s.storageDiagnostics = newStorageDiagnosticsManager(StorageDiagnosticsConfig{})
	}
	return s.storageDiagnostics
}

// StorageDiagnosticsSnapshot returns the latest cached report and current running
// state without starting any database scan or filesystem walk.
func (s *Service) StorageDiagnosticsSnapshot(_ context.Context) StorageDiagnosticsEnvelope {
	if s == nil || s.store == nil {
		return StorageDiagnosticsEnvelope{Supported: false}
	}
	mgr := s.ensureStorageDiagnosticsManager()
	mgr.mu.Lock()
	defer mgr.mu.Unlock()

	env := StorageDiagnosticsEnvelope{
		Supported: true,
	}
	if mgr.active != nil {
		env.InProgress = true
		env.RunningScanID = mgr.active.scanID
		env.RunningStartedAtMS = mgr.active.startedAtMS
	}
	if mgr.lastReport != nil {
		cloned := cloneStorageDiagnosticsReport(*mgr.lastReport)
		cloned.Source = StorageDiagnosticsSourceCached
		env.LastReport = &cloned
	}
	return env
}

// CancelStorageDiagnostics cancels an active storage diagnostics scan.
// When scanID is non-empty, cancellation is strictly bound to that scan ID so
// a delayed cancel request for an older scan never cancels a newly admitted scan.
func (s *Service) CancelStorageDiagnostics(scanID string) StorageDiagnosticsCancelResult {
	if s == nil {
		return StorageDiagnosticsCancelResult{}
	}
	mgr := s.ensureStorageDiagnosticsManager()
	mgr.mu.Lock()
	active := mgr.active
	if active == nil {
		mgr.mu.Unlock()
		return StorageDiagnosticsCancelResult{Cancelled: false, InProgress: false}
	}
	trimmedID := strings.TrimSpace(scanID)
	if trimmedID != "" && active.scanID != trimmedID {
		inProgressID := active.scanID
		mgr.mu.Unlock()
		return StorageDiagnosticsCancelResult{
			Cancelled:  false,
			InProgress: true,
			ScanID:     inProgressID,
		}
	}
	activeID := active.scanID
	cancelFn := active.cancel
	mgr.mu.Unlock()

	cancelFn(errStorageDiagUserCancelled)
	return StorageDiagnosticsCancelResult{
		Cancelled:  true,
		InProgress: true,
		ScanID:     activeID,
	}
}

// PreemptStorageDiagnosticsForMaintenance cancels any in-flight read-only
// storage diagnostics scan so real archive or derived maintenance takes priority
// without waiting on diagnostics.
func (s *Service) PreemptStorageDiagnosticsForMaintenance() {
	if s == nil || s.storageDiagnostics == nil {
		return
	}
	mgr := s.storageDiagnostics
	mgr.mu.Lock()
	active := mgr.active
	var cancelFn context.CancelCauseFunc
	if active != nil {
		cancelFn = active.cancel
	}
	mgr.mu.Unlock()
	if cancelFn != nil {
		cancelFn(errStorageDiagPreemptedByMaint)
	}
}

// RunStorageDiagnostics runs one explicit, bounded, single-flight read-only
// storage diagnostics scan.
func (s *Service) RunStorageDiagnostics(ctx context.Context) (StorageDiagnosticsReport, error) {
	if s == nil || s.store == nil {
		return StorageDiagnosticsReport{}, ErrStorageDiagnosticsUnavailable
	}
	if middleware.IsProcessTrialHoldActive() {
		return StorageDiagnosticsReport{}, ErrStorageDiagnosticsTrialHoldActive
	}

	mgr := s.ensureStorageDiagnosticsManager()

	// Reserve the single-flight scan slot FIRST (before any DB conflict queries)
	// and immediately bind the bounded timeout context to cover the whole request.
	mgr.mu.Lock()
	if mgr.active != nil {
		mgr.mu.Unlock()
		return StorageDiagnosticsReport{}, ErrStorageDiagnosticsScanInProgress
	}
	cfg := mgr.cfg
	startedAt := cfg.Now().UTC()
	scanID := newStorageScanID()

	timeoutCtx, timeoutCancel := context.WithTimeout(ctx, cfg.Timeout)
	scanCtx, scanCancel := context.WithCancelCause(timeoutCtx)
	active := &activeStorageScan{
		scanID:      scanID,
		startedAtMS: startedAt.UnixMilli(),
		cancel:      scanCancel,
	}
	mgr.active = active
	mgr.mu.Unlock()

	defer func() {
		scanCancel(nil)
		timeoutCancel()
		mgr.mu.Lock()
		if mgr.active == active {
			mgr.active = nil
		}
		mgr.mu.Unlock()
	}()

	// Re-check heavy maintenance inside the bounded scan context (covers queued,
	// in-flight, and durable archive stages/locks, derived maintenance, and
	// historical backfill in running or verifying).
	if activeMaint, _, maintErr := s.checkHeavyMaintenanceConflict(scanCtx, cfg); maintErr != nil {
		if errors.Is(scanCtx.Err(), context.Canceled) || errors.Is(scanCtx.Err(), context.DeadlineExceeded) {
			return buildInterruptedReport(scanID, startedAt, cfg.Now().UTC(), scanCtx), nil
		}
		return StorageDiagnosticsReport{}, maintErr
	} else if activeMaint {
		return StorageDiagnosticsReport{}, ErrStorageDiagnosticsMaintenanceActive
	}

	sqliteDiag, err := s.store.InspectSQLiteStorage(scanCtx, sqliterepo.DBStatInspectOptions{
		MaxObjects:             cfg.MaxObjects,
		ForceDBStatUnavailable: cfg.ForceDBStatUnavailable,
		PerObjectHook:          cfg.PerObjectHook,
	})
	if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
		return StorageDiagnosticsReport{}, err
	}

	// Collect live SQLite file identities so overlapping archive directories can
	// never double-count the SQLite database/WAL/SHM files.
	sqliteExclusions := collectSQLiteFileExclusions(sqliteDiag.DBPath)

	archives := s.inspectArchiveFiles(scanCtx, cfg, sqliteExclusions)

	completedAt := cfg.Now().UTC()
	durationMS := max(completedAt.Sub(startedAt).Milliseconds(), 0)

	report := assembleStorageDiagnosticsReport(
		scanID,
		startedAt.UnixMilli(),
		completedAt.UnixMilli(),
		durationMS,
		sqliteDiag,
		archives,
		scanCtx,
	)

	// Only cache complete or partial reports (and only if not preempted);
	// never overwrite a prior valid snapshot with a cancelled/timeout/failed run.
	if report.Status == sqliterepo.StorageStatusComplete || report.Status == sqliterepo.StorageStatusPartial {
		mgr.mu.Lock()
		copied := cloneStorageDiagnosticsReport(report)
		copied.Source = StorageDiagnosticsSourceCached
		mgr.lastReport = &copied
		mgr.mu.Unlock()
	}

	return report, nil
}

func buildInterruptedReport(scanID string, startedAt, completedAt time.Time, scanCtx context.Context) StorageDiagnosticsReport {
	status := sqliterepo.StorageStatusCancelled
	reason := "user_cancelled"
	if errors.Is(context.Cause(scanCtx), errStorageDiagPreemptedByMaint) {
		reason = "preempted_by_maintenance"
	} else if errors.Is(scanCtx.Err(), context.DeadlineExceeded) {
		status = sqliterepo.StorageStatusTimeout
		reason = "scan_timeout"
	}
	return StorageDiagnosticsReport{
		ScanID:        scanID,
		Status:        status,
		Source:        StorageDiagnosticsSourceLive,
		ReasonCode:    reason,
		StartedAtMS:   startedAt.UnixMilli(),
		CompletedAtMS: completedAt.UnixMilli(),
		DurationMS:    max(completedAt.Sub(startedAt).Milliseconds(), 0),
		SQLiteFiles: sqliterepo.SQLiteFilesBreakdown{
			Status: sqliterepo.StorageStatusUnavailable,
		},
		SQLitePages: sqliterepo.SQLitePagesBreakdown{
			Status: sqliterepo.StorageStatusUnavailable,
		},
		DBStat: sqliterepo.DBStatBreakdown{
			Status:     status,
			Available:  false,
			ReasonCode: reason,
			ByKind:     []sqliterepo.DBStatKindSummary{},
			Categories: []sqliterepo.DBStatCategorySummary{},
			Objects:    []sqliterepo.DBStatObject{},
		},
		Archives: ArchiveFilesBreakdown{
			Status:   status,
			ByStatus: []ArchiveStatusBucket{},
		},
		Totals: StorageTotalsSummary{
			CoverageScope: "unavailable",
		},
	}
}

func (s *Service) checkHeavyMaintenanceConflict(ctx context.Context, cfg StorageDiagnosticsConfig) (bool, string, error) {
	if middleware.IsProcessTrialHoldActive() {
		return true, "upgrade_trial_verifying", nil
	}
	if cfg.HeavyMaintenanceActive != nil {
		active, reason, err := cfg.HeavyMaintenanceActive(ctx)
		if err != nil {
			return false, "", err
		}
		if active {
			if reason == "" {
				reason = "derived_maintenance_active"
			}
			return true, reason, nil
		}
	}

	// Reuse the authoritative archive conflict guard (checks queued/in-flight
	// archive jobs, in-process archive lock, and durable DB lock/stages).
	if s.store != nil && s.store.UsageArchives != nil {
		conflict, err := s.ArchiveConflictsWithDatabaseMaintenance(ctx)
		if err != nil {
			return false, "", err
		}
		if conflict {
			return true, "archive_active", nil
		}
	}

	// Check active upgrade historical backfill (running OR verifying).
	if s.store != nil {
		backfillActive, err := s.store.HasActiveHistoricalBackfill(ctx)
		if err != nil {
			return false, "", err
		}
		if backfillActive {
			return true, "historical_backfill_active", nil
		}
	}

	return false, "", nil
}

type sqliteFileExclusion struct {
	cleanPath  string
	info       os.FileInfo
	physKey    string
	hasPhysKey bool
}

func collectSQLiteFileExclusions(dbPath string) []sqliteFileExclusion {
	trimmed := strings.TrimSpace(dbPath)
	if trimmed == "" || trimmed == ":memory:" {
		return nil
	}
	absMain, err := filepath.Abs(trimmed)
	if err != nil {
		absMain = filepath.Clean(trimmed)
	}
	candidates := []string{absMain, absMain + "-wal", absMain + "-shm"}
	out := make([]sqliteFileExclusion, 0, len(candidates))
	for _, p := range candidates {
		info, statErr := os.Lstat(p)
		if statErr != nil {
			info = nil
		}
		physKey, hasPhysKey := sqliterepo.FilePhysicalKey(info)
		out = append(out, sqliteFileExclusion{
			cleanPath:  filepath.Clean(p),
			info:       info,
			physKey:    physKey,
			hasPhysKey: hasPhysKey,
		})
	}
	return out
}

func matchesSQLiteExclusion(absPath string, info os.FileInfo, exclusions []sqliteFileExclusion) bool {
	if len(exclusions) == 0 {
		return false
	}
	clean := filepath.Clean(absPath)
	childPhysKey, childHasPhysKey := sqliterepo.FilePhysicalKey(info)
	for _, ex := range exclusions {
		if ex.cleanPath != "" && clean == ex.cleanPath {
			return true
		}
		if ex.hasPhysKey && childHasPhysKey && ex.physKey == childPhysKey {
			return true
		}
		if ex.info != nil && info != nil && os.SameFile(ex.info, info) {
			return true
		}
	}
	return false
}

// inspectArchiveFiles walks the authoritative server-configured archive directory
// read-only using os.OpenRoot (kernel-enforced root containment against TOCTOU
// symlink swaps) and bounded ReadDir batches (never reading/sorting unbounded
// directories or opening archive payloads).
func (s *Service) inspectArchiveFiles(
	ctx context.Context,
	cfg StorageDiagnosticsConfig,
	sqliteExclusions []sqliteFileExclusion,
) ArchiveFilesBreakdown {
	result := ArchiveFilesBreakdown{
		ByStatus: []ArchiveStatusBucket{},
	}

	if err := ctx.Err(); err != nil {
		result.Status = archiveStatusFromContext(err)
		result.ReasonCode = archiveReasonFromContext(err)
		return result
	}

	// O(1) SQL aggregate for persisted archive run metadata (does NOT load all rows).
	var archiveMetaErr error
	if s.store != nil && s.store.UsageArchives != nil {
		totals, err := s.store.ReadUsageArchiveRunTotals(ctx)
		if err != nil {
			archiveMetaErr = err
		} else {
			result.RecordedRunCount = int64Ptr(totals.RunCount)
			result.RecordedDeletedEventCnt = int64Ptr(totals.DeletedEventCount)
			result.RecordedCompressedBytes = int64Ptr(totals.CompressedBytes)
			result.RecordedUncompressedByte = int64Ptr(totals.UncompressedBytes)
		}
	}

	if s.archive == nil || strings.TrimSpace(s.archive.config.Directory) == "" {
		result.Configured = false
		result.DirectoryExists = false
		if archiveMetaErr != nil {
			result.Status = sqliterepo.StorageStatusPartial
			result.ReasonCode = "archive_metadata_unavailable"
		} else {
			result.Status = "unconfigured"
			result.ReasonCode = "archive_directory_unconfigured"
		}
		return result
	}
	result.Configured = true

	archiveDir := filepath.Clean(strings.TrimSpace(s.archive.config.Directory))
	rootDir, openReason, openRootErr := openAnchoredArchiveRoot(archiveDir)
	if openRootErr != nil {
		if openReason == "archive_directory_not_found" {
			result.DirectoryExists = false
			result.ManagedFileCount = int64Ptr(0)
			result.ManifestFileCount = int64Ptr(0)
			result.SegmentFileCount = int64Ptr(0)
			result.TempFileCount = int64Ptr(0)
			result.OtherFileCount = int64Ptr(0)
			result.TotalLogicalBytes = int64Ptr(0)
			result.TempLogicalBytes = int64Ptr(0)
			if archiveMetaErr != nil {
				result.Status = sqliterepo.StorageStatusPartial
				result.ReasonCode = "archive_metadata_unavailable"
			} else {
				result.Status = "not_found"
				result.ReasonCode = "archive_directory_missing"
			}
			return result
		}
		result.DirectoryExists = true
		result.Status = sqliterepo.StorageStatusUnavailable
		result.ReasonCode = openReason
		return result
	}
	result.DirectoryExists = true

	type encounteredFile struct {
		runID          string
		logicalBytes   int64
		allocatedBytes *int64
	}

	var (
		managedFiles      int64
		manifestFiles     int64
		segmentFiles      int64
		tempFiles         int64
		otherFiles        int64
		skippedEntries    int64
		entriesVisited    int
		totalLogical      int64
		totalAllocated    int64
		tempLogical       int64
		allocKnownAll     = true
		allocSeenAny      = false
		truncated         = false
		symlinkSkipped    = false
		unreadableChild   = false
		sqliteOverlapSkip = false
		rootReadFailed    = false
		ctxAbortErr       error
	)
	seenPhysicalKeys := make(map[string]struct{})
	encounteredRunIDs := make(map[string]struct{})
	encounteredFiles := make([]encounteredFile, 0, 64)

	var walkDir func(dir anchoredArchiveDir, relPath string, depth int, runID string)
	walkDir = func(dir anchoredArchiveDir, relPath string, depth int, runID string) {
		defer func() { _ = dir.Close() }()

		// Stream directory entries in bounded batches directly from the anchored
		// directory descriptor (on Unix: single O_DIRECTORY|O_NOFOLLOW|O_NONBLOCK
		// root FD + openat/fstatat; never reopens mutable paths or blocks on FIFOs).
		for !truncated {
			if err := ctx.Err(); err != nil {
				ctxAbortErr = err
				return
			}

			remaining := cfg.MaxArchiveEntries - entriesVisited
			if remaining <= 0 {
				truncated = true
				return
			}
			batchLimit := min(archiveReadDirBatchSize, remaining)
			entries, readErr := dir.ReadDir(batchLimit)
			if readErr != nil && !errors.Is(readErr, io.EOF) {
				if depth == 0 && entriesVisited == 0 {
					rootReadFailed = true
					return
				}
				skippedEntries++
				unreadableChild = true
				return
			}

			for _, entry := range entries {
				if err := ctx.Err(); err != nil {
					ctxAbortErr = err
					return
				}

				entriesVisited++
				if entriesVisited > cfg.MaxArchiveEntries {
					truncated = true
					return
				}

				name := entry.Name()
				childRel := name
				if relPath != "." {
					childRel = path.Join(relPath, name)
				}

				info, lstatErr := dir.LstatChild(name)
				if lstatErr != nil {
					skippedEntries++
					unreadableChild = true
					continue
				}
				mode := info.Mode()
				if mode&os.ModeSymlink != 0 {
					skippedEntries++
					symlinkSkipped = true
					continue
				}

				if info.IsDir() {
					if depth+1 > cfg.MaxArchiveDepth {
						skippedEntries++
						truncated = true
						continue
					}
					nextRunID := runID
					if depth == 0 && validArchiveRunID(name) {
						nextRunID = name
						encounteredRunIDs[name] = struct{}{}
					}
					childDir, openErr := dir.OpenChildDir(name)
					if openErr != nil {
						skippedEntries++
						unreadableChild = true
						continue
					}
					walkDir(childDir, childRel, depth+1, nextRunID)
					if ctxAbortErr != nil || rootReadFailed || truncated {
						return
					}
					continue
				}

				if !mode.IsRegular() {
					skippedEntries++
					continue
				}

				// Never double-count the live SQLite file family if archiveDir overlaps DB path.
				absChild := filepath.Join(archiveDir, filepath.FromSlash(childRel))
				if matchesSQLiteExclusion(absChild, info, sqliteExclusions) {
					skippedEntries++
					sqliteOverlapSkip = true
					continue
				}

				size := info.Size()
				if size < 0 {
					skippedEntries++
					unreadableChild = true
					continue
				}

				managedFiles++
				totalLogical += size

				// Derive physical disk allocation & hard-link identity strictly from the
				// anchored rootFS.Lstat FileInfo (never reopening an unanchored path).
				var countedAlloc *int64
				if alloc, physKey, hasKey, ok := sqliterepo.FileAllocatedBytesFromStat(info); ok && alloc != nil {
					if hasKey {
						allocSeenAny = true
						if _, dup := seenPhysicalKeys[physKey]; dup {
							countedAlloc = int64Ptr(0)
						} else {
							seenPhysicalKeys[physKey] = struct{}{}
							countedAlloc = alloc
							totalAllocated += *alloc
						}
					} else {
						allocKnownAll = false
					}
				} else {
					allocKnownAll = false
				}

				switch {
				case strings.HasPrefix(name, ".archive-tmp-"):
					tempFiles++
					tempLogical += size
				case name == "manifest.json":
					manifestFiles++
				case strings.HasSuffix(strings.ToLower(name), ".jsonl.gz"):
					segmentFiles++
				default:
					otherFiles++
				}

				encounteredFiles = append(encounteredFiles, encounteredFile{
					runID:          runID,
					logicalBytes:   size,
					allocatedBytes: countedAlloc,
				})
			}

			if errors.Is(readErr, io.EOF) || len(entries) == 0 {
				break
			}
			// If we hit the exact cap on this batch, check if more entries exist
			// by reading 1 more entry so truncation is accurately detected.
			if entriesVisited >= cfg.MaxArchiveEntries {
				extra, extraErr := dir.ReadDir(1)
				if len(extra) > 0 || (extraErr != nil && !errors.Is(extraErr, io.EOF)) {
					truncated = true
				}
				break
			}
		}
	}

	walkDir(rootDir, ".", 0, "")
	if ctxAbortErr != nil {
		result.Status = archiveStatusFromContext(ctxAbortErr)
		result.ReasonCode = archiveReasonFromContext(ctxAbortErr)
		result.SkippedEntryCount = skippedEntries
		return result
	}
	if rootReadFailed {
		result.Status = sqliterepo.StorageStatusUnavailable
		result.ReasonCode = "archive_directory_unreadable"
		return result
	}

	// Look up statuses ONLY for the bounded set of encountered run IDs on disk.
	runStatuses := make(map[string]string, len(encounteredRunIDs))
	runStatusLookupFailed := false
	if len(encounteredRunIDs) > 0 && s.store != nil && s.store.UsageArchives != nil {
		ids := make([]string, 0, len(encounteredRunIDs))
		for id := range encounteredRunIDs {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		lookedUp, lookupErr := s.store.ReadUsageArchiveRunStatusesByIDs(ctx, ids)
		if lookupErr != nil {
			archiveMetaErr = lookupErr
			runStatusLookupFailed = true
		} else {
			runStatuses = lookedUp
		}
	}

	type statusAgg struct {
		runs       map[string]struct{}
		files      int
		logical    int64
		allocated  int64
		allocValid bool
	}
	statusAggs := make(map[string]*statusAgg)
	for _, ef := range encounteredFiles {
		bucketStatus := "untracked"
		if ef.runID != "" {
			if runStatusLookupFailed {
				bucketStatus = "unknown"
			} else if st, known := runStatuses[ef.runID]; known && strings.TrimSpace(st) != "" {
				bucketStatus = st
			}
		}
		agg, ok := statusAggs[bucketStatus]
		if !ok {
			agg = &statusAgg{
				runs:       make(map[string]struct{}),
				allocValid: true,
			}
			statusAggs[bucketStatus] = agg
		}
		if ef.runID != "" {
			agg.runs[ef.runID] = struct{}{}
		}
		agg.files++
		agg.logical += ef.logicalBytes
		if ef.allocatedBytes != nil {
			agg.allocated += *ef.allocatedBytes
		} else {
			agg.allocValid = false
		}
	}

	buckets := make([]ArchiveStatusBucket, 0, len(statusAggs))
	for st, agg := range statusAggs {
		bucket := ArchiveStatusBucket{
			Status:       st,
			RunCount:     len(agg.runs),
			FileCount:    agg.files,
			LogicalBytes: agg.logical,
		}
		if agg.allocValid && (allocSeenAny || agg.files == 0) {
			bucket.AllocatedBytes = int64Ptr(agg.allocated)
		}
		buckets = append(buckets, bucket)
	}
	sort.Slice(buckets, func(i, j int) bool {
		if buckets[i].LogicalBytes != buckets[j].LogicalBytes {
			return buckets[i].LogicalBytes > buckets[j].LogicalBytes
		}
		return buckets[i].Status < buckets[j].Status
	})

	result.ManagedFileCount = int64Ptr(managedFiles)
	result.ManifestFileCount = int64Ptr(manifestFiles)
	result.SegmentFileCount = int64Ptr(segmentFiles)
	result.TempFileCount = int64Ptr(tempFiles)
	result.OtherFileCount = int64Ptr(otherFiles)
	result.SkippedEntryCount = skippedEntries
	result.Truncated = truncated
	result.TotalLogicalBytes = int64Ptr(totalLogical)
	result.TempLogicalBytes = int64Ptr(tempLogical)
	result.ByStatus = buckets

	if managedFiles == 0 {
		result.AllocationSupported = true
		result.TotalAllocatedBytes = int64Ptr(0)
	} else if allocKnownAll && allocSeenAny {
		result.AllocationSupported = true
		result.TotalAllocatedBytes = int64Ptr(totalAllocated)
	} else {
		result.AllocationSupported = allocSeenAny
	}

	switch {
	case truncated:
		result.Status = sqliterepo.StorageStatusPartial
		result.ReasonCode = "archive_entry_limit_reached"
	case symlinkSkipped:
		result.Status = sqliterepo.StorageStatusPartial
		result.ReasonCode = "archive_symlink_skipped"
	case unreadableChild:
		result.Status = sqliterepo.StorageStatusPartial
		result.ReasonCode = "archive_partial_unreadable"
	case sqliteOverlapSkip:
		result.Status = sqliterepo.StorageStatusPartial
		result.ReasonCode = "archive_overlaps_sqlite_files"
	case archiveMetaErr != nil:
		result.Status = sqliterepo.StorageStatusPartial
		result.ReasonCode = "archive_metadata_unavailable"
	default:
		result.Status = sqliterepo.StorageStatusComplete
	}
	return result
}

func assembleStorageDiagnosticsReport(
	scanID string,
	startedAtMS int64,
	completedAtMS int64,
	durationMS int64,
	sqliteDiag sqliterepo.SQLiteStorageDiagnostics,
	archives ArchiveFilesBreakdown,
	scanCtx context.Context,
) StorageDiagnosticsReport {
	warnings := make([]StorageDiagnosticNotice, 0, 6)
	addWarning := func(section, code string) {
		if code == "" {
			return
		}
		for _, existing := range warnings {
			if existing.Section == section && existing.Code == code {
				return
			}
		}
		warnings = append(warnings, StorageDiagnosticNotice{Section: section, Code: code})
	}

	if sqliteDiag.Files.Status != sqliterepo.StorageStatusComplete {
		addWarning("sqlite_files", sqliteDiag.Files.ReasonCode)
	}
	if sqliteDiag.Pages.Status != sqliterepo.StorageStatusComplete {
		addWarning("sqlite_pages", sqliteDiag.Pages.ReasonCode)
	}
	if sqliteDiag.LiveWriteShift {
		addWarning("sqlite_pages", "live_write_snapshot_shift")
	}
	if sqliteDiag.DBStat.Status != sqliterepo.StorageStatusComplete {
		addWarning("dbstat", sqliteDiag.DBStat.ReasonCode)
	}
	if archives.Status != sqliterepo.StorageStatusComplete && archives.Status != "not_found" && archives.Status != "unconfigured" {
		addWarning("archives", archives.ReasonCode)
	}
	if archives.Status == "not_found" && archives.RecordedRunCount != nil && *archives.RecordedRunCount > 0 {
		addWarning("archives", "archive_directory_missing_with_runs")
	}

	// Build explicit non-overlapping totals.
	totals := StorageTotalsSummary{
		SQLiteFilesLogicalBytes:    sqliteDiag.Files.TotalLogicalBytes,
		SQLiteFilesAllocatedBytes:  sqliteDiag.Files.TotalAllocatedBytes,
		ArchiveFilesLogicalBytes:   archives.TotalLogicalBytes,
		ArchiveFilesAllocatedBytes: archives.TotalAllocatedBytes,
	}

	sqliteKnown := sqliteDiag.Files.TotalLogicalBytes != nil
	archivesComplete := archives.Status == sqliterepo.StorageStatusComplete || archives.Status == "not_found"
	archivesKnown := archives.TotalLogicalBytes != nil

	switch {
	case sqliteKnown && archivesKnown && archivesComplete && sqliteDiag.Files.Status == sqliterepo.StorageStatusComplete:
		combined := *sqliteDiag.Files.TotalLogicalBytes + *archives.TotalLogicalBytes
		totals.CombinedLogicalBytes = int64Ptr(combined)
		if sqliteDiag.Files.TotalAllocatedBytes != nil && archives.TotalAllocatedBytes != nil {
			combinedAlloc := *sqliteDiag.Files.TotalAllocatedBytes + *archives.TotalAllocatedBytes
			totals.CombinedAllocatedBytes = int64Ptr(combinedAlloc)
		}
		totals.CoverageScope = "sqlite_and_archives"
		totals.CombinedScopeComplete = true
	case sqliteKnown && archivesKnown:
		combined := *sqliteDiag.Files.TotalLogicalBytes + *archives.TotalLogicalBytes
		totals.CombinedLogicalBytes = int64Ptr(combined)
		totals.CoverageScope = "partial"
		totals.CombinedScopeComplete = false
	case sqliteKnown:
		totals.CoverageScope = "sqlite_only"
		totals.CombinedScopeComplete = false
	default:
		totals.CoverageScope = "unavailable"
		totals.CombinedScopeComplete = false
	}

	overallStatus := sqliterepo.StorageStatusComplete
	overallReason := ""

	switch {
	case errors.Is(context.Cause(scanCtx), errStorageDiagPreemptedByMaint):
		overallStatus = sqliterepo.StorageStatusCancelled
		overallReason = "preempted_by_maintenance"
	case errors.Is(context.Cause(scanCtx), errStorageDiagUserCancelled) || errors.Is(scanCtx.Err(), context.Canceled):
		overallStatus = sqliterepo.StorageStatusCancelled
		overallReason = "user_cancelled"
	case errors.Is(scanCtx.Err(), context.DeadlineExceeded) || sqliteDiag.DBStat.Status == sqliterepo.StorageStatusTimeout || archives.Status == sqliterepo.StorageStatusTimeout:
		overallStatus = sqliterepo.StorageStatusTimeout
		overallReason = "scan_timeout"
	case sqliteDiag.Files.Status == sqliterepo.StorageStatusUnavailable && sqliteDiag.Pages.Status == sqliterepo.StorageStatusUnavailable:
		overallStatus = sqliterepo.StorageStatusUnavailable
		overallReason = sqliteDiag.Files.ReasonCode
	case sqliteDiag.Files.Status != sqliterepo.StorageStatusComplete ||
		sqliteDiag.Pages.Status != sqliterepo.StorageStatusComplete ||
		sqliteDiag.DBStat.Status != sqliterepo.StorageStatusComplete ||
		(archives.Status != sqliterepo.StorageStatusComplete && archives.Status != "not_found" && archives.Status != "unconfigured"):
		overallStatus = sqliterepo.StorageStatusPartial
	}

	var scannedArchiveFiles *int
	if archives.ManagedFileCount != nil {
		scannedArchiveFiles = intPtr(int(*archives.ManagedFileCount))
	}

	return StorageDiagnosticsReport{
		ScanID:        scanID,
		Status:        overallStatus,
		Source:        StorageDiagnosticsSourceLive,
		ReasonCode:    overallReason,
		StartedAtMS:   startedAtMS,
		CompletedAtMS: completedAtMS,
		DurationMS:    durationMS,
		Scope: StorageScanScope{
			SQLiteFilesInspected: sqliteDiag.Files.Status != sqliterepo.StorageStatusUnavailable,
			SQLitePagesInspected: sqliteDiag.Pages.Status == sqliterepo.StorageStatusComplete,
			DBStatInspected:      sqliteDiag.DBStat.Available,
			ArchivesInspected:    archives.Status == sqliterepo.StorageStatusComplete || archives.Status == sqliterepo.StorageStatusPartial || archives.Status == "not_found",
			ScannedObjects:       sqliteDiag.DBStat.ScannedObjectCount,
			TotalObjects:         sqliteDiag.DBStat.TotalObjectCount,
			ScannedArchiveFiles:  scannedArchiveFiles,
		},
		Warnings:    warnings,
		SQLiteFiles: sqliteDiag.Files,
		SQLitePages: sqliteDiag.Pages,
		DBStat:      sqliteDiag.DBStat,
		Archives:    archives,
		Totals:      totals,
	}
}

func archiveStatusFromContext(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return sqliterepo.StorageStatusTimeout
	}
	if errors.Is(err, context.Canceled) {
		return sqliterepo.StorageStatusCancelled
	}
	return sqliterepo.StorageStatusFailed
}

func archiveReasonFromContext(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "scan_timeout"
	}
	if errors.Is(err, context.Canceled) {
		return "scan_cancelled"
	}
	return "archive_scan_failed"
}

func newStorageScanID() string {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "scan-" + hex.EncodeToString([]byte(time.Now().UTC().Format("150405.000")))
	}
	return "scan-" + hex.EncodeToString(buf[:])
}

func cloneStorageDiagnosticsReport(in StorageDiagnosticsReport) StorageDiagnosticsReport {
	out := in
	if len(in.Warnings) > 0 {
		out.Warnings = append([]StorageDiagnosticNotice(nil), in.Warnings...)
	}
	if len(in.DBStat.ByKind) > 0 {
		out.DBStat.ByKind = append([]sqliterepo.DBStatKindSummary(nil), in.DBStat.ByKind...)
	}
	if len(in.DBStat.Categories) > 0 {
		out.DBStat.Categories = append([]sqliterepo.DBStatCategorySummary(nil), in.DBStat.Categories...)
	}
	if len(in.DBStat.Objects) > 0 {
		out.DBStat.Objects = append([]sqliterepo.DBStatObject(nil), in.DBStat.Objects...)
	}
	if len(in.Archives.ByStatus) > 0 {
		out.Archives.ByStatus = append([]ArchiveStatusBucket(nil), in.Archives.ByStatus...)
	}
	if in.DBStat.DataSplit != nil {
		s := *in.DBStat.DataSplit
		out.DBStat.DataSplit = &s
	}
	return out
}

// Keep unused reference guard for usagearchive constants if needed.
var _ = usagearchive.StatusArchiving
