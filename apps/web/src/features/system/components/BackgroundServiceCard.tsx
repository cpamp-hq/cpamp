import { useId, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { Button } from '@/components/ui/Button';
import { Card } from '@/components/ui/Card';
import {
  IconActivity,
  IconChevronDown,
  IconChevronUp,
  IconInfo,
  IconRefreshCw,
} from '@/components/ui/icons';
import { Skeleton } from '@/components/ui/Skeleton';
import type {
  BackgroundServiceStatus,
  CapabilityDeclaration,
  CapabilityMatrix,
} from '../backgroundServiceApi';
import styles from './BackgroundServiceCard.module.scss';

export interface BackgroundServiceCardProps {
  status: BackgroundServiceStatus | null;
  loading: boolean;
  refreshing?: boolean;
  error: string;
  onRefresh?: () => void;
  variant?: 'card' | 'section';
}

type StatusTone = 'success' | 'info' | 'warning' | 'danger' | 'neutral';

function authoritativeStateTone(state: string): StatusTone {
  switch (state) {
    case 'registered-enabled':
      return 'success';
    case 'externally-managed':
    case 'transitioning':
      return 'info';
    case 'degraded':
    case 'unknown':
      return 'warning';
    case 'conflict':
      return 'danger';
    case 'registered-disabled':
    case 'unregistered':
    default:
      return 'neutral';
  }
}

function toneClass(tone: StatusTone): string {
  switch (tone) {
    case 'success':
      return styles.toneSuccess;
    case 'info':
      return styles.toneInfo;
    case 'warning':
      return styles.toneWarning;
    case 'danger':
      return styles.toneDanger;
    default:
      return styles.toneNeutral;
  }
}

function formatObservedAt(raw: string | undefined, locale: string): string {
  if (!raw) return '';
  const parsed = new Date(raw);
  if (Number.isNaN(parsed.getTime())) return raw;
  try {
    return parsed.toLocaleString(locale);
  } catch {
    return parsed.toISOString();
  }
}

const CAPABILITY_ORDER: Array<keyof CapabilityMatrix> = [
  'service_status_read',
  'autostart_write',
  'service_register',
  'service_takeover',
  'slot_update',
  'cpa_update',
];

export function BackgroundServiceCard({
  status,
  loading,
  refreshing,
  error,
  onRefresh,
  variant = 'card',
}: BackgroundServiceCardProps) {
  const { t, i18n } = useTranslation();
  const [detailsOpen, setDetailsOpen] = useState(false);
  const detailsId = useId();
  const isRefreshing = refreshing ?? loading;

  const stateKey = status?.authoritative_state || 'unknown';
  const scopeKey = status?.scope || 'unknown';
  const managerKey = status?.service_manager || 'unknown';
  const tone = authoritativeStateTone(stateKey);

  const autostartLabel =
    scopeKey === 'system'
      ? t('background_service.autostart_label_system')
      : scopeKey === 'user'
        ? t('background_service.autostart_label_user')
        : t('background_service.autostart_label_generic');

  const subtitle =
    managerKey === 'docker'
      ? t('background_service.subtitle_docker')
      : scopeKey === 'system'
        ? t('background_service.subtitle_system')
        : scopeKey === 'user'
          ? t('background_service.subtitle_user')
          : t('background_service.subtitle_default');

  const stateLabel = t(`background_service.state.${stateKey}`, {
    defaultValue: stateKey,
  });

  const policyRaw = status?.autostart_policy || 'unknown';
  const policyLabel = t(`background_service.policy.${policyRaw}`, {
    defaultValue: policyRaw,
  });

  const registrationRaw = status?.registration_state || 'unknown';
  const registrationLabel = t(`background_service.registration.${registrationRaw}`, {
    defaultValue: registrationRaw,
  });

  const runtimeRaw = status?.runtime_state || 'unknown';
  const runtimeLabel = t(`background_service.runtime.${runtimeRaw}`, {
    defaultValue: runtimeRaw,
  });

  const scopeLabel = t(`background_service.scope.${scopeKey}`, {
    defaultValue: scopeKey,
  });

  const managerLabel = t(`background_service.manager.${managerKey}`, {
    defaultValue: managerKey,
  });

  const profileRaw = status?.deployment_profile || 'unknown';
  const profileLabel = t(`background_service.profile.${profileRaw}`, {
    defaultValue: profileRaw,
  });

  const nonBooleanQualifier = (() => {
    const details = status?.os_details;
    if (!details) return '';
    if (details.unit_file_state && details.unit_file_state !== 'enabled' && details.unit_file_state !== 'disabled') {
      return `systemd: ${details.unit_file_state}`;
    }
    if (details.windows_start_type) {
      return details.windows_triggers
        ? t('background_service.qualifier_with_trigger', {
            value: `SCM: ${details.windows_start_type}`,
          })
        : `SCM: ${details.windows_start_type}`;
    }
    if (details.launchd_domain) {
      const parts = [details.launchd_domain];
      if (details.keep_alive && details.keep_alive !== 'unset') {
        parts.push(
          t(`background_service.qualifier_keep_alive_${details.keep_alive}`, {
            defaultValue: `KeepAlive=${details.keep_alive}`,
          })
        );
      }
      if (details.launchd_disabled === true) {
        parts.push(t('background_service.qualifier_launchd_disabled'));
      }
      return parts.join(' · ');
    }
    return '';
  })();

  const noticeClass =
    stateKey === 'conflict'
      ? `${styles.noticeBox} ${styles.noticeDanger}`
      : stateKey === 'degraded' || stateKey === 'unknown'
        ? `${styles.noticeBox} ${styles.noticeWarn}`
        : styles.noticeBox;

  const renderCapabilityStatus = (cap: CapabilityDeclaration) => {
    if (cap.supported && cap.read_only) {
      return (
        <span className={`${styles.capPill} ${styles.capReadOnly}`}>
          {t('background_service.capability_status_read_only')}
        </span>
      );
    }
    if (cap.supported) {
      return (
        <span className={`${styles.capPill} ${styles.capSupported}`}>
          {t('background_service.capability_status_supported')}
        </span>
      );
    }
    if (cap.read_only) {
      return (
        <span className={`${styles.capPill} ${styles.capUnavailable}`}>
          {t('background_service.capability_status_read_only_locked')}
        </span>
      );
    }
    return (
      <span className={`${styles.capPill} ${styles.capUnavailable}`}>
        {t('background_service.capability_status_unavailable')}
      </span>
    );
  };

  const body = (
    <div className={styles.cardBody} data-testid="background-service-card">
      <div className={styles.header}>
        <div className={styles.heading}>
          <div className={styles.iconBox} aria-hidden="true">
            <IconActivity size={18} />
          </div>
          <div className={styles.titles}>
            <h2>{t('background_service.title')}</h2>
            <p>{subtitle}</p>
          </div>
        </div>
        <div className={styles.headerControls}>
          {status && (
            <span
              className={`${styles.statusPill} ${toneClass(tone)}`}
              data-testid="background-service-state-badge"
            >
              <span className={styles.statusDot} aria-hidden="true" />
              {stateLabel}
            </span>
          )}
          <span className={styles.readonlyBadge} data-testid="background-service-readonly-badge">
            {t('background_service.read_only_badge')}
          </span>
          {onRefresh && (
            <Button
              variant="secondary"
              size="sm"
              onClick={onRefresh}
              loading={isRefreshing}
              disabled={isRefreshing}
              data-testid="background-service-refresh-btn"
            >
              <IconRefreshCw size={14} />
              {t('common.refresh')}
            </Button>
          )}
        </div>
      </div>

      {loading && !status ? (
        <div
          className={styles.skeletonList}
          role="status"
          aria-label={t('common.loading')}
          data-testid="background-service-skeleton"
        >
          <Skeleton width="100%" height={20} radius="xs" row={0} />
          <Skeleton width="85%" height={20} radius="xs" row={1} />
          <Skeleton width="70%" height={20} radius="xs" row={2} />
        </div>
      ) : !status ? (
        <div
          className={`${styles.noticeBox} ${styles.noticeWarn}`}
          role="status"
          data-testid="background-service-unavailable"
        >
          <div className={styles.errorRow}>
            <span>{error ? t('background_service.load_failed') : t('background_service.unavailable')}</span>
            {onRefresh && (
              <Button variant="secondary" size="sm" onClick={onRefresh} disabled={isRefreshing}>
                {t('common.refresh')}
              </Button>
            )}
          </div>
        </div>
      ) : (
        <>
          {error && (
            <div
              className={`${styles.noticeBox} ${styles.noticeWarn}`}
              role="status"
              data-testid="background-service-stale-warning"
            >
              <span>{t('background_service.refresh_failed_stale')}</span>
            </div>
          )}
          <div className={styles.summaryList}>
            <div className={styles.summaryRow}>
              <div className={styles.summaryLabelBlock}>
                <span className={styles.summaryLabel} data-testid="background-service-autostart-label">
                  {autostartLabel}
                </span>
                <span className={styles.summaryHint}>{t('background_service.policy_hint')}</span>
              </div>
              <div className={styles.summaryValueGroup}>
                <span className={styles.summaryValue} data-testid="background-service-policy-value">
                  {policyLabel}
                </span>
                {nonBooleanQualifier && (
                  <span className={styles.rawTag} data-testid="background-service-os-qualifier">
                    {nonBooleanQualifier}
                  </span>
                )}
              </div>
            </div>

            <div className={styles.summaryRow}>
              <div className={styles.summaryLabelBlock}>
                <span className={styles.summaryLabel}>
                  {t('background_service.registration_label')}
                </span>
              </div>
              <div className={styles.summaryValueGroup}>
                <span className={styles.summaryValue}>{registrationLabel}</span>
              </div>
            </div>

            <div className={styles.summaryRow}>
              <div className={styles.summaryLabelBlock}>
                <span className={styles.summaryLabel}>{t('background_service.runtime_label')}</span>
              </div>
              <div className={styles.summaryValueGroup}>
                <span className={styles.summaryValue}>{runtimeLabel}</span>
              </div>
            </div>

            <div className={styles.summaryRow}>
              <div className={styles.summaryLabelBlock}>
                <span className={styles.summaryLabel}>{t('background_service.scope_label')}</span>
              </div>
              <div className={styles.summaryValueGroup}>
                <span className={styles.summaryValue} data-testid="background-service-scope-value">
                  {scopeLabel}
                </span>
                <span className={styles.rawTag}>{managerLabel}</span>
              </div>
            </div>
          </div>

          <div className={noticeClass} data-testid="background-service-readonly-notice">
            <div className={styles.noticeTitle}>
              <IconInfo size={14} aria-hidden="true" />
              <span>
                {t(
                  `background_service.reason.${status.capabilities.autostart_write.reason}`,
                  {
                    defaultValue: t('background_service.read_only_explanation'),
                  }
                )}
              </span>
            </div>
            {status.manual_guidance && status.manual_guidance.length > 0 && (
              <ul className={styles.guidanceList}>
                {status.manual_guidance.map((code) => (
                  <li key={code}>
                    {t(`background_service.guidance.${code}`, { defaultValue: code })}
                  </li>
                ))}
              </ul>
            )}
          </div>

          <div className={styles.diagnosticsFooter}>
            <button
              type="button"
              className={styles.disclosureButton}
              aria-expanded={detailsOpen}
              aria-controls={detailsId}
              onClick={() => setDetailsOpen((prev) => !prev)}
              data-testid="background-service-diagnostics-toggle"
            >
              {detailsOpen ? <IconChevronUp size={14} /> : <IconChevronDown size={14} />}
              {detailsOpen
                ? t('background_service.hide_diagnostics')
                : t('background_service.show_diagnostics')}
            </button>
            {status.observed_at && (
              <span className={styles.observedAt}>
                {t('background_service.observed_at', {
                  time: formatObservedAt(status.observed_at, i18n.language),
                })}
              </span>
            )}
          </div>

          {detailsOpen && (
            <div
              id={detailsId}
              className={styles.diagnosticsPanel}
              data-testid="background-service-diagnostics-panel"
            >
              <div className={styles.diagnosticsSection}>
                <h3>{t('background_service.diagnostics_environment_title')}</h3>
                <div className={styles.kvList}>
                  <div className={styles.kvRow}>
                    <span className={styles.kvKey}>{t('background_service.profile_label')}</span>
                    <span className={styles.kvVal}>{profileLabel}</span>
                  </div>
                  <div className={styles.kvRow}>
                    <span className={styles.kvKey}>{t('background_service.platform_label')}</span>
                    <span className={`${styles.kvVal} ${styles.mono}`}>{status.host_platform}</span>
                  </div>
                  <div className={styles.kvRow}>
                    <span className={styles.kvKey}>{t('background_service.manager_label')}</span>
                    <span className={styles.kvVal}>{managerLabel}</span>
                  </div>
                  {status.service_identifier && (
                    <div className={styles.kvRow}>
                      <span className={styles.kvKey}>
                        {t('background_service.identifier_label')}
                      </span>
                      <span className={`${styles.kvVal} ${styles.mono}`}>
                        {status.service_identifier}
                      </span>
                    </div>
                  )}
                  {status.os_details.load_state && (
                    <div className={styles.kvRow}>
                      <span className={styles.kvKey}>{t('background_service.os_load_state')}</span>
                      <span className={`${styles.kvVal} ${styles.mono}`}>
                        {status.os_details.load_state}
                      </span>
                    </div>
                  )}
                  {status.os_details.unit_file_state && (
                    <div className={styles.kvRow}>
                      <span className={styles.kvKey}>
                        {t('background_service.os_unit_file_state')}
                      </span>
                      <span className={`${styles.kvVal} ${styles.mono}`}>
                        {status.os_details.unit_file_state}
                      </span>
                    </div>
                  )}
                  {(status.os_details.active_state || status.os_details.sub_state) && (
                    <div className={styles.kvRow}>
                      <span className={styles.kvKey}>
                        {t('background_service.os_active_state')}
                      </span>
                      <span className={`${styles.kvVal} ${styles.mono}`}>
                        {[status.os_details.active_state, status.os_details.sub_state]
                          .filter(Boolean)
                          .join(' / ')}
                      </span>
                    </div>
                  )}
                  {status.os_details.fragment_path && (
                    <div className={styles.kvRow}>
                      <span className={styles.kvKey}>
                        {t('background_service.os_fragment_path')}
                      </span>
                      <span className={`${styles.kvVal} ${styles.mono}`}>
                        {status.os_details.fragment_path}
                      </span>
                    </div>
                  )}
                  {status.os_details.drop_in_paths && status.os_details.drop_in_paths.length > 0 && (
                    <div className={styles.kvRow}>
                      <span className={styles.kvKey}>{t('background_service.os_drop_ins')}</span>
                      <span className={`${styles.kvVal} ${styles.mono}`}>
                        {status.os_details.drop_in_paths.join(', ')}
                      </span>
                    </div>
                  )}
                  {status.os_details.aliases && status.os_details.aliases.length > 0 && (
                    <div className={styles.kvRow}>
                      <span className={styles.kvKey}>{t('background_service.os_aliases')}</span>
                      <span className={`${styles.kvVal} ${styles.mono}`}>
                        {status.os_details.aliases.join(', ')}
                      </span>
                    </div>
                  )}
                  {status.os_details.also_units && status.os_details.also_units.length > 0 && (
                    <div className={styles.kvRow}>
                      <span className={styles.kvKey}>{t('background_service.os_also_units')}</span>
                      <span className={`${styles.kvVal} ${styles.mono}`}>
                        {status.os_details.also_units.join(', ')}
                      </span>
                    </div>
                  )}
                  {status.os_details.launchd_domain && (
                    <div className={styles.kvRow}>
                      <span className={styles.kvKey}>
                        {t('background_service.os_launchd_domain')}
                      </span>
                      <span className={`${styles.kvVal} ${styles.mono}`}>
                        {status.os_details.launchd_domain}
                      </span>
                    </div>
                  )}
                  {status.os_details.plist_path && (
                    <div className={styles.kvRow}>
                      <span className={styles.kvKey}>{t('background_service.os_plist_path')}</span>
                      <span className={`${styles.kvVal} ${styles.mono}`}>
                        {status.os_details.plist_path}
                      </span>
                    </div>
                  )}
                  {status.os_details.windows_start_type && (
                    <div className={styles.kvRow}>
                      <span className={styles.kvKey}>
                        {t('background_service.os_windows_start_type')}
                      </span>
                      <span className={`${styles.kvVal} ${styles.mono}`}>
                        {status.os_details.windows_start_type}
                      </span>
                    </div>
                  )}
                  {status.os_details.conflict_identifiers &&
                    status.os_details.conflict_identifiers.length > 0 && (
                      <div className={styles.kvRow}>
                        <span className={styles.kvKey}>
                          {t('background_service.os_conflict_identifiers')}
                        </span>
                        <span className={`${styles.kvVal} ${styles.mono}`}>
                          {status.os_details.conflict_identifiers.join(', ')}
                        </span>
                      </div>
                    )}
                  {status.os_details.notes && status.os_details.notes.length > 0 && (
                    <div className={styles.kvRow}>
                      <span className={styles.kvKey}>{t('background_service.os_notes')}</span>
                      <span className={styles.kvVal}>
                        {status.os_details.notes
                          .map((note) =>
                            t(`background_service.note.${note}`, { defaultValue: note })
                          )
                          .join(' · ')}
                      </span>
                    </div>
                  )}
                </div>
              </div>

              <div className={styles.diagnosticsSection}>
                <h3>{t('background_service.capabilities_title')}</h3>
                <div className={styles.capList} data-testid="background-service-capabilities">
                  {CAPABILITY_ORDER.map((capKey) => {
                    const cap = status.capabilities[capKey];
                    if (!cap) return null;
                    return (
                      <div key={capKey} className={styles.capRow}>
                        <div className={styles.capMeta}>
                          <span className={styles.capName}>
                            {t(`background_service.capability.${capKey}`)}
                          </span>
                          <span className={styles.capReason}>
                            {t(`background_service.reason.${cap.reason}`, {
                              defaultValue: cap.reason,
                            })}
                          </span>
                        </div>
                        <div className={styles.capBadgeGroup}>
                          {cap.scope && cap.scope !== 'none' && cap.scope !== 'unknown' && (
                            <span className={styles.rawTag}>
                              {t(`background_service.scope.${cap.scope}`, {
                                defaultValue: cap.scope,
                              })}
                            </span>
                          )}
                          {renderCapabilityStatus(cap)}
                        </div>
                      </div>
                    );
                  })}
                </div>
              </div>
            </div>
          )}
        </>
      )}
    </div>
  );

  if (variant === 'section') {
    return (
      <section className="card" data-testid="system-background-service-card">
        {body}
      </section>
    );
  }

  return <Card>{body}</Card>;
}
