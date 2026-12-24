import { createInstance } from 'i18next';
import { afterEach, describe, expect, it } from 'vitest';
import en from './locales/en.json';
import zhCN from './locales/zh-CN.json';
import { TRANSITIONAL_FALLBACK_LNG } from './fallback';
import consoleI18n from './index';
import { fullWebI18n, fullWebText, setFullWebLanguage } from './fullweb';
import {
  registerI18nInstance,
  registerLocaleResources,
  setCoordinatedLanguage,
  unregisterLocaleResources,
} from './coordinator';
import { appFooterLicenseText } from './appFooterLicense';
import { configurationText } from './configurationWorkspace';
import { adoptText } from './freshAdopt';
import { externalWorkspaceText } from './freshExternal';
import { keyWorkspaceText } from './freshKeyWorkspace';
import { upgradeWizardText } from './upgradeWizard';

const PLURAL_SUFFIXES = ['_zero', '_one', '_two', '_few', '_many', '_other'] as const;

type LeafValue = string | string[];

function flattenLeaves(
  source: Record<string, unknown>,
  prefix = '',
  out = new Map<string, LeafValue>()
): Map<string, LeafValue> {
  for (const [key, value] of Object.entries(source)) {
    const next = prefix ? `${prefix}.${key}` : key;
    if (typeof value === 'string') {
      out.set(next, value);
    } else if (Array.isArray(value)) {
      out.set(next, value.map(String));
    } else if (value && typeof value === 'object') {
      flattenLeaves(value as Record<string, unknown>, next, out);
    } else {
      throw new Error(`Unexpected translation value at ${next}: ${typeof value}`);
    }
  }
  return out;
}

function splitPluralAndPlainKeys(leaves: Map<string, LeafValue>) {
  const candidates = new Map<string, Set<string>>();
  for (const key of leaves.keys()) {
    const suffix = PLURAL_SUFFIXES.find((candidate) => key.endsWith(candidate));
    if (!suffix) continue;
    const base = key.slice(0, -suffix.length);
    const suffixes = candidates.get(base) ?? new Set<string>();
    suffixes.add(suffix);
    candidates.set(base, suffixes);
  }
  const pluralFamilies = new Map<string, Set<string>>();
  const pluralLeafKeys = new Set<string>();
  for (const [base, suffixes] of candidates.entries()) {
    if (suffixes.has('_other') || suffixes.size > 1) {
      pluralFamilies.set(base, suffixes);
      for (const suffix of suffixes) {
        pluralLeafKeys.add(`${base}${suffix}`);
      }
    }
  }
  const plainKeys = new Set<string>();
  for (const key of leaves.keys()) {
    if (!pluralLeafKeys.has(key)) plainKeys.add(key);
  }
  return { plainKeys, pluralFamilies };
}

function interpolationPlaceholders(message: string): string[] {
  const vars = new Set<string>();
  for (const match of message.matchAll(/\{\{\s*([^{}]+?)\s*\}\}/g)) {
    const name = match[1].split(',')[0].trim();
    if (name) vars.add(name);
  }
  return [...vars].sort();
}

const rawSources = import.meta.glob<string>(
  ['../**/*.ts', '../**/*.tsx', '!../**/*.test.ts', '!../**/*.test.tsx'],
  { query: '?raw', import: 'default', eager: true }
);

function detectInlineFourLocaleDictionary(source: string): string | null {
  if (/readonly\s*\[\s*string\s*,\s*string\s*,\s*string\s*,\s*string\s*\]/.test(source)) {
    return '4-tuple inline dictionary';
  }
  const hasSeparateLocaleTables = ['en', 'zh', 'tw', 'ru'].every((name) =>
    new RegExp(`\\bconst\\s+${name}\\b[^=]*=\\s*\\{`).test(source)
  );
  if (hasSeparateLocaleTables) {
    return 'en/zh/tw/ru const inline tables';
  }
  const hasNestedLocaleObjects =
    ['en', 'zh-CN', 'zh-TW', 'ru'].every((loc) =>
      new RegExp(`(?:['"]${loc}['"]|\\b${loc}\\b)\\s*:\\s*\\{`).test(source)
    ) && !/['"]zh-CN['"]\s*:\s*\{\s*translation\s*:/.test(source);
  if (hasNestedLocaleObjects) {
    return '4-locale nested inline object';
  }
  return null;
}

// All 15 legacy inline 4-locale dictionaries have been consolidated into JSON
// resources (I18N-A1). Zero inline 4-locale .ts dictionary modules are allowed.
const INTENTIONALLY_EMPTY_KEYS: Record<string, readonly ('en' | 'zh-CN')[]> = {
  'upgrade_wizard.main.progressStageNote': ['zh-CN'],
  'upgrade_entry.next': ['en', 'zh-CN'],
};
describe('I18N-0 maintained locale parity (en <-> zh-CN)', () => {
  const enLeaves = flattenLeaves(en as Record<string, unknown>);
  const zhCNLeaves = flattenLeaves(zhCN as Record<string, unknown>);

  it('enforces exact bidirectional plain-key and plural-family parity between en and zh-CN', () => {
    const enSplit = splitPluralAndPlainKeys(enLeaves);
    const zhSplit = splitPluralAndPlainKeys(zhCNLeaves);

    const missingInZhCN = [...enSplit.plainKeys].filter((k) => !zhSplit.plainKeys.has(k)).sort();
    const missingInEn = [...zhSplit.plainKeys].filter((k) => !enSplit.plainKeys.has(k)).sort();
    expect(missingInZhCN, 'keys present in en.json but missing in zh-CN.json').toEqual([]);
    expect(missingInEn, 'keys present in zh-CN.json but missing in en.json').toEqual([]);

    const enFamilies = [...enSplit.pluralFamilies.keys()].sort();
    const zhFamilies = [...zhSplit.pluralFamilies.keys()].sort();
    expect(zhFamilies, 'plural families must match between en and zh-CN').toEqual(enFamilies);

    for (const base of enFamilies) {
      expect(enSplit.pluralFamilies.get(base)?.has('_one'), `en ${base}_one`).toBe(true);
      expect(enSplit.pluralFamilies.get(base)?.has('_other'), `en ${base}_other`).toBe(true);
      expect(zhSplit.pluralFamilies.get(base)?.has('_other'), `zh-CN ${base}_other`).toBe(true);
    }
  });

  it('keeps value shapes, non-empty strings, and {{placeholder}} sets aligned between en and zh-CN', () => {
    const mismatches: string[] = [];
    for (const [key, enValue] of enLeaves.entries()) {
      const zhValue = zhCNLeaves.get(key);
      if (zhValue === undefined) continue;

      if (Array.isArray(enValue) !== Array.isArray(zhValue)) {
        mismatches.push(`${key}: value shape mismatch`);
        continue;
      }
      if (Array.isArray(enValue) && Array.isArray(zhValue)) {
        if (enValue.length === 0 || zhValue.length === 0) {
          mismatches.push(`${key}: empty array`);
        }
        continue;
      }
      const enStr = enValue as string;
      const zhStr = zhValue as string;
      const allowedEmpty = INTENTIONALLY_EMPTY_KEYS[key] ?? [];
      if (
        (!enStr.trim() && !allowedEmpty.includes('en')) ||
        (!zhStr.trim() && !allowedEmpty.includes('zh-CN'))
      ) {
        mismatches.push(`${key}: empty string`);
      }
      const enVars = interpolationPlaceholders(enStr);
      const zhVars = interpolationPlaceholders(zhStr);
      if (enVars.join(',') !== zhVars.join(',')) {
        mismatches.push(`${key}: placeholders en=[${enVars.join(',')}] zh-CN=[${zhVars.join(',')}]`);
      }
    }
    expect(mismatches).toEqual([]);
  });
});

describe('I18N-0 transitional fallback semantics', () => {
  afterEach(async () => {
    await consoleI18n.changeLanguage('zh-CN');
    setFullWebLanguage('zh-CN');
  });

  it('falls back zh-TW -> [zh-CN, en] and ru / other non-Chinese locales -> en', () => {
    const instance = createInstance();
    void instance.init({
      resources: {
        en: {
          translation: {
            onlyEn: 'English only',
            zhAndEn: 'English fallback',
            allLocales: 'English all',
          },
        },
        'zh-CN': {
          translation: {
            zhAndEn: '简体中文兜底',
            allLocales: '简体中文',
          },
        },
        'zh-TW': {
          translation: {
            allLocales: '繁體中文',
          },
        },
        ru: {
          translation: {
            allLocales: 'Русский',
          },
        },
      },
      lng: 'zh-TW',
      fallbackLng: TRANSITIONAL_FALLBACK_LNG,
      initAsync: false,
      interpolation: { escapeValue: false },
    });

    // zh-TW keeps its own keys, falls back to zh-CN next, then en
    expect(instance.t('allLocales')).toBe('繁體中文');
    expect(instance.t('zhAndEn')).toBe('简体中文兜底');
    expect(instance.t('onlyEn')).toBe('English only');

    // ru keeps its own keys and falls back directly to en (never zh-CN)
    void instance.changeLanguage('ru');
    expect(instance.t('allLocales')).toBe('Русский');
    expect(instance.t('zhAndEn')).toBe('English fallback');
    expect(instance.t('onlyEn')).toBe('English only');

    // non-Chinese locales fall back to en (never zh-CN)
    for (const lng of ['fr', 'ja-JP', 'de']) {
      void instance.changeLanguage(lng);
      expect(instance.t('zhAndEn'), `${lng} fallback`).toBe('English fallback');
      expect(instance.t('onlyEn'), `${lng} fallback`).toBe('English only');
    }
  });

  it('applies transitional fallback on live Console and Full Web i18n instances', async () => {
    const keyZhAndEn = '__i18n0_probe_zh_and_en__';
    const keyOnlyEn = '__i18n0_probe_only_en__';

    consoleI18n.addResource('en', 'translation', keyZhAndEn, 'Console EN');
    consoleI18n.addResource('zh-CN', 'translation', keyZhAndEn, 'Console 简中');
    consoleI18n.addResource('en', 'translation', keyOnlyEn, 'Console EN Only');

    fullWebI18n.addResource('en', 'translation', keyZhAndEn, 'FullWeb EN');
    fullWebI18n.addResource('zh-CN', 'translation', keyZhAndEn, 'FullWeb 简中');
    fullWebI18n.addResource('en', 'translation', keyOnlyEn, 'FullWeb EN Only');

    try {
      await consoleI18n.changeLanguage('zh-TW');
      expect(consoleI18n.t(keyZhAndEn)).toBe('Console 简中');
      expect(consoleI18n.t(keyOnlyEn)).toBe('Console EN Only');

      await consoleI18n.changeLanguage('ru');
      expect(consoleI18n.t(keyZhAndEn)).toBe('Console EN');
      expect(consoleI18n.t(keyOnlyEn)).toBe('Console EN Only');

      await consoleI18n.changeLanguage('fr');
      expect(consoleI18n.t(keyZhAndEn)).toBe('Console EN');

      setFullWebLanguage('zh-TW');
      expect(fullWebI18n.t(keyZhAndEn)).toBe('FullWeb 简中');
      expect(fullWebI18n.t(keyOnlyEn)).toBe('FullWeb EN Only');

      setFullWebLanguage('ru');
      expect(fullWebI18n.t(keyZhAndEn)).toBe('FullWeb EN');
      expect(fullWebI18n.t(keyOnlyEn)).toBe('FullWeb EN Only');

      setFullWebLanguage('fr');
      expect(fullWebI18n.t(keyZhAndEn)).toBe('FullWeb EN');
    } finally {
      for (const instance of [consoleI18n, fullWebI18n]) {
        for (const lng of ['en', 'zh-CN']) {
          const bundle = instance.getResourceBundle(lng, 'translation') as
            | Record<string, unknown>
            | undefined;
          if (bundle) {
            delete bundle[keyZhAndEn];
            delete bundle[keyOnlyEn];
          }
        }
      }
    }
  });
});

describe('I18N-0 / I18N-A1 inline 4-locale TypeScript dictionary guard', () => {
  it('forbids any inline 4-locale .ts dictionary modules outside i18next', () => {
    const offenders: string[] = [];

    for (const [globPath, source] of Object.entries(rawSources)) {
      const relative = globPath.startsWith('./')
        ? `i18n/${globPath.slice(2)}`
        : globPath.replace(/^\.\.\//, '');
      const detected = detectInlineFourLocaleDictionary(source);
      if (detected) {
        offenders.push(`${relative} (${detected})`);
      }
    }

    expect(Object.keys(rawSources).length).toBeGreaterThan(0);
    expect(offenders).toEqual([]);
  });
});

describe('I18N-A1 dual-entry coordinator and external resource injection', () => {
  afterEach(async () => {
    unregisterLocaleResources('ja-JP');
    await consoleI18n.changeLanguage('zh-CN');
    setFullWebLanguage('zh-CN');
  });

  it('injects an external locale bundle into Console, Full Web, Footer, and migrated wrappers with replace-not-merge semantics', () => {
    registerLocaleResources('ja-JP', {
      fullweb: { consoleTitle: 'CPAMP (JA)' },
      upgrade_wizard: { main: { flowLabel: 'アップグレード (JA)' } },
      configuration_workspace: { gateway: 'ゲートウェイ (JA)' },
      fresh_adopt: { copy: { title: '移行 (JA)' } },
      fresh_external: { blockerKeyRejectedTitle: 'キー拒否 (JA)' },
      fresh_key_workspace: { copyKey: 'キーをコピー (JA)' },
      app_footer_license: { trigger: 'ライセンス (JA)' },
      common: { save: '保存する (JA)' },
    });

    setCoordinatedLanguage('ja-JP');

    expect(consoleI18n.resolvedLanguage).toBe('ja-JP');
    expect(fullWebI18n.resolvedLanguage).toBe('ja-JP');
    expect(consoleI18n.t('common.save')).toBe('保存する (JA)');
    expect(fullWebText('consoleTitle')).toBe('CPAMP (JA)');
    expect(upgradeWizardText('flowLabel')).toBe('アップグレード (JA)');
    expect(configurationText('gateway')).toBe('ゲートウェイ (JA)');
    expect(adoptText('title')).toBe('移行 (JA)');
    expect(externalWorkspaceText('blockerKeyRejectedTitle')).toBe('キー拒否 (JA)');
    expect(keyWorkspaceText('copyKey')).toBe('キーをコピー (JA)');
    expect(appFooterLicenseText('trigger', undefined, 'ja-JP')).toBe('ライセンス (JA)');

    // Missing keys in an external non-Chinese locale fall back to en, never zh-CN.
    expect(upgradeWizardText('stepPreflight')).toBe(en.upgrade_wizard.main.stepPreflight);

    // Re-registering replaces rather than merges: removed keys fall back to en.
    registerLocaleResources('ja-JP', {
      fullweb: { consoleTitle: 'CPAMP v2 (JA)' },
      upgrade_wizard: { main: { stepPreflight: '事前チェック (JA)' } },
    });
    expect(fullWebText('consoleTitle')).toBe('CPAMP v2 (JA)');
    expect(upgradeWizardText('stepPreflight')).toBe('事前チェック (JA)');
    expect(upgradeWizardText('flowLabel')).toBe(en.upgrade_wizard.main.flowLabel);

    // A lazily registered i18next instance replays existing external bundles and coordinated language.
    const lazyInstance = createInstance();
    void lazyInstance.init({
      resources: { en: { translation: { fullweb: { consoleTitle: 'CPAMP' } } } },
      lng: 'en',
      fallbackLng: TRANSITIONAL_FALLBACK_LNG,
      initAsync: false,
      interpolation: { escapeValue: false },
    });
    const unregisterLazy = registerI18nInstance({ id: 'test-lazy', instance: lazyInstance });
    try {
      expect(lazyInstance.resolvedLanguage).toBe('ja-JP');
      expect(lazyInstance.t('fullweb.consoleTitle')).toBe('CPAMP v2 (JA)');
    } finally {
      unregisterLazy();
    }

    // Unregistering cleans all instances so keys revert to fallback.
    unregisterLocaleResources('ja-JP');
    expect(upgradeWizardText('stepPreflight', 'ja-JP')).toBe(
      en.upgrade_wizard.main.stepPreflight
    );
  });
});
