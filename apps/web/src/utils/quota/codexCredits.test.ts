import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { AuthFileItem, CodexQuotaState } from '@/types';
import type { ApiClientRequestScope } from '@/services/api/client';
import { apiCallApi, type ApiCallResult } from '@/services/api/apiCall';
import {
  clearCodexWorkspaceBalanceCache,
  fetchCodexWorkspaceBalance,
  formatCodexCreditsBalance,
  hasDisplayableCodexCredits,
  isCodexCreditsAccountConsistent,
  parseCodexCreditsBalance,
  resolveCodexCreditsPlanScope,
  shouldFetchCodexWorkspaceBalance,
} from './codexCredits';

vi.mock('@/services/api/apiCall', () => ({
  apiCallApi: {
    request: vi.fn(),
  },
  getApiCallErrorMessage: (result: { statusCode?: number; bodyText?: string }) =>
    result.bodyText || `HTTP ${result.statusCode ?? 0}`,
}));

const mockedApiRequest = vi.mocked(apiCallApi.request);

const makeScope = (overrides: Partial<ApiClientRequestScope> = {}): ApiClientRequestScope => ({
  apiBase: 'http://127.0.0.1:18317',
  managementKey: 'test-mgmt-key',
  ...overrides,
});

const makeCodexFile = (overrides: Partial<AuthFileItem> = {}): AuthFileItem => ({
  name: 'codex-team.json',
  type: 'codex',
  auth_index: 'auth-team-1',
  account_id: 'ws-team-001',
  ...overrides,
});

const makeSuccessState = (overrides: Partial<CodexQuotaState> = {}): CodexQuotaState => ({
  status: 'success',
  windows: [],
  planType: 'team',
  creditsHasCredits: true,
  creditsUnlimited: false,
  creditsBalance: null,
  fetchedAtMs: 1_770_000_000_000,
  ...overrides,
});

describe('codexCredits parsing and formatting', () => {
  it('distinguishes zero, amount, unlimited, missing, and invalid balances', () => {
    expect(parseCodexCreditsBalance('0', false)).toEqual({ kind: 'zero', normalizedRaw: '0' });
    expect(parseCodexCreditsBalance('0.00', false)).toEqual({ kind: 'zero', normalizedRaw: '0' });
    expect(parseCodexCreditsBalance(0, false)).toEqual({ kind: 'zero', normalizedRaw: '0' });
    expect(parseCodexCreditsBalance('2347.1998200000', false)).toEqual({
      kind: 'amount',
      normalizedRaw: '2347.19982',
    });
    expect(parseCodexCreditsBalance(null, true)).toEqual({
      kind: 'unlimited',
      normalizedRaw: null,
    });
    expect(parseCodexCreditsBalance(null, false)).toEqual({
      kind: 'missing',
      normalizedRaw: null,
    });
    expect(parseCodexCreditsBalance('   ', false)).toEqual({
      kind: 'missing',
      normalizedRaw: null,
    });
    expect(parseCodexCreditsBalance('-12.5', false)).toEqual({
      kind: 'invalid',
      normalizedRaw: null,
    });
    expect(parseCodexCreditsBalance('NaN', false)).toEqual({
      kind: 'invalid',
      normalizedRaw: null,
    });
    expect(parseCodexCreditsBalance('Infinity', false)).toEqual({
      kind: 'invalid',
      normalizedRaw: null,
    });
    expect(parseCodexCreditsBalance('abc', false)).toEqual({
      kind: 'invalid',
      normalizedRaw: null,
    });
  });

  it('formats zero, decimals, high-precision strings, tiny positive amounts, huge values, and unlimited', () => {
    expect(formatCodexCreditsBalance('0', { locale: 'en-US' })).toBe('0');
    expect(formatCodexCreditsBalance('2347.1998200000', { locale: 'en-US' })).toBe('2,347.2');
    expect(formatCodexCreditsBalance('2435.8371830000', { locale: 'en-US' })).toBe('2,435.84');
    expect(formatCodexCreditsBalance('0.004', { locale: 'en-US' })).toBe('0.004');
    expect(formatCodexCreditsBalance('0.00001', { locale: 'en-US' })).toBe('<0.0001');
    expect(formatCodexCreditsBalance('0.5e0', { locale: 'en-US' })).toBe('0.5');
    expect(formatCodexCreditsBalance('0.05e2', { locale: 'en-US' })).toBe('5');
    expect(
      formatCodexCreditsBalance('99999999999999999999.99', { locale: 'en-US' })
    ).toBe('99,999,999,999,999,999,999.99');
    expect(
      formatCodexCreditsBalance(null, { unlimited: true, unlimitedLabel: '无限制' })
    ).toBe('无限制');
    expect(formatCodexCreditsBalance('not-a-number', { locale: 'en-US' })).toBeNull();
    expect(formatCodexCreditsBalance('-5', { locale: 'en-US' })).toBeNull();
  });

  it('separates displayable zero credits from free zero-balance accounts', () => {
    expect(
      hasDisplayableCodexCredits({ creditsBalance: '0', creditsHasCredits: true })
    ).toBe(true);
    expect(
      hasDisplayableCodexCredits({ creditsBalance: '0', creditsHasCredits: false })
    ).toBe(false);
    expect(
      hasDisplayableCodexCredits({ creditsBalance: null, creditsUnlimited: true })
    ).toBe(true);
    expect(
      hasDisplayableCodexCredits({ creditsBalance: '15.25', creditsHasCredits: null })
    ).toBe(true);
    expect(
      hasDisplayableCodexCredits({ creditsBalance: 'invalid', creditsHasCredits: true })
    ).toBe(false);
  });

  it('classifies workspace, personal, free, and unknown plan scopes', () => {
    expect(resolveCodexCreditsPlanScope('team')).toBe('workspace');
    expect(resolveCodexCreditsPlanScope('business')).toBe('workspace');
    expect(resolveCodexCreditsPlanScope('self_serve_business_prolite')).toBe('workspace');
    expect(resolveCodexCreditsPlanScope('self_serve_business_usage_based')).toBe('workspace');
    expect(resolveCodexCreditsPlanScope('enterprise')).toBe('workspace');
    expect(resolveCodexCreditsPlanScope('plus')).toBe('personal');
    expect(resolveCodexCreditsPlanScope('pro')).toBe('personal');
    expect(resolveCodexCreditsPlanScope('prolite')).toBe('personal');
    expect(resolveCodexCreditsPlanScope('free')).toBe('unknown');
    expect(resolveCodexCreditsPlanScope('mystery_tier')).toBe('unknown');
  });
});

describe('shouldFetchCodexWorkspaceBalance trigger matrix', () => {
  it('triggers only for verified workspace plans with has_credits=true and missing usage balance', () => {
    expect(shouldFetchCodexWorkspaceBalance(makeCodexFile(), makeSuccessState())).toBe(true);
    expect(
      shouldFetchCodexWorkspaceBalance(
        makeCodexFile(),
        makeSuccessState({ planType: 'self_serve_business_prolite' })
      )
    ).toBe(true);
    // Already has valid balance from usage API (including explicit zero) -> skip
    expect(
      shouldFetchCodexWorkspaceBalance(
        makeCodexFile(),
        makeSuccessState({ creditsBalance: '2435.84', creditsBalanceSource: 'usage_api' })
      )
    ).toBe(false);
    expect(
      shouldFetchCodexWorkspaceBalance(
        makeCodexFile(),
        makeSuccessState({ creditsBalance: '0', creditsBalanceSource: 'usage_api' })
      )
    ).toBe(false);
    // Unlimited -> skip
    expect(
      shouldFetchCodexWorkspaceBalance(
        makeCodexFile(),
        makeSuccessState({ creditsUnlimited: true, creditsBalance: null })
      )
    ).toBe(false);
    // Plus / Pro even with has_credits=true & balance=null -> skip
    expect(
      shouldFetchCodexWorkspaceBalance(
        makeCodexFile(),
        makeSuccessState({ planType: 'plus', creditsHasCredits: true, creditsBalance: null })
      )
    ).toBe(false);
    expect(
      shouldFetchCodexWorkspaceBalance(
        makeCodexFile(),
        makeSuccessState({ planType: 'pro', creditsHasCredits: true, creditsBalance: null })
      )
    ).toBe(false);
    // Free / no credits / unknown plan -> skip
    expect(
      shouldFetchCodexWorkspaceBalance(
        makeCodexFile(),
        makeSuccessState({ planType: 'free', creditsHasCredits: false, creditsBalance: null })
      )
    ).toBe(false);
    expect(
      shouldFetchCodexWorkspaceBalance(
        makeCodexFile(),
        makeSuccessState({ planType: 'team', creditsHasCredits: false, creditsBalance: null })
      )
    ).toBe(false);
    expect(
      shouldFetchCodexWorkspaceBalance(
        makeCodexFile(),
        makeSuccessState({ planType: 'unknown_plan', creditsHasCredits: true, creditsBalance: null })
      )
    ).toBe(false);
    // Missing or conflicting account_id -> skip
    expect(
      shouldFetchCodexWorkspaceBalance(
        makeCodexFile({ account_id: undefined }),
        makeSuccessState()
      )
    ).toBe(false);
    expect(
      shouldFetchCodexWorkspaceBalance(
        makeCodexFile({
          account_id: 'ws-a',
          metadata: { chatgpt_account_id: 'ws-b' },
        }),
        makeSuccessState()
      )
    ).toBe(false);
  });

  it('rejects mismatched or conflicting account identities in consistency check', () => {
    expect(
      isCodexCreditsAccountConsistent(makeCodexFile({ account_id: 'ws-a' }), 'ws-a', 'workspace')
    ).toBe(true);
    expect(
      isCodexCreditsAccountConsistent(makeCodexFile({ account_id: 'ws-b' }), 'ws-a', 'workspace')
    ).toBe(false);
    expect(
      isCodexCreditsAccountConsistent(
        makeCodexFile({ account_id: 'ws-a', metadata: { chatgpt_account_id: 'ws-b' } }),
        'ws-a',
        'workspace'
      )
    ).toBe(false);
    expect(
      isCodexCreditsAccountConsistent(makeCodexFile({ account_id: undefined }), 'ws-a', 'workspace')
    ).toBe(false);
  });
});

describe('fetchCodexWorkspaceBalance dedupe, isolation, and error handling', () => {
  beforeEach(() => {
    clearCodexWorkspaceBalanceCache();
    mockedApiRequest.mockReset();
  });

  afterEach(() => {
    clearCodexWorkspaceBalanceCache();
  });

  it('coalesces concurrent and short-window sequential reads within the same workspace and isolates different workspaces/scopes/proxies', async () => {
    let resolveFirst!: (value: ApiCallResult) => void;
    const firstResponsePromise = new Promise<ApiCallResult>((resolve) => {
      resolveFirst = resolve;
    });
    mockedApiRequest
      .mockImplementationOnce(() => firstResponsePromise)
      .mockResolvedValueOnce({
        statusCode: 200,
        hasStatusCode: true,
        header: {},
        bodyText: JSON.stringify({ balance: '100.5' }),
        body: { balance: '100.5' },
      })
      .mockResolvedValueOnce({
        statusCode: 200,
        hasStatusCode: true,
        header: {},
        bodyText: JSON.stringify({ balance: '888.00' }),
        body: { balance: '888.00' },
      })
      .mockResolvedValueOnce({
        statusCode: 200,
        hasStatusCode: true,
        header: {},
        bodyText: JSON.stringify({ balance: '777.00' }),
        body: { balance: '777.00' },
      });

    const scopeA = makeScope();
    const file1 = makeCodexFile({ name: 'member-1.json', auth_index: 'auth-1', account_id: 'ws-1' });
    const file2 = makeCodexFile({ name: 'member-2.json', auth_index: 'auth-2', account_id: 'ws-1' });
    const file3 = makeCodexFile({ name: 'member-3.json', auth_index: 'auth-3', account_id: 'ws-1' });

    const p1 = fetchCodexWorkspaceBalance(file1, scopeA);
    const p2 = fetchCodexWorkspaceBalance(file2, scopeA);

    resolveFirst({
      statusCode: 200,
      hasStatusCode: true,
      header: {},
      bodyText: JSON.stringify({ balance: '2347.1998200000' }),
      body: { balance: '2347.1998200000' },
    });

    const [r1, r2] = await Promise.all([p1, p2]);
    // Sequential read within TTL reuses cached balance + original observedAtMs
    const r3 = await fetchCodexWorkspaceBalance(file3, scopeA);

    expect(mockedApiRequest).toHaveBeenCalledTimes(1);
    expect(r1.balance).toBe('2347.19982');
    expect(r2.balance).toBe('2347.19982');
    expect(r3.balance).toBe('2347.19982');
    expect(r3.observedAtMs).toBe(r1.observedAtMs);

    // Different workspace -> separate request
    const otherWs = await fetchCodexWorkspaceBalance(
      makeCodexFile({ name: 'ws-2.json', auth_index: 'auth-4', account_id: 'ws-2' }),
      scopeA
    );
    expect(otherWs.balance).toBe('100.5');

    // Different connection scope -> separate request
    const otherScope = await fetchCodexWorkspaceBalance(
      file1,
      makeScope({ managementKey: 'other-mgmt-key' })
    );
    expect(otherScope.balance).toBe('888');

    // Different proxy_url -> separate request
    const otherProxy = await fetchCodexWorkspaceBalance(
      makeCodexFile({
        name: 'member-proxy.json',
        auth_index: 'auth-5',
        account_id: 'ws-1',
        proxy_url: 'http://127.0.0.1:7890',
      }),
      scopeA
    );
    expect(otherProxy.balance).toBe('777');
    expect(mockedApiRequest).toHaveBeenCalledTimes(4);
  });

  it('prevents 401/403 from one credential from poisoning another credential in the same workspace', async () => {
    mockedApiRequest
      .mockResolvedValueOnce({
        statusCode: 403,
        hasStatusCode: true,
        header: {},
        bodyText: 'Forbidden',
        body: null,
      })
      .mockResolvedValueOnce({
        statusCode: 200,
        hasStatusCode: true,
        header: {},
        bodyText: JSON.stringify({ balance: '420.50' }),
        body: { balance: '420.50' },
      });

    const scope = makeScope();
    const memberA = makeCodexFile({ name: 'a.json', auth_index: 'auth-a', account_id: 'ws-shared' });
    const memberB = makeCodexFile({ name: 'b.json', auth_index: 'auth-b', account_id: 'ws-shared' });

    const [resA, resB] = await Promise.all([
      fetchCodexWorkspaceBalance(memberA, scope),
      fetchCodexWorkspaceBalance(memberB, scope),
    ]);

    expect(resA.balance).toBeNull();
    expect(resA.statusCode).toBe(403);
    expect(resB.balance).toBe('420.5');
    expect(mockedApiRequest).toHaveBeenCalledTimes(2);

    // Denied credential A must NOT borrow B's cached balance on its next call;
    // it must re-verify under its own authIndex.
    mockedApiRequest.mockResolvedValueOnce({
      statusCode: 403,
      hasStatusCode: true,
      header: {},
      bodyText: 'Still Forbidden',
      body: null,
    });
    const resA2 = await fetchCodexWorkspaceBalance(memberA, scope);
    expect(resA2.balance).toBeNull();
    expect(resA2.statusCode).toBe(403);
    expect(mockedApiRequest).toHaveBeenCalledTimes(3);
  });

  it('aborts waiting consumer immediately without blocking on shared request and invalidates late fallback writes on cache clear', async () => {
    const scope = makeScope();
    let resolveShared!: (value: ApiCallResult) => void;
    const sharedPromise = new Promise<ApiCallResult>((resolve) => {
      resolveShared = resolve;
    });
    mockedApiRequest.mockImplementationOnce(() => sharedPromise);

    const controllerA = new AbortController();
    const pA = fetchCodexWorkspaceBalance(
      makeCodexFile({ auth_index: 'auth-a', account_id: 'ws-fast-abort' }),
      scope,
      { signal: controllerA.signal }
    );
    const pB = fetchCodexWorkspaceBalance(
      makeCodexFile({ auth_index: 'auth-b', account_id: 'ws-fast-abort' }),
      scope
    );

    // Abort A BEFORE sharedPromise resolves -> pA must resolve immediately
    controllerA.abort();
    const outA = await pA;
    expect(outA.aborted).toBe(true);

    // Clear cache while shared/fallback is in flight -> late resolution must NOT repopulate cache
    clearCodexWorkspaceBalanceCache();
    resolveShared({
      statusCode: 200,
      hasStatusCode: true,
      header: {},
      bodyText: JSON.stringify({ balance: '999' }),
      body: { balance: '999' },
    });
    await pB;

    mockedApiRequest.mockResolvedValueOnce({
      statusCode: 200,
      hasStatusCode: true,
      header: {},
      bodyText: JSON.stringify({ balance: '111' }),
      body: { balance: '111' },
    });
    const fresh = await fetchCodexWorkspaceBalance(
      makeCodexFile({ auth_index: 'auth-c', account_id: 'ws-fast-abort' }),
      scope
    );
    expect(fresh.balance).toBe('111');
  });

  it('aborts queued 403 fallback on cache clear and blocks late fallback cache repopulation', async () => {
    const scope = makeScope();
    let fallbackSignal: AbortSignal | undefined;
    let markFallbackStarted!: () => void;
    const fallbackStarted = new Promise<void>((resolve) => {
      markFallbackStarted = resolve;
    });
    let resolveFallback!: (value: ApiCallResult) => void;
    const fallbackPromise = new Promise<ApiCallResult>((resolve) => {
      resolveFallback = resolve;
    });

    mockedApiRequest
      .mockResolvedValueOnce({
        statusCode: 403,
        hasStatusCode: true,
        header: {},
        bodyText: 'Forbidden',
        body: null,
      })
      .mockImplementationOnce((_req, cfg) => {
        fallbackSignal = cfg?.signal as AbortSignal | undefined;
        markFallbackStarted();
        return fallbackPromise;
      });

    const memberA = makeCodexFile({ auth_index: 'auth-403-a', account_id: 'ws-403-clear' });
    const memberB = makeCodexFile({ auth_index: 'auth-403-b', account_id: 'ws-403-clear' });

    const pA = fetchCodexWorkspaceBalance(memberA, scope);
    const pB = fetchCodexWorkspaceBalance(memberB, scope);

    // Wait deterministically for memberA 403 to finish and memberB queued fallback to start
    await pA;
    await fallbackStarted;
    expect(fallbackSignal).toBeDefined();
    expect(fallbackSignal?.aborted).toBe(false);

    clearCodexWorkspaceBalanceCache();
    expect(fallbackSignal?.aborted).toBe(true);

    resolveFallback({
      statusCode: 200,
      hasStatusCode: true,
      header: {},
      bodyText: JSON.stringify({ balance: '777' }),
      body: { balance: '777' },
    });
    const outB = await pB;
    expect(outB.balance).toBeNull();

    // Subsequent call after clear must NOT see stale '777' from the invalidated fallback
    mockedApiRequest.mockResolvedValueOnce({
      statusCode: 200,
      hasStatusCode: true,
      header: {},
      bodyText: JSON.stringify({ balance: '222' }),
      body: { balance: '222' },
    });
    const afterClear = await fetchCodexWorkspaceBalance(memberB, scope);
    expect(afterClear.balance).toBe('222');
  });

  it('handles 401, 403, 429, 5xx, timeout, and abort without throwing or caching failures', async () => {
    const scope = makeScope();
    const statuses = [401, 403, 429, 500, 503];
    for (const statusCode of statuses) {
      mockedApiRequest.mockResolvedValueOnce({
        statusCode,
        hasStatusCode: true,
        header: {},
        bodyText: `error ${statusCode}`,
        body: null,
      });
      const res = await fetchCodexWorkspaceBalance(
        makeCodexFile({ account_id: `ws-${statusCode}` }),
        scope
      );
      expect(res.balance).toBeNull();
      expect(res.statusCode).toBe(statusCode);
      expect(res.error).toBeTruthy();
    }

    // Timeout error
    mockedApiRequest.mockRejectedValueOnce(new Error('timeout of 8000ms exceeded'));
    const timeoutRes = await fetchCodexWorkspaceBalance(
      makeCodexFile({ account_id: 'ws-timeout' }),
      scope
    );
    expect(timeoutRes.balance).toBeNull();
    expect(timeoutRes.error).toContain('timeout');

    // Consumer A cancels while Consumer B stays alive -> shared request completes for B
    let capturedSignal: AbortSignal | undefined;
    let resolveReq!: (value: ApiCallResult) => void;
    const cancelTestPromise = new Promise<ApiCallResult>((resolve) => {
      resolveReq = resolve;
    });
    mockedApiRequest.mockImplementationOnce((_req, cfg) => {
      capturedSignal = cfg?.signal as AbortSignal | undefined;
      return cancelTestPromise;
    });
    const controllerA = new AbortController();
    const pA = fetchCodexWorkspaceBalance(
      makeCodexFile({ auth_index: 'auth-a', account_id: 'ws-cancel' }),
      scope,
      { signal: controllerA.signal }
    );
    const pB = fetchCodexWorkspaceBalance(
      makeCodexFile({ auth_index: 'auth-b', account_id: 'ws-cancel' }),
      scope
    );
    await Promise.resolve();
    controllerA.abort();
    expect(capturedSignal?.aborted).toBe(false);
    resolveReq({
      statusCode: 200,
      hasStatusCode: true,
      header: {},
      bodyText: JSON.stringify({ balance: '55.5' }),
      body: { balance: '55.5' },
    });
    const [outA, outB] = await Promise.all([pA, pB]);
    expect(outA.aborted).toBe(true);
    expect(outB.balance).toBe('55.5');
  });

  it('bounds extra workspace balance requests across a 30-credential mixed batch refresh', async () => {
    mockedApiRequest.mockImplementation(async (req) => {
      const match = req.url.match(/accounts\/([^/]+)\/remaining_balance/);
      const accountId = match?.[1] ?? 'unknown';
      return {
        statusCode: 200,
        hasStatusCode: true,
        header: {},
        bodyText: JSON.stringify({ balance: accountId === 'ws-alpha' ? '1200.50' : '300.00' }),
        body: { balance: accountId === 'ws-alpha' ? '1200.50' : '300.00' },
      };
    });

    const scope = makeScope();
    const batch: Array<{ file: AuthFileItem; state: CodexQuotaState }> = [
      // 10 credentials in Team workspace alpha (balance missing) -> 1 request
      ...Array.from({ length: 10 }, (_, i) => ({
        file: makeCodexFile({
          name: `alpha-${i}.json`,
          auth_index: `auth-alpha-${i}`,
          account_id: 'ws-alpha',
        }),
        state: makeSuccessState({ planType: 'team', creditsHasCredits: true, creditsBalance: null }),
      })),
      // 5 credentials in Business workspace beta (balance missing) -> 1 request
      ...Array.from({ length: 5 }, (_, i) => ({
        file: makeCodexFile({
          name: `beta-${i}.json`,
          auth_index: `auth-beta-${i}`,
          account_id: 'ws-beta',
        }),
        state: makeSuccessState({
          planType: 'self_serve_business_prolite',
          creditsHasCredits: true,
          creditsBalance: null,
        }),
      })),
      // 5 credentials in Team workspace with existing usage balance -> 0 requests
      ...Array.from({ length: 5 }, (_, i) => ({
        file: makeCodexFile({
          name: `gamma-${i}.json`,
          auth_index: `auth-gamma-${i}`,
          account_id: 'ws-gamma',
        }),
        state: makeSuccessState({
          planType: 'team',
          creditsHasCredits: true,
          creditsBalance: '500',
          creditsBalanceSource: 'usage_api',
        }),
      })),
      // 5 Plus credentials with balance missing & has_credits=true -> 0 requests
      ...Array.from({ length: 5 }, (_, i) => ({
        file: makeCodexFile({
          name: `plus-${i}.json`,
          auth_index: `auth-plus-${i}`,
          account_id: `personal-${i}`,
        }),
        state: makeSuccessState({ planType: 'plus', creditsHasCredits: true, creditsBalance: null }),
      })),
      // 5 Free credentials -> 0 requests
      ...Array.from({ length: 5 }, (_, i) => ({
        file: makeCodexFile({
          name: `free-${i}.json`,
          auth_index: `auth-free-${i}`,
          account_id: `free-${i}`,
        }),
        state: makeSuccessState({ planType: 'free', creditsHasCredits: false, creditsBalance: null }),
      })),
    ];

    const results = await Promise.all(
      batch.map(async ({ file, state }) => {
        if (!shouldFetchCodexWorkspaceBalance(file, state)) return null;
        return fetchCodexWorkspaceBalance(file, scope);
      })
    );

    expect(mockedApiRequest).toHaveBeenCalledTimes(2);
    const alphaBalances = results.slice(0, 10).map((r) => r?.balance);
    const betaBalances = results.slice(10, 15).map((r) => r?.balance);
    expect(alphaBalances).toEqual(Array(10).fill('1200.5'));
    expect(betaBalances).toEqual(Array(5).fill('300'));
    expect(results.slice(15).every((r) => r === null)).toBe(true);
  });
});
