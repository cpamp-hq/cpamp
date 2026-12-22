import { useId, useState, type ClipboardEvent, type KeyboardEvent } from 'react';
import { DrawerNotice } from '@/components/common/WorkspaceDrawer';
import { Button } from '@/components/ui/Button';
import { IconPlus, IconTrash2, IconX } from '@/components/ui/icons';
import { Input } from '@/components/ui/Input';
import { SegmentedTabs, type SegmentedTabItem } from '@/components/ui/SegmentedTabs';
import { Select, type SelectOption } from '@/components/ui/Select';
import { SelectionCheckbox } from '@/components/ui/SelectionCheckbox';
import { ToggleSwitch } from '@/components/ui/ToggleSwitch';
import { governanceText as g, governanceWeekdayKey } from '../../../i18n/governanceWorkspace';
import type {
  EndpointAccessView,
  IPAccessView,
  ModelAccessView,
  ScheduleAccessView,
  ScheduleWindowSpec,
} from '../../governanceApi';
import { formatProtocolDisplay } from '../governanceFormat';
import {
  COMMON_TIMEZONES,
  getBrowserValidTimezone,
  GOVERNANCE_PROTOCOL_OPTIONS,
  isValidCidrOrIp,
  MAX_ACCESS_ENTRIES,
  MAX_ENDPOINT_PATH_LENGTH,
  MAX_ENDPOINT_PATHS,
  MAX_ENDPOINT_PROTOCOLS,
} from '../governanceIntent';
import {
  formatScheduleMinute,
  isValidScheduleTimezone,
  MAX_SCHEDULE_END_MINUTE,
  MAX_SCHEDULE_START_MINUTE,
  MAX_SCHEDULE_WINDOWS,
  MIN_SCHEDULE_END_MINUTE,
  normalizeScheduleDays,
  parseScheduleTime,
} from '../governanceNumeric';
import styles from '../governance.module.scss';

export type AccessUiMode = 'none' | 'allowlist' | 'denylist';

export interface ScheduleWindowDraft {
  key: string;
  days: number[];
  startTime: string;
  endTime: string;
}

export interface AccessRulesDraft {
  modelMode: AccessUiMode;
  models: string[];
  denyReservedPrefixes: boolean;
  ipMode: AccessUiMode;
  cidrsText: string;
  endpointMode: AccessUiMode;
  protocols: string[];
  endpointsText: string;
  denyUngovernedSpecialPaths: boolean;
  scheduleMode: AccessUiMode;
  scheduleTimezone: string;
  scheduleCustomTimezone: boolean;
  scheduleWindows: ScheduleWindowDraft[];
}

const CUSTOM_TZ_VALUE = '__custom__';
const WEEKDAYS = [0, 1, 2, 3, 4, 5, 6] as const;
const CANONICAL_PROTOCOL_SET = new Set(GOVERNANCE_PROTOCOL_OPTIONS.map((opt) => opt.value));

let scheduleKeySequence = 0;

function nextScheduleWindowKey(): string {
  scheduleKeySequence += 1;
  return `sched-${Date.now()}-${scheduleKeySequence}`;
}

function splitLines(text: string): string[] {
  return text
    .split(/\r?\n/)
    .map((line) => line.trim())
    .filter((line) => line.length > 0);
}

function isValidEndpointPathPattern(ep: string): boolean {
  if (!ep || ep.trim() !== ep) return false;
  let byteLength = 0;
  for (const ch of ep) {
    const cp = ch.codePointAt(0);
    if (cp === undefined || (cp >= 0xd800 && cp <= 0xdfff)) return false;
    if (cp <= 0x1f || (cp >= 0x7f && cp <= 0x9f)) return false;
    if (cp <= 0x7f) byteLength += 1;
    else if (cp <= 0x7ff) byteLength += 2;
    else if (cp <= 0xffff) byteLength += 3;
    else byteLength += 4;
    if (byteLength > MAX_ENDPOINT_PATH_LENGTH) return false;
  }
  if (!ep.startsWith('/')) return false;
  if (/[?#\\]/.test(ep) || ep.includes('//')) return false;
  const lower = ep.toLowerCase();
  if (lower.includes('%2f') || lower.includes('%5c') || lower.includes('%00')) return false;
  if (ep.length > 1 && ep.endsWith('/')) return false;
  if (ep.includes('*')) {
    if (!ep.endsWith('/*') || ep.indexOf('*') !== ep.length - 1) return false;
    const base = ep.slice(0, -2);
    if (!base || base === '/' || (base.length > 1 && base.endsWith('/'))) return false;
  }
  for (const seg of ep.slice(1).split('/')) {
    if (seg === '.' || seg === '..') return false;
  }
  return true;
}

function parseModelTokens(raw: string): string[] {
  return raw
    .split(/[\r\n,]+/)
    .map((token) => token.trim())
    .filter((token) => token.length > 0);
}

function mergeUniqueModels(existing: string[], incoming: string[]): string[] {
  const seen = new Set(existing.map((item) => item.toLowerCase()));
  const next = [...existing];
  for (const token of incoming) {
    const folded = token.toLowerCase();
    if (!seen.has(folded)) {
      seen.add(folded);
      next.push(token);
    }
  }
  return next;
}

function defaultScheduleWindow(): ScheduleWindowDraft {
  return {
    key: nextScheduleWindowKey(),
    days: [1, 2, 3, 4, 5],
    startTime: '09:00',
    endTime: '18:00',
  };
}

export function accessViewsToDraft(views: {
  modelAccess?: ModelAccessView;
  ipAccess?: IPAccessView;
  endpointAccess?: EndpointAccessView;
  scheduleAccess?: ScheduleAccessView;
}): AccessRulesDraft {
  const tz = views.scheduleAccess?.timezone ?? getBrowserValidTimezone();
  const scheduleCustomTimezone = !COMMON_TIMEZONES.includes(tz);

  return {
    modelMode: views.modelAccess?.mode ?? 'none',
    models: views.modelAccess ? [...views.modelAccess.models] : [],
    denyReservedPrefixes: views.modelAccess?.denyReservedPrefixes ?? false,
    ipMode: views.ipAccess?.mode ?? 'none',
    cidrsText: views.ipAccess ? views.ipAccess.cidrs.join('\n') : '',
    endpointMode: views.endpointAccess?.mode ?? 'none',
    protocols: views.endpointAccess?.protocols ? [...views.endpointAccess.protocols] : [],
    endpointsText: views.endpointAccess?.endpoints ? views.endpointAccess.endpoints.join('\n') : '',
    denyUngovernedSpecialPaths: views.endpointAccess?.denyUngovernedSpecialPaths ?? false,
    scheduleMode: views.scheduleAccess?.mode ?? 'none',
    scheduleTimezone: tz,
    scheduleCustomTimezone,
    scheduleWindows:
      views.scheduleAccess && views.scheduleAccess.windows.length > 0
        ? views.scheduleAccess.windows.map((window) => ({
            key: nextScheduleWindowKey(),
            days: normalizeScheduleDays(window.days),
            startTime: formatScheduleMinute(window.startMinute),
            endTime: formatScheduleMinute(window.endMinute),
          }))
        : [defaultScheduleWindow()],
  };
}

export function countConfiguredAccessRules(
  draft: AccessRulesDraft,
  includeModel: boolean
): number {
  let count = 0;
  if (includeModel && draft.modelMode !== 'none') count += 1;
  if (draft.ipMode !== 'none') count += 1;
  if (draft.endpointMode !== 'none') count += 1;
  if (draft.scheduleMode !== 'none') count += 1;
  return count;
}

export function validateAndBuildAccessRules(
  draft: AccessRulesDraft,
  opts: { includeModel: boolean; scope: 'policy' | 'global' },
  lang: string
): {
  modelAccess?: ModelAccessView;
  ipAccess?: IPAccessView;
  endpointAccess?: EndpointAccessView;
  scheduleAccess?: ScheduleAccessView;
  errors: Record<string, string>;
  firstError?: string;
} {
  const errors: Record<string, string> = {};
  let firstError: string | undefined;

  const setError = (key: string, message: string) => {
    errors[key] = message;
    if (!firstError) firstError = message;
  };

  let modelAccess: ModelAccessView | undefined;
  if (opts.includeModel && draft.modelMode !== 'none') {
    const models = draft.models.map((item) => item.trim()).filter(Boolean);
    if (models.length > MAX_ACCESS_ENTRIES) {
      setError(
        'modelAccess',
        g(lang, 'errorInvalidRequest', { detail: `max ${MAX_ACCESS_ENTRIES} models` })
      );
    } else {
      const seen = new Set<string>();
      const duplicate = models.find((item) => {
        const folded = item.toLowerCase();
        if (seen.has(folded)) return true;
        seen.add(folded);
        return false;
      });
      if (duplicate) {
        setError(
          'modelAccess',
          g(lang, 'errorInvalidRequest', { detail: `${g(lang, 'modelAccessModels')}: ${duplicate}` })
        );
      } else {
        modelAccess = {
          mode: draft.modelMode,
          models,
          denyReservedPrefixes: draft.denyReservedPrefixes,
        };
      }
    }
  }

  let ipAccess: IPAccessView | undefined;
  if (draft.ipMode !== 'none') {
    const cidrs = splitLines(draft.cidrsText);
    if (cidrs.length > MAX_ACCESS_ENTRIES) {
      setError(
        'ipAccess',
        g(lang, 'errorInvalidRequest', { detail: `max ${MAX_ACCESS_ENTRIES} CIDR entries` })
      );
    } else if (draft.ipMode === 'denylist' && cidrs.length === 0) {
      setError('ipAccess', `${g(lang, 'ipAccessCidrs')} — ${g(lang, 'errorInvalidRequestGeneric')}`);
    } else {
      const invalidCidr = cidrs.find((entry) => !isValidCidrOrIp(entry));
      if (invalidCidr) {
        setError('ipAccess', g(lang, 'invalidCidrDetail', { value: invalidCidr }));
      } else {
        ipAccess = { mode: draft.ipMode, cidrs };
      }
    }
  }

  let endpointAccess: EndpointAccessView | undefined;
  if (draft.endpointMode !== 'none') {
    const protocols = draft.protocols;
    const endpoints = splitLines(draft.endpointsText);
    let invalid = false;

    if (protocols.length > MAX_ENDPOINT_PROTOCOLS) {
      setError(
        'endpointProtocols',
        g(lang, 'errorInvalidRequest', { detail: `max ${MAX_ENDPOINT_PROTOCOLS} protocols` })
      );
      invalid = true;
    } else if (protocols.some((p) => !CANONICAL_PROTOCOL_SET.has(p))) {
      setError(
        'endpointProtocols',
        `${g(lang, 'endpointAccessProtocols')} — ${g(lang, 'errorInvalidRequestGeneric')}`
      );
      invalid = true;
    }

    if (endpoints.length > MAX_ENDPOINT_PATHS) {
      setError(
        'endpointPaths',
        g(lang, 'errorInvalidRequest', { detail: `max ${MAX_ENDPOINT_PATHS} paths` })
      );
      invalid = true;
    } else {
      const badPath = endpoints.find((path) => !isValidEndpointPathPattern(path));
      if (badPath) {
        setError(
          'endpointPaths',
          g(lang, 'errorInvalidRequest', { detail: badPath })
        );
        invalid = true;
      }
    }

    if (
      !invalid &&
      draft.endpointMode === 'denylist' &&
      protocols.length === 0 &&
      endpoints.length === 0 &&
      !draft.denyUngovernedSpecialPaths
    ) {
      setError(
        'endpointPaths',
        `${g(lang, 'endpointAccessDenyUngoverned')} — ${g(lang, 'errorInvalidRequestGeneric')}`
      );
      invalid = true;
    }

    if (!invalid) {
      endpointAccess = {
        mode: draft.endpointMode,
        ...(protocols.length > 0 ? { protocols: [...protocols] } : {}),
        ...(endpoints.length > 0 ? { endpoints } : {}),
        ...(draft.denyUngovernedSpecialPaths ? { denyUngovernedSpecialPaths: true } : {}),
      };
    }
  }

  let scheduleAccess: ScheduleAccessView | undefined;
  if (draft.scheduleMode !== 'none') {
    const timezone = draft.scheduleTimezone.trim();
    let invalid = false;

    if (!isValidScheduleTimezone(timezone)) {
      setError('scheduleTimezone', g(lang, 'scheduleAccessTimezoneError'));
      invalid = true;
    }

    if (
      draft.scheduleWindows.length === 0 ||
      draft.scheduleWindows.length > MAX_SCHEDULE_WINDOWS
    ) {
      setError(
        'scheduleWindows',
        g(lang, 'scheduleAccessWindowsCountError', { max: MAX_SCHEDULE_WINDOWS })
      );
      invalid = true;
    }

    const builtWindows: ScheduleWindowSpec[] = [];
    draft.scheduleWindows.forEach((window, index) => {
      const windowLabel = g(lang, 'scheduleAccessWindowLabel', { index: index + 1 });
      const days = normalizeScheduleDays(window.days);
      if (days.length === 0) {
        setError(
          `scheduleWindow:${window.key}:days`,
          g(lang, 'scheduleAccessWindowDaysError', { window: windowLabel })
        );
        invalid = true;
      }
      const start = parseScheduleTime(window.startTime, {
        min: 0,
        max: MAX_SCHEDULE_START_MINUTE,
      });
      const end = parseScheduleTime(window.endTime, {
        min: MIN_SCHEDULE_END_MINUTE,
        max: MAX_SCHEDULE_END_MINUTE,
      });
      if (start === null || end === null || start === end) {
        setError(
          `scheduleWindow:${window.key}:time`,
          g(lang, 'scheduleAccessWindowTimeError', { window: windowLabel })
        );
        invalid = true;
      }
      if (days.length > 0 && start !== null && end !== null && start !== end) {
        builtWindows.push({ days, startMinute: start, endMinute: end });
      }
    });

    if (!invalid && builtWindows.length > 0) {
      scheduleAccess = {
        mode: draft.scheduleMode,
        timezone,
        windows: builtWindows,
      };
    }
  }

  return { modelAccess, ipAccess, endpointAccess, scheduleAccess, errors, firstError };
}

export function AccessRulesEditor({
  draft,
  onChange,
  includeModel,
  scope,
  disabled = false,
  lang,
  errors,
  testIdPrefix,
  resetKey,
}: {
  draft: AccessRulesDraft;
  onChange: (next: AccessRulesDraft) => void;
  includeModel: boolean;
  scope: 'policy' | 'global';
  disabled?: boolean;
  lang: string;
  errors?: Record<string, string>;
  testIdPrefix?: string;
  resetKey?: string;
}) {
  const [modelInputState, setModelInputState] = useState<{
    key: string | undefined;
    value: string;
  }>({ key: resetKey, value: '' });
  const modelInput =
    draft.modelMode === 'none' || modelInputState.key !== resetKey
      ? ''
      : modelInputState.value;
  const setModelInput = (value: string) => {
    setModelInputState({ key: resetKey, value });
  };
  const idBase = useId();
  const modeItems: ReadonlyArray<SegmentedTabItem<AccessUiMode>> = [
    { id: 'none', label: g(lang, 'uxAccessModeNone') },
    { id: 'allowlist', label: g(lang, 'uxAccessModeAllow') },
    { id: 'denylist', label: g(lang, 'uxAccessModeDeny') },
  ];

  const timezoneOptions: SelectOption[] = [
    ...COMMON_TIMEZONES.map((tz) => ({
      value: tz,
      label: tz === 'UTC' ? g(lang, 'uxTimezoneCommonUtc') : tz,
    })),
    { value: CUSTOM_TZ_VALUE, label: g(lang, 'uxTimezoneCustomOption') },
  ];

  const commitModelTokens = (raw: string) => {
    const tokens = parseModelTokens(raw);
    if (tokens.length === 0) return;
    onChange({ ...draft, models: mergeUniqueModels(draft.models, tokens) });
    setModelInput('');
  };

  const handleModelKeyDown = (event: KeyboardEvent<HTMLInputElement>) => {
    if (event.key === 'Enter' || event.key === ',') {
      if (modelInput.trim()) {
        event.preventDefault();
        commitModelTokens(modelInput);
      }
    }
  };

  const handleModelPaste = (event: ClipboardEvent<HTMLInputElement>) => {
    const pasted = event.clipboardData.getData('text');
    if (pasted.includes('\n') || pasted.includes(',')) {
      event.preventDefault();
      commitModelTokens(`${modelInput}\n${pasted}`);
    }
  };

  const toggleProtocol = (protocol: string, checked: boolean) => {
    const next = checked
      ? draft.protocols.includes(protocol)
        ? draft.protocols
        : [...draft.protocols, protocol]
      : draft.protocols.filter((item) => item !== protocol);
    onChange({ ...draft, protocols: next });
  };

  const updateWindow = (key: string, patch: Partial<ScheduleWindowDraft>) => {
    onChange({
      ...draft,
      scheduleWindows: draft.scheduleWindows.map((win) =>
        win.key === key ? { ...win, ...patch } : win
      ),
    });
  };

  const toggleWindowDay = (win: ScheduleWindowDraft, day: number, checked: boolean) => {
    const nextDays = checked
      ? normalizeScheduleDays([...win.days, day])
      : win.days.filter((item) => item !== day);
    updateWindow(win.key, { days: nextDays });
  };

  const idPrefix = testIdPrefix ?? `access-${scope}`;
  const scheduleTzId = `${idBase}-schedule-timezone`;
  const cidrsHintId = `${idPrefix}-cidrs-hint`;
  const cidrsErrorId = `${idPrefix}-cidrs-error`;
  const cidrsDescribedBy = [errors?.ipAccess ? cidrsErrorId : undefined, cidrsHintId]
    .filter(Boolean)
    .join(' ');
  const endpointsHintId = `${idPrefix}-endpoints-hint`;
  const endpointsErrorId = `${idPrefix}-endpoints-error`;
  const endpointsDescribedBy = [
    errors?.endpointPaths ? endpointsErrorId : undefined,
    endpointsHintId,
  ]
    .filter(Boolean)
    .join(' ');

  return (
    <div className={styles.accessStack} data-testid={idPrefix}>
      {includeModel ? (
        <div className={styles.accessSection} data-testid={`${idPrefix}-model`}>
          <div className={styles.accessSectionHeader}>
            <span className={styles.accessSectionTitle}>{g(lang, 'policyDetailModelAccess')}</span>
            <SegmentedTabs<AccessUiMode>
              variant="joined"
              size="sm"
              roleMode="group"
              responsiveFullWidth={false}
              ariaLabel={g(lang, 'modelAccessMode')}
              activeTab={draft.modelMode}
              disabled={disabled}
              items={modeItems}
              onChange={(mode) => {
                if (mode === 'none') setModelInput('');
                onChange({ ...draft, modelMode: mode });
              }}
            />
          </div>

          {draft.modelMode !== 'none' ? (
            <>
              {draft.modelMode === 'allowlist' && draft.models.length === 0 ? (
                <DrawerNotice tone="warning" testId={`${idPrefix}-model-empty-warning`}>
                  {g(lang, 'uxEmptyModelAllowlistWarning')}
                </DrawerNotice>
              ) : null}

              <div className="form-group">
                <div className={styles.inlineUnitGroup}>
                  <Input
                    type="text"
                    label={g(lang, 'modelAccessModels')}
                    placeholder="gpt-4o, claude-3-5-sonnet"
                    value={modelInput}
                    disabled={disabled}
                    onChange={(event) => setModelInput(event.target.value)}
                    onKeyDown={handleModelKeyDown}
                    onPaste={handleModelPaste}
                    onBlur={() => {
                      if (modelInput.trim()) {
                        commitModelTokens(modelInput);
                      }
                    }}
                    data-testid={`${idPrefix}-model-input`}
                  />
                  <div className="form-group">
                    <span className={styles.fieldLabelRow}>&nbsp;</span>
                    <Button
                      type="button"
                      variant="secondary"
                      size="sm"
                      iconOnly
                      aria-label={g(lang, 'modelAccessModels')}
                      disabled={disabled || !modelInput.trim()}
                      onClick={() => commitModelTokens(modelInput)}
                    >
                      <IconPlus size={14} />
                    </Button>
                  </div>
                </div>
                <div className={styles.fieldHint}>{g(lang, 'modelAccessModelsHelp')}</div>
              </div>

              {draft.models.length > 0 ? (
                <div className={styles.accessChipList}>
                  {draft.models.map((model) => (
                    <span key={model} className={styles.accessChip}>
                      <span>{model}</span>
                      <button
                        type="button"
                        className={styles.accessChipRemove}
                        disabled={disabled}
                        aria-label={`${g(lang, 'removeRule')} ${model}`}
                        onClick={() =>
                          onChange({
                            ...draft,
                            models: draft.models.filter((item) => item !== model),
                          })
                        }
                      >
                        <IconX size={12} />
                      </button>
                    </span>
                  ))}
                </div>
              ) : null}

              <ToggleSwitch
                size="sm"
                checked={draft.denyReservedPrefixes}
                disabled={disabled}
                label={g(lang, 'modelAccessDenyReserved')}
                onChange={(checked) => onChange({ ...draft, denyReservedPrefixes: checked })}
              />
              {errors?.modelAccess ? (
                <div className={styles.fieldError}>{errors.modelAccess}</div>
              ) : null}
            </>
          ) : null}
        </div>
      ) : null}

      <div className={styles.accessSection} data-testid={`${idPrefix}-ip`}>
        <div className={styles.accessSectionHeader}>
          <span className={styles.accessSectionTitle}>{g(lang, 'policyDetailIpAccess')}</span>
          <SegmentedTabs<AccessUiMode>
            variant="joined"
            size="sm"
            roleMode="group"
            responsiveFullWidth={false}
            ariaLabel={g(lang, 'ipAccessMode')}
            activeTab={draft.ipMode}
            disabled={disabled}
            items={modeItems}
            onChange={(mode) => onChange({ ...draft, ipMode: mode })}
          />
        </div>

        {draft.ipMode !== 'none' ? (
          <>
            {draft.ipMode === 'allowlist' && splitLines(draft.cidrsText).length === 0 ? (
              <DrawerNotice tone="warning" testId={`${idPrefix}-ip-empty-warning`}>
                {g(lang, 'uxEmptyIpAllowlistWarning')}
              </DrawerNotice>
            ) : null}
            <div className="form-group">
              <label htmlFor={`${idPrefix}-cidrs`}>{g(lang, 'ipAccessCidrs')}</label>
              <textarea
                id={`${idPrefix}-cidrs`}
                className={`input ${styles.textarea}`}
                value={draft.cidrsText}
                disabled={disabled}
                placeholder="10.0.0.0/8"
                aria-invalid={Boolean(errors?.ipAccess)}
                aria-describedby={cidrsDescribedBy}
                onChange={(event) => onChange({ ...draft, cidrsText: event.target.value })}
                data-testid={`${idPrefix}-cidrs`}
              />
              <div id={cidrsHintId} className={styles.fieldHint}>
                {g(lang, 'ipAccessCidrsHelp')}
              </div>
              {errors?.ipAccess ? (
                <div id={cidrsErrorId} className={styles.fieldError}>
                  {errors.ipAccess}
                </div>
              ) : null}
            </div>
          </>
        ) : null}
      </div>

      <div className={styles.accessSection} data-testid={`${idPrefix}-endpoint`}>
        <div className={styles.accessSectionHeader}>
          <span className={styles.accessSectionTitle}>{g(lang, 'policyDetailEndpointAccess')}</span>
          <SegmentedTabs<AccessUiMode>
            variant="joined"
            size="sm"
            roleMode="group"
            responsiveFullWidth={false}
            ariaLabel={g(lang, 'endpointAccessMode')}
            activeTab={draft.endpointMode}
            disabled={disabled}
            items={modeItems}
            onChange={(mode) => onChange({ ...draft, endpointMode: mode })}
          />
        </div>

        {draft.endpointMode !== 'none' ? (
          <>
            {draft.endpointMode === 'allowlist' &&
            draft.protocols.length === 0 &&
            splitLines(draft.endpointsText).length === 0 ? (
              <DrawerNotice tone="warning" testId={`${idPrefix}-endpoint-empty-warning`}>
                {g(lang, 'uxEmptyEndpointAllowlistWarning')}
              </DrawerNotice>
            ) : null}
            <div className="form-group">
              <span className={styles.fieldLabelRow}>{g(lang, 'endpointAccessProtocols')}</span>
              <div className={styles.accessCheckboxGrid}>
                {GOVERNANCE_PROTOCOL_OPTIONS.map((option) => (
                  <SelectionCheckbox
                    key={option.value}
                    checked={draft.protocols.includes(option.value)}
                    disabled={disabled}
                    label={formatProtocolDisplay(option.value, lang)}
                    onChange={(checked) => toggleProtocol(option.value, checked)}
                  />
                ))}
              </div>
              <div className={styles.fieldHint}>{g(lang, 'endpointAccessProtocolsHelp')}</div>
              {errors?.endpointProtocols ? (
                <div className={styles.fieldError}>{errors.endpointProtocols}</div>
              ) : null}
            </div>

            <div className="form-group">
              <label htmlFor={`${idPrefix}-endpoints`}>{g(lang, 'endpointAccessEndpoints')}</label>
              <textarea
                id={`${idPrefix}-endpoints`}
                className={`input ${styles.textarea}`}
                value={draft.endpointsText}
                disabled={disabled}
                placeholder="/v1/chat/completions"
                aria-invalid={Boolean(errors?.endpointPaths)}
                aria-describedby={endpointsDescribedBy}
                onChange={(event) => onChange({ ...draft, endpointsText: event.target.value })}
                data-testid={`${idPrefix}-endpoints`}
              />
              <div id={endpointsHintId} className={styles.fieldHint}>
                {g(lang, 'endpointAccessEndpointsHelp')}
              </div>
              {errors?.endpointPaths ? (
                <div id={endpointsErrorId} className={styles.fieldError}>
                  {errors.endpointPaths}
                </div>
              ) : null}
            </div>

            <ToggleSwitch
              size="sm"
              checked={draft.denyUngovernedSpecialPaths}
              disabled={disabled}
              label={g(lang, 'endpointAccessDenyUngoverned')}
              onChange={(checked) => onChange({ ...draft, denyUngovernedSpecialPaths: checked })}
            />
          </>
        ) : null}
      </div>

      <div className={styles.accessSection} data-testid={`${idPrefix}-schedule`}>
        <div className={styles.accessSectionHeader}>
          <span className={styles.accessSectionTitle}>{g(lang, 'policyDetailScheduleAccess')}</span>
          <SegmentedTabs<AccessUiMode>
            variant="joined"
            size="sm"
            roleMode="group"
            responsiveFullWidth={false}
            ariaLabel={g(lang, 'scheduleAccessMode')}
            activeTab={draft.scheduleMode}
            disabled={disabled}
            items={modeItems}
            onChange={(mode) => {
              const nextWindows =
                mode !== 'none' && draft.scheduleWindows.length === 0
                  ? [defaultScheduleWindow()]
                  : draft.scheduleWindows;
              onChange({ ...draft, scheduleMode: mode, scheduleWindows: nextWindows });
            }}
          />
        </div>

        {draft.scheduleMode !== 'none' ? (
          <>
            <div className="form-group">
              <label htmlFor={scheduleTzId} className={styles.fieldLabelRow}>
                {g(lang, 'scheduleAccessTimezone')}
              </label>
              <Select
                id={scheduleTzId}
                size="sm"
                value={draft.scheduleCustomTimezone ? CUSTOM_TZ_VALUE : draft.scheduleTimezone}
                options={timezoneOptions}
                disabled={disabled}
                ariaLabel={g(lang, 'scheduleAccessTimezone')}
                onChange={(value) => {
                  if (value === CUSTOM_TZ_VALUE) {
                    onChange({ ...draft, scheduleCustomTimezone: true });
                  } else {
                    onChange({
                      ...draft,
                      scheduleCustomTimezone: false,
                      scheduleTimezone: value,
                    });
                  }
                }}
              />
              {draft.scheduleCustomTimezone ? (
                <Input
                  type="text"
                  placeholder={g(lang, 'scheduleAccessTimezonePlaceholder')}
                  value={draft.scheduleTimezone}
                  disabled={disabled}
                  onChange={(event) =>
                    onChange({ ...draft, scheduleTimezone: event.target.value })
                  }
                  data-testid={`${idPrefix}-schedule-tz-custom`}
                />
              ) : null}
              <div className={styles.fieldHint}>{g(lang, 'scheduleAccessTimezoneHelp')}</div>
              {errors?.scheduleTimezone ? (
                <div className={styles.fieldError}>{errors.scheduleTimezone}</div>
              ) : null}
            </div>

            {errors?.scheduleWindows ? (
              <div className={styles.fieldError}>{errors.scheduleWindows}</div>
            ) : null}

            <div className={styles.ruleList}>
              {draft.scheduleWindows.map((win, index) => {
                const startMin = parseScheduleTime(win.startTime, {
                  min: 0,
                  max: MAX_SCHEDULE_START_MINUTE,
                });
                const endMin = parseScheduleTime(win.endTime, {
                  min: MIN_SCHEDULE_END_MINUTE,
                  max: MAX_SCHEDULE_END_MINUTE,
                });
                const isCrossMidnight = startMin !== null && endMin !== null && startMin > endMin;

                return (
                  <div key={win.key} className={styles.scheduleWindowItem}>
                    <div className={styles.accessSectionHeader}>
                      <span className={styles.ruleItemTitle}>
                        <span>{g(lang, 'scheduleAccessWindowLabel', { index: index + 1 })}</span>
                        {isCrossMidnight ? (
                          <span className={styles.tagChip}>
                            {g(lang, 'scheduleAccessCrossMidnightBadge')}
                          </span>
                        ) : null}
                      </span>
                      <Button
                        type="button"
                        variant="ghost"
                        size="xs"
                        disabled={disabled || draft.scheduleWindows.length <= 1}
                        aria-label={g(lang, 'scheduleAccessRemoveWindow')}
                        onClick={() =>
                          onChange({
                            ...draft,
                            scheduleWindows: draft.scheduleWindows.filter(
                              (item) => item.key !== win.key
                            ),
                          })
                        }
                      >
                        <IconTrash2 size={14} />
                      </Button>
                    </div>

                    <div className={styles.scheduleDaysRow}>
                      {WEEKDAYS.map((day) => (
                        <SelectionCheckbox
                          key={day}
                          checked={win.days.includes(day)}
                          disabled={disabled}
                          label={g(lang, governanceWeekdayKey(day))}
                          onChange={(checked) => toggleWindowDay(win, day, checked)}
                        />
                      ))}
                    </div>
                    {errors?.[`scheduleWindow:${win.key}:days`] ? (
                      <div className={styles.fieldError}>
                        {errors[`scheduleWindow:${win.key}:days`]}
                      </div>
                    ) : null}

                    <div className={styles.ruleItemGrid}>
                      <Input
                        type="text"
                        inputMode="numeric"
                        label={g(lang, 'scheduleAccessStartTime')}
                        placeholder="09:00"
                        value={win.startTime}
                        disabled={disabled}
                        onChange={(event) =>
                          updateWindow(win.key, { startTime: event.target.value })
                        }
                      />
                      <Input
                        type="text"
                        inputMode="numeric"
                        label={g(lang, 'scheduleAccessEndTime')}
                        placeholder="24:00"
                        value={win.endTime}
                        disabled={disabled}
                        onChange={(event) => updateWindow(win.key, { endTime: event.target.value })}
                      />
                    </div>
                    {errors?.[`scheduleWindow:${win.key}:time`] ? (
                      <div className={styles.fieldError}>
                        {errors[`scheduleWindow:${win.key}:time`]}
                      </div>
                    ) : null}
                  </div>
                );
              })}
            </div>

            <div className={styles.fieldHint}>{g(lang, 'scheduleAccessCrossMidnightHint')}</div>
            <div>
              <Button
                type="button"
                variant="secondary"
                size="sm"
                disabled={disabled || draft.scheduleWindows.length >= MAX_SCHEDULE_WINDOWS}
                onClick={() =>
                  onChange({
                    ...draft,
                    scheduleWindows: [...draft.scheduleWindows, defaultScheduleWindow()],
                  })
                }
              >
                <span className={styles.inlineActions}>
                  <IconPlus size={14} />
                  <span>{g(lang, 'scheduleAccessAddWindow')}</span>
                </span>
              </Button>
            </div>
          </>
        ) : null}
      </div>
    </div>
  );
}
