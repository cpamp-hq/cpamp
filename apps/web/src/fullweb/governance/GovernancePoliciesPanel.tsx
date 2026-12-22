// Stage 5A Access Policies panel (P01 + P06 orchestration).
// Lists policies with search, binding-status and enforcement-mode filters,
// table/card switch, and routes create/edit/clone/delete through the shared
// PolicyEditorModal, PolicyDetailDrawer and delete guards.
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { Button } from '@/components/ui/Button';
import { Modal } from '@/components/ui/Modal';
import { useNotificationStore } from '@/stores/useNotificationStore';
import {
  governanceEnforcementKey,
  governanceMetricKey,
  governanceWindowKey,
} from '../../i18n/governanceWorkspace';
import {
  clonePolicyDraft,
  formatGovernanceError,
  type CreatePolicyRequest,
  type GovernanceApi,
  type PolicyView,
  type QuotaRuleView,
} from '../governanceApi';
import { PublicApiError } from '../publicApi';
import { PolicyDetailDrawer } from './PolicyDetailDrawer';
import { PolicyEditorModal, policyText, type PolicyEditorMode } from './PolicyEditorModal';
import { formatQuotaLimit } from './governanceFormat';
import styles from './governance.module.scss';

export interface GovernancePoliciesPanelProps {
  api: GovernanceApi;
  lang: string;
  readOnly: boolean;
  onNavigateToKey?: (apiKeyId: string) => void;
  onDataChanged?: () => void;
  /** Workspace-level refresh already provides a toolbar button. */
  hideRefreshButton?: boolean;
  /** Incrementing counter fired by the workspace-level refresh button. */
  refreshTrigger?: number;
}

type BindingFilter = 'all' | 'bound' | 'unbound';
type EnforcementFilter = 'all' | 'observed' | 'soft' | 'hard' | 'mixed';
type ViewMode = 'table' | 'card';

type PolicyEnforcementMix = 'observed' | 'soft' | 'hard' | 'mixed';
type PolicyTargetEnforcement = 'observed' | 'soft' | 'hard';

interface EditorState {
  mode: PolicyEditorMode;
  policy: PolicyView | null;
  draft: CreatePolicyRequest | null;
}

interface DeleteState {
  policy: PolicyView;
  blocked: boolean;
}

function policyMix(policy: PolicyView): PolicyEnforcementMix {
  const set = new Set<string>();
  for (const rule of policy.rules) set.add(rule.enforcement ?? policy.enforcement);
  if (set.size === 0) set.add(policy.enforcement);
  if (set.size > 1) return 'mixed';
  return [...set][0] as PolicyEnforcementMix;
}

function matchesEnforcementFilter(policy: PolicyView, filter: EnforcementFilter): boolean {
  if (filter === 'all') return true;
  if (policyMix(policy) === filter) return true;
  if (filter === 'mixed') return false;
  const target = filter as PolicyTargetEnforcement;
  return policy.rules.some((rule) => (rule.enforcement ?? policy.enforcement) === target);
}

function ruleSummary(lang: string, rule: QuotaRuleView): string {
  const metric = policyText(lang, governanceMetricKey(rule.metric));
  const enforcement = policyText(lang, governanceEnforcementKey(rule.enforcement ?? 'observed'));
  const parts = [`${metric} ${formatQuotaLimit(rule.metric, rule.limitValue)}`, enforcement];
  if (rule.window?.kind) {
    parts.push(policyText(lang, governanceWindowKey(rule.window.kind)));
  }
  if (rule.modelSelector) parts.push(rule.modelSelector);
  return parts.join(' · ');
}

function policySummaryChips(lang: string, policy: PolicyView): string[] {
  const chips: string[] = [];
  for (const rule of policy.rules.slice(0, 3)) {
    chips.push(ruleSummary(lang, rule));
  }
  if (policy.rules.length > 3) {
    chips.push(`+${policy.rules.length - 3}`);
  }
  if (policy.modelAccess) {
    chips.push(
      `${policyText(lang, 'policyDetailModelAccess')}: ${
        policy.modelAccess.mode === 'allowlist'
          ? policyText(lang, 'modelAccessAllowlist')
          : policyText(lang, 'modelAccessDenylist')
      } (${policy.modelAccess.models.length})`
    );
  }
  if (policy.ipAccess) {
    chips.push(
      `${policyText(lang, 'policyDetailIpAccess')}: ${
        policy.ipAccess.mode === 'allowlist'
          ? policyText(lang, 'ipAccessAllowlist')
          : policyText(lang, 'ipAccessDenylist')
      } (${policy.ipAccess.cidrs.length})`
    );
  }
  if (policy.endpointAccess) {
    chips.push(
      `${policyText(lang, 'policyDetailEndpointAccess')}: ${
        policy.endpointAccess.mode === 'allowlist'
          ? policyText(lang, 'endpointAccessAllowlist')
          : policyText(lang, 'endpointAccessDenylist')
      }`
    );
  }
  if (policy.scheduleAccess) {
    chips.push(
      `${policyText(lang, 'policyDetailScheduleAccess')}: ${
        policy.scheduleAccess.mode === 'allowlist'
          ? policyText(lang, 'scheduleAccessAllowlist')
          : policyText(lang, 'scheduleAccessDenylist')
      } (${policy.scheduleAccess.windows.length})`
    );
  }
  if (policy.traffic && hasTrafficLimits(policy.traffic)) {
    chips.push(policyText(lang, 'policyDetailTraffic'));
  }
  return chips;
}

function hasTrafficLimits(traffic: PolicyView['traffic']): boolean {
  if (!traffic) return false;
  return Boolean(
    traffic.rpm ||
      traffic.burst ||
      traffic.rps ||
      traffic.rpsBurst ||
      traffic.maxConcurrent ||
      traffic.maxWsConnections ||
      traffic.maxRequestBodyBytes ||
      traffic.queueMaxDepth ||
      traffic.queueTimeoutMs ||
      (traffic.modelLimits?.length ?? 0) > 0
  );
}

function enforcementBadgeClass(mix: PolicyEnforcementMix): string {
  switch (mix) {
    case 'hard':
      return styles.badgeDanger;
    case 'soft':
      return styles.badgeWarning;
    case 'mixed':
      return styles.badgeWarning;
    default:
      return styles.badgeInfo;
  }
}

function EnforcementBadges({ lang, policy }: { lang: string; policy: PolicyView }) {
  const mix = policyMix(policy);
  if (mix === 'mixed') {
    const kinds = [...new Set(policy.rules.map((rule) => rule.enforcement ?? policy.enforcement))];
    return (
      <span className={styles.badgeRow} data-testid={`policy-enforcement-${policy.id}`}>
        <span className={styles.badge + ' ' + styles.badgeWarning}>
          {policyText(lang, 'policyMixedEnforcement')}
        </span>
        {kinds.map((kind) => (
          <span key={kind} className={styles.badge}>
            {policyText(lang, governanceEnforcementKey(kind))}
          </span>
        ))}
      </span>
    );
  }
  return (
    <span className={styles.badgeRow} data-testid={`policy-enforcement-${policy.id}`}>
      <span className={styles.badge + ' ' + enforcementBadgeClass(mix)}>
        {policyText(lang, governanceEnforcementKey(mix))}
      </span>
    </span>
  );
}

function SummaryChips({ lang, policy }: { lang: string; policy: PolicyView }) {
  const chips = policySummaryChips(lang, policy);
  if (chips.length === 0) {
    return <span className={styles.help}>{policyText(lang, 'none')}</span>;
  }
  return (
    <ul className={styles.inlineList} data-testid={`policy-summary-${policy.id}`}>
      {chips.map((chip) => (
        <li key={chip} className={styles.chip}>
          {chip}
        </li>
      ))}
    </ul>
  );
}

export function GovernancePoliciesPanel(props: GovernancePoliciesPanelProps) {
  const { api, lang, readOnly, onNavigateToKey, onDataChanged } = props;
  const hideRefreshButton = props.hideRefreshButton ?? false;
  const refreshTrigger = props.refreshTrigger ?? 0;
  const [policies, setPolicies] = useState<PolicyView[] | null>(null);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [actionError, setActionError] = useState<string | null>(null);
  const [search, setSearch] = useState('');
  const [bindingFilter, setBindingFilter] = useState<BindingFilter>('all');
  const [enforcementFilter, setEnforcementFilter] = useState<EnforcementFilter>('all');
  const [view, setView] = useState<ViewMode>('table');
  const [detailPolicy, setDetailPolicy] = useState<PolicyView | null>(null);
  const [detailTab, setDetailTab] = useState<'rules' | 'boundKeys'>('rules');
  const [editor, setEditor] = useState<EditorState | null>(null);
  const [deleteState, setDeleteState] = useState<DeleteState | null>(null);
  const [deleteBusy, setDeleteBusy] = useState(false);
  const [deleteError, setDeleteError] = useState<string | null>(null);
  const [disableState, setDisableState] = useState<PolicyView | null>(null);
  const [stateBusyId, setStateBusyId] = useState<string | null>(null);
  const [conflictReload, setConflictReload] = useState(false);
  const loadTokenRef = useRef(0);
  const searchId = useRef('gov-policy-search').current;

  const load = useCallback(async () => {
    const token = loadTokenRef.current + 1;
    loadTokenRef.current = token;
    setLoading(true);
    setError(null);
    try {
      const list = await api.listPolicies();
      if (loadTokenRef.current !== token) return;
      setPolicies(list);
    } catch (err) {
      if (loadTokenRef.current !== token) return;
      setError(formatGovernanceError(err, lang));
    } finally {
      if (loadTokenRef.current === token) setLoading(false);
    }
  }, [api, lang]);

  // Initial load and reload when the workspace-level refresh counter advances.
  useEffect(() => {
    void load();
    return () => {
      loadTokenRef.current += 1;
    };
  }, [load]);

  const loadRef = useRef(load);
  loadRef.current = load;
  const lastRefreshTriggerRef = useRef(refreshTrigger);
  useEffect(() => {
    if (refreshTrigger === lastRefreshTriggerRef.current) return;
    lastRefreshTriggerRef.current = refreshTrigger;
    if (refreshTrigger > 0) void loadRef.current();
  }, [refreshTrigger]);

  const filtered = useMemo(() => {
    if (!policies) return [];
    const needle = search.trim().toLowerCase();
    return policies.filter((policy) => {
      if (needle && !policy.name.toLowerCase().includes(needle)) return false;
      if (bindingFilter === 'bound' && policy.boundKeyCount <= 0) return false;
      if (bindingFilter === 'unbound' && policy.boundKeyCount > 0) return false;
      if (!matchesEnforcementFilter(policy, enforcementFilter)) return false;
      return true;
    });
  }, [policies, search, bindingFilter, enforcementFilter]);

  const notifyChanged = () => {
    onDataChanged?.();
  };

  const openDetail = (policy: PolicyView, tab: 'rules' | 'boundKeys' = 'rules') => {
    setDetailPolicy(policy);
    setDetailTab(tab);
  };

  const openCreate = () => {
    setActionError(null);
    setEditor({ mode: 'create', policy: null, draft: null });
  };

  const openEdit = (policy: PolicyView) => {
    setActionError(null);
    setEditor({ mode: 'edit', policy, draft: null });
  };

  const openClone = (policy: PolicyView) => {
    setActionError(null);
    const draft = clonePolicyDraft(policy, policyText(lang, 'policyCloneSuffix'));
    setEditor({ mode: 'clone', policy, draft });
  };

  const requestDelete = (policy: PolicyView) => {
    setDeleteError(null);
    setDeleteState({ policy, blocked: policy.boundKeyCount > 0 });
  };

  const closeEditor = () => setEditor(null);

  const handleSaved = (saved: PolicyView, mode: PolicyEditorMode) => {
    setEditor(null);
    void load();
    notifyChanged();
    useNotificationStore
      .getState()
      .showNotification(
        policyText(
          lang,
          mode === 'create'
            ? 'policyCreated'
            : mode === 'clone'
              ? 'policyCloneSuccess'
              : 'policyUpdated'
        ),
        'success'
      );
    // Keep the drawer in sync when editing the detail-target policy.
    setDetailPolicy((prev) => (prev && prev.id === saved.id ? saved : prev));
  };

  const applyPolicyState = async (policy: PolicyView) => {
    if (readOnly || stateBusyId === policy.id) return;
    setStateBusyId(policy.id);
    setActionError(null);
    const next = policy.state === 'active' ? 'disabled' : 'active';
    try {
      const saved = await api.setPolicyState(policy.id, {
        state: next,
        expectedRevision: policy.revision,
      });
      setPolicies((prev) =>
        prev ? prev.map((item) => (item.id === saved.id ? saved : item)) : prev
      );
      setDetailPolicy((prev) => (prev && prev.id === saved.id ? saved : prev));
      notifyChanged();
      useNotificationStore
        .getState()
        .showNotification(
          policyText(lang, next === 'active' ? 'policyEnabled' : 'policyDisabled'),
          'success'
        );
    } catch (err) {
      if (err instanceof PublicApiError && err.code === 'governance_revision_conflict') {
        setConflictReload(true);
      } else {
        setActionError(formatGovernanceError(err, lang));
      }
    } finally {
      setStateBusyId((prev) => (prev === policy.id ? null : prev));
    }
  };

  const handleToggleState = (policy: PolicyView) => {
    if (readOnly) return;
    // Disabling an active policy that still has bound keys asks for confirmation first.
    if (policy.state === 'active' && policy.boundKeyCount > 0) {
      setActionError(null);
      setDisableState(policy);
      return;
    }
    void applyPolicyState(policy);
  };

  const confirmDisable = async () => {
    if (!disableState || stateBusyId === disableState.id) return;
    const target = disableState;
    setDisableState(null);
    await applyPolicyState(target);
  };

  const confirmDelete = async () => {
    if (!deleteState || deleteBusy || readOnly) return;
    if (deleteState.blocked) return;
    setDeleteBusy(true);
    setDeleteError(null);
    try {
      await api.deletePolicy(deleteState.policy.id, deleteState.policy.revision);
      setDeleteState(null);
      setDetailPolicy((prev) => (prev && prev.id === deleteState.policy.id ? null : prev));
      setPolicies((prev) => (prev ? prev.filter((item) => item.id !== deleteState.policy.id) : prev));
      notifyChanged();
      useNotificationStore.getState().showNotification(policyText(lang, 'policyDeleted'), 'success');
    } catch (err) {
      if (err instanceof PublicApiError && err.code === 'governance_policy_in_use') {
        // Backend race: policy acquired bindings between list load and delete.
        setDeleteState({ policy: deleteState.policy, blocked: true });
      } else if (err instanceof PublicApiError && err.code === 'governance_revision_conflict') {
        setDeleteState(null);
        setConflictReload(true);
      } else {
        setDeleteError(formatGovernanceError(err, lang));
      }
    } finally {
      setDeleteBusy(false);
    }
  };

  const openBoundKeysForGuard = () => {
    if (!deleteState) return;
    const target = deleteState.policy;
    setDeleteState(null);
    openDetail(target, 'boundKeys');
  };

  const footerSummary = useMemo(() => {
    if (!policies) return null;
    return policyText(lang, 'policyListCount', {
      shown: filtered.length,
      total: policies.length,
    });
  }, [policies, filtered.length, lang]);

  return (
    <div className={styles.page} data-testid="governance-policies-panel">
      <div className={styles.controlBar}>
        <div className={styles.field}>
          <label className={styles.srOnly} htmlFor={searchId}>
            {policyText(lang, 'search')}
          </label>
          <input
            id={searchId}
            className={styles.input}
            value={search}
            placeholder={policyText(lang, 'search')}
            data-testid="policy-search-input"
            onChange={(event) => setSearch(event.target.value)}
          />
        </div>
        <div className={styles.field}>
          <label className={styles.label} htmlFor="policy-binding-filter">
            {policyText(lang, 'policyFilterBinding')}
          </label>
          <select
            id="policy-binding-filter"
            className={styles.select}
            value={bindingFilter}
            data-testid="policy-binding-filter"
            onChange={(event) => setBindingFilter(event.target.value as BindingFilter)}
          >
            <option value="all">{policyText(lang, 'policyFilterBindingAll')}</option>
            <option value="bound">{policyText(lang, 'policyFilterBindingBound')}</option>
            <option value="unbound">{policyText(lang, 'policyFilterBindingUnbound')}</option>
          </select>
        </div>
        <div className={styles.field}>
          <label className={styles.label} htmlFor="policy-enforcement-filter">
            {policyText(lang, 'policyFilterEnforcement')}
          </label>
          <select
            id="policy-enforcement-filter"
            className={styles.select}
            value={enforcementFilter}
            data-testid="policy-enforcement-filter"
            onChange={(event) => setEnforcementFilter(event.target.value as EnforcementFilter)}
          >
            <option value="all">{policyText(lang, 'policyFilterEnforcementAll')}</option>
            <option value="observed">{policyText(lang, 'enforcementObserved')}</option>
            <option value="soft">{policyText(lang, 'enforcementSoft')}</option>
            <option value="hard">{policyText(lang, 'enforcementHard')}</option>
            <option value="mixed">{policyText(lang, 'policyMixedEnforcement')}</option>
          </select>
        </div>
        <div className={styles.controlSpacer} />
        <div className={styles.tabList} role="group" aria-label={policyText(lang, 'policyViewMode')}>
          <button
            type="button"
            className={styles.tab + (view === 'table' ? ' ' + styles.tabActive : '')}
            aria-pressed={view === 'table'}
            data-testid="policy-view-table"
            onClick={() => setView('table')}
          >
            {policyText(lang, 'policyViewTable')}
          </button>
          <button
            type="button"
            className={styles.tab + (view === 'card' ? ' ' + styles.tabActive : '')}
            aria-pressed={view === 'card'}
            data-testid="policy-view-card"
            onClick={() => setView('card')}
          >
            {policyText(lang, 'policyViewCard')}
          </button>
        </div>
        {!hideRefreshButton && (
          <Button
            variant="secondary"
            size="sm"
            onClick={() => void load()}
            loading={loading}
            data-testid="policy-refresh"
          >
            {policyText(lang, 'refresh')}
          </Button>
        )}
        <Button
          variant="primary"
          size="sm"
          disabled={readOnly}
          data-testid="policy-create"
          onClick={openCreate}
        >
          {policyText(lang, 'createPolicyTitle')}
        </Button>
      </div>

      {conflictReload && (
        <div
          className={styles.banner + ' ' + styles.bannerWarning}
          role="alert"
          data-testid="policy-conflict-banner"
        >
          <div>
            <p className={styles.bannerTitle}>{policyText(lang, 'errorRevisionConflict')}</p>
            <div className={styles.bannerActions}>
              <Button
                variant="secondary"
                size="sm"
                data-testid="policy-conflict-reload"
                onClick={() => {
                  setConflictReload(false);
                  void load();
                }}
              >
                {policyText(lang, 'refresh')}
              </Button>
              <Button
                variant="ghost"
                size="sm"
                onClick={() => setConflictReload(false)}
              >
                {policyText(lang, 'close')}
              </Button>
            </div>
          </div>
        </div>
      )}

      {actionError && (
        <div
          className={styles.banner + ' ' + styles.bannerDanger}
          role="alert"
          data-testid="policy-action-error"
        >
          <div>
            <p className={styles.bannerText}>{actionError}</p>
          </div>
        </div>
      )}

      {error && (
        <div
          className={styles.banner + ' ' + styles.bannerDanger}
          role="alert"
          data-testid="policy-load-error"
        >
          <div>
            <p className={styles.bannerText}>{error}</p>
            <div className={styles.bannerActions}>
              <Button variant="secondary" size="sm" onClick={() => void load()}>
                {policyText(lang, 'retry')}
              </Button>
            </div>
          </div>
        </div>
      )}

      {loading && policies === null && (
        <div className={styles.loadingRow} data-testid="policy-loading">
          <span className={styles.spinner} aria-hidden="true" />
          <span>{policyText(lang, 'loading')}</span>
        </div>
      )}

      {policies !== null && policies.length === 0 && (
        <div className={styles.card}>
          <div className={styles.emptyState} data-testid="policy-empty">
            <h3 className={styles.emptyTitle}>{policyText(lang, 'emptyPolicies')}</h3>
            <p className={styles.emptyHelp}>{policyText(lang, 'emptyPoliciesHelp')}</p>
          </div>
        </div>
      )}

      {policies !== null && policies.length > 0 && filtered.length === 0 && (
        <div className={styles.card}>
          <div className={styles.emptyState} data-testid="policy-filter-empty">
            <h3 className={styles.emptyTitle}>{policyText(lang, 'policyFilterEmpty')}</h3>
          </div>
        </div>
      )}

      {policies !== null && filtered.length > 0 && view === 'table' && (
        <div className={styles.card} data-testid="policy-table-view">
          <div className={styles.tableWrap}>
            <table className={styles.table + ' ' + styles.policyTable}>
              <thead>
                <tr>
                  <th>{policyText(lang, 'name')}</th>
                  <th>{policyText(lang, 'rules')}</th>
                  <th>{policyText(lang, 'quotaRuleEnforcement')}</th>
                  <th className={styles.numeric}>{policyText(lang, 'boundKeys')}</th>
                  <th>{policyText(lang, 'state')}</th>
                  <th className={styles.actionsCol}>{policyText(lang, 'actions')}</th>
                </tr>
              </thead>
              <tbody>
                {filtered.map((policy) => (
                  <tr key={policy.id} data-testid={`policy-row-${policy.id}`}>
                    <td>
                      <button
                        type="button"
                        className={styles.nameButton}
                        data-testid={`policy-open-${policy.id}`}
                        onClick={() => openDetail(policy)}
                      >
                        {policy.name}
                      </button>
                    </td>
                    <td>
                      <SummaryChips lang={lang} policy={policy} />
                    </td>
                    <td>
                      <EnforcementBadges lang={lang} policy={policy} />
                    </td>
                    <td className={styles.numeric} data-testid={`policy-bound-count-${policy.id}`}>
                      {policy.boundKeyCount}
                    </td>
                    <td>
                      <span
                        className={
                          styles.badge +
                          ' ' +
                          (policy.state === 'active' ? styles.badgeSuccess : styles.badgeWarning)
                        }
                        data-testid={`policy-state-${policy.id}`}
                      >
                        {policyText(lang, policy.state === 'active' ? 'active' : 'disabled')}
                      </span>
                    </td>
                    <td className={styles.actionsCol}>
                      <div className={styles.cellActions}>
                        <Button
                          variant="ghost"
                          size="xs"
                          type="button"
                          disabled={readOnly}
                          data-testid={`policy-edit-${policy.id}`}
                          onClick={() => openEdit(policy)}
                        >
                          {policyText(lang, 'edit')}
                        </Button>
                        <Button
                          variant="ghost"
                          size="xs"
                          type="button"
                          disabled={readOnly}
                          data-testid={`policy-copy-${policy.id}`}
                          onClick={() => openClone(policy)}
                        >
                          {policyText(lang, 'copy')}
                        </Button>
                        <Button
                          variant="ghost"
                          size="xs"
                          type="button"
                          disabled={readOnly || stateBusyId === policy.id}
                          data-testid={`policy-toggle-${policy.id}`}
                          onClick={() => handleToggleState(policy)}
                        >
                          {policy.state === 'active'
                            ? policyText(lang, 'policyStateDeactivate')
                            : policyText(lang, 'policyStateActivate')}
                        </Button>
                        <Button
                          variant="ghost"
                          size="xs"
                          type="button"
                          className={styles.dangerTextBtn}
                          disabled={readOnly}
                          data-testid={`policy-delete-${policy.id}`}
                          onClick={() => requestDelete(policy)}
                        >
                          {policyText(lang, 'delete')}
                        </Button>
                      </div>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
          {footerSummary && (
            <div className={styles.cardFooter} data-testid="policy-count-summary">
              {footerSummary}
            </div>
          )}
        </div>
      )}

      {policies !== null && filtered.length > 0 && view === 'card' && (
        <div className={styles.policyCardGrid} data-testid="policy-card-view">
          {filtered.map((policy) => (
            <div key={policy.id} className={styles.card} data-testid={`policy-card-${policy.id}`}>
              <div className={styles.cardHeader}>
                <button
                  type="button"
                  className={styles.nameButton + ' ' + styles.cardTitle}
                  data-testid={`policy-open-${policy.id}`}
                  onClick={() => openDetail(policy)}
                >
                  {policy.name}
                </button>
                <span className={styles.badgeRow}>
                  <span
                    className={
                      styles.badge +
                      ' ' +
                      (policy.state === 'active' ? styles.badgeSuccess : styles.badgeWarning)
                    }
                  >
                    {policyText(lang, policy.state === 'active' ? 'active' : 'disabled')}
                  </span>
                  <span className={styles.badge} data-testid={`policy-bound-count-${policy.id}`}>
                    {policy.boundKeyCount} {policyText(lang, 'boundKeys')}
                  </span>
                </span>
              </div>
              <div className={styles.cardBody}>
                <SummaryChips lang={lang} policy={policy} />
                <EnforcementBadges lang={lang} policy={policy} />
                <div className={styles.cellActions}>
                  <Button
                    variant="ghost"
                    size="xs"
                    type="button"
                    disabled={readOnly}
                    data-testid={`policy-edit-${policy.id}`}
                    onClick={() => openEdit(policy)}
                  >
                    {policyText(lang, 'edit')}
                  </Button>
                  <Button
                    variant="ghost"
                    size="xs"
                    type="button"
                    disabled={readOnly}
                    data-testid={`policy-copy-${policy.id}`}
                    onClick={() => openClone(policy)}
                  >
                    {policyText(lang, 'copy')}
                  </Button>
                  <Button
                    variant="ghost"
                    size="xs"
                    type="button"
                    disabled={readOnly || stateBusyId === policy.id}
                    data-testid={`policy-toggle-${policy.id}`}
                    onClick={() => handleToggleState(policy)}
                  >
                    {policy.state === 'active'
                      ? policyText(lang, 'policyStateDeactivate')
                      : policyText(lang, 'policyStateActivate')}
                  </Button>
                  <Button
                    variant="ghost"
                    size="xs"
                    type="button"
                    className={styles.dangerTextBtn}
                    disabled={readOnly}
                    data-testid={`policy-delete-${policy.id}`}
                    onClick={() => requestDelete(policy)}
                  >
                    {policyText(lang, 'delete')}
                  </Button>
                </div>
              </div>
            </div>
          ))}
        </div>
      )}

      {detailPolicy && (
        <PolicyDetailDrawer
          api={api}
          lang={lang}
          policy={detailPolicy}
          readOnly={readOnly}
          initialTab={detailTab}
          onClose={() => setDetailPolicy(null)}
          onEdit={(policy) => {
            setDetailPolicy(null);
            openEdit(policy);
          }}
          onCopy={(policy) => {
            setDetailPolicy(null);
            openClone(policy);
          }}
          onDelete={(policy) => requestDelete(policy)}
          onNavigateToKey={onNavigateToKey}
          onChanged={() => {
            void load();
            notifyChanged();
          }}
        />
      )}

      {editor && (
        <PolicyEditorModal
          api={api}
          lang={lang}
          mode={editor.mode}
          policy={editor.policy}
          initialDraft={editor.draft}
          readOnly={readOnly}
          onClose={closeEditor}
          onSaved={handleSaved}
        />
      )}

      {disableState && (
        <Modal
          open
          title={policyText(lang, 'policyDisableTitle')}
          onClose={() => setDisableState(null)}
          footer={
            <>
              <Button variant="ghost" onClick={() => setDisableState(null)}>
                {policyText(lang, 'cancel')}
              </Button>
              <Button
                variant="danger"
                data-testid="policy-disable-confirm"
                onClick={() => void confirmDisable()}
              >
                {policyText(lang, 'policyStateDeactivate')}
              </Button>
            </>
          }
        >
          <div className={styles.modalBody} data-testid="policy-disable-modal">
            <p>{policyText(lang, 'policyDisableConfirm', { name: disableState.name })}</p>
            <p className={styles.sectionHelp} data-testid="policy-disable-bound-warning">
              {policyText(lang, 'policyDisableBoundWarning', { count: disableState.boundKeyCount })}
            </p>
          </div>
        </Modal>
      )}

      {deleteState && (
        <Modal
          open
          title={policyText(lang, 'policyDeleteTitle')}
          onClose={deleteBusy ? () => undefined : () => setDeleteState(null)}
          closeDisabled={deleteBusy}
          footer={
            deleteState.blocked ? (
              <>
                <Button variant="ghost" onClick={() => setDeleteState(null)}>
                  {policyText(lang, 'cancel')}
                </Button>
                <Button
                  variant="primary"
                  data-testid="policy-delete-guard-open-bindings"
                  onClick={openBoundKeysForGuard}
                >
                  {policyText(lang, 'policyDeleteGuardOpenBindings')}
                </Button>
              </>
            ) : (
              <>
                <Button
                  variant="ghost"
                  onClick={() => setDeleteState(null)}
                  disabled={deleteBusy}
                >
                  {policyText(lang, 'cancel')}
                </Button>
                <Button
                  variant="danger"
                  onClick={() => void confirmDelete()}
                  loading={deleteBusy}
                  disabled={readOnly}
                  data-testid="policy-delete-confirm"
                >
                  {policyText(lang, 'delete')}
                </Button>
              </>
            )
          }
        >
          <div className={styles.modalBody} data-testid="policy-delete-modal">
            {deleteState.blocked ? (
              <div
                className={styles.banner + ' ' + styles.bannerWarning}
                data-testid="policy-delete-guard"
              >
                <div>
                  <p className={styles.bannerTitle}>
                    {policyText(lang, 'policyDeleteGuardBound', {
                      count: deleteState.policy.boundKeyCount,
                    })}
                  </p>
                  <p className={styles.bannerText}>{policyText(lang, 'policyDeleteHelp')}</p>
                </div>
              </div>
            ) : (
              <>
                <p data-testid="policy-delete-confirm-text">
                  {policyText(lang, 'policyDeleteConfirmNamed', { name: deleteState.policy.name })}
                </p>
                <p className={styles.sectionHelp} data-testid="policy-delete-audit-note">
                  {policyText(lang, 'policyDeleteAuditNote')}
                </p>
                <p className={styles.sectionHelp}>{policyText(lang, 'policyDeleteGuardReady')}</p>
              </>
            )}
            {deleteError && (
              <p className={styles.fieldError} role="alert" data-testid="policy-delete-error">
                {deleteError}
              </p>
            )}
          </div>
        </Modal>
      )}
    </div>
  );
}
