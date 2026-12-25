import type {
  MonitoringAccountWindowUsageItem,
} from '@/services/api/usageService';
import type {
  AccountQuotaDisplayWindow,
} from './accountQuotaDisplayWindows';
import { accountWindowUsageRequestKey } from './accountWindowUsageRows';
import { estimateWindowUsage, type WindowUsageForecast } from './estimateWindowUsage';
import type { AccountRow } from './accountRows';
import type { AccountQuotaCycleDefinition } from './accountQuotaWindowDefinitions';

export const FORECAST_COST_EPSILON = 1e-9;

export type AccountQuotaForecastState =
  | 'ready'
  | 'recalibrating'
  | 'insufficient_evidence'
  | 'unavailable';

export interface AccountDetailWindowUsageSummary {
  fromMs: number;
  toMs: number;
  matched: boolean;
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
}

export interface AccountQuotaWindowUsagePresentationInput
  extends Omit<Partial<AccountQuotaDisplayWindow>, 'windowMode'> {
  key: string;
  providerWindowId?: string;
  availability?: string;
  windowMode?: AccountQuotaDisplayWindow['windowMode'];
  currentCycle?: AccountQuotaCycleDefinition | null;
  previousCycle?: AccountQuotaCycleDefinition | null;
  stale?: boolean;
  snapshotUnavailable?: boolean;
}

export interface AccountQuotaWindowUsagePresentation {
  providerWindowId: string;
  currentUsage: AccountDetailWindowUsageSummary | null;
  previousUsage: AccountDetailWindowUsageSummary | null;
  previousPeriod: 'previous' | 'previous_equal_range' | null;
  forecast: WindowUsageForecast | null;
  hasTrustedCurrentActual: boolean;
  currentCost: number | null;
  currentTokens: number | null;
  forecastCost: number | null;
  forecastTokens: number | null;
  forecastState: AccountQuotaForecastState;
}

export const toWindowUsageSummary = (
  item: MonitoringAccountWindowUsageItem | undefined
): AccountDetailWindowUsageSummary | null => {
  if (!item) return null;
  return {
    fromMs: item.from_ms,
    toMs: item.to_ms,
    matched: item.matched,
    totalRequests: item.total_requests,
    successCalls: item.success_calls,
    failureCalls: item.failure_calls,
    totalTokens: item.total_tokens,
    totalCost: item.total_cost,
    successRate: item.success_rate === null ? null : item.success_rate * 100,
    lastSeenMs: item.last_seen_ms,
    syncStatus: item.sync_status,
    scopeMatchStatus: item.scope_match_status ?? 'complete',
    unmatchedRequests: item.unmatched_requests ?? 0,
  };
};

const isReliableLifecycleAccuracy = (accuracy: string | undefined): boolean =>
  accuracy === 'exact' || accuracy === 'derived';

const isEarlyResetTransition = (endReason: string | undefined): boolean =>
  endReason === 'early_reset' || endReason === 'provider_reset';

const QUOTA_BOUNDARY_JITTER_MS = 60_000;

export const requiresConfirmedQuotaLifecycle = (provider: string | undefined): boolean =>
  provider === 'claude' || provider === 'antigravity';

const isUsableActual = (
  actual: { requests: number; tokens: number; cost: number } | null
): actual is { requests: number; tokens: number; cost: number } =>
  actual !== null &&
  Number.isFinite(actual.requests) &&
  actual.requests >= 0 &&
  Number.isFinite(actual.tokens) &&
  actual.tokens >= 0 &&
  Number.isFinite(actual.cost) &&
  actual.cost >= 0;

/**
 * Resolves the current quota window's actual usage and forecast projection.
 *
 * `forecastEligible` describes whether the quota lifecycle boundary is
 * trustworthy; `forecastInputAligned` describes whether the usage range,
 * model scope, progress observation and cycle generation all belong to the
 * same cycle. Only both together allow a percentage projection.
 */
export const resolveAccountQuotaWindowUsageAndForecast = (
  row: AccountRow,
  window: AccountQuotaWindowUsagePresentationInput,
  windowUsageByKey: Map<string, MonitoringAccountWindowUsageItem>
): AccountQuotaWindowUsagePresentation => {
  const providerWindowId = window.providerWindowId ?? window.key;
  const modelScope = window.modelScope
    ? {
        kind: window.modelScope.kind,
        key: window.modelScope.key,
        models: window.modelScope.models,
        complete: window.modelScope.complete,
      }
    : undefined;
  const scopeAllowsUsage = modelScope?.complete !== false;
  const currentUsage = toWindowUsageSummary(
    windowUsageByKey.get(
      accountWindowUsageRequestKey(row.selectionKey, providerWindowId, 'current', modelScope)
    )
  );
  const previousPeriod =
    window.windowMode === 'rolling'
      ? ('previous_equal_range' as const)
      : window.windowMode === 'fixed' || window.windowMode === 'calendar'
        ? ('previous' as const)
        : null;
  const previousUsage = previousPeriod
    ? toWindowUsageSummary(
        windowUsageByKey.get(
          accountWindowUsageRequestKey(
            row.selectionKey,
            providerWindowId,
            previousPeriod,
            modelScope
          )
        )
      )
    : null;
  const hasLifecycleEvidence =
    window.availability !== undefined ||
    window.currentCycle !== undefined ||
    window.previousCycle !== undefined;
  const lifecycleActive = window.availability === undefined || window.availability === 'active';
  const currentCycle = window.currentCycle ?? null;
  const previousCycle = window.previousCycle ?? null;
  const snapshotUnavailable = window.snapshotUnavailable === true;
  // Claude and Antigravity windows can reset quota counters mid-cycle while the
  // natural reset timestamp stays unchanged, so percentage projection requires
  // a confirmed current lifecycle generation from Manager Server.
  const requiresLifecycleEvidence = requiresConfirmedQuotaLifecycle(row.provider);
  const hasConfirmedCurrentCycle =
    currentCycle !== null &&
    currentCycle.state === 'active' &&
    currentCycle.actualEndMs === null &&
    isReliableLifecycleAccuracy(currentCycle.boundaryAccuracy) &&
    Number.isFinite(currentCycle.actualStartMs);
  const currentForecastEligible = currentCycle
    ? currentCycle.forecastEligible === true &&
      hasConfirmedCurrentCycle &&
      typeof currentCycle.scheduledEndMs === 'number' &&
      Number.isFinite(currentCycle.scheduledEndMs)
    : !hasLifecycleEvidence && !requiresLifecycleEvidence;
  const hasCompleteScheduledPreviousCycle = (cycle: AccountQuotaCycleDefinition): boolean => {
    if (
      cycle.forecastEligible !== true ||
      cycle.endReason !== 'scheduled' ||
      !isReliableLifecycleAccuracy(cycle.boundaryAccuracy)
    ) {
      return false;
    }
    // On Claude and Antigravity, an early_reset creates a truncated successor
    // cycle whose natural expiry is later recorded as endReason='scheduled'.
    // Tolerate <= 60s near-scheduled-rollover boundary jitter while rejecting
    // genuinely truncated post-reset cycles; Codex response_header windows can
    // start after scheduledStartMs during normal idle rollovers.
    if (requiresLifecycleEvidence) {
      if (
        cycle.scheduledStartMs === null ||
        cycle.scheduledEndMs === null ||
        cycle.actualEndMs === null ||
        cycle.scheduledEndMs <= cycle.scheduledStartMs ||
        Math.abs(cycle.actualStartMs - cycle.scheduledStartMs) > QUOTA_BOUNDARY_JITTER_MS ||
        cycle.actualEndMs < cycle.scheduledEndMs - QUOTA_BOUNDARY_JITTER_MS
      ) {
        return false;
      }
      if (
        typeof cycle.durationSeconds === 'number' &&
        Number.isFinite(cycle.durationSeconds) &&
        cycle.durationSeconds > 0 &&
        cycle.scheduledEndMs - cycle.scheduledStartMs < cycle.durationSeconds * 1000 * 0.9
      ) {
        return false;
      }
    }
    return true;
  };
  const previousForecastEligible = previousCycle
    ? hasCompleteScheduledPreviousCycle(previousCycle)
    : !hasLifecycleEvidence && !requiresLifecycleEvidence;
  const hasFiniteWindowMode =
    window.windowMode === 'fixed' || window.windowMode === 'calendar';
  const quotaProgressObservedAtMs =
    typeof window.quotaProgressObservedAtMs === 'number' &&
    Number.isFinite(window.quotaProgressObservedAtMs) &&
    window.quotaProgressObservedAtMs > 0
      ? window.quotaProgressObservedAtMs
      : null;
  const usedPercent =
    typeof window.usedPercent === 'number' && Number.isFinite(window.usedPercent)
      ? window.usedPercent
      : null;
  const actualStartMs =
    currentCycle && Number.isFinite(currentCycle.actualStartMs)
      ? currentCycle.actualStartMs
      : typeof window.cycleStartMs === 'number' && Number.isFinite(window.cycleStartMs)
        ? window.cycleStartMs
        : null;
  const progressAtBoundary =
    quotaProgressObservedAtMs !== null &&
    actualStartMs !== null &&
    quotaProgressObservedAtMs <= actualStartMs;
  const resetStartNotProviderScheduled =
    currentCycle === null ||
    currentCycle.scheduledStartMs === null ||
    currentCycle.actualStartMs !== currentCycle.scheduledStartMs;
  // When an early/provider reset happens without an independently reported
  // provider reset-start timestamp (including Claude/Antigravity where
  // scheduledStartMs is derived from resetTime - duration), split usage from
  // the detection point is partial and cannot be projected by dividing by
  // cumulative percentage; stay in recalibrating until the next scheduled cycle.
  const earlyResetRecalibrating =
    hasLifecycleEvidence &&
    isEarlyResetTransition(previousCycle?.endReason) &&
    (requiresLifecycleEvidence ||
      progressAtBoundary ||
      resetStartNotProviderScheduled ||
      currentCycle?.boundaryAccuracy === 'estimated' ||
      currentCycle?.boundaryAccuracy === 'unknown');
  const lifecycleAllowsForecast = requiresLifecycleEvidence
    ? hasConfirmedCurrentCycle && currentForecastEligible && !snapshotUnavailable
    : !snapshotUnavailable &&
      (hasLifecycleEvidence
        ? currentForecastEligible
        : typeof window.cycleStartMs === 'number' &&
          typeof window.cycleEndMs === 'number');
  const forecastEligible =
    scopeAllowsUsage &&
    lifecycleActive &&
    !window.stale &&
    hasFiniteWindowMode &&
    lifecycleAllowsForecast &&
    !earlyResetRecalibrating;

  const currentUsageWithinCycleRange =
    currentUsage !== null &&
    (currentCycle === null ||
      (currentUsage.fromMs >= currentCycle.actualStartMs &&
        (currentUsage.lastSeenMs === null || currentUsage.lastSeenMs >= currentCycle.actualStartMs)));
  const hasReliableCurrentUsage =
    currentUsage?.matched === true &&
    currentUsage.scopeMatchStatus === 'complete' &&
    currentUsage.syncStatus === 'ready' &&
    currentUsageWithinCycleRange &&
    (!requiresLifecycleEvidence || hasConfirmedCurrentCycle) &&
    isUsableActual({
      requests: currentUsage.totalRequests,
      tokens: currentUsage.totalTokens,
      cost: currentUsage.totalCost,
    });
  const trustedCurrentActual =
    hasReliableCurrentUsage && currentUsage
      ? {
          requests: currentUsage.totalRequests,
          tokens: currentUsage.totalTokens,
          cost: currentUsage.totalCost,
        }
      : null;
  const hasTrustedCurrentActual = trustedCurrentActual !== null;

  const quotaProgressWithinCurrentCycle =
    quotaProgressObservedAtMs !== null &&
    (currentCycle === null || quotaProgressObservedAtMs >= currentCycle.actualStartMs);
  const hasReliableQuotaProgress = usedPercent !== null && quotaProgressWithinCurrentCycle;
  // Even if currentUsage started before the confirmed cycle boundary, usage
  // newer than the quota observation still invalidates falling back to the
  // previous cycle.
  const currentUsageAheadOfQuotaProgressObservation =
    currentUsage?.matched === true &&
    currentUsage.scopeMatchStatus === 'complete' &&
    hasReliableQuotaProgress &&
    quotaProgressObservedAtMs !== null &&
    currentUsage.lastSeenMs !== null &&
    currentUsage.lastSeenMs > quotaProgressObservedAtMs;

  if (!lifecycleActive) {
    return {
      providerWindowId,
      currentUsage,
      previousUsage,
      previousPeriod,
      forecast: null,
      hasTrustedCurrentActual,
      currentCost: trustedCurrentActual?.cost ?? null,
      currentTokens: trustedCurrentActual?.tokens ?? null,
      forecastCost: null,
      forecastTokens: null,
      forecastState: 'unavailable',
    };
  }

  const previousUsageFallbackEligible =
    previousForecastEligible &&
    previousUsage?.matched === true &&
    previousUsage.scopeMatchStatus === 'complete' &&
    previousUsage.syncStatus === 'ready' &&
    isUsableActual({
      requests: previousUsage.totalRequests,
      tokens: previousUsage.totalTokens,
      cost: previousUsage.totalCost,
    });
  const progressAlignedWithUsage =
    hasReliableQuotaProgress &&
    quotaProgressObservedAtMs !== null &&
    currentUsage !== null &&
    currentUsageWithinCycleRange &&
    currentUsage.lastSeenMs !== null &&
    currentUsage.lastSeenMs <= quotaProgressObservedAtMs;
  const forecastInputAligned =
    !earlyResetRecalibrating &&
    hasTrustedCurrentActual &&
    hasReliableQuotaProgress &&
    progressAlignedWithUsage;
  const currentForecastUsage = forecastInputAligned ? trustedCurrentActual : null;

  // A complete scheduled previous window does not depend on current percentage
  // progress; only an ahead-of-observation current usage rejects fallback.
  const previousForecast =
    !earlyResetRecalibrating &&
    !currentUsageAheadOfQuotaProgressObservation &&
    previousUsageFallbackEligible &&
    previousUsage
      ? {
          requests: previousUsage.totalRequests,
          tokens: previousUsage.totalTokens,
          cost: previousUsage.totalCost,
        }
      : null;
  const forecast = estimateWindowUsage({
    usedPercent,
    current: currentForecastUsage,
    forecastEligible,
    forecastInputAligned,
    previousEligible: Boolean(previousForecast),
    previous: previousForecast,
  });
  const forecastIsConsistentWithCurrentActual =
    forecast === null ||
    trustedCurrentActual === null ||
    (forecast.requests >= trustedCurrentActual.requests &&
      forecast.tokens >= trustedCurrentActual.tokens &&
      forecast.cost + FORECAST_COST_EPSILON >= trustedCurrentActual.cost);
  const resolvedForecast = forecastIsConsistentWithCurrentActual ? forecast : null;
  const forecastUnavailable =
    !lifecycleActive ||
    window.stale === true ||
    !hasFiniteWindowMode ||
    !scopeAllowsUsage;
  const forecastState: AccountQuotaForecastState = resolvedForecast
    ? 'ready'
    : forecastUnavailable
      ? 'unavailable'
      : earlyResetRecalibrating
        ? 'recalibrating'
        : 'insufficient_evidence';

  return {
    providerWindowId,
    currentUsage,
    previousUsage,
    previousPeriod,
    forecast: resolvedForecast,
    hasTrustedCurrentActual,
    currentCost: trustedCurrentActual?.cost ?? null,
    currentTokens: trustedCurrentActual?.tokens ?? null,
    forecastCost: hasTrustedCurrentActual && resolvedForecast ? resolvedForecast.cost : null,
    forecastTokens: hasTrustedCurrentActual && resolvedForecast ? resolvedForecast.tokens : null,
    forecastState,
  };
};
