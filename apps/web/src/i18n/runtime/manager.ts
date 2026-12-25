/**
 * Shared Browser Language Pack Runtime Manager.
 *
 * Coordinates:
 * - State separation (`selectedLocale` vs `activeLocale` + observable `status`)
 * - Non-destructive preference persistence (writes only the dedicated v2 key;
 *   legacy `cli-proxy-language` remains strictly read-only)
 * - Bounded fail-soft startup hydration from IndexedDB (zero Registry network calls)
 * - Atomic install / update (validate -> persist -> replace-not-merge in coordinator)
 * - Conflict protection between Community and Custom packs on the same locale
 * - Safe uninstall (switch active external locale back to `en` before removal)
 */

import { browserLanguage } from '../browserLanguage';
import {
  getCoordinatedLanguage,
  getExplicitCoordinatedLanguage,
  getRegisteredLocaleResource,
  hasRegisteredLocaleResource,
  registerLocaleResources,
  setCoordinatedLanguage,
  subscribeCoordinatedLanguage,
  unregisterLocaleResources,
} from '../coordinator';
import {
  canonicalizeLocale,
  isBuiltInLocale,
  isReservedLocaleId,
  isTransitionalBundledLocale,
  type LocaleId,
} from '../locale';
import { sha256Hex } from './crypto';
import {
  createIndexedDbLanguagePackStorage,
  toInstalledPackMeta,
} from './indexedDbStore';
import {
  resolveStoredLocaleSelection,
  writeLanguagePreference,
} from './preferenceStorage';
import type {
  DownloadLanguagePackResult,
  RegistryClient,
  RegistryRequestOptions,
} from './registryClient';
import {
  DEFAULT_BOOTSTRAP_TIMEOUT_MS,
  type BootstrapOptions,
  type CatalogLanguageEntryV1,
  type InstallPackOptions,
  type InstallPackResult,
  type InstalledLanguagePackMeta,
  type InstalledLanguagePackRecord,
  type LanguagePackSource,
  type LanguagePackStorage,
  type LanguageRuntimeState,
  type LanguageRuntimeStatus,
  type PreferenceSource,
  type StorageWriteResult,
  type UninstallPackResult,
} from './types';
import {
  loadDefaultEnglishBaseline,
  parseAndValidateLanguagePackJson,
  validateLanguagePackArtifact,
} from './validator';

export interface LanguagePackRuntimeOptions {
  readonly storage?: LanguagePackStorage;
  readonly defaultBootstrapTimeoutMs?: number;
  readonly loadEnglishBaseline?: () => Promise<ReadonlyMap<string, string>>;
  readonly now?: () => string;
}

export interface InstallFromRegistryOptions extends RegistryRequestOptions {
  readonly replaceExisting?: boolean;
  readonly expectedExistingSha256?: string;
  readonly expectedExistingSource?: LanguagePackSource;
  readonly activate?: boolean;
}

export type InstallFromRegistryResult =
  | InstallPackResult
  | Extract<DownloadLanguagePackResult, { readonly ok: false }>;

export interface LanguagePackRuntime {
  getState(): LanguageRuntimeState;
  subscribe(listener: () => void): () => void;
  syncFromPreferences(): LanguageRuntimeState;
  bootstrap(options?: BootstrapOptions): Promise<LanguageRuntimeState>;
  refreshInstalledPacks(): Promise<readonly InstalledLanguagePackMeta[]>;
  selectLocale(
    locale: LocaleId,
    options?: { readonly timeoutMs?: number; readonly persist?: boolean }
  ): Promise<LanguageRuntimeState>;
  recordActiveLocale(locale: LocaleId, options?: { readonly persist?: boolean }): void;
  installPack(input: string | unknown, options: InstallPackOptions): Promise<InstallPackResult>;
  installFromRegistry(
    entry: CatalogLanguageEntryV1,
    client: RegistryClient,
    options?: InstallFromRegistryOptions
  ): Promise<InstallFromRegistryResult>;
  uninstallPack(locale: LocaleId): Promise<UninstallPackResult>;
  dispose(): void;
}

function isImmediatelyAvailableLocale(locale: LocaleId): boolean {
  return isTransitionalBundledLocale(locale) || hasRegisteredLocaleResource(locale);
}

function buildInitialState(storage: LanguagePackStorage): LanguageRuntimeState {
  const stored = resolveStoredLocaleSelection();
  const selectedLocale = stored.selectedLocale ?? browserLanguage();
  const preferenceSource: PreferenceSource = stored.source ?? 'browser';
  const immediate = isImmediatelyAvailableLocale(selectedLocale);

  return {
    selectedLocale,
    activeLocale: immediate ? selectedLocale : 'en',
    status: immediate ? 'ready' : 'loading',
    error: null,
    preferenceSource,
    legacyLocale: stored.legacyLocale,
    bootstrapped: immediate && isBuiltInLocale(selectedLocale),
    storageAvailable: storage.isAvailable(),
    installedPacks: [],
  };
}

interface BoundedAttemptResult<T> {
  readonly timedOut: boolean;
  readonly value?: T;
  readonly error?: unknown;
}

function runBounded<T>(task: Promise<T>, timeoutMs: number): Promise<BoundedAttemptResult<T>> {
  const clamped = Number.isFinite(timeoutMs) && timeoutMs > 0 ? timeoutMs : DEFAULT_BOOTSTRAP_TIMEOUT_MS;
  return new Promise<BoundedAttemptResult<T>>((resolve) => {
    let settled = false;
    const timer = setTimeout(() => {
      if (settled) return;
      settled = true;
      resolve({ timedOut: true });
    }, clamped);

    task.then(
      (value) => {
        if (settled) return;
        settled = true;
        clearTimeout(timer);
        resolve({ timedOut: false, value });
      },
      (error: unknown) => {
        if (settled) return;
        settled = true;
        clearTimeout(timer);
        resolve({ timedOut: false, error });
      }
    );
  });
}

function upsertMeta(
  list: readonly InstalledLanguagePackMeta[],
  next: InstalledLanguagePackMeta
): InstalledLanguagePackMeta[] {
  const filtered = list.filter((item) => item.locale !== next.locale);
  filtered.push(next);
  filtered.sort((a, b) => a.locale.localeCompare(b.locale));
  return filtered;
}

export function createLanguagePackRuntime(
  options?: LanguagePackRuntimeOptions
): LanguagePackRuntime {
  const storage = options?.storage ?? createIndexedDbLanguagePackStorage();
  const defaultTimeoutMs = options?.defaultBootstrapTimeoutMs ?? DEFAULT_BOOTSTRAP_TIMEOUT_MS;
  const loadBaseline = options?.loadEnglishBaseline ?? loadDefaultEnglishBaseline;
  const now = options?.now ?? (() => new Date().toISOString());

  let state: LanguageRuntimeState = buildInitialState(storage);
  let mutationChain: Promise<unknown> = Promise.resolve();
  let bootstrapInFlight: Promise<LanguageRuntimeState> | null = null;
  let selectionGeneration = 0;
  const localeMutationEpoch = new Map<string, number>();
  const activeLocaleMutations = new Set<string>();
  let internalCoordinatorUpdate = false;
  const listeners = new Set<() => void>();

  const getLocaleEpoch = (locale: LocaleId): number => localeMutationEpoch.get(locale) ?? 0;
  const bumpLocaleEpoch = (locale: LocaleId): void => {
    localeMutationEpoch.set(locale, getLocaleEpoch(locale) + 1);
  };
  const emit = () => {
    for (const listener of listeners) {
      try {
        listener();
      } catch {
        // Isolate subscribers from each other.
      }
    }
  };

  const setState = (patch: Partial<LanguageRuntimeState>) => {
    state = { ...state, ...patch };
    emit();
  };

  const enqueueMutation = <T>(fn: () => Promise<T>): Promise<T> => {
    const next = mutationChain.then(fn, fn);
    mutationChain = next.then(
      () => undefined,
      () => undefined
    );
    return next;
  };

  const applyCoordinatorLocale = (locale: LocaleId) => {
    internalCoordinatorUpdate = true;
    try {
      setCoordinatedLanguage(locale);
    } finally {
      internalCoordinatorUpdate = false;
    }
  };

  const loadAndActivateExternalPack = async (
    locale: LocaleId,
    timeoutMs: number,
    generation: number
  ): Promise<LanguageRuntimeState> => {
    const startEpoch = getLocaleEpoch(locale);
    if (!storage.isAvailable()) {
      if (
        generation !== selectionGeneration ||
        activeLocaleMutations.has(locale) ||
        getLocaleEpoch(locale) !== startEpoch
      ) {
        return state;
      }
      applyCoordinatorLocale('en');
      setState({
        selectedLocale: locale,
        activeLocale: 'en',
        status: 'load_failed',
        error: 'IndexedDB is unavailable; external language pack cannot be loaded',
        bootstrapped: true,
        storageAvailable: false,
      });
      return state;
    }
    const bounded = await runBounded(
      (async () => {
        const readResult = await storage.getPack(locale);
        if (!readResult.ok) {
          return { kind: 'read_error' as const, readResult };
        }
        if (!readResult.value) {
          return { kind: 'missing' as const };
        }

        const baseline = await loadBaseline();
        const record = readResult.value;
        // Omit untrusted stored `record.size` so the validator enforces
        // `maxPackBytes` against the actual serialized pack size.
        const validation = validateLanguagePackArtifact(
          {
            schemaVersion: record.schemaVersion,
            messageContractVersion: record.messageContractVersion,
            locale: record.locale,
            nativeName: record.nativeName,
            direction: record.direction,
            translations: record.translations,
          },
          baseline
        );
        if (!validation.ok) {
          return {
            kind: 'invalid_pack' as const,
            error: `Installed language pack "${locale}" failed validation: ${validation.errors[0] ?? 'unknown error'}`,
          };
        }
        return {
          kind: 'ok' as const,
          record,
          sanitizedTranslations: validation.pack.translations,
        };
      })(),
      timeoutMs
    );
    if (
      generation !== selectionGeneration ||
      activeLocaleMutations.has(locale) ||
      getLocaleEpoch(locale) !== startEpoch
    ) {
      return state;
    }
    if (bounded.timedOut) {
      applyCoordinatorLocale('en');
      setState({
        selectedLocale: locale,
        activeLocale: 'en',
        status: 'timeout',
        error: `Timed out loading installed language pack "${locale}" after ${timeoutMs}ms`,
        bootstrapped: true,
      });
      return state;
    }

    if (bounded.error !== undefined || !bounded.value) {
      const detail =
        bounded.error instanceof Error ? bounded.error.message : String(bounded.error ?? 'Unknown error');
      applyCoordinatorLocale('en');
      setState({
        selectedLocale: locale,
        activeLocale: 'en',
        status: 'load_failed',
        error: `Failed to load language pack "${locale}": ${detail}`,
        bootstrapped: true,
      });
      return state;
    }

    const outcome = bounded.value;
    if (outcome.kind === 'read_error') {
      applyCoordinatorLocale('en');
      setState({
        selectedLocale: locale,
        activeLocale: 'en',
        status: 'load_failed',
        error: outcome.readResult.error ?? `Failed to read language pack "${locale}" from storage`,
        bootstrapped: true,
        storageAvailable: !outcome.readResult.unavailable,
      });
      return state;
    }

    if (outcome.kind === 'missing') {
      applyCoordinatorLocale('en');
      setState({
        selectedLocale: locale,
        activeLocale: 'en',
        status: 'missing_pack',
        error: `Selected language pack "${locale}" is not installed in browser storage`,
        bootstrapped: true,
        storageAvailable: true,
      });
      return state;
    }

    if (outcome.kind === 'invalid_pack') {
      applyCoordinatorLocale('en');
      setState({
        selectedLocale: locale,
        activeLocale: 'en',
        status: 'load_failed',
        error: outcome.error,
        bootstrapped: true,
        storageAvailable: true,
      });
      return state;
    }

    internalCoordinatorUpdate = true;
    try {
      registerLocaleResources(locale, outcome.sanitizedTranslations);
      setCoordinatedLanguage(locale);
    } finally {
      internalCoordinatorUpdate = false;
    }

    setState({
      selectedLocale: locale,
      activeLocale: locale,
      status: 'ready',
      error: null,
      bootstrapped: true,
      storageAvailable: true,
      installedPacks: upsertMeta(state.installedPacks, toInstalledPackMeta(outcome.record)),
    });
    return state;
  };

  // Bounded fail-soft overlay hydration for transitional bundled locales
  // (`zh-TW`, `ru`). Keeps the bundled catalog active synchronously and only
  // upgrades in place if a valid external pack exists in IndexedDB; never
  // degrades to `'en'` when IndexedDB is empty, unavailable, slow, or invalid.
  const hydrateOptionalBundledOverlay = async (
    locale: LocaleId,
    timeoutMs: number,
    generation: number
  ): Promise<void> => {
    if (
      !storage.isAvailable() ||
      hasRegisteredLocaleResource(locale) ||
      activeLocaleMutations.has(locale)
    ) {
      return;
    }
    const startEpoch = getLocaleEpoch(locale);
    const bounded = await runBounded(
      (async () => {
        const readResult = await storage.getPack(locale);
        if (!readResult.ok || !readResult.value) {
          return null;
        }
        const baseline = await loadBaseline();
        const record = readResult.value;
        const validation = validateLanguagePackArtifact(
          {
            schemaVersion: record.schemaVersion,
            messageContractVersion: record.messageContractVersion,
            locale: record.locale,
            nativeName: record.nativeName,
            direction: record.direction,
            translations: record.translations,
          },
          baseline
        );
        if (!validation.ok) {
          return null;
        }
        return { record, sanitizedTranslations: validation.pack.translations };
      })(),
      timeoutMs
    );
    if (
      generation !== selectionGeneration ||
      activeLocaleMutations.has(locale) ||
      getLocaleEpoch(locale) !== startEpoch ||
      bounded.timedOut ||
      bounded.error ||
      !bounded.value
    ) {
      return;
    }
    internalCoordinatorUpdate = true;
    try {
      registerLocaleResources(locale, bounded.value.sanitizedTranslations);
      setCoordinatedLanguage(locale);
    } finally {
      internalCoordinatorUpdate = false;
    }
    setState({
      installedPacks: upsertMeta(
        state.installedPacks,
        toInstalledPackMeta(bounded.value.record)
      ),
      storageAvailable: true,
    });
  };

  // Reconcile runtime state if an external pack is unregistered directly via
  // `coordinator.ts` outside the manager API.
  const unsubscribeCoordinator = subscribeCoordinatedLanguage(() => {
    if (internalCoordinatorUpdate) {
      return;
    }
    const active = state.activeLocale;
    if (!isImmediatelyAvailableLocale(active)) {
      const fallback = getCoordinatedLanguage('en');
      const nextStatus: LanguageRuntimeStatus =
        state.selectedLocale !== fallback && !isImmediatelyAvailableLocale(state.selectedLocale)
          ? 'missing_pack'
          : 'ready';
      setState({
        activeLocale: fallback,
        status: nextStatus,
        error:
          nextStatus === 'missing_pack'
            ? `Selected language pack "${state.selectedLocale}" is no longer registered`
            : null,
      });
    }
  });

  const refreshInstalledPacks = async (): Promise<readonly InstalledLanguagePackMeta[]> => {
    const result = await storage.listPackMetas();
    if (!result.ok) {
      if (result.unavailable) {
        setState({ storageAvailable: false });
      }
      return state.installedPacks;
    }
    setState({
      installedPacks: result.value,
      storageAvailable: true,
    });
    return result.value;
  };

  const installValidatedPack = async (
    input: string | unknown,
    installOptions: InstallPackOptions
  ): Promise<InstallPackResult> => {
    const signal = installOptions.signal;
    if (signal?.aborted) {
      return { ok: false, code: 'aborted', message: 'Language pack install was aborted' };
    }
    let baseline: ReadonlyMap<string, string>;
    try {
      baseline = await loadBaseline();
    } catch (error) {
      const detail = error instanceof Error ? error.message : String(error);
      return {
        ok: false,
        code: 'validation_failed',
        errors: [detail],
        message: `Failed to load English baseline: ${detail}`,
      };
    }
    if (signal?.aborted) {
      return { ok: false, code: 'aborted', message: 'Language pack install was aborted' };
    }
    const validation =
      typeof input === 'string'
        ? parseAndValidateLanguagePackJson(input, baseline, {
            rawByteLength: installOptions.rawByteLength,
          })
        : validateLanguagePackArtifact(input, baseline, {
            rawByteLength: installOptions.rawByteLength,
          });

    if (!validation.ok) {
      return {
        ok: false,
        code: 'validation_failed',
        errors: validation.errors,
        message: validation.errors[0] ?? 'Language pack validation failed',
      };
    }

    const { pack, coverage, byteLength } = validation;
    const canonical = pack.locale;

    if (!storage.isAvailable()) {
      setState({ storageAvailable: false });
      return {
        ok: false,
        code: 'storage_unavailable',
        message: 'IndexedDB is unavailable; language pack cannot be installed',
      };
    }

    const existingRead = await storage.getPack(canonical);
    if (!existingRead.ok && !existingRead.corrupted) {
      if (existingRead.unavailable) {
        setState({ storageAvailable: false });
      }
      return {
        ok: false,
        code: existingRead.unavailable ? 'storage_unavailable' : 'storage_error',
        message: existingRead.error ?? 'Failed to inspect existing language pack',
      };
    }
    if (signal?.aborted) {
      return { ok: false, code: 'aborted', message: 'Language pack install was aborted' };
    }
    const existing = existingRead.ok ? existingRead.value : null;
    const hasExpectedExisting =
      installOptions.expectedExistingSha256 !== undefined ||
      installOptions.expectedExistingSource !== undefined;
    if (!existing && hasExpectedExisting) {
      void refreshInstalledPacks();
      return {
        ok: false,
        code: 'precondition_failed',
        locale: canonical,
        message: `Installed language pack "${canonical}" was removed before confirmation; fresh install is required`,
      };
    }
    if (existing) {
      const sourceChanged = existing.source !== installOptions.source;
      const expectedShaMismatch =
        installOptions.expectedExistingSha256 !== undefined &&
        existing.sha256 !== installOptions.expectedExistingSha256;
      const expectedSourceMismatch =
        installOptions.expectedExistingSource !== undefined &&
        existing.source !== installOptions.expectedExistingSource;
      if (
        (sourceChanged && !installOptions.replaceExisting) ||
        expectedShaMismatch ||
        expectedSourceMismatch
      ) {
        return {
          ok: false,
          code: 'conflict',
          locale: canonical,
          existing: toInstalledPackMeta(existing),
          incomingSource: installOptions.source,
          message:
            expectedShaMismatch || expectedSourceMismatch
              ? `Installed language pack "${canonical}" changed before confirmation; fresh confirmation is required`
              : `Locale "${canonical}" is already installed from ${existing.source}; explicit replaceExisting confirmation is required to replace with ${installOptions.source}`,
        };
      }
    }

    let digest = installOptions.sha256;
    if (!digest) {
      try {
        const digestPayload = typeof input === 'string' ? input : JSON.stringify(pack);
        digest = await sha256Hex(digestPayload);
      } catch (error) {
        const detail = error instanceof Error ? error.message : String(error);
        return {
          ok: false,
          code: 'validation_failed',
          errors: [detail],
          message: `Failed to compute language pack SHA-256: ${detail}`,
        };
      }
    }
    if (signal?.aborted) {
      return { ok: false, code: 'aborted', message: 'Language pack install was aborted' };
    }
    const record: InstalledLanguagePackRecord = {
      locale: canonical,
      nativeName: pack.nativeName,
      direction: pack.direction,
      source: installOptions.source,
      schemaVersion: pack.schemaVersion,
      messageContractVersion: pack.messageContractVersion,
      sha256: digest,
      size: byteLength,
      coverage,
      sourceRevision: installOptions.sourceRevision ?? null,
      version: installOptions.version ?? null,
      installedAt: now(),
      translations: pack.translations,
    };
    // Guard the storage commit window with per-locale mutation tracking so no
    // concurrent same-locale hydration can overwrite the committed pack, while
    // unrelated locales remain unaffected.
    activeLocaleMutations.add(canonical);
    bumpLocaleEpoch(canonical);
    let writeResult: StorageWriteResult;
    try {
      // Persist FIRST with atomic single-transaction source-conflict checking so
      // concurrent same-origin tabs cannot silently overwrite Community <-> Custom
      // packs. Any conflict or storage failure aborts cleanly before mutating
      // runtime i18next bundles or the active language.
      writeResult = await storage.putPack(record, {
        allowSourceChange: Boolean(installOptions.replaceExisting),
        expectedExistingSha256: installOptions.expectedExistingSha256,
        expectedExistingSource: installOptions.expectedExistingSource,
        signal,
      });
    } finally {
      bumpLocaleEpoch(canonical);
      activeLocaleMutations.delete(canonical);
    }
    if (!writeResult.ok) {
      if (writeResult.aborted) {
        return {
          ok: false,
          code: 'aborted',
          message: writeResult.error ?? 'Language pack install was aborted',
        };
      }
      if (writeResult.preconditionFailed) {
        void refreshInstalledPacks();
        return {
          ok: false,
          code: 'precondition_failed',
          locale: canonical,
          message:
            writeResult.error ??
            `Installed language pack "${canonical}" was removed before confirmation; fresh install is required`,
        };
      }
      if (writeResult.conflict) {
        return {
          ok: false,
          code: 'conflict',
          locale: canonical,
          existing: writeResult.conflict,
          incomingSource: installOptions.source,
          message:
            writeResult.error ??
            `Locale "${canonical}" is already installed from ${writeResult.conflict.source}; explicit replaceExisting confirmation is required to replace with ${installOptions.source}`,
        };
      }
      if (writeResult.unavailable) {
        setState({ storageAvailable: false });
      }
      return {
        ok: false,
        code: writeResult.unavailable ? 'storage_unavailable' : 'storage_error',
        quotaExceeded: writeResult.quotaExceeded,
        message: writeResult.error ?? 'Failed to persist language pack to IndexedDB',
      };
    }

    const shouldActivate =
      Boolean(installOptions.activate) || state.selectedLocale === canonical;

    internalCoordinatorUpdate = true;
    try {
      // Atomic replace-not-merge across all registered i18next instances.
      registerLocaleResources(canonical, record.translations);
      if (shouldActivate) {
        selectionGeneration += 1;
        setCoordinatedLanguage(canonical);
      }
    } finally {
      internalCoordinatorUpdate = false;
    }

    if (installOptions.activate) {
      writeLanguagePreference(canonical);
    }

    const meta = toInstalledPackMeta(record);
    setState({
      installedPacks: upsertMeta(state.installedPacks, meta),
      storageAvailable: true,
      ...(shouldActivate
        ? {
            selectedLocale: canonical,
            activeLocale: canonical,
            status: 'ready' as const,
            error: null,
            preferenceSource: installOptions.activate ? 'preference' : state.preferenceSource,
          }
        : {}),
    });

    return {
      ok: true,
      record: meta,
      replaced: writeResult.replaced ?? Boolean(existing),
      activated: shouldActivate,
    };
  };

  return {
    getState(): LanguageRuntimeState {
      return state;
    },

    subscribe(listener: () => void): () => void {
      listeners.add(listener);
      return () => {
        listeners.delete(listener);
      };
    },

    syncFromPreferences(): LanguageRuntimeState {
      selectionGeneration += 1;
      const stored = resolveStoredLocaleSelection();
      const selectedLocale = stored.selectedLocale ?? browserLanguage();
      const preferenceSource: PreferenceSource = stored.source ?? 'browser';
      const immediate = isImmediatelyAvailableLocale(selectedLocale);
      setState({
        selectedLocale,
        activeLocale: immediate ? selectedLocale : 'en',
        status: immediate ? 'ready' : 'loading',
        error: null,
        preferenceSource,
        legacyLocale: stored.legacyLocale,
        bootstrapped: immediate && isBuiltInLocale(selectedLocale),
        storageAvailable: storage.isAvailable(),
      });
      return state;
    },

    async bootstrap(bootstrapOptions?: BootstrapOptions): Promise<LanguageRuntimeState> {
      const force = Boolean(bootstrapOptions?.force);
      if (bootstrapInFlight && !force) {
        return bootstrapInFlight;
      }
      if (state.bootstrapped && !force) {
        return state;
      }

      const timeoutMs = bootstrapOptions?.timeoutMs ?? defaultTimeoutMs;
      const run = (async () => {
        const stored = resolveStoredLocaleSelection();
        const selectedLocale = stored.selectedLocale ?? browserLanguage();
        const preferenceSource: PreferenceSource = stored.source ?? 'browser';
        const generation = ++selectionGeneration;

        // Built-in (`zh-CN`, `en`), transitional bundled (`zh-TW`, `ru`), and
        // already-registered external locales are immediately ready synchronously.
        // If another coordinated entry already locked an explicit session language
        // (for example `'en'` after active-pack removal in Full Web), preserve
        // that session choice unless `force` is set.
        if (
          isBuiltInLocale(selectedLocale) ||
          isTransitionalBundledLocale(selectedLocale) ||
          hasRegisteredLocaleResource(selectedLocale)
        ) {
          const explicit = !force ? getExplicitCoordinatedLanguage() : null;
          const effectiveLocale =
            explicit && isImmediatelyAvailableLocale(explicit) ? explicit : selectedLocale;
          if (!explicit || force) {
            applyCoordinatorLocale(effectiveLocale);
          }
          setState({
            selectedLocale: effectiveLocale,
            activeLocale: effectiveLocale,
            status: 'ready',
            error: null,
            preferenceSource,
            legacyLocale: stored.legacyLocale,
            bootstrapped: true,
            storageAvailable: storage.isAvailable(),
          });
          // For transitional bundled locales (`zh-TW`, `ru`), perform a bounded
          // fail-soft overlay lookup so an installed external pack survives reload
          // without ever blocking or degrading bundled rendering.
          if (
            isTransitionalBundledLocale(effectiveLocale) &&
            !isBuiltInLocale(effectiveLocale) &&
            !hasRegisteredLocaleResource(effectiveLocale)
          ) {
            await hydrateOptionalBundledOverlay(effectiveLocale, timeoutMs, generation);
          }
          return state;
        }
        // External locale requires bounded IndexedDB load + validation.
        setState({
          selectedLocale,
          activeLocale: 'en',
          status: 'loading',
          error: null,
          preferenceSource,
          legacyLocale: stored.legacyLocale,
          bootstrapped: false,
          storageAvailable: storage.isAvailable(),
        });

        return loadAndActivateExternalPack(selectedLocale, timeoutMs, generation);
      })();

      bootstrapInFlight = run;
      try {
        return await run;
      } finally {
        if (bootstrapInFlight === run) {
          bootstrapInFlight = null;
        }
      }
    },

    refreshInstalledPacks,

    async selectLocale(
      locale: LocaleId,
      selectOptions?: { readonly timeoutMs?: number; readonly persist?: boolean }
    ): Promise<LanguageRuntimeState> {
      const canonical = canonicalizeLocale(locale);
      if (!canonical || isReservedLocaleId(canonical)) {
        return state;
      }

      const persist = selectOptions?.persist !== false;
      if (persist) {
        writeLanguagePreference(canonical);
      }

      const generation = ++selectionGeneration;

      if (isImmediatelyAvailableLocale(canonical)) {
        applyCoordinatorLocale(canonical);
        setState({
          selectedLocale: canonical,
          activeLocale: canonical,
          status: 'ready',
          error: null,
          preferenceSource: persist ? 'preference' : state.preferenceSource,
          bootstrapped: true,
        });
        if (
          isTransitionalBundledLocale(canonical) &&
          !isBuiltInLocale(canonical) &&
          !hasRegisteredLocaleResource(canonical)
        ) {
          await hydrateOptionalBundledOverlay(
            canonical,
            selectOptions?.timeoutMs ?? defaultTimeoutMs,
            generation
          );
        }
        return state;
      }

      setState({
        selectedLocale: canonical,
        activeLocale: 'en',
        status: 'loading',
        error: null,
        preferenceSource: persist ? 'preference' : state.preferenceSource,
      });

      return loadAndActivateExternalPack(
        canonical,
        selectOptions?.timeoutMs ?? defaultTimeoutMs,
        generation
      );
    },

    recordActiveLocale(locale: LocaleId, recordOptions?: { readonly persist?: boolean }): void {
      const canonical = canonicalizeLocale(locale);
      if (!canonical || isReservedLocaleId(canonical)) {
        return;
      }
      if (!isImmediatelyAvailableLocale(canonical)) {
        return;
      }
      selectionGeneration += 1;
      const persist = recordOptions?.persist !== false;
      if (persist) {
        writeLanguagePreference(canonical);
      }
      setState({
        selectedLocale: canonical,
        activeLocale: canonical,
        status: 'ready',
        error: null,
        preferenceSource: persist ? 'preference' : state.preferenceSource,
        bootstrapped: true,
      });
    },

    installPack(input: string | unknown, installOptions: InstallPackOptions): Promise<InstallPackResult> {
      return enqueueMutation(() => installValidatedPack(input, installOptions));
    },

    async installFromRegistry(
      entry: CatalogLanguageEntryV1,
      client: RegistryClient,
      installOptions?: InstallFromRegistryOptions
    ): Promise<InstallFromRegistryResult> {
      if (installOptions?.signal?.aborted) {
        return {
          ok: false,
          code: 'aborted',
          message: 'Registry install was aborted',
        };
      }

      // Fast-path conflict check before downloading over the network.
      const canonical = canonicalizeLocale(entry?.locale);
      if (canonical && storage.isAvailable()) {
        const existingRead = await storage.getPack(canonical);
        const hasExpectedExisting =
          installOptions?.expectedExistingSha256 !== undefined ||
          installOptions?.expectedExistingSource !== undefined;
        if (existingRead.ok && !existingRead.value && hasExpectedExisting) {
          void refreshInstalledPacks();
          return {
            ok: false,
            code: 'precondition_failed',
            locale: canonical,
            message: `Installed language pack "${canonical}" was removed before confirmation; fresh install is required`,
          };
        }
        if (existingRead.ok && existingRead.value) {
          const existing = existingRead.value;
          const sourceChanged = existing.source !== 'community';
          const expectedShaMismatch =
            installOptions?.expectedExistingSha256 !== undefined &&
            existing.sha256 !== installOptions.expectedExistingSha256;
          const expectedSourceMismatch =
            installOptions?.expectedExistingSource !== undefined &&
            existing.source !== installOptions.expectedExistingSource;
          if (
            (sourceChanged && !installOptions?.replaceExisting) ||
            expectedShaMismatch ||
            expectedSourceMismatch
          ) {
            return {
              ok: false,
              code: 'conflict',
              locale: canonical,
              existing: toInstalledPackMeta(existing),
              incomingSource: 'community',
              message:
                expectedShaMismatch || expectedSourceMismatch
                  ? `Installed language pack "${canonical}" changed before confirmation; fresh confirmation is required`
                  : `Locale "${canonical}" is already installed from ${existing.source}; explicit replaceExisting confirmation is required to replace with community`,
            };
          }
        }
      }

      const downloaded = await client.downloadLanguagePack(entry, {
        signal: installOptions?.signal,
        timeoutMs: installOptions?.timeoutMs,
      });
      if (!downloaded.ok) {
        return downloaded;
      }

      if (installOptions?.signal?.aborted) {
        return {
          ok: false,
          code: 'aborted',
          message: 'Registry install was aborted',
        };
      }

      return enqueueMutation(async () => {
        if (installOptions?.signal?.aborted) {
          return {
            ok: false,
            code: 'aborted',
            message: 'Registry install was aborted',
          };
        }
        return installValidatedPack(downloaded.pack, {
          source: 'community',
          replaceExisting: installOptions?.replaceExisting,
          expectedExistingSha256: installOptions?.expectedExistingSha256,
          expectedExistingSource: installOptions?.expectedExistingSource,
          activate: installOptions?.activate,
          sha256: downloaded.sha256,
          sourceRevision: downloaded.sourceRevision,
          version: downloaded.sourceRevision,
          rawByteLength: downloaded.size,
          signal: installOptions?.signal,
        });
      });
    },

    uninstallPack(locale: LocaleId): Promise<UninstallPackResult> {
      return enqueueMutation(async (): Promise<UninstallPackResult> => {
        const canonical = canonicalizeLocale(locale);
        if (!canonical || isReservedLocaleId(canonical)) {
          return {
            ok: false,
            code: 'invalid_locale',
            message: `Invalid locale id "${locale}"`,
          };
        }
        if (isBuiltInLocale(canonical)) {
          return {
            ok: false,
            code: 'builtin_protected',
            message: `Built-in locale "${canonical}" cannot be uninstalled`,
          };
        }

        if (!storage.isAvailable()) {
          setState({ storageAvailable: false });
          return {
            ok: false,
            code: 'storage_unavailable',
            message: 'IndexedDB is unavailable; language pack cannot be uninstalled',
          };
        }
        // Gate the ENTIRE uninstall window (read -> unregister -> delete) for
        // this locale so no hydration starting before OR during uninstall can
        // read the pre-delete record and resurrect it after deletion succeeds.
        activeLocaleMutations.add(canonical);
        bumpLocaleEpoch(canonical);
        try {
          const existingRead = await storage.getPack(canonical);
          const previousLiveBundle = getRegisteredLocaleResource(canonical);
          const hadInMemory = previousLiveBundle !== null;
          if (!existingRead.ok && !existingRead.corrupted && !hadInMemory) {
            if (existingRead.unavailable) {
              setState({ storageAvailable: false });
            }
            return {
              ok: false,
              code: existingRead.unavailable ? 'storage_unavailable' : 'storage_error',
              message: existingRead.error ?? 'Failed to inspect language pack before uninstall',
            };
          }
          const existingRecord = existingRead.ok ? existingRead.value : null;
          const hadRecord = Boolean(existingRecord || existingRead.corrupted);
          const rollbackBundle = previousLiveBundle ?? existingRecord?.translations ?? null;
          const isActiveOrSelected =
            state.activeLocale === canonical ||
            state.selectedLocale === canonical ||
            getCoordinatedLanguage('en') === canonical;

          const isTransitional = isTransitionalBundledLocale(canonical);
          const prevSelected = state.selectedLocale;
          const prevActive = state.activeLocale;
          const prevStatus = state.status;
          const prevError = state.error;

          let fellBackTo: LocaleId | null = null;
          let uninstallGeneration: number | null = null;

          // 1. If removing the currently active non-bundled external pack, switch
          //    safely back to `'en'` BEFORE removing in-memory resources and storage.
          if (isActiveOrSelected && !isTransitional) {
            fellBackTo = 'en';
            uninstallGeneration = ++selectionGeneration;
            applyCoordinatorLocale('en');
            if (state.selectedLocale === canonical) {
              writeLanguagePreference('en');
            }
            setState({
              selectedLocale: state.selectedLocale === canonical ? 'en' : state.selectedLocale,
              activeLocale: 'en',
              status: 'ready',
              error: null,
            });
          }

          // 2. Remove in-memory resources (for transitional locales, coordinator
          //    automatically restores the original bundled catalog).
          if (hadInMemory) {
            internalCoordinatorUpdate = true;
            try {
              unregisterLocaleResources(canonical);
            } finally {
              internalCoordinatorUpdate = false;
            }
          }

          // 3. Delete record from IndexedDB; if deletion fails, restore the
          //    captured live bundle and only revert active selection if no newer
          //    user selection occurred while storage deletion was in flight.
          const deleteResult = await storage.deletePack(canonical);
          if (!deleteResult.ok) {
            const selectionUnchanged =
              uninstallGeneration === null || selectionGeneration === uninstallGeneration;
            if (hadInMemory && rollbackBundle) {
              internalCoordinatorUpdate = true;
              try {
                registerLocaleResources(canonical, rollbackBundle);
                if (fellBackTo && selectionUnchanged) {
                  setCoordinatedLanguage(prevActive);
                }
              } finally {
                internalCoordinatorUpdate = false;
              }
            }
            if (fellBackTo && selectionUnchanged) {
              if (prevSelected === canonical) {
                writeLanguagePreference(prevSelected);
              }
              setState({
                selectedLocale: prevSelected,
                activeLocale: prevActive,
                status: prevStatus,
                error: prevError,
              });
            }
            if (deleteResult.unavailable) {
              setState({ storageAvailable: false });
            }
            return {
              ok: false,
              code: deleteResult.unavailable ? 'storage_unavailable' : 'storage_error',
              message: deleteResult.error ?? 'Failed to remove language pack from IndexedDB',
            };
          }
          setState({
            installedPacks: state.installedPacks.filter((item) => item.locale !== canonical),
            storageAvailable: true,
          });

          return {
            ok: true,
            locale: canonical,
            removed: hadRecord || hadInMemory,
            fellBackTo,
          };
        } finally {
          bumpLocaleEpoch(canonical);
          activeLocaleMutations.delete(canonical);
        }
      });
    },

    dispose(): void {
      unsubscribeCoordinator();
      listeners.clear();
      storage.close?.();
    },
  };
}

/**
 * Process-wide browser Language Pack Runtime singleton.
 * Instantiation performs zero IndexedDB opens and zero network requests.
 */
export const languagePackRuntime: LanguagePackRuntime = createLanguagePackRuntime();
