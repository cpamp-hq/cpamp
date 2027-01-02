import { useState } from 'react';
import type { TFunction } from 'i18next';
import { MobileFilterSheet } from '@/components/common/MobileFilterSheet';
import { Button } from '@/components/ui/Button';
import { Input } from '@/components/ui/Input';
import { MultiSelect } from '@/components/ui/MultiSelect';
import { SegmentedTabs } from '@/components/ui/SegmentedTabs';
import { Select, type SelectOption } from '@/components/ui/Select';
import {
  MONITORING_QUICK_EXCLUDE_STATUS_CODE,
  type MonitoringFailureStatusCodeMode,
} from '@/features/monitoring/model/failureStatusCodeFilter';
import {
  IconRefreshCw,
  IconSearch,
  IconSlidersHorizontal,
  IconTimer,
  IconX,
} from '@/components/ui/icons';
import { UsageTimeRangeControl } from '@/components/usage/UsageTimeRangeControl';
import type {
  UsageTimeRangeBounds,
  UsageVisibleTimeRange,
} from '@/components/usage/timeRangePresets';
import type { MonitoringCustomTimeRange } from '@/features/monitoring/model/types';
import styles from '../MonitoringCenterPage.module.scss';

export type MonitoringActiveDrilldownChip = {
  key: string;
  label: string;
  value: string;
  onClear?: () => void;
};

type MonitoringFiltersPanelProps = {
  timeRange: UsageVisibleTimeRange;
  customRange: MonitoringCustomTimeRange | null;
  autoRefreshMs: string;
  selectedAccount: string;
  selectedProvider: string;
  selectedModel: string;
  selectedChannel: string;
  selectedApiKeyHash: string;
  selectedApiKeyHashes?: ReadonlyArray<string>;
  selectedStatus: string;
  failureStatusCodeMode?: MonitoringFailureStatusCodeMode;
  failureStatusCodes?: ReadonlyArray<number>;
  failureStatusCodesInput?: string;
  failureStatusCodesError?: string | null;
  failureStatusCodeServerUnsupported?: boolean;
  failureStatusModeUnset?: boolean;
  failureStatusFilterPending?: boolean;
  failureStatusFilterFailed?: boolean;
  quickExclude429Disabled?: boolean;
  quickExclude429Title?: string;
  searchInput: string;
  accountOptions: ReadonlyArray<SelectOption>;
  providerOptions: ReadonlyArray<SelectOption>;
  modelOptions: ReadonlyArray<SelectOption>;
  channelOptions: ReadonlyArray<SelectOption>;
  apiKeyOptions: ReadonlyArray<SelectOption>;
  statusOptions: ReadonlyArray<SelectOption>;
  combinedError: string | null;
  usageStatisticsEnabled: boolean;
  overallLoading: boolean;
  activeDrilldownFilters?: ReadonlyArray<MonitoringActiveDrilldownChip>;
  t: TFunction;
  onTimeRangeChange: (value: UsageVisibleTimeRange) => void;
  onCustomRangeApply: (range: UsageTimeRangeBounds) => void;
  onAutoRefreshChange: (value: string) => void;
  onRefreshAll: () => void | Promise<void>;
  onAccountFilterChange: (value: string) => void;
  onProviderChange: (value: string) => void;
  onModelChange: (value: string) => void;
  onChannelChange: (value: string) => void;
  onApiKeyChange: (value: string) => void;
  onApiKeyHashesChange?: (values: string[]) => void;
  onStatusChange: (value: string) => void;
  onFailureStatusCodeModeChange?: (mode: MonitoringFailureStatusCodeMode) => void;
  onFailureStatusCodesInputChange?: (value: string) => void;
  onFailureStatusCodesFocus?: () => void;
  onFailureStatusCodesCommit?: () => void;
  onFailureStatusCodesCancel?: () => void;
  onFailureStatusCodesClear?: () => void;
  onQuickExclude429Toggle?: () => void;
  onSearchChange: (value: string) => void;
  onClearFilters: () => void;
};

const AUTO_REFRESH_OPTIONS = [
  { value: '0', labelKey: 'monitoring.auto_refresh_off' },
  { value: '5000', labelKey: 'monitoring.auto_refresh_5s' },
  { value: '10000', labelKey: 'monitoring.auto_refresh_10s' },
  { value: '30000', labelKey: 'monitoring.auto_refresh_30s' },
  { value: '60000', labelKey: 'monitoring.auto_refresh_60s' },
  { value: '300000', labelKey: 'monitoring.auto_refresh_5m' },
];

const shortLabel = (t: TFunction, shortKey: string, fallbackKey: string) => {
  const fallback = t(fallbackKey);
  const label = t(shortKey, { defaultValue: fallback });
  return label === shortKey ? fallback : label;
};

export function MonitoringFiltersPanel({
  timeRange,
  customRange,
  autoRefreshMs,
  selectedAccount,
  selectedProvider,
  selectedModel,
  selectedChannel,
  selectedApiKeyHash,
  selectedApiKeyHashes,
  selectedStatus,
  failureStatusCodeMode = 'exclude',
  failureStatusCodes = [],
  failureStatusCodesInput = '',
  failureStatusCodesError = null,
  failureStatusCodeServerUnsupported = false,
  failureStatusModeUnset = false,
  failureStatusFilterPending = false,
  failureStatusFilterFailed = false,
  quickExclude429Disabled = false,
  quickExclude429Title,
  searchInput,
  accountOptions,
  providerOptions,
  modelOptions,
  channelOptions,
  apiKeyOptions,
  statusOptions,
  combinedError,
  usageStatisticsEnabled,
  overallLoading,
  activeDrilldownFilters = [],
  t,
  onTimeRangeChange,
  onCustomRangeApply,
  onAutoRefreshChange,
  onRefreshAll,
  onAccountFilterChange,
  onProviderChange,
  onModelChange,
  onChannelChange,
  onApiKeyChange,
  onApiKeyHashesChange,
  onStatusChange,
  onFailureStatusCodeModeChange,
  onFailureStatusCodesInputChange,
  onFailureStatusCodesFocus,
  onFailureStatusCodesCommit,
  onFailureStatusCodesCancel,
  onFailureStatusCodesClear,
  onQuickExclude429Toggle,
  onSearchChange,
  onClearFilters,
}: MonitoringFiltersPanelProps) {
  const [mobileFiltersOpen, setMobileFiltersOpen] = useState(false);
  const autoRefreshLabel = shortLabel(
    t,
    'monitoring.auto_refresh_short',
    'monitoring.auto_refresh'
  );
  const clearFiltersLabel = shortLabel(
    t,
    'monitoring.clear_filters_short',
    'monitoring.clear_filters'
  );
  const filtersButtonLabel = t('common.filters', { defaultValue: 'Filters' });

  const findOptionLabel = (options: readonly SelectOption[], value: string) =>
    options.find((option) => option.value === value)?.label ?? value;

  const hasUnmatchedApiKeySentinel = selectedApiKeyHash === '__no_matching_api_key_id__';
  const normalizedSelectedApiKeyHashes =
    selectedApiKeyHashes && selectedApiKeyHashes.length > 0
      ? Array.from(
          new Set(
            selectedApiKeyHashes
              .map((value) => value.trim())
              .filter(
                (value) => value && value !== 'all' && value !== '__no_matching_api_key_id__'
              )
          )
        )
      : selectedApiKeyHash &&
          selectedApiKeyHash !== 'all' &&
          !hasUnmatchedApiKeySentinel
        ? [selectedApiKeyHash]
        : [];
  const apiKeyMultiSelectValues = hasUnmatchedApiKeySentinel
    ? ['__no_matching_api_key_id__']
    : normalizedSelectedApiKeyHashes;
  const apiKeyAllLabel =
    apiKeyOptions.find((option) => option.value === 'all')?.label ??
    shortLabel(t, 'monitoring.filter_all_api_keys_short', 'monitoring.filter_all_api_keys');
  const apiKeyMultiSelectOptions = apiKeyOptions.filter(
    (option) =>
      option.value !== 'all' &&
      (hasUnmatchedApiKeySentinel || option.value !== '__no_matching_api_key_id__')
  );

  const activeFilterChips: string[] = [];
  if (selectedAccount !== 'all') activeFilterChips.push(findOptionLabel(accountOptions, selectedAccount));
  if (selectedProvider !== 'all') {
    activeFilterChips.push(findOptionLabel(providerOptions, selectedProvider));
  }
  if (selectedModel !== 'all') activeFilterChips.push(findOptionLabel(modelOptions, selectedModel));
  if (selectedChannel !== 'all') activeFilterChips.push(findOptionLabel(channelOptions, selectedChannel));
  if (hasUnmatchedApiKeySentinel) {
    activeFilterChips.push(findOptionLabel(apiKeyOptions, '__no_matching_api_key_id__'));
  } else if (normalizedSelectedApiKeyHashes.length > 0) {
    activeFilterChips.push(
      normalizedSelectedApiKeyHashes
        .map((hash) => findOptionLabel(apiKeyOptions, hash))
        .join(', ')
    );
  }
  if (selectedStatus !== 'all') activeFilterChips.push(findOptionLabel(statusOptions, selectedStatus));
  const hasActiveFailureStatusFilter = failureStatusCodes.length > 0;
  const isQuickExclude429Active =
    failureStatusCodeMode === 'exclude' &&
    failureStatusCodes.includes(MONITORING_QUICK_EXCLUDE_STATUS_CODE);
  const showFailureStatusControls = Boolean(
    onFailureStatusCodesInputChange || onQuickExclude429Toggle
  );
  activeDrilldownFilters.forEach((chip) => {
    activeFilterChips.push(`${chip.label}: ${chip.value}`);
  });

  const activeMobileFilterCount = activeFilterChips.length;
  const mobileFilterSummary =
    activeFilterChips.length > 0
      ? activeFilterChips.join(' · ')
      : t('common.all_filters', { defaultValue: 'All filters' });

  const renderAutoRefreshField = () => (
    <div className={styles.autoRefreshField}>
      <span className={styles.autoRefreshLabel} title={t('monitoring.auto_refresh')}>
        <IconTimer size={15} />
        {autoRefreshLabel}
      </span>
      <Select
        className={styles.autoRefreshSelect}
        triggerClassName={styles.autoRefreshSelectTrigger}
        value={autoRefreshMs}
        options={AUTO_REFRESH_OPTIONS.map((option) => ({
          value: option.value,
          label: t(option.labelKey),
        }))}
        onChange={onAutoRefreshChange}
        ariaLabel={t('monitoring.auto_refresh')}
        fullWidth={false}
      />
    </div>
  );

  const renderScopeSelects = () => (
    <>
      <div className={styles.filterAccountStack}>
        <Select
          value={selectedAccount}
          options={accountOptions}
          onChange={onAccountFilterChange}
          ariaLabel={t('monitoring.filter_account')}
          triggerClassName={styles.filterSelectTrigger}
        />
      </div>
      <Select
        value={selectedProvider}
        options={providerOptions}
        onChange={onProviderChange}
        ariaLabel={t('monitoring.filter_provider')}
        triggerClassName={styles.filterSelectTrigger}
      />
      <Select
        value={selectedModel}
        options={modelOptions}
        onChange={onModelChange}
        ariaLabel={t('monitoring.filter_model')}
        triggerClassName={styles.filterSelectTrigger}
      />
      <Select
        value={selectedChannel}
        options={channelOptions}
        onChange={onChannelChange}
        ariaLabel={t('monitoring.filter_channel')}
        triggerClassName={styles.filterSelectTrigger}
      />
      <MultiSelect
        values={apiKeyMultiSelectValues}
        options={apiKeyMultiSelectOptions}
        onChange={(values) => {
          const nextValues = values.filter(
            (value) => value && value !== 'all' && value !== '__no_matching_api_key_id__'
          );
          if (onApiKeyHashesChange) {
            onApiKeyHashesChange(nextValues);
            return;
          }
          onApiKeyChange(nextValues[0] || 'all');
        }}
        allLabel={apiKeyAllLabel}
        ariaLabel={t('monitoring.filter_api_key')}
        size="sm"
        triggerClassName={styles.filterSelectTrigger}
      />
      <Select
        value={selectedStatus}
        options={statusOptions}
        onChange={onStatusChange}
        ariaLabel={t('monitoring.filter_status')}
        triggerClassName={styles.filterSelectTrigger}
      />
    </>
  );

  const renderFailureStatusCodeControl = (idPrefix: string) => {
    if (!showFailureStatusControls) return null;
    const errorId = `${idPrefix}-failure-status-error`;
    const modeItems: ReadonlyArray<{
      id: MonitoringFailureStatusCodeMode;
      label: string;
    }> = [
      {
        id: 'exclude',
        label: t('monitoring.filter_http_status_mode_exclude', { defaultValue: 'Exclude' }),
      },
      {
        id: 'include',
        label: t('monitoring.filter_http_status_mode_include', { defaultValue: 'Only' }),
      },
    ];
    return (
      <div className={styles.failureStatusFilterGroup}>
        <div className={styles.failureStatusFilterRow}>
          <span className={styles.failureStatusFilterLabel}>
            {t('monitoring.filter_http_status_label', { defaultValue: 'HTTP failure status' })}
          </span>
          <Button
            type="button"
            variant={isQuickExclude429Active ? 'primary' : 'secondary'}
            size="sm"
            className={styles.failureStatusQuickButton}
            aria-pressed={isQuickExclude429Active}
            disabled={quickExclude429Disabled}
            title={quickExclude429Title}
            onClick={() => onQuickExclude429Toggle?.()}
          >
            {t('monitoring.filter_http_status_quick_exclude_429', {
              defaultValue: 'Exclude 429',
            })}
          </Button>
          <SegmentedTabs
            idBase={`${idPrefix}-failure-status-mode`}
            variant="joined"
            size="sm"
            roleMode="group"
            responsiveFullWidth={false}
            ariaLabel={t('monitoring.filter_http_status_mode_aria', {
              defaultValue: 'HTTP failure status filter mode',
            })}
            activeTab={
              failureStatusModeUnset
                ? ('' as MonitoringFailureStatusCodeMode)
                : failureStatusCodeMode
            }
            items={modeItems}
            onChange={(mode) => onFailureStatusCodeModeChange?.(mode)}
          />
          <div className={styles.failureStatusInputWrap}>
            <Input
              value={failureStatusCodesInput}
              onFocus={() => onFailureStatusCodesFocus?.()}
              onChange={(event) => onFailureStatusCodesInputChange?.(event.target.value)}
              onBlur={() => onFailureStatusCodesCommit?.()}
              onKeyDown={(event) => {
                if (event.key === 'Enter') {
                  event.preventDefault();
                  onFailureStatusCodesCommit?.();
                } else if (event.key === 'Escape') {
                  event.preventDefault();
                  event.stopPropagation?.();
                  event.nativeEvent?.stopImmediatePropagation?.();
                  onFailureStatusCodesCancel?.();
                }
              }}
              placeholder={t('monitoring.filter_http_status_placeholder', {
                defaultValue: 'e.g. 429, 500',
              })}
              aria-label={t('monitoring.filter_http_status_input_aria', {
                defaultValue: 'HTTP failure status codes (100-599, comma-separated)',
              })}
              aria-invalid={Boolean(failureStatusCodesError)}
              aria-describedby={failureStatusCodesError ? errorId : undefined}
              className={styles.failureStatusInput}
              rightElement={
                failureStatusCodesInput.length > 0 && onFailureStatusCodesClear ? (
                  <button
                    type="button"
                    className={styles.failureStatusClearButton}
                    onClick={onFailureStatusCodesClear}
                    aria-label={t('monitoring.filter_http_status_clear', {
                      defaultValue: 'Clear HTTP status filter',
                    })}
                  >
                    <IconX size={13} />
                  </button>
                ) : undefined
              }
            />
          </div>
        </div>
        {failureStatusCodesError ? (
          <div id={errorId} className={styles.failureStatusValidationError} role="alert">
            {failureStatusCodesError}
          </div>
        ) : null}
      </div>
    );
  };

  return (
    <div className={styles.filterToolbar}>
      <div className={styles.controlBar}>
        <UsageTimeRangeControl
          value={timeRange}
          customRange={customRange}
          t={t}
          ariaLabel={t('monitoring.time_range_label', { defaultValue: '时间范围' })}
          onPresetChange={(range) => onTimeRangeChange(range)}
          onCustomRangeApply={onCustomRangeApply}
        />

        <div className={styles.filterSearchInputWrap}>
          <Input
            value={searchInput}
            onChange={(event) => onSearchChange(event.target.value)}
            placeholder={t('monitoring.search_placeholder')}
            className={styles.filterSearchInput}
            rightElement={<IconSearch size={16} />}
            aria-label={t('monitoring.search_placeholder')}
          />
        </div>

        <div className={styles.refreshControls}>
          {renderAutoRefreshField()}

          <Button
            variant="secondary"
            size="sm"
            onClick={() => void onRefreshAll()}
            disabled={overallLoading}
          >
            <IconRefreshCw
              size={15}
              className={overallLoading ? styles.refreshIconSpinning : styles.refreshIcon}
            />
            <span className={styles.refreshButtonLabel}>{t('usage_stats.refresh')}</span>
          </Button>

          <Button
            variant="secondary"
            size="sm"
            onClick={onClearFilters}
            title={t('monitoring.clear_filters')}
            aria-label={t('monitoring.clear_filters')}
          >
            <IconSlidersHorizontal size={15} />
            <span>{clearFiltersLabel}</span>
          </Button>
        </div>

        <div className={styles.mobileFilterActions}>
          <Button
            type="button"
            variant="secondary"
            size="sm"
            className={styles.mobileFilterButton}
            onClick={() => setMobileFiltersOpen(true)}
            aria-label={filtersButtonLabel}
          >
            <IconSlidersHorizontal size={15} />
            <span>{filtersButtonLabel}</span>
            {activeMobileFilterCount > 0 ? (
              <span className={styles.mobileFilterCount}>{activeMobileFilterCount}</span>
            ) : null}
          </Button>
          <span className={styles.mobileFilterSummary} title={mobileFilterSummary}>
            {mobileFilterSummary}
          </span>
          <Button
            type="button"
            variant="secondary"
            size="sm"
            className={styles.mobileRefreshButton}
            onClick={() => void onRefreshAll()}
            disabled={overallLoading}
          >
            <IconRefreshCw
              size={15}
              className={overallLoading ? styles.refreshIconSpinning : styles.refreshIcon}
            />
            <span className={styles.refreshButtonLabel}>{t('usage_stats.refresh')}</span>
          </Button>
        </div>
      </div>
      <div className={styles.filterBar}>
        <div className={styles.filterGrid}>{renderScopeSelects()}</div>
        {renderFailureStatusCodeControl('desktop')}
      </div>
      {activeDrilldownFilters.length > 0 ? (
        <div className={styles.drilldownChipRow}>
          {activeDrilldownFilters.map((chip) => (
            <span key={chip.key} className={styles.filterChip} data-drilldown-key={chip.key}>
              <span>
                {chip.label}: {chip.value}
              </span>
              {chip.onClear ? (
                <button
                  type="button"
                  className={styles.drilldownChipClear}
                  onClick={chip.onClear}
                  aria-label={`${clearFiltersLabel}: ${chip.label}`}
                >
                  <IconX size={12} />
                </button>
              ) : null}
            </span>
          ))}
        </div>
      ) : null}
      <MobileFilterSheet
        open={mobileFiltersOpen}
        title={filtersButtonLabel}
        summary={mobileFilterSummary}
        resetLabel={t('common.reset')}
        confirmLabel={t('common.confirm')}
        closeLabel={t('common.close')}
        titleId="monitoring-mobile-filter-title"
        onClose={() => setMobileFiltersOpen(false)}
        onReset={() => {
          onClearFilters();
          setMobileFiltersOpen(false);
        }}
        resetDisabled={activeMobileFilterCount === 0 && !searchInput.trim()}
      >
        <div className={styles.mobileFilterSheetStack}>
          {renderScopeSelects()}
          {renderFailureStatusCodeControl('mobile')}
          {renderAutoRefreshField()}
        </div>
      </MobileFilterSheet>

      {hasActiveFailureStatusFilter && failureStatusFilterFailed ? null : hasActiveFailureStatusFilter &&
        failureStatusFilterPending ? (
        <div className={styles.failureStatusScopeNotice} role="status">
          {t('monitoring.filter_http_status_scope_pending', {
            codes: failureStatusCodes.join(', '),
            defaultValue:
              'Applying HTTP failure status filter ({{codes}})… Displayed statistics will update when the request completes.',
          })}
        </div>
      ) : hasActiveFailureStatusFilter &&
        failureStatusCodeServerUnsupported ? (
        <div className={styles.failureStatusCompatWarning} role="alert">
          <strong>
            {t('monitoring.filter_http_status_compat_title', {
              defaultValue: 'Manager Server version does not support HTTP status filtering for statistics',
            })}
          </strong>
          <span>
            {t('monitoring.filter_http_status_compat_body', {
              defaultValue:
                'Summary KPIs, Accounts, and API Keys remain unfiltered on this Manager Server version. Only loaded Realtime rows are filtered locally. Upgrade Manager Server for consistent statistics.',
            })}
          </span>
        </div>
      ) : hasActiveFailureStatusFilter ? (
        <div className={styles.failureStatusScopeNotice} role="status">
          {t(
            failureStatusCodeMode === 'include'
              ? 'monitoring.filter_http_status_scope_include'
              : 'monitoring.filter_http_status_scope_exclude',
            {
              codes: failureStatusCodes.join(', '),
              defaultValue:
                failureStatusCodeMode === 'include'
                  ? 'Monitoring view is filtered to HTTP {{codes}} failures only (failures without an HTTP status code are excluded). Original events, Dashboard, billing, and credential health are unchanged.'
                  : 'Monitoring KPIs, Accounts, API Keys, and Realtime events exclude HTTP {{codes}} failures (failures without an HTTP status code are kept). Original events, Dashboard, billing, and credential health are unchanged.',
            }
          )}
        </div>
      ) : null}

      {combinedError ? <div className={styles.errorBox}>{combinedError}</div> : null}
      {!usageStatisticsEnabled ? (
        <div className={styles.callout}>
          <strong>{t('monitoring.usage_disabled_title')}</strong>
          <span>{t('monitoring.usage_disabled_body')}</span>
        </div>
      ) : null}
    </div>
  );
}
