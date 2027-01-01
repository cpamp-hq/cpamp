import type { ECElementEvent } from 'echarts/core';
import {
  appendHexAlpha,
  escapeHtml,
  getTooltipOption,
  getUsageChartTheme,
  tooltipHtml,
  tooltipRowHtml,
  tooltipTitleHtml,
  useUsageChartTheme,
  type UsageChartTheme,
} from '@/components/charts/chartTheme';
import { USAGE_METRICS, formatMetricValue } from '../model/filters';
import { compactNumber } from '../model/displayHelpers';
import type { UsageHeatmapCellSelection } from '../model/types';

export {
  appendHexAlpha,
  escapeHtml,
  getTooltipOption,
  getUsageChartTheme,
  tooltipHtml,
  tooltipRowHtml,
  tooltipTitleHtml,
  useUsageChartTheme,
  type UsageChartTheme,
};

export const usageChartAxisKeys = {
  requests: 0,
  tokens: 1,
  cost: 2,
} as const;

export const getThemedUsageMetrics = (chartTheme: UsageChartTheme): typeof USAGE_METRICS =>
  USAGE_METRICS.map((metric) => ({
    ...metric,
    color: chartTheme.metricColors[metric.key],
  })) as typeof USAGE_METRICS;

export const getMetricAxisIndex = (axis: (typeof USAGE_METRICS)[number]['axis']) =>
  usageChartAxisKeys[axis];

export const getAxisValueFormatter = (axis: (typeof USAGE_METRICS)[number]['axis']) => {
  if (axis === 'cost') return (value: number) => formatMetricValue('estimatedCost', value);
  return (value: number) => compactNumber(value);
};

export const getHeatmapEventSelection = (
  event: ECElementEvent
): UsageHeatmapCellSelection | null => {
  const value = event.value;
  if (!Array.isArray(value)) return null;
  const [hour, weekday] = value;
  if (typeof hour !== 'number' || typeof weekday !== 'number') return null;
  return { weekday, hour };
};
