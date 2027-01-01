import { useEffect, useMemo, useRef, useState } from 'react';
import { useTranslation } from 'react-i18next';
import type { ComposeOption } from 'echarts/core';
import type { BarSeriesOption, LineSeriesOption } from 'echarts/charts';
import type {
  GridComponentOption,
  LegendComponentOption,
  MarkLineComponentOption,
  TooltipComponentOption,
} from 'echarts/components';
import { EChartsView } from '@/components/charts/EChartsView';
import { EmptyState } from '@/components/ui/EmptyState';
import { IconCheck, IconSlidersHorizontal } from '@/components/ui/icons';
import { SegmentedTabs, type SegmentedTabItem } from '@/components/ui/SegmentedTabs';
import { useThemeStore } from '@/stores';
import { getDataPalette, hexToRgba } from '@/utils/dataPalette';
import {
  formatCompactNumber,
  formatDurationMs,
  formatUsd,
  UNAVAILABLE_COST_DISPLAY,
} from '@/utils/usage';
import { AnalyticsEntityIcon } from '../components/AnalyticsEntityIcon';
import { formatUsageUsd, type CubeTrendResult } from '../model/cubePivot';
import type { UsageCubeGroupBy, UsageCubeMetricKey, UsageTokenAnatomyScope } from '../model/types';
import { CUBE_GROUP_BY_OPTIONS } from '../model/urlState';
import {
  escapeHtml,
  getTooltipOption,
  tooltipHtml,
  tooltipRowHtml,
  useUsageChartTheme,
} from './chartTheme';
import styles from '../UsageAnalyticsPage.module.scss';

type CubeTrendOption = ComposeOption<
  | BarSeriesOption
  | LineSeriesOption
  | GridComponentOption
  | TooltipComponentOption
  | LegendComponentOption
  | MarkLineComponentOption
>;

export type CubeTrendRenderMode = 'stacked' | 'line' | 'percent';

export interface CubeTrendChartProps {
  trend: CubeTrendResult;
  groupBy: UsageCubeGroupBy;
  onGroupByChange?: (groupBy: UsageCubeGroupBy) => void;
  pinnedSeriesIds?: string[];
  onPinnedSeriesIdsChange?: (ids: string[]) => void;
  maxPinnedSeries?: number;
  compareEnabled?: boolean;
  pricingUnavailable?: boolean;
  tokenScope?: UsageTokenAnatomyScope;
  title?: string;
  subtitle?: string;
  showGroupBySelector?: boolean;
  testId?: string;
}
const isFiniteNumber = (value: number | null | undefined): value is number =>
  typeof value === 'number' && Number.isFinite(value);

const formatSeriesMetricValue = (
  metric: UsageCubeMetricKey,
  value: number | null | undefined,
  pricingUnavailable: boolean
): string => {
  if (!isFiniteNumber(value)) {
    return UNAVAILABLE_COST_DISPLAY;
  }
  if (metric === 'cost') {
    return pricingUnavailable ? UNAVAILABLE_COST_DISPLAY : formatUsageUsd(value);
  }
  if (metric === 'latency') {
    return formatDurationMs(value);
  }
  return formatCompactNumber(value);
};

export function CubeTrendChart({
  trend,
  groupBy,
  onGroupByChange,
  pinnedSeriesIds = [],
  onPinnedSeriesIdsChange,
  maxPinnedSeries = 5,
  compareEnabled = false,
  pricingUnavailable = false,
  tokenScope = 'all',
  title,
  subtitle,
  showGroupBySelector = true,
  testId = 'cube-trend-card',
}: CubeTrendChartProps) {
  const { t } = useTranslation();
  const resolvedTheme = useThemeStore((state) => state.resolvedTheme);
  const chartTheme = useUsageChartTheme();
  const palette = useMemo(() => getDataPalette(resolvedTheme), [resolvedTheme]);
  const [renderMode, setRenderMode] = useState<CubeTrendRenderMode>('stacked');
  const [pickerOpen, setPickerOpen] = useState(false);
  const [prevGroupBy, setPrevGroupBy] = useState(groupBy);
  if (prevGroupBy !== groupBy) {
    setPrevGroupBy(groupBy);
    if (pickerOpen) setPickerOpen(false);
  }
  const pickerRef = useRef<HTMLDivElement | null>(null);
  const pickerTriggerRef = useRef<HTMLButtonElement | null>(null);

  useEffect(() => {
    if (!pickerOpen || typeof document === 'undefined') return;
    const onPointerDown = (event: MouseEvent) => {
      if (pickerRef.current && !pickerRef.current.contains(event.target as Node)) {
        setPickerOpen(false);
      }
    };
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape') {
        setPickerOpen(false);
        pickerTriggerRef.current?.focus();
      }
    };
    document.addEventListener('mousedown', onPointerDown);
    document.addEventListener('keydown', onKeyDown);
    return () => {
      document.removeEventListener('mousedown', onPointerDown);
      document.removeEventListener('keydown', onKeyDown);
    };
  }, [pickerOpen]);
  // High-contrast categorical palette ordered with alternating cool/warm hues so adjacent
  // stacked bar segments and legend entries remain clearly distinguishable in both themes.
  const seriesPalette = useMemo(
    () => [
      palette.blue,
      palette.amber,
      palette.violet,
      palette.emerald,
      palette.pink,
      palette.cyan,
      palette.red,
      palette.teal,
    ],
    [palette]
  );

  const groupByItems = useMemo<ReadonlyArray<SegmentedTabItem<UsageCubeGroupBy>>>(
    () =>
      CUBE_GROUP_BY_OPTIONS.map((option) => ({
        id: option,
        label: t(`usage_analytics.group_by_${option}`),
      })),
    [t]
  );

  const hasData =
    trend.buckets.length > 0 &&
    trend.series.some(
      (item) =>
        item.values.some((v) => isFiniteNumber(v) && v > 0) ||
        (item.callsByBucket.some((c) => c > 0) && item.values.some((v) => isFiniteNumber(v)))
    );

  const isTotalView = groupBy === 'total' && trend.series.length === 1;
  const hasRawComparison =
    compareEnabled &&
    !(trend.metric === 'cost' && pricingUnavailable) &&
    Array.isArray(trend.comparisonValues) &&
    trend.comparisonValues.some((v) => v !== null);
  // Only overlay total-window comparison baseline in Total view to avoid distorting grouped Y-axes
  const hasComparisonOverlay = isTotalView && hasRawComparison;

  const summaryStats = useMemo(() => {
    if (!hasData) return null;
    const granLabel = t(`usage_analytics.granularity_${trend.granularity}`);

    if (isTotalView) {
      const s = trend.series[0];
      if (!s) return null;
      let peakVal = -Infinity;
      let peakIdx = -1;
      let sum = 0;
      let count = 0;
      s.values.forEach((v, idx) => {
        if (!isFiniteNumber(v)) return;
        sum += v;
        count += 1;
        if (v > peakVal) {
          peakVal = v;
          peakIdx = idx;
        }
      });
      if (count === 0 || peakIdx < 0) return null;
      const avg = sum / count;
      const peakLabel = trend.bucketLabels[peakIdx] ?? '';
      return {
        peakIdx,
        peakVal,
        avg,
        text: t('usage_analytics.cube_trend_summary_total', {
          granularity: granLabel,
          peak: formatSeriesMetricValue(trend.metric, peakVal, pricingUnavailable),
          peakLabel,
          avg: formatSeriesMetricValue(trend.metric, avg, pricingUnavailable),
        }),
        compareHint: '',
      };
    }

    // Grouped view summary
    const namedSeries = trend.series.filter((item) => !item.isOther);
    const compareHint =
      hasRawComparison && !isTotalView
        ? t('usage_analytics.cube_trend_summary_compare_total_only')
        : '';

    if (trend.metric === 'latency') {
      // Use sample-weighted series mean (totalValue) so sparse buckets never invert slowest/fastest order.
      const scored = namedSeries
        .filter((item) => isFiniteNumber(item.totalValue) && item.totalValue > 0)
        .map((item) => ({ label: item.label, avg: item.totalValue }))
        .sort((a, b) => b.avg - a.avg);
      if (scored.length === 0) return null;
      const slowest = scored[0];
      const fastest = scored[scored.length - 1];
      return {
        peakIdx: -1,
        peakVal: 0,
        avg: null as number | null,
        text: t('usage_analytics.cube_trend_summary_grouped_latency', {
          granularity: granLabel,
          slowest: slowest.label,
          slowestValue: formatDurationMs(slowest.avg),
          fastest: fastest.label,
          fastestValue: formatDurationMs(fastest.avg),
        }),
        compareHint,
      };
    }

    const totalSum = trend.series.reduce(
      (acc, item) => acc + (isFiniteNumber(item.totalValue) ? item.totalValue : 0),
      0
    );
    const leader = [...namedSeries].sort((a, b) => b.totalValue - a.totalValue)[0];
    if (!leader || totalSum <= 0) return null;
    const share = Math.min(100, Math.max(0, (leader.totalValue / totalSum) * 100));
    return {
      peakIdx: -1,
      peakVal: 0,
      avg: null as number | null,
      text: t('usage_analytics.cube_trend_summary_grouped', {
        granularity: granLabel,
        leader: leader.label,
        share: share.toFixed(1),
        count: trend.series.length,
      }),
      compareHint,
    };
  }, [hasData, hasRawComparison, isTotalView, pricingUnavailable, t, trend]);

  const isAdditiveGrouped = !isTotalView && trend.metric !== 'latency';
  const effectiveRenderMode: CubeTrendRenderMode = isAdditiveGrouped ? renderMode : 'line';
  const isBarMode = effectiveRenderMode === 'stacked' || effectiveRenderMode === 'percent';
  const isPercentMode = effectiveRenderMode === 'percent';

  const availableGroups = useMemo(() => trend.availableGroups ?? [], [trend.availableGroups]);
  const activePinnedSet = useMemo(() => {
    const validIds = new Set(availableGroups.map((g) => g.id));
    return new Set(pinnedSeriesIds.filter((id) => validIds.has(id)));
  }, [availableGroups, pinnedSeriesIds]);

  const renderModeItems = useMemo<ReadonlyArray<SegmentedTabItem<CubeTrendRenderMode>>>(
    () => [
      { id: 'stacked', label: t('usage_analytics.cube_trend_mode_stacked') },
      { id: 'line', label: t('usage_analytics.cube_trend_mode_line') },
      { id: 'percent', label: t('usage_analytics.cube_trend_mode_percent') },
    ],
    [t]
  );

  const handleTogglePinSeries = (id: string) => {
    if (!onPinnedSeriesIdsChange) return;
    const current = Array.from(activePinnedSet);
    if (activePinnedSet.has(id)) {
      onPinnedSeriesIdsChange(current.filter((item) => item !== id));
      return;
    }
    if (current.length >= maxPinnedSeries) return;
    onPinnedSeriesIdsChange([...current, id]);
  };

  const option = useMemo<CubeTrendOption>(() => {
    const showArea = isTotalView && !trend.series[0]?.isOther;
    const showPeakMarker =
      showArea &&
      trend.buckets.length >= 3 &&
      summaryStats !== null &&
      summaryStats.peakIdx >= 0 &&
      summaryStats.peakVal > 0 &&
      !(trend.metric === 'cost' && pricingUnavailable);

    const baselineName = t('usage_analytics.previous_window_baseline');
    const primaryColor = palette.blue;

    const bucketTotals = isAdditiveGrouped
      ? trend.buckets.map((_, bucketIdx) =>
          trend.series.reduce((sum, item) => {
            const val = item.values[bucketIdx];
            return isFiniteNumber(val) && val > 0 ? sum + val : sum;
          }, 0)
        )
      : [];

    // Determine the topmost non-zero stacked bar per bucket so only the cap receives rounded top corners.
    const topStackIndexByBucket = isBarMode
      ? trend.buckets.map((_, bucketIdx) => {
          for (let sIdx = trend.series.length - 1; sIdx >= 0; sIdx -= 1) {
            const v = trend.series[sIdx]?.values[bucketIdx];
            if (isFiniteNumber(v) && v > 0) return sIdx;
          }
          return -1;
        })
      : [];

    // Collision-free deterministic color assignment: prefer each series's stable rank in
    // availableGroups so pinning/unpinning preserves hue identity, and probe unused slots
    // so visible series never share the same color (up to seriesPalette.length = 8).
    const rankById = new Map<string, number>();
    availableGroups.forEach((group, rank) => {
      rankById.set(group.id, rank);
    });
    const usedPaletteIndices = new Set<number>();
    const colorBySeriesId = new Map<string, string>();
    const paletteLen = seriesPalette.length;
    let nonOtherIdx = 0;
    for (const item of trend.series) {
      if (item.isOther) continue;
      const preferred = (rankById.get(item.id) ?? nonOtherIdx) % paletteLen;
      let chosen = preferred;
      for (let step = 0; step < paletteLen; step += 1) {
        const candidate = (preferred + step) % paletteLen;
        if (!usedPaletteIndices.has(candidate)) {
          chosen = candidate;
          break;
        }
      }
      usedPaletteIndices.add(chosen);
      colorBySeriesId.set(item.id, seriesPalette[chosen]);
      nonOtherIdx += 1;
    }

    const resolveSeriesColor = (seriesId: string): string =>
      colorBySeriesId.get(seriesId) ?? primaryColor;

    const chartSeries: Array<BarSeriesOption | LineSeriesOption> = isBarMode
      ? trend.series.map((seriesItem, idx): BarSeriesOption => {
          const color = seriesItem.isOther
            ? palette.slate
            : resolveSeriesColor(seriesItem.id);
          return {
            name: seriesItem.label,
            type: 'bar',
            stack: 'grouped-total',
            barMaxWidth: 28,
            emphasis: { focus: 'series' },
            itemStyle: {
              color,
              borderColor: chartTheme.surface.tooltipBackground,
              borderWidth: 1,
            },
            data: seriesItem.values.map((val, bucketIdx) => {
              const safeRaw = isFiniteNumber(val) && val > 0 ? val : 0;
              const bucketSum = bucketTotals[bucketIdx] ?? 0;
              const plotVal = isPercentMode
                ? bucketSum > 0
                  ? Number(((safeRaw / bucketSum) * 100).toFixed(2))
                  : 0
                : safeRaw;
              const isCap = topStackIndexByBucket[bucketIdx] === idx && safeRaw > 0;
              return isCap
                ? {
                    value: plotVal,
                    itemStyle: { borderRadius: [4, 4, 0, 0] },
                  }
                : plotVal;
            }),
          };
        })
      : trend.series.map((seriesItem): LineSeriesOption => {
          const color = seriesItem.isOther
            ? palette.slate
            : isTotalView
              ? primaryColor
              : resolveSeriesColor(seriesItem.id);
          const seriesLabel =
            isTotalView && hasComparisonOverlay
              ? t('usage_analytics.cube_trend_current_series')
              : seriesItem.label;

          const dataPoints = showPeakMarker
            ? seriesItem.values.map((val, ptIdx) =>
                ptIdx === summaryStats.peakIdx && isFiniteNumber(val)
                  ? {
                      value: val,
                      symbol: 'circle',
                      symbolSize: 7,
                      showSymbol: true,
                      itemStyle: {
                        color: chartTheme.surface.tooltipBackground,
                        borderColor: color,
                        borderWidth: 2,
                      },
                      label: {
                        show: true,
                        position: 'top' as const,
                        distance: 6,
                        formatter: formatSeriesMetricValue(trend.metric, val, pricingUnavailable),
                        color: chartTheme.surface.tooltipText,
                        fontSize: 11,
                        fontWeight: 600,
                      },
                    }
                  : val
              )
            : seriesItem.values;

          const showAvgLine =
            showArea &&
            !hasComparisonOverlay &&
            trend.buckets.length >= 3 &&
            summaryStats !== null &&
            isFiniteNumber(summaryStats.avg) &&
            summaryStats.avg > 0 &&
            !(trend.metric === 'cost' && pricingUnavailable);

          return {
            name: seriesLabel,
            type: 'line',
            smooth: 0.25,
            smoothMonotone: 'x',
            showSymbol: trend.buckets.length <= 2 || showPeakMarker,
            symbolSize: showPeakMarker ? 0 : 6,
            connectNulls: false,
            emphasis: isTotalView ? undefined : { focus: 'series' },
            data: dataPoints,
            lineStyle: {
              width: seriesItem.isOther ? 1.5 : 2,
              type: seriesItem.isOther ? 'dotted' : 'solid',
              color,
            },
            itemStyle: { color },
            ...(showArea
              ? {
                  areaStyle: {
                    color: {
                      type: 'linear',
                      x: 0,
                      y: 0,
                      x2: 0,
                      y2: 1,
                      colorStops: [
                        { offset: 0, color: hexToRgba(color, 0.16) },
                        { offset: 1, color: hexToRgba(color, 0.01) },
                      ],
                    },
                  },
                }
              : {}),
            ...(showAvgLine && summaryStats.avg !== null
              ? {
                  markLine: {
                    silent: true,
                    symbol: ['none', 'none'],
                    label: {
                      show: true,
                      position: 'insideEndTop',
                      formatter: t('usage_analytics.cube_trend_avg_line', {
                        value: formatSeriesMetricValue(
                          trend.metric,
                          summaryStats.avg,
                          pricingUnavailable
                        ),
                      }),
                      fontSize: 11,
                      color: chartTheme.surface.axisLabel,
                    },
                    lineStyle: {
                      type: 'dashed',
                      width: 1,
                      color: hexToRgba(color, 0.45),
                    },
                    data: [{ yAxis: summaryStats.avg }],
                  },
                }
              : {}),
          };
        });

    if (hasComparisonOverlay && trend.comparisonValues) {
      chartSeries.push({
        name: baselineName,
        type: 'line',
        smooth: 0.25,
        smoothMonotone: 'x',
        showSymbol: false,
        connectNulls: false,
        data: trend.comparisonValues,
        lineStyle: {
          width: 1.75,
          type: 'dashed',
          color: chartTheme.surface.axisLabel,
        },
        itemStyle: { color: chartTheme.surface.axisLabel },
      });
    }

    const showLegend = chartSeries.length > 1;

    return {
      animationDuration: 240,
      grid: {
        top: showLegend ? 40 : 26,
        right: 20,
        bottom: 22,
        left: 10,
        containLabel: true,
      },
      legend: {
        show: showLegend,
        top: 0,
        left: 0,
        type: 'scroll',
        icon: 'roundRect',
        itemWidth: isBarMode ? 10 : 12,
        itemHeight: isBarMode ? 8 : 3,
        itemGap: 14,
        textStyle: {
          color: chartTheme.surface.axisLabel,
          fontSize: 12,
        },
      },
      tooltip: {
        ...getTooltipOption(chartTheme),
        trigger: 'axis',
        axisPointer: isBarMode
          ? { type: 'shadow' }
          : {
              type: 'line',
              lineStyle: { color: chartTheme.surface.axisPointer },
            },
        formatter: (params: unknown) => {
          const list = Array.isArray(params) ? params : params ? [params] : [];
          if (list.length === 0) return '';
          const first = list[0] as { axisValueLabel?: string; dataIndex?: number };
          const dataIndex = typeof first.dataIndex === 'number' ? first.dataIndex : -1;
          const entries = list.map((raw) => {
            const item = raw as {
              seriesName?: string;
              seriesIndex?: number;
              value?: number | { value?: number } | null;
              color?: string;
            };
            const rawPlotVal =
              item.value && typeof item.value === 'object' ? item.value.value : item.value;
            const sIdx = typeof item.seriesIndex === 'number' ? item.seriesIndex : -1;
            const isBaseline = item.seriesName === baselineName;
            const rawSeriesVal =
              !isBaseline && sIdx >= 0 && dataIndex >= 0
                ? trend.series[sIdx]?.values[dataIndex]
                : rawPlotVal;
            const val = isFiniteNumber(rawSeriesVal) ? rawSeriesVal : null;
            const sampleCount =
              trend.metric === 'latency' &&
              sIdx >= 0 &&
              dataIndex >= 0 &&
              !isBaseline
                ? (trend.series[sIdx]?.latencySamplesByBucket?.[dataIndex] ?? null)
                : null;
            return {
              name: item.seriesName ?? '',
              value: val,
              color: typeof item.color === 'string' ? item.color : chartTheme.surface.axisLabel,
              isBaseline,
              sampleCount,
            };
          });
          if (!isTotalView) {
            entries.sort((a, b) => {
              if (a.isBaseline !== b.isBaseline) return a.isBaseline ? 1 : -1;
              return (b.value ?? -Infinity) - (a.value ?? -Infinity);
            });
          }
          const bucketTotal =
            isAdditiveGrouped && dataIndex >= 0
              ? (bucketTotals[dataIndex] ?? 0)
              : 0;
          const visibleEntries = isBarMode
            ? entries.filter((entry) => entry.isBaseline || (entry.value !== null && entry.value > 0))
            : entries;
          const effectiveEntries = visibleEntries.length > 0 ? visibleEntries : entries;

          const rows = effectiveEntries
            .map((entry) => {
              const dot = `<span style="display:inline-block;width:7px;height:7px;border-radius:999px;background:${escapeHtml(entry.color)};margin-right:6px;vertical-align:middle"></span>`;
              const baseVal = formatSeriesMetricValue(
                trend.metric,
                entry.value,
                pricingUnavailable
              );
              let rightText = baseVal;
              if (isAdditiveGrouped && !entry.isBaseline && bucketTotal > 0 && entry.value !== null) {
                const sharePct = ((entry.value / bucketTotal) * 100).toFixed(1);
                rightText = isPercentMode ? `${sharePct}% · ${baseVal}` : `${baseVal} (${sharePct}%)`;
              } else if (
                trend.metric === 'latency' &&
                entry.sampleCount !== null &&
                entry.sampleCount > 0
              ) {
                const sampleNote =
                  entry.sampleCount < 5
                    ? t('usage_analytics.cube_trend_low_sample', { count: entry.sampleCount })
                    : t('usage_analytics.cube_trend_sample_count', { count: entry.sampleCount });
                rightText = `${baseVal} · ${sampleNote}`;
              }
              return tooltipRowHtml(
                chartTheme,
                `${dot}${escapeHtml(entry.name)}`,
                escapeHtml(rightText)
              );
            })
            .join('');

          const totalRow =
            isAdditiveGrouped && bucketTotal > 0
              ? `<div style="margin-top:6px;padding-top:6px;border-top:1px solid ${escapeHtml(chartTheme.surface.tooltipBorder)}">${tooltipRowHtml(
                  chartTheme,
                  escapeHtml(t('usage_analytics.cube_trend_bucket_total')),
                  escapeHtml(formatSeriesMetricValue(trend.metric, bucketTotal, pricingUnavailable))
                )}</div>`
              : '';

          return tooltipHtml(chartTheme, `${rows}${totalRow}`, escapeHtml(first.axisValueLabel ?? ''));
        },
      },
      xAxis: {
        type: 'category',
        boundaryGap: isBarMode,
        data: trend.bucketLabels,
        axisLine: { lineStyle: { color: chartTheme.surface.axisLine } },
        axisTick: { show: false },
        axisLabel: { color: chartTheme.surface.axisLabel, fontSize: 11, margin: 10 },
      },
      yAxis: {
        type: 'value',
        ...(isPercentMode ? { min: 0, max: 100 } : {}),
        splitLine: { lineStyle: { color: chartTheme.surface.splitLine, type: 'dashed' } },
        axisLabel: {
          color: chartTheme.surface.axisLabel,
          fontSize: 11,
          formatter: (val: number) => {
            if (isPercentMode) return `${Math.round(val)}%`;
            if (trend.metric === 'cost') {
              return pricingUnavailable ? UNAVAILABLE_COST_DISPLAY : formatUsd(val);
            }
            if (trend.metric === 'latency') return formatDurationMs(val);
            return formatCompactNumber(val);
          },
        },
      },
      series: chartSeries,
    };
  }, [
    availableGroups,
    chartTheme,
    hasComparisonOverlay,
    isAdditiveGrouped,
    isBarMode,
    isPercentMode,
    isTotalView,
    palette.blue,
    palette.slate,
    pricingUnavailable,
    seriesPalette,
    summaryStats,
    t,
    trend,
  ]);
  const resolvedTitle =
    title ??
    (trend.metric === 'tokens' && tokenScope === 'net'
      ? t('usage_analytics.cube_trend_title_net_tokens')
      : t(`usage_analytics.cube_trend_title_${trend.metric}`));

  return (
    <section
      className={[styles.panelCard, styles.insightsPanelCard].join(' ')}
      data-testid={testId}
    >
      <div className={styles.panelHeader}>
        <div className={styles.panelTitleGroup}>
          <h2 className={styles.panelTitle}>{resolvedTitle}</h2>
          {subtitle ? <p className={styles.panelSubtitle}>{subtitle}</p> : null}
        </div>
        {showGroupBySelector && onGroupByChange ? (
          <div className={styles.panelActions}>
            <SegmentedTabs
              ariaLabel={t('usage_analytics.group_by_aria_label')}
              items={groupByItems}
              activeTab={groupBy}
              onChange={onGroupByChange}
              variant="joined"
              roleMode="group"
              size="sm"
              responsiveFullWidth={false}
            />
          </div>
        ) : null}
      </div>

      {summaryStats || isAdditiveGrouped || (!isTotalView && availableGroups.length > 1) ? (
        <div className={styles.cubeTrendSummaryBar} data-testid="cube-trend-summary">
          <div className={styles.cubeTrendSummaryLead}>
            {summaryStats ? (
              <span className={styles.cubeTrendSummaryText}>{summaryStats.text}</span>
            ) : null}
            {summaryStats?.compareHint ? (
              <span className={styles.cubeTrendSummaryHint}>{summaryStats.compareHint}</span>
            ) : null}
          </div>
          {!isTotalView ? (
            <div className={styles.cubeTrendSubControls}>
              {isAdditiveGrouped ? (
                <SegmentedTabs<CubeTrendRenderMode>
                  ariaLabel={t('usage_analytics.cube_trend_mode_aria')}
                  items={renderModeItems}
                  activeTab={effectiveRenderMode}
                  onChange={setRenderMode}
                  variant="joined"
                  roleMode="group"
                  size="sm"
                  responsiveFullWidth={false}
                />
              ) : null}
              {availableGroups.length > 1 && onPinnedSeriesIdsChange ? (
                <div className={styles.cubeTrendPickerWrap} ref={pickerRef}>
                  <button
                    ref={pickerTriggerRef}
                    type="button"
                    className={[
                      styles.cubeTrendPickerBtn,
                      activePinnedSet.size > 0 ? styles.cubeTrendPickerBtnActive : '',
                    ]
                      .filter(Boolean)
                      .join(' ')}
                    aria-expanded={pickerOpen}
                    data-testid="cube-trend-series-picker-btn"
                    onClick={() => setPickerOpen((prev) => !prev)}
                  >
                    <IconSlidersHorizontal size={12} aria-hidden="true" />
                    <span>
                      {activePinnedSet.size > 0
                        ? t('usage_analytics.cube_trend_pinned_count', {
                            count: activePinnedSet.size,
                            max: maxPinnedSeries,
                          })
                        : t('usage_analytics.cube_trend_pick_series')}
                    </span>
                  </button>
                  {pickerOpen ? (
                    <div
                      className={styles.cubeTrendPickerPopover}
                      role="dialog"
                      aria-label={t('usage_analytics.cube_trend_pick_series')}
                      data-testid="cube-trend-series-picker-popover"
                    >
                      <div className={styles.cubeTrendPickerHeader}>
                        <span>
                          {t('usage_analytics.cube_trend_pick_hint', { max: maxPinnedSeries })}
                        </span>
                        {activePinnedSet.size > 0 ? (
                          <button
                            type="button"
                            className={styles.cubeTrendPickerReset}
                            onClick={() => onPinnedSeriesIdsChange([])}
                          >
                            {t('usage_analytics.cube_trend_reset_top5')}
                          </button>
                        ) : null}
                      </div>
                      <div className={styles.cubeTrendPickerList}>
                        {availableGroups.map((item) => {
                          const checked = activePinnedSet.has(item.id);
                          const disabled = !checked && activePinnedSet.size >= maxPinnedSeries;
                          const iconKind =
                            groupBy === 'model'
                              ? 'model'
                              : groupBy === 'provider'
                                ? 'provider'
                                : groupBy === 'credential'
                                  ? 'credential'
                                  : 'auto';
                          return (
                            <button
                              key={item.id}
                              type="button"
                              className={[
                                styles.cubeTrendPickerItem,
                                checked ? styles.cubeTrendPickerItemChecked : '',
                              ]
                                .filter(Boolean)
                                .join(' ')}
                              disabled={disabled}
                              aria-pressed={checked}
                              onClick={() => handleTogglePinSeries(item.id)}
                            >
                              <span className={styles.cubeTrendPickerCheck}>
                                {checked ? <IconCheck size={11} aria-hidden="true" /> : null}
                              </span>
                              {groupBy !== 'apiKey' ? (
                                <AnalyticsEntityIcon
                                  candidates={[item.label, item.filterValue]}
                                  kind={iconKind}
                                  size={14}
                                />
                              ) : null}
                              <span className={styles.cubeTrendPickerLabel}>{item.label}</span>
                              <span className={styles.cubeTrendPickerValue}>
                                {formatSeriesMetricValue(
                                  trend.metric,
                                  item.totalValue,
                                  pricingUnavailable
                                )}
                              </span>
                            </button>
                          );
                        })}
                      </div>
                    </div>
                  ) : null}
                </div>
              ) : null}
            </div>
          ) : null}
        </div>
      ) : null}
      {hasData ? (
        <div className={styles.chartWrap}>
          <EChartsView
            option={option}
            ariaLabel={resolvedTitle}
            style={{ width: '100%', height: '300px' }}
          />
        </div>
      ) : (
        <EmptyState
          variant="canvas"
          title={t('usage_analytics.empty_title')}
          description={t('usage_analytics.empty_description')}
        />
      )}
    </section>
  );
}
