import { useEffect, useMemo, useRef, type ReactNode } from 'react';
import { PublicApiError, type FullWebCredential, type PublicApiClient } from '@/fullweb/publicApi';
import { LabsAuthorityContext, type LabsAuthorityContextValue } from './LabsAuthorityContext';
import { DEFAULT_LABS_REGISTRY } from './registry';
import type { LabFeatureState, LabRegistry, LabsMutationError } from './types';
import { useLabsStore, type LabsRequestContext } from './useLabsStore';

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

  const storeScopeKey = useLabsStore((state) => state.scopeKey);
  const storeSessionToken = useLabsStore((state) => state.sessionToken);
  const storeActivationId = useLabsStore((state) => state.activationId);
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

  // Mint a unique symbol per (available, client, authCredential, scopeKey) tuple
  // so snapshot publication and callbacks only activate once the matching effect
  // has registered this activation in `useLabsStore`.
  const activationId = useMemo(
    () => {
      void available;
      void client;
      void authCredential;
      void scopeKey;
      return Symbol('labs-activation');
    },
    [authCredential, available, client, scopeKey]
  );

  useEffect(() => {
    if (!available) {
      useLabsStore.getState().reset();
      return;
    }
    const store = useLabsStore.getState();
    const token = store.activateScope(scopeKey, activationId);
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
      useLabsStore.getState().reset();
    };
  }, [activationId, authCredential, available, client, registry, scopeKey]);

  const snapshotMatchesSession = Boolean(
    available &&
      storeActivationId === activationId &&
      storeSessionToken > 0 &&
      storeScopeKey === scopeKey
  );

  // Every callback closes strictly over the immutable session token minted for
  // this activation. A retired callback can never borrow a later activation's
  // token—even if the provider transitions A -> B -> A or swaps `client`.
  const activeSession = useMemo<LabsRequestContext | null>(() => {
    if (!snapshotMatchesSession) return null;
    return {
      scopeKey,
      sessionToken: storeSessionToken,
      client,
      credential: authCredential,
      onUnauthorized: () => onUnauthorizedRef.current?.(),
    };
  }, [authCredential, client, scopeKey, snapshotMatchesSession, storeSessionToken]);

  const boundActions = useMemo(() => {
    const session = activeSession;
    return {
      refreshAll: async (options?: { force?: boolean }) => {
        if (!session) return;
        await useLabsStore.getState().loadFeatures(session, options);
      },
      refreshFeature: async (featureId: string) => {
        if (!session) return null;
        return useLabsStore.getState().refreshFeature(session, featureId);
      },
      setFeatureEnabled: async (featureId: string, enabled: boolean) => {
        if (!session) {
          return {
            ok: false as const,
            error: { kind: 'unavailable' as const, timestamp: Date.now() },
          };
        }
        return useLabsStore.getState().setFeatureEnabled(session, featureId, enabled);
      },
      setFeatureConfig: async (
        featureId: string,
        config: Record<string, unknown>,
        expectedRevision: number
      ) => {
        if (!session) {
          return {
            ok: false as const,
            error: { kind: 'unavailable' as const, timestamp: Date.now() },
          };
        }
        return useLabsStore
          .getState()
          .setFeatureConfig(session, featureId, config, expectedRevision);
      },
      requestForFeature: async <T,>(
        featureId: string,
        revision: number,
        request: (client: PublicApiClient, credential: FullWebCredential) => Promise<T>
      ): Promise<T> => {
        const active = () => {
          const state = useLabsStore.getState();
          const feature = state.featuresById[featureId];
          return !!session && state.sessionToken === session.sessionToken &&
            state.activationId === activationId && feature?.effective === true &&
            feature.revision === revision;
        };
        if (!session || !active()) throw new PublicApiError('routing_unavailable');
        try {
          const result = await request(session.client, session.credential);
          if (!active()) throw new PublicApiError('routing_unavailable');
          return result;
        } catch (error) {
          if (!active()) throw new PublicApiError('routing_unavailable');
          if (error instanceof PublicApiError && error.kind === 'authentication' && error.status === 401) {
            session.onUnauthorized?.();
          }
          throw error;
        }
      },
      clearMutationError: (featureId: string) => {
        if (!session) return;
        useLabsStore.getState().clearMutationError(session, featureId);
      },
    };
  }, [activationId, activeSession]);

  const value = useMemo<LabsAuthorityContextValue | null>(() => {
    if (!available) return null;
    return {
      available: true,
      status: snapshotMatchesSession ? status : 'idle',
      featuresById: snapshotMatchesSession ? featuresById : EMPTY_FEATURES,
      featureOrder: snapshotMatchesSession ? featureOrder : EMPTY_ORDER,
      loadError: snapshotMatchesSession ? loadError : null,
      pendingById: snapshotMatchesSession ? pendingById : EMPTY_PENDING,
      mutationErrorById: snapshotMatchesSession ? mutationErrorById : EMPTY_ERRORS,
      registry,
      ...boundActions,
    };
  }, [
    available,
    boundActions,
    featureOrder,
    featuresById,
    loadError,
    mutationErrorById,
    pendingById,
    registry,
    snapshotMatchesSession,
    status,
  ]);

  return <LabsAuthorityContext.Provider value={value}>{children}</LabsAuthorityContext.Provider>;
}
