// eslint-disable-next-line no-control-regex
const CONTROL_CHAR_PATTERN = /[\u0000-\u001f\u007f]/;
const WHITESPACE_PATTERN = /\s/;
const URL_SCHEME_PATTERN = /^([a-zA-Z][a-zA-Z0-9+.-]*):\/\/(.*)$/;
const DIGITS_ONLY_PATTERN = /^\d+$/;
const INLINE_CREDENTIAL_PATTERN = /^[a-zA-Z][a-zA-Z0-9+.-]*:\/\/[^/?#\\]*@/;
const EMBEDDED_CREDENTIAL_URL_PATTERN =
  /([a-zA-Z][a-zA-Z0-9+.-]*:\/\/)([^/\s?#\\@]+@)([^\s/?#\\]+)/g;

const SUPPORTED_OAUTH_PROXY_SCHEMES: Record<string, true> = {
  http: true,
  https: true,
  socks5: true,
  socks5h: true,
};

export type OAuthProxyValidationResult =
  | { readonly ok: true; readonly normalized: string }
  | { readonly ok: false; readonly errorKey: string };

export function hasOAuthProxyCredentials(raw?: string | null): boolean {
  if (typeof raw !== 'string') return false;
  const trimmed = raw.trim();
  if (!trimmed || trimmed.toLowerCase() === 'direct') return false;
  if (INLINE_CREDENTIAL_PATTERN.test(trimmed)) return true;
  try {
    const parsed = new URL(trimmed);
    return Boolean(parsed.username || parsed.password);
  } catch {
    return false;
  }
}

export function maskOAuthProxyUrl(raw?: string | null): string {
  if (typeof raw !== 'string') return '';
  const trimmed = raw.trim();
  if (!trimmed) return '';
  if (trimmed.toLowerCase() === 'direct') return 'direct';

  const schemeMatch = URL_SCHEME_PATTERN.exec(trimmed);
  if (schemeMatch) {
    const scheme = schemeMatch[1].toLowerCase();
    const rest = schemeMatch[2];
    const authority = rest.split(/[/?#\\]/, 1)[0] ?? '';
    const atIndex = authority.lastIndexOf('@');
    const hostPort = atIndex >= 0 ? authority.slice(atIndex + 1) : authority;
    if (hostPort) {
      return `${scheme}://${hostPort}`;
    }
  }

  try {
    const parsed = new URL(trimmed);
    const scheme = parsed.protocol.replace(/:$/, '').toLowerCase();
    if (!scheme || !parsed.hostname) return '***';
    const host =
      parsed.hostname.includes(':') && !parsed.hostname.startsWith('[')
        ? `[${parsed.hostname}]`
        : parsed.hostname;
    const port = parsed.port ? `:${parsed.port}` : '';
    return `${scheme}://${host}${port}`;
  } catch {
    return '***';
  }
}

function parseExplicitPort(rawPort: string): number | null {
  if (!DIGITS_ONLY_PATTERN.test(rawPort)) return null;
  const port = Number(rawPort);
  if (!Number.isSafeInteger(port) || port < 1 || port > 65535) return null;
  return port;
}

/**
 * Validates a per-attempt OAuth proxy URL against CPA v8 StartOAuthV8 rules
 * (`http`, `https`, `socks5`, `socks5h`; no `direct`; no query/fragment/non-root
 * path; valid port when present and required port for `socks5`/`socks5h`).
 * Error keys never echo back raw input or credentials.
 */
export function validateOAuthProxyUrl(raw: string): OAuthProxyValidationResult {
  if (typeof raw !== 'string') {
    return { ok: false, errorKey: 'auth_login.proxy_error_invalid' };
  }
  if (CONTROL_CHAR_PATTERN.test(raw)) {
    return { ok: false, errorKey: 'auth_login.proxy_error_invalid' };
  }
  const trimmed = raw.trim();
  if (!trimmed) {
    return { ok: true, normalized: '' };
  }
  if (WHITESPACE_PATTERN.test(trimmed)) {
    return { ok: false, errorKey: 'auth_login.proxy_error_invalid' };
  }
  if (trimmed.toLowerCase() === 'direct') {
    return { ok: false, errorKey: 'auth_login.proxy_error_direct_unsupported' };
  }

  const schemeMatch = URL_SCHEME_PATTERN.exec(trimmed);
  if (!schemeMatch) {
    return { ok: false, errorKey: 'auth_login.proxy_error_invalid' };
  }

  const scheme = schemeMatch[1].toLowerCase();
  if (!Object.prototype.hasOwnProperty.call(SUPPORTED_OAUTH_PROXY_SCHEMES, scheme)) {
    return { ok: false, errorKey: 'auth_login.proxy_error_scheme' };
  }

  const remainder = schemeMatch[2];
  if (
    !remainder ||
    remainder.includes('?') ||
    remainder.includes('#') ||
    remainder.includes('\\')
  ) {
    return { ok: false, errorKey: 'auth_login.proxy_error_invalid' };
  }

  const slashIndex = remainder.indexOf('/');
  const authority = slashIndex === -1 ? remainder : remainder.slice(0, slashIndex);
  const path = slashIndex === -1 ? '' : remainder.slice(slashIndex);
  if (!authority || (path !== '' && path !== '/')) {
    return { ok: false, errorKey: 'auth_login.proxy_error_invalid' };
  }

  let hostPort = authority;
  const atIndex = authority.lastIndexOf('@');
  if (atIndex !== -1) {
    const userinfo = authority.slice(0, atIndex);
    hostPort = authority.slice(atIndex + 1);
    if (!userinfo || !hostPort) {
      return { ok: false, errorKey: 'auth_login.proxy_error_invalid' };
    }
    const colonIndex = userinfo.indexOf(':');
    const rawUser = colonIndex === -1 ? userinfo : userinfo.slice(0, colonIndex);
    const rawPass = colonIndex === -1 ? '' : userinfo.slice(colonIndex + 1);
    try {
      decodeURIComponent(rawUser);
      decodeURIComponent(rawPass);
    } catch {
      return { ok: false, errorKey: 'auth_login.proxy_error_invalid' };
    }
  }

  if (hostPort.endsWith(':')) {
    return { ok: false, errorKey: 'auth_login.proxy_error_invalid' };
  }

  let explicitPort: number | null = null;
  if (hostPort.startsWith('[')) {
    const closeBracket = hostPort.indexOf(']');
    if (closeBracket <= 1) {
      return { ok: false, errorKey: 'auth_login.proxy_error_invalid' };
    }
    const afterBracket = hostPort.slice(closeBracket + 1);
    if (afterBracket) {
      if (!afterBracket.startsWith(':')) {
        return { ok: false, errorKey: 'auth_login.proxy_error_invalid' };
      }
      explicitPort = parseExplicitPort(afterBracket.slice(1));
      if (explicitPort === null) {
        return { ok: false, errorKey: 'auth_login.proxy_error_port' };
      }
    }
  } else {
    const firstColon = hostPort.indexOf(':');
    const lastColon = hostPort.lastIndexOf(':');
    if (firstColon !== -1) {
      if (firstColon !== lastColon) {
        return { ok: false, errorKey: 'auth_login.proxy_error_invalid' };
      }
      explicitPort = parseExplicitPort(hostPort.slice(firstColon + 1));
      if (explicitPort === null) {
        return { ok: false, errorKey: 'auth_login.proxy_error_port' };
      }
    }
  }

  if ((scheme === 'socks5' || scheme === 'socks5h') && explicitPort === null) {
    return { ok: false, errorKey: 'auth_login.proxy_error_socks_port_required' };
  }

  try {
    const parsed = new URL(trimmed);
    if (!parsed.hostname) {
      return { ok: false, errorKey: 'auth_login.proxy_error_invalid' };
    }
    if (parsed.search || parsed.hash || (parsed.pathname && parsed.pathname !== '/')) {
      return { ok: false, errorKey: 'auth_login.proxy_error_invalid' };
    }
  } catch {
    return { ok: false, errorKey: 'auth_login.proxy_error_invalid' };
  }

  return { ok: true, normalized: trimmed };
}

export function normalizeOAuthProxyUrlForCompare(raw?: string | null): string {
  if (typeof raw !== 'string') return '';
  const trimmed = raw.trim();
  if (!trimmed) return '';
  try {
    const parsed = new URL(trimmed);
    const scheme = parsed.protocol.replace(/:$/, '').toLowerCase();
    const host =
      parsed.hostname.includes(':') && !parsed.hostname.startsWith('[')
        ? `[${parsed.hostname.toLowerCase()}]`
        : parsed.hostname.toLowerCase();
    const explicitPort = parsed.port ? `:${parsed.port}` : '';
    const auth =
      parsed.username || parsed.password
        ? `${parsed.username}${parsed.password ? `:${parsed.password}` : ''}@`
        : '';
    const path = parsed.pathname && parsed.pathname !== '/' ? parsed.pathname : '';
    return `${scheme}://${auth}${host}${explicitPort}${path}${parsed.search}${parsed.hash}`;
  } catch {
    return trimmed;
  }
}

export function areOAuthProxyUrlsEquivalent(
  expectedRaw?: string | null,
  actualRaw?: string | null
): boolean {
  return normalizeOAuthProxyUrlForCompare(expectedRaw) === normalizeOAuthProxyUrlForCompare(actualRaw);
}

function readExplicitRecordAuthIndex(record: Record<string, unknown>): string {
  const raw = record.authIndex ?? record.auth_index ?? record['auth-index'];
  if (typeof raw === 'number' && Number.isFinite(raw)) return String(raw);
  if (typeof raw === 'string' && raw.trim()) return raw.trim();
  return '';
}

/**
 * Extracts `proxy_url` from a downloaded credential JSON document.
 * For single-object credentials, returns the trimmed proxy URL (`''` when absent).
 * For multi-credential JSON arrays, requires an explicit, unique `authIndex`
 * on matching entries (never substitutes array position) and returns
 * `{ found: false }` whenever the target cannot be identified uniquely.
 */
export function extractCredentialProxyUrl(
  rawText: string,
  authIndex?: string | number | null
): { readonly found: true; readonly proxyUrl: string } | { readonly found: false } {
  let parsed: unknown;
  try {
    parsed = JSON.parse(rawText.trim());
  } catch {
    return { found: false };
  }

  if (!parsed || typeof parsed !== 'object') {
    return { found: false };
  }

  if (!Array.isArray(parsed)) {
    const record = parsed as Record<string, unknown>;
    const rawProxy = record.proxy_url ?? record.proxyUrl ?? record['proxy-url'];
    return {
      found: true,
      proxyUrl: typeof rawProxy === 'string' ? rawProxy.trim() : '',
    };
  }

  const targetAuthIndex =
    authIndex === undefined || authIndex === null ? '' : String(authIndex).trim();
  if (!targetAuthIndex) {
    return { found: false };
  }

  const matches = parsed.filter(
    (entry): entry is Record<string, unknown> =>
      Boolean(entry && typeof entry === 'object' && !Array.isArray(entry)) &&
      readExplicitRecordAuthIndex(entry as Record<string, unknown>) === targetAuthIndex
  );
  if (matches.length !== 1) {
    return { found: false };
  }
  const rawProxy = matches[0].proxy_url ?? matches[0].proxyUrl ?? matches[0]['proxy-url'];
  return {
    found: true,
    proxyUrl: typeof rawProxy === 'string' ? rawProxy.trim() : '',
  };
}

const SAFE_ERROR_CODE_PATTERN = /^[A-Z0-9_]{2,40}$/;

/**
 * Extracts a safe, non-sensitive HTTP status or machine error code (e.g. "HTTP 405",
 * "ECONNREFUSED") without returning arbitrary response prose.
 */
export function extractSafeOAuthErrorDetail(error: unknown): string {
  if (typeof error === 'object' && error !== null) {
    if ('status' in error && typeof error.status === 'number' && Number.isFinite(error.status)) {
      return `HTTP ${Math.trunc(error.status)}`;
    }
    if (
      'code' in error &&
      typeof error.code === 'string' &&
      SAFE_ERROR_CODE_PATTERN.test(error.code.trim())
    ) {
      return error.code.trim();
    }
  }
  return '';
}

/**
 * Redacts the active proxy URL (and any inline URL credentials) from server or
 * transport error messages before rendering or displaying notifications.
 */
export function sanitizeOAuthErrorMessage(message: string, rawProxyUrl?: string): string {
  let sanitized = message;
  const trimmedProxy = typeof rawProxyUrl === 'string' ? rawProxyUrl.trim() : '';
  if (trimmedProxy) {
    const masked = maskOAuthProxyUrl(trimmedProxy) || '***';
    if (sanitized.includes(trimmedProxy)) {
      sanitized = sanitized.split(trimmedProxy).join(masked);
    }
    try {
      const parsed = new URL(trimmedProxy);
      const secrets = new Set<string>();
      for (const rawSecret of [parsed.password, parsed.username]) {
        if (!rawSecret) continue;
        secrets.add(rawSecret);
        try {
          const decoded = decodeURIComponent(rawSecret);
          if (decoded) secrets.add(decoded);
        } catch {
          // ignore malformed percent encoding
        }
      }
      if (parsed.username && parsed.password) {
        secrets.add(`${parsed.username}:${parsed.password}`);
      }
      for (const secret of Array.from(secrets).sort((a, b) => b.length - a.length)) {
        if (secret.length >= 2 && sanitized.includes(secret)) {
          sanitized = sanitized.split(secret).join('***');
        }
      }
    } catch {
      // ignore unparseable proxy URL
    }
  }
  return sanitized.replace(EMBEDDED_CREDENTIAL_URL_PATTERN, '$1$3');
}
