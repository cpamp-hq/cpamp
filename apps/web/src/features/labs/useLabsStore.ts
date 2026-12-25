import { create } from 'zustand';
import type { FullWebCredential, PublicApiClient } from '@/fullweb/publicApi';
import {
  getLab,
  isLabsAuthError,
  isLabsNotFoundError,
  isLabsPreconditionError,
  isLabsRevisionConflictError,
  isLabsValidationError,
  listLabs,
  setLabConfig,
  setLabEnabled,
} from './api';
import type {
  LabFeatureState,
  LabsLoadStatus,
  LabsMutationError,
  LabsMutationResult,
} from './types';

export interface LabsRequestContext {
  readonly scopeKey: string;
  readonly client: PublicApiClient;
  readonly credential: FullWebCredential;
  readonly onUnauthorized?: () => void;
}

export interface LabsStoreState {
  scopeKey: string;
  status: LabsLoadStatus;
  featuresById: Record<string, LabFeatureState>;
  featureOrder: string[];
  loadError: LabsMutationError | null;
  pendingById: Record<string, boolean>;
  mutationErrorById: Record<string, LabsMutationError | null>;
  lastLoadedAtMs: number | null;
  activateScope: (scopeKey: string) => void;
  loadFeatures: (
    params: LabsRequestContext,
    options?: { force?: boolean }
  ) => Promise<LabFeatureState[] | null>;
  refreshFeature: (
    params: LabsRequestContext,
    featureId: string
  ) => Promise<LabFeatureState | null>;
  setFeatureEnabled: (
    params: LabsRequestContext,
    featureId: string,
    enabled: boolean
  ) => Promise<LabsMutationResult>;
  setFeatureConfig: (
    params: LabsRequestContext,
    featureId: string,
    config: Record<string, unknown>
  ) => Promise<LabsMutationResult>;
  clearMutationError: (featureId: string) => void;
  reset: () => void;
}

let storeEpoch = 0;
let inFlightList: {
  epoch: number;
  scopeKey: string;
  promise: Promise<LabFeatureState[] | null>;
} | null = null;

function classifyLabsError(err: unknown): LabsMutationError {
  const timestamp = Date.now();
  if (isLabsAuthError(err)) {
    return { kind: 'auth', code: err.code, timestamp };
  }
  if (isLabsRevisionConflictError(err)) {
    return {
      kind: 'conflict',
      code: err.code,
      message: err.detail,
      currentRevision: err.currentRevision,
      timestamp,
    };
  }
  if (isLabsPreconditionError(err)) {
    return { kind: 'precondition', code: err.code, message: err.detail, timestamp };
  }
  if (isLabsValidationError(err)) {
    return { kind: 'validation', code: err.code, message: err.detail, timestamp };
  }
  if (isLabsNotFoundError(err)) {
    return { kind: 'not_found', code: err.code, message: err.detail, timestamp };
  }
  return { kind: 'unavailable', timestamp };
}

function emptyState(scopeKey = '') {
  return {
    scopeKey,
    status: 'idle' as LabsLoadStatus,
    featuresById: {} as Record<string, LabFeatureState>,
    featureOrder: [] as string[],
    loadError: null as LabsMutationError | null,
    pendingById: {} as Record<string, boolean>,
    mutationErrorById: {} as Record<string, LabsMutationError | null>,
    lastLoadedAtMs: null as number | null,
  };
}

function indexFeatures(features: readonly LabFeatureState[]): {
  featuresById: Record<string, LabFeatureState>;
  featureOrder: string[];
} {
  const featuresById: Record<string, LabFeatureState> = {};
  const featureOrder: string[] = [];
  for (const feature of features) {
    featuresById[feature.id] = feature;
    featureOrder.push(feature.id);
  }
  return { featuresById, featureOrder };
}

function upsertFeature(
  current: Pick<LabsStoreState, 'featuresById' | 'featureOrder'>,
  next: LabFeatureState
): Pick<LabsStoreState, 'featuresById' | 'featureOrder'> {
  const exists = current.featureOrder.includes(next.id);
  return {
    featuresById: { ...current.featuresById, [next.id]: next },
    featureOrder: exists ? current.featureOrder : [...current.featureOrder, next.id],
  };
}

export const useLabsStore = create<LabsStoreState>((set, get) => ({
  ...emptyState(),

  activateScope: (scopeKey) => {
    if (__PANEL_LITE__ || !scopeKey) {
      get().reset();
      return;
    }
    if (get().scopeKey === scopeKey) {
      return;
    }
    storeEpoch += 1;
    inFlightList = null;
    set(emptyState(scopeKey));
  },

  loadFeatures: async (params, options = {}) => {
    if (__PANEL_LITE__ || !params.scopeKey || !params.credential.value) {
      return null;
    }
    if (get().scopeKey !== params.scopeKey) {
      get().activateScope(params.scopeKey);
    }

    const force = Boolean(options.force);
    const current = get();
    if (!force && current.status === 'loaded' && current.scopeKey === params.scopeKey) {
      return current.featureOrder
        .map((id) => current.featuresById[id])
        .filter((item): item is LabFeatureState => Boolean(item));
    }

    if (
      !force &&
      inFlightList &&
      inFlightList.epoch === storeEpoch &&
      inFlightList.scopeKey === params.scopeKey
    ) {
      return inFlightList.promise;
    }

    const requestEpoch = storeEpoch;
    const requestScope = params.scopeKey;
    set((state) => ({
      status: state.status === 'loaded' ? 'loaded' : 'loading',
      loadError: null,
    }));

    const promise = (async () => {
      try {
        const features = await listLabs(params.client, params.credential);
        if (storeEpoch !== requestEpoch || get().scopeKey !== requestScope) {
          return null;
        }
        const indexed = indexFeatures(features);
        set({
          status: 'loaded',
          featuresById: indexed.featuresById,
          featureOrder: indexed.featureOrder,
          loadError: null,
          lastLoadedAtMs: Date.now(),
        });
        return features;
      } catch (err) {
        if (storeEpoch !== requestEpoch || get().scopeKey !== requestScope) {
          return null;
        }
        const error = classifyLabsError(err);
        if (error.kind === 'auth') {
          get().reset();
          params.onUnauthorized?.();
          return null;
        }
        set({
          status: 'error',
          loadError: error,
        });
        return null;
      } finally {
        if (inFlightList && inFlightList.epoch === requestEpoch) {
          inFlightList = null;
        }
      }
    })();

    inFlightList = { epoch: requestEpoch, scopeKey: requestScope, promise };
    return promise;
  },

  refreshFeature: async (params, featureId) => {
    if (__PANEL_LITE__ || !params.scopeKey || !params.credential.value) {
      return null;
    }
    if (get().scopeKey !== params.scopeKey) {
      get().activateScope(params.scopeKey);
    }
    const requestEpoch = storeEpoch;
    const requestScope = params.scopeKey;
    try {
      const latest = await getLab(params.client, params.credential, featureId);
      if (storeEpoch !== requestEpoch || get().scopeKey !== requestScope) {
        return null;
      }
      set((state) => ({
        status: 'loaded',
        ...upsertFeature(state, latest),
        loadError: null,
        lastLoadedAtMs: Date.now(),
      }));
      return latest;
    } catch (err) {
      if (storeEpoch !== requestEpoch || get().scopeKey !== requestScope) {
        return null;
      }
      const error = classifyLabsError(err);
      if (error.kind === 'auth') {
        get().reset();
        params.onUnauthorized?.();
      }
      return null;
    }
  },

  setFeatureEnabled: async (params, featureId, enabled) => {
    if (__PANEL_LITE__ || !params.scopeKey || !params.credential.value) {
      return { ok: false, error: { kind: 'unavailable', timestamp: Date.now() } };
    }
    if (get().scopeKey !== params.scopeKey) {
      get().activateScope(params.scopeKey);
    }
    if (get().pendingById[featureId]) {
      return { ok: false, error: { kind: 'unavailable', timestamp: Date.now() } };
    }

    const existing = get().featuresById[featureId];
    if (!existing) {
      return {
        ok: false,
        error: { kind: 'not_found', code: 'lab_feature_not_found', timestamp: Date.now() },
      };
    }

    const requestEpoch = storeEpoch;
    const requestScope = params.scopeKey;

    set((state) => ({
      pendingById: { ...state.pendingById, [featureId]: true },
      mutationErrorById: { ...state.mutationErrorById, [featureId]: null },
    }));

    try {
      const updated = await setLabEnabled(
        params.client,
        params.credential,
        featureId,
        enabled,
        existing.revision
      );
      if (storeEpoch !== requestEpoch || get().scopeKey !== requestScope) {
        return { ok: false, error: { kind: 'unavailable', timestamp: Date.now() } };
      }
      set((state) => ({
        status: 'loaded',
        ...upsertFeature(state, updated),
        pendingById: { ...state.pendingById, [featureId]: false },
        mutationErrorById: { ...state.mutationErrorById, [featureId]: null },
        lastLoadedAtMs: Date.now(),
      }));
      return { ok: true, state: updated };
    } catch (err) {
      if (storeEpoch !== requestEpoch || get().scopeKey !== requestScope) {
        return { ok: false, error: { kind: 'unavailable', timestamp: Date.now() } };
      }
      const error = classifyLabsError(err);
      if (error.kind === 'auth') {
        get().reset();
        params.onUnauthorized?.();
        return { ok: false, error };
      }

      let refreshedState: LabFeatureState | undefined;
      if (error.kind === 'conflict') {
        const refreshed = await get().refreshFeature(params, featureId);
        if (refreshed) {
          refreshedState = refreshed;
        }
        if (storeEpoch !== requestEpoch || get().scopeKey !== requestScope) {
          return { ok: false, error };
        }
      }

      set((state) => ({
        pendingById: { ...state.pendingById, [featureId]: false },
        mutationErrorById: { ...state.mutationErrorById, [featureId]: error },
      }));
      return { ok: false, error, ...(refreshedState ? { refreshedState } : {}) };
    }
  },

  setFeatureConfig: async (params, featureId, config) => {
    if (__PANEL_LITE__ || !params.scopeKey || !params.credential.value) {
      return { ok: false, error: { kind: 'unavailable', timestamp: Date.now() } };
    }
    if (get().scopeKey !== params.scopeKey) {
      get().activateScope(params.scopeKey);
    }
    if (get().pendingById[featureId]) {
      return { ok: false, error: { kind: 'unavailable', timestamp: Date.now() } };
    }

    const existing = get().featuresById[featureId];
    if (!existing) {
      return {
        ok: false,
        error: { kind: 'not_found', code: 'lab_feature_not_found', timestamp: Date.now() },
      };
    }

    const requestEpoch = storeEpoch;
    const requestScope = params.scopeKey;

    set((state) => ({
      pendingById: { ...state.pendingById, [featureId]: true },
      mutationErrorById: { ...state.mutationErrorById, [featureId]: null },
    }));

    try {
      const updated = await setLabConfig(
        params.client,
        params.credential,
        featureId,
        config,
        existing.revision
      );
      if (storeEpoch !== requestEpoch || get().scopeKey !== requestScope) {
        return { ok: false, error: { kind: 'unavailable', timestamp: Date.now() } };
      }
      set((state) => ({
        status: 'loaded',
        ...upsertFeature(state, updated),
        pendingById: { ...state.pendingById, [featureId]: false },
        mutationErrorById: { ...state.mutationErrorById, [featureId]: null },
        lastLoadedAtMs: Date.now(),
      }));
      return { ok: true, state: updated };
    } catch (err) {
      if (storeEpoch !== requestEpoch || get().scopeKey !== requestScope) {
        return { ok: false, error: { kind: 'unavailable', timestamp: Date.now() } };
      }
      const error = classifyLabsError(err);
      if (error.kind === 'auth') {
        get().reset();
        params.onUnauthorized?.();
        return { ok: false, error };
      }

      let refreshedState: LabFeatureState | undefined;
      if (error.kind === 'conflict') {
        const refreshed = await get().refreshFeature(params, featureId);
        if (refreshed) {
          refreshedState = refreshed;
        }
        if (storeEpoch !== requestEpoch || get().scopeKey !== requestScope) {
          return { ok: false, error };
        }
      }

      set((state) => ({
        pendingById: { ...state.pendingById, [featureId]: false },
        mutationErrorById: { ...state.mutationErrorById, [featureId]: error },
      }));
      return { ok: false, error, ...(refreshedState ? { refreshedState } : {}) };
    }
  },

  clearMutationError: (featureId) => {
    set((state) => {
      if (!state.mutationErrorById[featureId]) return state;
      return {
        mutationErrorById: { ...state.mutationErrorById, [featureId]: null },
      };
    });
  },

  reset: () => {
    storeEpoch += 1;
    inFlightList = null;
    set(emptyState());
  },
}));
