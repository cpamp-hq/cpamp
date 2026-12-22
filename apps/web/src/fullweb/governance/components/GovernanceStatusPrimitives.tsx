import { useId, type ReactNode } from 'react';
import {
  DrawerStatusPill,
  type DrawerStatusTone,
} from '@/components/common/WorkspaceDrawer';
import { IconChevronDown } from '@/components/ui/icons';
import { governanceMetricKey, governanceText as g } from '../../../i18n/governanceWorkspace';
import type {
  GovernanceMetric,
  GovernanceState,
  GovernanceWatermarkState,
  QuotaRuleView,
} from '../../governanceApi';
import { formatQuotaLimit } from '../governanceFormat';
import { formatTimestampCompact, ruleFieldsToIntentMode } from '../governanceIntent';
import styles from '../governance.module.scss';

export function GovernanceStatePill({
  state,
  lang,
  testId,
}: {
  state: GovernanceState;
  lang: string;
  testId?: string;
}) {
  const tone: DrawerStatusTone = state === 'active' ? 'success' : 'neutral';
  const label = state === 'active' ? g(lang, 'active') : g(lang, 'disabled');
  return (
    <DrawerStatusPill dot tone={tone} testId={testId}>
      {label}
    </DrawerStatusPill>
  );
}

export function RuleIntentBadge({
  rule,
  lang,
  testId,
}: {
  rule: Pick<QuotaRuleView, 'enforcement' | 'action' | 'durability'>;
  lang: string;
  testId?: string;
}) {
  const mode = ruleFieldsToIntentMode(rule);
  let tone: DrawerStatusTone;
  let label: string;
  switch (mode) {
    case 'observe':
      tone = 'info';
      label = g(lang, 'uxIntentBadgeObserve');
      break;
    case 'soft_block':
      tone = 'warning';
      label = g(lang, 'uxIntentBadgeSoft');
      break;
    case 'hard_runtime':
      tone = 'danger';
      label = g(lang, 'uxIntentBadgeHardRuntime');
      break;
    case 'hard_durable':
      tone = 'danger';
      label = g(lang, 'uxIntentBadgeHardDurable');
      break;
  }
  return (
    <DrawerStatusPill dot tone={tone} testId={testId}>
      {label}
    </DrawerStatusPill>
  );
}

export function WatermarkStatusPill({
  state,
  lang,
  testId,
}: {
  state: GovernanceWatermarkState;
  lang: string;
  testId?: string;
}) {
  let tone: DrawerStatusTone;
  let label: string;
  switch (state) {
    case 'current':
      tone = 'success';
      label = g(lang, 'watermarkCurrent');
      break;
    case 'warming':
      tone = 'warning';
      label = g(lang, 'watermarkWarming');
      break;
    case 'lagging':
      tone = 'warning';
      label = g(lang, 'watermarkLagging');
      break;
    case 'disconnected':
      tone = 'danger';
      label = g(lang, 'watermarkDisconnected');
      break;
    case 'gap':
      tone = 'danger';
      label = g(lang, 'watermarkGap');
      break;
    default:
      tone = 'neutral';
      label = g(lang, 'watermarkUnknown');
      break;
  }
  return (
    <DrawerStatusPill dot tone={tone} testId={testId}>
      {label}
    </DrawerStatusPill>
  );
}

export function QuotaProgressBar({
  metric,
  used,
  limit,
  remaining,
  thresholdReached,
  softHoldActive,
  nextResetAtMs,
  lang,
}: {
  metric: GovernanceMetric;
  used?: number;
  limit: number;
  remaining?: number;
  thresholdReached?: boolean;
  softHoldActive?: boolean;
  nextResetAtMs?: number;
  lang: string;
}) {
  const safeUsed = used !== undefined && Number.isFinite(used) ? Math.max(0, used) : 0;
  const safeLimit = Number.isFinite(limit) && limit > 0 ? limit : 0;
  const ratio = safeLimit > 0 ? safeUsed / safeLimit : 0;
  const percent = Math.min(100, Math.max(0, ratio * 100));
  const isDanger = Boolean(thresholdReached || softHoldActive || ratio >= 1);
  const isWarning = !isDanger && ratio >= 0.8;

  const fillClass = [
    styles.progressFill,
    isDanger ? styles.progressFillDanger : isWarning ? styles.progressFillWarning : '',
  ]
    .filter(Boolean)
    .join(' ');

  const usedFormatted = used !== undefined ? formatQuotaLimit(metric, safeUsed) : g(lang, 'unknown');
  const limitFormatted = formatQuotaLimit(metric, safeLimit);
  const rightMeta = isDanger
    ? g(lang, 'uxKeyQuotaReached')
    : remaining !== undefined && Number.isFinite(remaining)
      ? g(lang, 'uxKeyQuotaRemaining', {
          remaining: formatQuotaLimit(metric, Math.max(0, remaining)),
        })
      : '';

  return (
    <div className={styles.progressWrap}>
      <div className={styles.progressHeader}>
        <span>{g(lang, 'uxKeyQuotaUsedOf', { used: usedFormatted, limit: limitFormatted })}</span>
        {rightMeta ? <span>{rightMeta}</span> : null}
      </div>
      <div
        className={styles.progressTrack}
        role="progressbar"
        aria-label={g(lang, 'uxQuotaProgressLabel', {
          metric: g(lang, governanceMetricKey(metric)),
        })}
        aria-valuemin={0}
        aria-valuemax={safeLimit}
        aria-valuenow={used !== undefined ? safeUsed : undefined}
      >
        <div className={fillClass} style={{ width: `${percent}%` }} />
      </div>
      {nextResetAtMs !== undefined && nextResetAtMs > 0 ? (
        <div className={styles.progressMeta}>
          <span>
            {g(lang, 'uxKeyQuotaNextReset', {
              time: formatTimestampCompact(nextResetAtMs, lang),
            })}
          </span>
        </div>
      ) : null}
    </div>
  );
}

export function CollapsibleSection({
  title,
  summary,
  badge,
  open,
  onToggle,
  testId,
  children,
}: {
  title: ReactNode;
  summary?: ReactNode;
  badge?: ReactNode;
  open: boolean;
  onToggle: () => void;
  testId?: string;
  children: ReactNode;
}) {
  const panelId = useId();
  const chevronClass = [styles.collapsibleChevron, open ? styles.collapsibleChevronOpen : '']
    .filter(Boolean)
    .join(' ');

  return (
    <div className={styles.collapsible} data-testid={testId}>
      <button
        type="button"
        className={styles.collapsibleTrigger}
        aria-expanded={open}
        aria-controls={panelId}
        onClick={onToggle}
        data-testid={testId ? `${testId}-trigger` : undefined}
      >
        <span className={styles.collapsibleTriggerLeft}>
          <span className={styles.collapsibleTriggerTitle}>{title}</span>
          {summary ? <span className={styles.collapsibleTriggerSummary}>{summary}</span> : null}
        </span>
        <span className={styles.inlineActions}>
          {badge}
          <IconChevronDown size={16} className={chevronClass} />
        </span>
      </button>
      <div
        id={panelId}
        className={styles.collapsibleBody}
        hidden={!open}
        data-testid={testId ? `${testId}-panel` : undefined}
      >
        {open ? children : null}
      </div>
    </div>
  );
}
