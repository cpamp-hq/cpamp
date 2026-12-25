/**
 * Origin-scoped IndexedDB persistence store for installed external language packs.
 *
 * All operations are strictly fail-soft: unavailable storage (private browsing,
 * blocked cookies, opaque origins), version corruption, quota exhaustion, and
 * aborted transactions resolve to structured error results instead of throwing
 * unhandled exceptions or blocking rendering.
 */

import type { LocaleResourceTree } from '../coordinator';
import { canonicalizeLocale, isBuiltInLocale, isReservedLocaleId, type LocaleId } from '../locale';
import {
  DANGEROUS_TRANSLATION_KEYS,
  LANGUAGE_PACK_SCHEMA_VERSION,
  MESSAGE_CONTRACT_LIMITS,
  MESSAGE_CONTRACT_VERSION,
} from '../messageContract';
import {
  LANGUAGE_PACK_DB_NAME,
  LANGUAGE_PACK_DB_VERSION,
  LANGUAGE_PACK_STORE_NAME,
  type InstalledLanguagePackMeta,
  type InstalledLanguagePackRecord,
  type LanguagePackStorage,
  type StorageReadResult,
  type StorageWriteOptions,
  type StorageWriteResult,
} from './types';
const FORBIDDEN_KEYS: Record<string, true> = Object.fromEntries(
  DANGEROUS_TRANSLATION_KEYS.map((key) => [key, true as const])
);

const SHA256_HEX_RE = /^[a-f0-9]{64}$/;

export interface IndexedDbLanguagePackStorageOptions {
  readonly dbName?: string;
  readonly idbFactory?: IDBFactory | null;
}

function isPlainObject(value: unknown): value is Record<string, unknown> {
  if (!value || typeof value !== 'object' || Array.isArray(value)) {
    return false;
  }
  const proto = Object.getPrototypeOf(value);
  return proto === Object.prototype || proto === null;
}

function errorMessage(error: unknown, fallback: string): string {
  if (error instanceof Error && error.message) {
    return error.message;
  }
  if (typeof error === 'object' && error !== null && 'message' in error) {
    const message = error.message;
    if (typeof message === 'string' && message) {
      return message;
    }
  }
  return fallback;
}

function isQuotaError(error: unknown): boolean {
  if (!error || typeof error !== 'object') {
    return false;
  }
  const name = 'name' in error ? String(error.name) : '';
  const message = 'message' in error ? String(error.message) : '';
  return name === 'QuotaExceededError' || /quota/i.test(message);
}

function hasForbiddenOrUnboundedTree(
  node: Record<string, unknown>,
  depth = 1,
  seen = new WeakSet<object>()
): boolean {
  if (depth > MESSAGE_CONTRACT_LIMITS.maxDepth + 1) {
    return true;
  }
  if (seen.has(node)) {
    return true;
  }
  seen.add(node);
  for (const key of Object.getOwnPropertyNames(node)) {
    if (Object.prototype.hasOwnProperty.call(FORBIDDEN_KEYS, key)) {
      return true;
    }
    const child = node[key];
    if (isPlainObject(child) && hasForbiddenOrUnboundedTree(child, depth + 1, seen)) {
      return true;
    }
  }
  return false;
}

export function toInstalledPackMeta(record: InstalledLanguagePackRecord): InstalledLanguagePackMeta {
  return {
    locale: record.locale,
    nativeName: record.nativeName,
    direction: record.direction,
    source: record.source,
    schemaVersion: record.schemaVersion,
    messageContractVersion: record.messageContractVersion,
    sha256: record.sha256,
    size: record.size,
    coverage: record.coverage,
    sourceRevision: record.sourceRevision,
    version: record.version,
    installedAt: record.installedAt,
  };
}

function parseStoredPackRecord(raw: unknown): InstalledLanguagePackRecord | null {
  if (!isPlainObject(raw)) {
    return null;
  }
  if (raw.schemaVersion !== LANGUAGE_PACK_SCHEMA_VERSION) {
    return null;
  }
  if (raw.messageContractVersion !== MESSAGE_CONTRACT_VERSION) {
    return null;
  }
  if (typeof raw.locale !== 'string') {
    return null;
  }
  const canonical = canonicalizeLocale(raw.locale);
  if (
    !canonical ||
    canonical !== raw.locale ||
    isBuiltInLocale(canonical) ||
    isReservedLocaleId(canonical)
  ) {
    return null;
  }
  if (
    typeof raw.nativeName !== 'string' ||
    !raw.nativeName.trim() ||
    raw.nativeName.length > 128
  ) {
    return null;
  }
  if (raw.direction !== 'ltr' && raw.direction !== 'rtl') {
    return null;
  }
  if (raw.source !== 'community' && raw.source !== 'custom') {
    return null;
  }
  if (typeof raw.sha256 !== 'string' || !SHA256_HEX_RE.test(raw.sha256)) {
    return null;
  }
  if (typeof raw.size !== 'number' || !Number.isInteger(raw.size) || raw.size < 1) {
    return null;
  }
  if (
    typeof raw.coverage !== 'number' ||
    !Number.isFinite(raw.coverage) ||
    raw.coverage < 0 ||
    raw.coverage > 1
  ) {
    return null;
  }
  if (raw.sourceRevision !== null && typeof raw.sourceRevision !== 'string') {
    return null;
  }
  if (raw.version !== null && typeof raw.version !== 'string') {
    return null;
  }
  if (typeof raw.installedAt !== 'string' || !raw.installedAt.trim()) {
    return null;
  }
  if (!isPlainObject(raw.translations) || hasForbiddenOrUnboundedTree(raw.translations)) {
    return null;
  }

  return {
    locale: canonical,
    nativeName: raw.nativeName.trim(),
    direction: raw.direction,
    source: raw.source,
    schemaVersion: LANGUAGE_PACK_SCHEMA_VERSION,
    messageContractVersion: MESSAGE_CONTRACT_VERSION,
    sha256: raw.sha256,
    size: raw.size,
    coverage: raw.coverage,
    sourceRevision: raw.sourceRevision,
    version: raw.version,
    installedAt: raw.installedAt,
    translations: raw.translations as LocaleResourceTree,
  };
}

function resolveIdbFactory(explicit?: IDBFactory | null): IDBFactory | null {
  if (explicit !== undefined) {
    return explicit;
  }
  try {
    return typeof indexedDB === 'undefined' ? null : indexedDB;
  } catch {
    return null;
  }
}

export function createIndexedDbLanguagePackStorage(
  options?: IndexedDbLanguagePackStorageOptions
): LanguagePackStorage {
  const dbName = options?.dbName ?? LANGUAGE_PACK_DB_NAME;
  let openPromise: Promise<IDBDatabase | null> | null = null;
  let openEpoch = 0;
  let activeDb: IDBDatabase | null = null;
  let lastOpenError: string | null = null;

  const resetConnection = () => {
    openEpoch += 1;
    openPromise = null;
    if (activeDb) {
      try {
        activeDb.close();
      } catch {
        // Ignore close errors during teardown.
      }
      activeDb = null;
    }
  };

  const openDatabase = (): Promise<IDBDatabase | null> => {
    const factory = resolveIdbFactory(options?.idbFactory);
    if (!factory || typeof factory.open !== 'function') {
      lastOpenError = 'IndexedDB is unavailable in this environment';
      return Promise.resolve(null);
    }
    if (openPromise) {
      return openPromise;
    }

    lastOpenError = null;
    let request: IDBOpenDBRequest;
    try {
      request = factory.open(dbName, LANGUAGE_PACK_DB_VERSION);
    } catch (error) {
      lastOpenError = errorMessage(error, 'IndexedDB open threw an error');
      return Promise.resolve(null);
    }

    const currentOpenEpoch = ++openEpoch;
    const pendingPromise = new Promise<IDBDatabase | null>((resolve) => {
      let settled = false;
      const finish = (db: IDBDatabase | null, err?: string) => {
        if (settled) return;
        settled = true;
        if (!db) {
          if (openEpoch === currentOpenEpoch) {
            openPromise = null;
          }
          lastOpenError = err ?? 'Failed to open language pack IndexedDB';
        }
        resolve(db);
      };
      request.onupgradeneeded = () => {
        try {
          const db = request.result;
          if (!db.objectStoreNames.contains(LANGUAGE_PACK_STORE_NAME)) {
            db.createObjectStore(LANGUAGE_PACK_STORE_NAME, { keyPath: 'locale' });
          }
        } catch (error) {
          try {
            request.transaction?.abort();
          } catch {
            // Ignore abort errors on failed schema upgrade.
          }
          finish(null, errorMessage(error, 'Failed to initialize language pack object store'));
        }
      };

      request.onerror = () => {
        finish(null, errorMessage(request.error, 'IndexedDB open failed'));
      };

      request.onblocked = () => {
        finish(null, 'IndexedDB open was blocked by another connection');
      };

      request.onsuccess = () => {
        const db = request.result;
        // If the open attempt already failed (e.g. after `onblocked`), close the
        // late connection immediately instead of leaking or caching it.
        if (settled) {
          try {
            db.close();
          } catch {
            // Ignore close errors on late connection teardown.
          }
          return;
        }
        if (!db.objectStoreNames.contains(LANGUAGE_PACK_STORE_NAME)) {
          try {
            db.close();
          } catch {
            // Ignore close error on malformed DB schema.
          }
          finish(null, 'IndexedDB language pack store is missing');
          return;
        }
        activeDb = db;
        db.onversionchange = () => {
          resetConnection();
        };
        db.onclose = () => {
          if (activeDb === db) {
            activeDb = null;
            openPromise = null;
          }
        };
        finish(db);
      };
    });

    openPromise = pendingPromise;
    return pendingPromise;
  };

  return {
    isAvailable(): boolean {
      const factory = resolveIdbFactory(options?.idbFactory);
      return Boolean(factory && typeof factory.open === 'function');
    },

    async getPack(locale: LocaleId): Promise<StorageReadResult<InstalledLanguagePackRecord | null>> {
      const canonical = canonicalizeLocale(locale);
      if (!canonical) {
        return { ok: true, value: null };
      }

      const db = await openDatabase();
      if (!db) {
        return {
          ok: false,
          value: null,
          unavailable: true,
          error: lastOpenError ?? 'IndexedDB unavailable',
        };
      }

      return new Promise<StorageReadResult<InstalledLanguagePackRecord | null>>((resolve) => {
        let settled = false;
        const done = (result: StorageReadResult<InstalledLanguagePackRecord | null>) => {
          if (settled) return;
          settled = true;
          resolve(result);
        };

        try {
          const tx = db.transaction(LANGUAGE_PACK_STORE_NAME, 'readonly');
          const store = tx.objectStore(LANGUAGE_PACK_STORE_NAME);
          const req = store.get(canonical);

          req.onsuccess = () => {
            const raw = req.result;
            if (raw === undefined || raw === null) {
              done({ ok: true, value: null });
              return;
            }
            const parsed = parseStoredPackRecord(raw);
            if (!parsed || parsed.locale !== canonical) {
              done({
                ok: false,
                value: null,
                corrupted: true,
                error: `Stored language pack for "${canonical}" is corrupted`,
              });
              return;
            }
            done({ ok: true, value: parsed });
          };

          req.onerror = () => {
            done({
              ok: false,
              value: null,
              error: errorMessage(req.error, 'IndexedDB read request failed'),
            });
          };

          tx.onabort = () => {
            done({
              ok: false,
              value: null,
              error: errorMessage(tx.error, 'IndexedDB read transaction aborted'),
            });
          };

          tx.onerror = () => {
            done({
              ok: false,
              value: null,
              error: errorMessage(tx.error, 'IndexedDB read transaction failed'),
            });
          };
        } catch (error) {
          resetConnection();
          done({
            ok: false,
            value: null,
            error: errorMessage(error, 'IndexedDB read threw an exception'),
          });
        }
      });
    },

    async listPackMetas(): Promise<StorageReadResult<InstalledLanguagePackMeta[]>> {
      const db = await openDatabase();
      if (!db) {
        return {
          ok: false,
          value: [],
          unavailable: true,
          error: lastOpenError ?? 'IndexedDB unavailable',
        };
      }

      return new Promise<StorageReadResult<InstalledLanguagePackMeta[]>>((resolve) => {
        let settled = false;
        const done = (result: StorageReadResult<InstalledLanguagePackMeta[]>) => {
          if (settled) return;
          settled = true;
          resolve(result);
        };

        try {
          const tx = db.transaction(LANGUAGE_PACK_STORE_NAME, 'readonly');
          const store = tx.objectStore(LANGUAGE_PACK_STORE_NAME);
          const req = store.getAll();

          req.onsuccess = () => {
            const rows = Array.isArray(req.result) ? req.result : [];
            const metas: InstalledLanguagePackMeta[] = [];
            for (const row of rows) {
              const parsed = parseStoredPackRecord(row);
              if (parsed) {
                metas.push(toInstalledPackMeta(parsed));
              }
            }
            metas.sort((a, b) => a.locale.localeCompare(b.locale));
            done({ ok: true, value: metas });
          };

          req.onerror = () => {
            done({
              ok: false,
              value: [],
              error: errorMessage(req.error, 'IndexedDB list request failed'),
            });
          };

          tx.onabort = () => {
            done({
              ok: false,
              value: [],
              error: errorMessage(tx.error, 'IndexedDB list transaction aborted'),
            });
          };

          tx.onerror = () => {
            done({
              ok: false,
              value: [],
              error: errorMessage(tx.error, 'IndexedDB list transaction failed'),
            });
          };
        } catch (error) {
          resetConnection();
          done({
            ok: false,
            value: [],
            error: errorMessage(error, 'IndexedDB list threw an exception'),
          });
        }
      });
    },

    async putPack(
      record: InstalledLanguagePackRecord,
      writeOptions?: StorageWriteOptions
    ): Promise<StorageWriteResult> {
      const parsed = parseStoredPackRecord(record);
      if (!parsed) {
        return {
          ok: false,
          error: 'Refused to persist invalid language pack record',
        };
      }

      if (writeOptions?.signal?.aborted) {
        return {
          ok: false,
          aborted: true,
          error: 'Language pack write was aborted',
        };
      }

      const db = await openDatabase();
      if (writeOptions?.signal?.aborted) {
        return {
          ok: false,
          aborted: true,
          error: 'Language pack write was aborted',
        };
      }
      if (!db) {
        return {
          ok: false,
          unavailable: true,
          error: lastOpenError ?? 'IndexedDB unavailable',
        };
      }

      return new Promise<StorageWriteResult>((resolve) => {
        let settled = false;
        let replaced = false;
        let conflictMeta: InstalledLanguagePackMeta | null = null;
        let conflictReason: string | null = null;
        let preconditionFailed = false;
        let abortedBeforePut = false;
        const done = (result: StorageWriteResult) => {
          if (settled) return;
          settled = true;
          resolve(result);
        };

        try {
          // Perform source-conflict inspection and write inside a single
          // `readwrite` transaction so concurrent same-origin tabs are serialized
          // by IndexedDB and cannot silently overwrite Community <-> Custom packs.
          const tx = db.transaction(LANGUAGE_PACK_STORE_NAME, 'readwrite');
          const store = tx.objectStore(LANGUAGE_PACK_STORE_NAME);
          const getReq = store.get(parsed.locale);
          let putReq: IDBRequest | null = null;

          getReq.onsuccess = () => {
            if (writeOptions?.signal?.aborted) {
              abortedBeforePut = true;
              return;
            }
            const existingRaw = getReq.result;
            const existing =
              existingRaw !== undefined && existingRaw !== null
                ? parseStoredPackRecord(existingRaw)
                : null;
            const hasExpectedExisting =
              writeOptions?.expectedExistingSha256 !== undefined ||
              writeOptions?.expectedExistingSource !== undefined;
            if (!existing) {
              if (hasExpectedExisting) {
                preconditionFailed = true;
                conflictReason = `Installed language pack "${parsed.locale}" was removed before confirmation; fresh install is required`;
                return;
              }
            } else {
              const sourceChanged = existing.source !== parsed.source;
              const expectedShaMismatch =
                writeOptions?.expectedExistingSha256 !== undefined &&
                existing.sha256 !== writeOptions.expectedExistingSha256;
              const expectedSourceMismatch =
                writeOptions?.expectedExistingSource !== undefined &&
                existing.source !== writeOptions.expectedExistingSource;
              if (sourceChanged && !writeOptions?.allowSourceChange) {
                conflictMeta = toInstalledPackMeta(existing);
                conflictReason = `Locale "${parsed.locale}" is already installed from ${conflictMeta.source}; explicit replaceExisting confirmation is required to replace with ${parsed.source}`;
                return;
              }
              if (expectedShaMismatch || expectedSourceMismatch) {
                conflictMeta = toInstalledPackMeta(existing);
                conflictReason = `Installed language pack "${parsed.locale}" changed before confirmation; fresh confirmation is required`;
                return;
              }
            }
            replaced = Boolean(existing);
            try {
              putReq = store.put(parsed);
              putReq.onerror = () => {
                const err = putReq?.error;
                done({
                  ok: false,
                  quotaExceeded: isQuotaError(err),
                  error: errorMessage(err, 'IndexedDB write request failed'),
                });
              };
            } catch (error) {
              done({
                ok: false,
                quotaExceeded: isQuotaError(error),
                error: errorMessage(error, 'IndexedDB write threw an exception'),
              });
            }
          };

          getReq.onerror = () => {
            const err = getReq.error;
            done({
              ok: false,
              quotaExceeded: isQuotaError(err),
              error: errorMessage(err, 'IndexedDB conflict-check read failed'),
            });
          };

          tx.oncomplete = () => {
            if (abortedBeforePut) {
              done({
                ok: false,
                aborted: true,
                error: 'Language pack write was aborted',
              });
              return;
            }
            if (preconditionFailed) {
              done({
                ok: false,
                preconditionFailed: true,
                error:
                  conflictReason ??
                  `Installed language pack "${parsed.locale}" was removed before confirmation; fresh install is required`,
              });
              return;
            }
            if (conflictMeta) {
              done({
                ok: false,
                conflict: conflictMeta,
                error:
                  conflictReason ??
                  `Locale "${parsed.locale}" is already installed from ${conflictMeta.source}; explicit replaceExisting confirmation is required to replace with ${parsed.source}`,
              });
              return;
            }
            done({ ok: true, replaced });
          };

          tx.onabort = () => {
            const err = tx.error ?? putReq?.error ?? getReq.error;
            done({
              ok: false,
              quotaExceeded: isQuotaError(err),
              error: errorMessage(err, 'IndexedDB write transaction aborted'),
            });
          };

          tx.onerror = () => {
            const err = tx.error ?? putReq?.error ?? getReq.error;
            done({
              ok: false,
              quotaExceeded: isQuotaError(err),
              error: errorMessage(err, 'IndexedDB write transaction failed'),
            });
          };
        } catch (error) {
          resetConnection();
          done({
            ok: false,
            quotaExceeded: isQuotaError(error),
            error: errorMessage(error, 'IndexedDB write threw an exception'),
          });
        }
      });
    },

    async deletePack(locale: LocaleId): Promise<StorageWriteResult> {
      const canonical = canonicalizeLocale(locale);
      if (!canonical) {
        return { ok: false, error: `Invalid locale id "${locale}"` };
      }

      const db = await openDatabase();
      if (!db) {
        return {
          ok: false,
          unavailable: true,
          error: lastOpenError ?? 'IndexedDB unavailable',
        };
      }

      return new Promise<StorageWriteResult>((resolve) => {
        let settled = false;
        const done = (result: StorageWriteResult) => {
          if (settled) return;
          settled = true;
          resolve(result);
        };

        try {
          const tx = db.transaction(LANGUAGE_PACK_STORE_NAME, 'readwrite');
          const store = tx.objectStore(LANGUAGE_PACK_STORE_NAME);
          const req = store.delete(canonical);

          req.onerror = () => {
            done({
              ok: false,
              error: errorMessage(req.error, 'IndexedDB delete request failed'),
            });
          };

          tx.oncomplete = () => {
            done({ ok: true });
          };

          tx.onabort = () => {
            done({
              ok: false,
              error: errorMessage(tx.error ?? req.error, 'IndexedDB delete transaction aborted'),
            });
          };

          tx.onerror = () => {
            done({
              ok: false,
              error: errorMessage(tx.error ?? req.error, 'IndexedDB delete transaction failed'),
            });
          };
        } catch (error) {
          resetConnection();
          done({
            ok: false,
            error: errorMessage(error, 'IndexedDB delete threw an exception'),
          });
        }
      });
    },

    async clear(): Promise<StorageWriteResult> {
      const db = await openDatabase();
      if (!db) {
        return {
          ok: false,
          unavailable: true,
          error: lastOpenError ?? 'IndexedDB unavailable',
        };
      }

      return new Promise<StorageWriteResult>((resolve) => {
        let settled = false;
        const done = (result: StorageWriteResult) => {
          if (settled) return;
          settled = true;
          resolve(result);
        };

        try {
          const tx = db.transaction(LANGUAGE_PACK_STORE_NAME, 'readwrite');
          const store = tx.objectStore(LANGUAGE_PACK_STORE_NAME);
          const req = store.clear();

          req.onerror = () => {
            done({
              ok: false,
              error: errorMessage(req.error, 'IndexedDB clear request failed'),
            });
          };

          tx.oncomplete = () => {
            done({ ok: true });
          };

          tx.onabort = () => {
            done({
              ok: false,
              error: errorMessage(tx.error ?? req.error, 'IndexedDB clear transaction aborted'),
            });
          };

          tx.onerror = () => {
            done({
              ok: false,
              error: errorMessage(tx.error ?? req.error, 'IndexedDB clear transaction failed'),
            });
          };
        } catch (error) {
          resetConnection();
          done({
            ok: false,
            error: errorMessage(error, 'IndexedDB clear threw an exception'),
          });
        }
      });
    },

    close(): void {
      resetConnection();
    },
  };
}
