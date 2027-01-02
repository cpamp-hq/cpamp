import { act, create, type ReactTestRenderer } from 'react-test-renderer';
import { MemoryRouter } from 'react-router-dom';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { useNotificationStore } from '@/stores';
import type { PublicApiClient } from '../publicApi';
import type {
  GlobalConfigView,
  GovernanceStatusView,
  PolicyView,
  PoolView,
} from '../governanceApi';
import { GovernanceWorkspacePage } from './GovernanceWorkspacePage';

const POLICY_ID = 'a'.repeat(32);
const POOL_ID = 'b'.repeat(32);
const KEY_ID = 'c'.repeat(32);

const baseStatus: GovernanceStatusView = {
  supported: true,
  enforcementEnabled: true,
  mode: 'new_managed',
  reason: '',
  revision: 3,
  restoreEpoch: 1,
  evaluatedAtMs: 1_700_000_000_000,
  usageWatermark: { state: 'current', evaluatedAtMs: 1_700_000_000_000 },
};

const samplePolicy: PolicyView = {
  id: POLICY_ID,
  name: 'Team Standard',
  revision: 2,
  state: 'active',
  enforcement: 'soft',
  action: 'reject',
  rules: [
    {
      id: 'd'.repeat(32),
      metric: 'request',
      enforcement: 'soft',
      action: 'reject',
      durability: 'none',
      limitValue: 1000,
      window: { kind: 'fixed', durationMs: 86_400_000 },
    },
  ],
  traffic: { rpm: 60 },
  boundKeyCount: 2,
  createdAtMs: 1_700_000_000_000,
  updatedAtMs: 1_700_000_050_000,
};

const samplePool: PoolView = {
  id: POOL_ID,
  name: 'Engineering Pool',
  revision: 1,
  state: 'active',
  rules: [
    {
      id: 'e'.repeat(32),
      metric: 'token',
      enforcement: 'soft',
      action: 'reject',
      durability: 'none',
      limitValue: 20_000_000,
      window: { kind: 'fixed', calendarMonths: 1, timezone: 'UTC' },
    },
  ],
  memberCount: 1,
  memberIds: [KEY_ID],
  createdAtMs: 1_700_000_000_000,
  updatedAtMs: 1_700_000_050_000,
};

const sampleGlobal: GlobalConfigView = {
  revision: 4,
  globalTraffic: { globalRpm: 1200, ipRpm: 120 },
  updatedAtMs: 1_700_000_050_000,
};

async function flush(times = 6) {
  for (let i = 0; i < times; i += 1) {
    await act(async () => {
      await Promise.resolve();
    });
  }
}

function makeMockClient(overrides: Partial<Record<string, (...args: unknown[]) => unknown>> = {}) {
  const get = vi.fn(async (resource: string) => {
    if (overrides[`GET:${resource}`]) return overrides[`GET:${resource}`]!();
    if (resource === 'cpamp/governance/status') return baseStatus;
    if (resource === 'cpamp/governance/policies') return { policies: [samplePolicy] };
    if (resource === `cpamp/governance/policies/${POLICY_ID}/bindings`) {
      return { policyId: POLICY_ID, bindings: [] };
    }
    if (resource === 'cpamp/governance/pools') return { pools: [samplePool] };
    if (resource === `cpamp/governance/pools/${POOL_ID}`) return samplePool;
    if (resource === 'cpamp/governance/global') return sampleGlobal;
    if (resource === 'api-keys') {
      return {
        keys: [
          {
            id: KEY_ID,
            requestId: 'f'.repeat(32),
            maskedPreview: 'cpamp_sk_…1234',
            createdAtMs: 1000,
            managerState: 'persisted',
            runtimeState: 'effective_observed',
            name: 'Prod Key',
            nameRevision: 1,
            origin: 'workspace',
          },
        ],
      };
    }
    return {};
  });
  const post = vi.fn(async (resource: string, body: unknown) => {
    if (overrides[`POST:${resource}`]) return overrides[`POST:${resource}`]!(body);
    if (resource === 'cpamp/governance/policies') {
      const req = body as { name: string };
      return {
        policy: { ...samplePolicy, id: '1'.repeat(32), name: req.name, revision: 1, boundKeyCount: 0 },
      };
    }
    return {};
  });
  const put = vi.fn(async (resource: string, body: unknown) => {
    if (overrides[`PUT:${resource}`]) return overrides[`PUT:${resource}`]!(body);
    if (resource === 'cpamp/governance/global') {
      return { globalConfig: { ...sampleGlobal, revision: 5 } };
    }
    return {};
  });
  const del = vi.fn(async () => ({}));
  return { get, post, put, delete: del } as unknown as PublicApiClient & {
    get: ReturnType<typeof vi.fn>;
    post: ReturnType<typeof vi.fn>;
    put: ReturnType<typeof vi.fn>;
    delete: ReturnType<typeof vi.fn>;
  };
}

describe('GovernanceWorkspacePage', () => {
  let renderer: ReactTestRenderer | null = null;

  beforeEach(() => {
    useNotificationStore.setState({ notifications: [], confirmation: { isOpen: false, isLoading: false, step: 1, options: null } });
  });

  afterEach(async () => {
    if (renderer) {
      await act(async () => {
        renderer?.unmount();
      });
      renderer = null;
    }
  });

  it('keeps PageControlBar mounted, avoids false zero KPIs during delayed load, and renders policies cleanly', async () => {
    let resolvePolicies!: (v: unknown) => void;
    const delayed = new Promise((r) => {
      resolvePolicies = r;
    });
    const client = makeMockClient({
      'GET:cpamp/governance/policies': () => delayed,
    });

    await act(async () => {
      renderer = create(
        <MemoryRouter initialEntries={['/policies']}>
          <GovernanceWorkspacePage
            client={client}
            credential="admin-token"
            onUnauthorized={vi.fn()}
            visible
          />
        </MemoryRouter>
      );
    });
    await flush(4);

    // Control bar mounted; loading skeleton shown instead of empty table while loading
    expect(renderer!.root.findAllByProps({ 'data-testid': 'governance-control-bar' })).toHaveLength(1);
    expect(renderer!.root.findAllByProps({ 'data-testid': 'policies-loading-skeleton' })).toHaveLength(1);
    expect(renderer!.root.findAllByProps({ 'data-testid': 'policies-table' })).toHaveLength(0);

    // Resolve policies -> atomic publish of toolbar + card-row table
    resolvePolicies({ policies: [samplePolicy] });
    await flush(6);

    expect(renderer!.root.findAllByProps({ 'data-testid': 'policies-table' })).toHaveLength(1);
    expect(renderer!.root.findAllByProps({ 'data-testid': 'policies-filter-toolbar' })).toHaveLength(1);
    expect(renderer!.root.findAllByProps({ 'data-testid': `policy-row-${POLICY_ID}` })).toHaveLength(1);
  });

  it('renders external unsupported EmptyState cleanly when backend reports supported=false', async () => {
    const client = makeMockClient({
      'GET:cpamp/governance/status': () => ({
        ...baseStatus,
        supported: false,
        reason: 'governance_unsupported_in_external_mode',
      }),
    });

    await act(async () => {
      renderer = create(
        <MemoryRouter initialEntries={['/policies']}>
          <GovernanceWorkspacePage
            client={client}
            credential="admin-token"
            onUnauthorized={vi.fn()}
            visible
          />
        </MemoryRouter>
      );
    });
    await flush(6);

    expect(
      renderer!.root.findAllByProps({ 'data-testid': 'governance-external-unsupported' })
    ).toHaveLength(1);
    // PageControlBar stays mounted as Layer 1
    expect(renderer!.root.findAllByProps({ 'data-testid': 'governance-control-bar' })).toHaveLength(1);
  });

  it('switches cleanly between Policies, Shared Pools, and Global Protection tabs', async () => {
    const client = makeMockClient();

    await act(async () => {
      renderer = create(
        <MemoryRouter initialEntries={['/policies']}>
          <GovernanceWorkspacePage
            client={client}
            credential="admin-token"
            onUnauthorized={vi.fn()}
            visible
          />
        </MemoryRouter>
      );
    });
    await flush(6);

    // Switch to Pools tab
    await act(async () => {
      renderer!.root.findByProps({ 'data-testid': 'gov-tab-pools' }).props.onClick({
        preventDefault() {},
      });
    });
    await flush(6);
    expect(renderer!.root.findAllByProps({ 'data-testid': `pool-row-${POOL_ID}` })).toHaveLength(1);

    // Switch to Global Protection tab
    await act(async () => {
      renderer!.root.findByProps({ 'data-testid': 'gov-tab-global' }).props.onClick({
        preventDefault() {},
      });
    });
    await flush(6);
    expect(renderer!.root.findAllByProps({ 'data-testid': 'global-protection-tab' })).toHaveLength(1);
    // Clean footer button starts disabled
    const saveBtn = renderer!.root.findByProps({ 'data-testid': 'global-config-save-btn' });
    expect(saveBtn.props.disabled).toBe(true);
  });

  it('keeps last-known-good policies mounted when refresh fails and shows inline error', async () => {
    let shouldFail = false;
    const client = makeMockClient({
      'GET:cpamp/governance/policies': () => {
        if (shouldFail) throw new Error('boom');
        return { policies: [samplePolicy] };
      },
    });

    await act(async () => {
      renderer = create(
        <MemoryRouter initialEntries={['/policies']}>
          <GovernanceWorkspacePage
            client={client}
            credential="admin-token"
            onUnauthorized={vi.fn()}
            visible
          />
        </MemoryRouter>
      );
    });
    await flush(6);
    expect(renderer!.root.findAllByProps({ 'data-testid': `policy-row-${POLICY_ID}` })).toHaveLength(1);

    shouldFail = true;
    await act(async () => {
      renderer!.root.findByProps({ 'data-testid': 'gov-refresh-btn' }).props.onClick();
    });
    await flush(6);

    // Previous table stays visible alongside inline error notice
    expect(renderer!.root.findAllByProps({ 'data-testid': `policy-row-${POLICY_ID}` })).toHaveLength(1);
    expect(renderer!.root.findAllByProps({ 'data-testid': 'governance-tab-error' })).toHaveLength(1);
  });

  it('preserves dirty Global Protection draft & original CAS expectedRevision across concurrent refresh and transient status error', async () => {
    let remoteGlobalRev = 4;
    let failStatus = false;
    const client = makeMockClient({
      'GET:cpamp/governance/status': () => {
        if (failStatus) throw new Error('network blip');
        return baseStatus;
      },
      'GET:cpamp/governance/global': () => ({
        ...sampleGlobal,
        revision: remoteGlobalRev,
      }),
    });

    await act(async () => {
      renderer = create(
        <MemoryRouter initialEntries={['/policies?tab=global']}>
          <GovernanceWorkspacePage
            client={client}
            credential="admin-token"
            onUnauthorized={vi.fn()}
            visible
          />
        </MemoryRouter>
      );
    });
    await flush(6);

    // Edit Global RPM -> draft becomes dirty based on revision 4
    const rpmInput = renderer!.root.findByProps({ 'aria-label': 'Global RPM' });
    await act(async () => {
      rpmInput.props.onChange({ target: { value: '2400' } });
    });
    await flush(2);

    // Transient status failure + concurrent remote global revision bump to 5
    failStatus = true;
    remoteGlobalRev = 5;
    await act(async () => {
      renderer!.root.findByProps({ 'data-testid': 'gov-refresh-btn' }).props.onClick();
    });
    await flush(6);

    // Workspace & dirty Global form stay mounted! Inline status refresh warning appears.
    expect(renderer!.root.findAllByProps({ 'data-testid': 'global-protection-tab' })).toHaveLength(1);
    expect(
      renderer!.root.findAllByProps({ 'data-testid': 'governance-status-refresh-error' })
    ).toHaveLength(1);

    // Recover status + refresh global to rev 5
    failStatus = false;
    await act(async () => {
      renderer!.root.findByProps({ 'data-testid': 'gov-refresh-btn' }).props.onClick();
    });
    await flush(6);
    expect(
      renderer!.root.findAllByProps({ 'data-testid': 'global-revision-drift-notice' })
    ).toHaveLength(1);

    // Saving must submit expectedRevision: 4 (original draft base), NOT 5!
    await act(async () => {
      renderer!.root.findByProps({ 'data-testid': 'global-config-save-btn' }).props.onClick();
    });
    await flush(4);
    expect(client.put).toHaveBeenCalledWith(
      'cpamp/governance/global',
      expect.objectContaining({ expectedRevision: 4 }),
      expect.anything()
    );
  });

  it('enforces read-only UI when embedded enforcement is disabled', async () => {
    const client = makeMockClient({
      'GET:cpamp/governance/status': () => Promise.resolve({ ...baseStatus, enforcementEnabled: false }),
    });
    let tree: ReactTestRenderer;
    await act(async () => {
      tree = create(
        <MemoryRouter>
          <GovernanceWorkspacePage
            client={client}
            credential="cmp_admin_test"
            onUnauthorized={() => {}}
          />
        </MemoryRouter>
      );
    });
    await flush(6);
    expect(
      tree!.root.findAllByProps({ 'data-testid': 'governance-enforcement-disabled-notice' })
    ).toHaveLength(1);
    expect(
      tree!.root.findAllByProps({ 'data-testid': 'gov-create-policy-btn' })
    ).toHaveLength(0);
    await act(async () => {
      tree!.root.findByProps({ 'data-testid': 'gov-tab-global' }).props.onClick();
    });
    await flush(6);
    expect(
      tree!.root.findAllByProps({ 'data-testid': 'global-config-save-btn' })
    ).toHaveLength(0);
  });
});
