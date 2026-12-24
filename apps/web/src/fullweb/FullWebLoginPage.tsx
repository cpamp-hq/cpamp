import { BrowserRouter, MemoryRouter } from 'react-router-dom';
import { useTranslation } from 'react-i18next';
import '../i18n';
import { AppLifecycle } from '../app/AppLifecycle';
import { LoginPage, type ConsoleLoginAdapter } from '../features/login/LoginPage';
import { LanguageSwitcher } from '../components/common/LanguageSwitcher';
import { useThemeStore } from '../stores/useThemeStore';
import { FullWebIcon } from './FullWebIcon';
import logo from '../assets/brand/cpamp-logo-horizontal-color.svg?inline';
import logoOnDark from '../assets/brand/cpamp-logo-horizontal-on-dark.svg?inline';

// Keep Upgrade's appearance controls on the same original preference boundary
// as its login form, without bringing legacy stores into the Bootstrap core.
export function FullWebUpgradeHeader() {
  const { t } = useTranslation();
  const resolvedTheme = useThemeStore((state) => state.resolvedTheme);
  const setTheme = useThemeStore((state) => state.setTheme);
  return (
    <>
      <AppLifecycle />
      <header className="upgrade-header">
        <img src={resolvedTheme === 'dark' ? logoOnDark : logo} alt="CPAMP" />
        <div className="upgrade-appearance">
          <LanguageSwitcher variant="fullweb" triggerTestId="upgrade-language" />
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
