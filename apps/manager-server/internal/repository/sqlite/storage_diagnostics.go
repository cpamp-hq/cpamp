package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const (
	StorageStatusComplete    = "complete"
	StorageStatusPartial     = "partial"
	StorageStatusUnavailable = "unavailable"
	StorageStatusTimeout     = "timeout"
	StorageStatusCancelled   = "cancelled"
	StorageStatusFailed      = "failed"

	DefaultDBStatMaxObjects = 2000
)

// FileSizeMetric separates logical file length from physical disk allocation.
// LogicalBytes is nil when the file cannot be inspected (e.g. in-memory DB or
// unreadable/non-regular file), and 0 only for an absent or genuine 0-byte file.
// AllocatedBytes is nil whenever the platform cannot reliably report physical
// disk allocation; it never falls back to LogicalBytes.
type FileSizeMetric struct {
	Present        bool   `json:"present"`
	LogicalBytes   *int64 `json:"logical_bytes"`
	AllocatedBytes *int64 `json:"allocated_bytes,omitempty"`
	Status         string `json:"status"` // "ok" | "missing" | "unavailable" | "in_memory"
}

// SQLiteFilesBreakdown summarizes the SQLite main DB, WAL, and SHM files on disk.
// Physical paths are intentionally omitted from the serialized payload.
type SQLiteFilesBreakdown struct {
	Status              string         `json:"status"` // "complete" | "partial" | "unavailable"
	AllocationSupported bool           `json:"allocation_supported"`
	MainDB              FileSizeMetric `json:"main_db"`
	WAL                 FileSizeMetric `json:"wal"`
	SHM                 FileSizeMetric `json:"shm"`
	TotalLogicalBytes   *int64         `json:"total_logical_bytes"`
	TotalAllocatedBytes *int64         `json:"total_allocated_bytes,omitempty"`
	ReasonCode          string         `json:"reason_code,omitempty"`
}

// SQLitePagesBreakdown reports WAL-visible SQLite logical page accounting.
// Note: Under WAL mode, page_count and dbstat reflect the logical database state
// visible to readers (which may include committed WAL frames not yet checkpointed
// into the main DB file). ReusableFreeBytes is already included in LogicalPageBytes
// and must never be added on top of file sizes or promised as guaranteed shrink.
type SQLitePagesBreakdown struct {
	Status                string `json:"status"` // "complete" | "unavailable"
	PageSize              *int64 `json:"page_size"`
	PageCount             *int64 `json:"page_count"`
	FreelistCount         *int64 `json:"freelist_count"`
	LogicalPageBytes      *int64 `json:"logical_page_bytes"`
	UsedPages             *int64 `json:"used_pages"`
	UsedPageBytes         *int64 `json:"used_page_bytes"`
	ReusableFreeBytes     *int64 `json:"reusable_free_bytes"`
	UnattributedPageBytes *int64 `json:"unattributed_page_bytes,omitempty"`
	ReasonCode            string `json:"reason_code,omitempty"`
}

// DBStatObject holds dbstat page and payload accounting for one B-tree object.
type DBStatObject struct {
	Name            string `json:"name"`
	Kind            string `json:"kind"`        // table | index | auto_index | fts_shadow | system_table
	OwnerTable      string `json:"owner_table"` // owning table or FTS virtual table
	Category        string `json:"category"`    // business category
	DataRole        string `json:"data_role"`   // raw | derived | operational
	PageCount       int64  `json:"page_count"`
	TotalBytes      int64  `json:"total_bytes"`
	PayloadBytes    int64  `json:"payload_bytes"`
	UnusedBytes     int64  `json:"unused_bytes"`
	MaxPayloadBytes int64  `json:"max_payload_bytes,omitempty"`
}

// DBStatKindSummary aggregates dbstat bytes by structural SQLite object kind.
type DBStatKindSummary struct {
	Kind         string `json:"kind"`
	ObjectCount  int    `json:"object_count"`
	PageCount    int64  `json:"page_count"`
	TotalBytes   int64  `json:"total_bytes"`
	PayloadBytes int64  `json:"payload_bytes"`
	UnusedBytes  int64  `json:"unused_bytes"`
}

// DBStatCategorySummary aggregates dbstat bytes by business category.
type DBStatCategorySummary struct {
	Category                 string   `json:"category"`
	DataRole                 string   `json:"data_role"`
	ObjectCount              int      `json:"object_count"`
	PageCount                int64    `json:"page_count"`
	TotalBytes               int64    `json:"total_bytes"`
	TableBytes               int64    `json:"table_bytes"`
	IndexBytes               int64    `json:"index_bytes"`
	AutoIndexBytes           int64    `json:"auto_index_bytes"`
	FTSBytes                 int64    `json:"fts_bytes"`
	PayloadBytes             int64    `json:"payload_bytes"`
	UnusedBytes              int64    `json:"unused_bytes"`
	ShareOfAttributedPercent *float64 `json:"share_of_attributed_percent,omitempty"`
}

// DBStatDataSplit separates raw usage events from derived data and other
// operational/metadata tables within dbstat.AttributedBytes.
type DBStatDataSplit struct {
	RawEventsBytes        int64 `json:"raw_events_bytes"`
	DerivedDataBytes      int64 `json:"derived_data_bytes"`
	OtherOperationalBytes int64 `json:"other_operational_bytes"`
	AttributedTotalBytes  int64 `json:"attributed_total_bytes"`
}

// DBStatBreakdown contains read-only table, index, FTS, and category attribution.
type DBStatBreakdown struct {
	Status             string                  `json:"status"` // "complete" | "partial" | "unavailable" | "timeout" | "cancelled" | "failed"
	Available          bool                    `json:"available"`
	SnapshotConsistent bool                    `json:"snapshot_consistent"`
	ReasonCode         string                  `json:"reason_code,omitempty"`
	TotalObjectCount   *int                    `json:"total_object_count,omitempty"`
	ScannedObjectCount *int                    `json:"scanned_object_count,omitempty"`
	SkippedObjectCount int                     `json:"skipped_object_count"`
	Truncated          bool                    `json:"truncated"`
	AttributedPages    int64                   `json:"attributed_pages"`
	AttributedBytes    int64                   `json:"attributed_bytes"`
	PayloadBytes       int64                   `json:"payload_bytes"`
	UnusedBytes        int64                   `json:"unused_bytes"`
	DataSplit          *DBStatDataSplit        `json:"data_split,omitempty"`
	ByKind             []DBStatKindSummary     `json:"by_kind"`
	Categories         []DBStatCategorySummary `json:"categories"`
	Objects            []DBStatObject          `json:"objects"`
}

// DBStatInspectOptions bounds read-only dbstat inspection.
type DBStatInspectOptions struct {
	MaxObjects             int
	ForceDBStatUnavailable bool
	// PerObjectHook is an optional test hook invoked before each object's dbstat query.
	PerObjectHook func(ctx context.Context, objectName string) error
}

// SQLiteStorageDiagnostics combines file-level, page-level, and dbstat-level metrics.
type SQLiteStorageDiagnostics struct {
	DBPath         string               `json:"-"`
	Files          SQLiteFilesBreakdown `json:"sqlite_files"`
	Pages          SQLitePagesBreakdown `json:"sqlite_pages"`
	DBStat         DBStatBreakdown      `json:"dbstat"`
	LiveWriteShift bool                 `json:"-"`
}

func int64Ptr(v int64) *int64 {
	return &v
}

func intPtr(v int) *int {
	return &v
}

// ReadSQLiteFilesBreakdown inspects main DB, WAL, and SHM files with os.Lstat
// without following symlinks and without returning filesystem paths.
func ReadSQLiteFilesBreakdown(dbPath string) SQLiteFilesBreakdown {
	trimmed := strings.TrimSpace(dbPath)
	if trimmed == "" || trimmed == ":memory:" {
		return SQLiteFilesBreakdown{
			Status:              StorageStatusUnavailable,
			AllocationSupported: false,
			MainDB:              FileSizeMetric{Present: false, Status: "in_memory"},
			WAL:                 FileSizeMetric{Present: false, Status: "in_memory"},
			SHM:                 FileSizeMetric{Present: false, Status: "in_memory"},
			ReasonCode:          "in_memory_database",
		}
	}

	mainMetric, mainAllocOK := statRegularFileMetric(trimmed, true)
	walMetric, walAllocOK := statRegularFileMetric(trimmed+"-wal", false)
	shmMetric, shmAllocOK := statRegularFileMetric(trimmed+"-shm", false)

	breakdown := SQLiteFilesBreakdown{
		MainDB: mainMetric,
		WAL:    walMetric,
		SHM:    shmMetric,
	}

	if mainMetric.LogicalBytes == nil {
		breakdown.Status = StorageStatusUnavailable
		breakdown.ReasonCode = "main_db_stat_unavailable"
		return breakdown
	}

	partial := false
	totalLogical := *mainMetric.LogicalBytes
	for _, sidecar := range []FileSizeMetric{walMetric, shmMetric} {
		if sidecar.LogicalBytes == nil {
			partial = true
			continue
		}
		totalLogical += *sidecar.LogicalBytes
	}
	breakdown.TotalLogicalBytes = int64Ptr(totalLogical)

	allPresentHaveAlloc := mainAllocOK && walAllocOK && shmAllocOK
	anyPresent := mainMetric.Present || walMetric.Present || shmMetric.Present
	if anyPresent && allPresentHaveAlloc {
		var totalAllocated int64
		for _, m := range []FileSizeMetric{mainMetric, walMetric, shmMetric} {
			if m.AllocatedBytes != nil {
				totalAllocated += *m.AllocatedBytes
			}
		}
		breakdown.AllocationSupported = true
		breakdown.TotalAllocatedBytes = int64Ptr(totalAllocated)
	} else {
		breakdown.AllocationSupported = mainAllocOK
	}

	if partial {
		breakdown.Status = StorageStatusPartial
		breakdown.ReasonCode = "sidecar_stat_unavailable"
	} else {
		breakdown.Status = StorageStatusComplete
	}
	return breakdown
}

func statRegularFileMetric(path string, required bool) (FileSizeMetric, bool) {
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			if required {
				return FileSizeMetric{Present: false, Status: "missing"}, false
			}
			return FileSizeMetric{
				Present:        false,
				LogicalBytes:   int64Ptr(0),
				AllocatedBytes: int64Ptr(0),
				Status:         "missing",
			}, true
		}
		return FileSizeMetric{Present: false, Status: "unavailable"}, false
	}
	if !info.Mode().IsRegular() {
		return FileSizeMetric{Present: false, Status: "unavailable"}, false
	}
	size := info.Size()
	if size < 0 {
		return FileSizeMetric{Present: true, Status: "unavailable"}, false
	}
	metric := FileSizeMetric{
		Present:      true,
		LogicalBytes: int64Ptr(size),
		Status:       "ok",
	}
	if allocated, ok := FileAllocatedBytes(path, info); ok && allocated != nil {
		metric.AllocatedBytes = allocated
		return metric, true
	}
	return metric, false
}

func readOnlyStorageDiagnosticsDSN(dbPath string) string {
	uriPath := filepath.ToSlash(filepath.Clean(dbPath))
	if !strings.HasPrefix(uriPath, "/") {
		uriPath = "/" + uriPath
	}
	query := url.Values{}
	query.Add("mode", "ro")
	query.Add("_pragma", "busy_timeout(1500)")
	query.Add("_pragma", "query_only(1)")
	return (&url.URL{
		Scheme:   "file",
		Path:     uriPath,
		RawQuery: query.Encode(),
	}).String()
}

// readSQLitePagesSnapshot reads page_size, page_count, freelist_count, and
// data_version inside one single short deferred read snapshot (immediately
// rolled back) so all page numbers belong to the same instant and never pin WAL.
func readSQLitePagesSnapshot(ctx context.Context, conn *sql.Conn) (SQLitePagesBreakdown, int64, bool) {
	if conn == nil {
		return SQLitePagesBreakdown{
			Status:     StorageStatusUnavailable,
			ReasonCode: "db_connection_unavailable",
		}, 0, false
	}

	inTx := false
	if _, err := conn.ExecContext(ctx, `begin deferred`); err == nil {
		inTx = true
		defer func() {
			if inTx {
				_, _ = conn.ExecContext(context.Background(), `rollback`)
			}
		}()
	}

	var pageSize, pageCount, freelistCount, dataVersion int64
	if err := conn.QueryRowContext(ctx, `pragma page_size`).Scan(&pageSize); err != nil {
		return SQLitePagesBreakdown{
			Status:     StorageStatusUnavailable,
			ReasonCode: "pragma_read_failed",
		}, 0, false
	}
	if err := conn.QueryRowContext(ctx, `pragma page_count`).Scan(&pageCount); err != nil {
		return SQLitePagesBreakdown{
			Status:     StorageStatusUnavailable,
			ReasonCode: "pragma_read_failed",
		}, 0, false
	}
	if err := conn.QueryRowContext(ctx, `pragma freelist_count`).Scan(&freelistCount); err != nil {
		return SQLitePagesBreakdown{
			Status:     StorageStatusUnavailable,
			ReasonCode: "pragma_read_failed",
		}, 0, false
	}
	hasDataVersion := conn.QueryRowContext(ctx, `pragma data_version`).Scan(&dataVersion) == nil

	if inTx {
		_, _ = conn.ExecContext(context.Background(), `rollback`)
		inTx = false
	}

	if pageSize < 0 || pageCount < 0 || freelistCount < 0 || freelistCount > pageCount {
		return SQLitePagesBreakdown{
			Status:     StorageStatusUnavailable,
			ReasonCode: "pragma_values_invalid",
		}, 0, false
	}

	usedPages := pageCount - freelistCount
	logicalBytes := pageCount * pageSize
	usedBytes := usedPages * pageSize
	freeBytes := freelistCount * pageSize

	return SQLitePagesBreakdown{
		Status:            StorageStatusComplete,
		PageSize:          int64Ptr(pageSize),
		PageCount:         int64Ptr(pageCount),
		FreelistCount:     int64Ptr(freelistCount),
		LogicalPageBytes:  int64Ptr(logicalBytes),
		UsedPages:         int64Ptr(usedPages),
		UsedPageBytes:     int64Ptr(usedBytes),
		ReusableFreeBytes: int64Ptr(freeBytes),
	}, dataVersion, hasDataVersion
}

// InspectSQLiteStorage performs a bounded, interruptible, strictly read-only
// storage inspection of SQLite files, WAL-visible logical pages, and dbstat.
//
// For on-disk databases it opens a dedicated mode=ro + query_only=1 connection
// so scans never starve the main connection pool, and issues one standalone
// autocommit dbstat('main') query per object (no long-held transaction across
// objects, allowing WAL checkpoints between objects and per-page sqlite3_interrupt
// cancellation via modernc.org/sqlite).
func InspectSQLiteStorage(ctx context.Context, db *sql.DB, opts DBStatInspectOptions) (SQLiteStorageDiagnostics, error) {
	if db == nil {
		return SQLiteStorageDiagnostics{}, errors.New("sqlite db is nil")
	}
	if err := ctx.Err(); err != nil {
		return SQLiteStorageDiagnostics{}, err
	}

	dbPath, err := readMainDatabasePath(ctx, db)
	if err != nil {
		return SQLiteStorageDiagnostics{}, fmt.Errorf("resolve main database path: %w", err)
	}

	files := ReadSQLiteFilesBreakdown(dbPath)

	scanDB := db
	if dbPath != "" {
		roDB, openErr := sql.Open("sqlite", readOnlyStorageDiagnosticsDSN(dbPath))
		if openErr != nil {
			return SQLiteStorageDiagnostics{
				DBPath: dbPath,
				Files:  files,
				Pages: SQLitePagesBreakdown{
					Status:     StorageStatusUnavailable,
					ReasonCode: "readonly_connection_open_failed",
				},
				DBStat: DBStatBreakdown{
					Status:     StorageStatusUnavailable,
					Available:  false,
					ReasonCode: "readonly_connection_open_failed",
					ByKind:     []DBStatKindSummary{},
					Categories: []DBStatCategorySummary{},
					Objects:    []DBStatObject{},
				},
			}, nil
		}
		roDB.SetMaxOpenConns(1)
		roDB.SetMaxIdleConns(1)
		defer func() { _ = roDB.Close() }()
		scanDB = roDB
	}

	// Pin a single connection for the duration of the scan so PRAGMA data_version
	// accurately witnesses any external commits occurring during per-object scans.
	conn, connErr := scanDB.Conn(ctx)
	if connErr != nil {
		return SQLiteStorageDiagnostics{
			DBPath: dbPath,
			Files:  files,
			Pages: SQLitePagesBreakdown{
				Status:     StorageStatusUnavailable,
				ReasonCode: "readonly_connection_open_failed",
			},
			DBStat: DBStatBreakdown{
				Status:     StorageStatusUnavailable,
				Available:  false,
				ReasonCode: "readonly_connection_open_failed",
				ByKind:     []DBStatKindSummary{},
				Categories: []DBStatCategorySummary{},
				Objects:    []DBStatObject{},
			},
		}, nil
	}
	defer func() { _ = conn.Close() }()

	pages, preDataVersion, hasDataVersion := readSQLitePagesSnapshot(ctx, conn)

	dbstatBreakdown := inspectDBStatObjects(ctx, conn, opts)

	snapshotConsistent := false
	if hasDataVersion && dbstatBreakdown.Available {
		var postDataVersion int64
		if conn.QueryRowContext(ctx, `pragma data_version`).Scan(&postDataVersion) == nil {
			snapshotConsistent = (postDataVersion == preDataVersion)
		}
	}
	dbstatBreakdown.SnapshotConsistent = snapshotConsistent

	liveWriteShift := hasDataVersion && dbstatBreakdown.Available && !snapshotConsistent
	if dbstatBreakdown.Status == StorageStatusComplete && snapshotConsistent && pages.UsedPageBytes != nil {
		diff := *pages.UsedPageBytes - dbstatBreakdown.AttributedBytes
		if diff >= 0 {
			pages.UnattributedPageBytes = int64Ptr(diff)
		} else {
			liveWriteShift = true
		}
	}

	return SQLiteStorageDiagnostics{
		DBPath:         dbPath,
		Files:          files,
		Pages:          pages,
		DBStat:         dbstatBreakdown,
		LiveWriteShift: liveWriteShift,
	}, nil
}

type schemaObjectTarget struct {
	objectType string
	name       string
	tblName    string
	createSQL  string
}

func inspectDBStatObjects(ctx context.Context, conn *sql.Conn, opts DBStatInspectOptions) DBStatBreakdown {
	empty := DBStatBreakdown{
		ByKind:     []DBStatKindSummary{},
		Categories: []DBStatCategorySummary{},
		Objects:    []DBStatObject{},
	}

	if err := ctx.Err(); err != nil {
		return dbstatWithContextError(empty, err)
	}

	if opts.ForceDBStatUnavailable {
		empty.Status = StorageStatusUnavailable
		empty.Available = false
		empty.ReasonCode = "dbstat_not_compiled"
		return empty
	}

	var moduleFound int
	if err := conn.QueryRowContext(ctx, `select count(*) from pragma_module_list where name = 'dbstat'`).Scan(&moduleFound); err != nil {
		if ctx.Err() != nil {
			return dbstatWithContextError(empty, ctx.Err())
		}
		// Fallback probe if pragma_module_list is unavailable on an unusual build.
		var probeName string
		if probeErr := conn.QueryRowContext(ctx, `select name from dbstat('main') limit 1`).Scan(&probeName); probeErr != nil {
			if ctx.Err() != nil {
				return dbstatWithContextError(empty, ctx.Err())
			}
			empty.Status = StorageStatusUnavailable
			empty.Available = false
			empty.ReasonCode = "dbstat_not_compiled"
			return empty
		}
		moduleFound = 1
	}
	if moduleFound == 0 {
		empty.Status = StorageStatusUnavailable
		empty.Available = false
		empty.ReasonCode = "dbstat_not_compiled"
		return empty
	}

	targets, ftsVirtualTables, err := listSchemaStorageTargets(ctx, conn)
	if err != nil {
		if ctx.Err() != nil {
			return dbstatWithContextError(empty, ctx.Err())
		}
		empty.Status = StorageStatusFailed
		empty.Available = true
		empty.ReasonCode = "schema_enumeration_failed"
		return empty
	}

	maxObjects := opts.MaxObjects
	if maxObjects <= 0 {
		maxObjects = DefaultDBStatMaxObjects
	}

	totalCount := len(targets)
	truncated := false
	scanTargets := targets
	if len(scanTargets) > maxObjects {
		scanTargets = scanTargets[:maxObjects]
		truncated = true
	}

	objects := make([]DBStatObject, 0, len(scanTargets))
	kindMap := make(map[string]*DBStatKindSummary, 6)
	catMap := make(map[string]*DBStatCategorySummary, 10)
	var (
		attributedPages int64
		attributedBytes int64
		payloadBytes    int64
		unusedBytes     int64
		scannedCount    int
		skippedCount    int
		split           DBStatDataSplit
	)

	for _, target := range scanTargets {
		if err := ctx.Err(); err != nil {
			partial := finalizeDBStatBreakdown(
				dbstatStatusFromContext(err),
				dbstatReasonFromContext(err),
				totalCount,
				scannedCount,
				skippedCount,
				truncated,
				attributedPages,
				attributedBytes,
				payloadBytes,
				unusedBytes,
				split,
				kindMap,
				catMap,
				objects,
			)
			return partial
		}

		if opts.PerObjectHook != nil {
			if hookErr := opts.PerObjectHook(ctx, target.name); hookErr != nil {
				ctxErr := ctx.Err()
				if ctxErr == nil {
					ctxErr = hookErr
				}
				return finalizeDBStatBreakdown(
					dbstatStatusFromContext(ctxErr),
					dbstatReasonFromContext(ctxErr),
					totalCount,
					scannedCount,
					skippedCount,
					truncated,
					attributedPages,
					attributedBytes,
					payloadBytes,
					unusedBytes,
					split,
					kindMap,
					catMap,
					objects,
				)
			}
		}

		var objPages, objBytes, objPayload, objUnused, objMaxPayload int64
		queryErr := conn.QueryRowContext(ctx, `
			select
				count(*),
				coalesce(sum(pgsize), 0),
				coalesce(sum(payload), 0),
				coalesce(sum(unused), 0),
				coalesce(max(mx_payload), 0)
			from dbstat('main')
			where name = ?
		`, target.name).Scan(&objPages, &objBytes, &objPayload, &objUnused, &objMaxPayload)
		if queryErr != nil {
			if ctx.Err() != nil {
				return finalizeDBStatBreakdown(
					dbstatStatusFromContext(ctx.Err()),
					dbstatReasonFromContext(ctx.Err()),
					totalCount,
					scannedCount,
					skippedCount,
					truncated,
					attributedPages,
					attributedBytes,
					payloadBytes,
					unusedBytes,
					split,
					kindMap,
					catMap,
					objects,
				)
			}
			skippedCount++
			continue
		}

		scannedCount++
		if objPages == 0 && objBytes == 0 {
			continue
		}

		kind, ownerTable, category := ClassifyStorageObject(
			target.objectType,
			target.name,
			target.tblName,
			ftsVirtualTables,
		)
		dataRole := StorageCategoryDataRole(category)

		obj := DBStatObject{
			Name:            target.name,
			Kind:            kind,
			OwnerTable:      ownerTable,
			Category:        category,
			DataRole:        dataRole,
			PageCount:       objPages,
			TotalBytes:      objBytes,
			PayloadBytes:    objPayload,
			UnusedBytes:     objUnused,
			MaxPayloadBytes: objMaxPayload,
		}
		objects = append(objects, obj)

		attributedPages += objPages
		attributedBytes += objBytes
		payloadBytes += objPayload
		unusedBytes += objUnused

		switch dataRole {
		case StorageDataRoleRaw:
			split.RawEventsBytes += objBytes
		case StorageDataRoleDerived:
			split.DerivedDataBytes += objBytes
		default:
			split.OtherOperationalBytes += objBytes
		}
		split.AttributedTotalBytes += objBytes

		ks, ok := kindMap[kind]
		if !ok {
			ks = &DBStatKindSummary{Kind: kind}
			kindMap[kind] = ks
		}
		ks.ObjectCount++
		ks.PageCount += objPages
		ks.TotalBytes += objBytes
		ks.PayloadBytes += objPayload
		ks.UnusedBytes += objUnused

		cs, ok := catMap[category]
		if !ok {
			cs = &DBStatCategorySummary{
				Category: category,
				DataRole: dataRole,
			}
			catMap[category] = cs
		}
		cs.ObjectCount++
		cs.PageCount += objPages
		cs.TotalBytes += objBytes
		cs.PayloadBytes += objPayload
		cs.UnusedBytes += objUnused
		switch kind {
		case StorageObjectKindTable, StorageObjectKindSystemTable:
			cs.TableBytes += objBytes
		case StorageObjectKindIndex:
			cs.IndexBytes += objBytes
		case StorageObjectKindAutoIndex:
			cs.AutoIndexBytes += objBytes
		case StorageObjectKindFTSShadow:
			cs.FTSBytes += objBytes
		}
	}

	status := StorageStatusComplete
	reasonCode := ""
	if truncated {
		status = StorageStatusPartial
		reasonCode = "object_limit_reached"
	} else if skippedCount > 0 {
		status = StorageStatusPartial
		reasonCode = "partial_object_scan_error"
	}

	return finalizeDBStatBreakdown(
		status,
		reasonCode,
		totalCount,
		scannedCount,
		skippedCount,
		truncated,
		attributedPages,
		attributedBytes,
		payloadBytes,
		unusedBytes,
		split,
		kindMap,
		catMap,
		objects,
	)
}

func listSchemaStorageTargets(ctx context.Context, conn *sql.Conn) ([]schemaObjectTarget, map[string]struct{}, error) {
	rows, err := conn.QueryContext(ctx, `
		select type, name, tbl_name, coalesce(sql, ''), coalesce(rootpage, 0)
		from sqlite_master
		where type in ('table', 'index')
		order by name asc
	`)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = rows.Close() }()

	ftsVirtualTables := make(map[string]struct{})
	targets := make([]schemaObjectTarget, 0, 128)
	// Always include sqlite_schema (rootpage 1) once.
	targets = append(targets, schemaObjectTarget{
		objectType: "table",
		name:       "sqlite_schema",
		tblName:    "sqlite_schema",
	})
	seenNames := map[string]struct{}{
		"sqlite_schema": {},
	}

	for rows.Next() {
		var objType, name, tblName, createSQL string
		var rootpage int64
		if scanErr := rows.Scan(&objType, &name, &tblName, &createSQL, &rootpage); scanErr != nil {
			return nil, nil, scanErr
		}
		if objType == "table" && IsFTSVirtualTableSQL(createSQL) {
			ftsVirtualTables[strings.ToLower(strings.TrimSpace(name))] = struct{}{}
			continue
		}
		if rootpage <= 0 {
			continue
		}
		if _, dup := seenNames[name]; dup {
			continue
		}
		seenNames[name] = struct{}{}
		targets = append(targets, schemaObjectTarget{
			objectType: objType,
			name:       name,
			tblName:    tblName,
			createSQL:  createSQL,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	return targets, ftsVirtualTables, nil
}

func finalizeDBStatBreakdown(
	status string,
	reasonCode string,
	totalCount int,
	scannedCount int,
	skippedCount int,
	truncated bool,
	attributedPages int64,
	attributedBytes int64,
	payloadBytes int64,
	unusedBytes int64,
	split DBStatDataSplit,
	kindMap map[string]*DBStatKindSummary,
	catMap map[string]*DBStatCategorySummary,
	objects []DBStatObject,
) DBStatBreakdown {
	sort.Slice(objects, func(i, j int) bool {
		if objects[i].TotalBytes != objects[j].TotalBytes {
			return objects[i].TotalBytes > objects[j].TotalBytes
		}
		return objects[i].Name < objects[j].Name
	})

	byKind := make([]DBStatKindSummary, 0, len(kindMap))
	for _, ks := range kindMap {
		byKind = append(byKind, *ks)
	}
	sort.Slice(byKind, func(i, j int) bool {
		if byKind[i].TotalBytes != byKind[j].TotalBytes {
			return byKind[i].TotalBytes > byKind[j].TotalBytes
		}
		return byKind[i].Kind < byKind[j].Kind
	})

	categories := make([]DBStatCategorySummary, 0, len(catMap))
	for _, cs := range catMap {
		entry := *cs
		if attributedBytes > 0 {
			pct := float64(entry.TotalBytes) * 100.0 / float64(attributedBytes)
			entry.ShareOfAttributedPercent = &pct
		}
		categories = append(categories, entry)
	}
	sort.Slice(categories, func(i, j int) bool {
		if categories[i].TotalBytes != categories[j].TotalBytes {
			return categories[i].TotalBytes > categories[j].TotalBytes
		}
		return categories[i].Category < categories[j].Category
	})

	var splitPtr *DBStatDataSplit
	if attributedBytes > 0 || scannedCount > 0 {
		s := split
		splitPtr = &s
	}

	return DBStatBreakdown{
		Status:             status,
		Available:          true,
		ReasonCode:         reasonCode,
		TotalObjectCount:   intPtr(totalCount),
		ScannedObjectCount: intPtr(scannedCount),
		SkippedObjectCount: skippedCount,
		Truncated:          truncated,
		AttributedPages:    attributedPages,
		AttributedBytes:    attributedBytes,
		PayloadBytes:       payloadBytes,
		UnusedBytes:        unusedBytes,
		DataSplit:          splitPtr,
		ByKind:             byKind,
		Categories:         categories,
		Objects:            objects,
	}
}

func dbstatStatusFromContext(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return StorageStatusTimeout
	}
	if errors.Is(err, context.Canceled) {
		return StorageStatusCancelled
	}
	return StorageStatusFailed
}

func dbstatReasonFromContext(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "scan_timeout"
	}
	if errors.Is(err, context.Canceled) {
		return "scan_cancelled"
	}
	return "dbstat_query_failed"
}

func dbstatWithContextError(base DBStatBreakdown, err error) DBStatBreakdown {
	base.Status = dbstatStatusFromContext(err)
	base.ReasonCode = dbstatReasonFromContext(err)
	return base
}
