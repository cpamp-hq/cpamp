import type * as ReactDom from 'react-dom';
import { act, create, type ReactTestRenderer } from 'react-test-renderer';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

vi.mock('react-dom', async () => {
  const actual = await vi.importActual<typeof ReactDom>('react-dom');
  return {
    ...actual,
    createPortal: (children: unknown) => children,
  };
});

vi.mock('@/components/ui/overlayEscapeStack', () => ({
  acquireOverlayScrollLock: () => () => {},
  getOverlayFocusableElements: () => [],
  isTopmostModal: () => true,
  registerOpenModal: () => {
    const unregister = (() => {}) as (() => void) & { token: symbol };
    unregister.token = Symbol('modal');
    return unregister;
  },
}));

import { AppFooter } from './AppFooter';
Reflect.set(globalThis, 'IS_REACT_ACT_ENVIRONMENT', true);

describe('AppFooter offline license notices', () => {
  let renderer: ReactTestRenderer | undefined;
  let restoreDocument: (() => void) | undefined;
  let keydownHandler: ((event: KeyboardEvent) => void) | undefined;
  let langChangeListeners: Array<() => void> = [];
  let documentElementStub: {
    lang: string;
    style: Record<string, string>;
    classList: { add: () => void; remove: () => void };
    scrollTop: number;
  };

  beforeEach(() => {
    const previousDocument = Object.getOwnPropertyDescriptor(globalThis, 'document');
    const body = { style: {}, classList: { add: () => {}, remove: () => {} } };
    langChangeListeners = [];
    documentElementStub = {
      lang: 'en',
      style: {},
      classList: { add: () => {}, remove: () => {} },
      scrollTop: 0,
    };
    const documentStub = {
      activeElement: null,
      body,
      documentElement: documentElementStub,
      querySelector: () => null,
      addEventListener: (type: string, handler: (event: KeyboardEvent) => void) => {
        if (type === 'keydown') keydownHandler = handler;
      },
      removeEventListener: (type: string) => {
        if (type === 'keydown') keydownHandler = undefined;
      },
    };
    Object.defineProperty(globalThis, 'document', {
      configurable: true,
      value: documentStub,
    });
    vi.stubGlobal(
      'MutationObserver',
      class {
        private callback: () => void;
        constructor(callback: () => void) {
          this.callback = callback;
        }
        observe() {
          langChangeListeners.push(this.callback);
        }
        disconnect() {
          langChangeListeners = langChangeListeners.filter((item) => item !== this.callback);
        }
      }
    );
    restoreDocument = () => {
      if (previousDocument) {
        Object.defineProperty(globalThis, 'document', previousDocument);
      } else {
        Reflect.deleteProperty(globalThis, 'document');
      }
    };
    keydownHandler = undefined;
  });

  afterEach(() => {
    act(() => renderer?.unmount());
    renderer = undefined;
    restoreDocument?.();
    restoreDocument = undefined;
    vi.unstubAllGlobals();
  });

  const openDialog = async () => {
    const trigger = renderer!.root.findByProps({ 'data-testid': 'license-notices-trigger' });
    await act(async () => {
      trigger.props.onClick();
    });
    await act(async () => {
      await vi.dynamicImportSettled();
    });
    return trigger;
  };

  it('opens a lazy read-only modal with CPAMP MIT license and real bundled notices offline', async () => {
    const fetchSpy = vi.fn();
    vi.stubGlobal('fetch', fetchSpy);

    act(() => {
      renderer = create(<AppFooter version="2.0.0" />);
    });

    const trigger = renderer!.root.findByProps({ 'data-testid': 'license-notices-trigger' });
    expect(trigger.props.type).toBe('button');
    expect(trigger.props['aria-haspopup']).toBe('dialog');
    expect(trigger.props['aria-expanded']).toBe(false);
    expect(trigger.children).toEqual(['Licenses']);
    expect(renderer!.root.findAllByProps({ 'data-testid': 'license-notices-dialog' })).toHaveLength(
      0
    );

    await openDialog();

    expect(trigger.props['aria-expanded']).toBe(true);
    const dialog = renderer!.root.findByProps({ 'data-testid': 'license-notices-dialog' });
    expect(dialog.props.role).toBe('dialog');
    expect(dialog.props['aria-modal']).toBe('true');

    const licenseTexts = renderer!.root.findAllByType('pre').map((node) => node.children.join(''));
    expect(licenseTexts.some((text) => text.includes('MIT License'))).toBe(true);
    expect(licenseTexts.some((text) => text.includes('Copyright (c) 2026 Seakee'))).toBe(true);
    expect(
      licenseTexts.some((text) => text.includes('Permission is hereby granted, free of charge'))
    ).toBe(true);
    // Multi-file Apache-2.0 package (LICENSE + NOTICE + licenses/LICENSE-d3) and pinned supplemental notice
    expect(licenseTexts.some((text) => text.includes('Apache License'))).toBe(true);

    const summaries = renderer!.root.findAllByType('summary').map((node) =>
      node
        .findAllByType('span')
        .map((span) => span.children.filter((child) => typeof child === 'string').join(''))
        .join(' ')
    );
    expect(summaries.some((text) => text.includes('echarts@6.1.0'))).toBe(true);
    expect(summaries.some((text) => text.includes('@uiw/react-codemirror@4.25.3'))).toBe(true);

    // Pinned bundled/upstream sources (Lucide, Lobe icons, Cli-Proxy-API-Management-Center)
    expect(summaries.some((text) => text.includes('lucide-icons/lucide@e715245d'))).toBe(true);
    expect(summaries.some((text) => text.includes('lobehub/lobe-icons@c8ae5438'))).toBe(true);
    expect(
      summaries.some((text) =>
        text.includes('router-for-me/Cli-Proxy-API-Management-Center@3b886e47')
      )
    ).toBe(true);
    expect(licenseTexts.some((text) => text.includes('ISC License'))).toBe(true);
    expect(
      licenseTexts.some((text) => text.includes('Copyright (c) 2026 Lucide Icons and Contributors'))
    ).toBe(true);
    expect(licenseTexts.some((text) => text.includes('Cole Bemis'))).toBe(true);
    expect(licenseTexts.some((text) => text.includes('Copyright (c) 2023 LobeHub'))).toBe(true);
    expect(licenseTexts.some((text) => text.includes('Copyright (c) 2026 Router-For.ME'))).toBe(
      true
    );

    // Dedicated third-party trademark notice section renders immediately (not inside <details>)
    const bundledSection = renderer!.root.findByProps({
      'data-testid': 'license-bundled-sources-section',
    });
    expect(bundledSection.findAllByType('details')).toHaveLength(3);
    const trademarkNotices = renderer!.root.findAllByProps({
      'data-testid': 'license-trademark-notice',
    });
    expect(trademarkNotices.length).toBeGreaterThanOrEqual(1);
    const trademarkText = trademarkNotices
      .map((node) => node.children.filter((child) => typeof child === 'string').join(''))
      .join('\n')
      .replace(/\s+/g, ' ');
    expect(trademarkText).toContain('Third-Party Provider Trademark Notice');
    expect(trademarkText).toContain(
      'trademarks or registered trademarks of their respective owners'
    );
    expect(trademarkText).toContain('nominative identification');
    expect(fetchSpy).not.toHaveBeenCalled();
  });

  it('closes on Escape, close button, and backdrop without touching existing footer links', async () => {
    act(() => {
      renderer = create(<AppFooter version="2.0.0" />);
    });

    expect(renderer!.root.findAllByType('a')).toHaveLength(3);
    const trigger = await openDialog();
    expect(keydownHandler).toBeTypeOf('function');
    expect(renderer!.root.findAllByProps({ 'data-testid': 'license-notices-dialog' })).toHaveLength(
      1
    );

    act(() => {
      keydownHandler?.({
        key: 'Escape',
        preventDefault: () => {},
        stopPropagation: () => {},
      } as KeyboardEvent);
    });
    expect(renderer!.root.findAllByProps({ 'data-testid': 'license-notices-dialog' })).toHaveLength(
      0
    );
    expect(trigger.props['aria-expanded']).toBe(false);

    await openDialog();
    const closeButton = renderer!.root.findByProps({ 'data-testid': 'license-notices-close' });
    act(() => {
      closeButton.props.onClick();
    });
    expect(renderer!.root.findAllByProps({ 'data-testid': 'license-notices-dialog' })).toHaveLength(
      0
    );

    await openDialog();
    const backdrop = renderer!.root.findByProps({ 'data-testid': 'license-notices-backdrop' });
    act(() => {
      backdrop.props.onClick();
    });
    expect(renderer!.root.findAllByProps({ 'data-testid': 'license-notices-dialog' })).toHaveLength(
      0
    );
    expect(renderer!.root.findAllByType('a')).toHaveLength(3);
  });

  it('updates trigger and dialog labels when document language changes', async () => {
    act(() => {
      renderer = create(<AppFooter version="2.0.0" />);
    });

    const trigger = await openDialog();
    expect(trigger.children).toEqual(['Licenses']);
    expect(renderer!.root.findByType('h2').children).toEqual(['Licenses & third-party notices']);

    const headingsText = () =>
      renderer!.root
        .findByProps({ 'data-testid': 'license-notices-dialog' })
        .findAllByType('h3')
        .map((node) => node.children.filter((child) => typeof child === 'string').join(''));

    const bundledHeadingText = () =>
      renderer!.root
        .findByProps({ 'data-testid': 'license-bundled-sources-section' })
        .findByType('h3')
        .children.filter((child) => typeof child === 'string')
        .join('');
    expect(bundledHeadingText()).toBe('Bundled assets & upstream notices (3)');
    expect(
      renderer!.root
        .findByProps({ 'data-testid': 'license-trademarks-section' })
        .findByType('h3')
        .children.filter((child) => typeof child === 'string')
        .join('')
    ).toBe('Third-party trademark notice');

    act(() => {
      documentElementStub.lang = 'zh-CN';
      for (const listener of langChangeListeners) listener();
    });
    expect(trigger.children).toEqual(['开源许可']);
    expect(renderer!.root.findByType('h2').children).toEqual(['开源许可与第三方声明']);
    expect(headingsText()).toContain('内置静态资源与上游声明（3 项）');
    expect(headingsText()).toContain('第三方商标声明');

    act(() => {
      documentElementStub.lang = 'ru';
      for (const listener of langChangeListeners) listener();
    });
    expect(trigger.children).toEqual(['Лицензии']);
    expect(renderer!.root.findByType('h2').children).toEqual([
      'Лицензии и уведомления третьих сторон',
    ]);
    expect(headingsText()).toContain('Встроенные ресурсы и уведомления upstream (3)');
    expect(headingsText()).toContain('Уведомление о товарных знаках третьих сторон');
  });
});
