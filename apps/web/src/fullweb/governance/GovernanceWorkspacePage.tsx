// Stage 5A governance workspace page mounted at the retained `/policies` route.
// Loads the governance capability once, then gates the three panels on the
// installation mode: External installs get an explanatory notice with zero
// write requests, incomplete installs wait for setup, a disabled gateway shows
// a read-only banner, and an enabled gateway gets the full tabbed console.
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { useNavigate } from 'react-router-dom';
import { Button } from '@/components/ui/Button';
import { PageControlBar } from '@/components/common/PageControlBar';
import { SegmentedTabs, type SegmentedTabItem } from '@/components/ui/SegmentedTabs';
import { governanceText as g } from '../../i18n/governanceWorkspace';
import { useFullWebLanguage } from '../useFullWebLanguage';
import {
  createGovernanceApi,
  deriveGovernanceCapability,
  formatGovernanceError,
  type GovernanceApi,
  type GovernanceCapabilityState,
  type GovernanceStatusView,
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
}

type WorkspaceTab = 'policies' | 'pools' | 'global';

function capabilityFromStatus(
  status: GovernanceStatusView | null,
  error?: unknown
): GovernanceCapabilityState {
  return deriveGovernanceCapability(status, error);
}

export function GovernanceWorkspacePage({
  client,
  credential,
  onUnauthorized,
}: GovernanceWorkspacePageProps) {
  const lang = useFullWebLanguage();
  const navigate = useNavigate();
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
    // eslint-disable-next-line react-hooks/refs -- the guard reads onUnauthorizedRef only when a request rejects, never during render
    () => createGovernanceApi(guardedClient, { kind: 'admin', value: credential }),
    [guardedClient, credential]
  );
  const [capability, setCapability] = useState<GovernanceCapabilityState>({ kind: 'loading' });
  const [tab, setTab] = useState<WorkspaceTab>('policies');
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
      try {
        const status = await api.getStatus();
        if (!mountedRef.current || requestSeq.current !== seq) return;
        setCapability(capabilityFromStatus(status));
      } catch (err) {
        if (!mountedRef.current || requestSeq.current !== seq) return;
        setCapability(capabilityFromStatus(null, err));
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
        setCapability(capabilityFromStatus(next));
      })
      .catch((err) => {
        if (!mountedRef.current || requestSeq.current !== seq) return;
        setCapability(capabilityFromStatus(null, err));
      });
  }, [api]);

  const onNavigateToKey = useCallback(
    (apiKeyId: string) => {
      navigate(`/api-keys?key=${encodeURIComponent(apiKeyId)}`);
    },
    [navigate]
  );

  const refreshStatus = useCallback(() => {
    void loadStatus({ silent: true });
  }, [loadStatus]);

  const handleWorkspaceRefresh = useCallback(() => {
    if (capability.kind === 'embedded_enabled' || capability.kind === 'embedded_disabled') {
      void loadStatus({ silent: true });
      setRefreshTrigger((n) => n + 1);
      return;
    }
    void loadStatus();
  }, [capability.kind, loadStatus]);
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
      { id: 'global', label: g(lang, 'tabGlobal'), testId: 'governance-tab-global' },
    ],
    [lang]
  );

  const controlBar = (
    <PageControlBar
      testId="governance-control-bar"
      leading={
        <div>
          <h1 className={styles.cardTitle}>{g(lang, 'title')}</h1>
          <p className={styles.cardHelp}>{g(lang, 'description')}</p>
        </div>
      }
      actions={
        <Button
          variant="secondary"
          size="sm"
          onClick={handleWorkspaceRefresh}
          disabled={capability.kind === 'loading'}
        >
          {g(lang, 'refresh')}
        </Button>
      }
    />
  );

  if (capability.kind === 'loading') {
    return (
      <div className={styles.page} data-testid="governance-workspace">
        {controlBar}
        <div className={`${styles.banner} ${styles.bannerInfo}`} role="status" data-testid="governance-loading">
          <span className={styles.spinner} aria-hidden="true" />
          <p className={styles.bannerText}>{g(lang, 'statusLoading')}</p>
        </div>
      </div>
    );
  }

  if (capability.kind === 'external_unsupported') {
    return (
      <div className={styles.page} data-testid="governance-workspace">
        {controlBar}
        <div
          className={`${styles.banner} ${styles.bannerInfo}`}
          role="status"
          data-testid="governance-external-unsupported"
        >
          <div>
            <p className={styles.bannerTitle}>{g(lang, 'statusExternalUnsupported')}</p>
            <p className={styles.bannerText}>{g(lang, 'statusExternalUnsupportedHelp')}</p>
          </div>
        </div>
      </div>
    );
  }

  if (capability.kind === 'incomplete') {
    return (
      <div className={styles.page} data-testid="governance-workspace">
        {controlBar}
        <div
          className={`${styles.banner} ${styles.bannerWarning}`}
          role="status"
          data-testid="governance-incomplete"
        >
          <div>
            <p className={styles.bannerTitle}>{g(lang, 'statusIncomplete')}</p>
            <p className={styles.bannerText}>{g(lang, 'statusIncompleteHelp')}</p>
          </div>
        </div>
      </div>
    );
  }

  if (capability.kind === 'error') {
    return (
      <div className={styles.page} data-testid="governance-workspace">
        {controlBar}
        <div
          className={`${styles.banner} ${styles.bannerDanger}`}
          role="alert"
          data-testid="governance-error"
        >
          <div>
            <p className={styles.bannerTitle}>{g(lang, 'statusError')}</p>
            <p className={styles.bannerText}>{formatGovernanceError(capability.error, lang)}</p>
            <div className={styles.bannerActions}>
              <Button size="sm" variant="secondary" onClick={() => void loadStatus()}>
                {g(lang, 'retry')}
              </Button>
            </div>
          </div>
        </div>
      </div>
    );
  }

  const readOnly = capability.kind === 'embedded_disabled';

  return (
    <div className={styles.page} data-testid="governance-workspace">
      {controlBar}

      {capability.kind === 'embedded_disabled' && (
        <div
          className={`${styles.banner} ${styles.bannerWarning}`}
          role="status"
          data-testid="governance-disabled-banner"
        >
          <div>
            <p className={styles.bannerTitle}>{g(lang, 'statusEmbeddedDisabled')}</p>
            <p className={styles.bannerText}>{g(lang, 'statusEmbeddedDisabledHelp')}</p>
          </div>
        </div>
      )}

      <div className={styles.controlBar}>
        <SegmentedTabs<WorkspaceTab>
          items={tabs}
          activeTab={tab}
          ariaLabel={g(lang, 'title')}
          onChange={setTab}
          idBase="governance-tabs"
          size="sm"
        />
      </div>

      {tab === 'policies' && (
        <GovernancePoliciesPanel
          api={api}
          lang={lang}
          readOnly={readOnly}
          hideRefreshButton
          refreshTrigger={refreshTrigger}
          onNavigateToKey={onNavigateToKey}
          onDataChanged={refreshStatus}
        />
      )}
      {tab === 'pools' && (
        <SharedQuotaPoolsPanel
          api={api}
          client={guardedClient}
          lang={lang}
          readOnly={readOnly}
          hideRefreshButton
          refreshTrigger={refreshTrigger}
          onNavigateToKey={onNavigateToKey}
          onDataChanged={refreshStatus}
        />
      )}
      {tab === 'global' && (
        <GlobalGovernancePanel
          api={api}
          lang={lang}
          readOnly={readOnly}
          status={status}
          hideRefreshButton
          refreshTrigger={refreshTrigger}
          onDataChanged={refreshStatus}
        />
      )}
    </div>
  );
}
