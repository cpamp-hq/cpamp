import { afterEach, describe, expect, it, vi } from 'vitest';
import { act, create, type ReactTestRenderer } from 'react-test-renderer';
import { createHostProxySlotFixture, SELECTED_PROXY } from '@/features/labs/hostProxySlotFixture';
import { BUILT_IN_OAUTH_PROVIDERS } from '../providers';
import { OAuthProxyDialog } from './OAuthProxyDialog';

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const textContent = (node: unknown): string => {
  if (typeof node === 'string' || typeof node === 'number') return String(node);
  if (Array.isArray(node)) return node.map(textContent).join('');
  if (node && typeof node === 'object' && 'children' in node) {
    return textContent(node.children);
  }
  return '';
};

vi.mock('react-i18next', () => ({
  useTranslation: () => ({
    t: (key: string) => key,
  }),
  initReactI18next: {
    type: '3rdParty',
    init: vi.fn(),
  },
}));

vi.mock('@/components/ui/Modal', () => ({
  Modal: ({
    open,
    children,
    footer,
    title,
  }: {
    open: boolean;
    children: React.ReactNode;
    footer?: React.ReactNode;
    title?: React.ReactNode;
  }) =>
    open ? (
      <div data-testid="modal">
        <div>{title}</div>
        <div>{children}</div>
        <div>{footer}</div>
      </div>
    ) : null,
}));

vi.mock('@/components/ui/Button', () => ({
  Button: ({
    children,
    onClick,
    disabled,
    ...rest
  }: {
    children?: React.ReactNode;
    onClick?: () => void;
    disabled?: boolean;
    [key: string]: unknown;
  }) => (
    <button type="button" onClick={onClick} disabled={disabled} {...rest}>
      {children}
    </button>
  ),
}));

vi.mock('@/components/ui/Input', () => ({
  Input: ({
    label,
    hint,
    error,
    ...props
  }: {
    label?: string;
    hint?: string;
    error?: string;
    [key: string]: unknown;
  }) => (
    <div>
      {label ? <label>{label}</label> : null}
      <input {...props} />
      {error ? <span data-testid="input-error">{error}</span> : null}
      {hint ? <span>{hint}</span> : null}
    </div>
  ),
}));

vi.mock('@/components/ui/icons', () => ({
  IconExternalLink: () => null,
  IconInfo: () => null,
  IconKey: () => null,
  IconSatellite: () => null,
}));

const CODEX_CARD = BUILT_IN_OAUTH_PROVIDERS.find((item) => item.id === 'codex')!;

describe('OAuthProxyDialog', () => {
  let renderer: ReactTestRenderer | null = null;

  afterEach(async () => {
    if (renderer) {
      await act(async () => {
        renderer?.unmount();
      });
      renderer = null;
    }
    vi.clearAllMocks();
  });

  it('renders plain text Input fallback when Labs proxy_directory is disabled and mounts LabSlot quick-pick when enabled', async () => {
    const fixture = createHostProxySlotFixture();
    const onStartWithProxy = vi.fn();
    const onClose = vi.fn();

    await act(async () => {
      renderer = create(
        <fixture.Harness>
          <OAuthProxyDialog
            card={CODEX_CARD}
            theme="light"
            connected
            onStartWithProxy={onStartWithProxy}
            onClose={onClose}
          />
        </fixture.Harness>
      );
      await Promise.resolve();
    });

    // Disabled -> plain Input fallback, zero Labs slot chunk loading
    expect(fixture.load).not.toHaveBeenCalled();
    const plainInput = renderer!.root.findByProps({ 'data-testid': 'oauth-proxy-input' });
    expect(plainInput.props.type).toBe('text');

    // Type an authenticated proxy URL in plain fallback -> masked password input + masked preview
    await act(async () => {
      plainInput.props.onChange({
        target: { value: 'socks5://alice:top-secret@hk.proxy.example:1080' },
      });
    });
    expect(
      renderer!.root.findByProps({ 'data-testid': 'oauth-proxy-input' }).props.type
    ).toBe('password');
    expect(
      renderer!.root.findByProps({ 'data-testid': 'oauth-proxy-input' }).props.autoComplete
    ).toBe('new-password');
    const preview = renderer!.root.findByProps({ 'data-testid': 'oauth-proxy-masked-preview' });
    expect(textContent(preview)).toContain('socks5://hk.proxy.example:1080');
    expect(textContent(preview)).not.toContain('top-secret');

    // Enable Labs proxy_directory -> LabSlot mounts and receives allowCredentials + allowEmptyGlobalFallback
    await act(async () => {
      renderer!.root.findByProps({ 'data-testid': 'proxy-slot-toggle' }).props.onClick();
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(fixture.load).toHaveBeenCalledTimes(1);
    const slotBtn = renderer!.root.findByProps({ 'data-testid': 'proxy-slot-select' });
    expect(slotBtn.props['data-credentials']).toBe('true');
    expect(slotBtn.props['data-empty-fallback']).toBe('true');

    // Quick-pick from directory and start
    await act(async () => {
      slotBtn.props.onClick();
    });
    await act(async () => {
      renderer!.root.findByProps({ 'data-testid': 'oauth-proxy-start-button' }).props.onClick();
    });

    expect(onStartWithProxy).toHaveBeenCalledWith(SELECTED_PROXY);
  });

  it('rejects invalid or direct proxy URLs without starting auth and never starts auth on cancel', async () => {
    const fixture = createHostProxySlotFixture();
    const onStartWithProxy = vi.fn();
    const onClose = vi.fn();

    await act(async () => {
      renderer = create(
        <fixture.Harness>
          <OAuthProxyDialog
            card={CODEX_CARD}
            theme="light"
            connected
            onStartWithProxy={onStartWithProxy}
            onClose={onClose}
          />
        </fixture.Harness>
      );
    });

    const input = renderer!.root.findByProps({ 'data-testid': 'oauth-proxy-input' });
    await act(async () => {
      input.props.onChange({ target: { value: 'direct' } });
    });
    await act(async () => {
      renderer!.root.findByProps({ 'data-testid': 'oauth-proxy-start-button' }).props.onClick();
    });

    expect(onStartWithProxy).not.toHaveBeenCalled();
    expect(
      renderer!.root.findByProps({ 'data-testid': 'input-error' }).props.children
    ).toBe('auth_login.proxy_error_direct_unsupported');

    await act(async () => {
      renderer!.root.findByProps({ 'data-testid': 'oauth-proxy-cancel-button' }).props.onClick();
    });
    expect(onClose).toHaveBeenCalledTimes(1);
    expect(onStartWithProxy).not.toHaveBeenCalled();
  });
});
