package governance

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/identity"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/resourcepolicy"
	policyports "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/ports/policystore"
)

type GlobalAccessInput struct {
	IPAccess       *IPAccessInput       `json:"ipAccess,omitempty"`
	EndpointAccess *EndpointAccessInput `json:"endpointAccess,omitempty"`
	ScheduleAccess *ScheduleAccessInput `json:"scheduleAccess,omitempty"`
	AnomalyIPBan   *AnomalyIPBanInput   `json:"anomalyIpBan,omitempty"`
}

type GlobalAccessView struct {
	IPAccess       *IPAccessView       `json:"ipAccess,omitempty"`
	EndpointAccess *EndpointAccessView `json:"endpointAccess,omitempty"`
	ScheduleAccess *ScheduleAccessView `json:"scheduleAccess,omitempty"`
	AnomalyIPBan   *AnomalyIPBanView   `json:"anomalyIpBan,omitempty"`
}

type UpdateGlobalConfigRequest struct {
	ExpectedRevision *resourcepolicy.Revision          `json:"expectedRevision,omitempty"`
	GlobalAccess     *GlobalAccessInput                `json:"globalAccess,omitempty"`
	GlobalTraffic    *resourcepolicy.GlobalTrafficSpec `json:"globalTraffic,omitempty"`
}

type GlobalConfigView struct {
	Revision      resourcepolicy.Revision           `json:"revision"`
	GlobalAccess  *GlobalAccessView                 `json:"globalAccess,omitempty"`
	GlobalTraffic *resourcepolicy.GlobalTrafficSpec `json:"globalTraffic,omitempty"`
	UpdatedAtMS   int64                             `json:"updatedAtMs"`
}

type CreatePoolRequest struct {
	Name  string           `json:"name"`
	Rules []QuotaRuleInput `json:"rules"`
}

type UpdatePoolRequest struct {
	ExpectedRevision *resourcepolicy.Revision `json:"expectedRevision,omitempty"`
	Name             string                   `json:"name"`
	Rules            []QuotaRuleInput         `json:"rules"`
}

type SetPoolStateRequest struct {
	ExpectedRevision *resourcepolicy.Revision `json:"expectedRevision,omitempty"`
	State            resourcepolicy.State     `json:"state"`
}

type PoolView struct {
	ID          resourcepolicy.PoolID   `json:"id"`
	Name        string                  `json:"name"`
	Revision    resourcepolicy.Revision `json:"revision"`
	State       resourcepolicy.State    `json:"state"`
	Rules       []QuotaRuleView         `json:"rules"`
	MemberCount int                     `json:"memberCount"`
	MemberIDs   []identity.APIKeyID     `json:"memberIds,omitempty"`
	CreatedAtMS int64                   `json:"createdAtMs"`
	UpdatedAtMS int64                   `json:"updatedAtMs"`
}

type PoolMembershipView struct {
	PoolID      resourcepolicy.PoolID `json:"poolId"`
	APIKeyID    identity.APIKeyID     `json:"apiKeyId"`
	Created     bool                  `json:"created"`
	CreatedAtMS int64                 `json:"createdAtMs"`
}

// DeletePoolOption configures optional CAS preconditions for DeletePool.
type DeletePoolOption func(*policyports.DeletePoolCondition)

// WithExpectedPoolRevision requires the pool revision to match rev before deletion.
func WithExpectedPoolRevision(rev resourcepolicy.Revision) DeletePoolOption {
	return func(c *policyports.DeletePoolCondition) {
		r := rev
		c.ExpectedRevision = &r
	}
}

func (s *Service) GetGlobalConfig(ctx context.Context) (GlobalConfigView, error) {
	cfg, err := s.policies.LoadGlobalConfig(ctx)
	if err != nil {
		return GlobalConfigView{}, mapPolicyError(err)
	}
	return toGlobalConfigView(cfg), nil
}

func (s *Service) UpdateGlobalConfig(ctx context.Context, req UpdateGlobalConfigRequest) (GlobalConfigView, error) {
	if req.ExpectedRevision != nil && *req.ExpectedRevision < 1 {
		return GlobalConfigView{}, fmt.Errorf("%w: expectedRevision must be >= 1", ErrInvalidInput)
	}
	current, err := s.policies.LoadGlobalConfig(ctx)
	if err != nil {
		return GlobalConfigView{}, mapPolicyError(err)
	}
	if req.ExpectedRevision != nil && current.Revision != *req.ExpectedRevision {
		return GlobalConfigView{}, ErrRevisionConflict
	}

	var existingIP *resourcepolicy.IPAccessSpec
	var existingEP *resourcepolicy.EndpointAccessSpec
	var existingSchedule *resourcepolicy.ScheduleAccessSpec
	var existingAnomalyIPBan *resourcepolicy.AnomalyIPBanSpec
	if current.GlobalAccess != nil {
		existingIP = current.GlobalAccess.IPAccess
		existingEP = current.GlobalAccess.EndpointAccess
		existingSchedule = current.GlobalAccess.ScheduleAccess
		existingAnomalyIPBan = current.GlobalAccess.AnomalyIPBan
	}

	var nextAccess *resourcepolicy.GlobalAccessSpec
	if req.GlobalAccess != nil {
		ipSpec, err := buildIPAccessSpec(req.GlobalAccess.IPAccess, existingIP)
		if err != nil {
			return GlobalConfigView{}, err
		}
		epSpec, err := buildEndpointAccessSpec(req.GlobalAccess.EndpointAccess, existingEP)
		if err != nil {
			return GlobalConfigView{}, err
		}
		scheduleSpec, err := buildScheduleAccessSpec(req.GlobalAccess.ScheduleAccess, existingSchedule)
		if err != nil {
			return GlobalConfigView{}, err
		}
		anomalySpec, err := buildAnomalyIPBanSpec(req.GlobalAccess.AnomalyIPBan, existingAnomalyIPBan)
		if err != nil {
			return GlobalConfigView{}, err
		}
		if ipSpec != nil || epSpec != nil || scheduleSpec != nil || anomalySpec != nil {
			ga := &resourcepolicy.GlobalAccessSpec{
				IPAccess:       ipSpec,
				EndpointAccess: epSpec,
				ScheduleAccess: scheduleSpec,
				AnomalyIPBan:   anomalySpec,
			}
			if err := ga.Validate(); err != nil {
				return GlobalConfigView{}, fmt.Errorf("%w: %v", ErrInvalidInput, err)
			}
			nextAccess = ga
		}
	}

	var nextTraffic *resourcepolicy.GlobalTrafficSpec
	if req.GlobalTraffic != nil {
		gt := *req.GlobalTraffic
		if err := gt.Validate(); err != nil {
			return GlobalConfigView{}, fmt.Errorf("%w: %v", ErrInvalidInput, err)
		}
		if !gt.IsZero() {
			nextTraffic = &gt
		}
	}

	nowMS := s.now()
	if nowMS <= 0 {
		nowMS = time.Now().UnixMilli()
	}
	updated, err := s.policies.UpdateGlobalConfig(ctx, resourcepolicy.GlobalGovernanceConfig{
		GlobalAccess:  nextAccess,
		GlobalTraffic: nextTraffic,
	}, req.ExpectedRevision, nowMS)
	if err != nil {
		return GlobalConfigView{}, mapPolicyError(err)
	}
	return toGlobalConfigView(updated), nil
}

func (s *Service) ListPools(ctx context.Context) ([]PoolView, error) {
	pools, err := s.policies.ListPools(ctx)
	if err != nil {
		return nil, mapPolicyError(err)
	}
	views := make([]PoolView, 0, len(pools))
	for _, p := range pools {
		count, err := s.policies.CountPoolMembers(ctx, p.ID)
		if err != nil {
			return nil, mapPolicyError(err)
		}
		views = append(views, toPoolView(p, count, nil))
	}
	return views, nil
}

func (s *Service) GetPool(ctx context.Context, rawPoolID string) (PoolView, error) {
	poolID, err := resourcepolicy.ParsePoolID(rawPoolID)
	if err != nil {
		return PoolView{}, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	pool, err := s.policies.LoadPool(ctx, poolID)
	if err != nil {
		return PoolView{}, mapPolicyError(err)
	}
	members, err := s.policies.ListPoolMembers(ctx, poolID)
	if err != nil {
		return PoolView{}, mapPolicyError(err)
	}
	return toPoolView(pool, len(members), members), nil
}

func (s *Service) CreatePool(ctx context.Context, req CreatePoolRequest) (PoolView, error) {
	name := strings.TrimSpace(req.Name)
	if err := resourcepolicy.ValidatePoolName(name); err != nil {
		return PoolView{}, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	for _, r := range req.Rules {
		if r.Enforcement != resourcepolicy.EnforcementSoft && r.Enforcement != resourcepolicy.EnforcementHard {
			return PoolView{}, fmt.Errorf("%w: shared pool rule requires enforcement %q or %q", ErrInvalidInput, resourcepolicy.EnforcementSoft, resourcepolicy.EnforcementHard)
		}
	}
	rules, err := buildQuotaRules(resourcepolicy.EnforcementSoft, resourcepolicy.ActionReject, req.Rules)
	if err != nil {
		return PoolView{}, err
	}
	poolID, err := resourcepolicy.NewPoolID()
	if err != nil {
		return PoolView{}, err
	}
	nowMS := s.now()
	if nowMS <= 0 {
		nowMS = time.Now().UnixMilli()
	}
	pool := resourcepolicy.SharedQuotaPool{
		ID:          poolID,
		Name:        name,
		Revision:    resourcepolicy.InitialRevision,
		State:       resourcepolicy.StateActive,
		Rules:       rules,
		CreatedAtMS: nowMS,
		UpdatedAtMS: nowMS,
	}
	if err := pool.Validate(); err != nil {
		return PoolView{}, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	if err := s.policies.CreatePool(ctx, pool); err != nil {
		return PoolView{}, mapPolicyError(err)
	}
	return toPoolView(pool, 0, nil), nil
}

func (s *Service) UpdatePool(ctx context.Context, rawPoolID string, req UpdatePoolRequest) (PoolView, error) {
	poolID, err := resourcepolicy.ParsePoolID(rawPoolID)
	if err != nil {
		return PoolView{}, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	if req.ExpectedRevision == nil || *req.ExpectedRevision < 1 {
		return PoolView{}, fmt.Errorf("%w: expectedRevision must be >= 1", ErrInvalidInput)
	}
	name := strings.TrimSpace(req.Name)
	if err := resourcepolicy.ValidatePoolName(name); err != nil {
		return PoolView{}, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	for _, r := range req.Rules {
		if r.Enforcement != resourcepolicy.EnforcementSoft && r.Enforcement != resourcepolicy.EnforcementHard {
			return PoolView{}, fmt.Errorf("%w: shared pool rule requires enforcement %q or %q", ErrInvalidInput, resourcepolicy.EnforcementSoft, resourcepolicy.EnforcementHard)
		}
	}
	rules, err := buildQuotaRules(resourcepolicy.EnforcementSoft, resourcepolicy.ActionReject, req.Rules)
	if err != nil {
		return PoolView{}, err
	}
	nowMS := s.now()
	if nowMS <= 0 {
		nowMS = time.Now().UnixMilli()
	}
	updated, err := s.policies.UpdatePool(ctx, poolID, *req.ExpectedRevision, name, rules, nowMS)
	if err != nil {
		return PoolView{}, mapPolicyError(err)
	}
	members, err := s.policies.ListPoolMembers(ctx, poolID)
	if err != nil {
		return PoolView{}, mapPolicyError(err)
	}
	return toPoolView(updated, len(members), members), nil
}

func (s *Service) SetPoolState(ctx context.Context, rawPoolID string, req SetPoolStateRequest) (PoolView, error) {
	poolID, err := resourcepolicy.ParsePoolID(rawPoolID)
	if err != nil {
		return PoolView{}, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	if req.ExpectedRevision == nil || *req.ExpectedRevision < 1 {
		return PoolView{}, fmt.Errorf("%w: expectedRevision must be >= 1", ErrInvalidInput)
	}
	if req.State != resourcepolicy.StateActive && req.State != resourcepolicy.StateDisabled {
		return PoolView{}, fmt.Errorf("%w: invalid state %q", ErrInvalidInput, req.State)
	}
	nowMS := s.now()
	if nowMS <= 0 {
		nowMS = time.Now().UnixMilli()
	}
	updated, err := s.policies.SetPoolState(ctx, poolID, *req.ExpectedRevision, req.State, nowMS)
	if err != nil {
		return PoolView{}, mapPolicyError(err)
	}
	members, err := s.policies.ListPoolMembers(ctx, poolID)
	if err != nil {
		return PoolView{}, mapPolicyError(err)
	}
	return toPoolView(updated, len(members), members), nil
}

func (s *Service) DeletePool(ctx context.Context, rawPoolID string, opts ...DeletePoolOption) error {
	poolID, err := resourcepolicy.ParsePoolID(rawPoolID)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	var cond policyports.DeletePoolCondition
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
		return mapPolicyError(s.policies.DeletePool(ctx, poolID, nowMS, cond))
	}
	return mapPolicyError(s.policies.DeletePool(ctx, poolID, nowMS))
}

func (s *Service) AddPoolMember(ctx context.Context, rawPoolID string, rawKeyID string) (PoolMembershipView, error) {
	poolID, err := resourcepolicy.ParsePoolID(rawPoolID)
	if err != nil {
		return PoolMembershipView{}, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	keyID, err := identity.ParseAPIKeyID(rawKeyID)
	if err != nil {
		return PoolMembershipView{}, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	nowMS := s.now()
	if nowMS <= 0 {
		nowMS = time.Now().UnixMilli()
	}
	membership, created, err := s.policies.AddPoolMember(ctx, poolID, keyID, nowMS)
	if err != nil {
		return PoolMembershipView{}, mapPolicyError(err)
	}
	return PoolMembershipView{
		PoolID:      membership.PoolID,
		APIKeyID:    membership.APIKeyID,
		Created:     created,
		CreatedAtMS: membership.CreatedAtMS,
	}, nil
}

func (s *Service) RemovePoolMember(ctx context.Context, rawPoolID string, rawKeyID string) error {
	poolID, err := resourcepolicy.ParsePoolID(rawPoolID)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	keyID, err := identity.ParseAPIKeyID(rawKeyID)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	nowMS := s.now()
	if nowMS <= 0 {
		nowMS = time.Now().UnixMilli()
	}
	return mapPolicyError(s.policies.RemovePoolMember(ctx, poolID, keyID, nowMS))
}

func toGlobalConfigView(cfg resourcepolicy.GlobalGovernanceConfig) GlobalConfigView {
	var ga *GlobalAccessView
	if cfg.GlobalAccess != nil && !cfg.GlobalAccess.IsZero() {
		ga = &GlobalAccessView{
			IPAccess:       toIPAccessView(cfg.GlobalAccess.IPAccess),
			EndpointAccess: toEndpointAccessView(cfg.GlobalAccess.EndpointAccess),
			ScheduleAccess: toScheduleAccessView(cfg.GlobalAccess.ScheduleAccess),
			AnomalyIPBan:   toAnomalyIPBanView(cfg.GlobalAccess.AnomalyIPBan),
		}
	}
	var gt *resourcepolicy.GlobalTrafficSpec
	if cfg.GlobalTraffic != nil && !cfg.GlobalTraffic.IsZero() {
		cp := *cfg.GlobalTraffic
		gt = &cp
	}
	return GlobalConfigView{
		Revision:      cfg.Revision,
		GlobalAccess:  ga,
		GlobalTraffic: gt,
		UpdatedAtMS:   cfg.UpdatedAtMS,
	}
}

func toPoolView(p resourcepolicy.SharedQuotaPool, memberCount int, memberIDs []identity.APIKeyID) PoolView {
	var ids []identity.APIKeyID
	if len(memberIDs) > 0 {
		ids = append([]identity.APIKeyID{}, memberIDs...)
	}
	return PoolView{
		ID:          p.ID,
		Name:        p.Name,
		Revision:    p.Revision,
		State:       p.State,
		Rules:       toQuotaRuleViews(p.Rules, resourcepolicy.EnforcementObserved, resourcepolicy.ActionNotify),
		MemberCount: memberCount,
		MemberIDs:   ids,
		CreatedAtMS: p.CreatedAtMS,
		UpdatedAtMS: p.UpdatedAtMS,
	}
}
