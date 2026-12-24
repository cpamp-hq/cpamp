import { useSyncExternalStore } from 'react';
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

export function useLanguageRuntime(
  runtime: LanguagePackRuntime = languagePackRuntime
): LanguageRuntimeState {
  return useSyncExternalStore(
    (listener) => runtime.subscribe(listener),
    () => runtime.getState(),
    () => runtime.getState()
  );
}
