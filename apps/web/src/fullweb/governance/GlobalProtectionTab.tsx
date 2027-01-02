import {
  forwardRef,
  useCallback,
  useEffect,
  useImperativeHandle,
  useMemo,
  useRef,
  useState,
} from 'react';
import { FloatingActionDock } from '@/components/common/FloatingActionDock';
import { DrawerNotice } from '@/components/common/WorkspaceDrawer';
import { Button } from '@/components/ui/Button';
import { Input } from '@/components/ui/Input';
import { Skeleton } from '@/components/ui/Skeleton';
import { ToggleSwitch } from '@/components/ui/ToggleSwitch';
import {
  IconActivity,
  IconChevronDown,
  IconChevronUp,
  IconRotateCcw,
  IconShield,
  IconSlidersHorizontal,
  IconTriangleAlert,
} from '@/components/ui/icons';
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

export interface GlobalProtectionTabHandle {
  save: () => void;
  reset: () => void;
}

export interface GlobalProtectionTabProps {
  lang: string;
  api: GovernanceApi;
  config: GlobalConfigView | null;
  status: GovernanceStatusView | null;
  loading: boolean;
  canWrite: boolean;
  visible?: boolean;
  onSaved: (next: GlobalConfigView) => void;
  onRestoreEpochBumped: () => void;
  onDirtyChange: (dirty: boolean) => void;
  onSavingChange?: (saving: boolean) => void;
  onUnauthorized: () => void;
}

export const GlobalProtectionTab = forwardRef<GlobalProtectionTabHandle, GlobalProtectionTabProps>(
  function GlobalProtectionTab(
    {
      lang,
      api,
      config,
      status,
      loading,
      canWrite,
      visible = true,
      onSaved,
      onRestoreEpochBumped,
      onDirtyChange,
      onSavingChange,
      onUnauthorized,
    },
    ref
  ) {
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
    // Keep advanced traffic collapsed by default so the page stays calm and scannable.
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
        return next;
      });
    }, [config]); // eslint-disable-line react-hooks/exhaustive-deps

    const isDirty = useMemo(() => {
      if (!draft || !canWrite) return false;
      return serializeGlobalDraft(draft) !== baseline;
    }, [draft, baseline, canWrite]);

    useEffect(() => {
      setMinRestoreEpochInput(String(currentRestoreEpoch + 1));
      setRestoreEpochAck(false);
      setRestoreEpochError(null);
    }, [currentRestoreEpoch, canWrite]);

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

    useEffect(() => {
      onSavingChange?.(saving);
      return () => onSavingChange?.(false);
    }, [saving, onSavingChange]);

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

    const handleSave = useCallback(async () => {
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
    }, [
      api,
      canWrite,
      config,
      draft,
      draftBaseRevision,
      lang,
      onSaved,
      onUnauthorized,
      saving,
      showNotification,
    ]);

    const handleReset = useCallback(() => {
      if (!config) return;
      const reset = globalConfigToDraft(config);
      setDraft(reset);
      setBaseline(serializeGlobalDraft(reset));
      setDraftBaseRevision(config.revision);
      setErrors({});
      setSubmitError(null);
    }, [config]);

    useImperativeHandle(
      ref,
      () => ({
        save: () => {
          void handleSave();
        },
        reset: handleReset,
      }),
      [handleReset, handleSave]
    );

    function handleBumpRestoreEpoch() {
      if (!canWrite || bumpingEpoch || !restoreEpochAck) return;
      const trimmed = minRestoreEpochInput.trim();
      const parsedMin = Number(trimmed);
      if (
        !/^\d+$/.test(trimmed) ||
        !Number.isSafeInteger(parsedMin) ||
        parsedMin <= currentRestoreEpoch
      ) {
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

    const advValues = [
      draft.globalBurst,
      draft.globalRps,
      draft.globalRpsBurst,
      draft.ipBurst,
      draft.ipRps,
      draft.ipRpsBurst,
      draft.ipMaxConcurrent,
      draft.invalidKeyBurst,
      draft.maxWsConnections,
      draft.queueMaxDepth,
      draft.queueTimeoutMs,
    ];
    const configuredAdvGlobalCount = [
      draft.globalBurst,
      draft.globalRps,
      draft.globalRpsBurst,
      draft.invalidKeyBurst,
    ].filter((v) => v.trim().length > 0).length;
    const configuredAdvIpCount = [
      draft.ipBurst,
      draft.ipRps,
      draft.ipRpsBurst,
      draft.ipMaxConcurrent,
    ].filter((v) => v.trim().length > 0).length;
    const configuredAdvConnCount = [
      draft.maxWsConnections,
      draft.queueMaxDepth,
      draft.queueTimeoutMs,
    ].filter((v) => v.trim().length > 0).length;
    const configuredAdvCount = advValues.filter((v) => v.trim().length > 0).length;
    const configuredBaseTrafficCount = [
      draft.globalRpm,
      draft.ipRpm,
      draft.invalidKeyRpm,
      draft.maxConcurrentRequests,
      draft.maxRequestBodyMb,
    ].filter((v) => v.trim().length > 0).length;
    const totalTrafficConfigured = configuredBaseTrafficCount + configuredAdvCount;
    const activeAccessCount =
      (draft.ipAccess.enabled ? 1 : 0) +
      (draft.endpointAccess.enabled ? 1 : 0) +
      (draft.scheduleAccess.enabled ? 1 : 0);

    const renderUnit = (key: Parameters<typeof governanceText>[1]) => (
      <span className={styles.inputUnit}>{governanceText(lang, key)}</span>
    );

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

        {/* Card 1: Global Traffic Guardrails — Compact Structured Grid + Collapsible Advanced */}
        <section className={styles.configCard}>
          <div className={styles.panelHeader}>
            <div className={styles.panelHeaderLeading}>
              <span
                className={[
                  styles.entityIconTile,
                  totalTrafficConfigured > 0 ? styles.iconTileInfo : styles.iconTileNeutral,
                ].join(' ')}
                aria-hidden="true"
              >
                <IconActivity size={17} />
              </span>
              <div className={styles.panelHeaderText}>
                <div className={styles.panelTitleRow}>
                  <h3 className={styles.panelTitle}>{governanceText(lang, 'globalTrafficTitle')}</h3>
                </div>
                <p className={styles.panelDesc}>{governanceText(lang, 'globalTrafficDesc')}</p>
              </div>
            </div>
            {totalTrafficConfigured > 0 ? (
              <span className={styles.quietCountTag}>
                {governanceText(lang, 'globalTrafficConfiguredCount', {
                  count: totalTrafficConfigured,
                })}
              </span>
            ) : null}
          </div>

          <div className={styles.cardBodyPadded}>
            <div className={styles.globalGridThree}>
              <div className={styles.fieldGroup}>
                <span className={styles.fieldLabel}>{governanceText(lang, 'fieldGlobalRpm')}</span>
                <Input
                  type="text"
                  inputMode="numeric"
                  className={styles.monoNumericInput}
                  value={draft.globalRpm}
                  disabled={controlsDisabled}
                  placeholder={governanceText(lang, 'placeholderUnlimited')}
                  aria-label={governanceText(lang, 'fieldGlobalRpm')}
                  rightElement={renderUnit('unitRpm')}
                  onChange={(e) => patch({ globalRpm: e.target.value })}
                />
              </div>

              <div className={styles.fieldGroup}>
                <span className={styles.fieldLabel}>{governanceText(lang, 'fieldIpRpm')}</span>
                <Input
                  type="text"
                  inputMode="numeric"
                  className={styles.monoNumericInput}
                  value={draft.ipRpm}
                  disabled={controlsDisabled}
                  placeholder={governanceText(lang, 'placeholderUnlimited')}
                  aria-label={governanceText(lang, 'fieldIpRpm')}
                  rightElement={renderUnit('unitRpm')}
                  onChange={(e) => patch({ ipRpm: e.target.value })}
                />
              </div>

              <div className={styles.fieldGroup}>
                <span className={styles.fieldLabel}>
                  {governanceText(lang, 'fieldInvalidKeyRpm')}
                </span>
                <Input
                  type="text"
                  inputMode="numeric"
                  className={styles.monoNumericInput}
                  value={draft.invalidKeyRpm}
                  disabled={controlsDisabled}
                  placeholder={governanceText(lang, 'placeholderUnlimited')}
                  aria-label={governanceText(lang, 'fieldInvalidKeyRpm')}
                  rightElement={renderUnit('unitRpm')}
                  onChange={(e) => patch({ invalidKeyRpm: e.target.value })}
                />
              </div>
            </div>

            <div className={styles.globalGridTwo}>
              <div className={styles.fieldGroup}>
                <span className={styles.fieldLabel}>
                  {governanceText(lang, 'fieldGlobalConcurrent')}
                </span>
                <Input
                  type="text"
                  inputMode="numeric"
                  className={styles.monoNumericInput}
                  value={draft.maxConcurrentRequests}
                  disabled={controlsDisabled}
                  placeholder={governanceText(lang, 'placeholderUnlimited')}
                  aria-label={governanceText(lang, 'fieldGlobalConcurrent')}
                  rightElement={renderUnit('unitConcurrent')}
                  onChange={(e) => patch({ maxConcurrentRequests: e.target.value })}
                />
              </div>

              <div className={styles.fieldGroup}>
                <span className={styles.fieldLabel}>{governanceText(lang, 'fieldMaxBodyMb')}</span>
                <Input
                  type="text"
                  inputMode="decimal"
                  className={styles.monoNumericInput}
                  value={draft.maxRequestBodyMb}
                  disabled={controlsDisabled}
                  placeholder={governanceText(lang, 'placeholderUnlimited')}
                  aria-label={governanceText(lang, 'fieldMaxBodyMb')}
                  rightElement={renderUnit('unitMb')}
                  onChange={(e) => patch({ maxRequestBodyMb: e.target.value })}
                />
              </div>
            </div>

            <div className={styles.advToggleSection}>
              <button
                type="button"
                className={styles.advToggleBar}
                aria-expanded={showAdvancedTraffic}
                onClick={() => setShowAdvancedTraffic((v) => !v)}
                data-testid="global-advanced-traffic-toggle"
              >
                <span className={styles.advToggleLeading}>
                  {showAdvancedTraffic ? <IconChevronUp size={15} /> : <IconChevronDown size={15} />}
                  <span>
                    {governanceText(
                      lang,
                      showAdvancedTraffic ? 'advancedTrafficHide' : 'globalAdvTrafficShow'
                    )}
                  </span>
                </span>
                {configuredAdvCount > 0 ? (
                  <span className={styles.quietCountTag}>
                    {governanceText(lang, 'globalAdvTrafficConfigured', {
                      count: configuredAdvCount,
                    })}
                  </span>
                ) : null}
              </button>

              {showAdvancedTraffic ? (
                <div className={styles.advGroupsStack}>
                  <div className={styles.advGroupRow}>
                    <div className={styles.advGroupMeta}>
                      <div className={styles.advGroupHeader}>
                        <span
                          className={[
                            styles.advGroupAccent,
                            configuredAdvGlobalCount > 0 ? styles.advGroupAccentActive : '',
                          ]
                            .filter(Boolean)
                            .join(' ')}
                          aria-hidden="true"
                        />
                        <span className={styles.advGroupTitle}>
                          {governanceText(lang, 'globalAdvGroupGlobal')}
                        </span>
                        {configuredAdvGlobalCount > 0 ? (
                          <span className={styles.advGroupCount}>{configuredAdvGlobalCount}</span>
                        ) : null}
                      </div>
                      <p className={styles.advGroupDesc}>
                        {governanceText(lang, 'globalAdvGroupGlobalDesc')}
                      </p>
                    </div>
                    <div className={styles.globalGridFour}>
                      <div className={styles.fieldGroup}>
                        <span className={styles.fieldLabel}>
                          {governanceText(lang, 'fieldGlobalBurst')}
                        </span>
                        <Input
                          type="text"
                          inputMode="numeric"
                          className={styles.monoNumericInput}
                          value={draft.globalBurst}
                          disabled={controlsDisabled}
                          aria-label={governanceText(lang, 'fieldGlobalBurst')}
                          placeholder={governanceText(lang, 'placeholderUnlimited')}
                          rightElement={renderUnit('unitBurst')}
                          onChange={(e) => patch({ globalBurst: e.target.value })}
                        />
                      </div>
                      <div className={styles.fieldGroup}>
                        <span className={styles.fieldLabel}>
                          {governanceText(lang, 'fieldGlobalRps')}
                        </span>
                        <Input
                          type="text"
                          inputMode="numeric"
                          className={styles.monoNumericInput}
                          value={draft.globalRps}
                          disabled={controlsDisabled}
                          aria-label={governanceText(lang, 'fieldGlobalRps')}
                          placeholder={governanceText(lang, 'placeholderUnlimited')}
                          rightElement={renderUnit('unitRps')}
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
                          className={styles.monoNumericInput}
                          value={draft.globalRpsBurst}
                          disabled={controlsDisabled}
                          aria-label={governanceText(lang, 'fieldGlobalRpsBurst')}
                          placeholder={governanceText(lang, 'placeholderUnlimited')}
                          rightElement={renderUnit('unitBurst')}
                          onChange={(e) => patch({ globalRpsBurst: e.target.value })}
                        />
                      </div>
                      <div className={styles.fieldGroup}>
                        <span className={styles.fieldLabel}>
                          {governanceText(lang, 'fieldInvalidKeyBurst')}
                        </span>
                        <Input
                          type="text"
                          inputMode="numeric"
                          className={styles.monoNumericInput}
                          value={draft.invalidKeyBurst}
                          disabled={controlsDisabled}
                          aria-label={governanceText(lang, 'fieldInvalidKeyBurst')}
                          placeholder={governanceText(lang, 'placeholderUnlimited')}
                          rightElement={renderUnit('unitBurst')}
                          onChange={(e) => patch({ invalidKeyBurst: e.target.value })}
                        />
                      </div>
                    </div>
                  </div>

                  <div className={styles.advGroupRow}>
                    <div className={styles.advGroupMeta}>
                      <div className={styles.advGroupHeader}>
                        <span
                          className={[
                            styles.advGroupAccent,
                            configuredAdvIpCount > 0 ? styles.advGroupAccentActive : '',
                          ]
                            .filter(Boolean)
                            .join(' ')}
                          aria-hidden="true"
                        />
                        <span className={styles.advGroupTitle}>
                          {governanceText(lang, 'globalAdvGroupIp')}
                        </span>
                        {configuredAdvIpCount > 0 ? (
                          <span className={styles.advGroupCount}>{configuredAdvIpCount}</span>
                        ) : null}
                      </div>
                      <p className={styles.advGroupDesc}>
                        {governanceText(lang, 'globalAdvGroupIpDesc')}
                      </p>
                    </div>
                    <div className={styles.globalGridFour}>
                      <div className={styles.fieldGroup}>
                        <span className={styles.fieldLabel}>
                          {governanceText(lang, 'fieldIpBurst')}
                        </span>
                        <Input
                          type="text"
                          inputMode="numeric"
                          className={styles.monoNumericInput}
                          value={draft.ipBurst}
                          disabled={controlsDisabled}
                          aria-label={governanceText(lang, 'fieldIpBurst')}
                          placeholder={governanceText(lang, 'placeholderUnlimited')}
                          rightElement={renderUnit('unitBurst')}
                          onChange={(e) => patch({ ipBurst: e.target.value })}
                        />
                      </div>
                      <div className={styles.fieldGroup}>
                        <span className={styles.fieldLabel}>
                          {governanceText(lang, 'fieldIpRps')}
                        </span>
                        <Input
                          type="text"
                          inputMode="numeric"
                          className={styles.monoNumericInput}
                          value={draft.ipRps}
                          disabled={controlsDisabled}
                          aria-label={governanceText(lang, 'fieldIpRps')}
                          placeholder={governanceText(lang, 'placeholderUnlimited')}
                          rightElement={renderUnit('unitRps')}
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
                          className={styles.monoNumericInput}
                          value={draft.ipRpsBurst}
                          disabled={controlsDisabled}
                          aria-label={governanceText(lang, 'fieldIpRpsBurst')}
                          placeholder={governanceText(lang, 'placeholderUnlimited')}
                          rightElement={renderUnit('unitBurst')}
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
                          className={styles.monoNumericInput}
                          value={draft.ipMaxConcurrent}
                          disabled={controlsDisabled}
                          aria-label={governanceText(lang, 'fieldIpConcurrent')}
                          placeholder={governanceText(lang, 'placeholderUnlimited')}
                          rightElement={renderUnit('unitConcurrent')}
                          onChange={(e) => patch({ ipMaxConcurrent: e.target.value })}
                        />
                      </div>
                    </div>
                  </div>

                  <div className={styles.advGroupRow}>
                    <div className={styles.advGroupMeta}>
                      <div className={styles.advGroupHeader}>
                        <span
                          className={[
                            styles.advGroupAccent,
                            configuredAdvConnCount > 0 ? styles.advGroupAccentActive : '',
                          ]
                            .filter(Boolean)
                            .join(' ')}
                          aria-hidden="true"
                        />
                        <span className={styles.advGroupTitle}>
                          {governanceText(lang, 'globalAdvGroupConn')}
                        </span>
                        {configuredAdvConnCount > 0 ? (
                          <span className={styles.advGroupCount}>{configuredAdvConnCount}</span>
                        ) : null}
                      </div>
                      <p className={styles.advGroupDesc}>
                        {governanceText(lang, 'globalAdvGroupConnDesc')}
                      </p>
                    </div>
                    <div className={styles.globalGridThree}>
                      <div className={styles.fieldGroup}>
                        <span className={styles.fieldLabel}>
                          {governanceText(lang, 'fieldMaxWs')}
                        </span>
                        <Input
                          type="text"
                          inputMode="numeric"
                          className={styles.monoNumericInput}
                          value={draft.maxWsConnections}
                          disabled={controlsDisabled}
                          aria-label={governanceText(lang, 'fieldMaxWs')}
                          placeholder={governanceText(lang, 'placeholderUnlimited')}
                          rightElement={renderUnit('unitConns')}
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
                          className={styles.monoNumericInput}
                          value={draft.queueMaxDepth}
                          disabled={controlsDisabled}
                          aria-label={governanceText(lang, 'fieldQueueDepth')}
                          placeholder={governanceText(lang, 'placeholderUnlimited')}
                          rightElement={renderUnit('unitItems')}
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
                          className={styles.monoNumericInput}
                          value={draft.queueTimeoutMs}
                          disabled={controlsDisabled}
                          aria-label={governanceText(lang, 'fieldQueueTimeoutMs')}
                          placeholder={governanceText(lang, 'placeholderUnlimited')}
                          rightElement={renderUnit('unitMs')}
                          onChange={(e) => patch({ queueTimeoutMs: e.target.value })}
                        />
                      </div>
                    </div>
                  </div>
                </div>
              ) : null}
            </div>

            {errors.traffic ? (
              <span className={styles.fieldError} role="alert">
                {errors.traffic}
              </span>
            ) : null}
          </div>
        </section>

        {/* Card 2: Anomaly IP Auto-Ban — Cohesive Palette, Balanced 4-Col Numeric Row */}
        <section className={styles.configCard}>
          <div className={styles.panelHeader}>
            <div className={styles.panelHeaderLeading}>
              <span
                className={[
                  styles.entityIconTile,
                  draft.anomalyEnabled ? styles.iconTileInfo : styles.iconTileNeutral,
                ].join(' ')}
                aria-hidden="true"
              >
                <IconShield size={17} />
              </span>
              <div className={styles.panelHeaderText}>
                <div className={styles.panelTitleRow}>
                  <h3 className={styles.panelTitle}>{governanceText(lang, 'anomalyBanTitle')}</h3>
                </div>
                <p className={styles.panelDesc}>{governanceText(lang, 'anomalyBanDesc')}</p>
              </div>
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
              <div className={styles.anomalySummaryBanner}>
                <IconShield size={15} />
                <span>{anomalySentence}</span>
              </div>

              <div className={styles.globalGridFour}>
                <div className={styles.fieldGroup}>
                  <span className={styles.fieldLabel}>
                    {governanceText(lang, 'fieldFailureThreshold')}
                  </span>
                  <Input
                    type="text"
                    inputMode="numeric"
                    className={styles.monoNumericInput}
                    value={draft.anomalyThreshold}
                    disabled={controlsDisabled}
                    aria-label={governanceText(lang, 'fieldFailureThreshold')}
                    rightElement={renderUnit('unitTimes')}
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
                    className={styles.monoNumericInput}
                    value={draft.anomalyWindowSeconds}
                    disabled={controlsDisabled}
                    aria-label={governanceText(lang, 'fieldWindowSeconds')}
                    rightElement={renderUnit('unitSeconds')}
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
                    className={styles.monoNumericInput}
                    value={draft.anomalyBanDurationSeconds}
                    disabled={controlsDisabled}
                    aria-label={governanceText(lang, 'fieldBanDurationSeconds')}
                    rightElement={renderUnit('unitSeconds')}
                    onChange={(e) => patch({ anomalyBanDurationSeconds: e.target.value })}
                  />
                </div>
                <div className={styles.fieldGroup}>
                  <span className={styles.fieldLabel}>
                    {governanceText(lang, 'fieldMaxTrackedIps')}
                  </span>
                  <Input
                    type="text"
                    inputMode="numeric"
                    className={styles.monoNumericInput}
                    value={draft.anomalyMaxTrackedIps}
                    disabled={controlsDisabled}
                    aria-label={governanceText(lang, 'fieldMaxTrackedIps')}
                    placeholder="4096"
                    rightElement={renderUnit('unitIps')}
                    onChange={(e) => patch({ anomalyMaxTrackedIps: e.target.value })}
                  />
                </div>
              </div>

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

              {errors.anomaly ? (
                <span className={styles.fieldError} role="alert">
                  {errors.anomaly}
                </span>
              ) : null}
            </div>
          ) : null}
        </section>

        {/* Card 3: Global Access Boundaries — Flat Hairline Dividers (No Card-in-Card) */}
        <section className={styles.configCard}>
          <div className={styles.panelHeader}>
            <div className={styles.panelHeaderLeading}>
              <span
                className={[
                  styles.entityIconTile,
                  activeAccessCount > 0 ? styles.iconTileInfo : styles.iconTileNeutral,
                ].join(' ')}
                aria-hidden="true"
              >
                <IconSlidersHorizontal size={17} />
              </span>
              <div className={styles.panelHeaderText}>
                <h3 className={styles.panelTitle}>{governanceText(lang, 'globalAccessTitle')}</h3>
                <p className={styles.panelDesc}>{governanceText(lang, 'globalAccessDesc')}</p>
              </div>
            </div>
            {activeAccessCount > 0 ? (
              <span className={styles.quietCountTag}>
                {governanceText(lang, 'globalTrafficConfiguredCount', {
                  count: activeAccessCount,
                })}
              </span>
            ) : null}
          </div>

          <AccessFields
            lang={lang}
            layout="flat"
            ipAccess={draft.ipAccess}
            onIpAccessChange={(ipAccess) => patch({ ipAccess })}
            endpointAccess={draft.endpointAccess}
            onEndpointAccessChange={(endpointAccess) => patch({ endpointAccess })}
            scheduleAccess={draft.scheduleAccess}
            onScheduleAccessChange={(scheduleAccess) => patch({ scheduleAccess })}
            errors={errors}
            disabled={controlsDisabled}
          />
        </section>

        {/* Card 4: Low-Frequency Recovery Maintenance (Quiet Collapsed Header, Danger Notice Inside) */}
        <section
          className={[styles.configCard, !showRecovery ? styles.configCardSubtle : '']
            .filter(Boolean)
            .join(' ')}
        >
          <button
            type="button"
            className={styles.recoveryHeaderBtn}
            aria-expanded={showRecovery}
            onClick={() => setShowRecovery((v) => !v)}
            data-testid="toggle-recovery-section-btn"
          >
            <div className={styles.panelHeaderLeading}>
              <span
                className={[styles.entityIconTile, styles.iconTileNeutral].join(' ')}
                aria-hidden="true"
              >
                <IconRotateCcw size={16} />
              </span>
              <div className={styles.panelHeaderText}>
                <h3 className={styles.panelTitle}>{governanceText(lang, 'globalRecoveryTitle')}</h3>
                <p className={styles.panelDesc}>
                  {governanceText(lang, 'globalRecoveryCollapsedDesc', {
                    epoch: currentRestoreEpoch,
                  })}
                </p>
              </div>
            </div>
            <span className={styles.recoveryExpandLabel}>
              {governanceText(
                lang,
                showRecovery ? 'globalRecoveryCollapse' : 'globalRecoveryExpand'
              )}
              {showRecovery ? <IconChevronUp size={15} /> : <IconChevronDown size={15} />}
            </span>
          </button>

          {showRecovery ? (
            <div className={styles.recoveryBody}>
              <DrawerNotice tone="danger" icon={<IconTriangleAlert size={16} />}>
                {governanceText(lang, 'globalRecoveryDesc')}
              </DrawerNotice>

              <div className={styles.fieldGrid2}>
                <div className={styles.fieldGroup}>
                  <span className={styles.fieldLabel}>
                    {governanceText(lang, 'restoreEpochMinLabel')}
                  </span>
                  <Input
                    type="text"
                    inputMode="numeric"
                    className={styles.monoNumericInput}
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

        {/* Cross-card FloatingActionDock whenever unsaved edits exist and route is visible */}
        <FloatingActionDock
          open={visible && canWrite && isDirty}
          testId="global-floating-dock"
          ariaLabel={governanceText(lang, 'globalDirtyStatus')}
          leading={
            <span className={styles.dockStatusText}>
              <span className={styles.dockStatusDot} aria-hidden="true" />
              {governanceText(lang, 'globalDirtyStatus')}
            </span>
          }
        >
          <Button
            type="button"
            variant="secondary"
            size="sm"
            disabled={saving}
            onClick={handleReset}
          >
            {governanceText(lang, 'reset')}
          </Button>
          <Button
            type="button"
            variant="primary"
            size="sm"
            loading={saving}
            disabled={saving}
            onClick={() => void handleSave()}
            data-testid="global-floating-save-btn"
          >
            {governanceText(lang, saving ? 'saving' : 'globalSaveBtn')}
          </Button>
        </FloatingActionDock>
      </div>
    );
  }
);
