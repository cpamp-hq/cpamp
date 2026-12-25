/**
 * Bounded startup bootstrap helpers shared by both Full Web Bootstrap and
 * Console / Panel Lite entrypoints.
 *
 * Guarantees:
 * - Zero network requests to the Community Registry during startup.
 * - Built-in and transitional bundled locales activate synchronously.
 * - External locales perform bounded IndexedDB hydration with fail-soft
 *   downgrade to `'en'` while preserving `selectedLocale` for reinstall UI.
 */

import { browserLanguage } from '../browserLanguage';
import { hasRegisteredLocaleResource } from '../coordinator';
import { isTransitionalBundledLocale, type LocaleId } from '../locale';
import { languagePackRuntime } from './manager';
import { resolveStoredLocaleSelection } from './preferenceStorage';
import type { BootstrapOptions, LanguageRuntimeState, PreferenceSource } from './types';

export interface InitialLanguageActivation {
  readonly selectedLocale: LocaleId;
  readonly activeLocale: LocaleId;
  readonly needsAsyncHydration: boolean;
  readonly preferenceSource: PreferenceSource;
  readonly legacyLocale: LocaleId | null;
}

/**
 * Resolves the synchronous first-frame language without touching IndexedDB or
 * any network transport. External locales that are not yet registered render
 * immediately in `'en'` while keeping `selectedLocale` intact for bounded
 * async hydration.
 */
export function resolveInitialLanguageSync(): InitialLanguageActivation {
  const stored = resolveStoredLocaleSelection();
  const selectedLocale = stored.selectedLocale ?? browserLanguage();
  const preferenceSource: PreferenceSource = stored.source ?? 'browser';
  const immediate =
    isTransitionalBundledLocale(selectedLocale) || hasRegisteredLocaleResource(selectedLocale);

  return {
    selectedLocale,
    activeLocale: immediate ? selectedLocale : 'en',
    needsAsyncHydration: !immediate,
    preferenceSource,
    legacyLocale: stored.legacyLocale,
  };
}

/**
 * Executes bounded Language Pack Runtime bootstrap against the shared singleton.
 * Safe to invoke from both Full Web and Console / Panel Lite entrypoints:
 * built-in/bundled locales resolve immediately without blocking, and external
 * locales run a bounded fail-soft IndexedDB load with zero Registry requests.
 */
export function bootstrapLanguagePackRuntime(
  options?: BootstrapOptions
): Promise<LanguageRuntimeState> {
  return languagePackRuntime.bootstrap(options);
}
