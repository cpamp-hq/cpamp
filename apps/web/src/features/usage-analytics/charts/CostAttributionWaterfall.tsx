import { useCallback, useMemo } from 'react';
import { useTranslation } from 'react-i18next';
import type { ComposeOption, ECElementEvent } from 'echarts/core';
import type { BarSeriesOption } from 'echarts/charts';
import type {
  GridComponentOption,
  MarkLineComponentOption,
  TooltipComponentOption,
} from 'echarts/components';
import { EChartsView } from '@/components/charts/EChartsView';
import { EmptyState } from '@/components/ui/EmptyState';
import { SegmentedTabs, type SegmentedTabItem } from '@/components/ui/SegmentedTabs';
import { useThemeStore } from '@/stores';
import { getDataPalette, hexToRgba } from '@/utils/dataPalette';
import { UNAVAILABLE_COST_DISPLAY } from '@/utils/usage';
import {
  formatCostAttributionSignedCount,
  formatCostAttributionSignedPct,
  formatCostAttributionSignedUsd,
  formatCostAttributionUsd,
  normalizeCostAttributionKey,
  type CostAttributionDimension,
  type CostAttributionItem,
  type CostAttributionResult,
  type CostAttributionStatus,
} from '../model/costAttribution';
import type { CubeEntityRow } from '../model/cubePivot';
import type { EntityDrawerTarget } from '../components/EntityDetailDrawer';
import {
  escapeHtml,
  getTooltipOption,
  tooltipHtml,
  tooltipRowHtml,
  useUsageChartTheme,
} from './chartTheme';
import styles from '../UsageAnalyticsPage.module.scss';

type WaterfallOption = ComposeOption<
  BarSeriesOption | GridComponentOption | TooltipComponentOption | MarkLineComponentOption
>;

export interface CostAttributionWaterfallProps {
  attribution: CostAttributionResult;
  dimension: CostAttributionDimension;
  onDimensionChange: (dimension: CostAttributionDimension) => void;
  currentEntityRows?: ReadonlyArray<CubeEntityRow>;
  onInspectEntity?: (target: EntityDrawerTarget) => void;
  onSelectEntityKey?: (dimension: CostAttributionDimension, key: string) => void;
  testId?: string;
}

type WaterfallBarKind = 'previous_total' | 'current_total' | 'delta' | 'other';

interface WaterfallBarEntry {
  kind: WaterfallBarKind;
  label: string;
  axisLabel: string;
  color: string;
  posBase: number;
  posValue: number;
  negBase: number;
  negValue: number;
  isSplitAcrossZero: boolean;
  displayValue: string;
  direction: 'up' | 'down' | 'neutral';
  clickable: boolean;
  item?: CostAttributionItem;
  matchedEntity?: CubeEntityRow;
  totalValue?: number;
}

const ZERO_EPSILON = 1e-9;

const truncateAxisLabel = (text: string, maxChars = 14): string => {
  const chars = Array.from(text);
  if (chars.length <= maxChars) return text;
  return `${chars.slice(0, Math.max(1, maxChars - 1)).join('')}…`;
};

const computeStackedRange = (start: number, end: number) => {
  if (start >= 0 && end >= 0) {
    return {
      posBase: Math.min(start, end),
      posValue: Math.abs(end - start),
      negBase: 0,
      negValue: 0,
      isSplitAcrossZero: false,
    };
  }
  if (start <= 0 && end <= 0) {
    return {
      posBase: 0,
      posValue: 0,
      negBase: Math.max(start, end),
      negValue: -Math.abs(end - start),
      isSplitAcrossZero: false,
    };
  }
  if (start > 0 && end < 0) {
    return {
      posBase: 0,
      posValue: start,
      negBase: 0,
      negValue: end,
      isSplitAcrossZero: true,
    };
  }
  return {
    posBase: 0,
    posValue: end,
    negBase: 0,
    negValue: start,
    isSplitAcrossZero: true,
  };
};

const DIMENSION_ORDER: CostAttributionDimension[] = [
  'models',
  'providers',
  'apiKeys',
  'credentials',
];

const DIMENSION_LABEL_KEYS: Record<CostAttributionDimension, string> = {
  models: 'usage_analytics.dimension_model',
  providers: 'usage_analytics.dimension_provider',
  apiKeys: 'usage_analytics.dimension_apiKey',
  credentials: 'usage_analytics.dimension_credential',
};

const STATUS_LABEL_KEYS: Record<CostAttributionStatus, string> = {
  new: 'usage_analytics.cost_attribution_status_new',
  exited: 'usage_analytics.cost_attribution_status_exited',
  increase: 'usage_analytics.cost_attribution_status_increase',
  decrease: 'usage_analytics.cost_attribution_status_decrease',
};

export function CostAttributionWaterfall({
  attribution,
  dimension,
  onDimensionChange,
  currentEntityRows,
  onInspectEntity,
  onSelectEntityKey,
  testId = 'cost-attribution-waterfall-panel',
}: CostAttributionWaterfallProps) {
  const { t } = useTranslation();
  const resolvedTheme = useThemeStore((state) => state.resolvedTheme);
  const palette = getDataPalette(resolvedTheme);
  const chartTheme = useUsageChartTheme();

  const dimensionItems = useMemo<ReadonlyArray<SegmentedTabItem<CostAttributionDimension>>>(
    () =>
      DIMENSION_ORDER.map((id) => ({
        id,
        label: t(DIMENSION_LABEL_KEYS[id]),
      })),
    [t]
  );

  const entityRowByKey = useMemo(() => {
    const map = new Map<string, CubeEntityRow>();
    if (!currentEntityRows) return map;
    for (const row of currentEntityRows) {
      const normalized = normalizeCostAttributionKey(dimension, row.rawKey);
      if (!map.has(normalized)) {
        map.set(normalized, row);
      }
    }
    return map;
  }, [currentEntityRows, dimension]);

  const formatItemLabel = useCallback(
    (item: CostAttributionItem): string => {
      if (item.isOther) {
        if (item.hasIncompletePricing) {
          return t('usage_analytics.cost_attribution_other_partial');
        }
        return item.otherCount && item.otherCount > 0
          ? t('usage_analytics.cost_attribution_other_count', { count: item.otherCount })
          : t('usage_analytics.cost_attribution_others');
      }
      if (!item.key && (!item.label || item.label === 'Unknown')) {
        return t('usage_analytics.cost_attribution_unknown_entity');
      }
      return item.label;
    },
    [t]
  );

  const summaryText = useMemo(() => {
    if (attribution.unavailableReason) return null;
    if (
      Math.abs(attribution.netDeltaCost) < ZERO_EPSILON &&
      attribution.items.length === 0 &&
      !attribution.other
    ) {
      return t('usage_analytics.cost_attribution_summary_flat');
    }
    const delta = formatCostAttributionSignedUsd(attribution.netDeltaCost);
    const hasPct = attribution.netDeltaPct !== null;
    const pct = hasPct ? formatCostAttributionSignedPct(attribution.netDeltaPct) : '';
    const driverItem = attribution.topDriver;
    if (driverItem) {
      const driver = formatItemLabel(driverItem);
      const driverDelta = formatCostAttributionSignedUsd(driverItem.deltaCost);
      return hasPct
        ? t('usage_analytics.cost_attribution_summary', { delta, pct, driver, driverDelta })
        : t('usage_analytics.cost_attribution_summary_no_pct', { delta, driver, driverDelta });
    }
    if (hasPct) {
      return t('usage_analytics.cost_attribution_summary_no_driver', { delta, pct });
    }
    if (Math.abs(attribution.netDeltaCost) >= ZERO_EPSILON) {
      return t('usage_analytics.cost_attribution_summary_no_driver_no_pct', { delta });
    }
    return t('usage_analytics.cost_attribution_summary_flat');
  }, [attribution, formatItemLabel, t]);

  const { bars, hasNegativeValues } = useMemo(() => {
    const entries: WaterfallBarEntry[] = [];
    if (attribution.unavailableReason) {
      return { bars: entries, hasNegativeValues: false };
    }

    const prevColor = hexToRgba(palette.slate, 0.72);
    const currColor = palette.blue;
    const increaseColor = palette.amber;
    const decreaseColor = palette.green;
    const otherColor = palette.slateMuted;

    const prevRange = computeStackedRange(0, attribution.previousTotalCost);
    const prevLabel = t('usage_analytics.cost_attribution_previous_total');
    entries.push({
      kind: 'previous_total',
      label: prevLabel,
      axisLabel: prevLabel,
      color: prevColor,
      ...prevRange,
      displayValue: formatCostAttributionUsd(attribution.previousTotalCost),
      direction: attribution.previousTotalCost < 0 ? 'down' : 'up',
      clickable: false,
      totalValue: attribution.previousTotalCost,
    });

    let running = attribution.previousTotalCost;
    const middleItems: CostAttributionItem[] = attribution.other
      ? [...attribution.items, attribution.other]
      : [...attribution.items];

    for (const item of middleItems) {
      const start = running;
      const end = running + item.deltaCost;
      running = end;
      const range = computeStackedRange(start, end);
      const label = formatItemLabel(item);
      const matchedEntity = item.isOther
        ? undefined
        : entityRowByKey.get(normalizeCostAttributionKey(dimension, item.key));
      const clickable = Boolean(
        !item.isOther &&
          ((matchedEntity && onInspectEntity) || onSelectEntityKey)
      );
      const barColor = item.isOther
        ? otherColor
        : item.deltaCost >= 0
          ? increaseColor
          : decreaseColor;
      entries.push({
        kind: item.isOther ? 'other' : 'delta',
        label,
        axisLabel: truncateAxisLabel(label),
        color: barColor,
        ...range,
        displayValue: formatCostAttributionSignedUsd(item.deltaCost),
        direction: item.deltaCost >= 0 ? 'up' : 'down',
        clickable,
        item,
        matchedEntity,
      });
    }

    const currRange = computeStackedRange(0, attribution.currentTotalCost);
    const currLabel = t('usage_analytics.cost_attribution_current_total');
    entries.push({
      kind: 'current_total',
      label: currLabel,
      axisLabel: currLabel,
      color: currColor,
      ...currRange,
      displayValue: formatCostAttributionUsd(attribution.currentTotalCost),
      direction: attribution.currentTotalCost < 0 ? 'down' : 'up',
      clickable: false,
      totalValue: attribution.currentTotalCost,
    });

    const anyNegative = entries.some(
      (entry) => entry.negBase < 0 || entry.negValue < 0 || entry.isSplitAcrossZero
    );

    return { bars: entries, hasNegativeValues: anyNegative };
  }, [
    attribution,
    dimension,
    entityRowByKey,
    formatItemLabel,
    onInspectEntity,
    onSelectEntityKey,
    palette.amber,
    palette.blue,
    palette.green,
    palette.slate,
    palette.slateMuted,
    t,
  ]);

  const isEmpty =
    !attribution.unavailableReason &&
    Math.abs(attribution.previousTotalCost) < ZERO_EPSILON &&
    Math.abs(attribution.currentTotalCost) < ZERO_EPSILON &&
    attribution.items.length === 0 &&
    !attribution.other;

  const option = useMemo<WaterfallOption>(() => {
    const posBaseData = bars.map((bar) => bar.posBase);
    const posBarData = bars.map((bar) => {
      const showLabel =
        bar.posValue > 0 &&
        (!bar.isSplitAcrossZero || bar.direction === 'up');
      const isTotal = bar.kind === 'previous_total' || bar.kind === 'current_total';
      const borderRadius = bar.isSplitAcrossZero
        ? [4, 4, 0, 0]
        : isTotal
          ? [4, 4, 0, 0]
          : 4;
      return {
        value: bar.posValue,
        cursor: bar.clickable ? 'pointer' : 'default',
        itemStyle: {
          color: bar.color,
          borderRadius,
        },
        label: {
          show: showLabel || (bar.posValue === 0 && bar.negValue === 0 && isTotal),
          position: 'top' as const,
          formatter: () => bar.displayValue,
          color: chartTheme.surface.axisLabel,
          fontSize: 11,
          fontWeight: 600,
        },
      };
    });

    const series: BarSeriesOption[] = [
      {
        name: 'waterfall-base-pos',
        type: 'bar',
        stack: 'waterfall',
        silent: true,
        tooltip: { show: false },
        emphasis: { disabled: true },
        itemStyle: {
          color: 'transparent',
          borderColor: 'transparent',
        },
        data: posBaseData,
      },
      {
        name: 'waterfall-pos',
        type: 'bar',
        stack: 'waterfall',
        barMaxWidth: 44,
        data: posBarData,
        emphasis: {
          focus: 'self',
        },
        ...(hasNegativeValues
          ? {
              markLine: {
                symbol: ['none', 'none'],
                silent: true,
                lineStyle: {
                  color: chartTheme.surface.axisLine,
                  type: 'solid' as const,
                  width: 1,
                },
                label: { show: false },
                data: [{ yAxis: 0 }],
              },
            }
          : {}),
      },
    ];

    if (hasNegativeValues) {
      const negBaseData = bars.map((bar) => bar.negBase);
      const negBarData = bars.map((bar) => {
        const showLabel =
          bar.negValue < 0 &&
          (!bar.isSplitAcrossZero || bar.direction === 'down');
        const isTotal = bar.kind === 'previous_total' || bar.kind === 'current_total';
        const borderRadius = bar.isSplitAcrossZero
          ? [0, 0, 4, 4]
          : isTotal
            ? [0, 0, 4, 4]
            : 4;
        return {
          value: bar.negValue,
          cursor: bar.clickable ? 'pointer' : 'default',
          itemStyle: {
            color: bar.color,
            borderRadius,
          },
          label: {
            show: showLabel,
            position: 'bottom' as const,
            formatter: () => bar.displayValue,
            color: chartTheme.surface.axisLabel,
            fontSize: 11,
            fontWeight: 600,
          },
        };
      });

      series.push(
        {
          name: 'waterfall-base-neg',
          type: 'bar',
          stack: 'waterfall',
          silent: true,
          tooltip: { show: false },
          emphasis: { disabled: true },
          itemStyle: {
            color: 'transparent',
            borderColor: 'transparent',
          },
          data: negBaseData,
        },
        {
          name: 'waterfall-neg',
          type: 'bar',
          stack: 'waterfall',
          barMaxWidth: 44,
          data: negBarData,
          emphasis: {
            focus: 'self',
          },
        }
      );
    }

    return {
      animationDuration: 260,
      grid: {
        top: 28,
        right: 16,
        bottom: 36,
        left: 16,
        containLabel: true,
      },
      tooltip: {
        ...getTooltipOption(chartTheme),
        trigger: 'axis',
        axisPointer: {
          type: 'shadow',
          shadowStyle: {
            color: hexToRgba(palette.slate, 0.08),
          },
        },
        formatter: (params: unknown) => {
          const items = Array.isArray(params) ? params : [params];
          const first = items[0] as { dataIndex?: number } | undefined;
          const idx = typeof first?.dataIndex === 'number' ? first.dataIndex : -1;
          const bar = bars[idx];
          if (!bar) return '';

          if (bar.kind === 'previous_total') {
            const rows = tooltipRowHtml(
              chartTheme,
              escapeHtml(t('usage_analytics.cost_attribution_previous_total')),
              escapeHtml(formatCostAttributionUsd(bar.totalValue))
            );
            return tooltipHtml(chartTheme, rows, escapeHtml(bar.label));
          }

          if (bar.kind === 'current_total') {
            const netDeltaText =
              attribution.netDeltaPct !== null
                ? `${formatCostAttributionSignedUsd(attribution.netDeltaCost)} (${formatCostAttributionSignedPct(attribution.netDeltaPct)})`
                : formatCostAttributionSignedUsd(attribution.netDeltaCost);
            const rows = [
              tooltipRowHtml(
                chartTheme,
                escapeHtml(t('usage_analytics.cost_attribution_current_total')),
                escapeHtml(formatCostAttributionUsd(bar.totalValue))
              ),
              tooltipRowHtml(
                chartTheme,
                escapeHtml(t('usage_analytics.cost_attribution_tooltip_net_delta')),
                escapeHtml(netDeltaText)
              ),
            ].join('');
            return tooltipHtml(chartTheme, rows, escapeHtml(bar.label));
          }

          const item = bar.item;
          if (!item) return '';

          const statusColor = item.isOther
            ? palette.slate
            : item.deltaCost >= 0
              ? palette.amber
              : palette.green;
          const badgeHtml = item.isOther
            ? ''
            : ` <span style="display:inline-flex;align-items:center;margin-left:6px;padding:1px 6px;border-radius:var(--app-radius-pill);background:${escapeHtml(hexToRgba(statusColor, 0.14))};color:${escapeHtml(statusColor)};font-size:10px;font-weight:600;vertical-align:middle">${escapeHtml(t(STATUS_LABEL_KEYS[item.status]))}</span>`;

          const deltaText =
            item.deltaPct !== null
              ? `${formatCostAttributionSignedUsd(item.deltaCost)} (${formatCostAttributionSignedPct(item.deltaPct)})`
              : formatCostAttributionSignedUsd(item.deltaCost);

          const prevCostDisplay = item.previousPriceMissing
            ? UNAVAILABLE_COST_DISPLAY
            : formatCostAttributionUsd(item.previousCost);
          const currCostDisplay = item.currentPriceMissing
            ? UNAVAILABLE_COST_DISPLAY
            : formatCostAttributionUsd(item.currentCost);
          const rows: string[] = [
            tooltipRowHtml(
              chartTheme,
              escapeHtml(t('usage_analytics.cost_attribution_tooltip_prev')),
              escapeHtml(prevCostDisplay)
            ),
            tooltipRowHtml(
              chartTheme,
              escapeHtml(t('usage_analytics.cost_attribution_tooltip_curr')),
              escapeHtml(currCostDisplay)
            ),
            tooltipRowHtml(
              chartTheme,
              escapeHtml(t('usage_analytics.cost_attribution_tooltip_delta')),
              escapeHtml(deltaText)
            ),
            tooltipRowHtml(
              chartTheme,
              escapeHtml(t('usage_analytics.cost_attribution_tooltip_calls_delta')),
              escapeHtml(
                `${formatCostAttributionSignedCount(item.deltaCalls)} (${Math.round(item.previousCalls).toLocaleString()} → ${Math.round(item.currentCalls).toLocaleString()})`
              )
            ),
          ];

          if (bar.clickable) {
            rows.push(
              `<div style="margin-top:2px;font-size:11px;color:${escapeHtml(chartTheme.surface.tooltipMuted)}">${escapeHtml(t('usage_analytics.cost_attribution_tooltip_click_hint'))}</div>`
            );
          }

          return tooltipHtml(chartTheme, rows.join(''), `${escapeHtml(bar.label)}${badgeHtml}`);
        },
      },
      xAxis: {
        type: 'category',
        data: bars.map((bar) => bar.axisLabel),
        axisLine: { lineStyle: { color: chartTheme.surface.axisLine } },
        axisTick: { show: false },
        axisLabel: {
          color: chartTheme.surface.axisLabel,
          fontSize: 11,
          interval: 0,
          margin: 10,
        },
      },
      yAxis: {
        type: 'value',
        splitLine: {
          lineStyle: {
            color: chartTheme.surface.splitLine,
            type: 'dashed',
          },
        },
        axisLabel: {
          color: chartTheme.surface.axisLabel,
          fontSize: 11,
          formatter: (val: number) => formatCostAttributionUsd(val),
        },
      },
      series,
    };
  }, [
    attribution.netDeltaCost,
    attribution.netDeltaPct,
    bars,
    chartTheme,
    hasNegativeValues,
    palette.amber,
    palette.green,
    palette.slate,
    t,
  ]);

  const handleChartClick = useCallback(
    (event: ECElementEvent) => {
      if (
        event.seriesName !== 'waterfall-pos' &&
        event.seriesName !== 'waterfall-neg'
      ) {
        return;
      }
      const bar = bars[event.dataIndex];
      if (!bar || !bar.clickable || !bar.item || bar.item.isOther) return;
      if (bar.matchedEntity && onInspectEntity) {
        onInspectEntity({ kind: 'cube', row: bar.matchedEntity });
        return;
      }
      onSelectEntityKey?.(dimension, bar.item.key);
    },
    [bars, dimension, onInspectEntity, onSelectEntityKey]
  );

  const title = t('usage_analytics.cost_attribution_title');

  const unavailableContent =
    attribution.unavailableReason === 'pricing_unavailable'
      ? {
          title: t('usage_analytics.cost_attribution_unavailable_title'),
          description: t('usage_analytics.cost_attribution_unavailable_description'),
        }
      : {
          title: t('usage_analytics.cost_attribution_comparison_unavailable_title'),
          description: t('usage_analytics.cost_attribution_comparison_unavailable_description'),
        };

  return (
    <section
      className={[styles.panelCard, styles.insightsPanelCard].join(' ')}
      data-testid={testId}
    >
      <div className={styles.panelHeader}>
        <div className={styles.panelTitleGroup}>
          <h2 className={styles.panelTitle}>{title}</h2>
        </div>
        <div className={styles.panelActions}>
          <SegmentedTabs<CostAttributionDimension>
            ariaLabel={t('usage_analytics.cost_attribution_dimension_aria')}
            items={dimensionItems}
            activeTab={dimension}
            onChange={onDimensionChange}
            variant="joined"
            roleMode="group"
            size="sm"
            responsiveFullWidth={false}
          />
        </div>
      </div>

      {summaryText || (!attribution.unavailableReason && attribution.partialPricing) ? (
        <div className={styles.cubeTrendSummaryBar}>
          {summaryText ? (
            <span className={styles.cubeTrendSummaryText} data-testid="cost-attribution-summary">
              {summaryText}
            </span>
          ) : null}
          {!attribution.unavailableReason && attribution.partialPricing ? (
            <span
              className={styles.cubeTrendSummaryHint}
              data-testid="cost-attribution-partial-pricing-note"
            >
              {t('usage_analytics.cost_attribution_partial_pricing_note')}
            </span>
          ) : null}
        </div>
      ) : null}
      {attribution.unavailableReason ? (
        <div data-testid="cost-attribution-unavailable">
          <EmptyState
            variant="canvas"
            title={unavailableContent.title}
            description={unavailableContent.description}
          />
        </div>
      ) : isEmpty ? (
        <div data-testid="cost-attribution-empty">
          <EmptyState
            variant="canvas"
            title={t('usage_analytics.cost_attribution_empty_title')}
            description={t('usage_analytics.cost_attribution_empty_description')}
          />
        </div>
      ) : (
        <div className={styles.chartWrap}>
          <EChartsView
            option={option}
            ariaLabel={title}
            style={{ width: '100%', height: '300px' }}
            onClick={handleChartClick}
          />
        </div>
      )}
    </section>
  );
}
