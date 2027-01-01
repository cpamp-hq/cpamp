import { useMemo, useState } from 'react';
import { useNavigate } from 'react-router-dom';
import { useTranslation } from 'react-i18next';
import { Button } from '@/components/ui/Button';
import { EmptyState } from '@/components/ui/EmptyState';
import {
  IconArrowDownWideNarrow,
  IconArrowUpNarrowWide,
  IconChevronRight,
  IconEye,
  IconInfo,
} from '@/components/ui/icons';
import { SegmentedTabs, type SegmentedTabItem } from '@/components/ui/SegmentedTabs';
import type {
  AnalyticsDistributionStats,
  AnalyticsTelemetryDimension,
  AnalyticsTelemetryDimensionRow,
  AnalyticsTelemetrySeriesBy,
  AnalyticsTelemetrySeriesKey,
  AnalyticsTpsMode,
} from '@/services/api/usageService';
import { formatCompactNumber, formatDurationMs, UNAVAILABLE_COST_DISPLAY } from '@/utils/usage';
import type { CubeEntityRankings } from '../model/cubePivot';
import {
  applyCredentialDrillFilters,
  buildMonitoringDetailUrl,
  canDrillToMonitoring,
  type MonitoringDetailUrlFilters,
} from '../model/drilldown';
import { resolveCredentialMetadata } from '../model/filters';
import type {
  UsageAnalyticsFiltersState,
  UsageAnalyticsRangeBounds,
  UsageCredentialDisplayContext,
} from '../model/types';
import { AnalyticsEntityIcon } from './AnalyticsEntityIcon';
import type { EntityDrawerTarget } from './EntityDetailDrawer';
import styles from '../UsageAnalyticsPage.module.scss';
import panelStyles from './PerformancePanels.module.scss';

type MatrixViewMode = 'cross_provider' | 'dimension';
type MatrixSwitcherMode = 'cross_provider' | AnalyticsTelemetryDimension;
type MatrixSortKey = 'key' | 'calls' | 'success_rate' | 'ttft_avg' | 'latency_avg' | 'tps_avg';
type MetricSortKey = 'ttft_avg' | 'latency_avg' | 'tps_avg';

const DEFAULT_GROUP_LIMIT = 6;
const DEFAULT_MATRIX_LIMIT = 10;
const MATRIX_BACKEND_CAP = 100;
const MAX_COMPARE_SERIES = 5;
const LOW_SAMPLE_THRESHOLD = 5;
const EPSILON = 1e-6;

export interface ModelProviderMatrixPanelProps {
  matrixRows: AnalyticsTelemetryDimensionRow[];
  dimensionRows: AnalyticsTelemetryDimensionRow[];
  dimension: AnalyticsTelemetryDimension;
  selectedDimension?: AnalyticsTelemetryDimension;
  onDimensionChange?: (dimension: AnalyticsTelemetryDimension) => void;
  viewMode?: MatrixViewMode;
  onViewModeChange?: (mode: MatrixViewMode) => void;
  tpsMode?: AnalyticsTpsMode;
  isTransitioning?: boolean;
  compareSeriesBy?: AnalyticsTelemetrySeriesBy;
  selectedCompareKeys?: AnalyticsTelemetrySeriesKey[];
  onToggleCompareSeries?: (
    by: AnalyticsTelemetrySeriesBy,
    entry: AnalyticsTelemetrySeriesKey
  ) => void;
  onClearCompareSeries?: () => void;
  bounds: UsageAnalyticsRangeBounds | null;
  activeFilters: UsageAnalyticsFiltersState;
  credentialDisplayContext?: UsageCredentialDisplayContext;
  rankings?: CubeEntityRankings;
  onInspectEntity?: (target: EntityDrawerTarget) => void;
  drilldownsDisabled?: boolean;
}

interface GroupMetricSummary {
  bestAvg: number;
  maxAvg: number;
  validCount: number;
  winnerProviders: string[];
  soleWinner: string | null;
}

type MetricGaugeAccent = 'cyan' | 'blue' | 'teal';

interface ModelGroup {
  modelKey: string;
  rows: AnalyticsTelemetryDimensionRow[];
  attributedProviderCount: number;
  totalCalls: number;
  successRate: number | null;
  ttftSummary: GroupMetricSummary | null;
  latencySummary: GroupMetricSummary | null;
  tpsSummary: GroupMetricSummary | null;
}

const isAttributedProvider = (row: AnalyticsTelemetryDimensionRow): boolean => {
  const normalized = row.secondary_key?.trim() ?? '';
  return normalized.length > 0 && normalized !== '-';
};
const formatTpsValue = (value: number): string => `${value.toFixed(1)} tok/s`;
const formatTpsNumeric = (value: number): string => value.toFixed(1);

const isFiniteStat = (value: number | null | undefined): value is number =>
  typeof value === 'number' && Number.isFinite(value);

const readAvgMetric = (stats: AnalyticsDistributionStats): number | null =>
  stats.samples > 0 && isFiniteStat(stats.avg) ? stats.avg : null;

const readMetricBySortKey = (
  row: AnalyticsTelemetryDimensionRow,
  key: MetricSortKey
): number | null =>
  key === 'ttft_avg'
    ? readAvgMetric(row.ttft)
    : key === 'latency_avg'
      ? readAvgMetric(row.latency)
      : readAvgMetric(row.tps);

const computeMarkerPct = (min: number, avg: number, max: number): number => {
  if (max <= min) return 50;
  const raw = ((avg - min) / (max - min)) * 100;
  return Math.min(96, Math.max(4, raw));
};

const summarizeGroupMetric = (
  rows: AnalyticsTelemetryDimensionRow[],
  getter: (row: AnalyticsTelemetryDimensionRow) => AnalyticsDistributionStats,
  lowerIsBetter: boolean
): GroupMetricSummary | null => {
  const entries: Array<{ avg: number; provider: string }> = [];
  for (const row of rows) {
    if (!isAttributedProvider(row)) continue;
    const avg = readAvgMetric(getter(row));
    if (avg !== null) {
      entries.push({ avg, provider: row.secondary_key!.trim() });
    }
  }
  if (entries.length === 0) return null;

  let minAvg = entries[0].avg;
  let maxAvg = entries[0].avg;
  for (let i = 1; i < entries.length; i += 1) {
    const val = entries[i].avg;
    if (val < minAvg) minAvg = val;
    if (val > maxAvg) maxAvg = val;
  }
  const bestAvg = lowerIsBetter ? minAvg : maxAvg;
  const winners = entries
    .filter((entry) => Math.abs(entry.avg - bestAvg) <= EPSILON)
    .map((entry) => entry.provider)
    .sort((a, b) => a.localeCompare(b));
  const hasDistinctWinner = entries.length >= 2 && winners.length < entries.length;
  const winnerProviders = hasDistinctWinner ? winners : [];
  const soleWinner = winnerProviders.length === 1 ? winnerProviders[0] : null;

  return { bestAvg, maxAvg, validCount: entries.length, winnerProviders, soleWinner };
};
const formatMagnitudePct = (absPct: number): string => {
  const rounded = Math.round(absPct);
  return rounded >= 1 ? `${rounded}` : absPct.toFixed(1);
};

const compareRows = (
  a: AnalyticsTelemetryDimensionRow,
  b: AnalyticsTelemetryDimensionRow,
  sortKey: MatrixSortKey,
  sortDesc: boolean,
  viewMode: MatrixViewMode
): number => {
  let cmp = 0;
  if (sortKey === 'key') {
    const aLabel =
      viewMode === 'cross_provider'
        ? `${a.secondary_key ?? ''} ${a.key ?? ''}`.trim()
        : `${a.key} ${a.secondary_key ?? ''}`.trim();
    const bLabel =
      viewMode === 'cross_provider'
        ? `${b.secondary_key ?? ''} ${b.key ?? ''}`.trim()
        : `${b.key} ${b.secondary_key ?? ''}`.trim();
    cmp = aLabel.localeCompare(bLabel);
    if (cmp !== 0) return sortDesc ? -cmp : cmp;
    return b.calls - a.calls;
  }
  if (sortKey === 'calls') {
    cmp = a.calls - b.calls;
  } else if (sortKey === 'success_rate') {
    cmp = a.success_rate - b.success_rate;
  } else {
    const aMetric = readMetricBySortKey(a, sortKey);
    const bMetric = readMetricBySortKey(b, sortKey);
    if (aMetric === null && bMetric === null) return b.calls - a.calls;
    if (aMetric === null) return 1;
    if (bMetric === null) return -1;
    cmp = aMetric - bMetric;
  }
  if (cmp !== 0) return sortDesc ? -cmp : cmp;
  return b.calls - a.calls;
};

const readGroupMetricValue = (group: ModelGroup, key: MetricSortKey): number | null => {
  const summary =
    key === 'ttft_avg'
      ? group.ttftSummary
      : key === 'latency_avg'
        ? group.latencySummary
        : group.tpsSummary;
  return summary ? summary.bestAvg : null;
};

const compareGroups = (
  a: ModelGroup,
  b: ModelGroup,
  sortKey: MatrixSortKey,
  sortDesc: boolean
): number => {
  if (sortKey === 'key') {
    const cmp = a.modelKey.localeCompare(b.modelKey);
    if (cmp !== 0) return sortDesc ? -cmp : cmp;
    return b.totalCalls - a.totalCalls;
  }
  if (sortKey === 'calls') {
    if (a.totalCalls !== b.totalCalls) {
      return sortDesc ? b.totalCalls - a.totalCalls : a.totalCalls - b.totalCalls;
    }
    return a.modelKey.localeCompare(b.modelKey);
  }
  if (sortKey === 'success_rate') {
    if (a.successRate === null && b.successRate === null) return b.totalCalls - a.totalCalls;
    if (a.successRate === null) return 1;
    if (b.successRate === null) return -1;
    const cmp = a.successRate - b.successRate;
    if (cmp !== 0) return sortDesc ? -cmp : cmp;
    return b.totalCalls - a.totalCalls;
  }
  const aMetric = readGroupMetricValue(a, sortKey);
  const bMetric = readGroupMetricValue(b, sortKey);
  if (aMetric === null && bMetric === null) return b.totalCalls - a.totalCalls;
  if (aMetric === null) return 1;
  if (bMetric === null) return -1;
  const cmp = aMetric - bMetric;
  if (cmp !== 0) return sortDesc ? -cmp : cmp;
  return b.totalCalls - a.totalCalls;
};

export function ModelProviderMatrixPanel({
  matrixRows,
  dimensionRows,
  dimension,
  selectedDimension,
  onDimensionChange,
  viewMode: controlledViewMode,
  onViewModeChange,
  tpsMode = 'include_ttft',
  isTransitioning = false,
  compareSeriesBy,
  selectedCompareKeys = [],
  onToggleCompareSeries,
  onClearCompareSeries,
  bounds,
  activeFilters,
  credentialDisplayContext,
  rankings,
  onInspectEntity,
  drilldownsDisabled = false,
}: ModelProviderMatrixPanelProps) {
  const { t } = useTranslation();
  const navigate = useNavigate();
  const [internalViewMode, setInternalViewMode] = useState<MatrixViewMode>('cross_provider');
  const viewMode = controlledViewMode ?? internalViewMode;
  const [sortKey, setSortKey] = useState<MatrixSortKey>('calls');
  const [sortDesc, setSortDesc] = useState(true);
  const [showSingleProviders, setShowSingleProviders] = useState(false);
  const [expanded, setExpanded] = useState(false);

  const setViewMode = (nextMode: MatrixViewMode) => {
    setInternalViewMode(nextMode);
    onViewModeChange?.(nextMode);
  };

  const activeMode: MatrixSwitcherMode =
    viewMode === 'cross_provider' ? 'cross_provider' : (selectedDimension ?? dimension);

  const modeTabs = useMemo<SegmentedTabItem<MatrixSwitcherMode>[]>(
    () => [
      { id: 'cross_provider', label: t('usage_analytics.telemetry_matrix_tab_cross_provider') },
      { id: 'model', label: t('usage_analytics.telemetry_matrix_tab_model') },
      { id: 'provider', label: t('usage_analytics.telemetry_matrix_tab_provider') },
      { id: 'credential', label: t('usage_analytics.telemetry_matrix_tab_credential') },
    ],
    [t]
  );

  const currentSeriesBy: AnalyticsTelemetrySeriesBy =
    viewMode === 'cross_provider' ? 'model_provider' : dimension;
  const activeCompareKeys =
    compareSeriesBy === currentSeriesBy ? selectedCompareKeys : [];
  const compareAtLimit = activeCompareKeys.length >= MAX_COMPARE_SERIES;

  const isRowSelectedForCompare = (key: string, secondaryKey?: string): boolean => {
    const normKey = key.trim();
    const normSec = secondaryKey?.trim() || undefined;
    return activeCompareKeys.some(
      (item) => item.key === normKey && (item.secondary_key ?? undefined) === normSec
    );
  };

  const handleModeChange = (next: MatrixSwitcherMode) => {
    setExpanded(false);
    const nextBy: AnalyticsTelemetrySeriesBy =
      next === 'cross_provider' ? 'model_provider' : next;
    if (compareSeriesBy && compareSeriesBy !== nextBy) {
      onClearCompareSeries?.();
    }
    if (next === 'cross_provider') {
      setViewMode('cross_provider');
      return;
    }
    setViewMode('dimension');
    onDimensionChange?.(next);
  };
  const { allGroups, multiProviderGroups, singleProviderGroups } = useMemo(() => {
    const grouped = new Map<string, AnalyticsTelemetryDimensionRow[]>();
    for (const row of matrixRows) {
      const modelKey = row.key || '-';
      let bucket = grouped.get(modelKey);
      if (!bucket) {
        bucket = [];
        grouped.set(modelKey, bucket);
      }
      bucket.push(row);
    }

    const built: ModelGroup[] = [];
    for (const [modelKey, rows] of grouped.entries()) {
      const sortedGroupRows = [...rows].sort((a, b) =>
        compareRows(a, b, sortKey, sortDesc, 'cross_provider')
      );
      let totalCalls = 0;
      let failedCalls = 0;
      let attributedProviderCount = 0;
      for (const row of sortedGroupRows) {
        totalCalls += row.calls;
        failedCalls += row.failed_calls;
        if (isAttributedProvider(row)) {
          attributedProviderCount += 1;
        }
      }
      const successRate =
        totalCalls > 0 ? ((totalCalls - failedCalls) / totalCalls) * 100 : null;
      built.push({
        modelKey,
        rows: sortedGroupRows,
        attributedProviderCount,
        totalCalls,
        successRate,
        ttftSummary: summarizeGroupMetric(rows, (r) => r.ttft, true),
        latencySummary: summarizeGroupMetric(rows, (r) => r.latency, true),
        tpsSummary: summarizeGroupMetric(rows, (r) => r.tps, false),
      });
    }

    built.sort((a, b) => compareGroups(a, b, sortKey, sortDesc));
    const multi = built.filter((group) => group.attributedProviderCount >= 2);
    const single = built.filter((group) => group.attributedProviderCount < 2);
    return { allGroups: built, multiProviderGroups: multi, singleProviderGroups: single };
  }, [matrixRows, sortDesc, sortKey]);
  const hasMultiProvider = multiProviderGroups.length > 0;
  const hasSingleProvider = singleProviderGroups.length > 0;
  const isSingleProviderFallback =
    viewMode === 'cross_provider' && !hasMultiProvider && hasSingleProvider;

  const displayGroups = useMemo(() => {
    if (!hasMultiProvider) return singleProviderGroups;
    return showSingleProviders ? allGroups : multiProviderGroups;
  }, [allGroups, hasMultiProvider, multiProviderGroups, showSingleProviders, singleProviderGroups]);

  const visibleGroups = useMemo(
    () => (expanded ? displayGroups : displayGroups.slice(0, DEFAULT_GROUP_LIMIT)),
    [displayGroups, expanded]
  );
  const hasMoreGroups = displayGroups.length > DEFAULT_GROUP_LIMIT;

  const sortedDimensionRows = useMemo(() => {
    if (viewMode !== 'dimension') return [];
    const copy = [...dimensionRows];
    copy.sort((a, b) => compareRows(a, b, sortKey, sortDesc, 'dimension'));
    return copy;
  }, [dimensionRows, sortDesc, sortKey, viewMode]);

  const visibleDimensionRows = useMemo(
    () => (expanded ? sortedDimensionRows : sortedDimensionRows.slice(0, DEFAULT_MATRIX_LIMIT)),
    [expanded, sortedDimensionRows]
  );
  const hasMoreDimensionRows = sortedDimensionRows.length > DEFAULT_MATRIX_LIMIT;


  const handleSort = (nextKey: MatrixSortKey) => {
    if (sortKey === nextKey) {
      setSortDesc((prev) => !prev);
    } else {
      setSortKey(nextKey);
      setSortDesc(nextKey !== 'key' && nextKey !== 'ttft_avg' && nextKey !== 'latency_avg');
    }
  };

  const buildRowDrillFilters = (row: AnalyticsTelemetryDimensionRow): MonitoringDetailUrlFilters => {
    let next: MonitoringDetailUrlFilters = {
      model: activeFilters.model,
      provider: activeFilters.provider,
      apiKeyHash: activeFilters.apiKeyHash,
      apiKeyHashes: activeFilters.apiKeyHashes,
      apiKeyId: activeFilters.apiKeyId,
      authFile: activeFilters.authFile,
      status: activeFilters.status,
      searchQuery: activeFilters.searchQuery,
      minLatencyMs: activeFilters.minLatencyMs,
      cacheStatus: activeFilters.cacheStatus,
      clientCategory: activeFilters.clientCategory,
    };
    if (activeFilters.credential !== 'all') {
      next = applyCredentialDrillFilters(next, activeFilters.credential, credentialDisplayContext);
    }

    if (viewMode === 'cross_provider') {
      if (row.key && row.key !== '-') {
        next.model = row.key;
      }
      if (row.secondary_key && row.secondary_key !== '-') {
        next.provider = row.secondary_key;
      }
    } else if (dimension === 'model') {
      if (row.key && row.key !== '-') next.model = row.key;
    } else if (dimension === 'provider') {
      if (row.key && row.key !== '-') next.provider = row.key;
    } else if (dimension === 'credential') {
      if (row.key && row.key !== '-') {
        next = applyCredentialDrillFilters(next, row.key, credentialDisplayContext);
      }
    }
    return next;
  };

  const findInspectTarget = (row: AnalyticsTelemetryDimensionRow): EntityDrawerTarget | null => {
    if (!rankings || viewMode !== 'dimension') return null;
    const pool =
      dimension === 'model'
        ? rankings.models
        : dimension === 'provider'
          ? rankings.providers
          : rankings.credentials;
    const matched = pool.find(
      (candidate) =>
        candidate.rawKey === row.key ||
        candidate.filterValue === row.key ||
        candidate.label === row.key
    );
    return matched ? { kind: 'cube', row: matched } : null;
  };

  const renderSortIcon = (key: MatrixSortKey) => {
    if (sortKey !== key) return null;
    return sortDesc ? <IconArrowDownWideNarrow size={12} /> : <IconArrowUpNarrowWide size={12} />;
  };

  const buildMetricTooltip = (
    stats: AnalyticsDistributionStats,
    formatter: (value: number) => string,
    lowerIsBetter: boolean
  ): string => {
    if (stats.samples === 0) return t('usage_analytics.telemetry_kpi_no_samples');
    const avgText = isFiniteStat(stats.avg) ? formatter(stats.avg) : UNAVAILABLE_COST_DISPLAY;
    const minText = isFiniteStat(stats.min) ? formatter(stats.min) : UNAVAILABLE_COST_DISPLAY;
    const maxText = isFiniteStat(stats.max) ? formatter(stats.max) : UNAVAILABLE_COST_DISPLAY;
    const lowLabel = t(
      lowerIsBetter
        ? 'usage_analytics.telemetry_bound_latency_fast'
        : 'usage_analytics.telemetry_bound_tps_low'
    );
    const highLabel = t(
      lowerIsBetter
        ? 'usage_analytics.telemetry_bound_latency_slow'
        : 'usage_analytics.telemetry_bound_tps_high'
    );
    return `${t('usage_analytics.telemetry_series_avg')} ${avgText} · ${lowLabel} ${minText} · ${highLabel} ${maxText} · ${t('usage_analytics.telemetry_samples_inline', { count: formatCompactNumber(stats.samples) })}`;
  };

  const renderReliabilityCell = (row: AnalyticsTelemetryDimensionRow, rowIdx: number) => {
    const totalCalls = row.calls;
    const failedCalls = row.failed_calls;
    const successCalls = Math.max(0, totalCalls - failedCalls);
    const hasCalls = totalCalls > 0;
    const clampedPct = hasCalls ? Math.min(100, Math.max(0, row.success_rate)) : 0;
    const successRateClass = getSuccessRateClass(row);
    const failToneClass =
      failedCalls > 0 && row.success_rate < 80
        ? panelStyles.miniFooterDanger
        : failedCalls > 0 && row.success_rate < 95
          ? panelStyles.miniFooterWarning
          : '';
    const failFillClass =
      failedCalls > 0 && row.success_rate < 80
        ? panelStyles.miniRatioFailDanger
        : panelStyles.miniRatioFailWarn;

    return (
      <td className={styles.numericCell}>
        <div className={panelStyles.miniGaugeCell}>
          <div className={panelStyles.miniGaugeTopRow}>
            <span
              className={[panelStyles.metricAvgValue, successRateClass].filter(Boolean).join(' ')}
              data-testid={`matrix-success-rate-${rowIdx}`}
            >
              {hasCalls ? `${row.success_rate.toFixed(1)}%` : UNAVAILABLE_COST_DISPLAY}
            </span>
            <span className={panelStyles.miniCallsMeta}>
              {t('usage_analytics.telemetry_strip_total_calls', {
                total: formatCompactNumber(totalCalls),
              })}
            </span>
          </div>
          {hasCalls ? (
            <>
              <div className={panelStyles.miniRatioBar} aria-hidden="true">
                {clampedPct > 0 ? (
                  <span
                    className={panelStyles.miniRatioSuccess}
                    style={{ width: `${clampedPct.toFixed(2)}%` }}
                  />
                ) : null}
                {failedCalls > 0 ? (
                  <span
                    className={failFillClass}
                    style={{ width: `${Math.max(2, 100 - clampedPct).toFixed(2)}%` }}
                  />
                ) : null}
              </div>
              <div className={panelStyles.miniGaugeBounds}>
                <span>
                  {t('usage_analytics.telemetry_strip_success_count', {
                    count: formatCompactNumber(successCalls),
                  })}
                </span>
                <span className={failToneClass}>
                  {t('usage_analytics.telemetry_strip_failed_count', {
                    count: formatCompactNumber(failedCalls),
                  })}
                </span>
              </div>
            </>
          ) : null}
        </div>
      </td>
    );
  };

  const renderMetricCell = (
    stats: AnalyticsDistributionStats,
    displayFormatter: (value: number) => string,
    lowerIsBetter: boolean,
    accent: MetricGaugeAccent,
    groupSummary: GroupMetricSummary | null,
    canCompareInGroup: boolean,
    totalRowCalls: number,
    tooltipFormatter: (value: number) => string = displayFormatter
  ) => {
    const avg = readAvgMetric(stats);
    const hasMinMax = stats.samples > 0 && isFiniteStat(stats.min) && isFiniteStat(stats.max);
    const title = buildMetricTooltip(stats, tooltipFormatter, lowerIsBetter);
    const showSampleInline =
      stats.samples > 0 &&
      (stats.samples < LOW_SAMPLE_THRESHOLD ||
        (totalRowCalls >= 10 && stats.samples < totalRowCalls * 0.5));

    if (avg === null) {
      return (
        <td className={styles.numericCell} title={title} aria-label={title}>
          <div className={panelStyles.miniGaugeCell}>
            <span className={panelStyles.metricAvgValue}>{UNAVAILABLE_COST_DISPLAY}</span>
          </div>
        </td>
      );
    }

    let isWinner = false;
    let cueText: string | null = null;
    let cueTone: 'winner' | 'warn' | 'muted' = 'muted';

    if (canCompareInGroup && groupSummary && groupSummary.validCount >= 2) {
      const hasWinner = groupSummary.winnerProviders.length > 0;
      isWinner = hasWinner && Math.abs(avg - groupSummary.bestAvg) <= EPSILON;
      if (isWinner) {
        cueText = lowerIsBetter
          ? t('usage_analytics.telemetry_cue_fastest')
          : t('usage_analytics.telemetry_cue_highest');
        cueTone = 'winner';
      } else if (hasWinner && groupSummary.bestAvg > 0) {
        const deltaPct = ((avg - groupSummary.bestAvg) / groupSummary.bestAvg) * 100;
        const mag = formatMagnitudePct(Math.abs(deltaPct));
        cueText = lowerIsBetter
          ? t('usage_analytics.telemetry_delta_slower', { pct: mag })
          : t('usage_analytics.telemetry_delta_lower', { pct: mag });
        cueTone = (lowerIsBetter ? deltaPct >= 50 : deltaPct <= -25) ? 'warn' : 'muted';
      }
    }

    const markerPct = hasMinMax ? computeMarkerPct(stats.min!, avg, stats.max!) : null;
    const lowLabel = t(
      lowerIsBetter
        ? 'usage_analytics.telemetry_bound_latency_fast'
        : 'usage_analytics.telemetry_bound_tps_low'
    );
    const highLabel = t(
      lowerIsBetter
        ? 'usage_analytics.telemetry_bound_latency_slow'
        : 'usage_analytics.telemetry_bound_tps_high'
    );

    const cueClass =
      cueTone === 'winner'
        ? panelStyles.metricDeltaWinner
        : cueTone === 'warn'
          ? panelStyles.metricDeltaWarn
          : panelStyles.metricDeltaMuted;
    const gaugeToneClass =
      cueTone === 'warn'
        ? panelStyles.miniGaugeWarn
        : accent === 'cyan'
          ? panelStyles.miniGaugeCyan
          : accent === 'blue'
            ? panelStyles.miniGaugeBlue
            : panelStyles.miniGaugeTeal;

    return (
      <td className={styles.numericCell} title={title} aria-label={title}>
        <div className={panelStyles.miniGaugeCell}>
          <div className={panelStyles.miniGaugeTopRow}>
            <div className={panelStyles.miniGaugeLead}>
              <span
                className={[panelStyles.metricAvgValue, isWinner ? panelStyles.metricAvgWinner : '']
                  .filter(Boolean)
                  .join(' ')}
                data-winner={isWinner ? 'true' : undefined}
              >
                {displayFormatter(avg)}
              </span>
              <span className={panelStyles.miniAvgTag}>
                {t('usage_analytics.telemetry_series_avg')}
              </span>
              {showSampleInline ? (
                <span className={panelStyles.miniSampleTag}>
                  {t('usage_analytics.telemetry_samples_inline', {
                    count: formatCompactNumber(stats.samples),
                  })}
                </span>
              ) : null}
            </div>
            {cueText ? <span className={`${panelStyles.metricDelta} ${cueClass}`}>{cueText}</span> : null}
          </div>
          {hasMinMax && markerPct !== null ? (
            <>
              <div
                className={`${panelStyles.miniGaugeTrack} ${gaugeToneClass}`}
                data-testid="metric-range-plot"
                aria-hidden="true"
              >
                <span
                  className={panelStyles.miniGaugeFill}
                  style={{ width: `${markerPct.toFixed(1)}%` }}
                />
                <span
                  className={panelStyles.miniGaugeDot}
                  style={{ left: `${markerPct.toFixed(1)}%` }}
                />
              </div>
              <div className={panelStyles.miniGaugeBounds}>
                <span>
                  {lowLabel} {displayFormatter(stats.min!)}
                </span>
                <span>
                  {highLabel} {displayFormatter(stats.max!)}
                </span>
              </div>
            </>
          ) : stats.samples > 0 ? (
            <span className={panelStyles.miniSampleTag}>
              {t('usage_analytics.telemetry_samples_inline', {
                count: formatCompactNumber(stats.samples),
              })}
            </span>
          ) : null}
        </div>
      </td>
    );
  };

  const renderGroupTakeaway = (group: ModelGroup) => {
    if (group.attributedProviderCount < 2) return null;
    const ttftWinners = group.ttftSummary?.winnerProviders ?? [];
    const tpsWinners = group.tpsSummary?.winnerProviders ?? [];
    const ttftSole = group.ttftSummary?.soleWinner ?? null;
    const tpsSole = group.tpsSummary?.soleWinner ?? null;
    if (ttftWinners.length === 0 && tpsWinners.length === 0) return null;

    if (ttftSole && tpsSole && ttftSole === tpsSole) {
      return (
        <div className={panelStyles.modelGroupTakeaway}>
          <span>
            {t('usage_analytics.telemetry_matrix_overall_leader')}{' '}
            <strong className={panelStyles.winnerHighlight}>{ttftSole}</strong>
          </span>
        </div>
      );
    }

    const ttftLabel = ttftWinners.length > 0 ? ttftWinners.join(' / ') : null;
    const tpsLabel = tpsWinners.length > 0 ? tpsWinners.join(' / ') : null;

    return (
      <div className={panelStyles.modelGroupTakeaway}>
        {ttftLabel ? (
          <span>
            {t('usage_analytics.telemetry_matrix_fastest_ttft')}{' '}
            <strong className={panelStyles.winnerHighlight}>{ttftLabel}</strong>
          </span>
        ) : null}
        {ttftLabel && tpsLabel ? <span aria-hidden="true">·</span> : null}
        {tpsLabel ? (
          <span>
            {t('usage_analytics.telemetry_matrix_highest_tps')}{' '}
            <strong className={panelStyles.winnerHighlight}>{tpsLabel}</strong>
          </span>
        ) : null}
      </div>
    );
  };

  const getSuccessRateClass = (row: AnalyticsTelemetryDimensionRow): string | undefined =>
    row.calls <= 0
      ? undefined
      : row.success_rate < 80
        ? panelStyles.successRateDanger
        : row.success_rate < 95
          ? panelStyles.successRateWarning
          : undefined;

  const dimensionHeading =
    viewMode === 'cross_provider'
      ? t('usage_analytics.dimension_provider')
      : dimension === 'model'
        ? t('usage_analytics.col_model')
        : dimension === 'provider'
          ? t('usage_analytics.dimension_provider')
          : t('usage_analytics.dimension_credential');

  const isEmpty =
    viewMode === 'cross_provider' ? displayGroups.length === 0 : sortedDimensionRows.length === 0;

  let runningRowIdx = 0;

  return (
    <section className={styles.panelCard} data-testid="model-provider-matrix-panel">
      <div className={styles.panelHeader}>
        <div className={styles.panelTitleGroup}>
          <h3 className={styles.panelTitle}>{t('usage_analytics.telemetry_matrix_title')}</h3>
        </div>
        <div className={panelStyles.matrixControlsRow}>
          {activeCompareKeys.length > 0 && onClearCompareSeries ? (
            <div className={panelStyles.matrixCompareChip} data-testid="matrix-compare-status">
              <span>
                {t('usage_analytics.telemetry_compare_selected_count', {
                  count: activeCompareKeys.length,
                  max: MAX_COMPARE_SERIES,
                })}
              </span>
              <button
                type="button"
                className={panelStyles.matrixCompareClearBtn}
                data-testid="matrix-compare-clear"
                onClick={onClearCompareSeries}
              >
                {t('usage_analytics.telemetry_compare_clear')}
              </button>
            </div>
          ) : null}
          {isTransitioning ? (
            <span
              className={panelStyles.transitioningHint}
              data-testid="telemetry-transitioning-hint"
            >
              {t('usage_analytics.transitioning_hint')}
            </span>
          ) : null}
          <SegmentedTabs
            items={modeTabs}
            activeTab={activeMode}
            ariaLabel={t('usage_analytics.telemetry_matrix_title')}
            onChange={handleModeChange}
            size="sm"
            variant="joined"
            responsiveFullWidth={false}
            roleMode="group"
            idBase="perf-matrix-mode"
          />
        </div>
      </div>

      {isEmpty ? (
        <EmptyState
          variant="canvas"
          title={t('usage_analytics.empty_title')}
          description={t('usage_analytics.telemetry_matrix_empty_description')}
        />
      ) : (
        <div className={styles.tableWrap}>
          {isSingleProviderFallback ? (
            <p
              className={panelStyles.matrixFallbackNotice}
              data-testid="matrix-single-provider-fallback-notice"
            >
              <IconInfo size={14} />
              <span>{t('usage_analytics.telemetry_matrix_single_provider_fallback_notice')}</span>
            </p>
          ) : null}

          <table
            className={`${styles.comparisonTable} ${panelStyles.matrixTable}`}
            data-testid="model-provider-matrix-table"
          >
            <thead>
              <tr>
                <th>
                  <button
                    type="button"
                    className={[
                      styles.sortHeaderButton,
                      sortKey === 'key' ? styles.sortHeaderActive : '',
                    ]
                      .filter(Boolean)
                      .join(' ')}
                    onClick={() => handleSort('key')}
                  >
                    <span>{dimensionHeading}</span>
                    {renderSortIcon('key')}
                  </button>
                </th>
                <th>
                  <div className={panelStyles.dualSortHeader}>
                    <button
                      type="button"
                      className={[
                        styles.sortHeaderButton,
                        sortKey === 'success_rate' ? styles.sortHeaderActive : '',
                      ]
                        .filter(Boolean)
                        .join(' ')}
                      onClick={() => handleSort('success_rate')}
                    >
                      <span>{t('usage_analytics.col_success_rate')}</span>
                      {renderSortIcon('success_rate')}
                    </button>
                    <span className={panelStyles.dualSortSeparator} aria-hidden="true">
                      /
                    </span>
                    <button
                      type="button"
                      className={[
                        styles.sortHeaderButton,
                        sortKey === 'calls' ? styles.sortHeaderActive : '',
                      ]
                        .filter(Boolean)
                        .join(' ')}
                      onClick={() => handleSort('calls')}
                    >
                      <span>{t('usage_analytics.col_requests')}</span>
                      {renderSortIcon('calls')}
                    </button>
                  </div>
                </th>
                <th>
                  <button
                    type="button"
                    className={[
                      styles.sortHeaderButton,
                      sortKey === 'ttft_avg' ? styles.sortHeaderActive : '',
                    ]
                      .filter(Boolean)
                      .join(' ')}
                    onClick={() => handleSort('ttft_avg')}
                  >
                    <span>{t('usage_analytics.telemetry_col_ttft')}</span>
                    {renderSortIcon('ttft_avg')}
                  </button>
                </th>
                <th>
                  <button
                    type="button"
                    className={[
                      styles.sortHeaderButton,
                      sortKey === 'latency_avg' ? styles.sortHeaderActive : '',
                    ]
                      .filter(Boolean)
                      .join(' ')}
                    onClick={() => handleSort('latency_avg')}
                  >
                    <span>{t('usage_analytics.telemetry_col_latency')}</span>
                    {renderSortIcon('latency_avg')}
                  </button>
                </th>
                <th>
                  <button
                    type="button"
                    className={[
                      styles.sortHeaderButton,
                      sortKey === 'tps_avg' ? styles.sortHeaderActive : '',
                    ]
                      .filter(Boolean)
                      .join(' ')}
                    onClick={() => handleSort('tps_avg')}
                  >
                    <span>
                      {t(
                        tpsMode === 'include_ttft'
                          ? 'usage_analytics.telemetry_col_tps_all'
                          : 'usage_analytics.telemetry_col_tps'
                      )}
                    </span>
                    <span className={panelStyles.colUnit}>(tok/s)</span>
                    {renderSortIcon('tps_avg')}
                  </button>
                </th>
                <th className={panelStyles.matrixActionHeader}>{t('usage_analytics.col_action')}</th>
              </tr>
            </thead>
            {viewMode === 'cross_provider' ? (
              visibleGroups.map((group) => {
                const isMultiGroup = group.attributedProviderCount >= 2;
                return (
                  <tbody key={group.modelKey}>
                    <tr
                      className={panelStyles.modelGroupHeaderRow}
                      data-testid={`matrix-group-header-${group.modelKey}`}
                    >
                      <th scope="colgroup" colSpan={6}>
                        <div className={panelStyles.modelGroupHeaderInner}>
                          <div className={panelStyles.modelGroupHeaderLead}>
                            <AnalyticsEntityIcon
                              candidates={[group.modelKey]}
                              kind="model"
                              size={15}
                              className={panelStyles.entityBrandIcon}
                            />
                            <code className={panelStyles.modelGroupName}>{group.modelKey}</code>
                            <span className={panelStyles.modelGroupDot} aria-hidden="true">
                              ·
                            </span>
                            <span className={panelStyles.modelGroupMeta}>
                              {t('usage_analytics.telemetry_matrix_provider_count', {
                                count: group.attributedProviderCount,
                              })}
                            </span>
                            <span className={panelStyles.modelGroupDot} aria-hidden="true">
                              ·
                            </span>
                            <span className={panelStyles.modelGroupMeta}>
                              {t('usage_analytics.telemetry_matrix_group_calls', {
                                count: formatCompactNumber(group.totalCalls),
                              })}
                            </span>
                          </div>
                          {renderGroupTakeaway(group)}
                        </div>
                      </th>
                    </tr>
                    {group.rows.map((row) => {
                      const rowIdx = runningRowIdx;
                      runningRowIdx += 1;
                      const drillFilters = buildRowDrillFilters(row);
                      const canDrill = Boolean(
                        !drilldownsDisabled &&
                          bounds &&
                          row.key &&
                          row.key !== '-' &&
                          canDrillToMonitoring(drillFilters)
                      );
                      const attributed = isAttributedProvider(row);
                      const providerLabel = attributed
                        ? row.secondary_key!.trim()
                        : t('usage_analytics.telemetry_matrix_unattributed_provider');
                      const canCompareRow = isMultiGroup && attributed;

                      return (
                        <tr
                          key={`${row.key}-${row.secondary_key ?? ''}-${rowIdx}`}
                          className={canDrill ? styles.comparisonRow : undefined}
                          data-model={row.key}
                          data-testid={`matrix-row-${rowIdx}`}
                          onClick={
                            canDrill && bounds
                              ? () =>
                                  navigate(
                                    buildMonitoringDetailUrl(
                                      { bucketMs: bounds.fromMs, bucketEndMs: bounds.toMs },
                                      drillFilters
                                    )
                                  )
                              : undefined
                          }
                        >
                          <td title={providerLabel}>
                            <span
                              className={[
                                panelStyles.providerCellName,
                                !attributed ? panelStyles.unattributedProvider : '',
                              ]
                                .filter(Boolean)
                                .join(' ')}
                            >
                              {onToggleCompareSeries && attributed ? (
                                <input
                                  type="checkbox"
                                  className={panelStyles.matrixCompareCheckbox}
                                  checked={isRowSelectedForCompare(row.key, providerLabel)}
                                  disabled={
                                    !isRowSelectedForCompare(row.key, providerLabel) &&
                                    compareAtLimit
                                  }
                                  aria-label={t('usage_analytics.telemetry_compare_toggle_row', {
                                    name: `${row.key} · ${providerLabel}`,
                                  })}
                                  title={
                                    !isRowSelectedForCompare(row.key, providerLabel) &&
                                    compareAtLimit
                                      ? t('usage_analytics.telemetry_compare_max_hint', {
                                          max: MAX_COMPARE_SERIES,
                                        })
                                      : t('usage_analytics.telemetry_compare_toggle_row', {
                                          name: `${row.key} · ${providerLabel}`,
                                        })
                                  }
                                  data-testid={`matrix-compare-check-${rowIdx}`}
                                  onClick={(event) => event.stopPropagation()}
                                  onChange={() =>
                                    onToggleCompareSeries('model_provider', {
                                      key: row.key,
                                      secondary_key: providerLabel,
                                    })
                                  }
                                />
                              ) : null}
                              {attributed ? (
                                <AnalyticsEntityIcon
                                  candidates={[providerLabel]}
                                  kind="provider"
                                  size={14}
                                  className={panelStyles.entityBrandIcon}
                                />
                              ) : null}
                              <span className={panelStyles.entityNameEllipsis}>{providerLabel}</span>
                            </span>
                          </td>
                          {renderReliabilityCell(row, rowIdx)}
                          {renderMetricCell(
                            row.ttft,
                            formatDurationMs,
                            true,
                            'cyan',
                            group.ttftSummary,
                            canCompareRow,
                            row.calls
                          )}
                          {renderMetricCell(
                            row.latency,
                            formatDurationMs,
                            true,
                            'blue',
                            group.latencySummary,
                            canCompareRow,
                            row.calls
                          )}
                          {renderMetricCell(
                            row.tps,
                            formatTpsNumeric,
                            false,
                            'teal',
                            group.tpsSummary,
                            canCompareRow,
                            row.calls,
                            formatTpsValue
                          )}
                          <td className={panelStyles.matrixActionCell}>
                            <div className={panelStyles.matrixRowActions}>
                              <button
                                type="button"
                                className={panelStyles.matrixDrillTrigger}
                                disabled={!canDrill}
                                aria-label={t('usage_analytics.view_monitoring_details')}
                                title={t('usage_analytics.view_monitoring_details')}
                                data-testid={`matrix-drill-btn-${rowIdx}`}
                                onClick={(event) => {
                                  event.stopPropagation();
                                  if (canDrill && bounds) {
                                    navigate(
                                      buildMonitoringDetailUrl(
                                        { bucketMs: bounds.fromMs, bucketEndMs: bounds.toMs },
                                        drillFilters
                                      )
                                    );
                                  }
                                }}
                              >
                                <span>{t('usage_analytics.telemetry_drill_short')}</span>
                                <IconChevronRight size={13} />
                              </button>
                            </div>
                          </td>
                        </tr>
                      );
                    })}
                  </tbody>
                );
              })
            ) : (
              <tbody>
                {visibleDimensionRows.map((row, idx) => {
                  const drillFilters = buildRowDrillFilters(row);
                  const canDrill = Boolean(
                    !drilldownsDisabled &&
                      bounds &&
                      row.key &&
                      row.key !== '-' &&
                      canDrillToMonitoring(drillFilters)
                  );
                  const inspectTarget = onInspectEntity ? findInspectTarget(row) : null;
                  const displayKey =
                    dimension === 'credential'
                      ? resolveCredentialMetadata(row.key, credentialDisplayContext).label
                      : row.key || UNAVAILABLE_COST_DISPLAY;

                  return (
                    <tr
                      key={`${row.key}-${row.secondary_key ?? ''}-${idx}`}
                      className={canDrill ? styles.comparisonRow : undefined}
                      data-testid={`matrix-row-${idx}`}
                      onClick={
                        canDrill && bounds
                          ? () =>
                              navigate(
                                buildMonitoringDetailUrl(
                                  { bucketMs: bounds.fromMs, bucketEndMs: bounds.toMs },
                                  drillFilters
                                )
                              )
                          : undefined
                      }
                    >
                      <td>
                        <div className={styles.telemetryCellPrimary}>
                          <span className={panelStyles.entityNameInline}>
                            {onToggleCompareSeries && row.key && row.key !== '-' ? (
                              <input
                                type="checkbox"
                                className={panelStyles.matrixCompareCheckbox}
                                checked={isRowSelectedForCompare(row.key)}
                                disabled={!isRowSelectedForCompare(row.key) && compareAtLimit}
                                aria-label={t('usage_analytics.telemetry_compare_toggle_row', {
                                  name: displayKey,
                                })}
                                title={
                                  !isRowSelectedForCompare(row.key) && compareAtLimit
                                    ? t('usage_analytics.telemetry_compare_max_hint', {
                                        max: MAX_COMPARE_SERIES,
                                      })
                                    : t('usage_analytics.telemetry_compare_toggle_row', {
                                        name: displayKey,
                                      })
                                }
                                data-testid={`matrix-compare-check-${idx}`}
                                onClick={(event) => event.stopPropagation()}
                                onChange={() =>
                                  onToggleCompareSeries(dimension, { key: row.key })
                                }
                              />
                            ) : null}
                            <AnalyticsEntityIcon
                              candidates={
                                dimension === 'credential'
                                  ? [row.secondary_key, displayKey, row.key]
                                  : [displayKey, row.key, row.secondary_key]
                              }
                              kind={dimension}
                              size={15}
                              className={panelStyles.entityBrandIcon}
                            />
                            <strong title={displayKey}>{displayKey}</strong>
                          </span>
                          {row.secondary_key ? (
                            <span className={styles.telemetrySubMeta}>{row.secondary_key}</span>
                          ) : null}
                        </div>
                      </td>
                      {renderReliabilityCell(row, idx)}
                      {renderMetricCell(row.ttft, formatDurationMs, true, 'cyan', null, false, row.calls)}
                      {renderMetricCell(
                        row.latency,
                        formatDurationMs,
                        true,
                        'blue',
                        null,
                        false,
                        row.calls
                      )}
                      {renderMetricCell(
                        row.tps,
                        formatTpsNumeric,
                        false,
                        'teal',
                        null,
                        false,
                        row.calls,
                        formatTpsValue
                      )}
                      <td className={panelStyles.matrixActionCell}>
                        <div className={panelStyles.matrixRowActions}>
                          {inspectTarget && onInspectEntity ? (
                            <button
                              type="button"
                              className={styles.inlineIconButton}
                              disabled={drilldownsDisabled}
                              title={t('usage_analytics.inspect_entity')}
                              aria-label={t('usage_analytics.inspect_entity')}
                              data-testid={`matrix-inspect-btn-${idx}`}
                              onClick={(event) => {
                                event.stopPropagation();
                                if (!drilldownsDisabled) {
                                  onInspectEntity(inspectTarget);
                                }
                              }}
                            >
                              <IconEye size={14} />
                            </button>
                          ) : null}
                          <button
                            type="button"
                            className={panelStyles.matrixDrillTrigger}
                            disabled={!canDrill}
                            aria-label={t('usage_analytics.view_monitoring_details')}
                            title={t('usage_analytics.view_monitoring_details')}
                            data-testid={`matrix-drill-btn-${idx}`}
                            onClick={(event) => {
                              event.stopPropagation();
                              if (canDrill && bounds) {
                                navigate(
                                  buildMonitoringDetailUrl(
                                    { bucketMs: bounds.fromMs, bucketEndMs: bounds.toMs },
                                    drillFilters
                                  )
                                );
                              }
                            }}
                          >
                            <span>{t('usage_analytics.telemetry_drill_short')}</span>
                            <IconChevronRight size={13} />
                          </button>
                        </div>
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            )}
          </table>

          {viewMode === 'cross_provider' &&
          ((hasMultiProvider && hasSingleProvider) ||
            hasMoreGroups ||
            matrixRows.length >= MATRIX_BACKEND_CAP) ? (
            <div
              className={panelStyles.matrixFooterBar}
              data-testid={
                hasMultiProvider && hasSingleProvider ? 'matrix-single-provider-footer' : undefined
              }
            >
              <div className={panelStyles.matrixFooterActions}>
                {hasMultiProvider && hasSingleProvider ? (
                  <Button
                    type="button"
                    variant="ghost"
                    size="xs"
                    data-testid="matrix-single-provider-toggle"
                    onClick={() => {
                      setShowSingleProviders((prev) => !prev);
                      setExpanded(false);
                    }}
                  >
                    {showSingleProviders
                      ? t('usage_analytics.telemetry_matrix_hide_single_providers')
                      : t('usage_analytics.telemetry_matrix_show_single_providers', {
                          count: singleProviderGroups.length,
                        })}
                  </Button>
                ) : null}
                {hasMoreGroups ? (
                  <Button
                    type="button"
                    variant="ghost"
                    size="xs"
                    data-testid="matrix-expand-toggle"
                    onClick={() => setExpanded((prev) => !prev)}
                  >
                    {expanded
                      ? t('usage_analytics.telemetry_matrix_group_show_less', {
                          limit: DEFAULT_GROUP_LIMIT,
                        })
                      : t('usage_analytics.telemetry_matrix_group_show_more', {
                          total: displayGroups.length,
                        })}
                  </Button>
                ) : null}
              </div>
              {matrixRows.length >= MATRIX_BACKEND_CAP ? (
                <span className={panelStyles.matrixCapNotice} data-testid="matrix-cap-notice">
                  {t('usage_analytics.telemetry_matrix_cap_notice', {
                    cap: MATRIX_BACKEND_CAP,
                  })}
                </span>
              ) : null}
            </div>
          ) : viewMode === 'dimension' && hasMoreDimensionRows ? (
            <div className={panelStyles.tableFooterToggle}>
              <Button
                type="button"
                variant="ghost"
                size="xs"
                data-testid="matrix-expand-toggle"
                onClick={() => setExpanded((prev) => !prev)}
              >
                {expanded
                  ? t('usage_analytics.telemetry_table_show_less', { limit: DEFAULT_MATRIX_LIMIT })
                  : t('usage_analytics.telemetry_table_show_more', {
                      total: sortedDimensionRows.length,
                    })}
              </Button>
            </div>
          ) : null}
        </div>
      )}
    </section>
  );
}
