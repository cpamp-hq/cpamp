import { lazy, type ComponentType, type LazyExoticComponent } from 'react';
import type { TFunction } from 'i18next';
import type {
  LabFeatureManifest,
  LabFeatureState,
  LabNavProjectionItem,
  LabRegistry,
  LabSlotRenderProps,
  ResolvedLabSlot,
} from './types';
import { PROXY_DIRECTORY_FEATURE, PROXY_DIRECTORY_SLOT } from './proxyDirectorySlot';

/**
 * Matches Manager Server `labsrepo.ValidFeatureID`:
 * lowercase ASCII letters/digits, optional internal `-` or `_`, starting with
 * an alphanumeric byte, max 64 characters.
 */
export const LAB_FEATURE_ID_PATTERN = /^[a-z0-9][a-z0-9_-]{0,63}$/;

export const LAB_SLOT_ID_PATTERN = /^[a-z0-9][a-z0-9._-]{0,127}$/;

export const LABS_SETTINGS_ROUTE = '/labs/settings' as const;
export const LABS_ROOT_ROUTE = '/labs' as const;
export const LABS_SETTINGS_FEATURE_RESERVED_ID = 'settings' as const;

export function isValidLabFeatureId(id: string): boolean {
  return typeof id === 'string' && LAB_FEATURE_ID_PATTERN.test(id);
}

export function isValidLabSlotId(slotId: string): boolean {
  return typeof slotId === 'string' && LAB_SLOT_ID_PATTERN.test(slotId);
}

export function buildLabRoutePath(featureId: string): string {
  return `/labs/${featureId === PROXY_DIRECTORY_FEATURE ? 'proxy-directory' : featureId}`;
}

export function buildLabNavId(featureId: string): string {
  return `labs.${featureId}`;
}

function normalizeManifest(raw: LabFeatureManifest): LabFeatureManifest {
  if (!isValidLabFeatureId(raw.id) || raw.id === LABS_SETTINGS_FEATURE_RESERVED_ID) {
    throw new Error(`Invalid Lab feature id: ${String(raw.id)}`);
  }

  const expectsPage = raw.kind === 'page' || raw.kind === 'composite';
  const expectedRoutePath = buildLabRoutePath(raw.id);
  const expectedNavId = buildLabNavId(raw.id);

  if (raw.routePath !== undefined && raw.routePath !== expectedRoutePath) {
    throw new Error(
      `Lab feature "${raw.id}" routePath must be "${expectedRoutePath}", got "${raw.routePath}"`
    );
  }
  if (raw.navId !== undefined && raw.navId !== expectedNavId) {
    throw new Error(
      `Lab feature "${raw.id}" navId must be "${expectedNavId}", got "${raw.navId}"`
    );
  }
  if (expectsPage && typeof raw.loadComponent !== 'function') {
    throw new Error(`Lab feature "${raw.id}" (${raw.kind}) must provide loadComponent`);
  }
  if (!expectsPage && (raw.routePath !== undefined || raw.loadComponent !== undefined)) {
    throw new Error(
      `Lab feature "${raw.id}" (${raw.kind}) must not declare a page route or loadComponent`
    );
  }

  if (raw.slotId !== undefined) {
    if (!isValidLabSlotId(raw.slotId)) {
      throw new Error(`Lab feature "${raw.id}" has invalid slotId: ${String(raw.slotId)}`);
    }
    if (typeof raw.loadSlotComponent !== 'function') {
      throw new Error(`Lab feature "${raw.id}" with slotId "${raw.slotId}" must provide loadSlotComponent`);
    }
  }
  if (raw.slots !== undefined) {
    const seenSlots = new Set<string>();
    for (const binding of raw.slots) {
      if (!isValidLabSlotId(binding.slotId)) {
        throw new Error(`Lab feature "${raw.id}" has invalid slot binding id: ${String(binding.slotId)}`);
      }
      if (typeof binding.loadComponent !== 'function') {
        throw new Error(`Lab feature "${raw.id}" slot "${binding.slotId}" must provide loadComponent`);
      }
      if (seenSlots.has(binding.slotId)) {
        throw new Error(`Lab feature "${raw.id}" declares duplicate slotId "${binding.slotId}"`);
      }
      seenSlots.add(binding.slotId);
    }
  }

  return Object.freeze({
    ...raw,
    routePath: expectsPage ? expectedRoutePath : undefined,
    navId: expectsPage ? expectedNavId : undefined,
    lazyPageComponent: expectsPage && raw.loadComponent ? lazy(raw.loadComponent) : undefined,
    slots: raw.slots ? Object.freeze(raw.slots.map((slot) => Object.freeze({ ...slot }))) : undefined,
  });
}

/**
 * Validates and freezes a compile-time allowlist of frontend Lab feature manifests.
 */
export function createLabRegistry(manifests: readonly LabFeatureManifest[] = []): LabRegistry {
  const ordered: LabFeatureManifest[] = [];
  const byId = new Map<string, LabFeatureManifest>();
  const byRoute = new Map<string, LabFeatureManifest>();
  const slotsByKey = new Map<string, ResolvedLabSlot>();
  const slotsById = new Map<string, ResolvedLabSlot[]>();
  const lazySlotByLoader = new Map<
    () => Promise<{ default: ComponentType<LabSlotRenderProps> }>,
    LazyExoticComponent<ComponentType<LabSlotRenderProps>>
  >();
  const registerSlot = (slot: ResolvedLabSlot) => {
    const compositeKey = `${slot.manifest.id}\0${slot.slotId}`;
    if (slotsByKey.has(compositeKey)) {
      throw new Error(
        `Duplicate Lab slot "${slot.slotId}" registered for feature "${slot.manifest.id}"`
      );
    }
    slotsByKey.set(compositeKey, slot);
    const list = slotsById.get(slot.slotId);
    if (list) {
      list.push(slot);
    } else {
      slotsById.set(slot.slotId, [slot]);
    }
  };

  for (const raw of manifests) {
    const manifest = normalizeManifest(raw);
    if (byId.has(manifest.id)) {
      throw new Error(`Duplicate Lab feature id: ${manifest.id}`);
    }
    byId.set(manifest.id, manifest);
    ordered.push(manifest);

    if (manifest.routePath) {
      if (byRoute.has(manifest.routePath)) {
        throw new Error(`Duplicate Lab route: ${manifest.routePath}`);
      }
      byRoute.set(manifest.routePath, manifest);
    }

    const getOrCreateLazySlot = (
      loader: () => Promise<{ default: ComponentType<LabSlotRenderProps> }>
    ) => {
      let cached = lazySlotByLoader.get(loader);
      if (!cached) {
        cached = lazy(loader);
        lazySlotByLoader.set(loader, cached);
      }
      return cached;
    };

    if (manifest.slotId && manifest.loadSlotComponent) {
      registerSlot({
        manifest,
        slotId: manifest.slotId,
        loadComponent: manifest.loadSlotComponent,
        lazyComponent: getOrCreateLazySlot(manifest.loadSlotComponent),
      });
    }
    if (manifest.slots) {
      for (const binding of manifest.slots) {
        registerSlot({
          manifest,
          slotId: binding.slotId,
          loadComponent: binding.loadComponent,
          lazyComponent: getOrCreateLazySlot(binding.loadComponent),
        });
      }
    }
  }

  const frozenList = Object.freeze(ordered);

  return Object.freeze({
    list: () => frozenList,
    get: (featureId: string) => byId.get(featureId),
    has: (featureId: string) => byId.has(featureId),
    getPageFeatureByPath: (pathname: string) => {
      const normalized = pathname.replace(/\/+$/, '') || '/';
      const exact = byRoute.get(normalized);
      if (exact) return exact;
      for (const [routePath, manifest] of byRoute.entries()) {
        if (normalized.startsWith(`${routePath}/`)) {
          return manifest;
        }
      }
      return undefined;
    },
    resolveSlot: (slotId: string, featureId?: string): ResolvedLabSlot | undefined => {
      if (!isValidLabSlotId(slotId)) return undefined;
      if (featureId !== undefined) {
        if (!isValidLabFeatureId(featureId)) return undefined;
        return slotsByKey.get(`${featureId}\0${slotId}`);
      }
      const candidates = slotsById.get(slotId);
      if (!candidates || candidates.length !== 1) return undefined;
      return candidates[0];
    },
  });
}

/** Production compile-time Labs registry. Features are inactive until the Manager enables them. */
export const DEFAULT_LABS_REGISTRY: LabRegistry = createLabRegistry([
  {
    id: PROXY_DIRECTORY_FEATURE,
    lifecycle: 'experimental',
    kind: 'composite',
    nameKey: 'labs.proxy_directory.title',
    shortNameKey: 'labs.proxy_directory.short_title',
    descriptionKey: 'labs.proxy_directory.description',
    dataExitNoteKey: 'labs.proxy_directory.data_exit_note',
    slotId: PROXY_DIRECTORY_SLOT,
    loadComponent: () => import('./proxyDirectory/ProxyDirectoryPage'),
    loadSlotComponent: () => import('./proxyDirectory/ProxyUrlCombobox'),
  },
]);

/**
 * Projects sidebar navigation entries for page-capable Lab features that are
 * both compile-time registered and authoritatively effective on the backend.
 */
export function projectEffectiveLabNavItems(
  registry: LabRegistry,
  featuresById: Readonly<Record<string, LabFeatureState>>,
  t: TFunction
): LabNavProjectionItem[] {
  const items: LabNavProjectionItem[] = [];
  for (const manifest of registry.list()) {
    if (!manifest.routePath || !manifest.navId || !manifest.loadComponent) continue;
    const state = featuresById[manifest.id];
    if (!state || !state.effective) continue;
    const label = t(manifest.nameKey, { defaultValue: manifest.id });
    const shortLabel = manifest.shortNameKey
      ? t(manifest.shortNameKey, { defaultValue: label })
      : label;
    items.push({
      id: manifest.navId,
      featureId: manifest.id,
      path: manifest.routePath,
      label,
      shortLabel,
      icon: manifest.renderIcon?.(),
    });
  }
  return items;
}
