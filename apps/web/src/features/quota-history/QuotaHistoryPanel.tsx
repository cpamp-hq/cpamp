import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { useNavigate } from 'react-router-dom';
import { useTranslation } from 'react-i18next';
import {
  DrawerEmptyBox,
  DrawerNotice,
  DrawerSectionCard,
} from '@/components/common/WorkspaceDrawer';
import { Button } from '@/components/ui/Button';
import { InfoTooltip } from '@/components/ui/InfoTooltip';
import { LoadingSpinner } from '@/components/ui/LoadingSpinner';
import { SegmentedTabs, type SegmentedTabItem } from '@/components/ui/SegmentedTabs';
import { Select } from '@/components/ui/Select';
import { IconChevronDown, IconExternalLink, IconInfo } from '@/components/ui/icons';
import { useAuthStore } from '@/stores';
import {
  monitoringAnalyticsApi,
  type MonitoringQuotaHistoryCycleDetail,
  type MonitoringQuotaHistoryCycleItem,
  type MonitoringQuotaHistoryResponse,
} from '@/services/api/usageService';
import { formatCompactNumber, formatUsageUsd, UNAVAILABLE_COST_DISPLAY } from '@/utils/usage';
import {
  buildQuotaHistoryDrilldownUrl,
  formatDropPercent,
  formatQuotaWindowOptionLabel,
  formatSegmentInterval,
  formatSourcePercent,
  isBroadDrilldownScope,
  type QuotaHistoryTargetContext,
} from './quotaHistoryModel';
import { QuotaRemainingCurveChart } from './QuotaRemainingCurveChart';
import styles from './QuotaHistoryDrawer.module.scss';

type QuotaHistoryDaysOption = '7' | '30' | '90';

const SEGMENTS_BATCH_SIZE = 12;

export interface QuotaHistoryPanelProps {
  target: QuotaHistoryTargetContext | null;
  /** Optional Manager API base override when different from auth store apiBase. */
  apiBaseOverride?: string;
  /** Gates request dispatch until the active connection and Manager endpoint have resolved. */
  connectionReady?: boolean;
  /** Host-driven refresh counter (e.g. after clicking "Refresh quota"); preserves active window/cycle/disclosure. */
  refreshRevision?: number;
  /** Optional callback invoked right before navigating to a monitoring drilldown URL. */
  onBeforeNavigate?: () => void;
  /** Optional test id on the panel root. */
  testId?: string;
}

export function QuotaHistoryPanel({
  target,
  apiBaseOverride,
  connectionReady = true,
  refreshRevision = 0,
  onBeforeNavigate,
  testId = 'quota-history-panel',
}: QuotaHistoryPanelProps) {
  const { t, i18n } = useTranslation();
  const navigate = useNavigate();
  const storeApiBase = useAuthStore((state) => state.apiBase);
  const apiBase = (apiBaseOverride !== undefined ? apiBaseOverride : storeApiBase).trim();
  const managementKey = useAuthStore((state) => state.managementKey);
  const canRequest = Boolean(target) && connectionReady && Boolean(apiBase);

  const [days, setDays] = useState<QuotaHistoryDaysOption>('30');
  const [selectedWindowId, setSelectedWindowId] = useState<number | undefined>(undefined);
  const [selectedActivationId, setSelectedActivationId] = useState<number | undefined>(undefined);
  const [selectedCycleId, setSelectedCycleId] = useState<number | undefined>(undefined);
  const [segmentsDisclosure, setSegmentsDisclosure] = useState<{
    cycleId: number | undefined;
    expanded: boolean;
    visibleCount: number;
    breaksOnly: boolean;
  }>({
    cycleId: undefined,
    expanded: false,
    visibleCount: SEGMENTS_BATCH_SIZE,
    breaksOnly: false,
  });

  const [response, setResponse] = useState<MonitoringQuotaHistoryResponse | null>(null);
  const [cycles, setCycles] = useState<MonitoringQuotaHistoryCycleItem[]>([]);
  const [detail, setDetail] = useState<MonitoringQuotaHistoryCycleDetail | null>(null);
  const [hasMore, setHasMore] = useState(false);
  const [cyclesTruncated, setCyclesTruncated] = useState(false);
  const [nextCursor, setNextCursor] = useState<string | undefined>(undefined);

  const [loading, setLoading] = useState(false);
  const [detailLoading, setDetailLoading] = useState(false);
  const [loadingMore, setLoadingMore] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [refreshError, setRefreshError] = useState<string | null>(null);
  const [loadMoreError, setLoadMoreError] = useState<string | null>(null);
  const [detailError, setDetailError] = useState<string | null>(null);

  const abortRef = useRef<AbortController | null>(null);
  const detailAbortRef = useRef<AbortController | null>(null);
  const activeContextKeyRef = useRef('');
  const prevContextKeyRef = useRef('');
  const prevRefreshRevisionRef = useRef(refreshRevision);
  const selectedCycleIdRef = useRef<number | undefined>(selectedCycleId);
  selectedCycleIdRef.current = selectedCycleId;

  const targetFingerprint = useMemo(() => {
    if (!target) return '';
    return JSON.stringify([
      target.provider ?? '',
      target.account.auth_provider_snapshot ?? '',
      target.account.auth_file_snapshot ?? '',
      target.account.source ?? '',
      target.account.auth_index ?? '',
      target.account.account_snapshot ?? '',
      target.account.auth_label_snapshot ?? '',
      target.account.auth_account_id_snapshot ?? '',
      target.account.auth_project_id_snapshot ?? '',
      target.initialLogicalWindowId ?? 0,
      target.initialProviderWindowId ?? '',
      target.initialModelScopeKey ?? '',
    ]);
  }, [target]);

  const requestContextKey = useMemo(
    () => (canRequest ? JSON.stringify([targetFingerprint, apiBase, managementKey]) : ''),
    [apiBase, canRequest, managementKey, targetFingerprint]
  );

  const fetchHistoryPage = useCallback(
    async (options: {
      daysValue: QuotaHistoryDaysOption;
      windowId?: number;
      activationId?: number;
      cursor?: string;
      append?: boolean;
      preserveExisting?: boolean;
      preferredCycleId?: number;
      contextKey?: string;
    }) => {
      if (!target || !canRequest) return;
      const expectedContextKey = options.contextKey ?? requestContextKey;
      abortRef.current?.abort();
      if (!options.append) {
        detailAbortRef.current?.abort();
        setDetailLoading(false);
        setDetailError(null);
      }
      const controller = new AbortController();
      abortRef.current = controller;

      if (options.append) {
        setLoadingMore(true);
        setLoadMoreError(null);
      } else if (options.preserveExisting) {
        setRefreshError(null);
      } else {
        setLoading(true);
        setError(null);
        setRefreshError(null);
        setLoadMoreError(null);
        // Clear previous scope rows & detail immediately so a failed window/days switch
        // can never display stale data under the newly selected filter.
        setCycles([]);
        setDetail(null);
        setHasMore(false);
        setCyclesTruncated(false);
        setNextCursor(undefined);
      }

      try {
        const useInitialProviderWindow =
          !options.windowId && Boolean(target.initialProviderWindowId);
        const res = await monitoringAnalyticsApi.getQuotaHistory(
          apiBase,
          managementKey,
          {
            account: target.account,
            provider: target.provider || target.account.auth_provider_snapshot,
            logical_window_id: options.windowId,
            activation_id: options.activationId,
            provider_window_id: useInitialProviderWindow ? target.initialProviderWindowId : undefined,
            model_scope_key: useInitialProviderWindow ? target.initialModelScopeKey : undefined,
            days: Number(options.daysValue),
            limit: 12,
            cursor: options.cursor,
            detail_cycle_id: options.preferredCycleId,
          },
          controller.signal
        );
        if (controller.signal.aborted || activeContextKeyRef.current !== expectedContextKey) {
          return;
        }

        setResponse(res);
        setHasMore(Boolean(res.has_more));
        setCyclesTruncated((prev) =>
          options.append ? prev || Boolean(res.cycles_truncated) : Boolean(res.cycles_truncated)
        );
        setNextCursor(res.next_cursor || undefined);
        if (options.append) {
          setCycles((prev) => {
            const seen = new Set(prev.map((item) => item.cycle_id));
            const merged = [...prev];
            for (const item of res.cycles) {
              if (!seen.has(item.cycle_id)) {
                seen.add(item.cycle_id);
                merged.push(item);
              }
            }
            return merged;
          });
        } else {
          setCycles(res.cycles);
          setSelectedWindowId(res.selected_window_id ? res.selected_window_id : undefined);
          const preservedStillPresent =
            options.preferredCycleId !== undefined &&
            res.cycles.some((item) => item.cycle_id === options.preferredCycleId);
          if (preservedStillPresent && res.detail && res.detail.cycle_id === options.preferredCycleId) {
            setDetail(res.detail);
            setSelectedCycleId(options.preferredCycleId);
          } else if (res.detail) {
            setDetail(res.detail);
            setSelectedCycleId(res.detail.cycle_id);
          } else {
            setDetail(null);
            setSelectedCycleId(res.cycles[0]?.cycle_id);
          }
        }
      } catch (err) {
        if (controller.signal.aborted || activeContextKeyRef.current !== expectedContextKey) {
          return;
        }
        const message = err instanceof Error ? err.message : t('common.unknown_error');
        if (options.append) {
          setLoadMoreError(message);
        } else if (options.preserveExisting) {
          setRefreshError(message);
        } else {
          setError(message);
        }
      } finally {
        if (!controller.signal.aborted && activeContextKeyRef.current === expectedContextKey) {
          setLoading(false);
          setLoadingMore(false);
        }
      }
    },
    [apiBase, canRequest, managementKey, requestContextKey, t, target]
  );

  // Single atomic lifecycle effect scoped to (target + resolved apiBase + managementKey) and days:
  // resets stale selection synchronously on target/connection switch before dispatching
  // the new request so old window/activation IDs can never leak into a new target or base.
  useEffect(() => {
    activeContextKeyRef.current = requestContextKey;
    const contextChanged = prevContextKeyRef.current !== requestContextKey;
    prevContextKeyRef.current = requestContextKey;

    if (!target || !canRequest) {
      abortRef.current?.abort();
      detailAbortRef.current?.abort();
      setResponse(null);
      setCycles([]);
      setDetail(null);
      setHasMore(false);
      setCyclesTruncated(false);
      setNextCursor(undefined);
      setError(null);
      setRefreshError(null);
      setLoadMoreError(null);
      setDetailError(null);
      setSelectedWindowId(undefined);
      setSelectedActivationId(undefined);
      setSelectedCycleId(undefined);
      return;
    }
    if (contextChanged) {
      abortRef.current?.abort();
      detailAbortRef.current?.abort();
      setResponse(null);
      setCycles([]);
      setDetail(null);
      setHasMore(false);
      setCyclesTruncated(false);
      setNextCursor(undefined);
      setError(null);
      setRefreshError(null);
      setLoadMoreError(null);
      setDetailError(null);
      setSelectedWindowId(target.initialLogicalWindowId);
      setSelectedActivationId(undefined);
      setSelectedCycleId(undefined);
      prevRefreshRevisionRef.current = refreshRevision;
      if (days !== '30') {
        setDays('30');
        return;
      }
      void fetchHistoryPage({
        daysValue: '30',
        windowId: target.initialLogicalWindowId,
        activationId: undefined,
        contextKey: requestContextKey,
      });
    } else {
      void fetchHistoryPage({
        daysValue: days,
        windowId: selectedWindowId,
        activationId: selectedActivationId,
        contextKey: requestContextKey,
      });
    }
    return () => {
      abortRef.current?.abort();
      detailAbortRef.current?.abort();
    };
    // Intentionally keyed on requestContextKey + days so response-driven selectedWindowId sync
    // never triggers a duplicate fetch; explicit window/activation changes call fetchHistoryPage directly.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [requestContextKey, days]);

  // Host-driven quota refresh sync (e.g. Accounts drawer "Refresh quota"):
  // refreshes in-place while preserving active window, activation, cycle selection, and disclosure.
  useEffect(() => {
    if (prevRefreshRevisionRef.current === refreshRevision) {
      return;
    }
    prevRefreshRevisionRef.current = refreshRevision;
    if (!target || !canRequest || !requestContextKey) {
      return;
    }
    void fetchHistoryPage({
      daysValue: days,
      windowId: selectedWindowId,
      activationId: selectedActivationId,
      preserveExisting: true,
      preferredCycleId: selectedCycleIdRef.current,
      contextKey: requestContextKey,
    });
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [refreshRevision]);

  const handleWindowChange = useCallback(
    (rawValue: string) => {
      const nextId = Number(rawValue);
      if (!Number.isFinite(nextId) || nextId <= 0) return;
      setSelectedWindowId(nextId);
      setSelectedActivationId(undefined);
      setSelectedCycleId(undefined);
      void fetchHistoryPage({
        daysValue: days,
        windowId: nextId,
        activationId: undefined,
      });
    },
    [days, fetchHistoryPage]
  );

  const handleActivationChange = useCallback(
    (rawValue: string) => {
      const nextAct = rawValue === 'all' ? undefined : Number(rawValue);
      setSelectedActivationId(nextAct);
      setSelectedCycleId(undefined);
      void fetchHistoryPage({
        daysValue: days,
        windowId: selectedWindowId,
        activationId: nextAct,
      });
    },
    [days, fetchHistoryPage, selectedWindowId]
  );

  const handleRetryCurrentScope = useCallback(() => {
    void fetchHistoryPage({
      daysValue: days,
      windowId: selectedWindowId,
      activationId: selectedActivationId,
      preserveExisting: cycles.length > 0 && Boolean(refreshError),
      preferredCycleId: selectedCycleIdRef.current,
    });
  }, [cycles.length, days, fetchHistoryPage, refreshError, selectedActivationId, selectedWindowId]);

  const handleSelectCycle = useCallback(
    async (cycle: MonitoringQuotaHistoryCycleItem) => {
      if (!target || !canRequest) return;
      const expectedContextKey = requestContextKey;
      // Always cancel any in-flight detail fetch before early-returning so a late
      // response from a previously clicked cycle can never overwrite the active selection.
      detailAbortRef.current?.abort();
      setSelectedCycleId(cycle.cycle_id);
      setDetailError(null);
      if (detail?.cycle_id === cycle.cycle_id) {
        setDetailLoading(false);
        return;
      }

      setDetail(null);
      const controller = new AbortController();
      detailAbortRef.current = controller;
      setDetailLoading(true);
      try {
        const res = await monitoringAnalyticsApi.getQuotaHistory(
          apiBase,
          managementKey,
          {
            account: target.account,
            provider: target.provider || target.account.auth_provider_snapshot,
            logical_window_id: cycle.logical_window_id,
            activation_id: selectedActivationId,
            days: Number(days),
            limit: 1,
            detail_cycle_id: cycle.cycle_id,
          },
          controller.signal
        );
        if (controller.signal.aborted || activeContextKeyRef.current !== expectedContextKey) return;
        if (res.detail && res.detail.cycle_id === cycle.cycle_id) {
          setDetail(res.detail);
        } else {
          setDetail(null);
        }
      } catch (err) {
        if (controller.signal.aborted || activeContextKeyRef.current !== expectedContextKey) return;
        setDetail(null);
        setDetailError(err instanceof Error ? err.message : t('common.unknown_error'));
      } finally {
        if (!controller.signal.aborted && activeContextKeyRef.current === expectedContextKey) {
          setDetailLoading(false);
        }
      }
    },
    [
      apiBase,
      canRequest,
      days,
      detail?.cycle_id,
      managementKey,
      requestContextKey,
      selectedActivationId,
      t,
      target,
    ]
  );

  const handleLoadMore = useCallback(() => {
    if (!canRequest || !nextCursor || loadingMore) return;
    void fetchHistoryPage({
      daysValue: days,
      windowId: selectedWindowId,
      activationId: selectedActivationId,
      cursor: nextCursor,
      append: true,
    });
  }, [
    canRequest,
    days,
    fetchHistoryPage,
    loadingMore,
    nextCursor,
    selectedActivationId,
    selectedWindowId,
  ]);

  const handleDrillToMonitoring = useCallback(
    (url: string | null) => {
      if (!url) return;
      onBeforeNavigate?.();
      navigate(url);
    },
    [navigate, onBeforeNavigate]
  );

  const daysOptions = useMemo<ReadonlyArray<SegmentedTabItem<QuotaHistoryDaysOption>>>(
    () => [
      { id: '7', label: t('quota_history.range_7d') },
      { id: '30', label: t('quota_history.range_30d') },
      { id: '90', label: t('quota_history.range_90d') },
    ],
    [t]
  );

  const dateTimeFormatter = useMemo(
    () =>
      new Intl.DateTimeFormat(i18n.language, {
        month: '2-digit',
        day: '2-digit',
        hour: '2-digit',
        minute: '2-digit',
        hour12: false,
      }),
    [i18n.language]
  );

  const windows = useMemo(() => response?.windows ?? [], [response?.windows]);
  const explicitWindowNoMatch = Boolean(
    response && windows.length > 0 && !response.selected_window_id
  );
  const activeWindow = useMemo(
    () => windows.find((w) => w.logical_window_id === selectedWindowId) ?? null,
    [selectedWindowId, windows]
  );

  const selectedCycle = useMemo(
    () => cycles.find((c) => c.cycle_id === selectedCycleId) ?? cycles[0] ?? null,
    [cycles, selectedCycleId]
  );

  // Never render detail belonging to a different cycle than the active selection.
  const matchedDetail = useMemo(
    () => (detail && selectedCycle && detail.cycle_id === selectedCycle.cycle_id ? detail : null),
    [detail, selectedCycle]
  );

  const isSameDisclosureCycle = segmentsDisclosure.cycleId === selectedCycle?.cycle_id;
  const segmentsExpanded = isSameDisclosureCycle && segmentsDisclosure.expanded;
  const visibleSegmentLimit = isSameDisclosureCycle
    ? segmentsDisclosure.visibleCount
    : SEGMENTS_BATCH_SIZE;
  const breaksOnlyFilter = isSameDisclosureCycle && segmentsDisclosure.breaksOnly;

  const toggleSegmentsExpanded = useCallback(() => {
    const cycleId = selectedCycle?.cycle_id;
    setSegmentsDisclosure((prev) => {
      const currentlyExpanded = prev.cycleId === cycleId && prev.expanded;
      return {
        cycleId,
        expanded: !currentlyExpanded,
        visibleCount: SEGMENTS_BATCH_SIZE,
        breaksOnly: false,
      };
    });
  }, [selectedCycle?.cycle_id]);

  const handleShowMoreSegments = useCallback(() => {
    const cycleId = selectedCycle?.cycle_id;
    setSegmentsDisclosure((prev) => ({
      cycleId,
      expanded: true,
      visibleCount:
        (prev.cycleId === cycleId ? prev.visibleCount : SEGMENTS_BATCH_SIZE) + SEGMENTS_BATCH_SIZE,
      breaksOnly: prev.cycleId === cycleId ? prev.breaksOnly : false,
    }));
  }, [selectedCycle?.cycle_id]);

  const handleShowAllSegments = useCallback(() => {
    const cycleId = selectedCycle?.cycle_id;
    setSegmentsDisclosure((prev) => ({
      cycleId,
      expanded: true,
      visibleCount: Number.MAX_SAFE_INTEGER,
      breaksOnly: prev.cycleId === cycleId ? prev.breaksOnly : false,
    }));
  }, [selectedCycle?.cycle_id]);

  const handleToggleBreaksOnly = useCallback(
    (nextBreaksOnly: boolean) => {
      const cycleId = selectedCycle?.cycle_id;
      setSegmentsDisclosure({
        cycleId,
        expanded: true,
        visibleCount: SEGMENTS_BATCH_SIZE,
        breaksOnly: nextBreaksOnly,
      });
    },
    [selectedCycle?.cycle_id]
  );

  const formatCycleRange = (startMs: number | null | undefined, endMs: number | null | undefined) => {
    if (!startMs) return '—';
    const startText = dateTimeFormatter.format(startMs);
    if (!endMs) return t('quota_history.cycle_started_at', { start: startText });
    return `${startText} – ${dateTimeFormatter.format(endMs)}`;
  };

  const formatRequestCount = useCallback(
    (count: number) =>
      t('quota_history.requests_count', {
        count,
        formatted: formatCompactNumber(count),
      }),
    [t]
  );

  const yieldSummary = matchedDetail?.yield ?? null;
  const costCoverageTooltip = useMemo(() => {
    if (!yieldSummary) return '';
    if (yieldSummary.cost_coverage === 'partial') {
      return t('quota_history.cost_coverage_partial_hint', {
        priced: formatCompactNumber(yieldSummary.valid_priced_calls),
        total: formatCompactNumber(yieldSummary.valid_requests),
      });
    }
    if (yieldSummary.cost_coverage === 'unavailable') {
      return t('quota_history.cost_coverage_unavailable_hint');
    }
    return '';
  }, [t, yieldSummary]);

  if (!target) {
    return null;
  }

  const translateWindow = (key: string, defaultValue: string) => t(key, { defaultValue });
  const daysRangeBadge = t(`quota_history.recent_range_${days}d`, {
    defaultValue: t(`quota_history.range_${days}d`),
  });

  const cyclesSection = (
    <DrawerSectionCard
      title={t('quota_history.cycles_section_title')}
      metaActions={<span className={styles.sectionMetaText}>{daysRangeBadge}</span>}
      dataAttributes={{ 'data-testid': 'quota-history-cycles-section' }}
    >
      <div
        className={styles.cycleList}
        role="listbox"
        aria-label={t('quota_history.cycles_section_title')}
      >
        {cycles.map((cycle) => {
          const isSelected = selectedCycle?.cycle_id === cycle.cycle_id;
          const isUnmatched = cycle.scope_match_status === 'unmatched';
          const hasScheduledShift = Boolean(
            cycle.scheduled_start_ms &&
              cycle.scheduled_end_ms &&
              (Math.abs(cycle.scheduled_start_ms - cycle.actual_start_ms) > 60_000 ||
                (cycle.actual_end_ms &&
                  Math.abs(cycle.scheduled_end_ms - cycle.actual_end_ms) > 60_000))
          );
          const rowTitleParts = [
            t('quota_history.snapshots_count', {
              count: cycle.snapshot_count_capped
                ? `${cycle.snapshot_count.toLocaleString()}+`
                : cycle.snapshot_count,
            }),
            ...(hasScheduledShift && cycle.scheduled_start_ms && cycle.scheduled_end_ms
              ? [
                  t('quota_history.scheduled_range_inline', {
                    range: `${dateTimeFormatter.format(cycle.scheduled_start_ms)} – ${dateTimeFormatter.format(cycle.scheduled_end_ms)}`,
                  }),
                ]
              : []),
          ];
          const statusNote =
            cycle.state === 'active'
              ? { label: t('quota_history.cycle_state_active'), tone: 'active' as const }
              : cycle.state === 'provisional'
                ? { label: t('quota_history.cycle_state_provisional'), tone: 'warn' as const }
                : cycle.end_reason && cycle.end_reason !== 'scheduled'
                  ? {
                      label: t(`quota_history.end_reason_${cycle.end_reason}`, {
                        defaultValue: cycle.end_reason,
                      }),
                      tone: 'muted' as const,
                    }
                  : null;

          return (
            <button
              key={cycle.cycle_id}
              type="button"
              role="option"
              aria-selected={isSelected}
              className={[styles.cycleRow, isSelected ? styles.cycleRowActive : '']
                .filter(Boolean)
                .join(' ')}
              onClick={() => void handleSelectCycle(cycle)}
              title={rowTitleParts.join(' · ')}
              data-testid={`quota-cycle-row-${cycle.cycle_id}`}
            >
              <span
                className={[styles.cycleRowDot, isSelected ? styles.cycleRowDotActive : '']
                  .filter(Boolean)
                  .join(' ')}
                aria-hidden="true"
              />
              <div className={styles.cycleRowMain}>
                <span className={styles.cycleRange}>
                  {formatCycleRange(cycle.actual_start_ms, cycle.actual_end_ms)}
                </span>
                <div className={styles.cycleRowSub}>
                  {statusNote ? (
                    <span
                      className={
                        statusNote.tone === 'active'
                          ? styles.cycleStatusActive
                          : statusNote.tone === 'warn'
                            ? styles.cycleStatusWarn
                            : styles.cycleStatusMuted
                      }
                    >
                      {statusNote.label}
                    </span>
                  ) : null}
                  {cycle.observed_drop_pp !== null && cycle.observed_drop_pp !== undefined ? (
                    <span className={styles.cycleConsumeText}>
                      {t('quota_history.drop_consumed', {
                        value: formatDropPercent(cycle.observed_drop_pp),
                      })}
                    </span>
                  ) : null}
                  {cycle.last_remaining_percent !== null &&
                  cycle.last_remaining_percent !== undefined ? (
                    <span className={styles.cycleRemainingText}>
                      {t('quota_history.remaining_inline', {
                        value: formatSourcePercent(cycle.last_remaining_percent),
                      })}
                    </span>
                  ) : null}
                </div>
              </div>

              <div className={styles.cycleRowMetrics}>
                {isUnmatched ? (
                  <>
                    <strong className={styles.cycleMetricUnavailable}>—</strong>
                    <span className={styles.cycleMetricSub}>
                      {t('quota_history.usage_unmatched_short')}
                    </span>
                  </>
                ) : (
                  <>
                    <strong className={styles.cycleMetricTokens}>
                      {formatCompactNumber(cycle.usage.total_tokens)} Token
                    </strong>
                    <span className={styles.cycleMetricSub}>
                      {formatRequestCount(cycle.usage.requests)}
                    </span>
                  </>
                )}
              </div>
            </button>
          );
        })}
      </div>
      {loadMoreError ? (
        <div className={styles.loadMoreRow} data-testid="quota-history-load-more-error">
          <span className={styles.loadMoreErrorText}>{loadMoreError}</span>
          <Button
            type="button"
            variant="secondary"
            size="xs"
            loading={loadingMore}
            onClick={handleLoadMore}
          >
            {t('common.retry')}
          </Button>
        </div>
      ) : hasMore ? (
        <div className={styles.loadMoreRow}>
          <Button
            type="button"
            variant="secondary"
            size="sm"
            loading={loadingMore}
            onClick={handleLoadMore}
            data-testid="quota-history-load-more"
          >
            {t('quota_history.load_more_cycles')}
          </Button>
        </div>
      ) : cyclesTruncated ? (
        <div className={styles.sectionHint} data-testid="quota-history-truncated-notice">
          {t('quota_history.cycles_truncated_notice')}
        </div>
      ) : null}
    </DrawerSectionCard>
  );

  const allSegments = matchedDetail?.segments ?? [];
  const filteredSegments = breaksOnlyFilter
    ? allSegments.filter((seg) => seg.kind === 'break')
    : allSegments;
  const visibleSegments = filteredSegments.slice(0, visibleSegmentLimit);
  const hiddenSegmentsCount = Math.max(0, filteredSegments.length - visibleSegments.length);
  const nextBatchCount = Math.min(SEGMENTS_BATCH_SIZE, hiddenSegmentsCount);

  const hasPartitionFootnotes = Boolean(
    matchedDetail &&
      (matchedDetail.pre_baseline.requests > 0 || matchedDetail.pending_tail.requests > 0)
  );
  const hasSegmentsToInspect = Boolean(
    matchedDetail && (allSegments.length > 0 || hasPartitionFootnotes)
  );

  const boundaryUncertainCount = matchedDetail?.yield.boundary_uncertain_count ?? 0;
  const boundaryUncertainMajority =
    allSegments.length > 0 && boundaryUncertainCount >= Math.ceil(allSegments.length * 0.8);
  const boundaryUncertainMinority =
    boundaryUncertainCount > 0 && !boundaryUncertainMajority;

  const curveMetaSummary = (() => {
    if (!selectedCycle) return '';
    if (
      selectedCycle.first_remaining_percent !== null &&
      selectedCycle.first_remaining_percent !== undefined &&
      selectedCycle.last_remaining_percent !== null &&
      selectedCycle.last_remaining_percent !== undefined
    ) {
      return `${formatSourcePercent(selectedCycle.first_remaining_percent)} → ${formatSourcePercent(selectedCycle.last_remaining_percent)}`;
    }
    return '';
  })();

  const selectedUnmatched = selectedCycle?.scope_match_status === 'unmatched';
  const totalCycleRequests = selectedCycle?.usage.requests ?? 0;
  const countedYieldRequests = matchedDetail?.yield.valid_requests ?? 0;
  const excludedYieldRequests = Math.max(0, totalCycleRequests - countedYieldRequests);
  const showReconcileRow = Boolean(
    selectedCycle &&
      matchedDetail &&
      !matchedDetail.degraded_reason &&
      !selectedUnmatched &&
      totalCycleRequests > 0
  );
  const broaderDrilldownScope = Boolean(selectedCycle && isBroadDrilldownScope(selectedCycle));

  const detailSection = selectedCycle ? (
    <DrawerSectionCard
      title={t('quota_history.detail_section_title')}
      titleBadge={
        <InfoTooltip
          content={t('quota_history.scope_tooltip')}
          ariaLabel={t('quota_history.scope_disclaimer')}
        />
      }
      metaActions={(() => {
        if (selectedUnmatched) return null;
        const cycleUrl = buildQuotaHistoryDrilldownUrl(
          target,
          selectedCycle.actual_start_ms,
          selectedCycle.effective_end_ms,
          selectedCycle.model_ids
        );
        if (!cycleUrl) return null;
        return (
          <Button
            type="button"
            variant="secondary"
            size="xs"
            onClick={() => handleDrillToMonitoring(cycleUrl)}
            title={
              broaderDrilldownScope
                ? t('quota_history.drill_broader_scope_hint')
                : t('quota_history.drill_cycle_requests')
            }
            data-testid="quota-history-drill-cycle-btn"
          >
            <IconExternalLink size={12} />
            {broaderDrilldownScope
              ? t('quota_history.drill_cycle_requests_broad')
              : t('quota_history.drill_cycle_requests')}
          </Button>
        );
      })()}
      dataAttributes={{ 'data-testid': 'quota-history-detail-section' }}
    >
      {detailLoading ? (
        <div className={styles.loadingState}>
          <LoadingSpinner />
        </div>
      ) : detailError ? (
        <DrawerNotice tone="danger" role="alert" testId="quota-history-detail-error">
          <div className={styles.noticeRow}>
            <span>{detailError}</span>
            <Button
              type="button"
              variant="secondary"
              size="xs"
              onClick={() => void handleSelectCycle(selectedCycle)}
            >
              {t('common.retry')}
            </Button>
          </div>
        </DrawerNotice>
      ) : matchedDetail ? (
        <div className={styles.detailStack}>
          {selectedCycle.scope_match_status === 'partial' ? (
            <DrawerNotice tone="warning" testId="quota-history-scope-status">
              {t('quota_history.scope_status_partial', {
                count: formatCompactNumber(selectedCycle.unmatched_requests ?? 0),
              })}
            </DrawerNotice>
          ) : selectedUnmatched ? (
            <DrawerNotice tone="warning" testId="quota-history-scope-status">
              {t('quota_history.scope_status_unmatched')}
            </DrawerNotice>
          ) : null}

          {matchedDetail.degraded_reason ? (
            <DrawerNotice tone="warning" testId="quota-history-degraded-notice">
              {t('quota_history.detail_degraded_truncated')}
            </DrawerNotice>
          ) : null}

          {!matchedDetail.degraded_reason &&
          !selectedUnmatched &&
          !matchedDetail.yield.eligible &&
          matchedDetail.yield.ineligible_reason ? (
            <DrawerNotice tone="warning" testId="quota-history-yield-ineligible">
              {t(`quota_history.ineligible_${matchedDetail.yield.ineligible_reason}`, {
                defaultValue: t('quota_history.ineligible_generic'),
              })}
            </DrawerNotice>
          ) : null}

          {!matchedDetail.degraded_reason ? (
            <>
              <div className={styles.yieldStrip} data-testid="quota-history-yield-grid">
                <div className={styles.yieldMetric}>
                  <span className={styles.yieldMetricLabel}>
                    {t('quota_history.metric_tokens_label')}
                  </span>
                  <strong className={styles.yieldMetricValue}>
                    {!selectedUnmatched &&
                    matchedDetail.yield.tokens_per_pp !== null &&
                    matchedDetail.yield.tokens_per_pp !== undefined
                      ? formatCompactNumber(Math.round(matchedDetail.yield.tokens_per_pp))
                      : UNAVAILABLE_COST_DISPLAY}
                  </strong>
                  {!selectedUnmatched && matchedDetail.yield.valid_requests > 0 ? (
                    <span className={styles.yieldMetricMeta}>
                      {t('quota_history.metric_valid_sum', {
                        value: formatCompactNumber(matchedDetail.yield.valid_tokens),
                      })}
                    </span>
                  ) : null}
                </div>

                <div className={styles.yieldMetric}>
                  <span className={styles.yieldMetricLabel}>
                    {t('quota_history.metric_requests_label')}
                  </span>
                  <strong className={styles.yieldMetricValue}>
                    {!selectedUnmatched &&
                    matchedDetail.yield.requests_per_pp !== null &&
                    matchedDetail.yield.requests_per_pp !== undefined
                      ? matchedDetail.yield.requests_per_pp >= 10
                        ? matchedDetail.yield.requests_per_pp.toFixed(1)
                        : matchedDetail.yield.requests_per_pp.toFixed(2)
                      : UNAVAILABLE_COST_DISPLAY}
                  </strong>
                  {!selectedUnmatched && matchedDetail.yield.valid_requests > 0 ? (
                    <span className={styles.yieldMetricMeta}>
                      {t('quota_history.metric_valid_sum', {
                        value: formatRequestCount(matchedDetail.yield.valid_requests),
                      })}
                    </span>
                  ) : null}
                </div>

                <div className={styles.yieldMetric}>
                  <span className={styles.yieldMetricLabelRow}>
                    <span className={styles.yieldMetricLabel}>
                      {t('quota_history.metric_cost_label')}
                    </span>
                    {costCoverageTooltip ? (
                      <InfoTooltip
                        content={costCoverageTooltip}
                        ariaLabel={t('quota_history.metric_cost_label')}
                      />
                    ) : null}
                  </span>
                  <strong className={styles.yieldMetricValue}>
                    {!selectedUnmatched &&
                    matchedDetail.yield.cost_per_pp !== null &&
                    matchedDetail.yield.cost_per_pp !== undefined
                      ? formatUsageUsd(matchedDetail.yield.cost_per_pp)
                      : UNAVAILABLE_COST_DISPLAY}
                  </strong>
                  {!selectedUnmatched ? (
                    <span className={styles.yieldMetricMeta}>
                      {matchedDetail.yield.cost_coverage === 'complete' &&
                      matchedDetail.yield.valid_cost_usd !== null &&
                      matchedDetail.yield.valid_cost_usd !== undefined
                        ? t('quota_history.metric_valid_sum', {
                            value: formatUsageUsd(matchedDetail.yield.valid_cost_usd),
                          })
                        : t(`quota_history.cost_coverage_${matchedDetail.yield.cost_coverage}`, {
                            defaultValue: t('quota_history.cost_coverage_unavailable'),
                          })}
                    </span>
                  ) : null}
                </div>
              </div>

              {showReconcileRow && excludedYieldRequests > 0 ? (
                <div
                  className={styles.yieldReconcileRow}
                  data-testid="quota-history-yield-reconcile"
                >
                  <span>
                    {t('quota_history.yield_reconcile_summary', {
                      total: formatCompactNumber(totalCycleRequests),
                      counted: formatCompactNumber(countedYieldRequests),
                      excluded: formatCompactNumber(excludedYieldRequests),
                    })}
                  </span>
                  <InfoTooltip
                    content={t('quota_history.yield_reconcile_tooltip')}
                    ariaLabel={t('quota_history.yield_reconcile_label')}
                  />
                </div>
              ) : null}

              {matchedDetail.curve_points.length > 0 ? (
                <div className={styles.curvePanel}>
                  <div className={styles.subHeader}>
                    <span className={styles.subHeaderTitle}>{t('quota_history.curve_title')}</span>
                    {curveMetaSummary ? (
                      <span className={styles.subHeaderMeta}>{curveMetaSummary}</span>
                    ) : null}
                  </div>
                  <QuotaRemainingCurveChart
                    points={matchedDetail.curve_points}
                    locale={i18n.language}
                  />
                </div>
              ) : null}

              {hasSegmentsToInspect ? (
                <div className={styles.segmentsDisclosure}>
                  <button
                    type="button"
                    className={styles.segmentsToggleRow}
                    aria-expanded={segmentsExpanded}
                    onClick={toggleSegmentsExpanded}
                    data-testid="quota-history-segments-toggle"
                  >
                    <div className={styles.segmentsToggleMain}>
                      <span className={styles.segmentsToggleTitle}>
                        {t('quota_history.segments_toggle_title', {
                          count: allSegments.length,
                        })}
                      </span>
                      {matchedDetail.yield.break_segment_count > 0 ? (
                        <span className={styles.segBadgeWarning}>
                          {t('quota_history.segments_breaks_summary', {
                            count: matchedDetail.yield.break_segment_count,
                          })}
                        </span>
                      ) : (
                        <span className={styles.segmentsToggleHint}>
                          {t('quota_history.segments_toggle_hint')}
                        </span>
                      )}
                    </div>
                    <span className={styles.segmentsToggleAction}>
                      <span>
                        {segmentsExpanded
                          ? t('quota_history.segments_collapse')
                          : t('quota_history.segments_expand')}
                      </span>
                      <IconChevronDown
                        size={14}
                        className={[
                          styles.segmentsChevron,
                          segmentsExpanded ? styles.segmentsChevronOpen : '',
                        ]
                          .filter(Boolean)
                          .join(' ')}
                        aria-hidden="true"
                      />
                    </span>
                  </button>

                  {segmentsExpanded ? (
                    <div className={styles.segmentsBody}>
                      {matchedDetail.yield.break_segment_count > 0 ||
                      broaderDrilldownScope ||
                      boundaryUncertainMinority ? (
                        <div className={styles.segmentsControlsBar}>
                          {matchedDetail.yield.break_segment_count > 0 ? (
                            <div className={styles.segmentsFilterGroup} role="group">
                              <button
                                type="button"
                                className={[
                                  styles.segmentsFilterChip,
                                  !breaksOnlyFilter ? styles.segmentsFilterChipActive : '',
                                ]
                                  .filter(Boolean)
                                  .join(' ')}
                                onClick={() => handleToggleBreaksOnly(false)}
                                data-testid="quota-history-segments-filter-all"
                              >
                                {t('quota_history.segments_filter_all', {
                                  count: allSegments.length,
                                })}
                              </button>
                              <button
                                type="button"
                                className={[
                                  styles.segmentsFilterChip,
                                  breaksOnlyFilter ? styles.segmentsFilterChipActive : '',
                                ]
                                  .filter(Boolean)
                                  .join(' ')}
                                onClick={() => handleToggleBreaksOnly(true)}
                                data-testid="quota-history-segments-filter-breaks"
                              >
                                {t('quota_history.segments_filter_breaks', {
                                  count: matchedDetail.yield.break_segment_count,
                                })}
                              </button>
                            </div>
                          ) : null}
                          <span className={styles.segmentsCountMeta}>
                            {t('quota_history.segments_showing_count', {
                              shown: visibleSegments.length,
                              total: filteredSegments.length,
                            })}
                          </span>
                        </div>
                      ) : null}

                      {boundaryUncertainMinority ? (
                        <div
                          className={styles.segmentsInfoBar}
                          data-testid="quota-history-boundary-summary"
                        >
                          <IconInfo size={13} aria-hidden="true" />
                          <span>
                            {t('quota_history.boundary_uncertain_summary', {
                              count: boundaryUncertainCount,
                            })}
                          </span>
                        </div>
                      ) : null}

                      {broaderDrilldownScope ? (
                        <div className={styles.segmentsScopeHint}>
                          <IconInfo size={13} aria-hidden="true" />
                          <span>{t('quota_history.drill_broader_scope_hint')}</span>
                        </div>
                      ) : null}

                      {visibleSegments.length > 0 ? (
                        <div className={styles.segmentTableWrap}>
                          <table
                            className={styles.segmentTable}
                            data-testid="quota-history-segments-table"
                          >
                            <thead>
                              <tr>
                                <th>{t('quota_history.col_interval')}</th>
                                <th className={styles.numCol}>{t('quota_history.col_drop')}</th>
                                <th className={styles.numCol}>{t('quota_history.col_tokens')}</th>
                                <th className={styles.numCol}>
                                  {t('quota_history.col_requests')}
                                </th>
                                <th className={styles.numCol}>{t('quota_history.col_cost')}</th>
                                <th
                                  className={styles.actionCol}
                                  aria-label={t('common.actions')}
                                />
                              </tr>
                            </thead>
                            <tbody>
                              {visibleSegments.map((seg) => {
                                const isBreak = seg.kind === 'break';
                                const segmentUrl =
                                  seg.requests > 0 && !selectedUnmatched
                                    ? buildQuotaHistoryDrilldownUrl(
                                        target,
                                        seg.from_ms + 1,
                                        seg.to_ms + 1,
                                        selectedCycle.model_ids,
                                        {
                                          startMs: selectedCycle.actual_start_ms,
                                          endMs: selectedCycle.effective_end_ms,
                                        }
                                      )
                                    : null;
                                return (
                                  <tr
                                    key={seg.index}
                                    className={isBreak ? styles.breakRow : undefined}
                                    data-testid={`quota-segment-row-${seg.index}`}
                                  >
                                    <td className={styles.intervalCell}>
                                      <span>
                                        {formatSegmentInterval(
                                          seg.from_ms,
                                          seg.to_ms,
                                          i18n.language
                                        )}
                                      </span>
                                      {isBreak ? (
                                        <span className={styles.segBadgeWarning}>
                                          {t(`quota_history.break_reason_${seg.break_reason}`, {
                                            defaultValue: t('quota_history.break_reason_generic'),
                                          })}
                                        </span>
                                      ) : boundaryUncertainMinority && seg.boundary_uncertain ? (
                                        <span
                                          className={styles.boundaryDot}
                                          title={t('quota_history.boundary_uncertain_hint', {
                                            count: seg.boundary_event_count ?? 1,
                                          })}
                                        />
                                      ) : null}
                                    </td>
                                    <td className={styles.numCol}>
                                      {seg.start_remaining_percent !== null &&
                                      seg.start_remaining_percent !== undefined &&
                                      seg.end_remaining_percent !== null &&
                                      seg.end_remaining_percent !== undefined ? (
                                        <span className={styles.dropCell}>
                                          {seg.drop_pp !== null && seg.drop_pp !== undefined
                                            ? formatDropPercent(seg.drop_pp)
                                            : '—'}
                                          <small>
                                            {formatSourcePercent(seg.start_remaining_percent)}→
                                            {formatSourcePercent(seg.end_remaining_percent)}
                                          </small>
                                        </span>
                                      ) : (
                                        <span className={styles.dropCell}>—</span>
                                      )}
                                    </td>
                                    <td className={styles.numCol}>
                                      {formatCompactNumber(seg.total_tokens)}
                                    </td>
                                    <td className={styles.numCol}>
                                      {formatCompactNumber(seg.requests)}
                                    </td>
                                    <td className={styles.numCol}>
                                      {seg.cost_usd !== null && seg.cost_usd !== undefined
                                        ? formatUsageUsd(seg.cost_usd)
                                        : UNAVAILABLE_COST_DISPLAY}
                                    </td>
                                    <td className={styles.actionCol}>
                                      {segmentUrl ? (
                                        <button
                                          type="button"
                                          className={styles.drillLinkBtn}
                                          onClick={() => handleDrillToMonitoring(segmentUrl)}
                                          title={
                                            broaderDrilldownScope
                                              ? t('quota_history.drill_broader_scope_hint')
                                              : t('quota_history.drill_segment_requests')
                                          }
                                          data-testid={`quota-segment-drill-${seg.index}`}
                                        >
                                          <IconExternalLink size={13} />
                                        </button>
                                      ) : null}
                                    </td>
                                  </tr>
                                );
                              })}
                            </tbody>
                          </table>
                        </div>
                      ) : null}

                      {hiddenSegmentsCount > 0 ? (
                        <div className={styles.segmentsPagerRow}>
                          <span className={styles.segmentsCountMeta}>
                            {t('quota_history.segments_showing_count', {
                              shown: visibleSegments.length,
                              total: filteredSegments.length,
                            })}
                          </span>
                          <div className={styles.segmentsPagerActions}>
                            {hiddenSegmentsCount > SEGMENTS_BATCH_SIZE ? (
                              <Button
                                type="button"
                                variant="secondary"
                                size="xs"
                                onClick={handleShowMoreSegments}
                                data-testid="quota-history-segments-show-more"
                              >
                                {t('quota_history.segments_show_next_batch', {
                                  count: nextBatchCount,
                                })}
                              </Button>
                            ) : null}
                            <Button
                              type="button"
                              variant="ghost"
                              size="xs"
                              onClick={handleShowAllSegments}
                              data-testid="quota-history-segments-show-all"
                            >
                              {t('quota_history.segments_show_remaining', {
                                count: hiddenSegmentsCount,
                              })}
                            </Button>
                          </div>
                        </div>
                      ) : null}

                      {hasPartitionFootnotes || boundaryUncertainMajority ? (
                        <div className={styles.partitionFootnotes}>
                          {matchedDetail.pre_baseline.requests > 0 ? (
                            <div
                              className={styles.partitionFootnoteRow}
                              data-testid="quota-segment-pre-baseline"
                            >
                              <span className={styles.partitionFootnoteLabel}>
                                {t('quota_history.partition_pre_baseline_note')}
                              </span>
                              <span className={styles.partitionFootnoteValue}>
                                {formatCompactNumber(matchedDetail.pre_baseline.total_tokens)} Token ·{' '}
                                {formatRequestCount(matchedDetail.pre_baseline.requests)}
                                {matchedDetail.pre_baseline.cost_usd !== null &&
                                matchedDetail.pre_baseline.cost_usd !== undefined
                                  ? ` · ${formatUsageUsd(matchedDetail.pre_baseline.cost_usd)}`
                                  : ''}
                              </span>
                            </div>
                          ) : null}
                          {matchedDetail.pending_tail.requests > 0 ? (
                            <div
                              className={styles.partitionFootnoteRow}
                              data-testid="quota-segment-pending-tail"
                            >
                              <span className={styles.partitionFootnoteLabel}>
                                {t('quota_history.partition_pending_tail_note')}
                              </span>
                              <span className={styles.partitionFootnoteValue}>
                                {formatCompactNumber(matchedDetail.pending_tail.total_tokens)} Token ·{' '}
                                {formatRequestCount(matchedDetail.pending_tail.requests)}
                                {matchedDetail.pending_tail.cost_usd !== null &&
                                matchedDetail.pending_tail.cost_usd !== undefined
                                  ? ` · ${formatUsageUsd(matchedDetail.pending_tail.cost_usd)}`
                                  : ''}
                              </span>
                            </div>
                          ) : null}
                          {boundaryUncertainMajority ? (
                            <div
                              className={styles.partitionScopeNote}
                              data-testid="quota-history-boundary-summary"
                            >
                              {t('quota_history.boundary_uncertain_method_note')}
                            </div>
                          ) : null}
                        </div>
                      ) : null}
                    </div>
                  ) : null}
                </div>
              ) : null}
            </>
          ) : null}
        </div>
      ) : null}
    </DrawerSectionCard>
  ) : null;

  return (
    <div className={styles.panelRoot} data-testid={testId}>
      <div className={styles.toolbar} data-testid="quota-history-toolbar">
        <div className={styles.toolbarSelectors}>
          {windows.length > 0 ? (
            <Select
              value={activeWindow ? String(activeWindow.logical_window_id) : ''}
              onChange={handleWindowChange}
              ariaLabel={t('quota_history.window_selector_label')}
              options={[
                ...(!activeWindow
                  ? [
                      {
                        value: '',
                        label: t('quota_history.window_selector_placeholder'),
                      },
                    ]
                  : []),
                ...windows.map((win) => ({
                  value: String(win.logical_window_id),
                  label: formatQuotaWindowOptionLabel(win, {
                    translate: translateWindow,
                    allWindows: windows,
                  }),
                })),
              ]}
            />
          ) : null}
          {activeWindow && activeWindow.activations.length > 1 ? (
            <Select
              value={selectedActivationId ? String(selectedActivationId) : 'all'}
              onChange={handleActivationChange}
              ariaLabel={t('quota_history.activation_selector_label')}
              options={[
                { value: 'all', label: t('quota_history.activation_all') },
                ...activeWindow.activations.map((act) => ({
                  value: String(act.id),
                  label: t('quota_history.activation_gen_option', {
                    gen: act.generation,
                    count: act.cycle_count,
                  }),
                })),
              ]}
            />
          ) : null}
        </div>
        <SegmentedTabs
          items={daysOptions}
          activeTab={days}
          onChange={(next: QuotaHistoryDaysOption) => setDays(next)}
          variant="joined"
          size="sm"
          ariaLabel={t('quota_history.range_selector_label')}
        />
      </div>

      {refreshError ? (
        <DrawerNotice tone="warning" role="alert" testId="quota-history-refresh-error">
          <div className={styles.noticeRow}>
            <span>{refreshError}</span>
            <Button
              type="button"
              variant="secondary"
              size="xs"
              onClick={handleRetryCurrentScope}
              data-testid="quota-history-retry-btn"
            >
              {t('common.retry')}
            </Button>
          </div>
        </DrawerNotice>
      ) : null}

      {loading ? (
        <div className={styles.loadingState} data-testid="quota-history-loading">
          <LoadingSpinner />
        </div>
      ) : error ? (
        <DrawerNotice tone="danger" role="alert" testId="quota-history-error">
          <div className={styles.noticeRow}>
            <span>{error}</span>
            <Button
              type="button"
              variant="secondary"
              size="xs"
              onClick={handleRetryCurrentScope}
              data-testid="quota-history-retry-btn"
            >
              {t('common.retry')}
            </Button>
          </div>
        </DrawerNotice>
      ) : windows.length === 0 || cycles.length === 0 ? (
        <DrawerEmptyBox>
          <div className={styles.emptyState} data-testid="quota-history-empty">
            <strong>
              {explicitWindowNoMatch
                ? t('quota_history.window_no_match_title')
                : t('quota_history.empty_title')}
            </strong>
            <span>
              {explicitWindowNoMatch
                ? t('quota_history.window_no_match_desc')
                : t('quota_history.empty_desc')}
            </span>
          </div>
        </DrawerEmptyBox>
      ) : (
        <>
          {cyclesSection}
          {detailSection}
        </>
      )}
    </div>
  );
}
