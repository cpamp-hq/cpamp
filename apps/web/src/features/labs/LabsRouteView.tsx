import { Navigate } from 'react-router-dom';
import { useLabsAuthority } from './LabsAuthorityContext';
import { LabsRouteGate } from './LabsRouteGate';
import { LabsSettingsPage } from './LabsSettingsPage';
import { LABS_ROOT_ROUTE, LABS_SETTINGS_ROUTE } from './registry';

export interface LabsRouteViewProps {
  /** Normalized route path relative to controlBasePath (e.g. `/labs`, `/labs/settings`, `/labs/<id>`). */
  readonly routePath: string;
}

/**
 * Lazy-loaded Full Web router seam for `/labs` and `/labs/*`.
 * Keeps Labs UI out of Full Web's initial bootstrap bundle and out of Panel Lite.
 */
export function LabsRouteView({ routePath }: LabsRouteViewProps) {
  const authority = useLabsAuthority();
  const normalized = routePath.replace(/\/+$/, '') || '/';

  if (normalized === LABS_ROOT_ROUTE) {
    return <Navigate to={LABS_SETTINGS_ROUTE} replace />;
  }

  if (normalized === LABS_SETTINGS_ROUTE) {
    return <LabsSettingsPage />;
  }

  if (normalized.startsWith(`${LABS_ROOT_ROUTE}/`)) {
    const remainder = normalized.slice(`${LABS_ROOT_ROUTE}/`.length);
    const slashIdx = remainder.indexOf('/');
    const featureId = slashIdx === -1 ? remainder : remainder.slice(0, slashIdx);
    const subpath = slashIdx === -1 ? '' : remainder.slice(slashIdx + 1);
    const manifest = authority?.registry.getPageFeatureByPath(normalized);
    // Only the canonical slug (not an alternate spelling of the feature ID)
    // can resolve to a registered page.
    if (!manifest && authority?.registry.has(featureId)) {
      return <LabsRouteGate featureId={featureId} subpath={subpath} unregisteredPath />;
    }
    return <LabsRouteGate featureId={manifest?.id ?? featureId} subpath={subpath} />;
  }

  return <Navigate to={LABS_SETTINGS_ROUTE} replace />;
}
