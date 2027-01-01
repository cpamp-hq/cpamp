import { useMemo, type KeyboardEvent } from 'react';
import { useTranslation } from 'react-i18next';
import type { ComposeOption } from 'echarts/core';
import type { HeatmapSeriesOption } from 'echarts/charts';
import type {
  GridComponentOption,
  TooltipComponentOption,
  VisualMapComponentOption,
} from 'echarts/components';
import { EChartsView } from '@/components/charts/EChartsView';
import { EmptyState } from '@/components/ui/EmptyState';
import { useThemeStore } from '@/stores';
import {
  getDataPalette,
  hexToRgba,
  readThemeToken,
  type DataPalette,
} from '@/utils/dataPalette';
import {
  formatCompactNumber,
  formatDurationMs,
  UNAVAILABLE_COST_DISPLAY,
} from '@/utils/usage';
import { formatUsageUsd } from '../model/cubePivot';
import { weekdayLabelKeys } from '../model/displayHelpers';
import {
  getRhythmMetricValue,
  type RhythmCellStatus,
  type RhythmDateGridResult,
  type RhythmExtendedMetricKey,
  type RhythmWeekdayHourCell,
} from '../model/rhythmModel';
import type { UsageHeatmapScaleMode } from '../model/types';
import {
  escapeHtml,
  getTooltipOption,
  tooltipHtml,
  tooltipRowHtml,
  useUsageChartTheme,
} from './chartTheme';
import styles from '../UsageAnalyticsPage.module.scss';

type HeatmapOption = ComposeOption<
  HeatmapSeriesOption | GridComponentOption | TooltipComponentOption | VisualMapComponentOption
>;

export interface RhythmDateGridChartProps {
  grid: RhythmDateGridResult;
  metric: RhythmExtendedMetricKey;
  pricingUnavailable: boolean;
  selectedBucketMs: number | null;
  onSelectBucketMs: (bucketMs: number | null) => void;
}

const appendHexAlpha = (hex: string, alphaHex: string): string =>
  hex.startsWith('#') && hex.length === 7 ? `${hex}${alphaHex}` : hex;

function getHeatmapInteractionStyles(
  metric: RhythmExtendedMetricKey,
  resolvedTheme: 'light' | 'dark',
  palette: DataPalette
) {
  const isFailure = metric === 'failureRate' || metric === 'failureCount';
  const isDark = resolvedTheme === 'dark';
  const hoverBorder = isFailure ? palette.red : palette.blue;
  const selectedBorder = isFailure
    ? palette.red
    : isDark
      ? readThemeToken('--primary-solid-hover', palette.blue, resolvedTheme)
      : readThemeToken('--primary-solid-active', palette.blue, resolvedTheme);
  const glowBase = isFailure ? palette.red : palette.blue;

  return {
    selectedItemStyle: {
      borderColor: selectedBorder,
      borderWidth: 2,
      borderRadius: 6,
      shadowBlur: isDark ? 10 : 7,
      shadowColor: hexToRgba(glowBase, isDark ? 0.52 : 0.36),
      shadowOffsetX: 0,
      shadowOffsetY: 0,
    },
    emphasisItemStyle: {
      borderColor: hoverBorder,
      borderWidth: 1.5,
      borderRadius: 5,
      shadowBlur: isDark ? 8 : 6,
      shadowColor: hexToRgba(hoverBorder, isDark ? 0.42 : 0.28),
      shadowOffsetX: 0,
      shadowOffsetY: 0,
    },
  };
}

function formatRhythmMetricValue(
  metric: RhythmExtendedMetricKey,
  value: number | null,
  pricingUnavailable: boolean
): string {
  if (value === null || !Number.isFinite(value)) return UNAVAILABLE_COST_DISPLAY;
  if (metric === 'estimatedCost' || metric === 'costPerCall') {
    return pricingUnavailable ? UNAVAILABLE_COST_DISPLAY : formatUsageUsd(value);
  }
  if (metric === 'failureRate' || metric === 'cacheHitRate') {
    return `${(value * 100).toFixed(1)}%`;
  }
  if (metric === 'avgTtftMs') {
    return formatDurationMs(value);
  }
  if (metric === 'avgTps') {
    return `${value.toFixed(1)} tok/s`;
  }
  return formatCompactNumber(value);
}

export function RhythmDateGridChart({
  grid,
  metric,
  pricingUnavailable,
  selectedBucketMs,
  onSelectBucketMs,
}: RhythmDateGridChartProps) {
  const { t } = useTranslation();
  const resolvedTheme = useThemeStore((state) => state.resolvedTheme);
  const chartTheme = useUsageChartTheme();
  const palette = useMemo(() => getDataPalette(resolvedTheme), [resolvedTheme]);

  const weekdays = useMemo(() => weekdayLabelKeys.map((k) => t(k)), [t]);

  const cellList = useMemo(
    () => (grid.mode === 'dailyCalendar' ? grid.dailyCells : grid.cells),
    [grid.cells, grid.dailyCells, grid.mode]
  );

  const statusLabelOf = useMemo(
    () => (status: RhythmCellStatus) => {
      if (status === 'all_failed') return t('usage_analytics.rhythm_state_all_failed');
      if (status === 'future') return t('usage_analytics.rhythm_state_future');
      if (status === 'before_storage') return t('usage_analytics.heatmap_before_first_stored');
      if (status === 'idle') return t('usage_analytics.heatmap_zero_traffic');
      return t('usage_analytics.rhythm_state_active');
    },
    [t]
  );

  const maxVal = useMemo(() => {
    let max = 0;
    for (const c of cellList) {
      const v = getRhythmMetricValue(c, metric);
      if (v !== null && Number.isFinite(v) && v > max) max = v;
    }
    return max > 0 ? max : 1;
  }, [cellList, metric]);

  const isDaily = grid.mode === 'dailyCalendar';
  const chartHeight = isDaily
    ? 196
    : Math.min(440, Math.max(176, grid.dates.length * 42 + 84));

  const option = useMemo<HeatmapOption>(() => {
    const xCategories = isDaily
      ? Array.from({ length: grid.weekCount }, (_, idx) =>
          t('usage_analytics.rhythm_week_axis_label', { week: idx + 1 })
        )
      : grid.hours;
    const yCategories = isDaily ? weekdays : grid.dateLabels;
    const { selectedItemStyle, emphasisItemStyle } = getHeatmapInteractionStyles(
      metric,
      resolvedTheme,
      palette
    );

    const rawData = cellList.map((cell, idx) => {
      const val = getRhythmMetricValue(cell, metric);
      const xIdx = isDaily
        ? (cell as (typeof grid.dailyCells)[number]).weekIndex
        : (cell as (typeof grid.cells)[number]).hourIndex;
      const yIdx = isDaily
        ? (cell as (typeof grid.dailyCells)[number]).weekday
        : (cell as (typeof grid.cells)[number]).dateIndex;
      const isSelected = selectedBucketMs === cell.bucketMs;
      const base = [xIdx, yIdx, val ?? 0, idx];

      if (isSelected) {
        return {
          selected: true,
          datum: {
            value: base,
            itemStyle: selectedItemStyle,
          },
        };
      }
      if (cell.status === 'all_failed') {
        return {
          selected: false,
          datum: {
            value: base,
            itemStyle: {
              color: appendHexAlpha(palette.red, 'C8'),
              borderColor: palette.red,
              borderWidth: 1.5,
            },
          },
        };
      }
      if (cell.status === 'future' || cell.status === 'before_storage') {
        return {
          selected: false,
          datum: {
            value: base,
            itemStyle: {
              color: 'transparent',
              borderColor: chartTheme.surface.heatmapCellBorder,
              borderType: 'dashed' as const,
              opacity: 0.45,
            },
          },
        };
      }
      if (cell.status === 'idle' || val === null) {
        return {
          selected: false,
          datum: {
            value: base,
            itemStyle: {
              color: chartTheme.surface.barBackground,
              borderColor: chartTheme.surface.heatmapCellBorder,
              opacity: 0.72,
            },
          },
        };
      }
      return { selected: false, datum: base };
    });
    // Paint the selected cell last so neighboring cell borders never clip its focus ring.
    const data = [
      ...rawData.filter((entry) => !entry.selected).map((entry) => entry.datum),
      ...rawData.filter((entry) => entry.selected).map((entry) => entry.datum),
    ];

    const ramp =
      metric === 'failureRate' || metric === 'failureCount'
        ? [chartTheme.surface.barBackground, palette.amber, palette.red]
        : chartTheme.heatmapColors;

    return {
      animationDuration: 0,
      backgroundColor: 'transparent',
      grid: {
        top: 14,
        left: 8,
        right: 12,
        bottom: 48,
        containLabel: true,
      },
      tooltip: {
        appendToBody: true,
        ...getTooltipOption(chartTheme),
        confine: true,
        formatter: (params: unknown) => {
          const raw = params as { value?: number[] } | null;
          const idx = typeof raw?.value?.[3] === 'number' ? raw.value[3] : -1;
          const item = idx >= 0 ? cellList[idx] : undefined;
          if (!item) return '';
          const title =
            'hourLabel' in item ? `${item.dateKey} ${item.hourLabel}` : item.dateKey;
          const rows = [
            tooltipRowHtml(
              chartTheme,
              escapeHtml(t('usage_analytics.heatmap_cell_status_label')),
              escapeHtml(statusLabelOf(item.status))
            ),
            tooltipRowHtml(
              chartTheme,
              escapeHtml(t(`usage_analytics.rhythm_metric_${metric}`)),
              escapeHtml(
                formatRhythmMetricValue(metric, getRhythmMetricValue(item, metric), pricingUnavailable)
              )
            ),
            tooltipRowHtml(
              chartTheme,
              escapeHtml(t('usage_analytics.metric_request_count')),
              escapeHtml(formatCompactNumber(item.calls))
            ),
            tooltipRowHtml(
              chartTheme,
              escapeHtml(t('usage_analytics.metric_total_tokens')),
              escapeHtml(formatCompactNumber(item.totalTokens))
            ),
            tooltipRowHtml(
              chartTheme,
              escapeHtml(t('usage_analytics.metric_estimated_cost')),
              escapeHtml(
                pricingUnavailable || item.costUsd === null
                  ? UNAVAILABLE_COST_DISPLAY
                  : formatUsageUsd(item.costUsd)
              )
            ),
            tooltipRowHtml(
              chartTheme,
              escapeHtml(t('usage_analytics.failure_rate')),
              escapeHtml(
                item.calls > 0
                  ? `${(item.failureRate * 100).toFixed(1)}%`
                  : UNAVAILABLE_COST_DISPLAY
              )
            ),
            ...(metric !== 'activeSessions' && typeof item.activeSessions === 'number'
              ? [
                  tooltipRowHtml(
                    chartTheme,
                    escapeHtml(t('usage_analytics.rhythm_metric_activeSessions')),
                    escapeHtml(formatCompactNumber(item.activeSessions))
                  ),
                ]
              : []),
          ].join('');
          return tooltipHtml(chartTheme, rows, escapeHtml(title));
        },
      },
      visualMap: {
        type: 'continuous',
        min: 0,
        max: maxVal,
        dimension: 2,
        orient: 'horizontal',
        left: 'center',
        bottom: 2,
        itemWidth: 10,
        itemHeight: 112,
        inRange: { color: ramp },
        text: [
          formatRhythmMetricValue(metric, maxVal, pricingUnavailable),
          formatRhythmMetricValue(metric, 0, pricingUnavailable),
        ],
        textStyle: { color: chartTheme.surface.axisLabel, fontSize: 11 },
      },
      xAxis: {
        type: 'category',
        data: xCategories,
        axisLine: { show: false },
        axisTick: { show: false },
        axisLabel: { color: chartTheme.surface.axisLabel, fontSize: 10 },
        splitArea: { show: false },
      },
      yAxis: {
        type: 'category',
        inverse: isDaily,
        data: yCategories,
        axisLine: { show: false },
        axisTick: { show: false },
        axisLabel: { color: chartTheme.surface.axisLabel, fontSize: 11, fontWeight: 500 },
        splitArea: { show: false },
      },
      series: [
        {
          type: 'heatmap',
          data,
          itemStyle: {
            borderColor: chartTheme.surface.heatmapCellBorder,
            borderWidth: 2,
            borderRadius: 5,
          },
          emphasis: {
            itemStyle: emphasisItemStyle,
          },
        },
      ],
    };
  }, [
    cellList,
    chartTheme,
    grid,
    isDaily,
    maxVal,
    metric,
    palette,
    pricingUnavailable,
    resolvedTheme,
    selectedBucketMs,
    statusLabelOf,
    t,
    weekdays,
  ]);

  if (cellList.length === 0) {
    return (
      <EmptyState
        variant="canvas"
        title={t('usage_analytics.empty_title')}
        description={t('usage_analytics.empty_description')}
      />
    );
  }

  return (
    <div className={styles.heatmapChartFrame} data-testid="rhythm-date-grid-chart">
      {grid.granularityCoarsened ? (
        <p className={styles.rhythmGranularityNote} data-testid="rhythm-coarsened-note">
          {t('usage_analytics.rhythm_daily_calendar_note')}
        </p>
      ) : null}
      {!grid.granularityCoarsened && grid.truncatedDaysCount > 0 ? (
        <p className={styles.rhythmGranularityNote} data-testid="rhythm-truncated-note">
          {t('usage_analytics.rhythm_date_grid_truncated_note', {
            shown: grid.dates.length,
            omitted: grid.truncatedDaysCount,
          })}
        </p>
      ) : null}
      <EChartsView
        option={option}
        className={styles.echartsCanvas}
        style={{ height: chartHeight }}
        ariaLabel={
          isDaily
            ? t('usage_analytics.rhythm_view_dailyCalendar')
            : t('usage_analytics.rhythm_view_dateHour')
        }
        onClick={(event) => {
          const val = (event as { value?: number[] } | null)?.value;
          const idx = typeof val?.[3] === 'number' ? val[3] : -1;
          const clicked = idx >= 0 ? cellList[idx] : undefined;
          if (!clicked) return;
          onSelectBucketMs(selectedBucketMs === clicked.bucketMs ? null : clicked.bucketMs);
        }}
      />
    </div>
  );
}

export interface RhythmWeekdayExtendedChartProps {
  cells: ReadonlyArray<RhythmWeekdayHourCell>;
  metric: RhythmExtendedMetricKey;
  scaleMode?: UsageHeatmapScaleMode;
  pricingUnavailable: boolean;
  selectedCell: { weekday: number; hour: number } | null;
  onSelect: (cell: { weekday: number; hour: number } | null) => void;
}

export function RhythmWeekdayExtendedChart({
  cells,
  metric,
  scaleMode = 'absolute',
  pricingUnavailable,
  selectedCell,
  onSelect,
}: RhythmWeekdayExtendedChartProps) {
  const { t } = useTranslation();
  const resolvedTheme = useThemeStore((state) => state.resolvedTheme);
  const chartTheme = useUsageChartTheme();
  const palette = useMemo(() => getDataPalette(resolvedTheme), [resolvedTheme]);
  const weekdays = useMemo(() => weekdayLabelKeys.map((k) => t(k)), [t]);
  const hours = useMemo(
    () => Array.from({ length: 24 }, (_, h) => `${String(h).padStart(2, '0')}:00`),
    []
  );

  const statusLabelOf = useMemo(
    () => (status: RhythmCellStatus) => {
      if (status === 'all_failed') return t('usage_analytics.rhythm_state_all_failed');
      if (status === 'future') return t('usage_analytics.rhythm_state_future');
      if (status === 'before_storage') return t('usage_analytics.heatmap_before_first_stored');
      if (status === 'idle') return t('usage_analytics.heatmap_zero_traffic');
      return t('usage_analytics.rhythm_state_active');
    },
    [t]
  );

  const { visualValues, maxVisualVal } = useMemo(() => {
    const rawVals = cells.map((c) => {
      const v = getRhythmMetricValue(c, metric);
      return v !== null && Number.isFinite(v) && v >= 0 ? v : null;
    });
    if (scaleMode === 'absolute') {
      let max = 0;
      for (const v of rawVals) {
        if (v !== null && v > max) max = v;
      }
      return { visualValues: rawVals, maxVisualVal: max > 0 ? max : 1 };
    }
    const groupMax = new Map<string, number>();
    cells.forEach((c, idx) => {
      const v = rawVals[idx];
      if (v === null) return;
      const key = scaleMode === 'byWeekday' ? `w-${c.weekday}` : `h-${c.hour}`;
      groupMax.set(key, Math.max(groupMax.get(key) ?? 0, v));
    });
    const normalized = cells.map((c, idx) => {
      const v = rawVals[idx];
      if (v === null) return null;
      const key = scaleMode === 'byWeekday' ? `w-${c.weekday}` : `h-${c.hour}`;
      const denom = groupMax.get(key) ?? 0;
      if (denom <= 0) return 0;
      return Math.max(0, Math.min(1, v / denom));
    });
    return { visualValues: normalized, maxVisualVal: 1 };
  }, [cells, metric, scaleMode]);

  const option = useMemo<HeatmapOption>(() => {
    const { selectedItemStyle, emphasisItemStyle } = getHeatmapInteractionStyles(
      metric,
      resolvedTheme,
      palette
    );
    const rawData = cells.map((c, idx) => {
      const visualVal = visualValues[idx];
      const isSelected = selectedCell?.weekday === c.weekday && selectedCell?.hour === c.hour;
      const base = [c.hour, c.weekday, visualVal ?? 0, idx];
      if (isSelected) {
        return {
          selected: true,
          datum: {
            value: base,
            itemStyle: {
              ...selectedItemStyle,
              ...(c.calls === 0 ? { color: chartTheme.surface.barBackground } : {}),
              ...(c.status === 'before_storage' || c.status === 'future'
                ? { borderType: 'dashed' as const }
                : {}),
            },
          },
        };
      }
      if (c.status === 'future' || c.status === 'before_storage') {
        return {
          selected: false,
          datum: {
            value: base,
            itemStyle: {
              color: 'transparent',
              borderColor: chartTheme.surface.heatmapCellBorder,
              borderType: 'dashed' as const,
              opacity: 0.45,
            },
          },
        };
      }
      if (c.status === 'idle' || visualVal === null) {
        return {
          selected: false,
          datum: {
            value: base,
            itemStyle: {
              color: chartTheme.surface.barBackground,
              borderColor: chartTheme.surface.heatmapCellBorder,
              opacity: 0.72,
            },
          },
        };
      }
      if (c.status === 'all_failed') {
        return {
          selected: false,
          datum: {
            value: base,
            itemStyle: {
              color: appendHexAlpha(palette.red, 'C8'),
              borderColor: palette.red,
              borderWidth: 1.5,
            },
          },
        };
      }
      return { selected: false, datum: base };
    });
    // Paint the selected cell last so neighboring cell borders never clip its focus ring.
    const data = [
      ...rawData.filter((entry) => !entry.selected).map((entry) => entry.datum),
      ...rawData.filter((entry) => entry.selected).map((entry) => entry.datum),
    ];

    const ramp =
      metric === 'failureRate' || metric === 'failureCount'
        ? [chartTheme.surface.barBackground, palette.amber, palette.red]
        : chartTheme.heatmapColors;

    const maxLegendText =
      scaleMode === 'absolute'
        ? formatRhythmMetricValue(metric, maxVisualVal, pricingUnavailable)
        : '100%';
    const minLegendText =
      scaleMode === 'absolute'
        ? formatRhythmMetricValue(metric, 0, pricingUnavailable)
        : '0%';

    return {
      animationDuration: 0,
      backgroundColor: 'transparent',
      grid: { bottom: 48, containLabel: true, left: 8, right: 12, top: 14 },
      tooltip: {
        appendToBody: true,
        ...getTooltipOption(chartTheme),
        confine: true,
        formatter: (params: unknown) => {
          const raw = params as { value?: number[] } | null;
          const idx = typeof raw?.value?.[3] === 'number' ? raw.value[3] : -1;
          const c = idx >= 0 ? cells[idx] : undefined;
          if (!c) return '';
          const title = `${weekdays[c.weekday] ?? ''} ${hours[c.hour] ?? ''}`;
          const normVal = visualValues[idx];
          const rows = [
            tooltipRowHtml(
              chartTheme,
              escapeHtml(t('usage_analytics.heatmap_cell_status_label')),
              escapeHtml(statusLabelOf(c.status))
            ),
            tooltipRowHtml(
              chartTheme,
              escapeHtml(t(`usage_analytics.rhythm_metric_${metric}`)),
              escapeHtml(
                formatRhythmMetricValue(metric, getRhythmMetricValue(c, metric), pricingUnavailable)
              )
            ),
            ...(scaleMode !== 'absolute' && normVal !== null && Number.isFinite(normVal)
              ? [
                  tooltipRowHtml(
                    chartTheme,
                    escapeHtml(t('usage_analytics.heatmap_color_value')),
                    escapeHtml(`${Math.round(normVal * 100)}%`)
                  ),
                ]
              : []),
            tooltipRowHtml(
              chartTheme,
              escapeHtml(t('usage_analytics.metric_request_count')),
              escapeHtml(formatCompactNumber(c.calls))
            ),
            tooltipRowHtml(
              chartTheme,
              escapeHtml(t('usage_analytics.metric_total_tokens')),
              escapeHtml(formatCompactNumber(c.totalTokens))
            ),
            tooltipRowHtml(
              chartTheme,
              escapeHtml(t('usage_analytics.metric_estimated_cost')),
              escapeHtml(
                pricingUnavailable || c.costUsd === null
                  ? UNAVAILABLE_COST_DISPLAY
                  : formatUsageUsd(c.costUsd)
              )
            ),
            tooltipRowHtml(
              chartTheme,
              escapeHtml(t('usage_analytics.failure_rate')),
              escapeHtml(
                c.calls > 0 ? `${(c.failureRate * 100).toFixed(1)}%` : UNAVAILABLE_COST_DISPLAY
              )
            ),
            ...(metric !== 'activeSessions' && typeof c.activeSessions === 'number'
              ? [
                  tooltipRowHtml(
                    chartTheme,
                    escapeHtml(t('usage_analytics.rhythm_metric_activeSessions')),
                    escapeHtml(formatCompactNumber(c.activeSessions))
                  ),
                ]
              : []),
          ].join('');
          return tooltipHtml(chartTheme, rows, escapeHtml(title));
        },
      },
      visualMap: {
        type: 'continuous',
        bottom: 2,
        dimension: 2,
        inRange: { color: ramp },
        itemHeight: 112,
        itemWidth: 10,
        left: 'center',
        max: maxVisualVal,
        min: 0,
        orient: 'horizontal',
        text: [maxLegendText, minLegendText],
        textStyle: { color: chartTheme.surface.axisLabel, fontSize: 11 },
      },
      xAxis: {
        type: 'category',
        data: hours,
        axisLine: { show: false },
        axisTick: { show: false },
        axisLabel: { color: chartTheme.surface.axisLabel, fontSize: 10 },
        splitArea: { show: false },
      },
      yAxis: {
        type: 'category',
        inverse: true,
        data: weekdays,
        axisLine: { show: false },
        axisTick: { show: false },
        axisLabel: { color: chartTheme.surface.axisLabel, fontSize: 11, fontWeight: 500 },
        splitArea: { show: false },
      },
      series: [
        {
          type: 'heatmap',
          data,
          itemStyle: {
            borderColor: chartTheme.surface.heatmapCellBorder,
            borderWidth: 2,
            borderRadius: 5,
          },
          emphasis: {
            itemStyle: emphasisItemStyle,
          },
        },
      ],
    };
  }, [
    cells,
    chartTheme,
    hours,
    maxVisualVal,
    metric,
    palette,
    pricingUnavailable,
    resolvedTheme,
    scaleMode,
    selectedCell,
    statusLabelOf,
    t,
    visualValues,
    weekdays,
  ]);

  const cellMap = useMemo(() => {
    const map = new Map<string, RhythmWeekdayHourCell>();
    for (const c of cells) map.set(`${c.weekday}-${c.hour}`, c);
    return map;
  }, [cells]);

  if (cells.length === 0) {
    return (
      <EmptyState
        variant="canvas"
        title={t('usage_analytics.empty_title')}
        description={t('usage_analytics.empty_description')}
      />
    );
  }

  const handleKeyDown = (event: KeyboardEvent<HTMLDivElement>) => {
    if (event.key === 'Escape') {
      if (selectedCell) {
        event.preventDefault();
        onSelect(null);
      }
      return;
    }
    if (
      event.key !== 'ArrowRight' &&
      event.key !== 'ArrowLeft' &&
      event.key !== 'ArrowDown' &&
      event.key !== 'ArrowUp' &&
      event.key !== 'Home' &&
      event.key !== 'End' &&
      event.key !== 'Enter' &&
      event.key !== ' '
    ) {
      return;
    }
    event.preventDefault();
    if (!selectedCell) {
      const first = cells.find((c) => c.calls > 0) ?? cells[0];
      if (first) onSelect({ weekday: first.weekday, hour: first.hour });
      return;
    }
    let nextWeekday = selectedCell.weekday;
    let nextHour = selectedCell.hour;
    if (event.key === 'ArrowRight') nextHour = (nextHour + 1) % 24;
    else if (event.key === 'ArrowLeft') nextHour = (nextHour + 23) % 24;
    else if (event.key === 'ArrowDown') nextWeekday = (nextWeekday + 1) % 7;
    else if (event.key === 'ArrowUp') nextWeekday = (nextWeekday + 6) % 7;
    else if (event.key === 'Home') nextHour = 0;
    else if (event.key === 'End') nextHour = 23;
    else if (event.key === 'Enter' || event.key === ' ') {
      onSelect({ weekday: selectedCell.weekday, hour: selectedCell.hour });
      return;
    }
    const direct = cellMap.get(`${nextWeekday}-${nextHour}`);
    if (direct) {
      onSelect({ weekday: direct.weekday, hour: direct.hour });
      return;
    }
    const ordered = cells;
    const curIdx = ordered.findIndex(
      (c) => c.weekday === selectedCell.weekday && c.hour === selectedCell.hour
    );
    if (curIdx >= 0 && ordered.length > 0) {
      const delta = event.key === 'ArrowLeft' || event.key === 'ArrowUp' ? -1 : 1;
      const target = ordered[(curIdx + delta + ordered.length) % ordered.length];
      if (target) onSelect({ weekday: target.weekday, hour: target.hour });
    }
  };

  const selectedCellObj = selectedCell
    ? cellMap.get(`${selectedCell.weekday}-${selectedCell.hour}`) ?? null
    : null;
  const selectedSlotAnnouncement = selectedCellObj
    ? `${weekdays[selectedCellObj.weekday] ?? ''} ${hours[selectedCellObj.hour] ?? ''}: ${formatRhythmMetricValue(
        metric,
        getRhythmMetricValue(selectedCellObj, metric),
        pricingUnavailable
      )}`
    : '';

  return (
    <div
      className={styles.heatmapChartFrame}
      data-testid="rhythm-weekday-extended-chart"
      role="region"
      tabIndex={0}
      aria-label={
        selectedSlotAnnouncement
          ? `${t('usage_analytics.heatmap_title')} — ${selectedSlotAnnouncement}`
          : t('usage_analytics.heatmap_title')
      }
      onKeyDown={handleKeyDown}
    >
      <span
        className={styles.srOnly}
        role="status"
        aria-live="polite"
        data-testid="rhythm-weekday-selection-live"
      >
        {selectedSlotAnnouncement}
      </span>
      <EChartsView
        option={option}
        className={styles.echartsCanvas}
        style={{ height: 344 }}
        ariaLabel={t('usage_analytics.heatmap_title')}
        onClick={(event) => {
          const val = (event as { value?: number[] } | null)?.value;
          const idx = typeof val?.[3] === 'number' ? val[3] : -1;
          const c = idx >= 0 ? cells[idx] : undefined;
          if (!c) return;
          onSelect({ weekday: c.weekday, hour: c.hour });
        }}
      />
    </div>
  );
}
