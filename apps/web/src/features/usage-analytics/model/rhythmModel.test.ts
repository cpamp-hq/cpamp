import { describe, expect, it } from 'vitest';
import { CUBE_COL } from './cubePivot';
import {
  adaptLegacyHeatmapToWeekdayCells,
  classifyRhythmCellStatus,
  computeRhythmBucketContributors,
  computeRhythmCoaxialTimeline,
  computeRhythmDateGrid,
  computeRhythmHighlightsFromCube,
  computeRhythmSummaryMetrics,
  computeRhythmWeekdayHourExtended,
  getRhythmMetricValue,
  mergeRhythmActiveSessionsIntoBuckets,
  mergeRhythmActiveSessionsIntoDateGrid,
  mergeRhythmActiveSessionsIntoWeekdayGrid,
} from './rhythmModel';
const HOUR_MS = 3_600_000;
const DAY_MS = 24 * HOUR_MS;

function makeCubeRow(
  bucketMs: number,
  overrides: Partial<Record<keyof typeof CUBE_COL, number>> = {}
): number[] {
  const row = new Array<number>(24).fill(0);
  row[CUBE_COL.BUCKET_MS] = bucketMs;
  for (const [key, val] of Object.entries(overrides)) {
    const idx = CUBE_COL[key as keyof typeof CUBE_COL];
    if (typeof idx === 'number' && typeof val === 'number') {
      row[idx] = val;
    }
  }
  return row;
}

describe('rhythmModel (UA-07 / AC-07)', () => {
  it('classifies active, all_failed, idle, before_storage, and future states accurately', () => {
    const base = Date.UTC(2026, 11, 25, 10, 0, 0);
    const nowMs = base + 3 * HOUR_MS;
    const firstStoredMs = base + HOUR_MS;

    expect(classifyRhythmCellStatus(0, 0, base, base + HOUR_MS, nowMs, firstStoredMs)).toBe(
      'before_storage'
    );
    expect(
      classifyRhythmCellStatus(0, 0, base + HOUR_MS, base + 2 * HOUR_MS, nowMs, firstStoredMs)
    ).toBe('idle');
    expect(
      classifyRhythmCellStatus(5, 5, base + 2 * HOUR_MS, base + 3 * HOUR_MS, nowMs, firstStoredMs)
    ).toBe('all_failed');
    expect(
      classifyRhythmCellStatus(5, 1, base + 2 * HOUR_MS, base + 3 * HOUR_MS, nowMs, firstStoredMs)
    ).toBe('active');
    expect(
      classifyRhythmCellStatus(0, 0, base + 4 * HOUR_MS, base + 5 * HOUR_MS, nowMs, firstStoredMs)
    ).toBe('future');
  });

  it('preserves DST fall-back duplicate local hours with distinct UTC offsets', () => {
    // 2025-11-02 in America/New_York: 05:00Z = 01:00 EDT (UTC-4), 06:00Z = 01:00 EST (UTC-5)
    const edtHour = Date.UTC(2025, 10, 2, 5, 0, 0);
    const estHour = Date.UTC(2025, 10, 2, 6, 0, 0);
    const rows = [
      makeCubeRow(edtHour, { CALLS: 10, TOTAL_TOKENS: 1000, COST_USD: 0.2, PRICED_CALLS: 10 }),
      makeCubeRow(estHour, { CALLS: 20, TOTAL_TOKENS: 2000, COST_USD: 0.4, PRICED_CALLS: 20 }),
    ];

    const timeline = computeRhythmCoaxialTimeline(rows, {
      bounds: { fromMs: edtHour, toMs: estHour + HOUR_MS },
      granularity: 'hour',
      timeZone: 'America/New_York',
      nowMs: estHour + 2 * HOUR_MS,
    });

    expect(timeline).toHaveLength(2);
    expect(timeline[0].isDstDuplicate).toBe(true);
    expect(timeline[1].isDstDuplicate).toBe(true);
    expect(timeline[0].hour).toBe(1);
    expect(timeline[1].hour).toBe(1);
    expect(timeline[0].tzOffset).not.toBe(timeline[1].tzOffset);
    expect(timeline[0].label).toContain(timeline[0].tzOffset);
    expect(timeline[1].label).toContain(timeline[1].tzOffset);

    const nextDayEstHour = estHour + DAY_MS;
    const gridRows = [
      ...rows,
      makeCubeRow(nextDayEstHour, { CALLS: 8, TOTAL_TOKENS: 800, COST_USD: 0.16, PRICED_CALLS: 8 }),
    ];
    const grid = computeRhythmDateGrid(gridRows, {
      bounds: { fromMs: edtHour, toMs: nextDayEstHour + HOUR_MS },
      granularity: 'hour',
      timeZone: 'America/New_York',
      nowMs: nextDayEstHour + 2 * HOUR_MS,
    });
    expect(grid.mode).toBe('dateHour');
    expect(grid.hasDstDuplicate).toBe(true);
    expect(grid.hours).toHaveLength(25);
    const edtCell = grid.cells.find((c) => c.bucketMs === edtHour)!;
    const estCell = grid.cells.find((c) => c.bucketMs === estHour)!;
    const nextDayEstCell = grid.cells.find((c) => c.bucketMs === nextDayEstHour)!;
    expect(edtCell.hourLabel).not.toBe(estCell.hourLabel);
    expect(edtCell.hourIndex).toBe(1);
    expect(estCell.hourIndex).toBe(2);
    expect(edtCell.hourIndex).not.toBe(estCell.hourIndex);
    // Following day 01:00 EST (UTC-5) must land in the UTC-5 column, not UTC-4
    expect(nextDayEstCell.hourIndex).toBe(estCell.hourIndex);
  });

  it('computes all 9 metrics from raw numerators and denominators in weekday×hour and coaxial views', () => {
    const t0 = Date.UTC(2026, 11, 25, 8, 0, 0);
    const t1 = t0 + HOUR_MS;
    const t2 = t0 + 2 * HOUR_MS;
    const t3 = t0 + 3 * HOUR_MS;
    const rows = [
      makeCubeRow(t1, {
        CALLS: 8,
        FAILED: 0,
        TOTAL_TOKENS: 4000,
        INPUT_TOKENS: 3000,
        CACHE_READ_TOKENS: 1500,
        COST_USD: 0.8,
        PRICED_CALLS: 8,
        TTFT_SUM_MS: 2400,
        TTFT_SAMPLES: 8,
        STREAM_CALLS: 4,
        STREAM_OUTPUT_TOKENS: 1000,
        STREAM_DECODE_MS_SUM: 20_000, // 50 tok/s
      }),
      makeCubeRow(t1, {
        CALLS: 2,
        FAILED: 1,
        TOTAL_TOKENS: 1000,
        INPUT_TOKENS: 1000,
        CACHE_READ_TOKENS: 500,
        COST_USD: 0.2,
        PRICED_CALLS: 2,
        TTFT_SUM_MS: 600,
        TTFT_SAMPLES: 2,
      }),
      makeCubeRow(t2, {
        CALLS: 3,
        FAILED: 1,
        TOTAL_TOKENS: 600,
        INPUT_TOKENS: 600,
      }),
    ];

    const coaxial = computeRhythmCoaxialTimeline(rows, {
      bounds: { fromMs: t0, toMs: t3 + HOUR_MS },
      granularity: 'hour',
      timeZone: 'UTC',
      nowMs: t2 + 30 * 60_000,
      firstStoredMs: t1,
    });

    expect(coaxial).toHaveLength(4);
    expect(coaxial[0].status).toBe('before_storage');
    expect(coaxial[1].status).toBe('active');
    expect(coaxial[1].healthBand).toBe('degraded');
    expect(coaxial[1].calls).toBe(10);
    expect(coaxial[1].failedCalls).toBe(2);
    expect(getRhythmMetricValue(coaxial[1], 'failureCount')).toBe(2);
    expect(getRhythmMetricValue(coaxial[1], 'costPerCall')).toBeCloseTo(0.1, 6);
    expect(getRhythmMetricValue(coaxial[1], 'cacheHitRate')).toBeCloseTo(0.5, 6);
    expect(getRhythmMetricValue(coaxial[1], 'avgTtftMs')).toBeCloseTo(300, 6);
    expect(getRhythmMetricValue(coaxial[1], 'avgTps')).toBeCloseTo(50, 6);

    expect(coaxial[2].status).toBe('all_failed');
    expect(coaxial[2].healthBand).toBe('all_failed');
    expect(coaxial[3].status).toBe('future');
    expect(coaxial[3].healthBand).toBe('future');

    const weekdayCells = computeRhythmWeekdayHourExtended(rows, {
      bounds: { fromMs: t0, toMs: t3 + HOUR_MS },
      granularity: 'hour',
      timeZone: 'UTC',
      nowMs: t2 + HOUR_MS,
      firstStoredMs: t1,
    });
    const cell9 = weekdayCells.find((c) => c.hour === 9);
    expect(cell9?.cacheHitRate).toBeCloseTo(0.5, 6);
    expect(cell9?.avgTps).toBeCloseTo(50, 6);
  });

  it('switches to dailyCalendar mode without raw scan when cube granularity is day', () => {
    const d0 = Date.UTC(2026, 0, 1, 0, 0, 0);
    const rows = [
      makeCubeRow(d0, { CALLS: 50, TOTAL_TOKENS: 10000, COST_USD: 1.5, PRICED_CALLS: 50 }),
      makeCubeRow(d0 + 7 * DAY_MS, {
        CALLS: 30,
        TOTAL_TOKENS: 6000,
        COST_USD: 0.9,
        PRICED_CALLS: 30,
      }),
    ];

    const grid = computeRhythmDateGrid(rows, {
      bounds: { fromMs: d0, toMs: d0 + 14 * DAY_MS },
      granularity: 'day',
      timeZone: 'UTC',
      nowMs: d0 + 20 * DAY_MS,
    });

    expect(grid.mode).toBe('dailyCalendar');
    expect(grid.granularityCoarsened).toBe(true);
    expect(grid.dailyCells.length).toBeGreaterThanOrEqual(14);
    expect(grid.weekCount).toBeGreaterThanOrEqual(2);
  });

  it('aligns non-UTC local day and ISO week boundaries matching server timezone buckets', () => {
    // Asia/Shanghai (UTC+8): 2026-01-05 00:00:00+08:00 = 2026-01-04T16:00:00Z (Monday)
    const shanghaiDayStart = Date.UTC(2026, 0, 4, 16, 0, 0);
    const shanghaiDayNext = Date.UTC(2026, 0, 5, 16, 0, 0);
    const shanghaiRows = [
      makeCubeRow(shanghaiDayStart, { CALLS: 12, TOTAL_TOKENS: 2400, COST_USD: 0.3, PRICED_CALLS: 12 }),
    ];
    const shanghaiTimeline = computeRhythmCoaxialTimeline(shanghaiRows, {
      bounds: { fromMs: shanghaiDayStart, toMs: shanghaiDayNext + DAY_MS },
      granularity: 'day',
      timeZone: 'Asia/Shanghai',
      nowMs: shanghaiDayNext + 2 * DAY_MS,
    });
    expect(shanghaiTimeline).toHaveLength(2);
    expect(shanghaiTimeline[0].bucketMs).toBe(shanghaiDayStart);
    expect(shanghaiTimeline[0].bucketEndMs).toBe(shanghaiDayNext);
    expect(shanghaiTimeline[0].calls).toBe(12);
    expect(shanghaiTimeline[0].dateKey).toBe('2026-01-05');

    // Asia/Kolkata (UTC+5:30): sub-hour offset alignment at 00:30Z -> 06:00 IST
    const istHourStart = Date.UTC(2026, 0, 5, 0, 30, 0);
    const istRows = [makeCubeRow(istHourStart, { CALLS: 7, TOTAL_TOKENS: 700 })];
    const istTimeline = computeRhythmCoaxialTimeline(istRows, {
      bounds: { fromMs: istHourStart, toMs: istHourStart + 2 * HOUR_MS },
      granularity: 'hour',
      timeZone: 'Asia/Kolkata',
      nowMs: istHourStart + 4 * HOUR_MS,
    });
    expect(istTimeline[0].bucketMs).toBe(istHourStart);
    expect(istTimeline[0].calls).toBe(7);
    expect(istTimeline[0].hour).toBe(6);

    // America/New_York 2025-11-02 (25h DST fall-back day): local midnight 04:00Z -> next midnight 05:00Z
    const nyDstDayStart = Date.UTC(2025, 10, 2, 4, 0, 0);
    const nyDstDayEnd = Date.UTC(2025, 10, 3, 5, 0, 0);
    const nyRows = [makeCubeRow(nyDstDayStart, { CALLS: 25, TOTAL_TOKENS: 5000 })];
    const nyTimeline = computeRhythmCoaxialTimeline(nyRows, {
      bounds: { fromMs: nyDstDayStart, toMs: nyDstDayEnd },
      granularity: 'day',
      timeZone: 'America/New_York',
      nowMs: nyDstDayEnd + HOUR_MS,
    });
    expect(nyTimeline).toHaveLength(1);
    expect(nyTimeline[0].bucketMs).toBe(nyDstDayStart);
    expect(nyTimeline[0].bucketEndMs).toBe(nyDstDayEnd);
    expect(nyTimeline[0].bucketEndMs - nyTimeline[0].bucketMs).toBe(25 * HOUR_MS);
    expect(nyTimeline[0].calls).toBe(25);

    // ISO week in Asia/Shanghai starting Monday 2026-01-05 00:00+08:00 (= 2026-01-04T16:00Z)
    const weekTimeline = computeRhythmCoaxialTimeline(shanghaiRows, {
      bounds: { fromMs: shanghaiDayStart, toMs: shanghaiDayStart + 7 * DAY_MS },
      granularity: 'week',
      timeZone: 'Asia/Shanghai',
      nowMs: shanghaiDayStart + 14 * DAY_MS,
    });
    expect(weekTimeline).toHaveLength(1);
    expect(weekTimeline[0].bucketMs).toBe(shanghaiDayStart);
    expect(weekTimeline[0].bucketEndMs).toBe(shanghaiDayStart + 7 * DAY_MS);
    expect(weekTimeline[0].calls).toBe(12);

    // America/New_York 2025-03-09 (23h DST spring-forward day): local midnight 05:00Z -> next midnight 04:00Z
    const nySpringStart = Date.UTC(2025, 2, 9, 5, 0, 0);
    const nySpringEnd = Date.UTC(2025, 2, 10, 4, 0, 0);
    const nySpringTimeline = computeRhythmCoaxialTimeline(
      [makeCubeRow(nySpringStart, { CALLS: 14, TOTAL_TOKENS: 1400 })],
      {
        bounds: { fromMs: nySpringStart, toMs: nySpringEnd },
        granularity: 'day',
        timeZone: 'America/New_York',
        nowMs: nySpringEnd + HOUR_MS,
      }
    );
    expect(nySpringTimeline).toHaveLength(1);
    expect(nySpringTimeline[0].bucketMs).toBe(nySpringStart);
    expect(nySpringTimeline[0].bucketEndMs).toBe(nySpringEnd);
    expect(nySpringTimeline[0].bucketEndMs - nySpringTimeline[0].bucketMs).toBe(23 * HOUR_MS);

    // Australia/Lord_Howe 30-min DST fall-back: 2025-04-06 02:00 +11:00 -> 01:30 +10:30 at 15:00Z.
    // Offset-preserving bucketing keeps 15:15Z (01:45 +10:30) in its own distinct segment [15:00Z, 15:30Z)
    // instead of merging it with 14:00Z (+11:00), followed by 15:30Z (02:00 +10:30).
    const lordHoweTs = Date.UTC(2025, 3, 5, 15, 15, 0);
    const lordHoweExpectedBucket = Date.UTC(2025, 3, 5, 15, 0, 0);
    const lordHoweNextBucket = Date.UTC(2025, 3, 5, 15, 30, 0);
    const lordHoweTimeline = computeRhythmCoaxialTimeline(
      [
        makeCubeRow(lordHoweExpectedBucket, { CALLS: 9, TOTAL_TOKENS: 900 }),
        makeCubeRow(lordHoweNextBucket, { CALLS: 4, TOTAL_TOKENS: 400 }),
      ],
      {
        bounds: { fromMs: lordHoweTs, toMs: lordHoweNextBucket + HOUR_MS },
        granularity: 'hour',
        timeZone: 'Australia/Lord_Howe',
        nowMs: lordHoweNextBucket + 2 * HOUR_MS,
      }
    );
    expect(lordHoweTimeline).toHaveLength(2);
    expect(lordHoweTimeline[0].bucketMs).toBe(lordHoweExpectedBucket);
    expect(lordHoweTimeline[0].bucketEndMs).toBe(lordHoweNextBucket);
    expect(lordHoweTs).toBeGreaterThanOrEqual(lordHoweTimeline[0].bucketMs);
    expect(lordHoweTs).toBeLessThan(lordHoweTimeline[0].bucketEndMs);
    expect(lordHoweTimeline[0].calls).toBe(9);
    expect(lordHoweTimeline[1].bucketMs).toBe(lordHoweNextBucket);
    expect(lordHoweTimeline[1].calls).toBe(4);

    // Australia/Lord_Howe 30-min DST spring-forward: 2025-10-05 02:00 +10:30 -> 02:30 +11:00 at 15:30Z.
    // Offset-preserving bucketing keys 15:40Z (02:40 +11:00) at 15:30Z ([15:30Z, 16:00Z)), avoiding phantom 15:00Z.
    const lhSpringStart = Date.UTC(2025, 9, 4, 14, 30, 0);
    const lhEvent1 = Date.UTC(2025, 9, 4, 15, 15, 0);
    const lhSpringKey2 = Date.UTC(2025, 9, 4, 15, 30, 0);
    const lhSpringInterval2Start = Date.UTC(2025, 9, 4, 15, 30, 0);
    const lhEvent2 = Date.UTC(2025, 9, 4, 15, 40, 0);
    const lhSpringKey3 = Date.UTC(2025, 9, 4, 16, 0, 0);
    const lhSpringTimeline = computeRhythmCoaxialTimeline(
      [
        makeCubeRow(lhSpringStart, { CALLS: 6, TOTAL_TOKENS: 600 }),
        makeCubeRow(lhSpringKey2, { CALLS: 5, TOTAL_TOKENS: 500 }),
        makeCubeRow(lhSpringKey3, { CALLS: 3, TOTAL_TOKENS: 300 }),
      ],
      {
        bounds: { fromMs: lhSpringStart, toMs: lhSpringKey3 + HOUR_MS },
        granularity: 'hour',
        timeZone: 'Australia/Lord_Howe',
        nowMs: lhSpringKey3 + 2 * HOUR_MS,
      }
    );
    expect(lhSpringTimeline).toHaveLength(3);
    expect(lhSpringTimeline[0].bucketMs).toBe(lhSpringStart);
    expect(lhSpringTimeline[0].bucketStartMs).toBe(lhSpringStart);
    expect(lhSpringTimeline[0].bucketEndMs).toBe(lhSpringInterval2Start);
    expect(lhEvent1).toBeGreaterThanOrEqual(lhSpringTimeline[0].bucketStartMs!);
    expect(lhEvent1).toBeLessThan(lhSpringTimeline[0].bucketEndMs);
    expect(lhSpringTimeline[1].bucketMs).toBe(lhSpringKey2);
    expect(lhSpringTimeline[1].bucketStartMs).toBe(lhSpringInterval2Start);
    expect(lhSpringTimeline[1].bucketEndMs).toBe(lhSpringKey3);
    expect(lhEvent1).toBeLessThan(lhSpringTimeline[1].bucketStartMs!);
    expect(lhEvent2).toBeGreaterThanOrEqual(lhSpringTimeline[1].bucketStartMs!);
    expect(lhEvent2).toBeLessThan(lhSpringTimeline[1].bucketEndMs);
    expect(lhSpringTimeline[2].bucketMs).toBe(lhSpringKey3);
    expect(lhSpringTimeline[2].bucketStartMs).toBe(lhSpringKey3);
    expect(lhSpringTimeline[2].bucketEndMs).toBe(lhSpringKey3 + HOUR_MS);

    // America/Santiago midnight DST spring-forward: 2025-09-07 skips 00:00 -> 01:00 (-03:00 = 04:00Z).
    const santiagoSpringDay = Date.UTC(2025, 8, 7, 4, 0, 0);
    const santiagoNextDay = Date.UTC(2025, 8, 8, 3, 0, 0);
    const santiagoTimeline = computeRhythmCoaxialTimeline(
      [makeCubeRow(santiagoSpringDay, { CALLS: 7, TOTAL_TOKENS: 700 })],
      {
        bounds: { fromMs: santiagoSpringDay + 30 * 60_000, toMs: santiagoNextDay },
        granularity: 'day',
        timeZone: 'America/Santiago',
        nowMs: santiagoNextDay + HOUR_MS,
      }
    );
    expect(santiagoTimeline).toHaveLength(1);
    expect(santiagoTimeline[0].bucketMs).toBe(santiagoSpringDay);
    expect(santiagoTimeline[0].bucketEndMs).toBe(santiagoNextDay);
    expect(santiagoTimeline[0].bucketEndMs - santiagoTimeline[0].bucketMs).toBe(23 * HOUR_MS);
    expect(santiagoTimeline[0].calls).toBe(7);

    // Shared resolved bucket contract: Weekday × Hour extended view must match Coaxial (01:00 = 6, 02:00 = 5, 03:00 = 3)
    const lhWeekday = computeRhythmWeekdayHourExtended(
      [
        makeCubeRow(lhSpringStart, { CALLS: 6, TOTAL_TOKENS: 600 }),
        makeCubeRow(lhSpringKey2, { CALLS: 5, TOTAL_TOKENS: 500 }),
        makeCubeRow(lhSpringKey3, { CALLS: 3, TOTAL_TOKENS: 300 }),
      ],
      {
        bounds: { fromMs: lhSpringStart, toMs: lhSpringKey3 + HOUR_MS },
        granularity: 'hour',
        timeZone: 'Australia/Lord_Howe',
        nowMs: lhSpringKey3 + 2 * HOUR_MS,
      }
    );
    expect(lhWeekday.find((c) => c.hour === 1)?.calls).toBe(6);
    expect(lhWeekday.find((c) => c.hour === 2)?.calls).toBe(5);
    expect(lhWeekday.find((c) => c.hour === 3)?.calls).toBe(3);
    // Daily/weekly cubes must never fabricate midnight 00:00 weekday×hour slots
    expect(
      computeRhythmWeekdayHourExtended([makeCubeRow(shanghaiDayStart, { CALLS: 12 })], {
        bounds: { fromMs: shanghaiDayStart, toMs: shanghaiDayNext },
        granularity: 'day',
        timeZone: 'Asia/Shanghai',
        nowMs: shanghaiDayNext + DAY_MS,
      })
    ).toEqual([]);
  });

  it('preserves full-window KPI totals and latest unaligned calendar date on long sparse hourly ranges', () => {
    const fromMs = Date.UTC(2026, 0, 1, 0, 0, 0); // 2026-01-01T00:00:00Z
    const toMs = Date.UTC(2026, 1, 10, 0, 15, 0); // 2026-02-10T00:15:00Z (40d + 15m, unaligned end, sparse on final day)
    const day2Bucket = Date.UTC(2026, 0, 2, 10, 0, 0);
    const day30Bucket = Date.UTC(2026, 0, 30, 14, 0, 0);
    const rows = [
      makeCubeRow(day2Bucket, { CALLS: 100, TOTAL_TOKENS: 100_000, COST_USD: 1.5, PRICED_CALLS: 100 }),
      makeCubeRow(day30Bucket, { CALLS: 1, TOTAL_TOKENS: 1_000, COST_USD: 0.02, PRICED_CALLS: 1 }),
    ];
    const options = {
      bounds: { fromMs, toMs },
      granularity: 'hour' as const,
      timeZone: 'UTC',
      nowMs: toMs + HOUR_MS,
    };
    const timeline = computeRhythmCoaxialTimeline(rows, options);
    const summary = computeRhythmSummaryMetrics(timeline, false);
    expect(summary.totalCalls).toBe(101);
    expect(summary.totalTokens).toBe(101_000);

    const dateGrid = computeRhythmDateGrid(rows, options);
    expect(dateGrid.dates).toHaveLength(31);
    expect(dateGrid.dates[dateGrid.dates.length - 1]).toBe('2026-02-10');
    expect(dateGrid.dates[0]).toBe('2026-01-11');
    expect(dateGrid.truncatedDaysCount).toBe(10);
  });

  it('computes unified KPI summary, highlights, and bucket contributors from cube rows', () => {
    const b0 = Date.UTC(2026, 11, 25, 10, 0, 0);
    const b1 = b0 + HOUR_MS;
    const rows = [
      makeCubeRow(b0, {
        MODEL_IDX: 0,
        PROVIDER_IDX: 0,
        CALLS: 20,
        FAILED: 0,
        TOTAL_TOKENS: 4000,
        COST_USD: 0.8,
        PRICED_CALLS: 20,
      }),
      makeCubeRow(b0, {
        MODEL_IDX: 1,
        PROVIDER_IDX: 1,
        CALLS: 10,
        FAILED: 0,
        TOTAL_TOKENS: 1000,
        COST_USD: 0.2,
        PRICED_CALLS: 10,
      }),
      makeCubeRow(b1, {
        MODEL_IDX: 1,
        PROVIDER_IDX: 1,
        CALLS: 8,
        FAILED: 0,
        TOTAL_TOKENS: 1600,
        COST_USD: 1.2,
        PRICED_CALLS: 8,
      }),
      makeCubeRow(b1, {
        MODEL_IDX: 1,
        PROVIDER_IDX: 1,
        CALLS: 2,
        FAILED: 1,
        TOTAL_TOKENS: 400,
        COST_USD: 0.3,
        PRICED_CALLS: 2,
      }),
    ];
    const timeline = computeRhythmCoaxialTimeline(rows, {
      bounds: { fromMs: b0, toMs: b1 + 2 * HOUR_MS },
      granularity: 'hour',
      timeZone: 'UTC',
      nowMs: b1 + 3 * HOUR_MS,
    });

    const summary = computeRhythmSummaryMetrics(timeline, false);
    expect(summary.totalCalls).toBe(40);
    expect(summary.activeBucketCount).toBe(2);
    expect(summary.idleBucketCount).toBe(1);
    expect(summary.peakCallsBucket?.bucketMs).toBe(b0);
    expect(summary.peakSpendBucket?.bucketMs).toBe(b1);
    expect(summary.degradedBucketCount).toBe(1);
    expect(summary.worstFailureBucket?.bucketMs).toBe(b1);

    const highlights = computeRhythmHighlightsFromCube(timeline, false);
    expect(highlights.spendBasis).toBe('cost');
    expect(highlights.requestPeaks[0].bucketMs).toBe(b0);
    expect(highlights.spendPeaks[0].bucketMs).toBe(b1);
    expect(highlights.failureRisks[0].bucketMs).toBe(b1);

    const contrib = computeRhythmBucketContributors(
      rows,
      b0,
      { models: ['claude-sonnet-4', 'gpt-5.2'], providers: ['anthropic', 'openai'] },
      false,
      'all'
    );
    expect(contrib.models[0].name).toBe('claude-sonnet-4');
    expect(contrib.models[0].calls).toBe(20);
    expect(contrib.models[0].sharePct).toBeCloseTo((20 / 30) * 100, 4);
    expect(contrib.providers[1].name).toBe('openai');
  });

  it('merges on-demand activeSessions counts across buckets, date grid, and weekday grid', () => {
    const b0 = Date.UTC(2026, 11, 25, 10, 0, 0);
    const b1 = b0 + HOUR_MS;
    const rows = [
      makeCubeRow(b0, { CALLS: 5, TOTAL_TOKENS: 500 }),
      makeCubeRow(b1, { CALLS: 3, TOTAL_TOKENS: 300 }),
    ];
    const opts = {
      bounds: { fromMs: b0, toMs: b1 + HOUR_MS },
      granularity: 'hour' as const,
      timeZone: 'UTC',
      nowMs: b1 + 2 * HOUR_MS,
    };
    const buckets = computeRhythmCoaxialTimeline(rows, opts);
    const dateGrid = computeRhythmDateGrid(rows, opts);
    const weekday = computeRhythmWeekdayHourExtended(rows, opts);
    const counts = new Map<number, number>([
      [b0, 3],
      [b1, 2],
    ]);

    const mergedBuckets = mergeRhythmActiveSessionsIntoBuckets(buckets, counts);
    expect(mergedBuckets[0].activeSessions).toBe(3);
    expect(mergedBuckets[1].activeSessions).toBe(2);

    const mergedDate = mergeRhythmActiveSessionsIntoDateGrid(dateGrid, counts);
    expect(mergedDate?.cells.find((c) => c.bucketMs === b0)?.activeSessions).toBe(3);

    const mergedWeekday = mergeRhythmActiveSessionsIntoWeekdayGrid(weekday, buckets, counts);
    const slot0 = mergedWeekday.find(
      (c) => c.weekday === buckets[0].weekday && c.hour === buckets[0].hour
    );
    expect(slot0?.activeSessions).toBe(3);
  });

  it('sanitizes negative cost and out-of-range failure counts in adaptLegacyHeatmapToWeekdayCells', () => {
    const cells = adaptLegacyHeatmapToWeekdayCells([
      {
        weekday: 2,
        hour: 10,
        requestCount: 4,
        successCount: 0,
        failureCount: 9,
        totalTokens: -50,
        estimatedCost: -1.25,
        failureRate: 2.25,
      },
    ]);
    expect(cells).toHaveLength(1);
    expect(cells[0].costUsd).toBeNull();
    expect(cells[0].failureRate).toBe(1);
    expect(cells[0].failedCalls).toBe(4);
    expect(cells[0].totalTokens).toBe(0);
  });

});
