import { act } from 'react';
import { create, type ReactTestInstance, type ReactTestRenderer } from 'react-test-renderer';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { EChartsView } from '@/components/charts/EChartsView';
import type { AnalyticsTelemetryResponse } from '@/services/api/usageService';
import { buildSourceInfoMap } from '@/utils/sourceResolver';
import type { UseUsageAnalyticsReturn } from '../hooks/useUsageAnalytics';
import { USAGE_ANALYTICS_DEFAULT_FILTERS } from '../model/filters';
import { PerformanceTab } from './PerformanceTab';
import { MoversPanel } from './MoversPanel';

const { mockNavigate } = vi.hoisted(() => ({
  mockNavigate: vi.fn(),
}));

vi.mock('react-router-dom', () => ({
  useNavigate: () => mockNavigate,
}));

vi.mock('react-i18next', () => ({
  initReactI18next: { type: '3rdParty', init: () => {} },
  useTranslation: () => ({
    i18n: { language: 'en' },
    t: (key: string, options?: Record<string, unknown>) => {
      if (!options) return key;
      return `${key} ${Object.entries(options)
        .map(([name, rep]) => `${name}=${String(rep)}`)
        .join(' ')}`;
    },
  }),
}));

vi.mock('@/components/charts/EChartsView', () => ({
  EChartsView: (props: Record<string, unknown>) => <div data-testid="mock-echarts" {...props} />,
}));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const BASE_MS = Date.UTC(2026, 6, 1, 10, 0, 0);
const HOUR_MS = 60 * 60 * 1000;

const getText = (node: ReactTestInstance): string =>
  node.children
    .map((child) => {
      if (typeof child === 'string' || typeof child === 'number') return String(child);
      return getText(child);
    })
    .join('');

const createTelemetryResponse = (
  overrides: Partial<AnalyticsTelemetryResponse> = {}
): AnalyticsTelemetryResponse => ({
  generated_at_ms: BASE_MS + 2 * HOUR_MS,
  tps_mode: 'exclude_ttft',
  dimension: 'model',
  window: {
    from_ms: BASE_MS,
    to_ms: BASE_MS + 2 * HOUR_MS,
    timezone: 'UTC',
    requested_granularity: 'hour',
    granularity: 'hour',
    coarsened: false,
  },
  coverage: {
    fact_requests: 500,
    retained_requests: 320,
    retention_start_ms: BASE_MS - 24 * HOUR_MS,
    is_truncated_by_retention: true,
    missing_response_model_calls: 14,
  },
  summary: {
    total_calls: 100,
    failed_calls: 8,
    success_rate: 92.5,
    latency: { samples: 100, sampled: true, min: 210, avg: 610, max: 1850, p50: 420, p95: 1350 },
    ttft: { samples: 85, sampled: false, min: 70, avg: 180, max: 520, p50: 145, p95: 380 },
    tps: { samples: 80, sampled: false, min: 24.0, avg: 48.2, max: 85.5, p50: 46.4, p95: 72.1 },
  },
  buckets: [
    {
      bucket_ms: BASE_MS,
      calls: 60,
      failed_calls: 5,
      latency_min_ms: 210,
      latency_avg_ms: 580,
      latency_max_ms: 1600,
      latency_p50_ms: 400,
      latency_p95_ms: 1200,
      ttft_min_ms: 70,
      ttft_avg_ms: 175,
      ttft_max_ms: 490,
      ttft_p50_ms: 140,
      ttft_p95_ms: 340,
      tps_min: 24.0,
      tps_avg: 48.0,
      tps_max: 84.0,
      tps_p50: 45.0,
      tps_p95: 70.0,
      rate_limit_429: 2,
      upstream_5xx: 1,
      stream_truncated: 1,
      force_cooldown: 1,
      client_canceled_499: 1,
      other_failed: 0,
    },
    {
      bucket_ms: BASE_MS + HOUR_MS,
      calls: 40,
      failed_calls: 3,
      latency_min_ms: null,
      latency_avg_ms: null,
      latency_max_ms: null,
      latency_p50_ms: null,
      latency_p95_ms: null,
      ttft_min_ms: null,
      ttft_avg_ms: null,
      ttft_max_ms: null,
      ttft_p50_ms: null,
      ttft_p95_ms: null,
      tps_min: null,
      tps_avg: null,
      tps_max: null,
      tps_p50: null,
      tps_p95: null,
      rate_limit_429: 0,
      upstream_5xx: 2,
      stream_truncated: 0,
      force_cooldown: 0,
      client_canceled_499: 0,
      other_failed: 1,
    },
  ],
  by_dimension: [
    {
      key: 'gpt-4o',
      calls: 70,
      failed_calls: 4,
      success_rate: 94.3,
      latency: { samples: 70, sampled: false, min: 190, avg: 380, max: 1120, p50: 360, p95: 900 },
      ttft: { samples: 65, sampled: false, min: 65, avg: 140, max: 350, p50: 130, p95: 290 },
      tps: { samples: 0, sampled: false, min: null, avg: null, max: null, p50: null, p95: null },
    },
  ],
  model_provider_matrix: [
    {
      key: 'gpt-4o',
      secondary_key: 'codex',
      calls: 70,
      failed_calls: 4,
      success_rate: 94.3,
      latency: { samples: 70, sampled: false, min: 190, avg: 380, max: 1120, p50: 360, p95: 900 },
      ttft: { samples: 65, sampled: false, min: 65, avg: 140, max: 350, p50: 130, p95: 290 },
      tps: { samples: 60, sampled: false, min: 28.0, avg: 50.0, max: 82.0, p50: 48.0, p95: 75.0 },
    },
    {
      key: 'claude-3-7',
      secondary_key: 'anthropic',
      calls: 30,
      failed_calls: 4,
      success_rate: 86.7,
      latency: { samples: 0, sampled: false, min: null, avg: null, max: null, p50: null, p95: null },
      ttft: { samples: 0, sampled: false, min: null, avg: null, max: null, p50: null, p95: null },
      tps: { samples: 0, sampled: false, min: null, avg: null, max: null, p50: null, p95: null },
    },
  ],
  scatter: [
    {
      timestamp_ms: BASE_MS + 1000,
      ttft_ms: 120,
      latency_ms: 480,
      tps: 52.3,
      model: 'gpt-4o<script>xss</script>',
      provider: 'codex&co',
      failed: false,
    },
    {
      timestamp_ms: BASE_MS + 2000,
      ttft_ms: 350,
      latency_ms: 1400,
      tps: null,
      model: 'claude-3-7',
      provider: 'anthropic',
      failed: true,
    },
  ],
  movers: {
    baseline_mode: 'robust',
    risers: [
      {
        key: 'gpt-4o',
        dimension: 'model',
        current_calls: 70,
        previous_calls: 25,
        baseline_calls: 20,
        delta_calls: 50,
        delta_pct: 250,
        z_score: 3.4,
        direction: 'riser',
        kind: 'normal',
      },
      {
        key: 'o3-mini',
        dimension: 'model',
        current_calls: 15,
        previous_calls: 0,
        baseline_calls: 0,
        delta_calls: 15,
        delta_pct: null,
        z_score: 2.1,
        direction: 'riser',
        kind: 'new',
      },
    ],
    fallers: [
      {
        key: 'legacy-model',
        dimension: 'model',
        current_calls: 0,
        previous_calls: 30,
        baseline_calls: 30,
        delta_calls: -30,
        delta_pct: -100,
        z_score: -3.8,
        direction: 'faller',
        kind: 'silent',
      },
    ],
  },
  failure_groups: [
    {
      model: 'gpt-4o',
      provider: 'codex',
      credential: 'auth-idx-1',
      calls: 5,
      share_pct: 62.5,
      latest_timestamp_ms: BASE_MS + HOUR_MS,
      status_code_counts: { '429': 5 },
      fail_code_counts: { rate_limited: 5 },
      sample_summary: 'Upstream quota exhausted',
    },
    {
      model: 'claude-3-7',
      provider: 'anthropic',
      credential: '-',
      calls: 3,
      share_pct: 37.5,
      latest_timestamp_ms: BASE_MS + HOUR_MS,
      status_code_counts: { '502': 2, '504': 1 },
      fail_code_counts: { bad_gateway: 2, timeout: 1 },
      sample_summary: 'Gateway timeout',
    },
  ],
  substitution_pairs: [
    {
      requested_model: 'gpt-4o-latest',
      response_model: 'gpt-4o-2025-11',
      resolved_model: 'gpt-4o-2025-11',
      calls: 42,
      share_pct: 60.0,
      matches_resolved: true,
    },
    {
      requested_model: 'sonnet-fast',
      response_model: 'haiku-fallback',
      resolved_model: 'sonnet-4',
      calls: 8,
      share_pct: 11.4,
      matches_resolved: false,
    },
  ],
  ...overrides,
});

const createMockUsage = (
  telemetry: AnalyticsTelemetryResponse | null,
  overrides: Partial<UseUsageAnalyticsReturn> = {}
): UseUsageAnalyticsReturn => {
  const base = {
    activeTab: 'performance' as const,
    setActiveTab: vi.fn(),
    focusHint: null,
    clearFocusHint: vi.fn(),
    filters: { ...USAGE_ANALYTICS_DEFAULT_FILTERS },
    setFilters: vi.fn(),
    resetFilters: vi.fn(),
    clearFilter: vi.fn(),
    toggleFilterDimension: vi.fn(),
    metric: 'cost' as const,
    effectiveMetric: 'cost' as const,
    setMetric: vi.fn(),
    groupBy: 'total' as const,
    setGroupBy: vi.fn(),
    compare: false,
    setCompare: vi.fn(),
    anatomyScope: 'all' as const,
    setAnatomyScope: vi.fn(),
    keyComparisonView: 'table' as const,
    setKeyComparisonView: vi.fn(),
    heatmapMetric: 'requestCount' as const,
    setHeatmapMetric: vi.fn(),
    heatmapScaleMode: 'absolute' as const,
    setHeatmapScaleMode: vi.fn(),
    advancedOpen: false,
    setAdvancedOpen: vi.fn(),
    tpsMode: 'exclude_ttft' as const,
    setTpsMode: vi.fn(),
    perfDimension: 'model' as const,
    setPerfDimension: vi.fn(),
    perfView: 'tps' as const,
    setPerfView: vi.fn(),
    perfCompareSeries: null,
    togglePerfCompareSeries: vi.fn(),
    clearPerfCompareSeries: vi.fn(),
    bounds: { fromMs: BASE_MS, toMs: BASE_MS + 2 * HOUR_MS },
    resolvedGranularity: 'hour' as const,
    browserTimeZone: 'UTC',
    cubeLoading: false,
    loading: false,
    clientsLoading: false,
    telemetryLoading: false,
    error: '',
    clientsError: '',
    telemetryError: '',
    enabled: true,
    unavailableReason: '',
    lastRefreshedAt: null,
    refresh: vi.fn(),
    apiKeyDisplayMap: new Map(),
    credentialDisplayContext: {
      authMetaMap: new Map([
        [
          'auth-idx-1',
          {
            authIndex: 'auth-idx-1',
            label: 'Codex Primary',
            provider: 'codex',
            account: 'acct-1',
            status: 'active',
            disabled: false,
            unavailable: false,
            runtimeOnly: false,
            planType: 'pro',
            updatedAt: '2026-07-01T00:00:00Z',
          },
        ],
      ]),
      authFileMap: new Map([
        ['auth-idx-1', { name: 'codex-primary.json', type: 'codex' }],
      ]),
      sourceInfoMap: buildSourceInfoMap({}),
      channelByAuthIndex: new Map(),
    },
    authFiles: ['codex-primary.json'],
    coverage: null,
    pricingUnavailable: false,
    comparisonPricingUnavailable: false,
    isCubeFiltered: false,
    isCubeDimensionFiltered: false,
    cube: null,
    cubeSource: 'cube' as const,
    cubeCoarsened: false,
    cubeResolvedGranularity: 'hour' as const,
    cubeFirstStoredMs: null,
    filteredCubeRows: [],
    headlineMetrics: {
      calls: 100,
      failedCalls: 8,
      successRate: 0.925,
      totalTokens: 0,
      totalCostUsd: 0,
      pricedCalls: 0,
      pricedRatio: 0,
      avgLatencyMs: 610,
      avgTtftMs: 180,
      streamTps: 46.4,
      tpsSamples: 80,
      streamCalls: 80,
      pricingUnavailable: false,
      partialPricing: false,
      historicalBandingPartial: false,
      deltas: { calls: null, tokens: null, cost: null, latency: null },
      baselineMode: 'unavailable' as const,
      baselineCalls: null,
      baselineTokens: null,
      baselineCostUsd: null,
      baselineLatencyMs: null,
    },
    tokenAnatomy: {
      uncachedInput: 0,
      cacheRead: 0,
      cacheWrite: 0,
      regularOutput: 0,
      reasoningOutput: 0,
      totalWithCache: 0,
      netTokens: 0,
      cacheHitRate: 0,
      reasoningShare: 0,
      segments: [],
    },
    trendSeries: {
      buckets: [],
      bucketLabels: [],
      granularity: 'hour' as const,
      metric: 'cost' as const,
      groupBy: 'total' as const,
      series: [],
      comparisonValues: null,
    },
    latencyTrendSeries: {
      buckets: [],
      bucketLabels: [],
      granularity: 'hour' as const,
      metric: 'latency' as const,
      groupBy: 'total' as const,
      series: [],
      comparisonValues: null,
    },
    rankings: { hasPricedCalls: false, models: [], providers: [], apiKeys: [], credentials: [] },
    keyModelComposition: { keys: [], models: [], cells: {}, series: [] },
    sankeyFlow: { nodes: [], links: [], totalValue: 0, flowMetric: 'calls' as const },
    facetOptions: { models: [], providers: [], apiKeys: [], credentials: [] },
    clientsData: null,
    telemetryData: telemetry,
    cubeDataStale: false,
    telemetryDataStale: false,
    heatmapDataStale: false,
    activeDataStale: false,
    analyticsSecurityScopeKey: 'scope:default',
    summary: {
      requestCount: 100,
      totalTokens: 0,
      inputTokens: 0,
      outputTokens: 0,
      cachedTokens: 0,
      cacheReadTokens: 0,
      cacheCreationTokens: 0,
      estimatedCost: 0,
      averageCostPerCall: 0,
      successRate: 0.925,
      failureCount: 8,
      averageLatencyMs: 610,
      p95LatencyMs: 1350,
      p95TtftMs: 380,
      rpm30m: 0,
      tpm30m: 0,
    },
    heatmap: [],
    heatmapFirstStoredMs: null,
    heatmapRangeContext: null,
    heatmapDateOptions: [],
    selectedHeatmapDateKey: 'all',
    selectHeatmapDate: vi.fn(),
    heatmapDateLoading: false,
    heatmapLoaded: true,
    heatmapDateLoaded: true,
    heatmapDateError: '',
    heatmapDateCoverage: null,
    heatmapDetailPricingUnavailable: false,
    selectedHeatmapCell: null,
    selectHeatmapCell: vi.fn(),
    heatmapDetail: null,
    ...overrides,
  };
  return base as unknown as UseUsageAnalyticsReturn;
};

describe('PerformanceTab phase-3 telemetry workspace', () => {
  beforeEach(() => {
    mockNavigate.mockClear();
  });

  it('renders retention/sampling banner without duplicate missing-model notice, avg+min/max KPI cards, and removes floating dimension bar', () => {
    const telemetry = createTelemetryResponse({
      summary: {
        total_calls: 100,
        failed_calls: 8,
        success_rate: 92.5,
        latency: { samples: 100, sampled: true, min: 210, avg: 610, max: 1850, p50: 420, p95: 1350 },
        ttft: { samples: 85, sampled: false, min: 70, avg: 180, max: 520, p50: 145, p95: 380 },
        tps: { samples: 0, sampled: false, min: null, avg: null, max: null, p50: null, p95: null },
      },
    });
    const usage = createMockUsage(telemetry);
    let renderer!: ReactTestRenderer;
    act(() => {
      renderer = create(<PerformanceTab usage={usage} />);
    });

    const banner = renderer.root.findByProps({ 'data-testid': 'telemetry-coverage-banner' });
    expect(getText(banner)).not.toContain('usage_analytics.telemetry_sampled_badge');
    expect(getText(banner)).toContain('320');
    expect(getText(banner)).toContain('500');
    expect(getText(banner)).not.toContain('telemetry_missing_response_model_notice');
    // Bounded-reservoir sampling note lives quietly inside the sampled KPI tile tooltip rather than a top yellow pill
    const latencyTile = renderer.root.findByProps({ 'data-testid': 'telemetry-summary-latency' });
    expect(latencyTile.props.title).toContain('usage_analytics.telemetry_sampled_tooltip_note');
    // Floating dimension bar removed; MatrixPanel hosts 4-way switcher
    expect(renderer.root.findAllByProps({ 'data-testid': 'telemetry-dimension-bar' })).toHaveLength(0);
    const chartPanel = renderer.root.findByProps({ 'data-testid': 'performance-telemetry-chart-panel' });
    expect(chartPanel.findAllByProps({ id: 'perf-dimension-model' })).toHaveLength(0);
    const matrixPanel = renderer.root.findByProps({ 'data-testid': 'model-provider-matrix-panel' });
    const matrixGroup = matrixPanel.findByProps({ role: 'group' });
    expect(matrixGroup.findAllByType('button').map((b) => getText(b))).toEqual([
      'usage_analytics.telemetry_matrix_tab_cross_provider',
      'usage_analytics.telemetry_matrix_tab_model',
      'usage_analytics.telemetry_matrix_tab_provider',
      'usage_analytics.telemetry_matrix_tab_credential',
    ]);

    const kpiGrid = renderer.root.findByProps({ 'data-testid': 'telemetry-kpi-grid' });
    const kpiText = getText(kpiGrid);
    expect(kpiText).toContain('usage_analytics.telemetry_strip_tps_title');
    expect(kpiText).toContain('usage_analytics.telemetry_strip_ttft_title');
    expect(kpiText).toContain('usage_analytics.telemetry_strip_latency_title');
    expect(kpiText).toContain('usage_analytics.telemetry_series_avg');
    expect(kpiText).not.toContain('usage_analytics.col_success_rate');
    expect(kpiText).toContain('180ms');
    expect(kpiText).toContain('70ms');
    expect(kpiText).toContain('520ms');
    expect(kpiText).toContain('610ms');
    expect(kpiText).toContain('210ms');
    expect(kpiText).toContain('1.85s');
    expect(kpiText).toContain('—');
    expect(kpiText).not.toContain('0.0 tok/s');
    // Distribution gauge markers position accurately along [min, max]
    const ttftMarker = renderer.root.findByProps({ 'data-testid': 'telemetry-gauge-marker-ttft' });
    expect(ttftMarker.props.style.left).toBe('24.4%');
    // In timeline mode all metrics are visible simultaneously so summary cells stay calm (no click handler)
    expect(
      renderer.root.findByProps({ 'data-testid': 'telemetry-summary-ttft' }).props.onClick
    ).toBeUndefined();
    // Legacy stats without min/max gracefully fall back to inline sample count
    act(() => {
      renderer.update(
        <PerformanceTab
          usage={createMockUsage(
            createTelemetryResponse({
              coverage: {
                fact_requests: 100,
                retained_requests: 100,
                retention_start_ms: null,
                is_truncated_by_retention: false,
                missing_response_model_calls: 14,
              },
              summary: {
                total_calls: 100,
                failed_calls: 2,
                success_rate: 98.0,
                latency: { samples: 100, sampled: false, avg: 400, p50: 350, p95: 900 },
                ttft: { samples: 100, sampled: false, avg: 120, p50: 110, p95: 250 },
                tps: { samples: 100, sampled: false, avg: 50, p50: 48, p95: 70 },
              },
            }),
            { isTransitioning: true }
          )}
        />
      );
    });
    expect(renderer.root.findAllByProps({ 'data-testid': 'telemetry-coverage-banner' })).toHaveLength(0);
    expect(renderer.root.findByProps({ 'data-testid': 'performance-tab' }).props['aria-busy']).toBe(true);
    expect(renderer.root.findByProps({ 'data-testid': 'telemetry-transitioning-hint' })).toBeDefined();
    expect(getText(renderer.root.findByProps({ 'data-testid': 'telemetry-kpi-grid' }))).toContain(
      'usage_analytics.telemetry_samples_inline count=100'
    );
  });

  it('renders dual-track synchronized timeline with TTFT+generation stack, peak markers, TPS curve, anomaly summary, and scatter P99/all/log scales + XSS escaping', () => {
    const outlierScatter = [
      ...Array.from({ length: 99 }, (_, i) => ({
        timestamp_ms: BASE_MS + i * 1000,
        ttft_ms: i === 0 ? 120 : i === 1 ? 0 : 100 + (i % 5) * 20,
        latency_ms: i === 0 ? 480 : 400 + (i % 5) * 80,
        tps: 52.3,
        model: i === 0 ? 'gpt-4o<script>xss</script>' : 'gpt-4o',
        provider: i === 0 ? 'codex&co' : 'codex',
        failed: i === 1,
      })),
      {
        timestamp_ms: BASE_MS + 100_000,
        ttft_ms: 9500,
        latency_ms: 45000,
        tps: null,
        model: 'outlier-model',
        provider: 'anthropic',
        failed: true,
      },
    ];
    const telemetry = createTelemetryResponse({ scatter: outlierScatter });
    const usageTimeline = createMockUsage(telemetry, { perfView: 'tps' });
    let renderer!: ReactTestRenderer;
    act(() => {
      renderer = create(<PerformanceTab usage={usageTimeline} />);
    });

    const kpiGridTimeline = renderer.root.findByProps({
      'data-testid': 'telemetry-kpi-grid',
    });
    const chartPanelTimeline = renderer.root.findByProps({
      'data-testid': 'performance-telemetry-chart-panel',
    });
    // TPS mode toggle now lives in the shared top filter toolbar actions (not inside KPI tiles, chart header, or an extra strip)
    expect(renderer.root.findAllByProps({ 'data-testid': 'telemetry-top-control-bar' })).toHaveLength(0);
    expect(
      kpiGridTimeline.findAllByProps({ 'aria-label': 'usage_analytics.telemetry_tps_mode_label' })
    ).toHaveLength(0);
    expect(
      chartPanelTimeline.findAllByProps({ 'aria-label': 'usage_analytics.telemetry_tps_mode_label' })
    ).toHaveLength(0);
    expect(chartPanelTimeline.findAllByProps({ 'data-testid': 'scatter-scale-tabs' })).toHaveLength(
      0
    );
    // Automatic 1-line anomaly summary bar is present above the dual-track chart
    const trendSummary = renderer.root.findByProps({ 'data-testid': 'telemetry-trend-summary' });
    expect(getText(trendSummary)).toContain('usage_analytics.telemetry_trend_summary_latency_peak');

    const dualChart = renderer.root
      .findByProps({ 'data-testid': 'performance-chart-tps' })
      .findByType(EChartsView);
    // Dual-track layout: 2 grids + linked crosshair + 2 xAxes + 4 yAxes (latency, tps, calls, bottom failure density)
    expect(dualChart.props.option.grid).toHaveLength(2);
    expect(dualChart.props.option.axisPointer.link).toEqual([{ xAxisIndex: 'all' }]);
    expect(dualChart.props.option.xAxis).toHaveLength(2);
    expect(dualChart.props.option.yAxis).toHaveLength(4);
    expect(dualChart.props.option.yAxis[0].min).toBe(0);
    expect(dualChart.props.option.yAxis[1].min).toBe(0);
    // Per-track titles & legends prevent cross-track clutter
    expect(dualChart.props.option.title).toHaveLength(2);
    expect(dualChart.props.option.legend).toHaveLength(2);
    // Top track: Total Latency + TTFT lines + bottom failure-density micro-bars + single worst-failure anchor
    // Bottom track: Requests load bars + Stream TPS area curve
    const seriesByName = (name: string, type?: string) =>
      dualChart.props.option.series.find(
        (s: { name: string; type?: string }) => s.name === name && (!type || s.type === type)
      );
    const totalLatSeries = seriesByName('usage_analytics.telemetry_series_total_latency');
    const ttftSeries = seriesByName('usage_analytics.telemetry_series_ttft_wait');
    const failedBarSeries = seriesByName('usage_analytics.telemetry_series_failed_spike', 'bar');
    const worstFailSeries = seriesByName('usage_analytics.telemetry_series_failed_spike', 'scatter');
    const callsSeries = seriesByName('usage_analytics.telemetry_series_calls_load');
    const tpsSeries = seriesByName('usage_analytics.telemetry_series_tps_line');

    expect(totalLatSeries.type).toBe('line');
    expect(totalLatSeries.stack).toBeUndefined();
    expect(totalLatSeries.data).toEqual([{ value: 580, symbolSize: 6 }, null]);
    expect(ttftSeries.type).toBe('line');
    expect(ttftSeries.stack).toBeUndefined();
    expect(ttftSeries.data).toEqual([{ value: 175, symbolSize: 6 }, null]);
    expect(failedBarSeries.type).toBe('bar');
    expect(failedBarSeries.data).toEqual([5, 3]);
    expect(worstFailSeries.type).toBe('scatter');
    expect(worstFailSeries.data[0].failed).toBe(5);
    expect(worstFailSeries.data[0].label.show).toBe(true);
    expect(callsSeries.data).toEqual([60, 40]);
    expect(tpsSeries.connectNulls).toBe(false);
    expect(tpsSeries.showSymbol).toBe(true);
    expect(tpsSeries.data).toEqual([{ value: 48.0, symbolSize: 7 }, null]);

    // Unified synchronized tooltip reports TTFT, Total Latency (without cross-sample subtraction), TPS min/avg/max, and calls
    const lineFormatter = dualChart.props.option.tooltip.formatter as (raw: unknown) => string;
    const lineTooltipHtml = lineFormatter([{ axisValueLabel: '10:00', dataIndex: 0, value: 48.0 }]);
    expect(lineTooltipHtml).toContain('175ms');
    expect(lineTooltipHtml).toContain('580ms');
    expect(lineTooltipHtml).not.toContain('405ms');
    expect(lineTooltipHtml).toContain('48.0 tok/s');
    expect(lineTooltipHtml).toContain('24.0');
    expect(lineTooltipHtml).toContain('84.0');
    expect(lineTooltipHtml).toContain('60');
    // Scatter view: clicking a summary strip cell while in scatter switches back to timeline, and scatter keeps a unified summary bar for equal height
    const usageScatter = createMockUsage(telemetry, { perfView: 'scatter' });
    act(() => {
      renderer.update(<PerformanceTab usage={usageScatter} />);
    });
    act(() => {
      renderer.root.findByProps({ 'data-testid': 'telemetry-summary-ttft' }).props.onClick();
    });
    expect(usageScatter.setPerfView).toHaveBeenCalledWith('ttft');
    expect(
      getText(renderer.root.findByProps({ 'data-testid': 'telemetry-trend-summary' }))
    ).toContain('usage_analytics.telemetry_scatter_summary');

    // Scatter view: default Focus P99 clips outlier, shows badge, has diagonal reference line, escapes XSS
    act(() => {
      renderer.update(
        <PerformanceTab usage={createMockUsage(telemetry, { perfView: 'scatter' })} />
      );
    });
    const chartPanelScatter = renderer.root.findByProps({ 'data-testid': 'performance-telemetry-chart-panel' });
    expect(chartPanelScatter.findAllByProps({ 'aria-label': 'usage_analytics.telemetry_tps_mode_label' })).toHaveLength(0);
    expect(chartPanelScatter.findByProps({ 'data-testid': 'scatter-scale-tabs' })).toBeDefined();

    const outlierBadge = renderer.root.findByProps({ 'data-testid': 'scatter-outliers-hidden-badge' });
    expect(getText(outlierBadge)).toContain('count=1');

    const scatterChartP99 = renderer.root
      .findByProps({ 'data-testid': 'performance-chart-scatter' })
      .findByType(EChartsView);
    expect(scatterChartP99.props.option.grid.right).toBe(28);
    expect(scatterChartP99.props.option.xAxis.max).toBe(575);
    expect(scatterChartP99.props.option.yAxis.max).toBe(Math.ceil(720 * 1.15));
    // Series 2 is the diagonal TTFT = Latency reference line
    expect(scatterChartP99.props.option.series[2].type).toBe('line');
    expect(scatterChartP99.props.option.series[2].silent).toBe(true);
    expect(scatterChartP99.props.option.series[2].symbol).toBe('none');

    const scatterFormatter = scatterChartP99.props.option.tooltip.formatter as (raw: unknown) => string;
    const htmlSuccess = scatterFormatter({
      data: { value: [120, 480], point: telemetry.scatter[0] },
    });
    expect(htmlSuccess).toContain('gpt-4o&lt;script&gt;xss&lt;/script&gt;');
    expect(htmlSuccess).not.toContain('<script>');
    expect(htmlSuccess).toContain('codex&amp;co');
    expect(htmlSuccess).toContain('52.3 tok/s');

    const htmlFailed = scatterFormatter({
      data: { value: [9500, 45000], point: outlierScatter[99] },
    });
    expect(htmlFailed).toContain('—');

    // Switch to Full Range
    const allBtn = renderer.root.findByProps({ 'data-testid': 'scatter-scale-all' });
    act(() => {
      allBtn.props.onClick({ stopPropagation: () => {} });
    });
    expect(renderer.root.findAllByProps({ 'data-testid': 'scatter-outliers-hidden-badge' })).toHaveLength(0);
    const scatterChartAll = renderer.root
      .findByProps({ 'data-testid': 'performance-chart-scatter' })
      .findByType(EChartsView);
    expect(scatterChartAll.props.option.xAxis.max).toBeUndefined();

    // Switch to Log Scale (clamps 0ms to >= 1ms)
    const logBtn = renderer.root.findByProps({ 'data-testid': 'scatter-scale-log' });
    act(() => {
      logBtn.props.onClick({ stopPropagation: () => {} });
    });
    const scatterChartLog = renderer.root
      .findByProps({ 'data-testid': 'performance-chart-scatter' })
      .findByType(EChartsView);
    expect(scatterChartLog.props.option.xAxis.type).toBe('log');
    expect(scatterChartLog.props.option.yAxis.type).toBe('log');
    const failedPoint = scatterChartLog.props.option.series[1].data[0];
    expect(failedPoint.value[0]).toBeGreaterThanOrEqual(1);
  });

  it('switches matrix/dimension table, drills to monitoring, and guards sentinel filters', () => {
    const telemetry = createTelemetryResponse();
    let renderer!: ReactTestRenderer;
    act(() => {
      renderer = create(<PerformanceTab usage={createMockUsage(telemetry)} />);
    });

    // Matrix row click triggers monitoring drilldown with model + provider
    const matrixBtn = renderer.root.findByProps({ 'data-testid': 'matrix-drill-btn-0' });
    act(() => {
      matrixBtn.props.onClick({ stopPropagation: () => {} });
    });
    const matrixUrl = mockNavigate.mock.calls[mockNavigate.mock.calls.length - 1]?.[0] as string;
    const matrixParams = new URLSearchParams(matrixUrl.split('?')[1]);
    expect(matrixParams.get('model')).toBe('gpt-4o');
    expect(matrixParams.get('provider')).toBe('codex');

    // Sentinel blocked disables matrix monitoring drilldowns
    act(() => {
      renderer.update(
        <PerformanceTab
          usage={createMockUsage(telemetry, {
            filters: {
              ...USAGE_ANALYTICS_DEFAULT_FILTERS,
              apiKeyHash: '__no_matching_api_key_id__',
            },
          })}
        />
      );
    });
    expect(renderer.root.findByProps({ 'data-testid': 'matrix-drill-btn-0' }).props.disabled).toBe(true);

    // Sentinel in apiKeyHashes array (with apiKeyHash='all') also disables monitoring drilldowns
    act(() => {
      renderer.update(
        <PerformanceTab
          usage={createMockUsage(telemetry, {
            filters: {
              ...USAGE_ANALYTICS_DEFAULT_FILTERS,
              apiKeyHash: 'all',
              apiKeyHashes: ['__no_matching_api_key_id__'],
            },
          })}
        />
      );
    });
    expect(renderer.root.findByProps({ 'data-testid': 'matrix-drill-btn-0' }).props.disabled).toBe(true);
  });

  it('groups cross-provider models by default with takeaways/cues, preserves groups on sort, collapses single-provider models in footer, and falls back when none are shared', () => {
    const makeRow = (
      key: string,
      secondary_key: string,
      calls: number,
      success_rate = 97,
      ttftAvg = 100,
      latencyAvg = 300,
      tpsAvg = 50
    ) => ({
      key,
      secondary_key,
      calls,
      failed_calls: Math.round((calls * (100 - success_rate)) / 100),
      success_rate,
      latency: {
        samples: calls,
        sampled: false,
        min: Math.round(latencyAvg * 0.6),
        avg: latencyAvg,
        max: Math.round(latencyAvg * 1.8),
        p50: latencyAvg,
        p95: Math.round(latencyAvg * 1.5),
      },
      ttft: {
        samples: calls,
        sampled: false,
        min: Math.round(ttftAvg * 0.5),
        avg: ttftAvg,
        max: Math.round(ttftAvg * 1.9),
        p50: ttftAvg,
        p95: Math.round(ttftAvg * 1.6),
      },
      tps: {
        samples: calls,
        sampled: false,
        min: tpsAvg * 0.7,
        avg: tpsAvg,
        max: tpsAvg * 1.4,
        p50: tpsAvg,
        p95: tpsAvg * 1.3,
      },
    });
    const matrixRows = [
      makeRow('single-huge', 'only-prov', 500, 99, 90, 220, 60),
      makeRow('shared-a', 'prov-1', 100, 75, 100, 300, 40),
      makeRow('shared-a', 'prov-2', 60, 96, 160, 450, 60),
      makeRow('shared-b', 'prov-1', 80, 90, 80, 240, 55),
      makeRow('shared-b', 'prov-2', 50, 98, 80, 240, 55),
      ...Array.from({ length: 6 }, (_, idx) => makeRow(`solo-${idx}`, 'only-prov', 20 - idx, 95)),
    ];
    const telemetry = createTelemetryResponse({ model_provider_matrix: matrixRows });
    let renderer!: ReactTestRenderer;
    act(() => {
      renderer = create(<PerformanceTab usage={createMockUsage(telemetry)} />);
    });

    // Old top-header toggle chips are removed
    expect(renderer.root.findAllByProps({ 'data-testid': 'matrix-multi-provider-toggle' })).toHaveLength(0);
    expect(renderer.root.findAllByProps({ 'data-testid': 'matrix-show-all-toggle' })).toHaveLength(0);

    // Multi-provider defaults ON: single-huge hidden, shared-a total (160) > shared-b total (130)
    const sharedAHeader = renderer.root.findByProps({ 'data-testid': 'matrix-group-header-shared-a' });
    expect(getText(sharedAHeader)).toContain('shared-a');
    expect(getText(sharedAHeader)).toContain('count=2');
    expect(getText(sharedAHeader)).toContain('usage_analytics.telemetry_matrix_fastest_ttft');
    expect(getText(sharedAHeader)).toContain('prov-1');
    expect(getText(sharedAHeader)).toContain('usage_analytics.telemetry_matrix_highest_tps');
    expect(getText(sharedAHeader)).toContain('prov-2');
    const row0 = renderer.root.findByProps({ 'data-testid': 'matrix-row-0' });
    expect(getText(row0)).toContain('prov-1');
    expect(row0.findAllByProps({ 'data-winner': 'true' }).length).toBeGreaterThanOrEqual(1);
    expect(getText(row0)).toContain('usage_analytics.telemetry_cue_fastest');
    expect(getText(renderer.root.findByProps({ 'data-testid': 'matrix-row-1' }))).toContain('prov-2');
    expect(getText(renderer.root.findByProps({ 'data-testid': 'matrix-row-1' }))).toContain('usage_analytics.telemetry_delta_slower pct=60');
    expect(getText(row0)).toContain('usage_analytics.telemetry_delta_lower pct=33');
    expect(renderer.root.findAllByProps({ 'data-testid': 'matrix-row-4' })).toHaveLength(0);

    // Sorting by TTFT defaults ascending (fastest first) without splitting model groups
    const table = renderer.root.findByProps({ 'data-testid': 'model-provider-matrix-table' });
    const ttftSortBtn = table
      .findAllByType('button')
      .find((b) => getText(b).includes('usage_analytics.telemetry_col_ttft'))!;
    act(() => {
      ttftSortBtn.props.onClick();
    });
    // shared-b (best 80ms) moves before shared-a (best 100ms), providers remain grouped inside each model
    expect(renderer.root.findByProps({ 'data-testid': 'matrix-row-0' }).props['data-model']).toBe('shared-b');
    expect(renderer.root.findByProps({ 'data-testid': 'matrix-row-1' }).props['data-model']).toBe('shared-b');
    expect(renderer.root.findByProps({ 'data-testid': 'matrix-row-2' }).props['data-model']).toBe('shared-a');
    expect(renderer.root.findByProps({ 'data-testid': 'matrix-row-3' }).props['data-model']).toBe('shared-a');

    // Footer disclosure toggles including single-provider models and respects group collapse limit (6)
    const singleFooter = renderer.root.findByProps({ 'data-testid': 'matrix-single-provider-footer' });
    expect(getText(singleFooter)).toContain('count=7');
    act(() => {
      renderer.root.findByProps({ 'data-testid': 'matrix-single-provider-toggle' }).props.onClick();
    });
    expect(renderer.root.findAllByProps({ 'data-testid': 'matrix-row-6' })).toHaveLength(1);
    const expandToggle = renderer.root.findByProps({ 'data-testid': 'matrix-expand-toggle' });
    expect(getText(expandToggle)).toContain('total=9');
    act(() => {
      expandToggle.props.onClick();
    });
    expect(renderer.root.findAllByProps({ 'data-testid': 'matrix-row-10' })).toHaveLength(1);

    // Single-provider-only fallback notice when no multi-provider models exist
    act(() => {
      renderer.update(
        <PerformanceTab
          usage={createMockUsage(
            createTelemetryResponse({
              model_provider_matrix: [makeRow('only-model', 'only-prov', 100, 99)],
            })
          )}
        />
      );
    });
    expect(
      renderer.root.findByProps({ 'data-testid': 'matrix-single-provider-fallback-notice' })
    ).toBeDefined();
    expect(renderer.root.findAllByProps({ 'data-testid': 'matrix-single-provider-footer' })).toHaveLength(0);
    expect(getText(renderer.root.findByProps({ 'data-testid': 'matrix-row-0' }))).toContain('only-prov');
  });

  it('renders MoversPanel z-score/new/silent rows, dimension switcher, rejected-switch snapback, and unavailable baseline state', () => {
    const telemetry = createTelemetryResponse();
    const onDimensionChange = vi.fn();
    let renderer!: ReactTestRenderer;
    act(() => {
      renderer = create(
        <MoversPanel
          movers={telemetry.movers}
          dimension="model"
          selectedDimension="model"
          onDimensionChange={onDimensionChange}
        />
      );
    });

    const moversPanel = renderer.root.findByProps({ 'data-testid': 'telemetry-movers-panel' });
    const moversText = getText(moversPanel);
    const moverRows = moversPanel.findAllByType('li');
    const zScores = moverRows.map((li) => li.props['data-z-score']).filter(Boolean);
    expect(zScores).toContain('z = +3.4');
    expect(zScores).toContain('z = -3.8');
    expect(zScores).not.toContain('z = +2.1');
    expect(moversText).toContain('usage_analytics.telemetry_mover_new_calls calls=15');
    expect(moversText).toContain('usage_analytics.telemetry_mover_silent');

    const moversGroup = moversPanel.findByProps({ role: 'group' });
    expect(moversGroup.findAllByType('button').map((b) => getText(b))).toEqual([
      'usage_analytics.dimension_model',
      'usage_analytics.dimension_provider',
      'usage_analytics.dimension_credential',
    ]);
    const moversCredBtn = moversGroup
      .findAllByType('button')
      .find((b) => getText(b) === 'usage_analytics.dimension_credential')!;
    act(() => {
      moversCredBtn.props.onClick({ stopPropagation: () => {} });
    });
    expect(onDimensionChange).toHaveBeenCalledWith('credential');

    // Rejected dimension switch keeps active tab aligned with retained 'model'
    act(() => {
      renderer.update(
        <MoversPanel
          movers={telemetry.movers}
          dimension="model"
          selectedDimension="model"
          onDimensionChange={onDimensionChange}
        />
      );
    });
    const moverButtons = renderer.root
      .findByProps({ 'data-testid': 'telemetry-movers-panel' })
      .findAllByType('button');
    expect(
      moverButtons.find((b) => getText(b).includes('usage_analytics.dimension_model'))?.props['aria-pressed']
    ).toBe(true);
    expect(
      moverButtons.find((b) => getText(b).includes('usage_analytics.dimension_provider'))?.props['aria-pressed']
    ).toBe(false);

    // Unavailable baseline state
    act(() => {
      renderer.update(
        <MoversPanel
          movers={{ baseline_mode: 'unavailable', risers: [], fallers: [] }}
          dimension="model"
        />
      );
    });
    expect(
      renderer.root.findByProps({ 'data-testid': 'movers-baseline-unavailable' })
    ).toBeDefined();
    expect(getText(renderer.root)).toContain(
      'usage_analytics.telemetry_movers_baseline_unavailable_title'
    );
  });

  it('shows height-matched skeletons on cold load and keeps real telemetry panels when data is present', () => {
    let renderer!: ReactTestRenderer;
    act(() => {
      renderer = create(
        <PerformanceTab
          usage={createMockUsage(null, {
            telemetryLoading: true,
            telemetryError: '',
            isTransitioning: false,
          })}
        />
      );
    });
    expect(renderer.root.findByProps({ 'data-testid': 'performance-tab' }).props['aria-busy']).toBe(
      true
    );
    expect(renderer.root.findByProps({ 'data-testid': 'telemetry-kpi-skeleton' })).toBeDefined();
    expect(renderer.root.findByProps({ 'data-testid': 'telemetry-chart-skeleton' })).toBeDefined();
    expect(renderer.root.findByProps({ 'data-testid': 'telemetry-table-skeleton' })).toBeDefined();
    expect(renderer.root.findAllByProps({ 'data-testid': 'telemetry-loading-banner' })).toHaveLength(
      0
    );
    expect(renderer.root.findAllByProps({ 'data-testid': 'telemetry-kpi-grid' })).toHaveLength(0);

    const telemetry = createTelemetryResponse();
    act(() => {
      renderer.update(
        <PerformanceTab
          usage={createMockUsage(telemetry, {
            telemetryLoading: true,
            telemetryError: '',
            isTransitioning: false,
          })}
        />
      );
    });
    expect(renderer.root.findAllByProps({ 'data-testid': 'telemetry-kpi-skeleton' })).toHaveLength(
      0
    );
    expect(renderer.root.findByProps({ 'data-testid': 'telemetry-kpi-grid' })).toBeDefined();

    act(() => {
      renderer.update(
        <PerformanceTab
          usage={createMockUsage(telemetry, {
            telemetryLoading: true,
            telemetryError: '',
            isTransitioning: true,
          })}
        />
      );
    });
    expect(renderer.root.findAllByProps({ 'data-testid': 'telemetry-kpi-skeleton' })).toHaveLength(
      0
    );
    expect(renderer.root.findByProps({ 'data-testid': 'telemetry-kpi-grid' })).toBeDefined();
  });

  it('shows telemetry error alert without skeletons on error and respects suppressErrorBanner', () => {
    let renderer!: ReactTestRenderer;
    act(() => {
      renderer = create(
        <PerformanceTab
          usage={createMockUsage(null, {
            telemetryLoading: true,
            telemetryError: 'telemetry request failed',
          })}
        />
      );
    });
    const banner = renderer.root.findByProps({ 'data-testid': 'telemetry-error-banner' });
    expect(banner.props.role).toBe('alert');
    expect(getText(banner)).toContain('telemetry request failed');
    expect(renderer.root.findAllByProps({ 'data-testid': 'telemetry-kpi-skeleton' })).toHaveLength(
      0
    );

    act(() => {
      renderer.update(
        <PerformanceTab
          usage={createMockUsage(null, {
            telemetryLoading: false,
            telemetryError: 'telemetry request failed',
          })}
          suppressErrorBanner
        />
      );
    });
    expect(renderer.root.findAllByProps({ 'data-testid': 'telemetry-error-banner' })).toHaveLength(
      0
    );
  });

  it('interprets retained telemetry rows using displayed response dimension/window and guards stale drilldowns', () => {
    const responseFromMs = BASE_MS - 5 * HOUR_MS;
    const responseToMs = BASE_MS - 3 * HOUR_MS;
    const telemetry = createTelemetryResponse({
      dimension: 'model',
      window: {
        from_ms: responseFromMs,
        to_ms: responseToMs,
        timezone: 'UTC',
        requested_granularity: 'hour',
        granularity: 'hour',
        coarsened: false,
      },
    });
    let renderer!: ReactTestRenderer;
    act(() => {
      renderer = create(
        <PerformanceTab
          usage={createMockUsage(telemetry, {
            perfDimension: 'provider',
            bounds: { fromMs: BASE_MS, toMs: BASE_MS + 2 * HOUR_MS },
          })}
        />
      );
    });

    const setPerfDimension = vi.fn();
    act(() => {
      renderer.update(
        <PerformanceTab
          usage={createMockUsage(telemetry, {
            perfDimension: 'provider',
            setPerfDimension,
            bounds: { fromMs: BASE_MS, toMs: BASE_MS + 2 * HOUR_MS },
          })}
        />
      );
    });

    // Matrix 4-way switcher syncs setPerfDimension and displays dimension rows using displayed response dimension ('model')
    const matrixPanel = renderer.root.findByProps({ 'data-testid': 'model-provider-matrix-panel' });
    const matrixProvBtn = matrixPanel
      .findByProps({ role: 'group' })
      .findAllByType('button')
      .find((b) => getText(b) === 'usage_analytics.telemetry_matrix_tab_provider')!;
    act(() => {
      matrixProvBtn.props.onClick({
        stopPropagation: () => {},
      });
    });
    expect(setPerfDimension).toHaveBeenCalledWith('provider');

    const matrixTable = renderer.root.findByProps({ 'data-testid': 'model-provider-matrix-table' });
    expect(getText(matrixTable)).toContain('usage_analytics.col_model');
    act(() => {
      renderer.root.findByProps({ 'data-testid': 'matrix-drill-btn-0' }).props.onClick({
        stopPropagation: () => {},
      });
    });
    const drillUrl = mockNavigate.mock.calls[mockNavigate.mock.calls.length - 1]?.[0] as string;
    const params = new URLSearchParams(drillUrl.split('?')[1]);
    expect(params.get('model')).toBe('gpt-4o');
    expect(params.has('provider')).toBe(false);
    expect(params.get('from_ms')).toBe(String(responseFromMs));
    expect(params.get('to_ms')).toBe(String(responseToMs));

    mockNavigate.mockClear();
    act(() => {
      renderer.update(
        <PerformanceTab
          usage={createMockUsage(telemetry, {
            telemetryDataStale: true,
          })}
        />
      );
    });
    expect(renderer.root.findByProps({ 'data-testid': 'matrix-drill-btn-0' }).props.disabled).toBe(true);
    act(() => {
      renderer.root.findByProps({ 'data-testid': 'matrix-drill-btn-0' }).props.onClick({
        stopPropagation: () => {},
      });
    });
    expect(mockNavigate).not.toHaveBeenCalled();
  });

  it('labels legacy P50-only buckets explicitly, breaks empty hour gaps, keeps partial-tie takeaways sort-independent, handles unattributed providers, supports dual calls/success sort, snaps back on rejected dimension switch, and uses neutral TPS wording for include_ttft', () => {
    const h0 = Date.UTC(2026, 2, 15, 10, 0, 0);
    const h3 = Date.UTC(2026, 2, 15, 13, 0, 0);

    // 1. Legacy P50-only buckets (no *_avg*) must NOT be labeled as Avg
    const legacyTelemetry = createTelemetryResponse({
      tps_mode: 'include_ttft',
      buckets: [
        {
          bucket_ms: h0,
          calls: 20,
          failed_calls: 0,
          latency_p50_ms: 300,
          latency_p95_ms: 900,
          ttft_p50_ms: 120,
          ttft_p95_ms: 320,
          tps_p50: 45.0,
          tps_p95: 72.0,
          rate_limit_429: 0,
          upstream_5xx: 0,
          stream_truncated: 0,
          force_cooldown: 0,
          client_canceled_499: 0,
          other_failed: 0,
        },
        {
          bucket_ms: h3,
          calls: 15,
          failed_calls: 0,
          latency_p50_ms: 350,
          latency_p95_ms: 980,
          ttft_p50_ms: 140,
          ttft_p95_ms: 360,
          tps_p50: 50.0,
          tps_p95: 78.0,
          rate_limit_429: 0,
          upstream_5xx: 0,
          stream_truncated: 0,
          force_cooldown: 0,
          client_canceled_499: 0,
          other_failed: 0,
        },
      ],
    });

    let renderer!: ReactTestRenderer;
    act(() => {
      renderer = create(
        <PerformanceTab
          usage={createMockUsage(legacyTelemetry, { perfView: 'tps', tpsMode: 'include_ttft' })}
        />
      );
    });

    // Neutral TPS wording in include_ttft mode
    expect(getText(renderer.root.findByProps({ 'data-testid': 'telemetry-kpi-grid' }))).toContain(
      'usage_analytics.telemetry_strip_tps_title_all'
    );
    expect(
      getText(renderer.root.findByProps({ 'data-testid': 'model-provider-matrix-table' }))
    ).toContain('usage_analytics.telemetry_col_tps_all');

    // Legacy fallback labels P50/P95 explicitly on dual-track series and inserts 2 null gap slots between 10:00 and 13:00 (total 4 slots)
    const legacyChart = renderer.root
      .findByProps({ 'data-testid': 'performance-chart-tps' })
      .findByType(EChartsView);
    expect(legacyChart.props.option.legend).toHaveLength(2);
    expect(legacyChart.props.option.legend[0].data).toEqual([
      'usage_analytics.telemetry_series_total_latency (P50)',
      'usage_analytics.telemetry_series_ttft_wait (P50)',
    ]);
    expect(legacyChart.props.option.legend[1].data).toEqual([
      'usage_analytics.telemetry_series_tps_line (P50)',
      'usage_analytics.telemetry_series_calls_load',
    ]);
    const legacyTpsSeries = legacyChart.props.option.series.find(
      (s: { name: string }) => s.name === 'usage_analytics.telemetry_series_tps_line (P50)'
    );
    expect(legacyTpsSeries.data).toEqual([
      { value: 45.0, symbolSize: 7 },
      null,
      null,
      { value: 50.0, symbolSize: 7 },
    ]);
    // 2. Partial tie (prov-a and prov-b tie for TTFT 100ms, prov-c is 200ms; prov-a alone leads TPS)
    //    plus an unattributed blank-provider row that must NOT count as a provider or win
    const tieTelemetry = createTelemetryResponse({
      dimension: 'model',
      model_provider_matrix: [
        {
          key: 'tie-model',
          secondary_key: 'prov-b',
          calls: 200,
          failed_calls: 10,
          success_rate: 95.0,
          ttft: { samples: 200, sampled: false, min: 60, avg: 100, max: 200, p50: 100, p95: 180 },
          latency: { samples: 200, sampled: false, min: 300, avg: 500, max: 900, p50: 500, p95: 800 },
          tps: { samples: 200, sampled: false, min: 30, avg: 50, max: 70, p50: 50, p95: 68 },
        },
        {
          key: 'tie-model',
          secondary_key: 'prov-a',
          calls: 100,
          failed_calls: 1,
          success_rate: 99.0,
          ttft: { samples: 100, sampled: false, min: 50, avg: 100, max: 190, p50: 100, p95: 170 },
          latency: { samples: 100, sampled: false, min: 250, avg: 450, max: 850, p50: 440, p95: 760 },
          tps: { samples: 100, sampled: false, min: 45, avg: 80, max: 100, p50: 80, p95: 95 },
        },
        {
          key: 'tie-model',
          secondary_key: 'prov-c',
          calls: 50,
          failed_calls: 0,
          success_rate: 100.0,
          ttft: { samples: 2, sampled: false, min: 180, avg: 200, max: 220, p50: 200, p95: 220 },
          latency: { samples: 50, sampled: false, min: 400, avg: 800, max: 1400, p50: 780, p95: 1200 },
          tps: { samples: 50, sampled: false, min: 20, avg: 40, max: 60, p50: 40, p95: 55 },
        },
        {
          key: 'tie-model',
          secondary_key: '',
          calls: 10,
          failed_calls: 0,
          success_rate: 100.0,
          ttft: { samples: 10, sampled: false, min: 10, avg: 20, max: 30, p50: 20, p95: 30 },
          latency: { samples: 10, sampled: false, min: 40, avg: 60, max: 80, p50: 60, p95: 80 },
          tps: { samples: 10, sampled: false, min: 120, avg: 150, max: 180, p50: 150, p95: 170 },
        },
      ],
    });

    act(() => {
      renderer.update(
        <PerformanceTab
          usage={createMockUsage(tieTelemetry, {
            perfDimension: 'provider',
            telemetryError: 'Provider dimension failed',
            isTransitioning: false,
          })}
        />
      );
    });

    const tieHeader = renderer.root.findByProps({ 'data-testid': 'matrix-group-header-tie-model' });
    // Attributed provider count excludes blank-provider row (3, not 4)
    expect(getText(tieHeader)).toContain('count=3');
    // Deterministic tie display: prov-a / prov-b for TTFT and prov-a for TPS (never overall_leader)
    expect(getText(tieHeader)).toContain('prov-a / prov-b');
    expect(getText(tieHeader)).not.toContain('usage_analytics.telemetry_matrix_overall_leader');

    // Unattributed row renders unattributed label, never marked as a winner
    const unattributedRow = renderer.root.findByProps({ 'data-testid': 'matrix-row-3' });
    expect(getText(unattributedRow)).toContain('usage_analytics.telemetry_matrix_unattributed_provider');
    expect(unattributedRow.findAllByProps({ 'data-winner': 'true' })).toHaveLength(0);
    // Low-sample inline cue shown for prov-c TTFT (2 samples < 5)
    const provCRow = renderer.root.findByProps({ 'data-testid': 'matrix-row-2' });
    expect(getText(provCRow)).toContain('usage_analytics.telemetry_samples_inline');

    // Dual sort button for success_rate works in Cross-Provider mode and keeps takeaway unchanged
    const table = renderer.root.findByProps({ 'data-testid': 'model-provider-matrix-table' });
    const successSortBtn = table
      .findAllByType('button')
      .find((b) => getText(b).includes('usage_analytics.col_success_rate'))!;
    act(() => {
      successSortBtn.props.onClick();
    });
    const tieHeaderAfterSort = renderer.root.findByProps({
      'data-testid': 'matrix-group-header-tie-model',
    });
    expect(getText(tieHeaderAfterSort)).toContain('prov-a / prov-b');
    expect(getText(renderer.root.findByProps({ 'data-testid': 'matrix-row-0' }))).toContain('prov-c');

  });

  it('supports matrix compare checkboxes (max 5 + clear), multi-series compare curves with null gaps, and performance x cost joint scatter', () => {
    const togglePerfCompareSeries = vi.fn();
    const clearPerfCompareSeries = vi.fn();
    const groupedTelemetry = createTelemetryResponse({
      coverage: {
        fact_requests: 180,
        retained_requests: 180,
        retention_start_ms: BASE_MS - 24 * HOUR_MS,
        is_truncated_by_retention: false,
        missing_response_model_calls: 0,
      },
      model_provider_matrix: [
        {
          key: 'claude-sonnet-4',
          secondary_key: 'anthropic',
          calls: 100,
          failed_calls: 1,
          success_rate: 99,
          latency: { samples: 100, sampled: false, min: 300, avg: 520, max: 1100, p50: 480, p95: 950 },
          ttft: { samples: 100, sampled: false, min: 120, avg: 210, max: 480, p50: 190, p95: 420 },
          tps: { samples: 100, sampled: false, min: 32, avg: 49, max: 74, p50: 48, p95: 70 },
        },
        {
          key: 'claude-sonnet-4',
          secondary_key: 'vertex',
          calls: 80,
          failed_calls: 2,
          success_rate: 97.5,
          latency: { samples: 80, sampled: false, min: 280, avg: 460, max: 980, p50: 430, p95: 880 },
          ttft: { samples: 80, sampled: false, min: 110, avg: 185, max: 420, p50: 170, p95: 360 },
          tps: { samples: 80, sampled: false, min: 38, avg: 58, max: 82, p50: 56, p95: 78 },
        },
      ],
      series: [
        {
          key: 'claude-sonnet-4',
          secondary_key: 'anthropic',
          points: [
            {
              bucket_ms: BASE_MS,
              calls: 60,
              failed_calls: 0,
              latency_samples: 60,
              latency_sampled: false,
              latency_avg_ms: 480,
              latency_p50_ms: 450,
              latency_p95_ms: 920,
              ttft_samples: 60,
              ttft_sampled: false,
              ttft_avg_ms: 190,
              ttft_p50_ms: 180,
              ttft_p95_ms: 410,
              tps_samples: 60,
              tps_sampled: false,
              tps_avg: 52.4,
              tps_p50: 51.0,
              tps_p95: 72.0,
            },
            {
              bucket_ms: BASE_MS + HOUR_MS,
              calls: 0,
              failed_calls: 0,
              latency_samples: 0,
              latency_sampled: false,
              latency_avg_ms: null,
              latency_p50_ms: null,
              latency_p95_ms: null,
              ttft_samples: 0,
              ttft_sampled: false,
              ttft_avg_ms: null,
              ttft_p50_ms: null,
              ttft_p95_ms: null,
              tps_samples: 0,
              tps_sampled: false,
              tps_avg: null,
              tps_p50: null,
              tps_p95: null,
            },
          ],
        },
        {
          key: 'claude-sonnet-4',
          secondary_key: 'vertex',
          points: [
            {
              bucket_ms: BASE_MS,
              calls: 40,
              failed_calls: 1,
              latency_samples: 40,
              latency_sampled: false,
              latency_avg_ms: 620,
              latency_p50_ms: 580,
              latency_p95_ms: 1120,
              ttft_samples: 40,
              ttft_sampled: false,
              ttft_avg_ms: 260,
              ttft_p50_ms: 240,
              ttft_p95_ms: 560,
              tps_samples: 3,
              tps_sampled: true,
              tps_avg: 44.0,
              tps_p50: 43.0,
              tps_p95: 60.0,
            },
            {
              bucket_ms: BASE_MS + HOUR_MS,
              calls: 35,
              failed_calls: 0,
              latency_samples: 35,
              latency_sampled: false,
              latency_avg_ms: 590,
              latency_p50_ms: 550,
              latency_p95_ms: 1040,
              ttft_samples: 35,
              ttft_sampled: false,
              ttft_avg_ms: 250,
              ttft_p50_ms: 230,
              ttft_p95_ms: 520,
              tps_samples: 35,
              tps_sampled: false,
              tps_avg: 46.2,
              tps_p50: 45.0,
              tps_p95: 62.0,
            },
          ],
        },
      ],
    });

    const setPerfView = vi.fn();
    const usageWithCompare = createMockUsage(groupedTelemetry, {
      setPerfView,
      perfCompareSeries: {
        by: 'model_provider',
        keys: [
          { key: 'claude-sonnet-4', secondary_key: 'anthropic' },
          { key: 'claude-sonnet-4', secondary_key: 'vertex' },
        ],
      },
      togglePerfCompareSeries,
      clearPerfCompareSeries,
      cube: {
        generated_at_ms: BASE_MS,
        source: 'cube',
        window: {
          from_ms: BASE_MS,
          to_ms: BASE_MS + 2 * HOUR_MS,
          timezone: 'UTC',
          requested_granularity: 'hour',
          granularity: 'hour',
          coarsened: false,
        },
        coverage: {
          scope: 'time_range',
          mode: 'raw',
          raw_complete: true,
          core_aggregate_used: false,
          raw_deleted_event_count: 0,
          min_deleted_timestamp_ms: 0,
          max_deleted_timestamp_ms: 0,
          fidelity_limitations: [],
        },
        pricing: {
          pricing_unavailable: false,
          priced_requests: 100,
          total_requests: 180,
          priced_ratio: 100 / 180,
          historical_banding_partial: false,
        },
        dims: {
          models: ['claude-sonnet-4'],
          providers: ['anthropic', 'vertex'],
          api_keys: [''],
          credentials: [''],
        },
        columns: [],
        rows: [],
      },
      filteredCubeRows: [
        [BASE_MS, 0, 0, 0, 0, 0, 100, 800_000, 200_000, 0, 800_000, 0, 0, 200_000, 1_000_000, 6.5, 100, 52_000, 100, 21_000, 100, 100, 200_000, 4000],
      ],
    });

    let renderer!: ReactTestRenderer;
    act(() => {
      renderer = create(<PerformanceTab usage={usageWithCompare} />);
    });

    // Multi-series compare chart is active and disconnects null 0-sample buckets.
    const compareChartWrap = renderer.root.findByProps({
      'data-testid': 'performance-chart-compare',
    });
    const compareChart = compareChartWrap.findByType(EChartsView);
    const compareSeries = compareChart.props.option.series as Array<{
      name: string;
      connectNulls?: boolean;
      data: Array<number | null>;
    }>;
    expect(compareSeries).toHaveLength(2);
    expect(compareSeries[0].connectNulls).toBe(false);
    expect(compareSeries[0].data[1]).toBeNull();

    // Matrix status chip shows selected count and clear button invokes clearPerfCompareSeries.
    expect(
      getText(renderer.root.findByProps({ 'data-testid': 'matrix-compare-status' }))
    ).toContain('usage_analytics.telemetry_compare_selected_count');
    const clearBtn = renderer.root.findByProps({ 'data-testid': 'matrix-compare-clear' });
    act(() => {
      clearBtn.props.onClick();
    });
    expect(clearPerfCompareSeries).toHaveBeenCalledTimes(1);

    // Checkbox toggle calls togglePerfCompareSeries with structured key.
    const checkboxes = renderer.root.findAllByProps({ type: 'checkbox' });
    expect(checkboxes.length).toBeGreaterThan(0);
    act(() => {
      checkboxes[0].props.onChange({ stopPropagation: vi.fn() });
    });
    expect(togglePerfCompareSeries).toHaveBeenCalledWith(
      'model_provider',
      expect.objectContaining({ key: expect.any(String) })
    );

    // Switch to Performance x Cost joint scatter mode.
    const perfCostTab = renderer.root.findByProps({ 'data-testid': 'perf-view-perf-cost' });
    act(() => {
      perfCostTab.props.onClick();
    });
    const perfCostWrap = renderer.root.findByProps({
      'data-testid': 'performance-chart-perf-cost',
    });
    const perfCostChart = perfCostWrap.findByType(EChartsView);
    const scatterSeries = perfCostChart.props.option.series as Array<{
      type: string;
      data: Array<{
        meta: { label: string; costPerMillion: number | null; pricingStatus: string };
      }>;
    }>;
    expect(scatterSeries[0].type).toBe('scatter');
    const pricedPoint = scatterSeries[0].data.find(
      (d) => d.meta.label === 'claude-sonnet-4 · anthropic'
    );
    const unpricedPoint = scatterSeries[0].data.find(
      (d) => d.meta.label === 'claude-sonnet-4 · vertex'
    );
    expect(pricedPoint?.meta.costPerMillion).toBeCloseTo(6.5, 4);
    expect(pricedPoint?.meta.pricingStatus).toBe('priced');
    expect(unpricedPoint?.meta.costPerMillion).toBeNull();
    expect(unpricedPoint?.meta.pricingStatus).toBe('unpriced');
    expect(
      renderer.root.findByProps({ 'data-testid': 'perf-cost-legend' })
    ).toBeDefined();

    // Stale telemetry, stale cube, retention truncation, historical_banding_partial, or search filter keep Performance x Cost points neutral.
    for (const mismatchOverrides of [
      { telemetryDataStale: true },
      { cubeDataStale: true },
      { cubeLoading: true },
      { telemetryLoading: true },
      {
        // Fixed-window refresh where Telemetry saw 1 newly arrived unpriced call (101) while Cube still has 100 calls.
        telemetryData: {
          ...groupedTelemetry,
          model_provider_matrix: groupedTelemetry.model_provider_matrix.map((row) =>
            row.key === 'claude-sonnet-4' && row.secondary_key === 'anthropic'
              ? { ...row, calls: 101 }
              : row
          ),
        },
      },
      {
        telemetryData: {
          ...groupedTelemetry,
          coverage: { ...groupedTelemetry.coverage, is_truncated_by_retention: true },
        },
      },
      {
        cube: {
          ...usageWithCompare.cube!,
          pricing: { ...usageWithCompare.cube!.pricing, historical_banding_partial: true },
        },
      },
      {
        filters: { ...usageWithCompare.filters, searchQuery: 'claude' },
      },
    ]) {
      act(() => {
        renderer.update(
          <PerformanceTab usage={{ ...usageWithCompare, ...mismatchOverrides }} />
        );
      });
      const neutralWrap = renderer.root.findByProps({
        'data-testid': 'performance-chart-perf-cost',
      });
      const neutralChart = neutralWrap.findByType(EChartsView);
      const neutralSeries = neutralChart.props.option.series as Array<{
        data: Array<{ meta: { label: string; costPerMillion: number | null; pricingStatus: string } }>;
      }>;
      const neutralPoint = neutralSeries[0].data.find(
        (d) => d.meta.label === 'claude-sonnet-4 · anthropic'
      );
      expect(neutralPoint?.meta.costPerMillion).toBeNull();
      expect(neutralPoint?.meta.pricingStatus).not.toBe('priced');
    }

    // Bucket cap reason preserves base overview chart and renders an inline cap notice.
    act(() => {
      renderer.update(
        <PerformanceTab
          usage={createMockUsage(
            createTelemetryResponse({
              series: undefined,
              series_by: 'model',
              series_unavailable_reason: 'bucket_cap_exceeded',
            }),
            {
              perfCompareSeries: {
                by: 'model',
                keys: [{ key: 'claude-sonnet-4' }],
              },
            }
          )}
        />
      );
    });
    const timelineTab = renderer.root.findAllByType('button').find((b) =>
      getText(b).includes('usage_analytics.telemetry_view_timeline')
    );
    if (timelineTab) {
      act(() => {
        timelineTab.props.onClick();
      });
    }
    expect(
      renderer.root.findByProps({ 'data-testid': 'perf-compare-unavailable-notice' })
    ).toBeDefined();
    expect(
      renderer.root.findByProps({ 'data-testid': 'performance-chart-tps' })
    ).toBeDefined();
  });

  it('labels only the single worst failure bucket, places min-TPS callout above the curve, and avoids nested buttons in scatter TPS summary tile', () => {
    const noisyBuckets = [0, 1, 2, 3].map((idx) => ({
      bucket_ms: BASE_MS + idx * 3_600_000,
      calls: 100,
      failed_calls: idx === 2 ? 15 : 5,
      latency_min_ms: 200,
      latency_avg_ms: idx === 1 ? 1800 : 800 + idx * 100,
      latency_max_ms: 2500,
      latency_p50_ms: idx === 1 ? 1700 : 750 + idx * 100,
      latency_p95_ms: 2300,
      ttft_min_ms: 80,
      ttft_avg_ms: 200,
      ttft_max_ms: 400,
      ttft_p50_ms: 190,
      ttft_p95_ms: 360,
      tps_min: 10,
      tps_avg: idx === 3 ? 12.0 : 50.0,
      tps_max: 80,
      tps_p50: idx === 3 ? 12.0 : 50.0,
      tps_p95: 76,
      rate_limit_429: 0,
      upstream_5xx: idx === 2 ? 15 : 5,
      stream_truncated: 0,
      force_cooldown: 0,
      client_canceled_499: 0,
      other_failed: 0,
    }));
    const telemetry = createTelemetryResponse({ buckets: noisyBuckets });
    const usage = createMockUsage(telemetry, { perfView: 'tps' });

    let renderer!: ReactTestRenderer;
    act(() => {
      renderer = create(<PerformanceTab usage={usage} />);
    });

    const dualChart = renderer.root
      .findByProps({ 'data-testid': 'performance-chart-tps' })
      .findByType(EChartsView);
    const failedBarSeries = dualChart.props.option.series.find(
      (s: { name: string; type?: string }) =>
        s.name === 'usage_analytics.telemetry_series_failed_spike' && s.type === 'bar'
    );
    const worstFailSeries = dualChart.props.option.series.find(
      (s: { name: string; type?: string }) =>
        s.name === 'usage_analytics.telemetry_series_failed_spike' && s.type === 'scatter'
    );
    expect(failedBarSeries.type).toBe('bar');
    expect(failedBarSeries.data.filter(Boolean)).toHaveLength(4);
    const worstFailPoints = worstFailSeries.data.filter(Boolean);
    expect(worstFailPoints).toHaveLength(1);
    expect(worstFailPoints[0].failed).toBe(15);
    expect(worstFailPoints[0].label.show).toBe(true);

    const tpsSeries = dualChart.props.option.series.find(
      (s: { name: string }) => s.name === 'usage_analytics.telemetry_series_tps_line'
    );
    expect(tpsSeries.data[3].label.show).toBe(true);
    expect(tpsSeries.data[3].label.position).toBe('top');

    // In scatter view, summary tiles are clean single buttons (no nested <button>).
    const scatterUsage = createMockUsage(telemetry, { perfView: 'scatter', tpsMode: 'include_ttft' });
    act(() => {
      renderer.update(<PerformanceTab usage={scatterUsage} />);
    });
    const tpsTile = renderer.root.findByProps({ 'data-testid': 'telemetry-summary-tps' });
    expect(tpsTile.type).toBe('button');
  });
});
