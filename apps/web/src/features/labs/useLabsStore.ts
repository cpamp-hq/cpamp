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

export interface LabsSessionIdentity {
  readonly scopeKey: string;
  /** Unique monotonic activation token returned by `activateScope(scopeKey)`. */
  readonly sessionToken: number;
}

export interface LabsRequestContext extends LabsSessionIdentity {
  readonly client: PublicApiClient;
  readonly credential: FullWebCredential;
  readonly onUnauthorized?: () => void;
}

export interface LabsStoreState {
  scopeKey: string;
  sessionToken: number;
  activationId: symbol | null;
  status: LabsLoadStatus;
  featuresById: Record<string, LabFeatureState>;
  featureOrder: string[];
  loadError: LabsMutationError | null;
  pendingById: Record<string, boolean>;
  mutationErrorById: Record<string, LabsMutationError | null>;
  lastLoadedAtMs: number | null;
  activateScope: (scopeKey: string, activationId?: symbol | null) => number;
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
  clearMutationError: (session: LabsSessionIdentity, featureId: string) => void;
  reset: () => void;
}

let storeEpoch = 0;
let requestSeq = 0;
let lastAppliedListSeq = 0;
let latestAcceptedSeqById: Record<string, number> = {};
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

function emptyState(scopeKey = '', sessionToken = 0, activationId: symbol | null = null) {
  return {
    scopeKey,
    sessionToken,
    activationId,
    status: 'idle' as LabsLoadStatus,
    featuresById: {} as Record<string, LabFeatureState>,
    featureOrder: [] as string[],
    loadError: null as LabsMutationError | null,
    pendingById: {} as Record<string, boolean>,
    mutationErrorById: {} as Record<string, LabsMutationError | null>,
    lastLoadedAtMs: null as number | null,
  };
}

function isSessionTokenActive(
  state: Pick<LabsStoreState, 'scopeKey' | 'sessionToken'>,
  session: LabsSessionIdentity
): boolean {
  return (
    !__PANEL_LITE__ &&
    Boolean(session.scopeKey) &&
    session.sessionToken > 0 &&
    session.sessionToken === storeEpoch &&
    state.sessionToken === session.sessionToken &&
    state.scopeKey === session.scopeKey
  );
}

function isRequestActive(
  state: Pick<LabsStoreState, 'scopeKey' | 'sessionToken'>,
  params: LabsRequestContext
): boolean {
  return Boolean(params.credential.value) && isSessionTokenActive(state, params);
}

/**
 * Unified monotonic snapshot gate shared by ALL publishers (list GET, detail GET,
 * enabled PUT, config PUT):
 * - Higher authoritative backend revision always wins.
 * - Lower revision never regresses a committed or observed higher revision.
 * - Equal revision only accepts snapshots from requests issued at or after the
 *   last accepted request sequence for that feature (preventing stale equal-rev
 *   runtime_state or support-probe clobbers).
 */
function shouldAcceptFeatureSnapshot(
  existing: LabFeatureState | undefined,
  incoming: LabFeatureState,
  reqSeq: number
): boolean {
  if (!existing) return true;
  if (incoming.revision > existing.revision) return true;
  if (incoming.revision < existing.revision) return false;
  const lastSeq = latestAcceptedSeqById[incoming.id] ?? 0;
  return reqSeq >= lastSeq;
}

function mergeListFeatures(
  current: Pick<LabsStoreState, 'featuresById'>,
  incomingList: readonly LabFeatureState[],
  reqSeq: number
): {
  featuresById: Record<string, LabFeatureState>;
  featureOrder: string[];
} {
  const featuresById: Record<string, LabFeatureState> = {};
  const featureOrder: string[] = [];
  for (const incoming of incomingList) {
    const existing = current.featuresById[incoming.id];
    if (shouldAcceptFeatureSnapshot(existing, incoming, reqSeq)) {
      featuresById[incoming.id] = incoming;
      latestAcceptedSeqById[incoming.id] = reqSeq;
    } else if (existing) {
      featuresById[incoming.id] = existing;
    }
    featureOrder.push(incoming.id);
  }
  return { featuresById, featureOrder };
}

function upsertAcceptedFeature(
  current: Pick<LabsStoreState, 'featuresById' | 'featureOrder'>,
  incoming: LabFeatureState,
  reqSeq: number
): {
  accepted: boolean;
  next: Pick<LabsStoreState, 'featuresById' | 'featureOrder'>;
  resolved: LabFeatureState;
} {
  const existing = current.featuresById[incoming.id];
  if (!shouldAcceptFeatureSnapshot(existing, incoming, reqSeq) && existing) {
    return {
      accepted: false,
      next: {
        featuresById: current.featuresById,
        featureOrder: current.featureOrder,
      },
      resolved: existing,
    };
  }
  latestAcceptedSeqById[incoming.id] = reqSeq;
  const exists = current.featureOrder.includes(incoming.id);
  return {
    accepted: true,
    next: {
      featuresById: { ...current.featuresById, [incoming.id]: incoming },
      featureOrder: exists ? current.featureOrder : [...current.featureOrder, incoming.id],
    },
    resolved: incoming,
  };
}

function resetSequenceTrackers(): void {
  lastAppliedListSeq = 0;
  latestAcceptedSeqById = {};
  inFlightList = null;
}

export const useLabsStore = create<LabsStoreState>((set, get) => ({
  ...emptyState(),

  activateScope: (scopeKey, activationId = null) => {
    if (__PANEL_LITE__ || !scopeKey) {
      get().reset();
      return 0;
    }
    // Always mint a fresh monotonic session token per activation so retired
    // provider callbacks from an earlier mount/client/scope can never reuse it.
    storeEpoch += 1;
    resetSequenceTrackers();
    set(emptyState(scopeKey, storeEpoch, activationId));
    return storeEpoch;
  },

  loadFeatures: async (params, options = {}) => {
    if (!isRequestActive(get(), params)) {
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
        if (!isRequestActive(get(), params)) {
          return null;
        }
        const isLatestList = reqSeq >= lastAppliedListSeq;
        if (isLatestList) {
          lastAppliedListSeq = reqSeq;
        }
        let mergedFeatures: LabFeatureState[] = [];
        set((state) => {
          if (isLatestList) {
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
          }

          // Earlier-issued list GET resolved after a newer list GET: still accept
          // any per-feature snapshot carrying a higher authoritative revision,
          // without clobbering the newer list's catalog order or load metadata.
          let nextFeaturesById: Record<string, LabFeatureState> | null = null;
          for (const incoming of features) {
            const existing = state.featuresById[incoming.id];
            if (existing && shouldAcceptFeatureSnapshot(existing, incoming, reqSeq)) {
              if (!nextFeaturesById) {
                nextFeaturesById = { ...state.featuresById };
              }
              nextFeaturesById[incoming.id] = incoming;
              latestAcceptedSeqById[incoming.id] = reqSeq;
            }
          }
          const effectiveFeaturesById = nextFeaturesById ?? state.featuresById;
          mergedFeatures = state.featureOrder
            .map((id) => effectiveFeaturesById[id])
            .filter((item): item is LabFeatureState => Boolean(item));
          return nextFeaturesById ? { featuresById: nextFeaturesById } : state;
        });
        return mergedFeatures;
      } catch (err) {
        if (!isRequestActive(get(), params)) {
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
    if (!isRequestActive(get(), params)) {
      return null;
    }
    const reqSeq = ++requestSeq;
    try {
      const latest = await getLab(params.client, params.credential, featureId);
      if (!isRequestActive(get(), params)) {
        return null;
      }
      let resolved: LabFeatureState = latest;
      set((state) => {
        const merged = upsertAcceptedFeature(state, latest, reqSeq);
        resolved = merged.resolved;
        if (!merged.accepted) {
          return state;
        }
        const hasListError = state.status === 'error' || state.loadError !== null;
        return {
          ...merged.next,
          status: hasListError ? state.status : 'loaded',
          loadError: hasListError ? state.loadError : null,
          lastLoadedAtMs: Date.now(),
        };
      });
      return resolved;
    } catch (err) {
      if (!isRequestActive(get(), params)) {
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
    if (!isRequestActive(get(), params)) {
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

    const reqSeq = ++requestSeq;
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
      if (!isRequestActive(get(), params)) {
        return { ok: false, error: { kind: 'unavailable', timestamp: Date.now() } };
      }
      let resolved: LabFeatureState = updated;
      set((state) => {
        const merged = upsertAcceptedFeature(state, updated, reqSeq);
        resolved = merged.resolved;
        return {
          status: 'loaded',
          ...merged.next,
          pendingById: { ...state.pendingById, [featureId]: false },
          mutationErrorById: { ...state.mutationErrorById, [featureId]: null },
          lastLoadedAtMs: Date.now(),
        };
      });
      return { ok: true, state: resolved };
    } catch (err) {
      if (!isRequestActive(get(), params)) {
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
        if (!isRequestActive(get(), params)) {
          return { ok: false, error: { kind: 'unavailable', timestamp: Date.now() } };
        }
        const caughtUp = Boolean(
          refreshedState &&
            (baseError.currentRevision === undefined ||
              refreshedState.revision >= baseError.currentRevision)
        );
        error = { ...baseError, refreshed: caughtUp };
      }

      set((state) => ({
        pendingById: { ...state.pendingById, [featureId]: false },
        mutationErrorById: { ...state.mutationErrorById, [featureId]: error },
      }));
      return { ok: false, error, ...(refreshedState ? { refreshedState } : {}) };
    }
  },

  setFeatureConfig: async (params, featureId, config, expectedRevision) => {
    if (!isRequestActive(get(), params)) {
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

    const reqSeq = ++requestSeq;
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
      if (!isRequestActive(get(), params)) {
        return { ok: false, error: { kind: 'unavailable', timestamp: Date.now() } };
      }
      let resolved: LabFeatureState = updated;
      set((state) => {
        const merged = upsertAcceptedFeature(state, updated, reqSeq);
        resolved = merged.resolved;
        return {
          status: 'loaded',
          ...merged.next,
          pendingById: { ...state.pendingById, [featureId]: false },
          mutationErrorById: { ...state.mutationErrorById, [featureId]: null },
          lastLoadedAtMs: Date.now(),
        };
      });
      return { ok: true, state: resolved };
    } catch (err) {
      if (!isRequestActive(get(), params)) {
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
        if (!isRequestActive(get(), params)) {
          return { ok: false, error: { kind: 'unavailable', timestamp: Date.now() } };
        }
        const caughtUp = Boolean(
          refreshedState &&
            (baseError.currentRevision === undefined ||
              refreshedState.revision >= baseError.currentRevision)
        );
        error = { ...baseError, refreshed: caughtUp };
      }

      set((state) => ({
        pendingById: { ...state.pendingById, [featureId]: false },
        mutationErrorById: { ...state.mutationErrorById, [featureId]: error },
      }));
      return { ok: false, error, ...(refreshedState ? { refreshedState } : {}) };
    }
  },

  clearMutationError: (session, featureId) => {
    if (!isSessionTokenActive(get(), session)) {
      return;
    }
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
