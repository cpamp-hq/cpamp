import { act, create, type ReactTestRenderer } from 'react-test-renderer';
import { createMemoryRouter, MemoryRouter, RouterProvider } from 'react-router-dom';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { FreshApiKeys } from './FreshApiKeys';
import { FreshManagedResources } from './FreshManagedResources';
import { DropdownMenu } from '../components/ui/DropdownMenu';
import type { PublicApiClient } from './publicApi';
import type { Key } from './freshKeyMetadata';
import i18n from '../i18n';

vi.mock('./FreshKeyDetails', () => ({
  FreshKeyDetails: (props: {
    id?: string;
    initialTab?: string;
    governanceCapability?: { kind?: string };
    onNavigateToPolicies?: () => void;
  }) => (
    <div
      data-testid="fresh-key-details-stub"
      data-key-id={props.id ?? ''}
      data-initial-tab={props.initialTab ?? ''}
      data-governance-kind={props.governanceCapability?.kind ?? ''}
    >
      <button
        type="button"
        data-testid="details-policies-link"
        onClick={() => props.onNavigateToPolicies?.()}
      />
    </div>
  ),
  FreshKeyRenameModal: () => null,
}));

vi.mock('./governance/GovernanceWorkspacePage', () => ({
  GovernanceWorkspacePage: () => <div data-testid="governance-workspace-stub" />,
}));

const keyId = 'a'.repeat(32);
const pausedKeyId = 'c'.repeat(32);

const baseKey: Key = {
  id: keyId,
  requestId: 'b'.repeat(32),
  maskedPreview: 'cpamp_sk_…aaaa',
  createdAtMs: 1000,
  managerState: 'persisted',
  runtimeState: 'effective_observed',
  name: 'Governance key',
  nameRevision: 2,
  lifecycle: 'active',
  origin: 'workspace',
  policyName: 'Team policy',
  poolCount: 2,
};

const pausedKey: Key = {
  ...baseKey,
  id: pausedKeyId,
  requestId: 'd'.repeat(32),
  maskedPreview: 'cpamp_sk_…cccc',
  name: 'Paused key',
  paused: true,
};

const usageSummary = {
  fromMs: 1000,
  toMs: 2000,
  coverage: { state: 'complete', reason: 'observed' },
  items: [],
};

const accessInfo = {
  mode: 'new_managed',
  managementBasePath: '/console',
  inferenceBasePath: '/api',
  protocols: [
    {
      id: 'openai',
      label: 'OpenAI',
      basePath: '/api/v1',
      examplePath: '/api/v1/chat/completions',
    },
  ],
  ready: true,
};

const enabledStatus = {
  supported: true,
  enforcementEnabled: true,
  mode: 'new_managed',
  reason: '',
  revision: 3,
  restoreEpoch: 1,
  evaluatedAtMs: 1000,
  usageWatermark: { state: 'current', evaluatedAtMs: 1000 },
};

const disabledStatus = { ...enabledStatus, enforcementEnabled: false };

function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function makeClient(options: { status?: () => Promise<unknown>; keys?: Key[] } = {}) {
  const get = vi.fn((resource: string) => {
    if (resource === 'api-keys') {
      return Promise.resolve({
        keys: options.keys ?? [baseKey, pausedKey],
        gatewayPending: false,
        revocationAvailable: false,
      });
    }
    if (resource.startsWith('api-keys/usage-summary')) {
      return Promise.resolve(usageSummary);
    }
    if (resource === 'api-keys/access-info') {
      return Promise.resolve(accessInfo);
    }
    if (resource === 'cpamp/governance/status') {
      if (options.status) return options.status();
      return Promise.reject(new Error('unexpected governance status probe'));
    }
    return Promise.reject(new Error(`unexpected GET ${resource}`));
  });
  const post = vi.fn(() => Promise.reject(new Error('unexpected POST')));
  const put = vi.fn(() => Promise.reject(new Error('unexpected PUT')));
  const del = vi.fn(() => Promise.reject(new Error('unexpected DELETE')));
  const client = { get, post, put, delete: del } as unknown as PublicApiClient;
  return { client, get };
}

async function flush() {
  await act(async () => {
    await new Promise<void>((resolve) => {
      setTimeout(resolve, 0);
    });
  });
}

describe('FreshApiKeys governance integration', () => {
  let renderer: ReactTestRenderer | null = null;

  beforeEach(async () => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    await i18n.changeLanguage('en');
    vi.stubGlobal('window', {
      location: new URL('https://manager.example/console/api-keys'),
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
    });
    vi.stubGlobal('crypto', { getRandomValues: (bytes: Uint8Array) => bytes.fill(0xbb) });
    vi.stubGlobal('localStorage', { getItem: vi.fn(() => null), setItem: vi.fn() });
    vi.stubGlobal('sessionStorage', { getItem: vi.fn(() => null), setItem: vi.fn() });
  });

  afterEach(async () => {
    if (renderer) await act(async () => renderer?.unmount());
    renderer = null;
    vi.unstubAllGlobals();
  });

  const details = () => renderer!.root.findByProps({ 'data-testid': 'fresh-key-details-stub' });
  const detailsKind = () => details().props['data-governance-kind'];

  it.each([
    ['/console', '/console', `/console/api-keys?key=${keyId}`, '/console/policies'],
    ['', '', `/api-keys?key=${keyId}`, '/policies'],
    ['', '/', `/api-keys?key=${keyId}`, '/policies'],
  ])(
    'navigates from api-keys to /policies with basePath %j and router basename %j',
    async (basePath, basename, initialEntry, expectedPath) => {
      const { client } = makeClient();
      const router = createMemoryRouter(
        [
          {
            path: '*',
            element: (
              <FreshManagedResources
                basePath={basePath}
                client={client}
                credential="test-admin"
                onUnauthorized={vi.fn()}
                onPending={vi.fn()}
              />
            ),
          },
        ],
        basename ? { basename, initialEntries: [initialEntry] } : { initialEntries: [initialEntry] }
      );
      await act(async () => {
        renderer = create(<RouterProvider router={router} />);
      });
      await flush();

      await act(async () => {
        renderer!.root
          .findByProps({ 'data-testid': 'details-policies-link' })
          .props.onClick();
      });
      await flush();

      expect(router.state.location.pathname).toBe(expectedPath);
      expect(router.state.location.pathname).not.toBe('/console/console/policies');
    }
  );

  it('gates governance controls immediately in connect_external without a status probe', async () => {
    const status = vi.fn(() => Promise.resolve(enabledStatus));
    const { client, get } = makeClient({ status });
    await act(async () => {
      renderer = create(
        <MemoryRouter initialEntries={[`/api-keys?key=${keyId}`]}>
          <FreshApiKeys
            client={client}
            credential="test-admin"
            strategy="connect_external"
            onUnauthorized={vi.fn()}
            onCreationPending={vi.fn()}
          />
        </MemoryRouter>
      );
    });
    await flush();

    expect(get.mock.calls.filter(([resource]) => resource === 'cpamp/governance/status')).toHaveLength(
      0
    );
    expect(status).not.toHaveBeenCalled();
    expect(detailsKind()).toBe('external_unsupported');
    expect(renderer!.root.findAllByProps({ 'data-testid': `key-policy-${keyId}` })).toHaveLength(0);
    expect(
      renderer!.root.findAllByProps({ 'data-testid': `key-pool-count-${keyId}` })
    ).toHaveLength(0);

    const menuKeys = renderer!.root
      .findAllByType(DropdownMenu)
      .flatMap((menu) => (menu.props.items as Array<{ key: string }>).map((item) => item.key));
    expect(menuKeys).not.toContain('pause');
    expect(menuKeys).not.toContain('resume');
  });

  it('resets the governance capability probe across external and managed transitions', async () => {
    const first = deferred<typeof enabledStatus>();
    const second = deferred<typeof enabledStatus>();
    let statusCalls = 0;
    const { client, get } = makeClient({
      status: () => {
        statusCalls += 1;
        return statusCalls === 1 ? first.promise : second.promise;
      },
    });
    const renderKeys = (strategy: string | undefined) => (
      <MemoryRouter initialEntries={[`/api-keys?key=${keyId}`]}>
        <FreshApiKeys
          client={client}
          credential="test-admin"
          strategy={strategy}
          onUnauthorized={vi.fn()}
          onCreationPending={vi.fn()}
        />
      </MemoryRouter>
    );

    await act(async () => {
      renderer = create(renderKeys('new_managed'));
    });
    await flush();
    expect(statusCalls).toBe(1);
    expect(detailsKind()).toBe('loading');

    await act(async () => {
      renderer!.update(renderKeys('connect_external'));
    });
    await flush();
    expect(detailsKind()).toBe('external_unsupported');
    expect(statusCalls).toBe(1);

    // A reply from the managed probe is stale after the External transition.
    await act(async () => {
      first.resolve(disabledStatus);
    });
    await flush();
    expect(detailsKind()).toBe('external_unsupported');
    expect(renderer!.root.findAllByProps({ 'data-testid': `key-policy-${keyId}` })).toHaveLength(0);

    await act(async () => {
      renderer!.update(renderKeys('new_managed'));
    });
    await flush();
    expect(statusCalls).toBe(2);
    expect(
      get.mock.calls.filter(([resource]) => resource === 'cpamp/governance/status')
    ).toHaveLength(2);
    expect(detailsKind()).toBe('external_unsupported');

    await act(async () => {
      second.resolve(enabledStatus);
    });
    await flush();
    expect(detailsKind()).toBe('embedded_enabled');
    expect(
      renderer!.root.findAllByProps({ 'data-testid': `key-policy-${keyId}` }).length
    ).toBeGreaterThan(0);
    const menuKeys = renderer!.root
      .findAllByType(DropdownMenu)
      .flatMap((menu) => (menu.props.items as Array<{ key: string }>).map((item) => item.key));
    expect(menuKeys).toContain('pause');
    expect(menuKeys).toContain('resume');
  });

  it('re-probes governance capability after a reload retry and ignores the superseded reply', async () => {
    const first = deferred<typeof enabledStatus>();
    const second = deferred<typeof enabledStatus>();
    let statusCalls = 0;
    const { client } = makeClient({
      status: () => {
        statusCalls += 1;
        return statusCalls === 1 ? first.promise : second.promise;
      },
    });
    const renderKeys = (reloadToken: number) => (
      <MemoryRouter initialEntries={[`/api-keys?key=${keyId}`]}>
        <FreshApiKeys
          client={client}
          credential="test-admin"
          strategy="new_managed"
          reloadToken={reloadToken}
          onUnauthorized={vi.fn()}
          onCreationPending={vi.fn()}
        />
      </MemoryRouter>
    );

    await act(async () => {
      renderer = create(renderKeys(0));
    });
    await flush();
    expect(statusCalls).toBe(1);
    expect(detailsKind()).toBe('loading');

    await act(async () => {
      renderer!.update(renderKeys(1));
    });
    await flush();
    expect(statusCalls).toBe(2);

    await act(async () => {
      first.resolve(disabledStatus);
    });
    await flush();
    expect(detailsKind()).toBe('loading');

    await act(async () => {
      second.resolve(enabledStatus);
    });
    await flush();
    expect(detailsKind()).toBe('embedded_enabled');
  });

  it('opens the selected key when a retained page receives ?key in the router search', async () => {
    const { client, get } = makeClient();
    const router = createMemoryRouter(
      [
        {
          path: '*',
          element: (
            <FreshApiKeys
              client={client}
              credential="test-admin"
              onUnauthorized={vi.fn()}
              onCreationPending={vi.fn()}
            />
          ),
        },
      ],
      { initialEntries: ['/api-keys'] }
    );
    await act(async () => {
      renderer = create(<RouterProvider router={router} />);
    });
    await flush();
    expect(renderer!.root.findAllByProps({ 'data-testid': 'fresh-key-details-stub' })).toHaveLength(
      0
    );

    await act(async () => {
      await router.navigate(`/api-keys?key=${keyId}`);
    });
    await flush();

    expect(details().props['data-key-id']).toBe(keyId);
    expect(
      get.mock.calls.filter(([resource]) => resource === 'api-keys')
    ).toHaveLength(1);
  });
});
