// GovernancePoliciesPanel contract tests against the Workspace Drawer UI:
// list/search/filter/view/pagination, preset create + quota intent matrix,
// PolicyDetailDrawer (lazy bindings, CAS unbind, subview delete/disable),
// edit impact confirmation + revision conflict, clone ID stripping, read-only.
import type { ReactNode } from 'react';
import { act, create, type ReactTestInstance, type ReactTestRenderer } from 'react-test-renderer';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { DropdownMenu, type DropdownMenuItem } from '@/components/ui/DropdownMenu';
import { Input } from '@/components/ui/Input';
import { SegmentedTabs } from '@/components/ui/SegmentedTabs';
import { Select } from '@/components/ui/Select';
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
import { useNotificationStore } from '@/stores/useNotificationStore';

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

const credential: FullWebCredential = { kind: 'admin', value: 'admin-memory' };
const policyId = 'a'.repeat(32);
const policyId2 = 'b'.repeat(32);
const policyId3 = 'c'.repeat(32);
const richPolicyId = 'e'.repeat(32);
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
        window: { kind: 'rolling', durationMs: 60_000 },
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
      window: { kind: 'rolling', durationMs: 60_000 },
    },
  ],
});

const disabledPolicy: PolicyView = makePolicy({
  id: policyId3,
  name: 'Disabled policy',
  revision: 1,
  state: 'disabled',
  boundKeyCount: 0,
  rules: [
    {
      metric: 'request',
      enforcement: 'observed',
      action: 'notify',
      durability: 'none',
      limitValue: 100,
      window: { kind: 'rolling', durationMs: 60_000 },
    },
  ],
});

const richBoundPolicy: PolicyView = makePolicy({
  id: richPolicyId,
  name: 'Rich bound policy',
  revision: 7,
  boundKeyCount: 2,
  rules: [
    {
      id: 'c1'.repeat(16),
      metric: 'request',
      enforcement: 'hard',
      action: 'reject',
      durability: 'runtime_local',
      limitValue: 100,
      window: { kind: 'rolling', durationMs: 86_400_000 },
    },
  ],
  traffic: {
    rpm: 60,
    burst: 10,
    maxConcurrent: 4,
    rpmRuleId: 't1'.repeat(16),
    concurrencyRuleId: 't2'.repeat(16),
    modelLimits: [{ ruleId: 'm1'.repeat(16), model: 'gpt-5', rpm: 5 }],
  },
  modelAccess: {
    ruleId: 'a1'.repeat(16),
    mode: 'allowlist',
    models: ['gpt-5'],
    denyReservedPrefixes: false,
  },
  ipAccess: { ruleId: 'a2'.repeat(16), mode: 'allowlist', cidrs: ['10.0.0.0/8'] },
  endpointAccess: {
    ruleId: 'a3'.repeat(16),
    mode: 'allowlist',
    protocols: ['openai_chat'],
    endpoints: ['/v1/chat/completions'],
  },
  scheduleAccess: {
    ruleId: 'a4'.repeat(16),
    mode: 'allowlist',
    timezone: 'America/New_York',
    windows: [{ days: [1, 2, 3, 4, 5], startMinute: 540, endMinute: 1080 }],
  },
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
  getPolicy?: (id: string) => PolicyView;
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
  const bindingListCalls: string[] = [];

  const get = vi.fn(async (resource: string) => {
    if (resource === 'cpamp/governance/policies') {
      return {
        policies: handlers.listPolicies
          ? handlers.listPolicies()
          : [makePolicy(), boundPolicy, disabledPolicy],
      };
    }
    const bindMatch = /^cpamp\/governance\/policies\/([^/]+)\/bindings$/.exec(resource);
    if (bindMatch) {
      bindingListCalls.push(bindMatch[1]);
      return handlers.listPolicyBindings
        ? handlers.listPolicyBindings(bindMatch[1])
        : { policyId: bindMatch[1], bindings };
    }
    const policyMatch = /^cpamp\/governance\/policies\/([^/]+)$/.exec(resource);
    if (policyMatch) {
      if (handlers.getPolicy) return handlers.getPolicy(policyMatch[1]);
      const found = [makePolicy(), boundPolicy, disabledPolicy, richBoundPolicy].find(
        (p) => p.id === policyMatch[1]
      );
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
    bindingListCalls,
    get,
    post,
    put,
    del,
  };
}

function listCallCount(get: ReturnType<typeof vi.fn>): number {
  return get.mock.calls.filter(([resource]) => resource === 'cpamp/governance/policies').length;
}

describe('GovernancePoliciesPanel', () => {
  let renderer: ReactTestRenderer | null = null;

  beforeEach(() => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    setFullWebLanguage('en');
    useNotificationStore.getState().clearAll();
  });

  afterEach(async () => {
    if (renderer) await act(async () => renderer!.unmount());
    renderer = null;
    vi.unstubAllGlobals();
    setFullWebLanguage('en');
    useNotificationStore.getState().clearAll();
  });

  async function mount(
    api: GovernanceApi,
    extra: {
      readOnly?: boolean;
      onNavigateToKey?: (id: string) => void;
      onStatusRefreshNeeded?: () => void;
    } = {}
  ) {
    await act(async () => {
      renderer = create(
        <GovernancePoliciesPanel
          api={api}
          lang="en"
          readOnly={extra.readOnly ?? false}
          onNavigateToKey={extra.onNavigateToKey}
          onStatusRefreshNeeded={extra.onStatusRefreshNeeded}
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
    return node.children.map((child) => collectText(child as ReactTestInstance | string)).join(' ');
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
  async function click(r: ReactTestRenderer, testId: string, event?: { stopPropagation: () => void }) {
    const node = byTestId(r, testId);
    await act(async () => node.props.onClick(event));
    await flush();
  }
  async function clickEventButton(r: ReactTestRenderer, testId: string) {
    const node = byTestId(r, testId);
    await act(async () => node.props.onClick({ preventDefault: () => undefined }));
    await flush();
  }

  // The test environment has no DOM; stub `window` before mounting so the
  // drawer subview Escape hook registers its capture listener.
  function stubWindow() {
    const keydownListeners: Array<
      (event: {
        key: string;
        defaultPrevented: boolean;
        preventDefault: () => void;
        stopImmediatePropagation: () => void;
      }) => void
    > = [];
    vi.stubGlobal('window', {
      addEventListener: vi.fn(
        (eventName: string, handler: (typeof keydownListeners)[number], capture?: boolean) => {
          if (eventName === 'keydown' && capture) keydownListeners.push(handler);
        }
      ),
      removeEventListener: vi.fn(),
      innerWidth: 1024,
      innerHeight: 768,
      scrollY: 0,
      scrollTo: vi.fn(),
    });
    return async () => {
      await act(async () => {
        for (const handler of keydownListeners) {
          handler({
            key: 'Escape',
            defaultPrevented: false,
            preventDefault: vi.fn(),
            stopImmediatePropagation: vi.fn(),
          });
        }
      });
      await flush();
    };
  }

  // component-level helpers (Node react-test-renderer has no DOM events that reach custom widgets)
  function selectByAriaLabel(
    root: ReactTestInstance,
    ariaLabel: string,
    index = 0
  ): ReactTestInstance {
    const found = root
      .findAllByType(Select)
      .filter((node) => node.props.ariaLabel === ariaLabel);
    return found[index];
  }
  async function chooseSelect(node: ReactTestInstance, value: string) {
    await act(async () => node.props.onChange(value));
  }
  function inputByLabel(root: ReactTestInstance, label: string, index = 0): ReactTestInstance {
    return root.findAllByType(Input).filter((node) => node.props.label === label)[index];
  }
  async function setLabeledInput(root: ReactTestInstance, label: string, value: string, index = 0) {
    const node = inputByLabel(root, label, index);
    await act(async () => node.props.onChange({ target: { value } }));
  }
  function segmentedByAriaLabel(
    root: ReactTestInstance,
    ariaLabel: string,
    index = 0
  ): ReactTestInstance {
    return root
      .findAllByType(SegmentedTabs)
      .filter((node) => node.props.ariaLabel === ariaLabel)[index];
  }
  async function chooseSegment(node: ReactTestInstance, id: string) {
    await act(async () => node.props.onChange(id));
  }
  function policyContainer(r: ReactTestRenderer, id: string): ReactTestInstance {
    return matches(r, `policy-row-${id}`)[0] ?? matches(r, `policy-card-${id}`)[0];
  }
  function optionValues(selectNode: ReactTestInstance): string[] {
    const options: unknown = selectNode.props.options;
    if (!Array.isArray(options)) return [];
    return options.map((option: unknown) => {
      if (option && typeof option === 'object' && 'value' in option) {
        return String(option.value);
      }
      return '';
    });
  }
  function rowMenuItem(r: ReactTestRenderer, id: string, key: string): DropdownMenuItem {
    const container = policyContainer(r, id);
    const menu = container.findAllByType(DropdownMenu)[0];
    const items: DropdownMenuItem[] = menu.props.items;
    const item = items.find((entry) => entry.key === key);
    if (!item) throw new Error(`missing menu item ${key}`);
    return item;
  }
  async function clickRowMenuItem(r: ReactTestRenderer, id: string, key: string) {
    const item = rowMenuItem(r, id, key);
    if (item.type === 'divider') throw new Error(`unexpected divider ${key}`);
    await act(async () => item.onClick());
    await flush();
  }
  async function submitEditorForm(r: ReactTestRenderer) {
    const form = byTestId(r, 'policy-editor-drawer').findAllByType('form')[0];
    await act(async () => form.props.onSubmit({ preventDefault: () => undefined }));
    await flush();
  }
  function openEditorInCreate(r: ReactTestRenderer) {
    return click(r, 'policy-create-btn');
  }

  // ---- List view: columns, summary, state, bound count ----

  it('renders policies in table view with column headers, summary, state pill, and bound count', async () => {
    const { api } = makeApi();
    const r = await mount(api);

    expect(allByTestId(r, 'policy-table-view').length).toBe(1);
    const headers = r.root.findAllByType('th').map((cell) => textOf(cell).trim());
    expect(headers).toEqual(['Name', 'Summary', 'State', 'Bound keys', 'Actions']);

    expect(allByTestId(r, `policy-row-${policyId}`).length).toBe(1);
    expect(allByTestId(r, `policy-row-${boundPolicy.id}`).length).toBe(1);
    expect(allByTestId(r, `policy-row-${disabledPolicy.id}`).length).toBe(1);

    // Readable summary from the first rule.
    expect(textOf(byTestId(r, `policy-row-${policyId}`))).toContain(
      'Up to 100 requests per rolling 1 min'
    );
    // State pill.
    expect(textOf(byTestId(r, `policy-state-${policyId}`))).toContain('Active');
    expect(textOf(byTestId(r, `policy-state-${disabledPolicy.id}`))).toContain('Disabled');
    // Bound key count.
    expect(byTestId(r, `policy-bound-count-${boundPolicy.id}`).props.children).toBe(2);
    expect(byTestId(r, `policy-bound-count-${policyId}`).props.children).toBe(0);
    // Toolbar count reflects the full list.
    expect(textOf(byTestId(r, 'policy-toolbar-count'))).toContain('3');
  });

  // ---- Search / state filter / binding filter ----

  it('filters by search, shows a clear-filters empty canvas when nothing matches, and clears', async () => {
    const { api } = makeApi();
    const r = await mount(api);

    await setInput(r, 'policy-search-input', 'bound');
    expect(allByTestId(r, `policy-row-${boundPolicy.id}`).length).toBe(1);
    expect(allByTestId(r, `policy-row-${policyId}`).length).toBe(0);
    expect(textOf(byTestId(r, 'policy-toolbar-count'))).toContain('1 / 3');

    await setInput(r, 'policy-search-input', 'zzz-no-match');
    expect(allByTestId(r, 'policy-empty-clear-filters').length).toBe(1);
    expect(fullText(r)).toContain('No policies match the current filters');

    await click(r, 'policy-empty-clear-filters');
    expect(allByTestId(r, `policy-row-${policyId}`).length).toBe(1);
    expect(byTestId(r, 'policy-search-input').props.value).toBe('');

    // Inline search clear button only appears with a search value.
    expect(allByTestId(r, 'policy-search-clear').length).toBe(0);
    await setInput(r, 'policy-search-input', 'Team');
    await click(r, 'policy-search-clear');
    expect(byTestId(r, 'policy-search-input').props.value).toBe('');
  });

  it('filters with the SegmentedTabs state filter and the Select binding filter', async () => {
    const { api } = makeApi();
    const r = await mount(api);

    // State filter via the real SegmentedTabs button.
    await clickEventButton(r, 'policy-state-filter-disabled');
    expect(allByTestId(r, `policy-row-${disabledPolicy.id}`).length).toBe(1);
    expect(allByTestId(r, `policy-row-${policyId}`).length).toBe(0);

    await clickEventButton(r, 'policy-state-filter-active');
    expect(allByTestId(r, `policy-row-${policyId}`).length).toBe(1);
    expect(allByTestId(r, `policy-row-${disabledPolicy.id}`).length).toBe(0);

    await clickEventButton(r, 'policy-state-filter-all');
    expect(allByTestId(r, `policy-row-${disabledPolicy.id}`).length).toBe(1);

    // Binding status Select.
    const bindingSelect = selectByAriaLabel(r.root, 'Binding status');
    await chooseSelect(bindingSelect, 'bound');
    expect(allByTestId(r, `policy-row-${boundPolicy.id}`).length).toBe(1);
    expect(allByTestId(r, `policy-row-${policyId}`).length).toBe(0);

    await chooseSelect(bindingSelect, 'unbound');
    expect(allByTestId(r, `policy-row-${policyId}`).length).toBe(1);
    expect(allByTestId(r, `policy-row-${boundPolicy.id}`).length).toBe(0);

    await chooseSelect(bindingSelect, 'all');
    expect(allByTestId(r, `policy-row-${boundPolicy.id}`).length).toBe(1);
  });

  // ---- Table <-> cards view mode ----

  it('switches between table and card views; cards render tag chips with overflow', async () => {
    const { api } = makeApi();
    const r = await mount(api);
    expect(allByTestId(r, 'policy-table-view').length).toBe(1);

    await clickEventButton(r, 'policy-view-cards');
    expect(allByTestId(r, 'policy-card-view').length).toBe(1);
    const cardText = textOf(byTestId(r, `policy-card-${policyId}`));
    expect(cardText).toContain('100 requests / 1 min');
    expect(cardText).toContain('60 rpm (10 burst)');
    expect(cardText).toContain('+3 more');
    expect(textOf(byTestId(r, `policy-card-${boundPolicy.id}`))).toMatch(/Bound keys\s*:\s*2/);

    await clickEventButton(r, 'policy-view-table');
    expect(allByTestId(r, 'policy-table-view').length).toBe(1);
    expect(allByTestId(r, 'policy-card-view').length).toBe(0);
  });

  // ---- Pagination footer ----

  it('paginates the list and recomputes page size', async () => {
    const policies = Array.from({ length: 25 }, (_, index) =>
      makePolicy({
        id: (index + 1).toString(16).padStart(32, '0'),
        name: `Policy ${index + 1}`,
        rules: [],
      })
    );
    const { api } = makeApi({ listPolicies: () => policies });
    const r = await mount(api);

    expect(allByTestId(r, 'policy-pagination').length).toBe(1);
    expect(textOf(byTestId(r, 'policy-pagination-info'))).toContain('Showing 1-20 of 25');
    expect(textOf(byTestId(r, 'policy-pagination-info'))).toContain('Page 1/2');
    expect(r.root.findAllByType('tbody')[0].findAllByType('tr').length).toBe(20);

    await click(r, 'policy-pagination-next');
    expect(textOf(byTestId(r, 'policy-pagination-info'))).toContain('Showing 21-25 of 25');
    expect(textOf(byTestId(r, 'policy-pagination-info'))).toContain('Page 2/2');
    expect(r.root.findAllByType('tbody')[0].findAllByType('tr').length).toBe(5);

    const pageSizeSelect = selectByAriaLabel(r.root, 'Per page');
    await chooseSelect(pageSizeSelect, '10');
    expect(textOf(byTestId(r, 'policy-pagination-info'))).toContain('Showing 1-10 of 25');
    expect(textOf(byTestId(r, 'policy-pagination-info'))).toContain('Page 1/3');
  });

  // ---- Empty canvas state ----

  it('shows the empty canvas with template and blank actions that open the editor presets', async () => {
    const { api } = makeApi({ listPolicies: () => [] });
    const r = await mount(api);

    expect(allByTestId(r, 'policy-empty-template-btn').length).toBe(1);
    expect(allByTestId(r, 'policy-empty-blank-btn').length).toBe(1);
    expect(fullText(r)).toContain('No access policies yet');

    await click(r, 'policy-empty-template-btn');
    expect(allByTestId(r, 'policy-editor-drawer').length).toBe(1);
    expect(byTestId(r, 'policy-name-input').props.value).toBe('Trial key limits');
    expect(byTestId(r, 'policy-preset-trial').props['aria-pressed']).toBe(true);
    expect(allByTestId(r, 'policy-rule-item-0').length).toBe(1);

    await act(async () => buttonByText(r, 'Cancel').props.onClick());
    await flush();
    expect(allByTestId(r, 'policy-editor-drawer').length).toBe(0);

    await click(r, 'policy-empty-blank-btn');
    expect(byTestId(r, 'policy-name-input').props.value).toBe('');
    expect(byTestId(r, 'policy-preset-blank').props['aria-pressed']).toBe(true);
    expect(allByTestId(r, 'policy-rule-item-0').length).toBe(0);
  });

  it('reloads policies when the refresh button is clicked', async () => {
    const { api, get } = makeApi();
    const r = await mount(api);
    expect(listCallCount(get)).toBe(1);

    await click(r, 'policy-refresh');
    expect(listCallCount(get)).toBe(2);
  });

  // ---- Policy creation via PolicyEditorDrawer: templates ----

  it('applies the Team daily template and submits exact micro-USD, token and traffic payload', async () => {
    const { api, created } = makeApi();
    const r = await mount(api);
    await openEditorInCreate(r);

    await click(r, 'policy-preset-team_daily');
    expect(byTestId(r, 'policy-name-input').props.value).toBe('Team daily quota');
    expect(allByTestId(r, 'policy-rule-item-0').length).toBe(1);
    expect(allByTestId(r, 'policy-rule-item-1').length).toBe(1);
    // USD input prefilled from micro-USD.
    expect(byTestId(r, 'policy-rule-limit-0').props.value).toBe('20');
    expect(byTestId(r, 'policy-rule-limit-1').props.value).toBe('100000');

    await submitEditorForm(r);
    expect(created).toHaveLength(1);
    const body = created[0];
    expect(body.name).toBe('Team daily quota');
    expect(body.enforcement).toBe('observed');
    expect(body.action).toBe('notify');
    expect(body.rules).toEqual([
      {
        metric: 'cost',
        enforcement: 'observed',
        action: 'notify',
        durability: 'none',
        limitValue: 20_000_000,
        window: { kind: 'rolling', durationMs: 86_400_000 },
      },
      {
        metric: 'token',
        enforcement: 'soft',
        action: 'reject',
        durability: 'none',
        limitValue: 100_000,
        window: { kind: 'rolling', durationMs: 86_400_000 },
      },
    ]);
    expect(body.traffic).toEqual({ rpm: 60 });
  });

  it('applies the Production guard template and submits 10 MB as 10,485,760 bytes', async () => {
    const { api, created } = makeApi();
    const r = await mount(api);
    await openEditorInCreate(r);

    await click(r, 'policy-preset-production_guard');
    expect(byTestId(r, 'policy-name-input').props.value).toBe('Production traffic limits');

    await submitEditorForm(r);
    expect(created).toHaveLength(1);
    expect(created[0].traffic).toEqual({
      rpm: 120,
      burst: 20,
      maxConcurrent: 10,
      maxRequestBodyBytes: 10_485_760,
    });
  });

  it('applies the Trial template with a 24 hour rolling window as 86,400,000 ms', async () => {
    const { api, created } = makeApi();
    const r = await mount(api);
    await openEditorInCreate(r);

    await click(r, 'policy-preset-trial');
    expect(byTestId(r, 'policy-name-input').props.value).toBe('Trial key limits');

    await submitEditorForm(r);
    expect(created).toHaveLength(1);
    expect(created[0].rules).toEqual([
      {
        metric: 'request',
        enforcement: 'hard',
        action: 'reject',
        durability: 'crash_durable',
        limitValue: 100,
        window: { kind: 'rolling', durationMs: 86_400_000 },
      },
    ]);
    expect(created[0].traffic).toEqual({ rpm: 10 });
  });

  // ---- Policy creation: quota rule intent matrix ----

  it('cost rules only offer observe, convert USD input to micro-USD, and submit observed+notify', async () => {
    const { api, created } = makeApi();
    const r = await mount(api);
    await openEditorInCreate(r);

    await setInput(r, 'policy-name-input', 'Cost policy');
    await click(r, 'policy-rule-add');
    const ruleRoot = byTestId(r, 'policy-rule');

    await chooseSelect(selectByAriaLabel(ruleRoot, 'Metric'), 'cost');
    const intentSelect = selectByAriaLabel(ruleRoot, 'When limit is reached');
    expect(optionValues(intentSelect)).toEqual(['observe']);
    expect(intentSelect.props.disabled).toBe(true);
    // Cost observation-only caveat is displayed.
    expect(fullText(r)).toContain('observation-only');

    await setInput(r, 'policy-rule-limit-0', '25.5');
    await submitEditorForm(r);
    expect(created).toHaveLength(1);
    expect(created[0].rules?.[0]).toEqual({
      metric: 'cost',
      enforcement: 'observed',
      action: 'notify',
      durability: 'none',
      limitValue: 25_500_000,
      window: { kind: 'rolling', durationMs: 86_400_000 },
    });
  });

  it('token rules never offer hard and reject a manually forced hard intent', async () => {
    const { api, created } = makeApi();
    const r = await mount(api);
    await openEditorInCreate(r);

    await setInput(r, 'policy-name-input', 'Token policy');
    await click(r, 'policy-rule-add');
    const ruleRoot = byTestId(r, 'policy-rule');
    await setInput(r, 'policy-rule-limit-0', '100');

    await chooseSelect(selectByAriaLabel(ruleRoot, 'Metric'), 'token');
    const intentSelect = selectByAriaLabel(ruleRoot, 'When limit is reached');
    const tokenIntents = optionValues(intentSelect);
    expect(tokenIntents).toEqual(['observe', 'soft_block']);
    expect(tokenIntents).not.toContain('hard');
    expect(fullText(r)).toContain('Token quotas support observation or soft holds');

    await chooseSelect(intentSelect, 'soft_block');
    await submitEditorForm(r);
    expect(created).toHaveLength(1);
    expect(created[0].rules?.[0]).toMatchObject({
      metric: 'token',
      enforcement: 'soft',
      action: 'reject',
      durability: 'none',
      limitValue: 100,
    });
  });

  it('rejects a hard rolling request limit above 10,000 and accepts the 10,000 boundary', async () => {
    const { api, created } = makeApi();
    const r = await mount(api);
    await openEditorInCreate(r);

    await setInput(r, 'policy-name-input', 'Hard policy');
    await click(r, 'policy-rule-add');
    await setInput(r, 'policy-rule-limit-0', '100');

    const ruleRoot = byTestId(r, 'policy-rule');
    await chooseSelect(selectByAriaLabel(ruleRoot, 'When limit is reached'), 'hard_runtime');
    // Human duration input: 24 hours round-trips to 86,400,000 ms.
    await setInput(r, 'policy-rule-duration-0', '24');
    await chooseSelect(selectByAriaLabel(ruleRoot, 'Unit'), 'hour');

    await setInput(r, 'policy-rule-limit-0', '10001');
    await submitEditorForm(r);
    expect(created).toHaveLength(0);
    expect(allByTestId(r, 'policy-editor-error-notice').length).toBe(1);
    expect(fullText(r)).toContain('Hard limits on rolling windows support up to 10,000 requests.');

    await setInput(r, 'policy-rule-limit-0', '10000');
    await submitEditorForm(r);
    expect(created).toHaveLength(1);
    expect(created[0].rules?.[0]).toMatchObject({
      metric: 'request',
      enforcement: 'hard',
      action: 'reject',
      durability: 'runtime_local',
      limitValue: 10_000,
      window: { kind: 'rolling', durationMs: 86_400_000 },
    });
  });

  it('rejects a completely empty policy before sending any API request', async () => {
    const { api, created } = makeApi();
    const r = await mount(api);
    await openEditorInCreate(r);

    await setInput(r, 'policy-name-input', 'Empty policy');
    await submitEditorForm(r);

    expect(created).toHaveLength(0);
    expect(allByTestId(r, 'policy-editor-error-notice').length).toBe(1);
    expect(fullText(r)).toContain(
      'A policy must define at least one quota rule, traffic limit, or access rule.'
    );
  });

  // ---- Policy creation: traffic pairings ----

  it('enforces burst-base pairing and queue-concurrency pairing before submitting', async () => {
    const { api, created } = makeApi();
    const r = await mount(api);
    await openEditorInCreate(r);
    await setInput(r, 'policy-name-input', 'Pairing policy');

    // Burst without a base per-minute limit.
    await setLabeledInput(r.root, 'Burst', '10');
    await submitEditorForm(r);
    expect(created).toHaveLength(0);
    expect(fullText(r)).toContain('Burst requires a positive per-minute limit.');

    await setLabeledInput(r.root, 'Requests per minute', '60');
    await click(r, 'policy-advanced-toggle-trigger');

    // Queue depth without a timeout.
    await setLabeledInput(r.root, 'Max queue depth', '16');
    await submitEditorForm(r);
    expect(created).toHaveLength(0);
    expect(fullText(r)).toContain(
      'Queue depth and queue timeout must both be positive when queueing is enabled.'
    );

    // Queue paired without any concurrency limit.
    await setLabeledInput(r.root, 'Queue wait timeout (seconds)', '5');
    await submitEditorForm(r);
    expect(created).toHaveLength(0);
    expect(fullText(r)).toContain('Queueing requires a concurrency limit');

    // Add the concurrency limit -> valid queue configuration.
    await setLabeledInput(r.root, 'Max concurrent requests', '4');
    await submitEditorForm(r);
    expect(created).toHaveLength(1);
    expect(created[0].traffic).toEqual({
      rpm: 60,
      burst: 10,
      maxConcurrent: 4,
      queueMaxDepth: 16,
      queueTimeoutMs: 5000,
    });
  });

  it('rejects out-of-range traffic and per-model limits while accepting exact boundaries', async () => {
    const { api, created } = makeApi();
    const r = await mount(api);
    await openEditorInCreate(r);
    await setInput(r, 'policy-name-input', 'Bounds policy');
    await click(r, 'policy-rule-add');

    // limitValue above Number.MAX_SAFE_INTEGER and exponent notation are rejected.
    await setInput(r, 'policy-rule-limit-0', '9007199254740993');
    await submitEditorForm(r);
    expect(created).toHaveLength(0);
    expect(allByTestId(r, 'policy-editor-error-notice').length).toBe(1);

    await setInput(r, 'policy-rule-limit-0', '1e20');
    await submitEditorForm(r);
    expect(created).toHaveLength(0);
    await setInput(r, 'policy-rule-limit-0', '100');

    // Go int32 bounds for traffic and the 512 MiB body cap.
    await click(r, 'policy-advanced-toggle-trigger');
    await setLabeledInput(r.root, 'Requests per minute', '2147483648');
    await submitEditorForm(r);
    expect(created).toHaveLength(0);
    expect(fullText(r)).toContain('The request was not accepted. Check the form and try again.');

    await setLabeledInput(r.root, 'Requests per minute', '2147483647');
    // Body amount uses human units: 513 MB exceeds 512 MiB.
    await setLabeledInput(r.root, 'Max request body size', '513');
    await submitEditorForm(r);
    expect(created).toHaveLength(0);

    await setLabeledInput(r.root, 'Max request body size', '512');
    await act(async () =>
      buttonByText(r, 'Add model limit').props.onClick()
    );
    await setLabeledInput(r.root, 'Model', 'gpt-5');
    await setLabeledInput(r.root, 'rps', '2147483648');
    await submitEditorForm(r);
    expect(created).toHaveLength(0);

    await setLabeledInput(r.root, 'rps', '2147483647');
    await submitEditorForm(r);
    expect(created).toHaveLength(1);
    expect(created[0].traffic).toMatchObject({
      rpm: 2147483647,
      maxRequestBodyBytes: 536870912,
      modelLimits: [{ model: 'gpt-5', rps: 2147483647 }],
    });
  });

  it('validates IP denylist CIDRs and schedule timezone/cross-midnight windows', async () => {
    const { api, created } = makeApi();
    const r = await mount(api);
    await openEditorInCreate(r);
    await setInput(r, 'policy-name-input', 'Access policy');
    await click(r, 'policy-advanced-toggle-trigger');

    // IP denylist requires at least one CIDR.
    const ipSection = byTestId(r, 'policy-access-ip');
    await chooseSegment(segmentedByAriaLabel(ipSection, 'Mode'), 'denylist');
    await submitEditorForm(r);
    expect(created).toHaveLength(0);
    expect(fullText(r)).toContain('IP addresses / CIDR ranges');
    await setInput(r, 'policy-access-cidrs', '10.0.0.0/33');
    await submitEditorForm(r);
    expect(created).toHaveLength(0);
    await setInput(r, 'policy-access-cidrs', '10.0.0.0/8');

    // Schedule access: reject "Local"/wrong-case timezones, then accept a cross-midnight window.
    const scheduleSection = byTestId(r, 'policy-access-schedule');
    await chooseSegment(segmentedByAriaLabel(scheduleSection, 'Mode'), 'allowlist');
    const tzSelect = selectByAriaLabel(scheduleSection, 'IANA timezone');
    await chooseSelect(tzSelect, '__custom__');
    for (const invalidTz of ['Local', '+08:00', 'utc']) {
      await setInput(r, 'policy-access-schedule-tz-custom', invalidTz);
      await submitEditorForm(r);
      expect(created).toHaveLength(0);
      expect(allByTestId(r, 'policy-editor-error-notice').length).toBe(1);
    }
    await setInput(r, 'policy-access-schedule-tz-custom', 'Asia/Shanghai');
    await setLabeledInput(scheduleSection, 'Start (HH:MM)', '22:00');
    await setLabeledInput(scheduleSection, 'End (HH:MM)', '06:00');
    await submitEditorForm(r);

    expect(created).toHaveLength(1);
    expect(created[0].ipAccess).toEqual({ mode: 'denylist', cidrs: ['10.0.0.0/8'] });
    expect(created[0].scheduleAccess).toEqual({
      mode: 'allowlist',
      timezone: 'Asia/Shanghai',
      windows: [{ days: [1, 2, 3, 4, 5], startMinute: 1320, endMinute: 360 }],
    });
  });

  // ---- Detail drawer ----

  it('opens the detail drawer from a row and renders overview tabs, rules, traffic, and access', async () => {
    const { api } = makeApi();
    const r = await mount(api);

    await click(r, `policy-row-${policyId}`);
    expect(allByTestId(r, 'mock-drawer').length).toBe(1);
    expect(allByTestId(r, 'policy-detail-drawer').length).toBe(1);
    expect(allByTestId(r, 'policy-detail-tab-overview').length).toBe(1);
    expect(allByTestId(r, 'policy-detail-tab-bindings').length).toBe(1);
    expect(byTestId(r, 'policy-detail-overview-tab').props.hidden).toBe(false);
    expect(byTestId(r, 'policy-detail-bindings-tab').props.hidden).toBe(true);

    // Rule sentence + intent badge.
    expect(textOf(byTestId(r, 'policy-detail-rule-0'))).toContain(
      'Up to 100 requests per rolling 1 min'
    );
    expect(textOf(byTestId(r, 'policy-detail-rule-badge-0'))).toContain('Soft limit');

    const text = fullText(r);
    expect(text).toContain('60 rpm (10 burst)');
    expect(text).toContain('4 concurrency');
    expect(text).toContain('Allow only');
    expect(text).toContain('gpt-5');
    expect(text).toContain('10.0.0.0/8');
    expect(text).toContain('OpenAI Chat Completions');
    expect(text).toContain('/v1/chat/completions');
    expect(text).toContain('Deny ungoverned special paths');
  });

  it('lazy-loads bound keys on the Bindings tab and jumps to the bound key', async () => {
    const onNavigateToKey = vi.fn();
    const { api, get } = makeApi();
    const r = await mount(api, { onNavigateToKey });

    await click(r, `policy-row-${boundPolicy.id}`);
    // Bindings are not fetched until the Bindings tab is opened.
    const bindingCalls = () =>
      get.mock.calls.filter(([resource]) =>
        /policies\/[^/]+\/bindings$/.test(String(resource))
      ).length;
    expect(bindingCalls()).toBe(0);

    await click(r, 'policy-detail-tab-bindings');
    await flush();
    expect(bindingCalls()).toBe(1);
    expect(byTestId(r, 'policy-detail-bindings-tab').props.hidden).toBe(false);
    expect(allByTestId(r, `policy-binding-row-${keyId}`).length).toBe(1);
    expect(fullText(r)).toContain('Team key');
    expect(fullText(r)).toContain('cpamp_sk_…cccc');
    expect(textOf(byTestId(r, `policy-binding-lifecycle-${keyId}`))).toContain('Active');

    await click(r, `policy-binding-open-${keyId}`);
    expect(onNavigateToKey).toHaveBeenCalledWith(keyId);
  });

  it('unbinds a key with expectedBindingRevision + expectedPolicyId and removes the row', async () => {
    const { api, unbindCalls, get } = makeApi();
    const r = await mount(api);
    await click(r, `policy-row-${boundPolicy.id}`);
    await click(r, 'policy-detail-tab-bindings');
    await flush();

    await click(r, `policy-binding-unbind-${keyId}`);
    await flush();

    expect(unbindCalls).toHaveLength(1);
    expect(unbindCalls[0]).toContain(`api-keys/${keyId}/policy?`);
    expect(unbindCalls[0]).toContain('expectedBindingRevision=5');
    expect(unbindCalls[0]).toContain(`expectedPolicyId=${boundPolicy.id}`);
    expect(allByTestId(r, `policy-binding-row-${keyId}`).length).toBe(0);
    expect(allByTestId(r, 'policy-bindings-empty').length).toBe(1);
    // Unbind refreshed the policy snapshot.
    expect(
      get.mock.calls.filter(([resource]) => resource === `cpamp/governance/policies/${boundPolicy.id}`)
        .length
    ).toBeGreaterThanOrEqual(1);
  });

  it('surfaces the stale binding revision notice on unbind 409', async () => {
    const { api } = makeApi({
      unbind: () => {
        throw new PublicApiError('http', 409, undefined, 'governance_revision_conflict');
      },
    });
    const r = await mount(api);
    await click(r, `policy-row-${boundPolicy.id}`);
    await click(r, 'policy-detail-tab-bindings');
    await flush();
    await click(r, `policy-binding-unbind-${keyId}`);
    await flush();

    expect(allByTestId(r, 'policy-unbind-error').length).toBe(1);
    expect(textOf(byTestId(r, 'policy-unbind-error'))).toContain(
      'The binding changed elsewhere. Reload and try again.'
    );
  });

  it('exits a detail subview on Escape and clears the pending conflict and error state', async () => {
    const pressEscape = stubWindow();
    const { api } = makeApi({
      setState: () => {
        throw new PublicApiError('http', 409, undefined, 'governance_revision_conflict');
      },
    });
    const r = await mount(api);
    await click(r, `policy-row-${boundPolicy.id}`);

    await click(r, 'policy-detail-toggle-state-btn');
    expect(allByTestId(r, 'policy-detail-disable-subview').length).toBe(1);
    expect(byTestId(r, 'policy-detail-disable-confirm').props.disabled).toBe(false);

    await click(r, 'policy-detail-disable-confirm');
    await flush();

    expect(allByTestId(r, 'policy-detail-disable-subview').length).toBe(1);
    expect(byTestId(r, 'policy-detail-disable-confirm').props.disabled).toBe(true);
    expect(fullText(r)).toContain('This item was changed elsewhere. Reload it and try again.');

    await pressEscape();

    expect(allByTestId(r, 'policy-detail-disable-subview').length).toBe(0);
    expect(byTestId(r, 'policy-detail-overview-tab').props.hidden).toBe(false);
    expect(textOf(byTestId(r, 'policy-detail-drawer'))).not.toContain(
      'This item was changed elsewhere. Reload it and try again.'
    );

    // The cleared conflict state leaves the actions usable again.
    await click(r, 'policy-detail-toggle-state-btn');
    expect(allByTestId(r, 'policy-detail-disable-subview').length).toBe(1);
    expect(byTestId(r, 'policy-detail-disable-confirm').props.disabled).toBe(false);
  });

  it('exits an error-bearing detail subview on Escape and clears the stale error', async () => {
    const pressEscape = stubWindow();
    const { api } = makeApi({
      setState: () => {
        throw new PublicApiError('http', 500);
      },
    });
    const r = await mount(api);
    await click(r, `policy-row-${boundPolicy.id}`);

    await click(r, 'policy-detail-toggle-state-btn');
    await click(r, 'policy-detail-disable-confirm');
    await flush();

    expect(allByTestId(r, 'policy-detail-disable-subview').length).toBe(1);
    expect(fullText(r)).toContain('The request could not be completed. Try again.');

    await pressEscape();

    expect(allByTestId(r, 'policy-detail-disable-subview').length).toBe(0);
    expect(byTestId(r, 'policy-detail-overview-tab').props.hidden).toBe(false);
    expect(textOf(byTestId(r, 'policy-detail-drawer'))).not.toContain(
      'The request could not be completed. Try again.'
    );
  });

  it('exits the delete subview on Escape and clears the blocked state', async () => {
    const pressEscape = stubWindow();
    const { api } = makeApi({
      deletePolicy: () => {
        throw new PublicApiError('http', 409, undefined, 'governance_policy_in_use');
      },
      getPolicy: () => makePolicy({ boundKeyCount: 0 }),
    });
    const r = await mount(api);
    await click(r, `policy-row-${policyId}`);
    await click(r, 'policy-detail-delete-btn');
    await click(r, 'policy-detail-delete-confirm');
    await flush();

    expect(allByTestId(r, 'policy-detail-delete-subview').length).toBe(1);
    expect(allByTestId(r, 'policy-detail-delete-confirm').length).toBe(0);
    expect(fullText(r)).toContain('historical decision records still reference it');

    await pressEscape();

    expect(allByTestId(r, 'policy-detail-delete-subview').length).toBe(0);
    expect(byTestId(r, 'policy-detail-overview-tab').props.hidden).toBe(false);
    expect(fullText(r)).not.toContain('historical decision records still reference it');
    expect(byTestId(r, 'policy-detail-delete-btn').props.disabled).toBe(false);

    await click(r, 'policy-detail-delete-btn');
    expect(allByTestId(r, 'policy-detail-delete-subview').length).toBe(1);
    expect(allByTestId(r, 'policy-detail-delete-confirm').length).toBe(1);
  });

  it('shows warning notices for empty IP and endpoint allowlists in the detail overview', async () => {
    const emptyAllowlistPolicy = makePolicy({
      id: 'g'.repeat(32),
      name: 'Empty access allowlists',
      ipAccess: { mode: 'allowlist', cidrs: [] },
      endpointAccess: { mode: 'allowlist', protocols: [], endpoints: [] },
    });
    const { api } = makeApi({ listPolicies: () => [emptyAllowlistPolicy] });
    const r = await mount(api);
    await click(r, `policy-row-${emptyAllowlistPolicy.id}`);

    const overviewText = textOf(byTestId(r, 'policy-detail-overview-tab'));
    expect(overviewText).toContain('An empty IP allowlist blocks all incoming requests');
    expect(overviewText).toContain('An empty endpoint allowlist blocks all incoming requests');
    expect(overviewText).not.toContain('An empty allowlist blocks all model requests');
  });

  it('re-fetches bindings when unbind reports governance_not_found', async () => {
    let bindingFetchCount = 0;
    const { api, bindingListCalls } = makeApi({
      listPolicyBindings: (id) => {
        bindingFetchCount += 1;
        return {
          policyId: id,
          bindings: bindingFetchCount === 1 ? bindings : [],
        };
      },
      unbind: () => {
        throw new PublicApiError('http', 404, undefined, 'governance_not_found');
      },
    });
    const r = await mount(api);
    await click(r, `policy-row-${boundPolicy.id}`);
    await click(r, 'policy-detail-tab-bindings');
    await flush();
    expect(bindingListCalls).toEqual([boundPolicy.id]);
    expect(allByTestId(r, `policy-binding-row-${keyId}`).length).toBe(1);

    await click(r, `policy-binding-unbind-${keyId}`);
    await flush();

    expect(bindingListCalls).toEqual([boundPolicy.id, boundPolicy.id]);
    expect(allByTestId(r, `policy-binding-row-${keyId}`).length).toBe(0);
    expect(allByTestId(r, 'policy-bindings-empty').length).toBe(1);
    expect(textOf(byTestId(r, 'policy-unbind-error'))).toContain(
      'The item no longer exists. Reload the list.'
    );
  });

  it('disables delete while bound keys exist and deletes an unbound policy via the subview with expectedRevision', async () => {
    const { api, deleted } = makeApi();
    const r = await mount(api);

    await click(r, `policy-row-${boundPolicy.id}`);
    expect(byTestId(r, 'policy-detail-delete-btn').props.disabled).toBe(true);

    await click(r, `policy-row-${policyId}`);
    expect(byTestId(r, 'policy-detail-delete-btn').props.disabled).toBe(false);

    await click(r, 'policy-detail-delete-btn');
    expect(allByTestId(r, 'policy-detail-delete-subview').length).toBe(1);
    expect(allByTestId(r, 'policy-detail-delete-confirm').length).toBe(1);
    expect(fullText(r)).toContain('Deletion is permanent');

    await click(r, 'policy-detail-delete-confirm');
    await flush();

    expect(deleted).toHaveLength(1);
    expect(deleted[0]).toContain(`cpamp/governance/policies/${policyId}`);
    expect(deleted[0]).toContain('expectedRevision=3');
    // Detail closes and the row is removed.
    expect(allByTestId(r, 'policy-detail-drawer').length).toBe(0);
    expect(allByTestId(r, `policy-row-${policyId}`).length).toBe(0);
  });

  it('refreshes the delete guard to the bound count when the backend reports governance_policy_in_use', async () => {
    const refreshedPolicy = makePolicy({ boundKeyCount: 2 });
    const { api } = makeApi({
      deletePolicy: () => {
        throw new PublicApiError('http', 409, undefined, 'governance_policy_in_use');
      },
      getPolicy: () => refreshedPolicy,
    });
    const r = await mount(api);
    await click(r, `policy-row-${policyId}`);
    await click(r, 'policy-detail-delete-btn');
    await click(r, 'policy-detail-delete-confirm');
    await flush();

    expect(allByTestId(r, 'policy-detail-delete-subview').length).toBe(1);
    expect(allByTestId(r, 'policy-detail-delete-confirm').length).toBe(0);
    expect(textOf(byTestId(r, 'policy-detail-delete-subview'))).toContain(
      'Unbind all 2 keys before deleting this policy.'
    );
    expect(fullText(r)).not.toContain('historical decision records');
    expect(allByTestId(r, 'policy-detail-open-bindings').length).toBe(1);

    await click(r, 'policy-detail-open-bindings');
    expect(byTestId(r, 'policy-detail-bindings-tab').props.hidden).toBe(false);
  });

  it('shows the historical-reference notice when governance_policy_in_use refreshes with zero bound keys', async () => {
    const { api } = makeApi({
      deletePolicy: () => {
        throw new PublicApiError('http', 409, undefined, 'governance_policy_in_use');
      },
      getPolicy: () => makePolicy({ boundKeyCount: 0 }),
    });
    const r = await mount(api);
    await click(r, `policy-row-${policyId}`);
    await click(r, 'policy-detail-delete-btn');
    await click(r, 'policy-detail-delete-confirm');
    await flush();

    const subviewText = textOf(byTestId(r, 'policy-detail-delete-subview'));
    expect(allByTestId(r, 'policy-detail-delete-subview').length).toBe(1);
    expect(subviewText).toContain('historical decision records still reference it');
    expect(subviewText).not.toContain('Unbind all 0 keys');
    expect(allByTestId(r, 'policy-detail-open-bindings').length).toBe(0);
    expect(allByTestId(r, 'policy-detail-delete-confirm').length).toBe(0);
  });

  it('refreshes the guard to one bound key when the backend reports governance_policy_in_use for an initially unbound row', async () => {
    const policyOneBound = makePolicy({
      id: 'f'.repeat(32),
      name: 'Zero-bound policy',
      boundKeyCount: 0,
    });
    const { api } = makeApi({
      listPolicies: () => [policyOneBound],
      deletePolicy: () => {
        throw new PublicApiError('http', 409, undefined, 'governance_policy_in_use');
      },
      getPolicy: () => makePolicy({ id: policyOneBound.id, boundKeyCount: 1 }),
    });
    const r = await mount(api);
    await click(r, `policy-row-${policyOneBound.id}`);
    await click(r, 'policy-detail-delete-btn');
    await click(r, 'policy-detail-delete-confirm');
    await flush();

    const subviewText = textOf(byTestId(r, 'policy-detail-delete-subview'));
    expect(subviewText).toContain('Unbind all 1 keys before deleting this policy.');
    expect(subviewText).not.toContain('historical decision records');
    expect(allByTestId(r, 'policy-detail-open-bindings').length).toBe(1);
    expect(allByTestId(r, 'policy-detail-delete-confirm').length).toBe(0);

    await click(r, 'policy-detail-open-bindings');
    expect(byTestId(r, 'policy-detail-bindings-tab').props.hidden).toBe(false);
  });

  it('disables an active bound policy only after the Drawer SubView confirmation sends expectedRevision', async () => {
    const { api, stateCalls } = makeApi();
    const r = await mount(api);
    await click(r, `policy-row-${boundPolicy.id}`);

    await click(r, 'policy-detail-toggle-state-btn');
    expect(allByTestId(r, 'policy-detail-disable-subview').length).toBe(1);
    expect(allByTestId(r, 'policy-detail-disable-confirm').length).toBe(1);
    expect(fullText(r)).toContain('pauses policy enforcement for 2 bound API keys');
    expect(stateCalls).toHaveLength(0);

    await click(r, 'policy-detail-disable-confirm');
    await flush();
    expect(stateCalls).toHaveLength(1);
    expect(stateCalls[0]).toEqual({
      id: boundPolicy.id,
      body: { expectedRevision: 2, state: 'disabled' },
    });
    expect(allByTestId(r, 'policy-detail-disable-subview').length).toBe(0);
    expect(textOf(byTestId(r, 'policy-detail-state'))).toContain('Disabled');
  });

  it('confirms the panel-level disable modal for a bound policy and sends expectedRevision', async () => {
    const { api, stateCalls } = makeApi();
    const r = await mount(api);

    await clickRowMenuItem(r, boundPolicy.id, 'toggle');
    expect(allByTestId(r, 'policy-disable-modal').length).toBe(1);
    expect(stateCalls).toHaveLength(0);

    await click(r, 'policy-disable-confirm');
    await flush();
    expect(stateCalls).toHaveLength(1);
    expect(stateCalls[0]).toEqual({
      id: boundPolicy.id,
      body: { expectedRevision: 2, state: 'disabled' },
    });
  });

  it('panel delete guard refreshes to the bound count and opens the bound keys tab on backend policy_in_use', async () => {
    const refreshedPolicy = makePolicy({ boundKeyCount: 2 });
    const { api, deleted } = makeApi({
      deletePolicy: () => {
        throw new PublicApiError('http', 409, undefined, 'governance_policy_in_use');
      },
      getPolicy: () => refreshedPolicy,
    });
    const r = await mount(api);

    await clickRowMenuItem(r, policyId, 'delete');
    expect(allByTestId(r, 'policy-delete-confirm').length).toBe(1);
    await click(r, 'policy-delete-confirm');
    await flush();

    expect(deleted).toHaveLength(1);
    expect(allByTestId(r, 'policy-delete-guard').length).toBe(1);
    expect(allByTestId(r, 'policy-delete-confirm').length).toBe(0);
    expect(textOf(byTestId(r, 'policy-delete-guard'))).toContain(
      'Unbind all 2 keys before deleting this policy.'
    );
    expect(textOf(byTestId(r, 'policy-delete-guard'))).not.toContain('historical decision records');

    await click(r, 'policy-delete-guard-open-bindings');
    expect(allByTestId(r, 'policy-detail-drawer').length).toBe(1);
    expect(byTestId(r, 'policy-detail-bindings-tab').props.hidden).toBe(false);
  });

  it('panel delete guard shows the historical-reference notice when refresh has zero bound keys', async () => {
    const { api, deleted } = makeApi({
      deletePolicy: () => {
        throw new PublicApiError('http', 409, undefined, 'governance_policy_in_use');
      },
      getPolicy: () => makePolicy({ boundKeyCount: 0 }),
    });
    const r = await mount(api);

    await clickRowMenuItem(r, policyId, 'delete');
    await click(r, 'policy-delete-confirm');
    await flush();

    expect(deleted).toHaveLength(1);
    const guard = byTestId(r, 'policy-delete-guard');
    expect(textOf(guard)).toContain('historical decision records still reference it');
    expect(textOf(guard)).not.toContain('Unbind all 0 keys');
    expect(allByTestId(r, 'policy-delete-guard-open-bindings').length).toBe(0);
    expect(allByTestId(r, 'policy-delete-confirm').length).toBe(0);
  });

  // ---- Edit / clone / conflict ----

  it('edits a bound policy through the impact diff subview, sends expectedRevision, and preserves rule IDs', async () => {
    const policies = [makePolicy(), boundPolicy, disabledPolicy, richBoundPolicy];
    const { api, updated } = makeApi({ listPolicies: () => policies });
    const r = await mount(api);

    await clickRowMenuItem(r, richBoundPolicy.id, 'edit');
    expect(allByTestId(r, 'policy-editor-drawer').length).toBe(1);
    await setInput(r, 'policy-name-input', 'Rich bound renamed');
    await submitEditorForm(r);

    // Impact subview shown; update NOT yet called.
    expect(allByTestId(r, 'policy-impact-subview').length).toBe(1);
    expect(allByTestId(r, 'policy-impact-diff').length).toBe(1);
    expect(fullText(r)).toContain('This policy is currently bound to 2 API keys.');
    expect(fullText(r)).toContain('Existing usage counters are preserved');
    const diffText = textOf(byTestId(r, 'policy-impact-diff'));
    expect(diffText).toContain('Policy name');
    expect(diffText).toContain('Rich bound policy');
    expect(diffText).toContain('Rich bound renamed');
    expect(updated).toHaveLength(0);

    await click(r, 'policy-impact-confirm');
    await flush();

    expect(updated).toHaveLength(1);
    expect(updated[0].id).toBe(richBoundPolicy.id);
    const body = updated[0].body;
    expect(body.expectedRevision).toBe(7);
    expect(body.name).toBe('Rich bound renamed');
    // Existing server rule IDs are preserved on edit.
    expect(body.rules?.[0].id).toBe('c1'.repeat(16));
    expect(body.traffic?.rpmRuleId).toBe('t1'.repeat(16));
    expect(body.traffic?.concurrencyRuleId).toBe('t2'.repeat(16));
    expect(body.traffic?.modelLimits?.[0].ruleId).toBe('m1'.repeat(16));
    expect(body.modelAccess?.ruleId).toBe('a1'.repeat(16));
    expect(body.ipAccess?.ruleId).toBe('a2'.repeat(16));
    expect(body.endpointAccess?.ruleId).toBe('a3'.repeat(16));
    expect(body.scheduleAccess?.ruleId).toBe('a4'.repeat(16));
  });

  it('shows localized empty and over-length policy name validation errors', async () => {
    const { api, created } = makeApi();
    const r = await mount(api);
    await openEditorInCreate(r);
    await setInput(r, 'policy-name-input', '   ');

    await submitEditorForm(r);
    expect(created).toHaveLength(0);
    expect(byTestId(r, 'policy-name-input').props['aria-invalid']).toBe(true);
    expect(fullText(r)).toContain('Enter a policy name.');
    expect(textOf(byTestId(r, 'policy-editor-error-notice'))).toContain('Enter a policy name.');

    // The input exposes the 128-character limit and keeps the localized max-length error on submit.
    await setInput(r, 'policy-name-input', 'x'.repeat(129));
    await submitEditorForm(r);
    expect(created).toHaveLength(0);
    expect(byTestId(r, 'policy-name-input').props.maxLength).toBe(128);
    expect(fullText(r)).toContain('Policy name must be 128 characters or fewer.');
    expect(textOf(byTestId(r, 'policy-editor-error-notice'))).toContain(
      'Policy name must be 128 characters or fewer.'
    );

    await setInput(r, 'policy-name-input', 'Valid policy name');
    await click(r, 'policy-rule-add');
    await setInput(r, 'policy-rule-limit-0', '100');
    await submitEditorForm(r);
    expect(created).toHaveLength(1);
  });

  it('uses the duplicate-policy drawer title when cloning a policy', async () => {
    const { api } = makeApi();
    const r = await mount(api);

    await clickRowMenuItem(r, boundPolicy.id, 'clone');
    const drawerText = textOf(byTestId(r, 'mock-drawer'));
    expect(drawerText).toContain('Duplicate access policy');
    expect(drawerText).not.toContain('Create policy');
    expect(byTestId(r, 'policy-name-input').props.value).toBe('Bound policy (copy)');
  });

  it('keeps the conflict notice and save disabled when the conflict reload fails transiently', async () => {
    const initial = makePolicy({ id: 'h'.repeat(32), name: 'Conflict policy', revision: 3 });
    const { api, updated, get } = makeApi({
      listPolicies: () => [initial],
      updatePolicy: () => {
        throw new PublicApiError('http', 409, undefined, 'governance_revision_conflict');
      },
    });
    const originalGetImpl = get.getMockImplementation();
    if (!originalGetImpl) throw new Error('expected get mock implementation');
    get.mockImplementation(async (resource: string) => {
      if (resource === `cpamp/governance/policies/${initial.id}`) {
        throw new PublicApiError('network');
      }
      return originalGetImpl(resource);
    });

    const r = await mount(api);
    await click(r, `policy-edit-${initial.id}`);
    await setInput(r, 'policy-name-input', 'Renamed conflict policy');
    await submitEditorForm(r);

    expect(updated).toHaveLength(1);
    expect(allByTestId(r, 'policy-editor-conflict-notice').length).toBe(1);
    expect(byTestId(r, 'policy-editor-save').props.disabled).toBe(true);

    await click(r, 'policy-editor-conflict-reload');
    await flush();

    expect(allByTestId(r, 'policy-editor-conflict-notice').length).toBe(1);
    expect(textOf(byTestId(r, 'policy-editor-conflict-notice'))).toContain(
      'Network request failed. Check the connection and try again.'
    );
    expect(byTestId(r, 'policy-editor-save').props.disabled).toBe(true);

    await submitEditorForm(r);
    expect(updated).toHaveLength(1);
  });

  it('saves an unbound policy edit directly with expectedRevision and no impact subview', async () => {
    const { api, updated } = makeApi();
    const r = await mount(api);

    await click(r, `policy-edit-${policyId}`);
    await setInput(r, 'policy-name-input', 'Renamed unbound');
    await submitEditorForm(r);

    expect(allByTestId(r, 'policy-impact-subview').length).toBe(0);
    expect(updated).toHaveLength(1);
    expect(updated[0].id).toBe(policyId);
    expect(updated[0].body.expectedRevision).toBe(3);
    expect(updated[0].body.name).toBe('Renamed unbound');
    expect(updated[0].body.rules?.[0].id).toBe('r1'.repeat(16));
  });

  it('preserves non-zero anchorAtMs losslessly when only the policy name changes', async () => {
    const anchorAtMs = 1_700_000_012_345;
    const fixedPolicy = makePolicy({
      name: 'Fixed window policy',
      rules: [
        {
          id: 'f1'.repeat(16),
          metric: 'request',
          enforcement: 'observed',
          action: 'notify',
          durability: 'none',
          limitValue: 100,
          window: { kind: 'fixed', durationMs: 86_400_000, anchorAtMs },
        },
      ],
    });
    const { api, updated } = makeApi({ listPolicies: () => [fixedPolicy] });
    const r = await mount(api);

    await click(r, `policy-edit-${fixedPolicy.id}`);
    await setInput(r, 'policy-name-input', 'Fixed window renamed');
    await submitEditorForm(r);

    expect(updated).toHaveLength(1);
    expect(updated[0].body.rules?.[0].window).toEqual({
      kind: 'fixed',
      durationMs: 86_400_000,
      anchorAtMs,
    });
  });

  it('commits a typed model token on blur before Save instead of submitting an empty allowlist', async () => {
    const { api, created } = makeApi();
    const r = await mount(api);
    await openEditorInCreate(r);

    await setInput(r, 'policy-name-input', 'Model allowlist policy');
    await click(r, 'policy-rule-add');
    await setInput(r, 'policy-rule-limit-0', '100');
    await click(r, 'policy-advanced-toggle-trigger');

    const modelSection = byTestId(r, 'policy-access-model');
    await chooseSegment(segmentedByAriaLabel(modelSection, 'Mode'), 'allowlist');
    expect(allByTestId(r, 'policy-access-model-empty-warning').length).toBe(1);
    expect(fullText(r)).toContain('An empty allowlist blocks all model requests');

    const modelInput = byTestId(r, 'policy-access-model-input');
    await act(async () => modelInput.props.onChange({ target: { value: 'gpt-5' } }));
    expect(byTestId(r, 'policy-access-model-input').props.value).toBe('gpt-5');
    await act(async () => byTestId(r, 'policy-access-model-input').props.onBlur());

    expect(byTestId(r, 'policy-access-model-input').props.value).toBe('');
    expect(allByTestId(r, 'policy-access-model-empty-warning').length).toBe(0);

    await submitEditorForm(r);
    expect(created).toHaveLength(1);
    expect(created[0].modelAccess).toEqual({
      mode: 'allowlist',
      models: ['gpt-5'],
      denyReservedPrefixes: false,
    });
  });

  it('reloads a conflicted edit policy, clears the conflict notice, and submits the refreshed revision', async () => {
    const initial = makePolicy({ name: 'Original name', revision: 3 });
    const fresh = makePolicy({ name: 'Fresh name', revision: 5 });
    let currentPolicy = initial;
    const { api, updated, get } = makeApi({
      listPolicies: () => [currentPolicy],
      updatePolicy: () => {
        throw new PublicApiError('http', 409, undefined, 'governance_revision_conflict');
      },
    });
    // Serve the refreshed snapshot from api.getPolicy once the conflict occurs.
    const policyGets = () =>
      get.mock.calls.filter(([resource]) => resource === `cpamp/governance/policies/${initial.id}`)
        .length;
    const r = await mount(api);

    await click(r, `policy-edit-${initial.id}`);
    await setInput(r, 'policy-name-input', 'Renamed after conflict');
    await submitEditorForm(r);

    expect(updated).toHaveLength(1);
    expect(allByTestId(r, 'policy-editor-conflict-notice').length).toBe(1);
    expect(byTestId(r, 'policy-editor-save').props.disabled).toBe(true);

    const originalGetImpl = get.getMockImplementation();
    if (!originalGetImpl) throw new Error('expected get mock implementation');
    currentPolicy = fresh;
    get.mockImplementation(async (resource: string) => {
      if (resource === `cpamp/governance/policies/${initial.id}`) return fresh;
      return originalGetImpl(resource);
    });

    await click(r, 'policy-editor-conflict-reload');
    await flush();

    expect(policyGets()).toBe(1);
    expect(allByTestId(r, 'policy-editor-conflict-notice').length).toBe(0);
    expect(byTestId(r, 'policy-name-input').props.value).toBe('Fresh name');
    expect(byTestId(r, 'policy-editor-save').props.disabled).toBe(false);

    await setInput(r, 'policy-name-input', 'Renamed after conflict');
    await submitEditorForm(r);
    expect(updated).toHaveLength(2);
    expect(updated[1].body.expectedRevision).toBe(5);
  });

  it('discards stale in-flight conflict reload responses after switching to another policy', async () => {
    const policyA = makePolicy({ id: 'pol_race_a', name: 'Policy A', revision: 2, boundKeyCount: 0 });
    const policyB = makePolicy({ id: 'pol_race_b', name: 'Policy B', revision: 4, boundKeyCount: 0 });
    const freshA = makePolicy({ id: 'pol_race_a', name: 'Stale Server A', revision: 9, boundKeyCount: 0 });
    const { api, get } = makeApi({
      listPolicies: () => [policyA, policyB],
      updatePolicy: () => {
        throw new PublicApiError('http', 409, undefined, 'governance_revision_conflict');
      },
    });

    let resolveFreshA: ((value: PolicyView) => void) | null = null;
    const originalGetImpl = get.getMockImplementation();
    if (!originalGetImpl) throw new Error('expected get mock implementation');
    get.mockImplementation((resource: string) => {
      if (resource === `cpamp/governance/policies/${policyA.id}`) {
        return new Promise<PolicyView>((resolve) => {
          resolveFreshA = resolve;
        });
      }
      return originalGetImpl(resource);
    });

    const r = await mount(api);
    await click(r, `policy-edit-${policyA.id}`);
    await setInput(r, 'policy-name-input', 'Renamed A');
    await submitEditorForm(r);
    expect(allByTestId(r, 'policy-editor-conflict-notice').length).toBe(1);

    // Start reload for Policy A (deferred), close drawer, and open Policy B before it resolves.
    await click(r, 'policy-editor-conflict-reload');
    expect(resolveFreshA).not.toBeNull();
    const cancelBtn = r.root
      .findAllByType('button')
      .find((b) => textOf(b).trim() === 'Cancel');
    if (!cancelBtn) throw new Error('Cancel button not found');
    await act(async () => {
      cancelBtn.props.onClick?.();
    });
    await click(r, `policy-edit-${policyB.id}`);
    expect(byTestId(r, 'policy-name-input').props.value).toBe('Policy B');

    // Late response for Policy A settles — must not overwrite Policy B.
    await act(async () => {
      resolveFreshA?.(freshA);
    });
    await flush();
    expect(byTestId(r, 'policy-name-input').props.value).toBe('Policy B');
    expect(allByTestId(r, 'policy-editor-conflict-notice').length).toBe(0);
  });

  it('uses the conflict-reloaded baseline in confirm_impact and clears parent conflict banner on save', async () => {
    const initial = makePolicy({ id: 'pol_bound_reload', name: 'Old Unbound', revision: 2, boundKeyCount: 0 });
    const fresh = makePolicy({ id: 'pol_bound_reload', name: 'Server Bound', revision: 5, boundKeyCount: 3 });
    let attempt = 0;
    const { api, updated, get } = makeApi({
      listPolicies: () => [initial],
      updatePolicy: (_id, body) => {
        attempt += 1;
        if (attempt === 1) {
          throw new PublicApiError('http', 409, undefined, 'governance_revision_conflict');
        }
        return makePolicy({ ...fresh, name: body.name, revision: 6 });
      },
    });
    const originalGetImpl = get.getMockImplementation();
    if (!originalGetImpl) throw new Error('expected get mock implementation');
    get.mockImplementation(async (resource: string) => {
      if (resource === `cpamp/governance/policies/${initial.id}`) return fresh;
      return originalGetImpl(resource);
    });

    const r = await mount(api);
    await click(r, `policy-edit-${initial.id}`);
    await setInput(r, 'policy-name-input', 'First attempt');
    await submitEditorForm(r);
    expect(allByTestId(r, 'policy-editor-conflict-notice').length).toBe(1);
    expect(allByTestId(r, 'policy-conflict-notice').length).toBe(1);

    await click(r, 'policy-editor-conflict-reload');
    await flush();
    expect(allByTestId(r, 'policy-conflict-notice').length).toBe(0);
    expect(byTestId(r, 'policy-name-input').props.value).toBe('Server Bound');

    // Submitting now should enter confirm_impact using the reloaded boundKeyCount=3 and name='Server Bound'.
    await setInput(r, 'policy-name-input', 'Post-reload Update');
    await submitEditorForm(r);
    expect(allByTestId(r, 'policy-impact-subview').length).toBe(1);
    const impactText = textOf(byTestId(r, 'policy-impact-subview'));
    expect(impactText).toContain('3');
    expect(impactText).toContain('Server Bound');
    expect(impactText).toContain('Post-reload Update');

    await click(r, 'policy-impact-confirm');
    await flush();
    expect(updated).toHaveLength(2);
    expect(updated[1].body.expectedRevision).toBe(5);
    expect(allByTestId(r, 'policy-conflict-notice').length).toBe(0);
  });

  it('rejects invalid endpoint path patterns and renders empty allowlist notices', async () => {
    const { api, created } = makeApi();
    const r = await mount(api);
    await openEditorInCreate(r);
    await setInput(r, 'policy-name-input', 'Endpoint validation policy');
    await click(r, 'policy-rule-add');
    await setInput(r, 'policy-rule-limit-0', '100');
    await click(r, 'policy-advanced-toggle-trigger');

    const endpointSection = byTestId(r, 'policy-access-endpoint');
    await chooseSegment(segmentedByAriaLabel(endpointSection, 'Mode'), 'allowlist');
    expect(allByTestId(r, 'policy-access-endpoint-empty-warning').length).toBe(1);
    expect(fullText(r)).toContain('An empty endpoint allowlist blocks all incoming requests');

    for (const endpoint of [
      '/v1\\chat',
      '/v1%2fchat',
      '/v1/../chat',
      '/*',
      '/v1/*/chat',
    ]) {
      await setInput(r, 'policy-access-endpoints', endpoint);
      await submitEditorForm(r);
      expect(created, endpoint).toHaveLength(0);
      expect(allByTestId(r, 'policy-editor-error-notice').length, endpoint).toBe(1);
    }
    // A valid endpoint clears the endpoint validation error.
    await setInput(r, 'policy-access-endpoints', '/v1/chat/completions');
    await submitEditorForm(r);
    expect(created).toHaveLength(1);

    // Empty IP and model allowlists render warning notices while saving.
    const fresh = makeApi();
    const next = await mount(fresh.api);
    await openEditorInCreate(next);
    await setInput(next, 'policy-name-input', 'Empty allowlist notices');
    await click(next, 'policy-rule-add');
    await setInput(next, 'policy-rule-limit-0', '100');
    await click(next, 'policy-advanced-toggle-trigger');

    const ipSection = byTestId(next, 'policy-access-ip');
    await chooseSegment(segmentedByAriaLabel(ipSection, 'Mode'), 'allowlist');
    expect(allByTestId(next, 'policy-access-ip-empty-warning').length).toBe(1);
    expect(fullText(next)).toContain('An empty IP allowlist blocks all incoming requests');

    const modelSection = byTestId(next, 'policy-access-model');
    await chooseSegment(segmentedByAriaLabel(modelSection, 'Mode'), 'allowlist');
    expect(allByTestId(next, 'policy-access-model-empty-warning').length).toBe(1);
    expect(fullText(next)).toContain('An empty allowlist blocks all model requests');
  });

  it('reloads the list and prompts on a 409 edit conflict without retrying', async () => {
    const { api, updated, get } = makeApi({
      updatePolicy: () => {
        throw new PublicApiError('http', 409, undefined, 'governance_revision_conflict');
      },
    });
    const r = await mount(api);
    expect(listCallCount(get)).toBe(1);

    await click(r, `policy-edit-${policyId}`);
    await setInput(r, 'policy-name-input', 'Renamed conflict');
    await submitEditorForm(r);

    expect(updated).toHaveLength(1);
    expect(allByTestId(r, 'policy-editor-conflict-notice').length).toBe(1);
    expect(textOf(byTestId(r, 'policy-editor-conflict-notice'))).toContain(
      'This item was changed elsewhere. Reload it and try again.'
    );
    expect(allByTestId(r, 'policy-conflict-notice').length).toBe(1);
    expect(allByTestId(r, 'policy-conflict-reload').length).toBe(1);
    expect(listCallCount(get)).toBe(2);
    // The save control is disabled after detecting the conflict, preventing a stale retry.
    expect(byTestId(r, 'policy-editor-save').props.disabled).toBe(true);
  });

  it('reloads the list and prompts on a 409 state-change conflict without retrying', async () => {
    const { api, stateCalls, get } = makeApi({
      setState: () => {
        throw new PublicApiError('http', 409, undefined, 'governance_revision_conflict');
      },
    });
    const r = await mount(api);
    expect(listCallCount(get)).toBe(1);

    await clickRowMenuItem(r, boundPolicy.id, 'toggle');
    await click(r, 'policy-disable-confirm');
    await flush();

    expect(stateCalls).toHaveLength(1);
    expect(allByTestId(r, 'policy-conflict-notice').length).toBe(1);
    expect(listCallCount(get)).toBe(2);
  });

  it('duplicates a bound policy with every server-issued ID stripped and no bound keys copied', async () => {
    const policies = [makePolicy(), boundPolicy, disabledPolicy, richBoundPolicy];
    const { api, created } = makeApi({ listPolicies: () => policies });
    const r = await mount(api);

    await clickRowMenuItem(r, richBoundPolicy.id, 'clone');
    expect(fullText(r)).toContain('rule IDs are removed automatically');
    expect(byTestId(r, 'policy-name-input').props.value).toBe('Rich bound policy (copy)');

    await submitEditorForm(r);
    expect(created).toHaveLength(1);
    const payload = created[0];
    const serialized = JSON.stringify(payload);
    for (const originalId of [
      'c1'.repeat(16),
      't1'.repeat(16),
      't2'.repeat(16),
      'm1'.repeat(16),
      'a1'.repeat(16),
      'a2'.repeat(16),
      'a3'.repeat(16),
      'a4'.repeat(16),
    ]) {
      expect(serialized).not.toContain(originalId);
    }
    expect(serialized).not.toContain('"id"');
    expect(serialized).not.toContain('ruleId');
    expect(serialized).not.toContain('boundKeyCount');
    expect(payload.name).toBe('Rich bound policy (copy)');
    expect(payload.rules).toEqual([
      {
        metric: 'request',
        enforcement: 'hard',
        action: 'reject',
        durability: 'runtime_local',
        limitValue: 100,
        window: { kind: 'rolling', durationMs: 86_400_000 },
      },
    ]);
    expect(payload.traffic?.rpm).toBe(60);
  });

  it('surfaces a refused retired-rule-id response on create without retrying', async () => {
    const { api, created } = makeApi({
      createPolicy: () => {
        throw new PublicApiError('http', 409, undefined, 'governance_rule_id_retired');
      },
    });
    const r = await mount(api);
    await openEditorInCreate(r);
    await click(r, 'policy-preset-trial');
    await submitEditorForm(r);

    expect(created).toHaveLength(1);
    expect(allByTestId(r, 'policy-editor-error-notice').length).toBe(1);
    expect(textOf(byTestId(r, 'policy-editor-error-notice'))).toContain(
      'A rule ID in this policy was retired and cannot be reused. Save it as a new policy instead.'
    );
    // The drawer remains open and no second create request is issued.
    expect(allByTestId(r, 'policy-editor-drawer').length).toBe(1);
    expect(created).toHaveLength(1);
  });

  // ---- Read-only controls ----

  it('disables create, edit, clone, disable, delete, and unbind controls when read-only', async () => {
    const { api } = makeApi();
    const r = await mount(api, { readOnly: true });

    expect(byTestId(r, 'policy-create-btn').props.disabled).toBe(true);
    expect(byTestId(r, `policy-edit-${policyId}`).props.disabled).toBe(true);

    const menuKeys = ['edit', 'clone', 'toggle', 'delete'];
    for (const key of menuKeys) {
      const item = rowMenuItem(r, policyId, key);
      expect(item.type).not.toBe('divider');
      if (item.type !== 'divider') {
        expect(item.disabled).toBe(true);
      }
    }

    // Detail drawer write actions are disabled; reading still works.
    await click(r, `policy-row-${boundPolicy.id}`);
    expect(byTestId(r, 'policy-detail-edit-btn').props.disabled).toBe(true);
    expect(byTestId(r, 'policy-detail-clone-btn').props.disabled).toBe(true);
    expect(byTestId(r, 'policy-detail-toggle-state-btn').props.disabled).toBe(true);
    expect(byTestId(r, 'policy-detail-delete-btn').props.disabled).toBe(true);

    await click(r, 'policy-detail-tab-bindings');
    await flush();
    expect(byTestId(r, `policy-binding-unbind-${keyId}`).props.disabled).toBe(true);
  });

  // ---- Deep-link initialPolicyId ----

  it('retries the initialPolicyId fetch after the first attempt is superseded by a new target', async () => {
    const firstTarget = makePolicy({
      id: 'i'.repeat(32),
      name: 'First deep-linked policy',
      boundKeyCount: 0,
    });
    const secondTarget = makePolicy({
      id: 'j'.repeat(32),
      name: 'Second deep-linked policy',
      boundKeyCount: 0,
    });
    let resolveFirstFetch!: (policy: PolicyView) => void;
    const firstFetch = new Promise<PolicyView>((resolve) => {
      resolveFirstFetch = resolve;
    });
    let firstTargetGets = 0;
    const { api } = makeApi({
      listPolicies: () => [makePolicy()],
      getPolicy: (id) => {
        if (id === firstTarget.id) {
          firstTargetGets += 1;
          return firstFetch as unknown as PolicyView;
        }
        if (id === secondTarget.id) return secondTarget;
        return makePolicy({ id });
      },
    });

    await act(async () => {
      renderer = create(
        <GovernancePoliciesPanel
          api={api}
          lang="en"
          readOnly={false}
          initialPolicyId={firstTarget.id}
        />
      );
    });
    await flush();
    expect(firstTargetGets).toBe(1);

    // Switching the target cleans up the in-flight lookup and clears the consumed guard.
    await act(async () => {
      renderer!.update(
        <GovernancePoliciesPanel
          api={api}
          lang="en"
          readOnly={false}
          initialPolicyId={secondTarget.id}
        />
      );
    });
    await flush();
    const r = renderer!;
    expect(allByTestId(r, 'policy-detail-drawer').length).toBe(1);
    expect(textOf(byTestId(r, 'mock-drawer'))).toContain('Second deep-linked policy');

    // The superseded response settles late and must not overwrite the active target.
    await act(async () => {
      resolveFirstFetch(firstTarget);
    });
    await flush();
    expect(textOf(byTestId(r, 'mock-drawer'))).toContain('Second deep-linked policy');
    expect(textOf(byTestId(r, 'mock-drawer'))).not.toContain('First deep-linked policy');
  });

  it('retries the initialPolicyId fetch after an in-flight request is cancelled on unmount', async () => {
    const targetPolicy = makePolicy({
      id: 'k'.repeat(32),
      name: 'Aborted deep-linked policy',
      boundKeyCount: 0,
    });
    let policyGets = 0;
    let rejectFirstFetch!: (reason?: unknown) => void;
    const firstFetch = new Promise<PolicyView>((_, reject) => {
      rejectFirstFetch = reject;
    });
    const { api } = makeApi({
      listPolicies: () => [makePolicy()],
      getPolicy: (id) => {
        if (id !== targetPolicy.id) return makePolicy({ id });
        policyGets += 1;
        if (policyGets === 1) {
          return firstFetch as unknown as PolicyView;
        }
        return targetPolicy;
      },
    });

    await act(async () => {
      renderer = create(
        <GovernancePoliciesPanel
          api={api}
          lang="en"
          readOnly={false}
          initialPolicyId={targetPolicy.id}
        />
      );
    });
    await flush();
    expect(policyGets).toBe(1);

    // Unmount while the fetch is in flight: the effect cleanup clears the consumed guard.
    await act(async () => {
      renderer!.unmount();
    });
    renderer = null;
    await act(async () => {
      rejectFirstFetch(new PublicApiError('network'));
    });

    await act(async () => {
      renderer = create(
        <GovernancePoliciesPanel
          api={api}
          lang="en"
          readOnly={false}
          initialPolicyId={targetPolicy.id}
        />
      );
    });
    await flush();

    expect(policyGets).toBe(2);
    const r = renderer!;
    expect(allByTestId(r, 'policy-detail-drawer').length).toBe(1);
    expect(textOf(byTestId(r, 'mock-drawer'))).toContain('Aborted deep-linked policy');
  });
});
