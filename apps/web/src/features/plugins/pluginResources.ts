import type { PluginListEntry, PluginMenu, PluginStoreEntry } from '@/types';
import { decodePlainHtmlEntities } from '@/utils/plainHtmlEntities';
import {
  getPluginTitle,
  isOwnedPluginDocumentPath,
  isSupportedPluginResourcePath,
  PLUGIN_RESOURCE_PATH_PREFIX,
  resolvePluginAssetURL,
} from '@/utils/pluginAssets';

export {
  getPluginTitle,
  isSupportedPluginResourcePath,
  PLUGIN_RESOURCE_PATH_PREFIX,
  resolvePluginAssetURL,
};

export const PLUGIN_RESOURCES_REFRESH_EVENT = 'plugin-resources-refresh';
export const PLUGIN_RESOURCES_SETTLE_REFRESH_DELAY_MS = 1600;

let pendingDelayedNotifyTimer: ReturnType<typeof setTimeout> | null = null;

export const notifyPluginResourcesChanged = (options?: { delayMs?: number }) => {
  const dispatch = () => window.dispatchEvent(new Event(PLUGIN_RESOURCES_REFRESH_EVENT));
  const delayMs = options?.delayMs ?? 0;
  if (delayMs > 0) {
    if (pendingDelayedNotifyTimer !== null) {
      globalThis.clearTimeout(pendingDelayedNotifyTimer);
    }
    pendingDelayedNotifyTimer = globalThis.setTimeout(() => {
      pendingDelayedNotifyTimer = null;
      dispatch();
    }, delayMs);
    return;
  }
  dispatch();
};

// Plugin management stays reachable whenever the deployment can serve plugins,
// including while the global switch is off. That page is where the switch lives,
// and its disabled state renders an explicit "the global switch is off" notice,
// so hiding the entry would leave an administrator with no way back on besides
// editing config by hand. Only the plugin's own menus depend on the switch.
export const isPluginManagementNavVisible = ({
  supportsPlugin,
}: {
  supportsPlugin: boolean;
}) => supportsPlugin;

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

export const buildPluginResourceRoute = (pluginID: string, menuIndex: number) =>
  `/plugin-pages/${encodeURIComponent(pluginID)}/${menuIndex}`;

export const buildRepositoryURL = (repository: string) => {
  const trimmed = repository.trim();
  if (!trimmed) return '';
  if (/^https?:\/\//i.test(trimmed)) return trimmed;
  return `https://github.com/${trimmed.replace(/^\/+/, '')}`;
};

export const OFFICIAL_PLUGIN_REPO_PREFIX = 'https://github.com/router-for-me/';
export const DEFAULT_PLUGIN_STORE_SOURCE_ID = 'official';
const DEFAULT_PLUGIN_STORE_SOURCE_NAME = 'official';

export const getPluginRepositorySlug = (repository: string): string => {
  const trimmed = repository.trim();
  if (!trimmed) return '';
  const withoutHost = /^https?:\/\/[^/]+\/(.+)$/i.exec(trimmed)?.[1] ?? trimmed;
  const [owner = '', repo = ''] = withoutHost.replace(/^\/+/, '').split('/');
  if (!owner) return '';
  return repo ? `${owner}/${repo.replace(/\.git$/i, '')}` : owner;
};

const OFFICIAL_REPO_NAME_PATTERN = /^[A-Za-z0-9._-]+$/;

export const isOfficialRepository = (repository: string): boolean => {
  if (typeof repository !== 'string') return false;
  const trimmed = repository.trim();
  if (!trimmed || trimmed.includes('..') || trimmed.includes('\\') || /\s/.test(trimmed)) {
    return false;
  }
  if (/^[a-z][a-z0-9+.-]*:/i.test(trimmed) && !/^https:\/\//i.test(trimmed)) {
    return false;
  }
  const candidate = buildRepositoryURL(trimmed);
  if (!candidate || candidate.includes('..') || candidate.includes('\\')) {
    return false;
  }
  // Inspect raw path segments before URL normalization collapses `.` or `..`.
  const rawMatch = /^https:\/\/([^/?#]+)(\/[^?#]*)?([?#].*)?$/i.exec(candidate);
  if (!rawMatch || rawMatch[3]) {
    return false;
  }
  const rawPath = rawMatch[2] ?? '';
  if (!rawPath || rawPath.includes('//')) {
    return false;
  }
  const rawSegments = rawPath.split('/').filter((segment) => segment.length > 0);
  if (
    rawSegments.length !== 2 ||
    rawSegments.some((segment) => segment === '.' || segment === '..')
  ) {
    return false;
  }

  let parsed: URL;
  try {
    parsed = new URL(candidate);
  } catch {
    return false;
  }
  if (
    parsed.protocol !== 'https:' ||
    parsed.hostname.toLowerCase() !== 'github.com' ||
    parsed.port !== '' ||
    parsed.username !== '' ||
    parsed.password !== '' ||
    parsed.search !== '' ||
    parsed.hash !== ''
  ) {
    return false;
  }

  const parsedSegments = parsed.pathname.split('/').filter((segment) => segment.length > 0);
  if (parsedSegments.length !== 2) {
    return false;
  }
  const [owner, rawRepo] = parsedSegments;
  if (owner.toLowerCase() !== 'router-for-me') {
    return false;
  }
  const repoName = rawRepo.replace(/\.git$/i, '');
  if (
    !repoName ||
    repoName === '.' ||
    repoName === '..' ||
    repoName.includes('..') ||
    !OFFICIAL_REPO_NAME_PATTERN.test(repoName)
  ) {
    return false;
  }
  return true;
};

export const isOfficialPlugin = (entry: PluginStoreEntry): boolean =>
  entry.sourceId.trim().toLowerCase() === DEFAULT_PLUGIN_STORE_SOURCE_ID &&
  isOfficialRepository(entry.repository);

export const isDefaultPluginStoreSource = (
  entry: Pick<PluginStoreEntry, 'sourceId' | 'sourceName'>
): boolean =>
  (entry.sourceId ?? '').trim().toLowerCase() === DEFAULT_PLUGIN_STORE_SOURCE_ID ||
  (entry.sourceName ?? '').trim().toLowerCase() === DEFAULT_PLUGIN_STORE_SOURCE_NAME;

export const getPluginConfirmToken = (entry: PluginStoreEntry): string =>
  getPluginRepositorySlug(entry.repository) || entry.id;

export const collectPluginResourceEntries = (
  plugins: PluginListEntry[]
): PluginResourceEntry[] =>
  plugins.flatMap((plugin) => {
    if (!plugin.effectiveEnabled || plugin.fused === true) return [];

    const pluginTitle = decodePlainHtmlEntities(getPluginTitle(plugin)).trim() || plugin.id;
    const pluginLogo = plugin.logo || plugin.metadata?.logo || '';

    return plugin.menus
      .map((menu, menuIndex): PluginResourceEntry | null => {
        const path = menu.path.trim();
        if (!isOwnedPluginDocumentPath(plugin.id, path)) return null;

        const menuLabel = decodePlainHtmlEntities(menu.menu).trim();
        const menuDescription = decodePlainHtmlEntities(menu.description).trim();
        return {
          pluginID: plugin.id,
          pluginTitle,
          pluginLogo,
          menuIndex,
          menu: { ...menu, path },
          label: menuLabel || pluginTitle,
          description: menuDescription || pluginTitle,
          route: buildPluginResourceRoute(plugin.id, menuIndex),
        };
      })
      .filter((entry): entry is PluginResourceEntry => Boolean(entry));
  });
