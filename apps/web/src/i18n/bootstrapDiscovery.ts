import type enLocale from './locales/en.json';
import { translateWithInstance } from './coordinator';
import { fullWebI18n, fullWebLanguage } from './fullweb';

export type BootstrapDiscoveryTextKey = keyof typeof enLocale.bootstrap_discovery;

export function bootstrapDiscoveryText(
  key: BootstrapDiscoveryTextKey,
  language = fullWebLanguage()
): string {
  return translateWithInstance(fullWebI18n, `bootstrap_discovery.${key}`, language);
}
