/**
 * 语言状态管理
 * 从原项目 src/modules/language.js 迁移
 */

import { create } from 'zustand';
import { createJSONStorage, persist, type StateStorage } from 'zustand/middleware';
import type { Language, LocaleId, TransitionalBundledLocale } from '@/types';
import { LANGUAGE_ORDER, STORAGE_KEY_LANGUAGE } from '@/utils/constants';
import i18n from '@/i18n';
import { getCoordinatedLanguage, subscribeCoordinatedLanguage } from '@/i18n/coordinator';
import { getInitialLanguage, isSupportedLanguage } from '@/utils/language';

const safeLanguageStorage: StateStorage = {
  getItem: (name) => {
    try {
      return typeof localStorage === 'undefined' ? null : localStorage.getItem(name);
    } catch {
      return null;
    }
  },
  setItem: (name, value) => {
    try {
      if (typeof localStorage !== 'undefined') {
        localStorage.setItem(name, value);
      }
    } catch {
      // Best-effort persistence: never abort in-memory locale switches or
      // external-pack cleanup when browser storage throws QuotaExceededError or SecurityError.
    }
  },
  removeItem: (name) => {
    try {
      if (typeof localStorage !== 'undefined') {
        localStorage.removeItem(name);
      }
    } catch {
      // Best-effort cleanup.
    }
  },
};

interface LanguageState {
  language: Language;
  setLanguage: (language: LocaleId) => void;
  toggleLanguage: () => void;
}

export const useLanguageStore = create<LanguageState>()(
  persist(
    (set, get) => ({
      language: getInitialLanguage(),

      setLanguage: (language) => {
        if (!isSupportedLanguage(language)) {
          return;
        }
        // 切换 i18next 语言
        i18n.changeLanguage(language);
        set({ language });
      },

      toggleLanguage: () => {
        const { language, setLanguage } = get();
        const currentIndex = LANGUAGE_ORDER.indexOf(language as TransitionalBundledLocale);
        const nextLanguage = LANGUAGE_ORDER[(currentIndex + 1) % LANGUAGE_ORDER.length];
        setLanguage(nextLanguage);
      }
    }),
    {
      name: STORAGE_KEY_LANGUAGE,
      storage: createJSONStorage(() => safeLanguageStorage),
      merge: (persistedState, currentState) => {
        const nextLanguage = (persistedState as Partial<LanguageState>)?.language;
        if (typeof nextLanguage === 'string' && isSupportedLanguage(nextLanguage)) {
          return {
            ...currentState,
            ...(persistedState as Partial<LanguageState>),
            language: nextLanguage
          };
        }
        return currentState;
      }
    }
  )
);

// When an active external locale pack is unregistered, coordinator transitions
// i18n instances back to `'en'`. Reconcile the store so language menu state
// never remains pinned to a removed external locale.
subscribeCoordinatedLanguage(() => {
  const current = useLanguageStore.getState().language;
  if (!isSupportedLanguage(current)) {
    const fallback = getCoordinatedLanguage('en');
    if (fallback !== current && isSupportedLanguage(fallback)) {
      useLanguageStore.setState({ language: fallback });
    }
  }
});
