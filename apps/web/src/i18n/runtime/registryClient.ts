/**
 * On-demand Community Language Pack Registry client.
 *
 * Strictly opt-in: never invoked during normal startup, language menu open,
 * or regular page rendering. Enforces HTTPS, same-origin relative artifact
 * paths, `catalog-v1` schema validation, byte limits, SHA-256 content
 * verification via Web Crypto, and full Language Pack v1 contract validation.
 */

import { canonicalizeLocale, isBuiltInLocale, isReservedLocaleId } from '../locale';
import { MESSAGE_CONTRACT_LIMITS, MESSAGE_CONTRACT_VERSION } from '../messageContract';
import { sha256Hex } from './crypto';
import {
  DEFAULT_REGISTRY_BASE_URL,
  DEFAULT_REGISTRY_TIMEOUT_MS,
  MAX_CATALOG_BYTES,
  type CatalogLanguageEntryV1,
  type LanguagePackV1,
  type RegistryCatalogV1,
} from './types';
import {
  loadDefaultEnglishBaseline,
  validateLanguagePackArtifact,
  validateRegistryCatalogV1,
} from './validator';

const SHA256_HEX_RE = /^[a-f0-9]{64}$/;
const RELATIVE_PACK_PATH_RE = /^packs\/([^/]+)\/([a-f0-9]{64})\.json$/;

export interface RegistryRequestOptions {
  readonly signal?: AbortSignal;
  readonly timeoutMs?: number;
}

export interface RegistryClientOptions {
  readonly baseUrl?: string;
  readonly fetch?: typeof globalThis.fetch;
  readonly timeoutMs?: number;
  readonly loadEnglishBaseline?: () => Promise<ReadonlyMap<string, string>>;
}

export type FetchCatalogResult =
  | {
      readonly ok: true;
      readonly catalog: RegistryCatalogV1;
    }
  | {
      readonly ok: false;
      readonly code:
        | 'invalid_base_url'
        | 'network_error'
        | 'timeout'
        | 'aborted'
        | 'http_error'
        | 'size_exceeded'
        | 'invalid_json'
        | 'invalid_catalog'
        | 'cross_origin_response';
      readonly status?: number;
      readonly message: string;
      readonly errors?: readonly string[];
    };

export type DownloadLanguagePackResult =
  | {
      readonly ok: true;
      readonly pack: LanguagePackV1;
      readonly sha256: string;
      readonly size: number;
      readonly coverage: number;
      readonly sourceRevision: string;
    }
  | {
      readonly ok: false;
      readonly code:
        | 'invalid_base_url'
        | 'invalid_entry'
        | 'invalid_artifact_url'
        | 'cross_origin_response'
        | 'network_error'
        | 'timeout'
        | 'aborted'
        | 'http_error'
        | 'size_exceeded'
        | 'size_mismatch'
        | 'sha256_unavailable'
        | 'sha256_mismatch'
        | 'invalid_utf8'
        | 'invalid_json'
        | 'validation_failed';
      readonly status?: number;
      readonly expected?: string;
      readonly actual?: string;
      readonly message: string;
      readonly errors?: readonly string[];
    };

export interface RegistryClient {
  readonly baseUrl: string;
  fetchCatalog(options?: RegistryRequestOptions): Promise<FetchCatalogResult>;
  downloadLanguagePack(
    entry: CatalogLanguageEntryV1,
    options?: RegistryRequestOptions
  ): Promise<DownloadLanguagePackResult>;
}

/**
 * Validates and normalizes the Community Registry base URL.
 * Requires HTTPS with no embedded credentials, query string, or fragment.
 */
export function normalizeRegistryBaseUrl(rawUrl: string): URL {
  let parsed: URL;
  try {
    parsed = new URL(rawUrl);
  } catch {
    throw new Error(`Invalid registry base URL: ${rawUrl}`);
  }
  if (parsed.protocol !== 'https:') {
    throw new Error(`Registry base URL must use HTTPS: ${rawUrl}`);
  }
  if (parsed.username || parsed.password) {
    throw new Error('Registry base URL must not contain credentials');
  }
  if (parsed.search || parsed.hash) {
    throw new Error('Registry base URL must not contain query or hash components');
  }
  if (!parsed.pathname.endsWith('/')) {
    parsed.pathname = `${parsed.pathname}/`;
  }
  return parsed;
}

/**
 * Validates that a catalog artifact path is a strict same-origin relative path
 * (`packs/<locale>/<sha256>.json`) under the Registry base URL, rejecting
 * third-party origins, protocol-relative URLs, non-HTTPS schemes, `..` traversal,
 * encoded slashes, query strings, and fragments.
 */
export function resolveSameOriginPackUrl(
  baseUrl: URL,
  artifactPath: string,
  expected?: { readonly locale?: string; readonly sha256?: string }
): URL {
  if (typeof artifactPath !== 'string' || !artifactPath) {
    throw new Error('Artifact path must be a non-empty relative path');
  }
  if (
    artifactPath.startsWith('/') ||
    artifactPath.startsWith('\\') ||
    artifactPath.includes('://') ||
    artifactPath.includes('\\') ||
    artifactPath.includes('?') ||
    artifactPath.includes('#') ||
    artifactPath.includes('%') ||
    /(^|\/)\.\.?(\/|$)/.test(artifactPath)
  ) {
    throw new Error(`Artifact path must be a clean relative Registry path: ${artifactPath}`);
  }

  const match = RELATIVE_PACK_PATH_RE.exec(artifactPath);
  if (!match) {
    throw new Error(
      `Artifact path must match packs/<locale>/<sha256>.json: ${artifactPath}`
    );
  }
  const [, pathLocale, pathSha] = match;
  if (expected?.locale && pathLocale !== expected.locale) {
    throw new Error(
      `Artifact locale path "${pathLocale}" does not match entry locale "${expected.locale}"`
    );
  }
  if (expected?.sha256 && pathSha !== expected.sha256) {
    throw new Error('Artifact filename digest does not match entry sha256');
  }

  const resolved = new URL(artifactPath, baseUrl);
  if (resolved.protocol !== 'https:') {
    throw new Error('Resolved artifact URL must use HTTPS');
  }
  if (resolved.origin !== baseUrl.origin) {
    throw new Error('Resolved artifact URL must be same-origin with Registry');
  }
  if (!resolved.pathname.startsWith(baseUrl.pathname)) {
    throw new Error('Resolved artifact URL escapes Registry base path');
  }
  if (resolved.search || resolved.hash) {
    throw new Error('Resolved artifact URL must not contain query or hash');
  }
  return resolved;
}

function isSameOriginHttpsResponseUrl(responseUrl: string, baseUrl: URL): boolean {
  if (!responseUrl) {
    return true;
  }
  try {
    const parsed = new URL(responseUrl);
    return (
      parsed.protocol === 'https:' &&
      parsed.origin === baseUrl.origin &&
      parsed.pathname.startsWith(baseUrl.pathname)
    );
  } catch {
    return false;
  }
}

interface CombinedAbort {
  readonly signal: AbortSignal;
  readonly didTimeout: () => boolean;
  readonly cleanup: () => void;
}

function createCombinedAbort(
  timeoutMs: number,
  externalSignal?: AbortSignal
): CombinedAbort {
  const controller = new AbortController();
  let timedOut = false;

  const onExternalAbort = () => {
    controller.abort(externalSignal?.reason);
  };

  if (externalSignal) {
    if (externalSignal.aborted) {
      controller.abort(externalSignal.reason);
    } else {
      externalSignal.addEventListener('abort', onExternalAbort, { once: true });
    }
  }

  const clampedTimeout = Number.isFinite(timeoutMs) && timeoutMs > 0 ? timeoutMs : DEFAULT_REGISTRY_TIMEOUT_MS;
  const timer = setTimeout(() => {
    timedOut = true;
    controller.abort(new Error(`Registry request timed out after ${clampedTimeout}ms`));
  }, clampedTimeout);

  return {
    signal: controller.signal,
    didTimeout: () => timedOut,
    cleanup: () => {
      clearTimeout(timer);
      if (externalSignal) {
        externalSignal.removeEventListener('abort', onExternalAbort);
      }
    },
  };
}

class SizeExceededError extends Error {
  constructor(maxBytes: number) {
    super(`Response payload exceeds ${maxBytes} bytes`);
    this.name = 'SizeExceededError';
  }
}

function createAbortError(message = 'Registry request was aborted'): Error {
  const err = new Error(message);
  err.name = 'AbortError';
  return err;
}

function raceWithAbort<T>(promise: Promise<T>, signal: AbortSignal): Promise<T> {
  if (signal.aborted) {
    void promise.catch(() => {});
    return Promise.reject(createAbortError());
  }
  return new Promise<T>((resolve, reject) => {
    const onAbort = () => {
      reject(createAbortError());
    };
    signal.addEventListener('abort', onAbort, { once: true });
    promise.then(
      (value) => {
        signal.removeEventListener('abort', onAbort);
        resolve(value);
      },
      (error: unknown) => {
        signal.removeEventListener('abort', onAbort);
        reject(error);
      }
    );
  });
}

async function readBoundedBytes(response: Response, maxBytes: number): Promise<Uint8Array> {
  const contentLengthHeader = response.headers?.get?.('content-length');
  if (contentLengthHeader) {
    const declared = Number(contentLengthHeader);
    if (Number.isFinite(declared) && declared > maxBytes) {
      throw new SizeExceededError(maxBytes);
    }
  }

  const body = response.body;
  if (body && typeof body.getReader === 'function') {
    const reader = body.getReader();
    const chunks: Uint8Array[] = [];
    let total = 0;
    try {
      while (true) {
        const { done, value } = await reader.read();
        if (done) break;
        if (!value) continue;
        total += value.byteLength;
        if (total > maxBytes) {
          try {
            await reader.cancel();
          } catch {
            // Ignore stream cancellation failures.
          }
          throw new SizeExceededError(maxBytes);
        }
        chunks.push(value);
      }
    } finally {
      try {
        reader.releaseLock();
      } catch {
        // Ignore lock release failures.
      }
    }
    const combined = new Uint8Array(total);
    let offset = 0;
    for (const chunk of chunks) {
      combined.set(chunk, offset);
      offset += chunk.byteLength;
    }
    return combined;
  }

  const buffer = await response.arrayBuffer();
  if (buffer.byteLength > maxBytes) {
    throw new SizeExceededError(maxBytes);
  }
  return new Uint8Array(buffer);
}

function classifyFetchError(
  error: unknown,
  abortState: CombinedAbort,
  externalSignal?: AbortSignal
): { code: 'timeout' | 'aborted' | 'network_error'; message: string } {
  if (abortState.didTimeout()) {
    return { code: 'timeout', message: 'Registry request timed out' };
  }
  if (externalSignal?.aborted || (error instanceof Error && error.name === 'AbortError')) {
    return { code: 'aborted', message: 'Registry request was aborted' };
  }
  const detail = error instanceof Error && error.message ? error.message : String(error);
  return { code: 'network_error', message: `Registry request failed: ${detail}` };
}

export function createRegistryClient(options?: RegistryClientOptions): RegistryClient {
  const baseUrl = normalizeRegistryBaseUrl(options?.baseUrl ?? DEFAULT_REGISTRY_BASE_URL);
  const defaultTimeoutMs = options?.timeoutMs ?? DEFAULT_REGISTRY_TIMEOUT_MS;
  const resolveFetch = (): typeof globalThis.fetch | null => {
    if (options?.fetch) {
      return options.fetch;
    }
    return typeof globalThis.fetch === 'function' ? globalThis.fetch.bind(globalThis) : null;
  };
  const loadBaseline = options?.loadEnglishBaseline ?? loadDefaultEnglishBaseline;

  return {
    baseUrl: baseUrl.toString(),

    async fetchCatalog(requestOptions?: RegistryRequestOptions): Promise<FetchCatalogResult> {
      const fetchImpl = resolveFetch();
      if (!fetchImpl) {
        return {
          ok: false,
          code: 'network_error',
          message: 'Fetch API is unavailable in this environment',
        };
      }

      const catalogUrl = new URL('catalog.json', baseUrl);
      const abortState = createCombinedAbort(
        requestOptions?.timeoutMs ?? defaultTimeoutMs,
        requestOptions?.signal
      );

      try {
        let response: Response;
        try {
          response = await fetchImpl(catalogUrl.toString(), {
            method: 'GET',
            cache: 'no-cache',
            redirect: 'error',
            signal: abortState.signal,
          });
        } catch (error) {
          const classified = classifyFetchError(error, abortState, requestOptions?.signal);
          return { ok: false, ...classified };
        }

        if (!isSameOriginHttpsResponseUrl(response.url, baseUrl)) {
          return {
            ok: false,
            code: 'cross_origin_response',
            message: 'Registry catalog response resolved outside the configured HTTPS origin',
          };
        }

        if (!response.ok) {
          return {
            ok: false,
            code: 'http_error',
            status: response.status,
            message: `Registry catalog request failed with HTTP ${response.status}`,
          };
        }

        let rawBytes: Uint8Array;
        try {
          rawBytes = await raceWithAbort(
            readBoundedBytes(response, MAX_CATALOG_BYTES),
            abortState.signal
          );
        } catch (error) {
          if (error instanceof SizeExceededError) {
            return { ok: false, code: 'size_exceeded', message: error.message };
          }
          const classified = classifyFetchError(error, abortState, requestOptions?.signal);
          return { ok: false, ...classified };
        }

        if (abortState.signal.aborted) {
          const classified = classifyFetchError(
            createAbortError(),
            abortState,
            requestOptions?.signal
          );
          return { ok: false, ...classified };
        }

        let parsed: unknown;
        try {
          const decoded = new TextDecoder('utf-8', { fatal: true }).decode(rawBytes);
          parsed = JSON.parse(decoded);
        } catch (error) {
          const detail = error instanceof Error ? error.message : String(error);
          return {
            ok: false,
            code: 'invalid_json',
            message: `Registry catalog JSON is malformed: ${detail}`,
          };
        }

        const validation = validateRegistryCatalogV1(parsed);
        if (!validation.ok) {
          return {
            ok: false,
            code: 'invalid_catalog',
            message: `Registry catalog failed schema validation: ${validation.errors[0] ?? 'unknown error'}`,
            errors: validation.errors,
          };
        }
        return { ok: true, catalog: validation.catalog };
      } finally {
        abortState.cleanup();
      }
    },

    async downloadLanguagePack(
      entry: CatalogLanguageEntryV1,
      requestOptions?: RegistryRequestOptions
    ): Promise<DownloadLanguagePackResult> {
      const canonical = canonicalizeLocale(entry?.locale);
      if (
        !canonical ||
        canonical !== entry.locale ||
        isBuiltInLocale(canonical) ||
        isReservedLocaleId(canonical)
      ) {
        return {
          ok: false,
          code: 'invalid_entry',
          message: `Catalog entry locale "${String(entry?.locale)}" is invalid or protected`,
        };
      }
      if (entry.messageContractVersion !== MESSAGE_CONTRACT_VERSION) {
        return {
          ok: false,
          code: 'invalid_entry',
          message: `Unsupported messageContractVersion: ${String(entry.messageContractVersion)}`,
        };
      }
      if (typeof entry.sha256 !== 'string' || !SHA256_HEX_RE.test(entry.sha256)) {
        return {
          ok: false,
          code: 'invalid_entry',
          message: 'Catalog entry sha256 must be a 64-character lowercase hex digest',
        };
      }
      if (
        typeof entry.size !== 'number' ||
        !Number.isInteger(entry.size) ||
        entry.size < 1 ||
        entry.size > MESSAGE_CONTRACT_LIMITS.maxPackBytes
      ) {
        return {
          ok: false,
          code: 'invalid_entry',
          message: `Catalog entry size must be between 1 and ${MESSAGE_CONTRACT_LIMITS.maxPackBytes} bytes`,
        };
      }

      let packUrl: URL;
      try {
        packUrl = resolveSameOriginPackUrl(baseUrl, entry.artifact, {
          locale: canonical,
          sha256: entry.sha256,
        });
      } catch (error) {
        return {
          ok: false,
          code: 'invalid_artifact_url',
          message: error instanceof Error ? error.message : String(error),
        };
      }

      const fetchImpl = resolveFetch();
      if (!fetchImpl) {
        return {
          ok: false,
          code: 'network_error',
          message: 'Fetch API is unavailable in this environment',
        };
      }

      const abortState = createCombinedAbort(
        requestOptions?.timeoutMs ?? defaultTimeoutMs,
        requestOptions?.signal
      );

      try {
        let response: Response;
        try {
          response = await fetchImpl(packUrl.toString(), {
            method: 'GET',
            cache: 'force-cache',
            redirect: 'error',
            signal: abortState.signal,
          });
        } catch (error) {
          const classified = classifyFetchError(error, abortState, requestOptions?.signal);
          return { ok: false, ...classified };
        }

        if (!isSameOriginHttpsResponseUrl(response.url, baseUrl)) {
          return {
            ok: false,
            code: 'cross_origin_response',
            message: 'Language pack response resolved outside the configured HTTPS origin',
          };
        }

        if (!response.ok) {
          return {
            ok: false,
            code: 'http_error',
            status: response.status,
            message: `Language pack download failed with HTTP ${response.status}`,
          };
        }

        let rawBytes: Uint8Array;
        try {
          rawBytes = await raceWithAbort(
            readBoundedBytes(response, MESSAGE_CONTRACT_LIMITS.maxPackBytes),
            abortState.signal
          );
        } catch (error) {
          if (error instanceof SizeExceededError) {
            return { ok: false, code: 'size_exceeded', message: error.message };
          }
          const classified = classifyFetchError(error, abortState, requestOptions?.signal);
          return { ok: false, ...classified };
        }

        if (rawBytes.byteLength !== entry.size) {
          return {
            ok: false,
            code: 'size_mismatch',
            expected: String(entry.size),
            actual: String(rawBytes.byteLength),
            message: `Language pack byte size mismatch: expected ${entry.size}, received ${rawBytes.byteLength}`,
          };
        }

        let actualSha256: string;
        try {
          actualSha256 = await raceWithAbort(sha256Hex(rawBytes), abortState.signal);
        } catch (error) {
          if (abortState.signal.aborted) {
            const classified = classifyFetchError(error, abortState, requestOptions?.signal);
            return { ok: false, ...classified };
          }
          return {
            ok: false,
            code: 'sha256_unavailable',
            message: error instanceof Error ? error.message : String(error),
          };
        }

        if (actualSha256 !== entry.sha256) {
          return {
            ok: false,
            code: 'sha256_mismatch',
            expected: entry.sha256,
            actual: actualSha256,
            message: `Language pack SHA-256 mismatch for "${canonical}"`,
          };
        }

        let decoded: string;
        try {
          decoded = new TextDecoder('utf-8', { fatal: true }).decode(rawBytes);
        } catch (error) {
          const detail = error instanceof Error ? error.message : String(error);
          return {
            ok: false,
            code: 'invalid_utf8',
            message: `Language pack payload is not valid UTF-8: ${detail}`,
          };
        }

        let parsed: unknown;
        try {
          parsed = JSON.parse(decoded);
        } catch (error) {
          const detail = error instanceof Error ? error.message : String(error);
          return {
            ok: false,
            code: 'invalid_json',
            message: `Language pack JSON is malformed: ${detail}`,
          };
        }

        let englishBaseline: ReadonlyMap<string, string>;
        try {
          englishBaseline = await raceWithAbort(loadBaseline(), abortState.signal);
        } catch (error) {
          if (abortState.signal.aborted) {
            const classified = classifyFetchError(error, abortState, requestOptions?.signal);
            return { ok: false, ...classified };
          }
          const detail = error instanceof Error ? error.message : String(error);
          return {
            ok: false,
            code: 'validation_failed',
            message: `Unable to load English baseline for validation: ${detail}`,
            errors: [detail],
          };
        }

        if (abortState.signal.aborted) {
          const classified = classifyFetchError(
            createAbortError(),
            abortState,
            requestOptions?.signal
          );
          return { ok: false, ...classified };
        }

        const validation = validateLanguagePackArtifact(parsed, englishBaseline, {
          rawByteLength: rawBytes.byteLength,
        });
        if (!validation.ok) {
          return {
            ok: false,
            code: 'validation_failed',
            message: `Language pack failed validation: ${validation.errors[0] ?? 'unknown error'}`,
            errors: validation.errors,
          };
        }

        if (validation.pack.locale !== canonical) {
          return {
            ok: false,
            code: 'validation_failed',
            message: `Language pack locale "${validation.pack.locale}" does not match catalog locale "${canonical}"`,
            errors: [
              `Language pack locale "${validation.pack.locale}" does not match catalog locale "${canonical}"`,
            ],
          };
        }

        if (abortState.signal.aborted) {
          const classified = classifyFetchError(
            createAbortError(),
            abortState,
            requestOptions?.signal
          );
          return { ok: false, ...classified };
        }

        return {
          ok: true,
          pack: validation.pack,
          sha256: actualSha256,
          size: rawBytes.byteLength,
          coverage: validation.coverage,
          sourceRevision: entry.sourceRevision,
        };
      } finally {
        abortState.cleanup();
      }
    },
  };
}
