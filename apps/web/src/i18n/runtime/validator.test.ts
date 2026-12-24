import { createInstance } from 'i18next';
import { afterEach, describe, expect, it, vi } from 'vitest';
import en from '../locales/en.json';
import { flattenTranslationStrings, MESSAGE_CONTRACT_LIMITS } from '../messageContract';
import { installDeterministicPluralRules } from './pluralRules';
import {
  parseAndValidateLanguagePackJson,
  validateLanguagePackArtifact,
  validateRegistryCatalogV1,
} from './validator';

const ENGLISH_MESSAGES = flattenTranslationStrings(en).messages;
const SAMPLE_SHA = 'a'.repeat(64);
const SAMPLE_REVISION = `sha256:${'b'.repeat(64)}`;

function makeValidPack(overrides: Record<string, unknown> = {}) {
  return {
    schemaVersion: 1,
    messageContractVersion: 1,
    locale: 'ja-JP',
    nativeName: '日本語',
    direction: 'ltr',
    translations: {
      common: {
        save: '保存',
        cancel: 'キャンセル',
      },
      fresh_key_workspace: {
        listFooterListed_other: '{{count}} 件を表示',
      },
      oauth_model_alias: {
        delete_alias_confirm: '<code>{{alias}}</code> を削除しますか？',
      },
    },
    ...overrides,
  };
}

function makeValidCatalog(overrides: Record<string, unknown> = {}) {
  return {
    schemaVersion: 1,
    messageContractVersion: 1,
    sourceRevision: SAMPLE_REVISION,
    languages: [
      {
        locale: 'ja-JP',
        nativeName: '日本語',
        direction: 'ltr',
        coverage: 0.75,
        messageContractVersion: 1,
        sourceRevision: SAMPLE_REVISION,
        artifact: `packs/ja-JP/${SAMPLE_SHA}.json`,
        sha256: SAMPLE_SHA,
        size: 1024,
      },
    ],
    ...overrides,
  };
}

describe('Language Pack v1 validator', () => {
  afterEach(() => {
    vi.restoreAllMocks();
  });

  it('accepts a valid external pack, computes coverage, and returns an isolated sanitized clone', () => {
    const input = makeValidPack();
    const result = validateLanguagePackArtifact(input, ENGLISH_MESSAGES);
    expect(result.ok).toBe(true);
    if (!result.ok) return;

    expect(result.pack.locale).toBe('ja-JP');
    expect(result.pack.nativeName).toBe('日本語');
    expect(result.pack.direction).toBe('ltr');
    expect(result.messageCount).toBe(4);
    expect(result.coverage).toBe(Number((4 / ENGLISH_MESSAGES.size).toFixed(6)));
    expect(result.byteLength).toBeGreaterThan(0);

    // Mutating caller input must not mutate the validated clone.
    (input.translations.common as Record<string, string>).save = 'MUTATED';
    expect((result.pack.translations.common as Record<string, string>).save).toBe('保存');
  });

  it('accepts rtl direction and complete multi-category plural families', () => {
    const input = makeValidPack({
      locale: 'ar-EG',
      nativeName: 'العربية',
      direction: 'rtl',
      translations: {
        common: { save: 'حفظ' },
        fresh_key_workspace: {
          listFooterListed_zero: '{{count}} صفر',
          listFooterListed_one: '{{count}} واحد',
          listFooterListed_two: '{{count}} اثنان',
          listFooterListed_few: '{{count}} قليل',
          listFooterListed_many: '{{count}} كثير',
          listFooterListed_other: '{{count}} أخرى',
        },
      },
    });
    const result = validateLanguagePackArtifact(input, ENGLISH_MESSAGES);
    expect(result.ok).toBe(true);
  });

  it('rejects built-in locales, reserved cimode, non-canonical tags, and invalid metadata', () => {
    for (const locale of ['zh-CN', 'en', 'cimode', 'ja-jp', 'not_a_locale', 'a']) {
      const result = validateLanguagePackArtifact(makeValidPack({ locale }), ENGLISH_MESSAGES);
      expect(result.ok, `locale ${locale}`).toBe(false);
    }

    expect(
      validateLanguagePackArtifact(makeValidPack({ schemaVersion: 2 }), ENGLISH_MESSAGES).ok
    ).toBe(false);
    expect(
      validateLanguagePackArtifact(makeValidPack({ messageContractVersion: 2 }), ENGLISH_MESSAGES)
        .ok
    ).toBe(false);
    expect(
      validateLanguagePackArtifact(makeValidPack({ nativeName: '   ' }), ENGLISH_MESSAGES).ok
    ).toBe(false);
    expect(
      validateLanguagePackArtifact(makeValidPack({ direction: 'ttb' }), ENGLISH_MESSAGES).ok
    ).toBe(false);
    expect(
      validateLanguagePackArtifact(makeValidPack({ extraField: true }), ENGLISH_MESSAGES).ok
    ).toBe(false);
  });

  it('rejects dangerous prototype keys via raw JSON parsing at both top level and nested translations', () => {
    const topLevelProto =
      '{"schemaVersion":1,"messageContractVersion":1,"locale":"ja-JP","nativeName":"日本語","direction":"ltr","__proto__":{"polluted":"x"},"translations":{"common":{"save":"保存"}}}';
    const topRes = parseAndValidateLanguagePackJson(topLevelProto, ENGLISH_MESSAGES);
    expect(topRes.ok).toBe(false);
    if (!topRes.ok) {
      expect(topRes.errors.some((err) => err.includes('__proto__'))).toBe(true);
    }

    for (const badKey of ['__proto__', 'prototype', 'constructor']) {
      const nestedJson = `{"schemaVersion":1,"messageContractVersion":1,"locale":"ja-JP","nativeName":"日本語","direction":"ltr","translations":{"common":{"${badKey}":"bad"}}}`;
      const res = parseAndValidateLanguagePackJson(nestedJson, ENGLISH_MESSAGES);
      expect(res.ok, `nested ${badKey}`).toBe(false);
      if (!res.ok) {
        expect(res.errors.some((err) => err.includes(badKey))).toBe(true);
      }
    }
  });

  it('rejects non-string leaves, placeholder drift, invalid <Trans> tags, and partial plural families', () => {
    // Array leaf
    expect(
      validateLanguagePackArtifact(
        makeValidPack({ translations: { common: { save: ['a', 'b'] } } }),
        ENGLISH_MESSAGES
      ).ok
    ).toBe(false);

    // Placeholder mismatch
    expect(
      validateLanguagePackArtifact(
        makeValidPack({
          translations: {
            oauth_model_alias: {
              delete_alias_confirm: '<code>{{wrongVar}}</code> を削除しますか？',
            },
          },
        }),
        ENGLISH_MESSAGES
      ).ok
    ).toBe(false);

    // Disallowed <Trans> tag / attributes / numeric tag
    for (const badRich of [
      '<script>{{alias}}</script>',
      '<code className="x">{{alias}}</code>',
      '<0>{{alias}}</0>',
      '<code>{{alias}}',
    ]) {
      const res = validateLanguagePackArtifact(
        makeValidPack({
          translations: {
            oauth_model_alias: { delete_alias_confirm: badRich },
          },
        }),
        ENGLISH_MESSAGES
      );
      expect(res.ok, `rich ${badRich}`).toBe(false);
    }

    // Partial plural family for Russian (missing _few / _many)
    const partialRu = validateLanguagePackArtifact(
      makeValidPack({
        locale: 'ru',
        nativeName: 'Русский',
        translations: {
          fresh_key_workspace: {
            listFooterListed_one: '{{count}}',
            listFooterListed_other: '{{count}}',
          },
        },
      }),
      ENGLISH_MESSAGES
    );
    expect(partialRu.ok).toBe(false);
  });

  it('enforces maxPackBytes, maxDepth, and maxMessages limits', () => {
    // Pre-parse raw JSON size limit
    const oversizedJson = JSON.stringify(
      makeValidPack({
        translations: {
          common: { save: 'x'.repeat(MESSAGE_CONTRACT_LIMITS.maxPackBytes + 64) },
        },
      })
    );
    const oversized = parseAndValidateLanguagePackJson(oversizedJson, ENGLISH_MESSAGES);
    expect(oversized.ok).toBe(false);
    if (!oversized.ok) {
      expect(oversized.errors[0]).toContain(`${MESSAGE_CONTRACT_LIMITS.maxPackBytes}`);
    }

    // Depth limit (> 8)
    let deep: Record<string, unknown> = { leaf: 'x' };
    for (let i = 0; i < MESSAGE_CONTRACT_LIMITS.maxDepth + 1; i += 1) {
      deep = { [`d${i}`]: deep };
    }
    const tooDeep = validateLanguagePackArtifact(
      makeValidPack({ translations: deep }),
      ENGLISH_MESSAGES
    );
    expect(tooDeep.ok).toBe(false);

    // Message count limit (custom small limit)
    const many: Record<string, string> = {};
    for (let i = 0; i < 6; i += 1) {
      many[`k${i}`] = 'v';
    }
    const tooMany = validateLanguagePackArtifact(
      makeValidPack({ translations: { common: many } }),
      ENGLISH_MESSAGES,
      {
        contract: {
          schemaVersion: 1,
          messageContractVersion: 1,
          limits: {
            maxPackBytes: MESSAGE_CONTRACT_LIMITS.maxPackBytes,
            maxPackBytesScope: 'artifact',
            maxDepth: MESSAGE_CONTRACT_LIMITS.maxDepth,
            maxMessages: 3,
          },
          forbiddenKeys: ['__proto__', 'prototype', 'constructor'],
          keyRules: { forbidDottedKeys: true },
          placeholderRules: {
            doubleBrace: true,
            singleBrace: true,
            validatePluralVariantPlaceholders: true,
          },
          allowedRichTags: ['code'],
          richTagRules: {
            pairedOnly: true,
            forbidAttributes: true,
            forbidSelfClosing: true,
            forbidNumericTags: true,
          },
          richMessages: {},
          pluralFamilies: [],
        },
      }
    );
    expect(tooMany.ok).toBe(false);
    if (!tooMany.ok) {
      expect(tooMany.errors.some((e) => e.includes('message count exceeds 3'))).toBe(true);
    }
  });
});

describe('Community Registry catalog-v1 validator', () => {
  it('accepts valid populated and empty catalogs', () => {
    expect(validateRegistryCatalogV1(makeValidCatalog()).ok).toBe(true);
    expect(
      validateRegistryCatalogV1({
        schemaVersion: 1,
        messageContractVersion: null,
        sourceRevision: null,
        languages: [],
      }).ok
    ).toBe(true);
  });

  it('rejects built-in locales, duplicate locales, bad paths, extra fields, and invalid hashes/sizes', () => {
    expect(validateRegistryCatalogV1(makeValidCatalog({ extra: 1 })).ok).toBe(false);

    const baseEntry = makeValidCatalog().languages[0];

    for (const mutatedEntry of [
      { ...baseEntry, locale: 'en', artifact: `packs/en/${SAMPLE_SHA}.json` },
      { ...baseEntry, locale: 'zh-CN', artifact: `packs/zh-CN/${SAMPLE_SHA}.json` },
      { ...baseEntry, locale: 'cimode', artifact: `packs/cimode/${SAMPLE_SHA}.json` },
      { ...baseEntry, artifact: `https://evil.example/packs/ja-JP/${SAMPLE_SHA}.json` },
      { ...baseEntry, artifact: `packs/../ja-JP/${SAMPLE_SHA}.json` },
      { ...baseEntry, artifact: `packs/ko-KR/${SAMPLE_SHA}.json` },
      { ...baseEntry, artifact: `packs/ja-JP/${'c'.repeat(64)}.json` },
      { ...baseEntry, sha256: 'not-a-sha' },
      { ...baseEntry, coverage: 1.5 },
      { ...baseEntry, size: 0 },
      { ...baseEntry, size: MESSAGE_CONTRACT_LIMITS.maxPackBytes + 1 },
      { ...baseEntry, extra: 'nope' },
    ]) {
      expect(
        validateRegistryCatalogV1(makeValidCatalog({ languages: [mutatedEntry] })).ok,
        JSON.stringify(mutatedEntry)
      ).toBe(false);
    }

    // Duplicate canonical locales
    expect(
      validateRegistryCatalogV1(makeValidCatalog({ languages: [baseEntry, baseEntry] })).ok
    ).toBe(false);
  });
});

describe('Deterministic runtime i18next plural rules (#1517 P2 alignment)', () => {
  afterEach(() => {
    vi.restoreAllMocks();
  });

  it('negotiates unsupported BCP-47 tags to English plural rules regardless of host default locale', () => {
    const NativePluralRules = Intl.PluralRules;
    // Simulate a Russian host default locale where passing a single unsupported
    // tag `'qaa-ZZ'` without explicit `'en'` fallback would select Russian
    // plural categories (`one`/`few`/`many`/`other`) instead of English (`one`/`other`).
    const pluralRulesSpy = vi
      .spyOn(Intl, 'PluralRules')
      .mockImplementation(function (locales?: string | string[], options?: Intl.PluralRulesOptions) {
        if (typeof locales === 'string' && locales.toLowerCase() === 'qaa-zz') {
          return new NativePluralRules('ru', options);
        }
        return new NativePluralRules(locales, options);
      } as unknown as typeof Intl.PluralRules);

    try {
      const instance = createInstance();
      void instance.init({
        lng: 'qaa-ZZ',
        fallbackLng: 'en',
        initAsync: false,
        resources: {
          en: {
            translation: {
              items_one: 'EN {{count}} item',
              items_other: 'EN {{count}} items',
            },
          },
          'qaa-ZZ': {
            translation: {
              items_one: 'QAA {{count}} single',
              items_other: 'QAA {{count}} plural',
            },
          },
          ru: {
            translation: {
              items_one: 'RU {{count}} one',
              items_few: 'RU {{count}} few',
              items_many: 'RU {{count}} many',
              items_other: 'RU {{count}} other',
            },
          },
        },
      });

      // Without the deterministic patch, count=2 on a simulated Russian host
      // asks for `_few` and leaks the English fallback instead of `qaa-ZZ`'s `_other`!
      expect(instance.t('items', { count: 2 })).toBe('EN 2 items');

      // After installing deterministic plural rules, `qaa-ZZ` negotiates `['qaa-ZZ', 'en']`
      // matching `validateTranslationsAgainstBaseline` (`one` / `other`).
      installDeterministicPluralRules(instance);
      expect(instance.t('items', { count: 1 })).toBe('QAA 1 single');
      expect(instance.t('items', { count: 2 })).toBe('QAA 2 plural');
      expect(instance.t('items', { count: 5 })).toBe('QAA 5 plural');

      // Native supported locales (like Russian) keep their full CLDR categories.
      void instance.changeLanguage('ru');
      expect(instance.t('items', { count: 1 })).toBe('RU 1 one');
      expect(instance.t('items', { count: 2 })).toBe('RU 2 few');
      expect(instance.t('items', { count: 5 })).toBe('RU 5 many');
    } finally {
      pluralRulesSpy.mockRestore();
    }
  });
});
