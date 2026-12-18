// Strict numeric parsing for governance editors. JavaScript's Number() accepts
// exponent notation, hex prefixes, and silently rounds integers above
// Number.MAX_SAFE_INTEGER (e.g. 9007199254740993 -> 9007199254740992). The
// governance API validates with Go int/int32/int64 bounds, so the UI must
// reject anything that cannot be represented exactly before sending it.

// Go `int` is 32-bit on some platforms and 64-bit on others; 2^31-1 is the
// portable upper bound for RPM/RPS/Burst/MaxConcurrent/MaxWSConnections/IP
// limits.
export const MAX_SAFE_INT32 = 2_147_483_647;

// Matches resourcepolicy.MaxTrafficRequestBodyBytes (512 MiB).
export const MAX_TRAFFIC_REQUEST_BODY_BYTES = 512 * 1024 * 1024;

// Stage 5B-1 TR-07 queue bounds.
export const MAX_POLICY_QUEUE_DEPTH = 1024;
export const MAX_GLOBAL_QUEUE_DEPTH = 4096;
export const MAX_QUEUE_TIMEOUT_MS = 60_000;

// Stage 5B-1 AC-06 schedule bounds.
export const MAX_SCHEDULE_WINDOWS = 16;
export const MAX_SCHEDULE_START_MINUTE = 1439;
export const MIN_SCHEDULE_END_MINUTE = 1;
export const MAX_SCHEDULE_END_MINUTE = 1440;

// Stage 5B-1 SE-04 anomaly temporary IP ban bounds.
export const MIN_ANOMALY_FAILURE_THRESHOLD = 1;
export const MAX_ANOMALY_FAILURE_THRESHOLD = 10_000;
export const MIN_ANOMALY_WINDOW_SECONDS = 1;
export const MAX_ANOMALY_WINDOW_SECONDS = 86_400;
export const MIN_ANOMALY_BAN_DURATION_SECONDS = 1;
export const MAX_ANOMALY_BAN_DURATION_SECONDS = 86_400;
export const MIN_ANOMALY_MAX_TRACKED_IPS = 64;
export const MAX_ANOMALY_MAX_TRACKED_IPS = 4096;
export const MAX_ANOMALY_EXEMPT_CIDRS = 256;

/** Format minutes since midnight (0..1440) as HH:MM (`00:00`..`24:00`). */
export function formatScheduleMinute(minute: number): string {
  const clamped = Math.max(0, Math.min(MAX_SCHEDULE_END_MINUTE, Math.trunc(minute)));
  const hours = Math.floor(clamped / 60);
  const mins = clamped % 60;
  return `${String(hours).padStart(2, '0')}:${String(mins).padStart(2, '0')}`;
}

/**
 * Parse `HH:MM` wall-clock time strictly.
 * - `allow24`: when true, accepts `24:00` (-> 1440) and rejects `00:00` if `min > 0`.
 * - Returns `null` for malformed or out-of-range strings.
 */
export function parseScheduleTime(
  raw: string,
  opts: { min: number; max: number }
): number | null {
  const trimmed = raw.trim();
  const match = /^(\d{2}):(\d{2})$/.exec(trimmed);
  if (!match) return null;
  const hours = Number(match[1]);
  const mins = Number(match[2]);
  if (mins > 59) return null;
  if (hours === 24 && mins !== 0) return null;
  if (hours > 24) return null;
  const total = hours * 60 + mins;
  if (total < opts.min || total > opts.max) return null;
  return total;
}

/**
 * Validate an IANA timezone string client-side, rejecting blank, `"Local"`
 * (any case), and fixed UTC offset strings (`+08:00`, `-05:00`, `UTC+8`, `GMT-5`)
 * that ECMA-402 accepts but Go's `time.LoadLocation` rejects.
 */
export function isValidScheduleTimezone(raw: string): boolean {
  const tz = raw.trim();
  if (!tz || tz.toLowerCase() === 'local' || /^[+-]/.test(tz) || /^(?:utc|gmt)[+-]/i.test(tz)) {
    return false;
  }
  try {
    const resolved = new Intl.DateTimeFormat('en-US', { timeZone: tz }).resolvedOptions().timeZone;
    if (resolved && tz.toLowerCase() === resolved.toLowerCase() && tz !== resolved) {
      return false;
    }
    return true;
  } catch {
    return false;
  }
}

/** Sort and deduplicate valid weekday indices (0=Sun..6=Sat). */
export function normalizeScheduleDays(days: readonly number[]): number[] {
  const set = new Set<number>();
  for (const d of days) {
    if (Number.isInteger(d) && d >= 0 && d <= 6) set.add(d);
  }
  return [...set].sort((a, b) => a - b);
}

export interface StrictSafeIntOptions {
  allowNegative?: boolean;
  min?: number;
  max?: number;
}

/**
 * Parse a base-10 integer string strictly.
 *
 * - Blank input returns `undefined` (field not set).
 * - Malformed input (decimals, exponent notation, hex, leading `+`, wrong sign)
 *   returns `NaN`.
 * - Integers that are not exactly representable as a JS safe integer or that
 *   fall outside the optional [min, max] range return `NaN`.
 * - Leading zeros are normalized (`"0042"` -> `42`, `"-0"` -> `0`).
 */
export function parseStrictSafeInt(
  raw: string,
  opts?: StrictSafeIntOptions
): number | undefined {
  const trimmed = raw.trim();
  if (!trimmed) return undefined;
  const pattern = opts?.allowNegative ? /^-?\d+$/ : /^\d+$/;
  if (!pattern.test(trimmed)) return Number.NaN;

  let normalized: string;
  if (trimmed.startsWith('-')) {
    const digits = trimmed.slice(1).replace(/^0+(?=\d)/, '');
    normalized = digits === '0' ? '0' : `-${digits}`;
  } else {
    normalized = trimmed.replace(/^0+(?=\d)/, '');
  }

  const value = Number(normalized);
  if (!Number.isSafeInteger(value) || String(value) !== normalized) {
    return Number.NaN;
  }
  if (opts?.min !== undefined && value < opts.min) return Number.NaN;
  if (opts?.max !== undefined && value > opts.max) return Number.NaN;
  return value;
}
