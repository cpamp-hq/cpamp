import { createInstance } from 'i18next';
import { browserLanguage } from './browserLanguage';
import { TRANSITIONAL_FALLBACK_LNG } from './fallback';
import {
  registerI18nInstance,
  subscribeCoordinatedLanguage,
  type LocaleResourceTree,
} from './coordinator';
import {
  app_footer_license as zhCNAppFooterLicense,
  bootstrap_discovery as zhCNBootstrapDiscovery,
  bootstrap_journey as zhCNBootstrapJourney,
  configuration_reference as zhCNConfigurationReference,
  configuration_workspace as zhCNConfigurationWorkspace,
  console_shell as zhCNConsoleShell,
  console_workspace as zhCNConsoleWorkspace,
  fresh_access_info as zhCNFreshAccessInfo,
  fresh_adopt as zhCNFreshAdopt,
  fresh_artifact as zhCNFreshArtifact,
  fresh_bootstrap as zhCNFreshBootstrap,
  fresh_external as zhCNFreshExternal,
  fresh_key_workspace as zhCNFreshKeyWorkspace,
  fullweb as zhCNFullweb,
  upgrade_entry as zhCNUpgradeEntry,
  upgrade_wizard as zhCNUpgradeWizard,
} from './locales/zh-CN.json';
import {
  app_footer_license as zhTWAppFooterLicense,
  bootstrap_discovery as zhTWBootstrapDiscovery,
  bootstrap_journey as zhTWBootstrapJourney,
  configuration_reference as zhTWConfigurationReference,
  configuration_workspace as zhTWConfigurationWorkspace,
  console_shell as zhTWConsoleShell,
  console_workspace as zhTWConsoleWorkspace,
  fresh_access_info as zhTWFreshAccessInfo,
  fresh_adopt as zhTWFreshAdopt,
  fresh_artifact as zhTWFreshArtifact,
  fresh_bootstrap as zhTWFreshBootstrap,
  fresh_external as zhTWFreshExternal,
  fresh_key_workspace as zhTWFreshKeyWorkspace,
  fullweb as zhTWFullweb,
  upgrade_entry as zhTWUpgradeEntry,
  upgrade_wizard as zhTWUpgradeWizard,
} from './locales/zh-TW.json';
import {
  app_footer_license as enAppFooterLicense,
  bootstrap_discovery as enBootstrapDiscovery,
  bootstrap_journey as enBootstrapJourney,
  configuration_reference as enConfigurationReference,
  configuration_workspace as enConfigurationWorkspace,
  console_shell as enConsoleShell,
  console_workspace as enConsoleWorkspace,
  fresh_access_info as enFreshAccessInfo,
  fresh_adopt as enFreshAdopt,
  fresh_artifact as enFreshArtifact,
  fresh_bootstrap as enFreshBootstrap,
  fresh_external as enFreshExternal,
  fresh_key_workspace as enFreshKeyWorkspace,
  fullweb as enFullweb,
  upgrade_entry as enUpgradeEntry,
  upgrade_wizard as enUpgradeWizard,
} from './locales/en.json';
import {
  app_footer_license as ruAppFooterLicense,
  bootstrap_discovery as ruBootstrapDiscovery,
  bootstrap_journey as ruBootstrapJourney,
  configuration_reference as ruConfigurationReference,
  configuration_workspace as ruConfigurationWorkspace,
  console_shell as ruConsoleShell,
  console_workspace as ruConsoleWorkspace,
  fresh_access_info as ruFreshAccessInfo,
  fresh_adopt as ruFreshAdopt,
  fresh_artifact as ruFreshArtifact,
  fresh_bootstrap as ruFreshBootstrap,
  fresh_external as ruFreshExternal,
  fresh_key_workspace as ruFreshKeyWorkspace,
  fullweb as ruFullweb,
  upgrade_entry as ruUpgradeEntry,
  upgrade_wizard as ruUpgradeWizard,
} from './locales/ru.json';

const FULLWEB_MODULE_NAMESPACES = [
  'app_footer_license',
  'bootstrap_discovery',
  'bootstrap_journey',
  'configuration_reference',
  'configuration_workspace',
  'console_shell',
  'console_workspace',
  'fresh_access_info',
  'fresh_adopt',
  'fresh_artifact',
  'fresh_bootstrap',
  'fresh_external',
  'fresh_key_workspace',
  'upgrade_entry',
  'upgrade_wizard',
] as const;

function projectFullWebBundle(root: LocaleResourceTree): LocaleResourceTree {
  const fullwebSection =
    root.fullweb && typeof root.fullweb === 'object' && !Array.isArray(root.fullweb)
      ? (root.fullweb as LocaleResourceTree)
      : {};
  const projected: LocaleResourceTree = { ...fullwebSection };
  for (const ns of FULLWEB_MODULE_NAMESPACES) {
    if (root[ns] !== undefined) {
      projected[ns] = root[ns];
    }
  }
  return projected;
}

// Full Web does not enter the legacy connection or stored-preference graph.
// The Bootstrap entry re-selects the Console's saved language itself; see
// fullweb/freshLanguage.
const i18n = createInstance();
void i18n.init({
  resources: {
    'zh-CN': {
      translation: {
        ...zhCNFullweb,
        app_footer_license: zhCNAppFooterLicense,
        bootstrap_discovery: zhCNBootstrapDiscovery,
        bootstrap_journey: zhCNBootstrapJourney,
        configuration_reference: zhCNConfigurationReference,
        configuration_workspace: zhCNConfigurationWorkspace,
        console_shell: zhCNConsoleShell,
        console_workspace: zhCNConsoleWorkspace,
        fresh_access_info: zhCNFreshAccessInfo,
        fresh_adopt: zhCNFreshAdopt,
        fresh_artifact: zhCNFreshArtifact,
        fresh_bootstrap: zhCNFreshBootstrap,
        fresh_external: zhCNFreshExternal,
        fresh_key_workspace: zhCNFreshKeyWorkspace,
        upgrade_entry: zhCNUpgradeEntry,
        upgrade_wizard: zhCNUpgradeWizard,
      },
    },
    'zh-TW': {
      translation: {
        ...zhTWFullweb,
        app_footer_license: zhTWAppFooterLicense,
        bootstrap_discovery: zhTWBootstrapDiscovery,
        bootstrap_journey: zhTWBootstrapJourney,
        configuration_reference: zhTWConfigurationReference,
        configuration_workspace: zhTWConfigurationWorkspace,
        console_shell: zhTWConsoleShell,
        console_workspace: zhTWConsoleWorkspace,
        fresh_access_info: zhTWFreshAccessInfo,
        fresh_adopt: zhTWFreshAdopt,
        fresh_artifact: zhTWFreshArtifact,
        fresh_bootstrap: zhTWFreshBootstrap,
        fresh_external: zhTWFreshExternal,
        fresh_key_workspace: zhTWFreshKeyWorkspace,
        upgrade_entry: zhTWUpgradeEntry,
        upgrade_wizard: zhTWUpgradeWizard,
      },
    },
    en: {
      translation: {
        ...enFullweb,
        app_footer_license: enAppFooterLicense,
        bootstrap_discovery: enBootstrapDiscovery,
        bootstrap_journey: enBootstrapJourney,
        configuration_reference: enConfigurationReference,
        configuration_workspace: enConfigurationWorkspace,
        console_shell: enConsoleShell,
        console_workspace: enConsoleWorkspace,
        fresh_access_info: enFreshAccessInfo,
        fresh_adopt: enFreshAdopt,
        fresh_artifact: enFreshArtifact,
        fresh_bootstrap: enFreshBootstrap,
        fresh_external: enFreshExternal,
        fresh_key_workspace: enFreshKeyWorkspace,
        upgrade_entry: enUpgradeEntry,
        upgrade_wizard: enUpgradeWizard,
      },
    },
    ru: {
      translation: {
        ...ruFullweb,
        app_footer_license: ruAppFooterLicense,
        bootstrap_discovery: ruBootstrapDiscovery,
        bootstrap_journey: ruBootstrapJourney,
        configuration_reference: ruConfigurationReference,
        configuration_workspace: ruConfigurationWorkspace,
        console_shell: ruConsoleShell,
        console_workspace: ruConsoleWorkspace,
        fresh_access_info: ruFreshAccessInfo,
        fresh_adopt: ruFreshAdopt,
        fresh_artifact: ruFreshArtifact,
        fresh_bootstrap: ruFreshBootstrap,
        fresh_external: ruFreshExternal,
        fresh_key_workspace: ruFreshKeyWorkspace,
        upgrade_entry: ruUpgradeEntry,
        upgrade_wizard: ruUpgradeWizard,
      },
    },
  },
  lng: browserLanguage(),
  fallbackLng: TRANSITIONAL_FALLBACK_LNG,
  initAsync: false,
  interpolation: { escapeValue: false },
});

registerI18nInstance({
  id: 'fullweb',
  instance: i18n,
  transformBundle: projectFullWebBundle,
});

export const fullWebText = (key: keyof typeof enFullweb): string => i18n.t(key);
export function setFullWebLanguage(language: string) {
  void i18n.changeLanguage(language);
}
export const fullWebLanguage = () => i18n.resolvedLanguage || 'zh-CN';
// The Full Web text helpers are plain functions that read `fullWebLanguage()` at
// render, so a language switch only reaches them when the surface that renders
// them re-renders. A component subscribes here to own that re-render instead of
// depending on an unrelated state change.
const languageListeners = new Set<() => void>();
const notifyLanguageListeners = () => {
  for (const listener of languageListeners) listener();
};
subscribeCoordinatedLanguage(notifyLanguageListeners);
export function subscribeFullWebLanguage(listener: () => void): () => void {
  languageListeners.add(listener);
  return () => {
    languageListeners.delete(listener);
  };
}

/** The Fresh shell's own instance; components subscribe to it for re-renders. */
export const fullWebI18n = i18n;

// The Fresh entry owns the document until the Console mounts, so it has to keep
// `<html lang>` on the language it renders in; index.html ships a static value.
function applyDocumentLanguage() {
  if (typeof document !== 'undefined' && document.documentElement) {
    document.documentElement.lang = fullWebLanguage();
  }
}

applyDocumentLanguage();
i18n.on('languageChanged', applyDocumentLanguage);
