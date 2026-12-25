import type enLocale from './locales/en.json';
import { translateWithInstance } from './coordinator';
import { fullWebI18n, fullWebLanguage } from './fullweb';

export type UpgradeEntryKey = keyof typeof enLocale.upgrade_entry;

// The upgrade entry page is served before the main Full Web bundle.
// All copy lives in the shared `upgrade_entry` i18next namespace.
export const upgradeEntryText = (
  key: UpgradeEntryKey,
  language = fullWebLanguage()
): string => translateWithInstance(fullWebI18n, `upgrade_entry.${key}`, language);
