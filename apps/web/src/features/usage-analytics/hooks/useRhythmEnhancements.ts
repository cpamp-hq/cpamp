import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react';
import { useRequestMonitoringAvailability } from '@/hooks/useRequestMonitoringAvailability';
import { useIsRouteActive } from '@/router/routeActivity';
import {
  monitoringAnalyticsApi,
  type AnalyticsRhythmResponse,
  type UsageServiceApiError,
} from '@/services/api/usageService';
import { trackSwrActivity } from '@/services/cache/swrCache';
import { useAuthStore } from '@/stores';
import { buildUsageAnalyticsTelemetryFilters } from '../model/filters';
import type { RhythmViewMode } from '../model/rhythmModel';
import type { UseUsageAnalyticsReturn } from './useUsageAnalytics';

export type RhythmEnhancementFailure = 'unavailable' | 'preparing' | 'budget' | 'generic';

export interface RhythmEnhancementsCache {
  generation: number;
  sessions: Map<string, { requestKey: string; data: AnalyticsRhythmResponse }>;
}

export function createRhythmEnhancementsCache(): RhythmEnhancementsCache {
  return { generation: 0, sessions: new Map() };
}

export function invalidateRhythmEnhancementsCache(cache: RhythmEnhancementsCache): void {
  cache.generation += 1;
  cache.sessions.clear();
}

export interface RhythmEnhancementsState {
  sessionCounts: ReadonlyMap<number, number> | null;
  sessionResponse: AnalyticsRhythmResponse | null;
  sessionsLoading: boolean;
  sessionsFailure: RhythmEnhancementFailure | null;
  retrySessions: () => void;
}
const classifyRhythmFailure = (error: unknown): RhythmEnhancementFailure => {
  const apiError = error as UsageServiceApiError | undefined;
  const code = apiError?.code ?? '';
  if (apiError?.status === 503 || code === 'session_index_preparing') return 'preparing';
  if (apiError?.status === 400 && code === 'session_query_budget_exceeded') return 'budget';
  if (apiError?.status === 404 || apiError?.status === 405 || apiError?.status === 501) {
    return 'unavailable';
  }
  return 'generic';
};

export const MAX_RHYTHM_ACTIVE_SESSIONS_SPAN_MS = 32 * 24 * 60 * 60 * 1000;

export function resolveRhythmWindowContext(
  usage: UseUsageAnalyticsReturn,
  windowViewMode: RhythmViewMode | null
) {
  const rangeKey = `${usage.filters.timeRange}:${JSON.stringify(usage.filters.customRange ?? null)}`;
  const sparseSpanMs = usage.bounds ? usage.bounds.toMs - usage.bounds.fromMs : null;
  const rhythmCubeLoaded =
    usage.rhythmCubeLoaded ?? (usage.rhythmCoaxialBuckets?.length ?? 0) > 0;
  const smartDefaultViewMode: RhythmViewMode =
    usage.rhythmDateGrid &&
    rhythmCubeLoaded &&
    sparseSpanMs !== null &&
    sparseSpanMs < 3 * 24 * 60 * 60 * 1000
      ? 'dateHour'
      : 'weekdayHour';
  const viewMode: RhythmViewMode = windowViewMode ?? smartDefaultViewMode;
  const cubeWindow = rhythmCubeLoaded ? usage.cube?.window : undefined;
  const activeGranularity = cubeWindow?.granularity ?? usage.resolvedGranularity;
  const rhythmWindowBounds =
    cubeWindow &&
    Number.isFinite(cubeWindow.from_ms) &&
    Number.isFinite(cubeWindow.to_ms) &&
    cubeWindow.from_ms < cubeWindow.to_ms
      ? { fromMs: cubeWindow.from_ms, toMs: cubeWindow.to_ms }
      : usage.bounds;
  const displayTimeZone =
    usage.browserTimeZone ||
    cubeWindow?.timezone ||
    Intl.DateTimeFormat().resolvedOptions().timeZone ||
    'UTC';
  const activeSessionsSupported =
    activeGranularity !== 'week' &&
    Boolean(
      rhythmWindowBounds &&
        rhythmWindowBounds.toMs > rhythmWindowBounds.fromMs &&
        rhythmWindowBounds.toMs - rhythmWindowBounds.fromMs <= MAX_RHYTHM_ACTIVE_SESSIONS_SPAN_MS
    );
  return {
    rangeKey,
    sparseSpanMs,
    rhythmCubeLoaded,
    viewMode,
    activeGranularity,
    rhythmWindowBounds,
    displayTimeZone,
    activeSessionsSupported,
  };
}

export interface RhythmEnhancementsOptions {
  cache?: RhythmEnhancementsCache;
}

export function useRhythmEnhancements(
  usage: UseUsageAnalyticsReturn,
  requestActiveSessions: boolean,
  displayTimeZone: string,
  windowBounds: { fromMs: number; toMs: number } | null,
  activeGranularity: 'hour' | 'day' | 'week',
  options?: RhythmEnhancementsOptions
): RhythmEnhancementsState {
  const routeActive = useIsRouteActive();
  const availability = useRequestMonitoringAvailability();
  const apiBase = useAuthStore((state) => state.apiBase);
  const managementKey = useAuthStore((state) => state.managementKey) || undefined;
  const serviceBase = availability.serviceBase || '';
  const readable =
    availability.available ||
    (availability.managerServiceAvailable && availability.reason === 'monitoring_disabled');
  const managerReady = Boolean(serviceBase) && readable;
  const canFetchScoped = usage.sessionsCanFetch !== false;
  const refreshNonce = usage.sessionsRefreshNonce ?? 0;
  const [sessionRevision, setSessionRevision] = useState(0);

  const [sessionState, setSessionState] = useState<{
    identity: string;
    successKey: string;
    attemptKey: string;
    data: AnalyticsRhythmResponse | null;
    failure: RhythmEnhancementFailure | null;
  }>({ identity: '', successKey: '', attemptKey: '', data: null, failure: null });
  const filters = useMemo(
    () => buildUsageAnalyticsTelemetryFilters(usage.filters, usage.credentialDisplayContext),
    [usage.filters, usage.credentialDisplayContext]
  );
  const filtersJson = useMemo(() => JSON.stringify(filters ?? {}), [filters]);
  const rawSearchQuery = (usage.filters.searchQuery ?? '').trim();
  const searchQuery = rawSearchQuery
    ? ((usage.debouncedSearchQuery ?? rawSearchQuery).trim() || undefined)
    : undefined;

  const logicalKeyScope =
    usage.analyticsSecurityScopeKey ??
    `${usage.filters.apiKeyId ?? ''}|${usage.filters.apiKeyHash}|${(usage.filters.apiKeyHashes ?? []).join(',')}`;
  const securityScope = `${apiBase}|${serviceBase}|${managementKey ?? ''}|${logicalKeyScope}`;
  const fetchEligible = managerReady && canFetchScoped;
  const localGuardKey = `${fetchEligible}|${securityScope}`;
  const [localCacheState, setLocalCacheState] = useState(() => ({
    guardKey: localGuardKey,
    cache: createRhythmEnhancementsCache(),
  }));
  if (localCacheState.guardKey !== localGuardKey) {
    setLocalCacheState({
      guardKey: localGuardKey,
      cache: createRhythmEnhancementsCache(),
    });
  }
  const cache = options?.cache ?? localCacheState.cache;

  const [prevAuthGuard, setPrevAuthGuard] = useState({ fetchEligible, securityScope, cache });
  if (
    prevAuthGuard.fetchEligible !== fetchEligible ||
    prevAuthGuard.securityScope !== securityScope ||
    prevAuthGuard.cache !== cache
  ) {
    setPrevAuthGuard({ fetchEligible, securityScope, cache });
    setSessionState({ identity: '', successKey: '', attemptKey: '', data: null, failure: null });
  }

  const sessionFromMs = windowBounds?.fromMs;
  const sessionToMs = windowBounds?.toMs;
  const sessionSpanMs =
    sessionFromMs !== undefined && sessionToMs !== undefined && sessionToMs > sessionFromMs
      ? sessionToMs - sessionFromMs
      : null;
  const sessionGranularity: 'hour' | 'day' = activeGranularity === 'hour' ? 'hour' : 'day';
  const needActiveSessions =
    routeActive &&
    managerReady &&
    canFetchScoped &&
    usage.activeTab === 'rhythm' &&
    requestActiveSessions &&
    activeGranularity !== 'week' &&
    sessionSpanMs !== null &&
    sessionSpanMs <= MAX_RHYTHM_ACTIVE_SESSIONS_SPAN_MS;
  const sessionDataIdentity = useMemo(
    () =>
      [
        securityScope,
        'sessions',
        sessionFromMs ?? 0,
        sessionToMs ?? 0,
        sessionGranularity,
        displayTimeZone,
        filtersJson,
        searchQuery ?? '',
      ].join('|'),
    [
      securityScope,
      sessionFromMs,
      sessionToMs,
      sessionGranularity,
      displayTimeZone,
      filtersJson,
      searchQuery,
    ]
  );
  const sessionKey = `${sessionDataIdentity}|${refreshNonce}|${sessionRevision}`;

  const currentSessionKeyRef = useRef(sessionKey);
  useLayoutEffect(() => {
    currentSessionKeyRef.current = sessionKey;
  }, [sessionKey]);
  const [wasNeedSessions, setWasNeedSessions] = useState(needActiveSessions);
  if (wasNeedSessions !== needActiveSessions) {
    setWasNeedSessions(needActiveSessions);
    if (!needActiveSessions && sessionState.failure !== null) {
      setSessionState((prev) => ({ ...prev, attemptKey: '', failure: null }));
    }
  }
  const cachedSessionEntry =
    fetchEligible && needActiveSessions
      ? (cache.sessions.get(sessionDataIdentity) ?? null)
      : null;
  const sessionHitCurrentRequest = Boolean(
    fetchEligible &&
      ((sessionState.identity === sessionDataIdentity &&
        sessionState.successKey === sessionKey &&
        sessionState.data) ||
        (cachedSessionEntry && cachedSessionEntry.requestKey === sessionKey))
  );
  const sessionAttemptedCurrent = sessionState.attemptKey === sessionKey;
  useEffect(() => {
    if (!needActiveSessions || sessionFromMs === undefined || sessionToMs === undefined) return;
    if (sessionHitCurrentRequest || sessionAttemptedCurrent) return;
    const controller = new AbortController();
    let live = true;
    const activeKey = sessionKey;
    const activeIdentity = sessionDataIdentity;
    const startGeneration = cache.generation;
    void trackSwrActivity(
      monitoringAnalyticsApi.getAnalyticsRhythm(
        serviceBase,
        managementKey,
        {
          mode: 'active_sessions',
          from_ms: sessionFromMs,
          to_ms: sessionToMs,
          granularity: sessionGranularity,
          timezone: displayTimeZone,
          filters,
          search_query: searchQuery,
        },
        controller.signal
      )
    )
      .then((response) => {
        if (
          !live ||
          controller.signal.aborted ||
          currentSessionKeyRef.current !== activeKey ||
          cache.generation !== startGeneration
        ) {
          return;
        }
        cache.sessions.set(activeIdentity, { requestKey: activeKey, data: response });
        if (cache.sessions.size > 16) {
          const oldest = cache.sessions.keys().next().value;
          if (oldest) cache.sessions.delete(oldest);
        }
        setSessionState({
          identity: activeIdentity,
          successKey: activeKey,
          attemptKey: activeKey,
          data: response,
          failure: null,
        });
      })
      .catch((error: unknown) => {
        if (
          !live ||
          controller.signal.aborted ||
          currentSessionKeyRef.current !== activeKey ||
          cache.generation !== startGeneration
        ) {
          return;
        }
        const status = (error as UsageServiceApiError | undefined)?.status;
        const isAuthError = status === 401 || status === 403;
        if (isAuthError) {
          invalidateRhythmEnhancementsCache(cache);
        }
        const cachedFallback = !isAuthError ? (cache.sessions.get(activeIdentity) ?? null) : null;
        setSessionState((prev) => ({
          identity: activeIdentity,
          successKey: !isAuthError
            ? prev.identity === activeIdentity && prev.data
              ? prev.successKey
              : (cachedFallback?.requestKey ?? '')
            : '',
          attemptKey: activeKey,
          data: !isAuthError
            ? prev.identity === activeIdentity && prev.data
              ? prev.data
              : (cachedFallback?.data ?? null)
            : null,
          failure: classifyRhythmFailure(error),
        }));
      });
    return () => {
      live = false;
      controller.abort();
    };
  }, [
    cache,
    needActiveSessions,
    sessionHitCurrentRequest,
    sessionAttemptedCurrent,
    sessionDataIdentity,
    sessionKey,
    serviceBase,
    managementKey,
    sessionFromMs,
    sessionToMs,
    sessionGranularity,
    displayTimeZone,
    filters,
    searchQuery,
  ]);

  const activeSessionData =
    fetchEligible && needActiveSessions
      ? sessionState.identity === sessionDataIdentity && sessionState.data
        ? sessionState.data
        : (cachedSessionEntry?.data ?? null)
      : null;
  const sessionCounts = useMemo<ReadonlyMap<number, number> | null>(() => {
    if (!activeSessionData) return null;
    const map = new Map<number, number>();
    for (const item of activeSessionData.session_buckets ?? []) {
      map.set(item.bucket_ms, item.active_sessions);
    }
    return map;
  }, [activeSessionData]);

  const retrySessions = useCallback(() => setSessionRevision((n) => n + 1), []);

  return {
    sessionCounts,
    sessionResponse: activeSessionData,
    sessionsLoading: needActiveSessions && !sessionHitCurrentRequest && !sessionAttemptedCurrent,
    sessionsFailure: needActiveSessions && sessionAttemptedCurrent ? sessionState.failure : null,
    retrySessions,
  };
}
