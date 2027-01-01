import { resolveHeatmapCellStorageAndBounds } from './adapters';
import { CUBE_COL, rowEffectiveTokens } from './cubePivot';
import type {
  UsageAnalyticsRangeBounds,
  UsageHeatmapMetricKey,
  UsageHeatmapPoint,
  UsageHeatmapRangeContext,
  UsageTokenAnatomyScope,
} from './types';

export type RhythmExtendedMetricKey =
  | UsageHeatmapMetricKey
  | 'failureCount'
  | 'costPerCall'
  | 'cacheHitRate'
  | 'avgTtftMs'
  | 'avgTps'
  | 'activeSessions';

export type RhythmViewMode = 'weekdayHour' | 'dateHour';
export type RhythmCellStatus = 'active' | 'all_failed' | 'idle' | 'before_storage' | 'future';

export type RhythmHealthBand =
  | 'healthy'
  | 'degraded'
  | 'all_failed'
  | 'idle'
  | 'before_storage'
  | 'future';

export interface ZonedBucketInfo {
  year: number;
  month: number;
  day: number;
  dateKey: string;
  shortDate: string;
  weekday: number;
  hour: number;
  minute: number;
  second: number;
  tzOffset: string;
  offsetMinutes: number;
}

export interface RhythmBucketMetrics {
  calls: number;
  successCalls: number;
  failedCalls: number;
  failureRate: number;
  totalTokens: number;
  inputTokens: number;
  outputTokens: number;
  cacheReadTokens: number;
  costUsd: number | null;
  costUsdRaw: number;
  pricedCalls: number;
  costPerCall: number | null;
  cacheHitRate: number | null;
  avgLatencyMs: number | null;
  latencySamples: number;
  avgTtftMs: number | null;
  ttftSamples: number;
  avgTps: number | null;
  streamCalls: number;
  activeSessions?: number | null;
}

export interface RhythmCoaxialBucket extends RhythmBucketMetrics {
  bucketMs: number;
  bucketStartMs?: number;
  bucketEndMs: number;
  label: string;
  dateKey: string;
  shortDate: string;
  weekday: number;
  hour: number;
  tzOffset: string;
  isDstDuplicate: boolean;
  status: RhythmCellStatus;
  healthBand: RhythmHealthBand;
}

export interface RhythmDateHourCell extends RhythmBucketMetrics {
  dateIndex: number;
  hourIndex: number;
  dateKey: string;
  shortDate: string;
  hour: number;
  hourLabel: string;
  tzOffset: string;
  isDstDuplicate: boolean;
  bucketMs: number;
  bucketEndMs: number;
  status: RhythmCellStatus;
}

export interface RhythmDailyContributionCell extends RhythmBucketMetrics {
  dateKey: string;
  shortDate: string;
  weekday: number;
  weekIndex: number;
  bucketMs: number;
  bucketEndMs: number;
  status: RhythmCellStatus;
}

export interface RhythmDateGridResult {
  mode: 'dateHour' | 'dailyCalendar';
  granularity: 'hour' | 'day' | 'week';
  granularityCoarsened: boolean;
  dates: string[];
  dateLabels: string[];
  hours: string[];
  hasDstDuplicate: boolean;
  cells: RhythmDateHourCell[];
  dailyCells: RhythmDailyContributionCell[];
  weekCount: number;
  truncatedDaysCount: number;
}

export interface RhythmWeekdayHourCell extends RhythmBucketMetrics {
  weekday: number;
  hour: number;
  status: RhythmCellStatus;
  sampleSlots: number;
}

export interface RhythmComputeOptions {
  bounds: UsageAnalyticsRangeBounds | null;
  granularity: 'hour' | 'day' | 'week';
  timeZone?: string;
  nowMs?: number;
  firstStoredMs?: number | null;
  pricingUnavailable?: boolean;
  tokenScope?: UsageTokenAnatomyScope;
}

type BucketAcc = {
  calls: number;
  failedCalls: number;
  totalTokens: number;
  inputTokens: number;
  outputTokens: number;
  cacheReadTokens: number;
  costUsdRaw: number;
  pricedCalls: number;
  latencySumMs: number;
  latencySamples: number;
  ttftSumMs: number;
  ttftSamples: number;
  streamCalls: number;
  streamOutputTokens: number;
  streamDecodeMsSum: number;
};

const HOUR_MS = 3_600_000;

const WEEKDAY_SHORT_MAP: Record<string, number> = {
  Sun: 0,
  Mon: 1,
  Tue: 2,
  Wed: 3,
  Thu: 4,
  Fri: 5,
  Sat: 6,
};

export const RHYTHM_EXTENDED_METRICS: ReadonlyArray<RhythmExtendedMetricKey> = [
  'requestCount',
  'totalTokens',
  'estimatedCost',
  'failureRate',
  'failureCount',
  'costPerCall',
  'cacheHitRate',
  'avgTtftMs',
  'avgTps',
  'activeSessions',
];

export const isLegacyHeatmapMetric = (
  metric: RhythmExtendedMetricKey
): metric is UsageHeatmapMetricKey =>
  metric === 'requestCount' ||
  metric === 'totalTokens' ||
  metric === 'estimatedCost' ||
  metric === 'failureRate';

const createAcc = (): BucketAcc => ({
  calls: 0,
  failedCalls: 0,
  totalTokens: 0,
  inputTokens: 0,
  outputTokens: 0,
  cacheReadTokens: 0,
  costUsdRaw: 0,
  pricedCalls: 0,
  latencySumMs: 0,
  latencySamples: 0,
  ttftSumMs: 0,
  ttftSamples: 0,
  streamCalls: 0,
  streamOutputTokens: 0,
  streamDecodeMsSum: 0,
});

const addRowToAcc = (acc: BucketAcc, row: number[], tokenScope: UsageTokenAnatomyScope) => {
  const calls = Number(row[CUBE_COL.CALLS] ?? 0);
  if (!Number.isFinite(calls) || calls < 0) return;
  const failed = Number(row[CUBE_COL.FAILED] ?? 0) !== 0 ? calls : 0;
  acc.calls += calls;
  acc.failedCalls += failed;
  acc.totalTokens += rowEffectiveTokens(row, tokenScope);
  acc.inputTokens += Math.max(0, Number(row[CUBE_COL.INPUT_TOKENS] ?? 0));
  acc.outputTokens += Math.max(0, Number(row[CUBE_COL.OUTPUT_TOKENS] ?? 0));
  acc.cacheReadTokens += Math.max(0, Number(row[CUBE_COL.CACHE_READ_TOKENS] ?? 0));
  acc.costUsdRaw += Math.max(0, Number(row[CUBE_COL.COST_USD] ?? 0));
  acc.pricedCalls += Math.max(0, Number(row[CUBE_COL.PRICED_CALLS] ?? 0));
  acc.latencySumMs += Math.max(0, Number(row[CUBE_COL.LATENCY_SUM_MS] ?? 0));
  acc.latencySamples += Math.max(0, Number(row[CUBE_COL.LATENCY_SAMPLES] ?? 0));
  acc.ttftSumMs += Math.max(0, Number(row[CUBE_COL.TTFT_SUM_MS] ?? 0));
  acc.ttftSamples += Math.max(0, Number(row[CUBE_COL.TTFT_SAMPLES] ?? 0));
  acc.streamCalls += Math.max(0, Number(row[CUBE_COL.STREAM_CALLS] ?? 0));
  acc.streamOutputTokens += Math.max(0, Number(row[CUBE_COL.STREAM_OUTPUT_TOKENS] ?? 0));
  acc.streamDecodeMsSum += Math.max(0, Number(row[CUBE_COL.STREAM_DECODE_MS_SUM] ?? 0));
};

const finalizeMetrics = (acc: BucketAcc, pricingUnavailable: boolean): RhythmBucketMetrics => {
  const successCalls = Math.max(0, acc.calls - acc.failedCalls);
  const failureRate = acc.calls > 0 ? acc.failedCalls / acc.calls : 0;
  const costUsd = !pricingUnavailable && acc.pricedCalls > 0 ? acc.costUsdRaw : null;
  const costPerCall =
    !pricingUnavailable && acc.pricedCalls > 0 ? acc.costUsdRaw / acc.pricedCalls : null;
  const cacheHitRate = acc.inputTokens > 0 ? acc.cacheReadTokens / acc.inputTokens : null;
  const avgLatencyMs = acc.latencySamples > 0 ? acc.latencySumMs / acc.latencySamples : null;
  const avgTtftMs = acc.ttftSamples > 0 ? acc.ttftSumMs / acc.ttftSamples : null;
  const avgTps =
    acc.streamDecodeMsSum > 0 ? acc.streamOutputTokens / (acc.streamDecodeMsSum / 1000) : null;

  return {
    calls: acc.calls,
    successCalls,
    failedCalls: acc.failedCalls,
    failureRate,
    totalTokens: acc.totalTokens,
    inputTokens: acc.inputTokens,
    outputTokens: acc.outputTokens,
    cacheReadTokens: acc.cacheReadTokens,
    costUsd,
    costUsdRaw: acc.costUsdRaw,
    pricedCalls: acc.pricedCalls,
    costPerCall,
    cacheHitRate,
    avgLatencyMs,
    latencySamples: acc.latencySamples,
    avgTtftMs,
    ttftSamples: acc.ttftSamples,
    avgTps,
    streamCalls: acc.streamCalls,
  };
};

const normalizeTimeZone = (timeZone?: string): string => {
  const candidate =
    String(timeZone ?? '').trim() ||
    (typeof Intl !== 'undefined' ? Intl.DateTimeFormat().resolvedOptions().timeZone : '') ||
    'UTC';
  try {
    new Intl.DateTimeFormat('en-US', { timeZone: candidate }).format(new Date(0));
    return candidate;
  } catch {
    return 'UTC';
  }
};

const createZonedFormatter = (timeZone: string) =>
  new Intl.DateTimeFormat('en-US', {
    timeZone,
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
    weekday: 'short',
    hour: '2-digit',
    minute: '2-digit',
    second: '2-digit',
    hourCycle: 'h23',
    timeZoneName: 'shortOffset',
  });

const parseOffsetMinutes = (tzOffset: string): number => {
  const match = tzOffset.match(/^UTC([+-])(\d{1,2})(?::?(\d{2}))?$/i);
  if (!match) return 0;
  const sign = match[1] === '-' ? -1 : 1;
  const hrs = Number(match[2] ?? 0);
  const mins = Number(match[3] ?? 0);
  return sign * (hrs * 60 + mins);
};

export const resolveZonedBucketInfo = (
  bucketMs: number,
  formatter: Intl.DateTimeFormat
): ZonedBucketInfo => {
  const parts = formatter.formatToParts(new Date(bucketMs));
  let yearStr = '1970';
  let monthStr = '01';
  let dayStr = '01';
  let weekdayShort = 'Sun';
  let hourStr = '0';
  let minuteStr = '0';
  let secondStr = '0';
  let tzOffsetRaw = 'UTC';
  for (let i = 0; i < parts.length; i += 1) {
    const part = parts[i];
    switch (part.type) {
      case 'year':
        yearStr = part.value;
        break;
      case 'month':
        monthStr = part.value;
        break;
      case 'day':
        dayStr = part.value;
        break;
      case 'weekday':
        weekdayShort = part.value;
        break;
      case 'hour':
        hourStr = part.value;
        break;
      case 'minute':
        minuteStr = part.value;
        break;
      case 'second':
        secondStr = part.value;
        break;
      case 'timeZoneName':
        tzOffsetRaw = part.value;
        break;
      default:
        break;
    }
  }
  const hourRaw = Number(hourStr);
  const minuteRaw = Number(minuteStr);
  const secondRaw = Number(secondStr);
  const hour = Number.isFinite(hourRaw) ? hourRaw % 24 : 0;
  const minute = Number.isFinite(minuteRaw) ? minuteRaw : 0;
  const second = Number.isFinite(secondRaw) ? secondRaw : 0;
  const tzOffset = tzOffsetRaw.replace(/^GMT/, 'UTC') || 'UTC';
  return {
    year: Number(yearStr),
    month: Number(monthStr),
    day: Number(dayStr),
    dateKey: `${yearStr}-${monthStr}-${dayStr}`,
    shortDate: `${monthStr}-${dayStr}`,
    weekday: WEEKDAY_SHORT_MAP[weekdayShort] ?? 0,
    hour,
    minute,
    second,
    tzOffset,
    offsetMinutes: parseOffsetMinutes(tzOffset),
  };
};

const addCalendarDays = (year: number, month: number, day: number, deltaDays: number) => {
  const shifted = new Date(Date.UTC(year, month - 1, day + deltaDays));
  return {
    year: shifted.getUTCFullYear(),
    month: shifted.getUTCMonth() + 1,
    day: shifted.getUTCDate(),
  };
};

const zonedWallToUtcMs = (
  year: number,
  month: number,
  day: number,
  hour: number,
  formatter: Intl.DateTimeFormat
): number => {
  const targetUtc = Date.UTC(year, month - 1, day, hour, 0, 0);
  let guess = targetUtc;
  for (let attempt = 0; attempt < 4; attempt += 1) {
    const info = resolveZonedBucketInfo(guess, formatter);
    const renderedUtc = Date.UTC(
      info.year,
      info.month - 1,
      info.day,
      info.hour,
      info.minute,
      info.second
    );
    const diff = targetUtc - renderedUtc;
    if (diff === 0) {
      // Match Go time.Date(..., loc): on DST fall-back (60m or 30m e.g. Australia/Lord_Howe),
      // pick the earliest UTC instant that renders the same local wall-clock time.
      for (const shiftMs of [HOUR_MS, HOUR_MS / 2]) {
        const earlier = guess - shiftMs;
        const earlierInfo = resolveZonedBucketInfo(earlier, formatter);
        if (
          earlierInfo.year === year &&
          earlierInfo.month === month &&
          earlierInfo.day === day &&
          earlierInfo.hour === hour &&
          earlierInfo.minute === 0 &&
          earlierInfo.second === 0
        ) {
          return earlier;
        }
      }
      return guess;
    }
    guess += diff;
  }
  // Handle midnight DST spring-forward gaps (e.g. America/Santiago 00:00 -> 01:00)
  // matching backend `rhythmCivilDayStartMS`: find the earliest valid UTC instant on (year, month, day).
  if (hour === 0) {
    const check = resolveZonedBucketInfo(guess, formatter);
    if (check.year !== year || check.month !== month || check.day !== day) {
      for (let h = 1; h <= 4; h += 1) {
        const cand = zonedWallToUtcMs(year, month, day, h, formatter);
        const candInfo = resolveZonedBucketInfo(cand, formatter);
        if (candInfo.year === year && candInfo.month === month && candInfo.day === day) {
          return cand;
        }
      }
    }
  }
  return guess;
};

/**
 * Matches backend `cubeBucketMS` semantics in `apps/manager-server/internal/service/monitoring/cube.go`:
 * - `day`: earliest valid local instant of the civil day in `timeZone` (handles midnight DST gaps)
 * - `week`: earliest valid local instant of ISO Monday in `timeZone`
 * - `hour`: offset-preserving local hour start clamped to the active DST zone boundary
 */
export const computeLocalBucketStartMs = (
  timestampMs: number,
  granularity: 'hour' | 'day' | 'week',
  formatter: Intl.DateTimeFormat
): number => {
  const info = resolveZonedBucketInfo(timestampMs, formatter);
  if (granularity === 'day') {
    return zonedWallToUtcMs(info.year, info.month, info.day, 0, formatter);
  }
  if (granularity === 'week') {
    const isoMondayOffset = (info.weekday + 6) % 7;
    const monday = addCalendarDays(info.year, info.month, info.day, -isoMondayOffset);
    return zonedWallToUtcMs(monday.year, monday.month, monday.day, 0, formatter);
  }
  const offsetMs = info.offsetMinutes * 60_000;
  const localMs = timestampMs + offsetMs;
  const rem = ((localMs % HOUR_MS) + HOUR_MS) % HOUR_MS;
  let from = timestampMs - rem;
  // If a DST transition (e.g. 30-min Australia/Lord_Howe) occurs inside [from, timestampMs],
  // clamp to the transition instant so each offset segment keeps its own distinct bucket key.
  if (from < timestampMs && resolveZonedBucketInfo(from, formatter).offsetMinutes !== info.offsetMinutes) {
    const stepMs = 15 * 60_000;
    for (let cand = from + stepMs; cand <= timestampMs; cand += stepMs) {
      if (resolveZonedBucketInfo(cand, formatter).offsetMinutes === info.offsetMinutes) {
        from = cand;
        break;
      }
    }
  }
  return from;
};

/**
 * Computes exact exclusive bucket end timestamp in `timeZone`, preserving 23h/25h DST days,
 * 7-local-day ISO weeks, and fractional-offset / DST-split local hours.
 */
export const computeLocalBucketEndMs = (
  bucketStartMs: number,
  granularity: 'hour' | 'day' | 'week',
  formatter: Intl.DateTimeFormat,
  intervalStartMs?: number
): number => {
  if (granularity === 'hour') {
    const cursor = intervalStartMs ?? bucketStartMs;
    const startInfo = resolveZonedBucketInfo(cursor, formatter);
    const nextHourInfo = resolveZonedBucketInfo(cursor + HOUR_MS, formatter);
    // In sub-hour DST transition zones (e.g. Australia/Lord_Howe 30-min fall-back / spring-forward),
    // probe in 15-minute increments for the first timestamp whose bucket key differs.
    if (
      startInfo.minute !== 0 ||
      startInfo.offsetMinutes % 60 !== 0 ||
      nextHourInfo.offsetMinutes % 60 !== 0 ||
      startInfo.offsetMinutes !== nextHourInfo.offsetMinutes
    ) {
      const stepMs = 15 * 60_000;
      for (let cand = cursor + stepMs; cand <= cursor + HOUR_MS; cand += stepMs) {
        if (computeLocalBucketStartMs(cand, 'hour', formatter) !== bucketStartMs) {
          return cand;
        }
      }
    }
    return bucketStartMs + HOUR_MS;
  }
  const info = resolveZonedBucketInfo(bucketStartMs, formatter);
  const deltaDays = granularity === 'week' ? 7 : 1;
  const nextDate = addCalendarDays(info.year, info.month, info.day, deltaDays);
  const nextStart = zonedWallToUtcMs(nextDate.year, nextDate.month, nextDate.day, 0, formatter);
  return nextStart > bucketStartMs ? nextStart : bucketStartMs + deltaDays * 24 * HOUR_MS;
};

export const classifyRhythmCellStatus = (
  calls: number,
  failedCalls: number,
  bucketMs: number,
  bucketEndMs: number,
  nowMs: number,
  firstStoredMs: number | null
): RhythmCellStatus => {
  if (calls > 0) {
    return failedCalls >= calls ? 'all_failed' : 'active';
  }
  if (bucketMs > nowMs) {
    return 'future';
  }
  if (firstStoredMs !== null && firstStoredMs > 0 && bucketEndMs <= firstStoredMs) {
    return 'before_storage';
  }
  return 'idle';
};

const toHealthBand = (status: RhythmCellStatus, failedCalls: number): RhythmHealthBand => {
  if (status === 'future') return 'future';
  if (status === 'before_storage') return 'before_storage';
  if (status === 'idle') return 'idle';
  if (status === 'all_failed') return 'all_failed';
  return failedCalls > 0 ? 'degraded' : 'healthy';
};

export const getRhythmMetricValue = (
  metrics: RhythmBucketMetrics,
  metric: RhythmExtendedMetricKey
): number | null => {
  if (metric === 'requestCount') return metrics.calls;
  if (metric === 'totalTokens') return metrics.totalTokens;
  if (metric === 'estimatedCost') return metrics.costUsd;
  if (metric === 'failureRate') return metrics.calls > 0 ? metrics.failureRate : null;
  if (metric === 'failureCount') return metrics.failedCalls;
  if (metric === 'costPerCall') return metrics.costPerCall;
  if (metric === 'cacheHitRate') return metrics.cacheHitRate;
  if (metric === 'avgTtftMs') return metrics.avgTtftMs;
  if (metric === 'activeSessions') {
    return typeof metrics.activeSessions === 'number' && Number.isFinite(metrics.activeSessions)
      ? metrics.activeSessions
      : null;
  }
  return metrics.avgTps;
};

interface LocalTimelineSlot {
  bucketMs: number;
  intervalStartMs: number;
  intervalEndMs: number;
}

const buildLocalTimelineSlots = (
  rows: number[][],
  bounds: UsageAnalyticsRangeBounds | null,
  granularity: 'hour' | 'day' | 'week',
  formatter: Intl.DateTimeFormat
): LocalTimelineSlot[] => {
  const hasValidBounds =
    bounds !== null &&
    Number.isFinite(bounds.fromMs) &&
    Number.isFinite(bounds.toMs) &&
    bounds.fromMs < bounds.toMs;

  const slotMap = new Map<number, LocalTimelineSlot>();
  if (hasValidBounds && bounds) {
    // Generous safety cap (>13 months of hourly buckets / >19 years of weekly buckets)
    // so full-window KPI & highlight aggregation never drops real Cube rows;
    // display-only 31-day capping happens strictly in computeRhythmDateGrid.
    const maxSlots = granularity === 'hour' ? 10000 : 1000;
    const firstKey = computeLocalBucketStartMs(bounds.fromMs, granularity, formatter);
    const fillFrom = (startCursor: number, budget: number): number => {
      let cursor = startCursor;
      for (let guard = 0; cursor < bounds.toMs && guard < budget; guard += 1) {
        const bucketKey = computeLocalBucketStartMs(cursor, granularity, formatter);
        const intervalEndMs = computeLocalBucketEndMs(bucketKey, granularity, formatter, cursor);
        if (!slotMap.has(bucketKey)) {
          slotMap.set(bucketKey, {
            bucketMs: bucketKey,
            intervalStartMs: cursor,
            intervalEndMs,
          });
        }
        if (intervalEndMs <= cursor) break;
        cursor = intervalEndMs;
      }
      return cursor;
    };
    const reachedMs = fillFrom(firstKey, maxSlots);
    // If an extreme multi-year hourly range exceeds maxSlots, still populate the latest 32-day tail
    // up to bounds.toMs so sparse unaligned final dates are preserved in the Date×Hour display cap.
    if (reachedMs < bounds.toMs && granularity === 'hour') {
      const tailStart = computeLocalBucketStartMs(
        Math.max(bounds.fromMs, bounds.toMs - 32 * 24 * HOUR_MS),
        granularity,
        formatter
      );
      fillFrom(tailStart, 900);
    }
    for (const row of rows) {
      const ms = Number(row[CUBE_COL.BUCKET_MS] ?? 0);
      if (Number.isFinite(ms) && ms >= firstKey && ms < bounds.toMs && !slotMap.has(ms)) {
        slotMap.set(ms, {
          bucketMs: ms,
          intervalStartMs: ms,
          intervalEndMs: computeLocalBucketEndMs(ms, granularity, formatter, ms),
        });
      }
    }
  } else {
    for (const row of rows) {
      const ms = Number(row[CUBE_COL.BUCKET_MS] ?? 0);
      if (Number.isFinite(ms) && ms > 0 && !slotMap.has(ms)) {
        slotMap.set(ms, {
          bucketMs: ms,
          intervalStartMs: ms,
          intervalEndMs: computeLocalBucketEndMs(ms, granularity, formatter, ms),
        });
      }
    }
  }

  return Array.from(slotMap.values()).sort(
    (a, b) => a.intervalStartMs - b.intervalStartMs || a.bucketMs - b.bucketMs
  );
};
export function computeRhythmCoaxialTimeline(
  rows: number[][],
  options: RhythmComputeOptions
): RhythmCoaxialBucket[] {
  const timeZone = normalizeTimeZone(options.timeZone);
  const formatter = createZonedFormatter(timeZone);
  const tokenScope = options.tokenScope ?? 'all';
  const pricingUnavailable = Boolean(options.pricingUnavailable);
  const nowMs = options.nowMs ?? Date.now();
  const firstStoredMs = options.firstStoredMs ?? null;

  const slots = buildLocalTimelineSlots(rows, options.bounds, options.granularity, formatter);
  const allowedBuckets = new Set<number>(slots.map((s) => s.bucketMs));

  const byBucket = new Map<number, BucketAcc>();
  for (const row of rows) {
    const ms = Number(row[CUBE_COL.BUCKET_MS] ?? 0);
    if (!Number.isFinite(ms) || ms <= 0) continue;
    if (allowedBuckets.size > 0 && !allowedBuckets.has(ms)) continue;
    let acc = byBucket.get(ms);
    if (!acc) {
      acc = createAcc();
      byBucket.set(ms, acc);
    }
    addRowToAcc(acc, row, tokenScope);
  }

  const zonedList = slots.map((slot) => ({
    slot,
    info: resolveZonedBucketInfo(slot.intervalStartMs, formatter),
  }));

  // Detect DST fall-back duplicate local (dateKey, hour) pairs
  const dateHourCounts = new Map<string, number>();
  if (options.granularity === 'hour') {
    for (const item of zonedList) {
      const k = `${item.info.dateKey}#${item.info.hour}`;
      dateHourCounts.set(k, (dateHourCounts.get(k) ?? 0) + 1);
    }
  }

  return zonedList.map(({ slot, info }) => {
    const { bucketMs: ms, intervalStartMs, intervalEndMs: bucketEndMs } = slot;
    const acc = byBucket.get(ms) ?? createAcc();
    const metrics = finalizeMetrics(acc, pricingUnavailable);
    const status = classifyRhythmCellStatus(
      metrics.calls,
      metrics.failedCalls,
      intervalStartMs,
      bucketEndMs,
      nowMs,
      firstStoredMs
    );
    const isDstDuplicate =
      options.granularity === 'hour' &&
      (dateHourCounts.get(`${info.dateKey}#${info.hour}`) ?? 0) > 1;
    const hh = String(info.hour).padStart(2, '0');
    const label =
      options.granularity === 'hour'
        ? isDstDuplicate
          ? `${info.shortDate} ${hh}:00 (${info.tzOffset})`
          : `${info.shortDate} ${hh}:00`
        : info.shortDate;

    return {
      ...metrics,
      bucketMs: ms,
      bucketStartMs: intervalStartMs,
      bucketEndMs,
      label,
      dateKey: info.dateKey,
      shortDate: info.shortDate,
      weekday: info.weekday,
      hour: info.hour,
      tzOffset: info.tzOffset,
      isDstDuplicate,
      status,
      healthBand: toHealthBand(status, metrics.failedCalls),
    };
  });
}

export function computeRhythmDateGrid(
  rows: number[][],
  options: RhythmComputeOptions
): RhythmDateGridResult {
  return computeRhythmDateGridFromCoaxial(computeRhythmCoaxialTimeline(rows, options), options);
}

export function computeRhythmDateGridFromCoaxial(
  coaxial: RhythmCoaxialBucket[],
  options: RhythmComputeOptions
): RhythmDateGridResult {
  const baseHours = Array.from({ length: 24 }, (_, h) => `${String(h).padStart(2, '0')}:00`);

  if (options.granularity !== 'hour') {
    const dailyCells: RhythmDailyContributionCell[] = [];
    let weekIndex = 0;
    let prevWeekday = -1;
    for (const b of coaxial) {
      if (prevWeekday !== -1 && b.weekday <= prevWeekday) {
        weekIndex += 1;
      }
      prevWeekday = b.weekday;
      dailyCells.push({
        calls: b.calls,
        successCalls: b.successCalls,
        failedCalls: b.failedCalls,
        failureRate: b.failureRate,
        totalTokens: b.totalTokens,
        inputTokens: b.inputTokens,
        outputTokens: b.outputTokens,
        cacheReadTokens: b.cacheReadTokens,
        costUsd: b.costUsd,
        costUsdRaw: b.costUsdRaw,
        pricedCalls: b.pricedCalls,
        costPerCall: b.costPerCall,
        cacheHitRate: b.cacheHitRate,
        avgLatencyMs: b.avgLatencyMs,
        latencySamples: b.latencySamples,
        avgTtftMs: b.avgTtftMs,
        ttftSamples: b.ttftSamples,
        avgTps: b.avgTps,
        streamCalls: b.streamCalls,
        dateKey: b.dateKey,
        shortDate: b.shortDate,
        weekday: b.weekday,
        weekIndex,
        bucketMs: b.bucketMs,
        bucketEndMs: b.bucketEndMs,
        status: b.status,
      });
    }

    return {
      mode: 'dailyCalendar',
      granularity: options.granularity,
      granularityCoarsened: true,
      dates: dailyCells.map((c) => c.dateKey),
      dateLabels: dailyCells.map((c) => c.shortDate),
      hours: baseHours,
      hasDstDuplicate: false,
      cells: [],
      dailyCells,
      weekCount: dailyCells.length > 0 ? weekIndex + 1 : 0,
      truncatedDaysCount: 0,
    };
  }

  const dateOrder: string[] = [];
  const dateIndexMap = new Map<string, number>();
  const dateShortMap = new Map<string, string>();

  // Track which local hours have a DST fall-back duplicate in the visible range
  const dstDuplicateOffsetsByHour = new Map<number, string[]>();
  const seenDateHourOrd = new Map<string, number>();
  const bucketOrdinal = new Map<number, number>();

  for (const b of coaxial) {
    if (!dateIndexMap.has(b.dateKey)) {
      dateIndexMap.set(b.dateKey, dateOrder.length);
      dateOrder.push(b.dateKey);
      dateShortMap.set(b.dateKey, b.shortDate);
    }
    const dhKey = `${b.dateKey}#${b.hour}`;
    const ord = seenDateHourOrd.get(dhKey) ?? 0;
    seenDateHourOrd.set(dhKey, ord + 1);
    bucketOrdinal.set(b.bucketMs, ord);
    if (b.isDstDuplicate) {
      const list = dstDuplicateOffsetsByHour.get(b.hour) ?? [];
      if (!list.includes(b.tzOffset)) list.push(b.tzOffset);
      dstDuplicateOffsetsByHour.set(b.hour, list);
    }
  }

  const maxDates = 31;
  const visibleDates = dateOrder.length > maxDates ? dateOrder.slice(-maxDates) : dateOrder;
  const visibleDateIndex = new Map<string, number>(visibleDates.map((d, idx) => [d, idx]));

  // Build dynamic hour X-axis columns so repeated DST fall-back hours receive distinct coordinates
  const hours: string[] = [];
  const hourColumnIndexMap = new Map<string, number>();
  let hasDstDuplicate = false;

  for (let h = 0; h < 24; h += 1) {
    const hh = String(h).padStart(2, '0');
    const dupOffsets = dstDuplicateOffsetsByHour.get(h);
    if (dupOffsets && dupOffsets.length > 1) {
      hasDstDuplicate = true;
      const idx0 = hours.length;
      hourColumnIndexMap.set(`${h}#0`, idx0);
      hourColumnIndexMap.set(`${h}@${dupOffsets[0]}`, idx0);
      hours.push(`${hh}:00 (${dupOffsets[0]})`);
      const idx1 = hours.length;
      hourColumnIndexMap.set(`${h}#1`, idx1);
      hourColumnIndexMap.set(`${h}@${dupOffsets[1]}`, idx1);
      hours.push(`${hh}:00 (${dupOffsets[1]})`);
    } else {
      hourColumnIndexMap.set(`${h}#0`, hours.length);
      hours.push(`${hh}:00`);
    }
  }

  const cells: RhythmDateHourCell[] = [];
  for (const b of coaxial) {
    const dateIndex = visibleDateIndex.get(b.dateKey);
    if (dateIndex === undefined) continue;
    const ord = bucketOrdinal.get(b.bucketMs) ?? 0;
    const hourIndex =
      hourColumnIndexMap.get(`${b.hour}@${b.tzOffset}`) ??
      hourColumnIndexMap.get(`${b.hour}#${ord}`) ??
      hourColumnIndexMap.get(`${b.hour}#0`) ??
      b.hour;
    const hh = String(b.hour).padStart(2, '0');
    cells.push({
      calls: b.calls,
      successCalls: b.successCalls,
      failedCalls: b.failedCalls,
      failureRate: b.failureRate,
      totalTokens: b.totalTokens,
      inputTokens: b.inputTokens,
      outputTokens: b.outputTokens,
      cacheReadTokens: b.cacheReadTokens,
      costUsd: b.costUsd,
      costUsdRaw: b.costUsdRaw,
      pricedCalls: b.pricedCalls,
      costPerCall: b.costPerCall,
      cacheHitRate: b.cacheHitRate,
      avgLatencyMs: b.avgLatencyMs,
      latencySamples: b.latencySamples,
      avgTtftMs: b.avgTtftMs,
      ttftSamples: b.ttftSamples,
      avgTps: b.avgTps,
      streamCalls: b.streamCalls,
      dateIndex,
      hourIndex,
      dateKey: b.dateKey,
      shortDate: b.shortDate,
      hour: b.hour,
      hourLabel: b.isDstDuplicate ? `${hh}:00 (${b.tzOffset})` : `${hh}:00`,
      tzOffset: b.tzOffset,
      isDstDuplicate: b.isDstDuplicate,
      bucketMs: b.bucketMs,
      bucketEndMs: b.bucketEndMs,
      status: b.status,
    });
  }

  return {
    mode: 'dateHour',
    granularity: 'hour',
    granularityCoarsened: false,
    dates: visibleDates,
    dateLabels: visibleDates.map((d) => dateShortMap.get(d) ?? d.slice(5)),
    hours,
    hasDstDuplicate,
    cells,
    dailyCells: [],
    weekCount: 0,
    truncatedDaysCount:
      dateOrder.length > maxDates ||
      (options.bounds !== null &&
        Number.isFinite(options.bounds.fromMs) &&
        Number.isFinite(options.bounds.toMs) &&
        options.bounds.toMs - options.bounds.fromMs > visibleDates.length * 24 * HOUR_MS)
        ? Math.max(
            dateOrder.length - visibleDates.length,
            options.bounds
              ? Math.max(
                  0,
                  Math.ceil((options.bounds.toMs - options.bounds.fromMs) / (24 * HOUR_MS)) -
                    visibleDates.length
                )
              : 0
          )
        : 0,
  };
}

export function computeRhythmWeekdayHourExtended(
  rows: number[][],
  options: RhythmComputeOptions
): RhythmWeekdayHourCell[] {
  // Hourly weekday×hour grid requires hourly Cube buckets; never project daily/weekly totals onto 00:00.
  if (options.granularity !== 'hour') {
    return [];
  }
  return computeRhythmWeekdayHourFromCoaxial(
    rows,
    computeRhythmCoaxialTimeline(rows, options),
    options
  );
}

export function computeRhythmWeekdayHourFromCoaxial(
  rows: number[][],
  coaxial: RhythmCoaxialBucket[],
  options: RhythmComputeOptions
): RhythmWeekdayHourCell[] {
  if (options.granularity !== 'hour') {
    return [];
  }
  const pricingUnavailable = Boolean(options.pricingUnavailable);
  const tokenScope = options.tokenScope ?? 'all';
  // Reuse the shared resolved bucket contract (bucketMs -> resolved weekday/hour from event interval start)
  // so sub-hour DST spring-forward keys (e.g. Lord Howe 15:00Z -> [15:30Z, 16:00Z) = 02:xx) map consistently
  // across coaxial, date×hour, and weekday×hour views.
  const slotByBucketKey = new Map<number, RhythmCoaxialBucket>(
    coaxial.map((b) => [b.bucketMs, b])
  );

  const slotAcc = new Map<
    string,
    {
      weekday: number;
      hour: number;
      acc: BucketAcc;
      sampleSlots: number;
      hasObservedSlot: boolean;
      allFuture: boolean;
      allBeforeStorage: boolean;
    }
  >();

  for (const b of coaxial) {
    const key = `${b.weekday}-${b.hour}`;
    let entry = slotAcc.get(key);
    if (!entry) {
      entry = {
        weekday: b.weekday,
        hour: b.hour,
        acc: createAcc(),
        sampleSlots: 0,
        hasObservedSlot: false,
        allFuture: true,
        allBeforeStorage: true,
      };
      slotAcc.set(key, entry);
    }
    entry.sampleSlots += 1;
    if (b.status !== 'future') entry.allFuture = false;
    if (b.status !== 'before_storage') entry.allBeforeStorage = false;
    if (b.status === 'active' || b.status === 'all_failed' || b.status === 'idle') {
      entry.hasObservedSlot = true;
    }
  }

  for (const row of rows) {
    const ms = Number(row[CUBE_COL.BUCKET_MS] ?? 0);
    if (!Number.isFinite(ms) || ms <= 0) continue;
    const resolvedSlot = slotByBucketKey.get(ms);
    if (!resolvedSlot) continue;
    const key = `${resolvedSlot.weekday}-${resolvedSlot.hour}`;
    const entry = slotAcc.get(key);
    if (!entry) continue;
    addRowToAcc(entry.acc, row, tokenScope);
  }
  const out: RhythmWeekdayHourCell[] = [];
  for (const entry of slotAcc.values()) {
    const metrics = finalizeMetrics(entry.acc, pricingUnavailable);
    let status: RhythmCellStatus;
    if (metrics.calls > 0) {
      status = metrics.failedCalls >= metrics.calls ? 'all_failed' : 'active';
    } else if (entry.allFuture && !entry.hasObservedSlot) {
      status = 'future';
    } else if (entry.allBeforeStorage && !entry.hasObservedSlot) {
      status = 'before_storage';
    } else {
      status = 'idle';
    }
    out.push({
      ...metrics,
      weekday: entry.weekday,
      hour: entry.hour,
      status,
      sampleSlots: entry.sampleSlots,
    });
  }

  return out.sort((a, b) => a.weekday - b.weekday || a.hour - b.hour);
}

export interface RhythmSummaryMetrics {
  totalCalls: number;
  totalTokens: number;
  totalFailedCalls: number;
  totalCostUsd: number | null;
  overallSuccessRate: number | null;
  activeBucketCount: number;
  observedBucketCount: number;
  idleBucketCount: number;
  avgCallsPerActiveBucket: number;
  peakCallsBucket: RhythmCoaxialBucket | null;
  peakCallsSharePct: number;
  peakSpendBucket: RhythmCoaxialBucket | null;
  peakSpendSharePct: number;
  peakTokensBucket: RhythmCoaxialBucket | null;
  peakTokensSharePct: number;
  degradedBucketCount: number;
  allFailedBucketCount: number;
  worstFailureBucket: RhythmCoaxialBucket | null;
  callsSparkline: Array<number | null>;
  tokensSparkline: Array<number | null>;
}

export function computeRhythmSummaryMetrics(
  buckets: ReadonlyArray<RhythmCoaxialBucket>,
  pricingUnavailable = false
): RhythmSummaryMetrics {
  let totalCalls = 0;
  let totalTokens = 0;
  let totalFailedCalls = 0;
  let totalCostRaw = 0;
  let totalPricedCalls = 0;
  let activeBucketCount = 0;
  let observedBucketCount = 0;
  let idleBucketCount = 0;
  let degradedBucketCount = 0;
  let allFailedBucketCount = 0;

  let peakCallsBucket: RhythmCoaxialBucket | null = null;
  let peakSpendBucket: RhythmCoaxialBucket | null = null;
  let peakTokensBucket: RhythmCoaxialBucket | null = null;
  let worstFailureBucket: RhythmCoaxialBucket | null = null;

  const callsSparkline: Array<number | null> = [];
  const tokensSparkline: Array<number | null> = [];

  for (const b of buckets) {
    const isUnobserved = b.status === 'future' || b.status === 'before_storage';
    if (!isUnobserved) {
      observedBucketCount += 1;
    }
    callsSparkline.push(isUnobserved ? null : b.calls);
    tokensSparkline.push(isUnobserved ? null : b.totalTokens);

    if (b.calls === 0) {
      if (b.status === 'idle') idleBucketCount += 1;
      continue;
    }

    activeBucketCount += 1;
    totalCalls += b.calls;
    totalTokens += b.totalTokens;
    totalFailedCalls += b.failedCalls;
    totalCostRaw += b.costUsdRaw;
    totalPricedCalls += b.pricedCalls;

    if (b.healthBand === 'degraded') degradedBucketCount += 1;
    if (b.healthBand === 'all_failed') allFailedBucketCount += 1;

    if (!peakCallsBucket || b.calls > peakCallsBucket.calls) {
      peakCallsBucket = b;
    }
    if (!peakTokensBucket || b.totalTokens > peakTokensBucket.totalTokens) {
      peakTokensBucket = b;
    }
    if (
      !pricingUnavailable &&
      b.costUsd !== null &&
      b.costUsd > 0 &&
      (!peakSpendBucket || b.costUsd > (peakSpendBucket.costUsd ?? 0))
    ) {
      peakSpendBucket = b;
    }
    if (
      b.failedCalls > 0 &&
      (!worstFailureBucket ||
        b.failureRate > worstFailureBucket.failureRate ||
        (b.failureRate === worstFailureBucket.failureRate &&
          b.failedCalls > worstFailureBucket.failedCalls))
    ) {
      worstFailureBucket = b;
    }
  }

  const totalCostUsd = !pricingUnavailable && totalPricedCalls > 0 ? totalCostRaw : null;
  const overallSuccessRate =
    totalCalls > 0 ? Math.max(0, Math.min(100, ((totalCalls - totalFailedCalls) / totalCalls) * 100)) : null;

  return {
    totalCalls,
    totalTokens,
    totalFailedCalls,
    totalCostUsd,
    overallSuccessRate,
    activeBucketCount,
    observedBucketCount,
    idleBucketCount,
    avgCallsPerActiveBucket: activeBucketCount > 0 ? totalCalls / activeBucketCount : 0,
    peakCallsBucket,
    peakCallsSharePct:
      peakCallsBucket && totalCalls > 0 ? (peakCallsBucket.calls / totalCalls) * 100 : 0,
    peakSpendBucket,
    peakSpendSharePct:
      peakSpendBucket && peakSpendBucket.costUsd !== null && totalCostRaw > 0
        ? (peakSpendBucket.costUsd / totalCostRaw) * 100
        : 0,
    peakTokensBucket,
    peakTokensSharePct:
      peakTokensBucket && totalTokens > 0 ? (peakTokensBucket.totalTokens / totalTokens) * 100 : 0,
    degradedBucketCount,
    allFailedBucketCount,
    worstFailureBucket,
    callsSparkline,
    tokensSparkline,
  };
}

export interface RhythmCubeHighlightItem {
  bucketMs: number;
  label: string;
  weekday: number;
  calls: number;
  failedCalls: number;
  failureRate: number;
  totalTokens: number;
  costUsd: number | null;
  costPerCall: number | null;
  avgTtftMs: number | null;
  avgTps: number | null;
  cacheHitRate: number | null;
  value: number;
  sharePct: number;
}

export interface RhythmCubeHighlights {
  requestPeaks: RhythmCubeHighlightItem[];
  spendPeaks: RhythmCubeHighlightItem[];
  spendBasis: 'cost' | 'tokens';
  failureRisks: RhythmCubeHighlightItem[];
}

export function computeRhythmHighlightsFromCube(
  buckets: ReadonlyArray<RhythmCoaxialBucket>,
  pricingUnavailable = false
): RhythmCubeHighlights {
  const active = buckets.filter((b) => b.calls > 0);
  const totalCalls = active.reduce((sum, b) => sum + b.calls, 0);
  const totalCost = active.reduce((sum, b) => sum + (b.costUsd ?? 0), 0);
  const totalTokens = active.reduce((sum, b) => sum + b.totalTokens, 0);
  const useCost = !pricingUnavailable && totalCost > 0;

  const topReqBuckets = [...active]
    .sort((a, b) => b.calls - a.calls || b.totalTokens - a.totalTokens)
    .slice(0, 5);

  const topSpendBuckets = useCost
    ? [...active]
        .filter((b) => b.costUsd !== null && b.costUsd > 0)
        .sort((a, b) => (b.costUsd ?? 0) - (a.costUsd ?? 0) || b.calls - a.calls)
        .slice(0, 5)
    : [...active]
        .filter((b) => b.totalTokens > 0)
        .sort((a, b) => b.totalTokens - a.totalTokens || b.calls - a.calls)
        .slice(0, 5);

  const topFailureBuckets = [...active]
    .filter((b) => b.failedCalls > 0)
    .sort((a, b) => b.failureRate - a.failureRate || b.failedCalls - a.failedCalls)
    .slice(0, 5);

  const toItem = (
    b: RhythmCoaxialBucket,
    value: number,
    sharePct: number
  ): RhythmCubeHighlightItem => ({
    bucketMs: b.bucketMs,
    label: b.label,
    weekday: b.weekday,
    calls: b.calls,
    failedCalls: b.failedCalls,
    failureRate: b.failureRate,
    totalTokens: b.totalTokens,
    costUsd: pricingUnavailable ? null : b.costUsd,
    costPerCall: pricingUnavailable ? null : b.costPerCall,
    avgTtftMs: b.avgTtftMs,
    avgTps: b.avgTps,
    cacheHitRate: b.cacheHitRate,
    value,
    sharePct,
  });
  const requestPeaks = topReqBuckets.map((b) =>
    toItem(b, b.calls, totalCalls > 0 ? (b.calls / totalCalls) * 100 : 0)
  );

  const spendPeaks = useCost
    ? topSpendBuckets.map((b) =>
        toItem(b, b.costUsd ?? 0, totalCost > 0 ? ((b.costUsd ?? 0) / totalCost) * 100 : 0)
      )
    : topSpendBuckets.map((b) =>
        toItem(b, b.totalTokens, totalTokens > 0 ? (b.totalTokens / totalTokens) * 100 : 0)
      );

  const failureRisks = topFailureBuckets.map((b) => toItem(b, b.failureRate, b.failureRate * 100));

  return {
    requestPeaks,
    spendPeaks,
    spendBasis: useCost ? 'cost' : 'tokens',
    failureRisks,
  };
}

export function computeRhythmHighlightsForMetric(
  buckets: ReadonlyArray<RhythmCoaxialBucket>,
  metric: RhythmExtendedMetricKey,
  pricingUnavailable = false
): RhythmCubeHighlightItem[] {
  const active = buckets.filter((b) => b.calls > 0);
  if (active.length === 0) return [];

  const totalCalls = active.reduce((sum, b) => sum + b.calls, 0);
  const totalTokens = active.reduce((sum, b) => sum + b.totalTokens, 0);
  const totalCost = active.reduce((sum, b) => sum + (b.costUsd ?? 0), 0);
  const totalFailed = active.reduce((sum, b) => sum + b.failedCalls, 0);

  const readMetric = (b: RhythmCoaxialBucket): number | null => {
    switch (metric) {
      case 'requestCount':
        return b.calls;
      case 'totalTokens':
        return b.totalTokens > 0 ? b.totalTokens : null;
      case 'estimatedCost':
        return !pricingUnavailable && b.costUsd !== null && b.costUsd > 0 ? b.costUsd : null;
      case 'costPerCall':
        return !pricingUnavailable && b.costPerCall !== null && b.costPerCall > 0
          ? b.costPerCall
          : null;
      case 'failureRate':
        return b.failedCalls > 0 ? b.failureRate : null;
      case 'failureCount':
        return b.failedCalls > 0 ? b.failedCalls : null;
      case 'cacheHitRate':
        return b.cacheHitRate !== null ? b.cacheHitRate : null;
      case 'avgTtftMs':
        return b.avgTtftMs !== null && Number.isFinite(b.avgTtftMs) ? b.avgTtftMs : null;
      case 'avgTps':
        return b.avgTps !== null && Number.isFinite(b.avgTps) ? b.avgTps : null;
      case 'activeSessions':
        return typeof b.activeSessions === 'number' && b.activeSessions > 0
          ? b.activeSessions
          : null;
      default:
        return b.calls;
    }
  };

  const candidates = active
    .map((b) => ({ bucket: b, value: readMetric(b) }))
    .filter((entry): entry is { bucket: RhythmCoaxialBucket; value: number } => entry.value !== null)
    .sort(
      (a, b) =>
        b.value - a.value ||
        b.bucket.calls - a.bucket.calls ||
        b.bucket.totalTokens - a.bucket.totalTokens
    )
    .slice(0, 5);

  return candidates.map(({ bucket: b, value }) => {
    let sharePct = 0;
    if (metric === 'requestCount') {
      sharePct = totalCalls > 0 ? (b.calls / totalCalls) * 100 : 0;
    } else if (metric === 'totalTokens') {
      sharePct = totalTokens > 0 ? (b.totalTokens / totalTokens) * 100 : 0;
    } else if (metric === 'estimatedCost') {
      sharePct = totalCost > 0 ? (value / totalCost) * 100 : 0;
    } else if (metric === 'failureCount') {
      sharePct = totalFailed > 0 ? (b.failedCalls / totalFailed) * 100 : 0;
    } else if (metric === 'failureRate') {
      sharePct = b.failureRate * 100;
    }

    return {
      bucketMs: b.bucketMs,
      label: b.label,
      weekday: b.weekday,
      calls: b.calls,
      failedCalls: b.failedCalls,
      failureRate: b.failureRate,
      totalTokens: b.totalTokens,
      costUsd: pricingUnavailable ? null : b.costUsd,
      costPerCall: pricingUnavailable ? null : b.costPerCall,
      avgTtftMs: b.avgTtftMs,
      avgTps: b.avgTps,
      cacheHitRate: b.cacheHitRate,
      value,
      sharePct,
    };
  });
}

export interface RhythmBucketContributor {
  name: string;
  calls: number;
  failedCalls: number;
  totalTokens: number;
  costUsd: number | null;
  sharePct: number;
}

export interface RhythmBucketContributors {
  models: RhythmBucketContributor[];
  providers: RhythmBucketContributor[];
}

export function computeRhythmBucketContributors(
  rows: ReadonlyArray<number[]>,
  bucketMs: number,
  dims: { models?: string[]; providers?: string[] } | undefined,
  pricingUnavailable = false,
  tokenScope: UsageTokenAnatomyScope = 'all'
): RhythmBucketContributors {
  const modelMap = new Map<
    string,
    { calls: number; failedCalls: number; tokens: number; cost: number; pricedCalls: number }
  >();
  const providerMap = new Map<
    string,
    { calls: number; failedCalls: number; tokens: number; cost: number; pricedCalls: number }
  >();
  let totalCalls = 0;

  const addTo = (
    map: Map<
      string,
      { calls: number; failedCalls: number; tokens: number; cost: number; pricedCalls: number }
    >,
    name: string,
    calls: number,
    failedCalls: number,
    tokens: number,
    cost: number,
    pricedCalls: number
  ) => {
    const prev = map.get(name);
    if (prev) {
      prev.calls += calls;
      prev.failedCalls += failedCalls;
      prev.tokens += tokens;
      prev.cost += cost;
      prev.pricedCalls += pricedCalls;
    } else {
      map.set(name, { calls, failedCalls, tokens, cost, pricedCalls });
    }
  };

  for (const row of rows) {
    if ((row[CUBE_COL.BUCKET_MS] ?? 0) !== bucketMs) continue;
    const calls = row[CUBE_COL.CALLS] ?? 0;
    if (calls <= 0) continue;
    const failedCalls = (row[CUBE_COL.FAILED] ?? 0) !== 0 ? calls : 0;
    const tokens = rowEffectiveTokens(row, tokenScope);
    const cost = row[CUBE_COL.COST_USD] ?? 0;
    const pricedCalls = row[CUBE_COL.PRICED_CALLS] ?? 0;
    totalCalls += calls;

    const modelIdx = row[CUBE_COL.MODEL_IDX] ?? -1;
    const modelName = (modelIdx >= 0 ? dims?.models?.[modelIdx] : '') || 'unknown';
    const providerIdx = row[CUBE_COL.PROVIDER_IDX] ?? -1;
    const providerName = (providerIdx >= 0 ? dims?.providers?.[providerIdx] : '') || 'unknown';
    addTo(modelMap, modelName, calls, failedCalls, tokens, cost, pricedCalls);
    addTo(providerMap, providerName, calls, failedCalls, tokens, cost, pricedCalls);
  }

  const finalize = (
    map: Map<
      string,
      { calls: number; failedCalls: number; tokens: number; cost: number; pricedCalls: number }
    >
  ): RhythmBucketContributor[] =>
    Array.from(map.entries())
      .map(([name, acc]) => ({
        name,
        calls: acc.calls,
        failedCalls: acc.failedCalls,
        totalTokens: acc.tokens,
        costUsd: !pricingUnavailable && acc.pricedCalls > 0 ? acc.cost : null,
        sharePct: totalCalls > 0 ? (acc.calls / totalCalls) * 100 : 0,
      }))
      .sort((a, b) => b.calls - a.calls || b.totalTokens - a.totalTokens)
      .slice(0, 5);

  return {
    models: finalize(modelMap),
    providers: finalize(providerMap),
  };
}

export interface RhythmSessionCoverageLike {
  is_truncated_by_retention?: boolean;
  is_incomplete?: boolean;
  retention_start_ms?: number | null;
}

function resolveBucketActiveSessions(
  bucketMs: number,
  status: RhythmCellStatus,
  sessionCounts: ReadonlyMap<number, number>,
  coverage?: RhythmSessionCoverageLike | null
): number | null {
  const observed = sessionCounts.get(bucketMs);
  if (typeof observed === 'number') return observed;
  if (status === 'future' || status === 'before_storage') return null;
  // When raw retention truncation or incompleteness exists, absent buckets may reflect
  // interior archive gaps rather than true zero activity; keep them unknown (null).
  if (coverage?.is_incomplete || coverage?.is_truncated_by_retention) return null;
  return 0;
}

export function mergeRhythmActiveSessionsIntoBuckets(
  buckets: ReadonlyArray<RhythmCoaxialBucket>,
  sessionCounts: ReadonlyMap<number, number> | null,
  coverage?: RhythmSessionCoverageLike | null
): RhythmCoaxialBucket[] {
  if (!sessionCounts) return [...buckets];
  return buckets.map((b) => ({
    ...b,
    activeSessions: resolveBucketActiveSessions(
      b.bucketMs,
      b.status,
      sessionCounts,
      coverage
    ),
  }));
}

export function mergeRhythmActiveSessionsIntoDateGrid(
  grid: RhythmDateGridResult | null,
  sessionCounts: ReadonlyMap<number, number> | null,
  coverage?: RhythmSessionCoverageLike | null
): RhythmDateGridResult | null {
  if (!grid || !sessionCounts) return grid;
  return {
    ...grid,
    cells: grid.cells.map((c) => ({
      ...c,
      activeSessions: resolveBucketActiveSessions(
        c.bucketMs,
        c.status,
        sessionCounts,
        coverage
      ),
    })),
    dailyCells: grid.dailyCells.map((c) => ({
      ...c,
      activeSessions: resolveBucketActiveSessions(
        c.bucketMs,
        c.status,
        sessionCounts,
        coverage
      ),
    })),
  };
}

export function mergeRhythmActiveSessionsIntoWeekdayGrid(
  cells: ReadonlyArray<RhythmWeekdayHourCell>,
  coaxialBuckets: ReadonlyArray<RhythmCoaxialBucket>,
  sessionCounts: ReadonlyMap<number, number> | null,
  coverage?: RhythmSessionCoverageLike | null
): RhythmWeekdayHourCell[] {
  if (!sessionCounts) return [...cells];
  const slotTotals = new Map<string, number>();
  const slotKnown = new Set<string>();
  for (const b of coaxialBuckets) {
    const val = resolveBucketActiveSessions(
      b.bucketMs,
      b.status,
      sessionCounts,
      coverage
    );
    if (val === null) continue;
    const key = `${b.weekday}-${b.hour}`;
    slotKnown.add(key);
    slotTotals.set(key, (slotTotals.get(key) ?? 0) + val);
  }
  return cells.map((c) => {
    const key = `${c.weekday}-${c.hour}`;
    return {
      ...c,
      activeSessions: slotKnown.has(key) ? (slotTotals.get(key) ?? 0) : null,
    };
  });
}

export type LegacyHeatmapPointInput = UsageHeatmapPoint & {
  beforeStorage?: boolean;
  pricedCalls?: number;
};

export function adaptLegacyHeatmapToWeekdayCells(
  points: ReadonlyArray<LegacyHeatmapPointInput>,
  options: {
    rangeContext?: UsageHeatmapRangeContext | null;
    firstStoredMs?: number | null;
    pricingUnavailable?: boolean;
  } = {}
): RhythmWeekdayHourCell[] {
  const { rangeContext = null, firstStoredMs = null, pricingUnavailable = false } = options;
  const pointsByCell = new Map<string, LegacyHeatmapPointInput>();

  for (const raw of points) {
    if (
      !Number.isInteger(raw.weekday) ||
      raw.weekday < 0 ||
      raw.weekday >= 7 ||
      !Number.isInteger(raw.hour) ||
      raw.hour < 0 ||
      raw.hour >= 24 ||
      !Number.isFinite(raw.requestCount) ||
      raw.requestCount < 0
    ) {
      continue;
    }
    pointsByCell.set(`${raw.weekday}-${raw.hour}`, raw);
  }

  if (rangeContext?.cellSamples) {
    for (const [cellKey, sample] of Object.entries(rangeContext.cellSamples)) {
      if (sample.sampleCount <= 0 || pointsByCell.has(cellKey)) continue;
      const [weekdayRaw, hourRaw] = cellKey.split('-');
      const weekday = Number(weekdayRaw);
      const hour = Number(hourRaw);
      if (
        !Number.isInteger(weekday) ||
        weekday < 0 ||
        weekday >= 7 ||
        !Number.isInteger(hour) ||
        hour < 0 ||
        hour >= 24
      ) {
        continue;
      }
      pointsByCell.set(cellKey, {
        weekday,
        hour,
        requestCount: 0,
        successCount: 0,
        failureCount: 0,
        totalTokens: 0,
        estimatedCost: 0,
        failureRate: 0,
      });
    }
  }

  if (pointsByCell.size === 0) return [];

  const out: RhythmWeekdayHourCell[] = [];
  for (const point of pointsByCell.values()) {
    const calls = Number.isFinite(point.requestCount) && point.requestCount > 0 ? point.requestCount : 0;
    const failedCalls =
      Number.isFinite(point.failureCount) && point.failureCount > 0
        ? Math.min(calls, point.failureCount)
        : 0;
    const successCalls =
      Number.isFinite(point.successCount) && point.successCount > 0
        ? Math.min(calls, point.successCount)
        : Math.max(0, calls - failedCalls);
    const beforeFirstStored =
      Boolean(point.beforeStorage) ||
      (calls === 0 && rangeContext
        ? resolveHeatmapCellStorageAndBounds(
            rangeContext,
            { weekday: point.weekday, hour: point.hour },
            firstStoredMs
          ).isBeforeFirstStored
        : false);
    const status: RhythmCellStatus =
      calls > 0
        ? failedCalls >= calls
          ? 'all_failed'
          : 'active'
        : beforeFirstStored
          ? 'before_storage'
          : 'idle';
    const costValid = Number.isFinite(point.estimatedCost) && point.estimatedCost >= 0;
    const cellPricingUnavailable =
      pricingUnavailable ||
      !costValid ||
      (calls > 0 && typeof point.pricedCalls === 'number' && point.pricedCalls === 0);
    const costUsdRaw = costValid ? point.estimatedCost : 0;
    const costUsd = cellPricingUnavailable ? null : costUsdRaw;
    const pricedCalls =
      typeof point.pricedCalls === 'number'
        ? point.pricedCalls
        : cellPricingUnavailable
          ? 0
          : calls;
    const sampleSlots =
      rangeContext?.cellSamples?.[`${point.weekday}-${point.hour}`]?.sampleCount ??
      (calls > 0 ? 1 : 0);

    out.push({
      weekday: point.weekday,
      hour: point.hour,
      status,
      sampleSlots,
      calls,
      successCalls,
      failedCalls,
      failureRate: calls > 0 ? Math.min(1, failedCalls / calls) : 0,
      totalTokens: Number.isFinite(point.totalTokens) && point.totalTokens > 0 ? point.totalTokens : 0,
      inputTokens: 0,
      outputTokens: 0,
      cacheReadTokens: 0,
      costUsd,
      costUsdRaw,
      pricedCalls,
      costPerCall: costUsd !== null && calls > 0 ? costUsd / calls : null,
      cacheHitRate: null,
      avgLatencyMs: null,
      latencySamples: 0,
      avgTtftMs: null,
      ttftSamples: 0,
      avgTps: null,
      streamCalls: 0,
      activeSessions: null,
    });
  }

  return out.sort((a, b) => a.weekday - b.weekday || a.hour - b.hour);
}
