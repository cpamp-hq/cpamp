// Native WorkspaceDrawer tab panel for per-key gateway governance.
// Renders inside FreshKeyDetails' DrawerViewport using WorkspaceDrawer cards
// and Drawer-native SubViews (never stacked modals).
import { useCallback, useEffect, useId, useMemo, useRef, useState } from 'react';
import {
  DrawerActionFooter,
  DrawerDangerButton,
  DrawerDefinitionList,
  DrawerDlRow,
  DrawerEmptyBox,
  DrawerNotice,
  DrawerSectionCard,
  DrawerStatusPill,
  DrawerSubViewHeader,
  useDrawerSubViewEscape,
  type DrawerStatusTone,
} from '@/components/common/WorkspaceDrawer';
import { Button } from '@/components/ui/Button';
import { Input } from '@/components/ui/Input';
import { SegmentedTabs, type SegmentedTabItem } from '@/components/ui/SegmentedTabs';
import { Select, type SelectOption } from '@/components/ui/Select';
import { IconExternalLink, IconRefreshCw } from '@/components/ui/icons';
import { useNotificationStore } from '@/stores/useNotificationStore';
import {
  governanceCoverageHelpKey,
  governanceCoverageKey,
  governanceLifecycleKey,
  governanceMetricKey,
  governanceText as g,
  type GovernanceTextKey,
} from '../../i18n/governanceWorkspace';
import type { Key } from '../freshKeyMetadata';
import {
  formatGovernanceError,
  type BindKeyPolicyRequest,
  type DecisionSummaryView,
  type EffectivePoolView,
  type EffectivePolicyView,
  type EffectiveQuotaRule,
  type EffectiveSoftHold,
  type GovernanceApi,
  type GovernanceCapabilityState,
  type PolicyView,
} from '../governanceApi';
import { PublicApiError } from '../publicApi';
import {
  CollapsibleSection,
  GovernanceStatePill,
  QuotaProgressBar,
  RuleIntentBadge,
  WatermarkStatusPill,
} from './components/GovernanceStatusPrimitives';
import {
  formatDurationMs,
  formatLocalDateTimeInput,
  formatQuotaLimit,
  localizeCoverageReason,
  localizeWatermarkReason,
  parseAnchorAtMs,
} from './governanceFormat';
import {
  formatAccessSummaryParts,
  formatPolicyHeadlineSummary,
  formatQuotaRuleSentence,
  formatTimestampCompact,
  formatTrafficSummaryParts,
  localizeDecisionOutcome,
  localizeDecisionReason,
  resolveEffectiveKeyStatus,
} from './governanceIntent';
import styles from './governance.module.scss';

const MS_PER_DAY = 86_400_000;

export type KeyGovernanceKeyRecord = Pick<
  Key,
  'id' | 'name' | 'maskedPreview' | 'paused' | 'expiresAtMs' | 'policyId' | 'policyName'
> & {
  lifecycle?: Key['lifecycle'] | string;
};

export interface KeyGovernancePanelProps {
  api: GovernanceApi;
  keyRecord: KeyGovernanceKeyRecord;
  lang: string;
  capability: GovernanceCapabilityState;
  active?: boolean;
  refreshToken?: number;
  onKeyUpdated?: () => void;
  onRetryCapability?: () => void;
  onNavigateToPolicies?: (query?: string) => void;
}

type SubViewKind = 'none' | 'bind' | 'unbind' | 'expiry' | 'pause' | 'resume';
type ExpiryPreset = '7d' | '30d' | 'custom' | 'never';

interface BindingMutationIntent {
  readonly kind: 'bind' | 'unbind';
  readonly keyId: string;
  readonly expectedBindingRevision: number;
  readonly expectedPolicyId?: string;
  readonly expectedPolicyName?: string;
}

type EmbeddedGovernanceCapability = Extract<
  GovernanceCapabilityState,
  { kind: 'embedded_enabled' | 'embedded_disabled' }
>;

function lifecycleTone(lifecycle: string): DrawerStatusTone {
  switch (lifecycle) {
    case 'active':
      return 'success';
    case 'paused':
      return 'warning';
    case 'expired':
    case 'revoked':
      return 'danger';
    default:
      return 'neutral';
  }
}

function coverageTone(status: string): DrawerStatusTone {
  switch (status) {
    case 'complete':
      return 'success';
    case 'incomplete':
    case 'unknown':
      return 'warning';
    case 'unavailable':
      return 'danger';
    default:
      return 'neutral';
  }
}

function enforcementStatusKey(status: string): GovernanceTextKey {
  switch (status) {
    case 'disabled':
      return 'effectiveEnforcementDisabled';
    case 'unsupported':
      return 'effectiveEnforcementUnsupported';
    case 'pending':
      return 'effectiveEnforcementPending';
    case 'unset':
      return 'effectiveEnforcementUnset';
    default:
      return 'effectiveEnforcementUnknown';
  }
}

function enforcementStatusTone(status: string): DrawerStatusTone {
  switch (status) {
    case 'disabled':
    case 'pending':
    case 'unset':
      return 'warning';
    case 'unsupported':
      return 'danger';
    default:
      return 'neutral';
  }
}

function isUsageKnown(rule: EffectiveQuotaRule): boolean {
  return (
    rule.coverageStatus === 'complete' &&
    rule.used !== undefined &&
    rule.used !== null &&
    Number.isFinite(rule.used)
  );
}

function findMatchingSoftHold(
  rule: EffectiveQuotaRule,
  holds: EffectiveSoftHold[] | undefined
): EffectiveSoftHold | undefined {
  if (!holds || holds.length === 0) return undefined;
  if (rule.ruleId) {
    const byId = holds.find((hold) => hold.ruleId === rule.ruleId);
    if (byId) return byId;
  }
  return holds.find(
    (hold) =>
      !hold.ruleId &&
      hold.metric === rule.metric &&
      (hold.modelSelector ?? '') === (rule.modelSelector ?? '')
  );
}

function formatRuleResetDiagnostic(rule: EffectiveQuotaRule, lang: string): string | null {
  if (rule.window.kind === 'lifetime') {
    return null;
  }
  if (
    (rule.enforcement === 'hard' && rule.window.kind === 'first_use') ||
    rule.firstUseAnchorAuthority === 'execution_anchor_unavailable'
  ) {
    const parts = [g(lang, 'resetExecutionAnchorUnavailable')];
    if (rule.observedFirstUseAnchorMs !== undefined && rule.observedFirstUseAnchorMs > 0) {
      parts.push(
        g(lang, 'resetObservedAnchorReference', {
          time: formatTimestampCompact(rule.observedFirstUseAnchorMs, lang),
        })
      );
    }
    return parts.join(' · ');
  }
  if (rule.window.kind === 'first_use') {
    if (rule.nextResetAtMs !== undefined && rule.nextResetAtMs > 0) {
      const resetText = `${g(lang, 'effectiveRuleNextReset')}: ${formatTimestampCompact(rule.nextResetAtMs, lang)}`;
      if (rule.firstUseAnchorAuthority === 'observed_usage') {
        return `${resetText} (${g(lang, 'resetObservedUsageAnchor')})`;
      }
      return resetText;
    }
    if (
      rule.enforcement !== 'hard' &&
      rule.coverageStatus === 'complete' &&
      !(rule.observedFirstUseAnchorMs !== undefined && rule.observedFirstUseAnchorMs > 0) &&
      !(rule.firstUseAnchorMs !== undefined && rule.firstUseAnchorMs > 0)
    ) {
      return g(lang, 'resetAwaitingFirstUse');
    }
    const parts = [`${g(lang, 'effectiveRuleNextReset')}: ${g(lang, 'unknown')}`];
    if (rule.observedFirstUseAnchorMs !== undefined && rule.observedFirstUseAnchorMs > 0) {
      parts.push(
        g(lang, 'resetObservedAnchorReference', {
          time: formatTimestampCompact(rule.observedFirstUseAnchorMs, lang),
        })
      );
    } else if (rule.firstUseAnchorMs !== undefined && rule.firstUseAnchorMs > 0) {
      parts.push(
        g(lang, 'resetObservedAnchorReference', {
          time: formatTimestampCompact(rule.firstUseAnchorMs, lang),
        })
      );
    }
    return parts.join(' · ');
  }
  if (rule.firstUseAnchorMs !== undefined && rule.firstUseAnchorMs > 0) {
    return g(lang, 'resetObservedAnchorReference', {
      time: formatTimestampCompact(rule.firstUseAnchorMs, lang),
    });
  }
  return null;
}

function SoftHoldNotice({ hold, lang }: { hold: EffectiveSoftHold; lang: string }) {
  const title =
    hold.state === 'coverage_blocked'
      ? g(lang, 'softHoldStateCoverageBlocked')
      : g(lang, 'softHoldStateBlocked');
  const detailParts: string[] = [];
  if (hold.resumesAtMs > 0) {
    detailParts.push(
      `${g(lang, 'softHoldResumesAt')}: ${formatTimestampCompact(hold.resumesAtMs, lang)}`
    );
  }
  if (hold.reason) {
    const localized = localizeCoverageReason(hold.reason, lang);
    if (localized) detailParts.push(localized);
  }
  return (
    <DrawerNotice tone="warning" title={title}>
      {detailParts.length > 0 ? detailParts.join(' · ') : g(lang, 'uxDecisionReasonSoftHold')}
    </DrawerNotice>
  );
}

function QuotaRuleProgressList({
  rules,
  softHolds,
  lang,
  testIdPrefix,
}: {
  rules: EffectiveQuotaRule[];
  softHolds?: EffectiveSoftHold[];
  lang: string;
  testIdPrefix: string;
}) {
  const matchedHolds = new Set<EffectiveSoftHold>();
  const rows = rules.map((rule, index) => {
    const matchingHold = findMatchingSoftHold(rule, softHolds);
    if (matchingHold) matchedHolds.add(matchingHold);
    const known = isUsageKnown(rule);
    const sentence = formatQuotaRuleSentence({ ...rule, modelSelector: undefined }, lang);
    const nextResetAtMs =
      rule.enforcement === 'hard' && rule.window.kind === 'first_use'
        ? undefined
        : rule.nextResetAtMs;

    return (
      <div
        key={rule.ruleId ?? `${testIdPrefix}-${index}`}
        className={styles.accessSection}
        data-testid={`${testIdPrefix}-${index}`}
      >
        <div className={styles.accessSectionHeader}>
          <span className={styles.accessSectionTitle}>{sentence}</span>
          <span className={styles.inlineActions}>
            <RuleIntentBadge rule={rule} lang={lang} />
            {rule.modelSelector ? (
              <span className={`${styles.tagChip} ${styles.mono}`}>{rule.modelSelector}</span>
            ) : null}
          </span>
        </div>
        <QuotaProgressBar
          metric={rule.metric}
          used={known ? rule.used : undefined}
          limit={rule.limitValue}
          remaining={known ? rule.remaining : undefined}
          thresholdReached={rule.thresholdReached}
          softHoldActive={Boolean(matchingHold)}
          nextResetAtMs={nextResetAtMs}
          lang={lang}
        />
        {matchingHold ? <SoftHoldNotice hold={matchingHold} lang={lang} /> : null}
      </div>
    );
  });

  const unmatchedHolds = (softHolds ?? []).filter((hold) => !matchedHolds.has(hold));

  return (
    <div className={styles.accessStack}>
      {rows}
      {unmatchedHolds.map((hold, index) => (
        <SoftHoldNotice key={`${hold.ruleId ?? 'hold'}-${hold.metric}-${index}`} hold={hold} lang={lang} />
      ))}
    </div>
  );
}

function SharedPoolsSectionCard({
  pools,
  lang,
  onNavigateToPolicies,
}: {
  pools: EffectivePoolView[];
  lang: string;
  onNavigateToPolicies?: (query?: string) => void;
}) {
  return (
    <DrawerSectionCard
      title={g(lang, 'uxKeySectionPoolsTitle')}
      testId="key-gov-pools-card"
    >
      <div className={styles.accessStack} data-testid="gov-shared-pools">
        {pools.map((pool) => (
          <div key={pool.poolId} className={styles.accessSection}>
            <div className={styles.accessSectionHeader}>
              <span className={styles.inlineActions}>
                <span className={styles.accessSectionTitle}>{pool.name}</span>
                <GovernanceStatePill state={pool.state} lang={lang} />
              </span>
              {onNavigateToPolicies ? (
                <Button
                  type="button"
                  variant="ghost"
                  size="xs"
                  data-testid={`key-gov-open-pool-${pool.poolId}`}
                  onClick={() =>
                    onNavigateToPolicies(`?tab=pools&pool=${encodeURIComponent(pool.poolId)}`)
                  }
                >
                  {g(lang, 'uxKeyOpenPool')}
                  <IconExternalLink size={12} />
                </Button>
              ) : null}
            </div>
            {pool.quotaRules.length > 0 || (pool.softHolds && pool.softHolds.length > 0) ? (
              <QuotaRuleProgressList
                rules={pool.quotaRules}
                softHolds={pool.softHolds}
                lang={lang}
                testIdPrefix={`key-gov-pool-${pool.poolId}-rule`}
              />
            ) : (
              <DrawerEmptyBox>{g(lang, 'uxNoRulesSummary')}</DrawerEmptyBox>
            )}
          </div>
        ))}
      </div>
    </DrawerSectionCard>
  );
}

function RecentDecisionsTable({
  decisions,
  lang,
}: {
  decisions: DecisionSummaryView[];
  lang: string;
}) {
  if (decisions.length === 0) {
    return <DrawerEmptyBox testId="gov-decisions-empty">{g(lang, 'effectiveNoDecisions')}</DrawerEmptyBox>;
  }
  return (
    <div className={styles.tableFlush}>
      <table className={styles.table} data-testid="gov-decisions-table">
        <thead>
          <tr>
            <th>{g(lang, 'decisionEvaluatedAt')}</th>
            <th>{g(lang, 'decisionMetric')}</th>
            <th>{g(lang, 'decisionOutcome')}</th>
            <th>{g(lang, 'decisionReason')}</th>
            <th>{`${g(lang, 'decisionObserved')} / ${g(lang, 'decisionLimit')}`}</th>
          </tr>
        </thead>
        <tbody>
          {decisions.map((decision) => {
            const outcome = localizeDecisionOutcome(decision.outcome, lang);
            const reasonLabel = localizeDecisionReason(decision.reasonCode, lang);
            const observedText =
              decision.observedValue !== undefined && Number.isFinite(decision.observedValue)
                ? formatQuotaLimit(decision.metric, decision.observedValue)
                : '—';
            const limitText = formatQuotaLimit(decision.metric, decision.limitValue);
            return (
              <tr key={decision.decisionId} data-testid={`gov-decision-${decision.decisionId}`}>
                <td className={styles.numeric}>
                  {formatTimestampCompact(decision.evaluatedAtMs, lang)}
                </td>
                <td>{g(lang, governanceMetricKey(decision.metric))}</td>
                <td>
                  <DrawerStatusPill dot tone={outcome.tone}>
                    {outcome.label}
                  </DrawerStatusPill>
                </td>
                <td title={decision.reasonCode}>{reasonLabel}</td>
                <td className={styles.numeric}>{`${observedText} / ${limitText}`}</td>
              </tr>
            );
          })}
        </tbody>
      </table>
    </div>
  );
}

interface BindPolicySubViewProps {
  lang: string;
  api: GovernanceApi;
  keyId: string;
  current: { policyId?: string; policyName?: string; bindingRevision: number } | null;
  currentBindingEnabled?: boolean;
  busy: boolean;
  refreshing: boolean;
  stale: boolean;
  staleError: string;
  conflict: boolean;
  conflictReloaded: boolean;
  requiresReconfirm: boolean;
  intentInvalidatedByStale: boolean;
  intentDrifted: boolean;
  baselineSummary: string;
  latestSummary: string;
  canReconfirm: boolean;
  canSubmit: boolean;
  error: string;
  onRefresh: () => void;
  onRetryStale: () => void;
  onReconfirm: () => void;
  onBack: () => void;
  onSubmit: (policy: PolicyView) => void;
}

function BindPolicySubView({
  lang,
  api,
  keyId,
  current,
  currentBindingEnabled,
  busy,
  refreshing,
  stale,
  staleError,
  conflict,
  conflictReloaded,
  requiresReconfirm,
  intentInvalidatedByStale,
  intentDrifted,
  baselineSummary,
  latestSummary,
  canReconfirm,
  canSubmit,
  error,
  onRefresh,
  onRetryStale,
  onReconfirm,
  onBack,
  onSubmit,
}: BindPolicySubViewProps) {
  const selectId = useId();
  const [policies, setPolicies] = useState<PolicyView[] | null>(null);
  const [loadError, setLoadError] = useState('');
  const [selectedId, setSelectedId] = useState('');
  const [reloadTick, setReloadTick] = useState(0);
  const langRef = useRef(lang);
  useEffect(() => {
    langRef.current = lang;
  }, [lang]);
  const currentPolicyId = current?.policyId ?? '';
  const currentPolicyIdRef = useRef(currentPolicyId);
  useEffect(() => {
    currentPolicyIdRef.current = currentPolicyId;
  }, [currentPolicyId]);

  useEffect(() => {
    let active = true;
    void api
      .listPolicies()
      .then((list) => {
        if (!active) return;
        setLoadError('');
        setPolicies(list);
        if (list.length > 0) {
          const initialPolicyId = currentPolicyIdRef.current;
          setSelectedId((prev) => {
            if (prev && list.some((p) => p.id === prev)) return prev;
            if (initialPolicyId && list.some((p) => p.id === initialPolicyId)) {
              return initialPolicyId;
            }
            return list[0].id;
          });
        }
      })
      .catch((err) => {
        if (!active) return;
        setLoadError(formatGovernanceError(err, langRef.current));
      });
    return () => {
      active = false;
    };
  }, [api, keyId, reloadTick]);

  const options = useMemo<SelectOption[]>(
    () =>
      (policies ?? []).map((policy) => ({
        value: policy.id,
        label: `${policy.name} · ${
          policy.state === 'active' ? g(lang, 'active') : g(lang, 'disabled')
        }`,
      })),
    [lang, policies]
  );

  const selected = policies?.find((policy) => policy.id === selectedId) ?? null;
  const changed = Boolean(selected && (selected.id !== currentPolicyId || currentBindingEnabled === false));

  return (
    <DrawerSectionCard testId="key-gov-bind-subview">
      <DrawerSubViewHeader
        backLabel={g(lang, 'back')}
        onBack={onBack}
        backDisabled={busy}
        title={currentPolicyId ? g(lang, 'bindKeyChangeTitle') : g(lang, 'uxKeyActionBind')}
      />

      <p className={styles.fieldHint}>{g(lang, 'policyEditNoUsageResetNote')}</p>

      {loadError ? (
        <DrawerNotice
          tone="danger"
          action={
            <Button
              type="button"
              variant="secondary"
              size="xs"
              onClick={() => setReloadTick((v) => v + 1)}
            >
              {g(lang, 'retry')}
            </Button>
          }
        >
          {loadError}
        </DrawerNotice>
      ) : policies === null ? (
        <div className={styles.loadingState} role="status">
          <span className="loading-spinner" aria-hidden="true" />
          <span>{g(lang, 'loading')}</span>
        </div>
      ) : policies.length === 0 ? (
        <DrawerEmptyBox>
          {g(lang, 'emptyPolicies')} · {g(lang, 'emptyPoliciesHelp')}
        </DrawerEmptyBox>
      ) : (
        <div className="form-group" data-testid="key-gov-bind-policy-select">
          <label htmlFor={selectId}>{g(lang, 'bindKeySelect')}</label>
          <Select
            id={selectId}
            size="sm"
            value={selectedId}
            options={options}
            onChange={setSelectedId}
            disabled={busy}
            ariaLabel={g(lang, 'bindKeySelect')}
          />
        </div>
      )}

      {selected ? (
        <DrawerDefinitionList>
          {currentPolicyId && changed ? (
            <DrawerDlRow label={g(lang, 'effectivePolicy')}>
              <span>{current?.policyName || currentPolicyId}</span>
            </DrawerDlRow>
          ) : null}
          <DrawerDlRow label={g(lang, 'policyDetailSummary')}>
            <span>{formatPolicyHeadlineSummary(selected, lang)}</span>
            <GovernanceStatePill state={selected.state} lang={lang} />
          </DrawerDlRow>
        </DrawerDefinitionList>
      ) : null}

      {error ? (
        <DrawerNotice tone="danger" testId="key-gov-bind-error">
          {error}
        </DrawerNotice>
      ) : null}

      {stale ? (
        <DrawerNotice
          tone="warning"
          testId="key-gov-bind-stale"
          action={
            <Button
              type="button"
              variant="secondary"
              size="xs"
              data-testid="key-gov-bind-stale-retry-btn"
              disabled={busy || refreshing}
              onClick={onRetryStale}
            >
              {g(lang, 'retry')}
            </Button>
          }
        >
          <p>{g(lang, 'bindingStaleInvalidatedHelp')}</p>
          {staleError ? <p>{staleError}</p> : null}
        </DrawerNotice>
      ) : null}

      {conflict && !conflictReloaded && !stale ? (
        <DrawerNotice
          tone="warning"
          testId="key-gov-bind-conflict"
          action={
            <Button
              type="button"
              variant="secondary"
              size="xs"
              data-testid="key-gov-bind-reload-btn"
              disabled={busy || refreshing}
              onClick={onRefresh}
            >
              {g(lang, 'refresh')}
            </Button>
          }
        >
          {g(lang, 'bindingStaleRevision')}
        </DrawerNotice>
      ) : null}

      {requiresReconfirm && !stale && !(conflict && !conflictReloaded) ? (
        <DrawerNotice
          tone="warning"
          title={g(lang, 'bindingDriftTitle')}
          testId="key-gov-bind-drift"
          action={
            <Button
              type="button"
              variant="secondary"
              size="xs"
              data-testid="key-gov-bind-reconfirm-btn"
              disabled={!canReconfirm}
              onClick={onReconfirm}
            >
              {g(lang, 'bindingReconfirmAction')}
            </Button>
          }
        >
          <p>
            {g(
              lang,
              conflict
                ? 'bindingConflictReconfirmHelp'
                : intentInvalidatedByStale && !intentDrifted
                  ? 'bindingStaleInvalidatedHelp'
                  : 'bindingDriftHelp'
            )}
          </p>
          <p>{`${g(lang, 'bindingDriftBaseline')}: ${baselineSummary}`}</p>
          <p>{`${g(lang, 'bindingDriftLatest')}: ${latestSummary}`}</p>
        </DrawerNotice>
      ) : null}

      <DrawerActionFooter
        right={
          <>
            <Button type="button" variant="ghost" size="sm" onClick={onBack} disabled={busy}>
              {g(lang, 'cancel')}
            </Button>
            <Button
              type="button"
              variant="primary"
              size="sm"
              data-testid="key-gov-bind-submit"
              loading={busy}
              disabled={!canSubmit || !selected || !changed}
              onClick={() => {
                if (canSubmit && selected && changed) onSubmit(selected);
              }}
            >
              {currentPolicyId ? g(lang, 'uxKeyActionSwitchPolicy') : g(lang, 'uxKeyActionBind')}
            </Button>
          </>
        }
      />
    </DrawerSectionCard>
  );
}

interface ExpirySubViewProps {
  lang: string;
  currentExpiresAtMs?: number;
  busy: boolean;
  error: string;
  onBack: () => void;
  onSubmit: (expiresAtMs: number) => void;
}

function ExpirySubView({
  lang,
  currentExpiresAtMs,
  busy,
  error,
  onBack,
  onSubmit,
}: ExpirySubViewProps) {
  const hasCurrent = Boolean(currentExpiresAtMs && currentExpiresAtMs > 0);
  const [preset, setPreset] = useState<ExpiryPreset>(() => (hasCurrent ? 'custom' : '7d'));
  const [customDraft, setCustomDraft] = useState(() => formatLocalDateTimeInput(currentExpiresAtMs));
  const [nowRefMs, setNowRefMs] = useState(() => Date.now());

  const presetItems = useMemo<ReadonlyArray<SegmentedTabItem<ExpiryPreset>>>(
    () => [
      { id: '7d', label: g(lang, 'uxKeyExpiryPreset7d'), testId: 'key-gov-expiry-preset-7d' },
      { id: '30d', label: g(lang, 'uxKeyExpiryPreset30d'), testId: 'key-gov-expiry-preset-30d' },
      {
        id: 'custom',
        label: g(lang, 'uxKeyExpiryPresetCustom'),
        testId: 'key-gov-expiry-preset-custom',
      },
      {
        id: 'never',
        label: g(lang, 'uxKeyExpiryPresetNever'),
        testId: 'key-gov-expiry-preset-never',
      },
    ],
    [lang]
  );

  const parsedCustom = parseAnchorAtMs(customDraft) ?? null;
  const isCustomPast = preset === 'custom' && parsedCustom !== null && parsedCustom <= nowRefMs;

  const resolvedExpiresAtMs = useMemo<number | null>(() => {
    switch (preset) {
      case '7d':
        return nowRefMs + 7 * MS_PER_DAY;
      case '30d':
        return nowRefMs + 30 * MS_PER_DAY;
      case 'never':
        return 0;
      case 'custom':
        return parsedCustom;
    }
  }, [nowRefMs, parsedCustom, preset]);

  const handlePresetChange = (next: ExpiryPreset) => {
    const now = Date.now();
    setNowRefMs(now);
    setPreset(next);
    if (next === 'custom' && !customDraft) {
      setCustomDraft(formatLocalDateTimeInput(now + 7 * MS_PER_DAY));
    }
  };

  return (
    <DrawerSectionCard testId="key-gov-expiry-subview">
      <DrawerSubViewHeader
        backLabel={g(lang, 'back')}
        onBack={onBack}
        backDisabled={busy}
        title={g(lang, 'keyExpiryTitle')}
      />

      <p className={styles.fieldHint}>{g(lang, 'keyExpiryHelp')}</p>

      <SegmentedTabs<ExpiryPreset>
        variant="joined"
        size="sm"
        roleMode="group"
        responsiveFullWidth={false}
        ariaLabel={g(lang, 'keyExpiryTitle')}
        items={presetItems}
        activeTab={preset}
        onChange={handlePresetChange}
        disabled={busy}
      />

      {preset === 'custom' ? (
        <Input
          type="datetime-local"
          label={g(lang, 'expiresAt')}
          value={customDraft}
          disabled={busy}
          data-testid="key-gov-expiry-input"
          onChange={(event) => {
            setCustomDraft(event.target.value);
            setNowRefMs(Date.now());
          }}
        />
      ) : preset === 'never' ? (
        <DrawerDefinitionList>
          <DrawerDlRow label={g(lang, 'expiresAt')} muted>
            {g(lang, 'neverExpires')}
          </DrawerDlRow>
        </DrawerDefinitionList>
      ) : (
        <DrawerDefinitionList>
          <DrawerDlRow label={g(lang, 'expiresAt')}>
            <span className={styles.numeric}>
              {formatTimestampCompact(resolvedExpiresAtMs ?? undefined, lang)}
            </span>
          </DrawerDlRow>
        </DrawerDefinitionList>
      )}

      {isCustomPast ? (
        <DrawerNotice tone="warning" testId="key-gov-expiry-past-warning">
          {g(lang, 'keyExpiryPastWarning')}
        </DrawerNotice>
      ) : null}

      {error ? (
        <DrawerNotice tone="danger" testId="key-gov-expiry-error">
          {error}
        </DrawerNotice>
      ) : null}

      <DrawerActionFooter
        right={
          <>
            <Button type="button" variant="ghost" size="sm" onClick={onBack} disabled={busy}>
              {g(lang, 'cancel')}
            </Button>
            <Button
              type="button"
              variant="primary"
              size="sm"
              data-testid="key-gov-expiry-submit"
              loading={busy}
              disabled={busy || resolvedExpiresAtMs === null}
              onClick={() => {
                if (resolvedExpiresAtMs !== null) {
                  onSubmit(resolvedExpiresAtMs);
                }
              }}
            >
              {preset === 'never' ? g(lang, 'keyExpiryClear') : g(lang, 'keyExpirySet')}
            </Button>
          </>
        }
      />
    </DrawerSectionCard>
  );
}

export function KeyGovernancePanel(props: KeyGovernancePanelProps) {
  const {
    api,
    keyRecord,
    lang,
    capability,
    active,
    refreshToken,
    onKeyUpdated,
    onRetryCapability,
    onNavigateToPolicies,
  } = props;
  const retryCapability = onRetryCapability ?? onKeyUpdated;
  const kind = capability.kind;
  if (kind === 'external_unsupported') {
    return (
      <div
        className={styles.subViewStack}
        data-testid="key-governance-panel"
        data-capability="external_unsupported"
      >
        <DrawerSectionCard>
          <DrawerNotice
            tone="info"
            title={g(lang, 'statusExternalUnsupported')}
            testId="key-gov-external-unsupported"
          >
            {g(lang, 'statusExternalUnsupportedHelp')}
          </DrawerNotice>
        </DrawerSectionCard>
      </div>
    );
  }

  if (kind === 'loading') {
    return (
      <div
        className={styles.subViewStack}
        data-testid="key-governance-panel"
        data-capability="loading"
      >
        <DrawerSectionCard>
          <div className={styles.loadingState} role="status">
            <span className="loading-spinner" aria-hidden="true" />
            <span>{g(lang, 'statusLoading')}</span>
          </div>
        </DrawerSectionCard>
      </div>
    );
  }

  if (kind === 'incomplete') {
    return (
      <div
        className={styles.subViewStack}
        data-testid="key-governance-panel"
        data-capability="incomplete"
      >
        <DrawerSectionCard>
          <DrawerNotice
            tone="info"
            title={g(lang, 'statusIncomplete')}
            testId="key-gov-incomplete"
            action={
              retryCapability ? (
                <Button
                  type="button"
                  variant="secondary"
                  size="xs"
                  data-testid="key-gov-incomplete-refresh-btn"
                  onClick={retryCapability}
                >
                  {g(lang, 'refresh')}
                </Button>
              ) : undefined
            }
          >
            {g(lang, 'statusIncompleteHelp')}
          </DrawerNotice>
        </DrawerSectionCard>
      </div>
    );
  }

  if (kind === 'error') {
    return (
      <div
        className={styles.subViewStack}
        data-testid="key-governance-panel"
        data-capability="error"
      >
        <DrawerSectionCard>
          <DrawerNotice
            tone="danger"
            title={g(lang, 'statusError')}
            testId="key-gov-error"
            action={
              retryCapability ? (
                <Button
                  type="button"
                  variant="secondary"
                  size="xs"
                  data-testid="key-gov-error-retry-btn"
                  onClick={retryCapability}
                >
                  {g(lang, 'retry')}
                </Button>
              ) : undefined
            }
          >
            {formatGovernanceError(capability.error, lang)}
          </DrawerNotice>
        </DrawerSectionCard>
      </div>
    );
  }

  return (
    <KeyGovernanceEmbedded
      key={keyRecord.id}
      api={api}
      keyRecord={keyRecord}
      lang={lang}
      capability={capability}
      active={active}
      refreshToken={refreshToken}
      onKeyUpdated={onKeyUpdated}
      onNavigateToPolicies={onNavigateToPolicies}
    />
  );
}

function KeyGovernanceEmbedded(
  props: Omit<KeyGovernancePanelProps, 'capability'> & { capability: EmbeddedGovernanceCapability }
) {
  const {
    api,
    keyRecord,
    lang,
    capability,
    active = true,
    refreshToken = 0,
    onKeyUpdated,
    onNavigateToPolicies,
  } = props;
  const kind = capability.kind;
  const readOnly = kind !== 'embedded_enabled';
  const writable = !readOnly;
  const status = capability.status;

  const [effective, setEffective] = useState<EffectivePolicyView | null>(null);
  const [loading, setLoading] = useState<boolean>(active);
  const [stale, setStale] = useState(false);
  const [error, setError] = useState('');
  const [subView, setSubView] = useState<SubViewKind>('none');
  const [diagOpen, setDiagOpen] = useState(false);
  const [busy, setBusy] = useState(false);
  const [actionError, setActionError] = useState('');
  const [subViewError, setSubViewError] = useState('');
  const [conflict, setConflict] = useState(false);
  const [conflictReloaded, setConflictReloaded] = useState(false);
  const [intentInvalidatedByStale, setIntentInvalidatedByStale] = useState(false);
  const [mutationIntent, setMutationIntent] = useState<BindingMutationIntent | null>(null);

  const alive = useRef(true);
  const reloadRef = useRef(0);
  const langRef = useRef(lang);
  useEffect(() => {
    langRef.current = lang;
  }, [lang]);
  const activeKeyIdRef = useRef(keyRecord.id);
  activeKeyIdRef.current = keyRecord.id;
  const effectiveRef = useRef<EffectivePolicyView | null>(null);
  effectiveRef.current = effective;
  const loadingRef = useRef<boolean>(loading);
  loadingRef.current = loading;
  const staleRef = useRef<boolean>(stale);
  staleRef.current = stale;
  const intentInvalidatedByStaleRef = useRef<boolean>(intentInvalidatedByStale);
  intentInvalidatedByStaleRef.current = intentInvalidatedByStale;
  const subViewRef = useRef<SubViewKind>(subView);
  subViewRef.current = subView;
  const busyRef = useRef<boolean>(busy);
  busyRef.current = busy;
  const conflictRef = useRef<boolean>(conflict);
  conflictRef.current = conflict;
  const conflictReloadedRef = useRef<boolean>(conflictReloaded);
  conflictReloadedRef.current = conflictReloaded;
  const pendingConflictRecoveryRef = useRef(false);
  const pendingClearConflictRef = useRef(false);

  useEffect(() => {
    alive.current = true;
    return () => {
      alive.current = false;
    };
  }, []);

  const loadEffective = useCallback(
    async (options?: {
      clearConflict?: boolean;
      conflictRecovery?: boolean;
    }): Promise<EffectivePolicyView | null> => {
      const seq = ++reloadRef.current;
      const targetKeyId = keyRecord.id;
      if (options?.conflictRecovery) {
        pendingConflictRecoveryRef.current = true;
      }
      if (
        options?.clearConflict &&
        subViewRef.current !== 'bind' &&
        subViewRef.current !== 'unbind'
      ) {
        pendingClearConflictRef.current = true;
      }
      loadingRef.current = true;
      setLoading(true);
      if (!effectiveRef.current) {
        setError('');
      }
      try {
        const value = await api.getKeyEffectivePolicy(targetKeyId);
        if (!alive.current || seq !== reloadRef.current || activeKeyIdRef.current !== targetKeyId) {
          return null;
        }
        effectiveRef.current = value;
        staleRef.current = false;
        setEffective(value);
        setStale(false);
        setError('');
        if (pendingConflictRecoveryRef.current) {
          pendingConflictRecoveryRef.current = false;
          pendingClearConflictRef.current = false;
          setConflictReloaded(true);
          setActionError('');
          setSubViewError('');
        } else if (
          pendingClearConflictRef.current &&
          subViewRef.current !== 'bind' &&
          subViewRef.current !== 'unbind'
        ) {
          pendingClearConflictRef.current = false;
          setConflict(false);
          setConflictReloaded(false);
          setActionError('');
          setSubViewError('');
        }
        return value;
      } catch (err) {
        if (!alive.current || seq !== reloadRef.current || activeKeyIdRef.current !== targetKeyId) {
          return null;
        }
        pendingConflictRecoveryRef.current = false;
        pendingClearConflictRef.current = false;
        setError(formatGovernanceError(err, langRef.current));
        if (effectiveRef.current !== null) {
          staleRef.current = true;
          setStale(true);
          if (subViewRef.current === 'bind' || subViewRef.current === 'unbind') {
            intentInvalidatedByStaleRef.current = true;
            setIntentInvalidatedByStale(true);
          }
        }
        return null;
      } finally {
        if (alive.current && seq === reloadRef.current && activeKeyIdRef.current === targetKeyId) {
          loadingRef.current = false;
          setLoading(false);
        }
      }
    },
    [api, keyRecord.id]
  );

  // Reset open SubView when switching away from the Governance tab.
  useEffect(() => {
    if (!active && subViewRef.current !== 'none') {
      subViewRef.current = 'none';
      setSubView('none');
      setMutationIntent(null);
      setConflictReloaded(false);
      intentInvalidatedByStaleRef.current = false;
      setIntentInvalidatedByStale(false);
      pendingConflictRecoveryRef.current = false;
    }
  }, [active]);

  useEffect(() => {
    if (!active) return;
    void loadEffective();
  }, [active, loadEffective, refreshToken]);

  useEffect(() => {
    if (!active || typeof document === 'undefined' || typeof document.addEventListener !== 'function') {
      return;
    }
    const handleVisibilityChange = () => {
      if (document.visibilityState === 'visible') {
        void loadEffective();
      }
    };
    document.addEventListener('visibilitychange', handleVisibilityChange);
    return () => {
      document.removeEventListener('visibilitychange', handleVisibilityChange);
    };
  }, [active, loadEffective]);

  // Schedule one bounded revalidation timer for the earliest active soft hold.
  useEffect(() => {
    if (!active || !effective) return;
    const now = Date.now();
    const holds = [
      ...(effective.softHolds ?? []),
      ...(effective.sharedPools ?? []).flatMap((pool) => pool.softHolds ?? []),
    ];
    let earliest = Number.POSITIVE_INFINITY;
    for (const hold of holds) {
      if (hold.resumesAtMs > now && hold.resumesAtMs < earliest) {
        earliest = hold.resumesAtMs;
      }
    }
    if (!Number.isFinite(earliest)) return;
    const delayMs = Math.max(1000, Math.min(60_000, earliest - now));
    const timer = setTimeout(() => {
      void loadEffective();
    }, delayMs);
    return () => {
      clearTimeout(timer);
    };
  }, [active, effective, loadEffective]);

  const canMutateBinding =
    writable &&
    effective !== null &&
    effective.apiKeyId === keyRecord.id &&
    !loading &&
    !stale &&
    !busy;

  function canMutateBindingNow(): boolean {
    const currentEffective = effectiveRef.current;
    return (
      writable &&
      currentEffective !== null &&
      currentEffective.apiKeyId === keyRecord.id &&
      !loadingRef.current &&
      !staleRef.current &&
      !busyRef.current
    );
  }

  const intentKeyMismatch =
    !mutationIntent ||
    mutationIntent.keyId !== keyRecord.id ||
    !effective ||
    effective.apiKeyId !== mutationIntent.keyId;
  const liveRevision = effective?.binding ? effective.binding.revision : 0;
  const livePolicyId = effective?.binding?.policyId ?? '';
  const livePolicyName = effective?.binding
    ? (effective.policy?.name ?? effective.binding.policyId)
    : undefined;
  const intentDrifted = Boolean(
    mutationIntent &&
      effective &&
      !intentKeyMismatch &&
      (liveRevision !== mutationIntent.expectedBindingRevision ||
        livePolicyId !== (mutationIntent.expectedPolicyId ?? ''))
  );
  const unbindTargetGone =
    subView === 'unbind' &&
    (!effective?.binding || !(effective.binding.revision > 0) || !effective.binding.policyId);
  const unbindTargetGoneRef = useRef(unbindTargetGone);
  unbindTargetGoneRef.current = unbindTargetGone;

  const requiresReconfirm = Boolean(
    mutationIntent &&
      !intentKeyMismatch &&
      !unbindTargetGone &&
      (intentDrifted || intentInvalidatedByStale || (conflict && conflictReloaded))
  );
  const canSubmitBindingMutation =
    canMutateBinding &&
    !intentKeyMismatch &&
    !unbindTargetGone &&
    !conflict &&
    !intentDrifted &&
    !intentInvalidatedByStale;

  const baselineSummary = mutationIntent
    ? mutationIntent.expectedBindingRevision > 0
      ? `${
          mutationIntent.expectedPolicyName ?? mutationIntent.expectedPolicyId ?? g(lang, 'unknown')
        } · ${g(lang, 'revisionShort', { revision: mutationIntent.expectedBindingRevision })}`
      : `${g(lang, 'bindingDriftUnbound')} · ${g(lang, 'revisionShort', { revision: 0 })}`
    : '';
  const latestSummary =
    effective?.binding && liveRevision > 0
      ? `${livePolicyName ?? livePolicyId ?? g(lang, 'unknown')} · ${g(lang, 'revisionShort', {
          revision: liveRevision,
        })}`
      : `${g(lang, 'bindingDriftUnbound')} · ${g(lang, 'revisionShort', { revision: 0 })}`;

  const closeSubView = useCallback(() => {
    if (busyRef.current) return;
    const closingBindingSubView = subViewRef.current === 'bind' || subViewRef.current === 'unbind';
    const clearResolvedConflict =
      !conflictRef.current ||
      (closingBindingSubView &&
        (conflictReloadedRef.current || unbindTargetGoneRef.current) &&
        !staleRef.current);
    subViewRef.current = 'none';
    setSubView('none');
    setMutationIntent(null);
    setConflictReloaded(false);
    intentInvalidatedByStaleRef.current = false;
    setIntentInvalidatedByStale(false);
    pendingConflictRecoveryRef.current = false;
    if (clearResolvedConflict) {
      pendingClearConflictRef.current = false;
      setConflict(false);
      setActionError('');
      setSubViewError('');
    } else {
      setSubViewError('');
    }
  }, []);

  useDrawerSubViewEscape(active && subView !== 'none', closeSubView, busy);

  async function runAction(
    action: () => Promise<unknown>,
    successText: string,
    options?: { kind?: 'binding' | 'lifecycle' }
  ): Promise<boolean> {
    if (!writable || busyRef.current) return false;
    const actionKind = options?.kind ?? 'lifecycle';
    busyRef.current = true;
    setBusy(true);
    setActionError('');
    setSubViewError('');
    conflictRef.current = false;
    conflictReloadedRef.current = false;
    setConflict(false);
    setConflictReloaded(false);
    try {
      await action();
      if (!alive.current) return true;
      useNotificationStore.getState().showNotification(successText, 'success');
      subViewRef.current = 'none';
      setSubView('none');
      setMutationIntent(null);
      intentInvalidatedByStaleRef.current = false;
      setIntentInvalidatedByStale(false);
      onKeyUpdated?.();
      await loadEffective();
      return true;
    } catch (err) {
      if (!alive.current) return false;
      const activeLang = langRef.current;
      const isRevisionConflict =
        err instanceof PublicApiError &&
        (err.code === 'governance_revision_conflict' ||
          (actionKind === 'binding' && err.status === 409 && !err.code));
      if (isRevisionConflict) {
        reloadRef.current += 1;
        loadingRef.current = false;
        setLoading(false);
        pendingConflictRecoveryRef.current = false;
        pendingClearConflictRef.current = false;
        conflictRef.current = true;
        conflictReloadedRef.current = false;
        setConflict(true);
        setConflictReloaded(false);
        const message = g(activeLang, 'errorRevisionConflict');
        setSubViewError(message);
        setActionError(message);
      } else if (
        actionKind === 'lifecycle' &&
        err instanceof PublicApiError &&
        err.status === 409 &&
        !err.code
      ) {
        const message = g(activeLang, 'errorSupersededKey');
        setSubViewError(message);
        setActionError(message);
      } else {
        const message = formatGovernanceError(err, activeLang);
        setSubViewError(message);
        setActionError(message);
      }
      return false;
    } finally {
      busyRef.current = false;
      if (alive.current) setBusy(false);
    }
  }

  function openSubView(kindToOpen: Exclude<SubViewKind, 'none'>) {
    if (!writable || busyRef.current || busy) return;
    const currentEffective = effectiveRef.current;
    if (kindToOpen === 'bind') {
      if (!canMutateBinding || !canMutateBindingNow() || !currentEffective) return;
      if (currentEffective.binding) {
        if (!(currentEffective.binding.revision > 0) || !currentEffective.binding.policyId) return;
        setMutationIntent({
          kind: 'bind',
          keyId: keyRecord.id,
          expectedBindingRevision: currentEffective.binding.revision,
          expectedPolicyId: currentEffective.binding.policyId,
          expectedPolicyName: currentEffective.policy?.name ?? currentEffective.binding.policyId,
        });
      } else {
        setMutationIntent({
          kind: 'bind',
          keyId: keyRecord.id,
          expectedBindingRevision: 0,
        });
      }
    } else if (kindToOpen === 'unbind') {
      if (
        !canMutateBinding ||
        !canMutateBindingNow() ||
        !currentEffective ||
        !currentEffective.binding ||
        !(currentEffective.binding.revision > 0) ||
        !currentEffective.binding.policyId
      ) {
        return;
      }
      setMutationIntent({
        kind: 'unbind',
        keyId: keyRecord.id,
        expectedBindingRevision: currentEffective.binding.revision,
        expectedPolicyId: currentEffective.binding.policyId,
        expectedPolicyName: currentEffective.policy?.name ?? currentEffective.binding.policyId,
      });
    } else {
      setMutationIntent(null);
    }

    subViewRef.current = kindToOpen;
    setSubView(kindToOpen);
    if (kindToOpen === 'bind' || kindToOpen === 'unbind') {
      setConflict(false);
      setConflictReloaded(false);
      intentInvalidatedByStaleRef.current = false;
      setIntentInvalidatedByStale(false);
      pendingConflictRecoveryRef.current = false;
      pendingClearConflictRef.current = false;
      setActionError('');
      setSubViewError('');
    } else {
      setSubViewError('');
      if (!conflict) {
        setActionError('');
      }
    }
  }

  function reconfirmMutationIntent() {
    const currentEffective = effectiveRef.current;
    if (
      !canMutateBinding ||
      !canMutateBindingNow() ||
      !currentEffective ||
      !mutationIntent ||
      mutationIntent.keyId !== keyRecord.id
    ) {
      return;
    }
    if (conflict && !conflictReloaded) {
      return;
    }
    if (mutationIntent.kind === 'unbind') {
      if (
        !currentEffective.binding ||
        !(currentEffective.binding.revision > 0) ||
        !currentEffective.binding.policyId
      ) {
        return;
      }
      setMutationIntent({
        kind: 'unbind',
        keyId: keyRecord.id,
        expectedBindingRevision: currentEffective.binding.revision,
        expectedPolicyId: currentEffective.binding.policyId,
        expectedPolicyName: currentEffective.policy?.name ?? currentEffective.binding.policyId,
      });
    } else {
      if (
        currentEffective.binding &&
        (!(currentEffective.binding.revision > 0) || !currentEffective.binding.policyId)
      ) {
        return;
      }
      setMutationIntent(
        currentEffective.binding
          ? {
              kind: 'bind',
              keyId: keyRecord.id,
              expectedBindingRevision: currentEffective.binding.revision,
              expectedPolicyId: currentEffective.binding.policyId,
              expectedPolicyName:
                currentEffective.policy?.name ?? currentEffective.binding.policyId,
            }
          : {
              kind: 'bind',
              keyId: keyRecord.id,
              expectedBindingRevision: 0,
            }
      );
    }
    setConflict(false);
    setConflictReloaded(false);
    intentInvalidatedByStaleRef.current = false;
    setIntentInvalidatedByStale(false);
    pendingClearConflictRef.current = false;
    setActionError('');
    setSubViewError('');
  }

  async function submitBind(policy: PolicyView) {
    if (
      !canSubmitBindingMutation ||
      !canMutateBindingNow() ||
      intentInvalidatedByStaleRef.current ||
      !mutationIntent ||
      mutationIntent.kind !== 'bind'
    ) {
      return;
    }
    const request: BindKeyPolicyRequest = {
      policyId: policy.id,
      enabled: true,
      expectedBindingRevision: mutationIntent.expectedBindingRevision,
      ...(mutationIntent.expectedPolicyId
        ? { expectedPolicyId: mutationIntent.expectedPolicyId }
        : {}),
    };
    await runAction(() => api.bindKeyPolicy(mutationIntent.keyId, request), g(lang, 'bindKeySuccess'), {
      kind: 'binding',
    });
  }

  async function submitUnbind() {
    if (
      !canSubmitBindingMutation ||
      !canMutateBindingNow() ||
      intentInvalidatedByStaleRef.current ||
      !mutationIntent ||
      mutationIntent.kind !== 'unbind'
    ) {
      return;
    }
    if (!(mutationIntent.expectedBindingRevision > 0) || !mutationIntent.expectedPolicyId) {
      return;
    }
    const { expectedBindingRevision, expectedPolicyId, keyId } = mutationIntent;
    await runAction(
      () => api.unbindKeyPolicy(keyId, { expectedBindingRevision, expectedPolicyId }),
      g(lang, 'unbindKeySuccess'),
      { kind: 'binding' }
    );
  }

  async function submitExpiry(expiresAtMs: number) {
    const message = expiresAtMs === 0 ? g(lang, 'keyExpiryCleared') : g(lang, 'keyExpirySuccess');
    await runAction(() => api.setKeyExpiry(keyRecord.id, expiresAtMs), message, { kind: 'lifecycle' });
  }

  const binding = effective?.binding;
  const lifecycle = effective?.lifecycle ?? (keyRecord.paused ? 'paused' : 'active');
  const isRevoked = lifecycle === 'revoked';
  const expiresAtMs = effective?.expiresAtMs ?? keyRecord.expiresAtMs;

  // Focused Drawer SubViews replace the main cards while active.
  if (subView === 'bind' && mutationIntent?.kind === 'bind') {
    return (
      <div className={styles.subViewStack} data-testid="key-governance-panel" data-capability={kind}>
        <BindPolicySubView
          lang={lang}
          api={api}
          keyId={keyRecord.id}
          current={
            mutationIntent.expectedPolicyId
              ? {
                  policyId: mutationIntent.expectedPolicyId,
                  policyName: mutationIntent.expectedPolicyName,
                  bindingRevision: mutationIntent.expectedBindingRevision,
                }
              : null
          }
          currentBindingEnabled={effective?.binding?.enabled}
          busy={busy}
          refreshing={loading}
          stale={stale}
          staleError={error}
          conflict={conflict}
          conflictReloaded={conflictReloaded}
          requiresReconfirm={requiresReconfirm}
          intentInvalidatedByStale={intentInvalidatedByStale}
          intentDrifted={intentDrifted}
          baselineSummary={baselineSummary}
          latestSummary={latestSummary}
          canReconfirm={canMutateBinding}
          canSubmit={canSubmitBindingMutation}
          error={subViewError}
          onRefresh={() => void loadEffective({ conflictRecovery: true })}
          onRetryStale={() =>
            void loadEffective(conflict ? { conflictRecovery: true } : undefined)
          }
          onReconfirm={reconfirmMutationIntent}
          onBack={closeSubView}
          onSubmit={(policy) => void submitBind(policy)}
        />
      </div>
    );
  }

  if (subView === 'unbind' && mutationIntent?.kind === 'unbind') {
    return (
      <div className={styles.subViewStack} data-testid="key-governance-panel" data-capability={kind}>
        <DrawerSectionCard testId="key-gov-unbind-subview">
          <DrawerSubViewHeader
            backLabel={g(lang, 'back')}
            onBack={closeSubView}
            backDisabled={busy}
            title={g(lang, 'uxKeyActionUnbind')}
          />

          <DrawerNotice tone="warning" title={g(lang, 'bindingUnbindConfirm')}>
            {g(lang, 'bindingUnbindHelp')}
          </DrawerNotice>

          <DrawerDefinitionList>
            <DrawerDlRow label={g(lang, 'bindingTargetLabel')} valueTestId="key-gov-unbind-target">
              <span>
                {`${mutationIntent.expectedPolicyName ?? mutationIntent.expectedPolicyId} · ${g(
                  lang,
                  'revisionShort',
                  { revision: mutationIntent.expectedBindingRevision }
                )}`}
              </span>
            </DrawerDlRow>
          </DrawerDefinitionList>

          {subViewError ? (
            <DrawerNotice tone="danger" testId="key-gov-unbind-error">
              {subViewError}
            </DrawerNotice>
          ) : null}

          {unbindTargetGone && !stale ? (
            <DrawerNotice tone="warning" testId="key-gov-unbind-already-unbound">
              {g(lang, 'bindingUnbindAlreadyUnbound')}
            </DrawerNotice>
          ) : null}

          {stale ? (
            <DrawerNotice
              tone="warning"
              testId="key-gov-unbind-stale"
              action={
                <Button
                  type="button"
                  variant="secondary"
                  size="xs"
                  data-testid="key-gov-unbind-stale-retry-btn"
                  disabled={busy || loading}
                  onClick={() =>
                    void loadEffective(conflict ? { conflictRecovery: true } : undefined)
                  }
                >
                  {g(lang, 'retry')}
                </Button>
              }
            >
              <p>{g(lang, 'bindingStaleInvalidatedHelp')}</p>
              {error ? <p>{error}</p> : null}
            </DrawerNotice>
          ) : null}

          {conflict && !conflictReloaded && !stale && !unbindTargetGone ? (
            <DrawerNotice
              tone="warning"
              testId="key-gov-unbind-conflict"
              action={
                <Button
                  type="button"
                  variant="secondary"
                  size="xs"
                  data-testid="key-gov-unbind-reload-btn"
                  disabled={busy || loading}
                  onClick={() => void loadEffective({ conflictRecovery: true })}
                >
                  {g(lang, 'refresh')}
                </Button>
              }
            >
              {g(lang, 'bindingStaleRevision')}
            </DrawerNotice>
          ) : null}

          {requiresReconfirm && !stale && !unbindTargetGone && !(conflict && !conflictReloaded) ? (
            <DrawerNotice
              tone="warning"
              title={g(lang, 'bindingDriftTitle')}
              testId="key-gov-unbind-drift"
              action={
                <Button
                  type="button"
                  variant="secondary"
                  size="xs"
                  data-testid="key-gov-unbind-reconfirm-btn"
                  disabled={!canMutateBinding}
                  onClick={reconfirmMutationIntent}
                >
                  {g(lang, 'bindingReconfirmAction')}
                </Button>
              }
            >
              <p>
                {g(
                  lang,
                  conflict
                    ? 'bindingConflictReconfirmHelp'
                    : intentInvalidatedByStale && !intentDrifted
                      ? 'bindingStaleInvalidatedHelp'
                      : 'bindingDriftHelp'
                )}
              </p>
              <p>{`${g(lang, 'bindingDriftBaseline')}: ${baselineSummary}`}</p>
              <p>{`${g(lang, 'bindingDriftLatest')}: ${latestSummary}`}</p>
            </DrawerNotice>
          ) : null}

          <DrawerActionFooter
            right={
              <>
                <Button
                  type="button"
                  variant="ghost"
                  size="sm"
                  onClick={closeSubView}
                  disabled={busy}
                >
                  {g(lang, 'cancel')}
                </Button>
                <Button
                  type="button"
                  variant="danger"
                  size="sm"
                  data-testid="key-gov-unbind-submit"
                  loading={busy}
                  disabled={!canSubmitBindingMutation}
                  onClick={() => void submitUnbind()}
                >
                  {g(lang, 'uxKeyActionUnbind')}
                </Button>
              </>
            }
          />
        </DrawerSectionCard>
      </div>
    );
  }

  if (subView === 'expiry') {
    return (
      <div className={styles.subViewStack} data-testid="key-governance-panel" data-capability={kind}>
        <ExpirySubView
          lang={lang}
          currentExpiresAtMs={expiresAtMs}
          busy={busy}
          error={subViewError}
          onBack={closeSubView}
          onSubmit={(value) => void submitExpiry(value)}
        />
      </div>
    );
  }

  if (subView === 'pause' || subView === 'resume') {
    const isPause = subView === 'pause';
    return (
      <div className={styles.subViewStack} data-testid="key-governance-panel" data-capability={kind}>
        <DrawerSectionCard testId={isPause ? 'key-gov-pause-subview' : 'key-gov-resume-subview'}>
          <DrawerSubViewHeader
            backLabel={g(lang, 'back')}
            onBack={closeSubView}
            backDisabled={busy}
            title={g(lang, isPause ? 'keyPauseTitle' : 'keyResumeTitle')}
          />

          <DrawerNotice
            tone={isPause ? 'warning' : 'info'}
            title={g(lang, isPause ? 'keyPauseConfirm' : 'keyResumeConfirm')}
          >
            {g(lang, 'keyLifecycleHelp')}
          </DrawerNotice>

          {subViewError ? (
            <DrawerNotice
              tone="danger"
              testId={isPause ? 'key-gov-pause-error' : 'key-gov-resume-error'}
            >
              {subViewError}
            </DrawerNotice>
          ) : null}

          <DrawerActionFooter
            right={
              <>
                <Button
                  type="button"
                  variant="ghost"
                  size="sm"
                  onClick={closeSubView}
                  disabled={busy}
                >
                  {g(lang, 'cancel')}
                </Button>
                <Button
                  type="button"
                  variant={isPause ? 'danger' : 'primary'}
                  size="sm"
                  data-testid={isPause ? 'key-gov-pause-confirm' : 'key-gov-resume-confirm'}
                  loading={busy}
                  disabled={busy}
                  onClick={() =>
                    void runAction(
                      () => (isPause ? api.pauseKey(keyRecord.id) : api.resumeKey(keyRecord.id)),
                      g(lang, isPause ? 'keyPauseSuccess' : 'keyResumeSuccess'),
                      { kind: 'lifecycle' }
                    )
                  }
                >
                  {g(lang, 'confirm')}
                </Button>
              </>
            }
          />
        </DrawerSectionCard>
      </div>
    );
  }

  // Main view calculations
  const effectiveStatus = resolveEffectiveKeyStatus(
    effective,
    Boolean(effective?.paused ?? keyRecord.paused),
    capability.kind,
    lang
  );
  const quotaRules = effective?.quotaRules ?? [];
  const softHolds = effective?.softHolds ?? [];
  const sharedPools = effective?.sharedPools ?? [];
  const recentDecisions = effective?.recentDecisions ?? [];
  const trafficParts = formatTrafficSummaryParts(effective?.traffic, lang);
  const accessParts = effective ? formatAccessSummaryParts(effective, lang) : [];
  const hasDirectLimits =
    quotaRules.length > 0 ||
    softHolds.length > 0 ||
    trafficParts.length > 0 ||
    accessParts.length > 0;
  const hasSharedPools = sharedPools.length > 0;

  const watermarkState = effective?.usageWatermark?.state ?? 'unknown';
  const watermarkHealthy = watermarkState === 'current';
  const watermarkReasonText = localizeWatermarkReason(
    effective?.usageWatermark?.state,
    effective?.usageWatermark?.reason,
    lang
  );
  const diagSummary = g(
    lang,
    watermarkHealthy ? 'uxKeyDiagHealthySummary' : 'uxKeyDiagAttentionSummary',
    { count: recentDecisions.length }
  );

  const diagnosticRuleItems = [
    ...quotaRules.map((rule, index) => ({
      key: rule.ruleId ?? `policy-rule-${index}`,
      prefix: '',
      rule,
    })),
    ...sharedPools.flatMap((pool) =>
      pool.quotaRules.map((rule, index) => ({
        key: `${pool.poolId}-${rule.ruleId ?? index}`,
        prefix: `${pool.name} · `,
        rule,
      }))
    ),
  ].filter(
    ({ rule }) =>
      rule.coverageStatus !== 'complete' ||
      Boolean(rule.coverageReason) ||
      Boolean(rule.softOvershootRisk) ||
      (rule.enforcement === 'hard' && rule.durability !== 'crash_durable') ||
      rule.window.kind === 'first_use' ||
      rule.firstUseAnchorMs !== undefined ||
      rule.observedFirstUseAnchorMs !== undefined
  );

  const boundPolicyId = effective?.policy?.id ?? binding?.policyId;
  const boundPolicyName = effective?.policy?.name ?? binding?.policyId;

  return (
    <div className={styles.subViewStack} data-testid="key-governance-panel" data-capability={kind}>
      {readOnly ? (
        <DrawerNotice
          tone="warning"
          title={g(lang, 'statusEmbeddedDisabled')}
          testId="key-gov-readonly-notice"
        >
          {g(lang, 'statusEmbeddedDisabledHelp')}
        </DrawerNotice>
      ) : status.reason === 'governance_enforcement_disabled' ? (
        <DrawerNotice tone="warning" title={g(lang, 'statusEmbeddedDisabled')}>
          {g(lang, 'statusEmbeddedDisabledHelp')}
        </DrawerNotice>
      ) : null}

      {stale && effective ? (
        <DrawerNotice
          tone="warning"
          title={g(lang, 'effectiveStaleTitle')}
          testId="gov-effective-stale-banner"
          action={
            <Button
              type="button"
              variant="secondary"
              size="xs"
              data-testid="gov-effective-retry-btn"
              disabled={loading || busy}
              onClick={() => void loadEffective({ clearConflict: true })}
            >
              {g(lang, 'retry')}
            </Button>
          }
        >
          <p>{g(lang, 'effectiveStaleHelp')}</p>
          {error ? <p>{error}</p> : null}
        </DrawerNotice>
      ) : null}

      {conflict ? (
        <DrawerNotice
          tone="warning"
          title={actionError || g(lang, 'errorRevisionConflict')}
          testId="gov-conflict-prompt"
          action={
            <Button
              type="button"
              variant="secondary"
              size="xs"
              data-testid="gov-conflict-refresh-btn"
              disabled={loading || busy}
              onClick={() => void loadEffective({ clearConflict: true })}
            >
              {g(lang, 'refresh')}
            </Button>
          }
        >
          {g(lang, 'bindingStaleRevision')}
        </DrawerNotice>
      ) : actionError ? (
        <DrawerNotice tone="danger" testId="gov-action-error">
          {actionError}
        </DrawerNotice>
      ) : null}

      {/* Card 1: Access Status & Quick Actions */}
      <DrawerSectionCard
        title={g(lang, 'uxKeySectionStatusTitle')}
        testId="key-gov-status-card"
        metaActions={
          <>
            <Button
              type="button"
              variant="ghost"
              size="xs"
              iconOnly
              aria-label={g(lang, 'refresh')}
              title={g(lang, 'refresh')}
              data-testid="gov-effective-refresh-btn"
              disabled={loading || busy}
              loading={loading && Boolean(effective)}
              onClick={() => void loadEffective({ clearConflict: true })}
            >
              {!(loading && Boolean(effective)) ? <IconRefreshCw size={14} /> : null}
            </Button>
            {onNavigateToPolicies ? (
              <Button
                type="button"
                variant="ghost"
                size="xs"
                data-testid="gov-open-policies-btn"
                onClick={() => onNavigateToPolicies()}
              >
                {g(lang, 'uxKeyOpenPolicies')}
                <IconExternalLink size={13} />
              </Button>
            ) : null}
          </>
        }
      >
        {!effective && error ? (
          <DrawerNotice
            tone="danger"
            testId="gov-effective-error"
            action={
              <Button
                type="button"
                variant="secondary"
                size="xs"
                data-testid="gov-effective-retry-btn"
                disabled={loading || busy}
                onClick={() => void loadEffective({ clearConflict: true })}
              >
                {g(lang, 'retry')}
              </Button>
            }
          >
            {error}
          </DrawerNotice>
        ) : !effective ? (
          <div className={styles.loadingState} role="status">
            <span className="loading-spinner" aria-hidden="true" />
            <span>{g(lang, 'loading')}</span>
          </div>
        ) : (
          <>
            <div className={styles.accessSectionHeader}>
              <div className={styles.inlineActions}>
                <DrawerStatusPill
                  dot
                  tone={effectiveStatus.tone}
                  testId="key-gov-effective-status"
                >
                  {effectiveStatus.label}
                </DrawerStatusPill>
                {!(
                  effective.enforcementStatus === 'pending' &&
                  effectiveStatus.detail === g(lang, 'uxKeyEffectivePendingDetail')
                ) ? (
                  <span className={styles.fieldHint}>{effectiveStatus.detail}</span>
                ) : null}
              </div>
            </div>

            {effective.enforcementStatus === 'pending' ? (
              <DrawerNotice tone="info" testId="key-gov-pending-notice">
                {g(lang, 'uxKeyEffectivePendingDetail')}
              </DrawerNotice>
            ) : null}

            <DrawerDefinitionList>
              <DrawerDlRow label={g(lang, 'effectivePolicy')} muted={!binding}>
                {binding && boundPolicyId ? (
                  <>
                    {onNavigateToPolicies ? (
                      <Button
                        type="button"
                        variant="ghost"
                        size="xs"
                        data-testid="key-gov-bound-policy-link"
                        onClick={() =>
                          onNavigateToPolicies(
                            `?tab=policies&policy=${encodeURIComponent(boundPolicyId)}`
                          )
                        }
                      >
                        {boundPolicyName}
                        <IconExternalLink size={12} />
                      </Button>
                    ) : (
                      <span>{boundPolicyName}</span>
                    )}
                    {effective?.policy?.state === 'disabled' ? (
                      <GovernanceStatePill state="disabled" lang={lang} />
                    ) : null}
                    {!binding.enabled ? (
                      <DrawerStatusPill dot tone="warning">
                        {g(lang, 'bindingStateDisabled')}
                      </DrawerStatusPill>
                    ) : null}
                  </>
                ) : (
                  g(lang, 'uxKeyEffectiveUnbound')
                )}
              </DrawerDlRow>

              <DrawerDlRow label={g(lang, 'lifecycle')}>
                <DrawerStatusPill
                  dot
                  tone={lifecycleTone(lifecycle)}
                  testId="key-gov-lifecycle-pill"
                >
                  {g(lang, governanceLifecycleKey(lifecycle))}
                </DrawerStatusPill>
              </DrawerDlRow>

              <DrawerDlRow
                label={g(lang, 'expiresAt')}
                muted={!(expiresAtMs && expiresAtMs > 0)}
              >
                {expiresAtMs && expiresAtMs > 0 ? (
                  <span className={styles.numeric}>{formatTimestampCompact(expiresAtMs, lang)}</span>
                ) : (
                  g(lang, 'neverExpires')
                )}
              </DrawerDlRow>
            </DrawerDefinitionList>

            <div className={styles.inlineActions}>
              <Button
                type="button"
                variant={binding ? 'secondary' : 'primary'}
                size="sm"
                data-testid="key-gov-bind-btn"
                disabled={
                  readOnly ||
                  isRevoked ||
                  !canMutateBinding ||
                  (binding !== undefined && (!(binding.revision > 0) || !binding.policyId))
                }
                onClick={() => openSubView('bind')}
              >
                {binding ? g(lang, 'uxKeyActionSwitchPolicy') : g(lang, 'uxKeyActionBind')}
              </Button>

              <Button
                type="button"
                variant="secondary"
                size="sm"
                data-testid="key-gov-expiry-btn"
                disabled={readOnly || busy || isRevoked}
                onClick={() => openSubView('expiry')}
              >
                {g(lang, 'uxKeyActionExpiry')}
              </Button>

              {lifecycle === 'paused' ? (
                <Button
                  type="button"
                  variant="secondary"
                  size="sm"
                  data-testid="key-gov-resume-btn"
                  disabled={readOnly || busy}
                  onClick={() => openSubView('resume')}
                >
                  {g(lang, 'uxKeyActionResume')}
                </Button>
              ) : (
                <Button
                  type="button"
                  variant="secondary"
                  size="sm"
                  data-testid="key-gov-pause-btn"
                  disabled={readOnly || busy || isRevoked}
                  onClick={() => openSubView('pause')}
                >
                  {g(lang, 'uxKeyActionPause')}
                </Button>
              )}

              {binding ? (
                <DrawerDangerButton
                  type="button"
                  size="sm"
                  data-testid="key-gov-unbind-btn"
                  disabled={
                    readOnly ||
                    isRevoked ||
                    !canMutateBinding ||
                    !(binding.revision > 0) ||
                    !binding.policyId
                  }
                  onClick={() => openSubView('unbind')}
                >
                  {g(lang, 'uxKeyActionUnbind')}
                </DrawerDangerButton>
              ) : null}
            </div>
          </>
        )}
      </DrawerSectionCard>

      {/* Card 2: Active Limits & Usage */}
      {effective && (hasDirectLimits || !hasSharedPools) ? (
        <DrawerSectionCard
          title={g(lang, 'uxKeySectionLimitsTitle')}
          testId="key-gov-limits-card"
        >
          {!hasDirectLimits && !hasSharedPools ? (
            <DrawerEmptyBox testId="key-gov-no-limits">
              {g(lang, 'uxKeyNoActiveLimits')}
            </DrawerEmptyBox>
          ) : (
            <>
              {quotaRules.length > 0 || softHolds.length > 0 ? (
                <QuotaRuleProgressList
                  rules={quotaRules}
                  softHolds={softHolds}
                  lang={lang}
                  testIdPrefix="key-gov-quota-rule"
                />
              ) : null}

              {trafficParts.length > 0 || accessParts.length > 0 ? (
                <DrawerDefinitionList>
                  {trafficParts.length > 0 ? (
                    <DrawerDlRow
                      label={g(lang, 'policyDetailTraffic')}
                      valueTestId="gov-traffic-summary"
                    >
                      <div className={styles.tagRow}>
                        {trafficParts.map((part) => (
                          <span key={part} className={styles.tagChip}>
                            {part}
                          </span>
                        ))}
                      </div>
                    </DrawerDlRow>
                  ) : null}
                  {accessParts.length > 0 ? (
                    <DrawerDlRow label={g(lang, 'rules')} valueTestId="gov-access-summary">
                      <div className={styles.tagRow}>
                        {accessParts.map((part) => (
                          <span key={part} className={styles.tagChip}>
                            {part}
                          </span>
                        ))}
                      </div>
                    </DrawerDlRow>
                  ) : null}
                </DrawerDefinitionList>
              ) : null}
            </>
          )}
        </DrawerSectionCard>
      ) : null}

      {/* Shared Quota Pools */}
      {effective && hasSharedPools ? (
        <SharedPoolsSectionCard
          pools={sharedPools}
          lang={lang}
          onNavigateToPolicies={onNavigateToPolicies}
        />
      ) : null}

      {/* Card 3: Diagnostics & Recent Decisions (Collapsed by Default) */}
      {effective ? (
        <CollapsibleSection
          title={g(lang, 'uxKeySectionDiagTitle')}
          summary={diagSummary}
          open={diagOpen}
          onToggle={() => setDiagOpen((v) => !v)}
          testId="key-gov-diagnostics-toggle"
        >
            <DrawerDefinitionList>
              <DrawerDlRow label={g(lang, 'statusWatermark')}>
                <WatermarkStatusPill
                  state={watermarkState}
                  lang={lang}
                  testId="gov-watermark-badge"
                />
                {watermarkReasonText ? (
                  <span className={styles.fieldHint}>{watermarkReasonText}</span>
                ) : null}
                {effective.usageWatermark?.maxFreshnessLagMs !== undefined &&
                effective.usageWatermark.maxFreshnessLagMs > 0 ? (
                  <span className={styles.fieldHint}>
                    {`${g(lang, 'watermarkMaxLag')}: ${formatDurationMs(
                      effective.usageWatermark.maxFreshnessLagMs,
                      lang
                    )}`}
                  </span>
                ) : null}
              </DrawerDlRow>

              <DrawerDlRow
                label={g(lang, 'statusRevision')}
                mono
                valueTestId="gov-effective-revision"
              >
                {effective.governanceRevision}
              </DrawerDlRow>

              {binding ? (
                <DrawerDlRow label={g(lang, 'bindingRevision')} mono>
                  {binding.revision}
                </DrawerDlRow>
              ) : null}

              <DrawerDlRow
                label={g(lang, 'statusRestoreEpoch')}
                mono
                valueTestId="gov-effective-restore-epoch"
              >
                {effective.restoreEpoch}
              </DrawerDlRow>

              <DrawerDlRow label={g(lang, 'effectiveEnforcementStatus')}>
                <DrawerStatusPill
                  dot
                  tone={enforcementStatusTone(effective.enforcementStatus)}
                  testId="gov-effective-enforcement-status"
                >
                  {g(lang, enforcementStatusKey(effective.enforcementStatus))}
                </DrawerStatusPill>
              </DrawerDlRow>

              <DrawerDlRow
                label={g(lang, 'effectiveEvaluatedAt')}
                valueTestId="gov-effective-evaluated-at"
              >
                <span className={styles.numeric}>
                  {formatTimestampCompact(effective.evaluatedAtMs, lang)}
                </span>
              </DrawerDlRow>

              {diagnosticRuleItems.map(({ key, prefix, rule }) => {
                const coverageReasonText = localizeCoverageReason(rule.coverageReason, lang);
                const resetDiag = formatRuleResetDiagnostic(rule, lang);
                return (
                  <DrawerDlRow
                    key={key}
                    label={`${prefix}${g(lang, governanceMetricKey(rule.metric))}${
                      rule.modelSelector ? ` · ${rule.modelSelector}` : ''
                    }`}
                  >
                    <DrawerStatusPill
                      dot
                      tone={coverageTone(rule.coverageStatus)}
                      title={g(lang, governanceCoverageHelpKey(rule.coverageStatus))}
                    >
                      {g(lang, governanceCoverageKey(rule.coverageStatus))}
                    </DrawerStatusPill>
                    {coverageReasonText ? (
                      <span className={styles.fieldHint}>{coverageReasonText}</span>
                    ) : null}
                    {resetDiag ? <span className={styles.fieldHint}>{resetDiag}</span> : null}
                    {rule.softOvershootRisk ? (
                      <DrawerStatusPill dot tone="warning">
                        {g(lang, 'enforcementSoftOvershootRisk')}
                      </DrawerStatusPill>
                    ) : null}
                    {rule.enforcement === 'hard' && rule.durability !== 'crash_durable' ? (
                      <span className={styles.fieldHint}>
                        {g(lang, 'enforcementHardDurabilityRuntimeLocalRestartCaveat')}
                      </span>
                    ) : null}
                  </DrawerDlRow>
                );
              })}
            </DrawerDefinitionList>

            <RecentDecisionsTable decisions={recentDecisions} lang={lang} />
        </CollapsibleSection>
      ) : null}
    </div>
  );
}
