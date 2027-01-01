import { useCallback, useMemo, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { usePageTransitionLayer } from '@/components/common/PageTransitionLayer';
import { EmptyState } from '@/components/ui/EmptyState';
import { IconInfo, IconShield, IconTriangleAlert } from '@/components/ui/icons';
import { UsageCoverageWarning } from '@/components/usage/UsageCoverageWarning';
import { useHeaderRefresh } from '@/hooks/useHeaderRefresh';
import { useRequestMonitoringAvailability } from '@/hooks/useRequestMonitoringAvailability';
import { downloadBlob } from '@/utils/download';
import { AnalyticsFilterToolbar } from './components/AnalyticsFilterToolbar';
import { EfficiencyTab, type EfficiencyDimension } from './components/EfficiencyTab';
import { EntityDetailDrawer, type EntityDrawerTarget } from './components/EntityDetailDrawer';
import { HeatmapTab } from './components/HeatmapTab';
import { InsightsTab } from './components/InsightsTab';
import { MonitoringPausedNotice } from './components/MonitoringPausedNotice';
import { PerformanceTab } from './components/PerformanceTab';
import { StabilityTab } from './components/StabilityTab';
import { SessionsTab } from './components/SessionsTab';
import {
  QuotaHistoryDrawer,
  type QuotaHistoryTargetContext,
} from '@/features/quota-history';
import { resolveQuotaHistoryTargetForCubeRow } from './model/quotaHistoryTarget';
import { useUsageAnalytics } from './hooks/useUsageAnalytics';
import { useSessions } from './hooks/useSessions';
import {
  buildSessionsCsvExport,
  buildUsageAnalyticsCsvExport,
  hasUsageAnalyticsCsvExportData,
} from './model/csvExport';
import type { CubeEntityRow } from './model/cubePivot';
import { PricingUnavailableContext } from './model/displayHelpers';
import styles from './UsageAnalyticsPage.module.scss';
function UsageAnalyticsPageInner() {
  const { t, i18n } = useTranslation();
  const monitoringAvailability = useRequestMonitoringAvailability();
  const usage = useUsageAnalytics({
    language: i18n.language,
    totalLabel: t('usage_analytics.group_by_total'),
    otherLabel: t('usage_analytics.other_bucket'),
  });
  const sessions = useSessions(usage);
  const pricingUnavailable = Boolean(
    usage.pricingUnavailable || usage.coverage?.pricing_unavailable
  );
  const pageTransitionLayer = usePageTransitionLayer();
  const isCurrentLayer = pageTransitionLayer
    ? (pageTransitionLayer.isCurrentLayer ?? pageTransitionLayer.status === 'current')
    : true;
  const isCubeBackedTab = usage.activeTab === 'insights' || usage.activeTab === 'efficiency';
  const drawerScopeKey = `${usage.analyticsSecurityScopeKey ?? ''}|${usage.activeTab}|${
    isCubeBackedTab
      ? `${usage.cube ? '1' : '0'}|${usage.cubeDataStale ? '1' : '0'}`
      : `${usage.telemetryData ? '1' : '0'}|${usage.telemetryDataStale ? '1' : '0'}`
  }`;
  type DrawerSelection =
    | {
        kind: 'cube';
        dimension: 'model' | 'provider' | 'apiKey' | 'credential';
        id: string;
        source: 'rankings' | 'workbench';
      }
    | { kind: 'client'; category: string };
  const [drawerState, setDrawerState] = useState<{
    scopeKey: string;
    selection: DrawerSelection | null;
  }>({ scopeKey: drawerScopeKey, selection: null });
  const quotaHistoryReady =
    monitoringAvailability.available && Boolean(monitoringAvailability.serviceBase?.trim());
  const quotaHistoryScopeKey = `${usage.analyticsSecurityScopeKey ?? ''}|${
    quotaHistoryReady ? monitoringAvailability.serviceBase : ''
  }`;
  const [quotaHistoryState, setQuotaHistoryState] = useState<{
    scopeKey: string;
    target: QuotaHistoryTargetContext | null;
  }>({ scopeKey: quotaHistoryScopeKey, target: null });
  if (drawerState.scopeKey !== drawerScopeKey) {
    setDrawerState({ scopeKey: drawerScopeKey, selection: null });
  }
  if (quotaHistoryState.scopeKey !== quotaHistoryScopeKey) {
    setQuotaHistoryState({ scopeKey: quotaHistoryScopeKey, target: null });
  }
  const activeSelection = drawerState.scopeKey === drawerScopeKey ? drawerState.selection : null;
  const activeQuotaHistoryTarget =
    quotaHistoryReady && quotaHistoryState.scopeKey === quotaHistoryScopeKey
      ? quotaHistoryState.target
      : null;

  const handleOpenCredentialQuotaHistory = useCallback(
    (row: CubeEntityRow) => {
      if (!quotaHistoryReady) return;
      const resolvedTarget = resolveQuotaHistoryTargetForCubeRow(
        row,
        usage.credentialDisplayContext
      );
      if (!resolvedTarget) return;
      setDrawerState({ scopeKey: drawerScopeKey, selection: null });
      setQuotaHistoryState({
        scopeKey: quotaHistoryScopeKey,
        target: resolvedTarget,
      });
    },
    [drawerScopeKey, quotaHistoryReady, quotaHistoryScopeKey, usage.credentialDisplayContext]
  );
  const inspectedEntity = useMemo<EntityDrawerTarget | null>(() => {
    if (!activeSelection) return null;
    if (activeSelection.kind === 'client') {
      const liveClient = usage.clientsData?.categories.find(
        (item) => item.category === activeSelection.category
      );
      return liveClient
        ? { kind: 'client', row: liveClient, coverage: usage.clientsData?.coverage ?? null }
        : null;
    }
    const sourceRankings =
      activeSelection.source === 'workbench'
        ? (usage.workbenchRankings ?? usage.rankings)
        : usage.rankings;
    const rows =
      activeSelection.dimension === 'model'
        ? sourceRankings.models
        : activeSelection.dimension === 'provider'
          ? sourceRankings.providers
          : activeSelection.dimension === 'apiKey'
            ? sourceRankings.apiKeys
            : sourceRankings.credentials;
    const liveRow = rows.find((item) => item.id === activeSelection.id);
    return liveRow ? { kind: 'cube', row: liveRow, source: activeSelection.source } : null;
  }, [activeSelection, usage.clientsData, usage.rankings, usage.workbenchRankings]);
  const setInspectedEntity = useCallback(
    (target: EntityDrawerTarget | null) => {
      if (!target) {
        setDrawerState({ scopeKey: drawerScopeKey, selection: null });
        return;
      }
      const selection: DrawerSelection =
        target.kind === 'client'
          ? { kind: 'client', category: target.row.category }
          : {
              kind: 'cube',
              dimension: target.row.dimension,
              id: target.row.id,
              source: target.source ?? 'rankings',
            };
      setQuotaHistoryState({ scopeKey: quotaHistoryScopeKey, target: null });
      setDrawerState({ scopeKey: drawerScopeKey, selection });
    },
    [drawerScopeKey, quotaHistoryScopeKey]
  );
  const [perfTableView, setPerfTableView] = useState<'cross_provider' | 'dimension'>(
    'cross_provider'
  );
  const [efficiencyDimension, setEfficiencyDimension] = useState<EfficiencyDimension>('models');
  const [efficiencyIncludePartial, setEfficiencyIncludePartial] = useState(false);
  useHeaderRefresh(usage.refresh, isCurrentLayer);
  const sessionPage = sessions.snapshot?.pages[sessions.snapshot.page];
  const insightsFocusDimension: 'apiKeys' | 'models' | 'credentials' =
    usage.focusHint === 'models' || usage.focusHint === 'credentials'
      ? usage.focusHint
      : 'apiKeys';

  const hasExportableCsv = useMemo(() => {
    if (usage.activeTab === 'sessions') {
      return Boolean(sessionPage && sessionPage.rows.length > 0);
    }
    return hasUsageAnalyticsCsvExportData({
      activeTab: usage.activeTab,
      timeline: [],
      modelRows: [],
      apiKeyRows: [],
      credentialRows: [],
      providerRows: [],
      heatmap: usage.heatmap,
      cubeApiKeyRows: usage.rankings.apiKeys,
      cubeModelRows: usage.rankings.models,
      cubeProviderRows: usage.rankings.providers,
      cubeCredentialRows: usage.rankings.credentials,
      cubeTrend: usage.activeTab === 'performance' ? usage.latencyTrendSeries : null,
      insightsFocusDimension,
      telemetry: usage.telemetryData,
      telemetryTableView: perfTableView,
      efficiencyDimension,
      efficiencyIncludePartial,
    });
  }, [
    efficiencyDimension,
    efficiencyIncludePartial,
    insightsFocusDimension,
    perfTableView,
    sessionPage,
    usage.activeTab,
    usage.heatmap,
    usage.latencyTrendSeries,
    usage.rankings.apiKeys,
    usage.rankings.credentials,
    usage.rankings.models,
    usage.rankings.providers,
    usage.telemetryData,
  ]);

  const canExportCsv = Boolean(
    hasExportableCsv &&
      (usage.activeTab === 'sessions'
        ? !sessions.loading
        : !usage.activeDataStale && !usage.isTransitioning)
  );
  const handleExportCsv = useCallback(() => {
    if (!canExportCsv) return;
    const csvExport =
      usage.activeTab === 'sessions'
        ? buildSessionsCsvExport(
            sessionPage,
            (sessions.snapshot?.page ?? 0) + 1,
            sessions.sort,
            usage.browserTimeZone
          )
        : buildUsageAnalyticsCsvExport({
            activeTab: usage.activeTab,
            timeline: [],
            modelRows: [],
            apiKeyRows: [],
            credentialRows: [],
            providerRows: [],
            heatmap: usage.heatmap,
            cubeApiKeyRows: usage.rankings.apiKeys,
            cubeModelRows: usage.rankings.models,
            cubeProviderRows: usage.rankings.providers,
            cubeCredentialRows: usage.rankings.credentials,
            cubeTrend: usage.activeTab === 'performance' ? usage.latencyTrendSeries : usage.trendSeries,
            insightsFocusDimension,
            telemetry: usage.telemetryData,
            telemetryTableView: perfTableView,
            efficiencyDimension,
            efficiencyIncludePartial,
            pricingUnavailable,
            timeRange: usage.filters.timeRange,
          });
    if (!csvExport) return;
    downloadBlob({
      filename: csvExport.filename,
      blob: new Blob([csvExport.content], { type: 'text/csv;charset=utf-8' }),
    });
  }, [
    canExportCsv,
    efficiencyDimension,
    efficiencyIncludePartial,
    insightsFocusDimension,
    perfTableView,
    pricingUnavailable,
    sessionPage,
    sessions.snapshot?.page,
    sessions.sort,
    usage.activeTab,
    usage.browserTimeZone,
    usage.filters.timeRange,
    usage.heatmap,
    usage.latencyTrendSeries,
    usage.rankings.apiKeys,
    usage.rankings.credentials,
    usage.rankings.models,
    usage.rankings.providers,
    usage.telemetryData,
    usage.trendSeries,
  ]);

  const handleNarrowFromDrawer = useCallback(
    (target: EntityDrawerTarget) => {
      if (target.kind === 'client') {
        usage.toggleFilterDimension('clientCategory', target.row.category);
      } else {
        const { row } = target;
        if (row.dimension === 'model') {
          usage.toggleFilterDimension('model', row.filterValue);
        } else if (row.dimension === 'provider') {
          usage.toggleFilterDimension('provider', row.filterValue);
        } else if (row.dimension === 'apiKey') {
          usage.toggleFilterDimension('apiKeyHash', row.filterValue);
        } else {
          usage.toggleFilterDimension('credential', row.filterValue);
        }
      }
      setInspectedEntity(null);
    },
    [setInspectedEntity, usage]
  );

  const isTelemetryTab = usage.activeTab === 'performance' || usage.activeTab === 'stability';
  const errorMessage = usage.apiKeyResolutionFailed
    ? t('usage_analytics.api_key_deep_link_error')
    : usage.error;
  const showTelemetryError =
    isTelemetryTab &&
    Boolean(usage.telemetryError) &&
    usage.telemetryError !== errorMessage;
  const showEmptyWorkspaceBanner =
    usage.activeTab !== 'sessions' &&
    !usage.loading &&
    !errorMessage &&
    !showTelemetryError &&
    (usage.activeTab === 'rhythm'
      ? !usage.rhythmCubeLoading &&
        !usage.rhythmCubeError &&
        usage.summary.requestCount === 0 &&
        usage.heatmap.length === 0 &&
        !(usage.rhythmCoaxialBuckets?.some((b) => b.calls > 0))
      : isTelemetryTab
        ? !usage.telemetryLoading &&
          !usage.isCubeFiltered &&
          (usage.telemetryData?.summary.total_calls ?? 0) === 0
        : !usage.isCubeFiltered && usage.headlineMetrics.calls === 0);
  const toolbarUsage =
    usage.activeTab === 'sessions'
      ? {
          ...usage,
          loading: sessions.loading,
          activeDataStale: false,
          isTransitioning: false,
          lastRefreshedAt: sessionPage ? new Date(sessionPage.generated_at_ms) : null,
        }
      : usage;
  const viewportTransitioning =
    usage.activeTab !== 'sessions' &&
    usage.activeTab !== 'rhythm' &&
    usage.isTransitioning;
  return (
    <PricingUnavailableContext.Provider value={pricingUnavailable}>
      <div className={styles.page}>
        <AnalyticsFilterToolbar
          usage={toolbarUsage}
          advancedOpen={usage.advancedOpen}
          onToggleAdvanced={() => usage.setAdvancedOpen(!usage.advancedOpen)}
          onExportCsv={handleExportCsv}
          canExportCsv={canExportCsv}
        />
        {usage.unavailableReason === 'monitoring_disabled' ? <MonitoringPausedNotice /> : null}

        {errorMessage || showTelemetryError ? (
          <div className={styles.alertStack}>
            {errorMessage ? (
              <section className={styles.alertPanel} role="alert">
                <IconShield size={22} />
                <div>
                  <strong>{t('usage_analytics.error_title')}</strong>
                  <span>{errorMessage}</span>
                </div>
              </section>
            ) : null}
            {showTelemetryError ? (
              <div className={styles.alertPanel} role="alert" data-testid="telemetry-error-banner">
                <IconTriangleAlert size={18} />
                <div>
                  <strong>{t('usage_analytics.telemetry_error_title')}</strong>
                  <span>{usage.telemetryError}</span>
                </div>
              </div>
            ) : null}
          </div>
        ) : null}

        {usage.activeTab !== 'sessions' ? (
          <UsageCoverageWarning
            coverage={usage.coverage ?? undefined}
            t={t}
            storageKey="usageAnalytics.coverage_warning_dismissed"
          />
        ) : null}

        {isCubeBackedTab && usage.cubeCoarsened ? (
          <section className={styles.noticeBanner} data-testid="cube-coarsened-banner">
            <IconInfo size={16} />
            <span>
              {t('usage_analytics.cube_coarsened_notice', {
                granularity: t(`usage_analytics.granularity_${usage.cubeResolvedGranularity}`),
              })}
            </span>
          </section>
        ) : null}

        {isCubeBackedTab && usage.headlineMetrics.historicalBandingPartial ? (
          <section className={styles.noticeBanner} data-testid="cube-partial-banding-banner">
            <IconInfo size={16} />
            <span>{t('usage_analytics.historical_banding_partial_notice')}</span>
          </section>
        ) : null}

        {showEmptyWorkspaceBanner ? (
          <EmptyState
            variant="inline"
            title={t('usage_analytics.empty_title')}
            description={t('usage_analytics.empty_body')}
          />
        ) : null}

        <div
          className={[
            styles.tabViewport,
            viewportTransitioning ? styles.tabViewportTransitioning : '',
          ]
            .filter(Boolean)
            .join(' ')}
          aria-busy={viewportTransitioning || undefined}
        >
          <div className={styles.tabViewportContent}>
            {usage.activeTab === 'insights' ? (
              <InsightsTab usage={usage} onInspectEntity={setInspectedEntity} />
            ) : null}

            {usage.activeTab === 'efficiency' ? (
              <EfficiencyTab
                usage={usage}
                dimension={efficiencyDimension}
                onDimensionChange={setEfficiencyDimension}
                includePartial={efficiencyIncludePartial}
                onIncludePartialChange={setEfficiencyIncludePartial}
                onInspectEntity={setInspectedEntity}
                onInspectQuotaHistory={
                  quotaHistoryReady ? handleOpenCredentialQuotaHistory : undefined
                }
              />
            ) : null}
            {usage.activeTab === 'performance' ? (
              <PerformanceTab
                usage={usage}
                onInspectEntity={setInspectedEntity}
                matrixViewMode={perfTableView}
                onMatrixViewModeChange={setPerfTableView}
                suppressErrorBanner
              />
            ) : null}

            {usage.activeTab === 'stability' ? (
              <StabilityTab usage={usage} suppressErrorBanner />
            ) : null}

            {usage.activeTab === 'sessions' ? <SessionsTab state={sessions} /> : null}

            {usage.activeTab === 'rhythm' ? (
              <HeatmapTab usage={usage} pricingUnavailable={pricingUnavailable} />
            ) : null}
          </div>
        </div>
        <EntityDetailDrawer
          target={inspectedEntity}
          onClose={() => setInspectedEntity(null)}
          bounds={usage.bounds}
          activeFilters={usage.filters}
          credentialDisplayContext={usage.credentialDisplayContext}
          pricingUnavailable={pricingUnavailable}
          onNarrowFilter={handleNarrowFromDrawer}
          quotaHistoryApiBase={monitoringAvailability.serviceBase}
          quotaHistoryReady={quotaHistoryReady}
        />
        <QuotaHistoryDrawer
          target={activeQuotaHistoryTarget}
          apiBaseOverride={monitoringAvailability.serviceBase}
          connectionReady={quotaHistoryReady}
          onClose={() => setQuotaHistoryState({ scopeKey: quotaHistoryScopeKey, target: null })}
        />
      </div>
    </PricingUnavailableContext.Provider>
  );
}

export function UsageAnalyticsPage() {
  return <UsageAnalyticsPageInner />;
}
