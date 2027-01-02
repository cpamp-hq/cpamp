package quotasnapshot

import (
	"math"
	"strings"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
	quotasnapshotrepo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/quotasnapshot"
)

const (
	forecastPolicyMinUsedPercent    = 1.0
	forecastPolicyMinSegmentDeltaPP = 1.0
	forecastPolicyPercentEpsilon    = 1e-7
	forecastPolicyProgressEpsilon   = 1e-6
	forecastPolicyMinDurationRatio  = 0.9
	forecastPolicyRoundingJitterMS  = int64(1000)
)

func attachQuotaForecastPolicies(items []QueryItem, nowMS int64) {
	for i := range items {
		provider := items[i].Provider
		for j := range items[i].Windows {
			items[i].Windows[j].ForecastPolicy = deriveQuotaForecastPolicy(provider, items[i].Windows[j], nowMS)
		}
	}
}

func deriveQuotaForecastPolicy(provider string, w Window, nowMS int64) *model.AccountQuotaForecastPolicy {
	normalizedProvider := normalizeProvider(provider)
	quotaObsAtMS := policyQuotaObservedAtMS(w)
	policy := &model.AccountQuotaForecastPolicy{
		ObservedAtMS: quotaObsAtMS,
	}

	used, hasCounter := policyWindowUsedPercent(w)
	if hasCounter {
		u := used
		policy.UsedPercent = &u
	}
	if w.CycleStartMS != nil && *w.CycleStartMS > 0 {
		s := *w.CycleStartMS
		policy.CycleStartMS = &s
	}
	if w.CycleEndMS != nil && *w.CycleEndMS > 0 {
		e := *w.CycleEndMS
		policy.CycleEndMS = &e
	}

	// 1. Hard availability, staleness, clock-skew, and window-mode guards.
	if w.Availability == "inactive" || w.Availability == "pending_absent" {
		policy.Mode = model.QuotaForecastPolicyModeUnavailable
		policy.Reason = model.QuotaForecastPolicyReasonWindowInactive
		return policy
	}
	if w.Stale ||
		(w.AccountingCycle != nil && w.AccountingCycle.EndMS <= nowMS) ||
		(w.CycleEndMS != nil && *w.CycleEndMS <= nowMS) {
		policy.Mode = model.QuotaForecastPolicyModeUnavailable
		policy.Reason = model.QuotaForecastPolicyReasonWindowStale
		return policy
	}
	if quotaObsAtMS > nowMS || (w.ForecastSegment != nil && w.ForecastSegment.ObservedAtMS > nowMS) {
		policy.Mode = model.QuotaForecastPolicyModeUnavailable
		policy.Reason = model.QuotaForecastPolicyReasonObservationInFuture
		return policy
	}
	switch w.WindowMode {
	case "fixed", "calendar":
	default:
		// Rolling, unknown, and non_window modes are not forecast-supported.
		policy.Mode = model.QuotaForecastPolicyModeUnavailable
		policy.Reason = model.QuotaForecastPolicyReasonUnsupportedWindow
		return policy
	}
	if !hasCounter {
		policy.Mode = model.QuotaForecastPolicyModeUnavailable
		policy.Reason = model.QuotaForecastPolicyReasonMissingCounter
		return policy
	}
	if quotaObsAtMS <= 0 {
		policy.Mode = model.QuotaForecastPolicyModeUnavailable
		policy.Reason = model.QuotaForecastPolicyReasonUnconfirmedBoundary
		return policy
	}

	// 2. Projection-backed providers (Codex, Claude, Antigravity gemini-/claude-).
	if isProjectionWindow(normalizedProvider, w.ProviderWindowID) {
		return deriveProjectedQuotaForecastPolicy(normalizedProvider, w, nowMS, quotaObsAtMS, used, policy)
	}

	// 3. Non-projection fixed/calendar windows (e.g. Kimi, xAI, Antigravity non-projected sub-windows, generic fixed).
	return deriveDirectQuotaForecastPolicy(normalizedProvider, w, nowMS, quotaObsAtMS, used, policy)
}

func deriveProjectedQuotaForecastPolicy(
	normalizedProvider string,
	w Window,
	nowMS int64,
	quotaObsAtMS int64,
	used float64,
	policy *model.AccountQuotaForecastPolicy,
) *model.AccountQuotaForecastPolicy {
	seg := w.ForecastSegment
	acc := w.AccountingCycle
	jitter := policyBoundaryJitterMS(normalizedProvider)

	if seg != nil {
		policy.TransitionKind = seg.TransitionKind
		if seg.ObservedAtMS > 0 {
			policy.ObservedAtMS = seg.ObservedAtMS
		}
		if validPolicyPercent(seg.UsedPercent) {
			u := seg.UsedPercent
			policy.UsedPercent = &u
		}
		if seg.BaselineObservedAtMS > 0 {
			bAt := seg.BaselineObservedAtMS
			policy.BaselineObservedAtMS = &bAt
		}
		if validPolicyPercent(seg.BaselineUsedPercent) {
			bUsed := seg.BaselineUsedPercent
			policy.BaselineUsedPercent = &bUsed
		}
	}
	if acc != nil {
		if acc.StartMS > 0 {
			s := acc.StartMS
			policy.CycleStartMS = &s
		}
		if acc.EndMS > 0 {
			e := acc.EndMS
			policy.CycleEndMS = &e
		}
	}

	confirmedCurrent := hasConfirmedCurrentCycle(w.CurrentCycle)

	// Codex provisional idle-zero rollover: strictly requires a fixed window,
	// no confirmed current cycle (excludes confirmed CounterDiscontinuous cycles),
	// strict zero counter matching the quota observation, and a verified full
	// scheduled predecessor (excluding HistoryOnly, truncated, or unverified).
	if acc == nil {
		if normalizedProvider == "codex" &&
			w.WindowMode == "fixed" &&
			!confirmedCurrent &&
			used == 0 &&
			seg != nil &&
			seg.TransitionKind == "provisional" &&
			!seg.Eligible &&
			seg.UsedPercent == 0 &&
			seg.BaselineUsedPercent == 0 &&
			seg.ObservedAtMS == quotaObsAtMS {
			if prevStart, prevEnd, ok := cleanIdleZeroPreviousRange(normalizedProvider, w, nowMS); ok &&
				prevEnd <= seg.ObservedAtMS+jitter {
				policy.Mode = model.QuotaForecastPolicyModePreviousOnly
				policy.Reason = model.QuotaForecastPolicyReasonIdleZeroPrevious
				policy.CleanPreviousEligible = true
				policy.CleanPreviousStartMS = &prevStart
				policy.CleanPreviousEndMS = &prevEnd
				return policy
			}
		}
		policy.Mode = model.QuotaForecastPolicyModeRecalibrating
		policy.Reason = mapProjectionBlockReason(seg, model.QuotaForecastPolicyReasonUnconfirmedBoundary)
		return policy
	}

	if !acc.Complete {
		policy.Mode = model.QuotaForecastPolicyModeRecalibrating
		policy.Reason = mapProjectionBlockReason(seg, model.QuotaForecastPolicyReasonCycleIncomplete)
		return policy
	}

	if seg == nil || !validPolicyPercent(seg.UsedPercent) || !validPolicyPercent(seg.BaselineUsedPercent) {
		policy.Mode = model.QuotaForecastPolicyModeRecalibrating
		policy.Reason = model.QuotaForecastPolicyReasonUnconfirmedBoundary
		return policy
	}
	// Verify segment provenance matches the selected quota field observation and counter.
	if seg.ObservedAtMS != quotaObsAtMS || math.Abs(used-seg.UsedPercent) > forecastPolicyProgressEpsilon {
		policy.Mode = model.QuotaForecastPolicyModeRecalibrating
		policy.Reason = model.QuotaForecastPolicyReasonConflictingCounter
		return policy
	}
	if acc.StartMS <= 0 || acc.EndMS <= acc.StartMS || seg.ObservedAtMS < acc.StartMS || seg.ObservedAtMS >= acc.EndMS {
		policy.Mode = model.QuotaForecastPolicyModeRecalibrating
		policy.Reason = model.QuotaForecastPolicyReasonUnconfirmedBoundary
		return policy
	}

	// Verify current lifecycle state before granting any forecast eligibility.
	// Codex same-timestamp counter conflicts mark CurrentCycle.ForecastEligible=false
	// even when forecast.go selected a single snapshot; only non-Codex
	// (Claude/Antigravity) confirmed segment recovery may supersede a discontinuous
	// current cycle marker once a valid >=1pp recovery segment is established.
	if !confirmedCurrent {
		policy.Mode = model.QuotaForecastPolicyModeRecalibrating
		policy.Reason = model.QuotaForecastPolicyReasonUnconfirmedBoundary
		return policy
	}
	if w.CurrentCycle.ScheduledEndMS != nil && policyAbsInt64(acc.EndMS-*w.CurrentCycle.ScheduledEndMS) > jitter {
		policy.Mode = model.QuotaForecastPolicyModeRecalibrating
		policy.Reason = model.QuotaForecastPolicyReasonUnconfirmedBoundary
		return policy
	}
	segmentRecoveryAllowed := normalizedProvider != "codex" &&
		seg.Eligible &&
		(seg.TransitionKind == "counter_discontinuity" || seg.TransitionKind == "quota_refill")
	if !w.CurrentCycle.ForecastEligible && !segmentRecoveryAllowed {
		policy.Mode = model.QuotaForecastPolicyModeRecalibrating
		policy.Reason = model.QuotaForecastPolicyReasonConflictingCounter
		return policy
	}

	// Hard segment error reasons take precedence over threshold checks.
	if !seg.Eligible {
		switch seg.Reason {
		case model.QuotaForecastPolicyReasonConflictingCounter:
			policy.Mode = model.QuotaForecastPolicyModeRecalibrating
			policy.Reason = model.QuotaForecastPolicyReasonConflictingCounter
			return policy
		case model.QuotaForecastPolicyReasonUnconfirmedBaseline:
			policy.Mode = model.QuotaForecastPolicyModeRecalibrating
			policy.Reason = model.QuotaForecastPolicyReasonUnconfirmedBaseline
			return policy
		case model.QuotaForecastPolicyReasonUnconfirmedBoundary:
			policy.Mode = model.QuotaForecastPolicyModeRecalibrating
			policy.Reason = model.QuotaForecastPolicyReasonUnconfirmedBoundary
			return policy
		case "inactive_or_outside_period":
			policy.Mode = model.QuotaForecastPolicyModeUnavailable
			policy.Reason = model.QuotaForecastPolicyReasonWindowStale
			return policy
		}
	}

	// Clean previous eligibility: strictly scheduled, complete, unrefilled
	// current cycle with verified active lifecycle and full predecessor (A4 stays OFF).
	if w.CurrentCycle.ForecastEligible && seg.TransitionKind == "scheduled" {
		if prevStart, prevEnd, ok := cleanAccountingPreviousRange(normalizedProvider, w, nowMS); ok {
			policy.CleanPreviousEligible = true
			policy.CleanPreviousStartMS = &prevStart
			policy.CleanPreviousEndMS = &prevEnd
		}
	}

	isOriginContinuous := acc.RefillCount == 0 &&
		seg.BaselineObservedAtMS == acc.StartMS &&
		seg.BaselineUsedPercent <= forecastPolicyPercentEpsilon &&
		(seg.TransitionKind == "scheduled" ||
			seg.TransitionKind == "early_reset" ||
			seg.TransitionKind == "counter_correction")

	if isOriginContinuous {
		if seg.Eligible && seg.UsedPercent >= forecastPolicyMinUsedPercent-forecastPolicyPercentEpsilon {
			policy.Mode = model.QuotaForecastPolicyModeContinuous
			return policy
		}
		if seg.UsedPercent < forecastPolicyMinUsedPercent-forecastPolicyPercentEpsilon {
			if policy.CleanPreviousEligible {
				policy.Mode = model.QuotaForecastPolicyModePreviousOnly
				policy.Reason = model.QuotaForecastPolicyReasonCleanPreviousAvailable
				return policy
			}
			policy.Mode = model.QuotaForecastPolicyModeRecalibrating
			policy.Reason = model.QuotaForecastPolicyReasonProgressBelowThreshold
			return policy
		}
		policy.Mode = model.QuotaForecastPolicyModeRecalibrating
		policy.Reason = mapProjectionBlockReason(seg, model.QuotaForecastPolicyReasonAwaitingCounterDelta)
		return policy
	}

	// Non-origin segment (quota_refill, counter_discontinuity, or Claude/Antigravity
	// early_reset where baseline starts at first detection rather than synthetic 0).
	// Always fail-closed until observed counter advances by >= 1.0pp (or hits 100%).
	deltaPP := seg.UsedPercent - seg.BaselineUsedPercent
	deltaUsable := seg.UsedPercent >= 100-forecastPolicyPercentEpsilon ||
		deltaPP >= forecastPolicyMinSegmentDeltaPP-forecastPolicyPercentEpsilon
	if seg.Eligible && seg.ObservedAtMS > seg.BaselineObservedAtMS && deltaUsable {
		policy.Mode = model.QuotaForecastPolicyModeSegmentDelta
		return policy
	}

	policy.Mode = model.QuotaForecastPolicyModeRecalibrating
	policy.Reason = model.QuotaForecastPolicyReasonAwaitingCounterDelta
	return policy
}

func deriveDirectQuotaForecastPolicy(
	normalizedProvider string,
	w Window,
	nowMS int64,
	quotaObsAtMS int64,
	used float64,
	policy *model.AccountQuotaForecastPolicy,
) *model.AccountQuotaForecastPolicy {
	// Fixed or calendar non-projection window (e.g. Kimi, xAI, Antigravity
	// non-gemini/claude sub-windows, generic fixed windows).
	reliableBoundary := (w.BoundaryAccuracy == "exact" || w.BoundaryAccuracy == "derived") &&
		w.CycleStartMS != nil && w.CycleEndMS != nil &&
		*w.CycleStartMS > 0 && *w.CycleEndMS > *w.CycleStartMS &&
		quotaObsAtMS >= *w.CycleStartMS && quotaObsAtMS < *w.CycleEndMS
	if !reliableBoundary {
		if w.CycleStartMS == nil || w.CycleEndMS == nil {
			policy.Mode = model.QuotaForecastPolicyModeUnavailable
			policy.Reason = model.QuotaForecastPolicyReasonUnconfirmedBoundary
			return policy
		}
		policy.Mode = model.QuotaForecastPolicyModeRecalibrating
		policy.Reason = model.QuotaForecastPolicyReasonUnconfirmedBoundary
		return policy
	}

	// Respect lineage era bounds when fenced by Query.
	if (w.projectionQuery.ValidFromMS > 0 && *w.CycleStartMS < w.projectionQuery.ValidFromMS) ||
		(w.projectionQuery.ValidUntilMS > 0 && *w.CycleEndMS > w.projectionQuery.ValidUntilMS) {
		policy.Mode = model.QuotaForecastPolicyModeRecalibrating
		policy.Reason = model.QuotaForecastPolicyReasonUnconfirmedBoundary
		return policy
	}

	requiresLifecycle := requiresConfirmedQuotaLifecycle(normalizedProvider)
	hasLifecycle := w.CurrentCycle != nil || w.PreviousCycle != nil || (w.Availability != "" && w.Availability != "unknown")
	if requiresLifecycle {
		if !hasConfirmedCurrentCycle(w.CurrentCycle) || !w.CurrentCycle.ForecastEligible {
			policy.Mode = model.QuotaForecastPolicyModeRecalibrating
			policy.Reason = model.QuotaForecastPolicyReasonUnconfirmedBoundary
			return policy
		}
	} else if hasLifecycle {
		if w.CurrentCycle != nil && (!hasConfirmedCurrentCycle(w.CurrentCycle) || !w.CurrentCycle.ForecastEligible) {
			policy.Mode = model.QuotaForecastPolicyModeRecalibrating
			policy.Reason = model.QuotaForecastPolicyReasonUnconfirmedBoundary
			return policy
		}
	}

	// Early/provider reset guard for direct windows without a ForecastSegment:
	// without an independently confirmed segment recovery baseline, partial
	// usage after detection must not be divided by cumulative progress.
	if w.PreviousCycle != nil && isEarlyResetEndReason(w.PreviousCycle.EndReason) {
		actualStart := *w.CycleStartMS
		if w.CurrentCycle != nil && w.CurrentCycle.ActualStartMS > 0 {
			actualStart = w.CurrentCycle.ActualStartMS
		}
		progressAtBoundary := quotaObsAtMS <= actualStart
		resetStartNotScheduled := w.CurrentCycle == nil ||
			w.CurrentCycle.ScheduledStartMS == nil ||
			w.CurrentCycle.ActualStartMS != *w.CurrentCycle.ScheduledStartMS
		if requiresLifecycle || progressAtBoundary || resetStartNotScheduled {
			policy.TransitionKind = "early_reset"
			policy.Mode = model.QuotaForecastPolicyModeRecalibrating
			policy.Reason = model.QuotaForecastPolicyReasonAwaitingCounterDelta
			return policy
		}
	}

	if !w.previousCycleFromAncestor {
		if prevStart, prevEnd, ok := cleanLifecyclePreviousRange(normalizedProvider, w.PreviousCycle, policyNominalDurationSeconds(w), nowMS); ok &&
			prevEnd <= *w.CycleStartMS+policyBoundaryJitterMS(normalizedProvider) {
			policy.CleanPreviousEligible = true
			policy.CleanPreviousStartMS = &prevStart
			policy.CleanPreviousEndMS = &prevEnd
		}
	}

	if used >= forecastPolicyMinUsedPercent-forecastPolicyPercentEpsilon {
		policy.Mode = model.QuotaForecastPolicyModeContinuous
		return policy
	}
	if policy.CleanPreviousEligible {
		policy.Mode = model.QuotaForecastPolicyModePreviousOnly
		policy.Reason = model.QuotaForecastPolicyReasonCleanPreviousAvailable
		return policy
	}
	policy.Mode = model.QuotaForecastPolicyModeRecalibrating
	policy.Reason = model.QuotaForecastPolicyReasonProgressBelowThreshold
	return policy
}

func isProjectionWindow(normalizedProvider, providerWindowID string) bool {
	switch normalizedProvider {
	case "codex", "claude":
		return true
	case "antigravity":
		id := strings.ToLower(strings.TrimSpace(providerWindowID))
		return strings.HasPrefix(id, "gemini-") || strings.HasPrefix(id, "claude-")
	default:
		return false
	}
}

func requiresConfirmedQuotaLifecycle(normalizedProvider string) bool {
	switch normalizedProvider {
	case "codex", "claude", "antigravity":
		return true
	default:
		return false
	}
}

func hasConfirmedCurrentCycle(c *Cycle) bool {
	return c != nil &&
		c.State == "active" &&
		c.ActualEndMS == nil &&
		(c.BoundaryAccuracy == "exact" || c.BoundaryAccuracy == "derived") &&
		c.ActualStartMS > 0 &&
		c.ScheduledEndMS != nil &&
		*c.ScheduledEndMS > c.ActualStartMS
}

func isEarlyResetEndReason(reason string) bool {
	return reason == "early_reset" || reason == "provider_reset"
}

func policyQuotaObservedAtMS(w Window) int64 {
	if src, ok := w.FieldSources["quota"]; ok && src.ObservedAtMS > 0 {
		return src.ObservedAtMS
	}
	return w.ObservedAtMS
}

func policyWindowUsedPercent(w Window) (float64, bool) {
	var used float64
	switch {
	case w.UsedPercent != nil:
		used = *w.UsedPercent
	case w.RemainingPercent != nil:
		used = 100 - *w.RemainingPercent
	default:
		return 0, false
	}
	return used, validPolicyPercent(used)
}

func validPolicyPercent(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 && v <= 100
}

func policyBoundaryJitterMS(normalizedProvider string) int64 {
	if normalizedProvider == "codex" {
		return quotasnapshotrepo.PreviousCycleOverlapJitterMS
	}
	return forecastPolicyRoundingJitterMS
}

func policyAbsInt64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

func policyNominalDurationSeconds(w Window) *int64 {
	if w.CurrentCycle != nil && w.CurrentCycle.DurationSeconds != nil && *w.CurrentCycle.DurationSeconds > 0 {
		return w.CurrentCycle.DurationSeconds
	}
	if w.DurationSeconds != nil && *w.DurationSeconds > 0 {
		return w.DurationSeconds
	}
	return nil
}

func cleanAccountingPreviousRange(normalizedProvider string, w Window, nowMS int64) (int64, int64, bool) {
	if w.accountingPreviousFromAncestor {
		return 0, 0, false
	}
	acc := w.AccountingCycle
	if acc == nil || !acc.Complete || acc.RefillCount > 0 ||
		acc.PreviousStartMS == nil || acc.PreviousEndMS == nil {
		return 0, 0, false
	}
	prevStart, prevEnd := *acc.PreviousStartMS, *acc.PreviousEndMS
	if prevStart <= 0 || prevEnd <= prevStart || prevEnd > nowMS {
		return 0, 0, false
	}
	if dur := policyNominalDurationSeconds(w); dur != nil && *dur > 0 {
		minDurMS := float64(*dur) * 1000 * forecastPolicyMinDurationRatio
		if float64(prevEnd-prevStart) < minDurMS {
			return 0, 0, false
		}
	}
	if prev := w.PreviousCycle; prev != nil && prev.ScheduledEndMS != nil {
		if policyAbsInt64(*prev.ScheduledEndMS-prevEnd) <= policyBoundaryJitterMS(normalizedProvider) {
			if prev.HistoryOnly || !prev.ForecastEligible || prev.EndReason != "scheduled" {
				return 0, 0, false
			}
		}
	}
	return prevStart, prevEnd, true
}

func cleanIdleZeroPreviousRange(normalizedProvider string, w Window, nowMS int64) (int64, int64, bool) {
	// Reject as-of bridged ancestor windows or ancestor-sourced predecessors,
	// where ListWindowStatesAsOf does not recompute CounterDiscontinuous and
	// overlap-bridged predecessors may predate the lineage era.
	if w.previousCycleFromAncestor || w.projectionQuery.ValidUntilMS > 0 {
		return 0, 0, false
	}
	prev := w.PreviousCycle
	prevStart, prevEnd, ok := cleanLifecyclePreviousRange(normalizedProvider, prev, policyNominalDurationSeconds(w), nowMS)
	if !ok {
		return 0, 0, false
	}
	if w.projectionQuery.ValidFromMS > 0 && prevStart < w.projectionQuery.ValidFromMS {
		return 0, 0, false
	}
	// If PreviousCycle came from a different activation than CurrentCycle,
	// require exact scheduled alignment matching service.go's cross-activation bridge.
	if w.CurrentCycle != nil && prev.ActivationID > 0 && w.CurrentCycle.ActivationID > 0 &&
		prev.ActivationID != w.CurrentCycle.ActivationID {
		if prev.ScheduledStartMS == nil || prev.ScheduledEndMS == nil ||
			prev.ActualStartMS != *prev.ScheduledStartMS || *prev.ActualEndMS != *prev.ScheduledEndMS {
			return 0, 0, false
		}
	}
	return prevStart, prevEnd, true
}

func cleanLifecyclePreviousRange(normalizedProvider string, prev *Cycle, nominalDurationSec *int64, nowMS int64) (int64, int64, bool) {
	if prev == nil || prev.HistoryOnly || !prev.ForecastEligible || prev.EndReason != "scheduled" ||
		(prev.BoundaryAccuracy != "exact" && prev.BoundaryAccuracy != "derived") ||
		prev.ActualStartMS <= 0 || prev.ActualEndMS == nil || *prev.ActualEndMS <= prev.ActualStartMS ||
		*prev.ActualEndMS > nowMS {
		return 0, 0, false
	}
	jitter := policyBoundaryJitterMS(normalizedProvider)
	if prev.ScheduledStartMS != nil && policyAbsInt64(prev.ActualStartMS-*prev.ScheduledStartMS) > jitter {
		return 0, 0, false
	}
	if prev.ScheduledEndMS != nil && policyAbsInt64(*prev.ActualEndMS-*prev.ScheduledEndMS) > jitter {
		return 0, 0, false
	}
	if nominalDurationSec != nil && *nominalDurationSec > 0 {
		if prev.DurationSeconds != nil && *prev.DurationSeconds > 0 && *prev.DurationSeconds != *nominalDurationSec {
			return 0, 0, false
		}
		minDurMS := float64(*nominalDurationSec) * 1000 * forecastPolicyMinDurationRatio
		if float64(*prev.ActualEndMS-prev.ActualStartMS) < minDurMS {
			return 0, 0, false
		}
	}
	return prev.ActualStartMS, *prev.ActualEndMS, true
}

func mapProjectionBlockReason(seg *model.AccountQuotaForecastSegment, fallback string) string {
	if seg == nil {
		return fallback
	}
	switch seg.Reason {
	case model.QuotaForecastPolicyReasonConflictingCounter:
		return model.QuotaForecastPolicyReasonConflictingCounter
	case model.QuotaForecastPolicyReasonUnconfirmedBaseline:
		return model.QuotaForecastPolicyReasonUnconfirmedBaseline
	case model.QuotaForecastPolicyReasonUnconfirmedBoundary:
		return model.QuotaForecastPolicyReasonUnconfirmedBoundary
	case "insufficient_counter_delta":
		if fallback == model.QuotaForecastPolicyReasonCycleIncomplete {
			return model.QuotaForecastPolicyReasonCycleIncomplete
		}
		return model.QuotaForecastPolicyReasonAwaitingCounterDelta
	default:
		return fallback
	}
}
