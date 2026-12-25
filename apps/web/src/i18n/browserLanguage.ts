import { classifyBundledLocaleAlias, type LocaleId } from './locale';

// The one browser-language mapping both entries share. It carries no store,
// storage or transport import, so the Bootstrap graph can use it without
// pulling the Console language store (tests/frontendTransportIsolation).

/** Maps a BCP-47 tag onto the initial bundled locale; unknown tags become `en`. */
export const languageFromTag = (tag: string): LocaleId =>
  classifyBundledLocaleAlias(tag) ?? 'en';

/** The language a first visit starts on when nothing is persisted yet. */
export const browserLanguage = (): LocaleId => {
  if (typeof navigator === 'undefined') {
    return 'zh-CN';
  }
  const raw = navigator.languages?.[0] || navigator.language || 'zh-CN';
  return languageFromTag(raw);
};
