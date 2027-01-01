import { useMemo } from 'react';
import { useTranslation } from 'react-i18next';
import { EChartsView } from '@/components/charts/EChartsView';
import type { AnalyticsSessionDetailResponse } from '@/services/api/usageService';
import { formatCompactNumber } from '@/utils/usage';
import { compactMoney, rate } from '../model/sessionFormat';
import { escapeHtml, getTooltipOption, tooltipHtml, tooltipRowHtml, useUsageChartTheme } from './chartTheme';

const SESSION_TIMELINE_CHART_STYLE = { width: '100%', height: 204 } as const;

export function SessionTimelineChart({
  items,
  bucketMS,
  firstMS,
  lastMS,
}: {
  items: AnalyticsSessionDetailResponse['timeline'];
  bucketMS?: number;
  firstMS: number;
  lastMS: number;
}) {
  const { t, i18n } = useTranslation();
  const theme = useUsageChartTheme();

  const option = useMemo(() => {
    const dateFormatter = new Intl.DateTimeFormat(i18n.language, {
      year: 'numeric',
      month: '2-digit',
      day: '2-digit',
      hour: '2-digit',
      minute: '2-digit',
      second: '2-digit',
      timeZoneName: 'shortOffset',
      hourCycle: 'h23',
    });

    const from = items[0]?.from_ms ?? firstMS;
    const to = Math.max(from, items[items.length - 1]?.to_ms ?? lastMS);
    const maxBucketSpan = items.reduce((max, item) => Math.max(max, Math.max(1000, item.to_ms - item.from_ms)), 1000);
    const isDailyBucket = bucketMS === 0 || (bucketMS === undefined && maxBucketSpan >= 20 * 3_600_000);
    const isSubMinuteBucket = !isDailyBucket && (bucketMS ?? maxBucketSpan) <= 60_000;
    const padding = Math.max(Math.round(maxBucketSpan * 0.45), Math.round((to - from) * 0.05), 1000);
    const crossesDay = new Date(from).toDateString() !== new Date(to).toDateString();

    const tickTime = new Intl.DateTimeFormat(i18n.language, {
      hour: '2-digit',
      minute: '2-digit',
      ...(isSubMinuteBucket ? { second: '2-digit' } : {}),
      hourCycle: 'h23',
    });
    const tickDay = new Intl.DateTimeFormat(i18n.language, { month: '2-digit', day: '2-digit' });

    const hasFailures = items.some(item => item.metrics.failed_requests > 0);
    const successData = items.map(item => {
      const center = Math.round((item.from_ms + item.to_ms) / 2);
      const okCount = Math.max(0, item.metrics.requests - item.metrics.failed_requests);
      return {
        value: [center, okCount],
        itemStyle: {
          borderRadius: item.metrics.failed_requests > 0 ? [0, 0, 0, 0] : [4, 4, 0, 0],
        },
      };
    });
    const failedData = items.map(item => [
      Math.round((item.from_ms + item.to_ms) / 2),
      item.metrics.failed_requests,
    ]);

    return {
    // Cached timeline visits should paint their final bars without replaying the entrance.
    animation: false,
    grid: { left: 42, right: 16, top: hasFailures ? 26 : 14, bottom: crossesDay && !isDailyBucket ? 42 : 32 },
    legend: hasFailures
      ? {
          top: 0,
          right: 10,
          itemWidth: 8,
          itemHeight: 8,
          icon: 'circle',
          selectedMode: false as const,
          textStyle: { color: theme.surface.axisLabel, fontSize: 11 },
        }
      : undefined,
    tooltip: {
      ...getTooltipOption(theme),
      trigger: 'axis' as const,
      axisPointer: { type: 'shadow' as const },
      formatter: (params: unknown) => {
        const list = Array.isArray(params) ? params : [params];
        const first = list[0] as { dataIndex?: number } | undefined;
        const index = typeof first?.dataIndex === 'number' ? first.dataIndex : -1;
        const item = items[index];
        if (!item) return '';
        const costText = compactMoney(item.metrics.cost_usd);
        const { priced_requests: priced, requests } = item.metrics;
        const priceNote = priced >= requests ? '' : ` (${t(priced === 0
          ? 'usage_analytics.telemetry_perf_cost_unpriced'
          : 'usage_analytics.sessions_partial_price')})`;
        let rows =
          tooltipRowHtml(theme, escapeHtml(t('usage_analytics.sessions_requests')), escapeHtml(item.metrics.requests.toLocaleString(i18n.language)));
        if (item.metrics.failed_requests > 0) {
          rows += tooltipRowHtml(theme, escapeHtml(t('usage_analytics.sessions_failures')), escapeHtml(item.metrics.failed_requests.toLocaleString(i18n.language)));
        }
        rows += tooltipRowHtml(theme, escapeHtml(t('usage_analytics.sessions_tokens')), escapeHtml(formatCompactNumber(item.metrics.total_tokens)));
        if (item.metrics.cache_hit_rate !== null) {
          rows += tooltipRowHtml(theme, escapeHtml(t('usage_analytics.sessions_cache')), escapeHtml(rate(item.metrics.cache_hit_rate)));
        }
        rows += tooltipRowHtml(theme, escapeHtml(t('usage_analytics.sessions_cost')), escapeHtml(`${costText}${priceNote}`));
        return tooltipHtml(
          theme,
          rows,
          escapeHtml(`${dateFormatter.format(item.from_ms)} – ${dateFormatter.format(item.to_ms)}`)
        );
      },
    },
    xAxis: {
      type: 'time' as const,
      min: from - padding,
      max: to + padding,
      splitNumber: Math.min(5, Math.max(3, items.length)),
      minInterval: isDailyBucket ? 24 * 3_600_000 : isSubMinuteBucket ? 1000 : 60_000,
      axisLabel: {
        color: theme.surface.axisLabel,
        fontSize: 11,
        hideOverlap: true,
        formatter: (value: number) => {
          if (isDailyBucket) return tickDay.format(value);
          return crossesDay ? `${tickDay.format(value)}\n${tickTime.format(value)}` : tickTime.format(value);
        },
      },
      axisLine: { lineStyle: { color: theme.surface.axisLine } },
      axisTick: { show: false },
    },
    yAxis: {
      type: 'value' as const,
      minInterval: 1,
      axisLabel: { color: theme.surface.axisLabel, fontSize: 11 },
      splitLine: { lineStyle: { color: theme.surface.splitLine, type: 'dashed' as const } },
    },
    series: [
      {
        name: t('usage_analytics.sessions_success'),
        type: 'bar' as const,
        stack: 'requests',
        barMaxWidth: items.length <= 2 ? 28 : 18,
        itemStyle: {
          color: theme.axisColors.requests,
        },
        data: successData,
      },
      ...(hasFailures
        ? [
            {
              name: t('usage_analytics.sessions_failed'),
              type: 'bar' as const,
              stack: 'requests',
              barMaxWidth: items.length <= 2 ? 28 : 18,
              itemStyle: {
                color: theme.healthColors.failure,
                borderRadius: [4, 4, 0, 0],
              },
              data: failedData,
            },
          ]
        : []),
    ],
    };
  }, [bucketMS, firstMS, i18n.language, items, lastMS, t, theme]);

  return (
    <EChartsView
      option={option}
      ariaLabel={t('usage_analytics.sessions_section_timeline')}
      style={SESSION_TIMELINE_CHART_STYLE}
    />
  );
}
