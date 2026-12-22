import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from 'react';
import { PageControlBar } from '@/components/common/PageControlBar';
import { DrawerNotice } from '@/components/common/WorkspaceDrawer';
import { WorkspaceListPanel } from '@/components/common/WorkspaceListPanel';
import { Button } from '@/components/ui/Button';
import { DropdownMenu, type DropdownMenuItem } from '@/components/ui/DropdownMenu';
import { EmptyState } from '@/components/ui/EmptyState';
import { Input } from '@/components/ui/Input';
import { LoadingSpinner } from '@/components/ui/LoadingSpinner';
import { Modal } from '@/components/ui/Modal';
import { SegmentedTabs, type SegmentedTabItem } from '@/components/ui/SegmentedTabs';
import { Select, type SelectOption } from '@/components/ui/Select';
import {
  IconBan,
  IconCheck,
  IconCopy,
  IconEye,
  IconMoreVertical,
  IconPencil,
  IconPlus,
  IconRefreshCw,
  IconSearch,
  IconTrash2,
  IconTriangleAlert,
  IconX,
} from '@/components/ui/icons';
import { useNotificationStore } from '@/stores/useNotificationStore';
import { governanceText as g } from '../../i18n/governanceWorkspace';
import { formatGovernanceError, type GovernanceApi, type PolicyView } from '../governanceApi';
import { PublicApiError } from '../publicApi';
import { PolicyDetailDrawer, type PolicyDetailTab } from './PolicyDetailDrawer';
import { PolicyEditorDrawer, type PolicyEditorMode } from './PolicyEditorDrawer';
import { GovernanceStatePill } from './components/GovernanceStatusPrimitives';
import { formatPolicyHeadlineSummary, formatPolicyTags } from './governanceIntent';
import type { PolicyPresetId } from './governancePresets';
import styles from './governance.module.scss';

export interface GovernancePoliciesPanelProps {
  api: GovernanceApi;
  lang: string;
  readOnly: boolean;
  onNavigateToKey?: (apiKeyId: string) => void;
  onStatusRefreshNeeded?: () => void;
  refreshTrigger?: number;
  initialPolicyId?: string | null;
  onInitialPolicyConsumed?: () => void;
  workspaceBarLeading?: ReactNode;
  workspaceBarActions?: ReactNode;
  hideRefreshButton?: boolean;
}

type StateFilter = 'all' | 'active' | 'disabled';
type BindingFilter = 'all' | 'bound' | 'unbound';
type ViewMode = 'table' | 'grid';

const PAGE_SIZE_OPTIONS = [10, 20, 50] as const;

interface EditorState {
  mode: PolicyEditorMode;
  policy: PolicyView | null;
  presetId: PolicyPresetId;
}

interface DeleteModalState {
  policy: PolicyView;
  blocked: boolean;
  historical: boolean;
}

export function GovernancePoliciesPanel({
  api,
  lang,
  readOnly,
  onNavigateToKey,
  onStatusRefreshNeeded,
  refreshTrigger = 0,
  initialPolicyId,
  onInitialPolicyConsumed,
  workspaceBarLeading,
  workspaceBarActions,
  hideRefreshButton = false,
}: GovernancePoliciesPanelProps) {
  const [policies, setPolicies] = useState<PolicyView[] | null>(null);
  const [loading, setLoading] = useState(false);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [actionError, setActionError] = useState<string | null>(null);
  const [conflictReload, setConflictReload] = useState(false);

  const [search, setSearch] = useState('');
  const [stateFilter, setStateFilter] = useState<StateFilter>('all');
  const [bindingFilter, setBindingFilter] = useState<BindingFilter>('all');
  const [viewMode, setViewMode] = useState<ViewMode>('table');
  const [currentPage, setCurrentPage] = useState(1);
  const [pageSize, setPageSize] = useState<number>(20);

  const [detailOpen, setDetailOpen] = useState(false);
  const [detailPolicy, setDetailPolicy] = useState<PolicyView | null>(null);
  const [detailTab, setDetailTab] = useState<PolicyDetailTab>('overview');

  const [editorOpen, setEditorOpen] = useState(false);
  const [editorState, setEditorState] = useState<EditorState>({
    mode: 'create',
    policy: null,
    presetId: 'blank',
  });

  const [disableTarget, setDisableTarget] = useState<PolicyView | null>(null);
  const [disableBusy, setDisableBusy] = useState(false);
  const [disableError, setDisableError] = useState<string | null>(null);
  const [deleteTarget, setDeleteTarget] = useState<DeleteModalState | null>(null);
  const [deleteBusy, setDeleteBusy] = useState(false);
  const [deleteError, setDeleteError] = useState<string | null>(null);
  const [stateBusyId, setStateBusyId] = useState<string | null>(null);

  const loadTokenRef = useRef(0);
  const mountedRef = useRef(true);
  const consumedInitialRef = useRef<string | null>(null);
  const langRef = useRef(lang);
  langRef.current = lang;
  const detailPolicyRef = useRef<PolicyView | null>(null);
  detailPolicyRef.current = detailPolicy;

  const load = useCallback(async () => {
    const token = loadTokenRef.current + 1;
    loadTokenRef.current = token;
    setLoading(true);
    setLoadError(null);
    try {
      const list = await api.listPolicies();
      if (loadTokenRef.current !== token) return;
      setPolicies(list);
      const currentDetail = detailPolicyRef.current;
      if (currentDetail) {
        const fresh = list.find((item) => item.id === currentDetail.id);
        if (fresh) {
          setDetailPolicy(fresh);
        } else {
          setDetailPolicy(null);
          setDetailOpen(false);
        }
      }
    } catch (err) {
      if (loadTokenRef.current !== token) return;
      setLoadError(formatGovernanceError(err, langRef.current));
    } finally {
      if (loadTokenRef.current === token) setLoading(false);
    }
  }, [api]);

  useEffect(() => {
    mountedRef.current = true;
    void load();
    return () => {
      mountedRef.current = false;
      loadTokenRef.current += 1;
    };
  }, [load]);

  const loadRef = useRef(load);
  loadRef.current = load;
  const lastRefreshRef = useRef(refreshTrigger);
  useEffect(() => {
    if (refreshTrigger === lastRefreshRef.current) return;
    lastRefreshRef.current = refreshTrigger;
    if (refreshTrigger > 0) void loadRef.current();
  }, [refreshTrigger]);

  useEffect(() => {
    if (!initialPolicyId) {
      consumedInitialRef.current = null;
      return;
    }
    if (consumedInitialRef.current === initialPolicyId || policies === null) return;
    consumedInitialRef.current = initialPolicyId;

    const matched = policies.find((item) => item.id === initialPolicyId);
    if (matched) {
      setDetailPolicy(matched);
      setDetailTab('overview');
      setDetailOpen(true);
      onInitialPolicyConsumed?.();
      return;
    }

    let cancelled = false;
    let settled = false;
    void api
      .getPolicy(initialPolicyId)
      .then((fetched) => {
        settled = true;
        if (cancelled) return;
        setDetailPolicy(fetched);
        setDetailTab('overview');
        setDetailOpen(true);
        onInitialPolicyConsumed?.();
      })
      .catch((err: unknown) => {
        settled = true;
        if (cancelled) return;
        setActionError(formatGovernanceError(err, langRef.current));
        onInitialPolicyConsumed?.();
      });

    return () => {
      cancelled = true;
      if (!settled && consumedInitialRef.current === initialPolicyId) {
        consumedInitialRef.current = null;
      }
    };
  }, [api, initialPolicyId, onInitialPolicyConsumed, policies]);

  const hasActiveFilter = Boolean(
    search.trim() || stateFilter !== 'all' || bindingFilter !== 'all'
  );

  const clearFilters = () => {
    setSearch('');
    setStateFilter('all');
    setBindingFilter('all');
    setCurrentPage(1);
  };

  const filtered = useMemo(() => {
    if (!policies) return [];
    const needle = search.trim().toLowerCase();
    return policies.filter((policy) => {
      if (needle && !policy.name.toLowerCase().includes(needle)) return false;
      if (stateFilter !== 'all' && policy.state !== stateFilter) return false;
      if (bindingFilter === 'bound' && policy.boundKeyCount <= 0) return false;
      if (bindingFilter === 'unbound' && policy.boundKeyCount > 0) return false;
      return true;
    });
  }, [policies, search, stateFilter, bindingFilter]);

  useEffect(() => {
    setCurrentPage(1);
  }, [search, stateFilter, bindingFilter, pageSize]);

  const totalPages = Math.max(1, Math.ceil(filtered.length / pageSize));
  const safePage = Math.min(currentPage, totalPages);

  useEffect(() => {
    if (currentPage !== safePage) {
      setCurrentPage(safePage);
    }
  }, [currentPage, safePage]);

  const pagedPolicies = useMemo(() => {
    const startIndex = (safePage - 1) * pageSize;
    return filtered.slice(startIndex, startIndex + pageSize);
  }, [filtered, safePage, pageSize]);

  const rangeStart = filtered.length === 0 ? 0 : (safePage - 1) * pageSize + 1;
  const rangeEnd = Math.min(filtered.length, safePage * pageSize);

  const countText = useMemo(() => {
    if (!policies) return '';
    const raw = hasActiveFilter ? `${filtered.length} / ${policies.length}` : String(policies.length);
    return `${g(lang, 'total')} ${raw}`;
  }, [policies, filtered.length, hasActiveFilter, lang]);

  const openDetail = (policy: PolicyView, tab: PolicyDetailTab = 'overview') => {
    setDetailPolicy(policy);
    setDetailTab(tab);
    setDetailOpen(true);
  };

  const openCreate = (presetId: PolicyPresetId = 'blank') => {
    setActionError(null);
    setConflictReload(false);
    setEditorState({ mode: 'create', policy: null, presetId });
    setEditorOpen(true);
  };

  const openEdit = (policy: PolicyView) => {
    setActionError(null);
    setConflictReload(false);
    setDetailOpen(false);
    setEditorState({ mode: 'edit', policy, presetId: 'blank' });
    setEditorOpen(true);
  };

  const openClone = (policy: PolicyView) => {
    setActionError(null);
    setConflictReload(false);
    setDetailOpen(false);
    setEditorState({ mode: 'clone', policy, presetId: 'blank' });
    setEditorOpen(true);
  };

  const requestDelete = (policy: PolicyView) => {
    setDeleteError(null);
    setDeleteTarget({ policy, blocked: policy.boundKeyCount > 0, historical: false });
  };

  const handleSaved = (saved: PolicyView) => {
    const mode = editorState.mode;
    setEditorOpen(false);
    setConflictReload(false);
    setDetailPolicy((prev) => (prev && prev.id === saved.id ? saved : prev));
    void load();
    onStatusRefreshNeeded?.();
    useNotificationStore
      .getState()
      .showNotification(
        g(
          lang,
          mode === 'create'
            ? 'policyCreated'
            : mode === 'clone'
              ? 'policyCloneSuccess'
              : 'policyUpdated'
        ),
        'success'
      );
  };

  const applyPolicyState = async (
    policy: PolicyView,
    nextState: 'active' | 'disabled',
    options?: { surfaceError?: boolean }
  ): Promise<{ ok: true } | { ok: false; error: string }> => {
    if (readOnly || stateBusyId === policy.id) {
      return { ok: false, error: '' };
    }
    const surfaceError = options?.surfaceError ?? true;
    setStateBusyId(policy.id);
    if (surfaceError) setActionError(null);
    setConflictReload(false);
    try {
      const updated = await api.setPolicyState(policy.id, {
        expectedRevision: policy.revision,
        state: nextState,
      });
      if (!mountedRef.current) return { ok: true };
      setPolicies((prev) =>
        prev ? prev.map((item) => (item.id === updated.id ? updated : item)) : prev
      );
      setDetailPolicy((prev) => (prev && prev.id === updated.id ? updated : prev));
      onStatusRefreshNeeded?.();
      useNotificationStore
        .getState()
        .showNotification(
          g(langRef.current, nextState === 'active' ? 'policyEnabled' : 'policyDisabled'),
          'success'
        );
      return { ok: true };
    } catch (err) {
      if (err instanceof PublicApiError && err.code === 'governance_revision_conflict') {
        const message = g(langRef.current, 'errorRevisionConflict');
        if (mountedRef.current) {
          setConflictReload(true);
          void load();
        }
        return { ok: false, error: message };
      }
      const message = formatGovernanceError(err, langRef.current);
      if (mountedRef.current && surfaceError) {
        setActionError(message);
      }
      return { ok: false, error: message };
    } finally {
      if (mountedRef.current) {
        setStateBusyId((prev) => (prev === policy.id ? null : prev));
      }
    }
  };

  const handleToggleState = (policy: PolicyView) => {
    if (readOnly) return;
    if (policy.state === 'active' && policy.boundKeyCount > 0) {
      setDisableError(null);
      setDisableTarget(policy);
      return;
    }
    void applyPolicyState(policy, policy.state === 'active' ? 'disabled' : 'active');
  };

  const confirmDisable = async () => {
    if (!disableTarget || disableBusy || readOnly) return;
    const target = disableTarget;
    setDisableBusy(true);
    setDisableError(null);
    try {
      const result = await applyPolicyState(target, 'disabled', { surfaceError: false });
      if (!mountedRef.current) return;
      if (result.ok) {
        setDisableTarget(null);
      } else if (result.error) {
        setDisableError(result.error);
      }
    } finally {
      if (mountedRef.current) setDisableBusy(false);
    }
  };

  const confirmDelete = async () => {
    if (!deleteTarget || deleteBusy || readOnly || deleteTarget.blocked) return;
    const target = deleteTarget.policy;
    setDeleteBusy(true);
    setDeleteError(null);
    try {
      await api.deletePolicy(target.id, target.revision);
      if (!mountedRef.current) return;
      const removedId = target.id;
      const wasDetailOpenForRemoved = detailPolicy?.id === removedId;
      setDeleteTarget(null);
      if (wasDetailOpenForRemoved) {
        setDetailOpen(false);
        setDetailPolicy(null);
      }
      setPolicies((prev) => (prev ? prev.filter((item) => item.id !== removedId) : prev));
      onStatusRefreshNeeded?.();
      useNotificationStore.getState().showNotification(g(langRef.current, 'policyDeleted'), 'success');
    } catch (err) {
      if (!mountedRef.current) return;
      if (err instanceof PublicApiError && err.code === 'governance_policy_in_use') {
        try {
          const fresh = await api.getPolicy(target.id);
          if (!mountedRef.current) return;
          setPolicies((prev) =>
            prev ? prev.map((item) => (item.id === fresh.id ? fresh : item)) : prev
          );
          setDetailPolicy((prev) => (prev && prev.id === fresh.id ? fresh : prev));
          setDeleteTarget((prev) =>
            prev && prev.policy.id === target.id
              ? { policy: fresh, blocked: true, historical: fresh.boundKeyCount === 0 }
              : prev
          );
        } catch {
          if (!mountedRef.current) return;
          setDeleteTarget((prev) =>
            prev && prev.policy.id === target.id
              ? {
                  policy: prev.policy,
                  blocked: true,
                  historical: prev.policy.boundKeyCount === 0,
                }
              : prev
          );
        }
        void load();
      } else if (err instanceof PublicApiError && err.code === 'governance_revision_conflict') {
        setDeleteTarget(null);
        setConflictReload(true);
        void load();
      } else {
        setDeleteError(formatGovernanceError(err, langRef.current));
      }
    } finally {
      if (mountedRef.current) setDeleteBusy(false);
    }
  };

  const buildRowMenuItems = (policy: PolicyView): DropdownMenuItem[] => [
    {
      key: 'view',
      label: g(lang, 'view'),
      icon: <IconEye size={14} />,
      onClick: () => openDetail(policy),
    },
    {
      key: 'edit',
      label: g(lang, 'edit'),
      icon: <IconPencil size={14} />,
      disabled: readOnly,
      onClick: () => openEdit(policy),
    },
    {
      key: 'clone',
      label: g(lang, 'copy'),
      icon: <IconCopy size={14} />,
      disabled: readOnly,
      onClick: () => openClone(policy),
    },
    {
      key: 'toggle',
      label: g(lang, policy.state === 'active' ? 'policyStateDeactivate' : 'policyStateActivate'),
      icon: policy.state === 'active' ? <IconBan size={14} /> : <IconCheck size={14} />,
      disabled: readOnly || stateBusyId === policy.id,
      onClick: () => handleToggleState(policy),
    },
    {
      key: 'divider',
      type: 'divider',
    },
    {
      key: 'delete',
      label: g(lang, 'delete'),
      icon: <IconTrash2 size={14} />,
      tone: 'danger',
      disabled: readOnly || policy.boundKeyCount > 0,
      onClick: () => requestDelete(policy),
    },
  ];

  const stateFilterItems: ReadonlyArray<SegmentedTabItem<StateFilter>> = [
    { id: 'all', label: g(lang, 'filterAll'), testId: 'policy-state-filter-all' },
    { id: 'active', label: g(lang, 'active'), testId: 'policy-state-filter-active' },
    { id: 'disabled', label: g(lang, 'disabled'), testId: 'policy-state-filter-disabled' },
  ];

  const bindingOptions: ReadonlyArray<SelectOption> = [
    { value: 'all', label: g(lang, 'filterAll') },
    { value: 'bound', label: g(lang, 'uxBindingFilterBound') },
    { value: 'unbound', label: g(lang, 'uxBindingFilterUnbound') },
  ];

  const defaultRefreshButton =
    !workspaceBarActions && !hideRefreshButton ? (
      <Button
        type="button"
        variant="secondary"
        size="sm"
        loading={loading}
        data-testid="policy-refresh"
        onClick={() => void load()}
      >
        <IconRefreshCw size={15} />
        <span>{g(lang, 'refresh')}</span>
      </Button>
    ) : null;

  const createPolicyButton = (
    <Button
      type="button"
      variant="primary"
      size="sm"
      disabled={readOnly}
      data-testid="policy-create-btn"
      onClick={() => openCreate('blank')}
    >
      <IconPlus size={15} />
      <span>{g(lang, 'uxCreatePolicyCta')}</span>
    </Button>
  );

  const filterControlsDisabled = policies !== null && policies.length === 0 && !hasActiveFilter;
  const showToolbar = policies !== null;

  const toolbar = showToolbar ? (
    <div className={styles.toolbarRow}>
      <SegmentedTabs<StateFilter>
        variant="joined"
        size="sm"
        roleMode="group"
        responsiveFullWidth={false}
        idBase="policy-state-filter"
        ariaLabel={g(lang, 'state')}
        items={stateFilterItems}
        activeTab={stateFilter}
        disabled={filterControlsDisabled}
        onChange={setStateFilter}
      />
      <div className={styles.toolbarSearch}>
        <Input
          type="search"
          value={search}
          placeholder={g(lang, 'search')}
          aria-label={g(lang, 'search')}
          data-testid="policy-search-input"
          disabled={filterControlsDisabled}
          onChange={(event) => setSearch(event.target.value)}
          rightElement={
            search && !filterControlsDisabled ? (
              <button
                type="button"
                className={styles.accessChipRemove}
                aria-label={g(lang, 'uxClearSearch')}
                data-testid="policy-search-clear"
                onClick={() => setSearch('')}
              >
                <IconX size={14} />
              </button>
            ) : (
              <IconSearch size={14} />
            )
          }
        />
      </div>
      <div className={styles.toolbarSelect}>
        <Select
          size="sm"
          fullWidth={false}
          value={bindingFilter}
          options={bindingOptions}
          disabled={filterControlsDisabled}
          ariaLabel={g(lang, 'uxBindingFilterLabel')}
          onChange={(value) => setBindingFilter(value as BindingFilter)}
        />
      </div>
      {hasActiveFilter ? (
        <Button
          type="button"
          variant="ghost"
          size="sm"
          data-testid="policy-clear-filters"
          onClick={clearFilters}
        >
          {g(lang, 'uxClearFilters')}
        </Button>
      ) : null}
    </div>
  ) : undefined;

  const emptyFallback =
    policies !== null && policies.length > 0 ? (
      <EmptyState
        variant="canvas"
        title={g(lang, 'uxNoMatchingPolicies')}
        action={
          <Button
            type="button"
            variant="secondary"
            size="sm"
            data-testid="policy-empty-clear-filters"
            onClick={clearFilters}
          >
            {g(lang, 'uxClearFilters')}
          </Button>
        }
      />
    ) : (
      <EmptyState
        variant="canvas"
        title={g(lang, 'emptyPolicies')}
        description={g(lang, 'emptyPoliciesHelp')}
        action={
          <div className={styles.emptyActions}>
            <Button
              type="button"
              variant="primary"
              size="sm"
              disabled={readOnly}
              data-testid="policy-empty-template-btn"
              onClick={() => openCreate('trial')}
            >
              {g(lang, 'uxStartFromTemplate')}
            </Button>
            <Button
              type="button"
              variant="secondary"
              size="sm"
              disabled={readOnly}
              data-testid="policy-empty-blank-btn"
              onClick={() => openCreate('blank')}
            >
              {g(lang, 'uxCreateBlankPolicy')}
            </Button>
          </div>
        }
      />
    );

  return (
    <div className={styles.workspace} data-testid="governance-policies-panel">
      <PageControlBar
        testId="governance-control-bar"
        leading={workspaceBarLeading}
        actions={
          <>
            {workspaceBarActions ?? defaultRefreshButton}
            {createPolicyButton}
          </>
        }
        toolbar={toolbar}
      />

      {conflictReload ? (
        <DrawerNotice
          tone="danger"
          icon={<IconTriangleAlert size={16} />}
          testId="policy-conflict-notice"
          action={
            <div className={styles.inlineActions}>
              <Button
                type="button"
                variant="secondary"
                size="sm"
                data-testid="policy-conflict-reload"
                onClick={() => {
                  setConflictReload(false);
                  void load();
                }}
              >
                {g(lang, 'refresh')}
              </Button>
              <Button
                type="button"
                variant="ghost"
                size="sm"
                onClick={() => setConflictReload(false)}
              >
                {g(lang, 'close')}
              </Button>
            </div>
          }
        >
          {g(lang, 'errorRevisionConflict')}
        </DrawerNotice>
      ) : null}

      {actionError ? (
        <DrawerNotice
          tone="danger"
          icon={<IconTriangleAlert size={16} />}
          testId="policy-action-error"
          action={
            <Button
              type="button"
              variant="ghost"
              size="sm"
              onClick={() => setActionError(null)}
            >
              {g(lang, 'close')}
            </Button>
          }
        >
          {actionError}
        </DrawerNotice>
      ) : null}

      {loadError ? (
        <DrawerNotice
          tone="danger"
          icon={<IconTriangleAlert size={16} />}
          testId="policy-load-error"
          action={
            <Button type="button" variant="secondary" size="sm" onClick={() => void load()}>
              {g(lang, 'retry')}
            </Button>
          }
        >
          {loadError}
        </DrawerNotice>
      ) : null}

      <WorkspaceListPanel<ViewMode>
        testId="policy-list-panel"
        summary={
          countText ? <span data-testid="policy-toolbar-count">{countText}</span> : undefined
        }
        bodyPadding={
          filtered.length > 0 && viewMode === 'grid' && !(loading && policies === null)
            ? 'gutter'
            : 'none'
        }
        viewMode={{
          value: viewMode,
          onChange: setViewMode,
          tableLabel: g(lang, 'poolViewTable'),
          cardsLabel: g(lang, 'poolViewCards'),
          tableId: 'table',
          cardsId: 'grid',
          ariaLabel: g(lang, 'uxViewModeLabel'),
          idBase: 'policy-view-mode',
          tableTestId: 'policy-view-table',
          cardsTestId: 'policy-view-cards',
        }}
        loading={loading && (policies === null || policies.length === 0)}
        loadingFallback={
          <div className={styles.loadingState} data-testid="policy-loading">
            <LoadingSpinner size={20} />
            <span>{g(lang, 'loading')}</span>
          </div>
        }
        empty={policies !== null && filtered.length === 0}
        emptyFallback={emptyFallback}
        pagination={{
          currentPage: filtered.length > 0 ? safePage : 1,
          totalPages: filtered.length > 0 ? totalPages : 1,
          disabled: filtered.length === 0,
          infoText:
            filtered.length > 0
              ? g(lang, 'uxPaginationInfo', {
                  start: rangeStart,
                  end: rangeEnd,
                  total: filtered.length,
                  page: safePage,
                  pages: totalPages,
                })
              : g(lang, 'uxPaginationInfo', {
                  start: 0,
                  end: 0,
                  total: 0,
                  page: 1,
                  pages: 1,
                }),
          prevLabel: g(lang, 'uxPaginationPrev'),
          nextLabel: g(lang, 'uxPaginationNext'),
          pageSize,
          pageSizeOptions: PAGE_SIZE_OPTIONS,
          pageSizeLabel: g(lang, 'uxPaginationPageSize'),
          pageSizeAriaLabel: g(lang, 'uxPaginationPageSize'),
          formatPageSizeOption: (size) => g(lang, 'uxPaginationPageSizeOption', { count: size }),
          onPageChange: setCurrentPage,
          onPageSizeChange: (next) => {
            setPageSize(next);
            setCurrentPage(1);
          },
          jumpPrefixLabel: g(lang, 'uxPaginationJumpPrefix'),
          jumpSuffixLabel: g(lang, 'uxPaginationJumpSuffix'),
          jumpInputAriaLabel: g(lang, 'uxPaginationJumpAria'),
          testIds: {
            root: 'policy-pagination',
            info: 'policy-pagination-info',
            prev: 'policy-pagination-prev',
            next: 'policy-pagination-next',
            jumpInput: 'policy-pagination-jump',
          },
        }}
      >
        {viewMode === 'table' ? (
          <div className={styles.tableFlush} data-testid="policy-table-view">
            <table className={styles.table}>
              <thead>
                <tr>
                  <th>{g(lang, 'name')}</th>
                  <th>{g(lang, 'uxSummaryColumn')}</th>
                  <th>{g(lang, 'state')}</th>
                  <th className={styles.numeric} style={{ textAlign: 'right' }}>
                    {g(lang, 'boundKeys')}
                  </th>
                  <th style={{ textAlign: 'right' }}>{g(lang, 'actions')}</th>
                </tr>
              </thead>
              <tbody>
                {pagedPolicies.map((policy) => (
                  <tr
                    key={policy.id}
                    className={styles.rowInteractive}
                    data-testid={`policy-row-${policy.id}`}
                    onClick={() => openDetail(policy)}
                  >
                    <td className={styles.nameCell}>
                      <button
                        type="button"
                        className={styles.linkButton}
                        data-testid={`policy-open-${policy.id}`}
                        onClick={(event) => {
                          event.stopPropagation();
                          openDetail(policy);
                        }}
                      >
                        {policy.name}
                      </button>
                    </td>
                    <td className={styles.summaryCell}>
                      {formatPolicyHeadlineSummary(policy, lang)}
                    </td>
                    <td>
                      <GovernanceStatePill
                        state={policy.state}
                        lang={lang}
                        testId={`policy-state-${policy.id}`}
                      />
                    </td>
                    <td
                      className={styles.numeric}
                      style={{ textAlign: 'right' }}
                      data-testid={`policy-bound-count-${policy.id}`}
                    >
                      {policy.boundKeyCount}
                    </td>
                    <td
                      style={{ textAlign: 'right' }}
                      onClick={(event) => event.stopPropagation()}
                    >
                      <div className={styles.rowActions}>
                        <Button
                          type="button"
                          variant="ghost"
                          size="xs"
                          iconOnly
                          disabled={readOnly}
                          aria-label={g(lang, 'edit')}
                          title={g(lang, 'edit')}
                          data-testid={`policy-edit-${policy.id}`}
                          onClick={() => openEdit(policy)}
                        >
                          <IconPencil size={14} />
                        </Button>
                        <DropdownMenu
                          ariaLabel={g(lang, 'uxMoreActions')}
                          triggerIcon={<IconMoreVertical size={15} />}
                          items={buildRowMenuItems(policy)}
                        />
                      </div>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        ) : (
          <div className={styles.cardGrid} data-testid="policy-card-view">
            {pagedPolicies.map((policy) => {
              const { tags, overflow } = formatPolicyTags(policy, lang);
              return (
                <article
                  key={policy.id}
                  className={`${styles.resourceCard} ${styles.rowInteractive}`}
                  data-testid={`policy-card-${policy.id}`}
                  onClick={() => openDetail(policy)}
                >
                  <div className={styles.resourceCardHeader}>
                    <button
                      type="button"
                      className={`${styles.linkButton} ${styles.resourceCardTitle}`}
                      data-testid={`policy-open-${policy.id}`}
                      onClick={(event) => {
                        event.stopPropagation();
                        openDetail(policy);
                      }}
                    >
                      {policy.name}
                    </button>
                    <GovernanceStatePill
                      state={policy.state}
                      lang={lang}
                      testId={`policy-state-${policy.id}`}
                    />
                  </div>

                  {tags.length > 0 ? (
                    <div className={styles.tagRow}>
                      {tags.map((tag) => (
                        <span key={tag} className={styles.tagChip}>
                          {tag}
                        </span>
                      ))}
                      {overflow > 0 ? (
                        <span className={styles.tagOverflow}>
                          {g(lang, 'uxOverflowMore', { count: overflow })}
                        </span>
                      ) : null}
                    </div>
                  ) : (
                    <span className={styles.fieldHint}>{g(lang, 'uxNoRulesSummary')}</span>
                  )}

                  <div className={styles.resourceCardFooter}>
                    <span
                      className={styles.resourceCardMeta}
                      data-testid={`policy-bound-count-${policy.id}`}
                    >
                      {g(lang, 'boundKeys')}: {policy.boundKeyCount}
                    </span>
                    <div
                      className={styles.rowActions}
                      onClick={(event) => event.stopPropagation()}
                    >
                      <Button
                        type="button"
                        variant="ghost"
                        size="xs"
                        iconOnly
                        disabled={readOnly}
                        aria-label={g(lang, 'edit')}
                        title={g(lang, 'edit')}
                        data-testid={`policy-edit-${policy.id}`}
                        onClick={() => openEdit(policy)}
                      >
                        <IconPencil size={14} />
                      </Button>
                      <DropdownMenu
                        ariaLabel={g(lang, 'uxMoreActions')}
                        triggerIcon={<IconMoreVertical size={15} />}
                        items={buildRowMenuItems(policy)}
                      />
                    </div>
                  </div>
                </article>
              );
            })}
          </div>
        )}
      </WorkspaceListPanel>

      <PolicyDetailDrawer
        open={detailOpen}
        policy={detailPolicy}
        api={api}
        lang={lang}
        readOnly={readOnly}
        initialTab={detailTab}
        onClose={() => setDetailOpen(false)}
        onEdit={openEdit}
        onClone={openClone}
        onPolicyUpdated={(updated) => {
          setDetailPolicy(updated);
          setPolicies((prev) =>
            prev ? prev.map((item) => (item.id === updated.id ? updated : item)) : prev
          );
          onStatusRefreshNeeded?.();
        }}
        onPolicyDeleted={(deletedId) => {
          setDetailOpen(false);
          setDetailPolicy(null);
          setPolicies((prev) => (prev ? prev.filter((item) => item.id !== deletedId) : prev));
          onStatusRefreshNeeded?.();
        }}
        onNavigateToKey={onNavigateToKey}
        onStatusRefreshNeeded={onStatusRefreshNeeded}
        onConflictReload={() => {
          setConflictReload(true);
          void load();
        }}
      />

      <PolicyEditorDrawer
        open={editorOpen}
        mode={editorState.mode}
        initialPolicy={editorState.policy}
        initialPresetId={editorState.presetId}
        api={api}
        lang={lang}
        readOnly={readOnly}
        onClose={() => setEditorOpen(false)}
        onSaved={handleSaved}
        onConflictReload={() => {
          setConflictReload(true);
          void load();
        }}
        onConflictResolved={(fresh) => {
          setConflictReload(false);
          setPolicies((prev) =>
            prev ? prev.map((item) => (item.id === fresh.id ? fresh : item)) : prev
          );
          setDetailPolicy((prev) => (prev && prev.id === fresh.id ? fresh : prev));
          void load();
        }}
      />
      <Modal
        open={Boolean(disableTarget)}
        width={480}
        title={g(lang, 'policyDisableTitle')}
        onClose={
          disableBusy
            ? () => undefined
            : () => {
                setDisableTarget(null);
                setDisableError(null);
              }
        }
        closeDisabled={disableBusy}
        footer={
          <div className={styles.inlineActions}>
            <Button
              type="button"
              variant="ghost"
              size="sm"
              disabled={disableBusy}
              onClick={() => {
                setDisableTarget(null);
                setDisableError(null);
              }}
            >
              {g(lang, 'cancel')}
            </Button>
            <Button
              type="button"
              variant="danger"
              size="sm"
              loading={disableBusy}
              disabled={readOnly || disableBusy}
              data-testid="policy-disable-confirm"
              onClick={() => void confirmDisable()}
            >
              {g(lang, 'policyStateDeactivate')}
            </Button>
          </div>
        }
      >
        {disableTarget ? (
          <div className={styles.subViewStack} data-testid="policy-disable-modal">
            <p>{g(lang, 'policyDisableConfirm', { name: disableTarget.name })}</p>
            <DrawerNotice tone="warning" icon={<IconTriangleAlert size={16} />}>
              {g(lang, 'policyDisableBoundWarning', { count: disableTarget.boundKeyCount })}
            </DrawerNotice>
            {disableError ? (
              <DrawerNotice
                tone="danger"
                icon={<IconTriangleAlert size={16} />}
                testId="policy-disable-error"
              >
                {disableError}
              </DrawerNotice>
            ) : null}
          </div>
        ) : null}
      </Modal>

      <Modal
        open={Boolean(deleteTarget)}
        width={480}
        title={g(lang, 'policyDeleteTitle')}
        onClose={deleteBusy ? () => undefined : () => setDeleteTarget(null)}
        closeDisabled={deleteBusy}
        footer={
          deleteTarget?.blocked ? (
            <div className={styles.inlineActions}>
              <Button type="button" variant="ghost" size="sm" onClick={() => setDeleteTarget(null)}>
                {g(lang, 'cancel')}
              </Button>
              {!deleteTarget.historical && deleteTarget.policy.boundKeyCount > 0 ? (
                <Button
                  type="button"
                  variant="primary"
                  size="sm"
                  data-testid="policy-delete-guard-open-bindings"
                  onClick={() => {
                    const target = deleteTarget.policy;
                    setDeleteTarget(null);
                    openDetail(target, 'bindings');
                  }}
                >
                  {g(lang, 'uxOpenBoundKeys')}
                </Button>
              ) : null}
            </div>
          ) : (
            <div className={styles.inlineActions}>
              <Button
                type="button"
                variant="ghost"
                size="sm"
                disabled={deleteBusy}
                onClick={() => setDeleteTarget(null)}
              >
                {g(lang, 'cancel')}
              </Button>
              <Button
                type="button"
                variant="danger"
                size="sm"
                loading={deleteBusy}
                disabled={readOnly}
                data-testid="policy-delete-confirm"
                onClick={() => void confirmDelete()}
              >
                {g(lang, 'delete')}
              </Button>
            </div>
          )
        }
      >
        {deleteTarget ? (
          <div className={styles.subViewStack} data-testid="policy-delete-modal">
            {deleteTarget.blocked ? (
              !deleteTarget.historical && deleteTarget.policy.boundKeyCount > 0 ? (
                <DrawerNotice
                  tone="warning"
                  icon={<IconTriangleAlert size={16} />}
                  title={g(lang, 'policyDeleteGuardBound', {
                    count: deleteTarget.policy.boundKeyCount,
                  })}
                  testId="policy-delete-guard"
                >
                  {g(lang, 'policyDeleteHelp')}
                </DrawerNotice>
              ) : (
                <DrawerNotice
                  tone="warning"
                  icon={<IconTriangleAlert size={16} />}
                  testId="policy-delete-guard"
                >
                  {g(lang, 'uxPolicyInUseHistorical')}
                </DrawerNotice>
              )
            ) : (
              <>
                <p data-testid="policy-delete-confirm-text">
                  {g(lang, 'policyDeleteConfirmNamed', { name: deleteTarget.policy.name })}
                </p>
                <p className={styles.fieldHint}>{g(lang, 'uxDeleteAuditNote')}</p>
              </>
            )}
            {deleteError ? (
              <DrawerNotice
                tone="danger"
                icon={<IconTriangleAlert size={16} />}
                testId="policy-delete-error"
              >
                {deleteError}
              </DrawerNotice>
            ) : null}
          </div>
        ) : null}
      </Modal>
    </div>
  );
}
