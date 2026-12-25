/**
 * Shared types and constants for the browser-side Language Pack Runtime
 * (I18N-B). Pure declarations and constants with zero side effects.
 */

import type { LocaleResourceTree } from '../coordinator';
import type { LocaleId } from '../locale';

/**
 * Dedicated v2 language preference key. Stores `{ version: 1, selectedLocale }`.
 * Legacy `cli-proxy-language` stays strictly read-only for I18N-E migration prompts.
 */
export const LANGUAGE_PREFERENCE_STORAGE_KEY = 'cpamp-language-preference-v1';

/**
 * Legacy v1 / v2.0.0 language key read only as a non-destructive migration input.
 */
export const LEGACY_LANGUAGE_STORAGE_KEY = 'cli-proxy-language';

/**
 * Default Community Language Pack Registry base URL (GitHub Pages).
 * Accessed strictly on demand — never during normal boot or regular views.
 */
export const DEFAULT_REGISTRY_BASE_URL = 'https://cpamp-hq.github.io/locales/';

/**
 * Default upper bound for IndexedDB external-pack hydration during startup.
 */
export const DEFAULT_BOOTSTRAP_TIMEOUT_MS = 1500;

/**
 * Default upper bound for on-demand Registry HTTP requests.
 */
export const DEFAULT_REGISTRY_TIMEOUT_MS = 10_000;

/**
 * Maximum accepted UTF-8 byte length for `catalog.json`.
 */
export const MAX_CATALOG_BYTES = 1024 * 1024;

/**
 * Maximum number of language entries accepted in `catalog.json`.
 */
export const MAX_CATALOG_LANGUAGES = 500;

export const LANGUAGE_PACK_DB_NAME = 'cpamp-language-packs';
export const LANGUAGE_PACK_DB_VERSION = 1;
export const LANGUAGE_PACK_STORE_NAME = 'packs';

export type LanguagePackSource = 'community' | 'custom';
export type LanguagePackDirection = 'ltr' | 'rtl';

export interface LanguagePackV1 {
  readonly schemaVersion: 1;
  readonly messageContractVersion: 1;
  readonly locale: LocaleId;
  readonly nativeName: string;
  readonly direction: LanguagePackDirection;
  readonly translations: LocaleResourceTree;
}

export interface InstalledLanguagePackMeta {
  readonly locale: LocaleId;
  readonly nativeName: string;
  readonly direction: LanguagePackDirection;
  readonly source: LanguagePackSource;
  readonly schemaVersion: 1;
  readonly messageContractVersion: 1;
  readonly sha256: string;
  readonly size: number;
  readonly coverage: number;
  readonly sourceRevision: string | null;
  readonly version: string | null;
  readonly installedAt: string;
}

export interface InstalledLanguagePackRecord extends InstalledLanguagePackMeta {
  readonly translations: LocaleResourceTree;
}

export interface CatalogLanguageEntryV1 {
  readonly locale: LocaleId;
  readonly nativeName: string;
  readonly direction: LanguagePackDirection;
  readonly coverage: number;
  readonly messageContractVersion: number;
  readonly sourceRevision: string;
  readonly artifact: string;
  readonly sha256: string;
  readonly size: number;
}

export interface RegistryCatalogV1 {
  readonly schemaVersion: 1;
  readonly messageContractVersion: number | null;
  readonly sourceRevision: string | null;
  readonly languages: readonly CatalogLanguageEntryV1[];
}

export type LanguageRuntimeStatus =
  | 'ready'
  | 'loading'
  | 'missing_pack'
  | 'load_failed'
  | 'timeout';

export type PreferenceSource = 'preference' | 'legacy' | 'browser';

export interface LanguageRuntimeState {
  readonly selectedLocale: LocaleId;
  readonly activeLocale: LocaleId;
  readonly status: LanguageRuntimeStatus;
  readonly error: string | null;
  readonly preferenceSource: PreferenceSource;
  readonly legacyLocale: LocaleId | null;
  readonly bootstrapped: boolean;
  readonly storageAvailable: boolean;
  readonly installedPacks: readonly InstalledLanguagePackMeta[];
}

export type PackValidationResult =
  | {
      readonly ok: true;
      readonly pack: LanguagePackV1;
      readonly coverage: number;
      readonly messageCount: number;
      readonly byteLength: number;
    }
  | {
      readonly ok: false;
      readonly errors: readonly string[];
    };

export type CatalogValidationResult =
  | {
      readonly ok: true;
      readonly catalog: RegistryCatalogV1;
    }
  | {
      readonly ok: false;
      readonly errors: readonly string[];
    };

export interface StorageReadResult<T> {
  readonly ok: boolean;
  readonly value: T;
  readonly unavailable?: boolean;
  readonly corrupted?: boolean;
  readonly error?: string;
}

export interface StorageWriteOptions {
  readonly allowSourceChange?: boolean;
  readonly expectedExistingSha256?: string;
  readonly expectedExistingSource?: LanguagePackSource;
  readonly signal?: AbortSignal;
}

export interface StorageWriteResult {
  readonly ok: boolean;
  readonly replaced?: boolean;
  readonly conflict?: InstalledLanguagePackMeta;
  readonly preconditionFailed?: boolean;
  readonly aborted?: boolean;
  readonly unavailable?: boolean;
  readonly quotaExceeded?: boolean;
  readonly error?: string;
}

export interface LanguagePackStorage {
  isAvailable(): boolean;
  getPack(locale: LocaleId): Promise<StorageReadResult<InstalledLanguagePackRecord | null>>;
  listPackMetas(): Promise<StorageReadResult<InstalledLanguagePackMeta[]>>;
  putPack(
    record: InstalledLanguagePackRecord,
    options?: StorageWriteOptions
  ): Promise<StorageWriteResult>;
  deletePack(locale: LocaleId): Promise<StorageWriteResult>;
  clear(): Promise<StorageWriteResult>;
  close?(): void;
}

export interface InstallPackOptions {
  readonly source: LanguagePackSource;
  readonly replaceExisting?: boolean;
  readonly expectedExistingSha256?: string;
  readonly expectedExistingSource?: LanguagePackSource;
  readonly activate?: boolean;
  readonly sha256?: string;
  readonly sourceRevision?: string | null;
  readonly version?: string | null;
  readonly rawByteLength?: number;
  readonly signal?: AbortSignal;
}

export type InstallPackResult =
  | {
      readonly ok: true;
      readonly record: InstalledLanguagePackMeta;
      readonly replaced: boolean;
      readonly activated: boolean;
    }
  | {
      readonly ok: false;
      readonly code: 'aborted';
      readonly message: string;
    }
  | {
      readonly ok: false;
      readonly code: 'validation_failed';
      readonly errors: readonly string[];
      readonly message: string;
    }
  | {
      readonly ok: false;
      readonly code: 'conflict';
      readonly locale: LocaleId;
      readonly existing: InstalledLanguagePackMeta;
      readonly incomingSource: LanguagePackSource;
      readonly message: string;
    }
  | {
      readonly ok: false;
      readonly code: 'precondition_failed';
      readonly locale: LocaleId;
      readonly message: string;
    }
  | {
      readonly ok: false;
      readonly code: 'storage_unavailable' | 'storage_error';
      readonly quotaExceeded?: boolean;
      readonly message: string;
    };

export type UninstallPackResult =
  | {
      readonly ok: true;
      readonly locale: LocaleId;
      readonly removed: boolean;
      readonly fellBackTo: LocaleId | null;
    }
  | {
      readonly ok: false;
      readonly code: 'builtin_protected' | 'invalid_locale' | 'storage_unavailable' | 'storage_error';
      readonly message: string;
    };

export interface BootstrapOptions {
  readonly timeoutMs?: number;
  readonly force?: boolean;
}
