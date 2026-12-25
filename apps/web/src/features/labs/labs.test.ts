import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { TFunction } from 'i18next';
import { createPublicApiClient, PublicApiError, type FullWebCredential, type PublicApiClient } from '@/fullweb/publicApi';
import { resolveRoutingContext } from '@/fullweb/routingContext';
import {
  getLab,
  isLabsFeatureDisabledError,
  isLabsPreconditionError,
  isLabsRevisionConflictError,
  listLabs,
  setLabConfig,
  setLabEnabled,
} from './api';
import { buildLabFeedbackTemplate, LABS_GITHUB_ISSUES_NEW_URL, sanitizeFeedbackText } from './feedback';
import {
  buildLabNavId,
  buildLabRoutePath,
  createLabRegistry,
  DEFAULT_LABS_REGISTRY,
  isValidLabFeatureId,
  projectEffectiveLabNavItems,
} from './registry';
import type { LabFeatureManifest, LabFeatureState } from './types';
import { useLabsStore, type LabsRequestContext } from './useLabsStore';

const ADMIN_CREDENTIAL: FullWebCredential = { kind: 'admin', value: 'cmp_admin_test_secret' };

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

function makePageManifest(id = 'demo-page'): LabFeatureManifest {
  return {
    id,
    lifecycle: 'experimental',
    kind: 'page',
    nameKey: `fixture.${id}.name`,
    descriptionKey: `fixture.${id}.desc`,
    routePath: buildLabRoutePath(id),
    navId: buildLabNavId(id),
    loadComponent: async () => ({ default: () => null }),
  };
}

describe('Labs compile-time registry', () => {
  it('ships an empty production default registry', () => {
    expect(DEFAULT_LABS_REGISTRY.list()).toEqual([]);
    expect(DEFAULT_LABS_REGISTRY.has('proxy-directory')).toBe(false);
    expect(DEFAULT_LABS_REGISTRY.get('settings')).toBeUndefined();
  });

  it('validates feature ids, reserved settings slug, routes, nav ids, and multi-slot bindings', () => {
    expect(isValidLabFeatureId('proxy-directory')).toBe(true);
    expect(isValidLabFeatureId('feature_1')).toBe(true);
    expect(isValidLabFeatureId('BadUpper')).toBe(false);
    expect(isValidLabFeatureId('../escape')).toBe(false);
    expect(isValidLabFeatureId('')).toBe(false);

    expect(() =>
      createLabRegistry([
        {
          id: 'settings',
          lifecycle: 'experimental',
          kind: 'background',
          nameKey: 'a',
          descriptionKey: 'b',
        },
      ])
    ).toThrow(/Invalid Lab feature id/);

    expect(() =>
      createLabRegistry([
        {
          id: 'demo-page',
          lifecycle: 'experimental',
          kind: 'page',
          nameKey: 'a',
          descriptionKey: 'b',
        },
      ])
    ).toThrow(/must provide loadComponent/);

    expect(() =>
      createLabRegistry([makePageManifest('dup'), makePageManifest('dup')])
    ).toThrow(/Duplicate Lab feature id/);

    const slotLoader = async () => ({ default: () => null });
    const registry = createLabRegistry([
      {
        id: 'composite-fixture',
        lifecycle: 'beta',
        kind: 'composite',
        nameKey: 'fixture.composite.name',
        descriptionKey: 'fixture.composite.desc',
        loadComponent: async () => ({ default: () => null }),
        slots: [
          { slotId: 'form.proxy.a', loadComponent: slotLoader },
          { slotId: 'form.proxy.b', loadComponent: slotLoader },
        ],
      },
      {
        id: 'embedded-fixture',
        lifecycle: 'experimental',
        kind: 'embedded',
        nameKey: 'fixture.embedded.name',
        descriptionKey: 'fixture.embedded.desc',
        slotId: 'panel.banner',
        loadSlotComponent: slotLoader,
      },
    ]);

    expect(registry.getPageFeatureByPath('/labs/composite-fixture')?.id).toBe('composite-fixture');
    expect(registry.getPageFeatureByPath('/labs/composite-fixture/sub/tab')?.id).toBe(
      'composite-fixture'
    );
    expect(registry.resolveSlot('form.proxy.a', 'composite-fixture')?.manifest.id).toBe(
      'composite-fixture'
    );
    expect(registry.resolveSlot('form.proxy.b')?.manifest.id).toBe('composite-fixture');
    expect(registry.resolveSlot('panel.banner')?.manifest.id).toBe('embedded-fixture');
    expect(registry.resolveSlot('unknown.slot')).toBeUndefined();
  });

  it('projects sidebar items only for effective page/composite features', () => {
    const t = ((key: string, opts?: { defaultValue?: string }) =>
      opts?.defaultValue ? `${key}:${opts.defaultValue}` : key) as unknown as TFunction;

    const registry = createLabRegistry([
      makePageManifest('enabled-page'),
      makePageManifest('disabled-page'),
      makePageManifest('unsupported-page'),
      {
        id: 'embedded-only',
        lifecycle: 'experimental',
        kind: 'embedded',
        nameKey: 'fixture.emb',
        descriptionKey: 'fixture.emb.desc',
        slotId: 'slot.a',
        loadSlotComponent: async () => ({ default: () => null }),
      },
    ]);

    const projected = projectEffectiveLabNavItems(
      registry,
      {
        'enabled-page': makeState({ id: 'enabled-page', enabled: true, effective: true }),
        'disabled-page': makeState({ id: 'disabled-page', enabled: false, effective: false }),
        'unsupported-page': makeState({
          id: 'unsupported-page',
          enabled: true,
          supported: false,
          effective: false,
          reason: 'external_mode_unsupported',
        }),
        'embedded-only': makeState({
          id: 'embedded-only',
          kind: 'embedded',
          enabled: true,
          effective: true,
        }),
      },
      t
    );

    expect(projected).toHaveLength(1);
    expect(projected[0]).toMatchObject({
      id: 'labs.enabled-page',
      featureId: 'enabled-page',
      path: '/labs/enabled-page',
    });
  });
});

describe('Canonical Public API v2 Labs transport & api client', () => {
  const routingContext = resolveRoutingContext({
    state: 'verified_effective',
    verifiedEffectiveControlBasePath: '/custom-admin',
    revision: 3,
  })!;

  beforeEach(() => {
    vi.stubGlobal('window', { location: new URL('https://manager.example:18317') });
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    useLabsStore.getState().reset();
  });

  it('calls all 4 canonical Labs endpoints under custom controlBasePath with exact payloads', async () => {
    const calls: Array<{ url: string; method?: string; body?: string; auth?: string }> = [];
    const transport = vi.fn<typeof fetch>(async (input, init) => {
      const url = String(input);
      const headers = (init?.headers ?? {}) as Record<string, string>;
      calls.push({
        url,
        method: init?.method,
        body: typeof init?.body === 'string' ? init.body : undefined,
        auth: headers.Authorization,
      });

      if (url.endsWith('/api/v2/labs')) {
        return Response.json({ features: [makeState()] });
      }
      if (url.endsWith('/api/v2/labs/demo-page')) {
        return Response.json(makeState({ revision: 2 }));
      }
      if (url.endsWith('/api/v2/labs/demo-page/enabled')) {
        return Response.json(makeState({ enabled: true, effective: true, revision: 3 }));
      }
      if (url.endsWith('/api/v2/labs/demo-page/config')) {
        return Response.json(makeState({ config: { mode: 'strict' }, revision: 4 }));
      }
      return Response.json({ code: 'not_found', message: 'not found' }, { status: 404 });
    });

    const client = createPublicApiClient(() => routingContext, transport);

    const listed = await listLabs(client, ADMIN_CREDENTIAL);
    expect(listed).toHaveLength(1);

    const single = await getLab(client, ADMIN_CREDENTIAL, 'demo-page');
    expect(single.revision).toBe(2);

    const toggled = await setLabEnabled(client, ADMIN_CREDENTIAL, 'demo-page', true, 2);
    expect(toggled.effective).toBe(true);
    expect(toggled.revision).toBe(3);

    const configured = await setLabConfig(
      client,
      ADMIN_CREDENTIAL,
      'demo-page',
      { mode: 'strict' },
      3
    );
    expect(configured.config).toEqual({ mode: 'strict' });

    expect(calls).toEqual([
      {
        url: 'https://manager.example:18317/custom-admin/api/v2/labs',
        method: 'GET',
        body: undefined,
        auth: 'Bearer cmp_admin_test_secret',
      },
      {
        url: 'https://manager.example:18317/custom-admin/api/v2/labs/demo-page',
        method: 'GET',
        body: undefined,
        auth: 'Bearer cmp_admin_test_secret',
      },
      {
        url: 'https://manager.example:18317/custom-admin/api/v2/labs/demo-page/enabled',
        method: 'PUT',
        body: JSON.stringify({ enabled: true, expected_revision: 2 }),
        auth: 'Bearer cmp_admin_test_secret',
      },
      {
        url: 'https://manager.example:18317/custom-admin/api/v2/labs/demo-page/config',
        method: 'PUT',
        body: JSON.stringify({ config: { mode: 'strict' }, expected_revision: 3 }),
        auth: 'Bearer cmp_admin_test_secret',
      },
    ]);
  });

  it('parses 409 lab_revision_conflict, 409 lab_feature_disabled, and 428 precondition errors', async () => {
    const conflictTransport = vi.fn<typeof fetch>().mockResolvedValue(
      Response.json(
        {
          code: 'lab_revision_conflict',
          message: 'lab feature revision conflict',
          current_revision: 9,
        },
        { status: 409 }
      )
    );
    const conflictClient = createPublicApiClient(() => routingContext, conflictTransport);
    const conflictErr = await setLabEnabled(conflictClient, ADMIN_CREDENTIAL, 'demo-page', true, 1).catch(
      (e: unknown) => e
    );
    expect(isLabsRevisionConflictError(conflictErr)).toBe(true);
    expect((conflictErr as PublicApiError).currentRevision).toBe(9);

    const disabledTransport = vi.fn<typeof fetch>().mockResolvedValue(
      Response.json(
        {
          code: 'lab_feature_disabled',
          message: 'lab feature is not effective',
          reason: 'feature_disabled',
        },
        { status: 409 }
      )
    );
    const disabledClient = createPublicApiClient(() => routingContext, disabledTransport);
    const disabledErr = await disabledClient
      .get('labs/demo-page/items', ADMIN_CREDENTIAL)
      .catch((e: unknown) => e);
    expect(isLabsFeatureDisabledError(disabledErr)).toBe(true);
    expect((disabledErr as PublicApiError).reason).toBe('feature_disabled');

    const precondTransport = vi
      .fn<typeof fetch>()
      .mockResolvedValue(new Response(null, { status: 428 }));
    const precondClient = createPublicApiClient(() => routingContext, precondTransport);
    const precondErr = await listLabs(precondClient, ADMIN_CREDENTIAL).catch((e: unknown) => e);
    expect(isLabsPreconditionError(precondErr)).toBe(true);
  });

  it('refuses Panel Lite requests with zero network I/O', async () => {
    vi.stubGlobal('__PANEL_LITE__', true);
    const get = vi.fn();
    const put = vi.fn();
    const client: PublicApiClient = { get, post: vi.fn(), put };

    await expect(listLabs(client, ADMIN_CREDENTIAL)).rejects.toMatchObject({
      kind: 'routing_unavailable',
    });
    expect(get).not.toHaveBeenCalled();
    expect(put).not.toHaveBeenCalled();
  });
});

describe('useLabsStore authoritative state & CAS conflict recovery', () => {
  afterEach(() => {
    useLabsStore.getState().reset();
    vi.unstubAllGlobals();
  });

  it('coalesces concurrent loads, handles 409 CAS conflict by refreshing latest server state, and resets on auth change', async () => {
    let serverState = makeState({ id: 'demo-page', enabled: false, effective: false, revision: 1 });
    const onUnauthorized = vi.fn();
    const get = vi.fn(async (resource: string) => {
      if (resource === 'labs') return { features: [serverState] };
      if (resource === 'labs/demo-page') return serverState;
      throw new PublicApiError('http', 404);
    });
    const put = vi.fn(async (resource: string, body: unknown) => {
      const payload = body as { enabled?: boolean; expected_revision: number };
      if (payload.expected_revision !== serverState.revision) {
        throw new PublicApiError(
          'http',
          409,
          undefined,
          'lab_revision_conflict',
          undefined,
          'conflict',
          undefined,
          undefined,
          undefined,
          false,
          serverState.revision
        );
      }
      if (resource === 'labs/demo-page/enabled') {
        serverState = {
          ...serverState,
          enabled: Boolean(payload.enabled),
          effective: Boolean(payload.enabled),
          revision: serverState.revision + 1,
        };
        return serverState;
      }
      throw new PublicApiError('http', 404);
    });

    const ctx: LabsRequestContext = {
      scopeKey: '/console|1|token-a',
      client: {
        get: get as unknown as PublicApiClient['get'],
        post: vi.fn(),
        put: put as unknown as PublicApiClient['put'],
      },
      credential: ADMIN_CREDENTIAL,
      onUnauthorized,
    };

    const [a, b] = await Promise.all([
      useLabsStore.getState().loadFeatures(ctx),
      useLabsStore.getState().loadFeatures(ctx),
    ]);
    expect(a).toHaveLength(1);
    expect(b).toHaveLength(1);
    expect(get).toHaveBeenCalledTimes(1);

    // Simulate concurrent modification in another browser tab advancing revision 1 -> 5
    serverState = makeState({ id: 'demo-page', enabled: true, effective: true, revision: 5 });

    const conflictResult = await useLabsStore.getState().setFeatureEnabled(ctx, 'demo-page', true);
    expect(conflictResult.ok).toBe(false);
    if (!conflictResult.ok) {
      expect(conflictResult.error.kind).toBe('conflict');
      expect(conflictResult.error.currentRevision).toBe(5);
      expect(conflictResult.refreshedState?.revision).toBe(5);
    }
    // Store converged to latest authoritative revision instead of overwriting
    expect(useLabsStore.getState().featuresById['demo-page']?.revision).toBe(5);
    expect(useLabsStore.getState().featuresById['demo-page']?.enabled).toBe(true);

    // Subsequent toggle now sends expected_revision: 5 and succeeds
    const retryResult = await useLabsStore.getState().setFeatureEnabled(ctx, 'demo-page', false);
    expect(retryResult.ok).toBe(true);
    expect(useLabsStore.getState().featuresById['demo-page']?.revision).toBe(6);
    expect(useLabsStore.getState().featuresById['demo-page']?.enabled).toBe(false);

    // Switching scope resets state cleanly
    useLabsStore.getState().activateScope('/console|1|token-b');
    expect(useLabsStore.getState().featuresById).toEqual({});
    expect(useLabsStore.getState().status).toBe('idle');

    // 401 invokes onUnauthorized and resets store
    get.mockRejectedValueOnce(new PublicApiError('authentication', 401));
    await useLabsStore.getState().loadFeatures({
      ...ctx,
      scopeKey: '/console|1|token-b',
    });
    expect(onUnauthorized).toHaveBeenCalledTimes(1);
    expect(useLabsStore.getState().status).toBe('idle');
  });
});

describe('Labs manual feedback template sanitization', () => {
  it('strips URLs, auth headers, and secret-like tokens and never includes config payloads', () => {
    const cleaned = sanitizeFeedbackText(
      'Failed talking to https://user:pass@secret.internal:8317/v0 with Bearer cmp_admin_1234567890abcdef and sk_live_abcdef1234567890'
    );
    expect(cleaned).not.toContain('secret.internal');
    expect(cleaned).not.toContain('cmp_admin_1234567890abcdef');
    expect(cleaned).not.toContain('sk_live_abcdef1234567890');
    expect(cleaned).toContain('[redacted-url]');
    expect(cleaned).toContain('[redacted-auth]');
    expect(cleaned).toContain('[redacted-token]');

    const template = buildLabFeedbackTemplate({
      featureId: 'demo-page',
      featureName: 'Demo Page',
      lifecycle: 'experimental',
      kind: 'page',
      supported: true,
      enabled: true,
      configured: false,
      effective: false,
      reason: 'Missing upstream config at https://internal.local/api',
      appVersion: '2.0.0-rc.3',
      language: 'en',
    });

    expect(template.title).toBe('[Labs] demo-page: <brief summary>');
    expect(template.body).toContain('Feature ID: `demo-page`');
    expect(template.body).toContain('supported=`true`, enabled=`true`, configured=`false`, effective=`false`');
    expect(template.body).not.toContain('internal.local');
    expect(template.issueUrl.startsWith(`${LABS_GITHUB_ISSUES_NEW_URL}?`)).toBe(true);
  });
});
