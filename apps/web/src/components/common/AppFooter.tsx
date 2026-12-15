import {
  Component,
  useCallback,
  useRef,
  useState,
  type ComponentType,
  type ReactNode,
} from 'react';
import {
  APP_AUTHOR_URL,
  APP_REPOSITORY_URL,
  resolveAppFooterVersion,
} from './appFooterMeta';
import {
  appFooterLicenseText,
  useAppFooterLicenseLanguage,
} from '@/i18n/appFooterLicense';
import type { LicenseNoticesDialogProps } from './LicenseNoticesDialog';
import styles from './AppFooter.module.scss';

// Lazy-load the offline notice dialog so Full Web bootstrap does not ship the
// third-party notice table in its initial chunk. Panel Lite disables code
// splitting and inlines this module directly into management.html.
//
// The load is retryable: `React.lazy()` caches a rejected promise forever,
// which would leave the trigger permanently dead after a transient chunk load
// failure. Instead we call `import('./LicenseNoticesDialog')` from the click
// handler, cache only a resolved component, and retry on the next click after
// a failure. The static literal specifier keeps Vite/Rolldown splitting
// `LicenseNoticesDialog.tsx` into its own manifest entry.
// Static import cannot be used: this is the code-splitting boundary the
// Full Web bootstrap budget and Panel Lite single-file build depend on.
type LicenseNoticesDialogComponent = ComponentType<LicenseNoticesDialogProps>;

let resolvedDialogModule: LicenseNoticesDialogComponent | undefined;

const loadLicenseNoticesDialog = async (): Promise<LicenseNoticesDialogComponent> => {
  if (resolvedDialogModule) return resolvedDialogModule;
  const module = await import('./LicenseNoticesDialog');
  resolvedDialogModule = module.default ?? module.LicenseNoticesDialog;
  return resolvedDialogModule;
};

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
  const [dialogComponent, setDialogComponent] = useState<LicenseNoticesDialogComponent | null>(
    null
  );
  const loadInFlightRef = useRef(false);
  const language = useAppFooterLicenseLanguage();
  const rawVersion =
    version ?? (typeof __APP_VERSION__ !== 'undefined' ? __APP_VERSION__ : undefined);
  const versionMeta = resolveAppFooterVersion(rawVersion);

  const handleClose = useCallback(() => setLicenseOpen(false), []);

  const handleOpenLicense = useCallback(() => {
    if (loadInFlightRef.current) return;
    if (dialogComponent) {
      setLicenseOpen(true);
      return;
    }
    loadInFlightRef.current = true;
    loadLicenseNoticesDialog()
      .then((component) => {
        setDialogComponent(() => component);
        setLicenseOpen(true);
      })
      .catch(() => {
        // Transient chunk load failure: stay closed without crashing the page
        // and allow the next click to perform a fresh `import()`.
      })
      .finally(() => {
        loadInFlightRef.current = false;
      });
  }, [dialogComponent]);

  const handleDialogError = useCallback(() => {
    // Drop the cached component so a render-time failure can also be retried.
    resolvedDialogModule = undefined;
    setDialogComponent(null);
    setLicenseOpen(false);
  }, []);

  const Dialog = dialogComponent;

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
          onClick={handleOpenLicense}
        >
          {appFooterLicenseText('trigger', undefined, language)}
        </button>
      </p>
      {licenseOpen && Dialog ? (
        <LicenseDialogErrorBoundary onError={handleDialogError}>
          <Dialog open={licenseOpen} onClose={handleClose} />
        </LicenseDialogErrorBoundary>
      ) : null}
    </footer>
  );
}
