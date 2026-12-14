package decisionstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/gatewaydecision"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/identity"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/resourcepolicy"
	ports "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/ports/decisionstore"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

type repository struct{ db *sql.DB }

var _ ports.NotificationDedupeStore = (*repository)(nil)

func New(db *sql.DB) ports.Repository { return &repository{db: db} }

const eventColumnsV1 = `decision_id, schema_version, dedupe_key, api_key_id, policy_id,
	policy_revision, binding_revision, metric, enforcement, action, outcome, reason_code,
	limit_value, observed_value, window_start_ms, window_end_ms, source_usage_event_id,
	source_event_fingerprint, evidence_timestamp_ms, evaluated_at_ms`

const eventColumnsV2 = `decision_id, schema_version, dedupe_key, api_key_id, policy_id, rule_id,
	policy_revision, binding_revision, metric, enforcement, action, outcome, reason_code,
	limit_value, observed_value, window_start_ms, window_end_ms, source_usage_event_id,
	source_event_fingerprint, evidence_timestamp_ms, evaluated_at_ms`

func (r *repository) Append(ctx context.Context, event gatewaydecision.QuotaDecisionEvent) (gatewaydecision.QuotaDecisionEvent, bool, error) {
	if err := event.Validate(); err != nil {
		return gatewaydecision.QuotaDecisionEvent{}, false, err
	}
	if event.SchemaVersion == gatewaydecision.SchemaVersionV2 {
		return r.appendV2(ctx, event)
	}
	return r.appendV1(ctx, event)
}

func (r *repository) appendV1(ctx context.Context, event gatewaydecision.QuotaDecisionEvent) (gatewaydecision.QuotaDecisionEvent, bool, error) {
	_, err := r.db.ExecContext(ctx, `insert into gateway_quota_decision_events_v1 (`+eventColumnsV1+`)
		values (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		event.DecisionID, event.SchemaVersion, event.DedupeKey, event.APIKeyID, event.PolicyID,
		event.PolicyRevision, event.BindingRevision, event.Metric, event.Enforcement, event.Action,
		event.Outcome, event.ReasonCode, event.LimitValue, event.ObservedValue,
		event.WindowStartMS, event.WindowEndMS, event.SourceUsageEventID, event.SourceEventFingerprint,
		event.EvidenceTimestampMS, event.EvaluatedAtMS)
	if err == nil {
		return event, true, nil
	}
	var sqliteErr *sqlite.Error
	if errors.As(err, &sqliteErr) && (sqliteErr.Code() == sqlite3.SQLITE_CONSTRAINT_UNIQUE || sqliteErr.Code() == sqlite3.SQLITE_CONSTRAINT_PRIMARYKEY) {
		first, loadErr := r.loadByDedupeKeyV1(ctx, event.DedupeKey)
		if loadErr == nil {
			if first.SameSemanticContent(event) {
				return first, false, nil
			}
			return gatewaydecision.QuotaDecisionEvent{}, false, ports.ErrDedupeConflict
		}
		if !errors.Is(loadErr, ports.ErrNotFound) {
			return gatewaydecision.QuotaDecisionEvent{}, false, loadErr
		}
	}
	return gatewaydecision.QuotaDecisionEvent{}, false, fmt.Errorf("insert quota decision event: %w", err)
}

func (r *repository) appendV2(ctx context.Context, event gatewaydecision.QuotaDecisionEvent) (gatewaydecision.QuotaDecisionEvent, bool, error) {
	_, err := r.db.ExecContext(ctx, `insert into gateway_quota_decision_events_v2 (`+eventColumnsV2+`)
		values (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		event.DecisionID, event.SchemaVersion, event.DedupeKey, event.APIKeyID, event.PolicyID, event.RuleID,
		event.PolicyRevision, event.BindingRevision, event.Metric, event.Enforcement, event.Action,
		event.Outcome, event.ReasonCode, event.LimitValue, event.ObservedValue,
		event.WindowStartMS, event.WindowEndMS, event.SourceUsageEventID, event.SourceEventFingerprint,
		event.EvidenceTimestampMS, event.EvaluatedAtMS)
	if err == nil {
		return event, true, nil
	}
	var sqliteErr *sqlite.Error
	if errors.As(err, &sqliteErr) && (sqliteErr.Code() == sqlite3.SQLITE_CONSTRAINT_UNIQUE || sqliteErr.Code() == sqlite3.SQLITE_CONSTRAINT_PRIMARYKEY) {
		first, loadErr := r.loadByDedupeKeyV2(ctx, event.DedupeKey)
		if loadErr == nil {
			if first.SameSemanticContent(event) {
				return first, false, nil
			}
			return gatewaydecision.QuotaDecisionEvent{}, false, ports.ErrDedupeConflict
		}
		if !errors.Is(loadErr, ports.ErrNotFound) {
			return gatewaydecision.QuotaDecisionEvent{}, false, loadErr
		}
	}
	return gatewaydecision.QuotaDecisionEvent{}, false, fmt.Errorf("insert quota decision event v2: %w", err)
}

func (r *repository) LoadByID(ctx context.Context, id gatewaydecision.DecisionID) (gatewaydecision.QuotaDecisionEvent, error) {
	if err := id.Validate(); err != nil {
		return gatewaydecision.QuotaDecisionEvent{}, err
	}
	event, err := loadEventV1(r.db.QueryRowContext(ctx, `select `+eventColumnsV1+`
		from gateway_quota_decision_events_v1 where decision_id = ?`, id))
	if !errors.Is(err, ports.ErrNotFound) {
		return event, err
	}
	return loadEventV2(r.db.QueryRowContext(ctx, `select `+eventColumnsV2+`
		from gateway_quota_decision_events_v2 where decision_id = ?`, id))
}

func (r *repository) ListRecentByAPIKey(ctx context.Context, apiKeyID identity.APIKeyID, limit int) ([]gatewaydecision.QuotaDecisionEvent, error) {
	if err := apiKeyID.Validate(); err != nil {
		return nil, err
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	events, err := ListRecentByAPIKeyTx(ctx, tx, apiKeyID, limit)
	if err != nil {
		return nil, err
	}
	return events, tx.Commit()
}

// ListRecentByAPIKeyTx lists recent v1 and v2 quota decision events for one
// canonical API key within an existing read-only transaction, newest first.
func ListRecentByAPIKeyTx(ctx context.Context, tx *sql.Tx, apiKeyID identity.APIKeyID, limit int) ([]gatewaydecision.QuotaDecisionEvent, error) {
	if err := apiKeyID.Validate(); err != nil {
		return nil, err
	}
	if limit <= 0 {
		return []gatewaydecision.QuotaDecisionEvent{}, nil
	}
	if limit > 200 {
		limit = 200
	}
	rows, err := tx.QueryContext(ctx, `select decision_id, schema_version, dedupe_key, api_key_id, policy_id, rule_id,
		policy_revision, binding_revision, metric, enforcement, action, outcome, reason_code,
		limit_value, observed_value, window_start_ms, window_end_ms, source_usage_event_id,
		source_event_fingerprint, evidence_timestamp_ms, evaluated_at_ms
		from (
			select `+eventColumnsV2+`
			from gateway_quota_decision_events_v2
			where api_key_id = ?
			union all
			select decision_id, schema_version, dedupe_key, api_key_id, policy_id, '' as rule_id,
				policy_revision, binding_revision, metric, enforcement, action, outcome, reason_code,
				limit_value, observed_value, window_start_ms, window_end_ms, source_usage_event_id,
				source_event_fingerprint, evidence_timestamp_ms, evaluated_at_ms
			from gateway_quota_decision_events_v1
			where api_key_id = ?
		)
		order by evaluated_at_ms desc, evidence_timestamp_ms desc, decision_id desc
		limit ?`, apiKeyID, apiKeyID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	events := make([]gatewaydecision.QuotaDecisionEvent, 0)
	for rows.Next() {
		ev, err := scanEventV2(rows)
		if err != nil {
			return nil, err
		}
		events = append(events, ev)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return events, nil
}

// ClaimNotification atomically reserves the notification dedupe slot for one
// quota window cycle. Fixed windows deduplicate by exact
// (apiKeyID, ruleID, windowStartMS, policyRevision). Rolling windows keep a
// single bounded row per (apiKeyID, ruleID, policyRevision), suppressing
// overlapping cycles while windowStartMS < existingWindowEndMS and replacing
// the slot atomically once the previous notified window has rolled off.
func (r *repository) ClaimNotification(
	ctx context.Context,
	apiKeyID identity.APIKeyID,
	ruleID resourcepolicy.RuleID,
	windowKind resourcepolicy.WindowKind,
	windowStartMS int64,
	windowEndMS int64,
	policyRevision resourcepolicy.Revision,
	notifiedAtMS int64,
) (ports.NotificationClaim, bool, error) {
	if err := apiKeyID.Validate(); err != nil {
		return ports.NotificationClaim{}, false, err
	}
	if err := ruleID.Validate(); err != nil {
		return ports.NotificationClaim{}, false, err
	}
	if windowStartMS <= 0 || windowEndMS <= windowStartMS || policyRevision < 1 || notifiedAtMS <= 0 {
		return ports.NotificationClaim{}, false, fmt.Errorf("invalid notification dedupe coordinates")
	}
	claim := ports.NotificationClaim{
		APIKeyID:       apiKeyID,
		RuleID:         ruleID,
		WindowKind:     windowKind,
		WindowStartMS:  windowStartMS,
		WindowEndMS:    windowEndMS,
		PolicyRevision: policyRevision,
		NotifiedAtMS:   notifiedAtMS,
	}
	if windowKind != resourcepolicy.WindowRolling {
		res, err := r.db.ExecContext(ctx, `insert or ignore into gateway_quota_notification_dedupe
			(api_key_id, rule_id, window_start_ms, window_end_ms, policy_revision, notified_at_ms)
			values (?, ?, ?, ?, ?, ?)`, apiKeyID, ruleID, windowStartMS, windowEndMS, policyRevision, notifiedAtMS)
		if err != nil {
			return ports.NotificationClaim{}, false, fmt.Errorf("claim quota notification dedupe: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return ports.NotificationClaim{}, false, err
		}
		if n != 1 {
			return ports.NotificationClaim{}, false, nil
		}
		return claim, true, nil
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return ports.NotificationClaim{}, false, err
	}
	defer tx.Rollback()

	var prevStart, prevEnd, prevNotified int64
	err = tx.QueryRowContext(ctx, `select window_start_ms, window_end_ms, notified_at_ms
		from gateway_quota_notification_dedupe
		where api_key_id = ? and rule_id = ? and policy_revision = ?
		order by window_end_ms desc, window_start_ms desc
		limit 1`, apiKeyID, ruleID, policyRevision).Scan(&prevStart, &prevEnd, &prevNotified)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return ports.NotificationClaim{}, false, fmt.Errorf("load rolling notification dedupe: %w", err)
	}
	if err == nil {
		if windowStartMS < prevEnd || (prevEnd == 0 && windowStartMS == prevStart) {
			return ports.NotificationClaim{}, false, nil
		}
		claim.HadPrevious = true
		claim.PreviousStartMS = prevStart
		claim.PreviousEndMS = prevEnd
		claim.PreviousNotifiedMS = prevNotified
		if _, err := tx.ExecContext(ctx, `delete from gateway_quota_notification_dedupe
			where api_key_id = ? and rule_id = ? and policy_revision = ?`,
			apiKeyID, ruleID, policyRevision); err != nil {
			return ports.NotificationClaim{}, false, fmt.Errorf("replace rolling notification dedupe: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, `insert into gateway_quota_notification_dedupe
		(api_key_id, rule_id, window_start_ms, window_end_ms, policy_revision, notified_at_ms)
		values (?, ?, ?, ?, ?, ?)`, apiKeyID, ruleID, windowStartMS, windowEndMS, policyRevision, notifiedAtMS); err != nil {
		return ports.NotificationClaim{}, false, fmt.Errorf("claim rolling quota notification dedupe: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return ports.NotificationClaim{}, false, err
	}
	return claim, true, nil
}

// ReleaseNotification rolls back a claimed notification dedupe slot when
// delivery failed, restoring any replaced rolling-window predecessor so earlier
// cycles stay deduplicated while the failed cycle can be retried.
func (r *repository) ReleaseNotification(ctx context.Context, claim ports.NotificationClaim) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	res, err := tx.ExecContext(ctx, `delete from gateway_quota_notification_dedupe
		where api_key_id = ? and rule_id = ? and window_start_ms = ? and window_end_ms = ? and policy_revision = ? and notified_at_ms = ?`,
		claim.APIKeyID, claim.RuleID, claim.WindowStartMS, claim.WindowEndMS, claim.PolicyRevision, claim.NotifiedAtMS)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 1 && claim.WindowKind == resourcepolicy.WindowRolling && claim.HadPrevious {
		if _, err := tx.ExecContext(ctx, `insert or ignore into gateway_quota_notification_dedupe
			(api_key_id, rule_id, window_start_ms, window_end_ms, policy_revision, notified_at_ms)
			values (?, ?, ?, ?, ?, ?)`,
			claim.APIKeyID, claim.RuleID, claim.PreviousStartMS, claim.PreviousEndMS, claim.PolicyRevision, claim.PreviousNotifiedMS); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (r *repository) loadByDedupeKeyV1(ctx context.Context, key gatewaydecision.DedupeKey) (gatewaydecision.QuotaDecisionEvent, error) {
	return loadEventV1(r.db.QueryRowContext(ctx, `select `+eventColumnsV1+`
		from gateway_quota_decision_events_v1 where dedupe_key = ?`, key))
}

func (r *repository) loadByDedupeKeyV2(ctx context.Context, key gatewaydecision.DedupeKey) (gatewaydecision.QuotaDecisionEvent, error) {
	return loadEventV2(r.db.QueryRowContext(ctx, `select `+eventColumnsV2+`
		from gateway_quota_decision_events_v2 where dedupe_key = ?`, key))
}

type scanner interface {
	Scan(dest ...any) error
}

func loadEventV1(row *sql.Row) (gatewaydecision.QuotaDecisionEvent, error) {
	var event gatewaydecision.QuotaDecisionEvent
	var policyRevision, bindingRevision int64
	var observed, start, end sql.NullInt64
	err := row.Scan(&event.DecisionID, &event.SchemaVersion, &event.DedupeKey,
		&event.APIKeyID, &event.PolicyID, &policyRevision, &bindingRevision, &event.Metric,
		&event.Enforcement, &event.Action, &event.Outcome, &event.ReasonCode,
		&event.LimitValue, &observed, &start, &end, &event.SourceUsageEventID,
		&event.SourceEventFingerprint, &event.EvidenceTimestampMS, &event.EvaluatedAtMS)
	if errors.Is(err, sql.ErrNoRows) {
		return gatewaydecision.QuotaDecisionEvent{}, ports.ErrNotFound
	}
	if err != nil {
		return gatewaydecision.QuotaDecisionEvent{}, err
	}
	return finalizeScannedEvent(event, policyRevision, bindingRevision, observed, start, end)
}

func loadEventV2(row *sql.Row) (gatewaydecision.QuotaDecisionEvent, error) {
	return scanEventV2(row)
}

func scanEventV2(row scanner) (gatewaydecision.QuotaDecisionEvent, error) {
	var event gatewaydecision.QuotaDecisionEvent
	var policyRevision, bindingRevision int64
	var observed, start, end sql.NullInt64
	err := row.Scan(&event.DecisionID, &event.SchemaVersion, &event.DedupeKey,
		&event.APIKeyID, &event.PolicyID, &event.RuleID, &policyRevision, &bindingRevision, &event.Metric,
		&event.Enforcement, &event.Action, &event.Outcome, &event.ReasonCode,
		&event.LimitValue, &observed, &start, &end, &event.SourceUsageEventID,
		&event.SourceEventFingerprint, &event.EvidenceTimestampMS, &event.EvaluatedAtMS)
	if errors.Is(err, sql.ErrNoRows) {
		return gatewaydecision.QuotaDecisionEvent{}, ports.ErrNotFound
	}
	if err != nil {
		return gatewaydecision.QuotaDecisionEvent{}, err
	}
	return finalizeScannedEvent(event, policyRevision, bindingRevision, observed, start, end)
}

func finalizeScannedEvent(
	event gatewaydecision.QuotaDecisionEvent,
	policyRevision, bindingRevision int64,
	observed, start, end sql.NullInt64,
) (gatewaydecision.QuotaDecisionEvent, error) {
	event.PolicyRevision = resourcepolicy.Revision(policyRevision)
	event.BindingRevision = resourcepolicy.Revision(bindingRevision)
	if observed.Valid {
		event.ObservedValue = &observed.Int64
	}
	if start.Valid {
		event.WindowStartMS = &start.Int64
	}
	if end.Valid {
		event.WindowEndMS = &end.Int64
	}
	if err := event.Validate(); err != nil {
		return gatewaydecision.QuotaDecisionEvent{}, fmt.Errorf("persisted quota decision event invalid: %w", err)
	}
	return event, nil
}
