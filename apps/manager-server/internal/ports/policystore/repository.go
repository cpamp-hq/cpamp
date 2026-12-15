package policystore

import (
	"context"
	"errors"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/identity"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/resourcepolicy"
)

var (
	ErrNotFound          = errors.New("policy or binding not found")
	ErrRevisionConflict  = errors.New("policy or binding revision conflict")
	ErrRevisionOverflow  = errors.New("policy or binding revision overflow")
	ErrSupersededAPIKey  = errors.New("superseded APIKeyID cannot be bound or rebound")
	ErrPolicyInUse       = errors.New("policy is bound to one or more API keys or referenced by audit history")
	ErrPoolInUse         = errors.New("shared quota pool has members")
	ErrPoolLimitExceeded = errors.New("shared quota pool membership limit exceeded")
	ErrRuleIDRetired     = errors.New("rule ID was retired and cannot be reused")
)

// DeletePolicyCondition optionally guards DeletePolicy with CAS revision
// semantics. When ExpectedRevision is nil, deletion is unconditional (LWW).
type DeletePolicyCondition struct {
	ExpectedRevision *resourcepolicy.Revision
}

// DeletePoolCondition optionally guards DeletePool with CAS revision
// semantics. When ExpectedRevision is nil, deletion is unconditional (LWW).
type DeletePoolCondition struct {
	ExpectedRevision *resourcepolicy.Revision
}

// BindingCondition optionally guards UpsertBinding and UnbindAPIKey with CAS
// preconditions. When both fields are nil, mutations use LWW semantics.
//   - ExpectedRevision == 0 requires no existing binding (insert-only CAS);
//   - ExpectedRevision >= 1 requires an existing binding at that exact revision;
//   - ExpectedPolicyID requires an existing binding pointing to that policy.
type BindingCondition struct {
	ExpectedRevision *resourcepolicy.Revision
	ExpectedPolicyID *resourcepolicy.PolicyID
}

type Repository interface {
	CreatePolicy(context.Context, resourcepolicy.QuotaPolicy) error
	LoadPolicy(context.Context, resourcepolicy.PolicyID) (resourcepolicy.QuotaPolicy, error)
	ListPolicies(context.Context) ([]resourcepolicy.QuotaPolicy, error)
	ReplacePolicySpec(context.Context, resourcepolicy.PolicyID, resourcepolicy.Revision, resourcepolicy.PolicySpec, int64) (resourcepolicy.QuotaPolicy, error)
	UpdatePolicy(context.Context, resourcepolicy.PolicyID, resourcepolicy.Revision, string, resourcepolicy.PolicySpec, int64) (resourcepolicy.QuotaPolicy, error)
	SetPolicyState(context.Context, resourcepolicy.PolicyID, resourcepolicy.Revision, resourcepolicy.State, int64) (resourcepolicy.QuotaPolicy, error)
	DeletePolicy(context.Context, resourcepolicy.PolicyID, int64, ...DeletePolicyCondition) error
	ListRetiredRuleIDs(context.Context, resourcepolicy.PolicyID) ([]resourcepolicy.RuleID, error)
	CountBindingsByPolicy(context.Context, resourcepolicy.PolicyID) (int, error)
	BindAPIKey(context.Context, resourcepolicy.PolicyBinding) error
	UpsertBinding(context.Context, identity.APIKeyID, resourcepolicy.PolicyID, bool, int64, ...BindingCondition) (resourcepolicy.PolicyBinding, error)
	UnbindAPIKey(context.Context, identity.APIKeyID, int64, ...BindingCondition) error
	LoadBinding(context.Context, identity.APIKeyID) (resourcepolicy.PolicyBinding, error)
	RebindAPIKey(context.Context, identity.APIKeyID, resourcepolicy.Revision, resourcepolicy.PolicyID, int64) (resourcepolicy.PolicyBinding, error)
	SetBindingEnabled(context.Context, identity.APIKeyID, resourcepolicy.Revision, bool, int64) (resourcepolicy.PolicyBinding, error)

	LoadGlobalConfig(context.Context) (resourcepolicy.GlobalGovernanceConfig, error)
	UpdateGlobalConfig(context.Context, resourcepolicy.GlobalGovernanceConfig, *resourcepolicy.Revision, int64) (resourcepolicy.GlobalGovernanceConfig, error)

	CreatePool(context.Context, resourcepolicy.SharedQuotaPool) error
	LoadPool(context.Context, resourcepolicy.PoolID) (resourcepolicy.SharedQuotaPool, error)
	ListPools(context.Context) ([]resourcepolicy.SharedQuotaPool, error)
	UpdatePool(context.Context, resourcepolicy.PoolID, resourcepolicy.Revision, string, []resourcepolicy.QuotaRule, int64) (resourcepolicy.SharedQuotaPool, error)
	SetPoolState(context.Context, resourcepolicy.PoolID, resourcepolicy.Revision, resourcepolicy.State, int64) (resourcepolicy.SharedQuotaPool, error)
	DeletePool(context.Context, resourcepolicy.PoolID, int64, ...DeletePoolCondition) error
	ListRetiredPoolRuleIDs(context.Context, resourcepolicy.PoolID) ([]resourcepolicy.RuleID, error)
	AddPoolMember(context.Context, resourcepolicy.PoolID, identity.APIKeyID, int64) (resourcepolicy.PoolMembership, bool, error)
	RemovePoolMember(context.Context, resourcepolicy.PoolID, identity.APIKeyID, int64) error
	ListPoolMembers(context.Context, resourcepolicy.PoolID) ([]identity.APIKeyID, error)
	ListKeyPools(context.Context, identity.APIKeyID) ([]resourcepolicy.SharedQuotaPool, error)
	CountPoolMembers(context.Context, resourcepolicy.PoolID) (int, error)

	EnsureFirstUseAnchor(ctx context.Context, subjectType string, subjectID string, basis string, firstUsedAtMS int64, recordedAtMS int64) (int64, error)
}
