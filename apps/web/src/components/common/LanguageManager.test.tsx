import { act, create, type ReactTestInstance, type ReactTestRenderer } from 'react-test-renderer';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type * as ReactDomModule from 'react-dom';
import en from '@/i18n/locales/en.json';
import {
  getCoordinatedLanguage,
  setCoordinatedLanguage,
  unregisterLocaleResources,
} from '@/i18n/coordinator';
import { flattenTranslationStrings, MESSAGE_CONTRACT_LIMITS } from '@/i18n/messageContract';
import { sha256Hex } from '@/i18n/runtime/crypto';
import { toInstalledPackMeta } from '@/i18n/runtime/indexedDbStore';
import { createLanguagePackRuntime, type LanguagePackRuntime } from '@/i18n/runtime/manager';
import type {
  DownloadLanguagePackResult,
  FetchCatalogResult,
  RegistryClient,
} from '@/i18n/runtime/registryClient';
import type {
  CatalogLanguageEntryV1,
  InstalledLanguagePackRecord,
  LanguagePackStorage,
  LanguagePackV1,
  RegistryCatalogV1,
} from '@/i18n/runtime/types';
import { LanguageManagerDialog } from './LanguageManagerDialog';
import { LanguageSwitcher } from './LanguageSwitcher';

vi.mock('react-dom', async () => {
  const actual = await vi.importActual<typeof ReactDomModule>('react-dom');
  return { ...actual, createPortal: (node: unknown) => node };
});

Reflect.set(globalThis, 'IS_REACT_ACT_ENVIRONMENT', true);

const EN_BASELINE = flattenTranslationStrings(en as Record<string, unknown>).messages;

function createMemoryStorage(
  initial: InstalledLanguagePackRecord[] = [],
  options?: { available?: boolean }
): LanguagePackStorage & { records: Map<string, InstalledLanguagePackRecord> } {
  const records = new Map<string, InstalledLanguagePackRecord>(
    initial.map((record) => [record.locale, record])
  );
  const available = options?.available ?? true;

  return {
    records,
    isAvailable: () => available,
    async getPack(locale) {
      if (!available) {
        return { ok: false, value: null, unavailable: true, error: 'IndexedDB unavailable' };
      }
      return { ok: true, value: records.get(locale) ?? null };
    },
    async listPackMetas() {
      if (!available) {
        return { ok: false, value: [], unavailable: true, error: 'IndexedDB unavailable' };
      }
      const metas = [...records.values()]
        .map((record) => toInstalledPackMeta(record))
        .sort((a, b) => a.locale.localeCompare(b.locale));
      return { ok: true, value: metas };
    },
    async putPack(record, writeOptions) {
      if (writeOptions?.signal?.aborted) {
        return { ok: false, aborted: true, error: 'Language pack write was aborted' };
      }
      if (!available) {
        return { ok: false, unavailable: true, error: 'IndexedDB unavailable' };
      }
      const existing = records.get(record.locale);
      const hasExpectedExisting =
        writeOptions?.expectedExistingSha256 !== undefined ||
        writeOptions?.expectedExistingSource !== undefined;
      if (!existing && hasExpectedExisting) {
        return {
          ok: false,
          preconditionFailed: true,
          error: `Installed language pack "${record.locale}" was removed before confirmation`,
        };
      }
      if (existing) {
        const sourceChanged = existing.source !== record.source;
        const expectedShaMismatch =
          writeOptions?.expectedExistingSha256 !== undefined &&
          existing.sha256 !== writeOptions.expectedExistingSha256;
        const expectedSourceMismatch =
          writeOptions?.expectedExistingSource !== undefined &&
          existing.source !== writeOptions.expectedExistingSource;
        if (
          (sourceChanged && !writeOptions?.allowSourceChange) ||
          expectedShaMismatch ||
          expectedSourceMismatch
        ) {
          return {
            ok: false,
            conflict: toInstalledPackMeta(existing),
            error: `Locale "${record.locale}" conflict`,
          };
        }
      }
      records.set(record.locale, record);
      return { ok: true, replaced: Boolean(existing) };
    },
    async deletePack(locale) {
      if (!available) {
        return { ok: false, unavailable: true, error: 'IndexedDB unavailable' };
      }
      records.delete(locale);
      return { ok: true };
    },
    async clear() {
      records.clear();
      return { ok: true };
    },
  };
}

function makePack(
  locale: string,
  nativeName: string,
  translations: Record<string, unknown> = {
    common: { save: `Save (${locale})` },
    language_manager: { dialog_title: `Language Manager (${locale})` },
  }
): LanguagePackV1 {
  return {
    schemaVersion: 1,
    messageContractVersion: 1,
    locale,
    nativeName,
    direction: 'ltr',
    translations,
  };
}

async function makeInstalledRecord(
  pack: LanguagePackV1,
  source: 'community' | 'custom',
  overrides?: Partial<InstalledLanguagePackRecord>
): Promise<InstalledLanguagePackRecord> {
  const serialized = JSON.stringify(pack);
  const digest = overrides?.sha256 ?? (await sha256Hex(serialized));
  return {
    locale: pack.locale,
    nativeName: pack.nativeName,
    direction: pack.direction,
    source,
    schemaVersion: 1,
    messageContractVersion: 1,
    sha256: digest,
    size: new TextEncoder().encode(serialized).byteLength,
    coverage: 0.72,
    sourceRevision: source === 'community' ? 'sha256:' + 'a'.repeat(64) : null,
    version: source === 'community' ? 'sha256:' + 'a'.repeat(64) : null,
    installedAt: '2026-12-24T00:00:00.000Z',
    translations: pack.translations,
    ...overrides,
  };
}

function makeCatalogEntry(
  pack: LanguagePackV1,
  sha256: string,
  overrides?: Partial<CatalogLanguageEntryV1>
): CatalogLanguageEntryV1 {
  return {
    locale: pack.locale,
    nativeName: pack.nativeName,
    direction: pack.direction,
    coverage: 0.85,
    messageContractVersion: 1,
    sourceRevision: `sha256:${'b'.repeat(64)}`,
    artifact: `packs/${pack.locale}/${sha256}.json`,
    sha256,
    size: new TextEncoder().encode(JSON.stringify(pack)).byteLength,
    ...overrides,
  };
}

function textOf(node: ReactTestInstance): string {
  return node.children
    .map((child) => (typeof child === 'string' ? child : textOf(child)))
    .join('');
}

function findByTestId(root: ReactTestInstance, testId: string): ReactTestInstance {
  return root.findByProps({ 'data-testid': testId });
}

function queryAllByTestId(root: ReactTestInstance, testId: string): ReactTestInstance[] {
  return root.findAllByProps({ 'data-testid': testId });
}

function makeMockFile(
  name: string,
  content: string | Uint8Array,
  sizeOverride?: number
): File {
  const bytes = typeof content === 'string' ? new TextEncoder().encode(content) : content;
  return {
    name,
    size: sizeOverride ?? bytes.byteLength,
    type: 'application/json',
    arrayBuffer: async () => bytes.slice().buffer,
    text: async () => new TextDecoder('utf-8').decode(bytes),
  } as unknown as File;
}

describe('LanguageSwitcher and LanguageManagerDialog (I18N-D)', () => {
  const storedPrefs = new Map<string, string>();
  const docElement = {
    lang: 'en',
    style: {} as Record<string, string>,
    classList: { add: vi.fn(), remove: vi.fn(), toggle: vi.fn() },
    setAttribute: vi.fn(),
    removeAttribute: vi.fn(),
  };
  let runtime: LanguagePackRuntime | null = null;
  let renderer: ReactTestRenderer | null = null;

  beforeEach(() => {
    storedPrefs.clear();
    docElement.lang = 'en';
    vi.stubGlobal('localStorage', {
      getItem: (key: string) => storedPrefs.get(key) ?? null,
      setItem: (key: string, value: string) => {
        storedPrefs.set(key, value);
      },
      removeItem: (key: string) => {
        storedPrefs.delete(key);
      },
      clear: () => {
        storedPrefs.clear();
      },
    });
    vi.stubGlobal('document', {
      documentElement: docElement,
      body: { style: {} },
      activeElement: null,
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
    });
    setCoordinatedLanguage('en');
  });

  afterEach(async () => {
    if (renderer) {
      await act(async () => {
        renderer?.unmount();
      });
      renderer = null;
    }
    runtime?.dispose();
    runtime = null;
    unregisterLocaleResources('ja-JP');
    unregisterLocaleResources('fr-FR');
    unregisterLocaleResources('de-DE');
    setCoordinatedLanguage('en');
    vi.unstubAllGlobals();
  });

  function createRuntime(storage: LanguagePackStorage): LanguagePackRuntime {
    runtime = createLanguagePackRuntime({
      storage,
      loadEnglishBaseline: async () => EN_BASELINE,
    });
    return runtime;
  }

  it('lists built-in, transitional, and installed external packs with Community/Custom tags and makes zero Registry requests', async () => {
    const jaPack = makePack('ja-JP', '日本語');
    const frPack = makePack('fr-FR', 'Français');
    const storage = createMemoryStorage([
      await makeInstalledRecord(jaPack, 'community'),
      await makeInstalledRecord(frPack, 'custom'),
    ]);
    const rt = createRuntime(storage);
    await rt.refreshInstalledPacks();

    const fetchSpy = vi.fn();
    vi.stubGlobal('fetch', fetchSpy);

    const registryClient: RegistryClient = {
      baseUrl: 'https://cpamp-hq.github.io/locales/',
      fetchCatalog: vi.fn<RegistryClient['fetchCatalog']>(),
      downloadLanguagePack: vi.fn<RegistryClient['downloadLanguagePack']>(),
    };

    await act(async () => {
      renderer = create(
        <LanguageSwitcher
          variant="fullweb"
          runtime={rt}
          registryClient={registryClient}
          loadManagerDialog={async () => LanguageManagerDialog}
        />
      );
    });

    // Normal mount makes zero Registry requests.
    expect(fetchSpy).not.toHaveBeenCalled();
    expect(registryClient.fetchCatalog).not.toHaveBeenCalled();

    // Open quick switcher menu.
    await act(async () => {
      findByTestId(renderer!.root, 'language-switcher-trigger').props.onClick();
      await Promise.resolve();
    });

    expect(fetchSpy).not.toHaveBeenCalled();
    expect(registryClient.fetchCatalog).not.toHaveBeenCalled();

    const options = renderer!.root.findAll(
      (node) => node.type === 'button' && node.props.role === 'menuitemradio'
    );
    expect(options.map((opt) => opt.props['data-locale'])).toEqual([
      'zh-CN',
      'zh-TW',
      'en',
      'ru',
      'fr-FR',
      'ja-JP',
    ]);

    const jaOption = renderer!.root.findByProps({ role: 'menuitemradio', 'data-locale': 'ja-JP' });
    expect(textOf(jaOption)).toContain('日本語');
    expect(textOf(findByTestId(renderer!.root, 'language-source-ja-JP'))).toBe('Community');

    const frOption = renderer!.root.findByProps({ role: 'menuitemradio', 'data-locale': 'fr-FR' });
    expect(textOf(frOption)).toContain('Français');
    expect(textOf(findByTestId(renderer!.root, 'language-source-fr-FR'))).toBe('Custom');

    // Footer separator + Manage languages… trigger present.
    expect(renderer!.root.findByProps({ role: 'separator' })).toBeTruthy();
    expect(textOf(findByTestId(renderer!.root, 'manage-languages-trigger'))).toContain(
      'Manage languages'
    );

    // Selecting an installed external pack activates it with zero Registry calls.
    await act(async () => {
      jaOption.props.onClick();
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(rt.getState().activeLocale).toBe('ja-JP');
    expect(fetchSpy).not.toHaveBeenCalled();
    expect(registryClient.fetchCatalog).not.toHaveBeenCalled();
  });

  it('shows degraded fallback indicator in switcher and recovery actions in Language Manager', async () => {
    // Persist a selected external locale that does not exist in IndexedDB.
    storedPrefs.set(
      'cpamp-language-preference-v1',
      JSON.stringify({ version: 1, selectedLocale: 'ja-JP' })
    );
    const storage = createMemoryStorage([]);
    const rt = createRuntime(storage);
    await rt.bootstrap();

    expect(rt.getState().status).toBe('missing_pack');
    expect(rt.getState().selectedLocale).toBe('ja-JP');
    expect(rt.getState().activeLocale).toBe('en');

    const jaPack = makePack('ja-JP', '日本語');
    const jaHash = '1'.repeat(64);
    const jaEntry = makeCatalogEntry(jaPack, jaHash);
    const catalog: RegistryCatalogV1 = {
      schemaVersion: 1,
      messageContractVersion: 1,
      sourceRevision: `sha256:${'b'.repeat(64)}`,
      languages: [jaEntry],
    };

    const registryClient: RegistryClient = {
      baseUrl: 'https://cpamp-hq.github.io/locales/',
      fetchCatalog: vi.fn(async (): Promise<FetchCatalogResult> => ({ ok: true, catalog })),
      downloadLanguagePack: vi.fn(
        async (): Promise<DownloadLanguagePackResult> => ({
          ok: true,
          pack: jaPack,
          sha256: jaHash,
          size: jaEntry.size,
          coverage: jaEntry.coverage,
          sourceRevision: jaEntry.sourceRevision,
        })
      ),
    };

    await act(async () => {
      renderer = create(
        <LanguageSwitcher
          variant="navbar"
          runtime={rt}
          registryClient={registryClient}
          loadManagerDialog={async () => LanguageManagerDialog}
        />
      );
    });

    // Degraded dot visible on trigger; still zero Registry fetches.
    expect(findByTestId(renderer!.root, 'language-switcher-degraded-dot')).toBeTruthy();
    expect(registryClient.fetchCatalog).not.toHaveBeenCalled();

    // Open menu -> degraded notice shown.
    await act(async () => {
      findByTestId(renderer!.root, 'language-switcher-trigger').props.onClick();
      await Promise.resolve();
    });
    expect(textOf(findByTestId(renderer!.root, 'language-switcher-degraded-notice'))).toContain(
      'ja-JP'
    );

    // Open Language Manager -> fetches catalog on demand and shows degraded banner + reinstall CTA.
    await act(async () => {
      findByTestId(renderer!.root, 'manage-languages-trigger').props.onClick();
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(registryClient.fetchCatalog).toHaveBeenCalledTimes(1);
    expect(textOf(findByTestId(renderer!.root, 'language-manager-degraded-banner'))).toContain(
      'ja-JP'
    );
    expect(findByTestId(renderer!.root, 'degraded-reinstall-btn')).toBeTruthy();
    expect(findByTestId(renderer!.root, 'degraded-switch-builtin-btn')).toBeTruthy();

    // One-click Reinstall downloads, validates, installs, and restores ja-JP as active.
    await act(async () => {
      findByTestId(renderer!.root, 'degraded-reinstall-btn').props.onClick();
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(rt.getState().status).toBe('ready');
    expect(rt.getState().activeLocale).toBe('ja-JP');
    expect(queryAllByTestId(renderer!.root, 'language-manager-degraded-banner')).toHaveLength(0);
  });

  it('fetches Community catalog on demand, displays non-official trust notice, supports install, update, cancel, and active-pack removal fallback', async () => {
    const jaPackV1 = makePack('ja-JP', '日本語', {
      common: { save: '保存v1' },
    });
    const jaPackV2 = makePack('ja-JP', '日本語', {
      common: { save: '保存v2' },
    });
    const hashV1 = 'a'.repeat(64);
    const hashV2 = 'b'.repeat(64);
    const entryV1 = makeCatalogEntry(jaPackV1, hashV1);
    const entryV2 = makeCatalogEntry(jaPackV2, hashV2);

    const dePack = makePack('de-DE', 'Deutsch');
    const deHash = 'c'.repeat(64);
    const deEntry = makeCatalogEntry(dePack, deHash);

    let currentCatalog: RegistryCatalogV1 = {
      schemaVersion: 1,
      messageContractVersion: 1,
      sourceRevision: `sha256:${'d'.repeat(64)}`,
      languages: [entryV1, deEntry],
    };

    let abortObserved = false;
    const registryClient: RegistryClient = {
      baseUrl: 'https://cpamp-hq.github.io/locales/',
      fetchCatalog: vi.fn(async (): Promise<FetchCatalogResult> => ({
        ok: true,
        catalog: currentCatalog,
      })),
      downloadLanguagePack: vi.fn(
        async (entry, options): Promise<DownloadLanguagePackResult> => {
          if (entry.locale === 'de-DE') {
            return new Promise<DownloadLanguagePackResult>((resolve) => {
              options?.signal?.addEventListener('abort', () => {
                abortObserved = true;
                resolve({ ok: false, code: 'aborted', message: 'aborted' });
              });
            });
          }
          const pack = entry.sha256 === hashV2 ? jaPackV2 : jaPackV1;
          return {
            ok: true,
            pack,
            sha256: entry.sha256,
            size: entry.size,
            coverage: entry.coverage,
            sourceRevision: entry.sourceRevision,
          };
        }
      ),
    };

    const storage = createMemoryStorage([]);
    const rt = createRuntime(storage);

    await act(async () => {
      renderer = create(
        <LanguageManagerDialog
          open={true}
          onClose={vi.fn()}
          runtime={rt}
          registryClient={registryClient}
        />
      );
      await Promise.resolve();
      await Promise.resolve();
    });

    // Trust notice explicitly clarifies community maintenance and SHA-256 integrity-only scope.
    const trustNotice = textOf(findByTestId(renderer!.root, 'community-trust-notice'));
    expect(trustNotice).toContain('cpamp-hq/locales');
    expect(trustNotice).toContain('SHA-256');
    expect(trustNotice).toContain('do not imply official translation endorsement');

    // Install ja-JP v1.
    await act(async () => {
      findByTestId(renderer!.root, 'community-install-ja-JP').props.onClick();
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(rt.getState().installedPacks.map((p) => p.locale)).toEqual(['ja-JP']);
    expect(rt.getState().installedPacks[0].sha256).toBe(hashV1);

    // Activate ja-JP from installed list.
    await act(async () => {
      findByTestId(renderer!.root, 'installed-use-ja-JP').props.onClick();
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(rt.getState().activeLocale).toBe('ja-JP');
    expect(getCoordinatedLanguage('en')).toBe('ja-JP');

    // Refresh catalog with ja-JP v2 -> Update available -> Update cleanly.
    currentCatalog = {
      ...currentCatalog,
      languages: [entryV2, deEntry],
    };
    await act(async () => {
      findByTestId(renderer!.root, 'community-refresh-btn').props.onClick();
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(findByTestId(renderer!.root, 'community-update-ja-JP')).toBeTruthy();

    await act(async () => {
      findByTestId(renderer!.root, 'community-update-ja-JP').props.onClick();
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(rt.getState().installedPacks[0].sha256).toBe(hashV2);

    // Cancel an in-flight download for de-DE cleanly.
    await act(async () => {
      findByTestId(renderer!.root, 'community-install-de-DE').props.onClick();
      await Promise.resolve();
    });
    expect(findByTestId(renderer!.root, 'community-cancel-de-DE')).toBeTruthy();
    await act(async () => {
      findByTestId(renderer!.root, 'community-cancel-de-DE').props.onClick();
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(abortObserved).toBe(true);
    expect(rt.getState().installedPacks.some((p) => p.locale === 'de-DE')).toBe(false);

    // Removing the currently active ja-JP pack safely falls back to en immediately.
    await act(async () => {
      findByTestId(renderer!.root, 'installed-remove-ja-JP').props.onClick();
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(rt.getState().activeLocale).toBe('en');
    expect(rt.getState().selectedLocale).toBe('en');
    expect(rt.getState().installedPacks).toHaveLength(0);
    expect(getCoordinatedLanguage('en')).toBe('en');
  });

  it('handles Registry failure without affecting built-in switching, installed packs, or local Custom import', async () => {
    const storage = createMemoryStorage([]);
    const rt = createRuntime(storage);

    const fetchCatalog = vi.fn<RegistryClient['fetchCatalog']>().mockResolvedValue({
      ok: false,
      code: 'timeout',
      message: 'Registry request timed out',
    });
    const registryClient: RegistryClient = {
      baseUrl: 'https://cpamp-hq.github.io/locales/',
      fetchCatalog,
      downloadLanguagePack: vi.fn(),
    };

    await act(async () => {
      renderer = create(
        <LanguageManagerDialog
          open={true}
          onClose={vi.fn()}
          runtime={rt}
          registryClient={registryClient}
        />
      );
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(findByTestId(renderer!.root, 'community-error-box')).toBeTruthy();
    expect(findByTestId(renderer!.root, 'community-retry-btn')).toBeTruthy();

    // Retry invokes fetchCatalog again.
    await act(async () => {
      findByTestId(renderer!.root, 'community-retry-btn').props.onClick();
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(fetchCatalog).toHaveBeenCalledTimes(2);

    // Built-in switching still works while Registry is down.
    await act(async () => {
      findByTestId(renderer!.root, 'installed-use-zh-CN').props.onClick();
      await Promise.resolve();
    });
    expect(rt.getState().activeLocale).toBe('zh-CN');

    // Local custom import still works while Registry is down.
    const frPack = makePack('fr-FR', 'Français');
    const file = makeMockFile('fr-FR.cpamp-lang.json', JSON.stringify(frPack));
    await act(async () => {
      findByTestId(renderer!.root, 'custom-pack-file-input').props.onChange({
        target: { files: [file], value: 'fr-FR.cpamp-lang.json' },
      });
    });
    await vi.waitFor(() => {
      expect(rt.getState().installedPacks.map((p) => p.locale)).toEqual(['fr-FR']);
      expect(rt.getState().activeLocale).toBe('fr-FR');
    });
  });

  it('displays friendly validation rejection reasons for invalid Custom packs', async () => {
    const storage = createMemoryStorage([]);
    const rt = createRuntime(storage);
    const registryClient: RegistryClient = {
      baseUrl: 'https://cpamp-hq.github.io/locales/',
      fetchCatalog: vi.fn(async (): Promise<FetchCatalogResult> => ({
        ok: true,
        catalog: {
          schemaVersion: 1,
          messageContractVersion: 1,
          sourceRevision: null,
          languages: [],
        },
      })),
      downloadLanguagePack: vi.fn(),
    };

    await act(async () => {
      renderer = create(
        <LanguageManagerDialog
          open={true}
          onClose={vi.fn()}
          runtime={rt}
          registryClient={registryClient}
        />
      );
      await Promise.resolve();
      await Promise.resolve();
    });

    const upload = async (file: File) => {
      await act(async () => {
        findByTestId(renderer!.root, 'custom-pack-file-input').props.onChange({
          target: { files: [file], value: file.name },
        });
        await Promise.resolve();
        await Promise.resolve();
      });
    };

    // 1. Oversized file rejected before reading.
    await upload(
      makeMockFile('huge.cpamp-lang.json', '{}', MESSAGE_CONTRACT_LIMITS.maxPackBytes + 1024)
    );
    expect(textOf(findByTestId(renderer!.root, 'custom-import-errors'))).toContain('exceeds');

    // 2. Invalid JSON syntax.
    await upload(makeMockFile('broken.cpamp-lang.json', '{not valid json'));
    expect(textOf(findByTestId(renderer!.root, 'custom-import-errors'))).toContain('not valid JSON');

    // 3. Built-in locale override rejected.
    await upload(makeMockFile('en.cpamp-lang.json', JSON.stringify(makePack('en', 'English'))));
    expect(textOf(findByTestId(renderer!.root, 'custom-import-errors'))).toContain('Built-in');

    // 4. Unsupported schemaVersion rejected.
    await upload(
      makeMockFile(
        'v2.cpamp-lang.json',
        JSON.stringify({ ...makePack('fr-FR', 'Français'), schemaVersion: 2 })
      )
    );
    expect(textOf(findByTestId(renderer!.root, 'custom-import-errors'))).toContain('schemaVersion');

    // 5. Placeholder mismatch and disallowed rich-text tag rejected.
    await upload(
      makeMockFile(
        'bad-rich.cpamp-lang.json',
        JSON.stringify(
          makePack('fr-FR', 'Français', {
            oauth_model_alias: {
              delete_alias_confirm: '<script>alert(1)</script><code>{{wrong}}</code>',
            },
          })
        )
      )
    );
    const errorText = textOf(findByTestId(renderer!.root, 'custom-import-errors'));
    expect(errorText).toContain('placeholder');
    expect(errorText).toContain('rich-text');
    expect(rt.getState().installedPacks).toHaveLength(0);
  });

  it('requires explicit confirmation before replacing Community <-> Custom packs on the same canonical locale', async () => {
    const customJa = makePack('ja-JP', 'カスタム日本語');
    const communityJa = makePack('ja-JP', '日本語 (Community)');
    const communityHash = 'e'.repeat(64);
    const communityEntry = makeCatalogEntry(communityJa, communityHash);

    const storage = createMemoryStorage([await makeInstalledRecord(customJa, 'custom')]);
    const rt = createRuntime(storage);
    await rt.refreshInstalledPacks();

    const downloadSpy = vi.fn(
      async (): Promise<DownloadLanguagePackResult> => ({
        ok: true,
        pack: communityJa,
        sha256: communityHash,
        size: communityEntry.size,
        coverage: communityEntry.coverage,
        sourceRevision: communityEntry.sourceRevision,
      })
    );
    const registryClient: RegistryClient = {
      baseUrl: 'https://cpamp-hq.github.io/locales/',
      fetchCatalog: vi.fn(async (): Promise<FetchCatalogResult> => ({
        ok: true,
        catalog: {
          schemaVersion: 1,
          messageContractVersion: 1,
          sourceRevision: communityEntry.sourceRevision,
          languages: [communityEntry],
        },
      })),
      downloadLanguagePack: downloadSpy,
    };

    await act(async () => {
      renderer = create(
        <LanguageManagerDialog
          open={true}
          onClose={vi.fn()}
          runtime={rt}
          registryClient={registryClient}
        />
      );
      await Promise.resolve();
      await Promise.resolve();
    });

    // 1. Custom -> Community conflict requires explicit confirmation (and skips download on conflict).
    await act(async () => {
      findByTestId(renderer!.root, 'community-install-ja-JP').props.onClick();
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(downloadSpy).not.toHaveBeenCalled();
    expect(findByTestId(renderer!.root, 'language-manager-conflict-panel')).toBeTruthy();

    // Cancel preserves the existing Custom pack untouched.
    await act(async () => {
      findByTestId(renderer!.root, 'language-manager-cancel-replace').props.onClick();
      await Promise.resolve();
    });
    expect(rt.getState().installedPacks[0].source).toBe('custom');
    expect(rt.getState().installedPacks[0].nativeName).toBe('カスタム日本語');

    // Retry and explicitly confirm replacement -> replaces Custom with Community.
    await act(async () => {
      findByTestId(renderer!.root, 'community-install-ja-JP').props.onClick();
      await Promise.resolve();
      await Promise.resolve();
    });
    await act(async () => {
      findByTestId(renderer!.root, 'language-manager-confirm-replace').props.onClick();
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(downloadSpy).toHaveBeenCalledTimes(1);
    expect(rt.getState().installedPacks[0].source).toBe('community');
    expect(rt.getState().installedPacks[0].nativeName).toBe('日本語 (Community)');

    // 2. Community -> Custom conflict also requires explicit confirmation.
    const incomingCustom = makePack('ja-JP', 'My Custom JA');
    const customFile = makeMockFile('ja-JP.cpamp-lang.json', JSON.stringify(incomingCustom));
    await act(async () => {
      findByTestId(renderer!.root, 'custom-pack-file-input').props.onChange({
        target: { files: [customFile], value: customFile.name },
      });
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(findByTestId(renderer!.root, 'language-manager-conflict-panel')).toBeTruthy();
    expect(rt.getState().installedPacks[0].source).toBe('community');

    await act(async () => {
      findByTestId(renderer!.root, 'language-manager-confirm-replace').props.onClick();
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(rt.getState().installedPacks[0].source).toBe('custom');
    expect(rt.getState().installedPacks[0].nativeName).toBe('My Custom JA');
  });

  it('prevents stale replace confirmation from overwriting a pack updated while confirmation was pending', async () => {
    const v1Pack = makePack('ja-JP', '日本語 v1');
    const v2Pack = makePack('ja-JP', '日本語 v2');
    const hashV1 = '1'.repeat(64);
    const hashV2 = '2'.repeat(64);
    const v1Record = await makeInstalledRecord(v1Pack, 'community', { sha256: hashV1 });
    const v2Record = await makeInstalledRecord(v2Pack, 'community', { sha256: hashV2 });

    const storage = createMemoryStorage([v1Record]);
    const rt = createRuntime(storage);
    await rt.refreshInstalledPacks();

    const registryClient: RegistryClient = {
      baseUrl: 'https://cpamp-hq.github.io/locales/',
      fetchCatalog: vi.fn(async (): Promise<FetchCatalogResult> => ({
        ok: true,
        catalog: {
          schemaVersion: 1,
          messageContractVersion: 1,
          sourceRevision: null,
          languages: [],
        },
      })),
      downloadLanguagePack: vi.fn(),
    };

    await act(async () => {
      renderer = create(
        <LanguageManagerDialog
          open={true}
          onClose={vi.fn()}
          runtime={rt}
          registryClient={registryClient}
        />
      );
      await Promise.resolve();
      await Promise.resolve();
    });

    // Capture conflict against v1.
    const incomingCustom = makePack('ja-JP', 'Custom JA');
    const customFile = makeMockFile('ja-JP.cpamp-lang.json', JSON.stringify(incomingCustom));
    await act(async () => {
      findByTestId(renderer!.root, 'custom-pack-file-input').props.onChange({
        target: { files: [customFile], value: customFile.name },
      });
    });
    await vi.waitFor(() => {
      expect(findByTestId(renderer!.root, 'language-manager-conflict-panel')).toBeTruthy();
    });
    expect(textOf(findByTestId(renderer!.root, 'language-manager-conflict-panel'))).toContain(
      '日本語 v1'
    );

    // Simulate another tab or concurrent update replacing v1 with v2 in storage
    // BEFORE the user clicks Replace pack (without refreshing React state yet).
    storage.records.set('ja-JP', v2Record);

    // Confirming against stale v1 MUST be rejected and re-prompt with v2 instead of overwriting!
    await act(async () => {
      findByTestId(renderer!.root, 'language-manager-confirm-replace').props.onClick();
    });
    await vi.waitFor(() => {
      expect(findByTestId(renderer!.root, 'language-manager-conflict-stale-notice')).toBeTruthy();
    });
    expect(storage.records.get('ja-JP')?.sha256).toBe(hashV2);
    expect(storage.records.get('ja-JP')?.source).toBe('community');
    expect(textOf(findByTestId(renderer!.root, 'language-manager-conflict-panel'))).toContain(
      '日本語 v2'
    );

    // Second confirmation (now explicitly confirming v2) succeeds.
    await act(async () => {
      findByTestId(renderer!.root, 'language-manager-confirm-replace').props.onClick();
    });
    await vi.waitFor(() => {
      expect(storage.records.get('ja-JP')?.source).toBe('custom');
      expect(storage.records.get('ja-JP')?.nativeName).toBe('Custom JA');
    });
  });

  it('does not undo a newer explicit language switch when an in-flight degraded reinstall finishes', async () => {
    storedPrefs.set(
      'cpamp-language-preference-v1',
      JSON.stringify({ version: 1, selectedLocale: 'ja-JP' })
    );
    const storage = createMemoryStorage([]);
    const rt = createRuntime(storage);
    await rt.bootstrap();
    expect(rt.getState().status).toBe('missing_pack');

    const jaPack = makePack('ja-JP', '日本語');
    const jaHash = '3'.repeat(64);
    const jaEntry = makeCatalogEntry(jaPack, jaHash);

    let resolveDownload!: (value: DownloadLanguagePackResult) => void;
    const registryClient: RegistryClient = {
      baseUrl: 'https://cpamp-hq.github.io/locales/',
      fetchCatalog: vi.fn(async (): Promise<FetchCatalogResult> => ({
        ok: true,
        catalog: {
          schemaVersion: 1,
          messageContractVersion: 1,
          sourceRevision: jaEntry.sourceRevision,
          languages: [jaEntry],
        },
      })),
      downloadLanguagePack: vi.fn(
        () =>
          new Promise<DownloadLanguagePackResult>((resolve) => {
            resolveDownload = resolve;
          })
      ),
    };

    await act(async () => {
      renderer = create(
        <LanguageManagerDialog
          open={true}
          onClose={vi.fn()}
          runtime={rt}
          registryClient={registryClient}
        />
      );
      await Promise.resolve();
      await Promise.resolve();
    });

    // Start degraded reinstall for ja-JP.
    await act(async () => {
      findByTestId(renderer!.root, 'degraded-reinstall-btn').props.onClick();
      await Promise.resolve();
    });

    // While download is pending, user explicitly chooses English.
    await act(async () => {
      findByTestId(renderer!.root, 'degraded-switch-builtin-btn').props.onClick();
      await Promise.resolve();
    });
    expect(rt.getState().selectedLocale).toBe('en');
    expect(rt.getState().activeLocale).toBe('en');

    // Now the delayed download resolves: ja-JP is installed, but English stays active!
    await act(async () => {
      resolveDownload({
        ok: true,
        pack: jaPack,
        sha256: jaHash,
        size: jaEntry.size,
        coverage: jaEntry.coverage,
        sourceRevision: jaEntry.sourceRevision,
      });
    });
    await vi.waitFor(() => {
      expect(rt.getState().installedPacks.some((p) => p.locale === 'ja-JP')).toBe(true);
    });
    expect(rt.getState().selectedLocale).toBe('en');
    expect(rt.getState().activeLocale).toBe('en');
  });

  it('rejects malformed UTF-8 bytes in Custom files instead of silently substituting U+FFFD', async () => {
    const storage = createMemoryStorage([]);
    const rt = createRuntime(storage);
    const registryClient: RegistryClient = {
      baseUrl: 'https://cpamp-hq.github.io/locales/',
      fetchCatalog: vi.fn(async (): Promise<FetchCatalogResult> => ({
        ok: true,
        catalog: {
          schemaVersion: 1,
          messageContractVersion: 1,
          sourceRevision: null,
          languages: [],
        },
      })),
      downloadLanguagePack: vi.fn(),
    };

    await act(async () => {
      renderer = create(
        <LanguageManagerDialog
          open={true}
          onClose={vi.fn()}
          runtime={rt}
          registryClient={registryClient}
        />
      );
      await Promise.resolve();
      await Promise.resolve();
    });

    // Embed invalid UTF-8 byte 0xff inside a valid JSON template.
    const prefix = new TextEncoder().encode(
      '{"schemaVersion":1,"messageContractVersion":1,"locale":"fr-FR","nativeName":"Fr","direction":"ltr","translations":{"common":{"save":"'
    );
    const suffix = new TextEncoder().encode('"}}}\n');
    const badBytes = new Uint8Array(prefix.length + 1 + suffix.length);
    badBytes.set(prefix, 0);
    badBytes[prefix.length] = 0xff;
    badBytes.set(suffix, prefix.length + 1);

    await act(async () => {
      findByTestId(renderer!.root, 'custom-pack-file-input').props.onChange({
        target: { files: [makeMockFile('bad-utf8.cpamp-lang.json', badBytes)], value: 'bad.json' },
      });
    });
    await vi.waitFor(() => {
      expect(textOf(findByTestId(renderer!.root, 'custom-import-errors'))).toContain('UTF-8');
    });
    expect(rt.getState().installedPacks).toHaveLength(0);
  });

  it('cancels pending lazy-open intent when switcher menu is dismissed before chunk loads', async () => {
    const storage = createMemoryStorage([]);
    const rt = createRuntime(storage);
    let resolveDialog!: (comp: typeof LanguageManagerDialog) => void;
    const fetchCatalog = vi.fn<RegistryClient['fetchCatalog']>();
    const registryClient: RegistryClient = {
      baseUrl: 'https://cpamp-hq.github.io/locales/',
      fetchCatalog,
      downloadLanguagePack: vi.fn(),
    };

    await act(async () => {
      renderer = create(
        <LanguageSwitcher
          variant="navbar"
          runtime={rt}
          registryClient={registryClient}
          loadManagerDialog={() =>
            new Promise((resolve) => {
              resolveDialog = resolve;
            })
          }
        />
      );
    });

    // Open menu and click Manage languages…
    await act(async () => {
      findByTestId(renderer!.root, 'language-switcher-trigger').props.onClick();
    });
    await act(async () => {
      findByTestId(renderer!.root, 'manage-languages-trigger').props.onClick();
    });

    // Dismiss menu by selecting a locale before the chunk finishes loading.
    await act(async () => {
      renderer!.root.findByProps({ role: 'menuitemradio', 'data-locale': 'zh-CN' }).props.onClick();
    });

    // Now chunk resolves — dialog MUST NOT pop open or fetch the Registry!
    await act(async () => {
      resolveDialog(LanguageManagerDialog);
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(queryAllByTestId(renderer!.root, 'language-manager-dialog')).toHaveLength(0);
    expect(fetchCatalog).not.toHaveBeenCalled();
  });

  it('refuses confirmed replacement when the target pack was deleted before confirmation, during download, or before transactional write', async () => {
    const customJa = makePack('ja-JP', 'カスタム日本語');
    const communityJa = makePack('ja-JP', '日本語 (Community)');
    const customHash = '5'.repeat(64);
    const communityHash = '6'.repeat(64);
    const customRecord = await makeInstalledRecord(customJa, 'custom', { sha256: customHash });
    const communityEntry = makeCatalogEntry(communityJa, communityHash);

    // Case 1: Deleted before confirmation -> fast-path rejects without downloading or inserting.
    const storage1 = createMemoryStorage([customRecord]);
    const rt1 = createRuntime(storage1);
    await rt1.refreshInstalledPacks();
    const downloadSpy1 = vi.fn();
    const client1: RegistryClient = {
      baseUrl: 'https://cpamp-hq.github.io/locales/',
      fetchCatalog: vi.fn(async (): Promise<FetchCatalogResult> => ({
        ok: true,
        catalog: {
          schemaVersion: 1,
          messageContractVersion: 1,
          sourceRevision: communityEntry.sourceRevision,
          languages: [communityEntry],
        },
      })),
      downloadLanguagePack: downloadSpy1,
    };

    await act(async () => {
      renderer = create(
        <LanguageManagerDialog
          open={true}
          onClose={vi.fn()}
          runtime={rt1}
          registryClient={client1}
        />
      );
      await Promise.resolve();
      await Promise.resolve();
    });

    await act(async () => {
      findByTestId(renderer!.root, 'community-install-ja-JP').props.onClick();
    });
    await vi.waitFor(() => {
      expect(findByTestId(renderer!.root, 'language-manager-conflict-panel')).toBeTruthy();
    });

    // Another tab removes ja-JP before user clicks Confirm.
    storage1.records.delete('ja-JP');

    await act(async () => {
      findByTestId(renderer!.root, 'language-manager-confirm-replace').props.onClick();
    });
    await vi.waitFor(() => {
      expect(textOf(findByTestId(renderer!.root, 'language-manager-feedback'))).toContain(
        'removed before confirmation'
      );
    });
    expect(downloadSpy1).not.toHaveBeenCalled();
    expect(storage1.records.has('ja-JP')).toBe(false);

    // Case 2: Deleted while Community download is in flight -> installValidatedPack rejects & keeps row absent.
    const storage2 = createMemoryStorage([customRecord]);
    const rt2 = createLanguagePackRuntime({
      storage: storage2,
      loadEnglishBaseline: async () => EN_BASELINE,
    });
    const client2: RegistryClient = {
      baseUrl: 'https://cpamp-hq.github.io/locales/',
      fetchCatalog: vi.fn(),
      downloadLanguagePack: vi.fn(async (): Promise<DownloadLanguagePackResult> => {
        // Simulate another tab removing the Custom pack while download is pending.
        storage2.records.delete('ja-JP');
        return {
          ok: true,
          pack: communityJa,
          sha256: communityHash,
          size: communityEntry.size,
          coverage: communityEntry.coverage,
          sourceRevision: communityEntry.sourceRevision,
        };
      }),
    };
    const duringDownloadResult = await rt2.installFromRegistry(communityEntry, client2, {
      replaceExisting: true,
      expectedExistingSha256: customHash,
      expectedExistingSource: 'custom',
    });
    expect(duringDownloadResult.ok).toBe(false);
    if (!duringDownloadResult.ok) {
      expect(duringDownloadResult.code).toBe('precondition_failed');
    }
    expect(storage2.records.has('ja-JP')).toBe(false);
    rt2.dispose();

    // Case 3: Deleted between manager pre-check getPack and storage transactional putPack.
    const storage3 = createMemoryStorage([customRecord]);
    const originalPut = storage3.putPack.bind(storage3);
    storage3.putPack = async (record, writeOptions) => {
      storage3.records.delete(record.locale);
      return originalPut(record, writeOptions);
    };
    const rt3 = createLanguagePackRuntime({
      storage: storage3,
      loadEnglishBaseline: async () => EN_BASELINE,
    });
    const txRaceResult = await rt3.installPack(JSON.stringify(communityJa), {
      source: 'custom',
      replaceExisting: true,
      expectedExistingSha256: customHash,
      expectedExistingSource: 'custom',
    });
    expect(txRaceResult.ok).toBe(false);
    if (!txRaceResult.ok) {
      expect(txRaceResult.code).toBe('precondition_failed');
    }
    expect(storage3.records.has('ja-JP')).toBe(false);
    rt3.dispose();
  });

  it('honors a renewed Manage languages click while a previously dismissed lazy load is still pending', async () => {
    const storage = createMemoryStorage([]);
    const rt = createRuntime(storage);
    let resolveDialog!: (comp: typeof LanguageManagerDialog) => void;
    const loaderSpy = vi.fn(
      () =>
        new Promise<typeof LanguageManagerDialog>((resolve) => {
          resolveDialog = resolve;
        })
    );
    const registryClient: RegistryClient = {
      baseUrl: 'https://cpamp-hq.github.io/locales/',
      fetchCatalog: vi.fn(async (): Promise<FetchCatalogResult> => ({
        ok: true,
        catalog: {
          schemaVersion: 1,
          messageContractVersion: 1,
          sourceRevision: null,
          languages: [],
        },
      })),
      downloadLanguagePack: vi.fn(),
    };

    await act(async () => {
      renderer = create(
        <LanguageSwitcher
          variant="navbar"
          runtime={rt}
          registryClient={registryClient}
          loadManagerDialog={loaderSpy}
        />
      );
    });

    // Click Manage -> dismiss menu -> reopen menu -> click Manage again before first load settles.
    await act(async () => {
      findByTestId(renderer!.root, 'language-switcher-trigger').props.onClick();
    });
    await act(async () => {
      findByTestId(renderer!.root, 'manage-languages-trigger').props.onClick();
    });
    await act(async () => {
      findByTestId(renderer!.root, 'language-switcher-trigger').props.onClick();
    });
    await act(async () => {
      findByTestId(renderer!.root, 'language-switcher-trigger').props.onClick();
    });
    await act(async () => {
      findByTestId(renderer!.root, 'manage-languages-trigger').props.onClick();
    });

    expect(loaderSpy).toHaveBeenCalledTimes(1);

    await act(async () => {
      resolveDialog(LanguageManagerDialog);
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(findByTestId(renderer!.root, 'language-manager-dialog')).toBeTruthy();
  });
});
