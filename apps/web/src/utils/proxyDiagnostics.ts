const PROXY_SCHEME_PATTERN = /^[a-zA-Z][a-zA-Z0-9+.-]*:\/\//;

const SAFE_PROXY_TRANSPORT_CODES: Record<string, true> = {
  ECONNABORTED: true,
  ETIMEDOUT: true,
  ECONNREFUSED: true,
  ECONNRESET: true,
  EHOSTUNREACH: true,
  ENETUNREACH: true,
  ENOTFOUND: true,
  EAI_AGAIN: true,
  ERR_NETWORK: true,
  ERR_CANCELED: true,
  ERR_BAD_REQUEST: true,
  ERR_BAD_RESPONSE: true,
};

export const hasProxyUrlCredentials = (raw?: string | null): boolean => {
  // The directory cannot populate Panel Lite forms; leave that mode unchanged.
  if (__PANEL_LITE__ || typeof raw !== 'string') return false;
  const trimmed = raw.trim();
  if (!trimmed || trimmed.toLowerCase() === 'direct') return false;

  const withoutScheme = trimmed.replace(PROXY_SCHEME_PATTERN, '');
  const withoutNetworkPrefix = withoutScheme.replace(/^\/\//, '');
  const authority = withoutNetworkPrefix.split(/[/?#]/, 1)[0] ?? '';
  if (authority.includes('@')) return true;

  try {
    const parsed = new URL(trimmed);
    return Boolean(parsed.username || parsed.password);
  } catch {
    return false;
  }
};

export const isCredentialBearingProxyContext = (
  explicitProxyUrl?: string | null,
  ...fallbackProxyUrls: Array<string | null | undefined>
): boolean => {
  if (hasProxyUrlCredentials(explicitProxyUrl)) return true;
  if (typeof explicitProxyUrl === 'string' && explicitProxyUrl.trim() !== '') {
    return false;
  }
  return fallbackProxyUrls.some((candidate) => hasProxyUrlCredentials(candidate));
};

export const readSafeHttpStatus = (value: unknown): number | undefined =>
  typeof value === 'number' && Number.isInteger(value) && value >= 100 && value <= 599
    ? value
    : undefined;
export const readSafeErrorStatus = (error: unknown): number | undefined => {
  if (typeof error !== 'object' || error === null) return undefined;
  if ('status' in error) {
    const status = readSafeHttpStatus(error.status);
    if (status !== undefined) return status;
  }
  if ('statusCode' in error) {
    const statusCode = readSafeHttpStatus(error.statusCode);
    if (statusCode !== undefined) return statusCode;
  }
  if ('response' in error && typeof error.response === 'object' && error.response !== null && 'status' in error.response) {
    return readSafeHttpStatus(error.response.status);
  }
  return undefined;
};

const normalizeSafeTransportCode = (value: unknown): string | undefined => {
  if (typeof value !== 'string') return undefined;
  const normalized = value.trim().toUpperCase();
  return Object.prototype.hasOwnProperty.call(SAFE_PROXY_TRANSPORT_CODES, normalized)
    ? normalized
    : undefined;
};

export const readSafeErrorCode = (error: unknown): string | undefined => {
  if (typeof error !== 'object' || error === null || !('code' in error)) return undefined;
  return normalizeSafeTransportCode(error.code);
};

export const isTimeoutErrorCode = (error: unknown): boolean => {
  const code = readSafeErrorCode(error);
  return code === 'ECONNABORTED' || code === 'ETIMEDOUT';
};

export class SafeProxyFailureError extends Error {
  readonly isSafeProxyError = true as const;
  readonly status?: number;
  readonly code?: string;

  constructor(message: string, options: { status?: number; code?: string } = {}) {
    super(message);
    this.name = 'SafeProxyFailureError';
    if (options.status !== undefined) {
      this.status = options.status;
    }
    if (options.code !== undefined) {
      this.code = options.code;
    }
  }
}
export const isSafeProxyFailureError = (error: unknown): error is SafeProxyFailureError =>
  error instanceof SafeProxyFailureError ||
  (typeof error === 'object' &&
    error !== null &&
    'isSafeProxyError' in error &&
    error.isSafeProxyError === true);

export const formatSafeProxyFailure = (options: {
  statusCode?: unknown;
  code?: unknown;
  fallback: string;
}): string => {
  const safeStatus = readSafeHttpStatus(options.statusCode);
  if (safeStatus !== undefined) return `HTTP ${safeStatus}`;

  const safeCode = normalizeSafeTransportCode(options.code);
  if (safeCode) {
    return options.fallback ? `${options.fallback} (${safeCode})` : safeCode;
  }

  return options.fallback;
};

export const formatSafeProxyError = (error: unknown, fallback: string): string =>
  formatSafeProxyFailure({
    statusCode: readSafeErrorStatus(error),
    code: readSafeErrorCode(error),
    fallback,
  });

export const createSafeProxyError = (options: {
  status?: unknown;
  code?: unknown;
  fallback?: string;
}): SafeProxyFailureError => {
  const status = readSafeHttpStatus(options.status);
  const code = normalizeSafeTransportCode(options.code);
  return new SafeProxyFailureError(
    formatSafeProxyFailure({
      statusCode: status,
      code,
      fallback: options.fallback ?? 'Request failed',
    }),
    { status, code }
  );
};
