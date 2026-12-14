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
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/gatewaydecision"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/identity"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/resourcepolicy"
	obsports "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/ports/quotaobservation"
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
	APIKeyID           identity.APIKeyID         `json:"apiKeyId"`
	KeyName            string                    `json:"keyName,omitempty"`
	Lifecycle          string                    `json:"lifecycle"`
	Paused             bool                      `json:"paused"`
	ExpiresAtMS        int64                     `json:"expiresAtMs,omitempty"`
	GovernanceRevision int64                     `json:"governanceRevision"`
	RestoreEpoch       uint64                    `json:"restoreEpoch"`
	EvaluatedAtMS      int64                     `json:"evaluatedAtMs"`
	EnforcementStatus  string                    `json:"enforcementStatus"`
	Binding            *KeyBindingView           `json:"binding,omitempty"`
	Policy             *PolicySummaryView        `json:"policy,omitempty"`
	Traffic            *TrafficView              `json:"traffic,omitempty"`
	ModelAccess        *EffectiveModelAccessView `json:"modelAccess,omitempty"`
	QuotaRules         []EffectiveQuotaRule      `json:"quotaRules"`
	RecentDecisions    []DecisionSummaryView     `json:"recentDecisions"`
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
	RuleID           resourcepolicy.RuleID      `json:"ruleId,omitempty"`
	Metric           resourcepolicy.Metric      `json:"metric"`
	Enforcement      resourcepolicy.Enforcement `json:"enforcement"`
	Action           resourcepolicy.Action      `json:"action"`
	Durability       resourcepolicy.Durability  `json:"durability"`
	LimitValue       int64                      `json:"limitValue"`
	Window           WindowInput                `json:"window"`
	WindowStartMS    *int64                     `json:"windowStartMs,omitempty"`
	WindowEndMS      *int64                     `json:"windowEndMs,omitempty"`
	NextResetAtMS    *int64                     `json:"nextResetAtMs,omitempty"`
	Used             *int64                     `json:"used,omitempty"`
	Remaining        *int64                     `json:"remaining,omitempty"`
	CoverageStatus   string                     `json:"coverageStatus"`
	CoverageReason   string                     `json:"coverageReason,omitempty"`
	ThresholdReached bool                       `json:"thresholdReached"`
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
	err = tx.QueryRowContext(ctx, `select i.lifecycle, coalesce(k.name, ''), coalesce(k.paused, 0), coalesce(k.expires_at_ms, 0)
		from gateway_api_key_identities i
		left join fresh_client_api_keys k on k.api_key_id = i.id
		where i.id = ?`, apiKeyID).Scan(&idLifecycle, &keyName, &pausedInt, &expiresAtMS)
	if errors.Is(err, sql.ErrNoRows) {
		return EffectivePolicyView{}, ErrNotFound
	}
	if err != nil {
		return EffectivePolicyView{}, err
	}
	paused := pausedInt != 0
	lifecycle := deriveEffectiveLifecycle(idLifecycle, paused, expiresAtMS, nowMS)

	view := EffectivePolicyView{
		APIKeyID:           apiKeyID,
		KeyName:            keyName,
		Lifecycle:          lifecycle,
		Paused:             paused,
		ExpiresAtMS:        expiresAtMS,
		GovernanceRevision: govRevision,
		RestoreEpoch:       uint64(restoreEpoch),
		EvaluatedAtMS:      nowMS,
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
		if len(policy.Rules) > 0 {
			hasObservedRule := false
			for _, rule := range policy.Rules {
				if rule.EffectiveEnforcement(policy.Enforcement) == resourcepolicy.EnforcementObserved {
					hasObservedRule = true
					break
				}
			}
			var (
				projState      obsports.ProjectionState
				maxEventID     int64
				incompleteDays []utcDayRange
			)
			if hasObservedRule {
				projState, maxEventID, incompleteDays, err = loadObservationContextTx(ctx, tx)
				if err != nil {
					return EffectivePolicyView{}, err
				}
			}
			for _, rule := range policy.Rules {
				evalRule, err := evaluateEffectiveRuleTx(ctx, tx, apiKeyID, policy, rule, nowMS, projState, maxEventID, incompleteDays)
				if err != nil {
					return EffectivePolicyView{}, err
				}
				view.QuotaRules = append(view.QuotaRules, evalRule)
			}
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

	view.EnforcementStatus = resolveEnforcementStatus(cfg.enforcementOverride, lifecycle, policyActive)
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

type utcDayRange struct {
	startMS int64
	endMS   int64
}

func loadObservationContextTx(ctx context.Context, tx *sql.Tx) (obsports.ProjectionState, int64, []utcDayRange, error) {
	var state obsports.ProjectionState
	err := tx.QueryRowContext(ctx, `select schema_version, status, last_processed_event_id, binding_revision
		from gateway_usage_identity_projection_state where state_name = 'canonical_identity_v1'`).
		Scan(&state.SchemaVersion, &state.Status, &state.LastProcessedEventID, &state.BindingRevision)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return obsports.ProjectionState{}, 0, nil, err
	}

	var maxEventID int64
	if err := tx.QueryRowContext(ctx, `select coalesce(max(id), 0) from usage_events`).Scan(&maxEventID); err != nil {
		return obsports.ProjectionState{}, 0, nil, err
	}

	rows, err := tx.QueryContext(ctx, `select day from usage_coverage_incomplete_days`)
	if err != nil {
		return obsports.ProjectionState{}, 0, nil, err
	}
	defer rows.Close()
	var incomplete []utcDayRange
	for rows.Next() {
		var dayStr string
		if err := rows.Scan(&dayStr); err != nil {
			return obsports.ProjectionState{}, 0, nil, err
		}
		if t, parseErr := time.ParseInLocation("2006-01-02", dayStr, time.UTC); parseErr == nil {
			incomplete = append(incomplete, utcDayRange{
				startMS: t.UnixMilli(),
				endMS:   t.Add(24 * time.Hour).UnixMilli(),
			})
		}
	}
	if err := rows.Err(); err != nil {
		return obsports.ProjectionState{}, 0, nil, err
	}
	return state, maxEventID, incomplete, nil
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

func evaluateEffectiveRuleTx(
	ctx context.Context,
	tx *sql.Tx,
	apiKeyID identity.APIKeyID,
	policy *resourcepolicy.QuotaPolicy,
	rule resourcepolicy.QuotaRule,
	nowMS int64,
	projState obsports.ProjectionState,
	maxEventID int64,
	incompleteDays []utcDayRange,
) (EffectiveQuotaRule, error) {
	ruleEnforcement := rule.EffectiveEnforcement(policy.Enforcement)
	ruleAction := rule.EffectiveAction(policy.Action)
	ruleDurability := rule.EffectiveDurability()
	out := EffectiveQuotaRule{
		RuleID:      rule.ID,
		Metric:      rule.Metric,
		Enforcement: ruleEnforcement,
		Action:      ruleAction,
		Durability:  ruleDurability,
		LimitValue:  rule.LimitValue,
		Window: WindowInput{
			Kind:           rule.Window.Kind,
			DurationMS:     cloneInt64Ptr(rule.Window.DurationMS),
			CalendarMonths: cloneInt64Ptr(rule.Window.CalendarMonths),
			AnchorAtMS:     cloneInt64Ptr(rule.Window.AnchorAtMS),
			Timezone:       rule.Window.Timezone,
		},
	}
	win, winErr := resourcepolicy.ResolveWindow(rule.Window, nowMS)
	if winErr != nil || nowMS == math.MaxInt64 {
		out.CoverageStatus = CoverageStatusUnknown
		out.CoverageReason = "window_unresolvable"
		return out, nil
	}
	startMS, endMS := win.StartMS, win.EndMS
	out.WindowStartMS = &startMS
	out.WindowEndMS = &endMS
	if rule.Window.Kind == resourcepolicy.WindowFixed {
		nextReset := endMS
		out.NextResetAtMS = &nextReset
	}

	if ruleEnforcement == resourcepolicy.EnforcementHard {
		out.CoverageStatus = CoverageStatusUnavailable
		if ruleDurability == resourcepolicy.DurabilityRuntimeLocal {
			out.CoverageReason = "ingress_runtime_local_enforced"
		} else {
			out.CoverageReason = "ingress_crash_durable_enforced"
		}
		return out, nil
	}

	if rule.Metric == resourcepolicy.MetricCost {
		out.CoverageStatus = CoverageStatusUnavailable
		out.CoverageReason = "cost_observation_unavailable"
		return out, nil
	}
	if projState.SchemaVersion != 1 || projState.Status != "ready" || projState.BindingRevision < 0 {
		out.CoverageStatus = CoverageStatusUnknown
		out.CoverageReason = "projection_not_ready"
		return out, nil
	}
	if projState.LastProcessedEventID < maxEventID {
		out.CoverageStatus = CoverageStatusUnknown
		out.CoverageReason = "projection_lagging"
		return out, nil
	}

	cappedEnd := min(endMS, nowMS+1)
	for _, day := range incompleteDays {
		if day.startMS < cappedEnd && day.endMS > startMS {
			out.CoverageStatus = CoverageStatusIncomplete
			out.CoverageReason = "usage_coverage_incomplete_day"
			return out, nil
		}
	}

	obs, err := sqliteobs.ObserveTx(ctx, tx, apiKeyID, rule.Metric, projState.LastProcessedEventID, startMS, cappedEnd)
	if errors.Is(err, sqliteobs.ErrSourceIncomplete) {
		out.CoverageStatus = CoverageStatusIncomplete
		out.CoverageReason = "usage_source_incomplete"
		return out, nil
	}
	if err != nil {
		return EffectiveQuotaRule{}, err
	}
	if obs.Overflow {
		out.CoverageStatus = CoverageStatusUnknown
		out.CoverageReason = "observation_overflow"
		return out, nil
	}
	if rule.Metric == resourcepolicy.MetricToken && obs.TokenIncomplete {
		out.CoverageStatus = CoverageStatusIncomplete
		out.CoverageReason = "token_evidence_incomplete"
		return out, nil
	}

	var used int64
	if rule.Metric == resourcepolicy.MetricRequest {
		used = obs.Count
	} else if obs.TokenSum != nil {
		used = *obs.TokenSum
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
		earliest, ok, err := sqliteobs.EarliestEventTimestampTx(ctx, tx, apiKeyID, projState.LastProcessedEventID, startMS, cappedEnd)
		if err != nil {
			return EffectiveQuotaRule{}, err
		}
		if ok && earliest <= math.MaxInt64-*rule.Window.DurationMS {
			nextReset := earliest + *rule.Window.DurationMS
			out.NextResetAtMS = &nextReset
		}
	}
	return out, nil
}
