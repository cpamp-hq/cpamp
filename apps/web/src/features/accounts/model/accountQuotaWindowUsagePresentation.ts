import type {
  MonitoringAccountWindowModelScope,
  MonitoringAccountWindowUsageItem,
} from '@/services/api/usageService';
import type { AccountQuotaDisplayWindow } from './accountQuotaDisplayWindows';
import type { AccountRow } from './accountRows';
import {
  computeRemainingForecastMetrics,
  estimateWindowUsage,
  FORECAST_COST_EPSILON,
  type WindowUsageForecast,
  type WindowUsageForecastMetrics,
} from './estimateWindowUsage';
import {
  accountWindowUsageRequestKey,
  maxForecastObservationAgeMs,
} from './accountWindowUsageRows';
import {
  isAccountingCycleConsistentWithCurrentCycle,
  isValidAccountingCycle,
  isValidAccountingPreviousPeriod,
  isValidForecastPolicy,
  isValidForecastSegment,
  type AccountQuotaAccountingCycleDefinition,
  type AccountQuotaBoundaryAccuracy,
  type AccountQuotaCycleDefinition,
  type AccountQuotaForecastPolicyDefinition,
  type AccountQuotaForecastSegmentDefinition,
} from './accountQuotaWindowDefinitions';
import {
  POLICY_PERCENT_EPSILON,
  deriveLegacyForecastPolicy,
  readQuotaProgressObservedAtMs,
  readWindowUsedPercent,
  requiresConfirmedQuotaLifecycle,
} from './accountQuotaLegacyForecastPolicy';

export { FORECAST_COST_EPSILON, requiresConfirmedQuotaLifecycle };

export type AccountQuotaForecastState =
  | 'ready'
  | 'approximate'
  | 'recalibrating'
  | 'insufficient_evidence'
  | 'unavailable';

export interface AccountDetailWindowUsageSummary {
  matched: boolean;
  fromMs: number;
  toMs: number;
  totalRequests: number;
  successCalls: number;
  failureCalls: number;
  totalTokens: number;
  totalCost: number;
  successRate: number | null;
  lastSeenMs: number | null;
  syncStatus: string;
  scopeMatchStatus: string;
  unmatchedRequests: number;
  coverageIncomplete?: boolean;
  pricingPartial?: boolean;
  pricingUnavailable?: boolean;
}

export interface AccountQuotaWindowUsagePresentationInput
  extends Omit<Partial<AccountQuotaDisplayWindow>, 'windowMode'> {
  key: string;
  providerWindowId?: string;
  modelScope?: MonitoringAccountWindowModelScope;
  windowMode?: AccountQuotaDisplayWindow['windowMode'];
  boundaryAccuracy?: AccountQuotaBoundaryAccuracy;
  stale?: boolean;
  availability?: string;
  currentCycle?: AccountQuotaCycleDefinition | null;
  previousCycle?: AccountQuotaCycleDefinition | null;
  accountingCycle?: AccountQuotaAccountingCycleDefinition | null;
  forecastSegment?: AccountQuotaForecastSegmentDefinition | null;
  forecastPolicy?: AccountQuotaForecastPolicyDefinition | null;
  snapshotUnavailable?: boolean;
}

export interface AccountQuotaWindowUsagePresentation {
  providerWindowId: string;
  currentUsage: AccountDetailWindowUsageSummary | null;
  previousUsage: AccountDetailWindowUsageSummary | null;
  previousPeriod?: 'previous_equal_range';
  forecast: WindowUsageForecast | null;
  forecastRemaining: WindowUsageForecastMetrics | null;
  forecastObservedAtMs: number | null;
  hasTrustedCurrentActual: boolean;
  currentCost: number | null;
  currentTokens: number | null;
  forecastCost: number | null;
  forecastTokens: number | null;
  forecastState: AccountQuotaForecastState;
  forecastReason: string | null;
}

const MIN_FORECAST_USED_PERCENT = 1;
const MIN_SEGMENT_DELTA_PERCENT = 1;

export const toWindowUsageSummary = (
  item: MonitoringAccountWindowUsageItem | undefined
): AccountDetailWindowUsageSummary | null => {
  if (!item) return null;
  const pricingUnavailable = item.pricing_unavailable === true;
  const pricingPartial = item.pricing_partial === true;
  return {
    matched: item.matched,
    fromMs: item.from_ms,
    toMs: item.to_ms,
    totalRequests: item.total_requests,
    successCalls: item.success_calls,
    failureCalls: item.failure_calls,
    totalTokens: item.total_tokens,
    totalCost: item.total_cost,
    successRate: item.success_rate ?? null,
    lastSeenMs: item.last_seen_ms ?? null,
    syncStatus: item.sync_status,
    scopeMatchStatus: item.scope_match_status ?? 'complete',
    unmatchedRequests: item.unmatched_requests ?? 0,
    coverageIncomplete: item.coverage_incomplete === true,
    pricingPartial,
    pricingUnavailable,
  };
};

const isPositiveMs = (value: number | null | undefined): value is number =>
  typeof value === 'number' && Number.isFinite(value) && value > 0;

const isTrustedCostSummary = (item: AccountDetailWindowUsageSummary | null): boolean =>
  item !== null && item.pricingUnavailable !== true && item.pricingPartial !== true;

const summaryToMetrics = (item: AccountDetailWindowUsageSummary): WindowUsageForecastMetrics => ({
  requests: item.totalRequests,
  tokens: item.totalTokens,
  cost: item.totalCost,
});

const isUsableActual = (m: WindowUsageForecastMetrics): boolean =>
  Number.isFinite(m.requests) &&
  Number.isFinite(m.tokens) &&
  Number.isFinite(m.cost) &&
  m.requests >= 0 &&
  m.tokens >= 0 &&
  m.cost >= 0;

const isTrustedUsageSlice = (
  item: AccountDetailWindowUsageSummary | null,
  expectedFromMs?: number | null,
  expectedToMs?: number | null
): item is AccountDetailWindowUsageSummary =>
  item !== null &&
  item.matched === true &&
  item.syncStatus === 'ready' &&
  item.scopeMatchStatus === 'complete' &&
  item.coverageIncomplete !== true &&
  (expectedFromMs === undefined || expectedFromMs === null || item.fromMs === expectedFromMs) &&
  (expectedToMs === undefined || expectedToMs === null || item.toMs === expectedToMs) &&
  isUsableActual(summaryToMetrics(item));

const isMonotonicSuperset = (
  superset: AccountDetailWindowUsageSummary,
  subset: AccountDetailWindowUsageSummary
): boolean =>
  superset.totalRequests >= subset.totalRequests &&
  superset.totalTokens >= subset.totalTokens &&
  (!isTrustedCostSummary(superset) ||
    !isTrustedCostSummary(subset) ||
    superset.totalCost + FORECAST_COST_EPSILON >= subset.totalCost);

const isTotalConsistentWithActual = (
  forecast: WindowUsageForecastMetrics,
  actual: WindowUsageForecastMetrics,
  checkCost = true
): boolean =>
  forecast.requests >= actual.requests &&
  forecast.tokens >= actual.tokens &&
  (!checkCost || forecast.cost + FORECAST_COST_EPSILON >= actual.cost);

const computeRemainingMetrics = (
  forecast: WindowUsageForecastMetrics,
  actual: WindowUsageForecastMetrics,
  costUnavailable: boolean
): WindowUsageForecastMetrics => {
  const remaining = computeRemainingForecastMetrics(forecast, actual);
  return costUnavailable ? { ...remaining, cost: 0, costUnavailable: true } : remaining;
};

export const resolveAccountQuotaWindowUsageAndForecast = (
  row: AccountRow,
  window: AccountQuotaWindowUsagePresentationInput,
  windowUsageByKey: Map<string, MonitoringAccountWindowUsageItem>,
  asOfMs?: number
): AccountQuotaWindowUsagePresentation => {
  const providerWindowId = window.providerWindowId ?? window.key;
  const currentUsage = toWindowUsageSummary(
    windowUsageByKey.get(
      accountWindowUsageRequestKey(row.selectionKey, providerWindowId, 'current', window.modelScope)
    )
  );
  const observedUsage = toWindowUsageSummary(
    windowUsageByKey.get(
      accountWindowUsageRequestKey(
        row.selectionKey,
        providerWindowId,
        'current',
        window.modelScope,
        'observed'
      )
    )
  );
  const segmentUsage = toWindowUsageSummary(
    windowUsageByKey.get(
      accountWindowUsageRequestKey(
        row.selectionKey,
        providerWindowId,
        'current',
        window.modelScope,
        'segment'
      )
    )
  );
  const previousUsagePeriodKey =
    window.windowMode === 'rolling' ? 'previous_equal_range' : 'previous';
  const rawPreviousUsage = toWindowUsageSummary(
    windowUsageByKey.get(
      accountWindowUsageRequestKey(
        row.selectionKey,
        providerWindowId,
        previousUsagePeriodKey,
        window.modelScope
      )
    )
  );

  const scopeAllowsUsage = window.modelScope?.complete !== false;
  const hasFiniteWindowMode =
    window.windowMode === undefined ||
    window.windowMode === 'fixed' ||
    window.windowMode === 'calendar';
  const lifecycleActive =
    window.availability === undefined ||
    (window.availability !== 'inactive' && window.availability !== 'pending_absent');
  const hasLifecycleEvidence =
    window.currentCycle !== undefined ||
    window.previousCycle !== undefined ||
    window.availability !== undefined;
  const currentCycle = window.currentCycle ?? null;
  const previousCycle = window.previousCycle ?? null;
  const hasAccountingField = window.accountingCycle !== undefined;
  const accountingCycleObj = isValidAccountingCycle(window.accountingCycle)
    ? window.accountingCycle
    : null;
  const accountingPreviousPeriod =
    accountingCycleObj && isValidAccountingPreviousPeriod(accountingCycleObj.previousPeriod)
      ? accountingCycleObj.previousPeriod
      : null;
  const previousPeriod: 'previous_equal_range' | undefined =
    window.windowMode === 'rolling' ? 'previous_equal_range' : undefined;

  // Previous usage display matching (keeps historyOnly / previousPeriod display intact).
  let previousUsage: AccountDetailWindowUsageSummary | null = rawPreviousUsage;
  if (rawPreviousUsage !== null && hasAccountingField && window.windowMode !== 'rolling') {
    const hasNativePrev =
      accountingCycleObj !== null &&
      accountingCycleObj.previousStartMs != null &&
      accountingCycleObj.previousEndMs != null;
    const matchesNativePrev =
      hasNativePrev &&
      rawPreviousUsage.fromMs === accountingCycleObj!.previousStartMs &&
      rawPreviousUsage.toMs === accountingCycleObj!.previousEndMs;
    const matchesPeriodPrev =
      !hasNativePrev &&
      accountingPreviousPeriod !== null &&
      rawPreviousUsage.fromMs === accountingPreviousPeriod.startMs &&
      rawPreviousUsage.toMs === accountingPreviousPeriod.endMs;
    const matchesLifecyclePrev =
      !hasNativePrev &&
      accountingCycleObj?.previousPeriod === undefined &&
      previousCycle !== null &&
      typeof previousCycle.actualStartMs === 'number' &&
      typeof previousCycle.actualEndMs === 'number' &&
      rawPreviousUsage.fromMs === previousCycle.actualStartMs &&
      rawPreviousUsage.toMs === previousCycle.actualEndMs;
    if (!matchesNativePrev && !matchesPeriodPrev && !matchesLifecyclePrev) {
      previousUsage = null;
    }
  }

  // Current usage trusted actual verification (independent of forecast policy).
  const accountingCycleConflict =
    accountingCycleObj !== null &&
    !isAccountingCycleConsistentWithCurrentCycle(accountingCycleObj, currentCycle);
  const expectedCurrentStartMs =
    accountingCycleObj?.startMs ??
    (isPositiveMs(window.forecastPolicy?.cycleStartMs) ? window.forecastPolicy.cycleStartMs : null) ??
    (isPositiveMs(currentCycle?.actualStartMs) ? currentCycle.actualStartMs : null) ??
    (isPositiveMs(window.cycleStartMs) ? window.cycleStartMs : null);
  const expectedCurrentEndMs =
    accountingCycleObj?.endMs ??
    (isPositiveMs(window.forecastPolicy?.cycleEndMs) ? window.forecastPolicy.cycleEndMs : null) ??
    (isPositiveMs(currentCycle?.scheduledEndMs) ? currentCycle.scheduledEndMs : null) ??
    (isPositiveMs(window.cycleEndMs) ? window.cycleEndMs : null);

  const hasConfirmedCurrentCycle = Boolean(
    currentCycle &&
      currentCycle.state === 'active' &&
      currentCycle.actualEndMs === null &&
      (currentCycle.boundaryAccuracy === 'exact' || currentCycle.boundaryAccuracy === 'derived') &&
      isPositiveMs(currentCycle.actualStartMs) &&
      isPositiveMs(currentCycle.scheduledEndMs) &&
      currentCycle.scheduledEndMs > currentCycle.actualStartMs
  );
  const currentActualLifecycleReady =
    !requiresConfirmedQuotaLifecycle(row.provider) ||
    hasConfirmedCurrentCycle ||
    (isValidForecastPolicy(window.forecastPolicy) &&
      isPositiveMs(window.forecastPolicy.cycleStartMs) &&
      isPositiveMs(window.forecastPolicy.cycleEndMs));
  const currentUsageWithinCycleRange =
    currentUsage !== null &&
    !accountingCycleConflict &&
    (!hasLifecycleEvidence ||
      ((expectedCurrentStartMs === null || currentUsage.fromMs === expectedCurrentStartMs) &&
        (expectedCurrentEndMs === null || currentUsage.toMs <= expectedCurrentEndMs)));

  const hasTrustedCurrentActual =
    scopeAllowsUsage &&
    currentActualLifecycleReady &&
    currentUsage !== null &&
    currentUsage.matched === true &&
    currentUsage.syncStatus === 'ready' &&
    currentUsage.scopeMatchStatus === 'complete' &&
    currentUsage.coverageIncomplete !== true &&
    currentUsageWithinCycleRange &&
    isUsableActual(summaryToMetrics(currentUsage));

  const trustedCurrentActual =
    hasTrustedCurrentActual && currentUsage ? summaryToMetrics(currentUsage) : null;
  const hasTrustedCurrentCost = hasTrustedCurrentActual && isTrustedCostSummary(currentUsage);

  const hasDisplayableCurrentCost = hasTrustedCurrentCost;

  const buildResult = (
    forecast: WindowUsageForecast | null,
    forecastRemaining: WindowUsageForecastMetrics | null,
    forecastObservedAtMs: number | null,
    forecastState: AccountQuotaForecastState,
    forecastReason: string | null,
    allowStandalonePreviousListValues = false
  ): AccountQuotaWindowUsagePresentation => {
    const hasTrustedForecastCost =
      forecast !== null &&
      forecast.costUnavailable !== true &&
      (forecast.basis === 'previous'
        ? isTrustedCostSummary(previousUsage)
        : forecast.basis === 'segment_delta'
          ? hasTrustedCurrentCost &&
            (observedUsage ? isTrustedCostSummary(observedUsage) : true) &&
            isTrustedCostSummary(segmentUsage)
          : hasTrustedCurrentCost &&
            (observedUsage ? isTrustedCostSummary(observedUsage) : true));
    const hasTrustedForecastRemainingCost =
      hasTrustedForecastCost &&
      (currentUsage === null ? true : hasTrustedCurrentCost) &&
      (observedUsage !== null ? isTrustedCostSummary(observedUsage) : true);
    const publishedForecast =
      forecast !== null && !hasTrustedForecastCost
        ? { ...forecast, cost: 0, costUnavailable: true }
        : forecast;
    const publishedRemaining =
      forecastRemaining !== null && !hasTrustedForecastRemainingCost
        ? { ...forecastRemaining, cost: 0, costUnavailable: true }
        : forecastRemaining;

    return {
      providerWindowId,
      currentUsage,
      previousUsage,
      ...(previousPeriod ? { previousPeriod } : {}),
      forecast: publishedForecast,
      forecastRemaining: publishedRemaining,
      forecastObservedAtMs,
      hasTrustedCurrentActual,
      currentCost: hasDisplayableCurrentCost && trustedCurrentActual ? trustedCurrentActual.cost : null,
      currentTokens: trustedCurrentActual?.tokens ?? null,
      forecastCost:
        (hasTrustedCurrentActual || allowStandalonePreviousListValues) &&
        publishedForecast &&
        hasTrustedForecastCost
          ? publishedForecast.cost
          : null,
      forecastTokens:
        (hasTrustedCurrentActual || allowStandalonePreviousListValues) && publishedForecast
          ? publishedForecast.tokens
          : null,
      forecastState,
      forecastReason,
    };
  };

  // Hard cross-source availability / snapshot failure guards.
  if (!lifecycleActive || window.stale === true || !hasFiniteWindowMode || !scopeAllowsUsage) {
    return buildResult(null, null, null, 'unavailable', null);
  }
  if (window.snapshotUnavailable === true) {
    return buildResult(null, null, null, 'insufficient_evidence', 'snapshot_unavailable');
  }

  const usedPercent = readWindowUsedPercent(window);
  const quotaObsMs = readQuotaProgressObservedAtMs(window);

  // Resolve effective quota policy: prefer backend `forecastPolicy` authority directly.
  let policy: AccountQuotaForecastPolicyDefinition;
  if (window.forecastPolicy !== undefined) {
    if (!isValidForecastPolicy(window.forecastPolicy)) {
      return buildResult(null, null, null, 'recalibrating', 'unconfirmed_boundary');
    }
    policy = window.forecastPolicy;
    // Cross-check browser-local quota progress against backend policy for ALL
    // forecast-producing modes (continuous, segment_delta, and previous_only),
    // including remaining-only overrides or missing/shifted observation clocks.
    const effectiveWindowUsed =
      usedPercent !== null
        ? usedPercent
        : typeof window.remainingPercent === 'number' &&
            Number.isFinite(window.remainingPercent) &&
            window.remainingPercent >= 0 &&
            window.remainingPercent <= 100
          ? 100 - window.remainingPercent
          : null;
    if (
      policy.mode === 'continuous' ||
      policy.mode === 'segment_delta' ||
      policy.mode === 'previous_only'
    ) {
      const usedMismatch =
        typeof policy.usedPercent === 'number' &&
        (effectiveWindowUsed === null ||
          Math.abs(effectiveWindowUsed - policy.usedPercent) > POLICY_PERCENT_EPSILON);
      // Remaining-only snapshots intentionally omit quotaProgressObservedAtMs
      // while preserving field_sources.quota timestamp in quotaObservedAtMs;
      // never fall back to metadata-only observedAtMs.
      const effectivePolicyQuotaObsMs =
        quotaObsMs !== null
          ? quotaObsMs
          : usedPercent === null &&
              effectiveWindowUsed !== null &&
              isPositiveMs(window.quotaObservedAtMs)
            ? window.quotaObservedAtMs
            : null;
      const obsMismatch =
        isPositiveMs(policy.observedAtMs) &&
        (effectivePolicyQuotaObsMs === null || effectivePolicyQuotaObsMs !== policy.observedAtMs);
      if (usedMismatch || obsMismatch) {
        return buildResult(null, null, null, 'recalibrating', 'conflicting_or_unconfirmed_counter');
      }
    }
  } else {
    policy = deriveLegacyForecastPolicy(row, window);
  }

  if (policy.mode === 'unavailable') {
    return buildResult(null, null, null, 'unavailable', policy.reason ?? null);
  }

  if (policy.mode === 'recalibrating') {
    const isInsufficient =
      (policy.reason === 'progress_below_threshold' && policy.transitionKind !== 'early_reset') ||
      policy.transitionKind === 'provisional' ||
      policy.reason === 'missing_lifecycle' ||
      policy.reason === 'lifecycle_not_eligible';
    return buildResult(
      null,
      null,
      null,
      isInsufficient ? 'insufficient_evidence' : 'recalibrating',
      policy.reason ?? null
    );
  }

  const tryCleanPreviousFallback = (
    requireIdleZero: boolean,
    obsAtMs: number | null
  ): AccountQuotaWindowUsagePresentation | null => {
    const enforceExactPrevBounds = window.forecastPolicy !== undefined || hasAccountingField;
    const hasExactPrevBounds =
      isPositiveMs(policy.cleanPreviousStartMs) && isPositiveMs(policy.cleanPreviousEndMs);
    if (
      !policy.cleanPreviousEligible ||
      currentUsage?.coverageIncomplete === true ||
      observedUsage?.coverageIncomplete === true ||
      (enforceExactPrevBounds && !hasExactPrevBounds) ||
      !isTrustedUsageSlice(
        previousUsage,
        enforceExactPrevBounds ? policy.cleanPreviousStartMs : null,
        enforceExactPrevBounds ? policy.cleanPreviousEndMs : null
      ) ||
      previousUsage.totalRequests <= 0
    ) {
      return null;
    }
    if (
      window.forecastPolicy !== undefined &&
      obsAtMs !== null &&
      currentUsage !== null &&
      currentUsage.toMs < obsAtMs
    ) {
      return null;
    }
    if (
      obsAtMs !== null &&
      currentUsage?.matched === true &&
      currentUsage.scopeMatchStatus === 'complete' &&
      currentUsage.lastSeenMs !== null &&
      currentUsage.lastSeenMs > obsAtMs
    ) {
      return null;
    }
    if (requireIdleZero && currentUsage?.matched === true && currentUsage.totalRequests > 0) {
      return null;
    }
    const checkPrevCost = isTrustedCostSummary(previousUsage) && hasTrustedCurrentCost;
    if (
      trustedCurrentActual &&
      !isTotalConsistentWithActual(summaryToMetrics(previousUsage), trustedCurrentActual, checkPrevCost)
    ) {
      return null;
    }
    const prevCostUnavailable = !isTrustedCostSummary(previousUsage);
    const candidate: WindowUsageForecast = {
      requests: previousUsage.totalRequests,
      tokens: previousUsage.totalTokens,
      cost: previousUsage.totalCost,
      basis: 'previous',
      ...(prevCostUnavailable ? { costUnavailable: true } : {}),
    };
    const remaining = trustedCurrentActual
      ? computeRemainingMetrics(candidate, trustedCurrentActual, prevCostUnavailable || !hasTrustedCurrentCost)
      : null;
    const allowStandaloneListPrev =
      requireIdleZero ||
      (row.provider === 'codex' &&
        usedPercent === 0 &&
        currentUsage !== null &&
        (currentUsage.syncStatus === 'ready' || currentUsage.syncStatus === 'empty') &&
        currentUsage.scopeMatchStatus === 'complete' &&
        currentUsage.totalRequests === 0);
    return buildResult(
      candidate,
      remaining,
      null,
      'ready',
      policy.reason ?? 'clean_previous_available',
      allowStandaloneListPrev
    );
  };

  if (policy.mode === 'previous_only') {
    const prevObsAtMs = isPositiveMs(policy.observedAtMs) ? policy.observedAtMs : quotaObsMs;
    return (
      tryCleanPreviousFallback(policy.reason === 'idle_zero_previous_available', prevObsAtMs) ??
      buildResult(null, null, null, 'insufficient_evidence', policy.reason ?? null)
    );
  }

  // Modes: continuous & segment_delta.
  const obsAtMs = isPositiveMs(policy.observedAtMs) ? policy.observedAtMs : quotaObsMs;
  const policyUsed = typeof policy.usedPercent === 'number' ? policy.usedPercent : usedPercent;
  const cycleStartMs = isPositiveMs(policy.cycleStartMs)
    ? policy.cycleStartMs
    : expectedCurrentStartMs;

  if (
    obsAtMs === null ||
    policyUsed === null ||
    !hasTrustedCurrentActual ||
    !trustedCurrentActual ||
    !currentUsage
  ) {
    if (
      policy.mode === 'continuous' &&
      currentUsage?.coverageIncomplete !== true &&
      observedUsage?.coverageIncomplete !== true &&
      (!currentUsage || !currentUsage.matched)
    ) {
      const prevRes = tryCleanPreviousFallback(false, obsAtMs);
      if (prevRes) return prevRes;
    }
    return buildResult(
      null,
      null,
      null,
      policy.mode === 'segment_delta' ? 'recalibrating' : 'insufficient_evidence',
      policy.reason ?? null
    );
  }

  const isLagging = currentUsage.lastSeenMs !== null && currentUsage.lastSeenMs > obsAtMs;
  const effectiveNowMs =
    typeof asOfMs === 'number' && Number.isFinite(asOfMs)
      ? Math.max(asOfMs, currentUsage.toMs, currentUsage.lastSeenMs ?? 0)
      : Math.max(currentUsage.toMs, currentUsage.lastSeenMs ?? 0);
  const obsAgeMs = Math.max(0, effectiveNowMs - obsAtMs);
  const maxAgeMs = maxForecastObservationAgeMs(row.provider);
  const alignedObservedOk =
    isTrustedUsageSlice(observedUsage, cycleStartMs, obsAtMs + 1) &&
    (observedUsage.toMs > currentUsage.toMs
      ? isMonotonicSuperset(observedUsage, currentUsage)
      : isMonotonicSuperset(currentUsage, observedUsage));

  if (policy.mode === 'continuous') {
    if (policyUsed < MIN_FORECAST_USED_PERCENT - POLICY_PERCENT_EPSILON) {
      return buildResult(null, null, null, 'insufficient_evidence', 'progress_below_threshold');
    }

    // Never divide an older pre-observation usage slice (`currentUsage.toMs < obsAtMs`)
    // by a newer quota counter while usage refresh is still catching up.
    if (
      (window.forecastPolicy !== undefined || hasLifecycleEvidence) &&
      currentUsage.toMs < obsAtMs
    ) {
      return buildResult(null, null, null, 'insufficient_evidence', 'usage_pre_observation');
    }

    let basisSlice: AccountDetailWindowUsageSummary;
    let state: AccountQuotaForecastState;
    if (!isLagging) {
      if (obsAtMs === currentUsage.toMs) {
        if (alignedObservedOk && observedUsage) {
          basisSlice = observedUsage;
        } else if (window.forecastPolicy !== undefined) {
          // Strict half-open `[start, obsAtMs)` misses events at exact `obsAtMs`;
          // require inclusive `observed` slice (`toMs = obsAtMs + 1`) under policy authority.
          return buildResult(null, null, null, 'insufficient_evidence', 'observed_slice_missing');
        } else {
          basisSlice = currentUsage;
        }
      } else {
        basisSlice = currentUsage;
      }
      state = 'ready';
    } else {
      if (obsAgeMs > maxAgeMs || !alignedObservedOk || !observedUsage) {
        return buildResult(null, null, null, 'insufficient_evidence', 'observed_slice_missing');
      }
      basisSlice = observedUsage;
      state = 'approximate';
    }

    const estimated = estimateWindowUsage({
      usedPercent: policyUsed,
      current: {
        requests: basisSlice.totalRequests,
        tokens: basisSlice.totalTokens,
        cost: basisSlice.totalCost,
        costUnavailable: !isTrustedCostSummary(basisSlice),
      },
      previous: null,
      previousEligible: false,
    });
    if (!estimated) {
      return buildResult(null, null, null, 'insufficient_evidence', null);
    }
    const checkCost = estimated.costUnavailable !== true && hasTrustedCurrentCost;
    if (!isTotalConsistentWithActual(estimated, trustedCurrentActual, checkCost)) {
      return buildResult(null, null, null, 'insufficient_evidence', 'forecast_below_actual');
    }

    // `approximate` explicitly hides frozen live remaining (continuation of c95dcac25).
    const remainingActual =
      basisSlice === observedUsage && observedUsage.toMs > currentUsage.toMs
        ? summaryToMetrics(observedUsage)
        : trustedCurrentActual;
    const remaining =
      state === 'ready'
        ? computeRemainingMetrics(
            estimated,
            remainingActual,
            estimated.costUnavailable === true ||
              !hasTrustedCurrentCost ||
              !isTrustedCostSummary(basisSlice)
          )
        : null;
    return buildResult(estimated, remaining, obsAtMs, state, null);
  }

  // Mode: segment_delta (refill / discontinuity / non-origin baseline with delta >= 1pp).
  const baselineAtMs = isPositiveMs(policy.baselineObservedAtMs)
    ? policy.baselineObservedAtMs
    : isValidForecastSegment(window.forecastSegment)
      ? window.forecastSegment.baselineObservedAtMs
      : null;
  const baselineUsed =
    typeof policy.baselineUsedPercent === 'number'
      ? policy.baselineUsedPercent
      : isValidForecastSegment(window.forecastSegment)
        ? window.forecastSegment.baselineUsedPercent
        : null;
  if (
    baselineAtMs === null ||
    baselineUsed === null ||
    obsAtMs <= baselineAtMs ||
    (policyUsed < 100 - POLICY_PERCENT_EPSILON &&
      policyUsed - baselineUsed < MIN_SEGMENT_DELTA_PERCENT - POLICY_PERCENT_EPSILON)
  ) {
    return buildResult(null, null, null, 'recalibrating', 'awaiting_counter_delta');
  }
  if (isLagging && obsAgeMs > maxAgeMs) {
    return buildResult(null, null, null, 'insufficient_evidence', 'observation_stale');
  }

  const expectedObservedFromMs = cycleStartMs ?? currentUsage.fromMs;
  const observedSlice = isTrustedUsageSlice(observedUsage, expectedObservedFromMs, obsAtMs + 1)
    ? observedUsage
    : !isLagging && currentUsage.fromMs === expectedObservedFromMs && currentUsage.toMs === obsAtMs + 1
      ? currentUsage
      : null;
  if (
    !observedSlice ||
    !isTrustedUsageSlice(segmentUsage, baselineAtMs + 1, obsAtMs + 1) ||
    !isMonotonicSuperset(currentUsage, observedSlice) ||
    !isMonotonicSuperset(observedSlice, segmentUsage)
  ) {
    return buildResult(null, null, null, 'recalibrating', 'segment_slice_missing');
  }

  const forecast = estimateWindowUsage({
    usedPercent: policyUsed,
    current: null,
    previous: null,
    previousEligible: false,
    segment: {
      actualAtObservation: {
        requests: observedSlice.totalRequests,
        tokens: observedSlice.totalTokens,
        cost: observedSlice.totalCost,
        costUnavailable: !isTrustedCostSummary(observedSlice),
      },
      usageSinceBaseline: {
        requests: segmentUsage.totalRequests,
        tokens: segmentUsage.totalTokens,
        cost: segmentUsage.totalCost,
        costUnavailable: !isTrustedCostSummary(segmentUsage),
      },
      baselineUsedPercent: baselineUsed,
      usedPercent: policyUsed,
    },
  });
  if (!forecast) {
    return buildResult(null, null, null, 'recalibrating', 'awaiting_counter_delta');
  }
  const checkCost = forecast.costUnavailable !== true && hasTrustedCurrentCost;
  if (!isTotalConsistentWithActual(forecast, trustedCurrentActual, checkCost)) {
    return buildResult(null, null, null, 'insufficient_evidence', 'forecast_below_actual');
  }

  const state: AccountQuotaForecastState = isLagging ? 'approximate' : 'ready';
  const remaining =
    state === 'ready'
      ? computeRemainingMetrics(
          forecast,
          trustedCurrentActual,
          forecast.costUnavailable === true || !hasTrustedCurrentCost
        )
      : null;
  return buildResult(forecast, remaining, obsAtMs, state, null);
};
