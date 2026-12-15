// Stage 5A shared quota pools panel (RG-02). Pools combine quota usage across
// several canonical API keys. Every rule carries the shared-pool FC-01 subset:
// soft on request|token, hard on request only with a rolling limit <= 10,000.
import { useCallback, useEffect, useMemo, useRef, useState, type FormEvent } from 'react';
import { Button } from '@/components/ui/Button';
import {
  governanceDurabilityKey,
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
import { parseStrictSafeInt } from './governanceNumeric';

export interface SharedQuotaPoolsPanelProps {
  api: GovernanceApi;
  client: PublicApiClient;
  lang: string;
  readOnly: boolean;
  onNavigateToKey?: (apiKeyId: string) => void;
  onDataChanged?: () => void;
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
  durationMs: string;
  calendarMonths: string;
  anchorAtMs: string;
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
    durationMs: numToText(rule.window.durationMs),
    calendarMonths: numToText(rule.window.calendarMonths),
    anchorAtMs: numToText(rule.window.anchorAtMs),
    timezone: rule.window.timezone ?? '',
  };
}

/** Pool rules accept only the request|token FC-01 subset in soft or hard mode. */
function allowedPoolEnforcements(metric: GovernanceMetric): GovernanceEnforcement[] {
  return metric === 'token' ? ['soft'] : ['soft', 'hard'];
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
    return `${label}: ${g(lang, 'limitValue')} — ${g(lang, 'errorInvalidRequestGeneric')}`;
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
  const anchor = parseStrictSafeInt(anchorText, { min: 1, max: Number.MAX_SAFE_INTEGER });
  if (rule.windowKind === 'fixed') {
    if (anchor === undefined || Number.isNaN(anchor)) {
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
  const anchor = parseStrictSafeInt(rule.anchorAtMs, {
    min: 1,
    max: Number.MAX_SAFE_INTEGER,
  });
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
  if (rule.windowKind === 'fixed' && anchor !== undefined && !Number.isNaN(anchor)) {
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
  const parts: string[] = [g(lang, governanceWindowKey(window.kind))];
  if (window.durationMs !== undefined && window.durationMs > 0) {
    parts.push(g(lang, 'windowDurationValue', { value: window.durationMs }));
  }
  if (window.calendarMonths !== undefined && window.calendarMonths > 0) {
    parts.push(g(lang, 'windowCalendarMonthsValue', { value: window.calendarMonths }));
  }
  if (window.timezone) parts.push(window.timezone);
  return parts.join(' · ');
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

  const mountedRef = useRef(true);
  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  // Out-of-order guard for the pool detail drawer: a late response for an
  // older selection or an invalidated request must never overwrite the drawer.
  const detailSeqRef = useRef(0);
  const selectedPoolIdRef = useRef<string | null>(selectedPoolId);
  // Keep the ref synchronized during render so a mutation that resolves before
  // the selection effect runs already observes the newest selection.
  selectedPoolIdRef.current = selectedPoolId;

  const loadPools = useCallback(async () => {
    setLoading(true);
    setLoadError('');
    try {
      const list = await api.listPools();
      if (!mountedRef.current) return;
      setPools(list);
    } catch (err) {
      if (!mountedRef.current) return;
      setLoadError(formatGovernanceError(err, lang));
    } finally {
      if (mountedRef.current) setLoading(false);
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

  const keyById = useMemo(() => new Map(keys.map((key) => [key.id, key] as const)), [keys]);

  function refreshAll() {
    void loadPools();
    void loadKeys();
  }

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
      if (reloaded) setNotice(g(lang, 'poolAddMemberSuccess'));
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
      if (reloaded) setNotice(g(lang, 'poolRemoveMemberSuccess'));
    } catch (err) {
      if (!mountedRef.current || selectedPoolIdRef.current !== targetPoolId) return;
      setActionError(formatGovernanceError(err, lang));
    } finally {
      if (mountedRef.current) setMemberBusyKeyId('');
    }
  }

  async function confirmDeletePool() {
    if (readOnly || !deleteTarget) return;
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
    setEditorError('');
    setEditor({
      mode: 'edit',
      pool,
      draftName: pool.name,
      rules: pool.rules.length > 0 ? pool.rules.map(draftFromRule) : [emptyPoolRule()],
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
          if (patch.windowKind !== undefined && patch.windowKind === 'lifetime') {
            next.durationMs = '';
            next.calendarMonths = '';
            next.anchorAtMs = '';
            next.timezone = '';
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

  async function submitEditor(event?: FormEvent) {
    event?.preventDefault();
    if (!editor || readOnly) return;
    setEditorError('');
    const name = editor.draftName.trim();
    if (!name) {
      setEditorError(g(lang, 'policyNamePlaceholder'));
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
            <Button
              variant="secondary"
              size="sm"
              onClick={() => refreshAll()}
              disabled={loading}
            >
              {g(lang, 'refresh')}
            </Button>
            <Button
              variant="primary"
              size="sm"
              onClick={openCreate}
              disabled={readOnly || loading}
              title={readOnly ? g(lang, 'statusEmbeddedDisabled') : undefined}
            >
              {g(lang, 'create')}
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
                className={styles.input}
                type="search"
                value={search}
                onChange={(event) => setSearch(event.target.value)}
                placeholder={g(lang, 'search')}
                aria-label={g(lang, 'search')}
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
                    ? g(lang, 'total')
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
                {g(lang, 'details')}
              </button>
              <button
                type="button"
                className={`${styles.tab} ${viewMode === 'cards' ? styles.tabActive : ''}`}
                onClick={() => setViewMode('cards')}
                data-testid="pool-view-cards"
              >
                {g(lang, 'overview')}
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
              <table className={styles.table}>
                <thead>
                  <tr>
                    <th>{g(lang, 'name')}</th>
                    <th>{g(lang, 'state')}</th>
                    <th>{g(lang, 'rules')}</th>
                    <th>{g(lang, 'members')}</th>
                    <th>{g(lang, 'revision')}</th>
                    <th>{g(lang, 'actions')}</th>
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
                      <td>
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
                            variant="danger"
                            onClick={() => setDeleteTarget(pool)}
                            disabled={readOnly}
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
            <div className={styles.detailGrid}>
              {filteredPools.map((pool) => (
                <div key={pool.id} className={styles.detailItem} data-testid={`pool-card-${pool.id}`}>
                  <span className={styles.detailValue}>{pool.name}</span>
                  <span className={styles.badgeRow}>
                    <span className={`${styles.badge} ${poolTone(pool.state) === 'success' ? styles.badgeSuccess : ''}`}>
                      {poolStateLabel(lang, pool.state)}
                    </span>
                    <span className={styles.badge}>{poolMemberCountLabel(lang, pool.memberCount)}</span>
                    <span className={styles.badge}>{`${pool.rules.length} ${g(lang, 'rules')}`}</span>
                  </span>
                  <div className={styles.cellActions}>
                    <Button size="xs" variant="secondary" onClick={() => setSelectedPoolId(pool.id)}>
                      {g(lang, 'view')}
                    </Button>
                    <Button size="xs" variant="ghost" onClick={() => openEdit(pool)} disabled={readOnly}>
                      {g(lang, 'edit')}
                    </Button>
                  </div>
                </div>
              ))}
            </div>
          )}
        </div>
      </div>

      {showDetail && (
        <div className={styles.drawerOverlay} role="dialog" aria-modal="true" data-testid="pool-detail-drawer">
          <div className={styles.drawer}>
            <div className={styles.drawerHeader}>
              <h2 className={styles.drawerTitle}>
                {activeDetail?.name ?? selectedPoolSummary?.name ?? g(lang, 'poolDetailTitle')}
              </h2>
              <Button
                variant="ghost"
                size="sm"
                onClick={() => setSelectedPoolId(null)}
                aria-label={g(lang, 'close')}
              >
                {g(lang, 'close')}
              </Button>
            </div>
            <div className={styles.drawerBody}>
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
                  <div className={styles.detailGrid}>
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
                      <table className={styles.table}>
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
                                <span className={styles.badgeRow}>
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
                                  {rule.enforcement === 'hard' && rule.durability && rule.durability !== 'none' && (
                                    <span className={styles.badge}>
                                      {g(lang, governanceDurabilityKey(rule.durability))}
                                    </span>
                                  )}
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
                              <th>{g(lang, 'poolBoundKey')}</th>
                              <th>{g(lang, 'maskedKey')}</th>
                              <th>{g(lang, 'actions')}</th>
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
                                        className={styles.tab}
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
                                  <td>
                                    <div className={styles.cellActions}>
                                      <Button
                                        size="xs"
                                        variant="danger"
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
            <div className={styles.drawerFooter}>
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
            </div>
          </div>
        </div>
      )}

      {editor && (
        <div className={styles.modalOverlay} role="dialog" aria-modal="true" data-testid="pool-editor-modal">
          <form className={styles.modal} onSubmit={(event) => void submitEditor(event)}>
            <div className={styles.modalHeader}>
              <h2 className={styles.modalTitle}>
                {editor.mode === 'create' ? g(lang, 'poolCreateTitle') : g(lang, 'poolEditTitle')}
              </h2>
            </div>
            <div className={styles.modalBody}>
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
                        <label className={styles.label}>{g(lang, 'quotaRuleMetric')}</label>
                        <select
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
                        <label className={styles.label}>{g(lang, 'quotaRuleEnforcement')}</label>
                        <select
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
                          <label className={styles.label}>{g(lang, 'quotaRuleDurability')}</label>
                          <select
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
                        <label className={styles.label}>{g(lang, 'quotaRuleLimit')}</label>
                        <input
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
                        <label className={styles.label}>{g(lang, 'quotaRuleModel')}</label>
                        <input
                          className={styles.input}
                          value={rule.modelSelector}
                          onChange={(event) =>
                            updateEditorRule(rule.key, { modelSelector: event.target.value })
                          }
                          placeholder={g(lang, 'modelSelector')}
                        />
                      </div>
                      <div className={styles.field}>
                        <label className={styles.label}>{g(lang, 'quotaRuleWindow')}</label>
                        <select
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
                      {rule.windowKind !== 'lifetime' && (
                        <div className={styles.field}>
                          <label className={styles.label}>{g(lang, 'windowDurationMs')}</label>
                          <input
                            className={styles.input}
                            type="number"
                            min={1}
                            value={rule.durationMs}
                            onChange={(event) =>
                              updateEditorRule(rule.key, { durationMs: event.target.value })
                            }
                            data-testid={`pool-rule-duration-${index}`}
                          />
                        </div>
                      )}
                      {(rule.windowKind === 'fixed' || rule.windowKind === 'first_use') &&
                        rule.durationMs.trim() === '' && (
                          <>
                            <div className={styles.field}>
                              <label className={styles.label}>{g(lang, 'windowCalendarMonths')}</label>
                              <input
                                className={styles.input}
                                type="number"
                                min={1}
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
                              <label className={styles.label}>{g(lang, 'windowTimezone')}</label>
                              <input
                                className={styles.input}
                                value={rule.timezone}
                                onChange={(event) =>
                                  updateEditorRule(rule.key, { timezone: event.target.value })
                                }
                                placeholder="UTC"
                              />
                            </div>
                          </>
                        )}
                      {rule.windowKind === 'fixed' && (
                        <div className={styles.field}>
                          <label className={styles.label}>{g(lang, 'windowAnchorAtMs')}</label>
                          <input
                            className={styles.input}
                            type="number"
                            min={1}
                            value={rule.anchorAtMs}
                            onChange={(event) =>
                              updateEditorRule(rule.key, { anchorAtMs: event.target.value })
                            }
                            data-testid={`pool-rule-anchor-${index}`}
                          />
                        </div>
                      )}
                    </div>
                  );
                })}
              </section>
            </div>
            <div className={styles.modalFooter}>
              <Button type="button" variant="ghost" size="sm" onClick={() => setEditor(null)}>
                {g(lang, 'cancel')}
              </Button>
              <Button
                type="submit"
                variant="primary"
                size="sm"
                loading={editorSaving}
                data-testid="pool-editor-save"
              >
                {editor.mode === 'create' ? g(lang, 'create') : g(lang, 'save')}
              </Button>
            </div>
          </form>
        </div>
      )}

      {deleteTarget && (
        <div className={styles.modalOverlay} role="dialog" aria-modal="true" data-testid="pool-delete-modal">
          <div className={styles.modal}>
            <div className={styles.modalHeader}>
              <h2 className={styles.modalTitle}>{g(lang, 'poolDeleteTitle')}</h2>
            </div>
            <div className={styles.modalBody}>
              <p>{g(lang, 'poolDeleteHelp')}</p>
              <p data-testid="pool-delete-guard">
                {deleteTarget.memberCount > 0
                  ? g(lang, 'poolDeleteGuardMembers', { count: deleteTarget.memberCount })
                  : g(lang, 'poolDeleteGuardReady')}
              </p>
              <p className={styles.help}>{g(lang, 'poolDeleteConfirm')}</p>
            </div>
            <div className={styles.modalFooter}>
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
                onClick={() => void confirmDeletePool()}
                disabled={deleteBusy || deleteTarget.memberCount > 0}
                data-testid="pool-delete-confirm"
              >
                {g(lang, 'delete')}
              </Button>
            </div>
          </div>
        </div>
      )}
    </div>
  );
}
