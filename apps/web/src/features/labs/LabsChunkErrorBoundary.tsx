import {
  Component,
  createElement,
  useCallback,
  useEffect,
  useState,
  type ComponentType,
  type ErrorInfo,
  type ReactNode,
} from 'react';
import { useTranslation } from 'react-i18next';
import { Button } from '@/components/ui/Button';
import { IconRefreshCw, IconTriangleAlert } from '@/components/ui/icons';
import styles from './LabsRouteGate.module.scss';

interface LabsChunkErrorBoundaryInnerProps {
  readonly resetKey: string;
  readonly title: string;
  readonly description: string;
  readonly retryLabel: string;
  readonly onRetry?: () => void;
  readonly children: ReactNode;
}

interface LabsChunkErrorBoundaryState {
  readonly hasError: boolean;
}

class LabsChunkErrorBoundaryInner extends Component<
  LabsChunkErrorBoundaryInnerProps,
  LabsChunkErrorBoundaryState
> {
  state: LabsChunkErrorBoundaryState = { hasError: false };

  static getDerivedStateFromError(): LabsChunkErrorBoundaryState {
    return { hasError: true };
  }

  componentDidUpdate(prevProps: LabsChunkErrorBoundaryInnerProps): void {
    if (this.state.hasError && prevProps.resetKey !== this.props.resetKey) {
      this.props.onRetry?.();
      this.setState({ hasError: false });
    }
  }

  componentDidCatch(_error: Error, _info: ErrorInfo): void {
    // Keep the Console shell and retained route panels mounted.
  }

  render(): ReactNode {
    if (this.state.hasError) {
      return (
        <div className={styles.page} data-testid="labs-chunk-error">
          <section className={styles.surfaceCard} role="alert">
            <div className={`${styles.iconTile} ${styles.iconTileDanger}`} aria-hidden="true">
              <IconTriangleAlert size={22} />
            </div>
            <div className={styles.headingBlock}>
              <h3 className={styles.title}>{this.props.title}</h3>
              <p className={styles.description}>{this.props.description}</p>
            </div>
            <div className={styles.actions}>
              <Button
                variant="primary"
                size="sm"
                onClick={() => {
                  // Route-local recovery only: trigger a fresh chunk load without
                  // reloading the page and discarding retained Key/Gateway drafts.
                  this.props.onRetry?.();
                  this.setState({ hasError: false });
                }}
              >
                <IconRefreshCw size={15} />
                {this.props.retryLabel}
              </Button>
            </div>
          </section>
        </div>
      );
    }
    return this.props.children;
  }
}

/**
 * Route-local ErrorBoundary around the lazy-loaded Labs chunk in LegacyConsolePage.
 * Prevents a chunk download or parse error from tearing down MainLayout or
 * retained sibling panels (Key / Gateway drafts and one-time key secrets).
 */
export function LabsChunkErrorBoundary({
  resetKey,
  onRetry,
  children,
}: {
  readonly resetKey: string;
  readonly onRetry?: () => void;
  readonly children: ReactNode;
}) {
  const { t } = useTranslation();
  return (
    <LabsChunkErrorBoundaryInner
      resetKey={resetKey}
      onRetry={onRetry}
      title={t('labs.chunk_error.title', { defaultValue: 'Unable to load Labs view' })}
      description={t('labs.chunk_error.description', {
        defaultValue:
          'The Labs route bundle failed to load. Your other Console workspaces remain intact; retry or reload the page.',
      })}
      retryLabel={t('common.retry', { defaultValue: 'Retry' })}
    >
      {children}
    </LabsChunkErrorBoundaryInner>
  );
}

interface LabsLazyChunkState<P extends object> {
  readonly attempt: number;
  readonly loaded: ComponentType<P> | null;
  readonly error: unknown;
}

function LabsLazyChunkContent<P extends object>({
  attempt,
  load,
  componentProps,
  fallback,
}: {
  readonly attempt: number;
  readonly load: () => Promise<ComponentType<P>>;
  readonly componentProps: P;
  readonly fallback: ReactNode;
}) {
  const [state, setState] = useState<LabsLazyChunkState<P>>({
    attempt: -1,
    loaded: null,
    error: null,
  });

  useEffect(() => {
    let cancelled = false;
    void load().then(
      (loaded) => {
        if (!cancelled) {
          setState({ attempt, loaded, error: null });
        }
      },
      (error: unknown) => {
        if (!cancelled) {
          setState({ attempt, loaded: null, error });
        }
      }
    );
    return () => {
      cancelled = true;
    };
  }, [attempt, load]);

  if (state.attempt === attempt && state.error !== null) {
    throw state.error;
  }
  if (state.attempt === attempt && state.loaded) {
    return createElement(state.loaded, componentProps);
  }
  return <>{fallback}</>;
}

/**
 * Retryable lazy chunk host wrapped in LabsChunkErrorBoundary. Unlike a
 * module-scoped React.lazy wrapper (which caches rejected promises forever),
 * clicking Retry increments `attempt` and invokes `load()` again while keeping
 * retained sibling workspaces mounted.
 */
export function LabsLazyChunk<P extends object>({
  load,
  componentProps,
  resetKey,
  fallback,
}: {
  readonly load: () => Promise<ComponentType<P>>;
  readonly componentProps: P;
  readonly resetKey: string;
  readonly fallback: ReactNode;
}) {
  const [attempt, setAttempt] = useState(0);
  const handleRetry = useCallback(() => {
    setAttempt((prev) => prev + 1);
  }, []);

  return (
    <LabsChunkErrorBoundary resetKey={resetKey} onRetry={handleRetry}>
      <LabsLazyChunkContent
        attempt={attempt}
        load={load}
        componentProps={componentProps}
        fallback={fallback}
      />
    </LabsChunkErrorBoundary>
  );
}
