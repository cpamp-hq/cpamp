import type enLocale from './locales/en.json';
import { translateCoordinated } from './coordinator';
import './fullweb';

export type ReferenceTextKey = keyof typeof enLocale.configuration_reference;

export function referenceText(key: ReferenceTextKey): string {
  return translateCoordinated(`configuration_reference.${key}`);
}
