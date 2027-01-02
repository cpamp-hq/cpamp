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
import type { PolicyView } from '../governanceApi';
import {
  summarizePolicyCardRows,
  summarizePolicyEnforcementMode,
  summarizePolicyHighlightItems,
  type PolicyHighlightTone,
} from './governanceModel';
import styles from './governance.module.scss';

export type PolicyStateFilter = 'all' | 'active' | 'disabled';
export type PolicySortKey = 'updated' | 'bound' | 'name';

export interface PoliciesTabProps {
  lang: string;
  policies: PolicyView[] | null;
  loading: boolean;
  canWrite: boolean;
  mutatingId: string | null;
  filter: PolicyStateFilter;
  search: string;
  sortKey: PolicySortKey;
  sortDirection: SortDirection;
  onResetFilters: () => void;
  onCreate: () => void;
  onInspect: (policy: PolicyView, tab?: 'overview' | 'bindings') => void;
  onEdit: (policy: PolicyView) => void;
  onToggleState: (policy: PolicyView) => void;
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

export function PoliciesTab({
  lang,
  policies,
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
}: PoliciesTabProps) {
  const [viewMode, setViewMode] = useState<'table' | 'cards'>('table');
  const [page, setPage] = useState(1);
  const [pageSize, setPageSize] = useState(20);

  const filtered = useMemo(() => {
    if (!policies) return [];
    const q = search.trim().toLowerCase();
    const matched = policies.filter((policy) => {
      if (filter !== 'all' && policy.state !== filter) return false;
      if (!q) return true;
      if (policy.name.toLowerCase().includes(q)) return true;
      const items = summarizePolicyHighlightItems(policy, lang);
      return items.some((item) => item.text.toLowerCase().includes(q));
    });

    const dir = sortDirection === 'asc' ? 1 : -1;
    return [...matched].sort((a, b) => {
      if (sortKey === 'name') {
        return a.name.localeCompare(b.name) * dir;
      }
      if (sortKey === 'bound') {
        const diff = a.boundKeyCount - b.boundKeyCount;
        if (diff !== 0) return diff * dir;
      }
      const aTime = a.updatedAtMs || a.createdAtMs || 0;
      const bTime = b.updatedAtMs || b.createdAtMs || 0;
      if (aTime !== bTime) return (aTime - bTime) * dir;
      return a.name.localeCompare(b.name);
    });
  }, [policies, filter, search, sortKey, sortDirection, lang]);

  const totalPages = Math.max(1, Math.ceil(filtered.length / pageSize));
  const safePage = Math.min(page, totalPages);
  const startIdx = (safePage - 1) * pageSize;
  const pagedPolicies = useMemo(
    () => filtered.slice(startIdx, startIdx + pageSize),
    [filtered, startIdx, pageSize]
  );

  const isInitialLoading = loading && policies === null;
  const hasFilters = filter !== 'all' || search.trim().length > 0;

  return (
    <WorkspaceListPanel<'table' | 'cards'>
      testId="policies-list-panel"
      showHeader={!isInitialLoading && Boolean(policies && policies.length > 0)}
      summary={governanceText(lang, 'listCountTotal', { count: filtered.length })}
      viewMode={{
        idBase: 'policies-view-mode',
        value: viewMode,
        onChange: setViewMode,
        tableId: 'table',
        cardsId: 'cards',
        tableLabel: governanceText(lang, 'viewTable'),
        cardsLabel: governanceText(lang, 'viewCards'),
        ariaLabel: governanceText(lang, 'viewModeAria'),
        tableTestId: 'policies-view-table',
        cardsTestId: 'policies-view-cards',
      }}
      loading={isInitialLoading}
      loadingFallback={
        <div className={styles.skeletonCardRows} data-testid="policies-loading-skeleton">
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
              ? governanceText(lang, 'policiesNoMatchTitle')
              : governanceText(lang, 'policiesEmptyTitle')
          }
          description={
            hasFilters
              ? governanceText(lang, 'policiesNoMatchDesc')
              : governanceText(lang, 'policiesEmptyDesc')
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
                {governanceText(lang, 'createPolicy')}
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
            className={[styles.cardRowTable, styles.policiesCols].join(' ')}
            data-testid="policies-table"
          >
            <thead>
              <tr>
                <th>{governanceText(lang, 'colPolicyName')}</th>
                <th className={styles.colCenter}>{governanceText(lang, 'colPolicyState')}</th>
                <th>{governanceText(lang, 'colPolicyRules')}</th>
                <th>{governanceText(lang, 'colPolicyBound')}</th>
                <th>{governanceText(lang, 'colTime')}</th>
                <th className={styles.colRight}>{governanceText(lang, 'colActions')}</th>
              </tr>
            </thead>
            <tbody>
              {pagedPolicies.map((policy) => {
                const highlightItems = summarizePolicyHighlightItems(policy, lang);
                const visibleHighlights = highlightItems.slice(0, 3);
                const extraCount = Math.max(0, highlightItems.length - visibleHighlights.length);
                const boundCount = policy.boundKeyCount;
                const isMutating = mutatingId === policy.id;
                const isActive = policy.state === 'active';
                return (
                  <tr
                    key={policy.id}
                    data-testid={`policy-row-${policy.id}`}
                    className={!isActive ? styles.rowDisabled : undefined}
                    tabIndex={0}
                    onClick={() => onInspect(policy, 'overview')}
                    onKeyDown={(e) => {
                      if (e.target !== e.currentTarget) return;
                      if (e.key === 'Enter' || e.key === ' ') {
                        e.preventDefault();
                        onInspect(policy, 'overview');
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
                            onInspect(policy, 'overview');
                          }}
                          title={policy.name}
                        >
                          {policy.name}
                        </button>
                        <span className={styles.metaSub}>
                          {highlightItems.length > 0
                            ? governanceText(lang, 'rulesCountLabel', {
                                count: highlightItems.length,
                              })
                            : governanceText(lang, 'noRestrictionsConfigured')}
                        </span>
                      </div>
                    </td>

                    <td className={styles.colCenter}>
                      <DrawerStatusPill tone={isActive ? 'success' : 'neutral'} dot>
                        {governanceText(lang, isActive ? 'stateActive' : 'stateDisabled')}
                      </DrawerStatusPill>
                    </td>

                    <td>
                      {visibleHighlights.length > 0 ? (
                        <div className={styles.summaryList}>
                          {visibleHighlights.map((item, idx) => (
                            <span
                              key={idx}
                              className={[styles.summaryChip, chipToneClass(item.tone)].join(' ')}
                            >
                              {item.text}
                            </span>
                          ))}
                          {extraCount > 0 ? (
                            <span className={[styles.summaryChip, styles.summaryChipNeutral].join(' ')}>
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
                      <button
                        type="button"
                        className={styles.countLink}
                        onClick={(e) => {
                          e.stopPropagation();
                          e.currentTarget.blur();
                          onInspect(policy, 'bindings');
                        }}
                        data-testid={`policy-bindings-link-${policy.id}`}
                      >
                        <IconKey size={13} />
                        {governanceText(lang, 'boundKeysCount', { count: boundCount })}
                      </button>
                    </td>

                    <td>
                      <div className={styles.timeCell}>
                        <div className={styles.timeRow}>
                          <span className={styles.timePrefix}>
                            {governanceText(lang, 'timeUpdatedShort')}
                          </span>
                          <span className={styles.timeValue}>
                            {formatCompactTimestamp(policy.updatedAtMs)}
                          </span>
                        </div>
                        <div className={styles.timeRow}>
                          <span className={styles.timePrefix}>
                            {governanceText(lang, 'timeCreatedShort')}
                          </span>
                          <span className={styles.timeValue}>
                            {formatCompactTimestamp(policy.createdAtMs)}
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
                                onClick={() => onEdit(policy)}
                                data-testid={`policy-edit-${policy.id}`}
                              >
                                <IconPencil size={13} />
                              </button>
                              <button
                                type="button"
                                className={styles.quickIconBtn}
                                title={governanceText(lang, isActive ? 'disable' : 'enable')}
                                aria-label={governanceText(lang, isActive ? 'disable' : 'enable')}
                                disabled={isMutating}
                                onClick={() => onToggleState(policy)}
                                data-testid={`policy-toggle-${policy.id}`}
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
                          onClick={() => onInspect(policy, 'overview')}
                          data-testid={`policy-view-${policy.id}`}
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
        <div className={styles.entityCardGrid} data-testid="policies-cards">
          {pagedPolicies.map((policy) => {
            const enforcementBadge = summarizePolicyEnforcementMode(policy, lang);
            const ruleRows = summarizePolicyCardRows(policy, lang, enforcementBadge.label);
            const visibleRows = ruleRows.slice(0, 4);
            const extraCount = Math.max(0, ruleRows.length - visibleRows.length);
            const boundCount = policy.boundKeyCount;
            const isMutating = mutatingId === policy.id;
            const isActive = policy.state === 'active';
            const modeBadgeClass =
              !isActive || enforcementBadge.tone === 'neutral' || enforcementBadge.tone === 'info'
                ? styles.entityCardMetaBadge
                : enforcementBadge.tone === 'danger'
                  ? styles.entityCardMetaBadgeDanger
                  : styles.entityCardMetaBadgePrimary;
            return (
              <article
                key={policy.id}
                className={[styles.entityCard, !isActive ? styles.entityCardDisabled : '']
                  .filter(Boolean)
                  .join(' ')}
                data-testid={`policy-row-${policy.id}`}
                tabIndex={0}
                onClick={() => onInspect(policy, 'overview')}
                onKeyDown={(e) => {
                  if (e.target !== e.currentTarget) return;
                  if (e.key === 'Enter' || e.key === ' ') {
                    e.preventDefault();
                    onInspect(policy, 'overview');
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
                        onInspect(policy, 'overview');
                      }}
                      title={policy.name}
                    >
                      {policy.name}
                    </button>
                    <span className={styles.entityCardSubtitle}>
                      {governanceText(lang, 'timeUpdatedShort')}{' '}
                      {formatCompactTimestamp(policy.updatedAtMs)}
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
                  <span className={[styles.entityCardMetaBadge, modeBadgeClass].join(' ')}>
                    {enforcementBadge.label}
                  </span>
                  <button
                    type="button"
                    className={[styles.entityCardMetaBadge, styles.entityCardMetaBtn].join(' ')}
                    onClick={(e) => {
                      e.stopPropagation();
                      e.currentTarget.blur();
                      onInspect(policy, 'bindings');
                    }}
                    data-testid={`policy-bindings-link-${policy.id}`}
                  >
                    {governanceText(lang, 'boundKeysCount', { count: boundCount })}
                  </button>
                  <span className={styles.entityCardMetaBadge}>
                    {governanceText(lang, 'rulesCountLabel', { count: ruleRows.length })}
                  </span>
                </div>

                <div className={styles.entityCardRulesSurface}>
                  <div className={styles.entityCardSectionHeader}>
                    <span className={styles.entityCardSectionTitle}>
                      {governanceText(lang, 'cardRulesHeading')}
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
                    <div className={styles.entityCardRuleEmpty}>
                      {governanceText(lang, 'noRestrictionsConfigured')}
                    </div>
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
                        onClick={() => onToggleState(policy)}
                        data-testid={`policy-toggle-${policy.id}`}
                      >
                        {isActive ? <IconBan size={13} /> : <IconCheck size={13} />}
                      </button>
                    ) : null}
                    <button
                      type="button"
                      className={styles.entityCardSoftBtn}
                      title={governanceText(lang, 'drawerBindingsTab')}
                      aria-label={governanceText(lang, 'drawerBindingsTab')}
                      onClick={() => onInspect(policy, 'bindings')}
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
                        onClick={() => onEdit(policy)}
                        data-testid={`policy-edit-${policy.id}`}
                      >
                        <IconPencil size={13} />
                      </button>
                    ) : null}
                    <button
                      type="button"
                      className={styles.entityCardDetailBtn}
                      onClick={() => onInspect(policy, 'overview')}
                      data-testid={`policy-view-${policy.id}`}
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
