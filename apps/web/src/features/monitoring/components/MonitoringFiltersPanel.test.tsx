import { renderToStaticMarkup } from 'react-dom/server';
import type { TFunction } from 'i18next';
import { describe, expect, it } from 'vitest';
import { MonitoringFiltersPanel } from './MonitoringFiltersPanel';

const t = ((key: string) => key) as TFunction;

describe('MonitoringFiltersPanel time ranges', () => {
  it('places yesterday after today in the Request Monitoring presets', () => {
    const markup = renderToStaticMarkup(
      <MonitoringFiltersPanel
        timeRange="today"
        customRange={null}
        autoRefreshMs="30000"
        selectedAccount="all"
        selectedProvider="all"
        selectedModel="all"
        selectedChannel="all"
        selectedApiKeyHash="all"
        selectedStatus="all"
        excludedFailCodes=""
        searchInput=""
        accountOptions={[]}
        providerOptions={[]}
        modelOptions={[]}
        channelOptions={[]}
        apiKeyOptions={[]}
        statusOptions={[]}
        combinedError={null}
        usageStatisticsEnabled
        overallLoading={false}
        t={t}
        onTimeRangeChange={() => {}}
        onCustomRangeApply={() => {}}
        onAutoRefreshChange={() => {}}
        onRefreshAll={() => {}}
        onAccountFilterChange={() => {}}
        onProviderChange={() => {}}
        onModelChange={() => {}}
        onChannelChange={() => {}}
        onApiKeyChange={() => {}}
        onStatusChange={() => {}}
        onExcludedFailCodesChange={() => {}}
        onSearchChange={() => {}}
        onClearFilters={() => {}}
      />
    );

    const rangeLabels = [
      'usage_time_range.today',
      'usage_time_range.yesterday',
      'usage_time_range.this_week',
      'usage_time_range.this_month',
      'usage_time_range.custom',
    ];
    const labelPositions = rangeLabels.map((label) => markup.indexOf(`>${label}<`));

    expect(labelPositions.every((position) => position >= 0)).toBe(true);
    expect(labelPositions).toEqual([...labelPositions].sort((left, right) => left - right));
  });

  it('renders visible and clearable active drilldown chips such as auth_index', () => {
    const markup = renderToStaticMarkup(
      <MonitoringFiltersPanel
        timeRange="today"
        customRange={null}
        autoRefreshMs="30000"
        selectedAccount="all"
        selectedProvider="all"
        selectedModel="all"
        selectedChannel="all"
        selectedApiKeyHash="all"
        selectedStatus="all"
        excludedFailCodes=""
        searchInput=""
        accountOptions={[]}
        providerOptions={[]}
        modelOptions={[]}
        channelOptions={[]}
        apiKeyOptions={[]}
        statusOptions={[]}
        combinedError={null}
        usageStatisticsEnabled
        overallLoading={false}
        activeDrilldownFilters={[
          {
            key: 'auth_index',
            label: 'auth_index',
            value: 'auth-idx-7',
            onClear: () => {},
          },
        ]}
        t={t}
        onTimeRangeChange={() => {}}
        onCustomRangeApply={() => {}}
        onAutoRefreshChange={() => {}}
        onRefreshAll={() => {}}
        onAccountFilterChange={() => {}}
        onProviderChange={() => {}}
        onModelChange={() => {}}
        onChannelChange={() => {}}
        onApiKeyChange={() => {}}
        onStatusChange={() => {}}
        onExcludedFailCodesChange={() => {}}
        onSearchChange={() => {}}
        onClearFilters={() => {}}
      />
    );

    expect(markup).toContain('data-drilldown-key="auth_index"');
    expect(markup).toContain('auth_index: auth-idx-7');
    const filterBarIndex = markup.indexOf('filterBar');
    const chipRowIndex = markup.indexOf('drilldownChipRow');
    expect(filterBarIndex).toBeGreaterThanOrEqual(0);
    expect(chipRowIndex).toBeGreaterThan(filterBarIndex);
    const betweenBarAndChip = markup.slice(filterBarIndex, chipRowIndex);
    expect(betweenBarAndChip).toContain('</div></div>');
  });
});
