import {
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type KeyboardEvent,
} from 'react';
import { useTranslation } from 'react-i18next';
import { LocalizedPaginationFooter } from '@/components/common/LocalizedPaginationFooter';
import { PageControlBar } from '@/components/common/PageControlBar';
import { Button } from '@/components/ui/Button';
import { EmptyState } from '@/components/ui/EmptyState';
import { Input } from '@/components/ui/Input';
import { LoadingSpinner } from '@/components/ui/LoadingSpinner';
import { Modal } from '@/components/ui/Modal';
import { Select, type SelectOption } from '@/components/ui/Select';
import { ToggleSwitch } from '@/components/ui/ToggleSwitch';
import {
  IconActivity,
  IconCheck,
  IconInfo,
  IconKey,
  IconPencil,
  IconPlus,
  IconRefreshCw,
  IconSearch,
  IconShieldCheck,
  IconTrash2,
  IconTriangleAlert,
  IconX,
} from '@/components/ui/icons';
import { useHeaderRefresh } from '@/hooks/useHeaderRefresh';
import { useIsRouteActive } from '@/router/routeActivity';
import { useNotificationStore } from '@/stores';
import type { LabPageProps } from '../types';
import { ProxyDirectoryError, useProxyDirectoryApi, type ProxyDirectoryApi } from './api';
import type {
  ProxyDirectoryInput,
  ProxyDirectoryItem,
  ProxyDirectorySnapshot,
  ProxyProbeResult,
  ProxyScheme,
} from './types';
import {
  PROXY_SCHEMES,
  buildDisplayProxyUrl,
  buildFullProxyUrl,
  extractTags,
  hasEndpointChanged,
  isProxyScheme,
  matchesProxyDirectoryQuery,
  normalizeHostInput,
  parsePortInput,
  parseProxyUrlDraft,
  resolveErrorCodeMessageKey,
  resolveProbeErrorMessageKey,
} from './proxyUrlParse';
import styles from './ProxyDirectoryPage.module.scss';

type CompatibilityFilter = 'all' | 'global' | 'credentials';
type StatusFilter = 'all' | 'enabled' | 'disabled';
type CredentialMode = 'none' | 'keep' | 'replace' | 'set' | 'clear';

function isCompatibilityFilter(value: string): value is CompatibilityFilter {
  return value === 'all' || value === 'global' || value === 'credentials';
}

function isStatusFilter(value: string): value is StatusFilter {
  return value === 'all' || value === 'enabled' || value === 'disabled';
}

function isCredentialMode(value: string): value is CredentialMode {
  return (
    value === 'none' ||
    value === 'keep' ||
    value === 'replace' ||
    value === 'set' ||
    value === 'clear'
  );
}

interface ProbeState {
  readonly testing: boolean;
  readonly result: ProxyProbeResult | null;
  readonly errorKey: string | null;
}

interface FormState {
  readonly mode: 'create' | 'edit';
  readonly expectedRevision: number;
  readonly editingItem: ProxyDirectoryItem | null;
  readonly pasteUrl: string;
  readonly parsedNoticeKey: string | null;
  readonly pasteErrorKey: string | null;
  readonly name: string;
  readonly scheme: ProxyScheme;
  readonly host: string;
  readonly port: string;
  readonly credentialMode: CredentialMode;
  readonly username: string;
  readonly password: string;
  readonly tagsInput: string;
  readonly fallbackGroup: string;
  readonly note: string;
  readonly enabled: boolean;
  readonly validationErrorKey: string | null;
  readonly submitErrorKey: string | null;
  readonly submitWarningKey: string | null;
}

const PAGE_SIZE_OPTIONS = [10, 20, 50] as const;
const DEFAULT_PAGE_SIZE = 20;

function createEmptyForm(expectedRevision: number): FormState {
  return {
    mode: 'create',
    expectedRevision,
    editingItem: null,
    pasteUrl: '',
    parsedNoticeKey: null,
    pasteErrorKey: null,
    name: '',
    scheme: 'http',
    host: '',
    port: '',
    credentialMode: 'none',
    username: '',
    password: '',
    tagsInput: '',
    fallbackGroup: '',
    note: '',
    enabled: true,
    validationErrorKey: null,
    submitErrorKey: null,
    submitWarningKey: null,
  };
}

function createEditForm(item: ProxyDirectoryItem, expectedRevision: number): FormState {
  return {
    mode: 'edit',
    expectedRevision,
    editingItem: item,
    pasteUrl: '',
    parsedNoticeKey: null,
    pasteErrorKey: null,
    name: item.name,
    scheme: item.scheme,
    host: item.host,
    port: String(item.port),
    credentialMode: item.has_credentials ? 'keep' : 'none',
    username: '',
    password: '',
    tagsInput: item.tags.join(', '),
    fallbackGroup: item.fallback_group,
    note: item.note,
    enabled: item.enabled,
    validationErrorKey: null,
    submitErrorKey: null,
    submitWarningKey: null,
  };
}

function getSanitizedError(
  err: unknown,
  fallbackKey: string
): {
  readonly code?: string;
  readonly messageKey: string;
} {
  if (err instanceof ProxyDirectoryError) {
    return {
      code: err.code,
      messageKey: resolveErrorCodeMessageKey(err.code, fallbackKey),
    };
  }
  return { messageKey: fallbackKey };
}

function formatProbeTime(timestampMs: number): string {
  if (!Number.isFinite(timestampMs) || timestampMs <= 0) return '';
  try {
    return new Date(timestampMs).toLocaleTimeString();
  } catch {
    return '';
  }
}

export function ProxyDirectoryPage(_props: LabPageProps) {
  const { t } = useTranslation();
  const api = useProxyDirectoryApi();
  const isRouteActive = useIsRouteActive();
  const { showNotification } = useNotificationStore();

  const [snapshot, setSnapshot] = useState<ProxyDirectorySnapshot | null>(null);
  const [loadedForApi, setLoadedForApi] = useState<ProxyDirectoryApi | null>(null);
  const [loading, setLoading] = useState(false);
  const [refreshing, setRefreshing] = useState(false);
  const [loadErrorKey, setLoadErrorKey] = useState<string | null>(null);
  const [bannerErrorKey, setBannerErrorKey] = useState<string | null>(null);
  const [bannerWarningKey, setBannerWarningKey] = useState<string | null>(null);
  const [saving, setSaving] = useState(false);
  const [togglingById, setTogglingById] = useState<Record<string, boolean>>({});
  const [deletingId, setDeletingId] = useState<string | null>(null);
  const [probeById, setProbeById] = useState<Record<string, ProbeState>>({});

  const [searchQuery, setSearchQuery] = useState('');
  const [compatFilter, setCompatFilter] = useState<CompatibilityFilter>('all');
  const [statusFilter, setStatusFilter] = useState<StatusFilter>('all');
  const [tagFilter, setTagFilter] = useState('');
  const [currentPage, setCurrentPage] = useState(1);
  const [pageSize, setPageSize] = useState<number>(DEFAULT_PAGE_SIZE);

  const [formModal, setFormModal] = useState<FormState | null>(null);
  const [deleteTarget, setDeleteTarget] = useState<ProxyDirectoryItem | null>(null);
  const [deleteRevision, setDeleteRevision] = useState(0);
  const [deleteErrorKey, setDeleteErrorKey] = useState<string | null>(null);

  const isMountedRef = useRef(true);
  const apiRef = useRef(api);
  const prevApiRef = useRef(api);
  const snapshotSeqRef = useRef(0);
  const lastAppliedSnapshotSeqRef = useRef(0);
  const probeSeqByIdRef = useRef<Record<string, number>>({});

  useEffect(() => {
    isMountedRef.current = true;
    return () => {
      isMountedRef.current = false;
      snapshotSeqRef.current += 1;
      probeSeqByIdRef.current = {};
    };
  }, []);

  useLayoutEffect(() => {
    apiRef.current = api;
  }, [api]);

  const applySnapshotIfCurrent = useCallback(
    (targetApi: ProxyDirectoryApi, incoming: ProxyDirectorySnapshot, seq: number): boolean => {
      if (
        !isMountedRef.current ||
        apiRef.current !== targetApi ||
        seq < lastAppliedSnapshotSeqRef.current
      ) {
        return false;
      }
      lastAppliedSnapshotSeqRef.current = seq;
      setSnapshot((prev) => {
        if (prev && incoming.revision < prev.revision) {
          return prev;
        }
        return incoming;
      });
      setLoadedForApi(targetApi);
      setLoadErrorKey(null);
      return true;
    },
    []
  );

  const loadDirectory = useCallback(
    async (
      targetApi: ProxyDirectoryApi,
      options?: { isRefresh?: boolean; keepBanners?: boolean }
    ): Promise<ProxyDirectorySnapshot | null> => {
      const seq = ++snapshotSeqRef.current;
      if (options?.isRefresh) {
        setRefreshing(true);
      } else {
        setLoading(true);
      }
      if (!options?.keepBanners) {
        setBannerErrorKey(null);
        setBannerWarningKey(null);
      }
      setLoadErrorKey(null);
      try {
        const nextSnapshot = await targetApi.list();
        if (!isMountedRef.current || apiRef.current !== targetApi) {
          return null;
        }
        applySnapshotIfCurrent(targetApi, nextSnapshot, seq);
        return nextSnapshot;
      } catch (err) {
        if (!isMountedRef.current || apiRef.current !== targetApi || seq < snapshotSeqRef.current) {
          return null;
        }
        const sanitized = getSanitizedError(err, 'labs.proxy_directory.errors.load_failed');
        setLoadErrorKey(sanitized.messageKey);
        return null;
      } finally {
        if (isMountedRef.current && apiRef.current === targetApi) {
          setLoading(false);
          setRefreshing(false);
        }
      }
    },
    [applySnapshotIfCurrent]
  );

  // Reset all state (including masked form fields and probe results) on API identity change.
  useLayoutEffect(() => {
    if (prevApiRef.current !== api) {
      prevApiRef.current = api;
      snapshotSeqRef.current += 1;
      lastAppliedSnapshotSeqRef.current = snapshotSeqRef.current;
      probeSeqByIdRef.current = {};
      setSnapshot(null);
      setLoadedForApi(null);
      setLoading(false);
      setRefreshing(false);
      setLoadErrorKey(null);
      setBannerErrorKey(null);
      setBannerWarningKey(null);
      setSaving(false);
      setTogglingById({});
      setDeletingId(null);
      setProbeById({});
      setFormModal(null);
      setDeleteTarget(null);
      setDeleteErrorKey(null);
    }
  }, [api]);

  // Clear modals (and any credential inputs) when route parks offscreen.
  useLayoutEffect(() => {
    if (!isRouteActive) {
      setFormModal(null);
      setDeleteTarget(null);
      setDeleteErrorKey(null);
    }
  }, [isRouteActive]);

  // Fetch on initial activation for the current API instance.
  useEffect(() => {
    if (__PANEL_LITE__ || !api || !isRouteActive || loadedForApi === api) return;
    void loadDirectory(api);
  }, [api, isRouteActive, loadDirectory, loadedForApi]);

  const handleRefresh = useCallback(async () => {
    if (!api) return;
    await loadDirectory(api, { isRefresh: true });
  }, [api, loadDirectory]);

  useHeaderRefresh(handleRefresh, Boolean(api));

  const items = useMemo(
    () => (loadedForApi === api && snapshot ? snapshot.items : []),
    [api, loadedForApi, snapshot]
  );
  const currentRevision = loadedForApi === api && snapshot ? snapshot.revision : 0;

  const availableTags = useMemo(() => {
    const seen = new Set<string>();
    const list: string[] = [];
    for (const item of items) {
      for (const tag of item.tags) {
        const key = tag.toLowerCase();
        if (seen.has(key)) continue;
        seen.add(key);
        list.push(tag);
      }
    }
    return list.sort((a, b) => a.localeCompare(b));
  }, [items]);

  const filteredItems = useMemo(() => {
    const activeTag = tagFilter.trim().toLowerCase();
    return items.filter((item) => {
      if (compatFilter === 'global' && (item.has_credentials || !item.global_compatible)) {
        return false;
      }
      if (compatFilter === 'credentials' && !item.has_credentials) {
        return false;
      }
      if (statusFilter === 'enabled' && !item.enabled) {
        return false;
      }
      if (statusFilter === 'disabled' && item.enabled) {
        return false;
      }
      if (activeTag && !item.tags.some((tag) => tag.toLowerCase() === activeTag)) {
        return false;
      }
      return matchesProxyDirectoryQuery(item, searchQuery);
    });
  }, [compatFilter, items, searchQuery, statusFilter, tagFilter]);

  const totalPages = Math.max(1, Math.ceil(filteredItems.length / pageSize));
  const safePage = Math.min(currentPage, totalPages);
  const startIndex = (safePage - 1) * pageSize;
  const pageItems = useMemo(
    () => filteredItems.slice(startIndex, startIndex + pageSize),
    [filteredItems, pageSize, startIndex]
  );
  const startItem = filteredItems.length === 0 ? 0 : startIndex + 1;
  const endItem = Math.min(startIndex + pageSize, filteredItems.length);
  const enabledCount = useMemo(() => items.filter((item) => item.enabled).length, [items]);

  const hasActiveFilters = Boolean(
    searchQuery.trim() || compatFilter !== 'all' || statusFilter !== 'all' || tagFilter
  );

  const schemeOptions = useMemo<SelectOption[]>(
    () => PROXY_SCHEMES.map((scheme) => ({ value: scheme, label: scheme.toUpperCase() })),
    []
  );

  const compatOptions = useMemo<SelectOption[]>(
    () => [
      { value: 'all', label: t('labs.proxy_directory.control.filter_compat_all') },
      { value: 'global', label: t('labs.proxy_directory.control.filter_compat_global') },
      { value: 'credentials', label: t('labs.proxy_directory.control.filter_compat_credentials') },
    ],
    [t]
  );

  const statusOptions = useMemo<SelectOption[]>(
    () => [
      { value: 'all', label: t('labs.proxy_directory.control.filter_status_all') },
      { value: 'enabled', label: t('labs.proxy_directory.control.filter_status_enabled') },
      { value: 'disabled', label: t('labs.proxy_directory.control.filter_status_disabled') },
    ],
    [t]
  );

  const tagOptions = useMemo<SelectOption[]>(
    () => [
      { value: '', label: t('labs.proxy_directory.control.filter_tag_all') },
      ...availableTags.map((tag) => ({ value: tag, label: tag })),
    ],
    [availableTags, t]
  );

  const closeFormModal = useCallback(() => {
    setFormModal(null);
  }, []);

  const openCreateModal = useCallback(() => {
    setFormModal(createEmptyForm(currentRevision));
  }, [currentRevision]);

  const openEditModal = useCallback((item: ProxyDirectoryItem) => {
    setFormModal(createEditForm(item, currentRevision));
  }, [currentRevision]);

  const updateForm = useCallback((patch: Partial<FormState>) => {
    setFormModal((prev) =>
      prev
        ? {
            ...prev,
            ...patch,
            validationErrorKey:
              patch.validationErrorKey !== undefined ? patch.validationErrorKey : null,
            submitErrorKey: patch.submitErrorKey !== undefined ? patch.submitErrorKey : null,
            submitWarningKey: patch.submitWarningKey !== undefined ? patch.submitWarningKey : null,
          }
        : prev
    );
  }, []);

  const handleParsePaste = useCallback(() => {
    setFormModal((prev) => {
      if (!prev) return prev;
      const parsed = parseProxyUrlDraft(prev.pasteUrl);
      if (!parsed.ok) {
        return {
          ...prev,
          pasteErrorKey: parsed.errorKey,
          parsedNoticeKey: null,
        };
      }
      const draft = parsed.value;
      if (draft.hasCredentials) {
        return {
          ...prev,
          pasteUrl: '',
          pasteErrorKey: null,
          parsedNoticeKey: 'labs.proxy_directory.modal.parsed_with_creds_notice',
          scheme: draft.scheme,
          host: draft.host,
          port: draft.port,
          credentialMode: prev.mode === 'create' ? 'set' : 'replace',
          username: draft.username,
          password: draft.password,
          validationErrorKey: null,
          submitErrorKey: null,
        };
      }
      const hasStoredCreds = prev.mode === 'edit' && Boolean(prev.editingItem?.has_credentials);
      return {
        ...prev,
        pasteUrl: '',
        pasteErrorKey: null,
        parsedNoticeKey: 'labs.proxy_directory.modal.parsed_notice',
        scheme: draft.scheme,
        host: draft.host,
        port: draft.port,
        credentialMode: hasStoredCreds ? 'keep' : 'none',
        username: '',
        password: '',
        validationErrorKey: null,
        submitErrorKey: null,
      };
    });
  }, []);

  const handlePasteKeyDown = useCallback(
    (event: KeyboardEvent<HTMLInputElement>) => {
      if (event.key === 'Enter') {
        event.preventDefault();
        handleParsePaste();
      }
    },
    [handleParsePaste]
  );

  const handleConflictRefresh = useCallback(
    async (targetApi: ProxyDirectoryApi, source: 'banner' | 'form' | 'delete') => {
      const refreshed = await loadDirectory(targetApi, { isRefresh: true, keepBanners: true });
      if (!isMountedRef.current || apiRef.current !== targetApi) return;
      const key = refreshed
        ? 'labs.proxy_directory.notifications.conflict_refreshed'
        : 'labs.proxy_directory.notifications.conflict_refresh_failed';
      if (source === 'form') {
        setFormModal((prev) => {
          if (!prev) return prev;
          // A new item has no stale server fields to overwrite. Existing drafts
          // stay bound to the original revision and must be reopened.
          return {
            ...prev,
            expectedRevision: prev.mode === 'create' && refreshed ? refreshed.revision : prev.expectedRevision,
            submitWarningKey: key,
            submitErrorKey: null,
          };
        });
      } else if (source === 'delete') {
        if (refreshed) setDeleteTarget(null);
        setDeleteErrorKey(key);
      }
      setBannerWarningKey(key);
      showNotification(t(key), 'warning');
    },
    [loadDirectory, showNotification, t]
  );

  const endpointChangeBlocked = useMemo(() => {
    if (!formModal || formModal.mode !== 'edit' || !formModal.editingItem?.has_credentials) {
      return false;
    }
    if (formModal.credentialMode !== 'keep') return false;
    const normalizedHost = normalizeHostInput(formModal.host);
    const parsedPort = parsePortInput(formModal.port);
    return hasEndpointChanged(formModal.editingItem, {
      scheme: formModal.scheme,
      host: normalizedHost,
      port: parsedPort,
    });
  }, [formModal]);
  const formExpired = formModal?.mode === 'edit' && formModal.expectedRevision !== currentRevision;
  const deleteExpired = deleteTarget !== null && deleteRevision !== currentRevision;

  const handleSaveForm = useCallback(async () => {
    if (!api || !formModal || saving || formExpired) return;

    const trimmedName = formModal.name.trim();
    if (!trimmedName) {
      updateForm({ validationErrorKey: 'labs.proxy_directory.validation.name_required' });
      return;
    }

    const normalizedHost = normalizeHostInput(formModal.host);
    if (!normalizedHost) {
      updateForm({ validationErrorKey: 'labs.proxy_directory.validation.invalid_host' });
      return;
    }

    const parsedPort = parsePortInput(formModal.port);
    if (parsedPort === null) {
      updateForm({ validationErrorKey: 'labs.proxy_directory.validation.invalid_port' });
      return;
    }

    const isReplacingOrSettingCreds =
      formModal.credentialMode === 'set' || formModal.credentialMode === 'replace';
    if (isReplacingOrSettingCreds) {
      if (!formModal.username && formModal.password) {
        updateForm({
          validationErrorKey: 'labs.proxy_directory.validation.username_required_for_password',
        });
        return;
      }
      if (!formModal.username || !formModal.password) {
        updateForm({ validationErrorKey: 'labs.proxy_directory.validation.credentials_required' });
        return;
      }
    }

    if (
      formModal.mode === 'edit' &&
      formModal.editingItem?.has_credentials &&
      formModal.credentialMode === 'keep' &&
      hasEndpointChanged(formModal.editingItem, {
        scheme: formModal.scheme,
        host: normalizedHost,
        port: parsedPort,
      })
    ) {
      updateForm({
        validationErrorKey: 'labs.proxy_directory.validation.endpoint_change_requires_cred_action',
      });
      return;
    }

    const proxyUrl = isReplacingOrSettingCreds
      ? buildFullProxyUrl({
          scheme: formModal.scheme,
          host: normalizedHost,
          port: parsedPort,
          username: formModal.username,
          password: formModal.password,
        })
      : buildDisplayProxyUrl(formModal.scheme, normalizedHost, parsedPort);

    const payload: ProxyDirectoryInput = {
      name: trimmedName,
      proxy_url: proxyUrl,
      enabled: formModal.enabled,
      tags: formModal.editingItem && formModal.tagsInput === formModal.editingItem.tags.join(', ')
        ? formModal.editingItem.tags
        : extractTags(formModal.tagsInput),
      note: formModal.note.trim(),
      fallback_group: formModal.fallbackGroup.trim(),
      expected_revision: formModal.expectedRevision,
      ...(formModal.mode === 'edit' && formModal.credentialMode === 'clear'
        ? { clear_credentials: true }
        : {}),
    };

    const reqApi = api;
    const seq = ++snapshotSeqRef.current;
    setSaving(true);
    setBannerErrorKey(null);
    setBannerWarningKey(null);

    try {
      const nextSnapshot =
        formModal.mode === 'create'
          ? await reqApi.create(payload)
          : await reqApi.update(formModal.editingItem!.id, payload);
      if (!isMountedRef.current || apiRef.current !== reqApi) return;
      applySnapshotIfCurrent(reqApi, nextSnapshot, seq);
      if (formModal.mode === 'edit' && formModal.editingItem) {
        const editedId = formModal.editingItem.id;
        probeSeqByIdRef.current[editedId] = (probeSeqByIdRef.current[editedId] ?? 0) + 1;
        setProbeById((prev) => {
          if (!prev[editedId]) return prev;
          const next = { ...prev };
          delete next[editedId];
          return next;
        });
      }
      setFormModal(null);
      showNotification(
        t(
          formModal.mode === 'create'
            ? 'labs.proxy_directory.notifications.created'
            : 'labs.proxy_directory.notifications.updated',
          { name: trimmedName }
        ),
        'success'
      );
    } catch (err) {
      if (!isMountedRef.current || apiRef.current !== reqApi) return;
      const sanitized = getSanitizedError(err, 'labs.proxy_directory.errors.save_failed');
      if (sanitized.code === 'lab_revision_conflict') {
        await handleConflictRefresh(reqApi, 'form');
        return;
      }
      setFormModal((prev) =>
        prev
          ? {
              ...prev,
              submitErrorKey: sanitized.messageKey,
              submitWarningKey: null,
            }
          : prev
      );
    } finally {
      if (isMountedRef.current && apiRef.current === reqApi) {
        setSaving(false);
      }
    }
  }, [
    api,
    applySnapshotIfCurrent,
    formExpired,
    formModal,
    handleConflictRefresh,
    saving,
    showNotification,
    t,
    updateForm,
  ]);

  const handleToggleEnabled = useCallback(
    async (item: ProxyDirectoryItem, nextEnabled: boolean) => {
      if (!api || togglingById[item.id]) return;
      const reqApi = api;
      const seq = ++snapshotSeqRef.current;
      setTogglingById((prev) => ({ ...prev, [item.id]: true }));
      setBannerErrorKey(null);
      setBannerWarningKey(null);

      try {
        const nextSnapshot = await reqApi.update(item.id, {
          name: item.name,
          proxy_url: item.display_url,
          enabled: nextEnabled,
          tags: item.tags,
          note: item.note,
          fallback_group: item.fallback_group,
          expected_revision: currentRevision,
        });
        if (!isMountedRef.current || apiRef.current !== reqApi) return;
        applySnapshotIfCurrent(reqApi, nextSnapshot, seq);
        if (!nextEnabled) {
          probeSeqByIdRef.current[item.id] = (probeSeqByIdRef.current[item.id] ?? 0) + 1;
          setProbeById((prev) => {
            if (!prev[item.id]) return prev;
            const next = { ...prev };
            delete next[item.id];
            return next;
          });
        }
        showNotification(
          t(
            nextEnabled
              ? 'labs.proxy_directory.notifications.enabled'
              : 'labs.proxy_directory.notifications.disabled',
            { name: item.name }
          ),
          'success'
        );
      } catch (err) {
        if (!isMountedRef.current || apiRef.current !== reqApi) return;
        const sanitized = getSanitizedError(err, 'labs.proxy_directory.errors.save_failed');
        if (sanitized.code === 'lab_revision_conflict') {
          await handleConflictRefresh(reqApi, 'banner');
          return;
        }
        setBannerErrorKey(sanitized.messageKey);
      } finally {
        if (isMountedRef.current && apiRef.current === reqApi) {
          setTogglingById((prev) => {
            const next = { ...prev };
            delete next[item.id];
            return next;
          });
        }
      }
    },
    [
      api,
      applySnapshotIfCurrent,
      currentRevision,
      handleConflictRefresh,
      showNotification,
      t,
      togglingById,
    ]
  );

  const handleTestItem = useCallback(
    async (item: ProxyDirectoryItem) => {
      if (!api || !item.enabled) return;
      const reqApi = api;
      const seq = (probeSeqByIdRef.current[item.id] ?? 0) + 1;
      probeSeqByIdRef.current[item.id] = seq;

      setProbeById((prev) => ({
        ...prev,
        [item.id]: { testing: true, result: null, errorKey: null },
      }));

      try {
        const result = await reqApi.test(item.id);
        if (
          !isMountedRef.current ||
          apiRef.current !== reqApi ||
          probeSeqByIdRef.current[item.id] !== seq
        ) {
          return;
        }
        setProbeById((prev) => ({
          ...prev,
          [item.id]: { testing: false, result, errorKey: null },
        }));
      } catch (err) {
        if (
          !isMountedRef.current ||
          apiRef.current !== reqApi ||
          probeSeqByIdRef.current[item.id] !== seq
        ) {
          return;
        }
        const sanitized = getSanitizedError(err, 'labs.proxy_directory.errors.test_failed');
        setProbeById((prev) => ({
          ...prev,
          [item.id]: { testing: false, result: null, errorKey: sanitized.messageKey },
        }));
      }
    },
    [api]
  );

  const handleConfirmDelete = useCallback(async () => {
    if (!api || !deleteTarget || deletingId || deleteExpired) return;
    const reqApi = api;
    const target = deleteTarget;
    const seq = ++snapshotSeqRef.current;
    setDeletingId(target.id);
    setDeleteErrorKey(null);
    setBannerErrorKey(null);
    setBannerWarningKey(null);

    try {
      const nextSnapshot = await reqApi.remove(target.id, deleteRevision);
      if (!isMountedRef.current || apiRef.current !== reqApi) return;
      applySnapshotIfCurrent(reqApi, nextSnapshot, seq);
      probeSeqByIdRef.current[target.id] = (probeSeqByIdRef.current[target.id] ?? 0) + 1;
      setProbeById((prev) => {
        if (!prev[target.id]) return prev;
        const next = { ...prev };
        delete next[target.id];
        return next;
      });
      setDeleteTarget(null);
      showNotification(
        t('labs.proxy_directory.notifications.deleted', { name: target.name }),
        'success'
      );
    } catch (err) {
      if (!isMountedRef.current || apiRef.current !== reqApi) return;
      const sanitized = getSanitizedError(err, 'labs.proxy_directory.errors.delete_failed');
      if (sanitized.code === 'lab_revision_conflict') {
        await handleConflictRefresh(reqApi, 'delete');
        return;
      }
      setDeleteErrorKey(sanitized.messageKey);
    } finally {
      if (isMountedRef.current && apiRef.current === reqApi) {
        setDeletingId(null);
      }
    }
  }, [
    api,
    applySnapshotIfCurrent,
    deleteTarget,
    deleteRevision,
    deleteExpired,
    deletingId,
    handleConflictRefresh,
    showNotification,
    t,
  ]);

  const credentialModeOptions = useMemo<SelectOption[]>(() => {
    if (!formModal) return [];
    if (formModal.mode === 'create') {
      return [
        { value: 'none', label: t('labs.proxy_directory.modal.cred_mode_none') },
        { value: 'set', label: t('labs.proxy_directory.modal.cred_mode_set') },
      ];
    }
    if (formModal.editingItem?.has_credentials) {
      return [
        { value: 'keep', label: t('labs.proxy_directory.modal.cred_mode_keep') },
        { value: 'replace', label: t('labs.proxy_directory.modal.cred_mode_replace') },
        { value: 'clear', label: t('labs.proxy_directory.modal.cred_mode_clear') },
      ];
    }
    return [
      { value: 'none', label: t('labs.proxy_directory.modal.cred_mode_none') },
      { value: 'replace', label: t('labs.proxy_directory.modal.cred_mode_set') },
    ];
  }, [formModal, t]);

  if (__PANEL_LITE__ || !api) {
    return (
      <div className={styles.page} data-testid="proxy-directory-unavailable">
        <section className={styles.workspaceCard}>
          <EmptyState
            variant="canvas"
            title={t('labs.proxy_directory.unavailable.title')}
            description={t('labs.proxy_directory.unavailable.description')}
          />
        </section>
      </div>
    );
  }

  const isInitialLoading = (loading || loadedForApi !== api) && !loadErrorKey && items.length === 0;
  const showCredInputs =
    formModal !== null &&
    (formModal.credentialMode === 'set' || formModal.credentialMode === 'replace');
  const showCredScopeWarning =
    formModal !== null &&
    (formModal.credentialMode === 'set' ||
      formModal.credentialMode === 'replace' ||
      formModal.credentialMode === 'keep');

  return (
    <div className={styles.page} data-testid="proxy-directory-page">
      <PageControlBar
        testId="proxy-directory-control-bar"
        leading={
          <div className={styles.statusLead}>
            <span
              className={
                loadErrorKey
                  ? 'status-pill is-danger'
                  : enabledCount > 0
                    ? 'status-pill is-success'
                    : 'status-pill'
              }
              data-testid="proxy-directory-status-pill"
            >
              <span className="status-dot" aria-hidden="true" />
              {loadErrorKey
                ? t('labs.proxy_directory.control.status_error')
                : t('labs.proxy_directory.control.status_summary', {
                    enabled: enabledCount,
                    total: items.length,
                    revision: currentRevision,
                  })}
            </span>
          </div>
        }
        actions={
          <div className={styles.actionGroup}>
            <Button
              variant="secondary"
              size="sm"
              onClick={() => void handleRefresh()}
              loading={refreshing || loading}
              data-testid="proxy-directory-refresh-btn"
            >
              <IconRefreshCw size={14} />
              {t('common.refresh')}
            </Button>
            <Button
              variant="primary"
              size="sm"
              onClick={openCreateModal}
              data-testid="proxy-directory-add-btn"
            >
              <IconPlus size={14} />
              {t('labs.proxy_directory.control.add_action')}
            </Button>
          </div>
        }
        toolbar={
          <div className={styles.toolbar}>
            <div className={styles.searchWrap}>
              <span className={styles.searchIcon} aria-hidden="true">
                <IconSearch size={14} />
              </span>
              <input
                type="text"
                className={`input ${styles.searchInput}`}
                value={searchQuery}
                onChange={(event) => {
                  setSearchQuery(event.target.value);
                  setCurrentPage(1);
                }}
                placeholder={t('labs.proxy_directory.control.search_placeholder')}
                aria-label={t('labs.proxy_directory.control.search_aria')}
                data-testid="proxy-directory-search"
              />
              {searchQuery ? (
                <button
                  type="button"
                  className={styles.searchClear}
                  onClick={() => {
                    setSearchQuery('');
                    setCurrentPage(1);
                  }}
                  aria-label={t('labs.proxy_directory.control.clear_search')}
                >
                  <IconX size={13} />
                </button>
              ) : null}
            </div>

            <div className={styles.filterGroup}>
              <Select
                className={styles.filterSelect}
                size="sm"
                value={compatFilter}
                options={compatOptions}
                onChange={(next) => {
                  if (isCompatibilityFilter(next)) {
                    setCompatFilter(next);
                    setCurrentPage(1);
                  }
                }}
                ariaLabel={t('labs.proxy_directory.control.filter_compat_all')}
              />
              <Select
                className={styles.filterSelect}
                size="sm"
                value={statusFilter}
                options={statusOptions}
                onChange={(next) => {
                  if (isStatusFilter(next)) {
                    setStatusFilter(next);
                    setCurrentPage(1);
                  }
                }}
                ariaLabel={t('labs.proxy_directory.control.filter_status_all')}
              />
              {availableTags.length > 0 ? (
                <Select
                  className={styles.filterSelect}
                  size="sm"
                  value={tagFilter}
                  options={tagOptions}
                  onChange={(next) => {
                    setTagFilter(next);
                    setCurrentPage(1);
                  }}
                  ariaLabel={t('labs.proxy_directory.control.filter_tag_aria')}
                />
              ) : null}
              {hasActiveFilters ? (
                <Button
                  variant="ghost"
                  size="xs"
                  onClick={() => {
                    setSearchQuery('');
                    setCompatFilter('all');
                    setStatusFilter('all');
                    setTagFilter('');
                    setCurrentPage(1);
                  }}
                  data-testid="proxy-directory-reset-filters"
                >
                  {t('labs.proxy_directory.control.clear_filters')}
                </Button>
              ) : null}
            </div>
          </div>
        }
      />

      <div className={styles.noticeBanner} role="note" data-testid="proxy-directory-notice">
        <IconInfo size={16} aria-hidden="true" />
        <div className={styles.noticeLines}>
          <span>{t('labs.proxy_directory.notice.value_fill')}</span>
          <span>{t('labs.proxy_directory.notice.credentials_scope')}</span>
          <span>{t('labs.proxy_directory.notice.probe_scope')}</span>
        </div>
      </div>

      {loadErrorKey ? (
        <div className={styles.alertBanner} role="alert" data-testid="proxy-directory-load-error">
          <div className={styles.alertBody}>
            <IconTriangleAlert size={16} aria-hidden="true" />
            <span>{t(loadErrorKey)}</span>
          </div>
          <Button variant="secondary" size="sm" onClick={() => void handleRefresh()}>
            {t('common.retry')}
          </Button>
        </div>
      ) : null}

      {bannerWarningKey ? (
        <div
          className={styles.warningBanner}
          role="status"
          data-testid="proxy-directory-warning-banner"
        >
          <div className={styles.alertBody}>
            <IconTriangleAlert size={16} aria-hidden="true" />
            <span>{t(bannerWarningKey)}</span>
          </div>
          <Button variant="ghost" size="xs" onClick={() => setBannerWarningKey(null)}>
            {t('common.close')}
          </Button>
        </div>
      ) : null}

      {bannerErrorKey ? (
        <div
          className={styles.alertBanner}
          role="alert"
          data-testid="proxy-directory-action-error"
        >
          <div className={styles.alertBody}>
            <IconTriangleAlert size={16} aria-hidden="true" />
            <span>{t(bannerErrorKey)}</span>
          </div>
          <Button variant="ghost" size="xs" onClick={() => setBannerErrorKey(null)}>
            {t('common.close')}
          </Button>
        </div>
      ) : null}

      <section className={styles.workspaceCard}>
        {isInitialLoading ? (
          <div className={styles.loadingWrap} data-testid="proxy-directory-loading">
            <LoadingSpinner />
            <span>{t('labs.proxy_directory.loading')}</span>
          </div>
        ) : filteredItems.length === 0 ? (
          <div className={styles.emptyWrap} data-testid="proxy-directory-empty">
            <EmptyState
              variant="canvas"
              title={
                items.length === 0
                  ? t('labs.proxy_directory.empty.title')
                  : t('labs.proxy_directory.empty.filtered_title')
              }
              description={
                items.length === 0
                  ? t('labs.proxy_directory.empty.description')
                  : t('labs.proxy_directory.empty.filtered_description')
              }
              action={
                items.length === 0 ? (
                  <Button variant="primary" size="sm" onClick={openCreateModal}>
                    <IconPlus size={14} />
                    {t('labs.proxy_directory.control.add_action')}
                  </Button>
                ) : undefined
              }
            />
          </div>
        ) : (
          <>
            <div className={styles.itemList} data-testid="proxy-directory-list">
              {pageItems.map((item) => {
                const probe = probeById[item.id];
                const isToggling = Boolean(togglingById[item.id]);
                const isGlobalSafe = item.global_compatible && !item.has_credentials;

                return (
                  <article
                    key={item.id}
                    className={styles.itemRow}
                    data-testid={`proxy-directory-item-${item.id}`}
                  >
                    <div className={styles.itemTop}>
                      <div className={styles.itemIdentity}>
                        <div className={styles.itemTitleLine}>
                          <span className={styles.itemName}>{item.name}</span>
                          <span className={styles.schemeTag}>{item.scheme}</span>
                          <span
                            className={item.enabled ? 'status-pill is-success' : 'status-pill'}
                          >
                            <span className="status-dot" aria-hidden="true" />
                            {item.enabled
                              ? t('labs.proxy_directory.badges.enabled')
                              : t('labs.proxy_directory.badges.disabled')}
                          </span>
                          <span
                            className={
                              isGlobalSafe ? 'status-pill is-info' : 'status-pill is-warning'
                            }
                          >
                            {isGlobalSafe ? (
                              <IconShieldCheck size={12} aria-hidden="true" />
                            ) : (
                              <IconKey size={12} aria-hidden="true" />
                            )}
                            {isGlobalSafe
                              ? t('labs.proxy_directory.badges.global_compatible')
                              : t('labs.proxy_directory.badges.credentials_only')}
                          </span>
                        </div>

                        <code className={styles.itemUrl}>{item.display_url}</code>

                        {item.tags.length > 0 || item.fallback_group ? (
                          <div className={styles.metaRow}>
                            {item.fallback_group ? (
                              <span className={styles.metaChip}>
                                {t('labs.proxy_directory.badges.fallback_group', {
                                  group: item.fallback_group,
                                })}
                              </span>
                            ) : null}
                            {item.tags.map((tag) => (
                              <span key={tag} className={styles.metaChip}>
                                #{tag}
                              </span>
                            ))}
                          </div>
                        ) : null}

                        {item.note ? <p className={styles.itemNote}>{item.note}</p> : null}
                      </div>

                      <div className={styles.itemControls}>
                        <ToggleSwitch
                          checked={item.enabled}
                          disabled={isToggling || saving}
                          onChange={(nextChecked) => void handleToggleEnabled(item, nextChecked)}
                          ariaLabel={t('labs.proxy_directory.item.toggle_aria', {
                            name: item.name,
                          })}
                        />
                      </div>
                    </div>

                    <div className={styles.itemFooter}>
                      <div className={styles.probeRow} data-testid={`proxy-probe-${item.id}`}>
                        {probe?.testing ? (
                          <span className={styles.probeMeta}>
                            {t('labs.proxy_directory.item.testing')}
                          </span>
                        ) : probe?.result ? (
                          <>
                            <span
                              className={
                                probe.result.reachable
                                  ? 'status-pill is-success'
                                  : 'status-pill is-danger'
                              }
                            >
                              <span className="status-dot" aria-hidden="true" />
                              {probe.result.reachable
                                ? t('labs.proxy_directory.item.probe_reachable', {
                                    latency: probe.result.latency_ms,
                                  })
                                : t('labs.proxy_directory.item.probe_unreachable', {
                                    reason: t(resolveProbeErrorMessageKey(probe.result.error_code)),
                                    latency: probe.result.latency_ms,
                                  })}
                            </span>
                            {probe.result.tested_at_ms > 0 ? (
                              <span className={styles.probeMeta}>
                                {t('labs.proxy_directory.item.probe_tested_at', {
                                  time: formatProbeTime(probe.result.tested_at_ms),
                                })}
                              </span>
                            ) : null}
                          </>
                        ) : probe?.errorKey ? (
                          <span className={styles.probeErrorText} role="alert">
                            <IconTriangleAlert size={13} aria-hidden="true" />
                            <span>{t(probe.errorKey)}</span>
                          </span>
                        ) : null}
                      </div>

                      <div className={styles.rowActions}>
                        <Button
                          variant="secondary"
                          size="xs"
                          onClick={() => void handleTestItem(item)}
                          disabled={!item.enabled || Boolean(probe?.testing) || isToggling}
                          loading={Boolean(probe?.testing)}
                          data-testid={`proxy-test-btn-${item.id}`}
                        >
                          <IconActivity size={13} />
                          {t('labs.proxy_directory.item.test_action')}
                        </Button>
                        <Button
                          variant="secondary"
                          size="xs"
                          onClick={() => openEditModal(item)}
                          disabled={saving || isToggling}
                          data-testid={`proxy-edit-btn-${item.id}`}
                        >
                          <IconPencil size={13} />
                          {t('labs.proxy_directory.item.edit_action')}
                        </Button>
                        <Button
                          variant="ghost"
                          size="xs"
                          onClick={() => {
                            setDeleteErrorKey(null);
                            setDeleteTarget(item);
                            setDeleteRevision(currentRevision);
                          }}
                          disabled={saving || isToggling || deletingId === item.id}
                          data-testid={`proxy-delete-btn-${item.id}`}
                        >
                          <IconTrash2 size={13} />
                          {t('labs.proxy_directory.item.delete_action')}
                        </Button>
                      </div>
                    </div>
                  </article>
                );
              })}
            </div>

            <LocalizedPaginationFooter
              currentPage={safePage}
              totalPages={totalPages}
              totalCount={filteredItems.length}
              startItem={startItem}
              endItem={endItem}
              pageSize={pageSize}
              pageSizeOptions={PAGE_SIZE_OPTIONS}
              onPageChange={setCurrentPage}
              onPageSizeChange={(nextSize) => {
                setPageSize(nextSize);
                setCurrentPage(1);
              }}
            />
          </>
        )}
      </section>

      <Modal
        open={formModal !== null}
        title={
          formModal?.mode === 'edit'
            ? t('labs.proxy_directory.modal.edit_title')
            : t('labs.proxy_directory.modal.create_title')
        }
        onClose={closeFormModal}
        closeDisabled={saving}
        width={600}
        footer={
          <div className={styles.modalFooter}>
            <Button variant="secondary" size="sm" onClick={closeFormModal} disabled={saving}>
              {t('common.cancel')}
            </Button>
            <Button
              variant="primary"
              size="sm"
              onClick={() => void handleSaveForm()}
              loading={saving}
              disabled={endpointChangeBlocked || formExpired}
              data-testid="proxy-form-save-btn"
            >
              {formModal?.mode === 'edit'
                ? t('labs.proxy_directory.modal.save_edit')
                : t('labs.proxy_directory.modal.save_create')}
            </Button>
          </div>
        }
      >
        {formModal ? (
          <div className={styles.modalForm} data-testid="proxy-form-modal">
            <div className={styles.pasteBox}>
              <label className={styles.pasteLabel} htmlFor="proxy-directory-paste-input">
                {t('labs.proxy_directory.modal.paste_label')}
              </label>
              <div className={styles.pasteRow}>
                <input
                  id="proxy-directory-paste-input"
                  type="password"
                  className={`input ${styles.pasteInput}`}
                  value={formModal.pasteUrl}
                  onChange={(event) =>
                    updateForm({
                      pasteUrl: event.target.value,
                      pasteErrorKey: null,
                      parsedNoticeKey: null,
                    })
                  }
                  onKeyDown={handlePasteKeyDown}
                  placeholder={t('labs.proxy_directory.modal.paste_placeholder')}
                  autoComplete="new-password"
                  spellCheck={false}
                  disabled={saving}
                  data-testid="proxy-form-paste-input"
                />
                <Button
                  variant="secondary"
                  size="sm"
                  onClick={handleParsePaste}
                  disabled={saving}
                  data-testid="proxy-form-parse-btn"
                >
                  {t('labs.proxy_directory.modal.parse_action')}
                </Button>
              </div>
              <p className={styles.pasteHint}>{t('labs.proxy_directory.modal.paste_hint')}</p>
              {formModal.parsedNoticeKey ? (
                <p
                  className={styles.parsedNotice}
                  role="status"
                  data-testid="proxy-form-parsed-notice"
                >
                  <IconCheck size={13} aria-hidden="true" />
                  <span>{t(formModal.parsedNoticeKey)}</span>
                </p>
              ) : null}
              {formModal.pasteErrorKey ? (
                <div className={styles.credError} role="alert" data-testid="proxy-form-paste-error">
                  <IconTriangleAlert size={14} aria-hidden="true" />
                  <span>{t(formModal.pasteErrorKey)}</span>
                </div>
              ) : null}
            </div>

            <Input
              label={t('labs.proxy_directory.modal.name_label')}
              value={formModal.name}
              onChange={(event) => updateForm({ name: event.target.value })}
              placeholder={t('labs.proxy_directory.modal.name_placeholder')}
              disabled={saving}
              data-testid="proxy-form-name"
            />

            <div className={styles.fieldGrid}>
              <div className={styles.fieldBlock}>
                <span className={styles.fieldLabel}>
                  {t('labs.proxy_directory.modal.scheme_label')}
                </span>
                <Select
                  value={formModal.scheme}
                  options={schemeOptions}
                  onChange={(next) => {
                    if (isProxyScheme(next)) {
                      updateForm({ scheme: next });
                    }
                  }}
                  disabled={saving}
                  ariaLabel={t('labs.proxy_directory.modal.scheme_label')}
                />
              </div>
              <div className={styles.fieldBlock}>
                <label className={styles.fieldLabel} htmlFor="proxy-form-host-input">
                  {t('labs.proxy_directory.modal.host_label')}
                </label>
                <input
                  id="proxy-form-host-input"
                  type="text"
                  className="input"
                  value={formModal.host}
                  onChange={(event) => updateForm({ host: event.target.value })}
                  placeholder={t('labs.proxy_directory.modal.host_placeholder')}
                  autoComplete="off"
                  spellCheck={false}
                  disabled={saving}
                  data-testid="proxy-form-host"
                />
              </div>
              <div className={styles.fieldBlock}>
                <label className={styles.fieldLabel} htmlFor="proxy-form-port-input">
                  {t('labs.proxy_directory.modal.port_label')}
                </label>
                <input
                  id="proxy-form-port-input"
                  type="text"
                  inputMode="numeric"
                  className="input"
                  value={formModal.port}
                  onChange={(event) => updateForm({ port: event.target.value })}
                  placeholder={t('labs.proxy_directory.modal.port_placeholder')}
                  autoComplete="off"
                  disabled={saving}
                  data-testid="proxy-form-port"
                />
              </div>
            </div>

            <div className={styles.credSection}>
              <div className={styles.fieldBlock}>
                <span className={styles.fieldLabel}>
                  {t('labs.proxy_directory.modal.cred_mode_label')}
                </span>
                <Select
                  value={formModal.credentialMode}
                  options={credentialModeOptions}
                  onChange={(next) => {
                    if (!isCredentialMode(next)) return;
                    updateForm({
                      credentialMode: next,
                      ...(next === 'keep' || next === 'clear' || next === 'none'
                        ? { username: '', password: '' }
                        : {}),
                    });
                  }}
                  disabled={saving}
                  ariaLabel={t('labs.proxy_directory.modal.cred_mode_label')}
                />
              </div>

              {endpointChangeBlocked ? (
                <div
                  className={styles.credWarning}
                  role="alert"
                  data-testid="proxy-form-endpoint-change-warning"
                >
                  <IconTriangleAlert size={14} aria-hidden="true" />
                  <span>{t('labs.proxy_directory.modal.endpoint_change_creds_required')}</span>
                </div>
              ) : null}

              {showCredScopeWarning ? (
                <div className={styles.credWarning}>
                  <IconKey size={14} aria-hidden="true" />
                  <span>{t('labs.proxy_directory.modal.cred_scope_warning')}</span>
                </div>
              ) : null}

              {showCredInputs ? (
                <div className={styles.credGrid}>
                  <div className={styles.fieldBlock}>
                    <label className={styles.fieldLabel} htmlFor="proxy-form-username-input">
                      {t('labs.proxy_directory.modal.username_label')}
                    </label>
                    <input
                      id="proxy-form-username-input"
                      type="text"
                      className="input"
                      value={formModal.username}
                      onChange={(event) => updateForm({ username: event.target.value })}
                      placeholder={t('labs.proxy_directory.modal.username_placeholder')}
                      autoComplete="off"
                      spellCheck={false}
                      disabled={saving}
                      data-testid="proxy-form-username"
                    />
                  </div>
                  <div className={styles.fieldBlock}>
                    <label className={styles.fieldLabel} htmlFor="proxy-form-password-input">
                      {t('labs.proxy_directory.modal.password_label')}
                    </label>
                    <input
                      id="proxy-form-password-input"
                      type="password"
                      className="input"
                      value={formModal.password}
                      onChange={(event) => updateForm({ password: event.target.value })}
                      placeholder={t('labs.proxy_directory.modal.password_placeholder')}
                      autoComplete="new-password"
                      spellCheck={false}
                      disabled={saving}
                      data-testid="proxy-form-password"
                    />
                  </div>
                </div>
              ) : null}
            </div>

            <div className={styles.metaGrid}>
              <Input
                label={t('labs.proxy_directory.modal.tags_label')}
                value={formModal.tagsInput}
                onChange={(event) => updateForm({ tagsInput: event.target.value })}
                placeholder={t('labs.proxy_directory.modal.tags_placeholder')}
                hint={t('labs.proxy_directory.modal.tags_hint')}
                disabled={saving}
                data-testid="proxy-form-tags"
              />
              <Input
                label={t('labs.proxy_directory.modal.fallback_group_label')}
                value={formModal.fallbackGroup}
                onChange={(event) => updateForm({ fallbackGroup: event.target.value })}
                placeholder={t('labs.proxy_directory.modal.fallback_group_placeholder')}
                disabled={saving}
                data-testid="proxy-form-fallback-group"
              />
            </div>

            <div className={styles.fieldBlock}>
              <label className={styles.fieldLabel} htmlFor="proxy-form-note-input">
                {t('labs.proxy_directory.modal.note_label')}
              </label>
              <textarea
                id="proxy-form-note-input"
                className={styles.noteTextarea}
                value={formModal.note}
                onChange={(event) => updateForm({ note: event.target.value })}
                placeholder={t('labs.proxy_directory.modal.note_placeholder')}
                disabled={saving}
                data-testid="proxy-form-note"
              />
            </div>

            <ToggleSwitch
              checked={formModal.enabled}
              onChange={(nextChecked) => updateForm({ enabled: nextChecked })}
              label={t('labs.proxy_directory.modal.enabled_label')}
              disabled={saving}
            />

            {formModal.validationErrorKey ? (
              <div
                className={styles.credError}
                role="alert"
                data-testid="proxy-form-validation-error"
              >
                <IconTriangleAlert size={14} aria-hidden="true" />
                <span>{t(formModal.validationErrorKey)}</span>
              </div>
            ) : null}

            {formModal.submitWarningKey || formExpired ? (
              <div
                className={styles.credWarning}
                role="status"
                data-testid="proxy-form-submit-warning"
              >
                <IconTriangleAlert size={14} aria-hidden="true" />
                <span>{t(formModal.submitWarningKey ?? 'labs.proxy_directory.errors.lab_revision_conflict')}</span>
              </div>
            ) : null}

            {formModal.submitErrorKey ? (
              <div
                className={styles.credError}
                role="alert"
                data-testid="proxy-form-submit-error"
              >
                <IconTriangleAlert size={14} aria-hidden="true" />
                <span>{t(formModal.submitErrorKey)}</span>
              </div>
            ) : null}
          </div>
        ) : null}
      </Modal>

      <Modal
        open={deleteTarget !== null}
        title={t('labs.proxy_directory.delete_modal.title')}
        onClose={() => {
          setDeleteErrorKey(null);
          setDeleteTarget(null);
        }}
        closeDisabled={deletingId !== null}
        width={480}
        footer={
          <div className={styles.modalFooter}>
            <Button
              variant="secondary"
              size="sm"
              onClick={() => {
                setDeleteErrorKey(null);
                setDeleteTarget(null);
              }}
              disabled={deletingId !== null}
            >
              {t('common.cancel')}
            </Button>
            <Button
              variant="danger"
              size="sm"
              onClick={() => void handleConfirmDelete()}
              loading={deletingId !== null}
              disabled={deleteExpired}
              data-testid="proxy-delete-confirm-btn"
            >
              {t('labs.proxy_directory.delete_modal.confirm')}
            </Button>
          </div>
        }
      >
        {deleteTarget ? (
          <div className={styles.modalForm} data-testid="proxy-delete-modal">
            <p className={styles.deleteMessage}>
              {t('labs.proxy_directory.delete_modal.message', {
                name: deleteTarget.name,
                url: deleteTarget.display_url,
              })}
            </p>
            {deleteErrorKey || deleteExpired ? (
              <div className={styles.credError} role="alert" data-testid="proxy-delete-error">
                <IconTriangleAlert size={14} aria-hidden="true" />
                <span>{t(deleteErrorKey ?? 'labs.proxy_directory.errors.lab_revision_conflict')}</span>
              </div>
            ) : null}
          </div>
        ) : null}
      </Modal>
    </div>
  );
}

export default ProxyDirectoryPage;
