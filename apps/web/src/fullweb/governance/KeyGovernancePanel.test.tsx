import { act, create, type ReactTestRenderer } from 'react-test-renderer';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { useNotificationStore } from '@/stores';
import type { Key } from '../freshKeyMetadata';
import type { EffectivePolicyView, GovernanceApi, GovernanceCapabilityState, KeyBindingView, PolicyView } from '../governanceApi';
import { KeyGovernancePanel } from './KeyGovernancePanel';

const KEY_A_ID = 'a'.repeat(32);
const KEY_B_ID = 'b'.repeat(32);
const POLICY_ID = 'c'.repeat(32);

const keyA: Key = {
  id: KEY_A_ID,
  requestId: '1'.repeat(32),
  maskedPreview: 'cpamp_sk_…aaaa',
  createdAtMs: 1_000,
  managerState: 'persisted',
  runtimeState: 'effective_observed',
  name: 'Key Alpha',
  nameRevision: 1,
  origin: 'workspace',
};

const keyB: Key = {
  ...keyA,
  id: KEY_B_ID,
  maskedPreview: 'cpamp_sk_…bbbb',
  name: 'Key Beta',
};

const samplePolicy: PolicyView = {
  id: POLICY_ID,
  name: 'Standard Plan',
  revision: 1,
  state: 'active',
  enforcement: 'soft',
  action: 'reject',
  rules: [],
  boundKeyCount: 1,
  createdAtMs: 1_000,
  updatedAtMs: 2_000,
};

const effA: EffectivePolicyView = {
  apiKeyId: KEY_A_ID,
  keyName: 'Key Alpha',
  lifecycle: 'active',
  paused: false,
  governanceRevision: 1,
  restoreEpoch: 1,
  evaluatedAtMs: 5_000,
  enforcementStatus: 'unset',
  binding: {
    apiKeyId: KEY_A_ID,
    policyId: POLICY_ID,
    revision: 1,
    enabled: true,
    createdAtMs: 1_000,
    updatedAtMs: 2_000,
  },
  policy: {
    id: POLICY_ID,
    name: 'Standard Plan',
    revision: 1,
    state: 'active',
    enforcement: 'soft',
    action: 'reject',
  },
  quotaRules: [
    {
      ruleId: 'd'.repeat(32),
      metric: 'request',
      enforcement: 'soft',
      action: 'reject',
      durability: 'none',
      limitValue: 1000,
      window: { kind: 'fixed', durationMs: 86_400_000 },
      used: 420,
      remaining: 580,
      coverageStatus: 'complete',
      thresholdReached: false,
    },
  ],
  recentDecisions: [],
};

const capability: GovernanceCapabilityState = {
  kind: 'embedded_enabled',
  status: {
    supported: true,
    enforcementEnabled: true,
    mode: 'new_managed',
    reason: '',
    revision: 1,
    restoreEpoch: 1,
    evaluatedAtMs: 5_000,
    usageWatermark: { state: 'current', evaluatedAtMs: 5_000 },
  },
};

async function flush(times = 6) {
  for (let i = 0; i < times; i += 1) {
    await act(async () => {
      await Promise.resolve();
    });
  }
}

function makeMockApi(): GovernanceApi {
  return {
    credential: { kind: 'admin', value: 'admin' },
    getStatus: vi.fn(),
    listPolicies: vi.fn(async () => [samplePolicy]),
    getPolicy: vi.fn(),
    listPolicyBindings: vi.fn(),
    createPolicy: vi.fn(),
    updatePolicy: vi.fn(),
    setPolicyState: vi.fn(),
    deletePolicy: vi.fn(),
    pauseKey: vi.fn(async () => ({})),
    resumeKey: vi.fn(async () => ({})),
    setKeyExpiry: vi.fn(async () => ({})),
    bindKeyPolicy: vi.fn(async () => ({
      apiKeyId: KEY_A_ID,
      policyId: POLICY_ID,
      revision: 2,
      enabled: true,
      createdAtMs: 1_000,
      updatedAtMs: 3_000,
    })),
    unbindKeyPolicy: vi.fn(async () => undefined),
    getKeyEffectivePolicy: vi.fn(async (id: string) =>
      id === KEY_A_ID ? effA : { ...effA, apiKeyId: id, keyName: 'Key Beta', policy: undefined, binding: undefined }
    ),
    getGlobalConfig: vi.fn(),
    updateGlobalConfig: vi.fn(),
    listPools: vi.fn(),
    getPool: vi.fn(),
    createPool: vi.fn(),
    updatePool: vi.fn(),
    setPoolState: vi.fn(),
    deletePool: vi.fn(),
    addPoolMember: vi.fn(),
    removePoolMember: vi.fn(),
    bumpRestoreEpoch: vi.fn(),
  };
}

describe('KeyGovernancePanel', () => {
  let renderer: ReactTestRenderer | null = null;

  beforeEach(() => {
    useNotificationStore.setState({
      notifications: [],
      confirmation: { isOpen: false, isLoading: false, step: 1, options: null },
    });
  });

  afterEach(async () => {
    if (renderer) {
      await act(async () => {
        renderer?.unmount();
      });
      renderer = null;
    }
  });

  it('opens in-place bind subview, preserves it on same-key refresh, and clears state on key switch', async () => {
    let resolveKeyB!: (v: EffectivePolicyView) => void;
    const api = makeMockApi();
    api.getKeyEffectivePolicy = vi.fn(async (id: string) => {
      if (id === KEY_A_ID) return effA;
      return new Promise<EffectivePolicyView>((r) => {
        resolveKeyB = r;
      });
    });

    await act(async () => {
      renderer = create(
        <KeyGovernancePanel
          api={api}
          keyRecord={keyA}
          lang="zh-CN"
          capability={capability}
          active
          refreshToken={0}
        />
      );
    });
    await flush(6);

    expect(renderer!.root.findAllByProps({ 'data-testid': 'key-governance-panel' })).toHaveLength(1);
    expect(JSON.stringify(renderer!.toJSON())).toContain('Standard Plan');

    // Open bind subview
    await act(async () => {
      renderer!.root.findByProps({ 'data-testid': 'key-gov-bind-btn' }).props.onClick();
    });
    await flush(4);
    expect(renderer!.root.findAllByProps({ 'data-testid': 'key-gov-bind-subview' })).toHaveLength(1);

    // Same-key refresh preserves open bind subview
    await act(async () => {
      renderer!.update(
        <KeyGovernancePanel
          api={api}
          keyRecord={keyA}
          lang="zh-CN"
          capability={capability}
          active
          refreshToken={1}
        />
      );
    });
    await flush(4);
    expect(renderer!.root.findAllByProps({ 'data-testid': 'key-gov-bind-subview' })).toHaveLength(1);

    // Switch to Key B -> exits subview, hides Key A's policy immediately while Key B loads
    await act(async () => {
      renderer!.update(
        <KeyGovernancePanel
          api={api}
          keyRecord={keyB}
          lang="zh-CN"
          capability={capability}
          active
          refreshToken={1}
        />
      );
    });
    await flush(2);
    expect(renderer!.root.findAllByProps({ 'data-testid': 'key-gov-bind-subview' })).toHaveLength(0);
    expect(renderer!.root.findAllByProps({ 'data-testid': 'key-governance-loading' })).toHaveLength(1);
    expect(JSON.stringify(renderer!.toJSON())).not.toContain('Standard Plan');

    // Settle Key B
    resolveKeyB({
      ...effA,
      apiKeyId: KEY_B_ID,
      keyName: 'Key Beta',
      policy: undefined,
      binding: undefined,
      quotaRules: [],
    });
    await flush(4);
    expect(renderer!.root.findAllByProps({ 'data-testid': 'key-governance-loading' })).toHaveLength(0);
  });

  it('sends expectedBindingRevision=0 on first bind and discards late Key A mutation completions after switching to Key B', async () => {
    let resolveBindA!: (v: KeyBindingView) => void;
    let resolveEffB!: (v: EffectivePolicyView) => void;
    const api = makeMockApi();
    api.getKeyEffectivePolicy = vi.fn(async (id: string): Promise<EffectivePolicyView> => {
      if (id === KEY_A_ID) {
        return {
          ...effA,
          binding: undefined,
          policy: undefined,
          quotaRules: [
            {
              ...effA.quotaRules[0],
              used: undefined,
              remaining: undefined,
              coverageStatus: 'incomplete' as const,
            },
          ],
        };
      }
      return new Promise<EffectivePolicyView>((r) => {
        resolveEffB = r;
      });
    });
    api.bindKeyPolicy = vi.fn(
      () =>
        new Promise<KeyBindingView>((r) => {
          resolveBindA = r;
        })
    );

    await act(async () => {
      renderer = create(
        <KeyGovernancePanel
          api={api}
          keyRecord={keyA}
          lang="en"
          capability={capability}
          active
        />
      );
    });
    await flush(6);

    // Omitted used renders explicit unavailable state, never fake 0/1000
    expect(JSON.stringify(renderer!.toJSON())).toContain('Usage data unavailable');

    // Open chooser and apply first bind on Key A
    await act(async () => {
      renderer!.root.findByProps({ 'data-testid': 'key-gov-bind-btn' }).props.onClick();
    });
    await flush(4);
    await act(async () => {
      renderer!.root.findByProps({ 'data-testid': `bind-policy-option-${POLICY_ID}` }).props.onClick();
    });
    await act(async () => {
      renderer!.root.findByProps({ 'data-testid': 'key-gov-bind-confirm-btn' }).props.onClick();
    });
    expect(api.bindKeyPolicy).toHaveBeenCalledWith(KEY_A_ID, {
      policyId: POLICY_ID,
      enabled: true,
      expectedBindingRevision: 0,
    });

    // Switch to Key B while Key A's bind is still in flight
    await act(async () => {
      renderer!.update(
        <KeyGovernancePanel
          api={api}
          keyRecord={keyB}
          lang="en"
          capability={capability}
          active
        />
      );
    });
    await flush(2);

    // Late Key A bind resolves -> must NOT cancel Key B's load!
    resolveBindA({ apiKeyId: KEY_A_ID, policyId: POLICY_ID, revision: 1, enabled: true, createdAtMs: 1, updatedAtMs: 2 });
    await flush(2);

    resolveEffB({
      ...effA,
      apiKeyId: KEY_B_ID,
      keyName: 'Key Beta',
      policy: { ...effA.policy!, name: 'Beta Policy' },
    });
    await flush(4);
    expect(JSON.stringify(renderer!.toJSON())).toContain('Beta Policy');
  });

  it('hides write controls when embedded enforcement is disabled', async () => {
    const api = makeMockApi();
    let renderer: ReactTestRenderer;
    await act(async () => {
      renderer = create(
        <KeyGovernancePanel
          api={api}
          keyRecord={keyA}
          lang="en"
          capability={{
            kind: 'embedded_disabled',
            status: {
              supported: true,
              enforcementEnabled: false,
              mode: 'new_managed',
              reason: '',
              revision: 1,
              restoreEpoch: 1,
              evaluatedAtMs: Date.now(),
            },
          }}
          active
        />
      );
    });
    await flush(6);
    expect(renderer!.root.findAllByProps({ 'data-testid': 'key-gov-readonly-notice' })).toHaveLength(1);
    expect(renderer!.root.findAllByProps({ 'data-testid': 'key-gov-bind-btn' })).toHaveLength(0);
    expect(renderer!.root.findAllByProps({ 'data-testid': 'key-gov-pause-btn' })).toHaveLength(0);
    expect(renderer!.root.findAllByProps({ 'data-testid': 'key-gov-unbind-btn' })).toHaveLength(0);
  });
});
