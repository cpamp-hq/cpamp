package governance

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	sqlitedecisions "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/adapters/sqlite/decisionstore"
	sqlitepolicies "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/adapters/sqlite/policystore"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/application/quotaevaluation"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/identity"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/resourcepolicy"
	decisionports "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/ports/decisionstore"
	policyports "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/ports/policystore"
)

var (
	ErrInvalidInput      = errors.New("invalid governance request")
	ErrNotFound          = errors.New("governance resource not found")
	ErrRevisionConflict  = errors.New("governance revision conflict")
	ErrPolicyInUse       = errors.New("governance policy is in use")
	ErrPoolInUse         = errors.New("governance shared quota pool has members")
	ErrPoolLimitExceeded = errors.New("governance shared quota pool limit exceeded")
	ErrRuleIDRetired     = errors.New("governance rule ID was retired and cannot be reused")
	ErrSupersededKey     = errors.New("superseded API key cannot be bound to a policy")
)

const (
	EnforcementStatusUnset       = "unset"
	EnforcementStatusPending     = "pending"
	EnforcementStatusDisabled    = "disabled"
	EnforcementStatusUnsupported = "unsupported"

	CoverageStatusComplete    = "complete"
	CoverageStatusIncomplete  = "incomplete"
	CoverageStatusUnknown     = "unknown"
	CoverageStatusUnavailable = "unavailable"
)

type Option func(*Service)

// WithClock overrides the service clock for deterministic testing.
func WithClock(now func() int64) Option {
	return func(s *Service) {
		if now != nil {
			s.now = now
		}
	}
}

// WithFreshnessProbe attaches a live collector freshness probe so
// GetKeyEffectivePolicy shares identical Watermark and soft-hold evaluation
// with PolicySnapshot.
func WithFreshnessProbe(probe quotaevaluation.UsageFreshnessProbe) Option {
	return func(s *Service) {
		s.freshnessProbe = probe
	}
}

type Service struct {
	db             *sql.DB
	policies       policyports.Repository
	decisions      decisionports.Repository
	freshnessProbe quotaevaluation.UsageFreshnessProbe
	now            func() int64
}

func New(db *sql.DB, opts ...Option) *Service {
	s := &Service{
		db:        db,
		policies:  sqlitepolicies.New(db),
		decisions: sqlitedecisions.New(db),
		now:       func() int64 { return time.Now().UnixMilli() },
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	return s
}

type WindowInput struct {
	Kind           resourcepolicy.WindowKind `json:"kind"`
	DurationMS     *int64                    `json:"durationMs,omitempty"`
	CalendarMonths *int64                    `json:"calendarMonths,omitempty"`
	AnchorAtMS     *int64                    `json:"anchorAtMs,omitempty"`
	Timezone       string                    `json:"timezone,omitempty"`
}

type QuotaRuleInput struct {
	ID            resourcepolicy.RuleID      `json:"id,omitempty"`
	Metric        resourcepolicy.Metric      `json:"metric"`
	Enforcement   resourcepolicy.Enforcement `json:"enforcement,omitempty"`
	Action        resourcepolicy.Action      `json:"action,omitempty"`
	Durability    resourcepolicy.Durability  `json:"durability,omitempty"`
	LimitValue    int64                      `json:"limitValue"`
	ModelSelector string                     `json:"modelSelector,omitempty"`
	Window        WindowInput                `json:"window"`
}

type ModelTrafficInput struct {
	RuleID        resourcepolicy.RuleID `json:"ruleId,omitempty"`
	Model         string                `json:"model"`
	RPM           int                   `json:"rpm,omitempty"`
	Burst         int                   `json:"burst,omitempty"`
	RPS           int                   `json:"rps,omitempty"`
	RPSBurst      int                   `json:"rpsBurst,omitempty"`
	MaxConcurrent int                   `json:"maxConcurrent,omitempty"`
}

type TrafficInput struct {
	RPM                 int                   `json:"rpm,omitempty"`
	Burst               int                   `json:"burst,omitempty"`
	RPS                 int                   `json:"rps,omitempty"`
	RPSBurst            int                   `json:"rpsBurst,omitempty"`
	MaxConcurrent       int                   `json:"maxConcurrent,omitempty"`
	MaxWSConnections    int                   `json:"maxWsConnections,omitempty"`
	MaxRequestBodyBytes int64                 `json:"maxRequestBodyBytes,omitempty"`
	QueueMaxDepth       int                   `json:"queueMaxDepth,omitempty"`
	QueueTimeoutMs      int                   `json:"queueTimeoutMs,omitempty"`
	RPMRuleID           resourcepolicy.RuleID `json:"rpmRuleId,omitempty"`
	RPSRuleID           resourcepolicy.RuleID `json:"rpsRuleId,omitempty"`
	ConcurrencyRuleID   resourcepolicy.RuleID `json:"concurrencyRuleId,omitempty"`
	WSConnectionsRuleID resourcepolicy.RuleID `json:"wsConnectionsRuleId,omitempty"`
	BodySizeRuleID      resourcepolicy.RuleID `json:"bodySizeRuleId,omitempty"`
	ModelLimits         []ModelTrafficInput   `json:"modelLimits,omitempty"`
}

type ModelAccessInput struct {
	RuleID               resourcepolicy.RuleID          `json:"ruleId,omitempty"`
	Mode                 resourcepolicy.ModelAccessMode `json:"mode"`
	Models               []string                       `json:"models"`
	DenyReservedPrefixes bool                           `json:"denyReservedPrefixes,omitempty"`
}

type IPAccessInput struct {
	RuleID resourcepolicy.RuleID       `json:"ruleId,omitempty"`
	Mode   resourcepolicy.IPAccessMode `json:"mode"`
	CIDRs  []string                    `json:"cidrs"`
}

type EndpointAccessInput struct {
	RuleID                     resourcepolicy.RuleID             `json:"ruleId,omitempty"`
	Mode                       resourcepolicy.EndpointAccessMode `json:"mode"`
	Protocols                  []string                          `json:"protocols,omitempty"`
	Endpoints                  []string                          `json:"endpoints,omitempty"`
	DenyUngovernedSpecialPaths bool                              `json:"denyUngovernedSpecialPaths,omitempty"`
}

type ScheduleWindowInput struct {
	Days        []int `json:"days"`
	StartMinute int   `json:"startMinute"`
	EndMinute   int   `json:"endMinute"`
}

type ScheduleAccessInput struct {
	RuleID   resourcepolicy.RuleID             `json:"ruleId,omitempty"`
	Mode     resourcepolicy.ScheduleAccessMode `json:"mode"`
	Timezone string                            `json:"timezone"`
	Windows  []ScheduleWindowInput             `json:"windows"`
}

type AnomalyIPBanInput struct {
	RuleID             resourcepolicy.RuleID `json:"ruleId,omitempty"`
	Enabled            bool                  `json:"enabled"`
	FailureThreshold   int                   `json:"failureThreshold"`
	WindowSeconds      int                   `json:"windowSeconds"`
	BanDurationSeconds int                   `json:"banDurationSeconds"`
	MaxTrackedIPs      int                   `json:"maxTrackedIps,omitempty"`
	ExemptCIDRs        []string              `json:"exemptCidrs,omitempty"`
}

type CreatePolicyRequest struct {
	Name           string                     `json:"name,omitempty"`
	Enforcement    resourcepolicy.Enforcement `json:"enforcement,omitempty"`
	Action         resourcepolicy.Action      `json:"action,omitempty"`
	Rules          []QuotaRuleInput           `json:"rules,omitempty"`
	Traffic        *TrafficInput              `json:"traffic,omitempty"`
	ModelAccess    *ModelAccessInput          `json:"modelAccess,omitempty"`
	IPAccess       *IPAccessInput             `json:"ipAccess,omitempty"`
	EndpointAccess *EndpointAccessInput       `json:"endpointAccess,omitempty"`
	ScheduleAccess *ScheduleAccessInput       `json:"scheduleAccess,omitempty"`
}

type UpdatePolicyRequest struct {
	ExpectedRevision resourcepolicy.Revision    `json:"expectedRevision"`
	Name             string                     `json:"name,omitempty"`
	Enforcement      resourcepolicy.Enforcement `json:"enforcement,omitempty"`
	Action           resourcepolicy.Action      `json:"action,omitempty"`
	Rules            []QuotaRuleInput           `json:"rules,omitempty"`
	Traffic          *TrafficInput              `json:"traffic,omitempty"`
	ModelAccess      *ModelAccessInput          `json:"modelAccess,omitempty"`
	IPAccess         *IPAccessInput             `json:"ipAccess,omitempty"`
	EndpointAccess   *EndpointAccessInput       `json:"endpointAccess,omitempty"`
	ScheduleAccess   *ScheduleAccessInput       `json:"scheduleAccess,omitempty"`
}

type SetPolicyStateRequest struct {
	ExpectedRevision resourcepolicy.Revision `json:"expectedRevision"`
	State            resourcepolicy.State    `json:"state"`
}

// BindKeyPolicyRequest binds or rebinds a canonical API key to a policy.
// When ExpectedBindingRevision and ExpectedPolicyID are both omitted, upsert
// uses last-write-wins (LWW) semantics. Supplying ExpectedBindingRevision
// (0 = expect currently unbound; >= 1 = expect exact revision) and/or
// ExpectedPolicyID enforces atomic CAS and returns ErrRevisionConflict (409)
// on mismatch.
type BindKeyPolicyRequest struct {
	PolicyID                resourcepolicy.PolicyID  `json:"policyId"`
	Enabled                 *bool                    `json:"enabled,omitempty"`
	ExpectedBindingRevision *resourcepolicy.Revision `json:"expectedBindingRevision,omitempty"`
	ExpectedPolicyID        *resourcepolicy.PolicyID `json:"expectedPolicyId,omitempty"`
}

// DeletePolicyOption configures optional CAS preconditions for DeletePolicy.
// When omitted, DeletePolicy uses unconditional (LWW) deletion semantics.
type DeletePolicyOption func(*policyports.DeletePolicyCondition)

// WithExpectedPolicyRevision guards DeletePolicy against concurrent updates
// by requiring the policy to be at exact revision rev (returns 409 on mismatch).
func WithExpectedPolicyRevision(rev resourcepolicy.Revision) DeletePolicyOption {
	return func(c *policyports.DeletePolicyCondition) {
		r := rev
		c.ExpectedRevision = &r
	}
}

// UnbindKeyPolicyOption configures optional CAS preconditions for UnbindKeyPolicy.
// When omitted, UnbindKeyPolicy uses unconditional (LWW) unbind semantics.
type UnbindKeyPolicyOption func(*policyports.BindingCondition)

// WithExpectedBindingRevision guards UnbindKeyPolicy by requiring the existing
// binding to be at exact revision rev (returns 409 on mismatch).
func WithExpectedBindingRevision(rev resourcepolicy.Revision) UnbindKeyPolicyOption {
	return func(c *policyports.BindingCondition) {
		r := rev
		c.ExpectedRevision = &r
	}
}

// WithExpectedBoundPolicyID guards UnbindKeyPolicy by requiring the existing
// binding to point to exact policyID (returns 409 on mismatch).
func WithExpectedBoundPolicyID(policyID resourcepolicy.PolicyID) UnbindKeyPolicyOption {
	return func(c *policyports.BindingCondition) {
		p := policyID
		c.ExpectedPolicyID = &p
	}
}

type PolicyView struct {
	ID             resourcepolicy.PolicyID    `json:"id"`
	Name           string                     `json:"name"`
	Revision       resourcepolicy.Revision    `json:"revision"`
	State          resourcepolicy.State       `json:"state"`
	Enforcement    resourcepolicy.Enforcement `json:"enforcement"`
	Action         resourcepolicy.Action      `json:"action"`
	Rules          []QuotaRuleView            `json:"rules"`
	Traffic        *TrafficView               `json:"traffic,omitempty"`
	ModelAccess    *ModelAccessView           `json:"modelAccess,omitempty"`
	IPAccess       *IPAccessView              `json:"ipAccess,omitempty"`
	EndpointAccess *EndpointAccessView        `json:"endpointAccess,omitempty"`
	ScheduleAccess *ScheduleAccessView        `json:"scheduleAccess,omitempty"`
	BoundKeyCount  int                        `json:"boundKeyCount"`
	CreatedAtMS    int64                      `json:"createdAtMs"`
	UpdatedAtMS    int64                      `json:"updatedAtMs"`
}

type QuotaRuleView struct {
	ID            resourcepolicy.RuleID      `json:"id,omitempty"`
	Metric        resourcepolicy.Metric      `json:"metric"`
	Enforcement   resourcepolicy.Enforcement `json:"enforcement,omitempty"`
	Action        resourcepolicy.Action      `json:"action,omitempty"`
	Durability    resourcepolicy.Durability  `json:"durability,omitempty"`
	LimitValue    int64                      `json:"limitValue"`
	ModelSelector string                     `json:"modelSelector,omitempty"`
	Window        WindowInput                `json:"window"`
}

type ModelTrafficView struct {
	RuleID        resourcepolicy.RuleID `json:"ruleId"`
	Model         string                `json:"model"`
	RPM           int                   `json:"rpm,omitempty"`
	Burst         int                   `json:"burst,omitempty"`
	RPS           int                   `json:"rps,omitempty"`
	RPSBurst      int                   `json:"rpsBurst,omitempty"`
	MaxConcurrent int                   `json:"maxConcurrent,omitempty"`
}

type TrafficView struct {
	RPM                 int                   `json:"rpm,omitempty"`
	Burst               int                   `json:"burst,omitempty"`
	RPS                 int                   `json:"rps,omitempty"`
	RPSBurst            int                   `json:"rpsBurst,omitempty"`
	MaxConcurrent       int                   `json:"maxConcurrent,omitempty"`
	MaxWSConnections    int                   `json:"maxWsConnections,omitempty"`
	MaxRequestBodyBytes int64                 `json:"maxRequestBodyBytes,omitempty"`
	QueueMaxDepth       int                   `json:"queueMaxDepth,omitempty"`
	QueueTimeoutMs      int                   `json:"queueTimeoutMs,omitempty"`
	RPMRuleID           resourcepolicy.RuleID `json:"rpmRuleId,omitempty"`
	RPSRuleID           resourcepolicy.RuleID `json:"rpsRuleId,omitempty"`
	ConcurrencyRuleID   resourcepolicy.RuleID `json:"concurrencyRuleId,omitempty"`
	WSConnectionsRuleID resourcepolicy.RuleID `json:"wsConnectionsRuleId,omitempty"`
	BodySizeRuleID      resourcepolicy.RuleID `json:"bodySizeRuleId,omitempty"`
	ModelLimits         []ModelTrafficView    `json:"modelLimits,omitempty"`
}

type ModelAccessView struct {
	RuleID               resourcepolicy.RuleID          `json:"ruleId"`
	Mode                 resourcepolicy.ModelAccessMode `json:"mode"`
	Models               []string                       `json:"models"`
	DenyReservedPrefixes bool                           `json:"denyReservedPrefixes"`
}

type IPAccessView struct {
	RuleID resourcepolicy.RuleID       `json:"ruleId"`
	Mode   resourcepolicy.IPAccessMode `json:"mode"`
	CIDRs  []string                    `json:"cidrs"`
}

type EndpointAccessView struct {
	RuleID                     resourcepolicy.RuleID             `json:"ruleId"`
	Mode                       resourcepolicy.EndpointAccessMode `json:"mode"`
	Protocols                  []string                          `json:"protocols,omitempty"`
	Endpoints                  []string                          `json:"endpoints,omitempty"`
	DenyUngovernedSpecialPaths bool                              `json:"denyUngovernedSpecialPaths,omitempty"`
}

type ScheduleAccessView struct {
	RuleID   resourcepolicy.RuleID             `json:"ruleId"`
	Mode     resourcepolicy.ScheduleAccessMode `json:"mode"`
	Timezone string                            `json:"timezone"`
	Windows  []ScheduleWindowInput             `json:"windows"`
}

type AnomalyIPBanView struct {
	RuleID             resourcepolicy.RuleID `json:"ruleId"`
	Enabled            bool                  `json:"enabled"`
	FailureThreshold   int                   `json:"failureThreshold"`
	WindowSeconds      int                   `json:"windowSeconds"`
	BanDurationSeconds int                   `json:"banDurationSeconds"`
	MaxTrackedIPs      int                   `json:"maxTrackedIps,omitempty"`
	ExemptCIDRs        []string              `json:"exemptCidrs,omitempty"`
}

type KeyBindingView struct {
	APIKeyID    identity.APIKeyID       `json:"apiKeyId"`
	PolicyID    resourcepolicy.PolicyID `json:"policyId"`
	Revision    resourcepolicy.Revision `json:"revision"`
	Enabled     bool                    `json:"enabled"`
	CreatedAtMS int64                   `json:"createdAtMs"`
	UpdatedAtMS int64                   `json:"updatedAtMs"`
}

type RestoreEpochView struct {
	RestoreEpoch       uint64 `json:"restoreEpoch"`
	GovernanceRevision int64  `json:"governanceRevision"`
	UpdatedAtMS        int64  `json:"updatedAtMs"`
	EnforcementStatus  string `json:"enforcementStatus"`
}

func (s *Service) ListPolicies(ctx context.Context) ([]PolicyView, error) {
	policies, err := s.policies.ListPolicies(ctx)
	if err != nil {
		return nil, mapPolicyError(err)
	}
	views := make([]PolicyView, 0, len(policies))
	for _, p := range policies {
		count, err := s.policies.CountBindingsByPolicy(ctx, p.ID)
		if err != nil {
			return nil, mapPolicyError(err)
		}
		views = append(views, toPolicyView(p, count))
	}
	return views, nil
}

func (s *Service) GetPolicy(ctx context.Context, rawID string) (PolicyView, error) {
	id, err := resourcepolicy.ParsePolicyID(rawID)
	if err != nil {
		return PolicyView{}, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	p, err := s.policies.LoadPolicy(ctx, id)
	if err != nil {
		return PolicyView{}, mapPolicyError(err)
	}
	count, err := s.policies.CountBindingsByPolicy(ctx, p.ID)
	if err != nil {
		return PolicyView{}, mapPolicyError(err)
	}
	return toPolicyView(p, count), nil
}

func (s *Service) CreatePolicy(ctx context.Context, req CreatePolicyRequest) (PolicyView, error) {
	name := strings.TrimSpace(req.Name)
	if err := resourcepolicy.ValidatePolicyName(name); err != nil {
		return PolicyView{}, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	spec, err := buildSpec(req.Enforcement, req.Action, req.Rules, req.Traffic, req.ModelAccess, req.IPAccess, req.EndpointAccess, req.ScheduleAccess, nil, nil, nil, nil, nil)
	if err != nil {
		return PolicyView{}, err
	}
	id, err := resourcepolicy.NewPolicyID()
	if err != nil {
		return PolicyView{}, err
	}
	nowMS := s.now()
	if nowMS <= 0 {
		nowMS = time.Now().UnixMilli()
	}
	policy := resourcepolicy.QuotaPolicy{
		ID:          id,
		Name:        name,
		Revision:    resourcepolicy.InitialRevision,
		State:       resourcepolicy.StateActive,
		PolicySpec:  spec,
		CreatedAtMS: nowMS,
		UpdatedAtMS: nowMS,
	}
	if err := policy.Validate(); err != nil {
		return PolicyView{}, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	if err := s.policies.CreatePolicy(ctx, policy); err != nil {
		return PolicyView{}, mapPolicyError(err)
	}
	return toPolicyView(policy, 0), nil
}

func (s *Service) UpdatePolicy(ctx context.Context, rawID string, req UpdatePolicyRequest) (PolicyView, error) {
	id, err := resourcepolicy.ParsePolicyID(rawID)
	if err != nil {
		return PolicyView{}, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	if req.ExpectedRevision < 1 {
		return PolicyView{}, fmt.Errorf("%w: expectedRevision must be >= 1", ErrInvalidInput)
	}
	name := strings.TrimSpace(req.Name)
	if err := resourcepolicy.ValidatePolicyName(name); err != nil {
		return PolicyView{}, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	current, err := s.policies.LoadPolicy(ctx, id)
	if err != nil {
		return PolicyView{}, mapPolicyError(err)
	}
	if current.Revision != req.ExpectedRevision {
		return PolicyView{}, ErrRevisionConflict
	}
	spec, err := buildSpec(req.Enforcement, req.Action, req.Rules, req.Traffic, req.ModelAccess, req.IPAccess, req.EndpointAccess, req.ScheduleAccess, current.Traffic, current.ModelAccess, current.IPAccess, current.EndpointAccess, current.ScheduleAccess)
	if err != nil {
		return PolicyView{}, err
	}
	nowMS := s.now()
	if nowMS <= 0 {
		nowMS = time.Now().UnixMilli()
	}
	updated, err := s.policies.UpdatePolicy(ctx, id, req.ExpectedRevision, name, spec, nowMS)
	if err != nil {
		return PolicyView{}, mapPolicyError(err)
	}
	count, err := s.policies.CountBindingsByPolicy(ctx, id)
	if err != nil {
		return PolicyView{}, mapPolicyError(err)
	}
	return toPolicyView(updated, count), nil
}

func (s *Service) SetPolicyState(ctx context.Context, rawID string, req SetPolicyStateRequest) (PolicyView, error) {
	id, err := resourcepolicy.ParsePolicyID(rawID)
	if err != nil {
		return PolicyView{}, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	if req.ExpectedRevision < 1 {
		return PolicyView{}, fmt.Errorf("%w: expectedRevision must be >= 1", ErrInvalidInput)
	}
	if req.State != resourcepolicy.StateActive && req.State != resourcepolicy.StateDisabled {
		return PolicyView{}, fmt.Errorf("%w: invalid state %q", ErrInvalidInput, req.State)
	}
	nowMS := s.now()
	if nowMS <= 0 {
		nowMS = time.Now().UnixMilli()
	}
	updated, err := s.policies.SetPolicyState(ctx, id, req.ExpectedRevision, req.State, nowMS)
	if err != nil {
		return PolicyView{}, mapPolicyError(err)
	}
	count, err := s.policies.CountBindingsByPolicy(ctx, id)
	if err != nil {
		return PolicyView{}, mapPolicyError(err)
	}
	return toPolicyView(updated, count), nil
}

func (s *Service) DeletePolicy(ctx context.Context, rawID string, opts ...DeletePolicyOption) error {
	id, err := resourcepolicy.ParsePolicyID(rawID)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	var cond policyports.DeletePolicyCondition
	for _, opt := range opts {
		if opt != nil {
			opt(&cond)
		}
	}
	if cond.ExpectedRevision != nil && *cond.ExpectedRevision < 1 {
		return fmt.Errorf("%w: expectedRevision must be >= 1", ErrInvalidInput)
	}
	nowMS := s.now()
	if nowMS <= 0 {
		nowMS = time.Now().UnixMilli()
	}
	if cond.ExpectedRevision != nil {
		return mapPolicyError(s.policies.DeletePolicy(ctx, id, nowMS, cond))
	}
	return mapPolicyError(s.policies.DeletePolicy(ctx, id, nowMS))
}

func (s *Service) BindKeyPolicy(ctx context.Context, rawKeyID string, req BindKeyPolicyRequest) (KeyBindingView, error) {
	keyID, err := identity.ParseAPIKeyID(rawKeyID)
	if err != nil {
		return KeyBindingView{}, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	policyID, err := resourcepolicy.ParsePolicyID(string(req.PolicyID))
	if err != nil {
		return KeyBindingView{}, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	var cond policyports.BindingCondition
	if req.ExpectedBindingRevision != nil {
		rev := *req.ExpectedBindingRevision
		cond.ExpectedRevision = &rev
	}
	if req.ExpectedPolicyID != nil {
		expectedPID, parseErr := resourcepolicy.ParsePolicyID(string(*req.ExpectedPolicyID))
		if parseErr != nil {
			return KeyBindingView{}, fmt.Errorf("%w: expectedPolicyId: %v", ErrInvalidInput, parseErr)
		}
		cond.ExpectedPolicyID = &expectedPID
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	nowMS := s.now()
	if nowMS <= 0 {
		nowMS = time.Now().UnixMilli()
	}
	var binding resourcepolicy.PolicyBinding
	if cond.ExpectedRevision != nil || cond.ExpectedPolicyID != nil {
		binding, err = s.policies.UpsertBinding(ctx, keyID, policyID, enabled, nowMS, cond)
	} else {
		binding, err = s.policies.UpsertBinding(ctx, keyID, policyID, enabled, nowMS)
	}
	if err != nil {
		return KeyBindingView{}, mapPolicyError(err)
	}
	return toKeyBindingView(binding), nil
}

func (s *Service) UnbindKeyPolicy(ctx context.Context, rawKeyID string, opts ...UnbindKeyPolicyOption) error {
	keyID, err := identity.ParseAPIKeyID(rawKeyID)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	var cond policyports.BindingCondition
	for _, opt := range opts {
		if opt != nil {
			opt(&cond)
		}
	}
	if cond.ExpectedRevision != nil && *cond.ExpectedRevision < 1 {
		return fmt.Errorf("%w: expectedBindingRevision must be >= 1", ErrInvalidInput)
	}
	if cond.ExpectedPolicyID != nil {
		expectedPID, parseErr := resourcepolicy.ParsePolicyID(string(*cond.ExpectedPolicyID))
		if parseErr != nil {
			return fmt.Errorf("%w: expectedPolicyId: %v", ErrInvalidInput, parseErr)
		}
		cond.ExpectedPolicyID = &expectedPID
	}
	nowMS := s.now()
	if nowMS <= 0 {
		nowMS = time.Now().UnixMilli()
	}
	if cond.ExpectedRevision != nil || cond.ExpectedPolicyID != nil {
		return mapPolicyError(s.policies.UnbindAPIKey(ctx, keyID, nowMS, cond))
	}
	return mapPolicyError(s.policies.UnbindAPIKey(ctx, keyID, nowMS))
}

// BumpRestoreEpoch atomically advances governance_policy_state.restore_epoch
// and increments governance_policy_state.revision inside a single write
// transaction so crash-durable request quota ledgers in Ingress rotate to a
// fresh epoch after an explicit historical backup restore cutover.
//
// When minRestoreEpoch is provided, at most one value may be supplied and it
// must satisfy 2 <= minRestoreEpoch <= math.MaxInt64; the new epoch is
// max(restore_epoch + 1, minRestoreEpoch), preserving strict monotonicity
// while supporting multi-epoch jumps when a restored SQLite backup lags behind
// an already-persisted Ingress durable ledger.
func (s *Service) BumpRestoreEpoch(ctx context.Context, minRestoreEpoch ...uint64) (RestoreEpochView, error) {
	if s == nil || s.db == nil {
		return RestoreEpochView{}, errors.New("governance database unavailable")
	}
	if len(minRestoreEpoch) > 1 {
		return RestoreEpochView{}, fmt.Errorf("%w: at most one minRestoreEpoch may be specified", ErrInvalidInput)
	}
	targetEpoch := int64(2)
	if len(minRestoreEpoch) == 1 {
		if minRestoreEpoch[0] < 2 || minRestoreEpoch[0] > math.MaxInt64 {
			return RestoreEpochView{}, fmt.Errorf("%w: minRestoreEpoch must be between 2 and %d", ErrInvalidInput, int64(math.MaxInt64))
		}
		targetEpoch = int64(minRestoreEpoch[0])
	}
	nowMS := s.now()
	if nowMS <= 0 {
		nowMS = time.Now().UnixMilli()
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return RestoreEpochView{}, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `insert into governance_policy_state (id, revision, restore_epoch, updated_at_ms)
		values (1, 2, ?, ?)
		on conflict(id) do update set
			revision = revision + 1,
			restore_epoch = case when restore_epoch + 1 > excluded.restore_epoch then restore_epoch + 1 else excluded.restore_epoch end,
			updated_at_ms = case when excluded.updated_at_ms > updated_at_ms then excluded.updated_at_ms else updated_at_ms end`,
		targetEpoch, nowMS); err != nil {
		return RestoreEpochView{}, fmt.Errorf("bump restore epoch: %w", err)
	}
	var restoreEpoch, revision, updatedAtMS int64
	if err := tx.QueryRowContext(ctx, `select restore_epoch, revision, updated_at_ms from governance_policy_state where id = 1`).
		Scan(&restoreEpoch, &revision, &updatedAtMS); err != nil {
		return RestoreEpochView{}, fmt.Errorf("read bumped restore epoch: %w", err)
	}
	if restoreEpoch < 1 || revision < 1 {
		return RestoreEpochView{}, errors.New("invalid governance_policy_state after restore_epoch bump")
	}
	if err := tx.Commit(); err != nil {
		return RestoreEpochView{}, err
	}
	return RestoreEpochView{
		RestoreEpoch:       uint64(restoreEpoch),
		GovernanceRevision: revision,
		UpdatedAtMS:        updatedAtMS,
		EnforcementStatus:  EnforcementStatusPending,
	}, nil
}

func buildQuotaRules(
	enforcement resourcepolicy.Enforcement,
	action resourcepolicy.Action,
	rulesIn []QuotaRuleInput,
) ([]resourcepolicy.QuotaRule, error) {
	rules := make([]resourcepolicy.QuotaRule, 0, len(rulesIn))
	for _, in := range rulesIn {
		ruleID := in.ID
		if ruleID == "" {
			generated, err := resourcepolicy.NewRuleID()
			if err != nil {
				return nil, err
			}
			ruleID = generated
		} else if err := ruleID.Validate(); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
		}
		ruleEnf := in.Enforcement
		if ruleEnf == "" {
			ruleEnf = enforcement
		}
		ruleAct := in.Action
		if ruleAct == "" {
			ruleAct = action
		}
		ruleDur := in.Durability
		if ruleDur == "" {
			ruleDur = resourcepolicy.DurabilityNone
		}
		modelSelector := ""
		if in.ModelSelector != "" {
			canonical, err := resourcepolicy.CanonicalizeRequestedModel(in.ModelSelector)
			if err != nil {
				return nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
			}
			modelSelector = canonical
		}
		rules = append(rules, resourcepolicy.QuotaRule{
			ID:            ruleID,
			Metric:        in.Metric,
			Enforcement:   ruleEnf,
			Action:        ruleAct,
			Durability:    ruleDur,
			LimitValue:    in.LimitValue,
			ModelSelector: modelSelector,
			Window: resourcepolicy.WindowSpec{
				Kind:           in.Window.Kind,
				DurationMS:     cloneInt64Ptr(in.Window.DurationMS),
				CalendarMonths: cloneInt64Ptr(in.Window.CalendarMonths),
				AnchorAtMS:     cloneInt64Ptr(in.Window.AnchorAtMS),
				Timezone:       in.Window.Timezone,
			},
		})
	}
	return rules, nil
}

func buildIPAccessSpec(in *IPAccessInput, existing *resourcepolicy.IPAccessSpec) (*resourcepolicy.IPAccessSpec, error) {
	if in == nil {
		return nil, nil
	}
	ruleID := in.RuleID
	if ruleID == "" {
		if existing != nil && existing.RuleID != "" {
			ruleID = existing.RuleID
		} else {
			generated, err := resourcepolicy.NewRuleID()
			if err != nil {
				return nil, err
			}
			ruleID = generated
		}
	} else if err := ruleID.Validate(); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	normalized, err := resourcepolicy.NormalizeIPAccessSpec(resourcepolicy.IPAccessSpec{
		RuleID: ruleID,
		Mode:   in.Mode,
		CIDRs:  in.CIDRs,
	})
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	return &normalized, nil
}

func buildEndpointAccessSpec(in *EndpointAccessInput, existing *resourcepolicy.EndpointAccessSpec) (*resourcepolicy.EndpointAccessSpec, error) {
	if in == nil {
		return nil, nil
	}
	ruleID := in.RuleID
	if ruleID == "" {
		if existing != nil && existing.RuleID != "" {
			ruleID = existing.RuleID
		} else {
			generated, err := resourcepolicy.NewRuleID()
			if err != nil {
				return nil, err
			}
			ruleID = generated
		}
	} else if err := ruleID.Validate(); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	normalized, err := resourcepolicy.NormalizeEndpointAccessSpec(resourcepolicy.EndpointAccessSpec{
		RuleID:                     ruleID,
		Mode:                       in.Mode,
		Protocols:                  in.Protocols,
		Endpoints:                  in.Endpoints,
		DenyUngovernedSpecialPaths: in.DenyUngovernedSpecialPaths,
	})
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	return &normalized, nil
}

func buildScheduleAccessSpec(in *ScheduleAccessInput, existing *resourcepolicy.ScheduleAccessSpec) (*resourcepolicy.ScheduleAccessSpec, error) {
	if in == nil {
		return nil, nil
	}
	ruleID := in.RuleID
	if ruleID == "" {
		if existing != nil && existing.RuleID != "" {
			ruleID = existing.RuleID
		} else {
			generated, err := resourcepolicy.NewRuleID()
			if err != nil {
				return nil, err
			}
			ruleID = generated
		}
	} else if err := ruleID.Validate(); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	windows := make([]resourcepolicy.ScheduleWindowSpec, len(in.Windows))
	for i, w := range in.Windows {
		windows[i] = resourcepolicy.ScheduleWindowSpec{
			Days:        append([]int(nil), w.Days...),
			StartMinute: w.StartMinute,
			EndMinute:   w.EndMinute,
		}
	}
	normalized, err := resourcepolicy.NormalizeScheduleAccessSpec(resourcepolicy.ScheduleAccessSpec{
		RuleID:   ruleID,
		Mode:     in.Mode,
		Timezone: in.Timezone,
		Windows:  windows,
	})
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	return &normalized, nil
}

func buildAnomalyIPBanSpec(in *AnomalyIPBanInput, existing *resourcepolicy.AnomalyIPBanSpec) (*resourcepolicy.AnomalyIPBanSpec, error) {
	if in == nil {
		return nil, nil
	}
	ruleID := in.RuleID
	if ruleID == "" {
		if existing != nil && existing.RuleID != "" {
			ruleID = existing.RuleID
		} else {
			generated, err := resourcepolicy.NewRuleID()
			if err != nil {
				return nil, err
			}
			ruleID = generated
		}
	} else if err := ruleID.Validate(); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	normalized, err := resourcepolicy.NormalizeAnomalyIPBanSpec(resourcepolicy.AnomalyIPBanSpec{
		RuleID:             ruleID,
		Enabled:            in.Enabled,
		FailureThreshold:   in.FailureThreshold,
		WindowSeconds:      in.WindowSeconds,
		BanDurationSeconds: in.BanDurationSeconds,
		MaxTrackedIPs:      in.MaxTrackedIPs,
		ExemptCIDRs:        in.ExemptCIDRs,
	})
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	return &normalized, nil
}

func buildSpec(
	enforcement resourcepolicy.Enforcement,
	action resourcepolicy.Action,
	rulesIn []QuotaRuleInput,
	trafficIn *TrafficInput,
	modelAccessIn *ModelAccessInput,
	ipAccessIn *IPAccessInput,
	endpointAccessIn *EndpointAccessInput,
	scheduleAccessIn *ScheduleAccessInput,
	existingTraffic *resourcepolicy.TrafficSpec,
	existingModelAccess *resourcepolicy.ModelAccessSpec,
	existingIPAccess *resourcepolicy.IPAccessSpec,
	existingEndpointAccess *resourcepolicy.EndpointAccessSpec,
	existingScheduleAccess *resourcepolicy.ScheduleAccessSpec,
) (resourcepolicy.PolicySpec, error) {
	if enforcement == "" {
		enforcement = resourcepolicy.EnforcementObserved
	}
	if action == "" {
		action = resourcepolicy.ActionNotify
	}
	rules, err := buildQuotaRules(enforcement, action, rulesIn)
	if err != nil {
		return resourcepolicy.PolicySpec{}, err
	}
	var traffic *resourcepolicy.TrafficSpec
	if trafficIn != nil {
		existingByModel := make(map[string]resourcepolicy.RuleID)
		if existingTraffic != nil {
			for _, ml := range existingTraffic.ModelLimits {
				existingByModel[ml.Model] = ml.RuleID
			}
		}
		var modelLimits []resourcepolicy.ModelTrafficSpec
		if len(trafficIn.ModelLimits) > 0 {
			modelLimits = make([]resourcepolicy.ModelTrafficSpec, 0, len(trafficIn.ModelLimits))
			for _, ml := range trafficIn.ModelLimits {
				canonicalModel, err := resourcepolicy.CanonicalizeRequestedModel(ml.Model)
				if err != nil {
					return resourcepolicy.PolicySpec{}, fmt.Errorf("%w: %v", ErrInvalidInput, err)
				}
				ruleID := ml.RuleID
				if ruleID == "" {
					if prevID, ok := existingByModel[canonicalModel]; ok && prevID != "" {
						ruleID = prevID
					} else {
						generated, genErr := resourcepolicy.NewRuleID()
						if genErr != nil {
							return resourcepolicy.PolicySpec{}, genErr
						}
						ruleID = generated
					}
				} else if err := ruleID.Validate(); err != nil {
					return resourcepolicy.PolicySpec{}, fmt.Errorf("%w: %v", ErrInvalidInput, err)
				}
				normML, err := resourcepolicy.NormalizeModelTrafficSpec(resourcepolicy.ModelTrafficSpec{
					RuleID:        ruleID,
					Model:         canonicalModel,
					RPM:           ml.RPM,
					Burst:         ml.Burst,
					RPS:           ml.RPS,
					RPSBurst:      ml.RPSBurst,
					MaxConcurrent: ml.MaxConcurrent,
				})
				if err != nil {
					return resourcepolicy.PolicySpec{}, fmt.Errorf("%w: %v", ErrInvalidInput, err)
				}
				modelLimits = append(modelLimits, normML)
			}
		}
		spec := &resourcepolicy.TrafficSpec{
			RPM:                 trafficIn.RPM,
			Burst:               trafficIn.Burst,
			RPS:                 trafficIn.RPS,
			RPSBurst:            trafficIn.RPSBurst,
			MaxConcurrent:       trafficIn.MaxConcurrent,
			MaxWSConnections:    trafficIn.MaxWSConnections,
			MaxRequestBodyBytes: trafficIn.MaxRequestBodyBytes,
			QueueMaxDepth:       trafficIn.QueueMaxDepth,
			QueueTimeoutMs:      trafficIn.QueueTimeoutMs,
			RPMRuleID:           trafficIn.RPMRuleID,
			RPSRuleID:           trafficIn.RPSRuleID,
			ConcurrencyRuleID:   trafficIn.ConcurrencyRuleID,
			WSConnectionsRuleID: trafficIn.WSConnectionsRuleID,
			BodySizeRuleID:      trafficIn.BodySizeRuleID,
			ModelLimits:         modelLimits,
		}
		if spec.HasLimits() {
			if spec.RPM > 0 && spec.RPMRuleID == "" {
				if existingTraffic != nil && existingTraffic.RPMRuleID != "" {
					spec.RPMRuleID = existingTraffic.RPMRuleID
				} else {
					id, err := resourcepolicy.NewRuleID()
					if err != nil {
						return resourcepolicy.PolicySpec{}, err
					}
					spec.RPMRuleID = id
				}
			}
			if spec.RPS > 0 && spec.RPSRuleID == "" {
				if existingTraffic != nil && existingTraffic.RPSRuleID != "" {
					spec.RPSRuleID = existingTraffic.RPSRuleID
				} else {
					id, err := resourcepolicy.NewRuleID()
					if err != nil {
						return resourcepolicy.PolicySpec{}, err
					}
					spec.RPSRuleID = id
				}
			}
			if spec.MaxConcurrent > 0 && spec.ConcurrencyRuleID == "" {
				if existingTraffic != nil && existingTraffic.ConcurrencyRuleID != "" {
					spec.ConcurrencyRuleID = existingTraffic.ConcurrencyRuleID
				} else {
					id, err := resourcepolicy.NewRuleID()
					if err != nil {
						return resourcepolicy.PolicySpec{}, err
					}
					spec.ConcurrencyRuleID = id
				}
			}
			if spec.MaxWSConnections > 0 && spec.WSConnectionsRuleID == "" {
				if existingTraffic != nil && existingTraffic.WSConnectionsRuleID != "" {
					spec.WSConnectionsRuleID = existingTraffic.WSConnectionsRuleID
				} else {
					id, err := resourcepolicy.NewRuleID()
					if err != nil {
						return resourcepolicy.PolicySpec{}, err
					}
					spec.WSConnectionsRuleID = id
				}
			}
			if spec.MaxRequestBodyBytes > 0 && spec.BodySizeRuleID == "" {
				if existingTraffic != nil && existingTraffic.BodySizeRuleID != "" {
					spec.BodySizeRuleID = existingTraffic.BodySizeRuleID
				} else {
					id, err := resourcepolicy.NewRuleID()
					if err != nil {
						return resourcepolicy.PolicySpec{}, err
					}
					spec.BodySizeRuleID = id
				}
			}
		}
		if err := spec.Validate(); err != nil {
			return resourcepolicy.PolicySpec{}, fmt.Errorf("%w: %v", ErrInvalidInput, err)
		}
		if spec.HasLimits() || len(spec.RuleIDs()) > 0 {
			traffic = spec
		}
	}
	var modelAccess *resourcepolicy.ModelAccessSpec
	if modelAccessIn != nil {
		ruleID := modelAccessIn.RuleID
		if ruleID == "" {
			if existingModelAccess != nil && existingModelAccess.RuleID != "" {
				ruleID = existingModelAccess.RuleID
			} else {
				generated, err := resourcepolicy.NewRuleID()
				if err != nil {
					return resourcepolicy.PolicySpec{}, err
				}
				ruleID = generated
			}
		} else if err := ruleID.Validate(); err != nil {
			return resourcepolicy.PolicySpec{}, fmt.Errorf("%w: %v", ErrInvalidInput, err)
		}
		models := make([]string, len(modelAccessIn.Models))
		copy(models, modelAccessIn.Models)
		ma := &resourcepolicy.ModelAccessSpec{
			RuleID:               ruleID,
			Mode:                 modelAccessIn.Mode,
			Models:               models,
			DenyReservedPrefixes: modelAccessIn.DenyReservedPrefixes,
		}
		if err := ma.Validate(); err != nil {
			return resourcepolicy.PolicySpec{}, fmt.Errorf("%w: %v", ErrInvalidInput, err)
		}
		modelAccess = ma
	}
	ipAccess, err := buildIPAccessSpec(ipAccessIn, existingIPAccess)
	if err != nil {
		return resourcepolicy.PolicySpec{}, err
	}
	endpointAccess, err := buildEndpointAccessSpec(endpointAccessIn, existingEndpointAccess)
	if err != nil {
		return resourcepolicy.PolicySpec{}, err
	}
	scheduleAccess, err := buildScheduleAccessSpec(scheduleAccessIn, existingScheduleAccess)
	if err != nil {
		return resourcepolicy.PolicySpec{}, err
	}
	spec := resourcepolicy.PolicySpec{
		Enforcement:    enforcement,
		Action:         action,
		Rules:          rules,
		Traffic:        traffic,
		ModelAccess:    modelAccess,
		IPAccess:       ipAccess,
		EndpointAccess: endpointAccess,
		ScheduleAccess: scheduleAccess,
	}
	if err := spec.Validate(); err != nil {
		return resourcepolicy.PolicySpec{}, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	return spec, nil
}

func cloneInt64Ptr(v *int64) *int64 {
	if v == nil {
		return nil
	}
	cp := *v
	return &cp
}

func mapPolicyError(err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, policyports.ErrNotFound):
		return ErrNotFound
	case errors.Is(err, policyports.ErrRevisionConflict):
		return ErrRevisionConflict
	case errors.Is(err, policyports.ErrPolicyInUse):
		return fmt.Errorf("%w: %v", ErrPolicyInUse, err)
	case errors.Is(err, policyports.ErrPoolInUse):
		return fmt.Errorf("%w: %v", ErrPoolInUse, err)
	case errors.Is(err, policyports.ErrPoolLimitExceeded):
		return fmt.Errorf("%w: %v", ErrPoolLimitExceeded, err)
	case errors.Is(err, policyports.ErrRuleIDRetired):
		return fmt.Errorf("%w: %v", ErrRuleIDRetired, err)
	case errors.Is(err, policyports.ErrSupersededAPIKey):
		return ErrSupersededKey
	case errors.Is(err, resourcepolicy.ErrInvalidPolicy),
		errors.Is(err, resourcepolicy.ErrInvalidBinding),
		errors.Is(err, resourcepolicy.ErrInvalidPolicyID),
		errors.Is(err, resourcepolicy.ErrInvalidPoolID),
		errors.Is(err, resourcepolicy.ErrInvalidRuleID),
		errors.Is(err, identity.ErrInvalidAPIKeyID):
		return fmt.Errorf("%w: %v", ErrInvalidInput, err)
	default:
		return err
	}
}

func toQuotaRuleViews(rules []resourcepolicy.QuotaRule, defaultEnf resourcepolicy.Enforcement, defaultAct resourcepolicy.Action) []QuotaRuleView {
	out := make([]QuotaRuleView, 0, len(rules))
	for _, r := range rules {
		out = append(out, QuotaRuleView{
			ID:            r.ID,
			Metric:        r.Metric,
			Enforcement:   r.EffectiveEnforcement(defaultEnf),
			Action:        r.EffectiveAction(defaultAct),
			Durability:    r.EffectiveDurability(),
			LimitValue:    r.LimitValue,
			ModelSelector: r.ModelSelector,
			Window: WindowInput{
				Kind:           r.Window.Kind,
				DurationMS:     cloneInt64Ptr(r.Window.DurationMS),
				CalendarMonths: cloneInt64Ptr(r.Window.CalendarMonths),
				AnchorAtMS:     cloneInt64Ptr(r.Window.AnchorAtMS),
				Timezone:       r.Window.Timezone,
			},
		})
	}
	return out
}

func toPolicyView(p resourcepolicy.QuotaPolicy, boundKeyCount int) PolicyView {
	return PolicyView{
		ID:             p.ID,
		Name:           p.Name,
		Revision:       p.Revision,
		State:          p.State,
		Enforcement:    p.Enforcement,
		Action:         p.Action,
		Rules:          toQuotaRuleViews(p.Rules, p.Enforcement, p.Action),
		Traffic:        toTrafficView(p.Traffic),
		ModelAccess:    toModelAccessView(p.ModelAccess),
		IPAccess:       toIPAccessView(p.IPAccess),
		EndpointAccess: toEndpointAccessView(p.EndpointAccess),
		ScheduleAccess: toScheduleAccessView(p.ScheduleAccess),
		BoundKeyCount:  boundKeyCount,
		CreatedAtMS:    p.CreatedAtMS,
		UpdatedAtMS:    p.UpdatedAtMS,
	}
}

func toTrafficView(t *resourcepolicy.TrafficSpec) *TrafficView {
	if t == nil || t.IsZero() {
		return nil
	}
	var modelLimits []ModelTrafficView
	if len(t.ModelLimits) > 0 {
		modelLimits = make([]ModelTrafficView, len(t.ModelLimits))
		for i, ml := range t.ModelLimits {
			modelLimits[i] = ModelTrafficView{
				RuleID:        ml.RuleID,
				Model:         ml.Model,
				RPM:           ml.RPM,
				Burst:         ml.Burst,
				RPS:           ml.RPS,
				RPSBurst:      ml.RPSBurst,
				MaxConcurrent: ml.MaxConcurrent,
			}
		}
	}
	return &TrafficView{
		RPM:                 t.RPM,
		Burst:               t.Burst,
		RPS:                 t.RPS,
		RPSBurst:            t.RPSBurst,
		MaxConcurrent:       t.MaxConcurrent,
		MaxWSConnections:    t.MaxWSConnections,
		MaxRequestBodyBytes: t.MaxRequestBodyBytes,
		QueueMaxDepth:       t.QueueMaxDepth,
		QueueTimeoutMs:      t.QueueTimeoutMs,
		RPMRuleID:           t.RPMRuleID,
		RPSRuleID:           t.RPSRuleID,
		ConcurrencyRuleID:   t.ConcurrencyRuleID,
		WSConnectionsRuleID: t.WSConnectionsRuleID,
		BodySizeRuleID:      t.BodySizeRuleID,
		ModelLimits:         modelLimits,
	}
}

func toModelAccessView(m *resourcepolicy.ModelAccessSpec) *ModelAccessView {
	if m == nil {
		return nil
	}
	models := make([]string, len(m.Models))
	copy(models, m.Models)
	return &ModelAccessView{
		RuleID:               m.RuleID,
		Mode:                 m.Mode,
		Models:               models,
		DenyReservedPrefixes: m.DenyReservedPrefixes,
	}
}

func toIPAccessView(ip *resourcepolicy.IPAccessSpec) *IPAccessView {
	if ip == nil {
		return nil
	}
	cidrs := make([]string, len(ip.CIDRs))
	copy(cidrs, ip.CIDRs)
	return &IPAccessView{
		RuleID: ip.RuleID,
		Mode:   ip.Mode,
		CIDRs:  cidrs,
	}
}

func toEndpointAccessView(ep *resourcepolicy.EndpointAccessSpec) *EndpointAccessView {
	if ep == nil {
		return nil
	}
	out := &EndpointAccessView{
		RuleID:                     ep.RuleID,
		Mode:                       ep.Mode,
		DenyUngovernedSpecialPaths: ep.DenyUngovernedSpecialPaths,
	}
	if len(ep.Protocols) > 0 {
		out.Protocols = append([]string{}, ep.Protocols...)
	}
	if len(ep.Endpoints) > 0 {
		out.Endpoints = append([]string{}, ep.Endpoints...)
	}
	return out
}

func toScheduleAccessView(sa *resourcepolicy.ScheduleAccessSpec) *ScheduleAccessView {
	if sa == nil {
		return nil
	}
	windows := make([]ScheduleWindowInput, len(sa.Windows))
	for i, w := range sa.Windows {
		windows[i] = ScheduleWindowInput{
			Days:        append([]int(nil), w.Days...),
			StartMinute: w.StartMinute,
			EndMinute:   w.EndMinute,
		}
	}
	return &ScheduleAccessView{
		RuleID:   sa.RuleID,
		Mode:     sa.Mode,
		Timezone: sa.Timezone,
		Windows:  windows,
	}
}

func toAnomalyIPBanView(ab *resourcepolicy.AnomalyIPBanSpec) *AnomalyIPBanView {
	if ab == nil {
		return nil
	}
	out := &AnomalyIPBanView{
		RuleID:             ab.RuleID,
		Enabled:            ab.Enabled,
		FailureThreshold:   ab.FailureThreshold,
		WindowSeconds:      ab.WindowSeconds,
		BanDurationSeconds: ab.BanDurationSeconds,
		MaxTrackedIPs:      ab.MaxTrackedIPs,
	}
	if len(ab.ExemptCIDRs) > 0 {
		out.ExemptCIDRs = append([]string{}, ab.ExemptCIDRs...)
	}
	return out
}

func toKeyBindingView(b resourcepolicy.PolicyBinding) KeyBindingView {
	return KeyBindingView{
		APIKeyID:    b.APIKeyID,
		PolicyID:    b.PolicyID,
		Revision:    b.Revision,
		Enabled:     b.Enabled,
		CreatedAtMS: b.CreatedAtMS,
		UpdatedAtMS: b.UpdatedAtMS,
	}
}
