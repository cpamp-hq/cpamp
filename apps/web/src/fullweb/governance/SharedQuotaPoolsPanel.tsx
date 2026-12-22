// Shared quota pools panel. Pools combine quota usage across several
// canonical API keys. Every rule uses the shared-pool enforcement subset:
// soft on request|token, hard on request only with a rolling limit <= 10,000.
import { useCallback, useEffect, useId, useMemo, useRef, useState, type FormEvent } from 'react';
import { Button } from '@/components/ui/Button';
import { Drawer } from '@/components/ui/Drawer';
import { Modal } from '@/components/ui/Modal';
import { useNotificationStore } from '@/stores/useNotificationStore';
import {
  governanceEnforcementKey,
  governanceMetricKey,
  governanceText as g,
  governanceWindowKey,
} from '../../i18n/governanceWorkspace';
import { keyWorkspaceText as k } from '../../i18n/freshKeyWorkspace';
import { fullWebText as t } from '../../i18n/fullweb';
import {
  formatGovernanceError,
  type CreatePoolRequest,
  type GovernanceApi,
  type GovernanceDurability,
  type GovernanceEnforcement,
  type GovernanceMetric,
  type GovernanceWindowKind,
  type PoolView,
  type QuotaRuleView,
  type QuotaWindowSpec,
  type UpdatePoolRequest,
} from '../governanceApi';
import { keyDisplayName, type Key } from '../freshKeyMetadata';
import { PublicApiError, type PublicApiClient } from '../publicApi';
import styles from './governance.module.scss';
import {
  formatDurationMs,
  formatLocalDateTimeInput,
  formatWindowSummary,
  parseAnchorAtMs,
} from './governanceFormat';
import { parseStrictSafeInt } from './governanceNumeric';

export interface SharedQuotaPoolsPanelProps {
  api: GovernanceApi;
  client: PublicApiClient;
  lang: string;
  readOnly: boolean;
  onNavigateToKey?: (apiKeyId: string) => void;
  onDataChanged?: () => void;
  /** Hide the panel-level refresh control when a parent workspace renders one. */
  hideRefreshButton?: boolean;
  /** Increment to trigger a reload from the parent workspace refresh control. */
  refreshTrigger?: number;
}

const MAX_POOL_RULES = 16;
const MAX_POOL_NAME_LENGTH = 128;
const MAX_HARD_ROLLING_REQUEST_LIMIT = 10000;
const MAX_WINDOW_DURATION_MS = 366 * 24 * 60 * 60 * 1000;
const MAX_CALENDAR_MONTHS = 12;
const MAX_POOL_MEMBERS = 1024;
const MAX_POOLS_PER_KEY = 8;

type ViewMode = 'table' | 'cards';
type StateFilter = 'all' | 'active' | 'disabled';

type PoolRuleDraft = {
  key: string;
  id?: string;
  metric: GovernanceMetric;
  enforcement: GovernanceEnforcement;
  durability: GovernanceDurability;
  limitValue: string;
  modelSelector: string;
  windowKind: GovernanceWindowKind;
  windowMode: 'duration' | 'calendar';
  durationMs: string;
  calendarMonths: string;
  anchorAtMs: string;
  originalAnchorAtMs?: number;
  originalAnchorText?: string;
  timezone: string;
};

type PoolEditorState =
  | { mode: 'create'; draftName: string; rules: PoolRuleDraft[] }
  | { mode: 'edit'; pool: PoolView; draftName: string; rules: PoolRuleDraft[] };

let draftSeq = 0;
function nextDraftKey(): string {
  draftSeq += 1;
  return `pool-draft-${draftSeq}`;
}

function numToText(value: number | undefined): string {
  if (value === undefined || !Number.isFinite(value)) return '';
  return String(value);
}

function emptyPoolRule(): PoolRuleDraft {
  return {
    key: nextDraftKey(),
    metric: 'request',
    enforcement: 'soft',
    durability: 'none',
    limitValue: '',
    modelSelector: '',
    windowKind: 'rolling',
    windowMode: 'duration',
    durationMs: '60000',
    calendarMonths: '',
    anchorAtMs: '',
    timezone: '',
  };
}

function draftFromRule(rule: QuotaRuleView): PoolRuleDraft {
  const enforcement: GovernanceEnforcement =
    rule.enforcement === 'hard' ? 'hard' : 'soft';
  const durability: GovernanceDurability =
    enforcement === 'hard'
      ? rule.durability === 'crash_durable'
        ? 'crash_durable'
        : 'runtime_local'
      : 'none';
  return {
    key: nextDraftKey(),
    ...(rule.id ? { id: rule.id } : {}),
    metric: rule.metric === 'token' ? 'token' : 'request',
    enforcement,
    durability,
    limitValue: numToText(rule.limitValue),
    modelSelector: rule.modelSelector ?? '',
    windowKind: rule.window.kind,
    windowMode:
      (rule.window.kind === 'fixed' || rule.window.kind === 'first_use') &&
      rule.window.calendarMonths !== undefined &&
      rule.window.calendarMonths > 0
        ? 'calendar'
        : 'duration',
    durationMs: numToText(rule.window.durationMs),
    calendarMonths: numToText(rule.window.calendarMonths),
    anchorAtMs: formatLocalDateTimeInput(rule.window.anchorAtMs),
    ...(rule.window.anchorAtMs !== undefined
      ? {
          originalAnchorAtMs: rule.window.anchorAtMs,
          originalAnchorText: formatLocalDateTimeInput(rule.window.anchorAtMs),
        }
      : {}),
    timezone: rule.window.timezone ?? '',
  };
}

/** Pool rules accept only the request|token soft/hard subset. */
function allowedPoolEnforcements(metric: GovernanceMetric): GovernanceEnforcement[] {
  return metric === 'token' ? ['soft'] : ['soft', 'hard'];
}

const DURATION_PRESETS: ReadonlyArray<{
  ms: number;
  labelKey: 'durationPreset1m' | 'durationPreset1h' | 'durationPreset24h';
}> = [
  { ms: 60_000, labelKey: 'durationPreset1m' },
  { ms: 3_600_000, labelKey: 'durationPreset1h' },
  { ms: 86_400_000, labelKey: 'durationPreset24h' },
];

function resolvePoolRuleAnchorAtMs(rule: PoolRuleDraft): number | undefined {
  if (
    rule.originalAnchorAtMs !== undefined &&
    rule.originalAnchorText !== undefined &&
    rule.anchorAtMs.trim() === rule.originalAnchorText
  ) {
    return rule.originalAnchorAtMs;
  }
  return parseAnchorAtMs(rule.anchorAtMs);
}

/** Build the message for one draft rule, or null when it is valid. */
function validateRuleDraft(rule: PoolRuleDraft, index: number, lang: string): string | null {
  const label = g(lang, 'ruleLabel', { index: index + 1 });
  if (rule.metric !== 'request' && rule.metric !== 'token') {
    return `${label}: ${g(lang, 'errorInvalidRequestGeneric')}`;
  }
  if (rule.metric === 'token' && rule.enforcement === 'hard') {
    return `${label}: ${g(lang, 'errorInvalidRequestGeneric')}`;
  }
  if (rule.enforcement !== 'soft' && rule.enforcement !== 'hard') {
    return `${label}: ${g(lang, 'errorInvalidRequestGeneric')}`;
  }
  if (rule.enforcement === 'hard' && rule.metric !== 'request') {
    return `${label}: ${g(lang, 'errorInvalidRequestGeneric')}`;
  }
  if (rule.enforcement === 'hard' && rule.durability === 'none') {
    return `${label}: ${g(lang, 'errorInvalidRequestGeneric')}`;
  }
  const limit = parseStrictSafeInt(rule.limitValue, {
    min: 1,
    max: Number.MAX_SAFE_INTEGER,
  });
  if (limit === undefined || Number.isNaN(limit)) {
    return `${g(lang, 'ruleLabel', { index: index + 1 })}: ${g(lang, 'quotaRuleLimit')} — ${g(lang, 'poolRuleLimitRequired')}`;
  }
  if (
    rule.enforcement === 'hard' &&
    rule.windowKind === 'rolling' &&
    limit > MAX_HARD_ROLLING_REQUEST_LIMIT
  ) {
    return `${label}: ${g(lang, 'errorInvalidRequestGeneric')}`;
  }
  if (rule.modelSelector.trim() && /\s/.test(rule.modelSelector.trim())) {
    return `${label}: ${g(lang, 'modelSelector')} — ${g(lang, 'errorInvalidRequestGeneric')}`;
  }
  if (rule.windowKind === 'lifetime') return null;
  if (rule.windowKind === 'rolling') {
    const duration = parseStrictSafeInt(rule.durationMs, {
      min: 1,
      max: MAX_WINDOW_DURATION_MS,
    });
    if (duration === undefined || Number.isNaN(duration)) {
      return `${label}: ${g(lang, 'windowDurationMs')} — ${g(lang, 'errorInvalidRequestGeneric')}`;
    }
    return null;
  }
  // fixed and first_use: duration or calendar months + IANA timezone; fixed
  // additionally requires an anchor time.
  const durationText = rule.durationMs.trim();
  const calendarText = rule.calendarMonths.trim();
  let hasDuration = false;
  if (durationText !== '') {
    const duration = parseStrictSafeInt(durationText, {
      min: 1,
      max: MAX_WINDOW_DURATION_MS,
    });
    hasDuration = duration !== undefined && !Number.isNaN(duration);
    if (hasDuration && calendarText !== '') hasDuration = false;
  }
  let hasCalendar = false;
  if (!hasDuration && calendarText !== '') {
    const calendar = parseStrictSafeInt(calendarText, { min: 1, max: MAX_CALENDAR_MONTHS });
    const timezone = rule.timezone.trim();
    hasCalendar =
      calendar !== undefined && !Number.isNaN(calendar) && timezone !== '' && timezone !== 'Local';
  }
  if (!hasDuration && !hasCalendar) {
    return `${label}: ${g(lang, 'windowDurationMs')} — ${g(lang, 'errorInvalidRequestGeneric')}`;
  }
  const anchorText = rule.anchorAtMs.trim();
  const anchor = resolvePoolRuleAnchorAtMs(rule);
  if (rule.windowKind === 'fixed') {
    if (anchor === undefined) {
      return `${label}: ${g(lang, 'windowAnchorAtMs')} — ${g(lang, 'errorInvalidRequestGeneric')}`;
    }
  } else if (anchorText !== '') {
    return `${label}: ${g(lang, 'windowAnchorAtMs')} — ${g(lang, 'errorInvalidRequestGeneric')}`;
  }
  return null;
}

function buildRuleWindow(rule: PoolRuleDraft): QuotaWindowSpec {
  if (rule.windowKind === 'lifetime') return { kind: 'lifetime' };
  const duration = parseStrictSafeInt(rule.durationMs, {
    min: 1,
    max: MAX_WINDOW_DURATION_MS,
  });
  const calendar = parseStrictSafeInt(rule.calendarMonths, { min: 1, max: MAX_CALENDAR_MONTHS });
  const anchor = resolvePoolRuleAnchorAtMs(rule);
  const window: QuotaWindowSpec = { kind: rule.windowKind };
  if (rule.windowKind === 'rolling') {
    if (duration !== undefined && !Number.isNaN(duration)) window.durationMs = duration;
    return window;
  }
  if (duration !== undefined && !Number.isNaN(duration)) {
    window.durationMs = duration;
  } else if (calendar !== undefined && !Number.isNaN(calendar)) {
    window.calendarMonths = calendar;
    if (rule.timezone.trim()) window.timezone = rule.timezone.trim();
  }
  if (rule.windowKind === 'fixed' && anchor !== undefined) {
    window.anchorAtMs = anchor;
  }
  return window;
}

/** Convert a validated draft into the wire rule shape. */
export function buildPoolRulePayload(rule: PoolRuleDraft): QuotaRuleView {
  const payload: QuotaRuleView = {
    ...(rule.id ? { id: rule.id } : {}),
    metric: rule.metric,
    enforcement: rule.enforcement,
    action: 'reject',
    durability: rule.enforcement === 'hard' ? rule.durability : 'none',
    limitValue: parseStrictSafeInt(rule.limitValue, {
      min: 1,
      max: Number.MAX_SAFE_INTEGER,
    }) as number,
    ...(rule.modelSelector.trim() ? { modelSelector: rule.modelSelector.trim() } : {}),
    window: buildRuleWindow(rule),
  };
  return payload;
}

function ruleWindowLabel(lang: string, window: QuotaWindowSpec): string {
  return formatWindowSummary(window, lang);
}

function poolTone(state: string): 'success' | 'neutral' {
  return state === 'active' ? 'success' : 'neutral';
}

function poolStateLabel(lang: string, state: string): string {
  return state === 'active' ? g(lang, 'active') : g(lang, 'disabled');
}

function poolMemberCountLabel(lang: string, count: number): string {
  return count === 1 ? g(lang, 'poolMemberCountOne') : g(lang, 'poolMemberCount', { count });
}

export function SharedQuotaPoolsPanel({
  api,
  client,
  lang,
  readOnly,
  onNavigateToKey,
  onDataChanged,
  hideRefreshButton = false,
  refreshTrigger = 0,
}: SharedQuotaPoolsPanelProps) {
  const [pools, setPools] = useState<PoolView[]>([]);
  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState('');
  const [actionError, setActionError] = useState('');
  const [notice, setNotice] = useState('');
  const [search, setSearch] = useState('');
  const [stateFilter, setStateFilter] = useState<StateFilter>('all');
  const [viewMode, setViewMode] = useState<ViewMode>('table');
  const [keys, setKeys] = useState<Key[]>([]);
  const [keysLoaded, setKeysLoaded] = useState(false);

  const [selectedPoolId, setSelectedPoolId] = useState<string | null>(null);
  const [detailPool, setDetailPool] = useState<PoolView | null>(null);
  const [detailLoading, setDetailLoading] = useState(false);
  const [detailError, setDetailError] = useState('');
  const [addMemberKeyId, setAddMemberKeyId] = useState('');
  const [memberBusyKeyId, setMemberBusyKeyId] = useState('');
  const [stateBusy, setStateBusy] = useState(false);
  const [deleteBusy, setDeleteBusy] = useState(false);

  const [editor, setEditor] = useState<PoolEditorState | null>(null);
  const [editorError, setEditorError] = useState('');
  const [editorSaving, setEditorSaving] = useState(false);
  const [deleteTarget, setDeleteTarget] = useState<PoolView | null>(null);

  const idPrefix = useId();
  const searchInputId = `${idPrefix}-pool-search`;
  const mountedRef = useRef(true);
  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  // Out-of-order guard for the pool detail drawer: a late response for an
  // older selection or an invalidated request must never overwrite the drawer.
  const poolsSeqRef = useRef(0);
  const detailSeqRef = useRef(0);
  const selectedPoolIdRef = useRef<string | null>(selectedPoolId);
  // Keep the ref synchronized during render so a mutation that resolves before
  // the selection effect runs already observes the newest selection.
  selectedPoolIdRef.current = selectedPoolId;

  const loadPools = useCallback(async () => {
    const seq = (poolsSeqRef.current += 1);
    setLoading(true);
    setLoadError('');
    try {
      const list = await api.listPools();
      if (!mountedRef.current || seq !== poolsSeqRef.current) return;
      setPools(list);
    } catch (err) {
      if (!mountedRef.current || seq !== poolsSeqRef.current) return;
      setLoadError(formatGovernanceError(err, lang));
    } finally {
      if (mountedRef.current && seq === poolsSeqRef.current) setLoading(false);
    }
  }, [api, lang]);

  useEffect(() => {
    void loadPools();
  }, [loadPools]);

  const loadKeys = useCallback(async () => {
    try {
      const result = await client.get<{ keys: Key[] }>('api-keys', api.credential);
      if (!mountedRef.current) return;
      setKeys(Array.isArray(result?.keys) ? result.keys : []);
      setKeysLoaded(true);
    } catch {
      // Member names fall back to the API key id; the pool itself still works.
      if (mountedRef.current) setKeysLoaded(true);
    }
  }, [api.credential, client]);

  const refreshAllRef = useRef<() => void>(() => undefined);
  refreshAllRef.current = () => {
    void loadPools();
    void loadKeys();
  };
  const lastRefreshTriggerRef = useRef(refreshTrigger);
  useEffect(() => {
    if (refreshTrigger === lastRefreshTriggerRef.current) return;
    lastRefreshTriggerRef.current = refreshTrigger;
    if (refreshTrigger > 0) refreshAllRef.current();
  }, [refreshTrigger]);

  const keyById = useMemo(() => new Map(keys.map((key) => [key.id, key] as const)), [keys]);

  function keyLabel(keyId: string): string {
    const record = keyById.get(keyId);
    if (!record) return keyId;
    return keyDisplayName(
      record,
      k('installerOrigin'),
      k('adoptedOrigin'),
      t('keysUnnamed')
    );
  }

  const detailPoolId = detailPool?.id ?? null;
  const loadDetail = useCallback(
    async (poolId: string): Promise<boolean> => {
      // A request for a pool that is no longer selected must neither bump the
      // sequence nor touch the drawer's loading/error state for the new pool.
      if (selectedPoolIdRef.current !== poolId) return false;
      const seq = ++detailSeqRef.current;
      setDetailLoading(true);
      setDetailError('');
      try {
        const full = await api.getPool(poolId);
        if (
          !mountedRef.current ||
          detailSeqRef.current !== seq ||
          selectedPoolIdRef.current !== poolId
        ) {
          return false;
        }
        setDetailPool(full);
        return true;
      } catch (err) {
        if (
          !mountedRef.current ||
          detailSeqRef.current !== seq ||
          selectedPoolIdRef.current !== poolId
        ) {
          return false;
        }
        setDetailError(formatGovernanceError(err, lang));
        return false;
      } finally {
        if (
          mountedRef.current &&
          detailSeqRef.current === seq &&
          selectedPoolIdRef.current === poolId
        ) {
          setDetailLoading(false);
        }
      }
    },
    [api, lang]
  );

  // Explicit retry after a failed detail load: drop the stale snapshot so the
  // drawer shows the loading row and member controls stay disabled while the
  // fresh request is in flight.
  function retryDetail() {
    setDetailPool(null);
    setDetailError('');
    if (selectedPoolId) void loadDetail(selectedPoolId);
  }

  useEffect(() => {
    // Invalidate any in-flight detail request regardless of whether the drawer
    // closes or switches pools.
    selectedPoolIdRef.current = selectedPoolId;
    detailSeqRef.current += 1;
    setDetailPool(null);
    setDetailError('');
    setAddMemberKeyId('');
    setActionError('');
    if (!selectedPoolId) {
      setDetailLoading(false);
      return;
    }
    void loadDetail(selectedPoolId);
  }, [selectedPoolId, loadDetail]);

  useEffect(() => {
    if (!detailPoolId) return;
    if (!keysLoaded) void loadKeys();
  }, [detailPoolId, keysLoaded, loadKeys]);

  const filteredPools = useMemo(() => {
    const query = search.trim().toLocaleLowerCase();
    return pools.filter(
      (pool) =>
        (stateFilter === 'all' || pool.state === stateFilter) &&
        (!query ||
          pool.name.toLocaleLowerCase().includes(query) ||
          pool.id.toLocaleLowerCase().includes(query))
    );
  }, [pools, search, stateFilter]);

  function applyPoolUpdate(updated: PoolView) {
    setPools((current) =>
      current.map((pool) => (pool.id === updated.id ? updated : pool))
    );
    setDetailPool((current) =>
      current && current.id === updated.id
        ? { ...updated, memberIds: updated.memberIds ?? current.memberIds }
        : current
    );
    onDataChanged?.();
  }

  function toastSuccess(message: string) {
    useNotificationStore.getState().showNotification(message, 'success');
  }

  async function togglePoolState(pool: PoolView) {
    if (readOnly) return;
    setStateBusy(true);
    setActionError('');
    setNotice('');
    try {
      const nextState = pool.state === 'active' ? 'disabled' : 'active';
      const updated = await api.setPoolState(pool.id, {
        expectedRevision: pool.revision,
        state: nextState,
      });
      if (!mountedRef.current) return;
      applyPoolUpdate(updated);
      setNotice(updated.state === 'active' ? g(lang, 'poolStateActivate') : g(lang, 'poolStateDeactivate'));
      toastSuccess(updated.state === 'active' ? g(lang, 'poolEnabled') : g(lang, 'poolDisabled'));
    } catch (err) {
      if (!mountedRef.current) return;
      setActionError(formatGovernanceError(err, lang));
    } finally {
      if (mountedRef.current) setStateBusy(false);
    }
  }

  async function addMember() {
    if (readOnly || !activeDetail || !addMemberKeyId || detailLoading) return;
    setActionError('');
    setNotice('');
    if (activeDetail.memberCount >= MAX_POOL_MEMBERS) {
      setActionError(g(lang, 'errorPoolLimitExceeded'));
      return;
    }
    const targetPoolId = activeDetail.id;
    const keyToAdd = addMemberKeyId;
    setMemberBusyKeyId(keyToAdd);
    try {
      await api.addPoolMember(targetPoolId, keyToAdd);
      if (!mountedRef.current) return;
      // Always refresh the list, even if the drawer moved on; only mutate the
      // drawer when the same pool is still selected.
      void loadPools();
      onDataChanged?.();
      if (selectedPoolIdRef.current !== targetPoolId) return;
      setAddMemberKeyId('');
      // The mutation response does not carry the authoritative member list;
      // reload the pool and only confirm success once that reload succeeds.
      const reloaded = await loadDetail(targetPoolId);
      if (!mountedRef.current || selectedPoolIdRef.current !== targetPoolId) return;
      if (reloaded) {
        setNotice(g(lang, 'poolAddMemberSuccess'));
        toastSuccess(g(lang, 'poolAddMemberSuccess'));
      }
    } catch (err) {
      if (!mountedRef.current || selectedPoolIdRef.current !== targetPoolId) return;
      if (err instanceof PublicApiError && err.code === 'governance_pool_limit_exceeded') {
        setActionError(
          `${g(lang, 'errorPoolLimitExceeded')} ${g(lang, 'poolLimitExceededDetail', {
            pools: MAX_POOLS_PER_KEY,
            members: MAX_POOL_MEMBERS,
          })}`
        );
      } else {
        setActionError(formatGovernanceError(err, lang));
      }
    } finally {
      if (mountedRef.current) setMemberBusyKeyId('');
    }
  }

  async function removeMember(keyId: string) {
    if (readOnly || !activeDetail || detailLoading) return;
    setActionError('');
    setNotice('');
    const targetPoolId = activeDetail.id;
    setMemberBusyKeyId(keyId);
    try {
      await api.removePoolMember(targetPoolId, keyId);
      if (!mountedRef.current) return;
      void loadPools();
      onDataChanged?.();
      if (selectedPoolIdRef.current !== targetPoolId) return;
      const reloaded = await loadDetail(targetPoolId);
      if (!mountedRef.current || selectedPoolIdRef.current !== targetPoolId) return;
      if (reloaded) {
        setNotice(g(lang, 'poolRemoveMemberSuccess'));
        toastSuccess(g(lang, 'poolRemoveMemberSuccess'));
      }
    } catch (err) {
      if (!mountedRef.current || selectedPoolIdRef.current !== targetPoolId) return;
      setActionError(formatGovernanceError(err, lang));
    } finally {
      if (mountedRef.current) setMemberBusyKeyId('');
    }
  }

  async function confirmDeletePool() {
    if (readOnly || !deleteTarget || deleteBusy) return;
    setActionError('');
    setNotice('');
    if (deleteTarget.memberCount > 0) {
      setActionError(g(lang, 'poolDeleteGuardMembers', { count: deleteTarget.memberCount }));
      setDeleteTarget(null);
      return;
    }
    setDeleteBusy(true);
    try {
      await api.deletePool(deleteTarget.id, deleteTarget.revision);
      if (!mountedRef.current) return;
      const removedId = deleteTarget.id;
      setDeleteTarget(null);
      setPools((current) => current.filter((pool) => pool.id !== removedId));
      if (selectedPoolId === removedId) {
        setSelectedPoolId(null);
        setDetailPool(null);
      }
      onDataChanged?.();
      toastSuccess(g(lang, 'poolDeleted'));
    } catch (err) {
      if (!mountedRef.current) return;
      setDeleteTarget(null);
      setActionError(formatGovernanceError(err, lang));
    } finally {
      if (mountedRef.current) setDeleteBusy(false);
    }
  }

  function openCreate() {
    if (readOnly) return;
    setEditorError('');
    setEditor({ mode: 'create', draftName: '', rules: [emptyPoolRule()] });
  }

  function openEdit(pool: PoolView) {
    if (readOnly) return;
    const rules = pool.rules.length > 0 ? pool.rules.map(draftFromRule) : [emptyPoolRule()];
    for (const draft of rules) {
      // A fixed/first_use rule defined by calendar months keeps the calendar
      // editor active; everything else starts on duration.
      if (
        (draft.windowKind === 'fixed' || draft.windowKind === 'first_use') &&
        draft.calendarMonths.trim() !== ''
      ) {
        draft.durationMs = '';
      } else if (
        draft.windowKind === 'fixed' ||
        draft.windowKind === 'first_use' ||
        draft.windowKind === 'rolling'
      ) {
        draft.calendarMonths = '';
        if (draft.windowKind !== 'rolling') draft.timezone = '';
      }
    }
    setEditorError('');
    setEditor({
      mode: 'edit',
      pool,
      draftName: pool.name,
      rules,
    });
  }

  function updateEditorRule(key: string, patch: Partial<PoolRuleDraft>) {
    setEditor((current) => {
      if (!current) return current;
      return {
        ...current,
        rules: current.rules.map((rule) => {
          if (rule.key !== key) return rule;
          const next = { ...rule, ...patch };
          // Keep the enforcement subset legal when the metric changes.
          if (patch.metric !== undefined && patch.metric === 'token') {
            next.enforcement = 'soft';
            next.durability = 'none';
          }
          if (patch.enforcement !== undefined) {
            next.durability =
              next.enforcement === 'hard' ? next.durability === 'crash_durable' ? 'crash_durable' : 'runtime_local' : 'none';
          }
          if (patch.windowKind !== undefined && patch.windowKind !== 'fixed') {
            next.anchorAtMs = '';
            next.originalAnchorAtMs = undefined;
            next.originalAnchorText = undefined;
          }
          if (patch.windowKind !== undefined && patch.windowKind === 'lifetime') {
            next.windowMode = 'duration';
            next.durationMs = '';
            next.calendarMonths = '';
            next.timezone = '';
          }
          if (patch.windowKind !== undefined && patch.windowKind === 'rolling') {
            next.windowMode = 'duration';
            next.calendarMonths = '';
            next.timezone = '';
          }
          if (patch.windowMode === 'duration') {
            next.calendarMonths = '';
            next.timezone = '';
          } else if (patch.windowMode === 'calendar') {
            next.durationMs = '';
          }
          // Switching a fixed/first_use rule to duration clears the calendar
          // fields so the two modes never conflict on submit.
          if (patch.durationMs !== undefined && patch.durationMs.trim() !== '') {
            next.windowMode = 'duration';
            next.calendarMonths = '';
            if (next.windowKind === 'fixed' || next.windowKind === 'first_use') {
              next.timezone = '';
            }
          }
          // A calendar-month fixed/first_use rule must not carry a duration.
          if (patch.calendarMonths !== undefined && patch.calendarMonths.trim() !== '') {
            next.windowMode = 'calendar';
            next.durationMs = '';
          }
          return next;
        }),
      };
    });
  }

  function addEditorRule() {
    setEditor((current) => {
      if (!current || current.rules.length >= MAX_POOL_RULES) return current;
      return { ...current, rules: [...current.rules, emptyPoolRule()] };
    });
  }

  function removeEditorRule(key: string) {
    setEditor((current) => {
      if (!current) return current;
      return { ...current, rules: current.rules.filter((rule) => rule.key !== key) };
    });
  }

  function closeEditor() {
    if (editorSaving) return;
    setEditor(null);
    setEditorError('');
  }

  async function submitEditor(event?: FormEvent) {
    event?.preventDefault();
    if (!editor || readOnly || editorSaving) return;
    setEditorError('');
    const name = editor.draftName.trim();
    if (!name) {
      setEditorError(g(lang, 'poolNameRequired'));
      return;
    }
    if (name.length > MAX_POOL_NAME_LENGTH) {
      setEditorError(g(lang, 'errorInvalidRequestGeneric'));
      return;
    }
    if (editor.rules.length < 1 || editor.rules.length > MAX_POOL_RULES) {
      setEditorError(g(lang, 'poolLimitNote'));
      return;
    }
    for (let index = 0; index < editor.rules.length; index += 1) {
      const error = validateRuleDraft(editor.rules[index], index, lang);
      if (error) {
        setEditorError(error);
        return;
      }
    }
    const rules = editor.rules.map(buildPoolRulePayload);
    setEditorSaving(true);
    try {
      if (editor.mode === 'create') {
        const body: CreatePoolRequest = { name, rules };
        const created = await api.createPool(body);
        if (!mountedRef.current) return;
        setPools((current) => [...current, created]);
        setEditor(null);
        onDataChanged?.();
        toastSuccess(g(lang, 'poolCreated'));
      } else {
        const body: UpdatePoolRequest = {
          expectedRevision: editor.pool.revision,
          name,
          rules,
        };
        const updated = await api.updatePool(editor.pool.id, body);
        if (!mountedRef.current) return;
        applyPoolUpdate(updated);
        setEditor(null);
        toastSuccess(g(lang, 'poolUpdated'));
      }
    } catch (err) {
      if (!mountedRef.current) return;
      setEditorError(formatGovernanceError(err, lang));
    } finally {
      if (mountedRef.current) setEditorSaving(false);
    }
  }

  const activeDetail = detailPool && detailPool.id === selectedPoolId ? detailPool : null;

  const availableKeys = useMemo(() => {
    const members = new Set(activeDetail?.memberIds ?? []);
    return keys.filter(
      (key) =>
        key.lifecycle !== 'superseded' &&
        key.runtimeState !== 'revoked_observed' &&
        key.revokedAtMs === undefined &&
        !members.has(key.id)
    );
  }, [keys, activeDetail]);

  const selectedPoolSummary = selectedPoolId
    ? pools.find((pool) => pool.id === selectedPoolId) ?? null
    : null;
  const detailMembers = activeDetail?.memberIds ?? [];
  const showDetail = selectedPoolId !== null;

  return (
    <div className={styles.page} data-testid="shared-quota-pools-panel">
      <div className={styles.card}>
        <div className={styles.cardHeader}>
          <div>
            <h2 className={styles.cardTitle}>{g(lang, 'tabPools')}</h2>
            <p className={styles.cardHelp}>{g(lang, 'poolLimitNote')}</p>
          </div>
          <div className={styles.badgeRow}>
            {!hideRefreshButton && (
              <Button
                variant="secondary"
                size="sm"
                onClick={() => refreshAllRef.current()}
                disabled={loading}
              >
                {g(lang, 'refresh')}
              </Button>
            )}
            <Button
              variant="primary"
              size="sm"
              onClick={openCreate}
              disabled={readOnly || loading}
              title={readOnly ? g(lang, 'statusEmbeddedDisabled') : undefined}
            >
              {g(lang, 'poolCreateAction')}
            </Button>
          </div>
        </div>

        <div className={styles.cardBody}>
          {actionError && (
            <div className={`${styles.banner} ${styles.bannerDanger}`} role="alert">
              <p className={styles.bannerText}>{actionError}</p>
            </div>
          )}
          {notice && (
            <div className={`${styles.banner} ${styles.bannerSuccess}`} role="status">
              <p className={styles.bannerText}>{notice}</p>
            </div>
          )}
          {loadError && (
            <div className={`${styles.banner} ${styles.bannerDanger}`} role="alert">
              <p className={styles.bannerText}>{loadError}</p>
              <div className={styles.bannerActions}>
                <Button size="sm" variant="secondary" onClick={() => void loadPools()}>
                  {g(lang, 'retry')}
                </Button>
              </div>
            </div>
          )}

          <div className={styles.controlBar}>
            <div className={styles.field}>
              <input
                id={searchInputId}
                className={styles.input}
                type="search"
                value={search}
                onChange={(event) => setSearch(event.target.value)}
                placeholder={g(lang, 'poolSearchPlaceholder')}
                aria-label={g(lang, 'poolSearchPlaceholder')}
              />
            </div>
            <div className={styles.tabList} role="group" aria-label={g(lang, 'state')}>
              {(['all', 'active', 'disabled'] as const).map((filter) => (
                <button
                  key={filter}
                  type="button"
                  className={`${styles.tab} ${stateFilter === filter ? styles.tabActive : ''}`}
                  onClick={() => setStateFilter(filter)}
                  data-testid={`pool-filter-${filter}`}
                >
                  {filter === 'all'
                    ? g(lang, 'filterAll')
                    : filter === 'active'
                      ? g(lang, 'active')
                      : g(lang, 'disabled')}
                </button>
              ))}
            </div>
            <div className={styles.controlSpacer} />
            <div className={styles.tabList}>
              <button
                type="button"
                className={`${styles.tab} ${viewMode === 'table' ? styles.tabActive : ''}`}
                onClick={() => setViewMode('table')}
                data-testid="pool-view-table"
              >
                {g(lang, 'poolViewTable')}
              </button>
              <button
                type="button"
                className={`${styles.tab} ${viewMode === 'cards' ? styles.tabActive : ''}`}
                onClick={() => setViewMode('cards')}
                data-testid="pool-view-cards"
              >
                {g(lang, 'poolViewCards')}
              </button>
            </div>
          </div>

          {loading ? (
            <div className={styles.loadingRow}>
              <span className={styles.spinner} aria-hidden="true" />
              {g(lang, 'loading')}
            </div>
          ) : filteredPools.length === 0 ? (
            <div className={styles.emptyState} data-testid="pools-empty">
              <p className={styles.emptyTitle}>{g(lang, 'emptyPools')}</p>
              <p className={styles.emptyHelp}>{g(lang, 'emptyPoolsHelp')}</p>
            </div>
          ) : viewMode === 'table' ? (
            <div className={styles.tableWrap}>
              <table className={`${styles.table} ${styles.poolTable}`}>
                <thead>
                  <tr>
                    <th>{g(lang, 'name')}</th>
                    <th>{g(lang, 'state')}</th>
                    <th>{g(lang, 'rules')}</th>
                    <th>{g(lang, 'members')}</th>
                    <th>{g(lang, 'revision')}</th>
                    <th className={styles.actionsCol}>{g(lang, 'actions')}</th>
                  </tr>
                </thead>
                <tbody>
                  {filteredPools.map((pool) => (
                    <tr key={pool.id} data-testid={`pool-row-${pool.id}`}>
                      <td>{pool.name}</td>
                      <td>
                        <span className={`${styles.badge} ${poolTone(pool.state) === 'success' ? styles.badgeSuccess : ''}`}>
                          {poolStateLabel(lang, pool.state)}
                        </span>
                      </td>
                      <td>{pool.rules.length}</td>
                      <td>{poolMemberCountLabel(lang, pool.memberCount)}</td>
                      <td className={styles.numeric}>{pool.revision}</td>
                      <td className={styles.actionsCol}>
                        <div className={styles.cellActions}>
                          <Button
                            size="xs"
                            variant="secondary"
                            onClick={() => setSelectedPoolId(pool.id)}
                          >
                            {g(lang, 'view')}
                          </Button>
                          <Button
                            size="xs"
                            variant="ghost"
                            onClick={() => openEdit(pool)}
                            disabled={readOnly}
                          >
                            {g(lang, 'edit')}
                          </Button>
                          <Button
                            size="xs"
                            variant="ghost"
                            onClick={() => void togglePoolState(pool)}
                            disabled={readOnly || stateBusy}
                          >
                            {pool.state === 'active'
                              ? g(lang, 'poolStateDeactivate')
                              : g(lang, 'poolStateActivate')}
                          </Button>
                          <Button
                            size="xs"
                            variant="ghost"
                            className={styles.dangerTextBtn}
                            onClick={() => setDeleteTarget(pool)}
                            disabled={readOnly}
                            data-testid={`pool-delete-${pool.id}`}
                          >
                            {g(lang, 'delete')}
                          </Button>
                        </div>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          ) : (
            <div className={styles.policyCardGrid}>
              {filteredPools.map((pool) => (
                <div
                  key={pool.id}
                  className={styles.effectiveRuleCard}
                  data-testid={`pool-card-${pool.id}`}
                >
                  <div className={styles.effectiveRuleHeader}>
                    <span className={styles.effectiveRuleTitle}>{pool.name}</span>
                    <span className={styles.badgeRow}>
                      <span className={`${styles.badge} ${poolTone(pool.state) === 'success' ? styles.badgeSuccess : ''}`}>
                        {poolStateLabel(lang, pool.state)}
                      </span>
                    </span>
                  </div>
                  <span className={styles.badgeRow}>
                    <span className={styles.badge}>{poolMemberCountLabel(lang, pool.memberCount)}</span>
                    <span className={styles.badge}>{`${pool.rules.length} ${g(lang, 'rules')}`}</span>
                    <span className={styles.badge}>{`${g(lang, 'revision')} ${pool.revision}`}</span>
                  </span>
                  <div className={styles.cellActions}>
                    <Button size="xs" variant="secondary" onClick={() => setSelectedPoolId(pool.id)}>
                      {g(lang, 'view')}
                    </Button>
                    <Button size="xs" variant="ghost" onClick={() => openEdit(pool)} disabled={readOnly}>
                      {g(lang, 'edit')}
                    </Button>
                    <Button
                      size="xs"
                      variant="ghost"
                      onClick={() => void togglePoolState(pool)}
                      disabled={readOnly || stateBusy}
                    >
                      {pool.state === 'active'
                        ? g(lang, 'poolStateDeactivate')
                        : g(lang, 'poolStateActivate')}
                    </Button>
                    <Button
                      size="xs"
                      variant="ghost"
                      className={styles.dangerTextBtn}
                      onClick={() => setDeleteTarget(pool)}
                      disabled={readOnly}
                    >
                      {g(lang, 'delete')}
                    </Button>
                  </div>
                </div>
              ))}
            </div>
          )}
        </div>
      </div>

      {showDetail && (
        <Drawer
          open={showDetail}
          title={
            activeDetail?.name ??
            selectedPoolSummary?.name ??
            g(lang, 'poolDetailTitle')
          }
          onClose={() => setSelectedPoolId(null)}
          width={600}
          footer={
            <>
              {activeDetail && (
                <>
                  <Button
                    variant="ghost"
                    size="sm"
                    onClick={() => void togglePoolState(activeDetail)}
                    disabled={readOnly || stateBusy || detailLoading}
                  >
                    {activeDetail.state === 'active'
                      ? g(lang, 'poolStateDeactivate')
                      : g(lang, 'poolStateActivate')}
                  </Button>
                  <Button
                    variant="secondary"
                    size="sm"
                    onClick={() => openEdit(activeDetail)}
                    disabled={readOnly || detailLoading}
                  >
                    {g(lang, 'edit')}
                  </Button>
                  <Button
                    variant="danger"
                    size="sm"
                    onClick={() => setDeleteTarget(activeDetail)}
                    disabled={readOnly || detailLoading}
                  >
                    {g(lang, 'delete')}
                  </Button>
                </>
              )}
              <Button variant="ghost" size="sm" onClick={() => setSelectedPoolId(null)}>
                {g(lang, 'close')}
              </Button>
            </>
          }
        >
          <div data-testid="pool-detail-drawer">
            {detailLoading ? (
              <div className={styles.loadingRow}>
                <span className={styles.spinner} aria-hidden="true" />
                {g(lang, 'loading')}
              </div>
            ) : detailError ? (
              <div className={`${styles.banner} ${styles.bannerDanger}`} role="alert">
                <p className={styles.bannerText}>{detailError}</p>
                <div className={styles.bannerActions}>
                  <Button size="sm" variant="secondary" onClick={() => void retryDetail()}>
                    {g(lang, 'retry')}
                  </Button>
                </div>
              </div>
            ) : activeDetail ? (
              <>
                <div className={styles.detailGridThree}>
                  <div className={styles.detailItem}>
                    <span className={styles.detailLabel}>{g(lang, 'state')}</span>
                    <span className={styles.detailValue}>
                      <span className={`${styles.badge} ${poolTone(activeDetail.state) === 'success' ? styles.badgeSuccess : ''}`}>
                        {poolStateLabel(lang, activeDetail.state)}
                      </span>
                    </span>
                  </div>
                  <div className={styles.detailItem}>
                    <span className={styles.detailLabel}>{g(lang, 'revision')}</span>
                    <span className={styles.detailValue}>{activeDetail.revision}</span>
                  </div>
                  <div className={styles.detailItem}>
                    <span className={styles.detailLabel}>{g(lang, 'members')}</span>
                    <span className={styles.detailValue}>
                      {poolMemberCountLabel(lang, activeDetail.memberCount)}
                    </span>
                  </div>
                </div>

                <section className={styles.section}>
                  <h3 className={styles.sectionTitle}>{g(lang, 'poolRules')}</h3>
                  <div className={styles.tableWrap}>
                    <table className={`${styles.table} ${styles.poolTable}`}>
                      <thead>
                        <tr>
                          <th>{g(lang, 'quotaRuleMetric')}</th>
                          <th>{g(lang, 'quotaRuleEnforcement')}</th>
                          <th>{g(lang, 'quotaRuleLimit')}</th>
                          <th>{g(lang, 'quotaRuleWindow')}</th>
                          <th>{g(lang, 'quotaRuleModel')}</th>
                        </tr>
                      </thead>
                      <tbody>
                        {activeDetail.rules.map((rule, index) => (
                          <tr key={rule.id ?? `rule-${index}`}>
                            <td>{g(lang, governanceMetricKey(rule.metric))}</td>
                            <td>
                              <span
                                className={`${styles.badge} ${
                                  rule.enforcement === 'hard'
                                    ? styles.badgeDanger
                                    : styles.badgeWarning
                                }`}
                              >
                                {rule.enforcement === 'hard'
                                  ? g(
                                      lang,
                                      rule.durability === 'crash_durable'
                                        ? 'enforcementHardDurabilityCrashDurable'
                                        : 'enforcementHardDurabilityRuntimeLocal'
                                    )
                                  : g(lang, 'enforcementSoft')}
                              </span>
                            </td>
                            <td className={styles.numeric}>{rule.limitValue}</td>
                            <td>{ruleWindowLabel(lang, rule.window)}</td>
                            <td className={styles.mono}>{rule.modelSelector || g(lang, 'none')}</td>
                          </tr>
                        ))}
                      </tbody>
                    </table>
                  </div>
                  <p className={styles.sectionHelp}>{g(lang, 'poolLimitNote')}</p>
                </section>

                <section className={styles.section}>
                  <h3 className={styles.sectionTitle}>{g(lang, 'poolMembers')}</h3>
                  <div className={styles.formGrid}>
                    <div className={styles.field}>
                      <label className={styles.label} htmlFor="pool-add-member">
                        {g(lang, 'poolAddMember')}
                      </label>
                      <select
                        id="pool-add-member"
                        className={styles.select}
                        value={addMemberKeyId}
                        onChange={(event) => setAddMemberKeyId(event.target.value)}
                        disabled={readOnly || detailLoading || availableKeys.length === 0}
                        data-testid="pool-add-member-select"
                      >
                        <option value="">{g(lang, 'poolAddMemberSelect')}</option>
                        {availableKeys.map((key) => (
                          <option key={key.id} value={key.id}>
                            {`${keyDisplayName(key, k('installerOrigin'), k('adoptedOrigin'), t('keysUnnamed'))} · ${key.maskedPreview}`}
                          </option>
                        ))}
                      </select>
                    </div>
                    <div className={styles.field}>
                      <label className={styles.label}>&nbsp;</label>
                      <Button
                        variant="primary"
                        size="sm"
                        onClick={() => void addMember()}
                        disabled={
                          readOnly ||
                          detailLoading ||
                          !addMemberKeyId ||
                          memberBusyKeyId !== ''
                        }
                        data-testid="pool-add-member-button"
                      >
                        {g(lang, 'poolAddMember')}
                      </Button>
                    </div>
                  </div>

                  {detailMembers.length === 0 ? (
                    <p className={styles.sectionHelp} data-testid="pool-no-members">
                      {g(lang, 'poolNoMembers')}
                    </p>
                  ) : (
                    <div className={styles.tableWrap}>
                      <table className={styles.table}>
                        <thead>
                          <tr>
                            <th>{g(lang, 'poolMemberName')}</th>
                            <th>{g(lang, 'maskedKey')}</th>
                            <th className={styles.actionsCol}>{g(lang, 'actions')}</th>
                          </tr>
                        </thead>
                        <tbody>
                          {detailMembers.map((keyId) => {
                            const record = keyById.get(keyId);
                            return (
                              <tr key={keyId} data-testid={`pool-member-${keyId}`}>
                                <td>
                                  {onNavigateToKey ? (
                                    <button
                                      type="button"
                                      className={styles.nameButton}
                                      onClick={() => onNavigateToKey(keyId)}
                                      data-testid={`pool-member-jump-${keyId}`}
                                    >
                                      {keyLabel(keyId)}
                                    </button>
                                  ) : (
                                    keyLabel(keyId)
                                  )}
                                </td>
                                <td className={styles.mono}>
                                  {record?.maskedPreview ?? keyId}
                                </td>
                                <td className={styles.actionsCol}>
                                  <div className={styles.cellActions}>
                                    <Button
                                      size="xs"
                                      variant="ghost"
                                      className={styles.dangerTextBtn}
                                      onClick={() => void removeMember(keyId)}
                                      disabled={readOnly || detailLoading || memberBusyKeyId !== ''}
                                      data-testid={`pool-remove-member-${keyId}`}
                                    >
                                      {g(lang, 'poolRemoveMember')}
                                    </Button>
                                  </div>
                                </td>
                              </tr>
                            );
                          })}
                        </tbody>
                      </table>
                    </div>
                  )}
                </section>
              </>
            ) : null}
          </div>
        </Drawer>
      )}

      {editor && (
        <Modal
          open
          title={editor.mode === 'create' ? g(lang, 'poolCreateTitle') : g(lang, 'poolEditTitle')}
          onClose={closeEditor}
          width={680}
          closeDisabled={editorSaving}
          footer={
            <>
              <Button
                type="button"
                variant="ghost"
                size="sm"
                onClick={closeEditor}
                disabled={editorSaving}
              >
                {g(lang, 'cancel')}
              </Button>
              <Button
                type="button"
                variant="primary"
                size="sm"
                loading={editorSaving}
                onClick={() => void submitEditor()}
                data-testid="pool-editor-save"
              >
                {editor.mode === 'create' ? g(lang, 'create') : g(lang, 'save')}
              </Button>
            </>
          }
        >
          <form
            id="pool-editor-form"
            className={styles.modalBody}
            data-testid="pool-editor-modal"
            onSubmit={(event) => void submitEditor(event)}
          >
            {editorError && (
              <div className={`${styles.banner} ${styles.bannerDanger}`} role="alert" data-testid="pool-editor-error">
                <p className={styles.bannerText}>{editorError}</p>
              </div>
            )}
            <div className={styles.formGrid}>
              <div className={`${styles.field} ${styles.fieldWide}`}>
                <label className={styles.label} htmlFor="pool-name">
                  {g(lang, 'name')}
                </label>
                <input
                  id="pool-name"
                  className={styles.input}
                  value={editor.draftName}
                  maxLength={MAX_POOL_NAME_LENGTH}
                  onChange={(event) =>
                    setEditor((current) =>
                      current ? { ...current, draftName: event.target.value } : current
                    )
                  }
                  placeholder={g(lang, 'poolNamePlaceholder')}
                  data-testid="pool-name-input"
                />
              </div>
            </div>

            <section className={styles.section}>
              <div className={styles.badgeRow}>
                <h3 className={styles.sectionTitle}>{g(lang, 'poolRules')}</h3>
                <div className={styles.controlSpacer} />
                <Button
                  type="button"
                  size="xs"
                  variant="secondary"
                  onClick={addEditorRule}
                  disabled={editor.rules.length >= MAX_POOL_RULES}
                >
                  {g(lang, 'addRule')}
                </Button>
              </div>
              <p className={styles.sectionHelp}>{g(lang, 'poolLimitNote')}</p>

              {editor.rules.map((rule, index) => {
                const enforcements = allowedPoolEnforcements(rule.metric);
                const metrics: GovernanceMetric[] = ['request', 'token'];
                const windows: GovernanceWindowKind[] = ['rolling', 'fixed', 'lifetime', 'first_use'];
                const supportsCalendar =
                  rule.windowKind === 'fixed' || rule.windowKind === 'first_use';
                const usesCalendar = supportsCalendar && rule.windowMode === 'calendar';
                const durationValue = rule.durationMs.trim();
                const parsedDuration =
                  durationValue !== ''
                    ? parseStrictSafeInt(durationValue, { min: 1, max: MAX_WINDOW_DURATION_MS })
                    : undefined;
                const durationPreview =
                  parsedDuration !== undefined && Number.isFinite(parsedDuration)
                    ? formatDurationMs(parsedDuration, lang)
                    : '';
                const controlId = (name: string) => `pool-rule-${name}-${index}`;
                return (
                  <div key={rule.key} className={styles.ruleRow} data-testid={`pool-rule-${index}`}>
                    <div className={styles.ruleRowHeader}>
                      <span className={styles.ruleRowTitle}>{g(lang, 'ruleLabel', { index: index + 1 })}</span>
                      <Button
                        type="button"
                        size="xs"
                        variant="ghost"
                        onClick={() => removeEditorRule(rule.key)}
                        disabled={editor.rules.length <= 1}
                      >
                        {g(lang, 'removeRule')}
                      </Button>
                    </div>
                    <div className={styles.field}>
                      <label className={styles.label} htmlFor={controlId('metric')}>
                        {g(lang, 'quotaRuleMetric')}
                      </label>
                      <select
                        id={controlId('metric')}
                        className={styles.select}
                        value={rule.metric}
                        onChange={(event) =>
                          updateEditorRule(rule.key, {
                            metric: event.target.value as GovernanceMetric,
                          })
                        }
                        data-testid={`pool-rule-metric-${index}`}
                      >
                        {metrics.map((metric) => (
                          <option key={metric} value={metric}>
                            {g(lang, governanceMetricKey(metric))}
                          </option>
                        ))}
                      </select>
                    </div>
                    <div className={styles.field}>
                      <label className={styles.label} htmlFor={controlId('enforcement')}>
                        {g(lang, 'quotaRuleEnforcement')}
                      </label>
                      <select
                        id={controlId('enforcement')}
                        className={styles.select}
                        value={rule.enforcement}
                        onChange={(event) =>
                          updateEditorRule(rule.key, {
                            enforcement: event.target.value as GovernanceEnforcement,
                          })
                        }
                        data-testid={`pool-rule-enforcement-${index}`}
                      >
                        {enforcements.map((enforcement) => (
                          <option key={enforcement} value={enforcement}>
                            {g(lang, governanceEnforcementKey(enforcement))}
                          </option>
                        ))}
                      </select>
                    </div>
                    {rule.enforcement === 'hard' && (
                      <div className={styles.field}>
                        <label className={styles.label} htmlFor={controlId('durability')}>
                          {g(lang, 'quotaRuleDurability')}
                        </label>
                        <select
                          id={controlId('durability')}
                          className={styles.select}
                          value={rule.durability}
                          onChange={(event) =>
                            updateEditorRule(rule.key, {
                              durability: event.target.value as GovernanceDurability,
                            })
                          }
                          data-testid={`pool-rule-durability-${index}`}
                        >
                          <option value="runtime_local">{g(lang, 'durabilityRuntimeLocal')}</option>
                          <option value="crash_durable">{g(lang, 'durabilityCrashDurable')}</option>
                        </select>
                      </div>
                    )}
                    <div className={styles.field}>
                      <label className={styles.label} htmlFor={controlId('limit')}>
                        {g(lang, 'quotaRuleLimit')}
                      </label>
                      <input
                        id={controlId('limit')}
                        className={styles.input}
                        type="number"
                        min={1}
                        value={rule.limitValue}
                        onChange={(event) =>
                          updateEditorRule(rule.key, { limitValue: event.target.value })
                        }
                        data-testid={`pool-rule-limit-${index}`}
                      />
                    </div>
                    <div className={styles.field}>
                      <label className={styles.label} htmlFor={controlId('model')}>
                        {g(lang, 'quotaRuleModel')}
                      </label>
                      <input
                        id={controlId('model')}
                        className={styles.input}
                        value={rule.modelSelector}
                        onChange={(event) =>
                          updateEditorRule(rule.key, { modelSelector: event.target.value })
                        }
                        placeholder={g(lang, 'modelSelector')}
                        data-testid={`pool-rule-model-${index}`}
                      />
                    </div>
                    <div className={styles.field}>
                      <label className={styles.label} htmlFor={controlId('window')}>
                        {g(lang, 'quotaRuleWindow')}
                      </label>
                      <select
                        id={controlId('window')}
                        className={styles.select}
                        value={rule.windowKind}
                        onChange={(event) =>
                          updateEditorRule(rule.key, {
                            windowKind: event.target.value as GovernanceWindowKind,
                          })
                        }
                        data-testid={`pool-rule-window-${index}`}
                      >
                        {windows.map((kind) => (
                          <option key={kind} value={kind}>
                            {g(lang, governanceWindowKey(kind))}
                          </option>
                        ))}
                      </select>
                    </div>
                    {supportsCalendar && (
                      <div className={`${styles.field} ${styles.fieldWide}`}>
                        <span className={styles.label}>{g(lang, 'windowModeLabel')}</span>
                        <div
                          className={styles.tabList}
                          role="group"
                          aria-label={g(lang, 'windowModeLabel')}
                        >
                          <button
                            type="button"
                            className={`${styles.tab} ${!usesCalendar ? styles.tabActive : ''}`}
                            aria-pressed={!usesCalendar}
                            onClick={() =>
                              updateEditorRule(rule.key, {
                                windowMode: 'duration',
                                durationMs: rule.durationMs.trim() || '60000',
                                calendarMonths: '',
                                timezone: '',
                              })
                            }
                            data-testid={`pool-rule-mode-duration-${index}`}
                          >
                            {g(lang, 'windowModeDuration')}
                          </button>
                          <button
                            type="button"
                            className={`${styles.tab} ${usesCalendar ? styles.tabActive : ''}`}
                            aria-pressed={usesCalendar}
                            onClick={() =>
                              updateEditorRule(rule.key, {
                                windowMode: 'calendar',
                                durationMs: '',
                                calendarMonths: rule.calendarMonths.trim() || '1',
                                timezone: rule.timezone.trim() || 'UTC',
                              })
                            }
                            data-testid={`pool-rule-mode-calendar-${index}`}
                          >
                            {g(lang, 'windowModeCalendar')}
                          </button>
                        </div>
                      </div>
                    )}
                    {rule.windowKind !== 'lifetime' && !usesCalendar && (
                      <div className={styles.field}>
                        <label className={styles.label} htmlFor={controlId('duration')}>
                          {g(lang, 'windowDurationMs')}
                        </label>
                        <input
                          id={controlId('duration')}
                          className={styles.input}
                          type="number"
                          min={1}
                          value={rule.durationMs}
                          onChange={(event) =>
                            updateEditorRule(rule.key, { durationMs: event.target.value })
                          }
                          data-testid={`pool-rule-duration-${index}`}
                        />
                        <div className={styles.presetRow}>
                          {DURATION_PRESETS.map((preset) => (
                            <button
                              key={preset.ms}
                              type="button"
                              className={styles.presetChip}
                              onClick={() =>
                                updateEditorRule(rule.key, {
                                  durationMs: String(preset.ms),
                                  calendarMonths: '',
                                  ...(rule.windowKind === 'fixed' || rule.windowKind === 'first_use'
                                    ? { timezone: '' }
                                    : {}),
                                })
                              }
                              data-testid={`pool-rule-duration-preset-${index}-${preset.ms}`}
                            >
                              {g(lang, preset.labelKey)}
                            </button>
                          ))}
                        </div>
                        {durationPreview && (
                          <span className={styles.help}>
                            {g(lang, 'durationPreviewLabel', { duration: durationPreview })}
                          </span>
                        )}
                      </div>
                    )}
                    {usesCalendar && (
                      <>
                        <div className={styles.field}>
                          <label className={styles.label} htmlFor={controlId('months')}>
                            {g(lang, 'windowCalendarMonths')}
                          </label>
                          <input
                            id={controlId('months')}
                            className={styles.input}
                            type="number"
                            min={1}
                            max={MAX_CALENDAR_MONTHS}
                            value={rule.calendarMonths}
                            onChange={(event) =>
                              updateEditorRule(rule.key, {
                                calendarMonths: event.target.value,
                              })
                            }
                            data-testid={`pool-rule-months-${index}`}
                          />
                        </div>
                        <div className={styles.field}>
                          <label className={styles.label} htmlFor={controlId('timezone')}>
                            {g(lang, 'windowTimezone')}
                          </label>
                          <input
                            id={controlId('timezone')}
                            className={styles.input}
                            value={rule.timezone}
                            onChange={(event) =>
                              updateEditorRule(rule.key, { timezone: event.target.value })
                            }
                            placeholder="UTC"
                            data-testid={`pool-rule-timezone-${index}`}
                          />
                        </div>
                      </>
                    )}
                    {rule.windowKind === 'fixed' && (
                      <div className={styles.field}>
                        <label className={styles.label} htmlFor={controlId('anchor')}>
                          {g(lang, 'windowAnchorAtMs')}
                        </label>
                        <input
                          id={controlId('anchor')}
                          className={styles.input}
                          type="datetime-local"
                          value={rule.anchorAtMs}
                          onChange={(event) =>
                            updateEditorRule(rule.key, { anchorAtMs: event.target.value })
                          }
                          data-testid={`pool-rule-anchor-${index}`}
                        />
                        <span className={styles.help}>{g(lang, 'windowAnchorHelp')}</span>
                      </div>
                    )}
                  </div>
                );
              })}
            </section>
          </form>
        </Modal>
      )}

      {deleteTarget && (
        <Modal
          open
          title={g(lang, 'poolDeleteTitle')}
          onClose={() => {
            if (!deleteBusy) setDeleteTarget(null);
          }}
          width={480}
          closeDisabled={deleteBusy}
          footer={
            <>
              <Button
                type="button"
                variant="ghost"
                size="sm"
                onClick={() => setDeleteTarget(null)}
                disabled={deleteBusy}
              >
                {g(lang, 'cancel')}
              </Button>
              <Button
                type="button"
                variant="danger"
                size="sm"
                loading={deleteBusy}
                onClick={() => void confirmDeletePool()}
                disabled={deleteBusy || deleteTarget.memberCount > 0}
                data-testid="pool-delete-confirm"
              >
                {g(lang, 'delete')}
              </Button>
            </>
          }
        >
          <div className={styles.modalBody} data-testid="pool-delete-modal">
            <p>{g(lang, 'poolDeleteHelp')}</p>
            <p className={styles.detailValue} data-testid="pool-delete-target">
              {deleteTarget.name}
            </p>
            <p data-testid="pool-delete-guard">
              {deleteTarget.memberCount > 0
                ? g(lang, 'poolDeleteGuardMembers', { count: deleteTarget.memberCount })
                : g(lang, 'poolDeleteGuardReady')}
            </p>
            <p className={styles.help}>{g(lang, 'poolDeleteConfirm')}</p>
          </div>
        </Modal>
      )}
    </div>
  );
}
