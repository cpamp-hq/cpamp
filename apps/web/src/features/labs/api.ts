import {
  PublicApiError,
  type FullWebCredential,
  type PublicApiClient,
} from '@/fullweb/publicApi';
import { isValidLabFeatureId, LABS_SETTINGS_FEATURE_RESERVED_ID } from './registry';
import type {
  LabFeatureListResponse,
  LabFeatureState,
  LabKind,
  LabLifecycle,
  LabRuntimeState,
} from './types';

const VALID_LIFECYCLES: Record<string, true> = {
  experimental: true,
  beta: true,
  stable: true,
  deprecated: true,
};

const VALID_KINDS: Record<string, true> = {
  page: true,
  embedded: true,
  background: true,
  composite: true,
};

const VALID_RUNTIME_STATES: Record<string, true> = {
  stopped: true,
  running: true,
  degraded: true,
  unknown: true,
};

function isPlainObject(value: unknown): value is Record<string, unknown> {
  return value !== null && typeof value === 'object' && !Array.isArray(value);
}

function assertValidFeatureId(featureId: string): void {
  if (!isValidLabFeatureId(featureId) || featureId === LABS_SETTINGS_FEATURE_RESERVED_ID) {
    throw new PublicApiError('routing_unavailable');
  }
}

function assertValidRevision(expectedRevision: number): void {
  if (
    typeof expectedRevision !== 'number' ||
    !Number.isSafeInteger(expectedRevision) ||
    expectedRevision < 0
  ) {
    throw new PublicApiError('http', 400, undefined, 'invalid_lab_request');
  }
}

function assertLabsRuntimeAvailable(): void {
  if (__PANEL_LITE__) {
    throw new PublicApiError('routing_unavailable');
  }
}

export function parseLabFeatureState(raw: unknown): LabFeatureState | null {
  if (!isPlainObject(raw)) return null;
  if (typeof raw.id !== 'string' || !isValidLabFeatureId(raw.id)) return null;
  if (typeof raw.lifecycle !== 'string' || VALID_LIFECYCLES[raw.lifecycle] !== true) return null;
  if (typeof raw.kind !== 'string' || VALID_KINDS[raw.kind] !== true) return null;
  if (
    typeof raw.supported !== 'boolean' ||
    typeof raw.enabled !== 'boolean' ||
    typeof raw.configured !== 'boolean' ||
    typeof raw.effective !== 'boolean'
  ) {
    return null;
  }
  if (
    typeof raw.revision !== 'number' ||
    !Number.isSafeInteger(raw.revision) ||
    raw.revision < 0
  ) {
    return null;
  }
  if (typeof raw.reason !== 'string') return null;
  if (typeof raw.updated_at_ms !== 'number' || !Number.isFinite(raw.updated_at_ms)) return null;

  const config: Record<string, unknown> = isPlainObject(raw.config) ? { ...raw.config } : {};

  let runtimeState: LabRuntimeState | undefined;
  if (raw.runtime_state !== undefined && raw.runtime_state !== '') {
    if (typeof raw.runtime_state !== 'string' || VALID_RUNTIME_STATES[raw.runtime_state] !== true) {
      return null;
    }
    runtimeState = raw.runtime_state as LabRuntimeState;
  }

  return {
    id: raw.id,
    lifecycle: raw.lifecycle as LabLifecycle,
    kind: raw.kind as LabKind,
    supported: raw.supported,
    enabled: raw.enabled,
    configured: raw.configured,
    effective: raw.effective,
    revision: raw.revision,
    config,
    reason: raw.reason,
    updated_at_ms: raw.updated_at_ms,
    ...(runtimeState !== undefined ? { runtime_state: runtimeState } : {}),
  };
}

export async function listLabs(
  client: PublicApiClient,
  credential: FullWebCredential
): Promise<LabFeatureState[]> {
  assertLabsRuntimeAvailable();
  const response = await client.get<LabFeatureListResponse>('labs', credential);
  if (!isPlainObject(response) || !Array.isArray(response.features)) {
    throw new PublicApiError('http', 503, undefined, 'labs_unavailable');
  }
  const features: LabFeatureState[] = [];
  for (const entry of response.features) {
    const parsed = parseLabFeatureState(entry);
    if (parsed) {
      features.push(parsed);
    }
  }
  return features;
}

export async function getLab(
  client: PublicApiClient,
  credential: FullWebCredential,
  featureId: string
): Promise<LabFeatureState> {
  assertLabsRuntimeAvailable();
  assertValidFeatureId(featureId);
  const response = await client.get<LabFeatureState>(`labs/${featureId}`, credential);
  const parsed = parseLabFeatureState(response);
  if (!parsed || parsed.id !== featureId) {
    throw new PublicApiError('http', 503, undefined, 'labs_unavailable');
  }
  return parsed;
}

export async function setLabEnabled(
  client: PublicApiClient,
  credential: FullWebCredential,
  featureId: string,
  enabled: boolean,
  expectedRevision: number
): Promise<LabFeatureState> {
  assertLabsRuntimeAvailable();
  assertValidFeatureId(featureId);
  assertValidRevision(expectedRevision);
  const response = await client.put<LabFeatureState>(
    `labs/${featureId}/enabled`,
    {
      enabled: Boolean(enabled),
      expected_revision: expectedRevision,
    },
    credential
  );
  const parsed = parseLabFeatureState(response);
  if (!parsed || parsed.id !== featureId) {
    throw new PublicApiError('http', 503, undefined, 'labs_unavailable');
  }
  return parsed;
}

export async function setLabConfig(
  client: PublicApiClient,
  credential: FullWebCredential,
  featureId: string,
  config: Record<string, unknown>,
  expectedRevision: number
): Promise<LabFeatureState> {
  assertLabsRuntimeAvailable();
  assertValidFeatureId(featureId);
  assertValidRevision(expectedRevision);
  if (!isPlainObject(config)) {
    throw new PublicApiError('http', 400, undefined, 'invalid_lab_config');
  }
  const response = await client.put<LabFeatureState>(
    `labs/${featureId}/config`,
    {
      config,
      expected_revision: expectedRevision,
    },
    credential
  );
  const parsed = parseLabFeatureState(response);
  if (!parsed || parsed.id !== featureId) {
    throw new PublicApiError('http', 503, undefined, 'labs_unavailable');
  }
  return parsed;
}

export function isLabsRevisionConflictError(err: unknown): err is PublicApiError {
  return (
    err instanceof PublicApiError &&
    err.kind === 'http' &&
    err.status === 409 &&
    err.code === 'lab_revision_conflict'
  );
}

export function isLabsFeatureDisabledError(err: unknown): err is PublicApiError {
  return (
    err instanceof PublicApiError &&
    err.kind === 'http' &&
    err.status === 409 &&
    err.code === 'lab_feature_disabled'
  );
}

export function isLabsPreconditionError(err: unknown): err is PublicApiError {
  return err instanceof PublicApiError && err.kind === 'http' && err.status === 428;
}

export function isLabsNotFoundError(err: unknown): err is PublicApiError {
  return err instanceof PublicApiError && err.kind === 'http' && err.status === 404;
}

export function isLabsValidationError(err: unknown): err is PublicApiError {
  return (
    err instanceof PublicApiError &&
    err.kind === 'http' &&
    err.status === 400 &&
    (err.code === 'invalid_lab_request' || err.code === 'invalid_lab_config')
  );
}

export function isLabsAuthError(err: unknown): err is PublicApiError {
  return err instanceof PublicApiError && err.kind === 'authentication';
}
