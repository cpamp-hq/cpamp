import type {
  AnalyticsDistributionStats,
  AnalyticsTelemetryResponse,
  AnalyticsSessionsResponse,
} from '@/services/api/usageService';
import { UNAVAILABLE_COST_DISPLAY } from '@/utils/usage';
import { computeRowCacheHitRate } from './adapters';
import type { CubeEntityRow, CubeTrendResult } from './cubePivot';
import { maskApiKeyHash } from './filters';
import type {
  LegacyUsageAnalyticsTab,
  UsageAnalyticsTab,
  UsageHeatmapPoint,
  UsageProviderRow,
  UsageRankRow,
  UsageTimelinePoint,
} from './types';
import { resolveCanonicalAnalyticsTab } from './urlState';

export type CsvCellValue = string | number | boolean | null | undefined;

export type UsageAnalyticsCsvExport = {
  filename: string;
  content: string;
  rowCount: number;
};

export type UsageAnalyticsCsvExportInput = {
  activeTab: UsageAnalyticsTab | LegacyUsageAnalyticsTab;
  timeline: UsageTimelinePoint[];
  modelRows: UsageRankRow[];
  apiKeyRows: UsageRankRow[];
  credentialRows: UsageRankRow[];
  providerRows: UsageProviderRow[];
  heatmap: UsageHeatmapPoint[];
  cubeApiKeyRows?: CubeEntityRow[];
  cubeModelRows?: CubeEntityRow[];
  cubeProviderRows?: CubeEntityRow[];
  cubeCredentialRows?: CubeEntityRow[];
  cubeTrend?: CubeTrendResult | null;
  telemetry?: AnalyticsTelemetryResponse | null;
  telemetryTableView?: 'cross_provider' | 'dimension';
  insightsFocusDimension?: 'apiKeys' | 'models' | 'providers' | 'credentials';
  efficiencyDimension?: 'models' | 'providers' | 'apiKeys' | 'credentials';
  efficiencyIncludePartial?: boolean;
  pricingUnavailable?: boolean;
  timeRange?: string;
};

export const selectEfficiencyRows = (
  rows: CubeEntityRow[],
  includePartial: boolean
): { completeRows: CubeEntityRow[]; partialRows: CubeEntityRow[]; visibleRows: CubeEntityRow[] } => {
  const completeRows: CubeEntityRow[] = [];
  const partialRows: CubeEntityRow[] = [];
  for (const row of rows) {
    if (row.pricedCalls <= 0 || row.pricedTotalTokens <= 0) continue;
    if (row.isCompletePricing) {
      completeRows.push(row);
    } else {
      partialRows.push(row);
    }
  }
  const sortBySpendThenUnit = (a: CubeEntityRow, b: CubeEntityRow) =>
    b.costUsdRaw - a.costUsdRaw ||
    (b.blendedCostPer1M ?? -1) - (a.blendedCostPer1M ?? -1) ||
    b.pricedTotalTokens - a.pricedTotalTokens;
  completeRows.sort(sortBySpendThenUnit);
  partialRows.sort(sortBySpendThenUnit);
  const visibleRows = includePartial ? [...completeRows, ...partialRows] : completeRows;
  return { completeRows, partialRows, visibleRows };
};

// eslint-disable-next-line no-control-regex
const FORMULA_INJECTION_PATTERN = /^[\u0000-\u001F\u200B-\u200D\u2060\uFEFF\s]*[=+\-@|\t\r]/;

const formatRatePercent = (rate: number) =>
  `${((Number.isFinite(rate) ? rate : 0) * 100).toFixed(2)}%`;

const formatSharePercent = (share: number) =>
  `${((Number.isFinite(share) ? share : 0) * 100).toFixed(2)}%`;

const formatCostForCsv = (cost: number | null | undefined, pricingUnavailable: boolean) =>
  pricingUnavailable || cost === null || cost === undefined
    ? UNAVAILABLE_COST_DISPLAY
    : (Number.isFinite(cost) ? cost : 0).toFixed(6);

const formatOptionalDuration = (ms: number | null | undefined) =>
  ms !== null && ms !== undefined && Number.isFinite(ms) ? Math.round(ms) : '';

const formatOptionalDecimal = (val: number | null | undefined) =>
  val !== null && val !== undefined && Number.isFinite(val) ? val.toFixed(2) : '';

export const sanitizeCsvCell = (value: CsvCellValue): string => {
  if (value === null || value === undefined) return '';
  if (typeof value === 'number') {
    return Number.isFinite(value) ? String(value) : '';
  }
  const text = String(value);
  if (!text) return '';
  return FORMULA_INJECTION_PATTERN.test(text) ? `'${text}` : text;
};

export const escapeCsvField = (value: CsvCellValue): string => {
  const safe = sanitizeCsvCell(value);
  if (/[",\r\n]/.test(safe)) {
    return `"${safe.replace(/"/g, '""')}"`;
  }
  return safe;
};

export const serializeCsvRows = (headers: string[], rows: CsvCellValue[][]): string => {
  const lines = [
    headers.map(escapeCsvField).join(','),
    ...rows.map((row) => row.map(escapeCsvField).join(',')),
  ];
  return `\uFEFF${lines.join('\r\n')}`;
};

export const buildSessionsCsvExport = (
  page: AnalyticsSessionsResponse | undefined,
  pageNumber: number,
  sort: 'recent' | 'cost' | 'requests',
  timezone: string
): UsageAnalyticsCsvExport | null => {
  if (!page?.rows.length) return null;
  const headers = [
    'window_from_ms', 'window_to_ms', 'timezone', 'sort', 'page',
    'truncated_by_retention', 'incomplete', 'session', 'first_ms', 'last_ms',
    'children', 'requests', 'cost_usd', 'priced_requests', 'tokens',
    'failed_requests', 'cache_hit_rate', 'models', 'clients',
  ];
  const rows = page.rows.map((row) => [
    page.window.from_ms, page.window.to_ms, timezone, sort, pageNumber,
    page.coverage.is_truncated_by_retention, page.coverage.is_incomplete,
    row.label, row.first_ms, row.last_ms, row.child_count, row.inclusive.requests,
    row.inclusive.cost_usd, row.inclusive.priced_requests, row.inclusive.total_tokens,
    row.inclusive.failed_requests, row.inclusive.cache_hit_rate,
    row.models.join(', '), row.client_categories.join(', '),
  ]);
  return { filename: 'usage-analytics-sessions.csv', content: serializeCsvRows(headers, rows), rowCount: rows.length };
};

export const buildCsvExportFilename = (
  activeTab: UsageAnalyticsTab | LegacyUsageAnalyticsTab,
  timeRange = 'today'
): string => {
  const canonicalTab = resolveCanonicalAnalyticsTab(activeTab);
  const safeRange =
    timeRange
      .trim()
      .toLowerCase()
      .replace(/[^a-z0-9_-]+/g, '-')
      .replace(/^-+|-+$/g, '') || 'custom';
  return `usage-analytics-${canonicalTab}-${safeRange}.csv`;
};

const serializeTimelineCsv = (
  timeline: UsageTimelinePoint[],
  pricingUnavailable: boolean
): { headers: string[]; rows: CsvCellValue[][] } => ({
  headers: [
    'bucket_start_ms',
    'time_label',
    'requests',
    'success_count',
    'failure_count',
    'success_rate',
    'input_tokens',
    'output_tokens',
    'cached_tokens',
    'total_tokens',
    'estimated_cost_usd',
    'avg_latency_ms',
    'p95_latency_ms',
    'p95_ttft_ms',
    'cache_hit_rate',
  ],
  rows: timeline.map((point) => [
    point.bucketMs,
    point.label,
    point.requestCount,
    point.successCount,
    point.failureCount,
    formatRatePercent(point.successRate),
    point.inputTokens,
    point.outputTokens,
    point.cachedTokens,
    point.totalTokens,
    formatCostForCsv(point.estimatedCost, pricingUnavailable),
    formatOptionalDuration(point.averageLatencyMs),
    formatOptionalDuration(point.p95LatencyMs),
    formatOptionalDuration(point.p95TtftMs),
    formatRatePercent(point.cacheHitRate),
  ]),
});

const serializeCubeTrendCsv = (
  cubeTrend: CubeTrendResult,
  pricingUnavailable: boolean
): { headers: string[]; rows: CsvCellValue[][] } => {
  const primarySeries = cubeTrend.series[0];
  if (!primarySeries || cubeTrend.buckets.length === 0) {
    return { headers: [], rows: [] };
  }
  return {
    headers: [
      'bucket_start_ms',
      'time_label',
      'series',
      'requests',
      'total_tokens',
      'estimated_cost_usd',
      'metric_value',
    ],
    rows: cubeTrend.series.flatMap((seriesItem) =>
      cubeTrend.buckets.map((bucketMs, idx) => [
        bucketMs,
        cubeTrend.bucketLabels[idx] ?? '',
        seriesItem.label,
        seriesItem.callsByBucket[idx] ?? 0,
        seriesItem.tokensByBucket[idx] ?? 0,
        formatCostForCsv(
          seriesItem.costByBucket[idx],
          pricingUnavailable || (seriesItem.pricedCallsByBucket?.[idx] ?? 0) === 0
        ),
        cubeTrend.metric === 'cost'
          ? formatCostForCsv(
              seriesItem.values[idx],
              pricingUnavailable || (seriesItem.pricedCallsByBucket?.[idx] ?? 0) === 0
            )
          : (seriesItem.values[idx] ?? ''),
      ])
    ),
  };
};

// Explicitly omit raw apiKeyCopyValue, request_id, user_agent, raw_prefixes, fail_body, and secrets.
const serializeCubeEntityCsv = (
  rows: CubeEntityRow[],
  dimension: 'apiKeys' | 'models' | 'providers' | 'credentials',
  pricingUnavailable: boolean
): { headers: string[]; rows: CsvCellValue[][] } => {
  if (dimension === 'apiKeys') {
    return {
      headers: [
        'api_key_label',
        'api_key_hash_masked',
        'requests',
        'success_count',
        'failure_count',
        'success_rate',
        'total_tokens',
        'cache_hit_rate',
        'reasoning_share',
        'estimated_cost_usd',
        'cost_per_call_usd',
        'avg_ttft_ms',
        'avg_latency_ms',
        'avg_stream_tps',
        'share',
      ],
      rows: rows.map((row) => [
        row.label,
        maskApiKeyHash(row.rawKey || row.id),
        row.calls,
        row.successCalls,
        row.failedCalls,
        formatRatePercent(row.successRate),
        row.totalTokens,
        formatRatePercent(row.cacheHitRate),
        formatRatePercent(row.reasoningShare),
        formatCostForCsv(row.costUsd, pricingUnavailable),
        formatCostForCsv(row.costPerCall, pricingUnavailable),
        formatOptionalDuration(row.avgTtftMs),
        formatOptionalDuration(row.avgLatencyMs),
        formatOptionalDecimal(row.avgStreamTps),
        formatSharePercent(row.share),
      ]),
    };
  }

  const labelColumn =
    dimension === 'models' ? 'model' : dimension === 'providers' ? 'provider' : 'credential';
  return {
    headers: [
      labelColumn,
      'requests',
      'success_count',
      'failure_count',
      'success_rate',
      'total_tokens',
      'cache_hit_rate',
      'reasoning_share',
      'estimated_cost_usd',
      'avg_ttft_ms',
      'avg_latency_ms',
      'share',
    ],
    rows: rows.map((row) => [
      row.label,
      row.calls,
      row.successCalls,
      row.failedCalls,
      formatRatePercent(row.successRate),
      row.totalTokens,
      formatRatePercent(row.cacheHitRate),
      formatRatePercent(row.reasoningShare),
      formatCostForCsv(row.costUsd, pricingUnavailable),
      formatOptionalDuration(row.avgTtftMs),
      formatOptionalDuration(row.avgLatencyMs),
      formatSharePercent(row.share),
    ]),
  };
};

const formatSignedMetricForCsv = (
  value: number | null | undefined,
  digits: number,
  unavailable: boolean
): CsvCellValue => {
  if (unavailable || value === null || value === undefined || !Number.isFinite(value)) {
    return UNAVAILABLE_COST_DISPLAY;
  }
  const rounded = Number(value.toFixed(digits));
  return rounded === 0 ? 0 : rounded;
};

const serializeEfficiencyCsv = (
  rows: CubeEntityRow[],
  pricingUnavailable: boolean
): { headers: string[]; rows: CsvCellValue[][] } => ({
  headers: [
    'entity',
    'calls',
    'priced_calls',
    'priced_total_tokens',
    'cost_usd',
    'blended_cost_per_1m',
    'cost_per_call',
    'cache_sim_calls',
    'cache_actual_cost_usd',
    'cache_no_cache_cost_usd',
    'cache_savings_usd',
    'cache_savings_rate',
    'cache_hit_rate',
  ],
  rows: rows.map((row) => {
    const hasSim = !pricingUnavailable && row.cacheEconomics.simCalls > 0;
    return [
      row.label,
      row.calls,
      row.pricedCalls,
      row.pricedTotalTokens,
      formatCostForCsv(row.costUsd, pricingUnavailable),
      formatCostForCsv(row.blendedCostPer1M, pricingUnavailable),
      formatCostForCsv(row.costPerCall, pricingUnavailable),
      pricingUnavailable ? 0 : row.cacheEconomics.simCalls,
      formatCostForCsv(hasSim ? row.cacheEconomics.actualCostUsd : null, pricingUnavailable),
      formatCostForCsv(hasSim ? row.cacheEconomics.noCacheCostUsd : null, pricingUnavailable),
      formatSignedMetricForCsv(row.cacheEconomics.savingsUsd, 6, !hasSim),
      formatSignedMetricForCsv(row.cacheEconomics.savingsRate, 6, !hasSim),
      formatRatePercent(row.cacheHitRate),
    ];
  }),
});

const serializeProviderCsv = (
  providerRows: UsageProviderRow[],
  pricingUnavailable: boolean
): { headers: string[]; rows: CsvCellValue[][] } => ({
  headers: [
    'provider',
    'requests',
    'success_count',
    'failure_count',
    'success_rate',
    'cache_hit_rate',
    'total_tokens',
    'estimated_cost_usd',
    'avg_latency_ms',
    'request_share',
    'cost_share',
  ],
  rows: providerRows.map((row) => [
    row.label,
    row.requestCount,
    row.successCount,
    row.failureCount,
    formatRatePercent(row.successRate),
    formatRatePercent(row.cacheRate),
    row.totalTokens,
    formatCostForCsv(row.estimatedCost, pricingUnavailable),
    formatOptionalDuration(row.averageLatencyMs),
    formatSharePercent(row.requestShare),
    formatSharePercent(row.costShare),
  ]),
});

const serializeModelCsv = (
  modelRows: UsageRankRow[],
  pricingUnavailable: boolean
): { headers: string[]; rows: CsvCellValue[][] } => ({
  headers: [
    'model',
    'requests',
    'success_count',
    'failure_count',
    'success_rate',
    'input_tokens',
    'output_tokens',
    'cached_tokens',
    'total_tokens',
    'cache_hit_rate',
    'estimated_cost_usd',
    'share',
  ],
  rows: modelRows.map((row) => [
    row.label,
    row.requestCount,
    row.successCount,
    row.failureCount,
    formatRatePercent(row.successRate),
    row.inputTokens,
    row.outputTokens,
    row.cachedTokens,
    row.totalTokens,
    formatRatePercent(computeRowCacheHitRate(row)),
    formatCostForCsv(row.estimatedCost, pricingUnavailable),
    formatSharePercent(row.share),
  ]),
});

const serializeApiKeyCsv = (
  apiKeyRows: UsageRankRow[],
  pricingUnavailable: boolean
): { headers: string[]; rows: CsvCellValue[][] } => ({
  headers: [
    'api_key_label',
    'api_key_hash_masked',
    'requests',
    'success_count',
    'failure_count',
    'success_rate',
    'total_tokens',
    'cache_hit_rate',
    'estimated_cost_usd',
    'avg_latency_ms',
    'share',
  ],
  rows: apiKeyRows.map((row) => [
    row.label,
    maskApiKeyHash(row.apiKeyHash || row.id),
    row.requestCount,
    row.successCount,
    row.failureCount,
    formatRatePercent(row.successRate),
    row.totalTokens,
    formatRatePercent(computeRowCacheHitRate(row)),
    formatCostForCsv(row.estimatedCost, pricingUnavailable),
    formatOptionalDuration(row.averageLatencyMs),
    formatSharePercent(row.share),
  ]),
});

const serializeCredentialCsv = (
  credentialRows: UsageRankRow[],
  pricingUnavailable: boolean
): { headers: string[]; rows: CsvCellValue[][] } => ({
  headers: [
    'credential',
    'provider',
    'account',
    'project_id',
    'requests',
    'success_count',
    'failure_count',
    'success_rate',
    'total_tokens',
    'cache_hit_rate',
    'estimated_cost_usd',
    'avg_latency_ms',
    'share',
  ],
  rows: credentialRows.map((row) => [
    row.label,
    row.provider ?? '',
    row.account ?? '',
    row.projectId ?? '',
    row.requestCount,
    row.successCount,
    row.failureCount,
    formatRatePercent(row.successRate),
    row.totalTokens,
    formatRatePercent(computeRowCacheHitRate(row)),
    formatCostForCsv(row.estimatedCost, pricingUnavailable),
    formatOptionalDuration(row.averageLatencyMs),
    formatSharePercent(row.share),
  ]),
});

const serializeHeatmapCsv = (
  heatmap: UsageHeatmapPoint[],
  pricingUnavailable: boolean
): { headers: string[]; rows: CsvCellValue[][] } => ({
  headers: [
    'weekday',
    'hour',
    'requests',
    'success_count',
    'failure_count',
    'failure_rate',
    'total_tokens',
    'estimated_cost_usd',
  ],
  rows: heatmap
    .filter((point) => point.requestCount > 0)
    .map((point) => [
    point.weekday,
    point.hour,
    point.requestCount,
    point.successCount,
    point.failureCount,
    formatRatePercent(point.failureRate),
    point.totalTokens,
    formatCostForCsv(point.estimatedCost, pricingUnavailable),
  ]),
});
const formatTelemetryMsForCsv = (
  stats: AnalyticsDistributionStats,
  field: 'min' | 'avg' | 'max'
): CsvCellValue => {
  if (stats.samples === 0) return UNAVAILABLE_COST_DISPLAY;
  const val = stats[field];
  if (val === null || val === undefined || !Number.isFinite(val)) return UNAVAILABLE_COST_DISPLAY;
  return Math.round(val);
};

const formatTelemetryTpsForCsv = (
  stats: AnalyticsDistributionStats,
  field: 'min' | 'avg' | 'max'
): CsvCellValue => {
  if (stats.samples === 0) return UNAVAILABLE_COST_DISPLAY;
  const val = stats[field];
  if (val === null || val === undefined || !Number.isFinite(val)) return UNAVAILABLE_COST_DISPLAY;
  return val.toFixed(2);
};

const serializeTelemetryCsv = (
  telemetry: AnalyticsTelemetryResponse,
  tableView: 'cross_provider' | 'dimension' = 'cross_provider'
): { headers: string[]; rows: CsvCellValue[][] } => {
  const useMatrix =
    tableView === 'cross_provider'
      ? telemetry.model_provider_matrix.length > 0
      : telemetry.by_dimension.length === 0 && telemetry.model_provider_matrix.length > 0;
  const sourceRows = useMatrix ? telemetry.model_provider_matrix : telemetry.by_dimension;
  const scopeLabel = useMatrix ? 'model_provider' : telemetry.dimension;
  return {
    headers: [
      'scope',
      'key',
      'provider',
      'calls',
      'failed_calls',
      'success_rate',
      'ttft_samples',
      'ttft_min_ms',
      'ttft_avg_ms',
      'ttft_max_ms',
      'latency_samples',
      'latency_min_ms',
      'latency_avg_ms',
      'latency_max_ms',
      'tps_samples',
      'tps_min',
      'tps_avg',
      'tps_max',
    ],
    rows: sourceRows.map((row) => [
      scopeLabel,
      row.key || UNAVAILABLE_COST_DISPLAY,
      row.secondary_key || UNAVAILABLE_COST_DISPLAY,
      row.calls,
      row.failed_calls,
      `${Number.isFinite(row.success_rate) ? row.success_rate.toFixed(2) : '0.00'}%`,
      row.ttft.samples,
      formatTelemetryMsForCsv(row.ttft, 'min'),
      formatTelemetryMsForCsv(row.ttft, 'avg'),
      formatTelemetryMsForCsv(row.ttft, 'max'),
      row.latency.samples,
      formatTelemetryMsForCsv(row.latency, 'min'),
      formatTelemetryMsForCsv(row.latency, 'avg'),
      formatTelemetryMsForCsv(row.latency, 'max'),
      row.tps.samples,
      formatTelemetryTpsForCsv(row.tps, 'min'),
      formatTelemetryTpsForCsv(row.tps, 'avg'),
      formatTelemetryTpsForCsv(row.tps, 'max'),
    ]),
  };
};

const serializeStabilityCsv = (
  telemetry: AnalyticsTelemetryResponse
): { headers: string[]; rows: CsvCellValue[][] } => {
  const rows: CsvCellValue[][] = [];
  for (const group of telemetry.failure_groups) {
    rows.push([
      'failure_group',
      group.model || UNAVAILABLE_COST_DISPLAY,
      group.provider || UNAVAILABLE_COST_DISPLAY,
      group.credential || UNAVAILABLE_COST_DISPLAY,
      '',
      '',
      group.calls,
      `${Number.isFinite(group.share_pct) ? group.share_pct.toFixed(2) : '0.00'}%`,
      'failed',
      group.latest_timestamp_ms,
      Object.entries(group.status_code_counts)
        .map(([code, count]) => `${code}:${count}`)
        .join('; '),
      Object.entries(group.fail_code_counts)
        .map(([code, count]) => `${code}:${count}`)
        .join('; '),
      group.sample_summary ?? '',
    ]);
  }
  for (const pair of telemetry.substitution_pairs) {
    const classification = pair.matches_resolved
      ? 'expected_alias'
      : pair.is_variant_suffix
        ? 'variant_suffix'
        : 'unexpected_mismatch';
    rows.push([
      'substitution_pair',
      pair.requested_model || UNAVAILABLE_COST_DISPLAY,
      '',
      '',
      pair.response_model || UNAVAILABLE_COST_DISPLAY,
      pair.resolved_model || UNAVAILABLE_COST_DISPLAY,
      pair.calls,
      `${Number.isFinite(pair.share_pct) ? pair.share_pct.toFixed(2) : '0.00'}%`,
      classification,
      '',
      '',
      '',
      '',
    ]);
  }
  if (rows.length === 0) {
    return { headers: [], rows: [] };
  }
  return {
    headers: [
      'section',
      'model',
      'provider',
      'credential',
      'response_model',
      'resolved_model',
      'calls',
      'share_pct',
      'classification',
      'latest_timestamp_ms',
      'status_codes',
      'fail_codes',
      'sample_summary',
    ],
    rows,
  };
};

export const hasUsageAnalyticsCsvExportData = ({
  activeTab,
  timeline,
  modelRows,
  apiKeyRows,
  credentialRows,
  providerRows,
  heatmap,
  cubeApiKeyRows = [],
  cubeModelRows = [],
  cubeProviderRows = [],
  cubeCredentialRows = [],
  cubeTrend = null,
  telemetry = null,
  insightsFocusDimension = 'apiKeys',
  efficiencyDimension = 'models',
  efficiencyIncludePartial = false,
}: Omit<UsageAnalyticsCsvExportInput, 'pricingUnavailable' | 'timeRange'>): boolean => {
  const canonicalTab = resolveCanonicalAnalyticsTab(activeTab);
  if (canonicalTab === 'insights') {
    if (insightsFocusDimension === 'models' && cubeModelRows.length > 0) return true;
    if (insightsFocusDimension === 'providers' && cubeProviderRows.length > 0) return true;
    if (insightsFocusDimension === 'credentials' && cubeCredentialRows.length > 0) return true;
    return (
      cubeApiKeyRows.length > 0 ||
      cubeModelRows.length > 0 ||
      cubeProviderRows.length > 0 ||
      apiKeyRows.length > 0 ||
      modelRows.length > 0 ||
      providerRows.length > 0 ||
      credentialRows.length > 0 ||
      timeline.length > 0
    );
  }
  if (canonicalTab === 'efficiency') {
    const sourceRows =
      efficiencyDimension === 'providers'
        ? cubeProviderRows
        : efficiencyDimension === 'apiKeys'
          ? cubeApiKeyRows
          : efficiencyDimension === 'credentials'
            ? cubeCredentialRows
            : cubeModelRows;
    return sourceRows.some(
      (row) =>
        row.pricedCalls > 0 &&
        row.pricedTotalTokens > 0 &&
        (efficiencyIncludePartial || row.isCompletePricing)
    );
  }
  if (canonicalTab === 'performance') {
    if (
      telemetry &&
      (telemetry.model_provider_matrix.length > 0 || telemetry.by_dimension.length > 0)
    ) {
      return true;
    }
    if (cubeTrend && cubeTrend.buckets.length > 0 && cubeTrend.series.length > 0) {
      return true;
    }
    return timeline.length > 0;
  }
  if (canonicalTab === 'stability') {
    if (!telemetry) return false;
    return telemetry.failure_groups.length > 0 || telemetry.substitution_pairs.length > 0;
  }
  if (canonicalTab === 'rhythm') {
    return heatmap.some((point) => point.requestCount > 0);
  }
  return false;
};

export const buildUsageAnalyticsCsvExport = ({
  activeTab,
  timeline,
  modelRows,
  apiKeyRows,
  credentialRows,
  providerRows,
  heatmap,
  cubeApiKeyRows = [],
  cubeModelRows = [],
  cubeProviderRows = [],
  cubeCredentialRows = [],
  cubeTrend = null,
  telemetry = null,
  telemetryTableView = 'cross_provider',
  insightsFocusDimension = 'apiKeys',
  efficiencyDimension = 'models',
  efficiencyIncludePartial = false,
  pricingUnavailable = false,
  timeRange,
}: UsageAnalyticsCsvExportInput): UsageAnalyticsCsvExport | null => {
  const canonicalTab = resolveCanonicalAnalyticsTab(activeTab);
  let table: { headers: string[]; rows: CsvCellValue[][] } = { headers: [], rows: [] };
  if (canonicalTab === 'insights') {
    if (insightsFocusDimension === 'models' && cubeModelRows.length > 0) {
      table = serializeCubeEntityCsv(cubeModelRows, 'models', pricingUnavailable);
    } else if (insightsFocusDimension === 'providers' && cubeProviderRows.length > 0) {
      table = serializeCubeEntityCsv(cubeProviderRows, 'providers', pricingUnavailable);
    } else if (insightsFocusDimension === 'credentials' && cubeCredentialRows.length > 0) {
      table = serializeCubeEntityCsv(cubeCredentialRows, 'credentials', pricingUnavailable);
    } else if (cubeApiKeyRows.length > 0) {
      table = serializeCubeEntityCsv(cubeApiKeyRows, 'apiKeys', pricingUnavailable);
    } else if (cubeModelRows.length > 0) {
      table = serializeCubeEntityCsv(cubeModelRows, 'models', pricingUnavailable);
    } else if (cubeProviderRows.length > 0) {
      table = serializeCubeEntityCsv(cubeProviderRows, 'providers', pricingUnavailable);
    } else if (apiKeyRows.length > 0) {
      table = serializeApiKeyCsv(apiKeyRows, pricingUnavailable);
    } else if (modelRows.length > 0) {
      table = serializeModelCsv(modelRows, pricingUnavailable);
    } else if (providerRows.length > 0) {
      table = serializeProviderCsv(providerRows, pricingUnavailable);
    } else if (credentialRows.length > 0) {
      table = serializeCredentialCsv(credentialRows, pricingUnavailable);
    } else {
      table = serializeTimelineCsv(timeline, pricingUnavailable);
    }
  } else if (canonicalTab === 'efficiency') {
    const sourceRows =
      efficiencyDimension === 'providers'
        ? cubeProviderRows
        : efficiencyDimension === 'apiKeys'
          ? cubeApiKeyRows
          : efficiencyDimension === 'credentials'
            ? cubeCredentialRows
            : cubeModelRows;
    const { visibleRows } = selectEfficiencyRows(sourceRows, efficiencyIncludePartial);
    if (visibleRows.length > 0) {
      table = serializeEfficiencyCsv(visibleRows, pricingUnavailable);
    }
  } else if (canonicalTab === 'performance') {
    if (
      telemetry &&
      (telemetry.model_provider_matrix.length > 0 || telemetry.by_dimension.length > 0)
    ) {
      table = serializeTelemetryCsv(telemetry, telemetryTableView);
    } else if (cubeTrend && cubeTrend.buckets.length > 0 && cubeTrend.series.length > 0) {
      table = serializeCubeTrendCsv(cubeTrend, pricingUnavailable);
    } else {
      table = serializeTimelineCsv(timeline, pricingUnavailable);
    }
  } else if (canonicalTab === 'stability') {
    if (telemetry) {
      table = serializeStabilityCsv(telemetry);
    }
  } else if (canonicalTab === 'rhythm') {
    table = serializeHeatmapCsv(heatmap, pricingUnavailable);
  }

  if (table.rows.length === 0) {
    return null;
  }

  return {
    filename: buildCsvExportFilename(canonicalTab, timeRange),
    content: serializeCsvRows(table.headers, table.rows),
    rowCount: table.rows.length,
  };
};
