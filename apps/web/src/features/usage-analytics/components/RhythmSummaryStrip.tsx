import { useMemo } from 'react';
import { useTranslation } from 'react-i18next';
import type { MetricSummaryCardAccent } from '@/components/common/MetricSummaryCard';
import { Skeleton } from '@/components/ui/Skeleton';
import { UNAVAILABLE_COST_DISPLAY, formatCompactNumber } from '@/utils/usage';
import { formatUsageUsd } from '../model/cubePivot';
import { weekdayLabelKeys } from '../model/displayHelpers';
import {
  computeRhythmSummaryMetrics,
  type RhythmCoaxialBucket,
  type RhythmExtendedMetricKey,
} from '../model/rhythmModel';
import type { UsageHeatmapPoint, UsageSummaryMetrics } from '../model/types';
import styles from '../UsageAnalyticsPage.module.scss';

export interface RhythmSummaryStripProps {
  buckets: ReadonlyArray<RhythmCoaxialBucket>;
  legacySummary: Pick<
    UsageSummaryMetrics,
    'requestCount' | 'totalTokens' | 'failureCount' | 'estimatedCost'
  > | null;
  legacyHeatmap: ReadonlyArray<UsageHeatmapPoint>;
  granularity: 'hour' | 'day' | 'week';
  pricingUnavailable: boolean;
  activeMetric: RhythmExtendedMetricKey;
  onSelectMetric: (metric: RhythmExtendedMetricKey) => void;
  onSelectBucketMs?: (bucketMs: number) => void;
  loading?: boolean;
}

export function RhythmSummaryStrip({
  buckets,
  legacySummary,
  legacyHeatmap,
  granularity,
  pricingUnavailable,
  activeMetric,
  onSelectMetric,
  onSelectBucketMs,
  loading = false,
}: RhythmSummaryStripProps) {
  const { t } = useTranslation();
  const weekdays = weekdayLabelKeys.map((k) => t(k));
  const pending = loading;

  const cubeSummary = useMemo(
    () => computeRhythmSummaryMetrics(buckets, pricingUnavailable),
    [buckets, pricingUnavailable]
  );

  const hasCubeData = cubeSummary.totalCalls > 0 || cubeSummary.observedBucketCount > 0;
  // Legacy fallback when Cube buckets are absent (e.g., older mocks or Cube-less snapshot)
  const legacyPeakPoint = useMemo(() => {
    let best: UsageHeatmapPoint | null = null;
    for (const p of legacyHeatmap) {
      if (p.requestCount > 0 && (!best || p.requestCount > best.requestCount)) best = p;
    }
    return best;
  }, [legacyHeatmap]);

  const legacySpendPeak = useMemo(() => {
    let best: UsageHeatmapPoint | null = null;
    for (const p of legacyHeatmap) {
      if (p.estimatedCost > 0 && (!best || p.estimatedCost > best.estimatedCost)) best = p;
    }
    return best;
  }, [legacyHeatmap]);

  const legacyActiveSlots = useMemo(
    () => legacyHeatmap.filter((p) => p.requestCount > 0).length,
    [legacyHeatmap]
  );

  const legacyRiskSlots = useMemo(
    () => legacyHeatmap.filter((p) => p.failureCount > 0).length,
    [legacyHeatmap]
  );

  const totalCalls = hasCubeData ? cubeSummary.totalCalls : (legacySummary?.requestCount ?? 0);
  const totalTokens = hasCubeData ? cubeSummary.totalTokens : (legacySummary?.totalTokens ?? 0);
  const totalFailed = hasCubeData ? cubeSummary.totalFailedCalls : (legacySummary?.failureCount ?? 0);
  const legacyEstimatedCost = legacySummary?.estimatedCost ?? 0;
  const totalCostUsd = hasCubeData
    ? cubeSummary.totalCostUsd
    : !pricingUnavailable && legacyEstimatedCost > 0
      ? legacyEstimatedCost
      : null;

  const peakWindowLabel = hasCubeData
    ? (cubeSummary.peakCallsBucket?.label ?? UNAVAILABLE_COST_DISPLAY)
    : legacyPeakPoint
      ? `${weekdays[legacyPeakPoint.weekday] ?? ''} ${String(legacyPeakPoint.hour).padStart(2, '0')}:00`
      : UNAVAILABLE_COST_DISPLAY;

  const peakCallsCount = hasCubeData
    ? (cubeSummary.peakCallsBucket?.calls ?? 0)
    : (legacyPeakPoint?.requestCount ?? 0);

  const peakCallsShare = hasCubeData
    ? cubeSummary.peakCallsSharePct
    : totalCalls > 0 && legacyPeakPoint
      ? (legacyPeakPoint.requestCount / totalCalls) * 100
      : 0;

  const avgCalls = hasCubeData
    ? cubeSummary.avgCallsPerActiveBucket
    : legacyActiveSlots > 0
      ? totalCalls / legacyActiveSlots
      : 0;

  const activeSlots = hasCubeData ? cubeSummary.activeBucketCount : legacyActiveSlots;
  const observedSlots = hasCubeData
    ? cubeSummary.observedBucketCount
    : Math.max(legacyHeatmap.length, legacyActiveSlots);
  const idleSlots = hasCubeData
    ? cubeSummary.idleBucketCount
    : Math.max(0, observedSlots - activeSlots);

  const useSpendBasis =
    !pricingUnavailable &&
    (hasCubeData ? cubeSummary.peakSpendBucket !== null : legacySpendPeak !== null);

  const spendTileValue = useSpendBasis
    ? hasCubeData
      ? formatUsageUsd(cubeSummary.peakSpendBucket?.costUsd ?? 0)
      : formatUsageUsd(legacySpendPeak?.estimatedCost ?? 0)
    : hasCubeData && cubeSummary.peakTokensBucket
      ? formatCompactNumber(cubeSummary.peakTokensBucket.totalTokens)
      : totalTokens > 0
        ? formatCompactNumber(totalTokens)
        : UNAVAILABLE_COST_DISPLAY;

  const spendPeakLabel = useSpendBasis
    ? hasCubeData
      ? (cubeSummary.peakSpendBucket?.label ?? '')
      : legacySpendPeak
        ? `${weekdays[legacySpendPeak.weekday] ?? ''} ${String(legacySpendPeak.hour).padStart(2, '0')}:00`
        : ''
    : hasCubeData
      ? (cubeSummary.peakTokensBucket?.label ?? '')
      : '';

  const spendSharePct = useSpendBasis
    ? hasCubeData
      ? cubeSummary.peakSpendSharePct
      : totalCostUsd && legacySpendPeak
        ? (legacySpendPeak.estimatedCost / totalCostUsd) * 100
        : 0
    : hasCubeData
      ? cubeSummary.peakTokensSharePct
      : 0;

  const abnormalCount = hasCubeData
    ? cubeSummary.degradedBucketCount + cubeSummary.allFailedBucketCount
    : legacyRiskSlots;
  const worstFailureRate = hasCubeData
    ? (cubeSummary.worstFailureBucket?.failureRate ?? 0)
    : legacyHeatmap.reduce(
        (max, p) => (p.requestCount > 0 ? Math.max(max, p.failureCount / p.requestCount) : max),
        0
      );
  const hasSevereFailure =
    (hasCubeData && cubeSummary.allFailedBucketCount > 0) || worstFailureRate >= 0.05;
  const successRatePct =
    totalCalls > 0 ? Math.max(0, Math.min(100, ((totalCalls - totalFailed) / totalCalls) * 100)) : null;

  const granularityUnit = t(`usage_analytics.rhythm_unit_${granularity}`);

  interface StripTile {
    key: string;
    label: string;
    value: string;
    accent: MetricSummaryCardAccent;
    active: boolean;
    headerRight?: string;
    footerLeft: string;
    footerRight?: string;
    onClick: () => void;
  }

  const tiles: StripTile[] = [
    {
      key: 'peak',
      label: t('usage_analytics.rhythm_kpi_peak_window'),
      value: peakWindowLabel,
      accent: 'blue',
      active: activeMetric === 'requestCount',
      headerRight:
        peakCallsCount > 0
          ? `${formatCompactNumber(peakCallsCount)} ${t('usage_analytics.calls_unit_short')}`
          : undefined,
      footerLeft: `${t('usage_analytics.metric_request_count')} ${formatCompactNumber(totalCalls)}`,
      footerRight:
        avgCalls > 0
          ? t('usage_analytics.rhythm_kpi_avg_per_bucket', {
              value: formatCompactNumber(Math.round(avgCalls)),
              unit: granularityUnit,
            })
          : peakCallsShare > 0
            ? `${peakCallsShare.toFixed(1)}%`
            : undefined,
      onClick: () => {
        onSelectMetric('requestCount');
        if (cubeSummary.peakCallsBucket && onSelectBucketMs) {
          onSelectBucketMs(cubeSummary.peakCallsBucket.bucketMs);
        }
      },
    },
    {
      key: 'coverage',
      label: t('usage_analytics.rhythm_kpi_active_coverage'),
      value:
        observedSlots > 0
          ? t('usage_analytics.rhythm_kpi_slots_ratio', { active: activeSlots, total: observedSlots })
          : UNAVAILABLE_COST_DISPLAY,
      accent: 'teal',
      active: useSpendBasis && activeMetric === 'totalTokens',
      headerRight: t(`usage_analytics.granularity_${granularity}`),
      footerLeft: `${t('usage_analytics.metric_total_tokens')} ${formatCompactNumber(totalTokens)}`,
      footerRight:
        idleSlots > 0
          ? t('usage_analytics.rhythm_kpi_idle_slots', { count: idleSlots })
          : observedSlots > 0
            ? t('usage_analytics.rhythm_kpi_observed_slots', { total: observedSlots })
            : undefined,
      onClick: () => {
        onSelectMetric('totalTokens');
      },
    },
    {
      key: 'spend',
      label: useSpendBasis
        ? t('usage_analytics.rhythm_kpi_peak_spend')
        : t('usage_analytics.rhythm_kpi_peak_tokens'),
      value: spendTileValue,
      accent: 'amber',
      active: useSpendBasis ? activeMetric === 'estimatedCost' : activeMetric === 'totalTokens',
      headerRight: spendPeakLabel || undefined,
      footerLeft: useSpendBasis
        ? `${t('usage_analytics.rhythm_metric_spend_label')} ${totalCostUsd !== null ? formatUsageUsd(totalCostUsd) : UNAVAILABLE_COST_DISPLAY}`
        : `${t('usage_analytics.metric_total_tokens')} ${formatCompactNumber(totalTokens)}`,
      footerRight:
        spendSharePct > 0
          ? t('usage_analytics.rhythm_kpi_share_pct', { pct: spendSharePct.toFixed(1) })
          : undefined,
      onClick: () => {
        onSelectMetric(useSpendBasis ? 'estimatedCost' : 'totalTokens');
        const target = useSpendBasis ? cubeSummary.peakSpendBucket : cubeSummary.peakTokensBucket;
        if (target && onSelectBucketMs) {
          onSelectBucketMs(target.bucketMs);
        }
      },
    },
    {
      key: 'health',
      label: t('usage_analytics.rhythm_kpi_window_health'),
      value:
        totalCalls === 0
          ? UNAVAILABLE_COST_DISPLAY
          : abnormalCount === 0
            ? t('usage_analytics.rhythm_kpi_all_healthy')
            : hasSevereFailure
              ? t('usage_analytics.rhythm_kpi_abnormal_slots', { count: abnormalCount })
              : t('usage_analytics.rhythm_kpi_minor_failure_slots', { count: abnormalCount }),
      accent: abnormalCount === 0 ? 'green' : hasSevereFailure ? 'red' : 'amber',
      active: activeMetric === 'failureRate' || activeMetric === 'failureCount',
      headerRight:
        successRatePct !== null
          ? `${t('usage_analytics.success_rate')} ${successRatePct.toFixed(1)}%`
          : undefined,
      footerLeft:
        totalFailed > 0
          ? `${t('usage_analytics.metric_failure_count')} ${formatCompactNumber(totalFailed)}`
          : t('usage_analytics.rhythm_kpi_zero_failures'),
      footerRight:
        cubeSummary.worstFailureBucket && cubeSummary.worstFailureBucket.failedCalls > 0
          ? t('usage_analytics.rhythm_kpi_worst_slot', {
              label: cubeSummary.worstFailureBucket.label,
              rate: `${(cubeSummary.worstFailureBucket.failureRate * 100).toFixed(1)}%`,
            })
          : undefined,
      onClick: () => {
        onSelectMetric('failureRate');
        if (
          cubeSummary.worstFailureBucket &&
          cubeSummary.worstFailureBucket.failedCalls > 0 &&
          onSelectBucketMs
        ) {
          onSelectBucketMs(cubeSummary.worstFailureBucket.bucketMs);
        }
      },
    },
  ];


  return (
    <div
      className={styles.insightsOverview}
      data-testid="rhythm-summary-strip"
      aria-busy={pending || undefined}
    >
      <div className={styles.headlineMetricGrid}>
        {tiles.map((tile) => (
          <div
            key={tile.key}
            className={styles.metricTileWrap}
            data-accent={tile.accent}
          >
            {!pending ? (
              <button
                type="button"
                className={styles.metricTileButton}
                aria-pressed={tile.active}
                aria-label={`${tile.label}: ${tile.value}`}
                data-testid={`rhythm-kpi-${tile.key}`}
                onClick={tile.onClick}
              />
            ) : null}
            <div className={styles.headlineTopGroup}>
              <div className={styles.headlineHeaderRow}>
                <span className={styles.headlineLabel} data-metric-summary-label>
                  {pending && tile.key === 'spend'
                    ? t('usage_analytics.rhythm_kpi_peak_spend')
                    : tile.label}
                </span>
                {!pending && tile.headerRight ? (
                  <span className={styles.headlineHeaderMeta}>{tile.headerRight}</span>
                ) : null}
              </div>
              <div className={styles.headlineValueRow}>
                {pending ? (
                  <Skeleton width="64%" height="1.725rem" />
                ) : (
                  <strong className={styles.headlineValue} data-metric-summary-value>
                    {tile.value}
                  </strong>
                )}
              </div>
            </div>
            <div className={styles.headlineFooterRow}>
              {pending ? (
                <Skeleton width="48%" height="1.35em" />
              ) : (
                <>
                  <span className={styles.headlineFooterLeft}>{tile.footerLeft}</span>
                  {tile.footerRight ? (
                    <span className={styles.headlineFooterRight}>{tile.footerRight}</span>
                  ) : null}
                </>
              )}
            </div>
          </div>
        ))}
      </div>
    </div>
  );
}
