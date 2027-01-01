import { useTranslation } from 'react-i18next';
import { IconTriangleAlert } from '@/components/ui/icons';
import {
  ChartCardSkeleton,
  MetricSummaryGridSkeleton,
  WorkspaceTableSkeleton,
} from '@/components/ui/Skeleton';
import type { UseUsageAnalyticsReturn } from '../hooks/useUsageAnalytics';
import { StabilityLanesPanel } from './StabilityLanesPanel';
import { StabilitySummaryStrip } from './StabilitySummaryStrip';
import { SubstitutionPairsPanel } from './SubstitutionPairsPanel';
import { TelemetryCoverageBanner } from './TelemetryCoverageBanner';
import styles from '../UsageAnalyticsPage.module.scss';

export interface StabilityTabProps {
  usage: UseUsageAnalyticsReturn;
  suppressErrorBanner?: boolean;
}

export function StabilityTab({ usage, suppressErrorBanner = false }: StabilityTabProps) {
  const { t } = useTranslation();
  const telemetry = usage.telemetryData;
  const summary = telemetry?.summary;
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

  return (
    <div
      className={styles.tabContent}
      aria-busy={usage.isTransitioning || isInitialLoading || undefined}
      data-testid="stability-tab"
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
            count={4}
            columns={4}
            label={t('common.loading')}
            testId="stability-kpi-skeleton"
          />
          <ChartCardSkeleton
            height={300}
            label={t('common.loading')}
            testId="stability-chart-skeleton"
          />
          <WorkspaceTableSkeleton
            rows={5}
            columns={5}
            label={t('common.loading')}
            testId="stability-table-skeleton"
          />
        </>
      ) : (
        <>
          <TelemetryCoverageBanner telemetry={telemetry} />

          <StabilitySummaryStrip
            summary={summary}
            buckets={telemetry?.buckets ?? []}
            failureGroups={telemetry?.failure_groups ?? []}
            substitutionPairs={telemetry?.substitution_pairs ?? []}
            missingResponseModelCalls={telemetry?.coverage.missing_response_model_calls ?? 0}
            credentialDisplayContext={usage.credentialDisplayContext}
          />

          <StabilityLanesPanel
            buckets={telemetry?.buckets ?? []}
            failureGroups={telemetry?.failure_groups ?? []}
            granularity={telemetryGranularity}
            bounds={displayedBounds}
            activeFilters={usage.filters}
            credentialDisplayContext={usage.credentialDisplayContext}
            drilldownsDisabled={drilldownsDisabled}
          />

          <SubstitutionPairsPanel
            pairs={telemetry?.substitution_pairs ?? []}
            missingResponseModelCalls={telemetry?.coverage.missing_response_model_calls ?? 0}
            bounds={displayedBounds}
            activeFilters={usage.filters}
            credentialDisplayContext={usage.credentialDisplayContext}
            drilldownsDisabled={drilldownsDisabled}
          />
        </>
      )}
    </div>
  );
}
