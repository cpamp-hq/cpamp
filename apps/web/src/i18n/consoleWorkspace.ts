import type enLocale from './locales/en.json';
import { translateWithInstance } from './coordinator';
import { fullWebI18n, fullWebLanguage } from './fullweb';

export function workspaceText(
  key: keyof typeof enLocale.console_workspace,
  language = fullWebLanguage()
): string {
  return translateWithInstance(fullWebI18n, `console_workspace.${key}`, language);
}
