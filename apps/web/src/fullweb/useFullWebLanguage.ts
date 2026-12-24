import { useSyncExternalStore } from 'react';
import { getCoordinatorRevision } from '../i18n/coordinator';
import { fullWebLanguage, subscribeFullWebLanguage } from '../i18n/fullweb';

// The Full Web text helpers (`bootstrapJourneyText`, `shellText`,
// `freshExternal`, `artifactText`) are plain functions that read the active
// language while rendering, so a language switch or external pack replacement
// only reaches text that is already on screen when the component re-renders.
// Including the coordinator revision in the store snapshot guarantees re-render
// even when a pack is updated in place without changing the locale code.
export function useFullWebLanguage(): string {
  useSyncExternalStore(
    subscribeFullWebLanguage,
    () => `${fullWebLanguage()}:${getCoordinatorRevision()}`,
    () => `${fullWebLanguage()}:0`
  );
  return fullWebLanguage();
}
