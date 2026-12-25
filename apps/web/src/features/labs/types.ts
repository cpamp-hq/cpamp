import type { ComponentType, LazyExoticComponent, ReactNode } from 'react';

export type LabLifecycle = 'experimental' | 'beta' | 'stable' | 'deprecated';

export type LabKind = 'page' | 'embedded' | 'background' | 'composite';

export type LabRuntimeState = 'stopped' | 'running' | 'degraded' | 'unknown';

/**
 * Authoritative Lab feature state returned by Manager Server canonical Public API v2
 * (`GET /api/v2/labs`, `GET /api/v2/labs/{id}`, `PUT /api/v2/labs/{id}/enabled`,
 * `PUT /api/v2/labs/{id}/config`).
 */
export interface LabFeatureState {
  readonly id: string;
  readonly lifecycle: LabLifecycle;
  readonly kind: LabKind;
  readonly supported: boolean;
  readonly enabled: boolean;
  readonly configured: boolean;
  readonly effective: boolean;
  readonly revision: number;
  readonly config: Record<string, unknown>;
  readonly reason: string;
  readonly updated_at_ms: number;
  readonly runtime_state?: LabRuntimeState;
}

export interface LabFeatureListResponse {
  readonly features: LabFeatureState[];
}

export interface LabPageProps {
  readonly featureId: string;
  readonly featureState: LabFeatureState;
  readonly subpath: string;
}

export interface LabSlotRenderProps<TProps = Record<string, unknown>> {
  readonly featureId: string;
  readonly slotId: string;
  readonly featureState: LabFeatureState;
  readonly fallback: ReactNode;
  readonly slotProps: TProps;
}

export interface LabSlotBinding<TProps = Record<string, unknown>> {
  readonly slotId: string;
  readonly loadComponent: () => Promise<{ default: ComponentType<LabSlotRenderProps<TProps>> }>;
}

/**
 * Compile-time static manifest for an official built-in Lab feature.
 */
export interface LabFeatureManifest {
  readonly id: string;
  readonly lifecycle: LabLifecycle;
  readonly kind: LabKind;
  /** i18n key for display title */
  readonly nameKey: string;
  /** i18n key for short description / purpose */
  readonly descriptionKey: string;
  /** Optional i18n key for compact sidebar label */
  readonly shortNameKey?: string;
  /** Optional i18n key explaining deployment/runtime requirements */
  readonly dependenciesKey?: string;
  /** Optional i18n key explaining data retention and exit semantics */
  readonly dataExitNoteKey?: string;
  /** Canonical route path for page/composite features (`/labs/<id>`) */
  readonly routePath?: string;
  /** Stable sidebar navigation item ID (`labs.<id>`) */
  readonly navId?: string;
  /** Lazy page entry for page/composite features */
  readonly loadComponent?: () => Promise<{ default: ComponentType<LabPageProps> }>;
  /** Pre-wrapped lazy component created by `createLabRegistry` (never called until mounted) */
  readonly lazyPageComponent?: LazyExoticComponent<ComponentType<LabPageProps>>;
  /** Explicit slot ID for single-slot embedded/composite features */
  readonly slotId?: string;
  /** Lazy slot component for single-slot embedded/composite features */
  readonly loadSlotComponent?: () => Promise<{ default: ComponentType<LabSlotRenderProps> }>;
  /** Multiple explicit slot bindings for multi-slot embedded/composite features */
  readonly slots?: readonly LabSlotBinding[];
  /** Optional custom sidebar icon renderer */
  readonly renderIcon?: () => ReactNode;
  /** Require an explicit confirmation dialog before enabling */
  readonly requireEnableConfirm?: boolean;
  /** Optional i18n key for enable confirmation body */
  readonly enableConfirmKey?: string;
}

export interface ResolvedLabSlot {
  readonly manifest: LabFeatureManifest;
  readonly slotId: string;
  readonly loadComponent: () => Promise<{ default: ComponentType<LabSlotRenderProps> }>;
  readonly lazyComponent: LazyExoticComponent<ComponentType<LabSlotRenderProps>>;
}

export interface LabRegistry {
  list: () => readonly LabFeatureManifest[];
  get: (featureId: string) => LabFeatureManifest | undefined;
  has: (featureId: string) => boolean;
  getPageFeatureByPath: (pathname: string) => LabFeatureManifest | undefined;
  resolveSlot: (slotId: string, featureId?: string) => ResolvedLabSlot | undefined;
}

export type LabsLoadStatus = 'idle' | 'loading' | 'loaded' | 'error';

export type LabsMutationErrorKind =
  | 'conflict'
  | 'precondition'
  | 'validation'
  | 'not_found'
  | 'auth'
  | 'unavailable';

export interface LabsMutationError {
  readonly kind: LabsMutationErrorKind;
  readonly code?: string;
  readonly message?: string;
  readonly currentRevision?: number;
  /** True when a 409 conflict automatically re-fetched authoritative server state. */
  readonly refreshed?: boolean;
  readonly timestamp: number;
}

export type LabsMutationResult =
  | { readonly ok: true; readonly state: LabFeatureState }
  | {
      readonly ok: false;
      readonly error: LabsMutationError;
      readonly refreshedState?: LabFeatureState;
    };

export interface LabNavProjectionItem {
  readonly id: string;
  readonly featureId: string;
  readonly path: string;
  readonly label: string;
  readonly shortLabel?: string;
  readonly icon?: ReactNode;
}
