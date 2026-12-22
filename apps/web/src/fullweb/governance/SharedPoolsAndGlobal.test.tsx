import { act, create, type ReactTestInstance, type ReactTestRenderer } from 'react-test-renderer';
import type { ReactNode } from 'react';
import { MemoryRouter, useLocation, useNavigate } from 'react-router-dom';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { PublicApiError, createPublicApiClient, type PublicApiClient } from '../publicApi';
import {
  type GlobalConfigView,
  type GovernanceApi,
  type GovernanceStatusView,
  type KeyBindingView,
  type PoolView,
} from '../governanceApi';
import { governanceText as g } from '../../i18n/governanceWorkspace';
import { fullWebI18n, setFullWebLanguage } from '../../i18n/fullweb';
import type { Key } from '../freshKeyMetadata';
import { GovernanceWorkspacePage } from './GovernanceWorkspacePage';
import { SharedQuotaPoolsPanel } from './SharedQuotaPoolsPanel';
import { GlobalGovernancePanel } from './GlobalGovernancePanel';
import { FreshManagedResources } from '../FreshManagedResources';
import { Select } from '../../components/ui/Select';
import { DropdownMenu, type DropdownMenuItem } from '../../components/ui/DropdownMenu';
import { SegmentedTabs } from '../../components/ui/SegmentedTabs';
import { ToggleSwitch } from '../../components/ui/ToggleSwitch';
import { SelectionCheckbox } from '../../components/ui/SelectionCheckbox';
import { MetricSummaryGrid } from '../../components/common/MetricSummaryCard';
import { PageControlBar } from '../../components/common/PageControlBar';
import { SectionActionFooter } from '../../components/common/SectionActionFooter';
import { Card } from '../../components/ui/Card';
import { Modal } from '../../components/ui/Modal';
import { useNotificationStore } from '../../stores/useNotificationStore';

// Modals are portals in the browser and inline blocks in this renderer harness,
// so their content is assertable and interactive without a DOM.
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

// Same for the Drawer: it renders inline with its title, body and footer so the
// governance tests can drive it through react-test-renderer.
vi.mock('@/components/ui/Drawer', () => ({
  Drawer: ({
    open,
    title,
    footer,
    children,
    onClose,
    closeDisabled,
  }: {
    open: boolean;
    title?: unknown;
    footer?: unknown;
    children?: unknown;
    onClose?: () => void;
    closeDisabled?: boolean;
  }) =>
    open ? (
      <div data-testid="mock-drawer" data-drawer-title={typeof title === 'string' ? title : ''}>
        <button
          type="button"
          aria-label="common.close"
          data-testid="mock-drawer-close"
          disabled={closeDisabled}
          onClick={() => {
            if (!closeDisabled) onClose?.();
          }}
        />
        {title as never}
        {children as never}
        {footer as never}
      </div>
    ) : null,
}));

vi.mock('./GovernancePoliciesPanel', () => ({
  GovernancePoliciesPanel: (props: {
    readOnly: boolean;
    onNavigateToKey?: (apiKeyId: string) => void;
    onDataChanged?: () => void;
    workspaceBarLeading?: ReactNode;
    workspaceBarActions?: ReactNode;
  }) => (
    <div data-testid="policies-panel-stub" data-readonly={String(props.readOnly)}>
      <div data-testid="policies-panel-control-bar">
        {props.workspaceBarLeading as never}
        {props.workspaceBarActions as never}
      </div>
      <button
        type="button"
        data-testid="policies-navigate-key"
        onClick={() => props.onNavigateToKey?.('key-1')}
      />
      <button type="button" data-testid="policies-notify-changed" onClick={props.onDataChanged} />
    </div>
  ),
}));

const context = { basePath: '/console', apiBase: '/console/api/v2', revision: 1 };
const credential = { kind: 'admin' as const, value: 'test-admin' };
const poolId = 'p'.repeat(32);
const policyId = 'a'.repeat(32);
const keyId = 'k'.repeat(32);
const secondKeyId = 'm'.repeat(32);

const enabledStatus: GovernanceStatusView = {
  supported: true,
  enforcementEnabled: true,
  mode: 'new_managed',
  reason: '',
  revision: 5,
  restoreEpoch: 2,
  evaluatedAtMs: 1000,
  usageWatermark: { state: 'current', evaluatedAtMs: 1000 },
};

const disabledStatus: GovernanceStatusView = {
  ...enabledStatus,
  enforcementEnabled: false,
};

const externalStatus: GovernanceStatusView = {
  ...enabledStatus,
  supported: false,
  enforcementEnabled: false,
  mode: 'connect_external',
  reason: 'governance_unsupported_in_external_mode',
};

const poolRule: PoolView['rules'][number] = {
  id: 'r'.repeat(32),
  metric: 'request',
  enforcement: 'soft',
  action: 'reject',
  durability: 'none',
  limitValue: 100,
  window: { kind: 'rolling', durationMs: 60000 },
};

const basePool: PoolView = {
  id: poolId,
  name: 'Team pool',
  revision: 2,
  state: 'active',
  rules: [poolRule],
  memberCount: 1,
  memberIds: [keyId],
  createdAtMs: 1000,
  updatedAtMs: 2000,
};

const keyOne: Key = {
  id: keyId,
  requestId: 'a'.repeat(32),
  maskedPreview: 'cpamp_sk_…1111',
  createdAtMs: 1000,
  managerState: 'persisted',
  runtimeState: 'effective_observed',
  name: 'Key One',
  nameRevision: 2,
  lifecycle: 'active',
  origin: 'workspace',
};

const keyTwo: Key = {
  ...keyOne,
  id: secondKeyId,
  requestId: 'b'.repeat(32),
  maskedPreview: 'cpamp_sk_…2222',
  name: 'Key Two',
};

const supersededKey: Key = {
  ...keyOne,
  id: 's'.repeat(32),
  requestId: 'c'.repeat(32),
  maskedPreview: 'cpamp_sk_…3333',
  name: 'Old Key',
  lifecycle: 'superseded',
};

function makeGovernanceApi(overrides: Partial<GovernanceApi> = {}): GovernanceApi {
  return {
    credential,
    getStatus: vi.fn(async () => enabledStatus),
    listPolicies: vi.fn(async () => []),
    getPolicy: vi.fn(async () => {
      throw new PublicApiError('http', 404, undefined, 'governance_not_found');
    }),
    listPolicyBindings: vi.fn(async () => ({ policyId, bindings: [] })),
    createPolicy: vi.fn(async () => {
      throw new Error('not used');
    }),
    updatePolicy: vi.fn(async () => {
      throw new Error('not used');
    }),
    setPolicyState: vi.fn(async () => {
      throw new Error('not used');
    }),
    deletePolicy: vi.fn(async () => undefined),
    pauseKey: vi.fn(async () => ({})),
    resumeKey: vi.fn(async () => ({})),
    setKeyExpiry: vi.fn(async () => ({})),
    bindKeyPolicy: vi.fn(async () => ({} as KeyBindingView)),
    unbindKeyPolicy: vi.fn(async () => undefined),
    getKeyEffectivePolicy: vi.fn(async () => {
      throw new Error('not used');
    }),
    getGlobalConfig: vi.fn(async (): Promise<GlobalConfigView> => ({
      revision: 5,
      updatedAtMs: 2000,
      globalAccess: {
        ipAccess: { mode: 'allowlist', cidrs: ['10.0.0.0/8'] },
      },
      globalTraffic: { globalRpm: 300 },
    })),
    updateGlobalConfig: vi.fn(async (): Promise<GlobalConfigView> => ({
      revision: 6,
      updatedAtMs: 3000,
    })),
    listPools: vi.fn(async () => [basePool]),
    getPool: vi.fn(async () => basePool),
    createPool: vi.fn(async (req) => ({
      id: 'n'.repeat(32),
      name: req.name,
      revision: 1,
      state: 'active' as const,
      rules: req.rules,
      memberCount: 0,
      memberIds: [],
      createdAtMs: 1000,
      updatedAtMs: 1000,
    })),
    updatePool: vi.fn(async (id, req) => ({
      ...basePool,
      id,
      name: req.name,
      revision: 3,
      rules: req.rules,
    })),
    setPoolState: vi.fn(async (id, req) => ({
      ...basePool,
      id,
      revision: 3,
      state: req.state,
    })),
    deletePool: vi.fn(async () => undefined),
    addPoolMember: vi.fn(async (id, key) => ({
      poolId: id,
      apiKeyId: key,
      created: true,
      createdAtMs: 1000,
    })),
    removePoolMember: vi.fn(async () => undefined),
    bumpRestoreEpoch: vi.fn(async () => ({
      restoreEpoch: 3,
      governanceRevision: 6,
      updatedAtMs: 3000,
      enforcementStatus: 'pending',
    })),
    ...overrides,
  };
}

function makeClient(): { client: PublicApiClient; get: ReturnType<typeof vi.fn> } {
  const get = vi.fn(async () => ({ keys: [keyOne, keyTwo, supersededKey] }));
  const client = {
    credential,
    get,
    post: vi.fn(),
    put: vi.fn(),
    delete: vi.fn(),
  } as unknown as PublicApiClient;
  return { client, get };
}

function textOf(node: ReactTestInstance): string {
  return node.children
    .map((child) => (typeof child === 'string' ? child : textOf(child)))
    .join('');
}

function buttonByText(renderer: ReactTestRenderer, label: string): ReactTestInstance {
  const node = renderer.root
    .findAllByType('button')
    .find((candidate) => candidate.props['aria-label'] === label || textOf(candidate) === label);
  if (!node) throw new Error(`button not found: ${label}`);
  return node;
}

/**
 * Open a pool's detail drawer from the list. The row name is a button
 * (`pool-open-<id>`) and the row itself also opens the drawer on click.
 */
async function openPoolDetail(renderer: ReactTestRenderer, poolIdToOpen: string) {
  const openButton = renderer.root
    .findAllByType('button')
    .find((candidate) => candidate.props['data-testid'] === `pool-open-${poolIdToOpen}`);
  if (!openButton) throw new Error(`pool open button not found: ${poolIdToOpen}`);
  await act(async () => {
    openButton.props.onClick({ stopPropagation: vi.fn() });
  });
  await flush();
}

function buttonByTestId(renderer: ReactTestRenderer, testId: string): ReactTestInstance {
  const node = renderer.root
    .findAllByType('button')
    .find((candidate) => candidate.props['data-testid'] === testId);
  if (!node) throw new Error(`button not found: ${testId}`);
  return node;
}

function nodeByTestId(renderer: ReactTestRenderer, testId: string): ReactTestInstance {
  const nodes = renderer.root.findAllByProps({ 'data-testid': testId });
  if (nodes.length === 0) throw new Error(`node not found: ${testId}`);
  return nodes[0];
}

function findAllByTestId(renderer: ReactTestRenderer, testId: string): ReactTestInstance[] {
  return renderer.root.findAllByProps({ 'data-testid': testId });
}

function inputByTestId(renderer: ReactTestRenderer, testId: string): ReactTestInstance {
  const nodes = renderer.root.findAll(
    (node) =>
      typeof node.type === 'string' &&
      node.type !== 'button' &&
      node.props['data-testid'] === testId
  );
  if (nodes.length === 0) throw new Error(`input not found: ${testId}`);
  return nodes[nodes.length - 1];
}

/** Change a controlled input/textarea by its data-testid. */
async function changeInput(renderer: ReactTestRenderer, testId: string, value: string) {
  const node = inputByTestId(renderer, testId);
  await act(async () => {
    node.props.onChange({ target: { value } });
  });
}

/** Change a controlled input/textarea found by its label text. */
async function changeInputByLabel(renderer: ReactTestRenderer, label: string, value: string) {
  const node = renderer.root.findAllByType('input').find((candidate) => {
    const inputId = candidate.props.id;
    if (!inputId) return false;
    return renderer.root
      .findAllByType('label')
      .some((lab) => lab.props.htmlFor === inputId && textOf(lab) === label);
  });
  if (!node) throw new Error(`input not found by label: ${label}`);
  await act(async () => {
    node.props.onChange({ target: { value } });
  });
}

/**
 * Choose an option from a cpamp Select by its value. The Select is a controlled
 * listbox whose trigger only opens a portal/dropdown in a browser; the test
 * harness calls its `onChange` value callback directly.
 */
async function chooseFromSelect(
  renderer: ReactTestRenderer,
  rootTestId: string,
  ariaLabel: string,
  value: string
) {
  const root = nodeByTestId(renderer, rootTestId);
  const select = root
    .findAllByType(Select)
    .find((candidate) => candidate.props.ariaLabel === ariaLabel);
  if (!select) throw new Error(`select not found under ${rootTestId}: ${ariaLabel}`);
  await act(async () => {
    select.props.onChange(value);
  });
}

/** Choose an option from a standalone cpamp Select by its aria-label. */
async function chooseSelectByLabel(
  renderer: ReactTestRenderer,
  ariaLabel: string,
  value: string
) {
  const select = renderer.root
    .findAllByType(Select)
    .find((candidate) => candidate.props.ariaLabel === ariaLabel);
  if (!select) throw new Error(`select not found: ${ariaLabel}`);
  await act(async () => {
    select.props.onChange(value);
  });
}

/** Toggle a ToggleSwitch inside a wrapper data-testid. */
async function toggleSwitch(renderer: ReactTestRenderer, rootTestId: string, checked: boolean) {
  const root = nodeByTestId(renderer, rootTestId);
  const toggle = root.findAllByType(ToggleSwitch)[0];
  if (!toggle) throw new Error(`toggle not found under ${rootTestId}`);
  await act(async () => {
    toggle.props.onChange(checked);
  });
}

/** Toggle a SelectionCheckbox inside a wrapper data-testid. */
async function toggleCheckbox(renderer: ReactTestRenderer, rootTestId: string, checked: boolean) {
  const root = nodeByTestId(renderer, rootTestId);
  const checkbox = root.findAllByType(SelectionCheckbox)[0];
  if (!checkbox) throw new Error(`checkbox not found under ${rootTestId}`);
  await act(async () => {
    checkbox.props.onChange(checked);
  });
}

/** Click a DropdownMenu item by its label within the menu belonging to `scope`. */
async function clickDropdownItem(scope: ReactTestInstance, label: string) {
  const menu = scope.findAllByType(DropdownMenu)[0];
  if (!menu) throw new Error('dropdown menu not found');
  const item = (menu.props.items as DropdownMenuItem[]).find(
    (candidate): candidate is Extract<DropdownMenuItem, { label: unknown }> =>
      'label' in candidate &&
      (typeof candidate.label === 'string'
        ? candidate.label === label
        : textOf({ ...candidate, children: [candidate.label] } as never) === label)
  );
  if (!item) throw new Error(`dropdown item not found: ${label}`);
  if ('disabled' in item && item.disabled) throw new Error(`dropdown item disabled: ${label}`);
  await act(async () => {
    (item as { onClick: () => void }).onClick();
  });
}

/** A minimal typed PublicApiClient backed by a resource switch for page tests. */
function clientForResources(
  status: GovernanceStatusView,
  overrides: Partial<Record<string, unknown>> = {}
): PublicApiClient {
  const globalConfig: GlobalConfigView = {
    revision: 5,
    updatedAtMs: 2000,
    globalAccess: { ipAccess: { mode: 'allowlist', cidrs: ['10.0.0.0/8'] } },
    globalTraffic: { globalRpm: 300 },
  };
  const get = vi.fn(async (resource: string) => {
    if (resource in overrides) return overrides[resource];
    if (resource === 'cpamp/governance/status') return status;
    if (resource === 'cpamp/governance/pools') return { pools: [basePool] };
    if (resource === `cpamp/governance/pools/${poolId}`) return basePool;
    if (resource === 'cpamp/governance/global') return globalConfig;
    if (resource === 'cpamp/governance/policies') return { policies: [] };
    if (resource === 'api-keys') return { keys: [keyOne, keyTwo, supersededKey] };
    throw new Error(`unexpected GET ${resource}`);
  });
  return { get, post: vi.fn(), put: vi.fn(), delete: vi.fn() } as unknown as PublicApiClient;
}

function LocationProbe() {
  const location = useLocation();
  return <div data-testid="location">{location.pathname + location.search}</div>;
}

function deferred<T>() {
  let resolve!: (value: T) => void;
  const promise = new Promise<T>((res) => {
    resolve = res;
  });
  return { promise, resolve };
}

function rejectableDeferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

async function flush() {
  await act(async () => {
    // A macrotask drains the mocked fetch promises chained through the API.
    await new Promise<void>((resolve) => {
      setTimeout(resolve, 0);
    });
  });
}

describe('Shared pools and global governance', () => {
  let renderer: ReactTestRenderer | null = null;

  beforeEach(async () => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    vi.stubGlobal('window', {
      location: new URL('https://manager.example/console'),
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
    });
    useNotificationStore.getState().clearAll();
    setFullWebLanguage('en');
    await fullWebI18n.changeLanguage('en');
  });

  afterEach(async () => {
    if (renderer) {
      await act(async () => renderer?.unmount());
      renderer = null;
    }
    useNotificationStore.getState().clearAll();
    vi.unstubAllGlobals();
  });

  describe('GovernanceWorkspacePage capability gating', () => {
    async function mountPage(
      client: PublicApiClient,
      initial = '/policies',
      extra: { onDirtyChange?: (dirty: boolean) => void } = {}
    ) {
      await act(async () => {
        renderer = create(
          <MemoryRouter initialEntries={[initial]}>
            <GovernanceWorkspacePage
              client={client}
              credential="test-admin"
              onDirtyChange={extra.onDirtyChange}
            />
            <LocationProbe />
          </MemoryRouter>
        );
      });
      await flush();
    }

    it('renders the External Mode notice with zero governance writes', async () => {
      const statusSpy = vi.fn(async () => externalStatus);
      const api = makeGovernanceApi({ getStatus: statusSpy });
      const transport = vi.fn<typeof fetch>().mockImplementation((url) => {
        if (String(url).endsWith('/cpamp/governance/status')) {
          return Promise.resolve(Response.json(externalStatus));
        }
        return Promise.reject(new Error(`unexpected request ${String(url)}`));
      });
      const client = createPublicApiClient(() => context, transport);
      await act(async () => {
        renderer = create(
          <MemoryRouter initialEntries={['/policies']}>
            <GovernanceWorkspacePage client={client} credential="test-admin" />
          </MemoryRouter>
        );
      });
      await flush();
      expect(statusSpy).not.toHaveBeenCalled();
      const text = JSON.stringify(renderer!.toJSON());
      expect(text).toContain(g('en', 'statusExternalUnsupported'));
      expect(
        renderer!.root.findByProps({ 'data-testid': 'governance-external-unsupported' })
      ).toBeTruthy();
      // The external notice is a canvas EmptyState.
      expect(
        renderer!.root.findByProps({ 'data-testid': 'governance-external-unsupported' })
          .findByProps({ 'data-variant': 'canvas' })
      ).toBeTruthy();
      expect(
        renderer!.root.findAllByProps({ 'data-testid': 'governance-tab-policies' })
      ).toHaveLength(0);
      expect(renderer!.root.findAllByProps({ 'data-testid': 'policies-panel-stub' })).toHaveLength(
        0
      );
      // Only the single GET status probe is sent; no policy/pool/global writes.
      expect(transport).toHaveBeenCalledTimes(1);
      expect(transport.mock.calls[0][0]).toBe(
        'https://manager.example/console/api/v2/cpamp/governance/status'
      );
      expect(transport.mock.calls[0][1]?.method).toBe('GET');
      expect(api.listPolicies).not.toHaveBeenCalled();
    });

    it('renders the pre-completion notice for an incomplete install', async () => {
      const get = vi.fn(async (resource: string) => {
        if (resource === 'cpamp/governance/status') {
          return { ...enabledStatus, supported: false, reason: 'governance_not_ready' };
        }
        throw new Error(`unexpected GET ${resource}`);
      });
      const client = { get, post: vi.fn(), put: vi.fn(), delete: vi.fn() } as unknown as PublicApiClient;
      await mountPage(client);
      const incomplete = renderer!.root.findByProps({ 'data-testid': 'governance-incomplete' });
      expect(incomplete).toBeTruthy();
      const text = JSON.stringify(renderer!.toJSON());
      expect(text).toContain(g('en', 'statusIncomplete'));
      expect(incomplete.findByProps({ 'data-variant': 'canvas' })).toBeTruthy();
      expect(renderer!.root.findAllByProps({ 'data-testid': 'governance-tab-pools' })).toHaveLength(
        0
      );
      // Refresh recovery: re-probes the status endpoint.
      const before = get.mock.calls.length;
      await act(async () => {
        buttonByText(renderer!, g('en', 'refresh')).props.onClick();
      });
      await flush();
      expect(get.mock.calls.length).toBeGreaterThan(before);
    });

    it('shows the read-only status pill inside the workspace control bar and passes readOnly to child panels when embedded_disabled', async () => {
      await mountPage(clientForResources(disabledStatus));
      const pill = renderer!.root.findByProps({
        'data-testid': 'governance-embedded-disabled-banner',
      });
      expect(pill).toBeTruthy();
      // The pill is passed into the active panel's PageControlBar (Row 1) through
      // the workspaceBarActions slot — the stub panel renders that bar, and the
      // pill is inside it, never as a separate banner above the control bar.
      const stubBar = nodeByTestId(renderer!, 'policies-panel-control-bar');
      expect(stubBar.findAllByProps({ 'data-testid': 'governance-embedded-disabled-banner' })).toContain(
        pill
      );
      expect(
        renderer!.root.findByProps({ 'data-testid': 'policies-panel-stub' }).props['data-readonly']
      ).toBe('true');
      await act(async () => {
        renderer!.root
          .findByProps({ 'data-testid': 'governance-tab-pools' })
          .props.onClick({ preventDefault: vi.fn() });
      });
      await flush();
      expect(renderer!.root.findByType(SharedQuotaPoolsPanel).props.readOnly).toBe(true);
      await act(async () => {
        renderer!.root
          .findByProps({ 'data-testid': 'governance-tab-global' })
          .props.onClick({ preventDefault: vi.fn() });
      });
      await flush();
      expect(renderer!.root.findByType(GlobalGovernancePanel).props.readOnly).toBe(true);
    });

    it('passes the read-only status pill to the shared pools panel control bar', async () => {
      await mountPage(clientForResources(disabledStatus), '/policies?tab=pools');
      await flush();
      const poolsPanel = renderer!.root.findByType(SharedQuotaPoolsPanel);
      expect(poolsPanel.props.readOnly).toBe(true);
      expect(poolsPanel.props.workspaceBarActions).toBeTruthy();
      // The workspace control bar is inside the panel's page control bar (Row 1).
      const bars = renderer!.root.findAllByType(PageControlBar);
      expect(bars.length).toBeGreaterThan(0);
      const poolBar = bars.find((bar) => bar.props.testId === 'pool-control-bar');
      expect(poolBar).toBeTruthy();
      const pill = nodeByTestId(renderer!, 'governance-embedded-disabled-banner');
      expect(poolBar!.findAllByProps({ 'data-testid': 'governance-embedded-disabled-banner' })).toContain(
        pill
      );
    });

    it('switches between policies, shared pools and global tabs when embedded_enabled', async () => {
      await mountPage(clientForResources(enabledStatus));
      expect(
        renderer!.root.findAllByProps({ 'data-testid': 'governance-embedded-disabled-banner' })
      ).toHaveLength(0);
      expect(
        renderer!.root.findByProps({ 'data-testid': 'policies-panel-stub' }).props['data-readonly']
      ).toBe('false');
      expect(renderer!.root.findByProps({ 'data-testid': 'governance-tab-policies' })).toBeTruthy();
      expect(renderer!.root.findByProps({ 'data-testid': 'governance-tab-pools' })).toBeTruthy();
      expect(renderer!.root.findByProps({ 'data-testid': 'governance-tab-global' })).toBeTruthy();
      expect(
        renderer!.root.findByProps({ 'data-testid': 'location' }).props.children
      ).toBe('/policies');

      await act(async () => {
        renderer!.root
          .findByProps({ 'data-testid': 'governance-tab-pools' })
          .props.onClick({ preventDefault: vi.fn() });
      });
      await flush();
      const poolsPanel = renderer!.root.findByType(SharedQuotaPoolsPanel);
      expect(poolsPanel.props.readOnly).toBe(false);
      expect(renderer!.root.findAllByProps({ 'data-testid': 'policies-panel-stub' })).toHaveLength(
        0
      );
      expect(
        renderer!.root.findByProps({ 'data-testid': 'location' }).props.children
      ).toBe('/policies?tab=pools');

      await act(async () => {
        renderer!.root
          .findByProps({ 'data-testid': 'governance-tab-global' })
          .props.onClick({ preventDefault: vi.fn() });
      });
      await flush();
      const globalPanel = renderer!.root.findByType(GlobalGovernancePanel);
      expect(globalPanel.props.status?.restoreEpoch).toBe(2);
      expect(
        renderer!.root.findAllByProps({ 'data-testid': 'shared-quota-pools-panel' })
      ).toHaveLength(0);
      expect(
        renderer!.root.findByProps({ 'data-testid': 'location' }).props.children
      ).toBe('/policies?tab=global');

      // Back to policies clears the explicit ?tab=.
      await act(async () => {
        renderer!.root
          .findByProps({ 'data-testid': 'governance-tab-policies' })
          .props.onClick({ preventDefault: vi.fn() });
      });
      await flush();
      expect(
        renderer!.root.findByProps({ 'data-testid': 'location' }).props.children
      ).toBe('/policies');
      expect(renderer!.root.findByProps({ 'data-testid': 'policies-panel-stub' })).toBeTruthy();
    });

    it('deep-links ?tab=pools&pool=<id> straight to the shared pool detail drawer', async () => {
      const client = clientForResources(enabledStatus, {
        [`cpamp/governance/pools/${poolId}`]: basePool,
      });
      await mountPage(client, `/policies?tab=pools&pool=${poolId}`);
      await flush();
      const drawer = nodeByTestId(renderer!, 'mock-drawer');
      expect(drawer).toBeTruthy();
      expect(JSON.stringify(renderer!.toJSON())).toContain(`pool-member-${keyId}`);
      // Consuming the deep-link clears only the pool param, keeping the tab.
      expect(
        renderer!.root.findByProps({ 'data-testid': 'location' }).props.children
      ).toBe('/policies?tab=pools');
    });

    it('navigates to the API key route with the key id in the query string only', async () => {
      await mountPage(clientForResources(enabledStatus));
      await act(async () => {
        renderer!.root
          .findByProps({ 'data-testid': 'policies-navigate-key' })
          .props.onClick();
      });
      expect(renderer!.root.findByProps({ 'data-testid': 'location' }).props.children).toBe(
        '/api-keys?key=key-1'
      );
    });

    it('ignores foreign route search params while hidden and does not switch the active tab', async () => {
      const client = clientForResources(enabledStatus);
      function NavProbe() {
        const navigate = useNavigate();
        return (
          <button
            type="button"
            data-testid="nav-probe"
            onClick={() => navigate('/policies?key=abc')}
          />
        );
      }
      function TestPage({ visible }: { visible: boolean }) {
        return (
          <MemoryRouter initialEntries={['/policies?tab=global']}>
            <GovernanceWorkspacePage
              client={client}
              credential="test-admin"
              visible={visible}
            />
            <NavProbe />
            <LocationProbe />
          </MemoryRouter>
        );
      }

      await act(async () => {
        renderer = create(<TestPage visible />);
      });
      await flush();
      expect(renderer!.root.findByType(GlobalGovernancePanel)).toBeTruthy();

      // Hide the workspace, then land on a foreign route query.
      await act(async () => {
        renderer!.update(<TestPage visible={false} />);
      });
      await flush();
      await act(async () => {
        renderer!.root.findByProps({ 'data-testid': 'nav-probe' }).props.onClick();
      });
      await flush();
      expect(
        renderer!.root.findByProps({ 'data-testid': 'location' }).props.children
      ).toContain('key=abc');

      // Show again: no explicit ?tab= in the foreign query, so the tab stays Global.
      await act(async () => {
        renderer!.update(<TestPage visible />);
      });
      await flush();
      expect(renderer!.root.findByType(GlobalGovernancePanel)).toBeTruthy();
    });

    it('asks before leaving the Global tab or refreshing with unsaved changes', async () => {
      const client = clientForResources(enabledStatus);
      const getMock = client.get as unknown as ReturnType<typeof vi.fn>;
      const statusCalls = () =>
        getMock.mock.calls.filter(
          ([resource]) => resource === 'cpamp/governance/status'
        ).length;

      await mountPage(client, '/policies?tab=global');
      expect(renderer!.root.findByType(GlobalGovernancePanel)).toBeTruthy();
      await changeInput(renderer!, 'global-traffic-globalRpm', '666');
      expect(nodeByTestId(renderer!, 'global-save-btn').props.disabled).toBe(false);

      // Attempt to switch to Pools: the unsaved-change modal appears and blocks the switch.
      await act(async () => {
        renderer!.root
          .findByProps({ 'data-testid': 'governance-tab-pools' })
          .props.onClick({ preventDefault: vi.fn() });
      });
      await flush();
      expect(nodeByTestId(renderer!, 'governance-unsaved-confirm-modal')).toBeTruthy();
      expect(renderer!.root.findByType(GlobalGovernancePanel)).toBeTruthy();

      // Cancel preserves edits and keeps the Global tab.
      await act(async () => {
        nodeByTestId(renderer!, 'governance-unsaved-confirm-cancel').props.onClick();
      });
      await flush();
      expect(
        renderer!.root.findAllByProps({ 'data-testid': 'governance-unsaved-confirm-modal' })
      ).toHaveLength(0);
      expect(inputByTestId(renderer!, 'global-traffic-globalRpm').props.value).toBe('666');
      expect(nodeByTestId(renderer!, 'global-save-btn').props.disabled).toBe(false);

      // Attempt to Refresh: the modal appears (and the status probe is not re-issued).
      const before = statusCalls();
      await act(async () => {
        renderer!.root
          .findByProps({ 'data-testid': 'governance-refresh-btn' })
          .props.onClick();
      });
      await flush();
      expect(nodeByTestId(renderer!, 'governance-unsaved-confirm-modal')).toBeTruthy();
      expect(statusCalls()).toBe(before);

      // Cancel continues to preserve the draft.
      await act(async () => {
        nodeByTestId(renderer!, 'governance-unsaved-confirm-cancel').props.onClick();
      });
      await flush();
      expect(inputByTestId(renderer!, 'global-traffic-globalRpm').props.value).toBe('666');

      // Retry Refresh and Continue: the refresh runs.
      await act(async () => {
        renderer!.root
          .findByProps({ 'data-testid': 'governance-refresh-btn' })
          .props.onClick();
      });
      await flush();
      await act(async () => {
        nodeByTestId(renderer!, 'governance-unsaved-confirm-continue').props.onClick();
      });
      await flush();
      expect(statusCalls()).toBeGreaterThan(before);

      // Leave a fresh dirty edit and Continue a tab switch to Pools.
      await changeInput(renderer!, 'global-traffic-globalRpm', '777');
      await act(async () => {
        renderer!.root
          .findByProps({ 'data-testid': 'governance-tab-pools' })
          .props.onClick({ preventDefault: vi.fn() });
      });
      await flush();
      await act(async () => {
        nodeByTestId(renderer!, 'governance-unsaved-confirm-continue').props.onClick();
      });
      await flush();
      expect(renderer!.root.findByType(SharedQuotaPoolsPanel)).toBeTruthy();
    });

    it('keeps unsaved-change protection active when a confirmed Global refresh fails to reload config', async () => {
      let configCalls = 0;
      const baseClient = clientForResources(enabledStatus);
      const client: PublicApiClient = {
        ...baseClient,
        get: <T = unknown>(resource: string, credential?: Parameters<PublicApiClient['get']>[1]) => {
          if (resource === 'cpamp/governance/global') {
            configCalls += 1;
            if (configCalls >= 2) {
              return Promise.reject(new PublicApiError('network'));
            }
          }
          return baseClient.get<T>(resource, credential);
        },
      };
      const onDirtyChange = vi.fn();
      await mountPage(client, '/policies?tab=global', { onDirtyChange });
      expect(renderer!.root.findByType(GlobalGovernancePanel)).toBeTruthy();

      await changeInput(renderer!, 'global-traffic-globalRpm', '666');
      expect(onDirtyChange).toHaveBeenLastCalledWith(true);

      // Confirm Refresh, but getGlobalConfig fails so the unsaved draft survives.
      await act(async () => {
        renderer!.root
          .findByProps({ 'data-testid': 'governance-refresh-btn' })
          .props.onClick();
      });
      await flush();
      await act(async () => {
        nodeByTestId(renderer!, 'governance-unsaved-confirm-continue').props.onClick();
      });
      await flush();

      // Draft and dirty guard must BOTH still be active.
      expect(inputByTestId(renderer!, 'global-traffic-globalRpm').props.value).toBe('666');
      expect(onDirtyChange).toHaveBeenLastCalledWith(true);

      // Attempting to switch tabs afterwards must STILL trigger the unsaved confirmation modal.
      await act(async () => {
        renderer!.root
          .findByProps({ 'data-testid': 'governance-tab-pools' })
          .props.onClick({ preventDefault: vi.fn() });
      });
      await flush();
      expect(nodeByTestId(renderer!, 'governance-unsaved-confirm-modal')).toBeTruthy();
      expect(renderer!.root.findByType(GlobalGovernancePanel)).toBeTruthy();
    });
  });

  describe('SharedQuotaPoolsPanel', () => {
    async function mountPools(
      api: GovernanceApi,
      client: PublicApiClient,
      props: Partial<React.ComponentProps<typeof SharedQuotaPoolsPanel>> = {}
    ) {
      await act(async () => {
        renderer = create(
          <SharedQuotaPoolsPanel
            api={api}
            client={client}
            lang="en"
            readOnly={false}
            onNavigateToKey={vi.fn()}
            onDataChanged={vi.fn()}
            {...props}
          />
        );
      });
      await flush();
    }

    /** Open the pool row/table dropdown menu for `poolId` and invoke `label`. */
    async function openRowMenu(poolIdToOpen: string, label: string) {
      const row = nodeByTestId(renderer!, `pool-row-${poolIdToOpen}`);
      await clickDropdownItem(row, label);
      await flush();
    }

    it('lists pools in the 5-column table and card views, filters and paginates', async () => {
      const api = makeGovernanceApi();
      const { client } = makeClient();
      await act(async () => {
        renderer = create(
          <SharedQuotaPoolsPanel api={api} client={client} lang="en" readOnly={false} />
        );
      });
      await flush();
      expect(api.listPools).toHaveBeenCalledTimes(1);
      expect(nodeByTestId(renderer!, 'pool-table-view')).toBeTruthy();
      // 5-column table: name, summary, state, members, actions.
      const headers = nodeByTestId(renderer!, 'pool-table-view')
        .findAllByType('th')
        .map((th) => textOf(th));
      expect(headers).toEqual([
        g('en', 'name'),
        g('en', 'uxSummaryColumn'),
        g('en', 'state'),
        g('en', 'members'),
        g('en', 'actions'),
      ]);
      expect(
        nodeByTestId(renderer!, `pool-row-${poolId}`)
          .findAllByType('td')
          .length
      ).toBe(5);
      expect(nodeByTestId(renderer!, 'pool-pagination')).toBeTruthy();
      expect(nodeByTestId(renderer!, 'pool-pagination-info')).toBeTruthy();

      await act(async () => {
        nodeByTestId(renderer!, 'pool-view-cards').props.onClick();
      });
      expect(nodeByTestId(renderer!, 'pool-card-view')).toBeTruthy();
      expect(nodeByTestId(renderer!, `pool-card-${poolId}`)).toBeTruthy();

      await act(async () => {
        nodeByTestId(renderer!, 'pool-view-table').props.onClick();
      });
      expect(nodeByTestId(renderer!, 'pool-table-view')).toBeTruthy();
    });

    it('lists pools, filters them and opens the detail drawer with member key details', async () => {
      const api = makeGovernanceApi();
      const { client, get } = makeClient();
      const onNavigate = vi.fn();
      await act(async () => {
        renderer = create(
          <SharedQuotaPoolsPanel
            api={api}
            client={client}
            lang="en"
            readOnly={false}
            onNavigateToKey={onNavigate}
            onDataChanged={vi.fn()}
          />
        );
      });
      await flush();
      expect(api.listPools).toHaveBeenCalledTimes(1);
      expect(renderer!.root.findByProps({ 'data-testid': `pool-row-${poolId}` })).toBeTruthy();

      await openPoolDetail(renderer!, poolId);
      expect(api.getPool).toHaveBeenCalledWith(poolId);
      expect(get).toHaveBeenCalledWith('api-keys', credential);
      const detail = renderer!.root.findByProps({ 'data-testid': 'pool-detail-drawer' });
      expect(detail).toBeTruthy();
      expect(JSON.stringify(renderer!.toJSON())).toContain('Key One');
      expect(JSON.stringify(renderer!.toJSON())).toContain(g('en', 'enforcementSoft'));

      // The detail drawer exposes rules and members tabs.
      expect(nodeByTestId(renderer!, 'pool-detail-tab-rules')).toBeTruthy();
      expect(nodeByTestId(renderer!, 'pool-detail-tab-members')).toBeTruthy();
      expect(nodeByTestId(renderer!, 'pool-detail-rule-0')).toBeTruthy();

      await act(async () => {
        nodeByTestId(renderer!, 'pool-detail-tab-members').props.onClick();
      });
      expect(nodeByTestId(renderer!, 'pool-detail-members-tab').props.hidden).toBe(false);

      await act(async () => {
        renderer!.root.findByProps({ 'data-testid': `pool-member-jump-${keyId}` }).props.onClick();
      });
      expect(onNavigate).toHaveBeenCalledWith(keyId);
    });

    it('filters pools by search and state, and switches between table and card views', async () => {
      const disabledPool: PoolView = {
        ...basePool,
        id: 'd'.repeat(32),
        name: 'Dormant pool',
        state: 'disabled',
        memberCount: 0,
        memberIds: [],
      };
      const api = makeGovernanceApi({ listPools: vi.fn(async () => [basePool, disabledPool]) });
      const { client } = makeClient();
      await mountPools(api, client);
      expect(renderer!.root.findByProps({ 'data-testid': `pool-row-${basePool.id}` })).toBeTruthy();
      expect(
        renderer!.root.findByProps({ 'data-testid': `pool-row-${disabledPool.id}` })
      ).toBeTruthy();

      await act(async () => {
        renderer!.root
          .findByProps({ 'data-testid': 'pool-state-filter-disabled' })
          .props.onClick();
      });
      expect(
        renderer!.root.findAllByProps({ 'data-testid': `pool-row-${basePool.id}` })
      ).toHaveLength(0);
      expect(
        renderer!.root.findByProps({ 'data-testid': `pool-row-${disabledPool.id}` })
      ).toBeTruthy();

      await act(async () => {
        renderer!.root.findByProps({ 'data-testid': 'pool-state-filter-all' }).props.onClick();
      });
      const searchInput = renderer!.root
        .findAllByType('input')
        .find((node) => node.props['aria-label'] === g('en', 'poolSearchPlaceholder'))!;
      await act(async () => {
        searchInput.props.onChange({ target: { value: 'dormant' } });
      });
      expect(
        renderer!.root.findAllByProps({ 'data-testid': `pool-row-${basePool.id}` })
      ).toHaveLength(0);
      expect(
        renderer!.root.findByProps({ 'data-testid': 'pool-row-' + disabledPool.id })
      ).toBeTruthy();

      await act(async () => {
        renderer!.root.findByProps({ 'data-testid': 'pool-view-cards' }).props.onClick();
      });
      expect(
        renderer!.root.findByProps({ 'data-testid': `pool-card-${disabledPool.id}` })
      ).toBeTruthy();
    });

    it('confirms deactivating an active pool with members and activates directly with the expected revision', async () => {
      const setPoolState = vi.fn(async (id: string, req: Parameters<GovernanceApi['setPoolState']>[1]) => ({
        ...basePool,
        id,
        revision: 3,
        state: req.state,
        ...(req.state === 'active' ? { memberCount: 0, memberIds: [] } : {}),
      }));
      const api = makeGovernanceApi({ setPoolState });
      const { client } = makeClient();
      await mountPools(api, client);

      // An active pool with members opens the disable confirmation modal first.
      await openRowMenu(poolId, g('en', 'poolStateDeactivate'));
      expect(setPoolState).not.toHaveBeenCalled();
      expect(nodeByTestId(renderer!, 'pool-disable-modal')).toBeTruthy();
      await act(async () => {
        nodeByTestId(renderer!, 'pool-disable-confirm').props.onClick();
      });
      await flush();
      expect(setPoolState).toHaveBeenCalledWith(poolId, {
        expectedRevision: 2,
        state: 'disabled',
      });
      expect(findAllByTestId(renderer!, 'pool-disable-modal')).toHaveLength(0);

      // A memberless active pool deactivates directly without the confirmation modal.
      const memberlessPool: PoolView = {
        ...basePool,
        state: 'active',
        memberCount: 0,
        memberIds: [],
      };
      const api2 = makeGovernanceApi({
        setPoolState,
        listPools: vi.fn(async () => [memberlessPool]),
      });
      await act(async () => renderer!.unmount());
      await mountPools(api2, client);
      setPoolState.mockClear();
      await openRowMenu(poolId, g('en', 'poolStateDeactivate'));
      expect(findAllByTestId(renderer!, 'pool-disable-modal')).toHaveLength(0);
      expect(setPoolState).toHaveBeenCalledWith(poolId, {
        expectedRevision: 2,
        state: 'disabled',
      });

      // A disabled pool activates directly without a confirmation modal.
      const disabledPool: PoolView = {
        ...basePool,
        state: 'disabled',
        memberCount: 0,
        memberIds: [],
      };
      const api3 = makeGovernanceApi({
        setPoolState,
        listPools: vi.fn(async () => [disabledPool]),
      });
      await act(async () => renderer!.unmount());
      await mountPools(api3, client);
      setPoolState.mockClear();
      await openRowMenu(poolId, g('en', 'poolStateActivate'));
      expect(findAllByTestId(renderer!, 'pool-disable-modal')).toHaveLength(0);
      expect(setPoolState).toHaveBeenCalledWith(poolId, {
        expectedRevision: 2,
        state: 'active',
      });

      // Disabling an active pool with members from the detail drawer confirms in the sub-view.
      await act(async () => renderer!.unmount());
      await mountPools(api, client);
      setPoolState.mockClear();
      await openPoolDetail(renderer!, poolId);
      await act(async () => {
        nodeByTestId(renderer!, 'pool-detail-toggle-state-btn').props.onClick();
      });
      expect(setPoolState).not.toHaveBeenCalled();
      expect(nodeByTestId(renderer!, 'pool-detail-disable-subview')).toBeTruthy();
      await act(async () => {
        nodeByTestId(renderer!, 'pool-detail-disable-confirm').props.onClick();
      });
      await flush();
      expect(setPoolState).toHaveBeenCalledWith(poolId, {
        expectedRevision: 2,
        state: 'disabled',
      });
      expect(findAllByTestId(renderer!, 'pool-detail-disable-subview')).toHaveLength(0);
    });

    it('adds an available non-revoked member and surfaces 409 governance_pool_limit_exceeded', async () => {
      const addPoolMember = vi.fn(async (id: string, key: string) => ({
        poolId: id,
        apiKeyId: key,
        created: true,
        createdAtMs: 1000,
      }));
      const api = makeGovernanceApi({ addPoolMember });
      const { client } = makeClient();
      await mountPools(api, client);
      await openPoolDetail(renderer!, poolId);
      await act(async () => {
        nodeByTestId(renderer!, 'pool-detail-tab-members').props.onClick();
      });
      const select = nodeByTestId(renderer!, 'pool-add-member-select').findByType(Select);
      const optionValues = (select.props.options as Array<{ value: string }>).map(
        (option) => option.value
      );
      // Only the non-member, non-superseded key can be chosen.
      expect(optionValues).toContain(keyTwo.id);
      expect(optionValues).not.toContain(supersededKey.id);
      expect(optionValues).not.toContain(keyId);
      await act(async () => {
        select.props.onChange(secondKeyId);
      });
      await act(async () => {
        renderer!.root.findByProps({ 'data-testid': 'pool-add-member-btn' }).props.onClick();
      });
      await flush();
      expect(addPoolMember).toHaveBeenCalledWith(poolId, secondKeyId);

      addPoolMember.mockRejectedValueOnce(
        new PublicApiError('http', 409, undefined, 'governance_pool_limit_exceeded')
      );
      await act(async () => {
        nodeByTestId(renderer!, 'pool-add-member-select')
          .findByType(Select)
          .props.onChange(secondKeyId);
      });
      await act(async () => {
        renderer!.root.findByProps({ 'data-testid': 'pool-add-member-btn' }).props.onClick();
      });
      await flush();
      expect(JSON.stringify(renderer!.toJSON())).toContain(g('en', 'errorPoolLimitExceeded'));
    });

    it('removes a pool member via the drawer sub-view', async () => {
      const removePoolMember = vi.fn(async () => undefined);
      const api = makeGovernanceApi({ removePoolMember });
      const { client } = makeClient();
      await mountPools(api, client);
      await openPoolDetail(renderer!, poolId);
      await act(async () => {
        nodeByTestId(renderer!, 'pool-detail-tab-members').props.onClick();
      });
      await act(async () => {
        buttonByTestId(renderer!, `pool-remove-member-${keyId}`).props.onClick();
      });
      expect(nodeByTestId(renderer!, 'pool-detail-remove-member-subview')).toBeTruthy();
      await act(async () => {
        nodeByTestId(renderer!, 'pool-remove-member-confirm').props.onClick();
      });
      await flush();
      expect(removePoolMember).toHaveBeenCalledWith(poolId, keyId);
    });

    it('creates a pool with an explicit soft rule payload and validates the rule matrix inputs', async () => {
      const createPool = vi.fn(async (req: Parameters<GovernanceApi['createPool']>[0]) => ({
        id: 'n'.repeat(32),
        name: req.name,
        revision: 1,
        state: 'active' as const,
        rules: req.rules,
        memberCount: 0,
        memberIds: [],
        createdAtMs: 1000,
        updatedAtMs: 1000,
      }));
      const api = makeGovernanceApi({ createPool });
      const { client } = makeClient();
      await mountPools(api, client);
      await act(async () => {
        buttonByTestId(renderer!, 'pool-create-btn').props.onClick();
      });
      expect(nodeByTestId(renderer!, 'pool-editor-drawer')).toBeTruthy();

      await changeInput(renderer!, 'pool-name-input', 'Shared requests');
      // Default soft/rolling rule; pick the 1-minute window preset and limit 50.
      await act(async () => {
        buttonByText(renderer!, g('en', 'durationPreset1m')).props.onClick();
      });
      await changeInput(renderer!, 'pool-rule-limit-0', '50');
      await act(async () => {
        renderer!.root.findByType('form').props.onSubmit({ preventDefault: vi.fn() });
      });
      await flush();
      expect(createPool).toHaveBeenCalledTimes(1);
      expect(createPool).toHaveBeenCalledWith({
        name: 'Shared requests',
        rules: [
          {
            metric: 'request',
            enforcement: 'soft',
            action: 'reject',
            durability: 'none',
            limitValue: 50,
            window: { kind: 'rolling', durationMs: 60000 },
          },
        ],
      });
    });

    it('rejects a hard rolling request rule above 10000 and coerces token metrics to soft', async () => {
      const createPool = vi.fn();
      const api = makeGovernanceApi({ createPool });
      const { client } = makeClient();
      await mountPools(api, client);
      await act(async () => {
        buttonByTestId(renderer!, 'pool-create-btn').props.onClick();
      });
      await changeInput(renderer!, 'pool-name-input', 'Hard pool');

      // Choose the default rule's intent: hard_durable is only for request metrics.
      await chooseFromSelect(renderer!, 'pool-rule-item-0', g('en', 'uxRuleIntentLabel'), 'hard_durable');
      await changeInput(renderer!, 'pool-rule-limit-0', '10001');
      await act(async () => {
        renderer!.root.findByType('form').props.onSubmit({ preventDefault: vi.fn() });
      });
      await flush();
      expect(createPool).not.toHaveBeenCalled();
      expect(nodeByTestId(renderer!, 'pool-editor-error')).toBeTruthy();

      // Switching the metric to token removes the hard option and resets to soft.
      await chooseFromSelect(renderer!, 'pool-rule-item-0', g('en', 'quotaRuleMetric'), 'token');
      const intentSelect = nodeByTestId(renderer!, 'pool-rule-item-0')
        .findAllByType(Select)
        .find((select) => select.props.ariaLabel === g('en', 'uxRuleIntentLabel'))!;
      expect(intentSelect.props.value).toBe('soft_block');
      const optionValues = (intentSelect.props.options as Array<{ value: string }>).map(
        (option) => option.value
      );
      expect(optionValues).toContain('soft_block');
      expect(optionValues).not.toContain('hard_runtime');
      expect(optionValues).not.toContain('hard_durable');
    });

    it('updates a pool with the expected revision and preserves rule ids', async () => {
      const updatePool = vi.fn(async (id: string, req: Parameters<GovernanceApi['updatePool']>[1]) => ({
        ...basePool,
        id,
        name: req.name,
        revision: 3,
        rules: req.rules,
      }));
      const api = makeGovernanceApi({ updatePool });
      const { client } = makeClient();
      await mountPools(api, client);
      await openRowMenu(poolId, g('en', 'edit'));
      await act(async () => {
        renderer!.root.findByType('form').props.onSubmit({ preventDefault: vi.fn() });
      });
      await flush();
      expect(updatePool).toHaveBeenCalledWith(poolId, {
        expectedRevision: 2,
        name: 'Team pool',
        rules: [
          {
            id: poolRule.id,
            metric: 'request',
            enforcement: 'soft',
            action: 'reject',
            durability: 'none',
            limitValue: 100,
            window: { kind: 'rolling', durationMs: 60000 },
          },
        ],
      });
    });

    it('reloads the pool list and reopens the conflict notice after a 409 update conflict', async () => {
      const updatePool = vi.fn(async () => {
        throw new PublicApiError('http', 409, undefined, 'governance_revision_conflict');
      });
      const listPools = vi.fn(async () => [basePool]);
      const api = makeGovernanceApi({ updatePool, listPools });
      const { client } = makeClient();
      await mountPools(api, client);
      await openRowMenu(poolId, g('en', 'edit'));
      await changeInput(renderer!, 'pool-name-input', 'Renamed pool');
      await act(async () => {
        renderer!.root.findByType('form').props.onSubmit({ preventDefault: vi.fn() });
      });
      await flush();
      expect(nodeByTestId(renderer!, 'pool-editor-conflict-notice')).toBeTruthy();
      expect(JSON.stringify(renderer!.toJSON())).toContain(g('en', 'errorRevisionConflict'));
      expect(listPools.mock.calls.length).toBeGreaterThan(1);
    });

    it('blocks deleting a pool with members and surfaces a 409 governance_pool_in_use', async () => {
      const deletePool = vi.fn(async () => {
        throw new PublicApiError('http', 409, undefined, 'governance_pool_in_use');
      });
      const api = makeGovernanceApi({ deletePool });
      const { client } = makeClient();
      await mountPools(api, client);
      // A pool with members cannot be deleted from the list menu.
      const row = nodeByTestId(renderer!, `pool-row-${poolId}`);
      const menu = row.findAllByType(DropdownMenu)[0];
      const deleteItem = (menu.props.items as DropdownMenuItem[]).find(
        (item): item is Extract<DropdownMenuItem, { key: string }> =>
          'key' in item && item.key === 'delete'
      ) as { disabled?: boolean };
      expect(deleteItem.disabled).toBe(true);
      // Opening the detail shows the members and the guarded delete sub-view.
      await openPoolDetail(renderer!, poolId);
      expect(nodeByTestId(renderer!, 'pool-detail-delete-btn').props.disabled).toBe(true);
      await act(async () => {
        nodeByTestId(renderer!, 'pool-detail-tab-members').props.onClick();
      });
      expect(nodeByTestId(renderer!, 'pool-detail-members-tab').props.hidden).toBe(false);
      expect(nodeByTestId(renderer!, `pool-member-${keyId}`)).toBeTruthy();
      await act(async () => {
        nodeByTestId(renderer!, 'mock-drawer-close').props.onClick();
      });
      await flush();
      expect(findAllByTestId(renderer!, 'mock-drawer')).toHaveLength(0);

      // With no members the delete is attempted; a server-side in-use refusal is surfaced.
      const noMemberPool: PoolView = {
        ...basePool,
        state: 'disabled',
        memberCount: 0,
        memberIds: [],
      };
      // The first getPool (list delete flow) returns the stale zero-member view;
      // the second (post-refusal refresh) still reports zero members.
      const getPoolZero = vi.fn(async () => noMemberPool);
      const api2 = makeGovernanceApi({
        deletePool,
        listPools: vi.fn(async () => [noMemberPool]),
        getPool: getPoolZero,
      });
      await act(async () => renderer!.unmount());
      await mountPools(api2, client);
      await openRowMenu(noMemberPool.id, g('en', 'delete'));
      expect(nodeByTestId(renderer!, 'pool-delete-confirm').props.disabled).toBe(false);
      await act(async () => {
        nodeByTestId(renderer!, 'pool-delete-confirm').props.onClick();
      });
      await flush();
      expect(deletePool).toHaveBeenCalledWith(poolId, 2);
      // A server-side in-use refusal flips the delete modal to the in-use guard:
      // the modal must never claim the zero-member pool can be deleted.
      const guardText = textOf(nodeByTestId(renderer!, 'pool-delete-guard'));
      expect(guardText).toContain(g('en', 'errorPoolInUse'));
      expect(guardText).not.toContain(g('en', 'poolDeleteGuardMembers', { count: 0 }));
      expect(guardText).not.toContain(g('en', 'poolDeleteGuardReady'));
      expect(nodeByTestId(renderer!, 'pool-delete-open-members')).toBeTruthy();
      expect(findAllByTestId(renderer!, 'pool-delete-confirm')).toHaveLength(0);

      // Once the refresh reports two members, the guard names the member count and
      // offers opening the members tab.
      const twoMemberPool: PoolView = {
        ...noMemberPool,
        memberCount: 2,
        memberIds: [keyId, secondKeyId],
      };
      const deletePool2 = vi.fn(async () => {
        throw new PublicApiError('http', 409, undefined, 'governance_pool_in_use');
      });
      let getPoolCalls = 0;
      const api3 = makeGovernanceApi({
        deletePool: deletePool2,
        listPools: vi.fn(async () => [noMemberPool]),
        getPool: vi.fn(async () => {
          getPoolCalls += 1;
          return getPoolCalls === 1 ? noMemberPool : twoMemberPool;
        }),
      });
      await act(async () => renderer!.unmount());
      await mountPools(api3, client);
      await openRowMenu(noMemberPool.id, g('en', 'delete'));
      await act(async () => {
        nodeByTestId(renderer!, 'pool-delete-confirm').props.onClick();
      });
      await flush();
      // The modal marks the pool blocked (in-use) after the refusal; the
      // refreshed member count is then reflected in the detail header.
      expect(textOf(nodeByTestId(renderer!, 'pool-delete-guard'))).toContain(
        g('en', 'errorPoolInUse')
      );
      await act(async () => {
        nodeByTestId(renderer!, 'pool-delete-open-members').props.onClick();
      });
      await flush();
      expect(findAllByTestId(renderer!, 'pool-delete-modal')).toHaveLength(0);
      expect(nodeByTestId(renderer!, 'pool-detail-members-tab').props.hidden).toBe(false);
      const detail = renderer!.root.findByProps({ 'data-testid': 'mock-drawer' });
      expect(textOf(detail)).toContain(
        `${g('en', 'poolMembers')}: 2 / ${'1,024'}`
      );
    });

    it('deletes a memberless pool from the drawer sub-view with expectedRevision', async () => {
      const deletePool = vi.fn(async () => undefined);
      const noMemberPool: PoolView = {
        ...basePool,
        revision: 4,
        state: 'disabled',
        memberCount: 0,
        memberIds: [],
      };
      const api = makeGovernanceApi({
        deletePool,
        listPools: vi.fn(async () => [noMemberPool]),
        getPool: vi.fn(async () => noMemberPool),
      });
      const { client } = makeClient();
      await mountPools(api, client);
      await openPoolDetail(renderer!, poolId);
      expect(nodeByTestId(renderer!, 'pool-detail-delete-btn').props.disabled).toBe(false);
      await act(async () => {
        nodeByTestId(renderer!, 'pool-detail-delete-btn').props.onClick();
      });
      expect(nodeByTestId(renderer!, 'pool-detail-delete-subview')).toBeTruthy();
      await act(async () => {
        nodeByTestId(renderer!, 'pool-detail-delete-confirm').props.onClick();
      });
      await flush();
      expect(deletePool).toHaveBeenCalledWith(poolId, 4);
      expect(findAllByTestId(renderer!, 'mock-drawer')).toHaveLength(0);
      expect(findAllByTestId(renderer!, `pool-row-${poolId}`)).toHaveLength(0);
    });

    it('disables create/edit/toggle/member-add/delete controls when readOnly', async () => {
      const api = makeGovernanceApi();
      const { client } = makeClient();
      await mountPools(api, client, { readOnly: true });
      expect(nodeByTestId(renderer!, 'pool-create-btn').props.disabled).toBe(true);
      expect(nodeByTestId(renderer!, `pool-edit-${poolId}`).props.disabled).toBe(true);
      const row = nodeByTestId(renderer!, `pool-row-${poolId}`);
      const menu = row.findAllByType(DropdownMenu)[0];
      const items = menu.props.items as DropdownMenuItem[];
      const edit = items.find(
        (item): item is Extract<DropdownMenuItem, { key: string }> =>
          'key' in item && item.key === 'edit'
      ) as Extract<DropdownMenuItem, { key: string }>;
      expect((edit as { disabled?: boolean }).disabled).toBe(true);
      // Open the row detail: the drawer has no write controls.
      await openPoolDetail(renderer!, poolId);
      expect(nodeByTestId(renderer!, 'pool-detail-edit-btn').props.disabled).toBe(true);
      expect(nodeByTestId(renderer!, 'pool-detail-toggle-state-btn').props.disabled).toBe(true);
      expect(nodeByTestId(renderer!, 'pool-detail-delete-btn').props.disabled).toBe(true);
      await act(async () => {
        nodeByTestId(renderer!, 'pool-detail-tab-members').props.onClick();
      });
      expect(findAllByTestId(renderer!, 'pool-add-member-btn')).toHaveLength(0);
      expect(findAllByTestId(renderer!, `pool-remove-member-${keyId}`)).toHaveLength(0);
    });

    it('ignores a late getPool response after switching pools', async () => {
      const poolBId = 'q'.repeat(32);
      const poolB: PoolView = {
        ...basePool,
        id: poolBId,
        name: 'Second pool',
        memberCount: 2,
        memberIds: [keyId, secondKeyId],
      };
      let resolveA: ((pool: PoolView) => void) | null = null;
      const getPool = vi.fn((id: string) => {
        if (id === poolId) {
          const pending = deferred<PoolView>();
          resolveA = pending.resolve;
          return pending.promise;
        }
        return Promise.resolve(poolB);
      });
      const api = makeGovernanceApi({
        listPools: vi.fn(async () => [basePool, poolB]),
        getPool,
      });
      const { client } = makeClient();
      await mountPools(api, client);

      // Open Pool A: its detail request stays pending.
      await act(async () => {
        renderer!.root
          .findAllByType('button')
          .find((node) => node.props['data-testid'] === `pool-open-${poolId}`)!
          .props.onClick({ stopPropagation: vi.fn() });
      });
      await act(async () => {
        nodeByTestId(renderer!, 'mock-drawer-close').props.onClick();
      });
      await flush();

      // Open Pool B, then let Pool A's stale response arrive.
      const viewButtons = renderer!.root
        .findAllByType('button')
        .filter((node) => String(node.props['data-testid'] ?? '').startsWith('pool-open-'));
      expect(viewButtons).toHaveLength(2);
      await act(async () => {
        viewButtons[1].props.onClick({ stopPropagation: vi.fn() });
      });
      await flush();
      expect(getPool).toHaveBeenCalledWith(poolBId);
      expect(JSON.stringify(renderer!.toJSON())).toContain(`pool-member-${secondKeyId}`);

      const before = JSON.stringify(renderer!.toJSON());
      expect(before).toContain(`pool-member-${secondKeyId}`);
      expect(before).toContain('Second pool');

      await act(async () => {
        resolveA?.(basePool);
      });
      await flush();
      const after = JSON.stringify(renderer!.toJSON());
      expect(after).toBe(before);
      // Pool B remains in the drawer; Pool A's name only exists in the list table.
      const drawer = renderer!.root.findByProps({ 'data-testid': 'mock-drawer' });
      expect(textOf(drawer)).toContain('Second pool');
      expect(textOf(drawer)).not.toContain('Team pool');
    });

    it('addMember awaits the authoritative getPool reload and only confirms after it succeeds', async () => {
      const addPoolMember = vi.fn(async (id: string, key: string) => ({
        poolId: id,
        apiKeyId: key,
        created: true,
        createdAtMs: 1000,
      }));
      const getPool = vi.fn(async () =>
        getPool.mock.calls.length === 1
          ? basePool
          : {
              ...basePool,
              revision: 3,
              memberCount: 2,
              memberIds: [keyId, secondKeyId],
            }
      );
      const api = makeGovernanceApi({ addPoolMember, getPool });
      const { client } = makeClient();
      await mountPools(api, client);
      await openPoolDetail(renderer!, poolId);
      expect(getPool).toHaveBeenCalledTimes(1);
      await act(async () => {
        nodeByTestId(renderer!, 'pool-detail-tab-members').props.onClick();
      });
      await act(async () => {
        nodeByTestId(renderer!, 'pool-add-member-select')
          .findByType(Select)
          .props.onChange(secondKeyId);
      });
      await act(async () => {
        renderer!.root.findByProps({ 'data-testid': 'pool-add-member-btn' }).props.onClick();
      });
      await flush();
      expect(addPoolMember).toHaveBeenCalledWith(poolId, secondKeyId);
      expect(getPool).toHaveBeenCalledTimes(2);
      expect(
        renderer!.root.findAllByProps({ 'data-testid': `pool-member-${secondKeyId}` }).length
      ).toBeGreaterThan(0);
      expect(
        useNotificationStore
          .getState()
          .notifications.some((notification) => notification.message === g('en', 'poolAddMemberSuccess'))
      ).toBe(true);
    });

    it('shows an error and Retry instead of optimistic state when the post-mutation getPool fails', async () => {
      const removePoolMember = vi.fn(async () => undefined);
      const getPool = vi.fn(async () => {
        if (getPool.mock.calls.length === 1) return basePool;
        throw new PublicApiError('http', 500, undefined, 'governance_unavailable');
      });
      const api = makeGovernanceApi({ removePoolMember, getPool });
      const { client } = makeClient();
      await mountPools(api, client);
      await openPoolDetail(renderer!, poolId);
      await act(async () => {
        nodeByTestId(renderer!, 'pool-detail-tab-members').props.onClick();
      });
      await act(async () => {
        buttonByTestId(renderer!, `pool-remove-member-${keyId}`).props.onClick();
      });
      await act(async () => {
        nodeByTestId(renderer!, 'pool-remove-member-confirm').props.onClick();
      });
      await flush();
      expect(removePoolMember).toHaveBeenCalledWith(poolId, keyId);
      const text = JSON.stringify(renderer!.toJSON());
      expect(text).not.toContain(g('en', 'poolRemoveMemberSuccess'));
      const drawer = renderer!.root.findByProps({ 'data-testid': 'pool-detail-drawer' });
      expect(textOf(drawer)).toContain(g('en', 'errorGeneric'));
      expect(buttonByText(renderer!, g('en', 'retry'))).toBeTruthy();
    });

    it('shows loading rather than list summary members while getPool is pending', async () => {
      let resolveDetail: ((pool: PoolView) => void) | null = null;
      const getPool = vi.fn(() => {
        const pending = deferred<PoolView>();
        resolveDetail = pending.resolve;
        return pending.promise;
      });
      const api = makeGovernanceApi({ getPool });
      const { client } = makeClient();
      await mountPools(api, client);
      await act(async () => {
        const openButton = renderer!.root
          .findAllByType('button')
          .find((candidate) => candidate.props['data-testid'] === `pool-open-${poolId}`)!;
        openButton.props.onClick({ stopPropagation: vi.fn() });
      });
      const drawer = renderer!.root.findByProps({ 'data-testid': 'pool-detail-drawer' });
      const pendingText = textOf(drawer);
      expect(pendingText).toContain(g('en', 'loading'));
      expect(pendingText).not.toContain(g('en', 'poolNoMembers'));
      await act(async () => {
        resolveDetail?.(basePool);
      });
      await flush();
      expect(JSON.stringify(renderer!.toJSON())).toContain(`pool-member-${keyId}`);
    });

    it('rejects unsafe or out-of-bounds numbers in the pool rule editor client-side', async () => {
      const createPool = vi.fn();
      const api = makeGovernanceApi({ createPool });
      const { client } = makeClient();
      await mountPools(api, client);
      await act(async () => {
        buttonByTestId(renderer!, 'pool-create-btn').props.onClick();
      });
      await changeInput(renderer!, 'pool-name-input', 'Bounds pool');

      await changeInput(renderer!, 'pool-rule-limit-0', '9007199254740993');
      await act(async () => {
        renderer!.root.findByType('form').props.onSubmit({ preventDefault: vi.fn() });
      });
      await flush();
      expect(createPool).not.toHaveBeenCalled();
      expect(nodeByTestId(renderer!, 'pool-editor-error')).toBeTruthy();

      await changeInput(renderer!, 'pool-rule-limit-0', '1e20');
      await act(async () => {
        renderer!.root.findByType('form').props.onSubmit({ preventDefault: vi.fn() });
      });
      await flush();
      expect(createPool).not.toHaveBeenCalled();
    });

    it('an addMember resolving after switching to another pool neither cancels it nor leaks state', async () => {
      const poolBId = 'q'.repeat(32);
      const poolB: PoolView = {
        ...basePool,
        id: poolBId,
        name: 'Second pool',
        revision: 4,
        memberCount: 2,
        memberIds: [keyId, secondKeyId],
      };
      const addDeferred = deferred<{
        poolId: string;
        apiKeyId: string;
        created: boolean;
        createdAtMs: number;
      }>();
      const addPoolMember = vi.fn(() => addDeferred.promise);
      let resolvePoolB: ((pool: PoolView) => void) | null = null;
      const getPool = vi.fn((id: string) => {
        if (id === poolId) return Promise.resolve(basePool);
        const pending = deferred<PoolView>();
        resolvePoolB = pending.resolve;
        return pending.promise;
      });
      const api = makeGovernanceApi({
        listPools: vi.fn(async () => [basePool, poolB]),
        getPool,
        addPoolMember,
      });
      const { client } = makeClient();
      await mountPools(api, client);

      // Open pool A, select a key to add and start the mutation.
      await act(async () => {
        renderer!.root
          .findAllByType('button')
          .find((node) => node.props['data-testid'] === `pool-open-${poolId}`)!
          .props.onClick({ stopPropagation: vi.fn() });
      });
      await flush();
      await act(async () => {
        nodeByTestId(renderer!, 'pool-detail-tab-members').props.onClick();
      });
      await act(async () => {
        nodeByTestId(renderer!, 'pool-add-member-select')
          .findByType(Select)
          .props.onChange(secondKeyId);
      });
      await act(async () => {
        renderer!.root.findByProps({ 'data-testid': 'pool-add-member-btn' }).props.onClick();
      });
      expect(addPoolMember).toHaveBeenCalledWith(poolId, secondKeyId);

      // Switch to pool B while pool A's addMember is still pending.
      await act(async () => {
        renderer!.root
          .findAllByType('button')
          .find((node) => node.props['data-testid'] === 'mock-drawer-close')!
          .props.onClick();
      });
      await flush();
      await act(async () => {
        renderer!.root
          .findAllByType('button')
          .find((node) => node.props['data-testid'] === `pool-open-${poolBId}`)!
          .props.onClick({ stopPropagation: vi.fn() });
      });
      // Pool B's getPool is still in flight: loading, no pool A member controls.
      expect(getPool).toHaveBeenCalledWith(poolBId);
      const drawerDuringB = textOf(
        renderer!.root.findByProps({ 'data-testid': 'pool-detail-drawer' })
      );
      expect(drawerDuringB).toContain(g('en', 'loading'));
      expect(drawerDuringB).not.toContain(`pool-member-${keyId}`);

      // Pool A's addMember resolves while pool B is still pending.
      await act(async () => {
        addDeferred.resolve({ poolId, apiKeyId: secondKeyId, created: true, createdAtMs: 1000 });
      });
      await flush();
      // Pool B's request was not cancelled: it is still the one selected and pending.
      expect(getPool).toHaveBeenCalledTimes(2);
      expect(getPool.mock.calls.filter(([id]) => id === poolId)).toHaveLength(1);

      await act(async () => {
        resolvePoolB?.(poolB);
      });
      await flush();
      const drawerAfterB = renderer!.root.findByProps({ 'data-testid': 'mock-drawer' });
      const text = textOf(drawerAfterB);
      expect(text).toContain('Second pool');
      expect(text).not.toContain(g('en', 'poolAddMemberSuccess'));
      expect(text).not.toContain(g('en', 'errorGeneric'));
      expect(
        renderer!.root.findAllByProps({ 'data-testid': `pool-member-${secondKeyId}` }).length
      ).toBeGreaterThan(0);
      // Pool A's error/success notices did not leak into the drawer.
      expect(JSON.stringify(renderer!.toJSON())).not.toContain(g('en', 'poolAddMemberSuccess'));
    });

    it('an addMember rejection after switching to another pool does not leak its error into it', async () => {
      const poolBId = 'q'.repeat(32);
      const poolB: PoolView = {
        ...basePool,
        id: poolBId,
        name: 'Second pool',
        memberCount: 0,
        memberIds: [],
      };
      const addDeferred = rejectableDeferred<never>();
      const addPoolMember = vi.fn(() => addDeferred.promise);
      const getPool = vi.fn(async (id: string) => (id === poolId ? basePool : poolB));
      const api = makeGovernanceApi({
        listPools: vi.fn(async () => [basePool, poolB]),
        getPool,
        addPoolMember,
      });
      const { client } = makeClient();
      await mountPools(api, client);

      await act(async () => {
        renderer!.root
          .findAllByType('button')
          .find((node) => node.props['data-testid'] === `pool-open-${poolId}`)!
          .props.onClick({ stopPropagation: vi.fn() });
      });
      await flush();
      await act(async () => {
        nodeByTestId(renderer!, 'pool-detail-tab-members').props.onClick();
      });
      await act(async () => {
        nodeByTestId(renderer!, 'pool-add-member-select')
          .findByType(Select)
          .props.onChange(secondKeyId);
      });
      await act(async () => {
        renderer!.root.findByProps({ 'data-testid': 'pool-add-member-btn' }).props.onClick();
      });

      await act(async () => {
        renderer!.root
          .findAllByType('button')
          .find((node) => node.props['data-testid'] === 'mock-drawer-close')!
          .props.onClick();
      });
      await flush();
      await act(async () => {
        renderer!.root
          .findAllByType('button')
          .find((node) => node.props['data-testid'] === `pool-open-${poolBId}`)!
          .props.onClick({ stopPropagation: vi.fn() });
      });
      await flush();
      expect(textOf(renderer!.root.findByProps({ 'data-testid': 'mock-drawer' }))).toContain(
        'Second pool'
      );

      await act(async () => {
        addDeferred.reject(
          new PublicApiError('http', 409, undefined, 'governance_pool_limit_exceeded')
        );
      });
      await flush();
      const drawer = renderer!.root.findByProps({ 'data-testid': 'mock-drawer' });
      expect(textOf(drawer)).not.toContain(g('en', 'errorPoolLimitExceeded'));
      expect(textOf(drawer)).toContain('Second pool');
      // Pool B was not reloaded/cancelled by pool A's late rejection.
      expect(getPool).toHaveBeenCalledTimes(2);
    });

    it('closing the drawer resets detail state so the next pool never flashes the previous one', async () => {
      const poolBId = 'q'.repeat(32);
      const poolB: PoolView = {
        ...basePool,
        id: poolBId,
        name: 'Second pool',
        memberCount: 0,
        memberIds: [],
      };
      let resolvePoolB: ((pool: PoolView) => void) | null = null;
      const getPool = vi.fn((id: string) => {
        if (id === poolId) return Promise.resolve(basePool);
        const pending = deferred<PoolView>();
        resolvePoolB = pending.resolve;
        return pending.promise;
      });
      const api = makeGovernanceApi({
        listPools: vi.fn(async () => [basePool, poolB]),
        getPool,
      });
      const { client } = makeClient();
      await mountPools(api, client);

      // Open pool A and confirm its members render.
      await act(async () => {
        renderer!.root
          .findAllByType('button')
          .find((node) => node.props['data-testid'] === `pool-open-${poolId}`)!
          .props.onClick({ stopPropagation: vi.fn() });
      });
      await flush();
      await act(async () => {
        nodeByTestId(renderer!, 'pool-detail-tab-members').props.onClick();
      });
      expect(
        renderer!.root.findAllByProps({ 'data-testid': `pool-member-${keyId}` }).length
      ).toBeGreaterThan(0);

      // Close the drawer, then open pool B with a pending getPool; pool A's
      // members must never flash in pool B's loading state.
      await act(async () => {
        renderer!.root
          .findAllByType('button')
          .find((node) => node.props['data-testid'] === 'mock-drawer-close')!
          .props.onClick();
      });
      await flush();
      expect(renderer!.root.findAllByProps({ 'data-testid': 'pool-detail-drawer' })).toHaveLength(
        0
      );
      await act(async () => {
        renderer!.root
          .findAllByType('button')
          .find((node) => node.props['data-testid'] === `pool-open-${poolBId}`)!
          .props.onClick({ stopPropagation: vi.fn() });
      });
      const drawerDuringB = textOf(
        renderer!.root.findByProps({ 'data-testid': 'pool-detail-drawer' })
      );
      expect(drawerDuringB).toContain(g('en', 'loading'));
      expect(drawerDuringB).not.toContain(`pool-member-${keyId}`);
      await act(async () => {
        resolvePoolB?.(poolB);
      });
      await flush();
      expect(textOf(renderer!.root.findByProps({ 'data-testid': 'mock-drawer' }))).toContain(
        'Second pool'
      );
    });

    it('retrying after a failed post-mutation reload shows loading and keeps stale member actions disabled', async () => {
      const removePoolMember = vi.fn(async () => undefined);
      let retryResolve: ((pool: PoolView) => void) | null = null;
      const getPool = vi.fn((_id: string) => {
        if (getPool.mock.calls.length === 1) return Promise.resolve(basePool);
        if (getPool.mock.calls.length === 2) {
          return Promise.reject(
            new PublicApiError('http', 500, undefined, 'governance_unavailable')
          );
        }
        const pending = deferred<PoolView>();
        retryResolve = pending.resolve;
        return pending.promise;
      });
      const api = makeGovernanceApi({ removePoolMember, getPool });
      const { client } = makeClient();
      await mountPools(api, client);

      await openPoolDetail(renderer!, poolId);
      await act(async () => {
        nodeByTestId(renderer!, 'pool-detail-tab-members').props.onClick();
      });
      await act(async () => {
        buttonByTestId(renderer!, `pool-remove-member-${keyId}`).props.onClick();
      });
      await act(async () => {
        nodeByTestId(renderer!, 'pool-remove-member-confirm').props.onClick();
      });
      await flush();
      // Post-mutation reload failed: error + Retry shown.
      expect(buttonByText(renderer!, g('en', 'retry'))).toBeTruthy();
      expect(
        renderer!.root.findAllByProps({ 'data-testid': `pool-remove-member-${keyId}` })
      ).toHaveLength(0);

      // Click Retry: the drawer must show loading, not stale pre-mutation members.
      await act(async () => {
        buttonByText(renderer!, g('en', 'retry')).props.onClick();
      });
      const drawer = textOf(renderer!.root.findByProps({ 'data-testid': 'pool-detail-drawer' }));
      expect(drawer).toContain(g('en', 'loading'));
      expect(
        renderer!.root.findAllByProps({ 'data-testid': `pool-remove-member-${keyId}` })
      ).toHaveLength(0);
      expect(renderer!.root.findAllByProps({ 'data-testid': 'pool-add-member-btn' })).toHaveLength(
        0
      );

      await act(async () => {
        retryResolve?.({
          ...basePool,
          revision: 3,
          memberCount: 0,
          memberIds: [],
        });
      });
      await flush();
      const resolved = textOf(renderer!.root.findByProps({ 'data-testid': 'pool-detail-drawer' }));
      expect(resolved).not.toContain(g('en', 'loading'));
      expect(resolved).toContain(g('en', 'poolNoMembers'));
    });

    it('shows a warning notice with Retry when the key inventory load fails and retries listApiKeys', async () => {
      const api = makeGovernanceApi();
      const get = vi.fn();
      const client = { credential, get, post: vi.fn(), put: vi.fn(), delete: vi.fn() } as unknown as PublicApiClient;
      let failKeys = true;
      get.mockImplementation(async (resource: string) => {
        if (resource === 'api-keys') {
          if (failKeys) throw new PublicApiError('network');
          return { keys: [keyOne, keyTwo, supersededKey] };
        }
        throw new Error(`unexpected GET ${resource}`);
      });
      await mountPools(api, client);
      await openPoolDetail(renderer!, poolId);
      await act(async () => {
        nodeByTestId(renderer!, 'pool-detail-tab-members').props.onClick();
      });
      await flush();
      failKeys = false;
      const notice = nodeByTestId(renderer!, 'pool-keys-load-error');
      expect(notice).toBeTruthy();
      expect(textOf(notice)).toContain(g('en', 'uxPoolKeysLoadError'));
      const retry = buttonByTestId(renderer!, 'pool-keys-retry-btn');
      expect(retry.props.disabled).toBeFalsy();
      const listApiKeysCallsBefore = get.mock.calls.filter(([res]) => res === 'api-keys').length;
      await act(async () => {
        retry.props.onClick();
      });
      await flush();
      expect(get.mock.calls.filter(([res]) => res === 'api-keys').length).toBe(
        listApiKeysCallsBefore + 1
      );
      expect(findAllByTestId(renderer!, 'pool-keys-load-error')).toHaveLength(0);
      // The retried inventory makes the other non-member key selectable again.
      const addSelect = nodeByTestId(renderer!, 'pool-add-member-select').findByType(Select);
      expect((addSelect.props.options as Array<{ value: string }>).map((o) => o.value)).toContain(
        secondKeyId
      );
    });

    it('opens a deep-linked initialPoolId from getPool even when an earlier attempt was aborted', async () => {
      const deepLinkId = 'x'.repeat(32);
      const deepLinkedPool: PoolView = {
        ...basePool,
        id: deepLinkId,
        name: 'Deep linked pool',
        memberCount: 0,
        memberIds: [],
      };
      const getPool = vi.fn(async () => deepLinkedPool);
      const api = makeGovernanceApi({ getPool });
      const { client } = makeClient();
      const onInitialPoolConsumed = vi.fn();
      const props: Partial<React.ComponentProps<typeof SharedQuotaPoolsPanel>> = {
        initialPoolId: deepLinkId,
        onInitialPoolConsumed,
      };
      await mountPools(api, client, props);
      await flush();
      // Re-rendering with fresh callback identity drives the effect to rerun;
      // an aborted first attempt must not mark the deep link as consumed.
      await act(async () => {
        renderer!.update(
          <SharedQuotaPoolsPanel
            api={api}
            client={client}
            lang="en"
            readOnly={false}
            onNavigateToKey={vi.fn()}
            onDataChanged={vi.fn()}
            initialPoolId={deepLinkId}
            onInitialPoolConsumed={() => onInitialPoolConsumed()}
          />
        );
      });
      await flush();
      expect(getPool).toHaveBeenCalledWith(deepLinkId);
      expect(renderer!.root.findAllByProps({ 'data-testid': `pool-detail-id` })[0]).toBeTruthy();
      // The drawer is open on the deep-linked pool (its ID is rendered in the drawer).
      expect(JSON.stringify(renderer!.toJSON())).toContain(deepLinkId);
    });
  });

  describe('GlobalGovernancePanel', () => {
    async function mountGlobal(
      api: GovernanceApi,
      status: GovernanceStatusView = enabledStatus,
      props: Partial<React.ComponentProps<typeof GlobalGovernancePanel>> = {}
    ) {
      await act(async () => {
        renderer = create(
          <GlobalGovernancePanel
            api={api}
            lang="en"
            readOnly={false}
            status={status}
            {...props}
          />
        );
      });
      await flush();
    }

    /** Submit the global form. */
    async function submitGlobalForm() {
      await act(async () => {
        renderer!.root.findByType('form').props.onSubmit({ preventDefault: vi.fn() });
      });
      await flush();
    }

    it('renders the KPI summary grid, grouped cards and a permanent clean action footer', async () => {
      const api = makeGovernanceApi();
      await mountGlobal(api);
      expect(api.getGlobalConfig).toHaveBeenCalledTimes(1);

      const grid = renderer!.root.findByType(MetricSummaryGrid);
      expect(grid.props.cards).toHaveLength(3);
      const cards = grid.props.cards as Array<Record<string, unknown>>;
      expect(cards[0]).toMatchObject({
        label: g('en', 'uxGlobalKpiMode'),
        value: g('en', 'uxGlobalKpiModeActive'),
      });
      expect(cards[1]).toMatchObject({
        label: g('en', 'uxGlobalKpiWatermark'),
        value: g('en', 'watermarkCurrent'),
      });
      expect(cards[2]).toMatchObject({
        label: g('en', 'uxGlobalKpiRevision'),
        value: 'v5',
      });
      expect(nodeByTestId(renderer!, 'global-kpi-mode')).toBeTruthy();
      expect(nodeByTestId(renderer!, 'global-kpi-watermark')).toBeTruthy();
      expect(nodeByTestId(renderer!, 'global-kpi-revision')).toBeTruthy();

      // Grouped Card sections: traffic, access, anomaly, and maintenance below.
      const cardTitles = renderer!.root
        .findAllByType(Card)
        .map((card) => card.props.title as string);
      expect(cardTitles).toContain(g('en', 'uxGlobalSectionTrafficTitle'));
      expect(cardTitles).toContain(g('en', 'uxGlobalSectionAccessTitle'));
      expect(cardTitles).toContain(g('en', 'uxGlobalSectionAnomalyTitle'));

      // Permanent action footer with clean status and disabled buttons.
      const footer = renderer!.root.findByType(SectionActionFooter);
      expect(footer.props.testId).toBe('global-action-footer');
      expect(textOf(nodeByTestId(renderer!, 'global-dirty-status'))).toBe(
        g('en', 'uxGlobalCleanStatus')
      );
      expect(nodeByTestId(renderer!, 'global-save-btn').props.disabled).toBe(true);
      expect(nodeByTestId(renderer!, 'global-discard-btn').props.disabled).toBe(true);
    });

    it('tracks dirty state through onDirtyChange across edit, discard and save', async () => {
      const onDirtyChange = vi.fn();
      const updateGlobalConfig = vi.fn(async (req: Parameters<GovernanceApi['updateGlobalConfig']>[0]) => ({
        revision: 6,
        updatedAtMs: 3000,
        globalAccess: req.globalAccess,
        globalTraffic: req.globalTraffic,
      }));
      const api = makeGovernanceApi({ updateGlobalConfig });
      await mountGlobal(api, enabledStatus, { onDirtyChange });
      expect(onDirtyChange).toHaveBeenLastCalledWith(false);
      expect(nodeByTestId(renderer!, 'global-save-btn').props.disabled).toBe(true);
      expect(nodeByTestId(renderer!, 'global-discard-btn').props.disabled).toBe(true);

      // Edit → dirty.
      await changeInput(renderer!, 'global-traffic-globalRpm', '600');
      expect(onDirtyChange).toHaveBeenLastCalledWith(true);
      expect(nodeByTestId(renderer!, 'global-dirty-status')).toBeTruthy();
      expect(textOf(nodeByTestId(renderer!, 'global-dirty-status'))).toBe(
        g('en', 'uxGlobalDirtySingle')
      );
      expect(nodeByTestId(renderer!, 'global-save-btn').props.disabled).toBe(false);
      expect(nodeByTestId(renderer!, 'global-discard-btn').props.disabled).toBe(false);

      // Discard → clean.
      await act(async () => {
        nodeByTestId(renderer!, 'global-discard-btn').props.onClick();
      });
      expect(onDirtyChange).toHaveBeenLastCalledWith(false);
      expect(nodeByTestId(renderer!, 'global-save-btn').props.disabled).toBe(true);
      expect(nodeByTestId(renderer!, 'global-discard-btn').props.disabled).toBe(true);

      // Edit again → dirty, then Save (form submit) → clean.
      await changeInput(renderer!, 'global-traffic-globalRpm', '600');
      expect(onDirtyChange).toHaveBeenLastCalledWith(true);
      await submitGlobalForm();
      expect(updateGlobalConfig).toHaveBeenCalledTimes(1);
      expect(onDirtyChange).toHaveBeenLastCalledWith(false);
      expect(nodeByTestId(renderer!, 'global-save-btn').props.disabled).toBe(true);
    });

    it('preserves unsaved edits and avoids reloading when only the lang prop changes', async () => {
      const api = makeGovernanceApi();
      await mountGlobal(api);
      expect(api.getGlobalConfig).toHaveBeenCalledTimes(1);

      await changeInput(renderer!, 'global-traffic-globalRpm', '600');
      expect(nodeByTestId(renderer!, 'global-traffic-globalRpm').props.value).toBe('600');
      expect(nodeByTestId(renderer!, 'global-save-btn').props.disabled).toBe(false);

      await act(async () => {
        renderer!.update(
          <GlobalGovernancePanel
            api={api}
            lang="zh-CN"
            readOnly={false}
            status={enabledStatus}
          />
        );
      });
      await flush();

      expect(api.getGlobalConfig).toHaveBeenCalledTimes(1);
      expect(nodeByTestId(renderer!, 'global-traffic-globalRpm').props.value).toBe('600');
      expect(nodeByTestId(renderer!, 'global-save-btn').props.disabled).toBe(false);
      expect(textOf(nodeByTestId(renderer!, 'global-dirty-status'))).toBe(
        g('zh-CN', 'uxGlobalDirtySingle')
      );
    });

    it('loads the global config and displays revision, updated time, epoch and watermark', async () => {
      const api = makeGovernanceApi();
      await mountGlobal(api);
      expect(api.getGlobalConfig).toHaveBeenCalledTimes(1);
      expect(textOf(nodeByTestId(renderer!, 'global-kpi-revision'))).toContain('v5');
      expect(textOf(nodeByTestId(renderer!, 'global-kpi-watermark'))).toContain(
        g('en', 'watermarkCurrent')
      );
      expect(textOf(nodeByTestId(renderer!, 'global-kpi-mode'))).toContain(
        g('en', 'uxGlobalKpiModeActive')
      );
      // The revision card seed carries the restore epoch in its meta for the compact grid.
      const grid = renderer!.root.findByType(MetricSummaryGrid);
      const cards = grid.props.cards as Array<Record<string, unknown>>;
      expect(String(cards[2].meta)).toContain('Restore epoch 2');
      // Maintenance section is collapsed by default and shows the current epoch.
      await act(async () => {
        nodeByTestId(renderer!, 'global-maintenance-toggle-trigger').props.onClick();
      });
      expect(textOf(nodeByTestId(renderer!, 'global-maintenance-toggle'))).toContain(
        'Restore epoch 2'
      );
    });

    it('validates burst requires a positive base rate and saves with CAS expectedRevision', async () => {
      const updateGlobalConfig = vi.fn(async (req: Parameters<GovernanceApi['updateGlobalConfig']>[0]) => ({
        revision: 6,
        updatedAtMs: 3000,
        globalAccess: req.globalAccess,
        globalTraffic: req.globalTraffic,
      }));
      const api = makeGovernanceApi({ updateGlobalConfig });
      await mountGlobal(api);

      // Burst requires positive base rate.
      await changeInput(renderer!, 'global-traffic-globalRpm', '0');
      await changeInput(renderer!, 'global-traffic-globalBurst', '20');
      await submitGlobalForm();
      expect(updateGlobalConfig).not.toHaveBeenCalled();
      expect(JSON.stringify(renderer!.toJSON())).toContain(g('en', 'trafficBurstRequiresRpm'));

      // Correct base rate and save.
      await changeInput(renderer!, 'global-traffic-globalRpm', '300');
      await submitGlobalForm();
      expect(updateGlobalConfig).toHaveBeenCalledWith({
        expectedRevision: 5,
        globalAccess: { ipAccess: { mode: 'allowlist', cidrs: ['10.0.0.0/8'] } },
        globalTraffic: { globalRpm: 300, globalBurst: 20 },
      });
      expect(textOf(nodeByTestId(renderer!, 'global-kpi-revision'))).toContain('v6');
      expect(useNotificationStore.getState().notifications.some((notification) => notification.message === g('en', 'globalSaved'))).toBe(
        true
      );
    });

    it('reloads the config and opens a conflict notice after a 409 governance_revision_conflict', async () => {
      const getGlobalConfig = vi.fn(async (): Promise<GlobalConfigView> => ({
        revision: 5,
        updatedAtMs: 2000,
        globalAccess: { ipAccess: { mode: 'allowlist', cidrs: ['10.0.0.0/8'] } },
        globalTraffic: { globalRpm: 300 },
      }));
      const updateGlobalConfig = vi.fn(async () => {
        throw new PublicApiError('http', 409, undefined, 'governance_revision_conflict');
      });
      const api = makeGovernanceApi({ getGlobalConfig, updateGlobalConfig });
      await mountGlobal(api);
      await changeInput(renderer!, 'global-traffic-globalRpm', '600');
      await submitGlobalForm();

      const conflict = nodeByTestId(renderer!, 'global-conflict-notice');
      expect(textOf(conflict)).toContain(g('en', 'errorRevisionConflict'));
      expect(nodeByTestId(renderer!, 'global-save-btn').props.disabled).toBe(true);
      // The notice offers a reload action; clicking it reloads and clears it.
      const before = getGlobalConfig.mock.calls.length;
      await act(async () => {
        nodeByTestId(renderer!, 'global-conflict-reload').props.onClick();
      });
      await flush();
      expect(getGlobalConfig.mock.calls.length).toBe(before + 1);
      expect(findAllByTestId(renderer!, 'global-conflict-notice')).toHaveLength(0);
    });

    it('round-trips human body-size and queue units and validates their pairing/range', async () => {
      const updateGlobalConfig = vi.fn(
        async (req: Parameters<GovernanceApi['updateGlobalConfig']>[0]) => ({
          revision: 6,
          updatedAtMs: 3000,
          globalAccess: req.globalAccess,
          globalTraffic: req.globalTraffic,
        })
      );
      const api = makeGovernanceApi({
        getGlobalConfig: vi.fn(async (): Promise<GlobalConfigView> => ({
          revision: 5,
          updatedAtMs: 2000,
          globalAccess: { ipAccess: { mode: 'allowlist', cidrs: ['10.0.0.0/8'] } },
          globalTraffic: {
            globalRpm: 300,
            maxConcurrentRequests: 100,
            maxRequestBodyBytes: 5 * 1024 * 1024,
            queueMaxDepth: 64,
            queueTimeoutMs: 4000,
          },
        })),
        updateGlobalConfig,
      });
      await mountGlobal(api);

      // The MB value and 4 s timeout round-trip into human inputs.
      expect(inputByTestId(renderer!, 'global-traffic-bodyAmount').props.value).toBe('5');
      const unitSelect = nodeByTestId(renderer!, 'global-traffic-bodyAmount').parent
        ? null
        : null;
      void unitSelect;
      // Body size unit picker is rendered right after the amount input.
      const bodyCard = nodeByTestId(renderer!, 'global-traffic-bodyAmount');
      void bodyCard;
      expect(inputByTestId(renderer!, 'global-traffic-queueTimeoutSec').props.value).toBe('4');

      // Body limit over 512 MB is refused: 513 MB (and 524,289 KB) are invalid.
      await changeInput(renderer!, 'global-traffic-bodyAmount', '513');
      await submitGlobalForm();
      expect(updateGlobalConfig).not.toHaveBeenCalled();
      expect(JSON.stringify(renderer!.toJSON())).toContain(g('en', 'uxBodyLimitError'));

      // Queue timeout without queue depth is a paired-validation error.
      await changeInput(renderer!, 'global-traffic-bodyAmount', '512');
      await changeInput(renderer!, 'global-traffic-queueMaxDepth', '');
      await submitGlobalForm();
      expect(updateGlobalConfig).not.toHaveBeenCalled();
      expect(JSON.stringify(renderer!.toJSON())).toContain(g('en', 'trafficQueuePairedError'));

      // Queue depth requires a positive concurrency limit.
      await changeInput(renderer!, 'global-traffic-maxConcurrentRequests', '0');
      await changeInput(renderer!, 'global-traffic-queueMaxDepth', '32');
      await submitGlobalForm();
      expect(updateGlobalConfig).not.toHaveBeenCalled();
      expect(JSON.stringify(renderer!.toJSON())).toContain(
        g('en', 'globalQueueRequiresConcurrencyError')
      );

      // Restore concurrency and queue depth; 512 MB serializes as 536,870,912 bytes.
      await changeInput(renderer!, 'global-traffic-maxConcurrentRequests', '100');
      await submitGlobalForm();
      expect(updateGlobalConfig).toHaveBeenCalledWith({
        expectedRevision: 5,
        globalAccess: { ipAccess: { mode: 'allowlist', cidrs: ['10.0.0.0/8'] } },
        globalTraffic: {
          globalRpm: 300,
          maxConcurrentRequests: 100,
          maxRequestBodyBytes: 536870912,
          queueMaxDepth: 32,
          queueTimeoutMs: 4000,
        },
      });
    });

    it('validates the restore epoch minimum, requires acknowledgement, and bumps the epoch', async () => {
      const bumpRestoreEpoch = vi.fn(async (min?: number) => ({
        restoreEpoch: min ?? 3,
        governanceRevision: 6,
        updatedAtMs: 3000,
        enforcementStatus: 'pending',
      })) as unknown as GovernanceApi['bumpRestoreEpoch'];
      const api = makeGovernanceApi({ bumpRestoreEpoch });
      await mountGlobal(api);

      // Restore epoch lives inside a collapsed maintenance section.
      expect(findAllByTestId(renderer!, 'global-restore-epoch-btn')).toHaveLength(0);
      await act(async () => {
        nodeByTestId(renderer!, 'global-maintenance-toggle-trigger').props.onClick();
      });
      await act(async () => {
        nodeByTestId(renderer!, 'global-restore-epoch-btn').props.onClick();
      });
      expect(nodeByTestId(renderer!, 'global-restore-epoch-modal')).toBeTruthy();
      expect(renderer!.root.findByType(Modal).props.open).toBe(true);

      // Minimum epoch must be >= max(2, currentEpoch + 1) = 3.
      await changeInput(renderer!, 'global-restore-min-epoch', '2');
      await toggleCheckbox(renderer!, 'global-restore-ack', true);
      await act(async () => {
        nodeByTestId(renderer!, 'global-restore-epoch-confirm').props.onClick();
      });
      await flush();
      expect(bumpRestoreEpoch).not.toHaveBeenCalled();
      expect(JSON.stringify(renderer!.toJSON())).toContain(g('en', 'restoreEpochInvalid'));

      // Valid epoch without acknowledgement is still refused.
      await changeInput(renderer!, 'global-restore-min-epoch', '5');
      await toggleCheckbox(renderer!, 'global-restore-ack', false);
      await act(async () => {
        nodeByTestId(renderer!, 'global-restore-epoch-confirm').props.onClick();
      });
      await flush();
      expect(bumpRestoreEpoch).not.toHaveBeenCalled();
      expect(JSON.stringify(renderer!.toJSON())).toContain(g('en', 'restoreEpochAckRequired'));

      // Acknowledged valid bump.
      await toggleCheckbox(renderer!, 'global-restore-ack', true);
      await act(async () => {
        nodeByTestId(renderer!, 'global-restore-epoch-confirm').props.onClick();
      });
      await flush();
      expect(bumpRestoreEpoch).toHaveBeenCalledWith(5);
      expect(findAllByTestId(renderer!, 'global-restore-epoch-modal')).toHaveLength(0);
      const grid = renderer!.root.findByType(MetricSummaryGrid);
      const cards = grid.props.cards as Array<Record<string, unknown>>;
      expect(String(cards[2].meta)).toContain('Restore epoch 5');
      expect(
        useNotificationStore
          .getState()
          .notifications.some((notification) => notification.message === g('en', 'restoreEpochSuccess'))
      ).toBe(true);
    });

    it('rejects out-of-bounds global traffic fields client-side', async () => {
      const updateGlobalConfig = vi.fn();
      const api = makeGovernanceApi({ updateGlobalConfig });
      await mountGlobal(api);

      await changeInput(renderer!, 'global-traffic-globalRpm', '2147483648');
      await submitGlobalForm();
      expect(updateGlobalConfig).not.toHaveBeenCalled();
      expect(findAllByTestId(renderer!, 'global-form-error')).toHaveLength(1);

      await changeInput(renderer!, 'global-traffic-globalRpm', '300');
      await changeInput(renderer!, 'global-traffic-ipRps', '1e20');
      await submitGlobalForm();
      expect(updateGlobalConfig).not.toHaveBeenCalled();

      await changeInput(renderer!, 'global-traffic-ipRps', '0');
      await changeInput(renderer!, 'global-traffic-bodyAmount', '513');
      await submitGlobalForm();
      expect(updateGlobalConfig).not.toHaveBeenCalled();
    });

    it('rejects an empty minRestoreEpoch — the minimum-safe-integer guard stays fail-closed', async () => {
      const bumpRestoreEpoch = vi.fn(async () => ({
        restoreEpoch: 3,
        governanceRevision: 6,
        updatedAtMs: 3000,
        enforcementStatus: 'pending',
      })) as unknown as GovernanceApi['bumpRestoreEpoch'];
      const api = makeGovernanceApi({ bumpRestoreEpoch });
      await mountGlobal(api);
      await act(async () => {
        nodeByTestId(renderer!, 'global-maintenance-toggle-trigger').props.onClick();
      });
      await act(async () => {
        nodeByTestId(renderer!, 'global-restore-epoch-btn').props.onClick();
      });
      // The modal prefills the minimum allowed epoch; clearing it would drop the
      // explicit minimum, which the client refuses rather than bumping implicitly.
      await changeInput(renderer!, 'global-restore-min-epoch', '');
      await toggleCheckbox(renderer!, 'global-restore-ack', true);
      await act(async () => {
        nodeByTestId(renderer!, 'global-restore-epoch-confirm').props.onClick();
      });
      await flush();
      expect(bumpRestoreEpoch).not.toHaveBeenCalled();
      expect(JSON.stringify(renderer!.toJSON())).toContain(g('en', 'restoreEpochInvalid'));
    });

    it('rejects unsafe or notated minRestoreEpoch inputs with zero bump calls', async () => {
      const bumpRestoreEpoch = vi.fn(async () => ({
        restoreEpoch: 3,
        governanceRevision: 6,
        updatedAtMs: 3000,
        enforcementStatus: 'pending',
      })) as unknown as GovernanceApi['bumpRestoreEpoch'];
      const api = makeGovernanceApi({ bumpRestoreEpoch });
      await mountGlobal(api);
      await act(async () => {
        nodeByTestId(renderer!, 'global-maintenance-toggle-trigger').props.onClick();
      });
      await act(async () => {
        nodeByTestId(renderer!, 'global-restore-epoch-btn').props.onClick();
      });
      await toggleCheckbox(renderer!, 'global-restore-ack', true);
      for (const invalid of ['9007199254740993', '1e20', '1e5', '5.0', '+5', '0x10']) {
        await changeInput(renderer!, 'global-restore-min-epoch', invalid);
        await act(async () => {
          nodeByTestId(renderer!, 'global-restore-epoch-confirm').props.onClick();
        });
        await flush();
        expect(bumpRestoreEpoch).not.toHaveBeenCalled();
        expect(JSON.stringify(renderer!.toJSON())).toContain(g('en', 'restoreEpochInvalid'));
      }
      expect(bumpRestoreEpoch).not.toHaveBeenCalled();
      // A valid safe integer still bumps with the exact value.
      await changeInput(renderer!, 'global-restore-min-epoch', '9007199254740991');
      await act(async () => {
        nodeByTestId(renderer!, 'global-restore-epoch-confirm').props.onClick();
      });
      await flush();
      expect(bumpRestoreEpoch).toHaveBeenCalledWith(9007199254740991);
    });

    it('validates and submits the global queue, schedule and anomaly IP ban while preserving ruleIds', async () => {
      const updateGlobalConfig = vi.fn(
        async (req: Parameters<GovernanceApi['updateGlobalConfig']>[0]) => ({
          revision: 6,
          updatedAtMs: 3000,
          globalAccess: req.globalAccess,
          globalTraffic: req.globalTraffic,
        })
      );
      const api = makeGovernanceApi({
        getGlobalConfig: vi.fn(async (): Promise<GlobalConfigView> => ({
          revision: 5,
          updatedAtMs: 2000,
          globalAccess: {
            ipAccess: { mode: 'allowlist', cidrs: ['10.0.0.0/8'] },
            scheduleAccess: {
              ruleId: 'gs'.repeat(16),
              mode: 'allowlist',
              timezone: 'UTC',
              windows: [{ days: [1, 2, 3, 4, 5], startMinute: 540, endMinute: 1080 }],
            },
            anomalyIpBan: {
              ruleId: 'ga'.repeat(16),
              enabled: true,
              failureThreshold: 12,
              windowSeconds: 60,
              banDurationSeconds: 300,
              maxTrackedIps: 1024,
              exemptCidrs: ['127.0.0.1/32'],
            },
          },
          globalTraffic: { maxConcurrentRequests: 100, queueMaxDepth: 64, queueTimeoutMs: 4000 },
        })),
        updateGlobalConfig,
      });
      await mountGlobal(api);

      // Queue requires concurrency limit.
      await changeInput(renderer!, 'global-traffic-maxConcurrentRequests', '0');
      await submitGlobalForm();
      expect(updateGlobalConfig).not.toHaveBeenCalled();
      expect(JSON.stringify(renderer!.toJSON())).toContain(
        g('en', 'globalQueueRequiresConcurrencyError')
      );

      // Restore concurrency and test rejecting "Local" timezone (via the custom TZ input).
      await changeInput(renderer!, 'global-traffic-maxConcurrentRequests', '120');
      await chooseSelectByLabel(renderer!, g('en', 'scheduleAccessTimezone'), '__custom__');
      await changeInput(renderer!, 'global-access-schedule-tz-custom', 'Local');
      await submitGlobalForm();
      expect(updateGlobalConfig).not.toHaveBeenCalled();
      expect(textOf(nodeByTestId(renderer!, 'global-form-error'))).toContain(
        g('en', 'scheduleAccessTimezoneError')
      );

      // Update to a valid timezone, cross-midnight schedule, and updated anomaly IP ban fields.
      await changeInput(renderer!, 'global-access-schedule-tz-custom', 'Asia/Shanghai');
      await changeInputByLabel(renderer!, g('en', 'scheduleAccessStartTime'), '22:00');
      await changeInputByLabel(renderer!, g('en', 'scheduleAccessEndTime'), '06:00');
      await changeInput(renderer!, 'global-anomaly-failure-threshold', '20');
      await changeInput(renderer!, 'global-anomaly-exempt-cidrs', '127.0.0.1/32\n10.0.0.0/8');
      expect(JSON.stringify(renderer!.toJSON())).toContain(
        g('en', 'scheduleAccessCrossMidnightBadge')
      );

      await submitGlobalForm();
      expect(updateGlobalConfig).toHaveBeenCalledWith({
        expectedRevision: 5,
        globalAccess: {
          ipAccess: { mode: 'allowlist', cidrs: ['10.0.0.0/8'] },
          scheduleAccess: {
            ruleId: 'gs'.repeat(16),
            mode: 'allowlist',
            timezone: 'Asia/Shanghai',
            windows: [{ days: [1, 2, 3, 4, 5], startMinute: 1320, endMinute: 360 }],
          },
          anomalyIpBan: {
            ruleId: 'ga'.repeat(16),
            enabled: true,
            failureThreshold: 20,
            windowSeconds: 60,
            banDurationSeconds: 300,
            maxTrackedIps: 1024,
            exemptCidrs: ['127.0.0.1/32', '10.0.0.0/8'],
          },
        },
        globalTraffic: {
          maxConcurrentRequests: 120,
          queueMaxDepth: 64,
          queueTimeoutMs: 4000,
        },
      });
    });

    it('unchecking an unsaved anomalyIpBan draft re-disables inputs, does not block unrelated saves, and accepts IPv4-mapped IPv6 exempt CIDRs', async () => {
      const updateGlobalConfig = vi.fn().mockImplementation(async (input) => ({
        revision: 2,
        globalAccess: input.globalAccess,
        globalTraffic: input.globalTraffic,
        updatedAtMs: 1_770_000_000_000,
      }));
      const api = makeGovernanceApi({
        getGlobalConfig: vi.fn(async (): Promise<GlobalConfigView> => ({
          revision: 1,
          updatedAtMs: 1_760_000_000_000,
        })),
        updateGlobalConfig,
      });
      await mountGlobal(api);

      // Enable anomalyIpBan on an unsaved draft, enter an invalid threshold, then uncheck it.
      await toggleSwitch(renderer!, 'global-anomaly-toggle', true);
      expect(
        inputByTestId(renderer!, 'global-anomaly-failure-threshold').props.disabled
      ).toBe(false);
      await changeInput(renderer!, 'global-anomaly-failure-threshold', '0');
      await toggleSwitch(renderer!, 'global-anomaly-toggle', false);
      // Unchecking an unsaved draft removes the fields entirely and allows saving an unrelated IP ACL.
      expect(findAllByTestId(renderer!, 'global-anomaly-failure-threshold')).toHaveLength(0);
      // Choose the IP allowlist mode (the IP access editor only renders CIDRs then).
      const ipSection = nodeByTestId(renderer!, 'global-access-ip');
      await act(async () => {
        ipSection.findAllByType(SegmentedTabs)[0].props.onChange('allowlist');
      });
      await act(async () => {
        nodeByTestId(renderer!, 'global-access-cidrs').props.onChange({
          target: { value: '::ffff:192.0.2.0/120' },
        });
      });
      await submitGlobalForm();
      expect(updateGlobalConfig).toHaveBeenCalledTimes(1);
      expect(updateGlobalConfig).toHaveBeenCalledWith({
        expectedRevision: 1,
        globalAccess: {
          ipAccess: { mode: 'allowlist', cidrs: ['::ffff:192.0.2.0/120'] },
        },
      });
    });

    it('Refresh clears a stale 409 conflict error and Clear removes a persisted anomalyIpBan', async () => {
      const savedRuleId = 'b4'.repeat(16);
      const persistedConfig: GlobalConfigView = {
        revision: 3,
        updatedAtMs: 1_760_000_000_000,
        globalAccess: {
          anomalyIpBan: {
            ruleId: savedRuleId,
            enabled: true,
            failureThreshold: 5,
            windowSeconds: 60,
            banDurationSeconds: 180,
          },
        },
      };
      const getGlobalConfig = vi.fn().mockResolvedValue(persistedConfig);
      const updateGlobalConfig = vi
        .fn()
        .mockRejectedValueOnce(
          new PublicApiError('http', 409, undefined, 'governance_revision_conflict')
        )
        .mockImplementationOnce(async (input) => ({
          revision: 4,
          globalAccess: input.globalAccess,
          globalTraffic: input.globalTraffic,
          updatedAtMs: 1_770_000_000_000,
        }));
      const api = makeGovernanceApi({ getGlobalConfig, updateGlobalConfig });
      await mountGlobal(api);

      // First submit hits 409 conflict -> conflict notice appears.
      await changeInput(renderer!, 'global-traffic-globalRpm', '700');
      await submitGlobalForm();
      expect(findAllByTestId(renderer!, 'global-conflict-notice')).toHaveLength(1);

      // Clicking Refresh reloads config and clears stale 409 conflict banner.
      await act(async () => {
        nodeByTestId(renderer!, 'global-refresh').props.onClick();
      });
      await flush();
      expect(findAllByTestId(renderer!, 'global-conflict-notice')).toHaveLength(0);

      // Turning off the persisted rule reveals the "remove saved rule" button.
      expect(findAllByTestId(renderer!, 'global-anomaly-clear')).toHaveLength(0);
      await toggleSwitch(renderer!, 'global-anomaly-toggle', false);
      expect(nodeByTestId(renderer!, 'global-anomaly-clear')).toBeTruthy();
      await act(async () => {
        nodeByTestId(renderer!, 'global-anomaly-clear').props.onClick();
      });
      expect(findAllByTestId(renderer!, 'global-anomaly-clear')).toHaveLength(0);
      expect(findAllByTestId(renderer!, 'global-anomaly-failure-threshold')).toHaveLength(0);
      await submitGlobalForm();
      expect(updateGlobalConfig).toHaveBeenLastCalledWith({
        expectedRevision: 3,
      });
    });

    it('renders the access rules editor with CIDR, endpoint and schedule validation', async () => {
      const updateGlobalConfig = vi.fn();
      const api = makeGovernanceApi({ updateGlobalConfig });
      await mountGlobal(api);
      expect(nodeByTestId(renderer!, 'global-access')).toBeTruthy();
      expect(nodeByTestId(renderer!, 'global-access-ip')).toBeTruthy();
      expect(nodeByTestId(renderer!, 'global-access-endpoint')).toBeTruthy();
      expect(nodeByTestId(renderer!, 'global-access-schedule')).toBeTruthy();

      // Invalid CIDR is surfaced.
      await act(async () => {
        nodeByTestId(renderer!, 'global-access-cidrs').props.onChange({
          target: { value: 'not-a-cidr' },
        });
      });
      await submitGlobalForm();
      expect(updateGlobalConfig).not.toHaveBeenCalled();
      expect(JSON.stringify(renderer!.toJSON())).toContain(g('en', 'invalidCidrDetail', { value: 'not-a-cidr' }));

      // Restore a valid CIDR and enable endpoint access with a bad path.
      await act(async () => {
        nodeByTestId(renderer!, 'global-access-cidrs').props.onChange({
          target: { value: '10.0.0.0/8' },
        });
      });
      const endpoint = nodeByTestId(renderer!, 'global-access-endpoint');
      const endpointTabs = endpoint.findAllByType(SegmentedTabs)[0];
      await act(async () => {
        endpointTabs.props.onChange('allowlist');
      });
      await act(async () => {
        nodeByTestId(renderer!, 'global-access-endpoints').props.onChange({
          target: { value: 'no-leading-slash' },
        });
      });
      await submitGlobalForm();
      expect(updateGlobalConfig).not.toHaveBeenCalled();
    });

    it('disables the global form controls when readOnly', async () => {
      const api = makeGovernanceApi();
      await mountGlobal(api, enabledStatus, { readOnly: true });
      expect(inputByTestId(renderer!, 'global-traffic-globalRpm').props.disabled).toBe(true);
      expect(nodeByTestId(renderer!, 'global-save-btn').props.disabled).toBe(true);
      expect(nodeByTestId(renderer!, 'global-discard-btn').props.disabled).toBe(true);
      await act(async () => {
        nodeByTestId(renderer!, 'global-maintenance-toggle-trigger').props.onClick();
      });
      expect(nodeByTestId(renderer!, 'global-restore-epoch-btn').props.disabled).toBe(true);
      expect(textOf(nodeByTestId(renderer!, 'global-dirty-status'))).toBe(
        g('en', 'uxGlobalReadOnlyStatus')
      );
    });

    it('shows the config revision as the KPI headline with the governance revision and epoch in meta', async () => {
      const api = makeGovernanceApi();
      await mountGlobal(api);
      // The compact KPI grid hides meta in the DOM but keeps it on the card seed.
      const grid = renderer!.root.findByType(MetricSummaryGrid);
      const cards = grid.props.cards as Array<Record<string, unknown>>;
      expect(cards[2]).toMatchObject({
        label: g('en', 'uxGlobalKpiRevision'),
        value: 'v5',
      });
      expect(String(cards[2].meta)).toContain(`${g('en', 'statusRevision')}: v5`);
      expect(String(cards[2].meta)).toContain('Restore epoch 2');
    });

    it('shows the unknown epoch label when restoreEpoch is missing', async () => {
      const api = makeGovernanceApi();
      const statusWithoutEpoch = {
        ...enabledStatus,
        restoreEpoch: undefined,
      } as unknown as GovernanceStatusView;
      await mountGlobal(api, statusWithoutEpoch);
      const grid = renderer!.root.findByType(MetricSummaryGrid);
      const cards = grid.props.cards as Array<Record<string, unknown>>;
      expect(String(cards[2].meta)).toContain(g('en', 'uxGlobalEpochUnknown'));
      await act(async () => {
        nodeByTestId(renderer!, 'global-maintenance-toggle-trigger').props.onClick();
      });
      expect(textOf(nodeByTestId(renderer!, 'global-maintenance-toggle'))).toContain(
        g('en', 'uxGlobalEpochUnknown')
      );
    });

    it('bumps the restore epoch and updates the revision metadata without reloading or wiping draft edits', async () => {
      const bumpRestoreEpoch = vi.fn(async (min?: number) => ({
        restoreEpoch: min ?? 3,
        governanceRevision: 6,
        updatedAtMs: 3000,
        enforcementStatus: 'pending',
      })) as unknown as GovernanceApi['bumpRestoreEpoch'];
      const api = makeGovernanceApi({ bumpRestoreEpoch });
      await mountGlobal(api);
      expect(api.getGlobalConfig).toHaveBeenCalledTimes(1);

      // Make the form dirty before bumping the epoch.
      await changeInput(renderer!, 'global-traffic-globalRpm', '777');
      expect(nodeByTestId(renderer!, 'global-save-btn').props.disabled).toBe(false);

      await act(async () => {
        nodeByTestId(renderer!, 'global-maintenance-toggle-trigger').props.onClick();
      });
      await act(async () => {
        nodeByTestId(renderer!, 'global-restore-epoch-btn').props.onClick();
      });
      await changeInput(renderer!, 'global-restore-min-epoch', '3');
      await toggleCheckbox(renderer!, 'global-restore-ack', true);
      await act(async () => {
        nodeByTestId(renderer!, 'global-restore-epoch-confirm').props.onClick();
      });
      await flush();

      expect(bumpRestoreEpoch).toHaveBeenCalledWith(3);
      // No config reload; the unsaved draft and dirty state survive.
      expect(api.getGlobalConfig).toHaveBeenCalledTimes(1);
      expect(inputByTestId(renderer!, 'global-traffic-globalRpm').props.value).toBe('777');
      expect(nodeByTestId(renderer!, 'global-save-btn').props.disabled).toBe(false);
      // The KPI meta reflects the bumped epoch and governance revision.
      const grid = renderer!.root.findByType(MetricSummaryGrid);
      const cards = grid.props.cards as Array<Record<string, unknown>>;
      const metaText = String(cards[2].meta);
      expect(metaText).toContain('Restore epoch 3');
      expect(metaText).toContain(`${g('en', 'statusRevision')}: v6`);
    });

    it('treats "0" in bodyAmount and queueTimeoutSec as unset on submit', async () => {
      const updateGlobalConfig = vi.fn(
        async (req: Parameters<GovernanceApi['updateGlobalConfig']>[0]) => ({
          revision: 6,
          updatedAtMs: 3000,
          globalAccess: req.globalAccess,
          globalTraffic: req.globalTraffic,
        })
      );
      const api = makeGovernanceApi({
        getGlobalConfig: vi.fn(async (): Promise<GlobalConfigView> => ({
          revision: 5,
          updatedAtMs: 2000,
          globalAccess: { ipAccess: { mode: 'allowlist', cidrs: ['10.0.0.0/8'] } },
          globalTraffic: { globalRpm: 300 },
        })),
        updateGlobalConfig,
      });
      await mountGlobal(api);

      await changeInput(renderer!, 'global-traffic-bodyAmount', '0');
      await changeInput(renderer!, 'global-traffic-queueTimeoutSec', '0');
      await submitGlobalForm();

      expect(updateGlobalConfig).toHaveBeenCalledTimes(1);
      const payload = updateGlobalConfig.mock.calls[0][0];
      expect(payload.globalTraffic).toEqual({ globalRpm: 300 });
      expect('maxRequestBodyBytes' in (payload.globalTraffic ?? {})).toBe(false);
      expect('queueTimeoutMs' in (payload.globalTraffic ?? {})).toBe(false);
    });

    it('clears a stale field error when the body size unit is changed', async () => {
      const updateGlobalConfig = vi.fn();
      const api = makeGovernanceApi({ updateGlobalConfig });
      await mountGlobal(api);

      // A body limit above the maximum produces a field error.
      await changeInput(renderer!, 'global-traffic-bodyAmount', '513');
      await submitGlobalForm();
      expect(updateGlobalConfig).not.toHaveBeenCalled();
      expect(nodeByTestId(renderer!, 'global-traffic-bodyAmount').props.error).toBe(
        g('en', 'uxBodyLimitError')
      );

      // Changing the unit clears the stale error on the field.
      await chooseSelectByLabel(renderer!, g('en', 'uxWindowUnitLabel'), 'KB');
      expect(
        nodeByTestId(renderer!, 'global-traffic-bodyAmount').props.error
      ).toBeFalsy();
    });

    it('clears a stale anomaly window error when the window unit is changed', async () => {
      const updateGlobalConfig = vi.fn();
      const api = makeGovernanceApi({ updateGlobalConfig });
      await mountGlobal(api);

      await toggleSwitch(renderer!, 'global-anomaly-toggle', true);
      await changeInput(renderer!, 'global-anomaly-window-amount', '0');
      await submitGlobalForm();
      expect(updateGlobalConfig).not.toHaveBeenCalled();
      expect(nodeByTestId(renderer!, 'global-anomaly-window-amount').props.error).toBe(
        g('en', 'anomalyIpBanWindowSecondsError')
      );

      // Choose the hour unit: the stale window error is cleared.
      const windowSelect = nodeByTestId(renderer!, 'global-anomaly-section')
        .findAllByType(Select)
        .find((select) => select.props.ariaLabel === g('en', 'uxWindowUnitLabel'))!;
      await act(async () => {
        windowSelect.props.onChange('hour');
      });
      expect(
        nodeByTestId(renderer!, 'global-anomaly-window-amount').props.error
      ).toBeFalsy();
    });

    it('returns the anomaly toggle to clean when an unset config is checked and unchecked', async () => {
      const api = makeGovernanceApi({
        getGlobalConfig: vi.fn(async (): Promise<GlobalConfigView> => ({
          revision: 1,
          updatedAtMs: 1_760_000_000_000,
        })),
      });
      await mountGlobal(api);
      expect(nodeByTestId(renderer!, 'global-save-btn').props.disabled).toBe(true);
      expect(nodeByTestId(renderer!, 'global-discard-btn').props.disabled).toBe(true);

      await toggleSwitch(renderer!, 'global-anomaly-toggle', true);
      expect(nodeByTestId(renderer!, 'global-save-btn').props.disabled).toBe(false);

      await toggleSwitch(renderer!, 'global-anomaly-toggle', false);
      expect(nodeByTestId(renderer!, 'global-save-btn').props.disabled).toBe(true);
      expect(nodeByTestId(renderer!, 'global-discard-btn').props.disabled).toBe(true);
      expect(textOf(nodeByTestId(renderer!, 'global-dirty-status'))).toBe(
        g('en', 'uxGlobalCleanStatus')
      );
    });
  });

  describe('FreshManagedResources /policies route mounting', () => {
    function Navigation() {
      const navigate = useNavigate();
      return (
        <select data-testid="navigate" onChange={(event) => navigate(event.target.value)} />
      );
    }

    async function mountResources(
      transport: ReturnType<typeof vi.fn<typeof fetch>>,
      initial = '/console'
    ) {
      await act(async () => {
        renderer = create(
          <MemoryRouter initialEntries={[initial]}>
            <Navigation />
            <FreshManagedResources
              basePath={context.basePath}
              client={createPublicApiClient(() => context, transport)}
              credential="test-admin"
              onUnauthorized={vi.fn()}
              onPending={vi.fn()}
            />
          </MemoryRouter>
        );
      });
    }

    it('lazily mounts the governance workspace only when navigating to /policies', async () => {
      const transport = vi.fn<typeof fetch>().mockImplementation((url) => {
        const target = String(url);
        if (target.endsWith('/cpamp/governance/status')) {
          return Promise.resolve(Response.json(enabledStatus));
        }
        if (target.endsWith('/cpamp/governance/policies')) {
          return Promise.resolve(Response.json({ policies: [] }));
        }
        return Promise.resolve(Response.json([]));
      });
      await mountResources(transport, '/console');
      expect(renderer!.root.findAllByProps({ 'data-testid': 'fresh-route-policies' })).toHaveLength(
        0
      );
      expect(transport).not.toHaveBeenCalled();

      await act(async () => {
        renderer!.root
          .findByProps({ 'data-testid': 'navigate' })
          .props.onChange({ target: { value: '/console/policies' } });
      });
      for (let attempt = 0; attempt < 20; attempt += 1) {
        await flush();
        if (
          renderer!.root.findAllByProps({ 'data-testid': 'governance-workspace' }).length > 0
        )
          break;
      }
      const panel = renderer!.root.findByProps({ 'data-testid': 'fresh-route-policies' });
      expect(panel.props.hidden).toBe(false);
      expect(renderer!.root.findAllByProps({ 'data-testid': 'governance-workspace' }).length).toBe(1);
      expect(
        transport.mock.calls.some(([url]) => String(url).endsWith('/cpamp/governance/status'))
      ).toBe(true);
    });
  });
});
