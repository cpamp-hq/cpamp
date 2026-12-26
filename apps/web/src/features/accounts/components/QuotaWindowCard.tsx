/**
 * QuotaWindowCard
 * 统一的“配额窗口卡片”——在凭证详情额度 Tab 中承载标准、模型和其他额度项。
 *
 * compact 变体仍供列表型调用方使用；drawer 变体按详情抽屉的三列额度方案渲染。
 */
import { useTranslation } from 'react-i18next';
import { InfoTooltip } from '@/components/ui/InfoTooltip';
import { getQuotaWindowHeading } from '../model/quotaWindowHeading';
import type { JSX } from 'react';
import {
  IconCalendar,
  IconCircleHelp,
  IconClock,
  IconDatabaseZap,
  IconDollarSign,
  IconModelCluster,
  IconShield,
  IconShieldCheck,
  IconSidebarQuota,
  IconTimer,
  IconTrendingUp,
  IconTriangleAlert,
  IconBinary,
  IconChartLine,
  IconCheck,
} from '@/components/ui/icons';
import {
  getAccountQuotaSemanticGroup,
  type AccountQuotaWindowKind,
} from '@/features/accounts/model/accountQuotaDisplayWindows';
import type { AccountQuotaBoundaryAccuracy } from '@/features/accounts/model/accountQuotaWindowDefinitions';
import type {
  AccountDetailQuotaWindow,
  AccountDetailWindowUsageSummary,
} from '@/features/accounts/model/accountDetailViewModel';
import { formatQuotaResetDisplay } from '@/features/accounts/model/accountsPagePresentation';
import { formatCompactNumber, formatUsd } from '@/utils/usage';
import { QuotaProgressBar } from './QuotaProgressBar';
import styles from './QuotaWindowCard.module.scss';

export type QuotaWindowCardMode = 'standard' | 'model' | 'other';

interface QuotaWindowCardProps {
  window: AccountDetailQuotaWindow;
  /** 详情抽屉中的额度分组；未传入时根据窗口类型兼容推断。 */
  mode?: QuotaWindowCardMode;
  /** 渲染风格：抽屉用 drawer（更紧凑），列表用 compact（单行）。 */
  variant?: 'drawer' | 'compact';
  locale?: string;
  nowMs?: number;
}

type MetricTone = 'blue' | 'green' | 'teal' | 'amber';

type WindowWarningReason =
  | 'scope_unknown'
  | 'boundary_incomplete'
  | 'scope_incomplete'
  | 'stale'
  | 'usage_unavailable'
  | null;

const QUOTA_PROGRESS_HIGH_THRESHOLD = 70;
const QUOTA_PROGRESS_MEDIUM_THRESHOLD = 30;

const formatPercent = (value: number | null | undefined, digits = 0): string => {
  if (typeof value !== 'number' || !Number.isFinite(value)) return '-';
  return `${value.toFixed(digits)}%`;
};

const formatOptionalCompactNumber = (value: number | null | undefined): string =>
  typeof value !== 'number' || !Number.isFinite(value) ? '-' : formatCompactNumber(value);

const formatMoney = (value: number | null | undefined): string => {
  if (typeof value !== 'number' || !Number.isFinite(value)) return '-';
  return formatUsd(value);
};

const formatRange = (
  fromMs: number | null | undefined,
  toMs: number | null | undefined,
  locale: string
): string => {
  if (!fromMs || !toMs || fromMs >= toMs) return '-';
  const formatter = new Intl.DateTimeFormat(locale, {
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
  });
  return `${formatter.format(fromMs)} — ${formatter.format(toMs)}`;
};

const isReliableBoundary = (accuracy: AccountQuotaBoundaryAccuracy | null | undefined) =>
  accuracy === 'exact' || accuracy === 'derived';

const hasLifecycleEvidence = (window: AccountDetailQuotaWindow): boolean =>
  (window.logicalWindowId !== undefined && window.logicalWindowId > 0) ||
  window.currentCycle != null ||
  window.previousCycle != null ||
  (window.availability !== undefined &&
    window.availability !== 'unknown' &&
    !isReliableBoundary(window.boundaryAccuracy));

const formatCurrentWindowRange = (
  window: AccountDetailQuotaWindow,
  usage: AccountDetailWindowUsageSummary | null | undefined,
  locale: string,
  unconfirmedLabel: string
): string => {
  if (window.snapshotUnavailable === true) {
    return unconfirmedLabel;
  }
  if (
    (window.windowMode === 'fixed' || window.windowMode === 'calendar') &&
    hasLifecycleEvidence(window) &&
    (!window.currentCycle ||
      window.currentCycle.state === 'provisional' ||
      !isReliableBoundary(window.currentCycle.boundaryAccuracy))
  ) {
    return unconfirmedLabel;
  }

  const cycleStartMs = window.accountingCycle?.complete
    ? window.accountingCycle.startMs
    : window.cycleStartMs;
  const cycleEndMs = window.accountingCycle?.endMs ?? window.cycleEndMs;
  if (
    (window.windowMode === 'fixed' || window.windowMode === 'calendar') &&
    typeof cycleStartMs === 'number' &&
    Number.isFinite(cycleStartMs) &&
    typeof cycleEndMs === 'number' &&
    Number.isFinite(cycleEndMs) &&
    cycleStartMs < cycleEndMs
  ) {
    return formatRange(cycleStartMs, cycleEndMs, locale);
  }
  return formatRange(usage?.fromMs, usage?.toMs, locale);
};

const formatPreviousWindowRange = (
  window: AccountDetailQuotaWindow,
  usage: AccountDetailWindowUsageSummary | null | undefined,
  locale: string
): string => {
  if (window.accountingCycle) {
    return formatRange(usage?.fromMs, usage?.toMs, locale);
  }
  const cycle = window.previousCycle;
  if (cycle?.endReason === 'early_reset' || cycle?.endReason === 'provider_reset') {
    return formatRange(
      usage?.fromMs ?? cycle.actualStartMs,
      usage?.toMs ?? cycle.actualEndMs,
      locale
    );
  }
  const planned = formatRange(cycle?.scheduledStartMs, cycle?.scheduledEndMs, locale);
  return planned !== '-' && window.windowMode !== 'rolling'
    ? planned
    : formatRange(usage?.fromMs, usage?.toMs, locale);
};

const formatObservedAt = (value: number, locale: string): string =>
  new Intl.DateTimeFormat(locale, {
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
  }).format(value);

const inferCardMode = (window: AccountDetailQuotaWindow): QuotaWindowCardMode => {
  return getAccountQuotaSemanticGroup(window);
};

const windowIconForKind = (
  kind: AccountQuotaWindowKind | undefined,
  mode: QuotaWindowCardMode
): JSX.Element => {
  if (mode === 'model') return <IconModelCluster size={18} />;

  switch (kind) {
    case 'five_hour':
      return <IconTimer size={18} />;
    case 'daily':
      return <IconClock size={18} />;
    case 'weekly':
    case 'monthly':
    case 'billing':
      return <IconCalendar size={18} />;
    case 'payg':
      return <IconDollarSign size={18} />;
    case 'product':
      return <IconModelCluster size={18} />;
    case 'summary':
      return <IconSidebarQuota size={18} />;
    case 'unknown':
    default:
      return <IconCircleHelp size={18} />;
  }
};

const metricIconClass = (tone: MetricTone): string => {
  switch (tone) {
    case 'blue':
      return `${styles.rowIcon} ${styles.rowIconBlue}`;
    case 'green':
      return `${styles.rowIcon} ${styles.rowIconGreen}`;
    case 'teal':
      return `${styles.rowIcon} ${styles.rowIconTeal}`;
    case 'amber':
      return `${styles.rowIcon} ${styles.rowIconAmber}`;
    default:
      return styles.rowIcon;
  }
};

interface MetricItemProps {
  icon: JSX.Element;
  tone: MetricTone;
  label: string;
  value: string;
}

const MetricItem = ({ icon, tone, label, value }: MetricItemProps): JSX.Element => (
  <div className={styles.compareItem}>
    <span className={metricIconClass(tone)} aria-hidden="true">
      {icon}
    </span>
    <span className={styles.metricLabel}>{label}</span>
    <strong className={styles.metricValue}>{value}</strong>
  </div>
);

interface UsageLabels {
  requests: string;
  tokens: string;
  cost: string;
  successRate: string;
}

const UsageMetricList = ({
  usage,
  labels,
}: {
  usage: AccountDetailWindowUsageSummary;
  labels: UsageLabels;
}): JSX.Element => (
  <div className={styles.compareList}>
    <MetricItem
      icon={<IconChartLine size={16} />}
      tone="blue"
      label={labels.requests}
      value={formatOptionalCompactNumber(usage.totalRequests)}
    />
    <MetricItem
      icon={<IconBinary size={16} />}
      tone="teal"
      label={labels.tokens}
      value={formatOptionalCompactNumber(usage.totalTokens)}
    />
    <MetricItem
      icon={<IconDollarSign size={16} />}
      tone="amber"
      label={labels.cost}
      value={formatMoney(usage.totalCost)}
    />
    <MetricItem
      icon={<IconCheck size={16} />}
      tone="green"
      label={labels.successRate}
      value={formatPercent(usage.successRate, 2)}
    />
  </div>
);

const EmptyUsage = ({ message }: { message: string }): JSX.Element => (
  <div className={styles.emptyState}>{message}</div>
);

const QuotaProgress = ({
  percent,
  className,
}: {
  percent: number | null | undefined;
  className: string;
}): JSX.Element => (
  <div className={className} data-quota-progress="shared">
    <QuotaProgressBar
      percent={percent ?? null}
      highThreshold={QUOTA_PROGRESS_HIGH_THRESHOLD}
      mediumThreshold={QUOTA_PROGRESS_MEDIUM_THRESHOLD}
    />
  </div>
);

const UsageColumn = ({
  title,
  subtitle,
  plannedRange,
  period,
  usage,
  labels,
  emptyMessage,
  unavailableMessage,
}: {
  title: string;
  subtitle: string;
  plannedRange?: string;
  period: 'current' | 'previous';
  usage: AccountDetailWindowUsageSummary | null | undefined;
  labels: UsageLabels;
  emptyMessage: string;
  unavailableMessage?: string;
}): JSX.Element => {
  const explicitEmpty = usage?.matched === false && usage.syncStatus === 'empty';
  const columnMessage = explicitEmpty ? emptyMessage : (unavailableMessage ?? emptyMessage);
  return (
    <div className={styles.compareColumn} data-quota-usage-period={period}>
      <div className={styles.compareColumnTitle}>
        {title}
        {plannedRange && <InfoTooltip ariaLabel={plannedRange} content={plannedRange} />}
      </div>
      <div className={styles.compareColumnSubtitle}>{subtitle || '\u00a0'}</div>
      {usage?.matched ? (
        <UsageMetricList usage={usage} labels={labels} />
      ) : (
        <EmptyUsage message={columnMessage} />
      )}
    </div>
  );
};

const ForecastColumn = ({
  forecast,
  forecastState,
  title,
  subtitle,
  labels,
  unavailableMessage,
  emptyMessage,
}: {
  forecast: NonNullable<AccountDetailQuotaWindow['forecast']> | null | undefined;
  forecastState?: AccountDetailQuotaWindow['forecastState'];
  title: string;
  subtitle: string;
  labels: {
    requests: string;
    tokens: string;
    cost: string;
  };
  unavailableMessage: string;
  emptyMessage: string;
}): JSX.Element => (
  <div
    className={`${styles.compareColumn} ${styles.compareColumnPrediction}`}
    {...(forecast ? { 'data-quota-usage-forecast': 'true' } : {})}
    {...(forecastState ? { 'data-quota-forecast-state': forecastState } : {})}
  >
    <div className={styles.compareColumnTitle}>
      <IconTrendingUp size={18} />
      {title}
    </div>
    <div className={styles.compareColumnSubtitle}>{subtitle || '\u00a0'}</div>
    {forecast ? (
      <div className={styles.compareList}>
        <MetricItem
          icon={<IconChartLine size={16} />}
          tone="blue"
          label={labels.requests}
          value={formatOptionalCompactNumber(forecast.requests)}
        />
        <MetricItem
          icon={<IconBinary size={16} />}
          tone="teal"
          label={labels.tokens}
          value={formatOptionalCompactNumber(forecast.tokens)}
        />
        <MetricItem
          icon={<IconDollarSign size={16} />}
          tone="amber"
          label={labels.cost}
          value={formatMoney(forecast.cost)}
        />
        <div
          className={styles.forecastNotice}
          data-quota-forecast-success-rate="unavailable"
          role="note"
        >
          {unavailableMessage}
        </div>
      </div>
    ) : (
      <EmptyUsage message={emptyMessage} />
    )}
  </div>
);

export const QuotaWindowCard = ({
  window: q,
  mode,
  variant = 'drawer',
  locale,
  nowMs,
}: QuotaWindowCardProps): JSX.Element => {
  const { t, i18n } = useTranslation();
  const resolvedLocale = locale ?? i18n.language;
  const resolvedMode = mode ?? inferCardMode(q);
  const usage = q.currentUsage ?? q.usage;
  const previousUsage = q.previousUsage;
  const unconfirmedLifecycle =
    q.snapshotUnavailable !== true &&
    (q.windowMode === 'fixed' || q.windowMode === 'calendar') &&
    hasLifecycleEvidence(q) &&
    (!q.currentCycle ||
      q.currentCycle.state !== 'active' ||
      !isReliableBoundary(q.currentCycle.boundaryAccuracy));
  const resetTimestamp =
    !unconfirmedLifecycle && typeof q.resetAtMs === 'number' && Number.isFinite(q.resetAtMs)
      ? q.resetAtMs
      : null;
  const resetDisplay = formatQuotaResetDisplay(
    resetTimestamp,
    unconfirmedLifecycle ? '-' : q.resetLabel,
    resolvedLocale
  );
  const boundaryDisplay =
    q.windowMode === 'rolling' && resetTimestamp !== null
      ? t('accounts.detail_rolling_estimated_recovery', {
          defaultValue: '预计恢复：{{time}}',
          time: resetDisplay,
        })
      : resetDisplay;
  const { title } = getQuotaWindowHeading(q, t);
  const lifecycleUnavailable = q.availability === 'pending_absent' || q.availability === 'inactive';
  const expired =
    !lifecycleUnavailable &&
    (q.windowMode === 'fixed' || q.windowMode === 'calendar') &&
    resetTimestamp !== null &&
    nowMs != null &&
    resetTimestamp <= nowMs;
  const stale = (Boolean(q.stale) || expired) && !lifecycleUnavailable;
  const resetText = expired
    ? t('accounts.detail_quota_expired_at', { time: resetDisplay })
    : q.windowMode === 'rolling'
      ? boundaryDisplay
      : t('accounts.detail_quota_reset_at', { time: resetDisplay });
  const showDescriptionTip =
    q.source === 'antigravity' || (q.source === 'generic' && resolvedMode !== 'other');
  const compactTitle = [title, q.amountLabel, q.description].filter(Boolean).join(' · ');
  const usageLabels: UsageLabels = {
    requests: t('accounts.detail_usage_requests', {
      defaultValue: '请求数',
    }),
    tokens: t('accounts.detail_usage_tokens', { defaultValue: 'Token' }),
    cost: t('accounts.detail_usage_cost', { defaultValue: '预计花费' }),
    successRate: t('accounts.detail_success_rate'),
  };
  const forecastStateShortLabel =
    q.forecastState === 'recalibrating'
      ? t('accounts.quota_forecast_state_recalibrating')
      : q.forecastState === 'insufficient_evidence'
        ? t('accounts.quota_forecast_state_insufficient_evidence')
        : '';
  const forecastStateMessage =
    q.forecastState === 'recalibrating'
      ? t('accounts.detail_forecast_state_recalibrating')
      : q.forecastState === 'insufficient_evidence'
        ? t('accounts.detail_forecast_state_insufficient_evidence')
        : '';
  const forecastSubtitle =
    q.forecast?.basis === 'previous'
      ? t('accounts.detail_forecast_basis_previous', {
          defaultValue: '基于上个窗口实际值',
        })
      : q.forecast?.basis === 'quota'
        ? t('accounts.detail_forecast_basis_quota', {
            defaultValue: '基于 Provider 已用额度比例',
          })
        : q.forecast?.basis === 'segment_delta'
          ? t('accounts.detail_forecast_basis_segment')
          : !q.forecast && forecastStateShortLabel
            ? forecastStateShortLabel
            : '';
  const forecastEmptyMessage =
    forecastStateMessage ||
    t('accounts.detail_forecast_unavailable', {
      defaultValue: '暂无可用预测依据，暂不预测',
    });
  const forecastColumnTitle = t('accounts.detail_current_forecast', {
    defaultValue: '当前窗口预测',
  });
  const currentWindowBoundaryUnconfirmed = t(
    'accounts.detail_current_window_boundary_unconfirmed',
    { defaultValue: '周期边界尚未确认' }
  );
  const hasUsageScopeWarning = (item: AccountDetailWindowUsageSummary | null | undefined) =>
    item?.scopeMatchStatus === 'partial' || item?.scopeMatchStatus === 'unmatched';
  const hasScopeWarning =
    q.modelScope?.complete === false ||
    hasUsageScopeWarning(usage) ||
    hasUsageScopeWarning(previousUsage);
  const unmatchedScopeRequests = [usage, previousUsage].reduce(
    (total, item) => (hasUsageScopeWarning(item) ? total + (item?.unmatchedRequests ?? 0) : total),
    0
  );
  const hasInterval =
    q.windowMode === 'fixed' || q.windowMode === 'calendar' || q.windowMode === 'rolling';
  const hasStats =
    q.modelScope?.complete !== false &&
    Boolean(usage?.matched || previousUsage?.matched || (!stale && q.forecast));
  const currentConfirmed =
    usage?.matched ||
    (usage?.matched === false && usage.syncStatus === 'empty' && !hasUsageScopeWarning(usage));
  const reopened = q.availability === 'active' && (q.activationGeneration ?? 0) > 1;
  const accounting = q.accountingCycle;
  const previousEndReason = accounting?.refillCount ? '' : (q.previousCycle?.endReason ?? '');
  const hasEarlyReset = previousEndReason === 'early_reset';
  const hasProviderReset = previousEndReason === 'provider_reset';
  const hasLifecycleNotice = lifecycleUnavailable || reopened || hasEarlyReset || hasProviderReset;
  const empty =
    hasInterval &&
    !stale &&
    !lifecycleUnavailable &&
    !hasScopeWarning &&
    !hasStats &&
    usage?.syncStatus === 'empty' &&
    (!previousUsage || previousUsage.syncStatus === 'empty');
  const warningReason = (): WindowWarningReason => {
    if (resolvedMode === 'other' || lifecycleUnavailable || empty) return null;
    if (q.modelScope?.complete === false) return 'scope_unknown';
    if (!hasInterval) return 'boundary_incomplete';
    if (hasScopeWarning && (!hasStats || !currentConfirmed)) return 'scope_incomplete';
    if (stale) return 'stale';
    if (!hasStats || !currentConfirmed) return 'usage_unavailable';
    return null;
  };
  const reason = warningReason();
  const showStaleSourceMeta = stale && reason !== 'stale';
  const showScopeSourceMeta =
    hasScopeWarning && reason !== 'scope_unknown' && reason !== 'scope_incomplete';
  const hasSourceWarnings = showStaleSourceMeta || hasLifecycleNotice || showScopeSourceMeta;

  if (variant === 'compact') {
    return (
      <div className={styles.compactCard} title={compactTitle || q.label}>
        <span className={styles.compactLabel}>{title}</span>
        <QuotaProgress className={styles.compactBar} percent={q.remainingPercent} />
        <span className={styles.compactValue}>{formatPercent(q.remainingPercent)}</span>
        <span className={styles.compactReset}>{q.amountLabel ?? boundaryDisplay}</span>
      </div>
    );
  }

  const sourceMetaWarnings = hasSourceWarnings ? (
    <div className={styles.sourceMetaWarnings} data-quota-source-warnings="true">
      {showStaleSourceMeta ? (
        <span className={styles.sourceMetaWarn}>
          <IconTriangleAlert size={12} />
          {t('accounts.detail_quota_snapshot_stale')}
        </span>
      ) : null}
      {q.availability === 'pending_absent' ? (
        <span className={styles.sourceMetaWarn} data-quota-lifecycle-notice="pending_absent">
          <IconTriangleAlert size={12} />
          {t('accounts.detail_quota_window_pending_absent')}
        </span>
      ) : null}
      {q.availability === 'inactive' ? (
        <span className={styles.sourceMetaWarn} data-quota-lifecycle-notice="inactive">
          <IconTriangleAlert size={12} />
          {t('accounts.detail_quota_window_inactive')}
        </span>
      ) : null}
      {reopened ? (
        <span className={styles.sourceMetaWarn} data-quota-lifecycle-notice="reopened">
          <IconCircleHelp size={12} />
          {t('accounts.detail_quota_window_reopened', {
            generation: q.activationGeneration,
          })}
        </span>
      ) : null}
      {hasEarlyReset ? (
        <span className={styles.sourceMetaWarn} data-quota-lifecycle-notice="early_reset">
          <IconTriangleAlert size={12} />
          {t('accounts.detail_quota_window_early_reset')}
        </span>
      ) : null}
      {hasProviderReset ? (
        <span className={styles.sourceMetaWarn} data-quota-lifecycle-notice="provider_reset">
          <IconTriangleAlert size={12} />
          {t('accounts.detail_quota_window_provider_reset')}
        </span>
      ) : null}
      {showScopeSourceMeta && q.modelScope?.complete === false ? (
        <span className={styles.sourceMetaWarn}>
          <IconCircleHelp size={12} />
          {t('accounts.detail_scope_unknown')}
        </span>
      ) : null}
      {showScopeSourceMeta &&
      (hasUsageScopeWarning(usage) || hasUsageScopeWarning(previousUsage)) ? (
        <span className={styles.sourceMetaWarn}>
          <IconCircleHelp size={12} />
          {t('accounts.detail_scope_incomplete', {
            defaultValue: '模型范围用量可能不完整',
            count: unmatchedScopeRequests,
          })}
        </span>
      ) : null}
    </div>
  ) : null;

  const incomplete = accounting?.complete === false || usage?.coverageIncomplete === true;
  const showForecast = !stale && Boolean(q.forecast);
  const sourceMeta = (
    <div className={styles.sourceMeta}>
      {accounting?.refillCount ||
      incomplete ||
      (showForecast && (q.forecastRemaining || q.forecastObservedAtMs)) ? (
        <div className={styles.meta} data-quota-accounting="true">
          {incomplete ? (
            <span>{t('accounts.detail_forecast_incomplete')}</span>
          ) : accounting?.refillCount ? (
            <span>
              {t('accounts.detail_quota_refill_count', { refills: accounting.refillCount })}
            </span>
          ) : null}
          {accounting?.lastRefillAtMs ? (
            <span>
              {t('accounts.detail_quota_refill_time', {
                time: formatObservedAt(accounting.lastRefillAtMs, resolvedLocale),
              })}
            </span>
          ) : null}
          {showForecast && q.forecastRemaining ? (
            <span className={styles.amountLabel}>
              {t('accounts.detail_forecast_remaining', {
                cost: formatMoney(q.forecastRemaining.cost),
                tokens: formatCompactNumber(q.forecastRemaining.tokens),
                requests: formatCompactNumber(q.forecastRemaining.requests),
              })}
            </span>
          ) : null}
          {showForecast && q.forecastObservedAtMs ? (
            <span>
              {t('accounts.detail_forecast_observed', {
                time: formatObservedAt(q.forecastObservedAtMs, resolvedLocale),
              })}
            </span>
          ) : null}
        </div>
      ) : null}
      <div className={styles.sourceMetaMain}>
        <span className={styles.sourceMetaItem}>
          <IconDatabaseZap size={14} />
          {t(`accounts.quota_observation_source_${q.observationSource ?? 'api_query'}`, {
            defaultValue: q.observationSource ?? 'api_query',
          })}
        </span>
        <span className={styles.sourceMetaItem}>
          <IconClock size={13} />
          {q.observedAtMs !== null && q.observedAtMs !== undefined
            ? formatObservedAt(q.observedAtMs, resolvedLocale)
            : '-'}
        </span>
        <span className={styles.sourceMetaSyncLabel}>
          {t('accounts.detail_quota_latest_observation_time', {
            defaultValue: 'Most recent observation',
          })}
        </span>
        <span className={styles.sourceMetaItem}>
          {isReliableBoundary(q.boundaryAccuracy) ? (
            <IconShieldCheck size={13} />
          ) : (
            <IconShield size={13} />
          )}
          {t(`accounts.quota_boundary_${q.boundaryAccuracy ?? 'unknown'}`, {
            defaultValue: q.boundaryAccuracy ?? 'unknown',
          })}
        </span>
        {q.relationshipKind === 'concurrent_subwindow' && q.containerProviderWindowId ? (
          <span className={styles.sourceMetaItem} data-quota-window-relationship="subwindow">
            <IconTimer size={13} />
            {t('accounts.detail_quota_window_subwindow', {
              container: q.containerProviderWindowId,
            })}
          </span>
        ) : null}
      </div>
      {sourceMetaWarnings}
    </div>
  );

  const warningTitle = (() => {
    switch (reason) {
      case 'scope_unknown':
        return t('accounts.detail_scope_unknown');
      case 'boundary_incomplete':
        return t('accounts.detail_window_boundary_incomplete');
      case 'scope_incomplete':
        return t('accounts.detail_scope_incomplete', {
          defaultValue: '模型范围用量可能不完整',
          count: unmatchedScopeRequests,
        });
      case 'stale':
        return t('accounts.detail_quota_snapshot_stale');
      case 'usage_unavailable':
        return t('accounts.detail_model_window_usage_unavailable');
      case null:
      default:
        return '';
    }
  })();
  const warningDescription =
    reason === 'usage_unavailable'
      ? t('accounts.detail_model_window_usage_unavailable_desc')
      : null;
  const warning =
    reason !== null ? (
      <div
        className={styles.modelWarning}
        data-quota-model-warning={resolvedMode === 'model' ? 'true' : undefined}
        data-quota-window-warning-reason={reason}
        role="alert"
      >
        <span className={styles.warningIcon} aria-hidden="true">
          <IconTriangleAlert size={13} />
        </span>
        <div>
          <strong>{warningTitle}</strong>
          {warningDescription ? <p>{warningDescription}</p> : null}
        </div>
      </div>
    ) : null;
  const emptyUsage = empty ? (
    <div className={styles.modelEmptyUsage} data-quota-window-empty="true">
      {t('accounts.detail_model_window_empty_usage')}
      {forecastStateShortLabel && <span> · {forecastStateShortLabel}</span>}
    </div>
  ) : null;

  const isMetricOnly = q.remainingPercent === null && Boolean(q.amountLabel?.trim());

  const header = (
    <div className={styles.header}>
      <div className={styles.headerMain}>
        <span
          className={styles.windowIcon}
          data-quota-window-icon={resolvedMode === 'model' ? 'model' : (q.kind ?? 'unknown')}
        >
          {windowIconForKind(q.kind, resolvedMode)}
        </span>
        <div className={styles.headerLabel}>
          <div className={styles.titleRow}>
            <strong className={styles.titleLabel} title={title}>
              {title}
            </strong>
            {showDescriptionTip && q.description && (
              <InfoTooltip
                ariaLabel={t('accounts.detail_quota_info', { title })}
                content={
                  <>
                    {t('accounts.detail_quota_observed_note')}
                    <br />
                    {q.description}
                  </>
                }
              />
            )}
            {resetDisplay !== '-' && <span className={styles.resetBadge}>{resetText}</span>}
          </div>
          {!showDescriptionTip && q.description ? (
            <span className={styles.subtitle} title={q.description}>
              {q.description}
            </span>
          ) : null}
        </div>
      </div>
      <div className={styles.headerAside}>
        {isMetricOnly ? (
          <div className={styles.remaining} data-quota-metric-value="true">
            <strong>{q.amountLabel}</strong>
          </div>
        ) : (
          <div className={styles.remaining}>
            <span>
              {stale
                ? t('accounts.detail_quota_last_remaining')
                : t('accounts.detail_quota_remaining_label')}
            </span>
            <strong>{formatPercent(q.remainingPercent)}</strong>
          </div>
        )}
      </div>
    </div>
  );

  const progress = <QuotaProgress className={styles.bar} percent={q.remainingPercent} />;

  if (resolvedMode === 'other') {
    return (
      <div
        className={`${styles.card} ${styles.otherCard}`}
        data-quota-window-mode={q.windowMode ?? 'unknown'}
        data-quota-stale={stale || undefined}
        data-quota-window-availability={q.availability ?? 'unknown'}
        data-quota-card-mode="other"
        data-quota-metric-only={isMetricOnly ? 'true' : undefined}
      >
        {header}
        {isMetricOnly ? null : progress}
        {isMetricOnly ? null : (
          <div className={styles.meta}>
            {q.amountLabel ? <span className={styles.amountLabel}>{q.amountLabel}</span> : null}
            <span>
              {t('accounts.detail_used')}: {formatPercent(q.usedPercent)}
            </span>
            {q.windowMode === 'unknown' ? (
              <span className={styles.metaEmpty}>
                {t('accounts.detail_window_boundary_incomplete')}
              </span>
            ) : null}
          </div>
        )}
        {sourceMeta}
      </div>
    );
  }

  const previousRange = formatPreviousWindowRange(q, previousUsage, resolvedLocale);
  const scheduledRange = formatRange(
    q.previousCycle?.scheduledStartMs,
    q.previousCycle?.scheduledEndMs,
    resolvedLocale
  );
  const plannedRange =
    (hasEarlyReset || hasProviderReset) &&
    scheduledRange !== '-' &&
    scheduledRange !== previousRange
      ? t('accounts.detail_quota_planned_range', { range: scheduledRange })
      : undefined;
  const columnMessages = {
    labels: usageLabels,
    emptyMessage: t('accounts.detail_model_window_empty_usage'),
    unavailableMessage: t('accounts.detail_model_window_usage_unavailable'),
  };
  const comparison =
    hasInterval && hasStats ? (
      <div
        className={styles.compareColumns}
        data-quota-model-comparison={resolvedMode === 'model' ? 'true' : undefined}
        data-quota-standard-comparison={resolvedMode === 'standard' ? 'true' : undefined}
      >
        {(!stale || previousUsage?.matched) && (
          <UsageColumn
            {...columnMessages}
            title={
              q.previousPeriod === 'previous_equal_range'
                ? t('accounts.detail_previous_equal_range')
                : t('accounts.detail_previous_usage')
            }
            subtitle={previousRange}
            plannedRange={plannedRange}
            period="previous"
            usage={previousUsage}
          />
        )}
        {(!stale || usage?.matched) && (
          <UsageColumn
            {...columnMessages}
            title={
              stale ? t('accounts.detail_quota_observed_usage') : t('accounts.detail_current_used')
            }
            subtitle={formatCurrentWindowRange(
              q,
              usage,
              resolvedLocale,
              currentWindowBoundaryUnconfirmed
            )}
            period="current"
            usage={usage}
          />
        )}
        {!stale && (
          <ForecastColumn
            forecast={q.forecast}
            forecastState={q.forecastState}
            title={forecastColumnTitle}
            subtitle={forecastSubtitle}
            labels={{
              requests: t('accounts.detail_forecast_requests'),
              tokens: t('accounts.detail_forecast_tokens'),
              cost: t('accounts.detail_forecast_cost'),
            }}
            unavailableMessage={t('accounts.detail_forecast_success_rate_unavailable')}
            emptyMessage={forecastEmptyMessage}
          />
        )}
      </div>
    ) : null;
  return (
    <div
      className={styles.card}
      data-quota-window-mode={q.windowMode ?? 'unknown'}
      data-quota-window-availability={q.availability ?? 'unknown'}
      data-quota-card-mode={resolvedMode}
      data-quota-stale={stale || undefined}
    >
      {header}
      {progress}
      {warning}
      {emptyUsage}
      {stale && comparison ? (
        <details className={styles.history}>
          <summary>{t('accounts.detail_quota_history')}</summary>
          {comparison}
        </details>
      ) : (
        comparison
      )}
      {sourceMeta}
    </div>
  );
};
