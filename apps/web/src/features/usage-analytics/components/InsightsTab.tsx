import { useCallback, useMemo, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { IconTriangleAlert } from '@/components/ui/icons';
import {
  ChartCardSkeleton,
  MetricSummaryGridSkeleton,
  WorkspaceTableSkeleton,
} from '@/components/ui/Skeleton';
import type { AnalyticsClientCategoryRow } from '@/services/api/usageService';
import { CostAttributionWaterfall } from '../charts/CostAttributionWaterfall';
import { CubeTrendChart } from '../charts/CubeTrendChart';
import { SankeyFlowChart } from '../charts/SankeyFlowChart';
import type { UseUsageAnalyticsReturn } from '../hooks/useUsageAnalytics';
import {
  CUBE_COL,
  rowEffectiveTokens,
  type CubeEntityRow,
  type SankeyFlowNode,
} from '../model/cubePivot';
import {
  computeCostAttribution,
  type CostAttributionDimension,
} from '../model/costAttribution';
import { resolveCredentialMetadata } from '../model/filters';
import {
  downsampleSparklineAdditive,
  downsampleSparklineWeightedAvg,
  type WeightedSparklineSample,
} from '../model/sparkline';
import { EntityBreakdownWorkbench } from './EntityBreakdownWorkbench';
import type { EntityDrawerTarget } from './EntityDetailDrawer';
import { HeadlineMetricTiles } from './HeadlineMetricTiles';
import { MoversPanel } from './MoversPanel';
import { OverviewBreakdownStrip } from './OverviewBreakdownStrip';
import styles from '../UsageAnalyticsPage.module.scss';
export interface InsightsTabProps {
  usage: UseUsageAnalyticsReturn;
  onInspectEntity: (target: EntityDrawerTarget) => void;
}

export function InsightsTab({ usage, onInspectEntity }: InsightsTabProps) {
  const { t } = useTranslation();
  const [attributionDimension, setAttributionDimension] =
    useState<CostAttributionDimension>('models');

  const handleSelectAttributionKey = useCallback(
    (dimension: CostAttributionDimension, key: string) => {
      if (!key) return;
      if (dimension === 'models') usage.toggleFilterDimension('model', key);
      else if (dimension === 'providers') usage.toggleFilterDimension('provider', key);
      else if (dimension === 'apiKeys') usage.toggleFilterDimension('apiKeyHash', key);
      else usage.toggleFilterDimension('credential', key);
    },
    [usage]
  );

  const comparisonEntities = usage.cube?.comparison?.entities;
  const currentAttributionEntityRows = useMemo<readonly CubeEntityRow[]>(() => {
    if (attributionDimension === 'models') return usage.rankings.models;
    if (attributionDimension === 'providers') return usage.rankings.providers;
    if (attributionDimension === 'apiKeys') return usage.rankings.apiKeys;
    return usage.rankings.credentials;
  }, [attributionDimension, usage.rankings]);

  const costAttribution = useMemo(() => {
    if (
      !usage.compare ||
      !comparisonEntities ||
      usage.isCubeDimensionFiltered ||
      usage.isCubeFiltered ||
      !usage.headlineMetrics.comparisonAvailable
    ) {
      return null;
    }
    const comparison = usage.cube?.comparison;
    const comparisonGroup =
      attributionDimension === 'models'
        ? comparisonEntities.models
        : attributionDimension === 'providers'
          ? comparisonEntities.providers
          : attributionDimension === 'apiKeys'
            ? comparisonEntities.api_keys
            : comparisonEntities.credentials;
    const partialPricing =
      (usage.cube?.pricing.priced_ratio ?? 1) < 1 ||
      Boolean(usage.cube?.pricing.historical_banding_partial) ||
      (comparison?.pricing.priced_ratio ?? 1) < 1 ||
      Boolean(comparison?.pricing.historical_banding_partial);

    return computeCostAttribution({
      dimension: attributionDimension,
      currentRows: currentAttributionEntityRows.map((row) => ({
        key: row.rawKey,
        label: row.label,
        costUsdRaw: row.costUsdRaw,
        calls: row.calls,
        pricedCalls: row.pricedCalls,
        totalTokens: row.totalTokens,
      })),
      comparisonGroup:
        comparison?.baseline_mode === 'unavailable' ? null : comparisonGroup,
      currentTotalCost: usage.headlineMetrics.costUsdRaw,
      previousTotalCost: comparison?.metrics.cost_usd.previous ?? 0,
      pricingUnavailable: usage.pricingUnavailable,
      comparisonPricingUnavailable: usage.comparisonPricingUnavailable,
      partialPricing,
      labelResolver: (key) => {
        if (attributionDimension === 'apiKeys') {
          return usage.apiKeyDisplayMap.get(key.toLowerCase())?.label ?? key;
        }
        if (attributionDimension === 'credentials') {
          return resolveCredentialMetadata(key, usage.credentialDisplayContext).label;
        }
        return key;
      },
    });
  }, [
    attributionDimension,
    comparisonEntities,
    currentAttributionEntityRows,
    usage.apiKeyDisplayMap,
    usage.compare,
    usage.comparisonPricingUnavailable,
    usage.credentialDisplayContext,
    usage.cube,
    usage.headlineMetrics.comparisonAvailable,
    usage.headlineMetrics.costUsdRaw,
    usage.isCubeDimensionFiltered,
    usage.isCubeFiltered,
    usage.pricingUnavailable,
  ]);
  const handleSelectKeyModelPair = useCallback(
    (apiKeyHash: string, model: string) => {
      const samePair =
        (usage.filters.apiKeyHashes?.length ?? 0) <= 1 &&
        usage.filters.apiKeyHash.toLowerCase() === apiKeyHash.toLowerCase() &&
        usage.filters.model === model;
      if (samePair) {
        usage.setFilters({ apiKeyHash: 'all', model: 'all' });
      } else {
        usage.setFilters({ apiKeyHash, model });
      }
    },
    [usage]
  );

  const handleSankeyNodeClick = useCallback(
    (node: SankeyFlowNode) => {
      if (node.isOther || !node.filterValue) return;
      if (node.dimension === 'apiKey') {
        usage.toggleFilterDimension('apiKeyHash', node.filterValue);
      } else if (node.dimension === 'model') {
        usage.toggleFilterDimension('model', node.filterValue);
      } else {
        usage.toggleFilterDimension('provider', node.filterValue);
      }
    },
    [usage]
  );

  const handleInspectCubeEntity = useCallback(
    (row: CubeEntityRow) => {
      onInspectEntity({ kind: 'cube', row, source: 'workbench' });
    },
    [onInspectEntity]
  );

  const handleInspectClientCategory = useCallback(
    (row: AnalyticsClientCategoryRow) => {
      onInspectEntity({
        kind: 'client',
        row,
        coverage: usage.clientsData?.coverage ?? null,
      });
    },
    [onInspectEntity, usage.clientsData?.coverage]
  );
  const topCostModel = useMemo(() => {
    const totalCost = usage.headlineMetrics.costUsdRaw;
    if (
      usage.headlineMetrics.pricingUnavailable ||
      usage.headlineMetrics.costUsd === null ||
      usage.headlineMetrics.pricedCalls === 0 ||
      totalCost <= 0
    ) {
      return null;
    }
    let best: CubeEntityRow | null = null;
    for (const row of usage.rankings.models) {
      if (row.costUsdRaw > 0 && (!best || row.costUsdRaw > best.costUsdRaw)) {
        best = row;
      }
    }
    if (!best) return null;
    return {
      label: best.label,
      sharePct: Math.min(100, Math.max(0, (best.costUsdRaw / totalCost) * 100)),
    };
  }, [usage.headlineMetrics, usage.rankings.models]);

  const { latencyBucketRange, headlineSparklines } = useMemo(() => {
    const rows = usage.filteredCubeRows;
    if (!Array.isArray(rows) || rows.length === 0) {
      return {
        latencyBucketRange: null,
        headlineSparklines: { cost: [], tokens: [], calls: [], latency: [] },
      };
    }
    const byBucket = new Map<
      number,
      { cost: number; tokens: number; calls: number; latSum: number; latSamples: number }
    >();
    for (const row of rows) {
      const bucketMs = row[CUBE_COL.BUCKET_MS] ?? 0;
      const cost = row[CUBE_COL.COST_USD] ?? 0;
      const tokens = rowEffectiveTokens(row, usage.anatomyScope);
      const calls = row[CUBE_COL.CALLS] ?? 0;
      const latSum = row[CUBE_COL.LATENCY_SUM_MS] ?? 0;
      const latSamples = row[CUBE_COL.LATENCY_SAMPLES] ?? 0;
      const prev = byBucket.get(bucketMs);
      if (prev) {
        prev.cost += cost;
        prev.tokens += tokens;
        prev.calls += calls;
        prev.latSum += latSum;
        prev.latSamples += latSamples;
      } else {
        byBucket.set(bucketMs, { cost, tokens, calls, latSum, latSamples });
      }
    }
    const timeline =
      usage.trendSeries.buckets.length >= 2
        ? usage.trendSeries.buckets
        : Array.from(byBucket.keys()).sort((a, b) => a - b);
    const costRaw: Array<number | null> = [];
    const tokenRaw: Array<number | null> = [];
    const callRaw: Array<number | null> = [];
    const latencySamplesRaw: WeightedSparklineSample[] = [];
    let minMs = Infinity;
    let maxMs = -Infinity;
    let bucketCount = 0;
    for (const bucketMs of timeline) {
      const entry = byBucket.get(bucketMs);
      costRaw.push(entry ? entry.cost : 0);
      tokenRaw.push(entry ? entry.tokens : 0);
      callRaw.push(entry ? entry.calls : 0);
      if (entry && entry.latSamples > 0) {
        const avg = entry.latSum / entry.latSamples;
        if (Number.isFinite(avg)) {
          latencySamplesRaw.push({ sum: entry.latSum, weight: entry.latSamples });
          bucketCount += 1;
          if (avg < minMs) minMs = avg;
          if (avg > maxMs) maxMs = avg;
        } else {
          latencySamplesRaw.push({ sum: 0, weight: 0 });
        }
      } else {
        latencySamplesRaw.push({ sum: 0, weight: 0 });
      }
    }
    const range =
      bucketCount > 0 && Number.isFinite(minMs) && Number.isFinite(maxMs)
        ? { minMs, maxMs, bucketCount }
        : null;
    const SPARKLINE_MAX_BINS = 28;
    return {
      latencyBucketRange: range,
      headlineSparklines: {
        cost: downsampleSparklineAdditive(costRaw, SPARKLINE_MAX_BINS),
        tokens: downsampleSparklineAdditive(tokenRaw, SPARKLINE_MAX_BINS),
        calls: downsampleSparklineAdditive(callRaw, SPARKLINE_MAX_BINS),
        latency: downsampleSparklineWeightedAvg(latencySamplesRaw, SPARKLINE_MAX_BINS),
      },
    };
  }, [usage.anatomyScope, usage.filteredCubeRows, usage.trendSeries.buckets]);

  const isInitialLoading = Boolean(
    usage.loading && !usage.cube && !usage.error && !usage.isTransitioning
  );

  if (isInitialLoading) {
    const loadingLabel = t('common.loading');
    return (
      <div className={styles.tabContent} data-testid="insights-tab">
        <MetricSummaryGridSkeleton
          count={4}
          columns={4}
          label={loadingLabel}
          testId="insights-kpi-skeleton"
        />
        <ChartCardSkeleton
          height={320}
          label={loadingLabel}
          testId="insights-trend-skeleton"
        />
        <WorkspaceTableSkeleton
          rows={6}
          columns={6}
          label={loadingLabel}
          testId="insights-table-skeleton"
        />
        <ChartCardSkeleton
          height={300}
          label={loadingLabel}
          testId="insights-sankey-skeleton"
        />
      </div>
    );
  }

  return (
    <div className={styles.tabContent} data-testid="insights-tab">
      <div className={styles.insightsOverview} data-testid="insights-overview">
        <HeadlineMetricTiles
          metrics={usage.headlineMetrics}
          activeMetric={usage.effectiveMetric}
          onSelectMetric={usage.setMetric}
          compareEnabled={usage.compare}
          compareMode={usage.cubeCompareMode}
          comparisonWindow={usage.cube?.comparison?.window ?? null}
          tokenScope={usage.anatomyScope}
          isFiltered={usage.isCubeDimensionFiltered}
          topCostModel={topCostModel}
          latencyBucketRange={latencyBucketRange}
          sparklines={headlineSparklines}
        />
        <OverviewBreakdownStrip
          activeMetric={usage.effectiveMetric}
          metrics={usage.headlineMetrics}
          anatomy={usage.tokenAnatomy}
          anatomyScope={usage.anatomyScope}
          onAnatomyScopeChange={usage.setAnatomyScope}
          modelRows={usage.rankings.models}
          providerRows={usage.rankings.providers}
            onOpenEfficiencyTab={() => usage.setActiveTab('efficiency')}
          latencyBucketRange={latencyBucketRange}
        />
      </div>

      <CubeTrendChart
        trend={usage.trendSeries}
        groupBy={usage.groupBy}
        onGroupByChange={usage.setGroupBy}
        pinnedSeriesIds={usage.pinnedTrendSeriesIds}
        onPinnedSeriesIdsChange={usage.setPinnedTrendSeriesIds}
        compareEnabled={usage.compare}
        pricingUnavailable={usage.pricingUnavailable}
        tokenScope={usage.anatomyScope}
      />

      {costAttribution ? (
        <CostAttributionWaterfall
          attribution={costAttribution}
          dimension={attributionDimension}
          onDimensionChange={setAttributionDimension}
          currentEntityRows={currentAttributionEntityRows}
          onInspectEntity={onInspectEntity}
          onSelectEntityKey={handleSelectAttributionKey}
        />
      ) : null}

      <EntityBreakdownWorkbench
        rankings={usage.workbenchRankings ?? usage.rankings}
        composition={usage.keyModelComposition}
        clientsData={usage.clientsData}
        clientsLoading={usage.clientsLoading}
        clientsError={usage.clientsError}
        activeMetric={usage.effectiveMetric}
        tokenScope={usage.anatomyScope}
        pricingUnavailable={usage.pricingUnavailable}
        activeFilters={{
          model: usage.filters.model,
          provider: usage.filters.provider,
          credential: usage.filters.credential,
          apiKeyHash: usage.filters.apiKeyHash,
          apiKeyHashes: usage.filters.apiKeyHashes,
          clientCategory: usage.filters.clientCategory,
        }}
        apiKeyKeyword={usage.filters.apiKeyKeyword}
        onApiKeyKeywordChange={(apiKeyKeyword) => usage.setFilters({ apiKeyKeyword })}
        keyViewMode={usage.keyComparisonView}
        onKeyViewModeChange={usage.setKeyComparisonView}
        focusHint={usage.focusHint}
        onToggleDimension={usage.toggleFilterDimension}
        onClearDimension={(key) => usage.setFilters({ [key]: 'all' })}
        onSelectKeyModelPair={handleSelectKeyModelPair}
        onInspectCubeEntity={handleInspectCubeEntity}
        onInspectClientCategory={handleInspectClientCategory}
      />
      <SankeyFlowChart
        flow={usage.sankeyFlow}
        pricingUnavailable={usage.pricingUnavailable}
        activeFilters={{
          model: usage.filters.model,
          provider: usage.filters.provider,
          apiKeyHash: usage.filters.apiKeyHash,
          apiKeyHashes: usage.filters.apiKeyHashes,
        }}
        onNodeClick={handleSankeyNodeClick}
      />

      {usage.telemetryError ? (
        <div className={styles.alertPanel} role="alert" data-testid="insights-movers-error">
          <IconTriangleAlert size={16} />
          <div>
            <strong>{t('usage_analytics.telemetry_error_title')}</strong>
            <span>{usage.telemetryError}</span>
          </div>
        </div>
      ) : null}

      {usage.telemetryLoading && !usage.telemetryData ? (
        <ChartCardSkeleton
          height={220}
          label={t('common.loading')}
          testId="insights-movers-skeleton"
        />
      ) : usage.telemetryData ? (
        <MoversPanel
          movers={usage.telemetryData.movers}
          dimension={usage.telemetryData.dimension ?? usage.perfDimension}
          selectedDimension={
            usage.telemetryTransitioning
              ? usage.perfDimension
              : (usage.telemetryData.dimension ?? usage.perfDimension)
          }
          onDimensionChange={usage.setPerfDimension}
          isTransitioning={Boolean(usage.telemetryTransitioning)}
          credentialDisplayContext={usage.credentialDisplayContext}
        />
      ) : null}
    </div>
  );
}
