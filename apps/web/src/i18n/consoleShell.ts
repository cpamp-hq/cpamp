import type enLocale from './locales/en.json';
import { translateWithInstance } from './coordinator';
import { fullWebI18n } from './fullweb';

export const shellText = (key: keyof typeof enLocale.console_shell): string =>
  translateWithInstance(fullWebI18n, `console_shell.${key}`);
