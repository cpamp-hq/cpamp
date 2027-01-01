import { useMemo, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { SegmentedTabs, type SegmentedTabItem } from '@/components/ui/SegmentedTabs';
import { IconInfo } from '@/components/ui/icons';
import { useThemeStore } from '@/stores';
import { formatCompactNumber, UNAVAILABLE_COST_DISPLAY } from '@/utils/usage';
import { CostEfficiencyScatterChart } from '../charts/CostEfficiencyScatterChart';
import type { UseUsageAnalyticsReturn } from '../hooks/useUsageAnalytics';
import { selectEfficiencyRows } from '../model/csvExport';
import { formatUsageUsd, type CubeEntityRow } from '../model/cubePivot';
import { resolveAnalyticsEntityIcon } from '../model/entityIcons';
import { resolveQuotaHistoryTargetForCubeRow } from '../model/quotaHistoryTarget';
import type { EntityDrawerTarget } from './EntityDetailDrawer';
import pageStyles from '../UsageAnalyticsPage.module.scss';
import styles from './EfficiencyTab.module.scss';

export type EfficiencyDimension = 'models' | 'providers' | 'apiKeys' | 'credentials';

export interface EfficiencyTabProps {
  usage: UseUsageAnalyticsReturn;
  dimension?: EfficiencyDimension;
  onDimensionChange?: (dimension: EfficiencyDimension) => void;
  includePartial?: boolean;
  onIncludePartialChange?: (includePartial: boolean) => void;
  onInspectEntity: (target: EntityDrawerTarget) => void;
  onInspectQuotaHistory?: (row: CubeEntityRow) => void;
}
const formatSignedUsd = (value: number): string => {
  const abs = Math.abs(value);
  if (abs < 1e-9) return formatUsageUsd(0);
  const formatted = formatUsageUsd(abs);
  return value > 0 ? `+${formatted}` : `-${formatted}`;
};

const formatSignedPct = (ratio: number): string => {
  const pct = ratio * 100;
  if (Math.abs(pct) < 0.05) return '0.0%';
  return `${pct > 0 ? '+' : ''}${pct.toFixed(1)}%`;
};

export function EfficiencyTab({
  usage,
  dimension: controlledDimension,
  onDimensionChange,
  includePartial: controlledIncludePartial,
  onIncludePartialChange,
  onInspectEntity,
  onInspectQuotaHistory,
}: EfficiencyTabProps) {
  const { t } = useTranslation();
  const resolvedTheme = useThemeStore((state) => state.resolvedTheme);
  const [localDimension, setLocalDimension] = useState<EfficiencyDimension>('models');
  const dimension = controlledDimension ?? localDimension;
  const setDimension = onDimensionChange ?? setLocalDimension;
  const [localIncludePartial, setLocalIncludePartial] = useState(false);
  const includePartial = controlledIncludePartial ?? localIncludePartial;
  const setIncludePartial = onIncludePartialChange ?? setLocalIncludePartial;
  const pricingUnavailable = usage.pricingUnavailable;
  const headline = usage.headlineMetrics;
  const cacheEcon = headline.cacheEconomics;

  const dimensionTabs = useMemo<SegmentedTabItem<EfficiencyDimension>[]>(
    () => [
      { id: 'models', label: t('usage_analytics.dimension_model'), testId: 'efficiency-dim-models' },
      {
        id: 'providers',
        label: t('usage_analytics.dimension_provider'),
        testId: 'efficiency-dim-providers',
      },
      {
        id: 'apiKeys',
        label: t('usage_analytics.dimension_apiKey'),
        testId: 'efficiency-dim-apikeys',
      },
      {
        id: 'credentials',
        label: t('usage_analytics.dimension_credential'),
        testId: 'efficiency-dim-credentials',
      },
    ],
    [t]
  );

  const rawRows = useMemo<CubeEntityRow[]>(() => {
    if (dimension === 'providers') return usage.rankings.providers;
    if (dimension === 'apiKeys') return usage.rankings.apiKeys;
    if (dimension === 'credentials') return usage.rankings.credentials;
    return usage.rankings.models;
  }, [dimension, usage.rankings]);

  const { partialRows, visibleRows } = useMemo(
    () => selectEfficiencyRows(rawRows, includePartial),
    [rawRows, includePartial]
  );

  const maxPositiveSavingsUsd = useMemo(
    () =>
      visibleRows.reduce((max, item) => {
        const val = item.cacheEconomics.savingsUsd;
        return val !== null && val > max ? val : max;
      }, 0),
    [visibleRows]
  );

  const scopeTabs = useMemo<SegmentedTabItem<'complete' | 'all'>[]>(
    () => [
      {
        id: 'complete',
        label: t('usage_analytics.efficiency_scope_complete'),
        testId: 'efficiency-scope-complete',
      },
      {
        id: 'all',
        label: t('usage_analytics.efficiency_scope_all', { count: partialRows.length }),
        testId: 'efficiency-scope-all',
      },
    ],
    [t, partialRows.length]
  );

  const headlineBlendedDisplay =
    pricingUnavailable || headline.blendedCostPer1M === null
      ? UNAVAILABLE_COST_DISPLAY
      : `${formatUsageUsd(headline.blendedCostPer1M)} / 1M`;

  const headlinePerCallDisplay =
    pricingUnavailable || headline.costUsd === null || headline.pricedCalls <= 0
      ? UNAVAILABLE_COST_DISPLAY
      : formatUsageUsd(headline.costUsd / headline.pricedCalls);

  const hasSimCoverage = !pricingUnavailable && cacheEcon.simCalls > 0;
  const savingsUsd = hasSimCoverage ? cacheEcon.savingsUsd : null;
  const isNegativeSavings = savingsUsd !== null && savingsUsd < -1e-9;
  const isPositiveSavings = savingsUsd !== null && savingsUsd > 1e-9;
  const cacheSimReason = usage.cube?.pricing?.cache_sim_unavailable_reason;

  const cacheUnavailableNote = pricingUnavailable
    ? t('usage_analytics.efficiency_cache_unavailable_no_pricing')
    : cacheSimReason === 'budget_exceeded'
      ? t('usage_analytics.efficiency_cache_unavailable_budget')
      : cacheSimReason === 'archive_coverage'
        ? t('usage_analytics.efficiency_cache_unavailable_archive')
        : cacheSimReason === 'key_limit'
          ? t('usage_analytics.efficiency_cache_unavailable_key_limit')
          : t('usage_analytics.efficiency_cache_unavailable_generic');

  const anatomy = usage.tokenAnatomy;
  const hasInputTokens =
    Boolean(anatomy) &&
    anatomy.uncachedInput + anatomy.cacheRead + anatomy.cacheWrite > 0;
  const cacheHitRateDisplay = hasInputTokens
    ? `${(anatomy.cacheHitRate * 100).toFixed(1)}%`
    : UNAVAILABLE_COST_DISPLAY;

  const pricedCoveragePct = Math.round(headline.pricedRatio * 100);
  const simCoveragePct = Math.round(cacheEcon.coverageRatio * 100);
  const hasPartialSimCoverage =
    !pricingUnavailable &&
    cacheEcon.totalCalls > 0 &&
    cacheEcon.simCalls < cacheEcon.totalCalls;
  const coverageTooltip = hasPartialSimCoverage
    ? [
        t('usage_analytics.efficiency_coverage_tooltip', {
          simCalls: formatCompactNumber(cacheEcon.simCalls),
          totalCalls: formatCompactNumber(cacheEcon.totalCalls),
        }),
        !hasSimCoverage ? cacheUnavailableNote : '',
      ]
        .filter(Boolean)
        .join(' · ')
    : undefined;
  const handleSelectRow = (row: CubeEntityRow) => {
    onInspectEntity({ kind: 'cube', row });
  };
  return (
    <div className={styles.efficiencyLayout} data-testid="efficiency-tab">
      <section className={styles.summaryStrip} data-testid="efficiency-summary-strip">
        <div className={styles.stripCell}>
          <div className={styles.stripLabelRow}>
            <span className={styles.stripLabel}>{t('usage_analytics.efficiency_strip_unit_cost')}</span>
          </div>
          <strong className={styles.stripValue} data-testid="efficiency-blended-cost">
            {headlineBlendedDisplay}
          </strong>
          <div className={styles.stripSubRow}>
            <span>
              {t('usage_analytics.efficiency_strip_per_call', { value: headlinePerCallDisplay })}
            </span>
            <span className={styles.stripDivider}>·</span>
            <span>
              {t('usage_analytics.efficiency_strip_priced_tokens', {
                tokens: formatCompactNumber(headline.pricedTotalTokens),
              })}
            </span>
          </div>
        </div>

        <div className={styles.stripCell}>
          <div className={styles.stripLabelRow}>
            <span className={styles.stripLabel}>
              {isNegativeSavings
                ? t('usage_analytics.efficiency_strip_cache_surcharge')
                : t('usage_analytics.efficiency_strip_cache_savings')}
            </span>
          </div>
          <strong
            className={[
              styles.stripValue,
              isPositiveSavings ? styles.stripValuePositive : '',
              isNegativeSavings ? styles.stripValueWarning : '',
            ]
              .filter(Boolean)
              .join(' ')}
            data-testid="efficiency-cache-savings"
          >
            {savingsUsd !== null ? formatSignedUsd(savingsUsd) : UNAVAILABLE_COST_DISPLAY}
          </strong>
          <div className={styles.stripSubRow}>
            {hasSimCoverage && cacheEcon.savingsRate !== null ? (
              <>
                <span>
                  {t('usage_analytics.efficiency_strip_cache_rate', {
                    rate: formatSignedPct(cacheEcon.savingsRate),
                  })}
                </span>
                <span className={styles.stripDivider}>·</span>
              </>
            ) : null}
            <span data-testid="efficiency-cache-savings-note">
              {hasSimCoverage
                ? `${t('usage_analytics.efficiency_strip_actual_label', {
                    value: formatUsageUsd(cacheEcon.actualCostUsd),
                  })} / ${t('usage_analytics.efficiency_strip_nocache_label', {
                    value: formatUsageUsd(cacheEcon.noCacheCostUsd),
                  })}`
                : cacheUnavailableNote}
            </span>
          </div>
        </div>

        <div className={styles.stripCell}>
          <div className={styles.stripLabelRow}>
            <span className={styles.stripLabel}>
              {t('usage_analytics.efficiency_strip_cache_hit_rate')}
            </span>
          </div>
          <strong className={styles.stripValue} data-testid="efficiency-cache-hit-rate">
            {cacheHitRateDisplay}
          </strong>
          <div className={styles.stripSubRow}>
            <span>
              {t('usage_analytics.efficiency_strip_cache_rw', {
                read: formatCompactNumber(anatomy?.cacheRead ?? 0),
                write: formatCompactNumber(anatomy?.cacheWrite ?? 0),
              })}
            </span>
          </div>
        </div>
        <div className={styles.stripCell}>
          <div className={styles.stripLabelRow}>
            <span className={styles.stripLabel}>{t('usage_analytics.efficiency_strip_coverage')}</span>
            {coverageTooltip ? (
              <span
                className={styles.coverageInfoIcon}
                title={coverageTooltip}
                aria-label={coverageTooltip}
                data-testid="efficiency-coverage-tooltip"
              >
                <IconInfo size={13} />
              </span>
            ) : null}
          </div>
          <div className={styles.coveragePair}>
            <div className={styles.coveragePairItem}>
              <span className={styles.coveragePairLabel}>
                {t('usage_analytics.efficiency_strip_priced_short')}
              </span>
              <strong className={styles.stripValue} data-testid="efficiency-priced-coverage-pct">
                {pricingUnavailable ? UNAVAILABLE_COST_DISPLAY : `${pricedCoveragePct}%`}
              </strong>
            </div>
            <span className={styles.coveragePairDivider} aria-hidden="true" />
            <div className={styles.coveragePairItem}>
              <span className={styles.coveragePairLabel}>
                {t('usage_analytics.efficiency_strip_sim_short')}
              </span>
              <strong
                className={[
                  styles.stripValue,
                  !pricingUnavailable && simCoveragePct < pricedCoveragePct
                    ? styles.stripValueMuted
                    : '',
                ]
                  .filter(Boolean)
                  .join(' ')}
                data-testid="efficiency-coverage-pct"
              >
                {pricingUnavailable ? UNAVAILABLE_COST_DISPLAY : `${simCoveragePct}%`}
              </strong>
            </div>
          </div>
          <div className={styles.stripSubRow}>
            <span>
              {t('usage_analytics.efficiency_strip_coverage_samples', {
                priced: formatCompactNumber(headline.pricedCalls),
                sim: formatCompactNumber(cacheEcon.simCalls),
                total: formatCompactNumber(cacheEcon.totalCalls),
              })}
            </span>
          </div>
        </div>
      </section>

      <section className={pageStyles.panelCard} data-testid="efficiency-scatter-panel">
        <div className={pageStyles.panelHeader}>
          <div className={pageStyles.panelTitleGroup}>
            <h2 className={pageStyles.panelTitle}>
              {t('usage_analytics.efficiency_scatter_title')}
            </h2>
          </div>
          <div className={pageStyles.panelActions}>
            <SegmentedTabs
              items={dimensionTabs}
              activeTab={dimension}
              onChange={setDimension}
              ariaLabel={t('usage_analytics.efficiency_scatter_title')}
              size="sm"
              variant="joined"
              responsiveFullWidth={false}
              roleMode="group"
              idBase="efficiency-dimension"
            />
          </div>
        </div>

        <CostEfficiencyScatterChart
          rows={visibleRows}
          pricingUnavailable={pricingUnavailable}
          onSelectEntity={handleSelectRow}
        />
      </section>

      <section className={pageStyles.panelCard} data-testid="efficiency-ranking-panel">
        <div className={pageStyles.panelHeader}>
          <div className={pageStyles.panelTitleGroup}>
            <h2 className={pageStyles.panelTitle}>
              {t('usage_analytics.efficiency_table_title')}
            </h2>
          </div>
          {partialRows.length > 0 ? (
            <div
              className={pageStyles.panelActions}
              data-testid="efficiency-include-partial-toggle"
            >
              <SegmentedTabs
                items={scopeTabs}
                activeTab={includePartial ? 'all' : 'complete'}
                onChange={(nextScope) => setIncludePartial(nextScope === 'all')}
                ariaLabel={t('usage_analytics.efficiency_scope_aria')}
                size="sm"
                variant="joined"
                responsiveFullWidth={false}
                roleMode="group"
                idBase="efficiency-coverage-scope"
              />
            </div>
          ) : null}
        </div>

        {pricingUnavailable || visibleRows.length === 0 ? (
          <div className={styles.emptyBlock} data-testid="efficiency-table-empty">
            {pricingUnavailable
              ? t('usage_analytics.efficiency_scatter_pricing_unavailable')
              : t('usage_analytics.efficiency_scatter_empty')}
          </div>
        ) : (
          <div className={styles.tableWrap}>
            <table className={styles.table} data-testid="efficiency-ranking-table">
              <thead>
                <tr>
                  <th>{t('usage_analytics.efficiency_col_entity')}</th>
                  <th className={styles.numCol}>
                    {t('usage_analytics.efficiency_col_priced_tokens')}
                  </th>
                  <th className={styles.numCol}>
                    {t('usage_analytics.efficiency_col_blended_cost')}
                  </th>
                  <th className={styles.numCol}>
                    {t('usage_analytics.efficiency_col_cost_per_call')}
                  </th>
                  <th
                    className={styles.numCol}
                    title={!hasSimCoverage ? cacheUnavailableNote : undefined}
                  >
                    {t('usage_analytics.efficiency_col_cache_savings')}
                  </th>
                  <th className={styles.numCol}>{t('usage_analytics.efficiency_col_coverage')}</th>
                  {dimension === 'credentials' && onInspectQuotaHistory ? (
                    <th className={styles.actionCol} aria-label={t('quota_history.open_button')} />
                  ) : null}
                </tr>
              </thead>
              <tbody>
                {visibleRows.map((row) => {
                  const brandIcon =
                    row.dimension === 'apiKey'
                      ? null
                      : resolveAnalyticsEntityIcon(
                          row.dimension === 'credential'
                            ? [row.provider, row.label, row.rawKey]
                            : [row.label, row.rawKey],
                          resolvedTheme,
                          row.dimension
                        );
                  const rowCoveragePct =
                    row.calls > 0 ? Math.round((row.pricedCalls / row.calls) * 100) : 0;
                  const rowSavings = row.cacheEconomics.savingsUsd;
                  const rowSavingsRate = row.cacheEconomics.savingsRate;
                  return (
                    <tr
                      key={row.id}
                      onClick={() => handleSelectRow(row)}
                      data-testid={`efficiency-row-${row.id}`}
                    >
                      <td>
                        <button
                          type="button"
                          className={styles.entityInspectBtn}
                          onClick={(event) => {
                            event.stopPropagation();
                            handleSelectRow(row);
                          }}
                          data-testid={`efficiency-inspect-${row.id}`}
                        >
                          {brandIcon ? (
                            <img
                              src={brandIcon}
                              alt=""
                              aria-hidden="true"
                              className={styles.entityIcon}
                            />
                          ) : null}
                          <span className={styles.entityName} title={row.label}>
                            {row.label}
                          </span>
                        </button>
                      </td>
                      <td className={styles.numCol}>
                        {formatCompactNumber(row.pricedTotalTokens)}
                      </td>
                      <td className={styles.numCol}>
                        {row.blendedCostPer1M !== null
                          ? formatUsageUsd(row.blendedCostPer1M)
                          : UNAVAILABLE_COST_DISPLAY}
                      </td>
                      <td className={styles.numCol}>
                        {row.costPerCall !== null
                          ? formatUsageUsd(row.costPerCall)
                          : UNAVAILABLE_COST_DISPLAY}
                      </td>
                      <td className={styles.numCol}>
                        {rowSavings !== null ? (
                          rowSavings > 1e-9 ? (
                            <div
                              className={styles.savingsCell}
                              data-testid={`efficiency-savings-cell-${row.id}`}
                            >
                              <div className={styles.savingsValueRow}>
                                <span className={styles.savingsAmount}>
                                  {formatUsageUsd(rowSavings)}
                                </span>
                                {rowSavingsRate !== null && rowSavingsRate > 0.0005 ? (
                                  <span
                                    className={[
                                      styles.savingsRatePill,
                                      rowSavingsRate >= 0.5
                                        ? styles.savingsRateHigh
                                        : styles.savingsRateModerate,
                                    ].join(' ')}
                                    data-savings-tier={rowSavingsRate >= 0.5 ? 'high' : 'moderate'}
                                  >
                                    {(rowSavingsRate * 100).toFixed(1)}%
                                  </span>
                                ) : null}
                              </div>
                              {maxPositiveSavingsUsd > 0 ? (
                                <div className={styles.savingsBarTrack} aria-hidden="true">
                                  <div
                                    className={styles.savingsBarFill}
                                    data-testid={`efficiency-savings-bar-${row.id}`}
                                    style={{
                                      width: `${Math.max(4, Math.min(100, (rowSavings / maxPositiveSavingsUsd) * 100)).toFixed(1)}%`,
                                    }}
                                  />
                                </div>
                              ) : null}
                            </div>
                          ) : rowSavings < -1e-9 ? (
                            <div
                              className={styles.savingsCell}
                              data-testid={`efficiency-savings-cell-${row.id}`}
                            >
                              <div className={styles.savingsValueRow}>
                                <span className={styles.savingsAmountNegative}>
                                  {formatSignedUsd(rowSavings)}
                                </span>
                                {rowSavingsRate !== null && rowSavingsRate < -0.0005 ? (
                                  <span
                                    className={`${styles.savingsRatePill} ${styles.savingsRateNegative}`}
                                    data-savings-tier="negative"
                                  >
                                    {formatSignedPct(rowSavingsRate)}
                                  </span>
                                ) : null}
                              </div>
                            </div>
                          ) : (
                            <span
                              className={styles.mutedValue}
                              data-testid={`efficiency-savings-cell-${row.id}`}
                            >
                              {formatUsageUsd(0)}
                            </span>
                          )
                        ) : (
                          <span
                            className={styles.mutedValue}
                            title={!hasSimCoverage ? cacheUnavailableNote : undefined}
                          >
                            {UNAVAILABLE_COST_DISPLAY}
                          </span>
                        )}
                      </td>
                      <td className={styles.numCol}>
                        <span
                          className={[
                            styles.coveragePill,
                            !row.isCompletePricing ? styles.coveragePillPartial : '',
                          ]
                            .filter(Boolean)
                            .join(' ')}
                        >
                          {rowCoveragePct}%
                        </span>
                      </td>
                      {dimension === 'credentials' && onInspectQuotaHistory ? (
                        <td className={styles.actionCol}>
                          {resolveQuotaHistoryTargetForCubeRow(
                            row,
                            usage.credentialDisplayContext
                          ) ? (
                            <button
                              type="button"
                              className={styles.quotaHistoryBtn}
                              onClick={(event) => {
                                event.stopPropagation();
                                onInspectQuotaHistory(row);
                              }}
                              data-testid={`efficiency-quota-history-${row.id}`}
                            >
                              {t('quota_history.open_button')}
                            </button>
                          ) : null}
                        </td>
                      ) : null}
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        )}
      </section>
    </div>
  );
}
