import { useCallback, useEffect, useId, useMemo, useRef, useState, type FormEvent, type ReactNode } from 'react';
import { PageControlBar } from '@/components/common/PageControlBar';
import {
  DRAWER_WIDTH,
  DrawerActionFooter,
  DrawerBodyShell,
  DrawerDangerButton,
  DrawerDefinitionList,
  DrawerDlRow,
  DrawerEmptyBox,
  DrawerIdentityHeader,
  DrawerNotice,
  DrawerSectionCard,
  DrawerSubViewHeader,
  DrawerTabBar,
  DrawerTabPanel,
  DrawerViewport,
  useDrawerSubViewEscape,
  type DrawerTabItem,
} from '@/components/common/WorkspaceDrawer';
import { WorkspaceListPanel } from '@/components/common/WorkspaceListPanel';
import { Button } from '@/components/ui/Button';
import { Drawer } from '@/components/ui/Drawer';
import { DropdownMenu, type DropdownMenuItem } from '@/components/ui/DropdownMenu';
import { EmptyState } from '@/components/ui/EmptyState';
import { InfoTooltip } from '@/components/ui/InfoTooltip';
import { Input } from '@/components/ui/Input';
import { LoadingSpinner } from '@/components/ui/LoadingSpinner';
import { Modal } from '@/components/ui/Modal';
import { SegmentedTabs, type SegmentedTabItem } from '@/components/ui/SegmentedTabs';
import { Select, type SelectOption } from '@/components/ui/Select';
import {
  IconBan,
  IconCheck,
  IconDatabaseZap,
  IconExternalLink,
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
import { keyWorkspaceText as k } from '../../i18n/freshKeyWorkspace';
import { fullWebText as t } from '../../i18n/fullweb';
import { governanceText as g } from '../../i18n/governanceWorkspace';
import { keyDisplayName, type Key } from '../freshKeyMetadata';
import {
  formatGovernanceError,
  type CreatePoolRequest,
  type GovernanceApi,
  type PoolView,
  type UpdatePoolRequest,
} from '../governanceApi';
import { PublicApiError, type PublicApiClient } from '../publicApi';
import { GovernanceStatePill, RuleIntentBadge } from './components/GovernanceStatusPrimitives';
import {
  QuotaRuleBuilder,
  createEmptyQuotaRuleDraft,
  quotaRuleViewToDraft,
  validateAndBuildQuotaRules,
  type QuotaRuleDraft,
} from './components/QuotaRuleBuilder';
import {
  MAX_RULES_PER_CONTAINER,
  formatQuotaRuleSentence,
  formatTimestampCompact,
} from './governanceIntent';
import styles from './governance.module.scss';

export interface SharedQuotaPoolsPanelProps {
  api: GovernanceApi;
  client: PublicApiClient;
  credential?: string;
  lang: string;
  readOnly: boolean;
  onNavigateToKey?: (apiKeyId: string) => void;
  onStatusRefreshNeeded?: () => void;
  onDataChanged?: () => void;
  refreshTrigger?: number;
  initialPoolId?: string | null;
  onInitialPoolConsumed?: () => void;
  workspaceBarLeading?: ReactNode;
  workspaceBarActions?: ReactNode;
  hideRefreshButton?: boolean;
}

type ViewMode = 'table' | 'grid';
type StateFilter = 'all' | 'active' | 'disabled';
type PoolDetailTab = 'rules' | 'members';
type DetailSubView = 'none' | 'confirm_disable' | 'confirm_delete' | 'confirm_remove_member';

const MAX_POOL_NAME_LENGTH = 128;
const MAX_POOL_MEMBERS = 1024;
const MAX_POOLS_PER_KEY = 8;
const MAX_VISIBLE_CARD_RULES = 4;
const PAGE_SIZE_OPTIONS = [10, 20, 50] as const;

interface EditorState {
  mode: 'create' | 'edit';
  pool: PoolView | null;
  name: string;
  rules: QuotaRuleDraft[];
}

interface DeleteModalState {
  pool: PoolView;
  blocked: boolean;
}

function formatPoolHeadlineSummary(pool: PoolView, lang: string): string {
  if (pool.rules.length === 0) return g(lang, 'uxNoRulesSummary');
  const first = formatQuotaRuleSentence(pool.rules[0], lang);
  if (pool.rules.length === 1) return first;
  return `${first} · ${g(lang, 'uxOverflowMore', { count: pool.rules.length - 1 })}`;
}

export function SharedQuotaPoolsPanel({
  api,
  client,
  credential,
  lang,
  readOnly,
  onNavigateToKey,
  onStatusRefreshNeeded,
  onDataChanged,
  refreshTrigger = 0,
  initialPoolId,
  onInitialPoolConsumed,
  workspaceBarLeading,
  workspaceBarActions,
  hideRefreshButton = false,
}: SharedQuotaPoolsPanelProps) {
  const editorFormId = useId();
  const detailBodyRef = useRef<HTMLDivElement | null>(null);
  const editorBodyRef = useRef<HTMLDivElement | null>(null);
  const copyTimerRef = useRef<number | null>(null);
  const mountedRef = useRef(true);
  const langRef = useRef(lang);
  useEffect(() => {
    langRef.current = lang;
  }, [lang]);

  const poolsSeqRef = useRef(0);
  const detailSeqRef = useRef(0);
  const selectedPoolIdRef = useRef<string | null>(null);
  const consumedInitialRef = useRef<string | null>(null);

  const [pools, setPools] = useState<PoolView[] | null>(null);
  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [actionError, setActionError] = useState<string | null>(null);
  const [conflictReload, setConflictReload] = useState(false);

  const keysSeqRef = useRef(0);
  const [keys, setKeys] = useState<Key[]>([]);
  const [keysLoading, setKeysLoading] = useState(false);
  const [keysError, setKeysError] = useState<string | null>(null);

  const [search, setSearch] = useState('');
  const [stateFilter, setStateFilter] = useState<StateFilter>('all');
  const [viewMode, setViewMode] = useState<ViewMode>('table');
  const [currentPage, setCurrentPage] = useState(1);
  const [pageSize, setPageSize] = useState<number>(20);

  const [selectedPoolId, setSelectedPoolId] = useState<string | null>(null);
  const [detailTab, setDetailTab] = useState<PoolDetailTab>('rules');
  const [detailSubView, setDetailSubView] = useState<DetailSubView>('none');
  const [detailPool, setDetailPool] = useState<PoolView | null>(null);
  const [detailLoading, setDetailLoading] = useState(false);
  const [detailError, setDetailError] = useState<string | null>(null);
  const [detailActionError, setDetailActionError] = useState<string | null>(null);
  const [detailConflict, setDetailConflict] = useState(false);
  const [detailDeleteBlocked, setDetailDeleteBlocked] = useState(false);
  const [copiedId, setCopiedId] = useState(false);
  const [addMemberKeyId, setAddMemberKeyId] = useState('');
  const [removeTargetId, setRemoveTargetId] = useState<string | null>(null);
  const [memberBusy, setMemberBusy] = useState<{ poolId: string; keyId: string } | null>(null);
  const [detailStateBusy, setDetailStateBusy] = useState(false);
  const [detailDeleteBusy, setDetailDeleteBusy] = useState(false);

  const [listStateBusyId, setListStateBusyId] = useState<string | null>(null);
  const [disableTarget, setDisableTarget] = useState<PoolView | null>(null);
  const [disableBusy, setDisableBusy] = useState(false);
  const [disableError, setDisableError] = useState<string | null>(null);
  const [deleteTarget, setDeleteTarget] = useState<DeleteModalState | null>(null);
  const [deleteBusy, setDeleteBusy] = useState(false);
  const [deleteError, setDeleteError] = useState<string | null>(null);

  const [editorOpen, setEditorOpen] = useState(false);
  const [editorState, setEditorState] = useState<EditorState>({
    mode: 'create',
    pool: null,
    name: '',
    rules: [],
  });
  const [editorFieldErrors, setEditorFieldErrors] = useState<Record<string, string>>({});
  const [editorSubmitError, setEditorSubmitError] = useState<string | null>(null);
  const [editorConflict, setEditorConflict] = useState(false);
  const [editorSaving, setEditorSaving] = useState(false);

  selectedPoolIdRef.current = selectedPoolId;

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      poolsSeqRef.current += 1;
      detailSeqRef.current += 1;
      keysSeqRef.current += 1;
      if (copyTimerRef.current !== null) {
        window.clearTimeout(copyTimerRef.current);
      }
    };
  }, []);

  const keyAuth = useMemo(
    () => (credential ? ({ kind: 'admin', value: credential } as const) : api.credential),
    [credential, api.credential]
  );

  const notifyStatusChanged = useCallback(() => {
    onStatusRefreshNeeded?.();
    onDataChanged?.();
  }, [onStatusRefreshNeeded, onDataChanged]);

  const clearDetailState = useCallback(() => {
    selectedPoolIdRef.current = null;
    detailSeqRef.current += 1;
    setSelectedPoolId(null);
    setDetailPool(null);
    setDetailLoading(false);
    setDetailError(null);
    setDetailActionError(null);
    setDetailConflict(false);
    setDetailDeleteBlocked(false);
    setDetailSubView('none');
    setRemoveTargetId(null);
    setAddMemberKeyId('');
    setCopiedId(false);
  }, []);

  const loadPools = useCallback(async () => {
    const seq = (poolsSeqRef.current += 1);
    setLoading(true);
    setLoadError(null);
    try {
      const list = await api.listPools();
      if (!mountedRef.current || poolsSeqRef.current !== seq) return;
      setPools(list);
      const openPoolId = selectedPoolIdRef.current;
      if (openPoolId && !list.some((item) => item.id === openPoolId)) {
        clearDetailState();
      }
    } catch (err) {
      if (!mountedRef.current || poolsSeqRef.current !== seq) return;
      setLoadError(formatGovernanceError(err, langRef.current));
    } finally {
      if (mountedRef.current && poolsSeqRef.current === seq) {
        setLoading(false);
      }
    }
  }, [api, clearDetailState]);

  const loadKeys = useCallback(async () => {
    const seq = (keysSeqRef.current += 1);
    setKeysLoading(true);
    setKeysError(null);
    try {
      const result = await client.get<{ keys: Key[] }>('api-keys', keyAuth);
      if (!mountedRef.current || keysSeqRef.current !== seq) return;
      setKeys(Array.isArray(result?.keys) ? result.keys : []);
    } catch (err) {
      if (!mountedRef.current || keysSeqRef.current !== seq) return;
      setKeysError(formatGovernanceError(err, langRef.current));
    } finally {
      if (mountedRef.current && keysSeqRef.current === seq) {
        setKeysLoading(false);
      }
    }
  }, [client, keyAuth]);

  const loadDetail = useCallback(
    async (poolId: string, options?: { clearOnError?: boolean }): Promise<boolean> => {
      if (selectedPoolIdRef.current !== poolId) return false;
      const seq = ++detailSeqRef.current;
      setDetailLoading(true);
      setDetailError(null);
      try {
        const full = await api.getPool(poolId);
        if (
          !mountedRef.current ||
          detailSeqRef.current !== seq ||
          selectedPoolIdRef.current !== poolId
        ) {
          return false;
        }
        setDetailPool(full);
        return true;
      } catch (err) {
        if (
          !mountedRef.current ||
          detailSeqRef.current !== seq ||
          selectedPoolIdRef.current !== poolId
        ) {
          return false;
        }
        if (options?.clearOnError) {
          setDetailPool(null);
        }
        setDetailError(formatGovernanceError(err, langRef.current));
        return false;
      } finally {
        if (
          mountedRef.current &&
          detailSeqRef.current === seq &&
          selectedPoolIdRef.current === poolId
        ) {
          setDetailLoading(false);
        }
      }
    },
    [api]
  );

  const refreshAll = useCallback(() => {
    void loadPools();
    void loadKeys();
    if (selectedPoolIdRef.current) {
      void loadDetail(selectedPoolIdRef.current);
    }
  }, [loadDetail, loadKeys, loadPools]);

  useEffect(() => {
    void loadPools();
  }, [loadPools]);

  const refreshAllRef = useRef(refreshAll);
  refreshAllRef.current = refreshAll;
  const lastRefreshTriggerRef = useRef(refreshTrigger);
  useEffect(() => {
    if (refreshTrigger === lastRefreshTriggerRef.current) return;
    lastRefreshTriggerRef.current = refreshTrigger;
    if (refreshTrigger > 0) refreshAllRef.current();
  }, [refreshTrigger]);

  const openDetail = useCallback(
    (poolId: string, initialTab: PoolDetailTab = 'rules') => {
      selectedPoolIdRef.current = poolId;
      detailSeqRef.current += 1;
      setSelectedPoolId(poolId);
      setDetailTab(initialTab);
      setDetailSubView('none');
      setDetailPool(null);
      setDetailError(null);
      setDetailActionError(null);
      setDetailConflict(false);
      setDetailDeleteBlocked(false);
      setAddMemberKeyId('');
      setRemoveTargetId(null);
      setCopiedId(false);
      if (detailBodyRef.current) {
        detailBodyRef.current.scrollTop = 0;
      }
      void loadDetail(poolId);
    },
    [loadDetail]
  );

  const closeDetail = useCallback(() => {
    if (detailStateBusy || detailDeleteBusy || memberBusy?.poolId === selectedPoolIdRef.current) {
      return;
    }
    clearDetailState();
  }, [clearDetailState, detailDeleteBusy, detailStateBusy, memberBusy]);

  const retryDetail = useCallback(() => {
    if (!selectedPoolIdRef.current) return;
    setDetailPool(null);
    setDetailError(null);
    void loadDetail(selectedPoolIdRef.current);
  }, [loadDetail]);

  const prevKeysContextRef = useRef<{
    poolId: string | null;
    tab: PoolDetailTab;
    loadKeys: () => Promise<void>;
  }>({
    poolId: null,
    tab: 'rules',
    loadKeys,
  });
  useEffect(() => {
    const prev = prevKeysContextRef.current;
    prevKeysContextRef.current = { poolId: selectedPoolId, tab: detailTab, loadKeys };
    if (!selectedPoolId) return;
    if (
      prev.poolId !== selectedPoolId ||
      prev.loadKeys !== loadKeys ||
      (detailTab === 'members' && prev.tab !== 'members')
    ) {
      void loadKeys();
    }
  }, [selectedPoolId, detailTab, loadKeys]);

  useEffect(() => {
    if (!initialPoolId) {
      consumedInitialRef.current = null;
      return;
    }
    if (consumedInitialRef.current === initialPoolId || pools === null) return;

    const matched = pools.find((item) => item.id === initialPoolId);
    if (matched) {
      consumedInitialRef.current = initialPoolId;
      openDetail(matched.id, 'rules');
      onInitialPoolConsumed?.();
      return;
    }

    let cancelled = false;
    let settled = false;
    consumedInitialRef.current = initialPoolId;
    void api
      .getPool(initialPoolId)
      .then((fetched) => {
        if (cancelled || !mountedRef.current) return;
        settled = true;
        selectedPoolIdRef.current = fetched.id;
        detailSeqRef.current += 1;
        setSelectedPoolId(fetched.id);
        setDetailTab('rules');
        setDetailSubView('none');
        setDetailPool(fetched);
        setDetailLoading(false);
        setDetailError(null);
        setDetailActionError(null);
        setDetailConflict(false);
        setDetailDeleteBlocked(false);
        setAddMemberKeyId('');
        setRemoveTargetId(null);
        setCopiedId(false);
        if (detailBodyRef.current) {
          detailBodyRef.current.scrollTop = 0;
        }
        onInitialPoolConsumed?.();
      })
      .catch((err: unknown) => {
        if (cancelled || !mountedRef.current) return;
        settled = true;
        setActionError(formatGovernanceError(err, langRef.current));
        onInitialPoolConsumed?.();
      });

    return () => {
      cancelled = true;
      if (!settled && consumedInitialRef.current === initialPoolId) {
        consumedInitialRef.current = null;
      }
    };
  }, [api, initialPoolId, onInitialPoolConsumed, openDetail, pools]);

  const detailMutating =
    detailStateBusy ||
    detailDeleteBusy ||
    (selectedPoolId !== null && memberBusy?.poolId === selectedPoolId);

  useDrawerSubViewEscape(
    selectedPoolId !== null && detailSubView !== 'none',
    () => {
      setDetailSubView('none');
      setRemoveTargetId(null);
      setDetailActionError(null);
      setDetailConflict(false);
      setDetailDeleteBlocked(false);
    },
    detailMutating
  );

  const keyById = useMemo(() => new Map(keys.map((item) => [item.id, item] as const)), [keys]);

  const keyLabel = useCallback(
    (keyId: string): string => {
      const record = keyById.get(keyId);
      if (!record) return keyId;
      return keyDisplayName(
        record,
        k('installerOrigin'),
        k('adoptedOrigin'),
        t('keysUnnamed')
      );
    },
    [keyById]
  );

  const activeDetail = detailPool && detailPool.id === selectedPoolId ? detailPool : null;
  const selectedPoolSummary = useMemo(
    () => (selectedPoolId && pools ? pools.find((item) => item.id === selectedPoolId) ?? null : null),
    [pools, selectedPoolId]
  );
  const headerPool = activeDetail ?? selectedPoolSummary;

  const availableKeys = useMemo(() => {
    const members = new Set(activeDetail?.memberIds ?? []);
    return keys.filter(
      (key) =>
        key.lifecycle !== 'superseded' &&
        key.runtimeState !== 'revoked_observed' &&
        key.revokedAtMs === undefined &&
        !members.has(key.id)
    );
  }, [keys, activeDetail]);

  const availableKeyOptions = useMemo<SelectOption[]>(
    () =>
      availableKeys.map((key) => ({
        value: key.id,
        label: key.maskedPreview ? `${keyLabel(key.id)} (${key.maskedPreview})` : keyLabel(key.id),
      })),
    [availableKeys, keyLabel]
  );

  const hasActiveFilter = Boolean(search.trim() || stateFilter !== 'all');

  const clearFilters = () => {
    setSearch('');
    setStateFilter('all');
    setCurrentPage(1);
  };

  const filteredPools = useMemo(() => {
    if (!pools) return [];
    const needle = search.trim().toLocaleLowerCase();
    return pools.filter((pool) => {
      if (stateFilter !== 'all' && pool.state !== stateFilter) return false;
      if (
        needle &&
        !pool.name.toLocaleLowerCase().includes(needle) &&
        !pool.id.toLocaleLowerCase().includes(needle)
      ) {
        return false;
      }
      return true;
    });
  }, [pools, search, stateFilter]);

  useEffect(() => {
    setCurrentPage(1);
  }, [search, stateFilter, pageSize]);

  const totalPages = Math.max(1, Math.ceil(filteredPools.length / pageSize));
  const safePage = Math.min(currentPage, totalPages);

  useEffect(() => {
    if (currentPage !== safePage) {
      setCurrentPage(safePage);
    }
  }, [currentPage, safePage]);

  const pagedPools = useMemo(() => {
    const startIndex = (safePage - 1) * pageSize;
    return filteredPools.slice(startIndex, startIndex + pageSize);
  }, [filteredPools, safePage, pageSize]);

  const rangeStart = filteredPools.length === 0 ? 0 : (safePage - 1) * pageSize + 1;
  const rangeEnd = Math.min(filteredPools.length, safePage * pageSize);

  const countText = useMemo(() => {
    if (!pools) return '';
    const raw = hasActiveFilter ? `${filteredPools.length} / ${pools.length}` : String(pools.length);
    return `${g(lang, 'total')} ${raw}`;
  }, [pools, filteredPools.length, hasActiveFilter, lang]);

  const applyPoolUpdate = useCallback(
    (updated: PoolView) => {
      setPools((prev) =>
        prev ? prev.map((pool) => (pool.id === updated.id ? updated : pool)) : prev
      );
      setDetailPool((prev) =>
        prev && prev.id === updated.id
          ? { ...updated, memberIds: updated.memberIds ?? prev.memberIds }
          : prev
      );
      notifyStatusChanged();
    },
    [notifyStatusChanged]
  );

  const handleCopyPoolId = async () => {
    if (!headerPool) return;
    try {
      await navigator.clipboard.writeText(headerPool.id);
      setCopiedId(true);
      if (copyTimerRef.current !== null) {
        window.clearTimeout(copyTimerRef.current);
      }
      copyTimerRef.current = window.setTimeout(() => {
        setCopiedId(false);
        copyTimerRef.current = null;
      }, 1500);
    } catch {
      // Clipboard API may be unavailable in restricted contexts.
    }
  };

  const togglePoolStateFromList = async (pool: PoolView) => {
    if (readOnly || listStateBusyId === pool.id || disableBusy) return;
    setListStateBusyId(pool.id);
    setActionError(null);
    setConflictReload(false);
    try {
      const nextState = pool.state === 'active' ? 'disabled' : 'active';
      const updated = await api.setPoolState(pool.id, {
        expectedRevision: pool.revision,
        state: nextState,
      });
      if (!mountedRef.current) return;
      applyPoolUpdate(updated);
      useNotificationStore
        .getState()
        .showNotification(
          g(langRef.current, updated.state === 'active' ? 'poolEnabled' : 'poolDisabled'),
          'success'
        );
    } catch (err) {
      if (!mountedRef.current) return;
      if (err instanceof PublicApiError && err.code === 'governance_revision_conflict') {
        setConflictReload(true);
        void loadPools();
      } else {
        setActionError(formatGovernanceError(err, langRef.current));
      }
    } finally {
      if (mountedRef.current) {
        setListStateBusyId((prev) => (prev === pool.id ? null : prev));
      }
    }
  };

  const handleListToggleState = (pool: PoolView) => {
    if (readOnly || listStateBusyId === pool.id || disableBusy) return;
    if (pool.state === 'active' && pool.memberCount > 0) {
      setDisableError(null);
      setDisableTarget(pool);
      return;
    }
    void togglePoolStateFromList(pool);
  };

  const confirmListDisable = async () => {
    if (!disableTarget || readOnly || disableBusy) return;
    const target = disableTarget;
    setDisableBusy(true);
    setDisableError(null);
    try {
      const updated = await api.setPoolState(target.id, {
        expectedRevision: target.revision,
        state: 'disabled',
      });
      if (!mountedRef.current) return;
      setDisableTarget(null);
      applyPoolUpdate(updated);
      useNotificationStore
        .getState()
        .showNotification(g(langRef.current, 'poolDisabled'), 'success');
    } catch (err) {
      if (!mountedRef.current) return;
      if (err instanceof PublicApiError && err.code === 'governance_revision_conflict') {
        setDisableError(g(langRef.current, 'errorRevisionConflict'));
        void loadPools();
      } else {
        setDisableError(formatGovernanceError(err, langRef.current));
      }
    } finally {
      if (mountedRef.current) setDisableBusy(false);
    }
  };

  const togglePoolStateFromDetail = async (
    pool: PoolView,
    explicitState?: 'active' | 'disabled'
  ) => {
    if (readOnly || detailStateBusy || detailLoading) return;
    const targetPoolId = pool.id;
    setDetailStateBusy(true);
    setDetailActionError(null);
    setDetailConflict(false);
    try {
      const nextState = explicitState ?? (pool.state === 'active' ? 'disabled' : 'active');
      const updated = await api.setPoolState(targetPoolId, {
        expectedRevision: pool.revision,
        state: nextState,
      });
      if (!mountedRef.current) return;
      applyPoolUpdate(updated);
      if (selectedPoolIdRef.current === targetPoolId) {
        setDetailSubView('none');
      }
      useNotificationStore
        .getState()
        .showNotification(
          g(langRef.current, updated.state === 'active' ? 'poolEnabled' : 'poolDisabled'),
          'success'
        );
    } catch (err) {
      if (!mountedRef.current) return;
      if (err instanceof PublicApiError && err.code === 'governance_revision_conflict') {
        setDetailConflict(true);
        setDetailActionError(g(langRef.current, 'errorRevisionConflict'));
        void loadPools();
        if (selectedPoolIdRef.current === targetPoolId) {
          void loadDetail(targetPoolId);
        }
      } else {
        setDetailActionError(formatGovernanceError(err, langRef.current));
      }
    } finally {
      if (mountedRef.current) setDetailStateBusy(false);
    }
  };

  const handleAddMember = async () => {
    if (
      readOnly ||
      !activeDetail ||
      !addMemberKeyId ||
      detailLoading ||
      memberBusy?.poolId === activeDetail.id
    ) {
      return;
    }
    setDetailActionError(null);
    setDetailConflict(false);
    if (activeDetail.memberCount >= MAX_POOL_MEMBERS) {
      setDetailActionError(g(lang, 'errorPoolLimitExceeded'));
      return;
    }

    const targetPoolId = activeDetail.id;
    const keyToAdd = addMemberKeyId;
    setMemberBusy({ poolId: targetPoolId, keyId: keyToAdd });
    try {
      await api.addPoolMember(targetPoolId, keyToAdd);
      if (!mountedRef.current) return;
      void loadPools();
      notifyStatusChanged();
      if (selectedPoolIdRef.current !== targetPoolId) return;
      setAddMemberKeyId('');
      const reloaded = await loadDetail(targetPoolId, { clearOnError: true });
      if (!mountedRef.current || selectedPoolIdRef.current !== targetPoolId) return;
      if (reloaded) {
        useNotificationStore
          .getState()
          .showNotification(g(lang, 'poolAddMemberSuccess'), 'success');
      }
    } catch (err) {
      if (!mountedRef.current || selectedPoolIdRef.current !== targetPoolId) return;
      if (err instanceof PublicApiError && err.code === 'governance_pool_limit_exceeded') {
        setDetailActionError(
          `${g(lang, 'errorPoolLimitExceeded')} ${g(lang, 'poolLimitExceededDetail', {
            pools: MAX_POOLS_PER_KEY,
            members: MAX_POOL_MEMBERS,
          })}`
        );
      } else {
        setDetailActionError(formatGovernanceError(err, lang));
      }
    } finally {
      if (mountedRef.current) {
        setMemberBusy((prev) =>
          prev && prev.poolId === targetPoolId && prev.keyId === keyToAdd ? null : prev
        );
      }
    }
  };

  const handleRemoveMember = async (keyId: string) => {
    if (
      readOnly ||
      !activeDetail ||
      detailLoading ||
      memberBusy?.poolId === activeDetail.id
    ) {
      return;
    }
    const targetPoolId = activeDetail.id;
    setDetailActionError(null);
    setDetailConflict(false);
    setMemberBusy({ poolId: targetPoolId, keyId });
    try {
      await api.removePoolMember(targetPoolId, keyId);
      if (!mountedRef.current) return;
      void loadPools();
      notifyStatusChanged();
      if (selectedPoolIdRef.current !== targetPoolId) return;
      setDetailSubView('none');
      setRemoveTargetId(null);
      const reloaded = await loadDetail(targetPoolId, { clearOnError: true });
      if (!mountedRef.current || selectedPoolIdRef.current !== targetPoolId) return;
      if (reloaded) {
        useNotificationStore
          .getState()
          .showNotification(g(lang, 'poolRemoveMemberSuccess'), 'success');
      }
    } catch (err) {
      if (!mountedRef.current || selectedPoolIdRef.current !== targetPoolId) return;
      setDetailActionError(formatGovernanceError(err, lang));
    } finally {
      if (mountedRef.current) {
        setMemberBusy((prev) =>
          prev && prev.poolId === targetPoolId && prev.keyId === keyId ? null : prev
        );
      }
    }
  };

  const confirmDetailDelete = async () => {
    if (!activeDetail || readOnly || detailDeleteBusy || detailDeleteBlocked) return;
    if (activeDetail.memberCount > 0) {
      setDetailDeleteBlocked(true);
      return;
    }
    const targetPoolId = activeDetail.id;
    setDetailDeleteBusy(true);
    setDetailActionError(null);
    setDetailConflict(false);
    try {
      await api.deletePool(targetPoolId, activeDetail.revision);
      if (!mountedRef.current) return;
      clearDetailState();
      setPools((prev) => (prev ? prev.filter((item) => item.id !== targetPoolId) : prev));
      notifyStatusChanged();
      useNotificationStore.getState().showNotification(g(langRef.current, 'poolDeleted'), 'success');
    } catch (err) {
      if (!mountedRef.current || selectedPoolIdRef.current !== targetPoolId) return;
      if (err instanceof PublicApiError && err.code === 'governance_pool_in_use') {
        setDetailDeleteBlocked(true);
        void loadPools();
        try {
          const fresh = await api.getPool(targetPoolId);
          if (!mountedRef.current || selectedPoolIdRef.current !== targetPoolId) return;
          setDetailPool(fresh);
          setPools((prev) =>
            prev ? prev.map((item) => (item.id === fresh.id ? fresh : item)) : prev
          );
        } catch {
          // Keep blocked state and render errorPoolInUse guard without claiming 0 members.
        }
      } else if (err instanceof PublicApiError && err.code === 'governance_revision_conflict') {
        setDetailConflict(true);
        setDetailActionError(g(langRef.current, 'errorRevisionConflict'));
        void loadPools();
        void loadDetail(targetPoolId);
      } else {
        setDetailActionError(formatGovernanceError(err, langRef.current));
      }
    } finally {
      if (mountedRef.current) setDetailDeleteBusy(false);
    }
  };

  const requestListDelete = (pool: PoolView) => {
    setDeleteError(null);
    setDeleteTarget({ pool, blocked: pool.memberCount > 0 });
  };

  const confirmListDelete = async () => {
    if (!deleteTarget || deleteBusy || readOnly || deleteTarget.blocked) return;
    const targetPoolId = deleteTarget.pool.id;
    const targetRevision = deleteTarget.pool.revision;
    setDeleteBusy(true);
    setDeleteError(null);
    try {
      await api.deletePool(targetPoolId, targetRevision);
      if (!mountedRef.current) return;
      setDeleteTarget(null);
      setPools((prev) => (prev ? prev.filter((item) => item.id !== targetPoolId) : prev));
      if (selectedPoolIdRef.current === targetPoolId) {
        clearDetailState();
      }
      notifyStatusChanged();
      useNotificationStore.getState().showNotification(g(langRef.current, 'poolDeleted'), 'success');
    } catch (err) {
      if (!mountedRef.current) return;
      if (err instanceof PublicApiError && err.code === 'governance_pool_in_use') {
        setDeleteTarget((prev) =>
          prev && prev.pool.id === targetPoolId ? { ...prev, blocked: true } : prev
        );
        void loadPools();
        try {
          const fresh = await api.getPool(targetPoolId);
          if (!mountedRef.current) return;
          setPools((prev) =>
            prev ? prev.map((item) => (item.id === fresh.id ? fresh : item)) : prev
          );
          setDeleteTarget((prev) =>
            prev && prev.pool.id === fresh.id ? { pool: fresh, blocked: true } : prev
          );
        } catch {
          // Keep blocked state and render errorPoolInUse guard without claiming 0 members.
        }
      } else if (err instanceof PublicApiError && err.code === 'governance_revision_conflict') {
        setDeleteTarget(null);
        setConflictReload(true);
        void loadPools();
      } else {
        setDeleteError(formatGovernanceError(err, langRef.current));
      }
    } finally {
      if (mountedRef.current) setDeleteBusy(false);
    }
  };

  const openCreate = () => {
    if (readOnly) return;
    setActionError(null);
    setConflictReload(false);
    setEditorState({
      mode: 'create',
      pool: null,
      name: '',
      rules: [createEmptyQuotaRuleDraft('pool')],
    });
    setEditorFieldErrors({});
    setEditorSubmitError(null);
    setEditorConflict(false);
    setEditorOpen(true);
    if (editorBodyRef.current) {
      editorBodyRef.current.scrollTop = 0;
    }
  };

  const openEdit = (pool: PoolView) => {
    if (readOnly) return;
    setActionError(null);
    setConflictReload(false);
    closeDetail();
    setEditorState({
      mode: 'edit',
      pool,
      name: pool.name,
      rules:
        pool.rules.length > 0
          ? pool.rules.map((rule) => quotaRuleViewToDraft(rule, 'pool'))
          : [createEmptyQuotaRuleDraft('pool')],
    });
    setEditorFieldErrors({});
    setEditorSubmitError(null);
    setEditorConflict(false);
    setEditorOpen(true);
    if (editorBodyRef.current) {
      editorBodyRef.current.scrollTop = 0;
    }
  };

  const closeEditor = () => {
    if (editorSaving) return;
    setEditorOpen(false);
  };

  const submitEditor = async (event?: FormEvent<HTMLFormElement>) => {
    event?.preventDefault();
    if (readOnly || editorSaving || editorConflict) return;

    const mergedErrors: Record<string, string> = {};
    let firstError: string | undefined;
    const recordError = (key: string, message: string) => {
      mergedErrors[key] = message;
      if (!firstError) firstError = message;
    };

    const trimmedName = editorState.name.trim();
    if (!trimmedName || trimmedName.length > MAX_POOL_NAME_LENGTH) {
      recordError('name', g(lang, 'poolNameRequired'));
    }

    if (editorState.rules.length < 1 || editorState.rules.length > MAX_RULES_PER_CONTAINER) {
      recordError('__rules', g(lang, 'poolLimitNote'));
    }

    const ruleResult = validateAndBuildQuotaRules(editorState.rules, 'pool', lang);
    Object.assign(mergedErrors, ruleResult.errors);
    if (!firstError && ruleResult.firstError) firstError = ruleResult.firstError;

    if (Object.keys(mergedErrors).length > 0) {
      setEditorFieldErrors(mergedErrors);
      setEditorSubmitError(firstError ?? g(lang, 'errorInvalidRequestGeneric'));
      if (editorBodyRef.current) {
        editorBodyRef.current.scrollTop = 0;
      }
      return;
    }

    setEditorFieldErrors({});
    setEditorSubmitError(null);
    setEditorSaving(true);
    try {
      if (editorState.mode === 'create') {
        const body: CreatePoolRequest = { name: trimmedName, rules: ruleResult.rules };
        const created = await api.createPool(body);
        if (!mountedRef.current) return;
        setPools((prev) => (prev ? [...prev, created] : [created]));
        setEditorOpen(false);
        notifyStatusChanged();
        useNotificationStore.getState().showNotification(g(lang, 'poolCreated'), 'success');
      } else if (editorState.pool) {
        const body: UpdatePoolRequest = {
          expectedRevision: editorState.pool.revision,
          name: trimmedName,
          rules: ruleResult.rules,
        };
        const updated = await api.updatePool(editorState.pool.id, body);
        if (!mountedRef.current) return;
        applyPoolUpdate(updated);
        setEditorOpen(false);
        useNotificationStore.getState().showNotification(g(lang, 'poolUpdated'), 'success');
      }
    } catch (err) {
      if (!mountedRef.current) return;
      if (err instanceof PublicApiError && err.code === 'governance_revision_conflict') {
        setEditorConflict(true);
        setEditorSubmitError(g(lang, 'errorRevisionConflict'));
        void loadPools();
        if (editorState.pool && selectedPoolIdRef.current === editorState.pool.id) {
          void loadDetail(editorState.pool.id);
        }
      } else {
        setEditorSubmitError(formatGovernanceError(err, lang));
      }
    } finally {
      if (mountedRef.current) setEditorSaving(false);
    }
  };

  const buildRowMenuItems = (pool: PoolView): DropdownMenuItem[] => [
    {
      key: 'view',
      label: g(lang, 'view'),
      icon: <IconEye size={14} />,
      onClick: () => openDetail(pool.id, 'rules'),
    },
    {
      key: 'edit',
      label: g(lang, 'edit'),
      icon: <IconPencil size={14} />,
      disabled: readOnly,
      onClick: () => openEdit(pool),
    },
    {
      key: 'toggle',
      label: g(lang, pool.state === 'active' ? 'poolStateDeactivate' : 'poolStateActivate'),
      icon: pool.state === 'active' ? <IconBan size={14} /> : <IconCheck size={14} />,
      disabled: readOnly || listStateBusyId === pool.id || disableBusy,
      onClick: () => handleListToggleState(pool),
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
      disabled: readOnly || pool.memberCount > 0,
      onClick: () => requestListDelete(pool),
    },
  ];

  const stateFilterItems: ReadonlyArray<SegmentedTabItem<StateFilter>> = [
    { id: 'all', label: g(lang, 'filterAll'), testId: 'pool-state-filter-all' },
    { id: 'active', label: g(lang, 'active'), testId: 'pool-state-filter-active' },
    { id: 'disabled', label: g(lang, 'disabled'), testId: 'pool-state-filter-disabled' },
  ];

  const defaultRefreshButton =
    !workspaceBarActions && !hideRefreshButton ? (
      <Button
        type="button"
        variant="secondary"
        size="sm"
        loading={loading}
        data-testid="pool-refresh"
        onClick={() => refreshAllRef.current()}
      >
        <IconRefreshCw size={15} />
        <span>{g(lang, 'refresh')}</span>
      </Button>
    ) : null;

  const createPoolButton = (
    <Button
      type="button"
      variant="primary"
      size="sm"
      disabled={readOnly}
      data-testid="pool-create-btn"
      onClick={openCreate}
    >
      <IconPlus size={15} />
      <span>{g(lang, 'uxCreatePoolCta')}</span>
    </Button>
  );

  const filterControlsDisabled = pools !== null && pools.length === 0 && !hasActiveFilter;
  const showToolbar = pools !== null;

  const toolbar = showToolbar ? (
    <div className={styles.toolbarRow}>
      <SegmentedTabs<StateFilter>
        variant="joined"
        size="sm"
        roleMode="group"
        responsiveFullWidth={false}
        idBase="pool-state-filter"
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
          placeholder={g(lang, 'poolSearchPlaceholder')}
          aria-label={g(lang, 'poolSearchPlaceholder')}
          data-testid="pool-search-input"
          disabled={filterControlsDisabled}
          onChange={(event) => setSearch(event.target.value)}
          rightElement={
            search ? (
              <button
                type="button"
                className={styles.accessChipRemove}
                aria-label={g(lang, 'uxClearSearch')}
                data-testid="pool-search-clear"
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
      {hasActiveFilter ? (
        <Button
          type="button"
          variant="ghost"
          size="sm"
          data-testid="pool-clear-filters"
          onClick={clearFilters}
        >
          {g(lang, 'uxClearFilters')}
        </Button>
      ) : null}
    </div>
  ) : undefined;

  const emptyFallback =
    pools !== null && pools.length > 0 ? (
      <EmptyState
        variant="canvas"
        title={g(lang, 'uxNoMatchingPools')}
        action={
          <Button
            type="button"
            variant="secondary"
            size="sm"
            data-testid="pool-empty-clear-filters"
            onClick={clearFilters}
          >
            {g(lang, 'uxClearFilters')}
          </Button>
        }
      />
    ) : (
      <EmptyState
        variant="canvas"
        title={g(lang, 'emptyPools')}
        description={g(lang, 'emptyPoolsHelp')}
        action={
          <Button
            type="button"
            variant="primary"
            size="sm"
            disabled={readOnly}
            data-testid="pool-empty-create-btn"
            onClick={openCreate}
          >
            <IconPlus size={15} />
            <span>{g(lang, 'uxCreatePoolCta')}</span>
          </Button>
        }
      />
    );

  const detailTabItems = useMemo<DrawerTabItem<PoolDetailTab>[]>(
    () => [
      {
        id: 'rules',
        label: g(lang, 'poolRules'),
        count: headerPool?.rules.length ?? 0,
        testId: 'pool-detail-tab-rules',
      },
      {
        id: 'members',
        label: g(lang, 'poolMembers'),
        count: headerPool?.memberCount ?? 0,
        testId: 'pool-detail-tab-members',
      },
    ],
    [headerPool?.memberCount, headerPool?.rules.length, lang]
  );

  const isSelectedMemberBusy =
    selectedPoolId !== null && memberBusy?.poolId === selectedPoolId;

  const detailFooter =
    !selectedPoolId || !headerPool ? null : detailSubView === 'confirm_disable' ? (
      <DrawerActionFooter
        left={
          <Button
            type="button"
            variant="ghost"
            size="sm"
            disabled={detailStateBusy}
            onClick={() => {
              setDetailSubView('none');
              setDetailActionError(null);
              setDetailConflict(false);
            }}
          >
            {g(lang, 'cancel')}
          </Button>
        }
        right={
          <Button
            type="button"
            variant="danger"
            size="sm"
            loading={detailStateBusy}
            disabled={readOnly || detailConflict || !activeDetail}
            data-testid="pool-detail-disable-confirm"
            onClick={() => {
              if (activeDetail) void togglePoolStateFromDetail(activeDetail, 'disabled');
            }}
          >
            {g(lang, 'poolStateDeactivate')}
          </Button>
        }
      />
    ) : detailSubView === 'confirm_delete' ? (
      <DrawerActionFooter
        left={
          <Button
            type="button"
            variant="ghost"
            size="sm"
            disabled={detailDeleteBusy}
            onClick={() => {
              setDetailSubView('none');
              setDetailActionError(null);
              setDetailConflict(false);
              setDetailDeleteBlocked(false);
            }}
          >
            {g(lang, 'cancel')}
          </Button>
        }
        right={
          headerPool.memberCount > 0 || detailDeleteBlocked ? (
            <Button
              type="button"
              variant="primary"
              size="sm"
              data-testid="pool-detail-open-members"
              onClick={() => {
                setDetailSubView('none');
                setDetailDeleteBlocked(false);
                setDetailTab('members');
              }}
            >
              {g(lang, 'uxOpenMembers')}
            </Button>
          ) : (
            <Button
              type="button"
              variant="danger"
              size="sm"
              loading={detailDeleteBusy}
              disabled={readOnly || detailConflict || !activeDetail}
              data-testid="pool-detail-delete-confirm"
              onClick={() => void confirmDetailDelete()}
            >
              {g(lang, 'delete')}
            </Button>
          )
        }
      />
    ) : detailSubView === 'confirm_remove_member' && removeTargetId ? (
      <DrawerActionFooter
        left={
          <Button
            type="button"
            variant="ghost"
            size="sm"
            disabled={isSelectedMemberBusy}
            onClick={() => {
              setDetailSubView('none');
              setRemoveTargetId(null);
              setDetailActionError(null);
            }}
          >
            {g(lang, 'cancel')}
          </Button>
        }
        right={
          <Button
            type="button"
            variant="danger"
            size="sm"
            loading={isSelectedMemberBusy}
            disabled={readOnly || !activeDetail || detailLoading}
            data-testid="pool-remove-member-confirm"
            onClick={() => void handleRemoveMember(removeTargetId)}
          >
            {g(lang, 'poolRemoveMember')}
          </Button>
        }
      />
    ) : (
      <DrawerActionFooter
        left={
          <div className={styles.inlineActions}>
            <span className={styles.inlineActions}>
              <DrawerDangerButton
                type="button"
                disabled={
                  readOnly ||
                  !activeDetail ||
                  detailLoading ||
                  activeDetail.memberCount > 0 ||
                  detailMutating
                }
                data-testid="pool-detail-delete-btn"
                onClick={() => {
                  setDetailActionError(null);
                  setDetailConflict(false);
                  setDetailDeleteBlocked(false);
                  setDetailSubView('confirm_delete');
                }}
              >
                {g(lang, 'delete')}
              </DrawerDangerButton>
              {headerPool.memberCount > 0 ? (
                <InfoTooltip
                  content={g(lang, 'poolDeleteGuardMembers', { count: headerPool.memberCount })}
                  ariaLabel={g(lang, 'poolDeleteHelp')}
                />
              ) : null}
            </span>
            <Button
              type="button"
              variant="secondary"
              size="sm"
              loading={detailStateBusy}
              disabled={readOnly || !activeDetail || detailLoading || detailMutating}
              data-testid="pool-detail-toggle-state-btn"
              onClick={() => {
                if (!activeDetail || readOnly || detailStateBusy || detailLoading) return;
                setDetailActionError(null);
                setDetailConflict(false);
                if (activeDetail.state === 'active' && activeDetail.memberCount > 0) {
                  setDetailSubView('confirm_disable');
                } else {
                  void togglePoolStateFromDetail(activeDetail);
                }
              }}
            >
              {g(
                lang,
                headerPool.state === 'active' ? 'poolStateDeactivate' : 'poolStateActivate'
              )}
            </Button>
          </div>
        }
        right={
          <Button
            type="button"
            variant="primary"
            size="sm"
            disabled={readOnly || !activeDetail || detailLoading || detailMutating}
            data-testid="pool-detail-edit-btn"
            onClick={() => {
              if (activeDetail) openEdit(activeDetail);
            }}
          >
            <IconPencil size={14} />
            <span>{g(lang, 'edit')}</span>
          </Button>
        }
      />
    );

  const editorFooter = (
    <DrawerActionFooter
      left={
        <Button type="button" variant="ghost" size="sm" disabled={editorSaving} onClick={closeEditor}>
          {g(lang, 'cancel')}
        </Button>
      }
      right={
        <Button
          type="submit"
          form={editorFormId}
          variant="primary"
          size="sm"
          loading={editorSaving}
          disabled={readOnly || editorConflict}
          data-testid="pool-editor-save"
        >
          {editorState.mode === 'edit' ? g(lang, 'save') : g(lang, 'create')}
        </Button>
      }
    />
  );

  return (
    <div className={styles.workspace} data-testid="shared-quota-pools-panel">
      <PageControlBar
        testId="pool-control-bar"
        leading={workspaceBarLeading}
        actions={
          <>
            {workspaceBarActions ?? defaultRefreshButton}
            {createPoolButton}
          </>
        }
        toolbar={toolbar}
      />

      {conflictReload ? (
        <DrawerNotice
          tone="danger"
          icon={<IconTriangleAlert size={16} />}
          testId="pool-conflict-notice"
          action={
            <div className={styles.inlineActions}>
              <Button
                type="button"
                variant="secondary"
                size="sm"
                data-testid="pool-conflict-reload"
                onClick={() => {
                  setConflictReload(false);
                  void loadPools();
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
          testId="pool-action-error"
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
          testId="pool-load-error"
          action={
            <Button type="button" variant="secondary" size="sm" onClick={() => void loadPools()}>
              {g(lang, 'retry')}
            </Button>
          }
        >
          {loadError}
        </DrawerNotice>
      ) : null}

      <WorkspaceListPanel<ViewMode>
        testId="pool-list-panel"
        summary={countText ? <span data-testid="pool-toolbar-count">{countText}</span> : undefined}
        bodyPadding={
          filteredPools.length > 0 && viewMode === 'grid' && !(loading && pools === null)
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
          idBase: 'pool-view-mode',
          tableTestId: 'pool-view-table',
          cardsTestId: 'pool-view-cards',
        }}
        loading={loading && pools === null}
        loadingFallback={
          <div className={styles.loadingState} data-testid="pool-loading">
            <LoadingSpinner size={20} />
            <span>{g(lang, 'loading')}</span>
          </div>
        }
        empty={pools !== null && filteredPools.length === 0}
        emptyFallback={emptyFallback}
        pagination={{
          currentPage: filteredPools.length > 0 ? safePage : 1,
          totalPages: filteredPools.length > 0 ? totalPages : 1,
          disabled: filteredPools.length === 0,
          infoText:
            filteredPools.length > 0
              ? g(lang, 'uxPaginationInfo', {
                  start: rangeStart,
                  end: rangeEnd,
                  total: filteredPools.length,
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
          formatPageSizeOption: (size) =>
            g(lang, 'uxPaginationPageSizeOption', { count: size }),
          onPageChange: setCurrentPage,
          onPageSizeChange: (next) => {
            setPageSize(next);
            setCurrentPage(1);
          },
          jumpPrefixLabel: g(lang, 'uxPaginationJumpPrefix'),
          jumpSuffixLabel: g(lang, 'uxPaginationJumpSuffix'),
          jumpInputAriaLabel: g(lang, 'uxPaginationJumpAria'),
          testIds: {
            root: 'pool-pagination',
            info: 'pool-pagination-info',
            prev: 'pool-pagination-prev',
            next: 'pool-pagination-next',
            jumpInput: 'pool-pagination-jump',
          },
        }}
      >
        {viewMode === 'table' ? (
          <div className={styles.tableFlush} data-testid="pool-table-view">
            <table className={styles.table}>
              <thead>
                <tr>
                  <th>{g(lang, 'name')}</th>
                  <th>{g(lang, 'uxSummaryColumn')}</th>
                  <th>{g(lang, 'state')}</th>
                  <th className={styles.numeric} style={{ textAlign: 'right' }}>
                    {g(lang, 'members')}
                  </th>
                  <th style={{ textAlign: 'right' }}>{g(lang, 'actions')}</th>
                </tr>
              </thead>
              <tbody>
                {pagedPools.map((pool) => (
                  <tr
                    key={pool.id}
                    className={styles.rowInteractive}
                    data-testid={`pool-row-${pool.id}`}
                    onClick={() => openDetail(pool.id, 'rules')}
                  >
                    <td className={styles.nameCell}>
                      <button
                        type="button"
                        className={styles.linkButton}
                        data-testid={`pool-open-${pool.id}`}
                        onClick={(event) => {
                          event.stopPropagation();
                          openDetail(pool.id, 'rules');
                        }}
                      >
                        {pool.name}
                      </button>
                    </td>
                    <td className={styles.summaryCell}>
                      {formatPoolHeadlineSummary(pool, lang)}
                    </td>
                    <td>
                      <GovernanceStatePill
                        state={pool.state}
                        lang={lang}
                        testId={`pool-state-${pool.id}`}
                      />
                    </td>
                    <td
                      className={styles.numeric}
                      style={{ textAlign: 'right' }}
                      data-testid={`pool-members-${pool.id}`}
                    >
                      {`${pool.memberCount.toLocaleString(lang)} / ${MAX_POOL_MEMBERS.toLocaleString(lang)}`}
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
                          data-testid={`pool-edit-${pool.id}`}
                          onClick={() => openEdit(pool)}
                        >
                          <IconPencil size={14} />
                        </Button>
                        <DropdownMenu
                          ariaLabel={g(lang, 'uxMoreActions')}
                          triggerIcon={<IconMoreVertical size={15} />}
                          items={buildRowMenuItems(pool)}
                        />
                      </div>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        ) : (
          <div className={styles.cardGrid} data-testid="pool-card-view">
            {pagedPools.map((pool) => {
              const visibleRules = pool.rules.slice(0, MAX_VISIBLE_CARD_RULES);
              const overflow = Math.max(0, pool.rules.length - MAX_VISIBLE_CARD_RULES);
              return (
                <article
                  key={pool.id}
                  className={`${styles.resourceCard} ${styles.rowInteractive}`}
                  data-testid={`pool-card-${pool.id}`}
                  onClick={() => openDetail(pool.id, 'rules')}
                >
                  <div className={styles.resourceCardHeader}>
                    <button
                      type="button"
                      className={`${styles.linkButton} ${styles.resourceCardTitle}`}
                      data-testid={`pool-open-${pool.id}`}
                      onClick={(event) => {
                        event.stopPropagation();
                        openDetail(pool.id, 'rules');
                      }}
                    >
                      {pool.name}
                    </button>
                    <GovernanceStatePill
                      state={pool.state}
                      lang={lang}
                      testId={`pool-state-${pool.id}`}
                    />
                  </div>

                  {visibleRules.length > 0 ? (
                    <div className={styles.tagRow}>
                      {visibleRules.map((rule, index) => (
                        <span key={rule.id ?? `rule-${index}`} className={styles.tagChip}>
                          {formatQuotaRuleSentence(rule, lang)}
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
                      data-testid={`pool-members-${pool.id}`}
                    >
                      {`${g(lang, 'members')}: ${pool.memberCount.toLocaleString(lang)} / ${MAX_POOL_MEMBERS.toLocaleString(lang)}`}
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
                        data-testid={`pool-edit-${pool.id}`}
                        onClick={() => openEdit(pool)}
                      >
                        <IconPencil size={14} />
                      </Button>
                      <DropdownMenu
                        ariaLabel={g(lang, 'uxMoreActions')}
                        triggerIcon={<IconMoreVertical size={15} />}
                        items={buildRowMenuItems(pool)}
                      />
                    </div>
                  </div>
                </article>
              );
            })}
          </div>
        )}
      </WorkspaceListPanel>

      <Drawer
        open={selectedPoolId !== null}
        width={DRAWER_WIDTH.MD}
        onClose={closeDetail}
        closeDisabled={detailMutating}
        bodyRef={detailBodyRef}
        title={
          headerPool ? (
            <DrawerIdentityHeader
              icon={<IconDatabaseZap size={18} />}
              iconBoxed
              title={headerPool.name}
              metaItems={[
                <GovernanceStatePill
                  key="state"
                  state={headerPool.state}
                  lang={lang}
                  testId="pool-detail-state"
                />,
                `${g(lang, 'poolMembers')}: ${headerPool.memberCount.toLocaleString(lang)} / ${MAX_POOL_MEMBERS.toLocaleString(lang)}`,
                `${g(lang, 'updated')}: ${formatTimestampCompact(headerPool.updatedAtMs, lang)}`,
              ]}
            />
          ) : (
            <DrawerIdentityHeader
              icon={<IconDatabaseZap size={18} />}
              iconBoxed
              title={g(lang, 'poolDetailTitle')}
            />
          )
        }
        footer={detailFooter}
      >
        <DrawerBodyShell
          testId="pool-detail-drawer"
          ariaBusy={detailLoading}
          tabs={
            detailSubView === 'none' && headerPool ? (
              <DrawerTabBar<PoolDetailTab>
                idBase="pool-detail"
                ariaLabel={g(lang, 'poolDetailTitle')}
                items={detailTabItems}
                activeTab={detailTab}
                onChange={setDetailTab}
                scrollContainerRef={detailBodyRef}
              />
            ) : undefined
          }
        >
          <DrawerViewport>
            {detailLoading && !activeDetail ? (
              <div className={styles.loadingState} data-testid="pool-detail-loading">
                <LoadingSpinner size={20} />
                <span>{g(lang, 'loading')}</span>
              </div>
            ) : detailError && !activeDetail ? (
              <DrawerNotice
                tone="danger"
                icon={<IconTriangleAlert size={16} />}
                testId="pool-detail-load-error"
                action={
                  <Button
                    type="button"
                    variant="secondary"
                    size="sm"
                    data-testid="pool-detail-retry"
                    onClick={retryDetail}
                  >
                    {g(lang, 'retry')}
                  </Button>
                }
              >
                {detailError}
              </DrawerNotice>
            ) : activeDetail ? (
              detailSubView === 'confirm_disable' ? (
                <div className={styles.subViewStack} data-testid="pool-detail-disable-subview">
                  <DrawerSubViewHeader
                    backLabel={g(lang, 'back')}
                    backDisabled={detailStateBusy}
                    onBack={() => {
                      setDetailSubView('none');
                      setDetailActionError(null);
                      setDetailConflict(false);
                    }}
                    title={g(lang, 'uxDisablePoolTitle')}
                  />
                  <DrawerNotice tone="warning" icon={<IconTriangleAlert size={16} />}>
                    {g(lang, 'uxDisablePoolImpactDesc', {
                      name: activeDetail.name,
                      count: activeDetail.memberCount,
                    })}
                  </DrawerNotice>
                  {detailActionError ? (
                    <DrawerNotice
                      tone="danger"
                      icon={<IconTriangleAlert size={16} />}
                      action={
                        detailConflict ? (
                          <Button
                            type="button"
                            variant="secondary"
                            size="sm"
                            onClick={() => {
                              setDetailConflict(false);
                              setDetailActionError(null);
                              retryDetail();
                              void loadPools();
                            }}
                          >
                            {g(lang, 'refresh')}
                          </Button>
                        ) : undefined
                      }
                    >
                      {detailActionError}
                    </DrawerNotice>
                  ) : null}
                </div>
              ) : detailSubView === 'confirm_delete' ? (
                <div className={styles.subViewStack} data-testid="pool-detail-delete-subview">
                  <DrawerSubViewHeader
                    backLabel={g(lang, 'back')}
                    backDisabled={detailDeleteBusy}
                    onBack={() => {
                      setDetailSubView('none');
                      setDetailActionError(null);
                      setDetailConflict(false);
                      setDetailDeleteBlocked(false);
                    }}
                    title={g(lang, 'uxDeletePoolSubViewTitle')}
                  />
                  {activeDetail.memberCount > 0 || detailDeleteBlocked ? (
                    <DrawerNotice
                      tone="warning"
                      icon={<IconTriangleAlert size={16} />}
                      title={
                        activeDetail.memberCount > 0
                          ? g(lang, 'poolDeleteGuardMembers', {
                              count: activeDetail.memberCount,
                            })
                          : g(lang, 'errorPoolInUse')
                      }
                    >
                      {g(lang, 'poolDeleteHelp')}
                    </DrawerNotice>
                  ) : (
                    <DrawerNotice
                      tone="danger"
                      icon={<IconTriangleAlert size={16} />}
                      title={g(lang, 'uxDeletePoolNamed', { name: activeDetail.name })}
                    >
                      <p>{g(lang, 'poolDeleteGuardReady')}</p>
                      <p>{g(lang, 'uxDeleteAuditNote')}</p>
                    </DrawerNotice>
                  )}
                  {detailActionError ? (
                    <DrawerNotice
                      tone="danger"
                      icon={<IconTriangleAlert size={16} />}
                      action={
                        detailConflict ? (
                          <Button
                            type="button"
                            variant="secondary"
                            size="sm"
                            onClick={() => {
                              setDetailConflict(false);
                              setDetailActionError(null);
                              retryDetail();
                              void loadPools();
                            }}
                          >
                            {g(lang, 'refresh')}
                          </Button>
                        ) : undefined
                      }
                    >
                      {detailActionError}
                    </DrawerNotice>
                  ) : null}
                </div>
              ) : detailSubView === 'confirm_remove_member' && removeTargetId ? (
                <div
                  className={styles.subViewStack}
                  data-testid="pool-detail-remove-member-subview"
                >
                  <DrawerSubViewHeader
                    backLabel={g(lang, 'back')}
                    backDisabled={isSelectedMemberBusy}
                    onBack={() => {
                      setDetailSubView('none');
                      setRemoveTargetId(null);
                      setDetailActionError(null);
                    }}
                    title={g(lang, 'poolRemoveMember')}
                  />
                  <DrawerNotice
                    tone="warning"
                    icon={<IconTriangleAlert size={16} />}
                    title={g(lang, 'poolRemoveMemberConfirm')}
                  >
                    {g(lang, 'uxRemoveMemberTarget', { name: keyLabel(removeTargetId) })}
                  </DrawerNotice>
                  <DrawerSectionCard>
                    <DrawerDefinitionList>
                      <DrawerDlRow label={g(lang, 'poolMemberName')}>
                        <span>{keyLabel(removeTargetId)}</span>
                      </DrawerDlRow>
                      {keyById.get(removeTargetId)?.maskedPreview ? (
                        <DrawerDlRow label={g(lang, 'maskedKey')}>
                          <span className={styles.mono}>
                            {keyById.get(removeTargetId)?.maskedPreview}
                          </span>
                        </DrawerDlRow>
                      ) : null}
                    </DrawerDefinitionList>
                  </DrawerSectionCard>
                  {detailActionError ? (
                    <DrawerNotice tone="danger" icon={<IconTriangleAlert size={16} />}>
                      {detailActionError}
                    </DrawerNotice>
                  ) : null}
                </div>
              ) : (
                <>
                  {detailActionError ? (
                    <DrawerNotice
                      tone="danger"
                      icon={<IconTriangleAlert size={16} />}
                      testId="pool-detail-action-error"
                      action={
                        detailConflict ? (
                          <Button
                            type="button"
                            variant="secondary"
                            size="sm"
                            onClick={() => {
                              setDetailConflict(false);
                              setDetailActionError(null);
                              retryDetail();
                              void loadPools();
                            }}
                          >
                            {g(lang, 'refresh')}
                          </Button>
                        ) : (
                          <Button
                            type="button"
                            variant="ghost"
                            size="sm"
                            onClick={() => setDetailActionError(null)}
                          >
                            {g(lang, 'close')}
                          </Button>
                        )
                      }
                    >
                      {detailActionError}
                    </DrawerNotice>
                  ) : null}

                  {detailError ? (
                    <DrawerNotice
                      tone="danger"
                      icon={<IconTriangleAlert size={16} />}
                      action={
                        <Button
                          type="button"
                          variant="secondary"
                          size="sm"
                          onClick={retryDetail}
                        >
                          {g(lang, 'retry')}
                        </Button>
                      }
                    >
                      {detailError}
                    </DrawerNotice>
                  ) : null}

                  {activeDetail.state === 'disabled' ? (
                    <DrawerNotice tone="warning" icon={<IconTriangleAlert size={16} />}>
                      {g(lang, 'poolStateDisabledNote')}
                    </DrawerNotice>
                  ) : null}

                  <DrawerTabPanel
                    id="pool-detail-panel-rules"
                    labelledBy="pool-detail-tab-rules"
                    hidden={detailTab !== 'rules'}
                    testId="pool-detail-rules-tab"
                  >
                    <DrawerSectionCard title={g(lang, 'poolRules')}>
                      {activeDetail.rules.length === 0 ? (
                        <p className={styles.fieldHint}>{g(lang, 'uxNoRulesSummary')}</p>
                      ) : (
                        <div className={styles.settingsList}>
                          {activeDetail.rules.map((rule, index) => (
                            <div
                              key={rule.id ?? `rule-${index}`}
                              className={styles.settingsRow}
                              data-testid={`pool-detail-rule-${index}`}
                            >
                              <div className={styles.subViewStack}>
                                <div className={styles.inlineActions}>
                                  <RuleIntentBadge
                                    rule={rule}
                                    lang={lang}
                                    testId={`pool-detail-rule-badge-${index}`}
                                  />
                                  {rule.modelSelector ? (
                                    <span className={styles.tagChip}>
                                      {g(lang, 'uxRuleModelScoped', {
                                        model: rule.modelSelector,
                                      })}
                                    </span>
                                  ) : null}
                                </div>
                                <span>{formatQuotaRuleSentence(rule, lang)}</span>
                              </div>
                            </div>
                          ))}
                        </div>
                      )}
                    </DrawerSectionCard>

                    <DrawerSectionCard title={g(lang, 'details')}>
                      <DrawerDefinitionList>
                        <DrawerDlRow
                          label={g(lang, 'uxPoolIdLabel')}
                          mono
                          valueTestId="pool-detail-id"
                          onCopy={() => void handleCopyPoolId()}
                          copied={copiedId}
                          copyAriaLabel={g(lang, copiedId ? 'uxCopied' : 'uxCopyId')}
                          copyTitle={g(lang, copiedId ? 'uxCopied' : 'uxCopyId')}
                          copyTestId="pool-detail-copy-id"
                        >
                          {activeDetail.id}
                        </DrawerDlRow>
                        <DrawerDlRow label={g(lang, 'created')}>
                          <span>{formatTimestampCompact(activeDetail.createdAtMs, lang)}</span>
                        </DrawerDlRow>
                        <DrawerDlRow label={g(lang, 'updated')}>
                          <span>{formatTimestampCompact(activeDetail.updatedAtMs, lang)}</span>
                        </DrawerDlRow>
                        <DrawerDlRow label={g(lang, 'revision')}>
                          <span className={styles.numeric}>{`v${activeDetail.revision}`}</span>
                        </DrawerDlRow>
                      </DrawerDefinitionList>
                    </DrawerSectionCard>
                  </DrawerTabPanel>

                  <DrawerTabPanel
                    id="pool-detail-panel-members"
                    labelledBy="pool-detail-tab-members"
                    hidden={detailTab !== 'members'}
                    testId="pool-detail-members-tab"
                  >
                    <DrawerSectionCard
                      title={g(lang, 'poolMembers')}
                      hint={g(lang, 'uxPoolCapacitySummary', {
                        count: activeDetail.memberCount.toLocaleString(lang),
                        max: MAX_POOL_MEMBERS.toLocaleString(lang),
                        pools: MAX_POOLS_PER_KEY,
                      })}
                    >
                      {keysError ? (
                        <div style={{ marginBottom: 14 }}>
                          <DrawerNotice
                            tone="danger"
                            icon={<IconTriangleAlert size={16} />}
                            title={g(lang, 'uxPoolKeysLoadError')}
                            testId="pool-keys-load-error"
                            action={
                              <Button
                                type="button"
                                variant="secondary"
                                size="sm"
                                loading={keysLoading}
                                data-testid="pool-keys-retry-btn"
                                onClick={() => void loadKeys()}
                              >
                                {g(lang, 'retry')}
                              </Button>
                            }
                          >
                            {keysError}
                          </DrawerNotice>
                        </div>
                      ) : null}
                      {!readOnly ? (
                        <div className={styles.inlineActions} style={{ marginBottom: 14 }}>
                          <div style={{ flex: '1 1 220px', minWidth: 0 }} data-testid="pool-add-member-select">
                            <Select
                              size="sm"
                              value={addMemberKeyId}
                              options={availableKeyOptions}
                              placeholder={g(lang, 'poolAddMemberSelect')}
                              ariaLabel={g(lang, 'poolAddMemberSelect')}
                              disabled={
                                detailLoading ||
                                isSelectedMemberBusy ||
                                availableKeyOptions.length === 0 ||
                                activeDetail.memberCount >= MAX_POOL_MEMBERS
                              }
                              onChange={setAddMemberKeyId}
                            />
                          </div>
                          <Button
                            type="button"
                            variant="primary"
                            size="sm"
                            loading={isSelectedMemberBusy && memberBusy?.keyId === addMemberKeyId}
                            disabled={
                              !addMemberKeyId ||
                              detailLoading ||
                              isSelectedMemberBusy ||
                              activeDetail.memberCount >= MAX_POOL_MEMBERS
                            }
                            data-testid="pool-add-member-btn"
                            onClick={() => void handleAddMember()}
                          >
                            <IconPlus size={14} />
                            <span>{g(lang, 'poolAddMember')}</span>
                          </Button>
                        </div>
                      ) : null}

                      {(activeDetail.memberIds ?? []).length === 0 ? (
                        <DrawerEmptyBox testId="pool-members-empty">
                          {g(lang, 'poolNoMembers')}
                        </DrawerEmptyBox>
                      ) : (
                        <div className={styles.settingsList} data-testid="pool-members-list">
                          {(activeDetail.memberIds ?? []).map((memberId) => {
                            const record = keyById.get(memberId);
                            const displayName = keyLabel(memberId);
                            return (
                              <div
                                key={memberId}
                                className={styles.settingsRow}
                                data-testid={`pool-member-${memberId}`}
                              >
                                <div className={styles.subViewStack} style={{ gap: 4, minWidth: 0 }}>
                                  {onNavigateToKey ? (
                                    <button
                                      type="button"
                                      className={styles.linkButton}
                                      data-testid={`pool-member-jump-${memberId}`}
                                      aria-label={`${g(lang, 'uxOpenKeyDetails')}: ${displayName}`}
                                      onClick={() => onNavigateToKey(memberId)}
                                    >
                                      <span>{displayName}</span>
                                      <IconExternalLink size={13} />
                                    </button>
                                  ) : (
                                    <span style={{ fontWeight: 600 }}>{displayName}</span>
                                  )}
                                  {record?.maskedPreview ? (
                                    <span className={`${styles.mono} ${styles.fieldHint}`}>
                                      {record.maskedPreview}
                                    </span>
                                  ) : (
                                    <span className={`${styles.mono} ${styles.fieldHint}`}>
                                      {memberId}
                                    </span>
                                  )}
                                </div>
                                {!readOnly ? (
                                  <Button
                                    type="button"
                                    variant="ghost"
                                    size="xs"
                                    disabled={detailLoading || isSelectedMemberBusy}
                                    data-testid={`pool-remove-member-${memberId}`}
                                    onClick={() => {
                                      setDetailActionError(null);
                                      setRemoveTargetId(memberId);
                                      setDetailSubView('confirm_remove_member');
                                    }}
                                  >
                                    <IconTrash2 size={14} />
                                    <span>{g(lang, 'poolRemoveMember')}</span>
                                  </Button>
                                ) : null}
                              </div>
                            );
                          })}
                        </div>
                      )}
                    </DrawerSectionCard>
                  </DrawerTabPanel>
                </>
              )
            ) : null}
          </DrawerViewport>
        </DrawerBodyShell>
      </Drawer>

      <Drawer
        open={editorOpen}
        width={DRAWER_WIDTH.MD}
        onClose={closeEditor}
        closeDisabled={editorSaving}
        bodyRef={editorBodyRef}
        title={
          <DrawerIdentityHeader
            icon={<IconDatabaseZap size={18} />}
            iconBoxed
            title={
              editorState.mode === 'edit' ? g(lang, 'poolEditTitle') : g(lang, 'poolCreateTitle')
            }
            metaItems={
              editorState.mode === 'edit' && editorState.pool
                ? [
                    editorState.pool.name,
                    g(lang, 'revisionShort', { revision: editorState.pool.revision }),
                  ]
                : []
            }
          />
        }
        footer={editorFooter}
      >
        <DrawerBodyShell testId="pool-editor-drawer">
          <DrawerViewport>
            <form
              id={editorFormId}
              className={styles.subViewStack}
              noValidate
              onSubmit={(event) => void submitEditor(event)}
            >
              {editorConflict ? (
                <DrawerNotice
                  tone="danger"
                  icon={<IconTriangleAlert size={16} />}
                  testId="pool-editor-conflict-notice"
                  action={
                    <Button
                      type="button"
                      variant="secondary"
                      size="sm"
                      onClick={() => {
                        setEditorConflict(false);
                        setEditorSubmitError(null);
                        setEditorOpen(false);
                        void loadPools();
                        if (editorState.pool && selectedPoolIdRef.current === editorState.pool.id) {
                          void loadDetail(editorState.pool.id);
                        }
                      }}
                    >
                      {g(lang, 'refresh')}
                    </Button>
                  }
                >
                  {g(lang, 'errorRevisionConflict')}
                </DrawerNotice>
              ) : editorSubmitError ? (
                <DrawerNotice
                  tone="danger"
                  icon={<IconTriangleAlert size={16} />}
                  testId="pool-editor-error"
                >
                  {editorSubmitError}
                </DrawerNotice>
              ) : null}

              <DrawerSectionCard>
                <div className={styles.subViewStack}>
                  <Input
                    required
                    label={g(lang, 'name')}
                    placeholder={g(lang, 'poolNamePlaceholder')}
                    maxLength={MAX_POOL_NAME_LENGTH}
                    value={editorState.name}
                    disabled={readOnly || editorSaving}
                    error={editorFieldErrors.name}
                    data-testid="pool-name-input"
                    onChange={(event) => {
                      const nextName = event.target.value;
                      setEditorState((prev) => ({ ...prev, name: nextName }));
                      if (editorFieldErrors.name) {
                        setEditorFieldErrors((prev) => {
                          const next = { ...prev };
                          delete next.name;
                          return next;
                        });
                      }
                    }}
                  />
                  <p className={styles.fieldHint}>{g(lang, 'poolLimitNote')}</p>
                </div>
              </DrawerSectionCard>

              <DrawerSectionCard title={g(lang, 'poolRules')}>
                <QuotaRuleBuilder
                  scope="pool"
                  rules={editorState.rules}
                  onChange={(nextRules) =>
                    setEditorState((prev) => ({ ...prev, rules: nextRules }))
                  }
                  disabled={readOnly || editorSaving}
                  lang={lang}
                  errors={editorFieldErrors}
                  testIdPrefix="pool-rule"
                />
              </DrawerSectionCard>
            </form>
          </DrawerViewport>
        </DrawerBodyShell>
      </Drawer>

      <Modal
        open={Boolean(disableTarget)}
        width={480}
        closeDisabled={disableBusy}
        title={g(lang, 'uxDisablePoolTitle')}
        onClose={() => {
          if (!disableBusy) {
            setDisableTarget(null);
            setDisableError(null);
          }
        }}
        footer={
          disableTarget ? (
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
                disabled={readOnly}
                data-testid="pool-disable-confirm"
                onClick={() => void confirmListDisable()}
              >
                {g(lang, 'poolStateDeactivate')}
              </Button>
            </div>
          ) : undefined
        }
      >
        {disableTarget ? (
          <div className={styles.subViewStack} data-testid="pool-disable-modal">
            <DrawerNotice tone="warning" icon={<IconTriangleAlert size={16} />}>
              {g(lang, 'uxDisablePoolImpactDesc', {
                name: disableTarget.name,
                count: disableTarget.memberCount,
              })}
            </DrawerNotice>
            {disableError ? (
              <DrawerNotice
                tone="danger"
                icon={<IconTriangleAlert size={16} />}
                testId="pool-disable-error"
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
        closeDisabled={deleteBusy}
        title={g(lang, 'poolDeleteTitle')}
        onClose={() => {
          if (!deleteBusy) {
            setDeleteTarget(null);
            setDeleteError(null);
          }
        }}
        footer={
          deleteTarget ? (
            <div className={styles.inlineActions}>
              <Button
                type="button"
                variant="ghost"
                size="sm"
                disabled={deleteBusy}
                onClick={() => {
                  setDeleteTarget(null);
                  setDeleteError(null);
                }}
              >
                {g(lang, 'cancel')}
              </Button>
              {deleteTarget.blocked || deleteTarget.pool.memberCount > 0 ? (
                <Button
                  type="button"
                  variant="primary"
                  size="sm"
                  data-testid="pool-delete-open-members"
                  onClick={() => {
                    const targetPool = deleteTarget.pool;
                    setDeleteTarget(null);
                    setDeleteError(null);
                    openDetail(targetPool.id, 'members');
                  }}
                >
                  {g(lang, 'uxOpenMembers')}
                </Button>
              ) : (
                <Button
                  type="button"
                  variant="danger"
                  size="sm"
                  loading={deleteBusy}
                  disabled={readOnly || deleteTarget.pool.memberCount > 0}
                  data-testid="pool-delete-confirm"
                  onClick={() => void confirmListDelete()}
                >
                  {g(lang, 'delete')}
                </Button>
              )}
            </div>
          ) : undefined
        }
      >
        {deleteTarget ? (
          <div className={styles.subViewStack} data-testid="pool-delete-modal">
            {deleteTarget.blocked || deleteTarget.pool.memberCount > 0 ? (
              <DrawerNotice
                tone="warning"
                icon={<IconTriangleAlert size={16} />}
                testId="pool-delete-guard"
                title={
                  deleteTarget.pool.memberCount > 0
                    ? g(lang, 'poolDeleteGuardMembers', {
                        count: deleteTarget.pool.memberCount,
                      })
                    : g(lang, 'errorPoolInUse')
                }
              >
                {g(lang, 'poolDeleteHelp')}
              </DrawerNotice>
            ) : (
              <DrawerNotice
                tone="danger"
                icon={<IconTriangleAlert size={16} />}
                testId="pool-delete-guard"
                title={g(lang, 'uxDeletePoolNamed', { name: deleteTarget.pool.name })}
              >
                <p>{g(lang, 'poolDeleteGuardReady')}</p>
                <p>{g(lang, 'uxDeleteAuditNote')}</p>
              </DrawerNotice>
            )}
            {deleteError ? (
              <DrawerNotice
                tone="danger"
                icon={<IconTriangleAlert size={16} />}
                testId="pool-delete-error"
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
