import { renderToStaticMarkup } from 'react-dom/server';
import { act, create, type ReactTestRenderer } from 'react-test-renderer';
import type { TFunction } from 'i18next';
import { describe, expect, it, vi } from 'vitest';
import { MultiSelect } from '@/components/ui/MultiSelect';
import { MonitoringFiltersPanel } from './MonitoringFiltersPanel';

(
  globalThis as typeof globalThis & { IS_REACT_ACT_ENVIRONMENT?: boolean }
).IS_REACT_ACT_ENVIRONMENT = true;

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

  it('uses shared MultiSelect for API keys and forwards multi-value and clear updates', () => {
    const onApiKeyChange = vi.fn();
    const onApiKeyHashesChange = vi.fn();
    let renderer: ReactTestRenderer | null = null;
    act(() => {
      renderer = create(
        <MonitoringFiltersPanel
          timeRange="today"
          customRange={null}
          autoRefreshMs="30000"
          selectedAccount="all"
          selectedProvider="all"
          selectedModel="all"
          selectedChannel="all"
          selectedApiKeyHash="hash-a"
          selectedApiKeyHashes={['hash-a', 'hash-b']}
          selectedStatus="all"
          searchInput=""
          accountOptions={[]}
          providerOptions={[]}
          modelOptions={[]}
          channelOptions={[]}
          apiKeyOptions={[
            { value: 'all', label: 'All Keys' },
            { value: 'hash-a', label: 'Key A' },
            { value: 'hash-b', label: 'Key B' },
            { value: '__no_matching_api_key_id__', label: 'ID: missing' },
          ]}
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
          onApiKeyChange={onApiKeyChange}
          onApiKeyHashesChange={onApiKeyHashesChange}
          onStatusChange={() => {}}
          onSearchChange={() => {}}
          onClearFilters={() => {}}
        />
      );
    });

    const multiSelect = renderer!.root.findByType(MultiSelect);
    expect(multiSelect.props.size).toBe('sm');
    expect(multiSelect.props.allLabel).toBe('All Keys');
    expect(multiSelect.props.values).toEqual(['hash-a', 'hash-b']);
    expect(multiSelect.props.options).toEqual([
      { value: 'hash-a', label: 'Key A' },
      { value: 'hash-b', label: 'Key B' },
    ]);

    act(() => multiSelect.props.onChange(['hash-a', 'hash-b', '__no_matching_api_key_id__']));
    expect(onApiKeyHashesChange).toHaveBeenCalledWith(['hash-a', 'hash-b']);
    act(() => multiSelect.props.onChange([]));
    expect(onApiKeyHashesChange).toHaveBeenLastCalledWith([]);
    expect(onApiKeyChange).not.toHaveBeenCalled();

    act(() => renderer?.unmount());
  });

  it('displays unmatched apiKeyId sentinel in MultiSelect and clears it when deselected', () => {
    const onApiKeyHashesChange = vi.fn();
    let renderer: ReactTestRenderer | null = null;
    act(() => {
      renderer = create(
        <MonitoringFiltersPanel
          timeRange="today"
          customRange={null}
          autoRefreshMs="30000"
          selectedAccount="all"
          selectedProvider="all"
          selectedModel="all"
          selectedChannel="all"
          selectedApiKeyHash="__no_matching_api_key_id__"
          selectedStatus="all"
          searchInput=""
          accountOptions={[]}
          providerOptions={[]}
          modelOptions={[]}
          channelOptions={[]}
          apiKeyOptions={[
            { value: 'all', label: 'All Keys' },
            { value: 'hash-a', label: 'Key A' },
            { value: '__no_matching_api_key_id__', label: 'ID: missing' },
          ]}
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
          onApiKeyHashesChange={onApiKeyHashesChange}
          onStatusChange={() => {}}
          onSearchChange={() => {}}
          onClearFilters={() => {}}
        />
      );
    });

    const multiSelect = renderer!.root.findByType(MultiSelect);
    expect(multiSelect.props.values).toEqual(['__no_matching_api_key_id__']);
    expect(multiSelect.props.options.map((item: { value: string }) => item.value)).toContain(
      '__no_matching_api_key_id__'
    );
    act(() => multiSelect.props.onChange([]));
    expect(onApiKeyHashesChange).toHaveBeenCalledWith([]);
    act(() => renderer?.unmount());
  });

  it('supports quick exclude 429, preserves raw typing with trailing comma, validates invalid codes, and shows old-Manager compat warning', () => {
    const onQuickExclude429Toggle = vi.fn();
    const onFailureStatusCodesInputChange = vi.fn();
    const onFailureStatusCodesCommit = vi.fn();
    const onFailureStatusCodesCancel = vi.fn();
    const onFailureStatusCodesClear = vi.fn();
    const onFailureStatusCodeModeChange = vi.fn();

    let renderer: ReactTestRenderer | null = null;
    act(() => {
      renderer = create(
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
          failureStatusCodeMode="exclude"
          failureStatusCodes={[429]}
          failureStatusCodesInput="429,"
          failureStatusCodesError={null}
          failureStatusCodeServerUnsupported={false}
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
          onFailureStatusCodeModeChange={onFailureStatusCodeModeChange}
          onFailureStatusCodesInputChange={onFailureStatusCodesInputChange}
          onFailureStatusCodesCommit={onFailureStatusCodesCommit}
          onFailureStatusCodesCancel={onFailureStatusCodesCancel}
          onFailureStatusCodesClear={onFailureStatusCodesClear}
          onQuickExclude429Toggle={onQuickExclude429Toggle}
          onSearchChange={() => {}}
          onClearFilters={() => {}}
        />
      );
    });

    const input = renderer!.root.findByProps({
      'aria-label': 'monitoring.filter_http_status_input_aria',
    });
    expect(input.props.value).toBe('429,');
    act(() => input.props.onChange({ target: { value: '429, 500' } }));
    expect(onFailureStatusCodesInputChange).toHaveBeenCalledWith('429, 500');
    act(() => input.props.onBlur());
    expect(onFailureStatusCodesCommit).toHaveBeenCalledTimes(1);
    act(() => input.props.onKeyDown({ key: 'Escape', preventDefault: vi.fn() }));
    expect(onFailureStatusCodesCancel).toHaveBeenCalledTimes(1);

    const collectText = (node: unknown): string => {
      if (typeof node === 'string' || typeof node === 'number') return String(node);
      if (Array.isArray(node)) return node.map(collectText).join(' ');
      if (node && typeof node === 'object' && 'children' in node) {
        return collectText(node.children);
      }
      return '';
    };

    const quickButton = renderer!.root
      .findAllByType('button')
      .find((node) =>
        collectText(node).includes('monitoring.filter_http_status_quick_exclude_429')
      );
    expect(quickButton).toBeTruthy();
    expect(quickButton!.props['aria-pressed']).toBe(true);
    act(() => quickButton!.props.onClick());
    expect(onQuickExclude429Toggle).toHaveBeenCalledTimes(1);

    const includeModeBtn = renderer!.root
      .findAllByType('button')
      .find((node) =>
        collectText(node).includes('monitoring.filter_http_status_mode_include')
      );
    expect(includeModeBtn).toBeTruthy();
    act(() => includeModeBtn!.props.onClick());
    expect(onFailureStatusCodeModeChange).toHaveBeenCalledWith('include');

    // Scope notice shown when supported
    const statusNotice = renderer!.root.findByProps({ role: 'status' });
    expect(statusNotice.children.join('')).toContain('monitoring.filter_http_status_scope_exclude');

    // Rerender with invalid input + old Manager incompatibility warning
    act(() => {
      renderer!.update(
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
          failureStatusCodeMode="exclude"
          failureStatusCodes={[429]}
          failureStatusCodesInput="429, abc"
          failureStatusCodesError="Invalid HTTP status code: abc"
          failureStatusCodeServerUnsupported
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
          onFailureStatusCodeModeChange={onFailureStatusCodeModeChange}
          onFailureStatusCodesInputChange={onFailureStatusCodesInputChange}
          onFailureStatusCodesCommit={onFailureStatusCodesCommit}
          onFailureStatusCodesCancel={onFailureStatusCodesCancel}
          onFailureStatusCodesClear={onFailureStatusCodesClear}
          onQuickExclude429Toggle={onQuickExclude429Toggle}
          onSearchChange={() => {}}
          onClearFilters={() => {}}
        />
      );
    });

    const alerts = renderer!.root.findAllByProps({ role: 'alert' });
    const alertText = alerts.map((node) => collectText(node)).join(' ');
    expect(alertText).toContain('Invalid HTTP status code: abc');
    expect(alertText).toContain('monitoring.filter_http_status_compat_title');

    // While pending on an old Manager, pending status copy takes precedence over settled local-filter copy,
    // and when URL mode is invalid (unset), clicking Exclude fires onFailureStatusCodeModeChange('exclude').
    act(() => {
      renderer!.update(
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
          failureStatusCodeMode="exclude"
          failureStatusModeUnset
          failureStatusCodes={[429]}
          failureStatusCodesInput="429"
          failureStatusCodesError='Invalid HTTP status filter mode "bogus" in URL.'
          failureStatusCodeServerUnsupported
          failureStatusFilterPending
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
          onFailureStatusCodeModeChange={onFailureStatusCodeModeChange}
          onFailureStatusCodesInputChange={onFailureStatusCodesInputChange}
          onFailureStatusCodesCommit={onFailureStatusCodesCommit}
          onFailureStatusCodesCancel={onFailureStatusCodesCancel}
          onFailureStatusCodesClear={onFailureStatusCodesClear}
          onQuickExclude429Toggle={onQuickExclude429Toggle}
          onSearchChange={() => {}}
          onClearFilters={() => {}}
        />
      );
    });

    const pendingAlerts = renderer!.root.findAllByProps({ role: 'alert' });
    const pendingAlertText = pendingAlerts.map((node) => collectText(node)).join(' ');
    expect(pendingAlertText).not.toContain('monitoring.filter_http_status_compat_title');
    const pendingStatuses = renderer!.root.findAllByProps({ role: 'status' });
    expect(pendingStatuses.map((node) => collectText(node)).join(' ')).toContain(
      'monitoring.filter_http_status_scope_pending'
    );

    const excludeModeBtn = renderer!.root
      .findAllByType('button')
      .find((btn) => collectText(btn) === 'monitoring.filter_http_status_mode_exclude');
    expect(excludeModeBtn).toBeDefined();
    act(() => {
      excludeModeBtn!.props.onClick();
    });
    expect(onFailureStatusCodeModeChange).toHaveBeenCalledWith('exclude');

    act(() => renderer?.unmount());
  });
});
