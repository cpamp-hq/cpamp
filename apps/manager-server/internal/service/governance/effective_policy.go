package governance

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"time"

	sqlitedecisions "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/adapters/sqlite/decisionstore"
	sqlitepolicies "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/adapters/sqlite/policystore"
	sqliteobs "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/adapters/sqlite/quotaobservation"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/application/quotaevaluation"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/gatewaydecision"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/identity"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/resourcepolicy"
)

const (
	defaultRecentDecisionLimit = 20

	// ModelAccessScopeEntryRequestedModel marks CG-06 model access diagnostics as
	// evaluating the client's entry requested model (never overclaiming RG-01 strict).
	ModelAccessScopeEntryRequestedModel = "entry_requested_model"
)

type effectivePolicyConfig struct {
	enforcementOverride string
	recentDecisionLimit int
}

type EffectivePolicyOption func(*effectivePolicyConfig)

// WithEnforcementStatus overrides the reported enforcementStatus (for example
// EnforcementStatusDisabled when CPAMP_POLICY_SNAPSHOT_ENABLED=false or
// EnforcementStatusUnsupported for external mode).
func WithEnforcementStatus(status string) EffectivePolicyOption {
	return func(c *effectivePolicyConfig) {
		c.enforcementOverride = status
	}
}

// WithRecentDecisionLimit caps the number of recent GatewayDecision records
// returned in EffectivePolicyView.
func WithRecentDecisionLimit(limit int) EffectivePolicyOption {
	return func(c *effectivePolicyConfig) {
		c.recentDecisionLimit = limit
	}
}

type EffectivePolicyView struct {
	APIKeyID           identity.APIKeyID               `json:"apiKeyId"`
	KeyName            string                          `json:"keyName,omitempty"`
	Lifecycle          string                          `json:"lifecycle"`
	Paused             bool                            `json:"paused"`
	ExpiresAtMS        int64                           `json:"expiresAtMs,omitempty"`
	GovernanceRevision int64                           `json:"governanceRevision"`
	RestoreEpoch       uint64                          `json:"restoreEpoch"`
	EvaluatedAtMS      int64                           `json:"evaluatedAtMs"`
	EnforcementStatus  string                          `json:"enforcementStatus"`
	UsageWatermark     *quotaevaluation.UsageWatermark `json:"usageWatermark,omitempty"`
	Binding            *KeyBindingView                 `json:"binding,omitempty"`
	Policy             *PolicySummaryView              `json:"policy,omitempty"`
	Traffic            *TrafficView                    `json:"traffic,omitempty"`
	ModelAccess        *EffectiveModelAccessView       `json:"modelAccess,omitempty"`
	IPAccess           *IPAccessView                   `json:"ipAccess,omitempty"`
	EndpointAccess     *EndpointAccessView             `json:"endpointAccess,omitempty"`
	QuotaRules         []EffectiveQuotaRule            `json:"quotaRules"`
	SoftHolds          []EffectiveSoftHold             `json:"softHolds,omitempty"`
	SharedPools        []EffectivePoolView             `json:"sharedPools,omitempty"`
	RecentDecisions    []DecisionSummaryView           `json:"recentDecisions"`
}

type EffectiveSoftHold struct {
	RuleID            resourcepolicy.RuleID `json:"ruleId"`
	Metric            resourcepolicy.Metric `json:"metric"`
	ModelSelector     string                `json:"modelSelector,omitempty"`
	State             string                `json:"state"`
	Reason            string                `json:"reason,omitempty"`
	CoverageStatus    string                `json:"coverageStatus"`
	Limit             int64                 `json:"limit"`
	Used              int64                 `json:"used"`
	WindowStartMS     int64                 `json:"windowStartMs"`
	WindowEndMS       int64                 `json:"windowEndMs"`
	ResumesAtMS       int64                 `json:"resumesAtMs"`
	SoftOvershootRisk bool                  `json:"softOvershootRisk"`
}

type EffectivePoolView struct {
	PoolID     resourcepolicy.PoolID   `json:"poolId"`
	Name       string                  `json:"name"`
	Revision   resourcepolicy.Revision `json:"revision"`
	State      resourcepolicy.State    `json:"state"`
	QuotaRules []EffectiveQuotaRule    `json:"quotaRules"`
	SoftHolds  []EffectiveSoftHold     `json:"softHolds,omitempty"`
}

type EffectiveModelAccessView struct {
	RuleID               resourcepolicy.RuleID          `json:"ruleId"`
	Mode                 resourcepolicy.ModelAccessMode `json:"mode"`
	Models               []string                       `json:"models"`
	DenyReservedPrefixes bool                           `json:"denyReservedPrefixes"`
	Scope                string                         `json:"scope"`
}

type PolicySummaryView struct {
	ID          resourcepolicy.PolicyID    `json:"id"`
	Name        string                     `json:"name"`
	Revision    resourcepolicy.Revision    `json:"revision"`
	State       resourcepolicy.State       `json:"state"`
	Enforcement resourcepolicy.Enforcement `json:"enforcement"`
	Action      resourcepolicy.Action      `json:"action"`
}

type EffectiveQuotaRule struct {
	RuleID            resourcepolicy.RuleID      `json:"ruleId,omitempty"`
	Metric            resourcepolicy.Metric      `json:"metric"`
	Enforcement       resourcepolicy.Enforcement `json:"enforcement"`
	Action            resourcepolicy.Action      `json:"action"`
	Durability        resourcepolicy.Durability  `json:"durability"`
	LimitValue        int64                      `json:"limitValue"`
	ModelSelector     string                     `json:"modelSelector,omitempty"`
	FirstUseAnchorMS  int64                      `json:"firstUseAnchorMs,omitempty"`
	Window            WindowInput                `json:"window"`
	WindowStartMS     *int64                     `json:"windowStartMs,omitempty"`
	WindowEndMS       *int64                     `json:"windowEndMs,omitempty"`
	NextResetAtMS     *int64                     `json:"nextResetAtMs,omitempty"`
	Used              *int64                     `json:"used,omitempty"`
	Remaining         *int64                     `json:"remaining,omitempty"`
	CoverageStatus    string                     `json:"coverageStatus"`
	CoverageReason    string                     `json:"coverageReason,omitempty"`
	ThresholdReached  bool                       `json:"thresholdReached"`
	SoftOvershootRisk bool                       `json:"softOvershootRisk,omitempty"`
}

type DecisionSummaryView struct {
	DecisionID          gatewaydecision.DecisionID `json:"decisionId"`
	SchemaVersion       int64                      `json:"schemaVersion"`
	PolicyID            resourcepolicy.PolicyID    `json:"policyId"`
	RuleID              resourcepolicy.RuleID      `json:"ruleId,omitempty"`
	PolicyRevision      resourcepolicy.Revision    `json:"policyRevision"`
	BindingRevision     resourcepolicy.Revision    `json:"bindingRevision"`
	Metric              resourcepolicy.Metric      `json:"metric"`
	Outcome             gatewaydecision.Outcome    `json:"outcome"`
	ReasonCode          string                     `json:"reasonCode"`
	LimitValue          int64                      `json:"limitValue"`
	ObservedValue       *int64                     `json:"observedValue,omitempty"`
	WindowStartMS       *int64                     `json:"windowStartMs,omitempty"`
	WindowEndMS         *int64                     `json:"windowEndMs,omitempty"`
	SourceUsageEventID  int64                      `json:"sourceUsageEventId"`
	EvidenceTimestampMS int64                      `json:"evidenceTimestampMs"`
	EvaluatedAtMS       int64                      `json:"evaluatedAtMs"`
}

// GetKeyEffectivePolicy produces a single-snapshot read-only diagnostic view of
// one canonical API key's lifecycle, active policy binding, per-rule live
// window boundaries, observed usage coverage (never disguising unknown or
// incomplete coverage as zero), traffic limits, recent decisions, and honest
// Manager-side enforcement status (F-11).
func (s *Service) GetKeyEffectivePolicy(ctx context.Context, apiKeyID identity.APIKeyID, nowMS int64, opts ...EffectivePolicyOption) (EffectivePolicyView, error) {
	if err := apiKeyID.Validate(); err != nil {
		return EffectivePolicyView{}, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	if nowMS <= 0 {
		nowMS = s.now()
	}
	if nowMS <= 0 {
		nowMS = time.Now().UnixMilli()
	}
	cfg := effectivePolicyConfig{recentDecisionLimit: defaultRecentDecisionLimit}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	freshnessSnap := quotaevaluation.ResolveFreshnessSnapshot(ctx, s.freshnessProbe)

	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return EffectivePolicyView{}, err
	}
	defer tx.Rollback()

	govRevision := int64(1)
	restoreEpoch := int64(1)
	if err := tx.QueryRowContext(ctx, `select revision, restore_epoch from governance_policy_state where id = 1`).Scan(&govRevision, &restoreEpoch); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return EffectivePolicyView{}, err
	}
	if govRevision < 1 {
		govRevision = 1
	}
	if restoreEpoch < 1 {
		restoreEpoch = 1
	}

	var idLifecycle identity.Lifecycle
	var keyName string
	var pausedInt int
	var expiresAtMS int64
	var keyOrigin string
	var keyCreatedAtMS int64
	err = tx.QueryRowContext(ctx, `select i.lifecycle, coalesce(k.name, ''), coalesce(k.paused, 0), coalesce(k.expires_at_ms, 0), coalesce(k.origin, ''), i.created_at_ms
		from gateway_api_key_identities i
		left join fresh_client_api_keys k on k.api_key_id = i.id
		where i.id = ?`, apiKeyID).Scan(&idLifecycle, &keyName, &pausedInt, &expiresAtMS, &keyOrigin, &keyCreatedAtMS)
	if errors.Is(err, sql.ErrNoRows) {
		return EffectivePolicyView{}, ErrNotFound
	}
	if err != nil {
		return EffectivePolicyView{}, err
	}
	paused := pausedInt != 0
	lifecycle := deriveEffectiveLifecycle(idLifecycle, paused, expiresAtMS, nowMS)

	evalWatermark, err := quotaevaluation.EvaluateUsageWatermarkTx(ctx, tx, nowMS, freshnessSnap)
	if err != nil {
		return EffectivePolicyView{}, err
	}
	wmCopy := evalWatermark.Watermark

	view := EffectivePolicyView{
		APIKeyID:           apiKeyID,
		KeyName:            keyName,
		Lifecycle:          lifecycle,
		Paused:             paused,
		ExpiresAtMS:        expiresAtMS,
		GovernanceRevision: govRevision,
		RestoreEpoch:       uint64(restoreEpoch),
		EvaluatedAtMS:      nowMS,
		UsageWatermark:     &wmCopy,
		QuotaRules:         []EffectiveQuotaRule{},
		RecentDecisions:    []DecisionSummaryView{},
	}
	var binding *resourcepolicy.PolicyBinding
	{
		var b resourcepolicy.PolicyBinding
		var rev int64
		err := tx.QueryRowContext(ctx, `select api_key_id, policy_id, revision, enabled, created_at_ms, updated_at_ms
			from gateway_api_key_policy_bindings where api_key_id = ?`, apiKeyID).
			Scan(&b.APIKeyID, &b.PolicyID, &rev, &b.Enabled, &b.CreatedAtMS, &b.UpdatedAtMS)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return EffectivePolicyView{}, err
		}
		if err == nil {
			b.Revision = resourcepolicy.Revision(rev)
			if err := b.Validate(); err != nil {
				return EffectivePolicyView{}, fmt.Errorf("invalid persisted binding: %w", err)
			}
			binding = &b
			bv := toKeyBindingView(b)
			view.Binding = &bv
		}
	}

	var policy *resourcepolicy.QuotaPolicy
	if binding != nil {
		loaded, err := sqlitepolicies.LoadPolicyTx(ctx, tx, binding.PolicyID)
		if err != nil {
			return EffectivePolicyView{}, mapPolicyError(err)
		}
		policy = &loaded
		view.Policy = &PolicySummaryView{
			ID:          loaded.ID,
			Name:        loaded.Name,
			Revision:    loaded.Revision,
			State:       loaded.State,
			Enforcement: loaded.Enforcement,
			Action:      loaded.Action,
		}
	}

	policyActive := binding != nil && binding.Enabled && policy != nil && policy.State == resourcepolicy.StateActive
	if policyActive {
		if policy.Traffic != nil && policy.Traffic.HasLimits() {
			view.Traffic = toTrafficView(policy.Traffic)
		}
		if policy.ModelAccess != nil {
			view.ModelAccess = toEffectiveModelAccessView(policy.ModelAccess)
		}
		if policy.IPAccess != nil {
			view.IPAccess = toIPAccessView(policy.IPAccess)
		}
		if policy.EndpointAccess != nil {
			view.EndpointAccess = toEndpointAccessView(policy.EndpointAccess)
		}
		if len(policy.Rules) > 0 {
			keyNative := isNativeBornAfter(keyOrigin, keyCreatedAtMS, evalWatermark.CollectionStartedAtMS)
			for _, rule := range policy.Rules {
				evalRule, softHold, err := evaluateEffectiveSubjectRuleTx(
					ctx, tx, "key", string(apiKeyID), []identity.APIKeyID{apiKeyID},
					keyNative, keyCreatedAtMS, policy.Enforcement, policy.Action,
					rule, nowMS, evalWatermark,
				)
				if err != nil {
					return EffectivePolicyView{}, err
				}
				view.QuotaRules = append(view.QuotaRules, evalRule)
				if softHold != nil {
					view.SoftHolds = append(view.SoftHolds, *softHold)
				}
			}
		}
	}

	pools, err := sqlitepolicies.ListKeyPoolsTx(ctx, tx, apiKeyID)
	if err != nil {
		return EffectivePolicyView{}, err
	}
	hasActivePool := false
	if len(pools) > 0 {
		view.SharedPools = make([]EffectivePoolView, 0, len(pools))
		for _, pool := range pools {
			pv := EffectivePoolView{
				PoolID:     pool.ID,
				Name:       pool.Name,
				Revision:   pool.Revision,
				State:      pool.State,
				QuotaRules: make([]EffectiveQuotaRule, 0, len(pool.Rules)),
			}
			if pool.State != resourcepolicy.StateActive {
				for _, rule := range pool.Rules {
					enf := rule.EffectiveEnforcement(resourcepolicy.EnforcementObserved)
					pv.QuotaRules = append(pv.QuotaRules, EffectiveQuotaRule{
						RuleID:            rule.ID,
						Metric:            rule.Metric,
						Enforcement:       enf,
						Action:            rule.EffectiveAction(resourcepolicy.ActionNotify),
						Durability:        rule.EffectiveDurability(),
						LimitValue:        rule.LimitValue,
						ModelSelector:     rule.ModelSelector,
						Window:            toWindowInput(rule.Window),
						CoverageStatus:    CoverageStatusUnavailable,
						CoverageReason:    "pool_disabled",
						SoftOvershootRisk: enf == resourcepolicy.EnforcementSoft,
					})
				}
				view.SharedPools = append(view.SharedPools, pv)
				continue
			}
			hasActivePool = true
			members, err := sqlitepolicies.ListPoolMembersTx(ctx, tx, pool.ID)
			if err != nil {
				return EffectivePolicyView{}, err
			}
			allNative, minCreated, err := areMembersNativeAndBornAfterTx(ctx, tx, members, evalWatermark.CollectionStartedAtMS)
			if err != nil {
				return EffectivePolicyView{}, err
			}
			for _, rule := range pool.Rules {
				evalRule, softHold, err := evaluateEffectiveSubjectRuleTx(
					ctx, tx, "pool", string(pool.ID), members,
					allNative, minCreated, resourcepolicy.EnforcementObserved, resourcepolicy.ActionNotify,
					rule, nowMS, evalWatermark,
				)
				if err != nil {
					return EffectivePolicyView{}, err
				}
				pv.QuotaRules = append(pv.QuotaRules, evalRule)
				if softHold != nil {
					pv.SoftHolds = append(pv.SoftHolds, *softHold)
				}
			}
			view.SharedPools = append(view.SharedPools, pv)
		}
	}

	recentEvents, err := sqlitedecisions.ListRecentByAPIKeyTx(ctx, tx, apiKeyID, cfg.recentDecisionLimit)
	if err != nil {
		return EffectivePolicyView{}, err
	}
	for _, ev := range recentEvents {
		view.RecentDecisions = append(view.RecentDecisions, DecisionSummaryView{
			DecisionID:          ev.DecisionID,
			SchemaVersion:       ev.SchemaVersion,
			PolicyID:            ev.PolicyID,
			RuleID:              ev.RuleID,
			PolicyRevision:      ev.PolicyRevision,
			BindingRevision:     ev.BindingRevision,
			Metric:              ev.Metric,
			Outcome:             ev.Outcome,
			ReasonCode:          ev.ReasonCode,
			LimitValue:          ev.LimitValue,
			ObservedValue:       cloneInt64Ptr(ev.ObservedValue),
			WindowStartMS:       cloneInt64Ptr(ev.WindowStartMS),
			WindowEndMS:         cloneInt64Ptr(ev.WindowEndMS),
			SourceUsageEventID:  ev.SourceUsageEventID,
			EvidenceTimestampMS: ev.EvidenceTimestampMS,
			EvaluatedAtMS:       ev.EvaluatedAtMS,
		})
	}

	if err := tx.Commit(); err != nil {
		return EffectivePolicyView{}, err
	}

	view.EnforcementStatus = resolveEnforcementStatus(cfg.enforcementOverride, lifecycle, policyActive || hasActivePool)
	return view, nil
}

func deriveEffectiveLifecycle(idLifecycle identity.Lifecycle, paused bool, expiresAtMS, nowMS int64) string {
	if idLifecycle == identity.LifecycleSuperseded {
		return "revoked"
	}
	if paused {
		return "paused"
	}
	if expiresAtMS > 0 && nowMS >= expiresAtMS {
		return "expired"
	}
	return "active"
}
func resolveEnforcementStatus(override, lifecycle string, policyActive bool) string {
	switch override {
	case EnforcementStatusDisabled, EnforcementStatusUnsupported, EnforcementStatusPending, EnforcementStatusUnset:
		return override
	}
	if lifecycle != "active" || policyActive {
		return EnforcementStatusPending
	}
	return EnforcementStatusUnset
}

func toWindowInput(w resourcepolicy.WindowSpec) WindowInput {
	return WindowInput{
		Kind:           w.Kind,
		DurationMS:     cloneInt64Ptr(w.DurationMS),
		CalendarMonths: cloneInt64Ptr(w.CalendarMonths),
		AnchorAtMS:     cloneInt64Ptr(w.AnchorAtMS),
		Timezone:       w.Timezone,
	}
}

func isNativeBornAfter(origin string, createdAtMS int64, collectionStartedAtMS int64) bool {
	if origin != "workspace" && origin != "installer" {
		return false
	}
	if createdAtMS <= 0 {
		return false
	}
	if collectionStartedAtMS > 0 && createdAtMS < collectionStartedAtMS {
		return false
	}
	return true
}

func areMembersNativeAndBornAfterTx(ctx context.Context, tx *sql.Tx, members []identity.APIKeyID, collectionStartedAtMS int64) (bool, int64, error) {
	if len(members) == 0 {
		return false, 0, nil
	}
	allNative := true
	var minCreated int64
	for _, memberID := range members {
		var origin string
		var createdAtMS int64
		err := tx.QueryRowContext(ctx, `select coalesce(k.origin, ''), i.created_at_ms
			from gateway_api_key_identities i
			left join fresh_client_api_keys k on k.api_key_id = i.id
			where i.id = ?`, memberID).Scan(&origin, &createdAtMS)
		if errors.Is(err, sql.ErrNoRows) {
			return false, 0, nil
		}
		if err != nil {
			return false, 0, err
		}
		if !isNativeBornAfter(origin, createdAtMS, collectionStartedAtMS) {
			allNative = false
			break
		}
		if minCreated == 0 || createdAtMS < minCreated {
			minCreated = createdAtMS
		}
	}
	return allNative, minCreated, nil
}

func toEffectiveModelAccessView(m *resourcepolicy.ModelAccessSpec) *EffectiveModelAccessView {
	if m == nil {
		return nil
	}
	models := make([]string, len(m.Models))
	copy(models, m.Models)
	return &EffectiveModelAccessView{
		RuleID:               m.RuleID,
		Mode:                 m.Mode,
		Models:               models,
		DenyReservedPrefixes: m.DenyReservedPrefixes,
		Scope:                ModelAccessScopeEntryRequestedModel,
	}
}

func evaluateEffectiveSubjectRuleTx(
	ctx context.Context,
	tx *sql.Tx,
	subjectType string,
	subjectID string,
	apiKeyIDs []identity.APIKeyID,
	allNativeBornAfter bool,
	minMemberCreatedAtMS int64,
	policyEnforcement resourcepolicy.Enforcement,
	policyAction resourcepolicy.Action,
	rule resourcepolicy.QuotaRule,
	nowMS int64,
	evalWatermark quotaevaluation.WatermarkEvaluation,
) (EffectiveQuotaRule, *EffectiveSoftHold, error) {
	ruleEnforcement := rule.EffectiveEnforcement(policyEnforcement)
	ruleAction := rule.EffectiveAction(policyAction)
	ruleDurability := rule.EffectiveDurability()
	out := EffectiveQuotaRule{
		RuleID:            rule.ID,
		Metric:            rule.Metric,
		Enforcement:       ruleEnforcement,
		Action:            ruleAction,
		Durability:        ruleDurability,
		LimitValue:        rule.LimitValue,
		ModelSelector:     rule.ModelSelector,
		Window:            toWindowInput(rule.Window),
		SoftOvershootRisk: ruleEnforcement == resourcepolicy.EnforcementSoft,
	}

	highWater := evalWatermark.ProjectionLastProcessedEventID
	if highWater < 0 {
		highWater = 0
	}

	if ruleEnforcement == resourcepolicy.EnforcementSoft {
		evalRes, err := quotaevaluation.EvaluateSoftRuleTx(ctx, tx, quotaevaluation.SoftRuleEvalInput{
			SubjectType:                            subjectType,
			SubjectID:                              subjectID,
			APIKeyIDs:                              apiKeyIDs,
			AllMembersNativeAndBornAfterCollection: allNativeBornAfter,
			MinMemberCreatedAtMS:                   minMemberCreatedAtMS,
			Rule:                                   rule,
			NowMS:                                  nowMS,
			EvalWatermark:                          evalWatermark,
		})
		if err != nil {
			return EffectiveQuotaRule{}, nil, err
		}
		out.FirstUseAnchorMS = evalRes.FirstUseAnchorMS
		if evalRes.WindowStartMS > 0 || evalRes.WindowEndMS > 0 {
			ws, we := evalRes.WindowStartMS, evalRes.WindowEndMS
			out.WindowStartMS = &ws
			out.WindowEndMS = &we
		}
		out.CoverageStatus = evalRes.CoverageStatus
		out.ThresholdReached = evalRes.Used >= rule.LimitValue

		if evalRes.CoverageStatus == CoverageStatusComplete || evalRes.Used >= rule.LimitValue {
			used := evalRes.Used
			rem := rule.LimitValue - used
			if rem < 0 {
				rem = 0
			}
			out.Used = &used
			out.Remaining = &rem
		}
		if evalRes.State == quotaevaluation.SoftHoldStateCoverageBlocked {
			out.CoverageReason = evalRes.Reason
		} else if evalRes.Blocked && evalRes.CoverageStatus != CoverageStatusComplete {
			out.CoverageReason = "lower_bound_exceeded"
		}
		if evalRes.ResumesAtMS > 0 {
			next := evalRes.ResumesAtMS
			out.NextResetAtMS = &next
		} else if evalRes.CoverageStatus == CoverageStatusComplete {
			if (rule.Window.Kind == resourcepolicy.WindowFixed || rule.Window.Kind == resourcepolicy.WindowFirstUse) && evalRes.WindowEndMS > 0 {
				next := evalRes.WindowEndMS
				out.NextResetAtMS = &next
			} else if rule.Window.Kind == resourcepolicy.WindowRolling && evalRes.Used > 0 && rule.Window.DurationMS != nil {
				cappedEnd := min(evalRes.WindowEndMS, nowMS+1)
				earliest, ok, err := sqliteobs.EarliestUsageTimestampInWindowTx(ctx, tx, apiKeyIDs, rule.ModelSelector, highWater, evalRes.WindowStartMS, cappedEnd)
				if err != nil {
					return EffectiveQuotaRule{}, nil, err
				}
				if ok && earliest <= math.MaxInt64-*rule.Window.DurationMS {
					next := earliest + *rule.Window.DurationMS
					out.NextResetAtMS = &next
				}
			}
		}
		var hold *EffectiveSoftHold
		if evalRes.Blocked {
			hold = &EffectiveSoftHold{
				RuleID:            evalRes.RuleID,
				Metric:            evalRes.Metric,
				ModelSelector:     evalRes.ModelSelector,
				State:             evalRes.State,
				Reason:            evalRes.Reason,
				CoverageStatus:    evalRes.CoverageStatus,
				Limit:             evalRes.Limit,
				Used:              evalRes.Used,
				WindowStartMS:     evalRes.WindowStartMS,
				WindowEndMS:       evalRes.WindowEndMS,
				ResumesAtMS:       evalRes.ResumesAtMS,
				SoftOvershootRisk: true,
			}
		}
		return out, hold, nil
	}

	var firstUseAnchorMS int64
	var firstUseUncached bool
	var preAnchorIncomplete bool
	if rule.Window.Kind == resourcepolicy.WindowFirstUse {
		anchor, seed, preInc, err := quotaevaluation.ResolveRuleFirstUseAnchorTx(
			ctx, tx, subjectType, subjectID, apiKeyIDs, rule.ModelSelector, highWater,
			evalWatermark, allNativeBornAfter, minMemberCreatedAtMS,
		)
		if err != nil {
			return EffectiveQuotaRule{}, nil, err
		}
		firstUseAnchorMS = anchor
		firstUseUncached = seed != nil
		preAnchorIncomplete = preInc
		out.FirstUseAnchorMS = anchor
	}
	win, started, winErr := resourcepolicy.ResolveWindowWithAnchor(rule.Window, nowMS, firstUseAnchorMS)
	if winErr != nil || nowMS <= 0 || nowMS == math.MaxInt64 {
		out.CoverageStatus = CoverageStatusUnknown
		out.CoverageReason = "window_unresolvable"
		return out, nil, nil
	}
	if started {
		startMS, endMS := win.StartMS, win.EndMS
		out.WindowStartMS = &startMS
		out.WindowEndMS = &endMS
		if rule.Window.Kind == resourcepolicy.WindowFixed || rule.Window.Kind == resourcepolicy.WindowFirstUse {
			nextReset := endMS
			out.NextResetAtMS = &nextReset
		}
	}

	if ruleEnforcement == resourcepolicy.EnforcementHard {
		out.CoverageStatus = CoverageStatusUnavailable
		if ruleDurability == resourcepolicy.DurabilityRuntimeLocal {
			out.CoverageReason = "ingress_runtime_local_enforced"
		} else {
			out.CoverageReason = "ingress_crash_durable_enforced"
		}
		return out, nil, nil
	}

	if rule.Metric == resourcepolicy.MetricCost {
		out.CoverageStatus = CoverageStatusUnavailable
		out.CoverageReason = "cost_observation_unavailable"
		return out, nil, nil
	}
	wm := evalWatermark.Watermark
	if !evalWatermark.ProjectionFound || evalWatermark.ProjectionSchemaVersion != 1 || evalWatermark.ProjectionStatus != "ready" {
		out.CoverageStatus = CoverageStatusUnknown
		out.CoverageReason = "projection_not_ready"
		return out, nil, nil
	}
	if wm.State == quotaevaluation.WatermarkStateDisconnected || wm.State == quotaevaluation.WatermarkStateWarming || wm.State == quotaevaluation.WatermarkStateGap {
		out.CoverageStatus = CoverageStatusIncomplete
		out.CoverageReason = wm.Reason
		return out, nil, nil
	}
	if evalWatermark.ProjectionLastProcessedEventID < wm.MaxEventID || wm.State == quotaevaluation.WatermarkStateLagging {
		out.CoverageStatus = CoverageStatusUnknown
		if wm.Reason != "" && wm.Reason != "current" {
			out.CoverageReason = wm.Reason
		} else {
			out.CoverageReason = "projection_lagging"
		}
		return out, nil, nil
	}

	if !started {
		floorMS := int64(0)
		if allNativeBornAfter && minMemberCreatedAtMS > 0 {
			floorMS = minMemberCreatedAtMS
		}
		incompleteDay, err := sqliteobs.HasIncompleteCoverageDaysTx(ctx, tx, floorMS, nowMS+1)
		if err != nil {
			return EffectiveQuotaRule{}, nil, err
		}
		if incompleteDay {
			out.CoverageStatus = CoverageStatusIncomplete
			out.CoverageReason = "usage_coverage_incomplete_day"
			return out, nil, nil
		}
		archiveDeleted, err := sqliteobs.HasArchiveDeletedCoverageTx(ctx, tx, floorMS, nowMS+1)
		if err != nil {
			return EffectiveQuotaRule{}, nil, err
		}
		if archiveDeleted {
			out.CoverageStatus = CoverageStatusIncomplete
			out.CoverageReason = "usage_archive_deleted"
			return out, nil, nil
		}
		if evalWatermark.CollectionStartedAtMS > 0 && !allNativeBornAfter {
			out.CoverageStatus = CoverageStatusIncomplete
			out.CoverageReason = "collection_started_after_window"
			return out, nil, nil
		}
		zero := int64(0)
		rem := rule.LimitValue
		out.Used = &zero
		out.Remaining = &rem
		out.CoverageStatus = CoverageStatusComplete
		return out, nil, nil
	}

	cappedEnd := min(win.EndMS, nowMS+1)
	coverageFloor := win.StartMS
	if firstUseUncached || preAnchorIncomplete {
		coverageFloor = 0
	}
	if allNativeBornAfter {
		if minMemberCreatedAtMS > coverageFloor && (!preAnchorIncomplete || win.StartMS >= minMemberCreatedAtMS) {
			coverageFloor = minMemberCreatedAtMS
		} else if evalWatermark.CollectionStartedAtMS > coverageFloor && (!preAnchorIncomplete || win.StartMS >= evalWatermark.CollectionStartedAtMS) {
			coverageFloor = evalWatermark.CollectionStartedAtMS
		}
	}
	incompleteDay, err := sqliteobs.HasIncompleteCoverageDaysTx(ctx, tx, coverageFloor, cappedEnd)
	if err != nil {
		return EffectiveQuotaRule{}, nil, err
	}
	if incompleteDay {
		out.CoverageStatus = CoverageStatusIncomplete
		out.CoverageReason = "usage_coverage_incomplete_day"
		return out, nil, nil
	}
	archiveDeleted, err := sqliteobs.HasArchiveDeletedCoverageTx(ctx, tx, coverageFloor, cappedEnd)
	if err != nil {
		return EffectiveQuotaRule{}, nil, err
	}
	if archiveDeleted {
		out.CoverageStatus = CoverageStatusIncomplete
		out.CoverageReason = "usage_archive_deleted"
		return out, nil, nil
	}
	if evalWatermark.CollectionStartedAtMS > 0 && evalWatermark.CollectionStartedAtMS > coverageFloor {
		out.CoverageStatus = CoverageStatusIncomplete
		out.CoverageReason = "collection_started_after_window"
		return out, nil, nil
	}

	obs, err := sqliteobs.ObservePoolTx(ctx, tx, apiKeyIDs, rule.Metric, rule.ModelSelector, highWater, win.StartMS, cappedEnd)
	sourceIncomplete := errors.Is(err, sqliteobs.ErrSourceIncomplete)
	if err != nil && !sourceIncomplete {
		return EffectiveQuotaRule{}, nil, err
	}
	if obs.Overflow {
		out.CoverageStatus = CoverageStatusUnknown
		out.CoverageReason = "observation_overflow"
		return out, nil, nil
	}
	var used int64
	if rule.Metric == resourcepolicy.MetricRequest {
		used = obs.Count
	} else if obs.TokenSum != nil {
		used = *obs.TokenSum
	}
	if sourceIncomplete {
		out.CoverageStatus = CoverageStatusIncomplete
		if used >= rule.LimitValue {
			zero := int64(0)
			out.Used = &used
			out.Remaining = &zero
			out.ThresholdReached = true
			out.CoverageReason = "lower_bound_exceeded"
			out.NextResetAtMS = nil
		} else {
			out.CoverageReason = "usage_source_incomplete"
			out.NextResetAtMS = nil
		}
		return out, nil, nil
	}
	if rule.Metric == resourcepolicy.MetricToken && obs.TokenIncomplete {
		out.CoverageStatus = CoverageStatusIncomplete
		out.CoverageReason = "token_evidence_incomplete"
		return out, nil, nil
	}
	if rule.ModelSelector != "" && obs.ModelIncomplete {
		out.CoverageStatus = CoverageStatusIncomplete
		out.CoverageReason = "model_evidence_incomplete"
		return out, nil, nil
	}

	rem := rule.LimitValue - used
	if rem < 0 {
		rem = 0
	}
	out.Used = &used
	out.Remaining = &rem
	out.CoverageStatus = CoverageStatusComplete
	out.ThresholdReached = used >= rule.LimitValue

	if rule.Window.Kind == resourcepolicy.WindowRolling && obs.Count > 0 && rule.Window.DurationMS != nil {
		earliest, ok, err := sqliteobs.EarliestUsageTimestampInWindowTx(ctx, tx, apiKeyIDs, rule.ModelSelector, highWater, win.StartMS, cappedEnd)
		if err != nil {
			return EffectiveQuotaRule{}, nil, err
		}
		if ok && earliest <= math.MaxInt64-*rule.Window.DurationMS {
			nextReset := earliest + *rule.Window.DurationMS
			out.NextResetAtMS = &nextReset
		}
	}
	return out, nil, nil
}
