import { useState, type KeyboardEvent } from 'react';
import { Button } from '@/components/ui/Button';
import { Input } from '@/components/ui/Input';
import { SegmentedTabs } from '@/components/ui/SegmentedTabs';
import { Select, type SelectOption } from '@/components/ui/Select';
import { DrawerNotice } from '@/components/common/WorkspaceDrawer';
import { ToggleSwitch } from '@/components/ui/ToggleSwitch';
import { IconPlus, IconTrash2, IconTriangleAlert, IconX } from '@/components/ui/icons';
import { governanceText, type GovernanceTextKey } from '@/i18n/governanceWorkspace';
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
  modelAccess?: ModelAccessDraft;
  onModelAccessChange?: (next: ModelAccessDraft) => void;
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
  modelAccess,
  onModelAccessChange,
  ipAccess,
  onIpAccessChange,
  endpointAccess,
  onEndpointAccessChange,
  scheduleAccess,
  onScheduleAccessChange,
  errors = {},
  disabled = false,
}: AccessFieldsProps) {
  const [modelDraft, setModelDraft] = useState('');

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
    <div className={styles.ruleList}>
      {/* Model access (policy only) */}
      {modelAccess && onModelAccessChange ? (
        <div className={styles.moduleCard}>
          <div
            className={[styles.moduleHeader, modelAccess.enabled ? styles.moduleHeaderActive : '']
              .filter(Boolean)
              .join(' ')}
          >
            <div className={styles.moduleHeaderText}>
              <div className={styles.moduleTitleRow}>
                <span className={styles.moduleTitle}>{governanceText(lang, 'sectionModels')}</span>
              </div>
              <span className={styles.moduleDesc}>{governanceText(lang, 'modelsDesc')}</span>
            </div>
            <ToggleSwitch
              checked={modelAccess.enabled}
              disabled={disabled}
              ariaLabel={governanceText(lang, 'sectionModels')}
              onChange={(checked) => onModelAccessChange({ ...modelAccess, enabled: checked })}
            />
          </div>

          {modelAccess.enabled ? (
            <div className={styles.moduleBody}>
              <SegmentedTabs
                variant="joined"
                size="sm"
                responsiveFullWidth={false}
                ariaLabel={governanceText(lang, 'sectionModels')}
                items={modeOptions}
                activeTab={modelAccess.mode}
                onChange={(mode) => onModelAccessChange({ ...modelAccess, mode })}
              />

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
                {modelAccess.models.length > 0 ? (
                  <Button
                    type="button"
                    variant="ghost"
                    size="sm"
                    disabled={disabled}
                    onClick={() => onModelAccessChange({ ...modelAccess, models: [] })}
                  >
                    {governanceText(lang, 'clearAll')}
                  </Button>
                ) : null}
              </div>

              {modelAccess.models.length > 0 ? (
                <div className={styles.tagList}>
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
      <div className={styles.moduleCard}>
        <div
          className={[styles.moduleHeader, ipAccess.enabled ? styles.moduleHeaderActive : '']
            .filter(Boolean)
            .join(' ')}
        >
          <div className={styles.moduleHeaderText}>
            <span className={styles.moduleTitle}>{governanceText(lang, 'sectionIp')}</span>
            <span className={styles.moduleDesc}>{governanceText(lang, 'ipDesc')}</span>
          </div>
          <ToggleSwitch
            checked={ipAccess.enabled}
            disabled={disabled}
            ariaLabel={governanceText(lang, 'sectionIp')}
            onChange={(checked) => onIpAccessChange({ ...ipAccess, enabled: checked })}
          />
        </div>

        {ipAccess.enabled ? (
          <div className={styles.moduleBody}>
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
      <div className={styles.moduleCard}>
        <div
          className={[styles.moduleHeader, endpointAccess.enabled ? styles.moduleHeaderActive : '']
            .filter(Boolean)
            .join(' ')}
        >
          <div className={styles.moduleHeaderText}>
            <span className={styles.moduleTitle}>{governanceText(lang, 'sectionEndpoints')}</span>
            <span className={styles.moduleDesc}>{governanceText(lang, 'endpointsDesc')}</span>
          </div>
          <ToggleSwitch
            checked={endpointAccess.enabled}
            disabled={disabled}
            ariaLabel={governanceText(lang, 'sectionEndpoints')}
            onChange={(checked) => onEndpointAccessChange({ ...endpointAccess, enabled: checked })}
          />
        </div>

        {endpointAccess.enabled ? (
          <div className={styles.moduleBody}>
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
      <div className={styles.moduleCard}>
        <div
          className={[styles.moduleHeader, scheduleAccess.enabled ? styles.moduleHeaderActive : '']
            .filter(Boolean)
            .join(' ')}
        >
          <div className={styles.moduleHeaderText}>
            <span className={styles.moduleTitle}>{governanceText(lang, 'sectionSchedule')}</span>
            <span className={styles.moduleDesc}>{governanceText(lang, 'scheduleDesc')}</span>
          </div>
          <ToggleSwitch
            checked={scheduleAccess.enabled}
            disabled={disabled}
            ariaLabel={governanceText(lang, 'sectionSchedule')}
            onChange={(checked) => onScheduleAccessChange({ ...scheduleAccess, enabled: checked })}
          />
        </div>

        {scheduleAccess.enabled ? (
          <div className={styles.moduleBody}>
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
