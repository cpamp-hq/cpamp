import { useEffect, useState, type ComponentType, type ReactNode } from 'react';
import type * as ReactDomModule from 'react-dom';
import { act, create, type ReactTestRenderer } from 'react-test-renderer';
import { MemoryRouter, useLocation } from 'react-router-dom';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { PublicApiError, type PublicApiClient } from '@/fullweb/publicApi';
import { useLabsAuthority, type LabsAuthorityContextValue } from './LabsAuthorityContext';
import { LabsAuthorityProvider } from './LabsAuthorityProvider';
import { LabsLazyChunk } from './LabsChunkErrorBoundary';
import { LabsRouteGate } from './LabsRouteGate';
import { LabsRouteView } from './LabsRouteView';
import { LabsSettingsPage } from './LabsSettingsPage';
import { LabSlot } from './LabSlot';
import {
  buildLabNavId,
  buildLabRoutePath,
  createLabRegistry,
  DEFAULT_LABS_REGISTRY,
} from './registry';
import type { LabFeatureState, LabPageProps, LabRegistry, LabSlotRenderProps } from './types';
import { useLabsStore } from './useLabsStore';

const mocks = vi.hoisted(() => ({
  showNotification: vi.fn(),
  showConfirmation: vi.fn(),
  copyToClipboard: vi.fn().mockResolvedValue(true),
}));

vi.mock('react-dom', async () => {
  const actual = await vi.importActual<typeof ReactDomModule>('react-dom');
  return { ...actual, createPortal: (node: ReactNode) => node };
});

vi.mock('react-i18next', () => ({
  useTranslation: () => ({
    t: (key: string, options?: Record<string, unknown>) => {
      if (options && typeof options.defaultValue === 'string') return options.defaultValue;
      if (options && typeof options.name === 'string') return `${key}:${options.name}`;
      return key;
    },
    i18n: { language: 'en', resolvedLanguage: 'en' },
  }),
}));

vi.mock('@/stores', () => ({
  useNotificationStore: () => ({
    showNotification: mocks.showNotification,
    showConfirmation: mocks.showConfirmation,
  }),
}));

vi.mock('@/utils/clipboard', () => ({
  copyToClipboard: (...args: unknown[]) => mocks.copyToClipboard(...args),
}));

function LocationEcho() {
  const location = useLocation();
  return <span data-testid="current-location">{location.pathname}</span>;
}

function makeState(overrides: Partial<LabFeatureState> = {}): LabFeatureState {
  return {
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
  };
}

function createFakeLabsClient(initialFeatures: LabFeatureState[]) {
  const states = new Map<string, LabFeatureState>(initialFeatures.map((item) => [item.id, item]));
  let failNextConflictFor: string | null = null;

  const get = vi.fn(async (resource: string) => {
    if (resource === 'labs') {
      return { features: [...states.values()] };
    }
    const match = /^labs\/([a-z0-9][a-z0-9_-]*)$/.exec(resource);
    if (match) {
      const found = states.get(match[1]);
      if (found) return found;
    }
    throw new PublicApiError('http', 404, undefined, 'lab_feature_not_found');
  });

  const put = vi.fn(async (resource: string, body: unknown) => {
    const match = /^labs\/([a-z0-9][a-z0-9_-]*)\/enabled$/.exec(resource);
    if (!match) throw new PublicApiError('http', 404);
    const id = match[1];
    const current = states.get(id);
    if (!current) throw new PublicApiError('http', 404, undefined, 'lab_feature_not_found');
    const payload = body as { enabled: boolean; expected_revision: number };

    if (failNextConflictFor === id) {
      failNextConflictFor = null;
      const bumped: LabFeatureState = {
        ...current,
        enabled: !payload.enabled,
        effective: !payload.enabled && current.supported && current.configured,
        revision: current.revision + 4,
      };
      states.set(id, bumped);
      throw new PublicApiError(
        'http',
        409,
        undefined,
        'lab_revision_conflict',
        undefined,
        'concurrent update',
        undefined,
        undefined,
        undefined,
        false,
        bumped.revision
      );
    }

    if (payload.expected_revision !== current.revision) {
      throw new PublicApiError(
        'http',
        409,
        undefined,
        'lab_revision_conflict',
        undefined,
        'revision mismatch',
        undefined,
        undefined,
        undefined,
        false,
        current.revision
      );
    }

    const updated: LabFeatureState = {
      ...current,
      enabled: payload.enabled,
      effective: payload.enabled && current.supported && current.configured,
      revision: current.revision + 1,
    };
    states.set(id, updated);
    return updated;
  });

  const client: PublicApiClient = {
    get: get as unknown as PublicApiClient['get'],
    post: vi.fn(),
    put: put as unknown as PublicApiClient['put'],
  };
  return {
    client,
    states,
    get,
    put,
    triggerConflictOnNextToggle(id: string) {
      failNextConflictFor = id;
    },
  };
}

let renderer: ReactTestRenderer | undefined;

async function flushMicrotasks() {
  await act(async () => {
    await Promise.resolve();
    await Promise.resolve();
  });
}

describe('LabsSettingsPage, LabsRouteGate, LabsRouteView, and LabSlot', () => {
  beforeEach(() => {
    vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true);
    mocks.showNotification.mockReset();
    mocks.showConfirmation.mockReset();
    mocks.copyToClipboard.mockClear();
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

  it('renders restrained empty state with no global master switch when default registry is empty', async () => {
    const fake = createFakeLabsClient([]);
    await act(async () => {
      renderer = create(
        <MemoryRouter initialEntries={['/labs/settings']}>
          <LabsAuthorityProvider
            client={fake.client}
            credential="cmp_admin_secret"
            scopeKey="/console|1|cmp_admin_secret"
            registry={DEFAULT_LABS_REGISTRY}
          >
            <LabsSettingsPage />
          </LabsAuthorityProvider>
        </MemoryRouter>
      );
    });
    await flushMicrotasks();

    expect(renderer!.root.findByProps({ 'data-testid': 'labs-empty-state' })).toBeTruthy();
    expect(renderer!.root.findAllByType('input')).toHaveLength(0);
  });

  it('toggles registered features independently, recovers from 409 CAS conflict, and opens sanitized feedback modal', async () => {
    const pageLoader = vi.fn(async () => ({
      default: ({ featureId }: LabPageProps) => <div data-testid={`page-${featureId}`} />,
    }));
    const registry: LabRegistry = createLabRegistry([
      {
        id: 'demo-page',
        lifecycle: 'experimental',
        kind: 'page',
        nameKey: 'fixture.demo.name',
        descriptionKey: 'fixture.demo.desc',
        routePath: buildLabRoutePath('demo-page'),
        navId: buildLabNavId('demo-page'),
        loadComponent: pageLoader,
      },
      {
        id: 'unsupported-bg',
        lifecycle: 'beta',
        kind: 'background',
        nameKey: 'fixture.bg.name',
        descriptionKey: 'fixture.bg.desc',
      },
    ]);

    const fake = createFakeLabsClient([
      makeState({ id: 'demo-page', enabled: false, effective: false, revision: 1 }),
      makeState({
        id: 'unsupported-bg',
        lifecycle: 'beta',
        kind: 'background',
        supported: false,
        enabled: false,
        effective: false,
        reason: 'External deployment unsupported',
        runtime_state: 'stopped',
        revision: 2,
      }),
    ]);

    await act(async () => {
      renderer = create(
        <MemoryRouter initialEntries={['/labs/settings']}>
          <LabsAuthorityProvider
            client={fake.client}
            credential="cmp_admin_secret"
            scopeKey="/console|1|cmp_admin_secret"
            registry={registry}
          >
            <LabsSettingsPage />
          </LabsAuthorityProvider>
        </MemoryRouter>
      );
    });
    await flushMicrotasks();

    const demoCard = renderer!.root.findByProps({ 'data-testid': 'labs-feature-card-demo-page' });
    const bgCard = renderer!.root.findByProps({ 'data-testid': 'labs-feature-card-unsupported-bg' });

    // Unsupported feature toggle stays disabled and shows blocking reason
    expect(bgCard.findByType('input').props.disabled).toBe(true);
    expect(
      bgCard
        .findByProps({ 'data-testid': 'labs-feature-reason-unsupported-bg' })
        .findByType('span')
        .children.join('')
    ).toContain('External deployment unsupported');

    // Trigger 409 CAS conflict on first toggle attempt
    fake.triggerConflictOnNextToggle('demo-page');
    await act(async () => {
      demoCard.findByType('input').props.onChange({ target: { checked: true } });
    });
    await flushMicrotasks();

    expect(
      renderer!.root.findByProps({ 'data-testid': 'labs-feature-error-demo-page' })
    ).toBeTruthy();
    expect(mocks.showNotification).toHaveBeenCalledWith(
      'labs.errors.revision_conflict_refreshed',
      'warning'
    );
    // Server revision refreshed to 5
    expect(useLabsStore.getState().featuresById['demo-page']?.revision).toBe(5);

    // Retry toggle succeeds using refreshed revision 5 -> 6
    await act(async () => {
      demoCard.findByType('input').props.onChange({ target: { checked: true } });
    });
    await flushMicrotasks();

    expect(useLabsStore.getState().featuresById['demo-page']?.revision).toBe(6);
    expect(useLabsStore.getState().featuresById['demo-page']?.effective).toBe(true);
    expect(
      renderer!.root.findByProps({ 'data-testid': 'labs-open-btn-demo-page' })
    ).toBeTruthy();

    // Open manual feedback template modal & copy
    await act(async () => {
      renderer!.root.findByProps({ 'data-testid': 'labs-feedback-btn-demo-page' }).props.onClick();
    });
    const preview = renderer!.root.findByProps({ 'data-testid': 'labs-feedback-preview' });
    expect(preview.children.join('')).toContain('Feature ID: `demo-page`');

    const githubLink = renderer!.root.findByProps({ 'data-testid': 'labs-feedback-github-link' });
    expect(githubLink.props.target).toBe('_blank');
    expect(githubLink.props.rel).toBe('noopener noreferrer');

    await act(async () => {
      renderer!.root.findByProps({ 'data-testid': 'labs-feedback-copy-btn' }).props.onClick();
    });
    expect(mocks.copyToClipboard).toHaveBeenCalledTimes(1);
    expect(pageLoader).not.toHaveBeenCalled();
  });

  it('redirects /labs to /labs/settings and blocks disabled deep links without executing feature code', async () => {
    const loadComponent = vi.fn(async () => ({
      default: ({ featureId, subpath }: LabPageProps) => (
        <div data-testid="loaded-lab-page">{`${featureId}:${subpath}`}</div>
      ),
    }));
    const registry = createLabRegistry([
      {
        id: 'demo-page',
        lifecycle: 'experimental',
        kind: 'page',
        nameKey: 'fixture.demo.name',
        descriptionKey: 'fixture.demo.desc',
        loadComponent,
      },
    ]);
    const fake = createFakeLabsClient([
      makeState({
        id: 'demo-page',
        enabled: false,
        effective: false,
        reason: 'Disabled by operator',
      }),
    ]);

    // 1. /labs redirects to /labs/settings
    await act(async () => {
      renderer = create(
        <MemoryRouter initialEntries={['/labs']}>
          <LabsAuthorityProvider
            client={fake.client}
            credential="cmp_admin_secret"
            scopeKey="/console|1|cmp_admin_secret"
            registry={registry}
          >
            <LocationEcho />
            <LabsRouteView routePath="/labs" />
          </LabsAuthorityProvider>
        </MemoryRouter>
      );
    });
    expect(
      renderer!.root.findByProps({ 'data-testid': 'current-location' }).children.join('')
    ).toBe('/labs/settings');

    // 2. Direct deep link to disabled feature renders explicit LabsRouteGate without invoking loader
    await act(async () => {
      renderer!.update(
        <MemoryRouter initialEntries={['/labs/demo-page']}>
          <LabsAuthorityProvider
            client={fake.client}
            credential="cmp_admin_secret"
            scopeKey="/console|1|cmp_admin_secret"
            registry={registry}
          >
            <LabsRouteGate featureId="demo-page" />
          </LabsAuthorityProvider>
        </MemoryRouter>
      );
    });
    await flushMicrotasks();

    const blocked = renderer!.root.findByProps({ 'data-testid': 'labs-route-gate-blocked' });
    expect(blocked.props['data-gate-status']).toBe('disabled');
    expect(
      renderer!.root.findByProps({ 'data-testid': 'labs-route-gate-reason' }).children.join('')
    ).toContain('Disabled by operator');
    expect(loadComponent).not.toHaveBeenCalled();

    // 3. Once enabled & effective, LabsRouteGate lazily loads the page component and forwards subpath
    await act(async () => {
      await useLabsStore.getState().setFeatureEnabled(
        {
          scopeKey: '/console|1|cmp_admin_secret',
          sessionToken: useLabsStore.getState().sessionToken,
          client: fake.client,
          credential: { kind: 'admin', value: 'cmp_admin_secret' },
        },
        'demo-page',
        true
      );
    });
    await act(async () => {
      renderer!.update(
        <MemoryRouter initialEntries={['/labs/demo-page/details']}>
          <LabsAuthorityProvider
            client={fake.client}
            credential="cmp_admin_secret"
            scopeKey="/console|1|cmp_admin_secret"
            registry={registry}
          >
            <LabsRouteView routePath="/labs/demo-page/details" />
          </LabsAuthorityProvider>
        </MemoryRouter>
      );
    });
    await flushMicrotasks();

    expect(loadComponent).toHaveBeenCalledTimes(1);
    expect(
      renderer!.root.findByProps({ 'data-testid': 'loaded-lab-page' }).children.join('')
    ).toBe('demo-page:details');
  });

  it('keeps LabSlot fallback intact with zero requests when disabled and preserves host form drafts across toggles', async () => {
    let hostMounts = 0;
    const slotLoader = vi.fn(async () => ({
      default: ({
        slotProps,
      }: LabSlotRenderProps<{ value: string; onChange: (next: string) => void }>) => (
        <div data-testid="active-lab-slot">
          <input
            data-testid="lab-slot-input"
            value={slotProps.value}
            onChange={(e) => slotProps.onChange(e.target.value)}
          />
        </div>
      ),
    }));

    const registry = createLabRegistry([
      {
        id: 'proxy-helper',
        lifecycle: 'experimental',
        kind: 'embedded',
        nameKey: 'fixture.proxy.name',
        descriptionKey: 'fixture.proxy.desc',
        slotId: 'provider.proxy-url',
        loadSlotComponent: slotLoader as unknown as () => Promise<{
          default: ComponentType<LabSlotRenderProps>;
        }>,
      },
    ]);

    const fake = createFakeLabsClient([
      makeState({
        id: 'proxy-helper',
        kind: 'embedded',
        enabled: false,
        effective: false,
      }),
    ]);

    function HostForm() {
      const [draft, setDraft] = useState('http://127.0.0.1:7890');
      const [mounted] = useState(() => {
        hostMounts += 1;
        return hostMounts;
      });
      return (
        <form data-testid="host-form" data-mount-count={mounted}>
          <LabSlot
            slotId="provider.proxy-url"
            featureId="proxy-helper"
            slotProps={{ value: draft, onChange: setDraft }}
            fallback={
              <input
                data-testid="fallback-proxy-input"
                value={draft}
                onChange={(e) => setDraft(e.target.value)}
              />
            }
          />
        </form>
      );
    }

    await act(async () => {
      renderer = create(
        <LabsAuthorityProvider
          client={fake.client}
          credential="cmp_admin_secret"
          scopeKey="/console|1|cmp_admin_secret"
          registry={registry}
        >
          <HostForm />
        </LabsAuthorityProvider>
      );
    });
    await flushMicrotasks();

    // Disabled: fallback renders, slot loader never called
    const fallbackInput = renderer!.root.findByProps({ 'data-testid': 'fallback-proxy-input' });
    expect(fallbackInput.props.value).toBe('http://127.0.0.1:7890');
    expect(slotLoader).not.toHaveBeenCalled();

    // User edits host draft
    await act(async () => {
      fallbackInput.props.onChange({ target: { value: 'socks5://10.0.0.8:1080' } });
    });
    expect(
      renderer!.root.findByProps({ 'data-testid': 'fallback-proxy-input' }).props.value
    ).toBe('socks5://10.0.0.8:1080');

    // Enable feature -> LabSlot activates with preserved draft and host form never remounts
    await act(async () => {
      await useLabsStore.getState().setFeatureEnabled(
        {
          scopeKey: '/console|1|cmp_admin_secret',
          sessionToken: useLabsStore.getState().sessionToken,
          client: fake.client,
          credential: { kind: 'admin', value: 'cmp_admin_secret' },
        },
        'proxy-helper',
        true
      );
    });
    await flushMicrotasks();

    expect(slotLoader).toHaveBeenCalledTimes(1);
    const activeInput = renderer!.root.findByProps({ 'data-testid': 'lab-slot-input' });
    expect(activeInput.props.value).toBe('socks5://10.0.0.8:1080');
    expect(hostMounts).toBe(1);

    // Edit through slot, then disable feature -> fallback returns with updated draft preserved
    await act(async () => {
      activeInput.props.onChange({ target: { value: 'http://proxy.corp:8080' } });
    });
    await act(async () => {
      await useLabsStore.getState().setFeatureEnabled(
        {
          scopeKey: '/console|1|cmp_admin_secret',
          sessionToken: useLabsStore.getState().sessionToken,
          client: fake.client,
          credential: { kind: 'admin', value: 'cmp_admin_secret' },
        },
        'proxy-helper',
        false
      );
    });
    await flushMicrotasks();

    expect(
      renderer!.root.findByProps({ 'data-testid': 'fallback-proxy-input' }).props.value
    ).toBe('http://proxy.corp:8080');
    expect(hostMounts).toBe(1);
  });

  it('renders LabSlot fallback with zero requests in Panel Lite mode', async () => {
    vi.stubGlobal('__PANEL_LITE__', true);
    const slotLoader = vi.fn();
    const fake = createFakeLabsClient([
      makeState({ id: 'proxy-helper', kind: 'embedded', enabled: true, effective: true }),
    ]);
    const registry = createLabRegistry([
      {
        id: 'proxy-helper',
        lifecycle: 'experimental',
        kind: 'embedded',
        nameKey: 'fixture.proxy.name',
        descriptionKey: 'fixture.proxy.desc',
        slotId: 'provider.proxy-url',
        loadSlotComponent: slotLoader,
      },
    ]);

    await act(async () => {
      renderer = create(
        <LabsAuthorityProvider
          client={fake.client}
          credential="cmp_admin_secret"
          scopeKey="/console|1|cmp_admin_secret"
          registry={registry}
        >
          <LabSlot
            slotId="provider.proxy-url"
            featureId="proxy-helper"
            fallback={<input data-testid="panel-lite-fallback" defaultValue="untouched" />}
          />
        </LabsAuthorityProvider>
      );
    });
    await flushMicrotasks();

    expect(renderer!.root.findByProps({ 'data-testid': 'panel-lite-fallback' })).toBeTruthy();
    expect(fake.get).not.toHaveBeenCalled();
    expect(slotLoader).not.toHaveBeenCalled();
  });

  it('isolates outer Labs chunk rejection via LabsLazyChunk and retries cleanly without unmounting retained sibling editors', async () => {
    const consoleErrorSpy = vi.spyOn(console, 'error').mockImplementation(() => undefined);
    try {
      let siblingMounts = 0;
      let loadAttempts = 0;
      const loadRouteView = vi.fn(async () => {
        loadAttempts += 1;
        if (loadAttempts === 1) {
          throw new Error('chunk fetch failed');
        }
        return function RecoveredLabsRoute({ routePath }: { readonly routePath: string }) {
          return <div data-testid="labs-chunk-recovered">{routePath}</div>;
        };
      });

      function RetainedSiblingEditor() {
        const [secretDraft, setSecretDraft] = useState('sk-one-time-draft');
        useState(() => {
          siblingMounts += 1;
          return siblingMounts;
        });
        return (
          <input
            data-testid="retained-sibling-draft"
            value={secretDraft}
            onChange={(e) => setSecretDraft(e.target.value)}
          />
        );
      }

      await act(async () => {
        renderer = create(
          <div>
            <LabsLazyChunk
              resetKey="/labs/settings"
              load={loadRouteView}
              componentProps={{ routePath: '/labs/settings' }}
              fallback={<span>loading</span>}
            />
            <RetainedSiblingEditor />
          </div>
        );
      });
      await flushMicrotasks();

      expect(loadRouteView).toHaveBeenCalledTimes(1);
      const errorBox = renderer!.root.findByProps({ 'data-testid': 'labs-chunk-error' });
      expect(errorBox).toBeTruthy();
      expect(
        renderer!.root.findByProps({ 'data-testid': 'retained-sibling-draft' }).props.value
      ).toBe('sk-one-time-draft');
      expect(siblingMounts).toBe(1);

      // Clicking Retry invokes `load()` again and recovers route-locally while keeping sibling draft mounted
      const retryBtn = errorBox.findByType('button');
      await act(async () => {
        retryBtn.props.onClick();
      });
      await flushMicrotasks();

      expect(loadRouteView).toHaveBeenCalledTimes(2);
      expect(renderer!.root.findByProps({ 'data-testid': 'labs-chunk-recovered' }).children).toEqual([
        '/labs/settings',
      ]);
      expect(
        renderer!.root.findByProps({ 'data-testid': 'retained-sibling-draft' }).props.value
      ).toBe('sk-one-time-draft');
      expect(siblingMounts).toBe(1);
    } finally {
      consoleErrorSpy.mockRestore();
    }
  });

  it('supports 7-slot composite feature bindings and isolates a single failing slot back to its fallback', async () => {
    const consoleErrorSpy = vi.spyOn(console, 'error').mockImplementation(() => undefined);
    try {
      const slotIds = [
        'form.slot.1',
        'form.slot.2',
        'form.slot.3',
        'form.slot.4',
        'form.slot.5',
        'form.slot.6',
        'form.slot.7',
      ];
      const sharedSlotLoader = vi.fn(async () => ({
        default: ({ slotId }: LabSlotRenderProps) => {
          if (slotId === 'form.slot.4') {
            throw new Error('slot 4 crashed');
          }
          return <span data-testid={`active-${slotId}`}>{slotId}</span>;
        },
      }));

      const registry = createLabRegistry([
        {
          id: 'seven-slot-composite',
          lifecycle: 'experimental',
          kind: 'composite',
          nameKey: 'fixture.composite.name',
          descriptionKey: 'fixture.composite.desc',
          loadComponent: async () => ({ default: () => <div /> }),
          slots: slotIds.map((slotId) => ({ slotId, loadComponent: sharedSlotLoader })),
        },
      ]);

      const fake = createFakeLabsClient([
        makeState({
          id: 'seven-slot-composite',
          kind: 'composite',
          enabled: true,
          effective: true,
        }),
      ]);

      await act(async () => {
        renderer = create(
          <LabsAuthorityProvider
            client={fake.client}
            credential="cmp_admin_secret"
            scopeKey="/console|1|cmp_admin_secret"
            registry={registry}
          >
            {slotIds.map((slotId) => (
              <LabSlot
                key={slotId}
                slotId={slotId}
                featureId="seven-slot-composite"
                fallback={<span data-testid={`fallback-${slotId}`}>fallback</span>}
              />
            ))}
          </LabsAuthorityProvider>
        );
      });
      await flushMicrotasks();

      expect(sharedSlotLoader).toHaveBeenCalledTimes(1);
      expect(renderer!.root.findByProps({ 'data-testid': 'fallback-form.slot.4' })).toBeTruthy();
      for (const slotId of slotIds.filter((id) => id !== 'form.slot.4')) {
        expect(renderer!.root.findByProps({ 'data-testid': `active-${slotId}` })).toBeTruthy();
      }
    } finally {
      consoleErrorSpy.mockRestore();
    }
  });

  it('retires captured provider callbacks across A -> B -> A transitions so old closures cannot borrow new tokens', async () => {
    const registry = createLabRegistry([
      {
        id: 'demo-page',
        lifecycle: 'experimental',
        kind: 'page',
        nameKey: 'fixture.demo.name',
        descriptionKey: 'fixture.demo.desc',
        loadComponent: async () => ({ default: () => <div /> }),
      },
    ]);

    const fakeA1 = createFakeLabsClient([
      makeState({ id: 'demo-page', enabled: false, effective: false, revision: 1 }),
    ]);
    const fakeB = createFakeLabsClient([
      makeState({ id: 'demo-page', enabled: false, effective: false, revision: 2 }),
    ]);
    const fakeA2 = createFakeLabsClient([
      makeState({ id: 'demo-page', enabled: false, effective: false, revision: 3 }),
    ]);

    const captured: { current: LabsAuthorityContextValue | null } = { current: null };
    function CaptureAuthority({
      onAuthority,
    }: {
      onAuthority: (value: LabsAuthorityContextValue | null) => void;
    }) {
      const authority = useLabsAuthority();
      useEffect(() => {
        onAuthority(authority);
      }, [authority, onAuthority]);
      return null;
    }
    const recordAuthority = (value: LabsAuthorityContextValue | null) => {
      captured.current = value;
    };

    // Activation #1 (scope A, client A1)
    await act(async () => {
      renderer = create(
        <LabsAuthorityProvider
          client={fakeA1.client}
          credential="cmp_admin_a"
          scopeKey="/console|1|a"
          registry={registry}
        >
          <CaptureAuthority onAuthority={recordAuthority} />
        </LabsAuthorityProvider>
      );
    });
    await flushMicrotasks();

    const retiredCallbacks = captured.current!;
    expect(retiredCallbacks).toBeTruthy();

    // Activation #2 (scope B)
    await act(async () => {
      renderer!.update(
        <LabsAuthorityProvider
          client={fakeB.client}
          credential="cmp_admin_b"
          scopeKey="/console|1|b"
          registry={registry}
        >
          <CaptureAuthority onAuthority={recordAuthority} />
        </LabsAuthorityProvider>
      );
    });
    await flushMicrotasks();

    // Activation #3 (returns to scope A with new client A2)
    await act(async () => {
      renderer!.update(
        <LabsAuthorityProvider
          client={fakeA2.client}
          credential="cmp_admin_a"
          scopeKey="/console|1|a"
          registry={registry}
        >
          <CaptureAuthority onAuthority={recordAuthority} />
        </LabsAuthorityProvider>
      );
    });
    await flushMicrotasks();

    // Seed a visible conflict error on Activation #3 so we can verify retired clearMutationError cannot clear it
    fakeA2.triggerConflictOnNextToggle('demo-page');
    await act(async () => {
      await captured.current!.setFeatureEnabled('demo-page', true);
    });
    await flushMicrotasks();
    expect(useLabsStore.getState().mutationErrorById['demo-page']?.kind).toBe('conflict');

    fakeA1.get.mockClear();
    fakeA1.put.mockClear();
    fakeA2.get.mockClear();
    fakeA2.put.mockClear();

    // Invoking retired Activation #1 callbacks must perform ZERO network I/O and leave Activation #3 untouched
    const staleRes = await retiredCallbacks.setFeatureEnabled('demo-page', true);
    expect(staleRes.ok).toBe(false);
    await retiredCallbacks.refreshAll({ force: true });
    retiredCallbacks.clearMutationError('demo-page');

    expect(fakeA1.get).not.toHaveBeenCalled();
    expect(fakeA1.put).not.toHaveBeenCalled();
    expect(fakeA2.get).not.toHaveBeenCalled();
    expect(fakeA2.put).not.toHaveBeenCalled();
    expect(useLabsStore.getState().mutationErrorById['demo-page']?.kind).toBe('conflict');
  });
});
