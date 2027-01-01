import { formatDurationMs } from '@/utils/usage';
import { formatUsageUsd } from './cubePivot';

export const money = (value: number | null) => value === null ? '—' : `$${value.toFixed(4)}`;

export const compactMoney = (value: number | null): string => {
  if (value === null || !Number.isFinite(value)) return '—';
  return formatUsageUsd(value, { unitPrice: true });
};

export const rate = (value: number | null) => value === null ? '—' : `${(value * 100).toFixed(1)}%`;

export const sessionDate = (value: number, locale: string) =>
  new Date(value).toLocaleString(locale, {
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
    second: '2-digit',
    hourCycle: 'h23',
  });

export const compactSessionDate = (value: number, locale: string): string => {
  const d = new Date(value);
  if (Number.isNaN(d.getTime())) return '—';
  return d.toLocaleString(locale, {
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
    hourCycle: 'h23',
  });
};

export const formatRequestTimestamp = (value: number, locale: string, includeDate: boolean): string => {
  const d = new Date(value);
  if (Number.isNaN(d.getTime())) return '—';
  return d.toLocaleString(locale, {
    ...(includeDate ? { month: '2-digit', day: '2-digit' } : {}),
    hour: '2-digit',
    minute: '2-digit',
    second: '2-digit',
    hourCycle: 'h23',
  });
};

export const formatTimelineBucketWindow = (
  fromMS: number,
  toMS: number,
  locale: string,
  spansDays: boolean
): string => {
  const from = new Date(fromMS);
  const to = new Date(toMS);
  if (Number.isNaN(from.getTime()) || Number.isNaN(to.getTime())) return '—';
  const delta = Math.max(0, toMS - fromMS);
  const sameDay = from.toDateString() === to.toDateString();
  const fmtDay = (d: Date) => d.toLocaleDateString(locale, { month: '2-digit', day: '2-digit' });
  const offsetChanged = from.getTimezoneOffset() !== to.getTimezoneOffset();
  const fmtTime = (d: Date, withSeconds: boolean) =>
    d.toLocaleTimeString(locale, {
      hour: '2-digit',
      minute: '2-digit',
      ...(withSeconds ? { second: '2-digit' } : {}),
      ...(offsetChanged ? { timeZoneName: 'shortOffset' } : {}),
      hourCycle: 'h23',
    });

  // Full civil-day bucket (starts at 00:00 and spans ~1 day)
  if (delta >= 20 * 3_600_000) {
    const isMidnightEnd = to.getHours() === 0 && to.getMinutes() === 0 && to.getSeconds() === 0;
    if (from.getHours() === 0 && from.getMinutes() === 0 && isMidnightEnd) {
      return fmtDay(from);
    }
    return `${compactSessionDate(fromMS, locale)} – ${compactSessionDate(toMS, locale)}`;
  }

  const withSeconds = delta <= 60_000;
  if (sameDay) {
    const prefix = spansDays ? `${fmtDay(from)} ` : '';
    return `${prefix}${fmtTime(from, withSeconds)} – ${fmtTime(to, withSeconds)}`;
  }
  return `${fmtDay(from)} ${fmtTime(from, withSeconds)} – ${fmtDay(to)} ${fmtTime(to, withSeconds)}`;
};

export const timelineBucketGranularityKey = (bucketMS: number | undefined): string => {
  switch (bucketMS) {
    case 10_000: return 'usage_analytics.sessions_timeline_bucket_10s';
    case 60_000: return 'usage_analytics.sessions_timeline_bucket_1m';
    case 300_000: return 'usage_analytics.sessions_timeline_bucket_5m';
    case 1_800_000: return 'usage_analytics.sessions_timeline_bucket_30m';
    case 3_600_000: return 'usage_analytics.sessions_timeline_bucket_1h';
    case 0: return 'usage_analytics.sessions_timeline_bucket_1d';
    default: return 'usage_analytics.sessions_section_timeline';
  }
};

export const sessionDuration = (firstMS: number, lastMS: number, locale: string): string | null => {
  const delta = lastMS - firstMS;
  if (!Number.isFinite(delta) || delta <= 0) return null;
  return formatDurationMs(delta, { locale });
};

export const visibleClientCategories = (categories: readonly string[]): string[] =>
  categories.filter(cat => {
    const normalized = cat.trim().toLowerCase();
    return normalized.length > 0 && normalized !== 'unknown';
  });

export type CacheRateTone = 'high' | 'mid' | 'low' | null;

export const cacheRateTone = (value: number | null): CacheRateTone => {
  if (value === null || !Number.isFinite(value)) return null;
  if (value >= 0.5) return 'high';
  if (value >= 0.2) return 'mid';
  return 'low';
};

export type SuccessRateTone = 'high' | 'warning' | 'danger' | null;

export const successRateTone = (value: number | null): SuccessRateTone => {
  if (value === null || !Number.isFinite(value)) return null;
  if (value < 0.8) return 'danger';
  if (value < 0.95) return 'warning';
  return 'high';
};

// Translate the server's generated display labels only, not model/provider names.
export function sessionDisplayLabel(
  label: string,
  translate: (key: string, options: { ordinal: string }) => string,
  kind: 'session' | 'subsession' | 'credential'
): string {
  const pattern = kind === 'session' ? /^Session ([0-9]+)$/ : kind === 'subsession' ? /^Sub-session ([0-9]+)$/ : /^Credential ([0-9]+)$/;
  const ordinal = pattern.exec(label)?.[1];
  return ordinal === undefined ? label : translate(`usage_analytics.sessions_label_${kind}`, { ordinal });
}

// Deterministic 6-hex display tag derived strictly from the opaque reconcile_key
// (never from raw session IDs), keeping a root session recognizable across re-sorts.
export function sessionShortCode(reconcileKey: string | null | undefined): string | null {
  const key = reconcileKey?.trim() ?? '';
  if (!key) return null;
  let hash = 0x811c9dc5;
  for (let i = 0; i < key.length; i += 1) {
    hash ^= key.charCodeAt(i);
    hash = Math.imul(hash, 0x01000193);
  }
  const hex = ((hash >>> 0) & 0xffffff).toString(16).padStart(6, '0');
  return `#${hex}`;
}

export interface SessionIdentityParts {
  primary: string;
  shortCode: string | null;
  clientsTitle?: string;
  fullTitle: string;
}

type SessionTranslate = (key: string, options?: Record<string, unknown>) => string;

export function sessionIdentityParts(
  row: { label: string; reconcile_key?: string; client_categories: readonly string[] },
  translate: SessionTranslate
): SessionIdentityParts {
  const shortCode = sessionShortCode(row.reconcile_key);
  const namedClients = visibleClientCategories(row.client_categories).filter(
    cat => cat.trim().toLowerCase() !== 'other'
  );
  const resolveClientName = (cat: string) =>
    translate(`usage_analytics.client_category.${cat.trim().toLowerCase()}`, { defaultValue: cat });

  let primary: string;
  let clientsTitle: string | undefined;
  if (namedClients.length === 1) {
    primary = resolveClientName(namedClients[0]);
  } else if (namedClients.length > 1) {
    const names = namedClients.map(resolveClientName);
    primary = `${names[0]} +${names.length - 1}`;
    clientsTitle = names.join(' · ');
  } else if (shortCode) {
    primary = translate('usage_analytics.sessions_session');
  } else {
    primary = sessionDisplayLabel(row.label, (k, opts) => translate(k, opts), 'session');
  }

  const fullTitle = shortCode ? `${primary} · ${shortCode}` : primary;
  return { primary, shortCode, clientsTitle, fullTitle };
}
