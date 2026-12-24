/**
 * Deterministic `Intl.PluralRules` alignment for i18next instances.
 *
 * i18next's default `PluralResolver.getRule(code)` calls `new Intl.PluralRules(code)`,
 * which falls back to the host runtime's default locale when `code` is a valid
 * BCP-47 tag unsupported by the runtime's CLDR data (for example `qaa-ZZ`).
 * That diverges from `validateTranslationsAgainstBaseline`, which negotiates
 * `[canonical, 'en']` via `buildIntlLocaleCandidates`.
 *
 * Patching `pluralResolver.getRule` on every coordinated i18next instance keeps
 * runtime plural category selection 100% consistent with contract validation.
 */

import type { i18n as I18nInstance } from 'i18next';
import { buildIntlLocaleCandidates } from '../intlFormat';

const PATCHED_SYMBOL = Symbol.for('cpamp.i18n.deterministicPluralRules');

interface PluralResolverLike {
  [PATCHED_SYMBOL]?: boolean;
  pluralRulesCache?: Record<string, Intl.PluralRules>;
  clearCache?: () => void;
  getRule?: (code: string, options?: { ordinal?: boolean }) => Intl.PluralRules | undefined;
}

function createDeterministicPluralRule(
  code: string,
  ordinal: boolean
): Intl.PluralRules | undefined {
  if (typeof Intl === 'undefined' || typeof Intl.PluralRules !== 'function') {
    return undefined;
  }
  const raw = code === 'dev' ? 'en' : String(code ?? '').trim().replace(/_/g, '-');
  const candidates = buildIntlLocaleCandidates(raw);
  const type: Intl.PluralRuleType = ordinal ? 'ordinal' : 'cardinal';
  try {
    return new Intl.PluralRules(candidates, { type });
  } catch {
    try {
      return new Intl.PluralRules('en', { type });
    } catch {
      return undefined;
    }
  }
}

/**
 * Installs deterministic `[locale, 'en']` plural-rule negotiation onto an
 * i18next instance's `pluralResolver`. Idempotent per resolver instance.
 */
export function installDeterministicPluralRules(instance: I18nInstance): void {
  const resolver = instance.services?.pluralResolver as PluralResolverLike | undefined;
  if (!resolver || typeof resolver.getRule !== 'function') {
    return;
  }
  if (resolver[PATCHED_SYMBOL]) {
    return;
  }

  const originalGetRule = resolver.getRule.bind(resolver);
  if (typeof resolver.clearCache === 'function') {
    resolver.clearCache();
  } else {
    resolver.pluralRulesCache = {};
  }

  resolver.getRule = function getDeterministicRule(
    code: string,
    options: { ordinal?: boolean } = {}
  ): Intl.PluralRules | undefined {
    const ordinal = Boolean(options.ordinal);
    const raw = code === 'dev' ? 'en' : String(code ?? '').trim().replace(/_/g, '-');
    const candidates = buildIntlLocaleCandidates(raw);
    const cacheKey = JSON.stringify({
      candidates,
      type: ordinal ? 'ordinal' : 'cardinal',
    });

    if (!resolver.pluralRulesCache) {
      resolver.pluralRulesCache = {};
    }
    if (Object.prototype.hasOwnProperty.call(resolver.pluralRulesCache, cacheKey)) {
      return resolver.pluralRulesCache[cacheKey];
    }

    const rule = createDeterministicPluralRule(code, ordinal) ?? originalGetRule(code, options);
    if (rule) {
      resolver.pluralRulesCache[cacheKey] = rule;
    }
    return rule;
  };

  resolver[PATCHED_SYMBOL] = true;
}
