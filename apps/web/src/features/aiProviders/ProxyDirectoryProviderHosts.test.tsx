import type { ReactNode } from 'react';
import { act, create, type ReactTestRenderer } from 'react-test-renderer';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { Input } from '@/components/ui/Input';
import { createHostProxySlotFixture, SELECTED_PROXY } from '@/features/labs/hostProxySlotFixture';

const mocks = vi.hoisted(() => {
  const config = {
    config: {}, fetchConfig: vi.fn(async () => []),
    updateConfigValue: vi.fn(), clearCache: vi.fn(),
  };
  const auth = { connectionStatus: 'connected', apiBase: '', managementKey: '' };
  return { config, auth, notify: vi.fn(), navigate: vi.fn() };
});
vi.mock('react-i18next', () => ({ useTranslation: () => ({ t: (key: string) => key }) }));
vi.mock('react-router-dom', () => ({
  useLocation: () => ({ state: null }), useNavigate: () => mocks.navigate, useParams: () => ({}),
}));
vi.mock('@/stores', () => ({
  useAuthStore: (selector: (state: typeof mocks.auth) => unknown) => selector(mocks.auth),
  useConfigStore: (selector: (state: typeof mocks.config) => unknown) => selector(mocks.config),
  useNotificationStore: () => ({ showNotification: mocks.notify }),
}));
vi.mock('@/stores/useAuthStore', () => ({
  useAuthStore: (selector: (state: typeof mocks.auth) => unknown) => selector(mocks.auth),
}));
vi.mock('@/services/api', () => ({
  providersApi: { getVertexConfigs: vi.fn(async () => []) }, modelsApi: {}, apiCallApi: {},
  getApiCallErrorMessage: () => '',
}));
vi.mock('@/hooks/useEdgeSwipeBack', () => ({ useEdgeSwipeBack: () => ({ current: null }) }));
vi.mock('@/hooks/useUnsavedChangesGuard', () => ({
  useUnsavedChangesGuard: () => ({ allowNextNavigation: vi.fn(), blocker: null }),
}));
vi.mock('@/components/common/PageTransitionLayer', () => ({ usePageTransitionLayer: () => null }));
vi.mock('@/components/common/SecondaryScreenShell', () => ({
  SecondaryScreenShell: ({ children, floatingAction }: { children: ReactNode; floatingAction?: ReactNode }) => <div>{children}{floatingAction}</div>,
}));
vi.mock('@/components/ui/HeaderInputList', () => ({ HeaderInputList: () => null }));
vi.mock('@/components/ui/ModelInputList', () => ({ ModelInputList: () => null }));
vi.mock('@/components/providers/CoolingPolicySelect', () => ({ CoolingPolicySelect: () => null }));
vi.mock('@/components/providers', () => ({ CoolingPolicySelect: () => null, CredentialWeightInput: () => null }));

import { AiProvidersCodexEditPage } from './AiProvidersCodexEditPage';
import { AiProvidersGeminiEditPage } from './AiProvidersGeminiEditPage';
import { AiProvidersVertexEditPage } from './AiProvidersVertexEditPage';

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

describe('provider proxy Lab host integration', () => {
  beforeEach(() => {
    vi.stubGlobal('window', { addEventListener: vi.fn(), removeEventListener: vi.fn() });
  });
  afterEach(() => vi.unstubAllGlobals());
  it.each([
    ['Codex', AiProvidersCodexEditPage, 'ai_providers.codex_add_modal_proxy_label'],
    ['Gemini', AiProvidersGeminiEditPage, 'ai_providers.gemini_add_modal_proxy_label'],
    ['Vertex', AiProvidersVertexEditPage, 'ai_providers.vertex_add_modal_proxy_label'],
  ] as const)('%s retains its proxy form state across Lab toggles', async (_name, Page, label) => {
    const fixture = createHostProxySlotFixture();
    let renderer!: ReactTestRenderer;
    await act(async () => { renderer = create(<fixture.Harness><Page /></fixture.Harness>); });
    const input = renderer.root.findAllByType(Input).find((node) => node.props.label === label)!;
    await act(async () => input.props.onChange({ target: { value: 'http://draft.example:8080' } }));
    expect(fixture.load).not.toHaveBeenCalled();
    await act(async () => renderer.root.findByProps({ 'data-testid': 'proxy-slot-toggle' }).props.onClick());
    const slot = renderer.root.findByProps({ 'data-testid': 'proxy-slot-select' });
    expect(slot.props['data-value']).toBe('http://draft.example:8080');
    expect(slot.props['data-credentials']).toBe('true');
    expect(slot.props['data-empty-fallback']).toBe('true');
    await act(async () => slot.props.onClick());
    await act(async () => renderer.root.findByProps({ 'data-testid': 'proxy-slot-toggle' }).props.onClick());
    expect(renderer.root.findAllByType(Input).find((node) => node.props.label === label)!.props.value).toBe(SELECTED_PROXY);
    await act(async () => renderer.root.findByProps({ 'data-testid': 'proxy-slot-toggle' }).props.onClick());
    expect(renderer.root.findByProps({ 'data-testid': 'proxy-slot-select' }).props['data-value']).toBe(SELECTED_PROXY);
    await act(async () => renderer.unmount());
  });
});
