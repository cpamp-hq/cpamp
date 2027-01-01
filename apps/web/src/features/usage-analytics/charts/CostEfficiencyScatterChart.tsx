import { useMemo } from 'react';
import type { EChartsOption } from 'echarts';
import { useTranslation } from 'react-i18next';
import { EChartsView } from '@/components/charts/EChartsView';
import { useThemeStore } from '@/stores';
import { getDataPalette, hexToRgba } from '@/utils/dataPalette';
import { formatCompactNumber, UNAVAILABLE_COST_DISPLAY } from '@/utils/usage';
import { formatUsageUsd, type CubeEntityRow } from '../model/cubePivot';
import {
  escapeHtml,
  getTooltipOption,
  tooltipHtml,
  tooltipRowHtml,
  useUsageChartTheme,
} from './chartTheme';
import styles from '../components/EfficiencyTab.module.scss';

export interface CostEfficiencyScatterChartProps {
  rows: CubeEntityRow[];
  pricingUnavailable: boolean;
  onSelectEntity?: (row: CubeEntityRow) => void;
}

interface EfficiencyScatterDatum {
  value: [number, number];
  symbolSize: number;
  itemStyle: {
    color: string;
    borderColor: string;
    borderWidth: number;
    borderType?: 'solid' | 'dashed';
  };
  emphasis?: {
    scale?: number;
    itemStyle?: {
      borderWidth?: number;
      shadowBlur?: number;
      shadowColor?: string;
    };
  };
  row: CubeEntityRow;
}

export function CostEfficiencyScatterChart({
  rows,
  pricingUnavailable,
  onSelectEntity,
}: CostEfficiencyScatterChartProps) {
  const { t } = useTranslation();
  const resolvedTheme = useThemeStore((state) => state.resolvedTheme);
  const chartTheme = useUsageChartTheme();
  const palette = useMemo(() => getDataPalette(resolvedTheme), [resolvedTheme]);
  const isDark = resolvedTheme === 'dark';

  const plottedRows = useMemo(
    () =>
      pricingUnavailable
        ? []
        : rows.filter(
            (row) =>
              row.pricedCalls > 0 &&
              row.pricedTotalTokens > 0 &&
              row.blendedCostPer1M !== null &&
              Number.isFinite(row.blendedCostPer1M)
          ),
    [pricingUnavailable, rows]
  );

  const scatterData = useMemo<EfficiencyScatterDatum[]>(() => {
    if (plottedRows.length === 0) return [];
    const completeCosts = plottedRows
      .filter((r) => r.isCompletePricing && r.blendedCostPer1M !== null)
      .map((r) => r.blendedCostPer1M as number);
    const minCost = completeCosts.length > 0 ? Math.min(...completeCosts) : 0;
    const maxCost = completeCosts.length > 0 ? Math.max(...completeCosts) : 0;
    const maxSpend = Math.max(...plottedRows.map((r) => Math.max(0, r.costUsdRaw)), 0);

    const pickColor = (row: CubeEntityRow): string => {
      if (!row.isCompletePricing || row.blendedCostPer1M === null) {
        return palette.slateMuted;
      }
      if (maxCost <= minCost) return palette.blue;
      const ratio = (row.blendedCostPer1M - minCost) / (maxCost - minCost);
      if (ratio <= 0.33) return palette.teal;
      if (ratio <= 0.66) return palette.blue;
      return palette.amber;
    };

    return plottedRows.map((row) => {
      const spendRatio = maxSpend > 0 ? Math.sqrt(Math.max(0, row.costUsdRaw) / maxSpend) : 0;
      // Preserve a clearly clickable minimum bubble size (14px) even for explicit $0 priced entities.
      const symbolSize = Math.round(14 + spendRatio * 28);
      const isComplete = row.isCompletePricing;
      const fill = pickColor(row);
      return {
        value: [row.pricedTotalTokens, row.blendedCostPer1M ?? 0],
        symbolSize,
        itemStyle: {
          color: hexToRgba(fill, isComplete ? (isDark ? 0.36 : 0.24) : isDark ? 0.2 : 0.14),
          borderColor: fill,
          borderWidth: isComplete ? 1.75 : 1.5,
          ...(isComplete ? {} : { borderType: 'dashed' as const }),
        },
        emphasis: {
          scale: 1.15,
          itemStyle: {
            borderWidth: 2.25,
            shadowBlur: 12,
            shadowColor: hexToRgba(fill, isDark ? 0.42 : 0.28),
          },
        },
        row,
      };
    });
  }, [isDark, palette, plottedRows]);

  const option = useMemo<EChartsOption>(() => {
    const dotHtml = (color: string) =>
      `<span style="display:inline-block;width:7px;height:7px;border-radius:50%;background:${color};margin-right:6px"></span>`;

    return {
      animation: true,
      animationDuration: 240,
      grid: {
        top: 28,
        right: 28,
        bottom: 44,
        left: 64,
        containLabel: false,
      },
      tooltip: {
        ...getTooltipOption(chartTheme),
        trigger: 'item',
        formatter: (raw: unknown) => {
          if (!raw || typeof raw !== 'object' || !('data' in raw)) return '';
          const datum = raw.data as EfficiencyScatterDatum | undefined;
          const row = datum?.row;
          if (!row) return '';
          const coveragePct = row.calls > 0 ? Math.round((row.pricedCalls / row.calls) * 100) : 0;
          const blendedDisplay =
            row.blendedCostPer1M !== null
              ? `${formatUsageUsd(row.blendedCostPer1M)} / 1M tok`
              : UNAVAILABLE_COST_DISPLAY;
          const perCallDisplay =
            row.costPerCall !== null ? formatUsageUsd(row.costPerCall) : UNAVAILABLE_COST_DISPLAY;
          const savingsDisplay =
            row.cacheEconomics.savingsUsd !== null
              ? `${
                  Math.abs(row.cacheEconomics.savingsUsd) < 1e-9
                    ? formatUsageUsd(0)
                    : `${row.cacheEconomics.savingsUsd > 0 ? '+' : '-'}${formatUsageUsd(
                        Math.abs(row.cacheEconomics.savingsUsd)
                      )}`
                }${
                  row.cacheEconomics.savingsRate !== null
                    ? ` (${(row.cacheEconomics.savingsRate * 100).toFixed(1)}%)`
                    : ''
                }`
              : UNAVAILABLE_COST_DISPLAY;
          const rowsHtml = [
            tooltipRowHtml(
              chartTheme,
              `${dotHtml(datum?.itemStyle?.borderColor || palette.blue)}${escapeHtml(
                t('usage_analytics.efficiency_col_blended_cost')
              )}`,
              escapeHtml(blendedDisplay)
            ),
            tooltipRowHtml(
              chartTheme,
              escapeHtml(t('usage_analytics.efficiency_col_priced_tokens')),
              escapeHtml(formatCompactNumber(row.pricedTotalTokens))
            ),
            tooltipRowHtml(
              chartTheme,
              escapeHtml(t('usage_analytics.col_cost')),
              escapeHtml(
                row.costUsd === 0
                  ? `${formatUsageUsd(0)} (${t('usage_analytics.efficiency_scatter_zero_cost_tag')})`
                  : row.costUsd !== null
                    ? formatUsageUsd(row.costUsd)
                    : UNAVAILABLE_COST_DISPLAY
              )
            ),
            tooltipRowHtml(
              chartTheme,
              escapeHtml(t('usage_analytics.efficiency_col_cost_per_call')),
              escapeHtml(perCallDisplay)
            ),
            tooltipRowHtml(
              chartTheme,
              escapeHtml(t('usage_analytics.efficiency_col_cache_savings')),
              escapeHtml(savingsDisplay)
            ),
            tooltipRowHtml(
              chartTheme,
              escapeHtml(t('usage_analytics.efficiency_col_coverage')),
              escapeHtml(
                `${coveragePct}% (${formatCompactNumber(row.pricedCalls)}/${formatCompactNumber(row.calls)})`
              )
            ),
          ].join('');
          return tooltipHtml(chartTheme, rowsHtml, escapeHtml(row.label));
        },
      },
      xAxis: {
        type: 'value',
        name: t('usage_analytics.efficiency_scatter_x_axis'),
        nameLocation: 'middle',
        nameGap: 28,
        nameTextStyle: {
          color: chartTheme.surface.axisLabel,
          fontSize: 11,
        },
        axisLabel: {
          color: chartTheme.surface.axisLabel,
          fontSize: 11,
          formatter: (val: number) => formatCompactNumber(val),
        },
        axisLine: { lineStyle: { color: chartTheme.surface.axisLine } },
        splitLine: { lineStyle: { color: chartTheme.surface.splitLine, type: 'dashed' } },
      },
      yAxis: {
        type: 'value',
        name: t('usage_analytics.efficiency_scatter_y_axis'),
        nameTextStyle: {
          color: chartTheme.surface.axisLabel,
          fontSize: 11,
          align: 'left',
          padding: [0, 0, 4, -8],
        },
        axisLabel: {
          color: chartTheme.surface.axisLabel,
          fontSize: 11,
          formatter: (val: number) => formatUsageUsd(val),
        },
        axisLine: { show: false },
        splitLine: { lineStyle: { color: chartTheme.surface.splitLine, type: 'dashed' } },
      },
      series: [
        {
          type: 'scatter',
          data: scatterData,
          cursor: onSelectEntity ? 'pointer' : 'default',
        },
      ],
    };
  }, [chartTheme, onSelectEntity, palette.blue, scatterData, t]);

  const handleChartClick = useMemo(
    () =>
      onSelectEntity
        ? (params: unknown) => {
            if (!params || typeof params !== 'object' || !('data' in params)) return;
            const datum = (params as { data?: EfficiencyScatterDatum }).data;
            if (datum?.row) {
              onSelectEntity(datum.row);
            }
          }
        : undefined,
    [onSelectEntity]
  );

  if (pricingUnavailable) {
    return (
      <div className={styles.emptyBlock} data-testid="efficiency-scatter-unavailable">
        {t('usage_analytics.efficiency_scatter_pricing_unavailable')}
      </div>
    );
  }

  if (scatterData.length === 0) {
    return (
      <div className={styles.emptyBlock} data-testid="efficiency-scatter-empty">
        {t('usage_analytics.efficiency_scatter_empty')}
      </div>
    );
  }

  return (
    <div data-testid="efficiency-scatter-chart">
      <div className={styles.legendRow} data-testid="efficiency-scatter-legend">
        <span className={styles.legendItem}>
          <i
            className={styles.legendSwatch}
            style={{
              background: hexToRgba(palette.teal, isDark ? 0.36 : 0.24),
              borderColor: palette.teal,
            }}
          />
          {t('usage_analytics.efficiency_scatter_legend_low')}
        </span>
        <span className={styles.legendItem}>
          <i
            className={styles.legendSwatch}
            style={{
              background: hexToRgba(palette.blue, isDark ? 0.36 : 0.24),
              borderColor: palette.blue,
            }}
          />
          {t('usage_analytics.efficiency_scatter_legend_mid')}
        </span>
        <span className={styles.legendItem}>
          <i
            className={styles.legendSwatch}
            style={{
              background: hexToRgba(palette.amber, isDark ? 0.36 : 0.24),
              borderColor: palette.amber,
            }}
          />
          {t('usage_analytics.efficiency_scatter_legend_high')}
        </span>
        <span className={styles.legendItem}>
          <i
            className={[styles.legendSwatch, styles.legendSwatchDashed].join(' ')}
            style={{
              background: hexToRgba(palette.slateMuted, isDark ? 0.2 : 0.14),
              borderColor: palette.slateMuted,
            }}
          />
          {t('usage_analytics.efficiency_scatter_legend_partial')}
        </span>
      </div>
      <div className={styles.chartStage}>
        <EChartsView
          option={option}
          className={styles.chartStage}
          ariaLabel={t('usage_analytics.efficiency_scatter_title')}
          onClick={handleChartClick}
        />
      </div>
    </div>
  );
}
