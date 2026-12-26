import { createContext, useContext } from 'react';
import type { FullWebCredential, PublicApiClient } from '@/fullweb/publicApi';
import type {
  LabFeatureState,
  LabRegistry,
  LabsLoadStatus,
  LabsMutationError,
  LabsMutationResult,
} from './types';

/**
 * Pure React Context bridge for Full Web Labs authority.
 *
 * Intentionally carries zero runtime imports of Full Web transport, Zustand
 * stores, or Labs UI components so shared layout and `LabSlot` consumers stay
 * completely isolated from Labs code and network traffic in Panel Lite builds.
 */
export interface LabsAuthorityContextValue {
  readonly available: boolean;
  readonly status: LabsLoadStatus;
  readonly featuresById: Readonly<Record<string, LabFeatureState>>;
  readonly featureOrder: readonly string[];
  readonly loadError: LabsMutationError | null;
  readonly pendingById: Readonly<Record<string, boolean>>;
  readonly mutationErrorById: Readonly<Record<string, LabsMutationError | null>>;
  readonly registry: LabRegistry;
  readonly refreshAll: (options?: { force?: boolean }) => Promise<void>;
  readonly refreshFeature: (featureId: string) => Promise<LabFeatureState | null>;
  readonly setFeatureEnabled: (featureId: string, enabled: boolean) => Promise<LabsMutationResult>;
  readonly setFeatureConfig: (
    featureId: string,
    config: Record<string, unknown>,
    expectedRevision: number
  ) => Promise<LabsMutationResult>;
  readonly clearMutationError: (featureId: string) => void;
  /** Run an operation only during the captured, effective feature revision. */
  readonly requestForFeature?: <T>(
    featureId: string,
    revision: number,
    request: (client: PublicApiClient, credential: FullWebCredential) => Promise<T>
  ) => Promise<T>;
}

export const LabsAuthorityContext = createContext<LabsAuthorityContextValue | null>(null);

export function useLabsAuthority(): LabsAuthorityContextValue | null {
  return useContext(LabsAuthorityContext);
}
