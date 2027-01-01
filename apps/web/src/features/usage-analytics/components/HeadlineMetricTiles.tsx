import { useId, type ReactNode } from 'react';
import { useTranslation } from 'react-i18next';
import type { MetricSummaryCardAccent } from '@/components/common/MetricSummaryCard';
import { ModelPriceAttentionLink } from '@/features/model-price-attention';
import type {
  AnalyticsComparisonMetric,
  AnalyticsCubeCompareMode,
  AnalyticsCubeWindow,
} from '@/services/api/usageService';
import { UNAVAILABLE_COST_DISPLAY, formatCompactNumber, formatDurationMs } from '@/utils/usage';
import {
  formatPartialPricingPercent,
  formatUsageUsd,
  type CubeHeadlineMetrics,
} from '../model/cubePivot';
import type { UsageCubeMetricKey, UsageTokenAnatomyScope } from '../model/types';
import styles from '../UsageAnalyticsPage.module.scss';

export interface TopCostModelSummary {
  label: string;
  sharePct: number;
}

export interface LatencyBucketRangeSummary {
  minMs: number;
  maxMs: number;
  bucketCount: number;
}

export interface HeadlineMetricTilesProps {
  metrics: CubeHeadlineMetrics;
  activeMetric: UsageCubeMetricKey;
  onSelectMetric: (metric: UsageCubeMetricKey) => void;
  compareEnabled: boolean;
  compareMode?: AnalyticsCubeCompareMode;
  comparisonWindow?: AnalyticsCubeWindow | null;
  tokenScope?: UsageTokenAnatomyScope;
  isFiltered: boolean;
  topCostModel?: TopCostModelSummary | null;
  latencyBucketRange?: LatencyBucketRangeSummary | null;
  sparklines?: Partial<Record<UsageCubeMetricKey, Array<number | null>>>;
}

const clampPct = (value: number): number =>
  Number.isFinite(value) ? Math.min(100, Math.max(0, value)) : 0;

const renderStatPair = (text: string, value: string, valueClassName?: string): ReactNode => {
  const idx = value ? text.indexOf(value) : -1;
  if (idx === -1) {
    return <span className={styles.headlineStatLabel}>{text}</span>;
  }
  const prefix = text.slice(0, idx);
  const suffix = text.slice(idx + value.length);
  return (
    <>
      {prefix ? <span className={styles.headlineStatLabel}>{prefix}</span> : null}
      <span className={[styles.headlineStatNum, valueClassName ?? ''].filter(Boolean).join(' ')}>
        {value}
      </span>
      {suffix ? <span className={styles.headlineStatLabel}>{suffix}</span> : null}
    </>
  );
};

function formatCompactWindowDate(ms: number): string {
  const d = new Date(ms);
  if (Number.isNaN(d.getTime())) return '';
  const pad = (n: number) => String(n).padStart(2, '0');
  return `${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

function TileSparkline({
  id,
  points,
  scaleMode,
}: {
  id: string;
  points: Array<number | null>;
  scaleMode: 'zero-floor' | 'band';
}) {
  const validEntries = points
    .map((v, idx) => (v !== null && Number.isFinite(v) ? ([idx, v] as const) : null))
    .filter((entry): entry is readonly [number, number] => entry !== null);
  if (validEntries.length < 2 || points.length < 2) return null;

  const width = 80;
  const height = 26;
  const padX = 2.5;
  const padTop = 3;
  const padBottom = 3;
  const innerW = width - padX * 2;
  const innerH = height - padTop - padBottom;

  const values = validEntries.map(([, v]) => v);
  const rawMin = Math.min(...values);
  const rawMax = Math.max(...values);

  let scaleMin: number;
  let scaleMax: number;
  if (scaleMode === 'band') {
    const mean = values.reduce((sum, v) => sum + v, 0) / values.length;
    const halfBand = Math.max((rawMax - rawMin) / 2, Math.abs(mean) * 0.25, 1);
    scaleMin = Math.max(0, mean - halfBand);
    scaleMax = mean + halfBand;
  } else {
    scaleMin = Math.min(0, rawMin);
    scaleMax = rawMax > scaleMin ? rawMax * 1.06 : scaleMin + 1;
  }
  const span = scaleMax - scaleMin;

  const denom = Math.max(points.length - 1, 1);
  const segments: Array<Array<readonly [number, number]>> = [];
  let currentSeg: Array<readonly [number, number]> = [];
  for (let idx = 0; idx < points.length; idx += 1) {
    const v = points[idx];
    if (v === null || !Number.isFinite(v)) {
      if (currentSeg.length > 0) {
        segments.push(currentSeg);
        currentSeg = [];
      }
      continue;
    }
    const x = padX + (idx / denom) * innerW;
    const norm = span > 0 ? Math.min(1, Math.max(0, (v - scaleMin) / span)) : 0.5;
    const y = padTop + (1 - norm) * innerH;
    currentSeg.push([Number(x.toFixed(1)), Number(y.toFixed(1))] as const);
  }
  if (currentSeg.length > 0) {
    segments.push(currentSeg);
  }
  const paths: string[] = [];
  const areas: string[] = [];
  const soloDots: Array<readonly [number, number]> = [];
  for (const seg of segments) {
    if (seg.length === 1) {
      soloDots.push(seg[0]);
      continue;
    }
    const linePath = seg.map(([x, y], idx) => `${idx === 0 ? 'M' : 'L'}${x} ${y}`).join(' ');
    const firstX = seg[0][0];
    const lastX = seg[seg.length - 1][0];
    paths.push(linePath);
    areas.push(`${linePath} L${lastX} ${height} L${firstX} ${height} Z`);
  }
  const lastSeg = segments[segments.length - 1];
  const [lastX, lastY] = lastSeg[lastSeg.length - 1];
  const gradId = `headline-spark-${id}`;
  return (
    <svg
      className={styles.headlineSparkline}
      viewBox={`0 0 ${width} ${height}`}
      preserveAspectRatio="none"
      aria-hidden="true"
    >
      <defs>
        <linearGradient id={gradId} x1="0" y1="0" x2="0" y2="1">
          <stop offset="0%" stopColor="currentColor" stopOpacity="0.2" />
          <stop offset="100%" stopColor="currentColor" stopOpacity="0.01" />
        </linearGradient>
      </defs>
      {areas.map((d, idx) => (
        <path key={`a-${idx}`} d={d} fill={`url(#${gradId})`} />
      ))}
      {paths.map((d, idx) => (
        <path
          key={`l-${idx}`}
          d={d}
          fill="none"
          stroke="currentColor"
          strokeWidth="1.5"
          strokeLinecap="round"
          strokeLinejoin="round"
          vectorEffect="non-scaling-stroke"
        />
      ))}
      {soloDots.map(([cx, cy], idx) => (
        <circle key={`d-${idx}`} cx={cx} cy={cy} r="1.5" fill="currentColor" />
      ))}
      <circle cx={lastX} cy={lastY} r="2" fill="currentColor" />
    </svg>
  );
}

interface TileSpec {
  key: UsageCubeMetricKey;
  label: string;
  accent: MetricSummaryCardAccent;
  value: string;
  exactValue?: string;
  headerAccessory?: ReactNode;
  footerLeft: ReactNode;
  footerLeftTitle?: string;
  footerRight?: ReactNode;
  delta?: AnalyticsComparisonMetric;
  disabled?: boolean;
  sparkPoints?: Array<number | null>;
  sparkScaleMode?: 'zero-floor' | 'band';
}

export function HeadlineMetricTiles({
  metrics,
  activeMetric,
  onSelectMetric,
  compareEnabled,
  compareMode,
  comparisonWindow,
  tokenScope = 'all',
  isFiltered,
  topCostModel,
  latencyBucketRange,
  sparklines,
}: HeadlineMetricTilesProps) {
  const { t } = useTranslation();
  const id = useId();

  const cost = metrics.pricingUnavailable || metrics.pricedCalls === 0 ? null : metrics.costUsd;
  const partialPricing = cost !== null && metrics.isPartialPricing;
  const partialPct = formatPartialPricingPercent(metrics.pricedCalls, metrics.calls).replace(
    /%$/,
    ''
  );
  const showComparison = !isFiltered && compareEnabled && metrics.comparisonAvailable;

  const context = isFiltered
    ? t('usage_analytics.filtered_slice_note')
    : showComparison
      ? t(
          compareMode === 'same_time_previous_day'
            ? 'usage_analytics.vs_same_time_yesterday'
            : compareMode === 'same_time_previous_week'
              ? 'usage_analytics.vs_same_time_last_week'
              : 'usage_analytics.vs_previous_period'
        )
      : compareEnabled
        ? t('usage_analytics.current_window_only')
        : '';

  const comparisonWindowLabel =
    comparisonWindow && comparisonWindow.from_ms > 0 && comparisonWindow.to_ms > 0
      ? `${formatCompactWindowDate(comparisonWindow.from_ms)} – ${formatCompactWindowDate(
          comparisonWindow.to_ms
        )}`
      : '';

  const formatMetricBaseline = (key: UsageCubeMetricKey, raw: number): string => {
    if (!Number.isFinite(raw)) return UNAVAILABLE_COST_DISPLAY;
    if (key === 'cost') return formatUsageUsd(raw);
    if (key === 'latency') return formatDurationMs(raw);
    return formatCompactNumber(raw);
  };

  const formatDeltaInfo = (
    key: UsageCubeMetricKey,
    metric: AnalyticsComparisonMetric
  ): {
    text: string;
    arrow: 'up' | 'down' | null;
    tone: 'positive' | 'caution' | 'up' | 'down' | 'neutral';
    tooltip: string;
  } | null => {
    if (metric.kind === 'unavailable') return null;

    const prevFormatted = formatMetricBaseline(key, metric.baseline ?? metric.previous);
    const baseTip = comparisonWindowLabel
      ? t('usage_analytics.comparison_previous_window', {
          value: prevFormatted,
          window: comparisonWindowLabel,
        })
      : t('usage_analytics.comparison_previous_value', { value: prevFormatted });

    if (metric.kind === 'new') {
      return {
        text: t('usage_analytics.comparison_new'),
        arrow: null,
        tone: 'up',
        tooltip: baseTip,
      };
    }
    if (metric.kind === 'noise') {
      return {
        text: t('usage_analytics.comparison_noise'),
        arrow: null,
        tone: 'neutral',
        tooltip: baseTip,
      };
    }
    if (metric.kind === 'normal' && metric.delta_pct !== null && Number.isFinite(metric.delta_pct)) {
      const pct = metric.delta_pct;
      const absText = `${Math.abs(pct).toFixed(1)}%`;
      const arrow = pct > 0.05 ? 'up' : pct < -0.05 ? 'down' : null;
      const tone =
        key === 'latency'
          ? pct < -0.05
            ? 'positive'
            : pct > 0.05
              ? 'caution'
              : 'neutral'
          : pct > 0.05
            ? 'up'
            : pct < -0.05
              ? 'down'
              : 'neutral';
      return {
        text: arrow ? absText : `${pct > 0 ? '+' : ''}${pct.toFixed(1)}%`,
        arrow,
        tone,
        tooltip: baseTip,
      };
    }
    return {
      text: UNAVAILABLE_COST_DISPLAY,
      arrow: null,
      tone: 'neutral',
      tooltip: baseTip,
    };
  };

  // Zone 1: Cost
  const avgCostText =
    cost !== null && metrics.pricedCalls > 0
      ? formatUsageUsd(cost / metrics.pricedCalls, { unitPrice: true })
      : '';
  const costHeaderAccessory = (
    <span className={styles.headlineHeaderAccessory}>
      {partialPricing ? (
        <span className={styles.partialPricingBadge} data-testid="partial-pricing-badge">
          {t('usage_analytics.partial_pricing_badge', { percent: partialPct })}
        </span>
      ) : avgCostText ? (
        <span className={styles.headlineHeaderMeta}>
          {renderStatPair(
            t('usage_analytics.headline_avg_per_call', { value: avgCostText }),
            avgCostText
          )}
        </span>
      ) : null}
      <ModelPriceAttentionLink variant="inline" />
    </span>
  );

  // Zone 2: Tokens (respects global tokenScope: all vs net)
  const avgTokensPerCall =
    metrics.calls > 0 ? Math.round(metrics.totalTokens / metrics.calls) : null;
  const avgTokensText = avgTokensPerCall !== null ? formatCompactNumber(avgTokensPerCall) : '';
  const inputCompact = formatCompactNumber(metrics.inputTokens);
  const outputCompact = formatCompactNumber(metrics.outputTokens);

  // Zone 3: Requests
  const hasCalls = metrics.calls > 0;
  const successPct = clampPct(metrics.successRate * 100);
  const isSuccessDanger = hasCalls && metrics.failedCalls > 0 && metrics.successRate < 0.8;
  const isSuccessWarn =
    hasCalls && metrics.failedCalls > 0 && metrics.successRate >= 0.8 && metrics.successRate < 0.95;
  const successToneClass = isSuccessDanger
    ? styles.headlineToneDanger
    : isSuccessWarn
      ? styles.headlineToneWarn
      : '';
  const successPctText = hasCalls ? `${successPct.toFixed(1)}%` : UNAVAILABLE_COST_DISPLAY;
  const successCallsText = formatCompactNumber(metrics.successCalls);
  const failedCallsText = formatCompactNumber(metrics.failedCalls);

  // Zone 4: Latency
  const hasBucketRange = Boolean(
    metrics.avgLatencyMs !== null &&
      latencyBucketRange &&
      latencyBucketRange.bucketCount >= 2 &&
      latencyBucketRange.maxMs > latencyBucketRange.minMs
  );
  const ttftValueText =
    metrics.avgTtftMs === null ? UNAVAILABLE_COST_DISPLAY : formatDurationMs(metrics.avgTtftMs);
  const peakBucketText =
    hasBucketRange && latencyBucketRange ? formatDurationMs(latencyBucketRange.maxMs) : '';
  const streamCallsText = metrics.streamCalls > 0 ? formatCompactNumber(metrics.streamCalls) : '';

  const tiles: TileSpec[] = [
    {
      key: 'cost',
      label: t('usage_analytics.metric_estimated_cost'),
      accent: 'amber',
      value: cost === null ? UNAVAILABLE_COST_DISPLAY : formatUsageUsd(cost),
      headerAccessory: costHeaderAccessory,
      footerLeft:
        cost === null ? (
          <span className={styles.headlineToneWarn}>
            {t('usage_analytics.pricing_unavailable_short')}
          </span>
        ) : topCostModel ? (
          renderStatPair(
            t('usage_analytics.headline_top_model', { name: topCostModel.label }),
            topCostModel.label
          )
        ) : (
          <span className={styles.headlineStatLabel}>{t('usage_analytics.col_cost_per_call')}</span>
        ),
      footerLeftTitle: cost !== null && topCostModel ? topCostModel.label : undefined,
      footerRight:
        cost === null ? undefined : topCostModel ? (
          <span className={styles.headlineStatNum}>{`${topCostModel.sharePct.toFixed(1)}%`}</span>
        ) : avgCostText ? (
          <span className={styles.headlineStatNum}>{avgCostText}</span>
        ) : undefined,
      delta: cost === null ? undefined : metrics.comparisons.costUsd,
      disabled: cost === null,
      sparkPoints: cost === null ? undefined : sparklines?.cost,
      sparkScaleMode: 'zero-floor',
    },
    {
      key: 'tokens',
      label:
        tokenScope === 'net'
          ? t('usage_analytics.metric_net_tokens')
          : t('usage_analytics.metric_total_tokens'),
      accent: 'teal',
      value: formatCompactNumber(metrics.totalTokens),
      exactValue: metrics.totalTokens.toLocaleString(),
      headerAccessory: (
        <span className={styles.headlineHeaderMeta}>
          {avgTokensText
            ? renderStatPair(
                t('usage_analytics.headline_avg_per_call', { value: avgTokensText }),
                avgTokensText
              )
            : UNAVAILABLE_COST_DISPLAY}
        </span>
      ),
      footerLeft: renderStatPair(
        t('usage_analytics.headline_input_short', { value: inputCompact }),
        inputCompact
      ),
      footerRight: renderStatPair(
        t('usage_analytics.headline_output_short', { value: outputCompact }),
        outputCompact
      ),
      delta: tokenScope === 'net' ? undefined : metrics.comparisons.totalTokens,
      sparkPoints: sparklines?.tokens,
      sparkScaleMode: 'zero-floor',
    },
    {
      key: 'calls',
      label: t('usage_analytics.metric_request_count'),
      accent: 'blue',
      value: formatCompactNumber(metrics.calls),
      exactValue: metrics.calls.toLocaleString(),
      headerAccessory: (
        <span className={styles.headlineHeaderMeta}>
          <span className={styles.headlineStatLabel}>{t('usage_analytics.col_success_rate')} </span>
          <span className={[styles.headlineStatNum, successToneClass].filter(Boolean).join(' ')}>
            {successPctText}
          </span>
        </span>
      ),
      footerLeft: renderStatPair(
        t('usage_analytics.telemetry_strip_success_count', { count: successCallsText }),
        successCallsText
      ),
      footerRight: renderStatPair(
        t('usage_analytics.telemetry_strip_failed_count', { count: failedCallsText }),
        failedCallsText,
        successToneClass || undefined
      ),
      delta: metrics.comparisons.calls,
      sparkPoints: sparklines?.calls,
      sparkScaleMode: 'zero-floor',
    },
    {
      key: 'latency',
      label: t('usage_analytics.metric_avg_latency'),
      accent: 'violet',
      value:
        metrics.avgLatencyMs === null
          ? UNAVAILABLE_COST_DISPLAY
          : formatDurationMs(metrics.avgLatencyMs),
      headerAccessory: (
        <span className={styles.headlineHeaderMeta}>
          {metrics.avgStreamTps === null ? (
            UNAVAILABLE_COST_DISPLAY
          ) : (
            <>
              <span className={styles.headlineStatNum}>{metrics.avgStreamTps.toFixed(1)}</span>
              <span className={styles.headlineStatLabel}> tok/s</span>
            </>
          )}
        </span>
      ),
      footerLeft: (
        <>
          <span className={styles.headlineStatLabel}>{t('usage_analytics.ttft_short')} </span>
          <span className={styles.headlineStatNum}>{ttftValueText}</span>
        </>
      ),
      footerRight: peakBucketText
        ? renderStatPair(
            t('usage_analytics.headline_peak_bucket', { value: peakBucketText }),
            peakBucketText
          )
        : streamCallsText
          ? renderStatPair(
              t('usage_analytics.headline_stream_calls', { count: streamCallsText }),
              streamCallsText
            )
          : undefined,
      delta: metrics.comparisons.avgLatencyMs,
      sparkPoints: sparklines?.latency,
      sparkScaleMode: 'band',
    },
  ];

  return (
    <div data-testid="headline-metric-tiles">
      <div className={styles.headlineMetricGrid}>
        {tiles.map((tile) => {
          const tileId = `${id}-${tile.key}`;
          const deltaInfo =
            showComparison && tile.delta ? formatDeltaInfo(tile.key, tile.delta) : null;
          const exactValue =
            tile.exactValue && tile.exactValue !== tile.value ? tile.exactValue : null;
          const validSparkCount =
            tile.sparkPoints?.filter((v) => v !== null && Number.isFinite(v)).length ?? 0;
          const hasSpark = validSparkCount >= 2;
          return (
            <div key={tile.key} className={styles.metricTileWrap} data-accent={tile.accent}>
              <button
                type="button"
                className={styles.metricTileButton}
                disabled={tile.disabled}
                aria-pressed={activeMetric === tile.key && !tile.disabled}
                aria-label={`${tile.label}: ${tile.exactValue ?? tile.value}`}
                aria-describedby={`${tileId}-footer${deltaInfo ? ` ${tileId}-delta` : ''}${
                  context ? ` ${id}-context` : ''
                }`}
                data-testid={`headline-tile-${tile.key}`}
                onClick={() => onSelectMetric(tile.key)}
              />
              <div className={styles.headlineTopGroup}>
                <div className={styles.headlineHeaderRow}>
                  <span className={styles.headlineLabel} data-metric-summary-label>
                    {tile.label}
                  </span>
                  {tile.headerAccessory}
                </div>
                <div className={styles.headlineValueRow}>
                  <strong
                    className={styles.headlineValue}
                    data-metric-summary-value
                    title={exactValue ?? undefined}
                  >
                    {tile.value}
                  </strong>
                  {hasSpark || deltaInfo ? (
                    <div className={styles.headlineValueAux}>
                      {deltaInfo ? (
                        <span
                          className={styles.headlineDeltaPill}
                          data-trend={deltaInfo.tone}
                          id={`${tileId}-delta`}
                          title={deltaInfo.tooltip}
                        >
                          {deltaInfo.arrow === 'up' ? (
                            <span className={styles.headlineDeltaArrow} aria-hidden="true">
                              ↑
                            </span>
                          ) : deltaInfo.arrow === 'down' ? (
                            <span className={styles.headlineDeltaArrow} aria-hidden="true">
                              ↓
                            </span>
                          ) : null}
                          <span>{deltaInfo.text}</span>
                        </span>
                      ) : null}
                      {hasSpark && tile.sparkPoints ? (
                        <TileSparkline
                          id={`${tileId}-spark`}
                          points={tile.sparkPoints}
                          scaleMode={tile.sparkScaleMode ?? 'zero-floor'}
                        />
                      ) : null}
                    </div>
                  ) : null}
                </div>
              </div>
              {exactValue ? (
                <span className={styles.headlineExactValue} aria-hidden="true">
                  {exactValue}
                </span>
              ) : null}
              <div className={styles.headlineFooterRow} id={`${tileId}-footer`}>
                <span className={styles.headlineFooterLeft} title={tile.footerLeftTitle}>
                  {tile.footerLeft}
                </span>
                {tile.footerRight ? (
                  <span className={styles.headlineFooterRight}>{tile.footerRight}</span>
                ) : null}
              </div>
            </div>
          );
        })}
      </div>
      {context ? (
        <div className={styles.headlineContext} id={`${id}-context`}>
          {context}
          {showComparison && comparisonWindowLabel ? ` · ${comparisonWindowLabel}` : ''}
        </div>
      ) : null}
    </div>
  );
}
