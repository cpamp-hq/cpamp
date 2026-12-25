import { describe, expect, it } from 'vitest';
import { createIndexedDbLanguagePackStorage } from './indexedDbStore';
import type { InstalledLanguagePackRecord } from './types';

const VALID_SHA = '1'.repeat(64);

function makeRecord(overrides: Partial<InstalledLanguagePackRecord> = {}): InstalledLanguagePackRecord {
  return {
    locale: 'ja-JP',
    nativeName: '日本語',
    direction: 'ltr',
    source: 'community',
    schemaVersion: 1,
    messageContractVersion: 1,
    sha256: VALID_SHA,
    size: 256,
    coverage: 0.5,
    sourceRevision: `sha256:${'2'.repeat(64)}`,
    version: '1.0.0',
    installedAt: '2026-12-24T00:00:00.000Z',
    translations: {
      common: { save: '保存' },
    },
    ...overrides,
  };
}

interface FakeIdbControl {
  readonly factory: IDBFactory;
  readonly rows: Map<string, unknown>;
  failOpenWith?: Error | 'blocked' | 'throw' | 'missing_store';
  failUpgrade?: boolean;
  failReadWith?: Error;
  failWriteWith?: Error;
  abortWriteWith?: Error;
  failDeleteWith?: Error;
}

/**
 * Deterministic in-process fake IDBFactory faithfully modeling async open,
 * upgrade, readonly/readwrite transactions, request/transaction events,
 * QuotaExceededError, blocked/error opens, and aborted transactions.
 */
function createFakeIdb(): FakeIdbControl {
  const rows = new Map<string, unknown>();
  const control: FakeIdbControl = {
    rows,
    factory: {} as IDBFactory,
  };

  const schedule = (fn: () => void) => {
    queueMicrotask(fn);
  };

  let storeCreated = false;

  const factory = {
    open(_name: string, _version?: number): IDBOpenDBRequest {
      if (control.failOpenWith === 'throw') {
        throw new DOMException('IndexedDB blocked by browser policy', 'SecurityError');
      }

      const request: Record<string, unknown> = {
        result: undefined,
        error: null,
        transaction: null,
        onupgradeneeded: null,
        onsuccess: null,
        onerror: null,
        onblocked: null,
      };

      const db: Record<string, unknown> = {
        onversionchange: null,
        onclose: null,
        objectStoreNames: {
          contains: (storeName: string) =>
            control.failOpenWith !== 'missing_store' &&
            storeCreated &&
            storeName === 'packs',
        },
        createObjectStore: (_storeName: string) => {
          if (control.failUpgrade) {
            throw new DOMException('Upgrade failed', 'VersionError');
          }
          storeCreated = true;
          return {};
        },
        close: () => {
          if (typeof db.onclose === 'function') {
            (db.onclose as () => void)();
          }
        },
        transaction: (_storeName: string, mode: IDBTransactionMode) => {
          let pendingRequests = 0;
          let failed = false;
          const tx: Record<string, unknown> = {
            error: null,
            oncomplete: null,
            onabort: null,
            onerror: null,
            abort: () => {},
            objectStore: () => {
              const finishRequest = () => {
                pendingRequests -= 1;
                if (pendingRequests === 0 && !failed) {
                  (tx.oncomplete as (() => void) | null)?.();
                }
              };
              return {
                get: (key: string) => {
                  pendingRequests += 1;
                  const req: Record<string, unknown> = {
                    result: undefined,
                    error: null,
                    onsuccess: null,
                    onerror: null,
                  };
                  schedule(() => {
                    if (control.failReadWith) {
                      failed = true;
                      req.error = control.failReadWith;
                      tx.error = control.failReadWith;
                      (req.onerror as (() => void) | null)?.();
                      (tx.onerror as (() => void) | null)?.();
                      return;
                    }
                    req.result = rows.get(key);
                    (req.onsuccess as (() => void) | null)?.();
                    finishRequest();
                  });
                  return req;
                },
                getAll: () => {
                  pendingRequests += 1;
                  const req: Record<string, unknown> = {
                    result: undefined,
                    error: null,
                    onsuccess: null,
                    onerror: null,
                  };
                  schedule(() => {
                    if (control.failReadWith) {
                      failed = true;
                      req.error = control.failReadWith;
                      tx.error = control.failReadWith;
                      (req.onerror as (() => void) | null)?.();
                      return;
                    }
                    req.result = [...rows.values()];
                    (req.onsuccess as (() => void) | null)?.();
                    finishRequest();
                  });
                  return req;
                },
                put: (value: InstalledLanguagePackRecord) => {
                  if (mode !== 'readwrite') {
                    throw new Error('readonly transaction');
                  }
                  pendingRequests += 1;
                  const req: Record<string, unknown> = {
                    result: undefined,
                    error: null,
                    onsuccess: null,
                    onerror: null,
                  };
                  schedule(() => {
                    if (control.failWriteWith) {
                      failed = true;
                      req.error = control.failWriteWith;
                      tx.error = control.failWriteWith;
                      (req.onerror as (() => void) | null)?.();
                      return;
                    }
                    if (control.abortWriteWith) {
                      failed = true;
                      tx.error = control.abortWriteWith;
                      (tx.onabort as (() => void) | null)?.();
                      return;
                    }
                    rows.set(value.locale, structuredClone(value));
                    req.result = value.locale;
                    (req.onsuccess as (() => void) | null)?.();
                    finishRequest();
                  });
                  return req;
                },
                delete: (key: string) => {
                  pendingRequests += 1;
                  const req: Record<string, unknown> = {
                    result: undefined,
                    error: null,
                    onsuccess: null,
                    onerror: null,
                  };
                  schedule(() => {
                    if (control.failDeleteWith) {
                      failed = true;
                      req.error = control.failDeleteWith;
                      tx.error = control.failDeleteWith;
                      (req.onerror as (() => void) | null)?.();
                      return;
                    }
                    rows.delete(key);
                    (req.onsuccess as (() => void) | null)?.();
                    finishRequest();
                  });
                  return req;
                },
                clear: () => {
                  pendingRequests += 1;
                  const req: Record<string, unknown> = {
                    result: undefined,
                    error: null,
                    onsuccess: null,
                    onerror: null,
                  };
                  schedule(() => {
                    rows.clear();
                    (req.onsuccess as (() => void) | null)?.();
                    finishRequest();
                  });
                  return req;
                },
              };
            },
          };
          return tx;
        },
      };

      schedule(() => {
        if (control.failOpenWith === 'blocked') {
          (request.onblocked as (() => void) | null)?.();
          return;
        }
        if (control.failOpenWith instanceof Error) {
          request.error = control.failOpenWith;
          (request.onerror as (() => void) | null)?.();
          return;
        }
        request.result = db;
        if (!storeCreated) {
          (request.onupgradeneeded as (() => void) | null)?.();
          if (control.failUpgrade) {
            return;
          }
        }
        (request.onsuccess as (() => void) | null)?.();
      });

      return request as unknown as IDBOpenDBRequest;
    },
  } as unknown as IDBFactory;

  return {
    ...control,
    get failOpenWith() {
      return control.failOpenWith;
    },
    set failOpenWith(v) {
      control.failOpenWith = v;
    },
    get failUpgrade() {
      return control.failUpgrade;
    },
    set failUpgrade(v) {
      control.failUpgrade = v;
    },
    get failReadWith() {
      return control.failReadWith;
    },
    set failReadWith(v) {
      control.failReadWith = v;
    },
    get failWriteWith() {
      return control.failWriteWith;
    },
    set failWriteWith(v) {
      control.failWriteWith = v;
    },
    get abortWriteWith() {
      return control.abortWriteWith;
    },
    set abortWriteWith(v) {
      control.abortWriteWith = v;
    },
    get failDeleteWith() {
      return control.failDeleteWith;
    },
    set failDeleteWith(v) {
      control.failDeleteWith = v;
    },
    factory,
  };
}

describe('IndexedDB Language Pack Storage (fail-soft)', () => {
  it('performs CRUD operations and strips translations when listing pack metadata', async () => {
    const idb = createFakeIdb();
    const store = createIndexedDbLanguagePackStorage({ idbFactory: idb.factory });
    expect(store.isAvailable()).toBe(true);

    const ja = makeRecord();
    const ko = makeRecord({
      locale: 'ko-KR',
      nativeName: '한국어',
      source: 'custom',
      translations: { common: { save: '저장' } },
    });

    expect((await store.putPack(ja)).ok).toBe(true);
    expect((await store.putPack(ko)).ok).toBe(true);

    const readJa = await store.getPack('ja-JP');
    expect(readJa.ok).toBe(true);
    expect(readJa.value).toEqual(ja);

    const listed = await store.listPackMetas();
    expect(listed.ok).toBe(true);
    expect(listed.value.map((m) => m.locale)).toEqual(['ja-JP', 'ko-KR']);
    expect('translations' in listed.value[0]).toBe(false);

    expect((await store.deletePack('ja-JP')).ok).toBe(true);
    expect((await store.getPack('ja-JP')).value).toBeNull();

    expect((await store.clear()).ok).toBe(true);
    expect((await store.listPackMetas()).value).toEqual([]);
    store.close?.();
  });

  it('fails soft when IndexedDB is unavailable, blocked, or throws SecurityError', async () => {
    const unavailable = createIndexedDbLanguagePackStorage({ idbFactory: null });
    expect(unavailable.isAvailable()).toBe(false);
    expect(await unavailable.getPack('ja-JP')).toMatchObject({ ok: false, unavailable: true });
    expect(await unavailable.putPack(makeRecord())).toMatchObject({ ok: false, unavailable: true });
    expect(await unavailable.listPackMetas()).toMatchObject({ ok: false, unavailable: true, value: [] });
    expect(await unavailable.deletePack('ja-JP')).toMatchObject({ ok: false, unavailable: true });

    const throwing = createFakeIdb();
    throwing.failOpenWith = 'throw';
    const throwingStore = createIndexedDbLanguagePackStorage({ idbFactory: throwing.factory });
    expect(await throwingStore.getPack('ja-JP')).toMatchObject({ ok: false, unavailable: true });

    const blocked = createFakeIdb();
    blocked.failOpenWith = 'blocked';
    const blockedStore = createIndexedDbLanguagePackStorage({ idbFactory: blocked.factory });
    expect(await blockedStore.putPack(makeRecord())).toMatchObject({ ok: false, unavailable: true });

    const versionCorrupt = createFakeIdb();
    versionCorrupt.failUpgrade = true;
    const corruptStore = createIndexedDbLanguagePackStorage({ idbFactory: versionCorrupt.factory });
    expect(await corruptStore.getPack('ja-JP')).toMatchObject({ ok: false, unavailable: true });
  });

  it('detects QuotaExceededError and aborted transactions without throwing', async () => {
    const idb = createFakeIdb();
    const store = createIndexedDbLanguagePackStorage({ idbFactory: idb.factory });

    idb.failWriteWith = new DOMException('Storage quota exceeded', 'QuotaExceededError');
    const quotaResult = await store.putPack(makeRecord());
    expect(quotaResult.ok).toBe(false);
    expect(quotaResult.quotaExceeded).toBe(true);

    idb.failWriteWith = undefined;
    idb.abortWriteWith = new DOMException('Transaction aborted', 'AbortError');
    const abortResult = await store.putPack(makeRecord());
    expect(abortResult.ok).toBe(false);
    expect(abortResult.error).toContain('aborted');
  });

  it('flags corrupted records on getPack and skips corrupted records during listPackMetas', async () => {
    const idb = createFakeIdb();
    const store = createIndexedDbLanguagePackStorage({ idbFactory: idb.factory });

    expect((await store.putPack(makeRecord())).ok).toBe(true);

    // Inject corrupted rows directly into backing store:
    // 1. Wrong schemaVersion
    idb.rows.set('fr-FR', { ...makeRecord({ locale: 'fr-FR' }), schemaVersion: 99 });
    // 2. Built-in override attempt tampered into storage
    idb.rows.set('zh-CN', makeRecord({ locale: 'zh-CN' }));
    // 3. Prototype-pollution key inside translations
    idb.rows.set('de-DE', {
      ...makeRecord({ locale: 'de-DE' }),
      translations: JSON.parse('{"__proto__":{"polluted":"x"}}'),
    });

    expect(await store.getPack('fr-FR')).toMatchObject({ ok: false, corrupted: true, value: null });
    expect(await store.getPack('zh-CN')).toMatchObject({ ok: false, corrupted: true, value: null });
    expect(await store.getPack('de-DE')).toMatchObject({ ok: false, corrupted: true, value: null });

    // Valid pack remains readable and listable despite sibling corruption.
    const metas = await store.listPackMetas();
    expect(metas.ok).toBe(true);
    expect(metas.value.map((m) => m.locale)).toEqual(['ja-JP']);
  });

  it('refuses to persist invalid or built-in records', async () => {
    const idb = createFakeIdb();
    const store = createIndexedDbLanguagePackStorage({ idbFactory: idb.factory });

    expect((await store.putPack(makeRecord({ locale: 'en' }))).ok).toBe(false);
    expect((await store.putPack(makeRecord({ locale: 'zh-CN' }))).ok).toBe(false);
    expect(idb.rows.size).toBe(0);
  });

  it('enforces single-transaction Community vs Custom conflict protection and recovers after transient open throw', async () => {
    const idb = createFakeIdb();
    idb.failOpenWith = 'throw';
    const store = createIndexedDbLanguagePackStorage({ idbFactory: idb.factory });

    // Transient open throw must fail soft WITHOUT poisoning subsequent retries.
    expect(await store.getPack('ja-JP')).toMatchObject({ ok: false, unavailable: true });
    idb.failOpenWith = undefined;

    expect(await store.putPack(makeRecord({ source: 'community' }))).toMatchObject({
      ok: true,
      replaced: false,
    });

    // Cross-source overwrite rejected inside the same readwrite transaction.
    const conflict = await store.putPack(makeRecord({ source: 'custom', nativeName: 'Custom' }), {
      allowSourceChange: false,
    });
    expect(conflict.ok).toBe(false);
    expect(conflict.conflict?.source).toBe('community');
    expect((await store.getPack('ja-JP')).value?.source).toBe('community');

    // Explicit allowSourceChange replaces cleanly.
    expect(
      await store.putPack(makeRecord({ source: 'custom', nativeName: 'Custom' }), {
        allowSourceChange: true,
      })
    ).toMatchObject({ ok: true, replaced: true });
    expect((await store.getPack('ja-JP')).value?.source).toBe('custom');

    // Cyclic corrupted record in IndexedDB fails soft without stack overflow.
    const cyclic: Record<string, unknown> = {};
    cyclic.self = cyclic;
    idb.rows.set('es-ES', { ...makeRecord({ locale: 'es-ES' }), translations: cyclic });
    expect(await store.getPack('es-ES')).toMatchObject({
      ok: false,
      corrupted: true,
      value: null,
    });
  });
});
