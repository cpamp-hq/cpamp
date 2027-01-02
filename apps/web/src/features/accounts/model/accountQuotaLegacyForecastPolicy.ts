import type { AccountRow } from './accountRows';
import {
  QUOTA_BOUNDARY_JITTER_MS,
  hasValidAccountingPreviousRange,
  isAccountingCycleConsistentWithCurrentCycle,
  isValidAccountingCycle,
  isValidForecastSegment,
  type AccountQuotaAccountingCycleDefinition,
  type AccountQuotaCycleDefinition,
  type AccountQuotaForecastPolicyDefinition,
  type AccountQuotaForecastSegmentDefinition,
} from './accountQuotaWindowDefinitions';

export const POLICY_PERCENT_EPSILON = 1e-6;
const MIN_FORECAST_USED_PERCENT = 1;
const MIN_SEGMENT_DELTA_PERCENT = 1;
const MIN_PREVIOUS_CYCLE_DURATION_RATIO = 0.9;

export interface LegacyForecastPolicyWindowInput {
  providerWindowId?: string;
  windowMode?: string;
  observationSource?: string;
  usedPercent?: number | null;
  remainingPercent?: number | null;
  observedAtMs?: number | null;
  quotaProgressObservedAtMs?: number | null;
  limitWindowSeconds?: number | null;
  cycleStartMs?: number | null;
  cycleEndMs?: number | null;
  boundaryAccuracy?: string;
  stale?: boolean;
  availability?: string;
  currentCycle?: AccountQuotaCycleDefinition | null;
  previousCycle?: AccountQuotaCycleDefinition | null;
  accountingCycle?: AccountQuotaAccountingCycleDefinition | null;
  forecastSegment?: AccountQuotaForecastSegmentDefinition | null;
}

const isPositiveMs = (value: number | null | undefined): value is number =>
  typeof value === 'number' && Number.isFinite(value) && value > 0;

const isReliableLifecycleAccuracy = (accuracy: string | undefined): boolean =>
  accuracy === 'exact' || accuracy === 'derived';

const isEarlyResetTransition = (endReason: string | undefined): boolean =>
  endReason === 'early_reset' || endReason === 'provider_reset';

export const requiresConfirmedQuotaLifecycle = (provider: string | undefined): boolean =>
  provider === 'claude' || provider === 'antigravity';

export const readWindowUsedPercent = (window: LegacyForecastPolicyWindowInput): number | null => {
  if (window.usedPercent !== undefined) {
    return typeof window.usedPercent === 'number' &&
      Number.isFinite(window.usedPercent) &&
      window.usedPercent >= 0 &&
      window.usedPercent <= 100
      ? window.usedPercent
      : null;
  }
  if (
    typeof window.remainingPercent === 'number' &&
    Number.isFinite(window.remainingPercent) &&
    window.remainingPercent >= 0 &&
    window.remainingPercent <= 100
  ) {
    return 100 - window.remainingPercent;
  }
  return null;
};

export const readQuotaProgressObservedAtMs = (
  window: LegacyForecastPolicyWindowInput
): number | null => {
  if (window.quotaProgressObservedAtMs !== undefined) {
    return isPositiveMs(window.quotaProgressObservedAtMs)
      ? window.quotaProgressObservedAtMs
      : null;
  }
  return isPositiveMs(window.observedAtMs) ? window.observedAtMs : null;
};

const isNominalDurationFull = (
  startMs: number,
  endMs: number,
  nominalDurationSeconds: number | null
): boolean => {
  if (nominalDurationSeconds === null || nominalDurationSeconds <= 0) return true;
  return endMs - startMs >= nominalDurationSeconds * 1000 * MIN_PREVIOUS_CYCLE_DURATION_RATIO;
};

const isCompleteScheduledLifecyclePrevious = (
  provider: string | undefined,
  previousCycle: AccountQuotaCycleDefinition | null,
  nominalDurationSeconds: number | null,
  strictScheduledBounds = false
): previousCycle is AccountQuotaCycleDefinition & { actualEndMs: number } => {
  if (
    !previousCycle ||
    previousCycle.historyOnly === true ||
    previousCycle.forecastEligible !== true ||
    previousCycle.endReason !== 'scheduled' ||
    !(
      isReliableLifecycleAccuracy(previousCycle.boundaryAccuracy) &&
      typeof previousCycle.actualStartMs === 'number' &&
      Number.isFinite(previousCycle.actualStartMs) &&
      previousCycle.actualStartMs >= 0 &&
      typeof previousCycle.actualEndMs === 'number' &&
      Number.isFinite(previousCycle.actualEndMs) &&
      previousCycle.actualStartMs < previousCycle.actualEndMs
    )
  ) {
    return false;
  }
  const enforceStrict = strictScheduledBounds || provider !== 'codex';
  const durSec = previousCycle.durationSeconds ?? nominalDurationSeconds;
  if (enforceStrict) {
    if (
      strictScheduledBounds &&
      nominalDurationSeconds !== null &&
      nominalDurationSeconds > 0 &&
      previousCycle.durationSeconds !== null &&
      previousCycle.durationSeconds > 0 &&
      Math.abs(previousCycle.durationSeconds - nominalDurationSeconds) >
        QUOTA_BOUNDARY_JITTER_MS / 1000
    ) {
      return false;
    }
    if (!isNominalDurationFull(previousCycle.actualStartMs, previousCycle.actualEndMs, durSec)) {
      return false;
    }
    if (
      typeof previousCycle.scheduledStartMs !== 'number' ||
      !Number.isFinite(previousCycle.scheduledStartMs) ||
      typeof previousCycle.scheduledEndMs !== 'number' ||
      !Number.isFinite(previousCycle.scheduledEndMs)
    ) {
      return false;
    }
    if (
      Math.abs(previousCycle.actualStartMs - previousCycle.scheduledStartMs) > QUOTA_BOUNDARY_JITTER_MS ||
      Math.abs(previousCycle.actualEndMs - previousCycle.scheduledEndMs) > QUOTA_BOUNDARY_JITTER_MS
    ) {
      return false;
    }
  }
  return true;
};

/**
 * Compatibility adapter for snapshots from pre-Phase-2A servers (and legacy
 * fixtures) that omit `forecast_policy`. Projects legacy accounting_cycle,
 * forecast_segment, and lifecycle fields onto the exact backend policy shape.
 * Removable once all supported Manager Server versions emit `forecast_policy`.
 */
export const deriveLegacyForecastPolicy = (
  row: AccountRow,
  window: LegacyForecastPolicyWindowInput
): AccountQuotaForecastPolicyDefinition => {
  const usedPercent = readWindowUsedPercent(window);
  const quotaObsMs = readQuotaProgressObservedAtMs(window);
  const currentCycle = window.currentCycle ?? null;
  const previousCycle = window.previousCycle ?? null;
  const hasLifecycleEvidence =
    window.currentCycle !== undefined ||
    window.previousCycle !== undefined ||
    window.availability !== undefined;
  const hasAccountingField = window.accountingCycle !== undefined;
  const hasSegmentField = window.forecastSegment !== undefined;
  const acc = isValidAccountingCycle(window.accountingCycle) ? window.accountingCycle : null;
  const seg = isValidForecastSegment(window.forecastSegment) ? window.forecastSegment : null;

  const nominalDurationSec =
    typeof window.limitWindowSeconds === 'number' &&
    Number.isFinite(window.limitWindowSeconds) &&
    window.limitWindowSeconds > 0
      ? window.limitWindowSeconds
      : currentCycle?.durationSeconds && currentCycle.durationSeconds > 0
        ? currentCycle.durationSeconds
        : null;

  const hasConfirmedCurrentCycle = Boolean(
    currentCycle &&
      currentCycle.state === 'active' &&
      currentCycle.actualEndMs === null &&
      isReliableLifecycleAccuracy(currentCycle.boundaryAccuracy) &&
      isPositiveMs(currentCycle.actualStartMs) &&
      isPositiveMs(currentCycle.scheduledEndMs) &&
      currentCycle.scheduledEndMs > currentCycle.actualStartMs
  );

  // Clean previous cycle resolution (accounting native or legacy scheduled lifecycle).
  let cleanPrevStart: number | null = null;
  let cleanPrevEnd: number | null = null;
  if (hasAccountingField && acc) {
    if (
      acc.complete &&
      acc.refillCount === 0 &&
      hasValidAccountingPreviousRange(acc) &&
      isNominalDurationFull(acc.previousStartMs, acc.previousEndMs, nominalDurationSec)
    ) {
      const conflictsLifecyclePrev = Boolean(
        previousCycle &&
          previousCycle.scheduledEndMs !== null &&
          Math.abs(previousCycle.scheduledEndMs - acc.previousEndMs) <= QUOTA_BOUNDARY_JITTER_MS &&
          (previousCycle.historyOnly === true ||
            previousCycle.forecastEligible !== true ||
            previousCycle.endReason !== 'scheduled')
      );
      if (!conflictsLifecyclePrev) {
        cleanPrevStart = acc.previousStartMs;
        cleanPrevEnd = acc.previousEndMs;
      }
    }
  }
  if (
    cleanPrevStart === null &&
    (!hasAccountingField || (acc !== null && acc.complete && acc.refillCount === 0)) &&
    isCompleteScheduledLifecyclePrevious(row.provider, previousCycle, nominalDurationSec)
  ) {
    cleanPrevStart = previousCycle.actualStartMs;
    cleanPrevEnd = previousCycle.actualEndMs;
  }

  const hasCleanPrev =
    (cleanPrevStart !== null && cleanPrevEnd !== null) ||
    (!hasLifecycleEvidence && !hasAccountingField && !requiresConfirmedQuotaLifecycle(row.provider));

  const make = (
    mode: AccountQuotaForecastPolicyDefinition['mode'],
    extra: Partial<AccountQuotaForecastPolicyDefinition> = {}
  ): AccountQuotaForecastPolicyDefinition => ({
    mode,
    cleanPreviousEligible: false,
    ...extra,
  });

  // Codex provisional idle-zero rollover with verified clean prior:
  // require absent (not malformed) accountingCycle, exact quota observation
  // alignment, and strict full scheduled previous bounds & duration.
  if (
    row.provider === 'codex' &&
    window.windowMode === 'fixed' &&
    !hasAccountingField &&
    !hasConfirmedCurrentCycle &&
    usedPercent === 0 &&
    seg !== null &&
    seg.transitionKind === 'provisional' &&
    !seg.eligible &&
    seg.usedPercent === 0 &&
    seg.baselineUsedPercent === 0 &&
    quotaObsMs !== null &&
    seg.observedAtMs === quotaObsMs &&
    isCompleteScheduledLifecyclePrevious('codex', previousCycle, nominalDurationSec, true) &&
    previousCycle.actualEndMs <= seg.observedAtMs + QUOTA_BOUNDARY_JITTER_MS
  ) {
    return make('previous_only', {
      reason: 'idle_zero_previous_available',
      transitionKind: 'provisional',
      observedAtMs: seg.observedAtMs,
      usedPercent: 0,
      cleanPreviousEligible: true,
      cleanPreviousStartMs: previousCycle.actualStartMs,
      cleanPreviousEndMs: previousCycle.actualEndMs,
    });
  }

  // Projection path (v2.0+ snapshots with accounting_cycle / forecast_segment).
  if (hasAccountingField || hasSegmentField) {
    const effectiveAcc: AccountQuotaAccountingCycleDefinition | null =
      acc ??
      (!hasAccountingField && hasConfirmedCurrentCycle && currentCycle?.scheduledEndMs
        ? {
            startMs: currentCycle.actualStartMs,
            endMs: currentCycle.scheduledEndMs,
            refillCount: 0,
            complete: true,
          }
        : null);
    if (!effectiveAcc || !effectiveAcc.complete) {
      const reason =
        seg?.reason === 'conflicting_or_unconfirmed_counter' ||
        seg?.reason === 'unconfirmed_baseline' ||
        seg?.reason === 'unconfirmed_boundary'
          ? seg.reason
          : effectiveAcc && !effectiveAcc.complete
            ? 'cycle_incomplete'
            : 'unconfirmed_boundary';
      return make('recalibrating', {
        reason,
        transitionKind: seg?.transitionKind,
        observedAtMs: seg?.observedAtMs ?? quotaObsMs ?? undefined,
        usedPercent: seg?.usedPercent ?? usedPercent ?? undefined,
      });
    }
    const projAcc = effectiveAcc;

    // Legacy accounting_cycle without forecast_segment (e.g. PHX Codex fixed-cycle).
    // Never allow refilled cycles, ineligible lifecycles, or unrecovered early/provider
    // resets to extrapolate without a confirmed recovery ForecastSegment.
    if (!hasSegmentField) {
      if (projAcc.refillCount > 0) {
        return make('recalibrating', {
          reason: 'awaiting_counter_delta',
          transitionKind: 'quota_refill',
          observedAtMs: quotaObsMs ?? undefined,
          usedPercent: usedPercent ?? undefined,
          cycleStartMs: projAcc.startMs,
          cycleEndMs: projAcc.endMs,
        });
      }
      if (
        hasLifecycleEvidence &&
        (!hasConfirmedCurrentCycle ||
          currentCycle?.forecastEligible !== true ||
          !isAccountingCycleConsistentWithCurrentCycle(projAcc, currentCycle))
      ) {
        return make('recalibrating', {
          reason:
            currentCycle?.forecastEligible === false
              ? 'conflicting_or_unconfirmed_counter'
              : 'unconfirmed_boundary',
          observedAtMs: quotaObsMs ?? undefined,
          usedPercent: usedPercent ?? undefined,
          cycleStartMs: projAcc.startMs,
          cycleEndMs: projAcc.endMs,
        });
      }
      if (hasLifecycleEvidence && previousCycle && isEarlyResetTransition(previousCycle.endReason)) {
        const startMs = currentCycle?.actualStartMs ?? projAcc.startMs;
        if (
          requiresConfirmedQuotaLifecycle(row.provider) ||
          quotaObsMs === null ||
          quotaObsMs <= startMs ||
          currentCycle === null ||
          currentCycle.scheduledStartMs === null ||
          Math.abs(currentCycle.actualStartMs - currentCycle.scheduledStartMs) >
            QUOTA_BOUNDARY_JITTER_MS
        ) {
          return make('recalibrating', {
            reason: 'awaiting_counter_delta',
            transitionKind: 'early_reset',
            observedAtMs: quotaObsMs ?? undefined,
            usedPercent: usedPercent ?? undefined,
            cycleStartMs: projAcc.startMs,
            cycleEndMs: projAcc.endMs,
          });
        }
      }
      if (usedPercent === null) return make('unavailable', { reason: 'missing_counter' });
      const prevOk = projAcc.refillCount === 0 && hasCleanPrev;
      if (usedPercent < MIN_FORECAST_USED_PERCENT - POLICY_PERCENT_EPSILON) {
        return prevOk
          ? make('previous_only', {
              reason: 'clean_previous_available',
              transitionKind: 'scheduled',
              observedAtMs: quotaObsMs ?? undefined,
              usedPercent,
              cycleStartMs: projAcc.startMs,
              cycleEndMs: projAcc.endMs,
              cleanPreviousEligible: true,
              cleanPreviousStartMs: cleanPrevStart,
              cleanPreviousEndMs: cleanPrevEnd,
            })
          : make('recalibrating', {
              reason: 'progress_below_threshold',
              transitionKind: 'scheduled',
              observedAtMs: quotaObsMs ?? undefined,
              usedPercent,
              cycleStartMs: projAcc.startMs,
              cycleEndMs: projAcc.endMs,
            });
      }
      if (quotaObsMs === null || quotaObsMs < projAcc.startMs || quotaObsMs >= projAcc.endMs) {
        return make('recalibrating', { reason: 'unconfirmed_boundary' });
      }
      return make('continuous', {
        transitionKind: 'scheduled',
        observedAtMs: quotaObsMs,
        usedPercent,
        cycleStartMs: projAcc.startMs,
        cycleEndMs: projAcc.endMs,
        cleanPreviousEligible: prevOk,
        cleanPreviousStartMs: prevOk ? cleanPrevStart : null,
        cleanPreviousEndMs: prevOk ? cleanPrevEnd : null,
      });
    }

    if (!seg) return make('recalibrating', { reason: 'unconfirmed_boundary' });
    if (seg.observedAtMs < projAcc.startMs || seg.observedAtMs >= projAcc.endMs) {
      return make('recalibrating', { reason: 'unconfirmed_boundary', transitionKind: seg.transitionKind });
    }
    if (
      (window.quotaProgressObservedAtMs !== undefined && quotaObsMs !== null && seg.observedAtMs !== quotaObsMs) ||
      (usedPercent !== null && Math.abs(usedPercent - seg.usedPercent) > POLICY_PERCENT_EPSILON)
    ) {
      return make('recalibrating', {
        reason: 'conflicting_or_unconfirmed_counter',
        transitionKind: seg.transitionKind,
        observedAtMs: seg.observedAtMs,
        usedPercent: seg.usedPercent,
      });
    }

    if (hasLifecycleEvidence && !isAccountingCycleConsistentWithCurrentCycle(projAcc, currentCycle)) {
      return make('recalibrating', {
        reason: 'unconfirmed_boundary',
        transitionKind: seg.transitionKind,
        observedAtMs: seg.observedAtMs,
        usedPercent: seg.usedPercent,
      });
    }
    const confirmedRecovery =
      row.provider !== 'codex' &&
      seg.eligible &&
      (seg.transitionKind === 'counter_discontinuity' || seg.transitionKind === 'quota_refill');
    if (hasLifecycleEvidence && (!hasConfirmedCurrentCycle || (currentCycle?.forecastEligible !== true && !confirmedRecovery))) {
      return make('recalibrating', {
        reason:
          currentCycle?.forecastEligible === false
            ? 'conflicting_or_unconfirmed_counter'
            : 'unconfirmed_boundary',
        transitionKind: seg.transitionKind,
        observedAtMs: seg.observedAtMs,
        usedPercent: seg.usedPercent,
      });
    }

    const prevOk =
      seg.transitionKind === 'scheduled' && projAcc.refillCount === 0 && cleanPrevStart !== null && cleanPrevEnd !== null;
    const isOriginContinuous =
      projAcc.refillCount === 0 &&
      seg.baselineObservedAtMs === projAcc.startMs &&
      seg.baselineUsedPercent <= POLICY_PERCENT_EPSILON &&
      (seg.transitionKind === 'scheduled' ||
        seg.transitionKind === 'early_reset' ||
        seg.transitionKind === 'counter_correction');

    if (!seg.eligible) {
      if (
        seg.reason === 'conflicting_or_unconfirmed_counter' ||
        seg.reason === 'unconfirmed_baseline' ||
        seg.reason === 'unconfirmed_boundary'
      ) {
        return make('recalibrating', {
          reason: seg.reason,
          transitionKind: seg.transitionKind,
          observedAtMs: seg.observedAtMs,
          usedPercent: seg.usedPercent,
        });
      }
      if (seg.reason === 'inactive_or_outside_period') {
        return make('unavailable', { reason: 'window_stale', transitionKind: seg.transitionKind });
      }
      if (isOriginContinuous && seg.usedPercent < MIN_FORECAST_USED_PERCENT - POLICY_PERCENT_EPSILON) {
        return prevOk
          ? make('previous_only', {
              reason: 'clean_previous_available',
              transitionKind: seg.transitionKind,
              observedAtMs: seg.observedAtMs,
              usedPercent: seg.usedPercent,
              cycleStartMs: projAcc.startMs,
              cycleEndMs: projAcc.endMs,
              cleanPreviousEligible: true,
              cleanPreviousStartMs: cleanPrevStart,
              cleanPreviousEndMs: cleanPrevEnd,
            })
          : make('recalibrating', {
              reason: 'progress_below_threshold',
              transitionKind: seg.transitionKind,
              observedAtMs: seg.observedAtMs,
              usedPercent: seg.usedPercent,
              cycleStartMs: projAcc.startMs,
              cycleEndMs: projAcc.endMs,
            });
      }
      return make('recalibrating', {
        reason: 'awaiting_counter_delta',
        transitionKind: seg.transitionKind,
        observedAtMs: seg.observedAtMs,
        usedPercent: seg.usedPercent,
        cycleStartMs: projAcc.startMs,
        cycleEndMs: projAcc.endMs,
        baselineObservedAtMs: seg.baselineObservedAtMs,
        baselineUsedPercent: seg.baselineUsedPercent,
      });
    }

    if (isOriginContinuous) {
      if (seg.usedPercent < MIN_FORECAST_USED_PERCENT - POLICY_PERCENT_EPSILON) {
        return prevOk
          ? make('previous_only', {
              reason: 'clean_previous_available',
              transitionKind: seg.transitionKind,
              observedAtMs: seg.observedAtMs,
              usedPercent: seg.usedPercent,
              cycleStartMs: projAcc.startMs,
              cycleEndMs: projAcc.endMs,
              cleanPreviousEligible: true,
              cleanPreviousStartMs: cleanPrevStart,
              cleanPreviousEndMs: cleanPrevEnd,
            })
          : make('recalibrating', {
              reason: 'progress_below_threshold',
              transitionKind: seg.transitionKind,
              observedAtMs: seg.observedAtMs,
              usedPercent: seg.usedPercent,
              cycleStartMs: projAcc.startMs,
              cycleEndMs: projAcc.endMs,
            });
      }
      return make('continuous', {
        transitionKind: seg.transitionKind,
        observedAtMs: seg.observedAtMs,
        usedPercent: seg.usedPercent,
        cycleStartMs: projAcc.startMs,
        cycleEndMs: projAcc.endMs,
        cleanPreviousEligible: prevOk,
        cleanPreviousStartMs: prevOk ? cleanPrevStart : null,
        cleanPreviousEndMs: prevOk ? cleanPrevEnd : null,
      });
    }

    const delta = seg.usedPercent - seg.baselineUsedPercent;
    if (
      seg.observedAtMs > seg.baselineObservedAtMs &&
      (seg.usedPercent >= 100 - POLICY_PERCENT_EPSILON ||
        delta >= MIN_SEGMENT_DELTA_PERCENT - POLICY_PERCENT_EPSILON)
    ) {
      return make('segment_delta', {
        transitionKind: seg.transitionKind,
        observedAtMs: seg.observedAtMs,
        usedPercent: seg.usedPercent,
        cycleStartMs: projAcc.startMs,
        cycleEndMs: projAcc.endMs,
        baselineObservedAtMs: seg.baselineObservedAtMs,
        baselineUsedPercent: seg.baselineUsedPercent,
      });
    }
    return make('recalibrating', {
      reason: 'awaiting_counter_delta',
      transitionKind: seg.transitionKind,
      observedAtMs: seg.observedAtMs,
      usedPercent: seg.usedPercent,
      cycleStartMs: projAcc.startMs,
      cycleEndMs: projAcc.endMs,
      baselineObservedAtMs: seg.baselineObservedAtMs,
      baselineUsedPercent: seg.baselineUsedPercent,
    });
  }

  // Direct non-projection path (ordinary fixed/calendar windows, Kimi/xAI/generic, pre-v2 tests).
  if (requiresConfirmedQuotaLifecycle(row.provider) && !hasConfirmedCurrentCycle) {
    return make('recalibrating', { reason: hasLifecycleEvidence ? 'unconfirmed_boundary' : 'missing_lifecycle' });
  }
  if (hasLifecycleEvidence && currentCycle && (!hasConfirmedCurrentCycle || currentCycle.forecastEligible !== true)) {
    return make('recalibrating', {
      reason: currentCycle.forecastEligible === false ? 'lifecycle_not_eligible' : 'unconfirmed_boundary',
    });
  }
  if (hasLifecycleEvidence && previousCycle && isEarlyResetTransition(previousCycle.endReason)) {
    const startMs = currentCycle?.actualStartMs ?? window.cycleStartMs ?? null;
    if (
      requiresConfirmedQuotaLifecycle(row.provider) ||
      quotaObsMs === null ||
      startMs === null ||
      quotaObsMs <= startMs ||
      currentCycle === null ||
      currentCycle.scheduledStartMs === null ||
      Math.abs(currentCycle.actualStartMs - currentCycle.scheduledStartMs) >
        QUOTA_BOUNDARY_JITTER_MS
    ) {
      return make('recalibrating', {
        reason: 'awaiting_counter_delta',
        transitionKind: 'early_reset',
        observedAtMs: quotaObsMs ?? undefined,
        usedPercent: usedPercent ?? undefined,
      });
    }
  }
  if (usedPercent === null) {
    return hasCleanPrev
      ? make('previous_only', {
          reason: 'clean_previous_available',
          observedAtMs: quotaObsMs ?? undefined,
          cleanPreviousEligible: true,
          cleanPreviousStartMs: cleanPrevStart,
          cleanPreviousEndMs: cleanPrevEnd,
        })
      : make('unavailable', { reason: 'missing_counter' });
  }
  const cycleStartMs =
    currentCycle?.actualStartMs ?? (isPositiveMs(window.cycleStartMs) ? window.cycleStartMs : null);
  const cycleEndMs =
    currentCycle?.scheduledEndMs ?? (isPositiveMs(window.cycleEndMs) ? window.cycleEndMs : null);
  if (usedPercent < MIN_FORECAST_USED_PERCENT - POLICY_PERCENT_EPSILON) {
    return hasCleanPrev
      ? make('previous_only', {
          reason: 'clean_previous_available',
          observedAtMs: quotaObsMs ?? undefined,
          usedPercent,
          cycleStartMs,
          cycleEndMs,
          cleanPreviousEligible: true,
          cleanPreviousStartMs: cleanPrevStart,
          cleanPreviousEndMs: cleanPrevEnd,
        })
      : make('recalibrating', {
          reason: 'progress_below_threshold',
          observedAtMs: quotaObsMs ?? undefined,
          usedPercent,
          cycleStartMs,
          cycleEndMs,
        });
  }
  if (quotaObsMs === null) {
    return hasCleanPrev
      ? make('previous_only', {
          reason: 'clean_previous_available',
          usedPercent,
          cycleStartMs,
          cycleEndMs,
          cleanPreviousEligible: true,
          cleanPreviousStartMs: cleanPrevStart,
          cleanPreviousEndMs: cleanPrevEnd,
        })
      : make('recalibrating', { reason: 'unconfirmed_boundary', usedPercent });
  }
  return make('continuous', {
    observedAtMs: quotaObsMs,
    usedPercent,
    cycleStartMs,
    cycleEndMs,
    cleanPreviousEligible: hasCleanPrev,
    cleanPreviousStartMs: hasCleanPrev ? cleanPrevStart : null,
    cleanPreviousEndMs: hasCleanPrev ? cleanPrevEnd : null,
  });
};
