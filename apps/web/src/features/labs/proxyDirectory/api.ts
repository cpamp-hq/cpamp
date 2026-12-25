import { useMemo } from 'react';
import { PublicApiError } from '@/fullweb/publicApi';
import { useLabsAuthority } from '../LabsAuthorityContext';
import { PROXY_DIRECTORY_FEATURE } from '../proxyDirectorySlot';
import type {
  ProxyDirectoryApi,
  ProxyDirectoryItem,
  ProxyDirectorySnapshot,
  ProxyProbeResult,
} from './types';

export type { ProxyDirectoryApi } from './types';

const ITEMS = 'labs/proxy-directory/items';
const SCHEMES: Readonly<Record<string, true>> = { http: true, https: true, socks5: true, socks5h: true };
const ITEM_ID = /^[a-z0-9][a-z0-9_-]{0,63}$/;
const PROBE_ERRORS: Readonly<Record<string, true>> = {
  destination_blocked: true,
  dns_failed: true,
  connect_failed: true,
  tls_failed: true,
  handshake_failed: true,
  authentication_failed: true,
  timeout: true,
};
const DIRECTORY_ERRORS: Readonly<Record<string, true>> = {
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

export class ProxyDirectoryError extends Error {
  readonly code: string;

  constructor(code: string) {
    super('Proxy directory request failed');
    this.name = 'ProxyDirectoryError';
    this.code = DIRECTORY_ERRORS[code] === true ? code : 'labs_unavailable';
  }
}

function object(value: unknown): Record<string, unknown> {
  if (!value || typeof value !== 'object' || Array.isArray(value)) throw unavailable();
  return value as Record<string, unknown>;
}

function unavailable() {
  return new ProxyDirectoryError('labs_unavailable');
}

function isCount(value: unknown): value is number {
  return typeof value === 'number' && Number.isSafeInteger(value) && value >= 0;
}

function itemPath(id: string) {
  if (!ITEM_ID.test(id)) throw new ProxyDirectoryError('invalid_lab_request');
  return `${ITEMS}/${id}`;
}

function parseItem(raw: unknown): ProxyDirectoryItem {
  const { id, name, display_url, scheme, host, port, has_credentials, global_compatible,
    enabled, tags, note, fallback_group, updated_at_ms } = object(raw);
  if (
    typeof id !== 'string' || !ITEM_ID.test(id) || typeof name !== 'string' ||
    typeof scheme !== 'string' || SCHEMES[scheme] !== true ||
    typeof host !== 'string' || !/^[a-z0-9.:-]+$/i.test(host) ||
    !isCount(port) || port === 0 || port > 65535 ||
    display_url !== `${scheme}://${host.includes(':') ? `[${host}]` : host}:${port}` ||
    typeof has_credentials !== 'boolean' || global_compatible !== !has_credentials ||
    typeof enabled !== 'boolean' || !Array.isArray(tags) || tags.some((tag) => typeof tag !== 'string') ||
    typeof note !== 'string' || typeof fallback_group !== 'string' || !isCount(updated_at_ms)
  ) throw unavailable();

  // Project only redacted fields, even if a future server sends additional data.
  return {
    id, name, display_url, scheme: scheme as ProxyDirectoryItem['scheme'], host, port,
    has_credentials, global_compatible, enabled, tags, note, fallback_group, updated_at_ms,
  };
}

function parseSnapshot(raw: unknown): ProxyDirectorySnapshot {
  const { revision, items } = object(raw);
  if (!isCount(revision) || !Array.isArray(items) || items.length > 200) throw unavailable();
  return { revision, items: items.map(parseItem) };
}

function parseProbe(raw: unknown): ProxyProbeResult {
  const { reachable, latency_ms, tested_at_ms, error_code } = object(raw);
  if (typeof reachable !== 'boolean' || !isCount(latency_ms) || !isCount(tested_at_ms)) {
    throw unavailable();
  }
  return {
    reachable, latency_ms, tested_at_ms,
    error_code: reachable ? '' : typeof error_code === 'string' && PROBE_ERRORS[error_code] === true ? error_code : 'unknown',
  };
}

export function useProxyDirectoryApi(): ProxyDirectoryApi | null {
  const authority = useLabsAuthority();
  const request = authority?.requestForFeature;
  const feature = authority?.featuresById[PROXY_DIRECTORY_FEATURE];
  const revision = authority?.available && feature?.effective ? feature.revision : undefined;

  return useMemo(() => {
    if (__PANEL_LITE__ || !request || revision === undefined) return null;
    const run: typeof request = async (featureId, rev, operation) => {
      try {
        return await request(featureId, rev, operation);
      } catch (error) {
        // Do not return server messages, original bodies, or credential-bearing causes to UI.
        if (error instanceof ProxyDirectoryError) throw error;
        throw new ProxyDirectoryError(error instanceof PublicApiError ? error.code ?? '' : '');
      }
    };
    const api: ProxyDirectoryApi = {
      list: () => run(PROXY_DIRECTORY_FEATURE, revision, async (client, credential) =>
        parseSnapshot(await client.get(ITEMS, credential))),
      create: (input) => run(PROXY_DIRECTORY_FEATURE, revision, async (client, credential) =>
        parseSnapshot(await client.post(ITEMS, input, credential))),
      update: (id, input) => run(PROXY_DIRECTORY_FEATURE, revision, async (client, credential) =>
        parseSnapshot(await client.put(itemPath(id), input, credential))),
      remove: (id, expectedRevision) => run(PROXY_DIRECTORY_FEATURE, revision, async (client, credential) => {
        if (!client.delete) throw unavailable();
        return parseSnapshot(await client.delete(itemPath(id), { expected_revision: expectedRevision }, credential));
      }),
      resolve: (id) => run(PROXY_DIRECTORY_FEATURE, revision, async (client, credential) => {
        const { proxy_url } = object(await client.post(`${itemPath(id)}/resolve`, {}, credential));
        if (typeof proxy_url !== 'string' || !/^(?:https?|socks5h?):\/\/[^\s/?#]+$/u.test(proxy_url)) {
          throw unavailable();
        }
        return proxy_url;
      }),
      test: (id) => run(PROXY_DIRECTORY_FEATURE, revision, async (client, credential) =>
        parseProbe(await client.post(`${itemPath(id)}/test`, {}, credential))),
    };
    return api;
  }, [request, revision]);
}
