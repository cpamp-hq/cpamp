import { useEffect, useMemo, useRef } from 'react';
import { useTranslation } from 'react-i18next';
import { useNavigate } from 'react-router-dom';
import { Button } from '@/components/ui/Button';
import { formatCompactNumber, UNAVAILABLE_COST_DISPLAY } from '@/utils/usage';
import { formatUsageUsd } from '../model/cubePivot';
import {
  applyCredentialDrillFilters,
  buildMonitoringDetailUrl,
  canDrillToMonitoring,
  type MonitoringDetailUrlFilters,
} from '../model/drilldown';
import {
  computeRhythmBucketContributors,
  type RhythmBucketContributor,
  type RhythmCoaxialBucket,
  type RhythmHealthBand,
} from '../model/rhythmModel';
import type {
  UsageAnalyticsFiltersState,
  UsageCredentialDisplayContext,
  UsageTokenAnatomyScope,
} from '../model/types';
import { AnalyticsEntityIcon } from './AnalyticsEntityIcon';
import styles from '../UsageAnalyticsPage.module.scss';

export interface RhythmBucketDetailPanelProps {
  bucket: RhythmCoaxialBucket;
  cubeRows: ReadonlyArray<number[]>;
  cubeDims: { models?: string[]; providers?: string[] } | undefined;
  windowBounds?: { fromMs: number; toMs: number } | null;
  activeFilters: UsageAnalyticsFiltersState;
  credentialDisplayContext: UsageCredentialDisplayContext;
  pricingUnavailable: boolean;
  tokenScope: UsageTokenAnatomyScope;
  fromTimelineSlot?: boolean;
  hideContributors?: boolean;
  siblingBuckets?: ReadonlyArray<RhythmCoaxialBucket>;
  onSelectSiblingBucket?: (bucketMs: number) => void;
  onClear: () => void;
}

function formatCompactLatencyMs(ms: number): string {
  if (!Number.isFinite(ms) || ms < 0) return UNAVAILABLE_COST_DISPLAY;
  if (ms >= 1000) return `${(ms / 1000).toFixed(2)}s`;
  return `${Math.round(ms)}ms`;
}
function ContributorSection({
  title,
  items,
  kind,
  pricingUnavailable,
  emptyLabel,
}: {
  title: string;
  items: ReadonlyArray<RhythmBucketContributor>;
  kind: 'model' | 'provider';
  pricingUnavailable: boolean;
  emptyLabel: string;
}) {
  const { t } = useTranslation();
  return (
    <div className={styles.rhythmDetailCol}>
      <h3 className={styles.rhythmDetailColTitle}>{title}</h3>
      {items.length === 0 ? (
        <p className={styles.shortcutEmpty}>{emptyLabel}</p>
      ) : (
        <ul className={styles.rhythmContributorList}>
          {items.map((item) => {
            const pct = Math.min(100, Math.max(0, item.sharePct));
            return (
              <li key={item.name} className={styles.rhythmContributorRow}>
                <div className={styles.rhythmContributorTop}>
                  <span className={styles.heatmapContributorNameRow}>
                    <AnalyticsEntityIcon candidates={[item.name]} kind={kind} size={14} />
                    <span className={styles.rhythmContributorName} title={item.name}>
                      {item.name}
                    </span>
                  </span>
                  <span
                    className={[
                      styles.rhythmContributorStats,
                      !pricingUnavailable && item.costUsd !== null
                        ? styles.rhythmContributorStatsWithCost
                        : '',
                    ]
                      .filter(Boolean)
                      .join(' ')}
                  >
                    <strong>
                      {formatCompactNumber(item.calls)} {t('usage_analytics.calls_unit_short')}
                    </strong>
                    <span>{`${pct.toFixed(0)}%`}</span>
                    {!pricingUnavailable && item.costUsd !== null ? (
                      <span>{formatUsageUsd(item.costUsd)}</span>
                    ) : null}
                  </span>
                </div>
                <div className={styles.rhythmContributorBarTrack} aria-hidden="true">
                  <div
                    className={styles.rhythmContributorBarFill}
                    style={{ width: `${Math.max(pct, 3)}%` }}
                  />
                </div>
              </li>
            );
          })}
        </ul>
      )}
    </div>
  );
}

export function RhythmBucketDetailPanel({
  bucket,
  cubeRows,
  cubeDims,
  windowBounds,
  activeFilters,
  credentialDisplayContext,
  pricingUnavailable,
  tokenScope,
  fromTimelineSlot = false,
  hideContributors = false,
  siblingBuckets,
  onSelectSiblingBucket,
  onClear,
}: RhythmBucketDetailPanelProps) {
  const { t, i18n } = useTranslation();
  const navigate = useNavigate();
  const panelRef = useRef<HTMLElement | null>(null);

  useEffect(() => {
    const active = typeof document !== 'undefined' ? document.activeElement : null;
    if (
      typeof HTMLElement !== 'undefined' &&
      active instanceof HTMLElement &&
      active.closest('[data-testid="rhythm-weekday-extended-chart"]')
    ) {
      return;
    }
    panelRef.current?.focus({ preventScroll: true });
  }, [bucket.bucketMs]);

  const contributors = useMemo(
    () =>
      computeRhythmBucketContributors(
        cubeRows,
        bucket.bucketMs,
        cubeDims,
        pricingUnavailable,
        tokenScope
      ),
    [bucket.bucketMs, cubeDims, cubeRows, pricingUnavailable, tokenScope]
  );

  const drillFilters = useMemo<MonitoringDetailUrlFilters>(() => {
    const base: MonitoringDetailUrlFilters = {
      model: activeFilters.model,
      provider: activeFilters.provider,
      apiKeyHash: activeFilters.apiKeyHash,
      apiKeyHashes: activeFilters.apiKeyHashes,
      apiKeyId: activeFilters.apiKeyId,
      authFile: activeFilters.authFile,
      status: activeFilters.status,
      searchQuery: activeFilters.searchQuery,
      clientCategory: activeFilters.clientCategory,
      minLatencyMs: activeFilters.minLatencyMs,
      cacheStatus: activeFilters.cacheStatus,
    };
    return applyCredentialDrillFilters(base, activeFilters.credential, credentialDisplayContext);
  }, [activeFilters, credentialDisplayContext]);

  const effectiveBucketStartMs = bucket.bucketStartMs ?? bucket.bucketMs;
  const clippedBucketRange = useMemo(() => {
    const fromMs =
      windowBounds && Number.isFinite(windowBounds.fromMs)
        ? Math.max(effectiveBucketStartMs, windowBounds.fromMs)
        : effectiveBucketStartMs;
    const toMs =
      windowBounds && Number.isFinite(windowBounds.toMs)
        ? Math.min(bucket.bucketEndMs, windowBounds.toMs)
        : bucket.bucketEndMs;
    return toMs > fromMs
      ? { bucketMs: fromMs, bucketEndMs: toMs }
      : { bucketMs: effectiveBucketStartMs, bucketEndMs: bucket.bucketEndMs };
  }, [bucket.bucketEndMs, effectiveBucketStartMs, windowBounds]);

  const canDrill = canDrillToMonitoring(drillFilters);

  const rangeLabel = useMemo(() => {
    const fmt = new Intl.DateTimeFormat(i18n.language || 'en-US', {
      month: '2-digit',
      day: '2-digit',
      hour: '2-digit',
      minute: '2-digit',
      hour12: false,
    });
    return `${fmt.format(new Date(clippedBucketRange.bucketMs))} – ${fmt.format(new Date(clippedBucketRange.bucketEndMs))}`;
  }, [clippedBucketRange.bucketEndMs, clippedBucketRange.bucketMs, i18n.language]);

  const healthMeta = (band: RhythmHealthBand): { label: string; dotClass: string } => {
    if (band === 'healthy') {
      return { label: t('usage_analytics.rhythm_health_healthy'), dotClass: styles.rhythmDotHealthy };
    }
    if (band === 'degraded') {
      return {
        label:
          bucket.failureRate < 0.05
            ? t('usage_analytics.rhythm_health_minor_errors')
            : t('usage_analytics.rhythm_health_degraded'),
        dotClass: styles.rhythmDotDegraded,
      };
    }
    if (band === 'all_failed') {
      return {
        label: t('usage_analytics.rhythm_state_all_failed'),
        dotClass: styles.rhythmDotFailed,
      };
    }
    if (band === 'idle') {
      return { label: t('usage_analytics.rhythm_state_idle'), dotClass: styles.rhythmDotIdle };
    }
    return {
      label: t('usage_analytics.rhythm_state_unknown_or_future'),
      dotClass: styles.rhythmDotUnknown,
    };
  };

  const health = healthMeta(bucket.healthBand);

  const metricChips = [
    {
      label: t('usage_analytics.metric_request_count'),
      value: formatCompactNumber(bucket.calls),
    },
    {
      label: t('usage_analytics.metric_total_tokens'),
      value: formatCompactNumber(bucket.totalTokens),
    },
    {
      label: t('usage_analytics.rhythm_metric_spend_label'),
      value:
        pricingUnavailable || bucket.costUsd === null
          ? UNAVAILABLE_COST_DISPLAY
          : formatUsageUsd(bucket.costUsd),
    },
    {
      label: t('usage_analytics.failure_rate'),
      value: bucket.calls > 0 ? `${(bucket.failureRate * 100).toFixed(1)}%` : UNAVAILABLE_COST_DISPLAY,
    },
    {
      label: t('usage_analytics.rhythm_metric_cacheHitRate'),
      value:
        bucket.cacheHitRate !== null
          ? `${(bucket.cacheHitRate * 100).toFixed(1)}%`
          : UNAVAILABLE_COST_DISPLAY,
    },
    {
      label: `${t('usage_analytics.rhythm_metric_avgTtftMs')} / ${t('usage_analytics.rhythm_metric_avgTps')}`,
      value:
        bucket.avgTtftMs !== null || bucket.avgTps !== null
          ? `${bucket.avgTtftMs !== null ? formatCompactLatencyMs(bucket.avgTtftMs) : UNAVAILABLE_COST_DISPLAY} · ${
              bucket.avgTps !== null ? `${bucket.avgTps.toFixed(1)} tok/s` : UNAVAILABLE_COST_DISPLAY
            }`
          : UNAVAILABLE_COST_DISPLAY,
    },
    ...(typeof bucket.activeSessions === 'number'
      ? [
          {
            label: t('usage_analytics.rhythm_metric_activeSessions'),
            value: formatCompactNumber(bucket.activeSessions),
          },
        ]
      : []),
  ];

  return (
    <section
      ref={panelRef}
      tabIndex={-1}
      className={[styles.panelCard, styles.insightsPanelCard, styles.rhythmInspectorPanel].join(' ')}
      data-testid="rhythm-bucket-detail-panel"
    >
      <div className={styles.rhythmInspectorTopBar}>
        <button
          type="button"
          className={styles.rhythmInspectorBackBtn}
          onClick={onClear}
        >
          ← {t('usage_analytics.rhythm_back_to_focus')}
        </button>
        <span className={styles.rhythmSelectedBadge}>
          <i className={health.dotClass} aria-hidden="true" />
          {health.label}
        </span>
      </div>

      <div className={styles.rhythmInspectorHeading}>
        <h2 className={styles.panelTitle}>{bucket.label}</h2>
        <p className={styles.panelSubtitle}>
          {fromTimelineSlot
            ? `${rangeLabel} · ${t('usage_analytics.rhythm_detail_from_timeline')}`
            : rangeLabel}
        </p>
      </div>

      {siblingBuckets && siblingBuckets.length > 1 && onSelectSiblingBucket ? (
        <div className={styles.rhythmSiblingDateBar} role="tablist">
          {siblingBuckets.map((sib) => {
            const active = sib.bucketMs === bucket.bucketMs;
            const shortDate = sib.dateKey.slice(5);
            return (
              <button
                key={sib.bucketMs}
                type="button"
                role="tab"
                aria-selected={active}
                className={[
                  styles.rhythmSiblingDateChip,
                  active ? styles.rhythmSiblingDateChipActive : '',
                ]
                  .filter(Boolean)
                  .join(' ')}
                onClick={() => onSelectSiblingBucket(sib.bucketMs)}
              >
                {shortDate}
              </button>
            );
          })}
        </div>
      ) : null}
      <div className={styles.rhythmDetailMetrics}>
        {metricChips.map((chip) => (
          <div key={chip.label} className={styles.rhythmDetailMetricItem}>
            <span>{chip.label}</span>
            <strong>{chip.value}</strong>
          </div>
        ))}
      </div>

      {!hideContributors && bucket.calls > 0 ? (
        <div className={styles.rhythmDetailContributorsStack}>
          <ContributorSection
            title={t('usage_analytics.heatmap_top_models')}
            items={contributors.models}
            kind="model"
            pricingUnavailable={pricingUnavailable}
            emptyLabel={t('usage_analytics.empty_title')}
          />
          <ContributorSection
            title={t('usage_analytics.heatmap_top_providers')}
            items={contributors.providers}
            kind="provider"
            pricingUnavailable={pricingUnavailable}
            emptyLabel={t('usage_analytics.empty_title')}
          />
        </div>
      ) : null}

      {canDrill ? (
        <div className={styles.rhythmInspectorFooterCta}>
          <Button
            type="button"
            variant="secondary"
            size="sm"
            fullWidth
            className={styles.rhythmInspectorDrillBtn}
            data-testid="rhythm-bucket-view-monitoring-btn"
            onClick={() =>
              navigate(
                buildMonitoringDetailUrl(
                  clippedBucketRange,
                  drillFilters
                )
              )
            }
          >
            {t('usage_analytics.view_monitoring_details')} →
          </Button>
        </div>
      ) : null}
    </section>
  );
}
