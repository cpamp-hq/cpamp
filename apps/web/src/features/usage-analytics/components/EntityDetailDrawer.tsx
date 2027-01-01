import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { useNavigate } from 'react-router-dom';
import {
  DRAWER_WIDTH,
  DrawerActionFooter,
  DrawerBodyShell,
  DrawerDefinitionList,
  DrawerDlRow,
  DrawerIdentityHeader,
  DrawerSectionCard,
  DrawerStatusPill,
  DrawerViewport,
} from '@/components/common/WorkspaceDrawer';
import { Button } from '@/components/ui/Button';
import { Drawer } from '@/components/ui/Drawer';
import {
  IconBot,
  IconChevronLeft,
  IconKey,
  IconModelCluster,
  IconSatellite,
  IconShieldCheck,
} from '@/components/ui/icons';
import { QuotaHistoryPanel } from '@/features/quota-history';
import { resolveQuotaHistoryTargetForCubeRow } from '../model/quotaHistoryTarget';
import type {
  AnalyticsClientCategoryRow,
  AnalyticsClientsResponse,
} from '@/services/api/usageService';
import {
  UNAVAILABLE_COST_DISPLAY,
  formatCompactNumber,
  formatDurationMs,
} from '@/utils/usage';
import { useThemeStore } from '@/stores';
import { resolveAnalyticsEntityIcon } from '../model/entityIcons';
import { formatUsageUsd, type CubeEntityRow } from '../model/cubePivot';
import {
  applyCredentialDrillFilters,
  buildMonitoringDetailUrl,
  canDrillToMonitoring,
  type MonitoringDetailUrlFilters,
} from '../model/drilldown';
import { maskApiKeyHash } from '../model/filters';
import type {
  UsageAnalyticsFiltersState,
  UsageAnalyticsRangeBounds,
  UsageCredentialDisplayContext,
  UsageTokenAnatomyScope,
} from '../model/types';
import { TokenAnatomyStrip } from './TokenAnatomyStrip';
import styles from '../UsageAnalyticsPage.module.scss';
export type EntityDrawerTarget =
  | { kind: 'cube'; row: CubeEntityRow; source?: 'rankings' | 'workbench' }
  | {
      kind: 'client';
      row: AnalyticsClientCategoryRow;
      coverage: AnalyticsClientsResponse['coverage'] | null;
    };

export interface EntityDetailDrawerProps {
  target: EntityDrawerTarget | null;
  onClose: () => void;
  bounds: UsageAnalyticsRangeBounds | null;
  activeFilters: UsageAnalyticsFiltersState;
  credentialDisplayContext?: UsageCredentialDisplayContext;
  pricingUnavailable: boolean;
  onNarrowFilter: (target: EntityDrawerTarget) => void;
  onInspectQuotaHistory?: (row: CubeEntityRow) => void;
  quotaHistoryApiBase?: string;
  quotaHistoryReady?: boolean;
}

export function EntityDetailDrawer({
  target,
  onClose,
  bounds,
  activeFilters,
  credentialDisplayContext,
  pricingUnavailable,
  onNarrowFilter,
  onInspectQuotaHistory,
  quotaHistoryApiBase,
  quotaHistoryReady = false,
}: EntityDetailDrawerProps) {
  const { t } = useTranslation();
  const navigate = useNavigate();
  const [anatomyScope, setAnatomyScope] = useState<UsageTokenAnatomyScope>('all');
  const bodyRef = useRef<HTMLDivElement | null>(null);
  const savedOverviewScrollTopRef = useRef(0);

  const targetIdentityKey = useMemo(() => {
    if (!target) return '';
    return target.kind === 'client' ? `client:${target.row.category}` : `cube:${target.row.id}`;
  }, [target]);

  const [subViewState, setSubViewState] = useState<{
    targetKey: string;
    view: 'overview' | 'quota_history';
  }>({ targetKey: '', view: 'overview' });

  const quotaHistoryTarget = useMemo(
    () =>
      target?.kind === 'cube'
        ? resolveQuotaHistoryTargetForCubeRow(target.row, credentialDisplayContext)
        : null,
    [credentialDisplayContext, target]
  );

  const canUseInlineQuotaHistory = Boolean(quotaHistoryTarget && quotaHistoryReady);
  const canOpenQuotaHistory = Boolean(
    quotaHistoryTarget && (quotaHistoryReady || onInspectQuotaHistory)
  );
  const inQuotaSubView =
    canUseInlineQuotaHistory &&
    subViewState.targetKey === targetIdentityKey &&
    subViewState.view === 'quota_history';

  const handleEnterQuotaSubView = useCallback(() => {
    if (!target || target.kind !== 'cube' || !quotaHistoryTarget) return;
    if (canUseInlineQuotaHistory) {
      savedOverviewScrollTopRef.current = bodyRef.current?.scrollTop ?? 0;
      setSubViewState({ targetKey: targetIdentityKey, view: 'quota_history' });
      if (bodyRef.current) {
        bodyRef.current.scrollTop = 0;
      }
      return;
    }
    onInspectQuotaHistory?.(target.row);
  }, [
    canUseInlineQuotaHistory,
    onInspectQuotaHistory,
    quotaHistoryTarget,
    target,
    targetIdentityKey,
  ]);

  const handleReturnToOverview = useCallback(() => {
    setSubViewState({ targetKey: targetIdentityKey, view: 'overview' });
    requestAnimationFrame(() => {
      if (bodyRef.current) {
        bodyRef.current.scrollTop = savedOverviewScrollTopRef.current;
      }
    });
  }, [targetIdentityKey]);

  useEffect(() => {
    if (!inQuotaSubView) return;
    const handleKeyDown = (event: KeyboardEvent) => {
      if (event.key !== 'Escape') return;
      event.preventDefault();
      event.stopImmediatePropagation();
      handleReturnToOverview();
    };
    window.addEventListener('keydown', handleKeyDown, true);
    return () => {
      window.removeEventListener('keydown', handleKeyDown, true);
    };
  }, [handleReturnToOverview, inQuotaSubView]);

  const drillFilters = useMemo<MonitoringDetailUrlFilters>(() => {
    const base: MonitoringDetailUrlFilters = applyCredentialDrillFilters(
      {
        model: activeFilters.model,
        apiKeyHash: activeFilters.apiKeyHash,
        apiKeyHashes: activeFilters.apiKeyHashes,
        apiKeyId: activeFilters.apiKeyId,
        provider: activeFilters.provider,
        authFile: activeFilters.authFile,
        clientCategory: activeFilters.clientCategory,
        status: activeFilters.status,
        searchQuery: activeFilters.searchQuery,
        minLatencyMs: activeFilters.minLatencyMs,
        cacheStatus: activeFilters.cacheStatus,
      },
      activeFilters.credential,
      credentialDisplayContext
    );
    if (!target) return base;
    if (target.kind === 'client') {
      return { ...base, clientCategory: target.row.category };
    }
    const { row } = target;
    if (row.dimension === 'model') {
      return { ...base, model: row.rawKey };
    }
    if (row.dimension === 'provider') {
      return { ...base, provider: row.rawKey };
    }
    if (row.dimension === 'apiKey') {
      return {
        ...base,
        apiKeyHash: row.rawKey || '__no_matching_api_key_id__',
        apiKeyHashes: undefined,
        apiKeyId: undefined,
      };
    }
    const credentialSpecific: MonitoringDetailUrlFilters = {
      ...(row.authIndex ? { authIndex: row.authIndex } : {}),
      ...(row.authFile ? { authFile: row.authFile } : {}),
      ...(!row.authIndex && !row.authFile && row.account ? { account: row.account } : {}),
    };
    if (!row.authIndex && !row.authFile && !row.account && row.rawKey) {
      // Preserve a pre-existing search query instead of silently replacing it
      // with the credential's free-text key.
      const baseSearch = String(base.searchQuery ?? '').trim();
      credentialSpecific.searchQuery =
        baseSearch && !baseSearch.toLowerCase().includes(row.rawKey.toLowerCase())
          ? `${baseSearch} ${row.rawKey}`
          : baseSearch || row.rawKey;
    }
    return {
      ...base,
      ...credentialSpecific,
    };
  }, [activeFilters, credentialDisplayContext, target]);

  const canDrill = useMemo(() => {
    if (!target) return false;
    if (target.kind === 'cube' && !target.row.canDrill) return false;
    return canDrillToMonitoring(drillFilters);
  }, [drillFilters, target]);

  const handleDrillToMonitoring = () => {
    if (!canDrill) return;
    const point = bounds
      ? { bucketMs: bounds.fromMs, bucketEndMs: bounds.toMs }
      : null;
    navigate(buildMonitoringDetailUrl(point, drillFilters));
    onClose();
  };

  const identityTitle = useMemo(() => {
    if (!target) return '';
    if (target.kind === 'client') {
      return t(`usage_analytics.client_category.${target.row.category}`, {
        defaultValue: target.row.category,
      });
    }
    return target.row.label;
  }, [t, target]);

  const resolvedTheme = useThemeStore((state) => state.resolvedTheme);
  const identityIcon = useMemo(() => {
    if (!target) return null;
    const brandSrc =
      target.kind === 'client'
        ? resolveAnalyticsEntityIcon(
            [target.row.category, identityTitle, ...(target.row.raw_prefixes ?? [])],
            resolvedTheme,
            'client'
          )
        : target.row.dimension === 'apiKey'
          ? null
          : resolveAnalyticsEntityIcon(
              target.row.dimension === 'credential'
                ? [target.row.provider, target.row.label, target.row.rawKey]
                : [target.row.label, target.row.rawKey],
              resolvedTheme,
              target.row.dimension
            );
    if (brandSrc) {
      return (
        <img
          src={brandSrc}
          alt=""
          aria-hidden="true"
          width={18}
          height={18}
          style={{ width: '18px', height: '18px', objectFit: 'contain' }}
        />
      );
    }
    if (target.kind === 'client') return <IconBot size={18} />;
    if (target.row.dimension === 'model') return <IconModelCluster size={18} />;
    if (target.row.dimension === 'provider') return <IconSatellite size={18} />;
    if (target.row.dimension === 'apiKey') return <IconKey size={18} />;
    return <IconShieldCheck size={18} />;
  }, [identityTitle, resolvedTheme, target]);

  const dimensionLabel = useMemo(() => {
    if (!target) return '';
    if (target.kind === 'client') return t('usage_analytics.filter_client_category');
    return t(`usage_analytics.dimension_${target.row.dimension}`);
  }, [t, target]);

  const successRate = target
    ? target.kind === 'client'
      ? Math.max(0, Math.min(1, (target.row.success_rate ?? 0) / 100))
      : target.row.successRate
    : 0;

  return (
    <Drawer
      open={Boolean(target)}
      onClose={onClose}
      bodyRef={bodyRef}
      width={DRAWER_WIDTH.LG}
      title={
        target ? (
          <DrawerIdentityHeader
            icon={identityIcon}
            iconBoxed
            title={identityTitle}
            titleTrailing={
              <DrawerStatusPill
                tone={successRate < 0.8 ? 'danger' : successRate >= 0.95 ? 'success' : 'warning'}
                dot
              >
                {(successRate * 100).toFixed(1)}% {t('usage_analytics.success_short')}
              </DrawerStatusPill>
            }
            metaItems={[
              inQuotaSubView ? t('quota_history.drawer_subtitle') : dimensionLabel,
            ]}
            testId="entity-detail-drawer-header"
          />
        ) : undefined
      }
      footer={
        target && !inQuotaSubView ? (
          <DrawerActionFooter
            left={
              <>
                <Button
                  type="button"
                  variant="secondary"
                  size="sm"
                  data-testid="drawer-narrow-filter-btn"
                  onClick={() => onNarrowFilter(target)}
                >
                  {t('usage_analytics.drawer_narrow_filter')}
                </Button>
                {canOpenQuotaHistory ? (
                  <Button
                    type="button"
                    variant="secondary"
                    size="sm"
                    data-testid="drawer-quota-history-btn"
                    onClick={handleEnterQuotaSubView}
                  >
                    {t('quota_history.open_button_detail')}
                  </Button>
                ) : null}
              </>
            }
            right={
              <Button
                type="button"
                variant="primary"
                size="sm"
                disabled={!canDrill}
                data-testid="drawer-view-monitoring-btn"
                onClick={handleDrillToMonitoring}
              >
                {t('usage_analytics.view_monitoring_details')}
              </Button>
            }
          />
        ) : undefined
      }
    >
      {target ? (
        <DrawerBodyShell testId="entity-detail-drawer">
          <DrawerViewport>
            {inQuotaSubView ? (
              <div
                className={styles.drawerSubView}
                data-testid="entity-detail-quota-history-subview"
              >
                <div className={styles.drawerSubViewBar}>
                  <Button
                    type="button"
                    variant="ghost"
                    size="xs"
                    onClick={handleReturnToOverview}
                    data-testid="entity-detail-subview-back-btn"
                  >
                    <IconChevronLeft size={14} />
                    {t('quota_history.back_to_entity_detail')}
                  </Button>
                </div>
                <QuotaHistoryPanel
                  target={quotaHistoryTarget}
                  apiBaseOverride={quotaHistoryApiBase}
                  connectionReady={quotaHistoryReady}
                  onBeforeNavigate={onClose}
                />
              </div>
            ) : (
              <>
            <DrawerSectionCard title={t('usage_analytics.drawer_kpi_section')}>
              {target.kind === 'cube' ? (
                <div className={styles.drawerKpiGrid} data-testid="drawer-kpi-grid">
                  {[
                    {
                      label: t('usage_analytics.col_requests'),
                      value: formatCompactNumber(target.row.calls),
                    },
                    {
                      label: t('usage_analytics.col_tokens'),
                      value: formatCompactNumber(target.row.totalTokens),
                    },
                    {
                      label: t('usage_analytics.col_cost'),
                      value:
                        pricingUnavailable || target.row.costUsd === null
                          ? UNAVAILABLE_COST_DISPLAY
                          : formatUsageUsd(target.row.costUsd),
                    },
                    {
                      label: t('usage_analytics.col_cost_per_call'),
                      value:
                        pricingUnavailable || target.row.costPerCall === null
                          ? UNAVAILABLE_COST_DISPLAY
                          : formatUsageUsd(target.row.costPerCall, { unitPrice: true }),
                    },
                    {
                      label: t('usage_analytics.col_avg_latency'),
                      value:
                        target.row.avgLatencyMs === null
                          ? UNAVAILABLE_COST_DISPLAY
                          : formatDurationMs(target.row.avgLatencyMs),
                    },
                    {
                      label: t('usage_analytics.col_avg_ttft'),
                      value:
                        target.row.avgTtftMs === null
                          ? UNAVAILABLE_COST_DISPLAY
                          : formatDurationMs(target.row.avgTtftMs),
                    },
                    {
                      label: t('usage_analytics.stream_tps_label'),
                      value:
                        target.row.avgStreamTps === null
                          ? UNAVAILABLE_COST_DISPLAY
                          : `${target.row.avgStreamTps.toFixed(1)} tok/s`,
                    },
                    {
                      label: t('usage_analytics.col_share'),
                      value: `${(target.row.share * 100).toFixed(1)}%`,
                    },
                  ].map((item) => (
                    <div key={item.label} className={styles.drawerKpiCard}>
                      <span className={styles.drawerKpiLabel}>{item.label}</span>
                      <strong className={styles.drawerKpiValue}>{item.value}</strong>
                    </div>
                  ))}
                </div>
              ) : (
                <div className={styles.drawerKpiGrid} data-testid="drawer-kpi-grid">
                  {[
                    {
                      label: t('usage_analytics.col_requests'),
                      value: formatCompactNumber(target.row.calls),
                    },
                    {
                      label: t('usage_analytics.col_tokens'),
                      value: formatCompactNumber(target.row.total_tokens),
                    },
                    {
                      label: t('usage_analytics.col_avg_latency'),
                      value:
                        target.row.avg_latency_ms === null
                          ? UNAVAILABLE_COST_DISPLAY
                          : formatDurationMs(target.row.avg_latency_ms),
                    },
                    {
                      label: t('usage_analytics.col_share'),
                      value: `${(target.row.share_pct ?? 0).toFixed(1)}%`,
                    },
                  ].map((item) => (
                    <div key={item.label} className={styles.drawerKpiCard}>
                      <span className={styles.drawerKpiLabel}>{item.label}</span>
                      <strong className={styles.drawerKpiValue}>{item.value}</strong>
                    </div>
                  ))}
                </div>
              )}
            </DrawerSectionCard>

            {target.kind === 'cube' ? (
              <DrawerSectionCard title={t('usage_analytics.efficiency_drawer_section')}>
                <div className={styles.drawerKpiGrid} data-testid="drawer-efficiency-grid">
                  {[
                    {
                      label: t('usage_analytics.efficiency_col_blended_cost'),
                      value:
                        pricingUnavailable || target.row.blendedCostPer1M === null
                          ? UNAVAILABLE_COST_DISPLAY
                          : formatUsageUsd(target.row.blendedCostPer1M),
                    },
                    {
                      label: t('usage_analytics.efficiency_drawer_no_cache_cost'),
                      value:
                        pricingUnavailable || target.row.cacheEconomics.simCalls <= 0
                          ? UNAVAILABLE_COST_DISPLAY
                          : formatUsageUsd(target.row.cacheEconomics.noCacheCostUsd),
                    },
                    {
                      label: t('usage_analytics.efficiency_drawer_cache_savings'),
                      value:
                        pricingUnavailable || target.row.cacheEconomics.savingsUsd === null
                          ? UNAVAILABLE_COST_DISPLAY
                          : `${target.row.cacheEconomics.savingsUsd >= 0 ? '+' : '-'}${formatUsageUsd(
                              Math.abs(target.row.cacheEconomics.savingsUsd)
                            )}${
                              target.row.cacheEconomics.savingsRate !== null
                                ? ` (${(target.row.cacheEconomics.savingsRate * 100).toFixed(1)}%)`
                                : ''
                            }`,
                    },
                    {
                      label: t('usage_analytics.efficiency_drawer_sim_coverage'),
                      value:
                        pricingUnavailable || target.row.calls <= 0
                          ? UNAVAILABLE_COST_DISPLAY
                          : `${Math.round(target.row.cacheEconomics.coverageRatio * 100)}%`,
                    },
                  ].map((item) => (
                    <div key={item.label} className={styles.drawerKpiCard}>
                      <span className={styles.drawerKpiLabel}>{item.label}</span>
                      <strong className={styles.drawerKpiValue}>{item.value}</strong>
                    </div>
                  ))}
                </div>
              </DrawerSectionCard>
            ) : null}

            {target.kind === 'cube' ? (
              <TokenAnatomyStrip
                anatomy={target.row.anatomy}
                scope={anatomyScope}
                onScopeChange={setAnatomyScope}
                compact
              />
            ) : null}

            {target.kind === 'cube' && target.row.relatedBreakdown.length > 0 ? (
              <DrawerSectionCard title={t('usage_analytics.drawer_related_section')}>
                <ul className={styles.drawerRelatedList} data-testid="drawer-related-list">
                  {target.row.relatedBreakdown.map((rel) => {
                    const sharePct = Math.min(100, Math.max(0, rel.share * 100));
                    return (
                      <li key={rel.id} className={styles.drawerRelatedItem}>
                        <div className={styles.drawerRelatedRowTop}>
                          <span className={styles.drawerRelatedLabel} title={rel.label}>
                            {rel.label}
                          </span>
                          <span className={styles.drawerRelatedValue}>
                            {formatCompactNumber(rel.calls)} {t('usage_analytics.requests_unit')} ·{' '}
                            {sharePct.toFixed(1)}%
                            {!pricingUnavailable && rel.costUsd !== null
                              ? ` · ${formatUsageUsd(rel.costUsd)}`
                              : ''}
                          </span>
                        </div>
                        <div className={styles.drawerRelatedTrack} aria-hidden="true">
                          <div
                            className={styles.drawerRelatedFill}
                            style={{ width: sharePct > 0 ? `${Math.max(1.5, sharePct)}%` : '0%' }}
                          />
                        </div>
                      </li>
                    );
                  })}
                </ul>
              </DrawerSectionCard>
            ) : null}

            {target.kind === 'client' ||
            target.row.dimension === 'apiKey' ||
            Boolean(target.row.provider || target.row.account || target.row.authFile) ? (
              <DrawerSectionCard title={t('usage_analytics.drawer_identity_section')}>
                <DrawerDefinitionList>
                  {target.kind === 'cube' ? (
                    <>
                      {target.row.dimension === 'apiKey' ? (
                        <DrawerDlRow label={t('usage_analytics.api_key_hash_masked')} mono>
                          {maskApiKeyHash(target.row.rawKey)}
                        </DrawerDlRow>
                      ) : null}
                      {target.row.provider ? (
                        <DrawerDlRow label={t('usage_analytics.filter_provider')}>
                          {target.row.provider}
                        </DrawerDlRow>
                      ) : null}
                      {target.row.account ? (
                        <DrawerDlRow label={t('usage_analytics.account_label')}>
                          {target.row.account}
                        </DrawerDlRow>
                      ) : null}
                      {target.row.authFile ? (
                        <DrawerDlRow label={t('usage_analytics.filter_auth_file')} mono>
                          {target.row.authFile}
                        </DrawerDlRow>
                      ) : null}
                    </>
                  ) : (
                    <>
                      <DrawerDlRow label={t('usage_analytics.filter_client_category')}>
                        {target.row.category}
                      </DrawerDlRow>
                      {target.coverage ? (
                        <DrawerDlRow label={t('usage_analytics.client_coverage_label')}>
                          {t('usage_analytics.client_coverage_caption', {
                            retained: formatCompactNumber(target.coverage.retained_requests),
                            fact: formatCompactNumber(target.coverage.fact_requests),
                          })}
                        </DrawerDlRow>
                      ) : null}
                    </>
                  )}
                </DrawerDefinitionList>
              </DrawerSectionCard>
            ) : null}
              </>
            )}
          </DrawerViewport>
        </DrawerBodyShell>
      ) : null}
    </Drawer>
  );
}
