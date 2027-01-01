import { act } from 'react';
import { create, type ReactTestInstance, type ReactTestRenderer } from 'react-test-renderer';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { EChartsView } from '@/components/charts/EChartsView';
import type { AnalyticsTelemetryResponse } from '@/services/api/usageService';
import { buildSourceInfoMap } from '@/utils/sourceResolver';
import type { UseUsageAnalyticsReturn } from '../hooks/useUsageAnalytics';
import { USAGE_ANALYTICS_DEFAULT_FILTERS } from '../model/filters';
import { buildUsageAnalyticsCsvExport } from '../model/csvExport';
import { StabilityTab } from './StabilityTab';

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
const HOUR_MS = 3_600_000;

const getText = (node: ReactTestInstance): string =>
  node.children
    .map((child) => (typeof child === 'string' ? child : getText(child)))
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
    retention_start_ms: BASE_MS - 6 * HOUR_MS,
    is_truncated_by_retention: true,
    missing_response_model_calls: 14,
  },
  summary: {
    total_calls: 100,
    failed_calls: 10,
    success_rate: 90,
    latency: { samples: 100, sampled: true, min: 210, avg: 610, max: 1850, p50: 420, p95: 1350 },
    ttft: { samples: 85, sampled: false, min: 70, avg: 180, max: 520, p50: 145, p95: 380 },
    tps: { samples: 80, sampled: false, min: 18, avg: 44, max: 82, p50: 41, p95: 76 },
  },
  buckets: [
    {
      bucket_ms: BASE_MS,
      calls: 60,
      failed_calls: 7,
      latency_p50_ms: 420,
      latency_p95_ms: 1200,
      ttft_p50_ms: 140,
      ttft_p95_ms: 340,
      tps_p50: 40,
      tps_p95: 70,
      rate_limit_429: 4,
      upstream_5xx: 2,
      stream_truncated: 1,
      force_cooldown: 0,
      client_canceled_499: 0,
      other_failed: 0,
    },
    {
      bucket_ms: BASE_MS + HOUR_MS,
      calls: 40,
      failed_calls: 3,
      latency_p50_ms: 480,
      latency_p95_ms: 1380,
      ttft_p50_ms: 165,
      ttft_p95_ms: 390,
      tps_p50: 42,
      tps_p95: 75,
      rate_limit_429: 1,
      upstream_5xx: 1,
      stream_truncated: 0,
      force_cooldown: 0,
      client_canceled_499: 1,
      other_failed: 0,
    },
  ],
  by_dimension: [],
  model_provider_matrix: [],
  scatter: [],
  movers: { baseline_mode: 'robust', risers: [], fallers: [] },
  failure_groups: [
    {
      model: 'gpt-4o',
      provider: 'codex',
      credential: 'auth-idx-1',
      calls: 6,
      share_pct: 60,
      latest_timestamp_ms: BASE_MS + HOUR_MS,
      status_code_counts: { '429': 6 },
      fail_code_counts: { rate_limited: 6 },
      sample_summary: 'Rate limit exceeded',
    },
    {
      model: 'claude-3-7',
      provider: 'claude',
      credential: '-',
      calls: 4,
      share_pct: 40,
      latest_timestamp_ms: BASE_MS + HOUR_MS,
      status_code_counts: { '502': 2, '503': 2 },
      fail_code_counts: { bad_gateway: 2, upstream_unavailable: 2 },
      sample_summary: 'Upstream error',
    },
  ],
  substitution_pairs: [
    {
      requested_model: 'gpt-4o-latest',
      response_model: 'gpt-4o-2025',
      resolved_model: 'gpt-4o-2025',
      calls: 30,
      share_pct: 60,
      matches_resolved: true,
    },
    {
      requested_model: 'sonnet-fast',
      response_model: 'haiku-mini',
      resolved_model: 'sonnet-3-7',
      calls: 20,
      share_pct: 40,
      matches_resolved: false,
    },
  ],
  ...overrides,
});

const createMockUsage = (
  telemetryData: AnalyticsTelemetryResponse | null,
  overrides: Partial<UseUsageAnalyticsReturn> = {}
): UseUsageAnalyticsReturn => {
  const sourceInfoMap = buildSourceInfoMap({});
  const base = {
    setActiveTab: vi.fn(),
    focusHint: null,
    clearFocusHint: vi.fn(),
    filters: { ...USAGE_ANALYTICS_DEFAULT_FILTERS },
    setFilters: vi.fn(),
    resetFilters: vi.fn(),
    clearFilter: vi.fn(),
    toggleFilterDimension: vi.fn(),
    metric: 'cost',
    effectiveMetric: 'cost',
    setMetric: vi.fn(),
    groupBy: 'total',
    setGroupBy: vi.fn(),
    compare: false,
    setCompare: vi.fn(),
    anatomyScope: 'all',
    setAnatomyScope: vi.fn(),
    keyComparisonView: 'table',
    setKeyComparisonView: vi.fn(),
    heatmapMetric: 'requestCount',
    setHeatmapMetric: vi.fn(),
    heatmapScaleMode: 'absolute',
    setHeatmapScaleMode: vi.fn(),
    advancedOpen: false,
    setAdvancedOpen: vi.fn(),
    tpsMode: 'exclude_ttft',
    setTpsMode: vi.fn(),
    perfDimension: 'model',
    setPerfDimension: vi.fn(),
    perfView: 'tps',
    setPerfView: vi.fn(),
    bounds: { fromMs: BASE_MS, toMs: BASE_MS + 2 * HOUR_MS },
    resolvedGranularity: 'hour',
    browserTimeZone: 'UTC',
    loading: false,
    isTransitioning: false,
    cubeDataStale: false,
    telemetryDataStale: false,
    heatmapDataStale: false,
    activeDataStale: false,
    analyticsSecurityScopeKey: 'scope',
    clientsLoading: false,
    telemetryLoading: false,
    apiKeyResolutionFailed: false,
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
      authFileMap: new Map([['auth-idx-1', { name: 'codex-primary.json', type: 'codex' }]]),
      channelByAuthIndex: new Map(),
      sourceInfoMap,
    },
    authFiles: ['codex-primary.json'],
    coverage: null,
    pricingUnavailable: false,
    comparisonPricingUnavailable: false,
    isCubeFiltered: false,
    isCubeDimensionFiltered: false,
    cube: null,
    cubeCompareMode: 'previous_span',
    cubeSource: null,
    filteredCubeRows: [],
    telemetryData,
    ...overrides,
  };
  return base as unknown as UseUsageAnalyticsReturn;
};

describe('StabilityTab workspace', () => {
  beforeEach(() => {
    mockNavigate.mockClear();
  });

  it('renders 4-tile stability summary strip, coverage banner, 6-lane chart toggle, failure & substitution drilldowns, and missing-model caption', () => {
    const telemetry = createTelemetryResponse();
    let renderer!: ReactTestRenderer;
    act(() => {
      renderer = create(<StabilityTab usage={createMockUsage(telemetry)} />);
    });

    const banner = renderer.root.findByProps({ 'data-testid': 'telemetry-coverage-banner' });
    expect(getText(banner)).not.toContain('usage_analytics.telemetry_sampled_badge');
    expect(getText(banner)).toContain('320');
    expect(getText(banner)).toContain('500');

    // Without retention truncation, sampled latency percentiles must not show a standalone banner on Stability tab
    act(() => {
      renderer.update(
        <StabilityTab
          usage={createMockUsage(
            createTelemetryResponse({
              coverage: { is_truncated_by_retention: false, retained_requests: 500, fact_requests: 500, retention_start_ms: null, missing_response_model_calls: 0 },
            })
          )}
        />
      );
    });
    expect(renderer.root.findAllByProps({ 'data-testid': 'telemetry-coverage-banner' })).toHaveLength(0);
    act(() => {
      renderer.update(<StabilityTab usage={createMockUsage(telemetry)} />);
    });
    const kpiGrid = renderer.root.findByProps({ 'data-testid': 'stability-kpi-grid' });
    const kpiText = getText(kpiGrid);
    expect(kpiText).toContain('90.0%');
    expect(kpiText).toContain('usage_analytics.stability_strip_failures_title');
    expect(kpiText).toContain('usage_analytics.telemetry_lane_429');
    expect(kpiText).toContain('codex · gpt-4o');
    expect(kpiText).toContain('usage_analytics.stability_strip_sub_title');

    const subCaption = renderer.root.findByProps({ 'data-testid': 'substitution-missing-model-caption' });
    expect(getText(subCaption)).toContain('14');

    const stabilitySummary = renderer.root.findByProps({ 'data-testid': 'stability-summary-bar' });
    expect(getText(stabilitySummary)).toContain('usage_analytics.telemetry_stability_summary');

    const lanesChartBefore = renderer.root
      .findByProps({ 'data-testid': 'stability-lanes-chart' })
      .findByType(EChartsView);
    expect(lanesChartBefore.props.option.series).toHaveLength(6);

    const chip499 = renderer.root.findByProps({ 'data-testid': 'stability-lane-chip-client_canceled_499' });
    expect(getText(chip499)).toContain('1');
    expect(String(chip499.props.className)).not.toContain('is-active');
    expect(String(chip499.props.className)).toContain('laneChipActive');
    act(() => {
      chip499.props.onClick();
    });
    const lanesChartAfter = renderer.root
      .findByProps({ 'data-testid': 'stability-lanes-chart' })
      .findByType(EChartsView);
    expect(lanesChartAfter.props.option.series).toHaveLength(5);

    // Failure group 0 has single fail_code -> drills with fail_code
    act(() => {
      renderer.root.findByProps({ 'data-testid': 'failure-group-drill-0' }).props.onClick();
    });
    const fg0Url = mockNavigate.mock.calls[mockNavigate.mock.calls.length - 1]?.[0] as string;
    const fg0Params = new URLSearchParams(fg0Url.split('?')[1]);
    expect(fg0Params.get('status')).toBe('failed');
    expect(fg0Params.get('model')).toBe('gpt-4o');
    expect(fg0Params.get('provider')).toBe('codex');
    expect(fg0Params.get('auth_file')).toBe('codex-primary.json');
    expect(fg0Params.get('fail_code')).toBe('rate_limited');

    // Failure group 1 has multiple fail_codes -> omits fail_code
    act(() => {
      renderer.root.findByProps({ 'data-testid': 'failure-group-drill-1' }).props.onClick();
    });
    const fg1Url = mockNavigate.mock.calls[mockNavigate.mock.calls.length - 1]?.[0] as string;
    const fg1Params = new URLSearchParams(fg1Url.split('?')[1]);
    expect(fg1Params.get('status')).toBe('failed');
    expect(fg1Params.has('fail_code')).toBe(false);

    // Substitution pairs sorted unexpected first -> sonnet-fast is index 0
    const subPanel = renderer.root.findByProps({ 'data-testid': 'substitution-pairs-panel' });
    expect(getText(subPanel)).toContain('usage_analytics.telemetry_substitution_expected_alias');
    expect(getText(subPanel)).toContain('usage_analytics.telemetry_substitution_mismatch');
    act(() => {
      renderer.root.findByProps({ 'data-testid': 'substitution-pair-drill-0' }).props.onClick();
    });
    const subUrl = mockNavigate.mock.calls[mockNavigate.mock.calls.length - 1]?.[0] as string;
    expect(new URLSearchParams(subUrl.split('?')[1]).get('model')).toBe('sonnet-fast');
  });

  it('shows calm healthy strip when there are zero failures, zero substitution anomalies, and full response-model coverage', () => {
    const telemetry = createTelemetryResponse({
      coverage: {
        fact_requests: 240,
        retained_requests: 240,
        retention_start_ms: null,
        is_truncated_by_retention: false,
        missing_response_model_calls: 0,
      },
      summary: {
        total_calls: 240,
        failed_calls: 0,
        success_rate: 100,
        latency: { samples: 240, sampled: false, min: 150, avg: 300, max: 900, p50: 280, p95: 700 },
        ttft: { samples: 240, sampled: false, min: 50, avg: 100, max: 300, p50: 95, p95: 220 },
        tps: { samples: 240, sampled: false, min: 30, avg: 60, max: 95, p50: 58, p95: 88 },
      },
      buckets: [],
      failure_groups: [],
      substitution_pairs: [
        {
          requested_model: 'gpt-4o-latest',
          response_model: 'gpt-4o-2025',
          resolved_model: 'gpt-4o-2025',
          calls: 240,
          share_pct: 100,
          matches_resolved: true,
        },
      ],
    });
    let renderer!: ReactTestRenderer;
    act(() => {
      renderer = create(<StabilityTab usage={createMockUsage(telemetry)} />);
    });

    const kpiText = getText(renderer.root.findByProps({ 'data-testid': 'stability-kpi-grid' }));
    expect(kpiText).toContain('100.0%');
    expect(kpiText).toContain('usage_analytics.stability_strip_all_clear');
    expect(kpiText).toContain('usage_analytics.stability_strip_no_affected');
    expect(kpiText).toContain('usage_analytics.stability_strip_sub_clean');
  });

  it('qualifies incomplete response-model coverage, caps server-bounded group counts, and exports both stability datasets to CSV', () => {
    const cappedGroups = Array.from({ length: 64 }, (_, idx) => ({
      model: `m-${idx}`,
      provider: 'codex',
      credential: '-',
      calls: 1,
      share_pct: 1.5,
      latest_timestamp_ms: BASE_MS,
      status_code_counts: { '500': 1 },
      fail_code_counts: { server_error: 1 },
    }));
    const unobservedTelemetry = createTelemetryResponse({
      coverage: {
        fact_requests: 100,
        retained_requests: 100,
        retention_start_ms: null,
        is_truncated_by_retention: false,
        missing_response_model_calls: 25,
      },
      failure_groups: cappedGroups,
      substitution_pairs: [],
    });
    let renderer!: ReactTestRenderer;
    act(() => {
      renderer = create(<StabilityTab usage={createMockUsage(unobservedTelemetry)} />);
    });
    const affectedText = getText(
      renderer.root.findByProps({ 'data-testid': 'stability-summary-affected' })
    );
    expect(affectedText).toContain('64+');
    const subText = getText(
      renderer.root.findByProps({ 'data-testid': 'stability-summary-substitutions' })
    );
    expect(subText).toContain('usage_analytics.stability_strip_sub_unobserved count=25');
    expect(subText).not.toContain('usage_analytics.stability_strip_sub_clean');

    // Partial coverage: observed pairs match, but missing response models remain qualified
    act(() => {
      renderer.update(
        <StabilityTab
          usage={createMockUsage(
            createTelemetryResponse({
              coverage: {
                fact_requests: 100,
                retained_requests: 100,
                retention_start_ms: null,
                is_truncated_by_retention: false,
                missing_response_model_calls: 12,
              },
              substitution_pairs: [
                {
                  requested_model: 'gpt-4o-latest',
                  response_model: 'gpt-4o-2025',
                  resolved_model: 'gpt-4o-2025',
                  calls: 88,
                  share_pct: 100,
                  matches_resolved: true,
                },
              ],
            })
          )}
        />
      );
    });
    const partialSubText = getText(
      renderer.root.findByProps({ 'data-testid': 'stability-summary-substitutions' })
    );
    expect(partialSubText).toContain('usage_analytics.stability_strip_sub_partial count=12');
    expect(partialSubText).not.toContain('usage_analytics.stability_strip_sub_clean');

    // 100 capped expected pairs with 0 missing response models still qualifies clean state
    const cappedExpectedPairs = Array.from({ length: 100 }, (_, idx) => ({
      requested_model: `req-${idx}`,
      response_model: `res-${idx}`,
      resolved_model: `res-${idx}`,
      calls: 1,
      share_pct: 1,
      matches_resolved: true,
    }));
    act(() => {
      renderer.update(
        <StabilityTab
          usage={createMockUsage(
            createTelemetryResponse({
              coverage: {
                fact_requests: 100,
                retained_requests: 100,
                retention_start_ms: null,
                is_truncated_by_retention: false,
                missing_response_model_calls: 0,
              },
              substitution_pairs: cappedExpectedPairs,
            })
          )}
        />
      );
    });
    const cappedSubText = getText(
      renderer.root.findByProps({ 'data-testid': 'stability-summary-substitutions' })
    );
    expect(cappedSubText).toContain('100+');
    expect(cappedSubText).toContain('usage_analytics.stability_strip_sub_capped cap=100');
    expect(cappedSubText).not.toContain('usage_analytics.stability_strip_sub_clean');
    // Mixed Stability CSV includes BOTH failure_group and substitution_pair sections
    const csv = buildUsageAnalyticsCsvExport({
      activeTab: 'stability',
      timeline: [],
      modelRows: [],
      apiKeyRows: [],
      credentialRows: [],
      providerRows: [],
      heatmap: [],
      telemetry: createTelemetryResponse(),
      timeRange: 'today',
    });
    expect(csv).not.toBeNull();
    expect(csv?.filename).toBe('usage-analytics-stability-today.csv');
    expect(csv?.rowCount).toBe(4);
    expect(csv?.content).toContain('failure_group,gpt-4o,codex');
    expect(csv?.content).toContain('substitution_pair,sonnet-fast');
  });

  it('distinguishes variant suffix normalizations, collapses lists to top 10, and guards stale/sentinel drilldowns', () => {
    const failureGroups = Array.from({ length: 12 }, (_, idx) => ({
      model: `model-${idx}`,
      provider: 'codex',
      credential: '-',
      calls: 12 - idx,
      share_pct: 8.3,
      latest_timestamp_ms: BASE_MS + HOUR_MS,
      status_code_counts: { '502': 1 },
      fail_code_counts: { bad_gateway: 1 },
      sample_summary: 'Upstream error',
    }));
    const substitutionPairs = Array.from({ length: 12 }, (_, idx) => ({
      requested_model: `req-${idx}`,
      response_model: `res-${idx}`,
      resolved_model: `resolved-${idx}`,
      calls: 12 - idx,
      share_pct: 8.3,
      matches_resolved: false,
      is_variant_suffix: true,
    }));
    const telemetry = createTelemetryResponse({
      failure_groups: failureGroups,
      substitution_pairs: substitutionPairs,
    });
    let renderer!: ReactTestRenderer;
    act(() => {
      renderer = create(<StabilityTab usage={createMockUsage(telemetry)} />);
    });

    expect(renderer.root.findAllByProps({ 'data-testid': 'failure-group-row-10' })).toHaveLength(0);
    act(() => {
      renderer.root.findByProps({ 'data-testid': 'failure-groups-expand-toggle' }).props.onClick();
    });
    expect(renderer.root.findAllByProps({ 'data-testid': 'failure-group-row-11' })).toHaveLength(1);

    expect(renderer.root.findAllByProps({ 'data-testid': 'substitution-pair-row-10' })).toHaveLength(0);
    act(() => {
      renderer.root.findByProps({ 'data-testid': 'substitution-expand-toggle' }).props.onClick();
    });
    expect(renderer.root.findAllByProps({ 'data-testid': 'substitution-pair-row-11' })).toHaveLength(1);

    // Anomalies-only toggle shows reassuring empty state when all pairs are variant suffixes
    act(() => {
      renderer.root.findByProps({ 'data-testid': 'substitution-anomalies-toggle' }).props.onClick();
    });
    expect(
      getText(renderer.root.findByProps({ 'data-testid': 'substitution-no-anomalies' }))
    ).toContain('usage_analytics.telemetry_sub_no_anomalies');

    // Stale data disables failure & substitution drilldowns
    act(() => {
      renderer.update(
        <StabilityTab
          usage={createMockUsage(createTelemetryResponse(), {
            telemetryDataStale: true,
          })}
        />
      );
    });
    expect(renderer.root.findByProps({ 'data-testid': 'failure-group-drill-0' }).props.disabled).toBe(true);
    expect(renderer.root.findByProps({ 'data-testid': 'substitution-pair-drill-0' }).props.disabled).toBe(true);

    // Sentinel apiKeyHash disables drilldowns
    act(() => {
      renderer.update(
        <StabilityTab
          usage={createMockUsage(createTelemetryResponse(), {
            filters: {
              ...USAGE_ANALYTICS_DEFAULT_FILTERS,
              apiKeyHash: '__no_matching_api_key_id__',
            },
          })}
        />
      );
    });
    expect(renderer.root.findByProps({ 'data-testid': 'failure-group-drill-0' }).props.disabled).toBe(true);
    expect(renderer.root.findByProps({ 'data-testid': 'substitution-pair-drill-0' }).props.disabled).toBe(true);
  });

  it('shows cold-load skeletons when telemetry is initially loading', () => {
    let renderer!: ReactTestRenderer;
    act(() => {
      renderer = create(
        <StabilityTab
          usage={createMockUsage(null, {
            telemetryLoading: true,
            telemetryError: '',
            isTransitioning: false,
          })}
        />
      );
    });
    expect(renderer.root.findByProps({ 'data-testid': 'stability-kpi-skeleton' })).toBeDefined();
    expect(renderer.root.findByProps({ 'data-testid': 'stability-chart-skeleton' })).toBeDefined();
    expect(renderer.root.findByProps({ 'data-testid': 'stability-table-skeleton' })).toBeDefined();
  });

  it('assigns semantic tones to 429/499/5xx status chips and collapses long-tail status codes into +N overflow pill', () => {
    const telemetry = createTelemetryResponse({
      failure_groups: [
        {
          model: 'gemini-4-neon-xhigh',
          provider: 'gemini',
          credential: 'ee4b573352128be5',
          calls: 1573,
          share_pct: 49.5,
          latest_timestamp_ms: BASE_MS + HOUR_MS,
          status_code_counts: { '429': 593, '499': 562, '503': 412, '524': 55, '502': 6 },
          fail_code_counts: {},
          sample_summary: 'context canceled',
        },
      ],
    });
    let renderer!: ReactTestRenderer;
    act(() => {
      renderer = create(<StabilityTab usage={createMockUsage(telemetry)} />);
    });

    const row0 = renderer.root.findByProps({ 'data-testid': 'failure-group-row-0' });
    const chips = row0.findAll((node) => typeof node.props['data-tone'] === 'string');
    expect(chips.map((c) => [c.props['data-tone'], getText(c)])).toEqual([
      ['warn', '429×593'],
      ['canceled', '499×562'],
      ['danger', '503×412'],
    ]);
    const overflow = row0.findByProps({ 'data-testid': 'failure-reason-overflow' });
    expect(overflow.type).toBe('button');
    expect(overflow.props['aria-expanded']).toBe(false);
    expect(getText(overflow)).toBe('+2');
    expect(overflow.props.title).toContain('524');
    expect(overflow.props.title).toContain('502');

    // Clicking the +2 button expands all hidden status chips in-place for keyboard/touch access
    act(() => {
      overflow.props.onClick();
    });
    const expandedChips = row0.findAll((node) => typeof node.props['data-tone'] === 'string');
    expect(expandedChips).toHaveLength(5);
    expect(row0.findByProps({ 'data-testid': 'failure-reason-overflow' }).props['aria-expanded']).toBe(true);
  });
});
