import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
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
import { IconShield, IconTriangleAlert } from '@/components/ui/icons';
import { governanceText } from '@/i18n/governanceWorkspace';
import { useNotificationStore } from '@/stores';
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
  summarizePolicyHighlights,
  type PolicyEditorDraft,
} from './governanceModel';
import { QuotaRulesField } from './components/QuotaRulesField';
import { TrafficFields } from './components/TrafficFields';
import { AccessFields } from './components/AccessFields';
import styles from './governance.module.scss';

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
  const mountedRef = useRef(true);
  const apiRef = useRef(api);
  apiRef.current = api;
  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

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

  const livePreview = useMemo(() => {
    const built = buildPolicyPayload(
      { ...draft, name: draft.name.trim() || 'preview' },
      lang
    );
    if (!built.createRequest) return null;
    const items = summarizePolicyHighlights(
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
    return items.length > 0 ? items.join(' · ') : governanceText(lang, 'noRestrictionsConfigured');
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
                  {POLICY_STARTER_TEMPLATES.map((tpl) => (
                    <button
                      key={tpl.id}
                      type="button"
                      disabled={submitting}
                      data-testid={`policy-template-${tpl.id}`}
                      className={[
                        styles.templateCard,
                        selectedTemplateId === tpl.id ? styles.templateCardActive : '',
                      ]
                        .filter(Boolean)
                        .join(' ')}
                      onClick={() => {
                        setSelectedTemplateId(tpl.id);
                        setDraft(tpl.build(lang));
                        setErrors({});
                      }}
                    >
                      <span className={styles.templateCardName}>
                        {governanceText(lang, tpl.nameKey)}
                      </span>
                      <span className={styles.templateCardDesc}>
                        {governanceText(lang, tpl.descKey)}
                      </span>
                    </button>
                  ))}
                </div>
              </div>
            ) : null}

            {/* Live plain-language preview */}
            {livePreview ? (
              <div className={styles.previewBox} data-testid="policy-live-preview">
                <span className={styles.previewLabel}>
                  {governanceText(lang, 'livePreviewLabel')}
                </span>
                <span className={styles.previewText}>{livePreview}</span>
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
            <div className={styles.moduleCard}>
              <div
                className={[
                  styles.moduleHeader,
                  draft.traffic.enabled ? styles.moduleHeaderActive : '',
                ]
                  .filter(Boolean)
                  .join(' ')}
              >
                <div className={styles.moduleHeaderText}>
                  <span className={styles.moduleTitle}>
                    {governanceText(lang, 'sectionTraffic')}
                  </span>
                  <span className={styles.moduleDesc}>{governanceText(lang, 'trafficDesc')}</span>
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
