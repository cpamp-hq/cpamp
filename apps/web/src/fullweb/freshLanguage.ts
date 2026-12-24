import { browserLanguage } from '../i18n/browserLanguage';
import { hasRegisteredLocaleResource } from '../i18n/coordinator';
import { setFullWebLanguage } from '../i18n/fullweb';
import {
  TRANSITIONAL_BUNDLED_LOCALES,
  isTransitionalBundledLocale,
  type LocaleId,
  type TransitionalBundledLocale,
} from '../i18n/locale';
import {
  resolveStoredLocaleSelection,
  writeLanguagePreference,
} from '../i18n/runtime/preferenceStorage';
import { bootstrapLanguagePackRuntime } from '../i18n/runtime/bootstrap';
import { languagePackRuntime } from '../i18n/runtime/manager';
import {
  LANGUAGE_PREFERENCE_STORAGE_KEY,
  LEGACY_LANGUAGE_STORAGE_KEY,
  type BootstrapOptions,
  type LanguageRuntimeState,
} from '../i18n/runtime/types';
import type { Language } from '../types';

// The Bootstrap entry renders before any Console chrome exists, so it cannot
// import the Console language store: that graph also carries the legacy
// endpoint table and session storage, which tests/frontendTransportIsolation
// keeps out of this entry. Instead, both entries share `i18n/runtime/preferenceStorage`
// — writing exclusively to `cpamp-language-preference-v1` and reading legacy
// `cli-proxy-language` strictly read-only — so a language chosen during setup
// is already selected in the Console without mutating legacy migration state.
export const FRESH_LANGUAGES = TRANSITIONAL_BUNDLED_LOCALES;

export const FRESH_LANGUAGE_STORAGE_KEY = LANGUAGE_PREFERENCE_STORAGE_KEY;
export const LEGACY_FRESH_LANGUAGE_STORAGE_KEY = LEGACY_LANGUAGE_STORAGE_KEY;

export function isBundledFreshLanguage(value: string): value is TransitionalBundledLocale {
  return isTransitionalBundledLocale(value);
}

export function isFreshLanguage(value: string): value is Language {
  return isTransitionalBundledLocale(value) || hasRegisteredLocaleResource(value);
}

/**
 * Returns the persisted immediately-usable language (bundled or already
 * registered in the coordinator), or `null` when nothing valid/active is stored.
 */
export function persistedFreshLanguage(): Language | null {
  const candidate = resolveStoredLocaleSelection().selectedLocale;
  return typeof candidate === 'string' && isFreshLanguage(candidate) ? candidate : null;
}

/**
 * Returns the persisted desired `selectedLocale` (including an external locale
 * waiting for bounded IndexedDB hydration), or `null` when nothing is stored.
 */
export function persistedSelectedFreshLocale(): LocaleId | null {
  return resolveStoredLocaleSelection().selectedLocale;
}

/**
 * Writes the dedicated v2 preference key (`cpamp-language-preference-v1`).
 * Never writes to or deletes legacy `cli-proxy-language`.
 */
export function persistFreshLanguage(language: Language): void {
  writeLanguagePreference(language);
  if (isFreshLanguage(language)) {
    languagePackRuntime.recordActiveLocale(language, { persist: false });
  }
}

/**
 * Applies the synchronous language the first render must use, and returns it.
 * If the persisted `selectedLocale` is an external locale whose pack has not
 * yet been hydrated from IndexedDB, safely falls back to `'en'` for first paint
 * while preserving `selectedLocale` for `bootstrapFreshLanguagePack()`.
 */
export function activateFreshLanguage(): Language {
  const stored = resolveStoredLocaleSelection();
  const language = !stored.selectedLocale
    ? browserLanguage()
    : isFreshLanguage(stored.selectedLocale)
      ? stored.selectedLocale
      : 'en';
  setFullWebLanguage(language);
  return language;
}

/**
 * Runs bounded fail-soft external-pack hydration from IndexedDB for Full Web.
 * Built-in/bundled locales resolve immediately; external locales hydrate within
 * the bounded timeout or safely stay on `'en'` with zero Registry requests.
 */
export function bootstrapFreshLanguagePack(
  options?: BootstrapOptions
): Promise<LanguageRuntimeState> {
  return bootstrapLanguagePackRuntime(options);
}
