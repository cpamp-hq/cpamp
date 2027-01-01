import { useMemo } from 'react';
import type { EChartsOption } from 'echarts';
import { useTranslation } from 'react-i18next';
import { EChartsView } from '@/components/charts/EChartsView';
import { useThemeStore } from '@/stores';
import { getDataPalette, hexToRgba } from '@/utils/dataPalette';
import {
  escapeHtml,
  getTooltipOption,
  tooltipHtml,
  tooltipRowHtml,
  useUsageChartTheme,
} from '@/components/charts/chartTheme';
import type { MonitoringQuotaHistoryCurvePoint } from '@/services/api/usageService';
import {
  buildRemainingCurveSeries,
  formatSourcePercent,
  type QuotaCurveSeriesDatum,
} from './quotaHistoryModel';
import styles from './QuotaHistoryDrawer.module.scss';

export interface QuotaRemainingCurveChartProps {
  points: MonitoringQuotaHistoryCurvePoint[];
  locale: string;
}

export function QuotaRemainingCurveChart({ points, locale }: QuotaRemainingCurveChartProps) {
  const { t } = useTranslation();
  const resolvedTheme = useThemeStore((state) => state.resolvedTheme);
  const chartTheme = useUsageChartTheme();
  const palette = useMemo(() => getDataPalette(resolvedTheme), [resolvedTheme]);

  const { lineData, breakMarkers } = useMemo(() => buildRemainingCurveSeries(points), [points]);

  const timeFormatter = useMemo(
    () =>
      new Intl.DateTimeFormat(locale, {
        month: '2-digit',
        day: '2-digit',
        hour: '2-digit',
        minute: '2-digit',
        hour12: false,
      }),
    [locale]
  );

  const axisFormatter = useMemo(
    () =>
      new Intl.DateTimeFormat(locale, {
        month: '2-digit',
        day: '2-digit',
        hour: '2-digit',
        minute: '2-digit',
        hour12: false,
      }),
    [locale]
  );

  const option = useMemo<EChartsOption>(() => {
    const primaryColor = palette.blue;
    const breakColor = palette.amber;

    return {
      animationDuration: 260,
      grid: {
        top: 16,
        right: 16,
        bottom: 28,
        left: 44,
      },
      tooltip: {
        ...getTooltipOption(chartTheme),
        trigger: 'axis',
        axisPointer: {
          type: 'line',
          lineStyle: {
            color: chartTheme.surface.axisPointer,
            type: 'dashed',
          },
        },
        formatter: (params: unknown) => {
          const list = Array.isArray(params) ? params : [params];
          const primary = list.find(
            (item) =>
              item &&
              typeof item === 'object' &&
              'data' in item &&
              (item as { data?: QuotaCurveSeriesDatum }).data?.point
          ) as { data?: QuotaCurveSeriesDatum } | undefined;
          const pt = primary?.data?.point;
          if (!pt) {
            return '';
          }
          const rows: string[] = [
            tooltipRowHtml(
              chartTheme,
              escapeHtml(t('quota_history.curve_remaining')),
              escapeHtml(formatSourcePercent(pt.remaining_percent))
            ),
            tooltipRowHtml(
              chartTheme,
              escapeHtml(t('quota_history.curve_source')),
              escapeHtml(
                t(`accounts.quota_observation_source_${pt.source}`, { defaultValue: pt.source })
              )
            ),
          ];
          if (pt.break_before) {
            rows.push(
              tooltipRowHtml(
                chartTheme,
                escapeHtml(t('quota_history.curve_break_reason')),
                escapeHtml(
                  t(`quota_history.break_reason_${pt.break_before}`, {
                    defaultValue: pt.break_before,
                  })
                )
              )
            );
          }
          return tooltipHtml(
            chartTheme,
            rows.join(''),
            escapeHtml(timeFormatter.format(pt.observed_at_ms))
          );
        },
      },
      xAxis: {
        type: 'time',
        splitNumber: 4,
        axisLine: { lineStyle: { color: chartTheme.surface.axisLine } },
        axisTick: { show: false },
        axisLabel: {
          color: chartTheme.surface.axisLabel,
          fontSize: 11,
          hideOverlap: true,
          margin: 10,
          formatter: (val: number) => axisFormatter.format(val),
        },
        splitLine: { show: false },
      },
      yAxis: {
        type: 'value',
        min: 0,
        max: 100,
        interval: 25,
        axisLine: { show: false },
        axisTick: { show: false },
        axisLabel: {
          color: chartTheme.surface.axisLabel,
          fontSize: 11,
          formatter: '{value}%',
        },
        splitLine: {
          lineStyle: {
            color: chartTheme.surface.splitLine,
            type: 'dashed',
          },
        },
      },
      series: [
        {
          name: t('quota_history.curve_remaining'),
          type: 'line',
          showSymbol: lineData.length <= 48,
          symbol: 'circle',
          symbolSize: 5,
          smooth: false,
          connectNulls: false,
          lineStyle: {
            color: primaryColor,
            width: 2,
          },
          itemStyle: {
            color: primaryColor,
          },
          areaStyle: {
            color: hexToRgba(primaryColor, resolvedTheme === 'dark' ? 0.14 : 0.08),
          },
          data: lineData,
        },
        ...(breakMarkers.length > 0
          ? [
              {
                name: t('quota_history.curve_break_marker'),
                type: 'scatter' as const,
                symbol: 'emptyCircle',
                symbolSize: 8,
                z: 4,
                itemStyle: {
                  color: breakColor,
                  borderColor: breakColor,
                  borderWidth: 2,
                },
                data: breakMarkers,
              },
            ]
          : []),
      ],
    };
  }, [axisFormatter, breakMarkers, chartTheme, lineData, palette, resolvedTheme, t, timeFormatter]);

  return (
    <div className={styles.curveWrap} data-testid="quota-history-curve-chart">
      <EChartsView
        option={option}
        ariaLabel={t('quota_history.curve_title')}
        style={{ height: 210 }}
      />
    </div>
  );
}
