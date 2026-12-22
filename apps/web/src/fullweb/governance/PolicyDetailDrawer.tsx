import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  DRAWER_WIDTH,
  DrawerActionFooter,
  DrawerBodyShell,
  DrawerDangerButton,
  DrawerDefinitionList,
  DrawerDlRow,
  DrawerEmptyBox,
  DrawerIdentityHeader,
  DrawerNotice,
  DrawerSectionCard,
  DrawerStatusPill,
  DrawerSubViewHeader,
  DrawerTabBar,
  DrawerTabPanel,
  DrawerViewport,
  useDrawerSubViewEscape,
  type DrawerStatusTone,
  type DrawerTabItem,
} from '@/components/common/WorkspaceDrawer';
import { Button } from '@/components/ui/Button';
import { Drawer } from '@/components/ui/Drawer';
import { InfoTooltip } from '@/components/ui/InfoTooltip';
import { LoadingSpinner } from '@/components/ui/LoadingSpinner';
import {
  IconCopy,
  IconExternalLink,
  IconPencil,
  IconShield,
  IconTriangleAlert,
} from '@/components/ui/icons';
import { useNotificationStore } from '@/stores/useNotificationStore';
import {
  governanceLifecycleKey,
  governanceText as g,
  governanceWeekdayKey,
} from '../../i18n/governanceWorkspace';
import {
  formatGovernanceError,
  type GovernanceApi,
  type GovernanceKeyLifecycle,
  type PolicyBindingSummaryItem,
  type PolicyView,
} from '../governanceApi';
import { PublicApiError } from '../publicApi';
import {
  CollapsibleSection,
  GovernanceStatePill,
  RuleIntentBadge,
} from './components/GovernanceStatusPrimitives';
import { formatProtocolDisplay } from './governanceFormat';
import {
  formatQuotaRuleSentence,
  formatTimestampCompact,
  formatTrafficSummaryParts,
} from './governanceIntent';
import { formatScheduleMinute, normalizeScheduleDays } from './governanceNumeric';
import styles from './governance.module.scss';

export type PolicyDetailTab = 'overview' | 'bindings';

export interface PolicyDetailDrawerProps {
  open: boolean;
  policy: PolicyView | null;
  api: GovernanceApi;
  lang: string;
  readOnly: boolean;
  initialTab?: PolicyDetailTab;
  onClose: () => void;
  onEdit: (policy: PolicyView) => void;
  onClone: (policy: PolicyView) => void;
  onPolicyUpdated: (updated: PolicyView) => void;
  onPolicyDeleted: (policyId: string) => void;
  onNavigateToKey?: (apiKeyId: string) => void;
  onStatusRefreshNeeded?: () => void;
  onConflictReload?: () => void;
}

type DetailSubView = 'none' | 'confirm_disable' | 'confirm_delete';

function lifecycleTone(lifecycle: GovernanceKeyLifecycle): DrawerStatusTone {
  switch (lifecycle) {
    case 'active':
      return 'success';
    case 'paused':
      return 'warning';
    default:
      return 'danger';
  }
}

export function PolicyDetailDrawer({
  open,
  policy,
  api,
  lang,
  readOnly,
  initialTab,
  onClose,
  onEdit,
  onClone,
  onPolicyUpdated,
  onPolicyDeleted,
  onNavigateToKey,
  onStatusRefreshNeeded,
  onConflictReload,
}: PolicyDetailDrawerProps) {
  const bodyRef = useRef<HTMLDivElement | null>(null);
  const copyTimerRef = useRef<number | null>(null);
  const bindingsTokenRef = useRef(0);
  const snapshotSeqRef = useRef(0);
  const unbindSeqRef = useRef(0);
  const mountedRef = useRef(true);
  const langRef = useRef(lang);
  langRef.current = lang;
  const activePolicyIdRef = useRef<string | null>(null);

  const [tab, setTab] = useState<PolicyDetailTab>(initialTab ?? 'overview');
  const [subView, setSubView] = useState<DetailSubView>('none');
  const [metadataOpen, setMetadataOpen] = useState(false);
  const [copiedId, setCopiedId] = useState(false);

  const [mutating, setMutating] = useState(false);
  const [actionError, setActionError] = useState<string | null>(null);
  const [conflictDetected, setConflictDetected] = useState(false);
  const [deleteBlocked, setDeleteBlocked] = useState(false);
  const [deleteHistorical, setDeleteHistorical] = useState(false);

  const [bindings, setBindings] = useState<PolicyBindingSummaryItem[] | null>(null);
  const [bindingsLoading, setBindingsLoading] = useState(false);
  const [bindingsError, setBindingsError] = useState<string | null>(null);
  const [unbindBusyId, setUnbindBusyId] = useState<string | null>(null);
  const [unbindError, setUnbindError] = useState<string | null>(null);

  const policyId = policy?.id ?? null;
  activePolicyIdRef.current = open && policy ? policy.id : null;

  useEffect(() => {
    snapshotSeqRef.current += 1;
    unbindSeqRef.current += 1;
    bindingsTokenRef.current += 1;
    setUnbindBusyId(null);
  }, [open, policyId]);

  useEffect(() => {
    if (!open || !policyId) return;
    setTab(initialTab ?? 'overview');
    setSubView('none');
    setMetadataOpen(false);
    setActionError(null);
    setConflictDetected(false);
    setDeleteBlocked(false);
    setDeleteHistorical(false);
    setUnbindError(null);
    setBindings(null);
    setBindingsError(null);
    if (bodyRef.current) {
      bodyRef.current.scrollTop = 0;
    }
  }, [open, policyId, initialTab]);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      if (copyTimerRef.current !== null) {
        window.clearTimeout(copyTimerRef.current);
      }
      bindingsTokenRef.current += 1;
      snapshotSeqRef.current += 1;
      unbindSeqRef.current += 1;
    };
  }, []);

  const exitSubView = useCallback(() => {
    setSubView('none');
    setActionError(null);
    setConflictDetected(false);
    setDeleteBlocked(false);
    setDeleteHistorical(false);
  }, []);

  useDrawerSubViewEscape(open && subView !== 'none', exitSubView, mutating);

  const loadBindings = useCallback(async () => {
    const targetPolicyId = policyId;
    if (!targetPolicyId) return;
    const token = bindingsTokenRef.current + 1;
    bindingsTokenRef.current = token;
    setBindingsLoading(true);
    setBindingsError(null);
    try {
      const response = await api.listPolicyBindings(targetPolicyId);
      if (
        bindingsTokenRef.current !== token ||
        activePolicyIdRef.current !== targetPolicyId
      ) {
        return;
      }
      setBindings(response.bindings);
    } catch (err) {
      if (
        bindingsTokenRef.current !== token ||
        activePolicyIdRef.current !== targetPolicyId
      ) {
        return;
      }
      setBindingsError(formatGovernanceError(err, langRef.current));
    } finally {
      if (
        bindingsTokenRef.current === token &&
        activePolicyIdRef.current === targetPolicyId
      ) {
        setBindingsLoading(false);
      }
    }
  }, [api, policyId]);

  useEffect(() => {
    if (!open || !policyId || tab !== 'bindings') return;
    void loadBindings();
    return () => {
      bindingsTokenRef.current += 1;
    };
  }, [open, policyId, tab, loadBindings]);

  const handleCopyId = async () => {
    if (!policy) return;
    try {
      await navigator.clipboard.writeText(policy.id);
      setCopiedId(true);
      if (copyTimerRef.current !== null) {
        window.clearTimeout(copyTimerRef.current);
      }
      copyTimerRef.current = window.setTimeout(() => {
        setCopiedId(false);
        copyTimerRef.current = null;
      }, 1500);
    } catch {
      // Clipboard API may be unavailable in restricted contexts.
    }
  };

  const refreshPolicySnapshot = useCallback(async (): Promise<PolicyView | null> => {
    const targetPolicyId = activePolicyIdRef.current;
    if (!targetPolicyId) return null;
    const seq = snapshotSeqRef.current + 1;
    snapshotSeqRef.current = seq;
    try {
      const fresh = await api.getPolicy(targetPolicyId);
      if (
        !mountedRef.current ||
        snapshotSeqRef.current !== seq ||
        activePolicyIdRef.current !== targetPolicyId
      ) {
        return null;
      }
      onPolicyUpdated(fresh);
      return fresh;
    } catch {
      // Parent conflict reload handles broader errors.
      return null;
    }
  }, [api, onPolicyUpdated]);

  const handleConflict = useCallback(() => {
    setConflictDetected(true);
    setActionError(g(langRef.current, 'errorRevisionConflict'));
    onConflictReload?.();
    void refreshPolicySnapshot();
  }, [onConflictReload, refreshPolicySnapshot]);

  const performToggleState = async (nextState: 'active' | 'disabled') => {
    if (!policy || readOnly || mutating) return;
    setMutating(true);
    setActionError(null);
    setConflictDetected(false);
    try {
      const updated = await api.setPolicyState(policy.id, {
        expectedRevision: policy.revision,
        state: nextState,
      });
      setSubView('none');
      onPolicyUpdated(updated);
      onStatusRefreshNeeded?.();
      useNotificationStore
        .getState()
        .showNotification(
          g(langRef.current, nextState === 'active' ? 'policyEnabled' : 'policyDisabled'),
          'success'
        );
    } catch (err) {
      if (err instanceof PublicApiError && err.code === 'governance_revision_conflict') {
        handleConflict();
      } else {
        setActionError(formatGovernanceError(err, langRef.current));
      }
    } finally {
      setMutating(false);
    }
  };

  const performDelete = async () => {
    if (!policy || readOnly || mutating) return;
    if (deleteBlocked || policy.boundKeyCount > 0) return;
    setMutating(true);
    setActionError(null);
    setConflictDetected(false);
    try {
      await api.deletePolicy(policy.id, policy.revision);
      exitSubView();
      onPolicyDeleted(policy.id);
      onStatusRefreshNeeded?.();
      useNotificationStore
        .getState()
        .showNotification(g(langRef.current, 'policyDeleted'), 'success');
    } catch (err) {
      if (err instanceof PublicApiError && err.code === 'governance_policy_in_use') {
        const targetPolicyId = policy.id;
        const fresh = await refreshPolicySnapshot();
        if (!mountedRef.current || activePolicyIdRef.current !== targetPolicyId) return;
        setDeleteBlocked(true);
        setDeleteHistorical((fresh?.boundKeyCount ?? policy.boundKeyCount) === 0);
      } else if (err instanceof PublicApiError && err.code === 'governance_revision_conflict') {
        handleConflict();
      } else {
        setActionError(formatGovernanceError(err, langRef.current));
      }
    } finally {
      if (mountedRef.current) setMutating(false);
    }
  };

  const handleUnbind = async (binding: PolicyBindingSummaryItem) => {
    if (!policy || readOnly || unbindBusyId) return;
    const targetPolicyId = policy.id;
    const seq = unbindSeqRef.current + 1;
    unbindSeqRef.current = seq;
    setUnbindBusyId(binding.apiKeyId);
    setUnbindError(null);
    try {
      await api.unbindKeyPolicy(binding.apiKeyId, {
        expectedBindingRevision: binding.bindingRevision,
        expectedPolicyId: targetPolicyId,
      });
      if (
        !mountedRef.current ||
        unbindSeqRef.current !== seq ||
        activePolicyIdRef.current !== targetPolicyId
      ) {
        return;
      }
      setBindings((prev) =>
        prev ? prev.filter((item) => item.apiKeyId !== binding.apiKeyId) : prev
      );
      useNotificationStore
        .getState()
        .showNotification(g(langRef.current, 'unbindKeySuccess'), 'success');
      onStatusRefreshNeeded?.();
      await refreshPolicySnapshot();
    } catch (err) {
      if (
        !mountedRef.current ||
        unbindSeqRef.current !== seq ||
        activePolicyIdRef.current !== targetPolicyId
      ) {
        return;
      }
      if (err instanceof PublicApiError && err.code === 'governance_revision_conflict') {
        setUnbindError(g(langRef.current, 'bindingStaleRevision'));
        void loadBindings();
      } else if (err instanceof PublicApiError && err.code === 'governance_not_found') {
        setUnbindError(formatGovernanceError(err, langRef.current));
        void loadBindings();
      } else {
        setUnbindError(formatGovernanceError(err, langRef.current));
      }
    } finally {
      if (
        mountedRef.current &&
        unbindSeqRef.current === seq &&
        activePolicyIdRef.current === targetPolicyId
      ) {
        setUnbindBusyId(null);
      }
    }
  };

  const trafficParts = useMemo(
    () => formatTrafficSummaryParts(policy?.traffic, lang),
    [policy?.traffic, lang]
  );

  const tabItems = useMemo<DrawerTabItem<PolicyDetailTab>[]>(
    () => [
      {
        id: 'overview',
        label: g(lang, 'overview'),
        testId: 'policy-detail-tab-overview',
      },
      {
        id: 'bindings',
        label: g(lang, 'boundKeys'),
        count: policy?.boundKeyCount ?? 0,
        testId: 'policy-detail-tab-bindings',
      },
    ],
    [lang, policy?.boundKeyCount]
  );

  const hasExtraAccess = Boolean(
    policy?.ipAccess || policy?.endpointAccess || policy?.scheduleAccess
  );

  const handleClose = () => {
    if (mutating) return;
    onClose();
  };

  const isDeleteDisabled = Boolean(readOnly || !policy || policy.boundKeyCount > 0);
  const isConflictReloadable = conflictDetected && Boolean(onConflictReload);

  const footer = !policy ? null : subView === 'confirm_disable' ? (
    <DrawerActionFooter
      left={
        <Button
          type="button"
          variant="ghost"
          size="sm"
          disabled={mutating}
          onClick={exitSubView}
        >
          {g(lang, 'cancel')}
        </Button>
      }
      right={
        <Button
          type="button"
          variant="danger"
          size="sm"
          loading={mutating}
          disabled={readOnly || conflictDetected}
          data-testid="policy-detail-disable-confirm"
          onClick={() => void performToggleState('disabled')}
        >
          {g(lang, 'policyStateDeactivate')}
        </Button>
      }
    />
  ) : subView === 'confirm_delete' ? (
    <DrawerActionFooter
      left={
        <Button
          type="button"
          variant="ghost"
          size="sm"
          disabled={mutating}
          onClick={exitSubView}
        >
          {g(lang, 'cancel')}
        </Button>
      }
      right={
        deleteBlocked || policy.boundKeyCount > 0 ? (
          !deleteHistorical && policy.boundKeyCount > 0 ? (
            <Button
              type="button"
              variant="primary"
              size="sm"
              data-testid="policy-detail-open-bindings"
              onClick={() => {
                exitSubView();
                setTab('bindings');
              }}
            >
              {g(lang, 'uxOpenBoundKeys')}
            </Button>
          ) : null
        ) : (
          <Button
            type="button"
            variant="danger"
            size="sm"
            loading={mutating}
            disabled={readOnly || conflictDetected}
            data-testid="policy-detail-delete-confirm"
            onClick={() => void performDelete()}
          >
            {g(lang, 'delete')}
          </Button>
        )
      }
    />
  ) : (
    <DrawerActionFooter
      left={
        <div className={styles.inlineActions}>
          <span className={styles.inlineActions}>
            <DrawerDangerButton
              type="button"
              disabled={isDeleteDisabled || mutating}
              data-testid="policy-detail-delete-btn"
              onClick={() => {
                setActionError(null);
                setConflictDetected(false);
                setDeleteBlocked(false);
                setDeleteHistorical(false);
                setSubView('confirm_delete');
              }}
            >
              {g(lang, 'delete')}
            </DrawerDangerButton>
            {policy.boundKeyCount > 0 ? (
              <InfoTooltip
                content={g(lang, 'policyDeleteGuardBound', { count: policy.boundKeyCount })}
                ariaLabel={g(lang, 'policyDeleteHelp')}
              />
            ) : null}
          </span>
          <Button
            type="button"
            variant="secondary"
            size="sm"
            loading={mutating}
            disabled={readOnly}
            data-testid="policy-detail-toggle-state-btn"
            onClick={() => {
              setActionError(null);
              setConflictDetected(false);
              if (policy.state === 'active' && policy.boundKeyCount > 0) {
                setSubView('confirm_disable');
              } else {
                void performToggleState(policy.state === 'active' ? 'disabled' : 'active');
              }
            }}
          >
            {g(lang, policy.state === 'active' ? 'policyStateDeactivate' : 'policyStateActivate')}
          </Button>
        </div>
      }
      right={
        <div className={styles.inlineActions}>
          <Button
            type="button"
            variant="secondary"
            size="sm"
            disabled={readOnly || mutating}
            data-testid="policy-detail-clone-btn"
            onClick={() => onClone(policy)}
          >
            <IconCopy size={14} />
            <span>{g(lang, 'copy')}</span>
          </Button>
          <Button
            type="button"
            variant="primary"
            size="sm"
            disabled={readOnly || mutating}
            data-testid="policy-detail-edit-btn"
            onClick={() => onEdit(policy)}
          >
            <IconPencil size={14} />
            <span>{g(lang, 'edit')}</span>
          </Button>
        </div>
      }
    />
  );

  return (
    <Drawer
      open={open && Boolean(policy)}
      width={DRAWER_WIDTH.MD}
      onClose={handleClose}
      closeDisabled={mutating}
      bodyRef={bodyRef}
      title={
        policy ? (
          <DrawerIdentityHeader
            icon={<IconShield size={18} />}
            iconBoxed
            title={policy.name}
            metaItems={[
              <GovernanceStatePill
                key="state"
                state={policy.state}
                lang={lang}
                testId="policy-detail-state"
              />,
              `${g(lang, 'boundKeys')}: ${policy.boundKeyCount}`,
              `${g(lang, 'updated')}: ${formatTimestampCompact(policy.updatedAtMs, lang)}`,
            ]}
          />
        ) : undefined
      }
      footer={footer}
    >
      {policy ? (
        <DrawerBodyShell
          testId="policy-detail-drawer"
          tabs={
            subView === 'none' ? (
              <DrawerTabBar<PolicyDetailTab>
                idBase="policy-detail"
                ariaLabel={g(lang, 'policyDetailTitle')}
                items={tabItems}
                activeTab={tab}
                onChange={setTab}
                scrollContainerRef={bodyRef}
              />
            ) : undefined
          }
        >
          <DrawerViewport>
            {subView === 'confirm_disable' ? (
              <div className={styles.subViewStack} data-testid="policy-detail-disable-subview">
                <DrawerSubViewHeader
                  backLabel={g(lang, 'back')}
                  backDisabled={mutating}
                  onBack={exitSubView}
                  title={g(lang, 'uxDeactivateSubViewTitle')}
                />
                <DrawerNotice tone="warning" icon={<IconTriangleAlert size={16} />}>
                  {g(lang, 'uxDeactivateImpactDesc', {
                    name: policy.name,
                    count: policy.boundKeyCount,
                  })}
                </DrawerNotice>
                {actionError ? (
                  <DrawerNotice
                    tone="danger"
                    icon={<IconTriangleAlert size={16} />}
                    action={
                      isConflictReloadable ? (
                        <Button
                          type="button"
                          variant="secondary"
                          size="sm"
                          onClick={() => {
                            setConflictDetected(false);
                            setActionError(null);
                            onConflictReload?.();
                          }}
                        >
                          {g(lang, 'refresh')}
                        </Button>
                      ) : undefined
                    }
                  >
                    {actionError}
                  </DrawerNotice>
                ) : null}
              </div>
            ) : subView === 'confirm_delete' ? (
              <div className={styles.subViewStack} data-testid="policy-detail-delete-subview">
                <DrawerSubViewHeader
                  backLabel={g(lang, 'back')}
                  backDisabled={mutating}
                  onBack={exitSubView}
                  title={g(lang, 'uxDeleteSubViewTitle')}
                />
                {deleteBlocked || policy.boundKeyCount > 0 ? (
                  !deleteHistorical && policy.boundKeyCount > 0 ? (
                    <DrawerNotice
                      tone="warning"
                      icon={<IconTriangleAlert size={16} />}
                      title={g(lang, 'policyDeleteGuardBound', { count: policy.boundKeyCount })}
                    >
                      {g(lang, 'policyDeleteHelp')}
                    </DrawerNotice>
                  ) : (
                    <DrawerNotice tone="warning" icon={<IconTriangleAlert size={16} />}>
                      {g(lang, 'uxPolicyInUseHistorical')}
                    </DrawerNotice>
                  )
                ) : (
                  <DrawerNotice
                    tone="danger"
                    icon={<IconTriangleAlert size={16} />}
                    title={g(lang, 'policyDeleteConfirmNamed', { name: policy.name })}
                  >
                    {g(lang, 'uxDeleteAuditNote')}
                  </DrawerNotice>
                )}
                {actionError ? (
                  <DrawerNotice
                    tone="danger"
                    icon={<IconTriangleAlert size={16} />}
                    action={
                      isConflictReloadable ? (
                        <Button
                          type="button"
                          variant="secondary"
                          size="sm"
                          onClick={() => {
                            setConflictDetected(false);
                            setActionError(null);
                            onConflictReload?.();
                          }}
                        >
                          {g(lang, 'refresh')}
                        </Button>
                      ) : undefined
                    }
                  >
                    {actionError}
                  </DrawerNotice>
                ) : null}
              </div>
            ) : (
              <>
                <DrawerTabPanel
                  id="policy-detail-panel-overview"
                  labelledBy="policy-detail-tab-overview"
                  hidden={tab !== 'overview'}
                  testId="policy-detail-overview-tab"
                >
                  {actionError ? (
                    <DrawerNotice
                      tone="danger"
                      icon={<IconTriangleAlert size={16} />}
                      action={
                        isConflictReloadable ? (
                          <Button
                            type="button"
                            variant="secondary"
                            size="sm"
                            onClick={() => {
                              setConflictDetected(false);
                              setActionError(null);
                              onConflictReload?.();
                            }}
                          >
                            {g(lang, 'refresh')}
                          </Button>
                        ) : undefined
                      }
                    >
                      {actionError}
                    </DrawerNotice>
                  ) : null}

                  {policy.state === 'disabled' ? (
                    <DrawerNotice tone="warning" icon={<IconTriangleAlert size={16} />}>
                      {g(lang, 'policyStateDisabledNote')}
                    </DrawerNotice>
                  ) : null}

                  <DrawerSectionCard title={g(lang, 'rules')}>
                    {policy.rules.length === 0 ? (
                      <p className={styles.fieldHint}>{g(lang, 'uxPolicyNotConfigured')}</p>
                    ) : (
                      <div className={styles.settingsList}>
                        {policy.rules.map((rule, index) => (
                          <div
                            key={rule.id ?? `rule-${index}`}
                            className={styles.settingsRow}
                            data-testid={`policy-detail-rule-${index}`}
                          >
                            <div className={styles.subViewStack}>
                              <div className={styles.inlineActions}>
                                <RuleIntentBadge
                                  rule={rule}
                                  lang={lang}
                                  testId={`policy-detail-rule-badge-${index}`}
                                />
                                {rule.modelSelector ? (
                                  <span className={styles.tagChip}>
                                    {g(lang, 'uxRuleModelScoped', { model: rule.modelSelector })}
                                  </span>
                                ) : null}
                              </div>
                              <span>{formatQuotaRuleSentence(rule, lang)}</span>
                            </div>
                          </div>
                        ))}
                      </div>
                    )}
                  </DrawerSectionCard>

                  <DrawerSectionCard title={g(lang, 'uxSectionProtectionTitle')}>
                    <DrawerDefinitionList>
                      <DrawerDlRow label={g(lang, 'policyDetailTraffic')}>
                        {trafficParts.length === 0 ? (
                          <span className={styles.fieldHint}>{g(lang, 'uxPolicyNotConfigured')}</span>
                        ) : (
                          <div className={styles.subViewStack}>
                            <span>{trafficParts.join(' · ')}</span>
                            {policy.traffic?.modelLimits && policy.traffic.modelLimits.length > 0 ? (
                              <div className={styles.tagRow}>
                                {policy.traffic.modelLimits.map((override) => {
                                  const metrics = [
                                    override.rpm ? `${override.rpm} ${g(lang, 'unitRpm')}` : '',
                                    override.burst
                                      ? `${override.burst} ${g(lang, 'unitBurst')}`
                                      : '',
                                    override.rps ? `${override.rps} ${g(lang, 'unitRps')}` : '',
                                    override.rpsBurst
                                      ? `${override.rpsBurst} ${g(lang, 'unitRpsBurst')}`
                                      : '',
                                    override.maxConcurrent
                                      ? `${override.maxConcurrent} ${g(lang, 'unitConcurrency')}`
                                      : '',
                                  ]
                                    .filter(Boolean)
                                    .join(', ');
                                  return (
                                    <span key={override.model} className={styles.tagChip}>
                                      {`${override.model}: ${metrics}`}
                                    </span>
                                  );
                                })}
                              </div>
                            ) : null}
                          </div>
                        )}
                      </DrawerDlRow>

                      <DrawerDlRow label={g(lang, 'policyDetailModelAccess')}>
                        {!policy.modelAccess ? (
                          <span className={styles.fieldHint}>{g(lang, 'uxPolicyNotConfigured')}</span>
                        ) : (
                          <div className={styles.subViewStack}>
                            <div className={styles.tagRow}>
                              <DrawerStatusPill tone="info">
                                {g(
                                  lang,
                                  policy.modelAccess.mode === 'allowlist'
                                    ? 'uxAccessModeAllow'
                                    : 'uxAccessModeDeny'
                                )}
                              </DrawerStatusPill>
                              {policy.modelAccess.denyReservedPrefixes ? (
                                <DrawerStatusPill tone="warning">
                                  {g(lang, 'modelAccessDenyReserved')}
                                </DrawerStatusPill>
                              ) : null}
                            </div>
                            {policy.modelAccess.models.length > 0 ? (
                              <div className={styles.tagRow}>
                                {policy.modelAccess.models.map((model) => (
                                  <span key={model} className={`${styles.tagChip} ${styles.mono}`}>
                                    {model}
                                  </span>
                                ))}
                              </div>
                            ) : policy.modelAccess.mode === 'allowlist' ? (
                              <DrawerNotice tone="warning" icon={<IconTriangleAlert size={14} />}>
                                {g(lang, 'uxEmptyModelAllowlistWarning')}
                              </DrawerNotice>
                            ) : (
                              <span className={styles.fieldHint}>{g(lang, 'none')}</span>
                            )}
                          </div>
                        )}
                      </DrawerDlRow>

                      {policy.ipAccess ? (
                        <DrawerDlRow label={g(lang, 'policyDetailIpAccess')}>
                          <div className={styles.subViewStack}>
                            <div className={styles.tagRow}>
                              <DrawerStatusPill tone="info">
                                {g(
                                  lang,
                                  policy.ipAccess.mode === 'allowlist'
                                    ? 'uxAccessModeAllow'
                                    : 'uxAccessModeDeny'
                                )}
                              </DrawerStatusPill>
                            </div>
                            {(policy.ipAccess.cidrs?.length ?? 0) > 0 ? (
                              <div className={styles.tagRow}>
                                {(policy.ipAccess.cidrs ?? []).map((cidr) => (
                                  <span key={cidr} className={`${styles.tagChip} ${styles.mono}`}>
                                    {cidr}
                                  </span>
                                ))}
                              </div>
                            ) : policy.ipAccess.mode === 'allowlist' ? (
                              <DrawerNotice tone="warning" icon={<IconTriangleAlert size={14} />}>
                                {g(lang, 'uxEmptyIpAllowlistWarning')}
                              </DrawerNotice>
                            ) : (
                              <span className={styles.fieldHint}>{g(lang, 'none')}</span>
                            )}
                          </div>
                        </DrawerDlRow>
                      ) : null}

                      {policy.endpointAccess ? (
                        <DrawerDlRow label={g(lang, 'policyDetailEndpointAccess')}>
                          <div className={styles.subViewStack}>
                            <div className={styles.tagRow}>
                              <DrawerStatusPill tone="info">
                                {g(
                                  lang,
                                  policy.endpointAccess.mode === 'allowlist'
                                    ? 'uxAccessModeAllow'
                                    : 'uxAccessModeDeny'
                                )}
                              </DrawerStatusPill>
                              {policy.endpointAccess.denyUngovernedSpecialPaths ? (
                                <DrawerStatusPill tone="warning">
                                  {g(lang, 'endpointAccessDenyUngoverned')}
                                </DrawerStatusPill>
                              ) : null}
                            </div>
                            {(policy.endpointAccess.protocols?.length ?? 0) > 0 ||
                            (policy.endpointAccess.endpoints?.length ?? 0) > 0 ? (
                              <div className={styles.tagRow}>
                                {(policy.endpointAccess.protocols ?? []).map((protocol) => (
                                  <span key={protocol} className={styles.tagChip}>
                                    {formatProtocolDisplay(protocol, lang)}
                                  </span>
                                ))}
                                {(policy.endpointAccess.endpoints ?? []).map((endpoint) => (
                                  <span
                                    key={endpoint}
                                    className={`${styles.tagChip} ${styles.mono}`}
                                  >
                                    {endpoint}
                                  </span>
                                ))}
                              </div>
                            ) : policy.endpointAccess.mode === 'allowlist' ? (
                              <DrawerNotice tone="warning" icon={<IconTriangleAlert size={14} />}>
                                {g(lang, 'uxEmptyEndpointAllowlistWarning')}
                              </DrawerNotice>
                            ) : (
                              <span className={styles.fieldHint}>{g(lang, 'none')}</span>
                            )}
                          </div>
                        </DrawerDlRow>
                      ) : null}

                      {policy.scheduleAccess ? (
                        <DrawerDlRow label={g(lang, 'policyDetailScheduleAccess')}>
                          <div className={styles.subViewStack}>
                            <div className={styles.tagRow}>
                              <DrawerStatusPill tone="info">
                                {g(
                                  lang,
                                  policy.scheduleAccess.mode === 'allowlist'
                                    ? 'uxAccessModeAllow'
                                    : 'uxAccessModeDeny'
                                )}
                              </DrawerStatusPill>
                              <span className={`${styles.tagChip} ${styles.mono}`}>
                                {policy.scheduleAccess.timezone}
                              </span>
                            </div>
                            <div className={styles.tagRow}>
                              {policy.scheduleAccess.windows.map((window, index) => {
                                const daysLabel = normalizeScheduleDays(window.days)
                                  .map((day) => g(lang, governanceWeekdayKey(day)))
                                  .join(', ');
                                const range = `${formatScheduleMinute(window.startMinute)}–${formatScheduleMinute(window.endMinute)}`;
                                const crossMidnight = window.startMinute > window.endMinute;
                                return (
                                  <span
                                    key={`${window.days.join(',')}-${window.startMinute}-${window.endMinute}-${index}`}
                                    className={styles.tagChip}
                                  >
                                    {daysLabel} {range}
                                    {crossMidnight
                                      ? ` (${g(lang, 'scheduleAccessCrossMidnightBadge')})`
                                      : ''}
                                  </span>
                                );
                              })}
                            </div>
                          </div>
                        </DrawerDlRow>
                      ) : null}

                      {!hasExtraAccess ? (
                        <DrawerDlRow label={g(lang, 'uxExtraAccessLabel')} muted>
                          {g(lang, 'uxNoExtraAccessRules')}
                        </DrawerDlRow>
                      ) : null}
                    </DrawerDefinitionList>
                  </DrawerSectionCard>

                  <CollapsibleSection
                    title={g(lang, 'details')}
                    summary={g(lang, 'revisionShort', { revision: policy.revision })}
                    open={metadataOpen}
                    onToggle={() => setMetadataOpen((prev) => !prev)}
                    testId="policy-detail-metadata"
                  >
                    <DrawerDefinitionList>
                      <DrawerDlRow
                        label={g(lang, 'uxPolicyIdLabel')}
                        mono
                        onCopy={() => void handleCopyId()}
                        copied={copiedId}
                        copyAriaLabel={g(lang, copiedId ? 'uxCopied' : 'uxCopyId')}
                        copyTitle={g(lang, copiedId ? 'uxCopied' : 'uxCopyId')}
                      >
                        {policy.id}
                      </DrawerDlRow>
                      <DrawerDlRow label={g(lang, 'created')}>
                        {formatTimestampCompact(policy.createdAtMs, lang)}
                      </DrawerDlRow>
                      <DrawerDlRow label={g(lang, 'updated')}>
                        {formatTimestampCompact(policy.updatedAtMs, lang)}
                      </DrawerDlRow>
                      <DrawerDlRow label={g(lang, 'revision')}>
                        {String(policy.revision)}
                      </DrawerDlRow>
                    </DrawerDefinitionList>
                  </CollapsibleSection>
                </DrawerTabPanel>

                <DrawerTabPanel
                  id="policy-detail-panel-bindings"
                  labelledBy="policy-detail-tab-bindings"
                  hidden={tab !== 'bindings'}
                  testId="policy-detail-bindings-tab"
                >
                  <DrawerSectionCard title={g(lang, 'policyDetailBindings')}>
                    {bindingsLoading && bindings === null ? (
                      <div className={styles.loadingState} data-testid="policy-bindings-loading">
                        <LoadingSpinner size={18} />
                        <span>{g(lang, 'loadingBindings')}</span>
                      </div>
                    ) : null}

                    {bindingsError ? (
                      <DrawerNotice
                        tone="danger"
                        icon={<IconTriangleAlert size={16} />}
                        testId="policy-bindings-error"
                        action={
                          <Button
                            type="button"
                            variant="secondary"
                            size="sm"
                            onClick={() => void loadBindings()}
                          >
                            {g(lang, 'retry')}
                          </Button>
                        }
                      >
                        {bindingsError}
                      </DrawerNotice>
                    ) : null}

                    {unbindError ? (
                      <DrawerNotice
                        tone="danger"
                        icon={<IconTriangleAlert size={16} />}
                        testId="policy-unbind-error"
                      >
                        {unbindError}
                      </DrawerNotice>
                    ) : null}

                    {bindings !== null && bindings.length === 0 ? (
                      <DrawerEmptyBox testId="policy-bindings-empty">
                        {g(lang, 'emptyBindings')}
                      </DrawerEmptyBox>
                    ) : null}

                    {bindings !== null && bindings.length > 0 ? (
                      <div className={styles.settingsList}>
                        {bindings.map((binding) => (
                          <div
                            key={binding.apiKeyId}
                            className={styles.settingsRow}
                            data-testid={`policy-binding-row-${binding.apiKeyId}`}
                          >
                            <div className={styles.subViewStack}>
                              <div className={styles.inlineActions}>
                                {onNavigateToKey ? (
                                  <Button
                                    type="button"
                                    variant="ghost"
                                    size="xs"
                                    data-testid={`policy-binding-open-${binding.apiKeyId}`}
                                    onClick={() => onNavigateToKey(binding.apiKeyId)}
                                  >
                                    <span>{binding.keyName || binding.apiKeyId}</span>
                                    <IconExternalLink size={12} />
                                  </Button>
                                ) : (
                                  <strong>{binding.keyName || binding.apiKeyId}</strong>
                                )}
                                <DrawerStatusPill
                                  dot
                                  tone={lifecycleTone(binding.lifecycle)}
                                  testId={`policy-binding-lifecycle-${binding.apiKeyId}`}
                                >
                                  {g(lang, governanceLifecycleKey(binding.lifecycle))}
                                </DrawerStatusPill>
                                {binding.paused && binding.lifecycle !== 'paused' ? (
                                  <DrawerStatusPill tone="warning">
                                    {g(lang, 'paused')}
                                  </DrawerStatusPill>
                                ) : null}
                              </div>
                              <div className={styles.resourceCardMeta}>
                                <span className={styles.mono}>
                                  {binding.maskedPreview ?? g(lang, 'unknown')}
                                </span>
                                <span>
                                  {g(lang, 'expiresAt')}:{' '}
                                  {binding.expiresAtMs
                                    ? formatTimestampCompact(binding.expiresAtMs, lang)
                                    : g(lang, 'neverExpires')}
                                </span>
                              </div>
                            </div>
                            <Button
                              type="button"
                              variant="ghost"
                              size="xs"
                              loading={unbindBusyId === binding.apiKeyId}
                              disabled={readOnly || Boolean(unbindBusyId)}
                              data-testid={`policy-binding-unbind-${binding.apiKeyId}`}
                              onClick={() => void handleUnbind(binding)}
                            >
                              {g(lang, 'bindingUnbind')}
                            </Button>
                          </div>
                        ))}
                      </div>
                    ) : null}
                  </DrawerSectionCard>
                </DrawerTabPanel>
              </>
            )}
          </DrawerViewport>
        </DrawerBodyShell>
      ) : null}
    </Drawer>
  );
}
