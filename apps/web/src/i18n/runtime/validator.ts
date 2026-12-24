/**
 * Language Pack v1 and Community Catalog v1 validators aligned with
 * `messageContract.ts`, `message-contract-v1.json`, `language-pack-v1.schema.json`,
 * and `catalog-v1.schema.json`.
 */

import type { LocaleResourceTree } from '../coordinator';
import {
  canonicalizeLocale,
  isBuiltInLocale,
  isReservedLocaleId,
} from '../locale';
import {
  DANGEROUS_TRANSLATION_KEYS,
  LANGUAGE_PACK_SCHEMA_VERSION,
  MAX_VALIDATION_ERRORS,
  MESSAGE_CONTRACT_LIMITS,
  MESSAGE_CONTRACT_VERSION,
  flattenTranslationStrings,
  validateLanguagePackV1,
  type MessageContractV1,
} from '../messageContract';
import frozenMessageContractV1 from '../message-contract-v1.json';
import { utf8ByteLength } from './crypto';
import {
  MAX_CATALOG_LANGUAGES,
  type CatalogLanguageEntryV1,
  type CatalogValidationResult,
  type LanguagePackV1,
  type PackValidationResult,
} from './types';

const FORBIDDEN_KEYS: Record<string, true> = Object.fromEntries(
  DANGEROUS_TRANSLATION_KEYS.map((key) => [key, true as const])
);
const SHA256_HEX_RE = /^[a-f0-9]{64}$/;
const SOURCE_REVISION_RE = /^sha256:[a-f0-9]{64}$/;
const CATALOG_ARTIFACT_RE = /^packs\/([^/]+)\/([a-f0-9]{64})\.json$/;

const CATALOG_TOP_LEVEL_KEYS: Record<string, true> = {
  schemaVersion: true,
  messageContractVersion: true,
  sourceRevision: true,
  languages: true,
};

const CATALOG_ENTRY_KEYS: Record<string, true> = {
  locale: true,
  nativeName: true,
  direction: true,
  coverage: true,
  messageContractVersion: true,
  sourceRevision: true,
  artifact: true,
  sha256: true,
  size: true,
};
const DEFAULT_MESSAGE_CONTRACT: MessageContractV1 =
  frozenMessageContractV1 as unknown as MessageContractV1;

let cachedEnglishBaselinePromise: Promise<ReadonlyMap<string, string>> | null = null;

function isPlainObject(value: unknown): value is Record<string, unknown> {
  if (!value || typeof value !== 'object' || Array.isArray(value)) {
    return false;
  }
  const proto = Object.getPrototypeOf(value);
  return proto === Object.prototype || proto === null;
}

function appendError(errors: string[], message: string): boolean {
  if (errors.length >= MAX_VALIDATION_ERRORS) {
    return false;
  }
  errors.push(message);
  return errors.length < MAX_VALIDATION_ERRORS;
}

/**
 * Deeply clones a validated translation tree into fresh plain objects,
 * copying only safe own string/object properties so untrusted caller
 * references or prototypes can never reach runtime state.
 */
export function cloneSanitizedTranslations(root: Record<string, unknown>): LocaleResourceTree {
  const cloneNode = (node: Record<string, unknown>): LocaleResourceTree => {
    const out: LocaleResourceTree = {};
    for (const key of Object.getOwnPropertyNames(node)) {
      if (Object.prototype.hasOwnProperty.call(FORBIDDEN_KEYS, key)) {
        continue;
      }
      const value = node[key];
      if (typeof value === 'string') {
        out[key] = value;
      } else if (isPlainObject(value)) {
        out[key] = cloneNode(value);
      }
    }
    return out;
  };
  return cloneNode(root);
}

/**
 * Lazily loads and caches the flattened English baseline dictionary used to
 * validate external language packs. Using dynamic import keeps the full Console
 * English dictionary out of Full Web's initial chunk on built-in boots while
 * Vite's single-file Panel Lite build automatically inlines it.
 */
export function loadDefaultEnglishBaseline(): Promise<ReadonlyMap<string, string>> {
  if (!cachedEnglishBaselinePromise) {
    cachedEnglishBaselinePromise = import('../locales/en.json')
      .then((module) => {
        const root = (module.default ?? module) as Record<string, unknown>;
        const flattened = flattenTranslationStrings(root);
        if (flattened.errors.length > 0) {
          throw new Error(
            `English baseline failed flattening: ${flattened.errors.join('; ')}`
          );
        }
        return flattened.messages;
      })
      .catch((error) => {
        cachedEnglishBaselinePromise = null;
        throw error;
      });
  }
  return cachedEnglishBaselinePromise;
}

/**
 * Computes translation coverage relative to the frozen English baseline
 * (rounded to 6 decimal places, matching `cpamp-hq/locales/scripts/build.mjs`).
 */
export function computePackCoverage(
  sourceMessages: ReadonlyMap<string, string>,
  targetMessages: ReadonlyMap<string, string>
): number {
  if (sourceMessages.size === 0) {
    return 0;
  }
  let covered = 0;
  for (const key of sourceMessages.keys()) {
    if (targetMessages.has(key)) {
      covered += 1;
    }
  }
  return Number((covered / sourceMessages.size).toFixed(6));
}

/**
 * Validates a parsed Language Pack v1 object against `language-pack-v1.schema.json`
 * and `message-contract-v1.json`, returning a sanitized deep clone on success.
 */
export function validateLanguagePackArtifact(
  input: unknown,
  sourceMessages: ReadonlyMap<string, string>,
  options?: { rawByteLength?: number; contract?: MessageContractV1 }
): PackValidationResult {
  const contract = options?.contract ?? DEFAULT_MESSAGE_CONTRACT;
  const errors = validateLanguagePackV1(input, sourceMessages, {
    rawByteLength: options?.rawByteLength,
    contract,
  });
  if (errors.length > 0) {
    return { ok: false, errors };
  }

  const rawPack = input as Record<string, unknown>;
  const locale = rawPack.locale as string;
  const canonical = canonicalizeLocale(locale);
  if (!canonical || canonical !== locale || isBuiltInLocale(canonical) || isReservedLocaleId(canonical)) {
    return {
      ok: false,
      errors: [`external pack locale "${String(locale)}" is invalid or protected`],
    };
  }

  const translations = cloneSanitizedTranslations(
    rawPack.translations as Record<string, unknown>
  );
  const flattened = flattenTranslationStrings(translations, contract.limits);
  if (flattened.errors.length > 0) {
    return { ok: false, errors: flattened.errors };
  }

  const sanitizedPack: LanguagePackV1 = {
    schemaVersion: LANGUAGE_PACK_SCHEMA_VERSION,
    messageContractVersion: MESSAGE_CONTRACT_VERSION,
    locale: canonical,
    nativeName: (rawPack.nativeName as string).trim(),
    direction: rawPack.direction as 'ltr' | 'rtl',
    translations,
  };

  let byteLength = options?.rawByteLength;
  if (typeof byteLength !== 'number') {
    byteLength = utf8ByteLength(JSON.stringify(sanitizedPack));
  }

  return {
    ok: true,
    pack: sanitizedPack,
    coverage: computePackCoverage(sourceMessages, flattened.messages),
    messageCount: flattened.messages.size,
    byteLength,
  };
}

/**
 * Parses and validates a raw JSON string (`*.cpamp-lang.json`) with pre-parse
 * UTF-8 artifact byte-size enforcement.
 */
export function parseAndValidateLanguagePackJson(
  rawJson: string,
  sourceMessages: ReadonlyMap<string, string>,
  options?: { contract?: MessageContractV1; rawByteLength?: number }
): PackValidationResult {
  const contract = options?.contract ?? DEFAULT_MESSAGE_CONTRACT;
  const encodedByteLength = utf8ByteLength(rawJson);
  const rawByteLength =
    typeof options?.rawByteLength === 'number' && Number.isFinite(options.rawByteLength)
      ? Math.max(encodedByteLength, options.rawByteLength)
      : encodedByteLength;
  if (rawByteLength > contract.limits.maxPackBytes) {
    return {
      ok: false,
      errors: [`language pack exceeds ${contract.limits.maxPackBytes} bytes`],
    };
  }

  let parsed: unknown;
  try {
    parsed = JSON.parse(rawJson);
  } catch (error) {
    const detail = error instanceof Error ? error.message : String(error);
    return {
      ok: false,
      errors: [`language pack JSON is malformed: ${detail}`],
    };
  }

  return validateLanguagePackArtifact(parsed, sourceMessages, {
    rawByteLength,
    contract,
  });
}

/**
 * Strictly validates a Community Registry `catalog.json` document against
 * `catalog-v1.schema.json` plus runtime boundary invariants (no built-in
 * overrides, no duplicate locales, consistent content-addressed artifact paths,
 * and bounded pack size).
 */
export function validateRegistryCatalogV1(raw: unknown): CatalogValidationResult {
  const errors: string[] = [];

  if (!isPlainObject(raw)) {
    return { ok: false, errors: ['catalog root must be a plain object'] };
  }

  for (const key of Object.getOwnPropertyNames(raw)) {
    if (Object.prototype.hasOwnProperty.call(FORBIDDEN_KEYS, key)) {
      appendError(errors, `dangerous catalog key is forbidden: ${key}`);
    } else if (!Object.prototype.hasOwnProperty.call(CATALOG_TOP_LEVEL_KEYS, key)) {
      appendError(errors, `unexpected catalog property: ${key}`);
    }
  }

  if (raw.schemaVersion !== LANGUAGE_PACK_SCHEMA_VERSION) {
    appendError(errors, `catalog schemaVersion must be ${LANGUAGE_PACK_SCHEMA_VERSION}`);
  }

  if (
    raw.messageContractVersion !== null &&
    (typeof raw.messageContractVersion !== 'number' ||
      !Number.isInteger(raw.messageContractVersion) ||
      raw.messageContractVersion < 1)
  ) {
    appendError(errors, 'catalog messageContractVersion must be a positive integer or null');
  }

  if (
    raw.sourceRevision !== null &&
    (typeof raw.sourceRevision !== 'string' || !SOURCE_REVISION_RE.test(raw.sourceRevision))
  ) {
    appendError(errors, 'catalog sourceRevision must match sha256:<64 hex> or be null');
  }

  if (!Array.isArray(raw.languages)) {
    appendError(errors, 'catalog languages must be an array');
    return { ok: false, errors };
  }

  if (raw.languages.length > MAX_CATALOG_LANGUAGES) {
    appendError(errors, `catalog languages exceeds maximum of ${MAX_CATALOG_LANGUAGES}`);
    return { ok: false, errors };
  }

  const seenLocales = new Set<string>();
  const validatedLanguages: CatalogLanguageEntryV1[] = [];

  for (let i = 0; i < raw.languages.length; i += 1) {
    if (errors.length >= MAX_VALIDATION_ERRORS) {
      break;
    }
    const entry = raw.languages[i];
    const prefix = `catalog.languages[${i}]`;
    if (!isPlainObject(entry)) {
      appendError(errors, `${prefix} must be a plain object`);
      continue;
    }

    const entryStartErrors = errors.length;
    for (const key of Object.getOwnPropertyNames(entry)) {
      if (Object.prototype.hasOwnProperty.call(FORBIDDEN_KEYS, key)) {
        appendError(errors, `${prefix} contains forbidden key: ${key}`);
      } else if (!Object.prototype.hasOwnProperty.call(CATALOG_ENTRY_KEYS, key)) {
        appendError(errors, `${prefix} contains unexpected property: ${key}`);
      }
    }

    let canonicalLocale: string | null = null;
    if (typeof entry.locale !== 'string') {
      appendError(errors, `${prefix}.locale must be a string`);
    } else if (isReservedLocaleId(entry.locale)) {
      appendError(errors, `${prefix}.locale "${entry.locale}" is reserved`);
    } else {
      const canonical = canonicalizeLocale(entry.locale);
      if (!canonical) {
        appendError(errors, `${prefix}.locale "${entry.locale}" is not a valid BCP-47 tag`);
      } else if (canonical !== entry.locale) {
        appendError(errors, `${prefix}.locale must be canonical (${canonical})`);
      } else if (isBuiltInLocale(canonical)) {
        appendError(errors, `${prefix}.locale "${canonical}" cannot override a built-in locale`);
      } else if (seenLocales.has(canonical)) {
        appendError(errors, `${prefix}.locale "${canonical}" is duplicated in catalog`);
      } else {
        canonicalLocale = canonical;
        seenLocales.add(canonical);
      }
    }

    if (
      typeof entry.nativeName !== 'string' ||
      !entry.nativeName.trim() ||
      entry.nativeName.length > 128
    ) {
      appendError(errors, `${prefix}.nativeName must be a non-empty string up to 128 characters`);
    }

    if (entry.direction !== 'ltr' && entry.direction !== 'rtl') {
      appendError(errors, `${prefix}.direction must be "ltr" or "rtl"`);
    }

    if (
      typeof entry.coverage !== 'number' ||
      !Number.isFinite(entry.coverage) ||
      entry.coverage < 0 ||
      entry.coverage > 1
    ) {
      appendError(errors, `${prefix}.coverage must be a finite number between 0 and 1`);
    }

    if (
      typeof entry.messageContractVersion !== 'number' ||
      !Number.isInteger(entry.messageContractVersion) ||
      entry.messageContractVersion < 1
    ) {
      appendError(errors, `${prefix}.messageContractVersion must be a positive integer`);
    }

    if (typeof entry.sourceRevision !== 'string' || !SOURCE_REVISION_RE.test(entry.sourceRevision)) {
      appendError(errors, `${prefix}.sourceRevision must match sha256:<64 hex>`);
    }

    if (typeof entry.sha256 !== 'string' || !SHA256_HEX_RE.test(entry.sha256)) {
      appendError(errors, `${prefix}.sha256 must be a 64-character lowercase hex digest`);
    }

    if (
      typeof entry.size !== 'number' ||
      !Number.isInteger(entry.size) ||
      entry.size < 1 ||
      entry.size > MESSAGE_CONTRACT_LIMITS.maxPackBytes
    ) {
      appendError(
        errors,
        `${prefix}.size must be an integer between 1 and ${MESSAGE_CONTRACT_LIMITS.maxPackBytes}`
      );
    }

    if (typeof entry.artifact !== 'string') {
      appendError(errors, `${prefix}.artifact must be a relative path string`);
    } else {
      const match = CATALOG_ARTIFACT_RE.exec(entry.artifact);
      if (!match) {
        appendError(
          errors,
          `${prefix}.artifact must match packs/<locale>/<sha256>.json`
        );
      } else {
        const [, artifactLocale, artifactSha] = match;
        if (
          artifactLocale === '.' ||
          artifactLocale === '..' ||
          artifactLocale.includes('\\') ||
          artifactLocale.includes('%')
        ) {
          appendError(errors, `${prefix}.artifact contains an invalid path segment`);
        } else if (canonicalLocale && artifactLocale !== canonicalLocale) {
          appendError(
            errors,
            `${prefix}.artifact locale segment "${artifactLocale}" does not match "${canonicalLocale}"`
          );
        }
        if (typeof entry.sha256 === 'string' && artifactSha !== entry.sha256) {
          appendError(errors, `${prefix}.artifact digest does not match sha256`);
        }
      }
    }

    if (errors.length === entryStartErrors && canonicalLocale) {
      validatedLanguages.push({
        locale: canonicalLocale,
        nativeName: (entry.nativeName as string).trim(),
        direction: entry.direction as 'ltr' | 'rtl',
        coverage: entry.coverage as number,
        messageContractVersion: entry.messageContractVersion as number,
        sourceRevision: entry.sourceRevision as string,
        artifact: entry.artifact as string,
        sha256: entry.sha256 as string,
        size: entry.size as number,
      });
    }
  }

  if (errors.length > 0) {
    return { ok: false, errors };
  }

  return {
    ok: true,
    catalog: {
      schemaVersion: LANGUAGE_PACK_SCHEMA_VERSION,
      messageContractVersion: raw.messageContractVersion as number | null,
      sourceRevision: raw.sourceRevision as string | null,
      languages: validatedLanguages,
    },
  };
}
