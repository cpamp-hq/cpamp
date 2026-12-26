export type {
  LabFeatureListResponse,
  LabFeatureManifest,
  LabFeatureState,
  LabKind,
  LabLifecycle,
  LabNavProjectionItem,
  LabPageProps,
  LabRegistry,
  LabRuntimeState,
  LabsLoadStatus,
  LabsMutationError,
  LabsMutationErrorKind,
  LabsMutationResult,
  LabSlotBinding,
  LabSlotRenderProps,
  ResolvedLabSlot,
} from './types';

export {
  buildLabNavId,
  createLabRegistry,
  DEFAULT_LABS_REGISTRY,
  isValidLabFeatureId,
  isValidLabSlotId,
  LAB_FEATURE_ID_PATTERN,
  LAB_SLOT_ID_PATTERN,
  LABS_ROOT_ROUTE,
  LABS_SETTINGS_FEATURE_RESERVED_ID,
  LABS_SETTINGS_ROUTE,
  projectEffectiveLabNavItems,
} from './registry';
export { buildLabRoutePath } from './routes';

export {
  getLab,
  isLabsAuthError,
  isLabsFeatureDisabledError,
  isLabsNotFoundError,
  isLabsPreconditionError,
  isLabsRevisionConflictError,
  isLabsValidationError,
  listLabs,
  parseLabFeatureState,
  setLabConfig,
  setLabEnabled,
} from './api';

export {
  useLabsStore,
  type LabsRequestContext,
  type LabsSessionIdentity,
  type LabsStoreState,
} from './useLabsStore';

export {
  LabsAuthorityContext,
  useLabsAuthority,
  type LabsAuthorityContextValue,
} from './LabsAuthorityContext';

export {
  LabsAuthorityProvider,
  type LabsAuthorityProviderProps,
} from './LabsAuthorityProvider';

export {
  buildLabFeedbackTemplate,
  deriveFeedbackStatusSummary,
  LABS_GITHUB_ISSUES_NEW_URL,
  sanitizeFeedbackText,
  type LabFeedbackStatusSummary,
  type LabFeedbackTemplate,
  type LabFeedbackTemplateInput,
} from './feedback';

export { LabSlot, type LabSlotProps } from './LabSlot';
export { LabsChunkErrorBoundary, LabsLazyChunk } from './LabsChunkErrorBoundary';
export { LabsRouteGate, type LabsRouteGateProps } from './LabsRouteGate';
export { LabsSettingsPage } from './LabsSettingsPage';
export { LabsRouteView, type LabsRouteViewProps } from './LabsRouteView';
