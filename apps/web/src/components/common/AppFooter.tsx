import { Component, lazy, Suspense, useCallback, useState, type ReactNode } from 'react';
import {
  APP_AUTHOR_URL,
  APP_REPOSITORY_URL,
  resolveAppFooterVersion,
} from './appFooterMeta';
import {
  appFooterLicenseText,
  useAppFooterLicenseLanguage,
} from '@/i18n/appFooterLicense';
import styles from './AppFooter.module.scss';

// Lazy-load the offline notice dialog so Full Web bootstrap does not ship the
// third-party notice table in its initial chunk. Panel Lite disables code
// splitting and inlines this module directly into management.html.
const LicenseNoticesDialog = lazy(() => import('./LicenseNoticesDialog'));

interface LicenseDialogErrorBoundaryProps {
  onError: () => void;
  children: ReactNode;
}

class LicenseDialogErrorBoundary extends Component<
  LicenseDialogErrorBoundaryProps,
  { hasError: boolean }
> {
  state = { hasError: false };

  static getDerivedStateFromError(): { hasError: boolean } {
    return { hasError: true };
  }

  componentDidCatch(): void {
    this.props.onError();
  }

  render(): ReactNode {
    return this.state.hasError ? null : this.props.children;
  }
}

export interface AppFooterProps {
  version?: string;
  compact?: boolean;
  className?: string;
}

export function AppFooter({ version, compact = false, className = '' }: AppFooterProps) {
  const [licenseOpen, setLicenseOpen] = useState(false);
  const language = useAppFooterLicenseLanguage();
  const rawVersion =
    version ?? (typeof __APP_VERSION__ !== 'undefined' ? __APP_VERSION__ : undefined);
  const versionMeta = resolveAppFooterVersion(rawVersion);
  const handleClose = useCallback(() => setLicenseOpen(false), []);

  return (
    <footer
      className={[styles.footer, compact ? styles.compact : '', className].filter(Boolean).join(' ')}
      data-testid="app-footer"
    >
      <p className={styles.text}>
        <a
          className={styles.link}
          href={APP_REPOSITORY_URL}
          target="_blank"
          rel="noopener noreferrer"
        >
          CPAMP
        </a>
        {' '}
        <a
          className={styles.link}
          href={versionMeta.href}
          target="_blank"
          rel="noopener noreferrer"
          title={versionMeta.title}
        >
          {versionMeta.label}
        </a>
        {' '}
        <span>Designed by</span>
        {' '}
        <a
          className={styles.link}
          href={APP_AUTHOR_URL}
          target="_blank"
          rel="noopener noreferrer"
        >
          Seakee
        </a>
        {' '}
        <button
          type="button"
          className={`${styles.link} ${styles.licenseTrigger}`}
          aria-haspopup="dialog"
          aria-expanded={licenseOpen}
          data-testid="license-notices-trigger"
          onClick={() => setLicenseOpen(true)}
        >
          {appFooterLicenseText('trigger', undefined, language)}
        </button>
      </p>
      {licenseOpen ? (
        <LicenseDialogErrorBoundary onError={handleClose}>
          <Suspense fallback={null}>
            <LicenseNoticesDialog open={licenseOpen} onClose={handleClose} />
          </Suspense>
        </LicenseDialogErrorBoundary>
      ) : null}
    </footer>
  );
}
