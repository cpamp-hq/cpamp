import type { i18n as I18nInstance } from 'i18next';
import {
  canonicalizeLocale,
  classifyBundledLocaleAlias,
  isBuiltInLocale,
  isReservedLocaleId,
  type LocaleId,
} from './locale';
import { installDeterministicPluralRules } from './runtime/pluralRules';
export type LocaleResourceTree = Record<string, unknown>;

export interface RegisteredI18nEntry {
  id: string;
  instance: I18nInstance;
  /**
   * Projects a root-shaped translation bundle (matching `locales/en.json`)
   * into the shape this i18next instance expects in its `translation` namespace.
   */
  transformBundle?: (root: LocaleResourceTree) => LocaleResourceTree;
}
const DEFAULT_NS = 'translation';
const FORBIDDEN_LOCALE_KEYS = ['__proto__', 'prototype', 'constructor'] as const;
const instances = new Map<string, RegisteredI18nEntry>();
const cleanupHandlers = new Map<string, () => void>();
const registeredBundles = new Map<string, LocaleResourceTree>();
// Preserves original bundled transitional catalogs (e.g. `zh-TW`, `ru`) per
// instance if an external pack overlays them, so unregister restores them.
const bundledBackups = new Map<string, Map<string, LocaleResourceTree>>();
const listeners = new Set<() => void>();

let coordinatedLanguage: string | null = null;
let syncingLanguage = false;
let coordinatorRevision = 0;

function notifyListeners(): void {
  coordinatorRevision += 1;
  for (const listener of listeners) {
    try {
      listener();
    } catch {
      // Keep coordinator transitions and downstream subscribers isolated from
      // individual listener failures (e.g. storage write errors).
    }
  }
}

function getStoreData(instance: I18nInstance): Record<string, Record<string, LocaleResourceTree>> {
  return instance.store.data as Record<string, Record<string, LocaleResourceTree>>;
}

function emitStoreEvent(
  instance: I18nInstance,
  event: 'added' | 'removed',
  ...args: unknown[]
): void {
  const emitter = instance.store as unknown as {
    emit?: (eventName: string, ...eventArgs: unknown[]) => void;
  };
  emitter.emit?.(event, ...args);
}

function hasOwnLocaleSlot(
  data: Record<string, Record<string, LocaleResourceTree>>,
  locale: string
): boolean {
  return Object.prototype.hasOwnProperty.call(data, locale);
}

function captureBundledBackupIfNeeded(entry: RegisteredI18nEntry, locale: string): void {
  const data = getStoreData(entry.instance);
  const existing = hasOwnLocaleSlot(data, locale) ? data[locale]?.[DEFAULT_NS] : undefined;
  if (!existing) return;
  let perLocale = bundledBackups.get(locale);
  if (!perLocale) {
    perLocale = new Map<string, LocaleResourceTree>();
    bundledBackups.set(locale, perLocale);
  }
  if (!perLocale.has(entry.id)) {
    perLocale.set(entry.id, existing);
  }
}

function writeBundleSilently(
  entry: RegisteredI18nEntry,
  locale: string,
  root: LocaleResourceTree
): LocaleResourceTree {
  const projected = entry.transformBundle ? entry.transformBundle(root) : { ...root };
  const data = getStoreData(entry.instance);
  if (!hasOwnLocaleSlot(data, locale) || !data[locale]) {
    data[locale] = {};
  }
  data[locale][DEFAULT_NS] = projected;
  return projected;
}

function removeBundleSilently(entry: RegisteredI18nEntry, locale: string): boolean {
  const data = getStoreData(entry.instance);
  if (
    !hasOwnLocaleSlot(data, locale) ||
    !data[locale] ||
    !Object.prototype.hasOwnProperty.call(data[locale], DEFAULT_NS)
  ) {
    return false;
  }
  delete data[locale][DEFAULT_NS];
  if (Object.keys(data[locale]).length === 0) {
    delete data[locale];
  }
  return true;
}

function resolveDocumentLanguage(preferredId?: string): string {
  if (coordinatedLanguage && registeredBundles.has(coordinatedLanguage)) {
    return coordinatedLanguage;
  }
  if (syncingLanguage && coordinatedLanguage) {
    return coordinatedLanguage;
  }
  if (preferredId) {
    const preferred = instances.get(preferredId)?.instance;
    if (preferred?.resolvedLanguage) return preferred.resolvedLanguage;
  }
  const consoleInst = instances.get('console')?.instance;
  if (consoleInst?.resolvedLanguage) return consoleInst.resolvedLanguage;
  const fullWebInst = instances.get('fullweb')?.instance;
  if (fullWebInst?.resolvedLanguage) return fullWebInst.resolvedLanguage;
  return 'zh-CN';
}

function applyDocumentLanguage(preferredId?: string): void {
  if (typeof document !== 'undefined' && document.documentElement) {
    document.documentElement.lang = resolveDocumentLanguage(preferredId);
  }
}

function hasExactInstalledBundle(locale: string, instance?: I18nInstance): boolean {
  if (registeredBundles.has(locale)) return true;
  if (instance?.hasResourceBundle(locale, DEFAULT_NS)) return true;
  for (const entry of instances.values()) {
    if (entry.instance.hasResourceBundle(locale, DEFAULT_NS)) return true;
  }
  return false;
}

/**
 * Shared language-tag normalization used identically by lookup overrides and
 * active-language selection:
 * 1. Honor exact installed packs / exact loaded bundles first (e.g. `ja-JP`, `zh-HK`).
 * 2. Normalize built-in Chinese / Russian / English region & script aliases.
 * 3. Leave unknown non-Chinese locales intact so i18next falls back to `en`.
 */
export function normalizeCoordinatedLanguage(
  language: string,
  instance?: I18nInstance
): string {
  const trimmed = language.trim();
  if (!trimmed) {
    return instance?.resolvedLanguage || resolveDocumentLanguage();
  }
  if (hasExactInstalledBundle(trimmed, instance)) {
    return trimmed;
  }
  return classifyBundledLocaleAlias(trimmed) ?? trimmed;
}

function syncInstancesToLanguage(language: string, sourceId?: string): void {
  const normalized = normalizeCoordinatedLanguage(language);
  coordinatedLanguage = normalized;
  syncingLanguage = true;
  try {
    for (const entry of instances.values()) {
      if (entry.instance.language !== normalized) {
        void entry.instance.changeLanguage(normalized);
      }
    }
  } finally {
    syncingLanguage = false;
  }
  applyDocumentLanguage(sourceId);
  notifyListeners();
}

/**
 * Registers an i18next instance with the shared coordinator.
 * Replays any external locale bundles already registered, applies any active
 * session language choice, and keeps `<html lang>` and registered entries
 * synchronized without importing stores or storage.
 */
export function registerI18nInstance(entry: RegisteredI18nEntry): () => void {
  const existingCleanup = cleanupHandlers.get(entry.id);
  if (existingCleanup) {
    existingCleanup();
  }

  installDeterministicPluralRules(entry.instance);
  instances.set(entry.id, entry);

  for (const [locale, bundle] of registeredBundles.entries()) {
    captureBundledBackupIfNeeded(entry, locale);
    writeBundleSilently(entry, locale, bundle);
  }

  if (coordinatedLanguage && entry.instance.language !== coordinatedLanguage) {
    syncingLanguage = true;
    try {
      void entry.instance.changeLanguage(coordinatedLanguage);
    } finally {
      syncingLanguage = false;
    }
  }

  if (entry.id !== 'footer') {
    applyDocumentLanguage(entry.id);
  }

  const onLanguageChanged = (lng: string) => {
    if (syncingLanguage || !lng) return;
    syncInstancesToLanguage(lng, entry.id);
  };
  entry.instance.on('languageChanged', onLanguageChanged);

  const unregister = () => {
    entry.instance.off('languageChanged', onLanguageChanged);
    if (instances.get(entry.id)?.instance === entry.instance) {
      instances.delete(entry.id);
    }
    if (cleanupHandlers.get(entry.id) === unregister) {
      cleanupHandlers.delete(entry.id);
    }
  };
  cleanupHandlers.set(entry.id, unregister);
  return unregister;
}

/**
 * Atomically registers or replaces an external locale's resource tree across
 * all registered i18next instances (replace, not merge) before notifying any
 * synchronous store or React observers.
 */
export function registerLocaleResources(locale: string, translations: LocaleResourceTree): void {
  const trimmed = locale.trim();
  if (!trimmed) {
    throw new Error('Locale id must be non-empty');
  }
  if ((FORBIDDEN_LOCALE_KEYS as readonly string[]).includes(trimmed)) {
    throw new Error(`Forbidden locale id "${trimmed}"`);
  }
  if (isReservedLocaleId(trimmed)) {
    throw new Error(`Reserved locale id "${trimmed}" cannot be registered`);
  }
  const canonical = canonicalizeLocale(trimmed);
  if (!canonical || canonical !== trimmed) {
    throw new Error(`Locale id "${trimmed}" must be a canonical BCP-47 tag`);
  }
  if (isBuiltInLocale(trimmed)) {
    throw new Error(`Built-in locale "${trimmed}" cannot be overwritten by an external pack`);
  }

  const isFirstOverlay = !registeredBundles.has(trimmed);
  registeredBundles.set(trimmed, translations);

  // Phase 1: capture any bundled transitional catalog before first overlay and
  // mutate every registered instance's store before firing any event so no
  // synchronous observer sees a torn intermediate state across entries.
  const applied: Array<{ entry: RegisteredI18nEntry; projected: LocaleResourceTree }> = [];
  for (const entry of instances.values()) {
    if (isFirstOverlay) {
      captureBundledBackupIfNeeded(entry, trimmed);
    }
    applied.push({ entry, projected: writeBundleSilently(entry, trimmed, translations) });
  }

  // Refresh resolvedLanguage on active instances when pack coverage changes
  // (e.g. a Console-only pack replaced by a pack that now covers Full Web).
  if (
    coordinatedLanguage === trimmed ||
    applied.some(({ entry }) => entry.instance.language === trimmed)
  ) {
    syncingLanguage = true;
    try {
      for (const { entry } of applied) {
        if (entry.instance.language === trimmed || coordinatedLanguage === trimmed) {
          void entry.instance.changeLanguage(trimmed);
        }
      }
    } finally {
      syncingLanguage = false;
    }
  }

  // Phase 2: update `<html lang>`, notify store observers, and notify hooks.
  applyDocumentLanguage();
  for (const { entry, projected } of applied) {
    emitStoreEvent(entry.instance, 'added', trimmed, DEFAULT_NS, projected);
  }
  notifyListeners();
}

/**
 * Removes a previously registered external locale resource bundle from all
 * registered i18next instances. Calling this for a built-in or unregistered
 * locale is a no-op; removing an overlay on a bundled transitional catalog
 * (`zh-TW` / `ru`) restores the original bundled catalog instead of deleting it.
 */
export function unregisterLocaleResources(locale: string): void {
  const trimmed = locale.trim();
  if (!registeredBundles.has(trimmed)) {
    return;
  }

  registeredBundles.delete(trimmed);
  const backups = bundledBackups.get(trimmed);
  bundledBackups.delete(trimmed);

  // Phase 1: silently restore any backed-up bundled catalog or delete the
  // external bundle across every registered instance before firing any event.
  const restored: Array<{ entry: RegisteredI18nEntry; bundle: LocaleResourceTree }> = [];
  const removedFrom: RegisteredI18nEntry[] = [];
  for (const entry of instances.values()) {
    const backup = backups?.get(entry.id);
    if (backup) {
      const data = getStoreData(entry.instance);
      if (!hasOwnLocaleSlot(data, trimmed) || !data[trimmed]) data[trimmed] = {};
      data[trimmed][DEFAULT_NS] = backup;
      restored.push({ entry, bundle: backup });
    } else if (removeBundleSilently(entry, trimmed)) {
      removedFrom.push(entry);
    }
  }

  if (restored.length > 0) {
    syncingLanguage = true;
    try {
      for (const { entry } of restored) {
        if (entry.instance.language === trimmed) {
          void entry.instance.changeLanguage(trimmed);
        }
      }
    } finally {
      syncingLanguage = false;
    }
    applyDocumentLanguage();
    for (const { entry, bundle } of restored) {
      emitStoreEvent(entry.instance, 'added', trimmed, DEFAULT_NS, bundle);
    }
    notifyListeners();
    return;
  }

  // Determine active-pack removal from the selected locale only — never from a
  // parent/fallback `resolvedLanguage` (e.g. removing fallback `pt` while
  // `pt-BR` remains installed and selected must preserve `pt-BR`).
  const wasSelected =
    coordinatedLanguage === trimmed ||
    [...instances.values()].some((entry) => entry.instance.language === trimmed);

  // Phase 2: if the removed external pack was selected, lock the coordinated
  // fallback to `en` (so any lazily mounted entry keeps `en` rather than
  // reverting to saved/browser defaults) and update `<html lang>` before
  // transitioning instances. Otherwise refresh any entry whose fallback
  // `resolvedLanguage` pointed at the removed parent pack without altering the
  // still-valid selection.
  if (wasSelected) {
    coordinatedLanguage = 'en';
    syncingLanguage = true;
    applyDocumentLanguage();
    try {
      for (const entry of instances.values()) {
        if (
          entry.instance.language === trimmed ||
          entry.instance.resolvedLanguage === trimmed
        ) {
          void entry.instance.changeLanguage('en');
        }
      }
    } finally {
      syncingLanguage = false;
    }
  } else {
    syncingLanguage = true;
    try {
      for (const entry of instances.values()) {
        if (entry.instance.resolvedLanguage === trimmed && entry.instance.language) {
          void entry.instance.changeLanguage(entry.instance.language);
        }
      }
    } finally {
      syncingLanguage = false;
    }
  }

  applyDocumentLanguage();
  for (const entry of removedFrom) {
    emitStoreEvent(entry.instance, 'removed', trimmed, DEFAULT_NS);
  }
  notifyListeners();
}

export function hasRegisteredLocaleResource(locale: string): boolean {
  return registeredBundles.has(locale.trim());
}

export function getRegisteredLocaleResource(locale: string): LocaleResourceTree | null {
  return registeredBundles.get(locale.trim()) ?? null;
}

export function listRegisteredLocaleResources(): LocaleId[] {
  return [...registeredBundles.keys()];
}

export function setCoordinatedLanguage(language: string): void {
  if (!language || !language.trim()) return;
  syncInstancesToLanguage(language);
}

/**
 * Returns the explicit session language selected via any coordinated entry,
 * or `null` when no entry has switched language yet in this runtime session.
 */
export function getExplicitCoordinatedLanguage(): string | null {
  return coordinatedLanguage;
}

export function isCoordinatorSyncing(): boolean {
  return syncingLanguage;
}

export function getCoordinatedLanguage(fallback = 'zh-CN'): string {
  if (coordinatedLanguage && registeredBundles.has(coordinatedLanguage)) {
    return coordinatedLanguage;
  }
  const consoleInst = instances.get('console')?.instance;
  if (consoleInst?.resolvedLanguage) return consoleInst.resolvedLanguage;
  const fullWebInst = instances.get('fullweb')?.instance;
  if (fullWebInst?.resolvedLanguage) return fullWebInst.resolvedLanguage;
  if (coordinatedLanguage) return coordinatedLanguage;
  return fallback;
}

export function getCoordinatorRevision(): number {
  return coordinatorRevision;
}

export function subscribeCoordinatedLanguage(listener: () => void): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

export function normalizeLookupLanguage(instance: I18nInstance, language: string): string {
  return normalizeCoordinatedLanguage(language, instance);
}

export function translateWithInstance(
  instance: I18nInstance,
  key: string,
  language?: string,
  options?: Record<string, unknown>
): string {
  const lng = language ? normalizeLookupLanguage(instance, language) : undefined;
  return String(
    instance.t(key, {
      ...options,
      ...(lng ? { lng } : {}),
    })
  );
}

/**
 * Translates a shared namespace key from the active registered i18next
 * instance (`console` preferred when mounted, otherwise `fullweb`).
 */
export function translateCoordinated(
  key: string,
  language?: string,
  options?: Record<string, unknown>
): string {
  const instance = instances.get('console')?.instance ?? instances.get('fullweb')?.instance;
  if (!instance) {
    return key;
  }
  return translateWithInstance(instance, key, language, options);
}
