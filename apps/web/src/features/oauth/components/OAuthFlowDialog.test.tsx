import type { ButtonHTMLAttributes, ReactNode } from 'react';
import { act, create, type ReactTestRenderer } from 'react-test-renderer';
import { afterEach, describe, expect, it, vi } from 'vitest';
import type { OAuthProviderCard } from '../providers';
import { OAuthFlowDialog } from './OAuthFlowDialog';

const CODEX_CARD: OAuthProviderCard = {
  id: 'codex',
  kind: 'builtin',
  label: 'Codex',
  titleKey: 'auth_login.codex_oauth_title',
  hintKey: 'auth_login.codex_oauth_hint',
  urlLabelKey: 'auth_login.codex_oauth_url_label',
  flow: 'browser',
  supportsCallback: true,
  icon: { light: '', dark: '' },
};

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

vi.mock('react-i18next', () => ({
  initReactI18next: { type: '3rdParty', init: () => undefined },
  useTranslation: () => ({ t: (key: string) => key }),
}));

vi.mock('@/components/ui/Modal', () => ({
  Modal: ({ open, children }: { open: boolean; children?: ReactNode }) =>
    open ? <div>{children}</div> : null,
}));

vi.mock('@/components/ui/Button', () => ({
  Button: ({ children, ...props }: ButtonHTMLAttributes<HTMLButtonElement>) => (
    <button {...props}>{children}</button>
  ),
}));

vi.mock('@/components/ui/Input', () => ({
  Input: () => null,
}));

vi.mock('@/components/ui/LoadingSpinner', () => ({
  LoadingSpinner: () => null,
}));

vi.mock('@/components/ui/icons', () => ({
  IconCheck: () => null,
  IconCopy: () => null,
  IconExternalLink: () => null,
  IconInfo: () => null,
  IconKey: () => null,
  IconRefreshCw: () => null,
  IconSatellite: () => null,
}));

vi.mock('@/utils/clipboard', () => ({
  copyToClipboard: vi.fn(async () => true),
}));

vi.mock('../providers', () => ({
  resolveThemedIcon: () => null,
}));

const textContent = (node: unknown): string => {
  if (typeof node === 'string' || typeof node === 'number') return String(node);
  if (Array.isArray(node)) return node.map(textContent).join('');
  if (node && typeof node === 'object' && 'children' in node) {
    return textContent(node.children);
  }
  return '';
};

describe('OAuthFlowDialog authorization URL scheme guard', () => {
  let renderer: ReactTestRenderer | null = null;

  afterEach(() => {
    if (renderer) {
      act(() => renderer?.unmount());
      renderer = null;
    }
    vi.unstubAllGlobals();
  });

  const renderDialog = async (url: string) => {
    await act(async () => {
      renderer = create(
        <OAuthFlowDialog
          card={{
            id: 'codex',
            labelKey: 'auth_login.codex_oauth_title',
            flow: 'callback',
            supportsCallback: true,
            icon: { light: '', dark: '' },
          } as never}
          state={{
            url,
            state: 'state-1',
            polling: true,
            status: 'waiting',
            callback: '',
            callbackStatus: 'idle',
            callbackSubmitting: false,
            error: '',
          } as never}
          theme="light"
          connected
          isReauthTarget={false}
          providerText={(p, s) => `${p}.${s}`}
          onStart={vi.fn()}
          onCancel={vi.fn()}
          onResumePolling={vi.fn()}
          onCallbackChange={vi.fn()}
          onSubmitCallback={vi.fn()}
          onNavigateAccounts={vi.fn()}
          onClose={vi.fn()}
        />
      );
    });
    return renderer!.root
      .findAllByType('button')
      .find((btn) => textContent(btn).includes('auth_login.oauth_open_link'));
  };

  it('opens valid https authorization URLs with query strings and fragments', async () => {
    const openSpy = vi.fn();
    vi.stubGlobal('window', {
      open: openSpy,
      setTimeout: globalThis.setTimeout,
      clearTimeout: globalThis.clearTimeout,
    });
    const url = 'https://auth.example/authorize?client_id=1&scope=openid#frag';

    const openBtn = await renderDialog(url);
    expect(openBtn).toBeDefined();
    expect(openBtn!.props.disabled).toBe(false);
    act(() => {
      openBtn!.props.onClick();
    });
    expect(openSpy).toHaveBeenCalledWith(url, '_blank', 'noopener,noreferrer');
  });

  it('disables and skips window.open for javascript, data, file, and custom schemes', async () => {
    const openSpy = vi.fn();
    vi.stubGlobal('window', {
      open: openSpy,
      setTimeout: globalThis.setTimeout,
      clearTimeout: globalThis.clearTimeout,
    });

    for (const url of [
      'javascript:alert(1)',
      'data:text/html,<script>alert(1)</script>',
      'file:///etc/passwd',
      'custom://oauth/start',
    ]) {
      const openBtn = await renderDialog(url);
      expect(openBtn, url).toBeDefined();
      expect(openBtn!.props.disabled, url).toBe(true);
      act(() => {
        openBtn!.props.onClick();
      });
    }
    expect(openSpy).not.toHaveBeenCalled();
  });

  it('displays the read-only masked locked proxy indicator and browser network reminder while waiting', async () => {
    await act(async () => {
      renderer = create(
        <OAuthFlowDialog
          card={CODEX_CARD}
          state={{
            url: 'https://auth.openai.com/oauth/authorize?state=st-1',
            state: 'st-1',
            status: 'waiting',
            polling: true,
            proxyMode: 'explicit',
            proxyDisplayUrl: 'socks5://hk.proxy.example:1080',
            proxyHasCredentials: true,
          }}
          theme="light"
          connected
          isReauthTarget={false}
          providerText={(_, suffix) => suffix}
          onStart={vi.fn()}
          onCancel={vi.fn()}
          onResumePolling={vi.fn()}
          onCallbackChange={vi.fn()}
          onSubmitCallback={vi.fn()}
          onNavigateAccounts={vi.fn()}
          onClose={vi.fn()}
        />
      );
    });

    const indicator = renderer!.root.findByProps({ 'data-testid': 'oauth-flow-proxy-indicator' });
    const indicatorText = textContent(indicator);
    expect(indicatorText).toContain('auth_login.proxy_locked_label');
    expect(indicatorText).toContain('socks5://hk.proxy.example:1080');
    expect(indicatorText).toContain('auth_login.proxy_credentials_hidden');

    const networkHint = renderer!.root.findByProps({
      'data-testid': 'oauth-flow-browser-network-hint',
    });
    expect(textContent(networkHint)).toContain('auth_login.proxy_browser_network_hint');
  });

  it('renders confirmed, mismatch, and unconfirmed post-auth proxy readback states cleanly', async () => {
    const cases = [
      {
        readback: {
          status: 'confirmed' as const,
          actualMode: 'explicit' as const,
          actualDisplayUrl: 'socks5://hk.proxy.example:1080',
        },
        expectedText: 'auth_login.proxy_readback_confirmed_explicit',
      },
      {
        readback: {
          status: 'confirmed' as const,
          actualMode: 'inherit' as const,
        },
        expectedText: 'auth_login.proxy_readback_confirmed_follow_cpa',
      },
      {
        readback: {
          status: 'mismatch' as const,
          actualMode: 'explicit' as const,
          actualDisplayUrl: 'http://other.proxy.example:8080',
        },
        expectedText: 'auth_login.proxy_readback_mismatch_explicit',
      },
      {
        readback: {
          status: 'mismatch' as const,
          actualMode: 'inherit' as const,
        },
        expectedText: 'auth_login.proxy_readback_mismatch_follow_cpa',
      },
      {
        readback: {
          status: 'unconfirmed' as const,
        },
        expectedText: 'auth_login.proxy_readback_unconfirmed',
      },
    ];

    for (const testCase of cases) {
      const onAddAnother = vi.fn();
      await act(async () => {
        renderer = create(
          <OAuthFlowDialog
            card={CODEX_CARD}
            state={{
              status: 'success',
              proxyMode: 'explicit',
              proxyDisplayUrl: 'socks5://hk.proxy.example:1080',
              proxyReadback: testCase.readback,
            }}
            theme="light"
            connected
            isReauthTarget={false}
            providerText={(_, suffix) => suffix}
            onStart={vi.fn()}
            onAddAnother={onAddAnother}
            onCancel={vi.fn()}
            onResumePolling={vi.fn()}
            onCallbackChange={vi.fn()}
            onSubmitCallback={vi.fn()}
            onNavigateAccounts={vi.fn()}
            onClose={vi.fn()}
          />
        );
      });

      const readbackNode = renderer!.root.findByProps({
        'data-testid': 'oauth-flow-proxy-readback',
      });
      expect(readbackNode.props['data-readback-status']).toBe(testCase.readback.status);
      expect(textContent(readbackNode)).toContain(testCase.expectedText);

      const addAnotherBtn = renderer!.root
        .findAllByType('button')
        .find((node) => textContent(node).includes('auth_login.login_another_account'));
      expect(addAnotherBtn).toBeDefined();
      addAnotherBtn!.props.onClick();
      expect(onAddAnother).toHaveBeenCalledTimes(1);

      await act(async () => {
        renderer?.unmount();
      });
      renderer = null;
    }
  });

  it('wires Retry Login and Change Proxy callbacks distinctly in failed view', async () => {
    const onRetry = vi.fn();
    const onChangeProxy = vi.fn();

    await act(async () => {
      renderer = create(
        <OAuthFlowDialog
          card={CODEX_CARD}
          state={{
            status: 'error',
            error: 'Proxy connection refused',
            proxyMode: 'explicit',
            proxyDisplayUrl: 'http://bad.proxy.example:8080',
          }}
          theme="light"
          connected
          isReauthTarget={false}
          providerText={(_, suffix) => suffix}
          onStart={vi.fn()}
          onRetry={onRetry}
          onChangeProxy={onChangeProxy}
          onCancel={vi.fn()}
          onResumePolling={vi.fn()}
          onCallbackChange={vi.fn()}
          onSubmitCallback={vi.fn()}
          onNavigateAccounts={vi.fn()}
          onClose={vi.fn()}
        />
      );
    });

    const retryBtn = renderer!.root
      .findAllByType('button')
      .find((node) => textContent(node).includes('auth_login.retry_login'));
    const changeProxyBtn = renderer!.root.findByProps({
      'data-testid': 'oauth-flow-change-proxy-button',
    });

    retryBtn!.props.onClick();
    changeProxyBtn.props.onClick();

    expect(onRetry).toHaveBeenCalledTimes(1);
    expect(onChangeProxy).toHaveBeenCalledTimes(1);
  });
});
