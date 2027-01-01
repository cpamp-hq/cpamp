import { act } from 'react';
import { create, type ReactTestInstance, type ReactTestRenderer } from 'react-test-renderer';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import {
  monitoringAnalyticsApi,
  type AnalyticsRhythmResponse,
} from '@/services/api/usageService';
import type { UseUsageAnalyticsReturn } from '../hooks/useUsageAnalytics';
import { HeatmapTab } from './HeatmapTab';

vi.mock('react-i18next', () => ({
  initReactI18next: { type: '3rdParty', init: () => {} },
  useTranslation: () => ({
    t: (key: string, opts?: Record<string, unknown>) =>
      opts ? `${key}:${JSON.stringify(opts)}` : key,
    i18n: { language: 'zh-CN' },
  }),
}));

vi.mock('react-router-dom', () => ({
  useNavigate: () => vi.fn(),
}));

vi.mock('@/hooks/useRequestMonitoringAvailability', () => ({
  useRequestMonitoringAvailability: () => ({
    available: true,
    managerServiceAvailable: true,
    reason: null,
    serviceBase: 'http://127.0.0.1:18575',
  }),
}));

vi.mock('@/router/routeActivity', () => ({
  useIsRouteActive: () => true,
}));

vi.mock('@/stores', () => ({
  useAuthStore: (selector: (state: { apiBase: string; managementKey: string }) => unknown) =>
    selector({ apiBase: 'http://127.0.0.1:18575', managementKey: 'test-key' }),
  useThemeStore: (selector: (state: { resolvedTheme: 'light' | 'dark' }) => unknown) =>
    selector({ resolvedTheme: 'light' }),
}));


vi.mock('../charts/RhythmDateGridChart', () => ({
  RhythmDateGridChart: ({ metric }: { metric: string }) => (
    <div data-testid="mock-date-grid" data-metric={metric} />
  ),
  RhythmWeekdayExtendedChart: ({ metric }: { metric: string }) => (
    <div data-testid="mock-weekday-grid" data-metric={metric} />
  ),
}));

vi.mock('../charts/RhythmCoaxialChart', () => ({
  RhythmCoaxialChart: () => <div data-testid="mock-coaxial" />,
}));

const getText = (node: ReactTestInstance): string =>
  node.children
    .map((child) => {
      if (typeof child === 'string' || typeof child === 'number') return String(child);
      return getText(child);
    })
    .join('');

const makeUsage = (overrides: Partial<UseUsageAnalyticsReturn> = {}): UseUsageAnalyticsReturn => {
  const fromMs = Date.UTC(2026, 11, 21, 0, 0, 0);
  const toMs = Date.UTC(2026, 11, 28, 0, 0, 0);
  return {
    activeTab: 'rhythm',
    filters: {
      timeRange: '7d',
      customFrom: '',
      customTo: '',
      granularity: 'auto',
      model: 'all',
      provider: 'all',
      apiKeyHash: '',
      apiKeyHashes: [],
      apiKeyId: '',
      apiKeyKeyword: '',
      credential: 'all',
      authFile: 'all',
      clientCategory: 'all',
      status: 'all',
      searchQuery: '',
      minLatencyMs: '',
      cacheStatus: 'all',
    },
    debouncedSearchQuery: '',
    bounds: { fromMs, toMs },
    resolvedGranularity: 'hour',
    cube: {
      window: { from_ms: fromMs, to_ms: toMs, granularity: 'hour', timezone: 'UTC' },
      dims: { models: ['gpt-5.2'], providers: ['openai'] },
      rows: [],
      pricing: { unavailable: false, partial: false, priced_calls: 0, total_calls: 0 },
    },
    filteredCubeRows: [],
    rhythmCubeLoaded: true,
    rhythmCubeLoading: false,
    rhythmCubeError: '',
    rhythmCoaxialBuckets: [
      {
        bucketMs: fromMs,
        bucketStartMs: fromMs,
        bucketEndMs: fromMs + 3_600_000,
        label: '12-21 00:00',
        dateKey: '2026-12-21',
        shortDate: '12-21',
        weekday: 1,
        hour: 0,
        tzOffset: 'UTC',
        isDstDuplicate: false,
        status: 'active',
        healthBand: 'healthy',
        calls: 10,
        successCalls: 10,
        failedCalls: 0,
        failureRate: 0,
        totalTokens: 5000,
        inputTokens: 3000,
        outputTokens: 2000,
        cacheReadTokens: 0,
        costUsd: 0.5,
        costUsdRaw: 0.5,
        pricedCalls: 10,
        costPerCall: 0.05,
        cacheHitRate: 0,
        avgLatencyMs: 200,
        latencySamples: 10,
        avgTtftMs: 100,
        ttftSamples: 10,
        avgTps: 40,
        streamCalls: 10,
      },
    ],
    rhythmDateGrid: {
      mode: 'dateHour',
      granularity: 'hour',
      granularityCoarsened: false,
      dates: ['2026-12-21'],
      dateLabels: ['12-21'],
      hours: ['00:00'],
      hasDstDuplicate: false,
      cells: [],
      dailyCells: [],
      weekCount: 1,
      truncatedDaysCount: 0,
    },
    rhythmWeekdayExtended: [],
    heatmap: [],
    heatmapLoaded: true,
    heatmapDataStale: false,
    heatmapMetric: 'requestCount',
    heatmapScaleMode: 'global',
    heatmapHighlights: { requestPeaks: [], costPeaks: [], failureRisks: [] },
    heatmapFirstStoredMs: Date.UTC(2025, 0, 1, 0, 0, 0),
    heatmapRangeContext: null,
    selectedHeatmapCell: null,
    selectedHeatmapDateKey: null,
    heatmapDateCoverage: null,
    heatmapDateError: '',
    heatmapDateLoading: false,
    heatmapDateLoaded: false,
    heatmapDateOptions: [],
    heatmapDetail: null,
    heatmapDetailPricingUnavailable: false,
    summary: null,
    loading: false,
    error: '',
    isTransitioning: false,
    anatomyScope: 'all',
    credentialDisplayContext: {
      credentialNames: {},
      authFileLabels: {},
      authFileToAccount: {},
      accountToAuthFiles: {},
    },
    setFilters: vi.fn(),
    setHeatmapMetric: vi.fn(),
    setHeatmapScaleMode: vi.fn(),
    selectHeatmapCell: vi.fn(),
    selectHeatmapDate: vi.fn(),
    refresh: vi.fn(),
    ...overrides,
  } as unknown as UseUsageAnalyticsReturn;
};

describe('HeatmapTab (UA-07 current window, activeSessions & transitions)', () => {
  let renderer: ReactTestRenderer | null = null;
  let rhythmSpy: ReturnType<typeof vi.spyOn>;

  beforeEach(() => {
    vi.useFakeTimers({ toFake: ['Date'] });
    vi.setSystemTime(new Date('2026-12-28T12:00:00Z'));
    rhythmSpy = vi.spyOn(monitoringAnalyticsApi, 'getAnalyticsRhythm');
  });

  afterEach(() => {
    if (renderer) {
      act(() => {
        renderer?.unmount();
      });
      renderer = null;
    }
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  it('does not fetch active_sessions on initial render and keeps controls scoped to current window', async () => {
    const usage = makeUsage();
    await act(async () => {
      renderer = create(<HeatmapTab usage={usage} pricingUnavailable={false} />);
    });
    expect(rhythmSpy).not.toHaveBeenCalled();
    expect(renderer!.root.findAllByProps({ 'data-testid': 'rhythm-year-selector' })).toHaveLength(0);
    expect(renderer!.root.findAllByProps({ 'data-testid': 'rhythm-scale-selector' })).toHaveLength(1);
  });

  it('blocks active_sessions requests while API-key resolution is pending (sessionsCanFetch=false)', async () => {
    const usage = makeUsage({ sessionsCanFetch: false } as Partial<UseUsageAnalyticsReturn>);
    await act(async () => {
      renderer = create(<HeatmapTab usage={usage} pricingUnavailable={false} />);
    });
    const moreTrigger = renderer!.root.findByProps({ 'data-testid': 'rhythm-more-metrics-trigger' });
    await act(async () => {
      moreTrigger.props.onClick();
    });
    const activeSessionsOpt = renderer!.root
      .findAllByProps({ role: 'option' })
      .find((opt) => getText(opt).includes('usage_analytics.rhythm_metric_activeSessions'));
    await act(async () => {
      activeSessionsOpt!.props.onClick();
    });
    expect(rhythmSpy).not.toHaveBeenCalled();
  });
  it('fetches active_sessions on demand when selected from more metrics menu', async () => {
    const usage = makeUsage();
    rhythmSpy.mockResolvedValueOnce({
      mode: 'active_sessions',
      generated_at_ms: Date.UTC(2026, 11, 28, 12, 0, 0),
      window: {
        from_ms: usage.bounds!.fromMs,
        to_ms: usage.bounds!.toMs,
        granularity: 'hour',
        timezone: 'UTC',
      },
      session_buckets: [{ bucket_ms: usage.bounds!.fromMs, active_sessions: 3, attributed_requests: 10 }],
      session_coverage: {
        retained_requests: 10,
        attributed_requests: 10,
        unattributed_requests: 0,
        is_truncated_by_retention: false,
      },
    });

    await act(async () => {
      renderer = create(<HeatmapTab usage={usage} pricingUnavailable={false} />);
    });

    const moreTrigger = renderer!.root.findByProps({ 'data-testid': 'rhythm-more-metrics-trigger' });
    await act(async () => {
      moreTrigger.props.onClick();
    });
    const activeSessionsOpt = renderer!.root
      .findAllByProps({ role: 'option' })
      .find((opt) => getText(opt).includes('usage_analytics.rhythm_metric_activeSessions'));
    expect(activeSessionsOpt).toBeDefined();

    await act(async () => {
      activeSessionsOpt!.props.onClick();
    });

    expect(rhythmSpy).toHaveBeenCalledTimes(1);
    expect(rhythmSpy.mock.calls[0][2]).toMatchObject({
      mode: 'active_sessions',
      granularity: 'hour',
      timezone: 'UTC',
    });
  });

  it('evicts cached active_sessions data on 403 and when sessionsCanFetch drops', async () => {
    const usage = makeUsage();
    const sessionsPayload: AnalyticsRhythmResponse = {
      mode: 'active_sessions',
      generated_at_ms: Date.UTC(2026, 11, 28, 12, 0, 0),
      window: {
        from_ms: usage.bounds!.fromMs,
        to_ms: usage.bounds!.toMs,
        granularity: 'hour',
        timezone: 'UTC',
      },
      session_buckets: [{ bucket_ms: usage.bounds!.fromMs, active_sessions: 3, attributed_requests: 10 }],
      session_coverage: {
        retained_requests: 10,
        attributed_requests: 10,
        unattributed_requests: 0,
        is_truncated_by_retention: false,
      },
    };
    const authErr = Object.assign(new Error('forbidden'), { status: 403 });
    rhythmSpy
      .mockResolvedValueOnce(sessionsPayload)
      .mockRejectedValueOnce(authErr)
      .mockResolvedValueOnce(sessionsPayload);

    await act(async () => {
      renderer = create(<HeatmapTab usage={usage} pricingUnavailable={false} />);
    });
    const moreTrigger = renderer!.root.findByProps({ 'data-testid': 'rhythm-more-metrics-trigger' });
    await act(async () => { moreTrigger.props.onClick(); });
    const activeSessionsOpt = renderer!.root
      .findAllByProps({ role: 'option' })
      .find((opt) => getText(opt).includes('usage_analytics.rhythm_metric_activeSessions'));
    await act(async () => { activeSessionsOpt!.props.onClick(); });
    expect(rhythmSpy).toHaveBeenCalledTimes(1);

    // Refresh triggers 403 -> evicts cache.
    await act(async () => {
      renderer!.update(
        <HeatmapTab usage={{ ...usage, sessionsRefreshNonce: 1 }} pricingUnavailable={false} />
      );
    });
    expect(rhythmSpy).toHaveBeenCalledTimes(2);

    // Temporary loss of sessionsCanFetch (true -> false -> true) must re-fetch cleanly.
    await act(async () => {
      renderer!.update(
        <HeatmapTab usage={{ ...usage, sessionsRefreshNonce: 1, sessionsCanFetch: false }} pricingUnavailable={false} />
      );
    });
    await act(async () => {
      renderer!.update(
        <HeatmapTab usage={{ ...usage, sessionsRefreshNonce: 1, sessionsCanFetch: true }} pricingUnavailable={false} />
      );
    });
    expect(rhythmSpy).toHaveBeenCalledTimes(3);
  });
  it('uses matched-height skeletons during current-window cross-scope transitions without flashing stale heatmap data', async () => {
    const staleUsage = makeUsage({
      rhythmCubeLoaded: false,
      rhythmCubeLoading: true,
      rhythmCoaxialBuckets: [],
      rhythmDateGrid: undefined,
      rhythmWeekdayExtended: [],
      heatmapLoaded: true,
      heatmapDataStale: true,
      loading: true,
      isTransitioning: true,
      heatmap: [
        {
          weekday: 1,
          hour: 9,
          requestCount: 99,
          successCount: 99,
          failureCount: 0,
          totalTokens: 9900,
          estimatedCost: 1.25,
          failureRate: 0,
        },
      ],
      heatmapHighlights: {
        requestPeaks: [
          {
            id: 'requestCount-1-9',
            metric: 'requestCount',
            value: 99,
            point: {
              weekday: 1,
              hour: 9,
              requestCount: 99,
              successCount: 99,
              failureCount: 0,
              totalTokens: 9900,
              estimatedCost: 1.25,
              failureRate: 0,
            },
          },
        ],
        costPeaks: [],
        failureRisks: [],
      },
      summary: {
        requestCount: 99,
        failureCount: 0,
        successRate: 1,
        totalTokens: 9900,
        inputTokens: 6000,
        outputTokens: 3900,
        cachedTokens: 0,
        cacheReadTokens: 0,
        cacheCreationTokens: 0,
        estimatedCost: 1.25,
        averageCostPerCall: 1.25 / 99,
        averageLatencyMs: 200,
        p95LatencyMs: 300,
        p95TtftMs: 100,
        rpm30m: 0,
        tpm30m: 0,
      },
    });

    await act(async () => {
      renderer = create(<HeatmapTab usage={staleUsage} pricingUnavailable={false} />);
    });

    const root = renderer!.root;
    const byId = (id: string) => root.findByProps({ 'data-testid': id });
    expect(byId('rhythm-summary-strip').props['aria-busy']).toBe(true);
    expect(byId('rhythm-summary-strip').findAllByProps({ 'data-metric-summary-value': true })).toHaveLength(0);
    expect(getText(byId('rhythm-summary-strip'))).not.toContain('99');
    expect(byId('rhythm-highlights-panel').props['aria-busy']).toBe(true);
    expect(getText(byId('rhythm-highlights-panel'))).not.toContain('usage_analytics.heatmap_peak_requests');
    expect(byId('rhythm-weekday-skeleton')).toBeDefined();
    expect(byId('rhythm-coaxial-skeleton')).toBeDefined();
    expect(root.findAllByProps({ 'data-testid': 'mock-weekday-grid' })).toHaveLength(0);
    expect(root.findAllByProps({ 'data-testid': 'mock-coaxial' })).toHaveLength(0);

    // When the legacy heatmap settles first while cube is slow/pending, KPIs, weekday
    // heatmap, and highlights publish immediately instead of blocking on cube; only the
    // cube-only coaxial chart remains in its local skeleton.
    await act(async () => {
      renderer!.update(
        <HeatmapTab
          usage={{ ...staleUsage, heatmapDataStale: false, loading: false, isTransitioning: false }}
          pricingUnavailable={false}
        />
      );
    });
    expect(byId('rhythm-summary-strip').props['aria-busy']).toBeUndefined();
    expect(byId('rhythm-highlights-panel').props['aria-busy']).toBeUndefined();
    expect(byId('mock-weekday-grid')).toBeDefined();
    expect(byId('rhythm-coaxial-skeleton')).toBeDefined();

    // When an empty day-granularity cube settles before the legacy heatmap, the weekday
    // matrix and highlights stay in skeleton instead of flashing empty grids or 3 legacy groups.
    await act(async () => {
      renderer!.update(
        <HeatmapTab
          usage={{ ...staleUsage, rhythmCubeLoaded: true, rhythmCubeLoading: false }}
          pricingUnavailable={false}
          windowViewMode="weekdayHour"
        />
      );
    });
    expect(byId('rhythm-highlights-panel').props['aria-busy']).toBe(true);
    expect(byId('rhythm-weekday-skeleton')).toBeDefined();
    expect(root.findAllByProps({ 'data-testid': 'mock-weekday-grid' })).toHaveLength(0);

    await act(async () => {
      renderer!.update(<HeatmapTab usage={makeUsage()} pricingUnavailable={false} />);
    });
    expect(byId('rhythm-summary-strip').props['aria-busy']).toBeUndefined();
    expect(byId('rhythm-highlights-panel').props['aria-busy']).toBeUndefined();
    expect(byId('mock-weekday-grid')).toBeDefined();
    expect(byId('mock-coaxial')).toBeDefined();
  });
});
