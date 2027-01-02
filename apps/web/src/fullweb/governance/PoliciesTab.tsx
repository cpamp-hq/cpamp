import { useMemo, useState } from 'react';
import { MetricSummaryCard } from '@/components/common/MetricSummaryCard';
import { WorkspaceListPanel } from '@/components/common/WorkspaceListPanel';
import { Button } from '@/components/ui/Button';
import { EmptyState } from '@/components/ui/EmptyState';
import { Input } from '@/components/ui/Input';
import { SegmentedTabs } from '@/components/ui/SegmentedTabs';
import { Skeleton } from '@/components/ui/Skeleton';
import {
  IconCopy,
  IconKey,
  IconPencil,
  IconPlus,
  IconSearch,
  IconTrash2,
  IconX,
} from '@/components/ui/icons';
import { governanceText } from '@/i18n/governanceWorkspace';
import type { PolicyView } from '../governanceApi';
import {
  summarizePolicyEnforcementMode,
  summarizePolicyHighlights,
} from './governanceModel';
import styles from './governance.module.scss';

type StateFilter = 'all' | 'active' | 'disabled';

export interface PoliciesTabProps {
  lang: string;
  policies: PolicyView[] | null;
  loading: boolean;
  canWrite: boolean;
  mutatingId: string | null;
  onCreate: () => void;
  onInspect: (policy: PolicyView, tab?: 'overview' | 'bindings') => void;
  onEdit: (policy: PolicyView) => void;
  onDuplicate: (policy: PolicyView) => void;
  onToggleState: (policy: PolicyView) => void;
  onDelete: (policy: PolicyView) => void;
}

const PAGE_SIZE_OPTIONS = [10, 20, 50] as const;

export function PoliciesTab({
  lang,
  policies,
  loading,
  canWrite,
  mutatingId,
  onCreate,
  onInspect,
  onEdit,
  onDuplicate,
  onToggleState,
  onDelete,
}: PoliciesTabProps) {
  const [filter, setFilter] = useState<StateFilter>('all');
  const [search, setSearch] = useState('');
  const [page, setPage] = useState(1);
  const [pageSize, setPageSize] = useState<number>(20);

  const stats = useMemo(() => {
    if (!policies) return null;
    let active = 0;
    let disabled = 0;
    let boundKeys = 0;
    for (const p of policies) {
      if (p.state === 'active') active += 1;
      else disabled += 1;
      boundKeys += p.boundKeyCount;
    }
    return { total: policies.length, active, disabled, boundKeys };
  }, [policies]);

  const filtered = useMemo(() => {
    if (!policies) return [];
    const q = search.trim().toLowerCase();
    return policies.filter((p) => {
      if (filter !== 'all' && p.state !== filter) return false;
      if (!q) return true;
      if (p.name.toLowerCase().includes(q)) return true;
      const summary = summarizePolicyHighlights(p, lang).join(' ').toLowerCase();
      return summary.includes(q);
    });
  }, [policies, filter, search, lang]);

  const totalPages = Math.max(1, Math.ceil(filtered.length / pageSize));
  const safePage = Math.min(page, totalPages);
  const pageItems = useMemo(
    () => filtered.slice((safePage - 1) * pageSize, safePage * pageSize),
    [filtered, safePage, pageSize]
  );

  const hasFilters = filter !== 'all' || search.trim().length > 0;
  const isColdLoading = policies === null && loading;

  return (
    <>
      {/* KPI strip: reserve height while cold-loading; never flash false zeros */}
      {isColdLoading ? (
        <div className={styles.kpiGrid} data-testid="policies-kpi-skeleton">
          <Skeleton height={112} />
          <Skeleton height={112} />
          <Skeleton height={112} />
        </div>
      ) : stats ? (
        <div className={styles.kpiGrid} data-testid="policies-kpi-strip">
          <MetricSummaryCard
            label={governanceText(lang, 'kpiTotalPolicies')}
            value={String(stats.total)}
            meta={governanceText(lang, 'kpiPolicyMeta', {
              active: stats.active,
              disabled: stats.disabled,
            })}
            icon="credential"
            accent="blue"
          />
          <MetricSummaryCard
            label={governanceText(lang, 'kpiActivePolicies')}
            value={String(stats.active)}
            meta={governanceText(lang, 'kpiActiveMeta')}
            icon="available"
            accent="green"
          />
          <MetricSummaryCard
            label={governanceText(lang, 'kpiBoundKeys')}
            value={String(stats.boundKeys)}
            meta={governanceText(lang, 'kpiBoundMeta')}
            icon="key"
            accent="indigo"
          />
        </div>
      ) : null}

      <WorkspaceListPanel
        testId="policies-list-panel"
        headerLeading={
          <div className={styles.toolbarRow}>
            <div className={styles.searchField}>
              <Input
                type="text"
                value={search}
                placeholder={governanceText(lang, 'searchPoliciesPlaceholder')}
                aria-label={governanceText(lang, 'searchPoliciesPlaceholder')}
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
                {governanceText(lang, 'policiesSummary', {
                  shown: filtered.length,
                  total: stats.total,
                })}
              </span>
            ) : null}
          </div>
        }
        loading={isColdLoading}
        loadingFallback={
          <div className={styles.skeletonSurface} data-testid="policies-table-skeleton">
            <Skeleton height={44} />
            <Skeleton height={44} />
            <Skeleton height={44} />
            <Skeleton height={44} />
          </div>
        }
        empty={Boolean(policies && filtered.length === 0)}
        emptyFallback={
          hasFilters ? (
            <EmptyState
              variant="canvas"
              title={governanceText(lang, 'policiesNoMatchTitle')}
              description={governanceText(lang, 'policiesNoMatchDesc')}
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
              title={governanceText(lang, 'policiesEmptyTitle')}
              description={governanceText(lang, 'policiesEmptyDesc')}
              action={
                canWrite ? (
                  <Button type="button" variant="primary" size="sm" onClick={onCreate}>
                    <IconPlus size={15} />
                    {governanceText(lang, 'createPolicy')}
                  </Button>
                ) : undefined
              }
            />
          )
        }
        pagination={
          policies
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
          <table className={styles.table} data-testid="policies-table">
            <thead>
              <tr>
                <th>{governanceText(lang, 'colPolicyName')}</th>
                <th>{governanceText(lang, 'colPolicyRules')}</th>
                <th>{governanceText(lang, 'colPolicyMode')}</th>
                <th>{governanceText(lang, 'colPolicyBound')}</th>
                <th>{governanceText(lang, 'colPolicyState')}</th>
                <th className={styles.colRight}>{governanceText(lang, 'colActions')}</th>
              </tr>
            </thead>
            <tbody>
              {pageItems.map((policy) => {
                const highlights = summarizePolicyHighlights(policy, lang);
                const visibleHighlights = highlights.slice(0, 3);
                const extraCount = Math.max(0, highlights.length - 3);
                const enf = summarizePolicyEnforcementMode(policy, lang);
                const isBusy = mutatingId === policy.id;
                const enfClass =
                  enf.tone === 'danger'
                    ? styles.toneDanger
                    : enf.tone === 'warning'
                      ? styles.toneWarning
                      : enf.tone === 'info'
                        ? styles.toneInfo
                        : styles.toneNeutral;

                return (
                  <tr key={policy.id} data-testid={`policy-row-${policy.id}`}>
                    <td>
                      <div className={styles.nameCell}>
                        <button
                          type="button"
                          className={styles.nameButton}
                          onClick={() => onInspect(policy, 'overview')}
                        >
                          {policy.name}
                        </button>
                      </div>
                    </td>
                    <td>
                      {visibleHighlights.length > 0 ? (
                        <div className={styles.summaryList}>
                          {visibleHighlights.map((text, idx) => (
                            <span key={idx} className={styles.summaryChip} title={text}>
                              {text}
                            </span>
                          ))}
                          {extraCount > 0 ? (
                            <span
                              className={[styles.summaryChip, styles.summaryChipMore].join(' ')}
                              title={highlights.slice(3).join(' · ')}
                            >
                              {governanceText(lang, 'moreCount', { count: extraCount })}
                            </span>
                          ) : null}
                        </div>
                      ) : (
                        <span className={styles.mutedText}>
                          {governanceText(lang, 'noRestrictionsConfigured')}
                        </span>
                      )}
                    </td>
                    <td>
                      <span className={[styles.statusPill, enfClass].join(' ')}>
                        {enf.label}
                      </span>
                    </td>
                    <td className={styles.colNumeric}>
                      <button
                        type="button"
                        className={styles.countLink}
                        onClick={() => onInspect(policy, 'bindings')}
                      >
                        <IconKey size={13} />
                        {policy.boundKeyCount === 1 && !lang.startsWith('zh')
                          ? '1 key'
                          : governanceText(lang, 'boundKeysCount', { count: policy.boundKeyCount })}
                      </button>
                    </td>
                    <td>
                      <span
                        className={[
                          styles.statusPill,
                          policy.state === 'active' ? styles.toneSuccess : styles.toneNeutral,
                        ].join(' ')}
                      >
                        <span className={styles.statusDot} aria-hidden="true" />
                        {governanceText(
                          lang,
                          policy.state === 'active' ? 'stateActive' : 'stateDisabled'
                        )}
                      </span>
                    </td>
                    <td className={styles.colRight}>
                      <div className={styles.rowActions}>
                        {canWrite ? (
                          <>
                            <Button
                              type="button"
                              variant="ghost"
                              size="xs"
                              disabled={isBusy}
                              onClick={() => onEdit(policy)}
                              title={governanceText(lang, 'edit')}
                              aria-label={governanceText(lang, 'edit')}
                            >
                              <IconPencil size={14} />
                            </Button>
                            <Button
                              type="button"
                              variant="ghost"
                              size="xs"
                              disabled={isBusy}
                              onClick={() => onDuplicate(policy)}
                              title={governanceText(lang, 'duplicate')}
                              aria-label={governanceText(lang, 'duplicate')}
                            >
                              <IconCopy size={14} />
                            </Button>
                            <Button
                              type="button"
                              variant="secondary"
                              size="xs"
                              loading={isBusy}
                              disabled={isBusy}
                              onClick={() => onToggleState(policy)}
                            >
                              {governanceText(
                                lang,
                                policy.state === 'active' ? 'disable' : 'enable'
                              )}
                            </Button>
                            <Button
                              type="button"
                              variant="ghost"
                              size="xs"
                              disabled={isBusy || policy.boundKeyCount > 0}
                              title={
                                policy.boundKeyCount > 0
                                  ? governanceText(lang, 'policyInUseHint', {
                                      count: policy.boundKeyCount,
                                    })
                                  : governanceText(lang, 'delete')
                              }
                              aria-label={governanceText(lang, 'delete')}
                              onClick={() => onDelete(policy)}
                            >
                              <IconTrash2 size={14} />
                            </Button>
                          </>
                        ) : (
                          <Button
                            type="button"
                            variant="secondary"
                            size="xs"
                            onClick={() => onInspect(policy, 'overview')}
                          >
                            {governanceText(lang, 'drawerOverviewTab')}
                          </Button>
                        )}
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
