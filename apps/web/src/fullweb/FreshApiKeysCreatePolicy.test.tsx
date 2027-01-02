import type { ReactNode } from 'react';
import { act, create, type ReactTestRenderer } from 'react-test-renderer';
import { MemoryRouter } from 'react-router-dom';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { FreshApiKeys } from './FreshApiKeys';
import { PublicApiError, type PublicApiClient } from './publicApi';
import type { Key } from './freshKeyMetadata';
import i18n from '../i18n';

vi.mock('../components/ui/Modal', () => ({
  Modal: ({
    open,
    children,
    footer,
  }: {
    open: boolean;
    children?: ReactNode;
    footer?: ReactNode;
  }) =>
    open ? (
      <div data-testid="modal-stub">
        {children}
        {footer}
      </div>
    ) : null,
}));

vi.mock('./FreshKeyDetails', () => ({
  FreshKeyDetails: () => null,
  FreshKeyRenameModal: () => null,
}));

const activePolicyId = '11111111111111111111111111111101';
const disabledPolicyId = '11111111111111111111111111111102';
const createdKeyId = '99999999999999999999999999999999';
const createdRequestId = 'bb'.repeat(16);
const createdSecret = `cpamp_sk_${'c'.repeat(64)}`;

const activePolicy = {
  id: activePolicyId,
  name: 'Team Standard Quota',
  revision: 2,
  state: 'active',
  enforcement: 'observed',
  action: 'notify',
  rules: [
    {
      id: 'rule_1',
      metric: 'request',
      enforcement: 'soft',
      action: 'reject',
      durability: 'crash_durable',
      limitValue: 2000,
      window: { kind: 'fixed', durationMs: 86_400_000, anchorAtMs: 1_700_000_000_000 },
    },
  ],
  boundKeyCount: 1,
  createdAtMs: 1000,
  updatedAtMs: 2000,
};

const disabledPolicy = {
  ...activePolicy,
  id: disabledPolicyId,
  name: 'Archived Policy',
  state: 'disabled',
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

const existingKey: Key = {
  id: 'a'.repeat(32),
  requestId: 'd'.repeat(32),
  maskedPreview: 'cpamp_sk_…aaaa',
  createdAtMs: 1000,
  managerState: 'persisted',
  runtimeState: 'effective_observed',
  name: 'Existing Key',
  nameRevision: 1,
  lifecycle: 'active',
  origin: 'workspace',
};

const createdKey: Key = {
  id: createdKeyId,
  requestId: createdRequestId,
  maskedPreview: 'cpamp_sk_…cccc',
  createdAtMs: 2000,
  managerState: 'persisted',
  runtimeState: 'effective_observed',
  name: 'New Bound Key',
  nameRevision: 1,
  lifecycle: 'active',
  origin: 'workspace',
};

async function flush() {
  await act(async () => {
    await new Promise<void>((resolve) => setTimeout(resolve, 0));
  });
}

describe('FreshApiKeys optional policy binding on create', () => {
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

  function makeCreateClient(opts: {
    status?: unknown;
    bindErrorOnce?: Error;
    bindHandler?: (body: Record<string, unknown>, call: number) => Promise<unknown>;
    effectivePolicy?: unknown;
    createdKeyOverride?: Partial<Key>;
    createdSecretOverride?: string | undefined;
    policiesError?: Error;
  } = {}) {
    let bindCalls = 0;
    const get = vi.fn((resource: string) => {
      if (resource === 'api-keys') {
        return Promise.resolve({
          keys: [existingKey],
          gatewayPending: false,
          revocationAvailable: true,
        });
      }
      if (resource.startsWith('api-keys/usage-summary')) {
        return Promise.resolve({ fromMs: 1000, toMs: 2000, coverage: { state: 'complete', reason: 'observed' }, items: [] });
      }
      if (resource === 'api-keys/access-info') {
        return Promise.resolve({ mode: 'new_managed', managementBasePath: '/console', inferenceBasePath: '/api', protocols: [], ready: true });
      }
      if (resource === 'api-keys/operations/latest') {
        return Promise.resolve({ operation: null, runtimeState: 'effective_observed', expiresAtMs: 0, nextStep: '' });
      }
      if (resource === 'cpamp/governance/status') {
        return Promise.resolve(opts.status ?? enabledStatus);
      }
      if (resource === 'cpamp/governance/policies') {
        if (opts.policiesError) return Promise.reject(opts.policiesError);
        return Promise.resolve({ policies: [activePolicy, disabledPolicy] });
      }
      if (resource === `api-keys/${createdKeyId}/effective-policy` && opts.effectivePolicy) {
        return Promise.resolve(opts.effectivePolicy);
      }
      return Promise.reject(new Error(`unexpected GET ${resource}`));
    });

    const post = vi.fn((resource: string, body: Record<string, unknown>) => {
      if (resource === 'api-keys') {
        return Promise.resolve({
          key: {
            ...createdKey,
            ...opts.createdKeyOverride,
            requestId: String(body.requestId),
            name: String(body.name || createdKey.name),
          },
          ...('createdSecretOverride' in opts
            ? opts.createdSecretOverride !== undefined
              ? { createdSecret: opts.createdSecretOverride }
              : {}
            : { createdSecret }),
        });
      }
      return Promise.reject(new Error(`unexpected POST ${resource}`));
    });

    const put = vi.fn((resource: string, body: Record<string, unknown>) => {
      if (resource === `api-keys/${createdKeyId}/policy`) {
        bindCalls += 1;
        if (opts.bindHandler) {
          return opts.bindHandler(body, bindCalls);
        }
        if (opts.bindErrorOnce && bindCalls === 1) {
          return Promise.reject(opts.bindErrorOnce);
        }
        return Promise.resolve({
          binding: {
            apiKeyId: createdKeyId,
            policyId: String(body.policyId),
            revision: 1,
            enabled: true,
            createdAtMs: 2000,
            updatedAtMs: 2000,
          },
          enforcementStatus: 'pending',
        });
      }
      return Promise.reject(new Error(`unexpected PUT ${resource}`));
    });

    const del = vi.fn(() => Promise.reject(new Error('unexpected DELETE')));
    return {
      client: { get, post, put, delete: del } as unknown as PublicApiClient,
      get,
      post,
      put,
    };
  }

  function nodeText(node: unknown): string {
    if (typeof node === 'string' || typeof node === 'number') return String(node);
    if (Array.isArray(node)) return node.map(nodeText).join('');
    if (node && typeof node === 'object' && 'children' in node) {
      return nodeText((node as { children?: unknown }).children);
    }
    return '';
  }

  async function openCreateModal() {
    const createBtn = renderer!.root.findAllByType('button').find((btn) => {
      const testId = String(btn.props['data-testid'] ?? '');
      const label = nodeText(btn);
      return testId.includes('create-key') || label.includes('Create') || label.includes('New Key');
    });
    expect(createBtn).toBeTruthy();
    await act(async () => {
      createBtn!.props.onClick();
    });
    await flush();
  }

  it('lists active policies on create modal and automatically binds the chosen policy after key creation', async () => {
    const { client, post, put } = makeCreateClient();
    await act(async () => {
      renderer = create(
        <MemoryRouter initialEntries={['/api-keys']}>
          <FreshApiKeys
            client={client}
            credential="admin-key"
            strategy="new_managed"
            onUnauthorized={vi.fn()}
            onCreationPending={vi.fn()}
          />
        </MemoryRouter>
      );
    });
    await flush();
    await openCreateModal();

    const select = renderer!.root.findByProps({ 'data-testid': 'create-key-policy-select' });
    const options = select.findAllByType('option');
    expect(options.map((o) => o.props.value)).toEqual(['', activePolicyId]);

    await act(async () => {
      renderer!.root
        .findByProps({ 'data-testid': 'create-key-name-input' })
        .props.onChange({ target: { value: 'New Bound Key' } });
      select.props.onChange({ target: { value: activePolicyId } });
    });

    const form = renderer!.root.findByProps({ id: 'create-key-form' });
    await act(async () => {
      form.props.onSubmit({ preventDefault: vi.fn() });
    });
    await flush();

    expect(post).toHaveBeenCalledWith(
      'api-keys',
      expect.objectContaining({ name: 'New Bound Key' }),
      expect.anything()
    );
    expect(put).toHaveBeenCalledWith(
      `api-keys/${createdKeyId}/policy`,
      { policyId: activePolicyId, expectedBindingRevision: 0 },
      expect.anything()
    );

    expect(
      renderer!.root.findByProps({ 'data-testid': 'created-client-secret' }).props.children
    ).toBe(createdSecret);
    const bindStatus = renderer!.root.findByProps({
      'data-testid': 'create-key-policy-bind-status',
    });
    expect(JSON.stringify(bindStatus.children)).toContain('Team Standard Quota');
    // Key table row immediately reflects the bound policy name
    expect(
      renderer!.root.findByProps({ 'data-testid': `key-policy-${createdKeyId}` }).props.children
    ).toBe('Team Standard Quota');
  });

  it('preserves created secret and supports retry when post-create policy binding fails', async () => {
    const { client, put } = makeCreateClient({
      bindErrorOnce: new PublicApiError('http', 503),
    });
    await act(async () => {
      renderer = create(
        <MemoryRouter initialEntries={['/api-keys']}>
          <FreshApiKeys
            client={client}
            credential="admin-key"
            strategy="new_managed"
            onUnauthorized={vi.fn()}
            onCreationPending={vi.fn()}
          />
        </MemoryRouter>
      );
    });
    await flush();
    await openCreateModal();

    const select = renderer!.root.findByProps({ 'data-testid': 'create-key-policy-select' });
    await act(async () => {
      select.props.onChange({ target: { value: activePolicyId } });
    });

    const form = renderer!.root.findByProps({ id: 'create-key-form' });
    await act(async () => {
      form.props.onSubmit({ preventDefault: vi.fn() });
    });
    await flush();

    // Secret must remain visible even though binding failed
    expect(
      renderer!.root.findByProps({ 'data-testid': 'created-client-secret' }).props.children
    ).toBe(createdSecret);
    const retryBtn = renderer!.root.findByProps({
      'data-testid': 'retry-create-key-policy-bind',
    });
    await act(async () => {
      retryBtn.props.onClick();
    });
    await flush();

    expect(put).toHaveBeenCalledTimes(2);
    expect(
      renderer!.root.findAllByProps({ 'data-testid': 'retry-create-key-policy-bind' })
    ).toHaveLength(0);
    expect(
      JSON.stringify(
        renderer!.root.findByProps({ 'data-testid': 'create-key-policy-bind-status' }).children
      )
    ).toContain('Team Standard Quota');
  });

  it('does not call bindKeyPolicy when policy is left unbound and hides picker when governance is disabled', async () => {
    const { client, put } = makeCreateClient();
    await act(async () => {
      renderer = create(
        <MemoryRouter initialEntries={['/api-keys']}>
          <FreshApiKeys
            client={client}
            credential="admin-key"
            strategy="new_managed"
            onUnauthorized={vi.fn()}
            onCreationPending={vi.fn()}
          />
        </MemoryRouter>
      );
    });
    await flush();
    await openCreateModal();

    const form = renderer!.root.findByProps({ id: 'create-key-form' });
    await act(async () => {
      form.props.onSubmit({ preventDefault: vi.fn() });
    });
    await flush();
    expect(put).not.toHaveBeenCalled();

    await act(async () => renderer?.unmount());
    renderer = null;

    // Governance disabled -> picker hidden, no policy list fetch
    const disabled = makeCreateClient({ status: disabledStatus });
    await act(async () => {
      renderer = create(
        <MemoryRouter initialEntries={['/api-keys']}>
          <FreshApiKeys
            client={disabled.client}
            credential="admin-key"
            strategy="new_managed"
            onUnauthorized={vi.fn()}
            onCreationPending={vi.fn()}
          />
        </MemoryRouter>
      );
    });
    await flush();
    await openCreateModal();

    expect(
      renderer!.root.findAllByProps({ 'data-testid': 'create-key-policy-select' })
    ).toHaveLength(0);
    expect(disabled.get).not.toHaveBeenCalledWith('cpamp/governance/policies', expect.anything());
  });

  it('uses expect-unbound CAS and reconciles concurrent binding conflict without overwriting another policy', async () => {
    const otherPolicyId = '33333333333333333333333333333303';
    const { client, put } = makeCreateClient({
      bindHandler: (_body, call) => {
        if (call === 1) return Promise.reject(new PublicApiError('http', 503));
        return Promise.reject(new PublicApiError('http', 409, undefined, 'governance_revision_conflict'));
      },
      effectivePolicy: {
        apiKeyId: createdKeyId,
        lifecycle: 'active',
        paused: false,
        governanceRevision: 4,
        restoreEpoch: 1,
        evaluatedAtMs: 2500,
        enforcementStatus: 'pending',
        binding: {
          apiKeyId: createdKeyId,
          policyId: otherPolicyId,
          revision: 1,
          enabled: true,
          createdAtMs: 2400,
          updatedAtMs: 2400,
        },
        policy: {
          id: otherPolicyId,
          name: 'Other Admin Policy',
          revision: 1,
          state: 'active',
          enforcement: 'observed',
          action: 'notify',
        },
        quotaRules: [],
        recentDecisions: [],
      },
    });
    await act(async () => {
      renderer = create(
        <MemoryRouter initialEntries={['/api-keys']}>
          <FreshApiKeys
            client={client}
            credential="admin-key"
            strategy="new_managed"
            onUnauthorized={vi.fn()}
            onCreationPending={vi.fn()}
          />
        </MemoryRouter>
      );
    });
    await flush();
    await openCreateModal();

    await act(async () => {
      renderer!.root
        .findByProps({ 'data-testid': 'create-key-policy-select' })
        .props.onChange({ target: { value: activePolicyId } });
    });
    await act(async () => {
      renderer!.root.findByProps({ id: 'create-key-form' }).props.onSubmit({ preventDefault: vi.fn() });
    });
    await flush();

    // Retry hits 409 conflict; reconciles to the other admin's binding without overwriting and removes Retry
    await act(async () => {
      renderer!.root.findByProps({ 'data-testid': 'retry-create-key-policy-bind' }).props.onClick();
    });
    await flush();

    expect(put).toHaveBeenLastCalledWith(
      `api-keys/${createdKeyId}/policy`,
      { policyId: activePolicyId, expectedBindingRevision: 0 },
      expect.anything()
    );
    expect(
      renderer!.root.findAllByProps({ 'data-testid': 'retry-create-key-policy-bind' })
    ).toHaveLength(0);
    expect(
      JSON.stringify(
        renderer!.root.findByProps({ 'data-testid': 'create-key-policy-bind-status' }).children
      )
    ).toContain('Other Admin Policy');
    expect(
      renderer!.root.findByProps({ 'data-testid': `key-policy-${createdKeyId}` }).props.children
    ).toBe('Other Admin Policy');
  });

  it('keeps created secret visible and does not call onUnauthorized when optional post-create bind returns 401', async () => {
    const onUnauthorized = vi.fn();
    const { client } = makeCreateClient({
      bindErrorOnce: new PublicApiError('authentication', 401),
    });
    await act(async () => {
      renderer = create(
        <MemoryRouter initialEntries={['/api-keys']}>
          <FreshApiKeys
            client={client}
            credential="admin-key"
            strategy="new_managed"
            onUnauthorized={onUnauthorized}
            onCreationPending={vi.fn()}
          />
        </MemoryRouter>
      );
    });
    await flush();
    await openCreateModal();

    await act(async () => {
      renderer!.root
        .findByProps({ 'data-testid': 'create-key-policy-select' })
        .props.onChange({ target: { value: activePolicyId } });
    });
    await act(async () => {
      renderer!.root.findByProps({ id: 'create-key-form' }).props.onSubmit({ preventDefault: vi.fn() });
    });
    await flush();

    expect(onUnauthorized).not.toHaveBeenCalled();
    expect(
      renderer!.root.findByProps({ 'data-testid': 'created-client-secret' }).props.children
    ).toBe(createdSecret);
    expect(
      renderer!.root.findByProps({ 'data-testid': 'create-key-policy-bind-status' })
    ).toBeTruthy();
  });

  it('locks recovery dismissal while policy bind retry is in flight', async () => {
    let resolveRetry!: (val: unknown) => void;
    const onCreationPending = vi.fn();
    const { client } = makeCreateClient({
      createdKeyOverride: { runtimeState: 'not_applied' },
      createdSecretOverride: undefined,
      bindHandler: (body, call) => {
        if (call === 1) return Promise.reject(new PublicApiError('http', 503));
        return new Promise((resolve) => {
          resolveRetry = () =>
            resolve({
              binding: {
                apiKeyId: createdKeyId,
                policyId: String(body.policyId),
                revision: 1,
                enabled: true,
                createdAtMs: 2000,
                updatedAtMs: 2000,
              },
              enforcementStatus: 'pending',
            });
        });
      },
    });
    await act(async () => {
      renderer = create(
        <MemoryRouter initialEntries={['/api-keys']}>
          <FreshApiKeys
            client={client}
            credential="admin-key"
            strategy="new_managed"
            onUnauthorized={vi.fn()}
            onCreationPending={onCreationPending}
          />
        </MemoryRouter>
      );
    });
    await flush();
    await openCreateModal();

    await act(async () => {
      renderer!.root
        .findByProps({ 'data-testid': 'create-key-policy-select' })
        .props.onChange({ target: { value: activePolicyId } });
    });
    await act(async () => {
      renderer!.root.findByProps({ id: 'create-key-form' }).props.onSubmit({ preventDefault: vi.fn() });
    });
    await flush();

    // Dismiss button is available before retry starts
    expect(
      renderer!.root.findAllByProps({ 'data-testid': 'dismiss-create-recovery' })
    ).toHaveLength(1);

    // Start retry without resolving it yet: mutation lock hides dismissal while retry is in flight
    await act(async () => {
      renderer!.root.findByProps({ 'data-testid': 'retry-create-key-policy-bind' }).props.onClick();
    });
    expect(
      renderer!.root.findAllByProps({ 'data-testid': 'dismiss-create-recovery' })
    ).toHaveLength(0);
    expect(renderer!.root.findAllByProps({ 'data-testid': 'create-apply-recovery' })).toHaveLength(1);

    await act(async () => {
      resolveRetry(undefined);
    });
    await flush();

    expect(
      renderer!.root.findByProps({ 'data-testid': 'dismiss-create-recovery' }).props.disabled
    ).toBe(false);
    expect(
      JSON.stringify(
        renderer!.root.findByProps({ 'data-testid': 'create-key-policy-bind-status' }).children
      )
    ).toContain('Team Standard Quota');
  });
});
