import { useCallback, useEffect, useMemo, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { DrawerSectionCard } from '@/components/common/WorkspaceDrawer';
import { QuotaProgressBar } from '@/features/accounts/components/QuotaProgressBar';
import { RelativeTime } from '@/features/accounts/components/RelativeTime';
import { GlmResetCards } from '@/features/accounts/components/accountDetail/GlmResetCards';
import { buildConfiguredGlmWindows } from '@/features/accounts/model/configuredGlmAccount';
import { useAuthStore } from '@/stores/useAuthStore';
import type { OpenAIProviderConfig } from '@/types';
import { maskApiKey } from '@/utils/format';
import { fetchGlmQuota, type GlmQuotaData } from '@/utils/quota/providerRequests';
import { GLM_API_HOSTS } from '@/utils/quota/constants';
import { IconChartLine } from '@/components/ui/icons';
import styles from './GlmQuotaPanel.module.scss';

const supportsGlmQuota = (baseUrl: string | undefined): boolean => {
  try {
    const url = new URL(baseUrl ?? '');
    return url.protocol === 'https:' && (GLM_API_HOSTS as readonly string[]).includes(url.hostname);
  } catch {
    return false;
  }
};

const HIGH_THRESHOLD = 70;
const MEDIUM_THRESHOLD = 30;

type QuotaState = { data?: GlmQuotaData; error?: string; observedAtMs: number };

function KeyQuota({
  provider,
  authIndex,
  apiKey,
  disabled,
  onReset,
}: {
  provider: OpenAIProviderConfig;
  authIndex: string;
  apiKey: string;
  disabled: boolean;
  onReset: () => void;
}) {
  const { t, i18n } = useTranslation();
  const apiBase = useAuthStore((state) => state.apiBase);
  const managementKey = useAuthStore((state) => state.managementKey);
  const scope = useMemo(() => ({ apiBase, managementKey }), [apiBase, managementKey]);
  const [refresh, setRefresh] = useState(0);
  const [quota, setQuota] = useState<QuotaState>();
  const [resetBusy, setResetBusy] = useState(false);

  useEffect(() => {
    let active = true;
    fetchGlmQuota({ name: provider.name, authIndex, baseUrl: provider.baseUrl }, t, scope)
      .then((data) => {
        if (active) setQuota({ data, observedAtMs: Date.now() });
      })
      .catch((cause) => {
        if (active) {
          setQuota({
            error: cause instanceof Error ? cause.message : t('common.unknown_error'),
            observedAtMs: Date.now(),
          });
        }
      });
    return () => {
      active = false;
    };
  }, [provider.name, provider.baseUrl, authIndex, scope, t, refresh]);

  const windows = useMemo(
    () => buildConfiguredGlmWindows(quota?.data, t, quota?.observedAtMs),
    [quota, t]
  );

  return (
    <div className={styles.keyBlock}>
      <div className={styles.keyHeader}>
        <span className={styles.keyName}>{maskApiKey(apiKey)}</span>
        {quota?.data?.plan ? <span className={styles.plan}>{quota.data.plan}</span> : null}
      </div>
      {quota?.error ? (
        <p className={styles.error} role="alert">
          {quota.error}
        </p>
      ) : null}
      {windows.length === 0 && !quota?.error ? (
        <p className={styles.muted}>{t('glm_quota.empty_windows')}</p>
      ) : null}
      {windows.map((window) => (
        <div key={window.key} className={styles.window}>
          <div className={styles.windowHeader}>
            <span>{window.label}</span>
            <span className={styles.amount}>{window.amountLabel}</span>
          </div>
          <QuotaProgressBar
            percent={window.usedPercent}
            highThreshold={HIGH_THRESHOLD}
            mediumThreshold={MEDIUM_THRESHOLD}
          />
          <div className={styles.windowFooter}>
            <span>
              {t('glm_quota.used')}:{' '}
              {window.usedPercent === null ? '-' : `${Math.round(window.usedPercent)}%`}
            </span>
            <span>
              <RelativeTime timestamp={window.resetAtMs} locale={i18n.language} fallback="-" />
            </span>
          </div>
        </div>
      ))}
      <GlmResetCards
        authIndex={authIndex}
        baseUrl={provider.baseUrl}
        scope={scope}
        disabled={disabled || resetBusy}
        onBusyChange={setResetBusy}
        onReset={() => {
          setRefresh((value) => value + 1);
          onReset();
        }}
      />
    </div>
  );
}

export function GlmQuotaPanel({
  provider,
  disabled = false,
}: {
  provider: OpenAIProviderConfig;
  disabled?: boolean;
}) {
  const { t } = useTranslation();
  const [refresh, setRefresh] = useState(0);
  const entries = useMemo(
    () => (provider.apiKeyEntries ?? []).filter((entry) => Boolean(entry.authIndex?.trim())),
    [provider.apiKeyEntries]
  );
  const handleReset = useCallback(() => setRefresh((value) => value + 1), []);

  if (!supportsGlmQuota(provider.baseUrl) || entries.length === 0) return null;

  return (
    <DrawerSectionCard
      variant="default"
      icon={<IconChartLine size={15} />}
      title={t('glm_quota.title')}
      headingLevel="h3"
    >
      <div className={styles.panel}>
        {entries.map((entry) => (
          <KeyQuota
            key={`${entry.authIndex}:${refresh}`}
            provider={provider}
            authIndex={entry.authIndex ?? ''}
            apiKey={entry.apiKey ?? ''}
            disabled={disabled}
            onReset={handleReset}
          />
        ))}
      </div>
    </DrawerSectionCard>
  );
}

export { supportsGlmQuota };
