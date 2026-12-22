// Stage 5A key governance panel. Renders as the `governance` tab inside the
// existing Full Web key drawer: lifecycle actions, policy binding and the
// read-only effective-policy diagnostics all live here, never inside a second
// stacked drawer.
import { useCallback, useEffect, useId, useRef, useState, type ReactNode } from 'react';
import { Button } from '../../components/ui/Button';
import { Modal } from '@/components/ui/Modal';
import {
  governanceCoverageHelpKey,
  governanceCoverageKey,
  governanceEnforcementKey,
  governanceLifecycleKey,
  governanceMetricKey,
  governanceText as g,
  governanceWatermarkHelpKey,
  governanceWatermarkKey,
  governanceWeekdayKey,
} from '../../i18n/governanceWorkspace';
import {
  formatGovernanceError,
  type BindKeyPolicyRequest,
  type DecisionSummaryView,
  type EffectivePoolView,
  type EffectivePolicyView,
  type EffectiveQuotaRule,
  type EffectiveSoftHold,
  type GovernanceCapabilityState,
  type GovernanceApi,
  type PolicyView,
  type TrafficView,
  type UsageWatermarkView,
} from '../governanceApi';
import type { GovernanceTextKey } from '../../i18n/governanceWorkspace';
import { PublicApiError } from '../publicApi';
import {
  formatQuotaLimit,
  formatWindowSummary,
  localizeCoverageReason,
  localizeModelScope,
  localizeWatermarkReason,
} from './governanceFormat';
import { formatScheduleMinute, normalizeScheduleDays } from './governanceNumeric';
import styles from './governance.module.scss';
export interface KeyGovernancePanelProps {
  api: GovernanceApi;
  keyRecord: {
    id: string;
    name: string;
    maskedPreview: string;
    paused?: boolean;
    expiresAtMs?: number;
    policyId?: string;
    policyName?: string;
    lifecycle?: string;
  };
  lang: string;
  capability: GovernanceCapabilityState;
  active?: boolean;
  refreshToken?: number;
  onKeyUpdated?: () => void;
  onNavigateToPolicies?: () => void;
}

type ModalKind = 'pause' | 'resume' | 'expiry' | 'bind' | 'unbind' | null;

interface BindingMutationIntent {
  readonly kind: 'bind' | 'unbind';
  readonly keyId: string;
  readonly expectedBindingRevision: number;
  readonly expectedPolicyId?: string;
  readonly expectedPolicyName?: string;
}

// The panel accepts the shared capability state, narrowed by callers to the
// states a key drawer actually renders. `loading`, `incomplete` and `error`
// still render a bounded notice so the drawer never shows a blank tab.
function formatMs(lang: string, value: number | undefined): string {
  if (value === undefined || !Number.isFinite(value) || value <= 0) return '—';
  return new Date(value).toLocaleString(lang, {
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
  });
}

function formatInputValue(value: number | undefined): string {
  if (value === undefined || !Number.isFinite(value) || value <= 0) return '';
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return '';
  const pad = (n: number) => String(n).padStart(2, '0');
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}T${pad(
    date.getHours()
  )}:${pad(date.getMinutes())}`;
}

function parseLocalInput(raw: string): number | null {
  const trimmed = raw.trim();
  if (!trimmed) return null;
  const parsed = new Date(trimmed).getTime();
  if (!Number.isFinite(parsed) || parsed <= 0) return null;
  return parsed;
}

function watermarkTone(state: string): 'success' | 'warning' | 'danger' | 'info' | 'neutral' {
  switch (state) {
    case 'current':
      return 'success';
    case 'lagging':
    case 'warming':
      return 'warning';
    case 'disconnected':
    case 'gap':
      return 'danger';
    default:
      return 'neutral';
  }
}

function coverageTone(status: string): 'success' | 'warning' | 'danger' | 'neutral' {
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

function enforcementStatusTone(status: string): 'success' | 'warning' | 'danger' | 'neutral' {
  switch (status) {
    case 'disabled':
      return 'warning';
    case 'unsupported':
      return 'danger';
    case 'pending':
    case 'unset':
      return 'warning';
    default:
      return 'neutral';
  }
}

function badgeClass(tone: 'success' | 'warning' | 'danger' | 'info' | 'neutral'): string {
  switch (tone) {
    case 'success':
      return `${styles.badge} ${styles.badgeSuccess}`;
    case 'warning':
      return `${styles.badge} ${styles.badgeWarning}`;
    case 'danger':
      return `${styles.badge} ${styles.badgeDanger}`;
    case 'info':
      return `${styles.badge} ${styles.badgeInfo}`;
    default:
      return styles.badge;
  }
}

function Banner({
  tone,
  title,
  children,
  actions,
  testId,
}: {
  tone: 'info' | 'warning' | 'danger' | 'success';
  title?: ReactNode;
  children?: ReactNode;
  actions?: ReactNode;
  testId?: string;
}) {
  const toneClass =
    tone === 'info'
      ? styles.bannerInfo
      : tone === 'warning'
        ? styles.bannerWarning
        : tone === 'success'
          ? styles.bannerSuccess
          : styles.bannerDanger;
  return (
    <div className={`${styles.banner} ${toneClass}`} role={tone === 'danger' ? 'alert' : 'status'} data-testid={testId}>
      <div className={styles.bannerBody}>
        {title ? <p className={styles.bannerTitle}>{title}</p> : null}
        {children ? <div className={styles.bannerText}>{children}</div> : null}
        {actions ? <div className={styles.bannerActions}>{actions}</div> : null}
      </div>
    </div>
  );
}

function Badge({
  tone,
  children,
  title,
  testId,
  dataEligibility,
  dataEnforcementStatus,
}: {
  tone: 'success' | 'warning' | 'danger' | 'info' | 'neutral';
  children: ReactNode;
  title?: string;
  testId?: string;
  dataEligibility?: 'eligible' | 'ineligible';
  dataEnforcementStatus?: string;
}) {
  return (
    <span
      className={badgeClass(tone)}
      title={title}
      data-testid={testId}
      data-tone={tone}
      data-eligibility={dataEligibility}
      data-enforcement-status={dataEnforcementStatus}
    >
      {children}
    </span>
  );
}

/** RuleGuaranteeBadges renders one concise enforcement + durability badge. */
function RuleGuaranteeBadges({
  lang,
  rule,
  testId,
}: {
  lang: string;
  rule: EffectiveQuotaRule;
  testId?: string;
}) {
  if (rule.enforcement === 'hard') {
    const durable = rule.durability === 'crash_durable';
    return (
      <span className={styles.badgeRow} data-testid={testId}>
        <Badge
          tone={durable ? 'success' : 'warning'}
          title={
            durable
              ? g(lang, 'enforcementHardDurabilityCrashDurableHelp')
              : g(lang, 'enforcementHardDurabilityRuntimeLocalHelp')
          }
        >
          {durable
            ? g(lang, 'enforcementHardDurabilityCrashDurable')
            : g(lang, 'enforcementHardDurabilityRuntimeLocal')}
        </Badge>
      </span>
    );
  }
  if (rule.enforcement === 'soft') {
    return (
      <span className={styles.badgeRow} data-testid={testId}>
        <Badge tone="warning" title={g(lang, 'enforcementSoftHelp')}>
          {g(lang, 'enforcementSoft')}
        </Badge>
        {rule.softOvershootRisk && (
          <Badge
            tone="warning"
            title={g(lang, 'enforcementSoftOvershootRiskHelp')}
            testId={testId ? `${testId}-overshoot` : undefined}
          >
            {g(lang, 'enforcementSoftOvershootRisk')}
          </Badge>
        )}
      </span>
    );
  }
  return (
    <span className={styles.badgeRow} data-testid={testId}>
      <Badge
        tone={rule.enforcement === 'observed' ? 'info' : 'neutral'}
        title={g(
          lang,
          rule.enforcement === 'observed' ? 'enforcementObservedHelp' : 'enforcementUnknown'
        )}
      >
        {g(lang, governanceEnforcementKey(rule.enforcement))}
      </Badge>
    </span>
  );
}

function usedAvailable(rule: EffectiveQuotaRule): boolean {
  return (
    rule.coverageStatus === 'complete' &&
    rule.used !== undefined &&
    rule.used !== null &&
    Number.isFinite(rule.used)
  );
}

function renderRuleResetValue(lang: string, rule: EffectiveQuotaRule, index: number) {
  if (rule.window.kind === 'lifetime') {
    return (
      <div
        className={styles.detailValue}
        data-testid={`gov-rule-reset-${index}`}
        data-reset-kind="lifetime"
      >
        {g(lang, 'resetLifetime')}
      </div>
    );
  }
  if (
    (rule.enforcement === 'hard' && rule.window.kind === 'first_use') ||
    rule.firstUseAnchorAuthority === 'execution_anchor_unavailable'
  ) {
    return (
      <div
        className={styles.detailValue}
        data-testid={`gov-rule-reset-${index}`}
        data-reset-kind="execution_anchor_unavailable"
      >
        <div>{g(lang, 'resetExecutionAnchorUnavailable')}</div>
        {rule.observedFirstUseAnchorMs !== undefined && rule.observedFirstUseAnchorMs > 0 ? (
          <span className={styles.help} data-testid={`gov-rule-observed-anchor-${index}`}>
            {g(lang, 'resetObservedAnchorReference', {
              time: formatMs(lang, rule.observedFirstUseAnchorMs),
            })}
          </span>
        ) : null}
      </div>
    );
  }
  if (rule.nextResetAtMs !== undefined && rule.nextResetAtMs > 0) {
    return (
      <div
        className={styles.detailValue}
        data-testid={`gov-rule-reset-${index}`}
        data-reset-kind="authoritative"
      >
        <div>{formatMs(lang, rule.nextResetAtMs)}</div>
        {rule.window.kind === 'first_use' && rule.firstUseAnchorAuthority === 'observed_usage' ? (
          <span className={styles.help} data-testid={`gov-rule-observed-anchor-${index}`}>
            {g(lang, 'resetObservedUsageAnchor')}
          </span>
        ) : null}
      </div>
    );
  }
  if (
    rule.window.kind === 'first_use' &&
    rule.enforcement !== 'hard' &&
    rule.coverageStatus === 'complete' &&
    !(rule.observedFirstUseAnchorMs !== undefined && rule.observedFirstUseAnchorMs > 0) &&
    !(rule.firstUseAnchorMs !== undefined && rule.firstUseAnchorMs > 0)
  ) {
    return (
      <div
        className={styles.detailValue}
        data-testid={`gov-rule-reset-${index}`}
        data-reset-kind="awaiting_first_use"
      >
        {g(lang, 'resetAwaitingFirstUse')}
      </div>
    );
  }
  if (rule.window.kind === 'first_use') {
    return (
      <div
        className={styles.detailValue}
        data-testid={`gov-rule-reset-${index}`}
        data-reset-kind="unknown"
      >
        <div>{g(lang, 'unknown')}</div>
        {rule.observedFirstUseAnchorMs !== undefined && rule.observedFirstUseAnchorMs > 0 ? (
          <span className={styles.help} data-testid={`gov-rule-observed-anchor-${index}`}>
            {g(lang, 'resetObservedAnchorReference', {
              time: formatMs(lang, rule.observedFirstUseAnchorMs),
            })}
          </span>
        ) : null}
      </div>
    );
  }
  return (
    <div
      className={styles.detailValue}
      data-testid={`gov-rule-reset-${index}`}
      data-reset-kind="none"
    >
      {g(lang, 'none')}
    </div>
  );
}

function RuleQuotaTable({ lang, rules }: { lang: string; rules: EffectiveQuotaRule[] }) {
  if (rules.length === 0) {
    return (
      <p className={styles.sectionHelp} data-testid="gov-effective-rules-empty">
        {g(lang, 'noRules')}
      </p>
    );
  }
  return (
    <div className={styles.effectiveRuleList} data-testid="gov-effective-rules-table">
      {rules.map((rule, index) => {
        const known = usedAvailable(rule);
        const usedText =
          known && rule.used !== undefined
            ? formatQuotaLimit(rule.metric, rule.used)
            : g(lang, 'unknown');
        const limitText = formatQuotaLimit(rule.metric, rule.limitValue);
        const remainingText =
          known && rule.remaining !== undefined
            ? formatQuotaLimit(rule.metric, rule.remaining)
            : g(lang, 'unknown');
        const coverageReasonText = localizeCoverageReason(rule.coverageReason, lang);
        return (
          <div
            key={rule.ruleId ?? `rule-${index}`}
            className={styles.effectiveRuleCard}
            data-testid={`gov-effective-rule-${index}`}
          >
            <div className={styles.effectiveRuleHeader}>
              <div className={styles.actionGroup}>
                <span className={styles.effectiveRuleTitle}>
                  {g(lang, governanceMetricKey(rule.metric))}
                </span>
                {rule.modelSelector ? (
                  <span className={styles.chip}>{rule.modelSelector}</span>
                ) : null}
              </div>
              <RuleGuaranteeBadges
                lang={lang}
                rule={rule}
                testId={`gov-rule-guarantee-${index}`}
              />
            </div>

            <div className={styles.effectiveRuleMetrics}>
              <div className={styles.effectiveRuleMetricBox}>
                <span className={styles.detailLabel}>{g(lang, 'effectiveRuleUsed')}</span>
                <span
                  className={`${styles.detailValue} ${styles.numeric}`}
                  data-testid={`gov-rule-used-${index}`}
                >
                  {usedText}
                </span>
              </div>
              <div className={styles.effectiveRuleMetricBox}>
                <span className={styles.detailLabel}>{g(lang, 'limitValue')}</span>
                <span className={`${styles.detailValue} ${styles.numeric}`}>{limitText}</span>
              </div>
              <div className={styles.effectiveRuleMetricBox}>
                <span className={styles.detailLabel}>{g(lang, 'effectiveRuleRemaining')}</span>
                <span
                  className={`${styles.detailValue} ${styles.numeric}`}
                  data-testid={`gov-rule-remaining-${index}`}
                >
                  {remainingText}
                </span>
              </div>
            </div>

            <div className={styles.effectiveRuleMeta}>
              <div className={styles.field}>
                <span className={styles.detailLabel}>{g(lang, 'windowKind')}</span>
                <div className={styles.detailValue}>
                  {formatWindowSummary(rule.window, lang)}
                </div>
              </div>
              <div className={styles.field}>
                <span className={styles.detailLabel}>{g(lang, 'coverageComplete')}</span>
                <div className={styles.badgeRow}>
                  <Badge
                    tone={coverageTone(rule.coverageStatus)}
                    title={g(lang, governanceCoverageHelpKey(rule.coverageStatus))}
                    testId={`gov-rule-coverage-${index}`}
                  >
                    {g(lang, governanceCoverageKey(rule.coverageStatus))}
                  </Badge>
                  {coverageReasonText ? (
                    <span className={styles.help}>{coverageReasonText}</span>
                  ) : null}
                </div>
              </div>
              <div className={`${styles.field} ${styles.fieldWide}`}>
                <span className={styles.detailLabel}>{g(lang, 'effectiveRuleNextReset')}</span>
                {renderRuleResetValue(lang, rule, index)}
              </div>
            </div>

            {rule.enforcement === 'hard' && rule.durability !== 'crash_durable' && (
              <p
                className={styles.help}
                data-testid={`gov-rule-guarantee-${index}-caveat`}
              >
                {g(lang, 'enforcementHardDurabilityRuntimeLocalRestartCaveat')}
              </p>
            )}
            {rule.enforcement === 'soft' && rule.softOvershootRisk && (
              <p className={styles.help}>{g(lang, 'enforcementSoftOvershootRiskHelp')}</p>
            )}
          </div>
        );
      })}
    </div>
  );
}

function SoftHoldsList({ lang, holds }: { lang: string; holds: EffectiveSoftHold[] }) {
  if (holds.length === 0) {
    return (
      <p className={styles.sectionHelp} data-testid="gov-soft-holds-empty">
        {g(lang, 'effectiveNoSoftHolds')}
      </p>
    );
  }
  return (
    <ul className={styles.inlineList} data-testid="gov-soft-holds-list">
      {holds.map((hold, index) => (
        <li key={`${hold.ruleId ?? index}-${hold.metric}`} className={styles.ruleRow}>
          <div className={styles.ruleRowHeader}>
            <span className={styles.ruleRowTitle}>
              {g(lang, governanceMetricKey(hold.metric))}
              {hold.modelSelector ? ` · ${hold.modelSelector}` : ''}
            </span>
            <Badge tone="warning">{hold.state === 'coverage_blocked' ? g(lang, 'softHoldStateCoverageBlocked') : g(lang, 'softHoldStateBlocked')}</Badge>
          </div>
          <div className={styles.badgeRow}>
            <span>
              {g(lang, 'effectiveRuleUsed')}: {formatQuotaLimit(hold.metric, hold.used)} /{' '}
              {formatQuotaLimit(hold.metric, hold.limit)}
            </span>
            {hold.resumesAtMs > 0 && (
              <span>
                {g(lang, 'softHoldResumesAt')}: {formatMs(lang, hold.resumesAtMs)}
              </span>
            )}
            {hold.softOvershootRisk && (
              <Badge tone="warning" title={g(lang, 'enforcementSoftOvershootRiskHelp')}>
                {g(lang, 'enforcementSoftOvershootRisk')}
              </Badge>
            )}
            {hold.reason ? (
              <span className={styles.help}>{localizeCoverageReason(hold.reason, lang)}</span>
            ) : null}
          </div>
        </li>
      ))}
    </ul>
  );
}

function SharedPoolsList({ lang, pools }: { lang: string; pools: EffectivePoolView[] }) {
  if (pools.length === 0) {
    return (
      <p className={styles.sectionHelp} data-testid="gov-shared-pools-empty">
        {g(lang, 'emptyPools')}
      </p>
    );
  }
  return (
    <div className={styles.section} data-testid="gov-shared-pools">
      {pools.map((pool) => (
        <div key={pool.poolId} className={styles.ruleRow}>
          <div className={styles.ruleRowHeader}>
            <span className={styles.ruleRowTitle}>{pool.name}</span>
            <span className={styles.badgeRow}>
              <Badge tone={pool.state === 'active' ? 'success' : 'neutral'}>
                {pool.state === 'active' ? g(lang, 'active') : g(lang, 'disabled')}
              </Badge>
              <Badge tone="info">{g(lang, 'revisionShort', { revision: pool.revision })}</Badge>
            </span>
          </div>
          <RuleQuotaTable lang={lang} rules={pool.quotaRules} />
          {pool.softHolds && pool.softHolds.length > 0 && (
            <SoftHoldsList lang={lang} holds={pool.softHolds} />
          )}
        </div>
      ))}
    </div>
  );
}

function AccessSummary({ lang, effective }: { lang: string; effective: EffectivePolicyView }) {
  const { modelAccess, ipAccess, endpointAccess, scheduleAccess, traffic } = effective;
  return (
    <div className={styles.section} data-testid="gov-access-summary">
      <h4 className={styles.sectionTitle}>{g(lang, 'effectiveModelAccess')}</h4>
      {modelAccess ? (
        <div className={styles.detailItem} data-testid="gov-model-access">
          <span className={styles.detailLabel}>
            {modelAccess.mode === 'allowlist'
              ? g(lang, 'modelAccessAllowlist')
              : g(lang, 'modelAccessDenylist')}
            {modelAccess.scope ? ` · ${localizeModelScope(modelAccess.scope, lang)}` : ''}
          </span>
          <div className={styles.badgeRow}>
            {modelAccess.models.length === 0 ? (
              <span className={styles.help}>{g(lang, 'none')}</span>
            ) : (
              modelAccess.models.map((model) => (
                <span key={model} className={styles.chip}>
                  {model}
                </span>
              ))
            )}
          </div>
        </div>
      ) : (
        <p className={styles.sectionHelp}>{g(lang, 'none')}</p>
      )}
      <h4 className={styles.sectionTitle}>{g(lang, 'effectiveIpAccess')}</h4>
      {ipAccess ? (
        <div className={styles.detailItem} data-testid="gov-ip-access">
          <span className={styles.detailLabel}>
            {ipAccess.mode === 'allowlist'
              ? g(lang, 'ipAccessAllowlist')
              : g(lang, 'ipAccessDenylist')}
          </span>
          <div className={styles.badgeRow}>
            {ipAccess.cidrs.length === 0 ? (
              <span className={styles.help}>{g(lang, 'none')}</span>
            ) : (
              ipAccess.cidrs.map((cidr) => (
                <span key={cidr} className={styles.chip}>
                  {cidr}
                </span>
              ))
            )}
          </div>
        </div>
      ) : (
        <p className={styles.sectionHelp}>{g(lang, 'none')}</p>
      )}
      <h4 className={styles.sectionTitle}>{g(lang, 'effectiveEndpointAccess')}</h4>
      {endpointAccess ? (
        <div className={styles.detailItem} data-testid="gov-endpoint-access">
          <span className={styles.detailLabel}>
            {endpointAccess.mode === 'allowlist'
              ? g(lang, 'endpointAccessAllowlist')
              : g(lang, 'endpointAccessDenylist')}
          </span>
          <div className={styles.badgeRow}>
            {(endpointAccess.protocols ?? []).map((proto) => (
              <span key={proto} className={styles.chip}>
                {proto}
              </span>
            ))}
            {(endpointAccess.endpoints ?? []).map((endpoint) => (
              <span key={endpoint} className={styles.chip}>
                {endpoint}
              </span>
            ))}
          </div>
        </div>
      ) : (
        <p className={styles.sectionHelp}>{g(lang, 'none')}</p>
      )}
      <h4 className={styles.sectionTitle}>{g(lang, 'effectiveScheduleAccess')}</h4>
      {scheduleAccess ? (
        <div className={styles.detailItem} data-testid="gov-schedule-access">
          <span className={styles.detailLabel}>
            {scheduleAccess.mode === 'allowlist'
              ? g(lang, 'scheduleAccessAllowlist')
              : g(lang, 'scheduleAccessDenylist')}
            {` · ${scheduleAccess.timezone}`}
          </span>
          <div className={styles.badgeRow}>
            {scheduleAccess.windows.length === 0 ? (
              <span className={styles.help}>{g(lang, 'none')}</span>
            ) : (
              scheduleAccess.windows.map((window, index) => {
                const daysLabel = normalizeScheduleDays(window.days)
                  .map((day) => g(lang, governanceWeekdayKey(day)))
                  .join(', ');
                const rangeLabel = `${formatScheduleMinute(window.startMinute)}–${formatScheduleMinute(window.endMinute)}`;
                const crossMidnight = window.startMinute > window.endMinute;
                return (
                  <span
                    key={`${window.days.join(',')}-${window.startMinute}-${window.endMinute}-${index}`}
                    className={styles.chip}
                    data-testid={`gov-schedule-window-${index}`}
                  >
                    {`${daysLabel} ${rangeLabel}`}
                    {crossMidnight && (
                      <>
                        {' '}
                        <Badge
                          tone="info"
                          testId={`gov-schedule-cross-midnight-${index}`}
                        >
                          {g(lang, 'scheduleAccessCrossMidnightBadge')}
                        </Badge>
                      </>
                    )}
                  </span>
                );
              })
            )}
          </div>
        </div>
      ) : (
        <p className={styles.sectionHelp}>{g(lang, 'none')}</p>
      )}
      <h4 className={styles.sectionTitle}>{g(lang, 'policyFormTraffic')}</h4>
      {traffic ? <TrafficSummary lang={lang} traffic={traffic} /> : <p className={styles.sectionHelp}>{g(lang, 'none')}</p>}
    </div>
  );
}

function TrafficSummary({ lang, traffic }: { lang: string; traffic: TrafficView }) {
  const entries: Array<[string, number | undefined]> = [
    [g(lang, 'trafficRpm'), traffic.rpm],
    [g(lang, 'trafficBurst'), traffic.burst],
    [g(lang, 'trafficRps'), traffic.rps],
    [g(lang, 'trafficRpsBurst'), traffic.rpsBurst],
    [g(lang, 'trafficMaxConcurrent'), traffic.maxConcurrent],
    [g(lang, 'trafficMaxWsConnections'), traffic.maxWsConnections],
    [g(lang, 'trafficMaxRequestBodyBytes'), traffic.maxRequestBodyBytes],
    [g(lang, 'trafficQueueMaxDepth'), traffic.queueMaxDepth],
    [g(lang, 'trafficQueueTimeoutMs'), traffic.queueTimeoutMs],
  ];
  const shown = entries.filter(([, value]) => value !== undefined && value > 0);
  const modelLimits = traffic.modelLimits ?? [];
  if (shown.length === 0 && modelLimits.length === 0) {
    return <p className={styles.sectionHelp}>{g(lang, 'none')}</p>;
  }
  return (
    <div className={styles.badgeRow} data-testid="gov-traffic-summary">
      {shown.map(([label, value]) => (
        <Badge key={label} tone="info">{`${label}: ${value}`}</Badge>
      ))}
      {modelLimits.map((limit) => (
        <Badge key={`model-${limit.model}`} tone="info">
          {`${limit.model}: ${[
            limit.rpm ? `${g(lang, 'unitRpm')} ${limit.rpm}` : '',
            limit.burst ? `${g(lang, 'unitBurst')} ${limit.burst}` : '',
            limit.rps ? `${g(lang, 'unitRps')} ${limit.rps}` : '',
            limit.rpsBurst ? `${g(lang, 'unitRpsBurst')} ${limit.rpsBurst}` : '',
            limit.maxConcurrent ? `${g(lang, 'unitConcurrency')} ${limit.maxConcurrent}` : '',
          ]
            .filter(Boolean)
            .join(' · ')}`}
        </Badge>
      ))}
    </div>
  );
}

function RecentDecisionsTable({ lang, decisions }: { lang: string; decisions: DecisionSummaryView[] }) {
  if (decisions.length === 0) {
    return (
      <p className={styles.sectionHelp} data-testid="gov-decisions-empty">
        {g(lang, 'effectiveNoDecisions')}
      </p>
    );
  }
  return (
    <div className={styles.tableWrap}>
      <table className={styles.table} data-testid="gov-decisions-table">
        <thead>
          <tr>
            <th>{g(lang, 'decisionMetric')}</th>
            <th>{g(lang, 'decisionOutcome')}</th>
            <th>{g(lang, 'decisionReason')}</th>
            <th>{g(lang, 'policy')}</th>
            <th>{g(lang, 'revision')}</th>
            <th>{g(lang, 'decisionEvaluatedAt')}</th>
          </tr>
        </thead>
        <tbody>
          {decisions.map((decision) => (
            <tr key={decision.decisionId} data-testid={`gov-decision-${decision.decisionId}`}>
              <td>{g(lang, governanceMetricKey(decision.metric))}</td>
              <td className={styles.mono}>{decision.outcome}</td>
              <td className={styles.mono}>{decision.reasonCode}</td>
              <td className={styles.mono}>{decision.ruleId ?? decision.policyId}</td>
              <td className={styles.numeric}>{decision.policyRevision}</td>
              <td>{formatMs(lang, decision.evaluatedAtMs)}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

function WatermarkBadge({ lang, watermark }: { lang: string; watermark?: UsageWatermarkView }) {
  if (!watermark) {
    return (
      <Badge tone="neutral" testId="gov-watermark-badge">
        {g(lang, 'watermarkUnknown')}
      </Badge>
    );
  }
  const reasonText = localizeWatermarkReason(watermark.state, watermark.reason, lang);
  return (
    <span className={styles.badgeRow} data-testid="gov-watermark-badge">
      <Badge
        tone={watermarkTone(watermark.state)}
        title={g(lang, governanceWatermarkHelpKey(watermark.state))}
      >
        {g(lang, governanceWatermarkKey(watermark.state))}
      </Badge>
      {reasonText ? <span className={styles.help}>{reasonText}</span> : null}
    </span>
  );
}

function EffectiveHeader({ lang, effective }: { lang: string; effective: EffectivePolicyView }) {
  return (
    <div className={styles.statusGrid} data-testid="gov-effective-header">
      <div className={styles.statusTile}>
        <span className={styles.statusTileLabel}>{g(lang, 'lifecycle')}</span>
        <span className={styles.statusTileValue} data-testid="gov-effective-lifecycle">
          {g(lang, governanceLifecycleKey(effective.lifecycle))}
        </span>
      </div>
      <div className={styles.statusTile}>
        <span className={styles.statusTileLabel}>{g(lang, 'statusRevision')}</span>
        <span className={styles.statusTileValue} data-testid="gov-effective-revision">
          {effective.governanceRevision}
        </span>
      </div>
      <div className={styles.statusTile}>
        <span className={styles.statusTileLabel}>{g(lang, 'statusRestoreEpoch')}</span>
        <span className={styles.statusTileValue} data-testid="gov-effective-restore-epoch">
          {effective.restoreEpoch}
        </span>
      </div>
      <div className={styles.statusTile}>
        <span className={styles.statusTileLabel}>{g(lang, 'effectiveEnforcementStatus')}</span>
        <span className={styles.statusTileValue}>
          <Badge
            tone={enforcementStatusTone(effective.enforcementStatus)}
            testId="gov-effective-enforcement-status"
          >
            {g(lang, enforcementStatusKey(effective.enforcementStatus))}
          </Badge>
        </span>
      </div>
      <div className={styles.statusTile}>
        <span className={styles.statusTileLabel}>{g(lang, 'statusWatermark')}</span>
        <span className={styles.statusTileValue}>
          <WatermarkBadge lang={lang} watermark={effective.usageWatermark} />
        </span>
      </div>
    </div>
  );
}

function ExpiryModal({
  lang,
  currentExpiresAtMs,
  busy,
  error,
  onCancel,
  onSubmit,
}: {
  lang: string;
  currentExpiresAtMs?: number;
  busy: boolean;
  error?: string;
  onCancel: () => void;
  onSubmit: (expiresAtMs: number) => void;
}) {
  const [draft, setDraft] = useState(formatInputValue(currentExpiresAtMs));
  const [nowRefMs, setNowRefMs] = useState(() => Date.now());
  const inputId = useId();
  const parsed = parseLocalInput(draft);
  const past = parsed !== null && parsed <= nowRefMs;
  return (
    <Modal
      open
      title={g(lang, 'keyExpiryTitle')}
      onClose={busy ? () => undefined : onCancel}
      width={520}
      closeDisabled={busy}
      footer={
        <>
          <Button type="button" variant="ghost" onClick={onCancel} disabled={busy}>
            {g(lang, 'cancel')}
          </Button>
          <Button
            type="button"
            variant="primary"
            data-testid="gov-expiry-save"
            disabled={busy || parsed === null}
            onClick={() => parsed !== null && onSubmit(parsed)}
          >
            {g(lang, 'keyExpirySet')}
          </Button>
        </>
      }
    >
      <div className={styles.modalBody} data-testid="gov-expiry-modal">
        <p className={styles.help}>{g(lang, 'keyExpiryHelp')}</p>
        <div className={styles.field}>
          <label className={styles.label} htmlFor={inputId}>
            {g(lang, 'expiresAt')}
          </label>
          <input
            id={inputId}
            className={styles.input}
            type="datetime-local"
            data-testid="gov-expiry-input"
            value={draft}
            onChange={(event) => {
              setDraft(event.target.value);
              setNowRefMs(Date.now());
            }}
          />
        </div>
        {past && (
          <p className={styles.fieldError} data-testid="gov-expiry-past-warning">
            {g(lang, 'keyExpiryPastWarning')}
          </p>
        )}
        {error ? (
          <p className={styles.fieldError} role="alert" data-testid="gov-expiry-error">
            {error}
          </p>
        ) : null}
      </div>
    </Modal>
  );
}

function BindPolicyModal({
  lang,
  api,
  keyId,
  current,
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
  onCancel,
  onSubmit,
}: {
  lang: string;
  api: GovernanceApi;
  keyId: string;
  current: { policyId?: string; policyName?: string; bindingRevision: number } | null;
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
  onCancel: () => void;
  onSubmit: (policy: PolicyView) => void;
}) {
  const [policies, setPolicies] = useState<PolicyView[] | null>(null);
  const [loadError, setLoadError] = useState('');
  const [selectedId, setSelectedId] = useState<string>('');
  const [reloadTick, setReloadTick] = useState(0);
  const alive = useRef(true);
  useEffect(() => {
    alive.current = true;
    void api
      .listPolicies()
      .then((list) => {
        if (!alive.current) return;
        setLoadError('');
        setPolicies(list);
        if (list.length > 0) setSelectedId((prev) => (prev && list.some((p) => p.id === prev) ? prev : list[0].id));
      })
      .catch((err) => {
        if (!alive.current) return;
        setLoadError(formatGovernanceError(err, lang));
      });
    return () => {
      alive.current = false;
    };
  }, [api, lang, reloadTick, keyId]);

  const selected = policies?.find((policy) => policy.id === selectedId) ?? null;
  const currentPolicyId = current?.policyId ?? '';
  const changed = selectedId !== currentPolicyId;

  return (
    <Modal
      open
      title={currentPolicyId ? g(lang, 'bindKeyChangeTitle') : g(lang, 'bindKey')}
      onClose={busy ? () => undefined : onCancel}
      width={520}
      closeDisabled={busy}
      footer={
        <>
          <Button type="button" variant="ghost" onClick={onCancel} disabled={busy}>
            {g(lang, 'cancel')}
          </Button>
          <Button
            type="button"
            variant="primary"
            data-testid="gov-bind-submit"
            disabled={!canSubmit || !selected || !changed}
            onClick={() => {
              if (canSubmit && selected && changed) onSubmit(selected);
            }}
          >
            {g(lang, 'bindKey')}
          </Button>
        </>
      }
    >
      <div className={styles.modalBody} data-testid="gov-bind-modal">
        <p className={styles.help} data-testid="gov-bind-usage-note">
          {g(lang, 'policyEditNoUsageResetNote')}
        </p>
        {loadError ? (
          <div className={`${styles.banner} ${styles.bannerDanger}`} role="alert">
            <div className={styles.bannerBody}>
              <div className={styles.bannerText}>{loadError}</div>
              <div className={styles.bannerActions}>
                <Button type="button" variant="secondary" size="sm" onClick={() => setReloadTick((v) => v + 1)}>
                  {g(lang, 'retry')}
                </Button>
              </div>
            </div>
          </div>
        ) : policies === null ? (
          <div className={styles.loadingRow} role="status">
            <span className={styles.spinner} aria-hidden="true" />
            {g(lang, 'loading')}
          </div>
        ) : policies.length === 0 ? (
          <div className={styles.emptyState}>
            <p className={styles.emptyTitle}>{g(lang, 'emptyPolicies')}</p>
            <p className={styles.emptyHelp}>{g(lang, 'emptyPoliciesHelp')}</p>
          </div>
        ) : (
          <div className={styles.field}>
            <label className={styles.label} htmlFor="gov-bind-policy-select">
              {g(lang, 'bindKeySelect')}
            </label>
            <select
              id="gov-bind-policy-select"
              className={styles.select}
              data-testid="gov-bind-policy-select"
              value={selectedId}
              onChange={(event) => setSelectedId(event.target.value)}
            >
              {policies.map((policy) => (
                <option key={policy.id} value={policy.id}>
                  {`${policy.name} · ${g(lang, 'revisionShort', { revision: policy.revision })} · ${
                    policy.state === 'active' ? g(lang, 'active') : g(lang, 'disabled')
                  }`}
                </option>
              ))}
            </select>
          </div>
        )}
        {currentPolicyId && selected && changed && (
          <div className={styles.section} data-testid="gov-bind-compare">
            <p className={styles.sectionHelp}>
              <strong>{g(lang, 'effectivePolicy')}:</strong> {current?.policyName || currentPolicyId}
            </p>
            <p className={styles.sectionHelp}>
              <strong>{g(lang, 'bindKeySelect')}:</strong> {selected.name}
            </p>
          </div>
        )}
        {error ? (
          <p className={styles.fieldError} role="alert" data-testid="gov-bind-error">
            {error}
          </p>
        ) : null}
        {stale && (
          <Banner
            tone="warning"
            testId="gov-bind-stale-banner"
            actions={
              <Button
                type="button"
                variant="secondary"
                size="sm"
                data-testid="gov-bind-stale-retry-btn"
                disabled={busy || refreshing}
                onClick={onRetryStale}
              >
                {g(lang, 'retry')}
              </Button>
            }
          >
            <p className={styles.bannerText}>{g(lang, 'bindingStaleInvalidatedHelp')}</p>
            {staleError ? <p className={styles.bannerText}>{staleError}</p> : null}
          </Banner>
        )}
        {conflict && !conflictReloaded && !stale && (
          <Banner
            tone="warning"
            testId="gov-bind-conflict-prompt"
            actions={
              <Button
                type="button"
                variant="secondary"
                size="sm"
                data-testid="gov-bind-refresh-btn"
                disabled={busy || refreshing}
                onClick={onRefresh}
              >
                {g(lang, 'refresh')}
              </Button>
            }
          >
            <p className={styles.bannerText}>{g(lang, 'bindingStaleRevision')}</p>
          </Banner>
        )}
        {requiresReconfirm && !stale && !(conflict && !conflictReloaded) && (
          <Banner
            tone="warning"
            title={g(lang, 'bindingDriftTitle')}
            testId="gov-bind-drift-banner"
            actions={
              <Button
                type="button"
                variant="secondary"
                size="sm"
                data-testid="gov-bind-reconfirm-btn"
                disabled={!canReconfirm}
                onClick={onReconfirm}
              >
                {g(lang, 'bindingReconfirmAction')}
              </Button>
            }
          >
            <p className={styles.bannerText}>
              {g(
                lang,
                conflict
                  ? 'bindingConflictReconfirmHelp'
                  : intentInvalidatedByStale && !intentDrifted
                    ? 'bindingStaleInvalidatedHelp'
                    : 'bindingDriftHelp'
              )}
            </p>
            <p className={styles.bannerText} data-testid="gov-bind-drift-baseline">
              {`${g(lang, 'bindingDriftBaseline')}: ${baselineSummary}`}
            </p>
            <p className={styles.bannerText} data-testid="gov-bind-drift-latest">
              {`${g(lang, 'bindingDriftLatest')}: ${latestSummary}`}
            </p>
          </Banner>
        )}
      </div>
    </Modal>
  );
}

export function KeyGovernancePanel(props: KeyGovernancePanelProps) {
  const { api, keyRecord, lang, capability, active, refreshToken, onKeyUpdated, onNavigateToPolicies } = props;
  const kind = capability.kind;

  if (kind === 'external_unsupported') {
    return (
      <div className={styles.page} data-testid="key-governance-panel" data-capability="external_unsupported">
        <Banner tone="info" title={g(lang, 'statusExternalUnsupported')} testId="gov-external-banner">
          <p className={styles.bannerText}>{g(lang, 'statusExternalUnsupportedHelp')}</p>
        </Banner>
      </div>
    );
  }
  if (kind === 'loading') {
    return (
      <div className={styles.page} data-testid="key-governance-panel" data-capability="loading">
        <div className={styles.loadingRow} role="status">
          <span className={styles.spinner} aria-hidden="true" />
          {g(lang, 'statusLoading')}
        </div>
      </div>
    );
  }
  if (kind === 'incomplete') {
    return (
      <div className={styles.page} data-testid="key-governance-panel" data-capability="incomplete">
        <Banner tone="warning" title={g(lang, 'statusIncomplete')} testId="gov-incomplete-banner">
          <p className={styles.bannerText}>{g(lang, 'statusIncompleteHelp')}</p>
        </Banner>
      </div>
    );
  }
  if (kind === 'error') {
    return (
      <div className={styles.page} data-testid="key-governance-panel" data-capability="error">
        <Banner tone="danger" title={g(lang, 'statusError')} testId="gov-error-banner">
          <p className={styles.bannerText}>{formatGovernanceError(capability.error, lang)}</p>
        </Banner>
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

type EmbeddedGovernanceCapability = Extract<
  GovernanceCapabilityState,
  { kind: 'embedded_enabled' | 'embedded_disabled' }
>;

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
  const embeddedEnabled = kind === 'embedded_enabled';
  const status = capability.status;
  const writable = embeddedEnabled;

  const [effective, setEffective] = useState<EffectivePolicyView | null>(null);
  const [loading, setLoading] = useState<boolean>(active);
  const [stale, setStale] = useState(false);
  const [error, setError] = useState('');
  const [modal, setModal] = useState<ModalKind>(null);
  const [busy, setBusy] = useState(false);
  const [notice, setNotice] = useState('');
  const [actionError, setActionError] = useState('');
  const [conflict, setConflict] = useState(false);
  const [conflictReloaded, setConflictReloaded] = useState(false);
  const [intentInvalidatedByStale, setIntentInvalidatedByStale] = useState(false);
  const [mutationIntent, setMutationIntent] = useState<BindingMutationIntent | null>(null);
  const [bindModalError, setBindModalError] = useState('');
  const alive = useRef(true);
  const reloadRef = useRef(0);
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
  const modalRef = useRef<ModalKind>(modal);
  modalRef.current = modal;
  const busyRef = useRef(busy);
  busyRef.current = busy;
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
        modalRef.current !== 'bind' &&
        modalRef.current !== 'unbind'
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
          setBindModalError('');
        } else if (
          pendingClearConflictRef.current &&
          modalRef.current !== 'bind' &&
          modalRef.current !== 'unbind'
        ) {
          pendingClearConflictRef.current = false;
          setConflict(false);
          setConflictReloaded(false);
          setActionError('');
          setBindModalError('');
        }
        return value;
      } catch (err) {
        if (!alive.current || seq !== reloadRef.current || activeKeyIdRef.current !== targetKeyId) {
          return null;
        }
        pendingConflictRecoveryRef.current = false;
        pendingClearConflictRef.current = false;
        setError(formatGovernanceError(err, lang));
        if (effectiveRef.current !== null) {
          staleRef.current = true;
          setStale(true);
          if (modalRef.current === 'bind' || modalRef.current === 'unbind') {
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
    [api, keyRecord.id, lang]
  );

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
    modal === 'unbind' &&
    (!effective?.binding || !(effective.binding.revision > 0) || !effective.binding.policyId);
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

  async function runAction(action: () => Promise<unknown>, successText: string, closeModalOnSuccess = true): Promise<boolean> {
    if (!writable || busyRef.current) return false;
    busyRef.current = true;
    setBusy(true);
    setActionError('');
    setConflict(false);
    setConflictReloaded(false);
    try {
      await action();
      if (!alive.current) return true;
      setNotice(successText);
      if (closeModalOnSuccess) {
        modalRef.current = null;
        setModal(null);
      }
      onKeyUpdated?.();
      await loadEffective();
      return true;
    } catch (err) {
      if (!alive.current) return false;
      if (
        err instanceof PublicApiError &&
        (err.code === 'governance_revision_conflict' || (err.status === 409 && !err.code))
      ) {
        reloadRef.current += 1;
        loadingRef.current = false;
        setLoading(false);
        pendingConflictRecoveryRef.current = false;
        pendingClearConflictRef.current = false;
        setConflict(true);
        setConflictReloaded(false);
        setBindModalError(g(lang, 'errorRevisionConflict'));
        setActionError(g(lang, 'errorRevisionConflict'));
      } else {
        const message = formatGovernanceError(err, lang);
        setActionError(message);
        setBindModalError(message);
      }
      return false;
    } finally {
      busyRef.current = false;
      if (alive.current) setBusy(false);
    }
  }

  function openModal(kind: ModalKind) {
    if (!writable || busyRef.current || busy || !kind) return;
    const currentEffective = effectiveRef.current;
    if (kind === 'bind') {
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
    } else if (kind === 'unbind') {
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
    modalRef.current = kind;
    setModal(kind);
    if (kind === 'bind' || kind === 'unbind') {
      setConflict(false);
      setConflictReloaded(false);
      intentInvalidatedByStaleRef.current = false;
      setIntentInvalidatedByStale(false);
      pendingConflictRecoveryRef.current = false;
      pendingClearConflictRef.current = false;
      setActionError('');
      setBindModalError('');
    } else if (!conflict) {
      setActionError('');
      setBindModalError('');
    }
  }

  function closeModal() {
    if (busy || busyRef.current) return;
    const closingBindingModal = modal === 'bind' || modal === 'unbind';
    const clearResolvedConflict =
      !conflict || (closingBindingModal && (conflictReloaded || unbindTargetGone) && !stale && !staleRef.current);
    modalRef.current = null;
    setModal(null);
    setMutationIntent(null);
    setConflictReloaded(false);
    intentInvalidatedByStaleRef.current = false;
    setIntentInvalidatedByStale(false);
    pendingConflictRecoveryRef.current = false;
    // Preserve an unresolved revision-conflict notice so the page-level refresh
    // prompt stays visible after the dialog closes; clear it once the modal has
    // already reloaded fresh post-conflict state.
    if (clearResolvedConflict) {
      pendingClearConflictRef.current = false;
      setConflict(false);
      setActionError('');
      setBindModalError('');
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
              expectedPolicyName: currentEffective.policy?.name ?? currentEffective.binding.policyId,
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
    setBindModalError('');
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
    const ok = await runAction(
      () => api.bindKeyPolicy(mutationIntent.keyId, request),
      g(lang, 'bindKeySuccess')
    );
    if (ok) {
      modalRef.current = null;
      setModal(null);
      setMutationIntent(null);
      setConflict(false);
      setConflictReloaded(false);
      intentInvalidatedByStaleRef.current = false;
      setIntentInvalidatedByStale(false);
    }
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
    const expectedBindingRevision = mutationIntent.expectedBindingRevision;
    const expectedPolicyId = mutationIntent.expectedPolicyId;
    const ok = await runAction(
      () =>
        api.unbindKeyPolicy(mutationIntent.keyId, {
          expectedBindingRevision,
          expectedPolicyId,
        }),
      g(lang, 'unbindKeySuccess')
    );
    if (ok) {
      modalRef.current = null;
      setModal(null);
      setMutationIntent(null);
      setConflict(false);
      setConflictReloaded(false);
      intentInvalidatedByStaleRef.current = false;
      setIntentInvalidatedByStale(false);
    }
  }

  async function submitExpiry(expiresAtMs: number) {
    const ok = await runAction(
      () => api.setKeyExpiry(keyRecord.id, expiresAtMs),
      g(lang, 'keyExpirySuccess')
    );
    if (ok) setModal(null);
  }

  async function clearExpiry() {
    await runAction(() => api.setKeyExpiry(keyRecord.id, 0), g(lang, 'keyExpiryCleared'));
  }

  const binding = effective?.binding;
  const policyState = effective?.policy?.state;
  const policyActive = policyState === 'active';
  const bindingEnabled = Boolean(binding?.enabled);
  const eligibleForEnforcement = Boolean(binding && bindingEnabled && policyActive);
  const hasActivePools = (effective?.sharedPools ?? []).some((pool) => pool.state === 'active');
  const lifecycle = effective?.lifecycle ?? (keyRecord.paused ? 'paused' : 'active');
  const expiresAtMs = effective?.expiresAtMs ?? keyRecord.expiresAtMs;

  return (
    <div className={styles.page} data-testid="key-governance-panel" data-capability={kind}>
      {!embeddedEnabled && (
        <Banner
          tone="warning"
          title={g(lang, 'statusEmbeddedDisabled')}
          testId="gov-disabled-banner"
        >
          <p className={styles.bannerText}>{g(lang, 'statusEmbeddedDisabledHelp')}</p>
        </Banner>
      )}
      {embeddedEnabled && status.reason === 'governance_enforcement_disabled' && (
        <Banner tone="warning" title={g(lang, 'statusEmbeddedDisabled')} testId="gov-disabled-reason-banner">
          <p className={styles.bannerText}>{g(lang, 'statusReason')}: {status.reason}</p>
        </Banner>
      )}
      {notice && (
        <Banner tone="success" testId="gov-action-notice">
          <p className={styles.bannerText}>{notice}</p>
        </Banner>
      )}
      {actionError && !modal && (
        <Banner
          tone="danger"
          testId="gov-action-error"
          actions={
            conflict ? (
              <Button
                type="button"
                variant="secondary"
                size="sm"
                data-testid="gov-conflict-refresh-btn"
                disabled={loading || busy}
                onClick={() => void loadEffective({ clearConflict: true })}
              >
                {g(lang, 'refresh')}
              </Button>
            ) : undefined
          }
        >
          <p className={styles.bannerText}>{actionError}</p>
        </Banner>
      )}
      {conflict && !modal && (
        <Banner tone="warning" testId="gov-conflict-prompt">
          <p className={styles.bannerText}>{g(lang, 'bindingStaleRevision')}</p>
        </Banner>
      )}

      {/* Lifecycle actions */}
      <section className={styles.section} data-testid="gov-lifecycle-section">
        <h4 className={styles.sectionTitle}>{g(lang, 'lifecycle')}</h4>
        <div className={styles.badgeRow}>
          <Badge tone={lifecycle === 'active' ? 'success' : 'warning'} testId="gov-lifecycle-badge">
            {g(lang, governanceLifecycleKey(lifecycle))}
          </Badge>
          <span className={styles.help}>
            {g(lang, 'expiresAt')}: {expiresAtMs && expiresAtMs > 0 ? formatMs(lang, expiresAtMs) : g(lang, 'noExpiry')}
          </span>
        </div>
        <div className={styles.actionBar}>
          <div className={styles.actionGroup}>
            <Button
              type="button"
              variant="secondary"
              size="sm"
              data-testid="gov-pause-btn"
              disabled={!writable || busy || lifecycle === 'paused' || lifecycle === 'revoked'}
              onClick={() => openModal('pause')}
            >
              {g(lang, 'keyPause')}
            </Button>
            <Button
              type="button"
              variant="secondary"
              size="sm"
              data-testid="gov-resume-btn"
              disabled={!writable || busy || lifecycle !== 'paused'}
              onClick={() => openModal('resume')}
            >
              {g(lang, 'keyResume')}
            </Button>
          </div>
          <div className={styles.actionGroup}>
            <Button
              type="button"
              variant="secondary"
              size="sm"
              data-testid="gov-expiry-btn"
              disabled={!writable || busy}
              onClick={() => openModal('expiry')}
            >
              {g(lang, 'keyExpirySet')}
            </Button>
            <Button
              type="button"
              variant="ghost"
              size="sm"
              data-testid="gov-expiry-clear-btn"
              disabled={!writable || busy || !(expiresAtMs && expiresAtMs > 0)}
              onClick={() => void clearExpiry()}
            >
              {g(lang, 'keyExpiryClear')}
            </Button>
          </div>
        </div>
        <p className={styles.sectionHelp} data-testid="gov-lifecycle-help">
          {g(lang, 'keyLifecycleHelp')}
        </p>
      </section>

      {/* Policy binding */}
      <section className={styles.section} data-testid="gov-binding-section">
        <h4 className={styles.sectionTitle}>{g(lang, 'policy')}</h4>
        {loading && !effective ? (
          <>
            <div className={styles.loadingRow} role="status">
              <span className={styles.spinner} aria-hidden="true" />
              {g(lang, 'loading')}
            </div>
            {onNavigateToPolicies && (
              <div className={styles.actionBar}>
                <span />
                <Button
                  type="button"
                  variant="ghost"
                  size="sm"
                  data-testid="gov-open-policies-btn"
                  onClick={onNavigateToPolicies}
                >
                  {`${g(lang, 'managePoliciesLink')} ↗`}
                </Button>
              </div>
            )}
          </>
        ) : !effective && error ? (
          <>
            <Banner
              tone="danger"
              testId="gov-effective-error"
              actions={
                <Button
                  type="button"
                  variant="secondary"
                  size="sm"
                  data-testid="gov-effective-retry-btn"
                  disabled={loading || busy}
                  onClick={() => void loadEffective({ clearConflict: true })}
                >
                  {g(lang, 'retry')}
                </Button>
              }
            >
              <p className={styles.bannerText}>{error}</p>
            </Banner>
            {onNavigateToPolicies && (
              <div className={styles.actionBar}>
                <span />
                <Button
                  type="button"
                  variant="ghost"
                  size="sm"
                  data-testid="gov-open-policies-btn"
                  onClick={onNavigateToPolicies}
                >
                  {`${g(lang, 'managePoliciesLink')} ↗`}
                </Button>
              </div>
            )}
          </>
        ) : !effective ? (
          <>
            <div className={styles.loadingRow} role="status">
              <span className={styles.spinner} aria-hidden="true" />
              {g(lang, 'loading')}
            </div>
            {onNavigateToPolicies && (
              <div className={styles.actionBar}>
                <span />
                <Button
                  type="button"
                  variant="ghost"
                  size="sm"
                  data-testid="gov-open-policies-btn"
                  onClick={onNavigateToPolicies}
                >
                  {`${g(lang, 'managePoliciesLink')} ↗`}
                </Button>
              </div>
            )}
          </>
        ) : binding ? (
          <>
            <div className={styles.badgeRow} data-testid="gov-bound-policy">
              <Badge tone="info" testId="gov-bound-policy-name">
                {effective.policy?.name ?? binding.policyId}
              </Badge>
              {effective.policy && (
                <Badge tone="neutral">
                  {g(lang, 'revisionShort', { revision: effective.policy.revision })}
                </Badge>
              )}
              <Badge tone={policyActive ? 'success' : 'neutral'} testId="gov-binding-policy-state">
                {`${g(lang, 'bindingPolicyStateLabel')}: ${
                  policyActive ? g(lang, 'active') : g(lang, 'disabled')
                }`}
              </Badge>
              <Badge
                tone={bindingEnabled ? 'success' : 'warning'}
                testId="gov-binding-enabled-state"
              >
                {`${g(lang, 'bindingStateLabel')}: ${
                  bindingEnabled ? g(lang, 'bindingStateEnabled') : g(lang, 'bindingStateDisabled')
                }`}
              </Badge>
              <Badge
                tone={eligibleForEnforcement ? 'info' : 'warning'}
                testId="gov-binding-execution-state"
                dataEligibility={eligibleForEnforcement ? 'eligible' : 'ineligible'}
              >
                {`${g(lang, 'bindingExecutionLabel')}: ${
                  eligibleForEnforcement
                    ? g(lang, 'bindingExecutionActive')
                    : !bindingEnabled && !policyActive
                      ? g(lang, 'bindingExecutionInactiveBothDisabled')
                      : !bindingEnabled
                        ? g(lang, 'bindingExecutionInactiveBindingDisabled')
                        : g(lang, 'bindingExecutionInactivePolicyDisabled')
                }`}
              </Badge>
              <Badge
                tone={enforcementStatusTone(effective.enforcementStatus)}
                testId="gov-binding-runtime-enforcement"
                dataEnforcementStatus={effective.enforcementStatus || 'unknown'}
              >
                {`${g(lang, 'effectiveEnforcementStatus')}: ${g(
                  lang,
                  enforcementStatusKey(effective.enforcementStatus)
                )}`}
              </Badge>
            </div>
            {!eligibleForEnforcement && hasActivePools && (
              <p className={styles.sectionHelp} data-testid="gov-binding-active-pools-note">
                {g(lang, 'bindingExecutionActivePoolsNote')}
              </p>
            )}
            <div className={styles.actionBar}>
              <div className={styles.actionGroup}>
                <Button
                  type="button"
                  variant="secondary"
                  size="sm"
                  data-testid="gov-change-policy-btn"
                  disabled={!canMutateBinding || !binding || !(binding.revision > 0) || !binding.policyId}
                  onClick={() => openModal('bind')}
                >
                  {g(lang, 'bindKey')}
                </Button>
                <Button
                  type="button"
                  variant="ghost"
                  size="sm"
                  data-testid="gov-unbind-policy-btn"
                  disabled={!canMutateBinding || !binding || !(binding.revision > 0) || !binding.policyId}
                  onClick={() => openModal('unbind')}
                >
                  {g(lang, 'bindingUnbind')}
                </Button>
              </div>
              {onNavigateToPolicies && (
                <Button
                  type="button"
                  variant="ghost"
                  size="sm"
                  data-testid="gov-open-policies-btn"
                  onClick={onNavigateToPolicies}
                >
                  {`${g(lang, 'managePoliciesLink')} ↗`}
                </Button>
              )}
            </div>
          </>
        ) : (
          <>
            <Banner tone="info" testId="gov-unbound-notice">
              <p className={styles.bannerText}>{g(lang, 'effectiveNoPolicyGlobalNotice')}</p>
            </Banner>
            <div className={styles.actionBar}>
              <div className={styles.actionGroup}>
                <Button
                  type="button"
                  variant="primary"
                  size="sm"
                  data-testid="gov-bind-policy-btn"
                  disabled={!canMutateBinding}
                  onClick={() => openModal('bind')}
                >
                  {g(lang, 'bindKey')}
                </Button>
              </div>
              {onNavigateToPolicies && (
                <Button
                  type="button"
                  variant="ghost"
                  size="sm"
                  data-testid="gov-open-policies-btn"
                  onClick={onNavigateToPolicies}
                >
                  {`${g(lang, 'managePoliciesLink')} ↗`}
                </Button>
              )}
            </div>
          </>
        )}
      </section>

      {/* Effective policy diagnostics */}
      {effective && (
        <section className={styles.section} data-testid="gov-effective-section">
          <div className={styles.ruleRowHeader}>
            <div>
              <h4 className={styles.sectionTitle}>{g(lang, 'effectiveTitle')}</h4>
              <p className={styles.sectionHelp}>{g(lang, 'effectiveHelp')}</p>
            </div>
            <div className={styles.badgeRow}>
              <span className={styles.help} data-testid="gov-effective-evaluated-at">
                {`${g(lang, 'effectiveEvaluatedAt')}: ${formatMs(lang, effective.evaluatedAtMs)}`}
              </span>
              {loading && (
                <span
                  className={styles.loadingRow}
                  role="status"
                  data-testid="gov-effective-refreshing"
                >
                  <span className={styles.spinner} aria-hidden="true" />
                  {g(lang, 'effectiveRefreshing')}
                </span>
              )}
              <Button
                type="button"
                variant="secondary"
                size="sm"
                data-testid="gov-effective-refresh-btn"
                disabled={loading || busy}
                onClick={() => void loadEffective({ clearConflict: true })}
              >
                {g(lang, 'refresh')}
              </Button>
            </div>
          </div>
          {stale && (
            <Banner
              tone="warning"
              title={g(lang, 'effectiveStaleTitle')}
              testId="gov-effective-stale-banner"
              actions={
                <Button
                  type="button"
                  variant="secondary"
                  size="sm"
                  data-testid="gov-effective-retry-btn"
                  disabled={loading || busy}
                  onClick={() => void loadEffective({ clearConflict: true })}
                >
                  {g(lang, 'retry')}
                </Button>
              }
            >
              <p className={styles.bannerText}>{g(lang, 'effectiveStaleHelp')}</p>
              {error ? <p className={styles.bannerText}>{error}</p> : null}
            </Banner>
          )}
          <EffectiveHeader lang={lang} effective={effective} />

          <h4 className={styles.sectionTitle}>{g(lang, 'effectiveQuotaRules')}</h4>
          <RuleQuotaTable lang={lang} rules={effective.quotaRules ?? []} />

          <h4 className={styles.sectionTitle}>{g(lang, 'effectiveSoftHolds')}</h4>
          <SoftHoldsList lang={lang} holds={effective.softHolds ?? []} />

          <h4 className={styles.sectionTitle}>{g(lang, 'effectiveSharedPools')}</h4>
          <SharedPoolsList lang={lang} pools={effective.sharedPools ?? []} />

          <AccessSummary lang={lang} effective={effective} />

          <h4 className={styles.sectionTitle}>{g(lang, 'effectiveRecentDecisions')}</h4>
          <RecentDecisionsTable lang={lang} decisions={effective.recentDecisions ?? []} />
        </section>
      )}

      {modal === 'pause' && (
        <Modal
          open
          title={g(lang, 'keyPauseTitle')}
          onClose={busy ? () => undefined : closeModal}
          width={520}
          closeDisabled={busy}
          footer={
            <>
              <Button type="button" variant="ghost" onClick={closeModal} disabled={busy}>
                {g(lang, 'cancel')}
              </Button>
              <Button
                type="button"
                variant="primary"
                data-testid="gov-pause-confirm"
                disabled={busy}
                onClick={() => void runAction(() => api.pauseKey(keyRecord.id), g(lang, 'keyPauseSuccess'))}
              >
                {g(lang, 'confirm')}
              </Button>
            </>
          }
        >
          <div className={styles.modalBody} data-testid="gov-pause-modal">
            <p>{g(lang, 'keyPauseConfirm')}</p>
            <p className={styles.help}>{g(lang, 'keyLifecycleHelp')}</p>
            {actionError && !conflict && (
              <p className={styles.fieldError} role="alert" data-testid="gov-pause-error">
                {actionError}
              </p>
            )}
          </div>
        </Modal>
      )}

      {modal === 'resume' && (
        <Modal
          open
          title={g(lang, 'keyResumeTitle')}
          onClose={busy ? () => undefined : closeModal}
          width={520}
          closeDisabled={busy}
          footer={
            <>
              <Button type="button" variant="ghost" onClick={closeModal} disabled={busy}>
                {g(lang, 'cancel')}
              </Button>
              <Button
                type="button"
                variant="primary"
                data-testid="gov-resume-confirm"
                disabled={busy}
                onClick={() => void runAction(() => api.resumeKey(keyRecord.id), g(lang, 'keyResumeSuccess'))}
              >
                {g(lang, 'confirm')}
              </Button>
            </>
          }
        >
          <div className={styles.modalBody} data-testid="gov-resume-modal">
            <p>{g(lang, 'keyResumeConfirm')}</p>
            {actionError && !conflict && (
              <p className={styles.fieldError} role="alert" data-testid="gov-resume-error">
                {actionError}
              </p>
            )}
          </div>
        </Modal>
      )}

      {modal === 'expiry' && (
        <ExpiryModal
          lang={lang}
          currentExpiresAtMs={expiresAtMs}
          busy={busy}
          error={actionError && !conflict ? actionError : ''}
          onCancel={closeModal}
          onSubmit={(value) => void submitExpiry(value)}
        />
      )}

      {modal === 'bind' && mutationIntent?.kind === 'bind' && (
        <BindPolicyModal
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
          error={bindModalError}
          onRefresh={() => void loadEffective({ conflictRecovery: true })}
          onRetryStale={() =>
            void loadEffective(conflict ? { conflictRecovery: true } : undefined)
          }
          onReconfirm={reconfirmMutationIntent}
          onCancel={closeModal}
          onSubmit={(policy) => void submitBind(policy)}
        />
      )}

      {modal === 'unbind' && mutationIntent?.kind === 'unbind' && (
        <Modal
          open
          title={g(lang, 'bindingUnbind')}
          onClose={busy ? () => undefined : closeModal}
          width={520}
          closeDisabled={busy}
          footer={
            <>
              <Button type="button" variant="ghost" onClick={closeModal} disabled={busy}>
                {g(lang, 'cancel')}
              </Button>
              <Button
                type="button"
                variant="danger"
                data-testid="gov-unbind-confirm"
                disabled={!canSubmitBindingMutation}
                onClick={() => void submitUnbind()}
              >
                {g(lang, 'bindingUnbind')}
              </Button>
            </>
          }
        >
          <div className={styles.modalBody} data-testid="gov-unbind-modal">
            <p>{g(lang, 'bindingUnbindConfirm')}</p>
            <p className={styles.sectionHelp} data-testid="gov-unbind-target">
              {`${g(lang, 'bindingTargetLabel')}: ${
                mutationIntent.expectedPolicyName ?? mutationIntent.expectedPolicyId
              } · ${g(lang, 'revisionShort', {
                revision: mutationIntent.expectedBindingRevision,
              })}`}
            </p>
            <p className={styles.help}>{g(lang, 'bindingUnbindHelp')}</p>
            {actionError ? (
              <p className={styles.fieldError} role="alert" data-testid="gov-unbind-error">
                {actionError}
              </p>
            ) : null}
            {unbindTargetGone && !stale && (
              <Banner tone="warning" testId="gov-unbind-already-unbound">
                <p className={styles.bannerText}>{g(lang, 'bindingUnbindAlreadyUnbound')}</p>
              </Banner>
            )}
            {stale && (
              <Banner
                tone="warning"
                testId="gov-unbind-stale-banner"
                actions={
                  <Button
                    type="button"
                    variant="secondary"
                    size="sm"
                    data-testid="gov-unbind-stale-retry-btn"
                    disabled={busy || loading}
                    onClick={() =>
                      void loadEffective(conflict ? { conflictRecovery: true } : undefined)
                    }
                  >
                    {g(lang, 'retry')}
                  </Button>
                }
              >
                <p className={styles.bannerText}>{g(lang, 'bindingStaleInvalidatedHelp')}</p>
                {error ? <p className={styles.bannerText}>{error}</p> : null}
              </Banner>
            )}
            {conflict && !conflictReloaded && !stale && !unbindTargetGone && (
              <Banner
                tone="warning"
                testId="gov-unbind-conflict-prompt"
                actions={
                  <Button
                    type="button"
                    variant="secondary"
                    size="sm"
                    data-testid="gov-unbind-refresh-btn"
                    disabled={busy || loading}
                    onClick={() => void loadEffective({ conflictRecovery: true })}
                  >
                    {g(lang, 'refresh')}
                  </Button>
                }
              >
                <p className={styles.bannerText}>{g(lang, 'bindingStaleRevision')}</p>
              </Banner>
            )}
            {requiresReconfirm && !stale && !unbindTargetGone && !(conflict && !conflictReloaded) && (
              <Banner
                tone="warning"
                title={g(lang, 'bindingDriftTitle')}
                testId="gov-unbind-drift-banner"
                actions={
                  <Button
                    type="button"
                    variant="secondary"
                    size="sm"
                    data-testid="gov-unbind-reconfirm-btn"
                    disabled={!canMutateBinding}
                    onClick={reconfirmMutationIntent}
                  >
                    {g(lang, 'bindingReconfirmAction')}
                  </Button>
                }
              >
                <p className={styles.bannerText}>
                  {g(
                    lang,
                    conflict
                      ? 'bindingConflictReconfirmHelp'
                      : intentInvalidatedByStale && !intentDrifted
                        ? 'bindingStaleInvalidatedHelp'
                        : 'bindingDriftHelp'
                  )}
                </p>
                <p className={styles.bannerText} data-testid="gov-unbind-drift-baseline">
                  {`${g(lang, 'bindingDriftBaseline')}: ${baselineSummary}`}
                </p>
                <p className={styles.bannerText} data-testid="gov-unbind-drift-latest">
                  {`${g(lang, 'bindingDriftLatest')}: ${latestSummary}`}
                </p>
              </Banner>
            )}
          </div>
        </Modal>
      )}
    </div>
  );
}
