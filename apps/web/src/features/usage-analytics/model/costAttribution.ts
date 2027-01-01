import { UNAVAILABLE_COST_DISPLAY } from '@/utils/usage';
import { formatUsageUsd } from './cubePivot';

export type CostAttributionDimension = 'models' | 'providers' | 'apiKeys' | 'credentials';

export type CostAttributionStatus = 'new' | 'exited' | 'increase' | 'decrease';

export type CostAttributionUnavailableReason =
  | 'pricing_unavailable'
  | 'comparison_unavailable';

export interface ComparisonEntityTotalsLike {
  calls: number;
  priced_calls: number;
  total_tokens: number;
  cost_usd: number;
}

export interface ComparisonEntityRowLike extends ComparisonEntityTotalsLike {
  key: string;
}

export interface ComparisonEntityGroupLike {
  items: ComparisonEntityRowLike[];
  overflow?: ComparisonEntityTotalsLike | null;
}

export interface CostAttributionCurrentRow {
  key: string;
  label?: string;
  costUsdRaw: number;
  calls: number;
  pricedCalls: number;
  totalTokens: number;
}

export interface CostAttributionItem {
  key: string;
  label: string;
  previousCost: number;
  currentCost: number;
  deltaCost: number;
  deltaPct: number | null;
  previousCalls: number;
  currentCalls: number;
  deltaCalls: number;
  previousPricedCalls: number;
  currentPricedCalls: number;
  previousTotalTokens: number;
  currentTotalTokens: number;
  status: CostAttributionStatus;
  previousPriceMissing?: boolean;
  currentPriceMissing?: boolean;
  hasIncompletePricing?: boolean;
  isOther?: boolean;
  otherCount?: number;
  inCurrent?: boolean;
}

export interface CostAttributionResult {
  dimension: CostAttributionDimension;
  previousTotalCost: number;
  currentTotalCost: number;
  netDeltaCost: number;
  netDeltaPct: number | null;
  items: CostAttributionItem[];
  other: CostAttributionItem | null;
  topDriver: CostAttributionItem | null;
  partialPricing: boolean;
  unavailableReason: CostAttributionUnavailableReason | null;
  reconciliationError: number;
}

export interface ComputeCostAttributionInput {
  dimension: CostAttributionDimension;
  currentRows: ReadonlyArray<CostAttributionCurrentRow>;
  comparisonGroup?: ComparisonEntityGroupLike | null;
  currentTotalCost: number;
  previousTotalCost: number;
  pricingUnavailable?: boolean;
  comparisonPricingUnavailable?: boolean;
  partialPricing?: boolean;
  maxVisible?: number;
  labelResolver?: (key: string, currentLabel?: string) => string;
}

export const COST_ATTRIBUTION_PRECISION = 1e-6;
const MONETARY_SCALE = 1_000_000;
const COST_EPSILON = 1e-9;

const safeNumber = (value: number | null | undefined): number =>
  typeof value === 'number' && Number.isFinite(value) ? value : 0;

const toMicroUsd = (value: number | null | undefined): number =>
  Math.round(safeNumber(value) * MONETARY_SCALE);

const fromMicroUsd = (micro: number): number => micro / MONETARY_SCALE;
export function normalizeCostAttributionKey(
  dimension: CostAttributionDimension,
  rawKey: string | null | undefined
): string {
  const trimmed = String(rawKey ?? '').trim();
  if (dimension === 'providers' || dimension === 'apiKeys') {
    return trimmed.toLowerCase();
  }
  return trimmed;
}

export function formatCostAttributionUsd(value: number | null | undefined): string {
  if (value === null || value === undefined || !Number.isFinite(value)) {
    return UNAVAILABLE_COST_DISPLAY;
  }
  if (Math.abs(value) < COST_EPSILON) {
    return '$0.00';
  }
  return value < 0 ? `-${formatUsageUsd(Math.abs(value))}` : formatUsageUsd(value);
}

export function formatCostAttributionSignedUsd(value: number | null | undefined): string {
  if (value === null || value === undefined || !Number.isFinite(value)) {
    return UNAVAILABLE_COST_DISPLAY;
  }
  if (Math.abs(value) < COST_EPSILON) {
    return '$0.00';
  }
  const absFormatted = formatUsageUsd(Math.abs(value));
  return value > 0 ? `+${absFormatted}` : `-${absFormatted}`;
}

export function formatCostAttributionSignedPct(value: number | null | undefined): string {
  if (value === null || value === undefined || !Number.isFinite(value)) {
    return UNAVAILABLE_COST_DISPLAY;
  }
  if (Math.abs(value) < 0.05) {
    return '0.0%';
  }
  return `${value > 0 ? '+' : ''}${value.toFixed(1)}%`;
}

export function formatCostAttributionSignedCount(value: number): string {
  const safe = Math.round(safeNumber(value));
  if (safe === 0) return '0';
  return `${safe > 0 ? '+' : ''}${safe.toLocaleString()}`;
}

const classifyStatus = (
  previousCalls: number,
  currentCalls: number,
  deltaCost: number
): CostAttributionStatus => {
  if (previousCalls <= 0 && currentCalls > 0) {
    return 'new';
  }
  if (previousCalls > 0 && currentCalls <= 0) {
    return 'exited';
  }
  return deltaCost >= 0 ? 'increase' : 'decrease';
};

interface JoinedAccumulator {
  key: string;
  currentLabel?: string;
  inCurrent: boolean;
  inPreviousItems: boolean;
  previousCostMicro: number;
  currentCostMicro: number;
  previousCalls: number;
  currentCalls: number;
  previousPricedCalls: number;
  currentPricedCalls: number;
  previousTotalTokens: number;
  currentTotalTokens: number;
}

export function computeCostAttribution({
  dimension,
  currentRows,
  comparisonGroup,
  currentTotalCost,
  previousTotalCost,
  pricingUnavailable = false,
  comparisonPricingUnavailable = false,
  partialPricing = false,
  maxVisible = 6,
  labelResolver,
}: ComputeCostAttributionInput): CostAttributionResult {
  if (pricingUnavailable || comparisonPricingUnavailable) {
    return {
      dimension,
      previousTotalCost: 0,
      currentTotalCost: 0,
      netDeltaCost: 0,
      netDeltaPct: null,
      items: [],
      other: null,
      topDriver: null,
      partialPricing: Boolean(partialPricing),
      unavailableReason: 'pricing_unavailable',
      reconciliationError: 0,
    };
  }

  if (!comparisonGroup) {
    return {
      dimension,
      previousTotalCost: 0,
      currentTotalCost: 0,
      netDeltaCost: 0,
      netDeltaPct: null,
      items: [],
      other: null,
      topDriver: null,
      partialPricing: Boolean(partialPricing),
      unavailableReason: 'comparison_unavailable',
      reconciliationError: 0,
    };
  }

  const prevTotalMicro = toMicroUsd(previousTotalCost);
  const currTotalMicro = toMicroUsd(currentTotalCost);
  const netDeltaMicro = currTotalMicro - prevTotalMicro;
  const prevTotal = fromMicroUsd(prevTotalMicro);
  const currTotal = fromMicroUsd(currTotalMicro);
  const netDeltaCost = fromMicroUsd(netDeltaMicro);
  const netDeltaPct = prevTotalMicro > 0 ? (netDeltaMicro / prevTotalMicro) * 100 : null;

  const overflow = comparisonGroup.overflow ?? null;
  const overflowCostMicro = toMicroUsd(overflow?.cost_usd);
  const overflowCalls = safeNumber(overflow?.calls);
  const overflowPricedCalls = safeNumber(overflow?.priced_calls);
  const overflowTotalTokens = safeNumber(overflow?.total_tokens);
  const hasBackendOverflow =
    overflowCostMicro !== 0 ||
    overflowCalls > 0 ||
    overflowPricedCalls > 0 ||
    overflowTotalTokens > 0;

  let detectedPartialPricing =
    Boolean(partialPricing) || (overflowCalls > 0 && overflowPricedCalls < overflowCalls);

  const joined = new Map<string, JoinedAccumulator>();

  const ensureEntry = (key: string): JoinedAccumulator => {
    let entry = joined.get(key);
    if (!entry) {
      entry = {
        key,
        inCurrent: false,
        inPreviousItems: false,
        previousCostMicro: 0,
        currentCostMicro: 0,
        previousCalls: 0,
        currentCalls: 0,
        previousPricedCalls: 0,
        currentPricedCalls: 0,
        previousTotalTokens: 0,
        currentTotalTokens: 0,
      };
      joined.set(key, entry);
    }
    return entry;
  };

  for (const row of currentRows) {
    const key = normalizeCostAttributionKey(dimension, row.key);
    const entry = ensureEntry(key);
    entry.inCurrent = true;
    const trimmedLabel = row.label?.trim();
    if (trimmedLabel && !entry.currentLabel) {
      entry.currentLabel = trimmedLabel;
    }
    const rowCalls = safeNumber(row.calls);
    const rowPricedCalls = safeNumber(row.pricedCalls);
    if (rowCalls > 0 && rowPricedCalls < rowCalls) {
      detectedPartialPricing = true;
    }
    entry.currentCostMicro += toMicroUsd(row.costUsdRaw);
    entry.currentCalls += rowCalls;
    entry.currentPricedCalls += rowPricedCalls;
    entry.currentTotalTokens += safeNumber(row.totalTokens);
  }

  for (const row of comparisonGroup.items) {
    const key = normalizeCostAttributionKey(dimension, row.key);
    const entry = ensureEntry(key);
    entry.inPreviousItems = true;
    const rowCalls = safeNumber(row.calls);
    const rowPricedCalls = safeNumber(row.priced_calls);
    if (rowCalls > 0 && rowPricedCalls < rowCalls) {
      detectedPartialPricing = true;
    }
    entry.previousCostMicro += toMicroUsd(row.cost_usd);
    entry.previousCalls += rowCalls;
    entry.previousPricedCalls += rowPricedCalls;
    entry.previousTotalTokens += safeNumber(row.total_tokens);
  }

  const deltas: CostAttributionItem[] = [];
  const unattributedEntries: JoinedAccumulator[] = [];

  for (const entry of joined.values()) {
    const previousCoverageIncomplete =
      entry.previousCalls > 0 && entry.previousPricedCalls < entry.previousCalls;
    const currentCoverageIncomplete =
      entry.currentCalls > 0 && entry.currentPricedCalls < entry.currentCalls;

    // Fold entries that cannot be cleanly attributed as a named delta into the unattributed
    // Other residual:
    // 1. When the previous period overflowed the 200-item cap, unmatched current keys may have
    //    existed in the prior overflow tail.
    // 2. When either side has incomplete pricing coverage (0 or partial priced calls),
    //    comparing priced-only totals would fabricate a ranked spend delta / top driver.
    if (
      (hasBackendOverflow && !entry.inPreviousItems) ||
      previousCoverageIncomplete ||
      currentCoverageIncomplete
    ) {
      unattributedEntries.push(entry);
      continue;
    }

    const deltaMicro = entry.currentCostMicro - entry.previousCostMicro;
    if (deltaMicro === 0) {
      continue;
    }
    const previousCost = fromMicroUsd(entry.previousCostMicro);
    const currentCost = fromMicroUsd(entry.currentCostMicro);
    const deltaCost = fromMicroUsd(deltaMicro);
    const resolvedLabel = labelResolver?.(entry.key, entry.currentLabel)?.trim();
    const label = resolvedLabel || entry.currentLabel || entry.key || 'Unknown';
    const deltaPct =
      entry.previousCostMicro > 0 ? (deltaMicro / entry.previousCostMicro) * 100 : null;

    deltas.push({
      key: entry.key,
      label,
      previousCost,
      currentCost,
      deltaCost,
      deltaPct,
      previousCalls: entry.previousCalls,
      currentCalls: entry.currentCalls,
      deltaCalls: entry.currentCalls - entry.previousCalls,
      previousPricedCalls: entry.previousPricedCalls,
      currentPricedCalls: entry.currentPricedCalls,
      previousTotalTokens: entry.previousTotalTokens,
      currentTotalTokens: entry.currentTotalTokens,
      status: classifyStatus(entry.previousCalls, entry.currentCalls, deltaCost),
      previousPriceMissing: false,
      currentPriceMissing: false,
      inCurrent: entry.inCurrent,
    });
  }
  deltas.sort((a, b) => {
    const diff = Math.abs(toMicroUsd(b.deltaCost)) - Math.abs(toMicroUsd(a.deltaCost));
    if (diff !== 0) {
      return diff;
    }
    return a.key < b.key ? -1 : a.key > b.key ? 1 : 0;
  });

  const limit = Number.isFinite(maxVisible) ? Math.max(0, Math.floor(maxVisible)) : 6;
  const items = deltas.slice(0, limit);
  const folded = deltas.slice(limit);

  let visibleDeltaMicro = 0;
  for (const item of items) {
    visibleDeltaMicro += toMicroUsd(item.deltaCost);
  }

  const otherDeltaMicro = netDeltaMicro - visibleDeltaMicro;
  const otherDelta = fromMicroUsd(otherDeltaMicro);

  const hasIncompleteUnattributed = unattributedEntries.some(
    (entry) =>
      (entry.previousCalls > 0 && entry.previousPricedCalls < entry.previousCalls) ||
      (entry.currentCalls > 0 && entry.currentPricedCalls < entry.currentCalls)
  );

  let other: CostAttributionItem | null = null;
  if (otherDeltaMicro !== 0 || hasIncompleteUnattributed) {
    let otherPrevCostMicro = overflowCostMicro;
    let otherCurrCostMicro = 0;
    let otherPrevCalls = overflowCalls;
    let otherCurrCalls = 0;
    let otherPrevPricedCalls = overflowPricedCalls;
    let otherCurrPricedCalls = 0;
    let otherPrevTotalTokens = overflowTotalTokens;
    let otherCurrTotalTokens = 0;

    for (const row of folded) {
      otherPrevCostMicro += toMicroUsd(row.previousCost);
      otherCurrCostMicro += toMicroUsd(row.currentCost);
      otherPrevCalls += row.previousCalls;
      otherCurrCalls += row.currentCalls;
      otherPrevPricedCalls += row.previousPricedCalls;
      otherCurrPricedCalls += row.currentPricedCalls;
      otherPrevTotalTokens += row.previousTotalTokens;
      otherCurrTotalTokens += row.currentTotalTokens;
    }

    for (const entry of unattributedEntries) {
      otherPrevCostMicro += entry.previousCostMicro;
      otherCurrCostMicro += entry.currentCostMicro;
      otherPrevCalls += entry.previousCalls;
      otherCurrCalls += entry.currentCalls;
      otherPrevPricedCalls += entry.previousPricedCalls;
      otherCurrPricedCalls += entry.currentPricedCalls;
      otherPrevTotalTokens += entry.previousTotalTokens;
      otherCurrTotalTokens += entry.currentTotalTokens;
    }

    const otherPrevCost = fromMicroUsd(otherPrevCostMicro);
    const otherCurrCost = fromMicroUsd(otherCurrCostMicro);
    const otherCount =
      folded.length + unattributedEntries.length + (hasBackendOverflow ? 1 : 0);
    other = {
      key: '__other__',
      label: 'Other',
      previousCost: otherPrevCost,
      currentCost: otherCurrCost,
      deltaCost: otherDelta,
      deltaPct: otherPrevCostMicro > 0 ? (otherDeltaMicro / otherPrevCostMicro) * 100 : null,
      previousCalls: otherPrevCalls,
      currentCalls: otherCurrCalls,
      deltaCalls: otherCurrCalls - otherPrevCalls,
      previousPricedCalls: otherPrevPricedCalls,
      currentPricedCalls: otherCurrPricedCalls,
      previousTotalTokens: otherPrevTotalTokens,
      currentTotalTokens: otherCurrTotalTokens,
      status: classifyStatus(otherPrevCalls, otherCurrCalls, otherDelta),
      previousPriceMissing: otherPrevCalls > 0 && otherPrevPricedCalls === 0,
      currentPriceMissing: otherCurrCalls > 0 && otherCurrPricedCalls === 0,
      hasIncompletePricing:
        (otherPrevCalls > 0 && otherPrevPricedCalls < otherPrevCalls) ||
        (otherCurrCalls > 0 && otherCurrPricedCalls < otherCurrCalls),
      isOther: true,
      otherCount,
      inCurrent: false,
    };
  }

  const reconciledEndMicro = prevTotalMicro + visibleDeltaMicro + (other ? otherDeltaMicro : 0);
  const reconciliationError = fromMicroUsd(Math.abs(reconciledEndMicro - currTotalMicro));
  return {
    dimension,
    previousTotalCost: prevTotal,
    currentTotalCost: currTotal,
    netDeltaCost,
    netDeltaPct,
    items,
    other,
    topDriver: items[0] ?? null,
    partialPricing: detectedPartialPricing,
    unavailableReason: null,
    reconciliationError,
  };
}
