import { act, create, type ReactTestRenderer } from 'react-test-renderer';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

vi.mock('react-i18next', () => ({
  useTranslation: () => ({
    t: (key: string) => key,
  }),
}));

vi.mock('react-dom', async () => {
  const actual = await vi.importActual<typeof import('react-dom')>('react-dom');
  return {
    ...actual,
    createPortal: (children: unknown) => children,
  };
});

vi.mock('./Drawer.module.scss', () => ({
  default: {
    overlay: 'overlay',
    overlayClosing: 'overlayClosing',
    overlayEntering: 'overlayEntering',
    panel: 'panel',
    panelClosing: 'panelClosing',
    panelEntering: 'panelEntering',
    header: 'header',
    title: 'title',
    closeButton: 'closeButton',
    body: 'body',
    footer: 'footer',
  },
}));

vi.mock('./Select.module.scss', () => ({
  default: {
    wrap: 'wrap',
    wrapOpen: 'wrapOpen',
    trigger: 'trigger',
    triggerSm: 'triggerSm',
    triggerMd: 'triggerMd',
    triggerDisabled: 'triggerDisabled',
    triggerFullWidth: 'triggerFullWidth',
    triggerText: 'triggerText',
    placeholder: 'placeholder',
    chevron: 'chevron',
    chevronOpen: 'chevronOpen',
    dropdown: 'dropdown',
    dropdownSm: 'dropdownSm',
    dropdownMd: 'dropdownMd',
    option: 'option',
    optionActive: 'optionActive',
    optionSelected: 'optionSelected',
  },
}));

vi.mock('./icons', () => ({
  IconX: () => null,
  IconChevronDown: () => null,
}));

import { Drawer } from './Drawer';
import { Select } from './Select';
import {
  hasOpenSelect,
  isTopmostSelect,
  registerOpenModal,
  registerOpenSelect,
} from './overlayEscapeStack';
import { useDrawerSubViewEscape } from '@/components/common/WorkspaceDrawer/workspaceDrawerUtils';
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const CLOSE_ANIMATION_DURATION = 280;

const createPointerEvent = (
  target: unknown,
  currentTarget: unknown,
  options: { button?: number; pointerId?: number } = {}
) => ({
  target,
  currentTarget,
  button: options.button ?? 0,
  pointerId: options.pointerId ?? 1,
});

const installMinimalDom = () => {
  const previousHTMLElement = Object.getOwnPropertyDescriptor(globalThis, 'HTMLElement');
  const previousDocument = Object.getOwnPropertyDescriptor(globalThis, 'document');
  const previousWindow = Object.getOwnPropertyDescriptor(globalThis, 'window');
  const installedWindow = typeof globalThis.window === 'undefined';

  const bodyStyle = { overflow: '' };
  const htmlStyle = { overflow: '' };
  const listeners = new Map<string, Set<EventListenerOrEventListenerObject>>();
  const windowListeners = new Map<string, Set<EventListenerOrEventListenerObject>>();

  class HTMLElementMock {
    isConnected = true;
    hiddenAncestor = false;
    dialogAncestor = false;
    focus = vi.fn();
    hasAttribute() {
      return false;
    }
    get tabIndex() {
      return 0;
    }
    querySelectorAll(): unknown[] {
      return [];
    }
    contains(_node?: unknown): boolean {
      return false;
    }
    closest(selector: string): unknown {
      if (selector === '[hidden]' && this.hiddenAncestor) return this;
      if (selector === '[role="dialog"]' && this.dialogAncestor) return this;
      return null;
    }
    getBoundingClientRect() {
      return { top: 40, left: 40, bottom: 72, right: 240, width: 200, height: 32 };
    }
  }

  const documentMock = {
    body: { style: bodyStyle },
    documentElement: { style: htmlStyle },
    activeElement: null as unknown,
    getElementById: () => null,
    addEventListener: (type: string, listener: EventListenerOrEventListenerObject) => {
      const set = listeners.get(type) ?? new Set();
      set.add(listener);
      listeners.set(type, set);
    },
    removeEventListener: (type: string, listener: EventListenerOrEventListenerObject) => {
      listeners.get(type)?.delete(listener);
    },
    dispatchEvent: (event: Event) => {
      for (const listener of Array.from(listeners.get(event.type) ?? [])) {
        if (typeof listener === 'function') {
          listener(event);
        } else {
          listener.handleEvent(event);
        }
      }
      return true;
    },
  };

  Object.defineProperty(globalThis, 'HTMLElement', {
    configurable: true,
    writable: true,
    value: HTMLElementMock,
  });

  Object.defineProperty(globalThis, 'document', {
    configurable: true,
    writable: true,
    value: documentMock,
  });

  const windowMock = Object.assign(Object.create(globalThis), {
    innerWidth: 1280,
    innerHeight: 800,
    requestAnimationFrame: (cb: FrameRequestCallback) => {
      cb(0);
      return 1;
    },
    cancelAnimationFrame: vi.fn(),
    addEventListener: (type: string, listener: EventListenerOrEventListenerObject) => {
      const set = windowListeners.get(type) ?? new Set();
      set.add(listener);
      windowListeners.set(type, set);
    },
    removeEventListener: (type: string, listener: EventListenerOrEventListenerObject) => {
      windowListeners.get(type)?.delete(listener);
    },
  });
  if (installedWindow) {
    Object.defineProperty(globalThis, 'window', {
      configurable: true,
      writable: true,
      value: windowMock,
    });
  }

  const dispatchKey = (key: string, options: { shiftKey?: boolean } = {}) => {
    let immediateStopped = false;
    let prevented = false;
    const event = {
      key,
      shiftKey: Boolean(options.shiftKey),
      get defaultPrevented() {
        return prevented;
      },
      preventDefault: vi.fn(() => {
        prevented = true;
      }),
      stopPropagation: vi.fn(),
      stopImmediatePropagation: () => {
        immediateStopped = true;
      },
    } as unknown as KeyboardEvent;

    for (const listener of Array.from(windowListeners.get('keydown') ?? [])) {
      if (immediateStopped) break;
      if (typeof listener === 'function') {
        listener(event);
      } else {
        listener.handleEvent(event);
      }
    }
    for (const listener of Array.from(listeners.get('keydown') ?? [])) {
      if (immediateStopped) break;
      if (typeof listener === 'function') {
        listener(event);
      } else {
        listener.handleEvent(event);
      }
    }
    return event;
  };

  const createMockElement = (focusable?: HTMLElementMock[]) => {
    const el = new HTMLElementMock();
    el.focus = vi.fn(() => {
      documentMock.activeElement = el;
    });
    if (focusable) {
      el.querySelectorAll = () => focusable;
      el.contains = (node: unknown) => node === el || focusable.includes(node as HTMLElementMock);
    }
    return el;
  };

  return {
    bodyStyle,
    htmlStyle,
    dispatchKey,
    createMockElement,
    setActiveElement: (el: unknown) => {
      documentMock.activeElement = el;
    },
    restore: () => {
      if (previousHTMLElement) {
        Object.defineProperty(globalThis, 'HTMLElement', previousHTMLElement);
      } else {
        Reflect.deleteProperty(globalThis, 'HTMLElement');
      }

      if (previousDocument) {
        Object.defineProperty(globalThis, 'document', previousDocument);
      } else {
        Reflect.deleteProperty(globalThis, 'document');
      }

      if (installedWindow) {
        if (previousWindow) {
          Object.defineProperty(globalThis, 'window', previousWindow);
        } else {
          Reflect.deleteProperty(globalThis, 'window');
        }
      }
    },
  };
};

describe('Drawer overlay close guard', () => {
  let renderer: ReactTestRenderer | undefined;
  let domEnv: ReturnType<typeof installMinimalDom> | undefined;

  beforeEach(() => {
    vi.useFakeTimers();
    domEnv = installMinimalDom();
  });

  afterEach(() => {
    act(() => {
      renderer?.unmount();
    });
    renderer = undefined;
    domEnv?.restore();
    domEnv = undefined;
    vi.useRealTimers();
  });

  const mountDrawer = async (
    onClose: () => void,
    onBeforeClose?: () => boolean | Promise<boolean>
  ) => {
    await act(async () => {
      renderer = create(
        <Drawer open title="Test drawer" onClose={onClose} onBeforeClose={onBeforeClose}>
          <input aria-label="field" />
        </Drawer>
      );
    });

    // open effect 通过 queueMicrotask 切换可见态
    await act(async () => {
      await Promise.resolve();
    });

    return renderer!;
  };

  const findOverlay = (root: ReactTestRenderer) =>
    root.root.find((node) => String(node.props.className ?? '').includes('overlay'));

  it('closes when pointer starts and ends on overlay', async () => {
    const onClose = vi.fn();
    const mounted = await mountDrawer(onClose);
    const overlay = findOverlay(mounted);

    await act(async () => {
      overlay.props.onPointerDown(createPointerEvent(overlay, overlay, { pointerId: 1 }));
      overlay.props.onPointerUp(createPointerEvent(overlay, overlay, { pointerId: 1 }));
    });

    expect(onClose).not.toHaveBeenCalled();

    await act(async () => {
      vi.advanceTimersByTime(CLOSE_ANIMATION_DURATION);
    });

    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it('does not close when pointer starts inside drawer and ends on overlay', async () => {
    const onClose = vi.fn();
    const mounted = await mountDrawer(onClose);
    const overlay = findOverlay(mounted);
    const panel = mounted.root.findByProps({ role: 'dialog' });

    await act(async () => {
      // 模拟：在面板内按下，在遮罩上释放（拖选文字场景）
      overlay.props.onPointerDown(createPointerEvent(panel, overlay, { pointerId: 1 }));
      overlay.props.onPointerUp(createPointerEvent(overlay, overlay, { pointerId: 1 }));
    });

    await act(async () => {
      vi.advanceTimersByTime(CLOSE_ANIMATION_DURATION);
    });

    expect(onClose).not.toHaveBeenCalled();
  });

  it('does not close when pointer starts on overlay and ends inside drawer', async () => {
    const onClose = vi.fn();
    const mounted = await mountDrawer(onClose);
    const overlay = findOverlay(mounted);
    const panel = mounted.root.findByProps({ role: 'dialog' });

    await act(async () => {
      overlay.props.onPointerDown(createPointerEvent(overlay, overlay, { pointerId: 1 }));
      overlay.props.onPointerUp(createPointerEvent(panel, overlay, { pointerId: 1 }));
    });

    await act(async () => {
      vi.advanceTimersByTime(CLOSE_ANIMATION_DURATION);
    });

    expect(onClose).not.toHaveBeenCalled();
  });

  it('does not close when interleaved pointers mix panel and overlay starts', async () => {
    const onClose = vi.fn();
    const mounted = await mountDrawer(onClose);
    const overlay = findOverlay(mounted);
    const panel = mounted.root.findByProps({ role: 'dialog' });

    await act(async () => {
      // 指针 1：面板内按下；指针 2：遮罩上按下；释放指针 1 在遮罩上 → 不应关闭
      overlay.props.onPointerDown(createPointerEvent(panel, overlay, { pointerId: 1 }));
      overlay.props.onPointerDown(createPointerEvent(overlay, overlay, { pointerId: 2 }));
      overlay.props.onPointerUp(createPointerEvent(overlay, overlay, { pointerId: 1 }));
    });

    await act(async () => {
      vi.advanceTimersByTime(CLOSE_ANIMATION_DURATION);
    });

    expect(onClose).not.toHaveBeenCalled();
  });

  it('waits for the close guard before starting the animation', async () => {
    const onClose = vi.fn();
    let resolveGuard!: (allowed: boolean) => void;
    const onBeforeClose = vi.fn(
      () =>
        new Promise<boolean>((resolve) => {
          resolveGuard = resolve;
        })
    );
    const mounted = await mountDrawer(onClose, onBeforeClose);
    const closeButton = mounted.root.findByProps({ 'aria-label': 'common.close' });

    await act(async () => {
      closeButton.props.onClick();
      closeButton.props.onClick();
      vi.advanceTimersByTime(CLOSE_ANIMATION_DURATION);
    });

    expect(onBeforeClose).toHaveBeenCalledTimes(1);
    expect(onClose).not.toHaveBeenCalled();

    await act(async () => {
      resolveGuard(true);
      await Promise.resolve();
    });
    expect(onClose).not.toHaveBeenCalled();

    await act(async () => {
      vi.advanceTimersByTime(CLOSE_ANIMATION_DURATION);
    });
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it('keeps the drawer open when the close guard rejects the request', async () => {
    const onClose = vi.fn();
    const mounted = await mountDrawer(onClose, () => false);
    const closeButton = mounted.root.findByProps({ 'aria-label': 'common.close' });

    await act(async () => {
      closeButton.props.onClick();
      await Promise.resolve();
      vi.advanceTimersByTime(CLOSE_ANIMATION_DURATION);
    });

    expect(onClose).not.toHaveBeenCalled();
    expect(findOverlay(mounted).props.className).toContain('overlayEntering');
  });

  it('does not let an old close guard close a drawer reopened for a new target', async () => {
    const onClose = vi.fn();
    let resolveGuard!: (allowed: boolean) => void;
    const onBeforeClose = vi.fn(
      () =>
        new Promise<boolean>((resolve) => {
          resolveGuard = resolve;
        })
    );

    await mountDrawer(onClose, onBeforeClose);
    const closeButton = renderer!.root.findByProps({ 'aria-label': 'common.close' });
    await act(async () => {
      closeButton.props.onClick();
      await Promise.resolve();
    });

    await act(async () => {
      renderer!.update(
        <Drawer open={false} title="Test drawer" onClose={onClose} onBeforeClose={onBeforeClose}>
          <input aria-label="field" />
        </Drawer>
      );
      await Promise.resolve();
    });

    await act(async () => {
      renderer!.update(
        <Drawer open title="Reopened drawer" onClose={onClose} onBeforeClose={onBeforeClose}>
          <input aria-label="field" />
        </Drawer>
      );
      await Promise.resolve();
    });

    await act(async () => {
      resolveGuard(true);
      await Promise.resolve();
      vi.advanceTimersByTime(CLOSE_ANIMATION_DURATION);
    });

    expect(onClose).not.toHaveBeenCalled();
    expect(findOverlay(renderer!).props.className).toContain('overlayEntering');
  });
  it('uses closeLabel and blocks button, Escape, and overlay closing when closeDisabled is true', async () => {
    const onClose = vi.fn();
    const onBeforeClose = vi.fn(() => true);
    const keydownHandlers: Array<(event: { key: string; preventDefault: () => void }) => void> = [];
    const addSpy = vi
      .spyOn(document, 'addEventListener')
      .mockImplementation((type, listener) => {
        if (type === 'keydown' && typeof listener === 'function') {
          keydownHandlers.push(
            listener as unknown as (event: { key: string; preventDefault: () => void }) => void
          );
        }
      });
    try {
      await act(async () => {
        renderer = create(
          <Drawer
            open
            title="Locked drawer"
            closeLabel="Close details"
            closeDisabled
            onClose={onClose}
            onBeforeClose={onBeforeClose}
          >
            <input aria-label="field" />
          </Drawer>
        );
        await Promise.resolve();
      });

      const closeButton = renderer!.root.findByProps({ 'aria-label': 'Close details' });
      expect(closeButton.props.title).toBe('Close details');
      expect(closeButton.props.disabled).toBe(true);

      const overlay = findOverlay(renderer!);
      await act(async () => {
        closeButton.props.onClick();
        overlay.props.onPointerDown(createPointerEvent(overlay, overlay, { pointerId: 1 }));
        overlay.props.onPointerUp(createPointerEvent(overlay, overlay, { pointerId: 1 }));
        for (const handler of keydownHandlers) {
          handler({ key: 'Escape', preventDefault: vi.fn() });
        }
        await Promise.resolve();
        vi.advanceTimersByTime(CLOSE_ANIMATION_DURATION);
      });

      expect(onBeforeClose).not.toHaveBeenCalled();
      expect(onClose).not.toHaveBeenCalled();
    } finally {
      addSpy.mockRestore();
    }
  });

  it('does not flash back to entering when onClose updates open asynchronously after overlay close', async () => {
    const onClose = vi.fn(() => {
      globalThis.setTimeout(() => {
        renderer?.update(
          <Drawer open={false} title="Test drawer" onClose={onClose}>
            <input aria-label="field" />
          </Drawer>
        );
      }, 16);
    });

    const mounted = await mountDrawer(onClose);
    const overlay = findOverlay(mounted);

    await act(async () => {
      overlay.props.onPointerDown(createPointerEvent(overlay, overlay, { pointerId: 1 }));
      overlay.props.onPointerUp(createPointerEvent(overlay, overlay, { pointerId: 1 }));
    });

    expect(findOverlay(mounted).props.className).toContain('overlayClosing');

    await act(async () => {
      vi.advanceTimersByTime(CLOSE_ANIMATION_DURATION);
    });

    expect(onClose).toHaveBeenCalledTimes(1);
    // Before async parent update flips open=false, drawer must stay in closing state rather than flashing entering.
    expect(findOverlay(mounted).props.className).toContain('overlayClosing');
    expect(findOverlay(mounted).props.className).not.toContain('overlayEntering');

    await act(async () => {
      vi.advanceTimersByTime(16);
      await Promise.resolve();
    });

    // Once open becomes false, drawer unmounts immediately without re-running close animation.
    expect(mounted.root.findAllByProps({ role: 'dialog' })).toHaveLength(0);
  });

  it('traps Tab and Shift+Tab inside the topmost Drawer panel and yields when a Modal is open', async () => {
    const firstEl = domEnv!.createMockElement();
    const lastEl = domEnv!.createMockElement();
    const panelEl = domEnv!.createMockElement([firstEl, lastEl]);

    await act(async () => {
      renderer = create(
        <Drawer open title="Trap drawer" onClose={vi.fn()}>
          <input aria-label="field" />
        </Drawer>,
        {
          createNodeMock: (element) =>
            element.type === 'div' &&
            typeof element.props === 'object' &&
            element.props !== null &&
            'role' in element.props &&
            element.props.role === 'dialog'
              ? panelEl
              : null,
        }
      );
      await Promise.resolve();
    });

    // Tab on last focusable element wraps to first
    domEnv!.setActiveElement(lastEl);
    let tabEvent = domEnv!.dispatchKey('Tab');
    expect(tabEvent.preventDefault).toHaveBeenCalled();
    expect(firstEl.focus).toHaveBeenCalledTimes(1);

    // Shift+Tab on first focusable element wraps to last
    domEnv!.setActiveElement(firstEl);
    let shiftTabEvent = domEnv!.dispatchKey('Tab', { shiftKey: true });
    expect(shiftTabEvent.preventDefault).toHaveBeenCalled();
    expect(lastEl.focus).toHaveBeenCalledTimes(1);

    // Shift+Tab on panel itself wraps to last
    domEnv!.setActiveElement(panelEl);
    shiftTabEvent = domEnv!.dispatchKey('Tab', { shiftKey: true });
    expect(shiftTabEvent.preventDefault).toHaveBeenCalled();
    expect(lastEl.focus).toHaveBeenCalledTimes(2);

    // While a Modal is open on top, Drawer does not hijack Tab
    const unregisterModal = registerOpenModal();
    try {
      domEnv!.setActiveElement(lastEl);
      tabEvent = domEnv!.dispatchKey('Tab');
      expect(tabEvent.preventDefault).not.toHaveBeenCalled();
      expect(firstEl.focus).toHaveBeenCalledTimes(1);
    } finally {
      unregisterModal();
    }
  });

  it('reaches closed phase and releases scroll lock and key traps across closing -> open=true -> open=false before microtask flush', async () => {
    domEnv!.bodyStyle.overflow = 'auto';
    domEnv!.htmlStyle.overflow = 'scroll';
    const onClose = vi.fn();

    const mounted = await mountDrawer(onClose);

    // Start closing with an active close timer
    await act(async () => {
      mounted.update(
        <Drawer open={false} title="Test drawer" onClose={onClose}>
          <input aria-label="field" />
        </Drawer>
      );
      await Promise.resolve();
      vi.advanceTimersByTime(100);
    });
    expect(findOverlay(mounted).props.className).toContain('overlayClosing');

    // Flip open true -> false before the queued entering microtask flushes
    act(() => {
      mounted.update(
        <Drawer open title="Test drawer" onClose={onClose}>
          <input aria-label="field" />
        </Drawer>
      );
      mounted.update(
        <Drawer open={false} title="Test drawer" onClose={onClose}>
          <input aria-label="field" />
        </Drawer>
      );
    });

    await act(async () => {
      await Promise.resolve();
      vi.advanceTimersByTime(CLOSE_ANIMATION_DURATION);
    });

    expect(mounted.root.findAllByProps({ role: 'dialog' })).toHaveLength(0);
    expect(domEnv!.bodyStyle.overflow).toBe('auto');
    expect(domEnv!.htmlStyle.overflow).toBe('scroll');

    const escapeEvent = domEnv!.dispatchKey('Escape');
    const tabEvent = domEnv!.dispatchKey('Tab');
    expect(escapeEvent.preventDefault).not.toHaveBeenCalled();
    expect(tabEvent.preventDefault).not.toHaveBeenCalled();
  });

  it('yields Escape to an open Select dropdown for both Drawer and useDrawerSubViewEscape', async () => {
    const onClose = vi.fn();
    const onExitSubView = vi.fn();

    function SubViewHarness() {
      useDrawerSubViewEscape(true, onExitSubView);
      return <input aria-label="field" />;
    }

    await act(async () => {
      renderer = create(
        <Drawer open title="Test drawer" onClose={onClose}>
          <SubViewHarness />
        </Drawer>
      );
      await Promise.resolve();
    });

    const unregisterSelect = registerOpenSelect();
    try {
      let escWhileSelectOpen!: KeyboardEvent;
      act(() => {
        escWhileSelectOpen = domEnv!.dispatchKey('Escape');
      });
      expect(escWhileSelectOpen.preventDefault).not.toHaveBeenCalled();
      expect(onExitSubView).not.toHaveBeenCalled();
      expect(onClose).not.toHaveBeenCalled();
    } finally {
      unregisterSelect();
    }

    // Once the Select closes, Escape exits the subview first without closing the Drawer.
    let escAfterSelectClosed!: KeyboardEvent;
    act(() => {
      escAfterSelectClosed = domEnv!.dispatchKey('Escape');
    });
    expect(onExitSubView).toHaveBeenCalledTimes(1);
    expect(onClose).not.toHaveBeenCalled();
    expect(escAfterSelectClosed.preventDefault).toHaveBeenCalled();
  });

  it('dismisses a real Select inside Drawer on Escape, restores trigger focus, and ignores hidden selects', async () => {
    const onClose = vi.fn();
    const onExitSubView = vi.fn();
    const firstTriggerEl = domEnv!.createMockElement();
    const secondTriggerEl = domEnv!.createMockElement();
    const selectOptions = [
      { value: 'a', label: 'Option A' },
      { value: 'b', label: 'Option B' },
    ];

    function RealSelectDrawerHarness() {
      useDrawerSubViewEscape(true, onExitSubView);
      return (
        <>
          <Select
            value="a"
            options={selectOptions}
            onChange={vi.fn()}
            ariaLabel="Primary select"
          />
          <Select
            value="b"
            options={selectOptions}
            onChange={vi.fn()}
            ariaLabel="Secondary select"
          />
        </>
      );
    }

    await act(async () => {
      renderer = create(
        <Drawer open title="Select drawer" onClose={onClose}>
          <RealSelectDrawerHarness />
        </Drawer>,
        {
          createNodeMock: (element) => {
            const props = (element.props ?? {}) as Record<string, unknown>;
            if (element.type === 'button' && props['aria-label'] === 'Primary select') {
              return firstTriggerEl;
            }
            if (element.type === 'button' && props['aria-label'] === 'Secondary select') {
              return secondTriggerEl;
            }
            return domEnv!.createMockElement();
          },
        }
      );
      await Promise.resolve();
    });

    const primaryTrigger = renderer!.root.findByProps({ 'aria-label': 'Primary select' });
    const secondaryTrigger = renderer!.root.findByProps({ 'aria-label': 'Secondary select' });

    // Opening primary Select shows listbox; peer opening secondary closes primary.
    act(() => {
      primaryTrigger.props.onClick();
    });
    expect(renderer!.root.findAllByProps({ role: 'listbox' })).toHaveLength(1);

    act(() => {
      secondaryTrigger.props.onClick();
    });
    expect(renderer!.root.findAllByProps({ role: 'listbox' })).toHaveLength(1);
    expect(primaryTrigger.props['aria-expanded']).toBe(false);
    expect(secondaryTrigger.props['aria-expanded']).toBe(true);

    // Escape dismisses secondary Select, restores focus to its trigger, and keeps SubView + Drawer open.
    act(() => {
      domEnv!.dispatchKey('Escape');
    });
    expect(renderer!.root.findAllByProps({ role: 'listbox' })).toHaveLength(0);
    expect(secondTriggerEl.focus).toHaveBeenCalledTimes(1);
    expect(onExitSubView).not.toHaveBeenCalled();
    expect(onClose).not.toHaveBeenCalled();

    // A hidden-route Select (e.g. inside a retained [hidden] panel) closes its portal
    // immediately when hidden via MutationObserver, never leaving a stray listbox or blocking Escape.
    let mutationCb: MutationCallback | null = null;
    const prevMO = globalThis.MutationObserver;
    class MockMutationObserver {
      constructor(cb: MutationCallback) {
        mutationCb = cb;
      }
      observe() {}
      disconnect() {}
      takeRecords() {
        return [];
      }
    }
    Object.defineProperty(globalThis, 'MutationObserver', {
      configurable: true,
      writable: true,
      value: MockMutationObserver,
    });
    try {
      act(() => {
        primaryTrigger.props.onClick();
      });
      expect(renderer!.root.findAllByProps({ role: 'listbox' })).toHaveLength(1);
      expect(hasOpenSelect()).toBe(true);

      // Hide retained route programmatically -> observer fires -> portal unmounts & Escape passes through.
      firstTriggerEl.hiddenAncestor = true;
      act(() => {
        mutationCb?.([], {} as MutationObserver);
      });
      expect(renderer!.root.findAllByProps({ role: 'listbox' })).toHaveLength(0);
      expect(hasOpenSelect()).toBe(false);
      act(() => {
        domEnv!.dispatchKey('Escape');
      });
      expect(onExitSubView).toHaveBeenCalledTimes(1);
      expect(onClose).not.toHaveBeenCalled();
    } finally {
      Object.defineProperty(globalThis, 'MutationObserver', {
        configurable: true,
        writable: true,
        value: prevMO,
      });
    }
    // When two active selects are registered, only the topmost active select owns Escape.
    firstTriggerEl.hiddenAncestor = false;
    const regA = registerOpenSelect(() => true);
    const regB = registerOpenSelect(() => true);
    const regHidden = registerOpenSelect(() => false);
    try {
      expect(isTopmostSelect(regA.token)).toBe(false);
      expect(isTopmostSelect(regB.token)).toBe(true);
      expect(isTopmostSelect(regHidden.token)).toBe(false);
    } finally {
      regHidden();
      regB();
      regA();
    }
  });

  it('does not steal focus on Detail->Editor transition, restores list trigger when Editor closes, and restores surviving parent drawer trigger', async () => {
    const listTrigger = domEnv!.createMockElement();
    const detailEditBtn = domEnv!.createMockElement();
    detailEditBtn.dialogAncestor = true;
    const editorInput = domEnv!.createMockElement();
    editorInput.dialogAncestor = true;
    domEnv!.setActiveElement(listTrigger);

    await act(async () => {
      renderer = create(
        <>
          <Drawer open={true} title="Detail" onClose={vi.fn()}>
            <button type="button">Edit</button>
          </Drawer>
          <Drawer open={false} title="Editor" onClose={vi.fn()}>
            <input aria-label="name" />
          </Drawer>
        </>
      );
    });
    await act(async () => {
      await Promise.resolve();
    });

    // Focus moves to Detail's Edit button, which triggers Detail -> Editor transition in the same render.
    domEnv!.setActiveElement(detailEditBtn);
    await act(async () => {
      renderer!.update(
        <>
          <Drawer open={false} title="Detail" onClose={vi.fn()}>
            <button type="button">Edit</button>
          </Drawer>
          <Drawer open={true} title="Editor" onClose={vi.fn()}>
            <input aria-label="name" />
          </Drawer>
        </>
      );
    });
    await act(async () => {
      await Promise.resolve();
    });
    domEnv!.setActiveElement(editorInput);

    // Detail finishes unmounting: must NOT steal focus back to listTrigger while Editor is open.
    detailEditBtn.isConnected = false;
    await act(async () => {
      vi.advanceTimersByTime(CLOSE_ANIMATION_DURATION + 50);
    });
    expect(listTrigger.focus).not.toHaveBeenCalled();

    // When Editor later closes, detailEditBtn is disconnected so focus falls back to listTrigger.
    await act(async () => {
      renderer!.update(
        <>
          <Drawer open={false} title="Detail" onClose={vi.fn()}>
            <button type="button">Edit</button>
          </Drawer>
          <Drawer open={false} title="Editor" onClose={vi.fn()}>
            <input aria-label="name" />
          </Drawer>
        </>
      );
    });
    await act(async () => {
      await Promise.resolve();
      vi.advanceTimersByTime(CLOSE_ANIMATION_DURATION + 50);
    });
    expect(listTrigger.focus).toHaveBeenCalledTimes(1);

    // Surviving lower drawer case: child drawer closing while parent stays open restores parent trigger.
    const parentTrigger = domEnv!.createMockElement();
    parentTrigger.dialogAncestor = true;
    domEnv!.setActiveElement(listTrigger);
    await act(async () => {
      renderer!.update(
        <>
          <Drawer open={true} title="Parent" onClose={vi.fn()}>
            <button type="button">Open Child</button>
          </Drawer>
          <Drawer open={false} title="Child" onClose={vi.fn()}>
            <input aria-label="child" />
          </Drawer>
        </>
      );
    });
    await act(async () => {
      await Promise.resolve();
    });
    domEnv!.setActiveElement(parentTrigger);
    await act(async () => {
      renderer!.update(
        <>
          <Drawer open={true} title="Parent" onClose={vi.fn()}>
            <button type="button">Open Child</button>
          </Drawer>
          <Drawer open={true} title="Child" onClose={vi.fn()}>
            <input aria-label="child" />
          </Drawer>
        </>
      );
    });
    await act(async () => {
      await Promise.resolve();
    });
    await act(async () => {
      renderer!.update(
        <>
          <Drawer open={true} title="Parent" onClose={vi.fn()}>
            <button type="button">Open Child</button>
          </Drawer>
          <Drawer open={false} title="Child" onClose={vi.fn()}>
            <input aria-label="child" />
          </Drawer>
        </>
      );
    });
    await act(async () => {
      await Promise.resolve();
      vi.advanceTimersByTime(CLOSE_ANIMATION_DURATION + 50);
    });
    expect(parentTrigger.focus).toHaveBeenCalledTimes(1);
  });

  it('consumes fallback focus target when last drawer closes under a modal and blocks Enter/Space while closing', async () => {
    const staleOutsideBtn = domEnv!.createMockElement();
    domEnv!.setActiveElement(staleOutsideBtn);

    await act(async () => {
      renderer = create(
        <Drawer open={true} title="First" onClose={vi.fn()}>
          <button type="button">Save</button>
        </Drawer>
      );
    });
    await act(async () => {
      await Promise.resolve();
    });

    // Start closing via parent open=false while a Modal is open:
    // closing under Modal must consume (clear) the module-level fallback target.
    const unregisterModal = registerOpenModal();
    await act(async () => {
      renderer!.update(
        <Drawer open={false} title="First" onClose={vi.fn()}>
          <button type="button">Save</button>
        </Drawer>
      );
    });
    await act(async () => {
      vi.advanceTimersByTime(CLOSE_ANIMATION_DURATION + 50);
    });
    expect(staleOutsideBtn.focus).not.toHaveBeenCalled();
    unregisterModal();

    // Opening and closing a later drawer from a disconnected element must NOT restore staleOutsideBtn.
    const disconnectedTrigger = domEnv!.createMockElement();
    disconnectedTrigger.dialogAncestor = true;
    domEnv!.setActiveElement(disconnectedTrigger);
    const onClose = vi.fn();
    await act(async () => {
      renderer!.update(
        <Drawer open={true} title="Second" onClose={onClose}>
          <button type="button">Create</button>
        </Drawer>
      );
    });
    await act(async () => {
      await Promise.resolve();
    });
    disconnectedTrigger.isConnected = false;

    // Drawer-initiated Escape close -> Enter mid-exit is prevented.
    await act(async () => {
      domEnv!.dispatchKey('Escape');
    });
    const enterEv = domEnv!.dispatchKey('Enter');
    expect(enterEv.preventDefault).toHaveBeenCalled();
    await act(async () => {
      vi.advanceTimersByTime(CLOSE_ANIMATION_DURATION + 50);
    });
    expect(onClose).toHaveBeenCalledTimes(1);
    await act(async () => {
      renderer!.update(
        <Drawer open={false} title="Second" onClose={onClose}>
          <button type="button">Create</button>
        </Drawer>
      );
    });
    await act(async () => {
      vi.advanceTimersByTime(CLOSE_ANIMATION_DURATION + 50);
    });
    expect(staleOutsideBtn.focus).not.toHaveBeenCalled();
  });

  it('recovers Drawer back to entering when onClose declines to set open=false', async () => {
    let allowClose = false;
    const onClose = vi.fn(() => {
      if (!allowClose) return;
      mounted.update(
        <Drawer open={false} title="Guarded Drawer" onClose={onClose}>
          <input aria-label="field" />
        </Drawer>
      );
    });

    const mounted = await mountDrawer(onClose);

    await act(async () => {
      domEnv!.dispatchKey('Escape');
      vi.advanceTimersByTime(CLOSE_ANIMATION_DURATION);
    });
    expect(onClose).toHaveBeenCalledTimes(1);

    // After the 100ms reconcile grace window, Drawer recovers to entering instead of stranding in closing.
    await act(async () => {
      vi.advanceTimersByTime(150);
      await Promise.resolve();
    });
    expect(findOverlay(mounted).props.className).toContain('overlayEntering');
    expect(findOverlay(mounted).props.className).not.toContain('overlayClosing');

    allowClose = true;
    await act(async () => {
      domEnv!.dispatchKey('Escape');
      vi.advanceTimersByTime(CLOSE_ANIMATION_DURATION);
      await Promise.resolve();
    });
    expect(onClose).toHaveBeenCalledTimes(2);
    expect(mounted.root.findAllByProps({ role: 'dialog' })).toHaveLength(0);
    expect(domEnv!.bodyStyle.overflow).toBe('');
    expect(domEnv!.htmlStyle.overflow).toBe('');
  });

  it('recovers Drawer to entering when closeDisabled toggles true -> false before microtask flush mid-fadeout', async () => {
    const onClose = vi.fn(() => {
      mounted.update(
        <Drawer open={false} title="Lockable Drawer" onClose={onClose}>
          <input aria-label="field" />
        </Drawer>
      );
    });

    const mounted = await mountDrawer(onClose);

    await act(async () => {
      domEnv!.dispatchKey('Escape');
      vi.advanceTimersByTime(100);
    });
    expect(findOverlay(mounted).props.className).toContain('overlayClosing');

    act(() => {
      mounted.update(
        <Drawer open closeDisabled title="Lockable Drawer" onClose={onClose}>
          <input aria-label="field" />
        </Drawer>
      );
    });
    act(() => {
      mounted.update(
        <Drawer open closeDisabled={false} title="Lockable Drawer" onClose={onClose}>
          <input aria-label="field" />
        </Drawer>
      );
    });

    await act(async () => {
      await Promise.resolve();
      vi.advanceTimersByTime(CLOSE_ANIMATION_DURATION);
    });

    expect(onClose).not.toHaveBeenCalled();
    expect(findOverlay(mounted).props.className).toContain('overlayEntering');
    expect(findOverlay(mounted).props.className).not.toContain('overlayClosing');

    await act(async () => {
      domEnv!.dispatchKey('Escape');
      vi.advanceTimersByTime(CLOSE_ANIMATION_DURATION);
      await Promise.resolve();
    });
    expect(onClose).toHaveBeenCalledTimes(1);
    expect(mounted.root.findAllByProps({ role: 'dialog' })).toHaveLength(0);
    expect(domEnv!.bodyStyle.overflow).toBe('');
  });

  it('cancels pending async onBeforeClose when closeDisabled flips true before guard resolves', async () => {
    let resolveGuard!: (allowed: boolean) => void;
    const onBeforeClose = vi.fn(
      () =>
        new Promise<boolean>((resolve) => {
          resolveGuard = resolve;
        })
    );
    const onClose = vi.fn();

    const mounted = await mountDrawer(onClose, onBeforeClose);

    await act(async () => {
      domEnv!.dispatchKey('Escape');
      await Promise.resolve();
    });
    expect(onBeforeClose).toHaveBeenCalledTimes(1);

    await act(async () => {
      mounted.update(
        <Drawer open closeDisabled title="Test drawer" onClose={onClose} onBeforeClose={onBeforeClose}>
          <input aria-label="field" />
        </Drawer>
      );
    });

    await act(async () => {
      resolveGuard(true);
      await Promise.resolve();
      vi.advanceTimersByTime(CLOSE_ANIMATION_DURATION);
    });

    expect(onClose).not.toHaveBeenCalled();
    expect(findOverlay(mounted).props.className).toContain('overlayEntering');
  });
});
