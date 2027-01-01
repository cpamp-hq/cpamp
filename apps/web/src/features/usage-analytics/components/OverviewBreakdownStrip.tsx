import { useMemo, useState, type CSSProperties } from 'react';
import { useTranslation } from 'react-i18next';
import { SegmentedTabs, type SegmentedTabItem } from '@/components/ui/SegmentedTabs';
import { UNAVAILABLE_COST_DISPLAY, formatCompactNumber, formatDurationMs } from '@/utils/usage';
import {
  formatUsageUsd,
  type CubeEntityRow,
  type CubeHeadlineMetrics,
  type CubeTokenAnatomy,
} from '../model/cubePivot';
import type { UsageCubeMetricKey, UsageTokenAnatomyScope } from '../model/types';
import type { LatencyBucketRangeSummary } from './HeadlineMetricTiles';
import { TokenAnatomyStrip } from './TokenAnatomyStrip';
import styles from '../UsageAnalyticsPage.module.scss';

type BreakdownDimension = 'model' | 'provider';

interface ShareSegment {
  key: string;
  label: string;
  value: number;
  share: number;
  isOther?: boolean;
  swatchClass: string;
}

export interface OverviewBreakdownStripProps {
  activeMetric: UsageCubeMetricKey;
  metrics: CubeHeadlineMetrics;
  anatomy: CubeTokenAnatomy;
  anatomyScope: UsageTokenAnatomyScope;
  onAnatomyScopeChange: (scope: UsageTokenAnatomyScope) => void;
  modelRows: CubeEntityRow[];
  providerRows: CubeEntityRow[];
  latencyBucketRange?: LatencyBucketRangeSummary | null;
  onOpenEfficiencyTab?: () => void;
}

const MAX_NAMED_SEGMENTS = 4;
const MAX_LATENCY_ITEMS = 5;

const SEGMENT_SWATCH_CLASSES = [
  styles.breakdownSeg0,
  styles.breakdownSeg1,
  styles.breakdownSeg2,
  styles.breakdownSeg3,
];

const LATENCY_DOT_CLASSES = [
  styles.breakdownSeg2, // slowest -> amber
  styles.breakdownSeg0, // blue
  styles.breakdownSeg3, // violet
  styles.breakdownSeg1, // teal
  styles.breakdownSegOther, // slate
];

function buildShareSegments(
  rows: CubeEntityRow[],
  getValue: (row: CubeEntityRow) => number,
  otherLabel: string
): { total: number; segments: ShareSegment[] } {
  const valid = rows
    .map((row) => ({ key: row.id, label: row.label, value: getValue(row) }))
    .filter((item) => Number.isFinite(item.value) && item.value > 0)
    .sort((a, b) => b.value - a.value);

  const total = valid.reduce((sum, item) => sum + item.value, 0);
  if (total <= 0) return { total: 0, segments: [] };

  const top = valid.slice(0, MAX_NAMED_SEGMENTS);
  const rest = valid.slice(MAX_NAMED_SEGMENTS);
  const segments: ShareSegment[] = top.map((item, idx) => ({
    key: item.key,
    label: item.label,
    value: item.value,
    share: item.value / total,
    swatchClass: SEGMENT_SWATCH_CLASSES[idx % SEGMENT_SWATCH_CLASSES.length],
  }));

  if (rest.length > 0) {
    const restVal = rest.reduce((sum, item) => sum + item.value, 0);
    if (restVal > 0) {
      segments.push({
        key: '__other__',
        label: otherLabel,
        value: restVal,
        share: restVal / total,
        isOther: true,
        swatchClass: styles.breakdownSegOther,
      });
    }
  }

  return { total, segments };
}

export function OverviewBreakdownStrip({
  activeMetric,
  metrics,
  anatomy,
  anatomyScope,
  onAnatomyScopeChange,
  modelRows,
  providerRows,
  latencyBucketRange,
  onOpenEfficiencyTab,
}: OverviewBreakdownStripProps) {
  const { t } = useTranslation();
  const [costDim, setCostDim] = useState<BreakdownDimension>('model');
  const [callsDim, setCallsDim] = useState<BreakdownDimension>('provider');
  const [latencyDim, setLatencyDim] = useState<BreakdownDimension>('model');
  const [activeKey, setActiveKey] = useState<string | null>(null);

  const [prevMetric, setPrevMetric] = useState<UsageCubeMetricKey>(activeMetric);
  if (activeMetric !== prevMetric) {
    setPrevMetric(activeMetric);
    setActiveKey(null);
  }

  const dimTabs = useMemo<ReadonlyArray<SegmentedTabItem<BreakdownDimension>>>(
    () => [
      { id: 'model', label: t('usage_analytics.breakdown_by_model') },
      { id: 'provider', label: t('usage_analytics.breakdown_by_provider') },
    ],
    [t]
  );

  const otherLabel = t('usage_analytics.breakdown_others');
  const costUnavailable =
    metrics.pricingUnavailable || metrics.pricedCalls === 0 || metrics.costUsd === null;

  const costBreakdown = useMemo(() => {
    if (costUnavailable) return { total: 0, segments: [] as ShareSegment[] };
    const source = costDim === 'model' ? modelRows : providerRows;
    return buildShareSegments(source, (row) => row.costUsdRaw, otherLabel);
  }, [costDim, costUnavailable, modelRows, otherLabel, providerRows]);

  const callsBreakdown = useMemo(() => {
    const source = callsDim === 'model' ? modelRows : providerRows;
    return buildShareSegments(source, (row) => row.calls, otherLabel);
  }, [callsDim, modelRows, otherLabel, providerRows]);

  const latencyData = useMemo(() => {
    const source = latencyDim === 'model' ? modelRows : providerRows;
    const allValid = source.filter(
      (row): row is CubeEntityRow & { avgLatencyMs: number } =>
        row.avgLatencyMs !== null && Number.isFinite(row.avgLatencyMs) && row.avgLatencyMs > 0
    );
    const valid = [...allValid]
      .sort((a, b) => b.avgLatencyMs - a.avgLatencyMs)
      .slice(0, MAX_LATENCY_ITEMS);

    if (valid.length === 0) return null;

    // Include global avg inside the true axis domain so ruler endpoints and coordinates strictly agree.
    const domainValues = valid.map((row) => row.avgLatencyMs);
    if (metrics.avgLatencyMs !== null && Number.isFinite(metrics.avgLatencyMs)) {
      domainValues.push(metrics.avgLatencyMs);
    }
    const domainMin = Math.min(...domainValues);
    const domainMax = Math.max(...domainValues);
    let scaleMin = domainMin;
    let scaleMax = domainMax;
    if (scaleMax <= scaleMin) {
      scaleMin = scaleMin * 0.85;
      scaleMax = scaleMax * 1.15 || 1;
    }
    const toPct = (ms: number) =>
      Math.min(94, Math.max(6, 6 + ((ms - scaleMin) / (scaleMax - scaleMin)) * 88));

    // Order left-to-right (fastest -> slowest) to align directly with the horizontal ruler above
    const ordered = [...valid].reverse();
    const slowestIdx = ordered.length - 1;
    const items = ordered.map((row, idx) => ({
      id: row.id,
      label: row.label,
      avgLatencyMs: row.avgLatencyMs,
      avgTtftMs: row.avgTtftMs,
      posPct: toPct(row.avgLatencyMs),
      dotClass:
        idx === slowestIdx && ordered.length > 1
          ? LATENCY_DOT_CLASSES[0]
          : LATENCY_DOT_CLASSES[(slowestIdx - idx) % LATENCY_DOT_CLASSES.length],
    }));

    const avgPosPct =
      metrics.avgLatencyMs !== null && Number.isFinite(metrics.avgLatencyMs)
        ? toPct(metrics.avgLatencyMs)
        : null;

    return {
      items,
      totalEntityCount: allValid.length,
      axisMinMs: domainMin,
      axisMaxMs: domainMax,
      avgPosPct,
    };
  }, [latencyDim, metrics.avgLatencyMs, modelRows, providerRows]);

  const isDimmed = (key: string): string | undefined =>
    activeKey !== null && activeKey !== key ? 'true' : undefined;
  const isHighlighted = (key: string): string | undefined =>
    activeKey === key ? 'true' : undefined;

  const cacheEcon = metrics.cacheEconomics;
  const cacheSavingsLabel = useMemo(() => {
    if (
      metrics.pricingUnavailable ||
      !cacheEcon ||
      cacheEcon.simCalls <= 0 ||
      cacheEcon.savingsUsd === null ||
      Math.abs(cacheEcon.savingsUsd) < 0.005
    ) {
      return null;
    }
    if (cacheEcon.savingsUsd > 0) {
      const rateText =
        cacheEcon.savingsRate !== null ? `-${(cacheEcon.savingsRate * 100).toFixed(1)}%` : '';
      return t('usage_analytics.efficiency_anatomy_savings_link', {
        amount: formatUsageUsd(cacheEcon.savingsUsd),
        rate: rateText || '—',
      });
    }
    return t('usage_analytics.efficiency_anatomy_surcharge_link', {
      amount: `+${formatUsageUsd(Math.abs(cacheEcon.savingsUsd))}`,
    });
  }, [cacheEcon, metrics.pricingUnavailable, t]);

  // Tab 2: Tokens -> TokenAnatomyStrip (unified 36px visual stage + 5-column stat grid)
  if (activeMetric === 'tokens') {
    return (
      <TokenAnatomyStrip
        anatomy={anatomy}
        scope={anatomyScope}
        onScopeChange={onAnatomyScopeChange}
        cacheSavingsLabel={cacheSavingsLabel}
        onOpenEfficiencyTab={onOpenEfficiencyTab}
        embedded
      />
    );
  }

  // Tab 1: Cost breakdown
  if (activeMetric === 'cost') {
    const topShareText =
      !costUnavailable && costBreakdown.segments.length > 0
        ? `${(costBreakdown.segments[0].share * 100).toFixed(1)}%`
        : UNAVAILABLE_COST_DISPLAY;
    const coverageText =
      metrics.calls > 0
        ? `${Math.min(100, Math.max(0, metrics.pricedRatio * 100)).toFixed(0)}%`
        : UNAVAILABLE_COST_DISPLAY;

    return (
      <section
        className={[styles.panelCard, styles.anatomyCard, styles.anatomyEmbedded].join(' ')}
        data-testid="overview-breakdown-cost"
        onPointerLeave={() => setActiveKey(null)}
      >
        <div className={styles.panelHeader}>
          <div className={styles.anatomyTitleRow}>
            <h2 className={styles.panelTitle}>{t('usage_analytics.breakdown_cost_title')}</h2>
            <span className={styles.anatomyScopeTotal}>
              {costUnavailable
                ? t('usage_analytics.pricing_unavailable_short')
                : t('usage_analytics.breakdown_cost_total', {
                    total: formatUsageUsd(metrics.costUsd),
                  })}
            </span>
          </div>
          <div className={styles.panelActions}>
            <div className={styles.anatomyCallouts}>
              <span className={styles.anatomyStatPill}>
                {t('usage_analytics.breakdown_top_share')}: <strong>{topShareText}</strong>
              </span>
              <span className={styles.anatomyStatPill}>
                {t('usage_analytics.breakdown_priced_coverage')}: <strong>{coverageText}</strong>
              </span>
              {cacheSavingsLabel && onOpenEfficiencyTab ? (
                <button
                  type="button"
                  className={styles.anatomyActionLink}
                  data-testid="overview-cache-savings-link"
                  onClick={onOpenEfficiencyTab}
                >
                  {cacheSavingsLabel}
                </button>
              ) : null}
            </div>
            <SegmentedTabs
              ariaLabel={t('usage_analytics.breakdown_dimension_aria')}
              items={dimTabs}
              activeTab={costDim}
              onChange={(next) => {
                setCostDim(next);
                setActiveKey(null);
              }}
              variant="joined"
              roleMode="group"
              size="sm"
              responsiveFullWidth={false}
            />
          </div>
        </div>

        <div className={styles.breakdownVisualStage}>
          <div className={styles.anatomyBar} role="presentation">
            {costBreakdown.segments.length === 0 ? (
              <div className={styles.anatomyBarEmpty} />
            ) : (
              costBreakdown.segments.map((seg) => (
                <div
                  key={seg.key}
                  className={[styles.anatomyBarSegment, seg.swatchClass].join(' ')}
                  style={{ width: `${(seg.share * 100).toFixed(2)}%` } as CSSProperties}
                  data-dimmed={isDimmed(seg.key)}
                  data-active={isHighlighted(seg.key)}
                  onPointerEnter={() => setActiveKey(seg.key)}
                  title={`${seg.label}: ${formatUsageUsd(seg.value)} (${(seg.share * 100).toFixed(1)}%)`}
                />
              ))
            )}
          </div>
        </div>

        {costBreakdown.segments.length > 0 ? (
          <div className={styles.breakdownStatGrid}>
            {costBreakdown.segments.map((seg) => (
              <div
                key={seg.key}
                className={styles.breakdownStatCell}
                tabIndex={0}
                data-dimmed={isDimmed(seg.key)}
                data-active={isHighlighted(seg.key)}
                onPointerEnter={() => setActiveKey(seg.key)}
                onFocus={() => setActiveKey(seg.key)}
                onBlur={() => setActiveKey(null)}
                title={seg.label}
              >
                <div className={styles.breakdownStatHead}>
                  <span
                    className={[styles.breakdownDot, seg.swatchClass].join(' ')}
                    aria-hidden="true"
                  />
                  <span className={styles.breakdownStatName}>{seg.label}</span>
                </div>
                <div className={styles.breakdownStatNums}>
                  <strong className={styles.breakdownStatVal}>
                    {formatUsageUsd(seg.value)}
                  </strong>
                  <span className={styles.breakdownStatPct}>
                    {(seg.share * 100).toFixed(1)}%
                  </span>
                </div>
              </div>
            ))}
          </div>
        ) : (
          <div className={styles.breakdownEmptyNote}>
            {costUnavailable
              ? t('usage_analytics.pricing_unavailable_short')
              : t('usage_analytics.breakdown_empty')}
          </div>
        )}
      </section>
    );
  }

  // Tab 3: Requests breakdown
  if (activeMetric === 'calls') {
    const streamShareText =
      metrics.calls > 0
        ? `${Math.min(100, Math.max(0, (metrics.streamCalls / metrics.calls) * 100)).toFixed(1)}%`
        : UNAVAILABLE_COST_DISPLAY;
    const successText =
      metrics.calls > 0
        ? `${Math.min(100, Math.max(0, metrics.successRate * 100)).toFixed(1)}%`
        : UNAVAILABLE_COST_DISPLAY;

    return (
      <section
        className={[styles.panelCard, styles.anatomyCard, styles.anatomyEmbedded].join(' ')}
        data-testid="overview-breakdown-calls"
        onPointerLeave={() => setActiveKey(null)}
      >
        <div className={styles.panelHeader}>
          <div className={styles.anatomyTitleRow}>
            <h2 className={styles.panelTitle}>{t('usage_analytics.breakdown_calls_title')}</h2>
            <span className={styles.anatomyScopeTotal}>
              {t('usage_analytics.breakdown_calls_total', {
                total: formatCompactNumber(metrics.calls),
              })}
            </span>
          </div>
          <div className={styles.panelActions}>
            <div className={styles.anatomyCallouts}>
              <span className={styles.anatomyStatPill}>
                {t('usage_analytics.breakdown_stream_share')}: <strong>{streamShareText}</strong>
              </span>
              <span className={styles.anatomyStatPill}>
                {t('usage_analytics.col_success_rate')}: <strong>{successText}</strong>
              </span>
            </div>
            <SegmentedTabs
              ariaLabel={t('usage_analytics.breakdown_dimension_aria')}
              items={dimTabs}
              activeTab={callsDim}
              onChange={(next) => {
                setCallsDim(next);
                setActiveKey(null);
              }}
              variant="joined"
              roleMode="group"
              size="sm"
              responsiveFullWidth={false}
            />
          </div>
        </div>

        <div className={styles.breakdownVisualStage}>
          <div className={styles.anatomyBar} role="presentation">
            {callsBreakdown.segments.length === 0 ? (
              <div className={styles.anatomyBarEmpty} />
            ) : (
              callsBreakdown.segments.map((seg) => (
                <div
                  key={seg.key}
                  className={[styles.anatomyBarSegment, seg.swatchClass].join(' ')}
                  style={{ width: `${(seg.share * 100).toFixed(2)}%` } as CSSProperties}
                  data-dimmed={isDimmed(seg.key)}
                  data-active={isHighlighted(seg.key)}
                  onPointerEnter={() => setActiveKey(seg.key)}
                  title={`${seg.label}: ${formatCompactNumber(seg.value)} (${(seg.share * 100).toFixed(1)}%)`}
                />
              ))
            )}
          </div>
        </div>

        {callsBreakdown.segments.length > 0 ? (
          <div className={styles.breakdownStatGrid}>
            {callsBreakdown.segments.map((seg) => (
              <div
                key={seg.key}
                className={styles.breakdownStatCell}
                tabIndex={0}
                data-dimmed={isDimmed(seg.key)}
                data-active={isHighlighted(seg.key)}
                onPointerEnter={() => setActiveKey(seg.key)}
                onFocus={() => setActiveKey(seg.key)}
                onBlur={() => setActiveKey(null)}
                title={seg.label}
              >
                <div className={styles.breakdownStatHead}>
                  <span
                    className={[styles.breakdownDot, seg.swatchClass].join(' ')}
                    aria-hidden="true"
                  />
                  <span className={styles.breakdownStatName}>{seg.label}</span>
                </div>
                <div className={styles.breakdownStatNums}>
                  <strong className={styles.breakdownStatVal}>
                    {formatCompactNumber(seg.value)}
                  </strong>
                  <span className={styles.breakdownStatPct}>
                    {(seg.share * 100).toFixed(1)}%
                  </span>
                </div>
              </div>
            ))}
          </div>
        ) : (
          <div className={styles.breakdownEmptyNote}>{t('usage_analytics.breakdown_empty')}</div>
        )}
      </section>
    );
  }

  // Tab 4: Latency co-axial dot plot ruler + 5-column fast->slow stat grid (aligned domain + bidirectional highlight)
  const overallLatencyText =
    metrics.avgLatencyMs !== null
      ? formatDurationMs(metrics.avgLatencyMs)
      : UNAVAILABLE_COST_DISPLAY;
  const fastestBucketText =
    latencyBucketRange && latencyBucketRange.bucketCount >= 2
      ? formatDurationMs(latencyBucketRange.minMs)
      : UNAVAILABLE_COST_DISPLAY;
  const slowestBucketText =
    latencyBucketRange && latencyBucketRange.bucketCount >= 2
      ? formatDurationMs(latencyBucketRange.maxMs)
      : UNAVAILABLE_COST_DISPLAY;

  return (
    <section
      className={[styles.panelCard, styles.anatomyCard, styles.anatomyEmbedded].join(' ')}
      data-testid="overview-breakdown-latency"
      onPointerLeave={() => setActiveKey(null)}
    >
      <div className={styles.panelHeader}>
        <div className={styles.anatomyTitleRow}>
          <h2 className={styles.panelTitle}>{t('usage_analytics.breakdown_latency_title')}</h2>
          <span className={styles.anatomyScopeTotal}>
            {t('usage_analytics.breakdown_latency_overall', { value: overallLatencyText })}
            {latencyData && latencyData.totalEntityCount > MAX_LATENCY_ITEMS
              ? ` · ${t('usage_analytics.breakdown_latency_slowest_n', { count: MAX_LATENCY_ITEMS })}`
              : ''}
          </span>
        </div>
        <div className={styles.panelActions}>
          <div className={styles.anatomyCallouts}>
            <span className={styles.anatomyStatPill}>
              {t('usage_analytics.breakdown_fastest_bucket')}: <strong>{fastestBucketText}</strong>
            </span>
            <span className={styles.anatomyStatPill}>
              {t('usage_analytics.breakdown_slowest_bucket')}: <strong>{slowestBucketText}</strong>
            </span>
          </div>
          <SegmentedTabs
            ariaLabel={t('usage_analytics.breakdown_dimension_aria')}
            items={dimTabs}
            activeTab={latencyDim}
            onChange={(next) => {
              setLatencyDim(next);
              setActiveKey(null);
            }}
            variant="joined"
            roleMode="group"
            size="sm"
            responsiveFullWidth={false}
          />
        </div>
      </div>

      {latencyData ? (
        <>
          <div className={styles.breakdownVisualStage}>
            <div className={styles.latencyRulerRow} aria-hidden="true">
              <span className={styles.latencyRulerBound}>
                {formatDurationMs(latencyData.axisMinMs)}
              </span>
              <div className={styles.latencyRulerAxis}>
                <span className={styles.latencyRulerLine} />
                {latencyData.avgPosPct !== null ? (
                  <span
                    className={styles.latencyRulerAvgTick}
                    style={{ left: `${latencyData.avgPosPct.toFixed(1)}%` } as CSSProperties}
                  >
                    <span className={styles.latencyRulerAvgLabel}>
                      {t('usage_analytics.cube_trend_avg_line', { value: overallLatencyText })}
                    </span>
                  </span>
                ) : null}
                {latencyData.items.map((item) => (
                  <span
                    key={item.id}
                    className={[styles.latencyRulerDot, item.dotClass].join(' ')}
                    style={{ left: `${item.posPct.toFixed(1)}%` } as CSSProperties}
                    data-dimmed={isDimmed(item.id)}
                    data-active={isHighlighted(item.id)}
                    onPointerEnter={() => setActiveKey(item.id)}
                    title={`${item.label}: ${formatDurationMs(item.avgLatencyMs)}`}
                  />
                ))}
              </div>
              <span className={styles.latencyRulerBound}>
                {formatDurationMs(latencyData.axisMaxMs)}
              </span>
            </div>
          </div>

          <div className={styles.breakdownStatGrid}>
            {latencyData.items.map((item) => (
              <div
                key={item.id}
                className={styles.breakdownStatCell}
                tabIndex={0}
                data-dimmed={isDimmed(item.id)}
                data-active={isHighlighted(item.id)}
                onPointerEnter={() => setActiveKey(item.id)}
                onFocus={() => setActiveKey(item.id)}
                onBlur={() => setActiveKey(null)}
                title={item.label}
              >
                <div className={styles.breakdownStatHead}>
                  <span
                    className={[styles.breakdownDot, item.dotClass].join(' ')}
                    aria-hidden="true"
                  />
                  <span className={styles.breakdownStatName}>{item.label}</span>
                </div>
                <div className={styles.breakdownStatNums}>
                  <strong className={styles.breakdownStatVal}>
                    {formatDurationMs(item.avgLatencyMs)}
                  </strong>
                  {item.avgTtftMs !== null ? (
                    <span className={styles.breakdownStatPct}>
                      {`${t('usage_analytics.ttft_short')} ${formatDurationMs(item.avgTtftMs)}`}
                    </span>
                  ) : null}
                </div>
              </div>
            ))}
          </div>
        </>
      ) : (
        <div className={styles.breakdownEmptyNote}>{t('usage_analytics.breakdown_empty')}</div>
      )}
    </section>
  );
}
