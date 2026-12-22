import { useId } from 'react';
import { Button } from '@/components/ui/Button';
import { IconPlus, IconTrash2 } from '@/components/ui/icons';
import { Input } from '@/components/ui/Input';
import { Select, type SelectOption } from '@/components/ui/Select';
import { governanceText as g } from '../../../i18n/governanceWorkspace';
import type { ModelTrafficSpec, TrafficView } from '../../governanceApi';
import {
  bytesToHuman,
  humanBytesToBytes,
  MAX_MODEL_TRAFFIC_LIMITS,
  msToSecondsInput,
  parseSecondsToMs,
  type ByteUnit,
} from '../governanceIntent';
import {
  MAX_POLICY_QUEUE_DEPTH,
  MAX_QUEUE_TIMEOUT_MS,
  MAX_SAFE_INT32,
  parseStrictSafeInt,
} from '../governanceNumeric';
import styles from '../governance.module.scss';

export interface ModelTrafficDraft {
  key: string;
  ruleId?: string;
  model: string;
  rpm: string;
  burst: string;
  rps: string;
  rpsBurst: string;
  maxConcurrent: string;
}

export interface PolicyTrafficDraft {
  rpm: string;
  burst: string;
  rps: string;
  rpsBurst: string;
  maxConcurrent: string;
  maxWsConnections: string;
  bodyAmount: string;
  bodyUnit: ByteUnit;
  queueMaxDepth: string;
  queueTimeoutSec: string;
  modelLimits: ModelTrafficDraft[];
}

let modelLimitSequence = 0;

function nextModelLimitKey(): string {
  modelLimitSequence += 1;
  return `ml-${Date.now()}-${modelLimitSequence}`;
}

function numToString(value?: number): string {
  return value !== undefined && value > 0 ? String(value) : '';
}

function isPositiveInt(raw: string): boolean {
  const parsed = parseStrictSafeInt(raw, { min: 1, max: MAX_SAFE_INT32 });
  return parsed !== undefined && !Number.isNaN(parsed);
}

function hasAnyConcurrency(draft: PolicyTrafficDraft): boolean {
  if (isPositiveInt(draft.maxConcurrent)) return true;
  return draft.modelLimits.some((item) => isPositiveInt(item.maxConcurrent));
}

export function policyTrafficViewToDraft(traffic?: TrafficView): PolicyTrafficDraft {
  const body =
    traffic?.maxRequestBodyBytes && traffic.maxRequestBodyBytes > 0
      ? bytesToHuman(traffic.maxRequestBodyBytes)
      : { amount: '', unit: 'MB' as ByteUnit };

  return {
    rpm: numToString(traffic?.rpm),
    burst: numToString(traffic?.burst),
    rps: numToString(traffic?.rps),
    rpsBurst: numToString(traffic?.rpsBurst),
    maxConcurrent: numToString(traffic?.maxConcurrent),
    maxWsConnections: numToString(traffic?.maxWsConnections),
    bodyAmount: body.amount,
    bodyUnit: body.unit,
    queueMaxDepth: numToString(traffic?.queueMaxDepth),
    queueTimeoutSec:
      traffic?.queueTimeoutMs && traffic.queueTimeoutMs > 0
        ? msToSecondsInput(traffic.queueTimeoutMs)
        : '',
    modelLimits: (traffic?.modelLimits ?? []).map((spec) => ({
      key: nextModelLimitKey(),
      ...(spec.ruleId ? { ruleId: spec.ruleId } : {}),
      model: spec.model,
      rpm: numToString(spec.rpm),
      burst: numToString(spec.burst),
      rps: numToString(spec.rps),
      rpsBurst: numToString(spec.rpsBurst),
      maxConcurrent: numToString(spec.maxConcurrent),
    })),
  };
}

export function countConfiguredAdvancedTraffic(draft: PolicyTrafficDraft): number {
  const hasQueue = draft.queueMaxDepth.trim() !== '' || draft.queueTimeoutSec.trim() !== '';
  return (hasQueue ? 1 : 0) + draft.modelLimits.length;
}

export function validateAndBuildPolicyTraffic(
  draft: PolicyTrafficDraft,
  lang: string
): { traffic?: TrafficView; errors: Record<string, string>; firstError?: string } {
  const errors: Record<string, string> = {};
  let firstError: string | undefined;

  const setError = (key: string, message: string) => {
    errors[key] = message;
    if (!firstError) firstError = message;
  };

  const parseIntField = (raw: string, key: string, max: number, errorMessage?: string): number | undefined => {
    const parsed = parseStrictSafeInt(raw, { min: 0, max });
    if (typeof parsed === 'number' && Number.isNaN(parsed)) {
      setError(key, errorMessage ?? g(lang, 'errorInvalidRequestGeneric'));
      return undefined;
    }
    return parsed !== undefined && parsed > 0 ? parsed : undefined;
  };

  const rpm = parseIntField(draft.rpm, 'rpm', MAX_SAFE_INT32);
  const burst = parseIntField(draft.burst, 'burst', MAX_SAFE_INT32);
  const rps = parseIntField(draft.rps, 'rps', MAX_SAFE_INT32);
  const rpsBurst = parseIntField(draft.rpsBurst, 'rpsBurst', MAX_SAFE_INT32);
  const maxConcurrent = parseIntField(draft.maxConcurrent, 'maxConcurrent', MAX_SAFE_INT32);
  const maxWsConnections = parseIntField(draft.maxWsConnections, 'maxWsConnections', MAX_SAFE_INT32);

  const bodyBytes = humanBytesToBytes(draft.bodyAmount, draft.bodyUnit);
  if (typeof bodyBytes === 'number' && Number.isNaN(bodyBytes)) {
    setError('bodyAmount', g(lang, 'uxBodyLimitError'));
  }

  const queueMaxDepth = parseIntField(
    draft.queueMaxDepth,
    'queueMaxDepth',
    MAX_POLICY_QUEUE_DEPTH,
    g(lang, 'trafficQueueDepthRangeError', { max: MAX_POLICY_QUEUE_DEPTH })
  );
  const queueTimeoutMs = parseSecondsToMs(draft.queueTimeoutSec, {
    minMs: 1,
    maxMs: MAX_QUEUE_TIMEOUT_MS,
  });
  if (typeof queueTimeoutMs === 'number' && Number.isNaN(queueTimeoutMs)) {
    setError('queueTimeoutSec', g(lang, 'uxQueueTimeoutSecError'));
  }

  if (burst !== undefined && rpm === undefined) {
    setError('burst', g(lang, 'trafficBurstRequiresRpm'));
  }
  if (rpsBurst !== undefined && rps === undefined) {
    setError('rpsBurst', g(lang, 'trafficRpsBurstRequiresRps'));
  }

  const hasQueueDepth = queueMaxDepth !== undefined;
  const hasQueueTimeout = queueTimeoutMs !== undefined && !Number.isNaN(queueTimeoutMs);
  if (hasQueueDepth !== hasQueueTimeout) {
    const pairMessage = g(lang, 'trafficQueuePairedError');
    if (!hasQueueDepth && !errors.queueMaxDepth) setError('queueMaxDepth', pairMessage);
    if (!hasQueueTimeout && !errors.queueTimeoutSec) setError('queueTimeoutSec', pairMessage);
  }

  const modelLimits: ModelTrafficSpec[] = [];
  if (draft.modelLimits.length > MAX_MODEL_TRAFFIC_LIMITS) {
    setError(
      'modelLimits',
      g(lang, 'errorInvalidRequest', { detail: `max ${MAX_MODEL_TRAFFIC_LIMITS} model overrides` })
    );
  }

  const seenModels = new Set<string>();
  let hasModelConcurrency = false;

  draft.modelLimits.forEach((entry) => {
    const model = entry.model.trim();
    let entryInvalid = false;

    if (!model) {
      setError(`model:${entry.key}:model`, `${g(lang, 'trafficModel')} — ${g(lang, 'errorInvalidRequestGeneric')}`);
      entryInvalid = true;
    } else if (seenModels.has(model.toLowerCase())) {
      setError(`model:${entry.key}:model`, g(lang, 'errorInvalidRequest', { detail: model }));
      entryInvalid = true;
    } else {
      seenModels.add(model.toLowerCase());
    }

    const mRpm = parseIntField(entry.rpm, `model:${entry.key}:rpm`, MAX_SAFE_INT32);
    const mBurst = parseIntField(entry.burst, `model:${entry.key}:burst`, MAX_SAFE_INT32);
    const mRps = parseIntField(entry.rps, `model:${entry.key}:rps`, MAX_SAFE_INT32);
    const mRpsBurst = parseIntField(entry.rpsBurst, `model:${entry.key}:rpsBurst`, MAX_SAFE_INT32);
    const mConc = parseIntField(
      entry.maxConcurrent,
      `model:${entry.key}:maxConcurrent`,
      MAX_SAFE_INT32
    );

    if (mBurst !== undefined && mRpm === undefined) {
      setError(`model:${entry.key}:burst`, g(lang, 'trafficBurstRequiresRpm'));
      entryInvalid = true;
    }
    if (mRpsBurst !== undefined && mRps === undefined) {
      setError(`model:${entry.key}:rpsBurst`, g(lang, 'trafficRpsBurstRequiresRps'));
      entryInvalid = true;
    }
    if (mRpm === undefined && mRps === undefined && mConc === undefined) {
      setError(
        `model:${entry.key}:rpm`,
        `${g(lang, 'trafficModel')}: ${g(lang, 'errorInvalidRequestGeneric')}`
      );
      entryInvalid = true;
    }
    if (mConc !== undefined) {
      hasModelConcurrency = true;
    }

    if (!entryInvalid) {
      modelLimits.push({
        ...(entry.ruleId ? { ruleId: entry.ruleId } : {}),
        model,
        ...(mRpm !== undefined ? { rpm: mRpm } : {}),
        ...(mBurst !== undefined ? { burst: mBurst } : {}),
        ...(mRps !== undefined ? { rps: mRps } : {}),
        ...(mRpsBurst !== undefined ? { rpsBurst: mRpsBurst } : {}),
        ...(mConc !== undefined ? { maxConcurrent: mConc } : {}),
      });
    }
  });

  if (hasQueueDepth && maxConcurrent === undefined && !hasModelConcurrency) {
    setError('queueMaxDepth', g(lang, 'trafficQueueRequiresConcurrencyError'));
  }

  const traffic: TrafficView = {};
  let hasAny = false;
  if (rpm !== undefined) {
    traffic.rpm = rpm;
    hasAny = true;
  }
  if (burst !== undefined) {
    traffic.burst = burst;
    hasAny = true;
  }
  if (rps !== undefined) {
    traffic.rps = rps;
    hasAny = true;
  }
  if (rpsBurst !== undefined) {
    traffic.rpsBurst = rpsBurst;
    hasAny = true;
  }
  if (maxConcurrent !== undefined) {
    traffic.maxConcurrent = maxConcurrent;
    hasAny = true;
  }
  if (maxWsConnections !== undefined) {
    traffic.maxWsConnections = maxWsConnections;
    hasAny = true;
  }
  if (bodyBytes !== undefined && !Number.isNaN(bodyBytes)) {
    traffic.maxRequestBodyBytes = bodyBytes;
    hasAny = true;
  }
  if (queueMaxDepth !== undefined) {
    traffic.queueMaxDepth = queueMaxDepth;
    hasAny = true;
  }
  if (queueTimeoutMs !== undefined && !Number.isNaN(queueTimeoutMs)) {
    traffic.queueTimeoutMs = queueTimeoutMs;
    hasAny = true;
  }
  if (modelLimits.length > 0) {
    traffic.modelLimits = modelLimits;
    hasAny = true;
  }

  return {
    traffic: hasAny ? traffic : undefined,
    errors,
    firstError,
  };
}

export function PolicyTrafficBasicEditor({
  draft,
  onChange,
  disabled = false,
  lang,
  errors,
}: {
  draft: PolicyTrafficDraft;
  onChange: (next: PolicyTrafficDraft) => void;
  disabled?: boolean;
  lang: string;
  errors?: Record<string, string>;
}) {
  const bodyUnitId = useId();
  const rpmActive = isPositiveInt(draft.rpm);
  const rpsActive = isPositiveInt(draft.rps);
  const byteUnitOptions: SelectOption[] = [
    { value: 'MB', label: g(lang, 'uxUnitMB') },
    { value: 'KB', label: g(lang, 'uxUnitKB') },
    { value: 'B', label: g(lang, 'uxUnitBytes') },
  ];

  return (
    <div className={styles.trafficGrid}>
      <Input
        type="text"
        inputMode="numeric"
        label={g(lang, 'trafficRpm')}
        value={draft.rpm}
        disabled={disabled}
        error={errors?.rpm}
        onChange={(event) => onChange({ ...draft, rpm: event.target.value })}
      />
      <Input
        type="text"
        inputMode="numeric"
        label={g(lang, 'trafficBurst')}
        value={draft.burst}
        disabled={disabled || (!rpmActive && !draft.burst.trim())}
        hint={!rpmActive ? g(lang, 'uxBurstUnlockHint') : undefined}
        error={errors?.burst}
        onChange={(event) => onChange({ ...draft, burst: event.target.value })}
      />
      <Input
        type="text"
        inputMode="numeric"
        label={g(lang, 'trafficRps')}
        value={draft.rps}
        disabled={disabled}
        error={errors?.rps}
        onChange={(event) => onChange({ ...draft, rps: event.target.value })}
      />
      <Input
        type="text"
        inputMode="numeric"
        label={g(lang, 'trafficRpsBurst')}
        value={draft.rpsBurst}
        disabled={disabled || (!rpsActive && !draft.rpsBurst.trim())}
        hint={!rpsActive ? g(lang, 'uxBurstUnlockHint') : undefined}
        error={errors?.rpsBurst}
        onChange={(event) => onChange({ ...draft, rpsBurst: event.target.value })}
      />
      <Input
        type="text"
        inputMode="numeric"
        label={g(lang, 'trafficMaxConcurrent')}
        value={draft.maxConcurrent}
        disabled={disabled}
        error={errors?.maxConcurrent}
        onChange={(event) => onChange({ ...draft, maxConcurrent: event.target.value })}
      />
      <Input
        type="text"
        inputMode="numeric"
        label={g(lang, 'trafficMaxWsConnections')}
        value={draft.maxWsConnections}
        disabled={disabled}
        error={errors?.maxWsConnections}
        onChange={(event) => onChange({ ...draft, maxWsConnections: event.target.value })}
      />
      <div className={styles.inlineUnitGroup}>
        <Input
          type="text"
          inputMode="numeric"
          label={g(lang, 'uxBodyLimitLabel')}
          hint={g(lang, 'uxBodyLimitHint')}
          value={draft.bodyAmount}
          disabled={disabled}
          error={errors?.bodyAmount}
          onChange={(event) => onChange({ ...draft, bodyAmount: event.target.value })}
        />
        <div className="form-group">
          <label htmlFor={bodyUnitId} className={styles.fieldLabelRow}>
            {g(lang, 'uxWindowUnitLabel')}
          </label>
          <Select
            id={bodyUnitId}
            size="sm"
            value={draft.bodyUnit}
            options={byteUnitOptions}
            disabled={disabled}
            ariaLabel={g(lang, 'uxWindowUnitLabel')}
            onChange={(value) => onChange({ ...draft, bodyUnit: value as ByteUnit })}
          />
        </div>
      </div>
    </div>
  );
}

export function PolicyTrafficAdvancedEditor({
  draft,
  onChange,
  disabled = false,
  lang,
  errors,
}: {
  draft: PolicyTrafficDraft;
  onChange: (next: PolicyTrafficDraft) => void;
  disabled?: boolean;
  lang: string;
  errors?: Record<string, string>;
}) {
  const concurrencyConfigured = hasAnyConcurrency(draft);
  const queueLocked =
    !concurrencyConfigured && !draft.queueMaxDepth.trim() && !draft.queueTimeoutSec.trim();

  const updateModelLimit = (key: string, patch: Partial<ModelTrafficDraft>) => {
    onChange({
      ...draft,
      modelLimits: draft.modelLimits.map((item) =>
        item.key === key ? { ...item, ...patch } : item
      ),
    });
  };

  const addModelLimit = () => {
    if (draft.modelLimits.length >= MAX_MODEL_TRAFFIC_LIMITS || disabled) return;
    onChange({
      ...draft,
      modelLimits: [
        ...draft.modelLimits,
        {
          key: nextModelLimitKey(),
          model: '',
          rpm: '',
          burst: '',
          rps: '',
          rpsBurst: '',
          maxConcurrent: '',
        },
      ],
    });
  };

  return (
    <div className={styles.accessStack}>
      <div className={styles.accessSection}>
        <div className={styles.fieldHint}>
          {concurrencyConfigured ? g(lang, 'trafficQueueHelp') : g(lang, 'uxQueueUnlockHint')}
        </div>
        <div className={styles.trafficGrid}>
          <Input
            type="text"
            inputMode="numeric"
            label={g(lang, 'trafficQueueMaxDepth')}
            placeholder={`1–${MAX_POLICY_QUEUE_DEPTH}`}
            value={draft.queueMaxDepth}
            disabled={disabled || queueLocked}
            error={errors?.queueMaxDepth}
            onChange={(event) => onChange({ ...draft, queueMaxDepth: event.target.value })}
          />
          <Input
            type="text"
            inputMode="decimal"
            label={g(lang, 'uxQueueTimeoutSecLabel')}
            placeholder={g(lang, 'uxQueueTimeoutSecPlaceholder')}
            value={draft.queueTimeoutSec}
            disabled={disabled || queueLocked}
            error={errors?.queueTimeoutSec}
            onChange={(event) => onChange({ ...draft, queueTimeoutSec: event.target.value })}
          />
        </div>
      </div>

      <div className={styles.accessSection}>
        <div className={styles.accessSectionHeader}>
          <span className={styles.accessSectionTitle}>{g(lang, 'uxModelLimitsTitle')}</span>
          <Button
            type="button"
            variant="secondary"
            size="sm"
            disabled={disabled || draft.modelLimits.length >= MAX_MODEL_TRAFFIC_LIMITS}
            onClick={addModelLimit}
          >
            <span className={styles.inlineActions}>
              <IconPlus size={14} />
              <span>{g(lang, 'addModelLimit')}</span>
            </span>
          </Button>
        </div>
        <div className={styles.fieldHint}>{g(lang, 'uxModelLimitsHint')}</div>
        {errors?.modelLimits ? <div className={styles.fieldError}>{errors.modelLimits}</div> : null}

        <div className={styles.ruleList}>
          {draft.modelLimits.map((entry) => {
            const mRpmActive = isPositiveInt(entry.rpm);
            const mRpsActive = isPositiveInt(entry.rps);
            return (
              <div key={entry.key} className={styles.scheduleWindowItem}>
                <div className={styles.accessSectionHeader}>
                  <div style={{ flex: '1 1 200px' }}>
                    <Input
                      type="text"
                      label={g(lang, 'trafficModel')}
                      placeholder="gpt-4o"
                      value={entry.model}
                      disabled={disabled}
                      error={errors?.[`model:${entry.key}:model`]}
                      onChange={(event) =>
                        updateModelLimit(entry.key, { model: event.target.value })
                      }
                    />
                  </div>
                  <Button
                    type="button"
                    variant="ghost"
                    size="xs"
                    disabled={disabled}
                    aria-label={g(lang, 'removeModelLimit')}
                    onClick={() =>
                      onChange({
                        ...draft,
                        modelLimits: draft.modelLimits.filter((item) => item.key !== entry.key),
                      })
                    }
                  >
                    <IconTrash2 size={14} />
                  </Button>
                </div>

                <div className={styles.trafficModelGrid}>
                  <Input
                    type="text"
                    inputMode="numeric"
                    label={g(lang, 'unitRpm')}
                    value={entry.rpm}
                    disabled={disabled}
                    error={errors?.[`model:${entry.key}:rpm`]}
                    onChange={(event) => updateModelLimit(entry.key, { rpm: event.target.value })}
                  />
                  <Input
                    type="text"
                    inputMode="numeric"
                    label={g(lang, 'unitBurst')}
                    value={entry.burst}
                    disabled={disabled || (!mRpmActive && !entry.burst.trim())}
                    error={errors?.[`model:${entry.key}:burst`]}
                    onChange={(event) => updateModelLimit(entry.key, { burst: event.target.value })}
                  />
                  <Input
                    type="text"
                    inputMode="numeric"
                    label={g(lang, 'unitRps')}
                    value={entry.rps}
                    disabled={disabled}
                    error={errors?.[`model:${entry.key}:rps`]}
                    onChange={(event) => updateModelLimit(entry.key, { rps: event.target.value })}
                  />
                  <Input
                    type="text"
                    inputMode="numeric"
                    label={g(lang, 'unitRpsBurst')}
                    value={entry.rpsBurst}
                    disabled={disabled || (!mRpsActive && !entry.rpsBurst.trim())}
                    error={errors?.[`model:${entry.key}:rpsBurst`]}
                    onChange={(event) =>
                      updateModelLimit(entry.key, { rpsBurst: event.target.value })
                    }
                  />
                  <Input
                    type="text"
                    inputMode="numeric"
                    label={g(lang, 'unitConcurrency')}
                    value={entry.maxConcurrent}
                    disabled={disabled}
                    error={errors?.[`model:${entry.key}:maxConcurrent`]}
                    onChange={(event) =>
                      updateModelLimit(entry.key, { maxConcurrent: event.target.value })
                    }
                  />
                </div>
              </div>
            );
          })}
        </div>
      </div>
    </div>
  );
}
