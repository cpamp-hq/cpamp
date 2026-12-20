import {
  DEFAULT_SELECTED_METRICS,
  USAGE_ANALYTICS_DEFAULT_FILTERS,
  USAGE_ANALYTICS_TABS,
  USAGE_HEATMAP_METRICS,
  USAGE_HEATMAP_SCALE_MODES,
  USAGE_METRICS,
  type UsageAnalyticsCacheStatus,
  type UsageAnalyticsCustomRange,
  type UsageAnalyticsFiltersState,
  type UsageAnalyticsGranularity,
  type UsageAnalyticsLatencyFilter,
  type UsageAnalyticsStatus,
  type UsageAnalyticsTab,
  type UsageAnalyticsTimeRange,
  type UsageHeatmapMetricKey,
  type UsageHeatmapScaleMode,
  type UsageMetricKey,
  type UsageTrendMetricKey,
} from './usageAnalyticsModel';
import {
  VISIBLE_TIME_RANGES,
  getCustomQuickRangeBounds,
  isLegacyCustomTimeRange,
} from '@/components/usage/timeRangePresets';

export const USAGE_ANALYTICS_UI_STATE_STORAGE_KEY = 'usageAnalytics.uiState';

export type UsageAnalyticsDisplayState = {
  trendMetric: UsageTrendMetricKey;
  heatmapMetric: UsageHeatmapMetricKey;
  heatmapScaleMode: UsageHeatmapScaleMode;
  selectedMetrics: UsageMetricKey[];
  showAllModels: boolean;
  credentialWarningsForSelectionOnly: boolean;
  advancedOpen: boolean;
};

export type UsageAnalyticsUiState = {
  activeTab: UsageAnalyticsTab;
  filters: UsageAnalyticsFiltersState;
  display: UsageAnalyticsDisplayState;
};

export type UsageAnalyticsUiStatePatch = {
  activeTab?: UsageAnalyticsTab;
  filters?: Partial<UsageAnalyticsFiltersState>;
  display?: Partial<UsageAnalyticsDisplayState>;
};

const TIME_RANGE_SET = new Set<UsageAnalyticsTimeRange>(VISIBLE_TIME_RANGES);
const GRANULARITY_SET = new Set<UsageAnalyticsGranularity>(['auto', 'hour', 'day']);
const STATUS_SET = new Set<UsageAnalyticsStatus>(['all', 'success', 'failed']);
const LATENCY_SET = new Set<UsageAnalyticsLatencyFilter>(['all', '3000', '10000', '30000']);
const CACHE_STATUS_SET = new Set<UsageAnalyticsCacheStatus>(['all', 'hit', 'miss']);
const TAB_SET = new Set<UsageAnalyticsTab>(USAGE_ANALYTICS_TABS);
const TREND_METRIC_VALID: Record<UsageTrendMetricKey, true> = {
  requestCount: true,
  totalTokens: true,
  estimatedCost: true,
};

const isTrendMetricKey = (value: unknown): value is UsageTrendMetricKey =>
  typeof value === 'string' &&
  Object.prototype.hasOwnProperty.call(TREND_METRIC_VALID, value);

const isHeatmapMetricKey = (value: unknown): value is UsageHeatmapMetricKey =>
  typeof value === 'string' &&
  (USAGE_HEATMAP_METRICS as readonly string[]).includes(value);

const isHeatmapScaleMode = (value: unknown): value is UsageHeatmapScaleMode =>
  typeof value === 'string' &&
  (USAGE_HEATMAP_SCALE_MODES as readonly string[]).includes(value);

const isMetricKey = (value: unknown): value is UsageMetricKey =>
  typeof value === 'string' && USAGE_METRICS.some((metric) => metric.key === value);

export const USAGE_ANALYTICS_DEFAULT_DISPLAY_STATE: UsageAnalyticsDisplayState = {
  trendMetric: 'requestCount',
  heatmapMetric: 'requestCount',
  heatmapScaleMode: 'absolute',
  selectedMetrics: [...DEFAULT_SELECTED_METRICS],
  showAllModels: false,
  credentialWarningsForSelectionOnly: false,
  advancedOpen: false,
};

export const getDefaultUsageAnalyticsDisplayState = (): UsageAnalyticsDisplayState => ({
  ...USAGE_ANALYTICS_DEFAULT_DISPLAY_STATE,
  selectedMetrics: [...USAGE_ANALYTICS_DEFAULT_DISPLAY_STATE.selectedMetrics],
});

type NormalizedTimeRange = {
  timeRange: UsageAnalyticsTimeRange;
  customRange: UsageAnalyticsCustomRange | null;
};

const normalizeTimeRange = (
  value: unknown,
  customRange: UsageAnalyticsCustomRange | null,
  nowMs: number
): NormalizedTimeRange => {
  if (typeof value === 'string' && TIME_RANGE_SET.has(value as UsageAnalyticsTimeRange)) {
    const timeRange = value as UsageAnalyticsTimeRange;
    if (timeRange === 'custom') {
      return customRange
        ? { timeRange, customRange }
        : { timeRange: USAGE_ANALYTICS_DEFAULT_FILTERS.timeRange, customRange: null };
    }
    return { timeRange, customRange: null };
  }
  if (typeof value === 'string' && isLegacyCustomTimeRange(value)) {
    const bounds = getCustomQuickRangeBounds(value, nowMs);
    return {
      timeRange: 'custom',
      customRange: { startMs: bounds.startMs, endMs: bounds.endMs },
    };
  }
  return { timeRange: USAGE_ANALYTICS_DEFAULT_FILTERS.timeRange, customRange: null };
};

const normalizeGranularity = (value: unknown): UsageAnalyticsGranularity =>
  typeof value === 'string' && GRANULARITY_SET.has(value as UsageAnalyticsGranularity)
    ? (value as UsageAnalyticsGranularity)
    : USAGE_ANALYTICS_DEFAULT_FILTERS.granularity;

const normalizeStatus = (value: unknown): UsageAnalyticsStatus =>
  typeof value === 'string' && STATUS_SET.has(value as UsageAnalyticsStatus)
    ? (value as UsageAnalyticsStatus)
    : USAGE_ANALYTICS_DEFAULT_FILTERS.status;

const normalizeLatency = (value: unknown): UsageAnalyticsLatencyFilter =>
  typeof value === 'string' && LATENCY_SET.has(value as UsageAnalyticsLatencyFilter)
    ? (value as UsageAnalyticsLatencyFilter)
    : USAGE_ANALYTICS_DEFAULT_FILTERS.minLatencyMs;

const normalizeCacheStatus = (value: unknown): UsageAnalyticsCacheStatus =>
  typeof value === 'string' && CACHE_STATUS_SET.has(value as UsageAnalyticsCacheStatus)
    ? (value as UsageAnalyticsCacheStatus)
    : USAGE_ANALYTICS_DEFAULT_FILTERS.cacheStatus;

const normalizeActiveTab = (value: unknown): UsageAnalyticsTab =>
  typeof value === 'string' && TAB_SET.has(value as UsageAnalyticsTab)
    ? (value as UsageAnalyticsTab)
    : 'overview';

const normalizeSelectValue = (value: unknown): string => {
  const normalized = typeof value === 'string' ? value.trim() : '';
  return normalized || 'all';
};

const normalizeInputValue = (value: unknown): string =>
  typeof value === 'string' ? value : '';

const normalizeCustomRange = (value: unknown): UsageAnalyticsCustomRange | null => {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return null;

  const record = value as Record<string, unknown>;
  const startMs = record.startMs;
  const endMs = record.endMs;
  if (
    typeof startMs !== 'number' ||
    typeof endMs !== 'number' ||
    !Number.isFinite(startMs) ||
    !Number.isFinite(endMs) ||
    startMs >= endMs
  ) {
    return null;
  }
  return { startMs, endMs };
};

export const normalizeUsageAnalyticsDisplayState = (
  value: unknown
): UsageAnalyticsDisplayState => {
  if (!value || typeof value !== 'object' || Array.isArray(value)) {
    return getDefaultUsageAnalyticsDisplayState();
  }

  const record = value as Record<string, unknown>;
  const defaults = USAGE_ANALYTICS_DEFAULT_DISPLAY_STATE;
  const selectedMetrics: UsageMetricKey[] = [];
  if (Array.isArray(record.selectedMetrics)) {
    const seen = new Set<UsageMetricKey>();
    for (const item of record.selectedMetrics) {
      if (!isMetricKey(item) || seen.has(item)) continue;
      seen.add(item);
      selectedMetrics.push(item);
    }
  }

  return {
    trendMetric: isTrendMetricKey(record.trendMetric) ? record.trendMetric : defaults.trendMetric,
    heatmapMetric: isHeatmapMetricKey(record.heatmapMetric)
      ? record.heatmapMetric
      : defaults.heatmapMetric,
    heatmapScaleMode: isHeatmapScaleMode(record.heatmapScaleMode)
      ? record.heatmapScaleMode
      : defaults.heatmapScaleMode,
    selectedMetrics:
      selectedMetrics.length > 0 ? selectedMetrics : [...defaults.selectedMetrics],
    showAllModels:
      typeof record.showAllModels === 'boolean' ? record.showAllModels : defaults.showAllModels,
    credentialWarningsForSelectionOnly:
      typeof record.credentialWarningsForSelectionOnly === 'boolean'
        ? record.credentialWarningsForSelectionOnly
        : defaults.credentialWarningsForSelectionOnly,
    advancedOpen:
      typeof record.advancedOpen === 'boolean' ? record.advancedOpen : defaults.advancedOpen,
  };
};

export const getDefaultUsageAnalyticsUiState = (): UsageAnalyticsUiState => ({
  activeTab: 'overview',
  filters: USAGE_ANALYTICS_DEFAULT_FILTERS,
  display: getDefaultUsageAnalyticsDisplayState(),
});

export const normalizeUsageAnalyticsFilters = (
  value: unknown,
  nowMs: number = Date.now()
): UsageAnalyticsFiltersState => {
  const defaults = USAGE_ANALYTICS_DEFAULT_FILTERS;
  if (!value || typeof value !== 'object' || Array.isArray(value)) {
    return defaults;
  }

  const record = value as Record<string, unknown>;
  const normalizedRange = normalizeTimeRange(
    record.timeRange,
    normalizeCustomRange(record.customRange),
    nowMs
  );
  const { timeRange, customRange } = normalizedRange;
  const apiKeyId = typeof record.apiKeyId === 'string' ? record.apiKeyId.trim() : '';
  const apiKeyHashes =
    apiKeyId && Array.isArray(record.apiKeyHashes)
      ? Array.from(
          new Set(
            record.apiKeyHashes
              .filter((item): item is string => typeof item === 'string')
              .map((item) => item.trim().toLowerCase())
              .filter((item) => Boolean(item) && item !== '__no_matching_api_key_id__')
          )
        )
      : [];
  return {
    timeRange,
    customRange,
    granularity: normalizeGranularity(record.granularity),
    model: normalizeSelectValue(record.model),
    apiKeyHash:
      normalizeSelectValue(record.apiKeyHash) === '__no_matching_api_key_id__' && !apiKeyId
        ? defaults.apiKeyHash
        : normalizeSelectValue(record.apiKeyHash),
    ...(apiKeyHashes.length > 0 ? { apiKeyHashes } : {}),
    ...(apiKeyId ? { apiKeyId } : {}),
    provider: normalizeSelectValue(record.provider),
    authFile: normalizeSelectValue(record.authFile),
    status: normalizeStatus(record.status),
    searchQuery: normalizeInputValue(record.searchQuery),
    minLatencyMs: normalizeLatency(record.minLatencyMs),
    cacheStatus: normalizeCacheStatus(record.cacheStatus),
    apiKeyKeyword: normalizeInputValue(record.apiKeyKeyword),
  };
};

export const normalizeUsageAnalyticsUiState = (
  value: unknown,
  nowMs: number = Date.now()
): UsageAnalyticsUiState => {
  if (!value || typeof value !== 'object' || Array.isArray(value)) {
    return getDefaultUsageAnalyticsUiState();
  }

  const record = value as Record<string, unknown>;
  return {
    activeTab: normalizeActiveTab(record.activeTab),
    filters: normalizeUsageAnalyticsFilters(record.filters, nowMs),
    display: normalizeUsageAnalyticsDisplayState(record.display),
  };
};

const getStorage = (): Storage | null => {
  try {
    if (typeof window === 'undefined') return null;
    return window.localStorage ?? null;
  } catch {
    return null;
  }
};

export const readUsageAnalyticsUiState = (
  nowMs: number = Date.now()
): UsageAnalyticsUiState => {
  const storage = getStorage();
  if (!storage) {
    return getDefaultUsageAnalyticsUiState();
  }

  try {
    const raw = storage.getItem(USAGE_ANALYTICS_UI_STATE_STORAGE_KEY);
    if (raw) {
      return normalizeUsageAnalyticsUiState(JSON.parse(raw), nowMs);
    }
  } catch {
    // Ignore storage failures and fall back to defaults.
  }

  return getDefaultUsageAnalyticsUiState();
};

const parseQueryTimestamp = (params: URLSearchParams, key: string) => {
  const value = Number(params.get(key));
  return Number.isFinite(value) && value > 0 ? value : null;
};

const queryHasAnyFilter = (params: URLSearchParams) =>
  [
    'time_range',
    'from_ms',
    'to_ms',
    'granularity',
    'model',
    'apiKeyId',
    'api_key_hash',
    'provider',
    'auth_file',
    'status',
    'search',
    'min_latency_ms',
    'cache_status',
    'api_key_keyword',
  ].some((key) => params.has(key));

export const buildUsageAnalyticsUiStateFromSearchParams = (
  params: URLSearchParams,
  fallback: UsageAnalyticsUiState = getDefaultUsageAnalyticsUiState(),
  nowMs: number = Date.now()
): UsageAnalyticsUiState => {
  const apiKeyIdParam = params.get('apiKeyId')?.trim() || '';
  const activeTab = params.has('tab')
    ? normalizeActiveTab(params.get('tab'))
    : apiKeyIdParam
      ? 'apiKeys'
      : fallback.activeTab;
  if (!queryHasAnyFilter(params)) {
    return {
      activeTab,
      filters: fallback.filters,
      display: fallback.display,
    };
  }

  const record: Record<string, unknown> = { ...fallback.filters };
  if (apiKeyIdParam) {
    record.apiKeyId = apiKeyIdParam;
    if (!params.has('api_key_hash')) {
      record.apiKeyHash = 'all';
    }
  }
  const fromMs = parseQueryTimestamp(params, 'from_ms');
  const toMs = parseQueryTimestamp(params, 'to_ms');
  const hasRange = fromMs !== null && toMs !== null && fromMs < toMs;

  const timeRangeParam = params.get('time_range');
  if (hasRange) {
    // Explicit bounds are the source of truth for custom ranges, regardless of
    // the accompanying time_range label.
    record.timeRange = 'custom';
    record.customRange = { startMs: fromMs, endMs: toMs };
  } else if (params.has('time_range') && isLegacyCustomTimeRange(timeRangeParam)) {
    record.timeRange = 'custom';
    record.customRange = getCustomQuickRangeBounds(timeRangeParam, nowMs);
  } else if (params.has('time_range')) {
    record.timeRange = timeRangeParam;
    record.customRange = null;
  }
  if (params.has('granularity')) record.granularity = params.get('granularity');
  if (params.has('model')) record.model = params.get('model');
  if (params.has('api_key_hash')) record.apiKeyHash = params.get('api_key_hash');
  if (params.has('provider')) record.provider = params.get('provider');
  if (params.has('auth_file')) record.authFile = params.get('auth_file');
  if (params.has('status')) record.status = params.get('status');
  if (params.has('search')) record.searchQuery = params.get('search') ?? '';
  if (params.has('min_latency_ms')) record.minLatencyMs = params.get('min_latency_ms');
  if (params.has('cache_status')) record.cacheStatus = params.get('cache_status');
  if (params.has('api_key_keyword')) record.apiKeyKeyword = params.get('api_key_keyword') ?? '';

  return {
    activeTab,
    filters: normalizeUsageAnalyticsFilters(record, nowMs),
    display: fallback.display,
  };
};

const setNonDefaultParam = (
  params: URLSearchParams,
  key: string,
  value: string,
  defaultValue = ''
) => {
  const trimmed = value.trim();
  if (trimmed && trimmed !== defaultValue) {
    params.set(key, trimmed);
  }
};

export const buildUsageAnalyticsSearchParams = (
  state: Pick<UsageAnalyticsUiState, 'activeTab' | 'filters'>
) => {
  const normalized = normalizeUsageAnalyticsUiState(state);
  const { activeTab, filters } = normalized;
  const defaults = USAGE_ANALYTICS_DEFAULT_FILTERS;
  const params = new URLSearchParams();

  if (activeTab !== 'overview') params.set('tab', activeTab);
  if (filters.timeRange !== defaults.timeRange || filters.timeRange === 'custom') {
    params.set('time_range', filters.timeRange);
  }
  if (filters.timeRange === 'custom' && filters.customRange) {
    params.set('from_ms', String(filters.customRange.startMs));
    params.set('to_ms', String(filters.customRange.endMs));
  }
  if (filters.granularity !== defaults.granularity) {
    params.set('granularity', filters.granularity);
  }
  setNonDefaultParam(params, 'model', filters.model, defaults.model);
  const effectiveApiKeyHash =
    filters.apiKeyHash === '__no_matching_api_key_id__'
      ? defaults.apiKeyHash
      : filters.apiKeyHash;
  setNonDefaultParam(params, 'api_key_hash', effectiveApiKeyHash, defaults.apiKeyHash);
  if (filters.apiKeyId) {
    params.set('apiKeyId', filters.apiKeyId);
  }
  setNonDefaultParam(params, 'provider', filters.provider, defaults.provider);
  setNonDefaultParam(params, 'auth_file', filters.authFile, defaults.authFile);
  if (filters.status !== defaults.status) params.set('status', filters.status);
  setNonDefaultParam(params, 'search', filters.searchQuery, defaults.searchQuery);
  if (filters.minLatencyMs !== defaults.minLatencyMs) {
    params.set('min_latency_ms', filters.minLatencyMs);
  }
  if (filters.cacheStatus !== defaults.cacheStatus) {
    params.set('cache_status', filters.cacheStatus);
  }
  setNonDefaultParam(
    params,
    'api_key_keyword',
    filters.apiKeyKeyword,
    defaults.apiKeyKeyword
  );

  return params;
};

export const writeUsageAnalyticsUiState = (state: UsageAnalyticsUiStatePatch) => {
  const storage = getStorage();
  if (!storage) return;

  try {
    const current = readUsageAnalyticsUiState();
    const mergedFilters = state.filters ? { ...current.filters, ...state.filters } : current.filters;
    const persistableFilters = { ...mergedFilters };
    delete persistableFilters.apiKeyId;
    delete persistableFilters.apiKeyHashes;
    if (persistableFilters.apiKeyHash === '__no_matching_api_key_id__') {
      persistableFilters.apiKeyHash = USAGE_ANALYTICS_DEFAULT_FILTERS.apiKeyHash;
    }
    const mergedDisplay = state.display
      ? { ...current.display, ...state.display }
      : current.display;
    const next = normalizeUsageAnalyticsUiState({
      activeTab: state.activeTab ?? current.activeTab,
      filters: persistableFilters,
      display: mergedDisplay,
    });
    storage.setItem(USAGE_ANALYTICS_UI_STATE_STORAGE_KEY, JSON.stringify(next));
  } catch {
    // Ignore storage failures and keep the runtime state in memory only.
  }
};
