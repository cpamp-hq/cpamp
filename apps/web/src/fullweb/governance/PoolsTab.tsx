import { useMemo, useState } from 'react';
import { MetricSummaryCard } from '@/components/common/MetricSummaryCard';
import { WorkspaceListPanel } from '@/components/common/WorkspaceListPanel';
import { Button } from '@/components/ui/Button';
import { EmptyState } from '@/components/ui/EmptyState';
import { Input } from '@/components/ui/Input';
import { SegmentedTabs } from '@/components/ui/SegmentedTabs';
import { Skeleton } from '@/components/ui/Skeleton';
import { IconKey, IconPencil, IconPlus, IconSearch, IconTrash2, IconX } from '@/components/ui/icons';
import { governanceText } from '@/i18n/governanceWorkspace';
import type { PoolView } from '../governanceApi';
import { summarizeQuotaRule } from './governanceModel';
import styles from './governance.module.scss';

type StateFilter = 'all' | 'active' | 'disabled';

export interface PoolsTabProps {
  lang: string;
  pools: PoolView[] | null;
  loading: boolean;
  canWrite: boolean;
  mutatingId: string | null;
  onCreate: () => void;
  onInspect: (pool: PoolView, tab?: 'members' | 'rules') => void;
  onEdit: (pool: PoolView) => void;
  onToggleState: (pool: PoolView) => void;
  onDelete: (pool: PoolView) => void;
}

const PAGE_SIZE_OPTIONS = [10, 20, 50] as const;

export function PoolsTab({
  lang,
  pools,
  loading,
  canWrite,
  mutatingId,
  onCreate,
  onInspect,
  onEdit,
  onToggleState,
  onDelete,
}: PoolsTabProps) {
  const [filter, setFilter] = useState<StateFilter>('all');
  const [search, setSearch] = useState('');
  const [page, setPage] = useState(1);
  const [pageSize, setPageSize] = useState<number>(20);

  const stats = useMemo(() => {
    if (!pools) return null;
    let active = 0;
    let members = 0;
    for (const p of pools) {
      if (p.state === 'active') active += 1;
      members += p.memberCount;
    }
    return { total: pools.length, active, disabled: pools.length - active, members };
  }, [pools]);

  const filtered = useMemo(() => {
    if (!pools) return [];
    const q = search.trim().toLowerCase();
    return pools.filter((p) => {
      if (filter !== 'all' && p.state !== filter) return false;
      if (!q) return true;
      if (p.name.toLowerCase().includes(q)) return true;
      return p.rules.some((r) => summarizeQuotaRule(r, lang, 'soft').toLowerCase().includes(q));
    });
  }, [pools, filter, search, lang]);

  const totalPages = Math.max(1, Math.ceil(filtered.length / pageSize));
  const safePage = Math.min(page, totalPages);
  const pageItems = useMemo(
    () => filtered.slice((safePage - 1) * pageSize, safePage * pageSize),
    [filtered, safePage, pageSize]
  );

  const hasFilters = filter !== 'all' || search.trim().length > 0;
  const isColdLoading = pools === null && loading;

  return (
    <>
      {isColdLoading ? (
        <div className={styles.kpiGrid} data-testid="pools-kpi-skeleton">
          <Skeleton height={112} />
          <Skeleton height={112} />
          <Skeleton height={112} />
        </div>
      ) : stats ? (
        <div className={styles.kpiGrid} data-testid="pools-kpi-strip">
          <MetricSummaryCard
            label={governanceText(lang, 'kpiTotalPools')}
            value={String(stats.total)}
            meta={governanceText(lang, 'kpiPolicyMeta', {
              active: stats.active,
              disabled: stats.disabled,
            })}
            icon="cache"
            accent="cyan"
          />
          <MetricSummaryCard
            label={governanceText(lang, 'kpiActivePools')}
            value={String(stats.active)}
            meta={governanceText(lang, 'kpiActivePoolsMeta')}
            icon="available"
            accent="green"
          />
          <MetricSummaryCard
            label={governanceText(lang, 'kpiTotalMembers')}
            value={String(stats.members)}
            meta={governanceText(lang, 'kpiPoolMeta')}
            icon="key"
            accent="blue"
          />
        </div>
      ) : null}

      <WorkspaceListPanel
        testId="pools-list-panel"
        headerLeading={
          <div className={styles.toolbarRow}>
            <div className={styles.searchField}>
              <Input
                type="text"
                value={search}
                placeholder={governanceText(lang, 'searchPoolsPlaceholder')}
                aria-label={governanceText(lang, 'searchPoolsPlaceholder')}
                onChange={(e) => {
                  setSearch(e.target.value);
                  setPage(1);
                }}
                rightElement={
                  search ? (
                    <button
                      type="button"
                      className={styles.tagRemoveBtn}
                      aria-label={governanceText(lang, 'clearSearch')}
                      onClick={() => {
                        setSearch('');
                        setPage(1);
                      }}
                    >
                      <IconX size={14} />
                    </button>
                  ) : (
                    <IconSearch size={15} />
                  )
                }
              />
            </div>

            <SegmentedTabs
              variant="joined"
              size="sm"
              responsiveFullWidth={false}
              ariaLabel={governanceText(lang, 'colPolicyState')}
              activeTab={filter}
              onChange={(next) => {
                setFilter(next);
                setPage(1);
              }}
              items={[
                {
                  id: 'all',
                  label: `${governanceText(lang, 'filterAll')}${stats ? ` (${stats.total})` : ''}`,
                },
                {
                  id: 'active',
                  label: `${governanceText(lang, 'filterActive')}${stats ? ` (${stats.active})` : ''}`,
                },
                {
                  id: 'disabled',
                  label: `${governanceText(lang, 'filterDisabled')}${stats ? ` (${stats.disabled})` : ''}`,
                },
              ]}
            />

            {stats && stats.total > 0 ? (
              <span className={styles.toolbarMeta}>
                {governanceText(lang, 'poolsSummary', {
                  shown: filtered.length,
                  total: stats.total,
                })}
              </span>
            ) : null}
          </div>
        }
        loading={isColdLoading}
        loadingFallback={
          <div className={styles.skeletonSurface} data-testid="pools-table-skeleton">
            <Skeleton height={44} />
            <Skeleton height={44} />
            <Skeleton height={44} />
          </div>
        }
        empty={Boolean(pools && filtered.length === 0)}
        emptyFallback={
          hasFilters ? (
            <EmptyState
              variant="canvas"
              title={governanceText(lang, 'poolsNoMatchTitle')}
              description={governanceText(lang, 'poolsNoMatchDesc')}
              action={
                <Button
                  type="button"
                  variant="secondary"
                  size="sm"
                  onClick={() => {
                    setSearch('');
                    setFilter('all');
                    setPage(1);
                  }}
                >
                  {governanceText(lang, 'clearFilters')}
                </Button>
              }
            />
          ) : (
            <EmptyState
              variant="canvas"
              title={governanceText(lang, 'poolsEmptyTitle')}
              description={governanceText(lang, 'poolsEmptyDesc')}
              action={
                canWrite ? (
                  <Button type="button" variant="primary" size="sm" onClick={onCreate}>
                    <IconPlus size={15} />
                    {governanceText(lang, 'createPool')}
                  </Button>
                ) : undefined
              }
            />
          )
        }
        pagination={
          pools
            ? {
                variant: 'flush',
                currentPage: safePage,
                totalPages,
                infoText: governanceText(lang, 'paginationInfo', {
                  current: safePage,
                  total: totalPages,
                  count: filtered.length,
                }),
                prevLabel: governanceText(lang, 'paginationPrev'),
                nextLabel: governanceText(lang, 'paginationNext'),
                onPageChange: setPage,
                pageSize,
                pageSizeOptions: PAGE_SIZE_OPTIONS,
                formatPageSizeOption: (s) =>
                  governanceText(lang, 'paginationPerPage', { size: s }),
                onPageSizeChange: (nextSize) => {
                  setPageSize(nextSize);
                  setPage(1);
                },
              }
            : null
        }
      >
        <div className={styles.tableWrap}>
          <table className={styles.table} data-testid="pools-table">
            <thead>
              <tr>
                <th>{governanceText(lang, 'colPoolName')}</th>
                <th>{governanceText(lang, 'colPoolRules')}</th>
                <th>{governanceText(lang, 'colPoolMembers')}</th>
                <th>{governanceText(lang, 'colPolicyState')}</th>
                <th className={styles.colRight}>{governanceText(lang, 'colActions')}</th>
              </tr>
            </thead>
            <tbody>
              {pageItems.map((pool) => {
                const summaries = pool.rules.map((r) => summarizeQuotaRule(r, lang, 'soft'));
                const visible = summaries.slice(0, 3);
                const extra = Math.max(0, summaries.length - 3);
                const isBusy = mutatingId === pool.id;

                return (
                  <tr key={pool.id} data-testid={`pool-row-${pool.id}`}>
                    <td>
                      <div className={styles.nameCell}>
                        <button
                          type="button"
                          className={styles.nameButton}
                          onClick={() => onInspect(pool, 'members')}
                        >
                          {pool.name}
                        </button>
                      </div>
                    </td>
                    <td>
                      <div className={styles.summaryList}>
                        {visible.map((text, idx) => (
                          <span key={idx} className={styles.summaryChip} title={text}>
                            {text}
                          </span>
                        ))}
                        {extra > 0 ? (
                          <span className={[styles.summaryChip, styles.summaryChipMore].join(' ')}>
                            {governanceText(lang, 'moreCount', { count: extra })}
                          </span>
                        ) : null}
                      </div>
                    </td>
                    <td className={styles.colNumeric}>
                      <button
                        type="button"
                        className={styles.countLink}
                        onClick={() => onInspect(pool, 'members')}
                      >
                        <IconKey size={13} />
                        {pool.memberCount === 1 && !lang.startsWith('zh')
                          ? '1 key'
                          : governanceText(lang, 'boundKeysCount', { count: pool.memberCount })}
                      </button>
                    </td>
                    <td>
                      <span
                        className={[
                          styles.statusPill,
                          pool.state === 'active' ? styles.toneSuccess : styles.toneNeutral,
                        ].join(' ')}
                      >
                        <span className={styles.statusDot} aria-hidden="true" />
                        {governanceText(
                          lang,
                          pool.state === 'active' ? 'stateActive' : 'stateDisabled'
                        )}
                      </span>
                    </td>
                    <td className={styles.colRight}>
                      <div className={styles.rowActions}>
                        <Button
                          type="button"
                          variant="secondary"
                          size="xs"
                          disabled={isBusy}
                          onClick={() => onInspect(pool, 'members')}
                        >
                          {governanceText(
                            lang,
                            canWrite ? 'manageMembers' : 'drawerMembersTab'
                          )}
                        </Button>
                        {canWrite ? (
                          <>
                            <Button
                              type="button"
                              variant="ghost"
                              size="xs"
                              disabled={isBusy}
                              aria-label={governanceText(lang, 'edit')}
                              title={governanceText(lang, 'edit')}
                              onClick={() => onEdit(pool)}
                            >
                              <IconPencil size={14} />
                            </Button>
                            <Button
                              type="button"
                              variant="secondary"
                              size="xs"
                              loading={isBusy}
                              disabled={isBusy}
                              onClick={() => onToggleState(pool)}
                            >
                              {governanceText(
                                lang,
                                pool.state === 'active' ? 'disable' : 'enable'
                              )}
                            </Button>
                            <Button
                              type="button"
                              variant="ghost"
                              size="xs"
                              disabled={isBusy || pool.memberCount > 0}
                              title={
                                pool.memberCount > 0
                                  ? governanceText(lang, 'poolInUseHint', {
                                      count: pool.memberCount,
                                    })
                                  : governanceText(lang, 'delete')
                              }
                              aria-label={governanceText(lang, 'delete')}
                              onClick={() => onDelete(pool)}
                            >
                              <IconTrash2 size={14} />
                            </Button>
                          </>
                        ) : null}
                      </div>
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      </WorkspaceListPanel>
    </>
  );
}
