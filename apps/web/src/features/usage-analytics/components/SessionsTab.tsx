import { useId, useState, type CSSProperties } from 'react';
import { useTranslation } from 'react-i18next';
import { LocalizedPaginationFooter } from '@/components/common/LocalizedPaginationFooter';
import { Button } from '@/components/ui/Button';
import { EmptyState } from '@/components/ui/EmptyState';
import { SegmentedTabs } from '@/components/ui/SegmentedTabs';
import { WorkspaceTableSkeleton } from '@/components/ui/Skeleton';
import { IconChevronDown, IconChevronRight } from '@/components/ui/icons';
import { formatCompactNumber } from '@/utils/usage';
import type { useSessions } from '../hooks/useSessions';
import { AnalyticsEntityIcon } from './AnalyticsEntityIcon';
import { SessionCostCell } from './SessionCostCell';
import { SessionDetailDrawer } from './SessionDetailDrawer';
import { SessionIdentityIcon } from './SessionIdentityIcon';
import {
  cacheRateTone,
  compactMoney,
  compactSessionDate,
  money,
  rate,
  sessionDate,
  sessionDuration,
  sessionIdentityParts,
  successRateTone,
} from '../model/sessionFormat';
import pageStyles from '../UsageAnalyticsPage.module.scss';
import styles from './SessionsTab.module.scss';

type BreakdownMode = 'cost' | 'requests';

interface BreakdownSegment {
  key: 'root' | 'child' | 'unattributed';
  label: string;
  valueText: string;
  exactTitle: string;
  share: number;
  meta?: string;
  toneClass: string;
}

const KNOWN_ANOMALIES = ['missing_parent', 'cycle', 'cross_root', 'multiple_parents', 'untrusted_session'];

export function SessionsTab({ state }: { state: ReturnType<typeof useSessions> }) {
  const { t, i18n } = useTranslation();
  const [showIssues, setShowIssues] = useState(false);
  const [breakdownMode, setBreakdownMode] = useState<BreakdownMode>('cost');
  const [hoveredSeg, setHoveredSeg] = useState<string | null>(null);
  const issuesId = useId();
  const n = (value: number) => value.toLocaleString(i18n.language);

  const snapshot = state.snapshot;
  const page = snapshot?.pages[snapshot.page];
  const root = page?.summary.root_metrics;
  const child = page?.summary.child_metrics;

  const rootCost = root?.cost_usd ?? null;
  const childCost = child?.cost_usd ?? null;
  const totalKnownCost =
    rootCost !== null && childCost !== null
      ? rootCost + childCost
      : rootCost !== null
        ? rootCost
        : childCost;
  const costAvailable =
    totalKnownCost !== null &&
    totalKnownCost > 0 &&
    Boolean(root && child && root.priced_requests + child.priced_requests === root.requests + child.requests);
  const effectiveBreakdownMode: BreakdownMode = breakdownMode === 'cost' && !costAvailable ? 'requests' : breakdownMode;

  const retainedReq = page?.coverage.retained_requests ?? 0;
  const attributedReq = page?.coverage.attributed_requests ?? 0;
  const attributionRatio = retainedReq > 0 ? attributedReq / retainedReq : null;
  const activeRoots = page?.summary.active_roots ?? 0;
  const avgReqPerRoot = activeRoots > 0 && attributedReq > 0 ? attributedReq / activeRoots : null;
  const totalPricedReq = (root?.priced_requests ?? 0) + (child?.priced_requests ?? 0);
  const totalAttrReq = (root?.requests ?? 0) + (child?.requests ?? 0);
  const hasPartialPricing = totalAttrReq > 0 && totalPricedReq < totalAttrReq;
  const avgCostPerRoot =
    activeRoots > 0 && totalKnownCost !== null && !hasPartialPricing
      ? totalKnownCost / activeRoots
      : null;
  const totalFailures = (root?.failed_requests ?? 0) + (child?.failed_requests ?? 0);
  const failureRate = totalAttrReq > 0 ? totalFailures / totalAttrReq : 0;

  const breakdownSegments: BreakdownSegment[] = (() => {
    if (!page || !root || !child) return [];
    if (effectiveBreakdownMode === 'cost' && totalKnownCost !== null && totalKnownCost > 0) {
      const rVal = rootCost ?? 0;
      const cVal = childCost ?? 0;
      const list: BreakdownSegment[] = [
        {
          key: 'root',
          label: t('usage_analytics.sessions_root_short'),
          valueText: compactMoney(rVal),
          exactTitle: `${t('usage_analytics.sessions_root_cost')}: ${money(rVal)}`,
          share: rVal / totalKnownCost,
          meta: root.cache_hit_rate !== null ? `${t('usage_analytics.sessions_cache')} ${rate(root.cache_hit_rate)}` : undefined,
          toneClass: styles.segRoot,
        },
        {
          key: 'child',
          label: t('usage_analytics.sessions_child_short'),
          valueText: compactMoney(cVal),
          exactTitle: `${t('usage_analytics.sessions_child_cost')}: ${money(cVal)}`,
          share: cVal / totalKnownCost,
          meta: child.cache_hit_rate !== null ? `${t('usage_analytics.sessions_cache')} ${rate(child.cache_hit_rate)}` : undefined,
          toneClass: styles.segChild,
        },
      ];
      return list.filter(item => item.share > 0);
    }

    const totalScopeReq = root.requests + child.requests + Math.max(0, page.summary.unattributed_requests);
    if (totalScopeReq <= 0) return [];
    const list: BreakdownSegment[] = [
      {
        key: 'root',
        label: t('usage_analytics.sessions_root_short'),
        valueText: formatCompactNumber(root.requests),
        exactTitle: `${t('usage_analytics.sessions_root_short')}: ${n(root.requests)}`,
        share: root.requests / totalScopeReq,
        meta: root.cache_hit_rate !== null ? `${t('usage_analytics.sessions_cache')} ${rate(root.cache_hit_rate)}` : undefined,
        toneClass: styles.segRoot,
      },
      {
        key: 'child',
        label: t('usage_analytics.sessions_child_short'),
        valueText: formatCompactNumber(child.requests),
        exactTitle: `${t('usage_analytics.sessions_child_short')}: ${n(child.requests)}`,
        share: child.requests / totalScopeReq,
        meta: child.cache_hit_rate !== null ? `${t('usage_analytics.sessions_cache')} ${rate(child.cache_hit_rate)}` : undefined,
        toneClass: styles.segChild,
      },
      {
        key: 'unattributed',
        label: t('usage_analytics.sessions_unattributed_label'),
        valueText: formatCompactNumber(page.summary.unattributed_requests),
        exactTitle: `${t('usage_analytics.sessions_unattributed_label')}: ${n(page.summary.unattributed_requests)}`,
        share: Math.max(0, page.summary.unattributed_requests) / totalScopeReq,
        toneClass: styles.segUnattributed,
      },
    ];
    return list.filter(item => item.share > 0);
  })();

  const issues = page ? Object.entries(page.summary.anomalies).filter(([, count]) => count > 0) : [];
  const unassigned = page?.summary.unattributed_requests ?? 0;
  const historicGap = Boolean(page?.coverage.is_truncated_by_retention || page?.coverage.is_incomplete);
  const activePage = snapshot?.page ?? 0;
  const rows = page?.rows ?? [];
  const total = page?.total ?? 0;

  const anomaly = (key: string) =>
    t(`usage_analytics.sessions_anomaly_${KNOWN_ANOMALIES.includes(key) ? key : 'unknown'}`);
  const issueShortLabel =
    unassigned > 0
      ? t('usage_analytics.sessions_unattributed_short', { count: n(unassigned) })
      : t('usage_analytics.sessions_data_issue');
  const issueFullTitle =
    unassigned > 0
      ? t('usage_analytics.sessions_unattributed', { count: n(unassigned) })
      : t('usage_analytics.sessions_data_issue');

  const isSelectedRow = (row: (typeof rows)[number]) => {
    if (!state.row) return false;
    if (state.row.reconcile_key && row.reconcile_key) return state.row.reconcile_key === row.reconcile_key;
    return state.row.ref === row.ref;
  };

  return (
    <section className={styles.root} data-testid="sessions-tab" aria-busy={state.loading || undefined}>
      {state.failure ? (
        <div role="alert" className={styles.notice}>
          <span>{t(`usage_analytics.sessions_error_${state.failure === 'other' ? 'generic' : state.failure}`)}</span>
          <Button size="sm" variant="secondary" onClick={state.retry}>{t('common.refresh')}</Button>
        </div>
      ) : null}

      {page && root && child ? (
        <section className={styles.heroCard} aria-label={t('usage_analytics.tab_sessions')}>
          <div className={styles.summary} data-testid="sessions-coverage">
            <div className={styles.summaryCell}>
              <div className={styles.kpiHead}>
                <span className={styles.kpiLabel}>{t('usage_analytics.sessions_attribution_rate')}</span>
                <span className={styles.kpiTopRight} title={`${n(attributedReq)} / ${n(retainedReq)}`}>
                  {n(attributedReq)} / {n(retainedReq)}
                </span>
              </div>
              <strong className={styles.kpiValue}>{rate(attributionRatio)}</strong>
              <div className={styles.kpiMeterTrack} aria-hidden="true">
                <span
                  className={styles.kpiMeterFill}
                  style={{ width: `${Math.min(100, Math.max(0, (attributionRatio ?? 0) * 100)).toFixed(1)}%` }}
                />
              </div>
              {issues.length > 0 ? (
                <button
                  type="button"
                  className={styles.attributionToggle}
                  aria-expanded={showIssues}
                  aria-controls={issuesId}
                  title={issueFullTitle}
                  onClick={() => setShowIssues(expanded => !expanded)}
                >
                  <span className={styles.issueDot} aria-hidden="true" />
                  <span>{issueShortLabel}</span>
                  <IconChevronDown size={12} className={styles.issueChevron} aria-hidden="true" />
                </button>
              ) : unassigned > 0 ? (
                <span className={styles.attributionNote} title={issueFullTitle}>
                  <span className={styles.issueDot} aria-hidden="true" />
                  <span>{issueShortLabel}</span>
                </span>
              ) : null}
            </div>

            <div className={styles.summaryCell}>
              <div className={styles.kpiHead}>
                <span className={styles.kpiLabel}>{t('usage_analytics.sessions_active_roots')}</span>
                {avgCostPerRoot !== null ? (
                  <span className={styles.kpiTopRight} title={money(avgCostPerRoot)}>
                    {compactMoney(avgCostPerRoot)}/{t('usage_analytics.sessions_session')}
                  </span>
                ) : null}
              </div>
              <strong className={styles.kpiValue}>{n(activeRoots)}</strong>
              <span className={styles.kpiSub}>
                {avgReqPerRoot !== null
                  ? t('usage_analytics.sessions_avg_per_root', {
                      requests: avgReqPerRoot.toLocaleString(i18n.language, { maximumFractionDigits: 1 }),
                    })
                  : t('usage_analytics.sessions_no_details')}
              </span>
            </div>

            <div className={styles.summaryCell}>
              <div className={styles.kpiHead}>
                <span className={styles.kpiLabel}>{t('usage_analytics.sessions_total_cost')}</span>
                {hasPartialPricing ? (
                  <span className={styles.kpiWarnTag} title={`${n(totalPricedReq)} / ${n(totalAttrReq)}`}>
                    {t('usage_analytics.sessions_partial_price')}
                  </span>
                ) : null}
              </div>
              <strong className={styles.kpiValue} title={money(totalKnownCost)}>
                {compactMoney(totalKnownCost)}
              </strong>
              <span className={styles.kpiSub} title={`${money(rootCost)} / ${money(childCost)}`}>
                {t('usage_analytics.sessions_root_short')} {compactMoney(rootCost)} · {t('usage_analytics.sessions_child_short')} {compactMoney(childCost)}
              </span>
            </div>

            <div className={styles.summaryCell}>
              <span className={styles.kpiLabel}>{t('usage_analytics.sessions_cache')}</span>
              <div className={styles.cachePair}>
                {([['root', root], ['child', child]] as const).map(([scope, metrics]) => {
                  const tone = cacheRateTone(metrics.cache_hit_rate);
                  return (
                    <div key={scope}>
                      <strong className={`${styles.kpiValue} ${tone ? styles[`cache_${tone}`] : ''}`}>
                        {rate(metrics.cache_hit_rate)}
                      </strong>
                      <span className={styles.cacheScope}>{t(`usage_analytics.sessions_${scope}_short`)}</span>
                    </div>
                  );
                })}
              </div>
              <span className={`${styles.kpiSub} ${totalFailures > 0 ? styles.kpiFailureWarn : ''}`}>
                {t('usage_analytics.sessions_failures')}: {n(totalFailures)}
                {totalFailures > 0 ? ` (${rate(failureRate)})` : ''}
              </span>
            </div>
          </div>

          {breakdownSegments.length > 0 ? (
            <div
              className={styles.breakdownSection}
              data-testid="sessions-breakdown"
              onPointerLeave={() => setHoveredSeg(null)}
            >
              <div className={styles.breakdownHeader}>
                <div className={styles.breakdownTitleGroup}>
                  <span className={styles.breakdownTitle}>{t('usage_analytics.sessions_breakdown_title')}</span>
                  <span className={styles.breakdownSubtitle}>
                    {effectiveBreakdownMode === 'cost'
                      ? compactMoney(totalKnownCost)
                      : `${n(retainedReq)} ${t('usage_analytics.sessions_requests')}`}
                  </span>
                </div>
                {costAvailable ? (
                  <SegmentedTabs
                    size="sm"
                    variant="joined"
                    responsiveFullWidth={false}
                    roleMode="group"
                    ariaLabel={t('usage_analytics.sessions_breakdown_title')}
                    activeTab={effectiveBreakdownMode}
                    onChange={setBreakdownMode}
                    items={[
                      { id: 'cost', label: t('usage_analytics.sessions_cost') },
                      { id: 'requests', label: t('usage_analytics.sessions_requests') },
                    ]}
                  />
                ) : null}
              </div>

              <div className={styles.breakdownBar} role="presentation">
                {breakdownSegments.map(seg => (
                  <div
                    key={seg.key}
                    className={[styles.breakdownSeg, seg.toneClass].join(' ')}
                    style={{ width: `${(seg.share * 100).toFixed(2)}%` } as CSSProperties}
                    data-dimmed={hoveredSeg !== null && hoveredSeg !== seg.key ? 'true' : undefined}
                    data-active={hoveredSeg === seg.key ? 'true' : undefined}
                    onPointerEnter={() => setHoveredSeg(seg.key)}
                    title={`${seg.exactTitle} (${rate(seg.share)})`}
                  />
                ))}
              </div>

              <div className={styles.breakdownLegend}>
                {breakdownSegments.map(seg => (
                  <div
                    key={seg.key}
                    className={styles.legendItem}
                    data-dimmed={hoveredSeg !== null && hoveredSeg !== seg.key ? 'true' : undefined}
                    data-active={hoveredSeg === seg.key ? 'true' : undefined}
                    onPointerEnter={() => setHoveredSeg(seg.key)}
                    title={seg.exactTitle}
                  >
                    <div className={styles.legendHead}>
                      <span className={[styles.legendDot, seg.toneClass].join(' ')} aria-hidden="true" />
                      <span className={styles.legendName}>{seg.label}</span>
                      {seg.meta ? <span className={styles.legendMeta}>{seg.meta}</span> : null}
                    </div>
                    <div className={styles.legendNums}>
                      <strong>{seg.valueText}</strong>
                      <span>{rate(seg.share)}</span>
                    </div>
                  </div>
                ))}
              </div>
            </div>
          ) : null}

          {issues.length > 0 ? (
            <div id={issuesId} hidden={!showIssues} className={styles.issueDrawer}>
              <span className={styles.issueDrawerHint}>{issueFullTitle}</span>
              <ul>
                {issues.map(([key, count]) => (
                  <li key={key}>
                    <span>{anomaly(key)}</span>
                    <strong>{n(count)}</strong>
                  </li>
                ))}
              </ul>
            </div>
          ) : null}
        </section>
      ) : null}

      {historicGap ? (
        <div className={styles.notice} role="note">
          <span>{t(page?.coverage.is_incomplete ? 'usage_analytics.sessions_incomplete' : 'usage_analytics.sessions_retention')}</span>
        </div>
      ) : null}

      <section className={`${pageStyles.panelCard} ${styles.listPanel}`}>
        <div className={`${pageStyles.panelHeader} ${styles.panelHeader}`}>
          <div className={styles.tableTitleRow}>
            <h2 className={pageStyles.panelTitle}>{t('usage_analytics.tab_sessions')}</h2>
          </div>
          <div className={pageStyles.panelActions}>
            <SegmentedTabs
              size="sm"
              variant="joined"
              responsiveFullWidth={false}
              roleMode="group"
              activeTab={state.sort}
              onChange={state.setSort}
              ariaLabel={t('usage_analytics.sessions_sort')}
              items={(['recent', 'cost', 'requests'] as const).map(id => ({
                id,
                label: t(`usage_analytics.sessions_sort_${id}`),
                testId: `sessions-sort-${id}`,
              }))}
            />
          </div>
        </div>

        {!page && state.loading ? (
          <WorkspaceTableSkeleton rows={4} columns={7} label={t('common.loading')} />
        ) : rows.length > 0 ? (
          <div className={styles.tableScroller} data-refreshing={state.loading ? 'true' : undefined}>
            <div
              className={styles.cardTable}
              role="table"
              aria-label={t('usage_analytics.tab_sessions')}
              data-testid="sessions-ranking-table"
            >
              <div className={styles.headerRow} role="row">
                <span role="columnheader">{t('usage_analytics.sessions_session')}</span>
                <span role="columnheader">{t('usage_analytics.sessions_col_models')}</span>
                <span role="columnheader">{t('usage_analytics.sessions_col_structure')}</span>
                <span role="columnheader" className={styles.alignEnd}>
                  {t('usage_analytics.sessions_requests')}
                </span>
                <span role="columnheader" className={styles.alignEnd}>
                  {t('usage_analytics.sessions_success_rate')}
                </span>
                <span role="columnheader" className={styles.alignEnd}>
                  {t('usage_analytics.sessions_cost')}
                </span>
                <span role="columnheader" className={styles.alignEnd}>
                  {t('usage_analytics.sessions_cache')}
                </span>
                <span role="columnheader" className={styles.alignEnd} aria-hidden="true" />
              </div>

              {rows.map(row => {
                const selected = isSelectedRow(row);
                const identity = sessionIdentityParts(row, t);
                const duration = sessionDuration(row.first_ms, row.last_ms, i18n.language);
                const cacheTone = cacheRateTone(row.inclusive.cache_hit_rate);
                const totalReq = row.inclusive.requests;
                const failedReq = row.inclusive.failed_requests;
                const successReq = Math.max(0, totalReq - failedReq);
                const successRate = totalReq > 0 ? successReq / totalReq : null;
                const sTone = successRateTone(successRate);
                const childReq = Math.max(0, totalReq - row.own.requests);
                const childFailures = Math.max(0, failedReq - row.own.failed_requests);

                const visibleModels = row.models.slice(0, 2);

                const extraModels = Math.max(0, row.models.length - visibleModels.length);

                const failTitle =
                  failedReq > 0 && row.child_count > 0
                    ? `${t('usage_analytics.sessions_root_failures')}: ${n(row.own.failed_requests)} · ${t('usage_analytics.sessions_child_failures')}: ${n(childFailures)}`
                    : undefined;

                return (
                  <div
                    role="row"
                    key={row.reconcile_key || row.ref}
                    className={[
                      styles.cardRow,
                      !state.loading ? styles.cardRowInteractive : '',
                      selected ? styles.cardRowSelected : '',
                    ].filter(Boolean).join(' ')}
                    data-selected={selected ? 'true' : undefined}
                    onClick={event => {
                      if (state.loading || window.getSelection()?.type === 'Range') return;
                      event.currentTarget.querySelector('button')?.focus({ preventScroll: true });
                      state.select(row);
                    }}
                  >
                    {/* 1. Identity: client brand icon when known, neutral session/branch icon otherwise */}
                    <div role="cell" className={styles.cellIdentity}>
                      <span className={styles.sessionIconBadge} data-branch={row.child_count > 0 ? 'true' : undefined}>
                        <SessionIdentityIcon clients={row.client_categories} hasChildren={row.child_count > 0} brandSize={26} />
                      </span>
                      <div className={styles.identityText}>
                        <div className={styles.identityLine1}>
                          <button
                            type="button"
                            className={styles.identityButton}
                            disabled={state.loading}
                            title={identity.clientsTitle ? `${identity.clientsTitle}${identity.shortCode ? ` · ${identity.shortCode}` : ''}` : identity.fullTitle}
                            onClick={event => {
                              event.stopPropagation();
                              state.select(row);
                            }}
                            data-testid="sessions-open-detail"
                          >
                            <span className={styles.identityName}>{identity.primary}</span>
                            {identity.shortCode ? (
                              <span className={styles.sessionCode}>{identity.shortCode}</span>
                            ) : null}
                          </button>
                        </div>
                        <div
                          className={styles.identityMeta}
                          title={`${sessionDate(row.first_ms, i18n.language)} – ${sessionDate(row.last_ms, i18n.language)}`}
                        >
                          <time dateTime={new Date(row.last_ms).toISOString()}>
                            {compactSessionDate(row.last_ms, i18n.language)}
                          </time>
                          {duration ? (
                            <>
                              <span className={styles.metaDot}>·</span>
                              <span>{t('usage_analytics.sessions_duration', { duration })}</span>
                            </>
                          ) : null}
                        </div>
                      </div>
                    </div>

                    {/* 2. Models: brand icons live on each model chip */}
                    <div role="cell" className={styles.cellModels}>
                      <div className={styles.modelsTopRow}>
                        {visibleModels.length > 0 ? (
                          visibleModels.map(modelName => (
                            <span
                              key={modelName}
                              className={[
                                styles.modelChip,
                                visibleModels.length > 1 ? styles.modelChipPair : '',
                              ].filter(Boolean).join(' ')}
                              title={modelName}
                            >
                              <AnalyticsEntityIcon kind="model" candidates={[modelName]} size={14} />
                              <span className={styles.modelChipText}>{modelName}</span>
                            </span>
                          ))
                        ) : (
                          <span className={styles.mutedDash}>—</span>
                        )}
                        {extraModels > 0 ? (
                          <span className={styles.modelsMoreBadge} title={row.models.join(', ')}>
                            +{extraModels}
                          </span>
                        ) : null}
                      </div>
                      {row.models.length > 1 ? (
                        <span className={styles.modelsSubText}>
                          {t('usage_analytics.sessions_models_count', { count: n(row.models.length) })}
                        </span>
                      ) : null}
                    </div>

                    {/* 3. Structure */}
                    <div role="cell" className={styles.cellStructure}>
                      <div className={styles.structureTop}>
                        {row.child_count > 0 ? (
                          <span className={styles.childChip}>
                            {t('usage_analytics.sessions_children_badge', { count: n(row.child_count) })}
                          </span>
                        ) : (
                          <span className={styles.standaloneLabel}>{t('usage_analytics.sessions_standalone')}</span>
                        )}
                      </div>
                      <span className={styles.structureSub}>
                        {childReq > 0
                          ? `${t('usage_analytics.sessions_root_short')} ${n(row.own.requests)} · ${t('usage_analytics.sessions_derived')} ${n(childReq)}`
                          : `${t('usage_analytics.sessions_own')} ${n(row.own.requests)}`}
                      </span>
                    </div>

                    {/* 4. Requests & Tokens (dedicated column) */}
                    <div role="cell" className={styles.cellRequests}>
                      <span className={styles.mobileMetricLabel}>{t('usage_analytics.sessions_requests')}</span>
                      <strong className={styles.requestsCount}>
                        {n(totalReq)} {t('usage_analytics.sessions_calls_unit')}
                      </strong>
                      <span className={styles.requestsTokens} title={`${n(row.inclusive.total_tokens)} tokens`}>
                        {formatCompactNumber(row.inclusive.total_tokens)} tok
                      </span>
                    </div>

                    {/* 5. Success rate & failure count (dedicated column) */}
                    <div role="cell" className={styles.cellSuccessRate} title={failTitle}>
                      <span className={styles.mobileMetricLabel}>{t('usage_analytics.sessions_success_rate')}</span>
                      <strong
                        className={[
                          styles.statRateValue,
                          sTone ? styles[`statRateValue_${sTone}`] : '',
                        ].filter(Boolean).join(' ')}
                      >
                        {rate(successRate)}
                      </strong>
                      {failedReq > 0 ? (
                        <span className={styles.statFailure}>
                          {t('usage_analytics.sessions_failed_count', { count: failedReq, formatted: n(failedReq) })}
                        </span>
                      ) : null}
                    </div>

                    {/* 6. Cost (dedicated column with inline split & instant breakdown popover) */}
                    <SessionCostCell row={row} />

                    {/* 7. Cache hit rate (dedicated column) */}
                    <div role="cell" className={styles.cellCache}>
                      <span className={styles.mobileMetricLabel}>{t('usage_analytics.sessions_cache')}</span>
                      <strong
                        className={[
                          styles.cacheMetric,
                          cacheTone ? styles[`cache_${cacheTone}`] : '',
                        ].filter(Boolean).join(' ')}
                      >
                        {rate(row.inclusive.cache_hit_rate)}
                      </strong>
                    </div>

                    {/* 7. Chevron action */}
                    <div role="cell" className={styles.cellAction} aria-hidden="true">
                      <IconChevronRight size={16} className={styles.rowChevron} />
                    </div>
                  </div>
                );
              })}
            </div>
          </div>
        ) : page ? (
          <EmptyState variant="canvas" title={t('usage_analytics.sessions_empty')} />
        ) : null}

        <LocalizedPaginationFooter
          variant="flush"
          currentPage={activePage + 1}
          totalPages={Math.max(1, Math.ceil(total / state.pageSize))}
          totalCount={total}
          startItem={rows.length ? activePage * state.pageSize + 1 : 0}
          endItem={activePage * state.pageSize + rows.length}
          pageSize={state.pageSize}
          pageSizeOptions={[25, 50, 100]}
          onPageChange={next => state.movePage(next - 1)}
          onPageSizeChange={state.setPageSize}
          showPageJump={false}
          disabled={state.loading || !page}
        />
      </section>
      <SessionDetailDrawer state={state} />
    </section>
  );
}
