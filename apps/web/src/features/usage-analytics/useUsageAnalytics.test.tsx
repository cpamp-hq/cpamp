import { useEffect } from 'react';
import { MemoryRouter, useLocation, useNavigate } from 'react-router-dom';
import { act, create, type ReactTestRenderer } from 'react-test-renderer';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import {
  useMonitoringAnalytics,
  type UseMonitoringAnalyticsParams,
  type UseMonitoringAnalyticsReturn,
} from '@/features/monitoring/hooks/useMonitoringAnalytics';
import type {
  ApiKeyAlias,
  MonitoringAnalyticsApiKeyStatRow,
  MonitoringAnalyticsCoverage,
  MonitoringAnalyticsProviderStatRow,
  MonitoringAnalyticsResponse,
} from '@/services/api/usageService';
import { USAGE_ANALYTICS_DEFAULT_FILTERS } from './usageAnalyticsModel';
import { USAGE_ANALYTICS_UI_STATE_STORAGE_KEY } from './usageAnalyticsUiState';
import { useUsageAnalytics } from './useUsageAnalytics';

vi.mock('@/features/monitoring/hooks/useMonitoringAnalytics', () => ({
  useMonitoringAnalytics: vi.fn(),
}));

const usageDataMocks = vi.hoisted(() => ({
  apiKeyAliases: [] as ApiKeyAlias[],
  apiKeyAliasesLoaded: true as boolean | undefined,
  apiKeyAliasesError: false,
}));

vi.mock('@/features/monitoring/hooks/useUsageData', () => ({
  useUsageData: () => ({
    apiKeyAliases: usageDataMocks.apiKeyAliases,
    apiKeyAliasesLoaded: usageDataMocks.apiKeyAliasesLoaded,
    apiKeyAliasesError: usageDataMocks.apiKeyAliasesError,
    loadApiKeyAliases: vi.fn(),
  }),
}));

const monitoringMetaMocks = vi.hoisted(() => ({
  load: vi.fn(),
}));

vi.mock('@/features/monitoring/services/monitoringMetaService', () => ({
  loadMonitoringMetaPayload: monitoringMetaMocks.load,
}));

const authMocks = vi.hoisted(() => ({ apiBase: 'https://a.test', managementKey: 'key-a' }));

vi.mock('@/stores', () => ({
  useConfigStore: (selector: (state: { config: null }) => unknown) => selector({ config: null }),
  useAuthStore: (selector: (state: { apiBase: string; managementKey: string }) => unknown) =>
    selector(authMocks),
}));

const useMonitoringAnalyticsMock = vi.mocked(useMonitoringAnalytics);

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const emptyAnalyticsResponse = {
  generated_at_ms: 1,
  granularity: 'hour',
};
const archivedCoverage: MonitoringAnalyticsCoverage = {
  scope: 'time_range',
  mode: 'raw',
  raw_complete: true,
  core_aggregate_used: false,
  raw_event_count: 10,
  raw_deleted_event_count: 0,
  min_deleted_timestamp_ms: 0,
  max_deleted_timestamp_ms: 0,
  fidelity_limitations: [],
};
const HOUR_MS = 60 * 60 * 1000;

const createApiKeyStatRow = (
  overrides: Partial<MonitoringAnalyticsApiKeyStatRow> = {}
): MonitoringAnalyticsApiKeyStatRow => ({
  id: 'key-a',
  api_key_hash: 'key-a',
  calls: 6,
  success_calls: 6,
  failure_calls: 0,
  success_rate: 1,
  input_tokens: 600,
  output_tokens: 0,
  cached_tokens: 0,
  cache_read_tokens: 0,
  cache_creation_tokens: 0,
  total_tokens: 600,
  cost: 0.6,
  average_latency_ms: null,
  last_seen_ms: 1,
  ...overrides,
});

const localHourStartMs = (timestampMs: number) => {
  const date = new Date(timestampMs);
  date.setMinutes(0, 0, 0);
  return date.getTime();
};

describe('useUsageAnalytics request orchestration', () => {
  let renderer: ReactTestRenderer | null = null;
  let latestResult: ReturnType<typeof useUsageAnalytics> | null = null;
  const deferred = <T,>() => {
    let resolve!: (value: T) => void;
    let reject!: (reason?: unknown) => void;
    const promise = new Promise<T>((yes, no) => {
      resolve = yes;
      reject = no;
    });
    return { promise, resolve, reject };
  };
  let selectorError = '';
  let credentialTimelineError = '';
  let credentialTimelineLoading = false;
  let emptyAuxiliarySnapshot = false;
  let auxiliaryScopeStale = false;
  let apiKeyTimelineAvailable = true;
  let mainTimelineBucketCalls = 5;
  let mainCoverage: MonitoringAnalyticsCoverage = archivedCoverage;
  let heatmapDateResponses: Record<string, MonitoringAnalyticsResponse> = {};
  let apiKeyStats: MonitoringAnalyticsApiKeyStatRow[] = [createApiKeyStatRow()];
  let credentialStats: NonNullable<MonitoringAnalyticsResponse['credential_stats']> = [
    {
      id: 'credential-a.json',
      auth_file_snapshot: 'credential-a.json',
      auth_index: 'auth-a',
      calls: 10,
      success_calls: 9,
      failure_calls: 1,
      success_rate: 0.9,
      input_tokens: 100,
      output_tokens: 50,
      cached_tokens: 0,
      cache_read_tokens: 0,
      cache_creation_tokens: 0,
      total_tokens: 150,
      cost: 1,
      average_latency_ms: 100,
      last_seen_ms: 1,
    },
  ];
  let providerStats: MonitoringAnalyticsProviderStatRow[] | undefined;
  const mainRefresh = vi.fn();
  const selectorRefresh = vi.fn();
  const auxiliaryRefresh = vi.fn();

  const resultFor = (params: UseMonitoringAnalyticsParams): UseMonitoringAnalyticsReturn => {
    const selectors = Boolean(params.include?.filter_selectors);
    const main = Boolean(params.include?.summary);
    const credentialTimeline = Boolean(params.include?.credential_timeline);
    const apiKeyTimeline = Boolean(params.include?.api_key_timeline);
    const heatmapOnly = Boolean(params.include?.heatmap && !main);
    const mainTimelineStartMs =
      typeof params.fromMs === 'number' ? localHourStartMs(params.fromMs) : 0;
    let heatmapDateScope = '';
    if (heatmapOnly && params.dataScopeKey) {
      const parsed: unknown = JSON.parse(params.dataScopeKey);
      if (parsed && typeof parsed === 'object' && 'date' in parsed) {
        const dateObj = parsed.date;
        if (dateObj && typeof dateObj === 'object' && 'key' in dateObj && typeof dateObj.key === 'string') {
          heatmapDateScope = dateObj.key;
        }
      }
    }
    const mainData = params.include?.credential_stats
      ? {
          ...emptyAnalyticsResponse,
          coverage: mainCoverage,
          credential_stats: credentialStats,
        }
      : params.include?.api_key_stats
        ? {
            ...emptyAnalyticsResponse,
            coverage: mainCoverage,
            timeline: [
              {
                bucket_ms: mainTimelineStartMs,
                label: '00:00',
                calls: mainTimelineBucketCalls,
                tokens: mainTimelineBucketCalls * 100,
                success: mainTimelineBucketCalls,
                failure: 0,
              },
              {
                bucket_ms: mainTimelineStartMs + 2 * HOUR_MS,
                label: '01:00',
                calls: mainTimelineBucketCalls,
                tokens: mainTimelineBucketCalls * 100,
                success: mainTimelineBucketCalls,
                failure: 0,
              },
            ],
            api_key_stats: apiKeyStats,
            ...(providerStats ? { provider_stats: providerStats } : {}),
          }
        : { ...emptyAnalyticsResponse, coverage: mainCoverage };
    return {
      enabled: Boolean(params.fromMs && params.toMs),
      loading: credentialTimeline ? credentialTimelineLoading : false,
      error: selectors ? selectorError : credentialTimeline ? credentialTimelineError : '',
      data: emptyAuxiliarySnapshot && !main && !selectors
        ? emptyAnalyticsResponse
        : selectors
        ? selectorError
          ? null
          : {
              ...emptyAnalyticsResponse,
              filter_options: {
                models: ['gpt-a'],
                api_key_hashes: ['key-a'],
                providers: ['codex'],
                auth_files: ['account.json'],
              },
            }
        : main
          ? mainData
          : apiKeyTimeline && apiKeyTimelineAvailable
            ? {
                ...emptyAnalyticsResponse,
                api_key_timeline: [
                  {
                    api_key_hash: 'key-a',
                    bucket_ms: mainTimelineStartMs,
                    calls: 2,
                    tokens: 200,
                    success: 2,
                    failure: 0,
                  },
                  {
                    api_key_hash: 'key-a',
                    bucket_ms: mainTimelineStartMs + 2 * HOUR_MS,
                    calls: 4,
                    tokens: 400,
                    success: 4,
                    failure: 0,
                  },
                ],
              }
            : credentialTimeline && !credentialTimelineError && !credentialTimelineLoading
              ? {
                  ...emptyAnalyticsResponse,
                  credential_timeline: [
                    {
                      id: 'credential-a.json',
                      auth_file_snapshot: 'credential-a.json',
                      bucket_ms: 1,
                      calls: 10,
                      tokens: 150,
                      success: 9,
                      failure: 1,
                    },
                  ],
                }
              : heatmapOnly && heatmapDateScope && heatmapDateResponses[heatmapDateScope]
                ? heatmapDateResponses[heatmapDateScope]
                : null,
      dataStale: !main && !selectors && auxiliaryScopeStale,
      lastRefreshedAt: null,
      serviceBase: 'http://manager.local',
      unavailableReason: '',
      refresh: selectors ? selectorRefresh : main ? mainRefresh : auxiliaryRefresh,
    };
  };

  const lastParams = (predicate: (params: UseMonitoringAnalyticsParams) => boolean) => {
    const calls = useMonitoringAnalyticsMock.mock.calls.map(([params]) => params).filter(predicate);
    return calls[calls.length - 1];
  };

  function Harness() {
    const result = useUsageAnalytics();
    useEffect(() => {
      latestResult = result;
    }, [result]);
    return null;
  }

  let latestLocationSearch = '';
  let navigateTo: ((to: string | { pathname: string; search?: string }) => void) | null = null;
  function LocationBridge() {
    const navigate = useNavigate();
    const location = useLocation();
    useEffect(() => {
      latestLocationSearch = location.search;
      navigateTo = (to: string | { pathname: string; search?: string }) => navigate(to);
    }, [location.search, navigate]);
    return null;
  }

  const stubLocalStorage = (initial: Record<string, string> = {}) => {
    const store = new Map<string, string>(Object.entries(initial));
    vi.stubGlobal('window', {
      localStorage: {
        getItem: (key: string) => store.get(key) ?? null,
        setItem: (key: string, value: string) => {
          store.set(key, value);
        },
        removeItem: (key: string) => {
          store.delete(key);
        },
      },
    });
    return store;
  };

  beforeEach(() => {
    // Pin the wall clock to local noon so the default "today" range always
    // spans at least three hourly buckets regardless of runner timezone or
    // UTC midnight timing.
    vi.useFakeTimers({
      toFake: ['Date'],
      now: new Date(2026, 5, 15, 12, 0, 0, 0),
    });
    authMocks.apiBase = 'https://a.test';
    authMocks.managementKey = 'key-a';
    usageDataMocks.apiKeyAliases = [];
    usageDataMocks.apiKeyAliasesLoaded = true;
    usageDataMocks.apiKeyAliasesError = false;
    latestLocationSearch = '';
    navigateTo = null;
    selectorError = '';
    credentialTimelineError = '';
    credentialTimelineLoading = false;
    emptyAuxiliarySnapshot = false;
    auxiliaryScopeStale = false;
    apiKeyTimelineAvailable = true;
    mainCoverage = archivedCoverage;
    heatmapDateResponses = {};
    mainTimelineBucketCalls = 5;
    apiKeyStats = [createApiKeyStatRow()];
    credentialStats = [
      {
        id: 'credential-a.json',
        auth_file_snapshot: 'credential-a.json',
        auth_index: 'auth-a',
        calls: 10,
        success_calls: 9,
        failure_calls: 1,
        success_rate: 0.9,
        input_tokens: 100,
        output_tokens: 50,
        cached_tokens: 0,
        cache_read_tokens: 0,
        cache_creation_tokens: 0,
        total_tokens: 150,
        cost: 1,
        average_latency_ms: 100,
        last_seen_ms: 1,
      },
    ];
    providerStats = undefined;
    latestResult = null;
    mainRefresh.mockReset();
    selectorRefresh.mockReset();
    auxiliaryRefresh.mockReset();
    monitoringMetaMocks.load.mockReset().mockResolvedValue({
      authFiles: [],
      authFilesLoaded: true,
      channels: [],
      channelsLoaded: true,
      error: '',
    });
    useMonitoringAnalyticsMock.mockReset();
    useMonitoringAnalyticsMock.mockImplementation(resultFor);
  });

  afterEach(async () => {
    await act(async () => {
      renderer?.unmount();
    });
    renderer = null;
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  const renderHook = async (initialEntry = '/usage-analytics') => {
    await act(async () => {
      renderer?.unmount();
      renderer = create(
        <MemoryRouter initialEntries={[initialEntry]}>
          <Harness />
          <LocationBridge />
        </MemoryRouter>
      );
      await Promise.resolve();
    });
  };

  it('uses a tab-scoped main request and a tab-independent selector request', async () => {
    await renderHook();

    const overview = lastParams((params) => Boolean(params.include?.summary));
    const selectors = lastParams((params) => Boolean(params.include?.filter_selectors));
    expect(overview?.include).toEqual({
      summary: true,
      summary_profile: 'compact',
      summary_percentiles: true,
      summary_comparison: true,
      timeline: true,
      model_stats: true,
      channel_share: true,
      provider_stats: true,
      api_key_stats: true,
      anomaly_points: true,
      granularity: 'hour',
    });
    expect(JSON.parse(overview?.dataScopeKey ?? '{}')).toMatchObject({ activeTab: 'overview' });
    expect(selectors?.include).toEqual({ filter_options: true, filter_selectors: true });
    expect(JSON.parse(selectors?.dataScopeKey ?? '{}')).not.toHaveProperty('activeTab');
    expect(latestResult?.filterOptions).toMatchObject({
      models: ['gpt-a'],
      api_key_hashes: ['key-a'],
    });

    const selectorScope = selectors?.dataScopeKey;
    await act(async () => {
      latestResult?.setActiveTab('heatmap');
    });

    const heatmap = lastParams((params) => Boolean(params.include?.summary));
    const selectorsAfterTab = lastParams((params) => Boolean(params.include?.filter_selectors));
    expect(heatmap?.include).toEqual({
      summary: true,
      summary_profile: 'compact',
      heatmap: true,
      granularity: 'hour',
    });
    expect(JSON.parse(heatmap?.dataScopeKey ?? '{}')).toMatchObject({ activeTab: 'heatmap' });
    expect(selectorsAfterTab?.dataScopeKey).toBe(selectorScope);
  });

  it('fills missing buckets in the main usage timeline from the active range', async () => {
    await renderHook();

    const overview = lastParams((params) => Boolean(params.include?.summary));
    expect(typeof overview?.fromMs).toBe('number');
    const firstBucketMs = localHourStartMs(overview?.fromMs as number);

    expect(latestResult?.timeline.slice(0, 3).map((point) => point.bucketMs)).toEqual([
      firstBucketMs,
      firstBucketMs + HOUR_MS,
      firstBucketMs + 2 * HOUR_MS,
    ]);
    expect(latestResult?.timeline[1]).toMatchObject({
      requestCount: 0,
      totalTokens: 0,
      successCount: 0,
      failureCount: 0,
      averageLatencyMs: null,
      p95LatencyMs: null,
      p95TtftMs: null,
    });
  });

  it('loads exact timeline buckets for the visible client keys on overview and trends', async () => {
    await renderHook();

    const apiKeyTimeline = lastParams((params) => Boolean(params.include?.api_key_timeline));
    expect(apiKeyTimeline?.include).toEqual({ granularity: 'hour', api_key_timeline: true });
    expect(apiKeyTimeline?.filters).toMatchObject({ api_key_hashes: ['key-a'] });
    expect(JSON.parse(apiKeyTimeline?.dataScopeKey ?? '{}')).toMatchObject({
      activeTab: 'overview',
      apiKeyHashes: ['key-a'],
    });
    expect(
      latestResult?.apiKeyTrendSeries[0].points.slice(0, 3).map((point) => point.value)
    ).toEqual([2, 0, 4]);

    await act(async () => {
      latestResult?.setActiveTab('trends');
      await Promise.resolve();
    });

    const trendsTimeline = lastParams((params) => Boolean(params.include?.api_key_timeline));
    expect(JSON.parse(trendsTimeline?.dataScopeKey ?? '{}')).toMatchObject({
      activeTab: 'trends',
      apiKeyHashes: ['key-a'],
    });
  });

  it('never uses fallback API key IDs for default selections or timeline requests', async () => {
    apiKeyStats = [
      createApiKeyStatRow({
        id: 'unknown-client-api-key:missing-client-key',
        api_key_hash: '',
      }),
      createApiKeyStatRow({ id: 'real-key-row', api_key_hash: ' real-key-hash ' }),
    ];
    await renderHook();

    const overviewTimeline = lastParams((params) => Boolean(params.include?.api_key_timeline));
    expect(overviewTimeline?.filters).toMatchObject({ api_key_hashes: ['real-key-hash'] });
    expect(latestResult?.selectedApiKey?.apiKeyHash).toBe('real-key-hash');

    await act(async () => {
      latestResult?.setActiveTab('apiKeys');
      await Promise.resolve();
    });

    const selectedTimeline = lastParams(
      (params) => Boolean(params.include?.timeline) && !params.include?.summary
    );
    expect(selectedTimeline?.filters).toMatchObject({ api_key_hashes: ['real-key-hash'] });

    await act(async () => {
      latestResult?.setSelectedApiKeyHash('unknown-client-api-key:missing-client-key');
      await Promise.resolve();
    });

    const fallbackSelectionTimeline = lastParams(
      (params) => Boolean(params.include?.timeline) && !params.include?.summary
    );
    expect(fallbackSelectionTimeline?.filters).toMatchObject({ api_key_hashes: ['real-key-hash'] });
    expect(latestResult?.selectedApiKey?.apiKeyHash).toBe('real-key-hash');
  });

  it('uses only real API keys for exact trend series while keeping a leading fallback rank row', async () => {
    apiKeyStats = [
      createApiKeyStatRow({
        id: 'unknown-client-api-key:missing-client-key',
        api_key_hash: '',
        calls: 100,
        cost: 100,
      }),
      ...['key-a', 'key-b', 'key-c', 'key-d'].map((apiKeyHash, index) =>
        createApiKeyStatRow({
          id: apiKeyHash,
          api_key_hash: apiKeyHash,
          calls: 10 - index,
          cost: 10 - index,
        })
      ),
    ];

    await renderHook();

    const apiKeyTimeline = lastParams((params) => Boolean(params.include?.api_key_timeline));
    expect(latestResult?.apiKeyRows[0].id).toBe('unknown-client-api-key:missing-client-key');
    expect(apiKeyTimeline?.filters).toMatchObject({
      api_key_hashes: ['key-a', 'key-b', 'key-c', 'key-d'],
    });
    expect(latestResult?.apiKeyTrendSeries.map((series) => series.id)).toEqual([
      'key-a',
      'key-b',
      'key-c',
      'key-d',
    ]);
    expect(
      latestResult?.apiKeyTrendSeries[0].points.slice(0, 3).map((point) => point.value)
    ).toEqual([2, 0, 4]);
  });

  it('does not approximate fallback-only API key rows as trend series', async () => {
    apiKeyStats = [
      createApiKeyStatRow({
        id: 'unknown-client-api-key:missing-client-key',
        api_key_hash: '',
        calls: 100,
        cost: 100,
      }),
    ];
    apiKeyTimelineAvailable = false;

    await renderHook();

    expect(latestResult?.apiKeyRows).toHaveLength(1);
    expect(latestResult?.apiKeyRows[0].id).toBe('unknown-client-api-key:missing-client-key');
    expect(latestResult?.apiKeyTrendSeries).toEqual([]);
  });

  it('uses complete API key totals for approximate trend shares while hiding fallback rows', async () => {
    apiKeyStats = [
      createApiKeyStatRow({
        id: 'unknown-client-api-key:missing-client-key',
        api_key_hash: '',
        calls: 90,
      }),
      createApiKeyStatRow({
        id: 'real-key-row',
        api_key_hash: 'real-key-hash',
        calls: 10,
      }),
    ];
    mainTimelineBucketCalls = 50;
    apiKeyTimelineAvailable = false;

    await renderHook();

    expect(latestResult?.apiKeyRows.map((row) => row.id)).toEqual([
      'unknown-client-api-key:missing-client-key',
      'real-key-hash',
    ]);
    expect(latestResult?.apiKeyTrendSeries.map((series) => series.id)).toEqual(['real-key-hash']);
    expect(
      latestResult?.apiKeyTrendSeries[0].points.slice(0, 3).map((point) => point.value)
    ).toEqual([5, 0, 5]);
  });

  it('omits an initial fallback API key filter from analytics requests', async () => {
    await renderHook('/usage-analytics?api_key_hash=unknown-client-api-key%3Alegacy-filter');

    const main = lastParams((params) => Boolean(params.include?.summary));
    expect(main?.filters).not.toHaveProperty('api_key_hashes');
  });

  it('keeps a fallback-only aggregate visible without enabling a key timeline request', async () => {
    apiKeyStats = [
      createApiKeyStatRow({
        id: 'unknown-client-api-key:missing-client-key',
        api_key_hash: '',
      }),
    ];
    await renderHook();

    const selectedTimeline = lastParams(
      (params) => Boolean(params.include?.timeline) && !params.include?.summary
    );
    expect(latestResult?.selectedApiKey?.id).toBe('unknown-client-api-key:missing-client-key');
    expect(selectedTimeline?.fromMs).toBeUndefined();
    expect(selectedTimeline?.toMs).toBeUndefined();
    expect(selectedTimeline?.filters).not.toHaveProperty('api_key_hashes');
  });

  it('does not couple selector failures to the main page error and refreshes both requests', async () => {
    selectorError = 'selector failed';
    await renderHook();

    expect(latestResult?.error).toBe('');
    expect(latestResult?.filterOptions).toBeUndefined();

    act(() => {
      latestResult?.refresh();
    });
    expect(mainRefresh).toHaveBeenCalledTimes(1);
    expect(selectorRefresh).toHaveBeenCalledTimes(1);
  });

  it('loads only the selected credential timeline after the credential ranking', async () => {
    await renderHook();

    await act(async () => {
      latestResult?.setActiveTab('credentials');
      await Promise.resolve();
    });

    const credentials = lastParams((params) => Boolean(params.include?.credential_stats));
    expect(credentials?.include).toEqual({
      summary: true,
      summary_profile: 'compact',
      credential_stats: true,
      granularity: 'hour',
    });

    const timeline = lastParams((params) => Boolean(params.include?.credential_timeline));
    expect(timeline?.include).toEqual({ granularity: 'hour', credential_timeline: true });
    expect(timeline?.filters).toMatchObject({ credential_ids: ['credential-a.json'] });
    expect(JSON.parse(timeline?.dataScopeKey ?? '{}')).toMatchObject({
      activeTab: 'credentials',
      selectedCredentialID: 'credential-a.json',
    });
    expect(latestResult?.credentialTrendSeries).toHaveLength(1);
    expect(latestResult?.timeline).toEqual([]);
  });

  it('exposes selected credential timeline loading and error states', async () => {
    credentialTimelineLoading = true;
    await renderHook();

    await act(async () => {
      latestResult?.setActiveTab('credentials');
      await Promise.resolve();
    });
    expect(latestResult?.credentialTrendLoading).toBe(true);
    expect(latestResult?.credentialTrendError).toBe('');

    credentialTimelineLoading = false;
    credentialTimelineError = 'timeline failed';
    await act(async () => {
      renderer?.update(
        <MemoryRouter initialEntries={['/usage-analytics']}>
          <Harness />
        </MemoryRouter>
      );
      await Promise.resolve();
    });
    expect(latestResult?.credentialTrendLoading).toBe(false);
    expect(latestResult?.credentialTrendError).toBe('timeline failed');
    expect(latestResult?.credentialRows).toHaveLength(1);
  });

  it('retains last-good metadata when a manual metadata refresh partially fails', async () => {
    monitoringMetaMocks.load.mockResolvedValueOnce({
      authFiles: [
        {
          name: 'credential-a.json',
          auth_index: 'auth-a',
          account: 'retained@example.com',
          provider: 'codex',
        },
      ],
      authFilesLoaded: true,
      channels: [
        {
          key: 'retained:0',
          name: 'retained-channel',
          baseUrl: 'https://retained.test',
          host: 'retained.test',
          disabled: false,
          authIndices: ['auth-a'],
          modelNames: [],
        },
      ],
      channelsLoaded: true,
      error: '',
    });

    await renderHook();
    await act(async () => {
      latestResult?.setActiveTab('credentials');
      await Promise.resolve();
    });
    expect(latestResult?.credentialRows[0]).toMatchObject({
      label: 'credential-a.json',
      account: 'retained@example.com',
      provider: 'codex',
      authIndex: 'auth-a',
    });

    monitoringMetaMocks.load.mockResolvedValueOnce({
      authFiles: [],
      authFilesLoaded: false,
      channels: [],
      channelsLoaded: false,
      error: 'meta offline',
    });
    await act(async () => {
      latestResult?.refresh();
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(latestResult?.credentialRows[0]).toMatchObject({
      label: 'credential-a.json',
      account: 'retained@example.com',
      provider: 'codex',
      authIndex: 'auth-a',
    });
    expect(latestResult?.error).toBe('meta offline');
  });

  it('keeps loaded credential labels when a same-connection metadata refresh throws', async () => {
    monitoringMetaMocks.load.mockResolvedValueOnce({
      authFiles: [
        {
          name: 'kept-credential.json',
          auth_index: 'auth-a',
          account: 'kept@example.com',
          provider: 'codex',
        },
      ],
      authFilesLoaded: true,
      channels: [],
      channelsLoaded: true,
      error: '',
    });
    monitoringMetaMocks.load.mockResolvedValue({
      authFiles: [],
      authFilesLoaded: true,
      channels: [],
      channelsLoaded: true,
      error: '',
    });

    await renderHook();
    await act(async () => {
      latestResult?.setActiveTab('credentials');
      await Promise.resolve();
    });
    expect(latestResult?.credentialRows[0]).toMatchObject({ label: 'kept-credential.json' });

    monitoringMetaMocks.load.mockRejectedValueOnce(new Error('metadata offline'));
    await act(async () => {
      latestResult?.refresh();
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(latestResult?.credentialRows[0]).toMatchObject({ label: 'kept-credential.json' });
  });

  it('ignores a monitoring-meta response that belongs to the previous connection', async () => {
    type MetaPayload = {
      authFiles: Array<Record<string, unknown>>;
      authFilesLoaded: boolean;
      channels: Array<Record<string, unknown>>;
      channelsLoaded: boolean;
      error: string;
    };
    const first = deferred<MetaPayload>();
    const second = deferred<MetaPayload>();
    monitoringMetaMocks.load
      .mockReturnValueOnce(first.promise)
      .mockReturnValueOnce(second.promise)
      .mockResolvedValue({
        authFiles: [],
        authFilesLoaded: true,
        channels: [],
        channelsLoaded: true,
        error: '',
      });

    await renderHook();
    await act(async () => {
      latestResult?.setActiveTab('credentials');
      await Promise.resolve();
    });

    // Connection A's metadata request is still pending when the scope switches.
    authMocks.apiBase = 'https://b.test';
    await act(async () => {
      renderer?.update(
        <MemoryRouter initialEntries={['/usage-analytics']}>
          <Harness />
        </MemoryRouter>
      );
      await Promise.resolve();
    });

    await act(async () => {
      second.resolve({
        authFiles: [
          {
            name: 'b-credential.json',
            auth_index: 'auth-a',
            account: 'b@example.com',
            provider: 'codex',
          },
        ],
        authFilesLoaded: true,
        channels: [],
        channelsLoaded: true,
        error: '',
      });
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(latestResult?.credentialRows[0]).toMatchObject({
      label: 'b-credential.json',
      account: 'b@example.com',
    });

    await act(async () => {
      first.resolve({
        authFiles: [
          {
            name: 'a-credential.json',
            auth_index: 'auth-a',
            account: 'a@example.com',
            provider: 'codex',
          },
        ],
        authFilesLoaded: true,
        channels: [],
        channelsLoaded: true,
        error: '',
      });
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(latestResult?.credentialRows[0]).toMatchObject({
      label: 'b-credential.json',
      account: 'b@example.com',
    });
  });

  it('recognizes successful empty auxiliary snapshots but rejects them after scope invalidation', async () => {
    emptyAuxiliarySnapshot = true;
    await renderHook();
    await act(async () => { latestResult!.setActiveTab('credentials'); });
    expect(latestResult!.credentialTrendSeries).toEqual([]);
    expect(latestResult!.credentialTrendLoaded).toBe(true);
    expect(latestResult!.heatmapDateLoaded).toBe(true);
    credentialTimelineLoading = true;
    await act(async () => { latestResult!.setSelectedCredentialId('credential-a.json'); });
    expect(latestResult!.credentialTrendLoaded).toBe(true);
    auxiliaryScopeStale = true;
    await act(async () => { latestResult!.setSelectedCredentialId('credential-b.json'); });
    expect(latestResult!.credentialTrendLoaded).toBe(false);
    expect(latestResult!.heatmapDateLoaded).toBe(false);
  });
  it('resolves ?apiKeyId=<canonicalId> across active and rotated historical hashes and opens apiKeys tab', async () => {
    usageDataMocks.apiKeyAliasesLoaded = true;
    usageDataMocks.apiKeyAliases = [
      {
        apiKeyHash: 'hash-active',
        alias: 'Prod',
        updatedAtMs: 200,
        apiKeyId: 'key_prod',
        maskedPreview: 'cpamp_sk_…new4',
        origin: 'workspace',
        lifecycle: 'active',
      },
      {
        apiKeyHash: 'hash-rotated-old',
        alias: 'Prod',
        updatedAtMs: 100,
        apiKeyId: 'key_prod',
        maskedPreview: 'cpamp_sk_…old1',
        origin: 'workspace',
        lifecycle: 'rotated',
      },
      {
        apiKeyHash: 'hash-other',
        alias: 'Other',
        updatedAtMs: 150,
        apiKeyId: 'key_other',
        maskedPreview: 'cpamp_sk_…othr',
        origin: 'workspace',
        lifecycle: 'active',
      },
    ];
    apiKeyStats = [
      createApiKeyStatRow({ id: 'hash-active', api_key_hash: 'hash-active', cost: 2 }),
      createApiKeyStatRow({ id: 'hash-rotated-old', api_key_hash: 'hash-rotated-old', cost: 1 }),
    ];

    await renderHook('/usage-analytics?apiKeyId=key_prod');

    expect(latestResult?.activeTab).toBe('apiKeys');
    expect(latestResult?.filters.apiKeyHash).toBe('hash-active');
    expect(latestResult?.filters.apiKeyHashes).toEqual(['hash-active', 'hash-rotated-old']);
    expect(latestResult?.selectedApiKey?.apiKeyHash).toBe('hash-active');
    expect(
      lastParams((params) => Boolean(params.include?.summary))?.filters?.api_key_hashes
    ).toEqual(['hash-active', 'hash-rotated-old']);
    expect(
      lastParams((params) => Boolean(params.include?.timeline) && !params.include?.summary)?.filters
        ?.api_key_hashes
    ).toEqual(['hash-active', 'hash-rotated-old']);
  });

  it('fails closed without issuing unfiltered analytics when ?apiKeyId alias resolution errors', async () => {
    usageDataMocks.apiKeyAliasesLoaded = false;
    usageDataMocks.apiKeyAliasesError = true;
    usageDataMocks.apiKeyAliases = [];

    await renderHook('/usage-analytics?apiKeyId=key_prod');

    expect(latestResult?.error).toBeTruthy();
    usageDataMocks.apiKeyAliasesError = false;
  });

  it('keeps multi-hash timeline scope when active hash has 0 calls and never leaks sentinel for unmatched ?apiKeyId to storage', async () => {
    const storedEntries: Record<string, string> = {};
    vi.stubGlobal('window', {
      localStorage: {
        getItem: (key: string) => storedEntries[key] ?? null,
        setItem: (key: string, value: string) => {
          storedEntries[key] = value;
        },
        removeItem: (key: string) => {
          delete storedEntries[key];
        },
      },
    });
    usageDataMocks.apiKeyAliasesLoaded = true;
    usageDataMocks.apiKeyAliases = [
      {
        apiKeyHash: 'hash-active-zero',
        alias: 'Prod',
        updatedAtMs: 200,
        apiKeyId: 'key_prod',
        maskedPreview: 'cpamp_sk_…new4',
        origin: 'workspace',
        lifecycle: 'active',
      },
      {
        apiKeyHash: 'hash-rotated-calls',
        alias: 'Prod',
        updatedAtMs: 100,
        apiKeyId: 'key_prod',
        maskedPreview: 'cpamp_sk_…old1',
        origin: 'workspace',
        lifecycle: 'rotated',
      },
    ];
    // Only rotated hash has stats rows; active hash has 0 calls and is absent from apiKeyStats.
    apiKeyStats = [
      createApiKeyStatRow({ id: 'hash-rotated-calls', api_key_hash: 'hash-rotated-calls', cost: 3 }),
    ];

    await renderHook('/usage-analytics?apiKeyId=key_prod');

    expect(
      lastParams((params) => Boolean(params.include?.timeline) && !params.include?.summary)?.filters
        ?.api_key_hashes
    ).toEqual(['hash-active-zero', 'hash-rotated-calls']);

    // Unmatched ?apiKeyId=key_deleted must NOT persist internal sentinel into localStorage.
    await renderHook('/usage-analytics?apiKeyId=key_deleted');
    const rawStored = JSON.stringify(storedEntries);
    expect(rawStored).not.toContain('__no_matching_api_key_id__');
    vi.unstubAllGlobals();
  });

  it('gates all analytics requests until appliedApiKeyId commits and allows resetFilters/clearFilter/setFilters to dismiss ?apiKeyId=', async () => {
    usageDataMocks.apiKeyAliasesLoaded = true;
    usageDataMocks.apiKeyAliases = [
      {
        apiKeyHash: 'hash-active',
        alias: 'Prod',
        updatedAtMs: 200,
        apiKeyId: 'key_prod',
        maskedPreview: 'cpamp_sk_…new4',
        origin: 'workspace',
        lifecycle: 'active',
      },
      {
        apiKeyHash: 'hash-old',
        alias: 'Prod',
        updatedAtMs: 100,
        apiKeyId: 'key_prod',
        maskedPreview: 'cpamp_sk_…old1',
        origin: 'workspace',
        lifecycle: 'rotated',
      },
      {
        apiKeyHash: 'hash-other',
        alias: 'Staging',
        updatedAtMs: 150,
        apiKeyId: 'key_staging',
        maskedPreview: 'cpamp_sk_…stg9',
        origin: 'workspace',
        lifecycle: 'active',
      },
    ];
    apiKeyStats = [createApiKeyStatRow({ id: 'hash-active', api_key_hash: 'hash-active', cost: 2 })];
    useMonitoringAnalyticsMock.mockClear();

    await renderHook('/usage-analytics?apiKeyId=key_prod');

    // Every non-suspended analytics request BEFORE manual reset must be scoped to key_prod (zero unscoped initial leaks).
    const firstRenderCalls = useMonitoringAnalyticsMock.mock.calls.slice(0, 6).map(([arg]) => arg);
    expect(firstRenderCalls).toHaveLength(6);
    for (const firstArg of firstRenderCalls) {
      expect(firstArg.fromMs).toBeUndefined();
      expect(firstArg.toMs).toBeUndefined();
    }
    const initialActiveDataCalls = useMonitoringAnalyticsMock.mock.calls
      .map(([arg]) => arg)
      .filter(
        (arg) =>
          arg?.fromMs !== undefined &&
          arg?.toMs !== undefined &&
          !arg?.include?.filter_selectors
      );
    expect(initialActiveDataCalls.length).toBeGreaterThan(0);
    for (const callArg of initialActiveDataCalls) {
      expect(callArg.filters?.api_key_hashes).toEqual(expect.arrayContaining(['hash-active']));
    }

    // Manual setFilters({ apiKeyHash: 'hash-other' }) must NOT snap back to key_prod!
    await act(async () => {
      latestResult?.setFilters({ apiKeyHash: 'hash-other' });
      await Promise.resolve();
    });
    expect(latestResult?.filters.apiKeyHash).toBe('hash-other');
    expect(latestResult?.filters.apiKeyHashes).toBeUndefined();
    expect(latestResult?.filters.apiKeyId).toBeUndefined();

    // Re-open deep link and verify resetFilters() dismisses ?apiKeyId= cleanly without snapping back.
    await renderHook('/usage-analytics?apiKeyId=key_prod');
    expect(latestResult?.filters.apiKeyId).toBe('key_prod');
    await act(async () => {
      latestResult?.resetFilters();
      await Promise.resolve();
    });
    expect(latestResult?.filters.apiKeyHash).toBe('all');
    expect(latestResult?.filters.apiKeyHashes).toBeUndefined();
    expect(latestResult?.filters.apiKeyId).toBeUndefined();

    // Re-open deep link and verify clearFilter('apiKeyHash') dismisses ?apiKeyId= cleanly.
    await renderHook('/usage-analytics?apiKeyId=key_prod');
    await act(async () => {
      latestResult?.clearFilter('apiKeyHash');
      await Promise.resolve();
    });
    expect(latestResult?.filters.apiKeyHash).toBe('all');
    expect(latestResult?.filters.apiKeyId).toBeUndefined();
    // Re-selecting sentinel on unmatched ?apiKeyId= preserves apiKeyId instead of orphaning '__no_matching_api_key_id__'
    await renderHook('/usage-analytics?apiKeyId=key_unknown');
    expect(latestResult?.filters.apiKeyId).toBe('key_unknown');
    await act(async () => {
      latestResult?.setFilters({ apiKeyHash: '__no_matching_api_key_id__' });
      await Promise.resolve();
    });
    expect(latestResult?.filters.apiKeyId).toBe('key_unknown');
    expect(latestResult?.filters.apiKeyHash).toBe('__no_matching_api_key_id__');
    expect(latestResult?.filters.apiKeyHashes).toEqual(['__no_matching_api_key_id__']);
  });

  it('populates providerModel matrix from provider_stats when credential_stats is not loaded on overview', async () => {
    apiKeyStats = [
      createApiKeyStatRow({
        auth_provider_snapshot: 'codex',
        calls: 2,
        cost: 10,
        models: [
          {
            model: 'gemini',
            calls: 1,
            success_calls: 1,
            failure_calls: 0,
            success_rate: 1,
            input_tokens: 1,
            output_tokens: 0,
            cached_tokens: 0,
            cache_read_tokens: 0,
            cache_creation_tokens: 0,
            total_tokens: 1,
            cost: 1,
            last_seen_ms: 1,
          },
          {
            model: 'gpt6-astra',
            calls: 1,
            success_calls: 1,
            failure_calls: 0,
            success_rate: 1,
            input_tokens: 9,
            output_tokens: 0,
            cached_tokens: 0,
            cache_read_tokens: 0,
            cache_creation_tokens: 0,
            total_tokens: 9,
            cost: 9,
            last_seen_ms: 1,
          },
        ],
      }),
    ];
    providerStats = [
      {
        provider: 'codex',
        calls: 1,
        success_calls: 1,
        failure_calls: 0,
        success_rate: 1,
        input_tokens: 9,
        output_tokens: 0,
        cached_tokens: 0,
        cache_read_tokens: 0,
        cache_creation_tokens: 0,
        total_tokens: 9,
        cost: 9,
        average_latency_ms: null,
        models: [
          {
            model: 'gpt6-astra',
            calls: 1,
            success_calls: 1,
            failure_calls: 0,
            success_rate: 1,
            input_tokens: 9,
            output_tokens: 0,
            cached_tokens: 0,
            cache_read_tokens: 0,
            cache_creation_tokens: 0,
            total_tokens: 9,
            cost: 9,
            last_seen_ms: 1,
          },
        ],
      },
      {
        provider: 'antigravity',
        calls: 1,
        success_calls: 1,
        failure_calls: 0,
        success_rate: 1,
        input_tokens: 1,
        output_tokens: 0,
        cached_tokens: 0,
        cache_read_tokens: 0,
        cache_creation_tokens: 0,
        total_tokens: 1,
        cost: 1,
        average_latency_ms: null,
        models: [
          {
            model: 'gemini',
            calls: 1,
            success_calls: 1,
            failure_calls: 0,
            success_rate: 1,
            input_tokens: 1,
            output_tokens: 0,
            cached_tokens: 0,
            cache_read_tokens: 0,
            cache_creation_tokens: 0,
            total_tokens: 1,
            cost: 1,
            last_seen_ms: 1,
          },
        ],
      },
    ];

    await renderHook();
    await act(async () => {
      latestResult?.setMatrixDimension('providerModel');
      await Promise.resolve();
    });

    expect(latestResult?.matrix.dimension).toBe('providerModel');
    expect(latestResult?.matrix.cells).toEqual(
      expect.arrayContaining([
        expect.objectContaining({
          rowId: 'provider:codex',
          rowLabel: 'codex',
          columnLabel: 'gpt6-astra',
          requestCount: 1,
        }),
        expect.objectContaining({
          rowId: 'provider:antigravity',
          rowLabel: 'antigravity',
          columnLabel: 'gemini',
          requestCount: 1,
        }),
      ])
    );
    expect(
      latestResult?.matrix.cells.find(
        (cell) => cell.rowId === 'provider:codex' && cell.columnLabel === 'gemini'
      )
    ).toBeUndefined();
  });

  it('passes pricingUnavailable to buildKeyAnomalies for keyAnomalies and credentialAnomalies', async () => {
    mainCoverage = {
      ...archivedCoverage,
      pricing_unavailable: true,
      fidelity_limitations: ['pricing_metrics_unavailable'],
    };
    apiKeyStats = [
      createApiKeyStatRow({
        id: 'healthy-key',
        api_key_hash: 'healthy-key',
        calls: 50,
        success_calls: 50,
        failure_calls: 0,
        success_rate: 1,
        total_tokens: 9000,
        cost: 0,
      }),
      createApiKeyStatRow({
        id: 'failing-key',
        api_key_hash: 'failing-key',
        calls: 20,
        success_calls: 18,
        failure_calls: 2,
        success_rate: 0.9,
        total_tokens: 1000,
        cost: 0,
      }),
    ];
    credentialStats = [
      {
        id: 'healthy-cred.json',
        auth_file_snapshot: 'healthy-cred.json',
        auth_index: 'auth-healthy',
        calls: 50,
        success_calls: 50,
        failure_calls: 0,
        success_rate: 1,
        input_tokens: 7000,
        output_tokens: 2000,
        cached_tokens: 0,
        cache_read_tokens: 0,
        cache_creation_tokens: 0,
        total_tokens: 9000,
        cost: 0,
        average_latency_ms: 100,
        last_seen_ms: 1,
      },
      {
        id: 'failing-cred.json',
        auth_file_snapshot: 'failing-cred.json',
        auth_index: 'auth-failing',
        calls: 20,
        success_calls: 18,
        failure_calls: 2,
        success_rate: 0.9,
        input_tokens: 800,
        output_tokens: 200,
        cached_tokens: 0,
        cache_read_tokens: 0,
        cache_creation_tokens: 0,
        total_tokens: 1000,
        cost: 0,
        average_latency_ms: 100,
        last_seen_ms: 1,
      },
    ];

    await renderHook('/usage-analytics?tab=apiKeys');
    expect(latestResult?.keyAnomalies.map((row) => row.id)).toEqual(['failing-key']);
    expect(latestResult?.keyAnomalies[0]?.reasonKey).toBe(
      'usage_analytics.anomaly_reason_error_rate'
    );

    await act(async () => {
      latestResult?.setActiveTab('credentials');
      await Promise.resolve();
    });
    expect(latestResult?.credentialAnomalies.map((row) => row.id)).toEqual(['failing-cred.json']);
    expect(latestResult?.credentialAnomalies[0]?.reasonKey).toBe(
      'usage_analytics.anomaly_reason_error_rate'
    );
  });

  it('scopes selected-date heatmap pricing degradation to the active date without leaking across dates', async () => {
    mainCoverage = {
      ...archivedCoverage,
      pricing_unavailable: false,
    };
    await renderHook(
      '/usage-analytics?tab=heatmap&time_range=custom&from_ms=1780272000000&to_ms=1780444800000'
    );
    const firstDate = latestResult?.heatmapDateOptions[0];
    const secondDate = latestResult?.heatmapDateOptions[1];
    expect(firstDate).toBeDefined();
    expect(secondDate).toBeDefined();
    if (!firstDate || !secondDate) return;

    heatmapDateResponses = {
      [firstDate.key]: {
        ...emptyAnalyticsResponse,
        coverage: {
          ...archivedCoverage,
          pricing_unavailable: true,
          pricing_degraded_reason: 'pricing_rollup_incomplete',
        },
        heatmap: [
          {
            weekday: 1,
            hour: 9,
            calls: 5,
            success: 5,
            failure: 0,
            tokens: 500,
            cost: 0,
            failure_rate: 0,
          },
        ],
      },
      [secondDate.key]: {
        ...emptyAnalyticsResponse,
        coverage: {
          ...archivedCoverage,
          pricing_unavailable: false,
        },
        heatmap: [
          {
            weekday: 1,
            hour: 9,
            calls: 5,
            success: 5,
            failure: 0,
            tokens: 500,
            cost: 1.25,
            failure_rate: 0,
          },
        ],
      },
    };

    expect(latestResult?.pricingUnavailable).toBe(false);
    expect(latestResult?.heatmapDetailPricingUnavailable).toBe(false);
    expect(latestResult?.heatmapDateCoverage).toBeNull();

    await act(async () => {
      latestResult?.selectHeatmapDate(firstDate.key);
      await Promise.resolve();
    });
    expect(latestResult?.pricingUnavailable).toBe(false);
    expect(latestResult?.heatmapDetailPricingUnavailable).toBe(true);
    expect(latestResult?.heatmapDateCoverage?.pricing_unavailable).toBe(true);

    await act(async () => {
      latestResult?.selectHeatmapDate(secondDate.key);
      await Promise.resolve();
    });
    expect(latestResult?.pricingUnavailable).toBe(false);
    expect(latestResult?.heatmapDetailPricingUnavailable).toBe(false);
    expect(latestResult?.heatmapDateCoverage?.pricing_unavailable).toBe(false);
  });

  it('restores and persists usage display preferences without clobbering filters or tab', async () => {
    const stored = {
      activeTab: 'trends',
      filters: { ...USAGE_ANALYTICS_DEFAULT_FILTERS, model: 'gpt-4o', timeRange: '7d' } as Record<
        string,
        unknown
      >,
      display: {
        trendMetric: 'totalTokens',
        heatmapMetric: 'failureRate',
        heatmapScaleMode: 'byWeekday',
        selectedMetrics: ['totalTokens'],
        showAllModels: true,
        credentialWarningsForSelectionOnly: true,
        advancedOpen: true,
      },
    };
    const store = stubLocalStorage({
      [USAGE_ANALYTICS_UI_STATE_STORAGE_KEY]: JSON.stringify(stored),
    });

    await renderHook('/usage-analytics');

    expect(latestResult?.activeTab).toBe('trends');
    expect(latestResult?.filters).toMatchObject({ model: 'gpt-4o', timeRange: 'custom' });
    expect(latestResult?.filters.customRange).toMatchObject({
      startMs: expect.any(Number),
      endMs: expect.any(Number),
    });
    expect(latestResult?.trendMetric).toBe('totalTokens');
    expect(latestResult?.heatmapMetric).toBe('failureRate');
    expect(latestResult?.heatmapScaleMode).toBe('byWeekday');

    await act(async () => {
      latestResult?.setTrendMetric('estimatedCost');
      latestResult?.setHeatmapMetric('estimatedCost');
      latestResult?.setHeatmapScaleMode('byHour');
    });

    let persisted = JSON.parse(store.get(USAGE_ANALYTICS_UI_STATE_STORAGE_KEY) ?? '{}');
    expect(persisted).toMatchObject({
      activeTab: 'trends',
      filters: {
        ...USAGE_ANALYTICS_DEFAULT_FILTERS,
        model: 'gpt-4o',
        timeRange: 'custom',
        customRange: expect.objectContaining({
          startMs: expect.any(Number),
          endMs: expect.any(Number),
        }),
      },
      display: {
        ...stored.display,
        trendMetric: 'estimatedCost',
        heatmapMetric: 'estimatedCost',
        heatmapScaleMode: 'byHour',
      },
    });

    await act(async () => {
      latestResult?.setFilters({ status: 'failed' });
    });

    persisted = JSON.parse(store.get(USAGE_ANALYTICS_UI_STATE_STORAGE_KEY) ?? '{}');
    expect(persisted.filters).toMatchObject({ model: 'gpt-4o', status: 'failed' });
    expect(persisted.display).toMatchObject({
      trendMetric: 'estimatedCost',
      heatmapMetric: 'estimatedCost',
      heatmapScaleMode: 'byHour',
      selectedMetrics: ['totalTokens'],
      showAllModels: true,
      credentialWarningsForSelectionOnly: true,
      advancedOpen: true,
    });
  });

  it('does not overwrite persisted ui state on deep-link mount and persists after user mutation', async () => {
    const persistedInitial = {
      activeTab: 'models',
      filters: { ...USAGE_ANALYTICS_DEFAULT_FILTERS, timeRange: '7d', model: 'gpt-4o' },
      display: {
        trendMetric: 'totalTokens',
        heatmapMetric: 'requestCount',
        heatmapScaleMode: 'absolute',
        selectedMetrics: ['totalTokens', 'estimatedCost'],
        showAllModels: false,
        credentialWarningsForSelectionOnly: true,
        advancedOpen: false,
      },
    };
    const store = stubLocalStorage({
      [USAGE_ANALYTICS_UI_STATE_STORAGE_KEY]: JSON.stringify(persistedInitial),
    });

    await renderHook(
      '/usage-analytics?tab=apiKeys&time_range=custom&from_ms=1000&to_ms=2000&model=claude&status=failed'
    );

    expect(latestResult?.activeTab).toBe('apiKeys');
    expect(latestResult?.filters).toMatchObject({
      timeRange: 'custom',
      customRange: { startMs: 1000, endMs: 2000 },
      model: 'claude',
      status: 'failed',
    });
    expect(JSON.parse(store.get(USAGE_ANALYTICS_UI_STATE_STORAGE_KEY) ?? '{}')).toEqual(
      persistedInitial
    );

    await act(async () => {
      latestResult?.setFilters({ status: 'success' });
    });

    expect(JSON.parse(store.get(USAGE_ANALYTICS_UI_STATE_STORAGE_KEY) ?? '{}')).toEqual({
      activeTab: 'apiKeys',
      filters: {
        ...USAGE_ANALYTICS_DEFAULT_FILTERS,
        timeRange: 'custom',
        customRange: { startMs: 1000, endMs: 2000 },
        model: 'claude',
        status: 'success',
      },
      display: persistedInitial.display,
    });
  });

  it('does not overwrite persisted ui state when resolving an ?apiKeyId deep link', async () => {
    const persistedInitial = {
      activeTab: 'models',
      filters: { ...USAGE_ANALYTICS_DEFAULT_FILTERS, model: 'gpt-4o' },
      display: {
        trendMetric: 'requestCount',
        heatmapMetric: 'requestCount',
        heatmapScaleMode: 'absolute',
        selectedMetrics: ['requestCount', 'totalTokens', 'estimatedCost'],
        showAllModels: false,
        credentialWarningsForSelectionOnly: false,
        advancedOpen: false,
      },
    };
    const store = stubLocalStorage({
      [USAGE_ANALYTICS_UI_STATE_STORAGE_KEY]: JSON.stringify(persistedInitial),
    });
    usageDataMocks.apiKeyAliasesLoaded = true;
    usageDataMocks.apiKeyAliases = [
      {
        apiKeyHash: 'hash-active',
        alias: 'Prod',
        updatedAtMs: 200,
        apiKeyId: 'key_prod',
        maskedPreview: 'cpamp_sk_…new4',
        origin: 'workspace',
        lifecycle: 'active',
      },
    ];

    await renderHook('/usage-analytics?apiKeyId=key_prod');

    expect(latestResult?.activeTab).toBe('apiKeys');
    expect(latestResult?.filters.apiKeyId).toBe('key_prod');
    expect(latestResult?.filters.apiKeyHash).toBe('hash-active');
    expect(JSON.parse(store.get(USAGE_ANALYTICS_UI_STATE_STORAGE_KEY) ?? '{}')).toEqual(
      persistedInitial
    );
  });

  it('re-syncs filters from external URL changes instead of overwriting the URL', async () => {
    await renderHook('/usage-analytics?time_range=7d&model=gpt-4o');
    expect(latestResult?.filters).toMatchObject({ model: 'gpt-4o', timeRange: 'custom' });
    expect(latestResult?.filters.customRange).toMatchObject({
      startMs: expect.any(Number),
      endMs: expect.any(Number),
    });

    await act(async () => {
      navigateTo?.({
        pathname: '/usage-analytics',
        search: '?time_range=custom&from_ms=1000&to_ms=2000&model=claude',
      });
      await Promise.resolve();
    });

    expect(latestResult?.filters).toMatchObject({
      model: 'claude',
      timeRange: 'custom',
      customRange: { startMs: 1000, endMs: 2000 },
    });
    expect(latestLocationSearch).toContain('time_range=custom');
    expect(latestLocationSearch).toContain('from_ms=1000');
    expect(latestLocationSearch).toContain('to_ms=2000');
    expect(latestLocationSearch).toContain('model=claude');

    await act(async () => {
      latestResult?.setFilters({ model: 'gemini' });
      await Promise.resolve();
    });
    expect(latestLocationSearch).toContain('time_range=custom');
    expect(latestLocationSearch).toContain('from_ms=1000');
    expect(latestLocationSearch).toContain('to_ms=2000');
    expect(latestLocationSearch).toContain('model=gemini');
  });

  it('settles ?apiKeyId resolution on alias error without blocking URL sync or persistence', async () => {
    usageDataMocks.apiKeyAliasesLoaded = false;
    usageDataMocks.apiKeyAliasesError = true;
    usageDataMocks.apiKeyAliases = [];
    const store = stubLocalStorage();
    useMonitoringAnalyticsMock.mockClear();

    await renderHook('/usage-analytics?apiKeyId=key_prod');

    expect(latestResult?.error).toBeTruthy();
    expect(latestResult?.filters.apiKeyId).toBe('key_prod');
    expect(latestResult?.filters.apiKeyHash).toBe('__no_matching_api_key_id__');

    const activeMainCalls = useMonitoringAnalyticsMock.mock.calls
      .map(([arg]) => arg)
      .filter(
        (arg) => arg?.fromMs !== undefined && arg?.toMs !== undefined && arg?.include?.summary
      );
    expect(activeMainCalls.length).toBeGreaterThan(0);
    for (const callArg of activeMainCalls) {
      expect(callArg.filters?.api_key_hashes).toEqual(['__no_matching_api_key_id__']);
    }

    await act(async () => {
      latestResult?.setActiveTab('trends');
      await Promise.resolve();
    });
    expect(latestLocationSearch).toContain('tab=trends');
    expect(
      JSON.parse(store.get(USAGE_ANALYTICS_UI_STATE_STORAGE_KEY) ?? '{}').activeTab
    ).toBe('trends');
  });
});
