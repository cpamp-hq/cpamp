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
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/identity"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/resourcepolicy"
	decisionports "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/ports/decisionstore"
	policyports "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/ports/policystore"
)

var (
	ErrInvalidInput     = errors.New("invalid governance request")
	ErrNotFound         = errors.New("governance resource not found")
	ErrRevisionConflict = errors.New("governance revision conflict")
	ErrPolicyInUse      = errors.New("governance policy is in use")
	ErrRuleIDRetired    = errors.New("governance rule ID was retired and cannot be reused")
	ErrSupersededKey    = errors.New("superseded API key cannot be bound to a policy")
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

type Service struct {
	db        *sql.DB
	policies  policyports.Repository
	decisions decisionports.Repository
	now       func() int64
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
	ID          resourcepolicy.RuleID      `json:"id,omitempty"`
	Metric      resourcepolicy.Metric      `json:"metric"`
	Enforcement resourcepolicy.Enforcement `json:"enforcement,omitempty"`
	Action      resourcepolicy.Action      `json:"action,omitempty"`
	Durability  resourcepolicy.Durability  `json:"durability,omitempty"`
	LimitValue  int64                      `json:"limitValue"`
	Window      WindowInput                `json:"window"`
}

type TrafficInput struct {
	RPM                 int                   `json:"rpm,omitempty"`
	Burst               int                   `json:"burst,omitempty"`
	MaxConcurrent       int                   `json:"maxConcurrent,omitempty"`
	MaxRequestBodyBytes int64                 `json:"maxRequestBodyBytes,omitempty"`
	RPMRuleID           resourcepolicy.RuleID `json:"rpmRuleId,omitempty"`
	ConcurrencyRuleID   resourcepolicy.RuleID `json:"concurrencyRuleId,omitempty"`
	BodySizeRuleID      resourcepolicy.RuleID `json:"bodySizeRuleId,omitempty"`
}

type ModelAccessInput struct {
	RuleID               resourcepolicy.RuleID          `json:"ruleId,omitempty"`
	Mode                 resourcepolicy.ModelAccessMode `json:"mode"`
	Models               []string                       `json:"models"`
	DenyReservedPrefixes bool                           `json:"denyReservedPrefixes,omitempty"`
}

type CreatePolicyRequest struct {
	Name        string                     `json:"name,omitempty"`
	Enforcement resourcepolicy.Enforcement `json:"enforcement,omitempty"`
	Action      resourcepolicy.Action      `json:"action,omitempty"`
	Rules       []QuotaRuleInput           `json:"rules,omitempty"`
	Traffic     *TrafficInput              `json:"traffic,omitempty"`
	ModelAccess *ModelAccessInput          `json:"modelAccess,omitempty"`
}

type UpdatePolicyRequest struct {
	ExpectedRevision resourcepolicy.Revision    `json:"expectedRevision"`
	Name             string                     `json:"name,omitempty"`
	Enforcement      resourcepolicy.Enforcement `json:"enforcement,omitempty"`
	Action           resourcepolicy.Action      `json:"action,omitempty"`
	Rules            []QuotaRuleInput           `json:"rules,omitempty"`
	Traffic          *TrafficInput              `json:"traffic,omitempty"`
	ModelAccess      *ModelAccessInput          `json:"modelAccess,omitempty"`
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
	ID            resourcepolicy.PolicyID    `json:"id"`
	Name          string                     `json:"name"`
	Revision      resourcepolicy.Revision    `json:"revision"`
	State         resourcepolicy.State       `json:"state"`
	Enforcement   resourcepolicy.Enforcement `json:"enforcement"`
	Action        resourcepolicy.Action      `json:"action"`
	Rules         []QuotaRuleView            `json:"rules"`
	Traffic       *TrafficView               `json:"traffic,omitempty"`
	ModelAccess   *ModelAccessView           `json:"modelAccess,omitempty"`
	BoundKeyCount int                        `json:"boundKeyCount"`
	CreatedAtMS   int64                      `json:"createdAtMs"`
	UpdatedAtMS   int64                      `json:"updatedAtMs"`
}

type QuotaRuleView struct {
	ID          resourcepolicy.RuleID      `json:"id,omitempty"`
	Metric      resourcepolicy.Metric      `json:"metric"`
	Enforcement resourcepolicy.Enforcement `json:"enforcement,omitempty"`
	Action      resourcepolicy.Action      `json:"action,omitempty"`
	Durability  resourcepolicy.Durability  `json:"durability,omitempty"`
	LimitValue  int64                      `json:"limitValue"`
	Window      WindowInput                `json:"window"`
}

type TrafficView struct {
	RPM                 int                   `json:"rpm,omitempty"`
	Burst               int                   `json:"burst,omitempty"`
	MaxConcurrent       int                   `json:"maxConcurrent,omitempty"`
	MaxRequestBodyBytes int64                 `json:"maxRequestBodyBytes,omitempty"`
	RPMRuleID           resourcepolicy.RuleID `json:"rpmRuleId,omitempty"`
	ConcurrencyRuleID   resourcepolicy.RuleID `json:"concurrencyRuleId,omitempty"`
	BodySizeRuleID      resourcepolicy.RuleID `json:"bodySizeRuleId,omitempty"`
}

type ModelAccessView struct {
	RuleID               resourcepolicy.RuleID          `json:"ruleId"`
	Mode                 resourcepolicy.ModelAccessMode `json:"mode"`
	Models               []string                       `json:"models"`
	DenyReservedPrefixes bool                           `json:"denyReservedPrefixes"`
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
	spec, err := buildSpec(req.Enforcement, req.Action, req.Rules, req.Traffic, req.ModelAccess, nil, nil)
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
	spec, err := buildSpec(req.Enforcement, req.Action, req.Rules, req.Traffic, req.ModelAccess, current.Traffic, current.ModelAccess)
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

func buildSpec(
	enforcement resourcepolicy.Enforcement,
	action resourcepolicy.Action,
	rulesIn []QuotaRuleInput,
	trafficIn *TrafficInput,
	modelAccessIn *ModelAccessInput,
	existingTraffic *resourcepolicy.TrafficSpec,
	existingModelAccess *resourcepolicy.ModelAccessSpec,
) (resourcepolicy.PolicySpec, error) {
	if enforcement == "" {
		enforcement = resourcepolicy.EnforcementObserved
	}
	if action == "" {
		action = resourcepolicy.ActionNotify
	}
	rules := make([]resourcepolicy.QuotaRule, 0, len(rulesIn))
	for _, in := range rulesIn {
		ruleID := in.ID
		if ruleID == "" {
			generated, err := resourcepolicy.NewRuleID()
			if err != nil {
				return resourcepolicy.PolicySpec{}, err
			}
			ruleID = generated
		} else if err := ruleID.Validate(); err != nil {
			return resourcepolicy.PolicySpec{}, fmt.Errorf("%w: %v", ErrInvalidInput, err)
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
		rules = append(rules, resourcepolicy.QuotaRule{
			ID:          ruleID,
			Metric:      in.Metric,
			Enforcement: ruleEnf,
			Action:      ruleAct,
			Durability:  ruleDur,
			LimitValue:  in.LimitValue,
			Window: resourcepolicy.WindowSpec{
				Kind:           in.Window.Kind,
				DurationMS:     cloneInt64Ptr(in.Window.DurationMS),
				CalendarMonths: cloneInt64Ptr(in.Window.CalendarMonths),
				AnchorAtMS:     cloneInt64Ptr(in.Window.AnchorAtMS),
				Timezone:       in.Window.Timezone,
			},
		})
	}
	var traffic *resourcepolicy.TrafficSpec
	if trafficIn != nil {
		spec := &resourcepolicy.TrafficSpec{
			RPM:                 trafficIn.RPM,
			Burst:               trafficIn.Burst,
			MaxConcurrent:       trafficIn.MaxConcurrent,
			MaxRequestBodyBytes: trafficIn.MaxRequestBodyBytes,
			RPMRuleID:           trafficIn.RPMRuleID,
			ConcurrencyRuleID:   trafficIn.ConcurrencyRuleID,
			BodySizeRuleID:      trafficIn.BodySizeRuleID,
		}
		if err := spec.Validate(); err != nil {
			return resourcepolicy.PolicySpec{}, fmt.Errorf("%w: %v", ErrInvalidInput, err)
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
			traffic = spec
		} else if len(spec.RuleIDs()) > 0 {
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
	spec := resourcepolicy.PolicySpec{
		Enforcement: enforcement,
		Action:      action,
		Rules:       rules,
		Traffic:     traffic,
		ModelAccess: modelAccess,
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
	case errors.Is(err, policyports.ErrRuleIDRetired):
		return fmt.Errorf("%w: %v", ErrRuleIDRetired, err)
	case errors.Is(err, policyports.ErrSupersededAPIKey):
		return ErrSupersededKey
	case errors.Is(err, resourcepolicy.ErrInvalidPolicy),
		errors.Is(err, resourcepolicy.ErrInvalidBinding),
		errors.Is(err, resourcepolicy.ErrInvalidPolicyID),
		errors.Is(err, resourcepolicy.ErrInvalidRuleID),
		errors.Is(err, identity.ErrInvalidAPIKeyID):
		return fmt.Errorf("%w: %v", ErrInvalidInput, err)
	default:
		return err
	}
}

func toPolicyView(p resourcepolicy.QuotaPolicy, boundKeyCount int) PolicyView {
	rules := make([]QuotaRuleView, 0, len(p.Rules))
	for _, r := range p.Rules {
		rules = append(rules, QuotaRuleView{
			ID:          r.ID,
			Metric:      r.Metric,
			Enforcement: r.EffectiveEnforcement(p.Enforcement),
			Action:      r.EffectiveAction(p.Action),
			Durability:  r.EffectiveDurability(),
			LimitValue:  r.LimitValue,
			Window: WindowInput{
				Kind:           r.Window.Kind,
				DurationMS:     cloneInt64Ptr(r.Window.DurationMS),
				CalendarMonths: cloneInt64Ptr(r.Window.CalendarMonths),
				AnchorAtMS:     cloneInt64Ptr(r.Window.AnchorAtMS),
				Timezone:       r.Window.Timezone,
			},
		})
	}
	return PolicyView{
		ID:            p.ID,
		Name:          p.Name,
		Revision:      p.Revision,
		State:         p.State,
		Enforcement:   p.Enforcement,
		Action:        p.Action,
		Rules:         rules,
		Traffic:       toTrafficView(p.Traffic),
		ModelAccess:   toModelAccessView(p.ModelAccess),
		BoundKeyCount: boundKeyCount,
		CreatedAtMS:   p.CreatedAtMS,
		UpdatedAtMS:   p.UpdatedAtMS,
	}
}

func toTrafficView(t *resourcepolicy.TrafficSpec) *TrafficView {
	if t == nil || t.IsZero() {
		return nil
	}
	return &TrafficView{
		RPM:                 t.RPM,
		Burst:               t.Burst,
		MaxConcurrent:       t.MaxConcurrent,
		MaxRequestBodyBytes: t.MaxRequestBodyBytes,
		RPMRuleID:           t.RPMRuleID,
		ConcurrencyRuleID:   t.ConcurrencyRuleID,
		BodySizeRuleID:      t.BodySizeRuleID,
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
