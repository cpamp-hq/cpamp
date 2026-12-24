/**
 * i18next 国际化配置
 */

import i18n from 'i18next';
import { initReactI18next } from 'react-i18next';
import zhCN from './locales/zh-CN.json';
import zhTW from './locales/zh-TW.json';
import en from './locales/en.json';
import ru from './locales/ru.json';
import { getInitialLanguage } from '@/utils/language';
import { TRANSITIONAL_FALLBACK_LNG } from './fallback';
import { registerI18nInstance } from './coordinator';

i18n.use(initReactI18next).init({
  resources: {
    'zh-CN': { translation: zhCN },
    'zh-TW': { translation: zhTW },
    en: { translation: en },
    ru: { translation: ru }
  },
  lng: getInitialLanguage(),
  load: 'currentOnly',
  fallbackLng: TRANSITIONAL_FALLBACK_LNG,
  interpolation: {
    escapeValue: false
  },
  react: {
    useSuspense: false,
    bindI18n: 'languageChanged loaded',
    bindI18nStore: 'added removed'
  }
});

// Single authority for `<html lang>`, external pack replay, and cross-entry
// language synchronization lives in `coordinator.ts`.
registerI18nInstance({
  id: 'console',
  instance: i18n,
});

export default i18n;
