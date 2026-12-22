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
    onRetryGovernanceCapability?: () => void;
    onNavigateToPolicies?: () => void;
    onClose?: () => void;
  }) => (
    <div
      data-testid="fresh-key-details-stub"
      data-key-id={props.id ?? ''}
      data-initial-tab={props.initialTab ?? ''}
      data-governance-kind={props.governanceCapability?.kind ?? ''}
    >
      <button
        type="button"
        data-testid="details-retry-capability"
        onClick={() => props.onRetryGovernanceCapability?.()}
      />
      <button
        type="button"
        data-testid="details-policies-link"
        onClick={() => props.onNavigateToPolicies?.()}
      />
      <button type="button" data-testid="details-close" onClick={() => props.onClose?.()} />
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

const degradedKeyId = 'e'.repeat(32);
const degradedKey: Key = {
  ...baseKey,
  id: degradedKeyId,
  requestId: 'f'.repeat(32),
  maskedPreview: 'cpamp_sk_…eeee',
  name: 'Degraded summary key',
  policyName: undefined,
  poolCount: undefined,
  governanceSummaryState: 'unavailable',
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

function makeClient(
  options: {
    status?: () => Promise<unknown>;
    keys?: Key[];
    /** Overrides the api-keys response promise (for delayed-loading tests). */
    keysResponse?: () => Promise<unknown>;
  } = {}
) {
  const get = vi.fn((resource: string) => {
    if (resource === 'api-keys') {
      if (options.keysResponse) return options.keysResponse();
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

  it('strips the consumed key query parameter while preserving other search params', async () => {
    const { client } = makeClient();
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
      { initialEntries: [`/api-keys?key=${keyId}&filter=saved`] }
    );
    await act(async () => {
      renderer = create(<RouterProvider router={router} />);
    });
    await flush();

    expect(details().props['data-key-id']).toBe(keyId);
    const params = new URLSearchParams(router.state.location.search);
    expect(params.get('key')).toBeNull();
    expect(params.get('filter')).toBe('saved');

    // Closing the drawer after the consumed link was stripped must not reopen
    // it on the next render.
    await act(async () => {
      renderer!.root.findByProps({ 'data-testid': 'details-close' }).props.onClick();
    });
    await flush();
    expect(renderer!.root.findAllByProps({ 'data-testid': 'fresh-key-details-stub' })).toHaveLength(
      0
    );
    expect(router.state.location.search).toBe('?filter=saved');
  });

  it('re-probes governance status when FreshKeyDetails requests a capability retry', async () => {
    let statusAttempts = 0;
    const { client, get } = makeClient({
      status: () => {
        statusAttempts += 1;
        if (statusAttempts === 1) {
          return Promise.reject(new Error('temporary probe failure'));
        }
        return Promise.resolve(enabledStatus);
      },
    });
    await act(async () => {
      renderer = create(
        <MemoryRouter initialEntries={[`/api-keys?key=${keyId}&tab=governance`]}>
          <FreshApiKeys
            client={client}
            credential="test-admin"
            strategy="new_managed"
            onUnauthorized={vi.fn()}
            onCreationPending={vi.fn()}
          />
        </MemoryRouter>
      );
    });
    await flush();
    expect(details().props['data-governance-kind']).toBe('error');
    expect(
      get.mock.calls.filter(([resource]) => resource === 'cpamp/governance/status')
    ).toHaveLength(1);

    await act(async () => {
      renderer!.root.findByProps({ 'data-testid': 'details-retry-capability' }).props.onClick();
    });
    await flush();
    expect(
      get.mock.calls.filter(([resource]) => resource === 'cpamp/governance/status')
    ).toHaveLength(2);
    expect(details().props['data-governance-kind']).toBe('embedded_enabled');
  });
});

describe('FreshApiKeys governance summary degraded state', () => {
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

  async function mountKeys(strategy: string) {
    const { client } = makeClient({
      status: () => Promise.resolve(enabledStatus),
      keys: [degradedKey, baseKey],
    });
    await act(async () => {
      renderer = create(
        <MemoryRouter initialEntries={['/api-keys']}>
          <FreshApiKeys
            client={client}
            credential="test-admin"
            strategy={strategy}
            onUnauthorized={vi.fn()}
            onCreationPending={vi.fn()}
          />
        </MemoryRouter>
      );
    });
    await flush();
  }

  it('renders the degraded summary pill in embedded mode instead of confirmed unbound', async () => {
    await mountKeys('new_managed');
    const badge = renderer!.root.findByProps({
      'data-testid': `key-gov-summary-degraded-${degradedKeyId}`,
    });
    expect(badge).toBeTruthy();
    expect(badge.props.children).toBe('Governance summary unavailable');
    // The confirmed-bound key keeps its policy pill and is never marked degraded.
    expect(
      renderer!.root.findAllByProps({ 'data-testid': `key-gov-summary-degraded-${keyId}` })
    ).toHaveLength(0);
    expect(renderer!.root.findByProps({ 'data-testid': `key-policy-${keyId}` })).toBeTruthy();
  });

  it('never renders the degraded summary pill in External mode', async () => {
    await mountKeys('connect_external');
    expect(
      renderer!.root.findAllByProps({
        'data-testid': `key-gov-summary-degraded-${degradedKeyId}`,
      })
    ).toHaveLength(0);
    expect(
      renderer!.root.findAllByProps({ 'data-testid': `key-policy-${keyId}` })
    ).toHaveLength(0);
  });

  it('renders the degraded summary pill in card view too', async () => {
    await mountKeys('new_managed');
    await act(async () => {
      renderer!.root.findByProps({ 'data-testid': 'key-view-cards' }).props.onClick();
    });
    const badge = renderer!.root.findByProps({
      'data-testid': `key-gov-summary-degraded-${degradedKeyId}`,
    });
    expect(badge.props.children).toBe('Governance summary unavailable');
  });
});

describe('FreshApiKeys deep-link intent lifecycle', () => {
  let renderer: ReactTestRenderer | null = null;
  const keyAId = '1'.repeat(32);
  const keyBId = '2'.repeat(32);
  const missingKeyId = '3'.repeat(32);

  const keyA: Key = {
    ...baseKey,
    id: keyAId,
    requestId: '4'.repeat(32),
    maskedPreview: 'cpamp_sk_…1111',
    name: 'Key A',
  };
  const keyB: Key = {
    ...baseKey,
    id: keyBId,
    requestId: '5'.repeat(32),
    maskedPreview: 'cpamp_sk_…2222',
    name: 'Key B',
  };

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

  const detailsStub = () =>
    renderer!.root.findAllByProps({ 'data-testid': 'fresh-key-details-stub' });

  function renderRouter(
    keysResponse: () => Promise<unknown>,
    options: { credential?: string; initialEntries?: string[] } = {}
  ) {
    const { client } = makeClient({ keysResponse });
    const credential = options.credential ?? 'test-admin';
    const router = createMemoryRouter(
      [
        {
          path: '*',
          element: (
            <FreshApiKeys
              client={client}
              credential={credential}
              onUnauthorized={vi.fn()}
              onCreationPending={vi.fn()}
            />
          ),
        },
      ],
      { initialEntries: options.initialEntries ?? ['/api-keys'] }
    );
    return router;
  }

  it('cancels a pending deep-link when the search is removed before the list resolves', async () => {
    const listResponse = deferred<unknown>();
    const router = renderRouter(() => listResponse.promise, {
      initialEntries: [`/api-keys?key=${keyAId}`],
    });
    await act(async () => {
      renderer = create(<RouterProvider router={router} />);
    });
    await flush();
    // Still loading: the intent exists but must not have opened anything.
    expect(detailsStub()).toHaveLength(0);

    await act(async () => {
      await router.navigate('/api-keys');
    });
    await flush();

    await act(async () => {
      listResponse.resolve({
        keys: [keyA, keyB],
        gatewayPending: false,
        revocationAvailable: false,
      });
    });
    await flush();

    expect(detailsStub()).toHaveLength(0);
  });

  it('replaces a pending A intent with B and opens only B when the list resolves', async () => {
    const listResponse = deferred<unknown>();
    const router = renderRouter(() => listResponse.promise, {
      initialEntries: [`/api-keys?key=${keyAId}`],
    });
    await act(async () => {
      renderer = create(<RouterProvider router={router} />);
    });
    await flush();

    await act(async () => {
      await router.navigate(`/api-keys?key=${keyBId}&tab=governance`);
    });
    await flush();

    await act(async () => {
      listResponse.resolve({
        keys: [keyA, keyB],
        gatewayPending: false,
        revocationAvailable: false,
      });
    });
    await flush();

    const opened = detailsStub();
    expect(opened).toHaveLength(1);
    expect(opened[0].props['data-key-id']).toBe(keyBId);
    expect(opened[0].props['data-initial-tab']).toBe('governance');
  });

  it('discards a nonexistent key intent so a later refresh cannot open it', async () => {
    let keysNow: Key[] = [keyA];
    const { client } = makeClient({
      keysResponse: () =>
        Promise.resolve({
          keys: keysNow,
          gatewayPending: false,
          revocationAvailable: false,
        }),
    });
    const renderKeys = (reloadToken: number) => (
      <MemoryRouter initialEntries={[`/api-keys?key=${missingKeyId}`]}>
        <FreshApiKeys
          client={client}
          credential="test-admin"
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
    expect(detailsStub()).toHaveLength(0);

    // A later refresh adds the previously missing id. The cancelled intent must
    // not spontaneously open the drawer.
    keysNow = [keyA, keyB, { ...keyA, id: missingKeyId, requestId: '6'.repeat(32) }];
    await act(async () => {
      renderer!.update(renderKeys(1));
    });
    await flush();

    expect(detailsStub()).toHaveLength(0);
  });

  it('cancels an earlier valid intent when the search becomes invalid', async () => {
    const listResponse = deferred<unknown>();
    const router = renderRouter(() => listResponse.promise, {
      initialEntries: [`/api-keys?key=${keyAId}`],
    });
    await act(async () => {
      renderer = create(<RouterProvider router={router} />);
    });
    await flush();

    await act(async () => {
      await router.navigate('/api-keys?key=bad');
    });
    await flush();

    await act(async () => {
      listResponse.resolve({
        keys: [keyA, keyB],
        gatewayPending: false,
        revocationAvailable: false,
      });
    });
    await flush();

    expect(detailsStub()).toHaveLength(0);
  });

  it('cancels a pending deep-link when the credential changes during loading', async () => {
    const listResponse = deferred<unknown>();
    const { client } = makeClient({ keysResponse: () => listResponse.promise });
    const renderCredential = (credential: string) => (
      <MemoryRouter initialEntries={[`/api-keys?key=${keyAId}`]}>
        <FreshApiKeys
          client={client}
          credential={credential}
          onUnauthorized={vi.fn()}
          onCreationPending={vi.fn()}
        />
      </MemoryRouter>
    );
    await act(async () => {
      renderer = create(renderCredential('admin-1'));
    });
    await flush();

    // A new admin session replaces the credential before the list resolves.
    await act(async () => {
      renderer!.update(renderCredential('admin-2'));
    });
    await flush();

    await act(async () => {
      listResponse.resolve({
        keys: [keyA, keyB],
        gatewayPending: false,
        revocationAvailable: false,
      });
    });
    await flush();

    expect(detailsStub()).toHaveLength(0);
  });

  it('cancels a pending deep-link when the retained route hides during loading', async () => {
    const listResponse = deferred<unknown>();
    const { client } = makeClient({ keysResponse: () => listResponse.promise });
    const renderVisible = (visible: boolean) => (
      <MemoryRouter initialEntries={[`/api-keys?key=${keyAId}`]}>
        <FreshApiKeys
          client={client}
          credential="test-admin"
          visible={visible}
          onUnauthorized={vi.fn()}
          onCreationPending={vi.fn()}
        />
      </MemoryRouter>
    );
    await act(async () => {
      renderer = create(renderVisible(true));
    });
    await flush();
    expect(detailsStub()).toHaveLength(0);

    await act(async () => {
      renderer!.update(renderVisible(false));
    });
    await flush();

    await act(async () => {
      listResponse.resolve({
        keys: [keyA, keyB],
        gatewayPending: false,
        revocationAvailable: false,
      });
    });
    await flush();

    expect(detailsStub()).toHaveLength(0);
  });

  it('opens keyB on re-entry when the search arrives while the retained route is hidden', async () => {
    const { client } = makeClient({
      keysResponse: () =>
        Promise.resolve({
          keys: [keyA, keyB],
          gatewayPending: false,
          revocationAvailable: false,
        }),
    });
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
      { initialEntries: ['/policies'] }
    );
    await act(async () => {
      renderer = create(<RouterProvider router={router} />);
    });
    await flush();

    // The deep-link arrives while the keys route is not the active one.
    await act(async () => {
      await router.navigate(`/api-keys?key=${keyBId}`);
    });
    await flush();

    const opened = detailsStub();
    expect(opened).toHaveLength(1);
    expect(opened[0].props['data-key-id']).toBe(keyBId);
  });

  it('keeps the same ?key search pending across a hide and re-entry (fresh intent)', async () => {
    const listResponse = deferred<unknown>();
    const { client } = makeClient({ keysResponse: () => listResponse.promise });
    const renderVisible = (visible: boolean) => (
      <MemoryRouter initialEntries={[`/api-keys?key=${keyBId}`]}>
        <FreshApiKeys
          client={client}
          credential="test-admin"
          visible={visible}
          onUnauthorized={vi.fn()}
          onCreationPending={vi.fn()}
        />
      </MemoryRouter>
    );
    await act(async () => {
      renderer = create(renderVisible(true));
    });
    await flush();

    // Hide the route while the list is still loading: the intent is cancelled.
    await act(async () => {
      renderer!.update(renderVisible(false));
    });
    await flush();
    await act(async () => {
      listResponse.resolve({
        keys: [keyA, keyB],
        gatewayPending: false,
        revocationAvailable: false,
      });
    });
    await flush();
    expect(detailsStub()).toHaveLength(0);

    // Re-entering the route with the same search creates a fresh intent that
    // now resolves against the loaded list.
    await act(async () => {
      renderer!.update(renderVisible(true));
    });
    await flush();

    const opened = detailsStub();
    expect(opened).toHaveLength(1);
    expect(opened[0].props['data-key-id']).toBe(keyBId);
  });

  it('opens keyB cleanly when the retained route re-enters with ?key=keyB', async () => {
    const { client } = makeClient({
      keysResponse: () =>
        Promise.resolve({
          keys: [keyA, keyB],
          gatewayPending: false,
          revocationAvailable: false,
        }),
    });
    const renderVisible = (visible: boolean) => (
      <MemoryRouter initialEntries={[`/api-keys?key=${keyBId}`]}>
        <FreshApiKeys
          client={client}
          credential="test-admin"
          visible={visible}
          onUnauthorized={vi.fn()}
          onCreationPending={vi.fn()}
        />
      </MemoryRouter>
    );
    await act(async () => {
      renderer = create(renderVisible(false));
    });
    await flush();
    expect(detailsStub()).toHaveLength(0);

    await act(async () => {
      renderer!.update(renderVisible(true));
    });
    await flush();

    const opened = detailsStub();
    expect(opened).toHaveLength(1);
    expect(opened[0].props['data-key-id']).toBe(keyBId);
  });
});
