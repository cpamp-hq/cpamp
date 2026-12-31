import { useEffect, useState, type ReactNode } from 'react';
import type * as ReactDomModule from 'react-dom';
import { act, create, type ReactTestInstance, type ReactTestRenderer } from 'react-test-renderer';
import { afterEach, beforeEach, describe, expect, it, vi, type Mock } from 'vitest';
import { RouteActivityContext } from '@/router/routeActivity';
import type { LabFeatureState } from '../types';
import type { ProxyDirectoryApi } from './api';
import type { ProxyDirectoryItem, ProxyDirectorySnapshot } from './types';

const mocks = vi.hoisted(() => {
  let currentApi: ProxyDirectoryApi | null = null;
  class MockProxyDirectoryError extends Error {
    readonly code: string;
    constructor(code: string, message?: string) {
      super(message ?? code);
      this.name = 'ProxyDirectoryError';
      this.code = code;
    }
  }
  return {
    getCurrentApi: () => currentApi,
    setCurrentApi: (api: ProxyDirectoryApi | null) => {
      currentApi = api;
    },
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

vi.mock('./api', () => ({
  useProxyDirectoryApi: () => mocks.getCurrentApi(),
  ProxyDirectoryError: mocks.MockProxyDirectoryError,
}));

import ProxyUrlComboboxSlot, { ProxyUrlCombobox } from './ProxyUrlCombobox';

interface FakeComboboxApi extends ProxyDirectoryApi {
  list: Mock<ProxyDirectoryApi['list']>;
  resolve: Mock<ProxyDirectoryApi['resolve']>;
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
    id: 'plain-1',
    name: 'US Plain',
    display_url: 'http://us.proxy.example:8080',
    scheme: 'http',
    host: 'us.proxy.example',
    port: 8080,
    has_credentials: false,
    global_compatible: true,
    enabled: true,
    tags: ['us'],
    note: '',
    fallback_group: '',
    updated_at_ms: 1735000000000,
    ...overrides,
  };
}

function createFakeApi(items: ProxyDirectoryItem[]): FakeComboboxApi {
  const snapshot: ProxyDirectorySnapshot = { revision: 1, items };
  return {
    list: vi.fn<ProxyDirectoryApi['list']>(async () => snapshot),
    create: vi.fn<ProxyDirectoryApi['create']>(async () => snapshot),
    update: vi.fn<ProxyDirectoryApi['update']>(async () => snapshot),
    remove: vi.fn<ProxyDirectoryApi['remove']>(async () => snapshot),
    resolve: vi.fn<ProxyDirectoryApi['resolve']>(
      async (id) => `socks5://alice:secret-${id}@auth.example:1080`
    ),
    test: vi.fn<ProxyDirectoryApi['test']>(async () => ({
      reachable: true,
      latency_ms: 12,
      error_code: '',
      tested_at_ms: 1735000000000,
    })),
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

const SAMPLE_ITEMS: ProxyDirectoryItem[] = [
  makeItem({ id: 'plain-1', name: 'US Plain', display_url: 'http://us.proxy.example:8080' }),
  makeItem({
    id: 'auth-1',
    name: 'JP Auth',
    display_url: 'socks5://jp.proxy.example:1080',
    scheme: 'socks5',
    host: 'jp.proxy.example',
    port: 1080,
    has_credentials: true,
    global_compatible: false,
  }),
  makeItem({
    id: 'disabled-1',
    name: 'Disabled Node',
    display_url: 'http://off.example:8080',
    enabled: false,
  }),
];

let renderer: ReactTestRenderer | undefined;

describe('ProxyUrlCombobox and ProxyUrlComboboxSlot', () => {
  beforeEach(() => {
    vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true);
    mocks.setCurrentApi(null);
  });

  afterEach(() => {
    if (renderer) {
      act(() => renderer!.unmount());
      renderer = undefined;
    }
    vi.unstubAllGlobals();
  });

  it('renders verbatim fallback with zero API calls when feature is disabled or API is null', async () => {
    const api = createFakeApi(SAMPLE_ITEMS);
    mocks.setCurrentApi(api);

    await act(async () => {
      renderer = create(
        <ProxyUrlComboboxSlot
          featureId="proxy_directory"
          slotId="gateway.proxy-url"
          featureState={makeFeatureState({ effective: false, enabled: false })}
          fallback={<input data-testid="host-input" value="initial" onChange={() => undefined} />}
          slotProps={{
            value: 'initial',
            onChange: vi.fn(),
            allowCredentials: false,
            allowEmptyGlobalFallback: false,
          }}
        />
      );
    });

    expect(findByTestId(renderer!.root, 'host-input')).not.toBeNull();
    expect(findByTestId(renderer!.root, 'proxy-combobox-trigger')).toBeNull();
    expect(api.list).not.toHaveBeenCalled();
  });

  it('disables credentialed items and hides disabled items when allowCredentials is false', async () => {
    const api = createFakeApi(SAMPLE_ITEMS);
    mocks.setCurrentApi(api);
    const onChange = vi.fn();

    await act(async () => {
      renderer = create(
        <ProxyUrlComboboxSlot
          featureId="proxy_directory"
          slotId="gateway.proxy-url"
          featureState={makeFeatureState()}
          fallback={<input data-testid="host-input" value="" onChange={() => undefined} />}
          slotProps={{
            value: '',
            onChange,
            allowCredentials: false,
            allowEmptyGlobalFallback: false,
          }}
        />
      );
    });

    expect(api.list).not.toHaveBeenCalled();
    await act(async () => {
      findByTestId(renderer!.root, 'proxy-combobox-trigger')!.props.onClick();
    });
    await flushMicrotasks();

    expect(findByTestId(renderer!.root, 'proxy-combobox-option-disabled-1')).toBeNull();
    expect(findByTestId(renderer!.root, 'proxy-combobox-option-clear')).toBeNull();
    const authOption = findByTestId(renderer!.root, 'proxy-combobox-option-auth-1')!;
    expect(authOption.props.disabled).toBe(true);
    expect(authOption.props['aria-disabled']).toBe(true);

    await act(async () => {
      authOption.props.onClick();
    });
    expect(api.resolve).not.toHaveBeenCalled();
    expect(onChange).not.toHaveBeenCalled();

    await act(async () => {
      findByTestId(renderer!.root, 'proxy-combobox-option-plain-1')!.props.onClick();
    });
    expect(api.resolve).not.toHaveBeenCalled();
    expect(onChange).toHaveBeenCalledWith('http://us.proxy.example:8080');
  });

  it('refreshes directory options when reopened without retaining choices from the previous list', async () => {
    const api = createFakeApi([makeItem()]);
    const onChange = vi.fn();
    mocks.setCurrentApi(api);
    await act(async () => {
      renderer = create(<ProxyUrlCombobox value="" onChange={onChange} allowCredentials allowEmptyGlobalFallback />);
    });
    const toggle = async () => {
      await act(async () => findByTestId(renderer!.root, 'proxy-combobox-trigger')!.props.onClick());
    };
    await toggle();
    expect(findByTestId(renderer!.root, 'proxy-combobox-option-plain-1')).not.toBeNull();
    await toggle();
    const pending = deferred<ProxyDirectorySnapshot>();
    api.list.mockReturnValueOnce(pending.promise);
    await toggle();
    expect(api.list).toHaveBeenCalledTimes(2);
    expect(findByTestId(renderer!.root, 'proxy-combobox-option-plain-1')).toBeNull();
    await act(async () => pending.resolve({ revision: 2, items: [makeItem({ enabled: false })] }));
    expect(findByTestId(renderer!.root, 'proxy-combobox-option-plain-1')).toBeNull();
    expect(onChange).not.toHaveBeenCalled();
  });

  it('uses the freshest onChange callback when resolve finishes and masks standalone credential input', async () => {
    const resolveDeferred = deferred<string>();
    const api = createFakeApi(SAMPLE_ITEMS);
    api.resolve.mockReturnValueOnce(resolveDeferred.promise);
    mocks.setCurrentApi(api);

    const oldOnChange = vi.fn();
    const latestOnChange = vi.fn();

    await act(async () => {
      renderer = create(
        <ProxyUrlCombobox
          value="http://plain:8080"
          onChange={oldOnChange}
          allowCredentials={true}
          allowEmptyGlobalFallback={true}
        />
      );
    });

    const plainInput = renderer!.root.findByType('input');
    expect(plainInput.props.type).toBe('text');
    expect(plainInput.props.autoComplete).toBe('off');

    await act(async () => {
      findByTestId(renderer!.root, 'proxy-combobox-trigger')!.props.onClick();
    });
    await flushMicrotasks();

    expect(findByTestId(renderer!.root, 'proxy-combobox-option-clear')).not.toBeNull();

    await act(async () => {
      findByTestId(renderer!.root, 'proxy-combobox-option-auth-1')!.props.onClick();
    });

    await act(async () => {
      renderer!.update(
        <ProxyUrlCombobox
          value="http://plain:8080"
          onChange={latestOnChange}
          allowCredentials={true}
          allowEmptyGlobalFallback={true}
        />
      );
    });

    await act(async () => {
      resolveDeferred.resolve('socks5://alice:pw@jp.proxy.example:1080');
      await Promise.resolve();
    });

    expect(oldOnChange).not.toHaveBeenCalled();
    expect(latestOnChange).toHaveBeenCalledWith('socks5://alice:pw@jp.proxy.example:1080');

    await act(async () => {
      renderer!.update(
        <ProxyUrlCombobox
          value="socks5://alice:pw@jp.proxy.example:1080"
          onChange={latestOnChange}
          allowCredentials={true}
          allowEmptyGlobalFallback={true}
        />
      );
    });
    const maskedInput = renderer!.root.findByType('input');
    expect(maskedInput.props.type).toBe('password');
    expect(maskedInput.props.autoComplete).toBe('new-password');
  });

  it('shows sanitized error without leaking secret message on resolve rejection', async () => {
    const api = createFakeApi(SAMPLE_ITEMS);
    const secret = 'LEAKED_CREDENTIAL_SECRET';
    api.resolve.mockRejectedValueOnce(
      new mocks.MockProxyDirectoryError('proxy_directory_credentials_unavailable', secret)
    );
    mocks.setCurrentApi(api);
    const onChange = vi.fn();

    await act(async () => {
      renderer = create(
        <ProxyUrlCombobox
          value=""
          onChange={onChange}
          allowCredentials={true}
          allowEmptyGlobalFallback={true}
        />
      );
    });

    await act(async () => {
      findByTestId(renderer!.root, 'proxy-combobox-trigger')!.props.onClick();
    });
    await flushMicrotasks();

    await act(async () => {
      findByTestId(renderer!.root, 'proxy-combobox-option-auth-1')!.props.onClick();
    });
    await flushMicrotasks();

    const errorNode = findByTestId(renderer!.root, 'proxy-combobox-resolve-error')!;
    expect(errorNode).not.toBeNull();
    expect(textContent(errorNode)).toContain(
      'labs.proxy_directory.errors.proxy_directory_credentials_unavailable'
    );
    expect(textContent(errorNode)).not.toContain(secret);
    expect(onChange).not.toHaveBeenCalled();
  });

  it('drops stale resolve results across A -> B -> A, manual input capture, close, API swap, feature disable, and offscreen park', async () => {
    const api1 = createFakeApi(SAMPLE_ITEMS);
    const api2 = createFakeApi([]);
    mocks.setCurrentApi(api1);
    const onChange = vi.fn();

    let setHostValue!: (next: string) => void;
    function HostHarness({ active, effective = true }: { active: boolean; effective?: boolean }) {
      const [val, setVal] = useState('A');
      useEffect(() => { setHostValue = setVal; }, [setVal]);
      return (
        <RouteActivityContext.Provider value={active}>
          <ProxyUrlComboboxSlot
            featureId="proxy_directory"
            slotId="ai-provider.proxy-url"
            featureState={makeFeatureState({ effective, enabled: effective })}
            fallback={
              <input
                data-testid="host-input"
                value={val}
                onChange={(event) => setVal(event.target.value)}
              />
            }
            slotProps={{
              value: val,
              onChange,
              allowCredentials: true,
              allowEmptyGlobalFallback: true,
            }}
          />
        </RouteActivityContext.Provider>
      );
    }

    // 1. A -> B -> A drops late resolve.
    const d1 = deferred<string>();
    api1.resolve.mockReturnValueOnce(d1.promise);
    await act(async () => {
      renderer = create(<HostHarness active={true} />);
    });
    await act(async () => {
      findByTestId(renderer!.root, 'proxy-combobox-trigger')!.props.onClick();
    });
    await flushMicrotasks();
    await act(async () => {
      findByTestId(renderer!.root, 'proxy-combobox-option-auth-1')!.props.onClick();
    });
    await act(async () => {
      setHostValue('B');
    });
    await act(async () => {
      setHostValue('A');
    });
    await act(async () => {
      d1.resolve('socks5://stale:1@auth.example:1080');
      await Promise.resolve();
    });
    expect(onChange).not.toHaveBeenCalled();

    // 2. Manual input capture while resolving drops late resolve even if value stays identical.
    const dManual = deferred<string>();
    api1.resolve.mockReturnValueOnce(dManual.promise);
    await act(async () => {
      findByTestId(renderer!.root, 'proxy-combobox-option-auth-1')!.props.onClick();
    });
    const hostFallbackDiv = renderer!.root.findAll(
      (node) => typeof node.props?.onInputCapture === 'function'
    )[0];
    await act(async () => {
      hostFallbackDiv.props.onInputCapture();
    });
    await act(async () => {
      dManual.resolve('socks5://stale:manual@auth.example:1080');
      await Promise.resolve();
    });
    expect(onChange).not.toHaveBeenCalled();

    // 3. Closing dropdown with Escape stops propagation and drops late resolve.
    const d2 = deferred<string>();
    api1.resolve.mockReturnValueOnce(d2.promise);
    await act(async () => {
      findByTestId(renderer!.root, 'proxy-combobox-option-auth-1')!.props.onClick();
    });
    const stopPropagation = vi.fn();
    await act(async () => {
      findByTestId(renderer!.root, 'proxy-combobox-search')!.props.onKeyDown({
        key: 'Escape',
        preventDefault: vi.fn(),
        stopPropagation,
      });
    });
    expect(stopPropagation).toHaveBeenCalledTimes(1);
    expect(findByTestId(renderer!.root, 'proxy-combobox-dropdown')).toBeNull();
    await act(async () => {
      d2.resolve('socks5://stale:2@auth.example:1080');
      await Promise.resolve();
    });
    expect(onChange).not.toHaveBeenCalled();

    // 4. Route parked offscreen closes dropdown and drops late resolve.
    const d3 = deferred<string>();
    api1.resolve.mockReturnValueOnce(d3.promise);
    await act(async () => {
      findByTestId(renderer!.root, 'proxy-combobox-trigger')!.props.onClick();
    });
    await flushMicrotasks();
    await act(async () => {
      findByTestId(renderer!.root, 'proxy-combobox-option-auth-1')!.props.onClick();
    });
    await act(async () => {
      renderer!.update(<HostHarness active={false} />);
    });
    expect(findByTestId(renderer!.root, 'proxy-combobox-dropdown')).toBeNull();
    await act(async () => {
      d3.resolve('socks5://stale:3@auth.example:1080');
      await Promise.resolve();
    });
    expect(onChange).not.toHaveBeenCalled();

    // 5. Feature toggle off closes dropdown and drops late resolve.
    const dToggle = deferred<string>();
    api1.resolve.mockReturnValueOnce(dToggle.promise);
    await act(async () => {
      renderer!.update(<HostHarness active={true} effective={true} />);
    });
    await act(async () => {
      findByTestId(renderer!.root, 'proxy-combobox-trigger')!.props.onClick();
    });
    await flushMicrotasks();
    await act(async () => {
      findByTestId(renderer!.root, 'proxy-combobox-option-auth-1')!.props.onClick();
    });
    await act(async () => {
      renderer!.update(<HostHarness active={true} effective={false} />);
    });
    expect(findByTestId(renderer!.root, 'proxy-combobox-dropdown')).toBeNull();
    await act(async () => {
      dToggle.resolve('socks5://stale:toggle@auth.example:1080');
      await Promise.resolve();
    });
    expect(onChange).not.toHaveBeenCalled();

    // 6. API switch clears cached list and drops late resolve.
    const d4 = deferred<string>();
    api1.resolve.mockReturnValueOnce(d4.promise);
    await act(async () => {
      renderer!.update(<HostHarness active={true} effective={true} />);
    });
    await act(async () => {
      findByTestId(renderer!.root, 'proxy-combobox-trigger')!.props.onClick();
    });
    await flushMicrotasks();
    await act(async () => {
      findByTestId(renderer!.root, 'proxy-combobox-option-auth-1')!.props.onClick();
    });
    mocks.setCurrentApi(api2);
    await act(async () => {
      renderer!.update(<HostHarness active={true} effective={true} />);
    });
    await act(async () => {
      d4.resolve('socks5://stale:4@auth.example:1080');
      await Promise.resolve();
    });
    expect(onChange).not.toHaveBeenCalled();
  });

  it('omits the direct quick option when allowDirect is false while preserving clear and directory entries', async () => {
    const api = createFakeApi([makeItem()]);
    mocks.setCurrentApi(api);
    const onChange = vi.fn();

    await act(async () => {
      renderer = create(
        <ProxyUrlCombobox
          value="http://us.proxy.example:8080"
          onChange={onChange}
          allowCredentials
          allowEmptyGlobalFallback
          allowDirect={false}
        />
      );
    });

    await act(async () => {
      findByTestId(renderer!.root, 'proxy-combobox-trigger')!.props.onClick();
    });
    await flushMicrotasks();

    expect(findByTestId(renderer!.root, 'proxy-combobox-option-direct')).toBeNull();
    expect(findByTestId(renderer!.root, 'proxy-combobox-option-clear')).not.toBeNull();
    expect(findByTestId(renderer!.root, 'proxy-combobox-option-plain-1')).not.toBeNull();

    await act(async () => {
      findByTestId(renderer!.root, 'proxy-combobox-option-clear')!.props.onClick();
    });
    expect(onChange).toHaveBeenCalledWith('');
  });

  it('restores focus to the trigger when Tab closes the portaled directory listbox', async () => {
    const api = createFakeApi([makeItem()]);
    mocks.setCurrentApi(api);
    const triggerFocus = vi.fn();

    await act(async () => {
      renderer = create(
        <ProxyUrlCombobox
          value=""
          onChange={vi.fn()}
          allowCredentials
          allowEmptyGlobalFallback
        />,
        {
          createNodeMock: (element) => {
            const props =
              element.props && typeof element.props === 'object'
                ? (element.props as Record<string, unknown>)
                : null;
            if (element.type === 'button' && props?.['data-testid'] === 'proxy-combobox-trigger') {
              return {
                focus: triggerFocus,
                getBoundingClientRect: () => ({ top: 0, bottom: 32, left: 0, width: 200, height: 32 }),
              };
            }
            return { focus: vi.fn(), contains: () => false };
          },
        }
      );
    });

    await act(async () => {
      findByTestId(renderer!.root, 'proxy-combobox-trigger')!.props.onClick();
    });
    await flushMicrotasks();

    const searchInput = findByTestId(renderer!.root, 'proxy-combobox-search')!;
    await act(async () => {
      searchInput.props.onKeyDown({
        key: 'Tab',
        preventDefault: vi.fn(),
        stopPropagation: vi.fn(),
      });
    });

    expect(findByTestId(renderer!.root, 'proxy-combobox-listbox')).toBeNull();
    expect(triggerFocus).toHaveBeenCalledTimes(1);
  });
});
