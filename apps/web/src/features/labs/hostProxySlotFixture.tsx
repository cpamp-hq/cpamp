import { useState, type ReactNode } from 'react';
import { vi } from 'vitest';
import { LabsAuthorityContext, type LabsAuthorityContextValue } from './LabsAuthorityContext';
import { createLabRegistry } from './registry';
import type { LabFeatureState, LabSlotRenderProps } from './types';
import type { ProxyUrlComboboxProps } from './proxyDirectory/types';

export const SELECTED_PROXY = 'http://selected.example:8080';

/** A real lazy LabSlot binding with an observable selection operation. */
export function createHostProxySlotFixture() {
  const load = vi.fn(async () => ({
    default: ({ slotProps }: LabSlotRenderProps) => {
      const props = slotProps as unknown as ProxyUrlComboboxProps;
      return (
        <button type="button" data-testid="proxy-slot-select" data-value={props.value}
          data-credentials={String(props.allowCredentials)}
          data-empty-fallback={String(props.allowEmptyGlobalFallback)}
          disabled={props.disabled} onClick={() => props.onChange(SELECTED_PROXY)}>
          select proxy
        </button>
      );
    },
  }));
  const registry = createLabRegistry([{
    id: 'proxy_directory', lifecycle: 'experimental', kind: 'embedded',
    nameKey: 'fixture.name', descriptionKey: 'fixture.description',
    slotId: 'form.proxy-url', loadSlotComponent: load,
  }]);
  function Harness({ children }: { children: ReactNode }) {
    const [enabled, setEnabled] = useState(false);
    const state: LabFeatureState = {
      id: 'proxy_directory', lifecycle: 'experimental', kind: 'embedded', supported: true,
      enabled, configured: true, effective: enabled, revision: 1, config: {}, reason: '', updated_at_ms: 0,
    };
    const authority: LabsAuthorityContextValue = {
      available: true, status: 'loaded', featuresById: { proxy_directory: state },
      featureOrder: ['proxy_directory'], loadError: null, pendingById: {}, mutationErrorById: {}, registry,
      refreshAll: async () => {}, refreshFeature: async () => state,
      setFeatureEnabled: async () => ({ ok: true, state }),
      setFeatureConfig: async () => ({ ok: true, state }), clearMutationError: () => {},
    };
    return <LabsAuthorityContext.Provider value={authority}>
      <button type="button" data-testid="proxy-slot-toggle" onClick={() => setEnabled((value) => !value)}>toggle lab</button>
      {children}
    </LabsAuthorityContext.Provider>;
  }
  return { Harness, load };
}
