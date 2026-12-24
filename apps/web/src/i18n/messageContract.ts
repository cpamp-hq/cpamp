/**
 * Frozen CPAMP Language Pack v1 / Message Contract v1 definitions and
 * deterministic validators.
 *
 * Authoritative v1 acceptance contract for both the I18N-B Browser Language
 * Pack Runtime validator and I18N-C Community Registry (`cpamp-hq/locales`)
 * activation. When I18N-C flips `cpamp-hq/locales/contract/status.json` from
 * `pending-i18n-a` to `active`, Registry CI must sync these exact v1 rules
 * into `scripts/{lib,validate,build}.mjs`:
 * - wrapped pack artifact byte cap (`maxPackBytes`, not only raw `translations.json`)
 * - forbidden keys (`__proto__`, `prototype`, `constructor`), forbidden dotted keys,
 *   and rejection of object/string path type mismatches against English baseline
 * - both `{{double}}` and `{single}` placeholder parity (including target plural variants vs English `_other`)
 * - strict `<Trans>` tag validation (paired, attribute-free, non-self-closing, non-numeric, allowlisted tags only)
 */

import {
  FULLWEB_MODULE_NAMESPACES,
  canonicalizeLocale,
  isBuiltInLocale,
  isReservedLocaleId,
} from './locale';
import { buildIntlLocaleCandidates } from './intlFormat';

export const LANGUAGE_PACK_SCHEMA_VERSION = 1 as const;
export const MESSAGE_CONTRACT_VERSION = 1 as const;

export const MESSAGE_CONTRACT_LIMITS = {
  maxPackBytes: 2 * 1024 * 1024,
  maxPackBytesScope: 'artifact' as const,
  maxDepth: 8,
  maxMessages: 20_000,
} as const;

export const MAX_VALIDATION_ERRORS = 100;

export const DANGEROUS_TRANSLATION_KEYS = [
  '__proto__',
  'prototype',
  'constructor',
] as const;

/**
 * Paired attribute-free JSX/HTML tags permitted inside `<Trans>` rich messages.
 */
export const ALLOWED_RICH_TAG_NAMES = ['code'] as const;
export type AllowedRichTagName = (typeof ALLOWED_RICH_TAG_NAMES)[number];

export interface RichMessageContractEntry {
  readonly components: readonly AllowedRichTagName[];
}

/**
 * Exhaustive allowlist of message keys rendered through `<Trans>` and the
 * exact paired attribute-free components each key may reference.
 */
export const RICH_MESSAGES_CONTRACT = {
  'oauth_model_alias.delete_alias_confirm': {
    components: ['code'],
  },
  'oauth_model_alias.delete_link_confirm': {
    components: ['code'],
  },
} as const satisfies Record<string, RichMessageContractEntry>;

export type RichMessageKey = keyof typeof RICH_MESSAGES_CONTRACT;

export interface PlaceholderSpec {
  readonly double: readonly string[];
  readonly single: readonly string[];
}

export interface MessageContractV1 {
  readonly schemaVersion: typeof LANGUAGE_PACK_SCHEMA_VERSION;
  readonly messageContractVersion: typeof MESSAGE_CONTRACT_VERSION;
  readonly limits: {
    readonly maxPackBytes: number;
    readonly maxPackBytesScope: 'artifact';
    readonly maxDepth: number;
    readonly maxMessages: number;
  };
  readonly forbiddenKeys: readonly string[];
  readonly keyRules: {
    readonly forbidDottedKeys: true;
  };
  readonly placeholderRules: {
    readonly doubleBrace: true;
    readonly singleBrace: true;
    readonly validatePluralVariantPlaceholders: true;
  };
  readonly allowedRichTags: readonly AllowedRichTagName[];
  readonly richTagRules: {
    readonly pairedOnly: true;
    readonly forbidAttributes: true;
    readonly forbidSelfClosing: true;
    readonly forbidNumericTags: true;
  };
  readonly richMessages: Record<string, { readonly components: readonly AllowedRichTagName[] }>;
  readonly pluralFamilies: readonly string[];
}

export interface FlattenTranslationResult {
  readonly messages: Map<string, string>;
  readonly objectPaths: Set<string>;
  readonly maxDepth: number;
  readonly errors: string[];
}

const PLURAL_SUFFIXES = ['_zero', '_one', '_two', '_few', '_many', '_other'] as const;
const PACK_TOP_LEVEL_KEYS: Record<string, true> = {
  schemaVersion: true,
  messageContractVersion: true,
  locale: true,
  nativeName: true,
  direction: true,
  translations: true,
};
// Matches any JSX/HTML tag token or react-i18next indexed numeric tag (`<0>`,
// `</0>`, `<0/>`, `<0 attr=...>`) without spanning across another `<` or
// matching plain numeric comparisons such as `For values <2, use <code>...</code>`.
const RICH_TAG_TOKEN_RE = /<[/!?A-Za-z][^<>]*>|<\/?[0-9]+(?:\s[^<>]*|\/)?>/g;
const STRICT_PAIRED_TAG_RE = /^<(\/)?([A-Za-z][A-Za-z0-9_-]*)>$/;
const UNCLOSED_TAG_RE = /<[/!?A-Za-z]|<\/?[0-9]+(?:\s|$)/;

function isPlainObject(value: unknown): value is Record<string, unknown> {
  if (!value || typeof value !== 'object' || Array.isArray(value)) {
    return false;
  }
  const proto = Object.getPrototypeOf(value);
  return proto === Object.prototype || proto === null;
}

function sameStringArray(a: readonly string[], b: readonly string[]): boolean {
  return a.length === b.length && a.every((value, index) => value === b[index]);
}

function utf8ByteLength(text: string): number {
  if (typeof TextEncoder !== 'undefined') {
    return new TextEncoder().encode(text).byteLength;
  }
  return unescape(encodeURIComponent(text)).length;
}

function appendError(target: string[], message: string): boolean {
  if (target.length >= MAX_VALIDATION_ERRORS) {
    return false;
  }
  target.push(message);
  return target.length < MAX_VALIDATION_ERRORS;
}

function appendErrors(target: string[], incoming: readonly string[]): void {
  for (let i = 0; i < incoming.length; i += 1) {
    if (!appendError(target, incoming[i])) {
      return;
    }
  }
}

function collectParentObjectPaths(messages: ReadonlyMap<string, string>): Set<string> {
  const parents = new Set<string>();
  for (const key of messages.keys()) {
    let dot = key.indexOf('.');
    while (dot !== -1) {
      parents.add(key.slice(0, dot));
      dot = key.indexOf('.', dot + 1);
    }
  }
  return parents;
}

/**
 * Walks a translation resource object and enforces Language Pack v1 leaf/tree
 * invariants:
 * - plain objects and string leaves only (arrays and primitives rejected)
 * - no `__proto__`, `prototype`, or `constructor` own keys
 * - no literal `.` in keys and no duplicate flattened paths (prevents
 *   nested-vs-dotted path shadowing against i18next's lookup precedence)
 * - records visited object paths (including empty `{}`) so callers can reject
 *   objects placed where the English baseline defines a string message
 * - bounded nesting depth (`<= maxDepth`), leaf count (`<= maxMessages`), and
 *   bounded diagnostic collection (`<= MAX_VALIDATION_ERRORS`)
 */
export function flattenTranslationStrings(
  root: unknown,
  options?: { maxDepth?: number; maxMessages?: number }
): FlattenTranslationResult {
  const maxDepthLimit = options?.maxDepth ?? MESSAGE_CONTRACT_LIMITS.maxDepth;
  const maxMessagesLimit = options?.maxMessages ?? MESSAGE_CONTRACT_LIMITS.maxMessages;
  const messages = new Map<string, string>();
  const objectPaths = new Set<string>();
  const errors: string[] = [];
  let maxDepthObserved = 0;

  if (!isPlainObject(root)) {
    appendError(errors, 'translations root must be a plain object');
    return { messages, objectPaths, maxDepth: 0, errors };
  }

  const walk = (node: Record<string, unknown>, keyPath: string, depth: number) => {
    if (errors.length >= MAX_VALIDATION_ERRORS) {
      return;
    }
    if (depth > maxDepthObserved) {
      maxDepthObserved = depth;
    }
    if (depth > maxDepthLimit) {
      appendError(errors, `translation depth exceeds ${maxDepthLimit}: ${keyPath || '<root>'}`);
      return;
    }
    // Use `Object.getOwnPropertyNames` so an own `"__proto__"` key produced by
    // `JSON.parse` is always inspected even though `Object.keys` may skip
    // non-enumerable properties.
    for (const key of Object.getOwnPropertyNames(node)) {
      if (errors.length >= MAX_VALIDATION_ERRORS) {
        return;
      }
      const next = keyPath ? `${keyPath}.${key}` : key;
      if ((DANGEROUS_TRANSLATION_KEYS as readonly string[]).includes(key)) {
        appendError(errors, `dangerous key is forbidden: ${next}`);
        continue;
      }
      if (key.includes('.')) {
        appendError(errors, `dotted translation key is forbidden: ${next}`);
        continue;
      }
      const child = node[key];
      if (typeof child === 'string') {
        if (messages.has(next)) {
          appendError(errors, `duplicate translation key path is forbidden: ${next}`);
          continue;
        }
        if (messages.size >= maxMessagesLimit) {
          appendError(errors, `message count exceeds ${maxMessagesLimit}`);
          return;
        }
        messages.set(next, child);
      } else if (Array.isArray(child)) {
        appendError(errors, `array-valued message is forbidden: ${next}`);
      } else if (isPlainObject(child)) {
        objectPaths.add(next);
        walk(child, next, depth + 1);
      } else {
        appendError(
          errors,
          `Language Pack v1 allows only object/string values: ${next} (${typeof child})`
        );
      }
    }
  };

  walk(root, '', 1);
  return { messages, objectPaths, maxDepth: maxDepthObserved, errors };
}

/**
 * Extracts deterministic sorted `{{double}}` and `{single}` placeholder names.
 */
export function extractPlaceholders(message: string): PlaceholderSpec {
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

/**
 * Extracts English `*_one` / `*_other` plural family base keys (sorted).
 * Keys that merely end in `_one` without a sibling `_other` are plain labels.
 */
export function extractEnglishPluralFamilies(messages: ReadonlyMap<string, string>): string[] {
  const families: string[] = [];
  for (const key of messages.keys()) {
    if (key.endsWith('_one')) {
      const base = key.slice(0, -4);
      if (messages.has(`${base}_other`)) {
        families.push(base);
      }
    }
  }
  return families.sort();
}

/**
 * Validates a single `<Trans>` rich message value against its allowed tag
 * whitelist:
 * - only bare paired tags `<tag>` and `</tag>` with no attributes or self-closing `/`
 * - rejects numeric indexed tags (`<0>`, `</0>`) that `react-i18next` parses
 * - tag names must be in both the global `ALLOWED_RICH_TAG_NAMES` and key whitelist
 * - proper stack-ordered nesting and closure, with no unclosed `<tag` syntax
 */
export function validateRichMessageValue(
  key: string,
  message: string,
  allowedComponents: readonly string[]
): string[] {
  const errors: string[] = [];
  const allowed = new Set(allowedComponents);
  const stack: string[] = [];

  for (const match of message.matchAll(RICH_TAG_TOKEN_RE)) {
    const raw = match[0];
    const parsed = STRICT_PAIRED_TAG_RE.exec(raw);
    if (!parsed) {
      appendError(
        errors,
        `rich message ${key} contains malformed, numeric, or attributed tag: ${raw}`
      );
      continue;
    }
    const isClosing = parsed[1] === '/';
    const tagName = parsed[2];
    if (
      !(ALLOWED_RICH_TAG_NAMES as readonly string[]).includes(tagName) ||
      !allowed.has(tagName)
    ) {
      appendError(errors, `rich component <${tagName}> is not allowed at ${key}`);
      continue;
    }
    if (isClosing) {
      const top = stack.pop();
      if (top !== tagName) {
        appendError(errors, `unbalanced rich component </${tagName}> at ${key}`);
      }
    } else {
      stack.push(tagName);
    }
  }

  const stripped = message.replace(RICH_TAG_TOKEN_RE, '');
  if (UNCLOSED_TAG_RE.test(stripped)) {
    appendError(errors, `rich message ${key} contains unclosed tag syntax`);
  }

  for (const unclosed of stack) {
    appendError(errors, `unbalanced rich component <${unclosed}> at ${key}`);
  }

  return errors;
}

/**
 * Builds the deterministic `messageContractVersion: 1` contract descriptor
 * from the English source dictionary.
 */
export function buildMessageContractV1(enRoot: unknown): MessageContractV1 {
  const flattened = flattenTranslationStrings(enRoot);
  if (flattened.errors.length > 0) {
    throw new Error(`English baseline violates Message Contract v1:\n${flattened.errors.join('\n')}`);
  }

  const richMessages: Record<string, { readonly components: readonly AllowedRichTagName[] }> = {};
  for (const key of Object.keys(RICH_MESSAGES_CONTRACT).sort() as RichMessageKey[]) {
    const entry = RICH_MESSAGES_CONTRACT[key];
    const message = flattened.messages.get(key);
    if (message === undefined) {
      throw new Error(`Rich message key missing from English baseline: ${key}`);
    }
    const richErrors = validateRichMessageValue(key, message, entry.components);
    if (richErrors.length > 0) {
      throw new Error(`English baseline rich message invalid:\n${richErrors.join('\n')}`);
    }
    richMessages[key] = {
      components: [...entry.components].sort(),
    };
  }

  return {
    schemaVersion: LANGUAGE_PACK_SCHEMA_VERSION,
    messageContractVersion: MESSAGE_CONTRACT_VERSION,
    limits: { ...MESSAGE_CONTRACT_LIMITS },
    forbiddenKeys: [...DANGEROUS_TRANSLATION_KEYS],
    keyRules: {
      forbidDottedKeys: true,
    },
    placeholderRules: {
      doubleBrace: true,
      singleBrace: true,
      validatePluralVariantPlaceholders: true,
    },
    allowedRichTags: [...ALLOWED_RICH_TAG_NAMES],
    richTagRules: {
      pairedOnly: true,
      forbidAttributes: true,
      forbidSelfClosing: true,
      forbidNumericTags: true,
    },
    richMessages,
    pluralFamilies: extractEnglishPluralFamilies(flattened.messages),
  };
}

/**
 * Validates a target locale's translation tree against the frozen English
 * baseline and Message Contract v1 rules.
 */
export function validateTranslationsAgainstBaseline(
  locale: string,
  sourceMessages: ReadonlyMap<string, string>,
  targetRoot: unknown,
  contract?: Pick<MessageContractV1, 'richMessages' | 'pluralFamilies' | 'limits'>
): string[] {
  const errors: string[] = [];
  if (isReservedLocaleId(locale)) {
    appendError(errors, `reserved locale "${locale}" cannot be validated as an external pack`);
    return errors;
  }
  const canonical = canonicalizeLocale(locale);
  if (!canonical) {
    appendError(errors, `invalid BCP-47 locale: ${locale}`);
    return errors;
  }

  const flattened = flattenTranslationStrings(targetRoot, contract?.limits);
  appendErrors(errors, flattened.errors);
  const target = flattened.messages;

  const pluralFamilies = contract?.pluralFamilies ?? extractEnglishPluralFamilies(sourceMessages);
  const pluralBaseSet = new Set(pluralFamilies);
  const pluralVariantSet = new Set<string>();
  for (const base of pluralFamilies) {
    for (const suffix of PLURAL_SUFFIXES) {
      pluralVariantSet.add(`${base}${suffix}`);
    }
  }
  const reservedFullWebPrefixes = FULLWEB_MODULE_NAMESPACES.map((ns) => `fullweb.${ns}`);
  const isReservedFullWebPath = (path: string): boolean =>
    reservedFullWebPrefixes.some((prefix) => path === prefix || path.startsWith(`${prefix}.`));

  const sourceParentPaths = collectParentObjectPaths(sourceMessages);

  // 0. Enforce structural closure: every object node in `target` MUST lie in
  //    `sourceParentPaths` (the exact set of known English namespace paths),
  //    preventing ANY object node from shadowing English strings, plural bases,
  //    CLDR/ordinal/context suffixed lookups, or reserved `fullweb.*` modules;
  //    likewise reject string leaves at namespace objects, plural-only bases,
  //    or reserved `fullweb.*` paths.
  for (const objectPath of flattened.objectPaths) {
    if (sourceMessages.has(objectPath)) {
      if (
        !appendError(
          errors,
          `object value is forbidden where English defines a string message: ${objectPath}`
        )
      ) {
        return errors;
      }
    } else if (pluralBaseSet.has(objectPath) || pluralVariantSet.has(objectPath)) {
      if (!appendError(errors, `object value is forbidden at plural message path: ${objectPath}`)) {
        return errors;
      }
    } else if (isReservedFullWebPath(objectPath)) {
      if (
        !appendError(
          errors,
          `reserved Full Web module namespace cannot be nested under fullweb: ${objectPath}`
        )
      ) {
        return errors;
      }
    } else if (!sourceParentPaths.has(objectPath)) {
      if (
        !appendError(
          errors,
          `object value is forbidden outside known English namespace paths: ${objectPath}`
        )
      ) {
        return errors;
      }
    }
  }
  for (const key of target.keys()) {
    if (sourceParentPaths.has(key)) {
      if (
        !appendError(
          errors,
          `string value is forbidden where English defines a namespace object: ${key}`
        )
      ) {
        return errors;
      }
    } else if (pluralBaseSet.has(key) && !sourceMessages.has(key)) {
      if (!appendError(errors, `non-plural string value is forbidden at plural family base: ${key}`)) {
        return errors;
      }
    } else if (isReservedFullWebPath(key)) {
      if (
        !appendError(
          errors,
          `reserved Full Web module namespace cannot be nested under fullweb: ${key}`
        )
      ) {
        return errors;
      }
    }
  }
  // 1. Interpolation placeholder validation (`{{double}}` and `{single}`).
  for (const [key, targetMessage] of target.entries()) {
    const sourceMessage = sourceMessages.get(key);
    if (sourceMessage === undefined) continue;
    const expected = extractPlaceholders(sourceMessage);
    const actual = extractPlaceholders(targetMessage);
    if (
      !sameStringArray(expected.double, actual.double) ||
      !sameStringArray(expected.single, actual.single)
    ) {
      if (
        !appendError(
          errors,
          `interpolation mismatch at ${key}: source={{${expected.double.join(',')}}}|{${expected.single.join(',')}} target={{${actual.double.join(',')}}}|{${actual.single.join(',')}}`
        )
      ) {
        return errors;
      }
    }
  }

  // 2. Plural family completeness + cross-category placeholder validation.
  //    Use explicit `'en'` fallback negotiation so unsupported BCP-47 tags
  //    (e.g. `qaa-ZZ`) validate deterministically across host locales.
  const requiredCategories = new Intl.PluralRules(
    buildIntlLocaleCandidates(canonical)
  ).resolvedOptions().pluralCategories;
  for (const base of pluralFamilies) {
    const targetSuffixes = PLURAL_SUFFIXES.filter((suffix) => target.has(`${base}${suffix}`));
    if (targetSuffixes.length === 0) continue;

    for (const category of requiredCategories) {
      if (!target.has(`${base}_${category}`)) {
        if (
          !appendError(
            errors,
            `plural family ${base} is partial for ${canonical}; missing _${category}`
          )
        ) {
          return errors;
        }
      }
    }

    const sourceOther = sourceMessages.get(`${base}_other`);
    if (sourceOther !== undefined) {
      const expected = extractPlaceholders(sourceOther);
      for (const suffix of targetSuffixes) {
        const key = `${base}${suffix}`;
        const value = target.get(key);
        if (value === undefined) continue;
        const actual = extractPlaceholders(value);
        if (
          !sameStringArray(expected.double, actual.double) ||
          !sameStringArray(expected.single, actual.single)
        ) {
          if (
            !appendError(
              errors,
              `plural interpolation mismatch at ${key}: source={{${expected.double.join(',')}}}|{${expected.single.join(',')}} target={{${actual.double.join(',')}}}|{${actual.single.join(',')}}`
            )
          ) {
            return errors;
          }
        }
      }
    }
  }

  // 3. Rich `<Trans>` message whitelist validation.
  const richMessages = contract?.richMessages ?? RICH_MESSAGES_CONTRACT;
  for (const [key, spec] of Object.entries(richMessages)) {
    const message = target.get(key);
    if (message === undefined) continue;
    appendErrors(errors, validateRichMessageValue(key, message, spec.components));
  }

  return errors;
}

/**
 * Validates a full `language-pack-v1.schema.json` external pack artifact
 * against the English baseline and Message Contract v1. Enforces `maxPackBytes`
 * on the complete wrapped artifact (exact `rawByteLength` when supplied, or
 * compact UTF-8 `JSON.stringify(pack)` byte length otherwise).
 */
export function validateLanguagePackV1(
  pack: unknown,
  sourceMessages: ReadonlyMap<string, string>,
  options?: { rawByteLength?: number; contract?: MessageContractV1 }
): string[] {
  const errors: string[] = [];
  const limits = options?.contract?.limits ?? MESSAGE_CONTRACT_LIMITS;

  if (
    typeof options?.rawByteLength === 'number' &&
    options.rawByteLength > limits.maxPackBytes
  ) {
    appendError(errors, `language pack exceeds ${limits.maxPackBytes} bytes`);
  }

  if (!isPlainObject(pack)) {
    return ['language pack root must be a plain object'];
  }

  if (typeof options?.rawByteLength !== 'number') {
    try {
      const serialized = JSON.stringify(pack);
      if (serialized && utf8ByteLength(serialized) > limits.maxPackBytes) {
        appendError(errors, `language pack exceeds ${limits.maxPackBytes} bytes`);
      }
    } catch {
      appendError(errors, 'language pack is not JSON-serializable');
    }
  }

  for (const key of Object.getOwnPropertyNames(pack)) {
    if ((DANGEROUS_TRANSLATION_KEYS as readonly string[]).includes(key)) {
      appendError(errors, `dangerous top-level key is forbidden: ${key}`);
    } else if (!Object.prototype.hasOwnProperty.call(PACK_TOP_LEVEL_KEYS, key)) {
      appendError(errors, `unexpected top-level property: ${key}`);
    }
  }

  if (pack.schemaVersion !== LANGUAGE_PACK_SCHEMA_VERSION) {
    appendError(errors, `schemaVersion must be ${LANGUAGE_PACK_SCHEMA_VERSION}`);
  }
  if (pack.messageContractVersion !== MESSAGE_CONTRACT_VERSION) {
    appendError(errors, `messageContractVersion must be ${MESSAGE_CONTRACT_VERSION}`);
  }

  if (typeof pack.locale !== 'string') {
    appendError(errors, 'locale must be a string');
  } else if (isReservedLocaleId(pack.locale)) {
    appendError(errors, `reserved locale "${pack.locale}" cannot be used as an external pack`);
  } else {
    const canonical = canonicalizeLocale(pack.locale);
    if (!canonical) {
      appendError(errors, `invalid BCP-47 locale: ${pack.locale}`);
    } else if (canonical !== pack.locale) {
      appendError(errors, `locale must be canonical (${canonical})`);
    } else if (isBuiltInLocale(canonical)) {
      appendError(errors, `built-in locale "${canonical}" cannot be provided as an external pack`);
    }
  }

  if (
    typeof pack.nativeName !== 'string' ||
    !pack.nativeName.trim() ||
    pack.nativeName.length > 128
  ) {
    appendError(errors, 'nativeName must be a non-empty string up to 128 characters');
  }

  if (pack.direction !== 'ltr' && pack.direction !== 'rtl') {
    appendError(errors, 'direction must be "ltr" or "rtl"');
  }

  if (typeof pack.locale === 'string' && canonicalizeLocale(pack.locale)) {
    appendErrors(
      errors,
      validateTranslationsAgainstBaseline(
        pack.locale,
        sourceMessages,
        pack.translations,
        options?.contract
      )
    );
  } else {
    appendErrors(errors, flattenTranslationStrings(pack.translations, limits).errors);
  }

  return errors;
}
