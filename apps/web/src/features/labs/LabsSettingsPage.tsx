import { useCallback, useEffect, useMemo, useState } from 'react';
import { useNavigate } from 'react-router-dom';
import { useTranslation } from 'react-i18next';
import { PageControlBar } from '@/components/common/PageControlBar';
import { Button } from '@/components/ui/Button';
import { EmptyState } from '@/components/ui/EmptyState';
import { LoadingSpinner } from '@/components/ui/LoadingSpinner';
import { Modal } from '@/components/ui/Modal';
import { ToggleSwitch } from '@/components/ui/ToggleSwitch';
import {
  IconCheck,
  IconChevronRight,
  IconCopy,
  IconExternalLink,
  IconRefreshCw,
  IconTriangleAlert,
} from '@/components/ui/icons';
import { useHeaderRefresh } from '@/hooks/useHeaderRefresh';
import { useNotificationStore } from '@/stores';
import { copyToClipboard } from '@/utils/clipboard';
import { buildLabFeedbackTemplate, type LabFeedbackTemplate } from './feedback';
import { useLabsAuthority } from './LabsAuthorityContext';
import type { LabFeatureManifest, LabFeatureState, LabLifecycle } from './types';
import styles from './LabsSettingsPage.module.scss';

interface LabsFeatureEntry {
  readonly manifest: LabFeatureManifest;
  readonly state: LabFeatureState | null;
}

const LIFECYCLE_PILL_CLASS: Record<LabLifecycle, string> = {
  experimental: 'status-pill is-warning',
  beta: 'status-pill is-info',
  stable: 'status-pill is-success',
  deprecated: 'status-pill is-danger',
};

function resolveEffectivePillClass(state: LabFeatureState | null): string {
  if (!state || !state.supported) return 'status-pill is-danger';
  if (state.effective) return 'status-pill is-success';
  if (state.enabled) return 'status-pill is-warning';
  return 'status-pill';
}

function resolveEffectiveLabelKey(state: LabFeatureState | null): string {
  if (!state || !state.supported) return 'labs.status.unsupported';
  if (state.effective) return 'labs.status.effective';
  if (state.enabled && !state.configured) return 'labs.status.needs_config';
  if (state.enabled) return 'labs.status.blocked';
  return 'labs.status.disabled';
}

export function LabsSettingsPage() {
  const { t, i18n } = useTranslation();
  const navigate = useNavigate();
  const authority = useLabsAuthority();
  const { showNotification, showConfirmation } = useNotificationStore();

  const [refreshing, setRefreshing] = useState(false);
  const [feedbackModal, setFeedbackModal] = useState<{
    featureName: string;
    template: LabFeedbackTemplate;
  } | null>(null);
  const [copiedFeedback, setCopiedFeedback] = useState(false);

  const handleRefresh = useCallback(async () => {
    if (!authority?.available) return;
    setRefreshing(true);
    try {
      await authority.refreshAll({ force: true });
    } finally {
      setRefreshing(false);
    }
  }, [authority]);

  useHeaderRefresh(handleRefresh, Boolean(authority?.available));

  useEffect(() => {
    if (authority?.available && authority.status === 'idle') {
      void authority.refreshAll();
    }
  }, [authority]);
  const entries = useMemo<LabsFeatureEntry[]>(() => {
    if (!authority?.available) return [];
    const manifests = authority.registry.list();
    if (manifests.length === 0) return [];
    return manifests.map((manifest) => ({
      manifest,
      state: authority.featuresById[manifest.id] ?? null,
    }));
  }, [authority]);

  const effectiveCount = useMemo(
    () => entries.filter((entry) => entry.state?.effective === true).length,
    [entries]
  );

  const executeToggle = useCallback(
    async (entry: LabsFeatureEntry, nextEnabled: boolean) => {
      if (!authority?.available) return;
      const result = await authority.setFeatureEnabled(entry.manifest.id, nextEnabled);
      if (result.ok) {
        showNotification(
          t(nextEnabled ? 'labs.notifications.enabled' : 'labs.notifications.disabled', {
            name: t(entry.manifest.nameKey, { defaultValue: entry.manifest.id }),
          }),
          'success'
        );
        return;
      }
      if (result.error.kind === 'conflict') {
        showNotification(
          t(
            result.error.refreshed
              ? 'labs.errors.revision_conflict_refreshed'
              : 'labs.errors.revision_conflict_refresh_failed'
          ),
          'warning'
        );
      } else if (result.error.kind === 'precondition') {
        showNotification(t('labs.errors.precondition_required'), 'error');
      } else if (result.error.kind !== 'auth') {
        showNotification(t('labs.errors.toggle_failed'), 'error');
      }
    },
    [authority, showNotification, t]
  );

  const handleToggleChange = useCallback(
    (entry: LabsFeatureEntry, nextEnabled: boolean) => {
      if (nextEnabled && entry.manifest.requireEnableConfirm) {
        const featureName = t(entry.manifest.nameKey, { defaultValue: entry.manifest.id });
        showConfirmation({
          title: t('labs.confirm_enable_title', { name: featureName }),
          message: entry.manifest.enableConfirmKey
            ? t(entry.manifest.enableConfirmKey, { name: featureName })
            : t('labs.confirm_enable_message', { name: featureName }),
          confirmText: t('labs.confirm_enable_action'),
          cancelText: t('common.cancel'),
          onConfirm: () => {
            void executeToggle(entry, true);
          },
        });
        return;
      }
      void executeToggle(entry, nextEnabled);
    },
    [executeToggle, showConfirmation, t]
  );

  const handleOpenFeedback = useCallback(
    (entry: LabsFeatureEntry) => {
      const featureName = t(entry.manifest.nameKey, { defaultValue: entry.manifest.id });
      const state = entry.state;
      const template = buildLabFeedbackTemplate({
        featureId: entry.manifest.id,
        featureName,
        lifecycle: state?.lifecycle ?? entry.manifest.lifecycle,
        kind: state?.kind ?? entry.manifest.kind,
        supported: state?.supported ?? false,
        enabled: state?.enabled ?? false,
        configured: state?.configured ?? false,
        effective: state?.effective ?? false,
        runtimeState: state?.runtime_state,
        appVersion: typeof __APP_VERSION__ === 'string' ? __APP_VERSION__ : 'dev',
        language: i18n.resolvedLanguage || i18n.language,
      });
      setCopiedFeedback(false);
      setFeedbackModal({ featureName, template });
    },
    [i18n.language, i18n.resolvedLanguage, t]
  );

  const handleCopyFeedback = useCallback(async () => {
    if (!feedbackModal) return;
    const copied = await copyToClipboard(feedbackModal.template.body);
    if (copied) {
      setCopiedFeedback(true);
      showNotification(t('labs.feedback.copied'), 'success');
    } else {
      showNotification(t('labs.feedback.copy_failed'), 'error');
    }
  }, [feedbackModal, showNotification, t]);

  if (__PANEL_LITE__ || !authority || !authority.available) {
    return (
      <div className={styles.page} data-testid="labs-settings-unavailable">
        <section className={styles.workspaceCard}>
          <EmptyState
            variant="canvas"
            title={t('labs.unavailable.title')}
            description={t('labs.unavailable.description')}
          />
        </section>
      </div>
    );
  }

  const isInitialLoading =
    (authority.status === 'idle' || authority.status === 'loading') &&
    authority.featureOrder.length === 0;

  return (
    <div className={styles.page} data-testid="labs-settings-page">
      <PageControlBar
        testId="labs-control-bar"
        leading={
          <div className={styles.statusLead}>
            <span
              className={
                authority.loadError
                  ? 'status-pill is-danger'
                  : effectiveCount > 0
                    ? 'status-pill is-success'
                    : 'status-pill'
              }
            >
              <span className="status-dot" aria-hidden="true" />
              {authority.loadError
                ? t('labs.control_bar.status_error')
                : entries.length === 0
                  ? t('labs.control_bar.status_ready')
                  : t('labs.control_bar.status_summary', {
                      active: effectiveCount,
                      total: entries.length,
                    })}
            </span>
          </div>
        }
        actions={
          <Button
            variant="secondary"
            size="sm"
            onClick={() => void handleRefresh()}
            loading={refreshing || authority.status === 'loading'}
            data-testid="labs-refresh-button"
          >
            <IconRefreshCw size={15} />
            {t('common.refresh')}
          </Button>
        }
      />

      {authority.loadError ? (
        <div className={styles.alertBanner} role="alert" data-testid="labs-load-error">
          <div className={styles.alertBody}>
            <IconTriangleAlert size={16} aria-hidden="true" />
            <span>
              {authority.loadError.kind === 'precondition'
                ? t('labs.errors.precondition_required')
                : t('labs.errors.load_failed')}
            </span>
          </div>
          <Button variant="secondary" size="sm" onClick={() => void handleRefresh()}>
            {t('common.retry')}
          </Button>
        </div>
      ) : null}

      <section className={styles.workspaceCard}>
        <div className={styles.panelHeader}>
          <div className={styles.panelHeading}>
            <span className={styles.panelTitle}>{t('labs.catalog.title')}</span>
            <span className={styles.panelSubtitle}>{t('labs.catalog.subtitle')}</span>
          </div>
        </div>

        {isInitialLoading ? (
          <div className={styles.loadingWrap} data-testid="labs-loading">
            <LoadingSpinner />
            <span>{t('labs.loading')}</span>
          </div>
        ) : entries.length === 0 ? (
          <div className={styles.emptyContainer} data-testid="labs-empty-state">
            <EmptyState
              variant="canvas"
              title={t('labs.empty.title')}
              description={t('labs.empty.description')}
            />
            <div className={styles.principlesGrid}>
              <div className={styles.principleItem}>
                <span className={styles.principleTitle}>
                  {t('labs.empty.principle_independent_title')}
                </span>
                <span className={styles.principleDesc}>
                  {t('labs.empty.principle_independent_desc')}
                </span>
              </div>
              <div className={styles.principleItem}>
                <span className={styles.principleTitle}>
                  {t('labs.empty.principle_lifecycle_title')}
                </span>
                <span className={styles.principleDesc}>
                  {t('labs.empty.principle_lifecycle_desc')}
                </span>
              </div>
              <div className={styles.principleItem}>
                <span className={styles.principleTitle}>
                  {t('labs.empty.principle_exit_title')}
                </span>
                <span className={styles.principleDesc}>
                  {t('labs.empty.principle_exit_desc')}
                </span>
              </div>
            </div>
          </div>
        ) : (
          <div className={styles.featureList} data-testid="labs-feature-list">
            {entries.map((entry) => {
              const { manifest, state } = entry;
              const featureName = t(manifest.nameKey, { defaultValue: manifest.id });
              const featureDesc = t(manifest.descriptionKey, { defaultValue: '' });
              const lifecycle = state?.lifecycle ?? manifest.lifecycle;
              const kind = state?.kind ?? manifest.kind;
              const isPending = Boolean(authority.pendingById[manifest.id]);
              const mutationError = authority.mutationErrorById[manifest.id] ?? null;
              const toggleDisabled = isPending || !state || (!state.supported && !state.enabled);
              const canOpenPage = Boolean(
                manifest.routePath && manifest.loadComponent && state?.effective
              );

              return (
                <article
                  key={manifest.id}
                  className={styles.featureRow}
                  data-testid={`labs-feature-card-${manifest.id}`}
                >
                  <div className={styles.featureTop}>
                    <div className={styles.featureIdentity}>
                      <div className={styles.featureTitleLine}>
                        <span className={styles.featureName}>{featureName}</span>
                        <code className={styles.featureId}>{manifest.id}</code>
                        <span className={LIFECYCLE_PILL_CLASS[lifecycle]}>
                          <span className="status-dot" aria-hidden="true" />
                          {t(`labs.lifecycle.${lifecycle}`)}
                        </span>
                        <span className={styles.kindTag}>{t(`labs.kind.${kind}`)}</span>
                      </div>
                      {featureDesc ? (
                        <p className={styles.featureDescription}>{featureDesc}</p>
                      ) : null}
                      {manifest.dependenciesKey ? (
                        <p className={styles.featureHint}>{t(manifest.dependenciesKey)}</p>
                      ) : null}
                      {manifest.dataExitNoteKey ? (
                        <p className={styles.featureHint}>{t(manifest.dataExitNoteKey)}</p>
                      ) : null}
                    </div>

                    <div className={styles.toggleSlot}>
                      {isPending ? (
                        <span className={styles.toggleBusy}>{t('labs.saving')}</span>
                      ) : null}
                      <ToggleSwitch
                        checked={Boolean(state?.enabled)}
                        disabled={toggleDisabled}
                        onChange={(nextChecked) => handleToggleChange(entry, nextChecked)}
                        ariaLabel={t('labs.toggle_aria', { name: featureName })}
                      />
                    </div>
                  </div>

                  <div className={styles.statusStrip}>
                    <span className={resolveEffectivePillClass(state)}>
                      <span className="status-dot" aria-hidden="true" />
                      {t(resolveEffectiveLabelKey(state))}
                    </span>
                    <span
                      className={`${styles.metaChip} ${
                        state?.supported ? styles.metaChipPositive : styles.metaChipDanger
                      }`}
                    >
                      {t('labs.orthogonal.supported')}:{' '}
                      {state?.supported ? t('common.yes') : t('common.no')}
                    </span>
                    <span className={styles.metaChip}>
                      {t('labs.orthogonal.enabled')}:{' '}
                      {state?.enabled ? t('labs.state_on') : t('labs.state_off')}
                    </span>
                    <span
                      className={`${styles.metaChip} ${
                        state?.configured ? styles.metaChipPositive : styles.metaChipWarning
                      }`}
                    >
                      {t('labs.orthogonal.configured')}:{' '}
                      {state?.configured ? t('common.yes') : t('common.no')}
                    </span>
                    <span
                      className={`${styles.metaChip} ${
                        state?.effective
                          ? styles.metaChipPositive
                          : state?.enabled
                            ? styles.metaChipWarning
                            : ''
                      }`}
                    >
                      {t('labs.orthogonal.effective')}:{' '}
                      {state?.effective ? t('common.yes') : t('common.no')}
                    </span>
                    {state?.runtime_state ? (
                      <span className={styles.metaChip}>
                        {t('labs.orthogonal.runtime')}:{' '}
                        {t(`labs.runtime.${state.runtime_state}`)}
                      </span>
                    ) : null}
                    {state ? (
                      <span className={styles.metaChip}>
                        {t('labs.orthogonal.revision', { revision: state.revision })}
                      </span>
                    ) : null}
                  </div>

                  {state && !state.effective && state.reason ? (
                    <div
                      className={styles.reasonCallout}
                      data-testid={`labs-feature-reason-${manifest.id}`}
                    >
                      <IconTriangleAlert size={15} aria-hidden="true" />
                      <span>{state.reason}</span>
                    </div>
                  ) : null}

                  {mutationError ? (
                    <div
                      className={styles.conflictCallout}
                      role="alert"
                      data-testid={`labs-feature-error-${manifest.id}`}
                    >
                      <div className={styles.calloutBody}>
                        <IconTriangleAlert size={15} aria-hidden="true" />
                        <span>
                          {mutationError.kind === 'conflict'
                            ? t(
                                mutationError.refreshed
                                  ? 'labs.errors.revision_conflict_refreshed'
                                  : 'labs.errors.revision_conflict_refresh_failed'
                              )
                            : mutationError.kind === 'precondition'
                              ? t('labs.errors.precondition_required')
                              : t('labs.errors.toggle_failed')}
                        </span>
                      </div>
                      <Button
                        variant="ghost"
                        size="xs"
                        onClick={() => authority.clearMutationError(manifest.id)}
                      >
                        {t('common.close')}
                      </Button>
                    </div>
                  ) : null}

                  <div className={styles.featureActions}>
                    <Button
                      variant="secondary"
                      size="sm"
                      onClick={() => handleOpenFeedback(entry)}
                      data-testid={`labs-feedback-btn-${manifest.id}`}
                    >
                      <IconExternalLink size={14} />
                      {t('labs.actions.submit_feedback')}
                    </Button>
                    {canOpenPage && manifest.routePath ? (
                      <Button
                        variant="primary"
                        size="sm"
                        onClick={() => navigate(manifest.routePath!)}
                        data-testid={`labs-open-btn-${manifest.id}`}
                      >
                        {t('labs.actions.open_feature')}
                        <IconChevronRight size={14} />
                      </Button>
                    ) : null}
                  </div>
                </article>
              );
            })}
          </div>
        )}
      </section>

      <Modal
        open={Boolean(feedbackModal)}
        title={
          feedbackModal
            ? t('labs.feedback.modal_title', { name: feedbackModal.featureName })
            : ''
        }
        onClose={() => setFeedbackModal(null)}
        width={640}
        footer={
          <div className={styles.feedbackFooter}>
            <Button variant="secondary" size="sm" onClick={() => setFeedbackModal(null)}>
              {t('common.close')}
            </Button>
            <Button
              variant="secondary"
              size="sm"
              onClick={() => void handleCopyFeedback()}
              data-testid="labs-feedback-copy-btn"
            >
              {copiedFeedback ? <IconCheck size={14} /> : <IconCopy size={14} />}
              {copiedFeedback ? t('labs.feedback.copied_short') : t('labs.feedback.copy_template')}
            </Button>
            {feedbackModal ? (
              <a
                className="btn btn-primary btn-sm"
                href={feedbackModal.template.issueUrl}
                target="_blank"
                rel="noopener noreferrer"
                data-testid="labs-feedback-github-link"
              >
                <IconExternalLink size={14} />
                <span>{t('labs.feedback.open_github')}</span>
              </a>
            ) : null}
          </div>
        }
      >
        {feedbackModal ? (
          <div className={styles.feedbackModalBody}>
            <p className={styles.feedbackNotice}>{t('labs.feedback.privacy_notice')}</p>
            <pre className={styles.feedbackPreview} data-testid="labs-feedback-preview">
              {feedbackModal.template.body}
            </pre>
          </div>
        ) : null}
      </Modal>
    </div>
  );
}
