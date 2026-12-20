import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { getCustomQuickRangeBounds } from '@/components/usage/timeRangePresets';
import { DEFAULT_SELECTED_METRICS, USAGE_ANALYTICS_DEFAULT_FILTERS } from './usageAnalyticsModel';
import {
  USAGE_ANALYTICS_UI_STATE_STORAGE_KEY,
  buildUsageAnalyticsSearchParams,
  buildUsageAnalyticsUiStateFromSearchParams,
  getDefaultUsageAnalyticsUiState,
  normalizeUsageAnalyticsDisplayState,
  normalizeUsageAnalyticsFilters,
  normalizeUsageAnalyticsUiState,
  readUsageAnalyticsUiState,
  writeUsageAnalyticsUiState,
  type UsageAnalyticsDisplayState,
} from './usageAnalyticsUiState';

const defaultDisplay: UsageAnalyticsDisplayState = {
  trendMetric: 'requestCount',
  heatmapMetric: 'requestCount',
  heatmapScaleMode: 'absolute',
  selectedMetrics: [...DEFAULT_SELECTED_METRICS],
  showAllModels: false,
  credentialWarningsForSelectionOnly: false,
  advancedOpen: false,
};

type StorageLike = {
  getItem: (key: string) => string | null;
  setItem: (key: string, value: string) => void;
  removeItem: (key: string) => void;
  clear: () => void;
};

const createMemoryStorage = (): StorageLike => {
  const store = new Map<string, string>();
  return {
    getItem: (key) => (store.has(key) ? (store.get(key) as string) : null),
    setItem: (key, value) => {
      store.set(key, value);
    },
    removeItem: (key) => {
      store.delete(key);
    },
    clear: () => {
      store.clear();
    },
  };
};

const originalWindow = (globalThis as { window?: unknown }).window;

describe('usageAnalyticsUiState', () => {
  let storage: StorageLike;

  beforeEach(() => {
    storage = createMemoryStorage();
    (globalThis as { window?: unknown }).window = { localStorage: storage };
  });

  afterEach(() => {
    if (originalWindow === undefined) {
      delete (globalThis as { window?: unknown }).window;
    } else {
      (globalThis as { window?: unknown }).window = originalWindow;
    }
  });

  it('uses today defaults when storage is empty', () => {
    expect(getDefaultUsageAnalyticsUiState()).toEqual({
      activeTab: 'overview',
      filters: USAGE_ANALYTICS_DEFAULT_FILTERS,
      display: defaultDisplay,
    });
    expect(readUsageAnalyticsUiState()).toEqual(getDefaultUsageAnalyticsUiState());
    expect(readUsageAnalyticsUiState().filters.timeRange).toBe('today');
  });

  it('normalizes persisted filters and ignores removed fields', () => {
    const filters = normalizeUsageAnalyticsFilters({
      timeRange: 'custom',
      customRange: { startMs: 1_000, endMs: 2_000 },
      granularity: 'day',
      model: ' gpt-4o ',
      apiKeyHash: ' hash ',
      provider: '',
      authFile: 'auth.json',
      status: 'failed',
      searchQuery: 'req-42',
      minLatencyMs: '10000',
      cacheStatus: 'hit',
      apiKeyKeyword: 'key',
      requestType: 'codex',
      projectId: 'project-a',
      excludeZeroToken: true,
    });

    expect(filters).toEqual({
      ...USAGE_ANALYTICS_DEFAULT_FILTERS,
      timeRange: 'custom',
      customRange: { startMs: 1_000, endMs: 2_000 },
      granularity: 'day',
      model: 'gpt-4o',
      apiKeyHash: 'hash',
      provider: 'all',
      authFile: 'auth.json',
      status: 'failed',
      searchQuery: 'req-42',
      minLatencyMs: '10000',
      cacheStatus: 'hit',
      apiKeyKeyword: 'key',
    });
    expect('requestType' in filters).toBe(false);
    expect('projectId' in filters).toBe(false);
    expect('excludeZeroToken' in filters).toBe(false);
  });

  it('falls back to safe defaults for dirty persisted values', () => {
    expect(
      normalizeUsageAnalyticsUiState({
        filters: {
          timeRange: 'custom',
          customRange: { startMs: 3_000, endMs: 2_000 },
          granularity: 'bad',
          status: 'bad',
          minLatencyMs: '1',
          cacheStatus: 'read',
          model: '',
          searchQuery: 42,
        },
      })
    ).toEqual({
      activeTab: 'overview',
      filters: {
        ...USAGE_ANALYTICS_DEFAULT_FILTERS,
        model: 'all',
      },
      display: defaultDisplay,
    });
  });

  it('normalizes persisted display preferences and rejects dirty values', () => {
    expect(
      normalizeUsageAnalyticsUiState({
        display: {
          trendMetric: 'totalTokens',
          heatmapMetric: 'failureRate',
          heatmapScaleMode: 'byHour',
          selectedMetrics: ['totalTokens', 'totalTokens', 'estimatedCost', 'bogus'],
          showAllModels: true,
          credentialWarningsForSelectionOnly: true,
          advancedOpen: true,
        },
      })
    ).toEqual({
      activeTab: 'overview',
      filters: USAGE_ANALYTICS_DEFAULT_FILTERS,
      display: {
        trendMetric: 'totalTokens',
        heatmapMetric: 'failureRate',
        heatmapScaleMode: 'byHour',
        selectedMetrics: ['totalTokens', 'estimatedCost'],
        showAllModels: true,
        credentialWarningsForSelectionOnly: true,
        advancedOpen: true,
      },
    });

    expect(
      normalizeUsageAnalyticsDisplayState({
        trendMetric: 'bad',
        heatmapMetric: 'bad',
        heatmapScaleMode: 'relative',
        selectedMetrics: [],
        showAllModels: 'yes',
        credentialWarningsForSelectionOnly: 1,
        advancedOpen: 'true',
      })
    ).toEqual(defaultDisplay);

    expect(
      normalizeUsageAnalyticsDisplayState({
        selectedMetrics: ['bogus', 'requestCount'],
        advancedOpen: false,
      })
    ).toEqual({
      ...defaultDisplay,
      selectedMetrics: ['requestCount'],
      advancedOpen: false,
    });
  });

  it('keeps legacy payloads without display preferences readable', () => {
    const nowMs = 1_800_000_000_000;
    storage.setItem(
      USAGE_ANALYTICS_UI_STATE_STORAGE_KEY,
      JSON.stringify({
        activeTab: 'trends',
        filters: { ...USAGE_ANALYTICS_DEFAULT_FILTERS, timeRange: '7d' } as Record<string, unknown>,
      })
    );

    const state = readUsageAnalyticsUiState(nowMs);
    expect(state.activeTab).toBe('trends');
    expect(state.filters.timeRange).toBe('custom');
    expect(state.filters.customRange).toEqual(getCustomQuickRangeBounds('7d', nowMs));
    expect(state.display).toEqual(defaultDisplay);
  });

  it('migrates legacy persisted 24h/7d/30d presets to custom rolling bounds', () => {
    const nowMs = 1_800_000_000_000;
    for (const legacy of ['24h', '7d', '30d'] as const) {
      const filters = normalizeUsageAnalyticsFilters(
        { ...USAGE_ANALYTICS_DEFAULT_FILTERS, timeRange: legacy } as Record<string, unknown>,
        nowMs
      );
      expect(filters.timeRange).toBe('custom');
      expect(filters.customRange).toEqual(getCustomQuickRangeBounds(legacy, nowMs));
    }
    const unknown = normalizeUsageAnalyticsFilters(
      { ...USAGE_ANALYTICS_DEFAULT_FILTERS, timeRange: '14d' } as Record<string, unknown>,
      nowMs
    );
    expect(unknown.timeRange).toBe('today');
    expect(unknown.customRange).toBeNull();
  });

  it('persists and reads filters via localStorage', () => {
    const customRange = { startMs: 1_000, endMs: 2_000 };
    writeUsageAnalyticsUiState({
      filters: {
        ...USAGE_ANALYTICS_DEFAULT_FILTERS,
        timeRange: 'custom',
        customRange,
        model: 'gpt-4o',
        cacheStatus: 'miss',
      },
    });

    expect(JSON.parse(storage.getItem(USAGE_ANALYTICS_UI_STATE_STORAGE_KEY) ?? '{}')).toEqual({
      activeTab: 'overview',
      filters: {
        ...USAGE_ANALYTICS_DEFAULT_FILTERS,
        timeRange: 'custom',
        customRange,
        model: 'gpt-4o',
        cacheStatus: 'miss',
      },
      display: defaultDisplay,
    });
    expect(readUsageAnalyticsUiState()).toEqual({
      activeTab: 'overview',
      filters: {
        ...USAGE_ANALYTICS_DEFAULT_FILTERS,
        timeRange: 'custom',
        customRange,
        model: 'gpt-4o',
        cacheStatus: 'miss',
      },
      display: defaultDisplay,
    });
  });

  it('merges display and filter patches without clobbering each other', () => {
    writeUsageAnalyticsUiState({
      display: {
        trendMetric: 'totalTokens',
        selectedMetrics: ['totalTokens', 'totalTokens', 'estimatedCost'],
      },
    });
    writeUsageAnalyticsUiState({ filters: { model: 'gpt-4o' } });
    writeUsageAnalyticsUiState({ display: { advancedOpen: true } });

    expect(readUsageAnalyticsUiState()).toEqual({
      activeTab: 'overview',
      filters: { ...USAGE_ANALYTICS_DEFAULT_FILTERS, model: 'gpt-4o' },
      display: {
        ...defaultDisplay,
        trendMetric: 'totalTokens',
        selectedMetrics: ['totalTokens', 'estimatedCost'],
        advancedOpen: true,
      },
    });

    writeUsageAnalyticsUiState({
      filters: {
        ...USAGE_ANALYTICS_DEFAULT_FILTERS,
        apiKeyId: 'key_prod',
        apiKeyHashes: ['hash-active'],
        apiKeyHash: '__no_matching_api_key_id__',
      },
    });
    const stored = JSON.parse(storage.getItem(USAGE_ANALYTICS_UI_STATE_STORAGE_KEY) ?? '{}');
    expect(stored.filters).not.toHaveProperty('apiKeyId');
    expect(stored.filters).not.toHaveProperty('apiKeyHashes');
    expect(stored.filters.apiKeyHash).toBe('all');
    expect(stored.display.trendMetric).toBe('totalTokens');
    expect(stored.display.advancedOpen).toBe(true);
  });

  it('returns defaults when stored payload is invalid JSON', () => {
    storage.setItem(USAGE_ANALYTICS_UI_STATE_STORAGE_KEY, '{not json');
    expect(readUsageAnalyticsUiState()).toEqual(getDefaultUsageAnalyticsUiState());
  });

  it('builds ui state from usage analytics query parameters', () => {
    const state = buildUsageAnalyticsUiStateFromSearchParams(
      new URLSearchParams(
        'tab=apiKeys&time_range=custom&from_ms=1000&to_ms=2000&granularity=day&model=gpt-4o&api_key_hash=ABC&provider=OpenAI&auth_file=auth.json&status=failed&search=req-42&min_latency_ms=10000&cache_status=hit&api_key_keyword=key'
      )
    );

    expect(state).toEqual({
      activeTab: 'apiKeys',
      filters: {
        ...USAGE_ANALYTICS_DEFAULT_FILTERS,
        timeRange: 'custom',
        customRange: { startMs: 1_000, endMs: 2_000 },
        granularity: 'day',
        model: 'gpt-4o',
        apiKeyHash: 'ABC',
        provider: 'OpenAI',
        authFile: 'auth.json',
        status: 'failed',
        searchQuery: 'req-42',
        minLatencyMs: '10000',
        cacheStatus: 'hit',
        apiKeyKeyword: 'key',
      },
      display: defaultDisplay,
    });
  });

  it('preserves fallback display preferences when building state from query parameters', () => {
    const fallback = {
      ...getDefaultUsageAnalyticsUiState(),
      display: {
        ...defaultDisplay,
        trendMetric: 'totalTokens' as const,
        selectedMetrics: ['totalTokens' as const],
        advancedOpen: true,
      },
    };
    const state = buildUsageAnalyticsUiStateFromSearchParams(
      new URLSearchParams('model=gpt-4o'),
      fallback
    );

    expect(state.filters.model).toBe('gpt-4o');
    expect(state.display).toEqual(fallback.display);
  });

  it('keeps display preferences out of query parameters', () => {
    const state = normalizeUsageAnalyticsUiState({
      activeTab: 'trends',
      filters: { ...USAGE_ANALYTICS_DEFAULT_FILTERS, model: 'gpt-4o' },
      display: { ...defaultDisplay, advancedOpen: true },
    });
    const params = buildUsageAnalyticsSearchParams(state);

    expect(params.toString()).toBe('tab=trends&model=gpt-4o');
  });

  it('serializes non-default usage analytics state into query parameters', () => {
    const params = buildUsageAnalyticsSearchParams({
      activeTab: 'apiKeys',
      filters: {
        ...USAGE_ANALYTICS_DEFAULT_FILTERS,
        timeRange: 'custom',
        customRange: { startMs: 1_000, endMs: 2_000 },
        granularity: 'day',
        model: 'gpt-4o',
        apiKeyHash: 'ABC',
        provider: 'OpenAI',
        authFile: 'auth.json',
        status: 'failed',
        searchQuery: 'req-42',
        minLatencyMs: '10000',
        cacheStatus: 'hit',
        apiKeyKeyword: 'key',
      },
    });

    expect(params.get('tab')).toBe('apiKeys');
    expect(params.get('time_range')).toBe('custom');
    expect(params.get('from_ms')).toBe('1000');
    expect(params.get('to_ms')).toBe('2000');
    expect(params.get('granularity')).toBe('day');
    expect(params.get('model')).toBe('gpt-4o');
    expect(params.get('api_key_hash')).toBe('ABC');
    expect(params.get('provider')).toBe('OpenAI');
    expect(params.get('auth_file')).toBe('auth.json');
    expect(params.get('status')).toBe('failed');
    expect(params.get('search')).toBe('req-42');
    expect(params.get('min_latency_ms')).toBe('10000');
    expect(params.get('cache_status')).toBe('hit');
    expect(params.get('api_key_keyword')).toBe('key');
  });

  it('migrates legacy URL time range presets to custom rolling ranges', () => {
    const nowMs = 1_800_000_000_000;
    for (const legacy of ['24h', '7d', '30d'] as const) {
      const state = buildUsageAnalyticsUiStateFromSearchParams(
        new URLSearchParams(`time_range=${legacy}&model=gpt-4o`),
        undefined,
        nowMs
      );
      expect(state.filters.timeRange).toBe('custom');
      expect(state.filters.customRange).toEqual(getCustomQuickRangeBounds(legacy, nowMs));
      expect(state.filters.model).toBe('gpt-4o');
    }

    const unknown = buildUsageAnalyticsUiStateFromSearchParams(
      new URLSearchParams('time_range=14d'),
      undefined,
      nowMs
    );
    expect(unknown.filters.timeRange).toBe('today');
    expect(unknown.filters.customRange).toBeNull();
  });

  it('preserves explicit custom URL range bounds and explicit from/to without a time_range', () => {
    const nowMs = 1_800_000_000_000;
    const explicit = buildUsageAnalyticsUiStateFromSearchParams(
      new URLSearchParams('time_range=custom&from_ms=1000&to_ms=2000'),
      undefined,
      nowMs
    );
    expect(explicit.filters.timeRange).toBe('custom');
    expect(explicit.filters.customRange).toEqual({ startMs: 1000, endMs: 2000 });

    const implicit = buildUsageAnalyticsUiStateFromSearchParams(
      new URLSearchParams('time_range=7d&from_ms=1000&to_ms=2000'),
      undefined,
      nowMs
    );
    expect(implicit.filters.timeRange).toBe('custom');
    expect(implicit.filters.customRange).toEqual({ startMs: 1000, endMs: 2000 });

    const withoutRange = buildUsageAnalyticsUiStateFromSearchParams(
      new URLSearchParams('from_ms=1000&to_ms=2000'),
      undefined,
      nowMs
    );
    expect(withoutRange.filters.timeRange).toBe('custom');
    expect(withoutRange.filters.customRange).toEqual({ startMs: 1000, endMs: 2000 });

    const customWithoutBounds = buildUsageAnalyticsUiStateFromSearchParams(
      new URLSearchParams('time_range=custom'),
      undefined,
      nowMs
    );
    expect(customWithoutBounds.filters.timeRange).toBe('today');
    expect(customWithoutBounds.filters.customRange).toBeNull();

    const fallbackWithCustom = buildUsageAnalyticsUiStateFromSearchParams(
      new URLSearchParams('time_range=custom'),
      {
        ...getDefaultUsageAnalyticsUiState(),
        filters: {
          ...USAGE_ANALYTICS_DEFAULT_FILTERS,
          timeRange: 'custom',
          customRange: { startMs: 1000, endMs: 2000 },
        },
      },
      nowMs
    );
    expect(fallbackWithCustom.filters.timeRange).toBe('today');
    expect(fallbackWithCustom.filters.customRange).toBeNull();
  });

  it('omits the default time_range=today and writes explicit custom bounds', () => {
    const defaults = buildUsageAnalyticsSearchParams({
      activeTab: 'overview',
      filters: USAGE_ANALYTICS_DEFAULT_FILTERS,
    });
    expect(defaults.has('time_range')).toBe(false);

    const custom = buildUsageAnalyticsSearchParams({
      activeTab: 'overview',
      filters: {
        ...USAGE_ANALYTICS_DEFAULT_FILTERS,
        timeRange: 'custom',
        customRange: { startMs: 1_000, endMs: 2_000 },
      },
    });
    expect(custom.get('time_range')).toBe('custom');
    expect(custom.get('from_ms')).toBe('1000');
    expect(custom.get('to_ms')).toBe('2000');
  });

  it('degrades safely when window.localStorage getter throws SecurityError', () => {
    const originalDescriptor = Object.getOwnPropertyDescriptor(window, 'localStorage');
    Object.defineProperty(window, 'localStorage', {
      configurable: true,
      get() {
        throw new Error('SecurityError');
      },
    });
    try {
      expect(readUsageAnalyticsUiState()).toEqual(getDefaultUsageAnalyticsUiState());
      expect(() =>
        writeUsageAnalyticsUiState({
          activeTab: 'models',
          display: { showAllModels: true },
        })
      ).not.toThrow();
    } finally {
      if (originalDescriptor) {
        Object.defineProperty(window, 'localStorage', originalDescriptor);
      }
    }
  });
});
