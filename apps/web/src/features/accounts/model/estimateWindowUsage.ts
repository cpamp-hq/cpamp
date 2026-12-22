export interface WindowUsageForecastMetrics {
  requests: number;
  tokens: number;
  cost: number;
}

export interface WindowUsageForecast extends WindowUsageForecastMetrics {
  basis: 'quota' | 'previous';
}

const isUsableMetrics = (
  metrics: WindowUsageForecastMetrics | null | undefined
): metrics is WindowUsageForecastMetrics =>
  metrics !== null &&
  metrics !== undefined &&
  Number.isFinite(metrics.requests) &&
  metrics.requests >= 0 &&
  Number.isFinite(metrics.tokens) &&
  metrics.tokens >= 0 &&
  Number.isFinite(metrics.cost) &&
  metrics.cost >= 0;

const hasUsage = (metrics: WindowUsageForecastMetrics): boolean =>
  metrics.requests > 0 || metrics.tokens > 0 || metrics.cost > 0;

const roundForecastCost = (value: number): number => {
  const scaled = value * 100;
  return Number.isFinite(scaled) ? Math.round(scaled) / 100 : value;
};

// Sub-1% quota progress amplifies rounding and event lag by >100x and never
// qualifies for a percentage projection.
export const MIN_QUOTA_PROJECTION_USED_PERCENT = 1;

export const isQuotaProjectionProgressUsable = (usedPercent: number | null): boolean =>
  usedPercent !== null &&
  Number.isFinite(usedPercent) &&
  usedPercent >= MIN_QUOTA_PROJECTION_USED_PERCENT &&
  usedPercent <= 100;

export const estimateWindowUsage = (input: {
  usedPercent: number | null;
  current: WindowUsageForecastMetrics | null;
  previous?: WindowUsageForecastMetrics | null;
  forecastEligible?: boolean;
  forecastInputAligned?: boolean;
  previousEligible?: boolean;
}): WindowUsageForecast | null => {
  const forecastEligible = input.forecastEligible !== false;
  const forecastInputAligned = input.forecastInputAligned !== false;
  const previousEligible = input.previousEligible !== false;
  if (!forecastEligible) {
    return null;
  }
  const hasCurrentUsage = isUsableMetrics(input.current) && hasUsage(input.current);
  const hasQuotaProgress = isQuotaProjectionProgressUsable(input.usedPercent);
  if (
    forecastInputAligned &&
    hasCurrentUsage &&
    hasQuotaProgress &&
    input.current &&
    input.usedPercent !== null
  ) {
    const multiplier = 100 / input.usedPercent;
    const forecast = {
      requests: Math.max(input.current.requests, Math.round(input.current.requests * multiplier)),
      tokens: Math.max(input.current.tokens, Math.round(input.current.tokens * multiplier)),
      cost: Math.max(input.current.cost, roundForecastCost(input.current.cost * multiplier)),
      basis: 'quota',
    } satisfies WindowUsageForecast;
    if (
      Number.isFinite(multiplier) &&
      Number.isFinite(forecast.requests) &&
      Number.isFinite(forecast.tokens) &&
      Number.isFinite(forecast.cost)
    ) {
      return forecast;
    }
  }
  // Only a complete scheduled previous window qualifies as a fallback.
  if (previousEligible && isUsableMetrics(input.previous)) {
    return { ...input.previous, basis: 'previous' };
  }
  return null;
};
