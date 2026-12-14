package decisionstore

import (
	"context"
	"errors"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/gatewaydecision"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/identity"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/resourcepolicy"
)

var (
	ErrNotFound              = errors.New("quota decision event not found")
	ErrDedupeConflict        = errors.New("quota decision dedupe key conflicts with the first event")
	ErrNotificationClaimLost = errors.New("quota notification claim no longer active")
)

const (
	// NotificationStatusClaimed marks an in-flight notification claim that has
	// not yet been confirmed delivered. A stale claimed record at least
	// DefaultNotificationStaleClaimTTLMS old is eligible for synchronous reclaim
	// only when re-triggered by a subsequent evaluation / ClaimNotification call;
	// TTL expiry does not trigger automatic background retries.
	NotificationStatusClaimed = "claimed"

	// NotificationStatusDelivered marks a confirmed delivered notification that
	// remains deduplicated for its window cycle.
	NotificationStatusDelivered = "delivered"

	// DefaultNotificationStaleClaimTTLMS is the bounded lease TTL (60s) after
	// which an unfinalized 'claimed' notification row becomes eligible for
	// synchronous reclaim on a subsequent ClaimNotification call.
	DefaultNotificationStaleClaimTTLMS int64 = 60_000
)

// Repository appends immutable audit events. Idempotent Append does not imply
// exactly-once upstream delivery.
type Repository interface {
	Append(context.Context, gatewaydecision.QuotaDecisionEvent) (gatewaydecision.QuotaDecisionEvent, bool, error)
	LoadByID(context.Context, gatewaydecision.DecisionID) (gatewaydecision.QuotaDecisionEvent, error)
	ListRecentByAPIKey(context.Context, identity.APIKeyID, int) ([]gatewaydecision.QuotaDecisionEvent, error)
}

// NotificationClaim records a claimed notification dedupe slot together with
// any replaced rolling-window predecessor so ReleaseNotification can undo or
// restore prior state when delivery fails.
type NotificationClaim struct {
	APIKeyID              identity.APIKeyID
	PolicyID              resourcepolicy.PolicyID
	RuleID                resourcepolicy.RuleID
	WindowKind            resourcepolicy.WindowKind
	WindowStartMS         int64
	WindowEndMS           int64
	PolicyRevision        resourcepolicy.Revision
	NotifiedAtMS          int64
	HadPrevious           bool
	PreviousStartMS       int64
	PreviousEndMS         int64
	PreviousNotifiedMS    int64
	PreviousStatus        string
	PreviousDeliveredAtMS int64
}

// NotificationDedupeStore coordinates persistent per-
// (apiKeyID, policyID, ruleID, policyRevision, window) notification
// deduplication with claimed -> delivered state tracking and bounded pruning.
//
// Stage 2 Recovery Trigger & Delivery Contract (CG-02):
//   - Evaluation-driven recovery only: Stage 2 delivers persistent dedupe with
//     claimed -> delivered state tracking, bounded context.WithoutCancel (5s)
//     release/mark cleanup with error surfacing (in quotaevaluation.Evaluator),
//     and stale-claim reclaim (>= 60s / DefaultNotificationStaleClaimTTLMS)
//     ONLY when re-triggered by a subsequent evaluation / ClaimNotification call.
//   - No automatic background recovery: TTL expiry does NOT trigger automatic
//     retries; without a subsequent EvaluateUsageEvent / ClaimNotification call,
//     an unfinalized 'claimed' notification is never retried.
//   - claimed == false disposition: ClaimNotification returns (claim, false, nil)
//     (zero NotificationClaim, false, nil) for BOTH an already-'delivered'
//     window AND a live (< 60s) in-flight 'claimed' row (as well as overlapping
//     or previously delivered rolling cycles). Callers MUST NOT equate
//     claimed == false (or a nil return from Evaluator.maybeNotify) with
//     terminal delivery proof when concurrent or recently crashed evaluators
//     may hold a live claim.
//   - Duplicate vs loss boundaries:
//     * Possible duplicate: if NotifySink.Notify succeeds externally before a
//       crash or MarkNotificationDelivered failure, a subsequent reclaim after
//       >= 60s will re-deliver.
//     * Possible loss: (a) if no caller re-invokes evaluation after a crash or
//       failure, or (b) on rolling windows, if a stale 'claimed' row is
//       superseded by a later non-overlapping rolling window cycle, the expired
//       cycle's notification is dropped.
//   - Explicit follow-up stage gate: automatic retry scheduling, explicit
//     live-claim vs delivered disposition tracking, and true at-least-once
//     delivery guarantees are deferred to and MUST be gated by the future
//     Notification Execution Worker stage before real production notification
//     sinks are enabled.
type NotificationDedupeStore interface {
	// ClaimNotification atomically reserves or reclaims a window dedupe slot
	// in 'claimed' state when invoked synchronously. Returns (claim, false, nil)
	// for BOTH an already-'delivered' window AND a live (< 60s) in-flight
	// 'claimed' row; callers must not equate claimed == false with terminal
	// delivery proof.
	ClaimNotification(
		ctx context.Context,
		apiKeyID identity.APIKeyID,
		policyID resourcepolicy.PolicyID,
		ruleID resourcepolicy.RuleID,
		windowKind resourcepolicy.WindowKind,
		windowStartMS int64,
		windowEndMS int64,
		policyRevision resourcepolicy.Revision,
		notifiedAtMS int64,
	) (NotificationClaim, bool, error)
	// MarkNotificationDelivered finalizes a previously claimed slot to
	// 'delivered' (idempotent for the exact claim; returns
	// ErrNotificationClaimLost if released or reclaimed).
	MarkNotificationDelivered(ctx context.Context, claim NotificationClaim, deliveredAtMS int64) error
	// ReleaseNotification deletes an unfinalized 'claimed' slot (and restores
	// any replaced delivered rolling predecessor) when delivery fails.
	ReleaseNotification(ctx context.Context, claim NotificationClaim) error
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
	//     windows and late-arriving usage evaluations are never prematurely
	//     pruned into re-notification.
	//   - Old revision cleanup & audit immutability: expired rows and superseded-
	//     revision delivered rows older than beforeMS (notified_at_ms < beforeMS
	//     and delivered_at_ms < beforeMS) are deleted strictly from
	//     gateway_quota_notification_dedupe in bounded batches (batchLimit);
	//     recent superseded-revision delivered rows (>= beforeMS), unfinalized
	//     'claimed' rows on non-expired windows, and immutable
	//     gateway_quota_decision_events_v1/v2 audit tables are NEVER modified.
	//   - Scheduling ownership & production gate: Stage 2 intentionally exposes
	//     only this bounded repository primitive (PruneNotifications) with no
	//     background scheduler wired in CG-02. Periodic scheduling,
	//     prune-failure diagnostics/alerting, and long-term table-size soak
	//     verification are explicitly handed off as mandatory acceptance gates
	//     for the future Notification Execution Worker stage before real
	//     production notifications are enabled.
	PruneNotifications(ctx context.Context, beforeMS int64, batchLimit int) (int64, error)
}
