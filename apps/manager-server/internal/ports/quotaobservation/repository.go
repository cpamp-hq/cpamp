package quotaobservation

import (
	"context"
	"errors"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/identity"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/resourcepolicy"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/ports/identityprojection"
)

// ErrSourceIncomplete reports that projected usage evidence within the
// requested observation window lacks its backing raw usage_events row.
var ErrSourceIncomplete = errors.New("quota observation source incomplete")

// ErrModelEvidenceIncomplete reports that projected usage evidence lacks
// canonicalizable requested_model metadata when evaluating a model-scoped rule.
var ErrModelEvidenceIncomplete = errors.New("quota observation model evidence incomplete")

// Source contains only immutable provenance needed by the shadow evaluator.
type Source struct {
	ID             int64
	EventHash      string
	TimestampMS    int64
	RequestedModel string
}

type ProjectionState struct {
	SchemaVersion        int
	Status               string
	LastProcessedEventID int64
	BindingRevision      int64
}

type Observation struct {
	Count              int64
	TokenSum           *int64
	TokenIncomplete    bool
	ModelIncomplete    bool
	IdentityIncomplete bool
	Overflow           bool
}

// View's methods all read the same SQLite snapshot. The callback ends before
// any decision append, so retries never hold a read transaction while writing.
type View interface {
	Source(context.Context, int64) (Source, error)
	State(context.Context) (ProjectionState, error)
	Projection(context.Context, int64) (*identityprojection.UsageIdentityProjection, error)
	Binding(context.Context, identity.APIKeyID) (*resourcepolicy.PolicyBinding, error)
	Policy(context.Context, resourcepolicy.PolicyID) (resourcepolicy.QuotaPolicy, error)
	HasIncompleteCoverageDays(ctx context.Context, windowStartMS, windowEndMS int64) (bool, error)
	HasArchiveDeletedCoverage(ctx context.Context, windowStartMS, windowEndMS int64) (bool, error)
	Observe(context.Context, identity.APIKeyID, resourcepolicy.Metric, int64, int64, int64) (Observation, error)
	ObserveModel(context.Context, identity.APIKeyID, resourcepolicy.Metric, string, int64, int64, int64) (Observation, error)
	ResolveFirstUseAnchor(ctx context.Context, id identity.APIKeyID, modelSelector string, highWater int64) (int64, bool, error)
}

type Repository interface {
	WithSnapshot(context.Context, func(View) error) error
}
