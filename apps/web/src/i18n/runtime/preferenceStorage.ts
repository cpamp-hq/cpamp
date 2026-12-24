/**
 * Shared browser preference storage for `selectedLocale`.
 *
 * Storage boundary invariants:
 * - Reads and writes ONLY `LANGUAGE_PREFERENCE_STORAGE_KEY` (`cpamp-language-preference-v1`).
 * - Reads `LEGACY_LANGUAGE_STORAGE_KEY` (`cli-proxy-language`) strictly read-only as a
 *   non-destructive migration input for I18N-E; NEVER writes to or removes it.
 * - Guards all storage property access and method calls so blocked/opaque origins
 *   (`SecurityError`) and full storage (`QuotaExceededError`) fail soft.
 * - Imports zero stores, auth modules, or API transports so both Full Web Bootstrap
 *   and Console / Panel Lite share one isolated storage touchpoint.
 */

import {
  canonicalizeLocale,
  classifyBundledLocaleAlias,
  isReservedLocaleId,
  type LocaleId,
} from '../locale';
import { DANGEROUS_TRANSLATION_KEYS } from '../messageContract';
import {
  LANGUAGE_PREFERENCE_STORAGE_KEY,
  LEGACY_LANGUAGE_STORAGE_KEY,
} from './types';
const FORBIDDEN_KEYS: Record<string, true> = Object.fromEntries(
  DANGEROUS_TRANSLATION_KEYS.map((key) => [key, true as const])
);

export interface StoredLanguagePreferenceV1 {
  readonly version: 1;
  readonly selectedLocale: LocaleId;
}

export interface ResolvedStoredPreference {
  readonly selectedLocale: LocaleId | null;
  readonly source: 'preference' | 'legacy' | null;
  readonly legacyLocale: LocaleId | null;
}

function getSafeStorage(): Storage | null {
  try {
    return typeof localStorage === 'undefined' ? null : localStorage;
  } catch {
    return null;
  }
}

function normalizePersistedLocale(raw: unknown, allowAlias: boolean): LocaleId | null {
  if (typeof raw !== 'string') {
    return null;
  }
  const trimmed = raw.trim();
  if (
    !trimmed ||
    Object.prototype.hasOwnProperty.call(FORBIDDEN_KEYS, trimmed) ||
    isReservedLocaleId(trimmed)
  ) {
    return null;
  }
  const canonical = canonicalizeLocale(trimmed);
  if (
    canonical &&
    !Object.prototype.hasOwnProperty.call(FORBIDDEN_KEYS, canonical) &&
    !isReservedLocaleId(canonical)
  ) {
    return canonical;
  }
  if (allowAlias) {
    return classifyBundledLocaleAlias(trimmed);
  }
  return null;
}

/**
 * Reads the dedicated v2 preference key (`cpamp-language-preference-v1`).
 */
export function readStoredLanguagePreference(): LocaleId | null {
  const storage = getSafeStorage();
  if (!storage) {
    return null;
  }
  let raw: string | null;
  try {
    raw = storage.getItem(LANGUAGE_PREFERENCE_STORAGE_KEY);
  } catch {
    return null;
  }
  if (!raw) {
    return null;
  }
  try {
    const parsed: unknown = JSON.parse(raw);
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
      return null;
    }
    const record = parsed as Record<string, unknown>;
    if (record.version !== 1) {
      return null;
    }
    return normalizePersistedLocale(record.selectedLocale, false);
  } catch {
    return null;
  }
}

/**
 * Strictly read-only reader for the legacy `cli-proxy-language` key.
 * Supports both zustand persist JSON payloads (`{ state: { language } }`) and
 * older plain string payloads. Never writes to or deletes `cli-proxy-language`.
 */
export function readLegacyLanguagePreference(): LocaleId | null {
  const storage = getSafeStorage();
  if (!storage) {
    return null;
  }
  let raw: string | null;
  try {
    raw = storage.getItem(LEGACY_LANGUAGE_STORAGE_KEY);
  } catch {
    return null;
  }
  if (!raw) {
    return null;
  }
  let parsed: unknown;
  try {
    parsed = JSON.parse(raw);
  } catch {
    parsed = raw;
  }
  if (typeof parsed === 'string') {
    return normalizePersistedLocale(parsed, true);
  }
  if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
    return null;
  }
  const record = parsed as Record<string, unknown>;
  const stateCandidate =
    record.state && typeof record.state === 'object' && !Array.isArray(record.state)
      ? (record.state as Record<string, unknown>).language
      : undefined;
  const candidate = stateCandidate ?? record.language;
  return normalizePersistedLocale(candidate, true);
}

/**
 * Resolves the persisted `selectedLocale` preference:
 * 1. Dedicated `cpamp-language-preference-v1` takes precedence.
 * 2. Legacy `cli-proxy-language` is read-only fallback when the new key is absent.
 * 3. Returns `null` when neither key contains a valid locale.
 */
export function resolveStoredLocaleSelection(): ResolvedStoredPreference {
  const legacyLocale = readLegacyLanguagePreference();
  const preferred = readStoredLanguagePreference();
  if (preferred) {
    return {
      selectedLocale: preferred,
      source: 'preference',
      legacyLocale,
    };
  }
  if (legacyLocale) {
    return {
      selectedLocale: legacyLocale,
      source: 'legacy',
      legacyLocale,
    };
  }
  return {
    selectedLocale: null,
    source: null,
    legacyLocale: null,
  };
}

/**
 * Persists `selectedLocale` exclusively to `LANGUAGE_PREFERENCE_STORAGE_KEY`.
 * Never touches `LEGACY_LANGUAGE_STORAGE_KEY`.
 */
export function writeLanguagePreference(locale: LocaleId): boolean {
  const canonical = normalizePersistedLocale(locale, false);
  if (!canonical) {
    return false;
  }
  const storage = getSafeStorage();
  if (!storage) {
    return false;
  }
  const payload: StoredLanguagePreferenceV1 = {
    version: 1,
    selectedLocale: canonical,
  };
  try {
    storage.setItem(LANGUAGE_PREFERENCE_STORAGE_KEY, JSON.stringify(payload));
    return true;
  } catch {
    return false;
  }
}

/**
 * Clears ONLY `LANGUAGE_PREFERENCE_STORAGE_KEY`; never modifies `cli-proxy-language`.
 */
export function clearLanguagePreference(): boolean {
  const storage = getSafeStorage();
  if (!storage) {
    return false;
  }
  try {
    storage.removeItem(LANGUAGE_PREFERENCE_STORAGE_KEY);
    return true;
  } catch {
    return false;
  }
}
