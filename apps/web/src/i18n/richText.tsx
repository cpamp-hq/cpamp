import { createElement, type ReactElement } from 'react';
import {
  RICH_MESSAGES_CONTRACT,
  type AllowedRichTagName,
  type RichMessageKey,
} from './messageContract';

const RICH_COMPONENT_FACTORIES: Record<AllowedRichTagName, () => ReactElement> = {
  code: () => createElement('code'),
};

/**
 * Builds the React `components` map for `<Trans>` strictly from the frozen
 * `RICH_MESSAGES_CONTRACT` allowlist so UI code and the message contract share
 * a single source of truth.
 */
export function getRichMessageComponents(key: RichMessageKey): Record<string, ReactElement> {
  const components: Record<string, ReactElement> = {};
  for (const tagName of RICH_MESSAGES_CONTRACT[key].components) {
    components[tagName] = RICH_COMPONENT_FACTORIES[tagName]();
  }
  return components;
}
