import { useId, useLayoutEffect, useMemo, useRef, useState, type CSSProperties } from 'react';
import { useTranslation } from 'react-i18next';
import { LocalizedPaginationFooter } from '@/components/common/LocalizedPaginationFooter';
import {
  DRAWER_WIDTH,
  DrawerBodyShell,
  DrawerIdentityHeader,
  DrawerSectionCard,
  DrawerTabBar,
  DrawerTabPanel,
  DrawerViewport,
} from '@/components/common/WorkspaceDrawer';
import { Button } from '@/components/ui/Button';
import { Drawer } from '@/components/ui/Drawer';
import { EmptyState } from '@/components/ui/EmptyState';
import { SegmentedTabs } from '@/components/ui/SegmentedTabs';
import type { AnalyticsSessionCompositionRow, AnalyticsSessionDetailResponse, AnalyticsSessionDetailScopeMode } from '@/services/api/usageService';
import { formatCompactNumber } from '@/utils/usage';
import type { SessionsState } from '../hooks/useSessions';
import { SessionTimelineChart } from '../charts/SessionTimelineChart';
import {
  cacheRateTone,
  compactMoney,
  compactSessionDate,
  formatRequestTimestamp,
  formatTimelineBucketWindow,
  money,
  rate,
  sessionDate,
  sessionDisplayLabel,
  sessionDuration,
  sessionIdentityParts,
  successRateTone,
  timelineBucketGranularityKey,
} from '../model/sessionFormat';
import { AnalyticsEntityIcon } from './AnalyticsEntityIcon';
import { SessionIdentityIcon } from './SessionIdentityIcon';
import styles from './SessionDetailDrawer.module.scss';

const KNOWN_ANOMALIES = ['missing_parent', 'cycle', 'cross_root', 'multiple_parents', 'untrusted_session'];
const DETAIL_PAGE_SIZE = 25;
const ANONYMOUS_CREDENTIAL_PATTERN = /^Credential (\d+)$/;

interface ResolvedCompositionCredential {
  primary: string;
  provider?: string;
  authIndex?: string;
  authFile?: string;
  credentialId?: string;
  tooltip?: string;
}

const resolveCompositionCredential = (
  item: AnalyticsSessionCompositionRow,
  t: (key: string, opts?: Record<string, unknown>) => string
): ResolvedCompositionCredential => {
  const projectedLabel = item.auth_label?.trim() || undefined;
  const projectedAccount = item.account?.trim() || undefined;
  const projectedFile = item.auth_file?.trim() || undefined;
  const projectedIndex = item.auth_index?.trim() || undefined;
  const projectedCredentialId = item.credential_id?.trim() || undefined;
  const projectedProvider = item.provider?.trim() || undefined;
  const hasConcreteIdentity = Boolean(
    projectedLabel || projectedAccount || projectedFile || projectedIndex || projectedCredentialId
  );
  const rawLabel = item.label.trim();

  if (!hasConcreteIdentity) {
    if (!rawLabel || rawLabel === '—') {
      return { primary: '—', provider: projectedProvider };
    }
    if (ANONYMOUS_CREDENTIAL_PATTERN.test(rawLabel)) {
      return {
        primary: sessionDisplayLabel(rawLabel, t, 'credential'),
        provider: projectedProvider,
      };
    }
    return { primary: rawLabel, provider: projectedProvider };
  }

  // Render strictly backend Sessions-projected fields so every displayed value
  // passes the server-side display projection boundary.
  const primary =
    projectedLabel ||
    projectedAccount ||
    projectedFile ||
    projectedIndex ||
    projectedCredentialId ||
    rawLabel ||
    '—';

  const tooltipParts = Array.from(
    new Set(
      [projectedProvider, primary, projectedAccount, projectedFile, projectedIndex]
        .map(v => v?.trim())
        .filter((v): v is string => Boolean(v && v !== '-'))
    )
  );
  return {
    primary,
    provider: projectedProvider,
    authIndex: projectedIndex,
    authFile: projectedFile,
    credentialId: projectedCredentialId,
    tooltip: tooltipParts.length > 0 ? tooltipParts.join(' · ') : undefined,
  };
};
const computeCredentialDisambiguators = (
  resolvedCreds: ResolvedCompositionCredential[]
): Array<string | undefined> => {
  const groups = new Map<string, number[]>();
  resolvedCreds.forEach((cred, idx) => {
    const sig = `${cred.provider ?? ''}\u0000${cred.primary}`;
    const list = groups.get(sig);
    if (list) {
      list.push(idx);
    } else {
      groups.set(sig, [idx]);
    }
  });

  const out: Array<string | undefined> = new Array(resolvedCreds.length).fill(undefined);
  for (const indices of groups.values()) {
    if (indices.length <= 1) continue;

    const withAuthIndex = indices.filter(i => Boolean(resolvedCreds[i].authIndex));
    let prefixLen = 8;
    if (withAuthIndex.length > 1) {
      const fullIndices = withAuthIndex.map(i => resolvedCreds[i].authIndex!);
      const maxLen = Math.max(...fullIndices.map(v => v.length));
      const uniqueFullCount = new Set(fullIndices).size;
      while (prefixLen < maxLen) {
        const prefixSet = new Set(fullIndices.map(v => v.slice(0, prefixLen)));
        if (prefixSet.size >= uniqueFullCount) break;
        prefixLen += 4;
      }
    }

    const assigned = new Map<string, number[]>();
    for (const idx of indices) {
      const cred = resolvedCreds[idx];
      let candidate: string | undefined;
      if (cred.authIndex) {
        const shortIdx = cred.authIndex.slice(0, prefixLen);
        candidate = !cred.primary.includes(shortIdx)
          ? shortIdx
          : cred.authFile && cred.authFile !== cred.primary
            ? cred.authFile
            : undefined;
      } else if (cred.authFile && cred.authFile !== cred.primary) {
        candidate = cred.authFile;
      } else if (cred.credentialId && cred.credentialId !== cred.primary) {
        candidate = cred.credentialId;
      }
      out[idx] = candidate;
      const bucketKey = candidate ?? '';
      const list = assigned.get(bucketKey);
      if (list) {
        list.push(idx);
      } else {
        assigned.set(bucketKey, [idx]);
      }
    }

    for (const [bucketKey, sameRows] of assigned.entries()) {
      if (sameRows.length <= 1) continue;
      sameRows.forEach((rowIndex, order) => {
        out[rowIndex] = bucketKey ? `${bucketKey} #${order + 1}` : `#${order + 1}`;
      });
    }
  }
  return out;
};

type DetailSnapshot = {
  ref: string;
  scopeMode: AnalyticsSessionDetailScopeMode;
  section: AnalyticsSessionDetailResponse['section'];
  row: AnalyticsSessionDetailResponse['session'];
  coverage: AnalyticsSessionDetailResponse['coverage'];
  page: AnalyticsSessionDetailResponse;
  pageIndex: number;
};

export function SessionDetailDrawer({ state }: { state: SessionsState }) {
  const { t, i18n } = useTranslation();
  const id = useId();
  const bodyRef = useRef<HTMLDivElement>(null);
  const [committed, setCommitted] = useState<DetailSnapshot | null>(null);
  const scopeItems = useMemo(() => [
    { id: 'window', label: t('usage_analytics.sessions_scope_window') },
    { id: 'full_retention', label: t('usage_analytics.sessions_scope_full_retention') },
  ] as const, [t]);
  const selectedRow = state.row;
  const detail = state.detail;
  const candidatePage = detail?.pages[detail.page];
  const resolved: DetailSnapshot | null =
    !state.detailFailure && selectedRow && detail && candidatePage &&
    candidatePage.session.ref === selectedRow.ref &&
    detail.section === state.section && candidatePage.section === state.section &&
    (candidatePage.scope_mode ?? 'window') === state.detailScopeMode
      ? {
          ref: selectedRow.ref,
          scopeMode: state.detailScopeMode,
          section: state.section,
          row: candidatePage.session,
          coverage: candidatePage.coverage,
          page: candidatePage,
          pageIndex: detail.page,
        }
      : null;

  // Never carry a snapshot across a close, ref change, or failure (including retry).
  const canKeepCommitted = committed?.ref === selectedRow?.ref && !state.detailFailure;
  if (resolved) {
    if (committed?.page !== resolved.page || committed.pageIndex !== resolved.pageIndex) {
      setCommitted(resolved);
    }
  } else if (committed && !canKeepCommitted) {
    setCommitted(null);
  }

  const displayed = resolved ?? (state.detailLoading && canKeepCommitted ? committed : null);
  const displaySection = displayed?.section ?? state.section;
  const displayScopeMode = displayed?.scopeMode ?? state.detailScopeMode;
  const { page, coverage: fullRetentionCoverage, pageIndex = 0 } = displayed ?? {};
  const isFullRetention = state.detailScopeMode === 'full_retention';
  const fullRetentionSupported = Boolean(page?.scope_mode) || Boolean(state.detailScopeSupported) || isFullRetention;
  const scopeSummary = state.detailScopeSummary;
  const resolvedFullSession = scopeSummary?.session.ref === selectedRow?.ref ? scopeSummary?.session : null;
  // A failed or unresolved full-retention read must not present the list's window metrics.
  const fallbackRow = isFullRetention ? resolvedFullSession : selectedRow;
  const row = displayed?.row ?? (state.detailFailure === 'expired' ? null : fallbackRow);
  const headerRow = row ?? selectedRow;

  useLayoutEffect(() => {
    if (bodyRef.current) bodyRef.current.scrollTop = 0;
  }, [selectedRow?.ref, displayScopeMode, displaySection]);

  const count = page
    ? displaySection === 'tree'
      ? page.nodes.length
      : displaySection === 'timeline'
        ? page.timeline.length
        : displaySection === 'composition'
          ? page.composition.length
          : page.requests.length
    : 0;

  const hasChildren = Boolean(row && (row.child_count > 0 || row.inclusive.requests > row.own.requests));
  const sections = (['tree', 'timeline', 'composition', 'requests'] as const).map(section => {
    const countValue =
      section === 'tree'
        ? hasChildren && row
          ? row.child_count + 1
          : undefined
        : section === 'requests' && row
          ? row.inclusive.requests
          : undefined;
    return {
      id: section,
      label: t(`usage_analytics.sessions_section_${section}`),
      count: countValue,
      tabDomId: `${id}-tab-${section}`,
      panelId: `${id}-panel-${section}`,
    };
  });

  const anomaly = (key: string) =>
    t(`usage_analytics.sessions_anomaly_${KNOWN_ANOMALIES.includes(key) ? key : 'unknown'}`);
  const number = (value: number) => value.toLocaleString(i18n.language);
  const pricingNote = ({ priced_requests: priced, requests }: { priced_requests: number; requests: number }) =>
    priced >= requests ? null : t(priced === 0
      ? 'usage_analytics.telemetry_perf_cost_unpriced'
      : 'usage_analytics.sessions_partial_price');

  const duration = headerRow ? sessionDuration(headerRow.first_ms, headerRow.last_ms, i18n.language) : null;
  const spansDays = Boolean(headerRow && new Date(headerRow.first_ms).toDateString() !== new Date(headerRow.last_ms).toDateString());
  const cacheTone = row ? cacheRateTone(row.inclusive.cache_hit_rate) : null;
  const successRate =
    row && row.inclusive.requests > 0
      ? Math.max(0, row.inclusive.requests - row.inclusive.failed_requests) / row.inclusive.requests
      : null;
  const successTone = successRateTone(successRate);

  const derivedRequests = row ? Math.max(0, row.inclusive.requests - row.own.requests) : 0;
  const derivedPriced = row ? Math.max(0, row.inclusive.priced_requests - row.own.priced_requests) : 0;
  const derivedCost =
    row && derivedPriced > 0 && row.inclusive.cost_usd !== null
      ? row.inclusive.cost_usd - (row.own.cost_usd ?? 0)
      : null;

  const splitUseCost = Boolean(
    row &&
      row.inclusive.priced_requests === row.inclusive.requests &&
      row.inclusive.cost_usd !== null &&
      row.inclusive.cost_usd > 0 &&
      (row.own.requests === 0 || row.own.cost_usd !== null)
  );
  const ownSplitRatio = row
    ? splitUseCost
      ? Math.min(1, Math.max(0, (row.own.cost_usd ?? 0) / (row.inclusive.cost_usd ?? 1)))
      : row.inclusive.requests > 0
        ? Math.min(1, Math.max(0, row.own.requests / row.inclusive.requests))
        : 1
    : 1;

  const canRankCompositionByCost = Boolean(row && row.inclusive.cost_usd !== null && row.inclusive.cost_usd > 0);
  const [compositionBasisOverride, setCompositionBasisOverride] = useState<{
    ref: string;
    basis: 'cost' | 'requests';
  } | null>(null);
  const compositionBasis: 'cost' | 'requests' = canRankCompositionByCost
    ? compositionBasisOverride && compositionBasisOverride.ref === (row?.reconcile_key || row?.ref)
      ? compositionBasisOverride.basis
      : 'cost'
    : 'requests';

  const showPagination = Boolean(page && (pageIndex > 0 || page.next_cursor));
  const totalItems = page && typeof page.total === 'number' && page.total >= 0 ? page.total : null;
  const totalPages = page
    ? totalItems !== null
      ? Math.max(1, Math.ceil(totalItems / DETAIL_PAGE_SIZE))
      : pageIndex + (page.next_cursor ? 2 : 1)
    : 1;
  const rootIdentity = headerRow ? sessionIdentityParts(headerRow, t) : null;
  const sectionTitle = (() => {
    if (!row || !page) return t(`usage_analytics.sessions_section_${displaySection}`);
    if (displaySection === 'tree') {
      return hasChildren
        ? t('usage_analytics.sessions_nodes_count', { count: number(totalItems ?? row.child_count + 1) })
        : t('usage_analytics.sessions_standalone');
    }
    if (displaySection === 'timeline') {
      return t(timelineBucketGranularityKey(page.timeline_bucket_ms));
    }
    if (displaySection === 'composition') {
      if (compositionBasis === 'cost') {
        const partial = row.inclusive.priced_requests < row.inclusive.requests;
        return t(partial ? 'usage_analytics.sessions_basis_cost_partial' : 'usage_analytics.sessions_basis_cost');
      }
      return t('usage_analytics.sessions_basis_requests');
    }
    return t('usage_analytics.sessions_requests_count_meta', { count: number(totalItems ?? row.inclusive.requests) });
  })();

  const sectionHint = (() => {
    if (!row || !page) return undefined;
    if (displaySection === 'tree' && !hasChildren) {
      return t('usage_analytics.sessions_standalone_tree_hint');
    }
    if (displaySection === 'timeline' && showPagination) {
      return t('usage_analytics.sessions_timeline_page_hint');
    }
    if (displaySection === 'composition' && compositionBasis === 'cost') {
      return t('usage_analytics.sessions_composition_order_hint');
    }
    if (displaySection === 'requests' && hasChildren) {
      return t('usage_analytics.sessions_requests_scope');
    }
    return undefined;
  })();

  const sectionMetaActions =
    row && page && displaySection === 'composition' && page.composition.length > 0 && canRankCompositionByCost ? (
      <SegmentedTabs<'cost' | 'requests'>
        variant="joined"
        size="sm"
        roleMode="group"
        responsiveFullWidth={false}
        ariaLabel={t('usage_analytics.sessions_section_composition')}
        activeTab={compositionBasis}
        onChange={basis => setCompositionBasisOverride({ ref: row.reconcile_key || row.ref, basis })}
        items={[
          { id: 'cost', label: t('usage_analytics.sessions_cost') },
          { id: 'requests', label: t('usage_analytics.sessions_requests') },
        ]}
      />
    ) : undefined;

  return (
    <Drawer
      open={Boolean(headerRow)}
      onClose={() => state.select(null)}
      width={DRAWER_WIDTH.LG}
      bodyRef={bodyRef}
      bodyClassName={styles.detailScroll}
      title={
        headerRow && rootIdentity ? (
          <DrawerIdentityHeader
            icon={<SessionIdentityIcon clients={headerRow.client_categories} hasChildren={hasChildren} brandSize={18} />}
            iconBoxed
            title={rootIdentity.fullTitle}
            titleTrailing={
              row && row.child_count > 0 ? (
                <span className={styles.headerBadge}>
                  {t('usage_analytics.sessions_children_badge', { count: number(row.child_count) })}
                </span>
              ) : undefined
            }
            metaItems={
              row
                ? [
                    `${compactSessionDate(row.first_ms, i18n.language)} – ${compactSessionDate(row.last_ms, i18n.language)}`,
                    duration ? t('usage_analytics.sessions_duration', { duration }) : null,
                    row.models.length > 1
                      ? t('usage_analytics.sessions_models_count', { count: number(row.models.length) })
                      : row.models[0] || null,
                  ]
                : []
            }
          />
        ) : undefined
      }
    >
      {headerRow && (
        <DrawerBodyShell
          testId="session-detail-drawer"
          ariaBusy={state.detailLoading}
          tabs={
            <div className={styles.drawerTabsRow}>
              <DrawerTabBar
                items={sections}
                activeTab={state.section}
                onChange={state.setSection}
                className={styles.detailTabs}
                ariaLabel={t('usage_analytics.sessions_detail')}
              />
              {fullRetentionSupported ? (
                <div className={styles.scopeToggle} data-testid="session-detail-scope-toggle">
                  <SegmentedTabs<AnalyticsSessionDetailScopeMode>
                    variant="joined"
                    size="sm"
                    roleMode="group"
                    responsiveFullWidth={false}
                    ariaLabel={t('usage_analytics.sessions_scope_label')}
                    activeTab={state.detailScopeMode}
                    onChange={state.setDetailScopeMode}
                    items={scopeItems}
                  />
                </div>
              ) : null}
            </div>
          }
        >
          <DrawerViewport>
              {row ? (
              <section className={styles.heroCard} aria-label={t('usage_analytics.sessions_total')}>
                <div className={styles.heroGrid}>
                  <div className={styles.heroMetric}>
                    <span className={styles.heroLabel}>{t('usage_analytics.sessions_cost')}</span>
                    <strong className={styles.heroValue} title={money(row.inclusive.cost_usd)}>
                      {compactMoney(row.inclusive.cost_usd)}
                    </strong>
                    {row.inclusive.priced_requests < row.inclusive.requests ? (
                      <small className={styles.heroWarn}>{pricingNote(row.inclusive)}</small>
                    ) : null}
                  </div>
                  <div className={styles.heroMetric}>
                    <span className={styles.heroLabel}>{t('usage_analytics.sessions_requests')}</span>
                    <strong className={styles.heroValue}>{number(row.inclusive.requests)}</strong>
                    {successRate !== null ? (
                      <small className={styles.heroSubline}>
                        <span className={successTone ? styles[`success_${successTone}`] : undefined}>
                          {t('usage_analytics.sessions_success_rate')} {rate(successRate)}
                        </span>
                        {row.inclusive.failed_requests > 0 ? (
                          <span className={styles.heroFailSub}>
                            · {t('usage_analytics.sessions_failed_count', { formatted: number(row.inclusive.failed_requests) })}
                          </span>
                        ) : null}
                      </small>
                    ) : null}
                  </div>
                  <div className={styles.heroMetric}>
                    <span className={styles.heroLabel}>{t('usage_analytics.sessions_tokens')}</span>
                    <strong className={styles.heroValue} title={number(row.inclusive.total_tokens)}>
                      {formatCompactNumber(row.inclusive.total_tokens)}
                    </strong>
                  </div>
                  <div className={styles.heroMetric}>
                    <span className={styles.heroLabel}>{t('usage_analytics.sessions_cache')}</span>
                    <strong
                      className={[
                        styles.heroValue,
                        cacheTone ? styles[`cache_${cacheTone}`] : '',
                      ].filter(Boolean).join(' ')}
                    >
                      {rate(row.inclusive.cache_hit_rate)}
                    </strong>
                  </div>
                </div>

                {hasChildren ? (
                  <div className={styles.splitSection}>
                    <div className={styles.splitBar} role="presentation">
                      <span
                        className={styles.splitOwn}
                        style={{ width: `${(ownSplitRatio * 100).toFixed(1)}%` }}
                      />
                      {ownSplitRatio < 1 ? (
                        <span
                          className={styles.splitChild}
                          style={{ width: `${((1 - ownSplitRatio) * 100).toFixed(1)}%` }}
                        />
                      ) : null}
                    </div>
                    <div className={styles.splitLegend}>
                      <span className={styles.splitItem}>
                        <span className={`${styles.splitDot} ${styles.splitOwn}`} aria-hidden="true" />
                        <span>
                          {t('usage_analytics.sessions_root_short')}: {splitUseCost ? compactMoney(row.own.cost_usd ?? 0) : `${number(row.own.requests)} ${t('usage_analytics.sessions_requests')}`}
                          {row.inclusive.requests > 0 ? ` (${rate(ownSplitRatio)})` : ''}
                        </span>
                      </span>
                      <span className={styles.splitItem}>
                        <span className={`${styles.splitDot} ${styles.splitChild}`} aria-hidden="true" />
                        <span>
                          {t('usage_analytics.sessions_child_short')}: {splitUseCost ? compactMoney(derivedCost ?? 0) : `${number(derivedRequests)} ${t('usage_analytics.sessions_requests')}`}
                          {row.inclusive.requests > 0 ? ` (${rate(1 - ownSplitRatio)})` : ''}
                        </span>
                      </span>
                    </div>
                  </div>
                ) : null}
              </section>
              ) : null}

              {displayed?.scopeMode === 'full_retention' && row ? (
                <p
                  className={fullRetentionCoverage?.is_truncated_by_retention ? styles.retentionNoticeWarn : styles.notice}
                  data-testid="session-detail-retention-notice"
                >
                  <span>
                    {fullRetentionCoverage?.is_truncated_by_retention
                      ? t('usage_analytics.sessions_full_retention_truncated_note', {
                          from: sessionDate(row.first_ms, i18n.language),
                          to: sessionDate(row.last_ms, i18n.language),
                        })
                      : t('usage_analytics.sessions_full_retention_note', {
                          from: sessionDate(row.first_ms, i18n.language),
                          to: sessionDate(row.last_ms, i18n.language),
                        })}
                  </span>
                </p>
              ) : null}

              {row && row.anomalies.length > 0 && (
                <p className={styles.notice}>{row.anomalies.map(anomaly).join(' · ')}</p>
              )}

            {sections.map(section => <DrawerTabPanel
              key={section.id}
              id={section.panelId}
              labelledBy={section.tabDomId}
              hidden={section.id !== displaySection}
              testId={`session-detail-${section.id}`}
            >
              {section.id === state.section && state.detailFailure && (
                <p role="alert" className={styles.notice}>
                  <span>{t(`usage_analytics.sessions_error_${state.detailFailure === 'other' ? 'generic' : state.detailFailure}`)}</span>
                  <Button
                    size="sm"
                    variant="secondary"
                    onClick={state.retryDetail}
                    disabled={state.loading || state.detailLoading}
                  >
                    {t('common.refresh')}
                  </Button>
                </p>
              )}

              {section.id === state.section && state.detailLoading && !state.detailFailure && !page ? (
                <>
                  <span className={styles.srOnly} role="status">{t('usage_analytics.sessions_loading')}</span>
                  <DrawerSectionCard title={sectionTitle} className={styles.sectionSkeletonReveal}>
                    <div className={styles.sectionSkeleton} data-testid="session-detail-section-loading" aria-hidden="true">
                      <div className={styles.sectionSkeletonRow}>
                        <span className={styles.skeletonBarLg} />
                        <span className={styles.skeletonBarSm} />
                      </div>
                      <div className={styles.sectionSkeletonRow}>
                        <span className={styles.skeletonBarMd} />
                        <span className={styles.skeletonBarSm} />
                      </div>
                      <div className={styles.sectionSkeletonRow}>
                        <span className={styles.skeletonBarLg} />
                        <span className={styles.skeletonBarXs} />
                      </div>
                      <div className={styles.sectionSkeletonRow}>
                        <span className={styles.skeletonBarMd} />
                        <span className={styles.skeletonBarSm} />
                      </div>
                      <div className={styles.sectionSkeletonRow}>
                        <span className={styles.skeletonBarLg} />
                        <span className={styles.skeletonBarXs} />
                      </div>
                    </div>
                  </DrawerSectionCard>
                </>
              ) : null}

              {section.id === displaySection && page && row && (
                <DrawerSectionCard
                  title={sectionTitle}
                  hint={sectionHint}
                  metaActions={sectionMetaActions}
                >
                  {count === 0 && <EmptyState variant="inline" title={t('usage_analytics.sessions_no_details')} />}

                  {displaySection === 'tree' && page.nodes.length > 0 && (() => {
                    const totalCost = splitUseCost ? row.inclusive.cost_usd ?? 0 : 0;
                    return (
                      <div className={styles.tree}>
                        <div className={styles.treeHeader}>
                          <span>
                            {hasChildren
                              ? `${t('usage_analytics.sessions_session')} · ${t('usage_analytics.sessions_inclusive')}`
                              : t('usage_analytics.sessions_session')}
                          </span>
                          <span>{t('usage_analytics.sessions_requests')}</span>
                          <span>{t('usage_analytics.sessions_cost')}</span>
                        </div>
                        {(() => {
                          const nodeByRef = new Map(page.nodes.map(item => [item.ref, item]));
                          return page.nodes.map(node => {
                          const isRoot = node.depth === 0;
                          const indentLevel = Math.min(Math.max(0, node.depth), 5);
                          const isBranch = node.inclusive.requests > node.own.requests;
                          const nodeCache = rate(node.inclusive.cache_hit_rate);
                          const parent = node.parent_ref ? nodeByRef.get(node.parent_ref) : undefined;
                          const showParentHint = Boolean(node.parent_ref && (!parent || node.depth > 5));
                          const nodeShare =
                            hasChildren
                              ? splitUseCost && totalCost > 0 && node.inclusive.cost_usd !== null
                                ? Math.min(1, Math.max(0, node.inclusive.cost_usd / totalCost))
                                : row.inclusive.requests > 0
                                  ? Math.min(1, Math.max(0, node.inclusive.requests / row.inclusive.requests))
                                  : null
                              : null;
                          return (
                            <div className={styles.treeRow} key={node.ref}>
                              <div
                                className={[
                                  styles.treeIdentity,
                                  indentLevel > 0 ? styles.treeIndented : '',
                                ].filter(Boolean).join(' ')}
                                style={indentLevel > 0 ? ({ '--tree-depth': indentLevel } as CSSProperties) : undefined}
                              >
                                <div className={styles.treeNodeWrap}>
                                  <span
                                    className={[styles.treeDot, isRoot ? styles.treeDotRoot : styles.treeDotChild].join(' ')}
                                    aria-hidden="true"
                                  />
                                  <div className={styles.treeText}>
                                    <div className={styles.treeTitleLine}>
                                      <strong>
                                        {isRoot && rootIdentity
                                          ? rootIdentity.fullTitle
                                          : sessionDisplayLabel(node.label, t, node.depth ? 'subsession' : 'session')}
                                      </strong>
                                      {isRoot ? (
                                        <span className={styles.rootPill}>{t('usage_analytics.sessions_root_badge')}</span>
                                      ) : null}
                                      {node.depth > 5 ? (
                                        <span className={styles.depthPill}>
                                          {t('usage_analytics.sessions_depth_level', { depth: node.depth })}
                                        </span>
                                      ) : null}
                                      {node.inclusive.failed_requests > 0 ? (
                                        <span className={styles.treeFailTag}>
                                          {t('usage_analytics.sessions_failed_badge', { count: number(node.inclusive.failed_requests) })}
                                        </span>
                                      ) : null}
                                    </div>
                                    {showParentHint && (
                                      <div className={styles.parentLabel}>
                                        {t('usage_analytics.sessions_parent')}: {parent
                                          ? (parent.depth === 0 && rootIdentity
                                            ? rootIdentity.fullTitle
                                            : sessionDisplayLabel(parent.label, t, parent.depth ? 'subsession' : 'session'))
                                          : t('usage_analytics.sessions_parent_other_page')}
                                      </div>
                                    )}
                                    <small>
                                      {formatCompactNumber(node.inclusive.total_tokens)} tok
                                      {node.inclusive.cache_hit_rate !== null ? ` · ${t('usage_analytics.sessions_cache')} ${nodeCache}` : ''}
                                      {node.anomalies.length > 0 ? ` · ${node.anomalies.map(anomaly).join(' · ')}` : ''}
                                    </small>
                                  </div>
                                </div>
                              </div>
                              <span className={styles.numeric}>
                                {number(node.inclusive.requests)}
                                {isBranch ? (
                                  <small>{t('usage_analytics.sessions_own')}: {number(node.own.requests)}</small>
                                ) : null}
                              </span>
                              <div className={styles.treeCostCol}>
                                <span className={styles.numeric} title={money(node.inclusive.cost_usd)}>
                                  <strong>{compactMoney(node.inclusive.cost_usd)}</strong>
                                  {isBranch ? (
                                    <small>{t('usage_analytics.sessions_own')}: {compactMoney(node.own.cost_usd)}</small>
                                  ) : null}
                                  {pricingNote(node.inclusive) && (
                                    <small>{pricingNote(node.inclusive)}</small>
                                  )}
                                </span>
                                {nodeShare !== null ? (
                                  <div className={styles.miniTrack} aria-hidden="true">
                                    <span
                                      className={[styles.miniFill, isRoot ? styles.miniFillRoot : styles.miniFillChild].join(' ')}
                                      style={{ width: `${nodeShare * 100}%` }}
                                    />
                                  </div>
                                ) : null}
                              </div>
                            </div>
                          );
                        });
                        })()}
                      </div>
                    );
                  })()}

                  {displaySection === 'timeline' && page.timeline.length > 0 && (
                    <>
                      <SessionTimelineChart
                        items={page.timeline}
                        bucketMS={page.timeline_bucket_ms}
                        firstMS={page.session.first_ms}
                        lastMS={page.session.last_ms}
                      />
                      <div className={styles.timelineRows}>
                        {page.timeline.map(item => {
                          const bucketCacheTone = cacheRateTone(item.metrics.cache_hit_rate);
                          return (
                            <div className={styles.timelineRow} key={`${item.from_ms}-${item.to_ms}`}>
                              <div className={styles.timelineLeft}>
                                <span
                                  className={styles.timelineWindow}
                                  title={`${sessionDate(item.from_ms, i18n.language)} – ${sessionDate(item.to_ms, i18n.language)}`}
                                >
                                  {formatTimelineBucketWindow(item.from_ms, item.to_ms, i18n.language, spansDays)}
                                </span>
                                <small className={styles.timelineMeta}>
                                  {formatCompactNumber(item.metrics.total_tokens)} tok
                                  {item.metrics.cache_hit_rate !== null ? (
                                    <>
                                      {' · '}
                                      <span className={bucketCacheTone ? styles[`cache_${bucketCacheTone}`] : undefined}>
                                        {t('usage_analytics.sessions_cache_short')} {rate(item.metrics.cache_hit_rate)}
                                      </span>
                                    </>
                                  ) : null}
                                </small>
                              </div>
                              <div className={styles.timelineStats}>
                                <span>{number(item.metrics.requests)} {t('usage_analytics.sessions_requests')}</span>
                                {item.metrics.failed_requests > 0 ? (
                                  <span className={styles.treeFailTag}>
                                    {t('usage_analytics.sessions_failed_badge', { count: number(item.metrics.failed_requests) })}
                                  </span>
                                ) : null}
                                <strong title={money(item.metrics.cost_usd)}>{compactMoney(item.metrics.cost_usd)}</strong>
                                {pricingNote(item.metrics) && <small>{pricingNote(item.metrics)}</small>}
                              </div>
                            </div>
                          );
                        })}
                      </div>
                    </>
                  )}

                  {displaySection === 'composition' && page.composition.length > 0 && (
                    <>
                      {(['model', 'credential'] as const).map(dimension => {
                        const items = page.composition.filter(item => item.dimension === dimension);
                        if (items.length === 0) return null;
                        const totalCost = page.session.inclusive.cost_usd ?? 0;
                        return (
                          <section
                            className={styles.compositionGroup}
                            key={dimension}
                            aria-label={t(`usage_analytics.sessions_dimension_${dimension}`)}
                          >
                            <h5>{t(`usage_analytics.sessions_dimension_${dimension}`)}</h5>
                            {(() => {
                              const resolvedCreds =
                                dimension === 'credential'
                                  ? items.map(item => resolveCompositionCredential(item, t))
                                  : null;
                              const credDisambiguators = resolvedCreds
                                ? computeCredentialDisambiguators(resolvedCreds)
                                : null;
                              const seenKeys = new Map<string, number>();
                              return items.map((item, idx) => {
                                const share =
                                  compositionBasis === 'cost'
                                    ? item.metrics.cost_usd !== null && totalCost > 0
                                      ? Math.min(1, Math.max(0, item.metrics.cost_usd / totalCost))
                                      : null
                                    : page.session.inclusive.requests > 0
                                      ? Math.min(1, Math.max(0, item.metrics.requests / page.session.inclusive.requests))
                                      : null;
                                const resolved = resolvedCreds ? resolvedCreds[idx] : null;
                                const disambiguator = credDisambiguators ? credDisambiguators[idx] : undefined;
                                const secondaryParts = resolved
                                  ? [
                                      resolved.provider && resolved.provider !== resolved.primary
                                        ? resolved.provider
                                        : null,
                                      disambiguator ?? null,
                                    ].filter((v): v is string => Boolean(v))
                                  : [];
                                const primaryLabel = resolved ? resolved.primary : item.label;
                                const secondaryLabel = secondaryParts.join(' · ');
                                const entityTooltip = resolved?.tooltip;
                                const iconKind =
                                  dimension === 'credential' && resolved?.provider ? 'provider' : dimension;
                                const iconCandidates =
                                  dimension === 'credential' && resolved?.provider
                                    ? [resolved.provider, primaryLabel]
                                    : [primaryLabel];
                                const priceLabel = pricingNote(item.metrics);
                                const baseRowKey = [
                                  dimension,
                                  item.provider ?? '',
                                  item.auth_index ?? '',
                                  item.auth_file ?? '',
                                  item.credential_id ?? '',
                                  item.auth_label ?? '',
                                  item.account ?? '',
                                  item.label,
                                ].join('\u0000');
                                const seenCount = (seenKeys.get(baseRowKey) ?? 0) + 1;
                                seenKeys.set(baseRowKey, seenCount);
                                const rowKey = seenCount === 1 ? baseRowKey : `${baseRowKey}\u0000${seenCount}`;
                                return (
                                  <div
                                    className={styles.compositionRow}
                                    key={rowKey}
                                    data-testid={`composition-${dimension}-row-${idx}`}
                                  >
                                    <div className={styles.compositionTop}>
                                      <span className={styles.entity} title={entityTooltip}>
                                        <AnalyticsEntityIcon kind={iconKind} candidates={iconCandidates} />
                                        <span className={styles.entityTextGroup}>
                                          <strong>{primaryLabel}</strong>
                                          {secondaryLabel ? (
                                            <span className={styles.entitySubMeta}>{secondaryLabel}</span>
                                          ) : null}
                                        </span>
                                      </span>
                                      <span className={styles.numeric}>
                                        {compositionBasis === 'cost' ? (
                                          <>
                                            <strong title={money(item.metrics.cost_usd)}>
                                              {compactMoney(item.metrics.cost_usd)}
                                            </strong>
                                            {share !== null ? ` · ${rate(share)}` : ''}
                                          </>
                                        ) : (
                                          <>
                                            <strong>{number(item.metrics.requests)}</strong> · {rate(share)}
                                          </>
                                        )}
                                      </span>
                                    </div>
                                  <div className={styles.barTrack} aria-hidden="true">
                                    {share !== null && share > 0 ? (
                                      <div
                                        className={[
                                          styles.barFill,
                                          dimension === 'credential' ? styles.barFillCredential : styles.barFillModel,
                                        ].join(' ')}
                                        style={{ width: `${share * 100}%` }}
                                      />
                                    ) : null}
                                  </div>
                                  <div className={styles.compositionFoot}>
                                    <div className={styles.compositionFootLeft}>
                                      {compositionBasis === 'cost' ? (
                                        <small>
                                          {number(item.metrics.requests)} {t('usage_analytics.sessions_requests')}
                                          {priceLabel && ` · ${priceLabel}`}
                                        </small>
                                      ) : (
                                        <small title={money(item.metrics.cost_usd)}>
                                          {t('usage_analytics.sessions_cost')}: {compactMoney(item.metrics.cost_usd)}
                                          {priceLabel && ` · ${priceLabel}`}
                                        </small>
                                      )}
                                      {item.metrics.failed_requests > 0 ? (
                                        <small className={styles.inlineFail}>
                                          · {t('usage_analytics.sessions_failed_count', { count: item.metrics.failed_requests, formatted: number(item.metrics.failed_requests) })}
                                        </small>
                                      ) : null}
                                    </div>
                                    {item.metrics.cache_hit_rate !== null ? (
                                      <small>
                                        {t('usage_analytics.sessions_cache')} {rate(item.metrics.cache_hit_rate)}
                                      </small>
                                    ) : null}
                                  </div>
                                  </div>
                                );
                              });
                            })()}
                          </section>
                        );
                      })}
                    </>
                  )}

                  {displaySection === 'requests' && page.requests.length > 0 && (
                    <div className={styles.tableScroll}>
                      <table className={styles.requestTable} role="table">
                        <thead role="rowgroup">
                          <tr role="row">
                            <th scope="col">{t('usage_analytics.col_time')}</th>
                            <th scope="col">{t('usage_analytics.sessions_dimension_model')}</th>
                            <th scope="col">{t('common.status')}</th>
                            <th scope="col">{t('usage_analytics.sessions_tokens')}</th>
                            <th scope="col">{t('usage_analytics.sessions_cost')}</th>
                          </tr>
                        </thead>
                        <tbody role="rowgroup">
                          {page.requests.map(item => {
                            const reqCache = item.cache_hit_rate ?? null;
                            const reqCacheTone = cacheRateTone(reqCache);
                            const nodeDisplay =
                              hasChildren && item.node_label
                                ? item.is_root
                                  ? t('usage_analytics.sessions_root_short')
                                  : sessionDisplayLabel(item.node_label, t, 'subsession')
                                : null;
                            return (
                              <tr key={item.ref} role="row">
                                <td role="cell" className={styles.requestTime}>
                                  <time
                                    dateTime={new Date(item.timestamp_ms).toISOString()}
                                    title={sessionDate(item.timestamp_ms, i18n.language)}
                                  >
                                    {formatRequestTimestamp(item.timestamp_ms, i18n.language, spansDays)}
                                  </time>
                                </td>
                                <td role="cell" className={styles.requestModel}>
                                  <span className={styles.entity}>
                                    <AnalyticsEntityIcon kind="model" candidates={[item.model, item.provider]} />
                                    <span className={styles.modelStack}>
                                      <strong>{item.model || '—'}</strong>
                                      <small className={styles.requestSubMeta}>
                                        <span>{item.provider}</span>
                                        {nodeDisplay ? (
                                          <span className={styles.requestNodeTag}>
                                            <span
                                              className={[
                                                styles.requestNodeDot,
                                                item.is_root ? styles.treeDotRoot : styles.treeDotChild,
                                              ].join(' ')}
                                              aria-hidden="true"
                                            />
                                            {nodeDisplay}
                                          </span>
                                        ) : null}
                                      </small>
                                    </span>
                                  </span>
                                </td>
                                <td role="cell" data-label={t('common.status')}>
                                  {item.failed ? (
                                    <span className={`${styles.statusPill} ${styles.statusPillFailed}`}>
                                      <span className={styles.statusDot} aria-hidden="true" />
                                      {t('usage_analytics.sessions_failed')}
                                    </span>
                                  ) : (
                                    <span className={styles.statusQuietSuccess}>
                                      <span className={styles.statusDotSuccess} aria-hidden="true" />
                                      {t('usage_analytics.sessions_success')}
                                    </span>
                                  )}
                                </td>
                                <td role="cell" className={styles.numeric} data-label={t('usage_analytics.sessions_tokens')}>
                                  <span title={number(item.total_tokens)}>
                                    {formatCompactNumber(item.total_tokens)}
                                  </span>
                                  {reqCache !== null ? (
                                    <small className={reqCacheTone ? styles[`cache_${reqCacheTone}`] : undefined}>
                                      {t('usage_analytics.sessions_cache_short')} {rate(reqCache)}
                                    </small>
                                  ) : null}
                                </td>
                                <td role="cell" className={styles.numeric} data-label={t('usage_analytics.sessions_cost')} title={money(item.cost_usd)}>
                                  <strong>{compactMoney(item.cost_usd)}</strong>
                                </td>
                              </tr>
                            );
                          })}
                        </tbody>
                      </table>
                    </div>
                  )}

                  {showPagination ? (
                    <LocalizedPaginationFooter
                      variant="flush"
                      currentPage={pageIndex + 1}
                      totalPages={totalPages}
                      totalCount={totalItems ?? 0}
                      startItem={0}
                      endItem={0}
                      pageSize={DETAIL_PAGE_SIZE}
                      pageSizeOptions={[]}
                      onPageChange={n => state.moveDetailPage(n - 1)}
                      onPageSizeChange={() => {}}
                      infoText={
                        totalItems !== null
                          ? t('usage_analytics.sessions_page_of', { page: pageIndex + 1, total: totalPages })
                          : t('usage_analytics.sessions_page', { page: pageIndex + 1 })
                      }
                      showPageJump={false}
                      disabled={state.detailLoading}
                    />
                  ) : null}
                </DrawerSectionCard>
              )}
            </DrawerTabPanel>)}
          </DrawerViewport>
        </DrawerBodyShell>
      )}
    </Drawer>
  );
}
