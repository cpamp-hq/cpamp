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
if (typeof globalThis.window.dispatchEvent !== 'function') {
  Object.defineProperty(globalThis.window, 'dispatchEvent', {
    configurable: true,
    writable: true,
    value: () => true,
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
import zhCNLocale from '@/i18n/locales/zh-CN.json';
import type * as ApiModule from '@/services/api';
import { apiClient } from '@/services/api/client';
import type * as StoresModule from '@/stores';
import type { PluginStoreEntry, PluginStoreResponse } from '@/types';
import { PluginInstallGateModal } from './components/PluginInstallGateModal';
import { PluginStorePage } from './PluginStorePage';
import { PLUGIN_STORE_UI_STATE_STORAGE_KEY } from './pluginStoreUiState';
const mocks = vi.hoisted(() => ({
  authState: {
    apiBase: 'https://cpa.test',
    managementKey: 'secret',
    connectionStatus: 'connected',
    supportsPlugin: true,
  },
  useRealStoreList: false,
  list: vi.fn(),
  install: vi.fn(),
  deletePlugin: vi.fn(),
  showNotification: vi.fn(),
  showConfirmation: vi.fn(),
  clearCache: vi.fn(),
}));
vi.mock('@/stores', async (importOriginal) => {
  const actual = await importOriginal<typeof StoresModule>();
  return {
    pickLocalizedText: actual.pickLocalizedText,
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
  };
});

vi.mock('@/services/api', async (importOriginal) => {
  const actual = await importOriginal<typeof ApiModule>();
  return {
    ...actual,
    pluginsApi: { deletePlugin: mocks.deletePlugin },
    pluginStoreApi: {
      list: (...args: Parameters<typeof actual.pluginStoreApi.list>) =>
        mocks.useRealStoreList ? actual.pluginStoreApi.list(...args) : mocks.list(...args),
      install: mocks.install,
    },
  };
});

vi.mock('@/components/ui/Modal', () => ({
  Modal: ({
    open,
    title,
    children,
    footer,
  }: {
    open: boolean;
    title?: React.ReactNode;
    children?: React.ReactNode;
    footer?: React.ReactNode;
  }) =>
    open ? (
      <div data-testid="modal">
        <div data-testid="modal-title">{title}</div>
        <div>{children}</div>
        <div data-testid="modal-footer">{footer}</div>
      </div>
    ) : null,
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

const extractText = (node: unknown): string => {
  if (typeof node === 'string' || typeof node === 'number') return String(node);
  if (Array.isArray(node)) return node.map(extractText).join('');
  if (node && typeof node === 'object' && 'children' in node) {
    return extractText(node.children);
  }
  return '';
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
    mocks.authState.apiBase = 'https://cpa.test';
    mocks.authState.managementKey = 'secret';
    mocks.authState.connectionStatus = 'connected';
    mocks.authState.supportsPlugin = true;
    mocks.useRealStoreList = false;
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

  it('decodes metadata, picks localized name/description, and renders installType and repository link', async () => {
    await i18n.changeLanguage('zh-CN');
    mocks.list.mockResolvedValue({
      ...storeResponse,
      plugins: [
        buildStoreEntry({
          storeId: 'official:localized',
          id: 'localized',
          name: 'Base &amp; Name',
          description: 'Base &amp; Desc',
          author: 'Au&amp;thor',
          license: 'MIT&amp;',
          installType: 'github-release',
          repository: 'https://github.com/router-for-me/localized',
          tags: ['Tag&amp;One', 'two'],
          logo: '/v0/resource/plugins/other-plugin/logo.svg',
          locales: {
            'zh-CN': {
              name: '本地化 & 名称',
              description: '本地化 & 描述',
            },
          },
        }),
      ],
    });

    await act(async () => {
      renderer = create(
        <MemoryRouter>
          <PluginStorePage />
        </MemoryRouter>
      );
      await flushPromises();
    });

    const tree = JSON.stringify(renderer!.toJSON());
    expect(tree).toContain('本地化 & 名称');
    expect(tree).toContain('本地化 & 描述');
    expect(tree).toContain('Au&thor');
    expect(tree).toContain('MIT&');
    expect(tree).toContain('github-release');
    expect(tree).toContain('router-for-me/localized');
    // Another plugin's resource path must never resolve as this entry's logo.
    expect(tree).not.toContain('/v0/resource/plugins/other-plugin/logo.svg');
    const labels = renderer!.root
      .findAllByType('span')
      .map((node) => node.props.children)
      .filter((child) => typeof child === 'string') as string[];
    expect(labels.some((label) => label.includes(zhCNLocale.plugin_store.meta_install_type))).toBe(
      true
    );
  });

  it('decodes raw HTML entities exactly once end-to-end through pluginStoreApi.list and normalizeStoreEntry', async () => {
    await i18n.changeLanguage('zh-CN');
    mocks.useRealStoreList = true;
    const rawPayload = {
      plugins_enabled: true,
      plugins_dir: 'plugins',
      sources: [{ id: 'community', name: 'Community &amp;lt;tag&amp;gt;', url: 'https://community.test/reg.json' }],
      source_errors: [],
      plugins: [
        {
          store_id: 'community:e2e-entity',
          source_id: 'community',
          source_name: 'Source &amp;lt;tag&amp;gt;',
          id: 'e2e-entity',
          name: 'Localized Base &amp;lt;tag&amp;gt;',
          description: 'Localized Base Desc &amp;lt;tag&amp;gt;',
          author: 'Author &amp;lt;tag&amp;gt;',
          license: 'MIT &amp;lt;tag&amp;gt;',
          install_type: 'local',
          tags: ['Tag &amp;lt;tag&amp;gt;'],
          locales: {
            'zh-CN': {
              name: '本地 &amp;lt;tag&amp;gt;',
              description: '描述 &amp;lt;tag&amp;gt;',
            },
          },
        },
        {
          store_id: 'community:e2e-base',
          source_id: 'community',
          source_name: 'Source &amp;lt;tag&amp;gt;',
          id: 'e2e-base',
          name: 'Base &amp;lt;tag&amp;gt;',
          description: 'Desc &amp;lt;tag&amp;gt;',
          author: 'Author2 &amp;lt;tag&amp;gt;',
          license: 'Apache &amp;lt;tag&amp;gt;',
          install_type: 'local',
          tags: ['BaseTag &amp;lt;tag&amp;gt;'],
        },
      ],
    };
    const getSpy = vi.spyOn(apiClient, 'get').mockResolvedValue(rawPayload);

    await act(async () => {
      renderer = create(
        <MemoryRouter>
          <PluginStorePage />
        </MemoryRouter>
      );
      await flushPromises();
    });

    expect(getSpy).toHaveBeenCalled();
    const tree = JSON.stringify(renderer!.toJSON());
    expect(tree).toContain('本地 &lt;tag&gt;');
    expect(tree).toContain('描述 &lt;tag&gt;');
    expect(tree).toContain('Base &lt;tag&gt;');
    expect(tree).toContain('Desc &lt;tag&gt;');
    expect(tree).toContain('Author &lt;tag&gt;');
    expect(tree).toContain('MIT &lt;tag&gt;');
    expect(tree).toContain('Source &lt;tag&gt;');
    expect(tree).toContain('Tag &lt;tag&gt;');
    expect(tree).not.toContain('<tag>');
  });

  it('catches failed third-party gated installs in handleGateConfirm without unhandled rejections', async () => {
    const thirdPartyEntry = buildStoreEntry({
      storeId: 'community:risky',
      sourceId: 'community',
      sourceName: 'Community',
      sourceUrl: 'https://community.test/reg.json',
      id: 'risky',
      name: 'Risky Plugin',
    });
    mocks.list.mockResolvedValue({
      ...storeResponse,
      sources: [{ id: 'community', name: 'Community', url: 'https://community.test/reg.json' }],
      plugins: [thirdPartyEntry],
    });
    mocks.install.mockRejectedValueOnce(new Error('checksum mismatch'));

    const unhandled: unknown[] = [];
    const onUnhandled = (event: PromiseRejectionEvent) => {
      unhandled.push(event.reason);
    };
    if (typeof window.addEventListener === 'function') {
      window.addEventListener('unhandledrejection', onUnhandled);
    }
    try {
      await act(async () => {
        renderer = create(
          <MemoryRouter>
            <PluginStorePage />
          </MemoryRouter>
        );
        await flushPromises();
      });

      // Open install options modal -> confirm -> opens gate modal.
      const installBtn = renderer!.root
        .findAllByType('button')
        .find((node) => extractText(node).trim() === enLocale.plugin_store.install)!;
      await act(async () => {
        installBtn.props.onClick();
        await flushPromises();
      });
      const continueBtn = renderer!.root
        .findByProps({ 'data-testid': 'modal-footer' })
        .findAllByType('button')
        .find((node) => extractText(node).trim() === enLocale.plugin_store.install)!;
      await act(async () => {
        await continueBtn.props.onClick();
        await flushPromises();
      });

      const gateModal = renderer!.root.findByType(PluginInstallGateModal);
      expect(gateModal.props.open).toBe(true);
      await act(async () => {
        await expect(gateModal.props.onConfirm()).resolves.toBeUndefined();
        await flushPromises();
      });

      expect(mocks.install).toHaveBeenCalledTimes(1);
      expect(mocks.showNotification).toHaveBeenCalledWith(
        expect.stringContaining('checksum mismatch'),
        'error'
      );
      expect(renderer!.root.findByType(PluginInstallGateModal).props.open).toBe(true);
      expect(unhandled).toHaveLength(0);
    } finally {
      if (typeof window.removeEventListener === 'function') {
        window.removeEventListener('unhandledrejection', onUnhandled);
      }
    }
  });
  it('passes requestScope and aborts waitForPluginStoreState polling on connection switch or unmount', async () => {
    vi.useFakeTimers();
    try {
      const installEntry = buildStoreEntry({
        storeId: 'official:demo',
        id: 'demo',
        name: 'Demo Plugin',
        version: '1.0.0',
      });
      mocks.list.mockResolvedValue({
        ...storeResponse,
        plugins: [installEntry],
      });
      mocks.install.mockResolvedValueOnce({ status: 'ok', restartRequired: false });

      await act(async () => {
        renderer = create(
          <MemoryRouter>
            <PluginStorePage />
          </MemoryRouter>
        );
        await flushPromises();
      });
      expect(mocks.list).toHaveBeenCalledWith({
        apiBase: 'https://cpa.test',
        managementKey: 'secret',
      });

      const installBtn = renderer!.root
        .findAllByType('button')
        .find((node) => extractText(node).trim() === enLocale.plugin_store.install)!;
      await act(async () => {
        installBtn.props.onClick();
        await flushPromises();
      });

      let confirmPromise: Promise<void> | undefined;
      const confirmBtn = renderer!.root
        .findByProps({ 'data-testid': 'modal-footer' })
        .findAllByType('button')
        .find((node) => extractText(node).trim() === enLocale.plugin_store.install)!;
      act(() => {
        confirmPromise = confirmBtn.props.onClick();
      });
      await flushPromises();

      // Switch connection mid-poll -> useLayoutEffect aborts polling and reloads for new scope.
      await act(async () => {
        mocks.authState.apiBase = 'https://other-cpa.test';
        renderer!.update(
          <MemoryRouter>
            <PluginStorePage />
          </MemoryRouter>
        );
        await flushPromises();
      });
      await act(async () => {
        await vi.advanceTimersByTimeAsync(1_000);
        await confirmPromise;
        await flushPromises();
      });

      expect(mocks.list).toHaveBeenLastCalledWith({
        apiBase: 'https://other-cpa.test',
        managementKey: 'secret',
      });
      expect(mocks.showNotification).not.toHaveBeenCalledWith(
        expect.anything(),
        'error'
      );
    } finally {
      vi.useRealTimers();
    }
  });

  it('emits warning instead of success when waitForPluginStoreState times out during install or reinstall', async () => {
    vi.useFakeTimers();
    try {
      const installEntry = buildStoreEntry({
        storeId: 'official:demo',
        id: 'demo',
        name: 'Demo Plugin',
        version: '1.0.0',
        installed: false,
      });
      mocks.list.mockResolvedValue({
        ...storeResponse,
        plugins: [installEntry],
      });
      mocks.install.mockResolvedValue({ status: 'ok', restartRequired: false });

      await act(async () => {
        renderer = create(
          <MemoryRouter>
            <PluginStorePage />
          </MemoryRouter>
        );
        await flushPromises();
      });

      const installBtn = renderer!.root
        .findAllByType('button')
        .find((node) => extractText(node).trim() === enLocale.plugin_store.install)!;
      await act(async () => {
        installBtn.props.onClick();
        await flushPromises();
      });

      let confirmPromise: Promise<void> | undefined;
      const confirmBtn = renderer!.root
        .findByProps({ 'data-testid': 'modal-footer' })
        .findAllByType('button')
        .find((node) => extractText(node).trim() === enLocale.plugin_store.install)!;
      act(() => {
        confirmPromise = confirmBtn.props.onClick();
      });

      await act(async () => {
        await vi.advanceTimersByTimeAsync(20_000);
        await confirmPromise;
        await flushPromises();
      });

      expect(mocks.showNotification).toHaveBeenCalledWith(
        enLocale.plugin_store.install_refresh_timeout,
        'warning'
      );
      expect(mocks.showNotification).not.toHaveBeenCalledWith(expect.anything(), 'success');

      // Reinstall timeout must also emit warning rather than success.
      mocks.showNotification.mockClear();
      const installedEntry = buildStoreEntry({
        storeId: 'official:demo',
        id: 'demo',
        name: 'Demo Plugin',
        version: '1.0.0',
        installed: true,
        installedVersion: '1.0.0',
      });
      mocks.list
        .mockResolvedValueOnce({
          ...storeResponse,
          plugins: [installedEntry],
        })
        .mockResolvedValue({
          ...storeResponse,
          plugins: [{ ...installedEntry, installed: false, installedVersion: '' }],
        });
      mocks.deletePlugin.mockResolvedValueOnce({ status: 'ok', restartRequired: false });
      mocks.showConfirmation.mockImplementationOnce(
        ({ onConfirm }: { onConfirm?: () => Promise<void> }) => {
          confirmPromise = onConfirm?.();
        }
      );

      await act(async () => {
        renderer!.unmount();
        renderer = create(
          <MemoryRouter>
            <PluginStorePage />
          </MemoryRouter>
        );
        await flushPromises();
      });

      const reinstallBtn = renderer!.root
        .findAllByType('button')
        .find((node) => extractText(node).trim() === enLocale.plugin_store.reinstall_plugin)!;
      act(() => {
        reinstallBtn.props.onClick();
      });

      await act(async () => {
        await flushPromises();
        await vi.advanceTimersByTimeAsync(20_000);
        await confirmPromise;
        await flushPromises();
      });

      expect(mocks.showNotification).toHaveBeenCalledWith(
        enLocale.plugin_store.install_refresh_timeout,
        'warning'
      );
      expect(mocks.showNotification).not.toHaveBeenCalledWith(expect.anything(), 'success');
    } finally {
      vi.useRealTimers();
    }
  });
});
