import type enLocale from './locales/en.json';
import { translateWithInstance } from './coordinator';
import { fullWebI18n, fullWebLanguage } from './fullweb';

export type FreshKeyWorkspaceKey = keyof typeof enLocale.fresh_key_workspace;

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
  if (language === 'zh-TW') {
    return kind === 'listed' ? `目前顯示 ${count} 把` : `總計 ${count} 把`;
  }
  if (language.startsWith('zh')) {
    return kind === 'listed' ? `当前显示 ${count} 把` : `总计 ${count} 把`;
  }
  if (language === 'ru') {
    const rule = new Intl.PluralRules('ru').select(count);
    const noun = rule === 'one' ? 'ключ' : rule === 'few' ? 'ключа' : 'ключей';
    if (kind === 'listed') {
      const verb = rule === 'one' ? 'Показан' : 'Показано';
      return `${verb} ${count} ${noun}`;
    }
    return `Всего ${count} ${noun}`;
  }
  const noun = new Intl.PluralRules('en').select(count) === 'one' ? 'key' : 'keys';
  return kind === 'listed' ? `Showing ${count} ${noun}` : `Total ${count} ${noun}`;
}

export function formatKeyTableCount(count: number, languageOverride?: string): string {
  const language = languageOverride || fullWebLanguage();
  if (language === 'zh-TW') return `共 ${count} 項`;
  if (language.startsWith('zh')) return `共 ${count} 项`;
  if (language.startsWith('ru')) return `Всего: ${count}`;
  const noun = new Intl.PluralRules('en').select(count) === 'one' ? 'item' : 'items';
  return `${count} ${noun}`;
}

export function formatKeyPageSizeOption(size: number, languageOverride?: string): string {
  const language = languageOverride || fullWebLanguage();
  if (language === 'zh-TW') return `${size} 條/頁`;
  if (language.startsWith('zh')) return `${size} 条/页`;
  if (language === 'ru') return `${size} / стр.`;
  return `${size} / page`;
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
  if (language === 'zh-TW') {
    return `第 ${page} / ${totalPages} 頁 · 顯示 ${startItem}-${endItem} / ${total}`;
  }
  if (language.startsWith('zh')) {
    return `第 ${page} / ${totalPages} 页 · 显示 ${startItem}-${endItem} / ${total}`;
  }
  if (language.startsWith('ru')) {
    return `Страница ${page} / ${totalPages} · Показано ${startItem}-${endItem} / ${total}`;
  }
  return `Page ${page} / ${totalPages} · Showing ${startItem}-${endItem} / ${total}`;
}

export function formatKeyModelsSummaryLine(
  totalModels: number,
  languageOverride?: string
): string {
  const language = languageOverride || fullWebLanguage();
  if (language === 'zh-TW') return `共 ${totalModels} 個模型`;
  if (language.startsWith('zh')) return `共 ${totalModels} 个模型`;
  if (language.startsWith('ru')) return `${totalModels} мод.`;
  const modelNoun = totalModels === 1 ? 'model' : 'models';
  return `${totalModels} ${modelNoun}`;
}

export function formatKeyUsageColumnHeader(
  window: '24h' | '7d' | '30d',
  languageOverride?: string
): string {
  const language = languageOverride || fullWebLanguage();
  if (language === 'zh-TW' || language.startsWith('zh')) {
    return `用量 (${window})`;
  }
  if (language.startsWith('ru')) {
    const winText = window === '24h' ? '24 ч' : window === '7d' ? '7 д' : '30 д';
    return `Расход (${winText})`;
  }
  return `Usage (${window})`;
}

export function formatKeyModelsPopoverTitle(
  window: '24h' | '7d' | '30d',
  languageOverride?: string
): string {
  const language = languageOverride || fullWebLanguage();
  if (language === 'zh-TW') return `近 ${window} 模型調用分佈`;
  if (language.startsWith('zh')) return `近 ${window} 模型调用分布`;
  if (language.startsWith('ru')) {
    const winText = window === '24h' ? '24 ч' : window === '7d' ? '7 д' : '30 д';
    return `Распределение моделей (${winText})`;
  }
  return `Model breakdown (${window})`;
}

export function formatKeySortFieldCalls(
  window: '24h' | '7d' | '30d',
  languageOverride?: string
): string {
  const language = languageOverride || fullWebLanguage();
  if (language === 'zh-TW') return `${window} 呼叫`;
  if (language.startsWith('zh')) return `${window} 调用`;
  if (language.startsWith('ru')) {
    const winText = window === '24h' ? '24ч' : window === '7d' ? '7д' : '30д';
    return `Вызовы (${winText})`;
  }
  return `Calls (${window})`;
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
    if (language === 'zh-TW') return `其餘 ${count} 個模型 · ${callsText}`;
    if (language.startsWith('zh')) return `其余 ${count} 个模型 · ${callsText}`;
    if (language.startsWith('ru')) return `Остальные (${count}): ${callsText}`;
    const noun = count === 1 ? 'other model' : 'other models';
    return `${count} ${noun} · ${callsText}`;
  }

  const pctStr = String(pct ?? 0);
  if (amount) {
    if (!language.startsWith('zh') && !language.startsWith('ru') && count === 1) {
      return `1 other model · ${amount} (${pctStr}%)`;
    }
    return keyWorkspaceText('cardOtherModelsSummary', language)
      .replace('{count}', String(count))
      .replace('{amount}', amount)
      .replace('{pct}', pctStr);
  }

  if (!language.startsWith('zh') && !language.startsWith('ru') && count === 1) {
    return `1 other model (${pctStr}%)`;
  }
  return keyWorkspaceText('cardOtherModelsPctOnly', language)
    .replace('{count}', String(count))
    .replace('{pct}', pctStr);
}
