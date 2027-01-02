import { useEffect, useMemo, useRef, useState } from 'react';
import { SectionActionFooter } from '@/components/common/SectionActionFooter';
import { DrawerNotice } from '@/components/common/WorkspaceDrawer';
import { Button } from '@/components/ui/Button';
import { Input } from '@/components/ui/Input';
import { Skeleton } from '@/components/ui/Skeleton';
import { ToggleSwitch } from '@/components/ui/ToggleSwitch';
import { IconChevronDown, IconChevronUp, IconRotateCcw, IconTriangleAlert } from '@/components/ui/icons';
import { governanceText } from '@/i18n/governanceWorkspace';
import { useNotificationStore } from '@/stores';
import {
  formatGovernanceError,
  type GlobalConfigView,
  type GovernanceApi,
  type GovernanceStatusView,
} from '../governanceApi';
import {
  buildGlobalConfigPayload,
  formatDurationSeconds,
  globalConfigToDraft,
  parseOptionalPositiveInt,
  serializeGlobalDraft,
  type GlobalConfigDraft,
} from './governanceModel';
import { AccessFields } from './components/AccessFields';
import styles from './governance.module.scss';

export interface GlobalProtectionTabProps {
  lang: string;
  api: GovernanceApi;
  config: GlobalConfigView | null;
  status: GovernanceStatusView | null;
  loading: boolean;
  canWrite: boolean;
  onSaved: (next: GlobalConfigView) => void;
  onRestoreEpochBumped: () => void;
  onDirtyChange: (dirty: boolean) => void;
  onUnauthorized: () => void;
}

export function GlobalProtectionTab({
  lang,
  api,
  config,
  status,
  loading,
  canWrite,
  onSaved,
  onRestoreEpochBumped,
  onDirtyChange,
  onUnauthorized,
}: GlobalProtectionTabProps) {
  const showConfirmation = useNotificationStore((s) => s.showConfirmation);
  const showNotification = useNotificationStore((s) => s.showNotification);

  const [draft, setDraft] = useState<GlobalConfigDraft | null>(null);
  const [baseline, setBaseline] = useState('');
  const [draftBaseRevision, setDraftBaseRevision] = useState<number | null>(null);
  const [showAdvancedTraffic, setShowAdvancedTraffic] = useState(false);
  const [showRecovery, setShowRecovery] = useState(false);
  const [errors, setErrors] = useState<Record<string, string>>({});
  const [submitError, setSubmitError] = useState<string | null>(null);
  const [saving, setSaving] = useState(false);
  const [bumpingEpoch, setBumpingEpoch] = useState(false);
  const [minRestoreEpochInput, setMinRestoreEpochInput] = useState('');
  const [restoreEpochAck, setRestoreEpochAck] = useState(false);
  const [restoreEpochError, setRestoreEpochError] = useState<string | null>(null);
  const apiRef = useRef(api);
  apiRef.current = api;
  const configRef = useRef(config);
  configRef.current = config;
  const canWriteRef = useRef(canWrite);
  const writeGenRef = useRef(0);
  if (canWriteRef.current !== canWrite) {
    canWriteRef.current = canWrite;
    writeGenRef.current += 1;
  }
  const currentRestoreEpoch = status?.restoreEpoch ?? 0;
  const currentRestoreEpochRef = useRef(currentRestoreEpoch);
  currentRestoreEpochRef.current = currentRestoreEpoch;
  const mountedRef = useRef(true);
  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  // Sync draft when server config first loads or updates cleanly.
  // Never clobber a dirty draft OR advance draftBaseRevision behind the admin's back (CAS safety).
  useEffect(() => {
    if (!config) return;
    const next = globalConfigToDraft(config);
    const nextSer = serializeGlobalDraft(next);
    setDraft((prev) => {
      if (prev && serializeGlobalDraft(prev) !== baseline) {
        return prev;
      }
      setBaseline(nextSer);
      setDraftBaseRevision(config.revision);
      const hasAdv = Boolean(
        next.globalBurst ||
          next.globalRps ||
          next.globalRpsBurst ||
          next.ipBurst ||
          next.ipRps ||
          next.ipRpsBurst ||
          next.ipMaxConcurrent ||
          next.invalidKeyBurst ||
          next.maxWsConnections ||
          next.queueMaxDepth ||
          next.queueTimeoutMs
      );
      if (hasAdv) setShowAdvancedTraffic(true);
      return next;
    });
  }, [config]); // eslint-disable-line react-hooks/exhaustive-deps

  const isDirty = useMemo(() => {
    if (!draft || !canWrite) return false;
    return serializeGlobalDraft(draft) !== baseline;
  }, [draft, baseline, canWrite]);

  // Reset restore-epoch form when current epoch changes or write capability is lost.
  useEffect(() => {
    setMinRestoreEpochInput(String(currentRestoreEpoch + 1));
    setRestoreEpochAck(false);
    setRestoreEpochError(null);
  }, [currentRestoreEpoch, canWrite]);

  // When write capability is lost, reset displayed values to committed server config
  // so unsaved draft edits never remain visible in read-only mode.
  useEffect(() => {
    if (!canWrite && config) {
      const committed = globalConfigToDraft(config);
      setDraft(committed);
      setBaseline(serializeGlobalDraft(committed));
      setDraftBaseRevision(config.revision);
      setErrors({});
      setSubmitError(null);
    }
  }, [canWrite, config]);

  useEffect(() => {
    onDirtyChange(isDirty);
    return () => onDirtyChange(false);
  }, [isDirty, onDirtyChange]);

  const anomalySentence = useMemo(() => {
    if (!draft || !draft.anomalyEnabled) return governanceText(lang, 'anomalyBanDisabledNote');
    const thr = parseOptionalPositiveInt(draft.anomalyThreshold);
    const win = parseOptionalPositiveInt(draft.anomalyWindowSeconds);
    const dur = parseOptionalPositiveInt(draft.anomalyBanDurationSeconds);
    if (!thr || !win || !dur || Number.isNaN(thr) || Number.isNaN(win) || Number.isNaN(dur)) {
      return governanceText(lang, 'anomalyBanDesc');
    }
    return governanceText(lang, 'anomalyBanPreview', {
      threshold: thr,
      window: formatDurationSeconds(win, lang),
      duration: formatDurationSeconds(dur, lang),
    });
  }, [draft, lang]);

  async function handleSave() {
    if (!canWrite || !draft || !config || saving) return;
    const activeApi = api;
    setSubmitError(null);
    const expectedRev = draftBaseRevision ?? config.revision;
    const built = buildGlobalConfigPayload(draft, expectedRev, lang);
    if (Object.keys(built.errors).length > 0 || !built.request) {
      setErrors(built.errors);
      return;
    }
    setErrors({});
    setSaving(true);
    try {
      const updated = await activeApi.updateGlobalConfig(built.request);
      if (!mountedRef.current || activeApi !== apiRef.current) return;
      // Reconcile both child and parent from the exact same winning revision so
      // a concurrent newer GET never diverges from the displayed child draft.
      const latestParent = configRef.current;
      const winning =
        latestParent && latestParent.revision > updated.revision ? latestParent : updated;
      const nextDraft = globalConfigToDraft(winning);
      setDraft(nextDraft);
      setBaseline(serializeGlobalDraft(nextDraft));
      setDraftBaseRevision(winning.revision);
      showNotification(governanceText(lang, 'globalSavedToast'), 'success');
      onSaved(winning);
    } catch (err: unknown) {
      if (!mountedRef.current || activeApi !== apiRef.current) return;
      if (err && typeof err === 'object' && 'kind' in err && err.kind === 'authentication') {
        onUnauthorized();
        return;
      }
      setSubmitError(formatGovernanceError(err, lang));
    } finally {
      if (mountedRef.current && activeApi === apiRef.current) setSaving(false);
    }
  }

  function handleReset() {
    if (!config) return;
    const reset = globalConfigToDraft(config);
    setDraft(reset);
    setBaseline(serializeGlobalDraft(reset));
    setDraftBaseRevision(config.revision);
    setErrors({});
    setSubmitError(null);
  }

  function handleBumpRestoreEpoch() {
    if (!canWrite || bumpingEpoch || !restoreEpochAck) return;
    const trimmed = minRestoreEpochInput.trim();
    const parsedMin = Number(trimmed);
    if (!/^\d+$/.test(trimmed) || !Number.isSafeInteger(parsedMin) || parsedMin <= currentRestoreEpoch) {
      setRestoreEpochError(
        governanceText(lang, 'restoreEpochMinError', { current: currentRestoreEpoch })
      );
      return;
    }
    setRestoreEpochError(null);
    const activeApi = api;
    const capturedEpoch = currentRestoreEpoch;
    const capturedWriteGen = writeGenRef.current;
    showConfirmation({
      title: governanceText(lang, 'bumpRestoreEpochConfirmTitle', { epoch: parsedMin }),
      message: governanceText(lang, 'bumpRestoreEpochConfirmMsg', { epoch: parsedMin }),
      confirmText: governanceText(lang, 'confirm'),
      cancelText: governanceText(lang, 'cancel'),
      variant: 'danger',
      onConfirm: async () => {
        if (
          !mountedRef.current ||
          activeApi !== apiRef.current ||
          capturedWriteGen !== writeGenRef.current ||
          capturedEpoch !== currentRestoreEpochRef.current ||
          !canWriteRef.current
        ) {
          return;
        }
        setBumpingEpoch(true);
        try {
          const res = await activeApi.bumpRestoreEpoch(parsedMin);
          if (
            !mountedRef.current ||
            activeApi !== apiRef.current ||
            capturedWriteGen !== writeGenRef.current
          ) {
            return;
          }
          setRestoreEpochAck(false);
          showNotification(
            governanceText(lang, 'bumpRestoreEpochSuccess', { epoch: res.restoreEpoch }),
            'success'
          );
          onRestoreEpochBumped();
        } catch (err: unknown) {
          if (!mountedRef.current || activeApi !== apiRef.current) return;
          if (err && typeof err === 'object' && 'kind' in err && err.kind === 'authentication') {
            onUnauthorized();
            return;
          }
          showNotification(formatGovernanceError(err, lang), 'error');
        } finally {
          if (mountedRef.current && activeApi === apiRef.current) setBumpingEpoch(false);
        }
      },
    });
  }

  if (!draft && loading) {
    return (
      <div className={styles.configCard} data-testid="global-config-skeleton">
        <div className={styles.skeletonSurface}>
          <Skeleton height={36} />
          <Skeleton height={44} />
          <Skeleton height={44} />
          <Skeleton height={44} />
        </div>
      </div>
    );
  }

  if (!draft || !config) {
    return null;
  }

  const controlsDisabled = saving || !canWrite;
  function patch(partial: Partial<GlobalConfigDraft>) {
    if (!canWrite) return;
    setDraft((prev) => (prev ? { ...prev, ...partial } : prev));
  }

  return (
    <div className={styles.configStack} data-testid="global-protection-tab">
      {isDirty && draftBaseRevision !== null && config.revision !== draftBaseRevision ? (
        <DrawerNotice
          tone="warning"
          icon={<IconTriangleAlert size={16} />}
          testId="global-revision-drift-notice"
        >
          {governanceText(lang, 'globalConflictBanner', {
            remote: config.revision,
            base: draftBaseRevision,
          })}
        </DrawerNotice>
      ) : null}

      {submitError ? (
        <DrawerNotice tone="danger" icon={<IconTriangleAlert size={16} />}>
          {submitError}
        </DrawerNotice>
      ) : null}

      {/* Card 1: Global Traffic Guardrails (P3 Flat Row Dividers) */}
      <section className={styles.configCard}>
        <div className={styles.panelHeader}>
          <div className={styles.panelHeaderText}>
            <h3 className={styles.panelTitle}>{governanceText(lang, 'globalTrafficTitle')}</h3>
            <p className={styles.panelDesc}>{governanceText(lang, 'globalTrafficDesc')}</p>
          </div>
        </div>

        <div className={styles.settingRows}>
          <div className={styles.settingRow}>
            <div className={styles.settingRowText}>
              <span className={styles.settingRowTitle}>
                {governanceText(lang, 'fieldGlobalRpm')}
              </span>
            </div>
            <div className={styles.settingRowControl}>
              <Input
                type="text"
                inputMode="numeric"
                value={draft.globalRpm}
                disabled={controlsDisabled}
                placeholder={governanceText(lang, 'placeholderUnlimited')}
                aria-label={governanceText(lang, 'fieldGlobalRpm')}
                onChange={(e) => patch({ globalRpm: e.target.value })}
              />
            </div>
          </div>

          <div className={styles.settingRow}>
            <div className={styles.settingRowText}>
              <span className={styles.settingRowTitle}>{governanceText(lang, 'fieldIpRpm')}</span>
            </div>
            <div className={styles.settingRowControl}>
              <Input
                type="text"
                inputMode="numeric"
                value={draft.ipRpm}
                disabled={controlsDisabled}
                placeholder={governanceText(lang, 'placeholderUnlimited')}
                aria-label={governanceText(lang, 'fieldIpRpm')}
                onChange={(e) => patch({ ipRpm: e.target.value })}
              />
            </div>
          </div>

          <div className={styles.settingRow}>
            <div className={styles.settingRowText}>
              <span className={styles.settingRowTitle}>
                {governanceText(lang, 'fieldGlobalConcurrent')}
              </span>
            </div>
            <div className={styles.settingRowControl}>
              <Input
                type="text"
                inputMode="numeric"
                value={draft.maxConcurrentRequests}
                disabled={controlsDisabled}
                placeholder={governanceText(lang, 'placeholderUnlimited')}
                aria-label={governanceText(lang, 'fieldGlobalConcurrent')}
                onChange={(e) => patch({ maxConcurrentRequests: e.target.value })}
              />
            </div>
          </div>

          <div className={styles.settingRow}>
            <div className={styles.settingRowText}>
              <span className={styles.settingRowTitle}>
                {governanceText(lang, 'fieldMaxBodyMb')}
              </span>
            </div>
            <div className={styles.settingRowControl}>
              <Input
                type="text"
                inputMode="decimal"
                value={draft.maxRequestBodyMb}
                disabled={controlsDisabled}
                placeholder={governanceText(lang, 'placeholderUnlimited')}
                aria-label={governanceText(lang, 'fieldMaxBodyMb')}
                onChange={(e) => patch({ maxRequestBodyMb: e.target.value })}
              />
            </div>
          </div>

          <div className={styles.settingRow}>
            <div className={styles.settingRowText}>
              <span className={styles.settingRowTitle}>
                {governanceText(lang, 'fieldInvalidKeyRpm')}
              </span>
            </div>
            <div className={styles.settingRowControl}>
              <Input
                type="text"
                inputMode="numeric"
                value={draft.invalidKeyRpm}
                disabled={controlsDisabled}
                placeholder={governanceText(lang, 'placeholderUnlimited')}
                aria-label={governanceText(lang, 'fieldInvalidKeyRpm')}
                onChange={(e) => patch({ invalidKeyRpm: e.target.value })}
              />
            </div>
          </div>
        </div>

        <div className={styles.cardBodyPadded}>
          <button
            type="button"
            className={styles.expandLink}
            onClick={() => setShowAdvancedTraffic((v) => !v)}
          >
            {showAdvancedTraffic ? <IconChevronUp size={14} /> : <IconChevronDown size={14} />}
            {governanceText(
              lang,
              showAdvancedTraffic ? 'advancedTrafficHide' : 'advancedTrafficShow'
            )}
          </button>

          {showAdvancedTraffic ? (
            <div className={styles.ruleGridThree}>
              <div className={styles.fieldGroup}>
                <span className={styles.fieldLabel}>
                  {governanceText(lang, 'fieldGlobalBurst')}
                </span>
                <Input
                  type="text"
                  inputMode="numeric"
                  value={draft.globalBurst}
                  disabled={controlsDisabled}
                  aria-label={governanceText(lang, 'fieldGlobalBurst')}
                  placeholder={governanceText(lang, 'placeholderUnlimited')}
                  onChange={(e) => patch({ globalBurst: e.target.value })}
                />
              </div>
              <div className={styles.fieldGroup}>
                <span className={styles.fieldLabel}>{governanceText(lang, 'fieldGlobalRps')}</span>
                <Input
                  type="text"
                  inputMode="numeric"
                  value={draft.globalRps}
                  disabled={controlsDisabled}
                  aria-label={governanceText(lang, 'fieldGlobalRps')}
                  placeholder={governanceText(lang, 'placeholderUnlimited')}
                  onChange={(e) => patch({ globalRps: e.target.value })}
                />
              </div>
              <div className={styles.fieldGroup}>
                <span className={styles.fieldLabel}>
                  {governanceText(lang, 'fieldGlobalRpsBurst')}
                </span>
                <Input
                  type="text"
                  inputMode="numeric"
                  value={draft.globalRpsBurst}
                  disabled={controlsDisabled}
                  aria-label={governanceText(lang, 'fieldGlobalRpsBurst')}
                  placeholder={governanceText(lang, 'placeholderUnlimited')}
                  onChange={(e) => patch({ globalRpsBurst: e.target.value })}
                />
              </div>
              <div className={styles.fieldGroup}>
                <span className={styles.fieldLabel}>{governanceText(lang, 'fieldIpBurst')}</span>
                <Input
                  type="text"
                  inputMode="numeric"
                  value={draft.ipBurst}
                  disabled={controlsDisabled}
                  aria-label={governanceText(lang, 'fieldIpBurst')}
                  placeholder={governanceText(lang, 'placeholderUnlimited')}
                  onChange={(e) => patch({ ipBurst: e.target.value })}
                />
              </div>
              <div className={styles.fieldGroup}>
                <span className={styles.fieldLabel}>{governanceText(lang, 'fieldIpRps')}</span>
                <Input
                  type="text"
                  inputMode="numeric"
                  value={draft.ipRps}
                  disabled={controlsDisabled}
                  aria-label={governanceText(lang, 'fieldIpRps')}
                  placeholder={governanceText(lang, 'placeholderUnlimited')}
                  onChange={(e) => patch({ ipRps: e.target.value })}
                />
              </div>
              <div className={styles.fieldGroup}>
                <span className={styles.fieldLabel}>
                  {governanceText(lang, 'fieldIpRpsBurst')}
                </span>
                <Input
                  type="text"
                  inputMode="numeric"
                  value={draft.ipRpsBurst}
                  disabled={controlsDisabled}
                  aria-label={governanceText(lang, 'fieldIpRpsBurst')}
                  placeholder={governanceText(lang, 'placeholderUnlimited')}
                  onChange={(e) => patch({ ipRpsBurst: e.target.value })}
                />
              </div>
              <div className={styles.fieldGroup}>
                <span className={styles.fieldLabel}>
                  {governanceText(lang, 'fieldIpConcurrent')}
                </span>
                <Input
                  type="text"
                  inputMode="numeric"
                  value={draft.ipMaxConcurrent}
                  disabled={controlsDisabled}
                  aria-label={governanceText(lang, 'fieldIpConcurrent')}
                  placeholder={governanceText(lang, 'placeholderUnlimited')}
                  onChange={(e) => patch({ ipMaxConcurrent: e.target.value })}
                />
              </div>
              <div className={styles.fieldGroup}>
                <span className={styles.fieldLabel}>
                  {governanceText(lang, 'fieldInvalidKeyBurst')}
                </span>
                <Input
                  type="text"
                  inputMode="numeric"
                  value={draft.invalidKeyBurst}
                  disabled={controlsDisabled}
                  aria-label={governanceText(lang, 'fieldInvalidKeyBurst')}
                  placeholder={governanceText(lang, 'placeholderUnlimited')}
                  onChange={(e) => patch({ invalidKeyBurst: e.target.value })}
                />
              </div>
              <div className={styles.fieldGroup}>
                <span className={styles.fieldLabel}>{governanceText(lang, 'fieldMaxWs')}</span>
                <Input
                  type="text"
                  inputMode="numeric"
                  value={draft.maxWsConnections}
                  disabled={controlsDisabled}
                  aria-label={governanceText(lang, 'fieldMaxWs')}
                  placeholder={governanceText(lang, 'placeholderUnlimited')}
                  onChange={(e) => patch({ maxWsConnections: e.target.value })}
                />
              </div>
              <div className={styles.fieldGroup}>
                <span className={styles.fieldLabel}>
                  {governanceText(lang, 'fieldQueueDepth')}
                </span>
                <Input
                  type="text"
                  inputMode="numeric"
                  value={draft.queueMaxDepth}
                  disabled={controlsDisabled}
                  aria-label={governanceText(lang, 'fieldQueueDepth')}
                  placeholder={governanceText(lang, 'placeholderUnlimited')}
                  onChange={(e) => patch({ queueMaxDepth: e.target.value })}
                />
              </div>
              <div className={styles.fieldGroup}>
                <span className={styles.fieldLabel}>
                  {governanceText(lang, 'fieldQueueTimeoutMs')}
                </span>
                <Input
                  type="text"
                  inputMode="numeric"
                  value={draft.queueTimeoutMs}
                  disabled={controlsDisabled}
                  aria-label={governanceText(lang, 'fieldQueueTimeoutMs')}
                  placeholder={governanceText(lang, 'placeholderUnlimited')}
                  onChange={(e) => patch({ queueTimeoutMs: e.target.value })}
                />
              </div>
            </div>
          ) : null}

          {errors.traffic ? (
            <span className={styles.fieldError} role="alert">
              {errors.traffic}
            </span>
          ) : null}
        </div>
      </section>

      {/* Card 2: Anomaly IP Auto-Ban */}
      <section className={styles.configCard}>
        <div className={styles.panelHeader}>
          <div className={styles.panelHeaderText}>
            <h3 className={styles.panelTitle}>{governanceText(lang, 'anomalyBanTitle')}</h3>
            <p className={styles.panelDesc}>{governanceText(lang, 'anomalyBanDesc')}</p>
          </div>
          <ToggleSwitch
            checked={draft.anomalyEnabled}
            disabled={controlsDisabled}
            ariaLabel={governanceText(lang, 'anomalyBanTitle')}
            onChange={(anomalyEnabled) => patch({ anomalyEnabled })}
          />
        </div>

        {draft.anomalyEnabled ? (
          <div className={styles.cardBodyPadded}>
            <div className={styles.previewBox}>
              <span className={styles.previewLabel}>
                {governanceText(lang, 'livePreviewLabel')}
              </span>
              <span className={styles.previewText}>{anomalySentence}</span>
            </div>

            <div className={styles.ruleGridThree}>
              <div className={styles.fieldGroup}>
                <span className={styles.fieldLabel}>
                  {governanceText(lang, 'fieldFailureThreshold')}
                </span>
                <Input
                  type="text"
                  inputMode="numeric"
                  value={draft.anomalyThreshold}
                  disabled={controlsDisabled}
                  aria-label={governanceText(lang, 'fieldFailureThreshold')}
                  onChange={(e) => patch({ anomalyThreshold: e.target.value })}
                />
              </div>
              <div className={styles.fieldGroup}>
                <span className={styles.fieldLabel}>
                  {governanceText(lang, 'fieldWindowSeconds')}
                </span>
                <Input
                  type="text"
                  inputMode="numeric"
                  value={draft.anomalyWindowSeconds}
                  disabled={controlsDisabled}
                  aria-label={governanceText(lang, 'fieldWindowSeconds')}
                  onChange={(e) => patch({ anomalyWindowSeconds: e.target.value })}
                />
              </div>
              <div className={styles.fieldGroup}>
                <span className={styles.fieldLabel}>
                  {governanceText(lang, 'fieldBanDurationSeconds')}
                </span>
                <Input
                  type="text"
                  inputMode="numeric"
                  value={draft.anomalyBanDurationSeconds}
                  disabled={controlsDisabled}
                  aria-label={governanceText(lang, 'fieldBanDurationSeconds')}
                  onChange={(e) => patch({ anomalyBanDurationSeconds: e.target.value })}
                />
              </div>
            </div>

            <div className={styles.ruleGrid}>
              <div className={styles.fieldGroup}>
                <span className={styles.fieldLabel}>
                  {governanceText(lang, 'fieldExemptCidrs')}
                </span>
                <textarea
                  className={styles.compactTextarea}
                  value={draft.anomalyExemptCidrsRaw}
                  disabled={controlsDisabled}
                  aria-label={governanceText(lang, 'fieldExemptCidrs')}
                  placeholder={governanceText(lang, 'fieldExemptCidrsPlaceholder')}
                  onChange={(e) => patch({ anomalyExemptCidrsRaw: e.target.value })}
                />
              </div>
              <div className={styles.fieldGroup}>
                <span className={styles.fieldLabel}>
                  {governanceText(lang, 'fieldMaxTrackedIps')}
                </span>
                <Input
                  type="text"
                  inputMode="numeric"
                  value={draft.anomalyMaxTrackedIps}
                  disabled={controlsDisabled}
                  aria-label={governanceText(lang, 'fieldMaxTrackedIps')}
                  placeholder="4096"
                  onChange={(e) => patch({ anomalyMaxTrackedIps: e.target.value })}
                />
              </div>
            </div>

            {errors.anomaly ? (
              <span className={styles.fieldError} role="alert">
                {errors.anomaly}
              </span>
            ) : null}
          </div>
        ) : null}
      </section>

      {/* Card 3: Global Access Boundaries + Permanent Save Footer */}
      <section className={styles.configCard}>
        <div className={styles.panelHeader}>
          <div className={styles.panelHeaderText}>
            <h3 className={styles.panelTitle}>{governanceText(lang, 'globalAccessTitle')}</h3>
            <p className={styles.panelDesc}>{governanceText(lang, 'globalAccessDesc')}</p>
          </div>
        </div>

        <div className={styles.cardBodyPadded}>
          <AccessFields
            lang={lang}
            ipAccess={draft.ipAccess}
            onIpAccessChange={(ipAccess) => patch({ ipAccess })}
            endpointAccess={draft.endpointAccess}
            onEndpointAccessChange={(endpointAccess) => patch({ endpointAccess })}
            scheduleAccess={draft.scheduleAccess}
            onScheduleAccessChange={(scheduleAccess) => patch({ scheduleAccess })}
            errors={errors}
            disabled={controlsDisabled}
          />
        </div>

        {canWrite ? (
          <SectionActionFooter
            testId="global-config-footer"
            status={
              isDirty
                ? governanceText(lang, 'globalDirtyStatus')
                : governanceText(lang, 'globalCleanStatus', { revision: config.revision })
            }
          >
            <Button
              type="button"
              variant="secondary"
              size="sm"
              disabled={!isDirty || saving}
              onClick={handleReset}
            >
              {governanceText(lang, 'reset')}
            </Button>
            <Button
              type="button"
              variant="primary"
              size="sm"
              loading={saving}
              disabled={!isDirty || saving}
              onClick={() => void handleSave()}
              data-testid="global-config-save-btn"
            >
              {governanceText(lang, saving ? 'saving' : 'save')}
            </Button>
          </SectionActionFooter>
        ) : null}
      </section>

      {/* Card 4: Low-Frequency Recovery Maintenance (Collapsed by Default) */}
      <section className={styles.configCard}>
        <div className={styles.panelHeader}>
          <div className={styles.panelHeaderText}>
            <h3 className={styles.panelTitle}>{governanceText(lang, 'globalRecoveryTitle')}</h3>
            <p className={styles.panelDesc}>{governanceText(lang, 'globalRecoveryDesc')}</p>
          </div>
          <Button
            type="button"
            variant="ghost"
            size="sm"
            onClick={() => setShowRecovery((v) => !v)}
            data-testid="toggle-recovery-section-btn"
          >
            {showRecovery ? <IconChevronUp size={15} /> : <IconChevronDown size={15} />}
          </Button>
        </div>

        {showRecovery ? (
          <div className={styles.cardBodyPadded}>
            <div className={styles.fieldHint}>
              {governanceText(lang, 'restoreEpochLabel')}: #{currentRestoreEpoch} ·{' '}
              {governanceText(lang, 'revisionLabel')} #{config.revision}
            </div>
            <div className={styles.fieldGrid2}>
              <div className={styles.fieldGroup}>
                <span className={styles.fieldLabel}>
                  {governanceText(lang, 'restoreEpochMinLabel')}
                </span>
                <Input
                  type="text"
                  inputMode="numeric"
                  value={minRestoreEpochInput}
                  disabled={controlsDisabled || bumpingEpoch}
                  aria-label={governanceText(lang, 'restoreEpochMinLabel')}
                  onChange={(e) => {
                    setMinRestoreEpochInput(e.target.value);
                    setRestoreEpochError(null);
                  }}
                  data-testid="global-restore-epoch-min-input"
                />
                {restoreEpochError ? (
                  <span className={styles.fieldError}>{restoreEpochError}</span>
                ) : null}
              </div>
            </div>
            <label className={styles.checkboxRow}>
              <input
                type="checkbox"
                checked={restoreEpochAck}
                disabled={controlsDisabled || bumpingEpoch}
                onChange={(e) => setRestoreEpochAck(e.target.checked)}
                data-testid="global-restore-epoch-ack"
              />
              <span>{governanceText(lang, 'restoreEpochAckLabel')}</span>
            </label>
            <div className={styles.inlineActions}>
              <Button
                type="button"
                variant="danger"
                size="sm"
                loading={bumpingEpoch}
                disabled={controlsDisabled || bumpingEpoch || !restoreEpochAck}
                onClick={handleBumpRestoreEpoch}
                data-testid="bump-restore-epoch-btn"
              >
                <IconRotateCcw size={14} />
                {governanceText(lang, 'bumpRestoreEpochBtn')}
              </Button>
            </div>
          </div>
        ) : null}
      </section>
    </div>
  );
}
