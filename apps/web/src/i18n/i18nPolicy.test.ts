import { createElement } from 'react';
import { act, create, type ReactTestRenderer } from 'react-test-renderer';
import { I18nextProvider, useTranslation } from 'react-i18next';
import { createInstance } from 'i18next';
import ts from 'typescript';
import { afterEach, describe, expect, it, vi } from 'vitest';
import en from './locales/en.json';
import zhCN from './locales/zh-CN.json';
import zhTW from './locales/zh-TW.json';
import ru from './locales/ru.json';
import frozenMessageContractV1 from './message-contract-v1.json';
import { TRANSITIONAL_FALLBACK_LNG } from './fallback';
import consoleI18n from './index';
import { fullWebI18n, fullWebText, setFullWebLanguage } from './fullweb';
import { languageFromTag } from './browserLanguage';
import {
  getExplicitCoordinatedLanguage,
  normalizeCoordinatedLanguage,
  registerI18nInstance,
  registerLocaleResources,
  setCoordinatedLanguage,
  unregisterLocaleResources,
} from './coordinator';
import { appFooterLicenseText, useAppFooterLicenseLanguage } from './appFooterLicense';
import { configurationText } from './configurationWorkspace';
import { adoptText } from './freshAdopt';
import { externalWorkspaceText } from './freshExternal';
import {
  formatKeyListFooterCount,
  formatKeyModelsPopoverTitle,
  formatKeyOtherModelsSummary,
  formatKeyPageSizeOption,
  formatKeyPaginationInfo,
  formatKeySortFieldCalls,
  formatKeyTableCount,
  formatKeyUsageColumnHeader,
  keyWorkspaceText,
} from './freshKeyWorkspace';
import {
  canonicalizeLocale,
  getPrimaryLanguageSubtag,
  resolveContentLanguage,
  resolveSafeIntlLocale,
} from './locale';
import {
  formatLocaleDate,
  formatLocaleDateTime,
  formatLocaleNumber,
  formatLocaleRelativeTime,
  formatLocaleTime,
} from './intlFormat';
import {
  MAX_VALIDATION_ERRORS,
  MESSAGE_CONTRACT_LIMITS,
  MESSAGE_CONTRACT_VERSION,
  RICH_MESSAGES_CONTRACT,
  buildMessageContractV1,
  extractEnglishPluralFamilies,
  flattenTranslationStrings,
  validateLanguagePackV1,
  validateRichMessageValue,
  validateTranslationsAgainstBaseline,
} from './messageContract';
import { upgradeWizardText } from './upgradeWizard';
import { useFullWebLanguage } from '@/fullweb/useFullWebLanguage';
import { isFreshLanguage } from '@/fullweb/freshLanguage';
import { formatUnixTimestamp } from '@/utils/format';
import { formatGenericQuotaMetricValue } from '@/utils/quota/genericQuota';
import { isSupportedLanguage } from '@/utils/language';
import { useLanguageStore } from '@/stores/useLanguageStore';
Reflect.set(globalThis, 'IS_REACT_ACT_ENVIRONMENT', true);

const PLURAL_SUFFIXES = ['_zero', '_one', '_two', '_few', '_many', '_other'] as const;

type LeafValue = string;

function flattenLeaves(
  source: Record<string, unknown>,
  prefix = '',
  out = new Map<string, LeafValue>()
): Map<string, LeafValue> {
  for (const [key, value] of Object.entries(source)) {
    const next = prefix ? `${prefix}.${key}` : key;
    if (typeof value === 'string') {
      out.set(next, value);
    } else if (value && typeof value === 'object' && !Array.isArray(value)) {
      flattenLeaves(value as Record<string, unknown>, next, out);
    } else {
      throw new Error(`Unexpected translation value at ${next}: ${Array.isArray(value) ? 'array' : typeof value}`);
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

function interpolationPlaceholders(message: string): { double: string[]; single: string[] } {
  const doubleVars = new Set<string>();
  for (const match of message.matchAll(/\{\{\s*([^{}]+?)\s*\}\}/g)) {
    const name = match[1].split(',')[0].trim();
    if (name) doubleVars.add(name);
  }
  const withoutDouble = message.replace(/\{\{[^{}]*?\}\}/g, '');
  const singleVars = new Set<string>();
  for (const match of withoutDouble.matchAll(/\{([A-Za-z_][A-Za-z0-9_]*)\}/g)) {
    singleVars.add(match[1]);
  }
  return {
    double: [...doubleVars].sort(),
    single: [...singleVars].sort(),
  };
}

function formatPlaceholders(vars: { double: string[]; single: string[] }): string {
  return `{{${vars.double.join(',')}}}|{${vars.single.join(',')}}`;
}

// All 15 legacy inline 4-locale dictionaries have been consolidated into JSON
// resources (I18N-A1). Only these 2 pre-existing intentionally blank keys are
// permitted to remain empty.
const INTENTIONALLY_EMPTY_KEYS: Record<string, readonly ('en' | 'zh-CN')[]> = {
  'upgrade_wizard.main.progressStageNote': ['zh-CN'],
  'upgrade_entry.next': ['en', 'zh-CN'],
};

function findMaintainedLocaleMismatches(
  enLeaves: Map<string, LeafValue>,
  zhCNLeaves: Map<string, LeafValue>
): string[] {
  const mismatches: string[] = [];
  const enSplit = splitPluralAndPlainKeys(enLeaves);
  const zhSplit = splitPluralAndPlainKeys(zhCNLeaves);

  for (const [key, enValue] of enLeaves.entries()) {
    const zhValue = zhCNLeaves.get(key);
    if (zhValue === undefined) continue;

    const enStr = enValue;
    const zhStr = zhValue;
    const allowedEmpty = INTENTIONALLY_EMPTY_KEYS[key] ?? [];
    if (
      (!enStr.trim() && !allowedEmpty.includes('en')) ||
      (!zhStr.trim() && !allowedEmpty.includes('zh-CN'))
    ) {
      mismatches.push(`${key}: empty string`);
    }
    const enVars = formatPlaceholders(interpolationPlaceholders(enStr));
    const zhVars = formatPlaceholders(interpolationPlaceholders(zhStr));
    if (enVars !== zhVars) {
      mismatches.push(`${key}: placeholders en=${enVars} zh-CN=${zhVars}`);
    }
  }

  // Compare plural family placeholder contracts across locale-specific suffixes
  // (e.g. en `_one` + `_other` against zh-CN `_other`).
  for (const [base, enSuffixes] of enSplit.pluralFamilies.entries()) {
    const zhSuffixes = zhSplit.pluralFamilies.get(base);
    if (!zhSuffixes) continue;
    const zhOther = zhCNLeaves.get(`${base}_other`);
    if (typeof zhOther !== 'string') {
      mismatches.push(`${base}_other: plural variant must be a string`);
      continue;
    }
    const zhVars = formatPlaceholders(interpolationPlaceholders(zhOther));
    for (const suffix of enSuffixes) {
      const enVariant = enLeaves.get(`${base}${suffix}`);
      if (typeof enVariant !== 'string') {
        mismatches.push(`${base}${suffix}: plural variant must be a string`);
        continue;
      }
      const enVars = formatPlaceholders(interpolationPlaceholders(enVariant));
      if (enVars !== zhVars) {
        mismatches.push(
          `${base}${suffix} vs ${base}_other: placeholders en=${enVars} zh-CN=${zhVars}`
        );
      }
    }
  }

  return mismatches;
}

const rawSources = import.meta.glob<string>(
  ['../**/*.ts', '../**/*.tsx', '!../**/*.test.ts', '!../**/*.test.tsx'],
  { query: '?raw', import: 'default', eager: true }
);

function unwrapExpression(node: ts.Expression): ts.Expression {
  let current = node;
  while (
    ts.isAsExpression(current) ||
    ts.isSatisfiesExpression(current) ||
    ts.isParenthesizedExpression(current)
  ) {
    current = current.expression;
  }
  return current;
}

const LOCALIZED_SCRIPT_RE = /[\u3400-\u9fff\u0400-\u04ff]/;

function evaluateStringExpression(node: ts.Expression): string | null {
  const inner = unwrapExpression(node);
  if (ts.isStringLiteral(inner) || ts.isNoSubstitutionTemplateLiteral(inner)) return inner.text;
  if (ts.isBinaryExpression(inner) && inner.operatorToken.kind === ts.SyntaxKind.PlusToken) {
    const left = evaluateStringExpression(inner.left);
    const right = evaluateStringExpression(inner.right);
    return left !== null && right !== null ? left + right : null;
  }
  return null;
}

function isStringExpression(node: ts.Expression): boolean {
  return evaluateStringExpression(node) !== null;
}

function propertyNameText(name: ts.PropertyName): string | null {
  if (ts.isIdentifier(name) || ts.isStringLiteral(name) || ts.isNumericLiteral(name)) {
    return name.text;
  }
  return null;
}

function isFlatStringDictionaryObject(obj: ts.ObjectLiteralExpression): boolean {
  let stringCount = 0;
  for (const prop of obj.properties) {
    if (ts.isSpreadAssignment(prop)) continue;
    if (!ts.isPropertyAssignment(prop)) return false;
    if (!isStringExpression(prop.initializer)) return false;
    stringCount += 1;
  }
  return stringCount > 0;
}

function isI18nextResourcesObject(obj: ts.ObjectLiteralExpression): boolean {
  return obj.properties.every((prop) => {
    if (!ts.isPropertyAssignment(prop)) return false;
    const inner = unwrapExpression(prop.initializer);
    if (!ts.isObjectLiteralExpression(inner)) return false;
    return inner.properties.some(
      (child) => ts.isPropertyAssignment(child) && propertyNameText(child.name) === 'translation'
    );
  });
}

function detectInlineFourLocaleDictionary(source: string, relativePath = ''): string | null {
  // Fast prefilter: every matched pattern requires either `zh-TW`, a `tw`
  // locale table binding, or localized CJK/Cyrillic text. Skipping files
  // without any of those avoids parsing large unrelated bundles while
  // preserving 100% AST recall.
  if (
    !source.includes('zh-TW') &&
    !/\btw\b/.test(source) &&
    !LOCALIZED_SCRIPT_RE.test(source)
  ) {
    return null;
  }
  const sf = ts.createSourceFile(
    relativePath || 'inline-check.ts',
    source,
    ts.ScriptTarget.Latest,
    true,
    relativePath.endsWith('.tsx') ? ts.ScriptKind.TSX : ts.ScriptKind.TS
  );

  // Separate top-level/module const tables: `const en = { ... }`, `zh`, `tw`, `ru`
  const separateLocaleTables = new Set<string>();
  let detected: string | null = null;

  const visit = (node: ts.Node) => {
    if (detected) return;

    if (
      ts.isVariableDeclaration(node) &&
      ts.isIdentifier(node.name) &&
      node.initializer &&
      ['en', 'zh', 'tw', 'ru'].includes(node.name.text)
    ) {
      const init = unwrapExpression(node.initializer);
      if (ts.isObjectLiteralExpression(init) && isFlatStringDictionaryObject(init)) {
        separateLocaleTables.add(node.name.text);
      }
    }

    if (ts.isObjectLiteralExpression(node)) {
      const propMap = new Map<string, ts.Expression>();
      let fourStringTupleProps = 0;

      for (const prop of node.properties) {
        if (!ts.isPropertyAssignment(prop)) continue;
        const name = propertyNameText(prop.name);
        if (name) propMap.set(name, prop.initializer);
        const value = unwrapExpression(prop.initializer);
        if (ts.isArrayLiteralExpression(value) && value.elements.length === 4) {
          const items = value.elements.map((el) => evaluateStringExpression(el));
          if (
            items.every((item): item is string => item !== null) &&
            items.slice(1).some((item) => LOCALIZED_SCRIPT_RE.test(item))
          ) {
            fourStringTupleProps += 1;
          }
        }
      }

      if (fourStringTupleProps > 0) {
        detected = '4-string tuple inline dictionary';
        return;
      }

      const hasAllFourLocaleKeys = ['en', 'zh-CN', 'zh-TW', 'ru'].every((loc) => propMap.has(loc));
      if (hasAllFourLocaleKeys && !isI18nextResourcesObject(node)) {
        // `utils/constants.ts` defines the single 4-entry language display-name table.
        const isLanguageLabelTable =
          relativePath === 'utils/constants.ts' &&
          propMap.size === 4 &&
          ['en', 'zh-CN', 'zh-TW', 'ru'].every((loc) => isStringExpression(propMap.get(loc)!));
        // Pure locale->i18n-key identifier lookup tables (e.g. `languageZhCN`) are not inline copy.
        const isLocaleKeyIdentifierMap =
          propMap.size === 4 &&
          ['en', 'zh-CN', 'zh-TW', 'ru'].every((loc) => {
            const val = evaluateStringExpression(propMap.get(loc)!);
            return val !== null && /^language[A-Z][A-Za-z0-9]*$/.test(val);
          });

        if (!isLanguageLabelTable && !isLocaleKeyIdentifierMap) {
          const allStrings = ['en', 'zh-CN', 'zh-TW', 'ru'].every((loc) =>
            isStringExpression(propMap.get(loc)!)
          );
          const allStringObjects = ['en', 'zh-CN', 'zh-TW', 'ru'].every((loc) => {
            const inner = unwrapExpression(propMap.get(loc)!);
            return ts.isObjectLiteralExpression(inner) && isFlatStringDictionaryObject(inner);
          });
          if (allStrings) {
            detected = '4-locale string-map inline dictionary';
            return;
          }
          if (allStringObjects) {
            detected = '4-locale nested inline dictionary';
            return;
          }
        }
      }
    }

    ts.forEachChild(node, visit);
  };

  visit(sf);

  if (!detected && ['en', 'zh', 'tw', 'ru'].every((name) => separateLocaleTables.has(name))) {
    detected = 'en/zh/tw/ru const inline tables';
  }
  return detected;
}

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

  it('keeps value shapes, non-empty strings, and {{double}}/{single} placeholder sets aligned between en and zh-CN (including plural families)', () => {
    expect(findMaintainedLocaleMismatches(enLeaves, zhCNLeaves)).toEqual([]);
  });

  it('rejects single-brace token drift and English plural-variant placeholder typos', () => {
    const badSingleEn = new Map<string, LeafValue>([['item.total', 'Total {count} items']]);
    const badSingleZh = new Map<string, LeafValue>([['item.total', '共 {wrong} 项']]);
    expect(findMaintainedLocaleMismatches(badSingleEn, badSingleZh)).toEqual([
      'item.total: placeholders en={{}}|{count} zh-CN={{}}|{wrong}',
    ]);

    const badPluralEn = new Map<string, LeafValue>([
      ['items.label_one', '{{typo}} item'],
      ['items.label_other', '{{count}} items'],
    ]);
    const badPluralZh = new Map<string, LeafValue>([['items.label_other', '{{count}} 项']]);
    expect(findMaintainedLocaleMismatches(badPluralEn, badPluralZh)).toEqual([
      'items.label_one vs items.label_other: placeholders en={{typo}}|{} zh-CN={{count}}|{}',
    ]);

    expect(() =>
      flattenLeaves({ items: { array_one: ['not', 'a', 'string'] } })
    ).toThrow('Unexpected translation value at items.array_one: array');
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

    expect(instance.t('allLocales')).toBe('繁體中文');
    expect(instance.t('zhAndEn')).toBe('简体中文兜底');
    expect(instance.t('onlyEn')).toBe('English only');

    void instance.changeLanguage('ru');
    expect(instance.t('allLocales')).toBe('Русский');
    expect(instance.t('zhAndEn')).toBe('English fallback');
    expect(instance.t('onlyEn')).toBe('English only');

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
      const detected = detectInlineFourLocaleDictionary(source, relative);
      if (detected) {
        offenders.push(`${relative} (${detected})`);
      }
    }

    expect(Object.keys(rawSources).length).toBeGreaterThan(0);
    expect(offenders).toEqual([]);
  });

  it('catches inferred 4-tuple and flat 4-locale literals while ignoring unrelated tuple types', () => {
    expect(
      detectInlineFourLocaleDictionary(
        `const dict = { ok: ['OK', '确定', '確定', 'ОК'] } as const;`
      )
    ).toBe('4-string tuple inline dictionary');

    expect(
      detectInlineFourLocaleDictionary(
        `const labels = { en: 'Save', 'zh-CN': '保存', 'zh-TW': '儲存', ru: 'Сохранить' };`
      )
    ).toBe('4-locale string-map inline dictionary');

    expect(
      detectInlineFourLocaleDictionary(
        `const asciiLabels = { en: 'Save', 'zh-CN': 'Save CN', 'zh-TW': 'Save TW', ru: 'Save RU' };`
      )
    ).toBe('4-locale string-map inline dictionary');

    expect(
      detectInlineFourLocaleDictionary(
        `const dict = { en: { a: 'A' }, 'zh-CN': { a: '甲' }, 'zh-TW': { a: '甲' }, ru: { a: 'А' } };`
      )
    ).toBe('4-locale nested inline dictionary');

    expect(
      detectInlineFourLocaleDictionary(
        `const en = { a: 'A' }; const zh = { a: '甲' }; const tw = { a: '甲' }; const ru = { a: 'А' };`
      )
    ).toBe('en/zh/tw/ru const inline tables');

    expect(
      detectInlineFourLocaleDictionary(
        `const en = { a: 'A' }, zh = { a: 'B' }, tw = { a: 'C' }, ru = { a: 'D' };`
      )
    ).toBe('en/zh/tw/ru const inline tables');

    expect(
      detectInlineFourLocaleDictionary(
        `export type Quad = readonly [string, string, string, string];`
      )
    ).toBeNull();

    // Include a prefilter-passing token (`zh-TW`) so this runtime tuple literal
    // actually enters the AST visitor and proves AST-level rejection.
    expect(
      detectInlineFourLocaleDictionary(
        `const localeHint = 'zh-TW'; const palette = { heatmap: ['#eff6ff', '#93c5fd', '#3b82f6', '#0f766e'], path: ['oauth', 'providers', 'aistudio', 'ws-auth'] };`
      )
    ).toBeNull();

    expect(
      detectInlineFourLocaleDictionary(
        `const resources = { en: { translation: en }, 'zh-CN': { translation: zh }, 'zh-TW': { translation: tw }, ru: { translation: ru } };`
      )
    ).toBeNull();
  });
});

describe('I18N-A1 dual-entry coordinator and external resource injection', () => {
  let root: { lang: string };
  let renderer: ReactTestRenderer | undefined;

  afterEach(async () => {
    if (renderer) {
      act(() => renderer?.unmount());
      renderer = undefined;
    }
    unregisterLocaleResources('ja-JP');
    unregisterLocaleResources('zh-HK');
    unregisterLocaleResources('ru');
    unregisterLocaleResources('ru-RU');
    unregisterLocaleResources('pt');
    unregisterLocaleResources('pt-BR');
    await consoleI18n.changeLanguage('zh-CN');
    setFullWebLanguage('zh-CN');
    vi.unstubAllGlobals();
  });

  it('injects, atomically replaces without torn observer states, and cleanly unregisters external bundles across mounted Console, Full Web, and Footer surfaces', () => {
    root = { lang: 'zh-CN' };
    vi.stubGlobal('document', { documentElement: root });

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
    expect(root.lang).toBe('ja-JP');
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

    // Mount live React consumers for Console, Full Web, and Footer.
    function ConsoleProbe() {
      const { t } = useTranslation();
      return createElement('span', { 'data-testid': 'console' }, t('common.save'));
    }
    function FullWebProbe() {
      useFullWebLanguage();
      return createElement('span', { 'data-testid': 'fullweb' }, upgradeWizardText('flowLabel'));
    }
    function FooterProbe() {
      const lang = useAppFooterLicenseLanguage();
      return createElement(
        'span',
        { 'data-testid': 'footer' },
        appFooterLicenseText('trigger', undefined, lang)
      );
    }

    act(() => {
      renderer = create(
        createElement(
          I18nextProvider,
          { i18n: consoleI18n },
          createElement(ConsoleProbe),
          createElement(FullWebProbe),
          createElement(FooterProbe)
        )
      );
    });

    const textOf = (id: string) =>
      String(renderer!.root.findByProps({ 'data-testid': id }).children.join(''));

    expect(textOf('console')).toBe('保存する (JA)');
    expect(textOf('fullweb')).toBe('アップグレード (JA)');
    expect(textOf('footer')).toBe('ライセンス (JA)');

    // Attach synchronous store observers across BOTH v1 -> v2 replacement AND
    // active-pack removal so no observer ever sees torn state or stale `<html lang>`.
    const replaceSnapshots: Array<{
      consoleSave: string;
      fullWebTitle: string;
      fullWebFlow: string;
      docLang: string;
    }> = [];
    const removeSnapshots: Array<{
      consoleLng: string | undefined;
      fullWebLng: string | undefined;
      consoleSave: string;
      fullWebFlow: string;
      docLang: string;
    }> = [];
    const onAdded = () => {
      replaceSnapshots.push({
        consoleSave: consoleI18n.t('common.save'),
        fullWebTitle: fullWebText('consoleTitle'),
        fullWebFlow: upgradeWizardText('flowLabel'),
        docLang: root.lang,
      });
    };
    const onRemoved = () => {
      removeSnapshots.push({
        consoleLng: consoleI18n.resolvedLanguage,
        fullWebLng: fullWebI18n.resolvedLanguage,
        consoleSave: consoleI18n.t('common.save'),
        fullWebFlow: upgradeWizardText('flowLabel'),
        docLang: root.lang,
      });
    };
    const langChangeSnapshots: Array<{
      consoleSave: string;
      fullWebFlow: string;
      docLang: string;
    }> = [];
    const onLanguageChanged = () => {
      langChangeSnapshots.push({
        consoleSave: consoleI18n.t('common.save'),
        fullWebFlow: upgradeWizardText('flowLabel'),
        docLang: root.lang,
      });
    };
    consoleI18n.store.on('added', onAdded);
    consoleI18n.store.on('removed', onRemoved);
    fullWebI18n.store.on('added', onAdded);
    fullWebI18n.store.on('removed', onRemoved);

    try {
      act(() => {
        registerLocaleResources('ja-JP', {
          common: { save: '保存 v2 (JA)' },
          fullweb: { consoleTitle: 'CPAMP v2 (JA)' },
          upgrade_wizard: { main: { stepPreflight: '事前チェック (JA)' } },
          app_footer_license: { trigger: 'ライセンス v2 (JA)' },
        });
      });

      expect(replaceSnapshots.length).toBeGreaterThan(0);
      expect(removeSnapshots).toEqual([]);
      for (const snap of replaceSnapshots) {
        expect(snap).toEqual({
          consoleSave: '保存 v2 (JA)',
          fullWebTitle: 'CPAMP v2 (JA)',
          fullWebFlow: en.upgrade_wizard.main.flowLabel,
          docLang: 'ja-JP',
        });
      }

      // Mounted surfaces immediately reflect v2 and replace-not-merge fallback without unrelated state changes.
      expect(textOf('console')).toBe('保存 v2 (JA)');
      expect(textOf('fullweb')).toBe(en.upgrade_wizard.main.flowLabel);
      expect(textOf('footer')).toBe('ライセンス v2 (JA)');

      // Unregistering an unregistered / built-in locale must be a no-op.
      unregisterLocaleResources('en');
      expect(consoleI18n.t('common.save', { lng: 'en' })).toBe(en.common.save);
      expect(fullWebText('consoleTitle')).toBe('CPAMP v2 (JA)');

      // Removing the active pack transitions lookups and `<html lang>` before any
      // `languageChanged` or `removed` observer fires, and settles both entries
      // before `removed` observers run.
      consoleI18n.on('languageChanged', onLanguageChanged);
      fullWebI18n.on('languageChanged', onLanguageChanged);
      act(() => {
        unregisterLocaleResources('ja-JP');
      });
    } finally {
      consoleI18n.off('languageChanged', onLanguageChanged);
      fullWebI18n.off('languageChanged', onLanguageChanged);
      consoleI18n.store.off('added', onAdded);
      consoleI18n.store.off('removed', onRemoved);
      fullWebI18n.store.off('added', onAdded);
      fullWebI18n.store.off('removed', onRemoved);
    }

    expect(langChangeSnapshots.length).toBeGreaterThan(0);
    for (const snap of langChangeSnapshots) {
      expect(snap).toEqual({
        consoleSave: en.common.save,
        fullWebFlow: en.upgrade_wizard.main.flowLabel,
        docLang: 'en',
      });
    }
    expect(removeSnapshots.length).toBeGreaterThan(0);
    for (const snap of removeSnapshots) {
      expect(snap).toEqual({
        consoleLng: 'en',
        fullWebLng: 'en',
        consoleSave: en.common.save,
        fullWebFlow: en.upgrade_wizard.main.flowLabel,
        docLang: 'en',
      });
    }
    expect(root.lang).toBe('en');
    expect(textOf('console')).toBe(en.common.save);
    expect(textOf('fullweb')).toBe(en.upgrade_wizard.main.flowLabel);
    expect(textOf('footer')).toBe(en.app_footer_license.trigger);
  });

  it('normalizes tags identically across selection and lookup, updates coverage-changing replacements, and restores bundled transitional catalogs on unregister', async () => {
    root = { lang: 'zz' };
    vi.stubGlobal('document', { documentElement: root });

    // Region aliases map identically on lookup overrides AND active selection.
    expect(upgradeWizardText('flowLabel', 'zh-HK')).toBe(upgradeWizardText('flowLabel', 'zh-TW'));
    expect(upgradeWizardText('flowLabel', 'zh-Hans')).toBe(upgradeWizardText('flowLabel', 'zh-CN'));

    setFullWebLanguage('zh-HK');
    expect(consoleI18n.resolvedLanguage).toBe('zh-TW');
    expect(fullWebI18n.resolvedLanguage).toBe('zh-TW');
    expect(root.lang).toBe('zh-TW');

    setCoordinatedLanguage('zh-Hans');
    expect(consoleI18n.resolvedLanguage).toBe('zh-CN');
    expect(fullWebI18n.resolvedLanguage).toBe('zh-CN');
    expect(root.lang).toBe('zh-CN');

    // Exact installed pack takes precedence over regional alias.
    registerLocaleResources('zh-HK', {
      fullweb: { consoleTitle: 'CPAMP (HK)' },
    });
    setFullWebLanguage('zh-HK');
    expect(fullWebText('consoleTitle')).toBe('CPAMP (HK)');
    expect(root.lang).toBe('zh-HK');

    // Partial Console-only pack produces identical `<html lang>` regardless of which entry initiates,
    // and a coverage-changing replacement adding Full Web keys updates mounted Full Web surfaces immediately.
    registerLocaleResources('ja-JP', {
      common: { save: 'コンソールのみ (JA)' },
    });
    setFullWebLanguage('ja-JP');
    expect(root.lang).toBe('ja-JP');
    expect(consoleI18n.t('common.save')).toBe('コンソールのみ (JA)');
    expect(upgradeWizardText('flowLabel')).toBe(en.upgrade_wizard.main.flowLabel);

    function CoverageProbe() {
      const lang = useFullWebLanguage();
      return createElement('span', { 'data-testid': 'cov' }, upgradeWizardText('flowLabel', lang));
    }
    act(() => {
      renderer = create(createElement(CoverageProbe));
    });
    expect(String(renderer!.root.findByProps({ 'data-testid': 'cov' }).children.join(''))).toBe(
      en.upgrade_wizard.main.flowLabel
    );
    act(() => {
      registerLocaleResources('ja-JP', {
        common: { save: 'コンソール + FW (JA)' },
        upgrade_wizard: { main: { flowLabel: 'カバレッジ追加 (JA)' } },
      });
    });
    expect(fullWebI18n.resolvedLanguage).toBe('ja-JP');
    expect(String(renderer!.root.findByProps({ 'data-testid': 'cov' }).children.join(''))).toBe(
      'カバレッジ追加 (JA)'
    );

    await consoleI18n.changeLanguage('en');
    expect(root.lang).toBe('en');

    await consoleI18n.changeLanguage('ja-JP');
    expect(root.lang).toBe('ja-JP');

    // Overlaying a bundled transitional catalog (`ru`) and unregistering restores the bundled catalog intact.
    const originalRuSave = consoleI18n.t('common.save', { lng: 'ru' });
    const originalRuFlow = upgradeWizardText('flowLabel', 'ru');
    registerLocaleResources('ru', {
      common: { save: 'Overlay RU' },
      upgrade_wizard: { main: { flowLabel: 'Overlay Flow RU' } },
    });
    setCoordinatedLanguage('ru');
    expect(consoleI18n.t('common.save')).toBe('Overlay RU');
    expect(upgradeWizardText('flowLabel')).toBe('Overlay Flow RU');
    unregisterLocaleResources('ru');
    expect(consoleI18n.t('common.save')).toBe(originalRuSave);
    expect(upgradeWizardText('flowLabel')).toBe(originalRuFlow);
    expect(root.lang).toBe('ru');
  });

  it('preserves an active minimal {} external pack across lazy Console + LegacyConsolePage/AppLifecycle mount', async () => {
    vi.resetModules();
    const isolatedRoot = {
      lang: 'zz',
      setAttribute: () => {},
      removeAttribute: () => {},
      classList: { add: () => {}, remove: () => {}, toggle: () => {} },
      style: {},
    };
    const stored = new Map<string, string>();
    vi.stubGlobal('document', {
      documentElement: isolatedRoot,
      addEventListener: () => {},
      removeEventListener: () => {},
    });
    vi.stubGlobal('window', {
      location: { href: 'http://localhost/' },
      addEventListener: () => {},
      removeEventListener: () => {},
      dispatchEvent: () => true,
      matchMedia: () => ({
        matches: false,
        addEventListener: () => {},
        removeEventListener: () => {},
      }),
    });
    vi.stubGlobal('navigator', {
      language: 'en-US',
      languages: ['en-US'],
      userAgent: 'Mozilla/5.0',
    });
    vi.stubGlobal('localStorage', {
      getItem: (key: string) => stored.get(key) ?? null,
      setItem: (key: string, value: string) => stored.set(key, value),
      removeItem: (key: string) => stored.delete(key),
      clear: () => stored.clear(),
    });

    try {
      // 1. Start in Full Web only, install and select a minimal `{}` external `ja-JP` pack.
      const freshCoord = await import('./coordinator');
      const freshFullWeb = await import('./fullweb');
      freshCoord.registerLocaleResources('ja-JP', {});
      freshFullWeb.setFullWebLanguage('ja-JP');
      expect(isolatedRoot.lang).toBe('ja-JP');
      expect(freshCoord.getExplicitCoordinatedLanguage()).toBe('ja-JP');

      // 2. Lazily load real Console i18n and mount real LegacyConsolePage,
      //    FullWebUpgradeHeader, FullWebLoginPage, and AppLifecycle.
      const freshConsole = (await import('./index')).default;
      const { MemoryRouter } = await import('react-router-dom');
      const { LegacyConsolePage } = await import('@/fullweb/LegacyConsolePage');
      const { FullWebLoginPage, FullWebUpgradeHeader } = await import('@/fullweb/FullWebLoginPage');
      const { AppLifecycle } = await import('@/app/AppLifecycle');
      const { upgradeWizardText: freshUpgradeText } = await import('./upgradeWizard');

      const noopAdapter = {
        address: 'http://localhost',
        error: '',
        restore: async () => {},
        authenticate: async () => false,
      };

      let lifecycleRenderer: ReactTestRenderer | undefined;
      act(() => {
        lifecycleRenderer = create(
          createElement(
            'div',
            null,
            createElement(
              MemoryRouter,
              null,
              createElement(LegacyConsolePage, {
                context: { basePath: '/console', apiBase: '/console/api/v2', revision: 1 },
                credential: '',
                client: {} as never,
                onUnauthorized: () => {},
              }),
              createElement(FullWebUpgradeHeader),
              createElement(AppLifecycle)
            ),
            createElement(FullWebLoginPage, { adapter: noopAdapter })
          )
        );
      });
      act(() => {
        lifecycleRenderer?.unmount();
      });

      // 3. Minimal `{}` pack stays selected (`<html lang="ja-JP">`) while text falls back to English.
      expect(freshCoord.getExplicitCoordinatedLanguage()).toBe('ja-JP');
      expect(freshConsole.language).toBe('ja-JP');
      expect(freshFullWeb.fullWebI18n.language).toBe('ja-JP');
      expect(isolatedRoot.lang).toBe('ja-JP');
      expect(freshConsole.t('common.save')).toBe(en.common.save);

      // 4. Full-Web-only partial pack also survives real LegacyConsolePage + FullWebLoginPage +
      //    FullWebUpgradeHeader mount without losing its Full Web translations or resetting `<html lang>`.
      freshCoord.registerLocaleResources('ja-JP', {
        fullweb: { consoleTitle: 'CPAMP 部分 (JA)' },
        upgrade_wizard: { main: { flowLabel: 'アップグレード部分 (JA)' } },
      });
      act(() => {
        lifecycleRenderer = create(
          createElement(
            'div',
            null,
            createElement(
              MemoryRouter,
              null,
              createElement(LegacyConsolePage, {
                context: { basePath: '/console', apiBase: '/console/api/v2', revision: 1 },
                credential: '',
                client: {} as never,
                onUnauthorized: () => {},
              }),
              createElement(FullWebUpgradeHeader)
            ),
            createElement(FullWebLoginPage, { adapter: noopAdapter })
          )
        );
      });
      act(() => {
        lifecycleRenderer?.unmount();
      });
      expect(freshCoord.getExplicitCoordinatedLanguage()).toBe('ja-JP');
      expect(isolatedRoot.lang).toBe('ja-JP');
      expect(freshFullWeb.fullWebText('consoleTitle')).toBe('CPAMP 部分 (JA)');
      expect(freshUpgradeText('flowLabel')).toBe('アップグレード部分 (JA)');
    } finally {
      vi.resetModules();
    }
  }, 30_000);

  it('keeps the mandated English fallback across lazy Console load after an active pack is removed in Full Web', async () => {
    vi.resetModules();
    const isolatedRoot = {
      lang: 'zz',
      setAttribute: () => {},
      removeAttribute: () => {},
      classList: { add: () => {}, remove: () => {}, toggle: () => {} },
      style: {},
    };
    // Seed saved Console preference (`cli-proxy-language` -> `ru`) distinct from browser (`zh-CN`).
    const stored = new Map<string, string>([['cli-proxy-language', 'ru']]);
    vi.stubGlobal('document', {
      documentElement: isolatedRoot,
      addEventListener: () => {},
      removeEventListener: () => {},
    });
    vi.stubGlobal('window', {
      location: { href: 'http://localhost/' },
      addEventListener: () => {},
      removeEventListener: () => {},
      dispatchEvent: () => true,
      matchMedia: () => ({
        matches: false,
        addEventListener: () => {},
        removeEventListener: () => {},
      }),
    });
    vi.stubGlobal('navigator', {
      language: 'zh-CN',
      languages: ['zh-CN'],
      userAgent: 'Mozilla/5.0',
    });
    vi.stubGlobal('localStorage', {
      getItem: (key: string) => stored.get(key) ?? null,
      setItem: (key: string, value: string) => stored.set(key, value),
      removeItem: (key: string) => stored.delete(key),
      clear: () => stored.clear(),
    });

    try {
      // 1. Start in Full Web only, activate external `ja-JP` pack, then remove it.
      const freshCoord = await import('./coordinator');
      const freshFullWeb = await import('./fullweb');
      freshCoord.registerLocaleResources('ja-JP', {
        fullweb: { consoleTitle: 'CPAMP (JA)' },
      });
      freshFullWeb.setFullWebLanguage('ja-JP');
      expect(isolatedRoot.lang).toBe('ja-JP');

      freshCoord.unregisterLocaleResources('ja-JP');
      expect(freshFullWeb.fullWebI18n.resolvedLanguage).toBe('en');
      expect(isolatedRoot.lang).toBe('en');

      // 2. Lazily load real Console i18n and mount real AppLifecycle; saved/browser `zh-CN` must NOT override `en`.
      const freshConsole = (await import('./index')).default;
      const { AppLifecycle } = await import('@/app/AppLifecycle');

      let lifecycleRenderer: ReactTestRenderer | undefined;
      act(() => {
        lifecycleRenderer = create(createElement(AppLifecycle));
      });
      act(() => {
        lifecycleRenderer?.unmount();
      });

      expect(freshConsole.resolvedLanguage).toBe('en');
      expect(freshFullWeb.fullWebI18n.resolvedLanguage).toBe('en');
      expect(isolatedRoot.lang).toBe('en');
    } finally {
      vi.resetModules();
    }
  }, 30_000);

  it('preserves a selected regional pack when its fallback parent pack is unregistered across mounted and lazy entries', () => {
    root = { lang: 'zz' };
    vi.stubGlobal('document', { documentElement: root });

    registerLocaleResources('pt', {
      fullweb: { consoleTitle: 'CPAMP (PT)' },
      upgrade_wizard: { main: { flowLabel: 'Atualização (PT)' } },
    });
    registerLocaleResources('pt-BR', {
      common: { save: 'Salvar (PT-BR)' },
    });

    setCoordinatedLanguage('pt-BR');
    expect(getExplicitCoordinatedLanguage()).toBe('pt-BR');
    expect(consoleI18n.language).toBe('pt-BR');
    expect(fullWebI18n.language).toBe('pt-BR');
    expect(consoleI18n.t('common.save')).toBe('Salvar (PT-BR)');
    // Exact locale -> `en` fallback (no implicit `pt-BR -> pt -> en` parent fallthrough).
    expect(fullWebText('consoleTitle')).toBe(en.fullweb.consoleTitle);
    expect(root.lang).toBe('pt-BR');

    // Removing fallback `pt` must NOT invalidate the still-installed `pt-BR` selection.
    unregisterLocaleResources('pt');
    expect(getExplicitCoordinatedLanguage()).toBe('pt-BR');
    expect(consoleI18n.language).toBe('pt-BR');
    expect(consoleI18n.resolvedLanguage).toBe('pt-BR');
    expect(fullWebI18n.language).toBe('pt-BR');
    expect(fullWebI18n.resolvedLanguage).toBe('en');
    expect(root.lang).toBe('pt-BR');
    expect(consoleI18n.t('common.save')).toBe('Salvar (PT-BR)');
    expect(fullWebText('consoleTitle')).toBe(en.fullweb.consoleTitle);

    // A lazily registered entry must still inherit `pt-BR`, not `en`.
    const lazyInstance = createInstance();
    void lazyInstance.init({
      resources: { en: { translation: { common: { save: 'Save' } } } },
      lng: 'en',
      fallbackLng: TRANSITIONAL_FALLBACK_LNG,
      initAsync: false,
      interpolation: { escapeValue: false },
    });
    const unregisterLazy = registerI18nInstance({ id: 'test-lazy-ptbr', instance: lazyInstance });
    try {
      expect(lazyInstance.language).toBe('pt-BR');
      expect(lazyInstance.resolvedLanguage).toBe('pt-BR');
      expect(lazyInstance.t('common.save')).toBe('Salvar (PT-BR)');
    } finally {
      unregisterLazy();
    }
  });

  it('keeps regional-alias active pack removal (zh-HK and ru-RU) consistent inside synchronous languageChanged and removed observers', () => {
    root = { lang: 'zz' };
    vi.stubGlobal('document', { documentElement: root });

    for (const locale of ['zh-HK', 'ru-RU'] as const) {
      registerLocaleResources(locale, {
        common: { save: `Save (${locale})` },
        upgrade_wizard: { main: { flowLabel: `Flow (${locale})` } },
      });
      setCoordinatedLanguage(locale);
      expect(root.lang).toBe(locale);

      const duringLanguageChanged: Array<{ flow: string; save: string; docLang: string }> = [];
      const duringRemoved: Array<{
        consoleLng: string | undefined;
        fullWebLng: string | undefined;
        flow: string;
        docLang: string;
      }> = [];

      const onLangChanged = () => {
        duringLanguageChanged.push({
          flow: upgradeWizardText('flowLabel'),
          save: consoleI18n.t('common.save'),
          docLang: root.lang,
        });
      };
      const onRemoved = () => {
        duringRemoved.push({
          consoleLng: consoleI18n.resolvedLanguage,
          fullWebLng: fullWebI18n.resolvedLanguage,
          flow: upgradeWizardText('flowLabel'),
          docLang: root.lang,
        });
      };

      consoleI18n.on('languageChanged', onLangChanged);
      fullWebI18n.on('languageChanged', onLangChanged);
      consoleI18n.store.on('removed', onRemoved);
      fullWebI18n.store.on('removed', onRemoved);
      try {
        unregisterLocaleResources(locale);
      } finally {
        consoleI18n.off('languageChanged', onLangChanged);
        fullWebI18n.off('languageChanged', onLangChanged);
        consoleI18n.store.off('removed', onRemoved);
        fullWebI18n.store.off('removed', onRemoved);
      }

      expect(duringLanguageChanged.length).toBeGreaterThan(0);
      for (const snap of duringLanguageChanged) {
        expect(snap, `${locale} languageChanged snapshot`).toEqual({
          flow: en.upgrade_wizard.main.flowLabel,
          save: en.common.save,
          docLang: 'en',
        });
      }
      expect(duringRemoved.length).toBeGreaterThan(0);
      for (const snap of duringRemoved) {
        expect(snap, `${locale} removed snapshot`).toEqual({
          consoleLng: 'en',
          fullWebLng: 'en',
          flow: en.upgrade_wizard.main.flowLabel,
          docLang: 'en',
        });
      }
    }
  });
});

function inspectTransUsages(source: string, relativePath: string): string[] {
  if (!source.includes('<Trans')) return [];
  const violations: string[] = [];
  const sf = ts.createSourceFile(
    relativePath,
    source,
    ts.ScriptTarget.Latest,
    true,
    relativePath.endsWith('.tsx') ? ts.ScriptKind.TSX : ts.ScriptKind.TS
  );

  const visit = (node: ts.Node) => {
    if (ts.isJsxOpeningElement(node) || ts.isJsxSelfClosingElement(node)) {
      const tag = node.tagName.getText(sf);
      if (tag === 'Trans') {
        let i18nKey: string | null = null;
        let componentsAttr: ts.JsxAttribute | undefined;

        for (const prop of node.attributes.properties) {
          if (!ts.isJsxAttribute(prop)) continue;
          const name = prop.name.getText(sf);
          if (name === 'i18nKey') {
            if (prop.initializer && ts.isStringLiteral(prop.initializer)) {
              i18nKey = prop.initializer.text;
            } else if (
              prop.initializer &&
              ts.isJsxExpression(prop.initializer) &&
              prop.initializer.expression
            ) {
              i18nKey = evaluateStringExpression(prop.initializer.expression);
            }
          } else if (name === 'components') {
            componentsAttr = prop;
          }
        }

        if (!i18nKey) {
          violations.push(`${relativePath}: <Trans> must specify a static literal i18nKey`);
        } else if (!(i18nKey in RICH_MESSAGES_CONTRACT)) {
          violations.push(
            `${relativePath}: <Trans i18nKey="${i18nKey}"> is not declared in RICH_MESSAGES_CONTRACT`
          );
        } else if (!componentsAttr?.initializer || !ts.isJsxExpression(componentsAttr.initializer)) {
          violations.push(
            `${relativePath}: <Trans i18nKey="${i18nKey}"> must pass components={getRichMessageComponents("${i18nKey}")}`
          );
        } else {
          const expr = componentsAttr.initializer.expression;
          if (!expr || !ts.isCallExpression(expr)) {
            violations.push(
              `${relativePath}: <Trans i18nKey="${i18nKey}"> must pass components={getRichMessageComponents("${i18nKey}")}`
            );
          } else {
            const callee = expr.expression.getText(sf);
            const arg = expr.arguments[0] ? evaluateStringExpression(expr.arguments[0]) : null;
            if (callee !== 'getRichMessageComponents' || arg !== i18nKey) {
              violations.push(
                `${relativePath}: <Trans i18nKey="${i18nKey}"> components call must be getRichMessageComponents("${i18nKey}")`
              );
            }
          }
        }
      }
    }
    ts.forEachChild(node, visit);
  };

  visit(sf);
  return violations;
}

describe('I18N-A2 Language Pack v1 contract & pure string leaves', () => {
  const bundledCatalogs: ReadonlyArray<readonly [string, Record<string, unknown>]> = [
    ['en', en as Record<string, unknown>],
    ['zh-CN', zhCN as Record<string, unknown>],
    ['zh-TW', zhTW as Record<string, unknown>],
    ['ru', ru as Record<string, unknown>],
  ];

  it('enforces pure string leaves, bounded depth/size, and zero dangerous prototype keys across all 4 JSON dictionaries', () => {
    for (const [locale, catalog] of bundledCatalogs) {
      const flattened = flattenTranslationStrings(catalog);
      expect(flattened.errors, `${locale} flatten errors`).toEqual([]);
      expect(flattened.maxDepth, `${locale} depth`).toBeLessThanOrEqual(
        MESSAGE_CONTRACT_LIMITS.maxDepth
      );
      expect(flattened.messages.size, `${locale} count`).toBeGreaterThan(0);
      expect(flattened.messages.size, `${locale} count`).toBeLessThanOrEqual(
        MESSAGE_CONTRACT_LIMITS.maxMessages
      );
    }
  });

  it('rejects array leaves, non-string leaves, depth overflow, and dangerous prototype keys', () => {
    const withArray = flattenTranslationStrings({ section: { items: ['a', 'b'] } });
    expect(withArray.errors).toEqual(['array-valued message is forbidden: section.items']);

    const withNonString = flattenTranslationStrings({ section: { count: 42, flag: true } });
    expect(withNonString.errors).toEqual([
      'Language Pack v1 allows only object/string values: section.count (number)',
      'Language Pack v1 allows only object/string values: section.flag (boolean)',
    ]);

    const withDangerous = flattenTranslationStrings(
      JSON.parse('{"__proto__":{"a":"1"},"prototype":{"b":"2"},"constructor":{"c":"3"}}')
    );
    expect(withDangerous.errors).toEqual([
      'dangerous key is forbidden: __proto__',
      'dangerous key is forbidden: prototype',
      'dangerous key is forbidden: constructor',
    ]);

    const tooDeep = flattenTranslationStrings(
      { a: { b: { c: { d: { e: { f: { g: { h: { i: 'deep' } } } } } } } } },
      { maxDepth: 8 }
    );
    expect(tooDeep.errors).toEqual(['translation depth exceeds 8: a.b.c.d.e.f.g.h']);

    // Literal dots in keys (and nested-vs-dotted path collisions) are forbidden.
    const withDotted = flattenTranslationStrings({
      oauth_model_alias: { delete_alias_confirm: '<script>x</script>' },
      'oauth_model_alias.delete_alias_confirm': 'safe <code>{{alias}}</code>',
    });
    expect(withDotted.errors).toContain(
      'dotted translation key is forbidden: oauth_model_alias.delete_alias_confirm'
    );
  });

  it('freezes MESSAGE_CONTRACT_VERSION = 1 and matches message-contract-v1.json against en.json', () => {
    expect(MESSAGE_CONTRACT_VERSION).toBe(1);
    const computed = buildMessageContractV1(en);
    expect(computed).toEqual(frozenMessageContractV1);

    const enFlat = flattenTranslationStrings(en).messages;
    for (const [locale, catalog] of bundledCatalogs) {
      const errors = validateTranslationsAgainstBaseline(locale, enFlat, catalog, computed);
      expect(errors, `${locale} against Message Contract v1`).toEqual([]);
    }
  });

  it('enforces the <Trans> whitelist across source files and rejects disallowed or malformed rich tags', () => {
    const sourceViolations: string[] = [];
    for (const [filePath, source] of Object.entries(rawSources)) {
      const relativePath = filePath.replace(/^\.\.\//, '');
      sourceViolations.push(...inspectTransUsages(source, relativePath));
    }
    expect(sourceViolations).toEqual([]);

    // Valid paired attribute-free <code> tag passes.
    expect(
      validateRichMessageValue(
        'oauth_model_alias.delete_alias_confirm',
        'Delete alias <code>{{alias}}</code>?',
        ['code']
      )
    ).toEqual([]);

    // Disallowed tags, attributes, self-closing, unbalanced, and unclosed tags fail.
    expect(
      validateRichMessageValue('k', 'Click <script>alert(1)</script>', ['code']).length
    ).toBeGreaterThan(0);
    expect(
      validateRichMessageValue('k', 'Click <a href="https://x">here</a>', ['code']).length
    ).toBeGreaterThan(0);
    expect(
      validateRichMessageValue('k', 'Alias <code class="x">{{alias}}</code>', ['code']).length
    ).toBeGreaterThan(0);
    expect(
      validateRichMessageValue('k', 'Alias <code onclick="alert(1)">{{alias}}</code>', ['code'])
        .length
    ).toBeGreaterThan(0);
    expect(validateRichMessageValue('k', 'Alias <code/>', ['code']).length).toBeGreaterThan(0);
    expect(
      validateRichMessageValue('k', 'Unclosed <code>{{alias}}', ['code']).length
    ).toBeGreaterThan(0);
    expect(
      validateRichMessageValue('k', 'Extra </code> tag', ['code']).length
    ).toBeGreaterThan(0);
    expect(validateRichMessageValue('k', 'Dangling <code', ['code']).length).toBeGreaterThan(0);
    expect(validateRichMessageValue('k', 'Numeric <0>{{alias}}</0>', ['code']).length).toBeGreaterThan(
      0
    );
    expect(validateRichMessageValue('k', 'Self closing <0/>', ['code']).length).toBeGreaterThan(0);
    expect(validateRichMessageValue('k', 'Unclosed <0', ['code']).length).toBeGreaterThan(0);
    // Plain numeric comparison text before an allowed <code> tag must not false-positive.
    expect(
      validateRichMessageValue('k', 'For values <2, use <code>{{alias}}</code>', ['code'])
    ).toEqual([]);
  });

  it('validates language-pack-v1 external packs and rejects malformed or unsafe payloads', () => {
    const enFlat = flattenTranslationStrings(en).messages;
    const contract = buildMessageContractV1(en);

    const validPack = {
      schemaVersion: 1,
      messageContractVersion: 1,
      locale: 'ja-JP',
      nativeName: '日本語',
      direction: 'ltr',
      translations: {
        common: { save: '保存' },
        oauth_model_alias: {
          delete_alias_confirm: 'エイリアス <code>{{alias}}</code> を削除しますか？',
        },
        fresh_key_workspace: {
          listFooterListed_other: '{{count}} 件を表示中',
        },
      },
    };
    expect(validateLanguagePackV1(validPack, enFlat, { contract })).toEqual([]);

    // Built-in overwrite rejected.
    expect(
      validateLanguagePackV1({ ...validPack, locale: 'en' }, enFlat, { contract })
    ).toContain('built-in locale "en" cannot be provided as an external pack');
    expect(
      validateLanguagePackV1({ ...validPack, locale: 'zh-CN' }, enFlat, { contract })
    ).toContain('built-in locale "zh-CN" cannot be provided as an external pack');

    // Non-canonical BCP-47 tag and underscore-separated invalid tag are both rejected.
    expect(
      validateLanguagePackV1({ ...validPack, locale: 'ja-jp' }, enFlat, { contract })
    ).toContain('locale must be canonical (ja-JP)');
    expect(
      validateLanguagePackV1({ ...validPack, locale: 'ja_jp' }, enFlat, { contract })
    ).toContain('invalid BCP-47 locale: ja_jp');

    // Partial Russian plural family rejected (missing _few/_many/_other).
    expect(
      validateLanguagePackV1(
        {
          ...validPack,
          locale: 'ru',
          nativeName: 'Русский',
          translations: {
            fresh_key_workspace: { listFooterListed_one: 'Показан {{count}} ключ' },
          },
        },
        enFlat,
        { contract }
      )
    ).toContain('plural family fresh_key_workspace.listFooterListed is partial for ru; missing _few');

    // Placeholder mismatch (both double and single braces) rejected.
    expect(
      validateLanguagePackV1(
        {
          ...validPack,
          translations: {
            oauth_model_alias: {
              delete_alias_confirm: 'エイリアス <code>{{wrong}}</code> を削除しますか？',
            },
          },
        },
        enFlat,
        { contract }
      ).some((e) => e.includes('interpolation mismatch'))
    ).toBe(true);

    // Byte size limit enforced.
    expect(
      validateLanguagePackV1(validPack, enFlat, {
        contract,
        rawByteLength: MESSAGE_CONTRACT_LIMITS.maxPackBytes + 1,
      })
    ).toContain(`language pack exceeds ${MESSAGE_CONTRACT_LIMITS.maxPackBytes} bytes`);

    // Oversized wrapped pack artifact is rejected even when rawByteLength is omitted.
    expect(
      validateLanguagePackV1(
        {
          ...validPack,
          translations: {
            common: { save: 'a'.repeat(MESSAGE_CONTRACT_LIMITS.maxPackBytes) },
          },
        },
        enFlat,
        { contract }
      )
    ).toContain(`language pack exceeds ${MESSAGE_CONTRACT_LIMITS.maxPackBytes} bytes`);

    // Exact maxPackBytes compact JSON artifact passes both with and without rawByteLength,
    // and maxPackBytes + 1 byte fails.
    const exactShell = {
      ...validPack,
      translations: { common: { save: '' } },
    };
    const shellBytes = new TextEncoder().encode(JSON.stringify(exactShell)).byteLength;
    const exactFitPack = {
      ...exactShell,
      translations: {
        common: { save: 'a'.repeat(MESSAGE_CONTRACT_LIMITS.maxPackBytes - shellBytes) },
      },
    };
    expect(new TextEncoder().encode(JSON.stringify(exactFitPack)).byteLength).toBe(
      MESSAGE_CONTRACT_LIMITS.maxPackBytes
    );
    expect(validateLanguagePackV1(exactFitPack, enFlat, { contract })).toEqual([]);
    expect(
      validateLanguagePackV1(exactFitPack, enFlat, {
        contract,
        rawByteLength: MESSAGE_CONTRACT_LIMITS.maxPackBytes,
      })
    ).toEqual([]);
    const oneByteOverPack = {
      ...exactShell,
      translations: {
        common: { save: 'a'.repeat(MESSAGE_CONTRACT_LIMITS.maxPackBytes - shellBytes + 1) },
      },
    };
    expect(validateLanguagePackV1(oneByteOverPack, enFlat, { contract })).toContain(
      `language pack exceeds ${MESSAGE_CONTRACT_LIMITS.maxPackBytes} bytes`
    );

    // Object node at a known English string path (including empty `{}`) and string at a
    // known English namespace object path are both rejected before registration.
    expect(
      validateLanguagePackV1(
        { ...validPack, translations: { common: { save: { label: '保存' } } } },
        enFlat,
        { contract }
      )
    ).toContain('object value is forbidden where English defines a string message: common.save');
    expect(
      validateLanguagePackV1(
        { ...validPack, translations: { common: { save: {} } } },
        enFlat,
        { contract }
      )
    ).toContain('object value is forbidden where English defines a string message: common.save');
    expect(
      validateLanguagePackV1({ ...validPack, translations: { common: 'not-an-object' } }, enFlat, {
        contract,
      })
    ).toContain('string value is forbidden where English defines a namespace object: common');

    // Validate -> register -> lookup regression: empty valid pack falls back cleanly to English string.
    const emptyValidPack = { ...validPack, translations: {} };
    expect(validateLanguagePackV1(emptyValidPack, enFlat, { contract })).toEqual([]);
    registerLocaleResources('ja-JP', emptyValidPack.translations);
    try {
      setCoordinatedLanguage('ja-JP');
      expect(consoleI18n.t('common.save')).toBe(en.common.save);
    } finally {
      unregisterLocaleResources('ja-JP');
    }


    // Object or non-plural string at a plural family base / variant path is rejected.
    expect(
      validateLanguagePackV1(
        { ...validPack, translations: { fresh_key_workspace: { tableCount: {} } } },
        enFlat,
        { contract }
      )
    ).toContain('object value is forbidden at plural message path: fresh_key_workspace.tableCount');
    expect(
      validateLanguagePackV1(
        { ...validPack, translations: { fresh_key_workspace: { tableCount_other: {} } } },
        enFlat,
        { contract }
      )
    ).toContain(
      'object value is forbidden where English defines a string message: fresh_key_workspace.tableCount_other'
    );
    expect(
      validateLanguagePackV1(
        { ...validPack, translations: { fresh_key_workspace: { tableCount_few: {} } } },
        enFlat,
        { contract }
      )
    ).toContain(
      'object value is forbidden at plural message path: fresh_key_workspace.tableCount_few'
    );
    expect(
      validateLanguagePackV1(
        { ...validPack, translations: { fresh_key_workspace: { tableCount: 'raw' } } },
        enFlat,
        { contract }
      )
    ).toContain(
      'non-plural string value is forbidden at plural family base: fresh_key_workspace.tableCount'
    );

    // Reserved Full Web module namespaces nested under `fullweb.*` are rejected by contract
    // validation and stripped defensively by Full Web bundle projection.
    expect(
      validateLanguagePackV1(
        {
          ...validPack,
          translations: {
            fullweb: {
              fresh_key_workspace: { pageSizeOption: { label: '件/ページ' } },
            },
          },
        },
        enFlat,
        { contract }
      )
    ).toContain(
      'reserved Full Web module namespace cannot be nested under fullweb: fullweb.fresh_key_workspace'
    );
    registerLocaleResources('ja-JP', {
      fullweb: {
        fresh_key_workspace: { pageSizeOption: { label: '件/ページ' } },
      },
    });
    try {
      setFullWebLanguage('ja-JP');
      expect(formatKeyPageSizeOption(20, 'ja-JP')).toBe('20 / page');
      expect(formatKeyTableCount(2, 'ja-JP')).toBe('2 items');
    } finally {
      unregisterLocaleResources('ja-JP');
    }

    // Structural closure: object nodes outside known English namespace paths (including
    // CLDR-suffixed variants of ordinary counted English strings) are rejected, and validated
    // partial packs preserve English fallback on counted lookups.
    expect(
      validateLanguagePackV1(
        {
          ...validPack,
          translations: {
            accounts: { selected_count_other: {} },
            monitoring: { page_size_option_other: {} },
          },
        },
        enFlat,
        { contract }
      )
    ).toEqual([
      'object value is forbidden outside known English namespace paths: accounts.selected_count_other',
      'object value is forbidden outside known English namespace paths: monitoring.page_size_option_other',
    ]);
    registerLocaleResources('ja-JP', { accounts: {}, monitoring: {} });
    try {
      setCoordinatedLanguage('ja-JP');
      expect(consoleI18n.t('accounts.selected_count', { count: 2 })).toBe('2 credentials selected');
      expect(consoleI18n.t('monitoring.page_size_option', { count: 20 })).toBe('20 / page');
    } finally {
      unregisterLocaleResources('ja-JP');
    }

    // String-valued CLDR plural/ordinal suffixes of ordinary counted English strings and
    // rich messages are also validated against their unsuffixed English baseline.
    const suffixedStringErrors = validateLanguagePackV1(
      {
        ...validPack,
        translations: {
          accounts: { selected_count_other: '{{wrong}} selected' },
          monitoring: { page_size_option_other: '{{wrong}} / page' },
          oauth_model_alias: {
            delete_alias_confirm_other: '<script>x</script><code>{{alias}}</code>',
          },
        },
      },
      enFlat,
      { contract }
    );
    expect(suffixedStringErrors).toContain(
      'interpolation mismatch at accounts.selected_count_other: source={{count}}|{} target={{wrong}}|{}'
    );
    expect(suffixedStringErrors).toContain(
      'interpolation mismatch at monitoring.page_size_option_other: source={{count}}|{} target={{wrong}}|{}'
    );
    expect(suffixedStringErrors).toContain(
      'rich component <script> is not allowed at oauth_model_alias.delete_alias_confirm_other'
    );
    expect(
      validateLanguagePackV1(
        {
          ...validPack,
          translations: {
            accounts: { selected_count_other: '{{count}} 件選択中' },
            monitoring: { page_size_option_other: '{{count}} / ページ' },
          },
        },
        enFlat,
        { contract }
      )
    ).toEqual([]);

    // Reserved i18next mode identifier `cimode` is rejected at both validation and registration.
    expect(
      validateLanguagePackV1({ ...validPack, locale: 'cimode', translations: {} }, enFlat, {
        contract,
      })
    ).toContain('reserved locale "cimode" cannot be used as an external pack');
    expect(() => registerLocaleResources('cimode', {})).toThrow();

    // Unsupported BCP-47 locale `qaa-ZZ` deterministically negotiates plural rules to English (`one`/`other`).
    expect(
      validateLanguagePackV1(
        {
          ...validPack,
          locale: 'qaa-ZZ',
          translations: { fresh_key_workspace: { tableCount_other: '{{count}} items' } },
        },
        enFlat,
        { contract }
      )
    ).toContain('plural family fresh_key_workspace.tableCount is partial for qaa-ZZ; missing _one');
    expect(
      validateLanguagePackV1(
        {
          ...validPack,
          locale: 'qaa-ZZ',
          translations: {
            fresh_key_workspace: {
              tableCount_one: '{{count}} item',
              tableCount_other: '{{count}} items',
            },
          },
        },
        enFlat,
        { contract }
      )
    ).toEqual([]);
    // Large invalid payload with >130,000 dotted keys returns bounded errors without stack overflow.
    const manyDotted: Record<string, string> = {};
    for (let i = 0; i < 130_000; i += 1) {
      manyDotted[`a.${i}`] = 'x';
    }
    const boundedErrors = validateLanguagePackV1(
      { ...validPack, translations: manyDotted },
      enFlat,
      { contract, rawByteLength: 1024 }
    );
    expect(boundedErrors.length).toBeGreaterThan(0);
    expect(boundedErrors.length).toBeLessThanOrEqual(MAX_VALIDATION_ERRORS);

    // Plain labels ending in `_one` without sibling `_other` are not treated as plural families.
    const syntheticSource = new Map<string, string>([
      ['action.execute_one', 'Run step one'],
      ['items.count_one', '{{count}} item'],
      ['items.count_other', '{{count}} items'],
    ]);
    expect(extractEnglishPluralFamilies(syntheticSource)).toEqual(['items.count']);
  });
});

describe('I18N-A2 open LocaleId, Intl.* helpers, resolveContentLanguage, and key workspace i18n', () => {
  afterEach(async () => {
    unregisterLocaleResources('ja-JP');
    await consoleI18n.changeLanguage('zh-CN');
    setFullWebLanguage('zh-CN');
    useLanguageStore.setState({ language: 'zh-CN' });
  });

  it('canonicalizes BCP-47 tags, safely falls back invalid locales to en, and resolves bilingual content language', () => {
    expect(canonicalizeLocale('zh-hant-tw')).toBe('zh-Hant-TW');
    expect(canonicalizeLocale('JA-jp')).toBe('ja-JP');
    expect(canonicalizeLocale('zh_hant_tw')).toBeNull();
    expect(canonicalizeLocale('not_a_valid_locale!!!')).toBeNull();
    expect(canonicalizeLocale('')).toBeNull();

    expect(resolveSafeIntlLocale('ja-JP')).toBe('ja-JP');
    expect(resolveSafeIntlLocale('invalid_locale!!!')).toBe('en');
    expect(resolveSafeIntlLocale(undefined)).toBe('en');
    expect(resolveSafeIntlLocale('', 'zh-CN')).toBe('zh-CN');

    expect(resolveContentLanguage('zh-CN')).toBe('zh');
    expect(resolveContentLanguage('zh-TW')).toBe('zh');
    expect(resolveContentLanguage('zh-HK')).toBe('zh');
    expect(resolveContentLanguage('zh-Hant-TW')).toBe('zh');
    expect(resolveContentLanguage('en')).toBe('en');
    expect(resolveContentLanguage('en-US')).toBe('en');
    expect(resolveContentLanguage('ru')).toBe('en');
    expect(resolveContentLanguage('ja-JP')).toBe('en');
    expect(resolveContentLanguage('')).toBe('en');
    expect(resolveContentLanguage(undefined)).toBe('en');
    expect(getPrimaryLanguageSubtag('en-GB')).toBe('en');
    expect(getPrimaryLanguageSubtag('zh-Hant-TW')).toBe('zh');

    // BCP-47 extension subtags resolve identically across browserLanguage and coordinator.
    expect(languageFromTag('zh-HK-u-nu-hanidec')).toBe('zh-TW');
    expect(normalizeCoordinatedLanguage('zh-HK-u-nu-hanidec')).toBe('zh-TW');
    // Explicit BCP-47 script subtag takes precedence over region subtag.
    expect(languageFromTag('zh-Hans-HK')).toBe('zh-CN');
    expect(normalizeCoordinatedLanguage('zh-Hans-HK')).toBe('zh-CN');
    expect(languageFromTag('zh-Hant-CN')).toBe('zh-TW');
    expect(normalizeCoordinatedLanguage('zh-Hant-CN')).toBe('zh-TW');
  });

  it('formats numbers, dates, times, and relative durations safely for arbitrary and invalid locales', () => {
    const sampleDate = new Date('2026-06-15T10:30:45Z');
    expect(formatLocaleNumber(12345.6, 'en-US')).toBe('12,345.6');
    expect(formatLocaleNumber(12345.6, 'invalid_locale!!!')).toBe('12,345.6');
    expect(formatLocaleDateTime(sampleDate, 'invalid_locale!!!', { timeZone: 'UTC' })).toBe(
      formatLocaleDateTime(sampleDate, 'en', { timeZone: 'UTC' })
    );
    expect(formatLocaleDate(sampleDate, 'ja-JP', { timeZone: 'UTC' })).toBeTruthy();
    expect(formatLocaleTime(sampleDate, 'ja-JP', { timeZone: 'UTC' })).toBeTruthy();
    expect(formatLocaleRelativeTime(2, 'hour', 'en')).toBe('in 2 hours');
    expect(formatLocaleRelativeTime(2, 'hour', 'invalid_locale!!!')).toBe('in 2 hours');
    expect(formatLocaleRelativeTime(5, 'day', 'ja-JP')).toBe(
      new Intl.RelativeTimeFormat('ja-JP', { numeric: 'always', style: 'long' }).format(5, 'day')
    );

    // Well-formed but unsupported BCP-47 locales negotiate to 'en', never host default.
    expect(formatLocaleNumber(12345.6, 'xx-YY')).toBe('12,345.6');
    expect(formatLocaleRelativeTime(5, 'day', 'qaa')).toBe('in 5 days');
    // Default formatLocaleDateTime (omitted options) and formatUnixTimestamp include time-of-day.
    expect(formatLocaleDateTime(sampleDate, 'en')).toMatch(/\d{1,2}:\d{2}:\d{2}/);
    expect(formatUnixTimestamp(Math.floor(sampleDate.getTime() / 1000), 'en')).toMatch(
      /\d{1,2}:\d{2}:\d{2}/
    );
    // Generic quota currency formatting negotiates unsupported BCP-47 tags to 'en'.
    expect(
      formatGenericQuotaMetricValue({ value: 1234.56, currency: 'USD', format: 'currency' }, 'qaa-ZZ')
    ).toBe('$1,234.56');
  });

  it('accepts registered external LocaleId in language store, Fresh language guard, and freshKeyWorkspace formatters', () => {
    expect(isSupportedLanguage('ja-JP')).toBe(false);
    expect(isFreshLanguage('ja-JP')).toBe(false);

    registerLocaleResources('ja-JP', {
      fresh_key_workspace: {
        listFooterListed_other: '{{count}} 件を表示中',
        tableCount_other: '合計 {{count}} 件',
        paginationInfo: 'ページ {{page}}/{{totalPages}} · {{startItem}}-{{endItem}}/{{total}}',
        usageWindowShort7d: '7日',
        usageColumnHeader: '使用量 ({{window}})',
        modelsPopoverTitle: 'モデル内訳 ({{window}})',
        sortFieldCalls7d: '呼び出し (7日)',
        cardOtherModelsCalls_other: 'その他 {{count}} モデル · {{callsText}}',
      },
    });

    expect(isSupportedLanguage('ja-JP')).toBe(true);
    expect(isFreshLanguage('ja-JP')).toBe(true);

    useLanguageStore.getState().setLanguage('ja-JP');
    expect(useLanguageStore.getState().language).toBe('ja-JP');
    expect(consoleI18n.resolvedLanguage).toBe('ja-JP');

    expect(formatKeyListFooterCount('listed', 3, 'ja-JP')).toBe('3 件を表示中');
    expect(formatKeyTableCount(12, 'ja-JP')).toBe('合計 12 件');
    expect(formatKeyPaginationInfo(1, 2, 1, 10, 12, 'ja-JP')).toBe('ページ 1/2 · 1-10/12');
    expect(formatKeyUsageColumnHeader('7d', 'ja-JP')).toBe('使用量 (7日)');
    expect(formatKeyModelsPopoverTitle('7d', 'ja-JP')).toBe('モデル内訳 (7日)');
    expect(formatKeySortFieldCalls('7d', 'ja-JP')).toBe('呼び出し (7日)');
    expect(formatKeyOtherModelsSummary({ count: 2, callsText: '10 calls' }, 'ja-JP')).toBe(
      'その他 2 モデル · 10 calls'
    );

    // Bundled locales preserve exact historical phrasing across plural forms.
    expect(formatKeyListFooterCount('listed', 1, 'ru')).toBe('Показан 1 ключ');
    expect(formatKeyListFooterCount('listed', 2, 'ru')).toBe('Показано 2 ключа');
    expect(formatKeyListFooterCount('listed', 5, 'ru')).toBe('Показано 5 ключей');
    expect(formatKeyListFooterCount('total', 1, 'en')).toBe('Total 1 key');
    expect(formatKeyListFooterCount('total', 2, 'en')).toBe('Total 2 keys');
    expect(formatKeyOtherModelsSummary({ count: 1, amount: '$1.00', pct: 10 }, 'en')).toBe(
      '1 other model · $1.00 (10%)'
    );
    expect(formatKeyOtherModelsSummary({ count: 2, amount: '$1.00', pct: 10 }, 'en')).toBe(
      '2 other models · $1.00 (10%)'
    );

    // Reject dangerous and non-canonical locale ids in coordinator registration.
    expect(() => registerLocaleResources('__proto__', {})).toThrow();
    expect(() => registerLocaleResources('constructor', {})).toThrow();
    expect(() => registerLocaleResources('toString', {})).toThrow();
    expect(() => registerLocaleResources('ja-jp', {})).toThrow();

    // Unregistering the active external pack reconciles useLanguageStore back to 'en'.
    unregisterLocaleResources('ja-JP');
    expect(useLanguageStore.getState().language).toBe('en');
    expect(consoleI18n.resolvedLanguage).toBe('en');
  });

  it('keeps Upgrade selector bound to an active empty external pack and survives storage QuotaExceededError on removal', async () => {
    vi.resetModules();
    const stored = new Map<string, string>();
    let throwQuota = false;
    const root = {
      lang: 'zh-CN',
      setAttribute: () => {},
      removeAttribute: () => {},
      classList: { add: () => {}, remove: () => {}, toggle: () => {} },
      style: {},
    };
    vi.stubGlobal('document', {
      documentElement: root,
      addEventListener: () => {},
      removeEventListener: () => {},
    });
    vi.stubGlobal('window', {
      location: { href: 'http://localhost/' },
      addEventListener: () => {},
      removeEventListener: () => {},
      dispatchEvent: () => true,
      matchMedia: () => ({
        matches: false,
        addEventListener: () => {},
        removeEventListener: () => {},
      }),
    });
    vi.stubGlobal('localStorage', {
      getItem: (key: string) => stored.get(key) ?? null,
      setItem: (key: string, value: string) => {
        if (throwQuota) {
          throw new DOMException('QuotaExceededError', 'QuotaExceededError');
        }
        stored.set(key, value);
      },
      removeItem: (key: string) => stored.delete(key),
      clear: () => stored.clear(),
    });

    let unsubscribe = () => {};
    let renderer: ReactTestRenderer | undefined;
    try {
      // Dynamic imports isolate this test's module graph after earlier vi.resetModules() cases.
      const freshCoord = await import('./coordinator');
      const freshConsole = (await import('./index')).default;
      const { useLanguageStore: freshLanguageStore } = await import('@/stores/useLanguageStore');
      const { FullWebUpgradeHeader } = await import('@/fullweb/FullWebLoginPage');

      const downstreamListener = vi.fn();
      unsubscribe = freshCoord.subscribeCoordinatedLanguage(downstreamListener);

      freshCoord.registerLocaleResources('ja-JP', {});
      freshLanguageStore.getState().setLanguage('ja-JP');

      await act(async () => {
        renderer = create(
          createElement(I18nextProvider, { i18n: freshConsole }, createElement(FullWebUpgradeHeader))
        );
      });

      const trigger = renderer!.root.findByProps({ 'data-testid': 'upgrade-language' });
      expect(trigger.props['data-active-locale']).toBe('ja-JP');
      await act(async () => {
        trigger.props.onClick();
      });
      const optionValues = renderer!.root
        .findAll((node) => node.type === 'button' && node.props.role === 'menuitemradio')
        .map((opt) => opt.props['data-locale']);
      expect(optionValues).toContain('ja-JP');
      expect(optionValues).toContain('en');
      await act(async () => {
        renderer?.unmount();
      });

      downstreamListener.mockClear();
      throwQuota = true;
      expect(() => freshCoord.unregisterLocaleResources('ja-JP')).not.toThrow();
      expect(downstreamListener).toHaveBeenCalledTimes(1);
      expect(freshLanguageStore.getState().language).toBe('en');
      expect(freshConsole.resolvedLanguage).toBe('en');

      // Blocked localStorage getter (SecurityError) must not throw during setLanguage.
      Object.defineProperty(globalThis, 'localStorage', {
        configurable: true,
        get() {
          throw new DOMException('Blocked storage', 'SecurityError');
        },
      });
      expect(() => freshLanguageStore.getState().setLanguage('ru')).not.toThrow();
      expect(freshLanguageStore.getState().language).toBe('ru');
    } finally {
      throwQuota = false;
      unsubscribe();
      vi.unstubAllGlobals();
      vi.resetModules();
    }
  });
});
