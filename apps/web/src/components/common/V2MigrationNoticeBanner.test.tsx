import { act, create, type ReactTestInstance, type ReactTestRenderer } from 'react-test-renderer';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { setDemoMode } from '@/features/demo/demoMode';
import en from '@/i18n/locales/en.json';
import ru from '@/i18n/locales/ru.json';
import zhCN from '@/i18n/locales/zh-CN.json';
import zhTW from '@/i18n/locales/zh-TW.json';
import { STORAGE_KEY_V2_MIGRATION_NOTICE_DISMISSED } from './v2MigrationNotice';
import { V2MigrationNoticeBanner } from './V2MigrationNoticeBanner';

const mocks = vi.hoisted(() => ({
  language: 'en-US',
}));

vi.mock('react-i18next', () => ({
  useTranslation: () => ({
    t: (key: string) => key,
    i18n: { language: mocks.language },
  }),
}));

vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true);

let renderer: ReactTestRenderer | undefined;

const createMemoryStorage = (initial: Record<string, string> = {}) => {
  const store = new Map<string, string>(Object.entries(initial));
  return {
    store,
    getItem: vi.fn((key: string) => store.get(key) ?? null),
    setItem: vi.fn((key: string, value: string) => {
      store.set(key, value);
    }),
    removeItem: vi.fn((key: string) => {
      store.delete(key);
    }),
  };
};

const installWindow = (localStorage: unknown) => {
  vi.stubGlobal('window', {
    location: { hash: '#/' },
    localStorage,
  });
};

const text = (node: ReactTestInstance): string =>
  node.children.map((child) => (typeof child === 'string' ? child : text(child))).join('');

const renderBanner = async () => {
  await act(async () => {
    const element = <V2MigrationNoticeBanner />;
    if (renderer) renderer.update(element);
    else renderer = create(element);
  });
};

beforeEach(() => {
  mocks.language = 'en-US';
  setDemoMode(false);
  installWindow(createMemoryStorage());
});

afterEach(async () => {
  if (renderer) {
    await act(async () => {
      renderer?.unmount();
    });
    renderer = undefined;
  }
  setDemoMode(false);
  vi.unstubAllGlobals();
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true);
});

describe('V2MigrationNoticeBanner', () => {
  it('renders the migration notice with EN links for non-Chinese locales', async () => {
    mocks.language = 'ru';
    await renderBanner();

    const links = renderer!.root.findAllByType('a');
    expect(links).toHaveLength(2);
    expect(links[0].props.href).toBe(
      'https://cpamp-docs.seakee.dev/en/operations/update.html'
    );
    expect(links[0].props.target).toBe('_blank');
    expect(links[0].props.rel).toBe('noopener noreferrer');
    expect(links[1].props.href).toBe('https://cpamp-docs.seakee.dev/en/');
    expect(links[1].props.target).toBe('_blank');
    expect(links[1].props.rel).toBe('noopener noreferrer');

    const dismissButton = renderer!.root.findByType('button');
    expect(dismissButton.props.type).toBe('button');
    expect(dismissButton.props['aria-label']).toBe('v2_migration_notice.dismiss_label');
    const banner = renderer!.root.findByType('aside');
    expect(banner.props['aria-labelledby']).toBe('v2-migration-notice-title');
    const title = renderer!.root.findByProps({ id: 'v2-migration-notice-title' });
    expect(title.type).toBe('p');
    expect(text(title)).toBe('v2_migration_notice.banner_title');
    expect(renderer!.root.findAllByType('h2')).toHaveLength(0);
    expect(text(renderer!.root)).toContain('v2_migration_notice.banner_body');
  });

  it.each(['zh-CN', 'zh-TW', 'zh'])('selects ZH docs URLs when language is %s', async (lang) => {
    mocks.language = lang;
    await renderBanner();

    const links = renderer!.root.findAllByType('a');
    expect(links[0].props.href).toBe(
      'https://cpamp-docs.seakee.dev/operations/update.html'
    );
    expect(links[1].props.href).toBe('https://cpamp-docs.seakee.dev/');
  });

  it('hides the banner and persists dismissal in localStorage when dismissed', async () => {
    const storage = createMemoryStorage();
    installWindow(storage);
    await renderBanner();

    await act(async () => {
      renderer!.root.findByType('button').props.onClick();
    });

    expect(storage.setItem).toHaveBeenCalledWith(STORAGE_KEY_V2_MIGRATION_NOTICE_DISMISSED, '1');
    expect(renderer!.toJSON()).toBeNull();
  });

  it('does not render when already dismissed in localStorage', async () => {
    const storage = createMemoryStorage({
      [STORAGE_KEY_V2_MIGRATION_NOTICE_DISMISSED]: '1',
    });
    installWindow(storage);
    await renderBanner();

    expect(storage.getItem).toHaveBeenCalledWith(STORAGE_KEY_V2_MIGRATION_NOTICE_DISMISSED);
    expect(renderer!.toJSON()).toBeNull();
  });

  it('handles blocked localStorage reads and writes without throwing', async () => {
    const storage = {
      getItem: vi.fn(() => {
        throw new Error('storage blocked');
      }),
      setItem: vi.fn(() => {
        throw new Error('storage blocked');
      }),
    };
    installWindow(storage);
    await renderBanner();

    expect(renderer!.root.findByType('aside')).toBeDefined();

    await act(async () => {
      renderer!.root.findByType('button').props.onClick();
    });

    expect(renderer!.toJSON()).toBeNull();
  });

  it('hides in demo mode', async () => {
    setDemoMode(true);
    await renderBanner();

    expect(renderer!.toJSON()).toBeNull();
  });

  it('keeps identical migration notice keys and factual milestones across all locales', () => {
    const expectedKeys = Object.keys(en.v2_migration_notice).sort();

    for (const locale of [en, ru, zhCN, zhTW]) {
      const section = locale.v2_migration_notice;
      expect(Object.keys(section).sort()).toEqual(expectedKeys);
      for (const value of Object.values(section)) {
        expect(value).toBeTypeOf('string');
        expect(value.trim().length).toBeGreaterThan(0);
      }
      expect(section.banner_body).toContain('90');
      expect(section.banner_body).toContain('2027-01-01 00:00 UTC');
      expect(section.banner_body).toContain('/v0/management');
      expect(section.card_point_v2_ga).toContain('v2.0.0');
      expect(section.card_point_maintenance_window).toContain('90');
      expect(section.card_point_management_api).toContain('2027-01-01 00:00 UTC');
      expect(section.card_point_management_api).toContain('/v0/management');
    }
  });
});
