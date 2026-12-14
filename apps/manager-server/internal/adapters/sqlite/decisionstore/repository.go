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

// ClaimNotification atomically reserves the persistent notification dedupe slot
// for one quota window cycle scoped by (apiKeyID, policyID, ruleID,
// policyRevision, window) with claimed -> delivered state tracking.
//   - Fixed windows deduplicate by exact (apiKeyID, policyID, ruleID,
//     windowStartMS, policyRevision).
//   - Rolling windows keep a single bounded row per (apiKeyID, policyID,
//     ruleID, policyRevision), suppressing overlapping cycles while
//     windowStartMS < existingWindowEndMS and replacing the slot atomically once
//     the previous notified window has rolled off.
//
// Stage 2 Recovery Trigger & Delivery Contract (CG-02):
//   - Evaluation-triggered reclaim only: an unfinalized 'claimed' row >= 60s
//     old (notified_at_ms <= notifiedAtMS - DefaultNotificationStaleClaimTTLMS)
//     is atomically reclaimed ONLY when re-triggered by a subsequent evaluation /
//     ClaimNotification call.
//   - No automatic background recovery: TTL expiry does NOT trigger automatic
//     retries; without a subsequent EvaluateUsageEvent / ClaimNotification call,
//     an unfinalized 'claimed' notification is never retried.
//   - claimed == false disposition: returns (claim, false, nil) (zero
//     NotificationClaim, false, nil) for BOTH an already-'delivered' window
//     AND a live (< 60s) in-flight 'claimed' row (as well as overlapping or
//     previously delivered rolling predecessors). Callers MUST NOT equate
//     claimed == false (or a nil return from Evaluator.maybeNotify) with
//     terminal delivery proof when concurrent or recently crashed evaluators
//     may hold a live claim.
//   - Duplicate vs loss boundaries:
//     * Possible duplicate: if NotifySink.Notify succeeds externally before a
//       crash or MarkNotificationDelivered failure, a subsequent reclaim after
//       >= 60s will re-deliver.
//     * Possible loss: (a) if no caller re-invokes evaluation after a
//       crash/failure, or (b) on rolling windows, if a stale 'claimed' row is
//       superseded by a later non-overlapping rolling window cycle, the expired
//       cycle's notification is dropped.
//   - Explicit follow-up stage gate: automatic retry scheduling, explicit
//     live-claim vs delivered disposition tracking, and true at-least-once
//     delivery guarantees are deferred to and MUST be gated by the future
//     Notification Execution Worker stage before real production notification
//     sinks are enabled.
func (r *repository) ClaimNotification(
	ctx context.Context,
	apiKeyID identity.APIKeyID,
	policyID resourcepolicy.PolicyID,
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
	if err := policyID.Validate(); err != nil {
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
		PolicyID:       policyID,
		RuleID:         ruleID,
		WindowKind:     windowKind,
		WindowStartMS:  windowStartMS,
		WindowEndMS:    windowEndMS,
		PolicyRevision: policyRevision,
		NotifiedAtMS:   notifiedAtMS,
	}
	staleCutoffMS := notifiedAtMS - ports.DefaultNotificationStaleClaimTTLMS
	if windowKind != resourcepolicy.WindowRolling {
		res, err := r.db.ExecContext(ctx, `insert or ignore into gateway_quota_notification_dedupe
			(api_key_id, policy_id, rule_id, window_start_ms, window_end_ms, policy_revision, notified_at_ms, status, delivered_at_ms)
			values (?, ?, ?, ?, ?, ?, ?, ?, 0)`,
			apiKeyID, policyID, ruleID, windowStartMS, windowEndMS, policyRevision, notifiedAtMS, ports.NotificationStatusClaimed)
		if err != nil {
			return ports.NotificationClaim{}, false, fmt.Errorf("claim quota notification dedupe: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return ports.NotificationClaim{}, false, err
		}
		if n == 1 {
			return claim, true, nil
		}
		// Row already exists: allow synchronous atomic takeover ONLY if it is an
		// expired unfinalized 'claimed' lease (>= DefaultNotificationStaleClaimTTLMS);
		// both live (< 60s) claims and 'delivered' rows return (zero, false, nil).
		reclaimRes, err := r.db.ExecContext(ctx, `update gateway_quota_notification_dedupe
			set window_end_ms = ?, notified_at_ms = ?, status = ?, delivered_at_ms = 0
			where api_key_id = ? and policy_id = ? and rule_id = ?
				and window_start_ms = ? and policy_revision = ?
				and status = ? and notified_at_ms <= ?`,
			windowEndMS, notifiedAtMS, ports.NotificationStatusClaimed,
			apiKeyID, policyID, ruleID, windowStartMS, policyRevision,
			ports.NotificationStatusClaimed, staleCutoffMS)
		if err != nil {
			return ports.NotificationClaim{}, false, fmt.Errorf("reclaim stale quota notification dedupe: %w", err)
		}
		rn, err := reclaimRes.RowsAffected()
		if err != nil {
			return ports.NotificationClaim{}, false, err
		}
		if rn != 1 {
			return ports.NotificationClaim{}, false, nil
		}
		return claim, true, nil
	}

	conn, err := r.db.Conn(ctx)
	if err != nil {
		return ports.NotificationClaim{}, false, err
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.ExecContext(ctx, `begin immediate`); err != nil {
		return ports.NotificationClaim{}, false, fmt.Errorf("begin rolling notification claim: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.WithoutCancel(ctx), `rollback`)
		}
	}()

	var prevStart, prevEnd, prevNotified, prevDelivered int64
	var rowPrevStart, rowPrevEnd, rowPrevNotified, rowPrevDelivered int64
	var prevStatus string
	err = conn.QueryRowContext(ctx, `select
			window_start_ms, window_end_ms, notified_at_ms, status, delivered_at_ms,
			prev_window_start_ms, prev_window_end_ms, prev_notified_at_ms, prev_delivered_at_ms
		from gateway_quota_notification_dedupe
		where api_key_id = ? and policy_id = ? and rule_id = ? and policy_revision = ?
		order by window_end_ms desc, window_start_ms desc
		limit 1`, apiKeyID, policyID, ruleID, policyRevision).Scan(
		&prevStart, &prevEnd, &prevNotified, &prevStatus, &prevDelivered,
		&rowPrevStart, &rowPrevEnd, &rowPrevNotified, &rowPrevDelivered)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return ports.NotificationClaim{}, false, fmt.Errorf("load rolling notification dedupe: %w", err)
	}
	var persistPrevStart, persistPrevEnd, persistPrevNotified, persistPrevDelivered int64
	if err == nil {
		if prevStatus == ports.NotificationStatusClaimed {
			// Never replace a still-live (< 60s) in-flight rolling claim; returns
			// (zero, false, nil), indistinguishable from a 'delivered' row.
			if prevNotified > staleCutoffMS {
				return ports.NotificationClaim{}, false, nil
			}
			// Stale claim reclaim (>= 60s) when re-triggered MUST still honor any
			// previously delivered rolling predecessor so replaying an older
			// delivered cycle after TTL can never re-deliver it. Note: if the new
			// call is for a later non-overlapping rolling cycle, it replaces this
			// stale claimed row and drops the expired cycle's notification.
			if (rowPrevEnd > 0 && windowStartMS < rowPrevEnd) || (rowPrevEnd == 0 && rowPrevStart > 0 && windowStartMS == rowPrevStart) {
				return ports.NotificationClaim{}, false, nil
			}
			if rowPrevEnd > 0 || rowPrevStart > 0 {
				claim.HadPrevious = true
				claim.PreviousStartMS = rowPrevStart
				claim.PreviousEndMS = rowPrevEnd
				claim.PreviousNotifiedMS = rowPrevNotified
				claim.PreviousStatus = ports.NotificationStatusDelivered
				claim.PreviousDeliveredAtMS = rowPrevDelivered
				persistPrevStart = rowPrevStart
				persistPrevEnd = rowPrevEnd
				persistPrevNotified = rowPrevNotified
				persistPrevDelivered = rowPrevDelivered
			}
		} else {
			if windowStartMS < prevEnd || (prevEnd == 0 && windowStartMS == prevStart) {
				return ports.NotificationClaim{}, false, nil
			}
			claim.HadPrevious = true
			claim.PreviousStartMS = prevStart
			claim.PreviousEndMS = prevEnd
			claim.PreviousNotifiedMS = prevNotified
			claim.PreviousStatus = ports.NotificationStatusDelivered
			claim.PreviousDeliveredAtMS = prevDelivered
			persistPrevStart = prevStart
			persistPrevEnd = prevEnd
			persistPrevNotified = prevNotified
			persistPrevDelivered = prevDelivered
		}
		if _, err := conn.ExecContext(ctx, `delete from gateway_quota_notification_dedupe
			where api_key_id = ? and policy_id = ? and rule_id = ? and policy_revision = ?`,
			apiKeyID, policyID, ruleID, policyRevision); err != nil {
			return ports.NotificationClaim{}, false, fmt.Errorf("replace rolling notification dedupe: %w", err)
		}
	}
	if _, err := conn.ExecContext(ctx, `insert into gateway_quota_notification_dedupe
		(api_key_id, policy_id, rule_id, window_start_ms, window_end_ms, policy_revision, notified_at_ms, status, delivered_at_ms, prev_window_start_ms, prev_window_end_ms, prev_notified_at_ms, prev_delivered_at_ms)
		values (?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?, ?, ?)`,
		apiKeyID, policyID, ruleID, windowStartMS, windowEndMS, policyRevision, notifiedAtMS, ports.NotificationStatusClaimed,
		persistPrevStart, persistPrevEnd, persistPrevNotified, persistPrevDelivered); err != nil {
		return ports.NotificationClaim{}, false, fmt.Errorf("claim rolling quota notification dedupe: %w", err)
	}
	if _, err := conn.ExecContext(ctx, `commit`); err != nil {
		return ports.NotificationClaim{}, false, err
	}
	committed = true
	return claim, true, nil
}

// MarkNotificationDelivered finalizes a previously claimed notification slot
// after Notify succeeds. Idempotent if the same claim is already delivered;
// returns ErrNotificationClaimLost if the lease was released or reclaimed.
// If this call fails or the process crashes after NotifySink.Notify succeeded,
// the row remains 'claimed' until reclaimed after >= 60s by a subsequent
// evaluation call (which may re-deliver) or superseded by a later rolling cycle.
func (r *repository) MarkNotificationDelivered(ctx context.Context, claim ports.NotificationClaim, deliveredAtMS int64) error {
	if err := claim.APIKeyID.Validate(); err != nil {
		return err
	}
	if err := claim.PolicyID.Validate(); err != nil {
		return err
	}
	if err := claim.RuleID.Validate(); err != nil {
		return err
	}
	if deliveredAtMS <= 0 {
		return fmt.Errorf("positive deliveredAtMS required")
	}
	res, err := r.db.ExecContext(ctx, `update gateway_quota_notification_dedupe
		set status = ?, delivered_at_ms = ?,
			prev_window_start_ms = 0, prev_window_end_ms = 0, prev_notified_at_ms = 0, prev_delivered_at_ms = 0
		where api_key_id = ? and policy_id = ? and rule_id = ?
			and window_start_ms = ? and window_end_ms = ?
			and policy_revision = ? and notified_at_ms = ?
			and status = ?`,
		ports.NotificationStatusDelivered, deliveredAtMS,
		claim.APIKeyID, claim.PolicyID, claim.RuleID,
		claim.WindowStartMS, claim.WindowEndMS, claim.PolicyRevision, claim.NotifiedAtMS,
		ports.NotificationStatusClaimed)
	if err != nil {
		return fmt.Errorf("mark notification delivered: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 1 {
		return nil
	}
	// Check idempotent re-confirmation for the exact same claim row.
	var status string
	err = r.db.QueryRowContext(ctx, `select status from gateway_quota_notification_dedupe
		where api_key_id = ? and policy_id = ? and rule_id = ?
			and window_start_ms = ? and window_end_ms = ?
			and policy_revision = ? and notified_at_ms = ?`,
		claim.APIKeyID, claim.PolicyID, claim.RuleID,
		claim.WindowStartMS, claim.WindowEndMS, claim.PolicyRevision, claim.NotifiedAtMS).Scan(&status)
	if err == nil && status == ports.NotificationStatusDelivered {
		return nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("verify notification delivered status: %w", err)
	}
	return ports.ErrNotificationClaimLost
}

// ReleaseNotification rolls back an unfinalized 'claimed' notification dedupe
// slot when delivery fails, restoring any replaced rolling-window predecessor
// so earlier cycles stay deduplicated while the failed cycle can be re-claimed
// by a subsequent evaluation call. Already-delivered rows are never deleted.
func (r *repository) ReleaseNotification(ctx context.Context, claim ports.NotificationClaim) error {
	conn, err := r.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.ExecContext(ctx, `begin immediate`); err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.WithoutCancel(ctx), `rollback`)
		}
	}()

	res, err := conn.ExecContext(ctx, `delete from gateway_quota_notification_dedupe
		where api_key_id = ? and policy_id = ? and rule_id = ?
			and window_start_ms = ? and window_end_ms = ?
			and policy_revision = ? and notified_at_ms = ?
			and status = ?`,
		claim.APIKeyID, claim.PolicyID, claim.RuleID,
		claim.WindowStartMS, claim.WindowEndMS, claim.PolicyRevision, claim.NotifiedAtMS,
		ports.NotificationStatusClaimed)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 1 && claim.WindowKind == resourcepolicy.WindowRolling && claim.HadPrevious {
		if _, err := conn.ExecContext(ctx, `insert or ignore into gateway_quota_notification_dedupe
			(api_key_id, policy_id, rule_id, window_start_ms, window_end_ms, policy_revision, notified_at_ms, status, delivered_at_ms, prev_window_start_ms, prev_window_end_ms, prev_notified_at_ms, prev_delivered_at_ms)
			values (?, ?, ?, ?, ?, ?, ?, ?, ?, 0, 0, 0, 0)`,
			claim.APIKeyID, claim.PolicyID, claim.RuleID,
			claim.PreviousStartMS, claim.PreviousEndMS, claim.PolicyRevision, claim.PreviousNotifiedMS,
			ports.NotificationStatusDelivered, claim.PreviousDeliveredAtMS); err != nil {
			return err
		}
	}
	if _, err := conn.ExecContext(ctx, `commit`); err != nil {
		return err
	}
	committed = true
	return nil
}

// PruneNotifications deletes up to batchLimit expired or superseded-revision
// dedupe rows strictly from gateway_quota_notification_dedupe without touching
// immutable decision audit tables (gateway_quota_decision_events_v1/v2).
//
// Eligible rows:
//   - Windows that ended strictly before beforeMS (window_end_ms > 0 and window_end_ms < beforeMS)
//     that are either delivered or stale-claimed (notified_at_ms < beforeMS);
//   - Legacy migrated rows without window_end_ms (window_end_ms = 0 and notified_at_ms < beforeMS);
//   - Delivered rows whose policy_revision has been superseded by a newer revision
//     in gateway_quota_policies AND whose notified_at_ms < beforeMS and
//     delivered_at_ms < beforeMS (even when window_end_ms >= beforeMS, e.g.,
//     long-lived windows on superseded revisions past the retention cutoff).
//
// Retention & Pruning Lifecycle Contract (CG-02):
//   - Retention horizon: callers MUST choose beforeMS strictly older than
//     now - max(activeWindowDuration, maxLateArrivalReplayHorizon) so active
//     windows and late-arriving usage evaluations are never prematurely pruned
//     into re-notification.
//   - Old revision cleanup & audit immutability: expired rows and superseded-
//     revision delivered rows older than beforeMS (notified_at_ms < beforeMS
//     and delivered_at_ms < beforeMS) are deleted strictly from
//     gateway_quota_notification_dedupe in bounded batches (batchLimit);
//     recent superseded-revision delivered rows (>= beforeMS), unfinalized
//     'claimed' rows on non-expired windows, and immutable
//     gateway_quota_decision_events_v1/v2 audit tables are NEVER modified.
//   - Scheduling ownership & production gate: Stage 2 intentionally exposes
//     only the bounded repository primitive (PruneNotifications) with no
//     background scheduler wired in CG-02. Periodic scheduling, prune-failure
//     diagnostics/alerting, and long-term table-size soak verification are
//     explicitly handed off as mandatory acceptance gates for the future
//     Notification Execution Worker stage before real production notifications
//     are enabled.
func (r *repository) PruneNotifications(ctx context.Context, beforeMS int64, batchLimit int) (int64, error) {
	if beforeMS <= 0 {
		return 0, fmt.Errorf("positive beforeMS required")
	}
	if batchLimit <= 0 {
		return 0, fmt.Errorf("positive batchLimit required")
	}
	res, err := r.db.ExecContext(ctx, `delete from gateway_quota_notification_dedupe
		where rowid in (
			select d.rowid
			from gateway_quota_notification_dedupe d
			where (
				(d.window_end_ms > 0 and d.window_end_ms < ? and (d.status = ? or d.notified_at_ms < ?))
				or (d.window_end_ms = 0 and d.notified_at_ms < ?)
				or (d.status = ? and d.notified_at_ms < ? and d.delivered_at_ms < ? and exists (
					select 1 from gateway_quota_policies p
					where p.id = d.policy_id and d.policy_revision < p.revision
				))
			)
			order by d.window_end_ms asc, d.notified_at_ms asc
			limit ?
		)`,
		beforeMS, ports.NotificationStatusDelivered, beforeMS,
		beforeMS,
		ports.NotificationStatusDelivered, beforeMS, beforeMS,
		batchLimit)
	if err != nil {
		return 0, fmt.Errorf("prune quota notification dedupe: %w", err)
	}
	return res.RowsAffected()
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
