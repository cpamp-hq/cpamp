import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { Button } from '@/components/ui/Button';
import { Skeleton } from '@/components/ui/Skeleton';
import {
  DrawerEmptyBox,
  DrawerNotice,
  DrawerSectionCard,
  DrawerStatusPill,
  DrawerSubViewHeader,
  useDrawerSubViewEscape,
} from '@/components/common/WorkspaceDrawer';
import {
  IconCheck,
  IconClock,
  IconExternalLink,
  IconInfo,
  IconShield,
  IconTimer,
  IconTriangleAlert,
} from '@/components/ui/icons';
import { governanceText } from '@/i18n/governanceWorkspace';
import { useNotificationStore } from '@/stores';
import type { Key } from '../freshKeyMetadata';
import {
  formatGovernanceError,
  type EffectivePolicyView,
  type EffectiveQuotaRule,
  type GovernanceApi,
  type GovernanceCapabilityState,
  type PolicyView,
} from '../governanceApi';
import {
  DAY_MS,
  formatMetricValue,
  formatTimestamp,
  formatWindowShort,
  summarizeEndpointAccess,
  summarizeIpAccess,
  summarizeModelAccess,
  summarizePolicyHighlightItems,
  summarizeScheduleAccess,
  summarizeTraffic,
  type PolicyHighlightTone,
} from './governanceModel';
import styles from './governance.module.scss';

function keyPanelChipClass(tone: PolicyHighlightTone): string {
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

export interface KeyGovernancePanelProps {
  api: GovernanceApi;
  keyRecord: Key;
  lang: string;
  capability: GovernanceCapabilityState;
  onRetryCapability?: () => void;
  active: boolean;
  refreshToken?: number;
  onKeyUpdated?: () => void;
  onNavigateToPolicies?: (query?: string) => void;
}

function toDatetimeLocalValue(ms?: number): string {
  if (!ms) return '';
  const d = new Date(ms);
  const pad = (n: number) => String(n).padStart(2, '0');
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

export function KeyGovernancePanel({
  api,
  keyRecord,
  lang,
  capability,
  onRetryCapability,
  active,
  refreshToken = 0,
  onKeyUpdated,
  onNavigateToPolicies,
}: KeyGovernancePanelProps) {
  const showConfirmation = useNotificationStore((s) => s.showConfirmation);
  const showNotification = useNotificationStore((s) => s.showNotification);

  const [effective, setEffective] = useState<EffectivePolicyView | null>(null);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);

  // In-place subview for choosing/changing bound policy (never stacks a second drawer)
  const [bindSubviewOpen, setBindSubviewOpen] = useState(false);
  const [policies, setPolicies] = useState<PolicyView[] | null>(null);
  const [policiesLoading, setPoliciesLoading] = useState(false);
  const [policiesError, setPoliciesError] = useState<string | null>(null);
  const [selectedPolicyId, setSelectedPolicyId] = useState('');
  const [observedBindingRev, setObservedBindingRev] = useState<number>(0);
  const [observedPolicyId, setObservedPolicyId] = useState<string | undefined>(undefined);
  const [bindingBusy, setBindingBusy] = useState(false);

  // Quick controls state
  const [pauseBusy, setPauseBusy] = useState(false);
  const [expiryEditorOpen, setExpiryEditorOpen] = useState(false);
  const [customExpiryInput, setCustomExpiryInput] = useState('');
  const [expiryBusy, setExpiryBusy] = useState(false);
  const [confirmUnbindTarget, setConfirmUnbindTarget] = useState<{
    policyId: string;
    revision: number;
  } | null>(null);
  const [showAllDecisions, setShowAllDecisions] = useState(false);

  const effSeqRef = useRef(0);
  const polSeqRef = useRef(0);
  const isSupported =
    capability.kind === 'embedded_enabled' || capability.kind === 'embedded_disabled';
  const canWrite = capability.kind === 'embedded_enabled';

  const keyEpochRef = useRef(0);
  const prevKeyIdRef = useRef(keyRecord.id);
  const prevApiRef = useRef(api);
  const prevCapKindRef = useRef(capability.kind);

  useDrawerSubViewEscape(
    active && bindSubviewOpen,
    () => setBindSubviewOpen(false),
    bindingBusy
  );

  // Clear cross-key or scope state immediately when keyRecord.id, api, or capability changes.
  // Preserve mounted subview on same-key refreshToken bumps while capability stays writable.
  useEffect(() => {
    const keyOrApiChanged =
      prevKeyIdRef.current !== keyRecord.id || prevApiRef.current !== api;
    const capChanged = prevCapKindRef.current !== capability.kind;
    if (keyOrApiChanged || capChanged) {
      prevKeyIdRef.current = keyRecord.id;
      prevApiRef.current = api;
      prevCapKindRef.current = capability.kind;
      keyEpochRef.current += 1;
      effSeqRef.current += 1;
      polSeqRef.current += 1;
      if (keyOrApiChanged || !isSupported) {
        setEffective(null);
        setError(null);
        setPolicies(null);
        setPoliciesError(null);
        setShowAllDecisions(false);
      }
      if (keyOrApiChanged || !canWrite) {
        setBindSubviewOpen(false);
        setBindingBusy(false);
        setPauseBusy(false);
        setExpiryEditorOpen(false);
        setExpiryBusy(false);
        setConfirmUnbindTarget(null);
      }
    }
  }, [keyRecord.id, api, capability.kind, isSupported, canWrite]);

  // Invalidate pending unbind confirmation if a background refresh changed the bound policy or revision.
  useEffect(() => {
    if (!confirmUnbindTarget) return;
    const cur = effective?.binding;
    if (
      !cur ||
      cur.policyId !== confirmUnbindTarget.policyId ||
      cur.revision !== confirmUnbindTarget.revision
    ) {
      setConfirmUnbindTarget(null);
    }
  }, [confirmUnbindTarget, effective?.binding]);

  // Retire outstanding requests on unmount.
  useEffect(() => {
    return () => {
      keyEpochRef.current += 1;
      effSeqRef.current += 1;
      polSeqRef.current += 1;
    };
  }, []);

  const loadEffective = useCallback(
    async (preserveExisting: boolean, expectedEpoch?: number) => {
      if (!isSupported) return;
      const targetKeyId = keyRecord.id;
      const epoch = expectedEpoch ?? keyEpochRef.current;
      if (targetKeyId !== prevKeyIdRef.current || epoch !== keyEpochRef.current) return;
      const seq = ++effSeqRef.current;
      if (!preserveExisting) setEffective(null);
      setLoading(true);
      setError(null);
      try {
        const res = await api.getKeyEffectivePolicy(targetKeyId);
        if (
          seq !== effSeqRef.current ||
          targetKeyId !== prevKeyIdRef.current ||
          epoch !== keyEpochRef.current
        ) {
          return;
        }
        setEffective(res);
      } catch (err: unknown) {
        if (
          seq !== effSeqRef.current ||
          targetKeyId !== prevKeyIdRef.current ||
          epoch !== keyEpochRef.current
        ) {
          return;
        }
        setError(formatGovernanceError(err, lang));
      } finally {
        if (seq === effSeqRef.current && epoch === keyEpochRef.current) {
          setLoading(false);
        }
      }
    },
    [api, isSupported, keyRecord.id, lang]
  );

  const loadPoliciesList = useCallback(async () => {
    const seq = ++polSeqRef.current;
    setPoliciesLoading(true);
    setPoliciesError(null);
    try {
      const list = await api.listPolicies();
      if (seq !== polSeqRef.current) return;
      setPolicies(list);
    } catch (err: unknown) {
      if (seq !== polSeqRef.current) return;
      setPoliciesError(formatGovernanceError(err, lang));
    } finally {
      if (seq === polSeqRef.current) setPoliciesLoading(false);
    }
  }, [api, lang]);

  useEffect(() => {
    if (!active || !isSupported) return;
    const sameKey = effective !== null && effective.apiKeyId === keyRecord.id;
    void loadEffective(sameKey);
  }, [active, isSupported, keyRecord.id, refreshToken, api, loadEffective]); // eslint-disable-line react-hooks/exhaustive-deps

  function openBindSubview() {
    if (!canWrite) return;
    setSelectedPolicyId(effective?.binding?.policyId ?? '');
    // Preserve exact CAS precondition observed when opening chooser (0 = currently unbound).
    setObservedBindingRev(effective?.binding?.revision ?? 0);
    setObservedPolicyId(effective?.binding?.policyId);
    setBindSubviewOpen(true);
    void loadPoliciesList();
  }

  async function handleApplyPolicy() {
    if (!canWrite || !selectedPolicyId || bindingBusy) return;
    const targetKeyId = keyRecord.id;
    const epoch = keyEpochRef.current;
    setBindingBusy(true);
    try {
      await api.bindKeyPolicy(targetKeyId, {
        policyId: selectedPolicyId,
        enabled: true,
        expectedBindingRevision: observedBindingRev,
        ...(observedBindingRev > 0 && observedPolicyId
          ? { expectedPolicyId: observedPolicyId }
          : {}),
      });
      if (epoch !== keyEpochRef.current || targetKeyId !== prevKeyIdRef.current) return;
      const chosen = policies?.find((p) => p.id === selectedPolicyId);
      showNotification(
        governanceText(lang, 'keyBoundToast', { name: chosen?.name ?? '' }),
        'success'
      );
      setBindSubviewOpen(false);
      onKeyUpdated?.();
      await loadEffective(true, epoch);
    } catch (err: unknown) {
      if (epoch !== keyEpochRef.current || targetKeyId !== prevKeyIdRef.current) return;
      showNotification(formatGovernanceError(err, lang), 'error');
    } finally {
      if (epoch === keyEpochRef.current) setBindingBusy(false);
    }
  }

  async function handleUnbindPolicy() {
    if (!canWrite || !confirmUnbindTarget || bindingBusy) return;
    const targetKeyId = keyRecord.id;
    const epoch = keyEpochRef.current;
    // Submit the exact frozen binding intent captured when user opened confirmation.
    const frozen = confirmUnbindTarget;
    setBindingBusy(true);
    try {
      await api.unbindKeyPolicy(targetKeyId, {
        expectedBindingRevision: frozen.revision,
        expectedPolicyId: frozen.policyId,
      });
      if (epoch !== keyEpochRef.current || targetKeyId !== prevKeyIdRef.current) return;
      setConfirmUnbindTarget(null);
      showNotification(governanceText(lang, 'keyUnboundToast'), 'success');
      onKeyUpdated?.();
      await loadEffective(true, epoch);
    } catch (err: unknown) {
      if (epoch !== keyEpochRef.current || targetKeyId !== prevKeyIdRef.current) return;
      showNotification(formatGovernanceError(err, lang), 'error');
    } finally {
      if (epoch === keyEpochRef.current) setBindingBusy(false);
    }
  }

  async function handleTogglePause() {
    if (!canWrite || !effective || pauseBusy) return;
    const targetKeyId = keyRecord.id;
    const epoch = keyEpochRef.current;
    const isPaused = effective.paused;
    if (!isPaused) {
      showConfirmation({
        title: governanceText(lang, 'pauseConfirmTitle'),
        message: governanceText(lang, 'pauseConfirmMsg', {
          name: keyRecord.name || keyRecord.maskedPreview,
        }),
        confirmText: governanceText(lang, 'keyPause'),
        cancelText: governanceText(lang, 'cancel'),
        variant: 'danger',
        onConfirm: async () => {
          if (epoch !== keyEpochRef.current || targetKeyId !== prevKeyIdRef.current) return;
          setPauseBusy(true);
          try {
            await api.pauseKey(targetKeyId);
            if (epoch !== keyEpochRef.current || targetKeyId !== prevKeyIdRef.current) return;
            showNotification(governanceText(lang, 'keyPausedToast'), 'success');
            onKeyUpdated?.();
            await loadEffective(true, epoch);
          } catch (err: unknown) {
            if (epoch !== keyEpochRef.current || targetKeyId !== prevKeyIdRef.current) return;
            showNotification(formatGovernanceError(err, lang), 'error');
          } finally {
            if (epoch === keyEpochRef.current) setPauseBusy(false);
          }
        },
      });
      return;
    }

    setPauseBusy(true);
    try {
      await api.resumeKey(targetKeyId);
      if (epoch !== keyEpochRef.current || targetKeyId !== prevKeyIdRef.current) return;
      showNotification(governanceText(lang, 'keyResumedToast'), 'success');
      onKeyUpdated?.();
      await loadEffective(true, epoch);
    } catch (err: unknown) {
      if (epoch !== keyEpochRef.current || targetKeyId !== prevKeyIdRef.current) return;
      showNotification(formatGovernanceError(err, lang), 'error');
    } finally {
      if (epoch === keyEpochRef.current) setPauseBusy(false);
    }
  }

  async function handleSetExpiry(expiresAtMs: number) {
    if (!canWrite || expiryBusy) return;
    const targetKeyId = keyRecord.id;
    const epoch = keyEpochRef.current;
    setExpiryBusy(true);
    try {
      await api.setKeyExpiry(targetKeyId, expiresAtMs);
      if (epoch !== keyEpochRef.current || targetKeyId !== prevKeyIdRef.current) return;
      setExpiryEditorOpen(false);
      showNotification(governanceText(lang, 'expiryUpdatedToast'), 'success');
      onKeyUpdated?.();
      await loadEffective(true, epoch);
    } catch (err: unknown) {
      if (epoch !== keyEpochRef.current || targetKeyId !== prevKeyIdRef.current) return;
      showNotification(formatGovernanceError(err, lang), 'error');
    } finally {
      if (epoch === keyEpochRef.current) setExpiryBusy(false);
    }
  }

  // Combine key rules + shared pool rules into one scannable progress list
  const allQuotaEntries = useMemo(() => {
    if (!effective) return [];
    const items: Array<{
      key: string;
      scopeLabel?: string;
      poolDisabled?: boolean;
      rule: EffectiveQuotaRule;
    }> = [];
    effective.quotaRules.forEach((rule, i) => {
      items.push({ key: rule.ruleId ?? `key-${i}`, rule });
    });
    (effective.sharedPools ?? []).forEach((pool) => {
      const poolDisabled = pool.state !== 'active';
      pool.quotaRules.forEach((rule, i) => {
        items.push({
          key: `${pool.poolId}-${rule.ruleId ?? i}`,
          scopeLabel: governanceText(lang, 'poolQuotaTag', {
            name: pool.name || pool.poolId,
          }),
          poolDisabled,
          rule,
        });
      });
    });
    return items;
  }, [effective, lang]);

  const incompleteCoverageCount = useMemo(
    () => allQuotaEntries.filter((e) => e.rule.coverageStatus !== 'complete').length,
    [allQuotaEntries]
  );

  const activeSoftHolds = useMemo(() => {
    if (!effective) return [];
    const holds = [...(effective.softHolds ?? [])];
    for (const pool of effective.sharedPools ?? []) {
      if (pool.softHolds?.length) holds.push(...pool.softHolds);
    }
    return holds;
  }, [effective]);

  const otherLimits = useMemo(() => {
    if (!effective) return [];
    const items: string[] = [];
    items.push(...summarizeTraffic(effective.traffic, lang));
    const m = summarizeModelAccess(effective.modelAccess, lang);
    if (m) items.push(m);
    const ip = summarizeIpAccess(effective.ipAccess, lang);
    if (ip) items.push(ip);
    const ep = summarizeEndpointAccess(effective.endpointAccess, lang);
    if (ep) items.push(ep);
    const sc = summarizeScheduleAccess(effective.scheduleAccess, lang);
    if (sc) items.push(sc);
    return items;
  }, [effective, lang]);

  // --- Capability Gates ---

  if (capability.kind === 'loading') {
    return (
      <div className={styles.drawerSkeletonSurface} data-testid="key-governance-panel">
        <Skeleton height={80} />
        <Skeleton height={96} />
      </div>
    );
  }

  if (capability.kind === 'external_unsupported') {
    return (
      <div className={styles.keyPanelStack} data-testid="key-governance-panel">
        <DrawerNotice tone="info" title={governanceText(lang, 'externalUnsupportedTitle')}>
          {governanceText(lang, 'externalUnsupportedDesc')}
        </DrawerNotice>
      </div>
    );
  }

  if (capability.kind === 'incomplete' || capability.kind === 'error') {
    return (
      <div className={styles.keyPanelStack} data-testid="key-governance-panel">
        <DrawerNotice
          tone="danger"
          icon={<IconTriangleAlert size={16} />}
          action={
            onRetryCapability ? (
              <Button type="button" variant="secondary" size="xs" onClick={onRetryCapability}>
                {governanceText(lang, 'retry')}
              </Button>
            ) : undefined
          }
        >
          {capability.kind === 'error'
            ? formatGovernanceError(capability.error, lang)
            : governanceText(lang, 'incompleteCapabilityDesc', {
                reason: capability.status.reason || 'unavailable',
              })}
        </DrawerNotice>
      </div>
    );
  }

  // --- In-Place Bind Policy Subview ---
  if (bindSubviewOpen) {
    return (
      <div className={styles.keyPanelStack} data-testid="key-governance-panel">
        <div className={styles.keyPanelStack} data-testid="key-gov-bind-subview">
          <DrawerSubViewHeader
            backLabel={governanceText(lang, 'back')}
            onBack={() => setBindSubviewOpen(false)}
            backDisabled={bindingBusy}
            title={governanceText(lang, 'bindSubviewTitle')}
            actions={
              <Button
                type="button"
                variant="primary"
                size="xs"
                loading={bindingBusy}
                disabled={!selectedPolicyId || bindingBusy}
                onClick={() => void handleApplyPolicy()}
                data-testid="key-gov-bind-confirm-btn"
              >
                {governanceText(lang, 'bindConfirmBtn')}
              </Button>
            }
          />

          {policiesError ? (
            <DrawerNotice
              tone="danger"
              icon={<IconTriangleAlert size={16} />}
              action={
                <Button
                  type="button"
                  variant="secondary"
                  size="xs"
                  onClick={() => void loadPoliciesList()}
                >
                  {governanceText(lang, 'retry')}
                </Button>
              }
            >
              {policiesError}
            </DrawerNotice>
          ) : null}

          {policiesLoading && !policies ? (
            <div className={styles.drawerSkeletonSurface}>
              <Skeleton height={56} />
              <Skeleton height={56} />
            </div>
          ) : !policies || policies.length === 0 ? (
            <DrawerEmptyBox>
              <p>{governanceText(lang, 'bindSubviewEmpty')}</p>
              {onNavigateToPolicies ? (
                <Button
                  type="button"
                  variant="secondary"
                  size="xs"
                  onClick={() => onNavigateToPolicies('tab=policies')}
                >
                  <IconExternalLink size={13} />
                  {governanceText(lang, 'openPoliciesWorkspace')}
                </Button>
              ) : null}
            </DrawerEmptyBox>
          ) : (
            <div className={styles.ruleList}>
              {policies.map((pol) => {
                const selected = selectedPolicyId === pol.id;
                const items = summarizePolicyHighlightItems(pol, lang).slice(0, 3);
                return (
                  <button
                    key={pol.id}
                    type="button"
                    disabled={bindingBusy}
                    onClick={() => setSelectedPolicyId(pol.id)}
                    className={[
                      styles.policyOptionCard,
                      selected ? styles.policyOptionSelected : '',
                    ]
                      .filter(Boolean)
                      .join(' ')}
                    data-testid={`bind-policy-option-${pol.id}`}
                  >
                    <div className={styles.policyOptionLeading}>
                      <span
                        className={[
                          styles.radioIndicator,
                          selected ? styles.radioIndicatorSelected : '',
                        ]
                          .filter(Boolean)
                          .join(' ')}
                        aria-hidden="true"
                      >
                        {selected ? <IconCheck size={11} /> : null}
                      </span>
                      <div className={styles.entityRowMain}>
                        <span className={styles.entityRowTitle}>{pol.name}</span>
                        {items.length > 0 ? (
                          <div className={styles.summaryList}>
                            {items.map((item, idx) => (
                              <span
                                key={idx}
                                className={[styles.summaryChip, keyPanelChipClass(item.tone)].join(
                                  ' '
                                )}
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
                    </div>
                    <DrawerStatusPill
                      tone={pol.state === 'active' ? 'success' : 'neutral'}
                      dot
                    >
                      {governanceText(
                        lang,
                        pol.state === 'active' ? 'stateActive' : 'stateDisabled'
                      )}
                    </DrawerStatusPill>
                  </button>
                );
              })}
            </div>
          )}
        </div>
      </div>
    );
  }

  // --- Main Entity Tab View (Answer First) ---

  const isRevoked = effective?.lifecycle === 'revoked' || Boolean(keyRecord.revokedAtMs);

  let heroTone: 'success' | 'warning' | 'danger' | 'neutral' = 'success';
  let heroStatusLabel = governanceText(lang, 'keyStatusAllowed');
  let heroDesc = governanceText(lang, 'keyStatusDescAllowed');
  if (effective) {
    if (effective.lifecycle === 'revoked') {
      heroTone = 'neutral';
      heroStatusLabel = governanceText(lang, 'keyStatusRevoked');
      heroDesc = governanceText(lang, 'keyStatusDescRevoked');
    } else if (effective.paused) {
      heroTone = 'warning';
      heroStatusLabel = governanceText(lang, 'keyStatusPaused');
      heroDesc = governanceText(lang, 'keyStatusDescPaused');
    } else if (effective.lifecycle === 'expired') {
      heroTone = 'danger';
      heroStatusLabel = governanceText(lang, 'keyStatusExpired');
      heroDesc = governanceText(lang, 'keyStatusDescExpired');
    } else if (activeSoftHolds.length > 0) {
      heroTone = 'danger';
      heroStatusLabel = governanceText(lang, 'keyStatusHeld');
      heroDesc = governanceText(lang, 'keyStatusDescHeld', { count: activeSoftHolds.length });
    }
  }

  const decisions = effective?.recentDecisions ?? [];
  const visibleDecisions = showAllDecisions ? decisions : decisions.slice(0, 5);

  return (
    <div className={styles.keyPanelStack} data-testid="key-governance-panel">
      {capability.kind === 'embedded_disabled' ? (
        <DrawerNotice tone="info" title={governanceText(lang, 'enforcementDisabledTitle')}>
          {governanceText(lang, 'enforcementDisabledDesc')}
        </DrawerNotice>
      ) : null}

      {error ? (
        <DrawerNotice
          tone="danger"
          icon={<IconTriangleAlert size={16} />}
          action={
            <Button
              type="button"
              variant="secondary"
              size="xs"
              onClick={() => void loadEffective(Boolean(effective))}
            >
              {governanceText(lang, 'retry')}
            </Button>
          }
        >
          {error}
        </DrawerNotice>
      ) : null}

      {loading && !effective ? (
        <div className={styles.drawerSkeletonSurface} data-testid="key-governance-loading">
          <Skeleton height={88} />
          <Skeleton height={84} />
          <Skeleton height={110} />
        </div>
      ) : effective ? (
        <>
          {!canWrite ? (
            <DrawerNotice
              tone="info"
              icon={<IconInfo size={15} />}
              title={governanceText(lang, 'enforcementDisabledTitle')}
              testId="key-gov-readonly-notice"
            >
              {governanceText(lang, 'enforcementDisabledDesc')}
            </DrawerNotice>
          ) : null}

          {/* 1. Answer First: Semantic Tinted Hero Status Card & Quick Controls */}
          <div
            className={[
              styles.statusHeroCard,
              heroTone === 'success'
                ? styles.statusHeroSuccess
                : heroTone === 'warning'
                  ? styles.statusHeroWarning
                  : heroTone === 'danger'
                    ? styles.statusHeroDanger
                    : styles.statusHeroNeutral,
            ].join(' ')}
          >
            <div className={styles.statusHeroTop}>
              <span
                className={[
                  styles.entityIconTile,
                  styles.entityIconTileLg,
                  heroTone === 'success'
                    ? styles.iconTileSuccess
                    : heroTone === 'warning'
                      ? styles.iconTileWarning
                      : heroTone === 'danger'
                        ? styles.iconTileDanger
                        : styles.iconTileNeutral,
                ].join(' ')}
                aria-hidden="true"
              >
                {heroTone === 'success' ? (
                  <IconCheck size={19} />
                ) : heroTone === 'warning' ? (
                  <IconClock size={19} />
                ) : (
                  <IconTriangleAlert size={19} />
                )}
              </span>
              <div className={styles.statusHeroBody}>
                <div className={styles.statusHeroTitleRow}>
                  <span className={styles.statusHeroHeading}>
                    {governanceText(lang, 'keyStatusHeading')}
                  </span>
                  <DrawerStatusPill tone={heroTone} dot>
                    {heroStatusLabel}
                  </DrawerStatusPill>
                </div>
                <p className={styles.panelDesc}>{heroDesc}</p>
              </div>
            </div>

            <div className={styles.keyHeroActions}>
              {canWrite && !isRevoked ? (
                <>
                  <Button
                    type="button"
                    variant={effective.paused ? 'primary' : 'secondary'}
                    size="xs"
                    loading={pauseBusy}
                    disabled={pauseBusy}
                    onClick={() => void handleTogglePause()}
                    data-testid="key-gov-pause-btn"
                  >
                    {governanceText(lang, effective.paused ? 'keyResume' : 'keyPause')}
                  </Button>
                  <Button
                    type="button"
                    variant="secondary"
                    size="xs"
                    disabled={expiryBusy}
                    onClick={() => {
                      setCustomExpiryInput(toDatetimeLocalValue(effective.expiresAtMs));
                      setExpiryEditorOpen((v) => !v);
                    }}
                    data-testid="key-gov-expiry-btn"
                  >
                    <IconTimer size={13} />
                    {effective.expiresAtMs
                      ? governanceText(lang, 'keyExpiryAt', {
                          time: formatTimestamp(effective.expiresAtMs, lang),
                        })
                      : governanceText(lang, 'keyExpiryNever')}
                  </Button>
                </>
              ) : null}
            </div>

            {canWrite && expiryEditorOpen && !isRevoked ? (
              <div className={styles.expiryEditorBox} data-testid="key-gov-expiry-editor">
                <div className={styles.presetRow}>
                  <Button
                    type="button"
                    variant="secondary"
                    size="xs"
                    disabled={expiryBusy}
                    onClick={() => void handleSetExpiry(Date.now() + 7 * DAY_MS)}
                  >
                    {governanceText(lang, 'expiryPreset7d')}
                  </Button>
                  <Button
                    type="button"
                    variant="secondary"
                    size="xs"
                    disabled={expiryBusy}
                    onClick={() => void handleSetExpiry(Date.now() + 30 * DAY_MS)}
                  >
                    {governanceText(lang, 'expiryPreset30d')}
                  </Button>
                  <Button
                    type="button"
                    variant="secondary"
                    size="xs"
                    disabled={expiryBusy}
                    onClick={() => void handleSetExpiry(Date.now() + 90 * DAY_MS)}
                  >
                    {governanceText(lang, 'expiryPreset90d')}
                  </Button>
                  <Button
                    type="button"
                    variant="ghost"
                    size="xs"
                    disabled={expiryBusy}
                    onClick={() => void handleSetExpiry(0)}
                  >
                    {governanceText(lang, 'expiryPresetNever')}
                  </Button>
                </div>
                <div className={styles.inlineInputRow}>
                  <input
                    type="datetime-local"
                    className={styles.timeInput}
                    value={customExpiryInput}
                    disabled={expiryBusy}
                    aria-label={governanceText(lang, 'expiryCustomLabel')}
                    onChange={(e) => setCustomExpiryInput(e.target.value)}
                  />
                  <Button
                    type="button"
                    variant="primary"
                    size="xs"
                    loading={expiryBusy}
                    disabled={expiryBusy || !customExpiryInput}
                    onClick={() => {
                      const ms = Date.parse(customExpiryInput);
                      if (Number.isFinite(ms) && ms > 0) {
                        void handleSetExpiry(ms);
                      }
                    }}
                  >
                    {governanceText(lang, 'save')}
                  </Button>
                </div>
              </div>
            ) : null}
          </div>

          {/* 2. Bound Access Policy */}
          <DrawerSectionCard
            title={governanceText(lang, 'keyPolicyHeading')}
            icon={<IconShield size={15} />}
            metaActions={
              onNavigateToPolicies ? (
                <Button
                  type="button"
                  variant="ghost"
                  size="xs"
                  onClick={() =>
                    onNavigateToPolicies(
                      effective.policy ? `policy=${effective.policy.id}` : 'tab=policies'
                    )
                  }
                >
                  <IconExternalLink size={13} />
                  {governanceText(lang, 'openPoliciesWorkspace')}
                </Button>
              ) : undefined
            }
          >
            {effective.policy ? (
              <div className={styles.entityRow}>
                <div className={styles.identityCell}>
                  <span
                    className={[
                      styles.entityIconTile,
                      styles.entityIconTileSm,
                      effective.policy.state === 'active'
                        ? styles.iconTileInfo
                        : styles.iconTileNeutral,
                    ].join(' ')}
                    aria-hidden="true"
                  >
                    <IconShield size={14} />
                  </span>
                  <div className={styles.entityRowMain}>
                    <div className={styles.entityRowTitle}>
                      <span>{effective.policy.name}</span>
                      <DrawerStatusPill
                        tone={effective.policy.state === 'active' ? 'success' : 'neutral'}
                        dot
                      >
                        {governanceText(
                          lang,
                          effective.policy.state === 'active' ? 'stateActive' : 'stateDisabled'
                        )}
                      </DrawerStatusPill>
                    </div>
                  </div>
                </div>
                {canWrite && !isRevoked ? (
                  <div className={styles.rowActions}>
                    <Button
                      type="button"
                      variant="secondary"
                      size="xs"
                      disabled={bindingBusy}
                      onClick={openBindSubview}
                      data-testid="key-gov-bind-btn"
                    >
                      {governanceText(lang, 'changePolicyBtn')}
                    </Button>
                    {confirmUnbindTarget ? (
                      <>
                        <Button
                          type="button"
                          variant="ghost"
                          size="xs"
                          disabled={bindingBusy}
                          onClick={() => setConfirmUnbindTarget(null)}
                        >
                          {governanceText(lang, 'cancel')}
                        </Button>
                        <Button
                          type="button"
                          variant="danger"
                          size="xs"
                          loading={bindingBusy}
                          onClick={() => void handleUnbindPolicy()}
                          data-testid="key-gov-unbind-confirm-btn"
                        >
                          {governanceText(lang, 'confirmUnbind')}
                        </Button>
                      </>
                    ) : (
                      <Button
                        type="button"
                        variant="ghost"
                        size="xs"
                        disabled={bindingBusy || !effective.binding}
                        onClick={() => {
                          if (!effective.binding) return;
                          setConfirmUnbindTarget({
                            policyId: effective.binding.policyId,
                            revision: effective.binding.revision,
                          });
                        }}
                        data-testid="key-gov-unbind-btn"
                      >
                        {governanceText(lang, 'unbindPolicyBtn')}
                      </Button>
                    )}
                  </div>
                ) : null}
              </div>
            ) : (
              <div>
                <p className={styles.panelDesc}>{governanceText(lang, 'keyPolicyUnboundHint')}</p>
                {canWrite && !isRevoked ? (
                  <div className={styles.keyHeroActions}>
                    <Button
                      type="button"
                      variant="primary"
                      size="xs"
                      onClick={openBindSubview}
                      data-testid="key-gov-bind-btn"
                    >
                      {governanceText(lang, 'bindPolicyBtn')}
                    </Button>
                  </div>
                ) : null}
              </div>
            )}
          </DrawerSectionCard>

          {/* 3. Quota Progress (Key Rules + Shared Pool Rules) */}
          <DrawerSectionCard title={governanceText(lang, 'keyQuotasHeading')}>
            {incompleteCoverageCount > 0 ? (
              <DrawerNotice tone="warning" icon={<IconTriangleAlert size={15} />}>
                {governanceText(lang, 'quotaCoverageWarn', { count: incompleteCoverageCount })}
              </DrawerNotice>
            ) : null}

            {activeSoftHolds.map((hold, idx) => (
              <DrawerNotice key={hold.ruleId ?? idx} tone="danger" icon={<IconTriangleAlert size={15} />}>
                {governanceText(lang, 'quotaHoldBanner', {
                  time: formatTimestamp(hold.resumesAtMs, lang),
                })}
              </DrawerNotice>
            ))}

            {allQuotaEntries.length === 0 ? (
              <span className={styles.mutedText}>{governanceText(lang, 'keyQuotasEmpty')}</span>
            ) : (
              (() => {
                const policyQuotaEntries = allQuotaEntries.filter((e) => !e.scopeLabel);
                const poolQuotaEntries = allQuotaEntries.filter((e) => Boolean(e.scopeLabel));
                const showGroupLabels = policyQuotaEntries.length > 0 && poolQuotaEntries.length > 0;
                const renderQuotaItem = ({
                  key,
                  scopeLabel,
                  poolDisabled,
                  rule,
                }: (typeof allQuotaEntries)[number]) => {
                  const hasObservedUsage = typeof rule.used === 'number' && !poolDisabled;
                  const used = hasObservedUsage ? rule.used! : 0;
                  const pct =
                    hasObservedUsage && rule.limitValue > 0
                      ? Math.min(100, Math.round((used / rule.limitValue) * 100))
                      : 0;
                  const isDanger = Boolean(rule.thresholdReached || pct >= 100);
                  const isWarn = !isDanger && pct >= 80;
                  const fillClass = isDanger
                    ? styles.progressFillDanger
                    : isWarn
                      ? styles.progressFillWarn
                      : '';
                  const badgeClass = isDanger
                    ? styles.pctBadgeDanger
                    : isWarn
                      ? styles.pctBadgeWarn
                      : '';
                  const windowLabel = formatWindowShort(rule.window, lang);
                  const modelPart = rule.modelSelector ? ` · ${rule.modelSelector}` : '';

                  return (
                    <div key={key} className={styles.quotaProgressItem}>
                      <div className={styles.quotaProgressTop}>
                        <span className={styles.quotaProgressLabel}>
                          {scopeLabel ? `${scopeLabel} · ` : ''}
                          {windowLabel}
                          {modelPart}
                        </span>
                        <div className={styles.quotaProgressRight}>
                          <span className={styles.quotaProgressStat}>
                            {hasObservedUsage
                              ? governanceText(lang, 'quotaUsedOfLimit', {
                                  used: formatMetricValue(rule.metric, used, lang),
                                  limit: formatMetricValue(rule.metric, rule.limitValue, lang),
                                })
                              : formatMetricValue(rule.metric, rule.limitValue, lang)}
                          </span>
                          {hasObservedUsage ? (
                            <span className={[styles.pctBadge, badgeClass].filter(Boolean).join(' ')}>
                              {pct}%
                            </span>
                          ) : null}
                        </div>
                      </div>
                      {hasObservedUsage ? (
                        <>
                          <div className={styles.progressTrack} aria-hidden="true">
                            <div
                              className={[styles.progressFill, fillClass].filter(Boolean).join(' ')}
                              style={{ width: `${pct}%` }}
                            />
                          </div>
                          <div className={styles.quotaProgressFoot}>
                            <span>
                              {rule.thresholdReached
                                ? governanceText(lang, 'quotaExceeded')
                                : rule.remaining !== undefined
                                  ? governanceText(lang, 'quotaRemaining', {
                                      remaining: formatMetricValue(rule.metric, rule.remaining, lang),
                                    })
                                  : `${pct}%`}
                            </span>
                            {rule.nextResetAtMs ? (
                              <span>
                                {governanceText(lang, 'quotaNextReset', {
                                  time: formatTimestamp(rule.nextResetAtMs, lang),
                                })}
                              </span>
                            ) : null}
                          </div>
                        </>
                      ) : (
                        <div className={styles.quotaProgressFoot}>
                          <span>
                            {poolDisabled
                              ? governanceText(lang, 'quotaPoolDisabledNote')
                              : governanceText(lang, 'quotaUsageUnavailable')}
                          </span>
                        </div>
                      )}
                    </div>
                  );
                };

                return (
                  <div className={styles.quotaGroupSection}>
                    {policyQuotaEntries.length > 0 ? (
                      <>
                        {showGroupLabels ? (
                          <span className={styles.quotaGroupLabel}>
                            {governanceText(lang, 'policyQuotasGroup')}
                          </span>
                        ) : null}
                        <div className={styles.quotaProgressList}>
                          {policyQuotaEntries.map(renderQuotaItem)}
                        </div>
                      </>
                    ) : null}
                    {poolQuotaEntries.length > 0 ? (
                      <>
                        {showGroupLabels ? (
                          <span className={styles.quotaGroupLabel}>
                            {governanceText(lang, 'poolQuotasGroup')}
                          </span>
                        ) : null}
                        <div className={styles.quotaProgressList}>
                          {poolQuotaEntries.map(renderQuotaItem)}
                        </div>
                      </>
                    ) : null}
                  </div>
                );
              })()
            )}
          </DrawerSectionCard>

          {/* 4. Other Active Limits (only rendered when configured) */}
          {otherLimits.length > 0 ? (
            <DrawerSectionCard title={governanceText(lang, 'keyActiveLimitsHeading')}>
              <div className={styles.summaryList}>
                {otherLimits.map((item) => (
                  <span key={item} className={styles.summaryChip}>
                    {item}
                  </span>
                ))}
              </div>
            </DrawerSectionCard>
          ) : null}

          {/* 5. Recent Decisions (bounded to 5 with expand/collapse) */}
          {decisions.length > 0 ? (
            <DrawerSectionCard title={governanceText(lang, 'keyRecentDecisionsHeading')}>
              <div className={styles.entityList}>
                {visibleDecisions.map((d) => (
                  <div key={d.decisionId} className={styles.entityRow}>
                    <div className={styles.entityRowMain}>
                      <div className={styles.entityRowTitle}>
                        <DrawerStatusPill
                          tone={d.outcome === 'reject' ? 'danger' : 'warning'}
                        >
                          {governanceText(
                            lang,
                            d.outcome === 'reject'
                              ? 'decisionOutcomeReject'
                              : 'decisionOutcomeNotify'
                          )}
                        </DrawerStatusPill>
                        <span>
                          {d.observedValue !== undefined
                            ? governanceText(lang, 'decisionObservedOfLimit', {
                                observed: formatMetricValue(d.metric, d.observedValue, lang),
                                limit: formatMetricValue(d.metric, d.limitValue, lang),
                              })
                            : formatMetricValue(d.metric, d.limitValue, lang)}
                        </span>
                      </div>
                      <span className={styles.entityRowMeta}>
                        {formatTimestamp(d.evaluatedAtMs, lang)}
                      </span>
                    </div>
                  </div>
                ))}
              </div>
              {decisions.length > 5 ? (
                <button
                  type="button"
                  className={styles.expandLink}
                  onClick={() => setShowAllDecisions((v) => !v)}
                >
                  {showAllDecisions
                    ? governanceText(lang, 'collapseDecisions')
                    : governanceText(lang, 'showAllDecisions', { count: decisions.length })}
                </button>
              ) : null}
            </DrawerSectionCard>
          ) : null}
        </>
      ) : null}
    </div>
  );
}
