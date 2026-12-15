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
