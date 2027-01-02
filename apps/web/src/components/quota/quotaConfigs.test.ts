import type { TFunction } from 'i18next';
import { describe, expect, it } from 'vitest';
import type { CodexQuotaState } from '@/types';
import { buildCodexQuotaWindowInfos, CODEX_SPARK_MODEL_ID } from '@/utils/quota/codexQuota';
import { shouldFetchCodexWorkspaceBalance } from '@/utils/quota/codexCredits';
import { AntigravityValidationError } from '@/utils/antigravityErrorLinks';
import {
  ANTIGRAVITY_CONFIG,
  buildObservedCodexQuotaState,
  buildQuotaFailureState,
  CLAUDE_CONFIG,
  CODEX_CONFIG,
  CODEX_SUMMARY_CONFIG,
  getCodexQuotaStoreKey,
  KIMI_CONFIG,
  getSortedCodexResetCreditExpiries,
  resolveQuotaDisplayState,
  XAI_CONFIG,
} from './quotaConfigs';

describe('getCodexQuotaStoreKey', () => {
  it('preserves indexed keys and separates same-file rows without auth indexes', () => {
    expect(
      getCodexQuotaStoreKey({
        name: 'shared.json',
        type: 'codex',
        authIndex: 'auth-1',
      })
    ).toBe('shared.json::auth-1');

    const first = getCodexQuotaStoreKey({
      id: 'runtime-1',
      name: 'shared.json',
      type: 'codex',
      account_id: 'account-1',
    });
    const second = getCodexQuotaStoreKey({
      id: 'runtime-2',
      name: 'shared.json',
      type: 'codex',
      account: 'second@example.com',
    });

    expect(first).not.toBe(second);
  });

  it('uses the same credential identity contract for every quota provider', () => {
    const file = {
      name: 'shared.json',
      provider: 'claude',
      authIndex: 'auth-1',
    };
    const configs = [CLAUDE_CONFIG, ANTIGRAVITY_CONFIG, CODEX_CONFIG, KIMI_CONFIG, XAI_CONFIG];

    configs.forEach((config) => {
      expect(config.getStoreKey?.(file)).toBe('shared.json::auth-1');
      expect(config.buildLoadingState(file)).toMatchObject({
        authFileKey: 'shared.json::auth-1',
        authFileName: 'shared.json',
        authIndex: 'auth-1',
        authFileIdentityVerified: true,
      });
    });
  });

  it('populates resetCreditsEvidenceAtMs from fetched data in buildSuccessState', () => {
    const successState = CODEX_CONFIG.buildSuccessState(
      {
        planType: 'plus',
        windows: [],
        observedAtMs: 1_000,
        quotaInventoryObserved: true,
        subscriptionActiveUntil: null,
        rateLimitResetCreditsAvailableCount: 2,
        rateLimitResetCredits: [],
        rateLimitResetCreditsError: null,
        resetCreditsEvidenceAtMs: 1_500,
      },
      { name: 'codex.json', type: 'codex', authIndex: 'auth-1' }
    );

    expect(successState.resetCreditsEvidenceAtMs).toBe(1_500);
    expect(successState.rateLimitResetCreditsAvailableCount).toBe(2);
    expect(successState.fetchedAtMs).toBe(1_000);
  });

  describe('full refresh state regression with count-only reset evidence', () => {
    const file = { name: 'codex.json', type: 'codex', authIndex: 'auth-1' };
    const creditA = { id: 'A', status: 'available', grantedAt: '', expiresAt: '2026-10-01' };
    const creditB = { id: 'B', status: 'available', grantedAt: '', expiresAt: '2026-10-02' };

    it('preserves trusted details and old detail timestamp when full refresh receives same count without credits', () => {
      const currentState: CodexQuotaState = {
        status: 'success',
        windows: [],
        rateLimitResetCreditsAvailableCount: 2,
        rateLimitResetCredits: [creditA, creditB],
        rateLimitResetCreditsError: null,
        resetCreditsCountEvidenceAtMs: 1_000,
        resetCreditsDetailEvidenceAtMs: 1_000,
        resetCreditsDetailStale: false,
      };

      const incomingData = {
        planType: 'plus',
        windows: [],
        quotaInventoryObserved: true,
        subscriptionActiveUntil: null,
        rateLimitResetCreditsAvailableCount: 2,
        rateLimitResetCredits: [],
        rateLimitResetCreditsError: null,
        resetCreditsEvidenceAtMs: 2_000,
        resetCreditsCountEvidenceAtMs: 2_000,
        resetCreditsDetailEvidenceAtMs: null,
        observedAtMs: 2_000,
      };

      const nextState = CODEX_CONFIG.buildSuccessState(incomingData, file, currentState);

      expect(nextState.rateLimitResetCreditsAvailableCount).toBe(2);
      expect(nextState.resetCreditsCountEvidenceAtMs).toBe(2_000);
      expect(nextState.rateLimitResetCredits).toEqual([creditA, creditB]);
      expect(nextState.resetCreditsDetailEvidenceAtMs).toBe(1_000);
      expect(nextState.resetCreditsDetailStale).toBe(false);
    });

    it('marks detail stale and clears display credits when full refresh receives changed count without credits', () => {
      const currentState: CodexQuotaState = {
        status: 'success',
        windows: [],
        rateLimitResetCreditsAvailableCount: 2,
        rateLimitResetCredits: [creditA, creditB],
        rateLimitResetCreditsError: null,
        resetCreditsCountEvidenceAtMs: 1_000,
        resetCreditsDetailEvidenceAtMs: 1_000,
        resetCreditsDetailStale: false,
      };

      const incomingData = {
        planType: 'plus',
        windows: [],
        quotaInventoryObserved: true,
        subscriptionActiveUntil: null,
        rateLimitResetCreditsAvailableCount: 1,
        rateLimitResetCredits: [],
        rateLimitResetCreditsError: null,
        resetCreditsEvidenceAtMs: 2_000,
        resetCreditsCountEvidenceAtMs: 2_000,
        resetCreditsDetailEvidenceAtMs: null,
        observedAtMs: 2_000,
      };

      const nextState = CODEX_CONFIG.buildSuccessState(incomingData, file, currentState);

      expect(nextState.rateLimitResetCreditsAvailableCount).toBe(1);
      expect(nextState.resetCreditsCountEvidenceAtMs).toBe(2_000);
      expect(nextState.rateLimitResetCredits).toEqual([]);
      expect(nextState.resetCreditsDetailEvidenceAtMs).toBe(1_000);
      expect(nextState.resetCreditsDetailStale).toBe(true);
    });

    it('clears displayed credits but preserves historical detail evidence when a newer dedicated count-only observation reports zero', () => {
      const currentState: CodexQuotaState = {
        status: 'success',
        windows: [],
        rateLimitResetCreditsAvailableCount: 2,
        rateLimitResetCredits: [creditA, creditB],
        rateLimitResetCreditsError: null,
        resetCreditsCountEvidenceAtMs: 1_000,
        resetCreditsDetailEvidenceAtMs: 1_000,
        resetCreditsDetailStale: false,
      };

      const incomingData = {
        planType: 'plus',
        windows: [],
        quotaInventoryObserved: true,
        subscriptionActiveUntil: null,
        rateLimitResetCreditsAvailableCount: 0,
        rateLimitResetCredits: [],
        rateLimitResetCreditsError: null,
        resetCreditsEvidenceAtMs: 2_000,
        resetCreditsCountEvidenceAtMs: 2_000,
        resetCreditsDetailEvidenceAtMs: null,
        observedAtMs: 2_000,
      };

      const nextState = CODEX_CONFIG.buildSuccessState(incomingData, file, currentState);

      expect(nextState.rateLimitResetCreditsAvailableCount).toBe(0);
      expect(nextState.resetCreditsCountEvidenceAtMs).toBe(2_000);
      expect(nextState.rateLimitResetCredits).toEqual([]);
      expect(nextState.resetCreditsDetailEvidenceAtMs).toBe(1_000);
      expect(nextState.resetCreditsDetailStale).toBe(false);
    });

    it('authoritatively clears conflicting credits when full detail receives available_count=0 with credits', () => {
      const currentState: CodexQuotaState = {
        status: 'success',
        windows: [],
        rateLimitResetCreditsAvailableCount: 1,
        rateLimitResetCredits: [creditA],
        rateLimitResetCreditsError: null,
        resetCreditsCountEvidenceAtMs: 1_000,
        resetCreditsDetailEvidenceAtMs: 1_000,
        resetCreditsDetailStale: false,
      };

      const incomingData = {
        planType: 'plus',
        windows: [],
        quotaInventoryObserved: true,
        subscriptionActiveUntil: null,
        rateLimitResetCreditsAvailableCount: 0,
        rateLimitResetCredits: [creditA],
        rateLimitResetCreditsError: null,
        resetCreditsEvidenceAtMs: 2_000,
        resetCreditsCountEvidenceAtMs: 2_000,
        resetCreditsDetailEvidenceAtMs: 2_000,
        observedAtMs: 2_000,
      };

      const nextState = CODEX_CONFIG.buildSuccessState(incomingData, file, currentState);

      expect(nextState.rateLimitResetCreditsAvailableCount).toBe(0);
      expect(nextState.resetCreditsCountEvidenceAtMs).toBe(2_000);
      expect(nextState.rateLimitResetCredits).toEqual([]);
      expect(nextState.resetCreditsDetailEvidenceAtMs).toBe(2_000);
      expect(nextState.resetCreditsDetailStale).toBe(false);
    });
  });
});

type TestQuotaState = {
  status: 'idle' | 'loading' | 'success' | 'error';
  errorStatus?: number;
  fetchedAtMs?: number;
  observedAtMs?: number;
  observedFromUsageHeaders?: boolean;
  windows?: unknown[];
};

type FailureTestState = {
  status: 'success' | 'error';
  fetchedAtMs?: number;
  windows?: Array<{ id: string; usedPercent: number }>;
  error?: string;
  lastError?: string;
  errorStatus?: number;
  failedAtMs?: number;
};

describe('buildQuotaFailureState', () => {
  it('lets providers preserve the last successful quota while recording refresh failure', () => {
    const activeState: FailureTestState = {
      status: 'success' as const,
      fetchedAtMs: 1_000,
      windows: [{ id: 'weekly', usedPercent: 25 }],
    };
    const result = buildQuotaFailureState<FailureTestState, unknown>(
      {
        buildErrorState: (message: string, status?: number) => ({
          status: 'error' as const,
          error: message,
          errorStatus: status,
        }),
        buildFailureState: (message, status, _file, previous, failedAtMs) => ({
          ...previous,
          status: 'success' as const,
          lastError: message,
          errorStatus: status,
          failedAtMs,
        }),
      },
      'temporary failure',
      503,
      { name: 'codex.json', type: 'codex' },
      activeState,
      2_000
    );

    expect(result).toEqual({
      ...activeState,
      lastError: 'temporary failure',
      errorStatus: 503,
      failedAtMs: 2_000,
    });
  });
});

describe('getSortedCodexResetCreditExpiries', () => {
  it('filters expired or invalid reset credits and sorts by expiry time', () => {
    const expiries = getSortedCodexResetCreditExpiries(
      [
        {
          id: 'late',
          status: 'available',
          grantedAt: '2026-06-29T00:00:00Z',
          expiresAt: '2026-07-19T00:42:09Z',
        },
        {
          id: 'expired',
          status: 'available',
          grantedAt: '2026-06-29T00:00:00Z',
          expiresAt: '2026-07-17T08:31:33Z',
        },
        {
          id: 'invalid',
          status: 'available',
          grantedAt: '2026-06-29T00:00:00Z',
          expiresAt: 'not-a-date',
        },
        {
          id: 'early',
          status: 'available',
          grantedAt: '2026-06-29T00:00:00Z',
          expiresAt: '2026-07-18T08:31:33Z',
        },
      ],
      new Date('2026-07-18T00:00:00Z').getTime()
    );

    expect(expiries.map((item) => item.id)).toEqual(['early', 'late']);
    expect(expiries.map((item) => item.expiresAtMs)).toEqual([
      new Date('2026-07-18T08:31:33Z').getTime(),
      new Date('2026-07-19T00:42:09Z').getTime(),
    ]);
  });

  it('rejects missing/empty ids without fabricating index, breaks ties by grantedAt then code-point id, and preserves metadata', () => {
    const nowMs = new Date('2026-07-18T00:00:00Z').getTime();
    const expiries = getSortedCodexResetCreditExpiries(
      [
        {
          id: '',
          status: 'available',
          grantedAt: '2026-06-01T00:00:00Z',
          expiresAt: '2026-07-19T00:00:00Z',
        },
        {
          id: 'cr_b',
          resetType: 'codex_rate_limits',
          status: 'available',
          grantedAt: '2026-06-10T00:00:00Z',
          expiresAt: '2026-07-20T00:00:00Z',
          title: 'Card B',
          description: 'Desc B',
        },
        {
          id: 'cr_A',
          resetType: 'codex_rate_limits',
          status: 'available',
          grantedAt: '2026-06-10T00:00:00Z',
          expiresAt: '2026-07-20T00:00:00Z',
          title: 'Card A',
        },
        {
          id: 'cr_no_grant',
          resetType: 'codex_rate_limits',
          status: 'available',
          grantedAt: '',
          expiresAt: '2026-07-20T00:00:00Z',
        },
        {
          id: 'cr_earlier_grant',
          resetType: 'codex_rate_limits',
          status: 'available',
          grantedAt: '2026-06-05T00:00:00Z',
          expiresAt: '2026-07-20T00:00:00Z',
        },
        {
          id: 'cr_bad_grant',
          resetType: 'codex_rate_limits',
          status: 'available',
          grantedAt: 'not-a-date',
          expiresAt: '2026-07-20T00:00:00Z',
        },
        {
          id: 'cr_conflict',
          resetType: 'codex_rate_limits',
          status: 'available',
          grantedAt: '2026-06-01T00:00:00Z',
          expiresAt: '2026-07-20T00:00:00Z',
        },
        {
          id: 'cr_conflict',
          resetType: 'codex_rate_limits',
          status: 'available',
          grantedAt: '2026-06-02T00:00:00Z',
          expiresAt: '2026-07-21T00:00:00Z',
        },
      ],
      nowMs
    );

    expect(expiries.map((item) => item.id)).toEqual([
      'cr_earlier_grant',
      'cr_A',
      'cr_b',
      'cr_no_grant',
    ]);
    expect(expiries[1]).toMatchObject({
      id: 'cr_A',
      grantedAtMs: Date.parse('2026-06-10T00:00:00Z'),
      title: 'Card A',
      description: null,
    });
    expect(expiries[2]).toMatchObject({
      id: 'cr_b',
      title: 'Card B',
      description: 'Desc B',
    });
    expect(expiries[3]?.grantedAtMs).toBeNull();
  });
});

describe('resolveQuotaDisplayState', () => {
  it('uses observed headers when a Codex success response did not identify a quota inventory', () => {
    const activeQuota: CodexQuotaState = {
      status: 'success',
      fetchedAtMs: 2_000,
      quotaInventoryObserved: false,
      planType: 'plus',
      windows: [],
    };
    const observedQuota: CodexQuotaState = {
      status: 'success',
      observedAtMs: 1_000,
      observedFromUsageHeaders: true,
      windows: [
        {
          id: 'five-hour',
          label: '5-hour limit',
          usedPercent: 25,
          resetLabel: '07/01 12:00',
        },
      ],
    };

    const result = resolveQuotaDisplayState(activeQuota, observedQuota) as CodexQuotaState;

    expect(result).toMatchObject({
      status: 'success',
      fetchedAtMs: 2_000,
      observedAtMs: 1_000,
      observedFromUsageHeaders: true,
      planType: 'plus',
      windows: [{ id: 'five-hour', usedPercent: 25 }],
    });
  });

  it('keeps a newer manual quota refresh over an older header snapshot', () => {
    const activeQuota: TestQuotaState = {
      status: 'success',
      fetchedAtMs: 2_000,
      windows: [],
    };
    const observedQuota: TestQuotaState = {
      status: 'success',
      observedAtMs: 1_000,
      observedFromUsageHeaders: true,
      windows: [],
    };

    expect(resolveQuotaDisplayState(activeQuota, observedQuota)).toBe(activeQuota);
  });

  it('keeps a manual Codex inventory when its timestamp equals the Header snapshot', () => {
    const activeQuota: CodexQuotaState = {
      status: 'success',
      fetchedAtMs: 2_000,
      quotaInventoryObserved: true,
      windows: [
        {
          id: 'weekly',
          label: 'Weekly limit',
          usedPercent: 20,
          resetLabel: '07/07 12:00',
        },
      ],
    };
    const observedQuota: CodexQuotaState = {
      status: 'success',
      observedAtMs: 2_000,
      observedFromUsageHeaders: true,
      windows: [
        {
          id: 'weekly',
          label: 'Weekly limit',
          usedPercent: 80,
          resetLabel: '07/07 13:00',
        },
      ],
    };

    expect(resolveQuotaDisplayState(activeQuota, observedQuota)).toBe(activeQuota);
  });

  it('does not append older Header-only windows to a newer complete manual inventory', () => {
    const activeQuota: CodexQuotaState = {
      status: 'success',
      fetchedAtMs: 2_000,
      quotaInventoryObserved: true,
      windows: [
        {
          id: 'weekly',
          label: 'Weekly limit',
          usedPercent: 20,
          resetLabel: '07/07 12:00',
        },
      ],
    };
    const observedQuota: CodexQuotaState = {
      status: 'success',
      observedAtMs: 1_000,
      observedFromUsageHeaders: true,
      windows: [
        {
          id: 'five-hour',
          label: '5-hour limit',
          usedPercent: 80,
          resetLabel: '07/01 13:00',
        },
      ],
    };

    const result = resolveQuotaDisplayState(activeQuota, observedQuota) as CodexQuotaState;

    expect(result).toBe(activeQuota);
    expect(result.windows.map((window) => window.id)).toEqual(['weekly']);
  });

  it('adds missing Header windows to a newer partial Codex inventory without retagging API windows', () => {
    const activeQuota: CodexQuotaState = {
      status: 'success',
      fetchedAtMs: 2_000,
      quotaInventoryObserved: false,
      planType: 'plus',
      windows: [
        {
          id: 'code-review-weekly',
          label: 'Code review weekly',
          usedPercent: 15,
          resetLabel: '07/07 12:00',
          limitWindowSeconds: 604_800,
        },
      ],
    };
    const observedQuota: CodexQuotaState = {
      status: 'success',
      observedAtMs: 1_000,
      observedFromUsageHeaders: true,
      planType: 'free',
      windows: [
        {
          id: 'five-hour',
          label: '5-hour limit',
          usedPercent: 40,
          resetLabel: '07/01 12:00',
          limitWindowSeconds: 18_000,
        },
      ],
    };

    const result = resolveQuotaDisplayState(activeQuota, observedQuota) as CodexQuotaState;

    expect(result.planType).toBe('plus');
    expect(result.windows).toMatchObject([
      {
        id: 'code-review-weekly',
        observationSource: 'api_query',
        observedAtMs: 2_000,
      },
      {
        id: 'five-hour',
        observationSource: 'response_header',
        observedAtMs: 1_000,
      },
    ]);
  });

  it('does not append a legacy Spark alias when the partial inventory already has the canonical window', () => {
    const sparkScope = {
      kind: 'models' as const,
      models: [CODEX_SPARK_MODEL_ID],
      complete: true,
    };
    const activeQuota: CodexQuotaState = {
      status: 'success',
      fetchedAtMs: 2_000,
      quotaInventoryObserved: false,
      windows: [
        {
          id: 'spark-weekly-0',
          label: 'Spark weekly',
          resetLabel: '-',
          usedPercent: 0,
          modelScope: sparkScope,
          providerWindowAliases: ['fast-coding-weekly-0'],
        },
      ],
    };
    const observedQuota: CodexQuotaState = {
      status: 'success',
      observedAtMs: 1_000,
      observedFromUsageHeaders: true,
      observedModelScope: sparkScope,
      windows: [
        {
          id: 'fast-coding-weekly-0',
          label: 'Spark weekly',
          resetLabel: '-',
          usedPercent: 0,
          modelScope: sparkScope,
        },
      ],
    };

    const result = resolveQuotaDisplayState(activeQuota, observedQuota) as CodexQuotaState;

    expect(result.windows).toHaveLength(1);
    expect(result.windows[0].id).toBe('spark-weekly-0');
  });

  it('merges a newer header snapshot into the manual quota refresh', () => {
    const activeQuota: TestQuotaState = {
      status: 'success',
      fetchedAtMs: 1_000,
      windows: [
        {
          id: 'manual',
          label: 'Manual window',
          usedPercent: 10,
          resetLabel: '06/30 12:00',
        },
      ],
    };
    const observedQuota: TestQuotaState = {
      status: 'success',
      observedAtMs: 2_000,
      observedFromUsageHeaders: true,
      windows: [
        {
          id: 'observed',
          label: 'Observed window',
          usedPercent: 20,
          resetLabel: '07/01 12:00',
        },
      ],
    };

    const result = resolveQuotaDisplayState(activeQuota, observedQuota);

    expect(result).not.toBe(activeQuota);
    expect(result).not.toBe(observedQuota);
    expect(result).toMatchObject({
      status: 'success',
      fetchedAtMs: 1_000,
      observedAtMs: 2_000,
      windows: [
        { id: 'manual', usedPercent: 10 },
        { id: 'observed', usedPercent: 20 },
      ],
    });
  });

  it('keeps API-only Codex quota data when merging newer header snapshots', () => {
    const activeQuota: CodexQuotaState = {
      status: 'success',
      fetchedAtMs: 1_000,
      planType: 'plus',
      windows: [
        {
          id: 'five-hour',
          label: '5-hour limit',
          labelKey: 'codex_quota.primary_window',
          usedPercent: 10,
          resetLabel: '06/30 12:00',
          limitWindowSeconds: 18_000,
        },
        {
          id: 'spark-five-hour-0',
          label: 'Spark 5-hour limit',
          labelKey: 'codex_quota.additional_primary_window',
          labelParams: { name: 'spark' },
          usedPercent: 30,
          resetLabel: '07/01 01:00',
          limitWindowSeconds: 18_000,
        },
      ],
      rateLimitResetCreditsAvailableCount: 2,
      rateLimitResetCredits: [
        {
          id: 'credit-1',
          status: 'available',
          grantedAt: '2026-06-29T00:00:00Z',
          expiresAt: '2026-07-19T00:42:09Z',
        },
      ],
      rateLimitResetCreditsError: null,
    };
    const observedQuota: CodexQuotaState = {
      status: 'success',
      observedFromUsageHeaders: true,
      observedResetCreditsUnknown: true,
      observedAtMs: 2_000,
      planType: 'free',
      windows: [
        {
          id: 'five-hour',
          label: '5-hour limit',
          labelKey: 'codex_quota.primary_window',
          usedPercent: 80,
          resetLabel: '07/01 02:00',
          limitWindowSeconds: null,
        },
        {
          id: 'weekly',
          label: 'Weekly limit',
          labelKey: 'codex_quota.secondary_window',
          usedPercent: 40,
          resetLabel: '07/07 02:00',
          limitWindowSeconds: 604_800,
        },
      ],
    };

    const result = resolveQuotaDisplayState(activeQuota, observedQuota) as CodexQuotaState;

    expect(result.planType).toBe('free');
    expect(result.observedAtMs).toBe(2_000);
    expect(result.observedFromUsageHeaders).toBe(true);
    expect(result.observedResetCreditsUnknown).toBeUndefined();
    expect(result.rateLimitResetCreditsAvailableCount).toBe(2);
    expect(result.rateLimitResetCredits).toHaveLength(1);
    expect(result.windows.map((window) => window.id)).toEqual([
      'five-hour',
      'spark-five-hour-0',
      'weekly',
    ]);
    expect(result.windows[0]).toMatchObject({
      id: 'five-hour',
      usedPercent: 80,
      resetLabel: '07/01 02:00',
      limitWindowSeconds: 18_000,
    });
    expect(result.windows[1]).toMatchObject({
      id: 'spark-five-hour-0',
      usedPercent: 30,
      resetLabel: '07/01 01:00',
    });
  });

  it('preserves quota progress provenance when a newer Header only provides metadata', () => {
    const result = resolveQuotaDisplayState(
      {
        status: 'success',
        fetchedAtMs: 1_000,
        quotaInventoryObserved: true,
        windows: [
          {
            id: 'weekly',
            label: 'Weekly limit',
            usedPercent: 50,
            resetLabel: 'cycle B',
            resetAtMs: 7_000,
            resetAccuracy: 'exact',
            limitWindowSeconds: 5,
            observedAtMs: 1_000,
            quotaProgressObservedAtMs: 1_000,
          },
        ],
      },
      {
        status: 'success',
        observedAtMs: 2_000,
        observedFromUsageHeaders: true,
        windows: [
          {
            id: 'weekly',
            label: 'Weekly limit',
            usedPercent: null,
            resetLabel: 'cycle B (header)',
            resetAtMs: 7_000,
            resetAccuracy: 'exact',
            limitWindowSeconds: 5,
            quotaProgressObservedAtMs: null,
          },
        ],
      }
    ) as CodexQuotaState;

    expect(result.windows[0]).toMatchObject({
      usedPercent: 50,
      observedAtMs: 2_000,
      quotaProgressObservedAtMs: 1_000,
      resetLabel: 'cycle B (header)',
    });
  });

  it('clears inherited quota progress after a confirmed Codex cycle rollover', () => {
    const result = resolveQuotaDisplayState(
      {
        status: 'success',
        fetchedAtMs: 1_000,
        quotaInventoryObserved: true,
        windows: [
          {
            id: 'five-hour',
            label: '5-hour limit',
            usedPercent: 95,
            resetLabel: 'cycle A-B',
            resetAtMs: 300_000,
            resetAccuracy: 'exact',
            limitWindowSeconds: 300,
            observedAtMs: 1_000,
            quotaProgressObservedAtMs: 1_000,
            modelScope: { kind: 'family', key: 'codex_main', complete: true },
          },
        ],
      },
      {
        status: 'success',
        observedAtMs: 2_000,
        observedFromUsageHeaders: true,
        windows: [
          {
            id: 'five-hour',
            label: '5-hour limit',
            usedPercent: null,
            resetLabel: 'cycle B-C',
            resetAtMs: 600_000,
            resetAccuracy: 'exact',
            limitWindowSeconds: 300,
            observationSource: 'response_header',
            modelScope: { kind: 'family', key: 'codex_main', complete: true },
          },
        ],
      }
    ) as CodexQuotaState;

    expect(result.windows[0]).toMatchObject({
      usedPercent: null,
      quotaProgressObservedAtMs: null,
      resetAtMs: 600_000,
      resetLabel: 'cycle B-C',
      limitWindowSeconds: 300,
    });
  });

  it('accepts quota progress when the new Codex cycle later reports usage', () => {
    const rollover = resolveQuotaDisplayState(
      {
        status: 'success',
        fetchedAtMs: 1_000,
        quotaInventoryObserved: true,
        windows: [
          {
            id: 'five-hour',
            label: '5-hour limit',
            usedPercent: 95,
            resetLabel: 'cycle A-B',
            resetAtMs: 300_000,
            resetAccuracy: 'exact',
            limitWindowSeconds: 300,
            observedAtMs: 1_000,
            quotaProgressObservedAtMs: 1_000,
            modelScope: { kind: 'family', key: 'codex_main', complete: true },
          },
        ],
      },
      {
        status: 'success',
        observedAtMs: 2_000,
        observedFromUsageHeaders: true,
        windows: [
          {
            id: 'five-hour',
            label: '5-hour limit',
            usedPercent: null,
            resetLabel: 'cycle B-C',
            resetAtMs: 600_000,
            resetAccuracy: 'exact',
            limitWindowSeconds: 300,
            observationSource: 'response_header',
            modelScope: { kind: 'family', key: 'codex_main', complete: true },
          },
        ],
      }
    ) as CodexQuotaState;
    const recovered = resolveQuotaDisplayState(rollover, {
      status: 'success',
      observedAtMs: 2_100,
      observedFromUsageHeaders: true,
      windows: [
        {
          id: 'five-hour',
          label: '5-hour limit',
          usedPercent: 3,
          resetLabel: 'cycle B-C',
          resetAtMs: 600_000,
          resetAccuracy: 'exact',
          limitWindowSeconds: 300,
          observationSource: 'response_header',
          modelScope: { kind: 'family', key: 'codex_main', complete: true },
        },
      ],
    }) as CodexQuotaState;

    expect(recovered.windows[0]).toMatchObject({
      usedPercent: 3,
      quotaProgressObservedAtMs: 2_100,
      resetAtMs: 600_000,
    });
  });

  it('clears inherited progress across a monthly calendar boundary variation', () => {
    const activeResetAtMs = Date.parse('2026-01-31T00:00:00Z');
    const observedResetAtMs = activeResetAtMs + 31 * 24 * 60 * 60 * 1000;
    const result = resolveQuotaDisplayState(
      {
        status: 'success',
        fetchedAtMs: 1_000,
        quotaInventoryObserved: true,
        windows: [
          {
            id: 'monthly',
            label: 'Monthly limit',
            usedPercent: 40,
            resetLabel: 'cycle A-B',
            resetAtMs: activeResetAtMs,
            resetAccuracy: 'estimated',
            limitWindowSeconds: 30 * 24 * 60 * 60,
            observedAtMs: 1_000,
            quotaProgressObservedAtMs: 1_000,
          },
        ],
      },
      {
        status: 'success',
        observedAtMs: 2_000,
        observedFromUsageHeaders: true,
        windows: [
          {
            id: 'monthly',
            label: 'Monthly limit',
            usedPercent: null,
            resetLabel: 'cycle B-C',
            resetAtMs: observedResetAtMs,
            resetAccuracy: 'estimated',
            limitWindowSeconds: 31 * 24 * 60 * 60,
            observationSource: 'response_header',
          },
        ],
      }
    ) as CodexQuotaState;

    expect(result.windows[0]).toMatchObject({
      usedPercent: null,
      quotaProgressObservedAtMs: null,
      resetAtMs: observedResetAtMs,
      limitWindowSeconds: 31 * 24 * 60 * 60,
    });
  });

  it('uses the standard window cadence when Codex duration metadata is missing', () => {
    const result = resolveQuotaDisplayState(
      {
        status: 'success',
        fetchedAtMs: 1_000,
        quotaInventoryObserved: true,
        windows: [
          {
            id: 'weekly',
            label: 'Weekly limit',
            usedPercent: 50,
            resetLabel: 'cycle A-B',
            resetAtMs: 1_000_000,
            resetAccuracy: 'estimated',
            limitWindowSeconds: null,
            observedAtMs: 1_000,
            quotaProgressObservedAtMs: 1_000,
          },
        ],
      },
      {
        status: 'success',
        observedAtMs: 2_000,
        observedFromUsageHeaders: true,
        windows: [
          {
            id: 'weekly',
            label: 'Weekly limit',
            usedPercent: null,
            resetLabel: 'cycle B-C',
            resetAtMs: 1_000_000 + 7 * 24 * 60 * 60 * 1000,
            resetAccuracy: 'estimated',
            limitWindowSeconds: null,
            observationSource: 'response_header',
          },
        ],
      }
    ) as CodexQuotaState;

    expect(result.windows[0]).toMatchObject({
      usedPercent: null,
      quotaProgressObservedAtMs: null,
    });
  });

  it('clears inherited progress for an indexed scoped window when duration metadata is missing', () => {
    const sparkScope = {
      kind: 'models' as const,
      models: [CODEX_SPARK_MODEL_ID],
      complete: true,
    };
    const activeResetAtMs = Date.parse('2026-01-05T00:00:00Z');
    const observedResetAtMs = activeResetAtMs + 7 * 24 * 60 * 60 * 1000;
    const result = resolveQuotaDisplayState(
      {
        status: 'success',
        fetchedAtMs: activeResetAtMs - 1_000,
        quotaInventoryObserved: true,
        windows: [
          {
            id: 'spark-weekly-0',
            label: 'Spark weekly limit',
            usedPercent: 80,
            resetLabel: 'cycle A-B',
            resetAtMs: activeResetAtMs,
            resetAccuracy: 'estimated',
            limitWindowSeconds: null,
            observedAtMs: activeResetAtMs - 1_000,
            quotaProgressObservedAtMs: activeResetAtMs - 1_000,
            modelScope: sparkScope,
          },
        ],
      },
      {
        status: 'success',
        observedAtMs: activeResetAtMs + 1_000,
        observedFromUsageHeaders: true,
        observedModelScope: sparkScope,
        windows: [
          {
            id: 'spark-weekly-0',
            label: 'Spark weekly limit',
            usedPercent: null,
            resetLabel: 'cycle B-C',
            resetAtMs: observedResetAtMs,
            resetAccuracy: 'estimated',
            limitWindowSeconds: null,
            observationSource: 'response_header',
            modelScope: sparkScope,
          },
        ],
      }
    ) as CodexQuotaState;

    expect(result.windows[0]).toMatchObject({
      id: 'spark-weekly-0',
      usedPercent: null,
      quotaProgressObservedAtMs: null,
      resetAtMs: observedResetAtMs,
      resetAccuracy: 'estimated',
      observedAtMs: activeResetAtMs + 1_000,
      observationSource: 'response_header',
    });
  });

  it('clears inherited progress for an adversarial feature-prefixed monthly window', () => {
    const activeObservedAtMs = Date.parse('2026-01-05T00:00:00Z');
    const observedAtMs = Date.parse('2026-02-04T00:00:00Z');
    const [builtWindow] = buildCodexQuotaWindowInfos(
      {
        plan_type: 'team',
        additional_rate_limits: [
          {
            limit_name: 'Weekly Bonus',
            rate_limit: {
              secondary_window: { used_percent: 80 },
            },
          },
        ],
      },
      { observedAtMs: activeObservedAtMs }
    );
    expect(builtWindow).toMatchObject({
      id: 'weekly-bonus-monthly-0',
      limitWindowSeconds: null,
    });

    const activeWindow = {
      ...builtWindow,
      resetLabel: 'cycle A-B',
      resetAtMs: activeObservedAtMs,
      observedAtMs: activeObservedAtMs,
      quotaProgressObservedAtMs: activeObservedAtMs,
    };
    const observedWindow = {
      ...builtWindow,
      usedPercent: null,
      resetLabel: 'cycle B-C',
      resetAtMs: observedAtMs,
      observedAtMs,
      observationSource: 'response_header' as const,
    };
    const result = resolveQuotaDisplayState(
      {
        status: 'success',
        fetchedAtMs: activeObservedAtMs,
        quotaInventoryObserved: true,
        windows: [activeWindow],
      },
      {
        status: 'success',
        observedAtMs,
        observedFromUsageHeaders: true,
        observedModelScope: builtWindow.modelScope,
        windows: [observedWindow],
      }
    ) as CodexQuotaState;

    expect(result.windows[0]).toMatchObject({
      id: 'weekly-bonus-monthly-0',
      usedPercent: null,
      quotaProgressObservedAtMs: null,
      resetAtMs: observedAtMs,
      observedAtMs,
      observationSource: 'response_header',
    });
  });

  it('clears inherited progress after a materially backward Codex boundary', () => {
    const result = resolveQuotaDisplayState(
      {
        status: 'success',
        fetchedAtMs: 1_000,
        quotaInventoryObserved: true,
        windows: [
          {
            id: 'five-hour',
            label: '5-hour limit',
            usedPercent: 75,
            resetLabel: 'later boundary',
            resetAtMs: 1_000_000,
            resetAccuracy: 'exact',
            limitWindowSeconds: 18_000,
            observedAtMs: 1_000,
            quotaProgressObservedAtMs: 1_000,
          },
        ],
      },
      {
        status: 'success',
        observedAtMs: 2_000,
        observedFromUsageHeaders: true,
        windows: [
          {
            id: 'five-hour',
            label: '5-hour limit',
            usedPercent: null,
            resetLabel: 'corrected boundary',
            resetAtMs: 900_000,
            resetAccuracy: 'estimated',
            limitWindowSeconds: 18_000,
            observationSource: 'response_header',
          },
        ],
      }
    ) as CodexQuotaState;

    expect(result.windows[0]).toMatchObject({
      usedPercent: null,
      quotaProgressObservedAtMs: null,
      resetAtMs: 900_000,
    });
  });

  it('ignores a zero-only main-window Header placeholder without creating or changing quota', () => {
    const placeholder = {
      id: 'five-hour',
      label: '5-hour limit',
      usedPercent: 0,
      resetLabel: '-',
      resetAtMs: null,
      resetAccuracy: 'unknown' as const,
      limitWindowSeconds: null,
      observationSource: 'response_header' as const,
      modelScope: { kind: 'family' as const, key: 'codex_main', complete: true },
    };
    const estimatedPlaceholder = {
      ...placeholder,
      resetLabel: 'estimated reset',
      resetAtMs: 2_500,
      resetAccuracy: 'estimated' as const,
    };
    const observedQuota: CodexQuotaState = {
      status: 'success',
      observedAtMs: 2_000,
      observedFromUsageHeaders: true,
      windows: [estimatedPlaceholder],
    };
    const result = resolveQuotaDisplayState(
      {
        status: 'success',
        fetchedAtMs: 1_000,
        quotaInventoryObserved: true,
        windows: [
          {
            ...placeholder,
            usedPercent: 40,
            observedAtMs: 1_000,
            quotaProgressObservedAtMs: 1_000,
            observationSource: 'api_query',
            resetAtMs: 300_000,
            resetAccuracy: 'exact',
            limitWindowSeconds: 300,
          },
        ],
      },
      observedQuota
    ) as CodexQuotaState;

    expect(result.windows[0]).toMatchObject({
      usedPercent: 40,
      quotaProgressObservedAtMs: 1_000,
      observedAtMs: 1_000,
    });
    expect(
      resolveQuotaDisplayState(
        { status: 'success', quotaInventoryObserved: false, windows: [] },
        observedQuota
      )
    ).toMatchObject({ windows: [] });
  });

  it('accepts a legitimate zero quota when the Header has a reliable new cycle boundary', () => {
    const result = resolveQuotaDisplayState(
      {
        status: 'success',
        fetchedAtMs: 1_000,
        quotaInventoryObserved: true,
        windows: [
          {
            id: 'five-hour',
            label: '5-hour limit',
            usedPercent: 40,
            resetLabel: 'cycle A-B',
            resetAtMs: 300_000,
            resetAccuracy: 'exact',
            limitWindowSeconds: 300,
            observedAtMs: 1_000,
            quotaProgressObservedAtMs: 1_000,
            modelScope: { kind: 'family', key: 'codex_main', complete: true },
          },
        ],
      },
      {
        status: 'success',
        observedAtMs: 2_000,
        observedFromUsageHeaders: true,
        windows: [
          {
            id: 'five-hour',
            label: '5-hour limit',
            usedPercent: 0,
            resetLabel: 'cycle B-C',
            resetAtMs: 600_000,
            resetAccuracy: 'exact',
            limitWindowSeconds: 300,
            observationSource: 'response_header',
            modelScope: { kind: 'family', key: 'codex_main', complete: true },
          },
        ],
      }
    ) as CodexQuotaState;

    expect(result.windows[0]).toMatchObject({
      usedPercent: 0,
      quotaProgressObservedAtMs: 2_000,
      resetAtMs: 600_000,
    });
  });

  it('advances quota progress provenance when a Header provides new progress', () => {
    const result = resolveQuotaDisplayState(
      {
        status: 'success',
        fetchedAtMs: 1_000,
        quotaInventoryObserved: true,
        windows: [
          {
            id: 'weekly',
            label: 'Weekly limit',
            usedPercent: 50,
            resetLabel: '07/07 12:00',
            observedAtMs: 1_000,
            quotaProgressObservedAtMs: 1_000,
          },
        ],
      },
      {
        status: 'success',
        observedAtMs: 2_000,
        observedFromUsageHeaders: true,
        windows: [
          {
            id: 'weekly',
            label: 'Weekly limit',
            usedPercent: 60,
            resetLabel: '07/08 12:00',
          },
        ],
      }
    ) as CodexQuotaState;

    expect(result.windows[0]).toMatchObject({
      usedPercent: 60,
      observedAtMs: 2_000,
      quotaProgressObservedAtMs: 2_000,
    });
  });

  it('does not retain an older reset timestamp behind a newer reset label', () => {
    const activeQuota: CodexQuotaState = {
      status: 'success',
      fetchedAtMs: 1_000,
      windows: [
        {
          id: 'five-hour',
          label: '5-hour limit',
          usedPercent: 10,
          resetLabel: '2026-07-01T01:00:00Z',
          resetAtMs: Date.parse('2026-07-01T01:00:00Z'),
          resetAccuracy: 'exact',
        },
      ],
    };
    const observedQuota: CodexQuotaState = {
      status: 'success',
      observedAtMs: 2_000,
      observedFromUsageHeaders: true,
      windows: [
        {
          id: 'five-hour',
          label: '5-hour limit',
          usedPercent: 80,
          resetLabel: 'resets after the next request window',
          resetAtMs: null,
          resetAccuracy: 'unknown',
        },
      ],
    };

    const result = resolveQuotaDisplayState(activeQuota, observedQuota) as CodexQuotaState;

    expect(result.windows[0]).toMatchObject({
      resetLabel: 'resets after the next request window',
      resetAtMs: null,
      resetAccuracy: 'unknown',
    });
  });

  it('keeps 401 quota errors so reauth controls stay visible', () => {
    const activeQuota: TestQuotaState = {
      status: 'error',
      errorStatus: 401,
    };
    const observedQuota: TestQuotaState = {
      status: 'success',
      observedAtMs: 2_000,
    };

    expect(resolveQuotaDisplayState(activeQuota, observedQuota)).toBe(activeQuota);
  });

  it('keeps manual refresh failures over older header snapshots', () => {
    const activeQuota: CodexQuotaState = {
      status: 'error',
      error: 'refresh failed',
      errorStatus: 502,
      failedAtMs: 2_000,
      planType: 'plus',
      windows: [
        {
          id: 'five-hour',
          label: '5-hour limit',
          usedPercent: 10,
          resetLabel: '06/30 12:00',
          limitWindowSeconds: 18_000,
        },
      ],
      rateLimitResetCreditsAvailableCount: 2,
    };
    const observedQuota: CodexQuotaState = {
      status: 'success',
      observedFromUsageHeaders: true,
      observedAtMs: 1_000,
      planType: 'free',
      windows: [
        {
          id: 'five-hour',
          label: '5-hour limit',
          usedPercent: 80,
          resetLabel: '07/01 02:00',
          limitWindowSeconds: null,
        },
      ],
    };

    expect(resolveQuotaDisplayState(activeQuota, observedQuota)).toBe(activeQuota);
  });

  it('recovers manual refresh failures with newer header snapshots without dropping API-only fields', () => {
    const activeQuota: CodexQuotaState = {
      status: 'error',
      error: 'refresh failed',
      errorStatus: 502,
      failedAtMs: 1_000,
      fetchedAtMs: 500,
      planType: 'plus',
      windows: [
        {
          id: 'five-hour',
          label: '5-hour limit',
          labelKey: 'codex_quota.primary_window',
          usedPercent: 10,
          resetLabel: '06/30 12:00',
          limitWindowSeconds: 18_000,
        },
        {
          id: 'spark-five-hour-0',
          label: 'Spark 5-hour limit',
          labelKey: 'codex_quota.additional_primary_window',
          labelParams: { name: 'spark' },
          usedPercent: 30,
          resetLabel: '07/01 01:00',
          limitWindowSeconds: 18_000,
        },
      ],
      rateLimitResetCreditsAvailableCount: 2,
      rateLimitResetCredits: [
        {
          id: 'credit-1',
          status: 'available',
          grantedAt: '2026-06-29T00:00:00Z',
          expiresAt: '2026-07-19T00:42:09Z',
        },
      ],
      rateLimitResetCreditsError: null,
    };
    const observedQuota: CodexQuotaState = {
      status: 'success',
      observedFromUsageHeaders: true,
      observedResetCreditsUnknown: true,
      observedAtMs: 2_000,
      planType: 'free',
      windows: [
        {
          id: 'five-hour',
          label: '5-hour limit',
          labelKey: 'codex_quota.primary_window',
          usedPercent: 80,
          resetLabel: '07/01 02:00',
          limitWindowSeconds: null,
        },
      ],
    };

    const result = resolveQuotaDisplayState(activeQuota, observedQuota) as CodexQuotaState;

    expect(result.status).toBe('success');
    expect(result.error).toBeUndefined();
    expect(result.errorStatus).toBeUndefined();
    expect(result.failedAtMs).toBeUndefined();
    expect(result.observedFromUsageHeaders).toBe(true);
    expect(result.rateLimitResetCreditsAvailableCount).toBe(2);
    expect(result.rateLimitResetCredits).toHaveLength(1);
    expect(result.windows.map((window) => window.id)).toEqual(['five-hour', 'spark-five-hour-0']);
    expect(result.windows[0]).toMatchObject({
      id: 'five-hour',
      usedPercent: 80,
      resetLabel: '07/01 02:00',
      limitWindowSeconds: 18_000,
    });
    expect(result.windows[1]).toMatchObject({
      id: 'spark-five-hour-0',
      usedPercent: 30,
      resetLabel: '07/01 01:00',
    });
  });

  it('does not let scoped Header scalars replace account-wide Codex state', () => {
    const activeQuota: CodexQuotaState = {
      status: 'success',
      fetchedAtMs: 1_000,
      activeLimit: 'main',
      windows: [
        {
          id: 'weekly',
          label: 'Weekly limit',
          usedPercent: 36,
          resetLabel: '07/07 00:00',
          modelScope: { kind: 'family', key: 'codex_main', complete: true },
        },
      ],
    };
    const sparkScope = {
      kind: 'models' as const,
      models: [CODEX_SPARK_MODEL_ID],
      complete: true,
    };
    const observedQuota: CodexQuotaState = {
      status: 'success',
      observedFromUsageHeaders: true,
      observedAtMs: 2_000,
      observedModelScope: sparkScope,
      activeLimit: 'spark',
      windows: [
        {
          id: 'spark-weekly-0',
          label: 'Spark weekly limit',
          usedPercent: 0,
          resetLabel: '07/07 00:00',
          modelScope: sparkScope,
        },
      ],
    };

    const result = resolveQuotaDisplayState(activeQuota, observedQuota) as CodexQuotaState;

    expect(result.activeLimit).toBe('main');
    expect(result.windows.map((window) => window.id)).toEqual(['weekly', 'spark-weekly-0']);
  });

  it('merges a legacy Spark window into the canonical header window instead of duplicating it', () => {
    const sparkScope = {
      kind: 'models' as const,
      models: [CODEX_SPARK_MODEL_ID],
      complete: true,
    };
    const result = resolveQuotaDisplayState(
      {
        status: 'success',
        fetchedAtMs: 1_000,
        quotaInventoryObserved: true,
        windows: [
          {
            id: 'fast-coding-weekly-0',
            usedPercent: 50,
            modelScope: sparkScope,
          },
        ],
      },
      {
        status: 'success',
        observedAtMs: 2_000,
        observedFromUsageHeaders: true,
        observedModelScope: sparkScope,
        windows: [
          {
            id: 'spark-weekly-0',
            usedPercent: 0,
            modelScope: sparkScope,
            providerWindowAliases: ['fast-coding-weekly-0'],
          },
        ],
      }
    ) as CodexQuotaState;

    expect(result.windows).toHaveLength(1);
    expect(result.windows[0]).toMatchObject({ id: 'spark-weekly-0', usedPercent: 0 });
    expect(result.windows[0].providerWindowAliases).toContain('fast-coding-weekly-0');
  });

  it('does not resolve an ambiguous secondary alias between weekly and monthly windows', () => {
    const result = resolveQuotaDisplayState(
      {
        status: 'success',
        fetchedAtMs: 1_000,
        quotaInventoryObserved: true,
        windows: [
          {
            id: 'weekly',
            usedPercent: 36,
            modelScope: { kind: 'family', key: 'codex_main', complete: true },
            providerWindowAliases: ['secondary'],
          },
          {
            id: 'monthly',
            usedPercent: 10,
            modelScope: { kind: 'family', key: 'codex_main', complete: true },
            providerWindowAliases: ['secondary'],
          },
        ],
      },
      {
        status: 'success',
        observedAtMs: 2_000,
        observedFromUsageHeaders: true,
        observedModelScope: { kind: 'family', key: 'codex_main', complete: true },
        windows: [
          {
            id: 'monthly',
            usedPercent: 45,
            modelScope: { kind: 'family', key: 'codex_main', complete: true },
            providerWindowAliases: ['secondary'],
          },
        ],
      }
    ) as CodexQuotaState;

    expect(result.windows).toEqual([
      expect.objectContaining({ id: 'weekly', usedPercent: 36 }),
      expect.objectContaining({ id: 'monthly', usedPercent: 45 }),
    ]);
  });
});

describe('Codex plan precedence', () => {
  const t = ((key: string) => key) as TFunction;

  it('uses a newer observed header plan before the credential token plan', () => {
    const state = buildObservedCodexQuotaState(
      {
        name: 'stale-plan.codex.json',
        type: 'codex',
        id_token: { plan_type: 'plus' },
      },
      {
        event_hash: 'event-1',
        timestamp_ms: 2_000,
        model: 'gpt-5.6-sol',
        header_quota_plan_type: 'free',
        header_quota_used_percent: 25,
      },
      t
    );

    expect(state?.planType).toBe('free');
  });

  it('drops an expired Header 5-hour window while retaining the active weekly window', () => {
    const nowMs = 1_800_000_000_000;
    const state = buildObservedCodexQuotaState(
      { name: 'mixed-window.codex.json', type: 'codex' },
      {
        event_hash: 'mixed-window-event',
        timestamp_ms: nowMs - 60_000,
        model: 'gpt-5.6-sol',
        response_metadata: {
          quota: {
            primary: {
              used_percent: 100,
              reset_at_ms: nowMs - 1,
              window_minutes: 300,
            },
            secondary: {
              used_percent: 40,
              reset_at_ms: nowMs + 60_000,
              window_minutes: 10_080,
            },
          },
        },
      },
      t,
      nowMs
    );

    expect(state?.windows).toMatchObject([
      {
        id: 'weekly',
        usedPercent: 40,
        observationSource: 'response_header',
        observedAtMs: nowMs - 60_000,
      },
    ]);
  });

  it('builds a Spark-scoped Header observation from an alias-resolved request', () => {
    const nowMs = 1_800_000_000_000;
    const state = buildObservedCodexQuotaState(
      { name: 'spark.codex.json', type: 'codex' },
      {
        event_hash: 'spark-alias-event',
        timestamp_ms: nowMs - 1_000,
        model: 'my-spark',
        analytics_model: 'my-spark',
        requested_model: 'my-spark',
        resolved_model: CODEX_SPARK_MODEL_ID,
        response_metadata: {
          quota: {
            primary: {
              used_percent: 0,
              reset_at_ms: nowMs + 7 * 24 * 60 * 60 * 1000,
              window_minutes: 10_080,
            },
          },
        },
      },
      t,
      nowMs
    );

    expect(state?.observedModelScope).toEqual({
      kind: 'models',
      models: [CODEX_SPARK_MODEL_ID],
      complete: true,
    });
    expect(state?.windows).toMatchObject([
      {
        id: 'spark-weekly-0',
        usedPercent: 0,
        modelScope: {
          kind: 'models',
          models: [CODEX_SPARK_MODEL_ID],
          complete: true,
        },
      },
    ]);
  });

  it('stores Antigravity validation metadata on failure and clears stale validation on subsequent non-validation errors', () => {
    const verifyUrl = 'https://accounts.google.com/signin/continue?sarp=1&scc=1&plt=abc';
    const validationErr = new AntigravityValidationError(
      'Verify your account to continue.',
      verifyUrl,
      'validation'
    );

    const initialError = buildQuotaFailureState(
      ANTIGRAVITY_CONFIG,
      validationErr.message,
      validationErr.status,
      { name: 'ag.json', type: 'antigravity' },
      undefined,
      1_700_000_000_000,
      validationErr
    );
    expect(initialError.validation).toEqual({ url: verifyUrl, kind: 'validation' });

    const subsequentError = buildQuotaFailureState(
      ANTIGRAVITY_CONFIG,
      'Request timed out',
      504,
      { name: 'ag.json', type: 'antigravity' },
      initialError,
      1_700_000_060_000,
      new Error('Request timed out')
    );
    expect(subsequentError.error).toBe('Request timed out');
    expect(subsequentError.validation).toBeUndefined();
  });
});

describe('Codex credits balance state transitions across summary, full, and passive header paths', () => {
  const t = ((key: string) => key) as TFunction;
  const teamFile = {
    name: 'team-a.json',
    type: 'codex',
    auth_index: 'auth-team-a',
    account_id: 'ws-team-a',
  };

  it('preserves workspace balance across summary -> full and full -> summary refreshes without forging live timestamps or disturbing reset credits / spend controls', () => {
    const initialObservedAt = Date.UTC(2027, 0, 1, 10, 0, 0);
    const summaryRefreshAt = Date.UTC(2027, 0, 1, 10, 5, 0);
    const fullRefreshAt = Date.UTC(2027, 0, 1, 10, 10, 0);

    const summaryBase = CODEX_SUMMARY_CONFIG.buildSuccessState(
      {
        planType: 'team',
        windows: [],
        quotaInventoryObserved: true,
        subscriptionActiveUntil: null,
        observedAtMs: initialObservedAt,
        creditsHasCredits: true,
        creditsUnlimited: false,
        creditsBalance: null,
        spendControlReached: true,
        spendControlIndividualLimit: {
          source: 'workspace_spend_controls',
          unit: 'USD',
          limit: '100',
          used: '80',
          remaining: '20',
          usedPercent: 80,
          remainingPercent: 20,
          resetAfterSeconds: 3600,
          resetAtMs: null,
        },
        rateLimitResetCreditsAvailableCount: 2,
        rateLimitResetCredits: [],
        rateLimitResetCreditsError: null,
      },
      teamFile
    );
    const enrichedSummary: CodexQuotaState = {
      ...summaryBase,
      creditsBalance: '2347.2',
      creditsBalanceScope: 'workspace',
      creditsBalanceSource: 'workspace_balance_api',
      creditsBalanceObservedAtMs: initialObservedAt + 500,
      creditsBalanceAccountId: 'ws-team-a',
    };

    // Full refresh arrives next with balance=null -> carries forward balance with its ORIGINAL timestamp
    const fullState = CODEX_CONFIG.buildSuccessState(
      {
        planType: 'team',
        windows: [],
        quotaInventoryObserved: true,
        subscriptionActiveUntil: null,
        observedAtMs: fullRefreshAt,
        creditsHasCredits: true,
        creditsUnlimited: false,
        creditsBalance: null,
        spendControlReached: true,
        spendControlIndividualLimit: {
          source: 'workspace_spend_controls',
          unit: 'USD',
          limit: '100',
          used: '85',
          remaining: '15',
          usedPercent: 85,
          remainingPercent: 15,
          resetAfterSeconds: 3600,
          resetAtMs: null,
        },
        rateLimitResetCreditsAvailableCount: 2,
        resetCreditsDetailEvidenceAtMs: fullRefreshAt,
        rateLimitResetCredits: [
          {
            id: 'rc-1',
            status: 'available',
            grantedAt: '2027-01-01T00:00:00Z',
            expiresAt: '2027-02-01T00:00:00Z',
          },
        ],
        rateLimitResetCreditsError: null,
      },
      teamFile,
      enrichedSummary
    );

    expect(fullState.creditsBalance).toBe('2347.2');
    expect(fullState.creditsBalanceSource).toBe('workspace_balance_api');
    expect(fullState.creditsBalanceObservedAtMs).toBe(initialObservedAt + 500);
    expect(fullState.rateLimitResetCreditsAvailableCount).toBe(2);
    expect(fullState.rateLimitResetCredits).toHaveLength(1);
    expect(fullState.spendControlReached).toBe(true);
    expect(fullState.spendControlIndividualLimit?.used).toBe('85');

    // Subsequent summary refresh keeps both workspace balance and full reset credit details intact
    const nextSummary = CODEX_SUMMARY_CONFIG.buildSuccessState(
      {
        planType: 'team',
        windows: [],
        quotaInventoryObserved: true,
        subscriptionActiveUntil: null,
        observedAtMs: summaryRefreshAt + 600_000,
        creditsHasCredits: true,
        creditsUnlimited: false,
        creditsBalance: null,
        rateLimitResetCreditsAvailableCount: 2,
        rateLimitResetCredits: [],
        rateLimitResetCreditsError: null,
      },
      teamFile,
      fullState
    );
    expect(nextSummary.creditsBalance).toBe('2347.2');
    expect(nextSummary.creditsBalanceObservedAtMs).toBe(initialObservedAt + 500);
    expect(nextSummary.rateLimitResetCredits).toHaveLength(1);

    // Account switch (different account_id) clears carried workspace balance
    const switchedFile = { ...teamFile, account_id: 'ws-team-b' };
    const switchedState = CODEX_SUMMARY_CONFIG.buildSuccessState(
      {
        planType: 'team',
        windows: [],
        quotaInventoryObserved: true,
        subscriptionActiveUntil: null,
        observedAtMs: fullRefreshAt + 1_000,
        creditsHasCredits: true,
        creditsUnlimited: false,
        creditsBalance: null,
        rateLimitResetCreditsAvailableCount: null,
        rateLimitResetCredits: [],
        rateLimitResetCreditsError: null,
      },
      switchedFile,
      fullState
    );
    expect(switchedState.creditsBalance).toBeNull();
    expect(switchedState.creditsBalanceAccountId).toBeNull();
  });

  it('merges passive response headers and active workspace balance safely regardless of arrival order', () => {
    const activeAt = Date.UTC(2027, 0, 1, 12, 0, 0);
    const newerHeaderAt = Date.UTC(2027, 0, 1, 12, 5, 0);
    const olderHeaderAt = Date.UTC(2027, 0, 1, 11, 55, 0);

    const activeWorkspaceState: CodexQuotaState = {
      status: 'success',
      windows: [
        {
          id: 'five-hour',
          label: '5-hour limit',
          usedPercent: 25,
          resetLabel: '4h',
          limitWindowSeconds: 18_000,
          observationSource: 'api_query',
          observedAtMs: activeAt,
          modelScope: { kind: 'family', key: 'codex_main', complete: true },
        },
      ],
      planType: 'team',
      creditsHasCredits: true,
      creditsUnlimited: false,
      creditsBalance: '1500.75',
      creditsBalanceScope: 'workspace',
      creditsBalanceSource: 'workspace_balance_api',
      creditsBalanceObservedAtMs: activeAt,
      creditsBalanceAccountId: 'ws-team-a',
      fetchedAtMs: activeAt,
    };

    // 1. Newer main-pool passive header with has_credits=true but balance=null preserves active workspace balance & timestamp
    const newerHeaderWithoutBalance = buildObservedCodexQuotaState(
      teamFile,
      {
        event_hash: 'ev-keep',
        timestamp_ms: newerHeaderAt,
        model: 'gpt-5-codex',
        header_quota_plan_type: 'team',
        response_metadata: {
          quota: {
            plan_type: 'team',
            credits_has_credits: true,
            credits_unlimited: false,
            primary: { used_percent: 30, window_minutes: 300 },
          },
        },
      },
      t
    );
    const mergedKeep = resolveQuotaDisplayState(
      activeWorkspaceState,
      newerHeaderWithoutBalance
    ) as CodexQuotaState;
    expect(mergedKeep.creditsBalance).toBe('1500.75');
    expect(mergedKeep.creditsBalanceSource).toBe('workspace_balance_api');
    expect(mergedKeep.creditsBalanceObservedAtMs).toBe(activeAt);

    // 2. Newer main-pool passive header (verified for the same workspace account) reporting has_credits=false clears stale balance
    const newerHeaderNoCredits = buildObservedCodexQuotaState(
      teamFile,
      {
        event_hash: 'ev-clear',
        timestamp_ms: newerHeaderAt,
        model: 'gpt-5-codex',
        auth_account_id_snapshot: 'ws-team-a',
        header_quota_plan_type: 'team',
        response_metadata: {
          quota: {
            plan_type: 'team',
            credits_has_credits: false,
            credits_unlimited: false,
            primary: { used_percent: 35, window_minutes: 300 },
          },
        },
      },
      t
    );
    const mergedCleared = resolveQuotaDisplayState(
      activeWorkspaceState,
      newerHeaderNoCredits
    ) as CodexQuotaState;
    expect(mergedCleared.creditsBalance).toBeNull();
    expect(mergedCleared.creditsBalanceObservedAtMs).toBeNull();

    // 3. Older passive header with stale personal balance does not overwrite newer active query
    const plusFile = { ...teamFile, name: 'plus.json', account_id: 'acct-plus' };
    const activePlusState: CodexQuotaState = {
      status: 'success',
      windows: activeWorkspaceState.windows,
      planType: 'plus',
      creditsHasCredits: true,
      creditsUnlimited: false,
      creditsBalance: '40.5',
      creditsBalanceScope: 'personal',
      creditsBalanceSource: 'usage_api',
      creditsBalanceObservedAtMs: activeAt,
      creditsBalanceAccountId: 'acct-plus',
      fetchedAtMs: activeAt,
    };
    const olderHeaderWithBalance = buildObservedCodexQuotaState(
      plusFile,
      {
        event_hash: 'ev-older',
        timestamp_ms: olderHeaderAt,
        model: 'gpt-5-codex',
        header_quota_plan_type: 'plus',
        response_metadata: {
          quota: {
            plan_type: 'plus',
            credits_has_credits: true,
            credits_balance: '99.9',
            primary: { used_percent: 10, window_minutes: 300 },
          },
        },
      },
      t
    );
    const mergedKeepActive = resolveQuotaDisplayState(
      activePlusState,
      olderHeaderWithBalance
    ) as CodexQuotaState;
    expect(mergedKeepActive.creditsBalance).toBe('40.5');
    expect(mergedKeepActive.creditsBalanceSource).toBe('usage_api');
    expect(mergedKeepActive.creditsBalanceObservedAtMs).toBe(activeAt);

    // 4. Newer passive header with invalid balance string is sanitized to null and does not corrupt active balance
    const invalidHeader = buildObservedCodexQuotaState(
      plusFile,
      {
        event_hash: 'ev-invalid',
        timestamp_ms: newerHeaderAt,
        model: 'gpt-5-codex',
        header_quota_plan_type: 'plus',
        response_metadata: {
          quota: {
            plan_type: 'plus',
            credits_has_credits: true,
            credits_balance: 'not-a-number',
            primary: { used_percent: 35, window_minutes: 300 },
          },
        },
      },
      t
    );
    expect(invalidHeader?.creditsBalance).toBeNull();
    const mergedAfterInvalid = resolveQuotaDisplayState(
      activePlusState,
      invalidHeader
    ) as CodexQuotaState;
    expect(mergedAfterInvalid.creditsBalance).toBe('40.5');
  });

  it('triggers workspace lookup after a prior usage_api balance transitions to null on subsequent refresh', () => {
    const firstAt = Date.UTC(2027, 0, 1, 13, 0, 0);
    const secondAt = Date.UTC(2027, 0, 1, 13, 5, 0);
    const firstState = CODEX_SUMMARY_CONFIG.buildSuccessState(
      {
        planType: 'team',
        windows: [],
        quotaInventoryObserved: true,
        subscriptionActiveUntil: null,
        observedAtMs: firstAt,
        creditsHasCredits: true,
        creditsUnlimited: false,
        creditsBalance: '120',
        creditsBalanceScope: 'workspace',
        creditsBalanceSource: 'usage_api',
        creditsBalanceObservedAtMs: firstAt,
        creditsBalanceAccountId: 'ws-team-a',
        rateLimitResetCreditsAvailableCount: null,
        rateLimitResetCredits: [],
        rateLimitResetCreditsError: null,
      },
      teamFile
    );
    expect(shouldFetchCodexWorkspaceBalance(teamFile, firstState)).toBe(false);

    const secondState = CODEX_SUMMARY_CONFIG.buildSuccessState(
      {
        planType: 'team',
        windows: [],
        quotaInventoryObserved: true,
        subscriptionActiveUntil: null,
        observedAtMs: secondAt,
        creditsHasCredits: true,
        creditsUnlimited: false,
        creditsBalance: null,
        rateLimitResetCreditsAvailableCount: null,
        rateLimitResetCredits: [],
        rateLimitResetCreditsError: null,
      },
      teamFile,
      firstState
    );
    expect(secondState.creditsBalance).toBe('120');
    expect(secondState.creditsBalanceObservedAtMs).toBe(firstAt);
    expect(secondState.creditsBalanceNeedsWorkspaceLookup).toBe(true);
    expect(shouldFetchCodexWorkspaceBalance(teamFile, secondState)).toBe(true);
  });

  it('blocks stale header flags/amounts in t1<t2<t3, rejects A->B replaced credential header provenance, and ignores scoped-only headers', () => {
    const t1 = Date.UTC(2027, 0, 1, 15, 0, 0);
    const t2 = t1 + 10_000;
    const t3 = t1 + 20_000;

    // Active state: usage at t1, workspace balance enriched at t3 = '10'
    const activeAtT3: CodexQuotaState = {
      status: 'success',
      windows: [
        {
          id: 'five-hour',
          label: '5-hour limit',
          usedPercent: 20,
          resetLabel: '4h',
          limitWindowSeconds: 18_000,
          observationSource: 'api_query',
          observedAtMs: t1,
          modelScope: { kind: 'family', key: 'codex_main', complete: true },
        },
      ],
      planType: 'team',
      creditsHasCredits: true,
      creditsUnlimited: false,
      creditsBalance: '10',
      creditsBalanceScope: 'workspace',
      creditsBalanceSource: 'workspace_balance_api',
      creditsBalanceObservedAtMs: t3,
      creditsBalanceAccountId: 'ws-team-a',
      fetchedAtMs: t1,
    };

    // Main-pool header at t2 (< t3) with balance='20' and unlimited=true must NOT overwrite t3 balance or flip unlimited
    const headerAtT2 = buildObservedCodexQuotaState(
      teamFile,
      {
        event_hash: 'ev-t2',
        timestamp_ms: t2,
        model: 'gpt-5-codex',
        auth_account_id_snapshot: 'ws-team-a',
        header_quota_plan_type: 'team',
        response_metadata: {
          quota: {
            plan_type: 'team',
            credits_has_credits: true,
            credits_unlimited: true,
            credits_balance: '20',
            primary: { used_percent: 25, window_minutes: 300 },
          },
        },
      },
      t
    );
    const arbitrated = resolveQuotaDisplayState(activeAtT3, headerAtT2) as CodexQuotaState;
    expect(arbitrated.creditsBalance).toBe('10');
    expect(arbitrated.creditsUnlimited).toBe(false);
    expect(arbitrated.creditsBalanceSource).toBe('workspace_balance_api');
    expect(arbitrated.creditsBalanceObservedAtMs).toBe(t3);

    // A->B replacement with same filename/auth_index: header from ws-team-a must NOT attach to ws-team-b
    const replacedFileB = { ...teamFile, account_id: 'ws-team-b' };
    const staleWorkspaceAHeader = buildObservedCodexQuotaState(
      replacedFileB,
      {
        event_hash: 'ev-ws-a',
        timestamp_ms: t3 + 1_000,
        model: 'gpt-5-codex',
        auth_account_id_snapshot: 'ws-team-a',
        header_quota_plan_type: 'team',
        response_metadata: {
          quota: {
            plan_type: 'team',
            credits_has_credits: true,
            credits_balance: '500',
            primary: { used_percent: 15, window_minutes: 300 },
          },
        },
      },
      t
    );
    expect(staleWorkspaceAHeader?.creditsBalance).toBeNull();
    expect(staleWorkspaceAHeader?.creditsBalanceAccountId).toBeNull();

    // Workspace header lacking auth_account_id_snapshot provenance must NOT borrow current file's account_id
    const missingProvenanceHeader = buildObservedCodexQuotaState(
      replacedFileB,
      {
        event_hash: 'ev-ws-no-prov',
        timestamp_ms: t3 + 2_000,
        model: 'gpt-5-codex',
        header_quota_plan_type: 'team',
        response_metadata: {
          quota: {
            plan_type: 'team',
            credits_has_credits: true,
            credits_balance: '500',
            primary: { used_percent: 15, window_minutes: 300 },
          },
        },
      },
      t
    );
    expect(missingProvenanceHeader?.creditsBalance).toBeNull();
    expect(missingProvenanceHeader?.creditsBalanceAccountId).toBeNull();
    expect(missingProvenanceHeader?.creditsHasCredits).toBeNull();
    expect(missingProvenanceHeader?.creditsUnlimited).toBeNull();

    // Unbound workspace header with credits_unlimited=true or credits_has_credits=false
    // (even when plan_type is omitted from the header and only known on the Team file)
    // must be rejected as an entire credits tuple so it cannot emit Unlimited or clear active balance.
    const teamFileWithPlan = { ...teamFile, id_token: { plan_type: 'team' } };
    const unboundUnlimitedHeader = buildObservedCodexQuotaState(
      teamFileWithPlan,
      {
        event_hash: 'ev-ws-unbound-unlim',
        timestamp_ms: t3 + 2_100,
        model: 'gpt-5-codex',
        response_metadata: {
          quota: {
            credits_has_credits: true,
            credits_unlimited: true,
            primary: { used_percent: 15, window_minutes: 300 },
          },
        },
      },
      t
    );
    expect(unboundUnlimitedHeader?.creditsUnlimited).toBeNull();
    expect(unboundUnlimitedHeader?.creditsHasCredits).toBeNull();

    const unboundNegativeHeader = buildObservedCodexQuotaState(
      teamFileWithPlan,
      {
        event_hash: 'ev-ws-unbound-neg',
        timestamp_ms: t3 + 2_200,
        model: 'gpt-5-codex',
        response_metadata: {
          quota: {
            credits_has_credits: false,
            credits_unlimited: false,
            primary: { used_percent: 15, window_minutes: 300 },
          },
        },
      },
      t
    );
    const preservedAfterUnboundNeg = resolveQuotaDisplayState(
      activeAtT3,
      unboundNegativeHeader
    ) as CodexQuotaState;
    expect(preservedAfterUnboundNeg.creditsBalance).toBe('10');

    // Usage-only Team plan (file has NO id_token.plan_type) + newer header lacking
    // BOTH plan_type and auth_account_id_snapshot must still NOT overwrite or clear
    // the confirmed workspace balance.
    const unboundNoPlanUnlimited = buildObservedCodexQuotaState(
      teamFile,
      {
        event_hash: 'ev-usage-team-unbound-unlim',
        timestamp_ms: t3 + 2_300,
        model: 'gpt-5-codex',
        response_metadata: {
          quota: {
            credits_has_credits: true,
            credits_unlimited: true,
            primary: { used_percent: 15, window_minutes: 300 },
          },
        },
      },
      t
    );
    const preservedAfterUsageTeamUnlim = resolveQuotaDisplayState(
      activeAtT3,
      unboundNoPlanUnlimited
    ) as CodexQuotaState;
    expect(preservedAfterUsageTeamUnlim.creditsBalance).toBe('10');
    expect(preservedAfterUsageTeamUnlim.creditsUnlimited).toBe(false);

    const unboundNoPlanNeg = buildObservedCodexQuotaState(
      teamFile,
      {
        event_hash: 'ev-usage-team-unbound-neg',
        timestamp_ms: t3 + 2_400,
        model: 'gpt-5-codex',
        response_metadata: {
          quota: {
            credits_has_credits: false,
            credits_unlimited: false,
            primary: { used_percent: 15, window_minutes: 300 },
          },
        },
      },
      t
    );
    const preservedAfterUsageTeamNeg = resolveQuotaDisplayState(
      activeAtT3,
      unboundNoPlanNeg
    ) as CodexQuotaState;
    expect(preservedAfterUsageTeamNeg.creditsBalance).toBe('10');

    // Reverse transition: active Unlimited -> newer explicit finite balance with omitted
    // credits_unlimited must replace unlimited=true with false atomically.
    const activeUnlimited: CodexQuotaState = {
      ...activeAtT3,
      creditsUnlimited: true,
      creditsBalance: null,
      creditsBalanceObservedAtMs: t1,
    };
    const newerFiniteHeader = buildObservedCodexQuotaState(
      teamFile,
      {
        event_hash: 'ev-finite-override',
        timestamp_ms: t3 + 2_500,
        model: 'gpt-5-codex',
        auth_account_id_snapshot: 'ws-team-a',
        header_quota_plan_type: 'team',
        response_metadata: {
          quota: {
            plan_type: 'team',
            credits_balance: '25',
            primary: { used_percent: 20, window_minutes: 300 },
          },
        },
      },
      t
    );
    const afterFiniteOverride = resolveQuotaDisplayState(
      activeUnlimited,
      newerFiniteHeader
    ) as CodexQuotaState;
    expect(afterFiniteOverride.creditsUnlimited).toBe(false);
    expect(afterFiniteOverride.creditsBalance).toBe('25');

    // Scoped-only (Spark) header arriving alone must NOT emit account-level credits balance
    const sparkOnlyHeader = buildObservedCodexQuotaState(
      teamFile,
      {
        event_hash: 'ev-spark-only',
        timestamp_ms: t3 + 3_000,
        model: CODEX_SPARK_MODEL_ID,
        auth_account_id_snapshot: 'ws-team-a',
        header_quota_plan_type: 'team',
        response_metadata: {
          quota: {
            plan_type: 'team',
            credits_has_credits: true,
            credits_balance: '777',
            primary: { used_percent: 15, window_minutes: 300 },
          },
        },
      },
      t
    );
    expect(sparkOnlyHeader?.creditsBalance).toBeNull();
    expect(sparkOnlyHeader?.creditsHasCredits).toBeNull();
  });
});
