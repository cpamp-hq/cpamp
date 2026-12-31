import { Component, Suspense, type ErrorInfo, type ReactNode } from 'react';
import { useLabsAuthority } from './LabsAuthorityContext';

interface LabSlotErrorBoundaryProps {
  readonly resetKey: string;
  readonly fallback: ReactNode;
  readonly children: ReactNode;
}

interface LabSlotErrorBoundaryState {
  readonly hasError: boolean;
}

class LabSlotErrorBoundary extends Component<LabSlotErrorBoundaryProps, LabSlotErrorBoundaryState> {
  state: LabSlotErrorBoundaryState = { hasError: false };

  static getDerivedStateFromError(): LabSlotErrorBoundaryState {
    return { hasError: true };
  }

  componentDidUpdate(prevProps: LabSlotErrorBoundaryProps): void {
    if (this.state.hasError && prevProps.resetKey !== this.props.resetKey) {
      this.setState({ hasError: false });
    }
  }

  componentDidCatch(_error: Error, _info: ErrorInfo): void {
    // Fail closed to the host fallback without surfacing or breaking the host form.
  }

  render(): ReactNode {
    if (this.state.hasError) {
      return this.props.fallback;
    }
    return this.props.children;
  }
}

export interface LabSlotProps<TProps = Record<string, unknown>> {
  /** Stable compile-time extension point ID (e.g. `ai-provider.proxy-url`). */
  readonly slotId: string;
  /** Optional explicit Lab feature ID expected to occupy this slot. */
  readonly featureId?: string;
  /** Host-provided state/callbacks forwarded to the active Lab slot component. */
  readonly slotProps?: TProps;
  /** Rebind only the experimental control when a host reuses an editor for another item. */
  readonly instanceKey?: string;
  /** Default host UI rendered verbatim when the slot is inactive, unavailable, or in Panel Lite. */
  readonly fallback: ReactNode;
}

/**
 * Explicit compile-time extension point for embedded/composite Lab features.
 *
 * When in Panel Lite, outside an authenticated Full Web Console, before the
 * target feature is authoritatively effective, or if loading fails, renders
 * `fallback` directly with zero extra requests and without unmounting the host.
 */
export function LabSlot<TProps = Record<string, unknown>>({
  slotId,
  featureId,
  slotProps,
  instanceKey,
  fallback,
}: LabSlotProps<TProps>) {
  const authority = useLabsAuthority();

  if (__PANEL_LITE__ || !authority || !authority.available) {
    return <>{fallback}</>;
  }

  const binding = authority.registry.resolveSlot(slotId, featureId);
  if (!binding) {
    return <>{fallback}</>;
  }

  const featureState = authority.featuresById[binding.manifest.id];
  if (!featureState || featureState.effective !== true) {
    return <>{fallback}</>;
  }

  const SlotComponent = binding.lazyComponent;
  const resetKey = `${binding.manifest.id}:${slotId}:${featureState.revision}`;

  return (
    <LabSlotErrorBoundary key={instanceKey} resetKey={resetKey} fallback={<>{fallback}</>}>
      <Suspense fallback={<>{fallback}</>}>
        <SlotComponent
          featureId={binding.manifest.id}
          slotId={slotId}
          featureState={featureState}
          fallback={fallback}
          slotProps={(slotProps ?? {}) as Record<string, unknown>}
        />
      </Suspense>
    </LabSlotErrorBoundary>
  );
}
