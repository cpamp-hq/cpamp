import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { useLocation, useNavigate } from 'react-router-dom';
import { PageControlBar } from '@/components/common/PageControlBar';
import { DrawerNotice } from '@/components/common/WorkspaceDrawer';
import { Button } from '@/components/ui/Button';
import { EmptyState } from '@/components/ui/EmptyState';
import { Input } from '@/components/ui/Input';
import { SegmentedTabs } from '@/components/ui/SegmentedTabs';
import { Skeleton } from '@/components/ui/Skeleton';
import { SortControl, type SortDirection } from '@/components/ui/SortControl';
import {
  IconInfo,
  IconPlus,
  IconRefreshCw,
  IconSearch,
  IconTriangleAlert,
} from '@/components/ui/icons';
import { useHeaderRefresh } from '@/hooks/useHeaderRefresh';
import { governanceText } from '@/i18n/governanceWorkspace';
import { useNotificationStore } from '@/stores';
import { useFullWebLanguage } from '../useFullWebLanguage';
import type { Key } from '../freshKeyMetadata';
import type { FullWebCredential, PublicApiClient } from '../publicApi';
import {
  createGovernanceApi,
  deriveGovernanceCapability,
  formatGovernanceError,
  type GlobalConfigView,
  type GovernanceStatusView,
  type PolicyView,
  type PoolView,
  type UsageWatermarkView,
} from '../governanceApi';
import { PoliciesTab, type PolicySortKey, type PolicyStateFilter } from './PoliciesTab';
import { PolicyDetailDrawer, type PolicyDetailTab } from './PolicyDetailDrawer';
import { PolicyEditorDrawer, type PolicyEditorMode } from './PolicyEditorDrawer';
import { PoolsTab, type PoolSortKey, type PoolStateFilter } from './PoolsTab';
import { PoolDetailDrawer, PoolEditorDrawer, type PoolDetailTab, type PoolEditorMode } from './PoolDrawers';
import {
  GlobalProtectionTab,
  type GlobalProtectionTabHandle,
} from './GlobalProtectionTab';
import styles from './governance.module.scss';

export type GovernanceWorkspaceTab = 'policies' | 'pools' | 'global';

export interface GovernanceWorkspacePageProps {
  client: PublicApiClient;
  credential: FullWebCredential | string;
  onUnauthorized: () => void;
  visible?: boolean;
  reloadToken?: number;
  onDirtyChange?: (dirty: boolean) => void;
}

function parseTabParam(search: string): GovernanceWorkspaceTab | null {
  const params = new URLSearchParams(search);
  const raw = params.get('tab');
  if (raw === 'policies' || raw === 'pools' || raw === 'global') return raw;
  if (params.get('pool')) return 'pools';
  if (params.get('policy')) return 'policies';
  return null;
}

function formatWatermarkNotice(watermark: UsageWatermarkView | undefined, lang: string): string | null {
  if (!watermark || watermark.state === 'current') return null;
  switch (watermark.state) {
    case 'lagging':
      return governanceText(lang, 'watermarkLagging');
    case 'warming':
      return governanceText(lang, 'watermarkWarming');
    case 'disconnected':
      return governanceText(lang, 'watermarkDisconnected');
    case 'gap':
      return governanceText(lang, 'watermarkGap');
    default:
      return governanceText(lang, 'watermarkUnknown');
  }
}

export function GovernanceWorkspacePage({
  client,
  credential,
  onUnauthorized,
  visible = true,
  reloadToken = 0,
  onDirtyChange,
}: GovernanceWorkspacePageProps) {
  const lang = useFullWebLanguage();
  const location = useLocation();
  const navigate = useNavigate();
  const showConfirmation = useNotificationStore((s) => s.showConfirmation);
  const showNotification = useNotificationStore((s) => s.showNotification);

  const resolvedCredential = useMemo<FullWebCredential>(
    () => (typeof credential === 'string' ? { kind: 'admin', value: credential } : credential),
    [credential]
  );
  const api = useMemo(
    () => createGovernanceApi(client, resolvedCredential),
    [client, resolvedCredential]
  );

  const [activeTab, setActiveTab] = useState<GovernanceWorkspaceTab>(
    () => parseTabParam(location.search) ?? 'policies'
  );

  // Unified filter / search / sort bar state (lives in PageControlBar toolbar matching API Keys)
  const [policyFilter, setPolicyFilter] = useState<PolicyStateFilter>('all');
  const [policySearch, setPolicySearch] = useState('');
  const [policySortKey, setPolicySortKey] = useState<PolicySortKey>('updated');
  const [policySortDir, setPolicySortDir] = useState<SortDirection>('desc');

  const [poolFilter, setPoolFilter] = useState<PoolStateFilter>('all');
  const [poolSearch, setPoolSearch] = useState('');
  const [poolSortKey, setPoolSortKey] = useState<PoolSortKey>('updated');
  const [poolSortDir, setPoolSortDir] = useState<SortDirection>('desc');

  // Capability & status (keep last-known-good status mounted on transient refresh errors)
  const [status, setStatus] = useState<GovernanceStatusView | null>(null);
  const [statusError, setStatusError] = useState<unknown>(null);
  const [statusRefreshError, setStatusRefreshError] = useState<string | null>(null);
  const [statusLoading, setStatusLoading] = useState(false);

  // Per-tab atomic snapshots (keep last-known-good visible on refresh!)
  const [policies, setPolicies] = useState<PolicyView[] | null>(null);
  const [policiesLoading, setPoliciesLoading] = useState(false);
  const [policiesError, setPoliciesError] = useState<string | null>(null);

  const [pools, setPools] = useState<PoolView[] | null>(null);
  const [poolsLoading, setPoolsLoading] = useState(false);
  const [poolsError, setPoolsError] = useState<string | null>(null);

  const [globalConfig, setGlobalConfig] = useState<GlobalConfigView | null>(null);
  const [globalLoading, setGlobalLoading] = useState(false);
  const [globalError, setGlobalError] = useState<string | null>(null);

  // Available keys for Pool Member picker (loaded lazily when Pools tab is opened)
  const [availableKeys, setAvailableKeys] = useState<Key[] | null>(null);
  const [keysLoading, setKeysLoading] = useState(false);
  const [keysError, setKeysError] = useState<string | null>(null);

  // Drawers & mutation states
  const [mutatingId, setMutatingId] = useState<string | null>(null);
  const [inspectedPolicyId, setInspectedPolicyId] = useState<string | null>(null);
  const [inspectedPolicyTab, setInspectedPolicyTab] = useState<PolicyDetailTab>('overview');
  const [policyEditor, setPolicyEditor] = useState<PolicyEditorMode | null>(null);

  const [inspectedPoolId, setInspectedPoolId] = useState<string | null>(null);
  const [inspectedPoolTab, setInspectedPoolTab] = useState<PoolDetailTab>('members');
  const [poolEditor, setPoolEditor] = useState<PoolEditorMode | null>(null);

  // Dirty tracking across editors + global config
  const globalTabRef = useRef<GlobalProtectionTabHandle | null>(null);
  const [globalDirty, setGlobalDirty] = useState(false);
  const [globalSaving, setGlobalSaving] = useState(false);
  const dirtyFlagsRef = useRef({ policyEditor: false, poolEditor: false, global: false });
  const syncDirty = useCallback(
    (part: 'policyEditor' | 'poolEditor' | 'global', dirty: boolean) => {
      if (part === 'global') {
        setGlobalDirty(dirty);
      }
      if (dirtyFlagsRef.current[part] === dirty) return;
      dirtyFlagsRef.current[part] = dirty;
      onDirtyChange?.(
        dirtyFlagsRef.current.policyEditor ||
          dirtyFlagsRef.current.poolEditor ||
          dirtyFlagsRef.current.global
      );
    },
    [onDirtyChange]
  );

  // Monotonic request sequence counters per domain to discard stale/out-of-order responses
  const statusSeqRef = useRef(0);
  const policiesSeqRef = useRef(0);
  const poolsSeqRef = useRef(0);
  const globalSeqRef = useRef(0);
  const keysSeqRef = useRef(0);
  const scopeEpochRef = useRef(0);
  const policiesPrefetchedRef = useRef(false);
  const poolsPrefetchedRef = useRef(false);
  const statusRef = useRef<GovernanceStatusView | null>(null);
  statusRef.current = status;

  // Reset snapshots when client/credential scope changes
  useEffect(() => {
    scopeEpochRef.current += 1;
    statusSeqRef.current += 1;
    policiesSeqRef.current += 1;
    poolsSeqRef.current += 1;
    globalSeqRef.current += 1;
    keysSeqRef.current += 1;
    policiesPrefetchedRef.current = false;
    poolsPrefetchedRef.current = false;
    setStatus(null);
    setStatusError(null);
    setStatusRefreshError(null);
    setPolicies(null);
    setPoliciesError(null);
    setPools(null);
    setPoolsError(null);
    setGlobalConfig(null);
    setGlobalError(null);
    setAvailableKeys(null);
    setKeysError(null);
    setInspectedPolicyId(null);
    setPolicyEditor(null);
    setInspectedPoolId(null);
    setPoolEditor(null);
  }, [api]);

  // Honor URL query deep-links without opening two drawers or silently dropping dirty Global drafts.
  useEffect(() => {
    if (!visible) return;
    const requestedTab = parseTabParam(location.search);
    if (requestedTab && requestedTab !== activeTab) {
      if (activeTab === 'global' && dirtyFlagsRef.current.global) {
        showConfirmation({
          title: governanceText(lang, 'discardTabSwitchTitle'),
          message: governanceText(lang, 'discardTabSwitchMsg'),
          confirmText: governanceText(lang, 'discardChangesConfirm'),
          cancelText: governanceText(lang, 'keepEditing'),
          variant: 'danger',
          onConfirm: () => {
            syncDirty('global', false);
            setActiveTab(requestedTab);
          },
          onCancel: () => {
            navigate(`${location.pathname}?tab=global`, { replace: true });
          },
        });
      } else {
        setActiveTab(requestedTab);
      }
    }
    const params = new URLSearchParams(location.search);
    const policyParam = params.get('policy');
    const poolParam = params.get('pool');
    if (policyParam) {
      const openPolicyDeepLink = () => {
        setInspectedPoolId(null);
        setPoolEditor(null);
        setInspectedPolicyId(policyParam);
        setInspectedPolicyTab('overview');
      };
      if (dirtyFlagsRef.current.poolEditor || dirtyFlagsRef.current.policyEditor) {
        showConfirmation({
          title: governanceText(lang, 'discardChangesTitle'),
          message: governanceText(lang, 'discardChangesMsg'),
          confirmText: governanceText(lang, 'discardChangesConfirm'),
          cancelText: governanceText(lang, 'keepEditing'),
          variant: 'danger',
          onConfirm: () => {
            syncDirty('poolEditor', false);
            syncDirty('policyEditor', false);
            setPolicyEditor(null);
            openPolicyDeepLink();
          },
          onCancel: () => {
            clearDeepLinkParams();
          },
        });
      } else {
        openPolicyDeepLink();
      }
    } else if (poolParam) {
      const openPoolDeepLink = () => {
        setInspectedPolicyId(null);
        setPolicyEditor(null);
        setInspectedPoolId(poolParam);
        setInspectedPoolTab('members');
      };
      if (dirtyFlagsRef.current.policyEditor || dirtyFlagsRef.current.poolEditor) {
        showConfirmation({
          title: governanceText(lang, 'discardChangesTitle'),
          message: governanceText(lang, 'discardChangesMsg'),
          confirmText: governanceText(lang, 'discardChangesConfirm'),
          cancelText: governanceText(lang, 'keepEditing'),
          variant: 'danger',
          onConfirm: () => {
            syncDirty('policyEditor', false);
            syncDirty('poolEditor', false);
            setPoolEditor(null);
            openPoolDeepLink();
          },
          onCancel: () => {
            clearDeepLinkParams();
          },
        });
      } else {
        openPoolDeepLink();
      }
    }
  }, [visible, location.search]); // eslint-disable-line react-hooks/exhaustive-deps

  const clearDeepLinkParams = useCallback(() => {
    if (!location.search) return;
    const params = new URLSearchParams(location.search);
    if (!params.has('policy') && !params.has('pool')) return;
    params.delete('policy');
    params.delete('pool');
    const nextSearch = params.toString();
    navigate(`${location.pathname}${nextSearch ? `?${nextSearch}` : ''}`, { replace: true });
  }, [location.pathname, location.search, navigate]);

  const handleAuthOrError = useCallback(
    (err: unknown): string | null => {
      if (err && typeof err === 'object' && 'kind' in err && err.kind === 'authentication') {
        onUnauthorized();
        return null;
      }
      return formatGovernanceError(err, lang);
    },
    [lang, onUnauthorized]
  );

  const loadStatus = useCallback(
    async (expectedEpoch?: number) => {
      const epoch = expectedEpoch ?? scopeEpochRef.current;
      if (epoch !== scopeEpochRef.current) return null;
      const seq = ++statusSeqRef.current;
      setStatusLoading(true);
      try {
        const next = await api.getStatus();
        if (seq !== statusSeqRef.current || epoch !== scopeEpochRef.current) return null;
        setStatus(next);
        setStatusError(null);
        setStatusRefreshError(null);
        return next;
      } catch (err: unknown) {
        if (seq !== statusSeqRef.current || epoch !== scopeEpochRef.current) return null;
        if (err && typeof err === 'object' && 'kind' in err && err.kind === 'authentication') {
          onUnauthorized();
          return null;
        }
        // Preserve last-known-good status & dirty forms on transient status refresh failures.
        if (statusRef.current !== null) {
          setStatusRefreshError(formatGovernanceError(err, lang));
        } else {
          setStatusError(err);
        }
        return null;
      } finally {
        if (seq === statusSeqRef.current && epoch === scopeEpochRef.current) {
          setStatusLoading(false);
        }
      }
    },
    [api, lang, onUnauthorized]
  );

  const loadPolicies = useCallback(
    async (expectedEpoch?: number) => {
      const epoch = expectedEpoch ?? scopeEpochRef.current;
      if (epoch !== scopeEpochRef.current) return;
      const seq = ++policiesSeqRef.current;
      setPoliciesLoading(true);
      setPoliciesError(null);
      try {
        const list = await api.listPolicies();
        if (seq !== policiesSeqRef.current || epoch !== scopeEpochRef.current) return;
        setPolicies(list);
      } catch (err: unknown) {
        if (seq !== policiesSeqRef.current || epoch !== scopeEpochRef.current) return;
        const msg = handleAuthOrError(err);
        if (msg) setPoliciesError(msg);
      } finally {
        if (seq === policiesSeqRef.current && epoch === scopeEpochRef.current) {
          setPoliciesLoading(false);
        }
      }
    },
    [api, handleAuthOrError]
  );

  const loadPools = useCallback(
    async (expectedEpoch?: number) => {
      const epoch = expectedEpoch ?? scopeEpochRef.current;
      if (epoch !== scopeEpochRef.current) return;
      const seq = ++poolsSeqRef.current;
      setPoolsLoading(true);
      setPoolsError(null);
      try {
        const list = await api.listPools();
        if (seq !== poolsSeqRef.current || epoch !== scopeEpochRef.current) return;
        setPools(list);
      } catch (err: unknown) {
        if (seq !== poolsSeqRef.current || epoch !== scopeEpochRef.current) return;
        const msg = handleAuthOrError(err);
        if (msg) setPoolsError(msg);
      } finally {
        if (seq === poolsSeqRef.current && epoch === scopeEpochRef.current) {
          setPoolsLoading(false);
        }
      }
    },
    [api, handleAuthOrError]
  );

  const loadAvailableKeys = useCallback(
    async (expectedEpoch?: number) => {
      const epoch = expectedEpoch ?? scopeEpochRef.current;
      if (epoch !== scopeEpochRef.current) return;
      const seq = ++keysSeqRef.current;
      setKeysLoading(true);
      setKeysError(null);
      try {
        const res = await client.get<{ keys?: Key[] }>('api-keys', resolvedCredential);
        if (seq !== keysSeqRef.current || epoch !== scopeEpochRef.current) return;
        setAvailableKeys(Array.isArray(res?.keys) ? res.keys : []);
      } catch (err: unknown) {
        if (seq === keysSeqRef.current && epoch === scopeEpochRef.current) {
          setKeysError(formatGovernanceError(err, lang));
        }
      } finally {
        if (seq === keysSeqRef.current && epoch === scopeEpochRef.current) {
          setKeysLoading(false);
        }
      }
    },
    [client, lang, resolvedCredential]
  );

  const loadGlobalConfig = useCallback(
    async (expectedEpoch?: number) => {
      const epoch = expectedEpoch ?? scopeEpochRef.current;
      if (epoch !== scopeEpochRef.current) return;
      const seq = ++globalSeqRef.current;
      setGlobalLoading(true);
      setGlobalError(null);
      try {
        const cfg = await api.getGlobalConfig();
        if (seq !== globalSeqRef.current || epoch !== scopeEpochRef.current) return;
        setGlobalConfig(cfg);
      } catch (err: unknown) {
        if (seq !== globalSeqRef.current || epoch !== scopeEpochRef.current) return;
        const msg = handleAuthOrError(err);
        if (msg) setGlobalError(msg);
      } finally {
        if (seq === globalSeqRef.current && epoch === scopeEpochRef.current) {
          setGlobalLoading(false);
        }
      }
    },
    [api, handleAuthOrError]
  );

  const capability = useMemo(
    () => deriveGovernanceCapability(status, statusError),
    [status, statusError]
  );

  const isSupported =
    capability.kind === 'embedded_enabled' || capability.kind === 'embedded_disabled';
  const canWrite = capability.kind === 'embedded_enabled';
  const writeGenRef = useRef(0);
  const prevCanWriteRef = useRef(canWrite);
  if (prevCanWriteRef.current !== canWrite) {
    prevCanWriteRef.current = canWrite;
    writeGenRef.current += 1;
  }

  // If enforcement transitions from enabled to disabled, close open write editors immediately.
  useEffect(() => {
    if (!canWrite) {
      setPolicyEditor(null);
      setPoolEditor(null);
      syncDirty('policyEditor', false);
      syncDirty('poolEditor', false);
      syncDirty('global', false);
    }
  }, [canWrite, syncDirty]);

  const refreshActiveTab = useCallback(async () => {
    const epoch = scopeEpochRef.current;
    const latestStatus = await loadStatus(epoch);
    if (epoch !== scopeEpochRef.current) return;
    const supported = latestStatus ? latestStatus.supported : isSupported;
    if (!supported) return;
    if (activeTab === 'policies') {
      await loadPolicies(epoch);
    } else if (activeTab === 'pools') {
      await Promise.all([loadPools(epoch), loadAvailableKeys(epoch)]);
    } else {
      await loadGlobalConfig(epoch);
    }
  }, [activeTab, isSupported, loadAvailableKeys, loadGlobalConfig, loadPolicies, loadPools, loadStatus]);

  // Initial load on visibility or reloadToken bump
  useEffect(() => {
    if (!visible) return;
    policiesPrefetchedRef.current = false;
    poolsPrefetchedRef.current = false;
    void loadStatus();
  }, [visible, reloadToken, loadStatus]);

  // Load current tab data once capability is confirmed supported, and prefetch peer tab counts once
  useEffect(() => {
    if (!visible || !isSupported) return;
    if (activeTab === 'policies') {
      policiesPrefetchedRef.current = true;
      void loadPolicies();
      if (!poolsPrefetchedRef.current) {
        poolsPrefetchedRef.current = true;
        void loadPools();
      }
    } else if (activeTab === 'pools') {
      poolsPrefetchedRef.current = true;
      void loadPools();
      void loadAvailableKeys();
      if (!policiesPrefetchedRef.current) {
        policiesPrefetchedRef.current = true;
        void loadPolicies();
      }
    } else {
      void loadGlobalConfig();
      if (!policiesPrefetchedRef.current) {
        policiesPrefetchedRef.current = true;
        void loadPolicies();
      }
      if (!poolsPrefetchedRef.current) {
        poolsPrefetchedRef.current = true;
        void loadPools();
      }
    }
  }, [visible, isSupported, activeTab, reloadToken, loadPolicies, loadPools, loadAvailableKeys, loadGlobalConfig]);

  useHeaderRefresh(refreshActiveTab, visible);

  // --- Guarded Inner Tab Switching ---

  function handleSelectTab(nextTab: GovernanceWorkspaceTab) {
    if (nextTab === activeTab) return;
    if (activeTab === 'global' && dirtyFlagsRef.current.global) {
      showConfirmation({
        title: governanceText(lang, 'discardTabSwitchTitle'),
        message: governanceText(lang, 'discardTabSwitchMsg'),
        confirmText: governanceText(lang, 'discardChangesConfirm'),
        cancelText: governanceText(lang, 'keepEditing'),
        variant: 'danger',
        onConfirm: () => {
          syncDirty('global', false);
          setActiveTab(nextTab);
        },
      });
      return;
    }
    setActiveTab(nextTab);
  }

  // --- Policy Actions ---

  async function handleTogglePolicyState(policy: PolicyView) {
    if (mutatingId) return;
    const epoch = scopeEpochRef.current;
    const nextState = policy.state === 'active' ? 'disabled' : 'active';
    setMutatingId(policy.id);
    try {
      const updated = await api.setPolicyState(policy.id, {
        expectedRevision: policy.revision,
        state: nextState,
      });
      if (epoch !== scopeEpochRef.current) return;
      policiesSeqRef.current += 1;
      setPolicies((prev) =>
        prev ? prev.map((p) => (p.id === updated.id ? updated : p)) : prev
      );
      showNotification(
        governanceText(
          lang,
          nextState === 'active' ? 'policyEnabledToast' : 'policyDisabledToast',
          { name: updated.name }
        ),
        'success'
      );
    } catch (err: unknown) {
      if (epoch !== scopeEpochRef.current) return;
      const msg = handleAuthOrError(err);
      if (msg) showNotification(msg, 'error');
    } finally {
      if (epoch === scopeEpochRef.current) setMutatingId(null);
    }
  }

  function handleDeletePolicy(policy: PolicyView) {
    if (!canWrite) return;
    const epoch = scopeEpochRef.current;
    const writeGen = writeGenRef.current;
    showConfirmation({
      title: governanceText(lang, 'confirmDeletePolicyTitle'),
      message: governanceText(lang, 'confirmDeletePolicyMsg', { name: policy.name }),
      confirmText: governanceText(lang, 'delete'),
      cancelText: governanceText(lang, 'cancel'),
      variant: 'danger',
      onConfirm: async () => {
        if (epoch !== scopeEpochRef.current || writeGen !== writeGenRef.current) return;
        setMutatingId(policy.id);
        try {
          await api.deletePolicy(policy.id, policy.revision);
          if (epoch !== scopeEpochRef.current) return;
          policiesSeqRef.current += 1;
          setPolicies((prev) => (prev ? prev.filter((p) => p.id !== policy.id) : prev));
          if (inspectedPolicyId === policy.id) {
            setInspectedPolicyId(null);
            clearDeepLinkParams();
          }
          showNotification(
            governanceText(lang, 'policyDeletedToast', { name: policy.name }),
            'success'
          );
        } catch (err: unknown) {
          if (epoch !== scopeEpochRef.current) return;
          const msg = handleAuthOrError(err);
          if (msg) showNotification(msg, 'error');
        } finally {
          if (epoch === scopeEpochRef.current) setMutatingId(null);
        }
      },
    });
  }

  // --- Pool Actions ---

  async function handleTogglePoolState(pool: PoolView) {
    if (mutatingId) return;
    const epoch = scopeEpochRef.current;
    const nextState = pool.state === 'active' ? 'disabled' : 'active';
    setMutatingId(pool.id);
    try {
      const updated = await api.setPoolState(pool.id, {
        expectedRevision: pool.revision,
        state: nextState,
      });
      if (epoch !== scopeEpochRef.current) return;
      poolsSeqRef.current += 1;
      setPools((prev) => (prev ? prev.map((p) => (p.id === updated.id ? updated : p)) : prev));
      showNotification(
        governanceText(lang, nextState === 'active' ? 'poolEnabledToast' : 'poolDisabledToast', {
          name: updated.name,
        }),
        'success'
      );
    } catch (err: unknown) {
      if (epoch !== scopeEpochRef.current) return;
      const msg = handleAuthOrError(err);
      if (msg) showNotification(msg, 'error');
    } finally {
      if (epoch === scopeEpochRef.current) setMutatingId(null);
    }
  }

  function handleDeletePool(pool: PoolView) {
    if (!canWrite) return;
    const epoch = scopeEpochRef.current;
    const writeGen = writeGenRef.current;
    showConfirmation({
      title: governanceText(lang, 'confirmDeletePoolTitle'),
      message: governanceText(lang, 'confirmDeletePoolMsg', { name: pool.name }),
      confirmText: governanceText(lang, 'delete'),
      cancelText: governanceText(lang, 'cancel'),
      variant: 'danger',
      onConfirm: async () => {
        if (epoch !== scopeEpochRef.current || writeGen !== writeGenRef.current) return;
        setMutatingId(pool.id);
        try {
          await api.deletePool(pool.id, pool.revision);
          if (epoch !== scopeEpochRef.current) return;
          poolsSeqRef.current += 1;
          setPools((prev) => (prev ? prev.filter((p) => p.id !== pool.id) : prev));
          if (inspectedPoolId === pool.id) {
            setInspectedPoolId(null);
            clearDeepLinkParams();
          }
          showNotification(
            governanceText(lang, 'poolDeletedToast', { name: pool.name }),
            'success'
          );
        } catch (err: unknown) {
          if (epoch !== scopeEpochRef.current) return;
          const msg = handleAuthOrError(err);
          if (msg) showNotification(msg, 'error');
        } finally {
          if (epoch === scopeEpochRef.current) setMutatingId(null);
        }
      },
    });
  }

  const inspectedPolicy = useMemo(
    () => (inspectedPolicyId && policies ? policies.find((p) => p.id === inspectedPolicyId) ?? null : null),
    [inspectedPolicyId, policies]
  );

  const inspectedPool = useMemo(
    () => (inspectedPoolId && pools ? pools.find((p) => p.id === inspectedPoolId) ?? null : null),
    [inspectedPoolId, pools]
  );

  const isRefreshing =
    statusLoading ||
    (activeTab === 'policies' && policiesLoading) ||
    (activeTab === 'pools' && poolsLoading) ||
    (activeTab === 'global' && globalLoading);

  const watermarkNotice = isSupported
    ? formatWatermarkNotice(status?.usageWatermark, lang)
    : null;

  const activeTabError =
    activeTab === 'policies'
      ? policiesError
      : activeTab === 'pools'
        ? poolsError
        : globalError;

  const policyCounts = useMemo(() => {
    if (!policies) return { all: '--', active: '--', disabled: '--' };
    let active = 0;
    let disabled = 0;
    for (const p of policies) {
      if (p.state === 'active') active += 1;
      else disabled += 1;
    }
    return { all: policies.length, active, disabled };
  }, [policies]);

  const poolCounts = useMemo(() => {
    if (!pools) return { all: '--', active: '--', disabled: '--' };
    let active = 0;
    let disabled = 0;
    for (const p of pools) {
      if (p.state === 'active') active += 1;
      else disabled += 1;
    }
    return { all: pools.length, active, disabled };
  }, [pools]);

  const policySortOptions = useMemo(
    () => [
      { value: 'updated' as const, label: governanceText(lang, 'sortUpdatedAt') },
      { value: 'bound' as const, label: governanceText(lang, 'sortBoundKeys') },
      { value: 'name' as const, label: governanceText(lang, 'sortName') },
    ],
    [lang]
  );

  const poolSortOptions = useMemo(
    () => [
      { value: 'updated' as const, label: governanceText(lang, 'sortUpdatedAt') },
      { value: 'members' as const, label: governanceText(lang, 'sortMembers') },
      { value: 'name' as const, label: governanceText(lang, 'sortName') },
    ],
    [lang]
  );

  const canRenderFilterToolbar =
    capability.kind === 'embedded_enabled' || capability.kind === 'embedded_disabled';

  const controlBarToolbar =
    canRenderFilterToolbar && activeTab === 'policies' && policies && policies.length > 0 ? (
      <div className={styles.filterToolbar} data-testid="policies-filter-toolbar">
        <div className={styles.filterTabsRow}>
          <SegmentedTabs<PolicyStateFilter>
            ariaLabel={governanceText(lang, 'colPolicyState')}
            idBase="policies-state-tab"
            className={styles.filterTabs}
            variant="joined"
            size="sm"
            responsiveFullWidth={false}
            activeTab={policyFilter}
            onChange={setPolicyFilter}
            items={[
              {
                id: 'all',
                testId: 'policies-filter-all',
                label: (
                  <span className={styles.tabLabel}>
                    <span>{governanceText(lang, 'filterAll')}</span>
                    <span className={styles.tabBadge}>{policyCounts.all}</span>
                  </span>
                ),
              },
              {
                id: 'active',
                testId: 'policies-filter-active',
                label: (
                  <span className={styles.tabLabel}>
                    <span>{governanceText(lang, 'filterActive')}</span>
                    <span className={styles.tabBadge}>{policyCounts.active}</span>
                  </span>
                ),
              },
              {
                id: 'disabled',
                testId: 'policies-filter-disabled',
                label: (
                  <span className={styles.tabLabel}>
                    <span>{governanceText(lang, 'filterDisabled')}</span>
                    <span className={styles.tabBadge}>{policyCounts.disabled}</span>
                  </span>
                ),
              },
            ]}
          />
        </div>
        <div className={styles.searchField}>
          <Input
            type="search"
            className={styles.searchInput}
            placeholder={governanceText(lang, 'searchPoliciesPlaceholder')}
            aria-label={governanceText(lang, 'searchPoliciesPlaceholder')}
            value={policySearch}
            onChange={(e) => setPolicySearch(e.target.value)}
            rightElement={<IconSearch size={15} />}
            data-testid="policies-search-input"
          />
        </div>
        <div className={styles.filterToolbarTrailing}>
          <SortControl<PolicySortKey>
            options={policySortOptions}
            value={policySortKey}
            direction={policySortDir}
            onChangeValue={(nextKey) => {
              setPolicySortKey(nextKey);
              setPolicySortDir(nextKey === 'name' ? 'asc' : 'desc');
            }}
            onToggleDirection={() =>
              setPolicySortDir((prev) => (prev === 'asc' ? 'desc' : 'asc'))
            }
            ariaLabel={governanceText(lang, 'sortLabel')}
            directionLabel={governanceText(
              lang,
              policySortDir === 'asc' ? 'sortDirectionAsc' : 'sortDirectionDesc'
            )}
            dropdownAlign="right"
            testId="policies-sort-control"
          />
        </div>
      </div>
    ) : canRenderFilterToolbar && activeTab === 'pools' && pools && pools.length > 0 ? (
      <div className={styles.filterToolbar} data-testid="pools-filter-toolbar">
        <div className={styles.filterTabsRow}>
          <SegmentedTabs<PoolStateFilter>
            ariaLabel={governanceText(lang, 'colPolicyState')}
            idBase="pools-state-tab"
            className={styles.filterTabs}
            variant="joined"
            size="sm"
            responsiveFullWidth={false}
            activeTab={poolFilter}
            onChange={setPoolFilter}
            items={[
              {
                id: 'all',
                testId: 'pools-filter-all',
                label: (
                  <span className={styles.tabLabel}>
                    <span>{governanceText(lang, 'filterAll')}</span>
                    <span className={styles.tabBadge}>{poolCounts.all}</span>
                  </span>
                ),
              },
              {
                id: 'active',
                testId: 'pools-filter-active',
                label: (
                  <span className={styles.tabLabel}>
                    <span>{governanceText(lang, 'filterActive')}</span>
                    <span className={styles.tabBadge}>{poolCounts.active}</span>
                  </span>
                ),
              },
              {
                id: 'disabled',
                testId: 'pools-filter-disabled',
                label: (
                  <span className={styles.tabLabel}>
                    <span>{governanceText(lang, 'filterDisabled')}</span>
                    <span className={styles.tabBadge}>{poolCounts.disabled}</span>
                  </span>
                ),
              },
            ]}
          />
        </div>
        <div className={styles.searchField}>
          <Input
            type="search"
            className={styles.searchInput}
            placeholder={governanceText(lang, 'searchPoolsPlaceholder')}
            aria-label={governanceText(lang, 'searchPoolsPlaceholder')}
            value={poolSearch}
            onChange={(e) => setPoolSearch(e.target.value)}
            rightElement={<IconSearch size={15} />}
            data-testid="pools-search-input"
          />
        </div>
        <div className={styles.filterToolbarTrailing}>
          <SortControl<PoolSortKey>
            options={poolSortOptions}
            value={poolSortKey}
            direction={poolSortDir}
            onChangeValue={(nextKey) => {
              setPoolSortKey(nextKey);
              setPoolSortDir(nextKey === 'name' ? 'asc' : 'desc');
            }}
            onToggleDirection={() =>
              setPoolSortDir((prev) => (prev === 'asc' ? 'desc' : 'asc'))
            }
            ariaLabel={governanceText(lang, 'sortLabel')}
            directionLabel={governanceText(
              lang,
              poolSortDir === 'asc' ? 'sortDirectionAsc' : 'sortDirectionDesc'
            )}
            dropdownAlign="right"
            testId="pools-sort-control"
          />
        </div>
      </div>
    ) : undefined;

  return (
    <div className={styles.workspace} data-testid="governance-workspace">
      {/* Layer 1: Permanent PageControlBar — unified 2-row filter pattern matching API Keys */}
      <PageControlBar
        testId="governance-control-bar"
        leading={
          <SegmentedTabs
            ariaLabel={governanceText(lang, 'tabAriaLabel')}
            activeTab={activeTab}
            onChange={handleSelectTab}
            responsiveFullWidth={false}
            items={[
              {
                id: 'policies',
                testId: 'gov-tab-policies',
                label: (
                  <span className={styles.tabLabel}>
                    <span>{governanceText(lang, 'tabPolicies')}</span>
                    {policies !== null ? (
                      <span className={styles.tabBadge}>{policies.length}</span>
                    ) : null}
                  </span>
                ),
              },
              {
                id: 'pools',
                testId: 'gov-tab-pools',
                label: (
                  <span className={styles.tabLabel}>
                    <span>{governanceText(lang, 'tabPools')}</span>
                    {pools !== null ? (
                      <span className={styles.tabBadge}>{pools.length}</span>
                    ) : null}
                  </span>
                ),
              },
              {
                id: 'global',
                testId: 'gov-tab-global',
                label: (
                  <span className={styles.tabLabel}>
                    <span>{governanceText(lang, 'tabGlobal')}</span>
                  </span>
                ),
              },
            ]}
          />
        }
        actions={
          <>
            <Button
              type="button"
              variant="secondary"
              size="sm"
              loading={isRefreshing}
              disabled={isRefreshing}
              onClick={() => void refreshActiveTab()}
              data-testid="gov-refresh-btn"
            >
              {!isRefreshing ? <IconRefreshCw size={15} /> : null}
              {governanceText(lang, 'refresh')}
            </Button>
            {canWrite && activeTab === 'policies' ? (
              <Button
                type="button"
                variant="primary"
                size="sm"
                onClick={() => {
                  setInspectedPolicyId(null);
                  setPolicyEditor({ kind: 'create' });
                }}
                data-testid="gov-create-policy-btn"
              >
                <IconPlus size={15} />
                {governanceText(lang, 'createPolicy')}
              </Button>
            ) : null}
            {canWrite && activeTab === 'pools' ? (
              <Button
                type="button"
                variant="primary"
                size="sm"
                onClick={() => {
                  setInspectedPoolId(null);
                  setPoolEditor({ kind: 'create' });
                }}
                data-testid="gov-create-pool-btn"
              >
                <IconPlus size={15} />
                {governanceText(lang, 'createPool')}
              </Button>
            ) : null}
            {canWrite && activeTab === 'global' && globalConfig ? (
              <>
                <Button
                  type="button"
                  variant="secondary"
                  size="sm"
                  disabled={!globalDirty || globalSaving}
                  onClick={() => globalTabRef.current?.reset()}
                  data-testid="global-config-reset-btn"
                >
                  {governanceText(lang, 'reset')}
                </Button>
                <Button
                  type="button"
                  variant="primary"
                  size="sm"
                  loading={globalSaving}
                  disabled={!globalDirty || globalSaving}
                  onClick={() => globalTabRef.current?.save()}
                  data-testid="global-config-save-btn"
                >
                  {governanceText(lang, globalSaving ? 'saving' : 'globalSaveBtn')}
                </Button>
              </>
            ) : null}
          </>
        }
        toolbar={controlBarToolbar}
      />

      {/* Capability Gating & Quiet Conditional Notices (Strictly Below PageControlBar) */}
      {capability.kind === 'loading' ? (
        <div className={styles.configCard} data-testid="governance-bootstrap-skeleton">
          <div className={styles.skeletonSurface}>
            <Skeleton height={44} />
            <Skeleton height={44} />
            <Skeleton height={44} />
          </div>
        </div>
      ) : capability.kind === 'external_unsupported' ? (
        <div className={styles.configCard} data-testid="governance-external-unsupported">
          <EmptyState
            variant="canvas"
            title={governanceText(lang, 'externalUnsupportedTitle')}
            description={governanceText(lang, 'externalUnsupportedDesc')}
          />
        </div>
      ) : capability.kind === 'incomplete' ? (
        <div className={styles.configCard} data-testid="governance-incomplete">
          <EmptyState
            variant="canvas"
            title={governanceText(lang, 'incompleteCapabilityTitle')}
            description={governanceText(lang, 'incompleteCapabilityDesc', {
              reason: capability.status.reason || 'unavailable',
            })}
            action={
              <Button
                type="button"
                variant="secondary"
                size="sm"
                onClick={() => void refreshActiveTab()}
              >
                {governanceText(lang, 'retry')}
              </Button>
            }
          />
        </div>
      ) : capability.kind === 'error' ? (
        <div className={styles.configCard} data-testid="governance-status-error">
          <EmptyState
            variant="canvas"
            title={governanceText(lang, 'statusLoadFailedTitle')}
            description={formatGovernanceError(capability.error, lang)}
            action={
              <Button
                type="button"
                variant="secondary"
                size="sm"
                onClick={() => void refreshActiveTab()}
              >
                {governanceText(lang, 'retry')}
              </Button>
            }
          />
        </div>
      ) : (
        <>
          {capability.kind === 'embedded_disabled' ||
          watermarkNotice ||
          statusRefreshError ||
          activeTabError ? (
            <div className={styles.bannerStack}>
              {capability.kind === 'embedded_disabled' ? (
                <DrawerNotice
                  tone="info"
                  icon={<IconInfo size={16} />}
                  title={governanceText(lang, 'enforcementDisabledTitle')}
                  testId="governance-enforcement-disabled-notice"
                >
                  {governanceText(lang, 'enforcementDisabledDesc')}
                </DrawerNotice>
              ) : null}

              {watermarkNotice ? (
                <DrawerNotice
                  tone="warning"
                  icon={<IconTriangleAlert size={16} />}
                  testId="governance-watermark-notice"
                >
                  {watermarkNotice}
                </DrawerNotice>
              ) : null}

              {statusRefreshError ? (
                <DrawerNotice
                  tone="warning"
                  icon={<IconTriangleAlert size={16} />}
                  testId="governance-status-refresh-error"
                  action={
                    <Button
                      type="button"
                      variant="secondary"
                      size="xs"
                      onClick={() => void refreshActiveTab()}
                    >
                      {governanceText(lang, 'retry')}
                    </Button>
                  }
                >
                  {statusRefreshError}
                </DrawerNotice>
              ) : null}

              {activeTabError ? (
                <DrawerNotice
                  tone="danger"
                  icon={<IconTriangleAlert size={16} />}
                  testId="governance-tab-error"
                  action={
                    <Button
                      type="button"
                      variant="secondary"
                      size="xs"
                      onClick={() => void refreshActiveTab()}
                    >
                      {governanceText(lang, 'retry')}
                    </Button>
                  }
                >
                  {activeTabError}
                </DrawerNotice>
              ) : null}
            </div>
          ) : null}

          {activeTab === 'policies' ? (
            <PoliciesTab
              lang={lang}
              policies={policies}
              loading={policiesLoading}
              canWrite={canWrite}
              mutatingId={mutatingId}
              filter={policyFilter}
              search={policySearch}
              sortKey={policySortKey}
              sortDirection={policySortDir}
              onResetFilters={() => {
                setPolicyFilter('all');
                setPolicySearch('');
              }}
              onCreate={() => {
                setInspectedPolicyId(null);
                setPolicyEditor({ kind: 'create' });
              }}
              onInspect={(policy, tab = 'overview') => {
                setPolicyEditor(null);
                setInspectedPolicyId(policy.id);
                setInspectedPolicyTab(tab);
              }}
              onEdit={(policy) => {
                setInspectedPolicyId(null);
                setPolicyEditor({ kind: 'edit', policy });
              }}
              onToggleState={(policy) => void handleTogglePolicyState(policy)}
            />
          ) : activeTab === 'pools' ? (
            <PoolsTab
              lang={lang}
              pools={pools}
              loading={poolsLoading}
              canWrite={canWrite}
              mutatingId={mutatingId}
              filter={poolFilter}
              search={poolSearch}
              sortKey={poolSortKey}
              sortDirection={poolSortDir}
              onResetFilters={() => {
                setPoolFilter('all');
                setPoolSearch('');
              }}
              onCreate={() => {
                setInspectedPoolId(null);
                setPoolEditor({ kind: 'create' });
              }}
              onInspect={(pool, tab = 'members') => {
                setPoolEditor(null);
                setInspectedPoolId(pool.id);
                setInspectedPoolTab(tab);
              }}
              onEdit={(pool) => {
                setInspectedPoolId(null);
                setPoolEditor({ kind: 'edit', pool });
              }}
              onToggleState={(pool) => void handleTogglePoolState(pool)}
            />
          ) : (
            <GlobalProtectionTab
              ref={globalTabRef}
              lang={lang}
              api={api}
              config={globalConfig}
              status={status}
              loading={globalLoading}
              canWrite={canWrite}
              visible={visible}
              onSaved={(updated) => {
                globalSeqRef.current += 1;
                setGlobalLoading(false);
                setGlobalError(null);
                setGlobalConfig((prev) =>
                  prev && prev.revision > updated.revision ? prev : updated
                );
              }}
              onRestoreEpochBumped={() => void loadStatus(scopeEpochRef.current)}
              onDirtyChange={(dirty) => syncDirty('global', dirty)}
              onSavingChange={setGlobalSaving}
              onUnauthorized={onUnauthorized}
            />
          )}

          {/* Single active drawer at a time, gated by route visibility — never stack business drawers */}
          <PolicyDetailDrawer
            open={visible && Boolean(inspectedPolicy) && !policyEditor}
            policy={inspectedPolicy}
            canWrite={canWrite}
            initialTab={inspectedPolicyTab}
            api={api}
            lang={lang}
            onClose={() => {
              setInspectedPolicyId(null);
              clearDeepLinkParams();
            }}
            onEdit={(policy) => {
              setInspectedPolicyId(null);
              setPolicyEditor({ kind: 'edit', policy });
            }}
            onDuplicate={(policy) => {
              setInspectedPolicyId(null);
              setPolicyEditor({ kind: 'duplicate', source: policy });
            }}
            onToggleState={(policy) => void handleTogglePolicyState(policy)}
            onDelete={handleDeletePolicy}
            onBindingsChanged={() => void loadPolicies()}
            onUnauthorized={onUnauthorized}
          />

          <PolicyEditorDrawer
            open={visible && Boolean(policyEditor) && canWrite}
            mode={policyEditor}
            api={api}
            lang={lang}
            onClose={() => setPolicyEditor(null)}
            onSaved={() => {
              const epoch = scopeEpochRef.current;
              setPolicyEditor(null);
              void loadPolicies(epoch);
            }}
            onDirtyChange={(dirty) => syncDirty('policyEditor', dirty)}
            onUnauthorized={onUnauthorized}
          />

          <PoolDetailDrawer
            open={visible && Boolean(inspectedPool) && !poolEditor}
            pool={inspectedPool}
            canWrite={canWrite}
            initialTab={inspectedPoolTab}
            api={api}
            availableKeys={availableKeys}
            keysLoading={keysLoading}
            keysError={keysError}
            onRetryKeys={() => void loadAvailableKeys()}
            lang={lang}
            onClose={() => {
              setInspectedPoolId(null);
              clearDeepLinkParams();
            }}
            onEdit={(pool) => {
              setInspectedPoolId(null);
              setPoolEditor({ kind: 'edit', pool });
            }}
            onToggleState={(pool) => void handleTogglePoolState(pool)}
            onDelete={handleDeletePool}
            onPoolUpdated={() => void loadPools()}
            onUnauthorized={onUnauthorized}
          />

          <PoolEditorDrawer
            open={visible && Boolean(poolEditor) && canWrite}
            mode={poolEditor}
            api={api}
            lang={lang}
            onClose={() => setPoolEditor(null)}
            onSaved={() => {
              const epoch = scopeEpochRef.current;
              setPoolEditor(null);
              void loadPools(epoch);
            }}
            onDirtyChange={(dirty) => syncDirty('poolEditor', dirty)}
            onUnauthorized={onUnauthorized}
          />
        </>
      )}
    </div>
  );
}
