import type enLocale from './locales/en.json';
import { translateWithInstance } from './coordinator';
import { fullWebI18n, fullWebLanguage } from './fullweb';

export type FreshArtifactTextKey = keyof typeof enLocale.fresh_artifact;

export const artifactText = (
  key: FreshArtifactTextKey,
  vars?: Record<string, string | number>,
  language = fullWebLanguage()
): string => {
  let value = translateWithInstance(fullWebI18n, `fresh_artifact.${key}`, language);
  if (vars) {
    for (const [k, v] of Object.entries(vars)) {
      value = value.split(`{${k}}`).join(String(v));
    }
  }
  return value;
};
