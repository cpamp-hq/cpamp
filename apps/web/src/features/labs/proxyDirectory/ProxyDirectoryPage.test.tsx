import type { ReactNode } from 'react';
import type * as ReactDomModule from 'react-dom';
import { act, create, type ReactTestInstance, type ReactTestRenderer } from 'react-test-renderer';
import { afterEach, beforeEach, describe, expect, it, vi, type Mock } from 'vitest';
import { RouteActivityContext } from '@/router/routeActivity';
import type { LabFeatureState } from '../types';
import type { ProxyDirectoryApi } from './api';
import type { ProxyDirectoryItem, ProxyDirectorySnapshot, ProxyProbeResult } from './types';

const mocks = vi.hoisted(() => {
  let currentApi: ProxyDirectoryApi | null = null;
  class MockProxyDirectoryError extends Error {
    readonly code: string;
    readonly status?: number;
    readonly currentRevision?: number;
    constructor(code: string, status?: number, currentRevision?: number, message?: string) {
      super(message ?? code);
      this.name = 'ProxyDirectoryError';
      this.code = code;
      this.status = status;
      this.currentRevision = currentRevision;
    }
  }
  return {
    getCurrentApi: () => currentApi,
    setCurrentApi: (api: ProxyDirectoryApi | null) => {
      currentApi = api;
    },
    showNotification: vi.fn(),
    MockProxyDirectoryError,
  };
});

vi.mock('react-dom', async () => {
  const actual = await vi.importActual<typeof ReactDomModule>('react-dom');
  return { ...actual, createPortal: (node: ReactNode) => node };
});

vi.mock('react-i18next', () => ({
  useTranslation: () => ({
    t: (key: string, options?: Record<string, unknown>) => {
      if (!options) return key;
      const parts = Object.entries(options).map(([k, v]) => `${k}=${String(v)}`);
      return `${key}(${parts.join(',')})`;
    },
    i18n: { language: 'en', resolvedLanguage: 'en' },
  }),
}));

vi.mock('@/stores', () => ({
  useNotificationStore: () => ({
    showNotification: mocks.showNotification,
  }),
}));

vi.mock('@/components/ui/Select', () => ({
  Select: ({
    value,
    options,
    onChange,
    ariaLabel,
    disabled,
  }: {
    value: string;
    options: ReadonlyArray<{ value: string; label: string }>;
    onChange: (value: string) => void;
    ariaLabel?: string;
    disabled?: boolean;
  }) => (
    <select
      aria-label={ariaLabel}
      value={value}
      disabled={disabled}
      onChange={(event) => onChange(event.target.value)}
    >
      {options.map((opt) => (
        <option key={opt.value} value={opt.value}>
          {opt.label}
        </option>
      ))}
    </select>
  ),
}));

vi.mock('./api', () => ({
  useProxyDirectoryApi: () => mocks.getCurrentApi(),
  ProxyDirectoryError: mocks.MockProxyDirectoryError,
}));

import { ProxyDirectoryPage } from './ProxyDirectoryPage';

interface FakeProxyDirectoryApi extends ProxyDirectoryApi {
  list: Mock<ProxyDirectoryApi['list']>;
  create: Mock<ProxyDirectoryApi['create']>;
  update: Mock<ProxyDirectoryApi['update']>;
  remove: Mock<ProxyDirectoryApi['remove']>;
  resolve: Mock<ProxyDirectoryApi['resolve']>;
  test: Mock<ProxyDirectoryApi['test']>;
}

function makeFeatureState(overrides: Partial<LabFeatureState> = {}): LabFeatureState {
  return {
    id: 'proxy_directory',
    lifecycle: 'experimental',
    kind: 'composite',
    supported: true,
    enabled: true,
    configured: true,
    effective: true,
    revision: 1,
    config: {},
    reason: '',
    updated_at_ms: 1735000000000,
    ...overrides,
  };
}

function makeItem(overrides: Partial<ProxyDirectoryItem> = {}): ProxyDirectoryItem {
  return {
    id: 'item-1',
    name: 'US Plain',
    display_url: 'http://us.proxy.example:8080',
    scheme: 'http',
    host: 'us.proxy.example',
    port: 8080,
    has_credentials: false,
    global_compatible: true,
    enabled: true,
    tags: ['us', 'edge'],
    note: 'fast edge',
    fallback_group: 'na',
    updated_at_ms: 1735000000000,
    ...overrides,
  };
}

function createFakeApi(initial: ProxyDirectorySnapshot): FakeProxyDirectoryApi {
  let state: ProxyDirectorySnapshot = initial;
  return {
    list: vi.fn<ProxyDirectoryApi['list']>(async () => state),
    create: vi.fn<ProxyDirectoryApi['create']>(async (input) => {
      state = {
        revision: state.revision + 1,
        items: [
          ...state.items,
          makeItem({
            id: `item-${state.items.length + 1}`,
            name: input.name,
            display_url: input.proxy_url.replace(/\/\/[^@]+@/, '//'),
            has_credentials: input.proxy_url.includes('@'),
            global_compatible: !input.proxy_url.includes('@'),
            enabled: input.enabled,
            tags: input.tags,
            note: input.note,
            fallback_group: input.fallback_group,
          }),
        ],
      };
      return state;
    }),
    update: vi.fn<ProxyDirectoryApi['update']>(async (id, input) => {
      state = {
        revision: state.revision + 1,
        items: state.items.map((item) =>
          item.id === id
            ? {
                ...item,
                name: input.name,
                enabled: input.enabled,
                tags: input.tags,
                note: input.note,
                fallback_group: input.fallback_group,
                display_url: input.proxy_url.replace(/\/\/[^@]+@/, '//'),
                has_credentials: input.clear_credentials
                  ? false
                  : input.proxy_url.includes('@')
                    ? true
                    : item.has_credentials,
                global_compatible: input.clear_credentials
                  ? true
                  : input.proxy_url.includes('@')
                    ? false
                    : item.global_compatible,
              }
            : item
        ),
      };
      return state;
    }),
    remove: vi.fn<ProxyDirectoryApi['remove']>(async (id) => {
      state = {
        revision: state.revision + 1,
        items: state.items.filter((item) => item.id !== id),
      };
      return state;
    }),
    resolve: vi.fn<ProxyDirectoryApi['resolve']>(
      async () => 'socks5://u:p@jp.proxy.example:1080'
    ),
    test: vi.fn<ProxyDirectoryApi['test']>(
      async (): Promise<ProxyProbeResult> => ({
        reachable: true,
        latency_ms: 42,
        error_code: '',
        tested_at_ms: 1735000001000,
      })
    ),
  };
}

function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function findByTestId(root: ReactTestInstance, testId: string): ReactTestInstance | null {
  const matches = root.findAll((node) => node.props?.['data-testid'] === testId);
  return matches.length > 0 ? matches[0] : null;
}

function findSelectByAriaLabel(root: ReactTestInstance, label: string): ReactTestInstance {
  return root.findAll((node) => node.type === 'select' && node.props['aria-label'] === label)[0];
}

function textContent(node: ReactTestInstance): string {
  return node.children
    .map((child) => (typeof child === 'string' ? child : textContent(child)))
    .join('');
}

async function flushMicrotasks() {
  await act(async () => {
    await Promise.resolve();
    await Promise.resolve();
    await Promise.resolve();
  });
}

let renderer: ReactTestRenderer | undefined;

describe('ProxyDirectoryPage', () => {
  beforeEach(() => {
    vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true);
    mocks.showNotification.mockReset();
    mocks.setCurrentApi(null);
  });

  afterEach(() => {
    if (renderer) {
      act(() => renderer!.unmount());
      renderer = undefined;
    }
    vi.unstubAllGlobals();
  });

  it('renders unavailable empty state when API authority is absent', async () => {
    await act(async () => {
      renderer = create(
        <ProxyDirectoryPage
          featureId="proxy_directory"
          featureState={makeFeatureState()}
          subpath=""
        />
      );
    });
    expect(findByTestId(renderer!.root, 'proxy-directory-unavailable')).not.toBeNull();
  });

  it('loads items, displays value-fill notice, filters by search and compatibility, and blocks testing disabled items', async () => {
    const api = createFakeApi({
      revision: 3,
      items: [
        makeItem(),
        makeItem({
          id: 'item-2',
          name: 'JP Auth Residential',
          display_url: 'socks5://jp.proxy.example:1080',
          scheme: 'socks5',
          host: 'jp.proxy.example',
          port: 1080,
          has_credentials: true,
          global_compatible: false,
          enabled: false,
          tags: ['jp'],
          note: 'provider only',
          fallback_group: 'ap-east',
        }),
      ],
    });
    mocks.setCurrentApi(api);

    await act(async () => {
      renderer = create(
        <ProxyDirectoryPage
          featureId="proxy_directory"
          featureState={makeFeatureState()}
          subpath=""
        />
      );
    });
    await flushMicrotasks();

    expect(findByTestId(renderer!.root, 'proxy-directory-notice')).not.toBeNull();
    expect(findByTestId(renderer!.root, 'proxy-directory-item-item-1')).not.toBeNull();
    expect(findByTestId(renderer!.root, 'proxy-directory-item-item-2')).not.toBeNull();
    expect(findByTestId(renderer!.root, 'proxy-test-btn-item-2')!.props.disabled).toBe(true);

    const compatSelect = findSelectByAriaLabel(
      renderer!.root,
      'labs.proxy_directory.control.filter_compat_all'
    );
    await act(async () => {
      compatSelect.props.onChange({ target: { value: 'global' } });
    });
    expect(findByTestId(renderer!.root, 'proxy-directory-item-item-1')).not.toBeNull();
    expect(findByTestId(renderer!.root, 'proxy-directory-item-item-2')).toBeNull();

    await act(async () => {
      findByTestId(renderer!.root, 'proxy-directory-reset-filters')!.props.onClick();
    });
    const search = findByTestId(renderer!.root, 'proxy-directory-search')!;
    await act(async () => {
      search.props.onChange({ target: { value: 'ap-east' } });
    });
    expect(findByTestId(renderer!.root, 'proxy-directory-item-item-1')).toBeNull();
    expect(findByTestId(renderer!.root, 'proxy-directory-item-item-2')).not.toBeNull();
  });

  it('masks pasted URLs, requires explicit Parse, clears paste input, and never leaks secret in notices', async () => {
    const api = createFakeApi({ revision: 1, items: [] });
    mocks.setCurrentApi(api);
    const secret = 'ULTRA_SECRET_TOKEN_XYZ';

    await act(async () => {
      renderer = create(
        <ProxyDirectoryPage
          featureId="proxy_directory"
          featureState={makeFeatureState()}
          subpath=""
        />
      );
    });
    await flushMicrotasks();

    await act(async () => {
      findByTestId(renderer!.root, 'proxy-directory-add-btn')!.props.onClick();
    });
    await flushMicrotasks();

    const pasteInput = findByTestId(renderer!.root, 'proxy-form-paste-input')!;
    expect(pasteInput.props.type).toBe('password');
    expect(pasteInput.props.autoComplete).toBe('new-password');

    await act(async () => {
      pasteInput.props.onChange({
        target: { value: `socks5://alice:${secret}@jp.example.com:1080` },
      });
    });

    // Must not auto-populate before explicit Parse click.
    expect(findByTestId(renderer!.root, 'proxy-form-host')!.props.value).toBe('');

    await act(async () => {
      findByTestId(renderer!.root, 'proxy-form-parse-btn')!.props.onClick();
    });

    expect(findByTestId(renderer!.root, 'proxy-form-paste-input')!.props.value).toBe('');
    expect(findByTestId(renderer!.root, 'proxy-form-host')!.props.value).toBe('jp.example.com');
    expect(findByTestId(renderer!.root, 'proxy-form-port')!.props.value).toBe('1080');
    const passwordInput = findByTestId(renderer!.root, 'proxy-form-password')!;
    expect(passwordInput.props.type).toBe('password');
    expect(passwordInput.props.autoComplete).toBe('new-password');
    const noticeText = textContent(findByTestId(renderer!.root, 'proxy-form-parsed-notice')!);
    expect(noticeText).not.toContain(secret);
    expect(noticeText).not.toContain('alice');
  });

  it('retains API-authored tags unchanged when editing another field', async () => {
    const item = makeItem({ tags: ['zone,us', 'duplicate', 'duplicate'] });
    const api = createFakeApi({ revision: 5, items: [item] });
    mocks.setCurrentApi(api);
    await act(async () => {
      renderer = create(<ProxyDirectoryPage featureId="proxy_directory" featureState={makeFeatureState()} subpath="" />);
    });
    await act(async () => {
      findByTestId(renderer!.root, 'proxy-edit-btn-item-1')!.props.onClick();
    });
    await act(async () => {
      findByTestId(renderer!.root, 'proxy-form-save-btn')!.props.onClick();
    });
    expect(api.update).toHaveBeenCalledWith(item.id, expect.objectContaining({ tags: item.tags }));
  });

  it('blocks changing destination with retained credentials until explicitly cleared or replaced', async () => {
    const credItem = makeItem({
      id: 'cred-1',
      name: 'Auth Proxy',
      display_url: 'http://old.example:8080',
      scheme: 'http',
      host: 'old.example',
      port: 8080,
      has_credentials: true,
      global_compatible: false,
    });
    const api = createFakeApi({ revision: 5, items: [credItem] });
    mocks.setCurrentApi(api);

    await act(async () => {
      renderer = create(
        <ProxyDirectoryPage
          featureId="proxy_directory"
          featureState={makeFeatureState()}
          subpath=""
        />
      );
    });
    await flushMicrotasks();

    await act(async () => {
      findByTestId(renderer!.root, 'proxy-edit-btn-cred-1')!.props.onClick();
    });
    await flushMicrotasks();

    await act(async () => {
      findByTestId(renderer!.root, 'proxy-form-host')!.props.onChange({
        target: { value: 'new-destination.example' },
      });
    });

    expect(findByTestId(renderer!.root, 'proxy-form-endpoint-change-warning')).not.toBeNull();
    expect(findByTestId(renderer!.root, 'proxy-form-save-btn')!.props.disabled).toBe(true);
    await act(async () => {
      findByTestId(renderer!.root, 'proxy-form-save-btn')!.props.onClick();
    });
    expect(api.update).not.toHaveBeenCalled();

    const credModeSelect = findSelectByAriaLabel(
      renderer!.root,
      'labs.proxy_directory.modal.cred_mode_label'
    );
    await act(async () => {
      credModeSelect.props.onChange({ target: { value: 'clear' } });
    });

    expect(findByTestId(renderer!.root, 'proxy-form-endpoint-change-warning')).toBeNull();
    expect(findByTestId(renderer!.root, 'proxy-form-save-btn')!.props.disabled).toBe(false);
    await act(async () => {
      findByTestId(renderer!.root, 'proxy-form-save-btn')!.props.onClick();
    });
    await flushMicrotasks();

    expect(api.update).toHaveBeenCalledWith(
      'cred-1',
      expect.objectContaining({
        proxy_url: 'http://new-destination.example:8080',
        expected_revision: 5,
        clear_credentials: true,
      })
    );
  });

  it('deletes with CAS expected_revision, refreshes on conflict, and sanitizes probe errors', async () => {
    const api = createFakeApi({ revision: 2, items: [makeItem()] });
    const secret = 'RAW_LEAK_SECRET_42';
    api.test.mockRejectedValueOnce(
      new mocks.MockProxyDirectoryError('proxy_directory_test_busy', 429, undefined, secret)
    );
    api.update.mockRejectedValueOnce(
      new mocks.MockProxyDirectoryError('lab_revision_conflict', 409, 4, secret)
    );
    mocks.setCurrentApi(api);

    await act(async () => {
      renderer = create(
        <ProxyDirectoryPage
          featureId="proxy_directory"
          featureState={makeFeatureState()}
          subpath=""
        />
      );
    });
    await flushMicrotasks();

    await act(async () => {
      findByTestId(renderer!.root, 'proxy-test-btn-item-1')!.props.onClick();
    });
    await flushMicrotasks();
    const probeText = textContent(findByTestId(renderer!.root, 'proxy-probe-item-1')!);
    expect(probeText).toContain('labs.proxy_directory.errors.proxy_directory_test_busy');
    expect(probeText).not.toContain(secret);

    api.list.mockClear();
    const switchInput = renderer!.root.findAll(
      (node) => node.type === 'input' && node.props.type === 'checkbox'
    )[0];
    await act(async () => {
      switchInput.props.onChange({ target: { checked: false } });
    });
    await flushMicrotasks();
    expect(api.list).toHaveBeenCalledTimes(1);
    const banner = findByTestId(renderer!.root, 'proxy-directory-warning-banner');
    expect(banner).not.toBeNull();
    expect(textContent(banner!)).not.toContain(secret);

    await act(async () => {
      findByTestId(renderer!.root, 'proxy-delete-btn-item-1')!.props.onClick();
    });
    await flushMicrotasks();
    await act(async () => {
      findByTestId(renderer!.root, 'proxy-delete-confirm-btn')!.props.onClick();
    });
    await flushMicrotasks();
    expect(api.remove).toHaveBeenCalledWith('item-1', 2);
  });

  it('does not rebase a stale edit after the directory refreshes', async () => {
    const api = createFakeApi({ revision: 3, items: [makeItem()] });
    mocks.setCurrentApi(api);
    await act(async () => {
      renderer = create(<ProxyDirectoryPage featureId="proxy_directory" featureState={makeFeatureState()} subpath="" />);
    });
    await act(async () => {
      findByTestId(renderer!.root, 'proxy-edit-btn-item-1')!.props.onClick();
    });
    api.list.mockResolvedValueOnce({ revision: 4, items: [makeItem({ name: 'Changed by another admin' })] });
    await act(async () => {
      findByTestId(renderer!.root, 'proxy-directory-refresh-btn')!.props.onClick();
    });
    const save = findByTestId(renderer!.root, 'proxy-form-save-btn')!;
    expect(save.props.disabled).toBe(true);
    await act(async () => { save.props.onClick(); });
    expect(api.update).not.toHaveBeenCalled();
  });

  it('clears modal drafts and drops late probe results when API changes or route parks offscreen', async () => {
    const probeDeferred = deferred<ProxyProbeResult>();
    const apiA = createFakeApi({ revision: 1, items: [makeItem()] });
    apiA.test.mockReturnValueOnce(probeDeferred.promise);
    const apiB = createFakeApi({ revision: 9, items: [] });

    mocks.setCurrentApi(apiA);
    await act(async () => {
      renderer = create(
        <RouteActivityContext.Provider value={true}>
          <ProxyDirectoryPage
            featureId="proxy_directory"
            featureState={makeFeatureState()}
            subpath=""
          />
        </RouteActivityContext.Provider>
      );
    });
    await flushMicrotasks();

    await act(async () => {
      findByTestId(renderer!.root, 'proxy-test-btn-item-1')!.props.onClick();
      findByTestId(renderer!.root, 'proxy-directory-add-btn')!.props.onClick();
    });
    await flushMicrotasks();
    await act(async () => {
      findByTestId(renderer!.root, 'proxy-form-paste-input')!.props.onChange({
        target: { value: 'http://u:s@secret.example:8080' },
      });
    });

    mocks.setCurrentApi(apiB);
    await act(async () => {
      renderer!.update(
        <RouteActivityContext.Provider value={true}>
          <ProxyDirectoryPage
            featureId="proxy_directory"
            featureState={makeFeatureState({ revision: 2 })}
            subpath=""
          />
        </RouteActivityContext.Provider>
      );
    });
    await flushMicrotasks();

    expect(findByTestId(renderer!.root, 'proxy-form-modal')).toBeNull();
    await act(async () => {
      probeDeferred.resolve({
        reachable: true,
        latency_ms: 9,
        error_code: '',
        tested_at_ms: 1735000002000,
      });
      await Promise.resolve();
    });
    expect(findByTestId(renderer!.root, 'proxy-probe-item-1')).toBeNull();
  });
});
