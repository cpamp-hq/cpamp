const memoryStorage = new Map<string, string>();
Object.defineProperty(globalThis, 'localStorage', {
  configurable: true,
  value: {
    getItem: (key: string) => memoryStorage.get(key) ?? null,
    setItem: (key: string, value: string) => {
      memoryStorage.set(key, String(value));
    },
    removeItem: (key: string) => {
      memoryStorage.delete(key);
    },
  },
});
if (typeof globalThis.window === 'undefined') {
  Object.defineProperty(globalThis, 'window', {
    configurable: true,
    value: globalThis,
  });
}

(globalThis as typeof globalThis & { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT =
  true;

import type { ReactNode } from 'react';
import { MemoryRouter, useLocation, useNavigate } from 'react-router-dom';
import { act, create, type ReactTestRenderer } from 'react-test-renderer';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import i18n from '@/i18n';
import { PluginsPage } from './PluginsPage';

const mocks = vi.hoisted(() => ({
  authState: {
    apiBase: 'https://cpa.test',
    managementKey: 'secret',
    connectionStatus: 'connected',
    supportsPlugin: true,
  },
  pluginsList: vi.fn(),
  noop: vi.fn(),
  clearCache: vi.fn(),
}));

vi.mock('@/stores', () => ({
  useAuthStore: (selector?: (state: typeof mocks.authState) => unknown) =>
    selector ? selector(mocks.authState) : mocks.authState,
  useConfigStore: (selector?: (state: { clearCache: () => void }) => unknown) => {
    const state = { clearCache: mocks.clearCache };
    return selector ? selector(state) : state;
  },
  useNotificationStore: (
    selector?: (state: {
      showNotification: () => void;
      showConfirmation: () => void;
    }) => unknown
  ) => {
    const state = {
      showNotification: mocks.noop,
      showConfirmation: mocks.noop,
    };
    return selector ? selector(state) : state;
  },
}));

vi.mock('@/services/api', () => ({
  pluginsApi: { list: mocks.pluginsList },
  pluginStoreApi: { list: vi.fn(), install: vi.fn() },
}));

vi.mock('./PluginStorePage', () => ({
  PluginStorePage: ({
    active,
    tabsControl,
  }: {
    active?: boolean;
    tabsControl?: ReactNode;
  }) => (
    <div data-testid="plugin-store-page" data-active={String(Boolean(active))}>
      {tabsControl}
    </div>
  ),
}));

async function flushPromises() {
  await Promise.resolve();
  await Promise.resolve();
  await Promise.resolve();
}

function LocationSearchProbe() {
  const location = useLocation();
  return <span data-testid="location-search">{location.search}</span>;
}

function HistoryControls() {
  const navigate = useNavigate();
  return (
    <>
      <button data-testid="history-back" onClick={() => navigate(-1)} />
      <button data-testid="history-forward" onClick={() => navigate(1)} />
    </>
  );
}

function readLocationSearch(renderer: ReactTestRenderer): string {
  return renderer.root
    .findByProps({ 'data-testid': 'location-search' })
    .children.map((child) => (typeof child === 'string' ? child : ''))
    .join('');
}

function findStorePages(renderer: ReactTestRenderer) {
  return renderer.root.findAllByProps({ 'data-testid': 'plugin-store-page' });
}

function expectTabSelected(
  renderer: ReactTestRenderer,
  tab: 'installed' | 'store',
  expected: boolean
) {
  const tabs = renderer.root.findAllByProps({ id: `segmented-tabs-${tab}` });
  expect(tabs.length).toBeGreaterThan(0);
  for (const tabNode of tabs) {
    expect(tabNode.props['aria-selected']).toBe(expected);
  }
}

describe('PluginsPage URL tab sync', () => {
  let renderer: ReactTestRenderer | undefined;

  beforeEach(async () => {
    await i18n.changeLanguage('en');
    mocks.pluginsList.mockReset();
    mocks.pluginsList.mockResolvedValue({
      pluginsEnabled: true,
      pluginsDir: 'plugins',
      plugins: [],
    });
    mocks.noop.mockReset();
    mocks.clearCache.mockReset();
  });

  afterEach(async () => {
    vi.restoreAllMocks();
    if (renderer) {
      await act(async () => {
        renderer?.unmount();
      });
      renderer = undefined;
    }
  });

  it('syncs the active tab with browser back/forward history and keeps the store mounted once opened', async () => {
    await act(async () => {
      renderer = create(
        <MemoryRouter initialEntries={['/plugins', '/plugins?tab=store']} initialIndex={1}>
          <PluginsPage />
          <LocationSearchProbe />
          <HistoryControls />
        </MemoryRouter>
      );
      await flushPromises();
    });

    expect(readLocationSearch(renderer!)).toBe('?tab=store');
    expect(findStorePages(renderer!)).toHaveLength(1);
    expect(findStorePages(renderer!)[0].props['data-active']).toBe('true');
    expectTabSelected(renderer!, 'store', true);
    expectTabSelected(renderer!, 'installed', false);

    await act(async () => {
      renderer!.root.findByProps({ 'data-testid': 'history-back' }).props.onClick();
      await flushPromises();
    });

    expect(readLocationSearch(renderer!)).toBe('');
    expect(findStorePages(renderer!)).toHaveLength(1);
    expect(findStorePages(renderer!)[0].props['data-active']).toBe('false');
    expectTabSelected(renderer!, 'installed', true);
    expectTabSelected(renderer!, 'store', false);

    await act(async () => {
      renderer!.root.findByProps({ 'data-testid': 'history-forward' }).props.onClick();
      await flushPromises();
    });

    expect(readLocationSearch(renderer!)).toBe('?tab=store');
    expect(findStorePages(renderer!)).toHaveLength(1);
    expect(findStorePages(renderer!)[0].props['data-active']).toBe('true');
    expectTabSelected(renderer!, 'store', true);
    expectTabSelected(renderer!, 'installed', false);
  });

  it('writes tab changes from router search params and preserves unrelated query parameters', async () => {
    await act(async () => {
      renderer = create(
        <MemoryRouter initialEntries={['/plugins?foo=bar']}>
          <PluginsPage />
          <LocationSearchProbe />
        </MemoryRouter>
      );
      await flushPromises();
    });

    expect(readLocationSearch(renderer!)).toBe('?foo=bar');
    expectTabSelected(renderer!, 'installed', true);
    expect(findStorePages(renderer!)).toHaveLength(0);

    await act(async () => {
      renderer!.root.findAllByProps({ id: 'segmented-tabs-store' })[0].props.onClick();
      await flushPromises();
    });

    expect(readLocationSearch(renderer!)).toBe('?foo=bar&tab=store');
    expect(findStorePages(renderer!)).toHaveLength(1);
    expect(findStorePages(renderer!)[0].props['data-active']).toBe('true');
    expectTabSelected(renderer!, 'store', true);

    await act(async () => {
      renderer!.root.findAllByProps({ id: 'segmented-tabs-installed' })[0].props.onClick();
      await flushPromises();
    });

    expect(readLocationSearch(renderer!)).toBe('?foo=bar');
    expect(findStorePages(renderer!)).toHaveLength(1);
    expect(findStorePages(renderer!)[0].props['data-active']).toBe('false');
    expectTabSelected(renderer!, 'installed', true);
  });
});
