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

	// FirstUseAnchorAuthorityObservedUsage marks a first_use anchor derived from
	// Manager's observed committed usage, where Manager itself is the authority
	// (Soft and Observed rules).
	FirstUseAnchorAuthorityObservedUsage = "observed_usage"
	// FirstUseAnchorAuthorityExecutionUnavailable marks a Hard first_use rule
	// whose execution anchor lives in Ingress. Manager does not hold the live
	// execution anchor, so any observed timestamp is non-authoritative and the
	// execution window/reset fields stay unset.
	FirstUseAnchorAuthorityExecutionUnavailable = "execution_anchor_unavailable"

	// Governance status reason vocabulary shared by Fresh and Upgrade routers.
	GovernanceStatusReasonExternalUnsupported = "governance_unsupported_in_external_mode"
	GovernanceStatusReasonInstallIncomplete   = "installation_incomplete"
	GovernanceStatusReasonUnavailable         = "governance_unavailable"
	GovernanceStatusReasonEnforcementDisabled = "governance_enforcement_disabled"
)

// GovernanceStatusView is the read-only discovery payload for
// GET /api/v2/cpamp/governance/status. It projects the active serving mode and
// live governance revision/restore epoch/usage watermark without mutating any
// governance state.
type GovernanceStatusView struct {
	Supported          bool                            `json:"supported"`
	EnforcementEnabled bool                            `json:"enforcementEnabled"`
	Mode               string                          `json:"mode"`
	Reason             string                          `json:"reason"`
	Revision           int64                           `json:"revision"`
	RestoreEpoch       uint64                          `json:"restoreEpoch"`
	EvaluatedAtMS      int64                           `json:"evaluatedAtMs"`
	UsageWatermark     *quotaevaluation.UsageWatermark `json:"usageWatermark,omitempty"`
}

// PolicyBindingsView is the read-only binding projection for
// GET /api/v2/cpamp/governance/policies/{policyId}/bindings.
type PolicyBindingsView struct {
	PolicyID string                     `json:"policyId"`
	Bindings []PolicyBindingSummaryItem `json:"bindings"`
}

// PolicyBindingSummaryItem describes one API key bound to a policy together
// with its effective lifecycle and read-only key summary fields. Key-side
// fields are zero when the identity row has no matching key record.
type PolicyBindingSummaryItem struct {
	APIKeyID        identity.APIKeyID       `json:"apiKeyId"`
	KeyName         string                  `json:"keyName"`
	MaskedPreview   string                  `json:"maskedPreview"`
	Lifecycle       string                  `json:"lifecycle"`
	Paused          bool                    `json:"paused"`
	ExpiresAtMS     int64                   `json:"expiresAtMs"`
	BindingRevision resourcepolicy.Revision `json:"bindingRevision"`
	Enabled         bool                    `json:"enabled"`
	CreatedAtMS     int64                   `json:"createdAtMs"`
	UpdatedAtMS     int64                   `json:"updatedAtMs"`
}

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
	ScheduleAccess     *ScheduleAccessView             `json:"scheduleAccess,omitempty"`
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
	RuleID                   resourcepolicy.RuleID      `json:"ruleId,omitempty"`
	Metric                   resourcepolicy.Metric      `json:"metric"`
	Enforcement              resourcepolicy.Enforcement `json:"enforcement"`
	Action                   resourcepolicy.Action      `json:"action"`
	Durability               resourcepolicy.Durability  `json:"durability"`
	LimitValue               int64                      `json:"limitValue"`
	ModelSelector            string                     `json:"modelSelector,omitempty"`
	FirstUseAnchorMS         int64                      `json:"firstUseAnchorMs,omitempty"`
	ObservedFirstUseAnchorMS int64                      `json:"observedFirstUseAnchorMs,omitempty"`
	FirstUseAnchorAuthority  string                     `json:"firstUseAnchorAuthority,omitempty"`
	Window                   WindowInput                `json:"window"`
	WindowStartMS            *int64                     `json:"windowStartMs,omitempty"`
	WindowEndMS              *int64                     `json:"windowEndMs,omitempty"`
	NextResetAtMS            *int64                     `json:"nextResetAtMs,omitempty"`
	Used                     *int64                     `json:"used,omitempty"`
	Remaining                *int64                     `json:"remaining,omitempty"`
	CoverageStatus           string                     `json:"coverageStatus"`
	CoverageReason           string                     `json:"coverageReason,omitempty"`
	ThresholdReached         bool                       `json:"thresholdReached"`
	SoftOvershootRisk        bool                       `json:"softOvershootRisk,omitempty"`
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
		if policy.ScheduleAccess != nil {
			view.ScheduleAccess = toScheduleAccessView(policy.ScheduleAccess)
		}
		if len(policy.Rules) > 0 {
			keyNative := isNativeBornAfter(keyOrigin, keyCreatedAtMS, evalWatermark.CollectionStartedAtMS)
			for _, rule := range policy.Rules {
				evalRule, softHold, err := evaluateEffectiveSubjectRuleTx(
					ctx, tx, "key", string(apiKeyID), []sqliteobs.MemberScope{{APIKeyID: apiKeyID}},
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
			history, err := sqlitepolicies.ListPoolMembershipHistoryTx(ctx, tx, pool.ID)
			if err != nil && !isMissingPoolHistoryTableError(err) {
				return EffectivePolicyView{}, err
			}
			// Pool Soft rules aggregate live members' committed usage plus bounded
			// historical membership intervals in Manager SQLite (preserving usage
			// consumed by members that later left or were revoked), whereas Pool Hard
			// rules accumulate admitted pool requests at Ingress.
			memberScopes, allNative, minCreated, err := resolvePoolMemberScopesAndBirthTx(ctx, tx, members, history, evalWatermark.CollectionStartedAtMS)
			if err != nil {
				return EffectivePolicyView{}, err
			}
			for _, rule := range pool.Rules {
				evalRule, softHold, err := evaluateEffectiveSubjectRuleTx(
					ctx, tx, "pool", string(pool.ID), memberScopes,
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

// GovernanceStatus returns the read-only governance status projected for the
// current serving mode. An embedded completed installation reads live revision,
// restore epoch, and usage watermark from a single read-only transaction; an
// external installation reports supported=false with zero revision/epoch and
// no watermark; an incomplete or unavailable installation reports the matching
// reason without claiming enforcement. supported/enforcementEnabled/mode/reason
// are supplied by the caller because only the HTTP router knows the Fresh
// strategy, ProductComplete, GatewayPending, and upgrade target mode.
func (s *Service) GovernanceStatus(
	ctx context.Context,
	mode string,
	supported bool,
	enforcementEnabled bool,
	reason string,
	nowMS int64,
) (GovernanceStatusView, error) {
	if nowMS <= 0 {
		nowMS = s.now()
	}
	if nowMS <= 0 {
		nowMS = time.Now().UnixMilli()
	}
	view := GovernanceStatusView{
		Supported:          supported,
		EnforcementEnabled: supported && enforcementEnabled,
		Mode:               mode,
		Reason:             reason,
		EvaluatedAtMS:      nowMS,
	}
	if !supported || reason == GovernanceStatusReasonUnavailable || reason == GovernanceStatusReasonInstallIncomplete || reason == GovernanceStatusReasonExternalUnsupported {
		return view, nil
	}
	if s == nil || s.db == nil {
		view.Supported = false
		view.EnforcementEnabled = false
		view.Reason = GovernanceStatusReasonUnavailable
		return view, nil
	}
	freshnessSnap := quotaevaluation.ResolveFreshnessSnapshot(ctx, s.freshnessProbe)
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return GovernanceStatusView{}, err
	}
	defer tx.Rollback()
	var revision, restoreEpoch int64
	err = tx.QueryRowContext(ctx, `select revision, restore_epoch from governance_policy_state where id = 1`).Scan(&revision, &restoreEpoch)
	if errors.Is(err, sql.ErrNoRows) {
		revision, restoreEpoch = 1, 1
	} else if err != nil {
		return GovernanceStatusView{}, err
	}
	if revision < 1 {
		revision = 1
	}
	if restoreEpoch < 1 {
		restoreEpoch = 1
	}
	evalWatermark, err := quotaevaluation.EvaluateUsageWatermarkTx(ctx, tx, nowMS, freshnessSnap)
	if err != nil {
		return GovernanceStatusView{}, err
	}
	if err := tx.Commit(); err != nil {
		return GovernanceStatusView{}, err
	}
	view.Revision = revision
	view.RestoreEpoch = uint64(restoreEpoch)
	wm := evalWatermark.Watermark
	view.UsageWatermark = &wm
	return view, nil
}

// ListPolicyBindings returns every API key currently bound to one policy with
// its effective lifecycle (active/paused/expired/revoked) and read-only key
// summary fields. The result slice is always non-nil so the JSON wire payload
// always emits an array. Unknown policy IDs return ErrNotFound without
// revealing whether the policy exists.
func (s *Service) ListPolicyBindings(ctx context.Context, rawPolicyID string) (PolicyBindingsView, error) {
	id, err := resourcepolicy.ParsePolicyID(rawPolicyID)
	if err != nil {
		return PolicyBindingsView{}, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	if s == nil || s.db == nil {
		return PolicyBindingsView{}, errors.New("governance database unavailable")
	}
	nowMS := s.now()
	if nowMS <= 0 {
		nowMS = time.Now().UnixMilli()
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return PolicyBindingsView{}, err
	}
	defer tx.Rollback()
	if _, err := sqlitepolicies.LoadPolicyTx(ctx, tx, id); err != nil {
		return PolicyBindingsView{}, mapPolicyError(err)
	}
	rows, err := tx.QueryContext(ctx, `select b.api_key_id, coalesce(i.lifecycle, ''), coalesce(k.name, ''), coalesce(k.masked_preview, ''),
		coalesce(k.paused, 0), coalesce(k.expires_at_ms, 0), b.revision, b.enabled, b.created_at_ms, b.updated_at_ms
		from gateway_api_key_policy_bindings b
		left join gateway_api_key_identities i on i.id = b.api_key_id
		left join fresh_client_api_keys k on k.api_key_id = b.api_key_id
		where b.policy_id = ?
		order by b.created_at_ms asc, b.api_key_id asc`, id)
	if err != nil {
		return PolicyBindingsView{}, err
	}
	defer rows.Close()
	view := PolicyBindingsView{PolicyID: string(id), Bindings: []PolicyBindingSummaryItem{}}
	for rows.Next() {
		var (
			item        PolicyBindingSummaryItem
			idLifecycle string
			pausedInt   int
			rev         int64
			enabledInt  int
		)
		if err := rows.Scan(&item.APIKeyID, &idLifecycle, &item.KeyName, &item.MaskedPreview, &pausedInt, &item.ExpiresAtMS, &rev, &enabledInt, &item.CreatedAtMS, &item.UpdatedAtMS); err != nil {
			return PolicyBindingsView{}, err
		}
		item.Paused = pausedInt != 0
		item.Enabled = enabledInt != 0
		item.BindingRevision = resourcepolicy.Revision(rev)
		item.Lifecycle = deriveEffectiveLifecycle(identity.Lifecycle(idLifecycle), item.Paused, item.ExpiresAtMS, nowMS)
		view.Bindings = append(view.Bindings, item)
	}
	if err := rows.Err(); err != nil {
		return PolicyBindingsView{}, err
	}
	if err := tx.Commit(); err != nil {
		return PolicyBindingsView{}, err
	}
	return view, nil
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
	if collectionStartedAtMS <= 0 {
		return false
	}
	if origin != "workspace" && origin != "installer" {
		return false
	}
	return createdAtMS > 0 && createdAtMS >= collectionStartedAtMS
}

func isMissingPoolHistoryTableError(err error) bool {
	if err == nil {
		return false
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "no such table") && strings.Contains(lower, "gateway_shared_quota_pool_membership_history")
}

func resolvePoolMemberScopesAndBirthTx(
	ctx context.Context,
	tx *sql.Tx,
	members []identity.APIKeyID,
	history []sqlitepolicies.PoolMembershipInterval,
	collectionStartedAtMS int64,
) ([]sqliteobs.MemberScope, bool, int64, error) {
	if len(members) == 0 && len(history) == 0 {
		allNative, minCreated := quotaevaluation.EvaluatePoolMemberBirth(nil, collectionStartedAtMS)
		return []sqliteobs.MemberScope{}, allNative, minCreated, nil
	}
	liveSet := make(map[identity.APIKeyID]struct{}, len(members))
	memberScopes := make([]sqliteobs.MemberScope, 0, len(members)+len(history))
	births := make([]quotaevaluation.PoolMemberBirth, 0, len(members)+len(history))
	for _, memberID := range members {
		var lifecycle, origin string
		var createdAtMS int64
		err := tx.QueryRowContext(ctx, `select i.lifecycle, coalesce(k.origin, ''), i.created_at_ms
			from gateway_api_key_identities i
			left join fresh_client_api_keys k on k.api_key_id = i.id
			where i.id = ?`, memberID).Scan(&lifecycle, &origin, &createdAtMS)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, false, 0, err
		}
		// Exclude permanently revoked/superseded stale membership rows from active live set.
		if lifecycle == string(identity.LifecycleSuperseded) {
			continue
		}
		liveSet[memberID] = struct{}{}
		memberScopes = append(memberScopes, sqliteobs.MemberScope{APIKeyID: memberID})
		births = append(births, quotaevaluation.PoolMemberBirth{
			Native:      origin == "workspace" || origin == "installer",
			CreatedAtMS: createdAtMS,
		})
	}
	for _, h := range history {
		if h.APIKeyID == "" || h.JoinedAtMS <= 0 {
			continue
		}
		if _, isLive := liveSet[h.APIKeyID]; isLive {
			if collectionStartedAtMS > 0 && h.JoinedAtMS > 0 && h.JoinedAtMS < collectionStartedAtMS {
				births = append(births, quotaevaluation.PoolMemberBirth{
					Native:      false,
					CreatedAtMS: h.JoinedAtMS,
				})
			}
			continue
		}
		var lifecycle, origin string
		var createdAtMS, updatedAtMS int64
		err := tx.QueryRowContext(ctx, `select i.lifecycle, coalesce(k.origin, ''), i.created_at_ms, i.updated_at_ms
			from gateway_api_key_identities i
			left join fresh_client_api_keys k on k.api_key_id = i.id
			where i.id = ?`, h.APIKeyID).Scan(&lifecycle, &origin, &createdAtMS, &updatedAtMS)
		if errors.Is(err, sql.ErrNoRows) && h.LeftAtMS <= 0 {
			continue
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, false, 0, err
		}
		var effEnd int64
		if h.LeftAtMS > 0 {
			if h.LeftAtMS < h.JoinedAtMS {
				continue
			}
			if h.ClosedByRevocation {
				// Key was revoked while an active pool member: keep interval open-ended
				// [joined_at_ms, +inf) so both mapped events up to retired_at_ms and
				// post-revocation in-flight 'stale' events remain attributed to the pool.
				effEnd = 0
			} else {
				effEnd = h.LeftAtMS
				if effEnd < math.MaxInt64 {
					effEnd++
				}
			}
		} else {
			if lifecycle != string(identity.LifecycleSuperseded) {
				continue
			}
			// Legacy unclosed rows with updatedAtMS < joined_at_ms represent synthetic
			// pre-join-superseded test rows and remain excluded; real revocations
			// always record left_at_ms >= joined_at_ms with closed_by_revocation = 1.
			if updatedAtMS < h.JoinedAtMS {
				continue
			}
			effEnd = 0
		}
		memberScopes = append(memberScopes, sqliteobs.MemberScope{
			APIKeyID: h.APIKeyID,
			StartMS:  h.JoinedAtMS,
			EndMS:    effEnd,
		})
		memberNative := origin == "workspace" || origin == "installer"
		if collectionStartedAtMS > 0 && h.JoinedAtMS >= collectionStartedAtMS {
			births = append(births, quotaevaluation.PoolMemberBirth{
				Native:      true,
				CreatedAtMS: h.JoinedAtMS,
			})
		} else if collectionStartedAtMS > 0 && memberNative && createdAtMS >= collectionStartedAtMS {
			births = append(births, quotaevaluation.PoolMemberBirth{
				Native:      true,
				CreatedAtMS: createdAtMS,
			})
		} else {
			births = append(births, quotaevaluation.PoolMemberBirth{
				Native:      false,
				CreatedAtMS: h.JoinedAtMS,
			})
		}
	}
	allNative, minCreated := quotaevaluation.EvaluatePoolMemberBirth(births, collectionStartedAtMS)
	return memberScopes, allNative, minCreated, nil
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
	memberScopes []sqliteobs.MemberScope,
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

	if ruleEnforcement == resourcepolicy.EnforcementHard || (ruleEnforcement == resourcepolicy.EnforcementObserved && rule.Metric == resourcepolicy.MetricCost) {
		// R1394-14: Hard first_use execution anchors live in Ingress and stay
		// immutable there per window spec. Manager does not hold that live
		// execution anchor, so its own observed historical usage is reported only
		// as a non-authoritative observation and never populates the execution
		// window/reset fields. Deterministic calendar/rolling/lifetime windows and
		// observed cost rules keep their resolver-derived bounds.
		if ruleEnforcement == resourcepolicy.EnforcementHard && rule.Window.Kind == resourcepolicy.WindowFirstUse {
			out.CoverageStatus = CoverageStatusUnavailable
			if ruleDurability == resourcepolicy.DurabilityRuntimeLocal {
				out.CoverageReason = "ingress_runtime_local_enforced"
			} else {
				out.CoverageReason = "ingress_crash_durable_enforced"
			}
			if nowMS <= 0 || nowMS == math.MaxInt64 {
				out.CoverageStatus = CoverageStatusUnknown
				out.CoverageReason = "window_unresolvable"
				return out, nil, nil
			}
			if _, _, winErr := resourcepolicy.ResolveWindowWithAnchor(rule.Window, nowMS, 0); winErr != nil {
				out.CoverageStatus = CoverageStatusUnknown
				out.CoverageReason = "window_unresolvable"
				return out, nil, nil
			}
			out.FirstUseAnchorAuthority = FirstUseAnchorAuthorityExecutionUnavailable
			anchorRes, err := quotaevaluation.ResolveRuleFirstUseAnchorForScopesTx(
				ctx, tx, subjectType, subjectID, memberScopes, rule.ModelSelector, highWater,
				evalWatermark, allNativeBornAfter, minMemberCreatedAtMS,
			)
			if err != nil {
				return EffectiveQuotaRule{}, nil, err
			}
			// R1394-03: only trust a persisted or cleanly proven observed anchor.
			if anchorRes.Persisted || (anchorRes.AnchorMS > 0 && !anchorRes.PreAnchorIncomplete) {
				out.ObservedFirstUseAnchorMS = anchorRes.AnchorMS
			}
			return out, nil, nil
		}

		var firstUseAnchorMS int64
		if rule.Window.Kind == resourcepolicy.WindowFirstUse {
			anchorRes, err := quotaevaluation.ResolveRuleFirstUseAnchorForScopesTx(
				ctx, tx, subjectType, subjectID, memberScopes, rule.ModelSelector, highWater,
				evalWatermark, allNativeBornAfter, minMemberCreatedAtMS,
			)
			if err != nil {
				return EffectiveQuotaRule{}, nil, err
			}
			if anchorRes.Persisted || (anchorRes.AnchorMS > 0 && !anchorRes.PreAnchorIncomplete) {
				firstUseAnchorMS = anchorRes.AnchorMS
			}
			// Observed cost is not Ingress-enforced: its first_use anchor is the
			// Manager-observed usage anchor and may populate the observed window.
			out.FirstUseAnchorAuthority = FirstUseAnchorAuthorityObservedUsage
			out.ObservedFirstUseAnchorMS = firstUseAnchorMS
			out.FirstUseAnchorMS = firstUseAnchorMS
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
		out.CoverageStatus = CoverageStatusUnavailable
		if ruleEnforcement == resourcepolicy.EnforcementHard {
			if ruleDurability == resourcepolicy.DurabilityRuntimeLocal {
				out.CoverageReason = "ingress_runtime_local_enforced"
			} else {
				out.CoverageReason = "ingress_crash_durable_enforced"
			}
		} else {
			out.CoverageReason = "cost_observation_unavailable"
		}
		return out, nil, nil
	}

	// Single authoritative evaluation for both Soft and Observed (request/token) rules.
	evalRes, err := quotaevaluation.EvaluateSoftRuleTx(ctx, tx, quotaevaluation.SoftRuleEvalInput{
		SubjectType:                            subjectType,
		SubjectID:                              subjectID,
		MemberScopes:                           memberScopes,
		AllMembersNativeAndBornAfterCollection: allNativeBornAfter,
		MinMemberCreatedAtMS:                   minMemberCreatedAtMS,
		Rule:                                   rule,
		NowMS:                                  nowMS,
		EvalWatermark:                          evalWatermark,
	})
	if err != nil {
		return EffectiveQuotaRule{}, nil, err
	}
	if rule.Window.Kind == resourcepolicy.WindowFirstUse {
		out.FirstUseAnchorAuthority = FirstUseAnchorAuthorityObservedUsage
		if !evalRes.PreAnchorIncomplete || evalRes.PersistedAnchor {
			out.FirstUseAnchorMS = evalRes.FirstUseAnchorMS
			out.ObservedFirstUseAnchorMS = evalRes.FirstUseAnchorMS
		}
	}
	if (evalRes.WindowStartMS > 0 || evalRes.WindowEndMS > 0) && (!evalRes.PreAnchorIncomplete || evalRes.PersistedAnchor || evalRes.Used >= rule.LimitValue) {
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
		out.CoverageReason = evalRes.CoverageReason
		if out.CoverageReason == "" {
			out.CoverageReason = evalRes.Reason
		}
	} else if evalRes.Blocked && evalRes.CoverageStatus != CoverageStatusComplete {
		out.CoverageReason = "lower_bound_exceeded"
	} else if evalRes.CoverageStatus != CoverageStatusComplete {
		out.CoverageReason = evalRes.CoverageReason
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
			earliestRes, err := sqliteobs.EarliestUsageTimestampInWindowForScopesTx(ctx, tx, memberScopes, rule.ModelSelector, highWater, evalRes.WindowStartMS, cappedEnd)
			if err != nil {
				return EffectiveQuotaRule{}, nil, err
			}
			if earliestRes.Found && !earliestRes.Incomplete() && earliestRes.TimestampMS > 0 && earliestRes.TimestampMS <= math.MaxInt64-*rule.Window.DurationMS {
				next := earliestRes.TimestampMS + *rule.Window.DurationMS
				out.NextResetAtMS = &next
			}
		}
	}
	if ruleEnforcement == resourcepolicy.EnforcementObserved && (!evalWatermark.ProjectionFound || evalWatermark.ProjectionSchemaVersion != 1 || evalWatermark.ProjectionStatus != "ready") {
		out.CoverageStatus = CoverageStatusUnknown
		out.CoverageReason = "projection_not_ready"
		out.Used = nil
		out.Remaining = nil
		out.NextResetAtMS = nil
		return out, nil, nil
	}
	var hold *EffectiveSoftHold
	if ruleEnforcement == resourcepolicy.EnforcementSoft && evalRes.Blocked {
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
