import { act } from 'react';
import { create, type ReactTestInstance, type ReactTestRenderer } from 'react-test-renderer';
import { describe, expect, it, vi } from 'vitest';
import type {
  CubeEntityRankings,
  CubeEntityRow,
  KeyModelCompositionResult,
} from '../model/cubePivot';
import { EntityBreakdownWorkbench } from './EntityBreakdownWorkbench';

vi.mock('react-i18next', () => ({
  initReactI18next: { type: '3rdParty', init: () => {} },
  useTranslation: () => ({
    t: (key: string) => key,
  }),
}));

const getText = (node: ReactTestInstance): string =>
  node.children
    .map((child) => {
      if (typeof child === 'string' || typeof child === 'number') return String(child);
      return getText(child);
    })
    .join('');

const sampleApiKeyRow: CubeEntityRow = {
  dimension: 'apiKey',
  id: 'key-a',
  rawKey: 'key-a',
  filterValue: 'key-a',
  label: 'Key Alpha',
  canDrill: true,
  calls: 10,
  successCalls: 10,
  failedCalls: 0,
  successRate: 1,
  inputTokens: 3000,
  outputTokens: 2000,
  reasoningTokens: 200,
  uncachedInputTokens: 2500,
  cacheReadTokens: 500,
  cacheCreationTokens: 0,
  regularOutputTokens: 1800,
  totalTokens: 5000,
  costUsd: 1.5,
  costUsdRaw: 1.5,
  pricedCalls: 6,
  pricedTotalTokens: 3000,
  blendedCostPer1M: 500,
  isCompletePricing: false,
  cacheEconomics: {
    simCalls: 6,
    totalCalls: 10,
    coverageRatio: 0.6,
    actualCostUsd: 1.5,
    noCacheCostUsd: 1.8,
    savingsUsd: 0.3,
    savingsRate: 0.3 / 1.8,
    cacheReadTokens: 500,
    cacheCreationTokens: 0,
    isComplete: false,
  },
  costPerCall: 0.25,
  avgLatencyMs: 320,
  latencySamples: 10,
  avgTtftMs: 120,
  ttftSamples: 10,
  streamCalls: 4,
  avgStreamTps: 40,
  cacheHitRate: 0.16,
  reasoningShare: 0.1,
  share: 1,
  requestShare: 1,
  tokenShare: 1,
  costShare: 1,
  sparkline: [1, 2],
  anatomy: {
    cacheRead: 500,
    cacheWrite: 0,
    uncachedInput: 2500,
    regularOutput: 1800,
    reasoningOutput: 200,
    totalWithCache: 5000,
    netTokens: 4500,
    cacheHitRate: 0.16,
    reasoningShare: 0.1,
    segments: [],
  },
  relatedBreakdown: [],
};

const emptyRankings = (apiKeys: CubeEntityRow[] = [sampleApiKeyRow]): CubeEntityRankings => ({
  hasPricedCalls: true,
  models: [],
  providers: [],
  credentials: [],
  apiKeys,
});

const createPartialPricingComposition = (): KeyModelCompositionResult => ({
  keys: [
    {
      keyId: 'key-a',
      label: 'Key Alpha',
      rawKey: 'key-a',
      filterValue: 'key-a',
      isOther: false,
      totalCalls: 10,
      totalTokens: 5000,
      totalCostUsd: 1.5,
      totalCostUsdRaw: 1.5,
      pricedCalls: 6,
    },
  ],
  models: [
    { modelId: 'gpt-priced', label: 'gpt-priced', filterValue: 'gpt-priced', isOther: false },
    { modelId: 'gpt-unpriced', label: 'gpt-unpriced', filterValue: 'gpt-unpriced', isOther: false },
    { modelId: 'gpt-zero', label: 'gpt-zero', filterValue: 'gpt-zero', isOther: false },
  ],
  cells: {
    'key-a': {
      'gpt-priced': {
        calls: 6,
        failedCalls: 0,
        successRate: 1,
        pricedCalls: 6,
        totalTokens: 2000,
        costUsd: 1.5,
        costUsdRaw: 1.5,
        avgLatencyMs: 300,
        shareOfKey: 0.6,
        displaySharePct: 100,
        heatIntensity: 1,
      },
      'gpt-unpriced': {
        calls: 4,
        failedCalls: 0,
        successRate: 1,
        pricedCalls: 0,
        totalTokens: 3000,
        costUsd: null,
        costUsdRaw: 0,
        avgLatencyMs: 320,
        shareOfKey: 0.4,
        displaySharePct: 0,
        heatIntensity: 0,
      },
      'gpt-zero': {
        calls: 0,
        failedCalls: 0,
        successRate: 1,
        pricedCalls: 0,
        totalTokens: 0,
        costUsd: null,
        costUsdRaw: 0,
        avgLatencyMs: null,
        shareOfKey: 0,
        displaySharePct: 0,
        heatIntensity: 0,
      },
    },
  },
  series: [
    { modelId: 'gpt-priced', label: 'gpt-priced', isOther: false, values: [1.5] },
    { modelId: 'gpt-unpriced', label: 'gpt-unpriced', isOther: false, values: [0] },
    { modelId: 'gpt-zero', label: 'gpt-zero', isOther: false, values: [0] },
  ],
});

const defaultFilters = {
  model: 'all',
  provider: 'all',
  credential: 'all',
  apiKeyHash: 'all',
  clientCategory: 'all',
};

describe('EntityBreakdownWorkbench', () => {
  it('renders em-dash for unpriced cells with calls > 0 and omits token mixing in matrix mode', () => {
    let renderer!: ReactTestRenderer;
    act(() => {
      renderer = create(
        <EntityBreakdownWorkbench
          rankings={emptyRankings()}
          composition={createPartialPricingComposition()}
          clientsData={null}
          clientsLoading={false}
          activeMetric="cost"
          pricingUnavailable={false}
          activeFilters={defaultFilters}
          apiKeyKeyword=""
          onApiKeyKeywordChange={vi.fn()}
          keyViewMode="matrix"
          onKeyViewModeChange={vi.fn()}
          focusHint="apiKeys"
          onToggleDimension={vi.fn()}
          onSelectKeyModelPair={vi.fn()}
          onInspectCubeEntity={vi.fn()}
          onInspectClientCategory={vi.fn()}
        />
      );
    });

    const matrix = renderer.root.findByProps({ 'data-testid': 'key-model-matrix' });
    const cellButtons = matrix.findAllByType('button');
    expect(cellButtons).toHaveLength(2);
    expect(getText(cellButtons[0])).toContain('$1.50');
    expect(getText(cellButtons[1])).toContain('—');
    expect(getText(cellButtons[1])).not.toContain('3.0K');
    const emptySpan = matrix
      .findAllByType('span')
      .find((s) => String(s.props.className || '').includes('matrixCellEmpty'));
    expect(emptySpan).toBeDefined();
    expect(getText(emptySpan!)).toBe('—');
  });

  it('renders tokens in matrix mode when pricingUnavailable is true and triggers pair filter', () => {
    const onSelectKeyModelPair = vi.fn();
    let renderer!: ReactTestRenderer;
    act(() => {
      renderer = create(
        <EntityBreakdownWorkbench
          rankings={emptyRankings()}
          composition={createPartialPricingComposition()}
          clientsData={null}
          clientsLoading={false}
          activeMetric="tokens"
          pricingUnavailable
          activeFilters={defaultFilters}
          apiKeyKeyword=""
          onApiKeyKeywordChange={vi.fn()}
          keyViewMode="matrix"
          onKeyViewModeChange={vi.fn()}
          focusHint="apiKeys"
          onToggleDimension={vi.fn()}
          onSelectKeyModelPair={onSelectKeyModelPair}
          onInspectCubeEntity={vi.fn()}
          onInspectClientCategory={vi.fn()}
        />
      );
    });

    const matrix = renderer.root.findByProps({ 'data-testid': 'key-model-matrix' });
    const cellButtons = matrix.findAllByType('button');
    expect(getText(cellButtons[0])).toContain('2.0K');
    expect(getText(cellButtons[1])).toContain('3.0K');
    act(() => {
      cellButtons[0].props.onClick();
    });
    expect(onSelectKeyModelPair).toHaveBeenCalledWith('key-a', 'gpt-priced');
  });

  it('formats tiny positive costs cleanly and toggles filter vs inspect actions', () => {
    const onToggleDimension = vi.fn();
    const onInspectCubeEntity = vi.fn();
    const tinyRow: CubeEntityRow = {
      ...sampleApiKeyRow,
      costUsd: 0.004,
      costUsdRaw: 0.004,
      costPerCall: 0.0004,
    };

    let renderer!: ReactTestRenderer;
    act(() => {
      renderer = create(
        <EntityBreakdownWorkbench
          rankings={emptyRankings([tinyRow])}
          composition={createPartialPricingComposition()}
          clientsData={null}
          clientsLoading={false}
          activeMetric="cost"
          pricingUnavailable={false}
          activeFilters={defaultFilters}
          apiKeyKeyword=""
          onApiKeyKeywordChange={vi.fn()}
          keyViewMode="table"
          onKeyViewModeChange={vi.fn()}
          focusHint="apiKeys"
          onToggleDimension={onToggleDimension}
          onSelectKeyModelPair={vi.fn()}
          onInspectCubeEntity={onInspectCubeEntity}
          onInspectClientCategory={vi.fn()}
        />
      );
    });

    const table = renderer.root.findByProps({ 'data-testid': 'key-comparison-table' });
    expect(getText(table)).toContain('<$0.01');

    act(() => {
      renderer.root
        .findByProps({ 'data-testid': 'rank-row-apiKey-key-a' })
        .props.onClick({ stopPropagation: vi.fn() });
    });
    expect(onToggleDimension).toHaveBeenCalledWith('apiKeyHash', 'key-a');

    act(() => {
      renderer.root
        .findByProps({ 'data-testid': 'inspect-apiKey-key-a' })
        .props.onClick({ stopPropagation: vi.fn() });
    });
    expect(onInspectCubeEntity).toHaveBeenCalledWith(tinyRow);
  });

  it('aligns share column and aria-sort to active metric, formats zero-input cache hit as em-dash, and shows candidate clear badge', () => {
    const onClearDimension = vi.fn();
    const zeroInputModel: CubeEntityRow = {
      ...sampleApiKeyRow,
      dimension: 'model',
      id: 'claude-sonnet-4',
      rawKey: 'claude-sonnet-4',
      filterValue: 'claude-sonnet-4',
      label: 'claude-sonnet-4',
      hasInputTokens: false,
      cacheHitRate: 0,
      costShare: 0.7,
      tokenShare: 0.45,
      requestShare: 0.3,
    };
    const siblingModel: CubeEntityRow = {
      ...zeroInputModel,
      id: 'gpt-5.2',
      rawKey: 'gpt-5.2',
      filterValue: 'gpt-5.2',
      label: 'gpt-5.2',
      hasInputTokens: true,
      cacheHitRate: 0.625,
      costShare: 0.3,
      tokenShare: 0.55,
      requestShare: 0.7,
    };

    let renderer!: ReactTestRenderer;
    act(() => {
      renderer = create(
        <EntityBreakdownWorkbench
          rankings={{
            hasPricedCalls: true,
            models: [zeroInputModel, siblingModel],
            providers: [],
            credentials: [],
            apiKeys: [],
          }}
          composition={createPartialPricingComposition()}
          clientsData={null}
          clientsLoading={false}
          activeMetric="tokens"
          tokenScope="net"
          pricingUnavailable={false}
          activeFilters={{ ...defaultFilters, model: 'claude-sonnet-4' }}
          apiKeyKeyword=""
          onApiKeyKeywordChange={vi.fn()}
          keyViewMode="table"
          onKeyViewModeChange={vi.fn()}
          onToggleDimension={vi.fn()}
          onClearDimension={onClearDimension}
          onSelectKeyModelPair={vi.fn()}
          onInspectCubeEntity={vi.fn()}
          onInspectClientCategory={vi.fn()}
        />
      );
    });

    const table = renderer.root.findByProps({ 'data-testid': 'workbench-table-models' });
    const text = getText(table);
    expect(text).toContain('usage_analytics.col_trend_net_tokens');
    expect(text).toContain('usage_analytics.workbench_share_net_tokens');
    expect(text).toContain('45.0%');
    expect(text).toContain('62.5%');
    expect(text).toContain('—');
    const sortedTh = table.findAllByType('th').find((th) => th.props['aria-sort'] === 'descending');
    expect(sortedTh).toBeDefined();

    const narrowBadge = renderer.root.findByProps({ 'data-testid': 'workbench-narrow-badge' });
    const clearBtn = narrowBadge.findByType('button');
    act(() => {
      clearBtn.props.onClick();
    });
    expect(onClearDimension).toHaveBeenCalledWith('model');
  });
});
