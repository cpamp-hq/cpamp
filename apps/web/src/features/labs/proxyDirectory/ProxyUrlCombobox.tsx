import {
  useCallback,
  useEffect,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type CSSProperties,
  type KeyboardEvent,
  type ReactNode,
} from 'react';
import { createPortal } from 'react-dom';
import { useTranslation } from 'react-i18next';
import { Input } from '@/components/ui/Input';
import {
  IconCheck,
  IconChevronDown,
  IconKey,
  IconRefreshCw,
  IconSearch,
  IconTriangleAlert,
  IconX,
} from '@/components/ui/icons';
import { useIsRouteActive } from '@/router/routeActivity';
import type { LabSlotRenderProps } from '../types';
import { ProxyDirectoryError, useProxyDirectoryApi, type ProxyDirectoryApi } from './api';
import type { ProxyDirectoryItem, ProxyUrlComboboxProps } from './types';
import {
  hasInlineCredentials,
  matchesProxyDirectoryQuery,
  resolveErrorCodeMessageKey,
} from './proxyUrlParse';
import styles from './ProxyUrlCombobox.module.scss';

const VIEWPORT_MARGIN = 8;
const DROPDOWN_OFFSET = 6;
const DROPDOWN_MAX_HEIGHT = 360;
const DROPDOWN_MIN_WIDTH = 280;
const DROPDOWN_Z_INDEX = 2010;
const COMBOBOX_OPEN_EVENT = 'cpamp-proxy-combobox-open';

type ComboboxChoice =
  | {
      readonly kind: 'direct';
      readonly key: string;
      readonly disabled: boolean;
    }
  | {
      readonly kind: 'clear';
      readonly key: string;
      readonly disabled: boolean;
    }
  | {
      readonly kind: 'item';
      readonly key: string;
      readonly item: ProxyDirectoryItem;
      readonly disabled: boolean;
      readonly requiresResolve: boolean;
    };

function resolveDropdownStyle(trigger: HTMLElement): CSSProperties {
  if (typeof window === 'undefined') {
    return { zIndex: DROPDOWN_Z_INDEX };
  }
  const rect = trigger.getBoundingClientRect();
  const viewportWidth = window.innerWidth;
  const viewportHeight = window.innerHeight;
  const width = Math.min(
    Math.max(rect.width, DROPDOWN_MIN_WIDTH),
    Math.max(viewportWidth - VIEWPORT_MARGIN * 2, 0)
  );
  const left = Math.min(
    Math.max(rect.left, VIEWPORT_MARGIN),
    Math.max(viewportWidth - width - VIEWPORT_MARGIN, VIEWPORT_MARGIN)
  );

  const spaceBelow = viewportHeight - rect.bottom - VIEWPORT_MARGIN - DROPDOWN_OFFSET;
  const spaceAbove = rect.top - VIEWPORT_MARGIN - DROPDOWN_OFFSET;
  const openUpward = spaceBelow < 220 && spaceAbove > spaceBelow;
  const availableHeight = Math.max(openUpward ? spaceAbove : spaceBelow, 160);
  const maxHeight = Math.min(DROPDOWN_MAX_HEIGHT, availableHeight);

  if (openUpward) {
    return {
      left,
      bottom: viewportHeight - rect.top + DROPDOWN_OFFSET,
      width,
      maxHeight,
      zIndex: DROPDOWN_Z_INDEX,
    };
  }

  return {
    left,
    top: rect.bottom + DROPDOWN_OFFSET,
    width,
    maxHeight,
    zIndex: DROPDOWN_Z_INDEX,
  };
}

function getSanitizedErrorKey(err: unknown, fallbackKey: string): string {
  if (err instanceof ProxyDirectoryError) {
    return resolveErrorCodeMessageKey(err.code, fallbackKey);
  }
  return fallbackKey;
}

interface ProxyUrlComboboxInnerProps extends ProxyUrlComboboxProps {
  readonly hostFallback?: ReactNode;
  readonly featureEffective: boolean;
  readonly api: ProxyDirectoryApi | null;
}

function ProxyUrlComboboxInner({
  value,
  onChange,
  placeholder,
  disabled = false,
  allowCredentials,
  allowEmptyGlobalFallback,
  allowDirect = true,
  label,
  helperText,
  error,
  hostFallback,
  featureEffective,
  api,
}: ProxyUrlComboboxInnerProps) {
  const { t } = useTranslation();
  const isRouteActive = useIsRouteActive();
  const instanceId = useId();
  const listboxId = `${instanceId}-listbox`;
  const searchInputId = `${instanceId}-search`;

  const triggerRef = useRef<HTMLButtonElement | null>(null);
  const dropdownRef = useRef<HTMLDivElement | null>(null);
  const searchInputRef = useRef<HTMLInputElement | null>(null);
  const rafRef = useRef<number | null>(null);

  const [open, setOpen] = useState(false);
  const [searchQuery, setSearchQuery] = useState('');
  const [items, setItems] = useState<ProxyDirectoryItem[]>([]);
  const [loadedForApi, setLoadedForApi] = useState<ProxyDirectoryApi | null>(null);
  const [loadingList, setLoadingList] = useState(false);
  const [listErrorKey, setListErrorKey] = useState<string | null>(null);
  const [resolvingId, setResolvingId] = useState<string | null>(null);
  const [resolveErrorKey, setResolveErrorKey] = useState<string | null>(null);
  const [highlightedIndex, setHighlightedIndex] = useState(-1);
  const [dropdownStyle, setDropdownStyle] = useState<CSSProperties | null>(null);

  const canInteract = Boolean(api && featureEffective && !disabled && isRouteActive);
  const isOpen = open && canInteract;

  // Always keep latest callbacks and lifecycle flags in refs updated via layout effects.
  const isMountedRef = useRef(true);
  const onChangeRef = useRef(onChange);
  const valueRef = useRef(value);
  const apiRef = useRef(api);
  const isRouteActiveRef = useRef(isRouteActive);
  const featureEffectiveRef = useRef(featureEffective);
  const disabledRef = useRef(disabled);
  const isOpenRef = useRef(isOpen);

  const prevValueRef = useRef(value);
  const prevApiRef = useRef(api);
  const valueVersionRef = useRef(0);
  const manualEditVersionRef = useRef(0);
  const openGenerationRef = useRef(0);
  const listSeqRef = useRef(0);
  const resolveSeqRef = useRef(0);

  useEffect(() => {
    isMountedRef.current = true;
    return () => {
      isMountedRef.current = false;
      listSeqRef.current += 1;
      resolveSeqRef.current += 1;
      openGenerationRef.current += 1;
    };
  }, []);

  useLayoutEffect(() => {
    onChangeRef.current = onChange;
  }, [onChange]);

  useLayoutEffect(() => {
    apiRef.current = api;
  }, [api]);

  useLayoutEffect(() => {
    isRouteActiveRef.current = isRouteActive;
  }, [isRouteActive]);

  useLayoutEffect(() => {
    featureEffectiveRef.current = featureEffective;
  }, [featureEffective]);

  useLayoutEffect(() => {
    disabledRef.current = disabled;
  }, [disabled]);

  useLayoutEffect(() => {
    isOpenRef.current = isOpen;
  }, [isOpen]);

  const cancelInFlightResolve = useCallback(() => {
    resolveSeqRef.current += 1;
    setResolvingId(null);
    setResolveErrorKey(null);
  }, []);

  const closeDropdown = useCallback((restoreFocus = false) => {
    openGenerationRef.current += 1;
    resolveSeqRef.current += 1;
    setOpen(false);
    setSearchQuery('');
    setResolvingId(null);
    setResolveErrorKey(null);
    setHighlightedIndex(-1);
    if (restoreFocus && isMountedRef.current) {
      triggerRef.current?.focus();
    }
  }, []);

  // Invalidate any pending resolve whenever the controlled `value` transitions
  // (including A -> B -> A across commits).
  useLayoutEffect(() => {
    valueRef.current = value;
    if (prevValueRef.current !== value) {
      prevValueRef.current = value;
      valueVersionRef.current += 1;
      resolveSeqRef.current += 1;
      setResolvingId(null);
      setResolveErrorKey(null);
    }
  }, [value]);

  // Reset in-memory directory cache and pending operations when the authority
  // API instance changes (auth/session switch or feature revision bump).
  useLayoutEffect(() => {
    if (prevApiRef.current !== api) {
      prevApiRef.current = api;
      listSeqRef.current += 1;
      resolveSeqRef.current += 1;
      openGenerationRef.current += 1;
      setOpen(false);
      setSearchQuery('');
      setItems([]);
      setLoadedForApi(null);
      setLoadingList(false);
      setListErrorKey(null);
      setResolvingId(null);
      setResolveErrorKey(null);
      setHighlightedIndex(-1);
    }
  }, [api]);

  // Close and cancel when disabled, feature becomes inactive, or route parks offscreen.
  useLayoutEffect(() => {
    if (!canInteract && (open || loadingList || resolvingId !== null || resolveErrorKey !== null)) {
      openGenerationRef.current += 1;
      listSeqRef.current += 1;
      resolveSeqRef.current += 1;
      setOpen(false);
      setSearchQuery('');
      setLoadingList(false);
      setResolvingId(null);
      setResolveErrorKey(null);
      setHighlightedIndex(-1);
    }
  }, [canInteract, loadingList, open, resolveErrorKey, resolvingId]);

  const fetchDirectory = useCallback(async (targetApi: ProxyDirectoryApi) => {
    const seq = ++listSeqRef.current;
    // Never offer an earlier snapshot while reopening or refreshing a picker.
    setLoadedForApi(null);
    setLoadingList(true);
    setListErrorKey(null);
    try {
      const snapshot = await targetApi.list();
      if (
        !isMountedRef.current ||
        !isRouteActiveRef.current ||
        !featureEffectiveRef.current ||
        apiRef.current !== targetApi ||
        listSeqRef.current !== seq
      ) {
        return;
      }
      setItems(snapshot.items);
      setLoadedForApi(targetApi);
    } catch (err) {
      if (
        !isMountedRef.current ||
        !isRouteActiveRef.current ||
        !featureEffectiveRef.current ||
        apiRef.current !== targetApi ||
        listSeqRef.current !== seq
      ) {
        return;
      }
      setListErrorKey(getSanitizedErrorKey(err, 'labs.proxy_directory.errors.load_failed'));
    } finally {
      if (isMountedRef.current && apiRef.current === targetApi && listSeqRef.current === seq) {
        setLoadingList(false);
      }
    }
  }, []);

  const openDropdown = useCallback(() => {
    if (!api || !featureEffective || disabled || !isRouteActive) return;
    if (typeof document !== 'undefined') {
      document.dispatchEvent(new CustomEvent(COMBOBOX_OPEN_EVENT, { detail: instanceId }));
    }
    openGenerationRef.current += 1;
    setResolveErrorKey(null);
    setResolvingId(null);
    setSearchQuery('');
    setOpen(true);
    setHighlightedIndex(0);
    void fetchDirectory(api);
  }, [api, disabled, featureEffective, fetchDirectory, instanceId, isRouteActive]);

  const handleToggleOpen = useCallback(() => {
    if (isOpen) {
      closeDropdown(false);
      return;
    }
    openDropdown();
  }, [closeDropdown, isOpen, openDropdown]);

  const handleRefreshList = useCallback(() => {
    if (!api || !canInteract) return;
    void fetchDirectory(api);
  }, [api, canInteract, fetchDirectory]);

  // Close when another combobox opens.
  useEffect(() => {
    if (typeof document === 'undefined') return;
    const handlePeerOpen = (event: Event) => {
      const peerId = (event as CustomEvent<string>).detail;
      if (peerId !== instanceId && isOpenRef.current) {
        closeDropdown(false);
      }
    };
    document.addEventListener(COMBOBOX_OPEN_EVENT, handlePeerOpen);
    return () => document.removeEventListener(COMBOBOX_OPEN_EVENT, handlePeerOpen);
  }, [closeDropdown, instanceId]);

  // Close on outside mousedown.
  useEffect(() => {
    if (!isOpen || typeof document === 'undefined') return;
    const handleOutside = (event: MouseEvent) => {
      const target = event.target as Node;
      if (triggerRef.current?.contains(target) || dropdownRef.current?.contains(target)) {
        return;
      }
      closeDropdown(false);
    };
    document.addEventListener('mousedown', handleOutside);
    return () => document.removeEventListener('mousedown', handleOutside);
  }, [closeDropdown, isOpen]);

  // Escape stops propagation so enclosing modals remain open when closing the picker.
  useEffect(() => {
    if (!isOpen || typeof document === 'undefined') return;
    const handleGlobalEscape = (event: globalThis.KeyboardEvent) => {
      if (event.key !== 'Escape') return;
      event.preventDefault();
      event.stopPropagation();
      event.stopImmediatePropagation?.();
      closeDropdown(true);
    };
    document.addEventListener('keydown', handleGlobalEscape, true);
    return () => document.removeEventListener('keydown', handleGlobalEscape, true);
  }, [closeDropdown, isOpen]);

  const updateDropdownStyle = useCallback(() => {
    if (!triggerRef.current) return;
    setDropdownStyle(resolveDropdownStyle(triggerRef.current));
  }, []);

  const scheduleDropdownStyleUpdate = useCallback(() => {
    if (typeof window === 'undefined') return;
    if (rafRef.current !== null) {
      window.cancelAnimationFrame(rafRef.current);
    }
    rafRef.current = window.requestAnimationFrame(() => {
      rafRef.current = null;
      updateDropdownStyle();
    });
  }, [updateDropdownStyle]);

  useLayoutEffect(() => {
    if (!isOpen) {
      if (rafRef.current !== null && typeof window !== 'undefined') {
        window.cancelAnimationFrame(rafRef.current);
        rafRef.current = null;
      }
      return;
    }
    updateDropdownStyle();
    if (typeof window === 'undefined') return;
    window.addEventListener('resize', scheduleDropdownStyleUpdate);
    window.addEventListener('scroll', scheduleDropdownStyleUpdate, true);
    return () => {
      window.removeEventListener('resize', scheduleDropdownStyleUpdate);
      window.removeEventListener('scroll', scheduleDropdownStyleUpdate, true);
      if (rafRef.current !== null) {
        window.cancelAnimationFrame(rafRef.current);
        rafRef.current = null;
      }
    };
  }, [isOpen, scheduleDropdownStyleUpdate, updateDropdownStyle]);

  useEffect(() => {
    if (isOpen) {
      searchInputRef.current?.focus();
    }
  }, [isOpen]);

  const handleManualHostEvent = useCallback(() => {
    manualEditVersionRef.current += 1;
    if (resolvingId !== null || resolveErrorKey !== null) {
      cancelInFlightResolve();
    } else {
      resolveSeqRef.current += 1;
    }
  }, [cancelInFlightResolve, resolveErrorKey, resolvingId]);

  const handleStandaloneInputChange = useCallback(
    (nextValue: string) => {
      manualEditVersionRef.current += 1;
      cancelInFlightResolve();
      onChangeRef.current(nextValue);
    },
    [cancelInFlightResolve]
  );

  // Only offer enabled entries from the directory loaded for the current API instance.
  const activeItems = useMemo(
    () => (loadedForApi === api && api ? items.filter((item) => item.enabled) : []),
    [api, items, loadedForApi]
  );

  const filteredDirectoryItems = useMemo(
    () => activeItems.filter((item) => matchesProxyDirectoryQuery(item, searchQuery)),
    [activeItems, searchQuery]
  );

  const matchedItem = useMemo(() => {
    const trimmed = value.trim();
    if (!trimmed) return null;
    return activeItems.find((item) => !item.has_credentials && item.display_url === trimmed) ?? null;
  }, [activeItems, value]);

  const choices = useMemo<ComboboxChoice[]>(() => {
    const list: ComboboxChoice[] = [];
    if (allowDirect) {
      list.push({ kind: 'direct', key: 'quick:direct', disabled: false });
    }
    if (allowEmptyGlobalFallback) {
      list.push({ kind: 'clear', key: 'quick:clear', disabled: false });
    }
    for (const item of filteredDirectoryItems) {
      const blockedByGlobalRule =
        !allowCredentials && (item.has_credentials || !item.global_compatible);
      list.push({
        kind: 'item',
        key: `item:${item.id}`,
        item,
        disabled: blockedByGlobalRule,
        requiresResolve: item.has_credentials,
      });
    }
    return list;
  }, [allowCredentials, allowDirect, allowEmptyGlobalFallback, filteredDirectoryItems]);

  const handleSelectChoice = useCallback(
    async (choice: ComboboxChoice) => {
      if (choice.disabled || !canInteract) return;

      if (choice.kind === 'direct') {
        closeDropdown(true);
        onChangeRef.current('direct');
        return;
      }

      if (choice.kind === 'clear') {
        closeDropdown(true);
        onChangeRef.current('');
        return;
      }

      if (!isOpen || loadingList || loadedForApi !== api) return;

      if (!choice.requiresResolve) {
        closeDropdown(true);
        onChangeRef.current(choice.item.display_url);
        return;
      }

      if (!api || !allowCredentials) return;

      const reqSeq = ++resolveSeqRef.current;
      const reqApi = api;
      const startValue = valueRef.current;
      const startValueVersion = valueVersionRef.current;
      const startManualEditVersion = manualEditVersionRef.current;
      const startOpenGeneration = openGenerationRef.current;

      setResolvingId(choice.item.id);
      setResolveErrorKey(null);

      try {
        const resolvedUrl = await reqApi.resolve(choice.item.id);
        if (
          !isMountedRef.current ||
          !isRouteActiveRef.current ||
          !featureEffectiveRef.current ||
          disabledRef.current ||
          !isOpenRef.current ||
          openGenerationRef.current !== startOpenGeneration ||
          resolveSeqRef.current !== reqSeq ||
          apiRef.current !== reqApi ||
          valueVersionRef.current !== startValueVersion ||
          manualEditVersionRef.current !== startManualEditVersion ||
          valueRef.current !== startValue
        ) {
          return;
        }
        if (typeof resolvedUrl !== 'string' || resolvedUrl.trim().length === 0) {
          setResolvingId(null);
          setResolveErrorKey('labs.proxy_directory.errors.resolve_failed');
          return;
        }
        closeDropdown(true);
        onChangeRef.current(resolvedUrl);
      } catch (err) {
        if (
          !isMountedRef.current ||
          !isRouteActiveRef.current ||
          !featureEffectiveRef.current ||
          disabledRef.current ||
          !isOpenRef.current ||
          openGenerationRef.current !== startOpenGeneration ||
          resolveSeqRef.current !== reqSeq ||
          apiRef.current !== reqApi ||
          valueVersionRef.current !== startValueVersion ||
          manualEditVersionRef.current !== startManualEditVersion ||
          valueRef.current !== startValue
        ) {
          return;
        }
        setResolvingId(null);
        setResolveErrorKey(getSanitizedErrorKey(err, 'labs.proxy_directory.errors.resolve_failed'));
      }
    },
    [allowCredentials, api, canInteract, closeDropdown, isOpen, loadedForApi, loadingList]
  );

  const findNextEnabledIndex = useCallback(
    (startIndex: number, direction: 1 | -1): number => {
      if (choices.length === 0) return -1;
      for (let step = 1; step <= choices.length; step += 1) {
        const candidateIndex = (startIndex + direction * step + choices.length) % choices.length;
        if (!choices[candidateIndex].disabled) {
          return candidateIndex;
        }
      }
      return -1;
    },
    [choices]
  );

  const handleSearchKeyDown = useCallback(
    (event: KeyboardEvent<HTMLInputElement>) => {
      if (event.key === 'ArrowDown') {
        event.preventDefault();
        setHighlightedIndex((prev) => findNextEnabledIndex(prev < 0 ? -1 : prev, 1));
        return;
      }
      if (event.key === 'ArrowUp') {
        event.preventDefault();
        setHighlightedIndex((prev) => findNextEnabledIndex(prev < 0 ? 0 : prev, -1));
        return;
      }
      if (event.key === 'Enter') {
        event.preventDefault();
        const choice = choices[highlightedIndex];
        if (choice && !choice.disabled && resolvingId === null) {
          void handleSelectChoice(choice);
        }
        return;
      }
      if (event.key === 'Escape') {
        event.preventDefault();
        event.stopPropagation();
        closeDropdown(true);
        return;
      }
      if (event.key === 'Tab') {
        closeDropdown(true);
      }
    },
    [choices, closeDropdown, findNextEnabledIndex, handleSelectChoice, highlightedIndex, resolvingId]
  );

  const handleTriggerKeyDown = useCallback(
    (event: KeyboardEvent<HTMLButtonElement>) => {
      if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
        event.preventDefault();
        if (!isOpen) {
          openDropdown();
        }
      } else if (event.key === 'Escape' && isOpen) {
        event.preventDefault();
        event.stopPropagation();
        closeDropdown(true);
      }
    },
    [closeDropdown, isOpen, openDropdown]
  );

  const activeChoice = highlightedIndex >= 0 ? choices[highlightedIndex] : undefined;
  const activeOptionId = activeChoice ? `${instanceId}-opt-${highlightedIndex}` : undefined;
  const maskStandalone = hasInlineCredentials(value);

  const quickChoices = choices.filter((choice) => choice.kind !== 'item');
  const itemChoices = choices.filter(
    (choice): choice is Extract<ComboboxChoice, { kind: 'item' }> => choice.kind === 'item'
  );

  const dropdownContent = isOpen ? (
    <div
      ref={dropdownRef}
      className={styles.dropdown}
      style={dropdownStyle ?? { zIndex: DROPDOWN_Z_INDEX }}
      data-testid="proxy-combobox-dropdown"
    >
      <div className={styles.dropdownHeader}>
        <div className={styles.searchWrap}>
          <span className={styles.searchIcon} aria-hidden="true">
            <IconSearch size={14} />
          </span>
          <input
            ref={searchInputRef}
            id={searchInputId}
            type="text"
            role="combobox"
            aria-expanded="true"
            aria-controls={listboxId}
            aria-activedescendant={activeOptionId}
            aria-autocomplete="list"
            aria-label={t('labs.proxy_directory.combobox.search_aria')}
            className={`input ${styles.searchInput}`}
            value={searchQuery}
            onChange={(event) => {
              setSearchQuery(event.target.value);
              setHighlightedIndex(0);
            }}
            onKeyDown={handleSearchKeyDown}
            placeholder={t('labs.proxy_directory.combobox.search_placeholder')}
            autoComplete="off"
            spellCheck={false}
            data-testid="proxy-combobox-search"
          />
        </div>
        <button
          type="button"
          className={styles.headerIconBtn}
          onClick={handleRefreshList}
          disabled={loadingList || resolvingId !== null}
          aria-label={t('labs.proxy_directory.combobox.refresh')}
          title={t('labs.proxy_directory.combobox.refresh')}
          data-testid="proxy-combobox-refresh"
        >
          <IconRefreshCw size={14} />
        </button>
        <button
          type="button"
          className={styles.headerIconBtn}
          onClick={() => closeDropdown(true)}
          aria-label={t('labs.proxy_directory.combobox.close')}
          title={t('labs.proxy_directory.combobox.close')}
          data-testid="proxy-combobox-close"
        >
          <IconX size={14} />
        </button>
      </div>

      {loadingList ? (
        <div className={styles.statusLine} role="status" data-testid="proxy-combobox-loading">
          <span className="loading-spinner" aria-hidden="true" />
          <span>{t('labs.proxy_directory.combobox.loading')}</span>
        </div>
      ) : null}

      {resolvingId !== null ? (
        <div className={styles.statusLine} role="status" data-testid="proxy-combobox-resolving">
          <span className="loading-spinner" aria-hidden="true" />
          <span>{t('labs.proxy_directory.combobox.resolving')}</span>
        </div>
      ) : null}

      {listErrorKey ? (
        <div className={styles.errorLine} role="alert" data-testid="proxy-combobox-list-error">
          <IconTriangleAlert size={14} aria-hidden="true" />
          <span>{t(listErrorKey)}</span>
        </div>
      ) : null}

      {resolveErrorKey ? (
        <div className={styles.errorLine} role="alert" data-testid="proxy-combobox-resolve-error">
          <IconTriangleAlert size={14} aria-hidden="true" />
          <span>{t(resolveErrorKey)}</span>
        </div>
      ) : null}

      <div
        id={listboxId}
        role="listbox"
        className={styles.listbox}
        data-testid="proxy-combobox-listbox"
      >
        {quickChoices.length > 0 ? (
          <>
            <div className={styles.groupLabel}>{t('labs.proxy_directory.combobox.quick_group')}</div>
            {quickChoices.map((choice, index) => {
          const isSelected =
            choice.kind === 'direct' ? value.trim() === 'direct' : value.trim() === '';
          const isHighlighted = highlightedIndex === index;
          const optionId = `${instanceId}-opt-${index}`;
          return (
            <button
              key={choice.key}
              id={optionId}
              type="button"
              role="option"
              aria-selected={isSelected}
              aria-disabled={false}
              className={[
                styles.option,
                isHighlighted ? styles.optionHighlighted : '',
                isSelected ? styles.optionSelected : '',
              ]
                .filter(Boolean)
                .join(' ')}
              onMouseEnter={() => setHighlightedIndex(index)}
              onClick={() => void handleSelectChoice(choice)}
              data-testid={
                choice.kind === 'direct'
                  ? 'proxy-combobox-option-direct'
                  : 'proxy-combobox-option-clear'
              }
            >
              <div className={styles.optionTop}>
                <span className={styles.optionTitle}>
                  {choice.kind === 'direct'
                    ? t('labs.proxy_directory.combobox.direct_label')
                    : t('labs.proxy_directory.combobox.clear_global_label')}
                </span>
                {isSelected ? <IconCheck size={14} aria-hidden="true" /> : null}
              </div>
              <span className={styles.optionMeta}>
                {choice.kind === 'direct'
                  ? t('labs.proxy_directory.combobox.direct_desc')
                  : t('labs.proxy_directory.combobox.clear_global_desc')}
              </span>
            </button>
          );
        })}
          </>
        ) : null}

        <div className={styles.groupLabel}>{t('labs.proxy_directory.combobox.directory_group')}</div>
        {itemChoices.length === 0 && !loadingList ? (
          <div className={styles.emptyText} data-testid="proxy-combobox-empty">
            {t('labs.proxy_directory.combobox.empty')}
          </div>
        ) : (
          itemChoices.map((choice, itemOffset) => {
            const index = quickChoices.length + itemOffset;
            const { item } = choice;
            const isSelected = !item.has_credentials && value.trim() === item.display_url;
            const isHighlighted = highlightedIndex === index;
            const isResolvingThis = resolvingId === item.id;
            const optionId = `${instanceId}-opt-${index}`;
            return (
              <button
                key={choice.key}
                id={optionId}
                type="button"
                role="option"
                aria-selected={isSelected}
                aria-disabled={choice.disabled}
                disabled={choice.disabled}
                className={[
                  styles.option,
                  isHighlighted && !choice.disabled ? styles.optionHighlighted : '',
                  isSelected ? styles.optionSelected : '',
                  choice.disabled ? styles.optionDisabled : '',
                ]
                  .filter(Boolean)
                  .join(' ')}
                onMouseEnter={() => {
                  if (!choice.disabled) setHighlightedIndex(index);
                }}
                onClick={() => void handleSelectChoice(choice)}
                data-testid={`proxy-combobox-option-${item.id}`}
              >
                <div className={styles.optionTop}>
                  <span className={styles.optionTitle}>
                    {item.has_credentials ? <IconKey size={12} aria-hidden="true" /> : null}
                    {item.name}
                  </span>
                  {isResolvingThis ? (
                    <span className="loading-spinner" aria-hidden="true" />
                  ) : isSelected ? (
                    <IconCheck size={14} aria-hidden="true" />
                  ) : null}
                </div>
                <span className={styles.optionUrl}>{item.display_url}</span>
                {choice.disabled ? (
                  <span className={`${styles.optionMeta} ${styles.optionMetaWarn}`}>
                    {t('labs.proxy_directory.combobox.credentials_not_allowed')}
                  </span>
                ) : item.has_credentials ? (
                  <span className={styles.optionMeta}>
                    {t('labs.proxy_directory.combobox.has_credentials')}
                  </span>
                ) : null}
              </button>
            );
          })
        )}
      </div>
    </div>
  ) : null;

  return (
    <div className={styles.root} data-testid="proxy-url-combobox">
      {hostFallback !== undefined ? (
        <div
          className={styles.hostFallback}
          onInputCapture={handleManualHostEvent}
          onChangeCapture={handleManualHostEvent}
        >
          {hostFallback}
        </div>
      ) : (
        <Input
          label={label}
          hint={helperText}
          error={error}
          value={value}
          onChange={(event) => handleStandaloneInputChange(event.target.value)}
          placeholder={placeholder}
          disabled={disabled}
          type={maskStandalone ? 'password' : 'text'}
          autoComplete={maskStandalone ? 'new-password' : 'off'}
          spellCheck={false}
        />
      )}

      {api && featureEffective ? (
        <div className={styles.pickerBar}>
          <button
            ref={triggerRef}
            type="button"
            className={styles.trigger}
            onClick={handleToggleOpen}
            onKeyDown={handleTriggerKeyDown}
            disabled={disabled || !isRouteActive}
            aria-haspopup="listbox"
            aria-expanded={isOpen}
            aria-controls={isOpen ? listboxId : undefined}
            aria-label={t('labs.proxy_directory.combobox.open_picker_aria')}
            data-testid="proxy-combobox-trigger"
          >
            <span className={styles.triggerLabel}>
              {t('labs.proxy_directory.combobox.open_picker')}
            </span>
            <span className={styles.triggerIcon} aria-hidden="true">
              <IconChevronDown size={13} />
            </span>
          </button>

          {matchedItem ? (
            <span className={styles.matchedChip} data-testid="proxy-combobox-matched-badge">
              {t('labs.proxy_directory.combobox.matched_badge', { name: matchedItem.name })}
            </span>
          ) : null}
        </div>
      ) : null}

      {dropdownContent
        ? typeof document !== 'undefined'
          ? createPortal(dropdownContent, document.body)
          : dropdownContent
        : null}
    </div>
  );
}

export function ProxyUrlCombobox(props: ProxyUrlComboboxProps) {
  const api = useProxyDirectoryApi();
  return <ProxyUrlComboboxInner {...props} api={api} featureEffective={Boolean(api)} />;
}

export default function ProxyUrlComboboxSlot({
  featureState,
  fallback,
  slotProps,
}: LabSlotRenderProps) {
  const api = useProxyDirectoryApi();
  if (__PANEL_LITE__ || !featureState.effective || !api) {
    return <>{fallback}</>;
  }
  return (
    <ProxyUrlComboboxInner
      {...(slotProps as unknown as ProxyUrlComboboxProps)}
      hostFallback={fallback}
      api={api}
      featureEffective={featureState.effective}
    />
  );
}
