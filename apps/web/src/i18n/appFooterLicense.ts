import { useSyncExternalStore } from 'react';
import { createInstance } from 'i18next';
import {
  getCoordinatorRevision,
  registerI18nInstance,
  subscribeCoordinatedLanguage,
  translateWithInstance,
  type LocaleResourceTree,
} from './coordinator';
import { TRANSITIONAL_FALLBACK_LNG } from './fallback';
import { app_footer_license as enAppFooterLicense } from './locales/en.json';
import { app_footer_license as zhCNAppFooterLicense } from './locales/zh-CN.json';
import { app_footer_license as zhTWAppFooterLicense } from './locales/zh-TW.json';
import { app_footer_license as ruAppFooterLicense } from './locales/ru.json';

export type FooterLicenseLanguage = 'en' | 'zh-CN' | 'zh-TW' | 'ru' | (string & {});
export type FooterLicenseKey = keyof typeof enAppFooterLicense;

// Keep AppFooter and LicenseNoticesDialog decoupled from both the Console
// (`src/i18n/index.ts`) and Full Web (`src/i18n/fullweb.ts`) bundles while still
// routing all copy through i18next and receiving external pack registrations
// from the shared coordinator.
const footerI18n = createInstance();
void footerI18n.init({
  resources: {
    en: { translation: { app_footer_license: enAppFooterLicense } },
    'zh-CN': { translation: { app_footer_license: zhCNAppFooterLicense } },
    'zh-TW': { translation: { app_footer_license: zhTWAppFooterLicense } },
    ru: { translation: { app_footer_license: ruAppFooterLicense } },
  },
  lng: 'en',
  fallbackLng: TRANSITIONAL_FALLBACK_LNG,
  initAsync: false,
  interpolation: { escapeValue: false },
});

registerI18nInstance({
  id: 'footer',
  instance: footerI18n,
  transformBundle: (root: LocaleResourceTree): LocaleResourceTree =>
    root.app_footer_license ? { app_footer_license: root.app_footer_license } : {},
});

const resolveLanguage = (raw: string | undefined): FooterLicenseLanguage => {
  const trimmed = (raw || '').trim();
  if (trimmed && footerI18n.hasResourceBundle(trimmed, 'translation')) {
    return trimmed;
  }
  const normalized = trimmed.toLowerCase();
  // Non-Chinese locales must never fall back to a Chinese translation: map
  // Russian to its bundled copy and every other non-Chinese tag (including
  // unsupported ones such as `ja` or `de`) to English unless an external pack
  // is registered for it.
  if (normalized === 'ru' || normalized.startsWith('ru-')) return 'ru';
  if (
    normalized === 'zh-tw' ||
    normalized === 'zh-hk' ||
    normalized === 'zh-mo' ||
    normalized.startsWith('zh-hant')
  ) {
    return 'zh-TW';
  }
  if (normalized === 'zh' || normalized.startsWith('zh-')) return 'zh-CN';
  return 'en';
};

export const appFooterLicenseLanguage = (): FooterLicenseLanguage => {
  if (typeof document === 'undefined') return 'en';
  return resolveLanguage(document.documentElement?.lang);
};

// Both the Console/Panel i18n instance (`src/i18n/index.ts`) and the Full Web
// Bootstrap i18n instance (`src/i18n/fullweb.ts`) keep `<html lang>` synced on
// every language change. Observing both `<html lang>` and the coordinator keeps
// AppFooter reactive across every entry point and external pack update without
// pulling either i18n bundle into the other.
const subscribeDocumentLanguage = (listener: () => void): (() => void) => {
  const unsubscribeCoordinator = subscribeCoordinatedLanguage(listener);
  if (
    typeof document === 'undefined' ||
    !document.documentElement ||
    typeof MutationObserver === 'undefined'
  ) {
    return unsubscribeCoordinator;
  }
  const observer = new MutationObserver(() => {
    listener();
  });
  observer.observe(document.documentElement, {
    attributes: true,
    attributeFilter: ['lang'],
  });
  return () => {
    observer.disconnect();
    unsubscribeCoordinator();
  };
};

export const useAppFooterLicenseLanguage = (): FooterLicenseLanguage => {
  useSyncExternalStore(
    subscribeDocumentLanguage,
    () => `${appFooterLicenseLanguage()}:${getCoordinatorRevision()}`,
    () => 'en:0'
  );
  return appFooterLicenseLanguage();
};

export const appFooterLicenseText = (
  key: FooterLicenseKey,
  values?: Record<string, string | number>,
  language: FooterLicenseLanguage = appFooterLicenseLanguage()
): string => {
  const resolved = resolveLanguage(language);
  const template = translateWithInstance(footerI18n, `app_footer_license.${key}`, resolved, {
    skipInterpolation: true,
  });
  if (!values) return template;
  return template.replace(/\{\{(\w+)\}\}/g, (match, name: string) =>
    Object.prototype.hasOwnProperty.call(values, name) ? String(values[name]) : match
  );
};
