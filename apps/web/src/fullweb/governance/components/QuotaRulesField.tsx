import { useState } from 'react';
import { Button } from '@/components/ui/Button';
import { Input } from '@/components/ui/Input';
import { Select, type SelectOption } from '@/components/ui/Select';
import { IconChevronDown, IconChevronUp, IconPlus, IconTrash2 } from '@/components/ui/icons';
import { governanceText } from '@/i18n/governanceWorkspace';
import type { GovernanceDurability, GovernanceEnforcement, GovernanceMetric } from '../../governanceApi';
import {
  COMMON_TIMEZONES,
  MAX_RULES,
  detectLocalTimezone,
  nextClientKey,
  normalizeRuleLegalDefaults,
  type DurationUnit,
  type QuotaRuleDraft,
  type WindowPreset,
} from '../governanceModel';
import styles from '../governance.module.scss';

export interface QuotaRulesFieldProps {
  lang: string;
  mode: 'policy' | 'pool';
  rules: QuotaRuleDraft[];
  onChange: (next: QuotaRuleDraft[]) => void;
  errors?: Record<string, string>;
  disabled?: boolean;
}

export function QuotaRulesField({
  lang,
  mode,
  rules,
  onChange,
  errors = {},
  disabled = false,
}: QuotaRulesFieldProps) {
  const poolMode = mode === 'pool';
  const [expandedKeys, setExpandedKeys] = useState<Record<string, boolean>>({});

  const metricOptions: SelectOption[] = poolMode
    ? [
        { value: 'request', label: governanceText(lang, 'metricRequest') },
        { value: 'token', label: governanceText(lang, 'metricToken') },
      ]
    : [
        { value: 'request', label: governanceText(lang, 'metricRequest') },
        { value: 'token', label: governanceText(lang, 'metricToken') },
        { value: 'cost', label: governanceText(lang, 'metricCost') },
      ];

  const windowOptions: SelectOption[] = [
    { value: 'daily_fixed', label: governanceText(lang, 'windowDailyFixed') },
    { value: 'hourly', label: governanceText(lang, 'windowHourly') },
    { value: 'daily_rolling', label: governanceText(lang, 'windowDailyRolling') },
    { value: 'weekly_fixed', label: governanceText(lang, 'windowWeeklyFixed') },
    { value: 'monthly_fixed', label: governanceText(lang, 'windowMonthlyFixed') },
    { value: 'lifetime', label: governanceText(lang, 'windowLifetime') },
    { value: 'first_use', label: governanceText(lang, 'windowFirstUse') },
    { value: 'custom_rolling', label: governanceText(lang, 'windowCustomRolling') },
    { value: 'custom_fixed', label: governanceText(lang, 'windowCustomFixed') },
  ];

  const timezoneOptions: SelectOption[] = COMMON_TIMEZONES.map((tz) => ({
    value: tz,
    label: tz,
  }));

  function enforcementOptionsFor(metric: GovernanceMetric): SelectOption[] {
    if (metric === 'cost') {
      return [{ value: 'observed', label: governanceText(lang, 'enforcementObserved') }];
    }
    const opts: SelectOption[] = [];
    if (!poolMode) {
      opts.push({ value: 'observed', label: governanceText(lang, 'enforcementObserved') });
    }
    opts.push({ value: 'soft', label: governanceText(lang, 'enforcementSoft') });
    if (metric === 'request') {
      opts.push({ value: 'hard', label: governanceText(lang, 'enforcementHard') });
    }
    return opts;
  }

  function unitOptionsFor(preset: WindowPreset): SelectOption[] {
    if (preset === 'custom_rolling') {
      return [
        { value: 'minutes', label: governanceText(lang, 'ruleUnitMinutes') },
        { value: 'hours', label: governanceText(lang, 'ruleUnitHours') },
        { value: 'days', label: governanceText(lang, 'ruleUnitDays') },
      ];
    }
    return [
      { value: 'minutes', label: governanceText(lang, 'ruleUnitMinutes') },
      { value: 'hours', label: governanceText(lang, 'ruleUnitHours') },
      { value: 'days', label: governanceText(lang, 'ruleUnitDays') },
      { value: 'months', label: governanceText(lang, 'ruleUnitMonths') },
    ];
  }

  function addRule() {
    if (rules.length >= MAX_RULES) return;
    const nextRule: QuotaRuleDraft = {
      clientKey: nextClientKey('rule'),
      metric: poolMode ? 'token' : 'request',
      enforcement: 'soft',
      durability: 'none',
      limitInput: poolMode ? '10000000' : '1000',
      windowPreset: poolMode ? 'monthly_fixed' : 'daily_fixed',
      customAmount: '7',
      customUnit: 'days',
      timezone: detectLocalTimezone(),
      modelSelector: '',
    };
    onChange([...rules, nextRule]);
  }

  function updateRule(clientKey: string, patch: Partial<QuotaRuleDraft>) {
    onChange(
      rules.map((rule) => {
        if (rule.clientKey !== clientKey) return rule;
        const merged: QuotaRuleDraft = { ...rule, ...patch };
        const legal = normalizeRuleLegalDefaults(
          merged.metric,
          merged.enforcement,
          merged.durability,
          poolMode
        );
        return {
          ...merged,
          enforcement: legal.enforcement,
          durability: legal.durability,
        };
      })
    );
  }

  function removeRule(clientKey: string) {
    onChange(rules.filter((rule) => rule.clientKey !== clientKey));
  }

  return (
    <div className={styles.ruleList}>
      {rules.length === 0 ? (
        <p className={styles.mutedText}>
          {governanceText(lang, poolMode ? 'poolRulesHint' : 'quotaRulesEmpty')}
        </p>
      ) : null}

      {rules.map((rule, index) => {
        const needsCustomDuration =
          rule.windowPreset === 'first_use' ||
          rule.windowPreset === 'custom_rolling' ||
          rule.windowPreset === 'custom_fixed';
        const needsTimezone =
          rule.windowPreset === 'monthly_fixed' ||
          ((rule.windowPreset === 'first_use' || rule.windowPreset === 'custom_fixed') &&
            rule.customUnit === 'months');
        const hasAdvanced = Boolean(rule.modelSelector.trim() || rule.enforcement === 'hard');
        const expanded = expandedKeys[rule.clientKey] ?? hasAdvanced;
        const ruleErr = errors[rule.clientKey];
        const limitSuffix =
          rule.metric === 'cost'
            ? governanceText(lang, 'unitUsd')
            : rule.metric === 'token'
              ? governanceText(lang, 'unitTokens')
              : governanceText(lang, 'unitRequests');

        const tzList = timezoneOptions.some((o) => o.value === rule.timezone)
          ? timezoneOptions
          : [{ value: rule.timezone, label: rule.timezone }, ...timezoneOptions];

        return (
          <div
            key={rule.clientKey}
            className={styles.ruleItem}
            data-testid={`quota-rule-item-${index}`}
          >
            <div className={styles.ruleItemHeader}>
              <span className={styles.ruleIndex}>#{index + 1}</span>
              <Button
                type="button"
                variant="ghost"
                size="xs"
                disabled={disabled || (poolMode && rules.length <= 1)}
                onClick={() => removeRule(rule.clientKey)}
                aria-label={governanceText(lang, 'removeRule')}
              >
                <IconTrash2 size={14} />
                {governanceText(lang, 'removeRule')}
              </Button>
            </div>

            <div className={styles.ruleGrid}>
              <div className={styles.fieldGroup}>
                <span className={styles.fieldLabel}>{governanceText(lang, 'ruleMetric')}</span>
                <Select
                  value={rule.metric}
                  options={metricOptions}
                  disabled={disabled}
                  ariaLabel={governanceText(lang, 'ruleMetric')}
                  onChange={(value) =>
                    updateRule(rule.clientKey, { metric: value as GovernanceMetric })
                  }
                />
              </div>

              <div className={styles.fieldGroup}>
                <span className={styles.fieldLabel}>
                  {governanceText(lang, 'ruleLimit')} ({limitSuffix})
                </span>
                <Input
                  type="text"
                  inputMode={rule.metric === 'cost' ? 'decimal' : 'numeric'}
                  value={rule.limitInput}
                  disabled={disabled}
                  aria-label={governanceText(lang, 'ruleLimit')}
                  aria-invalid={Boolean(ruleErr) || undefined}
                  placeholder={rule.metric === 'cost' ? '50' : '1000'}
                  onChange={(e) => updateRule(rule.clientKey, { limitInput: e.target.value })}
                />
              </div>

              <div className={styles.fieldGroup}>
                <span className={styles.fieldLabel}>{governanceText(lang, 'ruleWindow')}</span>
                <Select
                  value={rule.windowPreset}
                  options={windowOptions}
                  disabled={disabled}
                  ariaLabel={governanceText(lang, 'ruleWindow')}
                  onChange={(value) => {
                    const nextPreset = value as WindowPreset;
                    const patch: Partial<QuotaRuleDraft> = { windowPreset: nextPreset };
                    if (nextPreset === 'custom_rolling' && rule.customUnit === 'months') {
                      patch.customUnit = 'days';
                    }
                    updateRule(rule.clientKey, patch);
                  }}
                />
              </div>

              <div className={styles.fieldGroup}>
                <span className={styles.fieldLabel}>{governanceText(lang, 'ruleEnforcement')}</span>
                <Select
                  value={rule.enforcement}
                  options={enforcementOptionsFor(rule.metric)}
                  disabled={disabled || rule.metric === 'cost'}
                  ariaLabel={governanceText(lang, 'ruleEnforcement')}
                  onChange={(value) =>
                    updateRule(rule.clientKey, { enforcement: value as GovernanceEnforcement })
                  }
                />
              </div>
            </div>

            {needsCustomDuration ? (
              <div className={styles.ruleGrid}>
                <div className={styles.fieldGroup}>
                  <span className={styles.fieldLabel}>
                    {governanceText(lang, 'ruleDurationValue')}
                  </span>
                  <Input
                    type="text"
                    inputMode="numeric"
                    value={rule.customAmount}
                    disabled={disabled}
                    aria-label={governanceText(lang, 'ruleDurationValue')}
                    onChange={(e) => updateRule(rule.clientKey, { customAmount: e.target.value })}
                  />
                </div>
                <div className={styles.fieldGroup}>
                  <span className={styles.fieldLabel}>
                    {governanceText(lang, 'ruleDurationUnit')}
                  </span>
                  <Select
                    value={rule.customUnit}
                    options={unitOptionsFor(rule.windowPreset)}
                    disabled={disabled}
                    ariaLabel={governanceText(lang, 'ruleDurationUnit')}
                    onChange={(value) =>
                      updateRule(rule.clientKey, { customUnit: value as DurationUnit })
                    }
                  />
                </div>
              </div>
            ) : null}

            {needsTimezone ? (
              <div className={styles.fieldGroup}>
                <span className={styles.fieldLabel}>{governanceText(lang, 'ruleTimezone')}</span>
                <Select
                  value={rule.timezone}
                  options={tzList}
                  disabled={disabled}
                  ariaLabel={governanceText(lang, 'ruleTimezone')}
                  onChange={(value) => updateRule(rule.clientKey, { timezone: value })}
                />
              </div>
            ) : null}

            {rule.metric === 'cost' ? (
              <span className={styles.fieldHint}>
                {governanceText(lang, 'ruleCostObservedOnlyHint')}
              </span>
            ) : null}

            <button
              type="button"
              className={styles.expandLink}
              onClick={() =>
                setExpandedKeys((prev) => ({ ...prev, [rule.clientKey]: !expanded }))
              }
            >
              {expanded ? <IconChevronUp size={14} /> : <IconChevronDown size={14} />}
              {governanceText(lang, expanded ? 'ruleHideOptions' : 'ruleMoreOptions')}
            </button>

            {expanded ? (
              <div className={styles.ruleGrid}>
                <div className={styles.fieldGroup}>
                  <span className={styles.fieldLabel}>
                    {governanceText(lang, 'ruleModelFilter')}
                  </span>
                  <Input
                    type="text"
                    value={rule.modelSelector}
                    disabled={disabled}
                    placeholder={governanceText(lang, 'ruleModelFilterPlaceholder')}
                    aria-label={governanceText(lang, 'ruleModelFilter')}
                    onChange={(e) => updateRule(rule.clientKey, { modelSelector: e.target.value })}
                  />
                </div>

                {rule.enforcement === 'hard' ? (
                  <div className={styles.fieldGroup}>
                    <span className={styles.fieldLabel}>
                      {governanceText(lang, 'ruleDurability')}
                    </span>
                    <Select
                      value={rule.durability}
                      disabled={disabled}
                      ariaLabel={governanceText(lang, 'ruleDurability')}
                      options={[
                        {
                          value: 'runtime_local',
                          label: governanceText(lang, 'durabilityRuntimeLocal'),
                        },
                        {
                          value: 'crash_durable',
                          label: governanceText(lang, 'durabilityCrashDurable'),
                        },
                      ]}
                      onChange={(value) =>
                        updateRule(rule.clientKey, { durability: value as GovernanceDurability })
                      }
                    />
                  </div>
                ) : null}
              </div>
            ) : null}

            {ruleErr ? (
              <span className={styles.fieldError} role="alert">
                {ruleErr}
              </span>
            ) : null}
          </div>
        );
      })}

      <div>
        <Button
          type="button"
          variant="secondary"
          size="sm"
          disabled={disabled || rules.length >= MAX_RULES}
          onClick={addRule}
          data-testid="add-quota-rule-btn"
        >
          <IconPlus size={14} />
          {governanceText(lang, 'addQuotaRule')}
        </Button>
      </div>
    </div>
  );
}
