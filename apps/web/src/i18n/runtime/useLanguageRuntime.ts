import { useSyncExternalStore } from 'react';
import { hasRegisteredLocaleResource } from '../coordinator';
import { isTransitionalBundledLocale, type LocaleId } from '../locale';
import { languagePackRuntime, type LanguagePackRuntime } from './manager';
import type { LanguageRuntimeState } from './types';

export function isRuntimeDegraded(state: LanguageRuntimeState): boolean {
  if (
    state.status === 'missing_pack' ||
    state.status === 'load_failed' ||
    state.status === 'timeout'
  ) {
    return true;
  }
  return state.status !== 'loading' && state.selectedLocale !== state.activeLocale;
}

/**
 * Single effective-locale rule shared by LanguageSwitcher and LanguageManagerDialog:
 * - When degraded, always reflects `runtimeState.activeLocale` (`'en'`).
 * - While local IndexedDB hydration is in flight (`status === 'loading'`) or when
 *   a direct i18n switch moved the coordinator on the default runtime, preserves
 *   the live rendered coordinator locale instead of prematurely claiming `'en'`.
 */
export function resolveEffectiveActiveLocale(
  runtimeState: LanguageRuntimeState,
  coordinatorLanguage: LocaleId,
  isDefaultRuntime: boolean
): LocaleId {
  if (isRuntimeDegraded(runtimeState)) {
    return runtimeState.activeLocale;
  }
  const coordinatorReady =
    isTransitionalBundledLocale(coordinatorLanguage) ||
    hasRegisteredLocaleResource(coordinatorLanguage);
  if (runtimeState.status === 'loading' && coordinatorReady) {
    return coordinatorLanguage;
  }
  if (isDefaultRuntime && coordinatorReady) {
    return coordinatorLanguage;
  }
  return runtimeState.activeLocale;
}

export function useLanguageRuntime(
  runtime: LanguagePackRuntime = languagePackRuntime
): LanguageRuntimeState {
  return useSyncExternalStore(
    (listener) => runtime.subscribe(listener),
    () => runtime.getState(),
    () => runtime.getState()
  );
}
