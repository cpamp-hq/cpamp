import type {
  MonitoringQuotaHistoryAccountTarget,
  MonitoringQuotaHistoryAdjacentComparison,
  MonitoringQuotaHistoryCurvePoint,
  MonitoringQuotaHistoryWindowItem,
} from '@/services/api/usageService';
import { formatCompactNumber } from '@/utils/usage';

export interface QuotaHistoryTargetContext {
  title: string;
  subtitle?: string;
  provider?: string;
  account: MonitoringQuotaHistoryAccountTarget;
  initialLogicalWindowId?: number;
  initialProviderWindowId?: string;
  initialModelScopeKey?: string;
}

/**
 * Matches the backend `AccountWindowUsageTargetHasCredentialIdentity` contract:
 * a quota-history lookup requires both a non-empty provider and at least one
 * concrete credential identity field.
 */
export function hasQuotaHistoryCredentialIdentity(
  account: MonitoringQuotaHistoryAccountTarget | null | undefined,
  provider?: string
): boolean {
  if (!account) return false;
  const effectiveProvider = (account.auth_provider_snapshot || provider || '').trim();
  if (!effectiveProvider) return false;
  return Boolean(
    account.auth_file_snapshot?.trim() ||
      account.source?.trim() ||
      account.auth_index?.trim() ||
      account.auth_account_id_snapshot?.trim() ||
      account.auth_project_id_snapshot?.trim() ||
      account.account_snapshot?.trim() ||
      account.auth_label_snapshot?.trim()
  );
}


export interface QuotaCurveSeriesDatum {
  value: [number, number | null];
  point?: MonitoringQuotaHistoryCurvePoint;
  isBreakPoint?: boolean;
}

/**
 * Transforms ordered source-precision curve points into ECharts time-series data,
 * inserting an explicit null sentinel before any break point so ECharts never
 * draws a connecting line across resets, rebounds, observation gaps, conflicts,
 * provisional boundaries, or source discontinuities.
 */
export function buildRemainingCurveSeries(
  points: MonitoringQuotaHistoryCurvePoint[]
): {
  lineData: QuotaCurveSeriesDatum[];
  breakMarkers: QuotaCurveSeriesDatum[];
} {
  const lineData: QuotaCurveSeriesDatum[] = [];
  const breakMarkers: QuotaCurveSeriesDatum[] = [];

  for (let i = 0; i < points.length; i += 1) {
    const pt = points[i];
    const hasBreak = Boolean(pt.break_before);
    if (hasBreak && lineData.length > 0) {
      const prevTs = lineData[lineData.length - 1].value[0];
      const gapTs =
        pt.observed_at_ms > prevTs + 1
          ? Math.floor((prevTs + pt.observed_at_ms) / 2)
          : prevTs;
      lineData.push({ value: [gapTs, null] });
    }
    if (pt.remaining_percent === null || !Number.isFinite(pt.remaining_percent)) {
      lineData.push({ value: [pt.observed_at_ms, null], point: pt, isBreakPoint: hasBreak });
      continue;
    }
    const datum: QuotaCurveSeriesDatum = {
      value: [pt.observed_at_ms, pt.remaining_percent],
      point: pt,
      isBreakPoint: hasBreak,
    };
    lineData.push(datum);
    if (hasBreak) {
      breakMarkers.push(datum);
    }
  }

  return { lineData, breakMarkers };
}

/**
 * Formats source-precision percentage without forcing integer rounding that hides sub-point drops,
 * and preserves visibility for positive values smaller than 0.01.
 */
export function formatSourcePercent(value: number | null | undefined): string {
  if (value === null || value === undefined || !Number.isFinite(value)) {
    return '—';
  }
  if (value > 0 && value < 0.01) {
    return '< 0.01%';
  }
  const roundedInt = Math.round(value);
  if (Math.abs(value - roundedInt) < 1e-4) {
    return `${roundedInt}%`;
  }
  const roundedOne = Math.round(value * 10) / 10;
  if (Math.abs(value - roundedOne) < 1e-4) {
    return `${roundedOne.toFixed(1)}%`;
  }
  return `${value.toFixed(2)}%`;
}

export function formatDropPP(value: number | null | undefined): string {
  if (value === null || value === undefined || !Number.isFinite(value)) {
    return '—';
  }
  if (value > 0 && value < 0.01) {
    return '< 0.01 pp';
  }
  const roundedInt = Math.round(value);
  if (Math.abs(value - roundedInt) < 1e-4) {
    return `${roundedInt} pp`;
  }
  const roundedOne = Math.round(value * 10) / 10;
  if (Math.abs(value - roundedOne) < 1e-4) {
    return `${roundedOne.toFixed(1)} pp`;
  }
  return `${value.toFixed(2)} pp`;
}

/**
 * Natural percentage drop formatter for user-facing copy (e.g. "54%", "0.4%", "< 0.01%").
 */
export function formatDropPercent(value: number | null | undefined): string {
  if (value === null || value === undefined || !Number.isFinite(value)) {
    return '—';
  }
  if (value > 0 && value < 0.01) {
    return '< 0.01%';
  }
  const roundedInt = Math.round(value);
  if (Math.abs(value - roundedInt) < 1e-4) {
    return `${roundedInt}%`;
  }
  const roundedOne = Math.round(value * 10) / 10;
  if (Math.abs(value - roundedOne) < 1e-4) {
    return `${roundedOne.toFixed(1)}%`;
  }
  return `${value.toFixed(2)}%`;
}

export function formatQuotaDurationHours(ms: number): string {
  if (!Number.isFinite(ms) || ms <= 0) {
    return '—';
  }
  const hours = ms / (3600 * 1000);
  if (hours >= 24 && Math.abs(hours % 24) < 0.05) {
    return `${Math.round(hours / 24)}d`;
  }
  if (Math.abs(hours - Math.round(hours)) < 0.05) {
    return `${Math.round(hours)}h`;
  }
  return `${hours.toFixed(1)}h`;
}

const DEFAULT_PRIMARY_SCOPE_KEYS = new Set([
  'all',
  'default',
  'main',
  'primary',
  'codex_main',
  'claude_main',
]);

function resolveWindowKindKey(win: MonitoringQuotaHistoryWindowItem): string | null {
  const kind = (win.window_kind || '').trim().toLowerCase();
  const rawId = (win.provider_window_id || '').trim().toLowerCase();
  const combined = `${kind} ${rawId}`;
  if (kind === 'five_hour' || /(?:^|[:_-])(five[_-]?hour|5h)(?:$|[:_-])/.test(combined)) {
    return 'five_hour';
  }
  if (kind === 'weekly' || /(?:^|[:_-])(weekly|7d)(?:$|[:_-])/.test(combined)) {
    return 'weekly';
  }
  if (kind === 'daily' || /(?:^|[:_-])(daily|24h|1d)(?:$|[:_-])/.test(combined)) {
    return 'daily';
  }
  if (kind === 'monthly' || /(?:^|[:_-])(monthly|30d)(?:$|[:_-])/.test(combined)) {
    return 'monthly';
  }
  return null;
}

function formatScopeDisplayName(rawScope: string, provider?: string): string {
  let cleaned = rawScope.trim();
  if (!cleaned) return '';
  const prov = (provider || '').trim().toLowerCase();
  if (prov && cleaned.toLowerCase().startsWith(`${prov}_`)) {
    cleaned = cleaned.slice(prov.length + 1);
  } else if (prov && cleaned.toLowerCase().startsWith(`${prov}-`)) {
    cleaned = cleaned.slice(prov.length + 1);
  }
  if (cleaned.includes(':')) {
    cleaned = cleaned.split(':').pop() || cleaned;
  }
  return cleaned
    .replace(/[_-]+/g, ' ')
    .trim()
    .replace(/\b\w/g, (ch) => ch.toUpperCase());
}

export function formatQuotaWindowOptionLabel(
  win: MonitoringQuotaHistoryWindowItem,
  options?: {
    translate?: (key: string, defaultValue: string) => string;
    allWindows?: MonitoringQuotaHistoryWindowItem[];
  }
): string {
  const tr = options?.translate ?? ((_k: string, fallback: string) => fallback);
  const kindKey = resolveWindowKindKey(win);
  const defaultByKind: Record<string, string> = {
    five_hour: tr('quota_history.window_kind_five_hour', '5-Hour Quota'),
    weekly: tr('quota_history.window_kind_weekly', 'Weekly Quota'),
    daily: tr('quota_history.window_kind_daily', 'Daily Quota'),
    monthly: tr('quota_history.window_kind_monthly', 'Monthly Quota'),
  };
  const base =
    (kindKey && defaultByKind[kindKey]) ||
    win.window_label?.trim() ||
    win.provider_window_id ||
    win.window_kind;

  const rawScope =
    win.model_scope_kind && win.model_scope_kind !== 'all'
      ? win.model_scope_key?.trim() || win.model_scope_kind
      : '';
  if (!rawScope) {
    return base;
  }

  const normalizedScope = rawScope.toLowerCase();
  const hasSameBaseSibling =
    (options?.allWindows ?? []).filter((other) => {
      const otherKind = resolveWindowKindKey(other);
      if (kindKey && otherKind) return otherKind === kindKey;
      return (other.window_label?.trim() || other.provider_window_id) === base;
    }).length > 1;

  // Hide redundant primary/default scope aliases (e.g. "codex_main") unless needed to disambiguate siblings.
  if (DEFAULT_PRIMARY_SCOPE_KEYS.has(normalizedScope) && !hasSameBaseSibling) {
    return base;
  }
  const displayScope = formatScopeDisplayName(rawScope, win.provider);
  return displayScope ? `${base} · ${displayScope}` : base;
}

const MAX_DISPLAY_DELTA_PERCENT = 999;

export function formatAdjacentTokenDelta(
  cmp: MonitoringQuotaHistoryAdjacentComparison | null | undefined
): { label: string; direction: 'up' | 'down' | 'flat' } | null {
  if (!cmp) {
    return null;
  }
  if (
    cmp.tokens_delta_ratio !== null &&
    cmp.tokens_delta_ratio !== undefined &&
    Number.isFinite(cmp.tokens_delta_ratio)
  ) {
    const pct = cmp.tokens_delta_ratio * 100;
    if (Math.abs(pct) < 0.5) {
      return { label: '0%', direction: 'flat' };
    }
    if (pct > MAX_DISPLAY_DELTA_PERCENT) {
      return { label: `>+${MAX_DISPLAY_DELTA_PERCENT}%`, direction: 'up' };
    }
    const sign = pct > 0 ? '+' : '';
    return {
      label: `${sign}${pct.toFixed(Math.abs(pct) >= 100 ? 0 : 1)}%`,
      direction: pct > 0 ? 'up' : 'down',
    };
  }
  if (cmp.tokens_delta === 0) {
    return { label: '0', direction: 'flat' };
  }
  // When previous cycle baseline is zero, ratio is undefined: display signed absolute delta instead of an invented percentage.
  const absFormatted = formatCompactNumber(Math.abs(cmp.tokens_delta));
  return {
    label: cmp.tokens_delta > 0 ? `+${absFormatted}` : `-${absFormatted}`,
    direction: cmp.tokens_delta > 0 ? 'up' : 'down',
  };
}

interface SegmentIntervalFormatters {
  dateTimeSec: Intl.DateTimeFormat;
  timeSec: Intl.DateTimeFormat;
}

const segmentFormatterCache = new Map<string, SegmentIntervalFormatters>();

function getSegmentFormatters(locale: string): SegmentIntervalFormatters {
  const key = locale || 'en';
  const cached = segmentFormatterCache.get(key);
  if (cached) return cached;
  const built: SegmentIntervalFormatters = {
    dateTimeSec: new Intl.DateTimeFormat(key, {
      month: '2-digit',
      day: '2-digit',
      hour: '2-digit',
      minute: '2-digit',
      second: '2-digit',
      hour12: false,
    }),
    timeSec: new Intl.DateTimeFormat(key, {
      hour: '2-digit',
      minute: '2-digit',
      second: '2-digit',
      hour12: false,
    }),
  };
  segmentFormatterCache.set(key, built);
  return built;
}

/**
 * Formats a segment [fromMs, toMs] interval with consistent second precision so
 * consecutive sub-minute and cross-minute rows never appear to overlap or move backward:
 * - Same-day:  "12/20 08:33:06 – 08:33:31"
 * - Cross-day: "12/20 09:28:12 – 12/21 08:01:41"
 */
export function formatSegmentInterval(fromMs: number, toMs: number, locale: string): string {
  const start = new Date(fromMs);
  const end = new Date(toMs);
  const fmt = getSegmentFormatters(locale);
  const sameDay =
    start.getFullYear() === end.getFullYear() &&
    start.getMonth() === end.getMonth() &&
    start.getDate() === end.getDate();
  if (!sameDay) {
    return `${fmt.dateTimeSec.format(start)} – ${fmt.dateTimeSec.format(end)}`;
  }
  return `${fmt.dateTimeSec.format(start)} – ${fmt.timeSec.format(end)}`;
}

export function isBroadMultiModelDrilldown(modelIds?: string[]): boolean {
  if (!Array.isArray(modelIds)) return false;
  const nonEmpty = modelIds.filter((m) => Boolean(m?.trim()));
  return nonEmpty.length > 1;
}

export function isBroadDrilldownScope(scope: {
  model_scope_kind?: string;
  model_ids?: string[];
  is_lineage_ancestor?: boolean;
  has_lineage_overlap?: boolean;
}): boolean {
  if (scope.is_lineage_ancestor || scope.has_lineage_overlap) {
    return true;
  }
  if (isBroadMultiModelDrilldown(scope.model_ids)) {
    return true;
  }
  const kind = (scope.model_scope_kind || '').trim().toLowerCase();
  if (!kind || kind === 'all') {
    return false;
  }
  const nonEmptyModels = Array.isArray(scope.model_ids)
    ? scope.model_ids.filter((m) => Boolean(m?.trim()))
    : [];
  // Family, feature, or any non-all scope without a single exact model cannot be
  // reproduced 1:1 by /monitoring/details and therefore opens broader credential scope.
  return kind === 'family' || kind === 'feature' || nonEmptyModels.length !== 1;
}

export function buildQuotaHistoryDrilldownUrl(
  target: QuotaHistoryTargetContext,
  fromMs: number,
  toMs: number,
  modelIds?: string[],
  cycleBounds?: { startMs: number; endMs: number }
): string | null {
  let clippedFrom = Math.floor(fromMs);
  let clippedTo = Math.floor(toMs);
  if (cycleBounds) {
    clippedFrom = Math.max(clippedFrom, Math.floor(cycleBounds.startMs));
    clippedTo = Math.min(clippedTo, Math.floor(cycleBounds.endMs));
  }
  if (!Number.isFinite(clippedFrom) || !Number.isFinite(clippedTo) || clippedFrom <= 0 || clippedTo <= clippedFrom) {
    return null;
  }
  const provider = target.provider || target.account.auth_provider_snapshot;
  const nonEmptyModels = Array.isArray(modelIds)
    ? modelIds.map((m) => m?.trim()).filter((m): m is string => Boolean(m))
    : [];
  const singleModel = nonEmptyModels.length === 1 ? nonEmptyModels[0] : undefined;

  const params = new URLSearchParams();
  params.set('from_ms', String(clippedFrom));
  params.set('to_ms', String(clippedTo));
  const cleanParam = (raw: string | undefined): string => {
    const trimmed = String(raw ?? '').trim();
    return trimmed && trimmed.toLowerCase() !== 'all' ? trimmed : '';
  };
  const modelParam = cleanParam(singleModel);
  if (modelParam) params.set('model', modelParam);
  const providerParam = cleanParam(provider).toLowerCase();
  if (providerParam) params.set('provider', providerParam);
  const accountParam = cleanParam(target.account.account_snapshot);
  if (accountParam) params.set('account', accountParam);
  const authFileParam = cleanParam(target.account.auth_file_snapshot);
  if (authFileParam) params.set('auth_file', authFileParam);
  const authIndexParam = cleanParam(target.account.auth_index);
  if (authIndexParam) params.set('auth_index', authIndexParam);
  return `/monitoring?${params.toString()}`;
}
