import type { ButtonHTMLAttributes, InputHTMLAttributes, ReactNode } from 'react';
import { act, create, type ReactTestInstance, type ReactTestRenderer } from 'react-test-renderer';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type * as UsageServiceModule from '@/services/api/usageService';
import { LoginPage } from './LoginPage';

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const mocks = vi.hoisted(() => ({
  login: vi.fn(),
  restoreSession: vi.fn(),
  getInfo: vi.fn(),
  setup: vi.fn(),
  navigate: vi.fn(),
  showNotification: vi.fn(),
  setUsageServiceConfig: vi.fn(),
  axiosRequest: vi.fn(),
  fetchSpy: vi.fn(),
}));

vi.mock('react-router-dom', () => ({
  Navigate: () => null,
  useLocation: () => ({ state: null }),
  useNavigate: () => mocks.navigate,
}));

vi.mock('react-i18next', () => ({
  useTranslation: () => ({ t: (key: string) => key }),
}));

vi.mock('axios', () => ({
  default: {
    create: () => ({
      defaults: { timeout: 0 },
      interceptors: {
        request: { use: vi.fn() },
        response: { use: vi.fn() },
      },
      get: mocks.axiosRequest,
      post: mocks.axiosRequest,
      put: mocks.axiosRequest,
      patch: mocks.axiosRequest,
      delete: mocks.axiosRequest,
      request: mocks.axiosRequest,
    }),
    request: mocks.axiosRequest,
    isAxiosError: () => false,
  },
}));

vi.mock('@/stores', () => {
  const authState = {
    isAuthenticated: false,
    login: mocks.login,
    restoreSession: mocks.restoreSession,
    apiBase: '',
    managementKey: '',
    rememberPassword: false,
  };
  const languageState = { language: 'en', setLanguage: vi.fn() };
  const themeState = { theme: 'light', cycleTheme: vi.fn() };
  const notificationState = { showNotification: mocks.showNotification };
  const usageServiceState = { setUsageServiceConfig: mocks.setUsageServiceConfig };

  return {
    useAuthStore: (selector: (state: typeof authState) => unknown) => selector(authState),
    useLanguageStore: (selector: (state: typeof languageState) => unknown) => selector(languageState),
    useThemeStore: (selector: (state: typeof themeState) => unknown) => selector(themeState),
    useNotificationStore: () => notificationState,
    useUsageServiceStore: (selector: (state: typeof usageServiceState) => unknown) =>
      selector(usageServiceState),
  };
});

vi.mock('@/services/api/usageService', async () => {
  const actual = await vi.importActual<typeof UsageServiceModule>('@/services/api/usageService');
  return {
    ...actual,
    usageServiceApi: {
      ...actual.usageServiceApi,
      getInfo: mocks.getInfo,
      setup: mocks.setup,
    },
  };
});

vi.mock('@/components/ui/Button', () => ({
  Button: ({
    children,
    loading: _loading,
    fullWidth: _fullWidth,
    ...props
  }: ButtonHTMLAttributes<HTMLButtonElement> & { loading?: boolean; fullWidth?: boolean }) => {
    void _loading;
    void _fullWidth;
    return <button {...props}>{children}</button>;
  },
}));

vi.mock('@/components/ui/Input', () => ({
  Input: ({
    label,
    hint: _hint,
    rightElement: _rightElement,
    ...props
  }: InputHTMLAttributes<HTMLInputElement> & {
    label?: string;
    hint?: string;
    rightElement?: ReactNode;
  }) => {
    void _hint;
    void _rightElement;
    return (
      <label>
        <span>{label}</span>
        <input aria-label={label} {...props} />
      </label>
    );
  },
}));

vi.mock('@/components/ui/SelectionCheckbox', () => ({
  SelectionCheckbox: ({
    checked,
    onChange,
    ariaLabel,
    label,
  }: {
    checked: boolean;
    onChange: (checked: boolean) => void;
    ariaLabel?: string;
    label?: string;
    labelClassName?: string;
  }) => (
    <input
      type="checkbox"
      aria-label={ariaLabel || label}
      checked={checked}
      onChange={(event) => onChange(event.target.checked)}
    />
  ),
}));

const textContent = (node: ReactTestInstance | string): string => {
  if (typeof node === 'string') return node;
  return node.children.map((child) => textContent(child)).join('');
};

const flush = async () => {
  await Promise.resolve();
  const { promise, resolve } = Promise.withResolvers<void>();
  globalThis.setTimeout(resolve, 0);
  await promise;
  await Promise.resolve();
};

describe('LoginPage API base validation', () => {
  let renderer: ReactTestRenderer | undefined;

  beforeEach(() => {
    vi.clearAllMocks();
    mocks.getInfo.mockResolvedValue({ service: 'cli-proxy-api' });
    mocks.restoreSession.mockResolvedValue(false);
    vi.stubGlobal('window', {
      location: {
        protocol: 'http:',
        hostname: 'panel.local',
        port: '8317',
        pathname: '/login',
      },
    });
    vi.stubGlobal('localStorage', {
      getItem: vi.fn(() => null),
      setItem: vi.fn(),
      removeItem: vi.fn(),
    });
    vi.stubGlobal('fetch', mocks.fetchSpy);
  });

  afterEach(async () => {
    if (renderer) {
      await act(async () => renderer?.unmount());
      renderer = undefined;
    }
    vi.unstubAllGlobals();
  });

  it('rejects an invalid custom API base before login and sends zero HTTP requests', async () => {
    await act(async () => {
      renderer = create(<LoginPage />);
      await flush();
    });

    const customCheckbox = renderer!.root.findByProps({
      'aria-label': 'login.custom_connection_label',
    });
    await act(async () => {
      customCheckbox.props.onChange({ target: { checked: true } });
    });

    const baseInput = renderer!.root.findAllByType('input').find(
      (node) => node.props['aria-label'] === 'login.custom_connection_label' && node.props.type !== 'checkbox'
    );
    expect(baseInput).toBeDefined();
    await act(async () => {
      baseInput!.props.onChange({ target: { value: 'https://cpa.example.com?foo=1' } });
    });

    const keyInput = renderer!.root.findByProps({
      'aria-label': 'login.cpa_management_key_label',
    });
    await act(async () => {
      keyInput.props.onChange({ target: { value: 'secret-management-key' } });
    });

    const submitButton = renderer!.root
      .findAllByType('button')
      .find((btn) => textContent(btn).includes('login.submit_button'));
    expect(submitButton).toBeDefined();

    await act(async () => {
      await submitButton!.props.onClick();
      await flush();
    });

    expect(textContent(renderer!.root)).toContain('login.error_invalid');
    expect(mocks.login).not.toHaveBeenCalled();
    expect(mocks.setup).not.toHaveBeenCalled();
    expect(mocks.axiosRequest).not.toHaveBeenCalled();
    expect(mocks.fetchSpy).not.toHaveBeenCalled();
  });
});
