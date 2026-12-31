import type { ProxyDirectoryItem, ProxyScheme } from './types';

export const PROXY_SCHEMES: readonly ProxyScheme[] = ['http', 'https', 'socks5', 'socks5h'];

const PROXY_SCHEME_MAP: Record<string, true> = {
  http: true,
  https: true,
  socks5: true,
  socks5h: true,
};
// eslint-disable-next-line no-control-regex
const CONTROL_CHAR_PATTERN = /[\u0000-\u001f\u007f]/;
const WHITESPACE_PATTERN = /\s/;
const URL_SCHEME_PATTERN = /^([a-zA-Z][a-zA-Z0-9+.-]*):\/\/(.*)$/;
const IPV6_HOSTPORT_PATTERN = /^\[([^\]]+)\]:(\d+)$/;
const DIGITS_ONLY_PATTERN = /^\d+$/;
const INLINE_CREDENTIAL_PATTERN = /^[a-zA-Z][a-zA-Z0-9+.-]*:\/\/[^/?#\\]*@/;

const KNOWN_ERROR_CODES: Record<string, true> = {
  lab_feature_disabled: true,
  lab_revision_conflict: true,
  invalid_proxy_directory_item: true,
  proxy_directory_full: true,
  proxy_directory_item_not_found: true,
  proxy_directory_item_disabled: true,
  proxy_directory_credentials_unavailable: true,
  proxy_directory_test_busy: true,
  invalid_lab_request: true,
  request_body_too_large: true,
  unsupported_media_type: true,
  labs_unavailable: true,
};

const KNOWN_PROBE_ERROR_CODES: Record<string, true> = {
  destination_blocked: true,
  dns_failed: true,
  connect_failed: true,
  tls_failed: true,
  handshake_failed: true,
  authentication_failed: true,
  timeout: true,
};
export interface ParsedProxyUrlDraft {
  readonly scheme: ProxyScheme;
  readonly host: string;
  readonly port: string;
  readonly hasCredentials: boolean;
  readonly username: string;
  readonly password: string;
}

export type ParseProxyUrlResult =
  | { readonly ok: true; readonly value: ParsedProxyUrlDraft }
  | { readonly ok: false; readonly errorKey: string };

export function isProxyScheme(value: string): value is ProxyScheme {
  return Object.prototype.hasOwnProperty.call(PROXY_SCHEME_MAP, value);
}

export function hasInlineCredentials(raw: string): boolean {
  return INLINE_CREDENTIAL_PATTERN.test(raw.trim());
}

export function normalizeHostInput(raw: string): string | null {
  if (CONTROL_CHAR_PATTERN.test(raw)) return null;
  const trimmed = raw.trim();
  if (!trimmed || WHITESPACE_PATTERN.test(trimmed)) return null;
  if (
    trimmed.includes('@') ||
    trimmed.includes('/') ||
    trimmed.includes('?') ||
    trimmed.includes('#') ||
    trimmed.includes('\\')
  ) {
    return null;
  }

  if (trimmed.startsWith('[') || trimmed.endsWith(']')) {
    if (!(trimmed.startsWith('[') && trimmed.endsWith(']'))) return null;
    const inner = trimmed.slice(1, -1);
    if (!inner || !inner.includes(':') || inner.includes('[') || inner.includes(']')) {
      return null;
    }
    return inner.toLowerCase();
  }

  if (trimmed.includes(':')) {
    // Reject host:port accidentally pasted into host field unless it looks like bare IPv6 (contains >=2 colons).
    const colonCount = (trimmed.match(/:/g) ?? []).length;
    if (colonCount < 2) return null;
    return trimmed.toLowerCase();
  }

  return trimmed.toLowerCase();
}

export function parsePortInput(raw: string): number | null {
  if (CONTROL_CHAR_PATTERN.test(raw)) return null;
  const trimmed = raw.trim();
  if (!DIGITS_ONLY_PATTERN.test(trimmed)) return null;
  const parsed = Number(trimmed);
  if (!Number.isSafeInteger(parsed) || parsed < 1 || parsed > 65535) return null;
  return parsed;
}

export function formatHostForUrl(host: string): string {
  const normalized = host.trim();
  if (normalized.includes(':') && !normalized.startsWith('[')) {
    return `[${normalized}]`;
  }
  return normalized;
}

export function buildDisplayProxyUrl(scheme: ProxyScheme, host: string, port: number): string {
  return `${scheme}://${formatHostForUrl(host.toLowerCase())}:${port}`;
}

export function buildFullProxyUrl(params: {
  scheme: ProxyScheme;
  host: string;
  port: number;
  username?: string;
  password?: string;
}): string {
  const hostPart = formatHostForUrl(params.host.toLowerCase());
  const hasUser = Boolean(params.username);
  const hasPass = Boolean(params.password);
  if (hasUser || hasPass) {
    const encodedUser = encodeURIComponent(params.username ?? '');
    const encodedPass = encodeURIComponent(params.password ?? '');
    return `${params.scheme}://${encodedUser}:${encodedPass}@${hostPart}:${params.port}`;
  }
  return `${params.scheme}://${hostPart}:${params.port}`;
}

function safeDecodeURIComponent(value: string): string | null {
  try {
    return decodeURIComponent(value);
  } catch {
    return null;
  }
}

/**
 * Parses a pasted proxy URL into structured fields without leaking the raw input
 * in any error result. Rejects control chars, internal whitespace, paths, queries,
 * fragments, unsupported schemes, and invalid/missing ports.
 */
export function parseProxyUrlDraft(raw: string): ParseProxyUrlResult {
  if (typeof raw !== 'string') {
    return { ok: false, errorKey: 'labs.proxy_directory.validation.invalid_url' };
  }
  if (CONTROL_CHAR_PATTERN.test(raw)) {
    return { ok: false, errorKey: 'labs.proxy_directory.validation.invalid_url' };
  }
  const trimmed = raw.trim();
  if (!trimmed) {
    return { ok: false, errorKey: 'labs.proxy_directory.validation.paste_empty' };
  }
  if (WHITESPACE_PATTERN.test(trimmed)) {
    return { ok: false, errorKey: 'labs.proxy_directory.validation.invalid_url' };
  }

  const schemeMatch = URL_SCHEME_PATTERN.exec(trimmed);
  if (!schemeMatch) {
    return { ok: false, errorKey: 'labs.proxy_directory.validation.invalid_url' };
  }

  const schemeCandidate = schemeMatch[1].toLowerCase();
  if (!isProxyScheme(schemeCandidate)) {
    return { ok: false, errorKey: 'labs.proxy_directory.validation.invalid_scheme' };
  }

  const authority = schemeMatch[2];
  if (
    !authority ||
    authority.includes('/') ||
    authority.includes('?') ||
    authority.includes('#') ||
    authority.includes('\\')
  ) {
    return { ok: false, errorKey: 'labs.proxy_directory.validation.invalid_url' };
  }

  let hasCredentials = false;
  let username = '';
  let password = '';
  let hostport = authority;

  const atIndex = authority.lastIndexOf('@');
  if (atIndex !== -1) {
    hasCredentials = true;
    const userinfo = authority.slice(0, atIndex);
    hostport = authority.slice(atIndex + 1);
    if (!userinfo || !hostport) {
      return { ok: false, errorKey: 'labs.proxy_directory.validation.invalid_url' };
    }
    const colonIndex = userinfo.indexOf(':');
    const rawUser = colonIndex === -1 ? userinfo : userinfo.slice(0, colonIndex);
    const rawPass = colonIndex === -1 ? '' : userinfo.slice(colonIndex + 1);
    const decodedUser = safeDecodeURIComponent(rawUser);
    const decodedPass = safeDecodeURIComponent(rawPass);
    if (decodedUser === null || decodedPass === null) {
      return { ok: false, errorKey: 'labs.proxy_directory.validation.invalid_url' };
    }
    if (!decodedUser && decodedPass) {
      return { ok: false, errorKey: 'labs.proxy_directory.validation.username_required_for_password' };
    }
    if (!decodedUser) {
      return { ok: false, errorKey: 'labs.proxy_directory.validation.invalid_url' };
    }
    username = decodedUser;
    password = decodedPass;
  }

  let rawHost = '';
  let rawPort = '';

  if (hostport.startsWith('[')) {
    const ipv6Match = IPV6_HOSTPORT_PATTERN.exec(hostport);
    if (!ipv6Match) {
      return { ok: false, errorKey: 'labs.proxy_directory.validation.invalid_url' };
    }
    rawHost = `[${ipv6Match[1]}]`;
    rawPort = ipv6Match[2];
  } else {
    const firstColon = hostport.indexOf(':');
    const lastColon = hostport.lastIndexOf(':');
    if (firstColon === -1 || firstColon !== lastColon) {
      return { ok: false, errorKey: 'labs.proxy_directory.validation.invalid_port' };
    }
    rawHost = hostport.slice(0, firstColon);
    rawPort = hostport.slice(firstColon + 1);
  }

  const normalizedHost = normalizeHostInput(rawHost);
  if (!normalizedHost) {
    return { ok: false, errorKey: 'labs.proxy_directory.validation.invalid_host' };
  }

  const parsedPort = parsePortInput(rawPort);
  if (parsedPort === null) {
    return { ok: false, errorKey: 'labs.proxy_directory.validation.invalid_port' };
  }

  return {
    ok: true,
    value: {
      scheme: schemeCandidate,
      host: normalizedHost,
      port: String(parsedPort),
      hasCredentials,
      username,
      password,
    },
  };
}

export function extractTags(raw: string): string[] {
  const seen = new Set<string>();
  const result: string[] = [];
  for (const part of raw.split(/[,\n]/)) {
    const trimmed = part.trim();
    if (!trimmed) continue;
    const key = trimmed.toLowerCase();
    if (seen.has(key)) continue;
    seen.add(key);
    result.push(trimmed);
  }
  return result;
}

export function matchesProxyDirectoryQuery(item: ProxyDirectoryItem, query: string): boolean {
  const needle = query.trim().toLowerCase();
  if (!needle) return true;
  if (item.name.toLowerCase().includes(needle)) return true;
  if (item.display_url.toLowerCase().includes(needle)) return true;
  if (item.host.toLowerCase().includes(needle)) return true;
  if (String(item.port).includes(needle)) return true;
  if (item.scheme.toLowerCase().includes(needle)) return true;
  if (item.note.toLowerCase().includes(needle)) return true;
  if (item.fallback_group.toLowerCase().includes(needle)) return true;
  return item.tags.some((tag) => tag.toLowerCase().includes(needle));
}

export function hasEndpointChanged(
  item: Pick<ProxyDirectoryItem, 'scheme' | 'host' | 'port'>,
  next: { scheme: ProxyScheme; host: string | null; port: number | null }
): boolean {
  if (next.scheme !== item.scheme) return true;
  if (next.host === null || next.host !== item.host.toLowerCase()) return true;
  if (next.port === null || next.port !== item.port) return true;
  return false;
}

export function resolveErrorCodeMessageKey(
  code: string | undefined,
  fallbackKey: string
): string {
  if (code && Object.prototype.hasOwnProperty.call(KNOWN_ERROR_CODES, code)) {
    return `labs.proxy_directory.errors.${code}`;
  }
  return fallbackKey;
}

export function resolveProbeErrorMessageKey(code: string): string {
  if (Object.prototype.hasOwnProperty.call(KNOWN_PROBE_ERROR_CODES, code)) {
    return `labs.proxy_directory.probe_errors.${code}`;
  }
  return 'labs.proxy_directory.probe_errors.unknown';
}
