import { useMemo } from 'react';
import { useTranslation } from 'react-i18next';
import {
  ANALYTICS_TELEMETRY_FAILURE_LANES,
  type AnalyticsFailureGroup,
  type AnalyticsSubstitutionPair,
  type AnalyticsTelemetryBucket,
  type AnalyticsTelemetryFailureLane,
  type AnalyticsTelemetryResponse,
} from '@/services/api/usageService';
import { formatCompactNumber, UNAVAILABLE_COST_DISPLAY } from '@/utils/usage';
import { resolveCredentialMetadata } from '../model/filters';
import type { UsageCredentialDisplayContext } from '../model/types';
import panelStyles from './PerformancePanels.module.scss';

export interface StabilitySummaryStripProps {
  summary: AnalyticsTelemetryResponse['summary'] | undefined;
  buckets: AnalyticsTelemetryBucket[];
  failureGroups: AnalyticsFailureGroup[];
  substitutionPairs: AnalyticsSubstitutionPair[];
  missingResponseModelCalls?: number;
  credentialDisplayContext?: UsageCredentialDisplayContext;
}

const FAILURE_GROUP_SERVER_CAP = 64;
const SUBSTITUTION_PAIR_SERVER_CAP = 100;

const LANE_LABEL_KEYS: Record<AnalyticsTelemetryFailureLane, string> = {
  rate_limit_429: 'usage_analytics.telemetry_lane_429',
  upstream_5xx: 'usage_analytics.telemetry_lane_5xx',
  stream_truncated: 'usage_analytics.telemetry_lane_stream_truncated',
  force_cooldown: 'usage_analytics.telemetry_lane_force_cooldown',
  client_canceled_499: 'usage_analytics.telemetry_lane_499',
  other_failed: 'usage_analytics.telemetry_lane_other_failed',
};

export function StabilitySummaryStrip({
  summary,
  buckets,
  failureGroups,
  substitutionPairs,
  missingResponseModelCalls = 0,
  credentialDisplayContext,
}: StabilitySummaryStripProps) {
  const { t } = useTranslation();

  const totalCalls = summary?.total_calls ?? 0;
  const failedCalls = summary?.failed_calls ?? 0;
  const successCalls = Math.max(0, totalCalls - failedCalls);
  const hasCalls = totalCalls > 0;
  const successRate = hasCalls && summary ? summary.success_rate : null;
  const clampedSuccessPct =
    successRate === null ? 0 : Math.min(100, Math.max(0, successRate));
  const failureRatePct = hasCalls ? Math.min(100, Math.max(0, (failedCalls / totalCalls) * 100)) : 0;

  const successTone: 'neutral' | 'good' | 'warn' | 'danger' =
    !hasCalls || successRate === null
      ? 'neutral'
      : failedCalls > 0 && successRate < 80
        ? 'danger'
        : failedCalls > 0 && successRate < 95
          ? 'warn'
          : 'good';

  const topFailureLane = useMemo(() => {
    const totals: Record<AnalyticsTelemetryFailureLane, number> = {
      rate_limit_429: 0,
      upstream_5xx: 0,
      stream_truncated: 0,
      force_cooldown: 0,
      client_canceled_499: 0,
      other_failed: 0,
    };
    let laneSum = 0;
    for (const bucket of buckets) {
      for (const lane of ANALYTICS_TELEMETRY_FAILURE_LANES) {
        const count = bucket[lane] ?? 0;
        totals[lane] += count;
        laneSum += count;
      }
    }
    if (laneSum <= 0) return null;
    let bestLane: AnalyticsTelemetryFailureLane | null = null;
    let bestCount = 0;
    for (const lane of ANALYTICS_TELEMETRY_FAILURE_LANES) {
      if (totals[lane] > bestCount) {
        bestCount = totals[lane];
        bestLane = lane;
      }
    }
    if (!bestLane || bestCount <= 0) return null;
    return {
      lane: bestLane,
      label: t(LANE_LABEL_KEYS[bestLane]),
      count: bestCount,
      sharePct: Math.min(100, Math.max(0, (bestCount / laneSum) * 100)),
    };
  }, [buckets, t]);

  const topFailureGroup = useMemo(() => {
    if (failureGroups.length === 0) return null;
    let best = failureGroups[0];
    for (const group of failureGroups) {
      if (group.calls > best.calls) best = group;
    }
    const credentialLabel = groupLabelOf(best, credentialDisplayContext);
    return {
      label: credentialLabel,
      calls: best.calls,
      sharePct: Math.min(100, Math.max(0, Number.isFinite(best.share_pct) ? best.share_pct : 0)),
    };
  }, [credentialDisplayContext, failureGroups]);

  const anomalySummary = useMemo(() => {
    const anomalies = substitutionPairs.filter(
      (pair) => !pair.matches_resolved && !pair.is_variant_suffix
    );
    const anomalyCalls = anomalies.reduce((sum, pair) => sum + pair.calls, 0);
    const totalSubCalls = substitutionPairs.reduce((sum, pair) => sum + pair.calls, 0);
    const sharePct =
      totalSubCalls > 0 ? Math.min(100, Math.max(0, (anomalyCalls / totalSubCalls) * 100)) : 0;
    return {
      count: anomalies.length,
      calls: anomalyCalls,
      sharePct,
    };
  }, [substitutionPairs]);

  const failureTone: 'neutral' | 'good' | 'warn' | 'danger' = !hasCalls
    ? 'neutral'
    : failedCalls === 0
      ? 'good'
      : failureRatePct >= 5
        ? 'danger'
        : 'warn';

  const affectedTone: 'neutral' | 'good' | 'warn' | 'danger' = !hasCalls
    ? 'neutral'
    : failureGroups.length === 0
      ? 'good'
      : failureRatePct >= 5
        ? 'danger'
        : 'warn';

  const subCoverageMissing = missingResponseModelCalls > 0;
  const subPairsCapped = substitutionPairs.length >= SUBSTITUTION_PAIR_SERVER_CAP;
  const subCoverageIncomplete = subCoverageMissing || subPairsCapped;
  const subUnobservedOnly = substitutionPairs.length === 0 && subCoverageMissing;
  const subTone: 'neutral' | 'good' | 'warn' = !hasCalls || subUnobservedOnly
    ? 'neutral'
    : anomalySummary.count > 0
      ? 'warn'
      : subCoverageIncomplete
        ? 'neutral'
        : 'good';

  const failureGroupCountDisplay =
    failureGroups.length >= FAILURE_GROUP_SERVER_CAP
      ? `${formatCompactNumber(failureGroups.length)}+`
      : formatCompactNumber(failureGroups.length);
  const substitutionPairCountDisplay = subPairsCapped
    ? `${formatCompactNumber(substitutionPairs.length)}+`
    : formatCompactNumber(substitutionPairs.length);

  return (
    <section
      className={panelStyles.summaryStrip}
      aria-label={t('usage_analytics.stability_strip_aria')}
      data-testid="stability-kpi-grid"
    >
      {/* Zone 1: Success Rate */}
      <div className={panelStyles.stripCell} data-testid="stability-summary-success">
        <div className={panelStyles.stripHeader}>
          <span className={panelStyles.stripTitleGroup}>
            <span
              className={[
                panelStyles.stripDot,
                successTone === 'danger'
                  ? panelStyles.stripDotDanger
                  : successTone === 'warn'
                    ? panelStyles.stripDotWarning
                    : successTone === 'good'
                      ? panelStyles.stripDotSuccess
                      : panelStyles.stripDotNeutral,
              ].join(' ')}
              aria-hidden="true"
            />
            <span className={panelStyles.stripTitle}>{t('usage_analytics.col_success_rate')}</span>
          </span>
          <span className={panelStyles.stripMetaCount}>
            {hasCalls
              ? t('usage_analytics.telemetry_strip_total_calls', {
                  total: formatCompactNumber(totalCalls),
                })
              : UNAVAILABLE_COST_DISPLAY}
          </span>
        </div>

        <div className={panelStyles.stripHeroRow}>
          <strong
            className={[
              panelStyles.stripHeroValue,
              successTone === 'danger'
                ? panelStyles.stripHeroDanger
                : successTone === 'warn'
                  ? panelStyles.stripHeroWarning
                  : '',
            ]
              .filter(Boolean)
              .join(' ')}
          >
            {successRate !== null ? `${successRate.toFixed(1)}%` : UNAVAILABLE_COST_DISPLAY}
          </strong>
        </div>

        <div className={panelStyles.stripGaugeTrack} aria-hidden="true">
          {hasCalls ? (
            <>
              <div
                className={panelStyles.stripRatioSuccess}
                style={{ width: `${clampedSuccessPct.toFixed(2)}%` }}
              />
              {failedCalls > 0 ? (
                <div
                  className={
                    successTone === 'danger'
                      ? panelStyles.stripRatioDanger
                      : panelStyles.stripRatioWarning
                  }
                  style={{ width: `${Math.max(1.5, 100 - clampedSuccessPct).toFixed(2)}%` }}
                />
              ) : null}
            </>
          ) : null}
        </div>

        <div className={panelStyles.stripFooter}>
          {hasCalls ? (
            <>
              <span>
                {t('usage_analytics.telemetry_strip_success_count', {
                  count: formatCompactNumber(successCalls),
                })}
              </span>
              <span
                className={
                  failedCalls > 0 && successRate !== null && successRate < 95
                    ? successTone === 'danger'
                      ? panelStyles.stripFooterDanger
                      : panelStyles.stripFooterWarning
                    : undefined
                }
              >
                {t('usage_analytics.telemetry_strip_failed_count', {
                  count: formatCompactNumber(failedCalls),
                })}
              </span>
            </>
          ) : (
            <span>{t('usage_analytics.telemetry_kpi_no_samples')}</span>
          )}
        </div>
      </div>

      {/* Zone 2: Failed Requests & Primary Cause */}
      <div className={panelStyles.stripCell} data-testid="stability-summary-failures">
        <div className={panelStyles.stripHeader}>
          <span className={panelStyles.stripTitleGroup}>
            <span
              className={[
                panelStyles.stripDot,
                failureTone === 'danger'
                  ? panelStyles.stripDotDanger
                  : failureTone === 'warn'
                    ? panelStyles.stripDotWarning
                    : failureTone === 'good'
                      ? panelStyles.stripDotSuccess
                      : panelStyles.stripDotNeutral,
              ].join(' ')}
              aria-hidden="true"
            />
            <span className={panelStyles.stripTitle}>
              {t('usage_analytics.stability_strip_failures_title')}
            </span>
          </span>
          <span className={panelStyles.stripMetaCount}>
            {hasCalls ? `${failureRatePct.toFixed(1)}%` : UNAVAILABLE_COST_DISPLAY}
          </span>
        </div>

        <div className={panelStyles.stripHeroRow}>
          <strong
            className={[
              panelStyles.stripHeroValue,
              failureTone === 'danger'
                ? panelStyles.stripHeroDanger
                : failureTone === 'warn'
                  ? panelStyles.stripHeroWarning
                  : '',
            ]
              .filter(Boolean)
              .join(' ')}
          >
            {hasCalls ? formatCompactNumber(failedCalls) : UNAVAILABLE_COST_DISPLAY}
          </strong>
        </div>

        <div className={panelStyles.stripGaugeTrack} aria-hidden="true">
          {hasCalls ? (
            failedCalls === 0 ? (
              <div className={panelStyles.stripRatioSuccess} style={{ width: '100%' }} />
            ) : (
              <div
                className={
                  failureTone === 'danger'
                    ? panelStyles.stripRatioDanger
                    : panelStyles.stripRatioWarning
                }
                style={{
                  width: `${Math.max(4, topFailureLane?.sharePct ?? failureRatePct).toFixed(1)}%`,
                }}
              />
            )
          ) : null}
        </div>

        <div className={panelStyles.stripFooter}>
          {!hasCalls ? (
            <span>{t('usage_analytics.telemetry_kpi_no_samples')}</span>
          ) : failedCalls === 0 ? (
            <span className={panelStyles.stripFooterSuccess}>
              {t('usage_analytics.stability_strip_all_clear')}
            </span>
          ) : topFailureLane ? (
            <>
              <span className={panelStyles.stripFooterEllipsis}>
                {t('usage_analytics.stability_strip_primary_cause', {
                  cause: topFailureLane.label,
                })}
              </span>
              <span>{`${topFailureLane.sharePct.toFixed(0)}%`}</span>
            </>
          ) : (
            <span>
              {t('usage_analytics.telemetry_strip_failed_count', {
                count: formatCompactNumber(failedCalls),
              })}
            </span>
          )}
        </div>
      </div>

      {/* Zone 3: Affected Failure Targets */}
      <div className={panelStyles.stripCell} data-testid="stability-summary-affected">
        <div className={panelStyles.stripHeader}>
          <span className={panelStyles.stripTitleGroup}>
            <span
              className={[
                panelStyles.stripDot,
                affectedTone === 'danger'
                  ? panelStyles.stripDotDanger
                  : affectedTone === 'warn'
                    ? panelStyles.stripDotWarning
                    : affectedTone === 'good'
                      ? panelStyles.stripDotSuccess
                      : panelStyles.stripDotNeutral,
              ].join(' ')}
              aria-hidden="true"
            />
            <span className={panelStyles.stripTitle}>
              {t('usage_analytics.stability_strip_affected_title')}
            </span>
          </span>
          <span className={panelStyles.stripMetaCount}>
            {topFailureGroup
              ? t('usage_analytics.stability_strip_top_share', {
                  pct: topFailureGroup.sharePct.toFixed(0),
                })
              : hasCalls
                ? t('usage_analytics.stability_strip_healthy_tag')
                : UNAVAILABLE_COST_DISPLAY}
          </span>
        </div>

        <div className={panelStyles.stripHeroRow}>
          <strong
            className={[
              panelStyles.stripHeroValue,
              affectedTone === 'danger'
                ? panelStyles.stripHeroDanger
                : affectedTone === 'warn'
                  ? panelStyles.stripHeroWarning
                  : '',
            ]
              .filter(Boolean)
              .join(' ')}
          >
            {hasCalls ? failureGroupCountDisplay : UNAVAILABLE_COST_DISPLAY}
          </strong>
        </div>

        <div className={panelStyles.stripGaugeTrack} aria-hidden="true">
          {hasCalls ? (
            failureGroups.length === 0 ? (
              <div className={panelStyles.stripRatioSuccess} style={{ width: '100%' }} />
            ) : (
              <div
                className={
                  affectedTone === 'danger'
                    ? panelStyles.stripRatioDanger
                    : panelStyles.stripRatioWarning
                }
                style={{ width: `${Math.max(4, topFailureGroup?.sharePct ?? 12).toFixed(1)}%` }}
              />
            )
          ) : null}
        </div>

        <div className={panelStyles.stripFooter}>
          {!hasCalls ? (
            <span>{t('usage_analytics.telemetry_kpi_no_samples')}</span>
          ) : topFailureGroup ? (
            <>
              <span className={panelStyles.stripFooterEllipsis} title={topFailureGroup.label}>
                {topFailureGroup.label}
              </span>
              <span>
                {t('usage_analytics.stability_strip_hit_count', {
                  count: formatCompactNumber(topFailureGroup.calls),
                })}
              </span>
            </>
          ) : (
            <span className={panelStyles.stripFooterSuccess}>
              {t('usage_analytics.stability_strip_no_affected')}
            </span>
          )}
        </div>
      </div>

      {/* Zone 4: Model Substitution Anomalies */}
      <div className={panelStyles.stripCell} data-testid="stability-summary-substitutions">
        <div className={panelStyles.stripHeader}>
          <span className={panelStyles.stripTitleGroup}>
            <span
              className={[
                panelStyles.stripDot,
                subTone === 'warn'
                  ? panelStyles.stripDotWarning
                  : subTone === 'good'
                    ? panelStyles.stripDotSuccess
                    : panelStyles.stripDotNeutral,
              ].join(' ')}
              aria-hidden="true"
            />
            <span className={panelStyles.stripTitle}>
              {t('usage_analytics.stability_strip_sub_title')}
            </span>
          </span>
          <span className={panelStyles.stripMetaCount}>
            {hasCalls
              ? t('usage_analytics.stability_strip_sub_pairs', {
                  count: substitutionPairCountDisplay,
                })
              : UNAVAILABLE_COST_DISPLAY}
          </span>
        </div>

        <div className={panelStyles.stripHeroRow}>
          <strong
            className={[
              panelStyles.stripHeroValue,
              subTone === 'warn' ? panelStyles.stripHeroWarning : '',
            ]
              .filter(Boolean)
              .join(' ')}
          >
            {!hasCalls || subUnobservedOnly
              ? UNAVAILABLE_COST_DISPLAY
              : formatCompactNumber(anomalySummary.count)}
          </strong>
        </div>

        <div className={panelStyles.stripGaugeTrack} aria-hidden="true">
          {hasCalls && !subUnobservedOnly ? (
            anomalySummary.count === 0 ? (
              !subCoverageIncomplete ? (
                <div className={panelStyles.stripRatioSuccess} style={{ width: '100%' }} />
              ) : null
            ) : (
              <div
                className={panelStyles.stripRatioWarning}
                style={{ width: `${Math.max(4, anomalySummary.sharePct).toFixed(1)}%` }}
              />
            )
          ) : null}
        </div>

        <div className={panelStyles.stripFooter}>
          {!hasCalls ? (
            <span>{t('usage_analytics.telemetry_kpi_no_samples')}</span>
          ) : subUnobservedOnly ? (
            <span>
              {t('usage_analytics.stability_strip_sub_unobserved', {
                count: formatCompactNumber(missingResponseModelCalls),
              })}
            </span>
          ) : anomalySummary.count === 0 ? (
            subCoverageMissing ? (
              <span>
                {t('usage_analytics.stability_strip_sub_partial', {
                  count: formatCompactNumber(missingResponseModelCalls),
                })}
              </span>
            ) : subPairsCapped ? (
              <span>
                {t('usage_analytics.stability_strip_sub_capped', {
                  cap: SUBSTITUTION_PAIR_SERVER_CAP,
                })}
              </span>
            ) : (
              <span className={panelStyles.stripFooterSuccess}>
                {t('usage_analytics.stability_strip_sub_clean')}
              </span>
            )
          ) : (
            <>
              <span>
                {t('usage_analytics.stability_strip_sub_calls', {
                  count: formatCompactNumber(anomalySummary.calls),
                })}
              </span>
              <span className={panelStyles.stripFooterWarning}>
                {`${anomalySummary.sharePct.toFixed(1)}%`}
              </span>
            </>
          )}
        </div>
      </div>
    </section>
  );
}

function groupLabelOf(
  group: AnalyticsFailureGroup,
  credentialDisplayContext?: UsageCredentialDisplayContext
): string {
  const provider = group.provider?.trim();
  const model = group.model?.trim();
  if (provider && model) return `${provider} · ${model}`;
  if (provider) return provider;
  if (model) return model;
  if (group.credential?.trim()) {
    return resolveCredentialMetadata(group.credential, credentialDisplayContext).label;
  }
  return UNAVAILABLE_COST_DISPLAY;
}
