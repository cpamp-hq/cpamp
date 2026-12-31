import { Component, Suspense, useCallback, useEffect, type ErrorInfo, type ReactNode } from 'react';
import { useNavigate } from 'react-router-dom';
import { useTranslation } from 'react-i18next';
import { Button } from '@/components/ui/Button';
import { LoadingSpinner } from '@/components/ui/LoadingSpinner';
import { IconRefreshCw, IconSettings, IconTriangleAlert } from '@/components/ui/icons';
import { useLabsAuthority } from './LabsAuthorityContext';
import { LABS_SETTINGS_ROUTE } from './registry';
import type { LabFeatureState } from './types';
import styles from './LabsRouteGate.module.scss';
interface LabsFeatureErrorBoundaryProps {
  readonly resetKey: string;
  readonly onReset: () => void;
  readonly onOpenSettings: () => void;
  readonly title: string;
  readonly description: string;
  readonly retryLabel: string;
  readonly settingsLabel: string;
  readonly children: ReactNode;
}

interface LabsFeatureErrorBoundaryState {
  readonly hasError: boolean;
}

class LabsFeatureErrorBoundary extends Component<
  LabsFeatureErrorBoundaryProps,
  LabsFeatureErrorBoundaryState
> {
  state: LabsFeatureErrorBoundaryState = { hasError: false };

  static getDerivedStateFromError(): LabsFeatureErrorBoundaryState {
    return { hasError: true };
  }

  componentDidUpdate(prevProps: LabsFeatureErrorBoundaryProps): void {
    if (this.state.hasError && prevProps.resetKey !== this.props.resetKey) {
      this.setState({ hasError: false });
    }
  }

  componentDidCatch(_error: Error, _info: ErrorInfo): void {
    // Isolate Lab page failures from the rest of the Console shell.
  }

  render(): ReactNode {
    if (this.state.hasError) {
      return (
        <div className={styles.page} data-testid="labs-route-gate-error">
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
                variant="secondary"
                size="sm"
                onClick={() => {
                  this.setState({ hasError: false });
                  this.props.onReset();
                }}
              >
                <IconRefreshCw size={15} />
                {this.props.retryLabel}
              </Button>
              <Button variant="primary" size="sm" onClick={this.props.onOpenSettings}>
                <IconSettings size={15} />
                {this.props.settingsLabel}
              </Button>
            </div>
          </section>
        </div>
      );
    }
    return this.props.children;
  }
}

export interface LabsRouteGateProps {
  readonly featureId: string;
  readonly subpath?: string;
  readonly unregisteredPath?: boolean;
}

function resolveGateStatus(featureState: LabFeatureState | undefined) {
  if (!featureState) return 'unknown' as const;
  if (!featureState.supported) return 'unsupported' as const;
  if (!featureState.enabled) return 'disabled' as const;
  if (!featureState.configured) return 'unconfigured' as const;
  if (!featureState.effective) return 'unavailable' as const;
  return 'effective' as const;
}

/**
 * Route guard wrapping every page-kind Lab feature (`/labs/<id>`).
 *
 * Never executes feature code or silently redirects when a feature is disabled,
 * unsupported, unconfigured, unknown, or errored; renders an explicit status
 * surface with a direct action to `/labs/settings`.
 */
export function LabsRouteGate({ featureId, subpath = '', unregisteredPath }: LabsRouteGateProps) {
  const { t } = useTranslation();
  const navigate = useNavigate();
  const authority = useLabsAuthority();

  const handleOpenSettings = useCallback(() => {
    navigate(LABS_SETTINGS_ROUTE);
  }, [navigate]);

  const handleRetry = useCallback(() => {
    if (!authority?.available) return;
    void authority.refreshAll({ force: true });
  }, [authority]);

  useEffect(() => {
    if (authority?.available && authority.status === 'idle') {
      void authority.refreshAll();
    }
  }, [authority]);
  if (__PANEL_LITE__ || !authority || !authority.available) {
    return (
      <div className={styles.page} data-testid="labs-route-gate-unavailable">
        <section className={styles.surfaceCard}>
          <div className={`${styles.iconTile} ${styles.iconTileWarning}`} aria-hidden="true">
            <IconTriangleAlert size={22} />
          </div>
          <div className={styles.headingBlock}>
            <h3 className={styles.title}>{t('labs.gate.unavailable_title')}</h3>
            <p className={styles.description}>{t('labs.gate.unavailable_description')}</p>
          </div>
        </section>
      </div>
    );
  }

  const manifest = unregisteredPath ? undefined : authority.registry.get(featureId);
  const featureState = unregisteredPath ? undefined : authority.featuresById[featureId];

  if ((authority.status === 'idle' || authority.status === 'loading') && !featureState) {
    return (
      <div className={styles.page} data-testid="labs-route-gate-loading">
        <section className={styles.surfaceCard}>
          <div className={styles.loadingWrap}>
            <LoadingSpinner />
            <span>{t('labs.loading')}</span>
          </div>
        </section>
      </div>
    );
  }

  if (authority.status === 'error' && !featureState) {
    return (
      <div className={styles.page} data-testid="labs-route-gate-load-error">
        <section className={styles.surfaceCard} role="alert">
          <div className={`${styles.iconTile} ${styles.iconTileDanger}`} aria-hidden="true">
            <IconTriangleAlert size={22} />
          </div>
          <div className={styles.headingBlock}>
            <h3 className={styles.title}>{t('labs.gate.load_error_title')}</h3>
            <p className={styles.description}>{t('labs.gate.load_error_description')}</p>
          </div>
          <div className={styles.actions}>
            <Button variant="secondary" size="sm" onClick={handleRetry}>
              <IconRefreshCw size={15} />
              {t('common.retry')}
            </Button>
            <Button variant="primary" size="sm" onClick={handleOpenSettings}>
              <IconSettings size={15} />
              {t('labs.gate.go_to_settings')}
            </Button>
          </div>
        </section>
      </div>
    );
  }

  const gateStatus = manifest?.lazyPageComponent ? resolveGateStatus(featureState) : 'unknown';

  if (gateStatus === 'effective' && manifest?.lazyPageComponent && featureState) {
    const FeaturePage = manifest.lazyPageComponent;
    return (
      <LabsFeatureErrorBoundary
        resetKey={`${featureId}:${featureState.revision}`}
        onReset={handleRetry}
        onOpenSettings={handleOpenSettings}
        title={t('labs.gate.render_error_title')}
        description={t('labs.gate.render_error_description')}
        retryLabel={t('common.retry')}
        settingsLabel={t('labs.gate.go_to_settings')}
      >
        <Suspense
          fallback={
            <div className={styles.page} data-testid="labs-route-gate-suspense">
              <section className={styles.surfaceCard}>
                <div className={styles.loadingWrap}>
                  <LoadingSpinner />
                  <span>{t('labs.loading')}</span>
                </div>
              </section>
            </div>
          }
        >
          <FeaturePage
            featureId={featureId}
            featureState={featureState}
            subpath={subpath}
          />
        </Suspense>
      </LabsFeatureErrorBoundary>
    );
  }

  const blockedStatus: Exclude<typeof gateStatus, 'effective'> =
    gateStatus === 'effective' ? 'unavailable' : gateStatus;
  const featureName = manifest
    ? t(manifest.nameKey, { defaultValue: manifest.id })
    : featureId;

  const titleByStatus: Record<Exclude<typeof gateStatus, 'effective'>, string> = {
    unknown: t('labs.gate.unknown_title'),
    unsupported: t('labs.gate.unsupported_title', { name: featureName }),
    disabled: t('labs.gate.disabled_title', { name: featureName }),
    unconfigured: t('labs.gate.unconfigured_title', { name: featureName }),
    unavailable: t('labs.gate.unavailable_title'),
  };

  const descriptionByStatus: Record<Exclude<typeof gateStatus, 'effective'>, string> = {
    unknown: t('labs.gate.unknown_description'),
    unsupported: t('labs.gate.unsupported_description'),
    disabled: t('labs.gate.disabled_description'),
    unconfigured: t('labs.gate.unconfigured_description'),
    unavailable: t('labs.gate.unavailable_description'),
  };

  const pillClass =
    blockedStatus === 'unsupported' || blockedStatus === 'unknown'
      ? 'status-pill is-danger'
      : blockedStatus === 'unconfigured' || blockedStatus === 'unavailable'
        ? 'status-pill is-warning'
        : 'status-pill';

  return (
    <div
      className={styles.page}
      data-testid="labs-route-gate-blocked"
      data-gate-status={blockedStatus}
    >
      <section className={styles.surfaceCard}>
        <div
          className={`${styles.iconTile} ${
            blockedStatus === 'unsupported' || blockedStatus === 'unknown'
              ? styles.iconTileDanger
              : styles.iconTileWarning
          }`}
          aria-hidden="true"
        >
          <IconTriangleAlert size={22} />
        </div>
        <div className={styles.metaRow}>
          <span className={pillClass}>
            <span className="status-dot" aria-hidden="true" />
            {t(`labs.gate.badge_${blockedStatus}`)}
          </span>
          <code className={styles.featureIdCode}>{featureId}</code>
        </div>
        <div className={styles.headingBlock}>
          <h3 className={styles.title}>{titleByStatus[blockedStatus]}</h3>
          <p className={styles.description}>{descriptionByStatus[blockedStatus]}</p>
        </div>
        {featureState?.reason ? (
          <div className={styles.reasonBox} data-testid="labs-route-gate-reason">
            {featureState.reason}
          </div>
        ) : null}
        <div className={styles.actions}>
          <Button variant="secondary" size="sm" onClick={handleRetry}>
            <IconRefreshCw size={15} />
            {t('common.refresh')}
          </Button>
          <Button variant="primary" size="sm" onClick={handleOpenSettings}>
            <IconSettings size={15} />
            {t('labs.gate.go_to_settings')}
          </Button>
        </div>
      </section>
    </div>
  );
}
