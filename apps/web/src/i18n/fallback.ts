import type { FallbackLng } from 'i18next';

/**
 * Transitional I18N-0 fallback semantics while frozen zh-TW and ru catalogs
 * remain in-repo ahead of the external Language Pack cutover:
 * - zh-TW missing keys fall back to zh-CN first, then en
 * - ru and all other non-Chinese locales fall back to en
 */
export const TRANSITIONAL_FALLBACK_LNG: FallbackLng = {
  'zh-TW': ['zh-CN', 'en'],
  default: ['en'],
};
