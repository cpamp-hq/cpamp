// Stage 5A Policy detail drawer (P03 + P03K).
// Uses the shared Drawer primitive (never a stacked drawer). Tabs:
//  - Rules & Access: quota rules with independent mode/scope badges,
//    entry requested model ACL, IP CIDR ACL, endpoint/protocol ACL, traffic.
//  - Bound Keys (P03K): api.listPolicyBindings(policy.id) with masked preview,
//    lifecycle badge, binding revision, unbind (CAS expectedBindingRevision)
//    and click-to-jump via onNavigateToKey(apiKeyId).
import { useCallback, useEffect, useId, useMemo, useRef, useState } from 'react';
import { Button } from '@/components/ui/Button';
import { Drawer } from '@/components/ui/Drawer';
import { SegmentedTabs } from '@/components/ui/SegmentedTabs';
import {
  governanceEnforcementKey,
  governanceLifecycleKey,
  governanceMetricKey,
  governanceWeekdayKey,
} from '../../i18n/governanceWorkspace';
import {
  formatGovernanceError,
  type GovernanceApi,
  type ModelAccessView,
  type PolicyBindingSummaryItem,
  type PolicyView,
  type QuotaRuleView,
  type ScheduleAccessView,
  type TrafficView,
} from '../governanceApi';
import { PublicApiError } from '../publicApi';
import { formatScheduleMinute, normalizeScheduleDays } from './governanceNumeric';
import {
  formatQuotaLimit,
  formatWindowSummary,
  localizeModelScope,
} from './governanceFormat';
import { policyText } from './PolicyEditorModal';
import styles from './governance.module.scss';
type DetailTab = 'rules' | 'boundKeys';

export interface PolicyDetailDrawerProps {
  api: GovernanceApi;
  lang: string;
  policy: PolicyView;
  readOnly: boolean;
  /** Optional initial tab when opened (e.g. delete guard opens bound keys). */
  initialTab?: DetailTab;
  onClose: () => void;
  onEdit: (policy: PolicyView) => void;
  onCopy: (policy: PolicyView) => void;
  onDelete: (policy: PolicyView) => void;
  onNavigateToKey?: (apiKeyId: string) => void;
  onChanged?: () => void;
}

function policyEnforcementMix(policy: PolicyView): string[] {
  const set = new Set<string>();
  for (const rule of policy.rules) {
    set.add(rule.enforcement ?? policy.enforcement);
  }
  if (set.size === 0) set.add(policy.enforcement);
  return [...set];
}

function RuleSection({ lang, rule, index }: { lang: string; rule: QuotaRuleView; index: number }) {
  const enforcement = rule.enforcement ?? 'observed';
  const durability = rule.durability ?? 'none';
  const action = rule.action ?? 'notify';
  return (
    <div className={styles.ruleRow} data-testid={`policy-detail-rule-${index}`}>
      <div className={styles.ruleRowHeader}>
        <span className={styles.ruleRowTitle}>
          {policyText(lang, 'ruleLabel', { index: index + 1 })}
        </span>
        <span className={styles.badgeRow}>
          <span
            className={styles.badge + ' ' + styles.badgeInfo}
            data-testid={`policy-detail-rule-mode-${index}`}
          >
            {policyText(lang, governanceEnforcementKey(enforcement))}
          </span>
          <span
            className={styles.badge}
            data-testid={`policy-detail-rule-scope-${index}`}
          >
            {policyText(lang, governanceMetricKey(rule.metric))}
          </span>
          {rule.metric === 'token' && enforcement === 'soft' && (
            <span
              className={styles.badge + ' ' + styles.badgeWarning}
              title={policyText(lang, 'enforcementSoftOvershootRiskHelp')}
            >
              {policyText(lang, 'enforcementSoftOvershootRisk')}
            </span>
          )}
          {rule.metric === 'request' && enforcement === 'hard' && durability === 'runtime_local' && (
            <span
              className={styles.badge + ' ' + styles.badgeWarning}
              title={policyText(lang, 'enforcementHardDurabilityRuntimeLocalRestartCaveat')}
            >
              {policyText(lang, 'enforcementHardDurabilityRuntimeLocal')}
            </span>
          )}
          {rule.metric === 'request' && enforcement === 'hard' && durability === 'crash_durable' && (
            <span className={styles.badge + ' ' + styles.badgeSuccess}>
              {policyText(lang, 'enforcementHardDurabilityCrashDurable')}
            </span>
          )}
        </span>
      </div>
      <div className={styles.detailGrid}>
        <div className={styles.detailItem}>
          <span className={styles.detailLabel}>{policyText(lang, 'quotaRuleMetric')}</span>
          <span className={styles.detailValue}>{policyText(lang, governanceMetricKey(rule.metric))}</span>
        </div>
        <div className={styles.detailItem}>
          <span className={styles.detailLabel}>{policyText(lang, 'quotaRuleLimit')}</span>
          <span className={styles.detailValue}>{formatQuotaLimit(rule.metric, rule.limitValue)}</span>
        </div>
        <div className={styles.detailItem}>
          <span className={styles.detailLabel}>{policyText(lang, 'quotaRuleEnforcement')}</span>
          <span className={styles.detailValue}>{policyText(lang, governanceEnforcementKey(enforcement))}</span>
        </div>
        <div className={styles.detailItem}>
          <span className={styles.detailLabel}>{policyText(lang, 'actions')}</span>
          <span className={styles.detailValue}>
            {policyText(lang, action === 'reject' ? 'actionReject' : 'actionNotify')}
          </span>
        </div>
        <div className={styles.detailItem}>
          <span className={styles.detailLabel}>{policyText(lang, 'quotaRuleDurability')}</span>
          <span className={styles.detailValue}>
            {policyText(
              lang,
              durability === 'crash_durable'
                ? 'durabilityCrashDurable'
                : durability === 'runtime_local'
                  ? 'durabilityRuntimeLocal'
                  : 'durabilityNone'
            )}
          </span>
        </div>
        <div className={styles.detailItem}>
          <span className={styles.detailLabel}>{policyText(lang, 'quotaRuleWindow')}</span>
          <span className={styles.detailValue}>
            {formatWindowSummary(rule.window, lang)}
            {rule.window.kind === 'fixed' && rule.window.anchorAtMs
              ? ` · ${policyText(lang, 'windowAnchorAtMs')}: ${new Date(rule.window.anchorAtMs).toLocaleString(lang)}`
              : ''}
          </span>
        </div>
        <div className={styles.detailItem}>
          <span className={styles.detailLabel}>{policyText(lang, 'quotaRuleModel')}</span>
          <span className={styles.detailValue}>{rule.modelSelector ?? policyText(lang, 'none')}</span>
        </div>
      </div>
      <p className={styles.sectionHelp} data-testid={`policy-detail-rule-scope-note-${index}`}>
        {policyText(lang, 'policyRuleIndependentScopeNote')}
      </p>
    </div>
  );
}

function ModelAccessSection({
  lang,
  access,
}: {
  lang: string;
  access: ModelAccessView | undefined;
}) {
  if (!access) {
    return (
      <section className={styles.section} data-testid="policy-detail-model-access">
        <h4 className={styles.sectionTitle}>{policyText(lang, 'policyDetailModelAccess')}</h4>
        <p className={styles.sectionHelp}>{policyText(lang, 'none')}</p>
      </section>
    );
  }
  return (
    <section className={styles.section} data-testid="policy-detail-model-access">
      <h4 className={styles.sectionTitle}>{policyText(lang, 'policyDetailModelAccess')}</h4>
      <p className={styles.sectionHelp} data-testid="policy-detail-model-access-scope">
        {policyText(lang, 'policyModelAccessEntryScopeLabel')}
      </p>
      <div className={styles.badgeRow}>
        <span className={styles.badge} data-testid="policy-detail-model-access-scope-badge">
          {localizeModelScope(undefined, lang)}
        </span>
        <span className={styles.badge + ' ' + styles.badgeInfo}>
          {policyText(lang, access.mode === 'allowlist' ? 'modelAccessAllowlist' : 'modelAccessDenylist')}
        </span>
        <span className={styles.badge} data-testid="policy-detail-model-access-count">
          {access.models.length} {policyText(lang, 'modelAccessModels')}
        </span>
        {access.denyReservedPrefixes && (
          <span className={styles.badge + ' ' + styles.badgeWarning}>
            {policyText(lang, 'modelAccessDenyReserved')}
          </span>
        )}
      </div>
      {access.models.length === 0 ? (
        <span className={styles.help}>{policyText(lang, 'none')}</span>
      ) : (
        <ul className={styles.inlineList}>
          {access.models.map((model) => (
            <li key={model} className={styles.chip}>
              {model}
            </li>
          ))}
        </ul>
      )}
      {access.mode === 'allowlist' && access.models.length === 0 && (
        <p className={styles.fieldError} data-testid="policy-detail-model-access-empty-warning">
          {policyText(lang, 'policyModelAccessEmptyAllowlistWarning')}
        </p>
      )}
    </section>
  );
}

function IpAccessSection({
  lang,
  access,
}: {
  lang: string;
  access: PolicyView['ipAccess'];
}) {
  if (!access) {
    return (
      <section className={styles.section} data-testid="policy-detail-ip-access">
        <h4 className={styles.sectionTitle}>{policyText(lang, 'policyDetailIpAccess')}</h4>
        <p className={styles.sectionHelp}>{policyText(lang, 'none')}</p>
      </section>
    );
  }
  return (
    <section className={styles.section} data-testid="policy-detail-ip-access">
      <h4 className={styles.sectionTitle}>{policyText(lang, 'policyDetailIpAccess')}</h4>
      <div className={styles.badgeRow}>
        <span className={styles.badge + ' ' + styles.badgeInfo}>
          {policyText(lang, access.mode === 'allowlist' ? 'ipAccessAllowlist' : 'ipAccessDenylist')}
        </span>
      </div>
      {access.cidrs.length === 0 ? (
        <span className={styles.help}>{policyText(lang, 'none')}</span>
      ) : (
        <ul className={styles.inlineList}>
          {access.cidrs.map((cidr) => (
            <li key={cidr} className={styles.chip}>
              {cidr}
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}

function EndpointAccessSection({
  lang,
  access,
}: {
  lang: string;
  access: PolicyView['endpointAccess'];
}) {
  if (!access) {
    return (
      <section className={styles.section} data-testid="policy-detail-endpoint-access">
        <h4 className={styles.sectionTitle}>{policyText(lang, 'policyDetailEndpointAccess')}</h4>
        <p className={styles.sectionHelp}>{policyText(lang, 'none')}</p>
      </section>
    );
  }
  return (
    <section className={styles.section} data-testid="policy-detail-endpoint-access">
      <h4 className={styles.sectionTitle}>{policyText(lang, 'policyDetailEndpointAccess')}</h4>
      <div className={styles.badgeRow}>
        <span className={styles.badge + ' ' + styles.badgeInfo}>
          {policyText(
            lang,
            access.mode === 'allowlist' ? 'endpointAccessAllowlist' : 'endpointAccessDenylist'
          )}
        </span>
        {access.denyUngovernedSpecialPaths && (
          <span className={styles.badge + ' ' + styles.badgeWarning}>
            {policyText(lang, 'endpointAccessDenyUngoverned')}
          </span>
        )}
      </div>
      {(access.protocols?.length ?? 0) > 0 && (
        <ul className={styles.inlineList}>
          {(access.protocols ?? []).map((protocol) => (
            <li key={protocol} className={styles.chip}>
              {protocol}
            </li>
          ))}
        </ul>
      )}
      {(access.endpoints?.length ?? 0) > 0 && (
        <ul className={styles.inlineList}>
          {(access.endpoints ?? []).map((endpoint) => (
            <li key={endpoint} className={styles.chip}>
              {endpoint}
            </li>
          ))}
        </ul>
      )}
      {(access.protocols?.length ?? 0) === 0 && (access.endpoints?.length ?? 0) === 0 && (
        <span className={styles.help}>{policyText(lang, 'none')}</span>
      )}
    </section>
  );
}

function ScheduleAccessSection({
  lang,
  access,
}: {
  lang: string;
  access: ScheduleAccessView | undefined;
}) {
  if (!access) {
    return (
      <section className={styles.section} data-testid="policy-detail-schedule-access">
        <h4 className={styles.sectionTitle}>{policyText(lang, 'policyDetailScheduleAccess')}</h4>
        <p className={styles.sectionHelp}>{policyText(lang, 'none')}</p>
      </section>
    );
  }
  return (
    <section className={styles.section} data-testid="policy-detail-schedule-access">
      <h4 className={styles.sectionTitle}>{policyText(lang, 'policyDetailScheduleAccess')}</h4>
      <div className={styles.badgeRow}>
        <span className={styles.badge + ' ' + styles.badgeInfo}>
          {policyText(
            lang,
            access.mode === 'allowlist' ? 'scheduleAccessAllowlist' : 'scheduleAccessDenylist'
          )}
        </span>
        <span className={styles.badge} data-testid="policy-detail-schedule-timezone">
          {access.timezone}
        </span>
      </div>
      {access.windows.length === 0 ? (
        <span className={styles.help}>{policyText(lang, 'none')}</span>
      ) : (
        <ul className={styles.inlineList} data-testid="policy-detail-schedule-windows">
          {access.windows.map((window, index) => {
            const daysLabel = normalizeScheduleDays(window.days)
              .map((day) => policyText(lang, governanceWeekdayKey(day)))
              .join(', ');
            const rangeLabel = `${formatScheduleMinute(window.startMinute)}–${formatScheduleMinute(window.endMinute)}`;
            const crossMidnight = window.startMinute > window.endMinute;
            return (
              <li
                key={`${window.days.join(',')}-${window.startMinute}-${window.endMinute}-${index}`}
                className={styles.chip}
                data-testid={`policy-detail-schedule-window-${index}`}
              >
                <span>{`${daysLabel} ${rangeLabel}`}</span>
                {crossMidnight && (
                  <>
                    {' '}
                    <span
                      className={styles.badge + ' ' + styles.badgeInfo}
                      data-testid={`policy-detail-schedule-cross-midnight-${index}`}
                    >
                      {policyText(lang, 'scheduleAccessCrossMidnightBadge')}
                    </span>
                  </>
                )}
              </li>
            );
          })}
        </ul>
      )}
    </section>
  );
}

function TrafficSection({ lang, traffic }: { lang: string; traffic: TrafficView | undefined }) {
  const entries: Array<[string, number | undefined]> = [
    [policyText(lang, 'trafficRpm'), traffic?.rpm],
    [policyText(lang, 'trafficBurst'), traffic?.burst],
    [policyText(lang, 'trafficRps'), traffic?.rps],
    [policyText(lang, 'trafficRpsBurst'), traffic?.rpsBurst],
    [policyText(lang, 'trafficMaxConcurrent'), traffic?.maxConcurrent],
    [policyText(lang, 'trafficMaxWsConnections'), traffic?.maxWsConnections],
    [policyText(lang, 'trafficMaxRequestBodyBytes'), traffic?.maxRequestBodyBytes],
    [policyText(lang, 'trafficQueueMaxDepth'), traffic?.queueMaxDepth],
    [policyText(lang, 'trafficQueueTimeoutMs'), traffic?.queueTimeoutMs],
  ];
  const shown = entries.filter(([, value]) => value !== undefined && value > 0);
  const modelLimits = traffic?.modelLimits ?? [];
  return (
    <section className={styles.section} data-testid="policy-detail-traffic">
      <h4 className={styles.sectionTitle}>{policyText(lang, 'policyDetailTraffic')}</h4>
      {shown.length === 0 && modelLimits.length === 0 ? (
        <p className={styles.sectionHelp}>{policyText(lang, 'none')}</p>
      ) : (
        <>
          <div className={styles.badgeRow}>
            {shown.map(([label, value]) => (
              <span key={label} className={styles.badge + ' ' + styles.badgeInfo}>
                {`${label}: ${value}`}
              </span>
            ))}
          </div>
          {modelLimits.length > 0 && (
            <ul className={styles.inlineList}>
              {modelLimits.map((limit) => (
                <li key={limit.model} className={styles.chip}>
                  {`${limit.model}: ${[
                    limit.rpm ? `${policyText(lang, 'unitRpm')} ${limit.rpm}` : '',
                    limit.burst ? `${policyText(lang, 'unitBurst')} ${limit.burst}` : '',
                    limit.rps ? `${policyText(lang, 'unitRps')} ${limit.rps}` : '',
                    limit.rpsBurst ? `${policyText(lang, 'unitRpsBurst')} ${limit.rpsBurst}` : '',
                    limit.maxConcurrent
                      ? `${policyText(lang, 'unitConcurrency')} ${limit.maxConcurrent}`
                      : '',
                  ]
                    .filter(Boolean)
                    .join(' · ')}`}
                </li>
              ))}
            </ul>
          )}
        </>
      )}
    </section>
  );
}

function lifecycleBadgeClass(lifecycle: string): string {
  switch (lifecycle) {
    case 'active':
      return styles.badgeSuccess;
    case 'paused':
      return styles.badgeWarning;
    default:
      return styles.badgeDanger;
  }
}

function BoundKeyRow({
  lang,
  binding,
  readOnly,
  busy,
  onUnbind,
  onNavigateToKey,
}: {
  lang: string;
  binding: PolicyBindingSummaryItem;
  readOnly: boolean;
  busy: boolean;
  onUnbind: (binding: PolicyBindingSummaryItem) => void;
  onNavigateToKey?: (apiKeyId: string) => void;
}) {
  return (
    <div className={styles.ruleRow} data-testid={`policy-binding-row-${binding.apiKeyId}`}>
      <div className={styles.ruleRowHeader}>
        <button
          type="button"
          className={styles.tab}
          data-testid={`policy-binding-jump-${binding.apiKeyId}`}
          onClick={() => onNavigateToKey?.(binding.apiKeyId)}
          disabled={!onNavigateToKey}
        >
          {binding.keyName || binding.apiKeyId}
        </button>
        <span className={styles.badgeRow}>
          <span
            className={styles.badge + ' ' + lifecycleBadgeClass(binding.lifecycle)}
            data-testid={`policy-binding-lifecycle-${binding.apiKeyId}`}
          >
            {policyText(lang, governanceLifecycleKey(binding.lifecycle))}
          </span>
          {binding.paused && binding.lifecycle !== 'paused' && (
            <span className={styles.badge + ' ' + styles.badgeWarning}>
              {policyText(lang, 'paused')}
            </span>
          )}
        </span>
      </div>
      <div className={styles.detailGrid}>
        <div className={styles.detailItem}>
          <span className={styles.detailLabel}>{policyText(lang, 'maskedKey')}</span>
          <span className={styles.detailValue + ' ' + styles.mono}>
            {binding.maskedPreview ?? policyText(lang, 'unknown')}
          </span>
        </div>
        <div className={styles.detailItem}>
          <span className={styles.detailLabel}>{policyText(lang, 'bindingRevision')}</span>
          <span
            className={styles.detailValue}
            data-testid={`policy-binding-revision-${binding.apiKeyId}`}
          >
            {binding.bindingRevision}
          </span>
        </div>
        <div className={styles.detailItem}>
          <span className={styles.detailLabel}>{policyText(lang, 'enabled')}</span>
          <span className={styles.detailValue}>
            {binding.enabled ? policyText(lang, 'yes') : policyText(lang, 'no')}
          </span>
        </div>
      </div>
      <div className={styles.cellActions}>
        {onNavigateToKey && (
          <Button
            variant="ghost"
            size="xs"
            type="button"
            data-testid={`policy-binding-open-${binding.apiKeyId}`}
            onClick={() => onNavigateToKey(binding.apiKeyId)}
          >
            {policyText(lang, 'view')}
          </Button>
        )}
        <Button
          variant="danger"
          size="xs"
          type="button"
          disabled={readOnly || busy}
          data-testid={`policy-binding-unbind-${binding.apiKeyId}`}
          onClick={() => onUnbind(binding)}
        >
          {policyText(lang, 'bindingUnbind')}
        </Button>
      </div>
    </div>
  );
}

export function PolicyDetailDrawer(props: PolicyDetailDrawerProps) {
  const {
    api,
    lang,
    policy,
    readOnly,
    initialTab,
    onClose,
    onEdit,
    onCopy,
    onDelete,
    onNavigateToKey,
    onChanged,
  } = props;

  const [tab, setTab] = useState<DetailTab>(initialTab ?? 'rules');
  const [bindings, setBindings] = useState<PolicyBindingSummaryItem[] | null>(null);
  const [bindingsLoading, setBindingsLoading] = useState(false);
  const [bindingsError, setBindingsError] = useState<string | null>(null);
  const [unbindBusyId, setUnbindBusyId] = useState<string | null>(null);
  const [unbindError, setUnbindError] = useState<string | null>(null);
  const loadTokenRef = useRef(0);
  const titleId = useId();

  const loadBindings = useCallback(async () => {
    const token = loadTokenRef.current + 1;
    loadTokenRef.current = token;
    setBindingsLoading(true);
    setBindingsError(null);
    try {
      const response = await api.listPolicyBindings(policy.id);
      if (loadTokenRef.current !== token) return;
      setBindings(response.bindings);
    } catch (err) {
      if (loadTokenRef.current !== token) return;
      setBindingsError(formatGovernanceError(err, lang));
    } finally {
      if (loadTokenRef.current === token) setBindingsLoading(false);
    }
  }, [api, policy.id, lang]);

  useEffect(() => {
    setTab(initialTab ?? 'rules');
  }, [initialTab, policy.id]);

  useEffect(() => {
    if (tab !== 'boundKeys') return;
    void loadBindings();
    return () => {
      loadTokenRef.current += 1;
    };
  }, [tab, loadBindings]);

  const handleUnbind = async (binding: PolicyBindingSummaryItem) => {
    if (readOnly || unbindBusyId) return;
    setUnbindBusyId(binding.apiKeyId);
    setUnbindError(null);
    try {
      await api.unbindKeyPolicy(binding.apiKeyId, {
        expectedBindingRevision: binding.bindingRevision,
        expectedPolicyId: policy.id,
      });
      setBindings((prev) =>
        prev ? prev.filter((item) => item.apiKeyId !== binding.apiKeyId) : prev
      );
      onChanged?.();
    } catch (err) {
      if (err instanceof PublicApiError && err.code === 'governance_revision_conflict') {
        setUnbindError(policyText(lang, 'bindingStaleRevision'));
      } else {
        setUnbindError(formatGovernanceError(err, lang));
      }
    } finally {
      setUnbindBusyId(null);
    }
  };

  const mix = useMemo(() => policyEnforcementMix(policy), [policy]);
  const mixed = mix.length > 1;

  const tabItems = useMemo(
    () => [
      {
        id: 'rules' as const,
        label: policyText(lang, 'policyDetailRules'),
        testId: 'policy-detail-tab-rules',
      },
      {
        id: 'boundKeys' as const,
        label: policyText(lang, 'policyDetailBindings'),
        testId: 'policy-detail-tab-boundKeys',
      },
    ],
    [lang]
  );

  const footer = (
    <>
      <Button
        variant="danger"
        onClick={() => onDelete(policy)}
        disabled={readOnly}
        data-testid="policy-detail-delete"
      >
        {policyText(lang, 'delete')}
      </Button>
      <Button
        variant="secondary"
        onClick={() => onCopy(policy)}
        disabled={readOnly}
        data-testid="policy-detail-copy"
      >
        {policyText(lang, 'copy')}
      </Button>
      <Button
        variant="primary"
        onClick={() => onEdit(policy)}
        disabled={readOnly}
        data-testid="policy-detail-edit"
      >
        {policyText(lang, 'edit')}
      </Button>
    </>
  );

  return (
    <Drawer
      open
      title={<span id={titleId}>{policyText(lang, 'policyDetailTitle')}</span>}
      onClose={onClose}
      width={640}
      footer={footer}
    >
      <div data-testid="policy-detail-drawer">
        <div className={styles.detailGrid} data-testid="policy-detail-summary">
          <div className={styles.detailItem}>
            <span className={styles.detailLabel}>{policyText(lang, 'policyName')}</span>
            <span className={styles.detailValue}>{policy.name}</span>
          </div>
          <div className={styles.detailItem}>
            <span className={styles.detailLabel}>{policyText(lang, 'state')}</span>
            <span className={styles.detailValue}>
              <span
                className={
                  styles.badge +
                  ' ' +
                  (policy.state === 'active' ? styles.badgeSuccess : styles.badgeWarning)
                }
              >
                {policyText(lang, policy.state === 'active' ? 'active' : 'disabled')}
              </span>
            </span>
          </div>
          <div className={styles.detailItem}>
            <span className={styles.detailLabel}>{policyText(lang, 'revision')}</span>
            <span className={styles.detailValue}>{policy.revision}</span>
          </div>
          <div className={styles.detailItem}>
            <span className={styles.detailLabel}>{policyText(lang, 'boundKeys')}</span>
            <span className={styles.detailValue} data-testid="policy-detail-bound-count">
              {policy.boundKeyCount}
            </span>
          </div>
          <div className={styles.detailItem}>
            <span className={styles.detailLabel}>{policyText(lang, 'quotaRuleEnforcement')}</span>
            <span className={styles.detailValue} data-testid="policy-detail-enforcement">
              <span className={styles.badgeRow}>
                {mix.map((item) => (
                  <span
                    key={item}
                    className={
                      styles.badge +
                      ' ' +
                      (item === 'hard'
                        ? styles.badgeDanger
                        : item === 'soft'
                          ? styles.badgeWarning
                          : styles.badgeInfo)
                    }
                  >
                    {policyText(lang, governanceEnforcementKey(item))}
                  </span>
                ))}
                {mixed && (
                  <span className={styles.badge} data-testid="policy-detail-mixed-mode">
                    {policyText(lang, 'policyMixedEnforcement')}
                  </span>
                )}
              </span>
            </span>
          </div>
        </div>

        {policy.state === 'disabled' && (
          <div className={styles.banner + ' ' + styles.bannerWarning}>
            <p className={styles.bannerText}>{policyText(lang, 'policyStateDisabledNote')}</p>
          </div>
        )}

        <div className={styles.tabList}>
          <SegmentedTabs
            items={tabItems}
            activeTab={tab}
            ariaLabel={policyText(lang, 'policyDetailTitle')}
            onChange={(next) => setTab(next)}
          />
        </div>

        {tab === 'rules' && (
          <div data-testid="policy-detail-rules-tab">
            <section className={styles.section}>
              <h4 className={styles.sectionTitle}>{policyText(lang, 'policyDetailRules')}</h4>
              <p className={styles.sectionHelp} data-testid="policy-detail-independent-accounting">
                {policyText(lang, 'policyRuleIndependentScopeNote')}
              </p>
              {policy.rules.length === 0 ? (
                <p className={styles.sectionHelp}>{policyText(lang, 'noRules')}</p>
              ) : (
                <div>
                  {policy.rules.map((rule, index) => (
                    <RuleSection
                      key={rule.id ?? `rule-${index}`}
                      lang={lang}
                      rule={rule}
                      index={index}
                    />
                  ))}
                </div>
              )}
            </section>
            <ModelAccessSection lang={lang} access={policy.modelAccess} />
            <IpAccessSection lang={lang} access={policy.ipAccess} />
            <EndpointAccessSection lang={lang} access={policy.endpointAccess} />
            <ScheduleAccessSection lang={lang} access={policy.scheduleAccess} />
            <TrafficSection lang={lang} traffic={policy.traffic} />
          </div>
        )}

        {tab === 'boundKeys' && (
          <div data-testid="policy-detail-bound-keys-tab">
            <section className={styles.section}>
              <h4 className={styles.sectionTitle}>{policyText(lang, 'policyDetailBindings')}</h4>
              {bindingsLoading && bindings === null && (
                <div className={styles.loadingRow} data-testid="policy-bindings-loading">
                  <span className={styles.spinner} aria-hidden="true" />
                  <span>{policyText(lang, 'loadingBindings')}</span>
                </div>
              )}
              {bindingsError && (
                <div
                  className={styles.banner + ' ' + styles.bannerDanger}
                  role="alert"
                  data-testid="policy-bindings-error"
                >
                  <div>
                    <p className={styles.bannerText}>{bindingsError}</p>
                    <div className={styles.bannerActions}>
                      <Button
                        variant="secondary"
                        size="sm"
                        onClick={() => void loadBindings()}
                      >
                        {policyText(lang, 'retry')}
                      </Button>
                    </div>
                  </div>
                </div>
              )}
              {unbindError && (
                <div
                  className={styles.banner + ' ' + styles.bannerDanger}
                  role="alert"
                  data-testid="policy-unbind-error"
                >
                  <div>
                    <p className={styles.bannerText}>{unbindError}</p>
                  </div>
                </div>
              )}
              {bindings !== null && bindings.length === 0 && (
                <p className={styles.sectionHelp} data-testid="policy-bindings-empty">
                  {policyText(lang, 'emptyBindings')}
                </p>
              )}
              {bindings !== null && bindings.length > 0 && (
                <div>
                  {bindings.map((binding) => (
                    <BoundKeyRow
                      key={binding.apiKeyId}
                      lang={lang}
                      binding={binding}
                      readOnly={readOnly}
                      busy={unbindBusyId === binding.apiKeyId}
                      onUnbind={(item) => void handleUnbind(item)}
                      onNavigateToKey={onNavigateToKey}
                    />
                  ))}
                </div>
              )}
            </section>
          </div>
        )}
      </div>
    </Drawer>
  );
}
