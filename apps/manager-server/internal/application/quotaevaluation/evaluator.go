package quotaevaluation

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/gatewaydecision"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/identity"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/resourcepolicy"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/ports/decisionstore"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/ports/identityprojection"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/ports/quotaobservation"
	"math"
	"strconv"
	"strings"
	"time"
)

type Status string

const (
	StatusEvaluated Status = "evaluated"
	StatusSkipped   Status = "skipped"
	StatusPending   Status = "pending"
)

type EvaluationResult struct {
	Status Status
	Reason string
	Events []gatewaydecision.QuotaDecisionEvent
}

// QuotaNotification describes a threshold-reached alert for one v2 rule window.
type QuotaNotification struct {
	APIKeyID       identity.APIKeyID
	PolicyID       resourcepolicy.PolicyID
	RuleID         resourcepolicy.RuleID
	PolicyRevision resourcepolicy.Revision
	Metric         resourcepolicy.Metric
	LimitValue     int64
	ObservedValue  int64
	WindowStartMS  int64
	WindowEndMS    int64
	DecisionID     gatewaydecision.DecisionID
	NotifiedAtMS   int64
}

// NotifySink delivers quota threshold notifications for v2 rules.
// Production notification sinks MUST NOT be enabled until the follow-up
// Notification Execution Worker stage closes automatic retry scheduling,
// live-claim vs delivered disposition tracking, true at-least-once delivery,
// and pruning scheduler/observability gates (see WithNotifySink).
type NotifySink interface {
	Notify(ctx context.Context, notification QuotaNotification) error
}

// NotificationClaim records a claimed notification slot for rollback on failure.
type NotificationClaim = decisionstore.NotificationClaim

// NotificationDedupeStore coordinates persistent per-
// (apiKeyID, policyID, ruleID, policyRevision, window) notification
// deduplication with claimed -> delivered state tracking, releasing or restoring
// the slot on delivery failure. See ports/decisionstore.NotificationDedupeStore
// and WithNotifySink for the exact Stage 2 recovery trigger, disposition, and
// duplicate/loss boundaries.
type NotificationDedupeStore = decisionstore.NotificationDedupeStore
type Evaluator struct {
	observations quotaobservation.Repository
	decisions    decisionstore.Repository
	notifySink   NotifySink
	notifyDedupe NotificationDedupeStore
}

func New(observations quotaobservation.Repository, decisions decisionstore.Repository) *Evaluator {
	return &Evaluator{observations: observations, decisions: decisions}
}

// WithNotifySink attaches an optional notification sink for v2 rules (those
// carrying a valid RuleID). Deduplication uses dedupe if provided, or falls
// back to decisions when it implements NotificationDedupeStore.
//
// Stage 2 Notification Recovery Trigger & Delivery Contract (CG-02):
//   - Persistent dedupe & cleanup: provides persistent per-
//     (apiKeyID, policyID, ruleID, policyRevision, window) dedupe with
//     claimed -> delivered state tracking, bounded context.WithoutCancel (5s)
//     release/mark cleanup with error surfacing, and stale-claim reclaim
//     (>= 60s / decisionstore.DefaultNotificationStaleClaimTTLMS) ONLY when
//     re-triggered by a subsequent EvaluateUsageEvent / ClaimNotification call.
//   - No automatic background recovery: TTL expiry does NOT trigger automatic
//     retries; without a subsequent EvaluateUsageEvent / ClaimNotification call,
//     an unfinalized 'claimed' notification is never retried.
//   - claimed == false / nil disposition: ClaimNotification returns
//     (claim, false, nil) for BOTH an already-'delivered' window AND a live
//     (< 60s) in-flight 'claimed' row, and Evaluator.maybeNotify returns nil
//     on claimed == false. Callers MUST NOT equate a nil return from
//     EvaluateUsageEvent / maybeNotify with terminal delivery proof when
//     concurrent or recently crashed evaluators may hold a live claim.
//   - Duplicate vs loss boundaries:
//   - Possible duplicate: if NotifySink.Notify succeeds externally before a
//     crash or MarkNotificationDelivered failure, a subsequent reclaim after
//     >= 60s will re-deliver.
//   - Possible loss: (a) if no caller re-invokes evaluation after a
//     crash/failure, or (b) on rolling windows, if a stale 'claimed' row is
//     superseded by a later non-overlapping rolling window cycle, the expired
//     cycle's notification is dropped.
//   - Explicit follow-up stage gate: automatic retry scheduling, explicit
//     live-claim vs delivered disposition tracking, and true at-least-once
//     delivery guarantees are deferred to and MUST be gated by the future
//     Notification Execution Worker stage before real production notification
//     sinks are enabled.
func (e *Evaluator) WithNotifySink(sink NotifySink, dedupe ...NotificationDedupeStore) *Evaluator {
	e.notifySink = sink
	if len(dedupe) > 0 && dedupe[0] != nil {
		e.notifyDedupe = dedupe[0]
	} else if store, ok := e.decisions.(NotificationDedupeStore); ok {
		e.notifyDedupe = store
	}
	return e
}

// EvaluateUsageEvent is invoked explicitly. All evidence and configuration
// are read from one SQLite snapshot before immutable audit rows are appended.
// When a NotifySink is configured, v2 threshold notifications run synchronously
// via maybeNotify (see WithNotifySink for Stage 2 recovery trigger, nil-return
// disposition, and duplicate/loss boundaries).
func (e *Evaluator) EvaluateUsageEvent(ctx context.Context, sourceUsageEventID, evaluatedAtMS int64) (EvaluationResult, error) {
	if sourceUsageEventID <= 0 || evaluatedAtMS <= 0 {
		return EvaluationResult{}, errors.New("positive source usage event ID and evaluatedAtMS required")
	}
	type plannedDecision struct {
		event      gatewaydecision.QuotaDecisionEvent
		windowKind resourcepolicy.WindowKind
	}
	var result EvaluationResult
	var planned []plannedDecision
	err := e.observations.WithSnapshot(ctx, func(v quotaobservation.View) error {
		source, err := v.Source(ctx, sourceUsageEventID)
		if err != nil {
			return err
		}
		state, err := v.State(ctx)
		if err != nil {
			return err
		}
		if state.SchemaVersion != 1 || state.LastProcessedEventID < 0 || state.BindingRevision < -1 {
			return errors.New("invalid projection state")
		}
		if state.Status != "ready" || state.LastProcessedEventID < source.ID {
			result = EvaluationResult{Status: StatusPending, Reason: "projection_not_ready"}
			return nil
		}
		if state.BindingRevision < 0 {
			return errors.New("ready projection has no binding revision")
		}
		projection, err := v.Projection(ctx, source.ID)
		if err != nil {
			return err
		}
		if projection == nil || projection.Validate() != nil || projection.UsageEventID != source.ID ||
			projection.EventHash != source.EventHash || projection.EvidenceTimestampMS != source.TimestampMS ||
			projection.SchemaVersion != state.SchemaVersion {
			return errors.New("source projection missing or inconsistent")
		}
		if projection.APIKeyState != identityprojection.StateMapped {
			result = EvaluationResult{Status: StatusSkipped, Reason: "api_key_" + string(projection.APIKeyState)}
			return nil
		}
		keyID, err := identity.ParseAPIKeyID(*projection.APIKeyID)
		if err != nil {
			return fmt.Errorf("invalid projected APIKeyID: %w", err)
		}
		binding, err := v.Binding(ctx, keyID)
		if err != nil {
			return err
		}
		if binding == nil {
			result = EvaluationResult{Status: StatusSkipped, Reason: "binding_missing"}
			return nil
		}
		if !binding.Enabled {
			result = EvaluationResult{Status: StatusSkipped, Reason: "binding_disabled"}
			return nil
		}
		policy, err := v.Policy(ctx, binding.PolicyID)
		if err != nil {
			return err
		}
		if policy.State == resourcepolicy.StateDisabled {
			result = EvaluationResult{Status: StatusSkipped, Reason: "policy_disabled"}
			return nil
		}
		if len(policy.Rules) == 0 {
			result = EvaluationResult{Status: StatusSkipped, Reason: "no_quota_rules"}
			return nil
		}
		observedRules := make([]resourcepolicy.QuotaRule, 0, len(policy.Rules))
		for _, rule := range policy.Rules {
			if rule.EffectiveEnforcement(policy.Enforcement) == resourcepolicy.EnforcementObserved {
				observedRules = append(observedRules, rule)
			}
		}
		if len(observedRules) == 0 {
			result = EvaluationResult{Status: StatusSkipped, Reason: "no_observed_quota_rules"}
			return nil
		}
		fingerprintBytes := sha256.Sum256([]byte(source.EventHash))
		fingerprint := hex.EncodeToString(fingerprintBytes[:])
		for _, rule := range observedRules {
			schemaVersion := gatewaydecision.SchemaVersion
			if rule.ID != "" {
				schemaVersion = gatewaydecision.SchemaVersionV2
			}
			event := gatewaydecision.QuotaDecisionEvent{
				SchemaVersion: schemaVersion,
				APIKeyID:      keyID, BindingRevision: binding.Revision,
				PolicyID: policy.ID, RuleID: rule.ID, PolicyRevision: policy.Revision,
				Metric: rule.Metric, LimitValue: rule.LimitValue,
				Enforcement: rule.EffectiveEnforcement(policy.Enforcement), Action: rule.EffectiveAction(policy.Action),
				SourceUsageEventID: source.ID, SourceEventFingerprint: fingerprint,
				EvidenceTimestampMS: source.TimestampMS, EvaluatedAtMS: evaluatedAtMS,
			}
			anchorMS := int64(0)
			preAnchorIndeterminateReason := ""
			if rule.Window.Kind == resourcepolicy.WindowFirstUse {
				resolvedAnchor, ok, err := v.ResolveFirstUseAnchor(ctx, keyID, rule.ModelSelector, source.ID)
				if err != nil {
					if schemaVersion == gatewaydecision.SchemaVersionV2 && errors.Is(err, quotaobservation.ErrSourceIncomplete) {
						preAnchorIndeterminateReason = "usage_source_incomplete"
					} else if schemaVersion == gatewaydecision.SchemaVersionV2 && errors.Is(err, quotaobservation.ErrModelEvidenceIncomplete) {
						preAnchorIndeterminateReason = "model_evidence_incomplete"
					} else {
						return err
					}
				} else if ok && resolvedAnchor > 0 {
					anchorMS = resolvedAnchor
				} else if rule.ModelSelector == "" {
					anchorMS = source.TimestampMS
				} else {
					canonicalModel, modelErr := resourcepolicy.CanonicalizeRequestedModel(source.RequestedModel)
					if modelErr == nil && canonicalModel == rule.ModelSelector {
						anchorMS = source.TimestampMS
					} else {
						// Do not anchor an unstarted model-scoped first_use rule on an unrelated model's event.
						continue
					}
				}
			}
			if preAnchorIndeterminateReason != "" {
				event.Outcome, event.ReasonCode = gatewaydecision.OutcomeIndeterminate, preAnchorIndeterminateReason
			} else if window, started, windowErr := resourcepolicy.ResolveWindowWithAnchor(rule.Window, source.TimestampMS, anchorMS); windowErr != nil || !started || source.TimestampMS == math.MaxInt64 {
				event.Outcome, event.ReasonCode = gatewaydecision.OutcomeIndeterminate, "window_unresolvable"
			} else {
				decisionStart := window.StartMS
				if decisionStart <= 0 {
					decisionStart = 1
				}
				event.WindowStartMS, event.WindowEndMS = &decisionStart, &window.EndMS
				switch rule.Metric {
				case resourcepolicy.MetricCost:
					event.Outcome, event.ReasonCode = gatewaydecision.OutcomeIndeterminate, "cost_observation_unavailable"
				default:
					cappedEnd := min(window.EndMS, source.TimestampMS+1)
					if schemaVersion == gatewaydecision.SchemaVersionV2 {
						incompleteDay, err := v.HasIncompleteCoverageDays(ctx, window.StartMS, cappedEnd)
						if err != nil {
							return err
						}
						if incompleteDay {
							event.Outcome, event.ReasonCode = gatewaydecision.OutcomeIndeterminate, "usage_coverage_incomplete_day"
							break
						}
						archiveDeleted, err := v.HasArchiveDeletedCoverage(ctx, window.StartMS, cappedEnd)
						if err != nil {
							return err
						}
						if archiveDeleted {
							event.Outcome, event.ReasonCode = gatewaydecision.OutcomeIndeterminate, "usage_archive_deleted"
							break
						}
					}
					var observation quotaobservation.Observation
					if rule.ModelSelector != "" {
						observation, err = v.ObserveModel(ctx, keyID, rule.Metric, rule.ModelSelector, source.ID, window.StartMS, cappedEnd)
					} else {
						observation, err = v.Observe(ctx, keyID, rule.Metric, source.ID, window.StartMS, cappedEnd)
					}
					if err != nil {
						if schemaVersion == gatewaydecision.SchemaVersionV2 && errors.Is(err, quotaobservation.ErrSourceIncomplete) {
							event.Outcome, event.ReasonCode = gatewaydecision.OutcomeIndeterminate, "usage_source_incomplete"
							break
						}
						return err
					}
					if observation.Overflow {
						event.Outcome, event.ReasonCode = gatewaydecision.OutcomeIndeterminate, "observation_overflow"
					} else if rule.ModelSelector != "" && observation.ModelIncomplete {
						event.Outcome, event.ReasonCode = gatewaydecision.OutcomeIndeterminate, "model_evidence_incomplete"
					} else if rule.Metric == resourcepolicy.MetricToken && observation.TokenIncomplete {
						event.Outcome, event.ReasonCode = gatewaydecision.OutcomeIndeterminate, "token_evidence_incomplete"
						event.ObservedValue = observation.TokenSum
					} else {
						if rule.Metric == resourcepolicy.MetricRequest {
							event.ObservedValue = &observation.Count
						} else {
							event.ObservedValue = observation.TokenSum
						}
						if *event.ObservedValue < rule.LimitValue {
							event.Outcome, event.ReasonCode = gatewaydecision.OutcomeWithinLimit, "within_limit"
						} else {
							event.Outcome, event.ReasonCode = gatewaydecision.OutcomeNotifyRequired, "limit_reached"
						}
					}
				}
			}
			if schemaVersion == gatewaydecision.SchemaVersionV2 {
				event.DedupeKey = dedupeKeyV2(event, int64(state.SchemaVersion), state.BindingRevision)
			} else {
				event.DedupeKey = dedupeKey(event, int64(state.SchemaVersion), state.BindingRevision)
			}
			decisionID, err := gatewaydecision.NewDecisionID()
			if err != nil {
				return err
			}
			event.DecisionID = decisionID
			if err := event.Validate(); err != nil {
				return err
			}
			planned = append(planned, plannedDecision{event: event, windowKind: rule.Window.Kind})
		}
		result.Status = StatusEvaluated
		return nil
	})
	if err != nil {
		return EvaluationResult{}, err
	}
	for _, item := range planned {
		persisted, _, err := e.decisions.Append(ctx, item.event)
		if err != nil {
			return EvaluationResult{}, err
		}
		result.Events = append(result.Events, persisted)
		if err := e.maybeNotify(ctx, persisted, item.windowKind, evaluatedAtMS); err != nil {
			return EvaluationResult{}, err
		}
	}
	return result, nil
}

const notifyFinalizeTimeout = 5 * time.Second

// maybeNotify runs synchronous per-window notification dedupe and delivery for
// one v2 decision event using bounded context.WithoutCancel (5s) cleanup for
// ReleaseNotification / MarkNotificationDelivered with error surfacing.
//
// Note on nil return: ClaimNotification returns (claim, false, nil) for BOTH an
// already-'delivered' window AND a live (< 60s) in-flight 'claimed' row, and
// maybeNotify returns nil on claimed == false. Callers MUST NOT equate a nil
// return with terminal delivery proof when concurrent or recently crashed
// evaluators may hold a live claim. Stale-claim reclaim (>= 60s) happens only
// when re-triggered by a subsequent EvaluateUsageEvent / ClaimNotification call,
// never via background timers (see WithNotifySink for duplicate/loss boundaries
// and the Notification Execution Worker stage gate).
func (e *Evaluator) maybeNotify(ctx context.Context, event gatewaydecision.QuotaDecisionEvent, windowKind resourcepolicy.WindowKind, evaluatedAtMS int64) error {
	if e.notifySink == nil || e.notifyDedupe == nil {
		return nil
	}
	if event.SchemaVersion != gatewaydecision.SchemaVersionV2 || event.RuleID == "" {
		return nil
	}
	if event.Outcome != gatewaydecision.OutcomeNotifyRequired || event.WindowStartMS == nil || event.WindowEndMS == nil || event.ObservedValue == nil {
		return nil
	}
	claim, claimed, err := e.notifyDedupe.ClaimNotification(
		ctx,
		event.APIKeyID,
		event.PolicyID,
		event.RuleID,
		windowKind,
		*event.WindowStartMS,
		*event.WindowEndMS,
		event.PolicyRevision,
		evaluatedAtMS,
	)
	if err != nil {
		return err
	}
	if !claimed {
		return nil
	}
	notification := QuotaNotification{
		APIKeyID:       event.APIKeyID,
		PolicyID:       event.PolicyID,
		RuleID:         event.RuleID,
		PolicyRevision: event.PolicyRevision,
		Metric:         event.Metric,
		LimitValue:     event.LimitValue,
		ObservedValue:  *event.ObservedValue,
		WindowStartMS:  *event.WindowStartMS,
		WindowEndMS:    *event.WindowEndMS,
		DecisionID:     event.DecisionID,
		NotifiedAtMS:   evaluatedAtMS,
	}
	if notifyErr := e.notifySink.Notify(ctx, notification); notifyErr != nil {
		releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), notifyFinalizeTimeout)
		releaseErr := e.notifyDedupe.ReleaseNotification(releaseCtx, claim)
		cancel()
		if releaseErr != nil {
			return errors.Join(notifyErr, fmt.Errorf("release notification claim: %w", releaseErr))
		}
		return notifyErr
	}
	markCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), notifyFinalizeTimeout)
	markErr := e.notifyDedupe.MarkNotificationDelivered(markCtx, claim, evaluatedAtMS)
	cancel()
	if markErr != nil {
		return fmt.Errorf("mark notification delivered: %w", markErr)
	}
	return nil
}

// quota-shadow-eval-v1: NUL-delimited UTF-8 fields in the order below.
// Numbers are base-10; absent optional integers use the literal <nil>.
func dedupeKey(e gatewaydecision.QuotaDecisionEvent, projectionSchemaVersion, projectionBindingRevision int64) gatewaydecision.DedupeKey {
	fields := []string{
		"quota-shadow-eval-v1", strconv.FormatInt(e.SourceUsageEventID, 10), e.SourceEventFingerprint,
		strconv.FormatInt(e.EvidenceTimestampMS, 10), strconv.FormatInt(projectionSchemaVersion, 10),
		strconv.FormatInt(projectionBindingRevision, 10), string(e.APIKeyID),
		strconv.FormatUint(uint64(e.BindingRevision), 10), string(e.PolicyID),
		strconv.FormatUint(uint64(e.PolicyRevision), 10), string(e.Enforcement), string(e.Action),
		string(e.Metric), strconv.FormatInt(e.LimitValue, 10), optional(e.WindowStartMS),
		optional(e.WindowEndMS), optional(e.ObservedValue), string(e.Outcome), e.ReasonCode,
	}
	sum := sha256.Sum256([]byte(strings.Join(fields, "\x00")))
	return gatewaydecision.DedupeKey(hex.EncodeToString(sum[:]))
}

// quota-eval-v2: includes RuleID so multiple rules sharing one metric across
// distinct windows produce independent, replay-idempotent dedupe keys.
func dedupeKeyV2(e gatewaydecision.QuotaDecisionEvent, projectionSchemaVersion, projectionBindingRevision int64) gatewaydecision.DedupeKey {
	fields := []string{
		"quota-eval-v2", strconv.FormatInt(e.SourceUsageEventID, 10), e.SourceEventFingerprint,
		strconv.FormatInt(e.EvidenceTimestampMS, 10), strconv.FormatInt(projectionSchemaVersion, 10),
		strconv.FormatInt(projectionBindingRevision, 10), string(e.APIKeyID),
		strconv.FormatUint(uint64(e.BindingRevision), 10), string(e.PolicyID), string(e.RuleID),
		strconv.FormatUint(uint64(e.PolicyRevision), 10), string(e.Enforcement), string(e.Action),
		string(e.Metric), strconv.FormatInt(e.LimitValue, 10), optional(e.WindowStartMS),
		optional(e.WindowEndMS), optional(e.ObservedValue), string(e.Outcome), e.ReasonCode,
	}
	sum := sha256.Sum256([]byte(strings.Join(fields, "\x00")))
	return gatewaydecision.DedupeKey(hex.EncodeToString(sum[:]))
}
func optional(value *int64) string {
	if value == nil {
		return "<nil>"
	}
	return strconv.FormatInt(*value, 10)
}
