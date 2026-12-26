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
  createLabRegistry,
  DEFAULT_LABS_REGISTRY,
  isValidLabFeatureId,
  projectEffectiveLabNavItems,
} from './registry';
import { buildLabRoutePath } from './routes';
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
  it('resolves the proxy directory deep link to its authoritative feature and stable nav ID', () => {
    const manifest = DEFAULT_LABS_REGISTRY.getPageFeatureByPath('/labs/proxy-directory');
    expect(manifest?.id).toBe('proxy_directory');
    expect(manifest?.navId).toBe('labs.proxy_directory');
    expect(DEFAULT_LABS_REGISTRY.getPageFeatureByPath('/labs/proxy_directory')).toBeUndefined();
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

    const tokenA = useLabsStore.getState().activateScope('/console|1|token-a');
    const ctx: LabsRequestContext = {
      scopeKey: '/console|1|token-a',
      sessionToken: tokenA,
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
      expect(conflictResult.error.refreshed).toBe(true);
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

    // Switching scope resets state cleanly and retires old session callbacks
    const tokenB = useLabsStore.getState().activateScope('/console|1|token-b');
    expect(useLabsStore.getState().featuresById).toEqual({});
    expect(useLabsStore.getState().status).toBe('idle');

    // Retired Session A callback cannot reclaim the store or issue network I/O
    get.mockClear();
    put.mockClear();
    const staleEnable = await useLabsStore.getState().setFeatureEnabled(ctx, 'demo-page', true);
    expect(staleEnable.ok).toBe(false);
    const staleLoad = await useLabsStore.getState().loadFeatures(ctx, { force: true });
    expect(staleLoad).toBeNull();
    expect(get).not.toHaveBeenCalled();
    expect(put).not.toHaveBeenCalled();
    expect(useLabsStore.getState().scopeKey).toBe('/console|1|token-b');

    // 401 invokes onUnauthorized and resets store
    get.mockRejectedValueOnce(new PublicApiError('authentication', 401));
    await useLabsStore.getState().loadFeatures({
      ...ctx,
      scopeKey: '/console|1|token-b',
      sessionToken: tokenB,
    });
    expect(onUnauthorized).toHaveBeenCalledTimes(1);
    expect(useLabsStore.getState().status).toBe('idle');
  });

  it('prevents stale in-flight GETs from undoing a newer disable mutation and enforces draft CAS on config updates', async () => {
    const initialEnabled = makeState({
      id: 'demo-page',
      enabled: true,
      effective: true,
      revision: 3,
    });
    const disabledState = makeState({
      id: 'demo-page',
      enabled: false,
      effective: false,
      revision: 4,
    });
    let resolveStaleList!: (value: { features: LabFeatureState[] }) => void;
    const staleListPromiseInner = new Promise<{ features: LabFeatureState[] }>((resolve) => {
      resolveStaleList = resolve;
    });
    let resolveStaleDetail!: (value: LabFeatureState) => void;
    const staleDetailPromiseInner = new Promise<LabFeatureState>((resolve) => {
      resolveStaleDetail = resolve;
    });
    let listCall = 0;

    const get = vi.fn((resource: string) => {
      if (resource === 'labs') {
        listCall += 1;
        if (listCall === 1) return Promise.resolve({ features: [initialEnabled] });
        return staleListPromiseInner;
      }
      if (resource === 'labs/demo-page') {
        return staleDetailPromiseInner;
      }
      return Promise.reject(new PublicApiError('http', 404));
    });

    const put = vi.fn(async (resource: string, body: unknown) => {
      const payload = body as {
        enabled?: boolean;
        config?: Record<string, unknown>;
        expected_revision: number;
      };
      if (resource === 'labs/demo-page/enabled') {
        expect(payload.expected_revision).toBe(3);
        return disabledState;
      }
      if (resource === 'labs/demo-page/config') {
        expect(payload.expected_revision).toBe(3);
        throw new PublicApiError(
          'http',
          409,
          undefined,
          'lab_revision_conflict',
          undefined,
          'stale draft',
          undefined,
          undefined,
          undefined,
          false,
          4
        );
      }
      throw new PublicApiError('http', 404);
    });

    const token = useLabsStore.getState().activateScope('/console|1|race-test');
    const ctx: LabsRequestContext = {
      scopeKey: '/console|1|race-test',
      sessionToken: token,
      client: {
        get: get as unknown as PublicApiClient['get'],
        post: vi.fn(),
        put: put as unknown as PublicApiClient['put'],
      },
      credential: ADMIN_CREDENTIAL,
    };

    await useLabsStore.getState().loadFeatures(ctx);
    expect(useLabsStore.getState().featuresById['demo-page']?.effective).toBe(true);

    const staleListPromise = useLabsStore.getState().loadFeatures(ctx, { force: true });
    const staleDetailPromise = useLabsStore.getState().refreshFeature(ctx, 'demo-page');

    const disableRes = await useLabsStore.getState().setFeatureEnabled(ctx, 'demo-page', false);
    expect(disableRes.ok).toBe(true);
    expect(useLabsStore.getState().featuresById['demo-page']?.effective).toBe(false);
    expect(useLabsStore.getState().featuresById['demo-page']?.revision).toBe(4);

    resolveStaleList({ features: [initialEnabled] });
    resolveStaleDetail(initialEnabled);
    await Promise.all([staleListPromise, staleDetailPromise]);

    expect(useLabsStore.getState().featuresById['demo-page']?.revision).toBe(4);
    expect(useLabsStore.getState().featuresById['demo-page']?.enabled).toBe(false);
    expect(useLabsStore.getState().featuresById['demo-page']?.effective).toBe(false);

    get.mockRejectedValueOnce(new PublicApiError('http', 503));
    const configRes = await useLabsStore
      .getState()
      .setFeatureConfig(ctx, 'demo-page', { mode: 'draft' }, 3);
    expect(configRes.ok).toBe(false);
    if (!configRes.ok) {
      expect(configRes.error.kind).toBe('conflict');
      expect(configRes.error.refreshed).toBe(false);
    }
  });

  it('prevents a late PUT response from regressing a newer GET revision and orders equal-revision detail GETs', async () => {
    const rev3Disabled = makeState({
      id: 'demo-page',
      enabled: false,
      effective: false,
      revision: 3,
      runtime_state: 'stopped',
    });
    const rev4Enabled = makeState({
      id: 'demo-page',
      enabled: true,
      effective: true,
      revision: 4,
      runtime_state: 'running',
    });
    const rev5Disabled = makeState({
      id: 'demo-page',
      enabled: false,
      effective: false,
      revision: 5,
      runtime_state: 'stopped',
    });
    const rev5Running = makeState({
      id: 'demo-page',
      enabled: false,
      effective: false,
      revision: 5,
      runtime_state: 'degraded',
    });

    let resolveLatePut!: (value: LabFeatureState) => void;
    const latePutPromiseInner = new Promise<LabFeatureState>((resolve) => {
      resolveLatePut = resolve;
    });
    let resolveOlderDetail!: (value: LabFeatureState) => void;
    const olderDetailInner = new Promise<LabFeatureState>((resolve) => {
      resolveOlderDetail = resolve;
    });
    let detailCall = 0;
    let listCall = 0;

    const get = vi.fn((resource: string) => {
      if (resource === 'labs') {
        listCall += 1;
        return Promise.resolve({ features: [listCall === 1 ? rev3Disabled : rev5Disabled] });
      }
      if (resource === 'labs/demo-page') {
        detailCall += 1;
        if (detailCall === 1) return olderDetailInner;
        return Promise.resolve(rev5Running);
      }
      return Promise.reject(new PublicApiError('http', 404));
    });
    const put = vi.fn(() => latePutPromiseInner);

    const token = useLabsStore.getState().activateScope('/console|1|monotonic-put-test');
    const ctx: LabsRequestContext = {
      scopeKey: '/console|1|monotonic-put-test',
      sessionToken: token,
      client: {
        get: get as unknown as PublicApiClient['get'],
        post: vi.fn(),
        put: put as unknown as PublicApiClient['put'],
      },
      credential: ADMIN_CREDENTIAL,
    };

    await useLabsStore.getState().loadFeatures(ctx);
    expect(useLabsStore.getState().featuresById['demo-page']?.revision).toBe(3);

    // Start PUT that commits rev 4 on backend, then stalls in transit
    const latePutPromise = useLabsStore.getState().setFeatureEnabled(ctx, 'demo-page', true);

    // Another session disables at rev 5; forced GET publishes rev 5 first
    await useLabsStore.getState().loadFeatures(ctx, { force: true });
    expect(useLabsStore.getState().featuresById['demo-page']?.revision).toBe(5);
    expect(useLabsStore.getState().featuresById['demo-page']?.enabled).toBe(false);

    // Late rev-4 PUT response arrives after rev-5 GET: must NOT regress store to rev 4
    resolveLatePut(rev4Enabled);
    await latePutPromise;
    expect(useLabsStore.getState().featuresById['demo-page']?.revision).toBe(5);
    expect(useLabsStore.getState().featuresById['demo-page']?.enabled).toBe(false);
    expect(useLabsStore.getState().featuresById['demo-page']?.effective).toBe(false);

    // Equal-revision ordering: older detail GET starts first, newer detail GET resolves first
    const olderDetailPromise = useLabsStore.getState().refreshFeature(ctx, 'demo-page');
    await useLabsStore.getState().refreshFeature(ctx, 'demo-page');
    expect(useLabsStore.getState().featuresById['demo-page']?.runtime_state).toBe('degraded');

    resolveOlderDetail(rev5Disabled);
    await olderDetailPromise;
    expect(useLabsStore.getState().featuresById['demo-page']?.runtime_state).toBe('degraded');
  });

  it('accepts a higher-revision snapshot from an earlier-issued list GET and preserves list loadError on detail GET', async () => {
    const rev4Enabled = makeState({
      id: 'demo-page',
      enabled: true,
      effective: true,
      revision: 4,
      runtime_state: 'running',
    });
    const rev5Disabled = makeState({
      id: 'demo-page',
      enabled: false,
      effective: false,
      revision: 5,
      runtime_state: 'stopped',
    });

    let resolveSlowFirstList!: (value: { features: LabFeatureState[] }) => void;
    const slowFirstListInner = new Promise<{ features: LabFeatureState[] }>((resolve) => {
      resolveSlowFirstList = resolve;
    });
    let resolveOldDetail!: (value: LabFeatureState) => void;
    const oldDetailInner = new Promise<LabFeatureState>((resolve) => {
      resolveOldDetail = resolve;
    });
    let listCall = 0;

    const get = vi.fn((resource: string) => {
      if (resource === 'labs') {
        listCall += 1;
        if (listCall === 1) return slowFirstListInner;
        if (listCall === 2) return Promise.resolve({ features: [rev4Enabled] });
        return Promise.reject(new PublicApiError('http', 503));
      }
      if (resource === 'labs/demo-page') {
        return oldDetailInner;
      }
      return Promise.reject(new PublicApiError('http', 404));
    });

    const token = useLabsStore.getState().activateScope('/console|1|list-race-test');
    const ctx: LabsRequestContext = {
      scopeKey: '/console|1|list-race-test',
      sessionToken: token,
      client: {
        get: get as unknown as PublicApiClient['get'],
        post: vi.fn(),
        put: vi.fn(),
      },
      credential: ADMIN_CREDENTIAL,
    };

    // Start two forced list GETs; #2 resolves first with rev 4, then #1 resolves later with rev 5
    const slowList1 = useLabsStore.getState().loadFeatures(ctx, { force: true });
    const fastList2 = useLabsStore.getState().loadFeatures(ctx, { force: true });

    await fastList2;
    expect(useLabsStore.getState().featuresById['demo-page']?.revision).toBe(4);
    expect(useLabsStore.getState().featuresById['demo-page']?.enabled).toBe(true);

    resolveSlowFirstList({ features: [rev5Disabled] });
    await slowList1;
    expect(useLabsStore.getState().featuresById['demo-page']?.revision).toBe(5);
    expect(useLabsStore.getState().featuresById['demo-page']?.enabled).toBe(false);
    expect(useLabsStore.getState().featuresById['demo-page']?.effective).toBe(false);

    // Now start an older detail GET, then fail a forced list refresh (503) before the detail GET settles
    const staleDetailPromise = useLabsStore.getState().refreshFeature(ctx, 'demo-page');
    await useLabsStore.getState().loadFeatures(ctx, { force: true });
    expect(useLabsStore.getState().status).toBe('error');
    expect(useLabsStore.getState().loadError?.kind).toBe('unavailable');

    // Older detail GET settles with stale rev 4: rejected AND must NOT clear status='error' / loadError
    resolveOldDetail(rev4Enabled);
    await staleDetailPromise;
    expect(useLabsStore.getState().featuresById['demo-page']?.revision).toBe(5);
    expect(useLabsStore.getState().status).toBe('error');
    expect(useLabsStore.getState().loadError?.kind).toBe('unavailable');
  });
});

describe('Labs manual feedback template sanitization', () => {
  it('strips scheme URLs (http/socks5), auth headers, and tokens and omits free-form diagnostics', () => {
    const cleaned = sanitizeFeedbackText(
      'Failed via socks5://user:pass@proxy.internal:1080 and https://secret.internal:8317/v0 with Bearer cmp_admin_1234567890abcdef and sk_live_abcdef1234567890'
    );
    expect(cleaned).not.toContain('proxy.internal');
    expect(cleaned).not.toContain('secret.internal');
    expect(cleaned).not.toContain('cmp_admin_1234567890abcdef');
    expect(cleaned).not.toContain('sk_live_abcdef1234567890');
    expect(cleaned).toContain('[redacted-url]');

    const template = buildLabFeedbackTemplate({
      featureId: 'demo-page',
      featureName: 'Demo Page',
      lifecycle: 'experimental',
      kind: 'page',
      supported: true,
      enabled: true,
      configured: false,
      effective: false,
      appVersion: '2.0.0-rc.3',
      language: 'en',
    });

    expect(template.title).toBe('[Labs] demo-page: <brief summary>');
    expect(template.body).toContain('Feature ID: `demo-page`');
    expect(template.body).toContain('Status Summary: `unconfigured`');
    expect(template.body).toContain(
      'supported=`true`, enabled=`true`, configured=`false`, effective=`false`'
    );
    expect(template.body).not.toContain('Reason:');
    expect(template.issueUrl.startsWith(`${LABS_GITHUB_ISSUES_NEW_URL}?`)).toBe(true);
  });
});
