import { useEffect, useMemo, useState } from 'react';
import { useTranslation } from 'react-i18next';
import type { ComposeOption } from 'echarts/core';
import type { BarSeriesOption, LineSeriesOption, ScatterSeriesOption } from 'echarts/charts';
import type {
  AxisPointerComponentOption,
  GridComponentOption,
  LegendComponentOption,
  MarkLineComponentOption,
  TitleComponentOption,
  TooltipComponentOption,
} from 'echarts/components';
import { EChartsView } from '@/components/charts/EChartsView';
import { EmptyState } from '@/components/ui/EmptyState';
import { SegmentedTabs, type SegmentedTabItem } from '@/components/ui/SegmentedTabs';
import type {
  AnalyticsCubeResponse,
  AnalyticsTelemetryBucket,
  AnalyticsTelemetryDimensionRow,
  AnalyticsTelemetryGroupedSeries,
  AnalyticsTelemetryResponse,
  AnalyticsTelemetryScatterPoint,
  AnalyticsTelemetrySeriesBy,
  AnalyticsTelemetrySeriesKey,
  AnalyticsTelemetrySeriesPoint,
  AnalyticsTpsMode,
} from '@/services/api/usageService';
import { useThemeStore } from '@/stores';
import { getDataPalette, hexToRgba } from '@/utils/dataPalette';
import {
  formatCompactNumber,
  formatDurationMs,
  formatUsd,
  UNAVAILABLE_COST_DISPLAY,
} from '@/utils/usage';
import { CUBE_COL } from '../model/cubePivot';
import { formatLocalBucketLabel, resolveCredentialMetadata } from '../model/filters';
import type {
  UsageAnalyticsResolvedGranularity,
  UsageCredentialDisplayContext,
  UsagePerformanceView,
} from '../model/types';
import {
  escapeHtml,
  getTooltipOption,
  tooltipHtml,
  tooltipRowHtml,
  useUsageChartTheme,
} from './chartTheme';
import styles from '../UsageAnalyticsPage.module.scss';
import panelStyles from '../components/PerformancePanels.module.scss';

type PerformanceChartOption = ComposeOption<
  | BarSeriesOption
  | LineSeriesOption
  | ScatterSeriesOption
  | AxisPointerComponentOption
  | GridComponentOption
  | TitleComponentOption
  | TooltipComponentOption
  | LegendComponentOption
  | MarkLineComponentOption
>;

type ChartPanelMode = 'timeline' | 'scatter' | 'perf_cost';
type ScatterScaleMode = 'p99' | 'all' | 'log';
type CompareMetricKey = 'tps' | 'ttft' | 'latency';
type CompareStatKey = 'p50' | 'p95' | 'avg';

const LOW_SAMPLE_THRESHOLD = 5;

interface ScatterDatum {
  value: [number, number];
  point: AnalyticsTelemetryScatterPoint;
}

interface PerfCostDatum {
  value: [number, number];
  symbolSize: number;
  itemStyle: {
    color: string;
    borderColor: string;
    borderWidth: number;
    borderType?: 'solid' | 'dashed' | 'dotted';
  };
  emphasis?: {
    scale?: number;
    itemStyle?: {
      borderWidth?: number;
      shadowBlur?: number;
      shadowColor?: string;
    };
  };
  meta: {
    label: string;
    model: string;
    provider: string;
    ttftMs: number;
    tps: number;
    calls: number;
    failureRatePct: number;
    ttftSamples: number;
    tpsSamples: number;
    costPerMillion: number | null;
    pricingStatus: 'priced' | 'partial' | 'unpriced';
  };
}
interface TimelineSlot {
  bucketMs: number;
  bucket: AnalyticsTelemetryBucket | null;
}

interface BucketMetricValues {
  min: number | null;
  avg: number | null;
  max: number | null;
}

interface TrendAnomalySummary {
  tone: 'steady' | 'warn';
  text: string;
}

const HOUR_MS = 3_600_000;
const DAY_MS = 86_400_000;
const MAX_HOUR_GAP_SLOTS = 744;
const MAX_DAY_GAP_SLOTS = 366;

const isFiniteNumber = (value: number | null | undefined): value is number =>
  typeof value === 'number' && Number.isFinite(value);

const computePercentile = (values: number[], p: number): number => {
  if (values.length === 0) return 0;
  const sorted = [...values].sort((a, b) => a - b);
  const rank = Math.ceil((p / 100) * sorted.length) - 1;
  const idx = Math.max(0, Math.min(sorted.length - 1, rank));
  return sorted[idx];
};

const readScatterPoint = (raw: unknown): AnalyticsTelemetryScatterPoint | null => {
  if (!raw || typeof raw !== 'object' || !('data' in raw)) return null;
  const data = raw.data;
  if (!data || typeof data !== 'object' || !('point' in data)) return null;
  const pt = data.point;
  if (!pt || typeof pt !== 'object' || !('ttft_ms' in pt) || !('latency_ms' in pt)) return null;
  return pt as AnalyticsTelemetryScatterPoint;
};

const readAxisDatum = (
  raw: unknown
): { axisValueLabel?: string; dataIndex?: number; seriesName?: string; value?: number | null } => {
  if (!raw || typeof raw !== 'object') return {};
  return {
    axisValueLabel:
      'axisValueLabel' in raw && typeof raw.axisValueLabel === 'string'
        ? raw.axisValueLabel
        : undefined,
    dataIndex:
      'dataIndex' in raw && typeof raw.dataIndex === 'number' ? raw.dataIndex : undefined,
    seriesName:
      'seriesName' in raw && typeof raw.seriesName === 'string' ? raw.seriesName : undefined,
    value: 'value' in raw && typeof raw.value === 'number' ? raw.value : null,
  };
};

const readBucketMetric = (
  bucket: AnalyticsTelemetryBucket,
  metric: 'ttft' | 'latency' | 'tps',
  useLegacyP50: boolean
): BucketMetricValues => {
  if (metric === 'ttft') {
    return {
      min: isFiniteNumber(bucket.ttft_min_ms) ? bucket.ttft_min_ms : null,
      avg: useLegacyP50
        ? isFiniteNumber(bucket.ttft_p50_ms)
          ? bucket.ttft_p50_ms
          : null
        : isFiniteNumber(bucket.ttft_avg_ms)
          ? bucket.ttft_avg_ms
          : null,
      max: useLegacyP50
        ? isFiniteNumber(bucket.ttft_p95_ms)
          ? bucket.ttft_p95_ms
          : null
        : isFiniteNumber(bucket.ttft_max_ms)
          ? bucket.ttft_max_ms
          : null,
    };
  }
  if (metric === 'latency') {
    return {
      min: isFiniteNumber(bucket.latency_min_ms) ? bucket.latency_min_ms : null,
      avg: useLegacyP50
        ? isFiniteNumber(bucket.latency_p50_ms)
          ? bucket.latency_p50_ms
          : null
        : isFiniteNumber(bucket.latency_avg_ms)
          ? bucket.latency_avg_ms
          : null,
      max: useLegacyP50
        ? isFiniteNumber(bucket.latency_p95_ms)
          ? bucket.latency_p95_ms
          : null
        : isFiniteNumber(bucket.latency_max_ms)
          ? bucket.latency_max_ms
          : null,
    };
  }
  return {
    min: isFiniteNumber(bucket.tps_min) ? bucket.tps_min : null,
    avg: useLegacyP50
      ? isFiniteNumber(bucket.tps_p50)
        ? bucket.tps_p50
        : null
      : isFiniteNumber(bucket.tps_avg)
        ? bucket.tps_avg
        : null,
    max: useLegacyP50
      ? isFiniteNumber(bucket.tps_p95)
        ? bucket.tps_p95
        : null
      : isFiniteNumber(bucket.tps_max)
        ? bucket.tps_max
        : null,
  };
};

const expandBucketSlots = (
  buckets: AnalyticsTelemetryBucket[],
  granularity: 'hour' | 'day'
): TimelineSlot[] => {
  if (buckets.length === 0) return [];
  const sorted = [...buckets].sort((a, b) => a.bucket_ms - b.bucket_ms);
  const step = granularity === 'day' ? DAY_MS : HOUR_MS;
  const maxSlots = granularity === 'day' ? MAX_DAY_GAP_SLOTS : MAX_HOUR_GAP_SLOTS;
  const slots: TimelineSlot[] = [];

  for (let i = 0; i < sorted.length; i += 1) {
    const current = sorted[i];
    if (i > 0) {
      const prevMs = sorted[i - 1].bucket_ms;
      const delta = current.bucket_ms - prevMs;
      if (delta > step * 1.5) {
        const missingSteps = Math.floor(delta / step) - 1;
        if (missingSteps > 0 && slots.length + missingSteps + (sorted.length - i) <= maxSlots) {
          for (let s = 1; s <= missingSteps; s += 1) {
            const gapMs = prevMs + s * step;
            if (gapMs + step * 0.5 < current.bucket_ms) {
              slots.push({ bucketMs: gapMs, bucket: null });
            }
          }
        } else if (missingSteps > 0) {
          slots.push({ bucketMs: prevMs + step, bucket: null });
        }
      }
    }
    slots.push({ bucketMs: current.bucket_ms, bucket: current });
  }

  return slots;
};

const formatShortSlotTime = (bucketMs: number, granularity: 'hour' | 'day'): string => {
  const full = formatLocalBucketLabel(bucketMs, granularity);
  if (granularity === 'hour') {
    const parts = full.split(' ');
    return parts.length > 1 ? parts[parts.length - 1] : full;
  }
  return full;
};

export interface PerformanceChartProps {
  buckets: AnalyticsTelemetryBucket[];
  scatter: AnalyticsTelemetryScatterPoint[];
  summary?: AnalyticsTelemetryResponse['summary'];
  granularity: UsageAnalyticsResolvedGranularity;
  view: UsagePerformanceView;
  onViewChange: (view: UsagePerformanceView) => void;
  tpsMode: AnalyticsTpsMode;
  loading?: boolean;
  groupedSeries?: AnalyticsTelemetryGroupedSeries[];
  groupedSeriesBy?: AnalyticsTelemetrySeriesBy;
  selectedCompareKeys?: AnalyticsTelemetrySeriesKey[];
  responseSeriesBy?: AnalyticsTelemetrySeriesBy;
  seriesUnavailableReason?: string;
  onClearCompareSeries?: () => void;
  matrixRows?: AnalyticsTelemetryDimensionRow[];
  dimensionRows?: AnalyticsTelemetryDimensionRow[];
  cube?: AnalyticsCubeResponse | null;
  filteredCubeRows?: number[][];
  pricingUnavailable?: boolean;
  credentialDisplayContext?: UsageCredentialDisplayContext;
}

function readSeriesPointMetric(
  point: AnalyticsTelemetrySeriesPoint | undefined,
  metric: CompareMetricKey,
  stat: CompareStatKey
): { value: number | null; samples: number; sampled: boolean } {
  if (!point) return { value: null, samples: 0, sampled: false };
  if (metric === 'tps') {
    const value =
      stat === 'p50' ? point.tps_p50 : stat === 'p95' ? point.tps_p95 : point.tps_avg;
    return {
      value: point.tps_samples > 0 && isFiniteNumber(value) ? value : null,
      samples: point.tps_samples,
      sampled: point.tps_sampled,
    };
  }
  if (metric === 'ttft') {
    const value =
      stat === 'p50' ? point.ttft_p50_ms : stat === 'p95' ? point.ttft_p95_ms : point.ttft_avg_ms;
    return {
      value: point.ttft_samples > 0 && isFiniteNumber(value) ? value : null,
      samples: point.ttft_samples,
      sampled: point.ttft_sampled,
    };
  }
  const value =
    stat === 'p50'
      ? point.latency_p50_ms
      : stat === 'p95'
        ? point.latency_p95_ms
        : point.latency_avg_ms;
  return {
    value: point.latency_samples > 0 && isFiniteNumber(value) ? value : null,
    samples: point.latency_samples,
    sampled: point.latency_sampled,
  };
}

export function PerformanceChart({
  buckets,
  scatter,
  summary,
  granularity,
  view,
  onViewChange,
  tpsMode,
  loading = false,
  groupedSeries,
  groupedSeriesBy,
  selectedCompareKeys,
  responseSeriesBy,
  seriesUnavailableReason,
  onClearCompareSeries,
  matrixRows = [],
  dimensionRows = [],
  cube = null,
  filteredCubeRows = [],
  pricingUnavailable = false,
  credentialDisplayContext,
}: PerformanceChartProps) {
  const { t } = useTranslation();
  const resolvedTheme = useThemeStore((state) => state.resolvedTheme);
  const chartTheme = useUsageChartTheme();
  const palette = useMemo(() => getDataPalette(resolvedTheme), [resolvedTheme]);
  const [scatterScale, setScatterScale] = useState<ScatterScaleMode>('p99');
  const [perfCostMode, setPerfCostMode] = useState(false);
  const [showOverviewWithCompare, setShowOverviewWithCompare] = useState(false);
  const [compareMetric, setCompareMetric] = useState<CompareMetricKey>('tps');
  const [compareStat, setCompareStat] = useState<CompareStatKey>('p50');
  const [isNarrowViewport, setIsNarrowViewport] = useState<boolean>(() =>
    typeof window !== 'undefined' && typeof window.matchMedia === 'function'
      ? window.matchMedia('(max-width: 640px)').matches
      : false
  );

  useEffect(() => {
    if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return;
    const mql = window.matchMedia('(max-width: 640px)');
    const sync = () => setIsNarrowViewport(mql.matches);
    sync();
    if (typeof mql.addEventListener === 'function') {
      mql.addEventListener('change', sync);
      return () => mql.removeEventListener('change', sync);
    }
    return undefined;
  }, []);
  const activeGroupedSeries = useMemo(() => {
    if (!groupedSeries || groupedSeries.length === 0) return [];
    if (responseSeriesBy && groupedSeriesBy && responseSeriesBy !== groupedSeriesBy) {
      return [];
    }
    if (selectedCompareKeys) {
      if (selectedCompareKeys.length === 0) return [];
      const allowed = new Set(
        selectedCompareKeys.map(
          (item) => `${item.key.trim()}\u0000${item.secondary_key?.trim() ?? ''}`
        )
      );
      return groupedSeries.filter((entry) =>
        allowed.has(`${entry.key.trim()}\u0000${entry.secondary_key?.trim() ?? ''}`)
      );
    }
    return groupedSeries;
  }, [groupedSeries, groupedSeriesBy, responseSeriesBy, selectedCompareKeys]);

  const panelMode: ChartPanelMode = perfCostMode
    ? 'perf_cost'
    : view === 'scatter'
      ? 'scatter'
      : 'timeline';
  const hasGroupedSeries = activeGroupedSeries.length > 0;
  const showSeriesCapNotice = Boolean(
    panelMode === 'timeline' &&
      !hasGroupedSeries &&
      seriesUnavailableReason &&
      selectedCompareKeys &&
      selectedCompareKeys.length > 0
  );
  const isMultiSeriesCompareActive =
    panelMode === 'timeline' && hasGroupedSeries && !showOverviewWithCompare;
  const resolvedGranularity: 'hour' | 'day' = granularity === 'day' ? 'day' : 'hour';

  const modeTabs = useMemo<SegmentedTabItem<ChartPanelMode>[]>(
    () => [
      { id: 'timeline', label: t('usage_analytics.telemetry_view_timeline') },
      { id: 'scatter', label: t('usage_analytics.telemetry_view_outliers') },
      {
        id: 'perf_cost',
        label: t('usage_analytics.telemetry_view_perf_cost'),
        testId: 'perf-view-perf-cost',
      },
    ],
    [t]
  );

  const scatterScaleTabs = useMemo<SegmentedTabItem<ScatterScaleMode>[]>(
    () => [
      { id: 'p99', label: t('usage_analytics.telemetry_scatter_scale_p99'), testId: 'scatter-scale-p99' },
      { id: 'all', label: t('usage_analytics.telemetry_scatter_scale_all'), testId: 'scatter-scale-all' },
      { id: 'log', label: t('usage_analytics.telemetry_scatter_scale_log'), testId: 'scatter-scale-log' },
    ],
    [t]
  );

  const compareViewTabs = useMemo<SegmentedTabItem<'compare' | 'overview'>[]>(
    () => [
      {
        id: 'compare',
        label: t('usage_analytics.telemetry_compare_tab_multi', {
          count: activeGroupedSeries.length,
        }),
        testId: 'perf-compare-mode-multi',
      },
      {
        id: 'overview',
        label: t('usage_analytics.telemetry_compare_tab_overview'),
        testId: 'perf-compare-mode-overview',
      },
    ],
    [activeGroupedSeries.length, t]
  );

  const compareMetricTabs = useMemo<SegmentedTabItem<CompareMetricKey>[]>(
    () => [
      { id: 'tps', label: t('usage_analytics.telemetry_compare_metric_tps'), testId: 'perf-compare-metric-tps' },
      { id: 'ttft', label: t('usage_analytics.telemetry_compare_metric_ttft'), testId: 'perf-compare-metric-ttft' },
      {
        id: 'latency',
        label: t('usage_analytics.telemetry_compare_metric_latency'),
        testId: 'perf-compare-metric-latency',
      },
    ],
    [t]
  );

  const compareStatTabs = useMemo<SegmentedTabItem<CompareStatKey>[]>(
    () => [
      { id: 'p50', label: 'P50', testId: 'perf-compare-stat-p50' },
      { id: 'p95', label: 'P95', testId: 'perf-compare-stat-p95' },
      { id: 'avg', label: t('usage_analytics.telemetry_series_avg'), testId: 'perf-compare-stat-avg' },
    ],
    [t]
  );

  const perfCostPoints = useMemo<PerfCostDatum[]>(() => {
    const attributedMatrix = matrixRows.filter(
      (row) => row.key && row.key !== '-' && row.secondary_key && row.secondary_key !== '-'
    );
    const sourceRows = attributedMatrix.length > 0 ? attributedMatrix : dimensionRows;
    const isPairMode = attributedMatrix.length > 0;

    const costMap = new Map<
      string,
      { calls: number; pricedCalls: number; pricedTotalTokens: number; costUsd: number }
    >();
    if (cube && !pricingUnavailable && filteredCubeRows.length > 0) {
      for (const row of filteredCubeRows) {
        const model = cube.dims.models[row[CUBE_COL.MODEL_IDX]] ?? '';
        const provider = cube.dims.providers[row[CUBE_COL.PROVIDER_IDX]] ?? '';
        const mapKey = isPairMode ? `${model}\u0000${provider}` : model;
        if (!model) continue;
        const prev = costMap.get(mapKey) ?? {
          calls: 0,
          pricedCalls: 0,
          pricedTotalTokens: 0,
          costUsd: 0,
        };
        const rowCalls = row[CUBE_COL.CALLS] ?? 0;
        const rowPricedCalls = row[CUBE_COL.PRICED_CALLS] ?? 0;
        const rowTotalTokens = row[CUBE_COL.TOTAL_TOKENS] ?? 0;
        const rowPricedTokens =
          row.length > CUBE_COL.PRICED_TOTAL_TOKENS &&
          Number.isFinite(row[CUBE_COL.PRICED_TOTAL_TOKENS])
            ? row[CUBE_COL.PRICED_TOTAL_TOKENS]
            : rowPricedCalls >= rowCalls
              ? rowTotalTokens
              : 0;
        prev.calls += rowCalls;
        prev.pricedCalls += rowPricedCalls;
        prev.pricedTotalTokens += rowPricedTokens;
        prev.costUsd += row[CUBE_COL.COST_USD] ?? 0;
        costMap.set(mapKey, prev);
      }
    }

    const rawPoints: Array<{
      label: string;
      model: string;
      provider: string;
      ttftMs: number;
      tps: number;
      calls: number;
      failureRatePct: number;
      ttftSamples: number;
      tpsSamples: number;
      costPerMillion: number | null;
      pricingStatus: 'priced' | 'partial' | 'unpriced';
    }> = [];

    for (const row of sourceRows) {
      const ttftVal =
        row.ttft.samples > 0 && isFiniteNumber(row.ttft.p50)
          ? row.ttft.p50
          : row.ttft.samples > 0 && isFiniteNumber(row.ttft.avg)
            ? row.ttft.avg
            : null;
      const tpsVal =
        row.tps.samples > 0 && isFiniteNumber(row.tps.p50)
          ? row.tps.p50
          : row.tps.samples > 0 && isFiniteNumber(row.tps.avg)
            ? row.tps.avg
            : null;
      if (ttftVal === null || tpsVal === null) continue;

      const model = row.key;
      const provider = isPairMode ? (row.secondary_key ?? '') : '';
      const mapKey = isPairMode ? `${model}\u0000${provider}` : model;
      const costAgg = costMap.get(mapKey);
      let costPerMillion: number | null = null;
      let pricingStatus: 'priced' | 'partial' | 'unpriced' = 'unpriced';
      const historicalBandingPartial = Boolean(cube?.pricing?.historical_banding_partial);
      if (costAgg && !pricingUnavailable && costAgg.pricedCalls > 0) {
        if (
          !historicalBandingPartial &&
          costAgg.pricedTotalTokens > 0 &&
          costAgg.calls === row.calls &&
          costAgg.pricedCalls >= row.calls
        ) {
          costPerMillion = (costAgg.costUsd * 1_000_000) / costAgg.pricedTotalTokens;
          pricingStatus = 'priced';
        } else {
          pricingStatus = 'partial';
        }
      }
      const failureRatePct =
        row.calls > 0 ? Math.min(100, Math.max(0, (row.failed_calls / row.calls) * 100)) : 0;
      rawPoints.push({
        label: provider ? `${model} · ${provider}` : model,
        model,
        provider,
        ttftMs: ttftVal,
        tps: tpsVal,
        calls: row.calls,
        failureRatePct,
        ttftSamples: row.ttft.samples,
        tpsSamples: row.tps.samples,
        costPerMillion,
        pricingStatus,
      });
    }

    const maxCalls = Math.max(1, ...rawPoints.map((pt) => pt.calls));
    const pricedCosts = rawPoints
      .map((pt) => pt.costPerMillion)
      .filter((v): v is number => v !== null && Number.isFinite(v));
    const minCost = pricedCosts.length > 0 ? Math.min(...pricedCosts) : 0;
    const maxCost = pricedCosts.length > 0 ? Math.max(...pricedCosts) : 0;

    const isDark = resolvedTheme === 'dark';
    const pickCostColor = (costPerMillion: number | null): string => {
      if (costPerMillion === null) return palette.slateMuted;
      if (maxCost <= minCost) return palette.blue;
      const ratio = (costPerMillion - minCost) / (maxCost - minCost);
      if (ratio <= 0.33) return palette.teal;
      if (ratio <= 0.66) return palette.blue;
      return palette.amber;
    };

    return rawPoints.map((pt) => {
      const sizeRatio = Math.sqrt(pt.calls / maxCalls);
      const symbolSize = Math.round(14 + sizeRatio * 26);
      const isPriced = pt.costPerMillion !== null;
      const fill = pickCostColor(pt.costPerMillion);
      return {
        value: [pt.ttftMs, pt.tps],
        symbolSize,
        itemStyle: {
          color: hexToRgba(fill, isPriced ? (isDark ? 0.36 : 0.24) : isDark ? 0.2 : 0.14),
          borderColor: fill,
          borderWidth: isPriced ? 1.75 : 1.5,
          ...(isPriced ? {} : { borderType: 'dashed' as const }),
        },
        emphasis: {
          scale: 1.15,
          itemStyle: {
            borderWidth: 2.25,
            shadowBlur: 12,
            shadowColor: hexToRgba(fill, isDark ? 0.42 : 0.28),
          },
        },
        meta: pt,
      };
    });
  }, [cube, dimensionRows, filteredCubeRows, matrixRows, palette, pricingUnavailable, resolvedTheme]);
  const hasAnyAvg = useMemo(
    () =>
      buckets.some(
        (b) =>
          isFiniteNumber(b.latency_avg_ms) ||
          isFiniteNumber(b.ttft_avg_ms) ||
          isFiniteNumber(b.tps_avg)
      ),
    [buckets]
  );

  const hasAnyLegacyP50 = useMemo(
    () =>
      buckets.some(
        (b) =>
          isFiniteNumber(b.latency_p50_ms) ||
          isFiniteNumber(b.ttft_p50_ms) ||
          isFiniteNumber(b.tps_p50)
      ),
    [buckets]
  );

  const useLegacyP50 = !hasAnyAvg && hasAnyLegacyP50;

  const isEmpty = useMemo(() => {
    if (panelMode === 'perf_cost') return perfCostPoints.length === 0;
    if (panelMode === 'scatter') return scatter.length === 0;
    if (buckets.length === 0) return true;
    return !hasAnyAvg && !hasAnyLegacyP50 && !buckets.some((b) => b.calls > 0);
  }, [buckets, hasAnyAvg, hasAnyLegacyP50, panelMode, perfCostPoints.length, scatter.length]);
  const isElevatedFailureBucket = (bucket: AnalyticsTelemetryBucket): boolean => {
    if (bucket.failed_calls <= 0) return false;
    if (bucket.calls > 0 && bucket.failed_calls >= bucket.calls) return true;
    const rate = bucket.calls > 0 ? bucket.failed_calls / bucket.calls : 0;
    return bucket.failed_calls >= 3 && rate >= 0.03;
  };

  const anomalySummary = useMemo<TrendAnomalySummary | null>(() => {
    if (isEmpty) return null;
    if (panelMode === 'perf_cost' || isMultiSeriesCompareActive) return null;

    if (panelMode === 'scatter') {
      const valid = scatter.filter(
        (pt) =>
          Number.isFinite(pt.ttft_ms) &&
          Number.isFinite(pt.latency_ms) &&
          pt.ttft_ms >= 0 &&
          pt.latency_ms >= 0
      );
      if (valid.length === 0) return null;
      let failedCount = 0;
      let maxLatency = 0;
      let maxTtft = 0;
      for (const pt of valid) {
        if (pt.failed) failedCount += 1;
        if (pt.latency_ms > maxLatency) maxLatency = pt.latency_ms;
        if (pt.ttft_ms > maxTtft) maxTtft = pt.ttft_ms;
      }
      const text =
        failedCount > 0
          ? t('usage_analytics.telemetry_scatter_summary', {
              total: formatCompactNumber(valid.length),
              failed: formatCompactNumber(failedCount),
              maxLatency: formatDurationMs(maxLatency),
              maxTtft: formatDurationMs(maxTtft),
            })
          : t('usage_analytics.telemetry_scatter_summary_clean', {
              total: formatCompactNumber(valid.length),
              maxLatency: formatDurationMs(maxLatency),
              maxTtft: formatDurationMs(maxTtft),
            });
      return {
        tone: failedCount > 0 ? 'warn' : 'steady',
        text,
      };
    }

    if (buckets.length === 0) return null;

    let latSum = 0;
    let latCount = 0;
    let tpsSum = 0;
    let tpsCount = 0;
    let worstLatBucket: AnalyticsTelemetryBucket | null = null;
    let worstLatVal = -1;
    let lowestTpsBucket: AnalyticsTelemetryBucket | null = null;
    let lowestTpsVal = Number.POSITIVE_INFINITY;
    let worstFailBucket: AnalyticsTelemetryBucket | null = null;
    let worstFailScore = 0;

    for (const bucket of buckets) {
      const lat = readBucketMetric(bucket, 'latency', useLegacyP50).avg;
      const tps = readBucketMetric(bucket, 'tps', useLegacyP50).avg;

      if (lat !== null) {
        latSum += lat;
        latCount += 1;
        if (
          lat > worstLatVal ||
          (lat === worstLatVal &&
            worstLatBucket &&
            bucket.failed_calls > worstLatBucket.failed_calls)
        ) {
          worstLatVal = lat;
          worstLatBucket = bucket;
        }
      }
      if (tps !== null && tps > 0) {
        tpsSum += tps;
        tpsCount += 1;
        if (tps < lowestTpsVal) {
          lowestTpsVal = tps;
          lowestTpsBucket = bucket;
        }
      }
      if (isElevatedFailureBucket(bucket)) {
        const rate = bucket.calls > 0 ? bucket.failed_calls / bucket.calls : 1;
        const score = bucket.failed_calls * (1 + rate * 10);
        if (score > worstFailScore) {
          worstFailScore = score;
          worstFailBucket = bucket;
        }
      }
    }

    const baselineLat =
      summary && isFiniteNumber(summary.latency.avg) && !useLegacyP50
        ? summary.latency.avg
        : latCount > 0
          ? latSum / latCount
          : null;
    const baselineTps =
      summary && isFiniteNumber(summary.tps.avg) && !useLegacyP50
        ? summary.tps.avg
        : tpsCount > 0
          ? tpsSum / tpsCount
          : null;

    const parts: string[] = [];

    const hasNotableLatPeak =
      worstLatBucket !== null &&
      worstLatVal > 0 &&
      ((baselineLat !== null && baselineLat > 0 && worstLatVal >= baselineLat * 1.15) ||
        worstLatVal >= 2500 ||
        isElevatedFailureBucket(worstLatBucket));

    if (hasNotableLatPeak && worstLatBucket) {
      const slotLabel = formatShortSlotTime(worstLatBucket.bucket_ms, resolvedGranularity);
      const ttftAvg = readBucketMetric(worstLatBucket, 'ttft', useLegacyP50).avg;
      const ttftShare =
        ttftAvg !== null && worstLatVal > 0
          ? Math.round(Math.min(1, Math.max(0, ttftAvg / worstLatVal)) * 100)
          : null;
      const details: string[] = [];
      if (ttftShare !== null) {
        details.push(
          t('usage_analytics.telemetry_trend_summary_ttft_share', { pct: ttftShare })
        );
      }
      if (
        worstFailBucket &&
        worstFailBucket.bucket_ms === worstLatBucket.bucket_ms
      ) {
        details.push(
          t('usage_analytics.telemetry_trend_summary_failed', {
            count: formatCompactNumber(worstLatBucket.failed_calls),
          })
        );
      }
      const headline = t('usage_analytics.telemetry_trend_summary_latency_peak', {
        time: slotLabel,
        value: formatDurationMs(worstLatVal),
      });
      parts.push(details.length > 0 ? `${headline}（${details.join('，')}）` : headline);
    }

    if (
      worstFailBucket !== null &&
      (!hasNotableLatPeak ||
        !worstLatBucket ||
        worstFailBucket.bucket_ms !== worstLatBucket.bucket_ms)
    ) {
      const slotLabel = formatShortSlotTime(worstFailBucket.bucket_ms, resolvedGranularity);
      const ratePct =
        worstFailBucket.calls > 0
          ? ((worstFailBucket.failed_calls / worstFailBucket.calls) * 100).toFixed(1)
          : '100.0';
      parts.push(
        t('usage_analytics.telemetry_trend_summary_failed_rate', {
          time: slotLabel,
          count: formatCompactNumber(worstFailBucket.failed_calls),
          rate: ratePct,
        })
      );
    }

    const hasNotableTpsDip =
      lowestTpsBucket !== null &&
      Number.isFinite(lowestTpsVal) &&
      tpsCount >= 2 &&
      baselineTps !== null &&
      baselineTps > 0 &&
      lowestTpsVal <= baselineTps * 0.88;

    if (hasNotableTpsDip && lowestTpsBucket) {
      const slotLabel = formatShortSlotTime(lowestTpsBucket.bucket_ms, resolvedGranularity);
      parts.push(
        t('usage_analytics.telemetry_trend_summary_tps_low', {
          time: slotLabel,
          value: `${lowestTpsVal.toFixed(1)} tok/s`,
        })
      );
    }

    if (parts.length === 0) {
      return {
        tone: 'steady',
        text: t('usage_analytics.telemetry_trend_summary_steady'),
      };
    }

    return {
      tone: 'warn',
      text: parts.join(' · '),
    };
  }, [
    buckets,
    isEmpty,
    isMultiSeriesCompareActive,
    panelMode,
    resolvedGranularity,
    scatter,
    summary,
    t,
    useLegacyP50,
  ]);

  const { option, clippedOutliersCount } = useMemo<{
    option: PerformanceChartOption;
    clippedOutliersCount: number;
  }>(() => {
    if (panelMode === 'perf_cost') {
      const tpsUnit = tpsMode === 'include_ttft' ? 'tok/s (incl. TTFT)' : 'tok/s';
      return {
        clippedOutliersCount: 0,
        option: {
          animation: false,
          grid: { left: 58, right: 24, top: 24, bottom: 48 },
          tooltip: {
            ...getTooltipOption(chartTheme),
            trigger: 'item',
            formatter: (raw: unknown) => {
              if (!raw || typeof raw !== 'object' || !('data' in raw)) return '';
              const datum = raw.data as PerfCostDatum | undefined;
              const m = datum?.meta;
              if (!m) return '';
              const costDisplay =
                m.pricingStatus === 'priced' && m.costPerMillion !== null
                  ? `${formatUsd(m.costPerMillion)} / 1M tok`
                  : m.pricingStatus === 'partial'
                    ? t('usage_analytics.telemetry_perf_cost_partial_pricing')
                    : t('usage_analytics.telemetry_perf_cost_unpriced');
              const dotHtml = (color: string) =>
                `<span style="display:inline-block;width:7px;height:7px;border-radius:50%;background:${color};margin-right:6px"></span>`;
              const rows = [
                tooltipRowHtml(
                  chartTheme,
                  `${dotHtml(palette.cyan)}TTFT (P50)`,
                  escapeHtml(formatDurationMs(m.ttftMs))
                ),
                tooltipRowHtml(
                  chartTheme,
                  `${dotHtml(palette.teal)}TPS (P50)`,
                  escapeHtml(`${m.tps.toFixed(1)} ${tpsUnit}`)
                ),
                tooltipRowHtml(
                  chartTheme,
                  `${dotHtml(datum?.itemStyle?.borderColor || palette.slateMuted)}${escapeHtml(
                    t('usage_analytics.telemetry_perf_cost_unit_label')
                  )}`,
                  escapeHtml(costDisplay)
                ),
                tooltipRowHtml(
                  chartTheme,
                  escapeHtml(t('usage_analytics.col_requests')),
                  escapeHtml(formatCompactNumber(m.calls))
                ),
                tooltipRowHtml(
                  chartTheme,
                  `${m.failureRatePct >= 5 ? dotHtml(palette.red) : ''}${escapeHtml(
                    t('usage_analytics.col_failure_rate')
                  )}`,
                  escapeHtml(`${m.failureRatePct.toFixed(1)}%`)
                ),
                tooltipRowHtml(
                  chartTheme,
                  escapeHtml(t('usage_analytics.telemetry_perf_cost_samples_label')),
                  escapeHtml(
                    `TTFT ${formatCompactNumber(m.ttftSamples)} · TPS ${formatCompactNumber(m.tpsSamples)}`
                  )
                ),
              ].join('');
              return tooltipHtml(chartTheme, rows, escapeHtml(m.label));
            },
          },
          xAxis: {
            type: 'value',
            name: 'TTFT P50',
            nameLocation: 'middle',
            nameGap: 30,
            nameTextStyle: { color: chartTheme.surface.axisLabel, fontSize: 11 },
            axisLabel: {
              color: chartTheme.surface.axisLabel,
              fontSize: 11,
              formatter: (val: number) => formatDurationMs(val),
            },
            axisLine: { lineStyle: { color: chartTheme.surface.axisLine } },
            splitLine: { lineStyle: { color: chartTheme.surface.splitLine, type: 'dashed' } },
          },
          yAxis: {
            type: 'value',
            name: 'TPS P50 (tok/s)',
            nameTextStyle: { color: chartTheme.surface.axisLabel, fontSize: 11 },
            axisLabel: {
              color: chartTheme.surface.axisLabel,
              fontSize: 11,
              formatter: (val: number) => `${val}`,
            },
            axisLine: { lineStyle: { color: chartTheme.surface.axisLine } },
            splitLine: { lineStyle: { color: chartTheme.surface.splitLine, type: 'dashed' } },
          },
          series: [
            {
              type: 'scatter',
              name: t('usage_analytics.telemetry_view_perf_cost'),
              data: perfCostPoints,
              emphasis: { scale: 1.15 },
            },
          ],
        },
      };
    }

    if (isMultiSeriesCompareActive && activeGroupedSeries.length > 0) {
      const slots = expandBucketSlots(buckets, resolvedGranularity);
      const labels = slots.map((slot) => formatLocalBucketLabel(slot.bucketMs, resolvedGranularity));
      const compareColors = [
        palette.blue,
        palette.amber,
        palette.violet,
        palette.emerald,
        palette.pink,
      ];
      const formatSeriesDisplayName = (entry: AnalyticsTelemetryGroupedSeries): string => {
        if (entry.secondary_key) {
          return `${entry.key} · ${entry.secondary_key}`;
        }
        if (groupedSeriesBy === 'credential') {
          return resolveCredentialMetadata(entry.key, credentialDisplayContext).label;
        }
        return entry.key;
      };
      const seriesLookups = activeGroupedSeries.map((entry) => {
        const byBucket = new Map<number, AnalyticsTelemetrySeriesPoint>();
        for (const pt of entry.points) {
          byBucket.set(pt.bucket_ms, pt);
        }
        return {
          name: formatSeriesDisplayName(entry),
          byBucket,
        };
      });

      const lineSeries: LineSeriesOption[] = seriesLookups.map((item, sIdx) => {
        const color = compareColors[sIdx % compareColors.length];
        const values = slots.map((slot) => {
          const pt = item.byBucket.get(slot.bucketMs);
          return readSeriesPointMetric(pt, compareMetric, compareStat).value;
        });
        const hasIsolated = values.some(
          (val, idx) =>
            val !== null &&
            (idx === 0 || values[idx - 1] === null) &&
            (idx === values.length - 1 || values[idx + 1] === null)
        );
        return {
          name: item.name,
          type: 'line',
          smooth: 0.2,
          smoothMonotone: 'x',
          connectNulls: false,
          showSymbol: hasIsolated,
          symbolSize: 6,
          lineStyle: { width: 2.2, color },
          itemStyle: { color },
          data: values,
        };
      });

      return {
        clippedOutliersCount: 0,
        option: {
          animation: false,
          color: compareColors,
          legend: {
            top: 4,
            left: 8,
            type: 'scroll',
            textStyle: { color: chartTheme.surface.axisLabel, fontSize: 11 },
          },
          grid: { left: 58, right: 20, top: 40, bottom: 32 },
          tooltip: {
            ...getTooltipOption(chartTheme),
            trigger: 'axis',
            formatter: (raw: unknown) => {
              const items = Array.isArray(raw) ? raw : [raw];
              const first = readAxisDatum(items[0]);
              const slotIdx = first.dataIndex ?? -1;
              const slot = slotIdx >= 0 ? slots[slotIdx] : undefined;
              const heading = first.axisValueLabel || '';
              const rows = seriesLookups
                .map((lookup, idx) => {
                  const pt = slot ? lookup.byBucket.get(slot.bucketMs) : undefined;
                  const stats = readSeriesPointMetric(pt, compareMetric, compareStat);
                  const color = compareColors[idx % compareColors.length];
                  const dot = `<span style="display:inline-block;width:7px;height:7px;border-radius:50%;background:${color};margin-right:6px"></span>`;
                  if (stats.value === null) {
                    return tooltipRowHtml(
                      chartTheme,
                      `${dot}${escapeHtml(lookup.name)}`,
                      escapeHtml(UNAVAILABLE_COST_DISPLAY)
                    );
                  }
                  const formatted =
                    compareMetric === 'tps'
                      ? `${stats.value.toFixed(1)} tok/s`
                      : formatDurationMs(stats.value);
                  const flags: string[] = [`n=${formatCompactNumber(stats.samples)}`];
                  if (stats.sampled) flags.push(t('usage_analytics.telemetry_sampled_short'));
                  if (stats.samples > 0 && stats.samples < LOW_SAMPLE_THRESHOLD) {
                    flags.push(t('usage_analytics.telemetry_low_sample_short'));
                  }
                  return tooltipRowHtml(
                    chartTheme,
                    `${dot}${escapeHtml(lookup.name)}`,
                    escapeHtml(`${formatted} (${flags.join(' · ')})`)
                  );
                })
                .join('');
              return tooltipHtml(chartTheme, rows, escapeHtml(heading));
            },
          },
          xAxis: {
            type: 'category',
            data: labels,
            axisLabel: { color: chartTheme.surface.axisLabel, fontSize: 11 },
            axisLine: { lineStyle: { color: chartTheme.surface.axisLine } },
          },
          yAxis: {
            type: 'value',
            axisLabel: {
              color: chartTheme.surface.axisLabel,
              fontSize: 11,
              formatter: (val: number) =>
                compareMetric === 'tps' ? `${val}` : formatDurationMs(val),
            },
            axisLine: { lineStyle: { color: chartTheme.surface.axisLine } },
            splitLine: { lineStyle: { color: chartTheme.surface.splitLine, type: 'dashed' } },
          },
          series: lineSeries,
        },
      };
    }

    if (panelMode === 'scatter') {
      const validPoints = scatter.filter(
        (point) =>
          Number.isFinite(point.ttft_ms) &&
          Number.isFinite(point.latency_ms) &&
          point.ttft_ms >= 0 &&
          point.latency_ms >= 0
      );

      let xMaxBound: number | undefined;
      let yMaxBound: number | undefined;
      let clippedCount = 0;
      let plottedPoints = validPoints;

      if (scatterScale === 'p99' && validPoints.length > 0) {
        const p99Ttft = Math.max(
          500,
          computePercentile(
            validPoints.map((pt) => pt.ttft_ms),
            99
          )
        );
        const p99Latency = Math.max(
          500,
          computePercentile(
            validPoints.map((pt) => pt.latency_ms),
            99
          )
        );
        xMaxBound = Math.ceil(p99Ttft * 1.15);
        yMaxBound = Math.ceil(p99Latency * 1.15);
        plottedPoints = validPoints.filter(
          (pt) => pt.ttft_ms <= xMaxBound! && pt.latency_ms <= yMaxBound!
        );
        clippedCount = validPoints.length - plottedPoints.length;
      }

      const successPoints: ScatterDatum[] = [];
      const failedPoints: ScatterDatum[] = [];
      let maxX = 0;
      let maxY = 0;

      for (const point of plottedPoints) {
        const xVal = scatterScale === 'log' ? Math.max(1, point.ttft_ms) : point.ttft_ms;
        const yVal = scatterScale === 'log' ? Math.max(1, point.latency_ms) : point.latency_ms;
        if (xVal > maxX) maxX = xVal;
        if (yVal > maxY) maxY = yVal;
        const datum: ScatterDatum = { value: [xVal, yVal], point };
        if (point.failed) {
          failedPoints.push(datum);
        } else {
          successPoints.push(datum);
        }
      }

      const refMin = scatterScale === 'log' ? 1 : 0;
      const refXBound =
        scatterScale === 'p99' && xMaxBound !== undefined ? xMaxBound : Math.max(maxX, 500);
      const refYBound =
        scatterScale === 'p99' && yMaxBound !== undefined ? yMaxBound : Math.max(maxY, 500);
      const refMax = Math.max(refMin + 1, Math.min(refXBound, refYBound));

      return {
        clippedOutliersCount: clippedCount,
        option: {
          animationDuration: 220,
          grid: { top: 40, right: 28, bottom: 28, left: 16, containLabel: true },
          legend: {
            top: 0,
            textStyle: { color: chartTheme.surface.axisLabel, fontSize: 12 },
          },
          tooltip: {
            ...getTooltipOption(chartTheme),
            trigger: 'item',
            formatter: (params: unknown) => {
              const pt = readScatterPoint(params);
              if (!pt) return '';
              const modelText = escapeHtml(pt.model || UNAVAILABLE_COST_DISPLAY);
              const providerText = escapeHtml(pt.provider || UNAVAILABLE_COST_DISPLAY);
              const statusText = pt.failed
                ? t('usage_analytics.status_failed')
                : t('usage_analytics.status_success');
              const rows = [
                tooltipRowHtml(
                  chartTheme,
                  escapeHtml(t('usage_analytics.dimension_provider')),
                  providerText
                ),
                tooltipRowHtml(
                  chartTheme,
                  escapeHtml(t('usage_analytics.filter_status')),
                  escapeHtml(statusText)
                ),
                tooltipRowHtml(
                  chartTheme,
                  escapeHtml(t('usage_analytics.ttft_short')),
                  escapeHtml(formatDurationMs(pt.ttft_ms))
                ),
                tooltipRowHtml(
                  chartTheme,
                  escapeHtml(t('usage_analytics.filter_latency')),
                  escapeHtml(formatDurationMs(pt.latency_ms))
                ),
                tooltipRowHtml(
                  chartTheme,
                  escapeHtml(t('usage_analytics.telemetry_tps_label')),
                  escapeHtml(
                    pt.tps !== null && Number.isFinite(pt.tps)
                      ? `${pt.tps.toFixed(1)} tok/s`
                      : UNAVAILABLE_COST_DISPLAY
                  )
                ),
              ].join('');
              return tooltipHtml(chartTheme, rows, modelText);
            },
          },
          xAxis: {
            type: scatterScale === 'log' ? 'log' : 'value',
            min: scatterScale === 'log' ? 1 : 0,
            max: scatterScale === 'p99' ? xMaxBound : undefined,
            name: t('usage_analytics.ttft_short'),
            nameLocation: 'middle',
            nameGap: 22,
            nameTextStyle: { color: chartTheme.surface.axisLabel, fontSize: 11 },
            axisLine: { lineStyle: { color: chartTheme.surface.axisLine } },
            splitLine: { lineStyle: { color: chartTheme.surface.splitLine } },
            axisLabel: {
              color: chartTheme.surface.axisLabel,
              fontSize: 11,
              formatter: (val: number) => formatDurationMs(val),
            },
          },
          yAxis: {
            type: scatterScale === 'log' ? 'log' : 'value',
            min: scatterScale === 'log' ? 1 : 0,
            max: scatterScale === 'p99' ? yMaxBound : undefined,
            name: t('usage_analytics.filter_latency'),
            nameTextStyle: { color: chartTheme.surface.axisLabel, fontSize: 11 },
            axisLine: { lineStyle: { color: chartTheme.surface.axisLine } },
            splitLine: { lineStyle: { color: chartTheme.surface.splitLine } },
            axisLabel: {
              color: chartTheme.surface.axisLabel,
              fontSize: 11,
              formatter: (val: number) => formatDurationMs(val),
            },
          },
          series: [
            {
              name: t('usage_analytics.status_success'),
              type: 'scatter',
              symbolSize: 8,
              itemStyle: { color: palette.teal, opacity: 0.78 },
              data: successPoints,
            },
            {
              name: t('usage_analytics.status_failed'),
              type: 'scatter',
              symbolSize: 9,
              itemStyle: { color: palette.red, opacity: 0.88 },
              data: failedPoints,
            },
            {
              name: t('usage_analytics.telemetry_scatter_ref_line'),
              type: 'line',
              silent: true,
              symbol: 'none',
              tooltip: { show: false },
              lineStyle: {
                color: chartTheme.surface.axisLabel,
                width: 1.25,
                type: 'dashed',
                opacity: 0.4,
              },
              data: [
                [refMin, refMin],
                [refMax, refMax],
              ],
            },
          ],
        },
      };
    }

    // Dual-track synchronized timeline
    const slots = expandBucketSlots(buckets, resolvedGranularity);
    const bucketLabels = slots.map((slot) =>
      formatLocalBucketLabel(slot.bucketMs, resolvedGranularity)
    );

    const ttftAvgSeries: Array<number | null> = [];
    const totalAvgSeries: Array<number | null> = [];
    const tpsAvgSeries: Array<number | null> = [];
    const callsSeries: Array<number | null> = [];
    const failedCallsSeries: Array<number | null> = [];
    let maxLatVal = 0;
    let maxPeakVal = 0;
    let maxPeakIndex = -1;
    let validLatCount = 0;
    let minTpsVal = Number.POSITIVE_INFINITY;
    let minTpsIndex = -1;
    let validTpsCount = 0;
    let maxCalls = 0;
    let maxFailedCalls = 0;
    let worstFailIndex = -1;
    let worstFailScore = 0;
    for (let idx = 0; idx < slots.length; idx += 1) {
      const slot = slots[idx];
      if (!slot.bucket) {
        ttftAvgSeries.push(null);
        totalAvgSeries.push(null);
        tpsAvgSeries.push(null);
        callsSeries.push(null);
        failedCallsSeries.push(null);
        continue;
      }

      const ttft = readBucketMetric(slot.bucket, 'ttft', useLegacyP50);
      const lat = readBucketMetric(slot.bucket, 'latency', useLegacyP50);
      const tps = readBucketMetric(slot.bucket, 'tps', useLegacyP50);

      const peakCandidate = Math.max(lat.avg ?? 0, ttft.avg ?? 0);
      if (peakCandidate > maxLatVal) {
        maxLatVal = peakCandidate;
      }
      if (lat.avg !== null && lat.avg > 0) {
        validLatCount += 1;
        if (lat.avg > maxPeakVal) {
          maxPeakVal = lat.avg;
          maxPeakIndex = idx;
        }
      }
      if (tps.avg !== null && tps.avg > 0) {
        validTpsCount += 1;
        if (tps.avg < minTpsVal) {
          minTpsVal = tps.avg;
          minTpsIndex = idx;
        }
      }
      if (slot.bucket.calls > maxCalls) maxCalls = slot.bucket.calls;
      const failedCount = slot.bucket.failed_calls;
      if (failedCount > maxFailedCalls) maxFailedCalls = failedCount;
      if (isElevatedFailureBucket(slot.bucket)) {
        const rate = slot.bucket.calls > 0 ? failedCount / slot.bucket.calls : 1;
        const score = failedCount * (1 + rate * 10);
        if (score > worstFailScore) {
          worstFailScore = score;
          worstFailIndex = idx;
        }
      }

      ttftAvgSeries.push(ttft.avg);
      totalAvgSeries.push(lat.avg);
      tpsAvgSeries.push(tps.avg);
      callsSeries.push(slot.bucket.calls);
      failedCallsSeries.push(failedCount > 0 ? failedCount : null);
    }

    // Scale Track 1 cleanly to observed latency/TTFT values with headroom for peak & failure callouts
    const roundUpNiceMs = (ms: number): number => {
      const step =
        ms <= 500 ? 100 : ms <= 2000 ? 250 : ms <= 5000 ? 500 : ms <= 20000 ? 1000 : 5000;
      return Math.ceil(ms / step) * step;
    };
    const latencyCeiling = maxLatVal > 0 ? roundUpNiceMs(maxLatVal * 1.32) : undefined;

    const avgLatencyBaseline =
      !useLegacyP50 && summary && isFiniteNumber(summary.latency.avg) ? summary.latency.avg : null;
    const avgTpsBaseline =
      !useLegacyP50 && summary && isFiniteNumber(summary.tps.avg) ? summary.tps.avg : null;

    const isolatedTotalFlags = totalAvgSeries.map(
      (val, idx) =>
        val !== null &&
        (idx === 0 || totalAvgSeries[idx - 1] === null) &&
        (idx === totalAvgSeries.length - 1 || totalAvgSeries[idx + 1] === null)
    );
    const hasIsolatedTotal = isolatedTotalFlags.some(Boolean);

    const isolatedTtftFlags = ttftAvgSeries.map(
      (val, idx) =>
        val !== null &&
        (idx === 0 || ttftAvgSeries[idx - 1] === null) &&
        (idx === ttftAvgSeries.length - 1 || ttftAvgSeries[idx + 1] === null)
    );
    const hasIsolatedTtft = isolatedTtftFlags.some(Boolean);

    // Put at most one peak-latency callout and one worst-failure callout, avoiding label overlap
    const showPeakLatCallout = validLatCount >= 3 && maxPeakIndex >= 0 && maxPeakIndex !== worstFailIndex;
    const peakNearWorstFail =
      showPeakLatCallout &&
      worstFailIndex >= 0 &&
      Math.abs(maxPeakIndex - worstFailIndex) <= Math.max(1, Math.ceil(slots.length * 0.06));

    const totalLatSeriesData = totalAvgSeries.map((val, idx) => {
      if (val === null) return null;
      if (showPeakLatCallout && idx === maxPeakIndex) {
        return {
          value: val,
          symbol: 'circle',
          symbolSize: 7,
          itemStyle: {
            color: palette.blue,
            borderColor: chartTheme.surface.tooltipBackground,
            borderWidth: 2,
          },
          label: {
            show: true,
            position: 'top' as const,
            distance: 7,
            ...(peakNearWorstFail
              ? { align: (maxPeakIndex < worstFailIndex ? 'right' : 'left') as 'left' | 'right' }
              : {}),
            formatter: formatDurationMs(val),
            fontSize: 10,
            fontWeight: 600,
            color: chartTheme.surface.tooltipText,
            backgroundColor: chartTheme.surface.tooltipBackground,
            borderColor: hexToRgba(palette.blue, 0.35),
            borderWidth: 1,
            borderRadius: 4,
            padding: [2, 5],
          },
        };
      }
      if (isolatedTotalFlags[idx]) {
        return { value: val, symbolSize: 6 };
      }
      return { value: val, symbolSize: 0 };
    });

    const ttftSeriesData = ttftAvgSeries.map((val, idx) => {
      if (val === null) return null;
      if (isolatedTtftFlags[idx]) {
        return { value: val, symbolSize: 6 };
      }
      return { value: val, symbolSize: 0 };
    });

    // Show only the single worst failure spike anchor on the latency track so multi-error
    // windows stay readable; bucket-level failure distribution sits quietly along the bottom axis.
    const worstFailurePoint = slots.map((slot, idx) => {
      if (idx !== worstFailIndex || !slot.bucket || !isElevatedFailureBucket(slot.bucket)) {
        return null;
      }
      const anchorHeight = Math.max(totalAvgSeries[idx] ?? 0, ttftAvgSeries[idx] ?? 0);
      const failCountText = t('usage_analytics.telemetry_trend_summary_failed', {
        count: formatCompactNumber(slot.bucket.failed_calls),
      });
      const peakAtWorstFail =
        validLatCount >= 3 && maxPeakIndex === worstFailIndex && totalAvgSeries[idx] !== null;
      return {
        value: anchorHeight,
        failed: slot.bucket.failed_calls,
        symbolSize: 8,
        itemStyle: {
          color: palette.red,
          opacity: 0.95,
          borderColor: chartTheme.surface.tooltipBackground,
          borderWidth: 1.5,
        },
        label: {
          show: true,
          position: 'top' as const,
          distance: 7,
          ...(peakNearWorstFail
            ? { align: (worstFailIndex < maxPeakIndex ? 'right' : 'left') as 'left' | 'right' }
            : {}),
          formatter: peakAtWorstFail
            ? `${formatDurationMs(totalAvgSeries[idx]!)} · ${failCountText}`
            : failCountText,
          fontSize: 10,
          fontWeight: 600,
          color: palette.red,
          backgroundColor: chartTheme.surface.tooltipBackground,
          borderColor: hexToRgba(palette.red, 0.38),
          borderWidth: 1,
          borderRadius: 4,
          padding: [2, 5],
        },
      };
    });
    const isolatedTpsFlags = tpsAvgSeries.map(
      (val, idx) =>
        val !== null &&
        (idx === 0 || tpsAvgSeries[idx - 1] === null) &&
        (idx === tpsAvgSeries.length - 1 || tpsAvgSeries[idx + 1] === null)
    );
    const hasIsolatedTps = isolatedTpsFlags.some(Boolean);
    const showMinTpsCallout =
      validTpsCount >= 3 &&
      minTpsIndex >= 0 &&
      Number.isFinite(minTpsVal) &&
      (avgTpsBaseline === null || minTpsVal <= avgTpsBaseline * 0.94);

    const tpsSeriesData = tpsAvgSeries.map((val, idx) => {
      if (val === null) return null;
      if (isolatedTpsFlags[idx]) {
        return { value: val, symbolSize: 7 };
      }
      if (showMinTpsCallout && idx === minTpsIndex) {
        return {
          value: val,
          symbol: 'circle',
          symbolSize: 7,
          itemStyle: {
            color: palette.teal,
            borderColor: chartTheme.surface.tooltipBackground,
            borderWidth: 2,
          },
          label: {
            show: true,
            position: 'top' as const,
            distance: 7,
            formatter: `${val.toFixed(1)}`,
            fontSize: 10,
            fontWeight: 600,
            color: palette.teal,
            backgroundColor: chartTheme.surface.tooltipBackground,
            borderColor: hexToRgba(palette.teal, 0.35),
            borderWidth: 1,
            borderRadius: 4,
            padding: [2, 5],
          },
        };
      }
      return { value: val, symbolSize: 0 };
    });

    const totalLatLabel = useLegacyP50
      ? `${t('usage_analytics.telemetry_series_total_latency')} (P50)`
      : t('usage_analytics.telemetry_series_total_latency');
    const ttftWaitLabel = useLegacyP50
      ? `${t('usage_analytics.telemetry_series_ttft_wait')} (P50)`
      : t('usage_analytics.telemetry_series_ttft_wait');
    const failedLabel = t('usage_analytics.telemetry_series_failed_spike');
    const tpsLineLabel = useLegacyP50
      ? `${t('usage_analytics.telemetry_series_tps_line')} (P50)`
      : tpsMode === 'include_ttft'
        ? t('usage_analytics.telemetry_col_tps_all')
        : t('usage_analytics.telemetry_series_tps_line');
    const callsLoadLabel = t('usage_analytics.telemetry_series_calls_load');

    const hasAnyFailures = maxFailedCalls > 0;
    const topLegendItems = [
      totalLatLabel,
      ttftWaitLabel,
      ...(hasAnyFailures ? [failedLabel] : []),
    ];
    const bottomLegendItems = [tpsLineLabel, callsLoadLabel];
    const tpsTrackTitle =
      tpsMode === 'include_ttft'
        ? t('usage_analytics.telemetry_track_tps_all')
        : t('usage_analytics.telemetry_track_tps');

    const latFastLabel = t('usage_analytics.telemetry_bound_latency_fast');
    const latSlowLabel = t('usage_analytics.telemetry_bound_latency_slow');
    const tpsLowLabel = t('usage_analytics.telemetry_bound_tps_low');
    const tpsHighLabel = t('usage_analytics.telemetry_bound_tps_high');
    const avgWord = useLegacyP50 ? 'P50' : t('usage_analytics.telemetry_series_avg');
    // Prefer right-aligned average label away from the Y-axis; flip left only if either visible callout sits right against the far-right edge.
    const farRightThreshold = slots.length * 0.93;
    const hasFarRightLatCallout =
      (worstFailIndex >= 0 && worstFailIndex >= farRightThreshold) ||
      (showPeakLatCallout && maxPeakIndex >= farRightThreshold);
    const avgLatLabelPosition: 'insideStartTop' | 'insideEndTop' = hasFarRightLatCallout
      ? 'insideStartTop'
      : 'insideEndTop';
    const avgTpsLabelPosition: 'insideStartTop' | 'insideEndTop' =
      showMinTpsCallout && minTpsIndex >= slots.length * 0.75
        ? 'insideStartTop'
        : 'insideEndTop';
    return {
      clippedOutliersCount: 0,
      option: {
        animationDuration: 220,
        axisPointer: {
          link: [{ xAxisIndex: 'all' }],
          lineStyle: { color: chartTheme.surface.axisPointer, width: 1 },
        },
        title: [
          {
            text: t('usage_analytics.telemetry_track_latency'),
            left: 10,
            top: isNarrowViewport ? 2 : 4,
            textStyle: {
              color: chartTheme.surface.tooltipText,
              fontSize: 12,
              fontWeight: 600,
            },
          },
          {
            text: tpsTrackTitle,
            left: 10,
            top: isNarrowViewport ? 236 : 230,
            textStyle: {
              color: chartTheme.surface.tooltipText,
              fontSize: 12,
              fontWeight: 600,
            },
          },
        ],
        legend: [
          {
            ...(isNarrowViewport
              ? { top: 22, left: 10, itemGap: 10 }
              : { top: 4, right: 20, itemGap: 14 }),
            itemWidth: 10,
            itemHeight: 8,
            data: topLegendItems,
            textStyle: { color: chartTheme.surface.axisLabel, fontSize: 11 },
          },
          {
            ...(isNarrowViewport
              ? { top: 256, left: 10, itemGap: 10 }
              : { top: 230, right: 20, itemGap: 14 }),
            itemWidth: 10,
            itemHeight: 8,
            data: bottomLegendItems,
            textStyle: { color: chartTheme.surface.axisLabel, fontSize: 11 },
          },
        ],
        grid: [
          { top: isNarrowViewport ? 48 : 38, left: 60, right: 24, height: isNarrowViewport ? 162 : 170 },
          { top: isNarrowViewport ? 282 : 262, left: 60, right: 24, bottom: 28 },
        ],
        tooltip: {
          ...getTooltipOption(chartTheme),
          trigger: 'axis',
          axisPointer: {
            type: 'line',
            lineStyle: { color: chartTheme.surface.axisPointer, width: 1 },
          },
          formatter: (params: unknown) => {
            const list = Array.isArray(params) ? params : params ? [params] : [];
            if (list.length === 0) return '';
            const first = readAxisDatum(list[0]);
            const slot =
              typeof first.dataIndex === 'number' ? slots[first.dataIndex] : undefined;
            if (!slot) return '';

            const b = slot.bucket;
            const ttft = b
              ? readBucketMetric(b, 'ttft', useLegacyP50)
              : { min: null, avg: null, max: null };
            const lat = b
              ? readBucketMetric(b, 'latency', useLegacyP50)
              : { min: null, avg: null, max: null };
            const tps = b
              ? readBucketMetric(b, 'tps', useLegacyP50)
              : { min: null, avg: null, max: null };
            const failRateSuffix =
              b && b.failed_calls > 0 && b.calls > 0
                ? ` · ${((b.failed_calls / b.calls) * 100).toFixed(1)}%`
                : '';
            const reqText =
              b && b.failed_calls > 0
                ? `${formatCompactNumber(b.calls)}（${t('usage_analytics.telemetry_trend_summary_failed', { count: formatCompactNumber(b.failed_calls) })}${failRateSuffix}）`
                : formatCompactNumber(b?.calls ?? 0);
            const ttftRange =
              !useLegacyP50 && ttft.min !== null && ttft.max !== null
                ? ` · ${latFastLabel} ${formatDurationMs(ttft.min)} · ${latSlowLabel} ${formatDurationMs(ttft.max)}`
                : useLegacyP50 && ttft.max !== null
                  ? ` · P95 ${formatDurationMs(ttft.max)}`
                  : '';
            const ttftValue =
              ttft.avg !== null
                ? `${avgWord} ${formatDurationMs(ttft.avg)}${ttftRange}`
                : UNAVAILABLE_COST_DISPLAY;

            const latRange =
              !useLegacyP50 && lat.min !== null && lat.max !== null
                ? ` · ${latFastLabel} ${formatDurationMs(lat.min)} · ${latSlowLabel} ${formatDurationMs(lat.max)}`
                : useLegacyP50 && lat.max !== null
                  ? ` · P95 ${formatDurationMs(lat.max)}`
                  : '';
            const latValue =
              lat.avg !== null
                ? `${avgWord} ${formatDurationMs(lat.avg)}${latRange}`
                : UNAVAILABLE_COST_DISPLAY;

            const tpsRange =
              !useLegacyP50 && tps.min !== null && tps.max !== null
                ? ` · ${tpsLowLabel} ${tps.min.toFixed(1)} · ${tpsHighLabel} ${tps.max.toFixed(1)}`
                : useLegacyP50 && tps.max !== null
                  ? ` · P95 ${tps.max.toFixed(1)}`
                  : '';
            const tpsValue =
              tps.avg !== null
                ? `${avgWord} ${tps.avg.toFixed(1)} tok/s${tpsRange}`
                : UNAVAILABLE_COST_DISPLAY;

            const rows = [
              tooltipRowHtml(
                chartTheme,
                escapeHtml(t('usage_analytics.col_requests')),
                escapeHtml(reqText)
              ),
              tooltipRowHtml(
                chartTheme,
                escapeHtml(t('usage_analytics.telemetry_view_ttft')),
                escapeHtml(ttftValue)
              ),
              tooltipRowHtml(
                chartTheme,
                escapeHtml(t('usage_analytics.telemetry_view_latency')),
                escapeHtml(latValue)
              ),
              tooltipRowHtml(
                chartTheme,
                escapeHtml(tpsLineLabel),
                escapeHtml(tpsValue)
              ),
            ].join('');
            return tooltipHtml(chartTheme, rows, escapeHtml(first.axisValueLabel ?? ''));
          },
        },
        xAxis: [
          {
            type: 'category',
            gridIndex: 0,
            boundaryGap: true,
            data: bucketLabels,
            axisLine: { lineStyle: { color: chartTheme.surface.axisLine } },
            axisTick: { show: false },
            axisLabel: { show: false },
          },
          {
            type: 'category',
            gridIndex: 1,
            boundaryGap: true,
            data: bucketLabels,
            axisLine: { lineStyle: { color: chartTheme.surface.axisLine } },
            axisTick: { alignWithLabel: true },
            axisLabel: { color: chartTheme.surface.axisLabel, fontSize: 11 },
          },
        ],
        yAxis: [
          {
            type: 'value',
            gridIndex: 0,
            min: 0,
            max: latencyCeiling,
            splitNumber: 3,
            splitLine: { lineStyle: { color: chartTheme.surface.splitLine } },
            axisLabel: {
              color: chartTheme.surface.axisLabel,
              fontSize: 11,
              formatter: (val: number) => formatDurationMs(val),
            },
          },
          {
            type: 'value',
            gridIndex: 1,
            min: 0,
            splitNumber: 3,
            splitLine: { lineStyle: { color: chartTheme.surface.splitLine } },
            axisLabel: {
              color: chartTheme.surface.axisLabel,
              fontSize: 11,
              formatter: (val: number) => `${val.toFixed(0)}`,
            },
          },
          {
            type: 'value',
            gridIndex: 1,
            min: 0,
            max: maxCalls > 0 ? Math.ceil(maxCalls * 2.8) : 10,
            show: false,
            splitLine: { show: false },
          },
          {
            type: 'value',
            gridIndex: 0,
            min: 0,
            max: maxFailedCalls > 0 ? Math.ceil(maxFailedCalls * 8.5) : 10,
            show: false,
            splitLine: { show: false },
          },
        ],
        series: [
          {
            name: totalLatLabel,
            type: 'line',
            xAxisIndex: 0,
            yAxisIndex: 0,
            smooth: 0.25,
            smoothMonotone: 'x',
            connectNulls: false,
            showSymbol: hasIsolatedTotal || showPeakLatCallout,
            showAllSymbol: true,
            symbolSize: 6,
            lineStyle: { width: 2.2, color: palette.blue },
            itemStyle: { color: palette.blue },
            areaStyle: {
              color: {
                type: 'linear',
                x: 0,
                y: 0,
                x2: 0,
                y2: 1,
                colorStops: [
                  { offset: 0, color: hexToRgba(palette.blue, 0.14) },
                  { offset: 1, color: hexToRgba(palette.blue, 0.01) },
                ],
              },
            },
            z: 2,
            data: totalLatSeriesData,
            ...(avgLatencyBaseline !== null &&
            (latencyCeiling === undefined || avgLatencyBaseline <= latencyCeiling)
              ? {
                  markLine: {
                    silent: true,
                    symbol: ['none', 'none'],
                    z: 6,
                    label: {
                      show: true,
                      position: avgLatLabelPosition,
                      formatter: `${t('usage_analytics.telemetry_series_avg')} ${formatDurationMs(avgLatencyBaseline)}`,
                      fontSize: 10,
                      color: chartTheme.surface.axisLabel,
                      backgroundColor: hexToRgba(chartTheme.surface.tooltipBackground, 0.94),
                      borderColor: chartTheme.surface.splitLine,
                      borderWidth: 1,
                      borderRadius: 3,
                      padding: [2, 5],
                    },
                    lineStyle: {
                      type: 'dashed',
                      width: 1,
                      color: palette.blue,
                      opacity: 0.5,
                    },
                    data: [{ yAxis: avgLatencyBaseline }],
                  },
                }
              : {}),
          },
          {
            name: ttftWaitLabel,
            type: 'line',
            xAxisIndex: 0,
            yAxisIndex: 0,
            smooth: 0.25,
            smoothMonotone: 'x',
            connectNulls: false,
            showSymbol: hasIsolatedTtft,
            showAllSymbol: true,
            symbolSize: 6,
            lineStyle: { width: 1.8, color: palette.cyan },
            itemStyle: { color: palette.cyan },
            z: 3,
            data: ttftSeriesData,
          },
          ...(hasAnyFailures
            ? [
                {
                  name: failedLabel,
                  type: 'bar' as const,
                  xAxisIndex: 0,
                  yAxisIndex: 3,
                  barMaxWidth: 16,
                  barCategoryGap: '42%',
                  itemStyle: {
                    color: palette.red,
                    opacity: 0.24,
                    borderRadius: [2, 2, 0, 0],
                  },
                  z: 1,
                  data: failedCallsSeries,
                },
              ]
            : []),
          ...(worstFailIndex >= 0
            ? [
                {
                  name: failedLabel,
                  type: 'scatter' as const,
                  xAxisIndex: 0,
                  yAxisIndex: 0,
                  symbol: 'circle',
                  symbolSize: 8,
                  itemStyle: { color: palette.red, opacity: 0.95 },
                  silent: true,
                  z: 5,
                  data: worstFailurePoint,
                },
              ]
            : []),
          {
            name: callsLoadLabel,
            type: 'bar',
            xAxisIndex: 1,
            yAxisIndex: 2,
            barMaxWidth: 34,
            barCategoryGap: '38%',
            itemStyle: { color: palette.slate, opacity: 0.14, borderRadius: [2, 2, 0, 0] },
            z: 1,
            data: callsSeries,
          },
          {
            name: tpsLineLabel,
            type: 'line',
            xAxisIndex: 1,
            yAxisIndex: 1,
            smooth: 0.25,
            smoothMonotone: 'x',
            connectNulls: false,
            showSymbol: hasIsolatedTps || showMinTpsCallout,
            showAllSymbol: true,
            symbolSize: 6,
            lineStyle: { width: 2.5, color: palette.teal },
            itemStyle: { color: palette.teal },
            areaStyle: {
              color: {
                type: 'linear',
                x: 0,
                y: 0,
                x2: 0,
                y2: 1,
                colorStops: [
                  { offset: 0, color: hexToRgba(palette.teal, 0.18) },
                  { offset: 1, color: hexToRgba(palette.teal, 0.01) },
                ],
              },
            },
            z: 3,
            data: tpsSeriesData,
            ...(avgTpsBaseline !== null
              ? {
                  markLine: {
                    silent: true,
                    symbol: ['none', 'none'],
                    label: {
                      show: true,
                      position: avgTpsLabelPosition,
                      formatter: `${t('usage_analytics.telemetry_series_avg')} ${avgTpsBaseline.toFixed(1)}`,
                      fontSize: 10,
                      color: chartTheme.surface.axisLabel,
                      backgroundColor: hexToRgba(chartTheme.surface.tooltipBackground, 0.88),
                      borderRadius: 3,
                      padding: [1, 4],
                    },
                    lineStyle: {
                      type: 'dashed',
                      width: 1,
                      color: palette.teal,
                      opacity: 0.5,
                    },
                    data: [{ yAxis: avgTpsBaseline }],
                  },
                }
              : {}),
          },
        ],
      },
    };
  }, [
    buckets,
    chartTheme,
    compareMetric,
    compareStat,
    credentialDisplayContext,
    activeGroupedSeries,
    groupedSeriesBy,
    isMultiSeriesCompareActive,
    isNarrowViewport,
    palette.amber,
    palette.blue,
    palette.cyan,
    palette.emerald,
    palette.pink,
    palette.red,
    palette.slate,
    palette.slateMuted,
    palette.teal,
    palette.violet,
    panelMode,
    perfCostPoints,
    resolvedGranularity,
    scatter,
    scatterScale,
    summary,
    t,
    tpsMode,
    useLegacyP50,
  ]);

  const handlePanelModeChange = (nextMode: ChartPanelMode) => {
    if (nextMode === 'perf_cost') {
      setPerfCostMode(true);
      return;
    }
    setPerfCostMode(false);
    if (nextMode === 'scatter') {
      onViewChange('scatter');
      return;
    }
    onViewChange(view === 'scatter' ? 'tps' : view);
  };

  return (
    <section className={styles.panelCard} data-testid="performance-telemetry-chart-panel">
      <div className={styles.panelHeader}>
        <div className={styles.panelTitleGroup}>
          <h3 className={styles.panelTitle}>{t('usage_analytics.telemetry_chart_title')}</h3>
        </div>
        <div className={styles.telemetryControlRow}>
          <SegmentedTabs
            items={modeTabs}
            activeTab={panelMode}
            ariaLabel={t('usage_analytics.telemetry_view_label')}
            onChange={handlePanelModeChange}
            size="sm"
            variant="joined"
            responsiveFullWidth={false}
            roleMode="group"
            idBase="perf-view"
          />
          {panelMode === 'scatter' ? (
            <div className={panelStyles.scatterControlGroup} data-testid="scatter-scale-tabs">
              <SegmentedTabs
                items={scatterScaleTabs}
                activeTab={scatterScale}
                ariaLabel={t('usage_analytics.telemetry_view_scatter')}
                onChange={setScatterScale}
                size="sm"
                variant="joined"
                responsiveFullWidth={false}
                roleMode="group"
                idBase="perf-scatter-scale"
              />
              {clippedOutliersCount > 0 ? (
                <span
                  className={panelStyles.scatterOutliersBadge}
                  data-testid="scatter-outliers-hidden-badge"
                >
                  {t('usage_analytics.telemetry_scatter_outliers_hidden', {
                    count: formatCompactNumber(clippedOutliersCount),
                  })}
                </span>
              ) : null}
            </div>
          ) : null}
        </div>
      </div>

      {panelMode === 'timeline' && (hasGroupedSeries || showSeriesCapNotice) ? (
        <div className={panelStyles.compareToolbarRow} data-testid="perf-compare-toolbar">
          {hasGroupedSeries ? (
            <div className={panelStyles.compareToolbarGroup}>
              <SegmentedTabs
                items={compareViewTabs}
                activeTab={showOverviewWithCompare ? 'overview' : 'compare'}
                ariaLabel={t('usage_analytics.telemetry_compare_toolbar_label')}
                onChange={(next) => setShowOverviewWithCompare(next === 'overview')}
                size="sm"
                variant="joined"
                responsiveFullWidth={false}
                roleMode="group"
                idBase="perf-compare-mode"
              />
              {isMultiSeriesCompareActive ? (
                <>
                  <SegmentedTabs
                    items={compareMetricTabs}
                    activeTab={compareMetric}
                    ariaLabel={t('usage_analytics.telemetry_compare_metric_label')}
                    onChange={setCompareMetric}
                    size="sm"
                    variant="joined"
                    responsiveFullWidth={false}
                    roleMode="group"
                    idBase="perf-compare-metric"
                  />
                  <SegmentedTabs
                    items={compareStatTabs}
                    activeTab={compareStat}
                    ariaLabel={t('usage_analytics.telemetry_compare_stat_label')}
                    onChange={setCompareStat}
                    size="sm"
                    variant="joined"
                    responsiveFullWidth={false}
                    roleMode="group"
                    idBase="perf-compare-stat"
                  />
                </>
              ) : null}
            </div>
          ) : (
            <span
              className={panelStyles.compareSeriesHint}
              data-testid="perf-compare-unavailable-notice"
            >
              {t('usage_analytics.telemetry_compare_bucket_cap_hint')}
            </span>
          )}
          {onClearCompareSeries ? (
            <button
              type="button"
              className={panelStyles.matrixCompareClearBtn}
              data-testid="perf-compare-clear-btn"
              onClick={onClearCompareSeries}
            >
              {t('usage_analytics.telemetry_compare_clear')}
            </button>
          ) : null}
        </div>
      ) : null}

      {panelMode === 'perf_cost' && !isEmpty ? (
        <div className={panelStyles.perfCostLegendRow} data-testid="perf-cost-legend">
          <span>{t('usage_analytics.telemetry_perf_cost_hint')}</span>
          <span className={panelStyles.perfCostLegendScale}>
            <span className={panelStyles.perfCostLegendItem}>
              <i
                className={panelStyles.perfCostSwatch}
                style={{
                  background: hexToRgba(palette.teal, resolvedTheme === 'dark' ? 0.36 : 0.24),
                  borderColor: palette.teal,
                }}
              />
              {t('usage_analytics.telemetry_perf_cost_low')}
            </span>
            <span className={panelStyles.perfCostLegendItem}>
              <i
                className={panelStyles.perfCostSwatch}
                style={{
                  background: hexToRgba(palette.blue, resolvedTheme === 'dark' ? 0.36 : 0.24),
                  borderColor: palette.blue,
                }}
              />
              {t('usage_analytics.telemetry_perf_cost_mid')}
            </span>
            <span className={panelStyles.perfCostLegendItem}>
              <i
                className={panelStyles.perfCostSwatch}
                style={{
                  background: hexToRgba(palette.amber, resolvedTheme === 'dark' ? 0.36 : 0.24),
                  borderColor: palette.amber,
                }}
              />
              {t('usage_analytics.telemetry_perf_cost_high')}
            </span>
            <span className={panelStyles.perfCostLegendItem}>
              <i
                className={[panelStyles.perfCostSwatch, panelStyles.perfCostSwatchUnpriced].join(
                  ' '
                )}
                style={{
                  background: hexToRgba(palette.slateMuted, resolvedTheme === 'dark' ? 0.2 : 0.14),
                  borderColor: palette.slateMuted,
                }}
              />
              {t('usage_analytics.telemetry_perf_cost_unpriced')}
            </span>
          </span>
        </div>
      ) : null}
      {anomalySummary ? (
        <div className={panelStyles.trendSummaryBar} data-testid="telemetry-trend-summary">
          <span
            className={[
              panelStyles.trendSummaryDot,
              anomalySummary.tone === 'warn'
                ? panelStyles.trendSummaryDotWarn
                : panelStyles.trendSummaryDotSteady,
            ].join(' ')}
            aria-hidden="true"
          />
          <span className={panelStyles.trendSummaryText}>{anomalySummary.text}</span>
        </div>
      ) : null}

      {isEmpty ? (
        <EmptyState
          variant="canvas"
          title={loading ? t('common.loading') : t('usage_analytics.telemetry_chart_empty_title')}
          description={
            loading
              ? ''
              : panelMode === 'perf_cost'
                ? t('usage_analytics.telemetry_perf_cost_empty_description')
                : t('usage_analytics.telemetry_chart_empty_description')
          }
        />
      ) : (
        <div
          className={panelStyles.dualTrackChartWrap}
          data-testid={
            panelMode === 'perf_cost'
              ? 'performance-chart-perf-cost'
              : isMultiSeriesCompareActive
                ? 'performance-chart-compare'
                : `performance-chart-${view}`
          }
        >
          <EChartsView
            option={option}
            ariaLabel={t('usage_analytics.telemetry_chart_title')}
            className={panelStyles.dualTrackCanvas}
          />
        </div>
      )}
    </section>
  );
}
