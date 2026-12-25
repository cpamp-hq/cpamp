import { act, create, type ReactTestRenderer } from 'react-test-renderer';
import type { ReactNode } from 'react';
import type * as ReactDomModule from 'react-dom';
import { MemoryRouter, useLocation, type Location } from 'react-router-dom';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { MainLayout } from '@/components/layout/MainLayout';
import type { PublicApiClient } from '@/fullweb/publicApi';
import { LabsAuthorityProvider } from './LabsAuthorityProvider';
import { buildLabNavId, buildLabRoutePath, createLabRegistry } from './registry';
import type { LabFeatureState } from './types';
import { useLabsStore } from './useLabsStore';

vi.mock('react-dom', async () => {
  const actual = await vi.importActual<typeof ReactDomModule>('react-dom');
  return { ...actual, createPortal: (node: ReactNode) => node };
});
vi.mock('react-i18next', () => ({
  useTranslation: () => ({
    t: (key: string, options?: { defaultValue?: string; label?: string }) => {
      if (options?.label) return `${key}:${options.label}`;
      if (key.startsWith('nav.')) return options?.defaultValue ?? key;
      return key;
    },
  }),
}));

vi.mock('@/stores', () => {
  const noopStore = (selector: (s: object) => unknown = (value) => value) =>
    selector({
      connectionStatus: 'connected',
      supportsPlugin: false,
      apiBase: '/console/api/v2/cpamp',
      managementKey: 'cmp_admin_secret',
      isAuthenticated: true,
      config: {},
      fetchConfig: vi.fn().mockResolvedValue({}),
      clearCache: vi.fn(),
      logout: vi.fn(),
      theme: 'white',
      setTheme: vi.fn(),
      mode: 'full',
      setMode: vi.fn(),
      language: 'en',
      setLanguage: vi.fn(),
      showNotification: vi.fn(),
      showConfirmation: vi.fn(),
      pluginsEnabled: false,
      plugins: [],
      manifestsByPluginId: {},
      ensureLoaded: vi.fn().mockResolvedValue(undefined),
    });
  return {
    useAuthStore: noopStore,
    useConfigStore: noopStore,
    useThemeStore: noopStore,
    useVisualEffectsStore: noopStore,
    useLanguageStore: noopStore,
    useNotificationStore: noopStore,
    usePluginCatalogStore: noopStore,
  };
});

vi.mock('@/hooks/usePanelFeatureAvailability', () => ({
  usePanelFeatureAvailability: () => ({
    requestMonitoringAvailable: true,
    modelPricesAvailable: true,
    managerServiceAvailable: true,
    checking: false,
    reason: '',
  }),
}));

vi.mock('@/router/MainRoutes', () => ({ MainRoutes: () => null }));
vi.mock('@/components/common/PageTransition', () => ({
  PageTransition: ({ render }: { render: (location: Location) => ReactNode }) => {
    const location = useLocation();
    return render(location);
  },
}));
vi.mock('@/components/common/DatabaseMaintenanceBanner', () => ({
  DatabaseMaintenanceBanner: () => null,
}));
vi.mock('@/components/common/DatabaseMaintenanceContext', () => ({
  DatabaseMaintenanceProvider: ({ children }: { children: ReactNode }) => children,
}));

const makeFeatureState = (overrides: Partial<LabFeatureState> = {}): LabFeatureState => ({
  id: 'demo-page',
  lifecycle: 'experimental',
  kind: 'page',
  supported: true,
  enabled: false,
  configured: true,
  effective: false,
  revision: 1,
  config: {},
  reason: '',
  updated_at_ms: 1735000000000,
  ...overrides,
});

let renderer: ReactTestRenderer | undefined;

async function flushMicrotasks() {
  await act(async () => {
    await Promise.resolve();
    await Promise.resolve();
  });
}

describe('MainLayout Labs sidebar projection, mobile drawer, breadcrumbs, and Panel Lite isolation', () => {
  beforeEach(() => {
    vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true);
    const memory = new Map<string, string>();
    vi.stubGlobal('localStorage', {
      getItem: (k: string) => memory.get(k) ?? null,
      setItem: (k: string, v: string) => void memory.set(k, v),
      removeItem: (k: string) => void memory.delete(k),
    });
    vi.stubGlobal('window', {
      innerWidth: 1440,
      matchMedia: () => ({
        matches: false,
        addEventListener: vi.fn(),
        removeEventListener: vi.fn(),
      }),
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
      setTimeout: globalThis.setTimeout.bind(globalThis),
      clearTimeout: globalThis.clearTimeout.bind(globalThis),
    });
    vi.stubGlobal('document', {
      documentElement: { style: { setProperty: vi.fn(), removeProperty: vi.fn() } },
      body: { style: { overflow: '' } },
      activeElement: null,
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
    });
    useLabsStore.getState().reset();
  });

  afterEach(() => {
    if (renderer) {
      act(() => renderer!.unmount());
      renderer = undefined;
    }
    useLabsStore.getState().reset();
    vi.unstubAllGlobals();
  });

  it('projects Labs group with fixed Labs Settings and dynamically adds/removes enabled page experiments', async () => {
    let feature = makeFeatureState({ enabled: false, effective: false, revision: 1 });
    const get = vi.fn(async (resource: string) => {
      if (resource === 'labs') return { features: [feature] };
      if (resource === 'labs/demo-page') return feature;
      throw new Error(`unexpected GET ${resource}`);
    });
    const put = vi.fn(async (_resource: string, body: unknown) => {
      const payload = body as { enabled: boolean };
      feature = {
        ...feature,
        enabled: payload.enabled,
        effective: payload.enabled,
        revision: feature.revision + 1,
      };
      return feature;
    });
    const client: PublicApiClient = {
      get: get as unknown as PublicApiClient['get'],
      post: vi.fn(),
      put: put as unknown as PublicApiClient['put'],
    };

    const registry = createLabRegistry([
      {
        id: 'demo-page',
        lifecycle: 'experimental',
        kind: 'page',
        nameKey: 'Demo Lab Page',
        descriptionKey: 'Demo description',
        routePath: buildLabRoutePath('demo-page'),
        navId: buildLabNavId('demo-page'),
        loadComponent: async () => ({ default: () => null }),
      },
    ]);

    await act(async () => {
      renderer = create(
        <MemoryRouter initialEntries={['/custom-admin/labs/settings']}>
          <LabsAuthorityProvider
            client={client}
            credential="cmp_admin_secret"
            scopeKey="/custom-admin|1|cmp_admin_secret"
            registry={registry}
          >
            <MainLayout
              routeBase="/custom-admin"
              navigationBase="/custom-admin"
              enablePinnedNav
              renderRoute={() => undefined}
            />
          </LabsAuthorityProvider>
        </MemoryRouter>
      );
    });
    await flushMicrotasks();

    const labsToggle = renderer!.root
      .findAllByType('button')
      .find((node) => node.props['aria-label'] === 'Labs');
    expect(labsToggle).toBeTruthy();
    expect(labsToggle!.props['aria-expanded']).toBe(true);

    const getNavHrefs = () =>
      renderer!.root.findAllByType('a').map((node) => node.props.href as string);

    // Initially only fixed Labs Settings is projected under custom controlBasePath
    expect(getNavHrefs()).toContain('/custom-admin/labs/settings');
    expect(getNavHrefs()).not.toContain('/custom-admin/labs/demo-page');

    // Enable feature -> menu item appears dynamically
    await act(async () => {
      await useLabsStore.getState().setFeatureEnabled(
        {
          scopeKey: '/custom-admin|1|cmp_admin_secret',
          sessionToken: useLabsStore.getState().sessionToken,
          client,
          credential: { kind: 'admin', value: 'cmp_admin_secret' },
        },
        'demo-page',
        true
      );
    });
    await flushMicrotasks();

    expect(getNavHrefs()).toContain('/custom-admin/labs/settings');
    expect(getNavHrefs()).toContain('/custom-admin/labs/demo-page');

    // Disable feature -> menu item disappears immediately, Labs Settings stays reachable
    await act(async () => {
      await useLabsStore.getState().setFeatureEnabled(
        {
          scopeKey: '/custom-admin|1|cmp_admin_secret',
          sessionToken: useLabsStore.getState().sessionToken,
          client,
          credential: { kind: 'admin', value: 'cmp_admin_secret' },
        },
        'demo-page',
        false
      );
    });
    await flushMicrotasks();

    expect(getNavHrefs()).toContain('/custom-admin/labs/settings');
    expect(getNavHrefs()).not.toContain('/custom-admin/labs/demo-page');
  });

  it('shows Labs breadcrumb for gated disabled deep links and opens Labs section in mobile drawer', async () => {
    vi.stubGlobal('window', {
      innerWidth: 390,
      matchMedia: (query: string) => ({
        matches: query.includes('768px'),
        addEventListener: vi.fn(),
        removeEventListener: vi.fn(),
      }),
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
      setTimeout: globalThis.setTimeout.bind(globalThis),
      clearTimeout: globalThis.clearTimeout.bind(globalThis),
    });

    const client: PublicApiClient = {
      get: vi.fn().mockResolvedValue({
        features: [makeFeatureState({ enabled: false, effective: false })],
      }),
      post: vi.fn(),
      put: vi.fn(),
    };
    const registry = createLabRegistry([
      {
        id: 'demo-page',
        lifecycle: 'experimental',
        kind: 'page',
        nameKey: 'Demo Lab Page',
        descriptionKey: 'Demo description',
        loadComponent: async () => ({ default: () => null }),
      },
    ]);

    await act(async () => {
      renderer = create(
        <MemoryRouter initialEntries={['/labs/demo-page']}>
          <LabsAuthorityProvider
            client={client}
            credential="cmp_admin_secret"
            scopeKey="/console|1|cmp_admin_secret"
            registry={registry}
          >
            <MainLayout enablePinnedNav renderRoute={() => undefined} />
          </LabsAuthorityProvider>
        </MemoryRouter>
      );
    });
    await flushMicrotasks();

    // Breadcrumb shows Labs / Demo Lab Page even though demo-page is disabled and hidden from sidebar
    const breadcrumbItems = renderer!.root
      .findAllByProps({ className: 'breadcrumb-item' })
      .map((node) => node.children.join(''));
    expect(breadcrumbItems).toEqual(['Labs', 'Demo Lab Page']);

    // Open mobile drawer and verify Labs group toggle exists
    await act(async () => {
      renderer!.root.findByProps({ className: 'hamburger-container' }).props.onClick();
    });
    expect(renderer!.root.findByType('aside').props.className).toContain('open');
    const labsToggle = renderer!.root
      .findAllByType('button')
      .find((node) => node.props['aria-label'] === 'Labs');
    expect(labsToggle).toBeTruthy();
  });

  it('omits Labs navigation completely and performs zero Labs requests in Panel Lite', async () => {
    vi.stubGlobal('__PANEL_LITE__', true);
    const get = vi.fn();
    const client: PublicApiClient = { get, post: vi.fn(), put: vi.fn() };

    await act(async () => {
      renderer = create(
        <MemoryRouter initialEntries={['/']}>
          <LabsAuthorityProvider
            client={client}
            credential="cmp_admin_secret"
            scopeKey="/console|1|cmp_admin_secret"
          >
            <MainLayout />
          </LabsAuthorityProvider>
        </MemoryRouter>
      );
    });
    await flushMicrotasks();

    const labsToggle = renderer!.root
      .findAllByType('button')
      .find((node) => node.props['aria-label'] === 'Labs');
    expect(labsToggle).toBeUndefined();
    expect(
      renderer!.root
        .findAllByType('a')
        .some((node) => String(node.props.href ?? '').includes('/labs'))
    ).toBe(false);
    expect(get).not.toHaveBeenCalled();
  });

  it('does not double-strip controlBasePath=/labs when Router already owns basename=/labs', async () => {
    const observedRoutes: string[] = [];
    const client: PublicApiClient = {
      get: vi.fn().mockResolvedValue({ features: [] }),
      post: vi.fn(),
      put: vi.fn(),
    };

    await act(async () => {
      renderer = create(
        <MemoryRouter basename="/labs" initialEntries={['/labs/labs/settings']}>
          <LabsAuthorityProvider
            client={client}
            credential="cmp_admin_secret"
            scopeKey="/labs|1|cmp_admin_secret"
          >
            <MainLayout
              routeBase="/labs"
              navigationBase="/labs"
              enablePinnedNav
              renderRoute={(pathname) => {
                observedRoutes.push(pathname);
                return <div data-testid="resolved-route">{pathname}</div>;
              }}
            />
          </LabsAuthorityProvider>
        </MemoryRouter>
      );
    });
    await flushMicrotasks();

    const hrefs = renderer!.root.findAllByType('a').map((node) => node.props.href as string);
    expect(hrefs).toContain('/labs/labs/settings');
    const breadcrumbItems = renderer!.root
      .findAllByProps({ className: 'breadcrumb-item' })
      .map((node) => node.children.join(''));
    expect(breadcrumbItems).toEqual(['Labs', 'Labs Settings']);
    expect(
      renderer!.root.findByProps({ 'data-testid': 'resolved-route' }).children.join('')
    ).toBe('/labs/settings');
    expect(observedRoutes).not.toContain('/settings');
  });
});
