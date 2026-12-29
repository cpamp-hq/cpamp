import type { PluginListEntry, PluginMenu, PluginStoreEntry } from '@/types';
import { normalizeApiBase } from '@/utils/connection';

export const PLUGIN_RESOURCES_REFRESH_EVENT = 'plugin-resources-refresh';
export const PLUGIN_RESOURCES_SETTLE_REFRESH_DELAY_MS = 1600;

export const notifyPluginResourcesChanged = (options?: { delayMs?: number }) => {
  const dispatch = () => window.dispatchEvent(new Event(PLUGIN_RESOURCES_REFRESH_EVENT));
  const delayMs = options?.delayMs ?? 0;
  if (delayMs > 0) {
    window.setTimeout(dispatch, delayMs);
    return;
  }
  dispatch();
};

export const isPluginManagementNavVisible = ({
  supportsPlugin,
  pluginsEnabled,
}: {
  supportsPlugin: boolean;
  pluginsEnabled?: boolean | null;
}) => supportsPlugin && pluginsEnabled !== false;

export const isPluginResourceNavVisible = ({
  supportsPlugin,
  pluginsEnabled,
}: {
  supportsPlugin: boolean;
  pluginsEnabled?: boolean | null;
}) => supportsPlugin && pluginsEnabled === true;

export interface PluginResourceEntry {
  pluginID: string;
  pluginTitle: string;
  pluginLogo: string;
  menuIndex: number;
  menu: PluginMenu;
  label: string;
  description: string;
  route: string;
}

export const getPluginTitle = (plugin: PluginListEntry) =>
  plugin.metadata?.name.trim() || plugin.id;

export const buildPluginResourceRoute = (pluginID: string, menuIndex: number) =>
  `/plugin-pages/${encodeURIComponent(pluginID)}/${menuIndex}`;

export const resolvePluginAssetURL = (value: string, apiBase: string) => {
  const trimmed = value.trim();
  if (!trimmed) return '';
  if (/^(https?:|data:|blob:)/i.test(trimmed)) return trimmed;
  if (!trimmed.startsWith('/')) return trimmed;
  const base = normalizeApiBase(apiBase);
  return base ? `${base}${trimmed}` : trimmed;
};

export const buildRepositoryURL = (repository: string) => {
  const trimmed = repository.trim();
  if (!trimmed) return '';
  if (/^https?:\/\//i.test(trimmed)) return trimmed;
  return `https://github.com/${trimmed.replace(/^\/+/, '')}`;
};

export const OFFICIAL_PLUGIN_REPO_PREFIX = 'https://github.com/router-for-me/';
export const DEFAULT_PLUGIN_STORE_SOURCE_ID = 'official';
export const DEFAULT_PLUGIN_STORE_SOURCE_URL =
  'https://raw.githubusercontent.com/router-for-me/CLIProxyAPI-Plugins-Store/main/registry.json';
export const DEFAULT_PLUGIN_STORE_SOURCE_URLS: readonly string[] = [
  DEFAULT_PLUGIN_STORE_SOURCE_URL,
];

export const normalizePluginStoreSourceURL = (url: unknown): string => {
  if (typeof url !== 'string') return '';
  const trimmed = url.trim();
  if (!trimmed) return '';
  if (
    /\s/.test(trimmed) ||
    trimmed.includes('\\') ||
    trimmed.includes('?') ||
    trimmed.includes('#') ||
    trimmed.includes('%') ||
    trimmed.includes('..') ||
    trimmed.includes('/./') ||
    trimmed.endsWith('/')
  ) {
    return '';
  }
  const authorityMatch = /^https:\/\/([^/?#@:\\]+)(\/.*)$/i.exec(trimmed);
  if (!authorityMatch) return '';
  const rawPath = authorityMatch[2];
  let parsed: URL;
  try {
    parsed = new URL(trimmed);
  } catch {
    return '';
  }
  if (
    parsed.protocol !== 'https:' ||
    parsed.port !== '' ||
    parsed.username !== '' ||
    parsed.password !== '' ||
    parsed.search !== '' ||
    parsed.hash !== ''
  ) {
    return '';
  }
  if (parsed.pathname !== rawPath) return '';
  return `https://${parsed.hostname.toLowerCase()}${parsed.pathname}`;
};

export const getPluginRepositorySlug = (repository: string): string => {
  const trimmed = repository.trim();
  if (!trimmed) return '';
  const withoutHost = /^https?:\/\/[^/]+\/(.+)$/i.exec(trimmed)?.[1] ?? trimmed;
  const segments = withoutHost.split('/');
  const owner = (segments[0] ?? '').trim();
  if (!owner) return '';
  if (segments.length === 1) return owner;
  const repo = (segments[1] ?? '').trim().replace(/\.git$/i, '').trim();
  if (!repo) return '';
  return `${owner}/${repo}`;
};

const GITHUB_OWNER_PATTERN = /^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$/;
const GITHUB_REPO_PATTERN = /^[A-Za-z0-9._-]{1,100}$/;
const STRICT_GITHUB_REPOSITORY_PREFIX = 'https://github.com/';

export const isValidGitHubRepositoryOwnerAndRepo = (owner: string, repo: string): boolean =>
  GITHUB_OWNER_PATTERN.test(owner) &&
  GITHUB_REPO_PATTERN.test(repo) &&
  repo !== '.' &&
  repo !== '..' &&
  !repo.includes('..');

const isStrictGitHubRepository = (repository: string, owner: string): boolean => {
  if (typeof repository !== 'string') return false;
  const trimmed = repository.trim();
  if (
    !trimmed ||
    trimmed.includes('\\') ||
    trimmed.includes('..') ||
    trimmed.includes('?') ||
    trimmed.includes('#') ||
    trimmed.includes('%') ||
    trimmed.toLowerCase().indexOf(STRICT_GITHUB_REPOSITORY_PREFIX) !== 0
  ) {
    return false;
  }
  const rawPath = trimmed.slice(STRICT_GITHUB_REPOSITORY_PREFIX.length);
  const path = rawPath.endsWith('/') ? rawPath.slice(0, -1) : rawPath;
  if (!path || path.startsWith('/') || path.endsWith('/')) {
    return false;
  }
  const segments = path.split('/');
  if (segments.length !== 2 || !segments[0] || !segments[1]) {
    return false;
  }
  const [rawOwner, rawRepo] = segments;
  if (!GITHUB_OWNER_PATTERN.test(rawOwner)) {
    return false;
  }
  if (rawOwner.toLowerCase() !== owner) {
    return false;
  }
  if (
    rawRepo.toLowerCase().endsWith('.git') ||
    !isValidGitHubRepositoryOwnerAndRepo(rawOwner, rawRepo)
  ) {
    return false;
  }
  return true;
};

export const isOfficialRepository = (repository: string): boolean => {
  if (typeof repository !== 'string') return false;
  const trimmed = repository.trim();
  if (!trimmed) return false;
  if (!/^https?:\/\//i.test(trimmed)) {
    if (
      /\s/.test(trimmed) ||
      trimmed.includes('\\') ||
      trimmed.includes('?') ||
      trimmed.includes('#') ||
      trimmed.includes('%') ||
      trimmed.includes('..') ||
      trimmed.startsWith('/') ||
      trimmed.endsWith('/')
    ) {
      return false;
    }
    const segments = trimmed.split('/');
    if (segments.length !== 2) return false;
    const [rawOwner, rawRepo] = segments;
    if (!rawOwner || !rawRepo) return false;
    if (rawOwner.toLowerCase() !== 'router-for-me') return false;
    if (
      rawRepo === '.' ||
      rawRepo === '..' ||
      rawRepo.toLowerCase().endsWith('.git') ||
      !GITHUB_REPO_PATTERN.test(rawRepo)
    ) {
      return false;
    }
    return true;
  }
  return isStrictGitHubRepository(trimmed, 'router-for-me');
};

export const isDefaultPluginStoreSource = (
  entry: Pick<PluginStoreEntry, 'sourceId' | 'sourceName'> &
    Partial<Pick<PluginStoreEntry, 'sourceUrl'>>
): boolean => {
  if ((entry.sourceId ?? '').trim().toLowerCase() !== DEFAULT_PLUGIN_STORE_SOURCE_ID) {
    return false;
  }
  if (entry.sourceUrl === undefined || entry.sourceUrl === null) {
    return true;
  }
  if (typeof entry.sourceUrl !== 'string') {
    return false;
  }
  const rawSourceUrl = entry.sourceUrl.trim();
  if (!rawSourceUrl) {
    return true;
  }
  const normalized = normalizePluginStoreSourceURL(rawSourceUrl);
  return Boolean(normalized) && DEFAULT_PLUGIN_STORE_SOURCE_URLS.includes(normalized);
};

export const isOfficialPlugin = (entry: PluginStoreEntry): boolean =>
  isDefaultPluginStoreSource(entry) && isOfficialRepository(entry.repository);

export const getPluginConfirmToken = (entry: PluginStoreEntry): string =>
  getPluginRepositorySlug(entry.repository) || entry.id;

export const collectPluginResourceEntries = (
  plugins: PluginListEntry[]
): PluginResourceEntry[] =>
  plugins.flatMap((plugin) => {
    if (!plugin.effectiveEnabled) return [];

    const pluginTitle = getPluginTitle(plugin);
    const pluginLogo = plugin.logo || plugin.metadata?.logo || '';

    return plugin.menus
      .map((menu, menuIndex): PluginResourceEntry | null => {
        const path = menu.path.trim();
        if (!path) return null;

        const menuLabel = menu.menu.trim();
        return {
          pluginID: plugin.id,
          pluginTitle,
          pluginLogo,
          menuIndex,
          menu: { ...menu, path },
          label: menuLabel || pluginTitle,
          description: menu.description.trim() || pluginTitle,
          route: buildPluginResourceRoute(plugin.id, menuIndex),
        };
      })
      .filter((entry): entry is PluginResourceEntry => Boolean(entry));
  });
