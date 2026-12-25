import { useCallback, useEffect, useMemo, useRef, type ReactNode } from 'react';
import type { FullWebCredential, PublicApiClient } from '@/fullweb/publicApi';
import { LabsAuthorityContext, type LabsAuthorityContextValue } from './LabsAuthorityContext';
import { DEFAULT_LABS_REGISTRY } from './registry';
import type { LabFeatureState, LabRegistry, LabsMutationError } from './types';
import { useLabsStore } from './useLabsStore';

export interface LabsAuthorityProviderProps {
  readonly client: PublicApiClient;
  readonly credential: string;
  readonly scopeKey: string;
  readonly onUnauthorized?: () => void;
  readonly registry?: LabRegistry;
  readonly children: ReactNode;
}

const EMPTY_FEATURES: Readonly<Record<string, LabFeatureState>> = Object.freeze({});
const EMPTY_ORDER: readonly string[] = Object.freeze([]);
const EMPTY_PENDING: Readonly<Record<string, boolean>> = Object.freeze({});
const EMPTY_ERRORS: Readonly<Record<string, LabsMutationError | null>> = Object.freeze({});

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

  const sessionTokenRef = useRef<number | null>(null);

  const storeScopeKey = useLabsStore((state) => state.scopeKey);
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

  const buildRequestContext = useCallback(() => {
    const token = sessionTokenRef.current;
    if (!available || token === null || token <= 0) return null;
    return {
      scopeKey,
      sessionToken: token,
      client,
      credential: authCredential,
      onUnauthorized: () => onUnauthorizedRef.current?.(),
    };
  }, [authCredential, available, client, scopeKey]);

  useEffect(() => {
    if (!available) {
      sessionTokenRef.current = null;
      useLabsStore.getState().reset();
      return;
    }
    const store = useLabsStore.getState();
    const token = store.activateScope(scopeKey);
    sessionTokenRef.current = token;
    if (registry.list().length > 0 && token > 0) {
      void store.loadFeatures({
        scopeKey,
        sessionToken: token,
        client,
        credential: authCredential,
        onUnauthorized: () => onUnauthorizedRef.current?.(),
      });
    }

    return () => {
      sessionTokenRef.current = null;
      useLabsStore.getState().reset();
    };
  }, [authCredential, available, client, registry, scopeKey]);

  const refreshAll = useCallback(
    async (options?: { force?: boolean }) => {
      const ctx = buildRequestContext();
      if (!ctx) return;
      await useLabsStore.getState().loadFeatures(ctx, options);
    },
    [buildRequestContext]
  );

  const refreshFeature = useCallback(
    async (featureId: string) => {
      const ctx = buildRequestContext();
      if (!ctx) return null;
      return useLabsStore.getState().refreshFeature(ctx, featureId);
    },
    [buildRequestContext]
  );

  const setFeatureEnabled = useCallback(
    async (featureId: string, enabled: boolean) => {
      const ctx = buildRequestContext();
      if (!ctx) {
        return {
          ok: false as const,
          error: { kind: 'unavailable' as const, timestamp: Date.now() },
        };
      }
      return useLabsStore.getState().setFeatureEnabled(ctx, featureId, enabled);
    },
    [buildRequestContext]
  );

  const setFeatureConfig = useCallback(
    async (featureId: string, config: Record<string, unknown>, expectedRevision: number) => {
      const ctx = buildRequestContext();
      if (!ctx) {
        return {
          ok: false as const,
          error: { kind: 'unavailable' as const, timestamp: Date.now() },
        };
      }
      return useLabsStore.getState().setFeatureConfig(ctx, featureId, config, expectedRevision);
    },
    [buildRequestContext]
  );

  const clearMutationError = useCallback(
    (featureId: string) => {
      if (!buildRequestContext()) return;
      useLabsStore.getState().clearMutationError(featureId);
    },
    [buildRequestContext]
  );

  const snapshotMatchesScope = storeScopeKey === scopeKey;

  const value = useMemo<LabsAuthorityContextValue | null>(() => {
    if (!available) return null;
    return {
      available: true,
      status: snapshotMatchesScope ? status : 'idle',
      featuresById: snapshotMatchesScope ? featuresById : EMPTY_FEATURES,
      featureOrder: snapshotMatchesScope ? featureOrder : EMPTY_ORDER,
      loadError: snapshotMatchesScope ? loadError : null,
      pendingById: snapshotMatchesScope ? pendingById : EMPTY_PENDING,
      mutationErrorById: snapshotMatchesScope ? mutationErrorById : EMPTY_ERRORS,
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
    snapshotMatchesScope,
    status,
  ]);

  return <LabsAuthorityContext.Provider value={value}>{children}</LabsAuthorityContext.Provider>;
}
