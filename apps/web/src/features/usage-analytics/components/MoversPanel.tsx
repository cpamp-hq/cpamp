import { useMemo } from 'react';
import { useTranslation } from 'react-i18next';
import { EmptyState } from '@/components/ui/EmptyState';
import { SegmentedTabs, type SegmentedTabItem } from '@/components/ui/SegmentedTabs';
import type {
  AnalyticsTelemetryDimension,
  AnalyticsTelemetryMover,
  AnalyticsTelemetryResponse,
} from '@/services/api/usageService';
import { formatCompactNumber, UNAVAILABLE_COST_DISPLAY } from '@/utils/usage';
import { resolveCredentialMetadata } from '../model/filters';
import type { UsageCredentialDisplayContext } from '../model/types';
import { AnalyticsEntityIcon } from './AnalyticsEntityIcon';
import styles from '../UsageAnalyticsPage.module.scss';
import panelStyles from './PerformancePanels.module.scss';
export interface MoversPanelProps {
  movers: AnalyticsTelemetryResponse['movers'];
  dimension: AnalyticsTelemetryDimension;
  selectedDimension?: AnalyticsTelemetryDimension;
  onDimensionChange?: (dimension: AnalyticsTelemetryDimension) => void;
  isTransitioning?: boolean;
  credentialDisplayContext?: UsageCredentialDisplayContext;
}

const formatDeltaPercent = (deltaPct: number | null): string => {
  if (deltaPct === null || !Number.isFinite(deltaPct)) return UNAVAILABLE_COST_DISPLAY;
  const sign = deltaPct > 0 ? '+' : '';
  return `${sign}${deltaPct.toFixed(1)}%`;
};

const formatZScore = (zScore: number | null): string => {
  if (zScore === null || !Number.isFinite(zScore)) return UNAVAILABLE_COST_DISPLAY;
  const sign = zScore > 0 ? '+' : '';
  return `z = ${sign}${zScore.toFixed(1)}`;
};

export function MoversPanel({
  movers,
  dimension,
  selectedDimension,
  onDimensionChange,
  isTransitioning = false,
  credentialDisplayContext,
}: MoversPanelProps) {
  const { t } = useTranslation();

  const dimensionTabs = useMemo<SegmentedTabItem<AnalyticsTelemetryDimension>[]>(
    () => [
      { id: 'model', label: t('usage_analytics.dimension_model') },
      { id: 'provider', label: t('usage_analytics.dimension_provider') },
      { id: 'credential', label: t('usage_analytics.dimension_credential') },
    ],
    [t]
  );
  const baselineBadgeLabel =
    movers.baseline_mode === 'robust'
      ? t('usage_analytics.telemetry_baseline_robust')
      : movers.baseline_mode === 'raw'
        ? t('usage_analytics.telemetry_baseline_raw')
        : t('usage_analytics.telemetry_baseline_unavailable');

  const renderMoverRow = (mover: AnalyticsTelemetryMover, idx: number) => {
    const label =
      dimension === 'credential'
        ? resolveCredentialMetadata(mover.key, credentialDisplayContext).label
        : mover.key || UNAVAILABLE_COST_DISPLAY;

    const hasZScore = mover.z_score !== null && Number.isFinite(mover.z_score);
    const isNew = mover.kind === 'new';
    const isSilent = mover.kind === 'silent';
    const isRiser = mover.direction === 'riser';
    const zScoreText = !isNew && hasZScore ? formatZScore(mover.z_score) : undefined;
    const rowTitle = zScoreText ? `${label} · ${zScoreText}` : label;

    const scaleMax = Math.max(mover.current_calls, mover.baseline_calls, 1);
    const currentPct = Math.min(100, Math.max(0, (mover.current_calls / scaleMax) * 100));
    const baselinePct = Math.min(98, Math.max(2, (mover.baseline_calls / scaleMax) * 100));

    const deltaNode = isNew ? (
      <span className={`${panelStyles.moverDeltaValue} ${panelStyles.moverDeltaNew}`}>
        {t('usage_analytics.telemetry_mover_new_calls', {
          calls: formatCompactNumber(mover.current_calls),
        })}
      </span>
    ) : isSilent ? (
      <span className={`${panelStyles.moverDeltaValue} ${panelStyles.moverDeltaSilent}`}>
        {t('usage_analytics.telemetry_mover_silent')}
      </span>
    ) : (
      <span
        className={[
          panelStyles.moverDeltaValue,
          isRiser ? panelStyles.moverDeltaUp : panelStyles.moverDeltaDown,
        ].join(' ')}
      >
        {formatDeltaPercent(mover.delta_pct)}
      </span>
    );

    return (
      <li
        key={`${mover.direction}-${mover.key}-${idx}`}
        className={panelStyles.moverRow}
        title={rowTitle}
        data-z-score={zScoreText}
      >
        <div className={panelStyles.moverTopRow}>
          <span className={panelStyles.moverName}>
            <AnalyticsEntityIcon
              candidates={[label, mover.key]}
              kind={dimension}
              size={14}
              className={panelStyles.entityBrandIcon}
            />
            <span className={panelStyles.entityNameEllipsis}>{label}</span>
          </span>
          {deltaNode}
        </div>
        <div className={panelStyles.moverCompareTrack} aria-hidden="true">
          <span
            className={[
              panelStyles.moverCompareFill,
              isRiser ? panelStyles.moverCompareFillUp : panelStyles.moverCompareFillDown,
            ].join(' ')}
            style={{ width: `${currentPct.toFixed(1)}%` }}
          />
          {mover.baseline_calls > 0 ? (
            <span
              className={panelStyles.moverBaselineTick}
              style={{ left: `${baselinePct.toFixed(1)}%` }}
            />
          ) : null}
        </div>
        <div className={panelStyles.moverBoundsRow}>
          <span>
            {t('usage_analytics.telemetry_mover_baseline_label', {
              value: formatCompactNumber(mover.baseline_calls),
            })}
          </span>
          <span>
            {t('usage_analytics.telemetry_mover_current_label', {
              value: formatCompactNumber(mover.current_calls),
            })}
          </span>
        </div>
      </li>
    );
  };

  return (
    <section
      className={styles.panelCard}
      aria-busy={isTransitioning || undefined}
      data-testid="telemetry-movers-panel"
    >
      <div className={styles.panelHeader}>
        <div className={styles.panelTitleGroup}>
          <h3 className={styles.panelTitle}>{t('usage_analytics.telemetry_movers_title')}</h3>
        </div>
        <div className={panelStyles.moversControlsRow}>
          <span
            className={panelStyles.moversBaselineCaption}
            data-testid="movers-baseline-mode-badge"
          >
            {baselineBadgeLabel}
          </span>
          {onDimensionChange ? (
            <SegmentedTabs
              items={dimensionTabs}
              activeTab={selectedDimension ?? dimension}
              ariaLabel={t('usage_analytics.telemetry_dimension_label')}
              onChange={onDimensionChange}
              size="sm"
              variant="joined"
              responsiveFullWidth={false}
              roleMode="group"
              idBase="movers-dimension"
            />
          ) : null}
        </div>
      </div>

      {movers.baseline_mode === 'unavailable' ? (
        <div data-testid="movers-baseline-unavailable">
          <EmptyState
            variant="canvas"
            title={t('usage_analytics.telemetry_movers_baseline_unavailable_title')}
            description={t('usage_analytics.telemetry_movers_baseline_unavailable_description')}
          />
        </div>
      ) : movers.risers.length === 0 && movers.fallers.length === 0 ? (
        <div data-testid="movers-empty">
          <EmptyState
            variant="canvas"
            title={t('usage_analytics.telemetry_movers_empty_title')}
            description={t('usage_analytics.telemetry_movers_empty_description')}
          />
        </div>
      ) : (
        <div className={panelStyles.moversSplitGrid}>
          <div className={panelStyles.moversSplitCol} data-testid="movers-risers-column">
            <div className={panelStyles.moversColHeader}>
              <h4 className={panelStyles.moversColTitle}>
                <span
                  className={`${panelStyles.moversColDot} ${panelStyles.moversColDotUp}`}
                  aria-hidden="true"
                />
                <span>{t('usage_analytics.telemetry_movers_risers')}</span>
              </h4>
              <span className={panelStyles.moversColCount}>{movers.risers.length}</span>
            </div>
            {movers.risers.length === 0 ? (
              <p className={panelStyles.moversColEmpty}>
                {t('usage_analytics.telemetry_movers_no_risers')}
              </p>
            ) : (
              <ul className={panelStyles.moversList}>
                {movers.risers.map((mover, idx) => renderMoverRow(mover, idx))}
              </ul>
            )}
          </div>

          <div className={panelStyles.moversSplitCol} data-testid="movers-fallers-column">
            <div className={panelStyles.moversColHeader}>
              <h4 className={panelStyles.moversColTitle}>
                <span
                  className={`${panelStyles.moversColDot} ${panelStyles.moversColDotDown}`}
                  aria-hidden="true"
                />
                <span>{t('usage_analytics.telemetry_movers_fallers')}</span>
              </h4>
              <span className={panelStyles.moversColCount}>{movers.fallers.length}</span>
            </div>
            {movers.fallers.length === 0 ? (
              <p className={panelStyles.moversColEmpty}>
                {t('usage_analytics.telemetry_movers_no_fallers')}
              </p>
            ) : (
              <ul className={panelStyles.moversList}>
                {movers.fallers.map((mover, idx) => renderMoverRow(mover, idx))}
              </ul>
            )}
          </div>
        </div>
      )}
    </section>
  );
}
