import { describe, expect, it } from 'vitest';
import type { PluginListEntry, PluginStoreEntry } from '@/types';
import {
  collectPluginResourceEntries,
  DEFAULT_PLUGIN_STORE_SOURCE_URL,
  getPluginConfirmToken,
  getPluginRepositorySlug,
  isDefaultPluginStoreSource,
  isOfficialPlugin,
  isOfficialRepository,
  isPluginManagementNavVisible,
  isPluginResourceNavVisible,
} from './pluginResources';

const createPlugin = (patch: Partial<PluginListEntry> = {}): PluginListEntry => ({
  id: 'demo-plugin',
  path: 'plugins/demo-plugin.so',
  configured: true,
  registered: true,
  enabled: true,
  effectiveEnabled: true,
  supportsOAuth: false,
  logo: '',
  configFields: [],
  menus: [
    {
      path: '/v0/resource/plugins/demo-plugin/page',
      menu: 'Demo Plugin',
      description: 'Demo plugin page',
    },
  ],
  metadata: {
    name: 'Demo Plugin',
    version: '1.0.0',
    author: 'router-for-me',
    githubRepository: 'router-for-me/demo-plugin',
    logo: '',
    configFields: [],
  },
  ...patch,
});

const createStoreEntry = (patch: Partial<PluginStoreEntry> = {}): PluginStoreEntry => ({
  storeId: 'official/demo-plugin',
  sourceId: 'official',
  sourceName: 'official',
  sourceUrl: DEFAULT_PLUGIN_STORE_SOURCE_URL,
  id: 'demo-plugin',
  name: 'Demo Plugin',
  description: '',
  author: '',
  version: '1.0.0',
  repository: 'router-for-me/demo-plugin',
  installType: '',
  authRequired: false,
  authConfigured: false,
  platforms: [],
  logo: '',
  homepage: '',
  license: '',
  tags: [],
  installed: false,
  installedVersion: '',
  path: '',
  configured: false,
  registered: false,
  enabled: false,
  effectiveEnabled: false,
  updateAvailable: false,
  ...patch,
});

describe('plugin resource helpers', () => {
  it('hides the plugin management nav when plugins are explicitly disabled', () => {
    expect(
      isPluginManagementNavVisible({ supportsPlugin: true, pluginsEnabled: true })
    ).toBe(true);
    expect(
      isPluginManagementNavVisible({ supportsPlugin: true, pluginsEnabled: false })
    ).toBe(false);
    expect(isPluginManagementNavVisible({ supportsPlugin: true })).toBe(true);
    expect(
      isPluginManagementNavVisible({ supportsPlugin: false, pluginsEnabled: true })
    ).toBe(false);
  });

  it('shows plugin resource nav only when supported and globally enabled', () => {
    expect(
      isPluginResourceNavVisible({ supportsPlugin: true, pluginsEnabled: true })
    ).toBe(true);
    expect(
      isPluginResourceNavVisible({ supportsPlugin: true, pluginsEnabled: false })
    ).toBe(false);
    expect(isPluginResourceNavVisible({ supportsPlugin: true })).toBe(false);
    expect(
      isPluginResourceNavVisible({ supportsPlugin: false, pluginsEnabled: true })
    ).toBe(false);
  });

  it('collects only effective plugin menus with resource paths', () => {
    const entries = collectPluginResourceEntries([
      createPlugin(),
      createPlugin({
        id: 'inactive-plugin',
        effectiveEnabled: false,
        menus: [
          {
            path: '/v0/resource/plugins/inactive/page',
            menu: 'Inactive',
            description: '',
          },
        ],
      }),
      createPlugin({
        id: 'empty-menu-plugin',
        menus: [
          {
            path: '',
            menu: 'Empty Menu',
            description: '',
          },
        ],
      }),
    ]);

    expect(entries).toHaveLength(1);
    expect(entries[0]).toMatchObject({
      pluginID: 'demo-plugin',
      pluginTitle: 'Demo Plugin',
      label: 'Demo Plugin',
      route: '/plugin-pages/demo-plugin/0',
    });
  });

  it('normalizes repository slugs for plugin install confirmation and rejects whitespace-only segments', () => {
    expect(getPluginRepositorySlug('router-for-me/demo.git')).toBe('router-for-me/demo');
    expect(getPluginRepositorySlug('https://github.com/owner/repo.git')).toBe('owner/repo');
    expect(getPluginRepositorySlug('  owner / repo.git  ')).toBe('owner/repo');
    expect(getPluginRepositorySlug('   /repo')).toBe('');
    expect(getPluginRepositorySlug('owner/   ')).toBe('');
    expect(getPluginRepositorySlug('   /   ')).toBe('');
    expect(getPluginRepositorySlug('https://github.com/ /repo')).toBe('');
    expect(getPluginRepositorySlug('https://github.com/owner/   ')).toBe('');
    expect(getPluginRepositorySlug('owner/.git')).toBe('');
    expect(getPluginConfirmToken(createStoreEntry({ repository: '' }))).toBe('demo-plugin');
    expect(getPluginConfirmToken(createStoreEntry({ repository: 'owner/   ' }))).toBe('demo-plugin');
  });

  it('detects only official router-for-me GitHub repositories as first-party', () => {
    expect(isOfficialRepository('router-for-me/demo')).toBe(true);
    expect(isOfficialRepository('https://github.com/router-for-me/demo')).toBe(true);
    expect(isOfficialRepository('https://github.com/router-for-me/demo/')).toBe(true);
    expect(isOfficialRepository('https://github.com/router-for-me/demo//')).toBe(false);
    expect(isOfficialRepository('https://github.com/router-for-me/demo/tree/main')).toBe(false);
    expect(isOfficialRepository('https://github.com/router-for-me/demo/tree/main/')).toBe(false);
    expect(isOfficialRepository('https://github.com.evil.test/router-for-me/demo')).toBe(false);
    expect(isOfficialRepository('https://github.com/router-for-me/../other')).toBe(false);
    expect(isOfficialRepository('https://github.com/router-for-me/demo?tab=1')).toBe(false);
    expect(isOfficialRepository('https://github.com/router-for-me/demo#readme')).toBe(false);
    expect(isOfficialRepository('other/demo')).toBe(false);
    expect(isOfficialPlugin(createStoreEntry())).toBe(true);
    expect(
      isOfficialPlugin(createStoreEntry({ repository: 'https://github.com/router-for-me/demo/' }))
    ).toBe(true);
    expect(isOfficialPlugin(createStoreEntry({ sourceId: 'third-party' }))).toBe(false);
    expect(isOfficialPlugin(createStoreEntry({ repository: 'other/demo' }))).toBe(false);
    expect(
      isOfficialPlugin(
        createStoreEntry({
          sourceId: 'official',
          sourceName: 'official',
          sourceUrl: 'https://example.test/registry.json',
        })
      )
    ).toBe(false);
  });

  it('recognizes the default plugin store source only with sourceId official and empty or canonical URL', () => {
    expect(isDefaultPluginStoreSource(createStoreEntry({ sourceId: 'official', sourceUrl: '' }))).toBe(
      true
    );
    expect(
      isDefaultPluginStoreSource(
        createStoreEntry({ sourceId: 'official', sourceUrl: DEFAULT_PLUGIN_STORE_SOURCE_URL })
      )
    ).toBe(true);
    expect(
      isDefaultPluginStoreSource(
        createStoreEntry({
          sourceId: 'official',
          sourceUrl:
            'https://RAW.githubusercontent.com/router-for-me/CLIProxyAPI-Plugins-Store/main/registry.json',
        })
      )
    ).toBe(true);
    expect(
      isDefaultPluginStoreSource(
        createStoreEntry({ sourceId: '', sourceName: 'Official', sourceUrl: '' })
      )
    ).toBe(false);
    expect(
      isDefaultPluginStoreSource(
        createStoreEntry({
          sourceId: 'custom',
          sourceName: 'official',
          sourceUrl: DEFAULT_PLUGIN_STORE_SOURCE_URL,
        })
      )
    ).toBe(false);
    expect(
      isDefaultPluginStoreSource(
        createStoreEntry({
          sourceId: 'official',
          sourceName: 'official',
          sourceUrl: 'https://example.test/registry.json',
        })
      )
    ).toBe(false);
    expect(
      isDefaultPluginStoreSource(
        createStoreEntry({
          sourceId: 'official',
          sourceName: 'official',
          sourceUrl: `${DEFAULT_PLUGIN_STORE_SOURCE_URL}?ref=1`,
        })
      )
    ).toBe(false);
    expect(
      isDefaultPluginStoreSource(createStoreEntry({ sourceId: 'custom', sourceName: 'Custom' }))
    ).toBe(false);
  });
});
