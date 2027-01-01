import { describe, expect, it } from 'vitest';
import {
  computeCostAttribution,
  formatCostAttributionSignedCount,
  formatCostAttributionSignedPct,
  formatCostAttributionSignedUsd,
  formatCostAttributionUsd,
  type ComparisonEntityGroupLike,
  type CostAttributionCurrentRow,
} from './costAttribution';

const makeCurrentRow = (
  key: string,
  costUsdRaw: number,
  calls = 10,
  overrides: Partial<CostAttributionCurrentRow> = {}
): CostAttributionCurrentRow => ({
  key,
  label: overrides.label ?? key,
  costUsdRaw,
  calls,
  pricedCalls: overrides.pricedCalls ?? calls,
  totalTokens: overrides.totalTokens ?? calls * 1000,
});

const makePrevRow = (key: string, cost_usd: number, calls = 10) => ({
  key,
  cost_usd,
  calls,
  priced_calls: calls,
  total_tokens: calls * 1000,
});

describe('computeCostAttribution', () => {
  it('reconciles the AC-08 fixture exactly (prev $10, curr $16, A +$8, B -$2 -> net +$6)', () => {
    const result = computeCostAttribution({
      dimension: 'models',
      currentRows: [makeCurrentRow('model-a', 10, 20), makeCurrentRow('model-b', 6, 12)],
      comparisonGroup: {
        items: [makePrevRow('model-a', 2, 5), makePrevRow('model-b', 8, 16)],
      },
      previousTotalCost: 10,
      currentTotalCost: 16,
    });

    expect(result.unavailableReason).toBeNull();
    expect(result.netDeltaCost).toBeCloseTo(6, 9);
    expect(result.netDeltaPct).toBeCloseTo(60, 9);
    expect(result.other).toBeNull();
    expect(result.items).toHaveLength(2);
    expect(result.items[0]).toMatchObject({
      key: 'model-a',
      previousCost: 2,
      currentCost: 10,
      deltaCost: 8,
      deltaCalls: 15,
      status: 'increase',
      inCurrent: true,
    });
    expect(result.items[0].deltaPct).toBeCloseTo(400, 9);
    expect(result.items[1]).toMatchObject({
      key: 'model-b',
      previousCost: 8,
      currentCost: 6,
      deltaCost: -2,
      deltaCalls: -4,
      status: 'decrease',
      inCurrent: true,
    });
    expect(result.items[1].deltaPct).toBeCloseTo(-25, 9);
    expect(result.topDriver?.key).toBe('model-a');
    expect(result.reconciliationError).toBeLessThan(1e-9);
    const sumDelta = result.items.reduce((acc, item) => acc + item.deltaCost, 0);
    expect(result.previousTotalCost + sumDelta + (result.other?.deltaCost ?? 0)).toBeCloseTo(
      result.currentTotalCost,
      9
    );
  });

  it('classifies new and exited entities and omits zero-delta entries', () => {
    const result = computeCostAttribution({
      dimension: 'providers',
      currentRows: [
        makeCurrentRow('OpenAI', 7, 14, { label: 'OpenAI' }),
        makeCurrentRow('steady', 5, 10, { label: 'Steady' }),
      ],
      comparisonGroup: {
        items: [makePrevRow('legacy', 4, 8), makePrevRow('steady', 5, 10)],
      },
      previousTotalCost: 9,
      currentTotalCost: 12,
    });

    expect(result.items.map((item) => [item.key, item.status, item.deltaCost, item.inCurrent])).toEqual([
      ['openai', 'new', 7, true],
      ['legacy', 'exited', -4, false],
    ]);
    expect(result.items[0].deltaPct).toBeNull();
    expect(result.items[1].deltaPct).toBeCloseTo(-100, 9);
    expect(result.other).toBeNull();
    expect(result.reconciliationError).toBeLessThan(1e-9);
  });

  it('folds entities beyond maxVisible (6) into other while keeping exact conservation', () => {
    const currentRows = [
      makeCurrentRow('m1', 20),
      makeCurrentRow('m2', 18),
      makeCurrentRow('m3', 16),
      makeCurrentRow('m4', 14),
      makeCurrentRow('m5', 12),
      makeCurrentRow('m6', 10),
      makeCurrentRow('m7', 7),
      makeCurrentRow('m8', 3),
    ];
    const comparisonGroup: ComparisonEntityGroupLike = {
      items: [
        makePrevRow('m1', 10), // +10
        makePrevRow('m2', 9), // +9
        makePrevRow('m3', 8), // +8
        makePrevRow('m4', 7), // +7
        makePrevRow('m5', 6), // +6
        makePrevRow('m6', 5), // +5
        makePrevRow('m7', 4), // +3
        makePrevRow('m8', 5), // -2
      ],
    };

    const result = computeCostAttribution({
      dimension: 'models',
      currentRows,
      comparisonGroup,
      previousTotalCost: 54,
      currentTotalCost: 100,
    });

    expect(result.items).toHaveLength(6);
    expect(result.items.map((item) => item.key)).toEqual(['m1', 'm2', 'm3', 'm4', 'm5', 'm6']);
    expect(result.other).not.toBeNull();
    expect(result.other).toMatchObject({
      key: '__other__',
      isOther: true,
      otherCount: 2,
      previousCost: 9,
      currentCost: 10,
      deltaCost: 1,
      status: 'increase',
    });
    expect(result.reconciliationError).toBeLessThan(1e-9);
    const reconciled =
      result.previousTotalCost +
      result.items.reduce((acc, item) => acc + item.deltaCost, 0) +
      (result.other?.deltaCost ?? 0);
    expect(reconciled).toBeCloseTo(result.currentTotalCost, 9);
  });

  it('folds backend comparison overflow into other and preserves exact conservation', () => {
    const result = computeCostAttribution({
      dimension: 'credentials',
      currentRows: [makeCurrentRow('cred-a', 15, 30)],
      comparisonGroup: {
        items: [makePrevRow('cred-a', 5, 10)],
        overflow: {
          calls: 25,
          priced_calls: 25,
          total_tokens: 25000,
          cost_usd: 12.5,
        },
      },
      previousTotalCost: 17.5,
      currentTotalCost: 15,
    });

    expect(result.items).toHaveLength(1);
    expect(result.items[0]).toMatchObject({
      key: 'cred-a',
      deltaCost: 10,
      status: 'increase',
    });
    expect(result.other).toMatchObject({
      key: '__other__',
      isOther: true,
      otherCount: 1,
      previousCost: 12.5,
      currentCost: 0,
      deltaCost: -12.5,
      previousCalls: 25,
      currentCalls: 0,
      deltaCalls: -25,
      status: 'exited',
    });
    expect(result.reconciliationError).toBeLessThan(1e-9);
    expect(
      result.previousTotalCost +
        result.items[0].deltaCost +
        (result.other?.deltaCost ?? 0)
    ).toBeCloseTo(result.currentTotalCost, 9);
  });

  it('returns pricing_unavailable without fabricating zero deltas', () => {
    const currentUnavailable = computeCostAttribution({
      dimension: 'models',
      currentRows: [makeCurrentRow('model-a', 10)],
      comparisonGroup: { items: [makePrevRow('model-a', 5)] },
      previousTotalCost: 5,
      currentTotalCost: 10,
      pricingUnavailable: true,
    });

    expect(currentUnavailable.unavailableReason).toBe('pricing_unavailable');
    expect(currentUnavailable.items).toEqual([]);
    expect(currentUnavailable.other).toBeNull();
    expect(currentUnavailable.topDriver).toBeNull();

    const prevUnavailable = computeCostAttribution({
      dimension: 'models',
      currentRows: [makeCurrentRow('model-a', 10)],
      comparisonGroup: { items: [makePrevRow('model-a', 5)] },
      previousTotalCost: 5,
      currentTotalCost: 10,
      comparisonPricingUnavailable: true,
    });

    expect(prevUnavailable.unavailableReason).toBe('pricing_unavailable');
    expect(prevUnavailable.items).toEqual([]);
  });

  it('returns comparison_unavailable when comparisonGroup is missing', () => {
    const result = computeCostAttribution({
      dimension: 'apiKeys',
      currentRows: [makeCurrentRow('hash-1', 12)],
      comparisonGroup: null,
      previousTotalCost: 0,
      currentTotalCost: 12,
    });

    expect(result.unavailableReason).toBe('comparison_unavailable');
    expect(result.items).toEqual([]);
    expect(result.other).toBeNull();
  });

  it('passes through partialPricing and applies labelResolver', () => {
    const result = computeCostAttribution({
      dimension: 'apiKeys',
      currentRows: [makeCurrentRow('ABC123', 8, 4, { label: 'Primary Key' })],
      comparisonGroup: { items: [makePrevRow('abc123', 3, 2)] },
      previousTotalCost: 3,
      currentTotalCost: 8,
      partialPricing: true,
      labelResolver: (key, currentLabel) => `${currentLabel ?? key} (resolved)`,
    });

    expect(result.partialPricing).toBe(true);
    expect(result.items[0]).toMatchObject({
      key: 'abc123',
      label: 'Primary Key (resolved)',
      deltaCost: 5,
    });
  });

  it('formats signed USD, percentages, and call counts without malformed signs', () => {
    expect(formatCostAttributionUsd(-2)).toBe('-$2.00');
    expect(formatCostAttributionUsd(0)).toBe('$0.00');
    expect(formatCostAttributionSignedUsd(8)).toBe('+$8.00');
    expect(formatCostAttributionSignedUsd(-2)).toBe('-$2.00');
    expect(formatCostAttributionSignedUsd(0.004)).toBe('+<$0.01');
    expect(formatCostAttributionSignedUsd(-0.004)).toBe('-<$0.01');
    expect(formatCostAttributionSignedUsd(0)).toBe('$0.00');
    expect(formatCostAttributionSignedPct(60)).toBe('+60.0%');
    expect(formatCostAttributionSignedPct(-25)).toBe('-25.0%');
    expect(formatCostAttributionSignedPct(0.01)).toBe('0.0%');
    expect(formatCostAttributionSignedCount(15)).toBe('+15');
    expect(formatCostAttributionSignedCount(-4)).toBe('-4');
    expect(formatCostAttributionSignedCount(0)).toBe('0');
  });

  it('folds unmatched current keys into Other when prior overflow exists instead of labeling them New', () => {
    const result = computeCostAttribution({
      dimension: 'models',
      currentRows: [
        makeCurrentRow('top-model', 18, 20),
        makeCurrentRow('tail-model-201', 6, 10),
      ],
      comparisonGroup: {
        items: [makePrevRow('top-model', 10, 12)],
        overflow: { calls: 8, priced_calls: 8, total_tokens: 4000, cost_usd: 4 },
      },
      previousTotalCost: 14,
      currentTotalCost: 24,
    });

    expect(result.items.map((i) => i.key)).toEqual(['top-model']);
    expect(result.items.some((i) => i.key === 'tail-model-201')).toBe(false);
    expect(result.other).not.toBeNull();
    expect(result.other?.deltaCost).toBe(2);
    expect(result.other?.previousCost).toBe(4);
    expect(result.other?.currentCost).toBe(6);
    expect(result.reconciliationError).toBe(0);
  });

  it('distinguishes traffic with missing current prices from exited entities and flags partial pricing', () => {
    const result = computeCostAttribution({
      dimension: 'models',
      currentRows: [
        makeCurrentRow('unpriced-now', 0, 15, { pricedCalls: 0 }),
        makeCurrentRow('actually-exited', 0, 0, { pricedCalls: 0 }),
      ],
      comparisonGroup: {
        items: [
          makePrevRow('unpriced-now', 5, 20),
          makePrevRow('actually-exited', 3, 10),
        ],
      },
      previousTotalCost: 8,
      currentTotalCost: 0,
    });

    const unpricedNow = result.items.find((i) => i.key === 'unpriced-now');
    const exited = result.items.find((i) => i.key === 'actually-exited');
    // Entities with traffic but 0 priced calls on one side have unknown spend (not $0)
    // and must fold into Other instead of emitting a fabricated ranked -100% decrease bar.
    expect(unpricedNow).toBeUndefined();
    expect(exited?.status).toBe('exited');
    expect(exited?.deltaCost).toBe(-3);
    expect(result.other?.deltaCost).toBe(-5);
    expect(result.other?.currentPriceMissing).toBe(true);
    expect(result.partialPricing).toBe(true);
    expect(result.reconciliationError).toBe(0);
  });

  it('excludes full-to-partial pricing coverage drops (e.g. 100/100 to 1/100) from ranked top drivers', () => {
    const result = computeCostAttribution({
      dimension: 'credentials',
      currentRows: [
        makeCurrentRow('cred-partial', 1, 100, { pricedCalls: 1 }),
        makeCurrentRow('cred-stable', 25, 25, { pricedCalls: 25 }),
      ],
      comparisonGroup: {
        items: [
          makePrevRow('cred-partial', 100, 100),
          makePrevRow('cred-stable', 20, 20),
        ],
      },
      previousTotalCost: 120,
      currentTotalCost: 26,
    });

    expect(result.items.map((i) => i.key)).toEqual(['cred-stable']);
    expect(result.topDriver?.key).toBe('cred-stable');
    expect(result.other?.deltaCost).toBe(-99);
    expect(result.other?.hasIncompletePricing).toBe(true);
    expect(result.partialPricing).toBe(true);
    expect(result.reconciliationError).toBe(0);
  });

  it('retains labeled partial-pricing residual even when excluded incomplete entities cancel to zero', () => {
    const result = computeCostAttribution({
      dimension: 'credentials',
      currentRows: [
        makeCurrentRow('cred-drop', 1, 100, { pricedCalls: 1 }),
        makeCurrentRow('cred-rise', 100, 100, { pricedCalls: 100 }),
      ],
      comparisonGroup: {
        items: [
          makePrevRow('cred-drop', 100, 100),
          { key: 'cred-rise', calls: 100, priced_calls: 1, total_tokens: 10_000, cost_usd: 1 },
        ],
      },
      previousTotalCost: 101,
      currentTotalCost: 101,
    });

    expect(result.items).toHaveLength(0);
    expect(result.topDriver).toBeNull();
    expect(result.other).not.toBeNull();
    expect(result.other?.deltaCost).toBe(0);
    expect(result.other?.hasIncompletePricing).toBe(true);
    expect(result.other?.otherCount).toBe(2);
    expect(result.partialPricing).toBe(true);
    expect(result.reconciliationError).toBe(0);
  });

  it('reconciles exact micro-dollar totals without dropping tiny non-zero residuals', () => {
    const result = computeCostAttribution({
      dimension: 'models',
      currentRows: [makeCurrentRow('model-a', 0.1, 10)],
      comparisonGroup: {
        items: [makePrevRow('model-a', 1.0, 10)],
      },
      previousTotalCost: 1.0,
      currentTotalCost: 0.100001,
    });

    expect(result.other?.deltaCost).toBe(0.000001);
    expect(result.reconciliationError).toBe(0);
  });
});
