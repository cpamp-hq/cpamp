import { useMemo, useState } from 'react';
import { useNavigate } from 'react-router-dom';
import { useTranslation } from 'react-i18next';
import { Button } from '@/components/ui/Button';
import { EmptyState } from '@/components/ui/EmptyState';
import { IconChevronRight } from '@/components/ui/icons';
import type { AnalyticsSubstitutionPair } from '@/services/api/usageService';
import { formatCompactNumber, UNAVAILABLE_COST_DISPLAY } from '@/utils/usage';
import {
  applyCredentialDrillFilters,
  buildMonitoringDetailUrl,
  canDrillToMonitoring,
  type MonitoringDetailUrlFilters,
} from '../model/drilldown';
import type {
  UsageAnalyticsFiltersState,
  UsageAnalyticsRangeBounds,
  UsageCredentialDisplayContext,
} from '../model/types';
import { AnalyticsEntityIcon } from './AnalyticsEntityIcon';
import styles from '../UsageAnalyticsPage.module.scss';
import panelStyles from './PerformancePanels.module.scss';
export interface SubstitutionPairsPanelProps {
  pairs: AnalyticsSubstitutionPair[];
  missingResponseModelCalls: number;
  bounds: UsageAnalyticsRangeBounds | null;
  activeFilters: UsageAnalyticsFiltersState;
  credentialDisplayContext?: UsageCredentialDisplayContext;
  drilldownsDisabled?: boolean;
}
const DEFAULT_SUB_LIMIT = 10;

const getPairSortTier = (pair: AnalyticsSubstitutionPair): number => {
  if (pair.matches_resolved) return 2;
  if (pair.is_variant_suffix) return 1;
  return 0;
};

export function SubstitutionPairsPanel({
  pairs,
  missingResponseModelCalls,
  bounds,
  activeFilters,
  credentialDisplayContext,
  drilldownsDisabled = false,
}: SubstitutionPairsPanelProps) {
  const { t } = useTranslation();
  const navigate = useNavigate();
  const [anomaliesOnly, setAnomaliesOnly] = useState(false);
  const [expanded, setExpanded] = useState(false);

  const sortedPairs = useMemo(() => {
    const copy = [...pairs];
    copy.sort((a, b) => {
      const tierDiff = getPairSortTier(a) - getPairSortTier(b);
      if (tierDiff !== 0) return tierDiff;
      return b.calls - a.calls;
    });
    return copy;
  }, [pairs]);

  const anomalyCount = useMemo(
    () => sortedPairs.filter((pair) => !pair.matches_resolved && !pair.is_variant_suffix).length,
    [sortedPairs]
  );

  const filteredPairs = useMemo(
    () =>
      anomaliesOnly
        ? sortedPairs.filter((pair) => !pair.matches_resolved && !pair.is_variant_suffix)
        : sortedPairs,
    [anomaliesOnly, sortedPairs]
  );

  const visiblePairs = useMemo(
    () => (expanded ? filteredPairs : filteredPairs.slice(0, DEFAULT_SUB_LIMIT)),
    [expanded, filteredPairs]
  );
  const hasMoreRows = filteredPairs.length > DEFAULT_SUB_LIMIT;
  const buildPairDrillFilters = (pair: AnalyticsSubstitutionPair): MonitoringDetailUrlFilters => {
    let next: MonitoringDetailUrlFilters = {
      model: activeFilters.model,
      provider: activeFilters.provider,
      apiKeyHash: activeFilters.apiKeyHash,
      apiKeyHashes: activeFilters.apiKeyHashes,
      apiKeyId: activeFilters.apiKeyId,
      authFile: activeFilters.authFile,
      status: activeFilters.status,
      searchQuery: activeFilters.searchQuery,
      minLatencyMs: activeFilters.minLatencyMs,
      cacheStatus: activeFilters.cacheStatus,
      clientCategory: activeFilters.clientCategory,
    };
    if (activeFilters.credential !== 'all') {
      next = applyCredentialDrillFilters(next, activeFilters.credential, credentialDisplayContext);
    }
    const targetModel =
      pair.requested_model && pair.requested_model !== '-'
        ? pair.requested_model
        : pair.resolved_model;
    if (targetModel && targetModel !== '-') {
      next.model = targetModel;
    }
    return next;
  };

  if (pairs.length === 0 && missingResponseModelCalls === 0) {
    return (
      <section
        className={`${styles.panelCard} ${panelStyles.calmStripPanel}`}
        data-testid="substitution-pairs-panel"
      >
        <div className={panelStyles.calmStripLead}>
          <span
            className={`${panelStyles.trendSummaryDot} ${panelStyles.trendSummaryDotSteady}`}
            aria-hidden="true"
          />
          <h3 className={panelStyles.calmStripTitle}>
            {t('usage_analytics.telemetry_substitution_title')}
          </h3>
          <span className={panelStyles.calmStripText} data-testid="substitution-calm-summary">
            {t('usage_analytics.telemetry_substitution_calm_ok')}
          </span>
        </div>
      </section>
    );
  }

  return (
    <section className={styles.panelCard} data-testid="substitution-pairs-panel">
      <div className={styles.panelHeader}>
        <div className={styles.panelTitleGroup}>
          <h3 className={styles.panelTitle}>{t('usage_analytics.telemetry_substitution_title')}</h3>
        </div>
        <div className={panelStyles.subControlsRow}>
          {pairs.length > 0 ? (
            <button
              type="button"
              className={[
                'toggle-chip',
                anomaliesOnly ? 'is-active' : '',
                panelStyles.subFilterChip,
              ]
                .filter(Boolean)
                .join(' ')}
              aria-pressed={anomaliesOnly}
              data-testid="substitution-anomalies-toggle"
              onClick={() => setAnomaliesOnly((prev) => !prev)}
            >
              <span>{t('usage_analytics.telemetry_sub_anomalies_only')}</span>
              <strong>{formatCompactNumber(anomalyCount)}</strong>
            </button>
          ) : null}
          {missingResponseModelCalls > 0 ? (
            <span
              className="status-pill is-warning"
              data-testid="substitution-missing-model-caption"
            >
              {t('usage_analytics.telemetry_missing_response_model_notice', {
                count: formatCompactNumber(missingResponseModelCalls),
              })}
            </span>
          ) : null}
        </div>
      </div>

      {pairs.length === 0 ? (
        <div className={panelStyles.calmStripPanel}>
          <span className={panelStyles.calmStripText}>
            {t('usage_analytics.telemetry_substitution_calm_ok')}
          </span>
        </div>
      ) : filteredPairs.length === 0 ? (
        <div data-testid="substitution-no-anomalies">
          <EmptyState
            variant="canvas"
            title={t('usage_analytics.telemetry_sub_anomalies_only')}
            description={t('usage_analytics.telemetry_sub_no_anomalies')}
          />
        </div>
      ) : (
        <>
          <div className={styles.tableWrap}>
            <table className={styles.comparisonTable} data-testid="substitution-pairs-table">
              <thead>
                <tr>
                  <th>{t('usage_analytics.telemetry_col_requested_response')}</th>
                  <th>{t('usage_analytics.telemetry_col_match_status')}</th>
                  <th>{t('usage_analytics.telemetry_col_requests_share')}</th>
                  <th className={panelStyles.colAction}>{t('usage_analytics.col_action')}</th>
                </tr>
              </thead>
              <tbody>
                {visiblePairs.map((pair, idx) => {
                  const drillFilters = buildPairDrillFilters(pair);
                  const canDrill = Boolean(
                    !drilldownsDisabled && bounds && canDrillToMonitoring(drillFilters)
                  );
                  const isUnexpected = !pair.matches_resolved && !pair.is_variant_suffix;
                  const matchStatusClass = pair.matches_resolved
                    ? panelStyles.subStatusExpected
                    : pair.is_variant_suffix
                      ? panelStyles.subStatusVariant
                      : panelStyles.subStatusUnexpected;
                  const matchBadgeLabel = pair.matches_resolved
                    ? t('usage_analytics.telemetry_substitution_expected_alias')
                    : pair.is_variant_suffix
                      ? t('usage_analytics.telemetry_sub_variant_suffix')
                      : t('usage_analytics.telemetry_substitution_mismatch');
                  const showExpectedSubline =
                    Boolean(pair.resolved_model) &&
                    pair.resolved_model !== pair.response_model &&
                    pair.resolved_model !== '-';
                  const clampedShare = Math.min(100, Math.max(0, pair.share_pct));

                  return (
                    <tr
                      key={`${pair.requested_model}-${pair.response_model}-${pair.resolved_model}-${idx}`}
                      data-testid={`substitution-pair-row-${idx}`}
                    >
                      <td>
                        <div className={panelStyles.subPairCell}>
                          <span className={panelStyles.subPairMain}>
                            <span className={panelStyles.subPairModelChip}>
                              <AnalyticsEntityIcon
                                candidates={[pair.requested_model]}
                                kind="model"
                                size={14}
                                className={panelStyles.entityBrandIcon}
                              />
                              <span>{pair.requested_model || UNAVAILABLE_COST_DISPLAY}</span>
                            </span>
                            <span className={panelStyles.subPairArrow} aria-hidden="true">
                              →
                            </span>
                            <span className={panelStyles.subPairModelChip}>
                              <AnalyticsEntityIcon
                                candidates={[pair.response_model]}
                                kind="model"
                                size={14}
                                className={panelStyles.entityBrandIcon}
                              />
                              <span>{pair.response_model || UNAVAILABLE_COST_DISPLAY}</span>
                            </span>
                          </span>
                          {showExpectedSubline ? (
                            <span className={panelStyles.subPairExpected}>
                              {t('usage_analytics.telemetry_sub_expected_target', {
                                model: pair.resolved_model,
                              })}
                            </span>
                          ) : null}
                        </div>
                      </td>
                      <td>
                        <span
                          className={matchStatusClass}
                          data-testid={`substitution-match-badge-${idx}`}
                        >
                          {matchBadgeLabel}
                        </span>
                      </td>
                      <td className={styles.numericCell}>
                        <div className={panelStyles.shareBarCell}>
                          <div className={panelStyles.shareBarTop}>
                            <span className={panelStyles.shareBarCount}>
                              {formatCompactNumber(pair.calls)}
                            </span>
                            <span className={panelStyles.shareBarPct}>
                              {pair.share_pct.toFixed(1)}%
                            </span>
                          </div>
                          <div className={panelStyles.shareBarTrack} aria-hidden="true">
                            <span
                              className={
                                isUnexpected
                                  ? panelStyles.shareBarFillWarn
                                  : panelStyles.shareBarFillNeutral
                              }
                              style={{ width: `${Math.max(4, clampedShare).toFixed(1)}%` }}
                            />
                          </div>
                        </div>
                      </td>
                      <td className={panelStyles.colAction}>
                        <button
                          type="button"
                          className={panelStyles.matrixDrillTrigger}
                          disabled={!canDrill}
                          aria-label={t('usage_analytics.view_monitoring_details')}
                          title={t('usage_analytics.view_monitoring_details')}
                          data-testid={`substitution-pair-drill-${idx}`}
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
          {hasMoreRows ? (
            <div className={panelStyles.tableFooterToggle}>
              <Button
                type="button"
                variant="ghost"
                size="xs"
                data-testid="substitution-expand-toggle"
                onClick={() => setExpanded((prev) => !prev)}
              >
                {expanded
                  ? t('usage_analytics.telemetry_table_show_less', { limit: DEFAULT_SUB_LIMIT })
                  : t('usage_analytics.telemetry_table_show_more', { total: filteredPairs.length })}
              </Button>
            </div>
          ) : null}
        </>
      )}
    </section>
  );
}
