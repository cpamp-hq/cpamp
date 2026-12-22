// Stage 5A GovernancePoliciesPanel tests: P01 list/search/filter/view,
// P02 create + FC-01 validation, P03/P03K detail + bound keys + unbind CAS,
// P05 edit impact confirmation + revision conflict, P06 clone stripping ids,
// P06B bound delete guard, P06D unbound delete, readOnly writes.
import type { ReactNode } from 'react';
import { act, create, type ReactTestInstance, type ReactTestRenderer } from 'react-test-renderer';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { GovernancePoliciesPanel } from './GovernancePoliciesPanel';
import {
  createGovernanceApi,
  type CreatePolicyRequest,
  type GovernanceApi,
  type PolicyBindingSummaryItem,
  type PolicyView,
  type UpdatePolicyRequest,
} from '../governanceApi';
import { PublicApiError, type FullWebCredential, type PublicApiClient } from '../publicApi';
import { setFullWebLanguage } from '../../i18n/fullweb';

vi.mock('@/components/ui/Modal', () => ({
  Modal: ({
    open,
    title,
    children,
    footer,
  }: {
    open: boolean;
    title?: ReactNode;
    children?: ReactNode;
    footer?: ReactNode;
  }) =>
    open ? (
      <div data-testid="mock-modal" data-modal-title={typeof title === 'string' ? title : ''}>
        <div>{title}</div>
        {children}
        {footer}
      </div>
    ) : null,
}));

vi.mock('@/components/ui/Drawer', () => ({
  Drawer: ({
    open,
    title,
    children,
    footer,
  }: {
    open: boolean;
    title?: ReactNode;
    children?: ReactNode;
    footer?: ReactNode;
  }) =>
    open ? (
      <div data-testid="mock-drawer">
        <div>{title}</div>
        {children}
        {footer}
      </div>
    ) : null,
}));

vi.mock('@/components/ui/SegmentedTabs', () => ({
  SegmentedTabs: ({
    items,
    activeTab,
    onChange,
  }: {
    items: Array<{ id: string; label: ReactNode; testId?: string }>;
    activeTab: string;
    onChange?: (id: string) => void;
  }) => (
    <div data-testid="mock-tabs">
      {items.map((item) => (
        <button
          key={item.id}
          type="button"
          data-testid={item.testId}
          data-active={String(item.id === activeTab)}
          onClick={() => onChange?.(item.id)}
        >
          {item.label}
        </button>
      ))}
    </div>
  ),
}));

const credential: FullWebCredential = { kind: 'admin', value: 'admin-memory' };
const policyId = 'a'.repeat(32);
const policyId2 = 'b'.repeat(32);
const policyId3 = 'c'.repeat(32);
const keyId = 'd'.repeat(32);

function makePolicy(overrides: Partial<PolicyView> = {}): PolicyView {
  return {
    id: policyId,
    name: 'Team production',
    revision: 3,
    state: 'active',
    enforcement: 'soft',
    action: 'reject',
    rules: [
      {
        id: 'r1'.repeat(16),
        metric: 'request',
        enforcement: 'soft',
        action: 'reject',
        durability: 'none',
        limitValue: 100,
        window: { kind: 'rolling', durationMs: 60000 },
      },
    ],
    traffic: { rpm: 60, burst: 10, maxConcurrent: 4 },
    modelAccess: {
      ruleId: 'r2'.repeat(16),
      mode: 'allowlist',
      models: ['gpt-5'],
      denyReservedPrefixes: true,
    },
    ipAccess: { ruleId: 'r3'.repeat(16), mode: 'allowlist', cidrs: ['10.0.0.0/8'] },
    endpointAccess: {
      ruleId: 'r4'.repeat(16),
      mode: 'allowlist',
      protocols: ['openai_chat'],
      endpoints: ['/v1/chat/completions'],
      denyUngovernedSpecialPaths: true,
    },
    boundKeyCount: 0,
    createdAtMs: 1000,
    updatedAtMs: 2000,
    ...overrides,
  };
}

const boundPolicy: PolicyView = makePolicy({
  id: policyId2,
  name: 'Bound policy',
  revision: 2,
  boundKeyCount: 2,
  rules: [
    {
      id: 'b1'.repeat(16),
      metric: 'request',
      enforcement: 'hard',
      action: 'reject',
      durability: 'runtime_local',
      limitValue: 1000,
      window: { kind: 'rolling', durationMs: 60000 },
    },
  ],
});

const mixedPolicy: PolicyView = makePolicy({
  id: policyId3,
  name: 'Mixed policy',
  revision: 1,
  boundKeyCount: 0,
  rules: [
    {
      metric: 'request',
      enforcement: 'observed',
      action: 'notify',
      durability: 'none',
      limitValue: 100,
      window: { kind: 'rolling', durationMs: 60000 },
    },
    {
      metric: 'token',
      enforcement: 'soft',
      action: 'reject',
      durability: 'none',
      limitValue: 10000,
      window: { kind: 'rolling', durationMs: 60000 },
    },
  ],
});

const bindings: PolicyBindingSummaryItem[] = [
  {
    apiKeyId: keyId,
    keyName: 'Team key',
    maskedPreview: 'cpamp_sk_…cccc',
    lifecycle: 'active',
    paused: false,
    bindingRevision: 5,
    enabled: true,
    createdAtMs: 1000,
    updatedAtMs: 2000,
  },
];

type Handlers = {
  listPolicies?: () => PolicyView[];
  listPolicyBindings?: (id: string) => { policyId: string; bindings: PolicyBindingSummaryItem[] };
  createPolicy?: (body: CreatePolicyRequest) => PolicyView;
  updatePolicy?: (id: string, body: UpdatePolicyRequest) => PolicyView;
  deletePolicy?: (resource: string) => void;
  unbind?: (resource: string) => void;
  setState?: (id: string, body: unknown) => PolicyView;
};

function asCreateRequest(value: unknown): CreatePolicyRequest {
  if (!value || typeof value !== 'object' || !('name' in value) || typeof value.name !== 'string') {
    throw new Error('unexpected create request body');
  }
  return value as CreatePolicyRequest;
}

function asUpdateRequest(value: unknown): UpdatePolicyRequest {
  const base = asCreateRequest(value);
  if (
    !value ||
    typeof value !== 'object' ||
    !('expectedRevision' in value) ||
    typeof value.expectedRevision !== 'number'
  ) {
    throw new Error('unexpected update request body');
  }
  return { ...base, expectedRevision: value.expectedRevision };
}

function makeApi(handlers: Handlers = {}) {
  const created: CreatePolicyRequest[] = [];
  const updated: Array<{ id: string; body: UpdatePolicyRequest }> = [];
  const deleted: string[] = [];
  const stateCalls: Array<{ id: string; body: unknown }> = [];
  const unbindCalls: string[] = [];

  const get = vi.fn(async (resource: string) => {
    if (resource === 'cpamp/governance/policies') {
      return {
        policies: handlers.listPolicies
          ? handlers.listPolicies()
          : [makePolicy(), boundPolicy, mixedPolicy],
      };
    }
    const bindMatch = /^cpamp\/governance\/policies\/([^/]+)\/bindings$/.exec(resource);
    if (bindMatch) {
      return handlers.listPolicyBindings
        ? handlers.listPolicyBindings(bindMatch[1])
        : { policyId: bindMatch[1], bindings };
    }
    const policyMatch = /^cpamp\/governance\/policies\/([^/]+)$/.exec(resource);
    if (policyMatch) {
      const found = [makePolicy(), boundPolicy, mixedPolicy].find((p) => p.id === policyMatch[1]);
      return found ?? makePolicy();
    }
    return {};
  });

  const post = vi.fn(async (resource: string, body: unknown) => {
    if (resource === 'cpamp/governance/policies') {
      const request = asCreateRequest(body);
      created.push(request);
      return {
        policy: handlers.createPolicy
          ? handlers.createPolicy(request)
          : makePolicy({ name: 'Created' }),
        enforcementStatus: 'pending',
      };
    }
    const stateMatch = /^cpamp\/governance\/policies\/([^/]+)\/state$/.exec(resource);
    if (stateMatch) {
      stateCalls.push({ id: stateMatch[1], body });
      return {
        policy: handlers.setState
          ? handlers.setState(stateMatch[1], body)
          : makePolicy({ id: stateMatch[1], state: 'disabled', revision: 4 }),
        enforcementStatus: 'pending',
      };
    }
    return {};
  });

  const put = vi.fn(async (resource: string, body: unknown) => {
    const match = /^cpamp\/governance\/policies\/([^/]+)$/.exec(resource);
    if (match) {
      const request = asUpdateRequest(body);
      updated.push({ id: match[1], body: request });
      return {
        policy: handlers.updatePolicy
          ? handlers.updatePolicy(match[1], request)
          : makePolicy({ id: match[1], revision: 4, name: request.name }),
        enforcementStatus: 'pending',
      };
    }
    return {};
  });

  const del = vi.fn(async (resource: string) => {
    deleted.push(resource);
    if (resource.startsWith('api-keys/')) {
      unbindCalls.push(resource);
      if (handlers.unbind) handlers.unbind(resource);
      return {};
    }
    if (handlers.deletePolicy) handlers.deletePolicy(resource);
    return {};
  });

  const client: PublicApiClient = {
    get: get as unknown as PublicApiClient['get'],
    post: post as unknown as PublicApiClient['post'],
    put: put as unknown as PublicApiClient['put'],
    delete: del as unknown as NonNullable<PublicApiClient['delete']>,
  };
  return {
    api: createGovernanceApi(client, credential),
    created,
    updated,
    deleted,
    stateCalls,
    unbindCalls,
    get,
    post,
    put,
    del,
  };
}

describe('GovernancePoliciesPanel', () => {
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
    extra: {
      readOnly?: boolean;
      onNavigateToKey?: (id: string) => void;
      onDataChanged?: () => void;
    } = {}
  ) {
    await act(async () => {
      renderer = create(
        <GovernancePoliciesPanel
          api={api}
          lang="en"
          readOnly={extra.readOnly ?? false}
          onNavigateToKey={extra.onNavigateToKey}
          onDataChanged={extra.onDataChanged}
        />
      );
    });
    // Flush the initial listPolicies promise.
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    return renderer!;
  }

  function matches(r: ReactTestRenderer, id: string): ReactTestInstance[] {
    return r.root
      .findAll((node) => node.props['data-testid'] === id)
      .filter((node) => typeof node.type === 'string');
  }
  function byTestId(r: ReactTestRenderer, id: string): ReactTestInstance {
    return matches(r, id)[0];
  }
  function allByTestId(r: ReactTestRenderer, id: string): ReactTestInstance[] {
    return matches(r, id);
  }
  function collectText(node: ReactTestInstance | string): string {
    if (typeof node === 'string') return node;
    return node.children.map((child) => collectText(child)).join(' ');
  }
  function textOf(node: ReactTestInstance): string {
    return node ? collectText(node) : '';
  }
  function fullText(r: ReactTestRenderer): string {
    return JSON.stringify(r.toJSON());
  }
  function buttonByText(r: ReactTestRenderer, needle: string): ReactTestInstance {
    return r.root
      .findAll((node) => node.type === 'button' && collectText(node).includes(needle))[0];
  }
  async function flush() {
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
  }
  async function setInput(r: ReactTestRenderer, testId: string, value: string) {
    const node = byTestId(r, testId);
    await act(async () => node.props.onChange({ target: { value } }));
  }
  async function click(r: ReactTestRenderer, testId: string) {
    const node = byTestId(r, testId);
    await act(async () => node.props.onClick());
    await flush();
  }

  // ---- P01 list / search / filter / card-table toggle ----

  it('P01: renders policies in table view with summary, enforcement mix, bound count and state', async () => {
    const { api } = makeApi();
    const r = await mount(api);

    expect(allByTestId(r, 'policy-table-view').length).toBe(1);
    expect(allByTestId(r, `policy-row-${policyId}`).length).toBe(1);
    expect(allByTestId(r, `policy-row-${boundPolicy.id}`).length).toBe(1);
    expect(allByTestId(r, `policy-row-${mixedPolicy.id}`).length).toBe(1);
    // Mixed enforcement badge is explicit.
    expect(textOf(byTestId(r, `policy-enforcement-${mixedPolicy.id}`))).toContain('Mixed');
    // Bound key count.
    expect(byTestId(r, `policy-bound-count-${boundPolicy.id}`).props.children).toBe(2);
    // Readable rule summary chips.
    expect(fullText(r)).toContain('Requests 100');
  });

  it('P01: search filters by name', async () => {
    const { api } = makeApi();
    const r = await mount(api);
    await setInput(r, 'policy-search-input', 'bound');
    expect(allByTestId(r, `policy-row-${boundPolicy.id}`).length).toBe(1);
    expect(allByTestId(r, `policy-row-${policyId}`).length).toBe(0);

    await setInput(r, 'policy-search-input', 'zzz-no-match');
    expect(allByTestId(r, 'policy-filter-empty').length).toBe(1);
  });

  it('P01: filters by binding status and enforcement mode', async () => {
    const { api } = makeApi();
    const r = await mount(api);

    const bindSelect = byTestId(r, 'policy-binding-filter');
    await act(async () => bindSelect.props.onChange({ target: { value: 'bound' } }));
    expect(allByTestId(r, `policy-row-${boundPolicy.id}`).length).toBe(1);
    expect(allByTestId(r, `policy-row-${policyId}`).length).toBe(0);

    // Reset binding filter, then filter by mixed enforcement.
    await act(async () => bindSelect.props.onChange({ target: { value: 'all' } }));
    const enforceSelect = byTestId(r, 'policy-enforcement-filter');
    await act(async () => enforceSelect.props.onChange({ target: { value: 'mixed' } }));
    expect(allByTestId(r, `policy-row-${mixedPolicy.id}`).length).toBe(1);
    expect(allByTestId(r, `policy-row-${boundPolicy.id}`).length).toBe(0);
  });

  it('P01: switches between table and card views', async () => {
    const { api } = makeApi();
    const r = await mount(api);
    expect(allByTestId(r, 'policy-table-view').length).toBe(1);
    await click(r, 'policy-view-card');
    expect(allByTestId(r, 'policy-card-view').length).toBe(1);
    expect(allByTestId(r, `policy-card-${policyId}`).length).toBe(1);
    await click(r, 'policy-view-table');
    expect(allByTestId(r, 'policy-table-view').length).toBe(1);
  });

  it('P01: refresh reloads policies', async () => {
    let calls = 0;
    const { api } = makeApi({
      listPolicies: () => {
        calls += 1;
        return [makePolicy()];
      },
    });
    const r = await mount(api);
    expect(calls).toBe(1);
    await click(r, 'policy-refresh');
    expect(calls).toBe(2);
  });

  it('P01: empty policy list shows empty state', async () => {
    const { api } = makeApi({ listPolicies: () => [] });
    const r = await mount(api);
    expect(allByTestId(r, 'policy-empty').length).toBe(1);
  });

  // ---- P02 create + FC-01 validation ----

  it('P02: creates a policy with an observed request quota rule', async () => {
    const { api, created } = makeApi();
    const r = await mount(api);

    await click(r, 'policy-create');
    expect(allByTestId(r, 'policy-editor-form').length).toBe(1);

    await setInput(r, 'policy-name-input', 'New policy');
    await click(r, 'policy-add-rule');
    await setInput(r, 'policy-rule-limit-0', '100');

    await click(r, 'policy-editor-submit');
    await flush();

    expect(created).toHaveLength(1);
    const body = created[0];
    expect(body.name).toBe('New policy');
    expect(body.rules).toHaveLength(1);
    expect(body.rules?.[0]).toMatchObject({
      metric: 'request',
      enforcement: 'observed',
      action: 'notify',
      durability: 'none',
      limitValue: 100,
    });
  });

  it('P02: FC-01 blocks cost+soft (cost only allows observed+notify+none)', async () => {
    const { api, created } = makeApi();
    const r = await mount(api);
    await click(r, 'policy-create');
    await setInput(r, 'policy-name-input', 'Cost policy');
    await click(r, 'policy-add-rule');
    await setInput(r, 'policy-rule-limit-0', '100');
    // Switch metric to cost.
    const metricSelect = byTestId(r, 'policy-rule-metric-0');
    await act(async () => metricSelect.props.onChange({ target: { value: 'cost' } }));
    // cost allows only 'observed' enforcement — no soft/hard option.
    const enforcementSelect = byTestId(r, 'policy-rule-enforcement-0');
    const optionValues = enforcementSelect.findAllByType('option').map((o) => o.props.value);
    expect(optionValues).toEqual(['observed']);
    expect(byTestId(r, 'policy-rule-cost-caveat-0')).toBeDefined();
    expect(fullText(r)).toContain('observed-only');

    await click(r, 'policy-editor-submit');
    await flush();
    // Cost + observed is legal and submits; cost + soft cannot even be selected.
    expect(created).toHaveLength(1);
    expect(created[0].rules?.[0]).toMatchObject({
      metric: 'cost',
      enforcement: 'observed',
    });
  });

  it('P02: FC-01 blocks token+hard (never offered; hard coerced/rejected)', async () => {
    const { api, created } = makeApi();
    const r = await mount(api);
    await click(r, 'policy-create');
    await setInput(r, 'policy-name-input', 'Token policy');
    await click(r, 'policy-add-rule');
    await setInput(r, 'policy-rule-limit-0', '100');

    // Token metric: enforcement options are observed + soft (no hard).
    const metricSelect = byTestId(r, 'policy-rule-metric-0');
    await act(async () => metricSelect.props.onChange({ target: { value: 'token' } }));
    const enforcementSelect = byTestId(r, 'policy-rule-enforcement-0');
    const optionValues = enforcementSelect.findAllByType('option').map((o) => o.props.value);
    expect(optionValues).toEqual(['observed', 'soft']);
    expect(optionValues).not.toContain('hard');
    // Token-hard HOLD note is displayed.
    expect(byTestId(r, 'policy-rule-token-hard-hold-0')).toBeDefined();

    // Attempting to select hard is coerced out of the illegal state.
    await act(async () => enforcementSelect.props.onChange({ target: { value: 'hard' } }));
    expect(byTestId(r, 'policy-rule-enforcement-0').props.value).not.toBe('hard');

    await click(r, 'policy-editor-submit');
    await flush();
    expect(created).toHaveLength(1);
    expect(created[0].rules?.[0]?.enforcement).toBe('observed');
  });

  it('P02: FC-01 blocks rolling hard request limit above 10000', async () => {
    const { api, created } = makeApi();
    const r = await mount(api);
    await click(r, 'policy-create');
    await setInput(r, 'policy-name-input', 'Hard policy');
    await click(r, 'policy-add-rule');
    await setInput(r, 'policy-rule-limit-0', '100');

    // Enforcement 'hard' on request.
    const enforcementSelect = byTestId(r, 'policy-rule-enforcement-0');
    await act(async () => enforcementSelect.props.onChange({ target: { value: 'hard' } }));
    // Durability defaults to runtime_local and is a real select for request+hard.
    const durabilitySelect = byTestId(r, 'policy-rule-durability-0');
    expect(durabilitySelect.props.value).toBe('runtime_local');
    expect(
      durabilitySelect.findAllByType('option').map((option) => option.props.value)
    ).toEqual(['runtime_local', 'crash_durable']);
    // Restart caveat shown.
    expect(byTestId(r, 'policy-rule-restart-caveat-0')).toBeDefined();

    // Switch to crash_durable through the select; the caveat disappears.
    await act(async () =>
      durabilitySelect.props.onChange({ target: { value: 'crash_durable' } })
    );
    expect(allByTestId(r, 'policy-rule-restart-caveat-0').length).toBe(0);
    // Switch back to runtime_local for the limit check below.
    await act(async () =>
      byTestId(r, 'policy-rule-durability-0').props.onChange({ target: { value: 'runtime_local' } })
    );

    // Set above 10000 -> blocked.
    await setInput(r, 'policy-rule-limit-0', '10001');
    await click(r, 'policy-editor-submit');
    await flush();
    expect(created).toHaveLength(0);
    expect(allByTestId(r, 'policy-rule-error-0').length).toBe(1);
    expect(textOf(byTestId(r, 'policy-rule-error-0'))).toContain('10000');

    // 10000 is accepted.
    await setInput(r, 'policy-rule-limit-0', '10000');
    await click(r, 'policy-editor-submit');
    await flush();
    expect(created).toHaveLength(1);
    expect(created[0].rules?.[0]).toMatchObject({
      enforcement: 'hard',
      durability: 'runtime_local',
      limitValue: 10000,
    });
  });

  it('P02: validates burst requires positive base rate and IP denylist requires CIDR', async () => {
    const { api, created } = makeApi();
    const r = await mount(api);
    await click(r, 'policy-create');
    await setInput(r, 'policy-name-input', 'Validation policy');

    // Open traffic section and set burst without rpm.
    // Section toggles are buttons with aria-expanded; find traffic summary button by text.
    const trafficToggle = buttonByText(r, 'Traffic limits');
    expect(trafficToggle).toBeDefined();
    await act(async () => trafficToggle.props.onClick());
    await setInput(r, 'policy-traffic-burst', '10');
    // Open access section and enable IP denylist with no CIDRs.
    const accessToggle = buttonByText(r, 'Access scope');
    await act(async () => accessToggle.props.onClick());
    const ipEnable = byTestId(r, 'policy-ip-access-enabled');
    await act(async () => ipEnable.props.onChange({ target: { checked: true } }));
    const ipMode = byTestId(r, 'policy-ip-access-mode');
    await act(async () => ipMode.props.onChange({ target: { value: 'denylist' } }));

    await click(r, 'policy-editor-submit');
    await flush();
    expect(created).toHaveLength(0);
    expect(allByTestId(r, 'policy-traffic-error').length).toBe(1);
    expect(allByTestId(r, 'policy-access-errors').length).toBe(1);
  });

  it('P02: rejects unsafe / out-of-bounds numeric fields client-side with zero API calls', async () => {
    const { api, created } = makeApi();
    const r = await mount(api);
    await click(r, 'policy-create');
    await setInput(r, 'policy-name-input', 'Bounds policy');
    await click(r, 'policy-add-rule');

    // limitValue above Number.MAX_SAFE_INTEGER (silently rounded by Number())
    // and exponent notation must be rejected without any createPolicy call.
    await setInput(r, 'policy-rule-limit-0', '9007199254740993');
    await click(r, 'policy-editor-submit');
    await flush();
    expect(created).toHaveLength(0);
    expect(allByTestId(r, 'policy-rule-error-0').length).toBe(1);

    await setInput(r, 'policy-rule-limit-0', '1e20');
    await click(r, 'policy-editor-submit');
    await flush();
    expect(created).toHaveLength(0);
    await setInput(r, 'policy-rule-limit-0', '100');

    // Traffic Go int fields cap at int32; maxRequestBodyBytes caps at 512 MiB.
    const trafficToggle = buttonByText(r, 'Traffic limits');
    await act(async () => trafficToggle.props.onClick());

    await setInput(r, 'policy-traffic-rpm', '2147483648');
    await click(r, 'policy-editor-submit');
    await flush();
    expect(created).toHaveLength(0);
    expect(allByTestId(r, 'policy-traffic-error').length).toBe(1);

    await setInput(r, 'policy-traffic-rpm', '2147483647');
    await setInput(r, 'policy-traffic-maxRequestBodyBytes', '536870913');
    await click(r, 'policy-editor-submit');
    await flush();
    expect(created).toHaveLength(0);
    expect(allByTestId(r, 'policy-traffic-error').length).toBe(1);

    // Per-model traffic fields share the int32 bound.
    await setInput(r, 'policy-traffic-maxRequestBodyBytes', '536870912');
    await click(r, 'policy-add-model-limit');
    await setInput(r, 'policy-model-limit-0-model', 'gpt-5');
    await setInput(r, 'policy-model-limit-0-rps', '2147483648');
    await click(r, 'policy-editor-submit');
    await flush();
    expect(created).toHaveLength(0);
    expect(allByTestId(r, 'policy-traffic-error').length).toBe(1);

    // Boundary values are accepted and submitted exactly.
    await setInput(r, 'policy-model-limit-0-rps', '2147483647');
    await click(r, 'policy-editor-submit');
    await flush();
    expect(created).toHaveLength(1);
    expect(created[0].traffic).toMatchObject({
      rpm: 2147483647,
      maxRequestBodyBytes: 536870912,
      modelLimits: [{ model: 'gpt-5', rps: 2147483647 }],
    });
  });

  // ---- P03 / P03K detail drawer + bound keys ----

  it('P03: opening policy name shows detail drawer with rules & access and independent accounting label', async () => {
    const { api } = makeApi();
    const r = await mount(api);
    await click(r, `policy-open-${policyId}`);

    expect(allByTestId(r, 'mock-drawer').length).toBe(1);
    expect(allByTestId(r, 'policy-detail-drawer').length).toBe(1);
    expect(allByTestId(r, 'policy-detail-rules-tab').length).toBe(1);
    // Independent per-key accounting label.
    expect(fullText(r)).toContain('independent per-key accounting');
    // entry_requested_model label (NOT final channel isolation).
    expect(fullText(r)).toContain('Entry requested model');
    // Rules, ACLs, traffic sections rendered.
    expect(allByTestId(r, 'policy-detail-model-access').length).toBe(1);
    expect(allByTestId(r, 'policy-detail-ip-access').length).toBe(1);
    expect(allByTestId(r, 'policy-detail-endpoint-access').length).toBe(1);
    expect(allByTestId(r, 'policy-detail-traffic').length).toBe(1);
  });

  it('P03: detail drawer shows mixed enforcement badge for mixed policies', async () => {
    const { api } = makeApi();
    const r = await mount(api);
    await click(r, `policy-open-${mixedPolicy.id}`);
    expect(allByTestId(r, 'policy-detail-mixed-mode').length).toBe(1);
  });

  it('P03K: bound keys tab loads bindings, shows key name/masked/revision/lifecycle and jumps to key', async () => {
    const onNavigateToKey = vi.fn();
    const { api } = makeApi();
    const r = await mount(api, { onNavigateToKey });
    await click(r, `policy-open-${boundPolicy.id}`);

    // Switch to Bound Keys tab via mocked SegmentedTabs.
    await click(r, 'policy-detail-tab-boundKeys');
    await flush();

    expect(allByTestId(r, 'policy-detail-bound-keys-tab').length).toBe(1);
    expect(allByTestId(r, `policy-binding-row-${keyId}`).length).toBe(1);
    expect(fullText(r)).toContain('Team key');
    expect(fullText(r)).toContain('cpamp_sk_…cccc');
    expect(byTestId(r, `policy-binding-revision-${keyId}`).props.children).toBe(5);

    // Click-to-jump calls onNavigateToKey(apiKeyId).
    await click(r, `policy-binding-jump-${keyId}`);
    expect(onNavigateToKey).toHaveBeenCalledWith(keyId);
  });

  it('P03K: unbind sends expectedBindingRevision + expectedPolicyId (CAS) and removes the row', async () => {
    const { api, unbindCalls } = makeApi();
    const r = await mount(api);
    await click(r, `policy-open-${boundPolicy.id}`);
    await click(r, 'policy-detail-tab-boundKeys');
    await flush();

    await click(r, `policy-binding-unbind-${keyId}`);
    await flush();

    expect(unbindCalls).toHaveLength(1);
    expect(unbindCalls[0]).toContain(`api-keys/${keyId}/policy?`);
    expect(unbindCalls[0]).toContain('expectedBindingRevision=5');
    expect(unbindCalls[0]).toContain(`expectedPolicyId=${boundPolicy.id}`);
    expect(allByTestId(r, `policy-binding-row-${keyId}`).length).toBe(0);
    expect(allByTestId(r, 'policy-bindings-empty').length).toBe(1);
  });

  it('P03K: unbind revision conflict surfaces stale-revision banner', async () => {
    const { api } = makeApi({
      unbind: () => {
        throw new PublicApiError('http', 409, undefined, 'governance_revision_conflict');
      },
    });
    const r = await mount(api);
    await click(r, `policy-open-${boundPolicy.id}`);
    await click(r, 'policy-detail-tab-boundKeys');
    await flush();
    await click(r, `policy-binding-unbind-${keyId}`);
    await flush();
    expect(allByTestId(r, 'policy-unbind-error').length).toBe(1);
  });

  // ---- P05 edit impact confirmation + revision conflict ----

  it('P05: editing a bound policy shows impact confirmation before saving, then updates with expectedRevision', async () => {
    const { api, updated } = makeApi();
    const r = await mount(api);
    await click(r, `policy-edit-${boundPolicy.id}`);
    await setInput(r, 'policy-name-input', 'Bound policy renamed');
    await click(r, 'policy-editor-submit');

    // Impact step shown; update NOT yet called.
    expect(allByTestId(r, 'policy-impact-step').length).toBe(1);
    expect(allByTestId(r, 'policy-impact-notice').length).toBe(1);
    expect(fullText(r)).toContain('2 bound API key');
    expect(fullText(r)).toContain('Existing usage is not cleared');
    expect(updated).toHaveLength(0);

    // Confirm the impact step.
    await click(r, 'policy-impact-confirm');
    await flush();
    expect(updated).toHaveLength(1);
    expect(updated[0].id).toBe(boundPolicy.id);
    expect(updated[0].body.expectedRevision).toBe(2);
    expect(updated[0].body.name).toBe('Bound policy renamed');
  });

  it('P05: editing an unbound policy saves directly without impact step', async () => {
    const { api, updated } = makeApi();
    const r = await mount(api);
    await click(r, `policy-edit-${policyId}`);
    await setInput(r, 'policy-name-input', 'Renamed unbound');
    await click(r, 'policy-editor-submit');
    await flush();
    expect(allByTestId(r, 'policy-impact-step').length).toBe(0);
    expect(updated).toHaveLength(1);
    expect(updated[0].body.expectedRevision).toBe(3);
  });

  it('P05: revision conflict on update (409) displays conflict error and reload prompt remains', async () => {
    const { api } = makeApi({
      updatePolicy: () => {
        throw new PublicApiError('http', 409, undefined, 'governance_revision_conflict');
      },
    });
    const r = await mount(api);
    await click(r, `policy-edit-${policyId}`);
    await setInput(r, 'policy-name-input', 'Renamed conflict');
    await click(r, 'policy-editor-submit');
    await flush();
    expect(allByTestId(r, 'policy-editor-error').length).toBe(1);
    expect(fullText(r)).toContain('changed elsewhere');
  });

  it('P05: toggle state revision conflict shows reload banner', async () => {
    const { api } = makeApi({
      setState: () => {
        throw new PublicApiError('http', 409, undefined, 'governance_revision_conflict');
      },
    });
    const r = await mount(api);
    await click(r, `policy-toggle-${policyId}`);
    await flush();
    expect(allByTestId(r, 'policy-conflict-banner').length).toBe(1);
  });

  // ---- P06 clone ----

  it('P06: copy opens create modal in clone mode with notice and strips all rule IDs', async () => {
    const { api, created } = makeApi();
    const r = await mount(api);
    await click(r, `policy-copy-${boundPolicy.id}`);

    expect(allByTestId(r, 'policy-clone-notice').length).toBe(1);
    expect(fullText(r)).toContain('new IDs');
    expect(fullText(r)).toContain('NOT copied');
    // Cloned name carries suffix.
    expect(byTestId(r, 'policy-name-input').props.value).toBe('Bound policy (copy)');

    await click(r, 'policy-editor-submit');
    await flush();
    expect(created).toHaveLength(1);
    const serialized = JSON.stringify(created[0]);
    // Existing rule id must be stripped.
    expect(serialized).not.toContain('b1'.repeat(16));
    expect(serialized).not.toContain('"id"');
    expect(serialized).not.toContain('ruleId');
    expect(serialized).toContain('Bound policy (copy)');
  });

  // ---- P06B delete guard when boundKeyCount > 0 ----

  it('P06B: deleting a bound policy is blocked and offers opening bound keys', async () => {
    const { api, deleted } = makeApi();
    const r = await mount(api);
    await click(r, `policy-delete-${boundPolicy.id}`);

    expect(allByTestId(r, 'policy-delete-guard').length).toBe(1);
    expect(allByTestId(r, 'policy-delete-confirm').length).toBe(0);
    expect(fullText(r)).toContain('2');

    // Open bound keys from guard -> drawer bound keys tab.
    await click(r, 'policy-delete-guard-open-bindings');
    expect(allByTestId(r, 'mock-drawer').length).toBe(1);
    expect(allByTestId(r, 'policy-detail-bound-keys-tab').length).toBe(1);
    expect(deleted).toHaveLength(0);
  });

  it('P06B: backend 409 governance_policy_in_use keeps delete blocked', async () => {
    const { api } = makeApi({
      deletePolicy: () => {
        throw new PublicApiError('http', 409, undefined, 'governance_policy_in_use');
      },
    });
    const r = await mount(api);
    await click(r, `policy-delete-${policyId}`);
    // Unbound -> confirm available.
    expect(allByTestId(r, 'policy-delete-confirm').length).toBe(1);
    await click(r, 'policy-delete-confirm');
    await flush();
    expect(allByTestId(r, 'policy-delete-guard').length).toBe(1);
  });

  // ---- P06D unbound delete ----

  it('P06D: deleting an unbound policy confirms permanence, retains audit history, and deletes with expectedRevision', async () => {
    const { api, deleted } = makeApi();
    const r = await mount(api);
    await click(r, `policy-delete-${policyId}`);

    expect(allByTestId(r, 'policy-delete-confirm-text').length).toBe(1);
    expect(allByTestId(r, 'policy-delete-audit-note').length).toBe(1);
    expect(fullText(r)).toContain('permanent');
    expect(fullText(r)).toContain('audit history');

    await click(r, 'policy-delete-confirm');
    await flush();
    expect(deleted).toHaveLength(1);
    expect(deleted[0]).toContain(`cpamp/governance/policies/${policyId}`);
    expect(deleted[0]).toContain('expectedRevision=3');
    expect(allByTestId(r, 'policy-delete-modal').length).toBe(0);
  });

  // ---- readOnly disabled writes ----

  it('readOnly: disables create, edit, copy, toggle, delete and detail write actions', async () => {
    const { api } = makeApi();
    const r = await mount(api, { readOnly: true });
    expect(byTestId(r, 'policy-create').props.disabled).toBe(true);
    expect(byTestId(r, `policy-edit-${policyId}`).props.disabled).toBe(true);
    expect(byTestId(r, `policy-copy-${policyId}`).props.disabled).toBe(true);
    expect(byTestId(r, `policy-toggle-${policyId}`).props.disabled).toBe(true);
    expect(byTestId(r, `policy-delete-${policyId}`).props.disabled).toBe(true);

    // Opening detail still works; footer actions disabled.
    await click(r, `policy-open-${boundPolicy.id}`);
    expect(byTestId(r, 'policy-detail-edit').props.disabled).toBe(true);
    expect(byTestId(r, 'policy-detail-copy').props.disabled).toBe(true);
    expect(byTestId(r, 'policy-detail-delete').props.disabled).toBe(true);
  });

  // ---- Stage 5B-1: TR-07 queue & AC-06 schedule access ----

  it('Stage 5B-1: validates policy queue pairing/bounds/concurrency and submits TR-07 queue + AC-06 cross-midnight schedule', async () => {
    const { api, created } = makeApi();
    const r = await mount(api);
    await click(r, 'policy-create');
    await setInput(r, 'policy-name-input', 'Queued scheduled policy');

    // Expand Traffic and Access sections.
    const toggles = r.root
      .findAllByType('button')
      .filter((b) => typeof b.props['aria-expanded'] === 'boolean');
    const accessToggle = toggles.find((b) => collectText(b).includes('Access'));
    const trafficToggle = toggles.find((b) => collectText(b).includes('Traffic'));
    expect(accessToggle).toBeTruthy();
    expect(trafficToggle).toBeTruthy();
    await act(async () => {
      accessToggle!.props.onClick();
      trafficToggle!.props.onClick();
    });

    // Queue depth without timeout -> paired error.
    await setInput(r, 'policy-traffic-queueMaxDepth', '16');
    await click(r, 'policy-editor-submit');
    expect(allByTestId(r, 'policy-traffic-error')).toHaveLength(1);
    expect(created).toHaveLength(0);

    // Queue paired without concurrency limit -> concurrency error.
    await setInput(r, 'policy-traffic-queueTimeoutMs', '5000');
    await click(r, 'policy-editor-submit');
    expect(allByTestId(r, 'policy-traffic-error')).toHaveLength(1);
    expect(created).toHaveLength(0);

    // Queue depth above 1024 -> out-of-range error.
    await setInput(r, 'policy-traffic-maxConcurrent', '4');
    await setInput(r, 'policy-traffic-queueMaxDepth', '1025');
    await click(r, 'policy-editor-submit');
    expect(allByTestId(r, 'policy-traffic-error')).toHaveLength(1);
    expect(created).toHaveLength(0);

    // Valid queue config.
    await setInput(r, 'policy-traffic-queueMaxDepth', '32');
    await setInput(r, 'policy-traffic-queueTimeoutMs', '2500');

    // Enable AC-06 schedule access and reject "Local" timezone.
    await act(async () => {
      byTestId(r, 'policy-schedule-access-enabled').props.onChange({ target: { checked: true } });
    });
    for (const invalidTz of ['Local', 'local', '+08:00', '-05:00', 'UTC+8']) {
      await setInput(r, 'policy-schedule-access-timezone', invalidTz);
      await click(r, 'policy-editor-submit');
      expect(allByTestId(r, 'policy-access-errors')).toHaveLength(1);
      expect(created).toHaveLength(0);
    }
    // Valid timezone + cross-midnight window 22:00..06:00.
    await setInput(r, 'policy-schedule-access-timezone', 'Asia/Shanghai');
    await setInput(r, 'policy-schedule-window-0-start', '22:00');
    await setInput(r, 'policy-schedule-window-0-end', '06:00');
    expect(allByTestId(r, 'policy-schedule-window-cross-midnight-0')).toHaveLength(1);

    await click(r, 'policy-editor-submit');
    await flush();
    expect(created).toHaveLength(1);
    expect(created[0].traffic).toEqual({
      maxConcurrent: 4,
      queueMaxDepth: 32,
      queueTimeoutMs: 2500,
    });
    expect(created[0].scheduleAccess).toEqual({
      mode: 'allowlist',
      timezone: 'Asia/Shanghai',
      windows: [{ days: [1, 2, 3, 4, 5], startMinute: 1320, endMinute: 360 }],
    });
  });

  it('Stage 5B-1: preserves scheduleAccess.ruleId on edit and displays queue/schedule in PolicyDetailDrawer', async () => {
    const schedulePolicy = makePolicy({
      id: policyId,
      traffic: { rpm: 60, maxConcurrent: 4, queueMaxDepth: 16, queueTimeoutMs: 3000 },
      scheduleAccess: {
        ruleId: 's9'.repeat(16),
        mode: 'denylist',
        timezone: 'America/New_York',
        windows: [{ days: [5], startMinute: 1320, endMinute: 360 }],
      },
    });
    const { api, updated } = makeApi({
      listPolicies: () => [schedulePolicy],
    });
    const r = await mount(api);

    // Open detail drawer and verify queue + cross-midnight schedule display.
    await click(r, `policy-open-${schedulePolicy.id}`);
    const trafficText = collectText(byTestId(r, 'policy-detail-traffic'));
    expect(trafficText).toContain('16');
    expect(trafficText).toContain('3000');
    expect(collectText(byTestId(r, 'policy-detail-schedule-timezone'))).toBe('America/New_York');
    expect(allByTestId(r, 'policy-detail-schedule-cross-midnight-0')).toHaveLength(1);

    // Edit and save without removing schedule -> ruleId preserved.
    await click(r, 'policy-detail-edit');
    await setInput(r, 'policy-name-input', 'Team production edited');
    await click(r, 'policy-editor-submit');
    await flush();
    expect(updated).toHaveLength(1);
    expect(updated[0].body.scheduleAccess?.ruleId).toBe('s9'.repeat(16));
    expect(updated[0].body.traffic?.queueMaxDepth).toBe(16);
    expect(updated[0].body.traffic?.queueTimeoutMs).toBe(3000);
  });

  it('Stage 5B-1: summarizes schedule-only policies in list view and rejects wrong-case IANA timezones', async () => {
    const scheduleOnly = makePolicy({
      id: policyId,
      rules: [],
      modelAccess: undefined,
      ipAccess: undefined,
      endpointAccess: undefined,
      traffic: undefined,
      scheduleAccess: {
        ruleId: 's8'.repeat(16),
        mode: 'allowlist',
        timezone: 'Asia/Shanghai',
        windows: [{ days: [1, 2, 3, 4, 5], startMinute: 540, endMinute: 1080 }],
      },
    });
    const { api, created } = makeApi({
      listPolicies: () => [scheduleOnly],
    });
    const r = await mount(api);
    const rowText = collectText(byTestId(r, `policy-row-${scheduleOnly.id}`));
    expect(rowText).toContain('Schedule access');
    expect(rowText).toContain('Allowlist');
    expect(rowText).not.toContain('None');

    await click(r, 'policy-create');
    await setInput(r, 'policy-name-input', 'Wrong-case TZ policy');
    const accessToggle = r.root
      .findAllByType('button')
      .find((b) => typeof b.props['aria-expanded'] === 'boolean' && collectText(b).includes('Access'));
    expect(accessToggle).toBeTruthy();
    await act(async () => {
      accessToggle!.props.onClick();
    });
    await act(async () => {
      byTestId(r, 'policy-schedule-access-enabled').props.onChange({ target: { checked: true } });
    });
    for (const wrongCaseTz of ['asia/shanghai', 'utc']) {
      await setInput(r, 'policy-schedule-access-timezone', wrongCaseTz);
      await click(r, 'policy-editor-submit');
      expect(allByTestId(r, 'policy-access-errors')).toHaveLength(1);
      expect(created).toHaveLength(0);
    }
  });
});
