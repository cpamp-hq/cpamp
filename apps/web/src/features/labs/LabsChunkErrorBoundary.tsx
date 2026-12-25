import { Component, type ErrorInfo, type ReactNode } from 'react';
import { useTranslation } from 'react-i18next';
import { Button } from '@/components/ui/Button';
import { IconRefreshCw, IconTriangleAlert } from '@/components/ui/icons';
import styles from './LabsRouteGate.module.scss';

interface LabsChunkErrorBoundaryInnerProps {
  readonly resetKey: string;
  readonly title: string;
  readonly description: string;
  readonly retryLabel: string;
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
                  if (
                    typeof window !== 'undefined' &&
                    typeof window.location?.reload === 'function'
                  ) {
                    window.location.reload();
                  } else {
                    this.setState({ hasError: false });
                  }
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
  children,
}: {
  readonly resetKey: string;
  readonly children: ReactNode;
}) {
  const { t } = useTranslation();
  return (
    <LabsChunkErrorBoundaryInner
      resetKey={resetKey}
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
