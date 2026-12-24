import type enLocale from './locales/en.json';
import { translateWithInstance } from './coordinator';
import { fullWebI18n, fullWebLanguage } from './fullweb';

export type FreshKeyWorkspaceKey = keyof typeof enLocale.fresh_key_workspace;

const USAGE_WINDOW_SHORT_KEY: Record<'24h' | '7d' | '30d', FreshKeyWorkspaceKey> = {
  '24h': 'usageWindowShort24h',
  '7d': 'usageWindowShort7d',
  '30d': 'usageWindowShort30d',
};

const SORT_FIELD_CALLS_KEY: Record<'24h' | '7d' | '30d', FreshKeyWorkspaceKey> = {
  '24h': 'sortFieldCalls24h',
  '7d': 'sortFieldCalls7d',
  '30d': 'sortFieldCalls30d',
};

export function keyWorkspaceText(key: FreshKeyWorkspaceKey, languageOverride?: string): string {
  const language = languageOverride || fullWebLanguage();
  return translateWithInstance(fullWebI18n, `fresh_key_workspace.${key}`, language);
}

export function formatKeyListFooterCount(
  kind: 'listed' | 'total',
  count: number,
  languageOverride?: string
): string {
  const language = languageOverride || fullWebLanguage();
  const key = kind === 'listed' ? 'listFooterListed' : 'listFooterTotal';
  return translateWithInstance(fullWebI18n, `fresh_key_workspace.${key}`, language, { count });
}

export function formatKeyTableCount(count: number, languageOverride?: string): string {
  const language = languageOverride || fullWebLanguage();
  return translateWithInstance(fullWebI18n, 'fresh_key_workspace.tableCount', language, { count });
}

export function formatKeyPageSizeOption(size: number, languageOverride?: string): string {
  const language = languageOverride || fullWebLanguage();
  return translateWithInstance(fullWebI18n, 'fresh_key_workspace.pageSizeOption', language, {
    size,
  });
}

export function formatKeyPaginationInfo(
  page: number,
  totalPages: number,
  startItem: number,
  endItem: number,
  total: number,
  languageOverride?: string
): string {
  const language = languageOverride || fullWebLanguage();
  return translateWithInstance(fullWebI18n, 'fresh_key_workspace.paginationInfo', language, {
    page,
    totalPages,
    startItem,
    endItem,
    total,
  });
}

export function formatKeyModelsSummaryLine(
  totalModels: number,
  languageOverride?: string
): string {
  const language = languageOverride || fullWebLanguage();
  return translateWithInstance(fullWebI18n, 'fresh_key_workspace.modelsSummaryLine', language, {
    count: totalModels,
  });
}

export function formatKeyUsageColumnHeader(
  window: '24h' | '7d' | '30d',
  languageOverride?: string
): string {
  const language = languageOverride || fullWebLanguage();
  const windowLabel = keyWorkspaceText(USAGE_WINDOW_SHORT_KEY[window], language);
  return translateWithInstance(fullWebI18n, 'fresh_key_workspace.usageColumnHeader', language, {
    window: windowLabel,
  });
}

export function formatKeyModelsPopoverTitle(
  window: '24h' | '7d' | '30d',
  languageOverride?: string
): string {
  const language = languageOverride || fullWebLanguage();
  const windowLabel = keyWorkspaceText(USAGE_WINDOW_SHORT_KEY[window], language);
  return translateWithInstance(fullWebI18n, 'fresh_key_workspace.modelsPopoverTitle', language, {
    window: windowLabel,
  });
}

export function formatKeySortFieldCalls(
  window: '24h' | '7d' | '30d',
  languageOverride?: string
): string {
  return keyWorkspaceText(SORT_FIELD_CALLS_KEY[window], languageOverride);
}

export function formatKeyOtherModelsSummary(
  options: {
    count: number;
    amount?: string | null;
    pct?: number | null;
    callsText?: string | null;
  },
  languageOverride?: string
): string {
  const { count, amount, pct, callsText } = options;
  const language = languageOverride || fullWebLanguage();

  if (callsText) {
    return translateWithInstance(
      fullWebI18n,
      'fresh_key_workspace.cardOtherModelsCalls',
      language,
      { count, callsText }
    );
  }

  const pctStr = String(pct ?? 0);
  if (amount) {
    return translateWithInstance(
      fullWebI18n,
      'fresh_key_workspace.cardOtherModelsSummary',
      language,
      { count, amount, pct: pctStr }
    );
  }

  return translateWithInstance(
    fullWebI18n,
    'fresh_key_workspace.cardOtherModelsPctOnly',
    language,
    { count, pct: pctStr }
  );
}
