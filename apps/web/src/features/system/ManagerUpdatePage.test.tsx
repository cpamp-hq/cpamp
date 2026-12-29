import { act, create, type ReactTestInstance, type ReactTestRenderer } from 'react-test-renderer';
import { MemoryRouter } from 'react-router-dom';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { Select } from '@/components/ui/Select';
import { ToggleSwitch } from '@/components/ui/ToggleSwitch';
import { ManagerUpdatePage } from './ManagerUpdatePage';
import type { ReleaseInfo, UpdateStatus } from './managerUpdateApi';

const mocks = vi.hoisted(() => ({
  updates: {
    status: null as UpdateStatus | null,
    available: true,
    busy: false,
    v2Busy: false,
    error: false,
    v2MuteError: false,
    check: vi.fn(),
    setChannel: vi.fn(),
    setV2Muted: vi.fn(),
  },
  copy: vi.fn(),
  language: 'en',
}));
vi.mock('./ManagerUpdates', () => ({ useManagerUpdates: () => mocks.updates }));
vi.mock('@/hooks/useHeaderRefresh', () => ({ useHeaderRefresh: vi.fn() }));
vi.mock('@/utils/clipboard', () => ({ copyToClipboard: mocks.copy }));
vi.mock('react-i18next', () => ({
  useTranslation: () => ({
    t: (key: string, values?: Record<string, unknown>) =>
      values?.version ? key + ':' + values.version : key,
    i18n: { language: mocks.language },
  }),
}));
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let renderer: ReactTestRenderer | undefined;
const release = (version = 'v1.12.11'): ReleaseInfo => ({
  schema_version: 1,
  release: { version, stage: 'stable', source_commit: 'a'.repeat(40) },
  content: { summary: { en: 'A concise release summary.', zh: '更新摘要。' }, notes: {} },
  update: {
    breaking: false,
    migration_required: false,
    minimum_direct_upgrade_version: null,
    upgrade_guide_url:
      'https://github.com/seakee/CPA-Manager-Plus/blob/' + version + '/docs/update-check.md',
  },
  distribution: {
    docker: { image: 'seakee/cpa-manager-plus', version_tag: version },
    native: { assets: ['cpa-manager-plus_' + version + '_linux_amd64.tar.gz'] },
  },
  compatibility: { minimum_cpa_version: null },
});
beforeEach(() => {
  mocks.updates.status = {
    current_version: 'v1.12.10',
    source_commit: 'b'.repeat(40),
    state: 'update_available',
    channel: 'stable',
    channel_preference: 'auto',
    automatic: true,
    stale: false,
    last_success_at: '2026-09-08T08:00:00Z',
    upgrade_action: 'direct',
    target: release(),
  };
  mocks.updates.available = true;
  mocks.updates.error = false;
  mocks.updates.busy = false;
  mocks.copy.mockResolvedValue(true);
  mocks.language = 'en';
});
afterEach(async () => {
  if (renderer) await act(async () => renderer?.unmount());
  renderer = undefined;
  vi.clearAllMocks();
});
const text = (node: ReactTestInstance): string =>
  node.children.map((child) => (typeof child === 'string' ? child : text(child))).join('');
const button = (key: string) =>
  renderer!.root.find((node) => node.type === 'button' && text(node).includes(key));
const steps = () => renderer!.root.findByProps({ id: 'manager-upgrade-steps' });
async function renderPage() {
  await act(async () => {
    const page = (
      <MemoryRouter initialEntries={['/system/updates']}>
        <ManagerUpdatePage />
      </MemoryRouter>
    );
    if (renderer) renderer.update(page);
    else renderer = create(page);
  });
}

describe('ManagerUpdatePage', () => {
  it('keeps instructions and settings collapsed until requested, then supports both deployment methods', async () => {
    await renderPage();
    expect(steps().props.hidden).toBe(true);
    expect(renderer!.root.findByType('details').props.open).toBeUndefined();
    const heading = renderer!.root.find(
      (node) => node.type === 'h2' && text(node).includes('v1.12.11')
    );
    expect(text(heading)).toContain('v1.12.11');
    expect(text(renderer!.root)).toContain('v2_migration_notice.card_title');
    await act(async () => {
      button('manager_updates.show_steps').props.onClick();
    });
    expect(steps().props.hidden).toBe(false);
    expect(text(renderer!.root.findByType('code'))).toBe('seakee/cpa-manager-plus:v1.12.11');
    await act(async () => {
      renderer!.root.findByProps({ id: 'manager-deployment-native' }).props.onClick({});
    });
    expect(renderer!.root.findAllByType('code')).toHaveLength(0);
    const download = renderer!.root.find(
      (node) => node.type === 'a' && text(node).includes('manager_updates.native_download')
    );
    expect(download.props.href).toBe(
      'https://github.com/seakee/CPA-Manager-Plus/releases/tag/v1.12.11'
    );
    expect(renderer!.root.findByProps({ role: 'tabpanel' }).props['aria-labelledby']).toBe(
      'manager-deployment-native'
    );
  });

  it.each([true, false])(
    'copies the exact image and reports clipboard success=%s',
    async (success) => {
      mocks.copy.mockResolvedValue(success);
      await renderPage();
      await act(async () => {
        button('manager_updates.show_steps').props.onClick();
      });
      await act(async () => {
        button('manager_updates.copy_image').props.onClick();
      });
      expect(mocks.copy).toHaveBeenCalledWith('seakee/cpa-manager-plus:v1.12.11');
      expect(text(renderer!.root.findByProps({ role: 'status' }))).toBe(
        success ? 'manager_updates.copied' : 'manager_updates.copy_failed'
      );
    }
  );

  it.each(['server_action', 'migration', 'breaking'] as const)(
    'keeps migration guidance visible and withholds direct deployment steps for %s',
    async (reason) => {
      const status = mocks.updates.status!;
      if (reason === 'server_action') status.upgrade_action = 'migration_guide';
      if (reason === 'migration') status.target!.update.migration_required = true;
      if (reason === 'breaking') status.target!.update.breaking = true;
      status.target!.compatibility.minimum_cpa_version = 'v7.2.0';
      await renderPage();
      expect(text(renderer!.root.findByProps({ role: 'note' }))).toContain(
        'manager_updates.migration'
      );
      expect(text(renderer!.root.findByProps({ role: 'note' }))).toContain('v7.2.0');
      expect(renderer!.root.findAllByType('code')).toHaveLength(0);
      expect(renderer!.root.findAllByProps({ id: 'manager-upgrade-steps' })).toHaveLength(0);
      const guide = renderer!.root.find(
        (node) => node.type === 'a' && text(node).includes('manager_updates.migration_guide')
      );
      expect(guide.props.href).toBe(status.target!.update.upgrade_guide_url);
    }
  );

  it.each(['error', 'last_error', 'stale'] as const)(
    'does not show an up-to-date result when %s is present',
    async (failure) => {
      const status = mocks.updates.status!;
      status.state = 'up_to_date';
      if (failure === 'error') mocks.updates.error = true;
      if (failure === 'last_error') status.last_error = 'offline';
      if (failure === 'stale') status.stale = true;
      await renderPage();
      const content = text(renderer!.root);
      expect(content).not.toContain('manager_updates.up_to_date');
      expect(content).toContain(
        failure === 'stale' ? 'manager_updates.stale' : 'manager_updates.failed'
      );
    }
  );

  it('labels retained release details as cached after an unsuccessful check', async () => {
    mocks.updates.error = true;
    await renderPage();
    expect(text(renderer!.root)).toContain('manager_updates.cached_release');
    expect(text(renderer!.root)).not.toContain('manager_updates.new_release');
    expect(text(renderer!.root.findByProps({ role: 'status' }))).toBe('manager_updates.failed');
  });

  it('checks manually and changes channel through the shared provider', async () => {
    await renderPage();
    await act(async () => {
      button('manager_updates.check_now').props.onClick();
    });
    expect(mocks.updates.check).toHaveBeenCalledTimes(1);
    await act(async () => {
      renderer!.root.findByType(Select).props.onChange('beta');
    });
    expect(mocks.updates.setChannel).toHaveBeenCalledWith('beta');
    mocks.updates.busy = true;
    await renderPage();
    expect(button('manager_updates.check_now').props.disabled).toBe(true);
    expect(renderer!.root.findByType(Select).props.disabled).toBe(true);
  });

  it('resets open instructions when the channel target changes', async () => {
    await renderPage();
    await act(async () => {
      button('manager_updates.show_steps').props.onClick();
    });
    expect(steps().props.hidden).toBe(false);
    mocks.updates.status = { ...mocks.updates.status!, target: release('v1.12.12') };
    await renderPage();
    expect(steps().props.hidden).toBe(true);
    expect(text(renderer!.root.findByType('code'))).toBe('seakee/cpa-manager-plus:v1.12.12');
  });

  it('offers a manual check without claiming a successful check for an unpopulated channel', async () => {
    mocks.updates.status = {
      ...mocks.updates.status!,
      state: 'never_checked',
      target: undefined,
      last_success_at: '0001-01-01T00:00:00Z',
    };
    await renderPage();
    expect(text(renderer!.root)).toContain('manager_updates.never_checked');
    expect(text(renderer!.root)).toContain('manager_updates.not_checked');
    expect(button('manager_updates.check_now').props.disabled).toBe(false);
  });

  it('withholds execution guidance and direct steps for stale direct release', async () => {
    mocks.updates.status = {
      ...mocks.updates.status!,
      state: 'update_available',
      stale: true,
      upgrade_action: 'direct',
      target: release('v1.12.11'),
    };
    await renderPage();
    const content = text(renderer!.root);
    expect(content).toContain('v1.12.11');
    expect(content).toContain('A concise release summary.');
    expect(content).toContain('manager_updates.stale');
    expect(content).toContain('manager_updates.release_notes');
    expect(content).not.toContain('manager_updates.show_steps');
    expect(content).not.toContain('manager_updates.copy_image');
    expect(renderer!.root.findAllByProps({ id: 'manager-upgrade-steps' })).toHaveLength(0);
  });

  it('withholds migration CTA and execution guidance for failed migration release', async () => {
    const target = release('v1.12.11');
    target.update.migration_required = true;
    mocks.updates.status = {
      ...mocks.updates.status!,
      state: 'update_available',
      last_error: 'fetch failed',
      upgrade_action: 'migration_guide',
      target,
    };
    await renderPage();
    const content = text(renderer!.root);
    expect(content).toContain('v1.12.11');
    expect(content).toContain('A concise release summary.');
    expect(content).toContain('manager_updates.failed');
    expect(content).toContain('manager_updates.release_notes');
    expect(content).not.toContain('manager_updates.migration_guide');
    expect(content).not.toContain('manager_updates.show_steps');
    expect(renderer!.root.findAllByProps({ id: 'manager-upgrade-steps' })).toHaveLength(0);
  });

  it('displays no_candidate message without release details or upgrade action', async () => {
    mocks.updates.status = {
      ...mocks.updates.status!,
      state: 'no_candidate',
      target: undefined,
      stale: false,
    };
    await renderPage();
    const content = text(renderer!.root);
    expect(content).toContain('manager_updates.no_candidate');
    expect(content).not.toContain('manager_updates.show_steps');
    expect(content).not.toContain('manager_updates.migration_guide');
    expect(content).not.toContain('manager_updates.release_notes');
    expect(button('manager_updates.check_now').props.disabled).toBe(false);
    expect(content).toContain('v1.12.10');
  });

  it('shows loading and then an unavailable state without actionable update controls', async () => {
    mocks.updates.status = null;
    await renderPage();
    expect(text(renderer!.root)).toContain('manager_updates.loading');
    mocks.updates.available = false;
    await renderPage();
    expect(text(renderer!.root)).toContain('manager_updates.unavailable');
    expect(button('manager_updates.check_now').props.disabled).toBe(true);
    expect(renderer!.root.findAllByType('details')).toHaveLength(0);
    expect(renderer!.root.findAllByType('code')).toHaveLength(0);
  });

  it('always renders the persistent v2 migration guidance card with locale-aware docs links', async () => {
    mocks.updates.available = false;
    mocks.updates.status = null;
    mocks.language = 'en';
    await renderPage();

    const linksEn = renderer!.root.findAllByType('a');
    const upgradeEn = linksEn.find((node) =>
      text(node).includes('v2_migration_notice.upgrade_guide_link')
    );
    const legacyEn = linksEn.find((node) =>
      text(node).includes('v2_migration_notice.legacy_docs_link')
    );
    expect(text(renderer!.root)).toContain('v2_migration_notice.card_title');
    expect(upgradeEn?.props.href).toBe(
      'https://cpamp-docs.seakee.dev/en/operations/update.html'
    );
    expect(upgradeEn?.props.target).toBe('_blank');
    expect(upgradeEn?.props.rel).toBe('noopener noreferrer');
    expect(legacyEn?.props.href).toBe('https://cpamp-docs.seakee.dev/v1/en/');
    expect(legacyEn?.props.target).toBe('_blank');
    expect(legacyEn?.props.rel).toBe('noopener noreferrer');

    mocks.language = 'zh-TW';
    await renderPage();

    const linksZh = renderer!.root.findAllByType('a');
    const upgradeZh = linksZh.find((node) =>
      text(node).includes('v2_migration_notice.upgrade_guide_link')
    );
    const legacyZh = linksZh.find((node) =>
      text(node).includes('v2_migration_notice.legacy_docs_link')
    );
    expect(upgradeZh?.props.href).toBe(
      'https://cpamp-docs.seakee.dev/operations/update.html'
    );
    expect(legacyZh?.props.href).toBe('https://cpamp-docs.seakee.dev/v1/');
  });

  it('renders dynamic v2 stable changelog summary, release notes link, and mute toggle', async () => {
    mocks.updates.available = true;
    mocks.language = 'zh-CN';
    mocks.updates.status = {
      ...mocks.updates.status!,
      state: 'up_to_date',
      v2_feed: {
        muted: false,
        state: 'available',
        stale: false,
        last_success_at: '2026-12-30T10:00:00Z',
        release: {
          version: 'v2.1.0',
          stage: 'stable',
          summary: {
            zh: 'v2.1.0 新增年度回顾与会话洞察。',
            en: 'v2.1.0 adds annual review and session insights.',
          },
          notes: {
            zh: 'https://github.com/cpamp-hq/cpamp/blob/v2.1.0/docs/release-notes/v2.1.0-zh.md',
            en: 'https://github.com/cpamp-hq/cpamp/blob/v2.1.0/docs/release-notes/v2.1.0-en.md',
          },
          upgrade_guide_url: 'https://cpamp-docs.seakee.dev/operations/update.html',
          minimum_cpa_version: 'v8.1.29',
        },
      },
    };
    await renderPage();

    const content = text(renderer!.root);
    expect(content).toContain('v2.1.0');
    expect(content).toContain('v2_migration_notice.card_title_version:v2.1.0');
    expect(content).toContain('v2.1.0 新增年度回顾与会话洞察。');
    expect(content).toContain('manager_updates.minimum_cpa:v8.1.29');
    expect(content).not.toContain('manager_updates.show_steps');
    expect(renderer!.root.findAllByProps({ id: 'manager-upgrade-steps' })).toHaveLength(0);

    const links = renderer!.root.findAllByType('a');
    const changelogLink = links.find((node) =>
      text(node).includes('v2_migration_notice.feed_release_notes_link:v2.1.0')
    );
    expect(changelogLink?.props.href).toBe(
      'https://github.com/cpamp-hq/cpamp/blob/v2.1.0/docs/release-notes/v2.1.0-zh.md'
    );
    expect(changelogLink?.props.target).toBe('_blank');
    expect(changelogLink?.props.rel).toBe('noopener noreferrer');

    const toggle = renderer!.root.findByType(ToggleSwitch);
    expect(toggle.props.checked).toBe(true);
    await act(async () => {
      toggle.props.onChange(false);
    });
    expect(mocks.updates.setV2Muted).toHaveBeenCalledWith(true);
  });

  it('falls back to valid v2 documentation links when feed URLs are invalid', async () => {
    mocks.language = 'zh-CN';
    const englishNotes =
      'https://github.com/cpamp-hq/cpamp/blob/v2.1.0/docs/release-notes/v2.1.0-en.md';
    const v2Release = {
      version: 'v2.1.0',
      stage: 'stable' as const,
      summary: { en: 'Changelog summary.' },
      notes: { zh: 'javascript:alert(1)', en: englishNotes },
      upgrade_guide_url: '//example.com/guide',
    };
    mocks.updates.status = {
      ...mocks.updates.status!,
      v2_feed: {
        muted: false,
        state: 'available',
        stale: false,
        last_success_at: '2026-12-30T10:00:00Z',
        release: v2Release,
      },
    };
    await renderPage();

    const links = renderer!.root.findAllByType('a');
    expect(
      links.find((node) => text(node).includes('v2_migration_notice.upgrade_guide_link'))?.props.href
    ).toBe('https://cpamp-docs.seakee.dev/operations/update.html');
    expect(
      links.find((node) => text(node).includes('v2_migration_notice.feed_release_notes_link'))?.props.href
    ).toBe(englishNotes);

    v2Release.notes.en = 'data:text/html,notes';
    await renderPage();
    expect(text(renderer!.root)).not.toContain('v2_migration_notice.feed_release_notes_link');
  });

  it('omits upgrade guide links with non-http(s) URLs in both direct and migration views', async () => {
    const jsGuideRelease = release('v1.12.11');
    jsGuideRelease.update.upgrade_guide_url = 'javascript:alert(1)';
    mocks.updates.status = {
      ...mocks.updates.status!,
      upgrade_action: 'direct',
      target: jsGuideRelease,
    };
    await renderPage();
    await act(async () => {
      button('manager_updates.show_steps').props.onClick();
    });
    expect(text(steps())).not.toContain('manager_updates.upgrade_guide');

    const migrationRelease = release('v1.12.11');
    migrationRelease.update.breaking = true;
    migrationRelease.update.migration_required = true;
    migrationRelease.update.upgrade_guide_url = 'javascript:alert(1)';
    mocks.updates.status = {
      ...mocks.updates.status!,
      upgrade_action: 'migration_guide',
      target: migrationRelease,
    };
    await renderPage();
    expect(text(renderer!.root)).not.toContain('manager_updates.migration_guide');
  });
});
