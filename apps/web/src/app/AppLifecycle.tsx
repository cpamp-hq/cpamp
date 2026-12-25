import { useEffect } from 'react';
import i18n from '@/i18n';
import { getExplicitCoordinatedLanguage } from '@/i18n/coordinator';
import { bootstrapLanguagePackRuntime } from '@/i18n/runtime/bootstrap';
import { useLanguageStore, useThemeStore, useVisualEffectsStore } from '@/stores';

export function AppLifecycle() {
  const initializeTheme = useThemeStore((state) => state.initializeTheme);
  const initializeVisualEffects = useVisualEffectsStore((state) => state.initializeVisualEffects);

  useEffect(() => {
    const cleanupTheme = initializeTheme();
    return cleanupTheme;
  }, [initializeTheme]);

  useEffect(() => {
    initializeVisualEffects();
  }, [initializeVisualEffects]);

  useEffect(() => {
    // Preserve an active language already selected in this runtime session by
    // another coordinated entry (such as Full Web Bootstrap or an installed
    // external pack), and reconcile Zustand store state to match it even if
    // browser storage writes were blocked.
    const explicit = getExplicitCoordinatedLanguage();
    if (explicit) {
      const current = useLanguageStore.getState();
      if (current.language !== explicit || current.activeLocale !== explicit) {
        useLanguageStore.setState({
          language: explicit,
          activeLocale: explicit,
          ...(current.runtimeStatus === 'ready' ? { selectedLocale: explicit } : {}),
        });
      }
      return;
    }
    void bootstrapLanguagePackRuntime();
    const current = useLanguageStore.getState();
    if (current.runtimeStatus === 'ready' && current.language && i18n.language !== current.language) {
      void i18n.changeLanguage(current.language);
    }
  }, []); // 仅用于首屏同步 i18n 语言与有界语言包引导

  return null;
}
