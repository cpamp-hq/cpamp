import {
  IconCheck,
  IconChevronRight,
  IconKey,
  IconPlugin,
  IconSatellite,
} from '@/components/ui/icons';
import styles from '../OAuthPage.module.scss';

export type ProviderTileStatus = 'idle' | 'waiting' | 'success' | 'error';

export interface ProviderTileProps {
  domId?: string;
  icon?: string;
  title: string;
  subtitle: string;
  status?: ProviderTileStatus;
  statusText?: string;
  highlighted?: boolean;
  disabled?: boolean;
  extension?: boolean;
  extensionLabel?: string;
  onClick: () => void;
  proxyDisplayText?: string;
  proxyActive?: boolean;
  proxyActionLabel?: string;
  proxyActionTitle?: string;
  proxyTestId?: string;
  onConfigureProxy?: () => void;
}

export function ProviderTile({
  domId,
  icon,
  title,
  subtitle,
  status = 'idle',
  statusText,
  highlighted = false,
  disabled = false,
  extension = false,
  extensionLabel,
  onClick,
  proxyDisplayText,
  proxyActive = false,
  proxyActionLabel,
  proxyActionTitle,
  proxyTestId,
  onConfigureProxy,
}: ProviderTileProps) {
  const stateClasses = [
    status === 'waiting' ? styles.tileWaiting : '',
    status === 'success' ? styles.tileSuccess : '',
    status === 'error' ? styles.tileError : '',
    highlighted ? styles.tileHighlighted : '',
  ]
    .filter(Boolean)
    .join(' ');

  const mainButtonContent = (
    <>
      <span className={styles.tileIconWrap} aria-hidden="true">
        {icon ? (
          <img src={icon} alt="" className={styles.tileIcon} />
        ) : (
          <IconKey size={18} className={styles.tileFallbackIcon} />
        )}
      </span>

      <span className={styles.tileBody}>
        <span className={styles.tileTitleRow}>
          <span className={styles.tileTitle}>{title}</span>
          {extension ? (
            <span
              className={styles.tileExtensionBadge}
              title={extensionLabel}
              aria-label={extensionLabel}
            >
              <IconPlugin size={11} />
            </span>
          ) : null}
        </span>
        <span className={styles.tileMeta}>
          {status === 'waiting' && (
            <>
              <span className={styles.statusDotWaiting} aria-hidden="true" />
              <span className={styles.statusTextWaiting}>{statusText || subtitle}</span>
            </>
          )}
          {status === 'success' && (
            <>
              <IconCheck size={12} className={styles.statusIconSuccess} aria-hidden="true" />
              <span className={styles.statusTextSuccess}>{statusText || subtitle}</span>
            </>
          )}
          {status === 'error' && (
            <>
              <span className={styles.statusDotError} aria-hidden="true" />
              <span className={styles.statusTextError}>{statusText || subtitle}</span>
            </>
          )}
          {status === 'idle' && <span className={styles.tileSubtitle}>{subtitle}</span>}
        </span>
      </span>

      <span className={styles.tileTrailing} aria-hidden="true">
        <IconChevronRight size={15} />
      </span>
    </>
  );

  if (!onConfigureProxy) {
    return (
      <div id={domId} className={styles.tileAnchor}>
        <button
          type="button"
          className={[styles.tile, stateClasses].filter(Boolean).join(' ')}
          disabled={disabled}
          onClick={onClick}
          aria-label={title}
        >
          {mainButtonContent}
        </button>
      </div>
    );
  }

  return (
    <div id={domId} className={styles.tileAnchor}>
      <div className={[styles.tileCard, stateClasses].filter(Boolean).join(' ')}>
        <button
          type="button"
          className={styles.tileMainButton}
          disabled={disabled}
          onClick={onClick}
          aria-label={title}
        >
          {mainButtonContent}
        </button>
        <button
          type="button"
          className={[styles.tileProxyButton, proxyActive ? styles.tileProxyButtonActive : '']
            .filter(Boolean)
            .join(' ')}
          disabled={disabled}
          onClick={onConfigureProxy}
          aria-label={proxyActionLabel}
          title={proxyActionTitle}
          data-testid={proxyTestId}
        >
          <IconSatellite size={12} className={styles.tileProxyIcon} aria-hidden="true" />
          <span className={styles.tileProxyText}>{proxyDisplayText}</span>
        </button>
      </div>
    </div>
  );
}
