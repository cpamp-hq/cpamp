import { useTranslation } from 'react-i18next';
import { IconInfo } from '@/components/ui/icons';
import type { AnalyticsTelemetryResponse } from '@/services/api/usageService';
import { formatCompactNumber } from '@/utils/usage';
import { formatLocalDateTime } from '../model/filters';
import styles from '../UsageAnalyticsPage.module.scss';

export interface TelemetryCoverageBannerProps {
  telemetry: AnalyticsTelemetryResponse | null;
}

export function TelemetryCoverageBanner({ telemetry }: TelemetryCoverageBannerProps) {
  const { t, i18n } = useTranslation();
  if (!telemetry || !telemetry.coverage.is_truncated_by_retention) return null;

  return (
    <div className={styles.telemetryStatusBanner} data-testid="telemetry-coverage-banner">
      <div className={styles.telemetryBannerLead}>
        <span className={styles.telemetryBannerNote} data-testid="telemetry-retention-notice">
          <IconInfo size={14} />
          <span>
            {t('usage_analytics.telemetry_retention_truncated_notice', {
              retained: formatCompactNumber(telemetry.coverage.retained_requests),
              fact: formatCompactNumber(telemetry.coverage.fact_requests),
            })}
            {telemetry.coverage.retention_start_ms
              ? ` (${formatLocalDateTime(
                  telemetry.coverage.retention_start_ms,
                  i18n.language || 'en-US'
                )})`
              : ''}
          </span>
        </span>
      </div>
    </div>
  );
}
