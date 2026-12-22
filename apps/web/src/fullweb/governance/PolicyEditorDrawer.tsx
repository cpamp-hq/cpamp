import { useCallback, useEffect, useId, useMemo, useRef, useState, type FormEvent } from 'react';
import {
  DRAWER_WIDTH,
  DrawerActionFooter,
  DrawerBodyShell,
  DrawerEmptyBox,
  DrawerIdentityHeader,
  DrawerNotice,
  DrawerSectionCard,
  DrawerSubViewHeader,
  DrawerViewport,
  useDrawerSubViewEscape,
} from '@/components/common/WorkspaceDrawer';
import { Button } from '@/components/ui/Button';
import { Drawer } from '@/components/ui/Drawer';
import { Input } from '@/components/ui/Input';
import { IconInfo, IconShield, IconTriangleAlert } from '@/components/ui/icons';
import { governanceText as g } from '../../i18n/governanceWorkspace';
import {
  clonePolicyDraft,
  formatGovernanceError,
  type CreatePolicyRequest,
  type EndpointAccessView,
  type GovernanceApi,
  type IPAccessView,
  type ModelAccessView,
  type PolicyView,
  type ScheduleAccessView,
  type TrafficView,
} from '../governanceApi';
import { PublicApiError } from '../publicApi';
import {
  AccessRulesEditor,
  accessViewsToDraft,
  countConfiguredAccessRules,
  validateAndBuildAccessRules,
  type AccessRulesDraft,
} from './components/AccessRulesEditor';
import { CollapsibleSection } from './components/GovernanceStatusPrimitives';
import {
  QuotaRuleBuilder,
  quotaRuleViewToDraft,
  validateAndBuildQuotaRules,
  type QuotaRuleDraft,
} from './components/QuotaRuleBuilder';
import {
  PolicyTrafficAdvancedEditor,
  PolicyTrafficBasicEditor,
  countConfiguredAdvancedTraffic,
  policyTrafficViewToDraft,
  validateAndBuildPolicyTraffic,
  type PolicyTrafficDraft,
} from './components/TrafficLimitsEditor';
import { buildPolicyDiffSummary } from './governanceIntent';
import { getPolicyPresets, type PolicyPresetId } from './governancePresets';
import styles from './governance.module.scss';

export type PolicyEditorMode = 'create' | 'edit' | 'clone';

export interface PolicyEditorDrawerProps {
  open: boolean;
  mode: PolicyEditorMode;
  initialPolicy?: PolicyView | null;
  initialPresetId?: PolicyPresetId;
  api: GovernanceApi;
  lang: string;
  readOnly: boolean;
  onClose: () => void;
  onSaved: (policy: PolicyView) => void;
  onConflictReload?: () => void;
  onConflictResolved?: (fresh: PolicyView) => void;
}

type EditorSubView = 'form' | 'confirm_impact';
const MAX_POLICY_NAME_LENGTH = 128;
const ADVANCED_ERROR_KEYS: Record<string, true> = {
  modelAccess: true,
  ipAccess: true,
  endpointProtocols: true,
  endpointPaths: true,
  scheduleTimezone: true,
  scheduleWindows: true,
  queueMaxDepth: true,
  queueTimeoutSec: true,
  modelLimits: true,
};

function attachEditTrafficRuleIds(
  built: TrafficView,
  original: TrafficView | undefined
): TrafficView {
  if (!original) return built;
  return {
    ...built,
    ...(built.rpm !== undefined && original.rpmRuleId ? { rpmRuleId: original.rpmRuleId } : {}),
    ...(built.rps !== undefined && original.rpsRuleId ? { rpsRuleId: original.rpsRuleId } : {}),
    ...(built.maxConcurrent !== undefined && original.concurrencyRuleId
      ? { concurrencyRuleId: original.concurrencyRuleId }
      : {}),
    ...(built.maxWsConnections !== undefined && original.wsConnectionsRuleId
      ? { wsConnectionsRuleId: original.wsConnectionsRuleId }
      : {}),
    ...(built.maxRequestBodyBytes !== undefined && original.bodySizeRuleId
      ? { bodySizeRuleId: original.bodySizeRuleId }
      : {}),
  };
}

function withRuleId<T extends { ruleId?: string }>(
  next: T | undefined,
  originalRuleId: string | undefined
): T | undefined {
  if (!next) return undefined;
  return originalRuleId ? { ...next, ruleId: originalRuleId } : next;
}

interface InitialDraftValues {
  presetId: PolicyPresetId;
  name: string;
  rules: QuotaRuleDraft[];
  traffic: PolicyTrafficDraft;
  access: AccessRulesDraft;
  advancedOpen: boolean;
}

function createInitialValues(
  mode: PolicyEditorMode,
  initialPolicy: PolicyView | null | undefined,
  initialPresetId: PolicyPresetId | undefined,
  lang: string
): InitialDraftValues {
  if (mode === 'edit' && initialPolicy) {
    const traffic = policyTrafficViewToDraft(initialPolicy.traffic);
    const access = accessViewsToDraft(initialPolicy);
    return {
      presetId: 'blank',
      name: initialPolicy.name,
      rules: initialPolicy.rules.map((rule) => quotaRuleViewToDraft(rule, 'policy')),
      traffic,
      access,
      advancedOpen:
        countConfiguredAccessRules(access, true) > 0 || countConfiguredAdvancedTraffic(traffic) > 0,
    };
  }

  if (mode === 'clone' && initialPolicy) {
    const cloned = clonePolicyDraft(initialPolicy, g(lang, 'policyCloneSuffix'));
    const traffic = policyTrafficViewToDraft(cloned.traffic);
    const access = accessViewsToDraft(cloned);
    return {
      presetId: 'blank',
      name: cloned.name,
      rules: (cloned.rules ?? []).map((rule) => quotaRuleViewToDraft(rule, 'policy')),
      traffic,
      access,
      advancedOpen:
        countConfiguredAccessRules(access, true) > 0 || countConfiguredAdvancedTraffic(traffic) > 0,
    };
  }

  const presets = getPolicyPresets(lang);
  const chosen =
    presets.find((item) => item.id === (initialPresetId ?? 'blank')) ??
    presets[presets.length - 1];
  const traffic = policyTrafficViewToDraft(chosen.request.traffic);
  const access = accessViewsToDraft({
    modelAccess: chosen.request.modelAccess,
    ipAccess: chosen.request.ipAccess,
    endpointAccess: chosen.request.endpointAccess,
    scheduleAccess: chosen.request.scheduleAccess,
  });

  return {
    presetId: chosen.id,
    name: chosen.defaultName,
    rules: (chosen.request.rules ?? []).map((rule) => quotaRuleViewToDraft(rule, 'policy')),
    traffic,
    access,
    advancedOpen:
      countConfiguredAccessRules(access, true) > 0 || countConfiguredAdvancedTraffic(traffic) > 0,
  };
}

export function PolicyEditorDrawer({
  open,
  mode,
  initialPolicy,
  initialPresetId,
  api,
  lang,
  readOnly,
  onClose,
  onSaved,
  onConflictReload,
  onConflictResolved,
}: PolicyEditorDrawerProps) {
  const formId = useId();
  const bodyRef = useRef<HTMLDivElement | null>(null);
  const presets = useMemo(() => getPolicyPresets(lang), [lang]);

  const [selectedPresetId, setSelectedPresetId] = useState<PolicyPresetId>(
    initialPresetId ?? 'blank'
  );
  const [name, setName] = useState('');
  const [rules, setRules] = useState<QuotaRuleDraft[]>([]);
  const [trafficDraft, setTrafficDraft] = useState<PolicyTrafficDraft>(() =>
    policyTrafficViewToDraft(undefined)
  );
  const trafficDraftRef = useRef(trafficDraft);
  trafficDraftRef.current = trafficDraft;
  const [accessDraft, setAccessDraft] = useState<AccessRulesDraft>(() => accessViewsToDraft({}));
  const [activeRevision, setActiveRevision] = useState<number | undefined>(
    initialPolicy?.revision
  );
  const [baselinePolicy, setBaselinePolicy] = useState<PolicyView | null>(initialPolicy ?? null);
  const [advancedOpen, setAdvancedOpen] = useState(false);
  const [errors, setErrors] = useState<Record<string, string>>({});
  const [submitError, setSubmitError] = useState<string | null>(null);
  const [conflictDetected, setConflictDetected] = useState(false);
  const [reloadingConflict, setReloadingConflict] = useState(false);
  const [saving, setSaving] = useState(false);
  const [subView, setSubView] = useState<EditorSubView>('form');
  const [pendingPayload, setPendingPayload] = useState<CreatePolicyRequest | null>(null);
  const [draftGeneration, setDraftGeneration] = useState(0);

  const initKeyRef = useRef<string | null>(null);
  const langRef = useRef(lang);
  const mountedRef = useRef(true);
  const reloadSeqRef = useRef(0);
  const activeSessionRef = useRef<{
    open: boolean;
    mode: PolicyEditorMode;
    policyId: string | null;
  }>({ open, mode, policyId: initialPolicy?.id ?? null });

  useEffect(() => {
    langRef.current = lang;
  }, [lang]);

  useEffect(() => {
    activeSessionRef.current = { open, mode, policyId: initialPolicy?.id ?? null };
  }, [open, mode, initialPolicy?.id]);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      reloadSeqRef.current += 1;
    };
  }, []);
  const applyDraftValues = useCallback((initial: InitialDraftValues) => {
    setSelectedPresetId(initial.presetId);
    setName(initial.name);
    setRules(initial.rules);
    setTrafficDraft(initial.traffic);
    setAccessDraft(initial.access);
    setAdvancedOpen(initial.advancedOpen);
    setErrors({});
    setSubmitError(null);
    setConflictDetected(false);
    setPendingPayload(null);
    setSubView('form');
    if (bodyRef.current) {
      bodyRef.current.scrollTop = 0;
    }
    setDraftGeneration((generation) => generation + 1);
  }, []);

  useEffect(() => {
    if (!open) {
      initKeyRef.current = null;
      reloadSeqRef.current += 1;
      setReloadingConflict(false);
      return;
    }
    const key = `${mode}:${initialPolicy?.id ?? ''}:${initialPresetId ?? 'blank'}`;
    if (initKeyRef.current === key) return;
    initKeyRef.current = key;
    reloadSeqRef.current += 1;
    setReloadingConflict(false);

    setBaselinePolicy(initialPolicy ?? null);
    applyDraftValues(createInitialValues(mode, initialPolicy, initialPresetId, langRef.current));
    setActiveRevision(mode === 'edit' ? initialPolicy?.revision : undefined);
  }, [open, mode, initialPolicy, initialPresetId, applyDraftValues]);
  useDrawerSubViewEscape(open && subView === 'confirm_impact', () => setSubView('form'), saving);

  const advancedCount =
    countConfiguredAccessRules(accessDraft, true) + countConfiguredAdvancedTraffic(trafficDraft);
  const advancedSummary =
    advancedCount > 0
      ? g(lang, 'uxAdvancedConfiguredCount', { count: advancedCount })
      : g(lang, 'uxAdvancedNotConfigured');
  const initKey = `${mode}:${initialPolicy?.id ?? ''}:${initialPresetId ?? 'blank'}:${selectedPresetId}:${draftGeneration}`;

  const applyPreset = (presetId: PolicyPresetId) => {
    if (readOnly || saving) return;
    const preset = presets.find((item) => item.id === presetId);
    if (!preset) return;

    const nextTraffic = policyTrafficViewToDraft(preset.request.traffic);
    const nextAccess = accessViewsToDraft({
      modelAccess: preset.request.modelAccess,
      ipAccess: preset.request.ipAccess,
      endpointAccess: preset.request.endpointAccess,
      scheduleAccess: preset.request.scheduleAccess,
    });

    setSelectedPresetId(preset.id);
    setName(preset.defaultName);
    setRules((preset.request.rules ?? []).map((rule) => quotaRuleViewToDraft(rule, 'policy')));
    setTrafficDraft(nextTraffic);
    setAccessDraft(nextAccess);
    setAdvancedOpen(
      countConfiguredAccessRules(nextAccess, true) > 0 ||
        countConfiguredAdvancedTraffic(nextTraffic) > 0
    );
    setErrors({});
    setSubmitError(null);
    setConflictDetected(false);
    setDraftGeneration((generation) => generation + 1);
  };

  const handleTrafficChange = useCallback((nextDraft: PolicyTrafficDraft) => {
    const prevDraft = trafficDraftRef.current;
    trafficDraftRef.current = nextDraft;
    setTrafficDraft(nextDraft);

    const keysToClear: string[] = [];
    if (prevDraft.rpm !== nextDraft.rpm) keysToClear.push('rpm', 'burst');
    if (prevDraft.burst !== nextDraft.burst) keysToClear.push('burst');
    if (prevDraft.rps !== nextDraft.rps) keysToClear.push('rps', 'rpsBurst');
    if (prevDraft.rpsBurst !== nextDraft.rpsBurst) keysToClear.push('rpsBurst');
    if (prevDraft.maxConcurrent !== nextDraft.maxConcurrent) keysToClear.push('maxConcurrent');
    if (prevDraft.maxWsConnections !== nextDraft.maxWsConnections) {
      keysToClear.push('maxWsConnections');
    }
    if (
      prevDraft.bodyAmount !== nextDraft.bodyAmount ||
      prevDraft.bodyUnit !== nextDraft.bodyUnit
    ) {
      keysToClear.push('bodyAmount');
    }
    if (
      prevDraft.queueMaxDepth !== nextDraft.queueMaxDepth ||
      prevDraft.queueTimeoutSec !== nextDraft.queueTimeoutSec
    ) {
      keysToClear.push('queueMaxDepth', 'queueTimeoutSec');
    }

    const removedModelKeys = new Set<string>();
    if (prevDraft.modelLimits !== nextDraft.modelLimits) {
      keysToClear.push('modelLimits');
      const prevByKey = new Map(prevDraft.modelLimits.map((item) => [item.key, item]));
      const nextByKey = new Map(nextDraft.modelLimits.map((item) => [item.key, item]));
      for (const prevItem of prevDraft.modelLimits) {
        if (!nextByKey.has(prevItem.key)) removedModelKeys.add(prevItem.key);
      }
      for (const nextItem of nextDraft.modelLimits) {
        const prevItem = prevByKey.get(nextItem.key);
        if (!prevItem) continue;
        if (prevItem.model !== nextItem.model) keysToClear.push(`model:${nextItem.key}:model`);
        if (prevItem.rpm !== nextItem.rpm) {
          keysToClear.push(`model:${nextItem.key}:rpm`, `model:${nextItem.key}:burst`);
        }
        if (prevItem.burst !== nextItem.burst) keysToClear.push(`model:${nextItem.key}:burst`);
        if (prevItem.rps !== nextItem.rps) {
          keysToClear.push(
            `model:${nextItem.key}:rps`,
            `model:${nextItem.key}:rpsBurst`,
            `model:${nextItem.key}:rpm`
          );
        }
        if (prevItem.rpsBurst !== nextItem.rpsBurst) {
          keysToClear.push(`model:${nextItem.key}:rpsBurst`);
        }
        if (prevItem.maxConcurrent !== nextItem.maxConcurrent) {
          keysToClear.push(`model:${nextItem.key}:maxConcurrent`, `model:${nextItem.key}:rpm`);
        }
      }
    }

    if (keysToClear.length === 0 && removedModelKeys.size === 0) return;

    setErrors((prev) => {
      let next: Record<string, string> | null = null;
      for (const key of keysToClear) {
        if (key in prev) {
          if (!next) next = { ...prev };
          delete next[key];
        }
      }
      if (removedModelKeys.size > 0) {
        for (const key of Object.keys(prev)) {
          if (!key.startsWith('model:')) continue;
          const entryKey = key.slice('model:'.length).split(':')[0];
          if (removedModelKeys.has(entryKey)) {
            if (!next) next = { ...prev };
            delete next[key];
          }
        }
      }
      return next ?? prev;
    });
  }, []);

  const submitPayload = async (payload: CreatePolicyRequest) => {
    if (readOnly || saving || conflictDetected) return;
    setSaving(true);
    setSubmitError(null);
    try {
      let saved: PolicyView;
      if (mode === 'edit' && initialPolicy) {
        saved = await api.updatePolicy(initialPolicy.id, {
          ...payload,
          expectedRevision: activeRevision ?? initialPolicy.revision,
        });
      } else {
        saved = await api.createPolicy(payload);
      }
      onSaved(saved);
    } catch (err) {
      if (err instanceof PublicApiError && err.code === 'governance_revision_conflict') {
        setConflictDetected(true);
        setSubmitError(g(langRef.current, 'errorRevisionConflict'));
        onConflictReload?.();
      } else {
        setSubmitError(formatGovernanceError(err, langRef.current));
      }
    } finally {
      setSaving(false);
    }
  };

  const handleConflictReload = async () => {
    if (saving || reloadingConflict) return;
    if (mode !== 'edit' || !initialPolicy) {
      setConflictDetected(false);
      setSubmitError(null);
      onConflictReload?.();
      return;
    }
    const targetId = initialPolicy.id;
    const seq = reloadSeqRef.current + 1;
    reloadSeqRef.current = seq;
    setReloadingConflict(true);
    try {
      const fresh = await api.getPolicy(targetId);
      if (
        !mountedRef.current ||
        reloadSeqRef.current !== seq ||
        !activeSessionRef.current.open ||
        activeSessionRef.current.mode !== 'edit' ||
        activeSessionRef.current.policyId !== targetId
      ) {
        return;
      }
      setBaselinePolicy(fresh);
      applyDraftValues(createInitialValues('edit', fresh, initialPresetId, langRef.current));
      setActiveRevision(fresh.revision);
      onConflictResolved?.(fresh);
    } catch (err) {
      if (
        !mountedRef.current ||
        reloadSeqRef.current !== seq ||
        !activeSessionRef.current.open ||
        activeSessionRef.current.mode !== 'edit' ||
        activeSessionRef.current.policyId !== targetId
      ) {
        return;
      }
      setSubmitError(formatGovernanceError(err, langRef.current));
      onConflictReload?.();
    } finally {
      if (mountedRef.current && reloadSeqRef.current === seq) setReloadingConflict(false);
    }
  };

  const handleValidateAndSubmit = (event?: FormEvent<HTMLFormElement>) => {
    event?.preventDefault();
    if (readOnly || saving || conflictDetected) return;

    const mergedErrors: Record<string, string> = {};
    let firstError: string | undefined;
    const recordError = (key: string, message: string) => {
      mergedErrors[key] = message;
      if (!firstError) firstError = message;
    };

    const trimmedName = name.trim();
    if (!trimmedName) {
      recordError('name', g(lang, 'uxPolicyNameRequired'));
    } else if (trimmedName.length > MAX_POLICY_NAME_LENGTH) {
      recordError('name', g(lang, 'uxPolicyNameMaxLength', { max: MAX_POLICY_NAME_LENGTH }));
    }

    const ruleResult = validateAndBuildQuotaRules(rules, 'policy', lang);
    Object.assign(mergedErrors, ruleResult.errors);
    if (!firstError && ruleResult.firstError) firstError = ruleResult.firstError;

    const trafficResult = validateAndBuildPolicyTraffic(trafficDraft, lang);
    Object.assign(mergedErrors, trafficResult.errors);
    if (!firstError && trafficResult.firstError) firstError = trafficResult.firstError;

    const accessResult = validateAndBuildAccessRules(
      accessDraft,
      { includeModel: true, scope: 'policy' },
      lang
    );
    Object.assign(mergedErrors, accessResult.errors);
    if (!firstError && accessResult.firstError) firstError = accessResult.firstError;

    const hasRules = ruleResult.rules.length > 0;
    const hasTraffic = Boolean(trafficResult.traffic);
    const hasAccess = Boolean(
      accessResult.modelAccess ||
        accessResult.ipAccess ||
        accessResult.endpointAccess ||
        accessResult.scheduleAccess
    );

    if (!firstError && !hasRules && !hasTraffic && !hasAccess) {
      recordError('policy', g(lang, 'policyEmptyError'));
    }

    if (Object.keys(mergedErrors).length > 0) {
      setErrors(mergedErrors);
      setSubmitError(firstError ?? g(lang, 'errorInvalidRequestGeneric'));
      if (
        Object.keys(mergedErrors).some(
          (key) =>
            ADVANCED_ERROR_KEYS[key] ||
            key.startsWith('scheduleWindow:') ||
            key.startsWith('model:')
        )
      ) {
        setAdvancedOpen(true);
      }
      if (bodyRef.current) {
        bodyRef.current.scrollTop = 0;
      }
      return;
    }

    setErrors({});
    setSubmitError(null);

    const currentBaseline = baselinePolicy ?? initialPolicy ?? null;
    const isEdit = mode === 'edit' && Boolean(currentBaseline);
    const builtTraffic: TrafficView | undefined = trafficResult.traffic
      ? isEdit
        ? attachEditTrafficRuleIds(trafficResult.traffic, currentBaseline?.traffic)
        : trafficResult.traffic
      : undefined;
    const modelAccess: ModelAccessView | undefined = isEdit
      ? withRuleId(accessResult.modelAccess, currentBaseline?.modelAccess?.ruleId)
      : accessResult.modelAccess;
    const ipAccess: IPAccessView | undefined = isEdit
      ? withRuleId(accessResult.ipAccess, currentBaseline?.ipAccess?.ruleId)
      : accessResult.ipAccess;
    const endpointAccess: EndpointAccessView | undefined = isEdit
      ? withRuleId(accessResult.endpointAccess, currentBaseline?.endpointAccess?.ruleId)
      : accessResult.endpointAccess;
    const scheduleAccess: ScheduleAccessView | undefined = isEdit
      ? withRuleId(accessResult.scheduleAccess, currentBaseline?.scheduleAccess?.ruleId)
      : accessResult.scheduleAccess;
    const payload: CreatePolicyRequest = {
      name: trimmedName,
      // Policy-level enforcement/action are always observed/notify; soft/hard
      // and reject live exclusively on rules[]. The backend validator rejects
      // any other top-level combination with HTTP 400.
      enforcement: 'observed',
      action: 'notify',
      rules: ruleResult.rules,
      ...(builtTraffic ? { traffic: builtTraffic } : {}),
      ...(modelAccess ? { modelAccess } : {}),
      ...(ipAccess ? { ipAccess } : {}),
      ...(endpointAccess ? { endpointAccess } : {}),
      ...(scheduleAccess ? { scheduleAccess } : {}),
    };

    if (isEdit && currentBaseline && currentBaseline.boundKeyCount > 0) {
      setPendingPayload(payload);
      setSubView('confirm_impact');
      if (bodyRef.current) {
        bodyRef.current.scrollTop = 0;
      }
      return;
    }

    void submitPayload(payload);
  };

  const activeBaseline = baselinePolicy ?? initialPolicy ?? null;

  const diffRows = useMemo(() => {
    if (!activeBaseline || !pendingPayload) return [];
    return buildPolicyDiffSummary(activeBaseline, pendingPayload, lang);
  }, [activeBaseline, pendingPayload, lang]);

  const headerTitle =
    mode === 'edit'
      ? g(lang, 'editPolicyTitle')
      : mode === 'clone'
        ? g(lang, 'uxClonePolicyTitle')
        : g(lang, 'uxCreatePolicyCta');

  const headerMeta: string[] = [];
  if (mode === 'edit' && activeBaseline) {
    headerMeta.push(activeBaseline.name);
    if (activeBaseline.boundKeyCount > 0) {
      headerMeta.push(`${g(lang, 'boundKeys')}: ${activeBaseline.boundKeyCount}`);
    }
  } else if (mode === 'clone' && initialPolicy) {
    headerMeta.push(initialPolicy.name);
  }
  const handleClose = () => {
    if (saving) return;
    onClose();
  };

  const footer =
    subView === 'confirm_impact' ? (
      <DrawerActionFooter
        left={
          <Button
            type="button"
            variant="ghost"
            size="sm"
            disabled={saving}
            onClick={() => setSubView('form')}
          >
            {g(lang, 'back')}
          </Button>
        }
        right={
          <Button
            type="button"
            variant="primary"
            size="sm"
            loading={saving}
            disabled={readOnly || conflictDetected || !pendingPayload}
            data-testid="policy-impact-confirm"
            onClick={() => {
              if (pendingPayload) void submitPayload(pendingPayload);
            }}
          >
            {g(lang, 'confirm')}
          </Button>
        }
      />
    ) : (
      <DrawerActionFooter
        left={
          <Button type="button" variant="ghost" size="sm" disabled={saving} onClick={handleClose}>
            {g(lang, 'cancel')}
          </Button>
        }
        right={
          <Button
            type="submit"
            form={formId}
            variant="primary"
            size="sm"
            loading={saving}
            disabled={readOnly || conflictDetected}
            data-testid="policy-editor-save"
          >
            {mode === 'edit' ? g(lang, 'save') : g(lang, 'create')}
          </Button>
        }
      />
    );

  return (
    <Drawer
      open={open}
      width={DRAWER_WIDTH.LG}
      onClose={handleClose}
      closeDisabled={saving}
      bodyRef={bodyRef}
      title={
        <DrawerIdentityHeader
          icon={<IconShield size={18} />}
          iconBoxed
          title={headerTitle}
          metaItems={headerMeta}
        />
      }
      footer={footer}
    >
      <DrawerBodyShell testId="policy-editor-drawer">
        <DrawerViewport>
          {subView === 'confirm_impact' && activeBaseline && pendingPayload ? (
            <div className={styles.subViewStack} data-testid="policy-impact-subview">
              <DrawerSubViewHeader
                backLabel={g(lang, 'back')}
                onBack={() => setSubView('form')}
                backDisabled={saving}
                title={g(lang, 'uxImpactSubViewTitle')}
              />

              <DrawerNotice
                tone="info"
                icon={<IconInfo size={16} />}
                title={g(lang, 'uxImpactAffectedKeys', { count: activeBaseline.boundKeyCount })}
              >
                {g(lang, 'uxImpactReassure')}
              </DrawerNotice>
              {conflictDetected ? (
                <DrawerNotice
                  tone="danger"
                  icon={<IconTriangleAlert size={16} />}
                  testId="policy-editor-conflict-notice"
                  action={
                    <Button
                      type="button"
                      variant="secondary"
                      size="sm"
                      loading={reloadingConflict}
                      data-testid="policy-editor-conflict-reload"
                      onClick={() => void handleConflictReload()}
                    >
                      {g(lang, 'refresh')}
                    </Button>
                  }
                >
                  {submitError ?? g(lang, 'errorRevisionConflict')}
                </DrawerNotice>
              ) : submitError ? (
                <DrawerNotice tone="danger" icon={<IconTriangleAlert size={16} />}>
                  {submitError}
                </DrawerNotice>
              ) : null}

              <DrawerSectionCard title={g(lang, 'impactTitle')}>
                {diffRows.length === 0 ? (
                  <DrawerEmptyBox>{g(lang, 'uxImpactNoChanges')}</DrawerEmptyBox>
                ) : (
                  <div className={styles.tableFlush}>
                    <table className={styles.diffTable} data-testid="policy-impact-diff">
                      <thead>
                        <tr>
                          <th>{g(lang, 'uxImpactSectionLabel')}</th>
                          <th>{g(lang, 'uxImpactBeforeLabel')}</th>
                          <th>{g(lang, 'uxImpactAfterLabel')}</th>
                        </tr>
                      </thead>
                      <tbody>
                        {diffRows.map((row) => (
                          <tr key={row.section}>
                            <td>{row.section}</td>
                            <td>{row.before}</td>
                            <td>{row.after}</td>
                          </tr>
                        ))}
                      </tbody>
                    </table>
                  </div>
                )}
              </DrawerSectionCard>
            </div>
          ) : (
            <form
              id={formId}
              className={styles.subViewStack}
              noValidate
              onSubmit={handleValidateAndSubmit}
            >
              {conflictDetected ? (
                <DrawerNotice
                  tone="danger"
                  icon={<IconTriangleAlert size={16} />}
                  testId="policy-editor-conflict-notice"
                  action={
                    <Button
                      type="button"
                      variant="secondary"
                      size="sm"
                      loading={reloadingConflict}
                      data-testid="policy-editor-conflict-reload"
                      onClick={() => void handleConflictReload()}
                    >
                      {g(lang, 'refresh')}
                    </Button>
                  }
                >
                  {submitError ?? g(lang, 'errorRevisionConflict')}
                </DrawerNotice>
              ) : submitError ? (
                <DrawerNotice
                  tone="danger"
                  icon={<IconTriangleAlert size={16} />}
                  testId="policy-editor-error-notice"
                >
                  {submitError}
                </DrawerNotice>
              ) : null}

              {mode === 'clone' ? (
                <DrawerNotice tone="info" icon={<IconInfo size={16} />}>
                  {g(lang, 'ruleIdRetiredNote')}
                </DrawerNotice>
              ) : null}

              {mode === 'create' ? (
                <DrawerSectionCard
                  title={g(lang, 'uxPresetsHeading')}
                  hint={g(lang, 'uxPresetsHint')}
                >
                  <div className={styles.presetGrid}>
                    {presets.map((preset) => {
                      const selected = selectedPresetId === preset.id;
                      const cardClass = [
                        styles.presetCard,
                        selected ? styles.presetCardSelected : '',
                      ]
                        .filter(Boolean)
                        .join(' ');
                      return (
                        <button
                          key={preset.id}
                          type="button"
                          className={cardClass}
                          aria-pressed={selected}
                          disabled={readOnly || saving}
                          data-testid={`policy-preset-${preset.id}`}
                          onClick={() => applyPreset(preset.id)}
                        >
                          <span className={styles.presetCardTitle}>{preset.title}</span>
                          <span className={styles.presetCardDesc}>{preset.description}</span>
                        </button>
                      );
                    })}
                  </div>
                </DrawerSectionCard>
              ) : null}

              <DrawerSectionCard
                title={g(lang, 'uxSectionBasicTitle')}
                hint={g(lang, 'uxSectionBasicHint')}
              >
                <div className={styles.subViewStack}>
                  <Input
                    required
                    label={g(lang, 'policyName')}
                    placeholder={g(lang, 'policyNamePlaceholder')}
                    maxLength={MAX_POLICY_NAME_LENGTH}
                    value={name}
                    disabled={readOnly || saving}
                    error={errors.name}
                    data-testid="policy-name-input"
                    onChange={(event) => {
                      setName(event.target.value);
                      if (errors.name) {
                        setErrors((prev) => {
                          const next = { ...prev };
                          delete next.name;
                          return next;
                        });
                      }
                    }}
                  />
                  <QuotaRuleBuilder
                    scope="policy"
                    rules={rules}
                    onChange={setRules}
                    disabled={readOnly || saving}
                    lang={lang}
                    errors={errors}
                    testIdPrefix="policy-rule"
                  />
                </div>
              </DrawerSectionCard>

              <DrawerSectionCard
                title={g(lang, 'policyFormTraffic')}
                hint={g(lang, 'uxSectionProtectionHint')}
              >
                <PolicyTrafficBasicEditor
                  draft={trafficDraft}
                  onChange={handleTrafficChange}
                  disabled={readOnly || saving}
                  lang={lang}
                  errors={errors}
                />
              </DrawerSectionCard>

              <CollapsibleSection
                title={g(lang, 'uxSectionAdvancedTitle')}
                summary={advancedSummary}
                open={advancedOpen}
                onToggle={() => setAdvancedOpen((prev) => !prev)}
                testId="policy-advanced-toggle"
              >
                <p className={styles.fieldHint}>{g(lang, 'uxSectionAdvancedHint')}</p>
                <AccessRulesEditor
                  draft={accessDraft}
                  onChange={setAccessDraft}
                  includeModel
                  scope="policy"
                  disabled={readOnly || saving}
                  lang={lang}
                  errors={errors}
                  testIdPrefix="policy-access"
                  resetKey={initKey}
                />
                <PolicyTrafficAdvancedEditor
                  draft={trafficDraft}
                  onChange={handleTrafficChange}
                  disabled={readOnly || saving}
                  lang={lang}
                  errors={errors}
                />
              </CollapsibleSection>
            </form>
          )}
        </DrawerViewport>
      </DrawerBodyShell>
    </Drawer>
  );
}
