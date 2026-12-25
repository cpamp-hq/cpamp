/**
 * Core locale types, BCP-47 canonicalization, and content-language helpers.
 *
 * Intentionally carries no store, storage, i18next, or transport imports so
 * both the Console/Panel Lite entry and the Full Web Bootstrap entry can share
 * it without crossing runtime isolation boundaries.
 */

export type BuiltInLocale = 'zh-CN' | 'en';

/**
 * Bundled locales currently shipped during the I18N-0..I18N-D transition
 * before external Language Pack cutover (I18N-E).
 */
export type TransitionalBundledLocale = 'zh-CN' | 'zh-TW' | 'en' | 'ru';

/**
 * Open BCP-47 locale identifier used across runtime state, formatters, and
 * external Language Packs.
 */
export type LocaleId = string;

/**
 * Official bilingual content language (release notes, hosted docs links).
 */
export type ContentLanguage = 'zh' | 'en';

export const BUILTIN_LOCALES = ['zh-CN', 'en'] as const satisfies readonly BuiltInLocale[];

export const TRANSITIONAL_BUNDLED_LOCALES = [
  'zh-CN',
  'zh-TW',
  'en',
  'ru',
] as const satisfies readonly TransitionalBundledLocale[];

/**
 * Top-level module namespaces projected directly onto the Full Web i18next root.
 * Shared by `fullweb.ts` and `messageContract.ts` so `fullweb.*` keys can never
 * shadow or collide with top-level Full Web module namespaces.
 */
export const FULLWEB_MODULE_NAMESPACES = [
  'app_footer_license',
  'bootstrap_discovery',
  'bootstrap_journey',
  'configuration_reference',
  'configuration_workspace',
  'console_shell',
  'console_workspace',
  'fresh_access_info',
  'fresh_adopt',
  'fresh_artifact',
  'fresh_bootstrap',
  'fresh_external',
  'fresh_key_workspace',
  'upgrade_entry',
  'upgrade_wizard',
] as const;

/**
 * Special runtime locale identifiers reserved by i18next (e.g. `cimode`
 * returns raw translation keys instead of resolved messages).
 */
export const RESERVED_LOCALE_IDS = ['cimode'] as const;

export function isReservedLocaleId(value: string): boolean {
  return (RESERVED_LOCALE_IDS as readonly string[]).includes(value.trim().toLowerCase());
}

export const MIN_LOCALE_LENGTH = 2;
export const MAX_LOCALE_LENGTH = 64;

export function isBuiltInLocale(value: string): value is BuiltInLocale {
  return (BUILTIN_LOCALES as readonly string[]).includes(value);
}

export function isTransitionalBundledLocale(value: string): value is TransitionalBundledLocale {
  return (TRANSITIONAL_BUNDLED_LOCALES as readonly string[]).includes(value);
}

/**
 * Canonicalizes a BCP-47 locale identifier via `Intl.getCanonicalLocales`.
 * Returns `null` for empty, malformed, or out-of-range tags.
 */
export function canonicalizeLocale(locale: string | null | undefined): LocaleId | null {
  if (typeof locale !== 'string') return null;
  const trimmed = locale.trim();
  if (trimmed.length < MIN_LOCALE_LENGTH || trimmed.length > MAX_LOCALE_LENGTH) {
    return null;
  }
  try {
    const canonical = Intl.getCanonicalLocales(trimmed);
    if (canonical.length !== 1) return null;
    const tag = canonical[0];
    if (tag.length < MIN_LOCALE_LENGTH || tag.length > MAX_LOCALE_LENGTH) {
      return null;
    }
    return tag;
  } catch {
    return null;
  }
}

/**
 * Resolves a locale tag that is guaranteed safe to pass to `Intl.*` constructors.
 * Unknown or malformed BCP-47 inputs safely fall back to `fallback` (default `'en'`).
 */
export function resolveSafeIntlLocale(
  locale?: string | null,
  fallback: LocaleId = 'en'
): LocaleId {
  const direct = canonicalizeLocale(locale);
  if (direct) return direct;
  const fallbackCanonical = canonicalizeLocale(fallback);
  return fallbackCanonical ?? 'en';
}

/**
 * Resolves the official bilingual content language (`'zh'` or `'en'`) for
 * release notes and bilingual documentation links.
 */
export function resolveContentLanguage(locale?: string | null): ContentLanguage {
  if (typeof locale !== 'string') return 'en';
  const trimmed = locale.trim();
  if (!trimmed) return 'en';
  const normalized = canonicalizeLocale(trimmed) ?? trimmed.replace(/_/g, '-');
  const primary = normalized.split('-')[0]?.toLowerCase() ?? '';
  return primary === 'zh' ? 'zh' : 'en';
}

const TRADITIONAL_CHINESE_SUBTAGS: Record<string, true> = {
  hant: true,
  tw: true,
  hk: true,
  mo: true,
};

/**
 * Maps a BCP-47 tag (including tags with `-u-`/`-t-`/`-x-` extensions such as
 * `zh-HK-u-nu-hanidec`) to a transitional bundled locale alias, or `null` for
 * languages outside the bundled set.
 */
export function classifyBundledLocaleAlias(
  locale?: string | null
): TransitionalBundledLocale | null {
  if (typeof locale !== 'string') return null;
  const trimmed = locale.trim();
  if (!trimmed) return null;
  const normalized = canonicalizeLocale(trimmed) ?? trimmed.replace(/_/g, '-');
  const subtags = normalized.toLowerCase().split('-').filter(Boolean);
  const primary = subtags[0];
  if (!primary) return null;
  if (primary === 'zh') {
    let regionTraditional = false;
    for (let i = 1; i < subtags.length; i += 1) {
      const subtag = subtags[i];
      // Stop at BCP-47 extension / private-use singletons (`-u-`, `-t-`, `-x-`).
      if (subtag.length === 1) break;
      // Explicit BCP-47 script subtags take precedence over region subtags
      // (e.g. `zh-Hans-HK` -> `zh-CN`, `zh-Hant-CN` -> `zh-TW`).
      if (subtag === 'hans') return 'zh-CN';
      if (subtag === 'hant') return 'zh-TW';
      if (Object.prototype.hasOwnProperty.call(TRADITIONAL_CHINESE_SUBTAGS, subtag)) {
        regionTraditional = true;
      }
    }
    return regionTraditional ? 'zh-TW' : 'zh-CN';
  }
  if (primary === 'ru') return 'ru';
  if (primary === 'en') return 'en';
  return null;
}
/**
 * Extracts the lowercase primary BCP-47 language subtag (e.g. `'en'` from `'en-US'`).
 */
export function getPrimaryLanguageSubtag(locale?: string | null): string {
  if (typeof locale !== 'string') return '';
  const trimmed = locale.trim();
  if (!trimmed) return '';
  const normalized = canonicalizeLocale(trimmed) ?? trimmed.replace(/_/g, '-');
  return normalized.split('-')[0]?.toLowerCase() ?? '';
}
