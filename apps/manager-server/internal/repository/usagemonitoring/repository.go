package usagemonitoring

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/usageevent"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/usageprojection"
	sqliteutil "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/sqliteutil"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/usageidentity"
)

const (
	StatsRollupName      = "stats_v1"
	MetadataRollupName   = "metadata_v1"
	ProjectionRollupName = "projection_v1"
	SchemaVersion        = 1
	defaultBatchLimit    = 1000
)

var ErrUnsupportedSchema = errors.New("unsupported usage monitoring rollup schema")

type Repository interface {
	CatchUpProjection(ctx context.Context, limit int, nowMS int64) (CatchUpResult, error)
	CatchUpStats(ctx context.Context, limit int, nowMS int64) (CatchUpResult, error)
	CatchUpMetadata(ctx context.Context, limit int, nowMS int64) (CatchUpResult, error)
	CatchUpCodexLegacyIdentityEvidence(ctx context.Context, limit int, nowMS int64) (CatchUpResult, error)
	RecordFailure(ctx context.Context, rollupName string, rollupErr error, nowMS int64) error
	State(ctx context.Context, rollupName string) (State, error)
	LoadAggregate(ctx context.Context, filter AnalyticsFilter) (Aggregate, State, bool, error)
	LoadModelStats(ctx context.Context, filter AnalyticsFilter) ([]ModelStat, State, bool, error)
	LoadModelStatsForPricing(ctx context.Context, filter AnalyticsFilter) ([]ModelStat, State, bool, error)
	LoadAccountStats(ctx context.Context, filter AnalyticsFilter) ([]AccountModelStat, State, bool, error)
	LoadAccountStatsForPricing(ctx context.Context, filter AnalyticsFilter) ([]AccountModelStat, State, bool, error)
	LoadAccountWindowStats(ctx context.Context, windows []AccountWindowUsageQuery) ([]AccountWindowModelStat, State, bool, error)
	LoadAPIKeyStats(ctx context.Context, filter AnalyticsFilter) ([]APIKeyModelStat, State, bool, error)
	LoadAPIKeyStatsForPricing(ctx context.Context, filter AnalyticsFilter) ([]APIKeyModelStat, State, bool, error)
	LoadFilterOptions(ctx context.Context, filter AnalyticsFilter) (FilterOptionValues, State, bool, error)
	LoadFilterSelectors(ctx context.Context, filter AnalyticsFilter) (FilterSelectorValues, State, bool, error)
	LoadEventsCount(ctx context.Context, filter AnalyticsFilter) (int64, State, bool, error)
	LoadEventsPage(ctx context.Context, filter AnalyticsFilter, beforeMS, beforeID int64, limit int) (EventsPage, State, bool, error)
	LoadHeaderSnapshots(ctx context.Context, sinceMS int64, limit int) ([]HeaderSnapshot, State, bool, error)
}

type State struct {
	RollupName          string
	SchemaVersion       int
	StructureRevision   string
	Status              string
	BackfillLastEventID int64
	CoverageEventID     int64
	TargetEventID       int64
	ProcessedEvents     int64
	LastRunStartedAtMS  sql.NullInt64
	UpdatedAtMS         int64
	FinishedAtMS        sql.NullInt64
	LastError           string
}

type CatchUpResult struct {
	Processed       int
	LastEventID     int64
	CoverageEventID int64
	TargetEventID   int64
	Pending         bool
	Rebuilt         bool
	ContinueSoon    bool
}

type repository struct {
	db          *sql.DB
	catchUpGate chan struct{}
}

func New(db *sql.DB) Repository {
	return &repository{db: db, catchUpGate: make(chan struct{}, 1)}
}

func (r *repository) CatchUpProjection(ctx context.Context, limit int, nowMS int64) (CatchUpResult, error) {
	return r.catchUp(ctx, ProjectionRollupName, limit, nowMS, func(ctx context.Context, tx *sql.Tx, _ string, afterID, throughID, updatedAtMS int64) error {
		return usageprojection.UpsertEventRange(ctx, tx, afterID, throughID, updatedAtMS)
	})
}

func CodexPairedTextIDByAuthFileSQL(baseKeyExpr string) string {
	return `select id from usage_events
		where auth_file_snapshot collate nocase = ?
		  and auth_index collate nocase = ?
		  and (auth_file_snapshot || '') = ?
		  and (auth_index || '') = ?
		  and (id + 0) <= ?
		  and lower(trim(coalesce(nullif(auth_provider_snapshot, ''), provider, ''))) = 'codex'
		  and ` + baseKeyExpr + ` = ?
		  and ` + usageevent.QuotaPoolAttributionSQLExpr("") + ` <> 'imagegen_premium'
		  and (
			coalesce(response_metadata_json, '') <> ''
			or header_quota_recover_at_ms is not null
			or header_quota_used_percent is not null
			or coalesce(header_quota_plan_type, '') <> ''
			or coalesce(header_error_kind, '') <> ''
			or coalesce(header_error_code, '') <> ''
			or coalesce(header_trace_id, '') <> ''
		  )
		order by timestamp_ms desc, id desc
		limit 1`
}

func CodexPairedTextIDBySourceSQL(baseKeyExpr string) string {
	return `select id from usage_events
		where source collate nocase = ?
		  and auth_index collate nocase = ?
		  and (source || '') = ?
		  and (auth_index || '') = ?
		  and (id + 0) <= ?
		  and lower(trim(coalesce(nullif(auth_provider_snapshot, ''), provider, ''))) = 'codex'
		  and ` + baseKeyExpr + ` = ?
		  and ` + usageevent.QuotaPoolAttributionSQLExpr("") + ` <> 'imagegen_premium'
		  and (
			coalesce(response_metadata_json, '') <> ''
			or header_quota_recover_at_ms is not null
			or header_quota_used_percent is not null
			or coalesce(header_quota_plan_type, '') <> ''
			or coalesce(header_error_kind, '') <> ''
			or coalesce(header_error_code, '') <> ''
			or coalesce(header_trace_id, '') <> ''
		  )
		order by timestamp_ms desc, id desc
		limit 1`
}

func (r *repository) CatchUpStats(ctx context.Context, limit int, nowMS int64) (CatchUpResult, error) {
	return r.catchUp(ctx, StatsRollupName, limit, nowMS, func(ctx context.Context, tx *sql.Tx, revision string, afterID, throughID, updatedAtMS int64) error {
		if err := upsertAccountDailyBatch(ctx, tx, revision, afterID, throughID, updatedAtMS); err != nil {
			return err
		}
		return upsertAPIKeyDailyBatch(ctx, tx, revision, afterID, throughID, updatedAtMS)
	})
}

const (
	codexImageHeaderPoolCompatRollupName = "codex_image_header_pool_compat"
)

func (r *repository) CatchUpMetadata(ctx context.Context, limit int, nowMS int64) (CatchUpResult, error) {
	res, err := r.catchUp(ctx, MetadataRollupName, limit, nowMS, func(ctx context.Context, tx *sql.Tx, _ string, afterID, throughID, updatedAtMS int64) error {
		if err := upsertSelectorDailyBatch(ctx, tx, afterID, throughID, updatedAtMS); err != nil {
			return err
		}
		if err := usageprojection.UpsertHeaderRange(ctx, tx, afterID, throughID, updatedAtMS); err != nil {
			return err
		}
		// Advance the per-pool header coverage witness inside the same transaction
		// whenever it was already contiguous with metadata coverage (steady state:
		// zero extra scans, zero extra locks, and automatically detects rollback
		// because an older binary advances metadata without advancing this witness).
		var compatCov int64
		var compatStatus string
		scanErr := tx.QueryRowContext(ctx, `select status, coverage_event_id from usage_monitoring_rollup_state where rollup_name = ?`, codexImageHeaderPoolCompatRollupName).Scan(&compatStatus, &compatCov)
		if errors.Is(scanErr, sql.ErrNoRows) && afterID == 0 {
			return upsertCodexImageHeaderPoolWitness(ctx, tx, throughID, throughID, "ready", updatedAtMS)
		}
		if scanErr == nil && compatStatus == "ready" && compatCov == afterID {
			return upsertCodexImageHeaderPoolWitness(ctx, tx, throughID, throughID, "ready", updatedAtMS)
		}
		return nil
	})
	if err != nil {
		return res, err
	}
	compatAdvanced, compatPending, err := r.advanceCodexImageHeaderPoolCompat(ctx, limit, nowMS)
	if err != nil {
		return res, err
	}
	if compatAdvanced && res.Processed == 0 {
		res.Processed = 1
	}
	if compatPending {
		res.Pending = true
	}
	return res, nil
}

func upsertCodexImageHeaderPoolWitness(ctx context.Context, tx *sql.Tx, coverageID, targetID int64, status string, nowMS int64) error {
	var finishedAt any
	if status == "ready" {
		finishedAt = nowMS
	}
	_, err := tx.ExecContext(ctx, `insert into usage_monitoring_rollup_state (
		rollup_name, schema_version, structure_revision, status,
		coverage_event_id, target_event_id, updated_at_ms, finished_at_ms, last_error
	) values (?, ?, ?, ?, ?, ?, ?, ?, null)
	on conflict(rollup_name) do update set
		schema_version = excluded.schema_version,
		structure_revision = excluded.structure_revision,
		status = excluded.status,
		coverage_event_id = excluded.coverage_event_id,
		target_event_id = excluded.target_event_id,
		updated_at_ms = excluded.updated_at_ms,
		finished_at_ms = excluded.finished_at_ms,
		last_error = null`,
		codexImageHeaderPoolCompatRollupName, SchemaVersion, usageidentity.ModelFormatVersion,
		status, coverageID, targetID, nowMS, finishedAt)
	return err
}

// advanceCodexImageHeaderPoolCompat incrementally backfills only the exact gap
// (witness.coverage_event_id, metadata.coverage_event_id] for pre-upgrade or
// post-rollback databases. Scanning runs in a read-only transaction bounded by
// the catch-up row budget so the write transaction never holds an immediate
// SQLite lock across a full table scan.
func (r *repository) advanceCodexImageHeaderPoolCompat(ctx context.Context, limit int, nowMS int64) (advanced bool, pending bool, err error) {
	if limit <= 0 || limit > defaultBatchLimit {
		limit = defaultBatchLimit
	}
	readTx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return false, false, err
	}
	metaState, err := stateQuery(ctx, readTx, MetadataRollupName)
	if err != nil {
		_ = readTx.Rollback()
		return false, false, err
	}
	var compatStatus string
	var compatCov int64
	scanErr := readTx.QueryRowContext(ctx, `select status, coverage_event_id from usage_monitoring_rollup_state where rollup_name = ?`, codexImageHeaderPoolCompatRollupName).Scan(&compatStatus, &compatCov)
	if scanErr != nil && !errors.Is(scanErr, sql.ErrNoRows) {
		_ = readTx.Rollback()
		return false, false, scanErr
	}
	if compatStatus == "ready" && compatCov >= metaState.CoverageEventID {
		_ = readTx.Rollback()
		return false, false, nil
	}
	if metaState.CoverageEventID <= 0 {
		_ = readTx.Rollback()
		writeTx, err := r.db.BeginTx(ctx, nil)
		if err != nil {
			return false, false, err
		}
		defer func() { _ = writeTx.Rollback() }()
		if err := upsertCodexImageHeaderPoolWitness(ctx, writeTx, 0, 0, "ready", nowMS); err != nil {
			return false, false, err
		}
		return true, false, writeTx.Commit()
	}

	var chunkThroughID int64
	if err := readTx.QueryRowContext(ctx, `select coalesce(max(id), ?) from (
		select id from usage_events where id > ? and id <= ? order by id asc limit ?
	)`, metaState.CoverageEventID, compatCov, metaState.CoverageEventID, limit).Scan(&chunkThroughID); err != nil {
		_ = readTx.Rollback()
		return false, false, err
	}
	// Find Codex imagegen_premium headers strictly inside this bounded chunk (compatCov, chunkThroughID].
	baseKeyExpr := usageprojection.BaseSnapshotKeyExpression("")
	rows, err := readTx.QueryContext(ctx, `select id, `+baseKeyExpr+` as base_key, coalesce(auth_file_snapshot, ''), coalesce(source, ''), coalesce(auth_index, '')
		from usage_events
		where id > ? and id <= ?
		  and lower(trim(coalesce(nullif(auth_provider_snapshot, ''), provider, ''))) = 'codex'
		  and (
			instr(lower(coalesce(response_metadata_json, '')), 'imagegen_premium') > 0
			or instr(lower(coalesce(raw_json, '')), 'imagegen_premium') > 0
		  )
		  and `+usageevent.QuotaPoolAttributionSQLExpr("")+` = 'imagegen_premium'
		order by id asc`, compatCov, chunkThroughID)
	if err != nil {
		_ = readTx.Rollback()
		return false, false, err
	}
	type affectedCredential struct {
		authFile  string
		source    string
		authIndex string
	}
	idSet := map[int64]struct{}{}
	affectedBaseKeys := map[string]affectedCredential{}
	for rows.Next() {
		var id int64
		var baseKey, authFile, source, authIndex string
		if err := rows.Scan(&id, &baseKey, &authFile, &source, &authIndex); err != nil {
			_ = rows.Close()
			_ = readTx.Rollback()
			return false, false, err
		}
		idSet[id] = struct{}{}
		if baseKey != "" {
			if prev, exists := affectedBaseKeys[baseKey]; !exists || (prev.authFile == "" && authFile != "") || (prev.source == "" && source != "") {
				affectedBaseKeys[baseKey] = affectedCredential{authFile: authFile, source: source, authIndex: authIndex}
			}
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		_ = readTx.Rollback()
		return false, false, err
	}
	_ = rows.Close()

	// For each affected credential in this chunk, do a bounded indexed lookup
	// via idx_usage_events_latest_request_auth_file or idx_usage_events_latest_request_source
	// (exact binary checks kept as residual expressions so SQLite never switches to
	// idx_usage_events_auth_index + temp B-tree sort).
	for baseKey, cred := range affectedBaseKeys {
		var textID int64
		var lookupErr error
		if cred.authFile != "" {
			lookupErr = readTx.QueryRowContext(ctx, CodexPairedTextIDByAuthFileSQL(baseKeyExpr),
				cred.authFile, cred.authIndex, cred.authFile, cred.authIndex, metaState.CoverageEventID, baseKey).Scan(&textID)
		} else if cred.source != "" {
			lookupErr = readTx.QueryRowContext(ctx, CodexPairedTextIDBySourceSQL(baseKeyExpr),
				cred.source, cred.authIndex, cred.source, cred.authIndex, metaState.CoverageEventID, baseKey).Scan(&textID)
		} else {
			lookupErr = readTx.QueryRowContext(ctx, `select id from usage_events
				where id > ? and id <= ?
				  and lower(trim(coalesce(nullif(auth_provider_snapshot, ''), provider, ''))) = 'codex'
				  and `+baseKeyExpr+` = ?
				  and `+usageevent.QuotaPoolAttributionSQLExpr("")+` <> 'imagegen_premium'
				  and (
					coalesce(response_metadata_json, '') <> ''
					or header_quota_recover_at_ms is not null
					or header_quota_used_percent is not null
					or coalesce(header_quota_plan_type, '') <> ''
					or coalesce(header_error_kind, '') <> ''
					or coalesce(header_error_code, '') <> ''
					or coalesce(header_trace_id, '') <> ''
				  )
				order by timestamp_ms desc, id desc
				limit 1`, compatCov, chunkThroughID, baseKey).Scan(&textID)
		}
		if lookupErr == nil && textID > 0 {
			idSet[textID] = struct{}{}
		} else if lookupErr != nil && !errors.Is(lookupErr, sql.ErrNoRows) {
			_ = readTx.Rollback()
			return false, false, lookupErr
		}
	}
	_ = readTx.Rollback()

	matchingIDs := make([]int64, 0, len(idSet))
	for id := range idSet {
		matchingIDs = append(matchingIDs, id)
	}
	slices.Sort(matchingIDs)
	deleteKeys := make([]string, 0, len(affectedBaseKeys))
	for baseKey := range affectedBaseKeys {
		deleteKeys = append(deleteKeys, baseKey)
	}
	slices.Sort(deleteKeys)

	writeTx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return false, false, err
	}
	defer func() { _ = writeTx.Rollback() }()
	if len(matchingIDs) > 0 {
		// Losslessly re-key any mis-slotted legacy base-key image row into its canonical
		// |pool:imagegen slot BEFORE clearing the base key (preserves even newer archived
		// image rows whose raw usage_events entry was already pruned!), scoped strictly
		// to affected base keys in this transaction.
		if len(deleteKeys) > 0 {
			encodedKeys, err := json.Marshal(deleteKeys)
			if err != nil {
				return false, false, err
			}
			if _, err := writeTx.ExecContext(ctx, `insert into usage_monitoring_header_latest_v1 (
				snapshot_key, event_id, event_hash, timestamp_ms,
				auth_file_snapshot, auth_index, account_snapshot, auth_label_snapshot,
				auth_provider_snapshot, auth_account_id_snapshot, auth_project_id_snapshot,
				source, source_hash, response_metadata_json,
				header_quota_recover_at_ms, header_quota_used_percent, header_quota_plan_type,
				header_error_kind, header_error_code, header_trace_id, updated_at_ms
			) select
				snapshot_key || '|pool:imagegen', event_id, event_hash, timestamp_ms,
				auth_file_snapshot, auth_index, account_snapshot, auth_label_snapshot,
				auth_provider_snapshot, auth_account_id_snapshot, auth_project_id_snapshot,
				source, source_hash, response_metadata_json,
				header_quota_recover_at_ms, header_quota_used_percent, header_quota_plan_type,
				header_error_kind, header_error_code, header_trace_id, ?
			from usage_monitoring_header_latest_v1
			where snapshot_key in (select value from json_each(?))
			  and lower(trim(coalesce(auth_provider_snapshot, ''))) = 'codex'
			  and instr(lower(coalesce(response_metadata_json, '')), 'imagegen_premium') > 0
			  and cpamp_codex_quota_pool_attr(coalesce(response_metadata_json, ''), '', '', '') = 'imagegen_premium'
			on conflict(snapshot_key) do update set
				event_id = excluded.event_id,
				event_hash = excluded.event_hash,
				timestamp_ms = excluded.timestamp_ms,
				auth_file_snapshot = excluded.auth_file_snapshot,
				auth_index = excluded.auth_index,
				account_snapshot = excluded.account_snapshot,
				auth_label_snapshot = excluded.auth_label_snapshot,
				auth_provider_snapshot = excluded.auth_provider_snapshot,
				auth_account_id_snapshot = excluded.auth_account_id_snapshot,
				auth_project_id_snapshot = excluded.auth_project_id_snapshot,
				source = excluded.source,
				source_hash = excluded.source_hash,
				response_metadata_json = excluded.response_metadata_json,
				header_quota_recover_at_ms = excluded.header_quota_recover_at_ms,
				header_quota_used_percent = excluded.header_quota_used_percent,
				header_quota_plan_type = excluded.header_quota_plan_type,
				header_error_kind = excluded.header_error_kind,
				header_error_code = excluded.header_error_code,
				header_trace_id = excluded.header_trace_id,
				updated_at_ms = excluded.updated_at_ms
			where excluded.timestamp_ms > usage_monitoring_header_latest_v1.timestamp_ms
			   or (excluded.timestamp_ms = usage_monitoring_header_latest_v1.timestamp_ms
			       and excluded.event_id >= usage_monitoring_header_latest_v1.event_id)`, nowMS, string(encodedKeys)); err != nil {
				return false, false, err
			}
			if _, err := writeTx.ExecContext(ctx, `delete from usage_monitoring_header_latest_v1
				where snapshot_key in (select value from json_each(?))
				  and lower(trim(coalesce(auth_provider_snapshot, ''))) = 'codex'
				  and instr(lower(coalesce(response_metadata_json, '')), 'imagegen_premium') > 0
				  and cpamp_codex_quota_pool_attr(coalesce(response_metadata_json, ''), '', '', '') = 'imagegen_premium'`, string(encodedKeys)); err != nil {
				return false, false, err
			}
		}
		if err := usageprojection.UpsertHeaderIDs(ctx, writeTx, matchingIDs, nowMS); err != nil {
			return false, false, err
		}
	}
	nextStatus := "catching_up"
	stillPending := true
	if chunkThroughID >= metaState.CoverageEventID {
		nextStatus = "ready"
		stillPending = false
	}
	if err := upsertCodexImageHeaderPoolWitness(ctx, writeTx, chunkThroughID, metaState.CoverageEventID, nextStatus, nowMS); err != nil {
		return false, false, err
	}
	return true, stillPending, writeTx.Commit()
}

func (r *repository) CatchUpCodexLegacyIdentityEvidence(ctx context.Context, limit int, nowMS int64) (CatchUpResult, error) {
	if limit <= 0 || limit > defaultBatchLimit {
		limit = defaultBatchLimit
	}
	return r.catchUp(ctx, usageevent.CodexLegacyIdentityRollupName, limit, nowMS, func(ctx context.Context, tx *sql.Tx, revision string, afterID, throughID, _ int64) error {
		return usageevent.UpsertCodexLegacyIdentityEvidenceRange(ctx, tx, revision, afterID, throughID)
	})
}

type batchUpserter func(context.Context, *sql.Tx, string, int64, int64, int64) error

func (r *repository) catchUp(
	ctx context.Context,
	rollupName string,
	limit int,
	nowMS int64,
	upsertBatch batchUpserter,
) (CatchUpResult, error) {
	if limit <= 0 {
		limit = defaultBatchLimit
	}
	if nowMS <= 0 {
		return CatchUpResult{}, errors.New("nowMS must be greater than 0")
	}
	if err := r.acquireCatchUp(ctx); err != nil {
		return CatchUpResult{}, err
	}
	defer r.releaseCatchUp()

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return CatchUpResult{}, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `update usage_monitoring_rollup_state set
		last_run_started_at_ms = ? where rollup_name = ?`, nowMS, rollupName); err != nil {
		return CatchUpResult{}, err
	}

	state, err := stateQuery(ctx, tx, rollupName)
	if err != nil {
		return CatchUpResult{}, err
	}
	expectedSchema := expectedSchemaVersion(rollupName)
	if state.SchemaVersion != expectedSchema {
		return CatchUpResult{}, fmt.Errorf("%w: %s got %d, want %d", ErrUnsupportedSchema, rollupName, state.SchemaVersion, expectedSchema)
	}
	latestID, err := latestEventID(ctx, tx)
	if err != nil {
		return CatchUpResult{}, err
	}

	revision := state.StructureRevision
	rebuilt := state.CoverageEventID < state.TargetEventID &&
		(state.Status == "pending" || state.Status == "rebuilding" || state.Status == "clearing")
	if rollupName == StatsRollupName {
		revision, err = currentStructureRevision(ctx, tx)
	} else if rollupName == ProjectionRollupName {
		revision = usageidentity.MonitoringProjectionStructureRevision()
	} else if rollupName == usageevent.CodexLegacyIdentityRollupName {
		revision = usageevent.CodexLegacyIdentityEvidenceRevision
	} else {
		revision = usageidentity.ModelFormatVersion
	}
	if err != nil {
		return CatchUpResult{}, err
	}
	if state.StructureRevision != revision {
		if err := resetForRevision(ctx, tx, rollupName, revision, latestID, nowMS); err != nil {
			return CatchUpResult{}, err
		}
		state = State{
			RollupName:        rollupName,
			SchemaVersion:     expectedSchema,
			StructureRevision: revision,
			Status:            revisionResetStatus(rollupName),
			TargetEventID:     latestID,
			UpdatedAtMS:       nowMS,
		}
		rebuilt = true
	}
	if state.Status == "clearing" {
		var pending bool
		var err error
		if rollupName == usageevent.CodexLegacyIdentityRollupName {
			pending, err = usageevent.ClearCodexLegacyIdentityEvidenceBatch(ctx, tx, limit)
		} else {
			pending, err = clearStatsRevisionRowsBatch(ctx, tx, revision, limit)
		}
		if err != nil {
			return CatchUpResult{}, err
		}
		if pending {
			if err := tx.Commit(); err != nil {
				return CatchUpResult{}, err
			}
			return CatchUpResult{
				TargetEventID: state.TargetEventID,
				Pending:       true,
				Rebuilt:       true,
				ContinueSoon:  true,
			}, nil
		}
		if _, err := tx.ExecContext(ctx, `update usage_monitoring_rollup_state set
			status = 'rebuilding', updated_at_ms = ?, last_error = null
			where rollup_name = ? and structure_revision = ?`,
			nowMS, rollupName, revision); err != nil {
			return CatchUpResult{}, err
		}
		state.Status = "rebuilding"
	}

	targetID := state.TargetEventID
	if targetID < state.CoverageEventID {
		targetID = state.CoverageEventID
	}
	if !rebuilt && state.CoverageEventID >= targetID && latestID > state.CoverageEventID {
		targetID = latestID
		if _, err := tx.ExecContext(ctx, `update usage_monitoring_rollup_state set
			status = 'catching_up', target_event_id = ?, finished_at_ms = null
			where rollup_name = ?`, targetID, rollupName); err != nil {
			return CatchUpResult{}, err
		}
	}

	ids, err := eventIDsThrough(ctx, tx, state.CoverageEventID, targetID, limit)
	if err != nil {
		return CatchUpResult{}, err
	}
	if len(ids) == 0 {
		coverageID := state.CoverageEventID
		if targetID > coverageID {
			coverageID = targetID
		}
		pending := latestID > coverageID
		status := "ready"
		finishedAt := any(nowMS)
		if pending {
			status = "catching_up"
			finishedAt = nil
		}
		if _, err := tx.ExecContext(ctx, `update usage_monitoring_rollup_state set
			status = ?, backfill_last_event_id = ?, coverage_event_id = ?,
			target_event_id = ?, last_run_started_at_ms = ?, updated_at_ms = ?,
			finished_at_ms = ?, last_error = null
			where rollup_name = ?`,
			status, coverageID, coverageID, targetID, nowMS, nowMS, finishedAt, rollupName,
		); err != nil {
			return CatchUpResult{}, err
		}
		if err := setSearchIndexReady(ctx, tx, rollupName, !pending, nowMS); err != nil {
			return CatchUpResult{}, err
		}
		if err := tx.Commit(); err != nil {
			return CatchUpResult{}, err
		}
		return CatchUpResult{
			LastEventID:     coverageID,
			CoverageEventID: coverageID,
			TargetEventID:   targetID,
			Pending:         pending,
			Rebuilt:         rebuilt,
		}, nil
	}

	lastEventID := ids[len(ids)-1]
	if err := upsertBatch(ctx, tx, revision, state.CoverageEventID, lastEventID, nowMS); err != nil {
		return CatchUpResult{}, err
	}
	pending := lastEventID < targetID || latestID > lastEventID
	status := "ready"
	finishedAt := any(nowMS)
	if lastEventID < targetID && rebuilt {
		status = "rebuilding"
		finishedAt = nil
	} else if pending {
		status = "catching_up"
		finishedAt = nil
	}
	if _, err := tx.ExecContext(ctx, `update usage_monitoring_rollup_state set
		status = ?, backfill_last_event_id = ?, coverage_event_id = ?,
		target_event_id = ?, processed_events = processed_events + ?,
		last_run_started_at_ms = ?, updated_at_ms = ?, finished_at_ms = ?,
		last_error = null where rollup_name = ?`,
		status, lastEventID, lastEventID, targetID, len(ids), nowMS, nowMS, finishedAt, rollupName,
	); err != nil {
		return CatchUpResult{}, err
	}
	if err := setSearchIndexReady(ctx, tx, rollupName, !pending, nowMS); err != nil {
		return CatchUpResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return CatchUpResult{}, err
	}
	return CatchUpResult{
		Processed:       len(ids),
		LastEventID:     lastEventID,
		CoverageEventID: lastEventID,
		TargetEventID:   targetID,
		Pending:         pending,
		Rebuilt:         rebuilt,
	}, nil
}

func (r *repository) RecordFailure(ctx context.Context, rollupName string, rollupErr error, nowMS int64) error {
	if rollupErr == nil || nowMS <= 0 {
		return nil
	}
	if rollupName != StatsRollupName && rollupName != MetadataRollupName && rollupName != ProjectionRollupName && rollupName != usageevent.CodexLegacyIdentityRollupName {
		return fmt.Errorf("unknown usage monitoring rollup %q", rollupName)
	}
	if sqliteutil.IsBusyError(rollupErr) {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `update usage_monitoring_rollup_state set
		status = case
			when status in ('clearing', 'rebuilding') then status
			when status = 'pending' and target_event_id > coverage_event_id then status
			else 'failed'
		end,
		updated_at_ms = ?, finished_at_ms = ?, last_error = ?
		where rollup_name = ?`, nowMS, nowMS, rollupErr.Error(), rollupName)
	return err
}

func (r *repository) State(ctx context.Context, rollupName string) (State, error) {
	return stateQuery(ctx, r.db, rollupName)
}

func (r *repository) acquireCatchUp(ctx context.Context) error {
	select {
	case r.catchUpGate <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *repository) releaseCatchUp() {
	select {
	case <-r.catchUpGate:
	default:
	}
}

type stateQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func stateQuery(ctx context.Context, db stateQuerier, rollupName string) (State, error) {
	var state State
	var lastError sql.NullString
	err := db.QueryRowContext(ctx, `select
		rollup_name, schema_version, structure_revision, status,
		backfill_last_event_id, coverage_event_id, target_event_id,
		processed_events, last_run_started_at_ms, updated_at_ms,
		finished_at_ms, last_error
		from usage_monitoring_rollup_state where rollup_name = ?`, rollupName).Scan(
		&state.RollupName,
		&state.SchemaVersion,
		&state.StructureRevision,
		&state.Status,
		&state.BackfillLastEventID,
		&state.CoverageEventID,
		&state.TargetEventID,
		&state.ProcessedEvents,
		&state.LastRunStartedAtMS,
		&state.UpdatedAtMS,
		&state.FinishedAtMS,
		&lastError,
	)
	if err != nil {
		return State{}, err
	}
	state.LastError = lastError.String
	return state, nil
}

func latestEventID(ctx context.Context, tx *sql.Tx) (int64, error) {
	var id int64
	if err := tx.QueryRowContext(ctx, `select coalesce(max(id), 0) from usage_events`).Scan(&id); err != nil {
		return 0, err
	}
	return id, nil
}

func eventIDsThrough(ctx context.Context, tx *sql.Tx, afterID, throughID int64, limit int) ([]int64, error) {
	if throughID <= afterID {
		return []int64{}, nil
	}
	rows, err := tx.QueryContext(ctx, `select id from usage_events
		where id > ? and id <= ? order by id limit ?`, afterID, throughID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := make([]int64, 0, limit)
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func resetForRevision(ctx context.Context, tx *sql.Tx, rollupName, revision string, latestID, nowMS int64) error {
	if _, err := tx.ExecContext(ctx, `update usage_monitoring_rollup_state set
		structure_revision = ?, status = ?,
		backfill_last_event_id = 0, coverage_event_id = 0,
		target_event_id = ?, processed_events = 0,
		last_run_started_at_ms = ?, updated_at_ms = ?, finished_at_ms = null,
		last_error = null where rollup_name = ?`,
		revision, revisionResetStatus(rollupName), latestID, nowMS, nowMS, rollupName,
	); err != nil {
		return err
	}
	if rollupName != ProjectionRollupName {
		return nil
	}
	return setSearchIndexReady(ctx, tx, rollupName, false, nowMS)
}

func revisionResetStatus(rollupName string) string {
	if rollupName == StatsRollupName || rollupName == usageevent.CodexLegacyIdentityRollupName {
		return "clearing"
	}
	return "rebuilding"
}

func clearStatsRevisionRowsBatch(ctx context.Context, tx *sql.Tx, revision string, limit int) (bool, error) {
	remaining := limit
	for _, tableName := range []string{
		"usage_monitoring_account_daily_rollups_v1",
		"usage_monitoring_api_key_daily_rollups_v1",
	} {
		if remaining > 0 {
			result, err := tx.ExecContext(ctx, `delete from `+tableName+` where rowid in (
				select rowid from `+tableName+` where structure_revision = ? limit ?
			)`, revision, remaining)
			if err != nil {
				return false, fmt.Errorf("clear stats revision rows %s: %w", tableName, err)
			}
			deleted, err := result.RowsAffected()
			if err != nil {
				return false, fmt.Errorf("count cleared stats revision rows %s: %w", tableName, err)
			}
			remaining -= int(deleted)
		}
		var pending int
		if err := tx.QueryRowContext(ctx, `select exists(
			select 1 from `+tableName+` where structure_revision = ? limit 1
		)`, revision).Scan(&pending); err != nil {
			return false, fmt.Errorf("inspect remaining stats revision rows %s: %w", tableName, err)
		}
		if pending != 0 {
			return true, nil
		}
	}
	return false, nil
}

func setSearchIndexReady(ctx context.Context, tx *sql.Tx, rollupName string, ready bool, nowMS int64) error {
	if rollupName != ProjectionRollupName {
		return nil
	}
	readyValue := 0
	if ready {
		readyValue = 1
	}
	_, err := tx.ExecContext(ctx, `update usage_monitoring_search_index_state set
		ready = ?, updated_at_ms = ? where id = 1`, readyValue, nowMS)
	return err
}

func expectedSchemaVersion(rollupName string) int {
	if rollupName == usageevent.CodexLegacyIdentityRollupName {
		return usageevent.CodexLegacyIdentityEvidenceSchemaVersion
	}
	return SchemaVersion
}
