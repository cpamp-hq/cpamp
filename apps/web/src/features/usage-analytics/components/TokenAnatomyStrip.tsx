import { useMemo, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { SegmentedTabs, type SegmentedTabItem } from '@/components/ui/SegmentedTabs';
import { UNAVAILABLE_COST_DISPLAY, formatCompactNumber } from '@/utils/usage';
import type { CubeTokenAnatomy, TokenAnatomySegmentKey } from '../model/cubePivot';
import type { UsageTokenAnatomyScope } from '../model/types';
import styles from '../UsageAnalyticsPage.module.scss';

export interface TokenAnatomyStripProps {
  anatomy: CubeTokenAnatomy;
  scope: UsageTokenAnatomyScope;
  onScopeChange: (scope: UsageTokenAnatomyScope) => void;
  compact?: boolean;
  embedded?: boolean;
  cacheSavingsLabel?: string | null;
  onOpenEfficiencyTab?: () => void;
}

const SEGMENT_CLASS_MAP: Record<TokenAnatomySegmentKey, string> = {
  cacheRead: styles.anatomySegCacheRead,
  cacheWrite: styles.anatomySegCacheWrite,
  uncachedInput: styles.anatomySegUncachedInput,
  regularOutput: styles.anatomySegRegularOutput,
  reasoningOutput: styles.anatomySegReasoningOutput,
};

export function TokenAnatomyStrip({
  anatomy,
  scope,
  onScopeChange,
  compact = false,
  embedded = false,
  cacheSavingsLabel = null,
  onOpenEfficiencyTab,
}: TokenAnatomyStripProps) {
  const { t } = useTranslation();
  const [activeKey, setActiveKey] = useState<TokenAnatomySegmentKey | null>(null);

  const scopeItems = useMemo<ReadonlyArray<SegmentedTabItem<UsageTokenAnatomyScope>>>(
    () => [
      { id: 'all', label: t('usage_analytics.anatomy_scope_all') },
      { id: 'net', label: t('usage_analytics.anatomy_scope_net') },
    ],
    [t]
  );

  const visibleSegments = useMemo(
    () =>
      anatomy.segments
        .filter((segment) => (scope === 'net' ? segment.key !== 'cacheRead' : true))
        .map((segment) => ({
          ...segment,
          share: scope === 'net' ? segment.shareNet : segment.shareAll,
        })),
    [anatomy.segments, scope]
  );

  const activeTotal = scope === 'net' ? anatomy.netTokens : anatomy.totalWithCache;
  const inputDenom = anatomy.cacheRead + anatomy.uncachedInput + anatomy.cacheWrite;
  const outputDenom = anatomy.regularOutput + anatomy.reasoningOutput;
  const cacheHitText =
    inputDenom > 0 ? `${(anatomy.cacheHitRate * 100).toFixed(1)}%` : UNAVAILABLE_COST_DISPLAY;
  const reasoningShareText =
    outputDenom > 0 ? `${(anatomy.reasoningShare * 100).toFixed(1)}%` : UNAVAILABLE_COST_DISPLAY;

  const isDimmed = (key: TokenAnatomySegmentKey): string | undefined =>
    activeKey !== null && activeKey !== key ? 'true' : undefined;
  const isHighlighted = (key: TokenAnatomySegmentKey): string | undefined =>
    activeKey === key ? 'true' : undefined;

  const barNode = (
    <div
      className={styles.anatomyBar}
      role="img"
      aria-label={t('usage_analytics.token_anatomy_title')}
    >
      {activeTotal > 0 ? (
        visibleSegments.map((segment) =>
          segment.tokens > 0 ? (
            <div
              key={segment.key}
              className={[styles.anatomyBarSegment, SEGMENT_CLASS_MAP[segment.key]].join(' ')}
              style={{ width: `${Math.max(segment.share * 100, 1.2)}%` }}
              data-dimmed={isDimmed(segment.key)}
              data-active={isHighlighted(segment.key)}
              onPointerEnter={() => setActiveKey(segment.key)}
              title={`${t(`usage_analytics.anatomy_${segment.key}`)}: ${formatCompactNumber(
                segment.tokens
              )} (${(segment.share * 100).toFixed(1)}%)`}
            />
          ) : null
        )
      ) : (
        <div className={styles.anatomyBarEmpty} />
      )}
    </div>
  );

  return (
    <section
      className={[
        styles.panelCard,
        styles.anatomyCard,
        compact ? styles.anatomyCompactCard : '',
        embedded ? styles.anatomyEmbedded : '',
      ]
        .filter(Boolean)
        .join(' ')}
      data-testid="token-anatomy-strip"
      onPointerLeave={() => setActiveKey(null)}
    >
      <div className={styles.panelHeader}>
        <div className={styles.anatomyTitleRow}>
          <h2 className={styles.panelTitle}>{t('usage_analytics.token_anatomy_title')}</h2>
          <span
            className={styles.anatomyScopeTotal}
            title={scope === 'net' ? t('usage_analytics.anatomy_net_scope_hint') : undefined}
          >
            {t('usage_analytics.token_anatomy_scope_total', {
              total: formatCompactNumber(activeTotal),
            })}
            {scope === 'net' ? ` · ${t('usage_analytics.anatomy_net_excl_cache_read')}` : ''}
          </span>
        </div>
        <div className={styles.panelActions}>
          <div className={styles.anatomyCallouts}>
            <span
              className={styles.anatomyStatPill}
              title={t('usage_analytics.cache_hit_rate_hint')}
              data-testid="anatomy-cache-hit-rate"
            >
              {t('usage_analytics.cache_hit_rate')}: <strong>{cacheHitText}</strong>
            </span>
            <span
              className={styles.anatomyStatPill}
              title={t('usage_analytics.reasoning_share_hint')}
              data-testid="anatomy-reasoning-share"
            >
              {t('usage_analytics.reasoning_share')}: <strong>{reasoningShareText}</strong>
            </span>
            {!compact && cacheSavingsLabel && onOpenEfficiencyTab ? (
              <button
                type="button"
                className={styles.anatomyActionLink}
                data-testid="anatomy-cache-savings-link"
                onClick={onOpenEfficiencyTab}
              >
                {cacheSavingsLabel}
              </button>
            ) : null}
          </div>
          <SegmentedTabs
            ariaLabel={t('usage_analytics.anatomy_scope_aria_label')}
            items={scopeItems}
            activeTab={scope}
            onChange={(next) => {
              setActiveKey(null);
              onScopeChange(next);
            }}
            variant="joined"
            roleMode="group"
            size="sm"
            responsiveFullWidth={false}
          />
        </div>
      </div>

      {embedded ? <div className={styles.breakdownVisualStage}>{barNode}</div> : barNode}

      {embedded ? (
        <div className={styles.breakdownStatGrid}>
          {visibleSegments.map((segment) => (
            <div
              key={segment.key}
              className={styles.breakdownStatCell}
              tabIndex={0}
              data-dimmed={isDimmed(segment.key)}
              data-active={isHighlighted(segment.key)}
              onPointerEnter={() => setActiveKey(segment.key)}
              onFocus={() => setActiveKey(segment.key)}
              onBlur={() => setActiveKey(null)}
              title={t(`usage_analytics.anatomy_${segment.key}`)}
            >
              <div className={styles.breakdownStatHead}>
                <span
                  className={[styles.breakdownDot, SEGMENT_CLASS_MAP[segment.key]].join(' ')}
                  aria-hidden="true"
                />
                <span className={styles.breakdownStatName}>
                  {t(`usage_analytics.anatomy_${segment.key}`)}
                </span>
              </div>
              <div className={styles.breakdownStatNums}>
                <strong className={styles.breakdownStatVal}>
                  {formatCompactNumber(segment.tokens)}
                </strong>
                <span className={styles.breakdownStatPct}>
                  {activeTotal > 0
                    ? `${(segment.share * 100).toFixed(1)}%`
                    : UNAVAILABLE_COST_DISPLAY}
                </span>
              </div>
            </div>
          ))}
        </div>
      ) : (
        <div
          className={[styles.anatomyLegend, compact ? styles.anatomyLegendCompact : '']
            .filter(Boolean)
            .join(' ')}
        >
          {visibleSegments.map((segment) => (
            <div
              key={segment.key}
              className={styles.anatomyLegendItem}
              tabIndex={0}
              data-dimmed={isDimmed(segment.key)}
              data-active={isHighlighted(segment.key)}
              onPointerEnter={() => setActiveKey(segment.key)}
              onFocus={() => setActiveKey(segment.key)}
              onBlur={() => setActiveKey(null)}
            >
              <span
                className={[styles.anatomySwatch, SEGMENT_CLASS_MAP[segment.key]].join(' ')}
                aria-hidden="true"
              />
              <span className={styles.anatomyLegendLabel}>
                {t(`usage_analytics.anatomy_${segment.key}`)}
              </span>
              <strong className={styles.anatomyLegendValue}>
                {formatCompactNumber(segment.tokens)}
              </strong>
              <span className={styles.anatomyLegendPct}>
                {activeTotal > 0
                  ? `${(segment.share * 100).toFixed(1)}%`
                  : UNAVAILABLE_COST_DISPLAY}
              </span>
            </div>
          ))}
        </div>
      )}
    </section>
  );
}
