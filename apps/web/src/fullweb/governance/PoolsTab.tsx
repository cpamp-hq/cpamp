import { useMemo, useState } from 'react';
import { WorkspaceListPanel } from '@/components/common/WorkspaceListPanel';
import { DrawerStatusPill } from '@/components/common/WorkspaceDrawer';
import { Button } from '@/components/ui/Button';
import { EmptyState } from '@/components/ui/EmptyState';
import { Skeleton } from '@/components/ui/Skeleton';
import type { SortDirection } from '@/components/ui/SortControl';
import {
  IconBan,
  IconCheck,
  IconKey,
  IconPencil,
  IconPlus,
} from '@/components/ui/icons';
import { governanceText } from '@/i18n/governanceWorkspace';
import type { PoolView } from '../governanceApi';
import {
  summarizePoolCardRows,
  summarizeQuotaRule,
  type PolicyHighlightTone,
} from './governanceModel';
import styles from './governance.module.scss';

export type PoolStateFilter = 'all' | 'active' | 'disabled';
export type PoolSortKey = 'updated' | 'members' | 'name';

export interface PoolsTabProps {
  lang: string;
  pools: PoolView[] | null;
  loading: boolean;
  canWrite: boolean;
  mutatingId: string | null;
  filter: PoolStateFilter;
  search: string;
  sortKey: PoolSortKey;
  sortDirection: SortDirection;
  onResetFilters: () => void;
  onCreate: () => void;
  onInspect: (pool: PoolView, tab?: 'members' | 'rules') => void;
  onEdit: (pool: PoolView) => void;
  onToggleState: (pool: PoolView) => void;
}

function poolRuleTone(enforcementMode: string | undefined): PolicyHighlightTone {
  if (enforcementMode === 'hard') return 'danger';
  if (enforcementMode === 'observed') return 'neutral';
  return 'info';
}

function chipToneClass(tone: PolicyHighlightTone): string {
  switch (tone) {
    case 'info':
      return styles.summaryChipInfo;
    case 'success':
      return styles.summaryChipSuccess;
    case 'warning':
      return styles.summaryChipWarning;
    case 'danger':
      return styles.summaryChipDanger;
    default:
      return styles.summaryChipNeutral;
  }
}

function dotToneClass(tone: PolicyHighlightTone): string {
  switch (tone) {
    case 'info':
      return styles.entityCardRuleDotInfo;
    case 'success':
      return styles.entityCardRuleDotSuccess;
    case 'warning':
      return styles.entityCardRuleDotWarning;
    case 'danger':
      return styles.entityCardRuleDotDanger;
    default:
      return styles.entityCardRuleDotNeutral;
  }
}

function formatCompactTimestamp(ms: number | undefined): string {
  if (!ms || !Number.isFinite(ms)) return '--';
  const parsed = new Date(ms);
  if (Number.isNaN(parsed.getTime())) return '--';
  const pad = (n: number) => String(n).padStart(2, '0');
  return `${parsed.getFullYear()}/${pad(parsed.getMonth() + 1)}/${pad(parsed.getDate())} ${pad(parsed.getHours())}:${pad(parsed.getMinutes())}`;
}

export function PoolsTab({
  lang,
  pools,
  loading,
  canWrite,
  mutatingId,
  filter,
  search,
  sortKey,
  sortDirection,
  onResetFilters,
  onCreate,
  onInspect,
  onEdit,
  onToggleState,
}: PoolsTabProps) {
  const [viewMode, setViewMode] = useState<'table' | 'cards'>('table');
  const [page, setPage] = useState(1);
  const [pageSize, setPageSize] = useState(20);

  const filtered = useMemo(() => {
    if (!pools) return [];
    const q = search.trim().toLowerCase();
    const matched = pools.filter((pool) => {
      if (filter !== 'all' && pool.state !== filter) return false;
      if (!q) return true;
      if (pool.name.toLowerCase().includes(q)) return true;
      return pool.rules.some((rule) => summarizeQuotaRule(rule, lang, 'soft').toLowerCase().includes(q));
    });

    const dir = sortDirection === 'asc' ? 1 : -1;
    return [...matched].sort((a, b) => {
      if (sortKey === 'name') {
        return a.name.localeCompare(b.name) * dir;
      }
      if (sortKey === 'members') {
        const diff = a.memberCount - b.memberCount;
        if (diff !== 0) return diff * dir;
      }
      const aTime = a.updatedAtMs || a.createdAtMs || 0;
      const bTime = b.updatedAtMs || b.createdAtMs || 0;
      if (aTime !== bTime) return (aTime - bTime) * dir;
      return a.name.localeCompare(b.name);
    });
  }, [pools, filter, search, sortKey, sortDirection, lang]);

  const totalPages = Math.max(1, Math.ceil(filtered.length / pageSize));
  const safePage = Math.min(page, totalPages);
  const startIdx = (safePage - 1) * pageSize;
  const pagedPools = useMemo(
    () => filtered.slice(startIdx, startIdx + pageSize),
    [filtered, startIdx, pageSize]
  );

  const isInitialLoading = loading && pools === null;
  const hasFilters = filter !== 'all' || search.trim().length > 0;

  return (
    <WorkspaceListPanel<'table' | 'cards'>
      testId="pools-list-panel"
      showHeader={!isInitialLoading && Boolean(pools && pools.length > 0)}
      summary={governanceText(lang, 'listCountTotal', { count: filtered.length })}
      viewMode={{
        idBase: 'pools-view-mode',
        value: viewMode,
        onChange: setViewMode,
        tableId: 'table',
        cardsId: 'cards',
        tableLabel: governanceText(lang, 'viewTable'),
        cardsLabel: governanceText(lang, 'viewCards'),
        ariaLabel: governanceText(lang, 'viewModeAria'),
        tableTestId: 'pools-view-table',
        cardsTestId: 'pools-view-cards',
      }}
      loading={isInitialLoading}
      loadingFallback={
        <div className={styles.skeletonCardRows} data-testid="pools-loading-skeleton">
          <div className={styles.skeletonCardRow}>
            <Skeleton height={22} width="24%" />
            <Skeleton height={22} width="46%" />
            <Skeleton height={22} width="18%" />
          </div>
          <div className={styles.skeletonCardRow}>
            <Skeleton height={22} width="28%" />
            <Skeleton height={22} width="42%" />
            <Skeleton height={22} width="18%" />
          </div>
          <div className={styles.skeletonCardRow}>
            <Skeleton height={22} width="22%" />
            <Skeleton height={22} width="48%" />
            <Skeleton height={22} width="18%" />
          </div>
        </div>
      }
      empty={!isInitialLoading && filtered.length === 0}
      emptyFallback={
        <EmptyState
          variant="inline"
          title={
            hasFilters
              ? governanceText(lang, 'poolsNoMatchTitle')
              : governanceText(lang, 'poolsEmptyTitle')
          }
          description={
            hasFilters
              ? governanceText(lang, 'poolsNoMatchDesc')
              : governanceText(lang, 'poolsEmptyDesc')
          }
          action={
            hasFilters ? (
              <Button
                type="button"
                variant="secondary"
                size="sm"
                onClick={() => {
                  onResetFilters();
                  setPage(1);
                }}
              >
                {governanceText(lang, 'clearFilters')}
              </Button>
            ) : canWrite ? (
              <Button type="button" variant="primary" size="sm" onClick={onCreate}>
                <IconPlus size={15} />
                {governanceText(lang, 'createPool')}
              </Button>
            ) : undefined
          }
        />
      }
      pagination={
        !isInitialLoading && filtered.length > 0
          ? {
              currentPage: safePage,
              totalPages,
              infoText: governanceText(lang, 'paginationInfo', {
                current: safePage,
                total: totalPages,
                count: filtered.length,
              }),
              pageSize,
              pageSizeOptions: [10, 20, 50],
              pageSizeLabel: governanceText(lang, 'paginationPerPageLabel'),
              formatPageSizeOption: (size) =>
                governanceText(lang, 'paginationPerPage', { size }),
              onPageChange: (next) => setPage(next),
              onPageSizeChange: (nextSize) => {
                setPageSize(nextSize);
                setPage(1);
              },
              prevLabel: governanceText(lang, 'paginationPrev'),
              nextLabel: governanceText(lang, 'paginationNext'),
              showPageJump: true,
              jumpPrefixLabel: governanceText(lang, 'paginationJumpPrefix'),
              jumpSuffixLabel: governanceText(lang, 'paginationJumpSuffix'),
              jumpInputAriaLabel: governanceText(lang, 'paginationJumpAria'),
            }
          : null
      }
    >
      {viewMode === 'table' ? (
        <div className={styles.tableWrap}>
          <table
            className={[styles.cardRowTable, styles.poolsCols].join(' ')}
            data-testid="pools-table"
          >
            <thead>
              <tr>
                <th>{governanceText(lang, 'colPoolName')}</th>
                <th className={styles.colCenter}>{governanceText(lang, 'colPolicyState')}</th>
                <th>{governanceText(lang, 'colPoolRules')}</th>
                <th>{governanceText(lang, 'colPoolMembers')}</th>
                <th>{governanceText(lang, 'colTime')}</th>
                <th className={styles.colRight}>{governanceText(lang, 'colActions')}</th>
              </tr>
            </thead>
            <tbody>
              {pagedPools.map((pool) => {
                const rules = pool.rules;
                const memberCount = pool.memberCount;
                const isMutating = mutatingId === pool.id;
                const isActive = pool.state === 'active';
                return (
                  <tr
                    key={pool.id}
                    data-testid={`pool-row-${pool.id}`}
                    className={!isActive ? styles.rowDisabled : undefined}
                    tabIndex={0}
                    onClick={() => onInspect(pool, 'members')}
                    onKeyDown={(e) => {
                      if (e.target !== e.currentTarget) return;
                      if (e.key === 'Enter' || e.key === ' ') {
                        e.preventDefault();
                        onInspect(pool, 'members');
                      }
                    }}
                  >
                    <td>
                      <div className={styles.nameCell}>
                        <button
                          type="button"
                          className={styles.nameButton}
                          onClick={(e) => {
                            e.stopPropagation();
                            onInspect(pool, 'members');
                          }}
                          title={pool.name}
                        >
                          {pool.name}
                        </button>
                        <span className={styles.metaSub}>
                          {governanceText(lang, 'rulesCountLabel', { count: rules.length })}
                        </span>
                      </div>
                    </td>

                    <td className={styles.colCenter}>
                      <DrawerStatusPill tone={isActive ? 'success' : 'neutral'} dot>
                        {governanceText(lang, isActive ? 'stateActive' : 'stateDisabled')}
                      </DrawerStatusPill>
                    </td>

                    <td>
                      {rules.length > 0 ? (
                        <div className={styles.summaryList}>
                          {rules.slice(0, 2).map((rule, idx) => (
                            <span
                              key={rule.id || idx}
                              className={[
                                styles.summaryChip,
                                chipToneClass(poolRuleTone(rule.enforcement)),
                              ].join(' ')}
                            >
                              {summarizeQuotaRule(rule, lang, 'soft')}
                            </span>
                          ))}
                          {rules.length > 2 ? (
                            <span className={[styles.summaryChip, styles.summaryChipNeutral].join(' ')}>
                              {governanceText(lang, 'moreCount', { count: rules.length - 2 })}
                            </span>
                          ) : null}
                        </div>
                      ) : (
                        <span className={styles.mutedText}>--</span>
                      )}
                    </td>

                    <td>
                      <button
                        type="button"
                        className={styles.countLink}
                        onClick={(e) => {
                          e.stopPropagation();
                          e.currentTarget.blur();
                          onInspect(pool, 'members');
                        }}
                        data-testid={`pool-members-link-${pool.id}`}
                      >
                        <IconKey size={13} />
                        {governanceText(lang, 'boundKeysCount', { count: memberCount })}
                      </button>
                    </td>

                    <td>
                      <div className={styles.timeCell}>
                        <div className={styles.timeRow}>
                          <span className={styles.timePrefix}>
                            {governanceText(lang, 'timeUpdatedShort')}
                          </span>
                          <span className={styles.timeValue}>
                            {formatCompactTimestamp(pool.updatedAtMs)}
                          </span>
                        </div>
                        <div className={styles.timeRow}>
                          <span className={styles.timePrefix}>
                            {governanceText(lang, 'timeCreatedShort')}
                          </span>
                          <span className={styles.timeValue}>
                            {formatCompactTimestamp(pool.createdAtMs)}
                          </span>
                        </div>
                      </div>
                    </td>

                    <td className={styles.colRight}>
                      <div
                        className={styles.rowActionsCell}
                        onClick={(e) => e.stopPropagation()}
                      >
                        {canWrite ? (
                          <>
                            <div className={styles.quickActionsGroup}>
                              <button
                                type="button"
                                className={styles.quickIconBtn}
                                title={governanceText(lang, 'edit')}
                                aria-label={governanceText(lang, 'edit')}
                                disabled={isMutating}
                                onClick={() => onEdit(pool)}
                                data-testid={`pool-edit-${pool.id}`}
                              >
                                <IconPencil size={13} />
                              </button>
                              <button
                                type="button"
                                className={styles.quickIconBtn}
                                title={governanceText(lang, isActive ? 'disable' : 'enable')}
                                aria-label={governanceText(lang, isActive ? 'disable' : 'enable')}
                                disabled={isMutating}
                                onClick={() => onToggleState(pool)}
                                data-testid={`pool-toggle-${pool.id}`}
                              >
                                {isActive ? <IconBan size={13} /> : <IconCheck size={13} />}
                              </button>
                            </div>
                            <span className={styles.actionDivider} aria-hidden="true" />
                          </>
                        ) : null}
                        <button
                          type="button"
                          className={styles.rowDetailBtn}
                          onClick={() => onInspect(pool, 'members')}
                          data-testid={`pool-view-${pool.id}`}
                        >
                          {governanceText(lang, 'details')}
                        </button>
                      </div>
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      ) : (
        <div className={styles.entityCardGrid} data-testid="pools-cards">
          {pagedPools.map((pool) => {
            const ruleRows = summarizePoolCardRows(pool, lang);
            const visibleRows = ruleRows.slice(0, 4);
            const extraCount = Math.max(0, ruleRows.length - visibleRows.length);
            const memberCount = pool.memberCount;
            const isMutating = mutatingId === pool.id;
            const isActive = pool.state === 'active';
            return (
              <article
                key={pool.id}
                className={[styles.entityCard, !isActive ? styles.entityCardDisabled : '']
                  .filter(Boolean)
                  .join(' ')}
                data-testid={`pool-row-${pool.id}`}
                tabIndex={0}
                onClick={() => onInspect(pool, 'members')}
                onKeyDown={(e) => {
                  if (e.target !== e.currentTarget) return;
                  if (e.key === 'Enter' || e.key === ' ') {
                    e.preventDefault();
                    onInspect(pool, 'members');
                  }
                }}
              >
                <div className={styles.entityCardHeader}>
                  <div className={styles.entityCardIdentity}>
                    <button
                      type="button"
                      className={styles.entityCardTitleBtn}
                      onClick={(e) => {
                        e.stopPropagation();
                        onInspect(pool, 'members');
                      }}
                      title={pool.name}
                    >
                      {pool.name}
                    </button>
                    <span className={styles.entityCardSubtitle}>
                      {governanceText(lang, 'timeUpdatedShort')}{' '}
                      {formatCompactTimestamp(pool.updatedAtMs)}
                    </span>
                  </div>
                  <div className={styles.entityCardHeadRight}>
                    <span
                      className={[
                        styles.entityCardStatusBadge,
                        isActive
                          ? styles.entityCardStatusActive
                          : styles.entityCardStatusDisabled,
                      ].join(' ')}
                    >
                      {governanceText(lang, isActive ? 'stateActive' : 'stateDisabled')}
                    </span>
                  </div>
                </div>

                <div className={styles.entityCardMetaRow}>
                  <span
                    className={[
                      styles.entityCardMetaBadge,
                      isActive ? styles.entityCardMetaBadgePrimary : '',
                    ]
                      .filter(Boolean)
                      .join(' ')}
                  >
                    {governanceText(lang, 'cardSharedBudgetBadge')}
                  </span>
                  <button
                    type="button"
                    className={[styles.entityCardMetaBadge, styles.entityCardMetaBtn].join(' ')}
                    onClick={(e) => {
                      e.stopPropagation();
                      e.currentTarget.blur();
                      onInspect(pool, 'members');
                    }}
                    data-testid={`pool-members-link-${pool.id}`}
                  >
                    {governanceText(lang, 'boundKeysCount', { count: memberCount })}
                  </button>
                  <span className={styles.entityCardMetaBadge}>
                    {governanceText(lang, 'rulesCountLabel', { count: ruleRows.length })}
                  </span>
                </div>

                <div className={styles.entityCardRulesSurface}>
                  <div className={styles.entityCardSectionHeader}>
                    <span className={styles.entityCardSectionTitle}>
                      {governanceText(lang, 'cardPoolRulesHeading')}
                    </span>
                    {extraCount > 0 ? (
                      <span className={styles.entityCardSectionCount}>
                        {governanceText(lang, 'cardMoreRules', { count: extraCount })}
                      </span>
                    ) : null}
                  </div>
                  {visibleRows.length > 0 ? (
                    <div className={styles.entityCardRuleRows}>
                      {visibleRows.map((row, idx) => (
                        <div key={`${row.label}-${idx}`} className={styles.entityCardRuleRow}>
                          <span className={styles.entityCardRuleLabelWrap}>
                            <span
                              className={[
                                styles.entityCardRuleDot,
                                dotToneClass(isActive ? row.tone : 'neutral'),
                              ].join(' ')}
                              aria-hidden="true"
                            />
                            <span className={styles.entityCardRuleLabel} title={row.label}>
                              {row.label}
                            </span>
                          </span>
                          <span className={styles.entityCardRuleValueWrap}>
                            {row.sub ? (
                              <span className={styles.entityCardRuleSub}>{row.sub}</span>
                            ) : null}
                            <span className={styles.entityCardRuleValue} title={row.value}>
                              {row.value}
                            </span>
                          </span>
                        </div>
                      ))}
                    </div>
                  ) : (
                    <div className={styles.entityCardRuleEmpty}>--</div>
                  )}
                </div>

                <div
                  className={styles.entityCardFooter}
                  onClick={(e) => e.stopPropagation()}
                >
                  <div className={styles.entityCardFooterLeft}>
                    {canWrite ? (
                      <button
                        type="button"
                        className={[
                          styles.entityCardSoftBtn,
                          isActive
                            ? styles.entityCardSoftBtnWarn
                            : styles.entityCardSoftBtnSuccess,
                        ].join(' ')}
                        title={governanceText(lang, isActive ? 'disable' : 'enable')}
                        aria-label={governanceText(lang, isActive ? 'disable' : 'enable')}
                        disabled={isMutating}
                        onClick={() => onToggleState(pool)}
                        data-testid={`pool-toggle-${pool.id}`}
                      >
                        {isActive ? <IconBan size={13} /> : <IconCheck size={13} />}
                      </button>
                    ) : null}
                    <button
                      type="button"
                      className={styles.entityCardSoftBtn}
                      title={governanceText(lang, 'drawerMembersTab')}
                      aria-label={governanceText(lang, 'drawerMembersTab')}
                      onClick={() => onInspect(pool, 'members')}
                    >
                      <IconKey size={13} />
                    </button>
                  </div>
                  <div className={styles.entityCardFooterRight}>
                    {canWrite ? (
                      <button
                        type="button"
                        className={[styles.entityCardSoftBtn, styles.entityCardSoftBtnPrimary].join(' ')}
                        title={governanceText(lang, 'edit')}
                        aria-label={governanceText(lang, 'edit')}
                        disabled={isMutating}
                        onClick={() => onEdit(pool)}
                        data-testid={`pool-edit-${pool.id}`}
                      >
                        <IconPencil size={13} />
                      </button>
                    ) : null}
                    <button
                      type="button"
                      className={styles.entityCardDetailBtn}
                      onClick={() => onInspect(pool, 'members')}
                      data-testid={`pool-view-${pool.id}`}
                    >
                      {governanceText(lang, 'details')}
                    </button>
                  </div>
                </div>
              </article>
            );
          })}
        </div>
      )}
    </WorkspaceListPanel>
  );
}
