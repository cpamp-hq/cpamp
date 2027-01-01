import { act, useEffect } from 'react';
import { create, type ReactTestInstance, type ReactTestRenderer } from 'react-test-renderer';
import { afterEach, describe, expect, it, vi } from 'vitest';
import type {
  AnalyticsSessionCompositionRow,
  AnalyticsSessionDetailResponse,
  AnalyticsSessionRow,
} from '@/services/api/usageService';
import { USAGE_ANALYTICS_DEFAULT_FILTERS } from '../model/filters';
import type { UseUsageAnalyticsReturn } from '../hooks/useUsageAnalytics';
import { useSessions, type SessionsState } from '../hooks/useSessions';
import { SessionDetailDrawer } from './SessionDetailDrawer';

const sessionMocks = vi.hoisted(() => ({
  auth: { apiBase: 'cpa', managementKey: 'key-a' },
  list: vi.fn(),
  detail: vi.fn(),
}));

vi.mock('@/stores', () => ({
  useAuthStore: (selector: (value: typeof sessionMocks.auth) => unknown) => selector(sessionMocks.auth),
  useThemeStore: (selector: (value: { resolvedTheme: 'light' }) => unknown) => selector({ resolvedTheme: 'light' }),
}));
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
vi.mock('@/hooks/useRequestMonitoringAvailability', () => ({
  useRequestMonitoringAvailability: () => ({
    available: true,
    managerServiceAvailable: true,
    serviceBase: 'manager',
    reason: '',
  }),
}));

vi.mock('@/services/api/usageService', () => ({
  monitoringAnalyticsApi: {
    getAnalyticsSessions: sessionMocks.list,
    getAnalyticsSessionDetail: sessionMocks.detail,
  },
}));

vi.mock('react-i18next', () => ({
  initReactI18next: { type: '3rdParty', init: () => {} },
  useTranslation: () => ({
    t: (key: string, opts?: Record<string, unknown>) =>
      opts ? `${key}:${JSON.stringify(opts)}` : key,
    i18n: { language: 'zh-CN' },
  }),
}));

vi.mock('@/components/ui/Drawer', () => ({
  Drawer: ({ open, title, children }: { open: boolean; title: React.ReactNode; children: React.ReactNode }) =>
    open ? <div data-testid="mock-drawer"><header>{title}</header>{children}</div> : null,
}));

vi.mock('../charts/SessionTimelineChart', () => ({
  SessionTimelineChart: () => null,
}));

const getText = (node: ReactTestInstance): string =>
  node.children
    .map(child => {
      if (typeof child === 'string' || typeof child === 'number') return String(child);
      return getText(child);
    })
    .join('');

const makeSessionRow = (): AnalyticsSessionRow => ({
  ref: 'sess-1',
  reconcile_key: 'rk-1',
  label: 'Session 1',
  first_ms: 1797206400000,
  last_ms: 1797210000000,
  child_count: 1,
  client_categories: ['omp'],
  models: ['deepseek-v4.1-flash'],
  own: {
    requests: 100,
    failed_requests: 0,
    total_tokens: 100_000,
    cost_usd: 0.5,
    priced_requests: 100,
    cache_hit_rate: 0.9,
  },
  inclusive: {
    requests: 636,
    failed_requests: 27,
    total_tokens: 132_200_000,
    cost_usd: 0.85,
    priced_requests: 636,
    cache_hit_rate: 0.98,
  },
  anomalies: [],
});

const makeState = (composition: AnalyticsSessionCompositionRow[]): SessionsState => {
  const row = makeSessionRow();
  const detailPage: AnalyticsSessionDetailResponse = {
    session: row,
    section: 'composition',
    total: composition.length,
    nodes: [],
    timeline: [],
    composition,
    requests: [],
    next_cursor: null,
  };
  const scope = { key: 'test' } as const;
  return {
    sort: 'recent',
    setSort: vi.fn(),
    pageSize: 25,
    setPageSize: vi.fn(),
    snapshot: null,
    row,
    section: 'composition',
    setSection: vi.fn(),
    detailScopeMode: 'window',
    setDetailScopeMode: vi.fn(),
    detail: {
      scope: { scope, ref: row.ref, selection: row.reconcile_key, section: 'composition', scopeMode: 'window', revision: 0 },
      section: 'composition',
      pages: [detailPage],
      page: 0,
    },
    failure: null,
    detailFailure: null,
    loading: false,
    detailLoading: false,
    movePage: vi.fn(),
    moveDetailPage: vi.fn(),
    select: vi.fn(),
    retry: vi.fn(),
    retryDetail: vi.fn(),
  };
};

describe('SessionDetailDrawer concrete credential composition', () => {
  it('renders strictly backend-projected credential metadata, disambiguates colliding prefixes, and preserves literal and anonymous fallbacks', () => {
    const composition: AnalyticsSessionCompositionRow[] = [
      {
        dimension: 'model',
        label: 'deepseek-v4.1-flash',
        metrics: { requests: 636, failed_requests: 27, total_tokens: 132_200_000, cost_usd: 0.85, priced_requests: 636, cache_hit_rate: 0.98 },
      },
      // 0. Index-only projected credential renders its projected auth_index and provider directly
      {
        dimension: 'credential',
        label: 'e37bdf478d1b4244',
        provider: 'codex',
        credential_id: 'e37bdf478d1b4244',
        auth_index: 'e37bdf478d1b4244',
        metrics: { requests: 284, failed_requests: 0, total_tokens: 60_000_000, cost_usd: 0.28, priced_requests: 284, cache_hit_rate: 0.988 },
      },
      // 1 & 2. Duplicate auth_label under same provider with colliding 8-char auth_index prefix extends disambiguator until unique
      {
        dimension: 'credential',
        label: 'seakee [CN]',
        provider: 'workbuddy-provider',
        credential_id: 'shared.json',
        auth_file: 'shared.json',
        auth_index: '7831f11b0001aaaa',
        auth_label: 'seakee [CN]',
        account: 'seakee-a@example.test',
        metrics: { requests: 150, failed_requests: 2, total_tokens: 30_000_000, cost_usd: 0.20, priced_requests: 150, cache_hit_rate: 0.974 },
      },
      {
        dimension: 'credential',
        label: 'seakee [CN]',
        provider: 'workbuddy-provider',
        credential_id: 'shared.json',
        auth_file: 'shared.json',
        auth_index: '7831f11b0002bbbb',
        auth_label: 'seakee [CN]',
        account: 'seakee-b@example.test',
        metrics: { requests: 70, failed_requests: 0, total_tokens: 15_000_000, cost_usd: 0.19, priced_requests: 70, cache_hit_rate: 0.979 },
      },
      // 3. File-only projected credential preserves projected filename
      {
        dimension: 'credential',
        label: 'codex-team.json',
        provider: 'codex',
        credential_id: 'codex-team.json',
        auth_file: 'codex-team.json',
        metrics: { requests: 40, failed_requests: 0, total_tokens: 8_000_000, cost_usd: 0.05, priced_requests: 40, cache_hit_rate: 0.95 },
      },
      // 4. Real credential literally named "Credential 1" is NOT treated as an anonymous placeholder
      {
        dimension: 'credential',
        label: 'Credential 1',
        provider: 'codex',
        auth_label: 'Credential 1',
        auth_index: 'real-cred-1-idx',
        metrics: { requests: 18, failed_requests: 0, total_tokens: 3_000_000, cost_usd: 0.02, priced_requests: 18, cache_hit_rate: 0.90 },
      },
      // 5. Backend-redacted anonymous fallback (no concrete identity fields) remains localized
      {
        dimension: 'credential',
        label: 'Credential 4',
        metrics: { requests: 54, failed_requests: 16, total_tokens: 12_200_000, cost_usd: 0.08, priced_requests: 54, cache_hit_rate: 0.962 },
      },
      // 6. Blank / missing credential row stays "—"
      {
        dimension: 'credential',
        label: '—',
        metrics: { requests: 20, failed_requests: 9, total_tokens: 4_000_000, cost_usd: 0.03, priced_requests: 20, cache_hit_rate: 0.88 },
      },
    ];

    let renderer!: ReactTestRenderer;
    act(() => {
      renderer = create(<SessionDetailDrawer state={makeState(composition)} />);
    });

    const row0 = renderer.root.findByProps({ 'data-testid': 'composition-credential-row-0' });
    expect(getText(row0)).toContain('e37bdf478d1b4244');
    expect(getText(row0)).toContain('codex');

    const row1 = renderer.root.findByProps({ 'data-testid': 'composition-credential-row-1' });
    const row2 = renderer.root.findByProps({ 'data-testid': 'composition-credential-row-2' });
    expect(getText(row1)).toContain('seakee [CN]');
    expect(getText(row1)).toContain('workbuddy-provider · 7831f11b0001');
    const row1Tooltip = row1.find(n => typeof n.props.title === 'string' && n.props.title.includes('seakee-a@example.test')).props.title as string;
    expect(row1Tooltip).toBe('workbuddy-provider · seakee [CN] · seakee-a@example.test · shared.json · 7831f11b0001aaaa');
    expect(getText(row2)).toContain('seakee [CN]');
    expect(getText(row2)).toContain('workbuddy-provider · 7831f11b0002');

    const row3 = renderer.root.findByProps({ 'data-testid': 'composition-credential-row-3' });
    expect(getText(row3)).toContain('codex-team.json');
    expect(getText(row3)).toContain('codex');

    const row4 = renderer.root.findByProps({ 'data-testid': 'composition-credential-row-4' });
    expect(getText(row4)).toContain('Credential 1');
    expect(getText(row4)).not.toContain('sessions_label_credential');

    const row5 = renderer.root.findByProps({ 'data-testid': 'composition-credential-row-5' });
    expect(getText(row5)).toContain('usage_analytics.sessions_label_credential:{"ordinal":"4"}');

    const row6 = renderer.root.findByProps({ 'data-testid': 'composition-credential-row-6' });
    expect(getText(row6)).toContain('—');
  });
});

describe('SessionDetailDrawer full_retention scope toggle', () => {
  it('switches to full_retention totals and renders truncation notice when archived', () => {
    const setDetailScopeMode = vi.fn();
    const windowRow = makeSessionRow();
    const fullRow: AnalyticsSessionRow = {
      ...windowRow,
      first_ms: 1797100000000,
      last_ms: 1797250000000,
      child_count: 3,
      inclusive: {
        ...windowRow.inclusive,
        requests: 912,
        cost_usd: 2.45,
        priced_requests: 912,
      },
    };
    const detailPage: AnalyticsSessionDetailResponse = {
      session: fullRow,
      section: 'tree',
      scope_mode: 'full_retention',
      window: { from_ms: fullRow.first_ms, to_ms: fullRow.last_ms },
      coverage: {
        retained_requests: 912,
        attributed_requests: 912,
        is_truncated_by_retention: true,
        retention_start_ms: 1797000000000,
      },
      total: 4,
      nodes: [],
      timeline: [],
      composition: [],
      requests: [],
      next_cursor: null,
    };
    const scope = { key: 'test' } as const;
    const state: SessionsState = {
      ...makeState([]),
      row: windowRow,
      section: 'tree',
      detailScopeMode: 'full_retention',
      setDetailScopeMode,
      detail: {
        scope: { scope, ref: windowRow.ref, selection: windowRow.reconcile_key, section: 'tree', scopeMode: 'full_retention', revision: 0 },
        section: 'tree',
        pages: [detailPage],
        page: 0,
      },
    };

    let renderer!: ReactTestRenderer;
    act(() => {
      renderer = create(<SessionDetailDrawer state={state} />);
    });

    const toggle = renderer.root.findByProps({ 'data-testid': 'session-detail-scope-toggle' });
    expect(getText(toggle)).toContain('usage_analytics.sessions_scope_window');
    expect(getText(toggle)).toContain('usage_analytics.sessions_scope_full_retention');
    const buttons = toggle.findAllByType('button');
    act(() => {
      buttons[0].props.onClick();
    });
    expect(setDetailScopeMode).toHaveBeenCalledWith('window');

    const drawer = renderer.root.findByProps({ 'data-testid': 'session-detail-drawer' });
    expect(getText(drawer)).toContain('912');
    const notice = renderer.root.findByProps({ 'data-testid': 'session-detail-retention-notice' });
    expect(getText(notice)).toContain('usage_analytics.sessions_full_retention_truncated_note');
  });

  it('hides the scope toggle on baseline responses without scope_mode', () => {
    const windowRow = makeSessionRow();
    const scope = { key: 'test' } as const;
    const baselinePage: AnalyticsSessionDetailResponse = {
      session: windowRow,
      section: 'tree',
      total: 1,
      nodes: [],
      timeline: [],
      composition: [],
      requests: [],
      next_cursor: null,
    };
    const baselineState: SessionsState = {
      ...makeState([]),
      row: windowRow,
      section: 'tree',
      detailScopeMode: 'window',
      detail: {
        scope: { scope, ref: windowRow.ref, selection: windowRow.reconcile_key, section: 'tree', scopeMode: 'window', revision: 0 },
        section: 'tree',
        pages: [baselinePage],
        page: 0,
      },
    };

    let renderer!: ReactTestRenderer;
    act(() => {
      renderer = create(<SessionDetailDrawer state={baselineState} />);
    });
    expect(renderer.root.findAllByProps({ 'data-testid': 'session-detail-scope-toggle' })).toHaveLength(0);
    act(() => renderer.unmount());
  });

  it.each(['another ref', 'closed and reopened', 'expired'] as const)('discards committed data when %s', (boundary) => {
    const initial = makeState([{ dimension: 'model', label: 'old-composition', metrics: makeSessionRow().inclusive }]);
    let renderer!: ReactTestRenderer;
    act(() => { renderer = create(<SessionDetailDrawer state={initial} />); });
    const text = () => getText(renderer.root);
    const update = (state: SessionsState) => act(() => renderer.update(<SessionDetailDrawer state={state} />));
    expect(text()).toContain('old-composition');

    if (boundary === 'closed and reopened') {
      update({ ...initial, row: null });
      expect(renderer.toJSON()).toBeNull();
    } else if (boundary === 'expired') {
      update({ ...initial, detailFailure: 'expired' });
      expect(text()).toContain('usage_analytics.sessions_error_expired');
      expect(text()).not.toContain('old-composition');
      expect(text()).not.toContain('636');
    }

    const freshRow = boundary === 'another ref'
      ? { ...initial.row!, ref: 'sess-2', models: ['new-session-model'], inclusive: { ...initial.row!.inclusive, requests: 42 } }
      : initial.row;
    update({ ...initial, row: freshRow, detail: boundary === 'another ref' ? initial.detail : null, detailLoading: true });
    expect(text()).not.toContain('old-composition');
    expect(text()).toContain(freshRow!.models[0]);
    expect(text()).toContain(String(freshRow!.inclusive.requests));
    if (boundary === 'another ref') {
      expect(text()).not.toContain('deepseek-v4.1-flash');
      expect(text()).not.toContain('636');
    }
    expect(renderer.root.findAllByProps({ 'data-testid': 'session-detail-hero-skeleton' })).toHaveLength(0);
    expect(renderer.root.findAllByProps({ 'data-testid': 'session-detail-section-loading' })).toHaveLength(1);
    act(() => renderer.unmount());
  });

  it('shows an actionable scope error without presenting window data as full retention', () => {
    const initial = makeState([{ dimension: 'model', label: 'old-composition', metrics: makeSessionRow().inclusive }]);
    let renderer!: ReactTestRenderer;
    act(() => { renderer = create(<SessionDetailDrawer state={initial} />); });
    const failed: SessionsState = { ...initial, detailScopeMode: 'full_retention', section: 'requests', detail: null, detailFailure: 'other' };
    act(() => renderer.update(<SessionDetailDrawer state={failed} />));
    const panel = renderer.root.findByProps({ 'data-testid': 'session-detail-requests' });
    expect(panel.props.hidden).toBe(false);
    const alert = panel.findByProps({ role: 'alert' });
    expect(getText(alert)).toContain('usage_analytics.sessions_error_generic');
    act(() => alert.findByType('button').props.onClick());
    expect(initial.retryDetail).toHaveBeenCalledOnce();
    expect(getText(renderer.root)).not.toMatch(/old-composition|636|deepseek-v4\.1-flash/);
    expect(renderer.root.findAllByProps({ 'data-testid': 'session-detail-retention-notice' })).toHaveLength(0);
    act(() => renderer.unmount());
  });
});

describe('SessionDetailDrawer integrated useSessions transition contract', () => {
  let activeRenderer: ReactTestRenderer | undefined;

  afterEach(() => {
    act(() => activeRenderer?.unmount());
    activeRenderer = undefined;
    vi.resetAllMocks();
  });

  it('keeps the rendered snapshot during cold scope and section switches, then publishes the target together', async () => {
    const windowRow = makeSessionRow();
    const fullRow: AnalyticsSessionRow = {
      ...windowRow,
      first_ms: 1797100000000,
      last_ms: 1797250000000,
      models: ['full-retention-model'],
      child_count: 2,
      inclusive: { ...windowRow.inclusive, requests: 912, cost_usd: 2.45, priced_requests: 912 },
    };
    const childNode = (label: string, row: AnalyticsSessionRow) => ({
      ref: 'shared-child', parent_ref: row.ref, depth: 1, label,
      own: row.own, inclusive: row.own, anomalies: [],
    });
    const listResponse = {
      generated_at_ms: 5,
      window: { from_ms: 1797206400000, to_ms: 1797210000000 },
      coverage: { retained_requests: 636, attributed_requests: 636, is_truncated_by_retention: false },
      summary: { active_roots: 1, unattributed_requests: 0, root_metrics: windowRow.own, child_metrics: windowRow.inclusive, anomalies: {} },
      total: 1,
      rows: [windowRow],
      next_cursor: null,
    };
    let resolveFullTree!: (val: AnalyticsSessionDetailResponse) => void;
    let resolveFullComposition!: (val: AnalyticsSessionDetailResponse) => void;
    let rejectFullTimeline!: (error: unknown) => void;
    sessionMocks.list.mockResolvedValueOnce(listResponse);
    sessionMocks.detail
      .mockResolvedValueOnce({
        session: windowRow,
        section: 'tree',
        scope_mode: 'window',
        total: 1,
        nodes: [childNode('window-child', windowRow)],
        timeline: [],
        composition: [],
        requests: [],
        next_cursor: null,
      })
      .mockImplementationOnce(() => new Promise((resolve) => { resolveFullTree = resolve; }))
      .mockImplementationOnce(() => new Promise((resolve) => { resolveFullComposition = resolve; }))
      .mockImplementationOnce(() => new Promise((_, reject) => { rejectFullTimeline = reject; }));

    const usage = {
      activeTab: 'sessions',
      filters: USAGE_ANALYTICS_DEFAULT_FILTERS,
      browserTimeZone: 'UTC',
      bounds: { fromMs: 1797206400000, toMs: 1797210000000 },
      sessionsCanFetch: true,
      sessionsRefreshNonce: 0,
      debouncedSearchQuery: '',
    } as unknown as UseUsageAnalyticsReturn;

    let current!: SessionsState;
    function Harness() {
      const state = useSessions(usage);
      useEffect(() => { current = state; }, [state]);
      return <SessionDetailDrawer state={state} />;
    }

    let renderer!: ReactTestRenderer;
    await act(async () => {
      renderer = create(<Harness />);
      activeRenderer = renderer;
    });
    await act(async () => { current.select(windowRow); });

    const byId = (testId: string) => renderer.root.findByProps({ 'data-testid': testId });
    const drawer = () => byId('session-detail-drawer');
    const header = () => renderer.root.findByType('header');
    const hero = () => drawer().findAllByType('section').find(node =>
      node.props['aria-label'] === 'usage_analytics.sessions_total'
    )!;
    const scopeButton = (mode: 'window' | 'full_retention') =>
      byId('session-detail-scope-toggle').findAllByType('button').find(node =>
        getText(node) === `usage_analytics.sessions_scope_${mode}`
      )!;
    const sectionTab = (section: string) => drawer().findAllByType('button').find(node =>
      node.props.role === 'tab' && getText(node).startsWith(`usage_analytics.sessions_section_${section}`)
    )!;
    const click = async (button: ReactTestInstance) => {
      await act(async () => { button.props.onClick(); });
    };
    const panels = () => drawer().findAllByType('div').filter(node => node.props.role === 'tabpanel');
    const visiblePanel = () => panels().filter(node => !node.props.hidden);
    const skeletons = () => renderer.root.findAll(node =>
      typeof node.type === 'string' && ['session-detail-hero-skeleton', 'session-detail-section-loading'].includes(node.props['data-testid'])
    );
    const notices = () => drawer().findAllByProps({ 'data-testid': 'session-detail-retention-notice' });
    const originalPanels = panels();
    const tree = originalPanels[0];
    expect(originalPanels).toHaveLength(4);
    expect(visiblePanel()).toEqual([tree]);
    expect(getText(tree)).toContain('window-child');
    const windowHeader = getText(header());
    expect(windowHeader).toContain('deepseek-v4.1-flash');
    expect(windowHeader).toContain('sessions_children_badge:{"count":"1"}');
    const windowHero = getText(hero());
    expect(windowHero).toContain('636');
    expect(windowHero).toContain('usage_analytics.sessions_child_short');
    const windowTree = getText(tree);
    const windowTabLabels = ['tree', 'requests'].map(section => getText(sectionTab(section)));
    expect(windowTabLabels).toEqual(['usage_analytics.sessions_section_tree2', 'usage_analytics.sessions_section_requests636']);

    await click(scopeButton('full_retention'));
    expect(drawer().props['aria-busy']).toBe(true);
    expect(scopeButton('full_retention').props['aria-pressed']).toBe(true);
    expect(getText(header())).toBe(windowHeader);
    expect(getText(hero())).toBe(windowHero);
    expect(visiblePanel()).toEqual([tree]);
    expect(getText(tree)).toBe(windowTree);
    expect(['tree', 'requests'].map(section => getText(sectionTab(section)))).toEqual(windowTabLabels);
    expect(skeletons()).toHaveLength(0);
    expect(notices()).toHaveLength(0);

    await act(async () => {
      resolveFullTree({
        session: fullRow,
        section: 'tree',
        scope_mode: 'full_retention',
        coverage: { retained_requests: 912, attributed_requests: 912, is_truncated_by_retention: true, retention_start_ms: 1797000000000 },
        total: 3,
        nodes: [childNode('full-retention-child', fullRow)],
        timeline: [],
        composition: [],
        requests: [],
        next_cursor: null,
      });
    });
    expect(drawer().props['aria-busy']).toBe(false);
    expect(getText(header())).toContain('full-retention-model');
    expect(getText(header())).toContain('sessions_children_badge:{"count":"2"}');
    expect(getText(header())).not.toContain('deepseek-v4.1-flash');
    expect(getText(hero())).toContain('912');
    expect(getText(hero())).not.toContain('636');
    expect(getText(tree)).toContain('full-retention-child');
    expect(getText(tree)).not.toContain('window-child');
    expect(getText(sectionTab('tree'))).toBe('usage_analytics.sessions_section_tree3');
    expect(getText(sectionTab('requests'))).toBe('usage_analytics.sessions_section_requests912');
    expect(skeletons()).toHaveLength(0);
    const fullHero = hero();
    const fullNotice = byId('session-detail-retention-notice');
    expect(getText(fullNotice)).toContain('usage_analytics.sessions_full_retention_truncated_note');

    await click(sectionTab('composition'));
    expect(drawer().props['aria-busy']).toBe(true);
    expect(sectionTab('composition').props['aria-selected']).toBe(true);
    expect(visiblePanel()).toEqual([tree]);
    expect(getText(tree)).toContain('full-retention-child');
    expect(skeletons()).toHaveLength(0);
    expect(hero()).toBe(fullHero);
    expect(byId('session-detail-retention-notice')).toBe(fullNotice);

    await act(async () => {
      resolveFullComposition({
        session: fullRow,
        section: 'composition',
        scope_mode: 'full_retention',
        total: 1,
        nodes: [],
        timeline: [],
        composition: [
          {
            dimension: 'model',
            label: 'claude-sonnet-4-6',
            metrics: { requests: 912, failed_requests: 0, total_tokens: 120_000, cost_usd: 2.45, priced_requests: 912, cache_hit_rate: 0.95 },
          },
        ],
        requests: [],
        next_cursor: null,
      });
    });
    const composition = originalPanels[2];
    expect(drawer().props['aria-busy']).toBe(false);
    expect(skeletons()).toHaveLength(0);
    expect(visiblePanel()).toEqual([composition]);
    expect(getText(composition)).toContain('claude-sonnet-4-6');
    expect(getText(drawer())).not.toContain('full-retention-child');
    panels().forEach((panel, index) => expect(panel).toBe(originalPanels[index]));
    for (const section of ['tree', 'timeline', 'composition', 'requests']) {
      const panel = byId(`session-detail-${section}`);
      expect(sectionTab(section).props['aria-controls']).toBe(panel.props.id);
      expect(panel.props['aria-labelledby']).toBe(sectionTab(section).props.id);
    }

    await click(sectionTab('timeline'));
    expect(visiblePanel()).toEqual([composition]);
    await act(async () => { rejectFullTimeline({ status: 500 }); });
    expect(visiblePanel()).toEqual([originalPanels[1]]);
    expect(getText(visiblePanel()[0].findByProps({ role: 'alert' }))).toContain('usage_analytics.sessions_error_generic');
    expect(getText(drawer())).not.toContain('claude-sonnet-4-6');
    expect(getText(hero())).toContain('912');
    expect(skeletons()).toHaveLength(0);

    await click(sectionTab('tree'));
    expect(visiblePanel()).toEqual([tree]);
    expect(getText(tree)).toContain('full-retention-child');
    await click(scopeButton('window'));
    expect(getText(header())).toBe(windowHeader);
    expect(getText(hero())).toBe(windowHero);
    expect(getText(tree)).toBe(windowTree);
    expect(skeletons()).toHaveLength(0);
    expect(notices()).toHaveLength(0);
    expect(sessionMocks.detail).toHaveBeenCalledTimes(4);
  });
});
