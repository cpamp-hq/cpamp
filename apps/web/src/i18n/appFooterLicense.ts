import { useSyncExternalStore } from 'react';

export type FooterLicenseLanguage = 'en' | 'zh-CN' | 'zh-TW' | 'ru';

const messages = {
  en: {
    trigger: 'Licenses',
    title: 'Licenses & third-party notices',
    close: 'Close',
    intro: 'Bundled offline with this build. Opening this dialog makes no network request.',
    cpampHeading: 'CPAMP License (MIT)',
    bundledSourcesHeading: 'Bundled assets & upstream notices ({{count}})',
    trademarkHeading: 'Third-party trademark notice',
    thirdPartyHeading: 'Third-party notices ({{count}} packages)',
    licenseExpression: 'License',
  },
  'zh-CN': {
    trigger: '开源许可',
    title: '开源许可与第三方声明',
    close: '关闭',
    intro: '随当前构建离线内置，打开此对话框不会发起网络请求。',
    cpampHeading: 'CPAMP 许可证（MIT）',
    bundledSourcesHeading: '内置静态资源与上游声明（{{count}} 项）',
    trademarkHeading: '第三方商标声明',
    thirdPartyHeading: '第三方声明（{{count}} 个软件包）',
    licenseExpression: '许可证',
  },
  'zh-TW': {
    trigger: '開源授權',
    title: '開源授權與第三方聲明',
    close: '關閉',
    intro: '隨目前建置離線內嵌，開啟此對話框不會發起網路請求。',
    cpampHeading: 'CPAMP 授權（MIT）',
    bundledSourcesHeading: '內建靜態資源與上游聲明（{{count}} 項）',
    trademarkHeading: '第三方商標聲明',
    thirdPartyHeading: '第三方聲明（{{count}} 個套件）',
    licenseExpression: '授權',
  },
  ru: {
    trigger: 'Лицензии',
    title: 'Лицензии и уведомления третьих сторон',
    close: 'Закрыть',
    intro: 'Встроено в эту сборку и доступно офлайн. Открытие окна не отправляет сетевых запросов.',
    cpampHeading: 'Лицензия CPAMP (MIT)',
    bundledSourcesHeading: 'Встроенные ресурсы и уведомления upstream ({{count}})',
    trademarkHeading: 'Уведомление о товарных знаках третьих сторон',
    thirdPartyHeading: 'Уведомления третьих сторон ({{count}} пакетов)',
    licenseExpression: 'Лицензия',
  },
} as const;

export type FooterLicenseKey = keyof (typeof messages)['en'];

const resolveLanguage = (raw: string | undefined): FooterLicenseLanguage => {
  const normalized = (raw || '').trim().toLowerCase();
  // Non-Chinese locales must never fall back to a Chinese translation: map
  // Russian to its bundled copy and every other non-Chinese tag (including
  // unsupported ones such as `ja` or `de`) to English.
  if (normalized === 'ru' || normalized.startsWith('ru-')) return 'ru';
  if (
    normalized === 'zh-tw' ||
    normalized === 'zh-hk' ||
    normalized === 'zh-mo' ||
    normalized.startsWith('zh-hant')
  ) {
    return 'zh-TW';
  }
  if (normalized === 'zh' || normalized.startsWith('zh-')) return 'zh-CN';
  return 'en';
};

export const appFooterLicenseLanguage = (): FooterLicenseLanguage => {
  if (typeof document === 'undefined') return 'en';
  return resolveLanguage(document.documentElement?.lang);
};

// Both the Console/Panel i18n instance (`src/i18n/index.ts`) and the Full Web
// Bootstrap i18n instance (`src/i18n/fullweb.ts`) keep `<html lang>` synced on
// every language change. Observing that attribute lets AppFooter stay reactive
// across every entry point without pulling either i18n bundle into the other.
const subscribeDocumentLanguage = (listener: () => void): (() => void) => {
  if (
    typeof document === 'undefined' ||
    !document.documentElement ||
    typeof MutationObserver === 'undefined'
  ) {
    return () => {};
  }
  const observer = new MutationObserver(listener);
  observer.observe(document.documentElement, {
    attributes: true,
    attributeFilter: ['lang'],
  });
  return () => observer.disconnect();
};

export const useAppFooterLicenseLanguage = (): FooterLicenseLanguage =>
  useSyncExternalStore(
    subscribeDocumentLanguage,
    appFooterLicenseLanguage,
    () => 'en' as FooterLicenseLanguage
  );

export const appFooterLicenseText = (
  key: FooterLicenseKey,
  values?: Record<string, string | number>,
  language: FooterLicenseLanguage = appFooterLicenseLanguage()
): string => {
  const template = messages[language][key];
  if (!values) return template;
  return template.replace(/\{\{(\w+)\}\}/g, (match, name: string) =>
    Object.prototype.hasOwnProperty.call(values, name) ? String(values[name]) : match
  );
};
