import { useSyncExternalStore } from 'react';
import { createInstance } from 'i18next';
import {
  getCoordinatorRevision,
  getExplicitCoordinatedLanguage,
  normalizeCoordinatedLanguage,
  registerI18nInstance,
  subscribeCoordinatedLanguage,
  translateWithInstance,
  type LocaleResourceTree,
} from './coordinator';
import { TRANSITIONAL_FALLBACK_LNG } from './fallback';
import type { LocaleId, TransitionalBundledLocale } from './locale';
import {
  language as enLanguage,
  language_manager as enLanguageManager,
} from './locales/en.json';
import {
  language as zhCNLanguage,
  language_manager as zhCNLanguageManager,
} from './locales/zh-CN.json';
export type LanguageManagerKey = keyof typeof enLanguageManager;

// Keep the shared Language Switcher and Language Manager decoupled from both
// Console (`src/i18n/index.ts`) and Full Web (`src/i18n/fullweb.ts`) bundles
// while routing all copy through i18next, following I18N-0 (`en` + `zh-CN`
// maintained; frozen `zh-TW`/`ru` inherit via `TRANSITIONAL_FALLBACK_LNG`),
// and automatically accepting external Language Pack registrations.
const languageManagerI18n = createInstance();
void languageManagerI18n.init({
  resources: {
    en: {
      translation: {
        language: enLanguage,
        language_manager: enLanguageManager,
      },
    },
    'zh-CN': {
      translation: {
        language: zhCNLanguage,
        language_manager: zhCNLanguageManager,
      },
    },
  },
  lng: 'en',
  load: 'currentOnly',
  fallbackLng: TRANSITIONAL_FALLBACK_LNG,
  initAsync: false,
  interpolation: { escapeValue: false },
});

registerI18nInstance({
  id: 'language-manager',
  instance: languageManagerI18n,
  transformBundle: (root: LocaleResourceTree): LocaleResourceTree => {
    const projected: LocaleResourceTree = {};
    if (root.language && typeof root.language === 'object' && !Array.isArray(root.language)) {
      projected.language = root.language;
    }
    if (
      root.language_manager &&
      typeof root.language_manager === 'object' &&
      !Array.isArray(root.language_manager)
    ) {
      projected.language_manager = root.language_manager;
    }
    return projected;
  },
});

const resolveLanguage = (raw: string | undefined | null): LocaleId => {
  const trimmed = (raw || '').trim();
  if (!trimmed) return 'en';
  return normalizeCoordinatedLanguage(trimmed, languageManagerI18n);
};

export const languageManagerLanguage = (): LocaleId => {
  const explicit = getExplicitCoordinatedLanguage();
  if (explicit) {
    return resolveLanguage(explicit);
  }
  if (typeof document !== 'undefined' && document.documentElement?.lang) {
    return resolveLanguage(document.documentElement.lang);
  }
  return 'en';
};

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

export const useLanguageManagerLanguage = (): LocaleId => {
  useSyncExternalStore(
    subscribeDocumentLanguage,
    () => `${languageManagerLanguage()}:${getCoordinatorRevision()}`,
    () => 'en:0'
  );
  return languageManagerLanguage();
};

export const languageManagerText = (
  key: LanguageManagerKey,
  values?: Record<string, string | number>,
  language: LocaleId = languageManagerLanguage()
): string => {
  const resolved = resolveLanguage(language);
  const template = translateWithInstance(
    languageManagerI18n,
    `language_manager.${key}`,
    resolved,
    { skipInterpolation: true }
  );
  if (!values) return template;
  return template.replace(/\{\{(\w+)\}\}/g, (match, name: string) =>
    Object.prototype.hasOwnProperty.call(values, name) ? String(values[name]) : match
  );
};

export const languageSwitchLabel = (language: LocaleId = languageManagerLanguage()): string => {
  const resolved = resolveLanguage(language);
  return translateWithInstance(languageManagerI18n, 'language.switch', resolved, {
    skipInterpolation: true,
  });
};

export const bundledLocaleNativeName = (locale: TransitionalBundledLocale): string => {
  switch (locale) {
    case 'zh-CN':
      return enLanguage.chinese;
    case 'zh-TW':
      return enLanguage.chinese_tw;
    case 'en':
      return enLanguage.english;
    case 'ru':
      return enLanguage.russian;
  }
};
