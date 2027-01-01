import { act } from 'react';
import { create, type ReactTestInstance, type ReactTestRenderer } from 'react-test-renderer';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import type {
  MonitoringQuotaHistoryCycleDetail,
  MonitoringQuotaHistoryCycleItem,
  MonitoringQuotaHistoryResponse,
} from '@/services/api/usageService';
import { QuotaHistoryDrawer } from './QuotaHistoryDrawer';
import { QuotaHistoryPanel } from './QuotaHistoryPanel';
import type { QuotaHistoryTargetContext } from './quotaHistoryModel';

const mockNavigate = vi.fn();
const mockGetQuotaHistory = vi.fn();

vi.mock('react-router-dom', () => ({
  useNavigate: () => mockNavigate,
}));

vi.mock('react-i18next', () => ({
  initReactI18next: { type: '3rdParty', init: () => {} },
  useTranslation: () => ({
    t: (key: string, opts?: Record<string, unknown>) =>
      opts ? `${key}:${JSON.stringify(opts)}` : key,
    i18n: { language: 'en' },
  }),
}));

vi.mock('@/components/charts/EChartsView', () => ({
  EChartsView: (props: Record<string, unknown>) => <div data-mock="echarts" {...props} />,
}));

vi.mock('@/components/ui/Drawer', () => ({
  Drawer: ({
    open,
    children,
    title,
  }: {
    open: boolean;
    children?: React.ReactNode;
    title?: React.ReactNode;
  }) =>
    open ? (
      <div data-testid="mock-drawer">
        <div>{title}</div>
        {children}
      </div>
    ) : null,
}));

vi.mock('@/stores', () => ({
  useAuthStore: (selector: (state: { apiBase: string; managementKey: string }) => unknown) =>
    selector({ apiBase: 'http://cpa.local', managementKey: 'test-key' }),
  useThemeStore: (selector: (state: { resolvedTheme: 'light' | 'dark' }) => unknown) =>
    selector({ resolvedTheme: 'light' }),
}));

vi.mock('@/services/api/usageService', () => ({
  monitoringAnalyticsApi: {
    getQuotaHistory: (...args: unknown[]) => mockGetQuotaHistory(...args),
  },
}));

const getText = (node: ReactTestInstance): string =>
  node.children
    .map((child) => {
      if (typeof child === 'string' || typeof child === 'number') return String(child);
      return getText(child);
    })
    .join('');

const makeCycle = (
  cycleId: number,
  overrides: Partial<MonitoringQuotaHistoryCycleItem> = {}
): MonitoringQuotaHistoryCycleItem => ({
  cycle_id: cycleId,
  logical_window_id: 10,
  activation_id: 1,
  activation_generation: 1,
  provider: 'codex',
  provider_window_id: 'five-hour',
  window_label: '5h Window',
  window_kind: 'five_hour',
  window_mode: 'fixed',
  model_scope_kind: 'all',
  state: 'closed',
  boundary_accuracy: 'exact',
  actual_start_ms: 1_766_000_000_000 + cycleId * 1000,
  actual_end_ms: 1_766_018_000_000 + cycleId * 1000,
  effective_end_ms: 1_766_018_000_000 + cycleId * 1000,
  snapshot_count: 4,
  observed_drop_pp: 10,
  scope_match_status: 'complete',
  usage: {
    requests: 20,
    success_calls: 20,
    failure_calls: 0,
    total_tokens: 100_000,
    priced_calls: 20,
    cost_usd: 1.0,
    cost_coverage: 'complete',
  },
  ...overrides,
});

const makeDetail = (
  cycleId: number,
  tokensPerPP: number
): MonitoringQuotaHistoryCycleDetail => ({
  cycle_id: cycleId,
  logical_window_id: 10,
  activation_id: 1,
  snapshot_count: 2,
  snapshots_truncated: false,
  events_truncated: false,
  gap_threshold_ms: 7_200_000,
  curve_downsampled: false,
  curve_points: [
    { snapshot_id: 1, observed_at_ms: 1_766_000_001_000, remaining_percent: 100, source: 'response_header' },
    { snapshot_id: 2, observed_at_ms: 1_766_000_060_000, remaining_percent: 99, source: 'response_header' },
  ],
  segments: [
    {
      index: 1,
      kind: 'single_point',
      from_ms: 1_766_000_001_000,
      to_ms: 1_766_000_060_000,
      source: 'response_header',
      start_remaining_percent: 100,
      end_remaining_percent: 99,
      drop_pp: 1,
      snapshot_samples: 2,
      boundary_uncertain: false,
      requests: 5,
      success_calls: 5,
      failure_calls: 0,
      total_tokens: tokensPerPP,
      priced_calls: 5,
      cost_usd: 0.5,
      cost_coverage: 'complete',
    },
  ],
  pre_baseline: {
    requests: 0,
    success_calls: 0,
    failure_calls: 0,
    total_tokens: 0,
    priced_calls: 0,
    cost_coverage: 'empty',
  },
  pending_tail: {
    requests: 0,
    success_calls: 0,
    failure_calls: 0,
    total_tokens: 0,
    priced_calls: 0,
    cost_coverage: 'empty',
  },
  cycle_observed: {
    requests: 5,
    success_calls: 5,
    failure_calls: 0,
    total_tokens: tokensPerPP,
    priced_calls: 5,
    cost_usd: 0.5,
    cost_coverage: 'complete',
  },
  yield: {
    eligible: true,
    valid_drop_pp: 1,
    valid_segment_count: 1,
    single_point_segments: 1,
    interval_mean_segments: 0,
    sub_point_segments: 0,
    break_segment_count: 0,
    boundary_uncertain_count: 0,
    valid_requests: 5,
    valid_tokens: tokensPerPP,
    valid_priced_calls: 5,
    valid_cost_usd: 0.5,
    cost_coverage: 'complete',
    tokens_per_pp: tokensPerPP,
    requests_per_pp: 5,
    cost_per_pp: 0.5,
  },
});

const baseResponse = (
  overrides: Partial<MonitoringQuotaHistoryResponse> = {}
): MonitoringQuotaHistoryResponse => ({
  generated_at_ms: 1_766_100_000_000,
  account_key: 'codex-key',
  provider: 'codex',
  from_ms: 1_765_000_000_000,
  to_ms: 1_766_100_000_000,
  scope_disclaimer: 'instance_observed_only',
  selected_window_id: 10,
  windows: [
    {
      logical_window_id: 10,
      provider: 'codex',
      provider_window_id: 'five-hour',
      window_label: '5h Window',
      window_kind: 'five_hour',
      window_mode: 'fixed',
      model_scope_kind: 'all',
      availability: 'active',
      generation: 1,
      first_seen_at_ms: 1_765_000_000_000,
      last_seen_at_ms: 1_766_100_000_000,
      activations: [
        { id: 1, generation: 1, status: 'active', activated_at_ms: 1_765_000_000_000, cycle_count: 2 },
      ],
    },
  ],
  cycles: [makeCycle(200), makeCycle(100)],
  detail: makeDetail(200, 222_000),
  has_more: false,
  pricing_unavailable: false,
  ...overrides,
});

const target: QuotaHistoryTargetContext = {
  title: 'codex-alpha.json',
  provider: 'codex',
  account: {
    auth_file_snapshot: 'codex-alpha.json',
    auth_provider_snapshot: 'codex',
  },
};

describe('QuotaHistoryDrawer', () => {
  beforeEach(() => {
    mockNavigate.mockReset();
    mockGetQuotaHistory.mockReset();
  });

  it('uses apiBaseOverride when provided (P1 #10) and aborts stale detail requests on cycle switch (P1 #9)', async () => {
    let resolveSlowDetail!: (value: MonitoringQuotaHistoryResponse) => void;
    const slowDetailPromise = new Promise<MonitoringQuotaHistoryResponse>((resolve) => {
      resolveSlowDetail = resolve;
    });
    const signals: AbortSignal[] = [];

    mockGetQuotaHistory.mockImplementationOnce(
      (_base: string, _key: string, _payload: unknown, signal: AbortSignal) => {
        signals.push(signal);
        return Promise.resolve(baseResponse());
      }
    );
    mockGetQuotaHistory.mockImplementationOnce(
      (_base: string, _key: string, _payload: unknown, signal: AbortSignal) => {
        signals.push(signal);
        return slowDetailPromise;
      }
    );
    mockGetQuotaHistory.mockImplementationOnce(
      (_base: string, _key: string, _payload: unknown, signal: AbortSignal) => {
        signals.push(signal);
        return Promise.resolve(baseResponse({ detail: makeDetail(200, 222_000) }));
      }
    );

    let renderer!: ReactTestRenderer;
    await act(async () => {
      renderer = create(
        <QuotaHistoryDrawer
          target={target}
          apiBaseOverride="http://manager-server.local"
          onClose={() => {}}
        />
      );
    });

    // P1 #10: verified apiBaseOverride was sent instead of store apiBase
    expect(mockGetQuotaHistory).toHaveBeenCalledTimes(1);
    expect(mockGetQuotaHistory.mock.calls[0][0]).toBe('http://manager-server.local');

    // Click cycle 100 (slow in-flight detail), then immediately click back to cycle 200
    const cycle100Btn = renderer.root.findByProps({ 'data-testid': 'quota-cycle-row-100' });
    const cycle200Btn = renderer.root.findByProps({ 'data-testid': 'quota-cycle-row-200' });
    await act(async () => {
      cycle100Btn.props.onClick();
    });
    expect(signals[1]?.aborted).toBe(false);

    await act(async () => {
      cycle200Btn.props.onClick();
    });
    // Clicking cycle 200 must abort the in-flight cycle 100 request
    expect(signals[1]?.aborted).toBe(true);

    // Even if the stale promise resolves later with cycle 100's detail (999K), cycle 200 (222K) stays intact
    await act(async () => {
      resolveSlowDetail(baseResponse({ detail: makeDetail(100, 999_000) }));
    });
    const yieldGridText = getText(renderer.root.findByProps({ 'data-testid': 'quota-history-yield-grid' }));
    expect(yieldGridText).toContain('222');
    expect(yieldGridText).not.toContain('999');
  });

  it('clears stale detail and shows dedicated detail error when detail fetch fails (P1 #9)', async () => {
    mockGetQuotaHistory
      .mockResolvedValueOnce(baseResponse())
      .mockRejectedValueOnce(new Error('detail network failure'));

    let renderer!: ReactTestRenderer;
    await act(async () => {
      renderer = create(<QuotaHistoryDrawer target={target} onClose={() => {}} />);
    });
    const cycle100Btn = renderer.root.findByProps({ 'data-testid': 'quota-cycle-row-100' });
    await act(async () => {
      await cycle100Btn.props.onClick();
    });
    const errorNode = renderer.root.findByProps({ 'data-testid': 'quota-history-detail-error' });
    expect(getText(errorNode)).toContain('detail network failure');
    expect(renderer.root.findAllByProps({ 'data-testid': 'quota-history-yield-grid' })).toHaveLength(0);
  });

  it('surfaces partial/unmatched scope status (P1 #6) and explicit window no-match (P2 #3)', async () => {
    mockGetQuotaHistory.mockResolvedValueOnce(
      baseResponse({
        cycles: [makeCycle(200, { scope_match_status: 'partial', unmatched_requests: 7 })],
      })
    );

    let renderer!: ReactTestRenderer;
    await act(async () => {
      renderer = create(<QuotaHistoryDrawer target={target} onClose={() => {}} />);
    });
    const scopeNotice = renderer.root.findByProps({ 'data-testid': 'quota-history-scope-status' });
    expect(getText(scopeNotice)).toContain('quota_history.scope_status_partial');

    // Explicit no-match: windows present, selected_window_id omitted/0, cycles empty
    mockGetQuotaHistory.mockResolvedValueOnce(
      baseResponse({
        selected_window_id: undefined,
        cycles: [],
        detail: undefined,
      })
    );
    await act(async () => {
      renderer.update(
        <QuotaHistoryDrawer
          target={{ ...target, initialProviderWindowId: 'five-hour', initialModelScopeKey: 'missing' }}
          onClose={() => {}}
        />
      );
    });
    // B7: switching targets in place at default 30d must NOT carry over prior logical_window_id=10
    expect(mockGetQuotaHistory).toHaveBeenCalledTimes(2);
    expect(mockGetQuotaHistory.mock.calls[1][2]).toMatchObject({
      logical_window_id: undefined,
      activation_id: undefined,
      provider_window_id: 'five-hour',
      model_scope_key: 'missing',
    });
    const emptyNode = renderer.root.findByProps({ 'data-testid': 'quota-history-empty' });
    expect(getText(emptyNode)).toContain('quota_history.window_no_match_title');
  });

  it('aborts and reloads on apiBaseOverride switch (B7) and hides truncated chart/segments on degradation (P2-1)', async () => {
    const firstSignals: AbortSignal[] = [];
    let resolveFirst!: (val: MonitoringQuotaHistoryResponse) => void;
    const firstPromise = new Promise<MonitoringQuotaHistoryResponse>((resolve) => {
      resolveFirst = resolve;
    });

    mockGetQuotaHistory.mockImplementationOnce(
      (_base: string, _key: string, _payload: unknown, signal: AbortSignal) => {
        firstSignals.push(signal);
        return firstPromise;
      }
    );
    mockGetQuotaHistory.mockImplementationOnce(
      (_base: string, _key: string, _payload: unknown, signal: AbortSignal) => {
        firstSignals.push(signal);
        return Promise.resolve(
          baseResponse({
            detail: {
              ...makeDetail(200, 123_000),
              degraded_reason: 'budget_truncated',
              yield: {
                ...makeDetail(200, 123_000).yield,
                eligible: false,
                ineligible_reason: 'budget_truncated',
                tokens_per_pp: null,
              },
            },
          })
        );
      }
    );

    let renderer!: ReactTestRenderer;
    await act(async () => {
      renderer = create(
        <QuotaHistoryDrawer
          target={target}
          apiBaseOverride="http://old-manager.local"
          onClose={() => {}}
        />
      );
    });
    expect(firstSignals[0]?.aborted).toBe(false);

    // Switch apiBaseOverride in place -> aborts old request and dispatches against new Manager base
    await act(async () => {
      renderer.update(
        <QuotaHistoryDrawer
          target={target}
          apiBaseOverride="http://new-manager.local"
          onClose={() => {}}
        />
      );
    });
    expect(firstSignals[0]?.aborted).toBe(true);
    expect(mockGetQuotaHistory).toHaveBeenCalledTimes(2);
    expect(mockGetQuotaHistory.mock.calls[1][0]).toBe('http://new-manager.local');

    // Even if old promise resolves late, new degraded state stays intact
    await act(async () => {
      resolveFirst(baseResponse());
    });
    // P2-1: Degraded detail displays notice and hides truncated yield KPIs & segment table
    expect(renderer.root.findAllByProps({ 'data-testid': 'quota-history-degraded-notice' })).toHaveLength(1);
    expect(renderer.root.findAllByProps({ 'data-testid': 'quota-history-yield-grid' })).toHaveLength(0);
    expect(renderer.root.findAllByProps({ 'data-testid': 'quota-history-segments-table' })).toHaveLength(0);
  });

  it('does not dispatch while endpoint is unresolved (B7) and refetches when source/label/provider identity changes', async () => {
    mockGetQuotaHistory.mockResolvedValue(baseResponse());

    let renderer!: ReactTestRenderer;
    await act(async () => {
      renderer = create(
        <QuotaHistoryDrawer
          target={target}
          apiBaseOverride=""
          connectionReady={false}
          onClose={() => {}}
        />
      );
    });
    expect(mockGetQuotaHistory).not.toHaveBeenCalled();

    // Even if connectionReady is true, an empty apiBaseOverride must never dispatch a relative POST.
    await act(async () => {
      renderer.update(
        <QuotaHistoryDrawer
          target={target}
          apiBaseOverride="   "
          connectionReady={true}
          onClose={() => {}}
        />
      );
    });
    expect(mockGetQuotaHistory).not.toHaveBeenCalled();

    // Once resolved with a valid Manager base, initial fetch fires cleanly.
    await act(async () => {
      renderer.update(
        <QuotaHistoryDrawer
          target={target}
          apiBaseOverride="http://resolved-manager.local"
          connectionReady={true}
          onClose={() => {}}
        />
      );
    });
    expect(mockGetQuotaHistory).toHaveBeenCalledTimes(1);

    // Changing identity-affecting fields (source / auth_label_snapshot / auth_provider_snapshot) triggers a clean refetch.
    await act(async () => {
      renderer.update(
        <QuotaHistoryDrawer
          target={{
            ...target,
            account: {
              ...target.account,
              source: 'codex-legacy-source-b.json',
              auth_label_snapshot: 'Label B',
              auth_provider_snapshot: 'codex',
            },
          }}
          apiBaseOverride="http://resolved-manager.local"
          connectionReady={true}
          onClose={() => {}}
        />
      );
    });
    expect(mockGetQuotaHistory).toHaveBeenCalledTimes(2);
  });

  it('preserves and displays the cycles_truncated notice through the final continuation page (B6)', async () => {
    mockGetQuotaHistory
      .mockResolvedValueOnce(
        baseResponse({
          has_more: true,
          cycles_truncated: true,
          next_cursor: 'cur-trunc-2',
        })
      )
      .mockResolvedValueOnce(
        baseResponse({
          cycles: [makeCycle(199)],
          detail: null,
          has_more: false,
          cycles_truncated: true,
          next_cursor: '',
        })
      );

    let renderer!: ReactTestRenderer;
    await act(async () => {
      renderer = create(<QuotaHistoryDrawer target={target} onClose={() => {}} />);
    });
    // While has_more is true, Load More button is shown rather than the end-of-cap notice.
    const loadMoreButtons = renderer.root.findAll(
      (node) => node.type === 'button' && node.props['data-testid'] === 'quota-history-load-more'
    );
    expect(loadMoreButtons).toHaveLength(1);
    expect(renderer.root.findAllByProps({ 'data-testid': 'quota-history-truncated-notice' })).toHaveLength(0);

    // Load the final capped page -> Load More disappears and truncation notice is displayed.
    await act(async () => {
      loadMoreButtons[0].props.onClick();
    });
    expect(
      renderer.root.findAll(
        (node) => node.type === 'button' && node.props['data-testid'] === 'quota-history-load-more'
      )
    ).toHaveLength(0);
    const notice = renderer.root.findByProps({ 'data-testid': 'quota-history-truncated-notice' });
    expect(getText(notice)).toContain('quota_history.cycles_truncated_notice');
  });

  it('keeps segment breakdown collapsed by default and reveals table with single boundary summary on expand', async () => {
    const detailWithUncertain = makeDetail(200, 222_000);
    detailWithUncertain.yield.boundary_uncertain_count = 1;
    detailWithUncertain.segments[0].boundary_uncertain = true;
    mockGetQuotaHistory.mockResolvedValueOnce(baseResponse({ detail: detailWithUncertain }));

    let renderer!: ReactTestRenderer;
    await act(async () => {
      renderer = create(<QuotaHistoryDrawer target={target} onClose={() => {}} />);
    });

    // Collapsed by default (Calm by Default / Progressive Disclosure)
    const toggleBtn = renderer.root.findByProps({ 'data-testid': 'quota-history-segments-toggle' });
    expect(toggleBtn.props['aria-expanded']).toBe(false);
    expect(renderer.root.findAllByProps({ 'data-testid': 'quota-history-segments-table' })).toHaveLength(0);

    // Expands on click and shows single summary bar + segment table
    await act(async () => {
      toggleBtn.props.onClick();
    });
    expect(renderer.root.findByProps({ 'data-testid': 'quota-history-segments-toggle' }).props['aria-expanded']).toBe(true);
    expect(renderer.root.findAllByProps({ 'data-testid': 'quota-history-segments-table' })).toHaveLength(1);
    expect(renderer.root.findAllByProps({ 'data-testid': 'quota-history-boundary-summary' })).toHaveLength(1);
  });

  it('handles 54-segment high density with batched disclosure, break filtering, and cycle/yield reconciliation', async () => {
    const baseTs = Date.UTC(2026, 11, 20, 8, 0, 0);
    const segments = Array.from({ length: 54 }, (_, idx) => ({
      index: idx,
      kind: idx === 46 ? ('break' as const) : ('single_point' as const),
      break_reason: idx === 46 ? 'gap_exceeded' : undefined,
      from_ms: baseTs + idx * 30_000,
      to_ms: baseTs + (idx + 1) * 30_000,
      start_remaining_percent: 100 - idx,
      end_remaining_percent: 99 - idx,
      drop_pp: idx === 46 ? null : 1,
      snapshot_samples: 5,
      requests: idx === 46 ? 0 : 6,
      success_calls: idx === 46 ? 0 : 6,
      failure_calls: 0,
      total_tokens: idx === 46 ? 0 : 700_000,
      cost_usd: idx === 46 ? null : 1.1,
      priced_calls: idx === 46 ? 0 : 6,
      cost_coverage: idx === 46 ? ('empty' as const) : ('complete' as const),
      boundary_uncertain: true,
    }));
    const denseDetail = {
      ...makeDetail(200, 38_500_000),
      segments,
      pre_baseline: {
        requests: 1,
        success_calls: 1,
        failure_calls: 0,
        total_tokens: 33_600,
        cost_usd: 0.27,
        priced_calls: 1,
        cost_coverage: 'complete' as const,
      },
      pending_tail: {
        requests: 3,
        success_calls: 3,
        failure_calls: 0,
        total_tokens: 586_200,
        cost_usd: 0.64,
        priced_calls: 3,
        cost_coverage: 'complete' as const,
      },
      yield: {
        ...makeDetail(200, 38_500_000).yield,
        valid_requests: 332,
        valid_tokens: 38_500_000,
        valid_segment_count: 53,
        break_segment_count: 1,
        boundary_uncertain_count: 54,
      },
    };
    const denseResp = baseResponse({
      cycles: [
        {
          ...baseResponse().cycles[0],
          usage: {
            requests: 336,
            success_calls: 335,
            failure_calls: 1,
            total_tokens: 39_119_800,
            cost_usd: 60.94,
            priced_calls: 336,
            cost_coverage: 'complete' as const,
          },
        },
      ],
      detail: denseDetail,
    });
    mockGetQuotaHistory.mockResolvedValueOnce(denseResp);

    let renderer!: ReactTestRenderer;
    await act(async () => {
      renderer = create(<QuotaHistoryDrawer target={target} onClose={() => {}} />);
    });

    // Primary view reconciles 336 total vs 332 counted requests directly
    const reconcile = renderer.root.findByProps({ 'data-testid': 'quota-history-yield-reconcile' });
    expect(getText(reconcile)).toContain('quota_history.yield_reconcile_summary');

    // Collapsed by default
    const toggle = renderer.root.findByProps({ 'data-testid': 'quota-history-segments-toggle' });
    expect(toggle.props['aria-expanded']).toBe(false);
    await act(async () => {
      toggle.props.onClick();
    });

    // Initial batch shows 12 of 54 rows, plus show-more (batch) and show-all controls
    expect(
      renderer.root.findAll(
        (n) => typeof n.props['data-testid'] === 'string' && n.props['data-testid'].startsWith('quota-segment-row-')
      )
    ).toHaveLength(12);
    const showMoreBtn = renderer.root.findByProps({
      'data-testid': 'quota-history-segments-show-more',
    });
    await act(async () => {
      showMoreBtn.props.onClick();
    });
    expect(
      renderer.root.findAll(
        (n) => typeof n.props['data-testid'] === 'string' && n.props['data-testid'].startsWith('quota-segment-row-')
      )
    ).toHaveLength(24);

    // Break filter isolates segment #46 in one click without expanding all 54 rows
    const breakFilterBtn = renderer.root.findByProps({
      'data-testid': 'quota-history-segments-filter-breaks',
    });
    await act(async () => {
      breakFilterBtn.props.onClick();
    });
    const breakRows = renderer.root.findAll(
      (n) => typeof n.props['data-testid'] === 'string' && n.props['data-testid'].startsWith('quota-segment-row-')
    );
    expect(breakRows).toHaveLength(1);
    expect(breakRows[0].props['data-testid']).toBe('quota-segment-row-46');
  });

  it('displays em-dash instead of zero for unmatched scope and clears stale data on window switch error', async () => {
    const unmatchedResp = baseResponse({
      cycles: [
        {
          ...baseResponse().cycles[0],
          scope_match_status: 'unmatched',
          usage: {
            requests: 0,
            success_calls: 0,
            failure_calls: 0,
            total_tokens: 0,
            cost_usd: 0,
            priced_calls: 0,
            cost_coverage: 'empty' as const,
          },
        },
      ],
      detail: {
        ...makeDetail(200, 0),
        yield: {
          ...makeDetail(200, 0).yield,
          eligible: false,
          ineligible_reason: 'scope_unattributable',
          tokens_per_pp: null,
          requests_per_pp: null,
          cost_per_pp: null,
          valid_requests: 0,
          valid_tokens: 0,
        },
      },
    });
    mockGetQuotaHistory.mockResolvedValueOnce(unmatchedResp);

    let renderer!: ReactTestRenderer;
    await act(async () => {
      renderer = create(<QuotaHistoryPanel target={target} />);
    });

    const cycleRow = renderer.root.findByProps({ 'data-testid': 'quota-cycle-row-200' });
    expect(getText(cycleRow)).toContain('quota_history.usage_unmatched_short');
    expect(getText(cycleRow)).not.toContain('0 Token');

    // Switch window with failing backend response -> no stale cycle rows and no simultaneous empty box
    mockGetQuotaHistory.mockRejectedValueOnce(new Error('network timeout'));
    const windowSelect = renderer.root.findByProps({
      ariaLabel: 'quota_history.window_selector_label',
    });
    await act(async () => {
      windowSelect.props.onChange('10');
    });
    expect(renderer.root.findAllByProps({ 'data-testid': 'quota-history-error' }).length).toBeGreaterThanOrEqual(1);
    expect(
      renderer.root.findAll(
        (node) => node.type === 'button' && node.props['data-testid'] === 'quota-history-retry-btn'
      )
    ).toHaveLength(1);
    expect(renderer.root.findAllByProps({ 'data-testid': 'quota-cycle-row-200' })).toHaveLength(0);
    expect(renderer.root.findAllByProps({ 'data-testid': 'quota-history-empty' })).toHaveLength(0);
  });

  it('refreshes in place when host refreshRevision increments while preserving selected cycle and disclosure', async () => {
    const resp1 = baseResponse();
    const resp2 = baseResponse({ detail: makeDetail(200, 333_000) });
    mockGetQuotaHistory.mockResolvedValueOnce(resp1).mockResolvedValueOnce(resp2);

    let renderer!: ReactTestRenderer;
    await act(async () => {
      renderer = create(<QuotaHistoryPanel target={target} refreshRevision={0} />);
    });

    const toggle = renderer.root.findByProps({ 'data-testid': 'quota-history-segments-toggle' });
    await act(async () => {
      toggle.props.onClick();
    });
    expect(toggle.props['aria-expanded']).toBe(true);

    await act(async () => {
      renderer.update(<QuotaHistoryPanel target={target} refreshRevision={1} />);
    });
    expect(mockGetQuotaHistory).toHaveBeenCalledTimes(2);
    expect(mockGetQuotaHistory.mock.calls[1][2].detail_cycle_id).toBe(200);
    expect(
      renderer.root.findByProps({ 'data-testid': 'quota-history-segments-toggle' }).props[
        'aria-expanded'
      ]
    ).toBe(true);
  });
});
