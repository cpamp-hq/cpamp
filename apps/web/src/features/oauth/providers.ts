import type { BuiltInOAuthProvider } from '@/services/api';
import type { PluginListEntry } from '@/types';
import { getPluginTitle, resolvePluginAssetURL } from '@/utils/pluginAssets';
import iconCodex from '@/assets/icons/codex.svg';
import iconClaude from '@/assets/icons/claude.svg';
import iconAntigravity from '@/assets/icons/antigravity.svg';
import iconKimiLight from '@/assets/icons/kimi-light.svg';
import iconKimiDark from '@/assets/icons/kimi-dark.svg';
import iconGrok from '@/assets/icons/grok.svg';
import iconGrokDark from '@/assets/icons/grok-dark.svg';
import iconDevin from '@/assets/icons/devin.svg';
import iconDevinDark from '@/assets/icons/devin-dark.svg';
import iconMeta from '@/assets/icons/meta.svg';

export type ThemedIcon = string | { light: string; dark: string };
export type OAuthFlowKind = 'browser' | 'device';

export interface BuiltInOAuthProviderCard {
  kind: 'builtin';
  id: BuiltInOAuthProvider;
  label: string | { key: string };
  titleKey: string;
  hintKey: string;
  urlLabelKey: string;
  icon: ThemedIcon;
  flow: OAuthFlowKind;
  domain?: string;
  supportsCallback: boolean;
}

export interface PluginOAuthProviderCard {
  kind: 'plugin';
  id: string;
  pluginId: string;
  credentialProvider?: string;
  credentialProviders?: string[];
  title: string;
  icon: string;
  flow: OAuthFlowKind;
  supportsCallback: boolean;
}

export type OAuthProviderCard = BuiltInOAuthProviderCard | PluginOAuthProviderCard;

export const BUILT_IN_OAUTH_PROVIDERS: BuiltInOAuthProviderCard[] = [
  {
    kind: 'builtin',
    id: 'codex',
    label: 'Codex',
    titleKey: 'auth_login.codex_oauth_title',
    hintKey: 'auth_login.codex_oauth_hint',
    urlLabelKey: 'auth_login.codex_oauth_url_label',
    icon: iconCodex,
    flow: 'browser',
    supportsCallback: true,
  },
  {
    kind: 'builtin',
    id: 'anthropic',
    label: 'Claude',
    titleKey: 'auth_login.anthropic_oauth_title',
    hintKey: 'auth_login.anthropic_oauth_hint',
    urlLabelKey: 'auth_login.anthropic_oauth_url_label',
    icon: iconClaude,
    flow: 'browser',
    supportsCallback: true,
  },
  {
    kind: 'builtin',
    id: 'antigravity',
    label: 'Antigravity',
    titleKey: 'auth_login.antigravity_oauth_title',
    hintKey: 'auth_login.antigravity_oauth_hint',
    urlLabelKey: 'auth_login.antigravity_oauth_url_label',
    icon: iconAntigravity,
    flow: 'browser',
    supportsCallback: true,
  },
  {
    kind: 'builtin',
    id: 'kimi',
    label: { key: 'auth_login.kimi_oauth_name' },
    titleKey: 'auth_login.kimi_oauth_title',
    hintKey: 'auth_login.kimi_oauth_hint',
    urlLabelKey: 'auth_login.kimi_oauth_url_label',
    icon: { light: iconKimiLight, dark: iconKimiDark },
    flow: 'device',
    domain: 'kimi.com',
    supportsCallback: false,
  },
  {
    kind: 'builtin',
    id: 'kimi-ai',
    label: { key: 'auth_login.kimi_ai_oauth_name' },
    titleKey: 'auth_login.kimi_ai_oauth_title',
    hintKey: 'auth_login.kimi_ai_oauth_hint',
    urlLabelKey: 'auth_login.kimi_ai_oauth_url_label',
    icon: { light: iconKimiLight, dark: iconKimiDark },
    flow: 'device',
    domain: 'kimi.ai',
    supportsCallback: false,
  },
  {
    kind: 'builtin',
    id: 'xai',
    label: 'xAI',
    titleKey: 'auth_login.xai_oauth_title',
    hintKey: 'auth_login.xai_oauth_hint',
    urlLabelKey: 'auth_login.xai_oauth_url_label',
    icon: { light: iconGrok, dark: iconGrokDark },
    flow: 'browser',
    supportsCallback: true,
  },
  {
    kind: 'builtin',
    id: 'devin',
    label: 'Devin',
    titleKey: 'auth_login.devin_oauth_title',
    hintKey: 'auth_login.devin_oauth_hint',
    urlLabelKey: 'auth_login.devin_oauth_url_label',
    icon: { light: iconDevin, dark: iconDevinDark },
    flow: 'browser',
    supportsCallback: true,
  },
  {
    kind: 'builtin',
    id: 'meta',
    label: 'Muse (Meta)',
    titleKey: 'auth_login.meta_oauth_title',
    hintKey: 'auth_login.meta_oauth_hint',
    urlLabelKey: 'auth_login.meta_oauth_url_label',
    icon: iconMeta,
    flow: 'device',
    supportsCallback: false,
  },
];

export const BUILT_IN_OAUTH_PROVIDER_MAP: Record<string, true> = Object.fromEntries(
  BUILT_IN_OAUTH_PROVIDERS.map((provider) => [provider.id, true])
);

export const resolveThemedIcon = (icon: ThemedIcon, theme: 'light' | 'dark'): string =>
  typeof icon === 'string' ? icon : icon[theme];

export const getBuiltInProviderI18nKey = (provider: string, suffix: string): string =>
  `auth_login.${provider.replace(/-/g, '_')}_${suffix}`;

const BUILT_IN_AND_ALIAS_PROVIDER_SET = new Set<string>([
  ...Object.keys(BUILT_IN_OAUTH_PROVIDER_MAP),
  'claude',
  'grok',
  'x-ai',
]);

const isBuiltInOrAliasProvider = (value: string): boolean => {
  const normalized = value.trim().toLowerCase().replace(/_/g, '-');
  return Boolean(normalized) && BUILT_IN_AND_ALIAS_PROVIDER_SET.has(normalized);
};

const dedupeTrimmed = (values: Array<string | undefined | null>): string[] => {
  const seen = new Set<string>();
  const result: string[] = [];
  values.forEach((value) => {
    if (typeof value !== 'string') return;
    const trimmed = value.trim();
    if (!trimmed || seen.has(trimmed)) return;
    seen.add(trimmed);
    result.push(trimmed);
  });
  return result;
};

export const buildPluginOAuthProviderCards = (
  plugins: PluginListEntry[],
  apiBase: string
): PluginOAuthProviderCard[] => {
  const seenProviders = new Set<string>(Object.keys(BUILT_IN_OAUTH_PROVIDER_MAP));

  return plugins.flatMap((plugin) => {
    if (!plugin.supportsOAuth || plugin.effectiveEnabled === false) return [];

    const declared = dedupeTrimmed([
      ...(plugin.oauthProviders ?? []),
      plugin.oauthProvider,
      ...(plugin.oauthProviderEntries?.map((item) => item.identifier) ?? []),
    ]);
    const hasOmittedOAuthDeclaration =
      !plugin.oauthProviderExplicitlyEmpty &&
      plugin.oauthProvider === undefined &&
      plugin.oauthProviders === undefined &&
      plugin.oauthProviderEntries === undefined;
    if (declared.length === 0 && hasOmittedOAuthDeclaration) {
      const fallbackPluginId = plugin.id.trim();
      if (fallbackPluginId) declared.push(fallbackPluginId);
    }
    if (declared.length === 0) return [];

    const survivingDeclared: string[] = [];
    for (const normalizedId of declared) {
      if (
        !normalizedId ||
        seenProviders.has(normalizedId) ||
        isBuiltInOrAliasProvider(normalizedId)
      ) {
        continue;
      }
      seenProviders.add(normalizedId);
      survivingDeclared.push(normalizedId);
    }
    if (survivingDeclared.length === 0) return [];

    const pluginTitle = getPluginTitle(plugin);
    const pluginLogo = plugin.logo || plugin.metadata?.logo || '';
    const isMultiEntry = survivingDeclared.length > 1;
    const trimmedPluginId = plugin.id.trim();
    const safePluginIdFallback =
      trimmedPluginId && !isBuiltInOrAliasProvider(trimmedPluginId) ? trimmedPluginId : '';
    const explicitPluginCredentialProviders = dedupeTrimmed(plugin.credentialProviders ?? []);
    const explicitPluginCredentialProvider =
      plugin.credentialProvider?.trim() ||
      plugin.metadata?.credentialProvider?.trim() ||
      explicitPluginCredentialProviders[0] ||
      '';
    const rawPrimaryOAuthProvider = plugin.oauthProvider?.trim() || '';
    const primaryOAuthProvider =
      rawPrimaryOAuthProvider &&
      !isBuiltInOrAliasProvider(rawPrimaryOAuthProvider) &&
      survivingDeclared.includes(rawPrimaryOAuthProvider)
        ? rawPrimaryOAuthProvider
        : survivingDeclared[0];

    return survivingDeclared.map((normalizedId) => {
      const entry = plugin.oauthProviderEntries?.find(
        (item) => item.identifier.trim() === normalizedId
      );
      const rawLogo = entry?.logo?.trim() || pluginLogo;
      const explicitEntryCredentialProvider = entry?.credentialProvider?.trim() || '';
      const credentialProvider =
        explicitEntryCredentialProvider ||
        explicitPluginCredentialProvider ||
        (isMultiEntry
          ? primaryOAuthProvider || safePluginIdFallback || normalizedId
          : normalizedId);
      const credentialProviders = explicitEntryCredentialProvider
        ? dedupeTrimmed([explicitEntryCredentialProvider, normalizedId])
        : dedupeTrimmed([
            credentialProvider,
            ...explicitPluginCredentialProviders,
            ...(isMultiEntry ? [primaryOAuthProvider, safePluginIdFallback] : []),
            normalizedId,
          ]);

      return {
        kind: 'plugin' as const,
        id: normalizedId,
        pluginId: trimmedPluginId || plugin.id,
        credentialProvider,
        credentialProviders,
        title: entry?.name?.trim() || pluginTitle,
        icon: rawLogo ? resolvePluginAssetURL(rawLogo, apiBase) : '',
        flow: 'browser' as const,
        supportsCallback: true,
      };
    });
  });
};

export const resolveCredentialProviderForEntry = (
  card: OAuthProviderCard | PluginOAuthProviderCard | undefined,
  entryId: string
): string => {
  const normalizedEntryId = entryId.trim();
  if (card?.kind !== 'plugin') {
    return normalizedEntryId || card?.id.trim() || '';
  }
  const explicit = card.credentialProvider?.trim();
  if (explicit) return explicit;
  return normalizedEntryId || card.id.trim() || card.pluginId.trim() || '';
};

export const resolveCredentialProvidersForEntry = (
  card: OAuthProviderCard | PluginOAuthProviderCard | undefined,
  entryId: string
): string[] => {
  const primary = resolveCredentialProviderForEntry(card, entryId);
  if (card?.kind !== 'plugin') {
    return primary ? [primary] : [];
  }
  return dedupeTrimmed([primary, ...(card.credentialProviders ?? []), entryId]);
};
