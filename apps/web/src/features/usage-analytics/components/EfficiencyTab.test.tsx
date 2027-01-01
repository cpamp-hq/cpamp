import { act } from 'react';
import { create, type ReactTestInstance, type ReactTestRenderer } from 'react-test-renderer';
import { describe, expect, it, vi } from 'vitest';
import { EChartsView } from '@/components/charts/EChartsView';
import type { UseUsageAnalyticsReturn } from '../hooks/useUsageAnalytics';
import type { CubeEntityRow, CubeHeadlineMetrics } from '../model/cubePivot';
import { EfficiencyTab } from './EfficiencyTab';

vi.mock('react-i18next', () => ({
  initReactI18next: { type: '3rdParty', init: () => {} },
  useTranslation: () => ({
    t: (key: string, opts?: Record<string, unknown>) =>
      opts ? `${key}:${JSON.stringify(opts)}` : key,
  }),
}));

vi.mock('@/components/charts/EChartsView', () => ({
  EChartsView: (props: Record<string, unknown>) => <div data-mock="echarts" {...props} />,
}));

vi.mock('@/stores', () => ({
  useThemeStore: (selector: (state: { resolvedTheme: 'light' | 'dark' }) => unknown) =>
    selector({ resolvedTheme: 'light' }),
}));

const getText = (node: ReactTestInstance): string =>
  node.children
    .map((child) => {
      if (typeof child === 'string' || typeof child === 'number') return String(child);
      return getText(child);
    })
    .join('');

const makeEntityRow = (overrides: Partial<CubeEntityRow> = {}): CubeEntityRow => ({
  dimension: 'model',
  id: 'claude-sonnet-4',
  rawKey: 'claude-sonnet-4',
  filterValue: 'claude-sonnet-4',
  label: 'claude-sonnet-4',
  canDrill: true,
  calls: 100,
  successCalls: 99,
  failedCalls: 1,
  successRate: 0.99,
  inputTokens: 800_000,
  outputTokens: 200_000,
  reasoningTokens: 0,
  uncachedInputTokens: 300_000,
  cacheReadTokens: 400_000,
  cacheCreationTokens: 100_000,
  regularOutputTokens: 200_000,
  totalTokens: 1_000_000,
  costUsd: 4.5,
  costUsdRaw: 4.5,
  pricedCalls: 100,
  pricedTotalTokens: 1_000_000,
  blendedCostPer1M: 4.5,
  isCompletePricing: true,
  cacheEconomics: {
    simCalls: 100,
    totalCalls: 100,
    coverageRatio: 1,
    actualCostUsd: 4.5,
    noCacheCostUsd: 6.0,
    savingsUsd: 1.5,
    savingsRate: 0.25,
    cacheReadTokens: 400_000,
    cacheCreationTokens: 100_000,
    isComplete: true,
  },
  costPerCall: 0.045,
  avgLatencyMs: 600,
  latencySamples: 100,
  avgTtftMs: 220,
  ttftSamples: 100,
  streamCalls: 100,
  avgStreamTps: 54,
  cacheHitRate: 0.5,
  reasoningShare: 0,
  share: 0.6,
  requestShare: 0.6,
  tokenShare: 0.6,
  costShare: 0.6,
  sparkline: [50, 50],
  anatomy: {
    cacheRead: 400_000,
    cacheWrite: 100_000,
    uncachedInput: 300_000,
    regularOutput: 200_000,
    reasoningOutput: 0,
    totalWithCache: 1_000_000,
    netTokens: 600_000,
    cacheHitRate: 0.5,
    reasoningShare: 0,
    segments: [],
  },
  relatedBreakdown: [],
  ...overrides,
});

const makeUsage = (
  headlineOverrides: Partial<CubeHeadlineMetrics> = {},
  modelRows: CubeEntityRow[] = [makeEntityRow()],
  pricingUnavailable = false,
  cacheSimUnavailableReason?: string
): UseUsageAnalyticsReturn =>
  ({
    pricingUnavailable,
    cube: cacheSimUnavailableReason
      ? {
          pricing: {
            pricing_unavailable: pricingUnavailable,
            priced_requests: 120,
            total_requests: 150,
            priced_ratio: 0.8,
            historical_banding_partial: false,
            cache_sim_unavailable_reason: cacheSimUnavailableReason,
          },
        }
      : undefined,
    headlineMetrics: {
      calls: 150,
      successCalls: 148,
      failedCalls: 2,
      successRate: 148 / 150,
      totalTokens: 1_500_000,
      inputTokens: 1_200_000,
      outputTokens: 300_000,
      reasoningTokens: 0,
      costUsd: pricingUnavailable ? null : 4.5,
      costUsdRaw: pricingUnavailable ? 0 : 4.5,
      pricedCalls: pricingUnavailable ? 0 : 120,
      pricedTotalTokens: pricingUnavailable ? 0 : 1_200_000,
      blendedCostPer1M: pricingUnavailable ? null : 3.75,
      isCompletePricing: false,
      pricedRatio: pricingUnavailable ? 0 : 0.8,
      pricingUnavailable,
      isPartialPricing: true,
      historicalBandingPartial: false,
      cacheEconomics: {
        simCalls: pricingUnavailable ? 0 : 120,
        totalCalls: 150,
        coverageRatio: pricingUnavailable ? 0 : 0.8,
        actualCostUsd: pricingUnavailable ? 0 : 4.5,
        noCacheCostUsd: pricingUnavailable ? 0 : 6.0,
        savingsUsd: pricingUnavailable ? null : 1.5,
        savingsRate: pricingUnavailable ? null : 0.25,
        cacheReadTokens: 400_000,
        cacheCreationTokens: 100_000,
        isComplete: false,
      },
      avgLatencyMs: 600,
      latencySamples: 150,
      avgTtftMs: 220,
      ttftSamples: 150,
      avgStreamTps: 54,
      streamCalls: 150,
      comparisonAvailable: false,
      baselineMode: 'insufficient',
      comparisons: { costUsd: null, totalTokens: null, calls: null, avgLatencyMs: null },
      ...headlineOverrides,
    },
    tokenAnatomy: {
      cacheRead: 400_000,
      cacheWrite: 100_000,
      uncachedInput: 700_000,
      regularOutput: 300_000,
      reasoningOutput: 0,
      totalWithCache: 1_500_000,
      netTokens: 1_100_000,
      cacheHitRate: 400_000 / 1_200_000,
      reasoningShare: 0,
      segments: [],
    },
    rankings: {
      models: modelRows,
      providers: [],
      apiKeys: [],
      credentials: [],
    },
  }) as unknown as UseUsageAnalyticsReturn;

describe('EfficiencyTab', () => {
  it('renders summary strip, excludes partial-coverage rows by default, preserves explicit $0 priced bubble, and reveals partial rows when toggled', () => {
    const completePaid = makeEntityRow({ id: 'claude-sonnet-4', label: 'claude-sonnet-4' });
    const completeFree = makeEntityRow({
      id: 'free-model',
      label: 'free-model',
      costUsd: 0,
      costUsdRaw: 0,
      blendedCostPer1M: 0,
      costPerCall: 0,
      pricedCalls: 50,
      calls: 50,
      pricedTotalTokens: 200_000,
      totalTokens: 200_000,
      isCompletePricing: true,
    });
    const partialRow = makeEntityRow({
      id: 'partial-model',
      label: 'partial-model',
      calls: 100,
      pricedCalls: 40,
      isCompletePricing: false,
    });

    const onInspectEntity = vi.fn();
    let renderer!: ReactTestRenderer;
    act(() => {
      renderer = create(
        <EfficiencyTab
          usage={makeUsage({}, [completePaid, completeFree, partialRow])}
          onInspectEntity={onInspectEntity}
        />
      );
    });

    expect(
      getText(renderer.root.findByProps({ 'data-testid': 'efficiency-cache-savings' }))
    ).toContain('+$1.50');
    const coverageTip = renderer.root.findByProps({
      'data-testid': 'efficiency-coverage-tooltip',
    });
    expect(coverageTip.props.title).toContain('usage_analytics.efficiency_coverage_tooltip');
    expect(
      renderer.root.findAllByProps({ 'data-testid': 'efficiency-partial-coverage-banner' })
    ).toHaveLength(0);

    // Partial row is excluded by default; complete paid + explicit $0 priced model remain plotted.
    expect(
      renderer.root.findAllByProps({ 'data-testid': 'efficiency-row-partial-model' })
    ).toHaveLength(0);
    expect(
      renderer.root.findByProps({ 'data-testid': 'efficiency-row-free-model' })
    ).toBeDefined();

    const chart = renderer.root.findByType(EChartsView);
    const scatterData = chart.props.option.series[0].data as Array<{
      symbolSize: number;
      itemStyle: { borderType?: string };
      row: CubeEntityRow;
    }>;
    expect(scatterData).toHaveLength(2);
    const freePoint = scatterData.find((d) => d.row.id === 'free-model');
    expect(freePoint?.symbolSize).toBeGreaterThanOrEqual(14);

    // Switching segmented scope to "All" surfaces partial row with dashed border ring.
    const allScopeBtn = renderer.root.findByProps({
      'data-testid': 'efficiency-scope-all',
    });
    act(() => {
      allScopeBtn.props.onClick();
    });
    expect(
      renderer.root.findByProps({ 'data-testid': 'efficiency-row-partial-model' })
    ).toBeDefined();
    const updatedData = renderer.root.findByType(EChartsView).props.option.series[0].data as Array<{
      itemStyle: { borderType?: string };
      row: CubeEntityRow;
    }>;
    const partialPoint = updatedData.find((d) => d.row.id === 'partial-model');
    expect(partialPoint?.itemStyle.borderType).toBe('dashed');

    // Keyboard-focusable button inside entity cell opens the entity detail drawer cleanly.
    const inspectBtn = renderer.root.findByProps({
      'data-testid': 'efficiency-inspect-claude-sonnet-4',
    });
    expect(inspectBtn.type).toBe('button');
    act(() => {
      inspectBtn.props.onClick({ stopPropagation: vi.fn() });
    });
    expect(onInspectEntity).toHaveBeenCalledWith({ kind: 'cube', row: completePaid });
  });

  it('preserves negative cache savings (write overhead > read savings) and handles pricingUnavailable cleanly', () => {
    let renderer!: ReactTestRenderer;
    act(() => {
      renderer = create(
        <EfficiencyTab
          usage={makeUsage({
            cacheEconomics: {
              simCalls: 100,
              totalCalls: 100,
              coverageRatio: 1,
              actualCostUsd: 5.4,
              noCacheCostUsd: 5.0,
              savingsUsd: -0.4,
              savingsRate: -0.08,
              cacheReadTokens: 10_000,
              cacheCreationTokens: 400_000,
              isComplete: true,
            },
          })}
          onInspectEntity={vi.fn()}
        />
      );
    });

    expect(
      getText(renderer.root.findByProps({ 'data-testid': 'efficiency-cache-savings' }))
    ).toContain('-$0.40');
    // Sub-cent negative savings preserve precision instead of rounding to -$0.00.
    act(() => {
      renderer.update(
        <EfficiencyTab
          usage={makeUsage({
            costUsd: 0.4,
            pricedCalls: 100,
            cacheEconomics: {
              simCalls: 100,
              totalCalls: 100,
              coverageRatio: 1,
              actualCostUsd: 0.004,
              noCacheCostUsd: 0,
              savingsUsd: -0.004,
              savingsRate: null,
              cacheReadTokens: 0,
              cacheCreationTokens: 1000,
              isComplete: true,
            },
          })}
          onInspectEntity={vi.fn()}
        />
      );
    });
    expect(
      getText(renderer.root.findByProps({ 'data-testid': 'efficiency-cache-savings' }))
    ).toBe('-<$0.01');
    expect(
      getText(renderer.root.findByProps({ 'data-testid': 'efficiency-summary-strip' }))
    ).toContain('usage_analytics.efficiency_strip_cache_surcharge');

    act(() => {
      renderer.update(<EfficiencyTab usage={makeUsage({}, [], true)} onInspectEntity={vi.fn()} />);
    });
    expect(
      renderer.root.findByProps({ 'data-testid': 'efficiency-scatter-unavailable' })
    ).toBeDefined();
    expect(
      getText(renderer.root.findByProps({ 'data-testid': 'efficiency-blended-cost' }))
    ).toBe('—');
    expect(
      getText(renderer.root.findByProps({ 'data-testid': 'efficiency-cache-savings-note' }))
    ).toBe('usage_analytics.efficiency_cache_unavailable_no_pricing');
  });

  it('surfaces budget_exceeded cache simulation reason and splits priced vs cache-sim coverage clearly', () => {
    let renderer!: ReactTestRenderer;
    act(() => {
      renderer = create(
        <EfficiencyTab
          usage={makeUsage(
            {
              pricedCalls: 150,
              pricedRatio: 1,
              cacheEconomics: {
                simCalls: 0,
                totalCalls: 150,
                coverageRatio: 0,
                actualCostUsd: 0,
                noCacheCostUsd: 0,
                savingsUsd: null,
                savingsRate: null,
                cacheReadTokens: 400_000,
                cacheCreationTokens: 100_000,
                isComplete: false,
              },
            },
            [
              makeEntityRow({
                cacheEconomics: {
                  simCalls: 0,
                  totalCalls: 150,
                  coverageRatio: 0,
                  actualCostUsd: 0,
                  noCacheCostUsd: 0,
                  savingsUsd: null,
                  savingsRate: null,
                  cacheReadTokens: 400_000,
                  cacheCreationTokens: 100_000,
                  isComplete: false,
                },
              }),
            ],
            false,
            'budget_exceeded'
          )}
          onInspectEntity={vi.fn()}
        />
      );
    });

    expect(
      getText(renderer.root.findByProps({ 'data-testid': 'efficiency-cache-savings' }))
    ).toBe('—');
    expect(
      getText(renderer.root.findByProps({ 'data-testid': 'efficiency-cache-savings-note' }))
    ).toBe('usage_analytics.efficiency_cache_unavailable_budget');
    expect(
      getText(renderer.root.findByProps({ 'data-testid': 'efficiency-priced-coverage-pct' }))
    ).toBe('100%');
    expect(
      getText(renderer.root.findByProps({ 'data-testid': 'efficiency-coverage-pct' }))
    ).toBe('0%');
  });

  it('renders tiered cache net-savings pills, neutral amounts, relative magnitude bars, and clean zero values', () => {
    const rows = [
      makeEntityRow({
        id: 'model-top',
        label: 'gemini-4-neon-xhigh',
        cacheEconomics: {
          totalCalls: 100,
          simCalls: 100,
          coverageRatio: 1,
          actualCostUsd: 100,
          noCacheCostUsd: 1100,
          savingsUsd: 1000,
          savingsRate: 0.86,
          cacheReadTokens: 800_000,
          cacheCreationTokens: 0,
          isComplete: true,
        },
      }),
      makeEntityRow({
        id: 'model-mid',
        label: 'claude-opus-5-5',
        cacheEconomics: {
          totalCalls: 50,
          simCalls: 50,
          coverageRatio: 1,
          actualCostUsd: 300,
          noCacheCostUsd: 400,
          savingsUsd: 100,
          savingsRate: 0.25,
          cacheReadTokens: 100_000,
          cacheCreationTokens: 0,
          isComplete: true,
        },
      }),
      makeEntityRow({
        id: 'model-zero',
        label: 'gpt-5-mini',
        cacheEconomics: {
          totalCalls: 10,
          simCalls: 10,
          coverageRatio: 1,
          actualCostUsd: 20,
          noCacheCostUsd: 20,
          savingsUsd: 0,
          savingsRate: 0,
          cacheReadTokens: 0,
          cacheCreationTokens: 0,
          isComplete: true,
        },
      }),
      makeEntityRow({
        id: 'model-neg',
        label: 'write-heavy-model',
        cacheEconomics: {
          totalCalls: 10,
          simCalls: 10,
          coverageRatio: 1,
          actualCostUsd: 25,
          noCacheCostUsd: 20,
          savingsUsd: -5,
          savingsRate: -0.25,
          cacheReadTokens: 0,
          cacheCreationTokens: 50_000,
          isComplete: true,
        },
      }),
    ];

    let renderer!: ReactTestRenderer;
    act(() => {
      renderer = create(<EfficiencyTab usage={makeUsage({}, rows)} onInspectEntity={vi.fn()} />);
    });

    const topCell = renderer.root.findByProps({ 'data-testid': 'efficiency-savings-cell-model-top' });
    expect(getText(topCell)).toContain('$1,000.00');
    expect(getText(topCell)).toContain('86.0%');
    expect(topCell.findByProps({ 'data-savings-tier': 'high' })).toBeDefined();
    expect(
      renderer.root.findByProps({ 'data-testid': 'efficiency-savings-bar-model-top' }).props.style.width
    ).toBe('100.0%');

    const midCell = renderer.root.findByProps({ 'data-testid': 'efficiency-savings-cell-model-mid' });
    expect(getText(midCell)).toContain('$100.00');
    expect(getText(midCell)).toContain('25.0%');
    expect(midCell.findByProps({ 'data-savings-tier': 'moderate' })).toBeDefined();
    expect(
      renderer.root.findByProps({ 'data-testid': 'efficiency-savings-bar-model-mid' }).props.style.width
    ).toBe('10.0%');

    const zeroCell = renderer.root.findByProps({ 'data-testid': 'efficiency-savings-cell-model-zero' });
    expect(getText(zeroCell)).toBe('$0.00');

    const negCell = renderer.root.findByProps({ 'data-testid': 'efficiency-savings-cell-model-neg' });
    expect(getText(negCell)).toContain('-$5.00');
    expect(negCell.findByProps({ 'data-savings-tier': 'negative' })).toBeDefined();
  });
});
