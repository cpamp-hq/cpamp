import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react';
import { useRequestMonitoringAvailability } from '@/hooks/useRequestMonitoringAvailability';
import { useIsRouteActive } from '@/router/routeActivity';
import {
  monitoringAnalyticsApi,
  type AnalyticsSessionDetailResponse,
  type AnalyticsSessionDetailScopeMode,
  type AnalyticsSessionRow,
  type AnalyticsSessionSection,
  type AnalyticsSessionsResponse,
  type UsageServiceApiError,
} from '@/services/api/usageService';
import { trackSwrActivity } from '@/services/cache/swrCache';
import { useAuthStore } from '@/stores';
import { buildUsageAnalyticsTelemetryFilters, getUsagePresentationRangeScopeKey } from '../model/filters';
import type { UseUsageAnalyticsReturn } from './useUsageAnalytics';

type Scope = Readonly<{ key: string }>;
type DetailScope = Readonly<{
  scope: Scope;
  ref: string | undefined;
  selection: string | undefined;
  section: AnalyticsSessionSection;
  scopeMode: AnalyticsSessionDetailScopeMode;
  revision: number;
}>;
type Snapshot = { scope: Scope; sort: 'recent' | 'cost' | 'requests'; pageSize: number; pages: Record<number, AnalyticsSessionsResponse>; page: number };
type Detail = { scope: DetailScope; section: AnalyticsSessionSection; pages: AnalyticsSessionDetailResponse[]; page: number };
export type SessionFailure = 'unavailable' | 'preparing' | 'budget' | 'expired' | 'other';
type ReadStatus<Key> = { key: Key; failure: SessionFailure | null; pending?: boolean };
export interface SessionsState {
  sort: 'recent' | 'cost' | 'requests';
  setSort: (value: 'recent' | 'cost' | 'requests') => void;
  pageSize: number;
  setPageSize: (value: number) => void;
  snapshot: Snapshot | null;
  row: AnalyticsSessionRow | null;
  section: AnalyticsSessionSection;
  setSection: (value: AnalyticsSessionSection) => void;
  detailScopeMode: AnalyticsSessionDetailScopeMode;
  setDetailScopeMode: (value: AnalyticsSessionDetailScopeMode) => void;
  detailScopeSupported?: boolean;
  detailScopeSummary?: {
    session: AnalyticsSessionRow;
    coverage?: AnalyticsSessionDetailResponse['coverage'];
  } | null;
  detail: Detail | null;
  failure: SessionFailure | null;
  detailFailure: SessionFailure | null;
  loading: boolean;
  detailLoading: boolean;
  movePage: (next: number) => void;
  moveDetailPage: (next: number) => void;
  select: (value: AnalyticsSessionRow | null) => void;
  retry: () => void;
  retryDetail: () => void;
}
const classify = (error: unknown): SessionFailure => {
  const e = error as UsageServiceApiError;
  if (e.status === 404 || e.status === 405) return 'unavailable';
  if (e.status === 503 && e.code === 'session_index_preparing') return 'preparing';
  if (e.status === 400 && e.code === 'session_query_budget_exceeded') return 'budget';
  if (e.status === 409 && e.code === 'session_snapshot_expired') return 'expired';
  return 'other';
};

export function useSessions(usage: UseUsageAnalyticsReturn): SessionsState {
  const apiBase = useAuthStore((state) => state.apiBase);
  const managementKey = useAuthStore((state) => state.managementKey);
  const routeActive = useIsRouteActive();
  const availability = useRequestMonitoringAvailability();
  const serviceBase = availability.serviceBase;
  const [sort, setSort] = useState<'recent' | 'cost' | 'requests'>('recent');
  const [pageSize, setPageSize] = useState(25);
  const [revision, setRevision] = useState(0);
  const [detailRevision, setDetailRevision] = useState(0);
  const [snapshot, setSnapshot] = useState<Snapshot | null>(null);
  const [selected, setSelected] = useState<{ scope: Scope; row: AnalyticsSessionRow } | null>(null);
  const [section, setSection] = useState<AnalyticsSessionSection>('tree');
  const [detailScopeMode, setDetailScopeMode] = useState<AnalyticsSessionDetailScopeMode>('window');
  const [detailCache, setDetailCache] = useState<{
    scope: Scope;
    ref: string;
    revision: number;
    entries: Record<string, Detail>;
  } | null>(null);
  const filters = useMemo(() => buildUsageAnalyticsTelemetryFilters(usage.filters, usage.credentialDisplayContext), [usage.filters, usage.credentialDisplayContext]);
  const filterJson = JSON.stringify(filters);
  const readable = availability.available || (availability.managerServiceAvailable && availability.reason === 'monitoring_disabled');
  const canRender = usage.sessionsCanFetch && Boolean(serviceBase) && readable;
  const active = routeActive && usage.activeTab === 'sessions' && canRender;
  const searchQuery = usage.debouncedSearchQuery;
  const rangeScope = getUsagePresentationRangeScopeKey(usage.filters, usage.bounds);
  const securityScope = usage.analyticsSecurityScopeKey ?? '';
  const scopeKey = JSON.stringify([canRender, apiBase, serviceBase, managementKey, securityScope, rangeScope, { ...usage.filters, searchQuery }, filterJson, usage.browserTimeZone]);
  const scope = useMemo(() => ({ key: scopeKey }), [scopeKey]);
  const current = canRender && snapshot?.scope === scope ? snapshot : null;
  const row = active && selected?.scope === scope && current ? selected.row : null;
  const sessionRef = row?.ref;
  const selection = row?.reconcile_key || sessionRef;
  const detailScope = useMemo(
    () => ({ scope, ref: sessionRef, selection, section, scopeMode: detailScopeMode, revision: detailRevision }),
    [scope, sessionRef, selection, section, detailScopeMode, detailRevision]
  );
  const [expiredRef, setExpiredRef] = useState<{ scope: Scope; ref: string } | null>(null);
  const sessionExpired = Boolean(sessionRef && expiredRef && expiredRef.scope === scope && expiredRef.ref === sessionRef);
  const detailEntryKey = `${section}:${detailScopeMode}`;
  const activeDetailCache =
    sessionRef &&
    !sessionExpired &&
    detailCache &&
    detailCache.scope === scope &&
    detailCache.ref === sessionRef &&
    detailCache.revision === detailRevision
      ? detailCache
      : null;
  const cachedDetail = activeDetailCache ? (activeDetailCache.entries[detailEntryKey] ?? null) : null;
  const visibleDetail =
    cachedDetail &&
    cachedDetail.scope.selection === selection &&
    cachedDetail.section === section &&
    cachedDetail.scope.scopeMode === detailScopeMode
      ? cachedDetail
      : null;
  const detailScopeSupported = Boolean(
    activeDetailCache &&
      sessionRef &&
      selection &&
      Object.values(activeDetailCache.entries).some(
        (entry) =>
          entry.scope.selection === selection &&
          entry.pages[0]?.session.ref === sessionRef &&
          Boolean(entry.pages[0]?.scope_mode)
      )
  );
  const detailScopeSummary = useMemo(() => {
    if (!activeDetailCache || !sessionRef || !selection) return null;
    const matchesScope = (page?: AnalyticsSessionDetailResponse) =>
      Boolean(
        page &&
          page.session.ref === sessionRef &&
          (page.scope_mode ?? 'window') === detailScopeMode
      );
    const currentPage = visibleDetail?.pages[visibleDetail.page];
    const matchedPage =
      (matchesScope(currentPage) ? currentPage : undefined) ??
      Object.values(activeDetailCache.entries).find(
        (entry) =>
          entry.scope.selection === selection &&
          entry.scope.scopeMode === detailScopeMode &&
          matchesScope(entry.pages[0])
      )?.pages[0];
    if (!matchedPage) return null;
    return {
      session: matchedPage.session,
      coverage: matchedPage.coverage,
    };
  }, [activeDetailCache, detailScopeMode, selection, sessionRef, visibleDetail]);
  const fromMs = usage.bounds?.fromMs;
  const toMs = usage.bounds?.toMs;
  const refreshNonce = usage.sessionsRefreshNonce;
  const requestIdentity = useMemo(() => ({ scope, sort, pageSize, fromMs, toMs, refreshNonce, revision }), [scope, sort, pageSize, fromMs, toMs, refreshNonce, revision]);
  const [listStatus, setListStatus] = useState<ReadStatus<typeof requestIdentity> | null>(null);
  const [detailStatus, setDetailStatus] = useState<ReadStatus<DetailScope> | null>(null);
  const [previousScope, setPreviousScope] = useState(scope);
  if (previousScope !== scope) {
    setPreviousScope(scope);
    setSnapshot(null);
    setSelected(null);
    setDetailScopeMode('window');
    setDetailCache(null);
    setExpiredRef(null);
    setListStatus(null);
    setDetailStatus(null);
  }
  const [wasActive, setWasActive] = useState(active);
  if (wasActive !== active) {
    setWasActive(active);
    if (!active) {
      if (selected !== null) {
        setSelected(null);
        setDetailScopeMode('window');
        setDetailCache(null);
        setDetailStatus(null);
      }
      if (listStatus?.pending) {
        setListStatus(
          snapshot?.scope === scope && listStatus.key === requestIdentity
            ? { key: requestIdentity, failure: null }
            : null
        );
      }
    }
  }
  const canLoad = active && fromMs !== undefined && toMs !== undefined;
  const listRead = listStatus?.key === requestIdentity ? listStatus : null;
  const detailRead = detailStatus?.key === detailScope ? detailStatus : null;
  const loading = canLoad && (!listRead || Boolean(listRead.pending));
  const detailFailure: SessionFailure | null = sessionExpired ? 'expired' : (detailRead?.failure ?? null);
  const detailLoading = Boolean(sessionRef) && !sessionExpired && (Boolean(detailRead?.pending) || (!visibleDetail && !detailRead));
  const failure = listRead?.failure ?? null;
  const currentIdentity = useRef<typeof requestIdentity | null>(requestIdentity);
  const currentDetailScope = useRef<DetailScope | null>(detailScope);
  const listOpGen = useRef(0);
  useLayoutEffect(() => { currentIdentity.current = requestIdentity; }, [requestIdentity]);
  useLayoutEffect(() => { currentDetailScope.current = detailScope; }, [detailScope]);
  const refreshContext = useRef({ current, row, listRead, visibleDetail });
  useLayoutEffect(() => { refreshContext.current = { current, row, listRead, visibleDetail }; }, [current, row, listRead, visibleDetail]);
  const pageController = useRef<AbortController | null>(null);
  const detailController = useRef<AbortController | null>(null);
  const revokeSnapshot = useCallback(() => {
    listOpGen.current += 1;
    currentIdentity.current = null;
    currentDetailScope.current = null;
    pageController.current?.abort();
    detailController.current?.abort();
    setSnapshot(null);
    setSelected(null);
    setDetailScopeMode('window');
    setDetailCache(null);
    setExpiredRef(null);
  }, []);
  useEffect(() => () => { pageController.current?.abort(); }, [requestIdentity]);
  useEffect(() => () => { detailController.current?.abort(); }, [detailScope]);
  useEffect(() => {
    if (!active) {
      listOpGen.current += 1;
      pageController.current?.abort();
      detailController.current?.abort();
    }
  }, [active]);

  useEffect(() => {
    if (!active || fromMs === undefined || toMs === undefined) return;
    const { current: previous, row: previousRow, listRead: settledList } = refreshContext.current;
    if (settledList && !settledList.pending && settledList.failure === null && previous) {
      return;
    }
    listOpGen.current += 1;
    const opGen = listOpGen.current;
    pageController.current?.abort();
    const controller = new AbortController();
    let live = true;
    const sameListView = Boolean(previous && previous.sort === sort && previous.pageSize === pageSize);
    const selectedKey = previousRow?.reconcile_key;
    void trackSwrActivity(monitoringAnalyticsApi.getAnalyticsSessions(serviceBase, managementKey, {
      from_ms: fromMs, to_ms: toMs, timezone: usage.browserTimeZone,
      filters: JSON.parse(filterJson), search_query: searchQuery || undefined,
      sort, limit: pageSize,
      page: sameListView && previous && previous.page > 0 ? previous.page + 1 : undefined, selected_key: selectedKey,
    }, controller.signal)).then((response) => {
      if (!live || currentIdentity.current !== requestIdentity || listOpGen.current !== opGen) return;
      const page = Math.max(0, (response.page ?? 1) - 1);
      setExpiredRef(null);
      setSelected((selected) => {
        if (!selected || selected.row.ref !== previousRow?.ref || !selectedKey) return null;
        return response.selected_session ? { scope, row: response.selected_session } : null;
      });
      setSnapshot({ scope, sort, pageSize, pages: { [page]: response }, page });
      setListStatus({ key: requestIdentity, failure: null });
    }).catch((error: unknown) => {
      if (live && currentIdentity.current === requestIdentity && listOpGen.current === opGen) {
        const status = (error as UsageServiceApiError).status;
        if (status === 401 || status === 403) revokeSnapshot();
        setListStatus({ key: requestIdentity, failure: classify(error) });
      }
    });
    return () => { live = false; controller.abort(); };
    // Refresh updates bounds without changing the logical scope.
  }, [active, serviceBase, managementKey, scope, filterJson, fromMs, toMs, usage.browserTimeZone, searchQuery, sort, pageSize, requestIdentity, revokeSnapshot]);

  useEffect(() => {
    if (!active || !sessionRef || sessionExpired) return;
    if (refreshContext.current.visibleDetail) return;
    const controller = new AbortController();
    let live = true;
    const entryKey = `${section}:${detailScopeMode}`;
    void trackSwrActivity(
      monitoringAnalyticsApi.getAnalyticsSessionDetail(
        serviceBase,
        managementKey,
        {
          session_ref: sessionRef,
          section,
          limit: 25,
          ...(detailScopeMode === 'full_retention'
            ? { scope_mode: 'full_retention' as const }
            : {}),
        },
        controller.signal
      )
    )
      .then((response) => {
        if (!live || currentDetailScope.current !== detailScope) return;
        const nextDetail: Detail = { scope: detailScope, section, pages: [response], page: 0 };
        setDetailCache((previous) => {
          if (
            previous &&
            previous.scope === scope &&
            previous.ref === sessionRef &&
            previous.revision === detailRevision
          ) {
            return { ...previous, entries: { ...previous.entries, [entryKey]: nextDetail } };
          }
          return {
            scope,
            ref: sessionRef,
            revision: detailRevision,
            entries: { [entryKey]: nextDetail },
          };
        });
        setDetailStatus({ key: detailScope, failure: null });
      })
      .catch((error: unknown) => {
        if (live && currentDetailScope.current === detailScope) {
          const status = (error as UsageServiceApiError).status;
          const nextFailure = classify(error);
          if (status === 401 || status === 403) {
            const identity = currentIdentity.current;
            revokeSnapshot();
            if (identity) setListStatus({ key: identity, failure: nextFailure });
          } else if (nextFailure === 'expired') {
            detailController.current?.abort();
            setDetailCache(null);
            setExpiredRef({ scope, ref: sessionRef });
          }
          setDetailStatus({ key: detailScope, failure: nextFailure });
        }
      });
    return () => { live = false; controller.abort(); };
  }, [active, sessionExpired, serviceBase, managementKey, scope, detailRevision, detailScope, sessionRef, section, detailScopeMode, revokeSnapshot]);

  const movePage = useCallback((next: number) => {
    if (!active || !current || loading || current.sort !== sort || current.pageSize !== pageSize || next < 0 || Math.abs(next - current.page) !== 1) return;
    if (current.pages[next]) { setSnapshot({ ...current, page: next }); return; }
    const page = current.pages[current.page];
    const cursor = next < current.page ? page?.previous_cursor : page?.next_cursor;
    if (!cursor) return;
    const controller = new AbortController();
    listOpGen.current += 1;
    const opGen = listOpGen.current;
    pageController.current?.abort();
    pageController.current = controller;
    const identity = requestIdentity;
    setListStatus({ key: identity, failure: null, pending: true });
    const stillCurrent = () =>
      !controller.signal.aborted &&
      currentIdentity.current === identity &&
      listOpGen.current === opGen;
    void trackSwrActivity(monitoringAnalyticsApi.getAnalyticsSessions(serviceBase, managementKey, { cursor, limit: pageSize }, controller.signal))
      .then((response) => {
        if (!stillCurrent()) return;
        setSnapshot((previous) => previous === current ? { ...current, pages: { ...current.pages, [next]: response }, page: next } : previous);
        setListStatus({ key: identity, failure: null });
      })
      .catch((error: unknown) => {
        if (!stillCurrent()) return;
        const status = (error as UsageServiceApiError).status;
        if (status === 401 || status === 403) revokeSnapshot();
        setListStatus({ key: identity, failure: classify(error) });
      });
  }, [active, serviceBase, managementKey, current, loading, sort, pageSize, requestIdentity, revokeSnapshot]);

  const moveDetailPage = useCallback((next: number) => {
    if (!visibleDetail || !row || visibleDetail.scope.ref !== row.ref || detailLoading || next < 0 || Math.abs(next - visibleDetail.page) !== 1) return;
    const entryKey = `${section}:${detailScopeMode}`;
    if (visibleDetail.pages[next]) {
      const updated: Detail = { ...visibleDetail, page: next };
      setDetailCache((previous) =>
        previous && previous.scope === scope && previous.ref === row.ref && previous.revision === detailRevision
          ? { ...previous, entries: { ...previous.entries, [entryKey]: updated } }
          : previous
      );
      return;
    }
    const cursor = visibleDetail.pages[visibleDetail.page]?.next_cursor;
    if (!cursor) return;
    const controller = new AbortController();
    detailController.current?.abort();
    detailController.current = controller;
    setDetailStatus({ key: detailScope, failure: null, pending: true });
    const stillCurrent = () => !controller.signal.aborted && currentDetailScope.current === detailScope;
    void trackSwrActivity(
      monitoringAnalyticsApi.getAnalyticsSessionDetail(
        serviceBase,
        managementKey,
        {
          session_ref: row.ref,
          section,
          cursor,
          limit: 25,
          ...(detailScopeMode === 'full_retention'
            ? { scope_mode: 'full_retention' as const }
            : {}),
        },
        controller.signal
      )
    )
      .then((response) => {
        if (!stillCurrent()) return;
        const updated: Detail = { ...visibleDetail, pages: [...visibleDetail.pages, response], page: next };
        setDetailCache((previous) =>
          previous && previous.scope === scope && previous.ref === row.ref && previous.revision === detailRevision && previous.entries[entryKey] === visibleDetail
            ? { ...previous, entries: { ...previous.entries, [entryKey]: updated } }
            : previous
        );
        setDetailStatus({ key: detailScope, failure: null });
      })
      .catch((error: unknown) => {
        if (stillCurrent()) {
          const status = (error as UsageServiceApiError).status;
          const nextFailure = classify(error);
          if (status === 401 || status === 403) {
            const identity = currentIdentity.current;
            revokeSnapshot();
            if (identity) setListStatus({ key: identity, failure: nextFailure });
          } else if (nextFailure === 'expired') {
            setDetailCache(null);
            setExpiredRef({ scope, ref: row.ref });
          }
          setDetailStatus({ key: detailScope, failure: nextFailure });
        }
      });
  }, [serviceBase, managementKey, scope, detailRevision, visibleDetail, row, section, detailScopeMode, detailLoading, detailScope, revokeSnapshot]);

  const changeDetailScopeMode = useCallback((next: AnalyticsSessionDetailScopeMode) => {
    if (next === detailScopeMode) return;
    detailController.current?.abort();
    setDetailStatus(null);
    setDetailScopeMode(next);
  }, [detailScopeMode]);

  return {
    sort, setSort, pageSize, setPageSize, snapshot: current, row, section, setSection,
    detailScopeMode, setDetailScopeMode: changeDetailScopeMode,
    detailScopeSupported, detailScopeSummary,
    detail: visibleDetail, failure, detailFailure, loading, detailLoading, movePage, moveDetailPage,
    select: (value: AnalyticsSessionRow | null) => {
      if (value && loading) return;
      const hasChildren = Boolean(value && (value.child_count > 0 || value.inclusive.requests > value.own.requests));
      setSelected(value ? { scope, row: value } : null);
      setDetailScopeMode('window');
      setSection(hasChildren ? 'tree' : 'requests');
      setDetailCache(null);
      setDetailStatus(null);
    },
    retry: () => setRevision((value) => value + 1),
    retryDetail: () => {
      if (detailFailure === 'expired') setRevision((value) => value + 1);
      else setDetailRevision((value) => value + 1);
    },
  };
}
