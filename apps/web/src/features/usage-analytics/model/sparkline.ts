export interface WeightedSparklineSample {
  sum: number;
  weight: number;
}

/**
 * Coarsens an additive series (cost, tokens, calls) into at most `maxBins`
 * contiguous buckets using time-normalized per-slot averages (`sum / span`)
 * so uneven bin widths (e.g. 30 points -> 28 bins) never fabricate 2x spikes
 * from steady usage. Missing slices (all null/non-finite) remain `null` so
 * gaps are never fabricated as zero.
 */
export function downsampleSparklineAdditive(
  values: ReadonlyArray<number | null>,
  maxBins: number
): Array<number | null> {
  const limit = Math.max(2, Math.floor(maxBins));
  const n = values.length;
  if (n <= limit) {
    return values.map((v) => (v !== null && Number.isFinite(v) ? v : null));
  }

  const out: Array<number | null> = [];
  for (let i = 0; i < limit; i += 1) {
    const start = Math.floor((i * n) / limit);
    const end = Math.floor(((i + 1) * n) / limit);
    const span = end - start;
    let sum = 0;
    let count = 0;
    for (let j = start; j < end; j += 1) {
      const v = values[j];
      if (v !== null && Number.isFinite(v)) {
        sum += v;
        count += 1;
      }
    }
    out.push(count > 0 && span > 0 ? sum / span : null);
  }
  return out;
}

/**
 * Coarsens a weighted-average series (such as latency) into at most `maxBins`
 * contiguous buckets using sample weights (`sum / weight`). Slices with zero
 * samples remain `null` so gaps stay visible.
 */
export function downsampleSparklineWeightedAvg(
  samples: ReadonlyArray<WeightedSparklineSample>,
  maxBins: number
): Array<number | null> {
  const limit = Math.max(2, Math.floor(maxBins));
  const n = samples.length;
  if (n <= limit) {
    return samples.map((s) =>
      s.weight > 0 && Number.isFinite(s.sum) && Number.isFinite(s.weight)
        ? s.sum / s.weight
        : null
    );
  }

  const out: Array<number | null> = [];
  for (let i = 0; i < limit; i += 1) {
    const start = Math.floor((i * n) / limit);
    const end = Math.floor(((i + 1) * n) / limit);
    let totalSum = 0;
    let totalWeight = 0;
    for (let j = start; j < end; j += 1) {
      const s = samples[j];
      if (s && s.weight > 0 && Number.isFinite(s.sum) && Number.isFinite(s.weight)) {
        totalSum += s.sum;
        totalWeight += s.weight;
      }
    }
    out.push(totalWeight > 0 ? totalSum / totalWeight : null);
  }
  return out;
}
