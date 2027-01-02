import { useState } from 'react';
import { Button } from '@/components/ui/Button';
import { Input } from '@/components/ui/Input';
import { IconChevronDown, IconChevronUp, IconPlus, IconTrash2 } from '@/components/ui/icons';
import { governanceText } from '@/i18n/governanceWorkspace';
import { nextClientKey, type ModelTrafficDraft, type TrafficDraft } from '../governanceModel';
import styles from '../governance.module.scss';

export interface TrafficFieldsProps {
  lang: string;
  value: TrafficDraft;
  onChange: (next: TrafficDraft) => void;
  error?: string;
  disabled?: boolean;
}

export function TrafficFields({
  lang,
  value,
  onChange,
  error,
  disabled = false,
}: TrafficFieldsProps) {
  const hasAdvanced = Boolean(
    value.burst ||
      value.rps ||
      value.rpsBurst ||
      value.maxWsConnections ||
      value.queueMaxDepth ||
      value.queueTimeoutMs ||
      value.modelLimits.length > 0
  );
  const [showAdvanced, setShowAdvanced] = useState(hasAdvanced);

  function patch(partial: Partial<TrafficDraft>) {
    onChange({ ...value, ...partial });
  }

  function addModelLimit() {
    const next: ModelTrafficDraft = {
      clientKey: nextClientKey('ml'),
      model: '',
      rpm: '30',
      burst: '',
      rps: '',
      rpsBurst: '',
      maxConcurrent: '',
    };
    patch({ modelLimits: [...value.modelLimits, next] });
  }

  function updateModelLimit(clientKey: string, partial: Partial<ModelTrafficDraft>) {
    patch({
      modelLimits: value.modelLimits.map((item) =>
        item.clientKey === clientKey ? { ...item, ...partial } : item
      ),
    });
  }

  function removeModelLimit(clientKey: string) {
    patch({
      modelLimits: value.modelLimits.filter((item) => item.clientKey !== clientKey),
    });
  }

  return (
    <div className={styles.moduleBody}>
      <div className={styles.ruleGridThree}>
        <div className={styles.fieldGroup}>
          <span className={styles.fieldLabel}>{governanceText(lang, 'fieldRpm')}</span>
          <Input
            type="text"
            inputMode="numeric"
            value={value.rpm}
            disabled={disabled}
            placeholder={governanceText(lang, 'placeholderUnlimited')}
            aria-label={governanceText(lang, 'fieldRpm')}
            onChange={(e) => patch({ rpm: e.target.value })}
          />
        </div>
        <div className={styles.fieldGroup}>
          <span className={styles.fieldLabel}>{governanceText(lang, 'fieldMaxConcurrent')}</span>
          <Input
            type="text"
            inputMode="numeric"
            value={value.maxConcurrent}
            disabled={disabled}
            placeholder={governanceText(lang, 'placeholderUnlimited')}
            aria-label={governanceText(lang, 'fieldMaxConcurrent')}
            onChange={(e) => patch({ maxConcurrent: e.target.value })}
          />
        </div>
        <div className={styles.fieldGroup}>
          <span className={styles.fieldLabel}>{governanceText(lang, 'fieldMaxBodyMb')}</span>
          <Input
            type="text"
            inputMode="decimal"
            value={value.maxBodyMb}
            disabled={disabled}
            placeholder={governanceText(lang, 'placeholderUnlimited')}
            aria-label={governanceText(lang, 'fieldMaxBodyMb')}
            onChange={(e) => patch({ maxBodyMb: e.target.value })}
          />
        </div>
      </div>

      <button
        type="button"
        className={styles.expandLink}
        onClick={() => setShowAdvanced((v) => !v)}
      >
        {showAdvanced ? <IconChevronUp size={14} /> : <IconChevronDown size={14} />}
        {governanceText(lang, showAdvanced ? 'advancedTrafficHide' : 'advancedTrafficShow')}
      </button>

      {showAdvanced ? (
        <>
          <div className={styles.ruleGridThree}>
            <div className={styles.fieldGroup}>
              <span className={styles.fieldLabel}>{governanceText(lang, 'fieldBurst')}</span>
              <Input
                type="text"
                inputMode="numeric"
                value={value.burst}
                disabled={disabled}
                placeholder={governanceText(lang, 'placeholderUnlimited')}
                aria-label={governanceText(lang, 'fieldBurst')}
                onChange={(e) => patch({ burst: e.target.value })}
              />
            </div>
            <div className={styles.fieldGroup}>
              <span className={styles.fieldLabel}>{governanceText(lang, 'fieldRps')}</span>
              <Input
                type="text"
                inputMode="numeric"
                value={value.rps}
                disabled={disabled}
                placeholder={governanceText(lang, 'placeholderUnlimited')}
                aria-label={governanceText(lang, 'fieldRps')}
                onChange={(e) => patch({ rps: e.target.value })}
              />
            </div>
            <div className={styles.fieldGroup}>
              <span className={styles.fieldLabel}>{governanceText(lang, 'fieldRpsBurst')}</span>
              <Input
                type="text"
                inputMode="numeric"
                value={value.rpsBurst}
                disabled={disabled}
                placeholder={governanceText(lang, 'placeholderUnlimited')}
                aria-label={governanceText(lang, 'fieldRpsBurst')}
                onChange={(e) => patch({ rpsBurst: e.target.value })}
              />
            </div>
            <div className={styles.fieldGroup}>
              <span className={styles.fieldLabel}>{governanceText(lang, 'fieldMaxWs')}</span>
              <Input
                type="text"
                inputMode="numeric"
                value={value.maxWsConnections}
                disabled={disabled}
                placeholder={governanceText(lang, 'placeholderUnlimited')}
                aria-label={governanceText(lang, 'fieldMaxWs')}
                onChange={(e) => patch({ maxWsConnections: e.target.value })}
              />
            </div>
            <div className={styles.fieldGroup}>
              <span className={styles.fieldLabel}>{governanceText(lang, 'fieldQueueDepth')}</span>
              <Input
                type="text"
                inputMode="numeric"
                value={value.queueMaxDepth}
                disabled={disabled}
                placeholder={governanceText(lang, 'placeholderUnlimited')}
                aria-label={governanceText(lang, 'fieldQueueDepth')}
                onChange={(e) => patch({ queueMaxDepth: e.target.value })}
              />
            </div>
            <div className={styles.fieldGroup}>
              <span className={styles.fieldLabel}>
                {governanceText(lang, 'fieldQueueTimeoutMs')}
              </span>
              <Input
                type="text"
                inputMode="numeric"
                value={value.queueTimeoutMs}
                disabled={disabled}
                placeholder={governanceText(lang, 'placeholderUnlimited')}
                aria-label={governanceText(lang, 'fieldQueueTimeoutMs')}
                onChange={(e) => patch({ queueTimeoutMs: e.target.value })}
              />
            </div>
          </div>
          <span className={styles.fieldHint}>{governanceText(lang, 'queueHint')}</span>

          <div className={styles.fieldGroup}>
            <span className={styles.fieldLabel}>{governanceText(lang, 'perModelTrafficLabel')}</span>
            <div className={styles.ruleList}>
              {value.modelLimits.map((ml) => (
                <div key={ml.clientKey} className={styles.ruleItem}>
                  <div className={styles.ruleGridThree}>
                    <div className={styles.fieldGroup}>
                      <Input
                        type="text"
                        value={ml.model}
                        disabled={disabled}
                        placeholder={governanceText(lang, 'modelTrafficNamePlaceholder')}
                        onChange={(e) => updateModelLimit(ml.clientKey, { model: e.target.value })}
                      />
                    </div>
                    <div className={styles.fieldGroup}>
                      <Input
                        type="text"
                        inputMode="numeric"
                        value={ml.rpm}
                        disabled={disabled}
                        placeholder="RPM"
                        onChange={(e) => updateModelLimit(ml.clientKey, { rpm: e.target.value })}
                      />
                    </div>
                    <div className={styles.inlineInputRow}>
                      <Input
                        type="text"
                        inputMode="numeric"
                        value={ml.maxConcurrent}
                        disabled={disabled}
                        placeholder={governanceText(lang, 'fieldMaxConcurrent')}
                        onChange={(e) =>
                          updateModelLimit(ml.clientKey, { maxConcurrent: e.target.value })
                        }
                      />
                      <Button
                        type="button"
                        variant="ghost"
                        size="xs"
                        iconOnly
                        disabled={disabled}
                        onClick={() => removeModelLimit(ml.clientKey)}
                        aria-label={governanceText(lang, 'removeRule')}
                      >
                        <IconTrash2 size={14} />
                      </Button>
                    </div>
                  </div>
                </div>
              ))}
              <div>
                <Button
                  type="button"
                  variant="secondary"
                  size="xs"
                  disabled={disabled || value.modelLimits.length >= 32}
                  onClick={addModelLimit}
                >
                  <IconPlus size={14} />
                  {governanceText(lang, 'addModelTraffic')}
                </Button>
              </div>
            </div>
          </div>
        </>
      ) : null}

      {error ? (
        <span className={styles.fieldError} role="alert">
          {error}
        </span>
      ) : null}
    </div>
  );
}
