import { useId } from 'react';
import { Button } from '@/components/ui/Button';
import { IconPlus, IconTrash2 } from '@/components/ui/icons';
import { InfoTooltip } from '@/components/ui/InfoTooltip';
import { Input } from '@/components/ui/Input';
import { SegmentedTabs } from '@/components/ui/SegmentedTabs';
import { Select, type SelectOption } from '@/components/ui/Select';
import { governanceText as g } from '../../../i18n/governanceWorkspace';
import type {
  GovernanceMetric,
  GovernanceWindowKind,
  QuotaRuleView,
  QuotaWindowSpec,
} from '../../governanceApi';
import {
  formatLocalDateTimeInput,
  formatMicroUsd,
  parseAnchorAtMs,
} from '../governanceFormat';
import {
  allowedIntentModes,
  COMMON_TIMEZONES,
  durationMsToHuman,
  formatQuotaRuleSentence,
  getBrowserValidTimezone,
  humanDurationToMs,
  intentModeToRuleFields,
  MAX_CALENDAR_MONTHS,
  MAX_HARD_ROLLING_REQUEST_LIMIT,
  MAX_RULES_PER_CONTAINER,
  microUsdToInputString,
  parseUsdToMicroUsd,
  ruleFieldsToIntentMode,
  type DurationUnit,
  type QuotaIntentMode,
} from '../governanceIntent';
import { isValidScheduleTimezone, parseStrictSafeInt } from '../governanceNumeric';
import { RuleIntentBadge } from './GovernanceStatusPrimitives';
import styles from '../governance.module.scss';

export interface QuotaRuleDraft {
  key: string;
  id?: string;
  metric: GovernanceMetric;
  intent: QuotaIntentMode;
  limitRaw: string;
  modelSelector: string;
  showModelSelector: boolean;
  windowKind: GovernanceWindowKind;
  durationAmount: string;
  durationUnit: DurationUnit;
  useCalendarMonths: boolean;
  calendarMonthsRaw: string;
  timezone: string;
  customTimezone: boolean;
  anchorAtRaw: string;
  originalAnchorAtMs?: number;
  originalAnchorRaw?: string;
}

const CUSTOM_TZ_VALUE = '__custom__';
let ruleKeySequence = 0;

function nextRuleKey(): string {
  ruleKeySequence += 1;
  return `rule-${Date.now()}-${ruleKeySequence}`;
}

const DURATION_PRESETS: ReadonlyArray<{
  id: string;
  amount: string;
  unit: DurationUnit;
  labelKey: 'durationPreset1m' | 'durationPreset1h' | 'durationPreset24h' | 'uxPreset7d';
}> = [
  { id: '1m', amount: '1', unit: 'minute', labelKey: 'durationPreset1m' },
  { id: '1h', amount: '1', unit: 'hour', labelKey: 'durationPreset1h' },
  { id: '24h', amount: '24', unit: 'hour', labelKey: 'durationPreset24h' },
  { id: '7d', amount: '7', unit: 'day', labelKey: 'uxPreset7d' },
];

export function createEmptyQuotaRuleDraft(scope: 'policy' | 'pool'): QuotaRuleDraft {
  return {
    key: nextRuleKey(),
    metric: 'request',
    intent: scope === 'pool' ? 'soft_block' : 'observe',
    limitRaw: '1000',
    modelSelector: '',
    showModelSelector: false,
    windowKind: 'rolling',
    durationAmount: '1',
    durationUnit: 'day',
    useCalendarMonths: false,
    calendarMonthsRaw: '1',
    timezone: getBrowserValidTimezone(),
    customTimezone: false,
    anchorAtRaw: '',
  };
}

export function quotaRuleViewToDraft(
  rule: QuotaRuleView,
  scope: 'policy' | 'pool'
): QuotaRuleDraft {
  const allowed = allowedIntentModes(rule.metric, scope);
  const parsedIntent = ruleFieldsToIntentMode(rule);
  const intent = allowed.includes(parsedIntent) ? parsedIntent : (allowed[0] ?? 'observe');
  const useCalendarMonths =
    rule.window.calendarMonths !== undefined && rule.window.calendarMonths > 0;
  const duration =
    !useCalendarMonths && rule.window.durationMs !== undefined
      ? durationMsToHuman(rule.window.durationMs)
      : { amount: '1', unit: 'day' as DurationUnit };
  const tz = rule.window.timezone ?? getBrowserValidTimezone();
  const customTimezone = !COMMON_TIMEZONES.includes(tz);
  const originalAnchorAtMs =
    rule.window.kind === 'fixed' &&
    rule.window.anchorAtMs !== undefined &&
    rule.window.anchorAtMs > 0
      ? rule.window.anchorAtMs
      : undefined;
  const originalAnchorRaw =
    rule.window.kind === 'fixed' ? formatLocalDateTimeInput(rule.window.anchorAtMs) : '';

  return {
    key: nextRuleKey(),
    ...(rule.id ? { id: rule.id } : {}),
    metric: rule.metric,
    intent,
    limitRaw:
      rule.metric === 'cost' ? microUsdToInputString(rule.limitValue) : String(rule.limitValue),
    modelSelector: rule.modelSelector ?? '',
    showModelSelector: Boolean(rule.modelSelector),
    windowKind: rule.window.kind,
    durationAmount: duration.amount,
    durationUnit: duration.unit,
    useCalendarMonths,
    calendarMonthsRaw: useCalendarMonths ? String(rule.window.calendarMonths) : '1',
    timezone: tz,
    customTimezone,
    anchorAtRaw: originalAnchorRaw,
    ...(originalAnchorAtMs !== undefined ? { originalAnchorAtMs, originalAnchorRaw } : {}),
  };
}

function buildRulePreviewCandidate(draft: QuotaRuleDraft): QuotaRuleView | null {
  const limitValue =
    draft.metric === 'cost'
      ? parseUsdToMicroUsd(draft.limitRaw)
      : parseStrictSafeInt(draft.limitRaw, { min: 1, max: Number.MAX_SAFE_INTEGER });
  if (limitValue === undefined || Number.isNaN(limitValue)) return null;

  let window: QuotaWindowSpec;
  if (draft.windowKind === 'lifetime') {
    window = { kind: 'lifetime' };
  } else if (draft.windowKind === 'rolling') {
    const durationMs = humanDurationToMs(draft.durationAmount, draft.durationUnit);
    if (durationMs === undefined || Number.isNaN(durationMs)) return null;
    window = { kind: 'rolling', durationMs };
  } else if (draft.useCalendarMonths) {
    const calendarMonths = parseStrictSafeInt(draft.calendarMonthsRaw, {
      min: 1,
      max: MAX_CALENDAR_MONTHS,
    });
    if (calendarMonths === undefined || Number.isNaN(calendarMonths)) return null;
    window = {
      kind: draft.windowKind,
      calendarMonths,
      timezone: draft.timezone.trim() || 'UTC',
    };
  } else {
    const durationMs = humanDurationToMs(draft.durationAmount, draft.durationUnit);
    if (durationMs === undefined || Number.isNaN(durationMs)) return null;
    window = { kind: draft.windowKind, durationMs };
  }

  const fields = intentModeToRuleFields(draft.intent);
  const selector = draft.modelSelector.trim();
  return {
    metric: draft.metric,
    ...fields,
    limitValue,
    ...(selector ? { modelSelector: selector } : {}),
    window,
  };
}

export function validateAndBuildQuotaRules(
  drafts: QuotaRuleDraft[],
  scope: 'policy' | 'pool',
  lang: string
): { rules: QuotaRuleView[]; errors: Record<string, string>; firstError?: string } {
  const errors: Record<string, string> = {};
  const rules: QuotaRuleView[] = [];
  let firstError: string | undefined;

  const setError = (key: string, message: string) => {
    errors[key] = message;
    if (!firstError) firstError = message;
  };

  if (drafts.length > MAX_RULES_PER_CONTAINER) {
    setError(
      '__rules',
      g(lang, 'errorInvalidRequest', { detail: `max ${MAX_RULES_PER_CONTAINER} rules` })
    );
  }

  drafts.forEach((draft, index) => {
    const label = g(lang, 'ruleLabel', { index: index + 1 });
    const allowed = allowedIntentModes(draft.metric, scope);
    let ruleInvalid = false;

    if (allowed.length === 0 || !allowed.includes(draft.intent)) {
      setError(`${draft.key}:intent`, `${label}: ${g(lang, 'errorInvalidRequestGeneric')}`);
      ruleInvalid = true;
    }

    const limitValue =
      draft.metric === 'cost'
        ? parseUsdToMicroUsd(draft.limitRaw)
        : parseStrictSafeInt(draft.limitRaw, { min: 1, max: Number.MAX_SAFE_INTEGER });

    if (limitValue === undefined || Number.isNaN(limitValue)) {
      setError(
        `${draft.key}:limit`,
        draft.metric === 'cost' ? g(lang, 'uxLimitUsdError') : g(lang, 'poolRuleLimitRequired')
      );
      ruleInvalid = true;
    } else if (
      draft.metric === 'request' &&
      (draft.intent === 'hard_runtime' || draft.intent === 'hard_durable') &&
      draft.windowKind === 'rolling' &&
      limitValue > MAX_HARD_ROLLING_REQUEST_LIMIT
    ) {
      setError(`${draft.key}:limit`, g(lang, 'uxHardRollingCapHint'));
      ruleInvalid = true;
    }

    const modelSelector = draft.modelSelector.trim();
    if (modelSelector && /\s/.test(modelSelector)) {
      setError(
        `${draft.key}:modelSelector`,
        `${g(lang, 'modelSelector')}: ${g(lang, 'errorInvalidRequestGeneric')}`
      );
      ruleInvalid = true;
    }

    let window: QuotaWindowSpec | null = null;
    if (draft.windowKind === 'lifetime') {
      window = { kind: 'lifetime' };
    } else if (draft.windowKind === 'rolling') {
      const durationMs = humanDurationToMs(draft.durationAmount, draft.durationUnit);
      if (durationMs === undefined || Number.isNaN(durationMs)) {
        setError(
          `${draft.key}:window`,
          `${label}: ${g(lang, 'uxWindowLengthLabel')} — ${g(lang, 'errorInvalidRequestGeneric')}`
        );
        ruleInvalid = true;
      } else {
        window = { kind: 'rolling', durationMs };
      }
    } else {
      let anchorAtMs: number | undefined;
      if (draft.windowKind === 'fixed') {
        anchorAtMs =
          draft.originalAnchorAtMs !== undefined &&
          draft.anchorAtRaw === draft.originalAnchorRaw
            ? draft.originalAnchorAtMs
            : parseAnchorAtMs(draft.anchorAtRaw);
        if (anchorAtMs === undefined || !Number.isSafeInteger(anchorAtMs) || anchorAtMs <= 0) {
          setError(
            `${draft.key}:anchor`,
            `${g(lang, 'windowAnchorAtMs')} — ${g(lang, 'errorInvalidRequestGeneric')}`
          );
          ruleInvalid = true;
        }
      } else if (draft.anchorAtRaw.trim() !== '') {
        setError(
          `${draft.key}:anchor`,
          `${g(lang, 'windowAnchorAtMs')} — ${g(lang, 'errorInvalidRequestGeneric')}`
        );
        ruleInvalid = true;
      }

      if (draft.useCalendarMonths) {
        const calendarMonths = parseStrictSafeInt(draft.calendarMonthsRaw, {
          min: 1,
          max: MAX_CALENDAR_MONTHS,
        });
        if (calendarMonths === undefined || Number.isNaN(calendarMonths)) {
          setError(
            `${draft.key}:calendarMonths`,
            `${g(lang, 'windowCalendarMonths')} (1–${MAX_CALENDAR_MONTHS})`
          );
          ruleInvalid = true;
        }
        const timezone = draft.timezone.trim();
        if (!isValidScheduleTimezone(timezone)) {
          setError(`${draft.key}:timezone`, g(lang, 'scheduleAccessTimezoneError'));
          ruleInvalid = true;
        }
        if (
          calendarMonths !== undefined &&
          !Number.isNaN(calendarMonths) &&
          isValidScheduleTimezone(timezone) &&
          (draft.windowKind !== 'fixed' || anchorAtMs !== undefined)
        ) {
          window = {
            kind: draft.windowKind,
            calendarMonths,
            timezone,
            ...(draft.windowKind === 'fixed' && anchorAtMs !== undefined ? { anchorAtMs } : {}),
          };
        }
      } else {
        const durationMs = humanDurationToMs(draft.durationAmount, draft.durationUnit);
        if (durationMs === undefined || Number.isNaN(durationMs)) {
          setError(
            `${draft.key}:window`,
            `${label}: ${g(lang, 'uxWindowLengthLabel')} — ${g(lang, 'errorInvalidRequestGeneric')}`
          );
          ruleInvalid = true;
        } else if (draft.windowKind !== 'fixed' || anchorAtMs !== undefined) {
          window = {
            kind: draft.windowKind,
            durationMs,
            ...(draft.windowKind === 'fixed' && anchorAtMs !== undefined ? { anchorAtMs } : {}),
          };
        }
      }
    }

    if (!ruleInvalid && limitValue !== undefined && !Number.isNaN(limitValue) && window) {
      const fields = intentModeToRuleFields(draft.intent);
      rules.push({
        ...(draft.id ? { id: draft.id } : {}),
        metric: draft.metric,
        ...fields,
        limitValue,
        ...(modelSelector ? { modelSelector } : {}),
        window,
      });
    }
  });

  return { rules, errors, firstError };
}

function intentOptionLabel(mode: QuotaIntentMode, lang: string): string {
  switch (mode) {
    case 'observe':
      return g(lang, 'uxIntentObserve');
    case 'soft_block':
      return g(lang, 'uxIntentSoftBlock');
    case 'hard_runtime':
      return g(lang, 'uxIntentHardRuntime');
    case 'hard_durable':
      return g(lang, 'uxIntentHardDurable');
  }
}

export function QuotaRuleBuilder({
  scope,
  rules,
  onChange,
  disabled = false,
  lang,
  errors,
  onAddRule,
  testIdPrefix,
}: {
  scope: 'policy' | 'pool';
  rules: QuotaRuleDraft[];
  onChange: (next: QuotaRuleDraft[]) => void;
  disabled?: boolean;
  lang: string;
  errors?: Record<string, string>;
  onAddRule?: () => void;
  testIdPrefix?: string;
}) {
  const idBase = useId();
  const metricOptions: SelectOption[] = [
    { value: 'request', label: g(lang, 'metricRequest') },
    { value: 'token', label: g(lang, 'metricToken') },
    ...(scope === 'policy' ? [{ value: 'cost', label: g(lang, 'metricCost') }] : []),
  ];

  const windowKindOptions: SelectOption[] = [
    { value: 'rolling', label: g(lang, 'windowRolling') },
    { value: 'fixed', label: g(lang, 'windowFixed') },
    { value: 'first_use', label: g(lang, 'windowFirstUse') },
    { value: 'lifetime', label: g(lang, 'windowLifetime') },
  ];

  const durationUnitOptions: SelectOption[] = [
    { value: 'minute', label: g(lang, 'uxUnitMinute') },
    { value: 'hour', label: g(lang, 'uxUnitHour') },
    { value: 'day', label: g(lang, 'uxUnitDay') },
    { value: 'second', label: g(lang, 'uxUnitSecond') },
    { value: 'ms', label: g(lang, 'uxUnitMs') },
  ];

  const timezoneOptions: SelectOption[] = [
    ...COMMON_TIMEZONES.map((tz) => ({
      value: tz,
      label: tz === 'UTC' ? g(lang, 'uxTimezoneCommonUtc') : tz,
    })),
    { value: CUSTOM_TZ_VALUE, label: g(lang, 'uxTimezoneCustomOption') },
  ];

  const updateRule = (key: string, patch: Partial<QuotaRuleDraft>) => {
    onChange(rules.map((item) => (item.key === key ? { ...item, ...patch } : item)));
  };

  const removeRule = (key: string) => {
    onChange(rules.filter((item) => item.key !== key));
  };

  const handleAdd = () => {
    if (rules.length >= MAX_RULES_PER_CONTAINER || disabled) return;
    if (onAddRule) {
      onAddRule();
      return;
    }
    onChange([...rules, createEmptyQuotaRuleDraft(scope)]);
  };

  const canAddMore = rules.length < MAX_RULES_PER_CONTAINER;

  return (
    <div className={styles.ruleList} data-testid={testIdPrefix}>
      {errors?.__rules ? <div className={styles.fieldError}>{errors.__rules}</div> : null}
      {rules.length === 0 ? <div className={styles.fieldHint}>{g(lang, 'noRules')}</div> : null}

      {rules.map((rule, index) => {
        const allowed = allowedIntentModes(rule.metric, scope);
        const intentOptions: SelectOption[] = allowed.map((mode) => ({
          value: mode,
          label: intentOptionLabel(mode, lang),
        }));
        const previewCandidate = buildRulePreviewCandidate(rule);
        const parsedCostMicros =
          rule.metric === 'cost' ? parseUsdToMicroUsd(rule.limitRaw) : undefined;
        const showHardRollingHint =
          rule.metric === 'request' &&
          (rule.intent === 'hard_runtime' || rule.intent === 'hard_durable') &&
          rule.windowKind === 'rolling';
        const tzSelectValue =
          rule.customTimezone || !COMMON_TIMEZONES.includes(rule.timezone)
            ? CUSTOM_TZ_VALUE
            : rule.timezone;
        const metricId = `${idBase}-${rule.key}-metric`;
        const intentId = `${idBase}-${rule.key}-intent`;
        const windowKindId = `${idBase}-${rule.key}-window-kind`;
        const durationUnitId = `${idBase}-${rule.key}-duration-unit`;
        const timezoneId = `${idBase}-${rule.key}-timezone`;

        return (
          <div
            key={rule.key}
            className={styles.ruleItem}
            data-testid={testIdPrefix ? `${testIdPrefix}-item-${index}` : undefined}
          >
            <div className={styles.ruleItemHeader}>
              <div className={styles.ruleItemTitle}>
                <span>{g(lang, 'ruleLabel', { index: index + 1 })}</span>
                <RuleIntentBadge rule={intentModeToRuleFields(rule.intent)} lang={lang} />
              </div>
              <Button
                type="button"
                variant="ghost"
                size="xs"
                disabled={disabled}
                onClick={() => removeRule(rule.key)}
                aria-label={g(lang, 'removeRule')}
                data-testid={testIdPrefix ? `${testIdPrefix}-remove-${index}` : undefined}
              >
                <IconTrash2 size={14} />
              </Button>
            </div>

            <div className={styles.ruleItemGrid}>
              <div className="form-group">
                <label htmlFor={metricId} className={styles.fieldLabelRow}>
                  {g(lang, 'quotaRuleMetric')}
                </label>
                <Select
                  id={metricId}
                  size="sm"
                  value={rule.metric}
                  options={metricOptions}
                  disabled={disabled}
                  ariaLabel={g(lang, 'quotaRuleMetric')}
                  onChange={(value) => {
                    const nextMetric = value as GovernanceMetric;
                    const nextAllowed = allowedIntentModes(nextMetric, scope);
                    const nextIntent = nextAllowed.includes(rule.intent)
                      ? rule.intent
                      : (nextAllowed[0] ?? 'observe');
                    const nextLimitRaw =
                      nextMetric === 'cost'
                        ? rule.metric === 'cost'
                          ? rule.limitRaw
                          : '10.00'
                        : rule.metric === 'cost'
                          ? '1000'
                          : rule.limitRaw;
                    updateRule(rule.key, {
                      metric: nextMetric,
                      intent: nextIntent,
                      limitRaw: nextLimitRaw,
                    });
                  }}
                />
              </div>

              <div className="form-group">
                <span className={styles.fieldLabelRow}>
                  <label htmlFor={intentId}>{g(lang, 'uxRuleIntentLabel')}</label>
                  {rule.metric === 'cost' ? (
                    <InfoTooltip
                      content={g(lang, 'uxCostObserveOnlyHint')}
                      ariaLabel={g(lang, 'uxCostObserveOnlyHint')}
                    />
                  ) : null}
                </span>
                <Select
                  id={intentId}
                  size="sm"
                  value={rule.intent}
                  options={intentOptions}
                  disabled={disabled || allowed.length <= 1}
                  ariaLabel={g(lang, 'uxRuleIntentLabel')}
                  onChange={(value) =>
                    updateRule(rule.key, { intent: value as QuotaIntentMode })
                  }
                />
                {rule.metric === 'cost' ? (
                  <div className={styles.fieldHint}>{g(lang, 'uxCostObserveOnlyHint')}</div>
                ) : rule.metric === 'token' ? (
                  <div className={styles.fieldHint}>{g(lang, 'uxTokenNoHardHint')}</div>
                ) : null}
                {errors?.[`${rule.key}:intent`] ? (
                  <div className={styles.fieldError}>{errors[`${rule.key}:intent`]}</div>
                ) : null}
              </div>

              <div>
                <Input
                  type="text"
                  inputMode={rule.metric === 'cost' ? 'decimal' : 'numeric'}
                  label={
                    rule.metric === 'cost'
                      ? g(lang, 'uxLimitUsdLabel')
                      : g(lang, 'uxLimitCountLabel')
                  }
                  placeholder={
                    rule.metric === 'cost'
                      ? g(lang, 'uxLimitUsdPlaceholder')
                      : g(lang, 'uxLimitCountPlaceholder')
                  }
                  value={rule.limitRaw}
                  disabled={disabled}
                  error={errors?.[`${rule.key}:limit`]}
                  hint={
                    rule.metric === 'cost' &&
                    parsedCostMicros !== undefined &&
                    !Number.isNaN(parsedCostMicros)
                      ? g(lang, 'costPreviewLabel', {
                          amount: formatMicroUsd(parsedCostMicros),
                        })
                      : showHardRollingHint
                        ? g(lang, 'uxHardRollingCapHint')
                        : undefined
                  }
                  onChange={(event) => updateRule(rule.key, { limitRaw: event.target.value })}
                  data-testid={testIdPrefix ? `${testIdPrefix}-limit-${index}` : undefined}
                />
              </div>

              <div className="form-group">
                <label htmlFor={windowKindId} className={styles.fieldLabelRow}>
                  {g(lang, 'windowKind')}
                </label>
                <Select
                  id={windowKindId}
                  size="sm"
                  value={rule.windowKind}
                  options={windowKindOptions}
                  disabled={disabled}
                  ariaLabel={g(lang, 'windowKind')}
                  onChange={(value) => {
                    const nextKind = value as GovernanceWindowKind;
                    updateRule(rule.key, {
                      windowKind: nextKind,
                      ...(nextKind === 'rolling' || nextKind === 'lifetime'
                        ? {
                            useCalendarMonths: false,
                            anchorAtRaw: '',
                            originalAnchorAtMs: undefined,
                            originalAnchorRaw: undefined,
                          }
                        : {}),
                      ...(nextKind === 'first_use'
                        ? {
                            anchorAtRaw: '',
                            originalAnchorAtMs: undefined,
                            originalAnchorRaw: undefined,
                          }
                        : {}),
                    });
                  }}
                />
              </div>
            </div>

            {rule.windowKind === 'fixed' || rule.windowKind === 'first_use' ? (
              <SegmentedTabs<'duration' | 'calendar'>
                variant="joined"
                size="sm"
                roleMode="group"
                responsiveFullWidth={false}
                ariaLabel={g(lang, 'windowModeLabel')}
                activeTab={rule.useCalendarMonths ? 'calendar' : 'duration'}
                disabled={disabled}
                onChange={(tab) => updateRule(rule.key, { useCalendarMonths: tab === 'calendar' })}
                items={[
                  { id: 'duration', label: g(lang, 'windowModeDuration') },
                  { id: 'calendar', label: g(lang, 'windowModeCalendar') },
                ]}
              />
            ) : null}

            {rule.windowKind !== 'lifetime' && !rule.useCalendarMonths ? (
              <>
                <div className={styles.inlineUnitGroup}>
                  <Input
                    type="text"
                    inputMode="numeric"
                    label={g(lang, 'uxWindowLengthLabel')}
                    value={rule.durationAmount}
                    disabled={disabled}
                    error={errors?.[`${rule.key}:window`]}
                    onChange={(event) =>
                      updateRule(rule.key, { durationAmount: event.target.value })
                    }
                    data-testid={testIdPrefix ? `${testIdPrefix}-duration-${index}` : undefined}
                  />
                  <div className="form-group">
                    <label htmlFor={durationUnitId} className={styles.fieldLabelRow}>
                      {g(lang, 'uxWindowUnitLabel')}
                    </label>
                    <Select
                      id={durationUnitId}
                      size="sm"
                      value={rule.durationUnit}
                      options={durationUnitOptions}
                      disabled={disabled}
                      ariaLabel={g(lang, 'uxWindowUnitLabel')}
                      onChange={(value) =>
                        updateRule(rule.key, { durationUnit: value as DurationUnit })
                      }
                    />
                  </div>
                </div>
                <div className={styles.ruleQuickChips}>
                  {DURATION_PRESETS.map((preset) => {
                    const active =
                      rule.durationAmount.trim() === preset.amount &&
                      rule.durationUnit === preset.unit;
                    return (
                      <button
                        key={preset.id}
                        type="button"
                        disabled={disabled}
                        className={[
                          styles.ruleQuickChip,
                          active ? styles.ruleQuickChipActive : '',
                        ]
                          .filter(Boolean)
                          .join(' ')}
                        onClick={() =>
                          updateRule(rule.key, {
                            durationAmount: preset.amount,
                            durationUnit: preset.unit,
                          })
                        }
                      >
                        {g(lang, preset.labelKey)}
                      </button>
                    );
                  })}
                </div>
              </>
            ) : null}

            {(rule.windowKind === 'fixed' || rule.windowKind === 'first_use') &&
            rule.useCalendarMonths ? (
              <div className={styles.ruleItemGrid}>
                <Input
                  type="text"
                  inputMode="numeric"
                  label={g(lang, 'uxUnitCalendarMonth')}
                  value={rule.calendarMonthsRaw}
                  disabled={disabled}
                  error={errors?.[`${rule.key}:calendarMonths`]}
                  onChange={(event) =>
                    updateRule(rule.key, { calendarMonthsRaw: event.target.value })
                  }
                />
                <div className="form-group">
                  <label htmlFor={timezoneId} className={styles.fieldLabelRow}>
                    {g(lang, 'windowTimezone')}
                  </label>
                  <Select
                    id={timezoneId}
                    size="sm"
                    value={tzSelectValue}
                    options={timezoneOptions}
                    disabled={disabled}
                    ariaLabel={g(lang, 'windowTimezone')}
                    onChange={(value) => {
                      if (value === CUSTOM_TZ_VALUE) {
                        updateRule(rule.key, { customTimezone: true });
                      } else {
                        updateRule(rule.key, { customTimezone: false, timezone: value });
                      }
                    }}
                  />
                  {rule.customTimezone ? (
                    <Input
                      type="text"
                      placeholder={g(lang, 'scheduleAccessTimezonePlaceholder')}
                      value={rule.timezone}
                      disabled={disabled}
                      error={errors?.[`${rule.key}:timezone`]}
                      onChange={(event) =>
                        updateRule(rule.key, { timezone: event.target.value })
                      }
                    />
                  ) : errors?.[`${rule.key}:timezone`] ? (
                    <div className={styles.fieldError}>{errors[`${rule.key}:timezone`]}</div>
                  ) : null}
                </div>
              </div>
            ) : null}

            {rule.windowKind === 'fixed' ? (
              <Input
                type="datetime-local"
                label={g(lang, 'windowAnchorAtMs')}
                hint={g(lang, 'windowAnchorHelp')}
                value={rule.anchorAtRaw}
                disabled={disabled}
                error={errors?.[`${rule.key}:anchor`]}
                onChange={(event) =>
                  updateRule(rule.key, {
                    anchorAtRaw: event.target.value,
                    originalAnchorAtMs: undefined,
                    originalAnchorRaw: undefined,
                  })
                }
                data-testid={testIdPrefix ? `${testIdPrefix}-anchor-${index}` : undefined}
              />
            ) : null}

            {rule.showModelSelector ? (
              <Input
                type="text"
                label={g(lang, 'modelSelector')}
                hint={g(lang, 'modelSelectorHelp')}
                placeholder={g(lang, 'uxRuleModelAll')}
                value={rule.modelSelector}
                disabled={disabled}
                error={errors?.[`${rule.key}:modelSelector`]}
                onChange={(event) => updateRule(rule.key, { modelSelector: event.target.value })}
              />
            ) : (
              <div>
                <Button
                  type="button"
                  variant="ghost"
                  size="xs"
                  disabled={disabled}
                  onClick={() => updateRule(rule.key, { showModelSelector: true })}
                >
                  {g(lang, 'uxRuleAddModelFilter')}
                </Button>
              </div>
            )}

            {previewCandidate ? (
              <div className={styles.rulePreview}>
                {g(lang, 'uxRulePreviewPrefix')}{' '}
                {formatQuotaRuleSentence(previewCandidate, lang)}
              </div>
            ) : null}
          </div>
        );
      })}

      <div>
        <Button
          type="button"
          variant="secondary"
          size="sm"
          disabled={disabled || !canAddMore}
          onClick={handleAdd}
          data-testid={testIdPrefix ? `${testIdPrefix}-add` : undefined}
        >
          <span className={styles.inlineActions}>
            <IconPlus size={14} />
            <span>{g(lang, 'addRule')}</span>
          </span>
        </Button>
      </div>
    </div>
  );
}
