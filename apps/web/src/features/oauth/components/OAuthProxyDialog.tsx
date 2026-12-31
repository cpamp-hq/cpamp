import { useCallback, useRef, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { Button } from '@/components/ui/Button';
import { Input } from '@/components/ui/Input';
import { Modal } from '@/components/ui/Modal';
import {
  IconExternalLink,
  IconInfo,
  IconKey,
  IconSatellite,
} from '@/components/ui/icons';
import { ProxyUrlLabSlot } from '@/features/labs/proxyDirectorySlot';
import {
  hasOAuthProxyCredentials,
  maskOAuthProxyUrl,
  validateOAuthProxyUrl,
} from '../oauthProxy';
import { resolveThemedIcon, type OAuthProviderCard } from '../providers';
import styles from '../OAuthPage.module.scss';

export interface OAuthProxyDialogProps {
  card: OAuthProviderCard | null;
  initialProxyUrl?: string;
  theme: 'light' | 'dark';
  connected: boolean;
  onStartWithProxy: (proxyUrl: string) => void;
  onClose: () => void;
}

export function OAuthProxyDialog({
  card,
  initialProxyUrl = '',
  theme,
  connected,
  onStartWithProxy,
  onClose,
}: OAuthProxyDialogProps) {
  const { t } = useTranslation();
  const [draft, setDraft] = useState(() => initialProxyUrl);
  const [validationErrorKey, setValidationErrorKey] = useState<string | null>(null);
  const [closing, setClosing] = useState(false);
  const closingRef = useRef(false);
  const bodyRef = useRef<HTMLDivElement | null>(null);

  const handleChange = useCallback((nextValue: string) => {
    if (closingRef.current) return;
    setDraft(nextValue);
    setValidationErrorKey(null);
  }, []);

  const handleCancel = useCallback(() => {
    if (closingRef.current) return;
    closingRef.current = true;
    setClosing(true);
    setDraft('');
    setValidationErrorKey(null);
    onClose();
  }, [onClose]);

  const handleSubmit = useCallback(() => {
    if (closingRef.current || closing || !connected) return;
    if (bodyRef.current?.closest?.('.modal-closing')) return;
    const result = validateOAuthProxyUrl(draft);
    if (!result.ok) {
      setValidationErrorKey(result.errorKey);
      return;
    }
    closingRef.current = true;
    setClosing(true);
    onStartWithProxy(result.normalized);
  }, [closing, connected, draft, onStartWithProxy]);

  if (!card) {
    return (
      <Modal open={false} onClose={handleCancel} title="" width={500}>
        {null}
      </Modal>
    );
  }

  const iconSrc =
    card.kind === 'builtin'
      ? resolveThemedIcon(card.icon, theme)
      : theme === 'dark'
        ? card.iconDark || card.icon
        : card.icon;
  const providerLabel =
    card.kind === 'builtin'
      ? typeof card.label === 'string'
        ? card.label
        : t(card.label.key)
      : card.title;
  const trimmedDraft = draft.trim();
  const hasCredentials = hasOAuthProxyCredentials(draft);
  const maskedPreview = trimmedDraft ? maskOAuthProxyUrl(trimmedDraft) : '';
  const errorText = validationErrorKey ? t(validationErrorKey) : undefined;
  const controlsDisabled = !connected || closing;

  const modalTitle = (
    <div className={styles.dialogHeader}>
      <span className={styles.dialogIconWrap} aria-hidden="true">
        {iconSrc ? (
          <img src={iconSrc} alt="" className={styles.dialogIcon} />
        ) : (
          <IconKey size={18} className={styles.tileFallbackIcon} />
        )}
      </span>
      <div className={styles.dialogHeaderText}>
        <span className={styles.dialogTitle}>
          {t('auth_login.proxy_dialog_title', { provider: providerLabel })}
        </span>
        <span className={styles.dialogSubtitle}>{t('auth_login.proxy_dialog_subtitle')}</span>
      </div>
    </div>
  );

  const modalFooter = (
    <div className={styles.proxyDialogFooter}>
      <div className={styles.proxyDialogFooterLeft}>
        {trimmedDraft ? (
          <Button
            variant="ghost"
            size="sm"
            disabled={closing}
            onClick={() => handleChange('')}
            data-testid="oauth-proxy-clear-button"
          >
            {t('auth_login.proxy_clear_to_follow_cpa')}
          </Button>
        ) : null}
      </div>
      <div className={styles.dialogFooterActions}>
        <Button
          variant="secondary"
          size="sm"
          disabled={closing}
          onClick={handleCancel}
          data-testid="oauth-proxy-cancel-button"
        >
          {t('common.cancel')}
        </Button>
        <Button
          variant="primary"
          size="sm"
          onClick={handleSubmit}
          disabled={controlsDisabled}
          data-testid="oauth-proxy-start-button"
        >
          <IconExternalLink size={14} />
          <span>
            {trimmedDraft
              ? t('auth_login.proxy_start_with_proxy')
              : t('auth_login.proxy_start_follow_cpa')}
          </span>
        </Button>
      </div>
    </div>
  );

  return (
    <Modal open onClose={handleCancel} title={modalTitle} footer={modalFooter} width={500}>
      <div ref={bodyRef} className={styles.proxyDialogBody}>
        <div className={styles.proxyScopeNotice}>
          <IconInfo size={14} className={styles.proxyScopeNoticeIcon} aria-hidden="true" />
          <span>{t('auth_login.proxy_scope_notice')}</span>
        </div>

        <ProxyUrlLabSlot
          instanceKey={`oauth:${card.id}`}
          value={draft}
          onChange={handleChange}
          allowCredentials
          allowEmptyGlobalFallback
          allowDirect={false}
          label={t('auth_login.proxy_input_label')}
          placeholder={t('auth_login.proxy_input_placeholder')}
          helperText={t('auth_login.proxy_input_hint')}
          error={errorText}
          disabled={controlsDisabled}
          fallback={
            <Input
              label={t('auth_login.proxy_input_label')}
              value={draft}
              onChange={(event) => handleChange(event.target.value)}
              placeholder={t('auth_login.proxy_input_placeholder')}
              hint={t('auth_login.proxy_input_hint')}
              error={errorText}
              disabled={controlsDisabled}
              type={hasCredentials ? 'password' : 'text'}
              autoComplete={hasCredentials ? 'new-password' : 'off'}
              spellCheck={false}
              data-testid="oauth-proxy-input"
            />
          }
        />

        {hasCredentials && maskedPreview ? (
          <div className={styles.proxyMaskedPreview} data-testid="oauth-proxy-masked-preview">
            <IconSatellite size={13} aria-hidden="true" />
            <code className={styles.proxyMaskedPreviewUrl}>{maskedPreview}</code>
            <span className={styles.proxyCredBadge}>
              <IconKey size={11} aria-hidden="true" />
              <span>{t('auth_login.proxy_credentials_hidden')}</span>
            </span>
          </div>
        ) : null}

        <p className={styles.proxyBrowserHint}>{t('auth_login.proxy_browser_network_hint')}</p>
      </div>
    </Modal>
  );
}
