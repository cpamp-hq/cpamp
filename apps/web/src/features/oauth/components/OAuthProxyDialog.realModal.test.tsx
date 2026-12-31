import type * as ReactDomModule from 'react-dom';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { act, create, type ReactTestRenderer } from 'react-test-renderer';
import { createHostProxySlotFixture } from '@/features/labs/hostProxySlotFixture';
import { BUILT_IN_OAUTH_PROVIDERS } from '../providers';
import { OAuthProxyDialog } from './OAuthProxyDialog';

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

vi.mock('react-i18next', () => ({
  useTranslation: () => ({
    t: (key: string) => key,
  }),
  initReactI18next: {
    type: '3rdParty',
    init: vi.fn(),
  },
}));

vi.mock('react-dom', async (importOriginal) => {
  const actual = await importOriginal<typeof ReactDomModule>();
  return {
    ...actual,
    createPortal: (node: React.ReactNode) => node,
  };
});

vi.mock('@/components/ui/icons', () => ({
  IconExternalLink: () => null,
  IconInfo: () => null,
  IconKey: () => null,
  IconSatellite: () => null,
  IconX: () => null,
}));

const CODEX_CARD = BUILT_IN_OAUTH_PROVIDERS.find((item) => item.id === 'codex')!;

describe('OAuthProxyDialog with real Modal close timing', () => {
  let renderer: ReactTestRenderer | null = null;

  afterEach(async () => {
    if (renderer) {
      await act(async () => {
        renderer?.unmount();
      });
      renderer = null;
    }
    vi.unstubAllGlobals();
    vi.useRealTimers();
    vi.clearAllMocks();
  });

  it('disarms Start immediately when Escape initiates the 350ms Modal close animation', async () => {
    vi.useFakeTimers();
    const keydownListeners: Array<(event: KeyboardEvent) => void> = [];
    vi.stubGlobal('HTMLElement', class FakeHTMLElement {});
    vi.stubGlobal('window', {
      innerWidth: 1280,
      scrollY: 0,
      pageYOffset: 0,
      scrollTo: vi.fn(),
    });
    vi.stubGlobal('document', {
      documentElement: {
        scrollTop: 0,
        clientWidth: 1280,
        style: { overflow: '', paddingRight: '' },
      },
      body: {
        scrollTop: 0,
        style: {
          overflow: '',
          position: '',
          top: '',
          left: '',
          right: '',
          width: '',
          paddingRight: '',
        },
      },
      activeElement: null,
      addEventListener: vi.fn((type: string, listener: (event: KeyboardEvent) => void) => {
        if (type === 'keydown') keydownListeners.push(listener);
      }),
      removeEventListener: vi.fn((type: string, listener: (event: KeyboardEvent) => void) => {
        if (type === 'keydown') {
          const index = keydownListeners.indexOf(listener);
          if (index >= 0) keydownListeners.splice(index, 1);
        }
      }),
    });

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

    // Press Escape to initiate Modal's 350ms closing phase (onClose has NOT fired yet)
    await act(async () => {
      for (const listener of [...keydownListeners]) {
        listener({
          key: 'Escape',
          preventDefault: vi.fn(),
          stopImmediatePropagation: vi.fn(),
        } as unknown as KeyboardEvent);
      }
    });
    expect(onClose).not.toHaveBeenCalled();

    // Immediately pressing Enter or clicking Start during the closing animation MUST NOT start OAuth
    const enterPreventDefault = vi.fn();
    await act(async () => {
      for (const listener of [...keydownListeners]) {
        listener({
          key: 'Enter',
          preventDefault: enterPreventDefault,
          stopImmediatePropagation: vi.fn(),
        } as unknown as KeyboardEvent);
      }
    });
    expect(enterPreventDefault).toHaveBeenCalledTimes(1);

    const dialogNode = renderer!.root.findByProps({ role: 'dialog' });
    expect(String(dialogNode.props.className)).toContain('modal-closing');
    const clickPreventDefault = vi.fn();
    const clickStopPropagation = vi.fn();
    await act(async () => {
      dialogNode.props.onClickCapture({
        preventDefault: clickPreventDefault,
        stopPropagation: clickStopPropagation,
      });
    });
    expect(clickPreventDefault).toHaveBeenCalledTimes(1);
    expect(clickStopPropagation).toHaveBeenCalledTimes(1);
    expect(onStartWithProxy).not.toHaveBeenCalled();

    // After 350ms animation completes, onClose fires cleanly and Start was never called
    await act(async () => {
      vi.advanceTimersByTime(400);
    });
    expect(onClose).toHaveBeenCalledTimes(1);
    expect(onStartWithProxy).not.toHaveBeenCalled();
  });
});
