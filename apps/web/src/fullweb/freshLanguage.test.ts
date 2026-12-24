import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { getInitialLanguage } from '../utils/language';
import { fullWebLanguage, setFullWebLanguage } from '../i18n/fullweb';
import {
  FRESH_LANGUAGE_STORAGE_KEY,
  LEGACY_FRESH_LANGUAGE_STORAGE_KEY,
  activateFreshLanguage,
  isFreshLanguage,
  persistFreshLanguage,
  persistedFreshLanguage,
  persistedSelectedFreshLocale,
} from './freshLanguage';
const storage = new Map<string, string>();

describe('Bootstrap entry language preference', () => {
  beforeEach(() => {
    storage.clear();
    setFullWebLanguage('zh-CN');
    vi.stubGlobal('localStorage', {
      getItem: (key: string) => storage.get(key) ?? null,
      setItem: (key: string, value: string) => void storage.set(key, String(value)),
      removeItem: (key: string) => void storage.delete(key),
    });
  });

  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it('leaves the Console store on the language chosen during setup', async () => {
    persistFreshLanguage('ru');

    // The Console language menu owns this store; loading it must find the same
    // preference the Bootstrap entry wrote, without either side naming a key.
    // This is a module-loading boundary: zustand persist captures `localStorage`
    // once, at store creation, so the store has to be evaluated after the
    // browser stub exists — a static import would capture it at file load.
    vi.resetModules();
    const { useLanguageStore } = await import('../stores/useLanguageStore');

    expect(useLanguageStore.getState().language).toBe('ru');
  });

  it('reads dedicated v2 preference payloads and legacy payloads read-only', () => {
    persistFreshLanguage('ru');
    expect(persistedFreshLanguage()).toBe('ru');
    expect(JSON.parse(storage.get(FRESH_LANGUAGE_STORAGE_KEY) ?? '')).toEqual({
      version: 1,
      selectedLocale: 'ru',
    });

    // Legacy plain and zustand payloads remain readable when v2 key is absent.
    storage.clear();
    storage.set(LEGACY_FRESH_LANGUAGE_STORAGE_KEY, 'en');
    expect(persistedFreshLanguage()).toBe('en');
    storage.set(LEGACY_FRESH_LANGUAGE_STORAGE_KEY, JSON.stringify({ state: { language: 'fr' } }));
    expect(persistedFreshLanguage()).toBeNull();
    expect(persistedSelectedFreshLocale()).toBe('fr');
    storage.set(LEGACY_FRESH_LANGUAGE_STORAGE_KEY, 'not-json');
    expect(persistedFreshLanguage()).toBeNull();
  });

  it('writes only the dedicated v2 preference key without overwriting legacy cli-proxy-language', () => {
    const legacyPayload = JSON.stringify({
      state: { language: 'zh-TW', sidebarCollapsed: true },
      version: 3,
    });
    storage.set(LEGACY_FRESH_LANGUAGE_STORAGE_KEY, legacyPayload);

    persistFreshLanguage('ru');

    expect(JSON.parse(storage.get(FRESH_LANGUAGE_STORAGE_KEY) ?? '')).toEqual({
      version: 1,
      selectedLocale: 'ru',
    });
    expect(storage.get(LEGACY_FRESH_LANGUAGE_STORAGE_KEY)).toBe(legacyPayload);
  });

  it('selects the stored language for the first Bootstrap render and falls back to en for unhydrated external locales', () => {
    storage.set(
      LEGACY_FRESH_LANGUAGE_STORAGE_KEY,
      JSON.stringify({ state: { language: 'zh-TW' } })
    );

    expect(activateFreshLanguage()).toBe('zh-TW');
    expect(fullWebLanguage()).toBe('zh-TW');

    storage.set(
      FRESH_LANGUAGE_STORAGE_KEY,
      JSON.stringify({ version: 1, selectedLocale: 'ja-JP' })
    );
    expect(activateFreshLanguage()).toBe('en');
    expect(fullWebLanguage()).toBe('en');
    expect(persistedSelectedFreshLocale()).toBe('ja-JP');
  });
  it('falls back to the browser language when the page may not touch storage', () => {
    vi.stubGlobal('navigator', { languages: ['ru-RU'], language: 'ru-RU' });
    // A blocked or opaque origin throws on the global property itself, before
    // any method call; setup still has to render.
    const denied = Object.getOwnPropertyDescriptor(globalThis, 'localStorage');
    Object.defineProperty(globalThis, 'localStorage', {
      configurable: true,
      get() {
        throw new Error('SecurityError: storage is denied');
      },
    });
    try {
      expect(activateFreshLanguage()).toBe('ru');
      expect(fullWebLanguage()).toBe('ru');
      expect(persistedFreshLanguage()).toBeNull();
      expect(() => persistFreshLanguage('zh-TW')).not.toThrow();
    } finally {
      if (denied) Object.defineProperty(globalThis, 'localStorage', denied);
    }
  });

  it('derives a first visit from the browser exactly as the Console does', () => {
    for (const [tag, expected] of [
      ['zh-HK', 'zh-TW'],
      ['zh-MO', 'zh-TW'],
      ['zh-Hant-TW', 'zh-TW'],
      ['zh-CN', 'zh-CN'],
      ['ru-RU', 'ru'],
      ['en-US', 'en'],
      ['fr-FR', 'en'],
    ] as const) {
      vi.stubGlobal('navigator', { languages: [tag], language: tag });

      expect(activateFreshLanguage()).toBe(expected);
      expect(fullWebLanguage()).toBe(expected);
      // The Console store starts from the same value for the same browser.
      expect(getInitialLanguage()).toBe(expected);
    }
  });

  it('accepts only the four Console languages', () => {
    expect(isFreshLanguage('ru')).toBe(true);
    expect(isFreshLanguage('fr')).toBe(false);
  });
});
