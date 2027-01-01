import { useTranslation } from 'react-i18next';
import { IconTriangleAlert } from '@/components/ui/icons';
import {
  ChartCardSkeleton,
  MetricSummaryGridSkeleton,
  WorkspaceTableSkeleton,
} from '@/components/ui/Skeleton';
import { PerformanceChart } from '../charts/PerformanceChart';
import type { UseUsageAnalyticsReturn } from '../hooks/useUsageAnalytics';
import type { EntityDrawerTarget } from './EntityDetailDrawer';
import { ModelProviderMatrixPanel } from './ModelProviderMatrixPanel';
import { PerformanceSummaryStrip } from './PerformanceSummaryStrip';
import { TelemetryCoverageBanner } from './TelemetryCoverageBanner';
import styles from '../UsageAnalyticsPage.module.scss';
export interface PerformanceTabProps {
  usage: UseUsageAnalyticsReturn;
  onInspectEntity?: (target: EntityDrawerTarget) => void;
  matrixViewMode?: 'cross_provider' | 'dimension';
  onMatrixViewModeChange?: (mode: 'cross_provider' | 'dimension') => void;
  suppressErrorBanner?: boolean;
}

export function PerformanceTab({
  usage,
  onInspectEntity,
  matrixViewMode,
  onMatrixViewModeChange,
  suppressErrorBanner = false,
}: PerformanceTabProps) {
  const { t } = useTranslation();
  const telemetry = usage.telemetryData;
  const summary = telemetry?.summary;
  const displayedDimension = telemetry?.dimension ?? usage.perfDimension;
  const effectiveSelectedDimension = usage.isTransitioning
    ? usage.perfDimension
    : displayedDimension;
  const effectiveTpsMode = telemetry?.tps_mode ?? usage.tpsMode;
  const displayedBounds = telemetry?.window
    ? { fromMs: telemetry.window.from_ms, toMs: telemetry.window.to_ms }
    : usage.bounds;
  const drilldownsDisabled = Boolean(usage.telemetryDataStale || usage.isTransitioning);
  const isInitialLoading = Boolean(
    usage.telemetryLoading && !telemetry && !usage.telemetryError && !usage.isTransitioning
  );
  const telemetryGranularity: 'hour' | 'day' =
    telemetry?.window.granularity === 'day'
      ? 'day'
      : telemetry?.window.granularity === 'hour'
        ? 'hour'
        : usage.resolvedGranularity;
  const hasTelemetryOnlyFilters =
    Boolean(usage.filters.searchQuery.trim()) ||
    (Boolean(usage.filters.clientCategory) && usage.filters.clientCategory !== 'all') ||
    (Boolean(usage.filters.authFile) && usage.filters.authFile !== 'all') ||
    usage.filters.minLatencyMs !== 'all' ||
    usage.filters.cacheStatus !== 'all';

  const perfCostCubeAligned = Boolean(
    !usage.cubeLoading &&
      !usage.telemetryLoading &&
      !usage.cubeDataStale &&
      !usage.telemetryDataStale &&
      usage.cube?.window &&
      telemetry?.window &&
      usage.cube.window.from_ms === telemetry.window.from_ms &&
      usage.cube.window.to_ms === telemetry.window.to_ms &&
      !telemetry.coverage?.is_truncated_by_retention &&
      usage.cube.coverage?.raw_complete === true &&
      !hasTelemetryOnlyFilters
  );

  return (
    <div
      className={styles.tabContent}
      aria-busy={usage.isTransitioning || isInitialLoading || undefined}
      data-testid="performance-tab"
    >
      {!suppressErrorBanner && usage.telemetryError ? (
        <div className={styles.alertPanel} role="alert" data-testid="telemetry-error-banner">
          <IconTriangleAlert size={18} />
          <div>
            <strong>{t('usage_analytics.telemetry_error_title')}</strong>
            <span>{usage.telemetryError}</span>
          </div>
        </div>
      ) : null}

      {isInitialLoading ? (
        <>
          <MetricSummaryGridSkeleton
            count={3}
            columns={3}
            label={t('common.loading')}
            testId="telemetry-kpi-skeleton"
          />
          <ChartCardSkeleton
            height={300}
            label={t('common.loading')}
            testId="telemetry-chart-skeleton"
          />
          <WorkspaceTableSkeleton
            rows={5}
            columns={6}
            label={t('common.loading')}
            testId="telemetry-table-skeleton"
          />
        </>
      ) : (
        <>
          <TelemetryCoverageBanner telemetry={telemetry} />
          <PerformanceSummaryStrip
            summary={summary}
            tpsMode={effectiveTpsMode}
            activeView={usage.perfView}
            onSelectView={usage.perfView === 'scatter' ? usage.setPerfView : undefined}
          />

          <PerformanceChart
            buckets={telemetry?.buckets ?? []}
            scatter={telemetry?.scatter ?? []}
            summary={summary}
            granularity={telemetryGranularity}
            view={usage.perfView}
            onViewChange={usage.setPerfView}
            tpsMode={effectiveTpsMode}
            loading={usage.telemetryLoading}
            groupedSeries={usage.telemetryDataStale ? undefined : telemetry?.series}
            groupedSeriesBy={usage.perfCompareSeries?.by}
            selectedCompareKeys={usage.perfCompareSeries?.keys ?? []}
            responseSeriesBy={telemetry?.series_by}
            seriesUnavailableReason={
              usage.telemetryDataStale ? undefined : telemetry?.series_unavailable_reason
            }
            onClearCompareSeries={usage.clearPerfCompareSeries}
            matrixRows={telemetry?.model_provider_matrix ?? []}
            dimensionRows={telemetry?.by_dimension ?? []}
            cube={perfCostCubeAligned ? usage.cube : null}
            filteredCubeRows={perfCostCubeAligned ? usage.filteredCubeRows : []}
            pricingUnavailable={usage.pricingUnavailable}
            credentialDisplayContext={usage.credentialDisplayContext}
          />
          <ModelProviderMatrixPanel
            matrixRows={telemetry?.model_provider_matrix ?? []}
            dimensionRows={telemetry?.by_dimension ?? []}
            dimension={displayedDimension}
            selectedDimension={effectiveSelectedDimension}
            onDimensionChange={usage.setPerfDimension}
            viewMode={matrixViewMode}
            onViewModeChange={onMatrixViewModeChange}
            tpsMode={effectiveTpsMode}
            isTransitioning={usage.isTransitioning}
            compareSeriesBy={usage.perfCompareSeries?.by}
            selectedCompareKeys={usage.perfCompareSeries?.keys ?? []}
            onToggleCompareSeries={usage.togglePerfCompareSeries}
            onClearCompareSeries={usage.clearPerfCompareSeries}
            bounds={displayedBounds}
            activeFilters={usage.filters}
            credentialDisplayContext={usage.credentialDisplayContext}
            rankings={usage.cubeDataStale ? undefined : usage.rankings}
            onInspectEntity={onInspectEntity}
            drilldownsDisabled={drilldownsDisabled}
          />
        </>
      )}
    </div>
  );
}
