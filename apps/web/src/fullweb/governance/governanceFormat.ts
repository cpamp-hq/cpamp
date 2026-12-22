import { governanceText as g } from '../../i18n/governanceWorkspace';
import type { QuotaWindowSpec } from '../governanceApi';
import { parseStrictSafeInt } from './governanceNumeric';

/**
 * Format integer micro-USD (1 USD = 1,000,000) into a readable dollar string
 * without IEEE-754 rounding drift.
 * Examples: 25_000_000 -> "$25.00", 500_000 -> "$0.50", 1_500 -> "$0.0015".
 */
export function formatMicroUsd(microUsd: number): string {
  if (!Number.isFinite(microUsd)) return '$0.00';
  const sign = microUsd < 0 ? '-' : '';
  const abs = Math.trunc(Math.abs(microUsd));
  const dollars = Math.floor(abs / 1_000_000);
  const micros = abs % 1_000_000;
  const whole = dollars.toLocaleString('en-US');
  if (micros === 0) {
    return `${sign}$${whole}.00`;
  }
  const padded = String(micros).padStart(6, '0');
  const trimmed = padded.replace(/0+$/, '');
  const frac = trimmed.length < 2 ? trimmed.padEnd(2, '0') : trimmed;
  return `${sign}$${whole}.${frac}`;
}

/** Format a quota limit value according to its metric. */
export function formatQuotaLimit(metric: 'request' | 'token' | 'cost' | string, value: number): string {
  if (metric === 'cost') {
    return formatMicroUsd(value);
  }
  return Number.isFinite(value) ? value.toLocaleString('en-US') : String(value);
}

/** Format a positive millisecond duration into a readable localized string. */
export function formatDurationMs(ms: number, lang: string): string {
  if (!Number.isFinite(ms) || ms <= 0) {
    return g(lang, 'durationMsValue', { value: ms });
  }
  const DAY = 86_400_000;
  const HOUR = 3_600_000;
  const MINUTE = 60_000;
  const SECOND = 1_000;

  if (ms % DAY === 0) {
    const count = ms / DAY;
    return g(lang, count === 1 ? 'durationDayOne' : 'durationDays', { count });
  }
  if (ms % HOUR === 0) {
    const count = ms / HOUR;
    return g(lang, count === 1 ? 'durationHourOne' : 'durationHours', { count });
  }
  if (ms % MINUTE === 0) {
    const count = ms / MINUTE;
    return g(lang, count === 1 ? 'durationMinuteOne' : 'durationMinutes', { count });
  }
  if (ms % SECOND === 0) {
    const count = ms / SECOND;
    return g(lang, count === 1 ? 'durationSecondOne' : 'durationSeconds', { count });
  }
  return g(lang, 'durationMsValue', { value: ms.toLocaleString('en-US') });
}

/** Format a quota window definition consistently across tables, cards, and drawers. */
export function formatWindowSummary(window: QuotaWindowSpec, lang: string): string {
  const kindKey =
    window.kind === 'rolling'
      ? 'windowRolling'
      : window.kind === 'fixed'
        ? 'windowFixed'
        : window.kind === 'lifetime'
          ? 'windowLifetime'
          : 'windowFirstUse';
  const parts: string[] = [g(lang, kindKey)];
  if (window.calendarMonths !== undefined && window.calendarMonths > 0) {
    parts.push(
      g(lang, window.calendarMonths === 1 ? 'windowCalendarMonthOne' : 'windowCalendarMonthsValue', {
        months: window.calendarMonths,
      })
    );
    if (window.timezone) {
      parts.push(window.timezone);
    }
  } else if (window.durationMs !== undefined && window.durationMs > 0) {
    parts.push(formatDurationMs(window.durationMs, lang));
  }
  return parts.join(' · ');
}

/** Convert epoch milliseconds to a `datetime-local` input value (`YYYY-MM-DDTHH:mm`). */
export function formatLocalDateTimeInput(epochMs?: number): string {
  if (epochMs === undefined || !Number.isFinite(epochMs) || epochMs <= 0) return '';
  const date = new Date(epochMs);
  if (Number.isNaN(date.getTime())) return '';
  const pad = (n: number) => String(n).padStart(2, '0');
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}T${pad(date.getHours())}:${pad(date.getMinutes())}`;
}

/**
 * Strict ISO-8601 / `datetime-local` timestamp matcher so free-text or invalid
 * numbers never silently fall through to `Date.parse()` heuristics.
 */
const STRICT_ISO_DATETIME_RE =
  /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2})(?::(\d{2})(?:\.(\d{1,3}))?)?(Z|[+-]\d{2}:\d{2})?$/;

/**
 * Parse an anchor timestamp entered via `<input type="datetime-local">`,
 * strict ISO-8601/RFC3339 text, or an exact positive Unix epoch-ms integer string.
 */
export function parseAnchorAtMs(raw: string): number | undefined {
  const trimmed = raw.trim();
  if (!trimmed) return undefined;
  if (/^[+-]?\d+$/.test(trimmed)) {
    const strictInt = parseStrictSafeInt(trimmed, { min: 1 });
    return strictInt !== undefined && Number.isFinite(strictInt) ? strictInt : undefined;
  }
  const match = STRICT_ISO_DATETIME_RE.exec(trimmed);
  if (!match) {
    return undefined;
  }
  const year = Number(match[1]);
  const month = Number(match[2]);
  const day = Number(match[3]);
  const hour = Number(match[4]);
  const minute = Number(match[5]);
  const second = match[6] ? Number(match[6]) : 0;
  if (month < 1 || month > 12 || day < 1 || day > 31 || hour > 23 || minute > 59 || second > 59) {
    return undefined;
  }
  // Reject impossible calendar dates (e.g. Feb 30) that JS Date would silently roll over.
  const calendarCheck = new Date(Date.UTC(year, month - 1, day));
  if (
    calendarCheck.getUTCFullYear() !== year ||
    calendarCheck.getUTCMonth() !== month - 1 ||
    calendarCheck.getUTCDate() !== day
  ) {
    return undefined;
  }
  const parsed = Date.parse(trimmed);
  if (Number.isFinite(parsed) && parsed > 0) {
    return Math.trunc(parsed);
  }
  return undefined;
}

/** Localize model access scope tokens (avoiding raw snake_case enum leaks). */
export function localizeModelScope(scope: string | undefined, lang: string): string {
  if (!scope || scope === 'entry_requested_model') {
    return g(lang, 'modelScopeEntryRequested');
  }
  return scope;
}

/** Localize known rule coverage reason codes from backend effective-policy responses. */
export function localizeCoverageReason(reason: string | undefined, lang: string): string {
  if (!reason) return '';
  switch (reason) {
    case 'ingress_crash_durable_enforced':
      return g(lang, 'coverageReasonCrashDurable');
    case 'cost_observation_unavailable':
      return g(lang, 'coverageReasonCostUnavailable');
    case 'runtime_local_enforced':
    case 'ingress_runtime_local_enforced':
      return g(lang, 'coverageReasonRuntimeLocal');
    case 'usage_delayed':
      return g(lang, 'coverageReasonUsageDelayed');
    case 'usage_unavailable':
      return g(lang, 'coverageReasonUsageUnavailable');
    default:
      return reason.replace(/_/g, ' ');
  }
}

/**
 * Localize watermark reason; suppresses redundant raw echoes like
 * `state === 'current' && reason === 'current'`.
 */
export function localizeWatermarkReason(
  state: string | undefined,
  reason: string | undefined,
  lang: string
): string {
  if (!reason) return '';
  const normalized = reason.trim().toLowerCase();
  if (state && normalized === state.trim().toLowerCase()) {
    return '';
  }
  switch (normalized) {
    case 'current':
      return '';
    case 'lagging':
    case 'delayed':
    case 'watermark_delayed':
      return g(lang, 'watermarkLaggingHelp');
    case 'disconnected':
    case 'stale':
    case 'watermark_stale':
      return g(lang, 'watermarkDisconnectedHelp');
    case 'gap':
    case 'watermark_gap':
      return g(lang, 'watermarkGapHelp');
    case 'unavailable':
    case 'watermark_unavailable':
      return g(lang, 'watermarkUnknownHelp');
    default:
      return reason.replace(/_/g, ' ');
  }
}

const PROTOCOL_LABELS: Record<string, string> = {
  openai_chat: 'OpenAI Chat Completions',
  openai_responses: 'OpenAI Responses',
  openai_responses_ws: 'OpenAI Responses (WebSocket)',
  openai_completions: 'OpenAI Legacy Completions',
  openai_embeddings: 'OpenAI Embeddings',
  openai_images: 'OpenAI Images',
  openai_audio: 'OpenAI Audio',
  openai_models: 'OpenAI Models',
  anthropic_messages: 'Anthropic Messages',
  gemini_generate: 'Gemini Generate',
  gemini_models: 'Gemini Models',
  websocket: 'WebSocket',
  cpa_special_ungoverned: 'Ungoverned Special Paths',
};

/** Return a readable display name for a governance protocol family identifier. */
export function formatProtocolDisplay(protocol: string, lang: string): string {
  if (protocol === 'cpa_special_ungoverned') {
    return g(lang, 'protocolSpecialUngoverned');
  }
  return PROTOCOL_LABELS[protocol] ?? protocol;
}
