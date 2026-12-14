package decisionstore

import (
	"context"
	"errors"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/gatewaydecision"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/identity"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/resourcepolicy"
)

var (
	ErrNotFound       = errors.New("quota decision event not found")
	ErrDedupeConflict = errors.New("quota decision dedupe key conflicts with the first event")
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
	APIKeyID           identity.APIKeyID
	RuleID             resourcepolicy.RuleID
	WindowKind         resourcepolicy.WindowKind
	WindowStartMS      int64
	WindowEndMS        int64
	PolicyRevision     resourcepolicy.Revision
	NotifiedAtMS       int64
	HadPrevious        bool
	PreviousStartMS    int64
	PreviousEndMS      int64
	PreviousNotifiedMS int64
}

// NotificationDedupeStore coordinates at-most-once notification per quota
// window cycle, releasing or restoring the slot when delivery fails.
type NotificationDedupeStore interface {
	ClaimNotification(
		ctx context.Context,
		apiKeyID identity.APIKeyID,
		ruleID resourcepolicy.RuleID,
		windowKind resourcepolicy.WindowKind,
		windowStartMS int64,
		windowEndMS int64,
		policyRevision resourcepolicy.Revision,
		notifiedAtMS int64,
	) (NotificationClaim, bool, error)
	ReleaseNotification(ctx context.Context, claim NotificationClaim) error
}
