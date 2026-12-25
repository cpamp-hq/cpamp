import type { Language, TransitionalBundledLocale } from '@/types';
import { browserLanguage } from '@/i18n/browserLanguage';
import { hasRegisteredLocaleResource } from '@/i18n/coordinator';
import { resolveStoredLocaleSelection } from '@/i18n/runtime/preferenceStorage';
import { SUPPORTED_LANGUAGES } from '@/utils/constants';

export const isBundledLanguage = (value: string): value is TransitionalBundledLocale =>
  SUPPORTED_LANGUAGES.includes(value as TransitionalBundledLocale);

export const isSupportedLanguage = (value: string): value is Language =>
  isBundledLanguage(value) || hasRegisteredLocaleResource(value);

/**
 * Resolves the synchronous initial renderable locale:
 * - Uses the dedicated v2 preference key first, falling back read-only to
 *   legacy `cli-proxy-language`, then `browserLanguage()`.
 * - If the stored `selectedLocale` is an external locale whose pack has not
 *   yet been hydrated from IndexedDB, returns `'en'` as the safe immediate
 *   active locale while preserving `selectedLocale` for bounded bootstrap.
 */
export const getInitialLanguage = (): Language => {
  const stored = resolveStoredLocaleSelection();
  if (!stored.selectedLocale) {
    return browserLanguage();
  }
  if (isSupportedLanguage(stored.selectedLocale)) {
    return stored.selectedLocale;
  }
  return 'en';
};
