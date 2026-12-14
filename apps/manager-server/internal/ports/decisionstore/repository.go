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
	// not yet been confirmed delivered. A stale claimed record older than
	// DefaultNotificationStaleClaimTTLMS can be reclaimed for explicit
	// at-least-once crash recovery.
	NotificationStatusClaimed = "claimed"

	// NotificationStatusDelivered marks a confirmed delivered notification that
	// remains deduplicated for its window cycle.
	NotificationStatusDelivered = "delivered"

	// DefaultNotificationStaleClaimTTLMS is the bounded lease TTL (60s) after
	// which an unfinalized 'claimed' notification row is eligible for takeover.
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

// NotificationDedupeStore coordinates notification deduplication per
// (apiKeyID, policyID, ruleID, window, policyRevision) cycle with explicit
// claimed -> delivered crash-recovery semantics and bounded dedupe pruning.
type NotificationDedupeStore interface {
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
	MarkNotificationDelivered(ctx context.Context, claim NotificationClaim, deliveredAtMS int64) error
	ReleaseNotification(ctx context.Context, claim NotificationClaim) error
	// PruneNotifications deletes up to batchLimit expired or superseded-revision
	// rows from gateway_quota_notification_dedupe only. Immutable decision audit
	// tables (gateway_quota_decision_events_v1/v2) are never modified. Callers
	// must pick beforeMS older than the maximum replay / late-arrival horizon.
	PruneNotifications(ctx context.Context, beforeMS int64, batchLimit int) (int64, error)
}
