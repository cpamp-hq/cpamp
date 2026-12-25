import { describe, expect, it } from 'vitest';
import type { MonitoringAccountWindowUsageItem } from '@/services/api/usageService';
import type { AccountRow } from './accountRows';
import { accountWindowUsageRequestKey } from './accountWindowUsageRows';
import {
  resolveAccountQuotaWindowUsageAndForecast,
  type AccountQuotaWindowUsagePresentationInput,
} from './accountQuotaWindowUsagePresentation';

const makeAccountRow = (overrides: Partial<AccountRow> = {}): AccountRow =>
  ({
    key: 'account:test:key',
    selectionKey: 'account:test:key',
    fileName: 'account.json',
    provider: 'codex',
    accountLabel: 'test@example.com',
    planType: 'plus',
    priority: 0,
    disabled: false,
    runtimeOnly: false,
    authIndex: '1',
    updatedAtMs: 1000,
    statusMessage: '',
    raw: {
      name: 'account.json',
      type: 'codex',
    },
    usage: {
      success: 0,
      failure: 0,
      successRate: 100,
      recentRequests: [],
    },
    quota: {
      status: 'ok',
      remainingPercent: 100,
      usedPercent: 0,
      resetLabel: '-',
      resetAtMs: null,
      resetAccuracy: 'unknown',
      planType: 'plus',
      source: 'none',
    },
    ...overrides,
  }) as AccountRow;

const makeUsageItem = (
  overrides: Partial<MonitoringAccountWindowUsageItem> = {}
): MonitoringAccountWindowUsageItem => ({
  row_key: 'account:test:key',
  matched: true,
  from_ms: 1000,
  to_ms: 2000,
  total_requests: 10,
  success_calls: 9,
  failure_calls: 1,
  total_tokens: 15_000,
  total_cost: 1.5,
  success_rate: 0.9,
  last_seen_ms: 1500,
  sync_status: 'ready',
  scope_match_status: 'complete',
  unmatched_requests: 0,
  ...overrides,
});

describe('accountQuotaWindowUsagePresentation', () => {
  it('correctly maps matched current usage to cost and tokens', () => {
    const row = makeAccountRow();
    const window: AccountQuotaWindowUsagePresentationInput = {
      key: 'five-hour',
      providerWindowId: 'five-hour',
      windowMode: 'fixed',
      cycleStartMs: 1000,
      cycleEndMs: 3000,
    };
    const reqKey = accountWindowUsageRequestKey(row.selectionKey, 'five-hour', 'current');
    const usageByKey = new Map<string, MonitoringAccountWindowUsageItem>([
      [reqKey, makeUsageItem({ total_cost: 2.5, total_tokens: 20_000 })],
    ]);

    const result = resolveAccountQuotaWindowUsageAndForecast(row, window, usageByKey);
    expect(result.hasTrustedCurrentActual).toBe(true);
    expect(result.currentCost).toBe(2.5);
    expect(result.currentTokens).toBe(20_000);
  });

  it('handles matched actual 0 correctly', () => {
    const row = makeAccountRow();
    const window: AccountQuotaWindowUsagePresentationInput = {
      key: 'five-hour',
      providerWindowId: 'five-hour',
      windowMode: 'fixed',
    };
    const reqKey = accountWindowUsageRequestKey(row.selectionKey, 'five-hour', 'current');
    const usageByKey = new Map<string, MonitoringAccountWindowUsageItem>([
      [reqKey, makeUsageItem({ total_cost: 0, total_tokens: 0, total_requests: 0 })],
    ]);

    const result = resolveAccountQuotaWindowUsageAndForecast(row, window, usageByKey);
    expect(result.hasTrustedCurrentActual).toBe(true);
    expect(result.currentCost).toBe(0);
    expect(result.currentTokens).toBe(0);
  });

  it('does not treat unmatched current usage as trusted 0 or trusted actual', () => {
    const row = makeAccountRow();
    const window: AccountQuotaWindowUsagePresentationInput = {
      key: 'five-hour',
      providerWindowId: 'five-hour',
      windowMode: 'fixed',
    };
    const reqKey = accountWindowUsageRequestKey(row.selectionKey, 'five-hour', 'current');
    const usageByKey = new Map<string, MonitoringAccountWindowUsageItem>([
      [reqKey, makeUsageItem({ matched: false })],
    ]);

    const result = resolveAccountQuotaWindowUsageAndForecast(row, window, usageByKey);
    expect(result.hasTrustedCurrentActual).toBe(false);
    expect(result.currentCost).toBeNull();
    expect(result.currentTokens).toBeNull();
  });

  it('does not treat incomplete model scope as trusted current actual', () => {
    const row = makeAccountRow();
    const window: AccountQuotaWindowUsagePresentationInput = {
      key: 'five-hour',
      providerWindowId: 'five-hour',
      windowMode: 'fixed',
    };
    const reqKey = accountWindowUsageRequestKey(row.selectionKey, 'five-hour', 'current');
    const usageByKey = new Map<string, MonitoringAccountWindowUsageItem>([
      [reqKey, makeUsageItem({ scope_match_status: 'partial' })],
    ]);

    const result = resolveAccountQuotaWindowUsageAndForecast(row, window, usageByKey);
    expect(result.hasTrustedCurrentActual).toBe(false);
    expect(result.currentCost).toBeNull();
    expect(result.currentTokens).toBeNull();
  });

  it('produces forecast when current usage and reliable quota progress are available', () => {
    const row = makeAccountRow();
    const window: AccountQuotaWindowUsagePresentationInput = {
      key: 'five-hour',
      providerWindowId: 'five-hour',
      windowMode: 'fixed',
      cycleStartMs: 1000,
      cycleEndMs: 5000,
      usedPercent: 50,
      quotaProgressObservedAtMs: 3000,
    };
    const reqKey = accountWindowUsageRequestKey(row.selectionKey, 'five-hour', 'current');
    const usageByKey = new Map<string, MonitoringAccountWindowUsageItem>([
      [
        reqKey,
        makeUsageItem({
          total_cost: 2.0,
          total_tokens: 10_000,
          last_seen_ms: 2500,
        }),
      ],
    ]);

    const result = resolveAccountQuotaWindowUsageAndForecast(row, window, usageByKey);
    expect(result.hasTrustedCurrentActual).toBe(true);
    expect(result.currentCost).toBe(2.0);
    expect(result.currentTokens).toBe(10_000);
    expect(result.forecast).not.toBeNull();
    expect(result.forecastCost).toBe(4.0); // 2.0 / 0.5
    expect(result.forecastTokens).toBe(20_000);
  });

  it('supports previous usage fallback when current has no observation', () => {
    const row = makeAccountRow();
    const window: AccountQuotaWindowUsagePresentationInput = {
      key: 'five-hour',
      providerWindowId: 'five-hour',
      windowMode: 'fixed',
      cycleStartMs: 1000,
      cycleEndMs: 5000,
      usedPercent: 20,
      quotaProgressObservedAtMs: 2000,
    };
    const prevReqKey = accountWindowUsageRequestKey(row.selectionKey, 'five-hour', 'previous');
    const usageByKey = new Map<string, MonitoringAccountWindowUsageItem>([
      [
        prevReqKey,
        makeUsageItem({
          total_cost: 10.0,
          total_tokens: 50_000,
        }),
      ],
    ]);

    const result = resolveAccountQuotaWindowUsageAndForecast(row, window, usageByKey);
    expect(result.hasTrustedCurrentActual).toBe(false);
    // Detail VM gets the forecast from previous cycle:
    expect(result.forecast).not.toBeNull();
    expect(result.forecast?.cost).toBe(10.0);
    // But list presentation must NOT show standalone forecast without current actual:
    expect(result.forecastCost).toBeNull();
    expect(result.forecastTokens).toBeNull();
  });

  it('does not forecast rolling window as fixed/calendar', () => {
    const row = makeAccountRow();
    const window: AccountQuotaWindowUsagePresentationInput = {
      key: 'rolling-1',
      providerWindowId: 'rolling-1',
      windowMode: 'rolling',
      usedPercent: 50,
      quotaProgressObservedAtMs: 3000,
    };
    const reqKey = accountWindowUsageRequestKey(row.selectionKey, 'rolling-1', 'current');
    const usageByKey = new Map<string, MonitoringAccountWindowUsageItem>([
      [reqKey, makeUsageItem({ total_cost: 1.0, total_tokens: 5000, last_seen_ms: 2000 })],
    ]);

    const result = resolveAccountQuotaWindowUsageAndForecast(row, window, usageByKey);
    expect(result.hasTrustedCurrentActual).toBe(true);
    expect(result.currentCost).toBe(1.0);
    expect(result.forecast).toBeNull();
    expect(result.forecastCost).toBeNull();
  });

  it('does not forecast when stale or inactive lifecycle', () => {
    const row = makeAccountRow();
    const window: AccountQuotaWindowUsagePresentationInput = {
      key: 'five-hour',
      providerWindowId: 'five-hour',
      windowMode: 'fixed',
      cycleStartMs: 1000,
      cycleEndMs: 5000,
      usedPercent: 50,
      quotaProgressObservedAtMs: 3000,
      availability: 'inactive',
      stale: true,
    };
    const reqKey = accountWindowUsageRequestKey(row.selectionKey, 'five-hour', 'current');
    const usageByKey = new Map<string, MonitoringAccountWindowUsageItem>([
      [reqKey, makeUsageItem({ total_cost: 2.0, total_tokens: 10_000, last_seen_ms: 2500 })],
    ]);

    const result = resolveAccountQuotaWindowUsageAndForecast(row, window, usageByKey);
    expect(result.hasTrustedCurrentActual).toBe(true);
    expect(result.forecast).toBeNull();
  });

  it('does not do unsafe quota scaling when usage observation is after quota progress observation', () => {
    const row = makeAccountRow();
    const window: AccountQuotaWindowUsagePresentationInput = {
      key: 'five-hour',
      providerWindowId: 'five-hour',
      windowMode: 'fixed',
      cycleStartMs: 1000,
      cycleEndMs: 5000,
      usedPercent: 50,
      quotaProgressObservedAtMs: 2000, // quota observed at 2000
    };
    const reqKey = accountWindowUsageRequestKey(row.selectionKey, 'five-hour', 'current');
    const usageByKey = new Map<string, MonitoringAccountWindowUsageItem>([
      [
        reqKey,
        makeUsageItem({
          total_cost: 3.0,
          total_tokens: 15_000,
          last_seen_ms: 2500, // usage occurred AFTER quota observation
        }),
      ],
    ]);

    const result = resolveAccountQuotaWindowUsageAndForecast(row, window, usageByKey);
    expect(result.hasTrustedCurrentActual).toBe(true);
    expect(result.currentCost).toBe(3.0);
    // Scaling should not be attempted on current usage that is ahead of quota observation
    expect(result.forecast).toBeNull();
    expect(result.forecastCost).toBeNull();
  });

  it('ensures forecast is never lower than trusted current actual', () => {
    const row = makeAccountRow();
    const window: AccountQuotaWindowUsagePresentationInput = {
      key: 'five-hour',
      providerWindowId: 'five-hour',
      windowMode: 'fixed',
      cycleStartMs: 1000,
      cycleEndMs: 5000,
      usedPercent: 80,
      quotaProgressObservedAtMs: 3000,
    };
    const reqKey = accountWindowUsageRequestKey(row.selectionKey, 'five-hour', 'current');
    // If estimateWindowUsage somehow gave a smaller result than trusted actual, forecast is discarded
    const usageByKey = new Map<string, MonitoringAccountWindowUsageItem>([
      [
        reqKey,
        makeUsageItem({
          total_cost: 10.0,
          total_tokens: 100_000,
          last_seen_ms: 2500,
        }),
      ],
    ]);

    const result = resolveAccountQuotaWindowUsageAndForecast(row, window, usageByKey);
    expect(result.hasTrustedCurrentActual).toBe(true);
    expect(result.currentCost).toBe(10.0);
    if (result.forecast) {
      expect(result.forecast.cost).toBeGreaterThanOrEqual(10.0);
      expect(result.forecast.tokens).toBeGreaterThanOrEqual(100_000);
    }
  });

  describe('Claude lifecycle generation and forecast degradation', () => {
    const naturalStartMs = Date.parse('2026-12-14T00:00:00Z');
    const resetDetectedAtMs = Date.parse('2026-12-19T00:00:00Z');
    const naturalEndMs = Date.parse('2026-12-21T00:00:00Z');
    const makeClaudeRow = () =>
      makeAccountRow({
        key: 'claude.json\u0000claude-1',
        selectionKey: 'claude.json\u0000claude-1',
        fileName: 'claude.json',
        provider: 'claude',
        authIndex: 'claude-1',
        raw: { name: 'claude.json', type: 'claude', provider: 'claude' },
      });

    it('enters recalibrating instead of extrapolating after a same-natural-cycle Claude early reset', () => {
      const row = makeClaudeRow();
      const window: AccountQuotaWindowUsagePresentationInput = {
        key: 'seven-day',
        providerWindowId: 'seven-day',
        windowMode: 'fixed',
        availability: 'active',
        usedPercent: 2,
        remainingPercent: 98,
        cycleStartMs: resetDetectedAtMs,
        cycleEndMs: naturalEndMs,
        observedAtMs: resetDetectedAtMs + 60_000,
        quotaProgressObservedAtMs: resetDetectedAtMs + 60_000,
        currentCycle: {
          id: 2,
          activationId: 1,
          state: 'active',
          scheduledStartMs: naturalStartMs,
          scheduledEndMs: naturalEndMs,
          actualStartMs: resetDetectedAtMs,
          actualEndMs: null,
          durationSeconds: 7 * 24 * 3600,
          boundaryAccuracy: 'exact',
          endReason: '',
          parentCycleId: 1,
          forecastEligible: true,
        },
        previousCycle: {
          id: 1,
          activationId: 1,
          state: 'closed',
          scheduledStartMs: naturalStartMs,
          scheduledEndMs: naturalEndMs,
          actualStartMs: naturalStartMs,
          actualEndMs: resetDetectedAtMs,
          durationSeconds: 7 * 24 * 3600,
          boundaryAccuracy: 'exact',
          endReason: 'early_reset',
          parentCycleId: null,
          forecastEligible: true,
        },
      };
      const usageByKey = new Map<string, MonitoringAccountWindowUsageItem>([
        [
          accountWindowUsageRequestKey(row.selectionKey, 'seven-day', 'current'),
          makeUsageItem({
            row_key: row.selectionKey,
            window_key: 'seven-day',
            from_ms: resetDetectedAtMs,
            to_ms: resetDetectedAtMs + 60_000,
            total_requests: 12,
            total_tokens: 120_000,
            total_cost: 4.5,
            last_seen_ms: resetDetectedAtMs + 30_000,
          }),
        ],
        [
          accountWindowUsageRequestKey(row.selectionKey, 'seven-day', 'previous'),
          makeUsageItem({
            row_key: row.selectionKey,
            window_key: 'seven-day',
            from_ms: naturalStartMs,
            to_ms: resetDetectedAtMs,
            total_requests: 500,
            total_tokens: 5_000_000,
            total_cost: 257.66,
            last_seen_ms: resetDetectedAtMs - 1_000,
          }),
        ],
      ]);

      const result = resolveAccountQuotaWindowUsageAndForecast(row, window, usageByKey);
      expect(result.hasTrustedCurrentActual).toBe(true);
      expect(result.currentCost).toBe(4.5);
      expect(result.forecast).toBeNull();
      expect(result.forecastCost).toBeNull();
      expect(result.forecastTokens).toBeNull();
      expect(result.forecastState).toBe('recalibrating');
    });

    it.each(['early_reset', 'provider_reset'] as const)(
      'never falls back to an incomplete %s previous cycle even when forecastEligible is true',
      (endReason) => {
        const row = makeClaudeRow();
        const window: AccountQuotaWindowUsagePresentationInput = {
          key: 'seven-day',
          providerWindowId: 'seven-day',
          windowMode: 'fixed',
          availability: 'active',
          usedPercent: 0,
          remainingPercent: 100,
          cycleStartMs: resetDetectedAtMs,
          cycleEndMs: naturalEndMs,
          observedAtMs: resetDetectedAtMs + 60_000,
          quotaProgressObservedAtMs: resetDetectedAtMs + 60_000,
          currentCycle: {
            id: 2,
            activationId: 1,
            state: 'active',
            scheduledStartMs: resetDetectedAtMs,
            scheduledEndMs: naturalEndMs,
            actualStartMs: resetDetectedAtMs,
            actualEndMs: null,
            durationSeconds: 7 * 24 * 3600,
            boundaryAccuracy: 'exact',
            endReason: '',
            parentCycleId: 1,
            forecastEligible: true,
          },
          previousCycle: {
            id: 1,
            activationId: 1,
            state: 'closed',
            scheduledStartMs: naturalStartMs,
            scheduledEndMs: naturalEndMs,
            actualStartMs: naturalStartMs,
            actualEndMs: resetDetectedAtMs,
            durationSeconds: 7 * 24 * 3600,
            boundaryAccuracy: 'exact',
            endReason,
            parentCycleId: null,
            forecastEligible: true,
          },
        };
        const usageByKey = new Map<string, MonitoringAccountWindowUsageItem>([
          [
            accountWindowUsageRequestKey(row.selectionKey, 'seven-day', 'current'),
            makeUsageItem({
              row_key: row.selectionKey,
              window_key: 'seven-day',
              from_ms: resetDetectedAtMs,
              to_ms: resetDetectedAtMs + 60_000,
              total_requests: 0,
              total_tokens: 0,
              total_cost: 0,
              last_seen_ms: null,
            }),
          ],
          [
            accountWindowUsageRequestKey(row.selectionKey, 'seven-day', 'previous'),
            makeUsageItem({
              row_key: row.selectionKey,
              window_key: 'seven-day',
              from_ms: naturalStartMs,
              to_ms: resetDetectedAtMs,
              total_requests: 400,
              total_tokens: 4_000_000,
              total_cost: 200,
              last_seen_ms: resetDetectedAtMs - 1_000,
            }),
          ],
        ]);

        const result = resolveAccountQuotaWindowUsageAndForecast(row, window, usageByKey);
        expect(result.forecast).toBeNull();
        expect(result.forecastCost).toBeNull();
        expect(result.forecastState).not.toBe('ready');
      }
    );

    it('allows fallback to a complete scheduled previous cycle on Claude', () => {
      const row = makeClaudeRow();
      const prevStartMs = naturalStartMs - 7 * 24 * 3600 * 1000;
      const window: AccountQuotaWindowUsagePresentationInput = {
        key: 'seven-day',
        providerWindowId: 'seven-day',
        windowMode: 'fixed',
        availability: 'active',
        usedPercent: 0,
        remainingPercent: 100,
        cycleStartMs: naturalStartMs,
        cycleEndMs: naturalEndMs,
        observedAtMs: naturalStartMs + 60_000,
        quotaProgressObservedAtMs: naturalStartMs + 60_000,
        currentCycle: {
          id: 2,
          activationId: 1,
          state: 'active',
          scheduledStartMs: naturalStartMs,
          scheduledEndMs: naturalEndMs,
          actualStartMs: naturalStartMs,
          actualEndMs: null,
          durationSeconds: 7 * 24 * 3600,
          boundaryAccuracy: 'exact',
          endReason: '',
          parentCycleId: 1,
          forecastEligible: true,
        },
        previousCycle: {
          id: 1,
          activationId: 1,
          state: 'closed',
          scheduledStartMs: prevStartMs,
          scheduledEndMs: naturalStartMs,
          actualStartMs: prevStartMs,
          actualEndMs: naturalStartMs,
          durationSeconds: 7 * 24 * 3600,
          boundaryAccuracy: 'exact',
          endReason: 'scheduled',
          parentCycleId: null,
          forecastEligible: true,
        },
      };
      const usageByKey = new Map<string, MonitoringAccountWindowUsageItem>([
        [
          accountWindowUsageRequestKey(row.selectionKey, 'seven-day', 'current'),
          makeUsageItem({
            row_key: row.selectionKey,
            window_key: 'seven-day',
            from_ms: naturalStartMs,
            to_ms: naturalStartMs + 60_000,
            total_requests: 0,
            total_tokens: 0,
            total_cost: 0,
            last_seen_ms: null,
          }),
        ],
        [
          accountWindowUsageRequestKey(row.selectionKey, 'seven-day', 'previous'),
          makeUsageItem({
            row_key: row.selectionKey,
            window_key: 'seven-day',
            from_ms: prevStartMs,
            to_ms: naturalStartMs,
            total_requests: 300,
            total_tokens: 3_000_000,
            total_cost: 120,
            last_seen_ms: naturalStartMs - 1_000,
          }),
        ],
      ]);

      const result = resolveAccountQuotaWindowUsageAndForecast(row, window, usageByKey);
      expect(result.forecast).toMatchObject({ basis: 'previous', cost: 120, tokens: 3_000_000 });
      expect(result.forecastState).toBe('ready');
    });

    it('rejects pre-reset usage range, missing lifecycle, snapshot failure, lagging sync, and sub-1% progress on Claude', () => {
      const row = makeClaudeRow();
      const confirmedCurrentCycle = {
        id: 2,
        activationId: 1,
        state: 'active' as const,
        scheduledStartMs: naturalStartMs,
        scheduledEndMs: naturalEndMs,
        actualStartMs: naturalStartMs,
        actualEndMs: null,
        durationSeconds: 7 * 24 * 3600,
        boundaryAccuracy: 'exact' as const,
        endReason: '',
        parentCycleId: null,
        forecastEligible: true,
      };
      const baseWindow: AccountQuotaWindowUsagePresentationInput = {
        key: 'seven-day',
        providerWindowId: 'seven-day',
        windowMode: 'fixed',
        availability: 'active',
        usedPercent: 20,
        remainingPercent: 80,
        cycleStartMs: naturalStartMs,
        cycleEndMs: naturalEndMs,
        observedAtMs: naturalStartMs + 60_000,
        quotaProgressObservedAtMs: naturalStartMs + 60_000,
        currentCycle: confirmedCurrentCycle,
        previousCycle: null,
      };
      const reqKey = accountWindowUsageRequestKey(row.selectionKey, 'seven-day', 'current');
      const alignedUsage = makeUsageItem({
        row_key: row.selectionKey,
        window_key: 'seven-day',
        from_ms: naturalStartMs,
        to_ms: naturalStartMs + 60_000,
        total_requests: 10,
        total_tokens: 100_000,
        total_cost: 5,
        last_seen_ms: naturalStartMs + 30_000,
      });

      // Pre-reset usage range (from_ms before actualStartMs)
      const preReset = resolveAccountQuotaWindowUsageAndForecast(
        row,
        baseWindow,
        new Map([[reqKey, { ...alignedUsage, from_ms: naturalStartMs - 1_000 }]])
      );
      expect(preReset.hasTrustedCurrentActual).toBe(false);
      expect(preReset.forecast).toBeNull();
      expect(preReset.forecastState).toBe('insufficient_evidence');

      // No lifecycle evidence on Claude
      const noLifecycle = resolveAccountQuotaWindowUsageAndForecast(
        row,
        {
          key: 'seven-day',
          providerWindowId: 'seven-day',
          windowMode: 'fixed',
          usedPercent: 2,
          remainingPercent: 98,
          cycleStartMs: naturalStartMs,
          cycleEndMs: naturalEndMs,
          observedAtMs: naturalStartMs + 60_000,
          quotaProgressObservedAtMs: naturalStartMs + 60_000,
        },
        new Map([[reqKey, alignedUsage]])
      );
      expect(noLifecycle.hasTrustedCurrentActual).toBe(false);
      expect(noLifecycle.forecast).toBeNull();
      expect(noLifecycle.forecastState).toBe('insufficient_evidence');

      // Snapshot failure suppresses extrapolation even with confirmed lifecycle
      const snapshotFailed = resolveAccountQuotaWindowUsageAndForecast(
        row,
        { ...baseWindow, snapshotUnavailable: true },
        new Map([[reqKey, alignedUsage]])
      );
      expect(snapshotFailed.forecast).toBeNull();
      expect(snapshotFailed.forecastState).toBe('insufficient_evidence');

      // Incomplete sync status
      const laggingSync = resolveAccountQuotaWindowUsageAndForecast(
        row,
        baseWindow,
        new Map([[reqKey, { ...alignedUsage, sync_status: 'syncing' }]])
      );
      expect(laggingSync.hasTrustedCurrentActual).toBe(false);
      expect(laggingSync.forecast).toBeNull();
      expect(laggingSync.forecastState).toBe('insufficient_evidence');

      // Observation gap (quota observed before current cycle start)
      const observedBeforeStart = resolveAccountQuotaWindowUsageAndForecast(
        row,
        { ...baseWindow, quotaProgressObservedAtMs: naturalStartMs - 1 },
        new Map([[reqKey, alignedUsage]])
      );
      expect(observedBeforeStart.forecast).toBeNull();
      expect(observedBeforeStart.forecastState).toBe('insufficient_evidence');

      // Sub-1% progress does not extrapolate
      const tinyPercent = resolveAccountQuotaWindowUsageAndForecast(
        row,
        { ...baseWindow, usedPercent: 0.5, remainingPercent: 99.5 },
        new Map([[reqKey, alignedUsage]])
      );
      expect(tinyPercent.hasTrustedCurrentActual).toBe(true);
      expect(tinyPercent.forecast).toBeNull();
      expect(tinyPercent.forecastState).toBe('insufficient_evidence');

      // Incomplete model scope returns unavailable
      const incompleteScope = resolveAccountQuotaWindowUsageAndForecast(
        row,
        { ...baseWindow, modelScope: { kind: 'family', key: 'opus', complete: false } },
        new Map()
      );
      expect(incompleteScope.forecast).toBeNull();
      expect(incompleteScope.forecastState).toBe('unavailable');
    });

    it('evaluates 5h and 7d Claude windows independently', () => {
      const row = makeClaudeRow();
      const fiveHourStartMs = resetDetectedAtMs - 3600_000;
      const fiveHourEndMs = resetDetectedAtMs + 4 * 3600_000;
      const usageByKey = new Map<string, MonitoringAccountWindowUsageItem>([
        [
          accountWindowUsageRequestKey(row.selectionKey, 'five-hour', 'current'),
          makeUsageItem({
            row_key: row.selectionKey,
            window_key: 'five-hour',
            from_ms: fiveHourStartMs,
            to_ms: resetDetectedAtMs + 60_000,
            total_requests: 5,
            total_tokens: 50_000,
            total_cost: 2,
            last_seen_ms: resetDetectedAtMs + 30_000,
          }),
        ],
        [
          accountWindowUsageRequestKey(row.selectionKey, 'seven-day', 'current'),
          makeUsageItem({
            row_key: row.selectionKey,
            window_key: 'seven-day',
            from_ms: resetDetectedAtMs,
            to_ms: resetDetectedAtMs + 60_000,
            total_requests: 5,
            total_tokens: 50_000,
            total_cost: 2,
            last_seen_ms: resetDetectedAtMs + 30_000,
          }),
        ],
      ]);

      const fiveHour = resolveAccountQuotaWindowUsageAndForecast(
        row,
        {
          key: 'five-hour',
          providerWindowId: 'five-hour',
          windowMode: 'fixed',
          availability: 'active',
          usedPercent: 25,
          remainingPercent: 75,
          cycleStartMs: fiveHourStartMs,
          cycleEndMs: fiveHourEndMs,
          observedAtMs: resetDetectedAtMs + 60_000,
          quotaProgressObservedAtMs: resetDetectedAtMs + 60_000,
          currentCycle: {
            id: 11,
            activationId: 1,
            state: 'active',
            scheduledStartMs: fiveHourStartMs,
            scheduledEndMs: fiveHourEndMs,
            actualStartMs: fiveHourStartMs,
            actualEndMs: null,
            durationSeconds: 5 * 3600,
            boundaryAccuracy: 'exact',
            endReason: '',
            parentCycleId: 10,
            forecastEligible: true,
          },
          previousCycle: null,
        },
        usageByKey
      );
      const sevenDay = resolveAccountQuotaWindowUsageAndForecast(
        row,
        {
          key: 'seven-day',
          providerWindowId: 'seven-day',
          windowMode: 'fixed',
          availability: 'active',
          usedPercent: 2,
          remainingPercent: 98,
          cycleStartMs: resetDetectedAtMs,
          cycleEndMs: naturalEndMs,
          observedAtMs: resetDetectedAtMs + 60_000,
          quotaProgressObservedAtMs: resetDetectedAtMs + 60_000,
          currentCycle: {
            id: 2,
            activationId: 1,
            state: 'active',
            scheduledStartMs: naturalStartMs,
            scheduledEndMs: naturalEndMs,
            actualStartMs: resetDetectedAtMs,
            actualEndMs: null,
            durationSeconds: 7 * 24 * 3600,
            boundaryAccuracy: 'exact',
            endReason: '',
            parentCycleId: 1,
            forecastEligible: true,
          },
          previousCycle: {
            id: 1,
            activationId: 1,
            state: 'closed',
            scheduledStartMs: naturalStartMs,
            scheduledEndMs: naturalEndMs,
            actualStartMs: naturalStartMs,
            actualEndMs: resetDetectedAtMs,
            durationSeconds: 7 * 24 * 3600,
            boundaryAccuracy: 'exact',
            endReason: 'early_reset',
            parentCycleId: null,
            forecastEligible: false,
          },
        },
        usageByKey
      );

      expect(fiveHour.forecastState).toBe('ready');
      expect(fiveHour.forecast).toMatchObject({ basis: 'quota', cost: 8, tokens: 200_000 });
      expect(sevenDay.forecastState).toBe('recalibrating');
      expect(sevenDay.forecast).toBeNull();

      // Unavailable takes precedence over recalibrating on stale/incomplete-scope windows
      const staleEarlyReset = resolveAccountQuotaWindowUsageAndForecast(
        row,
        {
          key: 'seven-day',
          providerWindowId: 'seven-day',
          windowMode: 'fixed',
          availability: 'active',
          stale: true,
          usedPercent: 2,
          remainingPercent: 98,
          cycleStartMs: resetDetectedAtMs,
          cycleEndMs: naturalEndMs,
          observedAtMs: resetDetectedAtMs + 60_000,
          quotaProgressObservedAtMs: resetDetectedAtMs + 60_000,
          currentCycle: {
            id: 2,
            activationId: 1,
            state: 'active',
            scheduledStartMs: naturalStartMs,
            scheduledEndMs: naturalEndMs,
            actualStartMs: resetDetectedAtMs,
            actualEndMs: null,
            durationSeconds: 7 * 24 * 3600,
            boundaryAccuracy: 'exact',
            endReason: '',
            parentCycleId: 1,
            forecastEligible: true,
          },
          previousCycle: {
            id: 1,
            activationId: 1,
            state: 'closed',
            scheduledStartMs: naturalStartMs,
            scheduledEndMs: naturalEndMs,
            actualStartMs: naturalStartMs,
            actualEndMs: resetDetectedAtMs,
            durationSeconds: 7 * 24 * 3600,
            boundaryAccuracy: 'exact',
            endReason: 'early_reset',
            parentCycleId: null,
            forecastEligible: false,
          },
        },
        usageByKey
      );
      expect(staleEarlyReset.forecast).toBeNull();
      expect(staleEarlyReset.forecastState).toBe('unavailable');

      // Lagging previous usage never qualifies as a fallback basis
      const prevStartMs = naturalStartMs - 7 * 24 * 3600 * 1000;
      const laggingPrev = resolveAccountQuotaWindowUsageAndForecast(
        row,
        {
          key: 'seven-day',
          providerWindowId: 'seven-day',
          windowMode: 'fixed',
          availability: 'active',
          usedPercent: 0,
          remainingPercent: 100,
          cycleStartMs: naturalStartMs,
          cycleEndMs: naturalEndMs,
          observedAtMs: naturalStartMs + 60_000,
          quotaProgressObservedAtMs: naturalStartMs + 60_000,
          currentCycle: {
            id: 3,
            activationId: 1,
            state: 'active',
            scheduledStartMs: naturalStartMs,
            scheduledEndMs: naturalEndMs,
            actualStartMs: naturalStartMs,
            actualEndMs: null,
            durationSeconds: 7 * 24 * 3600,
            boundaryAccuracy: 'exact',
            endReason: '',
            parentCycleId: 2,
            forecastEligible: true,
          },
          previousCycle: {
            id: 2,
            activationId: 1,
            state: 'closed',
            scheduledStartMs: prevStartMs,
            scheduledEndMs: naturalStartMs,
            actualStartMs: prevStartMs,
            actualEndMs: naturalStartMs,
            durationSeconds: 7 * 24 * 3600,
            boundaryAccuracy: 'exact',
            endReason: 'scheduled',
            parentCycleId: null,
            forecastEligible: true,
          },
        },
        new Map([
          [
            accountWindowUsageRequestKey(row.selectionKey, 'seven-day', 'previous'),
            makeUsageItem({
              row_key: row.selectionKey,
              window_key: 'seven-day',
              from_ms: prevStartMs,
              to_ms: naturalStartMs,
              total_requests: 100,
              total_tokens: 1_000_000,
              total_cost: 50,
              sync_status: 'syncing',
            }),
          ],
        ])
      );
      expect(laggingPrev.forecast).toBeNull();
      expect(laggingPrev.forecastState).toBe('insufficient_evidence');
    });

    it('does not fall back to a truncated Claude previous cycle later closed as scheduled', () => {
      const row = makeClaudeRow();
      const prevScheduledStartMs = naturalStartMs - 7 * 24 * 3600 * 1000;
      const prevEarlyResetAtMs = naturalStartMs - 2 * 24 * 3600 * 1000;
      const result = resolveAccountQuotaWindowUsageAndForecast(
        row,
        {
          key: 'seven-day',
          providerWindowId: 'seven-day',
          windowMode: 'fixed',
          availability: 'active',
          usedPercent: 0.5,
          remainingPercent: 99.5,
          cycleStartMs: naturalStartMs,
          cycleEndMs: naturalEndMs,
          observedAtMs: naturalStartMs + 60_000,
          quotaProgressObservedAtMs: naturalStartMs + 60_000,
          currentCycle: {
            id: 3,
            activationId: 1,
            state: 'active',
            scheduledStartMs: naturalStartMs,
            scheduledEndMs: naturalEndMs,
            actualStartMs: naturalStartMs,
            actualEndMs: null,
            durationSeconds: 7 * 24 * 3600,
            boundaryAccuracy: 'exact',
            endReason: '',
            parentCycleId: 2,
            forecastEligible: true,
          },
          previousCycle: {
            id: 2,
            activationId: 1,
            state: 'closed',
            scheduledStartMs: prevScheduledStartMs,
            scheduledEndMs: naturalStartMs,
            actualStartMs: prevEarlyResetAtMs,
            actualEndMs: naturalStartMs,
            durationSeconds: 7 * 24 * 3600,
            boundaryAccuracy: 'exact',
            endReason: 'scheduled',
            parentCycleId: 1,
            forecastEligible: true,
          },
        },
        new Map([
          [
            accountWindowUsageRequestKey(row.selectionKey, 'seven-day', 'current'),
            makeUsageItem({
              row_key: row.selectionKey,
              window_key: 'seven-day',
              from_ms: naturalStartMs,
              to_ms: naturalStartMs + 60_000,
              total_requests: 1,
              total_tokens: 10_000,
              total_cost: 0.5,
              last_seen_ms: naturalStartMs + 30_000,
            }),
          ],
          [
            accountWindowUsageRequestKey(row.selectionKey, 'seven-day', 'previous'),
            makeUsageItem({
              row_key: row.selectionKey,
              window_key: 'seven-day',
              from_ms: prevEarlyResetAtMs,
              to_ms: naturalStartMs,
              total_requests: 90,
              total_tokens: 900_000,
              total_cost: 42,
              last_seen_ms: naturalStartMs - 1_000,
            }),
          ],
        ])
      );
      expect(result.forecast).toBeNull();
      expect(result.forecastCost).toBeNull();
      expect(result.forecastState).toBe('insufficient_evidence');
    });

    it('keeps Codex response_header delayed-rollover scheduled previous cycle eligible for fallback', () => {
      const row = makeAccountRow({
        key: 'codex.json\u0000codex-1',
        selectionKey: 'codex.json\u0000codex-1',
        fileName: 'codex.json',
        provider: 'codex',
        authIndex: 'codex-1',
        raw: { name: 'codex.json', type: 'codex', provider: 'codex' },
      });
      const prevScheduledStartMs = naturalStartMs - 5 * 3600 * 1000;
      const prevDelayedActualStartMs = prevScheduledStartMs + 2 * 3600 * 1000;
      const currentEndMs = naturalStartMs + 5 * 3600 * 1000;
      const result = resolveAccountQuotaWindowUsageAndForecast(
        row,
        {
          key: 'five-hour',
          providerWindowId: 'five-hour',
          windowMode: 'fixed',
          availability: 'active',
          usedPercent: 0,
          remainingPercent: 100,
          cycleStartMs: naturalStartMs,
          cycleEndMs: currentEndMs,
          observedAtMs: naturalStartMs + 60_000,
          quotaProgressObservedAtMs: naturalStartMs + 60_000,
          currentCycle: {
            id: 2,
            activationId: 1,
            state: 'active',
            scheduledStartMs: naturalStartMs,
            scheduledEndMs: currentEndMs,
            actualStartMs: naturalStartMs,
            actualEndMs: null,
            durationSeconds: 5 * 3600,
            boundaryAccuracy: 'derived',
            endReason: '',
            parentCycleId: 1,
            forecastEligible: true,
          },
          previousCycle: {
            id: 1,
            activationId: 1,
            state: 'closed',
            scheduledStartMs: prevScheduledStartMs,
            scheduledEndMs: naturalStartMs,
            actualStartMs: prevDelayedActualStartMs,
            actualEndMs: naturalStartMs,
            durationSeconds: 5 * 3600,
            boundaryAccuracy: 'derived',
            endReason: 'scheduled',
            parentCycleId: null,
            forecastEligible: true,
          },
        },
        new Map([
          [
            accountWindowUsageRequestKey(row.selectionKey, 'five-hour', 'current'),
            makeUsageItem({
              row_key: row.selectionKey,
              window_key: 'five-hour',
              from_ms: naturalStartMs,
              to_ms: naturalStartMs + 60_000,
              total_requests: 0,
              total_tokens: 0,
              total_cost: 0,
              last_seen_ms: null,
            }),
          ],
          [
            accountWindowUsageRequestKey(row.selectionKey, 'five-hour', 'previous'),
            makeUsageItem({
              row_key: row.selectionKey,
              window_key: 'five-hour',
              from_ms: prevDelayedActualStartMs,
              to_ms: naturalStartMs,
              total_requests: 80,
              total_tokens: 800_000,
              total_cost: 40,
              last_seen_ms: naturalStartMs - 1_000,
            }),
          ],
        ])
      );
      expect(result.forecast).toMatchObject({ basis: 'previous', cost: 40, tokens: 800_000 });
      expect(result.forecastState).toBe('ready');
    });
  });

  describe('Antigravity lifecycle generation and forecast degradation', () => {
    const makeAntigravityRow = () =>
      makeAccountRow({
        selectionKey: 'antigravity:ag.json',
        provider: 'antigravity',
        raw: { name: 'ag.json', type: 'antigravity', provider: 'antigravity' },
      });
    const naturalStartMs = Date.parse('2026-12-21T00:00:00Z');
    const naturalEndMs = naturalStartMs + 7 * 24 * 3600 * 1000;
    const resetDetectedAtMs = naturalStartMs + 4 * 24 * 3600 * 1000;

    it('requires confirmed currentCycle lifecycle evidence for Antigravity forecasts', () => {
      const row = makeAntigravityRow();
      const window: AccountQuotaWindowUsagePresentationInput = {
        key: 'gemini-models:gemini-models-weekly',
        providerWindowId: 'gemini-models:gemini-models-weekly',
        windowMode: 'fixed',
        usedPercent: 1.6,
        remainingPercent: 98.4,
        cycleStartMs: naturalStartMs,
        cycleEndMs: naturalEndMs,
        observedAtMs: resetDetectedAtMs,
        quotaProgressObservedAtMs: resetDetectedAtMs,
      };
      const usageByKey = new Map<string, MonitoringAccountWindowUsageItem>([
        [
          accountWindowUsageRequestKey(row.selectionKey, window.key, 'current'),
          makeUsageItem({
            row_key: row.selectionKey,
            window_key: window.key,
            from_ms: naturalStartMs,
            to_ms: resetDetectedAtMs,
            total_requests: 500,
            total_tokens: 2_800_000_000,
            total_cost: 983.28,
            last_seen_ms: resetDetectedAtMs - 1_000,
          }),
        ],
      ]);

      const result = resolveAccountQuotaWindowUsageAndForecast(row, window, usageByKey);
      expect(result.forecast).toBeNull();
      expect(result.forecastCost).toBeNull();
      expect(result.forecastState).toBe('insufficient_evidence');
      expect(result.hasTrustedCurrentActual).toBe(false);
    });

    it('stays recalibrating on Antigravity early_reset even when actualStartMs equals derived scheduledStartMs', () => {
      const row = makeAntigravityRow();
      const driftedStartMs = naturalStartMs + 2 * 60 * 1000;
      const driftedEndMs = naturalEndMs + 2 * 60 * 1000;
      const window: AccountQuotaWindowUsagePresentationInput = {
        key: 'gemini-models:gemini-models-weekly',
        providerWindowId: 'gemini-models:gemini-models-weekly',
        windowMode: 'fixed',
        availability: 'active',
        usedPercent: 1.6,
        remainingPercent: 98.4,
        cycleStartMs: driftedStartMs,
        cycleEndMs: driftedEndMs,
        observedAtMs: resetDetectedAtMs + 60_000,
        quotaProgressObservedAtMs: resetDetectedAtMs + 60_000,
        currentCycle: {
          id: 2,
          activationId: 1,
          state: 'active',
          scheduledStartMs: driftedStartMs,
          scheduledEndMs: driftedEndMs,
          actualStartMs: driftedStartMs,
          actualEndMs: null,
          durationSeconds: 7 * 24 * 3600,
          boundaryAccuracy: 'exact',
          endReason: '',
          parentCycleId: 1,
          forecastEligible: true,
        },
        previousCycle: {
          id: 1,
          activationId: 1,
          state: 'closed',
          scheduledStartMs: naturalStartMs,
          scheduledEndMs: naturalEndMs,
          actualStartMs: naturalStartMs,
          actualEndMs: resetDetectedAtMs,
          durationSeconds: 7 * 24 * 3600,
          boundaryAccuracy: 'exact',
          endReason: 'early_reset',
          parentCycleId: null,
          forecastEligible: false,
        },
      };
      const usageByKey = new Map<string, MonitoringAccountWindowUsageItem>([
        [
          accountWindowUsageRequestKey(row.selectionKey, window.key, 'current'),
          makeUsageItem({
            row_key: row.selectionKey,
            window_key: window.key,
            from_ms: driftedStartMs,
            to_ms: resetDetectedAtMs + 60_000,
            total_requests: 500,
            total_tokens: 2_800_000_000,
            total_cost: 983.28,
            last_seen_ms: resetDetectedAtMs,
          }),
        ],
      ]);

      const result = resolveAccountQuotaWindowUsageAndForecast(row, window, usageByKey);
      expect(result.forecast).toBeNull();
      expect(result.forecastCost).toBeNull();
      expect(result.forecastState).toBe('recalibrating');
    });

    it('suppresses Antigravity forecast when backend marks active cycle forecastEligible false for counter discontinuity', () => {
      const row = makeAntigravityRow();
      const window: AccountQuotaWindowUsagePresentationInput = {
        key: 'gemini-models:gemini-models-weekly',
        providerWindowId: 'gemini-models:gemini-models-weekly',
        windowMode: 'fixed',
        availability: 'active',
        usedPercent: 2,
        remainingPercent: 98,
        cycleStartMs: naturalStartMs,
        cycleEndMs: naturalEndMs,
        observedAtMs: resetDetectedAtMs,
        quotaProgressObservedAtMs: resetDetectedAtMs,
        currentCycle: {
          id: 1,
          activationId: 1,
          state: 'active',
          scheduledStartMs: naturalStartMs,
          scheduledEndMs: naturalEndMs,
          actualStartMs: naturalStartMs,
          actualEndMs: null,
          durationSeconds: 7 * 24 * 3600,
          boundaryAccuracy: 'exact',
          endReason: '',
          parentCycleId: null,
          forecastEligible: false,
        },
        previousCycle: null,
      };
      const usageByKey = new Map<string, MonitoringAccountWindowUsageItem>([
        [
          accountWindowUsageRequestKey(row.selectionKey, window.key, 'current'),
          makeUsageItem({
            row_key: row.selectionKey,
            window_key: window.key,
            from_ms: naturalStartMs,
            to_ms: resetDetectedAtMs,
            total_requests: 500,
            total_tokens: 2_800_000_000,
            total_cost: 983.28,
            last_seen_ms: resetDetectedAtMs - 1_000,
          }),
        ],
      ]);

      const result = resolveAccountQuotaWindowUsageAndForecast(row, window, usageByKey);
      expect(result.forecast).toBeNull();
      expect(result.forecastCost).toBeNull();
      expect(result.forecastState).toBe('insufficient_evidence');
    });

    it('rejects truncated Antigravity scheduled previous cycles while tolerating <=60s rollover jitter', () => {
      const row = makeAntigravityRow();
      const prevScheduledStartMs = naturalStartMs - 7 * 24 * 3600 * 1000;
      const buildWindow = (prevActualStartMs: number): AccountQuotaWindowUsagePresentationInput => ({
        key: 'gemini-models:gemini-models-weekly',
        providerWindowId: 'gemini-models:gemini-models-weekly',
        windowMode: 'fixed',
        availability: 'active',
        usedPercent: 0,
        remainingPercent: 100,
        cycleStartMs: naturalStartMs,
        cycleEndMs: naturalEndMs,
        observedAtMs: naturalStartMs + 60_000,
        quotaProgressObservedAtMs: naturalStartMs + 60_000,
        currentCycle: {
          id: 3,
          activationId: 1,
          state: 'active',
          scheduledStartMs: naturalStartMs,
          scheduledEndMs: naturalEndMs,
          actualStartMs: naturalStartMs,
          actualEndMs: null,
          durationSeconds: 7 * 24 * 3600,
          boundaryAccuracy: 'exact',
          endReason: '',
          parentCycleId: 2,
          forecastEligible: true,
        },
        previousCycle: {
          id: 2,
          activationId: 1,
          state: 'closed',
          scheduledStartMs: prevScheduledStartMs,
          scheduledEndMs: naturalStartMs,
          actualStartMs: prevActualStartMs,
          actualEndMs: naturalStartMs,
          durationSeconds: 7 * 24 * 3600,
          boundaryAccuracy: 'exact',
          endReason: 'scheduled',
          parentCycleId: 1,
          forecastEligible: true,
        },
      });
      const buildUsage = (prevFromMs: number) =>
        new Map<string, MonitoringAccountWindowUsageItem>([
          [
            accountWindowUsageRequestKey(row.selectionKey, 'gemini-models:gemini-models-weekly', 'current'),
            makeUsageItem({
              row_key: row.selectionKey,
              window_key: 'gemini-models:gemini-models-weekly',
              from_ms: naturalStartMs,
              to_ms: naturalStartMs + 60_000,
              total_requests: 0,
              total_tokens: 0,
              total_cost: 0,
              last_seen_ms: null,
            }),
          ],
          [
            accountWindowUsageRequestKey(row.selectionKey, 'gemini-models:gemini-models-weekly', 'previous'),
            makeUsageItem({
              row_key: row.selectionKey,
              window_key: 'gemini-models:gemini-models-weekly',
              from_ms: prevFromMs,
              to_ms: naturalStartMs,
              total_requests: 120,
              total_tokens: 1_200_000,
              total_cost: 120,
              last_seen_ms: naturalStartMs - 1_000,
            }),
          ],
        ]);

      // Truncated post-reset cycle (started 4 days late) must be rejected.
      const truncatedStartMs = prevScheduledStartMs + 4 * 24 * 3600 * 1000;
      const truncatedResult = resolveAccountQuotaWindowUsageAndForecast(
        row,
        buildWindow(truncatedStartMs),
        buildUsage(truncatedStartMs)
      );
      expect(truncatedResult.forecast).toBeNull();
      expect(truncatedResult.forecastState).toBe('insufficient_evidence');

      // Near-scheduled-rollover <= 60s jitter remains eligible.
      const jitteredStartMs = prevScheduledStartMs + 30_000;
      const jitteredResult = resolveAccountQuotaWindowUsageAndForecast(
        row,
        buildWindow(jitteredStartMs),
        buildUsage(jitteredStartMs)
      );
      expect(jitteredResult.forecast).toMatchObject({ basis: 'previous', cost: 120, tokens: 1_200_000 });
      expect(jitteredResult.forecastState).toBe('ready');
    });
  });
});
