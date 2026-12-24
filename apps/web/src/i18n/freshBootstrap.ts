import type enLocale from './locales/en.json';
import { translateWithInstance } from './coordinator';
import { fullWebI18n, fullWebLanguage } from './fullweb';

export type FreshBootstrapTextKey = keyof typeof enLocale.fresh_bootstrap;

export const bootstrapText = (
  key: FreshBootstrapTextKey,
  vars?: Record<string, string | number>,
  language = fullWebLanguage()
): string => {
  let value = translateWithInstance(fullWebI18n, `fresh_bootstrap.${key}`, language);
  if (vars) {
    for (const [k, v] of Object.entries(vars)) {
      value = value.split(`{${k}}`).join(String(v));
    }
  }
  return value;
};
