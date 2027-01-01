import { useMemo, useState } from 'react';
import { useNavigate } from 'react-router-dom';
import { useTranslation } from 'react-i18next';
import type { ComposeOption } from 'echarts/core';
import type { BarSeriesOption } from 'echarts/charts';
import type {
  GridComponentOption,
  LegendComponentOption,
  TooltipComponentOption,
} from 'echarts/components';
import { EChartsView } from '@/components/charts/EChartsView';
import { Button } from '@/components/ui/Button';
import { EmptyState } from '@/components/ui/EmptyState';
import { IconChevronRight } from '@/components/ui/icons';
import {
  ANALYTICS_TELEMETRY_FAILURE_LANES,
  type AnalyticsFailureGroup,
  type AnalyticsTelemetryBucket,
  type AnalyticsTelemetryFailureLane,
} from '@/services/api/usageService';
import { useThemeStore } from '@/stores';
import { getDataPalette } from '@/utils/dataPalette';
import { formatCompactNumber, UNAVAILABLE_COST_DISPLAY } from '@/utils/usage';
import {
  escapeHtml,
  getTooltipOption,
  tooltipHtml,
  tooltipRowHtml,
  useUsageChartTheme,
} from '../charts/chartTheme';
import {
  applyCredentialDrillFilters,
  buildMonitoringDetailUrl,
  canDrillToMonitoring,
  type MonitoringDetailUrlFilters,
} from '../model/drilldown';
import { formatLocalBucketLabel, formatLocalDateTime, resolveCredentialMetadata } from '../model/filters';
import type {
  UsageAnalyticsFiltersState,
  UsageAnalyticsRangeBounds,
  UsageAnalyticsResolvedGranularity,
  UsageCredentialDisplayContext,
} from '../model/types';
import { AnalyticsEntityIcon } from './AnalyticsEntityIcon';
import styles from '../UsageAnalyticsPage.module.scss';
import panelStyles from './PerformancePanels.module.scss';

const STABILITY_FAILURE_LANES = ANALYTICS_TELEMETRY_FAILURE_LANES;
type StabilityFailureLane = AnalyticsTelemetryFailureLane;

const DEFAULT_FAILURE_LIMIT = 10;
const MAX_VISIBLE_REASON_CHIPS = 3;

type ReasonTone = 'danger' | 'warn' | 'canceled' | 'neutral';

interface ReasonPillEntry {
  key: string;
  label: string;
  count: number;
  tone: ReasonTone;
  tooltip: string;
}

const classifyStatusTone = (code: string): ReasonTone => {
  const normalized = code.trim();
  if (normalized === '429') return 'warn';
  if (normalized === '499') return 'canceled';
  if (/^5\d{2}$/.test(normalized)) return 'danger';
  return 'neutral';
};

const classifyFailCodeTone = (code: string): ReasonTone => {
  const normalized = code.trim().toLowerCase();
  if (normalized.includes('429') || normalized.includes('rate_limit')) return 'warn';
  if (normalized.includes('499') || normalized.includes('cancel') || normalized.includes('abort')) {
    return 'canceled';
  }
  if (
    normalized.includes('5xx') ||
    normalized.includes('gateway') ||
    normalized.includes('upstream') ||
    normalized.includes('server') ||
    normalized.includes('timeout')
  ) {
    return 'danger';
  }
  return 'neutral';
};

const REASON_TONE_CLASS: Record<ReasonTone, string> = {
  danger: panelStyles.reasonChipDanger,
  warn: panelStyles.reasonChipWarn,
  canceled: panelStyles.reasonChipCanceled,
  neutral: panelStyles.reasonChipNeutral,
};

const pad2 = (value: number): string => String(value).padStart(2, '0');

const formatCompactDateTime = (timestampMs: number): string => {
  const date = new Date(timestampMs);
  return `${pad2(date.getMonth() + 1)}/${pad2(date.getDate())} ${pad2(date.getHours())}:${pad2(date.getMinutes())}`;
};

type StabilityChartOption = ComposeOption<
  BarSeriesOption | GridComponentOption | TooltipComponentOption | LegendComponentOption
>;

const readAxisSeriesItem = (
  raw: unknown
): { axisValueLabel?: string; seriesName?: string; value?: number } => {
  if (!raw || typeof raw !== 'object') return {};
  return {
    axisValueLabel:
      'axisValueLabel' in raw && typeof raw.axisValueLabel === 'string'
        ? raw.axisValueLabel
        : undefined,
    seriesName:
      'seriesName' in raw && typeof raw.seriesName === 'string' ? raw.seriesName : undefined,
    value: 'value' in raw && typeof raw.value === 'number' ? raw.value : undefined,
  };
};

export interface StabilityLanesPanelProps {
  buckets: AnalyticsTelemetryBucket[];
  failureGroups: AnalyticsFailureGroup[];
  granularity: UsageAnalyticsResolvedGranularity;
  bounds: UsageAnalyticsRangeBounds | null;
  activeFilters: UsageAnalyticsFiltersState;
  credentialDisplayContext?: UsageCredentialDisplayContext;
  drilldownsDisabled?: boolean;
}

export function StabilityLanesPanel({
  buckets,
  failureGroups,
  granularity,
  bounds,
  activeFilters,
  credentialDisplayContext,
  drilldownsDisabled = false,
}: StabilityLanesPanelProps) {
  const { t, i18n } = useTranslation();
  const navigate = useNavigate();
  const chartTheme = useUsageChartTheme();
  const resolvedTheme = useThemeStore((state) => state.resolvedTheme);
  const palette = getDataPalette(resolvedTheme);
  const [expanded, setExpanded] = useState(false);
  const [expandedReasonRows, setExpandedReasonRows] = useState<Record<string, boolean>>({});
  const [enabledLanes, setEnabledLanes] = useState<Record<StabilityFailureLane, boolean>>({
    rate_limit_429: true,
    upstream_5xx: true,
    stream_truncated: true,
    force_cooldown: true,
    client_canceled_499: true,
    other_failed: true,
  });

  const laneDefinitions = useMemo(
    () => [
      {
        id: 'rate_limit_429' as const,
        label: t('usage_analytics.telemetry_lane_429'),
        color: palette.amber,
      },
      {
        id: 'upstream_5xx' as const,
        label: t('usage_analytics.telemetry_lane_5xx'),
        color: palette.red,
      },
      {
        id: 'stream_truncated' as const,
        label: t('usage_analytics.telemetry_lane_stream_truncated'),
        color: palette.violet,
      },
      {
        id: 'force_cooldown' as const,
        label: t('usage_analytics.telemetry_lane_force_cooldown'),
        color: palette.blue,
      },
      {
        id: 'client_canceled_499' as const,
        label: t('usage_analytics.telemetry_lane_499'),
        color: palette.cyan,
      },
      {
        id: 'other_failed' as const,
        label: t('usage_analytics.telemetry_lane_other_failed'),
        color: resolvedTheme === 'dark' ? palette.slate : palette.slateMuted,
      },
    ],
    [
      palette.amber,
      palette.blue,
      palette.cyan,
      palette.red,
      palette.slate,
      palette.slateMuted,
      palette.violet,
      resolvedTheme,
      t,
    ]
  );

  const laneTotals = useMemo(() => {
    const totals: Record<StabilityFailureLane, number> = {
      rate_limit_429: 0,
      upstream_5xx: 0,
      stream_truncated: 0,
      force_cooldown: 0,
      client_canceled_499: 0,
      other_failed: 0,
    };
    for (const bucket of buckets) {
      totals.rate_limit_429 += bucket.rate_limit_429;
      totals.upstream_5xx += bucket.upstream_5xx;
      totals.stream_truncated += bucket.stream_truncated;
      totals.force_cooldown += bucket.force_cooldown;
      totals.client_canceled_499 += bucket.client_canceled_499 ?? 0;
      totals.other_failed += bucket.other_failed;
    }
    return totals;
  }, [buckets]);

  const totalFailures = useMemo(
    () => STABILITY_FAILURE_LANES.reduce((sum, lane) => sum + laneTotals[lane], 0),
    [laneTotals]
  );

  const activeLanes = useMemo(
    () => laneDefinitions.filter((lane) => enabledLanes[lane.id]),
    [enabledLanes, laneDefinitions]
  );

  const { peakBucketIdx, peakBucketTotal, failureSummaryText } = useMemo(() => {
    if (buckets.length === 0 || totalFailures === 0) {
      return { peakBucketIdx: -1, peakBucketTotal: 0, failureSummaryText: null };
    }
    let bestIdx = -1;
    let bestVal = 0;
    for (let i = 0; i < buckets.length; i += 1) {
      const b = buckets[i];
      let sum = 0;
      for (const lane of activeLanes) {
        sum += lane.id === 'client_canceled_499' ? (b.client_canceled_499 ?? 0) : b[lane.id];
      }
      if (sum > bestVal) {
        bestVal = sum;
        bestIdx = i;
      }
    }
    const topCauses = laneDefinitions
      .map((lane) => ({ label: lane.label, count: laneTotals[lane.id] }))
      .filter((item) => item.count > 0)
      .sort((a, b) => b.count - a.count)
      .slice(0, 2)
      .map((item) => `${item.label} (${Math.round((item.count / totalFailures) * 100)}%)`)
      .join('、');
    const baseText = t('usage_analytics.telemetry_stability_summary', {
      total: formatCompactNumber(totalFailures),
      causes: topCauses || UNAVAILABLE_COST_DISPLAY,
    });
    if (bestIdx >= 0 && bestVal > 0 && buckets.length >= 2) {
      const peakBucket = buckets[bestIdx];
      const peakTime =
        granularity === 'day'
          ? formatLocalBucketLabel(peakBucket.bucket_ms, 'day')
          : `${pad2(new Date(peakBucket.bucket_ms).getHours())}:00`;
      const peakText = t('usage_analytics.telemetry_stability_summary_peak', {
        time: peakTime,
        count: formatCompactNumber(bestVal),
      });
      return {
        peakBucketIdx: bestIdx,
        peakBucketTotal: bestVal,
        failureSummaryText: `${baseText} · ${peakText}`,
      };
    }
    return { peakBucketIdx: bestIdx, peakBucketTotal: bestVal, failureSummaryText: baseText };
  }, [activeLanes, buckets, granularity, laneDefinitions, laneTotals, t, totalFailures]);

  const chartOption = useMemo<StabilityChartOption>(() => {
    const labels = buckets.map((bucket) =>
      formatLocalBucketLabel(bucket.bucket_ms, granularity === 'day' ? 'day' : 'hour')
    );

    // Find the topmost active lane at peakBucketIdx so peak total label sits cleanly on the stacked top without extra series
    let peakTopLaneIdx = -1;
    if (peakBucketIdx >= 0 && peakBucketTotal > 0 && buckets.length >= 2) {
      const peakBucket = buckets[peakBucketIdx];
      for (let li = activeLanes.length - 1; li >= 0; li -= 1) {
        const lane = activeLanes[li];
        const val =
          lane.id === 'client_canceled_499'
            ? (peakBucket.client_canceled_499 ?? 0)
            : peakBucket[lane.id];
        if (val > 0) {
          peakTopLaneIdx = li;
          break;
        }
      }
    }

    return {
      animationDuration: 220,
      grid: { top: 28, right: 28, bottom: 20, left: 16, containLabel: true },
      tooltip: {
        ...getTooltipOption(chartTheme),
        trigger: 'axis',
        axisPointer: { type: 'shadow' },
        formatter: (params: unknown) => {
          const list = Array.isArray(params) ? params : params ? [params] : [];
          if (list.length === 0) return '';
          const first = readAxisSeriesItem(list[0]);
          let sum = 0;
          const rows = list
            .map((raw) => {
              const item = readAxisSeriesItem(raw);
              const val =
                typeof item.value === 'number' && Number.isFinite(item.value) ? item.value : 0;
              sum += val;
              if (val <= 0) return '';
              return tooltipRowHtml(
                chartTheme,
                escapeHtml(item.seriesName ?? ''),
                escapeHtml(formatCompactNumber(val))
              );
            })
            .filter(Boolean)
            .join('');
          const totalRow = tooltipRowHtml(
            chartTheme,
            escapeHtml(t('usage_analytics.metric_failure_count')),
            escapeHtml(formatCompactNumber(sum))
          );
          return tooltipHtml(chartTheme, `${rows}${totalRow}`, escapeHtml(first.axisValueLabel ?? ''));
        },
      },
      xAxis: {
        type: 'category',
        data: labels,
        axisLine: { lineStyle: { color: chartTheme.surface.axisLine } },
        axisLabel: { color: chartTheme.surface.axisLabel, fontSize: 11 },
      },
      yAxis: {
        type: 'value',
        minInterval: 1,
        splitLine: { lineStyle: { color: chartTheme.surface.splitLine } },
        axisLabel: {
          color: chartTheme.surface.axisLabel,
          fontSize: 11,
          formatter: (val: number) => formatCompactNumber(val),
        },
      },
      series: activeLanes.map((lane, laneIdx) => ({
        name: lane.label,
        type: 'bar',
        stack: 'failures',
        barMaxWidth: 30,
        itemStyle: { color: lane.color },
        data: buckets.map((bucket, bucketIdx) => {
          const val =
            lane.id === 'client_canceled_499' ? (bucket.client_canceled_499 ?? 0) : bucket[lane.id];
          if (laneIdx === peakTopLaneIdx && bucketIdx === peakBucketIdx) {
            return {
              value: val,
              label: {
                show: true,
                position: 'top' as const,
                distance: 4,
                formatter: formatCompactNumber(peakBucketTotal),
                fontSize: 11,
                fontWeight: 600,
                color: chartTheme.surface.tooltipText,
              },
            };
          }
          return val;
        }),
      })),
    };
  }, [activeLanes, buckets, chartTheme, granularity, peakBucketIdx, peakBucketTotal, t]);
  const toggleLane = (laneId: StabilityFailureLane) => {
    setEnabledLanes((prev) => ({ ...prev, [laneId]: !prev[laneId] }));
  };

  const visibleFailureGroups = useMemo(
    () => (expanded ? failureGroups : failureGroups.slice(0, DEFAULT_FAILURE_LIMIT)),
    [expanded, failureGroups]
  );
  const hasMoreFailureGroups = failureGroups.length > DEFAULT_FAILURE_LIMIT;

  const buildFailureGroupDrillFilters = (group: AnalyticsFailureGroup): MonitoringDetailUrlFilters => {
    let next: MonitoringDetailUrlFilters = {
      model: activeFilters.model,
      provider: activeFilters.provider,
      apiKeyHash: activeFilters.apiKeyHash,
      apiKeyHashes: activeFilters.apiKeyHashes,
      apiKeyId: activeFilters.apiKeyId,
      authFile: activeFilters.authFile,
      status: 'failed',
      searchQuery: activeFilters.searchQuery,
      minLatencyMs: activeFilters.minLatencyMs,
      cacheStatus: activeFilters.cacheStatus,
      clientCategory: activeFilters.clientCategory,
    };
    if (activeFilters.credential !== 'all') {
      next = applyCredentialDrillFilters(next, activeFilters.credential, credentialDisplayContext);
    }
    if (group.model && group.model !== '-') {
      next.model = group.model;
    }
    if (group.provider && group.provider !== '-') {
      next.provider = group.provider;
    }
    if (group.credential && group.credential !== '-') {
      next = applyCredentialDrillFilters(next, group.credential, credentialDisplayContext);
    }
    const failCodes = Object.entries(group.fail_code_counts ?? {}).filter(
      ([code, count]) => code.trim() !== '' && code.trim() !== '-' && count > 0
    );
    if (failCodes.length === 1) {
      next.failCode = failCodes[0][0].trim();
    }
    return next;
  };

  return (
    <section className={styles.panelCard} data-testid="stability-lanes-panel">
      <div className={styles.panelHeader}>
        <div className={styles.panelTitleGroup}>
          <h3 className={styles.panelTitle}>{t('usage_analytics.telemetry_stability_title')}</h3>
        </div>

        <div className={styles.telemetryLaneChips} data-testid="stability-lane-chips">
          {laneDefinitions.map((lane) => {
            const active = enabledLanes[lane.id];
            const count = laneTotals[lane.id];
            const stateClass = !active
              ? panelStyles.laneChipOff
              : count === 0
                ? `${panelStyles.laneChipActive} ${panelStyles.laneChipZero}`
                : panelStyles.laneChipActive;
            return (
              <button
                key={lane.id}
                type="button"
                className={['toggle-chip', stateClass, styles.telemetryLaneChip]
                  .filter(Boolean)
                  .join(' ')}
                aria-pressed={active}
                data-testid={`stability-lane-chip-${lane.id}`}
                onClick={() => toggleLane(lane.id)}
              >
                <span
                  className={styles.telemetryLaneDot}
                  style={{ backgroundColor: lane.color }}
                  aria-hidden="true"
                />
                <span>{lane.label}</span>
                <strong>{formatCompactNumber(count)}</strong>
              </button>
            );
          })}
        </div>
      </div>

      {failureSummaryText ? (
        <div className={panelStyles.trendSummaryBar} data-testid="stability-summary-bar">
          <span
            className={`${panelStyles.trendSummaryDot} ${panelStyles.trendSummaryDotWarn}`}
            aria-hidden="true"
          />
          <span className={panelStyles.trendSummaryText}>{failureSummaryText}</span>
        </div>
      ) : null}

      {buckets.length === 0 || totalFailures === 0 ? (
        <EmptyState
          variant="canvas"
          title={t('usage_analytics.telemetry_stability_empty_title')}
          description={t('usage_analytics.telemetry_stability_empty_description')}
        />
      ) : activeLanes.length === 0 ? (
        <EmptyState
          variant="canvas"
          title={t('usage_analytics.telemetry_stability_no_lanes_title')}
          description={t('usage_analytics.telemetry_stability_no_lanes_description')}
        />
      ) : (
        <div className={styles.chartWrap} data-testid="stability-lanes-chart">
          <EChartsView
            option={chartOption}
            ariaLabel={t('usage_analytics.telemetry_stability_title')}
            style={{ width: '100%', height: '240px' }}
          />
        </div>
      )}

      {failureGroups.length > 0 ? (
        <>
          <div className={styles.tableWrap}>
            <table
              className={`${styles.comparisonTable} ${panelStyles.failureTable}`}
              data-testid="failure-groups-table"
            >
              <thead>
                <tr>
                  <th>{t('usage_analytics.telemetry_col_failure_target')}</th>
                  <th>{t('usage_analytics.telemetry_col_failure_share')}</th>
                  <th>{t('usage_analytics.telemetry_col_status_reason')}</th>
                  <th>{t('usage_analytics.telemetry_col_latest_time')}</th>
                  <th>{t('usage_analytics.telemetry_col_sample_summary')}</th>
                  <th className={panelStyles.colAction}>{t('usage_analytics.col_action')}</th>
                </tr>
              </thead>
              <tbody>
                {visibleFailureGroups.map((group, idx) => {
                  const drillFilters = buildFailureGroupDrillFilters(group);
                  const canDrill = Boolean(
                    !drilldownsDisabled && bounds && canDrillToMonitoring(drillFilters)
                  );
                  const credentialLabel =
                    group.credential && group.credential !== '-'
                      ? resolveCredentialMetadata(group.credential, credentialDisplayContext).label
                      : '';
                  const statusEntries = Object.entries(group.status_code_counts ?? {})
                    .filter(([code, count]) => code.trim() !== '' && count > 0)
                    .sort((a, b) => b[1] - a[1]);
                  const failCodeEntries = Object.entries(group.fail_code_counts ?? {})
                    .filter(([code, count]) => code.trim() !== '' && code.trim() !== '-' && count > 0)
                    .sort((a, b) => b[1] - a[1]);
                  const reasonPills: ReasonPillEntry[] = [
                    ...statusEntries.map(([code, count]) => {
                      const trimmed = code.trim();
                      const tone = classifyStatusTone(trimmed);
                      const labelPrefix =
                        trimmed === '429'
                          ? `HTTP 429 (${t('usage_analytics.telemetry_lane_429')})`
                          : trimmed === '499'
                            ? `HTTP 499 (${t('usage_analytics.telemetry_lane_499')})`
                            : /^\d{3}$/.test(trimmed)
                              ? `HTTP ${trimmed}`
                              : trimmed;
                      return {
                        key: `st-${trimmed}`,
                        label: trimmed,
                        count,
                        tone,
                        tooltip: `${labelPrefix} ×${formatCompactNumber(count)}`,
                      };
                    }),
                    ...failCodeEntries.map(([code, count]) => {
                      const trimmed = code.trim();
                      return {
                        key: `fc-${trimmed}`,
                        label: trimmed,
                        count,
                        tone: classifyFailCodeTone(trimmed),
                        tooltip: `${trimmed} ×${formatCompactNumber(count)}`,
                      };
                    }),
                  ];
                  const rowKey = `${group.model}-${group.provider}-${group.credential}-${idx}`;
                  const reasonsExpanded = Boolean(expandedReasonRows[rowKey]);
                  const hasOverflowReasons = reasonPills.length > MAX_VISIBLE_REASON_CHIPS;
                  const visibleReasonPills = reasonsExpanded
                    ? reasonPills
                    : reasonPills.slice(0, MAX_VISIBLE_REASON_CHIPS);
                  const hiddenReasonPills = hasOverflowReasons
                    ? reasonPills.slice(MAX_VISIBLE_REASON_CHIPS)
                    : [];
                  const overflowTooltip = hiddenReasonPills.map((item) => item.tooltip).join(' · ');
                  const modelLabel = group.model || UNAVAILABLE_COST_DISPLAY;
                  const providerLabel =
                    group.provider && group.provider !== '-' ? group.provider : '';
                  const targetSubline = [providerLabel, credentialLabel].filter(Boolean).join(' · ');
                  const fullTimeLabel =
                    group.latest_timestamp_ms > 0
                      ? formatLocalDateTime(group.latest_timestamp_ms, i18n.language || 'en-US')
                      : undefined;
                  const clampedShare = Math.min(100, Math.max(0, group.share_pct));

                  return (
                    <tr
                      key={`${group.model}-${group.provider}-${group.credential}-${idx}`}
                      data-testid={`failure-group-row-${idx}`}
                    >
                      <td title={[modelLabel, targetSubline].filter(Boolean).join(' · ')}>
                        <div className={panelStyles.failureTargetCell}>
                          <span className={panelStyles.failureTargetModel}>
                            <AnalyticsEntityIcon
                              candidates={[modelLabel, providerLabel]}
                              kind="model"
                              size={14}
                              className={panelStyles.entityBrandIcon}
                            />
                            <span className={panelStyles.entityNameEllipsis}>{modelLabel}</span>
                          </span>
                          {targetSubline ? (
                            <span className={panelStyles.failureTargetMeta}>{targetSubline}</span>
                          ) : null}
                        </div>
                      </td>
                      <td className={styles.numericCell}>
                        <div className={panelStyles.shareBarCell}>
                          <div className={panelStyles.shareBarTop}>
                            <span className={panelStyles.shareBarCount}>
                              {formatCompactNumber(group.calls)}
                            </span>
                            <span className={panelStyles.shareBarPct}>
                              {group.calls > 0
                                ? `${group.share_pct.toFixed(1)}%`
                                : UNAVAILABLE_COST_DISPLAY}
                            </span>
                          </div>
                          <div className={panelStyles.shareBarTrack} aria-hidden="true">
                            <span
                              className={panelStyles.shareBarFillDanger}
                              style={{ width: `${Math.max(4, clampedShare).toFixed(1)}%` }}
                            />
                          </div>
                        </div>
                      </td>
                      <td>
                        <div className={panelStyles.reasonTagList}>
                          {visibleReasonPills.map((entry) => (
                            <span
                              key={entry.key}
                              className={`${panelStyles.reasonChip} ${REASON_TONE_CLASS[entry.tone]}`}
                              data-tone={entry.tone}
                              title={entry.tooltip}
                            >
                              <span className={panelStyles.reasonChipDot} aria-hidden="true" />
                              <span className={panelStyles.reasonChipCode}>{entry.label}</span>
                              <span className={panelStyles.reasonChipCount}>
                                ×{formatCompactNumber(entry.count)}
                              </span>
                            </span>
                          ))}
                          {hasOverflowReasons ? (
                            <button
                              type="button"
                              className={`${panelStyles.reasonChip} ${panelStyles.reasonChipNeutral} ${panelStyles.reasonChipOverflow}`}
                              title={reasonsExpanded ? undefined : overflowTooltip}
                              aria-expanded={reasonsExpanded}
                              aria-label={
                                reasonsExpanded
                                  ? t('usage_analytics.collapse_action')
                                  : `${overflowTooltip}`
                              }
                              data-testid="failure-reason-overflow"
                              onClick={() =>
                                setExpandedReasonRows((prev) => ({
                                  ...prev,
                                  [rowKey]: !prev[rowKey],
                                }))
                              }
                            >
                              {reasonsExpanded
                                ? t('usage_analytics.collapse_action')
                                : `+${hiddenReasonPills.length}`}
                            </button>
                          ) : null}
                          {reasonPills.length === 0 ? UNAVAILABLE_COST_DISPLAY : null}
                        </div>
                      </td>
                      <td
                        className={`${styles.numericCell} ${panelStyles.colLatestTime}`}
                        title={fullTimeLabel}
                      >
                        {group.latest_timestamp_ms > 0
                          ? formatCompactDateTime(group.latest_timestamp_ms)
                          : UNAVAILABLE_COST_DISPLAY}
                      </td>
                      <td className={panelStyles.colSampleSummary}>
                        <span
                          className={panelStyles.summaryClamp}
                          title={group.sample_summary || ''}
                        >
                          {group.sample_summary || UNAVAILABLE_COST_DISPLAY}
                        </span>
                      </td>
                      <td className={panelStyles.colAction}>
                        <button
                          type="button"
                          className={panelStyles.matrixDrillTrigger}
                          disabled={!canDrill}
                          aria-label={t('usage_analytics.view_monitoring_details')}
                          title={t('usage_analytics.view_monitoring_details')}
                          data-testid={`failure-group-drill-${idx}`}
                          onClick={() => {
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
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
          {hasMoreFailureGroups ? (
            <div className={panelStyles.tableFooterToggle}>
              <Button
                type="button"
                variant="ghost"
                size="xs"
                data-testid="failure-groups-expand-toggle"
                onClick={() => setExpanded((prev) => !prev)}
              >
                {expanded
                  ? t('usage_analytics.telemetry_table_show_less', { limit: DEFAULT_FAILURE_LIMIT })
                  : t('usage_analytics.telemetry_table_show_more', { total: failureGroups.length })}
              </Button>
            </div>
          ) : null}
        </>
      ) : null}
    </section>
  );
}
