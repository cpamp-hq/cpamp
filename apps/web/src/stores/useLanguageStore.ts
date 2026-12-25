/**
 * 语言状态管理
 *
 * 维护 `selectedLocale`（用户期望语种）与 `activeLocale`（当前实际生效语种，同步
 * 映射至兼容字段 `language`）的状态分离；仅写入独立语言包偏好键
 * `cpamp-language-preference-v1`，只读保留旧 `cli-proxy-language`。
 */

import { create } from 'zustand';
import type { Language, LocaleId, TransitionalBundledLocale } from '@/types';
import { LANGUAGE_ORDER } from '@/utils/constants';
import i18n from '@/i18n';
import {
  getCoordinatedLanguage,
  getExplicitCoordinatedLanguage,
  subscribeCoordinatedLanguage,
} from '@/i18n/coordinator';
import { languagePackRuntime } from '@/i18n/runtime/manager';
import type { LanguageRuntimeStatus } from '@/i18n/runtime/types';
import { resolveInitialLanguageSync } from '@/i18n/runtime/bootstrap';
import { isSupportedLanguage } from '@/utils/language';

interface LanguageState {
  /** Active effective locale (alias of `activeLocale` for existing UI consumers). */
  language: Language;
  /** User-selected desired locale (preserved even when an external pack is degraded). */
  selectedLocale: LocaleId;
  /** Currently active rendered locale (`'en'` when an external pack fails/times out). */
  activeLocale: LocaleId;
  /** Observable Language Pack Runtime hydration/degradation status. */
  runtimeStatus: LanguageRuntimeStatus;
  /** Diagnostic detail when `runtimeStatus` is degraded. */
  runtimeError: string | null;
  /** Read-only legacy `cli-proxy-language` value preserved for I18N-E migration UI. */
  legacyLocale: LocaleId | null;
  setLanguage: (language: LocaleId) => void;
  toggleLanguage: () => void;
}

const initialActivation = resolveInitialLanguageSync();
const initialRuntime = languagePackRuntime.getState();
const initialExplicit = getExplicitCoordinatedLanguage();
const hasExplicitActive = Boolean(initialExplicit && isSupportedLanguage(initialExplicit));
const initialActive: Language = hasExplicitActive
  ? (initialExplicit as Language)
  : initialActivation.activeLocale;
const initialSelected: LocaleId = hasExplicitActive
  ? initialRuntime.status !== 'ready'
    ? initialRuntime.selectedLocale
    : (initialExplicit as LocaleId)
  : initialActivation.selectedLocale;
const initialStatus: LanguageRuntimeStatus = hasExplicitActive
  ? initialRuntime.status
  : initialActivation.needsAsyncHydration
    ? initialRuntime.status === 'ready'
      ? 'loading'
      : initialRuntime.status
    : 'ready';
const initialError: string | null =
  initialStatus !== 'ready' ? initialRuntime.error : null;
export const useLanguageStore = create<LanguageState>((set, get) => ({
  language: initialActive,
  selectedLocale: initialSelected,
  activeLocale: initialActive,
  runtimeStatus: initialStatus,
  runtimeError: initialError,
  legacyLocale: initialActivation.legacyLocale,

  setLanguage: (language) => {
    if (!isSupportedLanguage(language)) {
      return;
    }
    // Persist exclusively to the dedicated v2 preference key (legacy key stays read-only).
    languagePackRuntime.recordActiveLocale(language, { persist: true });
    // 切换 i18next 语言
    void i18n.changeLanguage(language);
    set({
      language,
      selectedLocale: language,
      activeLocale: language,
      runtimeStatus: 'ready',
      runtimeError: null,
    });
  },

  toggleLanguage: () => {
    const { language, setLanguage } = get();
    const currentIndex = LANGUAGE_ORDER.indexOf(language as TransitionalBundledLocale);
    const nextLanguage = LANGUAGE_ORDER[(currentIndex + 1) % LANGUAGE_ORDER.length];
    setLanguage(nextLanguage);
  },
}));

// Keep Zustand language store aligned with Language Pack Runtime transitions
// (bounded bootstrap hydration, degradation to `en`, install/uninstall).
languagePackRuntime.subscribe(() => {
  const runtime = languagePackRuntime.getState();
  const current = useLanguageStore.getState();
  if (
    current.language !== runtime.activeLocale ||
    current.activeLocale !== runtime.activeLocale ||
    current.selectedLocale !== runtime.selectedLocale ||
    current.runtimeStatus !== runtime.status ||
    current.runtimeError !== runtime.error ||
    current.legacyLocale !== runtime.legacyLocale
  ) {
    useLanguageStore.setState({
      language: runtime.activeLocale,
      activeLocale: runtime.activeLocale,
      selectedLocale: runtime.selectedLocale,
      runtimeStatus: runtime.status,
      runtimeError: runtime.error,
      legacyLocale: runtime.legacyLocale,
    });
  }
});

// When an active external locale pack is unregistered directly via coordinator,
// coordinator transitions i18n instances back to `'en'`. Reconcile the store so
// language menu state never remains pinned to a removed external locale.
subscribeCoordinatedLanguage(() => {
  const current = useLanguageStore.getState().language;
  if (!isSupportedLanguage(current)) {
    const fallback = getCoordinatedLanguage('en');
    if (fallback !== current && isSupportedLanguage(fallback)) {
      useLanguageStore.setState({
        language: fallback,
        activeLocale: fallback,
      });
    }
  }
});
