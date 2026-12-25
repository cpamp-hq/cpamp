import { useCallback, useEffect, useMemo, useRef, type ReactNode } from 'react';
import type { FullWebCredential, PublicApiClient } from '@/fullweb/publicApi';
import { LabsAuthorityContext, type LabsAuthorityContextValue } from './LabsAuthorityContext';
import { DEFAULT_LABS_REGISTRY } from './registry';
import type { LabRegistry } from './types';
import { useLabsStore } from './useLabsStore';

export interface LabsAuthorityProviderProps {
  readonly client: PublicApiClient;
  readonly credential: string;
  readonly scopeKey: string;
  readonly onUnauthorized?: () => void;
  readonly registry?: LabRegistry;
  readonly children: ReactNode;
}

export function LabsAuthorityProvider({
  client,
  credential,
  scopeKey,
  onUnauthorized,
  registry = DEFAULT_LABS_REGISTRY,
  children,
}: LabsAuthorityProviderProps) {
  const onUnauthorizedRef = useRef(onUnauthorized);
  useEffect(() => {
    onUnauthorizedRef.current = onUnauthorized;
  }, [onUnauthorized]);

  const status = useLabsStore((state) => state.status);
  const featuresById = useLabsStore((state) => state.featuresById);
  const featureOrder = useLabsStore((state) => state.featureOrder);
  const loadError = useLabsStore((state) => state.loadError);
  const pendingById = useLabsStore((state) => state.pendingById);
  const mutationErrorById = useLabsStore((state) => state.mutationErrorById);

  const authCredential = useMemo<FullWebCredential>(
    () => ({ kind: 'admin', value: credential }),
    [credential]
  );

  const available = !__PANEL_LITE__ && Boolean(scopeKey && credential);

  const requestContext = useMemo(
    () => ({
      scopeKey,
      client,
      credential: authCredential,
      onUnauthorized: () => onUnauthorizedRef.current?.(),
    }),
    [authCredential, client, scopeKey]
  );

  useEffect(() => {
    if (!available) {
      useLabsStore.getState().reset();
      return;
    }
    const store = useLabsStore.getState();
    store.activateScope(scopeKey);
    if (registry.list().length > 0) {
      void store.loadFeatures(requestContext);
    }

    return () => {
      useLabsStore.getState().reset();
    };
  }, [available, registry, requestContext, scopeKey]);

  const refreshAll = useCallback(
    async (options?: { force?: boolean }) => {
      if (!available) return;
      await useLabsStore.getState().loadFeatures(requestContext, options);
    },
    [available, requestContext]
  );

  const refreshFeature = useCallback(
    async (featureId: string) => {
      if (!available) return null;
      return useLabsStore.getState().refreshFeature(requestContext, featureId);
    },
    [available, requestContext]
  );

  const setFeatureEnabled = useCallback(
    async (featureId: string, enabled: boolean) => {
      if (!available) {
        return {
          ok: false as const,
          error: { kind: 'unavailable' as const, timestamp: Date.now() },
        };
      }
      return useLabsStore.getState().setFeatureEnabled(requestContext, featureId, enabled);
    },
    [available, requestContext]
  );

  const setFeatureConfig = useCallback(
    async (featureId: string, config: Record<string, unknown>) => {
      if (!available) {
        return {
          ok: false as const,
          error: { kind: 'unavailable' as const, timestamp: Date.now() },
        };
      }
      return useLabsStore.getState().setFeatureConfig(requestContext, featureId, config);
    },
    [available, requestContext]
  );

  const clearMutationError = useCallback((featureId: string) => {
    useLabsStore.getState().clearMutationError(featureId);
  }, []);

  const value = useMemo<LabsAuthorityContextValue | null>(() => {
    if (!available) return null;
    return {
      available: true,
      status,
      featuresById,
      featureOrder,
      loadError,
      pendingById,
      mutationErrorById,
      registry,
      refreshAll,
      refreshFeature,
      setFeatureEnabled,
      setFeatureConfig,
      clearMutationError,
    };
  }, [
    available,
    clearMutationError,
    featureOrder,
    featuresById,
    loadError,
    mutationErrorById,
    pendingById,
    refreshAll,
    refreshFeature,
    registry,
    setFeatureConfig,
    setFeatureEnabled,
    status,
  ]);

  return <LabsAuthorityContext.Provider value={value}>{children}</LabsAuthorityContext.Provider>;
}
