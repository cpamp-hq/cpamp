import { describe, expect, it } from 'vitest';
import type { TFunction } from 'i18next';
import {
  buildCodexQuotaWindowInfos,
  isProvisionalIdleCodexQuotaWindow,
} from '@/utils/quota/codexQuota';
import { resolveQuotaDisplayState } from '@/components/quota/quotaConfigs';
import { buildCodexQuotaWindows } from '@/utils/quota/providerRequests';
import { buildAccountQuotaDisplayWindows } from './accountQuotaDisplayWindows';
import {
  buildAccountQuotaUsageRanges,
  buildAccountQuotaWindowDefinitions,
} from './accountQuotaWindowDefinitions';
import { buildAccountWindowUsageTargetEntries } from './accountWindowUsageRows';
import {
  buildAccountQuotaSnapshotWriteEntries,
  mergeAccountQuotaSnapshotWindows,
} from './accountQuotaSnapshots';
import type { AccountRow } from './accountRows';
import type { AccountQuotaSnapshotWindow } from '@/services/api/usageService';
import type { CodexQuotaState } from '@/types';

const t = ((key: string) => key) as unknown as TFunction;

const makeCodexRow = (): AccountRow =>
  ({
    selectionKey: 'codex:codex-test.json',
    fileName: 'codex-test.json',
    provider: 'codex',
    authIndex: 'auth-idx-1',
    account: 'user@example.com',
    accountId: 'acct-1',
    disabled: false,
    quota: {
      status: 'unknown',
      remainingPercent: null,
      usedPercent: null,
      resetLabel: '-',
      resetAtMs: null,
      resetAccuracy: 'unknown',
      planType: 'pro',
      source: 'none',
    },
    raw: {
      name: 'codex-test.json',
      provider: 'codex',
      auth_index: 'auth-idx-1',
      account: 'user@example.com',
      account_id: 'acct-1',
    },
  }) as unknown as AccountRow;

describe('Codex provisional idle reset and reset_after_seconds propagation', () => {
  it('marks idle 0% Codex api_query windows provisional without dropping reset_after_seconds for snapshot writes', () => {
    const observedAtMs = Date.parse('2027-01-02T12:00:00Z');
    const fiveHourResetSec = Math.floor(observedAtMs / 1000) + 18_000;
    const weeklyResetSec = Math.floor(observedAtMs / 1000) + 604_800;

    const payload = {
      plan_type: 'pro',
      rate_limit: {
        allowed: true,
        limit_reached: false,
        primary_window: {
          used_percent: 0,
          limit_window_seconds: 18_000,
          reset_after_seconds: 18_000,
          reset_at: fiveHourResetSec,
        },
        secondary_window: {
          used_percent: 0,
          limit_window_seconds: 604_800,
          reset_after_seconds: 604_800,
          reset_at: weeklyResetSec,
        },
      },
    };

    const infos = buildCodexQuotaWindowInfos(payload, { observedAtMs });
    expect(infos[0]?.resetAfterSeconds).toBe(18_000);
    expect(infos[1]?.resetAfterSeconds).toBe(604_800);

    const quotaWindows = buildCodexQuotaWindows(payload, t, 'pro', observedAtMs);
    const row = makeCodexRow();
    const displayWindows = buildAccountQuotaDisplayWindows(row, {
      stores: {
        antigravityQuota: {},
        claudeQuota: {},
        codexQuota: {},
        kimiQuota: {},
        xaiQuota: {},
      },
      getDisplayCodexQuota: () => ({
        status: 'success',
        planType: 'pro',
        windows: quotaWindows,
        fetchedAtMs: observedAtMs,
        observedAtMs,
      }),
      translateQuotaWindowLabel: (label, labelKey) => label || labelKey || '',
      t,
      nowMs: observedAtMs,
    });

    expect(displayWindows).toHaveLength(2);
    expect(displayWindows[0]?.provisionalReset).toBe(true);
    expect(displayWindows[1]?.provisionalReset).toBe(true);
    expect(displayWindows[0]?.resetAfterSeconds).toBe(18_000);

    const definitions = buildAccountQuotaWindowDefinitions(displayWindows, observedAtMs);
    const entries = buildAccountQuotaSnapshotWriteEntries(
      [row],
      new Map([[row.selectionKey, definitions]]),
      {
        nowMs: observedAtMs,
        getObservation: () => ({
          source: 'api_query',
          source_observation_id: 'obs-1',
          observed_at_ms: observedAtMs,
          inventory_scope_key: 'codex:main',
          inventory_mode: 'complete',
        }),
      }
    );

    expect(entries).toHaveLength(1);
    const fiveHourInput = entries[0]?.windows.find((w) => w.provider_window_id === 'five-hour');
    expect(fiveHourInput?.reset_after_seconds).toBe(18_000);
    expect(fiveHourInput?.cycle_end_ms).toBe(fiveHourResetSec * 1000);
  });

  it('does not mark active 0% Codex windows or response_header windows as provisional', () => {
    expect(
      isProvisionalIdleCodexQuotaWindow({
        usedPercent: 0,
        limitWindowSeconds: 18_000,
        resetAfterSeconds: 17_000,
        observationSource: 'api_query',
      })
    ).toBe(false);

    expect(
      isProvisionalIdleCodexQuotaWindow({
        usedPercent: 0,
        limitWindowSeconds: 18_000,
        resetAfterSeconds: 18_000,
        observationSource: 'response_header',
      })
    ).toBe(false);
  });

  it('clears provisionalReset when backend snapshot confirms an active cycle', () => {
    const observedAtMs = Date.parse('2027-01-02T12:00:00Z');
    const resetAtMs = observedAtMs + 18_000 * 1000;
    const row = makeCodexRow();
    const displayWindows = buildAccountQuotaDisplayWindows(row, {
      stores: {
        antigravityQuota: {},
        claudeQuota: {},
        codexQuota: {},
        kimiQuota: {},
        xaiQuota: {},
      },
      getDisplayCodexQuota: () => ({
        status: 'success',
        planType: 'pro',
        windows: [
          {
            id: 'five-hour',
            label: '5h',
            usedPercent: 0,
            resetLabel: '5h',
            resetAtMs,
            resetAccuracy: 'exact',
            limitWindowSeconds: 18_000,
            resetAfterSeconds: 18_000,
            observationSource: 'api_query',
            observedAtMs,
            quotaProgressObservedAtMs: observedAtMs,
          },
        ],
        fetchedAtMs: observedAtMs,
        observedAtMs,
      }),
      translateQuotaWindowLabel: (label) => label || '',
      t,
      nowMs: observedAtMs,
    });
    const definitions = buildAccountQuotaWindowDefinitions(displayWindows, observedAtMs);
    expect(definitions[0]?.provisionalReset).toBe(true);

    const confirmedSnapshot: AccountQuotaSnapshotWindow = {
      provider_window_id: 'five-hour',
      window_kind: 'five_hour',
      window_mode: 'fixed',
      model_scope_kind: 'family',
      model_scope_key: 'codex_main',
      source: 'api_query',
      observed_at_ms: observedAtMs,
      boundary_accuracy: 'exact',
      cycle_start_ms: observedAtMs - 120_000,
      cycle_end_ms: resetAtMs - 120_000,
      duration_seconds: 18_000,
      used_percent: 0,
      remaining_percent: 100,
      stale: false,
      logical_window_id: 1,
      availability: 'active',
      current_cycle: {
        id: 10,
        activation_id: 1,
        state: 'active',
        scheduled_start_ms: observedAtMs - 120_000,
        scheduled_end_ms: resetAtMs - 120_000,
        actual_start_ms: observedAtMs - 120_000,
        duration_seconds: 18_000,
        boundary_accuracy: 'exact',
        forecast_eligible: false,
      },
    };

    const merged = mergeAccountQuotaSnapshotWindows(definitions, [confirmedSnapshot], {
      provider: 'codex',
    });
    expect(merged[0]?.provisionalReset).toBe(false);
    expect(merged[0]?.display.provisionalReset).toBe(false);
    expect(merged[0]?.display.resetAtMs).toBe(resetAtMs - 120_000);
  });

  it('preserves fixed Codex cycle bounds and reset_after_seconds under client clock skew without emitting future usage query ranges', () => {
    const clientNowMs = Date.parse('2027-01-02T12:00:00Z');
    // Host clock is 120s behind OpenAI; window started 100s ago (reset_after_seconds=17900),
    // so absolute reset_at - 18000s = clientNowMs + 20s > clientNowMs.
    const skewedResetSec = Math.floor((clientNowMs + 120_000) / 1000) + 17_900;
    const payload = {
      plan_type: 'pro',
      rate_limit: {
        allowed: true,
        limit_reached: false,
        primary_window: {
          used_percent: 0,
          limit_window_seconds: 18_000,
          reset_after_seconds: 17_900,
          reset_at: skewedResetSec,
        },
      },
    };
    const quotaWindows = buildCodexQuotaWindows(payload, t, 'pro', clientNowMs);
    const row = makeCodexRow();
    const displayWindows = buildAccountQuotaDisplayWindows(row, {
      stores: {
        antigravityQuota: {},
        claudeQuota: {},
        codexQuota: {},
        kimiQuota: {},
        xaiQuota: {},
      },
      getDisplayCodexQuota: () => ({
        status: 'success',
        planType: 'pro',
        windows: quotaWindows,
        fetchedAtMs: clientNowMs,
        observedAtMs: clientNowMs,
      }),
      translateQuotaWindowLabel: (label) => label || '',
      t,
      nowMs: clientNowMs,
    });

    expect(displayWindows).toHaveLength(1);
    expect(displayWindows[0]?.windowMode).toBe('fixed');
    expect(displayWindows[0]?.fromMs).toBeNull();
    expect(displayWindows[0]?.toMs).toBeNull();
    expect(displayWindows[0]?.cycleStartMs).toBe(skewedResetSec * 1000 - 18_000 * 1000);
    expect(displayWindows[0]?.cycleEndMs).toBe(skewedResetSec * 1000);
    expect(displayWindows[0]?.provisionalReset).toBeUndefined();

    const definitions = buildAccountQuotaWindowDefinitions(displayWindows, clientNowMs);
    const entries = buildAccountQuotaSnapshotWriteEntries(
      [row],
      new Map([[row.selectionKey, definitions]]),
      {
        nowMs: clientNowMs,
        getObservation: () => ({
          source: 'api_query',
          source_observation_id: 'obs-skew',
          observed_at_ms: clientNowMs,
          inventory_scope_key: 'codex:rate-limits',
          inventory_mode: 'complete',
        }),
      }
    );
    const fiveHour = entries[0]?.windows.find((w) => w.provider_window_id === 'five-hour');
    expect(fiveHour?.window_mode).toBe('fixed');
    expect(fiveHour?.boundary_accuracy).toBe('exact');
    expect(fiveHour?.cycle_start_ms).toBe(skewedResetSec * 1000 - 18_000 * 1000);
    expect(fiveHour?.cycle_end_ms).toBe(skewedResetSec * 1000);
    expect(fiveHour?.reset_after_seconds).toBe(17_900);

    // Usage query targets must NOT emit future-ended current or previous ranges under clock skew.
    expect(buildAccountQuotaUsageRanges(definitions[0], clientNowMs)).toEqual([]);
    expect(
      buildAccountWindowUsageTargetEntries(
        [row],
        new Map([[row.selectionKey, definitions]]),
        clientNowMs
      )
    ).toEqual([]);
  });

  it('keeps inherited idle api_query reset provisional after merging a newer reset-less response_header with zero or nonzero usage', () => {
    const t0 = Date.parse('2027-01-02T12:00:00Z');
    const t1 = t0 + 30_000;
    const resetAtMs = t0 + 18_000 * 1000;

    for (const incomingUsedPercent of [0, 18]) {
      const activeState: CodexQuotaState = {
        status: 'success',
        planType: 'pro',
        fetchedAtMs: t0,
        observedAtMs: t0,
        windows: [
          {
            id: 'five-hour',
            label: '5h',
            usedPercent: 0,
            resetLabel: '01/02 17:00',
            resetAtMs,
            resetAccuracy: 'exact',
            limitWindowSeconds: 18_000,
            resetAfterSeconds: 18_000,
            resetObservationSource: 'api_query',
            resetProvisional: true,
            observationSource: 'api_query',
            observedAtMs: t0,
            quotaProgressObservedAtMs: t0,
          },
        ],
      };
      const observedState: CodexQuotaState = {
        status: 'success',
        planType: 'pro',
        observedFromUsageHeaders: true,
        observedAtMs: t1,
        windows: [
          {
            id: 'five-hour',
            label: '5h',
            usedPercent: incomingUsedPercent,
            resetLabel: '-',
            resetAtMs: null,
            resetAccuracy: 'unknown',
            limitWindowSeconds: 18_000,
            observationSource: 'response_header',
            observedAtMs: t1,
            quotaProgressObservedAtMs: t1,
          },
        ],
      };
      const mergedState = resolveQuotaDisplayState(activeState, observedState);

      expect(mergedState?.windows?.[0]?.usedPercent).toBe(incomingUsedPercent);
      expect(mergedState?.windows?.[0]?.observationSource).toBe('response_header');
      expect(mergedState?.windows?.[0]?.resetObservationSource).toBe('api_query');
      expect(mergedState?.windows?.[0]?.resetProvisional).toBe(true);

      const row = makeCodexRow();
      const displayWindows = buildAccountQuotaDisplayWindows(row, {
        stores: {
          antigravityQuota: {},
          claudeQuota: {},
          codexQuota: {},
          kimiQuota: {},
          xaiQuota: {},
        },
        getDisplayCodexQuota: () => mergedState,
        translateQuotaWindowLabel: (label) => label || '',
        t,
        nowMs: t1,
      });

      expect(displayWindows).toHaveLength(1);
      expect(displayWindows[0]?.provisionalReset).toBe(true);
    }
  });
});
