import { useMemo, useState, type KeyboardEvent } from 'react';
import { Button } from '@/components/ui/Button';
import { Input } from '@/components/ui/Input';
import { SegmentedTabs } from '@/components/ui/SegmentedTabs';
import { Select, type SelectOption } from '@/components/ui/Select';
import { Skeleton } from '@/components/ui/Skeleton';
import { DrawerNotice } from '@/components/common/WorkspaceDrawer';
import { ToggleSwitch } from '@/components/ui/ToggleSwitch';
import {
  IconCheck,
  IconClock,
  IconCode,
  IconRefreshCw,
  IconSearch,
  IconSlidersHorizontal,
  IconPlus,
  IconBot,
  IconTrash2,
  IconTriangleAlert,
  IconX,
} from '@/components/ui/icons';
import { governanceText, type GovernanceTextKey } from '@/i18n/governanceWorkspace';
import { classifyModels, type ModelInfo } from '@/utils/models';
import {
  COMMON_TIMEZONES,
  VALID_ENDPOINT_PROTOCOLS,
  hhmmToMinutes,
  nextClientKey,
  splitLinesCaseSensitive,
  splitListInput,
  type EndpointAccessDraft,
  type IpAccessDraft,
  type ModelAccessDraft,
  type ScheduleAccessDraft,
  type ScheduleWindowDraft,
} from '../governanceModel';
import styles from '../governance.module.scss';

const DAY_KEYS: { day: number; key: GovernanceTextKey }[] = [
  { day: 1, key: 'dayMon' },
  { day: 2, key: 'dayTue' },
  { day: 3, key: 'dayWed' },
  { day: 4, key: 'dayThu' },
  { day: 5, key: 'dayFri' },
  { day: 6, key: 'daySat' },
  { day: 0, key: 'daySun' },
];

export interface AccessFieldsProps {
  lang: string;
  layout?: 'cards' | 'flat';
  modelAccess?: ModelAccessDraft;
  onModelAccessChange?: (next: ModelAccessDraft) => void;
  gatewayModels?: ModelInfo[];
  gatewayModelsLoading?: boolean;
  gatewayModelsError?: string | null;
  onRefreshGatewayModels?: () => void;
  ipAccess: IpAccessDraft;
  onIpAccessChange: (next: IpAccessDraft) => void;
  endpointAccess: EndpointAccessDraft;
  onEndpointAccessChange: (next: EndpointAccessDraft) => void;
  scheduleAccess: ScheduleAccessDraft;
  onScheduleAccessChange: (next: ScheduleAccessDraft) => void;
  errors?: Record<string, string>;
  disabled?: boolean;
}

export function AccessFields({
  lang,
  layout = 'cards',
  modelAccess,
  onModelAccessChange,
  gatewayModels = [],
  gatewayModelsLoading = false,
  gatewayModelsError = null,
  onRefreshGatewayModels,
  ipAccess,
  onIpAccessChange,
  endpointAccess,
  onEndpointAccessChange,
  scheduleAccess,
  onScheduleAccessChange,
  errors = {},
  disabled = false,
}: AccessFieldsProps) {
  const isFlat = layout === 'flat';
  const sectionClass = (enabled: boolean) =>
    isFlat
      ? styles.flatAccessSection
      : [styles.moduleCard, enabled ? styles.moduleCardActive : ''].filter(Boolean).join(' ');
  const headerClass = (enabled: boolean) =>
    isFlat
      ? styles.flatAccessHeader
      : [styles.moduleHeader, enabled ? styles.moduleHeaderActive : ''].filter(Boolean).join(' ');
  const bodyClass = isFlat ? styles.flatAccessBody : styles.moduleBody;
  const [modelDraft, setModelDraft] = useState('');
  const [modelSearch, setModelSearch] = useState('');
  const [activeModelGroup, setActiveModelGroup] = useState<string>('all');

  const selectedModelKeys = useMemo(
    () => new Set((modelAccess?.models ?? []).map((m) => m.toLowerCase())),
    [modelAccess?.models]
  );

  const groupedGatewayModels = useMemo(
    () =>
      classifyModels(gatewayModels, {
        otherLabel: governanceText(lang, 'modelsPickerOtherGroup'),
      }),
    [gatewayModels, lang]
  );

  const effectiveActiveGroup = useMemo(() => {
    if (activeModelGroup === 'all') return 'all';
    return groupedGatewayModels.some((g) => g.id === activeModelGroup)
      ? activeModelGroup
      : 'all';
  }, [activeModelGroup, groupedGatewayModels]);

  const filteredModelGroups = useMemo(() => {
    const query = modelSearch.trim().toLowerCase();
    return groupedGatewayModels
      .filter((group) => effectiveActiveGroup === 'all' || group.id === effectiveActiveGroup)
      .map((group) => {
        if (!query) return group;
        const groupMatches = group.label.toLowerCase().includes(query);
        const items = groupMatches
          ? group.items
          : group.items.filter(
              (item) =>
                item.name.toLowerCase().includes(query) ||
                Boolean(item.alias && item.alias.toLowerCase().includes(query)) ||
                Boolean(item.displayName && item.displayName.toLowerCase().includes(query))
            );
        return { ...group, items };
      })
      .filter((group) => group.items.length > 0);
  }, [groupedGatewayModels, effectiveActiveGroup, modelSearch]);

  const showGatewayPicker =
    Boolean(onRefreshGatewayModels) ||
    gatewayModels.length > 0 ||
    gatewayModelsLoading ||
    Boolean(gatewayModelsError);

  function toggleGatewayModel(modelName: string) {
    if (!modelAccess || !onModelAccessChange || disabled) return;
    const key = modelName.toLowerCase();
    if (selectedModelKeys.has(key)) {
      onModelAccessChange({
        ...modelAccess,
        models: modelAccess.models.filter((m) => m.toLowerCase() !== key),
      });
      return;
    }
    onModelAccessChange({
      ...modelAccess,
      models: [...modelAccess.models, modelName],
    });
  }

  function toggleGatewayGroup(items: ModelInfo[], allSelected: boolean) {
    if (!modelAccess || !onModelAccessChange || disabled || items.length === 0) return;
    const groupKeys = new Set(items.map((item) => item.name.toLowerCase()));
    if (allSelected) {
      onModelAccessChange({
        ...modelAccess,
        models: modelAccess.models.filter((m) => !groupKeys.has(m.toLowerCase())),
      });
      return;
    }
    const existing = new Set(modelAccess.models.map((m) => m.toLowerCase()));
    const merged = [...modelAccess.models];
    for (const item of items) {
      const key = item.name.toLowerCase();
      if (!existing.has(key)) {
        existing.add(key);
        merged.push(item.name);
      }
    }
    onModelAccessChange({ ...modelAccess, models: merged });
  }

  const modeOptions = [
    { id: 'allowlist' as const, label: governanceText(lang, 'modeAllowlist') },
    { id: 'denylist' as const, label: governanceText(lang, 'modeDenylist') },
  ];

  function commitModelInput() {
    if (!modelAccess || !onModelAccessChange) return;
    const entries = splitListInput(modelDraft);
    if (entries.length === 0) return;
    const existing = new Set(modelAccess.models.map((m) => m.toLowerCase()));
    const merged = [...modelAccess.models];
    for (const entry of entries) {
      if (!existing.has(entry.toLowerCase())) {
        existing.add(entry.toLowerCase());
        merged.push(entry);
      }
    }
    onModelAccessChange({ ...modelAccess, models: merged });
    setModelDraft('');
  }

  function handleModelKeyDown(event: KeyboardEvent<HTMLInputElement>) {
    if (event.key === 'Enter' || event.key === ',') {
      event.preventDefault();
      commitModelInput();
    }
  }

  function toggleProtocol(proto: string) {
    const exists = endpointAccess.protocols.includes(proto);
    const protocols = exists
      ? endpointAccess.protocols.filter((p) => p !== proto)
      : [...endpointAccess.protocols, proto];
    onEndpointAccessChange({ ...endpointAccess, protocols });
  }

  function updateScheduleWindow(clientKey: string, partial: Partial<ScheduleWindowDraft>) {
    onScheduleAccessChange({
      ...scheduleAccess,
      windows: scheduleAccess.windows.map((w) =>
        w.clientKey === clientKey ? { ...w, ...partial } : w
      ),
    });
  }

  function toggleDay(win: ScheduleWindowDraft, day: number) {
    const exists = win.days.includes(day);
    const days = exists ? win.days.filter((d) => d !== day) : [...win.days, day].sort((a, b) => a - b);
    updateScheduleWindow(win.clientKey, { days });
  }

  const ipCount = splitListInput(ipAccess.rawText).length;
  const tzOptions: SelectOption[] = COMMON_TIMEZONES.some((tz) => tz === scheduleAccess.timezone)
    ? COMMON_TIMEZONES.map((tz) => ({ value: tz, label: tz }))
    : [
        { value: scheduleAccess.timezone, label: scheduleAccess.timezone },
        ...COMMON_TIMEZONES.map((tz) => ({ value: tz, label: tz })),
      ];

  return (
    <div className={isFlat ? styles.flatAccessList : styles.ruleList}>
      {/* Model access (policy only) */}
      {modelAccess && onModelAccessChange ? (
        <div className={sectionClass(modelAccess.enabled)}>
          <div className={headerClass(modelAccess.enabled)}>
            <div className={styles.moduleHeaderLeading}>
              <span
                className={[
                  styles.entityIconTile,
                  styles.entityIconTileSm,
                  modelAccess.enabled ? styles.iconTileInfo : styles.iconTileNeutral,
                ].join(' ')}
                aria-hidden="true"
              >
                <IconBot size={14} />
              </span>
              <div className={styles.moduleHeaderText}>
                <div className={styles.moduleTitleRow}>
                  <span className={styles.moduleTitle}>{governanceText(lang, 'sectionModels')}</span>
                </div>
                <span className={styles.moduleDesc}>{governanceText(lang, 'modelsDesc')}</span>
              </div>
            </div>
            <ToggleSwitch
              checked={modelAccess.enabled}
              disabled={disabled}
              ariaLabel={governanceText(lang, 'sectionModels')}
              onChange={(checked) => onModelAccessChange({ ...modelAccess, enabled: checked })}
            />
          </div>

          {modelAccess.enabled ? (
            <div className={bodyClass}>
              <div className={styles.modelModeBar}>
                <SegmentedTabs
                  variant="joined"
                  size="sm"
                  responsiveFullWidth={false}
                  ariaLabel={governanceText(lang, 'sectionModels')}
                  items={modeOptions}
                  activeTab={modelAccess.mode}
                  onChange={(mode) => onModelAccessChange({ ...modelAccess, mode })}
                />
                {modelAccess.models.length > 0 ? (
                  <div className={styles.modelSelectedMeta}>
                    <span className={styles.quietCountTag}>
                      {governanceText(lang, 'modelsSelectedCount', {
                        count: modelAccess.models.length,
                      })}
                    </span>
                    <Button
                      type="button"
                      variant="ghost"
                      size="sm"
                      disabled={disabled}
                      onClick={() => onModelAccessChange({ ...modelAccess, models: [] })}
                    >
                      {governanceText(lang, 'clearAll')}
                    </Button>
                  </div>
                ) : null}
              </div>

              {modelAccess.models.length > 0 ? (
                <div className={styles.tagList} data-testid="selected-models-list">
                  {modelAccess.models.map((model) => (
                    <span key={model} className={styles.tagChip}>
                      {model}
                      <button
                        type="button"
                        className={styles.tagRemoveBtn}
                        disabled={disabled}
                        aria-label={`${governanceText(lang, 'removeRule')} ${model}`}
                        onClick={() =>
                          onModelAccessChange({
                            ...modelAccess,
                            models: modelAccess.models.filter((m) => m !== model),
                          })
                        }
                      >
                        <IconX size={12} />
                      </button>
                    </span>
                  ))}
                </div>
              ) : null}

              {modelAccess.mode === 'allowlist' && modelAccess.models.length === 0 ? (
                <DrawerNotice tone="warning" icon={<IconTriangleAlert size={15} />}>
                  {governanceText(lang, 'emptyAllowlistWarning')}
                </DrawerNotice>
              ) : null}

              {showGatewayPicker ? (
                <div className={styles.modelPickerBox} data-testid="gateway-model-picker">
                  <div className={styles.modelPickerHeader}>
                    <div className={styles.modelPickerTitleRow}>
                      <span className={styles.modelPickerTitle}>
                        {governanceText(lang, 'modelsPickerTitle')}
                      </span>
                      {gatewayModels.length > 0 ? (
                        <span className={styles.modelPickerTotal}>{gatewayModels.length}</span>
                      ) : null}
                    </div>
                    <div className={styles.modelPickerTools}>
                      {gatewayModels.length > 0 ? (
                        <div className={styles.modelPickerSearchWrap}>
                          <IconSearch size={13} className={styles.modelPickerSearchIcon} />
                          <input
                            type="text"
                            className={styles.modelPickerSearch}
                            value={modelSearch}
                            disabled={disabled}
                            placeholder={governanceText(lang, 'modelsPickerSearchPlaceholder')}
                            aria-label={governanceText(lang, 'modelsPickerSearchPlaceholder')}
                            onChange={(e) => setModelSearch(e.target.value)}
                          />
                          {modelSearch ? (
                            <button
                              type="button"
                              className={styles.modelPickerSearchClear}
                              aria-label={governanceText(lang, 'clearAll')}
                              onClick={() => setModelSearch('')}
                            >
                              <IconX size={11} />
                            </button>
                          ) : null}
                        </div>
                      ) : null}
                      {onRefreshGatewayModels ? (
                        <button
                          type="button"
                          className={styles.modelPickerRefreshBtn}
                          disabled={disabled || gatewayModelsLoading}
                          title={governanceText(lang, 'modelsPickerRefresh')}
                          aria-label={governanceText(lang, 'modelsPickerRefresh')}
                          onClick={onRefreshGatewayModels}
                        >
                          <IconRefreshCw
                            size={13}
                            className={gatewayModelsLoading ? styles.spinIcon : undefined}
                          />
                        </button>
                      ) : null}
                    </div>
                  </div>

                  {gatewayModelsLoading && gatewayModels.length === 0 ? (
                    <div className={styles.modelPickerSkeleton} data-testid="gateway-models-loading">
                      <Skeleton height={26} />
                      <Skeleton height={26} />
                    </div>
                  ) : gatewayModelsError && gatewayModels.length === 0 ? (
                    <div className={styles.modelPickerFeedback} role="status">
                      <span>{gatewayModelsError}</span>
                      {onRefreshGatewayModels ? (
                        <Button
                          type="button"
                          variant="ghost"
                          size="sm"
                          disabled={disabled || gatewayModelsLoading}
                          onClick={onRefreshGatewayModels}
                        >
                          {governanceText(lang, 'modelsPickerRetry')}
                        </Button>
                      ) : null}
                    </div>
                  ) : gatewayModels.length === 0 ? (
                    <div className={styles.modelPickerFeedback} role="status">
                      <span>{governanceText(lang, 'modelsPickerEmpty')}</span>
                    </div>
                  ) : (
                    <>
                      {gatewayModelsError ? (
                        <div
                          className={styles.modelPickerStaleNotice}
                          role="alert"
                          data-testid="gateway-models-stale-notice"
                        >
                          <IconTriangleAlert size={14} className={styles.modelPickerStaleIcon} />
                          <span className={styles.modelPickerStaleText}>
                            {governanceText(lang, 'modelsPickerStaleNotice', {
                              error: gatewayModelsError,
                            })}
                          </span>
                          {onRefreshGatewayModels ? (
                            <Button
                              type="button"
                              variant="ghost"
                              size="sm"
                              disabled={disabled || gatewayModelsLoading}
                              onClick={onRefreshGatewayModels}
                            >
                              {governanceText(lang, 'modelsPickerRetry')}
                            </Button>
                          ) : null}
                        </div>
                      ) : null}
                      {groupedGatewayModels.length > 1 ? (
                        <SegmentedTabs
                          size="sm"
                          responsiveFullWidth={false}
                          className={styles.modelGroupSegmented}
                          ariaLabel={governanceText(lang, 'modelsPickerTitle')}
                          activeTab={effectiveActiveGroup}
                          onChange={(groupId) => setActiveModelGroup(groupId)}
                          items={[
                            {
                              id: 'all',
                              testId: 'model-group-tab-all',
                              label: (
                                <span className={styles.modelGroupTabLabel}>
                                  <span>{governanceText(lang, 'modelsPickerAllGroup')}</span>
                                  <span className={styles.modelGroupTabCount}>
                                    {gatewayModels.length}
                                  </span>
                                </span>
                              ),
                            },
                            ...groupedGatewayModels.map((group) => {
                              const selectedCount = group.items.filter((item) =>
                                selectedModelKeys.has(item.name.toLowerCase())
                              ).length;
                              return {
                                id: group.id,
                                testId: `model-group-tab-${group.id}`,
                                label: (
                                  <span className={styles.modelGroupTabLabel}>
                                    <span>{group.label}</span>
                                    <span
                                      className={[
                                        styles.modelGroupTabCount,
                                        selectedCount > 0 ? styles.modelGroupTabCountSelected : '',
                                      ]
                                        .filter(Boolean)
                                        .join(' ')}
                                    >
                                      {selectedCount > 0
                                        ? `${selectedCount}/${group.items.length}`
                                        : group.items.length}
                                    </span>
                                  </span>
                                ),
                              };
                            }),
                          ]}
                        />
                      ) : null}

                      {filteredModelGroups.length === 0 ? (
                        <div className={styles.modelPickerFeedback} role="status">
                          <span>{governanceText(lang, 'modelsPickerNoMatch')}</span>
                        </div>
                      ) : (
                        <div className={styles.modelGroupList}>
                          {filteredModelGroups.map((group) => {
                            const selectedCount = group.items.filter((item) =>
                              selectedModelKeys.has(item.name.toLowerCase())
                            ).length;
                            const allSelected =
                              group.items.length > 0 && selectedCount === group.items.length;
                            return (
                              <div
                                key={group.id}
                                className={styles.modelGroupSection}
                                data-testid={`model-group-section-${group.id}`}
                              >
                                <div className={styles.modelGroupSectionHeader}>
                                  <div className={styles.modelGroupSectionMeta}>
                                    <span className={styles.modelGroupSectionTitle}>
                                      {group.label}
                                    </span>
                                    <span className={styles.modelGroupSectionCount}>
                                      {selectedCount > 0
                                        ? `${selectedCount}/${group.items.length}`
                                        : group.items.length}
                                    </span>
                                  </div>
                                  <button
                                    type="button"
                                    className={styles.modelGroupToggleBtn}
                                    disabled={disabled}
                                    data-testid={`model-group-toggle-${group.id}`}
                                    onClick={() => toggleGatewayGroup(group.items, allSelected)}
                                  >
                                    {governanceText(
                                      lang,
                                      allSelected
                                        ? 'modelsPickerClearGroup'
                                        : 'modelsPickerSelectGroup'
                                    )}
                                  </button>
                                </div>
                                <div className={styles.modelOptionGrid}>
                                  {group.items.map((item) => {
                                    const selected = selectedModelKeys.has(item.name.toLowerCase());
                                    return (
                                      <button
                                        key={item.name}
                                        type="button"
                                        disabled={disabled}
                                        aria-pressed={selected}
                                        data-testid={`gateway-model-opt-${item.name}`}
                                        className={[
                                          styles.modelOptionBtn,
                                          selected ? styles.modelOptionBtnSelected : '',
                                        ]
                                          .filter(Boolean)
                                          .join(' ')}
                                        onClick={() => toggleGatewayModel(item.name)}
                                      >
                                        {selected ? (
                                          <IconCheck
                                            size={12}
                                            className={styles.modelOptionCheckIcon}
                                            aria-hidden="true"
                                          />
                                        ) : null}
                                        <span className={styles.modelOptionName}>{item.name}</span>
                                      </button>
                                    );
                                  })}
                                </div>
                              </div>
                            );
                          })}
                        </div>
                      )}
                    </>
                  )}
                </div>
              ) : null}

              <div className={styles.chipInputBar}>
                <Input
                  type="text"
                  value={modelDraft}
                  disabled={disabled}
                  placeholder={governanceText(lang, 'modelsInputPlaceholder')}
                  aria-label={governanceText(lang, 'sectionModels')}
                  onChange={(e) => setModelDraft(e.target.value)}
                  onKeyDown={handleModelKeyDown}
                />
                <Button
                  type="button"
                  variant="secondary"
                  size="sm"
                  disabled={disabled || !modelDraft.trim()}
                  onClick={commitModelInput}
                >
                  {governanceText(lang, 'addTag')}
                </Button>
              </div>

              <label className={styles.checkboxRow}>
                <input
                  type="checkbox"
                  checked={modelAccess.denyReservedPrefixes}
                  disabled={disabled}
                  onChange={(e) =>
                    onModelAccessChange({ ...modelAccess, denyReservedPrefixes: e.target.checked })
                  }
                />
                <span>{governanceText(lang, 'denyReservedPrefixes')}</span>
              </label>

              {errors.modelAccess ? (
                <span className={styles.fieldError} role="alert">
                  {errors.modelAccess}
                </span>
              ) : null}
            </div>
          ) : null}
        </div>
      ) : null}

      {/* IP / CIDR access */}
      <div className={sectionClass(ipAccess.enabled)}>
        <div className={headerClass(ipAccess.enabled)}>
          <div className={styles.moduleHeaderLeading}>
            <span
              className={[
                styles.entityIconTile,
                styles.entityIconTileSm,
                ipAccess.enabled ? styles.iconTileInfo : styles.iconTileNeutral,
              ].join(' ')}
              aria-hidden="true"
            >
              <IconSlidersHorizontal size={14} />
            </span>
            <div className={styles.moduleHeaderText}>
              <span className={styles.moduleTitle}>{governanceText(lang, 'sectionIp')}</span>
              <span className={styles.moduleDesc}>{governanceText(lang, 'ipDesc')}</span>
            </div>
          </div>
          <ToggleSwitch
            checked={ipAccess.enabled}
            disabled={disabled}
            ariaLabel={governanceText(lang, 'sectionIp')}
            onChange={(checked) => onIpAccessChange({ ...ipAccess, enabled: checked })}
          />
        </div>

        {ipAccess.enabled ? (
          <div className={bodyClass}>
            <SegmentedTabs
              variant="joined"
              size="sm"
              responsiveFullWidth={false}
              ariaLabel={governanceText(lang, 'sectionIp')}
              items={modeOptions}
              activeTab={ipAccess.mode}
              onChange={(mode) => onIpAccessChange({ ...ipAccess, mode })}
            />
            <textarea
              className={styles.compactTextarea}
              value={ipAccess.rawText}
              disabled={disabled}
              placeholder={governanceText(lang, 'ipInputPlaceholder')}
              aria-label={governanceText(lang, 'sectionIp')}
              onChange={(e) => onIpAccessChange({ ...ipAccess, rawText: e.target.value })}
            />
            <span className={styles.fieldHint}>
              {governanceText(lang, 'ipEntryCount', { count: ipCount })}
            </span>
            {ipAccess.mode === 'allowlist' && ipCount === 0 ? (
              <DrawerNotice tone="warning" icon={<IconTriangleAlert size={15} />}>
                {governanceText(lang, 'emptyAllowlistWarning')}
              </DrawerNotice>
            ) : null}
            {errors.ipAccess ? (
              <span className={styles.fieldError} role="alert">
                {errors.ipAccess}
              </span>
            ) : null}
          </div>
        ) : null}
      </div>

      {/* Protocols & Endpoint Paths */}
      <div className={sectionClass(endpointAccess.enabled)}>
        <div className={headerClass(endpointAccess.enabled)}>
          <div className={styles.moduleHeaderLeading}>
            <span
              className={[
                styles.entityIconTile,
                styles.entityIconTileSm,
                endpointAccess.enabled
                  ? isFlat
                    ? styles.iconTileInfo
                    : styles.iconTileWarning
                  : styles.iconTileNeutral,
              ].join(' ')}
              aria-hidden="true"
            >
              <IconCode size={14} />
            </span>
            <div className={styles.moduleHeaderText}>
              <span className={styles.moduleTitle}>{governanceText(lang, 'sectionEndpoints')}</span>
              <span className={styles.moduleDesc}>{governanceText(lang, 'endpointsDesc')}</span>
            </div>
          </div>
          <ToggleSwitch
            checked={endpointAccess.enabled}
            disabled={disabled}
            ariaLabel={governanceText(lang, 'sectionEndpoints')}
            onChange={(checked) => onEndpointAccessChange({ ...endpointAccess, enabled: checked })}
          />
        </div>

        {endpointAccess.enabled ? (
          <div className={bodyClass}>
            <SegmentedTabs
              variant="joined"
              size="sm"
              responsiveFullWidth={false}
              ariaLabel={governanceText(lang, 'sectionEndpoints')}
              items={modeOptions}
              activeTab={endpointAccess.mode}
              onChange={(mode) => onEndpointAccessChange({ ...endpointAccess, mode })}
            />

            <div className={styles.fieldGroup}>
              <span className={styles.fieldLabel}>{governanceText(lang, 'protocolsLabel')}</span>
              <div className={styles.protocolGrid}>
                {VALID_ENDPOINT_PROTOCOLS.map((proto) => {
                  const selected = endpointAccess.protocols.includes(proto);
                  const labelKey = `proto_${proto}` as GovernanceTextKey;
                  return (
                    <button
                      key={proto}
                      type="button"
                      disabled={disabled}
                      aria-pressed={selected}
                      className={[styles.choiceChip, selected ? styles.choiceChipActive : '']
                        .filter(Boolean)
                        .join(' ')}
                      onClick={() => toggleProtocol(proto)}
                    >
                      {governanceText(lang, labelKey)}
                    </button>
                  );
                })}
              </div>
            </div>

            <div className={styles.fieldGroup}>
              <span className={styles.fieldLabel}>
                {governanceText(lang, 'endpointPathsLabel')}
              </span>
              <textarea
                className={styles.compactTextarea}
                value={endpointAccess.rawPaths}
                disabled={disabled}
                aria-label={governanceText(lang, 'endpointPathsLabel')}
                placeholder={governanceText(lang, 'endpointPathsPlaceholder')}
                onChange={(e) =>
                  onEndpointAccessChange({ ...endpointAccess, rawPaths: e.target.value })
                }
              />
            </div>

            {endpointAccess.mode === 'allowlist' &&
            endpointAccess.protocols.length === 0 &&
            splitLinesCaseSensitive(endpointAccess.rawPaths).length === 0 ? (
              <DrawerNotice tone="warning" icon={<IconTriangleAlert size={15} />}>
                {governanceText(lang, 'emptyAllowlistWarning')}
              </DrawerNotice>
            ) : null}

            <label className={styles.checkboxRow}>
              <input
                type="checkbox"
                checked={endpointAccess.denyUngovernedSpecialPaths}
                disabled={disabled}
                onChange={(e) =>
                  onEndpointAccessChange({
                    ...endpointAccess,
                    denyUngovernedSpecialPaths: e.target.checked,
                  })
                }
              />
              <span>{governanceText(lang, 'denyUngovernedSpecialPaths')}</span>
            </label>

            {errors.endpointAccess ? (
              <span className={styles.fieldError} role="alert">
                {errors.endpointAccess}
              </span>
            ) : null}
          </div>
        ) : null}
      </div>

      {/* Active Schedule Hours */}
      <div className={sectionClass(scheduleAccess.enabled)}>
        <div className={headerClass(scheduleAccess.enabled)}>
          <div className={styles.moduleHeaderLeading}>
            <span
              className={[
                styles.entityIconTile,
                styles.entityIconTileSm,
                scheduleAccess.enabled
                  ? isFlat
                    ? styles.iconTileInfo
                    : styles.iconTileWarning
                  : styles.iconTileNeutral,
              ].join(' ')}
              aria-hidden="true"
            >
              <IconClock size={14} />
            </span>
            <div className={styles.moduleHeaderText}>
              <span className={styles.moduleTitle}>{governanceText(lang, 'sectionSchedule')}</span>
              <span className={styles.moduleDesc}>{governanceText(lang, 'scheduleDesc')}</span>
            </div>
          </div>
          <ToggleSwitch
            checked={scheduleAccess.enabled}
            disabled={disabled}
            ariaLabel={governanceText(lang, 'sectionSchedule')}
            onChange={(checked) => onScheduleAccessChange({ ...scheduleAccess, enabled: checked })}
          />
        </div>

        {scheduleAccess.enabled ? (
          <div className={bodyClass}>
            <div className={styles.ruleGrid}>
              <div className={styles.fieldGroup}>
                <SegmentedTabs
                  variant="joined"
                  size="sm"
                  responsiveFullWidth={false}
                  ariaLabel={governanceText(lang, 'sectionSchedule')}
                  items={modeOptions}
                  activeTab={scheduleAccess.mode}
                  onChange={(mode) => onScheduleAccessChange({ ...scheduleAccess, mode })}
                />
              </div>
              <div className={styles.fieldGroup}>
                <span className={styles.fieldLabel}>
                  {governanceText(lang, 'scheduleTimezone')}
                </span>
                <Select
                  value={scheduleAccess.timezone}
                  options={tzOptions}
                  disabled={disabled}
                  ariaLabel={governanceText(lang, 'scheduleTimezone')}
                  onChange={(timezone) => onScheduleAccessChange({ ...scheduleAccess, timezone })}
                />
              </div>
            </div>

            <div className={styles.ruleList}>
              {scheduleAccess.windows.map((win) => {
                const startM = hhmmToMinutes(win.startTime, false);
                const endM = hhmmToMinutes(win.endTime, true);
                const overnight = startM !== null && endM !== null && startM > endM;
                return (
                  <div key={win.clientKey} className={styles.scheduleWindowCard}>
                    <div className={styles.weekdayRow}>
                      {DAY_KEYS.map(({ day, key }) => {
                        const active = win.days.includes(day);
                        return (
                          <button
                            key={day}
                            type="button"
                            disabled={disabled}
                            aria-pressed={active}
                            className={[styles.dayBtn, active ? styles.dayBtnActive : '']
                              .filter(Boolean)
                              .join(' ')}
                            onClick={() => toggleDay(win, day)}
                          >
                            {governanceText(lang, key)}
                          </button>
                        );
                      })}
                      <Button
                        type="button"
                        variant="ghost"
                        size="xs"
                        disabled={disabled}
                        onClick={() => updateScheduleWindow(win.clientKey, { days: [1, 2, 3, 4, 5] })}
                      >
                        {governanceText(lang, 'presetWorkdays')}
                      </Button>
                      <Button
                        type="button"
                        variant="ghost"
                        size="xs"
                        disabled={disabled}
                        onClick={() =>
                          updateScheduleWindow(win.clientKey, { days: [0, 1, 2, 3, 4, 5, 6] })
                        }
                      >
                        {governanceText(lang, 'presetEveryday')}
                      </Button>
                      <Button
                        type="button"
                        variant="ghost"
                        size="xs"
                        disabled={disabled}
                        onClick={() => updateScheduleWindow(win.clientKey, { days: [0, 6] })}
                      >
                        {governanceText(lang, 'presetWeekend')}
                      </Button>
                    </div>

                    <div className={styles.inlineInputRow}>
                      <input
                        type="time"
                        className={styles.timeInput}
                        value={win.startTime}
                        disabled={disabled}
                        aria-label={governanceText(lang, 'timeStart')}
                        onChange={(e) =>
                          updateScheduleWindow(win.clientKey, { startTime: e.target.value })
                        }
                      />
                      <span className={styles.mutedText}>~</span>
                      <input
                        type="time"
                        className={styles.timeInput}
                        value={win.endTime === '24:00' ? '23:59' : win.endTime}
                        disabled={disabled || win.endTime === '24:00'}
                        aria-label={governanceText(lang, 'timeEnd')}
                        onChange={(e) =>
                          updateScheduleWindow(win.clientKey, { endTime: e.target.value })
                        }
                      />
                      <label className={styles.checkboxRow}>
                        <input
                          type="checkbox"
                          checked={win.endTime === '24:00'}
                          disabled={disabled}
                          onChange={(e) =>
                            updateScheduleWindow(win.clientKey, {
                              endTime: e.target.checked ? '24:00' : '18:00',
                            })
                          }
                        />
                        <span>{governanceText(lang, 'scheduleEndOfDay')}</span>
                      </label>
                      {overnight ? (
                        <span className={[styles.statusPill, styles.toneInfo].join(' ')}>
                          {governanceText(lang, 'overnightBadge')}
                        </span>
                      ) : null}
                      {scheduleAccess.windows.length > 1 ? (
                        <Button
                          type="button"
                          variant="ghost"
                          size="xs"
                          iconOnly
                          disabled={disabled}
                          aria-label={governanceText(lang, 'removeRule')}
                          onClick={() =>
                            onScheduleAccessChange({
                              ...scheduleAccess,
                              windows: scheduleAccess.windows.filter(
                                (item) => item.clientKey !== win.clientKey
                              ),
                            })
                          }
                        >
                          <IconTrash2 size={14} />
                        </Button>
                      ) : null}
                    </div>
                  </div>
                );
              })}

              <div>
                <Button
                  type="button"
                  variant="secondary"
                  size="xs"
                  disabled={disabled || scheduleAccess.windows.length >= 16}
                  onClick={() =>
                    onScheduleAccessChange({
                      ...scheduleAccess,
                      windows: [
                        ...scheduleAccess.windows,
                        {
                          clientKey: nextClientKey('win'),
                          days: [1, 2, 3, 4, 5],
                          startTime: '09:00',
                          endTime: '18:00',
                        },
                      ],
                    })
                  }
                >
                  <IconPlus size={14} />
                  {governanceText(lang, 'addScheduleWindow')}
                </Button>
              </div>
            </div>

            {errors.scheduleAccess ? (
              <span className={styles.fieldError} role="alert">
                {errors.scheduleAccess}
              </span>
            ) : null}
          </div>
        ) : null}
      </div>
    </div>
  );
}
