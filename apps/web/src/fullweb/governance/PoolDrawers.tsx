import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { Drawer } from '@/components/ui/Drawer';
import { Button } from '@/components/ui/Button';
import { Input } from '@/components/ui/Input';
import { Select, type SelectOption } from '@/components/ui/Select';
import { Skeleton } from '@/components/ui/Skeleton';
import {
  DRAWER_WIDTH,
  DrawerActionFooter,
  DrawerBodyShell,
  DrawerDangerButton,
  DrawerDefinitionList,
  DrawerDlRow,
  DrawerEmptyBox,
  DrawerIdentityHeader,
  DrawerNotice,
  DrawerSectionCard,
  DrawerStatusPill,
  DrawerTabBar,
  DrawerTabPanel,
  DrawerViewport,
} from '@/components/common/WorkspaceDrawer';
import {
  IconDatabaseZap,
  IconKey,
  IconPencil,
  IconPlus,
  IconTrash2,
  IconTriangleAlert,
} from '@/components/ui/icons';
import { governanceText } from '@/i18n/governanceWorkspace';
import { useNotificationStore } from '@/stores';
import type { Key } from '../freshKeyMetadata';
import {
  formatGovernanceError,
  type GovernanceApi,
  type PoolView,
} from '../governanceApi';
import {
  POOL_STARTER_TEMPLATES,
  buildPoolPayload,
  createEmptyPoolDraft,
  formatTimestamp,
  poolToEditorDraft,
  serializePoolDraft,
  summarizeQuotaRule,
  type PoolEditorDraft,
} from './governanceModel';
import { QuotaRulesField } from './components/QuotaRulesField';
import styles from './governance.module.scss';

// --- Pool Detail & Member Management Drawer ---

export type PoolDetailTab = 'members' | 'rules';

export interface PoolDetailDrawerProps {
  open: boolean;
  pool: PoolView | null;
  canWrite: boolean;
  initialTab?: PoolDetailTab;
  api: GovernanceApi;
  availableKeys: Key[] | null;
  keysLoading: boolean;
  keysError?: string | null;
  onRetryKeys?: () => void;
  lang: string;
  onClose: () => void;
  onEdit: (pool: PoolView) => void;
  onToggleState: (pool: PoolView) => void;
  onDelete: (pool: PoolView) => void;
  onPoolUpdated: () => void;
  onUnauthorized: () => void;
}

export function PoolDetailDrawer({
  open,
  pool,
  canWrite,
  initialTab = 'members',
  api,
  availableKeys,
  keysLoading,
  keysError = null,
  onRetryKeys,
  lang,
  onClose,
  onEdit,
  onToggleState,
  onDelete,
  onPoolUpdated,
  onUnauthorized,
}: PoolDetailDrawerProps) {
  const showNotification = useNotificationStore((s) => s.showNotification);
  const [activeTab, setActiveTab] = useState<PoolDetailTab>(initialTab);
  const [detail, setDetail] = useState<PoolView | null>(null);
  const [detailLoading, setDetailLoading] = useState(false);
  const [detailError, setDetailError] = useState<string | null>(null);
  const [selectedKeyId, setSelectedKeyId] = useState('');
  const [addingMember, setAddingMember] = useState(false);
  const [confirmRemoveId, setConfirmRemoveId] = useState<string | null>(null);
  const [removingId, setRemovingId] = useState<string | null>(null);

  const reqSeqRef = useRef(0);
  const epochRef = useRef(0);
  const bodyRef = useRef<HTMLDivElement | null>(null);
  const poolId = pool?.id ?? null;

  useEffect(() => {
    if (!open) return;
    setActiveTab(initialTab);
    setSelectedKeyId('');
    setConfirmRemoveId(null);
  }, [open, initialTab, poolId]);

  const loadPoolDetail = useCallback(
    async (id: string, preserve: boolean) => {
      const seq = ++reqSeqRef.current;
      if (!preserve) setDetail(null);
      setDetailLoading(true);
      setDetailError(null);
      try {
        const fresh = await api.getPool(id);
        if (seq !== reqSeqRef.current) return;
        setDetail(fresh);
      } catch (err: unknown) {
        if (seq !== reqSeqRef.current) return;
        if (err && typeof err === 'object' && 'kind' in err && err.kind === 'authentication') {
          onUnauthorized();
          return;
        }
        setDetailError(formatGovernanceError(err, lang));
      } finally {
        if (seq === reqSeqRef.current) setDetailLoading(false);
      }
    },
    [api, lang, onUnauthorized]
  );

  useEffect(() => {
    epochRef.current += 1;
    setAddingMember(false);
    setConfirmRemoveId(null);
    setRemovingId(null);
    if (!open || !poolId) {
      reqSeqRef.current += 1;
      setDetail(null);
      setDetailError(null);
      return;
    }
    void loadPoolDetail(poolId, false);
  }, [open, poolId, loadPoolDetail]);

  // Reconcile cached detail monotonically by revision only — an older cached list
  // row must never downgrade a fresher direct GET detail.
  useEffect(() => {
    if (!pool || !detail || pool.id !== detail.id) return;
    if (pool.revision > detail.revision) {
      setDetail((prev) =>
        prev && prev.id === pool.id
          ? { ...prev, ...pool, memberIds: pool.memberIds ?? prev.memberIds }
          : prev
      );
    }
  }, [pool, detail]);

  const current = useMemo(
    () =>
      detail && detail.id === poolId
        ? pool && pool.id === detail.id && pool.revision > detail.revision
          ? { ...detail, ...pool, memberIds: pool.memberIds ?? detail.memberIds }
          : detail
        : pool,
    [detail, pool, poolId]
  );
  const memberIds = useMemo(() => detail?.memberIds ?? current?.memberIds ?? [], [detail, current]);
  const memberSet = useMemo(() => new Set(memberIds), [memberIds]);
  const memberCount = detail ? memberIds.length : current?.memberCount ?? 0;

  const keyById = useMemo(() => {
    const map = new Map<string, Key>();
    for (const k of availableKeys ?? []) {
      map.set(k.id, k);
    }
    return map;
  }, [availableKeys]);

  const candidateOptions: SelectOption[] = useMemo(() => {
    const opts: SelectOption[] = [];
    for (const k of availableKeys ?? []) {
      if (memberSet.has(k.id)) continue;
      if (k.revokedAtMs || k.runtimeState === 'revoked_observed' || k.lifecycle === 'superseded') {
        continue;
      }
      opts.push({
        value: k.id,
        label: `${k.name || governanceText(lang, 'unknownKeyName')} (${k.maskedPreview})`,
      });
    }
    return opts;
  }, [availableKeys, memberSet, lang]);

  async function handleAddMember() {
    if (!current || !selectedKeyId || addingMember) return;
    const targetPoolId = current.id;
    const epoch = epochRef.current;
    setAddingMember(true);
    try {
      await api.addPoolMember(targetPoolId, selectedKeyId);
      if (epoch !== epochRef.current) return;
      setSelectedKeyId('');
      showNotification(governanceText(lang, 'memberAddedToast'), 'success');
      onPoolUpdated();
      await loadPoolDetail(targetPoolId, true);
    } catch (err: unknown) {
      if (epoch !== epochRef.current) return;
      if (err && typeof err === 'object' && 'kind' in err && err.kind === 'authentication') {
        onUnauthorized();
        return;
      }
      showNotification(formatGovernanceError(err, lang), 'error');
    } finally {
      if (epoch === epochRef.current) setAddingMember(false);
    }
  }

  async function handleRemoveMember(keyId: string) {
    if (!current || removingId) return;
    const targetPoolId = current.id;
    const epoch = epochRef.current;
    setRemovingId(keyId);
    try {
      await api.removePoolMember(targetPoolId, keyId);
      if (epoch !== epochRef.current) return;
      setConfirmRemoveId(null);
      showNotification(governanceText(lang, 'memberRemovedToast'), 'success');
      onPoolUpdated();
      await loadPoolDetail(targetPoolId, true);
    } catch (err: unknown) {
      if (epoch !== epochRef.current) return;
      if (err && typeof err === 'object' && 'kind' in err && err.kind === 'authentication') {
        onUnauthorized();
        return;
      }
      showNotification(formatGovernanceError(err, lang), 'error');
    } finally {
      if (epoch === epochRef.current) setRemovingId(null);
    }
  }

  return (
    <Drawer
      open={open && Boolean(current)}
      onClose={onClose}
      width={DRAWER_WIDTH.MD}
      bodyRef={bodyRef}
      closeLabel={governanceText(lang, 'close')}
      title={
        current ? (
          <DrawerIdentityHeader
            icon={<IconDatabaseZap size={18} />}
            iconBoxed
            title={current.name}
            titleTrailing={
              <DrawerStatusPill
                tone={current.state === 'active' ? 'success' : 'neutral'}
                dot
              >
                {governanceText(lang, current.state === 'active' ? 'stateActive' : 'stateDisabled')}
              </DrawerStatusPill>
            }
            metaItems={[
              <span key="members">
                {governanceText(lang, 'boundKeysCount', { count: memberCount })}
              </span>,
            ]}
          />
        ) : null
      }
      footer={
        current && canWrite ? (
          <DrawerActionFooter
            left={
              <DrawerDangerButton
                type="button"
                disabled={memberCount > 0}
                title={
                  memberCount > 0
                    ? governanceText(lang, 'poolInUseHint', { count: memberCount })
                    : undefined
                }
                onClick={() => onDelete(current)}
              >
                <IconTrash2 size={14} />
                {governanceText(lang, 'delete')}
              </DrawerDangerButton>
            }
            right={
              <>
                <Button
                  type="button"
                  variant="secondary"
                  size="sm"
                  onClick={() => onToggleState(current)}
                >
                  {governanceText(lang, current.state === 'active' ? 'disable' : 'enable')}
                </Button>
                <Button type="button" variant="primary" size="sm" onClick={() => onEdit(current)}>
                  <IconPencil size={14} />
                  {governanceText(lang, 'edit')}
                </Button>
              </>
            }
          />
        ) : null
      }
    >
      {current ? (
        <DrawerBodyShell
          tabs={
            <DrawerTabBar
              ariaLabel={governanceText(lang, 'tabPools')}
              activeTab={activeTab}
              onChange={(tab) => setActiveTab(tab)}
              scrollContainerRef={bodyRef}
              items={[
                {
                  id: 'members',
                  label: governanceText(lang, 'drawerMembersTab'),
                  count: memberCount,
                  testId: 'pool-detail-tab-members',
                },
                {
                  id: 'rules',
                  label: governanceText(lang, 'drawerRulesTab'),
                  count: current.rules.length,
                  testId: 'pool-detail-tab-rules',
                },
              ]}
            />
          }
        >
          <DrawerViewport>
            {detailError ? (
              <DrawerNotice
                tone="danger"
                icon={<IconTriangleAlert size={16} />}
                action={
                  <Button
                    type="button"
                    variant="secondary"
                    size="xs"
                    onClick={() => void loadPoolDetail(current.id, true)}
                  >
                    {governanceText(lang, 'retry')}
                  </Button>
                }
              >
                {detailError}
              </DrawerNotice>
            ) : null}

            <DrawerTabPanel hidden={activeTab !== 'members'}>
              {canWrite ? (
              <DrawerSectionCard title={governanceText(lang, 'addMemberHeading')}>
                {keysError && !availableKeys ? (
                  <DrawerNotice
                    tone="danger"
                    icon={<IconTriangleAlert size={15} />}
                    action={
                      onRetryKeys ? (
                        <Button
                          type="button"
                          variant="secondary"
                          size="xs"
                          onClick={onRetryKeys}
                        >
                          {governanceText(lang, 'retry')}
                        </Button>
                      ) : undefined
                    }
                  >
                    {governanceText(lang, 'keysLoadFailed')}
                  </DrawerNotice>
                ) : keysLoading && !availableKeys ? (
                  <Skeleton height={36} />
                ) : candidateOptions.length > 0 ? (
                  <div className={styles.memberAddBar}>
                    <div className={styles.memberPicker}>
                      <Select
                        value={selectedKeyId}
                        options={candidateOptions}
                        placeholder={governanceText(lang, 'selectKeyPlaceholder')}
                        ariaLabel={governanceText(lang, 'addMemberHeading')}
                        disabled={addingMember}
                        onChange={setSelectedKeyId}
                      />
                    </div>
                    <Button
                      type="button"
                      variant="primary"
                      size="sm"
                      loading={addingMember}
                      disabled={!selectedKeyId || addingMember}
                      onClick={() => void handleAddMember()}
                      data-testid="pool-add-member-btn"
                    >
                      <IconPlus size={14} />
                      {governanceText(lang, 'addMemberBtn')}
                    </Button>
                  </div>
                ) : (
                  <span className={styles.mutedText}>
                    {governanceText(lang, 'noAvailableKeysToAdd')}
                  </span>
                )}
              </DrawerSectionCard>
              ) : null}

              {detailLoading && !detail ? (
                <div className={styles.drawerSkeletonSurface}>
                  <Skeleton height={44} />
                  <Skeleton height={44} />
                </div>
              ) : memberIds.length === 0 ? (
                <DrawerEmptyBox>{governanceText(lang, 'membersEmpty')}</DrawerEmptyBox>
              ) : (
                <DrawerSectionCard>
                  <div className={styles.entityList}>
                    {memberIds.map((keyId) => {
                      const info = keyById.get(keyId);
                      const isConfirming = confirmRemoveId === keyId;
                      const isBusy = removingId === keyId;
                      return (
                        <div key={keyId} className={styles.entityRow}>
                          <div className={styles.identityCell}>
                            <span
                              className={[
                                styles.entityIconTile,
                                styles.entityIconTileSm,
                                styles.iconTileInfo,
                              ].join(' ')}
                              aria-hidden="true"
                            >
                              <IconKey size={13} />
                            </span>
                            <div className={styles.entityRowMain}>
                              <div className={styles.entityRowTitle}>
                                <span>{info?.name || governanceText(lang, 'unknownKeyName')}</span>
                              </div>
                              <span className={styles.entityRowMeta}>
                                {info?.maskedPreview || keyId.slice(0, 12)}
                              </span>
                            </div>
                          </div>
                          {canWrite ? (
                            <div className={styles.rowActions}>
                              {isConfirming ? (
                                <>
                                  <Button
                                    type="button"
                                    variant="ghost"
                                    size="xs"
                                    disabled={isBusy}
                                    onClick={() => setConfirmRemoveId(null)}
                                  >
                                    {governanceText(lang, 'cancel')}
                                  </Button>
                                  <Button
                                    type="button"
                                    variant="danger"
                                    size="xs"
                                    loading={isBusy}
                                    onClick={() => void handleRemoveMember(keyId)}
                                  >
                                    {governanceText(lang, 'confirmRemoveMember')}
                                  </Button>
                                </>
                              ) : (
                                <Button
                                  type="button"
                                  variant="secondary"
                                  size="xs"
                                  disabled={isBusy}
                                  onClick={() => setConfirmRemoveId(keyId)}
                                >
                                  {governanceText(lang, 'removeMember')}
                                </Button>
                              )}
                            </div>
                          ) : null}
                        </div>
                      );
                    })}
                  </div>
                </DrawerSectionCard>
              )}
            </DrawerTabPanel>

            <DrawerTabPanel hidden={activeTab !== 'rules'}>
              <div className={styles.drawerHeroCard}>
                <div className={styles.drawerHeroTop}>
                  <span
                    className={[
                      styles.entityIconTile,
                      styles.entityIconTileLg,
                      current.state === 'active' ? styles.iconTileSuccess : styles.iconTileNeutral,
                    ].join(' ')}
                    aria-hidden="true"
                  >
                    <IconDatabaseZap size={19} />
                  </span>
                  <div className={styles.drawerHeroText}>
                    <div className={styles.drawerHeroTitleRow}>
                      <h4 className={styles.drawerHeroTitle}>{current.name}</h4>
                      <DrawerStatusPill
                        tone={current.state === 'active' ? 'success' : 'neutral'}
                        dot
                      >
                        {governanceText(
                          lang,
                          current.state === 'active' ? 'stateActive' : 'stateDisabled'
                        )}
                      </DrawerStatusPill>
                    </div>
                    <div className={styles.drawerHeroMeta}>
                      <span>#{current.revision}</span>
                      <span>
                        {governanceText(lang, 'boundKeysCount', { count: memberIds.length })}
                      </span>
                    </div>
                  </div>
                </div>
              </div>

              <DrawerSectionCard title={governanceText(lang, 'drawerRulesTab')}>
                <div className={styles.specRuleList}>
                  {current.rules.map((rule, idx) => (
                    <div key={rule.id ?? idx} className={styles.specRuleCard}>
                      <span className={styles.specRuleIndex}>#{idx + 1}</span>
                      <div className={styles.entityRowMain}>
                        <span className={styles.entityRowTitle}>
                          {summarizeQuotaRule(rule, lang, 'soft')}
                        </span>
                        {rule.modelSelector ? (
                          <span className={styles.entityRowMeta}>{rule.modelSelector}</span>
                        ) : null}
                      </div>
                    </div>
                  ))}
                </div>
              </DrawerSectionCard>

              <DrawerSectionCard title={governanceText(lang, 'sectionMeta')}>
                <DrawerDefinitionList>
                  <DrawerDlRow label={governanceText(lang, 'metaRevision')} mono>
                    #{current.revision}
                  </DrawerDlRow>
                  <DrawerDlRow label={governanceText(lang, 'metaUpdatedAt')}>
                    {formatTimestamp(current.updatedAtMs, lang)}
                  </DrawerDlRow>
                  <DrawerDlRow label={governanceText(lang, 'metaCreatedAt')}>
                    {formatTimestamp(current.createdAtMs, lang)}
                  </DrawerDlRow>
                </DrawerDefinitionList>
              </DrawerSectionCard>
            </DrawerTabPanel>
          </DrawerViewport>
        </DrawerBodyShell>
      ) : null}
    </Drawer>
  );
}

// --- Pool Editor Drawer ---

export type PoolEditorMode = { kind: 'create' } | { kind: 'edit'; pool: PoolView };

export interface PoolEditorDrawerProps {
  open: boolean;
  mode: PoolEditorMode | null;
  api: GovernanceApi;
  lang: string;
  onClose: () => void;
  onSaved: (pool: PoolView) => void;
  onDirtyChange?: (dirty: boolean) => void;
  onUnauthorized: () => void;
}

export function PoolEditorDrawer({
  open,
  mode,
  api,
  lang,
  onClose,
  onSaved,
  onDirtyChange,
  onUnauthorized,
}: PoolEditorDrawerProps) {
  const showConfirmation = useNotificationStore((s) => s.showConfirmation);
  const showNotification = useNotificationStore((s) => s.showNotification);

  const [draft, setDraft] = useState<PoolEditorDraft>(createEmptyPoolDraft);
  const [selectedTpl, setSelectedTpl] = useState('team_tokens');
  const [baseline, setBaseline] = useState('');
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
      : `edit:${mode.pool.id}:${mode.pool.revision}`;
  const sessionSeqRef = useRef(0);
  const prevModeRef = useRef<PoolEditorMode | null>(null);
  if (prevModeRef.current !== mode) {
    prevModeRef.current = mode;
    sessionSeqRef.current += 1;
  }

  useEffect(() => {
    if (!mode) return;
    const initial =
      mode.kind === 'edit' ? poolToEditorDraft(mode.pool) : createEmptyPoolDraft();
    setDraft(initial);
    setBaseline(serializePoolDraft(initial));
    setSelectedTpl('team_tokens');
    setErrors({});
    setSubmitError(null);
    setSubmitting(false);
  }, [modeKey]); // eslint-disable-line react-hooks/exhaustive-deps

  const isDirty = useMemo(() => {
    if (!mode) return false;
    return serializePoolDraft(draft) !== baseline;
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
    const built = buildPoolPayload({ ...draft, name: draft.name.trim() || 'preview' }, lang);
    if (!built.createRequest) return null;
    return built.createRequest.rules.map((r) => summarizeQuotaRule(r, lang, 'soft')).join(' · ');
  }, [draft, lang]);

  async function handleSubmit() {
    if (!mode || submitting) return;
    const submitApi = api;
    const submitSession = sessionSeqRef.current;
    setSubmitError(null);
    const built = buildPoolPayload(
      draft,
      lang,
      mode.kind === 'edit' ? mode.pool.revision : undefined
    );
    if (Object.keys(built.errors).length > 0) {
      setErrors(built.errors);
      return;
    }
    setErrors({});
    setSubmitting(true);
    try {
      let saved: PoolView;
      if (mode.kind === 'edit' && built.updateRequest) {
        saved = await submitApi.updatePool(mode.pool.id, built.updateRequest);
        if (
          !mountedRef.current ||
          submitApi !== apiRef.current ||
          submitSession !== sessionSeqRef.current
        ) {
          return;
        }
        showNotification(governanceText(lang, 'poolUpdatedToast', { name: saved.name }), 'success');
      } else if (built.createRequest) {
        saved = await submitApi.createPool(built.createRequest);
        if (
          !mountedRef.current ||
          submitApi !== apiRef.current ||
          submitSession !== sessionSeqRef.current
        ) {
          return;
        }
        showNotification(governanceText(lang, 'poolCreatedToast', { name: saved.name }), 'success');
      } else {
        return;
      }
      setBaseline(serializePoolDraft(draft));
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

  return (
    <Drawer
      open={open && Boolean(mode)}
      onClose={onClose}
      onBeforeClose={handleBeforeClose}
      closeDisabled={submitting}
      width={DRAWER_WIDTH.LG}
      closeLabel={governanceText(lang, 'close')}
      title={
        <DrawerIdentityHeader
          icon={<IconDatabaseZap size={18} />}
          iconBoxed
          title={
            mode?.kind === 'edit'
              ? governanceText(lang, 'editorEditPoolTitle', { name: mode.pool.name })
              : governanceText(lang, 'editorCreatePoolTitle')
          }
        />
      }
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
                data-testid="pool-editor-submit-btn"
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
        <DrawerBodyShell testId="pool-editor-drawer">
          <DrawerViewport>
            {submitError ? (
              <DrawerNotice tone="danger" icon={<IconTriangleAlert size={16} />}>
                {submitError}
              </DrawerNotice>
            ) : null}

            {mode.kind === 'create' ? (
              <div className={styles.templateSection}>
                <div className={styles.templateHeader}>
                  <span className={styles.templateTitle}>
                    {governanceText(lang, 'quickStartLabel')}
                  </span>
                </div>
                <div className={styles.templateGrid}>
                  {POOL_STARTER_TEMPLATES.map((tpl) => (
                    <button
                      key={tpl.id}
                      type="button"
                      disabled={submitting}
                      className={[
                        styles.templateCard,
                        selectedTpl === tpl.id ? styles.templateCardActive : '',
                      ]
                        .filter(Boolean)
                        .join(' ')}
                      onClick={() => {
                        setSelectedTpl(tpl.id);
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

            {livePreview ? (
              <div className={styles.previewBox}>
                <span className={styles.previewLabel}>
                  {governanceText(lang, 'livePreviewLabel')}
                </span>
                <span className={styles.previewText}>{livePreview}</span>
              </div>
            ) : null}

            <DrawerSectionCard>
              <Input
                label={governanceText(lang, 'fieldPoolName')}
                error={errors.name}
                value={draft.name}
                disabled={submitting}
                maxLength={128}
                placeholder={governanceText(lang, 'fieldPoolNamePlaceholder')}
                onChange={(e) => {
                  setDraft((prev) => ({ ...prev, name: e.target.value }));
                  if (errors.name) setErrors((prev) => ({ ...prev, name: '' }));
                }}
              />
            </DrawerSectionCard>

            <DrawerSectionCard
              title={governanceText(lang, 'drawerRulesTab')}
              hint={governanceText(lang, 'poolRulesHint')}
            >
              {errors.rules ? (
                <span className={styles.fieldError} role="alert">
                  {errors.rules}
                </span>
              ) : null}
              <QuotaRulesField
                lang={lang}
                mode="pool"
                rules={draft.rules}
                errors={errors}
                disabled={submitting}
                onChange={(rules) => setDraft((prev) => ({ ...prev, rules }))}
              />
            </DrawerSectionCard>
          </DrawerViewport>
        </DrawerBodyShell>
      ) : null}
    </Drawer>
  );
}
