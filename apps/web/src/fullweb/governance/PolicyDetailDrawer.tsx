import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { Drawer } from '@/components/ui/Drawer';
import { Button } from '@/components/ui/Button';
import { Input } from '@/components/ui/Input';
import { Skeleton } from '@/components/ui/Skeleton';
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
  DrawerTabBar,
  DrawerTabPanel,
  DrawerViewport,
} from '@/components/common/WorkspaceDrawer';
import {
  IconCopy,
  IconKey,
  IconPencil,
  IconSearch,
  IconShield,
  IconTrash2,
  IconTriangleAlert,
  IconX,
} from '@/components/ui/icons';
import { governanceText } from '@/i18n/governanceWorkspace';
import { useNotificationStore } from '@/stores';
import {
  formatGovernanceError,
  type GovernanceApi,
  type PolicyBindingSummaryItem,
  type PolicyView,
} from '../governanceApi';
import {
  formatTimestamp,
  minutesToHHMM,
  summarizeEndpointAccess,
  summarizeIpAccess,
  summarizeModelAccess,
  summarizePolicyEnforcementMode,
  summarizePolicyHighlightItems,
  summarizeQuotaRule,
  summarizeScheduleAccess,
  summarizeTraffic,
  type PolicyHighlightTone,
} from './governanceModel';

import styles from './governance.module.scss';

function detailChipClass(tone: PolicyHighlightTone): string {
  switch (tone) {
    case 'info':
      return styles.summaryChipInfo;
    case 'success':
      return styles.summaryChipSuccess;
    case 'warning':
      return styles.summaryChipWarning;
    case 'danger':
      return styles.summaryChipDanger;
    default:
      return styles.summaryChipNeutral;
  }
}

export type PolicyDetailTab = 'overview' | 'bindings';

export interface PolicyDetailDrawerProps {
  open: boolean;
  policy: PolicyView | null;
  canWrite: boolean;
  initialTab?: PolicyDetailTab;
  api: GovernanceApi;
  lang: string;
  onClose: () => void;
  onEdit: (policy: PolicyView) => void;
  onDuplicate: (policy: PolicyView) => void;
  onToggleState: (policy: PolicyView) => void;
  onDelete: (policy: PolicyView) => void;
  onBindingsChanged: () => void;
  onUnauthorized: () => void;
}

export function PolicyDetailDrawer({
  open,
  policy,
  canWrite,
  initialTab = 'overview',
  api,
  lang,
  onClose,
  onEdit,
  onDuplicate,
  onToggleState,
  onDelete,
  onBindingsChanged,
  onUnauthorized,
}: PolicyDetailDrawerProps) {
  const showNotification = useNotificationStore((s) => s.showNotification);
  const [activeTab, setActiveTab] = useState<PolicyDetailTab>(initialTab);
  const [bindings, setBindings] = useState<PolicyBindingSummaryItem[] | null>(null);
  const [bindingsLoading, setBindingsLoading] = useState(false);
  const [bindingsError, setBindingsError] = useState<string | null>(null);
  const [search, setSearch] = useState('');
  const [confirmUnbindId, setConfirmUnbindId] = useState<string | null>(null);
  const [unbindingId, setUnbindingId] = useState<string | null>(null);

  const requestSeqRef = useRef(0);
  const epochRef = useRef(0);
  const bodyRef = useRef<HTMLDivElement | null>(null);
  const policyId = policy?.id ?? null;

  useEffect(() => {
    if (!open) return;
    setActiveTab(initialTab);
    setSearch('');
    setConfirmUnbindId(null);
  }, [open, initialTab, policyId]);

  const loadBindings = useCallback(
    async (targetId: string, preserveExisting: boolean) => {
      const seq = ++requestSeqRef.current;
      if (!preserveExisting) {
        setBindings(null);
      }
      setBindingsLoading(true);
      setBindingsError(null);
      try {
        const res = await api.listPolicyBindings(targetId);
        if (seq !== requestSeqRef.current) return;
        setBindings(res.bindings);
      } catch (err: unknown) {
        if (seq !== requestSeqRef.current) return;
        if (err && typeof err === 'object' && 'kind' in err && err.kind === 'authentication') {
          onUnauthorized();
          return;
        }
        setBindingsError(formatGovernanceError(err, lang));
      } finally {
        if (seq === requestSeqRef.current) {
          setBindingsLoading(false);
        }
      }
    },
    [api, lang, onUnauthorized]
  );

  // Invalidate stale bindings & mutations immediately when switching policy or closing drawer.
  useEffect(() => {
    epochRef.current += 1;
    requestSeqRef.current += 1;
    setBindings(null);
    setBindingsError(null);
    setBindingsLoading(false);
    setConfirmUnbindId(null);
    setUnbindingId(null);
  }, [open, policyId]);

  useEffect(() => {
    if (open && policyId && activeTab === 'bindings' && bindings === null && !bindingsLoading && !bindingsError) {
      void loadBindings(policyId, false);
    }
  }, [open, policyId, activeTab, bindings, bindingsLoading, bindingsError, loadBindings]);

  async function handleUnbind(item: PolicyBindingSummaryItem) {
    if (!policy) return;
    const targetPolicyId = policy.id;
    const epoch = epochRef.current;
    setUnbindingId(item.apiKeyId);
    try {
      await api.unbindKeyPolicy(item.apiKeyId, {
        expectedBindingRevision: item.bindingRevision,
        expectedPolicyId: targetPolicyId,
      });
      if (epoch !== epochRef.current) return;
      setConfirmUnbindId(null);
      showNotification(governanceText(lang, 'unbindSuccessToast'), 'success');
      onBindingsChanged();
      await loadBindings(targetPolicyId, true);
    } catch (err: unknown) {
      if (epoch !== epochRef.current) return;
      if (err && typeof err === 'object' && 'kind' in err && err.kind === 'authentication') {
        onUnauthorized();
        return;
      }
      showNotification(formatGovernanceError(err, lang), 'error');
    } finally {
      if (epoch === epochRef.current) setUnbindingId(null);
    }
  }

  const filteredBindings = useMemo(() => {
    if (!bindings) return [];
    const q = search.trim().toLowerCase();
    if (!q) return bindings;
    return bindings.filter(
      (b) =>
        (b.keyName || '').toLowerCase().includes(q) ||
        (b.maskedPreview || '').toLowerCase().includes(q) ||
        b.apiKeyId.toLowerCase().includes(q)
    );
  }, [bindings, search]);

  const highlightItems = useMemo(
    () => (policy ? summarizePolicyHighlightItems(policy, lang) : []),
    [policy, lang]
  );

  const enforcementBadge = useMemo(
    () => (policy ? summarizePolicyEnforcementMode(policy, lang) : null),
    [policy, lang]
  );

  const trafficSummary = useMemo(
    () => (policy ? summarizeTraffic(policy.traffic, lang) : []),
    [policy, lang]
  );

  const boundCount = bindings !== null ? bindings.length : policy?.boundKeyCount ?? 0;

  return (
    <Drawer
      open={open && Boolean(policy)}
      onClose={onClose}
      width={DRAWER_WIDTH.MD}
      bodyRef={bodyRef}
      closeLabel={governanceText(lang, 'close')}
      title={
        policy ? (
          <DrawerIdentityHeader
            icon={<IconShield size={18} />}
            iconBoxed
            title={policy.name}
            titleTrailing={
              <DrawerStatusPill
                tone={policy.state === 'active' ? 'success' : 'neutral'}
                dot
              >
                {governanceText(lang, policy.state === 'active' ? 'stateActive' : 'stateDisabled')}
              </DrawerStatusPill>
            }
            metaItems={[
              enforcementBadge ? (
                <DrawerStatusPill key="enf" tone={enforcementBadge.tone}>
                  {enforcementBadge.label}
                </DrawerStatusPill>
              ) : null,
              <span key="bound">
                {governanceText(lang, 'boundKeysCount', { count: boundCount })}
              </span>,
            ].filter(Boolean)}
          />
        ) : null
      }
      footer={
        policy && canWrite ? (
          <DrawerActionFooter
            left={
              <DrawerDangerButton
                type="button"
                disabled={boundCount > 0}
                title={
                  boundCount > 0
                    ? governanceText(lang, 'policyInUseHint', { count: boundCount })
                    : undefined
                }
                onClick={() => onDelete(policy)}
              >
                <IconTrash2 size={14} />
                {governanceText(lang, 'delete')}
              </DrawerDangerButton>
            }
            right={
              <>
                <Button
                  type="button"
                  variant="secondary"
                  size="sm"
                  onClick={() => onToggleState(policy)}
                >
                  {governanceText(lang, policy.state === 'active' ? 'disable' : 'enable')}
                </Button>
                <Button
                  type="button"
                  variant="secondary"
                  size="sm"
                  onClick={() => onDuplicate(policy)}
                >
                  <IconCopy size={14} />
                  {governanceText(lang, 'duplicate')}
                </Button>
                <Button type="button" variant="primary" size="sm" onClick={() => onEdit(policy)}>
                  <IconPencil size={14} />
                  {governanceText(lang, 'edit')}
                </Button>
              </>
            }
          />
        ) : null
      }
    >
      {policy ? (
        <DrawerBodyShell
          tabs={
            <DrawerTabBar
              ariaLabel={governanceText(lang, 'policy')}
              activeTab={activeTab}
              onChange={(tab) => setActiveTab(tab)}
              scrollContainerRef={bodyRef}
              items={[
                {
                  id: 'overview',
                  label: governanceText(lang, 'drawerOverviewTab'),
                  testId: 'policy-detail-tab-overview',
                },
                {
                  id: 'bindings',
                  label: governanceText(lang, 'drawerBindingsTab'),
                  count: boundCount,
                  testId: 'policy-detail-tab-bindings',
                },
              ]}
            />
          }
        >
          <DrawerViewport>
            <DrawerTabPanel hidden={activeTab !== 'overview'}>
              {/* Effective Rules Summary Card */}
              <div className={styles.drawerHeroCard}>
                <div className={styles.drawerHeroTitleRow}>
                  <span className={styles.previewLabel}>
                    {governanceText(lang, 'policySummaryHeading')}
                  </span>
                  <span className={styles.metaMonoChip}>#{policy.revision}</span>
                </div>
                {highlightItems.length > 0 ? (
                  <div className={styles.summaryList}>
                    {highlightItems.map((item, idx) => (
                      <span
                        key={idx}
                        className={[styles.summaryChip, detailChipClass(item.tone)].join(' ')}
                      >
                        {item.text}
                      </span>
                    ))}
                  </div>
                ) : (
                  <span className={styles.mutedText}>
                    {governanceText(lang, 'noRestrictionsConfigured')}
                  </span>
                )}
              </div>

              {policy.rules.length > 0 ? (
                <DrawerSectionCard title={governanceText(lang, 'sectionQuota')}>
                  <div className={styles.specRuleList}>
                    {policy.rules.map((rule, idx) => (
                      <div key={rule.id ?? idx} className={styles.specRuleCard}>
                        <span className={styles.specRuleIndex}>#{idx + 1}</span>
                        <div className={styles.entityRowMain}>
                          <span className={styles.entityRowTitle}>
                            {summarizeQuotaRule(rule, lang, policy.enforcement)}
                          </span>
                          {rule.modelSelector ? (
                            <span className={styles.entityRowMeta}>{rule.modelSelector}</span>
                          ) : null}
                        </div>
                      </div>
                    ))}
                  </div>
                </DrawerSectionCard>
              ) : null}

              {trafficSummary.length > 0 ? (
                <DrawerSectionCard title={governanceText(lang, 'sectionTraffic')}>
                  <div className={styles.summaryList}>
                    {trafficSummary.map((item) => (
                      <span key={item} className={styles.summaryChip}>
                        {item}
                      </span>
                    ))}
                  </div>
                </DrawerSectionCard>
              ) : null}

              {policy.modelAccess ? (
                <DrawerSectionCard
                  title={governanceText(lang, 'sectionModels')}
                  titleBadge={
                    <DrawerStatusPill tone="info">
                      {summarizeModelAccess(policy.modelAccess, lang)}
                    </DrawerStatusPill>
                  }
                >
                  <div className={styles.tagList}>
                    {policy.modelAccess.models.map((m) => (
                      <span key={m} className={styles.tagChip}>
                        {m}
                      </span>
                    ))}
                  </div>
                  {policy.modelAccess.denyReservedPrefixes ? (
                    <span className={styles.fieldHint}>
                      {governanceText(lang, 'denyReservedPrefixes')}
                    </span>
                  ) : null}
                </DrawerSectionCard>
              ) : null}

              {policy.ipAccess ? (
                <DrawerSectionCard
                  title={governanceText(lang, 'sectionIp')}
                  titleBadge={
                    <DrawerStatusPill tone="info">
                      {summarizeIpAccess(policy.ipAccess, lang)}
                    </DrawerStatusPill>
                  }
                >
                  <div className={styles.tagList}>
                    {policy.ipAccess.cidrs.map((cidr) => (
                      <span key={cidr} className={styles.tagChip}>
                        {cidr}
                      </span>
                    ))}
                  </div>
                </DrawerSectionCard>
              ) : null}

              {policy.endpointAccess ? (
                <DrawerSectionCard
                  title={governanceText(lang, 'sectionEndpoints')}
                  titleBadge={
                    <DrawerStatusPill tone="info">
                      {summarizeEndpointAccess(policy.endpointAccess, lang)}
                    </DrawerStatusPill>
                  }
                >
                  <div className={styles.tagList}>
                    {(policy.endpointAccess.protocols ?? []).map((p) => (
                      <span key={p} className={styles.tagChip}>
                        {p}
                      </span>
                    ))}
                    {(policy.endpointAccess.endpoints ?? []).map((ep) => (
                      <span key={ep} className={styles.tagChip}>
                        {ep}
                      </span>
                    ))}
                  </div>
                </DrawerSectionCard>
              ) : null}

              {policy.scheduleAccess ? (
                <DrawerSectionCard
                  title={governanceText(lang, 'sectionSchedule')}
                  titleBadge={
                    <DrawerStatusPill tone="info">
                      {summarizeScheduleAccess(policy.scheduleAccess, lang)}
                    </DrawerStatusPill>
                  }
                >
                  <DrawerDefinitionList>
                    <DrawerDlRow label={governanceText(lang, 'scheduleTimezone')} mono>
                      {policy.scheduleAccess.timezone}
                    </DrawerDlRow>
                    {policy.scheduleAccess.windows.map((w, idx) => (
                      <DrawerDlRow key={idx} label={`#${idx + 1}`} mono>
                        {`${minutesToHHMM(w.startMinute)}–${minutesToHHMM(w.endMinute)}`}
                      </DrawerDlRow>
                    ))}
                  </DrawerDefinitionList>
                </DrawerSectionCard>
              ) : null}

              <DrawerSectionCard title={governanceText(lang, 'sectionMeta')}>
                <DrawerDefinitionList>
                  <DrawerDlRow label={governanceText(lang, 'metaRevision')} mono>
                    #{policy.revision}
                  </DrawerDlRow>
                  <DrawerDlRow label={governanceText(lang, 'metaUpdatedAt')}>
                    {formatTimestamp(policy.updatedAtMs, lang)}
                  </DrawerDlRow>
                  <DrawerDlRow label={governanceText(lang, 'metaCreatedAt')}>
                    {formatTimestamp(policy.createdAtMs, lang)}
                  </DrawerDlRow>
                </DrawerDefinitionList>
              </DrawerSectionCard>
            </DrawerTabPanel>

            <DrawerTabPanel hidden={activeTab !== 'bindings'}>
              {bindingsError ? (
                <DrawerNotice
                  tone="danger"
                  icon={<IconTriangleAlert size={16} />}
                  action={
                    <Button
                      type="button"
                      variant="secondary"
                      size="xs"
                      onClick={() => void loadBindings(policy.id, true)}
                    >
                      {governanceText(lang, 'retry')}
                    </Button>
                  }
                >
                  {bindingsError}
                </DrawerNotice>
              ) : null}

              {bindingsLoading && bindings === null ? (
                <div className={styles.drawerSkeletonSurface} data-testid="policy-bindings-loading">
                  <Skeleton height={44} />
                  <Skeleton height={44} />
                  <Skeleton height={44} />
                </div>
              ) : bindings && bindings.length === 0 ? (
                <DrawerEmptyBox>{governanceText(lang, 'bindingsEmpty')}</DrawerEmptyBox>
              ) : bindings ? (
                <>
                  <Input
                    type="text"
                    value={search}
                    placeholder={governanceText(lang, 'bindingsSearchPlaceholder')}
                    aria-label={governanceText(lang, 'bindingsSearchPlaceholder')}
                    onChange={(e) => setSearch(e.target.value)}
                    rightElement={
                      search ? (
                        <button
                          type="button"
                          className={styles.tagRemoveBtn}
                          aria-label={governanceText(lang, 'clearSearch')}
                          onClick={() => setSearch('')}
                        >
                          <IconX size={14} />
                        </button>
                      ) : (
                        <IconSearch size={15} />
                      )
                    }
                  />

                  {filteredBindings.length === 0 ? (
                    <DrawerEmptyBox>{governanceText(lang, 'bindingsNoMatch')}</DrawerEmptyBox>
                  ) : (
                    <DrawerSectionCard>
                      <div className={styles.entityList}>
                        {filteredBindings.map((item) => {
                          const isConfirming = confirmUnbindId === item.apiKeyId;
                          const isBusy = unbindingId === item.apiKeyId;
                          const lifecycleKey =
                            item.lifecycle === 'paused'
                              ? 'keyLifecyclePaused'
                              : item.lifecycle === 'expired'
                                ? 'keyLifecycleExpired'
                                : item.lifecycle === 'revoked'
                                  ? 'keyLifecycleRevoked'
                                  : 'keyLifecycleActive';
                          const tone =
                            item.lifecycle === 'active'
                              ? 'success'
                              : item.lifecycle === 'paused'
                                ? 'warning'
                                : 'neutral';

                          return (
                            <div key={item.apiKeyId} className={styles.entityRow}>
                              <div className={styles.entityRowMain}>
                                <div className={styles.entityRowTitle}>
                                  <IconKey size={14} />
                                  <span>{item.keyName || governanceText(lang, 'unknownKeyName')}</span>
                                  <DrawerStatusPill tone={tone}>
                                    {governanceText(lang, lifecycleKey)}
                                  </DrawerStatusPill>
                                </div>
                                <span className={styles.entityRowMeta}>
                                  {item.maskedPreview || item.apiKeyId.slice(0, 12)}
                                </span>
                              </div>
                          {canWrite ? (
                            <div className={styles.rowActions}>
                              {isConfirming ? (
                                <>
                                  <Button
                                    type="button"
                                    variant="ghost"
                                    size="xs"
                                    disabled={isBusy}
                                    onClick={() => setConfirmUnbindId(null)}
                                  >
                                    {governanceText(lang, 'cancel')}
                                  </Button>
                                  <Button
                                    type="button"
                                    variant="danger"
                                    size="xs"
                                    loading={isBusy}
                                    onClick={() => void handleUnbind(item)}
                                  >
                                    {governanceText(lang, 'confirmUnbind')}
                                  </Button>
                                </>
                              ) : (
                                <Button
                                  type="button"
                                  variant="secondary"
                                  size="xs"
                                  disabled={isBusy}
                                  onClick={() => setConfirmUnbindId(item.apiKeyId)}
                                >
                                  {governanceText(lang, 'unbind')}
                                </Button>
                              )}
                            </div>
                          ) : null}
                            </div>
                          );
                        })}
                      </div>
                    </DrawerSectionCard>
                  )}
                </>
              ) : null}
            </DrawerTabPanel>
          </DrawerViewport>
        </DrawerBodyShell>
      ) : null}
    </Drawer>
  );
}
