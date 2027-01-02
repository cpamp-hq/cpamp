import type { TFunction } from 'i18next';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import type { AuthFileItem, CodexQuotaState } from '@/types';
import { fetchClaudeQuota, fetchCodexQuota, fetchCodexWorkspaceBalance } from '@/utils/quota';
import type { CodexQuotaData } from '@/utils/quota/providerRequests';
import { getQuotaCredentialStoreKey } from '@/utils/quota/credentialScope';
import { useQuotaStore } from '@/stores/useQuotaStore';
import { CLAUDE_CONFIG, CODEX_CONFIG, type QuotaConfig } from './quotaConfigs';
import { refreshQuotaWithConfig, type QuotaSetter } from './quotaRefresh';

vi.mock('@/utils/quota', async (importOriginal) => {
  const actual = await importOriginal<typeof import('@/utils/quota')>();
  return {
    ...actual,
    fetchClaudeQuota: vi.fn(),
    fetchCodexQuota: vi.fn(),
    fetchCodexWorkspaceBalance: vi.fn(),
  };
});

const t = ((key: string) => key) as TFunction;

const codexFile = {
  name: 'codex.json',
  type: 'codex',
  provider: 'codex',
  authIndex: '1',
} as AuthFileItem;

const claudeFile = {
  name: 'claude.json',
  type: 'claude',
  provider: 'claude',
  authIndex: '1',
} as AuthFileItem;

const codexData = (usedPercent: number) => ({
  planType: 'plus',
  windows: [
    {
      id: 'weekly',
      label: 'Weekly',
      usedPercent,
      resetLabel: 'tomorrow',
      observedAtMs: 1_000,
    },
  ],
  observedAtMs: 1_000,
  quotaInventoryObserved: true,
  subscriptionActiveUntil: null,
  rateLimitResetCreditsAvailableCount: null,
  rateLimitResetCredits: [],
  rateLimitResetCreditsError: null,
});

const claudeData = {
  quotaInventoryObserved: true,
  windows: [
    {
      id: 'five-hour',
      label: '5-hour',
      usedPercent: 25,
      resetLabel: 'tomorrow',
    },
  ],
  planType: 'plan_pro',
};

const runRefresh = <TState, TData>(
  config: QuotaConfig<TState, TData>,
  file: AuthFileItem,
  setQuota: QuotaSetter<TState>,
  currentState?: TState,
  isCurrent = () => true
) =>
  refreshQuotaWithConfig({
    config,
    file,
    setQuota,
    t,
    isCurrent,
    currentState,
  });

const deferred = <T>() => {
  let resolve!: (value: T) => void;
  const promise = new Promise<T>((nextResolve) => {
    resolve = nextResolve;
  });
  return { promise, resolve };
};

describe('refreshQuotaWithConfig', () => {
  beforeEach(() => {
    useQuotaStore.getState().clearQuotaCache();
    vi.mocked(fetchClaudeQuota).mockReset();
    vi.mocked(fetchCodexQuota).mockReset();
    vi.mocked(fetchCodexWorkspaceBalance).mockReset();
  });

  it('merges count-only refresh with details added to the scoped cache while the request was in flight', async () => {
    const request = deferred<CodexQuotaData>();
    vi.mocked(fetchCodexQuota).mockReturnValueOnce(request.promise);
    const initial: CodexQuotaState = {
      ...CODEX_CONFIG.buildSuccessState(codexData(20), codexFile),
      rateLimitResetCreditsAvailableCount: 2,
      resetCreditsCountEvidenceAtMs: 1_000,
    };
    const storeKey = getQuotaCredentialStoreKey(codexFile);
    useQuotaStore.getState().setCodexQuota({ [storeKey]: initial });
    const refresh = runRefresh(CODEX_CONFIG, codexFile, useQuotaStore.getState().setCodexQuota, initial);
    const credit = { id: 'recent', status: 'available', grantedAt: '', expiresAt: '2026-10-13' };
    useQuotaStore.getState().setCodexQuota({
      [storeKey]: {
        ...initial,
        rateLimitResetCredits: [credit],
        resetCreditsDetailEvidenceAtMs: 1_500,
      },
    });
    request.resolve({
      ...codexData(30),
      observedAtMs: 2_000,
      rateLimitResetCreditsAvailableCount: 2,
      rateLimitResetCreditsError: 'Detail timeout',
      resetCreditsCountEvidenceAtMs: 2_000,
      resetCreditsDetailEvidenceAtMs: null,
    });
    const result = await refresh;
    expect(result?.state).toMatchObject({
      rateLimitResetCreditsAvailableCount: 2,
      resetCreditsCountEvidenceAtMs: 2_000,
      rateLimitResetCredits: [credit],
      resetCreditsDetailEvidenceAtMs: 1_500,
      rateLimitResetCreditsError: 'Detail timeout',
    });
    expect(useQuotaStore.getState().codexQuota[storeKey]).toEqual(result?.state);
  });

  it('writes the Provider state once to the shared Codex store for all consumers', async () => {
    vi.mocked(fetchCodexQuota).mockResolvedValue(codexData(20));

    const result = await runRefresh(
      CODEX_CONFIG,
      codexFile,
      useQuotaStore.getState().setCodexQuota
    );

    expect(fetchCodexQuota).toHaveBeenCalledTimes(1);
    expect(result).toMatchObject({ status: 'success', data: codexData(20) });
    const storeKey = getQuotaCredentialStoreKey(codexFile);
    expect(useQuotaStore.getState().codexQuota[storeKey]).toBe(result?.state);
    expect(useQuotaStore.getState().codexQuota[storeKey]).toMatchObject({
      status: 'success',
      authFileKey: storeKey,
      windows: [{ id: 'weekly', usedPercent: 20 }],
    });
  });

  it('preserves an existing Claude payload while recording a failed shared refresh', async () => {
    const previousState = CLAUDE_CONFIG.buildSuccessState(claudeData, claudeFile);
    const storeKey = getQuotaCredentialStoreKey(claudeFile);
    useQuotaStore.getState().setClaudeQuota({ [storeKey]: previousState });
    vi.mocked(fetchClaudeQuota).mockRejectedValue(
      Object.assign(new Error('temporary upstream failure'), { status: 503 })
    );

    const result = await runRefresh(
      CLAUDE_CONFIG,
      claudeFile,
      useQuotaStore.getState().setClaudeQuota,
      previousState
    );
    const state = useQuotaStore.getState().claudeQuota[storeKey];

    expect(fetchClaudeQuota).toHaveBeenCalledTimes(1);
    expect(result).toMatchObject({ status: 'error', error: 'temporary upstream failure' });
    expect(state).toMatchObject({
      status: 'error',
      error: 'temporary upstream failure',
      errorStatus: 503,
      windows: previousState.windows,
      fetchedAtMs: previousState.fetchedAtMs,
    });
  });

  it('does not commit a response after the request becomes stale', async () => {
    let current = true;
    vi.mocked(fetchCodexQuota).mockResolvedValue(codexData(40));

    const resultPromise = runRefresh(
      CODEX_CONFIG,
      codexFile,
      useQuotaStore.getState().setCodexQuota,
      undefined,
      () => current
    );
    current = false;
    const result = await resultPromise;

    expect(result).toBeNull();
    expect(useQuotaStore.getState().codexQuota).toMatchObject({
      [getQuotaCredentialStoreKey(codexFile)]: { status: 'loading' },
    });
  });

  it('does not commit a response from an invalidated cache generation', async () => {
    const response = deferred<ReturnType<typeof codexData>>();
    vi.mocked(fetchCodexQuota).mockReturnValue(response.promise);

    const resultPromise = runRefresh(
      CODEX_CONFIG,
      codexFile,
      useQuotaStore.getState().setCodexQuota
    );
    useQuotaStore.getState().activateQuotaCacheScope('new-connection');
    response.resolve(codexData(60));
    const result = await resultPromise;

    expect(result).toBeNull();
    expect(useQuotaStore.getState().codexQuota).toEqual({});
  });

  it('keeps the later same-credential refresh when the earlier response arrives last', async () => {
    const first = deferred<ReturnType<typeof codexData>>();
    const second = deferred<ReturnType<typeof codexData>>();
    vi.mocked(fetchCodexQuota)
      .mockReturnValueOnce(first.promise)
      .mockReturnValueOnce(second.promise);

    const firstPromise = runRefresh(
      CODEX_CONFIG,
      codexFile,
      useQuotaStore.getState().setCodexQuota
    );
    const secondPromise = runRefresh(
      CODEX_CONFIG,
      codexFile,
      useQuotaStore.getState().setCodexQuota
    );

    second.resolve(codexData(50));
    const secondResult = await secondPromise;
    expect(secondResult).toMatchObject({ status: 'success' });
    expect(
      useQuotaStore.getState().codexQuota[getQuotaCredentialStoreKey(codexFile)]
    ).toMatchObject({
      windows: [{ usedPercent: 50 }],
    });

    first.resolve(codexData(40));
    const firstResult = await firstPromise;

    expect(firstResult).toBeNull();
    expect(
      useQuotaStore.getState().codexQuota[getQuotaCredentialStoreKey(codexFile)]
    ).toMatchObject({
      windows: [{ usedPercent: 50 }],
    });
  });

  it('does not supersede a refresh for a different credential', async () => {
    const firstFile = { ...codexFile, name: 'shared.json', authIndex: '1' };
    const secondFile = { ...codexFile, name: 'shared.json', authIndex: '2' };
    const first = deferred<ReturnType<typeof codexData>>();
    const second = deferred<ReturnType<typeof codexData>>();
    vi.mocked(fetchCodexQuota)
      .mockReturnValueOnce(first.promise)
      .mockReturnValueOnce(second.promise);

    const firstPromise = runRefresh(
      CODEX_CONFIG,
      firstFile,
      useQuotaStore.getState().setCodexQuota
    );
    const secondPromise = runRefresh(
      CODEX_CONFIG,
      secondFile,
      useQuotaStore.getState().setCodexQuota
    );

    second.resolve(codexData(50));
    first.resolve(codexData(40));
    const [firstResult, secondResult] = await Promise.all([firstPromise, secondPromise]);

    expect(firstResult).toMatchObject({ status: 'success' });
    expect(secondResult).toMatchObject({ status: 'success' });
    expect(useQuotaStore.getState().codexQuota).toMatchObject({
      [getQuotaCredentialStoreKey(firstFile)]: { windows: [{ usedPercent: 40 }] },
      [getQuotaCredentialStoreKey(secondFile)]: { windows: [{ usedPercent: 50 }] },
    });
  });

  it('does not supersede a refresh for a different Provider', async () => {
    const codexProviderFile = { ...codexFile, name: 'shared.json' };
    const claudeProviderFile = {
      ...claudeFile,
      name: 'shared.json',
      authIndex: '1',
    };
    const codexRequest = deferred<ReturnType<typeof codexData>>();
    const claudeRequest = deferred<typeof claudeData>();
    vi.mocked(fetchCodexQuota).mockReturnValueOnce(codexRequest.promise);
    vi.mocked(fetchClaudeQuota).mockReturnValueOnce(claudeRequest.promise);

    const codexPromise = runRefresh(
      CODEX_CONFIG,
      codexProviderFile,
      useQuotaStore.getState().setCodexQuota
    );
    const claudePromise = runRefresh(
      CLAUDE_CONFIG,
      claudeProviderFile,
      useQuotaStore.getState().setClaudeQuota
    );

    claudeRequest.resolve(claudeData);
    codexRequest.resolve(codexData(50));
    const [codexResult, claudeResult] = await Promise.all([codexPromise, claudePromise]);

    expect(codexResult).toMatchObject({ status: 'success' });
    expect(claudeResult).toMatchObject({ status: 'success' });
    expect(
      useQuotaStore.getState().codexQuota[getQuotaCredentialStoreKey(codexProviderFile)]
    ).toMatchObject({
      status: 'success',
    });
    expect(
      useQuotaStore.getState().claudeQuota[getQuotaCredentialStoreKey(claudeProviderFile)]
    ).toMatchObject({
      status: 'success',
    });
  });

  it('exposes errorStatus on QuotaRefreshResult when fetchQuota rejects with status code', async () => {
    const errorWithStatus = Object.assign(new Error('Rate limit exceeded'), { status: 429 });
    vi.mocked(fetchCodexQuota).mockRejectedValueOnce(errorWithStatus);

    const result = await runRefresh(
      CODEX_CONFIG,
      codexFile,
      useQuotaStore.getState().setCodexQuota
    );

    expect(result).toMatchObject({
      status: 'error',
      error: 'Rate limit exceeded',
      errorStatus: 429,
    });
  });

  it('publishes Codex cycle windows immediately without waiting for optional workspace balance enrichment and blocks stale writes', async () => {
    const teamFile: AuthFileItem = {
      name: 'codex-team.json',
      type: 'codex',
      provider: 'codex',
      authIndex: '10',
      account_id: 'ws-team-nonblocking',
    };
    const storeKey = getQuotaCredentialStoreKey(teamFile);
    const pendingBalance = deferred<{
      balance: string | null;
      observedAtMs: number | null;
      accountId: string | null;
      error: string | null;
    }>();

    vi.mocked(fetchCodexQuota).mockResolvedValueOnce({
      ...codexData(35),
      planType: 'team',
      creditsHasCredits: true,
      creditsUnlimited: false,
      creditsBalance: null,
    });
    vi.mocked(fetchCodexWorkspaceBalance).mockImplementationOnce(() => pendingBalance.promise);

    const result = await runRefresh(
      CODEX_CONFIG,
      teamFile,
      useQuotaStore.getState().setCodexQuota
    );

    // Cycle windows are already published while workspace balance fetch is still pending
    expect(result).toMatchObject({ status: 'success' });
    expect(useQuotaStore.getState().codexQuota[storeKey]).toMatchObject({
      status: 'success',
      planType: 'team',
      creditsBalance: null,
    });
    expect(useQuotaStore.getState().codexQuota[storeKey]?.windows).toHaveLength(1);

    pendingBalance.resolve({
      balance: '1888.5',
      observedAtMs: 2_000,
      accountId: 'ws-team-nonblocking',
      error: null,
    });
    await Promise.resolve();
    await Promise.resolve();

    expect(useQuotaStore.getState().codexQuota[storeKey]).toMatchObject({
      status: 'success',
      creditsBalance: '1888.5',
      creditsBalanceScope: 'workspace',
      creditsBalanceSource: 'workspace_balance_api',
      creditsBalanceObservedAtMs: 2_000,
      creditsBalanceAccountId: 'ws-team-nonblocking',
    });

    // If a newer refresh replaces the state before an older workspace balance resolves,
    // the stale balance must not overwrite the newer state.
    const staleBalance = deferred<{
      balance: string | null;
      observedAtMs: number | null;
      accountId: string | null;
      error: string | null;
    }>();
    vi.mocked(fetchCodexQuota)
      .mockResolvedValueOnce({
        ...codexData(40),
        planType: 'team',
        observedAtMs: 3_000,
        creditsHasCredits: true,
        creditsUnlimited: false,
        creditsBalance: null,
      })
      .mockResolvedValueOnce({
        ...codexData(45),
        planType: 'team',
        observedAtMs: 4_000,
        creditsHasCredits: false,
        creditsUnlimited: false,
        creditsBalance: null,
      });
    vi.mocked(fetchCodexWorkspaceBalance).mockImplementationOnce(() => staleBalance.promise);

    await runRefresh(CODEX_CONFIG, teamFile, useQuotaStore.getState().setCodexQuota);
    await runRefresh(CODEX_CONFIG, teamFile, useQuotaStore.getState().setCodexQuota);

    staleBalance.resolve({
      balance: '9999',
      observedAtMs: 3_500,
      accountId: 'ws-team-nonblocking',
      error: null,
    });
    await Promise.resolve();
    await Promise.resolve();

    expect(useQuotaStore.getState().codexQuota[storeKey]).toMatchObject({
      status: 'success',
      creditsHasCredits: false,
      creditsBalance: null,
    });
  });

  it('strips live-only Codex credit balances from persisted browser cache so reload never shows stale or blank cards', () => {
    const teamFile: AuthFileItem = {
      name: 'codex-persist.json',
      type: 'codex',
      provider: 'codex',
      authIndex: '99',
      account_id: 'ws-persist',
    };
    const storeKey = getQuotaCredentialStoreKey(teamFile);
    useQuotaStore.getState().setCodexQuota({
      [storeKey]: {
        status: 'success',
        authFileKey: storeKey,
        authFileName: teamFile.name,
        authIndex: '99',
        authFileIdentityVerified: true,
        planType: 'team',
        windows: [{ id: 'five-hour', label: '5H', usedPercent: 25, resetLabel: '3h' }],
        creditsHasCredits: true,
        creditsBalance: '2347.2',
        creditsBalanceScope: 'workspace',
        creditsBalanceSource: 'workspace_balance_api',
        creditsBalanceObservedAtMs: 1_770_000_000_000,
        creditsBalanceAccountId: 'ws-persist',
      },
    });
    const persistOptions = useQuotaStore.persist.getOptions();
    const partialized = persistOptions.partialize?.(useQuotaStore.getState()) as
      | { codexQuota?: Record<string, CodexQuotaState> }
      | undefined;
    const saved = partialized?.codexQuota?.[storeKey];
    expect(saved?.windows).toHaveLength(1);
    expect(saved?.creditsHasCredits).toBeUndefined();
    expect(saved?.creditsUnlimited).toBeUndefined();
    expect(saved?.creditsBalance).toBeUndefined();
    expect(saved?.creditsBalanceSource).toBeUndefined();
    expect(saved?.creditsBalanceObservedAtMs).toBeUndefined();

    // Hydrating legacy persisted state that still carried creditsUnlimited=true
    // must strip it via merge so no unbound Unlimited card resurfaces on reload.
    const merged = persistOptions.merge?.(
      {
        codexQuota: {
          [storeKey]: {
            status: 'success',
            authFileKey: storeKey,
            authFileName: teamFile.name,
            authIndex: '99',
            authFileIdentityVerified: true,
            planType: 'team',
            windows: [{ id: 'five-hour', label: '5H', usedPercent: 25, resetLabel: '3h' }],
            creditsHasCredits: true,
            creditsUnlimited: true,
            creditsBalance: null,
          },
        },
      },
      useQuotaStore.getState()
    );
    expect(merged?.codexQuota?.[storeKey]?.creditsUnlimited).toBeUndefined();
    expect(merged?.codexQuota?.[storeKey]?.creditsHasCredits).toBeUndefined();
  });
});
