import { useCallback, useEffect, useId, useLayoutEffect, useRef, useState, type CSSProperties } from 'react';
import { createPortal } from 'react-dom';
import { useTranslation } from 'react-i18next';
import type { AnalyticsSessionRow } from '@/services/api/usageService';
import { compactMoney, money, rate } from '../model/sessionFormat';
import styles from './SessionsTab.module.scss';

const POPOVER_MARGIN = 12;
const POPOVER_OFFSET = 8;

interface SessionCostCellProps {
  row: AnalyticsSessionRow;
}

export function SessionCostCell({ row }: SessionCostCellProps) {
  const { t } = useTranslation();
  const popoverId = useId();
  const triggerRef = useRef<HTMLButtonElement>(null);
  const popoverRef = useRef<HTMLDivElement>(null);
  const closeTimerRef = useRef<number | null>(null);

  const [hovered, setHovered] = useState(false);
  const [focused, setFocused] = useState(false);
  const [pinned, setPinned] = useState(false);
  const [popoverStyle, setPopoverStyle] = useState<CSSProperties | null>(null);
  const totalCost = row.inclusive.cost_usd;
  const ownCost = row.own.requests === 0 ? 0 : row.own.cost_usd;
  const ownPricedOrEmpty =
    row.own.requests === 0 ||
    (row.own.priced_requests === row.own.requests && row.own.cost_usd !== null);
  const fullyPriced =
    row.inclusive.requests > 0 &&
    row.inclusive.priced_requests === row.inclusive.requests &&
    totalCost !== null &&
    ownPricedOrEmpty &&
    ownCost !== null;
  const isPartialPrice = row.inclusive.priced_requests < row.inclusive.requests;
  const hasChildren = row.child_count > 0;
  const childCost = fullyPriced ? Math.max(0, totalCost - ownCost) : null;
  const hasStructuredSplit = fullyPriced && hasChildren;
  const hasPositiveSplit = hasStructuredSplit && totalCost > 0;
  const ownFraction = hasPositiveSplit ? Math.min(1, Math.max(0, ownCost / totalCost)) : null;
  const childFraction = ownFraction !== null ? Math.max(0, 1 - ownFraction) : null;

  const canInspect = fullyPriced && totalCost !== null;
  const isOpen = canInspect && (hovered || focused || pinned);

  const clearCloseTimer = useCallback(() => {
    if (closeTimerRef.current !== null && typeof window !== 'undefined') {
      window.clearTimeout(closeTimerRef.current);
      closeTimerRef.current = null;
    }
  }, []);

  const closePopover = useCallback(() => {
    clearCloseTimer();
    setHovered(false);
    setFocused(false);
    setPinned(false);
  }, [clearCloseTimer]);

  const scheduleHoverClose = useCallback(() => {
    clearCloseTimer();
    if (typeof window === 'undefined') {
      setHovered(false);
      return;
    }
    closeTimerRef.current = window.setTimeout(() => {
      closeTimerRef.current = null;
      setHovered(false);
    }, 80);
  }, [clearCloseTimer]);
  useEffect(() => clearCloseTimer, [clearCloseTimer]);

  const updatePosition = useCallback(() => {
    if (typeof window === 'undefined') return;
    const anchor = triggerRef.current;
    if (!anchor) return;
    const rect = anchor.getBoundingClientRect();
    const popRect = popoverRef.current?.getBoundingClientRect();
    const estimatedWidth = popRect?.width ?? 232;
    const estimatedHeight = popRect?.height ?? (hasStructuredSplit ? 104 : 74);

    const placeBelow =
      rect.top < estimatedHeight + POPOVER_MARGIN + POPOVER_OFFSET &&
      window.innerHeight - rect.bottom > rect.top;

    const rawLeft = rect.right - estimatedWidth;
    const clampedLeft = Math.min(
      Math.max(rawLeft, POPOVER_MARGIN),
      Math.max(POPOVER_MARGIN, window.innerWidth - estimatedWidth - POPOVER_MARGIN)
    );

    const top = placeBelow
      ? Math.min(
          rect.bottom + POPOVER_OFFSET,
          window.innerHeight - estimatedHeight - POPOVER_MARGIN
        )
      : Math.max(POPOVER_MARGIN, rect.top - estimatedHeight - POPOVER_OFFSET);

    setPopoverStyle({
      left: Math.round(clampedLeft),
      top: Math.round(top),
    });
  }, [hasStructuredSplit]);

  useLayoutEffect(() => {
    if (isOpen) {
      updatePosition();
    }
  }, [isOpen, updatePosition]);

  useEffect(() => {
    if (!isOpen || typeof window === 'undefined') return;

    const handleKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape') {
        event.stopPropagation();
        closePopover();
      }
    };

    const handlePointerDown = (event: PointerEvent) => {
      const target = event.target as Node | null;
      if (!target) return;
      if (triggerRef.current?.contains(target) || popoverRef.current?.contains(target)) {
        return;
      }
      closePopover();
    };

    const handleViewportChange = () => {
      closePopover();
    };

    window.addEventListener('keydown', handleKeyDown, true);
    window.addEventListener('pointerdown', handlePointerDown, true);
    window.addEventListener('scroll', handleViewportChange, true);
    window.addEventListener('resize', handleViewportChange);

    return () => {
      window.removeEventListener('keydown', handleKeyDown, true);
      window.removeEventListener('pointerdown', handlePointerDown, true);
      window.removeEventListener('scroll', handleViewportChange, true);
      window.removeEventListener('resize', handleViewportChange);
    };
  }, [closePopover, isOpen]);

  const rootLabel = t('usage_analytics.sessions_root_short');
  const childLabel = t('usage_analytics.sessions_child_short');

  return (
    <div role="cell" className={styles.cellCost}>
      <span className={styles.mobileMetricLabel}>{t('usage_analytics.sessions_cost')}</span>

      {canInspect ? (
        <button
          ref={triggerRef}
          type="button"
          className={styles.costTrigger}
          data-testid="session-cost-trigger"
          data-split={hasStructuredSplit ? 'true' : undefined}
          aria-expanded={isOpen}
          aria-describedby={isOpen ? popoverId : undefined}
          aria-label={`${t('usage_analytics.sessions_cost_inspect_aria')}: ${money(totalCost)}`}
          onClick={event => {
            event.stopPropagation();
            clearCloseTimer();
            if (pinned) {
              closePopover();
            } else {
              updatePosition();
              setPinned(true);
            }
          }}
          onKeyDown={event => {
            if (event.key === 'Escape') {
              event.stopPropagation();
              closePopover();
              return;
            }
            if (event.key === 'Enter' || event.key === ' ') {
              event.stopPropagation();
            }
          }}
          onMouseEnter={() => {
            clearCloseTimer();
            updatePosition();
            setHovered(true);
          }}
          onMouseLeave={scheduleHoverClose}
          onFocus={() => {
            clearCloseTimer();
            updatePosition();
            setFocused(true);
          }}
          onBlur={() => {
            setFocused(false);
            setPinned(false);
          }}
        >
          <strong className={styles.costValue}>{compactMoney(totalCost)}</strong>

          {hasStructuredSplit && ownCost !== null && childCost !== null ? (
            <>
              {hasPositiveSplit && ownFraction !== null && childFraction !== null ? (
                <div className={styles.rowBarTrack} aria-hidden="true">
                  {ownFraction > 0 ? (
                    <span className={styles.rowBarOwn} style={{ width: `${(ownFraction * 100).toFixed(1)}%` }} />
                  ) : null}
                  {childFraction > 0 ? (
                    <span className={styles.rowBarChild} style={{ width: `${(childFraction * 100).toFixed(1)}%` }} />
                  ) : null}
                </div>
              ) : null}
              <div className={styles.costSplitRow}>
                <span className={styles.costSplitItem}>
                  <span className={styles.costDotOwn} aria-hidden="true" />
                  <span>{rootLabel} {compactMoney(ownCost)}</span>
                </span>
                <span className={styles.costSplitItem}>
                  <span className={styles.costDotChild} aria-hidden="true" />
                  <span>{childLabel} {compactMoney(childCost)}</span>
                </span>
              </div>
            </>
          ) : null}
        </button>
      ) : (
        <>
          <strong className={styles.costValue} title={totalCost !== null ? money(totalCost) : undefined}>
            {compactMoney(totalCost)}
          </strong>
          {isPartialPrice ? (
            <small className={styles.partialPriceNote}>{t('usage_analytics.sessions_partial_price')}</small>
          ) : null}
        </>
      )}

      {isOpen && typeof document !== 'undefined'
        ? createPortal(
            <div
              ref={popoverRef}
              id={popoverId}
              role="tooltip"
              className={styles.costPopover}
              data-testid="session-cost-popover"
              style={popoverStyle ?? { left: -9999, top: -9999 }}
              onClick={event => event.stopPropagation()}
              onMouseEnter={() => {
                clearCloseTimer();
                setHovered(true);
              }}
              onMouseLeave={scheduleHoverClose}
            >
              <div className={styles.costPopoverHeader}>
                <span className={styles.costPopoverTitle}>{t('usage_analytics.sessions_cost_breakdown_title')}</span>
                <strong className={styles.costPopoverTotal}>{money(totalCost)}</strong>
              </div>
              {hasStructuredSplit && ownCost !== null && childCost !== null ? (
                <div className={styles.costPopoverList}>
                  <div className={styles.costPopoverRow}>
                    <span className={styles.costPopoverLabel}>
                      <span className={styles.costDotOwn} aria-hidden="true" />
                      <span>{rootLabel}</span>
                    </span>
                    <span className={styles.costPopoverMetrics}>
                      <strong>{money(ownCost)}</strong>
                      <span className={styles.costPopoverShare}>{ownFraction !== null ? rate(ownFraction) : '—'}</span>
                    </span>
                  </div>
                  <div className={styles.costPopoverRow}>
                    <span className={styles.costPopoverLabel}>
                      <span className={styles.costDotChild} aria-hidden="true" />
                      <span>{childLabel}</span>
                    </span>
                    <span className={styles.costPopoverMetrics}>
                      <strong>{money(childCost)}</strong>
                      <span className={styles.costPopoverShare}>{childFraction !== null ? rate(childFraction) : '—'}</span>
                    </span>
                  </div>
                </div>
              ) : (
                <div className={styles.costPopoverList}>
                  <div className={styles.costPopoverRow}>
                    <span className={styles.costPopoverLabel}>
                      <span className={styles.costDotOwn} aria-hidden="true" />
                      <span>{t('usage_analytics.sessions_standalone')}</span>
                    </span>
                    <span className={styles.costPopoverMetrics}>
                      <strong>{money(totalCost)}</strong>
                      <span className={styles.costPopoverShare}>{totalCost && totalCost > 0 ? rate(1) : '—'}</span>
                    </span>
                  </div>
                </div>
              )}
            </div>,
            document.body
          )
        : null}
    </div>
  );
}
