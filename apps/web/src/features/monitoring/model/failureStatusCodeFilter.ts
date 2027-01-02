export type MonitoringFailureStatusCodeMode = 'exclude' | 'include';

export const MONITORING_FAILURE_STATUS_CODE_MIN = 100;
export const MONITORING_FAILURE_STATUS_CODE_MAX = 599;
export const MONITORING_FAILURE_STATUS_CODE_MAX_COUNT = 64;
export const MONITORING_QUICK_EXCLUDE_STATUS_CODE = 429;
export const DEFAULT_MONITORING_FAILURE_STATUS_CODE_MODE: MonitoringFailureStatusCodeMode =
  'exclude';

export interface MonitoringFailureStatusCodesParseResult {
  codes: number[];
  invalidTokens: string[];
  limitExceeded: boolean;
  valid: boolean;
}

export const isValidHttpFailureStatusCode = (value: unknown): value is number =>
  typeof value === 'number' &&
  Number.isInteger(value) &&
  value >= MONITORING_FAILURE_STATUS_CODE_MIN &&
  value <= MONITORING_FAILURE_STATUS_CODE_MAX;

export const normalizeMonitoringFailureStatusCodeMode = (
  value: unknown
): MonitoringFailureStatusCodeMode => {
  if (typeof value === 'string' && value.trim().toLowerCase() === 'include') {
    return 'include';
  }
  return DEFAULT_MONITORING_FAILURE_STATUS_CODE_MODE;
};

export interface FailureStatusCodeModeParseResult {
  mode: MonitoringFailureStatusCodeMode;
  invalidMode: string | null;
}

export const parseMonitoringFailureStatusCodeModeStrict = (
  value: string | null | undefined
): FailureStatusCodeModeParseResult => {
  const trimmed = String(value ?? '').trim();
  if (!trimmed) {
    return { mode: DEFAULT_MONITORING_FAILURE_STATUS_CODE_MODE, invalidMode: null };
  }
  const normalized = trimmed.toLowerCase();
  if (normalized === 'exclude' || normalized === 'include') {
    return { mode: normalized, invalidMode: null };
  }
  return { mode: DEFAULT_MONITORING_FAILURE_STATUS_CODE_MODE, invalidMode: trimmed };
};

export const normalizeMonitoringFailureStatusCodes = (values: unknown): number[] => {
  if (!Array.isArray(values)) return [];
  const seen = new Set<number>();
  for (const item of values) {
    const parsed =
      typeof item === 'number'
        ? item
        : typeof item === 'string' && /^\d+$/.test(item.trim())
          ? Number(item.trim())
          : NaN;
    if (!isValidHttpFailureStatusCode(parsed)) continue;
    seen.add(parsed);
    if (seen.size >= MONITORING_FAILURE_STATUS_CODE_MAX_COUNT) {
      break;
    }
  }
  return Array.from(seen).sort((left, right) => left - right);
};

export const parseMonitoringFailureStatusCodesInput = (
  raw: string
): MonitoringFailureStatusCodesParseResult => {
  const trimmed = raw.trim();
  if (!trimmed) {
    return {
      codes: [],
      invalidTokens: [],
      limitExceeded: false,
      valid: true,
    };
  }

  const rawTokens = trimmed
    .split(/[,，]/)
    .map((segment) => segment.trim())
    .filter((segment) => segment.length > 0);

  if (rawTokens.length === 0) {
    return {
      codes: [],
      invalidTokens: [],
      limitExceeded: false,
      valid: true,
    };
  }

  const seen = new Set<number>();
  const invalidTokens: string[] = [];
  for (const token of rawTokens) {
    if (!/^\d+$/.test(token)) {
      invalidTokens.push(token);
      continue;
    }
    const parsed = Number(token);
    if (!isValidHttpFailureStatusCode(parsed)) {
      invalidTokens.push(token);
      continue;
    }
    seen.add(parsed);
  }

  const codes = Array.from(seen).sort((left, right) => left - right);
  const limitExceeded =
    rawTokens.length > MONITORING_FAILURE_STATUS_CODE_MAX_COUNT ||
    codes.length > MONITORING_FAILURE_STATUS_CODE_MAX_COUNT;

  return {
    codes: limitExceeded ? codes.slice(0, MONITORING_FAILURE_STATUS_CODE_MAX_COUNT) : codes,
    invalidTokens,
    limitExceeded,
    valid: invalidTokens.length === 0 && !limitExceeded,
  };
};

export const formatMonitoringFailureStatusCodes = (codes: readonly number[]): string =>
  normalizeMonitoringFailureStatusCodes(codes).join(', ');

export const toggleQuickExcludeStatusCode = (
  currentMode: MonitoringFailureStatusCodeMode,
  currentCodes: readonly number[],
  code: number = MONITORING_QUICK_EXCLUDE_STATUS_CODE
): { mode: MonitoringFailureStatusCodeMode; codes: number[] } => {
  const normalized = normalizeMonitoringFailureStatusCodes(currentCodes);
  if (currentMode === 'exclude' && normalized.includes(code)) {
    return {
      mode: 'exclude',
      codes: normalized.filter((item) => item !== code),
    };
  }
  if (currentMode === 'exclude') {
    return {
      mode: 'exclude',
      codes: normalizeMonitoringFailureStatusCodes([...normalized, code]),
    };
  }
  return {
    mode: 'exclude',
    codes: [code],
  };
};

/**
 * Evaluates the exact same HTTP failure status code predicate as backend SQL
 * (`analyticsWhere` in `usageevent/analytics.go`).
 *
 * Only checks `row.failed` paired with numeric HTTP `row.failStatusCode` (100-599).
 * Never inspects `failCode`, `headerErrorCode`, or error text.
 */
export const matchesFailureStatusCodeFilter = (
  row: { failed: boolean; failStatusCode?: number | null },
  codes?: readonly number[],
  mode: MonitoringFailureStatusCodeMode = DEFAULT_MONITORING_FAILURE_STATUS_CODE_MODE
): boolean => {
  const normalizedCodes = normalizeMonitoringFailureStatusCodes(codes);
  if (normalizedCodes.length === 0) return true;

  const statusCode = row.failStatusCode;
  const codeSet = new Set(normalizedCodes);
  const matchedFailedStatus = Boolean(
    row.failed && isValidHttpFailureStatusCode(statusCode) && codeSet.has(statusCode)
  );

  if (mode === 'include') {
    return matchedFailedStatus;
  }
  // Exclude mode: preserve all success events and all failed events with unknown status code;
  // exclude only failed events whose known HTTP status code is in the set.
  return !matchedFailedStatus;
};
