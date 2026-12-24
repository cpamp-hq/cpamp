import { useEffect } from 'react';
import { getExplicitCoordinatedLanguage } from '@/i18n/coordinator';
import { useLanguageStore, useThemeStore, useVisualEffectsStore } from '@/stores';

export function AppLifecycle() {
  const initializeTheme = useThemeStore((state) => state.initializeTheme);
  const initializeVisualEffects = useVisualEffectsStore((state) => state.initializeVisualEffects);
  const language = useLanguageStore((state) => state.language);
  const setLanguage = useLanguageStore((state) => state.setLanguage);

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
    // external pack) when Console mounts lazily.
    if (getExplicitCoordinatedLanguage()) {
      return;
    }
    setLanguage(language);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []); // 仅用于首屏同步 i18n 语言

  return null;
}
