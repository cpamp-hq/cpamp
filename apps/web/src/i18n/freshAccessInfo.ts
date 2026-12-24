import type enLocale from './locales/en.json';
import { translateWithInstance } from './coordinator';
import { fullWebI18n, fullWebLanguage } from './fullweb';

export type FreshAccessInfoTextKey = keyof typeof enLocale.fresh_access_info;

export function accessInfoText(
  key: FreshAccessInfoTextKey,
  language = fullWebLanguage()
): string {
  return translateWithInstance(fullWebI18n, `fresh_access_info.${key}`, language);
}
