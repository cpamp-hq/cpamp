import {
  Component,
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
  type ComponentType,
  type ReactNode,
} from 'react';
import {
  IconChevronDown,
  IconLanguages,
  IconSettings,
  IconTriangleAlert,
} from '@/components/ui/icons';
import {
  bundledLocaleNativeName,
  languageManagerText,
  languageSwitchLabel,
  useLanguageManagerLanguage,
} from '@/i18n/languageManager';
import {
  isBuiltInLocale,
  isTransitionalBundledLocale,
  TRANSITIONAL_BUNDLED_LOCALES,
  type LocaleId,
} from '@/i18n/locale';
import { languagePackRuntime, type LanguagePackRuntime } from '@/i18n/runtime/manager';
import type { RegistryClient } from '@/i18n/runtime/registryClient';
import type { InstalledLanguagePackMeta, LanguagePackSource } from '@/i18n/runtime/types';
import {
  isRuntimeDegraded,
  resolveEffectiveActiveLocale,
  useLanguageRuntime,
} from '@/i18n/runtime/useLanguageRuntime';
import type { LanguageManagerDialogProps } from './LanguageManagerDialog';
import styles from './LanguageSwitcher.module.scss';

// Lazy-load the Language Manager dialog so Full Web bootstrap does not ship
// Registry/validation/management UI in its initial chunk. Panel Lite disables
// code splitting and inlines this module directly into management.html.
// Static import cannot be used: this is the code-splitting boundary the
// Full Web bootstrap budget and Panel Lite single-file build depend on.
type LanguageManagerDialogComponent = ComponentType<LanguageManagerDialogProps>;

let resolvedManagerDialogModule: LanguageManagerDialogComponent | undefined;

const defaultLoadLanguageManagerDialog = async (): Promise<LanguageManagerDialogComponent> => {
  if (resolvedManagerDialogModule) return resolvedManagerDialogModule;
  const module = await import('./LanguageManagerDialog');
  resolvedManagerDialogModule = module.default ?? module.LanguageManagerDialog;
  return resolvedManagerDialogModule;
};

interface ManagerDialogErrorBoundaryProps {
  onError: () => void;
  children: ReactNode;
}

class ManagerDialogErrorBoundary extends Component<
  ManagerDialogErrorBoundaryProps,
  { hasError: boolean }
> {
  state = { hasError: false };

  static getDerivedStateFromError(): { hasError: boolean } {
    return { hasError: true };
  }

  componentDidCatch(): void {
    this.props.onError();
  }

  render(): ReactNode {
    return this.state.hasError ? null : this.props.children;
  }
}

export interface LanguageSwitcherOption {
  readonly locale: LocaleId;
  readonly label: string;
  readonly source: LanguagePackSource | null;
}

export interface LanguageSwitcherProps {
  variant?: 'navbar' | 'login' | 'fullweb';
  runtime?: LanguagePackRuntime;
  registryClient?: RegistryClient;
  triggerTestId?: string;
  onSelectLocale?: (locale: LocaleId) => void;
  className?: string;
  loadManagerDialog?: () => Promise<LanguageManagerDialogComponent>;
}

export function LanguageSwitcher({
  variant = 'navbar',
  runtime = languagePackRuntime,
  registryClient,
  triggerTestId,
  onSelectLocale,
  className = '',
  loadManagerDialog,
}: LanguageSwitcherProps) {
  const coordinatorLanguage = useLanguageManagerLanguage();
  const runtimeState = useLanguageRuntime(runtime);
  const degraded = isRuntimeDegraded(runtimeState);

  const activeLocale = resolveEffectiveActiveLocale(
    runtimeState,
    coordinatorLanguage,
    runtime === languagePackRuntime
  );

  const [menuOpen, setMenuOpen] = useState(false);
  const [managerOpen, setManagerOpen] = useState(false);
  const [dialogComponent, setDialogComponent] = useState<LanguageManagerDialogComponent | null>(
    null
  );
  const [managerLoading, setManagerLoading] = useState(false);
  const [loadError, setLoadError] = useState<'transient' | 'persistent' | null>(null);

  const containerRef = useRef<HTMLDivElement | null>(null);
  const menuRef = useRef<HTMLDivElement | null>(null);
  const triggerRef = useRef<HTMLButtonElement | null>(null);
  const loadInFlightRef = useRef(false);
  const wantOpenAfterLoadRef = useRef(false);
  const failureCountRef = useRef(0);
  const mountedRef = useRef(true);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  const dismissMenu = useCallback(() => {
    wantOpenAfterLoadRef.current = false;
    setMenuOpen(false);
  }, []);
  useEffect(() => {
    if (!menuOpen) return;
    const menuEl = menuRef.current;
    if (menuEl && typeof menuEl.querySelector === 'function') {
      const checked = menuEl.querySelector<HTMLButtonElement>(
        '[role="menuitemradio"][aria-checked="true"]'
      );
      const first = menuEl.querySelector<HTMLButtonElement>(
        '[role="menuitemradio"], [role="menuitem"]'
      );
      (checked ?? first)?.focus();
    }

    if (typeof document === 'undefined' || typeof document.addEventListener !== 'function') {
      return;
    }

    const handlePointerDown = (event: MouseEvent) => {
      if (!containerRef.current?.contains(event.target as Node)) {
        dismissMenu();
      }
    };

    const handleKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape') {
        event.preventDefault();
        dismissMenu();
        triggerRef.current?.focus();
        return;
      }
      if (event.key === 'Tab') {
        dismissMenu();
        return;
      }
      if (
        event.key !== 'ArrowDown' &&
        event.key !== 'ArrowUp' &&
        event.key !== 'Home' &&
        event.key !== 'End'
      ) {
        return;
      }
      if (!menuEl || typeof menuEl.querySelectorAll !== 'function') return;
      const items = Array.from(
        menuEl.querySelectorAll<HTMLButtonElement>('[role="menuitemradio"], [role="menuitem"]')
      );
      if (items.length === 0) return;
      event.preventDefault();
      const currentIndex = items.indexOf(document.activeElement as HTMLButtonElement);
      let nextIndex = 0;
      if (event.key === 'Home') {
        nextIndex = 0;
      } else if (event.key === 'End') {
        nextIndex = items.length - 1;
      } else if (event.key === 'ArrowDown') {
        nextIndex = currentIndex >= 0 ? (currentIndex + 1) % items.length : 0;
      } else if (event.key === 'ArrowUp') {
        nextIndex = currentIndex >= 0 ? (currentIndex - 1 + items.length) % items.length : items.length - 1;
      }
      items[nextIndex]?.focus();
    };

    document.addEventListener('mousedown', handlePointerDown);
    document.addEventListener('keydown', handleKeyDown);
    return () => {
      document.removeEventListener('mousedown', handlePointerDown);
      document.removeEventListener('keydown', handleKeyDown);
    };
  }, [dismissMenu, menuOpen]);

  const installedByLocale = useMemo(() => {
    const map = new Map<LocaleId, InstalledLanguagePackMeta>();
    for (const pack of runtimeState.installedPacks) {
      map.set(pack.locale, pack);
    }
    return map;
  }, [runtimeState.installedPacks]);

  const options = useMemo<LanguageSwitcherOption[]>(() => {
    const items: LanguageSwitcherOption[] = [];
    const seen = new Set<LocaleId>();

    for (const locale of TRANSITIONAL_BUNDLED_LOCALES) {
      const overlay = !isBuiltInLocale(locale) ? installedByLocale.get(locale) : undefined;
      items.push({
        locale,
        label: overlay?.nativeName || bundledLocaleNativeName(locale),
        source: overlay?.source ?? null,
      });
      seen.add(locale);
    }

    const extraPacks = [...runtimeState.installedPacks]
      .filter((pack) => !seen.has(pack.locale))
      .sort((a, b) => a.locale.localeCompare(b.locale));
    for (const pack of extraPacks) {
      items.push({
        locale: pack.locale,
        label: pack.nativeName || pack.locale,
        source: pack.source,
      });
      seen.add(pack.locale);
    }

    if (activeLocale && !seen.has(activeLocale)) {
      items.push({
        locale: activeLocale,
        label: activeLocale,
        source: null,
      });
    }

    return items;
  }, [activeLocale, installedByLocale, runtimeState.installedPacks]);

  const activeLabel = useMemo(() => {
    const match = options.find((item) => item.locale === activeLocale);
    if (match) return match.label;
    if (isTransitionalBundledLocale(activeLocale)) {
      return bundledLocaleNativeName(activeLocale);
    }
    return activeLocale || 'en';
  }, [activeLocale, options]);

  const handleToggleMenu = useCallback(() => {
    setMenuOpen((prev) => {
      const next = !prev;
      if (next) {
        // Local IndexedDB metadata refresh only — strictly zero Registry network requests.
        void runtime.refreshInstalledPacks();
      } else {
        wantOpenAfterLoadRef.current = false;
      }
      return next;
    });
  }, [runtime]);

  const handleSelectLocale = useCallback(
    (locale: LocaleId) => {
      dismissMenu();
      void runtime.selectLocale(locale, { persist: true });
      onSelectLocale?.(locale);
    },
    [dismissMenu, onSelectLocale, runtime]
  );

  const handleOpenManager = useCallback(() => {
    wantOpenAfterLoadRef.current = true;
    if (dialogComponent) {
      setLoadError(null);
      setMenuOpen(false);
      setManagerOpen(true);
      return;
    }
    if (loadInFlightRef.current) return;

    loadInFlightRef.current = true;
    setManagerLoading(true);
    setLoadError(null);
    const loader = loadManagerDialog ?? defaultLoadLanguageManagerDialog;
    loader()
      .then((component) => {
        if (!mountedRef.current) return;
        setDialogComponent(() => component);
        if (!wantOpenAfterLoadRef.current) {
          return;
        }
        wantOpenAfterLoadRef.current = false;
        setLoadError(null);
        setMenuOpen(false);
        setManagerOpen(true);
      })
      .catch(() => {
        if (!mountedRef.current) return;
        if (!wantOpenAfterLoadRef.current) {
          return;
        }
        wantOpenAfterLoadRef.current = false;
        failureCountRef.current += 1;
        setLoadError(failureCountRef.current >= 2 ? 'persistent' : 'transient');
      })
      .finally(() => {
        loadInFlightRef.current = false;
        if (mountedRef.current) {
          setManagerLoading(false);
        }
      });
  }, [dialogComponent, loadManagerDialog]);

  const handleDialogMounted = useCallback(() => {
    failureCountRef.current = 0;
    setLoadError(null);
  }, []);

  const handleCloseManager = useCallback(() => {
    setManagerOpen(false);
  }, []);

  const handleDialogError = useCallback(() => {
    if (!loadManagerDialog) {
      resolvedManagerDialogModule = undefined;
    }
    failureCountRef.current += 1;
    setLoadError(failureCountRef.current >= 2 ? 'persistent' : 'transient');
    setDialogComponent(null);
    setManagerOpen(false);
    setMenuOpen(true);
  }, [loadManagerDialog]);

  const handleReloadPage = useCallback(() => {
    if (typeof window !== 'undefined') {
      window.location.reload();
    }
  }, []);

  const switchLabel = degraded
    ? languageManagerText('switcher_degraded_aria', { active: activeLabel }, activeLocale)
    : languageSwitchLabel(activeLocale);

  const triggerVariantClass =
    variant === 'login'
      ? styles.triggerLogin
      : variant === 'fullweb'
        ? styles.triggerFullweb
        : styles.triggerNavbar;

  const Dialog = dialogComponent;

  return (
    <div
      className={[styles.menu, menuOpen ? styles.menuOpen : '', className]
        .filter(Boolean)
        .join(' ')}
      ref={containerRef}
    >
      <button
        ref={triggerRef}
        type="button"
        className={`${styles.trigger} ${triggerVariantClass}`}
        onClick={handleToggleMenu}
        aria-label={switchLabel}
        title={switchLabel}
        aria-haspopup="menu"
        aria-expanded={menuOpen}
        data-testid={triggerTestId ?? 'language-switcher-trigger'}
        data-active-locale={activeLocale}
      >
        <IconLanguages size={variant === 'fullweb' ? 18 : 17} />
        {variant === 'fullweb' && (
          <>
            <span className={styles.triggerLabel}>{activeLabel}</span>
            <IconChevronDown size={14} />
          </>
        )}
        {degraded && (
          <span
            className={styles.degradedDot}
            aria-hidden="true"
            data-testid="language-switcher-degraded-dot"
          />
        )}
      </button>

      {menuOpen && (
        <div
          ref={menuRef}
          className={styles.popover}
          role="menu"
          aria-label={languageSwitchLabel(activeLocale)}
          data-testid="language-switcher-menu"
        >
          {degraded && (
            <div
              className={styles.degradedNotice}
              role="status"
              data-testid="language-switcher-degraded-notice"
            >
              <IconTriangleAlert size={14} className={styles.degradedNoticeIcon} />
              <span>
                {languageManagerText(
                  'degraded_menu_hint',
                  { selected: runtimeState.selectedLocale, active: activeLabel },
                  activeLocale
                )}
              </span>
            </div>
          )}

          {options.map((item) => {
            const isActive = item.locale === activeLocale;
            return (
              <button
                key={item.locale}
                type="button"
                className={`${styles.option} ${isActive ? styles.optionActive : ''}`}
                onClick={() => handleSelectLocale(item.locale)}
                role="menuitemradio"
                aria-checked={isActive}
                data-locale={item.locale}
              >
                <span className={styles.optionMain}>
                  <span className={styles.optionName}>{item.label}</span>
                </span>
                {item.source && (
                  <span
                    className={`${styles.sourceTag} ${
                      item.source === 'community' ? styles.sourceTagCommunity : ''
                    }`}
                    data-testid={`language-source-${item.locale}`}
                  >
                    {languageManagerText(
                      item.source === 'community' ? 'source_community' : 'source_custom',
                      undefined,
                      activeLocale
                    )}
                  </span>
                )}
              </button>
            );
          })}

          <div className={styles.divider} role="separator" />

          <button
            type="button"
            className={styles.manageAction}
            role="menuitem"
            aria-haspopup="dialog"
            aria-busy={managerLoading || undefined}
            data-testid="manage-languages-trigger"
            onClick={handleOpenManager}
          >
            <span className={styles.manageActionLabel}>
              <IconSettings size={14} />
              <span>{languageManagerText('manage_languages', undefined, activeLocale)}</span>
            </span>
            {degraded && (
              <span className={`${styles.sourceTag} ${styles.sourceTagWarning}`}>
                {languageManagerText('degraded_menu_badge', undefined, activeLocale)}
              </span>
            )}
          </button>

          {loadError && (
            <div className={styles.loadErrorBox} role="alert" data-testid="manage-languages-error">
              <span>
                {languageManagerText(
                  loadError === 'persistent'
                    ? 'open_manager_load_failed_reload'
                    : 'open_manager_load_failed',
                  undefined,
                  activeLocale
                )}
              </span>
              <div className={styles.loadErrorActions}>
                <button
                  type="button"
                  role="menuitem"
                  className={styles.loadErrorBtn}
                  onClick={handleOpenManager}
                >
                  {languageManagerText('retry', undefined, activeLocale)}
                </button>
                {loadError === 'persistent' && (
                  <button
                    type="button"
                    role="menuitem"
                    className={styles.loadErrorBtn}
                    onClick={handleReloadPage}
                  >
                    {languageManagerText('reload_page', undefined, activeLocale)}
                  </button>
                )}
              </div>
            </div>
          )}
        </div>
      )}

      {Dialog && managerOpen && (
        <ManagerDialogErrorBoundary onError={handleDialogError}>
          <Dialog
            open={managerOpen}
            onClose={handleCloseManager}
            onMounted={handleDialogMounted}
            returnFocusRef={triggerRef}
            runtime={runtime}
            registryClient={registryClient}
          />
        </ManagerDialogErrorBoundary>
      )}
    </div>
  );
}
