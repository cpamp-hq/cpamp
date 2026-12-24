import type enLocale from './locales/en.json';
import { translateCoordinated } from './coordinator';
import './fullweb';

export type ConfigurationWorkspaceKey = keyof typeof enLocale.configuration_workspace;

export function configurationText(key: ConfigurationWorkspaceKey, count?: number): string {
  return translateCoordinated(`configuration_workspace.${key}`).replace(
    '{count}',
    String(count ?? '')
  );
}
