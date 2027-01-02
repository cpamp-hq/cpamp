import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from 'react';
import { Drawer } from '@/components/ui/Drawer';
import { Button } from '@/components/ui/Button';
import { Input } from '@/components/ui/Input';
import { ToggleSwitch } from '@/components/ui/ToggleSwitch';
import {
  DRAWER_WIDTH,
  DrawerActionFooter,
  DrawerBodyShell,
  DrawerIdentityHeader,
  DrawerNotice,
  DrawerSectionCard,
  DrawerViewport,
} from '@/components/common/WorkspaceDrawer';
import {
  IconActivity,
  IconCheck,
  IconClock,
  IconDollarSign,
  IconFileText,
  IconShield,
  IconBot,
  IconTriangleAlert,
} from '@/components/ui/icons';
import { governanceText } from '@/i18n/governanceWorkspace';
import { useNotificationStore } from '@/stores';
import type { ModelInfo } from '@/utils/models';
import {
  formatGovernanceError,
  type GovernanceApi,
  type PolicyView,
} from '../governanceApi';
import {
  POLICY_STARTER_TEMPLATES,
  buildPolicyPayload,
  createEmptyPolicyDraft,
  policyToEditorDraft,
  serializePolicyDraft,
  summarizePolicyHighlightItems,
  type PolicyEditorDraft,
  type PolicyHighlightTone,
} from './governanceModel';

import { QuotaRulesField } from './components/QuotaRulesField';
import { TrafficFields } from './components/TrafficFields';
import { AccessFields } from './components/AccessFields';
import styles from './governance.module.scss';

function previewChipClass(tone: PolicyHighlightTone): string {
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

function templateIconSpec(templateId: string): { icon: ReactNode; tileClass: string } {
  switch (templateId) {
    case 'standard':
      return { icon: <IconShield size={14} />, tileClass: styles.iconTileInfo };
    case 'budget':
      return { icon: <IconDollarSign size={14} />, tileClass: styles.iconTileSuccess };
    case 'model_scope':
      return { icon: <IconBot size={14} />, tileClass: styles.iconTileWarning };
    case 'work_hours':
      return { icon: <IconClock size={14} />, tileClass: styles.iconTileWarning };
    default:
      return { icon: <IconFileText size={14} />, tileClass: styles.iconTileNeutral };
  }
}

export type PolicyEditorMode =
  | { kind: 'create' }
  | { kind: 'edit'; policy: PolicyView }
  | { kind: 'duplicate'; source: PolicyView };

export interface PolicyEditorDrawerProps {
  open: boolean;
  mode: PolicyEditorMode | null;
  api: GovernanceApi;
  lang: string;
  onClose: () => void;
  onSaved: (policy: PolicyView) => void;
  onDirtyChange?: (dirty: boolean) => void;
  onUnauthorized: () => void;
}

export function PolicyEditorDrawer({
  open,
  mode,
  api,
  lang,
  onClose,
  onSaved,
  onDirtyChange,
  onUnauthorized,
}: PolicyEditorDrawerProps) {
  const showConfirmation = useNotificationStore((s) => s.showConfirmation);
  const showNotification = useNotificationStore((s) => s.showNotification);

  const [draft, setDraft] = useState<PolicyEditorDraft>(createEmptyPolicyDraft);
  const [selectedTemplateId, setSelectedTemplateId] = useState<string>('blank');
  const [baseline, setBaseline] = useState<string>('');
  const [errors, setErrors] = useState<Record<string, string>>({});
  const [submitError, setSubmitError] = useState<string | null>(null);
  const [submitting, setSubmitting] = useState(false);
  const [gatewayModels, setGatewayModels] = useState<ModelInfo[]>([]);
  const [gatewayModelsLoading, setGatewayModelsLoading] = useState(false);
  const [gatewayModelsLoaded, setGatewayModelsLoaded] = useState(false);
  const [gatewayModelsError, setGatewayModelsError] = useState<string | null>(null);
  const mountedRef = useRef(true);
  const apiRef = useRef(api);
  const modelsLoadSeqRef = useRef(0);
  apiRef.current = api;
  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  useEffect(() => {
    modelsLoadSeqRef.current += 1;
    setGatewayModels([]);
    setGatewayModelsLoading(false);
    setGatewayModelsLoaded(false);
    setGatewayModelsError(null);
  }, [api]);

  const loadGatewayModels = useCallback(async () => {
    const activeApi = apiRef.current;
    if (!activeApi.listGatewayModels) return;
    const seq = ++modelsLoadSeqRef.current;
    setGatewayModelsLoading(true);
    setGatewayModelsError(null);
    try {
      const list = await activeApi.listGatewayModels();
      if (!mountedRef.current || seq !== modelsLoadSeqRef.current || activeApi !== apiRef.current) {
        return;
      }
      setGatewayModels(list);
      setGatewayModelsLoaded(true);
    } catch {
      if (!mountedRef.current || seq !== modelsLoadSeqRef.current || activeApi !== apiRef.current) {
        return;
      }
      setGatewayModelsError(governanceText(lang, 'modelsPickerError'));
      setGatewayModelsLoaded(true);
    } finally {
      if (mountedRef.current && seq === modelsLoadSeqRef.current && activeApi === apiRef.current) {
        setGatewayModelsLoading(false);
      }
    }
  }, [lang]);

  useEffect(() => {
    if (
      !open ||
      !draft.modelAccess.enabled ||
      gatewayModelsLoaded ||
      gatewayModelsLoading ||
      !api.listGatewayModels
    ) {
      return;
    }
    void loadGatewayModels();
  }, [
    open,
    draft.modelAccess.enabled,
    gatewayModelsLoaded,
    gatewayModelsLoading,
    api.listGatewayModels,
    loadGatewayModels,
  ]);

  const isEdit = mode?.kind === 'edit';
  // Key strictly on `mode` (not `open`/route visibility) so navigating away and back preserves drafts.
  const modeKey = !mode
    ? 'closed'
    : mode.kind === 'create'
      ? 'create'
      : mode.kind === 'edit'
        ? `edit:${mode.policy.id}:${mode.policy.revision}`
        : `dup:${mode.source.id}:${mode.source.revision}`;
  const sessionSeqRef = useRef(0);
  const prevModeRef = useRef<PolicyEditorMode | null>(null);
  if (prevModeRef.current !== mode) {
    prevModeRef.current = mode;
    sessionSeqRef.current += 1;
  }

  useEffect(() => {
    if (!mode) return;
    let initial: PolicyEditorDraft;
    if (mode.kind === 'edit') {
      initial = policyToEditorDraft(mode.policy, false);
    } else if (mode.kind === 'duplicate') {
      const cloned = policyToEditorDraft(mode.source, true);
      const suffix = lang.toLowerCase().startsWith('zh') ? '（副本）' : ' (Copy)';
      initial = { ...cloned, name: `${cloned.name}${suffix}`.slice(0, 128) };
    } else {
      initial = createEmptyPolicyDraft();
    }
    setDraft(initial);
    setBaseline(serializePolicyDraft(initial));
    setSelectedTemplateId('blank');
    setErrors({});
    setSubmitError(null);
    setSubmitting(false);
  }, [modeKey]); // eslint-disable-line react-hooks/exhaustive-deps

  const isDirty = useMemo(() => {
    if (!mode) return false;
    return serializePolicyDraft(draft) !== baseline;
  }, [mode, draft, baseline]);

  const dirtyRef = useRef(isDirty);
  dirtyRef.current = isDirty;
  const closingConfirmRef = useRef(false);

  useEffect(() => {
    onDirtyChange?.(isDirty);
    return () => onDirtyChange?.(false);
  }, [isDirty, onDirtyChange]);

  const handleBeforeClose = useCallback(() => {
    if (submitting || closingConfirmRef.current) return false;
    if (!dirtyRef.current) return true;
    closingConfirmRef.current = true;
    return new Promise<boolean>((resolve) => {
      showConfirmation({
        title: governanceText(lang, 'discardChangesTitle'),
        message: governanceText(lang, 'discardChangesMsg'),
        confirmText: governanceText(lang, 'discardChangesConfirm'),
        cancelText: governanceText(lang, 'keepEditing'),
        variant: 'danger',
        onConfirm: () => {
          closingConfirmRef.current = false;
          resolve(true);
        },
        onCancel: () => {
          closingConfirmRef.current = false;
          resolve(false);
        },
      });
    });
  }, [lang, showConfirmation, submitting]);

  const livePreviewItems = useMemo(() => {
    const built = buildPolicyPayload(
      { ...draft, name: draft.name.trim() || 'preview' },
      lang
    );
    if (!built.createRequest) return null;
    return summarizePolicyHighlightItems(
      {
        rules: built.createRequest.rules ?? [],
        enforcement: built.createRequest.enforcement ?? 'observed',
        traffic: built.createRequest.traffic,
        modelAccess: built.createRequest.modelAccess,
        ipAccess: built.createRequest.ipAccess,
        endpointAccess: built.createRequest.endpointAccess,
        scheduleAccess: built.createRequest.scheduleAccess,
      },
      lang
    );
  }, [draft, lang]);

  async function handleSubmit() {
    if (!mode || submitting) return;
    const submitApi = api;
    const submitSession = sessionSeqRef.current;
    setSubmitError(null);
    const built = buildPolicyPayload(
      draft,
      lang,
      mode.kind === 'edit' ? mode.policy.revision : undefined
    );
    if (Object.keys(built.errors).length > 0) {
      setErrors(built.errors);
      return;
    }
    setErrors({});
    setSubmitting(true);
    try {
      let saved: PolicyView;
      if (mode.kind === 'edit' && built.updateRequest) {
        saved = await submitApi.updatePolicy(mode.policy.id, built.updateRequest);
        if (
          !mountedRef.current ||
          submitApi !== apiRef.current ||
          submitSession !== sessionSeqRef.current
        ) {
          return;
        }
        showNotification(governanceText(lang, 'policyUpdatedToast', { name: saved.name }), 'success');
      } else if (built.createRequest) {
        saved = await submitApi.createPolicy(built.createRequest);
        if (
          !mountedRef.current ||
          submitApi !== apiRef.current ||
          submitSession !== sessionSeqRef.current
        ) {
          return;
        }
        showNotification(governanceText(lang, 'policyCreatedToast', { name: saved.name }), 'success');
      } else {
        return;
      }
      setBaseline(serializePolicyDraft(draft));
      onSaved(saved);
    } catch (err: unknown) {
      if (
        !mountedRef.current ||
        submitApi !== apiRef.current ||
        submitSession !== sessionSeqRef.current
      ) {
        return;
      }
      if (err && typeof err === 'object' && 'kind' in err && err.kind === 'authentication') {
        onUnauthorized();
        return;
      }
      setSubmitError(formatGovernanceError(err, lang));
    } finally {
      if (
        mountedRef.current &&
        submitApi === apiRef.current &&
        submitSession === sessionSeqRef.current
      ) {
        setSubmitting(false);
      }
    }
  }

  const title = !mode
    ? ''
    : mode.kind === 'edit'
      ? governanceText(lang, 'editorEditPolicyTitle', { name: mode.policy.name })
      : mode.kind === 'duplicate'
        ? governanceText(lang, 'editorDuplicatePolicyTitle')
        : governanceText(lang, 'editorCreatePolicyTitle');

  return (
    <Drawer
      open={open && Boolean(mode)}
      onClose={onClose}
      onBeforeClose={handleBeforeClose}
      closeDisabled={submitting}
      width={DRAWER_WIDTH.LG}
      closeLabel={governanceText(lang, 'close')}
      title={<DrawerIdentityHeader icon={<IconShield size={18} />} iconBoxed title={title} />}
      footer={
        <DrawerActionFooter
          right={
            <>
              <Button
                type="button"
                variant="secondary"
                size="sm"
                disabled={submitting}
                onClick={async () => {
                  const ok = await handleBeforeClose();
                  if (ok) onClose();
                }}
              >
                {governanceText(lang, 'cancel')}
              </Button>
              <Button
                type="button"
                variant="primary"
                size="sm"
                loading={submitting}
                disabled={submitting}
                onClick={() => void handleSubmit()}
                data-testid="policy-editor-submit-btn"
              >
                {isEdit
                  ? governanceText(lang, submitting ? 'saving' : 'save')
                  : governanceText(lang, submitting ? 'creating' : 'create')}
              </Button>
            </>
          }
        />
      }
    >
      {mode ? (
        <DrawerBodyShell testId="policy-editor-drawer">
          <DrawerViewport>
            {submitError ? (
              <DrawerNotice tone="danger" icon={<IconTriangleAlert size={16} />}>
                {submitError}
              </DrawerNotice>
            ) : null}

            {/* Quick-start scenario templates on Create */}
            {mode.kind === 'create' ? (
              <div className={styles.templateSection} data-testid="policy-starter-templates">
                <div className={styles.templateHeader}>
                  <span className={styles.templateTitle}>
                    {governanceText(lang, 'quickStartLabel')}
                  </span>
                  <span className={styles.templateHint}>
                    {governanceText(lang, 'quickStartHint')}
                  </span>
                </div>
                <div className={styles.templateGrid}>
                  {POLICY_STARTER_TEMPLATES.map((tpl) => {
                    const active = selectedTemplateId === tpl.id;
                    const spec = templateIconSpec(tpl.id);
                    return (
                      <button
                        key={tpl.id}
                        type="button"
                        disabled={submitting}
                        data-testid={`policy-template-${tpl.id}`}
                        className={[
                          styles.templateCard,
                          active ? styles.templateCardActive : '',
                        ]
                          .filter(Boolean)
                          .join(' ')}
                        onClick={() => {
                          setSelectedTemplateId(tpl.id);
                          setDraft(tpl.build(lang));
                          setErrors({});
                        }}
                      >
                        <div className={styles.templateCardTop}>
                          <span
                            className={[
                              styles.entityIconTile,
                              styles.entityIconTileSm,
                              spec.tileClass,
                            ].join(' ')}
                            aria-hidden="true"
                          >
                            {spec.icon}
                          </span>
                          {active ? (
                            <span className={styles.templateCheckBadge} aria-hidden="true">
                              <IconCheck size={11} />
                            </span>
                          ) : null}
                        </div>
                        <span className={styles.templateCardName}>
                          {governanceText(lang, tpl.nameKey)}
                        </span>
                        <span className={styles.templateCardDesc}>
                          {governanceText(lang, tpl.descKey)}
                        </span>
                      </button>
                    );
                  })}
                </div>
              </div>
            ) : null}

            {/* Live plain-language preview */}
            {livePreviewItems ? (
              <div className={styles.previewBox} data-testid="policy-live-preview">
                <div className={styles.previewHeader}>
                  <span
                    className={[
                      styles.entityIconTile,
                      styles.entityIconTileSm,
                      styles.iconTileInfo,
                    ].join(' ')}
                    aria-hidden="true"
                  >
                    <IconShield size={13} />
                  </span>
                  <span className={styles.previewLabel}>
                    {governanceText(lang, 'livePreviewLabel')}
                  </span>
                </div>
                {livePreviewItems.length > 0 ? (
                  <div className={styles.summaryList}>
                    {livePreviewItems.map((item, idx) => (
                      <span
                        key={idx}
                        className={[styles.summaryChip, previewChipClass(item.tone)].join(' ')}
                      >
                        {item.text}
                      </span>
                    ))}
                  </div>
                ) : (
                  <span className={styles.previewText}>
                    {governanceText(lang, 'noRestrictionsConfigured')}
                  </span>
                )}
              </div>
            ) : null}

            {/* Basic Identity */}
            <DrawerSectionCard>
              <Input
                label={governanceText(lang, 'fieldPolicyName')}
                hint={governanceText(lang, 'fieldPolicyNameHint')}
                error={errors.name}
                value={draft.name}
                disabled={submitting}
                maxLength={128}
                placeholder={governanceText(lang, 'fieldPolicyNamePlaceholder')}
                onChange={(e) => {
                  setDraft((prev) => ({ ...prev, name: e.target.value }));
                  if (errors.name) setErrors((prev) => ({ ...prev, name: '' }));
                }}
              />
            </DrawerSectionCard>

            {/* Module 1: Quota Rules */}
            <DrawerSectionCard
              title={governanceText(lang, 'sectionQuota')}
              hint={governanceText(lang, 'quotaRulesDesc')}
            >
              <QuotaRulesField
                lang={lang}
                mode="policy"
                rules={draft.rules}
                errors={errors}
                disabled={submitting}
                onChange={(rules) => setDraft((prev) => ({ ...prev, rules }))}
              />
            </DrawerSectionCard>

            {/* Module 2: Traffic & Rate Limits (Toggleable) */}
            <div
              className={[
                styles.moduleCard,
                draft.traffic.enabled ? styles.moduleCardActive : '',
              ]
                .filter(Boolean)
                .join(' ')}
            >
              <div
                className={[
                  styles.moduleHeader,
                  draft.traffic.enabled ? styles.moduleHeaderActive : '',
                ]
                  .filter(Boolean)
                  .join(' ')}
              >
                <div className={styles.moduleHeaderLeading}>
                  <span
                    className={[
                      styles.entityIconTile,
                      styles.entityIconTileSm,
                      draft.traffic.enabled ? styles.iconTileSuccess : styles.iconTileNeutral,
                    ].join(' ')}
                    aria-hidden="true"
                  >
                    <IconActivity size={14} />
                  </span>
                  <div className={styles.moduleHeaderText}>
                    <span className={styles.moduleTitle}>
                      {governanceText(lang, 'sectionTraffic')}
                    </span>
                    <span className={styles.moduleDesc}>{governanceText(lang, 'trafficDesc')}</span>
                  </div>
                </div>
                <ToggleSwitch
                  checked={draft.traffic.enabled}
                  disabled={submitting}
                  ariaLabel={governanceText(lang, 'sectionTraffic')}
                  onChange={(enabled) =>
                    setDraft((prev) => ({
                      ...prev,
                      traffic: { ...prev.traffic, enabled },
                    }))
                  }
                />
              </div>

              {draft.traffic.enabled ? (
                <TrafficFields
                  lang={lang}
                  value={draft.traffic}
                  error={errors.traffic}
                  disabled={submitting}
                  onChange={(traffic) => setDraft((prev) => ({ ...prev, traffic }))}
                />
              ) : null}
            </div>

            {/* Modules 3–6: Models, IP, Protocols/Endpoints, Active Schedule */}
            <AccessFields
              lang={lang}
              modelAccess={draft.modelAccess}
              onModelAccessChange={(modelAccess) =>
                setDraft((prev) => ({ ...prev, modelAccess }))
              }
              gatewayModels={gatewayModels}
              gatewayModelsLoading={gatewayModelsLoading}
              gatewayModelsError={gatewayModelsError}
              onRefreshGatewayModels={api.listGatewayModels ? loadGatewayModels : undefined}
              ipAccess={draft.ipAccess}
              onIpAccessChange={(ipAccess) => setDraft((prev) => ({ ...prev, ipAccess }))}
              endpointAccess={draft.endpointAccess}
              onEndpointAccessChange={(endpointAccess) =>
                setDraft((prev) => ({ ...prev, endpointAccess }))
              }
              scheduleAccess={draft.scheduleAccess}
              onScheduleAccessChange={(scheduleAccess) =>
                setDraft((prev) => ({ ...prev, scheduleAccess }))
              }
              errors={errors}
              disabled={submitting}
            />
          </DrawerViewport>
        </DrawerBodyShell>
      ) : null}
    </Drawer>
  );
}
