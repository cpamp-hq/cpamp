import type { PluginStoreEntry } from '@/types';
import {
  classifyPluginStoreOrigin,
  isCpampPluginStoreSource,
  isDefaultPluginStoreSource,
  type PluginStoreOriginTrust,
} from './pluginResources';

/**
 * Store shelves, in fixed display order.
 *  1. `cpamp-official`    — CPAMP Plugins Store entries published under cpamp-hq.
 *  2. `cpa-official`      — CLIProxyAPI default store (router-for-me or any other repo).
 *  3. `cpamp-community`   — CPAMP Plugins Store entries from third-party repositories.
 *  4. `custom`            — everything from another configured source.
 */
export type StoreShelf = 'cpamp-official' | 'cpa-official' | 'cpamp-community' | 'custom';

export const STORE_SHELF_ORDER: readonly StoreShelf[] = [
  'cpamp-official',
  'cpa-official',
  'cpamp-community',
  'custom',
];

export type StoreAdaptationFilter = 'all' | 'adapted' | 'native';

export type StoreSourceFilter = 'all' | 'cpamp' | 'official' | 'custom';

export interface StorePluginFilterOptions {
  query?: string;
  statusFilter?: 'all' | 'installed' | 'notInstalled' | 'updates';
  sourceFilter?: StoreSourceFilter;
  adaptationFilter?: StoreAdaptationFilter;
}

export interface StoreShelfGroup {
  shelf: StoreShelf;
  plugins: PluginStoreEntry[];
}

const SHELF_BY_TRUST: Record<PluginStoreOriginTrust, StoreShelf> = {
  cpamp: 'cpamp-official',
  official: 'cpa-official',
  'official-source': 'cpa-official',
  'cpamp-community': 'cpamp-community',
  'third-party': 'custom',
};

export const getStorePluginShelf = (entry: PluginStoreEntry): StoreShelf =>
  SHELF_BY_TRUST[classifyPluginStoreOrigin(entry)];

export const sortStorePluginsByShelf = (entries: readonly PluginStoreEntry[]): PluginStoreEntry[] => {
  const rank = (entry: PluginStoreEntry) => STORE_SHELF_ORDER.indexOf(getStorePluginShelf(entry));
  return [...entries]
    .map((entry, index) => ({ entry, index }))
    .sort((left, right) => {
      const byShelf = rank(left.entry) - rank(right.entry);
      return byShelf !== 0 ? byShelf : left.index - right.index;
    })
    .map(({ entry }) => entry);
};

export const groupStorePluginsByShelf = (
  entries: readonly PluginStoreEntry[]
): StoreShelfGroup[] =>
  STORE_SHELF_ORDER.map((shelf) => ({
    shelf,
    plugins: entries.filter((entry) => getStorePluginShelf(entry) === shelf),
  })).filter((group) => group.plugins.length > 0);

export const countStoreShelves = (entries: readonly PluginStoreEntry[]): number =>
  STORE_SHELF_ORDER.filter((shelf) => entries.some((entry) => getStorePluginShelf(entry) === shelf))
    .length;

export const matchesStoreSourceFilter = (
  entry: PluginStoreEntry,
  sourceFilter: StoreSourceFilter
): boolean => {
  switch (sourceFilter) {
    case 'all':
      return true;
    case 'cpamp':
      return isCpampPluginStoreSource(entry) || classifyPluginStoreOrigin(entry) === 'cpamp';
    case 'official':
      return (
        !isCpampPluginStoreSource(entry) && isDefaultPluginStoreSource(entry)
      );
    case 'custom':
      return (
        !isCpampPluginStoreSource(entry) && !isDefaultPluginStoreSource(entry)
      );
    default:
      return true;
  }
};

export const matchesStoreAdaptationFilter = (entry: PluginStoreEntry, filter: StoreAdaptationFilter): boolean => {
  switch (filter) {
    case 'all':
      return true;
    case 'adapted':
      return entry.cpampAdaptation?.tier === 'native' || entry.cpampAdaptation?.tier === 'compatible';
    case 'native':
      return entry.cpampAdaptation?.tier === 'native';
    default:
      return true;
  }
};

export const matchesStoreStatusFilter = (
  entry: PluginStoreEntry,
  statusFilter: StorePluginFilterOptions['statusFilter']
): boolean => {
  switch (statusFilter) {
    case 'installed':
      return entry.installed;
    case 'notInstalled':
      return !entry.installed;
    case 'updates':
      return entry.installed && entry.updateAvailable;
    default:
      return true;
  }
};

export const matchesStoreQuery = (entry: PluginStoreEntry, query: string): boolean => {
  const needle = query.trim().toLowerCase();
  if (!needle) return true;
  const haystack = [
    entry.id,
    entry.name,
    entry.description,
    entry.author,
    entry.repository,
    entry.license,
    entry.sourceId,
    entry.sourceName,
    entry.sourceUrl,
    ...entry.tags,
  ]
    .filter(Boolean)
    .join(' ')
    .toLowerCase();
  return haystack.includes(needle);
};

export const filterStorePlugins = (
  entries: readonly PluginStoreEntry[],
  options: StorePluginFilterOptions = {}
): PluginStoreEntry[] => {
  const {
    query = '',
    statusFilter = 'all',
    sourceFilter = 'all',
    adaptationFilter = 'all',
  } = options;
  return entries.filter(
    (entry) =>
      matchesStoreStatusFilter(entry, statusFilter) &&
      matchesStoreSourceFilter(entry, sourceFilter) &&
      matchesStoreAdaptationFilter(entry, adaptationFilter) &&
      matchesStoreQuery(entry, query)
  );
};

/**
 * Maps the authoritative CPAMP adaptation capability identifiers to compact
 * display chips. Unknown identifiers are dropped so a registry cannot inject
 * arbitrary text into the card.
 */
export const CPAMP_NATIVE_CAPABILITY_CHIPS: readonly string[] = [
  'native-kit',
  'host-bridge-v1',
  'drawer-tabs',
  'oauth-grid',
] as const;
