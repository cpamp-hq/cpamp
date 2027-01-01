import { describe, expect, it } from 'vitest';
import { downsampleSparklineAdditive, downsampleSparklineWeightedAvg } from './sparkline';

describe('sparkline downsampling', () => {
  it('preserves additive series unchanged when already within maxBins', () => {
    expect(downsampleSparklineAdditive([1, null, 3, 4], 8)).toEqual([1, null, 3, 4]);
  });

  it('normalizes additive buckets across 168 hourly points while preserving all-null gaps', () => {
    const hourly: Array<number | null> = Array.from({ length: 168 }, (_, idx) => {
      // Leave one full 6-hour slice empty (hours 12..17)
      if (idx >= 12 && idx < 18) return null;
      return 10;
    });
    const coarsened = downsampleSparklineAdditive(hourly, 28);
    expect(coarsened).toHaveLength(28);
    expect(coarsened[0]).toBe(10);
    expect(coarsened[1]).toBe(10);
    expect(coarsened[2]).toBeNull();
    expect(coarsened[3]).toBe(10);
  });

  it('does not fabricate spikes from steady usage when length is not evenly divisible by maxBins', () => {
    const steady30: Array<number | null> = Array.from({ length: 30 }, () => 12);
    const coarsened = downsampleSparklineAdditive(steady30, 28);
    expect(coarsened).toHaveLength(28);
    expect(coarsened.every((v) => v === 12)).toBe(true);
  });
  it('computes sample-weighted averages for latency buckets and keeps zero-sample gaps null', () => {
    // 6 raw buckets compressed into 3 bins of 2 each:
    // Bin 0: (100*1 + 1000*9) / 10 = 910 (NOT unweighted avg 550)
    // Bin 1: 0 samples -> null
    // Bin 2: (200*2 + 0*0) / 2 = 200
    const samples = [
      { sum: 100, weight: 1 },
      { sum: 9000, weight: 9 },
      { sum: 0, weight: 0 },
      { sum: 0, weight: 0 },
      { sum: 400, weight: 2 },
      { sum: 0, weight: 0 },
    ];
    const coarsened = downsampleSparklineWeightedAvg(samples, 3);
    expect(coarsened).toEqual([910, null, 200]);
  });
});
