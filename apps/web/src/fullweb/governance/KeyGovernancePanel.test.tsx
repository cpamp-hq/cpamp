// Governance v2 KeyGovernancePanel contract tests.
// Covers capability gating, the effective-policy view, all five Drawer-native
// SubViews (never stacked modals), CAS preconditions, drift reconfirmation,
// conflict vs retired-key handling, and refresh race protections.
import { act, create, type ReactTestInstance, type ReactTestRenderer } from 'react-test-renderer';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { KeyGovernancePanel } from './KeyGovernancePanel';
import { Select } from '@/components/ui/Select';
import {
  createGovernanceApi,
  type EffectivePolicyView,
  type GovernanceApi,
  type PolicyView,
} from '../governanceApi';
import type { GovernanceCapabilityState } from '../governanceApi';
import { PublicApiError, type FullWebCredential, type PublicApiClient } from '../publicApi';
import { governanceText as g } from '../../i18n/governanceWorkspace';
import { formatTimestampCompact } from './governanceIntent';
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
      onRetryCapability?: () => void;
      onNavigateToPolicies?: (query?: string) => void;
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
          onRetryCapability={extra.onRetryCapability}
          onNavigateToPolicies={extra.onNavigateToPolicies}
        />
      );
    });
    return renderer!;
  }

  function text(node: ReactTestInstance): string {
    const walk = (child: ReactTestInstance | string | null | undefined): string => {
      if (child === null || child === undefined) return '';
      if (typeof child === 'string') return child;
      const children = Array.isArray(child.children) ? child.children : [];
      return children.map(walk).join(' ');
    };
    return node.children.map(walk).join(' ').replace(/\s+/g, ' ').trim();
  }

  function allByTestId(r: ReactTestRenderer, testId: string) {
    return r.root.findAll(
      (node) => typeof node.type === 'string' && node.props['data-testid'] === testId
    );
  }

  function byTestId(r: ReactTestRenderer, testId: string) {
    return allByTestId(r, testId)[0];
  }

  function buttonByTestId(r: ReactTestRenderer, testId: string) {
    return allByTestId(r, testId)[0];
  }

  /** First matching node (data-testid), regardless of host or composite type. */
  function nodeByTestId(r: ReactTestRenderer, testId: string): ReactTestInstance {
    const all = r.root.findAll((node) => node.props['data-testid'] === testId);
    expect(all.length).toBeGreaterThan(0);
    return all[0];
  }

  function panelText(r: ReactTestRenderer): string {
    return JSON.stringify(r.toJSON());
  }

  async function flush() {
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
      await Promise.resolve();
    });
  }

  async function clickCancel(r: ReactTestRenderer) {
    const cancel = r.root
      .findAllByType('button')
      .find((node) => text(node).trim() === g('en', 'cancel'));
    expect(cancel).toBeTruthy();
    await act(async () => cancel!.props.onClick());
  }

  async function openBind(r: ReactTestRenderer, testId: 'key-gov-bind-btn' | 'key-gov-change-policy-btn' = 'key-gov-bind-btn') {
    await act(async () => buttonByTestId(r, testId).props.onClick());
    await flush();
  }

  /** Select a policy inside the Bind SubView by invoking Select's onChange. */
  async function selectBindPolicy(r: ReactTestRenderer, value: string) {
    const select = r.root.findByType(Select);
    await act(async () => select.props.onChange(value));
  }

  describe('capability gating', () => {
    it('renders external_unsupported as a notice with zero write buttons and zero API calls', async () => {
      const { api, getResources, post, put, del } = makeApi();
      const r = await mount(api, externalUnsupported);

      expect(byTestId(r, 'key-governance-panel').props['data-capability']).toBe('external_unsupported');
      const notice = byTestId(r, 'key-gov-external-unsupported');
      expect(notice).toBeTruthy();
      expect(text(notice)).toContain(g('en', 'statusExternalUnsupported'));

      expect(getResources).toHaveLength(0);
      expect(post).not.toHaveBeenCalled();
      expect(put).not.toHaveBeenCalled();
      expect(del).not.toHaveBeenCalled();

      for (const id of ['key-gov-bind-btn', 'key-gov-expiry-btn', 'key-gov-pause-btn', 'key-gov-unbind-btn']) {
        expect(allByTestId(r, id)).toHaveLength(0);
      }
    });

    it('renders loading / incomplete / error capability states without calling the API', async () => {
      const { api, getResources } = makeApi();
      const loading: GovernanceCapabilityState = { kind: 'loading' };
      let r = await mount(api, loading);
      expect(byTestId(r, 'key-governance-panel').props['data-capability']).toBe('loading');
      expect(getResources).toHaveLength(0);
      await act(async () => r.unmount());
      renderer = null;

      const incomplete: GovernanceCapabilityState = {
        kind: 'incomplete',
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
      r = await mount(api, incomplete);
      expect(byTestId(r, 'key-gov-incomplete')).toBeTruthy();
      expect(getResources).toHaveLength(0);
      await act(async () => r.unmount());
      renderer = null;

      const errored: GovernanceCapabilityState = {
        kind: 'error',
        error: new PublicApiError('network'),
      };
      r = await mount(api, errored);
      expect(text(byTestId(r, 'key-gov-error'))).toContain(g('en', 'errorNetwork'));
      expect(getResources).toHaveLength(0);
    });

    it('prefers onRetryCapability over onKeyUpdated on incomplete and error capability actions', async () => {
      const { api } = makeApi();
      const onKeyUpdated = vi.fn();
      const onRetryCapability = vi.fn();

      const incomplete: GovernanceCapabilityState = {
        kind: 'incomplete',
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
      let r = await mount(api, incomplete, { onKeyUpdated, onRetryCapability });
      await act(async () => buttonByTestId(r, 'key-gov-incomplete-refresh-btn').props.onClick());
      expect(onRetryCapability).toHaveBeenCalledTimes(1);
      expect(onKeyUpdated).not.toHaveBeenCalled();
      await act(async () => r.unmount());
      renderer = null;

      const errored: GovernanceCapabilityState = {
        kind: 'error',
        error: new PublicApiError('network'),
      };
      r = await mount(api, errored, { onKeyUpdated, onRetryCapability });
      await act(async () => buttonByTestId(r, 'key-gov-error-retry-btn').props.onClick());
      expect(onRetryCapability).toHaveBeenCalledTimes(2);
      expect(onKeyUpdated).not.toHaveBeenCalled();
    });

    it('renders embedded_disabled as read-only: loads effective policy for inspection and disables all writes', async () => {
      const { api, getResources } = makeApi();
      const r = await mount(api, embeddedDisabled, { onNavigateToPolicies: () => {} });

      expect(byTestId(r, 'key-governance-panel').props['data-capability']).toBe('embedded_disabled');
      expect(getResources).toContain('api-keys/' + keyId + '/effective-policy');
      expect(byTestId(r, 'key-gov-readonly-notice')).toBeTruthy();

      expect(text(byTestId(r, 'key-gov-effective-status'))).toBe(g('en', 'uxKeyEffectiveReadOnly'));
      expect(text(nodeByTestId(r, 'key-gov-bound-policy-link'))).toContain('Team production');

      expect(buttonByTestId(r, 'key-gov-bind-btn').props.disabled).toBe(true);
      expect(buttonByTestId(r, 'key-gov-expiry-btn').props.disabled).toBe(true);
      expect(buttonByTestId(r, 'key-gov-pause-btn').props.disabled).toBe(true);
      expect(buttonByTestId(r, 'key-gov-unbind-btn').props.disabled).toBe(true);

      await act(async () => buttonByTestId(r, 'key-gov-pause-btn').props.onClick());
      expect(allByTestId(r, 'key-gov-pause-subview')).toHaveLength(0);
    });
  });

  describe('effective policy view', () => {
    it('renders the status card: single status pill, bound-policy deep link, lifecycle and quota progress bars', async () => {
      const onNavigateToPolicies = vi.fn();
      const { api } = makeApi();
      const r = await mount(api, embeddedEnabled, { onNavigateToPolicies });

      expect(allByTestId(r, 'key-gov-effective-status')).toHaveLength(1);
      expect(text(byTestId(r, 'key-gov-effective-status'))).toBe(g('en', 'uxKeyEffectivePending'));
      expect(text(byTestId(r, 'key-gov-pending-notice'))).toContain(
        g('en', 'uxKeyEffectivePendingDetail')
      );
      expect(text(byTestId(r, 'key-gov-lifecycle-pill'))).toBe(g('en', 'keyLifecycleActive'));

      const link = nodeByTestId(r, 'key-gov-bound-policy-link');
      expect(text(link)).toContain('Team production');
      await act(async () => link.props.onClick());
      expect(onNavigateToPolicies).toHaveBeenCalledWith(
        `?tab=policies&policy=${encodeURIComponent(policyId)}`
      );

      await act(async () => buttonByTestId(r, 'gov-open-policies-btn').props.onClick());
      expect(onNavigateToPolicies).toHaveBeenLastCalledWith();

      const bars = r.root.findAll(
        (node) => typeof node.type === 'string' && node.props.role === 'progressbar'
      );
      // 4 policy quota rules + 1 shared pool rule.
      expect(bars.length).toBe(5);
      for (const bar of bars) {
        expect(bar.props['aria-valuemin']).toBe(0);
        expect(typeof bar.props['aria-valuemax']).toBe('number');
      }
      // The third policy rule is a cost rule with no `used` counter yet: its
      // progressbar stays indeterminate instead of rendering a numeric 0.
      const indeterminate = bars.filter((bar) => bar.props['aria-valuenow'] === undefined);
      expect(indeterminate).toHaveLength(1);
      for (const bar of bars.filter((candidate) => candidate !== indeterminate[0])) {
        expect(typeof bar.props['aria-valuenow']).toBe('number');
      }
      const expectedProgressLabels = [
        g('en', 'uxQuotaProgressLabel', { metric: g('en', 'metricRequest') }),
        g('en', 'uxQuotaProgressLabel', { metric: g('en', 'metricToken') }),
        g('en', 'uxQuotaProgressLabel', { metric: g('en', 'metricCost') }),
        g('en', 'uxQuotaProgressLabel', { metric: g('en', 'metricRequest') }),
        g('en', 'uxQuotaProgressLabel', { metric: g('en', 'metricRequest') }),
      ];
      expect(bars.map((bar) => bar.props['aria-label'])).toEqual(expectedProgressLabels);
      expect(panelText(r)).toContain('12 / 1,000');
      expect(panelText(r)).toContain('988 remaining');
      expect(panelText(r)).toContain(g('en', 'softHoldStateBlocked'));
      expect(panelText(r)).toContain(g('en', 'softHoldResumesAt'));
    });

    it('renders shared pools with pool deep links and pool quota rules', async () => {
      const onNavigateToPolicies = vi.fn();
      const { api } = makeApi();
      const r = await mount(api, embeddedEnabled, { onNavigateToPolicies });

      expect(byTestId(r, 'key-gov-pools-card')).toBeTruthy();
      expect(byTestId(r, 'key-gov-pool-' + poolId + '-rule-0')).toBeTruthy();
      expect(panelText(r)).toContain('Shared team pool');

      const openPool = byTestId(r, 'key-gov-open-pool-' + poolId);
      await act(async () => openPool.props.onClick());
      expect(onNavigateToPolicies).toHaveBeenCalledWith(`?tab=pools&pool=${encodeURIComponent(poolId)}`);
    });

    it('collapses diagnostics by default and expands to reveal watermark, revisions, coverage caveat and localized decisions', async () => {
      const { api } = makeApi();
      const r = await mount(api, embeddedEnabled);

      const toggle = byTestId(r, 'key-gov-diagnostics-toggle');
      expect(toggle).toBeTruthy();
      expect(byTestId(r, 'key-gov-diagnostics-toggle-panel').props.hidden).toBe(true);
      expect(allByTestId(r, 'gov-watermark-badge')).toHaveLength(0);
      expect(allByTestId(r, 'gov-decisions-table')).toHaveLength(0);
      expect(text(toggle)).toContain(g('en', 'uxKeySectionDiagTitle'));
      expect(text(toggle)).toContain(g('en', 'uxKeyDiagHealthySummary', { count: 1 }));

      const trigger = byTestId(r, 'key-gov-diagnostics-toggle-trigger');
      expect(trigger.props['aria-expanded']).toBe(false);
      await act(async () => trigger.props.onClick());
      expect(byTestId(r, 'key-gov-diagnostics-toggle-trigger').props['aria-expanded']).toBe(true);

      const watermark = byTestId(r, 'gov-watermark-badge');
      expect(text(watermark)).toContain(g('en', 'watermarkCurrent'));
      expect(panelText(r)).toContain(
        `${g('en', 'watermarkMaxLag')}: ${g('en', 'durationMinuteOne')}`
      );

      expect(text(byTestId(r, 'gov-effective-revision'))).toBe('7');
      expect(text(byTestId(r, 'gov-effective-restore-epoch'))).toBe('2');
      expect(text(byTestId(r, 'gov-effective-enforcement-status'))).toBe(
        g('en', 'effectiveEnforcementPending')
      );
      expect(byTestId(r, 'gov-effective-evaluated-at')).toBeTruthy();

      const expanded = panelText(r);
      expect(expanded).toContain(g('en', 'coverageIncomplete'));
      expect(expanded).toContain(g('en', 'enforcementHardDurabilityRuntimeLocalRestartCaveat'));
      expect(expanded).toContain(g('en', 'enforcementSoftOvershootRisk'));

      expect(byTestId(r, 'gov-decisions-table')).toBeTruthy();
      const decisionRow = text(byTestId(r, 'gov-decision-dec-1'));
      expect(decisionRow).toContain(g('en', 'uxDecisionOutcomeNotify'));
      expect(decisionRow).toContain(g('en', 'uxDecisionReasonQuotaExceeded'));
      expect(decisionRow).toContain(g('en', 'metricToken'));
    });

    it('shows localized empty-decisions state when there are no recent decisions', async () => {
      const { api } = makeApi({
        effective: () =>
          effectivePolicy({
            recentDecisions: [],
            softHolds: [],
            sharedPools: [],
            quotaRules: [],
            modelAccess: undefined,
            ipAccess: undefined,
            endpointAccess: undefined,
            traffic: undefined,
          }),
      });
      const r = await mount(api, embeddedEnabled);
      await act(async () => byTestId(r, 'key-gov-diagnostics-toggle-trigger').props.onClick());
      expect(text(byTestId(r, 'gov-decisions-empty'))).toContain(g('en', 'effectiveNoDecisions'));
    });

    it('renders an unbound key with the unbound status, Bind Policy action and no-active-limits notice', async () => {
      const { api } = makeApi({
        effective: () =>
          effectivePolicy({
            binding: undefined,
            policy: undefined,
            quotaRules: [],
            softHolds: [],
            sharedPools: [],
            modelAccess: undefined,
            ipAccess: undefined,
            endpointAccess: undefined,
            traffic: undefined,
            recentDecisions: [],
          }),
      });
      const r = await mount(api, embeddedEnabled);

      expect(text(byTestId(r, 'key-gov-effective-status'))).toBe(g('en', 'uxKeyEffectiveUnbound'));
      expect(panelText(r)).toContain(g('en', 'uxKeyEffectiveUnbound'));
      const bindBtn = buttonByTestId(r, 'key-gov-bind-btn');
      expect(text(bindBtn)).toContain(g('en', 'uxKeyActionBind'));
      expect(bindBtn.props.disabled).toBe(false);
      expect(allByTestId(r, 'key-gov-unbind-btn')).toHaveLength(0);
      expect(text(byTestId(r, 'key-gov-no-limits'))).toContain(g('en', 'uxKeyNoActiveLimits'));
      expect(byTestId(r, 'key-gov-limits-card')).toBeTruthy();
    });
  });

  describe('Drawer SubViews', () => {
    it('opens Pause / Resume SubViews (never modals), confirms writes, refreshes and returns via Back without writing', async () => {
      const onKeyUpdated = vi.fn();
      const pause = vi.fn(async (_keyId: string) => ({ ok: true }));
      const resume = vi.fn(async (_keyId: string) => ({ ok: true }));
      let current = effectivePolicy({ lifecycle: 'active' });
      const { api, getResources } = makeApi({ effective: () => current, pause, resume });
      const r = await mount(api, embeddedEnabled, { onKeyUpdated });

      const effectiveCalls = () =>
        getResources.filter((res) => res === 'api-keys/' + keyId + '/effective-policy').length;
      expect(effectiveCalls()).toBe(1);

      // Pause: Back returns cleanly without writing.
      await act(async () => buttonByTestId(r, 'key-gov-pause-btn').props.onClick());
      expect(allByTestId(r, 'key-gov-pause-subview')).toHaveLength(1);
      expect(allByTestId(r, 'key-gov-status-card')).toHaveLength(0);
      expect(allByTestId(r, 'mock-modal')).toHaveLength(0);
      await clickCancel(r);
      expect(allByTestId(r, 'key-gov-pause-subview')).toHaveLength(0);
      expect(allByTestId(r, 'key-gov-status-card')).toHaveLength(1);
      expect(pause).not.toHaveBeenCalled();

      // Pause: confirm writes, notifies, refreshes effective policy.
      await act(async () => buttonByTestId(r, 'key-gov-pause-btn').props.onClick());
      expect(allByTestId(r, 'mock-modal')).toHaveLength(0);
      await act(async () => buttonByTestId(r, 'key-gov-pause-confirm').props.onClick());
      await flush();
      expect(pause).toHaveBeenCalledWith(keyId);
      expect(onKeyUpdated).toHaveBeenCalledTimes(1);
      expect(effectiveCalls()).toBe(2);
      expect(allByTestId(r, 'key-gov-pause-subview')).toHaveLength(0);

      // Resume SubView appears once the refreshed snapshot is paused.
      current = effectivePolicy({ lifecycle: 'paused', paused: true });
      await act(async () => buttonByTestId(r, 'gov-effective-refresh-btn').props.onClick());
      await flush();
      expect(allByTestId(r, 'key-gov-pause-btn')).toHaveLength(0);
      await act(async () => buttonByTestId(r, 'key-gov-resume-btn').props.onClick());
      expect(allByTestId(r, 'key-gov-resume-subview')).toHaveLength(1);
      expect(allByTestId(r, 'mock-modal')).toHaveLength(0);
      await act(async () => buttonByTestId(r, 'key-gov-resume-confirm').props.onClick());
      await flush();
      expect(resume).toHaveBeenCalledWith(keyId);
      expect(onKeyUpdated).toHaveBeenCalledTimes(2);
      expect(allByTestId(r, 'key-gov-resume-subview')).toHaveLength(0);
    });

    it('sets expiry via presets (7d / 30d / custom datetime) and clears via never (expiresAtMs = 0)', async () => {
      const expiry = vi.fn(async (_keyId: string, _body: unknown) => ({ ok: true }));
      const { api } = makeApi({ expiry });
      const r = await mount(api, embeddedEnabled);

      // 7d preset (default for a key without a current expiry). The SubView pins
      // `nowRefMs` when it opens, so compare against a window around that open.
      const openBefore = Date.now();
      await act(async () => buttonByTestId(r, 'key-gov-expiry-btn').props.onClick());
      const openAfter = Date.now();
      expect(allByTestId(r, 'key-gov-expiry-subview')).toHaveLength(1);
      expect(allByTestId(r, 'mock-modal')).toHaveLength(0);
      await act(async () => buttonByTestId(r, 'key-gov-expiry-submit').props.onClick());
      await flush();
      expect(expiry).toHaveBeenCalledTimes(1);
      const first = (expiry.mock.calls[0][1] as { expiresAtMs: number }).expiresAtMs;
      expect(first).toBeGreaterThanOrEqual(openBefore + 7 * 86_400_000);
      expect(first).toBeLessThanOrEqual(openAfter + 7 * 86_400_000);

      // 30d preset (handlePresetChange refreshes the reference clock).
      await act(async () => buttonByTestId(r, 'key-gov-expiry-btn').props.onClick());
      const open30Before = Date.now();
      await act(async () => buttonByTestId(r, 'key-gov-expiry-preset-30d').props.onClick());
      const open30After = Date.now();
      await act(async () => buttonByTestId(r, 'key-gov-expiry-submit').props.onClick());
      await flush();
      const second = (expiry.mock.calls[1][1] as { expiresAtMs: number }).expiresAtMs;
      expect(second).toBeGreaterThanOrEqual(open30Before + 30 * 86_400_000);
      expect(second).toBeLessThanOrEqual(open30After + 30 * 86_400_000);

      // Custom datetime-local value.
      await act(async () => buttonByTestId(r, 'key-gov-expiry-btn').props.onClick());
      await act(async () => buttonByTestId(r, 'key-gov-expiry-preset-custom').props.onClick());
      const input = byTestId(r, 'key-gov-expiry-input');
      expect(input.props.type).toBe('datetime-local');
      await act(async () => input.props.onChange({ target: { value: '2030-01-01T00:00' } }));
      await act(async () => buttonByTestId(r, 'key-gov-expiry-submit').props.onClick());
      await flush();
      expect(expiry).toHaveBeenLastCalledWith(keyId, {
        expiresAtMs: new Date('2030-01-01T00:00').getTime(),
      });

      // Never preset clears the expiry (0).
      await act(async () => buttonByTestId(r, 'key-gov-expiry-btn').props.onClick());
      await act(async () => buttonByTestId(r, 'key-gov-expiry-preset-never').props.onClick());
      expect(text(byTestId(r, 'key-gov-expiry-subview'))).toContain(g('en', 'neverExpires'));
      await act(async () => buttonByTestId(r, 'key-gov-expiry-submit').props.onClick());
      await flush();
      expect(expiry).toHaveBeenLastCalledWith(keyId, { expiresAtMs: 0 });
    });

    it('warns about a past custom expiry date but still allows submission', async () => {
      const expiry = vi.fn(async (_keyId: string, _body: unknown) => ({ ok: true }));
      const { api } = makeApi({ expiry });
      const r = await mount(api, embeddedEnabled);

      await act(async () => buttonByTestId(r, 'key-gov-expiry-btn').props.onClick());
      await act(async () => buttonByTestId(r, 'key-gov-expiry-preset-custom').props.onClick());
      await act(async () =>
        byTestId(r, 'key-gov-expiry-input').props.onChange({
          target: { value: '2000-01-01T00:00' },
        })
      );
      const warning = byTestId(r, 'key-gov-expiry-past-warning');
      expect(text(warning)).toContain(g('en', 'keyExpiryPastWarning'));
      expect(buttonByTestId(r, 'key-gov-expiry-submit').props.disabled).toBe(false);

      await act(async () => buttonByTestId(r, 'key-gov-expiry-submit').props.onClick());
      await flush();
      expect(expiry).toHaveBeenCalledWith(keyId, {
        expiresAtMs: new Date('2000-01-01T00:00').getTime(),
      });
    });

    it('rejects a calendar-impossible custom expiry date instead of rolling it over', async () => {
      const expiry = vi.fn(async (_keyId: string, _body: unknown) => ({ ok: true }));
      const { api } = makeApi({ expiry });
      const r = await mount(api, embeddedEnabled);

      await act(async () => buttonByTestId(r, 'key-gov-expiry-btn').props.onClick());
      await act(async () => buttonByTestId(r, 'key-gov-expiry-preset-custom').props.onClick());
      await act(async () =>
        byTestId(r, 'key-gov-expiry-input').props.onChange({
          target: { value: '2026-02-30T12:00' },
        })
      );
      // The strict parser refuses Feb 30; submit stays disabled and no write is attempted.
      expect(buttonByTestId(r, 'key-gov-expiry-submit').props.disabled).toBe(true);
      await act(async () => buttonByTestId(r, 'key-gov-expiry-submit').props.onClick());
      await flush();
      expect(expiry).not.toHaveBeenCalled();
      expect(panelText(r)).not.toContain(String(new Date('2026-03-02T12:00').getTime()));
    });

    it('re-enables a bound policy whose binding is disabled while keeping the policy preselected', async () => {
      const bind = vi.fn(async (_keyId: string, _body: unknown) => ({
        apiKeyId: keyId,
        policyId,
        revision: 4,
        enabled: true,
        createdAtMs: 1000,
        updatedAtMs: 3000,
      }));
      const { api } = makeApi({
        effective: () =>
          effectivePolicy({
            binding: {
              apiKeyId: keyId,
              policyId,
              revision: 3,
              enabled: false,
              createdAtMs: 1000,
              updatedAtMs: 2000,
            },
          }),
        bind,
      });
      const r = await mount(api, embeddedEnabled);

      await openBind(r, 'key-gov-bind-btn');
      expect(allByTestId(r, 'key-gov-bind-subview')).toHaveLength(1);
      // The current policy is preselected; the inactive binding still allows a submit.
      const select = r.root.findByType(Select);
      expect(select.props.value).toBe(policyId);
      const submit = buttonByTestId(r, 'key-gov-bind-submit');
      expect(submit.props.disabled).toBe(false);

      await act(async () => submit.props.onClick());
      await flush();
      expect(bind).toHaveBeenCalledTimes(1);
      expect(bind).toHaveBeenCalledWith(keyId, {
        policyId,
        enabled: true,
        expectedBindingRevision: 3,
        expectedPolicyId: policyId,
      });
      expect(allByTestId(r, 'key-gov-bind-subview')).toHaveLength(0);
    });

    it('binds an unbound key with expectedBindingRevision 0 and omits expectedPolicyId', async () => {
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
      const { api, getResources } = makeApi({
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
                modelAccess: undefined,
                ipAccess: undefined,
                endpointAccess: undefined,
                traffic: undefined,
                recentDecisions: [],
              }),
        bind,
      });
      const r = await mount(api, embeddedEnabled, { onNavigateToPolicies: () => {} });

      await openBind(r, 'key-gov-bind-btn');
      expect(allByTestId(r, 'key-gov-bind-subview')).toHaveLength(1);
      expect(allByTestId(r, 'mock-modal')).toHaveLength(0);
      expect(getResources).toContain('cpamp/governance/policies');

      await selectBindPolicy(r, policyId2);
      await act(async () => buttonByTestId(r, 'key-gov-bind-submit').props.onClick());
      await flush();

      expect(bind).toHaveBeenCalledTimes(1);
      expect(bind).toHaveBeenCalledWith(keyId, {
        policyId: policyId2,
        enabled: true,
        expectedBindingRevision: 0,
      });
      expect('expectedPolicyId' in (bind.mock.calls[0][1] as Record<string, unknown>)).toBe(false);
      expect(allByTestId(r, 'key-gov-bind-subview')).toHaveLength(0);
      expect(text(nodeByTestId(r, 'key-gov-bound-policy-link'))).toContain('Backup policy');
    });

    it('switches a bound policy with positive expectedBindingRevision and expectedPolicyId', async () => {
      const bind = vi.fn(async (_keyId: string, _body: unknown) => ({
        apiKeyId: keyId,
        policyId: policyId2,
        revision: 4,
        enabled: true,
        createdAtMs: 1000,
        updatedAtMs: 3000,
      }));
      const { api } = makeApi({ bind });
      const r = await mount(api, embeddedEnabled);

      await openBind(r, 'key-gov-bind-btn');
      expect(allByTestId(r, 'key-gov-bind-subview')).toHaveLength(1);
      // Submit is disabled until the selection actually changes.
      expect(buttonByTestId(r, 'key-gov-bind-submit').props.disabled).toBe(true);

      await selectBindPolicy(r, policyId2);
      await act(async () => buttonByTestId(r, 'key-gov-bind-submit').props.onClick());
      await flush();

      expect(bind).toHaveBeenCalledTimes(1);
      expect(bind).toHaveBeenCalledWith(keyId, {
        policyId: policyId2,
        enabled: true,
        expectedBindingRevision: 3,
        expectedPolicyId: policyId,
      });
    });

    it('requires and sends both expectedBindingRevision and expectedPolicyId on Unbind', async () => {
      const unbind = vi.fn(async (_keyId: string, _resource: string) => ({}));
      const { api } = makeApi({ unbind });
      const r = await mount(api, embeddedEnabled);

      await act(async () => buttonByTestId(r, 'key-gov-unbind-btn').props.onClick());
      expect(allByTestId(r, 'key-gov-unbind-subview')).toHaveLength(1);
      expect(allByTestId(r, 'mock-modal')).toHaveLength(0);
      const target = text(byTestId(r, 'key-gov-unbind-target'));
      expect(target).toContain('Team production');
      expect(target).toContain(g('en', 'revisionShort', { revision: 3 }));

      await act(async () => buttonByTestId(r, 'key-gov-unbind-submit').props.onClick());
      await flush();
      expect(unbind).toHaveBeenCalledTimes(1);
      expect(unbind.mock.calls[0][1]).toBe(
        'api-keys/' + keyId + '/policy?expectedBindingRevision=3&expectedPolicyId=' + policyId
      );
      expect(allByTestId(r, 'key-gov-unbind-subview')).toHaveLength(0);
    });

    it('handles a 409 governance_revision_conflict on bind with a reload prompt and explicit reconfirmation', async () => {
      let currentEffective: EffectivePolicyView = effectivePolicy({
        binding: undefined,
        policy: undefined,
        quotaRules: [],
        softHolds: [],
        sharedPools: [],
        modelAccess: undefined,
        ipAccess: undefined,
        endpointAccess: undefined,
        traffic: undefined,
        recentDecisions: [],
      });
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
        effective: () => currentEffective,
        bind,
      });
      const r = await mount(api, embeddedEnabled);

      await openBind(r, 'key-gov-bind-btn');
      await selectBindPolicy(r, policyId2);

      // Simulate a concurrent bind on the server before submit.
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
      await act(async () => buttonByTestId(r, 'key-gov-bind-submit').props.onClick());
      await flush();

      expect(text(byTestId(r, 'key-gov-bind-error'))).toContain(g('en', 'errorRevisionConflict'));
      expect(allByTestId(r, 'key-gov-bind-conflict')).toHaveLength(1);
      expect(buttonByTestId(r, 'key-gov-bind-submit').props.disabled).toBe(true);

      // Reload inside the conflict prompt; submit stays blocked until explicit reconfirm.
      await act(async () => buttonByTestId(r, 'key-gov-bind-reload-btn').props.onClick());
      await flush();
      expect(allByTestId(r, 'key-gov-bind-conflict')).toHaveLength(0);
      expect(allByTestId(r, 'key-gov-bind-drift')).toHaveLength(1);
      expect(buttonByTestId(r, 'key-gov-bind-submit').props.disabled).toBe(true);
      expect(bind).toHaveBeenCalledTimes(1);

      await act(async () => buttonByTestId(r, 'key-gov-bind-reconfirm-btn').props.onClick());
      expect(allByTestId(r, 'key-gov-bind-drift')).toHaveLength(0);
      expect(bind).toHaveBeenCalledTimes(1);

      await selectBindPolicy(r, policyId2);
      await act(async () => buttonByTestId(r, 'key-gov-bind-submit').props.onClick());
      await flush();
      expect(bind).toHaveBeenCalledTimes(2);
      expect(bind).toHaveBeenLastCalledWith(keyId, {
        policyId: policyId2,
        enabled: true,
        expectedBindingRevision: 1,
        expectedPolicyId: policyId,
      });
      expect(allByTestId(r, 'key-gov-bind-subview')).toHaveLength(0);
    });

    it('surfaces errorSupersededKey rather than a revision conflict on 409 governance_key_retired', async () => {
      const bind = vi.fn(async (_keyId: string, _body: unknown) => {
        throw new PublicApiError('http', 409, undefined, 'governance_key_retired');
      });
      const { api } = makeApi({ bind });
      const r = await mount(api, embeddedEnabled);

      await openBind(r, 'key-gov-bind-btn');
      await selectBindPolicy(r, policyId2);
      await act(async () => buttonByTestId(r, 'key-gov-bind-submit').props.onClick());
      await flush();

      expect(text(byTestId(r, 'key-gov-bind-error'))).toContain(g('en', 'errorSupersededKey'));
      expect(text(byTestId(r, 'key-gov-bind-error'))).not.toContain(g('en', 'errorRevisionConflict'));
      expect(allByTestId(r, 'key-gov-bind-conflict')).toHaveLength(0);
      // Closing the SubView surfaces the error through the main-view action notice, not a conflict prompt.
      await clickCancel(r);
      expect(allByTestId(r, 'gov-conflict-prompt')).toHaveLength(0);
    });

    it('maps bodyless 409 lifecycle failures to errorSupersededKey inside the SubView without a main-view conflict prompt', async () => {
      const pause = vi.fn(async (_keyId: string) => {
        throw new PublicApiError('http', 409);
      });
      const resume = vi.fn(async (_keyId: string) => {
        throw new PublicApiError('http', 409);
      });
      const expiry = vi.fn(async (_keyId: string, _body: unknown) => {
        throw new PublicApiError('http', 409);
      });

      // Pause.
      let current = effectivePolicy({ lifecycle: 'active', paused: false });
      const pauseApi = makeApi({ effective: () => current, pause, resume, expiry });
      let r = await mount(pauseApi.api, embeddedEnabled);
      await act(async () => buttonByTestId(r, 'key-gov-pause-btn').props.onClick());
      await act(async () => buttonByTestId(r, 'key-gov-pause-confirm').props.onClick());
      await flush();
      expect(text(byTestId(r, 'key-gov-pause-error'))).toContain(g('en', 'errorSupersededKey'));
      expect(text(byTestId(r, 'key-gov-pause-error'))).not.toContain(g('en', 'errorRevisionConflict'));
      await clickCancel(r);
      expect(allByTestId(r, 'gov-conflict-prompt')).toHaveLength(0);

      // Resume.
      await act(async () => r.unmount());
      renderer = null;
      current = effectivePolicy({ lifecycle: 'paused', paused: true });
      r = await mount(
        makeApi({ effective: () => current, pause, resume, expiry }).api,
        embeddedEnabled
      );
      await act(async () => buttonByTestId(r, 'key-gov-resume-btn').props.onClick());
      await act(async () => buttonByTestId(r, 'key-gov-resume-confirm').props.onClick());
      await flush();
      expect(text(byTestId(r, 'key-gov-resume-error'))).toContain(g('en', 'errorSupersededKey'));
      await clickCancel(r);
      expect(allByTestId(r, 'gov-conflict-prompt')).toHaveLength(0);

      // Expiry.
      await act(async () => r.unmount());
      renderer = null;
      current = effectivePolicy({ lifecycle: 'active', paused: false });
      r = await mount(
        makeApi({ effective: () => current, pause, resume, expiry }).api,
        embeddedEnabled
      );
      await act(async () => buttonByTestId(r, 'key-gov-expiry-btn').props.onClick());
      await act(async () => buttonByTestId(r, 'key-gov-expiry-submit').props.onClick());
      await flush();
      expect(text(byTestId(r, 'key-gov-expiry-error'))).toContain(g('en', 'errorSupersededKey'));
      expect(text(byTestId(r, 'key-gov-expiry-error'))).not.toContain(
        g('en', 'errorRevisionConflict')
      );
      await clickCancel(r);
      expect(allByTestId(r, 'gov-conflict-prompt')).toHaveLength(0);
      expect(pause).toHaveBeenCalledWith(keyId);
      expect(resume).toHaveBeenCalledWith(keyId);
      expect(expiry).toHaveBeenCalledTimes(1);
    });
  });

  describe('error and concurrency invariants', () => {
    it('does not silently retry a stale CAS after a 409; requires reload + reconfirm inside the SubView', async () => {
      let current = effectivePolicy({
        binding: undefined,
        policy: undefined,
        quotaRules: [],
        softHolds: [],
        sharedPools: [],
        modelAccess: undefined,
        ipAccess: undefined,
        endpointAccess: undefined,
        traffic: undefined,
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
      const r = await mount(api, embeddedEnabled);

      await openBind(r, 'key-gov-bind-btn');
      await selectBindPolicy(r, policyId2);

      // Server advances before submit.
      current = effectivePolicy({
        binding: {
          apiKeyId: keyId,
          policyId,
          revision: 1,
          enabled: true,
          createdAtMs: 1000,
          updatedAtMs: 2500,
        },
      });
      await act(async () => buttonByTestId(r, 'key-gov-bind-submit').props.onClick());
      await flush();
      expect(allByTestId(r, 'key-gov-bind-conflict')).toHaveLength(1);
      expect(buttonByTestId(r, 'key-gov-bind-submit').props.disabled).toBe(true);
      expect(bind).toHaveBeenCalledTimes(1);

      // Reloading updates the live snapshot but not the frozen mutation intent.
      await act(async () => buttonByTestId(r, 'key-gov-bind-reload-btn').props.onClick());
      await flush();
      expect(allByTestId(r, 'key-gov-bind-conflict')).toHaveLength(0);
      expect(allByTestId(r, 'key-gov-bind-drift')).toHaveLength(1);
      expect(buttonByTestId(r, 'key-gov-bind-submit').props.disabled).toBe(true);
      expect(bind).toHaveBeenCalledTimes(1);

      // Direct handler invocation from a drifted state must not emit another write.
      await act(async () => buttonByTestId(r, 'key-gov-bind-submit').props.onClick());
      expect(bind).toHaveBeenCalledTimes(1);
    });

    it('refreshes the effective policy manually and disables action buttons while refreshing', async () => {
      const secondLoad = deferred<EffectivePolicyView>();
      let calls = 0;
      const { api } = makeApi({
        effective: () => {
          calls += 1;
          if (calls === 1) {
            return effectivePolicy({ governanceRevision: 7, evaluatedAtMs: 1_700_000_000_000 });
          }
          return secondLoad.promise;
        },
      });
      const r = await mount(api, embeddedEnabled);

      expect(byTestId(r, 'gov-effective-refresh-btn').props.disabled).toBe(false);

      await act(async () => buttonByTestId(r, 'gov-effective-refresh-btn').props.onClick());
      expect(byTestId(r, 'gov-effective-refresh-btn').props.disabled).toBe(true);
      expect(buttonByTestId(r, 'key-gov-bind-btn').props.disabled).toBe(true);
      expect(buttonByTestId(r, 'key-gov-unbind-btn').props.disabled).toBe(true);

      await act(async () => {
        secondLoad.resolve(
          effectivePolicy({ governanceRevision: 11, evaluatedAtMs: 1_700_000_120_000 })
        );
        await Promise.resolve();
        await Promise.resolve();
      });

      expect(byTestId(r, 'gov-effective-refresh-btn').props.disabled).toBe(false);
      expect(buttonByTestId(r, 'key-gov-bind-btn').props.disabled).toBe(false);
      // Revision lives in the (collapsed) diagnostics section; expand to assert it.
      await act(async () => byTestId(r, 'key-gov-diagnostics-toggle-trigger').props.onClick());
      expect(text(byTestId(r, 'gov-effective-revision'))).toBe('11');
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

    it('retains the previous snapshot on refresh failure only with the stale banner and clears it on retry', async () => {
      let failNext = false;
      let rev = 7;
      const { api } = makeApi({
        effective: () => {
          if (failNext) throw new PublicApiError('network');
          return effectivePolicy({ governanceRevision: rev });
        },
      });
      const r = await mount(api, embeddedEnabled, { onNavigateToPolicies: () => {} });
      expect(allByTestId(r, 'gov-effective-stale-banner')).toHaveLength(0);

      failNext = true;
      await act(async () => buttonByTestId(r, 'gov-effective-refresh-btn').props.onClick());
      await flush();

      // Previous snapshot retained, marked as stale.
      expect(text(nodeByTestId(r, 'key-gov-bound-policy-link'))).toContain('Team production');
      const banner = byTestId(r, 'gov-effective-stale-banner');
      expect(banner).toBeTruthy();
      const staleText = text(banner);
      expect(staleText).toContain(g('en', 'effectiveStaleTitle'));
      expect(staleText).toContain(g('en', 'effectiveStaleHelp'));
      expect(staleText).toContain(g('en', 'errorNetwork'));

      failNext = false;
      rev = 12;
      await act(async () => buttonByTestId(r, 'gov-effective-retry-btn').props.onClick());
      await flush();
      expect(allByTestId(r, 'gov-effective-stale-banner')).toHaveLength(0);
      await act(async () => byTestId(r, 'key-gov-diagnostics-toggle-trigger').props.onClick());
      expect(text(byTestId(r, 'gov-effective-revision'))).toBe('12');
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

      const r = await mount(api, embeddedEnabled, { onNavigateToPolicies: () => {} });
      await act(async () => byTestId(r, 'key-gov-diagnostics-toggle-trigger').props.onClick());
      expect(text(byTestId(r, 'gov-effective-revision'))).toBe('1');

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
      expect(text(byTestId(r, 'gov-effective-revision'))).toBe('22');

      await act(async () => {
        req1.resolve(effectivePolicy({ governanceRevision: 999 }));
        await Promise.resolve();
        await Promise.resolve();
      });
      expect(text(byTestId(r, 'gov-effective-revision'))).toBe('22');
      expect(allByTestId(r, 'gov-effective-stale-banner')).toHaveLength(0);

      // Start a refresh on Key A, then switch to Key B immediately.
      await act(async () => buttonByTestId(r, 'gov-effective-refresh-btn').props.onClick());
      await act(async () => {
        r.update(
          <KeyGovernancePanel
            api={api}
            keyRecord={{ ...keyRecord, id: keyBId, name: 'Key B' }}
            lang="en"
            capability={embeddedEnabled}
            refreshToken={1}
            onNavigateToPolicies={() => {}}
          />
        );
      });
      // Key A's snapshot must not render under Key B.
      expect(text(byTestId(r, 'key-governance-panel'))).not.toContain('Team production');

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
      expect(text(byTestId(r, 'key-governance-panel'))).not.toContain('Key A leaked policy');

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
      await act(async () => byTestId(r, 'key-gov-diagnostics-toggle-trigger').props.onClick());
      expect(text(byTestId(r, 'gov-effective-revision'))).toBe('44');
      expect(text(nodeByTestId(r, 'key-gov-bound-policy-link'))).toContain('Key B policy');
    });
  });

  describe('binding drift and stale snapshot guards', () => {
    it('blocks Unbind on background policy drift until explicit re-confirm and binds the new CAS', async () => {
      const docTarget = new EventTarget();
      Object.defineProperty(docTarget, 'visibilityState', {
        get: () => 'visible',
        configurable: true,
      });
      vi.stubGlobal('document', docTarget);

      let current = effectivePolicy();
      const unbind = vi.fn(async () => ({}));
      const { api } = makeApi({ effective: () => current, unbind });
      const r = await mount(api, embeddedEnabled);

      await act(async () => buttonByTestId(r, 'key-gov-unbind-btn').props.onClick());
      expect(allByTestId(r, 'key-gov-unbind-subview')).toHaveLength(1);
      expect(text(byTestId(r, 'key-gov-unbind-target'))).toContain('Team production');
      expect(text(byTestId(r, 'key-gov-unbind-target'))).toContain(
        g('en', 'revisionShort', { revision: 3 })
      );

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

      expect(buttonByTestId(r, 'key-gov-unbind-submit').props.disabled).toBe(true);
      const drift = byTestId(r, 'key-gov-unbind-drift');
      expect(text(drift)).toContain('Team production · rev 3');
      expect(text(drift)).toContain('Backup policy · rev 4');

      // Direct handler invocation while drifted must not emit unbindKeyPolicy.
      await act(async () => buttonByTestId(r, 'key-gov-unbind-submit').props.onClick());
      expect(unbind).not.toHaveBeenCalled();

      // Explicit re-confirm updates the target without auto-submitting.
      await act(async () => buttonByTestId(r, 'key-gov-unbind-reconfirm-btn').props.onClick());
      expect(unbind).not.toHaveBeenCalled();
      expect(allByTestId(r, 'key-gov-unbind-drift')).toHaveLength(0);
      expect(text(byTestId(r, 'key-gov-unbind-target'))).toContain('Backup policy');
      expect(buttonByTestId(r, 'key-gov-unbind-submit').props.disabled).toBe(false);

      await act(async () => buttonByTestId(r, 'key-gov-unbind-submit').props.onClick());
      await flush();
      expect(unbind).toHaveBeenCalledTimes(1);
      expect(unbind).toHaveBeenCalledWith(
        keyId,
        'api-keys/' + keyId + '/policy?expectedBindingRevision=4&expectedPolicyId=' + policyId2
      );
    });

    it('detects same-policy revision drift for both Bind and Unbind and binds the refreshed CAS', async () => {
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

      // Bind drift: Policy X rev 3 -> Policy X rev 4.
      await openBind(r, 'key-gov-bind-btn');
      await selectBindPolicy(r, policyId2);
      current = effectivePolicy({ binding: { ...current.binding!, revision: 4 } });
      await act(async () => {
        docTarget.dispatchEvent(new Event('visibilitychange'));
        await Promise.resolve();
        await Promise.resolve();
      });

      expect(byTestId(r, 'key-gov-bind-drift')).toBeTruthy();
      expect(text(byTestId(r, 'key-gov-bind-drift'))).toContain('Team production · rev 3');
      expect(text(byTestId(r, 'key-gov-bind-drift'))).toContain('Team production · rev 4');
      expect(buttonByTestId(r, 'key-gov-bind-submit').props.disabled).toBe(true);
      await act(async () => buttonByTestId(r, 'key-gov-bind-submit').props.onClick());
      expect(bind).not.toHaveBeenCalled();

      await act(async () => buttonByTestId(r, 'key-gov-bind-reconfirm-btn').props.onClick());
      expect(bind).not.toHaveBeenCalled();
      expect(buttonByTestId(r, 'key-gov-bind-submit').props.disabled).toBe(false);
      await act(async () => buttonByTestId(r, 'key-gov-bind-submit').props.onClick());
      await flush();
      expect(bind).toHaveBeenCalledWith(keyId, {
        policyId: policyId2,
        enabled: true,
        expectedBindingRevision: 4,
        expectedPolicyId: policyId,
      });

      // Unbind drift: Policy Y rev 5 -> Policy Y rev 6.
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
      await flush();

      await act(async () => buttonByTestId(r, 'key-gov-unbind-btn').props.onClick());
      current = effectivePolicy({ binding: { ...current.binding!, revision: 6 }, policy: current.policy });
      await act(async () => {
        docTarget.dispatchEvent(new Event('visibilitychange'));
        await Promise.resolve();
        await Promise.resolve();
      });

      expect(byTestId(r, 'key-gov-unbind-drift')).toBeTruthy();
      expect(buttonByTestId(r, 'key-gov-unbind-submit').props.disabled).toBe(true);
      await act(async () => buttonByTestId(r, 'key-gov-unbind-submit').props.onClick());
      expect(unbind).not.toHaveBeenCalled();

      await act(async () => buttonByTestId(r, 'key-gov-unbind-reconfirm-btn').props.onClick());
      expect(buttonByTestId(r, 'key-gov-unbind-submit').props.disabled).toBe(false);
      await act(async () => buttonByTestId(r, 'key-gov-unbind-submit').props.onClick());
      await flush();
      expect(unbind).toHaveBeenCalledWith(
        keyId,
        'api-keys/' + keyId + '/policy?expectedBindingRevision=6&expectedPolicyId=' + policyId2
      );
    });

    it('blocks Bind and Unbind after a background refresh failure and requires explicit re-confirm after Retry without replay', async () => {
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

      // Bind SubView: background refresh fails -> stale banner blocks submit.
      await openBind(r, 'key-gov-bind-btn');
      await selectBindPolicy(r, policyId2);
      failNext = true;
      await act(async () => {
        docTarget.dispatchEvent(new Event('visibilitychange'));
        await Promise.resolve();
        await Promise.resolve();
      });
      expect(byTestId(r, 'key-gov-bind-stale')).toBeTruthy();
      expect(buttonByTestId(r, 'key-gov-bind-submit').props.disabled).toBe(true);
      await act(async () => buttonByTestId(r, 'key-gov-bind-submit').props.onClick());
      expect(bind).not.toHaveBeenCalled();

      failNext = false;
      await act(async () => buttonByTestId(r, 'key-gov-bind-stale-retry-btn').props.onClick());
      await flush();
      expect(allByTestId(r, 'key-gov-bind-stale')).toHaveLength(0);
      const drift = byTestId(r, 'key-gov-bind-drift');
      expect(text(drift)).toContain(g('en', 'bindingStaleInvalidatedHelp'));
      expect(buttonByTestId(r, 'key-gov-bind-submit').props.disabled).toBe(true);
      expect(bind).not.toHaveBeenCalled();

      await act(async () => buttonByTestId(r, 'key-gov-bind-reconfirm-btn').props.onClick());
      expect(buttonByTestId(r, 'key-gov-bind-submit').props.disabled).toBe(false);
      expect(bind).not.toHaveBeenCalled();

      // Close Bind, open Unbind, fail background refresh -> stale banner -> retry -> reconfirm.
      await clickCancel(r);
      await act(async () => buttonByTestId(r, 'key-gov-unbind-btn').props.onClick());
      failNext = true;
      await act(async () => {
        docTarget.dispatchEvent(new Event('visibilitychange'));
        await Promise.resolve();
        await Promise.resolve();
      });
      expect(byTestId(r, 'key-gov-unbind-stale')).toBeTruthy();
      expect(buttonByTestId(r, 'key-gov-unbind-submit').props.disabled).toBe(true);
      await act(async () => buttonByTestId(r, 'key-gov-unbind-submit').props.onClick());
      expect(unbind).not.toHaveBeenCalled();

      failNext = false;
      await act(async () => buttonByTestId(r, 'key-gov-unbind-stale-retry-btn').props.onClick());
      await flush();
      expect(allByTestId(r, 'key-gov-unbind-stale')).toHaveLength(0);
      const unbindDrift = byTestId(r, 'key-gov-unbind-drift');
      expect(text(unbindDrift)).toContain(g('en', 'bindingStaleInvalidatedHelp'));
      expect(buttonByTestId(r, 'key-gov-unbind-submit').props.disabled).toBe(true);
      expect(unbind).not.toHaveBeenCalled();

      await act(async () => buttonByTestId(r, 'key-gov-unbind-reconfirm-btn').props.onClick());
      expect(buttonByTestId(r, 'key-gov-unbind-submit').props.disabled).toBe(false);
      expect(unbind).not.toHaveBeenCalled();
    });

    it('disables write actions on a stale snapshot and recovers on Retry without replaying writes', async () => {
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
      await flush();

      expect(byTestId(r, 'gov-effective-stale-banner')).toBeTruthy();
      expect(buttonByTestId(r, 'key-gov-bind-btn').props.disabled).toBe(true);
      expect(buttonByTestId(r, 'key-gov-unbind-btn').props.disabled).toBe(true);

      // Direct handler invocation must still refuse opening the binding SubViews while stale.
      await act(async () => {
        buttonByTestId(r, 'key-gov-bind-btn').props.onClick();
        buttonByTestId(r, 'key-gov-unbind-btn').props.onClick();
      });
      expect(allByTestId(r, 'key-gov-bind-subview')).toHaveLength(0);
      expect(allByTestId(r, 'key-gov-unbind-subview')).toHaveLength(0);

      failNext = false;
      await act(async () => buttonByTestId(r, 'gov-effective-retry-btn').props.onClick());
      await flush();
      expect(allByTestId(r, 'gov-effective-stale-banner')).toHaveLength(0);
      expect(buttonByTestId(r, 'key-gov-bind-btn').props.disabled).toBe(false);
      expect(buttonByTestId(r, 'key-gov-unbind-btn').props.disabled).toBe(false);
      expect(bind).not.toHaveBeenCalled();
      expect(unbind).not.toHaveBeenCalled();
    });
  });

  describe('re-entry, key identity and conflict recovery', () => {
    it('guards against same-tick re-entry into a write action and double-submit', async () => {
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

      // Start a refresh and invoke the Unbind entry in the same tick before commit.
      const refreshClick = buttonByTestId(r, 'gov-effective-refresh-btn').props.onClick;
      const unbindOpen = buttonByTestId(r, 'key-gov-unbind-btn').props.onClick;
      await act(async () => {
        refreshClick();
        unbindOpen();
      });
      expect(allByTestId(r, 'key-gov-unbind-subview')).toHaveLength(0);

      await act(async () => {
        inFlightRefresh.resolve(effectivePolicy());
        await Promise.resolve();
        await Promise.resolve();
      });

      // Open Unbind, then trigger two submit clicks in the same tick -> only one write.
      await act(async () => buttonByTestId(r, 'key-gov-unbind-btn').props.onClick());
      expect(allByTestId(r, 'key-gov-unbind-subview')).toHaveLength(1);
      await act(async () => {
        const submit = buttonByTestId(r, 'key-gov-unbind-submit');
        submit.props.onClick();
        submit.props.onClick();
      });
      await flush();
      expect(unbind).toHaveBeenCalledTimes(1);
    });

    it('enforces key-identity guard: mismatched effective.apiKeyId blocks binding SubViews and key switches reset intent', async () => {
      const keyBId = 'e'.repeat(32);
      let returnMismatchedKey = true;
      const bind = vi.fn(async () => ({
        apiKeyId: keyId,
        policyId: policyId2,
        revision: 8,
        enabled: true,
        createdAtMs: 1000,
        updatedAtMs: 3000,
      }));
      const unbind = vi.fn(async () => ({}));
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

      // Mismatched effective.apiKeyId disables Bind / Unbind.
      expect(buttonByTestId(r, 'key-gov-bind-btn').props.disabled).toBe(true);
      expect(buttonByTestId(r, 'key-gov-unbind-btn').props.disabled).toBe(true);
      await act(async () => {
        buttonByTestId(r, 'key-gov-bind-btn').props.onClick();
        buttonByTestId(r, 'key-gov-unbind-btn').props.onClick();
      });
      expect(allByTestId(r, 'key-gov-bind-subview')).toHaveLength(0);
      expect(allByTestId(r, 'key-gov-unbind-subview')).toHaveLength(0);

      // Recover with matching effective, open Bind, then switch keyRecord -> SubView resets.
      returnMismatchedKey = false;
      await act(async () => buttonByTestId(r, 'gov-effective-refresh-btn').props.onClick());
      await flush();
      await openBind(r, 'key-gov-bind-btn');
      expect(allByTestId(r, 'key-gov-bind-subview')).toHaveLength(1);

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
      expect(allByTestId(r, 'key-gov-bind-subview')).toHaveLength(0);

      // Bind on Key B targets Key B with its own CAS.
      await openBind(r, 'key-gov-bind-btn');
      await selectBindPolicy(r, policyId2);
      await act(async () => buttonByTestId(r, 'key-gov-bind-submit').props.onClick());
      await flush();
      expect(bind).toHaveBeenCalledWith(keyBId, {
        policyId: policyId2,
        enabled: true,
        expectedBindingRevision: 7,
        expectedPolicyId: policyId,
      });
    });

    it('clears a resolved 409 conflict when the binding SubView closes after reload, and surfaces the conflict prompt on the main view', async () => {
      let currentEffective = effectivePolicy();
      const unbind = vi.fn(async () => {
        throw new PublicApiError('http', 409, undefined, 'governance_revision_conflict');
      });
      const { api } = makeApi({ effective: () => currentEffective, unbind });
      const r = await mount(api, embeddedEnabled);

      await act(async () => buttonByTestId(r, 'key-gov-unbind-btn').props.onClick());
      currentEffective = effectivePolicy({
        binding: undefined,
        policy: undefined,
        quotaRules: [],
        softHolds: [],
        sharedPools: [],
        modelAccess: undefined,
        ipAccess: undefined,
        endpointAccess: undefined,
        traffic: undefined,
        recentDecisions: [],
      });
      await act(async () => buttonByTestId(r, 'key-gov-unbind-submit').props.onClick());
      await flush();
      expect(byTestId(r, 'key-gov-unbind-conflict')).toBeTruthy();

      await act(async () => buttonByTestId(r, 'key-gov-unbind-reload-btn').props.onClick());
      await flush();
      expect(byTestId(r, 'key-gov-unbind-already-unbound')).toBeTruthy();

      // Closing the resolved SubView clears the conflict and shows the unbound main view.
      await clickCancel(r);
      expect(allByTestId(r, 'key-gov-unbind-subview')).toHaveLength(0);
      expect(text(byTestId(r, 'key-gov-effective-status'))).toBe(g('en', 'uxKeyEffectiveUnbound'));
      expect(allByTestId(r, 'gov-conflict-prompt')).toHaveLength(0);
    });

    it('shows a 409 conflict prompt on the main view when a write fails and the SubView is cancelled without reloading', async () => {
      const bind = vi.fn(async () => {
        throw new PublicApiError('http', 409, undefined, 'governance_revision_conflict');
      });
      const { api } = makeApi({
        effective: () => effectivePolicy(),
        bind,
      });
      const r = await mount(api, embeddedEnabled);

      await openBind(r, 'key-gov-bind-btn');
      await selectBindPolicy(r, policyId2);
      await act(async () => buttonByTestId(r, 'key-gov-bind-submit').props.onClick());
      await flush();
      expect(byTestId(r, 'key-gov-bind-conflict')).toBeTruthy();

      // Cancel without reloading: main view keeps the unresolved conflict prompt.
      await clickCancel(r);
      expect(allByTestId(r, 'key-gov-bind-subview')).toHaveLength(0);
      expect(byTestId(r, 'gov-conflict-prompt')).toBeTruthy();
      expect(text(byTestId(r, 'gov-conflict-prompt'))).toContain(g('en', 'bindingStaleRevision'));

      // Page-level Refresh clears it once the fresh snapshot loads.
      await act(async () => buttonByTestId(r, 'gov-conflict-refresh-btn').props.onClick());
      await flush();
      expect(allByTestId(r, 'gov-conflict-prompt')).toHaveLength(0);
    });

    it('does not mutate a frozen mutation intent or auto-clear a 409 conflict when refreshToken changes mid-SubView', async () => {
      let current = effectivePolicy({
        binding: undefined,
        policy: undefined,
        quotaRules: [],
        softHolds: [],
        sharedPools: [],
        modelAccess: undefined,
        ipAccess: undefined,
        endpointAccess: undefined,
        traffic: undefined,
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

      await openBind(r, 'key-gov-bind-btn');
      await selectBindPolicy(r, policyId2);

      // Server binds concurrently (rev 1) and refreshToken bumps while the SubView is open.
      current = effectivePolicy({
        binding: {
          apiKeyId: keyId,
          policyId,
          revision: 1,
          enabled: true,
          createdAtMs: 1000,
          updatedAtMs: 2500,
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

      // Reloaded binding differs -> frozen rev-0 intent is drifted and blocks submit.
      expect(byTestId(r, 'key-gov-bind-drift')).toBeTruthy();
      expect(text(byTestId(r, 'key-gov-bind-drift'))).toContain(
        `${g('en', 'bindingDriftUnbound')} · ${g('en', 'revisionShort', { revision: 0 })}`
      );
      expect(text(byTestId(r, 'key-gov-bind-drift'))).toContain('Team production · rev 1');
      expect(buttonByTestId(r, 'key-gov-bind-submit').props.disabled).toBe(true);
      await act(async () => buttonByTestId(r, 'key-gov-bind-submit').props.onClick());
      expect(bind).not.toHaveBeenCalled();

      // Re-confirm rev 1, then hit a 409 when the server advances to rev 2.
      await act(async () => buttonByTestId(r, 'key-gov-bind-reconfirm-btn').props.onClick());
      expect(buttonByTestId(r, 'key-gov-bind-submit').props.disabled).toBe(false);
      await act(async () => buttonByTestId(r, 'key-gov-bind-submit').props.onClick());
      await flush();
      expect(bind).toHaveBeenCalledWith(keyId, {
        policyId: policyId2,
        enabled: true,
        expectedBindingRevision: 1,
        expectedPolicyId: policyId,
      });

      // Return to the main view, refresh to rev 2, open Bind, hit 409, then bump refreshToken.
      current = effectivePolicy({
        binding: { ...current.binding!, revision: 2 },
      });
      await act(async () => buttonByTestId(r, 'gov-effective-refresh-btn').props.onClick());
      await flush();
      bind.mockImplementationOnce(async () => {
        throw new PublicApiError('http', 409, undefined, 'governance_revision_conflict');
      });
      await openBind(r, 'key-gov-bind-btn');
      await selectBindPolicy(r, policyId2);
      await act(async () => buttonByTestId(r, 'key-gov-bind-submit').props.onClick());
      await flush();
      expect(byTestId(r, 'key-gov-bind-conflict')).toBeTruthy();

      // Bumping refreshToken while the 409 conflict is active must not clear it or unlock submit.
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
      expect(byTestId(r, 'key-gov-bind-conflict')).toBeTruthy();
      expect(allByTestId(r, 'key-gov-bind-drift')).toHaveLength(0);
      expect(buttonByTestId(r, 'key-gov-bind-submit').props.disabled).toBe(true);

      // Explicit reload after refreshToken confirms the baseline stayed at Team production rev 2.
      await act(async () => buttonByTestId(r, 'key-gov-bind-reload-btn').props.onClick());
      await flush();
      expect(byTestId(r, 'key-gov-bind-drift')).toBeTruthy();
      expect(text(byTestId(r, 'key-gov-bind-drift'))).toContain('Team production · rev 2');
      expect(text(byTestId(r, 'key-gov-bind-drift'))).toContain('Backup policy · rev 5');
      expect(buttonByTestId(r, 'key-gov-bind-submit').props.disabled).toBe(true);
    });
  });

  describe('quota rule matrix and runtime diagnostics', () => {
    it('renders the reset diagnostics matrix for lifetime, fixed, rolling and first_use anchors in the diagnostics panel', async () => {
      const observedAnchorMs = 1_700_000_005_000;
      const authoritativeResetMs = 1_700_000_090_000;
      const fixedResetMs = 1_700_000_120_000;
      const { api } = makeApi({
        effective: () =>
          effectivePolicy({
            sharedPools: [],
            softHolds: [],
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
                ruleId: 'r4'.repeat(16),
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
            ],
          }),
      });
      const r = await mount(api, embeddedEnabled);
      await act(async () => byTestId(r, 'key-gov-diagnostics-toggle-trigger').props.onClick());

      const diag = panelText(r);
      expect(diag).toContain(g('en', 'resetExecutionAnchorUnavailable'));
      expect(diag).toContain(
        g('en', 'resetObservedAnchorReference', {
          time: formatTimestampCompact(observedAnchorMs, 'en'),
        })
      );
      expect(diag).toContain(g('en', 'resetObservedUsageAnchor'));
      expect(diag).toContain(g('en', 'resetAwaitingFirstUse'));
      // Lifetime rule has no reset diagnostic; fixed rule shows its authoritative reset.
      expect(diag).toContain(g('en', 'effectiveRuleNextReset'));
    });

    it('decouples runtime enforcement status from key lifecycle and binding configuration', async () => {
      const cases: Array<{
        lifecycle: 'active' | 'paused' | 'expired' | 'revoked';
        paused: boolean;
        enforcementStatus: 'pending' | 'disabled' | 'unsupported' | 'unset';
        expectedLifecycleKey: 'keyLifecycleActive' | 'keyLifecyclePaused' | 'keyLifecycleExpired' | 'keyLifecycleRevoked';
        expectedStatusKey: 'effectiveEnforcementPending' | 'effectiveEnforcementDisabled' | 'effectiveEnforcementUnsupported' | 'effectiveEnforcementUnset';
      }> = [
        { lifecycle: 'active', paused: false, enforcementStatus: 'disabled', expectedLifecycleKey: 'keyLifecycleActive', expectedStatusKey: 'effectiveEnforcementDisabled' },
        { lifecycle: 'paused', paused: true, enforcementStatus: 'pending', expectedLifecycleKey: 'keyLifecyclePaused', expectedStatusKey: 'effectiveEnforcementPending' },
        { lifecycle: 'expired', paused: false, enforcementStatus: 'unsupported', expectedLifecycleKey: 'keyLifecycleExpired', expectedStatusKey: 'effectiveEnforcementUnsupported' },
        { lifecycle: 'revoked', paused: false, enforcementStatus: 'unset', expectedLifecycleKey: 'keyLifecycleRevoked', expectedStatusKey: 'effectiveEnforcementUnset' },
      ];

      for (const testCase of cases) {
        const { api } = makeApi({
          effective: () =>
            effectivePolicy({
              lifecycle: testCase.lifecycle,
              paused: testCase.paused,
              enforcementStatus: testCase.enforcementStatus,
            }),
        });
        const r = await mount(api, embeddedEnabled);
        expect(text(byTestId(r, 'key-gov-lifecycle-pill'))).toBe(g('en', testCase.expectedLifecycleKey));
        await act(async () => byTestId(r, 'key-gov-diagnostics-toggle-trigger').props.onClick());
        const statusPill = byTestId(r, 'gov-effective-enforcement-status');
        expect(text(statusPill)).toBe(g('en', testCase.expectedStatusKey));
        await act(async () => r.unmount());
        renderer = null;
      }
    });

    it('renders revoked key write controls as disabled and shows the revoked status', async () => {
      const { api } = makeApi({
        effective: () => effectivePolicy({ lifecycle: 'revoked', paused: false }),
      });
      const r = await mount(api, embeddedEnabled);

      expect(text(byTestId(r, 'key-gov-effective-status'))).toBe(g('en', 'uxKeyEffectiveRevoked'));
      expect(buttonByTestId(r, 'key-gov-bind-btn').props.disabled).toBe(true);
      expect(buttonByTestId(r, 'key-gov-expiry-btn').props.disabled).toBe(true);
      expect(buttonByTestId(r, 'key-gov-pause-btn').props.disabled).toBe(true);
      expect(buttonByTestId(r, 'key-gov-unbind-btn').props.disabled).toBe(true);
    });

    it('renders queue settings and cross-midnight schedule summary in human units', async () => {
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

      const traffic = text(byTestId(r, 'gov-traffic-summary'));
      expect(traffic).toContain('24');
      expect(traffic).toContain('3.5s');
      const access = text(byTestId(r, 'gov-access-summary'));
      expect(access).toContain(g('en', 'policyDetailScheduleAccess'));
    });
  });

  describe('refresh races and hold-expiry scheduling', () => {
    it('schedules one bounded hold-expiry timer and stops when holds clear or the panel deactivates', async () => {
      vi.useFakeTimers();
      const baseNow = 1_700_000_000_000;
      vi.setSystemTime(baseNow);

      let calls = 0;
      const { api, getResources } = makeApi({
        effective: () => {
          calls += 1;
          if (calls === 1) {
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

      // No remaining holds -> advancing triggers no further polling.
      await act(async () => {
        await vi.advanceTimersByTimeAsync(120_000);
      });
      expect(countCalls()).toBe(2);

      // Sub-second hold clamps to the 1s lower bound and cancels when inactive.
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
    });

    it('discards pre-409 in-flight refreshes and keeps the conflict until an explicit reload + reconfirm', async () => {
      const docTarget = new EventTarget();
      Object.defineProperty(docTarget, 'visibilityState', {
        get: () => 'visible',
        configurable: true,
      });
      vi.stubGlobal('document', docTarget);

      const pre409Load = deferred<EffectivePolicyView>();
      const firstBind = deferred<never>();
      let effectiveCall = 0;
      let bindAttempt = 0;
      const bind = vi.fn(async (targetKeyId: string, body: unknown) => {
        bindAttempt += 1;
        if (bindAttempt === 1) return firstBind.promise;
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
      const { api } = makeApi({
        effective: () => {
          effectiveCall += 1;
          if (effectiveCall === 1) {
            return effectivePolicy({ governanceRevision: 10, binding: undefined, policy: undefined });
          }
          if (effectiveCall === 2) return pre409Load.promise;
          if (effectiveCall === 3) {
            return effectivePolicy({
              governanceRevision: 11,
              binding: { apiKeyId: keyId, policyId, revision: 1, enabled: true, createdAtMs: 1000, updatedAtMs: 2500 },
            });
          }
          if (effectiveCall === 4) {
            return effectivePolicy({
              governanceRevision: 12,
              binding: { apiKeyId: keyId, policyId, revision: 2, enabled: true, createdAtMs: 1000, updatedAtMs: 3000 },
            });
          }
          return effectivePolicy({
            governanceRevision: 13,
            binding: { apiKeyId: keyId, policyId: policyId2, revision: 3, enabled: true, createdAtMs: 1000, updatedAtMs: 4000 },
            policy: { id: policyId2, name: 'Backup policy', revision: 2, state: 'active', enforcement: 'soft', action: 'reject' },
          });
        },
        bind,
      });

      const r = await mount(api, embeddedEnabled);
      await openBind(r, 'key-gov-bind-btn');
      await selectBindPolicy(r, policyId2);

      // Submit Bind, start a background refresh while it is in flight, then reject with 409.
      await act(async () => {
        void buttonByTestId(r, 'key-gov-bind-submit').props.onClick();
      });
      await act(async () => {
        docTarget.dispatchEvent(new Event('visibilitychange'));
      });
      await act(async () => {
        firstBind.reject(new PublicApiError('http', 409, undefined, 'governance_revision_conflict'));
        await Promise.resolve();
        await Promise.resolve();
      });
      expect(byTestId(r, 'key-gov-bind-conflict')).toBeTruthy();
      expect(buttonByTestId(r, 'key-gov-bind-reload-btn').props.disabled).toBe(false);

      // Pre-409 in-flight response resolves now -> must be discarded.
      await act(async () => {
        pre409Load.resolve(effectivePolicy({ governanceRevision: 999 }));
        await Promise.resolve();
        await Promise.resolve();
      });
      expect(allByTestId(r, 'key-gov-bind-drift')).toHaveLength(0);
      expect(byTestId(r, 'key-gov-bind-conflict')).toBeTruthy();

      // Post-409 background refresh resolves -> does not clear conflict or unlock submit.
      await act(async () => {
        docTarget.dispatchEvent(new Event('visibilitychange'));
        await Promise.resolve();
        await Promise.resolve();
      });
      expect(byTestId(r, 'key-gov-bind-conflict')).toBeTruthy();
      expect(allByTestId(r, 'key-gov-bind-reconfirm-btn')).toHaveLength(0);
      expect(buttonByTestId(r, 'key-gov-bind-submit').props.disabled).toBe(true);

      // Explicit reload + reconfirm required before retry.
      await act(async () => buttonByTestId(r, 'key-gov-bind-reload-btn').props.onClick());
      await flush();
      expect(byTestId(r, 'key-gov-bind-drift')).toBeTruthy();
      expect(buttonByTestId(r, 'key-gov-bind-submit').props.disabled).toBe(true);

      await act(async () => buttonByTestId(r, 'key-gov-bind-reconfirm-btn').props.onClick());
      expect(buttonByTestId(r, 'key-gov-bind-submit').props.disabled).toBe(false);
      await act(async () => buttonByTestId(r, 'key-gov-bind-submit').props.onClick());
      await flush();
      expect(bind).toHaveBeenLastCalledWith(keyId, {
        policyId: policyId2,
        enabled: true,
        expectedBindingRevision: 2,
        expectedPolicyId: policyId,
      });
      expect(allByTestId(r, 'key-gov-bind-subview')).toHaveLength(0);
    });

    it('keeps main-view conflict state when switching SubViews, and clears it on explicit refresh', async () => {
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

      await openBind(r, 'key-gov-bind-btn');
      await selectBindPolicy(r, policyId2);
      await act(async () => buttonByTestId(r, 'key-gov-bind-submit').props.onClick());
      await flush();

      // Cancel without reloading -> main-view conflict prompt persists.
      await clickCancel(r);
      expect(byTestId(r, 'gov-conflict-prompt')).toBeTruthy();

      // Opening and cancelling Pause must not erase the unresolved conflict prompt.
      await act(async () => buttonByTestId(r, 'key-gov-pause-btn').props.onClick());
      expect(byTestId(r, 'key-gov-pause-subview')).toBeTruthy();
      await clickCancel(r);
      expect(byTestId(r, 'gov-conflict-prompt')).toBeTruthy();

      // Click the page-level Refresh, then supersede it with a background refreshToken refresh.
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
    });
  });
});
