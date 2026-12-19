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

import { MemoryRouter } from 'react-router-dom';
import { act, create, type ReactTestRenderer } from 'react-test-renderer';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import i18n from '@/i18n';
import { Select } from '@/components/ui/Select';
import enLocale from '@/i18n/locales/en.json';
import type { PluginStoreEntry, PluginStoreResponse } from '@/types';
import { PluginStorePage } from './PluginStorePage';
import { PLUGIN_STORE_UI_STATE_STORAGE_KEY } from './pluginStoreUiState';

const mocks = vi.hoisted(() => ({
  authState: {
    apiBase: 'https://cpa.test',
    managementKey: 'secret',
    connectionStatus: 'connected',
    supportsPlugin: true,
  },
  list: vi.fn(),
  install: vi.fn(),
  deletePlugin: vi.fn(),
  showNotification: vi.fn(),
  showConfirmation: vi.fn(),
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
      showNotification: (...args: unknown[]) => void;
      showConfirmation: (...args: unknown[]) => void;
    }) => unknown
  ) => {
    const state = {
      showNotification: mocks.showNotification,
      showConfirmation: mocks.showConfirmation,
    };
    return selector ? selector(state) : state;
  },
}));

vi.mock('@/services/api', () => ({
  pluginsApi: { deletePlugin: mocks.deletePlugin },
  pluginStoreApi: { list: mocks.list, install: mocks.install },
}));

function buildStoreEntry(overrides: Partial<PluginStoreEntry> = {}): PluginStoreEntry {
  return {
    storeId: 'official:demo',
    sourceId: 'official',
    sourceName: 'official',
    sourceUrl: '',
    id: 'demo',
    name: 'Demo Plugin',
    description: '',
    author: 'tester',
    version: '1.0.0',
    repository: 'https://github.com/router-for-me/demo',
    installType: 'local',
    authRequired: false,
    authConfigured: false,
    platforms: [],
    logo: '',
    homepage: '',
    license: '',
    tags: [],
    installed: false,
    installedVersion: '',
    path: '',
    configured: false,
    registered: false,
    enabled: false,
    effectiveEnabled: false,
    updateAvailable: false,
    ...overrides,
  };
}

const storeResponse: PluginStoreResponse = {
  pluginsEnabled: true,
  pluginsDir: 'plugins',
  sources: [{ id: 'official', name: 'official', url: '' }],
  sourceErrors: [],
  plugins: [
    buildStoreEntry({
      storeId: 'official:updatable',
      id: 'updatable',
      name: 'Updatable Plugin',
      version: '2.0.0',
      installed: true,
      installedVersion: '1.0.0',
      updateAvailable: true,
    }),
    buildStoreEntry({
      storeId: 'official:installed-only',
      id: 'installed-only',
      name: 'Installed Plugin',
      installed: true,
      installedVersion: '1.0.0',
    }),
    buildStoreEntry({
      storeId: 'official:available',
      id: 'available',
      name: 'Available Plugin',
    }),
  ],
};

async function flushPromises() {
  await Promise.resolve();
  await Promise.resolve();
  await Promise.resolve();
}

function findPageSizeSelect(renderer: ReactTestRenderer) {
  const select = renderer.root
    .findAllByType(Select)
    .find((node) => node.props.ariaLabel === enLocale.monitoring.page_size_label);
  expect(select).toBeDefined();
  return select!;
}

describe('PluginStorePage UI preference persistence', () => {
  let renderer: ReactTestRenderer | undefined;

  beforeEach(async () => {
    memoryStorage.clear();
    await i18n.changeLanguage('en');
    mocks.list.mockReset();
    mocks.list.mockResolvedValue(storeResponse);
    mocks.install.mockReset();
    mocks.deletePlugin.mockReset();
    mocks.showNotification.mockReset();
    mocks.showConfirmation.mockReset();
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

  it('restores persisted page size and status filter and persists subsequent changes', async () => {
    memoryStorage.set(
      PLUGIN_STORE_UI_STATE_STORAGE_KEY,
      JSON.stringify({ pageSize: 40, statusFilter: 'updates' })
    );

    await act(async () => {
      renderer = create(
        <MemoryRouter>
          <PluginStorePage />
        </MemoryRouter>
      );
      await flushPromises();
    });

    expect(mocks.list).toHaveBeenCalledTimes(1);
    expect(findPageSizeSelect(renderer!).props.value).toBe('40');
    expect(
      renderer!.root.findByProps({ id: 'plugin-store-filter-updates' }).props['aria-selected']
    ).toBe(true);
    expect(renderer!.root.findAllByType('article')).toHaveLength(1);

    await act(async () => {
      renderer!.root.findByProps({ id: 'plugin-store-filter-installed' }).props.onClick();
      await flushPromises();
    });

    expect(renderer!.root.findAllByType('article')).toHaveLength(2);
    expect(JSON.parse(memoryStorage.get(PLUGIN_STORE_UI_STATE_STORAGE_KEY)!)).toEqual({
      pageSize: 40,
      statusFilter: 'installed',
    });

    const searchInput = renderer!.root.findByProps({
      'aria-label': enLocale.plugin_store.search_label,
    });
    await act(async () => {
      searchInput.props.onChange({ target: { value: 'Updatable' } });
    });
    expect(JSON.parse(memoryStorage.get(PLUGIN_STORE_UI_STATE_STORAGE_KEY)!)).toEqual({
      pageSize: 40,
      statusFilter: 'installed',
    });

    const pageSizeSelect = findPageSizeSelect(renderer!);
    await act(async () => {
      pageSizeSelect.props.onChange('80');
      await flushPromises();
    });

    expect(findPageSizeSelect(renderer!).props.value).toBe('80');
    expect(JSON.parse(memoryStorage.get(PLUGIN_STORE_UI_STATE_STORAGE_KEY)!)).toEqual({
      pageSize: 80,
      statusFilter: 'installed',
    });
  });

  it('normalizes invalid persisted values to defaults and writes them back', async () => {
    memoryStorage.set(
      PLUGIN_STORE_UI_STATE_STORAGE_KEY,
      JSON.stringify({ pageSize: 33, statusFilter: 'pending', filter: 'secret' })
    );

    await act(async () => {
      renderer = create(
        <MemoryRouter>
          <PluginStorePage />
        </MemoryRouter>
      );
      await flushPromises();
    });

    expect(findPageSizeSelect(renderer!).props.value).toBe('20');
    expect(
      renderer!.root.findByProps({ id: 'plugin-store-filter-all' }).props['aria-selected']
    ).toBe(true);
    expect(JSON.parse(memoryStorage.get(PLUGIN_STORE_UI_STATE_STORAGE_KEY)!)).toEqual({
      pageSize: 20,
      statusFilter: 'all',
    });
  });
});
