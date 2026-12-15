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
  effective?: () => EffectivePolicyView;
  listPolicies?: () => PolicyView[];
  bind?: (keyId: string, request: unknown) => unknown;
  unbind?: (keyId: string, query: string) => unknown;
  pause?: (keyId: string) => unknown;
  resume?: (keyId: string) => unknown;
  expiry?: (keyId: string, body: unknown) => unknown;
};

function makeApi(handlers: Handlers = {}) {
  const getResources: string[] = [];
  const get = vi.fn(async (resource: string) => {
    getResources.push(resource);
    if (resource === 'api-keys/' + keyId + '/effective-policy') {
      return handlers.effective ? handlers.effective() : effectivePolicy();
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
    if (resource === 'api-keys/' + keyId + '/policy') {
      return {
        binding: handlers.bind ? await handlers.bind(keyId, body) : { ok: true },
        enforcementStatus: 'pending',
      };
    }
    return {};
  });
  const del = vi.fn(async (resource: string) => {
    if (resource.startsWith('api-keys/' + keyId + '/policy')) {
      return handlers.unbind ? handlers.unbind(keyId, resource) : {};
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
    setFullWebLanguage('en');
  });

  async function mount(
    api: GovernanceApi,
    capability: GovernanceCapabilityState,
    extra: { onKeyUpdated?: () => void; onNavigateToPolicies?: () => void } = {}
  ) {
    await act(async () => {
      renderer = create(
        <KeyGovernancePanel
          api={api}
          keyRecord={keyRecord}
          lang="en"
          capability={capability}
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

  function buttonByTestId(r: ReactTestRenderer, testId: string) {
    return r.root.findAll((node) => node.props['data-testid'] === testId)[0];
  }
  function allByTestId(r: ReactTestRenderer, testId: string) {
    return r.root.findAll((node) => node.props['data-testid'] === testId);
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
});
