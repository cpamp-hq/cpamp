import { describe, expect, it, vi } from 'vitest';
import { PublicApiError, type FullWebCredential, type PublicApiClient } from './publicApi';
import {
  governanceText,
  governanceWatermarkHelpKey,
  governanceWatermarkKey,
  governanceCoverageKey,
  governanceCoverageHelpKey,
  governanceEnforcementKey,
  governanceLifecycleKey,
  governanceModeKey,
  governanceMetricKey,
  governanceWindowKey,
  governanceActionKey,
  governanceDurabilityKey,
  governanceWeekdayKey,
} from '../i18n/governanceWorkspace';
import {
  clonePolicyDraft,
  createGovernanceApi,
  deriveGovernanceCapability,
  formatGovernanceError,
  type EffectivePolicyView,
  type GlobalConfigView,
  type PolicyView,
  type PoolView,
} from './governanceApi';

const credential: FullWebCredential = { kind: 'admin', value: 'full-web-admin-secret' };
const policyId = 'a'.repeat(32);
const poolId = 'p'.repeat(32);
const keyId = 'key-1';

const pool: PoolView = {
  id: poolId,
  name: 'Team pool',
  revision: 1,
  state: 'active',
  rules: [
    {
      id: 'pr'.repeat(16),
      metric: 'request',
      enforcement: 'soft',
      action: 'reject',
      durability: 'none',
      limitValue: 50,
      window: { kind: 'rolling', durationMs: 60000 },
    },
  ],
  memberCount: 1,
  memberIds: [keyId],
  createdAtMs: 1000,
  updatedAtMs: 2000,
};

const globalConfig: GlobalConfigView = {
  revision: 5,
  globalAccess: {
    ipAccess: { ruleId: 'g1'.repeat(16), mode: 'allowlist', cidrs: ['10.0.0.0/8'] },
    scheduleAccess: {
      ruleId: 'g2'.repeat(16),
      mode: 'allowlist',
      timezone: 'Asia/Shanghai',
      windows: [{ days: [1, 2, 3, 4, 5], startMinute: 540, endMinute: 1080 }],
    },
    anomalyIpBan: {
      ruleId: 'g3'.repeat(16),
      enabled: true,
      failureThreshold: 10,
      windowSeconds: 60,
      banDurationSeconds: 300,
      maxTrackedIps: 1024,
      exemptCidrs: ['10.0.0.0/8'],
    },
  },
  globalTraffic: {
    maxConcurrentRequests: 100,
    globalRpm: 600,
    globalBurst: 60,
    queueMaxDepth: 128,
    queueTimeoutMs: 5000,
  },
  updatedAtMs: 2000,
};

const policy: PolicyView = {
  id: policyId,
  name: 'Team production',
  revision: 3,
  state: 'active',
  enforcement: 'soft',
  action: 'notify',
  rules: [
    {
      id: 'r1'.repeat(16),
      metric: 'request',
      enforcement: 'soft',
      action: 'reject',
      durability: 'none',
      limitValue: 100,
      modelSelector: 'gpt-5',
      window: { kind: 'fixed', durationMs: 60000, timezone: 'UTC' },
    },
  ],
  traffic: {
    rpm: 60,
    burst: 10,
    maxConcurrent: 4,
    maxRequestBodyBytes: 65536,
    queueMaxDepth: 32,
    queueTimeoutMs: 2500,
    rpmRuleId: 'r2'.repeat(16),
    concurrencyRuleId: 'r3'.repeat(16),
    bodySizeRuleId: 'r4'.repeat(16),
    modelLimits: [{ ruleId: 'r5'.repeat(16), model: 'gpt-5', rpm: 20, maxConcurrent: 2 }],
  },
  modelAccess: {
    ruleId: 'r6'.repeat(16),
    mode: 'allowlist',
    models: ['gpt-5', 'claude-4'],
    denyReservedPrefixes: true,
  },
  ipAccess: { ruleId: 'r7'.repeat(16), mode: 'allowlist', cidrs: ['10.0.0.0/8'] },
  endpointAccess: {
    ruleId: 'r8'.repeat(16),
    mode: 'denylist',
    protocols: ['ws'],
    endpoints: ['/v1/realtime'],
    denyUngovernedSpecialPaths: true,
  },
  scheduleAccess: {
    ruleId: 'r9'.repeat(16),
    mode: 'allowlist',
    timezone: 'UTC',
    windows: [
      { days: [1, 2, 3, 4, 5], startMinute: 540, endMinute: 1080 },
      { days: [5], startMinute: 1320, endMinute: 360 },
    ],
  },
  boundKeyCount: 2,
  createdAtMs: 1000,
  updatedAtMs: 2000,
};

type ClientHandlers = {
  get?: (resource: string, credential?: FullWebCredential) => unknown;
  post?: (resource: string, body: unknown, credential: FullWebCredential) => unknown;
  put?: (resource: string, body: unknown, credential: FullWebCredential) => unknown;
  delete?: (
    resource: string,
    options?: { credential: FullWebCredential } | FullWebCredential
  ) => unknown;
};

function mockClient(handlers: ClientHandlers = {}) {
  const get = vi.fn(async (resource: string, credential?: FullWebCredential) =>
    handlers.get ? handlers.get(resource, credential) : {}
  );
  const post = vi.fn(async (resource: string, body: unknown, credential: FullWebCredential) =>
    handlers.post ? handlers.post(resource, body, credential) : {}
  );
  const put = vi.fn(async (resource: string, body: unknown, credential: FullWebCredential) =>
    handlers.put ? handlers.put(resource, body, credential) : {}
  );
  const del = vi.fn(
    async (resource: string, options?: { credential: FullWebCredential } | FullWebCredential) =>
      handlers.delete ? handlers.delete(resource, options) : {}
  );
  const client = {
    get: get as unknown as PublicApiClient['get'],
    post: post as unknown as PublicApiClient['post'],
    put: put as unknown as PublicApiClient['put'],
    delete: del as unknown as NonNullable<PublicApiClient['delete']>,
  } satisfies PublicApiClient;
  return { client, get, post, put, delete: del };
}

describe('governanceApi request mapping', () => {
  it('covers the read and list methods on cpamp/governance resources', async () => {
    const { client } = mockClient({
      get: (resource: string) => {
        if (resource === 'cpamp/governance/status') {
          return {
            supported: true,
            enforcementEnabled: true,
            mode: 'new_managed',
            reason: '',
            revision: 3,
            restoreEpoch: 1,
            evaluatedAtMs: 1000,
          };
        }
        if (resource === 'cpamp/governance/policies') return { policies: [policy] };
        if (resource === `cpamp/governance/policies/${policyId}`) return policy;
        if (resource === `cpamp/governance/policies/${policyId}/bindings`) {
          return {
            policyId,
            bindings: [
              {
                apiKeyId: keyId,
                keyName: 'Team Key',
                maskedPreview: 'sk-…abcd',
                lifecycle: 'active',
                paused: false,
                bindingRevision: 2,
                enabled: true,
                createdAtMs: 1000,
                updatedAtMs: 2000,
              },
            ],
          };
        }
        if (resource === 'cpamp/governance/global') return globalConfig;
        if (resource === 'cpamp/governance/pools') return { pools: [pool] };
        if (resource === `cpamp/governance/pools/${poolId}`) return pool;
        throw new Error(`unexpected ${resource}`);
      },
    });
    const api = createGovernanceApi(client, credential);
    expect((await api.getStatus()).revision).toBe(3);
    expect(await api.listPolicies()).toHaveLength(1);
    expect((await api.getPolicy(policyId)).id).toBe(policyId);
    expect((await api.listPolicyBindings(policyId)).bindings[0].apiKeyId).toBe(keyId);
    expect((await api.getGlobalConfig()).revision).toBe(5);
    expect(await api.listPools()).toHaveLength(1);
    expect((await api.getPool(poolId)).memberCount).toBe(1);
  });

  it('maps policy mutations with expectedRevision and state bodies', async () => {
    const { client, post, put } = mockClient({
      post: (_r: string, body: unknown) => {
        const state =
          typeof body === 'object' && body !== null && 'state' in body ? body.state : undefined;
        return {
          policy: state === 'disabled' ? { ...policy, state: 'disabled' } : policy,
          enforcementStatus: 'pending',
        };
      },
      put: () => ({ policy: { ...policy, revision: 4 }, enforcementStatus: 'pending' }),
    });
    const api = createGovernanceApi(client, credential);
    await api.createPolicy({ name: 'New', rules: [] });
    expect(post).toHaveBeenCalledWith(
      'cpamp/governance/policies',
      { name: 'New', rules: [] },
      credential
    );
    await api.updatePolicy(policyId, {
      expectedRevision: 3,
      name: 'Updated',
      rules: [],
    });
    expect(put).toHaveBeenCalledWith(
      `cpamp/governance/policies/${policyId}`,
      { expectedRevision: 3, name: 'Updated', rules: [] },
      credential
    );
    const disabled = await api.setPolicyState(policyId, { expectedRevision: 3, state: 'disabled' });
    expect(disabled.state).toBe('disabled');
    expect(post).toHaveBeenLastCalledWith(
      `cpamp/governance/policies/${policyId}/state`,
      { expectedRevision: 3, state: 'disabled' },
      credential
    );
  });

  it('maps policy and pool deletion with expectedRevision CAS', async () => {
    const { client, delete: del } = mockClient();
    const api = createGovernanceApi(client, credential);
    await api.deletePolicy(policyId, 7);
    expect(del).toHaveBeenCalledWith(`cpamp/governance/policies/${policyId}?expectedRevision=7`, {
      credential,
    });
    await api.deletePolicy(policyId);
    expect(del).toHaveBeenLastCalledWith(`cpamp/governance/policies/${policyId}`, { credential });
    await api.deletePool(poolId, 2);
    expect(del).toHaveBeenLastCalledWith(`cpamp/governance/pools/${poolId}?expectedRevision=2`, {
      credential,
    });
  });

  it('maps key pause, resume, expiry, bind, unbind, and effective policy', async () => {
    const {
      client,
      post,
      put,
      delete: del,
    } = mockClient({
      get: () => ({
        apiKeyId: keyId,
        keyName: 'Team Key',
        lifecycle: 'active',
        paused: false,
        governanceRevision: 3,
        restoreEpoch: 1,
        evaluatedAtMs: 1000,
        enforcementStatus: 'disabled',
        quotaRules: [],
        recentDecisions: [],
      }),
      post: () => ({ id: keyId }),
      put: () => ({
        binding: { apiKeyId: keyId, policyId, revision: 1, enabled: true },
        enforcementStatus: 'pending',
      }),
    });
    const api = createGovernanceApi(client, credential);
    await api.pauseKey(keyId);
    expect(post).toHaveBeenCalledWith(`api-keys/${keyId}/pause`, {}, credential);
    await api.resumeKey(keyId);
    expect(post).toHaveBeenLastCalledWith(`api-keys/${keyId}/resume`, {}, credential);
    await api.setKeyExpiry(keyId, 1700000000000);
    expect(put).toHaveBeenCalledWith(
      `api-keys/${keyId}/expiry`,
      { expiresAtMs: 1700000000000 },
      credential
    );
    await api.bindKeyPolicy(keyId, {
      policyId,
      enabled: true,
      expectedBindingRevision: 0,
      expectedPolicyId: policyId,
    });
    expect(put).toHaveBeenLastCalledWith(
      `api-keys/${keyId}/policy`,
      { policyId, enabled: true, expectedBindingRevision: 0, expectedPolicyId: policyId },
      credential
    );
    await api.unbindKeyPolicy(keyId, { expectedBindingRevision: 2, expectedPolicyId: policyId });
    expect(del).toHaveBeenLastCalledWith(
      `api-keys/${keyId}/policy?expectedBindingRevision=2&expectedPolicyId=${policyId}`,
      { credential }
    );
    await api.unbindKeyPolicy(keyId);
    expect(del).toHaveBeenLastCalledWith(`api-keys/${keyId}/policy`, {
      credential,
    });
    expect((await api.getKeyEffectivePolicy(keyId)).enforcementStatus).toBe('disabled');
  });

  it('maps global, pool, membership, and restore epoch mutations', async () => {
    const {
      client,
      post,
      put,
      delete: del,
    } = mockClient({
      get: (resource: string) => {
        if (resource === 'cpamp/governance/pools') return { pools: [pool] };
        return globalConfig;
      },
      post: (resource: string) => {
        if (resource === 'cpamp/governance/restore-epoch') {
          return {
            restoreEpoch: 2,
            governanceRevision: 6,
            updatedAtMs: 3000,
            enforcementStatus: 'pending',
          };
        }
        return { pool, enforcementStatus: 'pending' };
      },
      put: (resource: string) => {
        if (resource.includes('/members/')) {
          return {
            membership: { poolId, apiKeyId: keyId, created: true, createdAtMs: 3000 },
            enforcementStatus: 'pending',
          };
        }
        if (resource === 'cpamp/governance/global') {
          return { globalConfig, enforcementStatus: 'pending' };
        }
        return { pool, enforcementStatus: 'pending' };
      },
    });
    const api = createGovernanceApi(client, credential);
    await api.updateGlobalConfig({ expectedRevision: 5, globalTraffic: { globalRpm: 100 } });
    expect(put).toHaveBeenCalledWith(
      'cpamp/governance/global',
      { expectedRevision: 5, globalTraffic: { globalRpm: 100 } },
      credential
    );
    await api.createPool({ name: 'Pool', rules: [] });
    expect(post).toHaveBeenCalledWith(
      'cpamp/governance/pools',
      { name: 'Pool', rules: [] },
      credential
    );
    await api.updatePool(poolId, { expectedRevision: 1, name: 'Pool', rules: [] });
    expect(put).toHaveBeenCalledWith(
      `cpamp/governance/pools/${poolId}`,
      { expectedRevision: 1, name: 'Pool', rules: [] },
      credential
    );
    await api.setPoolState(poolId, { expectedRevision: 1, state: 'disabled' });
    expect(post).toHaveBeenLastCalledWith(
      `cpamp/governance/pools/${poolId}/state`,
      { expectedRevision: 1, state: 'disabled' },
      credential
    );
    await api.addPoolMember(poolId, keyId);
    expect(put).toHaveBeenLastCalledWith(
      `cpamp/governance/pools/${poolId}/members/${keyId}`,
      {},
      credential
    );
    await api.removePoolMember(poolId, keyId);
    expect(del).toHaveBeenLastCalledWith(`cpamp/governance/pools/${poolId}/members/${keyId}`, {
      credential,
    });
    const epoch = await api.bumpRestoreEpoch(2);
    expect(epoch.restoreEpoch).toBe(2);
    expect(post).toHaveBeenLastCalledWith(
      'cpamp/governance/restore-epoch',
      { minRestoreEpoch: 2 },
      credential
    );
    await api.bumpRestoreEpoch();
    expect(post).toHaveBeenLastCalledWith('cpamp/governance/restore-epoch', {}, credential);
  });

  it('fails closed for an invalid identifier or revision before any transport call', async () => {
    const { client, get, post, put, delete: del } = mockClient();
    const api = createGovernanceApi(client, credential);
    await expect(api.getPolicy('../status')).rejects.toMatchObject({ kind: 'routing_unavailable' });
    await expect(api.pauseKey('bad/id')).rejects.toMatchObject({ kind: 'routing_unavailable' });
    await expect(api.deletePolicy(policyId, 0)).rejects.toMatchObject({
      kind: 'routing_unavailable',
    });
    await expect(api.bumpRestoreEpoch(1)).rejects.toMatchObject({ kind: 'routing_unavailable' });
    await expect(api.unbindKeyPolicy(keyId, { expectedPolicyId: 'not-hex' })).rejects.toMatchObject(
      { kind: 'routing_unavailable' }
    );
    expect(get).not.toHaveBeenCalled();
    expect(post).not.toHaveBeenCalled();
    expect(put).not.toHaveBeenCalled();
    expect(del).not.toHaveBeenCalled();
  });

  it('rejects a malformed 2xx body instead of casting it through', async () => {
    const { client } = mockClient({
      get: () => ({ nope: true }),
      post: () => ({ nope: true }),
      put: () => ({ nope: true }),
    });
    const api = createGovernanceApi(client, credential);
    await expect(api.listPolicies()).rejects.toMatchObject({ status: 502 });
    await expect(api.getPolicy(policyId)).rejects.toMatchObject({ status: 502 });
    await expect(api.createPolicy({ name: 'x', rules: [] })).rejects.toMatchObject({ status: 502 });
    await expect(api.updatePolicy(policyId, { expectedRevision: 1, name: 'x' })).rejects.toMatchObject({
      status: 502,
    });
    await expect(api.setPolicyState(policyId, { expectedRevision: 1, state: 'active' })).rejects.toMatchObject({
      status: 502,
    });
    await expect(api.listPools()).rejects.toMatchObject({ status: 502 });
    await expect(api.createPool({ name: 'p', rules: [] })).rejects.toMatchObject({ status: 502 });
    await expect(api.updatePool(poolId, { name: 'p', rules: [] })).rejects.toMatchObject({ status: 502 });
    await expect(api.setPoolState(poolId, { state: 'active' })).rejects.toMatchObject({ status: 502 });
    await expect(api.addPoolMember(poolId, keyId)).rejects.toMatchObject({ status: 502 });
    await expect(api.getGlobalConfig()).rejects.toMatchObject({ status: 502 });
    await expect(api.updateGlobalConfig({ expectedRevision: 1 })).rejects.toMatchObject({ status: 502 });
    await expect(api.bindKeyPolicy(keyId, { policyId })).rejects.toMatchObject({ status: 502 });
  });

  it('unwraps every Go server envelope and rejects an unwrapped bare payload', async () => {
    // Bare objects are not the wire shape the Go server emits: each wrapper key
    // is required, so a raw policy/pool/global is refused as a 502.
    const bare = mockClient({
      get: (resource: string) => {
        if (resource === 'cpamp/governance/policies') return [policy];
        if (resource === 'cpamp/governance/pools') return [pool];
        if (resource === 'cpamp/governance/global') return globalConfig;
        return {};
      },
      post: () => policy,
      put: () => pool,
    });
    const bareApi = createGovernanceApi(bare.client, credential);
    await expect(bareApi.listPolicies()).rejects.toMatchObject({ status: 502 });
    await expect(bareApi.listPools()).rejects.toMatchObject({ status: 502 });
    await expect(bareApi.createPolicy({ name: 'x' })).rejects.toMatchObject({ status: 502 });
    await expect(bareApi.updatePool(poolId, { name: 'p', rules: [] })).rejects.toMatchObject({
      status: 502,
    });
    await expect(bareApi.updateGlobalConfig({ expectedRevision: 1 })).rejects.toMatchObject({
      status: 502,
    });

    const wrapped = mockClient({
      get: (resource: string) => {
        if (resource === 'cpamp/governance/policies') return { policies: [policy] };
        if (resource === 'cpamp/governance/pools') return { pools: [pool] };
        if (resource === 'cpamp/governance/global') return globalConfig;
        return {};
      },
      post: (resource: string) =>
        resource === 'cpamp/governance/pools'
          ? { pool, enforcementStatus: 'pending' }
          : { policy, enforcementStatus: 'pending' },
      put: (resource: string) => {
        if (resource === 'cpamp/governance/global') {
          return { globalConfig, enforcementStatus: 'pending' };
        }
        if (resource === 'cpamp/governance/pools') return { pool, enforcementStatus: 'pending' };
        if (resource.includes('/members/')) {
          return {
            membership: { poolId, apiKeyId: keyId, created: true, createdAtMs: 3000 },
            enforcementStatus: 'pending',
          };
        }
        return {
          binding: { apiKeyId: keyId, policyId, revision: 1, enabled: true },
          enforcementStatus: 'pending',
        };
      },
    });
    const api = createGovernanceApi(wrapped.client, credential);
    expect((await api.listPolicies())[0].id).toBe(policyId);
    expect((await api.listPools())[0].id).toBe(poolId);
    expect((await api.createPolicy({ name: 'x' })).id).toBe(policyId);
    expect((await api.updateGlobalConfig({ expectedRevision: 1 })).revision).toBe(5);
    expect((await api.createPool({ name: 'p', rules: [] })).id).toBe(poolId);
    expect((await api.addPoolMember(poolId, keyId)).created).toBe(true);
    expect((await api.bindKeyPolicy(keyId, { policyId })).policyId).toBe(policyId);
  });

  it('fails closed when the client has no delete method', async () => {
    const { client } = mockClient();
    const withoutDelete: PublicApiClient = {
      get: client.get,
      post: client.post,
      put: client.put,
    };
    const api = createGovernanceApi(withoutDelete, credential);
    await expect(api.deletePolicy(policyId)).rejects.toMatchObject({ kind: 'routing_unavailable' });
  });
});

describe('clonePolicyDraft', () => {
  it('strips every server-issued policy and rule identity', () => {
    const draft = clonePolicyDraft(policy, ' (copy)');
    expect(draft.name).toBe('Team production (copy)');
    const serialized = JSON.stringify(draft);
    expect(serialized).not.toContain(policyId);
    expect(serialized).not.toContain('r1'.repeat(16));
    expect(serialized).not.toContain('r2'.repeat(16));
    expect(serialized).not.toContain('r3'.repeat(16));
    expect(serialized).not.toContain('r4'.repeat(16));
    expect(serialized).not.toContain('r5'.repeat(16));
    expect(serialized).not.toContain('r6'.repeat(16));
    expect(serialized).not.toContain('r7'.repeat(16));
    expect(serialized).not.toContain('r8'.repeat(16));
    expect(serialized).not.toContain('r9'.repeat(16));
    expect(serialized).not.toContain('"id"');
    expect(serialized).not.toContain('"ruleId"');
    expect(serialized).not.toContain('rpmRuleId');
    expect(serialized).not.toContain('rpsRuleId');
    expect(serialized).not.toContain('concurrencyRuleId');
    expect(serialized).not.toContain('wsConnectionsRuleId');
    expect(serialized).not.toContain('bodySizeRuleId');
    // The measurable shape survives the clone.
    expect(draft.traffic).toMatchObject({
      rpm: 60,
      burst: 10,
      maxConcurrent: 4,
      maxRequestBodyBytes: 65536,
      queueMaxDepth: 32,
      queueTimeoutMs: 2500,
      modelLimits: [{ model: 'gpt-5', rpm: 20, maxConcurrent: 2 }],
    });
    expect(draft.modelAccess).toEqual({
      mode: 'allowlist',
      models: ['gpt-5', 'claude-4'],
      denyReservedPrefixes: true,
    });
    expect(draft.ipAccess).toEqual({ mode: 'allowlist', cidrs: ['10.0.0.0/8'] });
    expect(draft.endpointAccess).toEqual({
      mode: 'denylist',
      protocols: ['ws'],
      endpoints: ['/v1/realtime'],
      denyUngovernedSpecialPaths: true,
    });
    expect(draft.scheduleAccess).toEqual({
      mode: 'allowlist',
      timezone: 'UTC',
      windows: [
        { days: [1, 2, 3, 4, 5], startMinute: 540, endMinute: 1080 },
        { days: [5], startMinute: 1320, endMinute: 360 },
      ],
    });
    expect(draft.rules?.[0]).toMatchObject({
      metric: 'request',
      enforcement: 'soft',
      limitValue: 100,
      modelSelector: 'gpt-5',
    });
  });

  it('caps the cloned name at 128 characters', () => {
    const long: PolicyView = { ...policy, name: 'x'.repeat(128) };
    expect(clonePolicyDraft(long, ' (copy)').name).toHaveLength(128);
  });
});

describe('deriveGovernanceCapability', () => {
  const baseStatus = {
    supported: true,
    enforcementEnabled: true,
    mode: 'new_managed',
    reason: '',
    revision: 1,
    restoreEpoch: 1,
    evaluatedAtMs: 1000,
  };

  it('derives every capability state from the status payload', () => {
    expect(deriveGovernanceCapability(null)).toEqual({ kind: 'loading' });
    expect(deriveGovernanceCapability(baseStatus).kind).toBe('embedded_enabled');
    expect(
      deriveGovernanceCapability({
        ...baseStatus,
        enforcementEnabled: false,
        reason: 'governance_enforcement_disabled',
      }).kind
    ).toBe('embedded_disabled');
    expect(
      deriveGovernanceCapability({
        ...baseStatus,
        supported: false,
        enforcementEnabled: false,
        reason: 'governance_unsupported_in_external_mode',
      }).kind
    ).toBe('external_unsupported');
    expect(
      deriveGovernanceCapability({
        ...baseStatus,
        supported: false,
        enforcementEnabled: false,
        reason: 'installation_incomplete',
      }).kind
    ).toBe('incomplete');
  });

  it('treats a 501 governance_unsupported_in_external_mode error as external unsupported', () => {
    const error = new PublicApiError(
      'http',
      501,
      undefined,
      'governance_unsupported_in_external_mode'
    );
    expect(deriveGovernanceCapability(null, error).kind).toBe('external_unsupported');
  });

  it('passes any other error through unchanged', () => {
    const error = new PublicApiError('network');
    expect(deriveGovernanceCapability(null, error)).toEqual({ kind: 'error', error });
  });
});

describe('formatGovernanceError', () => {
  const cases: string[] = [
    'governance_revision_conflict',
    'governance_policy_in_use',
    'governance_pool_in_use',
    'governance_pool_limit_exceeded',
    'governance_unsupported_in_external_mode',
    'governance_enforcement_disabled',
    'governance_not_found',
    'governance_rule_id_retired',
    'governance_superseded_key',
    'governance_key_retired',
  ];

  it.each(cases)('maps %s to a localized message in every locale', (code) => {
    const error = new PublicApiError('http', 409, undefined, code);
    for (const lang of ['en', 'zh-CN', 'zh-TW', 'ru']) {
      const message = formatGovernanceError(error, lang);
      expect(message).toBeTruthy();
      expect(message).not.toContain(code);
      expect(message).not.toContain('error');
    }
  });

  it('includes the bounded detail for an invalid request', () => {
    const error = new PublicApiError(
      'http',
      400,
      undefined,
      'governance_invalid_request',
      undefined,
      'name is required'
    );
    expect(formatGovernanceError(error, 'en')).toContain('name is required');
    expect(formatGovernanceError(error, 'zh-CN')).toContain('name is required');
  });

  it('falls back to a localized generic message for authentication and unknown errors', () => {
    expect(formatGovernanceError(new PublicApiError('authentication', 401), 'en')).toBe(
      'Your session expired. Sign in again to continue.'
    );
    expect(formatGovernanceError(new Error('boom'), 'ru')).toBe(
      'Не удалось выполнить запрос. Повторите попытку.'
    );
  });
});

describe('response type shapes', () => {
  it('accepts the wire shapes from the contract without extra keys', () => {
    const effective: EffectivePolicyView = {
      apiKeyId: keyId,
      lifecycle: 'paused',
      paused: true,
      governanceRevision: 3,
      restoreEpoch: 1,
      evaluatedAtMs: 1000,
      enforcementStatus: 'disabled',
      quotaRules: [],
      recentDecisions: [],
    };
    expect(globalConfig.revision).toBe(5);
    expect(pool.memberIds).toEqual([keyId]);
    expect(effective.paused).toBe(true);
  });

  it('round-trips queue, scheduleAccess, and anomalyIpBan fields and rejects malformed shapes', async () => {
    const { client } = mockClient({
      get: (resource: string) => {
        if (resource === `cpamp/governance/policies/${policyId}`) return policy;
        if (resource === 'cpamp/governance/global') return globalConfig;
        if (resource === `api-keys/${keyId}/effective-policy`) {
          return {
            apiKeyId: keyId,
            lifecycle: 'active',
            paused: false,
            governanceRevision: 5,
            restoreEpoch: 1,
            evaluatedAtMs: 1000,
            enforcementStatus: 'pending',
            traffic: { maxConcurrent: 4, queueMaxDepth: 16, queueTimeoutMs: 1500 },
            scheduleAccess: {
              ruleId: 's1'.repeat(16),
              mode: 'denylist',
              timezone: 'America/New_York',
              windows: [{ days: [6, 0], startMinute: 1320, endMinute: 360 }],
            },
            quotaRules: [],
            recentDecisions: [],
          };
        }
        throw new Error(`unexpected ${resource}`);
      },
    });
    const api = createGovernanceApi(client, credential);
    const fetchedPolicy = await api.getPolicy(policyId);
    expect(fetchedPolicy.traffic?.queueMaxDepth).toBe(32);
    expect(fetchedPolicy.traffic?.queueTimeoutMs).toBe(2500);
    expect(fetchedPolicy.scheduleAccess?.ruleId).toBe('r9'.repeat(16));
    expect(fetchedPolicy.scheduleAccess?.windows).toHaveLength(2);

    const fetchedGlobal = await api.getGlobalConfig();
    expect(fetchedGlobal.globalTraffic?.queueMaxDepth).toBe(128);
    expect(fetchedGlobal.globalTraffic?.queueTimeoutMs).toBe(5000);
    expect(fetchedGlobal.globalAccess?.scheduleAccess?.timezone).toBe('Asia/Shanghai');
    expect(fetchedGlobal.globalAccess?.anomalyIpBan?.failureThreshold).toBe(10);
    expect(fetchedGlobal.globalAccess?.anomalyIpBan?.exemptCidrs).toEqual(['10.0.0.0/8']);

    const effective = await api.getKeyEffectivePolicy(keyId);
    expect(effective.traffic?.queueMaxDepth).toBe(16);
    expect(effective.scheduleAccess?.windows[0].days).toEqual([0, 6]);

    // Malformed schedule window (startMinute === endMinute) fails closed with 502.
    const malformed = mockClient({
      get: () => ({
        ...policy,
        scheduleAccess: {
          mode: 'allowlist',
          timezone: 'UTC',
          windows: [{ days: [1], startMinute: 600, endMinute: 600 }],
        },
      }),
    });
    await expect(createGovernanceApi(malformed.client, credential).getPolicy(policyId)).rejects.toMatchObject({
      kind: 'http',
      status: 502,
    });

    // Malformed anomalyIpBan fails closed with 502.
    const badGlobal = mockClient({
      get: () => ({
        revision: 1,
        updatedAtMs: 1000,
        globalAccess: {
          anomalyIpBan: { enabled: 'yes' },
        },
      }),
    });
    await expect(createGovernanceApi(badGlobal.client, credential).getGlobalConfig()).rejects.toMatchObject({
      kind: 'http',
      status: 502,
    });

    // Empty schedule days/windows/timezone and non-integer anomalyIpBan values fail closed with 502.
    for (const badSchedule of [
      { mode: 'allowlist', timezone: '', windows: [{ days: [1], startMinute: 0, endMinute: 60 }] },
      { mode: 'allowlist', timezone: 'UTC', windows: [] },
      { mode: 'allowlist', timezone: 'UTC', windows: [{ days: [], startMinute: 0, endMinute: 60 }] },
    ]) {
      const badSchedClient = mockClient({
        get: () => ({ ...policy, scheduleAccess: badSchedule }),
      });
      await expect(
        createGovernanceApi(badSchedClient.client, credential).getPolicy(policyId)
      ).rejects.toMatchObject({ kind: 'http', status: 502 });
    }
    for (const badBan of [
      { enabled: true, failureThreshold: 1.5, windowSeconds: 60, banDurationSeconds: 120 },
      { enabled: true, failureThreshold: 0, windowSeconds: 60, banDurationSeconds: 120 },
      { enabled: true, failureThreshold: 5, windowSeconds: 60, banDurationSeconds: 120, maxTrackedIps: 10 },
    ]) {
      const badBanClient = mockClient({
        get: () => ({ revision: 1, updatedAtMs: 1000, globalAccess: { anomalyIpBan: badBan } }),
      });
      await expect(
        createGovernanceApi(badBanClient.client, credential).getGlobalConfig()
      ).rejects.toMatchObject({ kind: 'http', status: 502 });
    }
  });
});

describe('governanceWorkspace i18n', () => {
  it('keeps every locale populated with the same keys and no raw-key fallback', () => {
    const langs = ['en', 'zh-CN', 'zh-TW', 'ru'];
    const samples: Array<Parameters<typeof governanceText>[1]> = [
      'title',
      'statusExternalUnsupportedHelp',
      'uxKeyEffectiveUnboundDetail',
      'enforcementHardDurabilityRuntimeLocalRestartCaveat',
      'uxRestoreEpochContractNote',
      'errorRevisionConflict',
      'errorPoolLimitExceeded',
      'policyDeleteGuardBound',
      'trafficQueueMaxDepth',
      'uxQueueTimeoutSecLabel',
      'scheduleAccessCrossMidnightBadge',
      'uxGlobalSectionAnomalyTitle',
      'anomalyIpBanTrustedProxyNote',
      'uxPolicyInUseHistorical',
      'uxGlobalReadOnlyStatus',
      'uxGlobalEpochUnknown',
      'uxRuleUnitRequest',
      'uxRuleUnitToken',
      'uxUnsavedGlobalTitle',
      'uxDisablePoolTitle',
      'uxQuotaProgressLabel',
    ];
    for (const lang of langs) {
      for (const key of samples) {
        const text = governanceText(lang, key);
        expect(typeof text).toBe('string');
        expect(text.length).toBeGreaterThan(0);
        expect(text).not.toBe(key);
      }
    }
    // Locales actually differ rather than all falling back to English.
    expect(governanceText('zh-CN', 'title')).toBe('访问策略');
    expect(governanceText('zh-TW', 'title')).toBe('存取策略');
    expect(governanceText('ru', 'title')).toBe('Политики доступа');
    expect(governanceText('en', 'title')).toBe('Policies');
    // The unbound global notice is exact copy in every locale.
    expect(governanceText('zh-CN', 'uxKeyEffectiveUnboundDetail')).toBe(
      '未绑定策略，目前仅适用全局限制。'
    );
    expect(governanceText('zh-TW', 'uxKeyEffectiveUnboundDetail')).toBe(
      '尚未綁定策略，目前僅適用全域限制。'
    );
    expect(governanceText('ru', 'uxKeyEffectiveUnboundDetail')).toBe(
      'Политика не привязана — действуют только глобальные лимиты.'
    );
  });

  it('resolves BCP-47 locale tags to the matching dictionary', () => {
    for (const tag of ['zh-TW', 'zh-tw', 'zh-Hant', 'zh-Hant-TW', 'zh-HK', 'zh-MO']) {
      expect(governanceText(tag, 'title')).toBe('存取策略');
    }
    for (const tag of ['zh-CN', 'zh-Hans', 'zh']) {
      expect(governanceText(tag, 'title')).toBe('访问策略');
    }
    for (const tag of ['ru', 'ru-RU']) {
      expect(governanceText(tag, 'title')).toBe('Политики доступа');
    }
    for (const tag of ['fr', '']) {
      expect(governanceText(tag, 'title')).toBe('Policies');
    }
  });

  it('interpolates params without leaving placeholders behind', () => {
    expect(governanceText('en', 'policyDeleteGuardBound', { count: 3 })).toContain('3');
    expect(governanceText('zh-CN', 'ruleLabel', { index: 2 })).toBe('规则 2');
    expect(governanceText('en', 'errorInvalidRequest', { detail: 'bad name' })).toContain(
      'bad name'
    );
  });

  it('maps every status code through its localized label key', () => {
    for (const state of [
      'current',
      'warming',
      'lagging',
      'disconnected',
      'gap',
      'unknown',
      'zzz',
    ]) {
      expect(governanceText('en', governanceWatermarkKey(state))).not.toBe(
        governanceWatermarkKey(state)
      );
      expect(governanceText('en', governanceWatermarkHelpKey(state))).not.toBe(
        governanceWatermarkHelpKey(state)
      );
    }
    for (const status of ['complete', 'incomplete', 'unknown', 'unavailable']) {
      expect(governanceText('en', governanceCoverageKey(status))).not.toBe(
        governanceCoverageKey(status)
      );
      expect(governanceText('en', governanceCoverageHelpKey(status))).not.toBe(
        governanceCoverageHelpKey(status)
      );
    }
    for (const value of ['observed', 'soft', 'hard', 'zzz']) {
      expect(governanceText('en', governanceEnforcementKey(value))).not.toBe(
        governanceEnforcementKey(value)
      );
    }
    for (const value of ['active', 'paused', 'expired', 'revoked']) {
      expect(governanceText('en', governanceLifecycleKey(value))).not.toBe(
        governanceLifecycleKey(value)
      );
      expect(governanceText('en', governanceLifecycleKey(value))).not.toContain('keyLifecycle');
    }
    for (const value of ['request', 'token', 'cost']) {
      expect(governanceText('en', governanceMetricKey(value))).not.toBe(governanceMetricKey(value));
    }
    for (const value of ['rolling', 'fixed', 'lifetime', 'first_use']) {
      expect(governanceText('en', governanceWindowKey(value))).not.toBe(governanceWindowKey(value));
    }
    for (const value of ['notify', 'reject']) {
      expect(governanceText('en', governanceActionKey(value))).not.toBe(governanceActionKey(value));
    }
    for (const value of ['none', 'runtime_local', 'crash_durable']) {
      expect(governanceText('en', governanceDurabilityKey(value))).not.toBe(
        governanceDurabilityKey(value)
      );
    }
    for (const value of ['new_managed', 'connect_external', 'adopted', 'upgrade']) {
      expect(governanceText('en', governanceModeKey(value))).not.toBe(governanceModeKey(value));
    }
    for (let day = 0; day <= 6; day += 1) {
      expect(governanceText('en', governanceWeekdayKey(day))).not.toBe(governanceWeekdayKey(day));
      expect(governanceText('zh-CN', governanceWeekdayKey(day))).not.toBe(
        governanceWeekdayKey(day)
      );
      expect(governanceText('zh-TW', governanceWeekdayKey(day))).not.toBe(
        governanceWeekdayKey(day)
      );
      expect(governanceText('ru', governanceWeekdayKey(day))).not.toBe(governanceWeekdayKey(day));
    }
  });

  it('keeps the runtime-local restart caveat explicit in English and Chinese', () => {
    expect(governanceText('en', 'enforcementHardDurabilityRuntimeLocalRestartCaveat')).toContain(
      'restart'
    );
    expect(governanceText('zh-CN', 'enforcementHardDurabilityRuntimeLocalRestartCaveat')).toContain(
      '重启'
    );
  });
});
