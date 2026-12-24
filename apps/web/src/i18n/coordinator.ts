import type { i18n as I18nInstance } from 'i18next';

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
const TRADITIONAL_CHINESE_TAGS = ['zh-tw', 'zh-hk', 'zh-mo'] as const;

const instances = new Map<string, RegisteredI18nEntry>();
const cleanupHandlers = new Map<string, () => void>();
const registeredBundles = new Map<string, LocaleResourceTree>();
const listeners = new Set<() => void>();

let coordinatedLanguage: string | null = null;
let syncingLanguage = false;
let coordinatorRevision = 0;

function notifyListeners(): void {
  coordinatorRevision += 1;
  for (const listener of listeners) {
    listener();
  }
}

function applyBundleToEntry(
  entry: RegisteredI18nEntry,
  locale: string,
  root: LocaleResourceTree
): void {
  const projected = entry.transformBundle ? entry.transformBundle(root) : root;
  if (entry.instance.hasResourceBundle(locale, DEFAULT_NS)) {
    entry.instance.removeResourceBundle(locale, DEFAULT_NS);
  }
  entry.instance.addResourceBundle(locale, DEFAULT_NS, projected, false, true);
}

function syncOtherInstances(sourceId: string, language: string): void {
  if (syncingLanguage || !language) return;
  coordinatedLanguage = language;
  syncingLanguage = true;
  try {
    for (const [id, entry] of instances.entries()) {
      if (id === sourceId) continue;
      if (entry.instance.language !== language) {
        void entry.instance.changeLanguage(language);
      }
    }
  } finally {
    syncingLanguage = false;
  }
  notifyListeners();
}

/**
 * Registers an i18next instance with the shared coordinator.
 * Replays any external locale bundles already registered and keeps language
 * changes synchronized across entries without importing stores or storage.
 */
export function registerI18nInstance(entry: RegisteredI18nEntry): () => void {
  const existingCleanup = cleanupHandlers.get(entry.id);
  if (existingCleanup) {
    existingCleanup();
  }

  instances.set(entry.id, entry);

  for (const [locale, bundle] of registeredBundles.entries()) {
    applyBundleToEntry(entry, locale, bundle);
  }

  if (coordinatedLanguage && entry.instance.language !== coordinatedLanguage) {
    syncingLanguage = true;
    try {
      void entry.instance.changeLanguage(coordinatedLanguage);
    } finally {
      syncingLanguage = false;
    }
  }

  const onLanguageChanged = (lng: string) => {
    syncOtherInstances(entry.id, lng);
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
 * Atomically registers or replaces a locale's resource tree across all
 * registered i18next instances (replace, not merge) and retains it for any
 * instance that registers lazily later in the session.
 */
export function registerLocaleResources(locale: string, translations: LocaleResourceTree): void {
  registeredBundles.set(locale, translations);
  for (const entry of instances.values()) {
    applyBundleToEntry(entry, locale, translations);
  }
  notifyListeners();
}

/**
 * Removes a previously registered external locale resource bundle from all
 * registered i18next instances.
 */
export function unregisterLocaleResources(locale: string): void {
  registeredBundles.delete(locale);
  if (coordinatedLanguage === locale) {
    coordinatedLanguage = null;
  }
  for (const entry of instances.values()) {
    if (entry.instance.hasResourceBundle(locale, DEFAULT_NS)) {
      entry.instance.removeResourceBundle(locale, DEFAULT_NS);
    }
  }
  notifyListeners();
}

export function listRegisteredLocaleResources(): string[] {
  return [...registeredBundles.keys()];
}

export function setCoordinatedLanguage(language: string): void {
  if (!language) return;
  coordinatedLanguage = language;
  syncingLanguage = true;
  try {
    for (const entry of instances.values()) {
      if (entry.instance.language !== language) {
        void entry.instance.changeLanguage(language);
      }
    }
  } finally {
    syncingLanguage = false;
  }
  notifyListeners();
}

export function getCoordinatedLanguage(fallback = 'zh-CN'): string {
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

/**
 * Normalizes a requested lookup language for an i18next instance while
 * honoring exact external bundles first (e.g. an installed `ja-JP` or `zh-HK`
 * pack) before applying built-in Chinese script aliases.
 */
export function normalizeLookupLanguage(instance: I18nInstance, language: string): string {
  const trimmed = language.trim();
  if (!trimmed) return instance.resolvedLanguage || 'en';
  if (instance.hasResourceBundle(trimmed, DEFAULT_NS)) {
    return trimmed;
  }
  const lower = trimmed.toLowerCase();
  if (
    (TRADITIONAL_CHINESE_TAGS as readonly string[]).includes(lower) ||
    lower.startsWith('zh-hant')
  ) {
    return 'zh-TW';
  }
  if (lower === 'zh' || lower.startsWith('zh-')) {
    return 'zh-CN';
  }
  return trimmed;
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
