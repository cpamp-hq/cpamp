import { BrowserRouter, MemoryRouter } from 'react-router-dom';
import { useTranslation } from 'react-i18next';
import '../i18n';
import { AppLifecycle } from '../app/AppLifecycle';
import { LoginPage, type ConsoleLoginAdapter } from '../features/login/LoginPage';
import { useLanguageStore } from '../stores/useLanguageStore';
import { useThemeStore } from '../stores/useThemeStore';
import { hasRegisteredLocaleResource } from '../i18n/coordinator';
import { isTransitionalBundledLocale } from '../i18n/locale';
import { LANGUAGE_LABEL_KEYS, LANGUAGE_ORDER } from '../utils/constants';
import { FullWebIcon } from './FullWebIcon';
import logo from '../assets/brand/cpamp-logo-horizontal-color.svg?inline';
import logoOnDark from '../assets/brand/cpamp-logo-horizontal-on-dark.svg?inline';

// Keep Upgrade's appearance controls on the same original preference boundary
// as its login form, without bringing legacy stores into the Bootstrap core.
export function FullWebUpgradeHeader() {
  const { t, i18n } = useTranslation();
  const rawLanguage = i18n.language?.trim();
  const language =
    rawLanguage && hasRegisteredLocaleResource(rawLanguage)
      ? rawLanguage
      : i18n.resolvedLanguage || rawLanguage || 'en';
  const setLanguage = useLanguageStore((state) => state.setLanguage);
  const resolvedTheme = useThemeStore((state) => state.resolvedTheme);
  const setTheme = useThemeStore((state) => state.setTheme);
  return (
    <>
      <AppLifecycle />
      <header className="upgrade-header">
        <img src={resolvedTheme === 'dark' ? logoOnDark : logo} alt="CPAMP" />
        <div className="upgrade-appearance">
          <label className="upgrade-language">
            <FullWebIcon name="globe" size={22} />
            <select
              aria-label={t('language.switch')}
              value={language}
              onChange={(event) => setLanguage(event.target.value)}
            >
              {language && !isTransitionalBundledLocale(language) && (
                <option key={language} value={language}>
                  {language}
                </option>
              )}
              {LANGUAGE_ORDER.map((value) => (
                <option key={value} value={value}>
                  {t(LANGUAGE_LABEL_KEYS[value])}
                </option>
              ))}
            </select>
          </label>
          <button
            type="button"
            className="upgrade-theme"
            aria-label={t('theme.switch')}
            onClick={() => setTheme(resolvedTheme === 'dark' ? 'white' : 'dark')}
          >
            <FullWebIcon name={resolvedTheme === 'dark' ? 'moon' : 'sun'} size={24} />
          </button>
          <span className="journey-version">v2</span>
        </div>
      </header>
    </>
  );
}

export function FullWebLoginPage({ adapter }: { adapter: ConsoleLoginAdapter }) {
  const Router = typeof window.history?.replaceState === 'function' ? BrowserRouter : MemoryRouter;
  return (
    <Router>
      <AppLifecycle />
      <LoginPage consoleAuth={adapter} />
    </Router>
  );
}
