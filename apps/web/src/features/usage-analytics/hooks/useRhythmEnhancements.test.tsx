import { useEffect } from 'react';
import { act, create, type ReactTestRenderer } from 'react-test-renderer';
import { afterEach, describe, expect, it, vi } from 'vitest';
import type {
  AnalyticsRhythmResponse,
  UsageServiceApiError,
} from '@/services/api/usageService';
import { USAGE_ANALYTICS_DEFAULT_FILTERS } from '../model/filters';
import type { UseUsageAnalyticsReturn } from './useUsageAnalytics';
import {
  createRhythmEnhancementsCache,
  useRhythmEnhancements,
  type RhythmEnhancementsCache,
  type RhythmEnhancementsState,
} from './useRhythmEnhancements';

const mocks = vi.hoisted(() => ({
  auth: { apiBase: 'https://cpa.test', managementKey: 'admin-key' },
  getAnalyticsRhythm: vi.fn(),
}));

vi.mock('@/stores', () => ({
  useAuthStore: (selector: (value: typeof mocks.auth) => unknown) => selector(mocks.auth),
}));

vi.mock('@/hooks/useRequestMonitoringAvailability', () => ({
  useRequestMonitoringAvailability: () => ({
    available: true,
    managerServiceAvailable: true,
    serviceBase: 'https://manager.test',
    reason: null,
  }),
}));

vi.mock('@/router/routeActivity', () => ({
  useIsRouteActive: () => true,
}));

vi.mock('@/services/api/usageService', () => ({
  monitoringAnalyticsApi: {
    getAnalyticsRhythm: mocks.getAnalyticsRhythm,
  },
}));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const makeUsageStub = (): UseUsageAnalyticsReturn =>
  ({
    activeTab: 'rhythm',
    filters: { ...USAGE_ANALYTICS_DEFAULT_FILTERS },
    bounds: { fromMs: 1_700_000_000_000, toMs: 1_700_086_400_000 },
    resolvedGranularity: 'hour',
    sessionsCanFetch: true,
    sessionsRefreshNonce: 0,
    analyticsSecurityScopeKey: 'scope-a',
  }) as unknown as UseUsageAnalyticsReturn;

const makeApiErr = (status: number, code: string): UsageServiceApiError =>
  Object.assign(new Error(code), { status, code });

const makeRhythmResponse = (buckets: Array<{ bucket_ms: number; active_sessions: number }>): AnalyticsRhythmResponse => ({
  mode: 'active_sessions',
  generated_at_ms: 1_700_086_401_000,
  window: {
    from_ms: 1_700_000_000_000,
    to_ms: 1_700_086_400_000,
    granularity: 'hour',
    timezone: 'UTC',
  },
  session_buckets: buckets.map((b) => ({
    bucket_ms: b.bucket_ms,
    active_sessions: b.active_sessions,
    attributed_requests: b.active_sessions,
  })),
  session_coverage: {
    retained_requests: 11,
    attributed_requests: 11,
    unattributed_requests: 0,
    is_truncated_by_retention: false,
    is_incomplete: false,
  },
});

const flushMicrotasks = async () => {
  await act(async () => {
    await Promise.resolve();
    await Promise.resolve();
  });
};

describe('useRhythmEnhancements', () => {
  let renderer: ReactTestRenderer | undefined;
  let current: RhythmEnhancementsState;

  function Harness({
    usage,
    enabled,
    cache,
  }: {
    usage: UseUsageAnalyticsReturn;
    enabled: boolean;
    cache?: RhythmEnhancementsCache;
  }) {
    const state = useRhythmEnhancements(
      usage,
      enabled,
      'UTC',
      { fromMs: 1_700_000_000_000, toMs: 1_700_086_400_000 },
      'hour',
      cache ? { cache } : undefined
    );
    useEffect(() => {
      current = state;
    }, [state]);
    return null;
  }

  afterEach(() => {
    renderer?.unmount();
    renderer = undefined;
    vi.resetAllMocks();
  });

  it('loads active_sessions bucket counts and caches across enable toggles', async () => {
    const resp = makeRhythmResponse([
      { bucket_ms: 1_700_000_000_000, active_sessions: 4 },
      { bucket_ms: 1_700_003_600_000, active_sessions: 7 },
    ]);
    mocks.getAnalyticsRhythm.mockResolvedValue(resp);
    const cache = createRhythmEnhancementsCache();
    const usage = makeUsageStub();

    await act(async () => {
      renderer = create(<Harness usage={usage} enabled cache={cache} />);
    });
    await flushMicrotasks();

    expect(current.sessionCounts?.get(1_700_000_000_000)).toBe(4);
    expect(current.sessionCounts?.get(1_700_003_600_000)).toBe(7);
    expect(current.sessionsFailure).toBeNull();
    expect(mocks.getAnalyticsRhythm).toHaveBeenCalledTimes(1);

    await act(async () => {
      renderer!.update(<Harness usage={usage} enabled={false} cache={cache} />);
    });
    await act(async () => {
      renderer!.update(<Harness usage={usage} enabled cache={cache} />);
    });
    await flushMicrotasks();
    expect(mocks.getAnalyticsRhythm).toHaveBeenCalledTimes(1);
  });

  it.each([
    [503, 'session_index_preparing', 'preparing'],
    [400, 'session_query_budget_exceeded', 'budget'],
    [404, 'not_found', 'unavailable'],
    [500, 'request_failed', 'generic'],
  ] as const)(
    'classifies HTTP %i (%s) as %s failure and recovers on retrySessions',
    async (status, code, wantFailure) => {
      mocks.getAnalyticsRhythm
        .mockRejectedValueOnce(makeApiErr(status, code))
        .mockResolvedValueOnce(
          makeRhythmResponse([{ bucket_ms: 1_700_000_000_000, active_sessions: 2 }])
        );
      const usage = makeUsageStub();
      const cache = createRhythmEnhancementsCache();

      await act(async () => {
        renderer = create(<Harness usage={usage} enabled cache={cache} />);
      });
      await flushMicrotasks();

      expect(current.sessionsFailure).toBe(wantFailure);
      expect(current.sessionCounts).toBeNull();

      await act(async () => {
        current.retrySessions();
      });
      await flushMicrotasks();

      expect(current.sessionCounts?.get(1_700_000_000_000)).toBe(2);
      expect(current.sessionsFailure).toBeNull();
      expect(mocks.getAnalyticsRhythm).toHaveBeenCalledTimes(2);
    }
  );
});
