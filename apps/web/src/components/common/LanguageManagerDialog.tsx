import {
  useCallback,
  useEffect,
  useId,
  useMemo,
  useRef,
  useState,
  type ChangeEvent,
  type RefObject,
} from 'react';
import { createPortal } from 'react-dom';
import {
  IconArrowUpFromLine,
  IconCheck,
  IconDownload,
  IconInfo,
  IconRefreshCw,
  IconTrash2,
  IconTriangleAlert,
  IconX,
} from '@/components/ui/icons';
import {
  acquireOverlayScrollLock,
  getOverlayFocusableElements,
  isTopmostModal,
  registerOpenModal,
} from '@/components/ui/overlayEscapeStack';
import { formatLocaleNumber } from '@/i18n/intlFormat';
import {
  bundledLocaleNativeName,
  languageManagerText,
  useLanguageManagerLanguage,
  type LanguageManagerKey,
} from '@/i18n/languageManager';
import {
  isBuiltInLocale,
  isTransitionalBundledLocale,
  TRANSITIONAL_BUNDLED_LOCALES,
  type LocaleId,
} from '@/i18n/locale';
import { MESSAGE_CONTRACT_LIMITS } from '@/i18n/messageContract';
import {
  languagePackRuntime,
  type InstallFromRegistryResult,
  type LanguagePackRuntime,
} from '@/i18n/runtime/manager';
import {
  createRegistryClient,
  type FetchCatalogResult,
  type RegistryClient,
} from '@/i18n/runtime/registryClient';
import type {
  CatalogLanguageEntryV1,
  InstalledLanguagePackMeta,
  LanguagePackSource,
  RegistryCatalogV1,
} from '@/i18n/runtime/types';
import {
  isRuntimeDegraded,
  resolveEffectiveActiveLocale,
  useLanguageRuntime,
} from '@/i18n/runtime/useLanguageRuntime';
import styles from './LanguageManagerDialog.module.scss';

export interface LanguageManagerDialogProps {
  open: boolean;
  onClose: () => void;
  onMounted?: () => void;
  returnFocusRef?: RefObject<HTMLElement | null>;
  runtime?: LanguagePackRuntime;
  registryClient?: RegistryClient;
}
type FeedbackState =
  | {
      readonly tone: 'success' | 'danger' | 'info' | 'warning';
      readonly text: string;
    }
  | null;

type CustomImportErrorState = {
  readonly summary: string;
  readonly reasons: readonly string[];
  readonly details: readonly string[];
  readonly overflowCount: number;
} | null;

type PendingConflict =
  | {
      readonly kind: 'community';
      readonly locale: LocaleId;
      readonly existing: InstalledLanguagePackMeta;
      readonly incomingSource: LanguagePackSource;
      readonly entry: CatalogLanguageEntryV1;
      readonly staleRefreshed?: boolean;
    }
  | {
      readonly kind: 'custom';
      readonly locale: LocaleId;
      readonly existing: InstalledLanguagePackMeta;
      readonly incomingSource: LanguagePackSource;
      readonly rawText: string;
      readonly rawByteLength: number;
      readonly activate: boolean;
      readonly staleRefreshed?: boolean;
    };
type LocaleBusyKind = 'installing' | 'updating' | 'removing';

const MAX_DISPLAYED_VALIDATION_ERRORS = 6;

function formatBytes(bytes: number, locale: LocaleId): string {
  if (!Number.isFinite(bytes) || bytes < 0) return '0 B';
  if (bytes < 1024) return `${formatLocaleNumber(bytes, locale)} B`;
  const kb = bytes / 1024;
  if (kb < 1024) {
    return `${formatLocaleNumber(kb, locale, { maximumFractionDigits: 1 })} KB`;
  }
  const mb = kb / 1024;
  return `${formatLocaleNumber(mb, locale, { maximumFractionDigits: 2 })} MB`;
}

function formatCoveragePercent(coverage: number, locale: LocaleId): string {
  const clamped = Number.isFinite(coverage) ? Math.max(0, Math.min(1, coverage)) : 0;
  return formatLocaleNumber(Math.round(clamped * 100), locale);
}

function shortRevision(revision: string | null | undefined): string {
  if (!revision) return '';
  if (revision.startsWith('sha256:')) {
    return revision.slice(7, 15);
  }
  return revision.length > 12 ? revision.slice(0, 12) : revision;
}

function sourceLabel(source: LanguagePackSource, language: LocaleId): string {
  return languageManagerText(
    source === 'community' ? 'source_community' : 'source_custom',
    undefined,
    language
  );
}

function formatCatalogFailure(
  result: Extract<FetchCatalogResult, { readonly ok: false }>,
  language: LocaleId
): string {
  switch (result.code) {
    case 'timeout':
      return languageManagerText('catalog_error_timeout', undefined, language);
    case 'network_error':
    case 'cross_origin_response':
      return languageManagerText('catalog_error_network', undefined, language);
    case 'http_error':
      return languageManagerText(
        'catalog_error_http',
        { status: result.status ?? 0 },
        language
      );
    case 'size_exceeded':
      return languageManagerText('catalog_error_size', undefined, language);
    case 'invalid_json':
    case 'invalid_catalog':
      return languageManagerText('catalog_error_invalid', undefined, language);
    default:
      return languageManagerText(
        'catalog_error_generic',
        { detail: result.message },
        language
      );
  }
}

function formatRegistryInstallFailure(
  result: Extract<InstallFromRegistryResult, { readonly ok: false }>,
  language: LocaleId
): string {
  switch (result.code) {
    case 'sha256_mismatch':
      return languageManagerText('registry_error_sha256_mismatch', undefined, language);
    case 'sha256_unavailable':
      return languageManagerText('registry_error_sha256_unavailable', undefined, language);
    case 'size_exceeded':
      return languageManagerText('registry_error_size_exceeded', undefined, language);
    case 'size_mismatch':
      return languageManagerText('registry_error_size_mismatch', undefined, language);
    case 'timeout':
      return languageManagerText('registry_error_timeout', undefined, language);
    case 'network_error':
    case 'cross_origin_response':
    case 'invalid_artifact_url':
    case 'invalid_base_url':
      return languageManagerText('registry_error_network', undefined, language);
    case 'http_error':
      return languageManagerText(
        'registry_error_http',
        { status: result.status ?? 0 },
        language
      );
    case 'invalid_json':
    case 'invalid_utf8':
      return languageManagerText('registry_error_invalid_json', undefined, language);
    case 'validation_failed':
      return result.errors?.[0]
        ? `${languageManagerText('registry_error_validation', undefined, language)} (${result.errors[0]})`
        : languageManagerText('registry_error_validation', undefined, language);
    case 'storage_unavailable':
      return languageManagerText('registry_error_storage_unavailable', undefined, language);
    case 'storage_error':
      return result.quotaExceeded
        ? languageManagerText('registry_error_storage_quota', undefined, language)
        : result.message;
    default:
      return result.message;
  }
}

function classifyValidationErrors(
  errors: readonly string[],
  language: LocaleId
): NonNullable<CustomImportErrorState> {
  const reasonKeys = new Set<LanguageManagerKey>();
  let jsonDetail: string | null = null;

  for (const err of errors) {
    const lower = err.toLowerCase();
    if (lower.includes('invalid json') || lower.includes('json is malformed')) {
      jsonDetail = err.replace(/^(?:invalid json|language pack json is malformed):\s*/i, '');
    }
    if (lower.includes('built-in locale')) {
      reasonKeys.add('error_reason_builtin_protected');
    }
    if (lower.includes('schemaversion') || lower.includes('messagecontractversion')) {
      reasonKeys.add('error_reason_schema_version');
    }
    if (lower.includes('interpolation mismatch')) {
      reasonKeys.add('error_reason_placeholder');
    }
    if (lower.includes('rich component') || lower.includes('rich tag')) {
      reasonKeys.add('error_reason_rich_tag');
    }
    if (lower.includes('dangerous key')) {
      reasonKeys.add('error_reason_dangerous_key');
    }
  }

  if (jsonDetail !== null && errors.length === 1) {
    return {
      summary: languageManagerText('custom_import_invalid_json', { detail: jsonDetail }, language),
      reasons: [],
      details: [],
      overflowCount: 0,
    };
  }

  const reasons = [...reasonKeys].map((key) => languageManagerText(key, undefined, language));
  const displayed = errors.slice(0, MAX_DISPLAYED_VALIDATION_ERRORS);
  return {
    summary: languageManagerText(
      'custom_import_validation_summary',
      { count: errors.length },
      language
    ),
    reasons,
    details: displayed,
    overflowCount: Math.max(0, errors.length - displayed.length),
  };
}

type ReadFileResult =
  | { readonly ok: true; readonly text: string; readonly byteLength: number }
  | { readonly ok: false; readonly reason: 'invalid_utf8' | 'read_error' };

async function readFileAsStrictUtf8(file: File): Promise<ReadFileResult> {
  let bytes: Uint8Array | null = null;
  try {
    if (typeof file.arrayBuffer === 'function') {
      bytes = new Uint8Array(await file.arrayBuffer());
    } else if (typeof FileReader !== 'undefined') {
      bytes = await new Promise<Uint8Array>((resolve, reject) => {
        const reader = new FileReader();
        reader.onload = () => {
          if (reader.result instanceof ArrayBuffer) {
            resolve(new Uint8Array(reader.result));
          } else {
            reject(new Error('FileReader did not return ArrayBuffer'));
          }
        };
        reader.onerror = () => reject(reader.error ?? new Error('File read failed'));
        reader.readAsArrayBuffer(file);
      });
    } else if (typeof file.text === 'function') {
      const text = await file.text();
      return { ok: true, text, byteLength: Math.max(file.size, new TextEncoder().encode(text).byteLength) };
    }
  } catch {
    return { ok: false, reason: 'read_error' };
  }

  if (!bytes) {
    return { ok: false, reason: 'read_error' };
  }

  try {
    const text = new TextDecoder('utf-8', { fatal: true }).decode(bytes);
    return { ok: true, text, byteLength: Math.max(file.size, bytes.byteLength) };
  } catch {
    return { ok: false, reason: 'invalid_utf8' };
  }
}

export function LanguageManagerDialog({
  open,
  onClose,
  onMounted,
  returnFocusRef,
  runtime = languagePackRuntime,
  registryClient,
}: LanguageManagerDialogProps) {
  const titleId = useId();
  const conflictTitleId = useId();
  const language = useLanguageManagerLanguage();
  const runtimeState = useLanguageRuntime(runtime);
  const effectiveActiveLocale = resolveEffectiveActiveLocale(
    runtimeState,
    language,
    runtime === languagePackRuntime
  );
  const client = useMemo(
    () => registryClient ?? createRegistryClient(),
    [registryClient]
  );

  const dialogRef = useRef<HTMLDivElement | null>(null);
  const closeButtonRef = useRef<HTMLButtonElement | null>(null);
  const conflictCancelRef = useRef<HTMLButtonElement | null>(null);
  const fileInputRef = useRef<HTMLInputElement | null>(null);
  const onCloseRef = useRef(onClose);
  const mountedRef = useRef(true);
  const catalogAbortRef = useRef<AbortController | null>(null);
  const catalogRequestIdRef = useRef(0);
  const inFlightDownloadsRef = useRef<Map<LocaleId, AbortController>>(new Map());
  const customImportAbortRef = useRef<AbortController | null>(null);
  const importingCustomRef = useRef(false);
  const pendingConflictRef = useRef<PendingConflict | null>(null);

  const [catalog, setCatalog] = useState<RegistryCatalogV1 | null>(null);
  const [catalogLoading, setCatalogLoading] = useState(false);
  const [catalogError, setCatalogError] = useState<string | null>(null);
  const [busyLocales, setBusyLocales] = useState<Record<string, LocaleBusyKind>>({});
  const [importingCustom, setImportingCustom] = useState(false);
  const [activateOnImport, setActivateOnImport] = useState(true);
  const [customImportError, setCustomImportError] = useState<CustomImportErrorState>(null);
  const [feedback, setFeedback] = useState<FeedbackState>(null);
  const [pendingConflict, setPendingConflict] = useState<PendingConflict | null>(null);

  useEffect(() => {
    onCloseRef.current = onClose;
  }, [onClose]);

  useEffect(() => {
    pendingConflictRef.current = pendingConflict;
    if (pendingConflict) {
      conflictCancelRef.current?.focus();
    }
  }, [pendingConflict]);

  useEffect(() => {
    if (open) {
      onMounted?.();
    }
  }, [onMounted, open]);

  useEffect(() => {
    mountedRef.current = true;
    const downloads = inFlightDownloadsRef.current;
    return () => {
      mountedRef.current = false;
      catalogAbortRef.current?.abort();
      catalogAbortRef.current = null;
      customImportAbortRef.current?.abort();
      customImportAbortRef.current = null;
      for (const controller of downloads.values()) {
        controller.abort();
      }
      downloads.clear();
    };
  }, []);

  const fetchCommunityCatalog = useCallback(async () => {
    catalogAbortRef.current?.abort();
    const controller = new AbortController();
    catalogAbortRef.current = controller;
    const requestId = ++catalogRequestIdRef.current;

    setCatalogLoading(true);
    setCatalogError(null);

    const result = await client.fetchCatalog({ signal: controller.signal });
    if (
      !mountedRef.current ||
      requestId !== catalogRequestIdRef.current ||
      controller.signal.aborted
    ) {
      return;
    }

    setCatalogLoading(false);
    if (result.ok) {
      setCatalog(result.catalog);
      setCatalogError(null);
      return;
    }
    if (result.code === 'aborted') {
      return;
    }
    setCatalogError(formatCatalogFailure(result, language));
  }, [client, language]);

  // Keep a stable ref to the latest catalog fetcher so opening the dialog runs
  // on-demand sync exactly once per open without re-fetching when active language
  // changes inside the open dialog.
  const fetchCatalogRef = useRef(fetchCommunityCatalog);
  useEffect(() => {
    fetchCatalogRef.current = fetchCommunityCatalog;
  }, [fetchCommunityCatalog]);

  useEffect(() => {
    if (!open) {
      catalogAbortRef.current?.abort();
      catalogAbortRef.current = null;
      customImportAbortRef.current?.abort();
      customImportAbortRef.current = null;
      importingCustomRef.current = false;
      for (const controller of inFlightDownloadsRef.current.values()) {
        controller.abort();
      }
      inFlightDownloadsRef.current.clear();
      setBusyLocales({});
      setImportingCustom(false);
      setPendingConflict(null);
      return;
    }

    void runtime.refreshInstalledPacks();
    void fetchCatalogRef.current();
  }, [open, runtime]);

  useEffect(() => {
    if (!open || typeof document === 'undefined') return;
    const fallbackOnClose = returnFocusRef?.current ?? null;
    const previouslyFocused =
      typeof HTMLElement !== 'undefined' && document.activeElement instanceof HTMLElement
        ? document.activeElement
        : null;
    const unregister = registerOpenModal();
    const releaseScrollLock = acquireOverlayScrollLock('modal');
    closeButtonRef.current?.focus();

    const handleKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape' && isTopmostModal(unregister.token)) {
        event.preventDefault();
        event.stopPropagation();
        if (pendingConflictRef.current) {
          setPendingConflict(null);
          closeButtonRef.current?.focus();
          return;
        }
        onCloseRef.current();
        return;
      }
      if (event.key !== 'Tab' || !isTopmostModal(unregister.token)) return;
      const focusable = getOverlayFocusableElements(dialogRef.current);
      if (focusable.length === 0) {
        event.preventDefault();
        dialogRef.current?.focus();
        return;
      }
      const first = focusable[0];
      const last = focusable[focusable.length - 1];
      const active = document.activeElement as HTMLElement | null;
      const isInsideDialog =
        active !== null &&
        (active === dialogRef.current ||
          focusable.includes(active) ||
          Boolean(
            typeof dialogRef.current?.contains === 'function' && dialogRef.current.contains(active)
          ));

      if (event.shiftKey) {
        if (!isInsideDialog || active === first || active === dialogRef.current) {
          event.preventDefault();
          last.focus();
        }
        return;
      }

      if (!isInsideDialog || active === last) {
        event.preventDefault();
        first.focus();
      }
    };

    if (typeof document.addEventListener === 'function') {
      document.addEventListener('keydown', handleKeyDown, true);
    }
    return () => {
      if (typeof document.removeEventListener === 'function') {
        document.removeEventListener('keydown', handleKeyDown, true);
      }
      releaseScrollLock();
      unregister();
      const fallback = fallbackOnClose;
      const restoreTarget =
        previouslyFocused &&
        previouslyFocused.isConnected !== false &&
        previouslyFocused !== document.body
          ? previouslyFocused
          : fallback && fallback.isConnected !== false && fallback !== document.body
            ? fallback
            : null;
      restoreTarget?.focus();
    };
  }, [open, returnFocusRef]);

  const installedByLocale = useMemo(() => {
    const map = new Map<LocaleId, InstalledLanguagePackMeta>();
    for (const pack of runtimeState.installedPacks) {
      map.set(pack.locale, pack);
    }
    return map;
  }, [runtimeState.installedPacks]);

  const degraded = isRuntimeDegraded(runtimeState);

  const matchingDegradedCatalogEntry = useMemo(() => {
    if (!degraded || !catalog) return null;
    return catalog.languages.find((entry) => entry.locale === runtimeState.selectedLocale) ?? null;
  }, [catalog, degraded, runtimeState.selectedLocale]);

  const setLocaleBusy = useCallback((locale: LocaleId, kind: LocaleBusyKind | null) => {
    setBusyLocales((prev) => {
      if (kind === null) {
        if (!Object.prototype.hasOwnProperty.call(prev, locale)) return prev;
        const next = { ...prev };
        delete next[locale];
        return next;
      }
      return { ...prev, [locale]: kind };
    });
  }, []);

  const handleActivateLocale = useCallback(
    async (locale: LocaleId, displayName: string) => {
      setFeedback(null);
      const next = await runtime.selectLocale(locale, { persist: true });
      if (!mountedRef.current) return;
      if (next.activeLocale === locale && next.status === 'ready') {
        setFeedback({
          tone: 'success',
          text: languageManagerText('feedback_activated', { name: displayName }, locale),
        });
      }
    },
    [runtime]
  );

  const handleUninstallPack = useCallback(
    async (pack: InstalledLanguagePackMeta) => {
      if (busyLocales[pack.locale]) return;
      setFeedback(null);
      setLocaleBusy(pack.locale, 'removing');
      try {
        const result = await runtime.uninstallPack(pack.locale);
        if (!mountedRef.current) return;
        if (result.ok) {
          const nextLang = result.fellBackTo ?? language;
          if (result.fellBackTo) {
            const fallbackLabel = isTransitionalBundledLocale(result.fellBackTo)
              ? bundledLocaleNativeName(result.fellBackTo)
              : result.fellBackTo;
            setFeedback({
              tone: 'info',
              text: languageManagerText(
                'feedback_removed_fallback',
                { name: pack.nativeName, fallback: fallbackLabel },
                nextLang
              ),
            });
          } else {
            setFeedback({
              tone: 'success',
              text: languageManagerText('feedback_removed', { name: pack.nativeName }, nextLang),
            });
          }
        } else {
          setFeedback({
            tone: 'danger',
            text: languageManagerText(
              'feedback_remove_failed',
              { detail: result.message },
              language
            ),
          });
        }
      } finally {
        if (mountedRef.current) {
          setLocaleBusy(pack.locale, null);
        }
      }
    },
    [busyLocales, language, runtime, setLocaleBusy]
  );

  // If an in-flight download or another tab mutates the installed pack while a
  // replacement confirmation is open, refresh the shown record immediately so
  // confirmation can never silently apply to an unseen newer version.
  useEffect(() => {
    setPendingConflict((current) => {
      if (!current) return null;
      const latest = installedByLocale.get(current.locale);
      if (!latest) return null;
      if (
        latest.sha256 === current.existing.sha256 &&
        latest.source === current.existing.source
      ) {
        return current;
      }
      return {
        ...current,
        existing: latest,
        staleRefreshed: true,
      };
    });
  }, [installedByLocale]);

  const handleInstallCommunity = useCallback(
    async (
      entry: CatalogLanguageEntryV1,
      options?: {
        readonly replaceExisting?: boolean;
        readonly expectedExistingSha256?: string;
        readonly expectedExistingSource?: LanguagePackSource;
      }
    ) => {
      if (busyLocales[entry.locale] || inFlightDownloadsRef.current.has(entry.locale)) {
        return;
      }
      const existing = installedByLocale.get(entry.locale);
      const isUpdate = Boolean(existing && existing.source === 'community');

      setFeedback(null);
      setPendingConflict(null);
      const controller = new AbortController();
      inFlightDownloadsRef.current.set(entry.locale, controller);
      setLocaleBusy(entry.locale, isUpdate ? 'updating' : 'installing');

      try {
        // Never snapshot `activate: true`: `manager.ts` checks
        // `state.selectedLocale === canonical` at commit time, so a newer
        // explicit language switch while downloading always wins, while an
        // unchanged degraded or active selection restores automatically.
        const result = await runtime.installFromRegistry(entry, client, {
          replaceExisting: options?.replaceExisting,
          expectedExistingSha256: options?.expectedExistingSha256,
          expectedExistingSource: options?.expectedExistingSource,
          activate: false,
          signal: controller.signal,
        });
        if (!mountedRef.current) return;

        if (result.ok) {
          const targetLang = result.activated ? result.record.locale : language;
          setFeedback({
            tone: 'success',
            text: languageManagerText(
              isUpdate ? 'feedback_updated' : 'feedback_installed',
              { name: result.record.nativeName, locale: result.record.locale },
              targetLang
            ),
          });
          return;
        }

        if (result.code === 'aborted') {
          setFeedback({
            tone: 'info',
            text: languageManagerText(
              'feedback_install_aborted',
              { locale: entry.locale },
              language
            ),
          });
          return;
        }

        if (result.code === 'conflict') {
          setPendingConflict({
            kind: 'community',
            locale: result.locale,
            existing: result.existing,
            incomingSource: result.incomingSource,
            entry,
            staleRefreshed: Boolean(options?.replaceExisting),
          });
          return;
        }

        if (result.code === 'precondition_failed') {
          setFeedback({
            tone: 'warning',
            text: languageManagerText(
              'conflict_removed_before_confirm',
              { locale: result.locale },
              language
            ),
          });
          return;
        }
        setFeedback({
          tone: 'danger',
          text: languageManagerText(
            'feedback_install_failed',
            {
              locale: entry.locale,
              detail: formatRegistryInstallFailure(result, language),
            },
            language
          ),
        });
      } finally {
        inFlightDownloadsRef.current.delete(entry.locale);
        if (mountedRef.current) {
          setLocaleBusy(entry.locale, null);
        }
      }
    },
    [busyLocales, client, installedByLocale, language, runtime, setLocaleBusy]
  );

  const handleCancelDownload = useCallback((locale: LocaleId) => {
    inFlightDownloadsRef.current.get(locale)?.abort();
  }, []);

  const handleImportCustomText = useCallback(
    async (
      rawText: string,
      rawByteLength: number,
      options?: {
        readonly replaceExisting?: boolean;
        readonly expectedExistingSha256?: string;
        readonly expectedExistingSource?: LanguagePackSource;
        readonly activate?: boolean;
        readonly alreadyLocked?: boolean;
      }
    ) => {
      if (!options?.alreadyLocked) {
        if (importingCustomRef.current) return;
        importingCustomRef.current = true;
        setImportingCustom(true);
      }
      const activate = options?.activate ?? activateOnImport;
      setCustomImportError(null);
      setFeedback(null);
      setPendingConflict(null);

      customImportAbortRef.current?.abort();
      const controller = new AbortController();
      customImportAbortRef.current = controller;

      try {
        const result = await runtime.installPack(rawText, {
          source: 'custom',
          replaceExisting: options?.replaceExisting,
          expectedExistingSha256: options?.expectedExistingSha256,
          expectedExistingSource: options?.expectedExistingSource,
          activate,
          rawByteLength,
          signal: controller.signal,
        });
        if (!mountedRef.current || controller.signal.aborted) return;

        if (result.ok) {
          const targetLang = result.activated ? result.record.locale : language;
          setCustomImportError(null);
          setFeedback({
            tone: 'success',
            text: languageManagerText(
              'custom_import_success',
              { name: result.record.nativeName, locale: result.record.locale },
              targetLang
            ),
          });
          return;
        }

        if (result.code === 'aborted') {
          return;
        }

        if (result.code === 'conflict') {
          setPendingConflict({
            kind: 'custom',
            locale: result.locale,
            existing: result.existing,
            incomingSource: result.incomingSource,
            rawText,
            rawByteLength,
            activate,
            staleRefreshed: Boolean(options?.replaceExisting),
          });
          return;
        }

        if (result.code === 'precondition_failed') {
          setFeedback({
            tone: 'warning',
            text: languageManagerText(
              'conflict_removed_before_confirm',
              { locale: result.locale },
              language
            ),
          });
          return;
        }
        if (result.code === 'validation_failed') {
          setCustomImportError(classifyValidationErrors(result.errors, language));
          return;
        }

        const storageDetail =
          result.code === 'storage_unavailable'
            ? languageManagerText('registry_error_storage_unavailable', undefined, language)
            : result.code === 'storage_error' && result.quotaExceeded
              ? languageManagerText('registry_error_storage_quota', undefined, language)
              : result.message;
        setCustomImportError({
          summary: storageDetail,
          reasons: [],
          details: [],
          overflowCount: 0,
        });
      } finally {
        if (customImportAbortRef.current === controller) {
          customImportAbortRef.current = null;
        }
        importingCustomRef.current = false;
        if (mountedRef.current) {
          setImportingCustom(false);
        }
      }
    },
    [activateOnImport, language, runtime]
  );

  const handleCustomFileChange = useCallback(
    async (event: ChangeEvent<HTMLInputElement>) => {
      const file = event.target.files?.[0];
      event.target.value = '';
      if (!file || importingCustomRef.current) return;

      importingCustomRef.current = true;
      setImportingCustom(true);
      setCustomImportError(null);
      setFeedback(null);

      if (file.size > MESSAGE_CONTRACT_LIMITS.maxPackBytes) {
        importingCustomRef.current = false;
        setImportingCustom(false);
        setCustomImportError({
          summary: languageManagerText(
            'custom_import_too_large',
            {
              size: formatBytes(file.size, language),
              limit: formatBytes(MESSAGE_CONTRACT_LIMITS.maxPackBytes, language),
            },
            language
          ),
          reasons: [],
          details: [],
          overflowCount: 0,
        });
        return;
      }

      const readResult = await readFileAsStrictUtf8(file);
      if (!mountedRef.current || !open) {
        importingCustomRef.current = false;
        return;
      }
      if (!readResult.ok) {
        importingCustomRef.current = false;
        setImportingCustom(false);
        setCustomImportError({
          summary: languageManagerText(
            readResult.reason === 'invalid_utf8'
              ? 'custom_import_invalid_utf8'
              : 'custom_import_read_error',
            undefined,
            language
          ),
          reasons: [],
          details: [],
          overflowCount: 0,
        });
        return;
      }

      if (readResult.byteLength > MESSAGE_CONTRACT_LIMITS.maxPackBytes) {
        importingCustomRef.current = false;
        setImportingCustom(false);
        setCustomImportError({
          summary: languageManagerText(
            'custom_import_too_large',
            {
              size: formatBytes(readResult.byteLength, language),
              limit: formatBytes(MESSAGE_CONTRACT_LIMITS.maxPackBytes, language),
            },
            language
          ),
          reasons: [],
          details: [],
          overflowCount: 0,
        });
        return;
      }

      await handleImportCustomText(readResult.text, readResult.byteLength, {
        activate: activateOnImport,
        alreadyLocked: true,
      });
    },
    [activateOnImport, handleImportCustomText, language, open]
  );

  const handleConfirmConflict = useCallback(() => {
    if (!pendingConflict) return;
    const conflict = pendingConflict;
    setPendingConflict(null);
    if (conflict.kind === 'community') {
      void handleInstallCommunity(conflict.entry, {
        replaceExisting: true,
        expectedExistingSha256: conflict.existing.sha256,
        expectedExistingSource: conflict.existing.source,
      });
    } else {
      void handleImportCustomText(conflict.rawText, conflict.rawByteLength, {
        replaceExisting: true,
        expectedExistingSha256: conflict.existing.sha256,
        expectedExistingSource: conflict.existing.source,
        activate: conflict.activate,
      });
    }
  }, [handleImportCustomText, handleInstallCommunity, pendingConflict]);

  if (!open || typeof document === 'undefined') return null;

  const closeLabel = languageManagerText('close', undefined, language);
  const maxMb = formatLocaleNumber(
    MESSAGE_CONTRACT_LIMITS.maxPackBytes / (1024 * 1024),
    language,
    { maximumFractionDigits: 1 }
  );

  const extraInstalledPacks = runtimeState.installedPacks.filter(
    (pack) => !isTransitionalBundledLocale(pack.locale)
  );

  const degradedReasonKey: LanguageManagerKey =
    runtimeState.status === 'timeout'
      ? 'degraded_reason_timeout'
      : runtimeState.status === 'load_failed'
        ? 'degraded_reason_load_failed'
        : 'degraded_reason_missing_pack';

  const activeLocaleLabel = isTransitionalBundledLocale(effectiveActiveLocale)
    ? bundledLocaleNativeName(effectiveActiveLocale)
    : installedByLocale.get(effectiveActiveLocale)?.nativeName ?? effectiveActiveLocale;

  return createPortal(
    <div className={styles.layer}>
      <button
        type="button"
        className={styles.backdrop}
        aria-label={closeLabel}
        tabIndex={-1}
        data-testid="language-manager-backdrop"
        onClick={onClose}
      />
      <div
        ref={dialogRef}
        className={styles.dialog}
        role="dialog"
        aria-modal="true"
        aria-labelledby={titleId}
        tabIndex={-1}
        data-testid="language-manager-dialog"
      >
        <header className={styles.header}>
          <div className={styles.headerText}>
            <h2 id={titleId}>{languageManagerText('dialog_title', undefined, language)}</h2>
            <p>{languageManagerText('dialog_subtitle', undefined, language)}</p>
          </div>
          <button
            ref={closeButtonRef}
            type="button"
            className={styles.close}
            aria-label={closeLabel}
            title={closeLabel}
            data-testid="language-manager-close"
            onClick={onClose}
          >
            <IconX size={16} />
          </button>
        </header>

        <div className={styles.body}>
          {degraded && (
            <div
              className={`${styles.banner} ${styles.bannerWarning}`}
              role="alert"
              data-testid="language-manager-degraded-banner"
            >
              <div className={styles.bannerHeader}>
                <IconTriangleAlert size={16} className={styles.bannerIconWarning} />
                <div>
                  <div className={styles.bannerTitle}>
                    {languageManagerText('degraded_title', undefined, language)}
                  </div>
                  <p className={styles.bannerDesc}>
                    {languageManagerText(
                      degradedReasonKey,
                      {
                        selected: runtimeState.selectedLocale,
                        active: activeLocaleLabel,
                      },
                      language
                    )}
                  </p>
                  {runtimeState.error && (
                    <p className={styles.bannerDetail}>{runtimeState.error}</p>
                  )}
                </div>
              </div>
              <div className={styles.bannerActions}>
                {matchingDegradedCatalogEntry && (
                  <button
                    type="button"
                    className={`${styles.btn} ${styles.btnCompact} ${styles.btnPrimary}`}
                    data-testid="degraded-reinstall-btn"
                    disabled={Boolean(busyLocales[matchingDegradedCatalogEntry.locale])}
                    onClick={() => void handleInstallCommunity(matchingDegradedCatalogEntry)}
                  >
                    <IconDownload size={14} />
                    <span>
                      {languageManagerText(
                        'degraded_action_reinstall',
                        { locale: matchingDegradedCatalogEntry.locale },
                        language
                      )}
                    </span>
                  </button>
                )}
                {(runtimeState.status === 'timeout' || runtimeState.status === 'load_failed') && (
                  <button
                    type="button"
                    className={`${styles.btn} ${styles.btnCompact}`}
                    data-testid="degraded-retry-btn"
                    onClick={() =>
                      void handleActivateLocale(
                        runtimeState.selectedLocale,
                        runtimeState.selectedLocale
                      )
                    }
                  >
                    <IconRefreshCw size={14} />
                    <span>
                      {languageManagerText('degraded_action_retry_load', undefined, language)}
                    </span>
                  </button>
                )}
                <button
                  type="button"
                  className={`${styles.btn} ${styles.btnCompact}`}
                  data-testid="degraded-switch-builtin-btn"
                  onClick={() =>
                    void handleActivateLocale('en', bundledLocaleNativeName('en'))
                  }
                >
                  <span>
                    {languageManagerText(
                      'degraded_action_switch_builtin',
                      { locale: bundledLocaleNativeName('en') },
                      language
                    )}
                  </span>
                </button>
              </div>
            </div>
          )}

          {!runtimeState.storageAvailable && (
            <div
              className={`${styles.banner} ${styles.bannerWarning}`}
              role="status"
              data-testid="language-manager-storage-unavailable"
            >
              <div className={styles.bannerHeader}>
                <IconTriangleAlert size={16} className={styles.bannerIconWarning} />
                <span>
                  {languageManagerText('storage_unavailable_notice', undefined, language)}
                </span>
              </div>
            </div>
          )}

          {pendingConflict && (
            <div
              className={styles.conflictCard}
              role="alertdialog"
              aria-labelledby={conflictTitleId}
              data-testid="language-manager-conflict-panel"
            >
              <div className={styles.bannerHeader}>
                <IconTriangleAlert size={16} className={styles.bannerIconWarning} />
                <div>
                  <div id={conflictTitleId} className={styles.bannerTitle}>
                    {languageManagerText(
                      'conflict_title',
                      { locale: pendingConflict.locale },
                      language
                    )}
                  </div>
                  <p className={styles.bannerDesc}>
                    {languageManagerText(
                      'conflict_body',
                      {
                        locale: pendingConflict.locale,
                        existingName: pendingConflict.existing.nativeName,
                        existingSource: sourceLabel(pendingConflict.existing.source, language),
                        incomingSource: sourceLabel(pendingConflict.incomingSource, language),
                      },
                      language
                    )}
                  </p>
                  {pendingConflict.staleRefreshed && (
                    <p
                      className={styles.bannerDesc}
                      data-testid="language-manager-conflict-stale-notice"
                    >
                      {languageManagerText(
                        'conflict_stale_refreshed',
                        { locale: pendingConflict.locale },
                        language
                      )}
                    </p>
                  )}
                </div>
              </div>
              <div className={styles.bannerActions}>
                <button
                  type="button"
                  className={`${styles.btn} ${styles.btnCompact} ${styles.btnDangerSolid}`}
                  data-testid="language-manager-confirm-replace"
                  onClick={handleConfirmConflict}
                >
                  {languageManagerText('conflict_confirm', undefined, language)}
                </button>
                <button
                  ref={conflictCancelRef}
                  type="button"
                  className={`${styles.btn} ${styles.btnCompact}`}
                  data-testid="language-manager-cancel-replace"
                  onClick={() => {
                    setPendingConflict(null);
                    closeButtonRef.current?.focus();
                  }}
                >
                  {languageManagerText('cancel', undefined, language)}
                </button>
              </div>
            </div>
          )}

          {feedback && (
            <div
              className={`${styles.banner} ${
                feedback.tone === 'danger'
                  ? styles.bannerDanger
                  : feedback.tone === 'success'
                    ? styles.bannerSuccess
                    : feedback.tone === 'warning'
                      ? styles.bannerWarning
                      : styles.bannerInfo
              }`}
              role={feedback.tone === 'danger' ? 'alert' : 'status'}
              data-testid="language-manager-feedback"
            >
              <div className={styles.bannerHeader}>
                {feedback.tone === 'danger' ? (
                  <IconTriangleAlert size={16} className={styles.bannerIconDanger} />
                ) : feedback.tone === 'success' ? (
                  <IconCheck size={16} className={styles.bannerIconSuccess} />
                ) : (
                  <IconInfo size={16} className={styles.bannerIconInfo} />
                )}
                <span>{feedback.text}</span>
              </div>
            </div>
          )}

          {/* Section 1: Built-in & Installed Languages */}
          <section className={styles.section} data-testid="language-manager-installed-section">
            <div className={styles.sectionHeader}>
              <div className={styles.sectionHeadingGroup}>
                <h3>{languageManagerText('section_installed', undefined, language)}</h3>
                <p>{languageManagerText('section_installed_desc', undefined, language)}</p>
              </div>
            </div>

            <div className={styles.list}>
              {TRANSITIONAL_BUNDLED_LOCALES.map((locale) => {
                const isBuiltIn = isBuiltInLocale(locale);
                const overlayPack = !isBuiltIn ? installedByLocale.get(locale) : undefined;
                const isActive = effectiveActiveLocale === locale;
                const displayName = overlayPack?.nativeName || bundledLocaleNativeName(locale);
                const busy = busyLocales[locale];

                return (
                  <div
                    key={locale}
                    className={`${styles.row} ${isActive ? styles.rowActive : ''}`}
                    data-testid={`installed-row-${locale}`}
                  >
                    <div className={styles.rowMain}>
                      <div className={styles.rowTitleLine}>
                        <span className={styles.nativeName}>{displayName}</span>
                        <span className={styles.localeCode}>{locale}</span>
                        {isBuiltIn ? (
                          <span className={`${styles.badge} ${styles.badgeInfo}`}>
                            {languageManagerText('source_builtin', undefined, language)}
                          </span>
                        ) : overlayPack ? (
                          <span
                            className={`${styles.badge} ${
                              overlayPack.source === 'community' ? styles.badgeInfo : ''
                            }`}
                          >
                            {sourceLabel(overlayPack.source, language)}
                          </span>
                        ) : (
                          <span className={styles.badge}>
                            {languageManagerText('source_bundled', undefined, language)}
                          </span>
                        )}
                        {isActive && (
                          <span className={`${styles.badge} ${styles.badgeSuccess}`}>
                            <IconCheck size={12} />
                            <span>{languageManagerText('status_active', undefined, language)}</span>
                          </span>
                        )}
                      </div>
                      <div className={styles.metaRow}>
                        {isBuiltIn ? (
                          <span>
                            {languageManagerText('meta_builtin_protected', undefined, language)}
                          </span>
                        ) : overlayPack ? (
                          <>
                            <span>
                              {languageManagerText(
                                'meta_coverage',
                                { percent: formatCoveragePercent(overlayPack.coverage, language) },
                                language
                              )}
                            </span>
                            <span>
                              {languageManagerText(
                                'meta_contract',
                                { version: overlayPack.messageContractVersion },
                                language
                              )}
                            </span>
                            {overlayPack.sourceRevision && (
                              <span className={styles.metaMono}>
                                {languageManagerText(
                                  'meta_baseline',
                                  { revision: shortRevision(overlayPack.sourceRevision) },
                                  language
                                )}
                              </span>
                            )}
                          </>
                        ) : (
                          <span>
                            {languageManagerText('meta_transitional_note', undefined, language)}
                          </span>
                        )}
                      </div>
                    </div>

                    <div className={styles.rowActions}>
                      {!isActive && (
                        <button
                          type="button"
                          className={`${styles.btn} ${styles.btnCompact}`}
                          data-testid={`installed-use-${locale}`}
                          disabled={Boolean(busy)}
                          onClick={() => void handleActivateLocale(locale, displayName)}
                        >
                          {languageManagerText('action_use', undefined, language)}
                        </button>
                      )}
                      {overlayPack && (
                        <button
                          type="button"
                          className={`${styles.btn} ${styles.btnCompact} ${styles.btnDanger}`}
                          data-testid={`installed-remove-${locale}`}
                          disabled={Boolean(busy)}
                          onClick={() => void handleUninstallPack(overlayPack)}
                        >
                          <IconTrash2 size={13} />
                          <span>
                            {languageManagerText(
                              busy === 'removing' ? 'action_removing' : 'action_remove',
                              undefined,
                              language
                            )}
                          </span>
                        </button>
                      )}
                    </div>
                  </div>
                );
              })}

              {extraInstalledPacks.map((pack) => {
                const isActive = effectiveActiveLocale === pack.locale;
                const busy = busyLocales[pack.locale];

                return (
                  <div
                    key={pack.locale}
                    className={`${styles.row} ${isActive ? styles.rowActive : ''}`}
                    data-testid={`installed-row-${pack.locale}`}
                  >
                    <div className={styles.rowMain}>
                      <div className={styles.rowTitleLine}>
                        <span className={styles.nativeName}>{pack.nativeName}</span>
                        <span className={styles.localeCode}>{pack.locale}</span>
                        <span
                          className={`${styles.badge} ${
                            pack.source === 'community' ? styles.badgeInfo : ''
                          }`}
                        >
                          {sourceLabel(pack.source, language)}
                        </span>
                        {isActive && (
                          <span className={`${styles.badge} ${styles.badgeSuccess}`}>
                            <IconCheck size={12} />
                            <span>{languageManagerText('status_active', undefined, language)}</span>
                          </span>
                        )}
                      </div>
                      <div className={styles.metaRow}>
                        <span>
                          {languageManagerText(
                            'meta_coverage',
                            { percent: formatCoveragePercent(pack.coverage, language) },
                            language
                          )}
                        </span>
                        <span>
                          {languageManagerText(
                            'meta_contract',
                            { version: pack.messageContractVersion },
                            language
                          )}
                        </span>
                        {pack.sourceRevision && (
                          <span className={styles.metaMono}>
                            {languageManagerText(
                              'meta_baseline',
                              { revision: shortRevision(pack.sourceRevision) },
                              language
                            )}
                          </span>
                        )}
                      </div>
                    </div>

                    <div className={styles.rowActions}>
                      {!isActive && (
                        <button
                          type="button"
                          className={`${styles.btn} ${styles.btnCompact}`}
                          data-testid={`installed-use-${pack.locale}`}
                          disabled={Boolean(busy)}
                          onClick={() => void handleActivateLocale(pack.locale, pack.nativeName)}
                        >
                          {languageManagerText('action_use', undefined, language)}
                        </button>
                      )}
                      <button
                        type="button"
                        className={`${styles.btn} ${styles.btnCompact} ${styles.btnDanger}`}
                        data-testid={`installed-remove-${pack.locale}`}
                        disabled={Boolean(busy)}
                        onClick={() => void handleUninstallPack(pack)}
                      >
                        <IconTrash2 size={13} />
                        <span>
                          {languageManagerText(
                            busy === 'removing' ? 'action_removing' : 'action_remove',
                            undefined,
                            language
                          )}
                        </span>
                      </button>
                    </div>
                  </div>
                );
              })}
            </div>
          </section>

          {/* Section 2: Community Registry Language Catalog */}
          <section className={styles.section} data-testid="language-manager-community-section">
            <div className={styles.sectionHeader}>
              <div className={styles.sectionHeadingGroup}>
                <h3>{languageManagerText('section_community', undefined, language)}</h3>
              </div>
              <button
                type="button"
                className={`${styles.btn} ${styles.btnCompact}`}
                data-testid="community-refresh-btn"
                disabled={catalogLoading}
                onClick={() => void fetchCommunityCatalog()}
              >
                <IconRefreshCw size={14} />
                <span>
                  {languageManagerText(
                    catalogLoading ? 'action_refreshing' : 'action_refresh_catalog',
                    undefined,
                    language
                  )}
                </span>
              </button>
            </div>

            <div
              className={`${styles.banner} ${styles.bannerInfo}`}
              data-testid="community-trust-notice"
            >
              <div className={styles.bannerHeader}>
                <IconInfo size={16} className={styles.bannerIconInfo} />
                <div>
                  <div className={styles.bannerTitle}>
                    {languageManagerText('community_notice_title', undefined, language)}
                  </div>
                  <p className={styles.bannerDesc}>
                    {languageManagerText('community_notice_body', undefined, language)}
                  </p>
                </div>
              </div>
            </div>

            {catalogLoading && !catalog && (
              <div className={styles.emptyState} data-testid="community-loading-state">
                {languageManagerText('catalog_loading', undefined, language)}
              </div>
            )}

            {catalogError && (
              <div
                className={`${styles.banner} ${styles.bannerDanger}`}
                role="alert"
                data-testid="community-error-box"
              >
                <div className={styles.bannerHeader}>
                  <IconTriangleAlert size={16} className={styles.bannerIconDanger} />
                  <div>
                    <div className={styles.bannerTitle}>
                      {languageManagerText('catalog_error_title', undefined, language)}
                    </div>
                    <p className={styles.bannerDesc}>{catalogError}</p>
                    <p className={styles.bannerDesc}>
                      {languageManagerText('catalog_error_hint', undefined, language)}
                    </p>
                  </div>
                </div>
                <div className={styles.bannerActions}>
                  <button
                    type="button"
                    className={`${styles.btn} ${styles.btnCompact}`}
                    data-testid="community-retry-btn"
                    disabled={catalogLoading}
                    onClick={() => void fetchCommunityCatalog()}
                  >
                    <IconRefreshCw size={14} />
                    <span>{languageManagerText('retry', undefined, language)}</span>
                  </button>
                </div>
              </div>
            )}

            {catalog && catalog.languages.length === 0 && (
              <div className={styles.emptyState} data-testid="community-empty-state">
                {languageManagerText('catalog_empty', undefined, language)}
              </div>
            )}

            {catalog && catalog.languages.length > 0 && (
              <div className={styles.list} data-testid="community-catalog-list">
                {catalog.languages.map((entry) => {
                  const installed = installedByLocale.get(entry.locale);
                  const isCommunityInstalled = installed?.source === 'community';
                  const isCustomInstalled = installed?.source === 'custom';
                  const hasUpdate = isCommunityInstalled && installed.sha256 !== entry.sha256;
                  const isUpToDate = isCommunityInstalled && installed.sha256 === entry.sha256;
                  const busy = busyLocales[entry.locale];
                  const isDownloading = busy === 'installing' || busy === 'updating';

                  return (
                    <div
                      key={entry.locale}
                      className={styles.row}
                      data-testid={`community-row-${entry.locale}`}
                    >
                      <div className={styles.rowMain}>
                        <div className={styles.rowTitleLine}>
                          <span className={styles.nativeName}>{entry.nativeName}</span>
                          <span className={styles.localeCode}>{entry.locale}</span>
                          {isUpToDate && (
                            <span className={`${styles.badge} ${styles.badgeSuccess}`}>
                              {languageManagerText('status_installed', undefined, language)}
                            </span>
                          )}
                          {hasUpdate && (
                            <span className={`${styles.badge} ${styles.badgeWarning}`}>
                              {languageManagerText('status_update_available', undefined, language)}
                            </span>
                          )}
                          {isCustomInstalled && (
                            <span className={styles.badge}>
                              {languageManagerText('status_custom_installed', undefined, language)}
                            </span>
                          )}
                          {!installed && (
                            <span className={styles.badge}>
                              {languageManagerText('status_not_installed', undefined, language)}
                            </span>
                          )}
                        </div>
                        <div className={styles.metaRow}>
                          <span>
                            {languageManagerText(
                              'meta_coverage',
                              { percent: formatCoveragePercent(entry.coverage, language) },
                              language
                            )}
                          </span>
                          <span>
                            {languageManagerText(
                              'meta_contract',
                              { version: entry.messageContractVersion },
                              language
                            )}
                          </span>
                          <span className={styles.metaMono}>
                            {languageManagerText(
                              'meta_baseline',
                              { revision: shortRevision(entry.sourceRevision) },
                              language
                            )}
                          </span>
                          <span>{formatBytes(entry.size, language)}</span>
                        </div>
                      </div>

                      <div className={styles.rowActions}>
                        {isDownloading ? (
                          <button
                            type="button"
                            className={`${styles.btn} ${styles.btnCompact}`}
                            data-testid={`community-cancel-${entry.locale}`}
                            onClick={() => handleCancelDownload(entry.locale)}
                          >
                            {languageManagerText('action_cancel_download', undefined, language)}
                          </button>
                        ) : hasUpdate ? (
                          <button
                            type="button"
                            className={`${styles.btn} ${styles.btnCompact} ${styles.btnPrimary}`}
                            data-testid={`community-update-${entry.locale}`}
                            disabled={Boolean(busy) || !runtimeState.storageAvailable}
                            onClick={() => void handleInstallCommunity(entry)}
                          >
                            <IconDownload size={14} />
                            <span>{languageManagerText('action_update', undefined, language)}</span>
                          </button>
                        ) : !isUpToDate ? (
                          <button
                            type="button"
                            className={`${styles.btn} ${styles.btnCompact} ${styles.btnPrimary}`}
                            data-testid={`community-install-${entry.locale}`}
                            disabled={Boolean(busy) || !runtimeState.storageAvailable}
                            onClick={() => void handleInstallCommunity(entry)}
                          >
                            <IconDownload size={14} />
                            <span>
                              {languageManagerText('action_install', undefined, language)}
                            </span>
                          </button>
                        ) : null}

                        {isCommunityInstalled && installed && !isDownloading && (
                          <button
                            type="button"
                            className={`${styles.btn} ${styles.btnCompact} ${styles.btnDanger}`}
                            data-testid={`community-remove-${entry.locale}`}
                            disabled={Boolean(busy)}
                            onClick={() => void handleUninstallPack(installed)}
                          >
                            <IconTrash2 size={13} />
                            <span>
                              {languageManagerText(
                                busy === 'removing' ? 'action_removing' : 'action_remove',
                                undefined,
                                language
                              )}
                            </span>
                          </button>
                        )}
                      </div>
                    </div>
                  );
                })}
              </div>
            )}
          </section>

          {/* Section 3: Custom Local Import (*.cpamp-lang.json) */}
          <section className={styles.section} data-testid="language-manager-custom-section">
            <div className={styles.sectionHeader}>
              <div className={styles.sectionHeadingGroup}>
                <h3>{languageManagerText('section_custom', undefined, language)}</h3>
                <p>{languageManagerText('section_custom_desc', undefined, language)}</p>
              </div>
            </div>

            <div className={styles.customCard}>
              <div className={styles.customControls}>
                <input
                  ref={fileInputRef}
                  type="file"
                  accept=".json,.cpamp-lang.json,application/json"
                  className={styles.fileInput}
                  tabIndex={-1}
                  aria-hidden="true"
                  data-testid="custom-pack-file-input"
                  disabled={importingCustom || !runtimeState.storageAvailable}
                  onChange={(event) => void handleCustomFileChange(event)}
                />
                <button
                  type="button"
                  className={`${styles.btn} ${styles.btnPrimary}`}
                  data-testid="custom-pack-choose-btn"
                  disabled={importingCustom || !runtimeState.storageAvailable}
                  onClick={() => fileInputRef.current?.click()}
                >
                  <IconArrowUpFromLine size={15} />
                  <span>
                    {languageManagerText(
                      importingCustom ? 'action_importing' : 'action_choose_file',
                      undefined,
                      language
                    )}
                  </span>
                </button>
                <label className={styles.checkboxLabel}>
                  <input
                    type="checkbox"
                    checked={activateOnImport}
                    data-testid="custom-pack-activate-checkbox"
                    onChange={(event) => setActivateOnImport(event.target.checked)}
                  />
                  <span>
                    {languageManagerText('custom_activate_after_import', undefined, language)}
                  </span>
                </label>
              </div>
              <p className={styles.hintText}>
                {languageManagerText('custom_file_limit_hint', { maxMb }, language)}
              </p>

              {customImportError && (
                <div
                  className={`${styles.banner} ${styles.bannerDanger}`}
                  role="alert"
                  data-testid="custom-import-errors"
                >
                  <div className={styles.bannerHeader}>
                    <IconTriangleAlert size={16} className={styles.bannerIconDanger} />
                    <div>
                      <div className={styles.bannerTitle}>
                        {languageManagerText('custom_import_error_title', undefined, language)}
                      </div>
                      <p className={styles.bannerDesc}>{customImportError.summary}</p>
                      {customImportError.reasons.length > 0 && (
                        <ul className={styles.errorList}>
                          {customImportError.reasons.map((reason) => (
                            <li key={reason}>{reason}</li>
                          ))}
                        </ul>
                      )}
                      {customImportError.details.length > 0 && (
                        <ul className={`${styles.errorList} ${styles.errorListMono}`}>
                          {customImportError.details.map((detail, idx) => (
                            <li key={`${idx}-${detail}`}>{detail}</li>
                          ))}
                          {customImportError.overflowCount > 0 && (
                            <li>
                              {languageManagerText(
                                'custom_validation_more_errors',
                                { count: customImportError.overflowCount },
                                language
                              )}
                            </li>
                          )}
                        </ul>
                      )}
                    </div>
                  </div>
                </div>
              )}
            </div>
          </section>
        </div>
      </div>
    </div>,
    document.body
  );
}

export default LanguageManagerDialog;
