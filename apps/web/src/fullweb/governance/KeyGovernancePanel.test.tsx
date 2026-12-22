import { act, create, type ReactTestInstance, type ReactTestRenderer } from 'react-test-renderer';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { KeyGovernancePanel } from './KeyGovernancePanel';
import {
  createGovernanceApi,
  type EffectivePolicyView,
  type GovernanceApi,
  type PolicyView,
} from '../governanceApi';
import type { GovernanceCapabilityState } from '../governanceApi';
import { PublicApiError, type FullWebCredential, type PublicApiClient } from '../publicApi';
import { governanceText as g } from '../../i18n/governanceWorkspace';
import { setFullWebLanguage } from '../../i18n/fullweb';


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
const credential: FullWebCredential = { kind: 'admin', value: 'admin-memory' };
const keyId = 'a'.repeat(32);
const policyId = 'b'.repeat(32);
const policyId2 = 'c'.repeat(32);
const poolId = 'd'.repeat(32);

const basePolicy: PolicyView = {
  id: policyId,
  name: 'Team production',
  revision: 4,
  state: 'active',
  enforcement: 'soft',
  action: 'reject',
  rules: [],
  boundKeyCount: 1,
  createdAtMs: 1000,
  updatedAtMs: 2000,
};

const secondPolicy: PolicyView = {
  ...basePolicy,
  id: policyId2,
  name: 'Backup policy',
  revision: 2,
};

function effectivePolicy(overrides: Partial<EffectivePolicyView> = {}): EffectivePolicyView {
  return {
    apiKeyId: keyId,
    keyName: 'Team key',
    lifecycle: 'active',
    paused: false,
    governanceRevision: 7,
    restoreEpoch: 2,
    evaluatedAtMs: 1_700_000_000_000,
    enforcementStatus: 'pending',
    usageWatermark: {
      state: 'current',
      evaluatedAtMs: 1_700_000_000_000,
      lastProcessedEventId: 100,
      maxEventId: 100,
      maxFreshnessLagMs: 60_000,
    },
    binding: {
      apiKeyId: keyId,
      policyId,
      revision: 3,
      enabled: true,
      createdAtMs: 1000,
      updatedAtMs: 2000,
    },
    policy: {
      id: policyId,
      name: 'Team production',
      revision: 4,
      state: 'active',
      enforcement: 'soft',
      action: 'reject',
    },
    quotaRules: [
      {
        ruleId: 'r1'.repeat(16),
        metric: 'request',
        enforcement: 'observed',
        action: 'notify',
        durability: 'none',
        limitValue: 1000,
        window: { kind: 'rolling', durationMs: 60_000 },
        used: 12,
        remaining: 988,
        coverageStatus: 'complete',
        thresholdReached: false,
        nextResetAtMs: 1_700_000_060_000,
      },
      {
        ruleId: 'r2'.repeat(16),
        metric: 'token',
        enforcement: 'soft',
        action: 'reject',
        durability: 'none',
        limitValue: 50_000,
        modelSelector: 'gpt-5',
        window: { kind: 'fixed', durationMs: 3_600_000, timezone: 'UTC' },
        used: 10_000,
        remaining: 40_000,
        coverageStatus: 'complete',
        thresholdReached: false,
        softOvershootRisk: true,
      },
      {
        ruleId: 'r3'.repeat(16),
        metric: 'cost',
        enforcement: 'hard',
        action: 'reject',
        durability: 'runtime_local',
        limitValue: 5_000_000,
        window: { kind: 'lifetime' },
        coverageStatus: 'incomplete',
        coverageReason: 'usage_lagging',
        thresholdReached: false,
      },
      {
        ruleId: 'r4'.repeat(16),
        metric: 'request',
        enforcement: 'hard',
        action: 'reject',
        durability: 'crash_durable',
        limitValue: 100,
        window: { kind: 'first_use' },
        used: 3,
        remaining: 97,
        coverageStatus: 'complete',
        thresholdReached: false,
      },
    ],
    softHolds: [
      {
        ruleId: 'r2'.repeat(16),
        metric: 'token',
        modelSelector: 'gpt-5',
        state: 'blocked',
        reason: 'threshold_reached',
        coverageStatus: 'complete',
        limit: 50_000,
        used: 50_000,
        windowStartMs: 1000,
        windowEndMs: 2000,
        resumesAtMs: 1_700_000_060_000,
        softOvershootRisk: true,
      },
    ],
    sharedPools: [
      {
        poolId,
        name: 'Shared team pool',
        revision: 2,
        state: 'active',
        quotaRules: [
          {
            ruleId: 'p1'.repeat(16),
            metric: 'request',
            enforcement: 'soft',
            action: 'reject',
            durability: 'none',
            limitValue: 500,
            window: { kind: 'rolling', durationMs: 60_000 },
            used: 10,
            remaining: 490,
            coverageStatus: 'complete',
            thresholdReached: false,
          },
        ],
        softHolds: [],
      },
    ],
    modelAccess: {
      mode: 'allowlist',
      models: ['gpt-5', 'claude-4'],
      denyReservedPrefixes: false,
      scope: 'requested_model',
    },
    ipAccess: { mode: 'allowlist', cidrs: ['10.0.0.0/8'] },
    endpointAccess: { mode: 'denylist', protocols: ['ws'], endpoints: ['/v1/realtime'] },
    traffic: { rpm: 60, burst: 10, maxConcurrent: 4 },
    recentDecisions: [
      {
        decisionId: 'dec-1',
        schemaVersion: 1,
        policyId,
        ruleId: 'r2'.repeat(16),
        policyRevision: 4,
        bindingRevision: 3,
        metric: 'token',
        outcome: 'notify_required',
        reasonCode: 'threshold_reached',
        limitValue: 50_000,
        observedValue: 50_000,
        sourceUsageEventId: 99,
        evidenceTimestampMs: 1_700_000_000_000,
        evaluatedAtMs: 1_700_000_000_000,
      },
    ],
    ...overrides,
  };
}

const embeddedEnabled: GovernanceCapabilityState = {
  kind: 'embedded_enabled',
  status: {
    supported: true,
    enforcementEnabled: true,
    mode: 'new_managed',
    reason: '',
    revision: 7,
    restoreEpoch: 2,
    evaluatedAtMs: 1_700_000_000_000,
  },
};

const embeddedDisabled: GovernanceCapabilityState = {
  kind: 'embedded_disabled',
  status: {
    supported: true,
    enforcementEnabled: false,
    mode: 'new_managed',
    reason: 'governance_enforcement_disabled',
    revision: 7,
    restoreEpoch: 2,
    evaluatedAtMs: 1_700_000_000_000,
  },
};

const externalUnsupported: GovernanceCapabilityState = {
  kind: 'external_unsupported',
  status: {
    supported: false,
    enforcementEnabled: false,
    mode: 'connect_external',
    reason: 'governance_unsupported_in_external_mode',
    revision: 0,
    restoreEpoch: 0,
    evaluatedAtMs: 1_700_000_000_000,
  },
};

type Handlers = {
  effective?: (targetKeyId: string) => EffectivePolicyView | Promise<EffectivePolicyView>;
  listPolicies?: () => PolicyView[];
  bind?: (keyId: string, request: unknown) => unknown;
  unbind?: (keyId: string, query: string) => unknown;
  pause?: (keyId: string) => unknown;
  resume?: (keyId: string) => unknown;
  expiry?: (keyId: string, body: unknown) => unknown;
};

function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  // tsconfig lib targets ES2020 (before ES2024 Promise.withResolvers).
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function makeApi(handlers: Handlers = {}) {
  const getResources: string[] = [];
  const get = vi.fn(async (resource: string) => {
    getResources.push(resource);
    const effectiveMatch = /^api-keys\/([a-zA-Z0-9_-]+)\/effective-policy$/.exec(resource);
    if (effectiveMatch) {
      const targetKeyId = effectiveMatch[1];
      return handlers.effective
        ? await handlers.effective(targetKeyId)
        : effectivePolicy({ apiKeyId: targetKeyId });
    }
    if (resource === 'cpamp/governance/policies') {
      return { policies: handlers.listPolicies ? handlers.listPolicies() : [basePolicy, secondPolicy] };
    }
    return {};
  });
  const post = vi.fn(async (resource: string) => {
    if (resource === 'api-keys/' + keyId + '/pause') {
      return handlers.pause ? handlers.pause(keyId) : { ok: true };
    }
    if (resource === 'api-keys/' + keyId + '/resume') {
      return handlers.resume ? handlers.resume(keyId) : { ok: true };
    }
    return {};
  });
  const put = vi.fn(async (resource: string, body: unknown) => {
    if (resource === 'api-keys/' + keyId + '/expiry') {
      return handlers.expiry ? handlers.expiry(keyId, body) : { ok: true };
    }
    const policyMatch = /^api-keys\/([a-zA-Z0-9_-]+)\/policy$/.exec(resource);
    if (policyMatch) {
      const targetKeyId = policyMatch[1];
      return {
        binding: handlers.bind ? await handlers.bind(targetKeyId, body) : { ok: true },
        enforcementStatus: 'pending',
      };
    }
    return {};
  });
  const del = vi.fn(async (resource: string) => {
    const policyMatch = /^api-keys\/([a-zA-Z0-9_-]+)\/policy(?:\?.*)?$/.exec(resource);
    if (policyMatch) {
      const targetKeyId = policyMatch[1];
      return handlers.unbind ? handlers.unbind(targetKeyId, resource) : {};
    }
    return {};
  });
  const client: PublicApiClient = {
    get: get as unknown as PublicApiClient['get'],
    post: post as unknown as PublicApiClient['post'],
    put: put as unknown as PublicApiClient['put'],
    delete: del as unknown as NonNullable<PublicApiClient['delete']>,
  };
  return { api: createGovernanceApi(client, credential), get, post, put, del, getResources };
}

const keyRecord = {
  id: keyId,
  name: 'Team key',
  maskedPreview: 'cpamp_sk_…cccc',
  paused: false,
};

describe('KeyGovernancePanel', () => {
  let renderer: ReactTestRenderer | null = null;

  beforeEach(() => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    setFullWebLanguage('en');
  });

  afterEach(async () => {
    if (renderer) await act(async () => renderer!.unmount());
    renderer = null;
    vi.useRealTimers();
    vi.unstubAllGlobals();
    setFullWebLanguage('en');
  });

  async function mount(
    api: GovernanceApi,
    capability: GovernanceCapabilityState,
    extra: {
      keyRecord?: typeof keyRecord;
      active?: boolean;
      refreshToken?: number;
      onKeyUpdated?: () => void;
      onNavigateToPolicies?: () => void;
    } = {}
  ) {
    await act(async () => {
      renderer = create(
        <KeyGovernancePanel
          api={api}
          keyRecord={extra.keyRecord ?? keyRecord}
          lang="en"
          capability={capability}
          active={extra.active}
          refreshToken={extra.refreshToken}
          onKeyUpdated={extra.onKeyUpdated}
          onNavigateToPolicies={extra.onNavigateToPolicies}
        />
      );
    });
    return renderer!;
  }

  function text(node: ReactTestInstance): string {
    return node.props.children
      ? node.children
          .map((child) => (typeof child === 'string' ? child : text(child)))
          .join(' ')
      : '';
  }

  function allByTestId(r: ReactTestRenderer, testId: string) {
    return r.root.findAll(
      (node) => typeof node.type === 'string' && node.props['data-testid'] === testId
    );
  }
  function buttonByTestId(r: ReactTestRenderer, testId: string) {
    return allByTestId(r, testId)[0];
  }

  it('renders external_unsupported as a banner with zero write buttons', async () => {
    const { api } = makeApi();
    const r = await mount(api, externalUnsupported);
    expect(
      r.root.findByProps({ 'data-testid': 'key-governance-panel' }).props['data-capability']
    ).toBe('external_unsupported');
    expect(r.root.findAllByProps({ 'data-testid': 'gov-external-banner' })).toHaveLength(1);
    // No lifecycle or bind write controls rendered.
    expect(r.root.findAllByProps({ 'data-testid': 'gov-pause-btn' })).toHaveLength(0);
    expect(r.root.findAllByProps({ 'data-testid': 'gov-bind-policy-btn' })).toHaveLength(0);
    expect(r.root.findAllByProps({ 'data-testid': 'gov-expiry-btn' })).toHaveLength(0);
  });

  it('renders embedded_disabled as read-only: effective policy loads but writes are disabled', async () => {
    const { api, getResources } = makeApi();
    const r = await mount(api, embeddedDisabled);
    expect(
      r.root.findByProps({ 'data-testid': 'key-governance-panel' }).props['data-capability']
    ).toBe('embedded_disabled');
    expect(getResources).toContain('api-keys/' + keyId + '/effective-policy');
    expect(r.root.findAllByProps({ 'data-testid': 'gov-disabled-banner' })).toHaveLength(1);
    expect(buttonByTestId(r, 'gov-pause-btn').props.disabled).toBe(true);
    expect(buttonByTestId(r, 'gov-expiry-btn').props.disabled).toBe(true);
    expect(buttonByTestId(r, 'gov-change-policy-btn').props.disabled).toBe(true);
    expect(buttonByTestId(r, 'gov-unbind-policy-btn').props.disabled).toBe(true);
    // Effective policy diagnostics still rendered.
    expect(r.root.findAllByProps({ 'data-testid': 'gov-effective-header' })).toHaveLength(1);
  });

  it('renders bound effective policy: header, guarantee badges, incomplete coverage and decisions', async () => {
    const { api } = makeApi();
    const r = await mount(api, embeddedEnabled);

    expect(buttonByTestId(r, 'gov-bound-policy-name').props.children).toBe('Team production');
    expect(buttonByTestId(r, 'gov-effective-revision').props.children).toBe(7);
    expect(buttonByTestId(r, 'gov-effective-enforcement-status').props.children).toBe(
      g('en', 'effectiveEnforcementPending')
    );

    // Observed rule shows observed + none guarantee and used/limit/remaining.
    expect(JSON.stringify(r.toJSON())).toContain(g('en', 'enforcementObserved'));
    expect(buttonByTestId(r, 'gov-rule-used-0').props.children).toBe('12');
    expect(buttonByTestId(r, 'gov-rule-remaining-0').props.children).toBe('988');

    // Soft rule shows overshoot risk warning badge.
    expect(allByTestId(r, 'gov-rule-guarantee-1-overshoot')).toHaveLength(1);

    // Hard runtime-local rule shows explicit restart caveat and never shows 0/remaining when unknown.
    expect(JSON.stringify(r.toJSON())).toContain('Restart caveat');
    expect(buttonByTestId(r, 'gov-rule-used-2').props.children).toBe(g('en', 'unknown'));
    expect(buttonByTestId(r, 'gov-rule-remaining-2').props.children).toBe(g('en', 'unknown'));

    // Coverage incomplete badge with reason.
    expect(allByTestId(r, 'gov-rule-coverage-2').length).toBeGreaterThan(0);

    // Hard crash-durable rule with known remaining.
    expect(JSON.stringify(r.toJSON())).toContain('crash');
    expect(buttonByTestId(r, 'gov-rule-remaining-3').props.children).toBe('97');

    // Soft holds.
    expect(r.root.findAllByProps({ 'data-testid': 'gov-soft-holds-list' })).toHaveLength(1);
    // Shared pools.
    expect(r.root.findAllByProps({ 'data-testid': 'gov-shared-pools' })).toHaveLength(1);
    // Access summary + traffic.
    expect(r.root.findAllByProps({ 'data-testid': 'gov-model-access' })).toHaveLength(1);
    expect(r.root.findAllByProps({ 'data-testid': 'gov-traffic-summary' })).toHaveLength(1);
    // Recent decisions.
    expect(r.root.findAllByProps({ 'data-testid': 'gov-decisions-table' })).toHaveLength(1);
    expect(r.root.findAllByProps({ 'data-testid': 'gov-decision-dec-1' })).toHaveLength(1);
  });

  it('renders unbound key with the global configuration notice and Bind Policy action', async () => {
    const { api } = makeApi({
      effective: () =>
        effectivePolicy({
          binding: undefined,
          policy: undefined,
          quotaRules: [],
          softHolds: [],
          sharedPools: [],
          recentDecisions: [],
        }),
    });
    const r = await mount(api, embeddedEnabled);
    const notice = r.root.findByProps({ 'data-testid': 'gov-unbound-notice' });
    expect(text(notice)).toContain(g('en', 'effectiveNoPolicyGlobalNotice'));
    expect(allByTestId(r, 'gov-bind-policy-btn').some((n) => n.type === 'button')).toBe(true);
  });

  it('pauses and resumes with confirmation, then refreshes key details', async () => {
    const onKeyUpdated = vi.fn();
    const pause = vi.fn(async (_keyId: string) => ({ ok: true }));
    const resume = vi.fn(async (_keyId: string) => ({ ok: true }));
    let current = effectivePolicy({ lifecycle: 'active' });
    const { api } = makeApi({
      effective: () => current,
      pause,
      resume,
    });
    const r = await mount(api, embeddedEnabled, { onKeyUpdated });

    await act(async () => buttonByTestId(r, 'gov-pause-btn').props.onClick());
    expect(r.root.findAllByProps({ 'data-testid': 'gov-pause-modal' })).toHaveLength(1);
    await act(async () => buttonByTestId(r, 'gov-pause-confirm').props.onClick());
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(pause).toHaveBeenCalledWith(keyId);
    expect(onKeyUpdated).toHaveBeenCalled();
    expect(r.root.findAllByProps({ 'data-testid': 'gov-action-notice' })).toHaveLength(1);

    current = effectivePolicy({ lifecycle: 'paused', paused: true });
    await act(async () => buttonByTestId(r, 'gov-resume-btn').props.onClick());
    await act(async () => buttonByTestId(r, 'gov-resume-confirm').props.onClick());
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(resume).toHaveBeenCalledWith(keyId);
  });

  it('sets and clears key expiry through the datetime modal', async () => {
    const expiry = vi.fn(async (_keyId: string, _body: unknown) => ({ ok: true }));
    const { api } = makeApi({ expiry });
    const r = await mount(api, embeddedEnabled);

    await act(async () => buttonByTestId(r, 'gov-expiry-btn').props.onClick());
    expect(r.root.findAllByProps({ 'data-testid': 'gov-expiry-modal' })).toHaveLength(1);
    await act(async () =>
      buttonByTestId(r, 'gov-expiry-input').props.onChange({
        target: { value: '2030-01-01T00:00' },
      })
    );
    await act(async () => buttonByTestId(r, 'gov-expiry-save').props.onClick());
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(expiry).toHaveBeenCalledTimes(1);
    expect(expiry).toHaveBeenCalledWith(keyId, { expiresAtMs: new Date('2030-01-01T00:00').getTime() });
  });

  it('binds a policy with CAS preconditions and lists available policies', async () => {
    const bind = vi.fn(async (_keyId: string, _body: unknown) => ({ ok: true }));
    const { api, getResources } = makeApi({ bind });
    const r = await mount(api, embeddedEnabled);

    await act(async () => buttonByTestId(r, 'gov-change-policy-btn').props.onClick());
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(getResources).toContain('cpamp/governance/policies');
    expect(r.root.findAllByProps({ 'data-testid': 'gov-bind-modal' })).toHaveLength(1);
    await act(async () =>
      buttonByTestId(r, 'gov-bind-policy-select').props.onChange({ target: { value: policyId2 } })
    );
    await act(async () => buttonByTestId(r, 'gov-bind-submit').props.onClick());
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(bind).toHaveBeenCalledTimes(1);
    expect(bind).toHaveBeenCalledWith(keyId, {
      policyId: policyId2,
      enabled: true,
      expectedBindingRevision: 3,
      expectedPolicyId: policyId,
    });
  });

  it('handles a 409 governance_revision_conflict on bind with a refresh prompt', async () => {
    const bind = vi.fn(async (_keyId: string, _body: unknown) => {
      throw new PublicApiError('http', 409, undefined, 'governance_revision_conflict');
    });
    const { api } = makeApi({ bind });
    const r = await mount(api, embeddedEnabled);

    await act(async () => buttonByTestId(r, 'gov-change-policy-btn').props.onClick());
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    await act(async () =>
      buttonByTestId(r, 'gov-bind-policy-select').props.onChange({ target: { value: policyId2 } })
    );
    await act(async () => buttonByTestId(r, 'gov-bind-submit').props.onClick());
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(allByTestId(r, 'gov-bind-error').length).toBeGreaterThan(0);
    // Close the modal to see the conflict prompt banner and refresh action.
    await act(async () => {
      const cancel = r.root
        .findAllByType('button')
        .find((b) => text(b).includes(g('en', 'cancel')));
      cancel?.props.onClick();
    });
    expect(allByTestId(r, 'gov-conflict-prompt').length).toBeGreaterThan(0);
    expect(allByTestId(r, 'gov-action-error').length).toBeGreaterThan(0);
    expect(allByTestId(r, 'gov-bind-modal')).toHaveLength(0);
    // Refresh button is offered in the error banner.
    expect(text(allByTestId(r, 'gov-conflict-prompt')[0])).toContain(g('en', 'bindingStaleRevision'));
  });

  it('surfaces errorSupersededKey rather than revision conflict on 409 governance_key_retired', async () => {
    const bind = vi.fn(async (_keyId: string, _body: unknown) => {
      throw new PublicApiError('http', 409, undefined, 'governance_key_retired');
    });
    const { api } = makeApi({ bind });
    const r = await mount(api, embeddedEnabled);

    await act(async () => buttonByTestId(r, 'gov-change-policy-btn').props.onClick());
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    await act(async () =>
      buttonByTestId(r, 'gov-bind-policy-select').props.onChange({ target: { value: policyId2 } })
    );
    await act(async () => buttonByTestId(r, 'gov-bind-submit').props.onClick());
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(text(allByTestId(r, 'gov-bind-error')[0])).toContain(g('en', 'errorSupersededKey'));
    expect(allByTestId(r, 'gov-bind-conflict-prompt')).toHaveLength(0);
    await act(async () => {
      const cancel = r.root
        .findAllByType('button')
        .find((b) => text(b).includes(g('en', 'cancel')));
      cancel?.props.onClick();
    });
    expect(allByTestId(r, 'gov-conflict-prompt')).toHaveLength(0);
    expect(allByTestId(r, 'gov-action-error')).toHaveLength(0);
  });

  it('unbinds the bound policy with expected revision and policy id', async () => {
    const unbind = vi.fn(async (_keyId: string, _resource: string) => ({}));
    const { api } = makeApi({ unbind });
    const r = await mount(api, embeddedEnabled);

    await act(async () => buttonByTestId(r, 'gov-unbind-policy-btn').props.onClick());
    expect(r.root.findAllByProps({ 'data-testid': 'gov-unbind-modal' })).toHaveLength(1);
    await act(async () => buttonByTestId(r, 'gov-unbind-confirm').props.onClick());
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(unbind).toHaveBeenCalledTimes(1);
    expect(unbind.mock.calls[0][1]).toBe(
      'api-keys/' + keyId + '/policy?expectedBindingRevision=3&expectedPolicyId=' + policyId
    );
  });

  // R1398-01: First-time bind CAS & 409 conflict refresh flow.
  it('sends expectedBindingRevision: 0 on first-time bind of an unbound key and omits expectedPolicyId', async () => {
    let bound = false;
    const bind = vi.fn(async (targetKeyId: string, body: unknown) => {
      bound = true;
      const req = body as { policyId: string };
      return {
        apiKeyId: targetKeyId,
        policyId: req.policyId,
        revision: 1,
        enabled: true,
        createdAtMs: 1000,
        updatedAtMs: 2000,
      };
    });
    const { api } = makeApi({
      effective: () =>
        bound
          ? effectivePolicy({
              binding: {
                apiKeyId: keyId,
                policyId: policyId2,
                revision: 1,
                enabled: true,
                createdAtMs: 1000,
                updatedAtMs: 2000,
              },
              policy: {
                id: policyId2,
                name: 'Backup policy',
                revision: 2,
                state: 'active',
                enforcement: 'soft',
                action: 'reject',
              },
            })
          : effectivePolicy({
              binding: undefined,
              policy: undefined,
              quotaRules: [],
              softHolds: [],
              sharedPools: [],
              recentDecisions: [],
            }),
      bind,
    });
    const r = await mount(api, embeddedEnabled);

    await act(async () => buttonByTestId(r, 'gov-bind-policy-btn').props.onClick());
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    await act(async () =>
      buttonByTestId(r, 'gov-bind-policy-select').props.onChange({ target: { value: policyId2 } })
    );
    await act(async () => buttonByTestId(r, 'gov-bind-submit').props.onClick());
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(bind).toHaveBeenCalledTimes(1);
    expect(bind).toHaveBeenCalledWith(keyId, {
      policyId: policyId2,
      enabled: true,
      expectedBindingRevision: 0,
    });
    expect('expectedPolicyId' in (bind.mock.calls[0][1] as Record<string, unknown>)).toBe(false);
    expect(allByTestId(r, 'gov-bind-modal')).toHaveLength(0);
    expect(buttonByTestId(r, 'gov-bound-policy-name').props.children).toBe('Backup policy');
  });

  it('requires loaded effective state before opening bind and refreshes stale CAS state after 409 conflict', async () => {
    const firstLoad = deferred<EffectivePolicyView>();
    let currentEffective: EffectivePolicyView = effectivePolicy({
      binding: undefined,
      policy: undefined,
      quotaRules: [],
      softHolds: [],
      sharedPools: [],
      recentDecisions: [],
    });
    let calls = 0;
    const bind = vi.fn(async (targetKeyId: string, body: unknown) => {
      const req = body as { policyId: string; expectedBindingRevision?: number };
      if (req.expectedBindingRevision === 0) {
        throw new PublicApiError('http', 409, undefined, 'governance_revision_conflict');
      }
      return {
        apiKeyId: targetKeyId,
        policyId: req.policyId,
        revision: 2,
        enabled: true,
        createdAtMs: 1000,
        updatedAtMs: 3000,
      };
    });
    const { api } = makeApi({
      effective: () => {
        calls += 1;
        if (calls === 1) return firstLoad.promise;
        return currentEffective;
      },
      bind,
    });
    const r = await mount(api, embeddedEnabled);

    // While initial effective load is still pending, no bind action button is enabled.
    expect(allByTestId(r, 'gov-bind-policy-btn')).toHaveLength(0);

    await act(async () => {
      firstLoad.resolve(currentEffective);
      await Promise.resolve();
      await Promise.resolve();
    });

    // Open bind modal for unbound key (CAS revision 0), then simulate concurrent bind on server -> 409.
    await act(async () => buttonByTestId(r, 'gov-bind-policy-btn').props.onClick());
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    currentEffective = effectivePolicy({
      binding: {
        apiKeyId: keyId,
        policyId,
        revision: 1,
        enabled: true,
        createdAtMs: 1000,
        updatedAtMs: 2500,
      },
      policy: {
        id: policyId,
        name: 'Team production',
        revision: 4,
        state: 'active',
        enforcement: 'soft',
        action: 'reject',
      },
    });
    await act(async () => buttonByTestId(r, 'gov-bind-submit').props.onClick());
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(allByTestId(r, 'gov-bind-error').length).toBeGreaterThan(0);
    expect(allByTestId(r, 'gov-bind-conflict-prompt')).toHaveLength(1);
    expect(buttonByTestId(r, 'gov-bind-submit').props.disabled).toBe(true);

    // Refresh inside the conflict prompt reloads fresh state and requires explicit re-confirm before retrying with rev=1 & expectedPolicyId.
    await act(async () => buttonByTestId(r, 'gov-bind-refresh-btn').props.onClick());
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(allByTestId(r, 'gov-bind-conflict-prompt')).toHaveLength(0);
    expect(allByTestId(r, 'gov-bind-drift-banner')).toHaveLength(1);
    expect(buttonByTestId(r, 'gov-bind-submit').props.disabled).toBe(true);
    expect(bind).toHaveBeenCalledTimes(1);

    await act(async () => buttonByTestId(r, 'gov-bind-reconfirm-btn').props.onClick());
    expect(allByTestId(r, 'gov-bind-drift-banner')).toHaveLength(0);
    expect(bind).toHaveBeenCalledTimes(1);

    await act(async () =>
      buttonByTestId(r, 'gov-bind-policy-select').props.onChange({ target: { value: policyId2 } })
    );
    await act(async () => buttonByTestId(r, 'gov-bind-submit').props.onClick());
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(bind).toHaveBeenCalledTimes(2);
    expect(bind).toHaveBeenLastCalledWith(keyId, {
      policyId: policyId2,
      enabled: true,
      expectedBindingRevision: 1,
      expectedPolicyId: policyId,
    });
    expect(allByTestId(r, 'gov-bind-modal')).toHaveLength(0);
  });

  // R1398-05: Freshness, explicit refresh, active/visibility revalidation, hold-expiry timer, stale banner & race protection.
  it('displays evaluatedAtMs, refreshes explicitly, disables action buttons during refresh, and clears conflict banner on refresh', async () => {
    const secondLoad = deferred<EffectivePolicyView>();
    let calls = 0;
    const { api } = makeApi({
      effective: () => {
        calls += 1;
        if (calls === 1) return effectivePolicy({ governanceRevision: 7, evaluatedAtMs: 1_700_000_000_000 });
        return secondLoad.promise;
      },
    });
    const r = await mount(api, embeddedEnabled);

    expect(allByTestId(r, 'gov-effective-refresh-btn')).toHaveLength(1);
    expect(buttonByTestId(r, 'gov-effective-refresh-btn').props.disabled).toBe(false);
    expect(text(buttonByTestId(r, 'gov-effective-evaluated-at'))).toContain(
      g('en', 'effectiveEvaluatedAt')
    );
    expect(allByTestId(r, 'gov-effective-refreshing')).toHaveLength(0);
    expect(allByTestId(r, 'gov-effective-stale-banner')).toHaveLength(0);

    await act(async () => buttonByTestId(r, 'gov-effective-refresh-btn').props.onClick());
    expect(allByTestId(r, 'gov-effective-refreshing')).toHaveLength(1);
    expect(buttonByTestId(r, 'gov-effective-refresh-btn').props.disabled).toBe(true);
    expect(buttonByTestId(r, 'gov-change-policy-btn').props.disabled).toBe(true);
    expect(buttonByTestId(r, 'gov-unbind-policy-btn').props.disabled).toBe(true);

    await act(async () => {
      secondLoad.resolve(effectivePolicy({ governanceRevision: 11, evaluatedAtMs: 1_700_000_120_000 }));
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(allByTestId(r, 'gov-effective-refreshing')).toHaveLength(0);
    expect(buttonByTestId(r, 'gov-effective-refresh-btn').props.disabled).toBe(false);
    expect(buttonByTestId(r, 'gov-effective-revision').props.children).toBe(11);
  });

  it('revalidates on active false->true transitions, refreshToken updates, and visibilitychange while active', async () => {
    const docTarget = new EventTarget();
    let visibilityState: DocumentVisibilityState = 'hidden';
    Object.defineProperty(docTarget, 'visibilityState', {
      get: () => visibilityState,
      configurable: true,
    });
    vi.stubGlobal('document', docTarget);

    let rev = 1;
    const { api, getResources } = makeApi({
      effective: () => effectivePolicy({ governanceRevision: rev++ }),
    });
    const effectiveCalls = () =>
      getResources.filter((res) => res === 'api-keys/' + keyId + '/effective-policy').length;

    const r = await mount(api, embeddedEnabled, { active: false, refreshToken: 0 });
    expect(effectiveCalls()).toBe(0);

    // Transition active: false -> true fetches immediately.
    await act(async () => {
      r.update(
        <KeyGovernancePanel
          api={api}
          keyRecord={keyRecord}
          lang="en"
          capability={embeddedEnabled}
          active
          refreshToken={0}
        />
      );
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(effectiveCalls()).toBe(1);

    // Hidden visibilitychange does not refetch; visible while active does refetch.
    visibilityState = 'hidden';
    await act(async () => {
      docTarget.dispatchEvent(new Event('visibilitychange'));
      await Promise.resolve();
    });
    expect(effectiveCalls()).toBe(1);

    visibilityState = 'visible';
    await act(async () => {
      docTarget.dispatchEvent(new Event('visibilitychange'));
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(effectiveCalls()).toBe(2);

    // refreshToken bump while active triggers revalidation.
    await act(async () => {
      r.update(
        <KeyGovernancePanel
          api={api}
          keyRecord={keyRecord}
          lang="en"
          capability={embeddedEnabled}
          active
          refreshToken={1}
        />
      );
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(effectiveCalls()).toBe(3);

    // While inactive, visibilitychange is ignored; returning active revalidates.
    await act(async () => {
      r.update(
        <KeyGovernancePanel
          api={api}
          keyRecord={keyRecord}
          lang="en"
          capability={embeddedEnabled}
          active={false}
          refreshToken={1}
        />
      );
    });
    await act(async () => {
      docTarget.dispatchEvent(new Event('visibilitychange'));
      await Promise.resolve();
    });
    expect(effectiveCalls()).toBe(3);

    await act(async () => {
      r.update(
        <KeyGovernancePanel
          api={api}
          keyRecord={keyRecord}
          lang="en"
          capability={embeddedEnabled}
          active
          refreshToken={1}
        />
      );
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(effectiveCalls()).toBe(4);
  });

  it('schedules one bounded hold-expiry timer and clears it on hold clearance or deactivation', async () => {
    vi.useFakeTimers();
    const baseNow = 1_700_000_000_000;
    vi.setSystemTime(baseNow);

    let calls = 0;
    const { api, getResources } = makeApi({
      effective: () => {
        calls += 1;
        if (calls === 1) {
          // Earliest hold expires in 5s, clamped within [1000, 60000].
          return effectivePolicy({
            softHolds: [
              {
                ruleId: 'r2'.repeat(16),
                metric: 'token',
                state: 'blocked',
                coverageStatus: 'complete',
                limit: 50_000,
                used: 50_000,
                windowStartMs: baseNow - 10_000,
                windowEndMs: baseNow + 5_000,
                resumesAtMs: baseNow + 5_000,
                softOvershootRisk: true,
              },
            ],
          });
        }
        if (calls === 2) {
          // Next hold is > 60s out -> clamped to 60_000 ms.
          return effectivePolicy({
            softHolds: [
              {
                ruleId: 'r2'.repeat(16),
                metric: 'token',
                state: 'blocked',
                coverageStatus: 'complete',
                limit: 50_000,
                used: 50_000,
                windowStartMs: baseNow,
                windowEndMs: baseNow + 180_000,
                resumesAtMs: baseNow + 180_000,
                softOvershootRisk: true,
              },
            ],
          });
        }
        return effectivePolicy({ softHolds: [] });
      },
    });
    const countCalls = () =>
      getResources.filter((res) => res === 'api-keys/' + keyId + '/effective-policy').length;

    const r = await mount(api, embeddedEnabled, { active: true });
    expect(countCalls()).toBe(1);

    await act(async () => {
      await vi.advanceTimersByTimeAsync(4_999);
    });
    expect(countCalls()).toBe(1);

    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    expect(countCalls()).toBe(2);

    // Verify upper clamp at 60_000ms and clean cancellation when active becomes false.
    await act(async () => {
      await vi.advanceTimersByTimeAsync(59_999);
    });
    expect(countCalls()).toBe(2);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    expect(countCalls()).toBe(3);

    // No more soft holds -> advancing further triggers zero polling.
    await act(async () => {
      await vi.advanceTimersByTimeAsync(120_000);
    });
    expect(countCalls()).toBe(3);

    // Mount with sub-second hold and verify lower clamp at 1000ms + cancellation on active=false.
    calls = 0;
    const { api: api2, getResources: get2 } = makeApi({
      effective: () =>
        effectivePolicy({
          softHolds: [
            {
              ruleId: 'r2'.repeat(16),
              metric: 'token',
              state: 'blocked',
              coverageStatus: 'complete',
              limit: 50_000,
              used: 50_000,
              windowStartMs: Date.now() - 1000,
              windowEndMs: Date.now() + 200,
              resumesAtMs: Date.now() + 200,
              softOvershootRisk: true,
            },
          ],
        }),
    });
    await act(async () => {
      r.update(
        <KeyGovernancePanel
          api={api2}
          keyRecord={keyRecord}
          lang="en"
          capability={embeddedEnabled}
          active
        />
      );
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(get2).toHaveLength(1);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(999);
    });
    expect(get2).toHaveLength(1);
    await act(async () => {
      r.update(
        <KeyGovernancePanel
          api={api2}
          keyRecord={keyRecord}
          lang="en"
          capability={embeddedEnabled}
          active={false}
        />
      );
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(5_000);
    });
    expect(get2).toHaveLength(1);

    // Re-activating with sub-second hold fires at the 1000ms lower clamp.
    await act(async () => {
      r.update(
        <KeyGovernancePanel
          api={api2}
          keyRecord={keyRecord}
          lang="en"
          capability={embeddedEnabled}
          active
        />
      );
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(get2).toHaveLength(2);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1_000);
    });
    expect(get2).toHaveLength(3);
  });

  it('retains previous snapshot on refresh failure only with stale historical banner and clears on retry', async () => {
    let failNext = false;
    let rev = 7;
    const { api } = makeApi({
      effective: () => {
        if (failNext) {
          throw new PublicApiError('network');
        }
        return effectivePolicy({ governanceRevision: rev });
      },
    });
    const r = await mount(api, embeddedEnabled);
    expect(buttonByTestId(r, 'gov-effective-revision').props.children).toBe(7);
    expect(allByTestId(r, 'gov-effective-stale-banner')).toHaveLength(0);

    failNext = true;
    await act(async () => buttonByTestId(r, 'gov-effective-refresh-btn').props.onClick());
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });

    // Retains previous snapshot & binding section, while prominently marking stale historical state.
    expect(buttonByTestId(r, 'gov-effective-revision').props.children).toBe(7);
    expect(buttonByTestId(r, 'gov-bound-policy-name').props.children).toBe('Team production');
    expect(allByTestId(r, 'gov-effective-stale-banner')).toHaveLength(1);
    const staleText = text(buttonByTestId(r, 'gov-effective-stale-banner'));
    expect(staleText).toContain(g('en', 'effectiveStaleTitle'));
    expect(staleText).toContain(g('en', 'effectiveStaleHelp'));
    expect(staleText).toContain(g('en', 'errorNetwork'));

    // Retry succeeds and clears stale warning.
    failNext = false;
    rev = 12;
    await act(async () => buttonByTestId(r, 'gov-effective-retry-btn').props.onClick());
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(allByTestId(r, 'gov-effective-stale-banner')).toHaveLength(0);
    expect(buttonByTestId(r, 'gov-effective-revision').props.children).toBe(12);
  });

  it('discards out-of-order stale responses across concurrent refreshes and keyRecord.id switches', async () => {
    const req1 = deferred<EffectivePolicyView>();
    const req2 = deferred<EffectivePolicyView>();
    const keyBId = 'e'.repeat(32);
    const keyADeferred = deferred<EffectivePolicyView>();
    const keyBDeferred = deferred<EffectivePolicyView>();

    let seq = 0;
    const { api } = makeApi({
      effective: (targetKeyId) => {
        if (targetKeyId === keyBId) return keyBDeferred.promise;
        seq += 1;
        if (seq === 1) return effectivePolicy({ governanceRevision: 1 });
        if (seq === 2) return req1.promise;
        if (seq === 3) return req2.promise;
        return keyADeferred.promise;
      },
    });

    const r = await mount(api, embeddedEnabled);
    expect(buttonByTestId(r, 'gov-effective-revision').props.children).toBe(1);

    // Trigger req1 then req2; resolve req2 first, then reject/resolve req1 out of order.
    await act(async () => buttonByTestId(r, 'gov-effective-refresh-btn').props.onClick());
    await act(async () => {
      r.update(
        <KeyGovernancePanel
          api={api}
          keyRecord={keyRecord}
          lang="en"
          capability={embeddedEnabled}
          refreshToken={1}
        />
      );
    });
    await act(async () => {
      req2.resolve(effectivePolicy({ governanceRevision: 22 }));
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(buttonByTestId(r, 'gov-effective-revision').props.children).toBe(22);

    await act(async () => {
      req1.resolve(effectivePolicy({ governanceRevision: 999 }));
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(buttonByTestId(r, 'gov-effective-revision').props.children).toBe(22);
    expect(allByTestId(r, 'gov-effective-stale-banner')).toHaveLength(0);

    // Start a refresh on Key A (keyADeferred), then switch immediately to Key B.
    await act(async () => buttonByTestId(r, 'gov-effective-refresh-btn').props.onClick());
    await act(async () => {
      r.update(
        <KeyGovernancePanel
          api={api}
          keyRecord={{ ...keyRecord, id: keyBId, name: 'Key B' }}
          lang="en"
          capability={embeddedEnabled}
          refreshToken={1}
        />
      );
    });
    // Immediately after key switch, Key A's snapshot must NOT render under Key B.
    expect(allByTestId(r, 'gov-effective-section')).toHaveLength(0);
    expect(allByTestId(r, 'gov-bound-policy')).toHaveLength(0);

    // Key A's late reply must be ignored; Key B's reply renders Key B's state.
    await act(async () => {
      keyADeferred.resolve(
        effectivePolicy({
          apiKeyId: keyId,
          governanceRevision: 888,
          policy: {
            id: policyId,
            name: 'Key A leaked policy',
            revision: 1,
            state: 'active',
            enforcement: 'soft',
            action: 'reject',
          },
        })
      );
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(allByTestId(r, 'gov-effective-section')).toHaveLength(0);

    await act(async () => {
      keyBDeferred.resolve(
        effectivePolicy({
          apiKeyId: keyBId,
          governanceRevision: 44,
          policy: {
            id: policyId2,
            name: 'Key B policy',
            revision: 2,
            state: 'active',
            enforcement: 'soft',
            action: 'reject',
          },
        })
      );
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(buttonByTestId(r, 'gov-effective-revision').props.children).toBe(44);
    expect(buttonByTestId(r, 'gov-bound-policy-name').props.children).toBe('Key B policy');
  });

  // R1398-06: Policy state vs binding enabled state vs execution eligibility + active shared pools note.
  it('distinguishes policy state, binding enabled state, and execution eligibility across all 4 combinations and active shared pools', async () => {
    const cases: Array<{
      policyState: 'active' | 'disabled';
      bindingEnabled: boolean;
      poolState?: 'active' | 'disabled';
      expectedExecKey:
        | 'bindingExecutionActive'
        | 'bindingExecutionInactiveBindingDisabled'
        | 'bindingExecutionInactivePolicyDisabled'
        | 'bindingExecutionInactiveBothDisabled';
      expectedExecTone: 'info' | 'warning';
      expectedEligible: 'eligible' | 'ineligible';
      expectPoolsNote: boolean;
    }> = [
      {
        policyState: 'active',
        bindingEnabled: true,
        poolState: 'active',
        expectedExecKey: 'bindingExecutionActive',
        expectedExecTone: 'info',
        expectedEligible: 'eligible',
        expectPoolsNote: false,
      },
      {
        policyState: 'active',
        bindingEnabled: false,
        poolState: 'active',
        expectedExecKey: 'bindingExecutionInactiveBindingDisabled',
        expectedExecTone: 'warning',
        expectedEligible: 'ineligible',
        expectPoolsNote: true,
      },
      {
        policyState: 'active',
        bindingEnabled: false,
        poolState: 'disabled',
        expectedExecKey: 'bindingExecutionInactiveBindingDisabled',
        expectedExecTone: 'warning',
        expectedEligible: 'ineligible',
        expectPoolsNote: false,
      },
      {
        policyState: 'disabled',
        bindingEnabled: true,
        poolState: 'active',
        expectedExecKey: 'bindingExecutionInactivePolicyDisabled',
        expectedExecTone: 'warning',
        expectedEligible: 'ineligible',
        expectPoolsNote: true,
      },
      {
        policyState: 'disabled',
        bindingEnabled: false,
        expectedExecKey: 'bindingExecutionInactiveBothDisabled',
        expectedExecTone: 'warning',
        expectedEligible: 'ineligible',
        expectPoolsNote: false,
      },
    ];

    for (const testCase of cases) {
      const { api } = makeApi({
        effective: () =>
          effectivePolicy({
            binding: {
              apiKeyId: keyId,
              policyId,
              revision: 3,
              enabled: testCase.bindingEnabled,
              createdAtMs: 1000,
              updatedAtMs: 2000,
            },
            policy: {
              id: policyId,
              name: 'Team production',
              revision: 4,
              state: testCase.policyState,
              enforcement: 'soft',
              action: 'reject',
            },
            sharedPools: testCase.poolState
              ? [
                  {
                    poolId,
                    name: 'Shared pool',
                    revision: 1,
                    state: testCase.poolState,
                    quotaRules: [],
                  },
                ]
              : [],
          }),
      });
      const r = await mount(api, embeddedEnabled);
      const policyBadge = buttonByTestId(r, 'gov-binding-policy-state');
      const bindingBadge = buttonByTestId(r, 'gov-binding-enabled-state');
      const execBadge = buttonByTestId(r, 'gov-binding-execution-state');

      expect(policyBadge.props['data-tone']).toBe(
        testCase.policyState === 'active' ? 'success' : 'neutral'
      );
      expect(text(policyBadge)).toContain(
        testCase.policyState === 'active' ? g('en', 'active') : g('en', 'disabled')
      );

      expect(bindingBadge.props['data-tone']).toBe(
        testCase.bindingEnabled ? 'success' : 'warning'
      );
      expect(text(bindingBadge)).toContain(
        testCase.bindingEnabled ? g('en', 'bindingStateEnabled') : g('en', 'bindingStateDisabled')
      );
      expect(execBadge.props['data-tone']).toBe(testCase.expectedExecTone);
      expect(execBadge.props['data-eligibility']).toBe(testCase.expectedEligible);
      expect(text(execBadge)).toContain(g('en', testCase.expectedExecKey));
      const runtimeBadge = buttonByTestId(r, 'gov-binding-runtime-enforcement');
      expect(runtimeBadge.props['data-enforcement-status']).toBe('pending');
      expect(text(runtimeBadge)).toContain(g('en', 'effectiveEnforcementStatus'));
      if (testCase.expectPoolsNote) {
        expect(allByTestId(r, 'gov-binding-active-pools-note')).toHaveLength(1);
        expect(text(buttonByTestId(r, 'gov-binding-active-pools-note'))).toContain(
          g('en', 'bindingExecutionActivePoolsNote')
        );
      } else {
        expect(allByTestId(r, 'gov-binding-active-pools-note')).toHaveLength(0);
      }

      await act(async () => r.unmount());
      renderer = null;
    }
  });

  // R1398-07: first_use anchor authority & reset semantics.
  it('renders explicit first_use anchor authority, awaiting_first_use, lifetime, and fixed resets without inferring Hard resets', async () => {
    const observedAnchorMs = 1_700_000_005_000;
    const authoritativeResetMs = 1_700_000_090_000;
    const fixedResetMs = 1_700_000_120_000;
    const formattedObserved = new Date(observedAnchorMs).toLocaleString('en', {
      year: 'numeric',
      month: '2-digit',
      day: '2-digit',
      hour: '2-digit',
      minute: '2-digit',
    });
    const formattedAuthoritative = new Date(authoritativeResetMs).toLocaleString('en', {
      year: 'numeric',
      month: '2-digit',
      day: '2-digit',
      hour: '2-digit',
      minute: '2-digit',
    });
    const formattedFixed = new Date(fixedResetMs).toLocaleString('en', {
      year: 'numeric',
      month: '2-digit',
      day: '2-digit',
      hour: '2-digit',
      minute: '2-digit',
    });

    const { api } = makeApi({
      effective: () =>
        effectivePolicy({
          sharedPools: [],
          quotaRules: [
            {
              ruleId: 'r0'.repeat(16),
              metric: 'request',
              enforcement: 'hard',
              action: 'reject',
              durability: 'crash_durable',
              limitValue: 100,
              window: { kind: 'first_use', durationMs: 60_000 },
              firstUseAnchorAuthority: 'execution_anchor_unavailable',
              observedFirstUseAnchorMs: observedAnchorMs,
              coverageStatus: 'unavailable',
              thresholdReached: false,
            },
            {
              ruleId: 'r1'.repeat(16),
              metric: 'request',
              enforcement: 'hard',
              action: 'reject',
              durability: 'runtime_local',
              limitValue: 50,
              window: { kind: 'first_use', durationMs: 60_000 },
              firstUseAnchorAuthority: 'execution_anchor_unavailable',
              coverageStatus: 'unavailable',
              thresholdReached: false,
            },
            {
              ruleId: 'r2'.repeat(16),
              metric: 'token',
              enforcement: 'soft',
              action: 'reject',
              durability: 'none',
              limitValue: 50_000,
              window: { kind: 'first_use', durationMs: 90_000 },
              firstUseAnchorAuthority: 'observed_usage',
              observedFirstUseAnchorMs: observedAnchorMs,
              nextResetAtMs: authoritativeResetMs,
              used: 100,
              remaining: 49_900,
              coverageStatus: 'complete',
              thresholdReached: false,
            },
            {
              ruleId: 'r3'.repeat(16),
              metric: 'token',
              enforcement: 'soft',
              action: 'reject',
              durability: 'none',
              limitValue: 20_000,
              window: { kind: 'first_use', durationMs: 60_000 },
              firstUseAnchorAuthority: 'observed_usage',
              coverageStatus: 'complete',
              used: 0,
              remaining: 20_000,
              thresholdReached: false,
            },
            {
              ruleId: 'r4'.repeat(16),
              metric: 'cost',
              enforcement: 'hard',
              action: 'reject',
              durability: 'runtime_local',
              limitValue: 10_000,
              window: { kind: 'lifetime' },
              coverageStatus: 'unavailable',
              thresholdReached: false,
            },
            {
              ruleId: 'r5'.repeat(16),
              metric: 'request',
              enforcement: 'observed',
              action: 'notify',
              durability: 'none',
              limitValue: 200,
              window: { kind: 'fixed', durationMs: 3_600_000, timezone: 'UTC' },
              nextResetAtMs: fixedResetMs,
              used: 5,
              remaining: 195,
              coverageStatus: 'complete',
              thresholdReached: false,
            },
            {
              ruleId: 'r6'.repeat(16),
              metric: 'request',
              enforcement: 'soft',
              action: 'reject',
              durability: 'none',
              limitValue: 200,
              window: { kind: 'rolling', durationMs: 60_000 },
              used: 0,
              remaining: 200,
              coverageStatus: 'complete',
              thresholdReached: false,
            },
          ],
        }),
    });
    const r = await mount(api, embeddedEnabled);

    // 0: Hard first_use with observedFirstUseAnchorMs -> reference only, never inferred reset.
    const reset0 = buttonByTestId(r, 'gov-rule-reset-0');
    expect(reset0.props['data-reset-kind']).toBe('execution_anchor_unavailable');
    expect(text(reset0)).toContain(g('en', 'resetExecutionAnchorUnavailable'));
    const obs0 = buttonByTestId(r, 'gov-rule-observed-anchor-0');
    expect(text(obs0)).toBe(g('en', 'resetObservedAnchorReference', { time: formattedObserved }));
    const inferredHardReset = new Date(observedAnchorMs + 60_000).toLocaleString('en', {
      year: 'numeric',
      month: '2-digit',
      day: '2-digit',
      hour: '2-digit',
      minute: '2-digit',
    });
    expect(text(reset0)).not.toContain(inferredHardReset);

    // 1: Hard first_use without observed anchor -> execution_anchor_unavailable, no secondary span.
    const reset1 = buttonByTestId(r, 'gov-rule-reset-1');
    expect(reset1.props['data-reset-kind']).toBe('execution_anchor_unavailable');
    expect(text(reset1)).toContain(g('en', 'resetExecutionAnchorUnavailable'));
    expect(allByTestId(r, 'gov-rule-observed-anchor-1')).toHaveLength(0);

    // 2: Soft first_use with observed_usage + nextResetAtMs -> authoritative + observed_usage subtitle.
    const reset2 = buttonByTestId(r, 'gov-rule-reset-2');
    expect(reset2.props['data-reset-kind']).toBe('authoritative');
    expect(text(reset2)).toContain(formattedAuthoritative);
    expect(text(buttonByTestId(r, 'gov-rule-observed-anchor-2'))).toBe(
      g('en', 'resetObservedUsageAnchor')
    );

    // 3: Soft first_use awaiting first use -> awaiting_first_use.
    const reset3 = buttonByTestId(r, 'gov-rule-reset-3');
    expect(reset3.props['data-reset-kind']).toBe('awaiting_first_use');
    expect(text(reset3)).toBe(g('en', 'resetAwaitingFirstUse'));

    // 4: Lifetime -> lifetime.
    const reset4 = buttonByTestId(r, 'gov-rule-reset-4');
    expect(reset4.props['data-reset-kind']).toBe('lifetime');
    expect(text(reset4)).toBe(g('en', 'resetLifetime'));

    // 5: Fixed -> authoritative, no observed-anchor span.
    const reset5 = buttonByTestId(r, 'gov-rule-reset-5');
    expect(reset5.props['data-reset-kind']).toBe('authoritative');
    expect(text(reset5)).toContain(formattedFixed);
    expect(allByTestId(r, 'gov-rule-observed-anchor-5')).toHaveLength(0);

    // 6: Rolling without reset timestamp -> none.
    const reset6 = buttonByTestId(r, 'gov-rule-reset-6');
    expect(reset6.props['data-reset-kind']).toBe('none');
    expect(text(reset6)).toBe(g('en', 'none'));
  });

  it('keeps incomplete or unknown non-hard first_use rules unknown and never claims awaiting_first_use', async () => {
    const observedAnchorMs = 1_700_000_005_000;
    const formattedObserved = new Date(observedAnchorMs).toLocaleString('en', {
      year: 'numeric',
      month: '2-digit',
      day: '2-digit',
      hour: '2-digit',
      minute: '2-digit',
    });
    const { api } = makeApi({
      effective: () =>
        effectivePolicy({
          sharedPools: [],
          quotaRules: [
            {
              ruleId: 'r0'.repeat(16),
              metric: 'token',
              enforcement: 'soft',
              action: 'reject',
              durability: 'none',
              limitValue: 50_000,
              window: { kind: 'first_use', durationMs: 60_000 },
              firstUseAnchorAuthority: 'observed_usage',
              observedFirstUseAnchorMs: observedAnchorMs,
              coverageStatus: 'incomplete',
              coverageReason: 'usage_lagging',
              thresholdReached: false,
            },
            {
              ruleId: 'r1'.repeat(16),
              metric: 'token',
              enforcement: 'observed',
              action: 'notify',
              durability: 'none',
              limitValue: 50_000,
              window: { kind: 'first_use', durationMs: 60_000 },
              coverageStatus: 'unknown',
              coverageReason: 'projection_not_ready',
              thresholdReached: false,
            },
            {
              ruleId: 'r2'.repeat(16),
              metric: 'token',
              enforcement: 'soft',
              action: 'reject',
              durability: 'none',
              limitValue: 20_000,
              window: { kind: 'first_use', durationMs: 60_000 },
              firstUseAnchorAuthority: 'observed_usage',
              coverageStatus: 'complete',
              used: 0,
              remaining: 20_000,
              thresholdReached: false,
            },
            {
              ruleId: 'r3'.repeat(16),
              metric: 'token',
              enforcement: 'soft',
              action: 'reject',
              durability: 'none',
              limitValue: 20_000,
              window: { kind: 'first_use', durationMs: 60_000 },
              firstUseAnchorAuthority: 'observed_usage',
              firstUseAnchorMs: observedAnchorMs,
              coverageStatus: 'complete',
              used: 0,
              remaining: 20_000,
              thresholdReached: false,
            },
          ],
        }),
    });
    const r = await mount(api, embeddedEnabled);

    // 0: Soft first_use incomplete + observed anchor -> unknown + reference-only caption.
    const reset0 = buttonByTestId(r, 'gov-rule-reset-0');
    expect(reset0.props['data-reset-kind']).toBe('unknown');
    expect(text(reset0)).toContain(g('en', 'unknown'));
    expect(text(reset0)).not.toContain(g('en', 'resetAwaitingFirstUse'));
    expect(text(buttonByTestId(r, 'gov-rule-observed-anchor-0'))).toBe(
      g('en', 'resetObservedAnchorReference', { time: formattedObserved })
    );

    // 1: Observed first_use unknown (projection_not_ready) -> unknown without anchor.
    const reset1 = buttonByTestId(r, 'gov-rule-reset-1');
    expect(reset1.props['data-reset-kind']).toBe('unknown');
    expect(text(reset1)).toContain(g('en', 'unknown'));
    expect(text(reset1)).not.toContain(g('en', 'resetAwaitingFirstUse'));
    expect(allByTestId(r, 'gov-rule-observed-anchor-1')).toHaveLength(0);

    // 2: Soft first_use complete with no anchors -> awaiting_first_use.
    const reset2 = buttonByTestId(r, 'gov-rule-reset-2');
    expect(reset2.props['data-reset-kind']).toBe('awaiting_first_use');
    expect(text(reset2)).toBe(g('en', 'resetAwaitingFirstUse'));

    // 3: Soft first_use complete with firstUseAnchorMs > 0 -> unknown, never awaiting_first_use.
    const reset3 = buttonByTestId(r, 'gov-rule-reset-3');
    expect(reset3.props['data-reset-kind']).toBe('unknown');
    expect(text(reset3)).not.toContain(g('en', 'resetAwaitingFirstUse'));
  });

  // R1398-09: Immutable BindingMutationIntent, background drift blocking & strict unbind CAS.
  it('displays unbind target, blocks unbind on background policy drift until explicit re-confirm, and binds new CAS', async () => {
    const docTarget = new EventTarget();
    Object.defineProperty(docTarget, 'visibilityState', {
      get: () => 'visible',
      configurable: true,
    });
    vi.stubGlobal('document', docTarget);

    let current = effectivePolicy({
      binding: {
        apiKeyId: keyId,
        policyId,
        revision: 3,
        enabled: true,
        createdAtMs: 1000,
        updatedAtMs: 2000,
      },
      policy: {
        id: policyId,
        name: 'Team production',
        revision: 4,
        state: 'active',
        enforcement: 'soft',
        action: 'reject',
      },
    });
    const unbind = vi.fn(async () => ({}));
    const { api } = makeApi({ effective: () => current, unbind });
    const r = await mount(api, embeddedEnabled);

    await act(async () => buttonByTestId(r, 'gov-unbind-policy-btn').props.onClick());
    expect(allByTestId(r, 'gov-unbind-modal')).toHaveLength(1);
    expect(text(buttonByTestId(r, 'gov-unbind-target'))).toContain('Team production');
    expect(text(buttonByTestId(r, 'gov-unbind-target'))).toContain('rev 3');

    // Background refresh drifts from Policy X (rev 3) to Policy Y (rev 4).
    current = effectivePolicy({
      binding: {
        apiKeyId: keyId,
        policyId: policyId2,
        revision: 4,
        enabled: true,
        createdAtMs: 1000,
        updatedAtMs: 4000,
      },
      policy: {
        id: policyId2,
        name: 'Backup policy',
        revision: 2,
        state: 'active',
        enforcement: 'soft',
        action: 'reject',
      },
    });
    await act(async () => {
      docTarget.dispatchEvent(new Event('visibilitychange'));
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(buttonByTestId(r, 'gov-unbind-confirm').props.disabled).toBe(true);
    const driftBanner = buttonByTestId(r, 'gov-unbind-drift-banner');
    expect(text(driftBanner)).toContain('Team production · rev 3');
    expect(text(driftBanner)).toContain('Backup policy · rev 4');

    // Invoking onClick directly while drifted must not emit unbindKeyPolicy.
    await act(async () => buttonByTestId(r, 'gov-unbind-confirm').props.onClick());
    expect(unbind).not.toHaveBeenCalled();

    // Explicit re-confirm updates target intent without auto-submitting.
    await act(async () => buttonByTestId(r, 'gov-unbind-reconfirm-btn').props.onClick());
    expect(unbind).not.toHaveBeenCalled();
    expect(allByTestId(r, 'gov-unbind-drift-banner')).toHaveLength(0);
    expect(text(buttonByTestId(r, 'gov-unbind-target'))).toContain('Backup policy');
    expect(text(buttonByTestId(r, 'gov-unbind-target'))).toContain('rev 4');
    expect(buttonByTestId(r, 'gov-unbind-confirm').props.disabled).toBe(false);

    await act(async () => buttonByTestId(r, 'gov-unbind-confirm').props.onClick());
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(unbind).toHaveBeenCalledTimes(1);
    expect(unbind).toHaveBeenCalledWith(
      keyId,
      'api-keys/' + keyId + '/policy?expectedBindingRevision=4&expectedPolicyId=' + policyId2
    );
  });

  it('handles Unbind background drift X(rev 3) -> Unbound -> Y(rev 5) without unconditional or stale-CAS unbind', async () => {
    vi.useFakeTimers();
    const baseNow = 1_700_000_000_000;
    vi.setSystemTime(baseNow);

    let current = effectivePolicy({
      softHolds: [
        {
          ruleId: 'r2'.repeat(16),
          metric: 'token',
          state: 'blocked',
          coverageStatus: 'complete',
          limit: 50_000,
          used: 50_000,
          windowStartMs: baseNow - 5000,
          windowEndMs: baseNow + 2000,
          resumesAtMs: baseNow + 2000,
          softOvershootRisk: true,
        },
      ],
    });
    const unbind = vi.fn(async () => ({}));
    const { api } = makeApi({ effective: () => current, unbind });
    const r = await mount(api, embeddedEnabled);

    await act(async () => buttonByTestId(r, 'gov-unbind-policy-btn').props.onClick());
    expect(allByTestId(r, 'gov-unbind-modal')).toHaveLength(1);

    // Soft Hold timer refreshes to Unbound while Unbind modal is open.
    current = effectivePolicy({
      binding: undefined,
      policy: undefined,
      quotaRules: [],
      softHolds: [
        {
          ruleId: 'r2'.repeat(16),
          metric: 'token',
          state: 'blocked',
          coverageStatus: 'complete',
          limit: 50_000,
          used: 50_000,
          windowStartMs: baseNow,
          windowEndMs: baseNow + 5000,
          resumesAtMs: baseNow + 5000,
          softOvershootRisk: true,
        },
      ],
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(2000);
    });

    expect(allByTestId(r, 'gov-unbind-already-unbound')).toHaveLength(1);
    expect(text(buttonByTestId(r, 'gov-unbind-already-unbound'))).toContain(
      g('en', 'bindingUnbindAlreadyUnbound')
    );
    expect(buttonByTestId(r, 'gov-unbind-confirm').props.disabled).toBe(true);
    expect(allByTestId(r, 'gov-unbind-reconfirm-btn')).toHaveLength(0);
    await act(async () => buttonByTestId(r, 'gov-unbind-confirm').props.onClick());
    expect(unbind).not.toHaveBeenCalled();

    // Subsequent background drift: Unbound -> Policy Y (rev 5) surfaces drift against original X (rev 3) intent.
    current = effectivePolicy({
      binding: {
        apiKeyId: keyId,
        policyId: policyId2,
        revision: 5,
        enabled: true,
        createdAtMs: 1000,
        updatedAtMs: 5000,
      },
      policy: {
        id: policyId2,
        name: 'Backup policy',
        revision: 2,
        state: 'active',
        enforcement: 'soft',
        action: 'reject',
      },
      softHolds: [],
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(3000);
    });

    expect(allByTestId(r, 'gov-unbind-already-unbound')).toHaveLength(0);
    expect(allByTestId(r, 'gov-unbind-drift-banner')).toHaveLength(1);
    expect(text(buttonByTestId(r, 'gov-unbind-drift-banner'))).toContain('Team production · rev 3');
    expect(text(buttonByTestId(r, 'gov-unbind-drift-banner'))).toContain('Backup policy · rev 5');
    expect(buttonByTestId(r, 'gov-unbind-confirm').props.disabled).toBe(true);
    await act(async () => buttonByTestId(r, 'gov-unbind-confirm').props.onClick());
    expect(unbind).not.toHaveBeenCalled();

    await act(async () => buttonByTestId(r, 'gov-unbind-reconfirm-btn').props.onClick());
    expect(buttonByTestId(r, 'gov-unbind-confirm').props.disabled).toBe(false);
    await act(async () => buttonByTestId(r, 'gov-unbind-confirm').props.onClick());
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(unbind).toHaveBeenCalledTimes(1);
    expect(unbind).toHaveBeenCalledWith(
      keyId,
      'api-keys/' + keyId + '/policy?expectedBindingRevision=5&expectedPolicyId=' + policyId2
    );
  });

  it('blocks both Bind and Unbind on same-policy revision drift until explicit re-confirm', async () => {
    const docTarget = new EventTarget();
    Object.defineProperty(docTarget, 'visibilityState', {
      get: () => 'visible',
      configurable: true,
    });
    vi.stubGlobal('document', docTarget);

    let current = effectivePolicy();
    const bind = vi.fn(async (targetKeyId: string, body: unknown) => {
      const req = body as { policyId: string };
      return {
        apiKeyId: targetKeyId,
        policyId: req.policyId,
        revision: 5,
        enabled: true,
        createdAtMs: 1000,
        updatedAtMs: 5000,
      };
    });
    const unbind = vi.fn(async () => ({}));
    const { api } = makeApi({ effective: () => current, bind, unbind });
    const r = await mount(api, embeddedEnabled);

    // 1) Bind same-policy revision drift: Policy X rev 3 -> Policy X rev 4.
    await act(async () => buttonByTestId(r, 'gov-change-policy-btn').props.onClick());
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    await act(async () =>
      buttonByTestId(r, 'gov-bind-policy-select').props.onChange({ target: { value: policyId2 } })
    );
    current = effectivePolicy({
      binding: { ...current.binding!, revision: 4 },
    });
    await act(async () => {
      docTarget.dispatchEvent(new Event('visibilitychange'));
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(allByTestId(r, 'gov-bind-drift-banner')).toHaveLength(1);
    expect(text(buttonByTestId(r, 'gov-bind-drift-banner'))).toContain('Team production · rev 3');
    expect(text(buttonByTestId(r, 'gov-bind-drift-banner'))).toContain('Team production · rev 4');
    expect(buttonByTestId(r, 'gov-bind-submit').props.disabled).toBe(true);
    await act(async () => buttonByTestId(r, 'gov-bind-submit').props.onClick());
    expect(bind).not.toHaveBeenCalled();

    await act(async () => buttonByTestId(r, 'gov-bind-reconfirm-btn').props.onClick());
    expect(bind).not.toHaveBeenCalled();
    expect(buttonByTestId(r, 'gov-bind-submit').props.disabled).toBe(false);
    await act(async () => buttonByTestId(r, 'gov-bind-submit').props.onClick());
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(bind).toHaveBeenCalledWith(keyId, {
      policyId: policyId2,
      enabled: true,
      expectedBindingRevision: 4,
      expectedPolicyId: policyId,
    });

    // 2) Unbind same-policy revision drift: Policy Y rev 5 -> Policy Y rev 6.
    current = effectivePolicy({
      binding: {
        apiKeyId: keyId,
        policyId: policyId2,
        revision: 5,
        enabled: true,
        createdAtMs: 1000,
        updatedAtMs: 5000,
      },
      policy: {
        id: policyId2,
        name: 'Backup policy',
        revision: 2,
        state: 'active',
        enforcement: 'soft',
        action: 'reject',
      },
    });
    await act(async () => buttonByTestId(r, 'gov-effective-refresh-btn').props.onClick());
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });

    await act(async () => buttonByTestId(r, 'gov-unbind-policy-btn').props.onClick());
    current = effectivePolicy({
      binding: { ...current.binding!, revision: 6 },
      policy: current.policy,
    });
    await act(async () => {
      docTarget.dispatchEvent(new Event('visibilitychange'));
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(allByTestId(r, 'gov-unbind-drift-banner')).toHaveLength(1);
    expect(buttonByTestId(r, 'gov-unbind-confirm').props.disabled).toBe(true);
    await act(async () => buttonByTestId(r, 'gov-unbind-confirm').props.onClick());
    expect(unbind).not.toHaveBeenCalled();

    await act(async () => buttonByTestId(r, 'gov-unbind-reconfirm-btn').props.onClick());
    expect(buttonByTestId(r, 'gov-unbind-confirm').props.disabled).toBe(false);
    await act(async () => buttonByTestId(r, 'gov-unbind-confirm').props.onClick());
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(unbind).toHaveBeenCalledWith(
      keyId,
      'api-keys/' + keyId + '/policy?expectedBindingRevision=6&expectedPolicyId=' + policyId2
    );
  });

  it('does not mutate mutationIntent or auto-clear 409 conflict when refreshToken changes while Bind modal is open', async () => {
    let current = effectivePolicy({
      binding: undefined,
      policy: undefined,
      quotaRules: [],
      softHolds: [],
      sharedPools: [],
      recentDecisions: [],
    });
    const bind = vi.fn(async (_targetKeyId: string, body: unknown) => {
      const req = body as { expectedBindingRevision?: number; policyId: string };
      if (req.expectedBindingRevision === 0) {
        throw new PublicApiError('http', 409, undefined, 'governance_revision_conflict');
      }
      return {
        apiKeyId: keyId,
        policyId: req.policyId,
        revision: 3,
        enabled: true,
        createdAtMs: 1000,
        updatedAtMs: 3000,
      };
    });
    const { api } = makeApi({ effective: () => current, bind });
    const r = await mount(api, embeddedEnabled, { refreshToken: 0 });

    // Open Bind modal on unbound key (rev 0), then trigger refreshToken change with drifted state.
    await act(async () => buttonByTestId(r, 'gov-bind-policy-btn').props.onClick());
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    await act(async () =>
      buttonByTestId(r, 'gov-bind-policy-select').props.onChange({ target: { value: policyId2 } })
    );

    current = effectivePolicy({
      binding: {
        apiKeyId: keyId,
        policyId,
        revision: 1,
        enabled: true,
        createdAtMs: 1000,
        updatedAtMs: 2500,
      },
      policy: {
        id: policyId,
        name: 'Team production',
        revision: 4,
        state: 'active',
        enforcement: 'soft',
        action: 'reject',
      },
    });
    await act(async () => {
      r.update(
        <KeyGovernancePanel
          api={api}
          keyRecord={keyRecord}
          lang="en"
          capability={embeddedEnabled}
          active
          refreshToken={1}
        />
      );
      await Promise.resolve();
      await Promise.resolve();
    });

    // Reloaded binding differs -> mutationIntent stays rev 0, drift banner blocks submit until explicit re-confirm.
    expect(allByTestId(r, 'gov-bind-drift-banner')).toHaveLength(1);
    expect(text(buttonByTestId(r, 'gov-bind-drift-banner'))).toContain('Unbound · rev 0');
    expect(text(buttonByTestId(r, 'gov-bind-drift-banner'))).toContain('Team production · rev 1');
    expect(buttonByTestId(r, 'gov-bind-submit').props.disabled).toBe(true);
    await act(async () => buttonByTestId(r, 'gov-bind-submit').props.onClick());
    expect(bind).not.toHaveBeenCalled();

    // Re-confirm rev 1, then hit 409 conflict when server advances to rev 2.
    await act(async () => buttonByTestId(r, 'gov-bind-reconfirm-btn').props.onClick());
    expect(buttonByTestId(r, 'gov-bind-submit').props.disabled).toBe(false);
    await act(async () => buttonByTestId(r, 'gov-bind-submit').props.onClick());
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(bind).toHaveBeenCalledWith(keyId, {
      policyId: policyId2,
      enabled: true,
      expectedBindingRevision: 1,
      expectedPolicyId: policyId,
    });

    // Refresh page to rev 2, open Bind modal, hit 409, then bump refreshToken with drifted rev 5.
    current = effectivePolicy({
      binding: {
        apiKeyId: keyId,
        policyId,
        revision: 2,
        enabled: true,
        createdAtMs: 1000,
        updatedAtMs: 3000,
      },
    });
    await act(async () => buttonByTestId(r, 'gov-effective-refresh-btn').props.onClick());
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    bind.mockImplementationOnce(async () => {
      throw new PublicApiError('http', 409, undefined, 'governance_revision_conflict');
    });
    await act(async () => buttonByTestId(r, 'gov-change-policy-btn').props.onClick());
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    await act(async () =>
      buttonByTestId(r, 'gov-bind-policy-select').props.onChange({ target: { value: policyId2 } })
    );
    await act(async () => buttonByTestId(r, 'gov-bind-submit').props.onClick());
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(allByTestId(r, 'gov-bind-conflict-prompt')).toHaveLength(1);

    // Bumping refreshToken while 409 conflict is active must NOT auto-clear conflict, alter mutationIntent, or unlock submit.
    current = effectivePolicy({
      binding: {
        apiKeyId: keyId,
        policyId: policyId2,
        revision: 5,
        enabled: true,
        createdAtMs: 1000,
        updatedAtMs: 5000,
      },
      policy: {
        id: policyId2,
        name: 'Backup policy',
        revision: 2,
        state: 'active',
        enforcement: 'soft',
        action: 'reject',
      },
    });
    await act(async () => {
      r.update(
        <KeyGovernancePanel
          api={api}
          keyRecord={keyRecord}
          lang="en"
          capability={embeddedEnabled}
          active
          refreshToken={2}
        />
      );
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(allByTestId(r, 'gov-bind-conflict-prompt')).toHaveLength(1);
    expect(allByTestId(r, 'gov-bind-drift-banner')).toHaveLength(0);
    expect(buttonByTestId(r, 'gov-bind-submit').props.disabled).toBe(true);

    // Explicit refresh after refreshToken proves baseline remained Team production rev 2.
    await act(async () => buttonByTestId(r, 'gov-bind-refresh-btn').props.onClick());
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(allByTestId(r, 'gov-bind-drift-banner')).toHaveLength(1);
    expect(text(buttonByTestId(r, 'gov-bind-drift-banner'))).toContain('Team production · rev 2');
    expect(text(buttonByTestId(r, 'gov-bind-drift-banner'))).toContain('Backup policy · rev 5');
    expect(buttonByTestId(r, 'gov-bind-submit').props.disabled).toBe(true);
  });

  it('discards pre-409 in-flight refreshes, keeps conflict across post-409 background refreshes, and requires refresh + reconfirm for Bind and Unbind 409 recovery', async () => {
    const docTarget = new EventTarget();
    Object.defineProperty(docTarget, 'visibilityState', {
      get: () => 'visible',
      configurable: true,
    });
    vi.stubGlobal('document', docTarget);

    const pre409BindLoad = deferred<EffectivePolicyView>();
    const pre409UnbindLoad = deferred<EffectivePolicyView>();
    const firstBindDeferred = deferred<never>();
    const firstUnbindDeferred = deferred<never>();
    let effectiveCall = 0;
    let bindAttempt = 0;
    let unbindAttempt = 0;
    const bind = vi.fn(async (targetKeyId: string, body: unknown) => {
      bindAttempt += 1;
      if (bindAttempt === 1) {
        return firstBindDeferred.promise;
      }
      const req = body as { policyId: string; expectedBindingRevision?: number };
      if ((req.expectedBindingRevision ?? 0) < 2) {
        throw new PublicApiError('http', 409, undefined, 'governance_revision_conflict');
      }
      return {
        apiKeyId: targetKeyId,
        policyId: req.policyId,
        revision: 3,
        enabled: true,
        createdAtMs: 1000,
        updatedAtMs: 4000,
      };
    });
    const unbind = vi.fn(async (_targetKeyId: string, resource: string) => {
      unbindAttempt += 1;
      if (unbindAttempt === 1) {
        return firstUnbindDeferred.promise;
      }
      if (!resource.includes('expectedBindingRevision=4')) {
        throw new PublicApiError('http', 409, undefined, 'governance_revision_conflict');
      }
      return {};
    });
    const { api } = makeApi({
      effective: () => {
        effectiveCall += 1;
        if (effectiveCall === 1) {
          return effectivePolicy({
            governanceRevision: 10,
            binding: undefined,
            policy: undefined,
          });
        }
        if (effectiveCall === 2) return pre409BindLoad.promise; // in-flight before Bind 409
        if (effectiveCall === 3) {
          // post-409 background auto-refresh while Bind modal is open
          return effectivePolicy({
            governanceRevision: 11,
            binding: {
              apiKeyId: keyId,
              policyId,
              revision: 1,
              enabled: true,
              createdAtMs: 1000,
              updatedAtMs: 2500,
            },
          });
        }
        if (effectiveCall === 4) {
          // explicit gov-bind-refresh-btn click
          return effectivePolicy({
            governanceRevision: 12,
            binding: {
              apiKeyId: keyId,
              policyId,
              revision: 2,
              enabled: true,
              createdAtMs: 1000,
              updatedAtMs: 3000,
            },
          });
        }
        if (effectiveCall === 5) {
          // reload after Bind succeeds
          return effectivePolicy({
            governanceRevision: 13,
            binding: {
              apiKeyId: keyId,
              policyId: policyId2,
              revision: 3,
              enabled: true,
              createdAtMs: 1000,
              updatedAtMs: 4000,
            },
            policy: {
              id: policyId2,
              name: 'Backup policy',
              revision: 2,
              state: 'active',
              enforcement: 'soft',
              action: 'reject',
            },
          });
        }
        if (effectiveCall === 6) return pre409UnbindLoad.promise; // in-flight before Unbind 409
        if (effectiveCall === 7) {
          // post-409 background auto-refresh while Unbind modal is open
          return effectivePolicy({
            governanceRevision: 14,
            binding: {
              apiKeyId: keyId,
              policyId: policyId2,
              revision: 4,
              enabled: true,
              createdAtMs: 1000,
              updatedAtMs: 5000,
            },
            policy: {
              id: policyId2,
              name: 'Backup policy',
              revision: 2,
              state: 'active',
              enforcement: 'soft',
              action: 'reject',
            },
          });
        }
        return effectivePolicy({
          governanceRevision: 15,
          binding: {
            apiKeyId: keyId,
            policyId: policyId2,
            revision: 4,
            enabled: true,
            createdAtMs: 1000,
            updatedAtMs: 5500,
          },
          policy: {
            id: policyId2,
            name: 'Backup policy',
            revision: 2,
            state: 'active',
            enforcement: 'soft',
            action: 'reject',
          },
        });
      },
      bind,
      unbind,
    });

    const r = await mount(api, embeddedEnabled);

    // --- Bind 409 race ---
    await act(async () => buttonByTestId(r, 'gov-bind-policy-btn').props.onClick());
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    await act(async () =>
      buttonByTestId(r, 'gov-bind-policy-select').props.onChange({ target: { value: policyId2 } })
    );

    // Submit Bind first, then start background refresh while Bind is in flight, then reject Bind with 409.
    await act(async () => {
      void buttonByTestId(r, 'gov-bind-submit').props.onClick();
    });
    await act(async () => {
      docTarget.dispatchEvent(new Event('visibilitychange'));
    });
    await act(async () => {
      firstBindDeferred.reject(new PublicApiError('http', 409, undefined, 'governance_revision_conflict'));
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(allByTestId(r, 'gov-bind-conflict-prompt')).toHaveLength(1);
    expect(buttonByTestId(r, 'gov-bind-refresh-btn').props.disabled).toBe(false);
    // Pre-409 in-flight response resolves now -> MUST be discarded!
    await act(async () => {
      pre409BindLoad.resolve(effectivePolicy({ governanceRevision: 999 }));
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(buttonByTestId(r, 'gov-effective-revision').props.children).toBe(10);
    expect(allByTestId(r, 'gov-bind-conflict-prompt')).toHaveLength(1);

    // Post-409 background auto-refresh resolves -> neither clears conflict nor unlocks submit.
    await act(async () => {
      docTarget.dispatchEvent(new Event('visibilitychange'));
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(buttonByTestId(r, 'gov-effective-revision').props.children).toBe(11);
    expect(allByTestId(r, 'gov-bind-conflict-prompt')).toHaveLength(1);
    expect(allByTestId(r, 'gov-bind-reconfirm-btn')).toHaveLength(0);
    expect(buttonByTestId(r, 'gov-bind-submit').props.disabled).toBe(true);

    // Explicit gov-bind-refresh-btn + explicit gov-bind-reconfirm-btn required before retry.
    await act(async () => buttonByTestId(r, 'gov-bind-refresh-btn').props.onClick());
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(buttonByTestId(r, 'gov-effective-revision').props.children).toBe(12);
    expect(allByTestId(r, 'gov-bind-drift-banner')).toHaveLength(1);
    expect(buttonByTestId(r, 'gov-bind-submit').props.disabled).toBe(true);

    await act(async () => buttonByTestId(r, 'gov-bind-reconfirm-btn').props.onClick());
    expect(buttonByTestId(r, 'gov-bind-submit').props.disabled).toBe(false);
    await act(async () => buttonByTestId(r, 'gov-bind-submit').props.onClick());
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(bind).toHaveBeenLastCalledWith(keyId, {
      policyId: policyId2,
      enabled: true,
      expectedBindingRevision: 2,
      expectedPolicyId: policyId,
    });
    expect(allByTestId(r, 'gov-bind-modal')).toHaveLength(0);

    // --- Unbind 409 race ---
    await act(async () => buttonByTestId(r, 'gov-unbind-policy-btn').props.onClick());
    expect(allByTestId(r, 'gov-unbind-modal')).toHaveLength(1);

    // Submit Unbind first, then start background refresh while Unbind is in flight, then reject Unbind with 409.
    await act(async () => {
      void buttonByTestId(r, 'gov-unbind-confirm').props.onClick();
    });
    await act(async () => {
      docTarget.dispatchEvent(new Event('visibilitychange'));
    });
    await act(async () => {
      firstUnbindDeferred.reject(new PublicApiError('http', 409, undefined, 'governance_revision_conflict'));
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(allByTestId(r, 'gov-unbind-conflict-prompt')).toHaveLength(1);
    expect(buttonByTestId(r, 'gov-unbind-refresh-btn').props.disabled).toBe(false);
    // Pre-409 in-flight response discarded.
    await act(async () => {
      pre409UnbindLoad.resolve(effectivePolicy({ governanceRevision: 888 }));
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(buttonByTestId(r, 'gov-effective-revision').props.children).toBe(13);
    expect(allByTestId(r, 'gov-unbind-conflict-prompt')).toHaveLength(1);

    // Post-409 background refresh does not clear conflict or unlock submit.
    await act(async () => {
      docTarget.dispatchEvent(new Event('visibilitychange'));
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(buttonByTestId(r, 'gov-effective-revision').props.children).toBe(14);
    expect(allByTestId(r, 'gov-unbind-conflict-prompt')).toHaveLength(1);
    expect(allByTestId(r, 'gov-unbind-reconfirm-btn')).toHaveLength(0);
    expect(buttonByTestId(r, 'gov-unbind-confirm').props.disabled).toBe(true);

    // Explicit gov-unbind-refresh-btn + explicit gov-unbind-reconfirm-btn unlocks retry with rev=4.
    await act(async () => buttonByTestId(r, 'gov-unbind-refresh-btn').props.onClick());
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(buttonByTestId(r, 'gov-effective-revision').props.children).toBe(15);
    expect(allByTestId(r, 'gov-unbind-drift-banner')).toHaveLength(1);
    expect(buttonByTestId(r, 'gov-unbind-confirm').props.disabled).toBe(true);

    await act(async () => buttonByTestId(r, 'gov-unbind-reconfirm-btn').props.onClick());
    expect(buttonByTestId(r, 'gov-unbind-confirm').props.disabled).toBe(false);
    await act(async () => buttonByTestId(r, 'gov-unbind-confirm').props.onClick());
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(unbind).toHaveBeenLastCalledWith(
      keyId,
      'api-keys/' + keyId + '/policy?expectedBindingRevision=4&expectedPolicyId=' + policyId2
    );
    expect(allByTestId(r, 'gov-unbind-modal')).toHaveLength(0);
  });

  it('enforces key-identity guard, positive CAS unbind invariant, and double-click re-entry protection', async () => {
    const keyBId = 'e'.repeat(32);
    const bindDeferred = deferred<{
      apiKeyId: string;
      policyId: string;
      revision: number;
      enabled: boolean;
      createdAtMs: number;
      updatedAtMs: number;
    }>();
    const bind = vi.fn((_targetKeyId: string, _body: unknown) => bindDeferred.promise);
    const unbind = vi.fn(async (_targetKeyId: string, _resource: string) => ({}));

    let returnMismatchedKey = true;
    const { api } = makeApi({
      effective: (targetKeyId) => {
        if (targetKeyId === keyId && returnMismatchedKey) {
          return effectivePolicy({ apiKeyId: keyBId });
        }
        return effectivePolicy({
          apiKeyId: targetKeyId,
          binding: {
            apiKeyId: targetKeyId,
            policyId,
            revision: 7,
            enabled: true,
            createdAtMs: 1000,
            updatedAtMs: 2000,
          },
        });
      },
      bind,
      unbind,
    });
    const r = await mount(api, embeddedEnabled);

    // Mismatched effective.apiKeyId blocks openModal('bind' | 'unbind').
    await act(async () => buttonByTestId(r, 'gov-change-policy-btn').props.onClick());
    await act(async () => buttonByTestId(r, 'gov-unbind-policy-btn').props.onClick());
    expect(allByTestId(r, 'gov-bind-modal')).toHaveLength(0);
    expect(allByTestId(r, 'gov-unbind-modal')).toHaveLength(0);

    // Open Bind modal on Key A with matching effective, then switch keyRecord to Key B -> modal/intent reset cleanly.
    returnMismatchedKey = false;
    await act(async () => buttonByTestId(r, 'gov-effective-refresh-btn').props.onClick());
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    await act(async () => buttonByTestId(r, 'gov-change-policy-btn').props.onClick());
    expect(allByTestId(r, 'gov-bind-modal')).toHaveLength(1);

    await act(async () => {
      r.update(
        <KeyGovernancePanel
          api={api}
          keyRecord={{ ...keyRecord, id: keyBId, name: 'Key B' }}
          lang="en"
          capability={embeddedEnabled}
        />
      );
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(allByTestId(r, 'gov-bind-modal')).toHaveLength(0);

    // Double-click Bind on Key B only submits once targeting Key B.
    await act(async () => buttonByTestId(r, 'gov-change-policy-btn').props.onClick());
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    await act(async () =>
      buttonByTestId(r, 'gov-bind-policy-select').props.onChange({ target: { value: policyId2 } })
    );
    await act(async () => {
      const submit = buttonByTestId(r, 'gov-bind-submit');
      submit.props.onClick();
      submit.props.onClick();
    });
    expect(bind).toHaveBeenCalledTimes(1);
    expect(bind).toHaveBeenCalledWith(keyBId, {
      policyId: policyId2,
      enabled: true,
      expectedBindingRevision: 7,
      expectedPolicyId: policyId,
    });
    await act(async () => {
      bindDeferred.resolve({
        apiKeyId: keyBId,
        policyId: policyId2,
        revision: 8,
        enabled: true,
        createdAtMs: 1000,
        updatedAtMs: 3000,
      });
      await Promise.resolve();
      await Promise.resolve();
    });

    // Unbind on Key B always sends positive expectedBindingRevision and non-empty expectedPolicyId targeting Key B.
    await act(async () => buttonByTestId(r, 'gov-unbind-policy-btn').props.onClick());
    await act(async () => buttonByTestId(r, 'gov-unbind-confirm').props.onClick());
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(unbind).toHaveBeenCalledTimes(1);
    expect(unbind.mock.calls[0][0]).toBe(keyBId);
    expect(unbind.mock.calls[0][1]).toMatch(
      new RegExp(`^api-keys/${keyBId}/policy\\?expectedBindingRevision=[1-9]\\d*&expectedPolicyId=.+$`)
    );
  });

  // R1398-10: Unified canMutateBinding stale snapshot write guard.
  it('disables Change and Unbind on bound key stale snapshot, preserves diagnostics, and recovers on Retry without replaying writes', async () => {
    let failNext = false;
    const bind = vi.fn(async () => ({}));
    const unbind = vi.fn(async () => ({}));
    const { api } = makeApi({
      effective: () => {
        if (failNext) throw new PublicApiError('network');
        return effectivePolicy({ governanceRevision: 9 });
      },
      bind,
      unbind,
    });
    const r = await mount(api, embeddedEnabled);

    failNext = true;
    await act(async () => buttonByTestId(r, 'gov-effective-refresh-btn').props.onClick());
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(allByTestId(r, 'gov-effective-stale-banner')).toHaveLength(1);
    expect(allByTestId(r, 'gov-effective-header')).toHaveLength(1);
    expect(allByTestId(r, 'gov-effective-rules-table').length).toBeGreaterThanOrEqual(1);
    expect(buttonByTestId(r, 'gov-change-policy-btn').props.disabled).toBe(true);
    expect(buttonByTestId(r, 'gov-unbind-policy-btn').props.disabled).toBe(true);

    // Direct handler invocation must still refuse opening bind/unbind modals while stale.
    await act(async () => {
      buttonByTestId(r, 'gov-change-policy-btn').props.onClick();
      buttonByTestId(r, 'gov-unbind-policy-btn').props.onClick();
    });
    expect(allByTestId(r, 'gov-bind-modal')).toHaveLength(0);
    expect(allByTestId(r, 'gov-unbind-modal')).toHaveLength(0);

    failNext = false;
    await act(async () => buttonByTestId(r, 'gov-effective-retry-btn').props.onClick());
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(allByTestId(r, 'gov-effective-stale-banner')).toHaveLength(0);
    expect(buttonByTestId(r, 'gov-change-policy-btn').props.disabled).toBe(false);
    expect(buttonByTestId(r, 'gov-unbind-policy-btn').props.disabled).toBe(false);
    expect(bind).not.toHaveBeenCalled();
    expect(unbind).not.toHaveBeenCalled();
  });

  it('disables Bind Policy on unbound key stale snapshot and recovers on Retry without treating stale state as unbound', async () => {
    let failNext = false;
    const { api } = makeApi({
      effective: () => {
        if (failNext) throw new PublicApiError('network');
        return effectivePolicy({
          binding: undefined,
          policy: undefined,
          quotaRules: [],
          softHolds: [],
          sharedPools: [],
          recentDecisions: [],
        });
      },
    });
    const r = await mount(api, embeddedEnabled);
    expect(buttonByTestId(r, 'gov-bind-policy-btn').props.disabled).toBe(false);

    failNext = true;
    await act(async () => buttonByTestId(r, 'gov-effective-refresh-btn').props.onClick());
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(allByTestId(r, 'gov-effective-stale-banner')).toHaveLength(1);
    expect(buttonByTestId(r, 'gov-bind-policy-btn').props.disabled).toBe(true);
    await act(async () => buttonByTestId(r, 'gov-bind-policy-btn').props.onClick());
    expect(allByTestId(r, 'gov-bind-modal')).toHaveLength(0);

    failNext = false;
    await act(async () => buttonByTestId(r, 'gov-effective-retry-btn').props.onClick());
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(buttonByTestId(r, 'gov-bind-policy-btn').props.disabled).toBe(false);
  });

  it('blocks open Bind and Unbind modals on refresh failure and requires explicit re-confirm after Retry without auto-replay', async () => {
    const docTarget = new EventTarget();
    Object.defineProperty(docTarget, 'visibilityState', {
      get: () => 'visible',
      configurable: true,
    });
    vi.stubGlobal('document', docTarget);

    let failNext = false;
    const bind = vi.fn(async (targetKeyId: string, body: unknown) => {
      const req = body as { policyId: string };
      return {
        apiKeyId: targetKeyId,
        policyId: req.policyId,
        revision: 4,
        enabled: true,
        createdAtMs: 1000,
        updatedAtMs: 3000,
      };
    });
    const unbind = vi.fn(async () => ({}));
    const { api } = makeApi({
      effective: () => {
        if (failNext) throw new PublicApiError('network');
        return effectivePolicy();
      },
      bind,
      unbind,
    });
    const r = await mount(api, embeddedEnabled);

    // 1) Open Bind modal, then fail background refresh.
    await act(async () => buttonByTestId(r, 'gov-change-policy-btn').props.onClick());
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    await act(async () =>
      buttonByTestId(r, 'gov-bind-policy-select').props.onChange({ target: { value: policyId2 } })
    );

    failNext = true;
    await act(async () => {
      docTarget.dispatchEvent(new Event('visibilitychange'));
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(allByTestId(r, 'gov-bind-stale-banner')).toHaveLength(1);
    expect(buttonByTestId(r, 'gov-bind-submit').props.disabled).toBe(true);
    await act(async () => buttonByTestId(r, 'gov-bind-submit').props.onClick());
    expect(bind).not.toHaveBeenCalled();

    failNext = false;
    await act(async () => buttonByTestId(r, 'gov-bind-stale-retry-btn').props.onClick());
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(allByTestId(r, 'gov-bind-stale-banner')).toHaveLength(0);
    expect(allByTestId(r, 'gov-bind-drift-banner')).toHaveLength(1);
    expect(text(buttonByTestId(r, 'gov-bind-drift-banner'))).toContain(
      g('en', 'bindingStaleInvalidatedHelp')
    );
    expect(buttonByTestId(r, 'gov-bind-submit').props.disabled).toBe(true);
    expect(bind).not.toHaveBeenCalled();

    await act(async () => buttonByTestId(r, 'gov-bind-reconfirm-btn').props.onClick());
    expect(buttonByTestId(r, 'gov-bind-submit').props.disabled).toBe(false);
    expect(bind).not.toHaveBeenCalled();

    // Close Bind modal, open Unbind modal, and fail background refresh.
    await act(async () => {
      const cancel = r.root
        .findAllByType('button')
        .find((b) => text(b).includes(g('en', 'cancel')));
      cancel?.props.onClick();
    });

    await act(async () => buttonByTestId(r, 'gov-unbind-policy-btn').props.onClick());
    failNext = true;
    await act(async () => {
      docTarget.dispatchEvent(new Event('visibilitychange'));
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(allByTestId(r, 'gov-unbind-stale-banner')).toHaveLength(1);
    expect(buttonByTestId(r, 'gov-unbind-confirm').props.disabled).toBe(true);
    await act(async () => buttonByTestId(r, 'gov-unbind-confirm').props.onClick());
    expect(unbind).not.toHaveBeenCalled();

    failNext = false;
    await act(async () => buttonByTestId(r, 'gov-unbind-stale-retry-btn').props.onClick());
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(allByTestId(r, 'gov-unbind-stale-banner')).toHaveLength(0);
    expect(allByTestId(r, 'gov-unbind-drift-banner')).toHaveLength(1);
    expect(text(buttonByTestId(r, 'gov-unbind-drift-banner'))).toContain(
      g('en', 'bindingStaleInvalidatedHelp')
    );
    expect(buttonByTestId(r, 'gov-unbind-confirm').props.disabled).toBe(true);
    expect(unbind).not.toHaveBeenCalled();

    await act(async () => buttonByTestId(r, 'gov-unbind-reconfirm-btn').props.onClick());
    expect(buttonByTestId(r, 'gov-unbind-confirm').props.disabled).toBe(false);
    expect(unbind).not.toHaveBeenCalled();
  });

  // R1398-11: Decouple configuration eligibility from authoritative runtime enforcement status.
  it('decouples config eligibility from authoritative runtime enforcement status across lifecycle and pool combinations', async () => {
    // 1) Active Policy + Enabled Binding + enforcementStatus: disabled
    const { api: apiDisabled } = makeApi({
      effective: () =>
        effectivePolicy({
          enforcementStatus: 'disabled',
          binding: {
            apiKeyId: keyId,
            policyId,
            revision: 3,
            enabled: true,
            createdAtMs: 1000,
            updatedAtMs: 2000,
          },
          policy: {
            id: policyId,
            name: 'Team production',
            revision: 4,
            state: 'active',
            enforcement: 'soft',
            action: 'reject',
          },
        }),
    });
    let r = await mount(apiDisabled, embeddedEnabled);
    let execBadge = buttonByTestId(r, 'gov-binding-execution-state');
    let runtimeBadge = buttonByTestId(r, 'gov-binding-runtime-enforcement');
    expect(execBadge.props['data-tone']).toBe('info');
    expect(execBadge.props['data-eligibility']).toBe('eligible');
    expect(text(execBadge)).toContain(g('en', 'bindingExecutionActive'));
    expect(text(execBadge)).not.toContain('Participating in enforcement');
    expect(runtimeBadge.props['data-tone']).toBe('warning');
    expect(runtimeBadge.props['data-enforcement-status']).toBe('disabled');
    expect(text(runtimeBadge)).toContain(g('en', 'effectiveEnforcementDisabled'));
    await act(async () => r.unmount());
    renderer = null;

    // 2) Active Policy + Enabled Binding + enforcementStatus: pending
    const { api: apiPending } = makeApi({
      effective: () => effectivePolicy({ enforcementStatus: 'pending' }),
    });
    r = await mount(apiPending, embeddedEnabled);
    execBadge = buttonByTestId(r, 'gov-binding-execution-state');
    runtimeBadge = buttonByTestId(r, 'gov-binding-runtime-enforcement');
    expect(execBadge.props['data-tone']).toBe('info');
    expect(execBadge.props['data-eligibility']).toBe('eligible');
    expect(runtimeBadge.props['data-tone']).toBe('warning');
    expect(runtimeBadge.props['data-enforcement-status']).toBe('pending');
    expect(text(runtimeBadge)).toContain(g('en', 'effectiveEnforcementPending'));
    await act(async () => r.unmount());
    renderer = null;

    // 3a) Paused lifecycle + enforcementStatus: pending
    const { api: apiPaused } = makeApi({
      effective: () =>
        effectivePolicy({
          lifecycle: 'paused',
          paused: true,
          enforcementStatus: 'pending',
        }),
    });
    r = await mount(apiPaused, embeddedEnabled);
    expect(text(buttonByTestId(r, 'gov-lifecycle-badge'))).toBe(g('en', 'keyLifecyclePaused'));
    expect(buttonByTestId(r, 'gov-binding-execution-state').props['data-eligibility']).toBe('eligible');
    expect(text(buttonByTestId(r, 'gov-binding-runtime-enforcement'))).toContain(
      g('en', 'effectiveEnforcementPending')
    );
    await act(async () => r.unmount());
    renderer = null;

    // 3b) Expired lifecycle + unrecognized empty enforcementStatus -> Unknown (neutral)
    const { api: apiExpiredUnknown } = makeApi({
      effective: () =>
        effectivePolicy({
          lifecycle: 'expired',
          enforcementStatus: '' as unknown as EffectivePolicyView['enforcementStatus'],
        }),
    });
    r = await mount(apiExpiredUnknown, embeddedEnabled);
    expect(text(buttonByTestId(r, 'gov-lifecycle-badge'))).toBe(g('en', 'keyLifecycleExpired'));
    expect(buttonByTestId(r, 'gov-binding-execution-state').props['data-eligibility']).toBe('eligible');
    runtimeBadge = buttonByTestId(r, 'gov-binding-runtime-enforcement');
    expect(runtimeBadge.props['data-tone']).toBe('neutral');
    expect(runtimeBadge.props['data-enforcement-status']).toBe('unknown');
    expect(text(runtimeBadge)).toContain(g('en', 'effectiveEnforcementUnknown'));
    expect(text(runtimeBadge)).not.toContain(g('en', 'effectiveEnforcementPending'));
    expect(buttonByTestId(r, 'gov-effective-enforcement-status').props['data-tone']).toBe('neutral');
    expect(text(buttonByTestId(r, 'gov-effective-enforcement-status'))).toBe(
      g('en', 'effectiveEnforcementUnknown')
    );
    await act(async () => r.unmount());
    renderer = null;

    // 4) Active Policy + Disabled Binding + Active Shared Pool + enforcementStatus: disabled
    const { api: apiPoolsDisabled } = makeApi({
      effective: () =>
        effectivePolicy({
          enforcementStatus: 'disabled',
          binding: {
            apiKeyId: keyId,
            policyId,
            revision: 3,
            enabled: false,
            createdAtMs: 1000,
            updatedAtMs: 2000,
          },
          policy: {
            id: policyId,
            name: 'Team production',
            revision: 4,
            state: 'active',
            enforcement: 'soft',
            action: 'reject',
          },
          sharedPools: [
            {
              poolId,
              name: 'Shared pool',
              revision: 1,
              state: 'active',
              quotaRules: [],
            },
          ],
        }),
    });
    r = await mount(apiPoolsDisabled, embeddedEnabled);
    execBadge = buttonByTestId(r, 'gov-binding-execution-state');
    runtimeBadge = buttonByTestId(r, 'gov-binding-runtime-enforcement');
    const poolsNote = buttonByTestId(r, 'gov-binding-active-pools-note');
    expect(execBadge.props['data-tone']).toBe('warning');
    expect(execBadge.props['data-eligibility']).toBe('ineligible');
    expect(text(execBadge)).toContain(g('en', 'bindingExecutionInactiveBindingDisabled'));
    expect(text(poolsNote)).toBe(g('en', 'bindingExecutionActivePoolsNote'));
    expect(text(poolsNote).toLowerCase()).toContain('eligible');
    expect(text(poolsNote).toLowerCase()).toContain('runtime enforcement status');
    expect(runtimeBadge.props['data-tone']).toBe('warning');
    expect(runtimeBadge.props['data-enforcement-status']).toBe('disabled');
    expect(text(runtimeBadge)).toContain(g('en', 'effectiveEnforcementDisabled'));
  });

  it('provides 4-locale copy for all R1398 governance keys without raw-key fallback or misleading enforcement claims', () => {
    const keys = [
      'governanceSummaryUnavailable',
      'effectiveEvaluatedAt',
      'effectiveRefreshing',
      'effectiveStaleTitle',
      'effectiveStaleHelp',
      'effectiveEnforcementUnknown',
      'bindingPolicyStateLabel',
      'bindingStateLabel',
      'bindingStateEnabled',
      'bindingStateDisabled',
      'bindingExecutionLabel',
      'bindingExecutionActive',
      'bindingExecutionInactiveBindingDisabled',
      'bindingExecutionInactivePolicyDisabled',
      'bindingExecutionInactiveBothDisabled',
      'bindingExecutionActivePoolsNote',
      'bindingTargetLabel',
      'bindingDriftTitle',
      'bindingDriftHelp',
      'bindingDriftBaseline',
      'bindingDriftLatest',
      'bindingDriftUnbound',
      'bindingReconfirmAction',
      'bindingConflictReconfirmHelp',
      'bindingStaleInvalidatedHelp',
      'bindingUnbindAlreadyUnbound',
      'resetLifetime',
      'resetAwaitingFirstUse',
      'resetExecutionAnchorUnavailable',
      'resetObservedAnchorReference',
      'resetObservedUsageAnchor',
    ] as const;
    const misleadingActivePhrases: Record<string, string> = {
      en: 'Participating in enforcement',
      'zh-CN': '参与执行',
      'zh-TW': '參與執行',
      ru: 'Участвует в применении',
    };
    for (const lang of ['en', 'zh-CN', 'zh-TW', 'ru']) {
      for (const key of keys) {
        const value =
          key === 'resetObservedAnchorReference'
            ? g(lang, key, { time: '12:00' })
            : g(lang, key);
        expect(value.length).toBeGreaterThan(0);
        expect(value).not.toBe(key);
        if (lang === 'zh-TW' && key.startsWith('binding')) {
          expect(value).not.toContain('原則');
          expect(value).not.toContain('繫結');
        }
      }
      expect(g(lang, 'bindingExecutionActive')).not.toContain(misleadingActivePhrases[lang]);
      expect(g(lang, 'bindingExecutionActivePoolsNote')).not.toBe(
        'Active shared quota pools still apply independently.'
      );
    }
  });

  // R1398-R4 P2 #1, P2 #2, Low #3: Conflict modal dismissal, same-tick refresh guards, and page-level clearConflict resilience.
  it('clears resolved 409 conflict banners on modal close after reload, including unbind already-unbound', async () => {
    let currentEffective = effectivePolicy();
    const unbind = vi.fn(async () => {
      throw new PublicApiError('http', 409, undefined, 'governance_revision_conflict');
    });
    const { api } = makeApi({
      effective: () => currentEffective,
      unbind,
    });
    const r = await mount(api, embeddedEnabled);

    await act(async () => buttonByTestId(r, 'gov-unbind-policy-btn').props.onClick());
    currentEffective = effectivePolicy({
      binding: undefined,
      policy: undefined,
      quotaRules: [],
      softHolds: [],
      sharedPools: [],
      recentDecisions: [],
    });
    await act(async () => buttonByTestId(r, 'gov-unbind-confirm').props.onClick());
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(allByTestId(r, 'gov-unbind-conflict-prompt')).toHaveLength(1);

    await act(async () => buttonByTestId(r, 'gov-unbind-refresh-btn').props.onClick());
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(allByTestId(r, 'gov-unbind-already-unbound')).toHaveLength(1);
    expect(allByTestId(r, 'gov-unbind-error')).toHaveLength(0);

    await act(async () => {
      const cancel = r.root
        .findAllByType('button')
        .find((b) => text(b).includes(g('en', 'cancel')));
      cancel?.props.onClick();
    });
    expect(allByTestId(r, 'gov-unbind-modal')).toHaveLength(0);
    expect(allByTestId(r, 'gov-unbound-notice')).toHaveLength(1);
    expect(allByTestId(r, 'gov-conflict-prompt')).toHaveLength(0);
    expect(allByTestId(r, 'gov-action-error')).toHaveLength(0);
  });

  it('blocks same-tick openModal/submit while loadEffective is already in flight before React re-renders', async () => {
    const inFlightRefresh = deferred<EffectivePolicyView>();
    let calls = 0;
    const unbind = vi.fn(async () => ({}));
    const { api } = makeApi({
      effective: () => {
        calls += 1;
        if (calls === 1) return effectivePolicy();
        return inFlightRefresh.promise;
      },
      unbind,
    });
    const r = await mount(api, embeddedEnabled);

    // Start a refresh and invoke gov-unbind-policy-btn in the exact same tick before commit.
    const refreshClick = buttonByTestId(r, 'gov-effective-refresh-btn').props.onClick;
    const unbindOpenClick = buttonByTestId(r, 'gov-unbind-policy-btn').props.onClick;
    await act(async () => {
      refreshClick();
      unbindOpenClick();
    });
    expect(allByTestId(r, 'gov-unbind-modal')).toHaveLength(0);

    // Resolve refresh, open Unbind modal, then trigger refresh + confirm in the same tick.
    await act(async () => {
      inFlightRefresh.resolve(effectivePolicy());
      await Promise.resolve();
      await Promise.resolve();
    });
    await act(async () => buttonByTestId(r, 'gov-unbind-policy-btn').props.onClick());
    expect(allByTestId(r, 'gov-unbind-modal')).toHaveLength(1);

    const secondRefresh = deferred<EffectivePolicyView>();
    api.getKeyEffectivePolicy = vi.fn(() => secondRefresh.promise);
    const refreshClick2 = buttonByTestId(r, 'gov-effective-refresh-btn').props.onClick;
    const confirmClick = buttonByTestId(r, 'gov-unbind-confirm').props.onClick;
    await act(async () => {
      refreshClick2();
      confirmClick();
      await Promise.resolve();
    });
    expect(unbind).not.toHaveBeenCalled();
    await act(async () => {
      secondRefresh.resolve(effectivePolicy());
      await Promise.resolve();
    });
  });

  it('preserves page-level binding conflict across lifecycle modal cancel and clears it even if a background refresh supersedes conflict refresh', async () => {
    const explicitRefresh = deferred<EffectivePolicyView>();
    const backgroundRefresh = deferred<EffectivePolicyView>();
    let calls = 0;
    const bind = vi.fn(async () => {
      throw new PublicApiError('http', 409, undefined, 'governance_revision_conflict');
    });
    const { api } = makeApi({
      effective: () => {
        calls += 1;
        if (calls === 1) return effectivePolicy();
        if (calls === 2) return explicitRefresh.promise;
        return backgroundRefresh.promise;
      },
      bind,
    });
    const r = await mount(api, embeddedEnabled);

    // Trigger 409 and dismiss modal without reloading -> page-level conflict prompt persists.
    await act(async () => buttonByTestId(r, 'gov-change-policy-btn').props.onClick());
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    await act(async () =>
      buttonByTestId(r, 'gov-bind-policy-select').props.onChange({ target: { value: policyId2 } })
    );
    await act(async () => buttonByTestId(r, 'gov-bind-submit').props.onClick());
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    await act(async () => {
      const cancel = r.root
        .findAllByType('button')
        .find((b) => text(b).includes(g('en', 'cancel')));
      cancel?.props.onClick();
    });
    expect(allByTestId(r, 'gov-conflict-prompt')).toHaveLength(1);

    // Opening and cancelling Pause modal must not erase the unresolved binding conflict banner.
    await act(async () => buttonByTestId(r, 'gov-pause-btn').props.onClick());
    expect(allByTestId(r, 'gov-pause-modal')).toHaveLength(1);
    expect(allByTestId(r, 'gov-pause-error')).toHaveLength(0);
    await act(async () => {
      const cancel = r.root
        .findAllByType('button')
        .find((b) => text(b).includes(g('en', 'cancel')));
      cancel?.props.onClick();
    });
    expect(allByTestId(r, 'gov-conflict-prompt')).toHaveLength(1);

    // Click page-level conflict Refresh, then supersede it with a background refreshToken refresh.
    await act(async () => buttonByTestId(r, 'gov-conflict-refresh-btn').props.onClick());
    await act(async () => {
      r.update(
        <KeyGovernancePanel
          api={api}
          keyRecord={keyRecord}
          lang="en"
          capability={embeddedEnabled}
          active={true}
          refreshToken={1}
        />
      );
    });
    await act(async () => {
      explicitRefresh.resolve(effectivePolicy({ governanceRevision: 10 }));
      backgroundRefresh.resolve(effectivePolicy({ governanceRevision: 11 }));
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(allByTestId(r, 'gov-conflict-prompt')).toHaveLength(0);
    expect(allByTestId(r, 'gov-action-error')).toHaveLength(0);
  });

  it('Stage 5B-1: renders effective queue settings and cross-midnight schedule access summary', async () => {
    const { api } = makeApi({
      effective: () =>
        effectivePolicy({
          traffic: { rpm: 60, maxConcurrent: 4, queueMaxDepth: 24, queueTimeoutMs: 3500 },
          scheduleAccess: {
            ruleId: 'sc'.repeat(16),
            mode: 'allowlist',
            timezone: 'Asia/Shanghai',
            windows: [
              { days: [1, 2, 3, 4, 5], startMinute: 540, endMinute: 1080 },
              { days: [5], startMinute: 1320, endMinute: 360 },
            ],
          },
        }),
    });
    const r = await mount(api, embeddedEnabled);
    const trafficNode = r.root.findByProps({ 'data-testid': 'gov-traffic-summary' });
    expect(text(trafficNode)).toContain('24');
    expect(text(trafficNode)).toContain('3500');
    const scheduleNode = r.root.findByProps({ 'data-testid': 'gov-schedule-access' });
    expect(text(scheduleNode)).toContain('Asia/Shanghai');
    expect(text(scheduleNode)).toContain('09:00–18:00');
    expect(text(scheduleNode)).toContain('22:00–06:00');
    expect(allByTestId(r, 'gov-schedule-cross-midnight-1')).toHaveLength(1);
  });
});
