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
  /** Provider-owned session epoch returned by `activateScope(scopeKey)`. */
  readonly sessionToken: number;
  readonly client: PublicApiClient;
  readonly credential: FullWebCredential;
  readonly onUnauthorized?: () => void;
}

export interface LabsStoreState {
  scopeKey: string;
  sessionToken: number;
  status: LabsLoadStatus;
  featuresById: Record<string, LabFeatureState>;
  featureOrder: string[];
  loadError: LabsMutationError | null;
  pendingById: Record<string, boolean>;
  mutationErrorById: Record<string, LabsMutationError | null>;
  lastLoadedAtMs: number | null;
  activateScope: (scopeKey: string) => number;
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
    config: Record<string, unknown>,
    expectedRevision: number
  ) => Promise<LabsMutationResult>;
  clearMutationError: (featureId: string) => void;
  reset: () => void;
}

let storeEpoch = 0;
let requestSeq = 0;
let lastAppliedListSeq = 0;
let latestMutationSeqById: Record<string, number> = {};
let inFlightList: {
  epoch: number;
  reqSeq: number;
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

function emptyState(scopeKey = '', sessionToken = 0) {
  return {
    scopeKey,
    sessionToken,
    status: 'idle' as LabsLoadStatus,
    featuresById: {} as Record<string, LabFeatureState>,
    featureOrder: [] as string[],
    loadError: null as LabsMutationError | null,
    pendingById: {} as Record<string, boolean>,
    mutationErrorById: {} as Record<string, LabsMutationError | null>,
    lastLoadedAtMs: null as number | null,
  };
}

function isSessionActive(
  state: Pick<LabsStoreState, 'scopeKey' | 'sessionToken'>,
  params: LabsRequestContext
): boolean {
  return (
    !__PANEL_LITE__ &&
    Boolean(params.scopeKey && params.credential.value) &&
    params.sessionToken > 0 &&
    params.sessionToken === storeEpoch &&
    state.sessionToken === params.sessionToken &&
    state.scopeKey === params.scopeKey
  );
}

/**
 * Merges a GET feature snapshot without ever regressing a committed higher
 * revision or overwriting a feature mutated after the GET started.
 */
function shouldAcceptReadFeature(
  existing: LabFeatureState | undefined,
  incoming: LabFeatureState,
  readStartedSeq: number
): boolean {
  if (!existing) return true;
  if (incoming.revision < existing.revision) return false;
  const latestWriteSeq = latestMutationSeqById[incoming.id] ?? 0;
  if (latestWriteSeq > readStartedSeq && incoming.revision <= existing.revision) {
    return false;
  }
  return true;
}

function mergeListFeatures(
  current: Pick<LabsStoreState, 'featuresById'>,
  incomingList: readonly LabFeatureState[],
  readStartedSeq: number
): {
  featuresById: Record<string, LabFeatureState>;
  featureOrder: string[];
} {
  const featuresById: Record<string, LabFeatureState> = {};
  const featureOrder: string[] = [];
  for (const incoming of incomingList) {
    const existing = current.featuresById[incoming.id];
    const resolved = shouldAcceptReadFeature(existing, incoming, readStartedSeq)
      ? incoming
      : existing!;
    featuresById[incoming.id] = resolved;
    featureOrder.push(incoming.id);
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

function resetSequenceTrackers(): void {
  lastAppliedListSeq = 0;
  latestMutationSeqById = {};
  inFlightList = null;
}

export const useLabsStore = create<LabsStoreState>((set, get) => ({
  ...emptyState(),

  activateScope: (scopeKey) => {
    if (__PANEL_LITE__ || !scopeKey) {
      get().reset();
      return 0;
    }
    const current = get();
    if (current.scopeKey === scopeKey && current.sessionToken === storeEpoch && storeEpoch > 0) {
      return current.sessionToken;
    }
    storeEpoch += 1;
    resetSequenceTrackers();
    set(emptyState(scopeKey, storeEpoch));
    return storeEpoch;
  },

  loadFeatures: async (params, options = {}) => {
    if (!isSessionActive(get(), params)) {
      return null;
    }

    const force = Boolean(options.force);
    const current = get();
    if (!force && current.status === 'loaded') {
      return current.featureOrder
        .map((id) => current.featuresById[id])
        .filter((item): item is LabFeatureState => Boolean(item));
    }

    if (
      !force &&
      inFlightList &&
      inFlightList.epoch === params.sessionToken &&
      inFlightList.scopeKey === params.scopeKey
    ) {
      return inFlightList.promise;
    }

    const reqSeq = ++requestSeq;
    set((state) => ({
      status: state.status === 'loaded' ? 'loaded' : 'loading',
      loadError: null,
    }));

    const promise = (async () => {
      try {
        const features = await listLabs(params.client, params.credential);
        if (!isSessionActive(get(), params)) {
          return null;
        }
        if (reqSeq < lastAppliedListSeq) {
          const latest = get();
          return latest.featureOrder
            .map((id) => latest.featuresById[id])
            .filter((item): item is LabFeatureState => Boolean(item));
        }
        lastAppliedListSeq = reqSeq;
        let mergedFeatures: LabFeatureState[] = [];
        set((state) => {
          const merged = mergeListFeatures(state, features, reqSeq);
          mergedFeatures = merged.featureOrder
            .map((id) => merged.featuresById[id])
            .filter((item): item is LabFeatureState => Boolean(item));
          return {
            status: 'loaded',
            featuresById: merged.featuresById,
            featureOrder: merged.featureOrder,
            loadError: null,
            lastLoadedAtMs: Date.now(),
          };
        });
        return mergedFeatures;
      } catch (err) {
        if (!isSessionActive(get(), params)) {
          return null;
        }
        const error = classifyLabsError(err);
        if (error.kind === 'auth') {
          get().reset();
          params.onUnauthorized?.();
          return null;
        }
        if (reqSeq >= lastAppliedListSeq) {
          set({
            status: 'error',
            loadError: error,
          });
        }
        return null;
      } finally {
        if (inFlightList && inFlightList.reqSeq === reqSeq) {
          inFlightList = null;
        }
      }
    })();

    inFlightList = { epoch: params.sessionToken, reqSeq, scopeKey: params.scopeKey, promise };
    return promise;
  },

  refreshFeature: async (params, featureId) => {
    if (!isSessionActive(get(), params)) {
      return null;
    }
    const readStartedSeq = ++requestSeq;
    try {
      const latest = await getLab(params.client, params.credential, featureId);
      if (!isSessionActive(get(), params)) {
        return null;
      }
      const existing = get().featuresById[featureId];
      if (!shouldAcceptReadFeature(existing, latest, readStartedSeq)) {
        return existing ?? null;
      }
      set((state) => ({
        status: 'loaded',
        ...upsertFeature(state, latest),
        loadError: null,
        lastLoadedAtMs: Date.now(),
      }));
      return latest;
    } catch (err) {
      if (!isSessionActive(get(), params)) {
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
    if (!isSessionActive(get(), params)) {
      return { ok: false, error: { kind: 'unavailable', timestamp: Date.now() } };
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
      if (!isSessionActive(get(), params)) {
        return { ok: false, error: { kind: 'unavailable', timestamp: Date.now() } };
      }
      latestMutationSeqById[featureId] = ++requestSeq;
      set((state) => ({
        status: 'loaded',
        ...upsertFeature(state, updated),
        pendingById: { ...state.pendingById, [featureId]: false },
        mutationErrorById: { ...state.mutationErrorById, [featureId]: null },
        lastLoadedAtMs: Date.now(),
      }));
      return { ok: true, state: updated };
    } catch (err) {
      if (!isSessionActive(get(), params)) {
        return { ok: false, error: { kind: 'unavailable', timestamp: Date.now() } };
      }
      const baseError = classifyLabsError(err);
      if (baseError.kind === 'auth') {
        get().reset();
        params.onUnauthorized?.();
        return { ok: false, error: baseError };
      }

      let refreshedState: LabFeatureState | undefined;
      let error: LabsMutationError = baseError;
      if (baseError.kind === 'conflict') {
        const refreshed = await get().refreshFeature(params, featureId);
        if (refreshed) {
          refreshedState = refreshed;
        }
        if (!isSessionActive(get(), params)) {
          return { ok: false, error: { kind: 'unavailable', timestamp: Date.now() } };
        }
        error = { ...baseError, refreshed: Boolean(refreshedState) };
      }

      set((state) => ({
        pendingById: { ...state.pendingById, [featureId]: false },
        mutationErrorById: { ...state.mutationErrorById, [featureId]: error },
      }));
      return { ok: false, error, ...(refreshedState ? { refreshedState } : {}) };
    }
  },

  setFeatureConfig: async (params, featureId, config, expectedRevision) => {
    if (!isSessionActive(get(), params)) {
      return { ok: false, error: { kind: 'unavailable', timestamp: Date.now() } };
    }
    if (get().pendingById[featureId]) {
      return { ok: false, error: { kind: 'unavailable', timestamp: Date.now() } };
    }

    if (!get().featuresById[featureId]) {
      return {
        ok: false,
        error: { kind: 'not_found', code: 'lab_feature_not_found', timestamp: Date.now() },
      };
    }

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
        expectedRevision
      );
      if (!isSessionActive(get(), params)) {
        return { ok: false, error: { kind: 'unavailable', timestamp: Date.now() } };
      }
      latestMutationSeqById[featureId] = ++requestSeq;
      set((state) => ({
        status: 'loaded',
        ...upsertFeature(state, updated),
        pendingById: { ...state.pendingById, [featureId]: false },
        mutationErrorById: { ...state.mutationErrorById, [featureId]: null },
        lastLoadedAtMs: Date.now(),
      }));
      return { ok: true, state: updated };
    } catch (err) {
      if (!isSessionActive(get(), params)) {
        return { ok: false, error: { kind: 'unavailable', timestamp: Date.now() } };
      }
      const baseError = classifyLabsError(err);
      if (baseError.kind === 'auth') {
        get().reset();
        params.onUnauthorized?.();
        return { ok: false, error: baseError };
      }

      let refreshedState: LabFeatureState | undefined;
      let error: LabsMutationError = baseError;
      if (baseError.kind === 'conflict') {
        const refreshed = await get().refreshFeature(params, featureId);
        if (refreshed) {
          refreshedState = refreshed;
        }
        if (!isSessionActive(get(), params)) {
          return { ok: false, error: { kind: 'unavailable', timestamp: Date.now() } };
        }
        error = { ...baseError, refreshed: Boolean(refreshedState) };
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
    resetSequenceTrackers();
    set(emptyState());
  },
}));
