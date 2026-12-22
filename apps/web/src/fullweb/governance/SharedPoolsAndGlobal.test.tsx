import { act, create, type ReactTestInstance, type ReactTestRenderer } from 'react-test-renderer';
import { MemoryRouter, useLocation, useNavigate } from 'react-router-dom';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { PublicApiError, createPublicApiClient, type PublicApiClient } from '../publicApi';
import {
  type GlobalConfigView,
  type GovernanceApi,
  type GovernanceStatusView,
  type KeyBindingView,
  type PoolView,
} from '../governanceApi';
import { governanceText as g } from '../../i18n/governanceWorkspace';
import { fullWebI18n, setFullWebLanguage } from '../../i18n/fullweb';
import type { Key } from '../freshKeyMetadata';
import { GovernanceWorkspacePage } from './GovernanceWorkspacePage';
import { SharedQuotaPoolsPanel } from './SharedQuotaPoolsPanel';
import { GlobalGovernancePanel } from './GlobalGovernancePanel';
import { FreshManagedResources } from '../FreshManagedResources';


vi.mock('@/components/ui/Modal', () => ({
  Modal: ({
    open,
    title,
    footer,
    children,
  }: {
    open: boolean;
    title?: unknown;
    footer?: unknown;
    children?: unknown;
  }) =>
    open ? (
      <div data-testid="mock-modal" data-modal-title={typeof title === 'string' ? title : ''}>
        {title as never}
        {children as never}
        {footer as never}
      </div>
    ) : null,
}));

vi.mock('@/components/ui/Drawer', () => ({
  Drawer: ({
    open,
    title,
    footer,
    children,
  }: {
    open: boolean;
    title?: unknown;
    footer?: unknown;
    children?: unknown;
  }) =>
    open ? (
      <div data-testid="mock-drawer" data-drawer-title={typeof title === 'string' ? title : ''}>
        {title as never}
        {children as never}
        {footer as never}
      </div>
    ) : null,
}));
vi.mock('./GovernancePoliciesPanel', () => ({
  GovernancePoliciesPanel: (props: {
    readOnly: boolean;
    onNavigateToKey?: (apiKeyId: string) => void;
    onDataChanged?: () => void;
  }) => (
    <div data-testid="policies-panel-stub" data-readonly={String(props.readOnly)}>
      <button
        type="button"
        data-testid="policies-navigate-key"
        onClick={() => props.onNavigateToKey?.('key-1')}
      />
      <button type="button" data-testid="policies-notify-changed" onClick={props.onDataChanged} />
    </div>
  ),
}));

const context = { basePath: '/console', apiBase: '/console/api/v2', revision: 1 };
const credential = { kind: 'admin' as const, value: 'test-admin' };
const poolId = 'p'.repeat(32);
const policyId = 'a'.repeat(32);
const keyId = 'k'.repeat(32);
const secondKeyId = 'm'.repeat(32);

const enabledStatus: GovernanceStatusView = {
  supported: true,
  enforcementEnabled: true,
  mode: 'new_managed',
  reason: '',
  revision: 5,
  restoreEpoch: 2,
  evaluatedAtMs: 1000,
  usageWatermark: { state: 'current', evaluatedAtMs: 1000 },
};

const disabledStatus: GovernanceStatusView = {
  ...enabledStatus,
  enforcementEnabled: false,
};

const externalStatus: GovernanceStatusView = {
  ...enabledStatus,
  supported: false,
  enforcementEnabled: false,
  mode: 'connect_external',
  reason: 'governance_unsupported_in_external_mode',
};

const poolRule: PoolView['rules'][number] = {
  id: 'r'.repeat(32),
  metric: 'request',
  enforcement: 'soft',
  action: 'reject',
  durability: 'none',
  limitValue: 100,
  window: { kind: 'rolling', durationMs: 60000 },
};

const basePool: PoolView = {
  id: poolId,
  name: 'Team pool',
  revision: 2,
  state: 'active',
  rules: [poolRule],
  memberCount: 1,
  memberIds: [keyId],
  createdAtMs: 1000,
  updatedAtMs: 2000,
};

const keyOne: Key = {
  id: keyId,
  requestId: 'a'.repeat(32),
  maskedPreview: 'cpamp_sk_…1111',
  createdAtMs: 1000,
  managerState: 'persisted',
  runtimeState: 'effective_observed',
  name: 'Key One',
  nameRevision: 2,
  lifecycle: 'active',
  origin: 'workspace',
};

const keyTwo: Key = {
  ...keyOne,
  id: secondKeyId,
  requestId: 'b'.repeat(32),
  maskedPreview: 'cpamp_sk_…2222',
  name: 'Key Two',
};

const supersededKey: Key = {
  ...keyOne,
  id: 's'.repeat(32),
  requestId: 'c'.repeat(32),
  maskedPreview: 'cpamp_sk_…3333',
  name: 'Old Key',
  lifecycle: 'superseded',
};

function makeGovernanceApi(overrides: Partial<GovernanceApi> = {}): GovernanceApi {
  return {
    credential,
    getStatus: vi.fn(async () => enabledStatus),
    listPolicies: vi.fn(async () => []),
    getPolicy: vi.fn(async () => {
      throw new PublicApiError('http', 404, undefined, 'governance_not_found');
    }),
    listPolicyBindings: vi.fn(async () => ({ policyId, bindings: [] })),
    createPolicy: vi.fn(async () => {
      throw new Error('not used');
    }),
    updatePolicy: vi.fn(async () => {
      throw new Error('not used');
    }),
    setPolicyState: vi.fn(async () => {
      throw new Error('not used');
    }),
    deletePolicy: vi.fn(async () => undefined),
    pauseKey: vi.fn(async () => ({})),
    resumeKey: vi.fn(async () => ({})),
    setKeyExpiry: vi.fn(async () => ({})),
    bindKeyPolicy: vi.fn(async () => ({} as KeyBindingView)),
    unbindKeyPolicy: vi.fn(async () => undefined),
    getKeyEffectivePolicy: vi.fn(async () => {
      throw new Error('not used');
    }),
    getGlobalConfig: vi.fn(async (): Promise<GlobalConfigView> => ({
      revision: 5,
      updatedAtMs: 2000,
      globalAccess: {
        ipAccess: { mode: 'allowlist', cidrs: ['10.0.0.0/8'] },
      },
      globalTraffic: { globalRpm: 300 },
    })),
    updateGlobalConfig: vi.fn(async (): Promise<GlobalConfigView> => ({
      revision: 6,
      updatedAtMs: 3000,
    })),
    listPools: vi.fn(async () => [basePool]),
    getPool: vi.fn(async () => basePool),
    createPool: vi.fn(async (req) => ({
      id: 'n'.repeat(32),
      name: req.name,
      revision: 1,
      state: 'active' as const,
      rules: req.rules,
      memberCount: 0,
      memberIds: [],
      createdAtMs: 1000,
      updatedAtMs: 1000,
    })),
    updatePool: vi.fn(async (id, req) => ({
      ...basePool,
      id,
      name: req.name,
      revision: 3,
      rules: req.rules,
    })),
    setPoolState: vi.fn(async (id, req) => ({
      ...basePool,
      id,
      revision: 3,
      state: req.state,
    })),
    deletePool: vi.fn(async () => undefined),
    addPoolMember: vi.fn(async (id, key) => ({
      poolId: id,
      apiKeyId: key,
      created: true,
      createdAtMs: 1000,
    })),
    removePoolMember: vi.fn(async () => undefined),
    bumpRestoreEpoch: vi.fn(async () => ({
      restoreEpoch: 3,
      governanceRevision: 6,
      updatedAtMs: 3000,
      enforcementStatus: 'pending',
    })),
    ...overrides,
  };
}

function makeClient(): { client: PublicApiClient; get: ReturnType<typeof vi.fn> } {
  const get = vi.fn(async () => ({ keys: [keyOne, keyTwo, supersededKey] }));
  const client = {
    credential,
    get,
    post: vi.fn(),
    put: vi.fn(),
    delete: vi.fn(),
  } as unknown as PublicApiClient;
  return { client, get };
}

function textOf(node: ReactTestInstance): string {
  return node.children
    .map((child) => (typeof child === 'string' ? child : textOf(child)))
    .join('');
}

function buttonByText(renderer: ReactTestRenderer, label: string): ReactTestInstance {
  const node = renderer.root
    .findAllByType('button')
    .find((candidate) => candidate.props['aria-label'] === label || textOf(candidate) === label);
  if (!node) throw new Error(`button not found: ${label}`);
  return node;
}

function buttonByTestId(renderer: ReactTestRenderer, testId: string): ReactTestInstance {
  const node = renderer.root
    .findAllByType('button')
    .find((candidate) => candidate.props['data-testid'] === testId);
  if (!node) throw new Error(`button not found: ${testId}`);
  return node;
}

/** A minimal typed PublicApiClient backed by a resource switch for page tests. */
function clientForResources(
  status: GovernanceStatusView,
  overrides: Partial<Record<string, unknown>> = {}
): PublicApiClient {
  const globalConfig: GlobalConfigView = {
    revision: 5,
    updatedAtMs: 2000,
    globalAccess: { ipAccess: { mode: 'allowlist', cidrs: ['10.0.0.0/8'] } },
    globalTraffic: { globalRpm: 300 },
  };
  const get = vi.fn(async (resource: string) => {
    if (resource in overrides) return overrides[resource];
    if (resource === 'cpamp/governance/status') return status;
    if (resource === 'cpamp/governance/pools') return { pools: [basePool] };
    if (resource === `cpamp/governance/pools/${poolId}`) return basePool;
    if (resource === 'cpamp/governance/global') return globalConfig;
    if (resource === 'cpamp/governance/policies') return { policies: [] };
    if (resource === 'api-keys') return { keys: [keyOne, keyTwo, supersededKey] };
    throw new Error(`unexpected GET ${resource}`);
  });
  return { get, post: vi.fn(), put: vi.fn(), delete: vi.fn() } as unknown as PublicApiClient;
}

function LocationProbe() {
  const location = useLocation();
  return <div data-testid="location">{location.pathname + location.search}</div>;
}

function deferred<T>() {
  let resolve!: (value: T) => void;
  const promise = new Promise<T>((res) => {
    resolve = res;
  });
  return { promise, resolve };
}

function rejectableDeferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

async function flush() {
  await act(async () => {
    // A macrotask drains the mocked fetch promises chained through the API.
    await new Promise<void>((resolve) => {
      setTimeout(resolve, 0);
    });
  });
}

describe('Stage 5A pools and global governance', () => {
  let renderer: ReactTestRenderer | null = null;

  beforeEach(async () => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    vi.stubGlobal('window', {
      location: new URL('https://manager.example/console'),
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
    });
    setFullWebLanguage('en');
    await fullWebI18n.changeLanguage('en');
  });

  afterEach(async () => {
    if (renderer) {
      await act(async () => renderer?.unmount());
      renderer = null;
    }
    vi.unstubAllGlobals();
  });

  describe('GovernanceWorkspacePage capability gating', () => {
    async function mountPage(client: PublicApiClient) {
      await act(async () => {
        renderer = create(
          <MemoryRouter initialEntries={['/policies']}>
            <GovernanceWorkspacePage client={client} credential="test-admin" />
            <LocationProbe />
          </MemoryRouter>
        );
      });
      await flush();
    }

    it('renders the External Mode notice with zero governance writes', async () => {
      const statusSpy = vi.fn(async () => externalStatus);
      const api = makeGovernanceApi({ getStatus: statusSpy });
      const transport = vi.fn<typeof fetch>().mockImplementation((url) => {
        if (String(url).endsWith('/cpamp/governance/status')) {
          return Promise.resolve(Response.json(externalStatus));
        }
        return Promise.reject(new Error(`unexpected request ${String(url)}`));
      });
      const client = createPublicApiClient(() => context, transport);
      await act(async () => {
        renderer = create(
          <MemoryRouter initialEntries={['/policies']}>
            <GovernanceWorkspacePage client={client} credential="test-admin" />
          </MemoryRouter>
        );
      });
      await flush();
      expect(statusSpy).not.toHaveBeenCalled();
      const text = JSON.stringify(renderer!.toJSON());
      expect(text).toContain(g('en', 'statusExternalUnsupported'));
      expect(renderer!.root.findByProps({ 'data-testid': 'governance-external-unsupported' })).toBeTruthy();
      expect(renderer!.root.findAllByProps({ 'data-testid': 'governance-tab-policies' })).toHaveLength(0);
      expect(renderer!.root.findAllByProps({ 'data-testid': 'policies-panel-stub' })).toHaveLength(0);
      // Only the single GET status probe is sent; no policy/pool/global writes.
      expect(transport).toHaveBeenCalledTimes(1);
      expect(transport.mock.calls[0][0]).toBe(
        'https://manager.example/console/api/v2/cpamp/governance/status'
      );
      expect(transport.mock.calls[0][1]?.method).toBe('GET');
      expect(api.listPolicies).not.toHaveBeenCalled();
    });

    it('renders the pre-completion notice for an incomplete install', async () => {
      const client = clientForResources({
        ...enabledStatus,
        supported: false,
        reason: 'governance_not_ready',
      });
      await mountPage(client);
      expect(renderer!.root.findByProps({ 'data-testid': 'governance-incomplete' })).toBeTruthy();
      const text = JSON.stringify(renderer!.toJSON());
      expect(text).toContain(g('en', 'statusIncomplete'));
      expect(renderer!.root.findAllByProps({ 'data-testid': 'governance-tab-pools' })).toHaveLength(0);
    });

    it('shows the read-only banner and passes readOnly to child panels when embedded_disabled', async () => {
      await mountPage(clientForResources(disabledStatus));
      expect(renderer!.root.findByProps({ 'data-testid': 'governance-disabled-banner' })).toBeTruthy();
      expect(
        renderer!.root.findByProps({ 'data-testid': 'policies-panel-stub' }).props['data-readonly']
      ).toBe('true');
      await act(async () => {
        renderer!.root
          .findByProps({ 'data-testid': 'governance-tab-pools' })
          .props.onClick({ preventDefault: vi.fn() });
      });
      await flush();
      expect(renderer!.root.findByType(SharedQuotaPoolsPanel).props.readOnly).toBe(true);
      await act(async () => {
        renderer!.root
          .findByProps({ 'data-testid': 'governance-tab-global' })
          .props.onClick({ preventDefault: vi.fn() });
      });
      await flush();
      expect(renderer!.root.findByType(GlobalGovernancePanel).props.readOnly).toBe(true);
    });

    it('switches between policies, shared pools and global tabs when embedded_enabled', async () => {
      await mountPage(clientForResources(enabledStatus));
      expect(renderer!.root.findAllByProps({ 'data-testid': 'governance-disabled-banner' })).toHaveLength(0);
      expect(
        renderer!.root.findByProps({ 'data-testid': 'policies-panel-stub' }).props['data-readonly']
      ).toBe('false');
      expect(renderer!.root.findByProps({ 'data-testid': 'governance-control-bar' })).toBeTruthy();

      await act(async () => {
        renderer!.root
          .findByProps({ 'data-testid': 'governance-tab-pools' })
          .props.onClick({ preventDefault: vi.fn() });
      });
      await flush();
      const poolsPanel = renderer!.root.findByType(SharedQuotaPoolsPanel);
      expect(poolsPanel.props.readOnly).toBe(false);
      expect(renderer!.root.findAllByProps({ 'data-testid': 'policies-panel-stub' })).toHaveLength(0);

      await act(async () => {
        renderer!.root
          .findByProps({ 'data-testid': 'governance-tab-global' })
          .props.onClick({ preventDefault: vi.fn() });
      });
      await flush();
      const globalPanel = renderer!.root.findByType(GlobalGovernancePanel);
      expect(globalPanel.props.status?.restoreEpoch).toBe(2);
      expect(renderer!.root.findAllByProps({ 'data-testid': 'shared-quota-pools-panel' })).toHaveLength(0);
    });

    it('navigates to the API key route with the key id in the query string only', async () => {
      await mountPage(clientForResources(enabledStatus));
      await act(async () => {
        renderer!.root
          .findByProps({ 'data-testid': 'policies-navigate-key' })
          .props.onClick();
      });
      expect(renderer!.root.findByProps({ 'data-testid': 'location' }).props.children).toBe(
        '/api-keys?key=key-1'
      );
    });
  });

  describe('SharedQuotaPoolsPanel', () => {
    async function mountPools(api: GovernanceApi, client: PublicApiClient) {
      await act(async () => {
        renderer = create(
          <SharedQuotaPoolsPanel
            api={api}
            client={client}
            lang="en"
            readOnly={false}
            onNavigateToKey={vi.fn()}
            onDataChanged={vi.fn()}
          />
        );
      });
      await flush();
    }

    it('lists pools, filters them and opens the detail drawer with member key details', async () => {
      const api = makeGovernanceApi();
      const { client, get } = makeClient();
      const onNavigate = vi.fn();
      await act(async () => {
        renderer = create(
          <SharedQuotaPoolsPanel
            api={api}
            client={client}
            lang="en"
            readOnly={false}
            onNavigateToKey={onNavigate}
            onDataChanged={vi.fn()}
          />
        );
      });
      await flush();
      expect(api.listPools).toHaveBeenCalledTimes(1);
      expect(renderer!.root.findByProps({ 'data-testid': `pool-row-${poolId}` })).toBeTruthy();

      await act(async () => {
        buttonByText(renderer!, g('en', 'view')).props.onClick();
      });
      await flush();
      expect(api.getPool).toHaveBeenCalledWith(poolId);
      expect(get).toHaveBeenCalledWith('api-keys', credential);
      const detail = renderer!.root.findByProps({ 'data-testid': 'pool-detail-drawer' });
      expect(detail).toBeTruthy();
      expect(JSON.stringify(renderer!.toJSON())).toContain('Key One');
      expect(JSON.stringify(renderer!.toJSON())).toContain(g('en', 'enforcementSoft'));

      await act(async () => {
        renderer!.root.findByProps({ 'data-testid': `pool-member-jump-${keyId}` }).props.onClick();
      });
      expect(onNavigate).toHaveBeenCalledWith(keyId);
    });

    it('filters pools by search and state, and switches between table and card views', async () => {
      const disabledPool: PoolView = {
        ...basePool,
        id: 'd'.repeat(32),
        name: 'Dormant pool',
        state: 'disabled',
        memberCount: 0,
        memberIds: [],
      };
      const api = makeGovernanceApi({ listPools: vi.fn(async () => [basePool, disabledPool]) });
      const { client } = makeClient();
      await mountPools(api, client);
      expect(renderer!.root.findByProps({ 'data-testid': `pool-row-${basePool.id}` })).toBeTruthy();
      expect(renderer!.root.findByProps({ 'data-testid': `pool-row-${disabledPool.id}` })).toBeTruthy();

      await act(async () => {
        renderer!.root
          .findByProps({ 'data-testid': 'pool-filter-disabled' })
          .props.onClick();
      });
      expect(renderer!.root.findAllByProps({ 'data-testid': `pool-row-${basePool.id}` })).toHaveLength(0);
      expect(renderer!.root.findByProps({ 'data-testid': `pool-row-${disabledPool.id}` })).toBeTruthy();

      await act(async () => {
        renderer!.root.findByProps({ 'data-testid': 'pool-filter-all' }).props.onClick();
      });
      const searchInput = renderer!.root
        .findAllByType('input')
        .find((node) => node.props['aria-label'] === g('en', 'poolSearchPlaceholder'))!;
      await act(async () => {
        searchInput.props.onChange({ target: { value: 'dormant' } });
      });
      expect(renderer!.root.findAllByProps({ 'data-testid': `pool-row-${basePool.id}` })).toHaveLength(0);
      expect(renderer!.root.findByProps({ 'data-testid': 'pool-row-' + disabledPool.id })).toBeTruthy();

      await act(async () => {
        renderer!.root.findByProps({ 'data-testid': 'pool-view-cards' }).props.onClick();
      });
      expect(
        renderer!.root.findByProps({ 'data-testid': `pool-card-${disabledPool.id}` })
      ).toBeTruthy();
    });

    it('toggles the pool state with the expected revision', async () => {
      const api = makeGovernanceApi();
      const { client } = makeClient();
      await mountPools(api, client);
      await act(async () => {
        buttonByText(renderer!, g('en', 'poolStateDeactivate')).props.onClick();
      });
      await flush();
      expect(api.setPoolState).toHaveBeenCalledWith(poolId, {
        expectedRevision: 2,
        state: 'disabled',
      });
    });

    it('adds an available non-revoked member and surfaces 409 governance_pool_limit_exceeded', async () => {
      const addPoolMember = vi.fn(async (id: string, key: string) => ({
        poolId: id,
        apiKeyId: key,
        created: true,
        createdAtMs: 1000,
      }));
      const api = makeGovernanceApi({ addPoolMember });
      const { client } = makeClient();
      await mountPools(api, client);
      await act(async () => {
        buttonByText(renderer!, g('en', 'view')).props.onClick();
      });
      await flush();
      const select = renderer!.root.findByProps({ 'data-testid': 'pool-add-member-select' });
      // Only the non-member, non-superseded key can be chosen.
      const optionValues = select.findAllByType('option').map((option) => option.props.value);
      expect(optionValues).toContain(keyTwo.id);
      expect(optionValues).not.toContain(supersededKey.id);
      expect(optionValues).not.toContain(keyId);
      await act(async () => {
        select.props.onChange({ target: { value: secondKeyId } });
      });
      await act(async () => {
        renderer!.root.findByProps({ 'data-testid': 'pool-add-member-button' }).props.onClick();
      });
      await flush();
      expect(addPoolMember).toHaveBeenCalledWith(poolId, secondKeyId);

      addPoolMember.mockRejectedValueOnce(
        new PublicApiError('http', 409, undefined, 'governance_pool_limit_exceeded')
      );
      await act(async () => {
        renderer!.root
          .findByProps({ 'data-testid': 'pool-add-member-select' })
          .props.onChange({ target: { value: secondKeyId } });
      });
      await act(async () => {
        renderer!.root.findByProps({ 'data-testid': 'pool-add-member-button' }).props.onClick();
      });
      await flush();
      expect(JSON.stringify(renderer!.toJSON())).toContain(g('en', 'errorPoolLimitExceeded'));
    });

    it('removes a pool member', async () => {
      const removePoolMember = vi.fn(async () => undefined);
      const api = makeGovernanceApi({ removePoolMember });
      const { client } = makeClient();
      await mountPools(api, client);
      await act(async () => {
        buttonByText(renderer!, g('en', 'view')).props.onClick();
      });
      await flush();
      const row = buttonByTestId(renderer!, `pool-remove-member-${keyId}`);
      await act(async () => {
        row.props.onClick();
      });
      await flush();
      expect(removePoolMember).toHaveBeenCalledWith(poolId, keyId);
    });

    it('creates a pool with an explicit soft rule payload and validates FC-01 matrix inputs', async () => {
      const createPool = vi.fn(async (req: Parameters<GovernanceApi['createPool']>[0]) => ({
        id: 'n'.repeat(32),
        name: req.name,
        revision: 1,
        state: 'active' as const,
        rules: req.rules,
        memberCount: 0,
        memberIds: [],
        createdAtMs: 1000,
        updatedAtMs: 1000,
      }));
      const api = makeGovernanceApi({ createPool });
      const { client } = makeClient();
      await mountPools(api, client);
      await act(async () => {
        buttonByText(renderer!, g('en', 'poolCreateAction')).props.onClick();
      });
      expect(renderer!.root.findByProps({ 'data-testid': 'pool-editor-modal' })).toBeTruthy();

      await act(async () => {
        renderer!.root
          .findByProps({ 'data-testid': 'pool-name-input' })
          .props.onChange({ target: { value: 'Shared requests' } });
      });
      // Default soft/rolling rule with limit 50 → valid create.
      await act(async () => {
        renderer!.root
          .findByProps({ 'data-testid': 'pool-rule-limit-0' })
          .props.onChange({ target: { value: '50' } });
      });
      await act(async () => {
        renderer!.root.findByType('form').props.onSubmit({ preventDefault: vi.fn() });
      });
      await flush();
      expect(createPool).toHaveBeenCalledTimes(1);
      expect(createPool).toHaveBeenCalledWith({
        name: 'Shared requests',
        rules: [
          {
            metric: 'request',
            enforcement: 'soft',
            action: 'reject',
            durability: 'none',
            limitValue: 50,
            window: { kind: 'rolling', durationMs: 60000 },
          },
        ],
      });
    });

    it('rejects a hard rolling request rule above 10000 and coerces token metrics to soft', async () => {
      const createPool = vi.fn();
      const api = makeGovernanceApi({ createPool });
      const { client } = makeClient();
      await mountPools(api, client);
      await act(async () => {
        buttonByText(renderer!, g('en', 'poolCreateAction')).props.onClick();
      });
      await act(async () => {
        renderer!.root
          .findByProps({ 'data-testid': 'pool-name-input' })
          .props.onChange({ target: { value: 'Hard pool' } });
      });
      await act(async () => {
        renderer!.root
          .findByProps({ 'data-testid': 'pool-rule-enforcement-0' })
          .props.onChange({ target: { value: 'hard' } });
      });
      await act(async () => {
        renderer!.root
          .findByProps({ 'data-testid': 'pool-rule-limit-0' })
          .props.onChange({ target: { value: '10001' } });
      });
      await act(async () => {
        renderer!.root.findByType('form').props.onSubmit({ preventDefault: vi.fn() });
      });
      await flush();
      expect(createPool).not.toHaveBeenCalled();
      expect(renderer!.root.findByProps({ 'data-testid': 'pool-editor-error' })).toBeTruthy();

      // Switching the metric to token removes the hard option and resets to soft.
      await act(async () => {
        renderer!.root
          .findByProps({ 'data-testid': 'pool-rule-metric-0' })
          .props.onChange({ target: { value: 'token' } });
      });
      const enforcementSelect = renderer!.root.findByProps({
        'data-testid': 'pool-rule-enforcement-0',
      });
      expect(enforcementSelect.props.value).toBe('soft');
      const optionValues = enforcementSelect
        .findAllByType('option')
        .map((option) => option.props.value);
      expect(optionValues).toContain('soft');
      expect(optionValues).not.toContain('hard');
    });

    it('updates a pool with the expected revision and preserves rule ids', async () => {
      const updatePool = vi.fn(async (id: string, req: Parameters<GovernanceApi['updatePool']>[1]) => ({
        ...basePool,
        id,
        name: req.name,
        revision: 3,
        rules: req.rules,
      }));
      const api = makeGovernanceApi({ updatePool });
      const { client } = makeClient();
      await mountPools(api, client);
      await act(async () => {
        buttonByText(renderer!, g('en', 'edit')).props.onClick();
      });
      await act(async () => {
        renderer!.root.findByType('form').props.onSubmit({ preventDefault: vi.fn() });
      });
      await flush();
      expect(updatePool).toHaveBeenCalledWith(poolId, {
        expectedRevision: 2,
        name: 'Team pool',
        rules: [
          {
            id: poolRule.id,
            metric: 'request',
            enforcement: 'soft',
            action: 'reject',
            durability: 'none',
            limitValue: 100,
            window: { kind: 'rolling', durationMs: 60000 },
          },
        ],
      });
    });

    it('blocks deleting a pool with members and surfaces a 409 governance_pool_in_use', async () => {
      const deletePool = vi.fn(async () => {
        throw new PublicApiError('http', 409, undefined, 'governance_pool_in_use');
      });
      const api = makeGovernanceApi({ deletePool });
      const { client } = makeClient();
      await mountPools(api, client);
      await act(async () => {
        buttonByText(renderer!, g('en', 'delete')).props.onClick();
      });
      expect(renderer!.root.findByProps({ 'data-testid': 'pool-delete-guard' }).props.children).toBe(
        g('en', 'poolDeleteGuardMembers', { count: 1 })
      );
      expect(
        renderer!.root.findByProps({ 'data-testid': 'pool-delete-confirm' }).props.disabled
      ).toBe(true);
      await act(async () => {
        buttonByText(renderer!, g('en', 'cancel')).props.onClick();
      });
      // With no members the delete is attempted; a server-side in-use refusal is surfaced.
      const noMemberPool: PoolView = {
        ...basePool,
        state: 'disabled',
        memberCount: 0,
        memberIds: [],
      };
      const api2 = makeGovernanceApi({
        deletePool,
        listPools: vi.fn(async () => [noMemberPool]),
        getPool: vi.fn(async () => noMemberPool),
      });
      await act(async () => renderer!.unmount());
      await mountPools(api2, client);
      await act(async () => {
        buttonByText(renderer!, g('en', 'delete')).props.onClick();
      });
      expect(
        renderer!.root.findByProps({ 'data-testid': 'pool-delete-confirm' }).props.disabled
      ).toBe(false);
      await act(async () => {
        renderer!.root.findByProps({ 'data-testid': 'pool-delete-confirm' }).props.onClick();
      });
      await flush();
      expect(deletePool).toHaveBeenCalledWith(poolId, 2);
      expect(JSON.stringify(renderer!.toJSON())).toContain(g('en', 'errorPoolInUse'));
    });

    it('R1398-02: ignores a late getPool response after switching pools', async () => {
      const poolBId = 'q'.repeat(32);
      const poolB: PoolView = {
        ...basePool,
        id: poolBId,
        name: 'Second pool',
        memberCount: 2,
        memberIds: [keyId, secondKeyId],
      };
      let resolveA: ((pool: PoolView) => void) | null = null;
      const getPool = vi.fn((id: string) => {
        if (id === poolId) {
          const pending = deferred<PoolView>();
          resolveA = pending.resolve;
          return pending.promise;
        }
        return Promise.resolve(poolB);
      });
      const api = makeGovernanceApi({
        listPools: vi.fn(async () => [basePool, poolB]),
        getPool,
      });
      const { client } = makeClient();
      await mountPools(api, client);

      // Open Pool A: its detail request stays pending.
      await act(async () => {
        renderer!.root
          .findAllByType('button')
          .find((node) => textOf(node) === g('en', 'view'))!
          .props.onClick();
      });
      await act(async () => {
        buttonByText(renderer!, g('en', 'close')).props.onClick();
      });
      await flush();

      // Open Pool B, then let Pool A's stale response arrive.
      const viewButtons = renderer!.root
        .findAllByType('button')
        .filter((node) => textOf(node) === g('en', 'view'));
      expect(viewButtons).toHaveLength(2);
      await act(async () => {
        viewButtons[1].props.onClick();
      });
      await flush();
      expect(getPool).toHaveBeenCalledWith(poolBId);
      expect(JSON.stringify(renderer!.toJSON())).toContain(`pool-member-${secondKeyId}`);

      const before = JSON.stringify(renderer!.toJSON());
      expect(before).toContain(`pool-member-${secondKeyId}`);
      expect(before).toContain('Second pool');

      await act(async () => {
        resolveA?.(basePool);
      });
      await flush();
      const after = JSON.stringify(renderer!.toJSON());
      expect(after).toBe(before);
      // Pool B remains in the drawer; Pool A's name only exists in the list table.
      const drawer = renderer!.root.findByProps({ 'data-testid': 'mock-drawer' });
      expect(textOf(drawer)).toContain('Second pool');
      expect(textOf(drawer)).not.toContain('Team pool');
    });

    it('R1398-02: addMember awaits authoritative getPool reload and only confirms after it succeeds', async () => {
      const addPoolMember = vi.fn(async (id: string, key: string) => ({
        poolId: id,
        apiKeyId: key,
        created: true,
        createdAtMs: 1000,
      }));
      const getPool = vi.fn(async () =>
        getPool.mock.calls.length === 1
          ? basePool
          : {
              ...basePool,
              revision: 3,
              memberCount: 2,
              memberIds: [keyId, secondKeyId],
            }
      );
      const api = makeGovernanceApi({ addPoolMember, getPool });
      const { client } = makeClient();
      await mountPools(api, client);
      await act(async () => {
        buttonByText(renderer!, g('en', 'view')).props.onClick();
      });
      await flush();
      expect(getPool).toHaveBeenCalledTimes(1);
      await act(async () => {
        renderer!.root
          .findByProps({ 'data-testid': 'pool-add-member-select' })
          .props.onChange({ target: { value: secondKeyId } });
      });
      await act(async () => {
        renderer!.root.findByProps({ 'data-testid': 'pool-add-member-button' }).props.onClick();
      });
      await flush();
      expect(addPoolMember).toHaveBeenCalledWith(poolId, secondKeyId);
      expect(getPool).toHaveBeenCalledTimes(2);
      expect(
        renderer!.root.findAllByProps({ 'data-testid': `pool-member-${secondKeyId}` }).length
      ).toBeGreaterThan(0);
      expect(JSON.stringify(renderer!.toJSON())).toContain(g('en', 'poolAddMemberSuccess'));
    });

    it('R1398-02: failed post-mutation getPool shows an error and Retry instead of optimistic state', async () => {
      const removePoolMember = vi.fn(async () => undefined);
      const getPool = vi.fn(async () => {
        if (getPool.mock.calls.length === 1) return basePool;
        throw new PublicApiError('http', 500, undefined, 'governance_unavailable');
      });
      const api = makeGovernanceApi({ removePoolMember, getPool });
      const { client } = makeClient();
      await mountPools(api, client);
      await act(async () => {
        buttonByText(renderer!, g('en', 'view')).props.onClick();
      });
      await flush();
      await act(async () => {
        buttonByTestId(renderer!, `pool-remove-member-${keyId}`).props.onClick();
      });
      await flush();
      expect(removePoolMember).toHaveBeenCalledWith(poolId, keyId);
      const text = JSON.stringify(renderer!.toJSON());
      expect(text).not.toContain(g('en', 'poolRemoveMemberSuccess'));
      const drawer = renderer!.root.findByProps({ 'data-testid': 'pool-detail-drawer' });
      expect(textOf(drawer)).toContain(g('en', 'errorGeneric'));
      expect(buttonByText(renderer!, g('en', 'retry'))).toBeTruthy();
    });

    it('R1398-02: opening a pool drawer while getPool is pending shows loading, not list summary members', async () => {
      let resolveDetail: ((pool: PoolView) => void) | null = null;
      const getPool = vi.fn(() => {
        const pending = deferred<PoolView>();
        resolveDetail = pending.resolve;
        return pending.promise;
      });
      const api = makeGovernanceApi({ getPool });
      const { client } = makeClient();
      await mountPools(api, client);
      await act(async () => {
        buttonByText(renderer!, g('en', 'view')).props.onClick();
      });
      const drawer = renderer!.root.findByProps({ 'data-testid': 'pool-detail-drawer' });
      const pendingText = textOf(drawer);
      expect(pendingText).toContain(g('en', 'loading'));
      expect(pendingText).not.toContain(g('en', 'poolNoMembers'));
      await act(async () => {
        resolveDetail?.(basePool);
      });
      await flush();
      expect(JSON.stringify(renderer!.toJSON())).toContain(`pool-member-${keyId}`);
    });

    it('R1398-03: pool rule editor rejects unsafe / out-of-bounds numbers client-side', async () => {
      const createPool = vi.fn();
      const api = makeGovernanceApi({ createPool });
      const { client } = makeClient();
      await mountPools(api, client);
      await act(async () => {
        buttonByText(renderer!, g('en', 'poolCreateAction')).props.onClick();
      });
      await act(async () => {
        renderer!.root
          .findByProps({ 'data-testid': 'pool-name-input' })
          .props.onChange({ target: { value: 'Bounds pool' } });
      });

      await act(async () => {
        renderer!.root
          .findByProps({ 'data-testid': 'pool-rule-limit-0' })
          .props.onChange({ target: { value: '9007199254740993' } });
      });
      await act(async () => {
        renderer!.root.findByType('form').props.onSubmit({ preventDefault: vi.fn() });
      });
      await flush();
      expect(createPool).not.toHaveBeenCalled();
      expect(renderer!.root.findByProps({ 'data-testid': 'pool-editor-error' })).toBeTruthy();

      await act(async () => {
        renderer!.root
          .findByProps({ 'data-testid': 'pool-rule-limit-0' })
          .props.onChange({ target: { value: '1e20' } });
      });
      await act(async () => {
        renderer!.root.findByType('form').props.onSubmit({ preventDefault: vi.fn() });
      });
      await flush();
      expect(createPool).not.toHaveBeenCalled();
    });

    it('R1398-R2 P1 #2: a pool A addMember resolving after switching to pool B neither cancels B nor leaks A state', async () => {
      const poolBId = 'q'.repeat(32);
      const poolB: PoolView = {
        ...basePool,
        id: poolBId,
        name: 'Second pool',
        revision: 4,
        memberCount: 2,
        memberIds: [keyId, secondKeyId],
      };
      const addDeferred = deferred<{
        poolId: string;
        apiKeyId: string;
        created: boolean;
        createdAtMs: number;
      }>();
      const addPoolMember = vi.fn(() => addDeferred.promise);
      const getPool = vi.fn((id: string) => {
        if (id === poolId) return Promise.resolve(basePool);
        const pending = deferred<PoolView>();
        resolvePoolB = pending.resolve;
        return pending.promise;
      });
      let resolvePoolB: ((pool: PoolView) => void) | null = null;
      const api = makeGovernanceApi({
        listPools: vi.fn(async () => [basePool, poolB]),
        getPool,
        addPoolMember,
      });
      const { client } = makeClient();
      await mountPools(api, client);

      // Open pool A, select a key to add and start the mutation.
      await act(async () => {
        renderer!.root
          .findAllByType('button')
          .find((node) => textOf(node) === g('en', 'view'))!
          .props.onClick();
      });
      await flush();
      await act(async () => {
        renderer!.root
          .findByProps({ 'data-testid': 'pool-add-member-select' })
          .props.onChange({ target: { value: secondKeyId } });
      });
      await act(async () => {
        renderer!.root.findByProps({ 'data-testid': 'pool-add-member-button' }).props.onClick();
      });
      expect(addPoolMember).toHaveBeenCalledWith(poolId, secondKeyId);

      // Switch to pool B while pool A's addMember is still pending.
      await act(async () => {
        renderer!.root
          .findAllByType('button')
          .find((node) => textOf(node) === g('en', 'close'))!
          .props.onClick();
      });
      await flush();
      await act(async () => {
        renderer!.root
          .findAllByType('button')
          .filter((node) => textOf(node) === g('en', 'view'))[1]
          .props.onClick();
      });
      // Pool B's getPool is still in flight: loading, no pool A member controls.
      expect(getPool).toHaveBeenCalledWith(poolBId);
      const drawerDuringB = textOf(renderer!.root.findByProps({ 'data-testid': 'pool-detail-drawer' }));
      expect(drawerDuringB).toContain(g('en', 'loading'));
      expect(drawerDuringB).not.toContain(`pool-member-${keyId}`);

      // Pool A's addMember resolves while pool B is still pending.
      await act(async () => {
        addDeferred.resolve({ poolId, apiKeyId: secondKeyId, created: true, createdAtMs: 1000 });
      });
      await flush();
      // Pool B's request was not cancelled: it is still the one selected and pending.
      expect(getPool).toHaveBeenCalledTimes(2);
      expect(getPool.mock.calls.filter(([id]) => id === poolId)).toHaveLength(1);

      await act(async () => {
        resolvePoolB?.(poolB);
      });
      await flush();
      const drawerAfterB = renderer!.root.findByProps({ 'data-testid': 'mock-drawer' });
      const text = textOf(drawerAfterB);
      expect(text).toContain('Second pool');
      expect(text).not.toContain(g('en', 'poolAddMemberSuccess'));
      expect(text).not.toContain(g('en', 'errorGeneric'));
      expect(renderer!.root.findAllByProps({ 'data-testid': `pool-member-${secondKeyId}` }).length).toBeGreaterThan(0);
      // Pool A's error/success notices did not leak into the drawer.
      expect(JSON.stringify(renderer!.toJSON())).not.toContain(g('en', 'poolAddMemberSuccess'));
    });

    it('R1398-R2 P1 #2: a pool A addMember rejection after switching to pool B does not leak its error into pool B', async () => {
      const poolBId = 'q'.repeat(32);
      const poolB: PoolView = {
        ...basePool,
        id: poolBId,
        name: 'Second pool',
        memberCount: 0,
        memberIds: [],
      };
      const addDeferred = rejectableDeferred<never>();
      const addPoolMember = vi.fn(() => addDeferred.promise);
      const getPool = vi.fn(async (id: string) => (id === poolId ? basePool : poolB));
      const api = makeGovernanceApi({
        listPools: vi.fn(async () => [basePool, poolB]),
        getPool,
        addPoolMember,
      });
      const { client } = makeClient();
      await mountPools(api, client);

      await act(async () => {
        renderer!.root
          .findAllByType('button')
          .find((node) => textOf(node) === g('en', 'view'))!
          .props.onClick();
      });
      await flush();
      await act(async () => {
        renderer!.root
          .findByProps({ 'data-testid': 'pool-add-member-select' })
          .props.onChange({ target: { value: secondKeyId } });
      });
      await act(async () => {
        renderer!.root.findByProps({ 'data-testid': 'pool-add-member-button' }).props.onClick();
      });

      await act(async () => {
        renderer!.root
          .findAllByType('button')
          .find((node) => textOf(node) === g('en', 'close'))!
          .props.onClick();
      });
      await flush();
      await act(async () => {
        renderer!.root
          .findAllByType('button')
          .filter((node) => textOf(node) === g('en', 'view'))[1]
          .props.onClick();
      });
      await flush();
      expect(textOf(renderer!.root.findByProps({ 'data-testid': 'mock-drawer' }))).toContain(
        'Second pool'
      );

      await act(async () => {
        addDeferred.reject(new PublicApiError('http', 409, undefined, 'governance_pool_limit_exceeded'));
      });
      await flush();
      const drawer = renderer!.root.findByProps({ 'data-testid': 'mock-drawer' });
      expect(textOf(drawer)).not.toContain(g('en', 'errorPoolLimitExceeded'));
      expect(textOf(drawer)).toContain('Second pool');
      // Pool B was not reloaded/cancelled by pool A's late rejection.
      expect(getPool).toHaveBeenCalledTimes(2);
    });

    it('R1398-R2 P2 #4: closing the drawer resets detail state so the next pool never flashes the previous one', async () => {
      const poolBId = 'q'.repeat(32);
      const poolB: PoolView = {
        ...basePool,
        id: poolBId,
        name: 'Second pool',
        memberCount: 0,
        memberIds: [],
      };
      let resolvePoolB: ((pool: PoolView) => void) | null = null;
      const getPool = vi.fn((id: string) => {
        if (id === poolId) return Promise.resolve(basePool);
        const pending = deferred<PoolView>();
        resolvePoolB = pending.resolve;
        return pending.promise;
      });
      const api = makeGovernanceApi({
        listPools: vi.fn(async () => [basePool, poolB]),
        getPool,
      });
      const { client } = makeClient();
      await mountPools(api, client);

      // Open pool A and confirm its members render.
      await act(async () => {
        renderer!.root
          .findAllByType('button')
          .find((node) => textOf(node) === g('en', 'view'))!
          .props.onClick();
      });
      await flush();
      expect(
        renderer!.root.findAllByProps({ 'data-testid': `pool-member-${keyId}` }).length
      ).toBeGreaterThan(0);

      // Close the drawer, then open pool B with a pending getPool; pool A's
      // members must never flash in pool B's loading state.
      await act(async () => {
        renderer!.root
          .findAllByType('button')
          .find((node) => textOf(node) === g('en', 'close'))!
          .props.onClick();
      });
      await flush();
      expect(renderer!.root.findAllByProps({ 'data-testid': 'pool-detail-drawer' })).toHaveLength(0);
      await act(async () => {
        renderer!.root
          .findAllByType('button')
          .filter((node) => textOf(node) === g('en', 'view'))[1]
          .props.onClick();
      });
      const drawerDuringB = textOf(renderer!.root.findByProps({ 'data-testid': 'pool-detail-drawer' }));
      expect(drawerDuringB).toContain(g('en', 'loading'));
      expect(drawerDuringB).not.toContain(`pool-member-${keyId}`);
      await act(async () => {
        resolvePoolB?.(poolB);
      });
      await flush();
      expect(textOf(renderer!.root.findByProps({ 'data-testid': 'mock-drawer' }))).toContain(
        'Second pool'
      );
    });

    it('R1398-R2 P2 #4: retrying after a failed post-mutation reload shows loading and keeps stale member actions disabled', async () => {
      const removePoolMember = vi.fn(async () => undefined);
      let retryResolve: ((pool: PoolView) => void) | null = null;
      const getPool = vi.fn((_id: string) => {
        if (getPool.mock.calls.length === 1) return Promise.resolve(basePool);
        if (getPool.mock.calls.length === 2) {
          return Promise.reject(new PublicApiError('http', 500, undefined, 'governance_unavailable'));
        }
        const pending = deferred<PoolView>();
        retryResolve = pending.resolve;
        return pending.promise;
      });
      const api = makeGovernanceApi({ removePoolMember, getPool });
      const { client } = makeClient();
      await mountPools(api, client);

      await act(async () => {
        buttonByText(renderer!, g('en', 'view')).props.onClick();
      });
      await flush();
      await act(async () => {
        buttonByTestId(renderer!, `pool-remove-member-${keyId}`).props.onClick();
      });
      await flush();
      // Post-mutation reload failed: error + Retry shown.
      expect(buttonByText(renderer!, g('en', 'retry'))).toBeTruthy();
      expect(renderer!.root.findAllByProps({ 'data-testid': `pool-remove-member-${keyId}` })).toHaveLength(0);

      // Click Retry: the drawer must show loading, not stale pre-mutation members.
      await act(async () => {
        buttonByText(renderer!, g('en', 'retry')).props.onClick();
      });
      const drawer = textOf(renderer!.root.findByProps({ 'data-testid': 'pool-detail-drawer' }));
      expect(drawer).toContain(g('en', 'loading'));
      expect(renderer!.root.findAllByProps({ 'data-testid': `pool-remove-member-${keyId}` })).toHaveLength(0);
      expect(renderer!.root.findAllByProps({ 'data-testid': 'pool-add-member-button' })).toHaveLength(0);

      await act(async () => {
        retryResolve?.({
          ...basePool,
          revision: 3,
          memberCount: 0,
          memberIds: [],
        });
      });
      await flush();
      const resolved = textOf(renderer!.root.findByProps({ 'data-testid': 'pool-detail-drawer' }));
      expect(resolved).not.toContain(g('en', 'loading'));
      expect(resolved).toContain(g('en', 'poolNoMembers'));
    });
  });

  describe('GlobalGovernancePanel', () => {
    async function mountGlobal(api: GovernanceApi, status: GovernanceStatusView = enabledStatus) {
      await act(async () => {
        renderer = create(
          <GlobalGovernancePanel api={api} lang="en" readOnly={false} status={status} />
        );
      });
      await flush();
    }

    it('loads the global config and displays revision, updated time, epoch and watermark', async () => {
      const api = makeGovernanceApi();
      await mountGlobal(api);
      expect(api.getGlobalConfig).toHaveBeenCalledTimes(1);
      expect(renderer!.root.findByProps({ 'data-testid': 'global-revision' }).props.children).toBe(5);
      expect(renderer!.root.findByProps({ 'data-testid': 'global-restore-epoch' }).props.children).toBe(2);
      expect(textOf(renderer!.root.findByProps({ 'data-testid': 'global-watermark' }))).toContain(
        g('en', 'watermarkCurrent')
      );
      expect(renderer!.root.findByProps({ 'data-testid': 'restore-epoch-current' }).props.children).toBe(2);
    });

    it('validates burst requires a positive base rate and saves with CAS expectedRevision', async () => {
      const updateGlobalConfig = vi.fn(async (req: Parameters<GovernanceApi['updateGlobalConfig']>[0]) => ({
        revision: 6,
        updatedAtMs: 3000,
        globalAccess: req.globalAccess,
        globalTraffic: req.globalTraffic,
      }));
      const api = makeGovernanceApi({ updateGlobalConfig });
      await mountGlobal(api);

      // Burst requires positive base rate.
      await act(async () => {
        renderer!.root
          .findByProps({ 'data-testid': 'global-traffic-globalRpm' })
          .props.onChange({ target: { value: '0' } });
      });
      await act(async () => {
        renderer!.root
          .findByProps({ 'data-testid': 'global-traffic-globalBurst' })
          .props.onChange({ target: { value: '20' } });
      });
      // Save button is a submit inside the form; trigger the form submit directly.
      await act(async () => {
        renderer!.root.findByProps({ 'data-testid': 'global-save' });
        renderer!.root.findAllByType('form')[0].props.onSubmit({ preventDefault: vi.fn() });
      });
      await flush();
      expect(updateGlobalConfig).not.toHaveBeenCalled();
      expect(JSON.stringify(renderer!.toJSON())).toContain(g('en', 'trafficBurstRequiresRpm'));

      // Correct base rate and save.
      await act(async () => {
        renderer!.root
          .findByProps({ 'data-testid': 'global-traffic-globalRpm' })
          .props.onChange({ target: { value: '300' } });
      });
      await act(async () => {
        renderer!.root.findAllByType('form')[0].props.onSubmit({ preventDefault: vi.fn() });
      });
      await flush();
      expect(updateGlobalConfig).toHaveBeenCalledWith({
        expectedRevision: 5,
        globalAccess: { ipAccess: { mode: 'allowlist', cidrs: ['10.0.0.0/8'] } },
        globalTraffic: { globalRpm: 300, globalBurst: 20 },
      });
      expect(renderer!.root.findByProps({ 'data-testid': 'global-revision' }).props.children).toBe(6);
      expect(JSON.stringify(renderer!.toJSON())).toContain(g('en', 'globalSaved'));
    });

    it('validates the restore epoch minimum, requires acknowledgement, and bumps the epoch', async () => {
      const bumpRestoreEpoch = vi.fn(async (min?: number) => ({
        restoreEpoch: min ?? 3,
        governanceRevision: 6,
        updatedAtMs: 3000,
        enforcementStatus: 'pending',
      })) as unknown as GovernanceApi['bumpRestoreEpoch'];
      const api = makeGovernanceApi({ bumpRestoreEpoch });
      await mountGlobal(api);

      await act(async () => {
        renderer!.root.findByProps({ 'data-testid': 'restore-epoch-open' }).props.onClick();
      });
      expect(renderer!.root.findByProps({ 'data-testid': 'restore-epoch-modal' })).toBeTruthy();

      // Minimum epoch must be >= max(2, currentEpoch + 1) = 3.
      await act(async () => {
        renderer!.root
          .findByProps({ 'data-testid': 'restore-epoch-min-input' })
          .props.onChange({ target: { value: '2' } });
      });
      await act(async () => {
        renderer!.root.findByProps({ 'data-testid': 'restore-epoch-ack' }).props.onChange({
          target: { checked: true },
        });
      });
      await act(async () => {
        renderer!.root.findByProps({ 'data-testid': 'restore-epoch-confirm' }).props.onClick();
      });
      await flush();
      expect(bumpRestoreEpoch).not.toHaveBeenCalled();
      expect(renderer!.root.findByProps({ 'data-testid': 'restore-epoch-error' }).props.children).toBe(
        g('en', 'restoreEpochInvalid')
      );

      // Valid epoch without acknowledgement is still refused.
      await act(async () => {
        renderer!.root
          .findByProps({ 'data-testid': 'restore-epoch-min-input' })
          .props.onChange({ target: { value: '5' } });
      });
      await act(async () => {
        renderer!.root.findByProps({ 'data-testid': 'restore-epoch-ack' }).props.onChange({
          target: { checked: false },
        });
      });
      await act(async () => {
        renderer!.root.findByProps({ 'data-testid': 'restore-epoch-confirm' }).props.onClick();
      });
      await flush();
      expect(bumpRestoreEpoch).not.toHaveBeenCalled();
      expect(
        textOf(renderer!.root.findByProps({ 'data-testid': 'restore-epoch-error' }))
      ).toContain(g('en', 'restoreEpochAckRequired'));

      // Acknowledged valid bump.
      await act(async () => {
        renderer!.root.findByProps({ 'data-testid': 'restore-epoch-ack' }).props.onChange({
          target: { checked: true },
        });
      });
      await act(async () => {
        renderer!.root.findByProps({ 'data-testid': 'restore-epoch-confirm' }).props.onClick();
      });
      await flush();
      expect(bumpRestoreEpoch).toHaveBeenCalledWith(5);
      expect(renderer!.root.findAllByProps({ 'data-testid': 'restore-epoch-modal' })).toHaveLength(0);
      expect(
        renderer!.root.findByProps({ 'data-testid': 'restore-epoch-current' }).props.children
      ).toBe(5);
      expect(
        textOf(renderer!.root.findByProps({ 'data-testid': 'restore-epoch-result-status' }))
      ).toContain(g('en', 'effectiveEnforcementPending'));
    });

    it('R1398-03: rejects out-of-bounds global traffic fields client-side', async () => {
      const updateGlobalConfig = vi.fn();
      const api = makeGovernanceApi({ updateGlobalConfig });
      await mountGlobal(api);
      await act(async () => {
        renderer!.root
          .findByProps({ 'data-testid': 'global-traffic-enable' })
          .props.onChange({ target: { checked: true } });
      });

      await act(async () => {
        renderer!.root
          .findByProps({ 'data-testid': 'global-traffic-globalRpm' })
          .props.onChange({ target: { value: '2147483648' } });
      });
      await act(async () => {
        renderer!.root.findAllByType('form')[0].props.onSubmit({ preventDefault: vi.fn() });
      });
      await flush();
      expect(updateGlobalConfig).not.toHaveBeenCalled();
      expect(renderer!.root.findByProps({ 'data-testid': 'global-form-error' })).toBeTruthy();

      await act(async () => {
        renderer!.root
          .findByProps({ 'data-testid': 'global-traffic-globalRpm' })
          .props.onChange({ target: { value: '300' } });
      });
      await act(async () => {
        renderer!.root
          .findByProps({ 'data-testid': 'global-traffic-ipRps' })
          .props.onChange({ target: { value: '1e20' } });
      });
      await act(async () => {
        renderer!.root.findAllByType('form')[0].props.onSubmit({ preventDefault: vi.fn() });
      });
      await flush();
      expect(updateGlobalConfig).not.toHaveBeenCalled();

      await act(async () => {
        renderer!.root
          .findByProps({ 'data-testid': 'global-traffic-ipRps' })
          .props.onChange({ target: { value: '0' } });
      });
      await act(async () => {
        renderer!.root
          .findByProps({ 'data-testid': 'global-traffic-maxRequestBodyBytes' })
          .props.onChange({ target: { value: '536870913' } });
      });
      await act(async () => {
        renderer!.root.findAllByType('form')[0].props.onSubmit({ preventDefault: vi.fn() });
      });
      await flush();
      expect(updateGlobalConfig).not.toHaveBeenCalled();
    });

    it('allows an empty minRestoreEpoch to increment by one', async () => {
      const bumpRestoreEpoch = vi.fn(async () => ({
        restoreEpoch: 3,
        governanceRevision: 6,
        updatedAtMs: 3000,
        enforcementStatus: 'pending',
      })) as unknown as GovernanceApi['bumpRestoreEpoch'];
      const api = makeGovernanceApi({ bumpRestoreEpoch });
      await mountGlobal(api);
      await act(async () => {
        renderer!.root.findByProps({ 'data-testid': 'restore-epoch-open' }).props.onClick();
      });
      await act(async () => {
        renderer!.root.findByProps({ 'data-testid': 'restore-epoch-ack' }).props.onChange({
          target: { checked: true },
        });
      });
      await act(async () => {
        renderer!.root.findByProps({ 'data-testid': 'restore-epoch-confirm' }).props.onClick();
      });
      await flush();
      expect(bumpRestoreEpoch).toHaveBeenCalledWith(undefined);
    });

    it('R1398-R2 P1 #1: rejects unsafe/notation minRestoreEpoch inputs with zero bump calls', async () => {
      const bumpRestoreEpoch = vi.fn(async () => ({
        restoreEpoch: 3,
        governanceRevision: 6,
        updatedAtMs: 3000,
        enforcementStatus: 'pending',
      })) as unknown as GovernanceApi['bumpRestoreEpoch'];
      const api = makeGovernanceApi({ bumpRestoreEpoch });
      await mountGlobal(api);
      await act(async () => {
        renderer!.root.findByProps({ 'data-testid': 'restore-epoch-open' }).props.onClick();
      });
      await act(async () => {
        renderer!.root.findByProps({ 'data-testid': 'restore-epoch-ack' }).props.onChange({
          target: { checked: true },
        });
      });
      for (const invalid of ['9007199254740993', '1e20', '1e5', '5.0', '+5', '0x10']) {
        await act(async () => {
          renderer!.root
            .findByProps({ 'data-testid': 'restore-epoch-min-input' })
            .props.onChange({ target: { value: invalid } });
        });
        await act(async () => {
          renderer!.root.findByProps({ 'data-testid': 'restore-epoch-confirm' }).props.onClick();
        });
        await flush();
        expect(bumpRestoreEpoch).not.toHaveBeenCalled();
        expect(
          renderer!.root.findByProps({ 'data-testid': 'restore-epoch-error' }).props.children
        ).toBe(g('en', 'restoreEpochInvalid'));
      }
      expect(bumpRestoreEpoch).not.toHaveBeenCalled();
      // A valid safe integer still bumps with the exact value.
      await act(async () => {
        renderer!.root
          .findByProps({ 'data-testid': 'restore-epoch-min-input' })
          .props.onChange({ target: { value: '9007199254740991' } });
      });
      await act(async () => {
        renderer!.root.findByProps({ 'data-testid': 'restore-epoch-confirm' }).props.onClick();
      });
      await flush();
      expect(bumpRestoreEpoch).toHaveBeenCalledWith(9007199254740991);
    });

    it('Stage 5B-1: validates and submits global TR-07 queue, AC-06 schedule, and SE-04 anomaly IP ban while preserving ruleIds', async () => {
      const updateGlobalConfig = vi.fn(
        async (req: Parameters<GovernanceApi['updateGlobalConfig']>[0]) => ({
          revision: 6,
          updatedAtMs: 3000,
          globalAccess: req.globalAccess,
          globalTraffic: req.globalTraffic,
        })
      );
      const api = makeGovernanceApi({
        getGlobalConfig: vi.fn(async (): Promise<GlobalConfigView> => ({
          revision: 5,
          updatedAtMs: 2000,
          globalAccess: {
            ipAccess: { mode: 'allowlist', cidrs: ['10.0.0.0/8'] },
            scheduleAccess: {
              ruleId: 'gs'.repeat(16),
              mode: 'allowlist',
              timezone: 'UTC',
              windows: [{ days: [1, 2, 3, 4, 5], startMinute: 540, endMinute: 1080 }],
            },
            anomalyIpBan: {
              ruleId: 'ga'.repeat(16),
              enabled: true,
              failureThreshold: 12,
              windowSeconds: 60,
              banDurationSeconds: 300,
              maxTrackedIps: 1024,
              exemptCidrs: ['127.0.0.1/32'],
            },
          },
          globalTraffic: { maxConcurrentRequests: 100, queueMaxDepth: 64, queueTimeoutMs: 4000 },
        })),
        updateGlobalConfig,
      });
      await mountGlobal(api);

      // Queue requires concurrency limit.
      await act(async () => {
        renderer!.root
          .findByProps({ 'data-testid': 'global-traffic-maxConcurrentRequests' })
          .props.onChange({ target: { value: '0' } });
      });
      await act(async () => {
        renderer!.root.findAllByType('form')[0].props.onSubmit({ preventDefault: vi.fn() });
      });
      await flush();
      expect(updateGlobalConfig).not.toHaveBeenCalled();
      expect(JSON.stringify(renderer!.toJSON())).toContain(
        g('en', 'globalQueueRequiresConcurrencyError')
      );

      // Restore concurrency and test rejecting "Local" timezone.
      await act(async () => {
        renderer!.root
          .findByProps({ 'data-testid': 'global-traffic-maxConcurrentRequests' })
          .props.onChange({ target: { value: '120' } });
        renderer!.root
          .findByProps({ 'data-testid': 'global-schedule-timezone' })
          .props.onChange({ target: { value: 'Local' } });
      });
      await act(async () => {
        renderer!.root.findAllByType('form')[0].props.onSubmit({ preventDefault: vi.fn() });
      });
      await flush();
      expect(updateGlobalConfig).not.toHaveBeenCalled();
      expect(textOf(renderer!.root.findByProps({ 'data-testid': 'global-form-error' }))).toBe(
        g('en', 'scheduleAccessTimezoneError')
      );

      // Update to valid timezone, cross-midnight schedule, and updated SE-04 fields.
      await act(async () => {
        renderer!.root
          .findByProps({ 'data-testid': 'global-schedule-timezone' })
          .props.onChange({ target: { value: 'Asia/Shanghai' } });
        renderer!.root
          .findByProps({ 'data-testid': 'global-schedule-window-0-start' })
          .props.onChange({ target: { value: '22:00' } });
        renderer!.root
          .findByProps({ 'data-testid': 'global-schedule-window-0-end' })
          .props.onChange({ target: { value: '06:00' } });
        renderer!.root
          .findByProps({ 'data-testid': 'global-anomaly-failure-threshold' })
          .props.onChange({ target: { value: '20' } });
        renderer!.root
          .findByProps({ 'data-testid': 'global-anomaly-exempt-cidrs' })
          .props.onChange({ target: { value: '127.0.0.1/32\n10.0.0.0/8' } });
      });
      expect(
        renderer!.root.findAllByProps({ 'data-testid': 'global-schedule-window-cross-midnight-0' })
      ).toHaveLength(1);

      await act(async () => {
        renderer!.root.findAllByType('form')[0].props.onSubmit({ preventDefault: vi.fn() });
      });
      await flush();
      expect(updateGlobalConfig).toHaveBeenCalledWith({
        expectedRevision: 5,
        globalAccess: {
          ipAccess: { mode: 'allowlist', cidrs: ['10.0.0.0/8'] },
          scheduleAccess: {
            ruleId: 'gs'.repeat(16),
            mode: 'allowlist',
            timezone: 'Asia/Shanghai',
            windows: [{ days: [1, 2, 3, 4, 5], startMinute: 1320, endMinute: 360 }],
          },
          anomalyIpBan: {
            ruleId: 'ga'.repeat(16),
            enabled: true,
            failureThreshold: 20,
            windowSeconds: 60,
            banDurationSeconds: 300,
            maxTrackedIps: 1024,
            exemptCidrs: ['127.0.0.1/32', '10.0.0.0/8'],
          },
        },
        globalTraffic: {
          maxConcurrentRequests: 120,
          queueMaxDepth: 64,
          queueTimeoutMs: 4000,
        },
      });
    });

    it('Stage 5B-1: unchecking an unsaved SE-04 anomalyIpBan draft re-disables inputs, does not block unrelated saves, and accepts IPv4-mapped IPv6 exempt CIDRs', async () => {
      const updateGlobalConfig = vi.fn().mockImplementation(async (input) => ({
        revision: 2,
        globalAccess: input.globalAccess,
        globalTraffic: input.globalTraffic,
        updatedAtMs: 1_770_000_000_000,
      }));
      const api = makeGovernanceApi({
        getGlobalConfig: vi.fn(async (): Promise<GlobalConfigView> => ({
          revision: 1,
          updatedAtMs: 1_760_000_000_000,
        })),
        updateGlobalConfig,
      });
      await mountGlobal(api);

      // Check SE-04 on an unsaved draft, enter an invalid threshold, then uncheck it.
      await act(async () => {
        renderer!.root
          .findByProps({ 'data-testid': 'global-anomaly-ip-ban-enabled' })
          .props.onChange({ target: { checked: true } });
      });
      expect(
        renderer!.root.findByProps({ 'data-testid': 'global-anomaly-failure-threshold' }).props
          .disabled
      ).toBe(false);
      await act(async () => {
        renderer!.root
          .findByProps({ 'data-testid': 'global-anomaly-failure-threshold' })
          .props.onChange({ target: { value: '0' } });
        renderer!.root
          .findByProps({ 'data-testid': 'global-anomaly-ip-ban-enabled' })
          .props.onChange({ target: { checked: false } });
      });
      // Unchecking unsaved draft must immediately re-disable inputs and allow saving unrelated IP ACL.
      expect(
        renderer!.root.findByProps({ 'data-testid': 'global-anomaly-failure-threshold' }).props
          .disabled
      ).toBe(true);
      await act(async () => {
        renderer!.root
          .findByProps({ 'data-testid': 'global-ip-mode' })
          .props.onChange({ target: { value: 'allowlist' } });
        renderer!.root
          .findByProps({ 'data-testid': 'global-ip-cidrs' })
          .props.onChange({ target: { value: '::ffff:192.0.2.0/120' } });
      });
      await act(async () => {
        renderer!.root.findAllByType('form')[0].props.onSubmit({ preventDefault: vi.fn() });
      });
      await flush();
      expect(updateGlobalConfig).toHaveBeenCalledTimes(1);
      expect(updateGlobalConfig).toHaveBeenCalledWith({
        expectedRevision: 1,
        globalAccess: {
          ipAccess: { mode: 'allowlist', cidrs: ['::ffff:192.0.2.0/120'] },
        },
      });
    });

    it('Stage 5B-1: Refresh clears stale 409 conflict error and Clear removes persisted anomalyIpBan', async () => {
      const savedRuleId = 'b4'.repeat(16);
      const persistedConfig: GlobalConfigView = {
        revision: 3,
        updatedAtMs: 1_760_000_000_000,
        globalAccess: {
          anomalyIpBan: {
            ruleId: savedRuleId,
            enabled: true,
            failureThreshold: 5,
            windowSeconds: 60,
            banDurationSeconds: 180,
          },
        },
      };
      const getGlobalConfig = vi.fn().mockResolvedValue(persistedConfig);
      const updateGlobalConfig = vi
        .fn()
        .mockRejectedValueOnce(new PublicApiError('http', 409, 'governance_revision_conflict'))
        .mockImplementationOnce(async (input) => ({
          revision: 4,
          globalAccess: input.globalAccess,
          globalTraffic: input.globalTraffic,
          updatedAtMs: 1_770_000_000_000,
        }));
      const api = makeGovernanceApi({ getGlobalConfig, updateGlobalConfig });
      await mountGlobal(api);

      // First submit hits 409 conflict -> form error banner appears.
      await act(async () => {
        renderer!.root.findAllByType('form')[0].props.onSubmit({ preventDefault: vi.fn() });
      });
      await flush();
      expect(renderer!.root.findAllByProps({ 'data-testid': 'global-form-error' })).toHaveLength(1);

      // Clicking Refresh reloads config and clears stale 409 form error banner.
      await act(async () => {
        renderer!.root.findByProps({ 'data-testid': 'global-refresh' }).props.onClick();
      });
      await flush();
      expect(renderer!.root.findAllByProps({ 'data-testid': 'global-form-error' })).toHaveLength(0);

      // Clicking Remove saved rule clears persisted anomalyIpBan and omits it from PUT payload.
      await act(async () => {
        renderer!.root
          .findByProps({ 'data-testid': 'global-anomaly-ip-ban-clear' })
          .props.onClick();
      });
      expect(
        renderer!.root.findAllByProps({ 'data-testid': 'global-anomaly-ip-ban-clear' })
      ).toHaveLength(0);
      expect(
        renderer!.root.findByProps({ 'data-testid': 'global-anomaly-failure-threshold' }).props
          .disabled
      ).toBe(true);
      await act(async () => {
        renderer!.root.findAllByType('form')[0].props.onSubmit({ preventDefault: vi.fn() });
      });
      await flush();
      expect(updateGlobalConfig).toHaveBeenLastCalledWith({
        expectedRevision: 3,
      });
    });
  });

  describe('FreshManagedResources /policies route mounting', () => {
    function Navigation() {
      const navigate = useNavigate();
      return (
        <select
          data-testid="navigate"
          onChange={(event) => navigate(event.target.value)}
        />
      );
    }

    async function mountResources(transport: ReturnType<typeof vi.fn<typeof fetch>>, initial = '/console') {
      await act(async () => {
        renderer = create(
          <MemoryRouter initialEntries={[initial]}>
            <Navigation />
            <FreshManagedResources
              basePath={context.basePath}
              client={createPublicApiClient(() => context, transport)}
              credential="test-admin"
              onUnauthorized={vi.fn()}
              onPending={vi.fn()}
            />
          </MemoryRouter>
        );
      });
    }

    it('lazily mounts the governance workspace only when navigating to /policies', async () => {
      const transport = vi.fn<typeof fetch>().mockImplementation((url) => {
        const target = String(url);
        if (target.endsWith('/cpamp/governance/status')) {
          return Promise.resolve(Response.json(enabledStatus));
        }
        if (target.endsWith('/cpamp/governance/policies')) {
          return Promise.resolve(Response.json({ policies: [] }));
        }
        return Promise.resolve(Response.json([]));
      });
      await mountResources(transport, '/console');
      expect(renderer!.root.findAllByProps({ 'data-testid': 'fresh-route-policies' })).toHaveLength(0);
      expect(transport).not.toHaveBeenCalled();

      await act(async () => {
        renderer!.root
          .findByProps({ 'data-testid': 'navigate' })
          .props.onChange({ target: { value: '/console/policies' } });
      });
      for (let attempt = 0; attempt < 20; attempt += 1) {
        await flush();
        if (renderer!.root.findAllByProps({ 'data-testid': 'governance-workspace' }).length > 0) break;
      }
      const panel = renderer!.root.findByProps({ 'data-testid': 'fresh-route-policies' });
      expect(panel.props.hidden).toBe(false);
      expect(renderer!.root.findAllByProps({ 'data-testid': 'governance-workspace' }).length).toBe(1);
      expect(
        transport.mock.calls.some(([url]) => String(url).endsWith('/cpamp/governance/status'))
      ).toBe(true);
    });
  });
});
