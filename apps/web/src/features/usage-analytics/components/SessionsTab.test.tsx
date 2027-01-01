import { act } from 'react';
import { create, type ReactTestInstance, type ReactTestRenderer } from 'react-test-renderer';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { AnalyticsSessionRow, AnalyticsSessionsResponse } from '@/services/api/usageService';
import type { SessionsState } from '../hooks/useSessions';
import { SessionsTab } from './SessionsTab';

vi.mock('react-dom', async () => {
  const actual = await vi.importActual<typeof import('react-dom')>('react-dom');
  return {
    ...actual,
    createPortal: (node: React.ReactNode) => node,
  };
});

vi.mock('react-i18next', () => ({
  initReactI18next: { type: '3rdParty', init: () => {} },
  useTranslation: () => ({
    t: (key: string, opts?: Record<string, unknown>) =>
      opts ? `${key}:${JSON.stringify(opts)}` : key,
    i18n: { language: 'zh-CN' },
  }),
}));

vi.mock('@/stores', () => ({
  useThemeStore: (selector: (state: { resolvedTheme: 'light' | 'dark' }) => unknown) =>
    selector({ resolvedTheme: 'light' }),
}));

vi.mock('./SessionDetailDrawer', () => ({
  SessionDetailDrawer: () => null,
}));

const getText = (node: ReactTestInstance): string =>
  node.children
    .map(child => {
      if (typeof child === 'string' || typeof child === 'number') return String(child);
      return getText(child);
    })
    .join('');

const makeRow = (overrides: Partial<AnalyticsSessionRow> = {}): AnalyticsSessionRow => ({
  ref: 'sess-1',
  reconcile_key: 'rk-1',
  label: 'Session 1',
  first_ms: 1797206400000,
  last_ms: 1797210000000,
  child_count: 3,
  client_categories: ['omp'],
  models: ['gpt-5.2'],
  own: {
    requests: 20,
    failed_requests: 0,
    total_tokens: 10000,
    cost_usd: 2.3541,
    priced_requests: 20,
    cache_hit_rate: 0.85,
  },
  inclusive: {
    requests: 128,
    failed_requests: 1,
    total_tokens: 50000,
    cost_usd: 19.2304,
    priced_requests: 128,
    cache_hit_rate: 0.91,
  },
  anomalies: [],
  ...overrides,
});

const makeState = (rows: AnalyticsSessionRow[], select = vi.fn()): SessionsState => {
  const page: AnalyticsSessionsResponse = {
    generated_at_ms: 1797210000000,
    window: { from_ms: 1797206400000, to_ms: 1797811200000 },
    coverage: {
      retained_requests: 500,
      attributed_requests: 500,
      is_truncated_by_retention: false,
      is_incomplete: false,
    },
    summary: {
      active_roots: rows.length,
      unattributed_requests: 0,
      root_metrics: rows[0]?.own ?? {
        requests: 0,
        failed_requests: 0,
        total_tokens: 0,
        cost_usd: null,
        priced_requests: 0,
        cache_hit_rate: null,
      },
      child_metrics: {
        requests: 108,
        failed_requests: 1,
        total_tokens: 40000,
        cost_usd: 16.8763,
        priced_requests: 108,
        cache_hit_rate: 0.92,
      },
      anomalies: {},
    },
    total: rows.length,
    page: 1,
    rows,
    next_cursor: null,
    previous_cursor: null,
    selected_session: null,
  };

  return {
    snapshot: { scope: { key: 'test' }, sort: 'cost', pageSize: 25, pages: { 0: page }, page: 0 },
    loading: false,
    failure: null,
    sort: 'cost',
    setSort: vi.fn(),
    pageSize: 25,
    setPageSize: vi.fn(),
    movePage: vi.fn(),
    moveDetailPage: vi.fn(),
    retry: vi.fn(),
    row: null,
    select,
    section: 'tree',
    setSection: vi.fn(),
    detailScopeMode: 'window',
    setDetailScopeMode: vi.fn(),
    detail: null,
    detailLoading: false,
    detailFailure: null,
    retryDetail: vi.fn(),
  };
};

describe('SessionsTab semantic indicators and cost popover', () => {
  beforeEach(() => {
    vi.stubGlobal('document', {
      body: {},
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
      dispatchEvent: vi.fn(),
    });
  });
  afterEach(() => {
    vi.unstubAllGlobals();
  });
  it('renders semantic success-rate tones, explicit failure copy, and no multiplication sign', () => {
    const rows = [
      makeRow({ ref: 'high', reconcile_key: 'rk-high' }), // 127/128 = 99.2% + 1 failed -> high
      makeRow({
        ref: 'perfect',
        reconcile_key: 'rk-perfect',
        inclusive: { requests: 100, failed_requests: 0, total_tokens: 1000, cost_usd: 5, priced_requests: 100, cache_hit_rate: 0.6 },
      }),
      makeRow({
        ref: 'warn',
        reconcile_key: 'rk-warn',
        inclusive: { requests: 100, failed_requests: 10, total_tokens: 1000, cost_usd: 5, priced_requests: 100, cache_hit_rate: 0.6 },
      }),
      makeRow({
        ref: 'danger',
        reconcile_key: 'rk-danger',
        inclusive: { requests: 100, failed_requests: 30, total_tokens: 1000, cost_usd: 5, priced_requests: 100, cache_hit_rate: 0.6 },
      }),
      makeRow({
        ref: 'empty',
        reconcile_key: 'rk-empty',
        inclusive: { requests: 0, failed_requests: 0, total_tokens: 0, cost_usd: null, priced_requests: 0, cache_hit_rate: null },
      }),
    ];

    let renderer: ReactTestRenderer;
    act(() => {
      renderer = create(<SessionsTab state={makeState(rows)} />);
    });

    const allRows = renderer!.root.findAll(n => n.type === 'div' && n.props.role === 'row');
    const headerCols = allRows[0].findAll(n => n.props.role === 'columnheader');
    expect(headerCols).toHaveLength(8);
    expect(getText(headerCols[3])).toContain('sessions_requests');
    expect(getText(headerCols[4])).toContain('sessions_success_rate');

    const dataRows = allRows.slice(1);
    expect(dataRows).toHaveLength(5);

    const cellsOf = (rowNode: ReactTestInstance) => rowNode.findAll(n => n.props.role === 'cell');
    const rateValueOf = (rowNode: ReactTestInstance) =>
      cellsOf(rowNode)[4].find(n => n.type === 'strong' && String(n.props.className ?? '').includes('statRateValue'));

    expect(cellsOf(dataRows[0])).toHaveLength(8);
    expect(getText(cellsOf(dataRows[0])[3])).toContain('128');
    expect(getText(cellsOf(dataRows[0])[3])).toContain('50.0K tok');
    expect(getText(cellsOf(dataRows[0])[3])).not.toContain('99.2%');
    expect(getText(cellsOf(dataRows[0])[4])).not.toContain('×');
    expect(getText(cellsOf(dataRows[0])[4])).toContain('sessions_failed_count');
    expect(String(rateValueOf(dataRows[0]).props.className)).toContain('statRateValue_high');
    expect(getText(rateValueOf(dataRows[0]))).toBe('99.2%');

    expect(getText(cellsOf(dataRows[1])[4])).not.toContain('sessions_failed_count');
    expect(String(rateValueOf(dataRows[1]).props.className)).toContain('statRateValue_high');

    expect(String(rateValueOf(dataRows[2]).props.className)).toContain('statRateValue_warning');
    expect(String(rateValueOf(dataRows[3]).props.className)).toContain('statRateValue_danger');

    expect(getText(rateValueOf(dataRows[4]))).toBe('—');
    expect(String(rateValueOf(dataRows[4]).props.className)).not.toContain('statRateValue_high');
    expect(String(rateValueOf(dataRows[4]).props.className)).not.toContain('statRateValue_warning');
    expect(String(rateValueOf(dataRows[4]).props.className)).not.toContain('statRateValue_danger');
  });

  it('shows inline root/child cost split, pure share bar, instant popover without opening drawer, and guards partial pricing', () => {
    const select = vi.fn();
    const rows = [
      makeRow({ ref: 'split', reconcile_key: 'rk-split' }),
      makeRow({
        ref: 'partial',
        reconcile_key: 'rk-partial',
        inclusive: { requests: 100, failed_requests: 0, total_tokens: 1000, cost_usd: 4.5, priced_requests: 60, cache_hit_rate: 0.7 },
      }),
      makeRow({
        ref: 'standalone',
        reconcile_key: 'rk-standalone',
        child_count: 0,
        own: { requests: 20, failed_requests: 0, total_tokens: 1000, cost_usd: 6.1234, priced_requests: 20, cache_hit_rate: 0.7 },
        inclusive: { requests: 20, failed_requests: 0, total_tokens: 1000, cost_usd: 6.1234, priced_requests: 20, cache_hit_rate: 0.7 },
      }),
    ];

    let renderer: ReactTestRenderer;
    act(() => {
      renderer = create(<SessionsTab state={makeState(rows, select)} />);
    });

    const dataRows = renderer!.root.findAll(n => n.type === 'div' && n.props.role === 'row').slice(1);

    // Row 0: split cost shows inline root/child amounts and pure 100% share bar
    const splitTrigger = dataRows[0].find(n => n.props['data-testid'] === 'session-cost-trigger');
    expect(splitTrigger.props['data-split']).toBe('true');
    const splitText = getText(splitTrigger);
    expect(splitText).toContain('$19.23');
    expect(splitText).toContain('sessions_root_short $2.35');
    expect(splitText).toContain('sessions_child_short $16.88');

    const ownBar = splitTrigger.find(n => String(n.props.className ?? '').includes('rowBarOwn'));
    const childBar = splitTrigger.find(n => String(n.props.className ?? '').includes('rowBarChild'));
    expect(parseFloat(ownBar.props.style.width) + parseFloat(childBar.props.style.width)).toBeCloseTo(100, 0);

    // Clicking cost trigger pins instant popover and does NOT select row
    const stopPropagation = vi.fn();
    act(() => {
      splitTrigger.props.onClick({ stopPropagation });
    });
    expect(stopPropagation).toHaveBeenCalledTimes(1);
    expect(select).not.toHaveBeenCalled();

    const popover = renderer!.root.find(n => n.props['data-testid'] === 'session-cost-popover');
    const popText = getText(popover);
    expect(popText).toContain('$19.2304');
    expect(popText).toContain('$2.3541');
    expect(popText).toContain('$16.8763');
    expect(popText).toContain('12.2%');
    expect(popText).toContain('87.8%');

    // Second click on pinned trigger closes popover cleanly (even while focused/hovered)
    act(() => {
      splitTrigger.props.onFocus();
      splitTrigger.props.onMouseEnter();
      splitTrigger.props.onClick({ stopPropagation: vi.fn() });
    });
    expect(renderer!.root.findAll(n => n.props['data-testid'] === 'session-cost-popover')).toHaveLength(0);
    expect(splitTrigger.props['aria-expanded']).toBe(false);

    // Re-open and close via Escape
    act(() => {
      splitTrigger.props.onClick({ stopPropagation: vi.fn() });
    });
    expect(renderer!.root.findAll(n => n.props['data-testid'] === 'session-cost-popover')).toHaveLength(1);
    act(() => {
      splitTrigger.props.onKeyDown({ key: 'Escape', stopPropagation: vi.fn() });
    });
    expect(renderer!.root.findAll(n => n.props['data-testid'] === 'session-cost-popover')).toHaveLength(0);
    // Hover trigger -> move to popover -> click popover body (must not select row) -> leave popover closes cleanly
    act(() => {
      splitTrigger.props.onMouseEnter();
    });
    const hoveredPop = renderer!.root.find(n => n.props['data-testid'] === 'session-cost-popover');
    const popClickStop = vi.fn();
    act(() => {
      splitTrigger.props.onMouseLeave();
      hoveredPop.props.onMouseEnter();
      hoveredPop.props.onClick({ stopPropagation: popClickStop });
    });
    expect(popClickStop).toHaveBeenCalledTimes(1);
    expect(select).not.toHaveBeenCalled();
    expect(renderer!.root.findAll(n => n.props['data-testid'] === 'session-cost-popover')).toHaveLength(1);
    act(() => {
      hoveredPop.props.onMouseLeave();
    });
    expect(renderer!.root.findAll(n => n.props['data-testid'] === 'session-cost-popover')).toHaveLength(0);
    // Row 1: partial pricing must NOT render split bar or cost trigger
    expect(dataRows[1].findAll(n => n.props['data-testid'] === 'session-cost-trigger')).toHaveLength(0);
    expect(getText(dataRows[1])).toContain('sessions_partial_price');

    // Row 2: standalone renders trigger (for exact amount) without split bar
    const standaloneTrigger = dataRows[2].find(n => n.props['data-testid'] === 'session-cost-trigger');
    expect(standaloneTrigger.props['data-split']).toBeUndefined();
    expect(standaloneTrigger.findAll(n => String(n.props.className ?? '').includes('rowBarTrack'))).toHaveLength(0);
  });

  it('handles child-only active roots (own.requests=0, own.cost_usd=null) and zero-cost trees with children without mislabeling standalone', () => {
    const rows = [
      makeRow({
        ref: 'child-only-window',
        reconcile_key: 'rk-child-only',
        child_count: 2,
        own: { requests: 0, failed_requests: 0, total_tokens: 0, cost_usd: null, priced_requests: 0, cache_hit_rate: null },
        inclusive: { requests: 12, failed_requests: 0, total_tokens: 8000, cost_usd: 3.4567, priced_requests: 12, cache_hit_rate: 0.8 },
      }),
      makeRow({
        ref: 'zero-cost-tree',
        reconcile_key: 'rk-zero-tree',
        child_count: 2,
        own: { requests: 2, failed_requests: 0, total_tokens: 500, cost_usd: 0, priced_requests: 2, cache_hit_rate: 0.5 },
        inclusive: { requests: 5, failed_requests: 0, total_tokens: 1200, cost_usd: 0, priced_requests: 5, cache_hit_rate: 0.5 },
      }),
    ];

    let renderer: ReactTestRenderer;
    act(() => {
      renderer = create(<SessionsTab state={makeState(rows)} />);
    });

    const dataRows = renderer!.root.findAll(n => n.type === 'div' && n.props.role === 'row').slice(1);

    // Child-only active root: own cost treated as $0.00, full 100% child share bar + split popover
    const childOnlyTrigger = dataRows[0].find(n => n.props['data-testid'] === 'session-cost-trigger');
    expect(childOnlyTrigger.props['data-split']).toBe('true');
    expect(getText(childOnlyTrigger)).toContain('sessions_root_short $0.00');
    expect(getText(childOnlyTrigger)).toContain('sessions_child_short $3.46');
    expect(childOnlyTrigger.findAll(n => String(n.props.className ?? '').includes('rowBarOwn'))).toHaveLength(0);
    const childBar = childOnlyTrigger.find(n => String(n.props.className ?? '').includes('rowBarChild'));
    expect(childBar.props.style.width).toBe('100.0%');

    act(() => {
      childOnlyTrigger.props.onClick({ stopPropagation: vi.fn() });
    });
    const pop0 = renderer!.root.find(n => n.props['data-testid'] === 'session-cost-popover');
    expect(getText(pop0)).toContain('$3.4567');
    expect(getText(pop0)).toContain('$0.0000');
    expect(getText(pop0)).toContain('0.0%');
    expect(getText(pop0)).toContain('100.0%');
    act(() => {
      childOnlyTrigger.props.onKeyDown({ key: 'Escape', stopPropagation: vi.fn() });
    });

    // Zero-cost tree with children: no share bar (denominator 0), popover shows Root & Child (NOT standalone) with '—' shares
    const zeroTrigger = dataRows[1].find(n => n.props['data-testid'] === 'session-cost-trigger');
    expect(zeroTrigger.props['data-split']).toBe('true');
    expect(zeroTrigger.findAll(n => String(n.props.className ?? '').includes('rowBarTrack'))).toHaveLength(0);
    act(() => {
      zeroTrigger.props.onClick({ stopPropagation: vi.fn() });
    });
    const pop1 = renderer!.root.find(n => n.props['data-testid'] === 'session-cost-popover');
    const pop1Text = getText(pop1);
    expect(pop1Text).toContain('sessions_root_short');
    expect(pop1Text).toContain('sessions_child_short');
    expect(pop1Text).not.toContain('sessions_standalone');
    expect(pop1Text).toContain('—');
  });

  it('labels rows with client name and stable short code derived from reconcile_key across re-sorts', () => {
    const rows = [
      makeRow({ ref: 'r1', reconcile_key: 'opaque-key-alpha', label: 'Session 1', client_categories: ['omp'] }),
      makeRow({ ref: 'r2', reconcile_key: 'opaque-key-alpha', label: 'Session 9', client_categories: ['omp'] }),
      makeRow({ ref: 'r3', reconcile_key: 'opaque-key-mixed', label: 'Session 3', client_categories: ['omp', 'codex-cli'] }),
      makeRow({ ref: 'r4', reconcile_key: 'opaque-key-unknown', label: 'Session 4', client_categories: ['unknown'] }),
    ];

    let renderer: ReactTestRenderer;
    act(() => {
      renderer = create(<SessionsTab state={makeState(rows)} />);
    });

    const buttons = renderer!.root.findAll(n => n.props['data-testid'] === 'sessions-open-detail');
    expect(buttons).toHaveLength(4);

    // Same reconcile_key keeps exact same display title & 6-hex code even when server ordinal label changes
    expect(getText(buttons[0])).toBe(getText(buttons[1]));
    expect(getText(buttons[0])).toMatch(/client_category\.omp.*#[0-9a-f]{6}$/);
    expect(getText(buttons[0])).not.toContain('Session 1');
    expect(getText(buttons[0])).not.toContain('Session 9');

    // Mixed clients show primary +N and unknown falls back to generic session label + short code
    expect(getText(buttons[2])).toMatch(/client_category\.omp.*\+1#[0-9a-f]{6}$/);
    expect(getText(buttons[3])).toMatch(/^usage_analytics\.sessions_session#[0-9a-f]{6}$/);
  });
});
