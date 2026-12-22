// Gateway governance workspace mounted at the retained `/policies` route.
// Loads the governance capability once, then gates the three panels on the
// installation mode: External installs get an explanatory canvas with zero
// write requests, incomplete installs wait for setup, a disabled gateway shows
// read-only status, and an enabled gateway gets the full tabbed console.
import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from 'react';
import { useNavigate, useSearchParams } from 'react-router-dom';
import { PageControlBar } from '@/components/common/PageControlBar';
import { DrawerStatusPill } from '@/components/common/WorkspaceDrawer';
import { Button } from '@/components/ui/Button';
import { EmptyState } from '@/components/ui/EmptyState';
import { LoadingSpinner } from '@/components/ui/LoadingSpinner';
import { Modal } from '@/components/ui/Modal';
import { SegmentedTabs, type SegmentedTabItem } from '@/components/ui/SegmentedTabs';
import { IconRefreshCw } from '@/components/ui/icons';
import { useHeaderRefresh } from '../../hooks/useHeaderRefresh';
import { governanceText as g } from '../../i18n/governanceWorkspace';
import { useFullWebLanguage } from '../useFullWebLanguage';
import {
  createGovernanceApi,
  deriveGovernanceCapability,
  formatGovernanceError,
  type GovernanceApi,
  type GovernanceCapabilityState,
} from '../governanceApi';
import { PublicApiError, type PublicApiClient } from '../publicApi';
import { GlobalGovernancePanel } from './GlobalGovernancePanel';
import { GovernancePoliciesPanel } from './GovernancePoliciesPanel';
import { SharedQuotaPoolsPanel } from './SharedQuotaPoolsPanel';
import styles from './governance.module.scss';

export interface GovernanceWorkspacePageProps {
  client: PublicApiClient;
  credential: string;
  /** Retires the admin session when any governance call answers 401/403. */
  onUnauthorized?: () => void;
  /** Whether `/policies` is the currently active retained route (wires useHeaderRefresh). */
  visible?: boolean;
  /** Shell-level reload token (incremented by shell refresh). */
  reloadToken?: number;
  /** Bubbles Global config unsaved dirty state up to shell navigation guard. */
  onDirtyChange?: (dirty: boolean) => void;
}

type WorkspaceTab = 'policies' | 'pools' | 'global';

function parseWorkspaceSearch(params: URLSearchParams): {
  hasExplicit: boolean;
  tab: WorkspaceTab;
  policyId: string | null;
  poolId: string | null;
} {
  const tabParamRaw = params.get('tab');
  const policyId = params.get('policy');
  const poolId = params.get('pool');
  const validTabParam =
    tabParamRaw === 'pools' || tabParamRaw === 'global' || tabParamRaw === 'policies'
      ? tabParamRaw
      : null;
  const hasExplicit = Boolean(policyId || poolId || validTabParam);
  const tab: WorkspaceTab = policyId
    ? 'policies'
    : poolId
      ? 'pools'
      : (validTabParam ?? 'policies');
  return { hasExplicit, tab, policyId, poolId };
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
  const navigate = useNavigate();
  const [searchParams, setSearchParams] = useSearchParams();

  const onUnauthorizedRef = useRef(onUnauthorized);
  useEffect(() => {
    onUnauthorizedRef.current = onUnauthorized;
  }, [onUnauthorized]);

  const guardedClient = useMemo<PublicApiClient>(() => {
    const guard = <T,>(promise: Promise<T>): Promise<T> =>
      promise.catch((err: unknown) => {
        if (err instanceof PublicApiError && err.kind === 'authentication') {
          onUnauthorizedRef.current?.();
        }
        throw err;
      });
    return {
      get: (resource, auth) => guard(client.get(resource, auth)),
      post: (resource, body, auth) => guard(client.post(resource, body, auth)),
      put: (resource, body, auth) => guard(client.put(resource, body, auth)),
      ...(client.delete
        ? { delete: (resource, options) => guard(client.delete!(resource, options)) }
        : {}),
      ...(client.uploadArtifact
        ? { uploadArtifact: (body, auth) => guard(client.uploadArtifact!(body, auth)) }
        : {}),
    };
    // onUnauthorizedRef is synced in an effect; the guard only reads the latest
    // callback when a request rejects, never during render.
  }, [client]);

  const api = useMemo<GovernanceApi>(
    () => createGovernanceApi(guardedClient, { kind: 'admin', value: credential }),
    [guardedClient, credential]
  );

  const [capability, setCapability] = useState<GovernanceCapabilityState>({ kind: 'loading' });
  const [refreshing, setRefreshing] = useState(false);
  const [refreshTrigger, setRefreshTrigger] = useState(0);
  const mountedRef = useRef(true);
  const requestSeq = useRef(0);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  const loadStatus = useCallback(
    async (options?: { silent?: boolean }) => {
      const seq = ++requestSeq.current;
      if (!options?.silent) setCapability({ kind: 'loading' });
      setRefreshing(true);
      try {
        const status = await api.getStatus();
        if (!mountedRef.current || requestSeq.current !== seq) return;
        setCapability(deriveGovernanceCapability(status));
      } catch (err) {
        if (!mountedRef.current || requestSeq.current !== seq) return;
        setCapability(deriveGovernanceCapability(null, err));
      } finally {
        if (mountedRef.current && requestSeq.current === seq) setRefreshing(false);
      }
    },
    [api]
  );

  useEffect(() => {
    const seq = ++requestSeq.current;
    void api
      .getStatus()
      .then((next) => {
        if (!mountedRef.current || requestSeq.current !== seq) return;
        setCapability(deriveGovernanceCapability(next));
      })
      .catch((err) => {
        if (!mountedRef.current || requestSeq.current !== seq) return;
        setCapability(deriveGovernanceCapability(null, err));
      });
  }, [api]);

  // Deep-link parsing: ?tab=..., ?policy=<id>, ?pool=<id>. While hidden,
  // freeze local tab/deep-link state so foreign routes' search params are
  // ignored and never mutated.
  const searchKey = searchParams.toString();
  const visibleRef = useRef(visible);
  visibleRef.current = visible;
  const searchParamsRef = useRef(searchParams);
  searchParamsRef.current = searchParams;
  const prevVisibleRef = useRef(visible);
  const lastVisibleSearchRef = useRef<string | null>(visible ? searchKey : null);

  const [tab, setTab] = useState<WorkspaceTab>(() =>
    visible ? parseWorkspaceSearch(searchParams).tab : 'policies'
  );
  const [initialPolicyId, setInitialPolicyId] = useState<string | null>(() =>
    visible ? parseWorkspaceSearch(searchParams).policyId : null
  );
  const [initialPoolId, setInitialPoolId] = useState<string | null>(() =>
    visible ? parseWorkspaceSearch(searchParams).poolId : null
  );
  const [globalDirty, setGlobalDirty] = useState(false);
  const [pendingAction, setPendingAction] = useState<
    { kind: 'tab'; tab: WorkspaceTab } | { kind: 'refresh' } | null
  >(null);

  useEffect(() => {
    const wasVisible = prevVisibleRef.current;
    prevVisibleRef.current = visible;
    if (!visible) {
      setPendingAction(null);
      return;
    }

    const parsed = parseWorkspaceSearch(searchParamsRef.current);
    if (!wasVisible) {
      // Returning to `/policies`: only override the preserved tab when the URL
      // explicitly specifies ?tab=, ?policy=, or ?pool=.
      lastVisibleSearchRef.current = searchKey;
      if (parsed.hasExplicit) {
        setTab(parsed.tab);
        setInitialPolicyId(parsed.policyId);
        setInitialPoolId(parsed.poolId);
      }
      return;
    }

    if (lastVisibleSearchRef.current === searchKey) return;
    lastVisibleSearchRef.current = searchKey;
    setTab(parsed.tab);
    setInitialPolicyId(parsed.policyId);
    setInitialPoolId(parsed.poolId);
  }, [visible, searchKey]);

  const applyTabChange = useCallback(
    (next: WorkspaceTab) => {
      setTab(next);
      setInitialPolicyId(null);
      setInitialPoolId(null);
      const params = new URLSearchParams(searchParamsRef.current);
      params.delete('policy');
      params.delete('pool');
      if (next === 'policies') {
        params.delete('tab');
      } else {
        params.set('tab', next);
      }
      lastVisibleSearchRef.current = params.toString();
      setSearchParams(params, { replace: true });
    },
    [setSearchParams]
  );

  const handleTabChange = useCallback(
    (next: WorkspaceTab) => {
      if (tab === 'global' && globalDirty && next !== 'global') {
        setPendingAction({ kind: 'tab', tab: next });
        return;
      }
      applyTabChange(next);
    },
    [tab, globalDirty, applyTabChange]
  );

  const clearPolicyParam = useCallback(() => {
    if (!visibleRef.current) return;
    setInitialPolicyId(null);
    if (!searchParamsRef.current.has('policy')) return;
    const params = new URLSearchParams(searchParamsRef.current);
    params.delete('policy');
    lastVisibleSearchRef.current = params.toString();
    setSearchParams(params, { replace: true });
  }, [setSearchParams]);

  const clearPoolParam = useCallback(() => {
    if (!visibleRef.current) return;
    setInitialPoolId(null);
    if (!searchParamsRef.current.has('pool')) return;
    const params = new URLSearchParams(searchParamsRef.current);
    params.delete('pool');
    if (!params.has('tab')) {
      params.set('tab', 'pools');
    }
    lastVisibleSearchRef.current = params.toString();
    setSearchParams(params, { replace: true });
  }, [setSearchParams]);

  const onNavigateToKey = useCallback(
    (apiKeyId: string) => {
      navigate(`/api-keys?key=${encodeURIComponent(apiKeyId)}`);
    },
    [navigate]
  );

  const refreshStatus = useCallback(() => {
    void loadStatus({ silent: true });
  }, [loadStatus]);

  const executeWorkspaceRefresh = useCallback(() => {
    if (capability.kind === 'embedded_enabled' || capability.kind === 'embedded_disabled') {
      void loadStatus({ silent: true });
      setRefreshTrigger((n) => n + 1);
      return;
    }
    void loadStatus();
  }, [capability.kind, loadStatus]);

  const handleWorkspaceRefresh = useCallback(() => {
    if (tab === 'global' && globalDirty) {
      setPendingAction({ kind: 'refresh' });
      return;
    }
    executeWorkspaceRefresh();
  }, [tab, globalDirty, executeWorkspaceRefresh]);

  // Global shell refresh: only delegate while the retained route is visible.
  useHeaderRefresh(handleWorkspaceRefresh, visible);

  // Shell-level reload token (e.g. after a rebind re-verifies the admin session).
  const lastReloadTokenRef = useRef(reloadToken);
  useEffect(() => {
    if (lastReloadTokenRef.current === reloadToken) return;
    lastReloadTokenRef.current = reloadToken;
    executeWorkspaceRefresh();
  }, [reloadToken, executeWorkspaceRefresh]);

  // Reset the shell dirty flag when the Global tab is left (or the page unmounts).
  const onDirtyChangeRef = useRef(onDirtyChange);
  useEffect(() => {
    onDirtyChangeRef.current = onDirtyChange;
  }, [onDirtyChange]);

  const handleGlobalDirtyChange = useCallback((dirty: boolean) => {
    setGlobalDirty(dirty);
    onDirtyChangeRef.current?.(dirty);
  }, []);

  const confirmPendingAction = useCallback(() => {
    const action = pendingAction;
    setPendingAction(null);
    if (!action) return;
    if (action.kind === 'tab') {
      setGlobalDirty(false);
      onDirtyChangeRef.current?.(false);
      applyTabChange(action.tab);
    } else {
      executeWorkspaceRefresh();
    }
  }, [pendingAction, applyTabChange, executeWorkspaceRefresh]);

  useEffect(() => {
    if (tab === 'global') return;
    setGlobalDirty(false);
    onDirtyChangeRef.current?.(false);
  }, [tab]);

  useEffect(() => {
    return () => {
      onDirtyChangeRef.current?.(false);
    };
  }, []);
  const status =
    capability.kind === 'loading' || capability.kind === 'error'
      ? null
      : capability.kind === 'external_unsupported' && !capability.status
        ? null
        : capability.status;

  const tabs = useMemo<ReadonlyArray<SegmentedTabItem<WorkspaceTab>>>(
    () => [
      { id: 'policies', label: g(lang, 'tabPolicies'), testId: 'governance-tab-policies' },
      { id: 'pools', label: g(lang, 'tabPools'), testId: 'governance-tab-pools' },
      { id: 'global', label: g(lang, 'uxTabGlobalShort'), testId: 'governance-tab-global' },
    ],
    [lang]
  );

  const refreshButton = (
    <Button
      variant="secondary"
      size="sm"
      loading={refreshing}
      onClick={handleWorkspaceRefresh}
      data-testid="governance-refresh-btn"
    >
      <IconRefreshCw size={15} />
      <span>{g(lang, 'refresh')}</span>
    </Button>
  );

  const workspaceBarLeading: ReactNode = (
    <SegmentedTabs<WorkspaceTab>
      size="md"
      idBase="governance-workspace-tabs"
      ariaLabel={g(lang, 'title')}
      items={tabs}
      activeTab={tab}
      onChange={handleTabChange}
    />
  );

  const readOnly = capability.kind === 'embedded_disabled';
  const workspaceBarActions: ReactNode = (
    <>
      {readOnly ? (
        <DrawerStatusPill
          tone="warning"
          dot
          testId="governance-embedded-disabled-banner"
          title={g(lang, 'statusEmbeddedDisabledHelp')}
        >
          {g(lang, 'statusEmbeddedDisabled')}
        </DrawerStatusPill>
      ) : null}
      {refreshButton}
    </>
  );

  return (
    <section className={styles.workspace} data-testid="governance-workspace">
      <h1 className="sr-only">{g(lang, 'title')}</h1>

      {capability.kind === 'loading' && (
        <>
          <PageControlBar testId="governance-control-bar" actions={refreshButton} />
          <div className="card">
            <div
              className={styles.loadingState}
              role="status"
              data-testid="governance-status-loading"
            >
              <LoadingSpinner />
              <span>{g(lang, 'statusLoading')}</span>
            </div>
          </div>
        </>
      )}

      {capability.kind === 'external_unsupported' && (
        <>
          <PageControlBar testId="governance-control-bar" actions={refreshButton} />
          <div className="card" data-testid="governance-external-unsupported">
            <EmptyState
              variant="canvas"
              title={g(lang, 'statusExternalUnsupported')}
              description={g(lang, 'statusExternalUnsupportedHelp')}
            />
          </div>
        </>
      )}

      {capability.kind === 'incomplete' && (
        <>
          <PageControlBar testId="governance-control-bar" actions={refreshButton} />
          <div className="card" data-testid="governance-incomplete">
            <EmptyState
              variant="canvas"
              title={g(lang, 'statusIncomplete')}
              description={g(lang, 'statusIncompleteHelp')}
              action={
                <Button variant="secondary" size="sm" onClick={handleWorkspaceRefresh}>
                  <IconRefreshCw size={15} />
                  <span>{g(lang, 'refresh')}</span>
                </Button>
              }
            />
          </div>
        </>
      )}

      {capability.kind === 'error' && (
        <>
          <PageControlBar testId="governance-control-bar" actions={refreshButton} />
          <div className="card" data-testid="governance-error">
            <EmptyState
              variant="canvas"
              title={g(lang, 'statusError')}
              description={formatGovernanceError(capability.error, lang)}
              action={
                <Button variant="primary" size="sm" onClick={() => void loadStatus()}>
                  {g(lang, 'retry')}
                </Button>
              }
            />
          </div>
        </>
      )}

      {(capability.kind === 'embedded_enabled' || capability.kind === 'embedded_disabled') && (
        <>
          {tab === 'policies' && (
            <GovernancePoliciesPanel
              api={api}
              lang={lang}
              readOnly={readOnly}
              workspaceBarLeading={workspaceBarLeading}
              workspaceBarActions={workspaceBarActions}
              refreshTrigger={refreshTrigger}
              onNavigateToKey={onNavigateToKey}
              onStatusRefreshNeeded={refreshStatus}
              initialPolicyId={initialPolicyId}
              onInitialPolicyConsumed={clearPolicyParam}
            />
          )}
          {tab === 'pools' && (
            <SharedQuotaPoolsPanel
              api={api}
              client={guardedClient}
              credential={credential}
              lang={lang}
              readOnly={readOnly}
              workspaceBarLeading={workspaceBarLeading}
              workspaceBarActions={workspaceBarActions}
              refreshTrigger={refreshTrigger}
              onNavigateToKey={onNavigateToKey}
              onStatusRefreshNeeded={refreshStatus}
              initialPoolId={initialPoolId}
              onInitialPoolConsumed={clearPoolParam}
            />
          )}
          {tab === 'global' && (
            <GlobalGovernancePanel
              api={api}
              lang={lang}
              readOnly={readOnly}
              status={status}
              workspaceBarLeading={workspaceBarLeading}
              workspaceBarActions={workspaceBarActions}
              refreshTrigger={refreshTrigger}
              onStatusRefreshNeeded={refreshStatus}
              onDirtyChange={handleGlobalDirtyChange}
            />
          )}
        </>
      )}

      <Modal
        open={visible && Boolean(pendingAction)}
        width={440}
        title={g(lang, 'uxUnsavedGlobalTitle')}
        onClose={() => setPendingAction(null)}
        footer={
          <div className={styles.inlineActions}>
            <Button
              type="button"
              variant="ghost"
              size="sm"
              data-testid="governance-unsaved-confirm-cancel"
              onClick={() => setPendingAction(null)}
            >
              {g(lang, 'cancel')}
            </Button>
            <Button
              type="button"
              variant="danger"
              size="sm"
              data-testid="governance-unsaved-confirm-continue"
              onClick={confirmPendingAction}
            >
              {g(lang, 'uxUnsavedGlobalContinue')}
            </Button>
          </div>
        }
      >
        <div className={styles.subViewStack} data-testid="governance-unsaved-confirm-modal">
          <p>{g(lang, 'uxUnsavedGlobalBody')}</p>
        </div>
      </Modal>
    </section>
  );
}
