import { useMemo, useState } from 'react';
import { useTranslation } from 'react-i18next';
import type { ComposeOption } from 'echarts/core';
import type { BarSeriesOption } from 'echarts/charts';
import type { GridComponentOption, TooltipComponentOption } from 'echarts/components';
import { EChartsView } from '@/components/charts/EChartsView';
import { EmptyState } from '@/components/ui/EmptyState';
import { SegmentedTabs, type SegmentedTabItem } from '@/components/ui/SegmentedTabs';
import { useThemeStore } from '@/stores';
import { getDataPalette } from '@/utils/dataPalette';
import { formatCompactNumber, UNAVAILABLE_COST_DISPLAY } from '@/utils/usage';
import { formatUsageUsd } from '../model/cubePivot';
import type { RhythmCoaxialBucket, RhythmHealthBand } from '../model/rhythmModel';
import type { UsageTokenAnatomyScope } from '../model/types';
import {
  escapeHtml,
  getTooltipOption,
  tooltipHtml,
  tooltipRowHtml,
  useUsageChartTheme,
} from './chartTheme';
import styles from '../UsageAnalyticsPage.module.scss';

type CoaxialOption = ComposeOption<BarSeriesOption | GridComponentOption | TooltipComponentOption>;
type CoaxialMetric = 'tokens' | 'calls' | 'cost';

export interface RhythmCoaxialChartProps {
  buckets: ReadonlyArray<RhythmCoaxialBucket>;
  tokenScope: UsageTokenAnatomyScope;
  pricingUnavailable: boolean;
  selectedBucketMs: number | null;
  onSelectBucketMs: (bucketMs: number | null) => void;
  embedded?: boolean;
}

const appendHexAlpha = (hex: string, alphaHex: string): string =>
  hex.startsWith('#') && hex.length === 7 ? `${hex}${alphaHex}` : hex;

export function RhythmCoaxialChart({
  buckets,
  tokenScope,
  pricingUnavailable,
  selectedBucketMs,
  onSelectBucketMs,
  embedded = false,
}: RhythmCoaxialChartProps) {
  const { t } = useTranslation();
  const resolvedTheme = useThemeStore((state) => state.resolvedTheme);
  const chartTheme = useUsageChartTheme();
  const palette = useMemo(() => getDataPalette(resolvedTheme), [resolvedTheme]);
  const [barMetric, setBarMetric] = useState<CoaxialMetric>('tokens');

  const effectiveBarMetric: CoaxialMetric =
    pricingUnavailable && barMetric === 'cost' ? 'tokens' : barMetric;

  const metricTabs = useMemo<ReadonlyArray<SegmentedTabItem<CoaxialMetric>>>(
    () => [
      {
        id: 'tokens',
        label:
          tokenScope === 'net'
            ? t('usage_analytics.token_anatomy_net')
            : t('usage_analytics.metric_total_tokens'),
      },
      { id: 'calls', label: t('usage_analytics.metric_request_count') },
      {
        id: 'cost',
        label: t('usage_analytics.rhythm_metric_spend_label'),
        disabled: pricingUnavailable,
      },
    ],
    [pricingUnavailable, t, tokenScope]
  );

  const healthColorOf = useMemo(
    () => (band: RhythmHealthBand): string => {
      if (band === 'healthy') return palette.green;
      if (band === 'degraded') return palette.amber;
      if (band === 'all_failed') return palette.red;
      if (band === 'idle') return chartTheme.surface.barBackground;
      return 'transparent';
    },
    [chartTheme.surface.barBackground, palette.amber, palette.green, palette.red]
  );

  const healthLabelOf = useMemo(
    () => (band: RhythmHealthBand): string => {
      if (band === 'healthy') return t('usage_analytics.rhythm_health_healthy');
      if (band === 'degraded') return t('usage_analytics.rhythm_health_degraded');
      if (band === 'all_failed') return t('usage_analytics.rhythm_state_all_failed');
      if (band === 'idle') return t('usage_analytics.rhythm_state_idle');
      if (band === 'before_storage') return t('usage_analytics.heatmap_before_first_stored');
      return t('usage_analytics.rhythm_state_future');
    },
    [t]
  );

  const option = useMemo<CoaxialOption>(() => {
    const labels = buckets.map((b) => b.label);
    const isDense = buckets.length > 180;

    return {
      animationDuration: 140,
      backgroundColor: 'transparent',
      axisPointer: {
        link: [{ xAxisIndex: 'all' }],
      },
      tooltip: {
        ...getTooltipOption(chartTheme),
        trigger: 'axis',
        axisPointer: { type: 'shadow' },
        formatter: (params: unknown) => {
          const list = Array.isArray(params) ? params : params ? [params] : [];
          const first = list[0] as { dataIndex?: number } | undefined;
          const idx = typeof first?.dataIndex === 'number' ? first.dataIndex : -1;
          const b = idx >= 0 ? buckets[idx] : undefined;
          if (!b) return '';
          const costText =
            pricingUnavailable || b.costUsd === null
              ? UNAVAILABLE_COST_DISPLAY
              : formatUsageUsd(b.costUsd);
          const rows = [
            tooltipRowHtml(
              chartTheme,
              escapeHtml(t('usage_analytics.rhythm_health_band_label')),
              escapeHtml(healthLabelOf(b.healthBand))
            ),
            tooltipRowHtml(
              chartTheme,
              escapeHtml(t('usage_analytics.metric_total_tokens')),
              escapeHtml(formatCompactNumber(b.totalTokens))
            ),
            tooltipRowHtml(
              chartTheme,
              escapeHtml(t('usage_analytics.metric_request_count')),
              escapeHtml(formatCompactNumber(b.calls))
            ),
            tooltipRowHtml(
              chartTheme,
              escapeHtml(t('usage_analytics.metric_failure_count')),
              escapeHtml(
                `${formatCompactNumber(b.failedCalls)} (${(b.failureRate * 100).toFixed(1)}%)`
              )
            ),
            tooltipRowHtml(
              chartTheme,
              escapeHtml(t('usage_analytics.rhythm_metric_spend_label')),
              escapeHtml(costText)
            ),
          ].join('');
          return tooltipHtml(chartTheme, rows, escapeHtml(b.label));
        },
      },
      grid: [
        { left: 48, right: 12, top: 12, bottom: 48 },
        { left: 48, right: 12, height: 12, bottom: 24 },
      ],
      xAxis: [
        {
          type: 'category',
          gridIndex: 0,
          data: labels,
          axisLine: { show: false },
          axisTick: { show: false },
          axisLabel: { show: false },
        },
        {
          type: 'category',
          gridIndex: 1,
          data: labels,
          axisLine: { show: false },
          axisTick: { show: false },
          axisLabel: {
            color: chartTheme.surface.axisLabel,
            fontSize: 10,
            margin: 8,
            hideOverlap: true,
          },
        },
      ],
      yAxis: [
        {
          type: 'value',
          gridIndex: 0,
          splitNumber: 3,
          splitLine: {
            lineStyle: { color: chartTheme.surface.splitLine, type: 'dashed' },
          },
          axisLabel: {
            color: chartTheme.surface.axisLabel,
            fontSize: 11,
            formatter: (v: number) =>
              effectiveBarMetric === 'cost' ? formatUsageUsd(v) : formatCompactNumber(v),
          },
        },
        {
          type: 'value',
          gridIndex: 1,
          min: 0,
          max: 1,
          show: false,
        },
      ],
      series: [
        {
          name:
            effectiveBarMetric === 'tokens'
              ? t('usage_analytics.metric_total_tokens')
              : effectiveBarMetric === 'cost'
                ? t('usage_analytics.metric_estimated_cost')
                : t('usage_analytics.metric_request_count'),
          type: 'bar',
          xAxisIndex: 0,
          yAxisIndex: 0,
          barMaxWidth: 22,
          data: buckets.map((b) => {
            const val =
              effectiveBarMetric === 'tokens'
                ? b.totalTokens
                : effectiveBarMetric === 'cost'
                  ? b.costUsd
                  : b.calls;
            const isSelected = selectedBucketMs === b.bucketMs;
            const barColor =
              b.healthBand === 'all_failed'
                ? palette.red
                : effectiveBarMetric === 'cost'
                  ? palette.teal
                  : palette.blue;
            return {
              value: val,
              itemStyle: {
                color: barColor,
                borderRadius: isDense ? [2, 2, 0, 0] : [4, 4, 0, 0],
                opacity: selectedBucketMs !== null && !isSelected ? 0.36 : 0.9,
                ...(isSelected
                  ? { borderColor: chartTheme.axisColors.requests, borderWidth: 1.5 }
                  : {}),
              },
            };
          }),
        },
        {
          name: t('usage_analytics.rhythm_health_band_label'),
          type: 'bar',
          xAxisIndex: 1,
          yAxisIndex: 1,
          barMaxWidth: 22,
          data: buckets.map((b) => {
            const color = healthColorOf(b.healthBand);
            const isUnknown = b.healthBand === 'future' || b.healthBand === 'before_storage';
            const isSelected = selectedBucketMs === b.bucketMs;
            return {
              value: 1,
              itemStyle: {
                color: isUnknown
                  ? isDense
                    ? appendHexAlpha(chartTheme.surface.axisLine, '40')
                    : 'transparent'
                  : appendHexAlpha(color, 'E6'),
                borderColor: isSelected
                  ? chartTheme.axisColors.requests
                  : isUnknown
                    ? chartTheme.surface.axisLine
                    : color,
                borderWidth: isSelected ? 1.5 : isDense ? 0 : 1,
                borderType: isUnknown ? ('dashed' as const) : ('solid' as const),
                borderRadius: isDense ? 1 : 3,
              },
            };
          }),
        },
      ],
    };
  }, [
    buckets,
    chartTheme,
    effectiveBarMetric,
    healthColorOf,
    healthLabelOf,
    palette.blue,
    palette.red,
    palette.teal,
    pricingUnavailable,
    selectedBucketMs,
    t,
  ]);

  const handleChartClick = (event: unknown) => {
    const idx = (event as { dataIndex?: number } | null)?.dataIndex;
    if (typeof idx !== 'number' || idx < 0 || idx >= buckets.length) return;
    const clicked = buckets[idx];
    onSelectBucketMs(selectedBucketMs === clicked.bucketMs ? null : clicked.bucketMs);
  };

  const hasData = buckets.length > 0;

  return (
    <div
      className={
        embedded
          ? styles.rhythmEmbeddedSection
          : [styles.panelCard, styles.insightsPanelCard].join(' ')
      }
      data-testid="rhythm-coaxial-card"
    >
      <div className={styles.rhythmSubHeader}>
        <div className={styles.rhythmSubTitleGroup}>
          <h3 className={styles.rhythmSubTitle}>{t('usage_analytics.rhythm_coaxial_title')}</h3>
          <div
            className={styles.rhythmHealthLegendInline}
            aria-label={t('usage_analytics.rhythm_health_band_label')}
          >
            <span className={styles.rhythmHealthLegendItem}>
              <i className={styles.rhythmDotHealthy} aria-hidden="true" />
              {t('usage_analytics.rhythm_health_healthy')}
            </span>
            <span className={styles.rhythmHealthLegendItem}>
              <i className={styles.rhythmDotDegraded} aria-hidden="true" />
              {t('usage_analytics.rhythm_health_degraded')}
            </span>
            <span className={styles.rhythmHealthLegendItem}>
              <i className={styles.rhythmDotFailed} aria-hidden="true" />
              {t('usage_analytics.rhythm_state_all_failed')}
            </span>
          </div>
        </div>
        <div className={styles.panelHeaderActions}>
          <SegmentedTabs<CoaxialMetric>
            ariaLabel={t('usage_analytics.rhythm_coaxial_metric_aria')}
            items={metricTabs}
            activeTab={effectiveBarMetric}
            onChange={setBarMetric}
            variant="joined"
            roleMode="group"
            size="sm"
            responsiveFullWidth={false}
          />
        </div>
      </div>

      {hasData ? (
        <div className={styles.chartWrap}>
          <EChartsView
            option={option}
            ariaLabel={t('usage_analytics.rhythm_coaxial_title')}
            style={{ width: '100%', height: embedded ? '208px' : '236px' }}
            onClick={handleChartClick}
          />
        </div>
      ) : (
        <EmptyState
          variant="canvas"
          title={t('usage_analytics.empty_title')}
          description={t('usage_analytics.empty_description')}
        />
      )}
    </div>
  );
}
