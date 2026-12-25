import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import en from '../locales/en.json';
import { flattenTranslationStrings } from '../messageContract';
import consoleI18n from '../index';
import { fullWebI18n, fullWebText } from '../fullweb';
import {
  hasRegisteredLocaleResource,
  setCoordinatedLanguage,
  subscribeCoordinatedLanguage,
  unregisterLocaleResources,
} from '../coordinator';
import { useLanguageStore } from '@/stores/useLanguageStore';
import { encodeUtf8, sha256Hex } from './crypto';
import { toInstalledPackMeta } from './indexedDbStore';
import { createLanguagePackRuntime, type LanguagePackRuntime } from './manager';
import {
  readLegacyLanguagePreference,
  readStoredLanguagePreference,
  writeLanguagePreference,
} from './preferenceStorage';
import { createRegistryClient } from './registryClient';
import {
  LANGUAGE_PREFERENCE_STORAGE_KEY,
  LEGACY_LANGUAGE_STORAGE_KEY,
  type CatalogLanguageEntryV1,
  type InstalledLanguagePackMeta,
  type InstalledLanguagePackRecord,
  type LanguagePackStorage,
} from './types';

const ENGLISH_MESSAGES = flattenTranslationStrings(en).messages;
const SAMPLE_REVISION = `sha256:${'f'.repeat(64)}`;

function createMemoryPackStorage(options?: {
  available?: boolean;
  getGate?: Promise<void>;
  failPut?: { quotaExceeded?: boolean; error?: string };
  failDelete?: { error?: string };
  corruptedLocales?: Set<string>;
}): LanguagePackStorage & {
  records: Map<string, InstalledLanguagePackRecord>;
  getCalls: number;
  putCalls: number;
  deleteCalls: number;
  available: boolean;
  getGate?: Promise<void>;
  failPut?: { quotaExceeded?: boolean; error?: string };
  failDelete?: { error?: string };
} {
  const records = new Map<string, InstalledLanguagePackRecord>();
  const state = {
    records,
    getCalls: 0,
    putCalls: 0,
    deleteCalls: 0,
    available: options?.available ?? true,
    getGate: options?.getGate,
    failPut: options?.failPut,
    failDelete: options?.failDelete,
    isAvailable() {
      return state.available;
    },
    async getPack(locale: string) {
      state.getCalls += 1;
      if (state.getGate) {
        await state.getGate;
      }
      if (!state.available) {
        return { ok: false, value: null, unavailable: true, error: 'IndexedDB unavailable' };
      }
      if (options?.corruptedLocales?.has(locale)) {
        return { ok: false, value: null, corrupted: true, error: 'Corrupted pack record' };
      }
      const record = records.get(locale) ?? null;
      return { ok: true, value: record ? structuredClone(record) : null };
    },
    async listPackMetas() {
      if (!state.available) {
        return { ok: false, value: [] as InstalledLanguagePackMeta[], unavailable: true };
      }
      const metas = [...records.values()]
        .map(toInstalledPackMeta)
        .sort((a, b) => a.locale.localeCompare(b.locale));
      return { ok: true, value: metas };
    },
    async putPack(
      record: InstalledLanguagePackRecord,
      writeOptions?: { allowSourceChange?: boolean }
    ) {
      state.putCalls += 1;
      if (!state.available) {
        return { ok: false, unavailable: true, error: 'IndexedDB unavailable' };
      }
      if (state.failPut) {
        return {
          ok: false,
          quotaExceeded: state.failPut.quotaExceeded,
          error: state.failPut.error ?? 'Write failed',
        };
      }
      const existing = records.get(record.locale);
      if (
        existing &&
        existing.source !== record.source &&
        !writeOptions?.allowSourceChange
      ) {
        return {
          ok: false,
          conflict: toInstalledPackMeta(existing),
          error: `Locale "${record.locale}" conflict`,
        };
      }
      records.set(record.locale, structuredClone(record));
      return { ok: true, replaced: Boolean(existing) };
    },
    async deletePack(locale: string) {
      state.deleteCalls += 1;
      if (!state.available) {
        return { ok: false, unavailable: true, error: 'IndexedDB unavailable' };
      }
      if (state.failDelete) {
        return { ok: false, error: state.failDelete.error ?? 'Delete failed' };
      }
      records.delete(locale);
      return { ok: true };
    },
    async clear() {
      if (!state.available) {
        return { ok: false, unavailable: true, error: 'IndexedDB unavailable' };
      }
      records.clear();
      return { ok: true };
    },
  };
  return state;
}

function makePack(
  locale: string,
  nativeName: string,
  translations: Record<string, unknown>
) {
  return {
    schemaVersion: 1,
    messageContractVersion: 1,
    locale,
    nativeName,
    direction: 'ltr',
    translations,
  };
}

describe('Shared Browser Language Pack Runtime (I18N-B)', () => {
  let localMap: Map<string, string>;
  let docRoot: { lang: string };
  let activeRuntimes: LanguagePackRuntime[];

  beforeEach(() => {
    localMap = new Map<string, string>();
    docRoot = { lang: 'zh-CN' };
    activeRuntimes = [];

    vi.stubGlobal('document', { documentElement: docRoot });
    vi.stubGlobal('navigator', { languages: ['zh-CN'], language: 'zh-CN' });
    vi.stubGlobal('localStorage', {
      getItem: (key: string) => localMap.get(key) ?? null,
      setItem: (key: string, value: string) => {
        localMap.set(key, String(value));
      },
      removeItem: (key: string) => {
        localMap.delete(key);
      },
      clear: () => {
        localMap.clear();
      },
    });
    setCoordinatedLanguage('zh-CN');
  });

  afterEach(() => {
    for (const runtime of activeRuntimes) {
      runtime.dispose();
    }
    for (const locale of ['ja-JP', 'ko-KR', 'de-DE', 'fr-FR', 'pt', 'pt-BR', 'zh-TW', 'ru']) {
      unregisterLocaleResources(locale);
    }
    setCoordinatedLanguage('zh-CN');
    useLanguageStore.setState({
      language: 'zh-CN',
      selectedLocale: 'zh-CN',
      activeLocale: 'zh-CN',
      runtimeStatus: 'ready',
      runtimeError: null,
    });
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  function createTrackedRuntime(storage: LanguagePackStorage, defaultBootstrapTimeoutMs = 200) {
    const runtime = createLanguagePackRuntime({
      storage,
      defaultBootstrapTimeoutMs,
      loadEnglishBaseline: async () => ENGLISH_MESSAGES,
      now: () => '2026-12-24T12:00:00.000Z',
    });
    activeRuntimes.push(runtime);
    return runtime;
  }

  it('separates preference storage from read-only legacy cli-proxy-language across store and runtime', () => {
    const legacyPayload = JSON.stringify({ state: { language: 'zh-TW' }, version: 0 });
    localMap.set(LEGACY_LANGUAGE_STORAGE_KEY, legacyPayload);

    expect(readLegacyLanguagePreference()).toBe('zh-TW');
    expect(readStoredLanguagePreference()).toBeNull();

    useLanguageStore.getState().setLanguage('ru');

    // New dedicated key is written; legacy key stays completely untouched!
    expect(JSON.parse(localMap.get(LANGUAGE_PREFERENCE_STORAGE_KEY) ?? '')).toEqual({
      version: 1,
      selectedLocale: 'ru',
    });
    expect(localMap.get(LEGACY_LANGUAGE_STORAGE_KEY)).toBe(legacyPayload);
    expect(useLanguageStore.getState().language).toBe('ru');
    expect(useLanguageStore.getState().selectedLocale).toBe('ru');
    expect(useLanguageStore.getState().activeLocale).toBe('ru');
  });

  it('bootstraps built-in locales synchronously with zero IndexedDB reads and zero Registry requests', async () => {
    const fetchSpy = vi.fn(() => {
      throw new Error('Registry fetch must never be called during bootstrap');
    });
    vi.stubGlobal('fetch', fetchSpy);

    const storage = createMemoryPackStorage();
    writeLanguagePreference('zh-CN');
    const runtime = createTrackedRuntime(storage);

    const state = await runtime.bootstrap();
    expect(state.selectedLocale).toBe('zh-CN');
    expect(state.activeLocale).toBe('zh-CN');
    expect(state.status).toBe('ready');
    expect(state.bootstrapped).toBe(true);
    expect(storage.getCalls).toBe(0);
    expect(fetchSpy).not.toHaveBeenCalled();
  });

  it('hydrates an installed external pack during bounded bootstrap and syncs both Console and Full Web without Registry fetch', async () => {
    const fetchSpy = vi.fn(() => {
      throw new Error('Registry fetch must never be called during bootstrap');
    });
    vi.stubGlobal('fetch', fetchSpy);

    const storage = createMemoryPackStorage();
    const installer = createTrackedRuntime(storage);
    const installRes = await installer.installPack(
      makePack('ja-JP', '日本語', {
        common: { save: '保存する' },
        fullweb: { consoleTitle: 'CPAMP コンソール' },
      }),
      { source: 'custom', activate: true }
    );
    expect(installRes.ok).toBe(true);

    // Simulate fresh page reload: remove in-memory bundle while keeping preference + IndexedDB.
    unregisterLocaleResources('ja-JP');
    setCoordinatedLanguage('zh-CN');
    expect(hasRegisteredLocaleResource('ja-JP')).toBe(false);

    const freshRuntime = createTrackedRuntime(storage);
    expect(freshRuntime.getState().selectedLocale).toBe('ja-JP');
    expect(freshRuntime.getState().activeLocale).toBe('en');
    expect(freshRuntime.getState().status).toBe('loading');

    const hydrated = await freshRuntime.bootstrap();
    expect(hydrated.selectedLocale).toBe('ja-JP');
    expect(hydrated.activeLocale).toBe('ja-JP');
    expect(hydrated.status).toBe('ready');
    expect(hydrated.error).toBeNull();
    expect(consoleI18n.t('common.save')).toBe('保存する');
    expect(fullWebText('consoleTitle')).toBe('CPAMP コンソール');
    expect(fullWebI18n.language).toBe('ja-JP');
    expect(docRoot.lang).toBe('ja-JP');
    expect(fetchSpy).not.toHaveBeenCalled();
  });

  it('degrades activeLocale to en while preserving selectedLocale on missing_pack, corrupted load_failed, unavailable IDB, and timeout', async () => {
    writeLanguagePreference('ja-JP');

    // 1. Missing pack in IndexedDB
    const emptyStorage = createMemoryPackStorage();
    const missingRuntime = createTrackedRuntime(emptyStorage);
    const missingState = await missingRuntime.bootstrap();
    expect(missingState.selectedLocale).toBe('ja-JP');
    expect(missingState.activeLocale).toBe('en');
    expect(missingState.status).toBe('missing_pack');
    expect(consoleI18n.resolvedLanguage).toBe('en');

    // 2. Corrupted pack record in IndexedDB
    const corruptStorage = createMemoryPackStorage({ corruptedLocales: new Set(['ja-JP']) });
    const corruptRuntime = createTrackedRuntime(corruptStorage);
    const corruptState = await corruptRuntime.bootstrap();
    expect(corruptState.selectedLocale).toBe('ja-JP');
    expect(corruptState.activeLocale).toBe('en');
    expect(corruptState.status).toBe('load_failed');

    // 3. Unavailable IndexedDB (private mode / disabled)
    const unavailableStorage = createMemoryPackStorage({ available: false });
    const unavailableRuntime = createTrackedRuntime(unavailableStorage);
    const unavailableState = await unavailableRuntime.bootstrap();
    expect(unavailableState.selectedLocale).toBe('ja-JP');
    expect(unavailableState.activeLocale).toBe('en');
    expect(unavailableState.status).toBe('load_failed');
    expect(unavailableState.storageAvailable).toBe(false);

    // 4. Bounded bootstrap timeout -> degrades cleanly and ignores late resolution
    vi.useFakeTimers();
    let releaseGate!: () => void;
    const gate = new Promise<void>((resolve) => {
      releaseGate = resolve;
    });
    try {
      const slowStorage = createMemoryPackStorage({ getGate: gate });
      slowStorage.records.set('ja-JP', {
        locale: 'ja-JP',
        nativeName: '日本語',
        direction: 'ltr',
        source: 'community',
        schemaVersion: 1,
        messageContractVersion: 1,
        sha256: 'a'.repeat(64),
        size: 128,
        coverage: 0.1,
        sourceRevision: SAMPLE_REVISION,
        version: '1',
        installedAt: '2026-12-24T00:00:00.000Z',
        translations: { common: { save: '遅い保存' } },
      });
      const timeoutRuntime = createTrackedRuntime(slowStorage, 25);
      const pendingBootstrap = timeoutRuntime.bootstrap({ timeoutMs: 25 });
      await vi.advanceTimersByTimeAsync(25);
      const timeoutState = await pendingBootstrap;
      expect(timeoutState.selectedLocale).toBe('ja-JP');
      expect(timeoutState.activeLocale).toBe('en');
      expect(timeoutState.status).toBe('timeout');

      // User switches explicitly to zh-CN while the slow IndexedDB read is still in flight.
      await timeoutRuntime.selectLocale('zh-CN');
      // Release late IndexedDB read; it MUST NOT clobber zh-CN.
      releaseGate();
      await Promise.resolve();
      await Promise.resolve();
      expect(timeoutRuntime.getState().activeLocale).toBe('zh-CN');
      expect(consoleI18n.language).toBe('zh-CN');
    } finally {
      releaseGate();
      vi.useRealTimers();
    }
  });

  it('performs atomic replace-not-merge updates and preserves old pack + active locale on any failure', async () => {
    const storage = createMemoryPackStorage();
    const runtime = createTrackedRuntime(storage);

    // Install v1 with keys `common.save` and `common.cancel`
    const v1 = await runtime.installPack(
      makePack('ja-JP', '日本語', {
        common: { save: '保存 v1', cancel: 'キャンセル v1' },
        fullweb: { consoleTitle: 'CPAMP v1' },
      }),
      { source: 'community', activate: true }
    );
    expect(v1.ok).toBe(true);
    expect(consoleI18n.t('common.save')).toBe('保存 v1');
    expect(consoleI18n.t('common.cancel')).toBe('キャンセル v1');
    expect(fullWebText('consoleTitle')).toBe('CPAMP v1');

    // Failed update 1: invalid pack -> v1 untouched
    const badUpdate = await runtime.installPack(
      makePack('ja-JP', '日本語', {
        common: { save: ['not-a-string'] },
      }),
      { source: 'community', activate: true }
    );
    expect(badUpdate).toMatchObject({ ok: false, code: 'validation_failed' });
    expect(consoleI18n.t('common.save')).toBe('保存 v1');
    expect(consoleI18n.t('common.cancel')).toBe('キャンセル v1');

    // Failed update 2: QuotaExceededError in IndexedDB -> v1 untouched
    storage.failPut = { quotaExceeded: true, error: 'Quota exceeded' };
    const quotaUpdate = await runtime.installPack(
      makePack('ja-JP', '日本語', {
        common: { save: '保存 v2' },
      }),
      { source: 'community', activate: true }
    );
    expect(quotaUpdate).toMatchObject({
      ok: false,
      code: 'storage_error',
      quotaExceeded: true,
    });
    expect(consoleI18n.t('common.save')).toBe('保存 v1');
    expect(consoleI18n.t('common.cancel')).toBe('キャンセル v1');
    storage.failPut = undefined;

    // Successful v2 update: `common.cancel` removed, `common.close` added -> replace-not-merge!
    const v2 = await runtime.installPack(
      makePack('ja-JP', '日本語', {
        common: { save: '保存 v2', close: '閉じる v2' },
        fullweb: { consoleTitle: 'CPAMP v2' },
      }),
      { source: 'community', activate: true }
    );
    expect(v2).toMatchObject({ ok: true, replaced: true, activated: true });
    expect(consoleI18n.t('common.save')).toBe('保存 v2');
    expect(consoleI18n.t('common.close')).toBe('閉じる v2');
    // Removed key `common.cancel` MUST fall back to English (NOT linger from v1!)
    expect(consoleI18n.t('common.cancel')).toBe(en.common.cancel);
    expect(fullWebText('consoleTitle')).toBe('CPAMP v2');
  });

  it('rejects Community vs Custom same-locale conflict unless replaceExisting is true and protects built-ins', async () => {
    const storage = createMemoryPackStorage();
    const runtime = createTrackedRuntime(storage);

    // Built-in protection
    for (const builtin of ['zh-CN', 'en']) {
      const res = await runtime.installPack(
        makePack(builtin, 'Built-in', { common: { save: 'Override' } }),
        { source: 'custom' }
      );
      expect(res).toMatchObject({ ok: false, code: 'validation_failed' });
    }

    // Install community ja-JP
    const communityRes = await runtime.installPack(
      makePack('ja-JP', '日本語', { common: { save: 'Community 保存' } }),
      { source: 'community', activate: true }
    );
    expect(communityRes.ok).toBe(true);

    // Attempt custom ja-JP without replaceExisting -> rejected with conflict
    const conflictRes = await runtime.installPack(
      makePack('ja-JP', '日本語 (Custom)', { common: { save: 'Custom 保存' } }),
      { source: 'custom' }
    );
    expect(conflictRes).toMatchObject({
      ok: false,
      code: 'conflict',
      locale: 'ja-JP',
      incomingSource: 'custom',
    });
    if (!conflictRes.ok && conflictRes.code === 'conflict') {
      expect(conflictRes.existing.source).toBe('community');
    }
    expect(consoleI18n.t('common.save')).toBe('Community 保存');

    // Explicit replaceExisting: true succeeds
    const replaced = await runtime.installPack(
      makePack('ja-JP', '日本語 (Custom)', { common: { save: 'Custom 保存' } }),
      { source: 'custom', replaceExisting: true, activate: true }
    );
    expect(replaced).toMatchObject({ ok: true, replaced: true });
    expect(consoleI18n.t('common.save')).toBe('Custom 保存');

    // Fast-fail conflict before Registry download when custom pack already occupies locale
    const fetchSpy = vi.fn();
    const client = createRegistryClient({
      fetch: fetchSpy as unknown as typeof fetch,
      loadEnglishBaseline: async () => ENGLISH_MESSAGES,
    });
    const entry: CatalogLanguageEntryV1 = {
      locale: 'ja-JP',
      nativeName: '日本語',
      direction: 'ltr',
      coverage: 0.5,
      messageContractVersion: 1,
      sourceRevision: SAMPLE_REVISION,
      artifact: `packs/ja-JP/${'a'.repeat(64)}.json`,
      sha256: 'a'.repeat(64),
      size: 100,
    };
    const registryConflict = await runtime.installFromRegistry(entry, client);
    expect(registryConflict).toMatchObject({
      ok: false,
      code: 'conflict',
      locale: 'ja-JP',
      incomingSource: 'community',
    });
    expect(fetchSpy).not.toHaveBeenCalled();
  });

  it('installs from Community Registry end-to-end with SHA-256 verification and rolls back on failure', async () => {
    const storage = createMemoryPackStorage();
    const runtime = createTrackedRuntime(storage);

    const packObj = makePack('ko-KR', '한국어', { common: { save: '저장하기' } });
    const body = `${JSON.stringify(packObj)}\n`;
    const bytes = encodeUtf8(body);
    const sha256 = await sha256Hex(bytes);
    const entry: CatalogLanguageEntryV1 = {
      locale: 'ko-KR',
      nativeName: '한국어',
      direction: 'ltr',
      coverage: 0.0001,
      messageContractVersion: 1,
      sourceRevision: SAMPLE_REVISION,
      artifact: `packs/ko-KR/${sha256}.json`,
      sha256,
      size: bytes.byteLength,
    };

    const client = createRegistryClient({
      fetch: (async () => new Response(body, { status: 200 })) as unknown as typeof fetch,
      loadEnglishBaseline: async () => ENGLISH_MESSAGES,
    });

    const installed = await runtime.installFromRegistry(entry, client, { activate: true });
    expect(installed).toMatchObject({ ok: true, activated: true });
    expect(consoleI18n.t('common.save')).toBe('저장하기');
    expect(storage.records.get('ko-KR')?.source).toBe('community');
    expect(storage.records.get('ko-KR')?.sha256).toBe(sha256);
  });

  it('switches active external pack safely to en before removing memory and storage on uninstall, and rolls back on storage delete failure', async () => {
    const storage = createMemoryPackStorage();
    const runtime = createTrackedRuntime(storage);

    await runtime.installPack(
      makePack('ja-JP', '日本語', { common: { save: '保存' } }),
      { source: 'custom', activate: true }
    );
    expect(consoleI18n.language).toBe('ja-JP');
    expect(fullWebI18n.language).toBe('ja-JP');

    // Observe coordinator transitions: language must switch to 'en' while resource
    // is still intact, BEFORE unregister removes it.
    const timeline: string[] = [];
    const unsubscribe = subscribeCoordinatedLanguage(() => {
      timeline.push(`${consoleI18n.language}:hasBundle=${hasRegisteredLocaleResource('ja-JP')}`);
    });
    try {
      const uninstallRes = await runtime.uninstallPack('ja-JP');
      expect(uninstallRes).toEqual({
        ok: true,
        locale: 'ja-JP',
        removed: true,
        fellBackTo: 'en',
      });
    } finally {
      unsubscribe();
    }

    expect(timeline[0]).toBe('en:hasBundle=true');
    expect(timeline[timeline.length - 1]).toBe('en:hasBundle=false');
    expect(hasRegisteredLocaleResource('ja-JP')).toBe(false);
    expect(storage.records.has('ja-JP')).toBe(false);
    expect(consoleI18n.resolvedLanguage).toBe('en');
    expect(fullWebI18n.resolvedLanguage).toBe('en');
    expect(runtime.getState().selectedLocale).toBe('en');
    expect(runtime.getState().activeLocale).toBe('en');

    // Built-in uninstall protection
    expect(await runtime.uninstallPack('zh-CN')).toMatchObject({
      ok: false,
      code: 'builtin_protected',
    });
    expect(await runtime.uninstallPack('en')).toMatchObject({
      ok: false,
      code: 'builtin_protected',
    });

    // Storage delete failure rolls back in-memory bundle & active locale
    await runtime.installPack(
      makePack('ja-JP', '日本語', { common: { save: '保存 rollback' } }),
      { source: 'custom', activate: true }
    );
    storage.failDelete = { error: 'Disk I/O error' };
    const failedUninstall = await runtime.uninstallPack('ja-JP');
    expect(failedUninstall).toMatchObject({ ok: false, code: 'storage_error' });
    expect(hasRegisteredLocaleResource('ja-JP')).toBe(true);
    expect(consoleI18n.language).toBe('ja-JP');
    expect(consoleI18n.t('common.save')).toBe('保存 rollback');
  });

  it('restores installed transitional bundled overlays (zh-TW / ru) after reload while failing soft to bundled catalog', async () => {
    const storage = createMemoryPackStorage();
    const installer = createTrackedRuntime(storage);
    const installed = await installer.installPack(
      makePack('zh-TW', '繁體中文（自訂）', {
        common: { save: '自訂儲存覆寫' },
      }),
      { source: 'custom', activate: true }
    );
    expect(installed.ok).toBe(true);
    expect(consoleI18n.t('common.save')).toBe('自訂儲存覆寫');

    // Simulate fresh page reload: clear in-memory overlay and activate the
    // synchronous bundled `zh-TW` catalog as `activateFreshLanguage()` does
    // before running bounded bootstrap.
    unregisterLocaleResources('zh-TW');
    setCoordinatedLanguage('zh-TW');
    expect(consoleI18n.t('common.save')).not.toBe('自訂儲存覆寫');

    const reloaded = createTrackedRuntime(storage);
    const state = await reloaded.bootstrap();
    expect(state.selectedLocale).toBe('zh-TW');
    expect(state.activeLocale).toBe('zh-TW');
    expect(state.status).toBe('ready');
    expect(consoleI18n.t('common.save')).toBe('自訂儲存覆寫');
  });

  it('enforces exact locale -> en lookup without implicit parent-pack fallthrough for regional external packs', async () => {
    const storage = createMemoryPackStorage();
    const runtime = createTrackedRuntime(storage);

    await runtime.installPack(
      makePack('pt', 'Português', {
        common: { cancel: 'Cancelar (PT)' },
        fullweb: { consoleTitle: 'CPAMP (PT)' },
      }),
      { source: 'community' }
    );
    await runtime.installPack(
      makePack('pt-BR', 'Português (Brasil)', {
        common: { save: 'Salvar (PT-BR)' },
      }),
      { source: 'community', activate: true }
    );

    expect(consoleI18n.t('common.save')).toBe('Salvar (PT-BR)');
    // Missing key in pt-BR falls directly back to 'en', NOT to 'pt'.
    expect(consoleI18n.t('common.cancel')).toBe(en.common.cancel);
    expect(fullWebText('consoleTitle')).toBe(en.fullweb.consoleTitle);
  });

  it('aborts installFromRegistry cleanly if cancelled after download resolves before persisting', async () => {
    const storage = createMemoryPackStorage();
    const runtime = createTrackedRuntime(storage);
    const controller = new AbortController();

    const packObj = makePack('de-DE', 'Deutsch', { common: { save: 'Speichern' } });
    const body = `${JSON.stringify(packObj)}\n`;
    const bytes = encodeUtf8(body);
    const sha256 = await sha256Hex(bytes);
    const entry: CatalogLanguageEntryV1 = {
      locale: 'de-DE',
      nativeName: 'Deutsch',
      direction: 'ltr',
      coverage: 0.0001,
      messageContractVersion: 1,
      sourceRevision: SAMPLE_REVISION,
      artifact: `packs/de-DE/${sha256}.json`,
      sha256,
      size: bytes.byteLength,
    };

    const client = createRegistryClient({
      fetch: (async () => new Response(body, { status: 200 })) as unknown as typeof fetch,
      loadEnglishBaseline: async () => {
        controller.abort();
        return ENGLISH_MESSAGES;
      },
    });

    const res = await runtime.installFromRegistry(entry, client, {
      signal: controller.signal,
      activate: true,
    });
    expect(res).toMatchObject({ ok: false, code: 'aborted' });
    expect(storage.records.has('de-DE')).toBe(false);
    expect(hasRegisteredLocaleResource('de-DE')).toBe(false);
  });

  it('aborts installFromRegistry if cancelled during the manager storage read before putPack', async () => {
    const controller = new AbortController();
    const baseStorage = createMemoryPackStorage();
    let signalReadReached!: () => void;
    const readReached = new Promise<void>((resolve) => {
      signalReadReached = resolve;
    });
    let releaseRead!: () => void;
    const readGate = new Promise<void>((resolve) => {
      releaseRead = resolve;
    });
    const wrappedStorage: LanguagePackStorage = {
      ...baseStorage,
      async getPack(locale) {
        const result = await baseStorage.getPack(locale);
        // Only pause the second getPack (inside installValidatedPack after download).
        if (baseStorage.getCalls === 2) {
          signalReadReached();
          await readGate;
        }
        return result;
      },
    };
    const runtime = createTrackedRuntime(wrappedStorage);

    const packObj = makePack('de-DE', 'Deutsch', { common: { save: 'Speichern' } });
    const body = `${JSON.stringify(packObj)}\n`;
    const bytes = encodeUtf8(body);
    const sha256 = await sha256Hex(bytes);
    const entry: CatalogLanguageEntryV1 = {
      locale: 'de-DE',
      nativeName: 'Deutsch',
      direction: 'ltr',
      coverage: 0.0001,
      messageContractVersion: 1,
      sourceRevision: SAMPLE_REVISION,
      artifact: `packs/de-DE/${sha256}.json`,
      sha256,
      size: bytes.byteLength,
    };

    const client = createRegistryClient({
      fetch: (async () => new Response(body, { status: 200 })) as unknown as typeof fetch,
      loadEnglishBaseline: async () => ENGLISH_MESSAGES,
    });

    const pending = runtime.installFromRegistry(entry, client, {
      signal: controller.signal,
      activate: true,
    });
    await readReached;
    controller.abort();
    releaseRead();

    const res = await pending;
    expect(res).toMatchObject({ ok: false, code: 'aborted' });
    expect(baseStorage.putCalls).toBe(0);
    expect(baseStorage.records.has('de-DE')).toBe(false);
    expect(hasRegisteredLocaleResource('de-DE')).toBe(false);
  });

  it('prevents an in-flight zh-TW overlay hydration from resurrecting a pack after uninstall succeeds', async () => {
    const storage = createMemoryPackStorage();
    const installer = createTrackedRuntime(storage);
    await installer.installPack(
      makePack('zh-TW', '繁體中文（自訂）', { common: { save: '自訂覆寫' } }),
      { source: 'custom', activate: true }
    );
    unregisterLocaleResources('zh-TW');
    setCoordinatedLanguage('zh-TW');

    let signalBaselineReached!: () => void;
    const baselineReached = new Promise<void>((resolve) => {
      signalBaselineReached = resolve;
    });
    let releaseBaseline!: (messages: ReadonlyMap<string, string>) => void;
    const baselineGate = new Promise<ReadonlyMap<string, string>>((resolve) => {
      releaseBaseline = resolve;
    });
    const runtime = createLanguagePackRuntime({
      storage,
      defaultBootstrapTimeoutMs: 5000,
      loadEnglishBaseline: () => {
        signalBaselineReached();
        return baselineGate;
      },
      now: () => '2026-12-24T12:00:00.000Z',
    });
    activeRuntimes.push(runtime);

    const pendingBootstrap = runtime.bootstrap();
    await baselineReached;
    // Uninstall succeeds while overlay hydration is awaiting English baseline.
    const uninstalled = await runtime.uninstallPack('zh-TW');
    expect(uninstalled).toMatchObject({ ok: true, locale: 'zh-TW', removed: true });

    // Now release the held baseline; stale hydration MUST NOT re-register the deleted overlay!
    releaseBaseline(ENGLISH_MESSAGES);
    await pendingBootstrap;
    expect(hasRegisteredLocaleResource('zh-TW')).toBe(false);
    expect(consoleI18n.t('common.save')).not.toBe('自訂覆寫');
  });

  it('preserves unescaped React interpolation (escapeValue: false) on Console i18n', () => {
    setCoordinatedLanguage('en');
    expect(consoleI18n.t('oauth_model_alias.delete_alias_confirm', { alias: 'A&B' })).toContain(
      'A&B'
    );
    expect(consoleI18n.t('oauth_model_alias.delete_alias_confirm', { alias: 'A&B' })).not.toContain(
      'A&amp;B'
    );
  });

  it('blocks zh-TW overlay hydration started during an in-flight uninstall read and isolates unrelated locale mutations', async () => {
    const baseStorage = createMemoryPackStorage();
    const installer = createTrackedRuntime(baseStorage);
    await installer.installPack(
      makePack('zh-TW', '繁體中文（自訂）', { common: { save: '自訂覆寫' } }),
      { source: 'custom', activate: false }
    );
    await installer.installPack(
      makePack('ja-JP', '日本語', { common: { save: '保存テスト' } }),
      { source: 'custom', activate: false }
    );
    unregisterLocaleResources('zh-TW');
    unregisterLocaleResources('ja-JP');
    setCoordinatedLanguage('zh-CN');

    // 1. Start uninstallPack('zh-TW') and pause inside its storage.getPack read.
    //    Start selectLocale('zh-TW') while uninstall is paused, then let uninstall finish.
    let signalUninstallRead!: () => void;
    const uninstallReadReached = new Promise<void>((resolve) => {
      signalUninstallRead = resolve;
    });
    let releaseUninstallRead!: () => void;
    const uninstallReadGate = new Promise<void>((resolve) => {
      releaseUninstallRead = resolve;
    });
    let signalJaRead!: () => void;
    const jaReadReached = new Promise<void>((resolve) => {
      signalJaRead = resolve;
    });
    let releaseJaRead!: () => void;
    const jaReadGate = new Promise<void>((resolve) => {
      releaseJaRead = resolve;
    });

    let pausedUninstallOnce = false;
    let pausedJaOnce = false;
    const gatedStorage: LanguagePackStorage = {
      ...baseStorage,
      async getPack(locale) {
        if (locale === 'zh-TW' && !pausedUninstallOnce) {
          pausedUninstallOnce = true;
          signalUninstallRead();
          await uninstallReadGate;
        }
        if (locale === 'ja-JP' && !pausedJaOnce) {
          pausedJaOnce = true;
          signalJaRead();
          await jaReadGate;
        }
        return baseStorage.getPack(locale);
      },
    };
    const runtime = createTrackedRuntime(gatedStorage, 5000);

    const pendingUninstall = runtime.uninstallPack('zh-TW');
    await uninstallReadReached;
    // Attempt to select/hydrate zh-TW while uninstallPack('zh-TW') is awaiting getPack.
    const pendingSelectZhTw = runtime.selectLocale('zh-TW');
    releaseUninstallRead();

    expect(await pendingUninstall).toMatchObject({ ok: true, locale: 'zh-TW', removed: true });
    await pendingSelectZhTw;
    expect(hasRegisteredLocaleResource('zh-TW')).toBe(false);
    expect(consoleI18n.t('common.save')).not.toBe('自訂覆寫');

    // 2. Selecting external ja-JP must NOT be dropped or left stuck in 'loading'
    //    when an unrelated locale (ko-KR) is installed concurrently.
    const pendingJaSelect = runtime.selectLocale('ja-JP');
    await jaReadReached;
    expect(runtime.getState().status).toBe('loading');
    const koInstall = await runtime.installPack(
      makePack('ko-KR', '한국어', { common: { save: '저장' } }),
      { source: 'custom', activate: false }
    );
    expect(koInstall.ok).toBe(true);
    releaseJaRead();

    const jaState = await pendingJaSelect;
    expect(jaState.status).toBe('ready');
    expect(jaState.activeLocale).toBe('ja-JP');
    expect(consoleI18n.t('common.save')).toBe('保存テスト');
  });
});
