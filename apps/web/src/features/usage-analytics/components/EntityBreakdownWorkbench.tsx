import { useMemo, useState, type CSSProperties } from 'react';
import { useTranslation } from 'react-i18next';
import { Button } from '@/components/ui/Button';
import { EmptyState } from '@/components/ui/EmptyState';
import { Input } from '@/components/ui/Input';
import { SegmentedTabs, type SegmentedTabItem } from '@/components/ui/SegmentedTabs';
import { IconCheck, IconChevronRight, IconCopy, IconFilter, IconSearch } from '@/components/ui/icons';
import type {
  AnalyticsClientCategoryRow,
  AnalyticsClientsResponse,
} from '@/services/api/usageService';
import { useThemeStore } from '@/stores';
import { copyToClipboard } from '@/utils/clipboard';
import { UNAVAILABLE_COST_DISPLAY, formatCompactNumber, formatDurationMs } from '@/utils/usage';
import {
  formatUsageUsd,
  type CubeEntityRankings,
  type CubeEntityRow,
  type KeyModelCompositionCell,
  type KeyModelCompositionResult,
  type KeyModelMatrixMetric,
} from '../model/cubePivot';
import { AnalyticsEntityIcon } from './AnalyticsEntityIcon';
import { resolveAnalyticsEntityIcon } from '../model/entityIcons';
import { maskApiKeyHash } from '../model/filters';
import { downsampleSparklineAdditive } from '../model/sparkline';
import type {
  UsageCubeMetricKey,
  UsageInsightsFocusHint,
  UsageTokenAnatomyScope,
} from '../model/types';
import type { UsageKeyComparisonView } from '../model/urlState';
import styles from '../UsageAnalyticsPage.module.scss';

export type WorkbenchDimension = 'models' | 'providers' | 'credentials' | 'apiKeys' | 'clients';

type CubeSortKey =
  | 'costUsd'
  | 'totalTokens'
  | 'calls'
  | 'cacheHitRate'
  | 'successRate'
  | 'avgLatencyMs'
  | 'share';

type ClientSortKey = 'calls' | 'successRate' | 'avgLatencyMs' | 'sharePct';

export interface EntityBreakdownWorkbenchProps {
  rankings: CubeEntityRankings;
  composition: KeyModelCompositionResult;
  clientsData: AnalyticsClientsResponse | null;
  clientsLoading: boolean;
  clientsError?: string;
  activeMetric: UsageCubeMetricKey;
  tokenScope?: UsageTokenAnatomyScope;
  pricingUnavailable: boolean;
  activeFilters: {
    model: string;
    provider: string;
    credential: string;
    apiKeyHash: string;
    apiKeyHashes?: string[];
    clientCategory: string;
  };
  apiKeyKeyword: string;
  onApiKeyKeywordChange: (keyword: string) => void;
  keyViewMode: UsageKeyComparisonView;
  onKeyViewModeChange: (view: UsageKeyComparisonView) => void;
  focusHint?: UsageInsightsFocusHint;
  onToggleDimension: (
    key: 'model' | 'provider' | 'credential' | 'apiKeyHash' | 'clientCategory',
    value: string
  ) => void;
  onClearDimension?: (
    key: 'model' | 'provider' | 'credential' | 'apiKeyHash' | 'clientCategory'
  ) => void;
  onSelectKeyModelPair: (apiKeyHash: string, model: string) => void;
  onInspectCubeEntity: (row: CubeEntityRow) => void;
  onInspectClientCategory: (row: AnalyticsClientCategoryRow) => void;
}

const WORKBENCH_PREVIEW_LIMIT = 8;

const DIMENSION_SINGULAR: Record<Exclude<WorkbenchDimension, 'clients'>, string> = {
  models: 'model',
  providers: 'provider',
  credentials: 'credential',
  apiKeys: 'apiKey',
};

const DIMENSION_FILTER_KEY: Record<
  Exclude<WorkbenchDimension, 'clients'>,
  'model' | 'provider' | 'credential' | 'apiKeyHash'
> = {
  models: 'model',
  providers: 'provider',
  credentials: 'credential',
  apiKeys: 'apiKeyHash',
};

function defaultSortForMetric(
  metric: UsageCubeMetricKey,
  pricingUnavailable: boolean
): CubeSortKey {
  if (metric === 'cost') return pricingUnavailable ? 'calls' : 'costUsd';
  if (metric === 'tokens') return 'totalTokens';
  if (metric === 'latency') return 'avgLatencyMs';
  return 'calls';
}

function resolveInitialDimension(focusHint?: UsageInsightsFocusHint): WorkbenchDimension {
  if (focusHint === 'apiKeys') return 'apiKeys';
  if (focusHint === 'credentials') return 'credentials';
  return 'models';
}

function getSuccessRateClass(rateRatio: number): string {
  if (rateRatio < 0.8) return styles.rateDanger;
  if (rateRatio < 0.95) return styles.rateWarning;
  return '';
}

function getCacheRateClass(rateRatio: number): string {
  if (rateRatio >= 0.5) return styles.cacheRateHigh;
  if (rateRatio >= 0.2) return styles.cacheRateMid;
  return styles.cacheRateLow;
}

function hasRowInputTokens(row: CubeEntityRow): boolean {
  if (typeof row.hasInputTokens === 'boolean') return row.hasInputTokens;
  return row.cacheReadTokens + row.uncachedInputTokens + row.cacheCreationTokens > 0;
}

function formatCompactBucketTime(ms: number | null | undefined): string {
  if (typeof ms !== 'number' || !Number.isFinite(ms) || ms <= 0) return '';
  const d = new Date(ms);
  if (Number.isNaN(d.getTime())) return '';
  const pad = (n: number) => String(n).padStart(2, '0');
  return `${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

function RowMiniSparkline({ points, label }: { points: number[]; label: string }) {
  const coarsened = downsampleSparklineAdditive(points, 24);
  const validCount = coarsened.filter((v) => v !== null && Number.isFinite(v)).length;
  if (validCount < 2) {
    return <span className={styles.sparklineEmpty}>{UNAVAILABLE_COST_DISPLAY}</span>;
  }
  const max = Math.max(...coarsened.map((v) => v ?? 0), 1);
  const width = 64;
  const height = 18;
  const padY = 2;
  const step = width / Math.max(coarsened.length - 1, 1);
  const segments: string[] = [];
  let current: string[] = [];
  for (let idx = 0; idx < coarsened.length; idx += 1) {
    const val = coarsened[idx];
    if (val === null || !Number.isFinite(val)) {
      if (current.length >= 2) segments.push(`M ${current.join(' L ')}`);
      current = [];
      continue;
    }
    const x = (idx * step).toFixed(1);
    const y = (height - padY - (val / max) * (height - padY * 2)).toFixed(1);
    current.push(`${x} ${y}`);
  }
  if (current.length >= 2) segments.push(`M ${current.join(' L ')}`);
  if (segments.length === 0) {
    return <span className={styles.sparklineEmpty}>{UNAVAILABLE_COST_DISPLAY}</span>;
  }
  return (
    <svg
      className={styles.rowSparkline}
      viewBox={`0 0 ${width} ${height}`}
      role="img"
      aria-label={label}
      preserveAspectRatio="none"
    >
      {segments.map((d, idx) => (
        <path
          key={idx}
          d={d}
          fill="none"
          stroke="currentColor"
          strokeWidth="1.5"
          strokeLinecap="round"
          strokeLinejoin="round"
          vectorEffect="non-scaling-stroke"
        />
      ))}
    </svg>
  );
}

export function EntityBreakdownWorkbench({
  rankings,
  composition,
  clientsData,
  clientsLoading,
  clientsError,
  activeMetric,
  tokenScope = 'all',
  pricingUnavailable,
  activeFilters,
  apiKeyKeyword,
  onApiKeyKeywordChange,
  keyViewMode,
  onKeyViewModeChange,
  focusHint,
  onToggleDimension,
  onClearDimension,
  onSelectKeyModelPair,
  onInspectCubeEntity,
  onInspectClientCategory,
}: EntityBreakdownWorkbenchProps) {
  const { t } = useTranslation();
  const resolvedTheme = useThemeStore((state) => state.resolvedTheme);

  const [activeDim, setActiveDim] = useState<WorkbenchDimension>(() =>
    resolveInitialDimension(focusHint)
  );
  const [prevFocusHint, setPrevFocusHint] = useState<UsageInsightsFocusHint>(focusHint ?? null);
  if ((focusHint ?? null) !== prevFocusHint) {
    const nextHint = focusHint ?? null;
    setPrevFocusHint(nextHint);
    if (nextHint === 'apiKeys' || nextHint === 'credentials' || nextHint === 'models') {
      setActiveDim(nextHint);
    }
  }

  const [localSearch, setLocalSearch] = useState('');
  const [expanded, setExpanded] = useState(false);
  const [cubeSortOverride, setCubeSortOverride] = useState<{
    key: CubeSortKey;
    dir: 'desc' | 'asc';
  } | null>(null);
  const [clientSort, setClientSort] = useState<{
    key: ClientSortKey;
    dir: 'desc' | 'asc';
  }>({ key: 'calls', dir: 'desc' });
  const [copiedId, setCopiedId] = useState<string | null>(null);
  const [matrixMetricOverride, setMatrixMetricOverride] = useState<KeyModelMatrixMetric | null>(
    null
  );

  const clientRows = useMemo(() => clientsData?.categories ?? [], [clientsData?.categories]);
  const clientCoverage = clientsData?.coverage;

  // Align share & sparkline columns dynamically with the active top metric so '%' never disagrees with the active metric.
  const shareMetricKey: 'cost' | 'tokens' | 'calls' =
    activeMetric === 'cost' && !pricingUnavailable
      ? 'cost'
      : activeMetric === 'tokens'
        ? 'tokens'
        : 'calls';

  const getRowShare = (row: CubeEntityRow): number => {
    if (shareMetricKey === 'cost') return row.costShare;
    if (shareMetricKey === 'tokens') return row.tokenShare;
    return row.requestShare;
  };

  const getRowSparkline = (row: CubeEntityRow): number[] => {
    if (row.sparklineByMetric) {
      return row.sparklineByMetric[shareMetricKey];
    }
    return row.sparkline;
  };

  const shareColumnLabel =
    shareMetricKey === 'cost'
      ? t('usage_analytics.workbench_share_cost')
      : shareMetricKey === 'tokens'
        ? tokenScope === 'net'
          ? t('usage_analytics.workbench_share_net_tokens')
          : t('usage_analytics.workbench_share_tokens')
        : t('usage_analytics.workbench_share_calls');

  const sparklineColumnLabel =
    shareMetricKey === 'cost'
      ? t('usage_analytics.col_trend_cost')
      : shareMetricKey === 'tokens'
        ? tokenScope === 'net'
          ? t('usage_analytics.col_trend_net_tokens')
          : t('usage_analytics.col_trend_tokens')
        : t('usage_analytics.col_trend_calls');

  const sparklineTitleHint =
    shareMetricKey === 'cost'
      ? t('usage_analytics.workbench_trend_hint_cost')
      : shareMetricKey === 'tokens'
        ? t('usage_analytics.workbench_trend_hint_tokens')
        : t('usage_analytics.workbench_trend_hint_calls');
  const dimensionTabs = useMemo<ReadonlyArray<SegmentedTabItem<WorkbenchDimension>>>(
    () => [
      {
        id: 'models',
        label: (
          <span className={styles.workbenchTabLabel} data-testid="workbench-tab-models">
            <span>{t('usage_analytics.dimension_model')}</span>
            <span className={styles.workbenchTabCount}>{rankings.models.length}</span>
            {activeFilters.model !== 'all' ? (
              <span className={styles.workbenchTabActiveDot} aria-hidden="true" />
            ) : null}
          </span>
        ),
      },
      {
        id: 'providers',
        label: (
          <span className={styles.workbenchTabLabel} data-testid="workbench-tab-providers">
            <span>{t('usage_analytics.dimension_provider')}</span>
            <span className={styles.workbenchTabCount}>{rankings.providers.length}</span>
            {activeFilters.provider !== 'all' ? (
              <span className={styles.workbenchTabActiveDot} aria-hidden="true" />
            ) : null}
          </span>
        ),
      },
      {
        id: 'credentials',
        label: (
          <span className={styles.workbenchTabLabel} data-testid="workbench-tab-credentials">
            <span>{t('usage_analytics.dimension_credential')}</span>
            <span className={styles.workbenchTabCount}>{rankings.credentials.length}</span>
            {activeFilters.credential !== 'all' ? (
              <span className={styles.workbenchTabActiveDot} aria-hidden="true" />
            ) : null}
          </span>
        ),
      },
      {
        id: 'apiKeys',
        label: (
          <span className={styles.workbenchTabLabel} data-testid="workbench-tab-apiKeys">
            <span>{t('usage_analytics.dimension_apiKey')}</span>
            <span className={styles.workbenchTabCount}>{rankings.apiKeys.length}</span>
            {activeFilters.apiKeyHash !== 'all' || (activeFilters.apiKeyHashes?.length ?? 0) > 0 ? (
              <span className={styles.workbenchTabActiveDot} aria-hidden="true" />
            ) : null}
          </span>
        ),
      },
      {
        id: 'clients',
        label: (
          <span className={styles.workbenchTabLabel} data-testid="workbench-tab-clients">
            <span>{t('usage_analytics.dimension_client')}</span>
            <span className={styles.workbenchTabCount}>{clientRows.length}</span>
            {activeFilters.clientCategory !== 'all' ? (
              <span className={styles.workbenchTabActiveDot} aria-hidden="true" />
            ) : null}
          </span>
        ),
      },
    ],
    [
      activeFilters.apiKeyHash,
      activeFilters.apiKeyHashes,
      activeFilters.clientCategory,
      activeFilters.credential,
      activeFilters.model,
      activeFilters.provider,
      clientRows.length,
      rankings.apiKeys.length,
      rankings.credentials.length,
      rankings.models.length,
      rankings.providers.length,
      t,
    ]
  );

  const effectiveKeyView: 'table' | 'matrix' = keyViewMode === 'matrix' ? 'matrix' : 'table';

  const keyViewTabs = useMemo<ReadonlyArray<SegmentedTabItem<'table' | 'matrix'>>>(
    () => [
      { id: 'table', label: t('usage_analytics.key_view_table') },
      { id: 'matrix', label: t('usage_analytics.key_view_matrix') },
    ],
    [t]
  );

  const handleDimensionChange = (nextDim: WorkbenchDimension) => {
    setActiveDim(nextDim);
    setExpanded(false);
    if (nextDim !== 'apiKeys') {
      setLocalSearch('');
    }
  };

  const activeSearchValue = activeDim === 'apiKeys' ? apiKeyKeyword : localSearch;
  const handleSearchChange = (value: string) => {
    if (activeDim === 'apiKeys') {
      onApiKeyKeywordChange(value);
    } else {
      setLocalSearch(value);
    }
  };

  const effectiveCubeSort = useMemo<{ key: CubeSortKey; dir: 'desc' | 'asc' }>(() => {
    const base = cubeSortOverride ?? {
      key: defaultSortForMetric(activeMetric, pricingUnavailable),
      dir: 'desc' as const,
    };
    if (pricingUnavailable && base.key === 'costUsd') {
      return { key: 'calls', dir: base.dir };
    }
    return base;
  }, [activeMetric, cubeSortOverride, pricingUnavailable]);

  const toggleCubeSort = (nextKey: CubeSortKey) => {
    if (effectiveCubeSort.key === nextKey) {
      setCubeSortOverride({
        key: nextKey,
        dir: effectiveCubeSort.dir === 'desc' ? 'asc' : 'desc',
      });
    } else {
      setCubeSortOverride({ key: nextKey, dir: 'desc' });
    }
  };

  const toggleClientSort = (nextKey: ClientSortKey) => {
    setClientSort((prev) =>
      prev.key === nextKey
        ? { key: nextKey, dir: prev.dir === 'desc' ? 'asc' : 'desc' }
        : { key: nextKey, dir: 'desc' }
    );
  };

  const resolveCubeLabel = (
    dim: Exclude<WorkbenchDimension, 'clients'>,
    row: CubeEntityRow
  ): string => {
    if (dim === 'credentials' && (row.rawKey === '' || row.label === 'Unknown')) {
      return t('usage_analytics.unknown_credential');
    }
    return row.label;
  };

  const isCubeRowSelected = (
    dim: Exclude<WorkbenchDimension, 'clients'>,
    row: CubeEntityRow
  ): boolean => {
    if (!row.filterValue) return false;
    if (dim === 'models') return activeFilters.model === row.filterValue;
    if (dim === 'providers') {
      return activeFilters.provider.toLowerCase() === row.filterValue.toLowerCase();
    }
    if (dim === 'credentials') return activeFilters.credential === row.filterValue;
    const targetLower = row.filterValue.toLowerCase();
    if (activeFilters.apiKeyHashes && activeFilters.apiKeyHashes.length > 0) {
      return activeFilters.apiKeyHashes.some((hash) => hash.toLowerCase() === targetLower);
    }
    return activeFilters.apiKeyHash.toLowerCase() === targetLower;
  };

  const activeDimFilterKey:
    | 'model'
    | 'provider'
    | 'credential'
    | 'apiKeyHash'
    | 'clientCategory' =
    activeDim === 'clients' ? 'clientCategory' : DIMENSION_FILTER_KEY[activeDim];

  const activeDimFilterValue =
    activeDim === 'models'
      ? activeFilters.model
      : activeDim === 'providers'
        ? activeFilters.provider
        : activeDim === 'credentials'
          ? activeFilters.credential
          : activeDim === 'apiKeys'
            ? activeFilters.apiKeyHash
            : activeFilters.clientCategory;

  const isCurrentDimNarrowed =
    activeDimFilterValue !== 'all' ||
    (activeDim === 'apiKeys' && (activeFilters.apiKeyHashes?.length ?? 0) > 0);
  const isCandidatePreservedDim =
    activeDim === 'models' || activeDim === 'providers' || activeDim === 'credentials';

  const handleClearActiveDimFilter = () => {
    if (!isCurrentDimNarrowed) return;
    if (onClearDimension) {
      onClearDimension(activeDimFilterKey);
    } else {
      onToggleDimension(activeDimFilterKey, activeDimFilterValue);
    }
  };

  const filteredCubeRows = useMemo(() => {
    if (activeDim === 'clients') return [];
    const source = rankings[activeDim];
    const keyword = activeSearchValue.trim().toLowerCase();
    const filtered = keyword
      ? source.filter((row) => {
          const displayLabel =
            activeDim === 'credentials' && (row.rawKey === '' || row.label === 'Unknown')
              ? t('usage_analytics.unknown_credential')
              : row.label;
          if (displayLabel.toLowerCase().includes(keyword)) return true;
          if (row.rawKey.toLowerCase().includes(keyword)) return true;
          if (activeDim === 'apiKeys') {
            return maskApiKeyHash(row.rawKey).toLowerCase().includes(keyword);
          }
          return false;
        })
      : source;

    const getVal = (row: CubeEntityRow): number | null => {
      switch (effectiveCubeSort.key) {
        case 'costUsd':
          return row.costUsd;
        case 'totalTokens':
          return row.totalTokens;
        case 'calls':
          return row.calls;
        case 'cacheHitRate':
          return hasRowInputTokens(row) ? row.cacheHitRate : null;
        case 'successRate':
          return row.successRate;
        case 'avgLatencyMs':
          return row.avgLatencyMs;
        case 'share':
          return shareMetricKey === 'cost'
            ? row.costShare
            : shareMetricKey === 'tokens'
              ? row.tokenShare
              : row.requestShare;
      }
    };

    return [...filtered].sort((left, right) => {
      const l = getVal(left);
      const r = getVal(right);
      const lMissing = l === null || !Number.isFinite(l);
      const rMissing = r === null || !Number.isFinite(r);
      if (lMissing && rMissing) return left.label.localeCompare(right.label);
      if (lMissing) return 1;
      if (rMissing) return -1;
      const diff = r - l;
      const signed = effectiveCubeSort.dir === 'desc' ? diff : -diff;
      return signed !== 0 ? signed : left.label.localeCompare(right.label);
    });
  }, [activeDim, activeSearchValue, effectiveCubeSort, rankings, shareMetricKey, t]);

  const filteredClientRows = useMemo(() => {
    if (activeDim !== 'clients') return [];
    const keyword = localSearch.trim().toLowerCase();
    const filtered = keyword
      ? clientRows.filter((row) => {
          const label = t(`usage_analytics.client_category.${row.category}`, {
            defaultValue: row.category,
          }).toLowerCase();
          if (label.includes(keyword) || row.category.toLowerCase().includes(keyword)) {
            return true;
          }
          return (
            Array.isArray(row.raw_prefixes) &&
            row.raw_prefixes.some((prefix) => prefix.toLowerCase().includes(keyword))
          );
        })
      : clientRows;

    const getVal = (row: AnalyticsClientCategoryRow): number | null => {
      switch (clientSort.key) {
        case 'calls':
          return row.calls;
        case 'successRate':
          return row.success_rate ?? null;
        case 'avgLatencyMs':
          return row.avg_latency_ms;
        case 'sharePct':
          return row.share_pct ?? 0;
      }
    };

    return [...filtered].sort((left, right) => {
      const l = getVal(left);
      const r = getVal(right);
      const lMissing = l === null || !Number.isFinite(l);
      const rMissing = r === null || !Number.isFinite(r);
      if (lMissing && rMissing) return left.category.localeCompare(right.category);
      if (lMissing) return 1;
      if (rMissing) return -1;
      const diff = r - l;
      const signed = clientSort.dir === 'desc' ? diff : -diff;
      return signed !== 0 ? signed : left.category.localeCompare(right.category);
    });
  }, [activeDim, clientRows, clientSort, localSearch, t]);

  const handleCopyApiKey = async (row: CubeEntityRow) => {
    if (!row.apiKeyCopyValue) return;
    try {
      const copied = await copyToClipboard(row.apiKeyCopyValue);
      if (!copied) return;
      setCopiedId(row.id);
      if (typeof window !== 'undefined') {
        window.setTimeout(() => {
          setCopiedId((curr) => (curr === row.id ? null : curr));
        }, 1600);
      }
    } catch {
      // Ignore clipboard failures in restricted environments.
    }
  };

  const hasMatrixCost = useMemo(
    () => !pricingUnavailable && composition.keys.some((k) => k.pricedCalls > 0),
    [composition.keys, pricingUnavailable]
  );

  const matrixHeatUsesCost = useMemo(
    () =>
      composition.matrixBasis
        ? composition.matrixBasis === 'cost'
        : hasMatrixCost &&
          composition.keys.some((keyRow) =>
            composition.models.some(
              (modelCol) => (composition.cells[keyRow.keyId]?.[modelCol.modelId]?.costUsd ?? 0) > 0
            )
          ),
    [composition.cells, composition.keys, composition.matrixBasis, composition.models, hasMatrixCost]
  );

  const getCubeAriaSort = (key: CubeSortKey): 'ascending' | 'descending' | 'none' => {
    if (effectiveCubeSort.key !== key) return 'none';
    return effectiveCubeSort.dir === 'asc' ? 'ascending' : 'descending';
  };

  const getClientAriaSort = (key: ClientSortKey): 'ascending' | 'descending' | 'none' => {
    if (clientSort.key !== key) return 'none';
    return clientSort.dir === 'asc' ? 'ascending' : 'descending';
  };

  const renderCubeSortHeader = (key: CubeSortKey, label: string) => {
    const active = effectiveCubeSort.key === key;
    const disabled = pricingUnavailable && key === 'costUsd';
    return (
      <button
        type="button"
        className={[styles.workbenchSortButton, active ? styles.workbenchSortButtonActive : '']
          .filter(Boolean)
          .join(' ')}
        disabled={disabled}
        onClick={() => toggleCubeSort(key)}
      >
        <span>{label}</span>
        {active ? (
          <span className={styles.workbenchSortArrow} aria-hidden="true">
            {effectiveCubeSort.dir === 'desc' ? '↓' : '↑'}
          </span>
        ) : null}
      </button>
    );
  };

  const renderClientSortHeader = (key: ClientSortKey, label: string) => {
    const active = clientSort.key === key;
    return (
      <button
        type="button"
        className={[styles.workbenchSortButton, active ? styles.workbenchSortButtonActive : '']
          .filter(Boolean)
          .join(' ')}
        onClick={() => toggleClientSort(key)}
      >
        <span>{label}</span>
        {active ? (
          <span className={styles.workbenchSortArrow} aria-hidden="true">
            {clientSort.dir === 'desc' ? '↓' : '↑'}
          </span>
        ) : null}
      </button>
    );
  };

  const isMatrixMode = activeDim === 'apiKeys' && effectiveKeyView === 'matrix';
  const rawDimensionRowCount =
    activeDim === 'clients' ? clientRows.length : rankings[activeDim].length;
  const showWorkbenchSearch =
    !isMatrixMode &&
    (rawDimensionRowCount > WORKBENCH_PREVIEW_LIMIT || activeSearchValue.trim().length > 0);
  const visibleCubeRows = expanded
    ? filteredCubeRows
    : filteredCubeRows.slice(0, WORKBENCH_PREVIEW_LIMIT);
  const visibleClientRows = expanded
    ? filteredClientRows
    : filteredClientRows.slice(0, WORKBENCH_PREVIEW_LIMIT);
  const totalCurrentRows =
    activeDim === 'clients' ? filteredClientRows.length : filteredCubeRows.length;
  const canExpand = !isMatrixMode && totalCurrentRows > WORKBENCH_PREVIEW_LIMIT;
  const isFocused = Boolean(
    focusHint &&
      ((focusHint === 'models' && activeDim === 'models') ||
        (focusHint === 'credentials' && activeDim === 'credentials') ||
        (focusHint === 'apiKeys' && activeDim === 'apiKeys'))
  );

  const entityColLabel =
    activeDim === 'models'
      ? t('usage_analytics.dimension_model')
      : activeDim === 'providers'
        ? t('usage_analytics.dimension_provider')
        : activeDim === 'credentials'
          ? t('usage_analytics.dimension_credential')
          : activeDim === 'apiKeys'
            ? t('usage_analytics.dimension_apiKey')
            : t('usage_analytics.dimension_client');

  return (
    <section
      className={[
        styles.panelCard,
        styles.insightsPanelCard,
        styles.workbenchCard,
        isFocused ? styles.panelCardFocused : '',
      ]
        .filter(Boolean)
        .join(' ')}
      data-testid="entity-breakdown-workbench"
      data-active-dimension={activeDim}
      data-focused={isFocused ? 'true' : undefined}
    >
      <div className={styles.workbenchHeader}>
        <div className={styles.workbenchTabsWrap}>
          <h2 className={styles.panelTitle}>{t('usage_analytics.workbench_title')}</h2>
          {isCurrentDimNarrowed ? (
            <span className={styles.workbenchNarrowBadge} data-testid="workbench-narrow-badge">
              <span>
                {isCandidatePreservedDim
                  ? t('usage_analytics.workbench_candidates_narrowed')
                  : t('usage_analytics.workbench_server_narrowed')}
              </span>
              <button
                type="button"
                className={styles.workbenchNarrowClear}
                onClick={handleClearActiveDimFilter}
              >
                {t('usage_analytics.clear_filter')}
              </button>
            </span>
          ) : null}
          {activeDim === 'clients' && clientCoverage ? (
            <span className={styles.workbenchMetaCaption} data-testid="client-coverage-caption">
              {t('usage_analytics.client_coverage_caption', {
                retained: formatCompactNumber(clientCoverage.retained_requests),
                fact: formatCompactNumber(clientCoverage.fact_requests),
              })}
            </span>
          ) : null}
          {activeDim === 'clients' && clientCoverage?.is_truncated_by_retention ? (
            <span className={styles.retentionTruncatedBadge}>
              {t('usage_analytics.client_retention_truncated')}
            </span>
          ) : null}
        </div>

        <div className={styles.workbenchControls}>
          <SegmentedTabs
            ariaLabel={t('usage_analytics.workbench_dimension_aria')}
            items={dimensionTabs}
            activeTab={activeDim}
            onChange={handleDimensionChange}
            variant="joined"
            roleMode="tablist"
            size="sm"
            responsiveFullWidth={false}
          />
          {activeDim === 'apiKeys' ? (
            <SegmentedTabs
              ariaLabel={t('usage_analytics.key_view_aria_label')}
              items={keyViewTabs}
              activeTab={effectiveKeyView}
              onChange={(nextView) => onKeyViewModeChange(nextView)}
              variant="joined"
              roleMode="group"
              size="sm"
              responsiveFullWidth={false}
            />
          ) : null}
          {showWorkbenchSearch ? (
            <div className={styles.workbenchSearchWrap}>
              <Input
                value={activeSearchValue}
                onChange={(event) => handleSearchChange(event.target.value)}
                placeholder={
                  activeDim === 'apiKeys'
                    ? t('usage_analytics.api_key_search_placeholder')
                    : t('usage_analytics.workbench_search_placeholder')
                }
                aria-label={
                  activeDim === 'apiKeys'
                    ? t('usage_analytics.api_key_search_placeholder')
                    : t('usage_analytics.workbench_search_placeholder')
                }
                className={styles.scopeSearchInput}
                rightElement={<IconSearch size={14} className={styles.searchIcon} />}
              />
            </div>
          ) : null}
        </div>
      </div>

      {isMatrixMode ? (
        composition.keys.length === 0 ? (
          <div className={styles.workbenchEmptyWrap}>
            <EmptyState
              variant="canvas"
              title={t('usage_analytics.empty_title')}
              description={t('usage_analytics.empty_description')}
            />
          </div>
        ) : (
          (() => {
            const costMetricsDisabled = pricingUnavailable || !hasMatrixCost;
            const defaultMatrixMetric: KeyModelMatrixMetric = matrixHeatUsesCost ? 'cost' : 'tokens';
            const isCostBasedMetric = (m: KeyModelMatrixMetric) =>
              m === 'cost' || m === 'costPerCall' || m === 'costPerMillionTokens';
            const activeMatrixMetric: KeyModelMatrixMetric =
              matrixMetricOverride && !(costMetricsDisabled && isCostBasedMetric(matrixMetricOverride))
                ? matrixMetricOverride
                : defaultMatrixMetric;
            const matrixMetricTabs: ReadonlyArray<SegmentedTabItem<KeyModelMatrixMetric>> = [
              {
                id: 'cost',
                label: t('usage_analytics.key_matrix_metric_cost'),
                disabled: costMetricsDisabled,
              },
              { id: 'tokens', label: t('usage_analytics.metric_total_tokens') },
              { id: 'calls', label: t('usage_analytics.key_matrix_metric_calls') },
              { id: 'cacheHitRate', label: t('usage_analytics.key_matrix_metric_cache') },
              {
                id: 'costPerCall',
                label: t('usage_analytics.key_matrix_metric_cost_per_call'),
                disabled: costMetricsDisabled,
              },
              {
                id: 'costPerMillionTokens',
                label: t('usage_analytics.key_matrix_metric_cost_per_m'),
                disabled: costMetricsDisabled,
              },
              { id: 'avgTtftMs', label: t('usage_analytics.key_matrix_metric_ttft') },
              { id: 'avgTps', label: t('usage_analytics.key_matrix_metric_tps') },
            ];
            const getCellMetricValue = (
              cell: KeyModelCompositionCell | undefined
            ): number | null => {
              if (!cell || cell.calls === 0) return null;
              if (activeMatrixMetric === 'cost') {
                return cell.pricedCalls > 0 && cell.costUsd !== null ? cell.costUsd : null;
              }
              if (activeMatrixMetric === 'tokens') return cell.totalTokens;
              if (activeMatrixMetric === 'calls') return cell.calls;
              if (activeMatrixMetric === 'cacheHitRate') return cell.cacheHitRate ?? null;
              if (activeMatrixMetric === 'costPerCall') return cell.costPerCall ?? null;
              if (activeMatrixMetric === 'costPerMillionTokens') {
                return cell.costPerMillionTokens ?? null;
              }
              if (activeMatrixMetric === 'avgTtftMs') return cell.avgTtftMs ?? null;
              return cell.avgTps ?? null;
            };
            const formatCellMetricValue = (value: number | null): string => {
              if (value === null || !Number.isFinite(value)) return UNAVAILABLE_COST_DISPLAY;
              if (activeMatrixMetric === 'cost' || activeMatrixMetric === 'costPerCall') {
                return formatUsageUsd(value);
              }
              if (activeMatrixMetric === 'costPerMillionTokens') {
                return `${formatUsageUsd(value)}/M`;
              }
              if (activeMatrixMetric === 'calls' || activeMatrixMetric === 'tokens') {
                return formatCompactNumber(value);
              }
              if (activeMatrixMetric === 'cacheHitRate') return `${(value * 100).toFixed(1)}%`;
              if (activeMatrixMetric === 'avgTtftMs') return formatDurationMs(value);
              return `${value.toFixed(1)} tok/s`;
            };
            const formatCellSubline = (
              cell: KeyModelCompositionCell,
              keyTotalTokens: number,
              keyTotalCost: number
            ): string => {
              if (activeMatrixMetric === 'cost') {
                const shareDisplay =
                  pricingUnavailable || cell.costUsd === null || keyTotalCost <= 0
                    ? UNAVAILABLE_COST_DISPLAY
                    : `${((cell.costUsd / keyTotalCost) * 100).toFixed(0)}%`;
                return `${formatCompactNumber(cell.calls)} · ${shareDisplay}`;
              }
              if (activeMatrixMetric === 'calls') {
                const callsShare =
                  cell.callsSharePct !== undefined
                    ? `${cell.callsSharePct.toFixed(0)}%`
                    : UNAVAILABLE_COST_DISPLAY;
                return `${formatCompactNumber(cell.calls)} · ${callsShare}`;
              }
              if (activeMatrixMetric === 'tokens') {
                const tokShare =
                  keyTotalTokens > 0
                    ? `${((cell.totalTokens / keyTotalTokens) * 100).toFixed(0)}%`
                    : UNAVAILABLE_COST_DISPLAY;
                return `${formatCompactNumber(cell.calls)} · ${tokShare}`;
              }
              if (activeMatrixMetric === 'avgTtftMs') {
                const samples = cell.ttftSamples ?? 0;
                return samples > 0
                  ? t('usage_analytics.key_matrix_sub_samples', { count: samples })
                  : UNAVAILABLE_COST_DISPLAY;
              }
              if (activeMatrixMetric === 'avgTps') {
                const streams = cell.streamCalls ?? 0;
                return streams > 0
                  ? t('usage_analytics.key_matrix_sub_streams', { count: streams })
                  : UNAVAILABLE_COST_DISPLAY;
              }
              if (activeMatrixMetric === 'costPerMillionTokens') {
                return cell.pricedCalls === cell.calls
                  ? `${formatCompactNumber(cell.totalTokens)} tok`
                  : t('usage_analytics.key_matrix_partial_pricing');
              }
              return `${formatCompactNumber(cell.calls)} ${t('usage_analytics.calls_unit_short')}`;
            };
            let maxMetricVal = 0;
            for (const kRow of composition.keys) {
              for (const mCol of composition.models) {
                const v = getCellMetricValue(composition.cells[kRow.keyId]?.[mCol.modelId]);
                if (v !== null && v > maxMetricVal) maxMetricVal = v;
              }
            }
            const hasSummaryTotals = Boolean(
              composition.rowTotals && composition.colTotals && composition.grandTotal
            );
            return (
              <div className={styles.workbenchMatrixWrap}>
                <div className={styles.matrixToolbar}>
                  <p className={styles.matrixBasisNote} data-testid="key-model-matrix-basis-note">
                    {activeMatrixMetric === 'cost'
                      ? t('usage_analytics.key_matrix_basis_cost')
                      : activeMatrixMetric === 'calls'
                        ? t('usage_analytics.key_matrix_basis_calls')
                        : t(`usage_analytics.key_matrix_basis_${activeMatrixMetric}`)}
                  </p>
                  <SegmentedTabs<KeyModelMatrixMetric>
                    ariaLabel={t('usage_analytics.key_matrix_metric_aria')}
                    items={matrixMetricTabs}
                    activeTab={activeMatrixMetric}
                    onChange={setMatrixMetricOverride}
                    variant="joined"
                    roleMode="group"
                    size="sm"
                    responsiveFullWidth={false}
                  />
                </div>
                <div className={styles.tableWrap}>
                  <table className={styles.matrixTable} data-testid="key-model-matrix">
                    <thead>
                      <tr>
                        <th>{t('usage_analytics.col_api_key')}</th>
                        {composition.models.map((modelCol) => (
                          <th key={modelCol.modelId}>
                            <span className={styles.matrixColHead}>
                              {!modelCol.isOther ? (
                                <AnalyticsEntityIcon
                                  candidates={[modelCol.label, modelCol.filterValue]}
                                  kind="model"
                                  size={14}
                                />
                              ) : null}
                              <span>{modelCol.label}</span>
                            </span>
                          </th>
                        ))}
                        {hasSummaryTotals ? (
                          <th className={styles.matrixTotalHeader}>
                            {t('usage_analytics.key_matrix_total')}
                          </th>
                        ) : null}
                      </tr>
                    </thead>
                    <tbody>
                      {composition.keys.map((keyRow) => {
                        const rowTotalCell = composition.rowTotals?.[keyRow.keyId];
                        return (
                          <tr key={keyRow.keyId}>
                            <th scope="row" className={styles.matrixRowHeader}>
                              {keyRow.label}
                            </th>
                            {composition.models.map((modelCol) => {
                              const cell = composition.cells[keyRow.keyId]?.[modelCol.modelId];
                              const clickable =
                                Boolean(cell && cell.calls > 0) &&
                                !modelCol.isOther &&
                                Boolean(keyRow.filterValue && modelCol.filterValue);
                              const keySelected =
                                activeFilters.apiKeyHashes && activeFilters.apiKeyHashes.length > 0
                                  ? activeFilters.apiKeyHashes.some(
                                      (hash) => hash.toLowerCase() === keyRow.filterValue.toLowerCase()
                                    )
                                  : activeFilters.apiKeyHash.toLowerCase() ===
                                    keyRow.filterValue.toLowerCase();
                              const isPairSelected =
                                clickable &&
                                keySelected &&
                                activeFilters.model === modelCol.filterValue;
                              const metricVal = getCellMetricValue(cell);
                              const dynamicIntensity =
                                activeMatrixMetric === 'cost'
                                  ? matrixHeatUsesCost
                                    ? Math.min(1, Math.max(0, cell?.heatIntensity ?? 0))
                                    : 0
                                  : metricVal !== null && maxMetricVal > 0
                                    ? Math.min(1, Math.max(0, metricVal / maxMetricVal))
                                    : 0;
                              const heatPct =
                                metricVal !== null ? Math.round(5 + dynamicIntensity * 20) : 0;
                              const cellTitle =
                                cell && cell.calls > 0
                                  ? `${keyRow.label} × ${modelCol.label} · ${formatCellMetricValue(metricVal)} · ${formatCompactNumber(cell.calls)} calls (${cell.pricedCalls}/${cell.calls} priced)`
                                  : undefined;
                              return (
                                <td
                                  key={modelCol.modelId}
                                  className={[
                                    styles.matrixCell,
                                    isPairSelected ? styles.matrixCellActive : '',
                                  ]
                                    .filter(Boolean)
                                    .join(' ')}
                                >
                                  {cell && cell.calls > 0 ? (
                                    <button
                                      type="button"
                                      className={styles.matrixCellButton}
                                      style={
                                        heatPct > 0
                                          ? {
                                              background: `color-mix(in srgb, var(--primary-color) ${heatPct}%, transparent)`,
                                            }
                                          : undefined
                                      }
                                      title={cellTitle}
                                      disabled={!clickable}
                                      aria-pressed={isPairSelected}
                                      onClick={() => {
                                        if (clickable) {
                                          onSelectKeyModelPair(
                                            keyRow.filterValue,
                                            modelCol.filterValue
                                          );
                                        }
                                      }}
                                    >
                                      <strong>{formatCellMetricValue(metricVal)}</strong>
                                      <span>{formatCellSubline(cell, keyRow.totalTokens, keyRow.totalCostUsd ?? 0)}</span>
                                    </button>
                                  ) : (
                                    <span className={styles.matrixCellEmpty}>
                                      {UNAVAILABLE_COST_DISPLAY}
                                    </span>
                                  )}
                                </td>
                              );
                            })}
                            {hasSummaryTotals ? (
                              <td className={styles.matrixTotalCell}>
                                {rowTotalCell && rowTotalCell.calls > 0 ? (
                                  <div className={styles.matrixTotalContent}>
                                    <strong>
                                      {formatCellMetricValue(getCellMetricValue(rowTotalCell))}
                                    </strong>
                                    <span>{formatCompactNumber(rowTotalCell.calls)}</span>
                                  </div>
                                ) : (
                                  <span className={styles.matrixCellEmpty}>
                                    {UNAVAILABLE_COST_DISPLAY}
                                  </span>
                                )}
                              </td>
                            ) : null}
                          </tr>
                        );
                      })}
                    </tbody>
                    {hasSummaryTotals && composition.colTotals && composition.grandTotal ? (
                      <tfoot>
                        <tr className={styles.matrixTotalRow}>
                          <th scope="row" className={styles.matrixRowHeader}>
                            {t('usage_analytics.key_matrix_total')}
                          </th>
                          {composition.models.map((modelCol) => {
                            const colTotalCell = composition.colTotals?.[modelCol.modelId];
                            return (
                              <td key={`total-${modelCol.modelId}`} className={styles.matrixTotalCell}>
                                {colTotalCell && colTotalCell.calls > 0 ? (
                                  <div className={styles.matrixTotalContent}>
                                    <strong>
                                      {formatCellMetricValue(getCellMetricValue(colTotalCell))}
                                    </strong>
                                    <span>{formatCompactNumber(colTotalCell.calls)}</span>
                                  </div>
                                ) : (
                                  <span className={styles.matrixCellEmpty}>
                                    {UNAVAILABLE_COST_DISPLAY}
                                  </span>
                                )}
                              </td>
                            );
                          })}
                          <td className={styles.matrixGrandTotalCell}>
                            <div className={styles.matrixTotalContent}>
                              <strong>
                                {formatCellMetricValue(getCellMetricValue(composition.grandTotal))}
                              </strong>
                              <span>{formatCompactNumber(composition.grandTotal.calls)}</span>
                            </div>
                          </td>
                        </tr>
                      </tfoot>
                    ) : null}
                  </table>
                </div>
              </div>
            );
          })()
        )
      ) : activeDim === 'clients' ? (
        clientsError ? (
          <div className={styles.workbenchEmptyWrap}>
            <p className={styles.inlineErrorText}>{clientsError}</p>
          </div>
        ) : clientsLoading && clientRows.length === 0 ? (
          <div className={styles.workbenchEmptyWrap}>
            <EmptyState variant="canvas" title={t('common.loading')} description="" />
          </div>
        ) : visibleClientRows.length === 0 ? (
          <div className={styles.workbenchEmptyWrap}>
            <EmptyState
              variant="canvas"
              title={t('usage_analytics.empty_title')}
              description={t('usage_analytics.empty_description')}
            />
          </div>
        ) : (
          <div className={styles.tableWrap} data-testid="client-attribution-card">
            <table className={styles.workbenchTable} data-testid="workbench-table-clients">
              <thead>
                <tr>
                  <th className={styles.workbenchColEntity}>{entityColLabel}</th>
                  <th
                    className={styles.workbenchColNum}
                    aria-sort={getClientAriaSort('calls')}
                  >
                    {renderClientSortHeader('calls', t('usage_analytics.col_requests'))}
                  </th>
                  <th
                    className={styles.workbenchColNum}
                    aria-sort={getClientAriaSort('successRate')}
                  >
                    {renderClientSortHeader('successRate', t('usage_analytics.col_success_rate'))}
                  </th>
                  <th
                    className={styles.workbenchColNum}
                    aria-sort={getClientAriaSort('avgLatencyMs')}
                  >
                    {renderClientSortHeader('avgLatencyMs', t('usage_analytics.col_avg_latency'))}
                  </th>
                  <th
                    className={styles.workbenchColShare}
                    aria-sort={getClientAriaSort('sharePct')}
                  >
                    {renderClientSortHeader('sharePct', t('usage_analytics.workbench_share_calls'))}
                  </th>
                  <th className={styles.workbenchColAction}>{t('usage_analytics.col_action')}</th>
                </tr>
              </thead>
              <tbody>
                {visibleClientRows.map((row) => {
                  const isSelected = activeFilters.clientCategory === row.category;
                  const sharePct = row.share_pct ?? 0;
                  const shareRatio = Math.min(1, Math.max(0, sharePct / 100));
                  const rawPrefixes = Array.isArray(row.raw_prefixes)
                    ? row.raw_prefixes.filter((prefix) => Boolean(prefix && prefix.trim()))
                    : [];
                  const topPrefixes = rawPrefixes.slice(0, 3);
                  // Redacted client prefixes are displayed inline (top 3) and in tooltip; never included in URLs or CSV exports.
                  const hoverPrefixes =
                    rawPrefixes.length > 0 ? rawPrefixes.join(', ') : undefined;
                  const successPct = row.success_rate ?? 0;
                  const rateClass = getSuccessRateClass(successPct / 100);
                  const displayName = t(`usage_analytics.client_category.${row.category}`, {
                    defaultValue: row.category,
                  });
                  const clientIcon = resolveAnalyticsEntityIcon(
                    [row.category, displayName, ...topPrefixes],
                    resolvedTheme,
                    'client'
                  );
                  return (
                    <tr
                      key={row.category}
                      className={[
                        styles.workbenchRow,
                        isSelected ? styles.workbenchRowActive : '',
                      ]
                        .filter(Boolean)
                        .join(' ')}
                      data-dimmed={isCurrentDimNarrowed && !isSelected ? 'true' : undefined}
                      onClick={() => onInspectClientCategory(row)}
                    >
                      <td className={styles.workbenchEntityCell}>
                        <div className={styles.workbenchEntityPrimary}>
                          <button
                            type="button"
                            className={styles.workbenchEntityTrigger}
                            aria-pressed={isSelected}
                            title={hoverPrefixes ?? displayName}
                            data-testid={`client-category-row-${row.category}`}
                            onClick={(event) => {
                              event.stopPropagation();
                              onToggleDimension('clientCategory', row.category);
                            }}
                          >
                            {clientIcon ? (
                              <img
                                src={clientIcon}
                                alt=""
                                aria-hidden="true"
                                className={styles.workbenchBrandIcon}
                              />
                            ) : null}
                            <span className={styles.workbenchEntityName}>{displayName}</span>
                          </button>
                          {topPrefixes.length > 0 ? (
                            <span
                              className={styles.workbenchPrefixRow}
                              aria-label={t('usage_analytics.client_top_prefixes_label')}
                              data-testid={`client-prefixes-${row.category}`}
                            >
                              {topPrefixes.map((prefix) => (
                                <span key={prefix} className={styles.clientPrefixPill}>
                                  {prefix}
                                </span>
                              ))}
                            </span>
                          ) : null}
                        </div>
                      </td>
                      <td className={styles.workbenchNumCell}>
                        <strong>{formatCompactNumber(row.calls)}</strong>
                      </td>
                      <td className={[styles.workbenchNumCell, rateClass].filter(Boolean).join(' ')}>
                        {successPct.toFixed(1)}%
                      </td>
                      <td className={styles.workbenchNumCell}>
                        {row.avg_latency_ms === null
                          ? UNAVAILABLE_COST_DISPLAY
                          : formatDurationMs(row.avg_latency_ms)}
                      </td>
                      <td className={styles.workbenchShareCell}>
                        <div className={styles.workbenchShareInner}>
                          <span className={styles.workbenchShareTrack} aria-hidden="true">
                            <span
                              className={styles.workbenchShareFill}
                              style={{ width: `${(shareRatio * 100).toFixed(1)}%` } as CSSProperties}
                            />
                          </span>
                          <span className={styles.workbenchShareText}>{sharePct.toFixed(1)}%</span>
                        </div>
                      </td>
                      <td className={styles.workbenchActionCell}>
                        <div className={styles.workbenchActions}>
                          <button
                            type="button"
                            className={[
                              styles.workbenchFilterIconBtn,
                              isSelected ? styles.workbenchFilterIconBtnActive : '',
                            ]
                              .filter(Boolean)
                              .join(' ')}
                            aria-pressed={isSelected}
                            aria-label={
                              isSelected
                                ? t('usage_analytics.clear_filter')
                                : t('usage_analytics.filter_this_key')
                            }
                            title={
                              isSelected
                                ? t('usage_analytics.clear_filter')
                                : t('usage_analytics.filter_this_key')
                            }
                            onClick={(event) => {
                              event.stopPropagation();
                              onToggleDimension('clientCategory', row.category);
                            }}
                          >
                            <IconFilter size={13} />
                          </button>
                          <button
                            type="button"
                            className={styles.workbenchInspectBtn}
                            aria-label={t('usage_analytics.inspect_entity_aria', {
                              name: displayName,
                            })}
                            data-testid={`inspect-client-${row.category}`}
                            onClick={(event) => {
                              event.stopPropagation();
                              onInspectClientCategory(row);
                            }}
                          >
                            <span>{t('usage_analytics.key_action_inspect')}</span>
                            <IconChevronRight size={13} />
                          </button>
                        </div>
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        )
      ) : visibleCubeRows.length === 0 ? (
        <div className={styles.workbenchEmptyWrap}>
          <EmptyState
            variant="canvas"
            title={t('usage_analytics.empty_title')}
            description={t('usage_analytics.empty_description')}
          />
        </div>
      ) : (
        <div className={styles.tableWrap}>
          <table
            className={styles.workbenchTable}
            data-testid={
              activeDim === 'apiKeys' ? 'key-comparison-table' : `workbench-table-${activeDim}`
            }
          >
            <thead>
              <tr>
                <th className={styles.workbenchColEntity}>{entityColLabel}</th>
                <th className={styles.workbenchColSpark} title={sparklineTitleHint}>
                  {sparklineColumnLabel}
                </th>
                <th
                  className={styles.workbenchColNum}
                  aria-sort={getCubeAriaSort('costUsd')}
                >
                  {renderCubeSortHeader('costUsd', t('usage_analytics.col_cost'))}
                </th>
                <th
                  className={styles.workbenchColNum}
                  aria-sort={getCubeAriaSort('totalTokens')}
                >
                  {renderCubeSortHeader(
                    'totalTokens',
                    tokenScope === 'net'
                      ? t('usage_analytics.col_net_tokens')
                      : t('usage_analytics.col_tokens')
                  )}
                </th>
                <th
                  className={styles.workbenchColNum}
                  aria-sort={getCubeAriaSort('calls')}
                >
                  {renderCubeSortHeader('calls', t('usage_analytics.col_requests'))}
                </th>
                <th
                  className={styles.workbenchColNum}
                  aria-sort={getCubeAriaSort('cacheHitRate')}
                >
                  {renderCubeSortHeader('cacheHitRate', t('usage_analytics.col_cache_hit'))}
                </th>
                <th
                  className={styles.workbenchColNum}
                  aria-sort={getCubeAriaSort('successRate')}
                >
                  {renderCubeSortHeader('successRate', t('usage_analytics.col_success_rate'))}
                </th>
                <th
                  className={styles.workbenchColNum}
                  aria-sort={getCubeAriaSort('avgLatencyMs')}
                >
                  {renderCubeSortHeader('avgLatencyMs', t('usage_analytics.col_avg_latency'))}
                </th>
                <th
                  className={styles.workbenchColShare}
                  aria-sort={getCubeAriaSort('share')}
                >
                  {renderCubeSortHeader('share', shareColumnLabel)}
                </th>
                <th className={styles.workbenchColAction}>{t('usage_analytics.col_action')}</th>
              </tr>
            </thead>
            <tbody>
              {visibleCubeRows.map((row) => {
                const dimSingular = DIMENSION_SINGULAR[activeDim];
                const filterKey = DIMENSION_FILTER_KEY[activeDim];
                const isSelected = isCubeRowSelected(activeDim, row);
                const displayLabel = resolveCubeLabel(activeDim, row);
                const masked = activeDim === 'apiKeys' ? maskApiKeyHash(row.rawKey) : '';
                const lastActiveLabel =
                  activeDim === 'apiKeys' ? formatCompactBucketTime(row.lastActiveBucketMs) : '';
                const rowShare = getRowShare(row);
                const shareRatio = Math.min(1, Math.max(0, rowShare));
                const costText =
                  pricingUnavailable || row.costUsd === null
                    ? UNAVAILABLE_COST_DISPLAY
                    : formatUsageUsd(row.costUsd);
                const costTitle =
                  !pricingUnavailable && row.costPerCall !== null
                    ? `${t('usage_analytics.col_cost_per_call')}: ${formatUsageUsd(
                        row.costPerCall,
                        { unitPrice: true }
                      )}`
                    : undefined;
                const latencyTitle =
                  row.avgTtftMs !== null
                    ? `${t('usage_analytics.ttft_short')} ${formatDurationMs(row.avgTtftMs)}`
                    : undefined;
                const rateClass = getSuccessRateClass(row.successRate);
                const hasInputs = hasRowInputTokens(row);
                const cacheClass = hasInputs ? getCacheRateClass(row.cacheHitRate) : '';
                const entityIcon =
                  activeDim === 'apiKeys'
                    ? null
                    : resolveAnalyticsEntityIcon(
                        activeDim === 'credentials'
                          ? [row.provider, row.label, row.rawKey]
                          : [row.label, row.rawKey],
                        resolvedTheme,
                        activeDim === 'models'
                          ? 'model'
                          : activeDim === 'providers'
                            ? 'provider'
                            : 'credential'
                      );
                return (
                  <tr
                    key={row.id}
                    className={[
                      styles.workbenchRow,
                      isSelected ? styles.workbenchRowActive : '',
                    ]
                      .filter(Boolean)
                      .join(' ')}
                    data-dimmed={
                      isCurrentDimNarrowed && isCandidatePreservedDim && !isSelected
                        ? 'true'
                        : undefined
                    }
                    onClick={() => onInspectCubeEntity(row)}
                  >
                    <td className={styles.workbenchEntityCell}>
                      <div className={styles.workbenchEntityPrimary}>
                        <button
                          type="button"
                          className={styles.workbenchEntityTrigger}
                          disabled={!row.filterValue}
                          aria-pressed={isSelected}
                          title={displayLabel}
                          data-testid={`rank-row-${dimSingular}-${row.id}`}
                          onClick={(event) => {
                            event.stopPropagation();
                            if (row.filterValue) onToggleDimension(filterKey, row.filterValue);
                          }}
                        >
                          {entityIcon ? (
                            <img
                              src={entityIcon}
                              alt=""
                              aria-hidden="true"
                              className={styles.workbenchBrandIcon}
                            />
                          ) : null}
                          <span className={styles.workbenchEntityName}>{displayLabel}</span>
                        </button>
                        {activeDim === 'apiKeys' && masked !== '-' && masked !== row.label ? (
                          <span className={styles.keyMaskedSub}>{masked}</span>
                        ) : null}
                        {activeDim === 'apiKeys' && lastActiveLabel ? (
                          <span
                            className={styles.workbenchLastActive}
                            title={t('usage_analytics.workbench_last_active_hint')}
                          >
                            {t('usage_analytics.workbench_last_active_short', {
                              time: lastActiveLabel,
                            })}
                          </span>
                        ) : null}
                        {activeDim === 'apiKeys' && row.apiKeyCopyValue ? (
                          <button
                            type="button"
                            className={styles.inlineIconButton}
                            aria-label={t('usage_analytics.copy_api_key')}
                            title={t('usage_analytics.copy_api_key')}
                            onClick={(event) => {
                              event.stopPropagation();
                              void handleCopyApiKey(row);
                            }}
                          >
                            {copiedId === row.id ? (
                              <IconCheck size={12} />
                            ) : (
                              <IconCopy size={12} />
                            )}
                          </button>
                        ) : null}
                      </div>
                    </td>
                    <td className={styles.workbenchSparkCell} title={sparklineTitleHint}>
                      <RowMiniSparkline points={getRowSparkline(row)} label={displayLabel} />
                    </td>
                    <td
                      className={[
                        styles.workbenchNumCell,
                        effectiveCubeSort.key === 'costUsd' ? styles.workbenchNumEmphasis : '',
                      ]
                        .filter(Boolean)
                        .join(' ')}
                      title={costTitle}
                    >
                      {costText}
                    </td>
                    <td
                      className={[
                        styles.workbenchNumCell,
                        effectiveCubeSort.key === 'totalTokens' ? styles.workbenchNumEmphasis : '',
                      ]
                        .filter(Boolean)
                        .join(' ')}
                    >
                      {formatCompactNumber(row.totalTokens)}
                    </td>
                    <td
                      className={[
                        styles.workbenchNumCell,
                        effectiveCubeSort.key === 'calls' ? styles.workbenchNumEmphasis : '',
                      ]
                        .filter(Boolean)
                        .join(' ')}
                    >
                      {formatCompactNumber(row.calls)}
                    </td>
                    <td
                      className={[
                        styles.workbenchNumCell,
                        cacheClass,
                        effectiveCubeSort.key === 'cacheHitRate' ? styles.workbenchNumEmphasis : '',
                      ]
                        .filter(Boolean)
                        .join(' ')}
                    >
                      {hasInputs ? `${(row.cacheHitRate * 100).toFixed(1)}%` : UNAVAILABLE_COST_DISPLAY}
                    </td>
                    <td className={[styles.workbenchNumCell, rateClass].filter(Boolean).join(' ')}>
                      {(row.successRate * 100).toFixed(1)}%
                    </td>
                    <td
                      className={[
                        styles.workbenchNumCell,
                        effectiveCubeSort.key === 'avgLatencyMs' ? styles.workbenchNumEmphasis : '',
                      ]
                        .filter(Boolean)
                        .join(' ')}
                      title={latencyTitle}
                    >
                      {row.avgLatencyMs === null
                        ? UNAVAILABLE_COST_DISPLAY
                        : formatDurationMs(row.avgLatencyMs)}
                    </td>
                    <td className={styles.workbenchShareCell}>
                      <div className={styles.workbenchShareInner}>
                        <span className={styles.workbenchShareTrack} aria-hidden="true">
                          <span
                            className={styles.workbenchShareFill}
                            style={{ width: `${(shareRatio * 100).toFixed(1)}%` } as CSSProperties}
                          />
                        </span>
                        <span className={styles.workbenchShareText}>
                          {(rowShare * 100).toFixed(1)}%
                        </span>
                      </div>
                    </td>
                    <td className={styles.workbenchActionCell}>
                      <div className={styles.workbenchActions}>
                        <button
                          type="button"
                          className={[
                            styles.workbenchFilterIconBtn,
                            isSelected ? styles.workbenchFilterIconBtnActive : '',
                          ]
                            .filter(Boolean)
                            .join(' ')}
                          disabled={!row.filterValue}
                          aria-pressed={isSelected}
                          aria-label={
                            isSelected
                              ? t('usage_analytics.clear_filter')
                              : t('usage_analytics.filter_this_key')
                          }
                          title={
                            isSelected
                              ? t('usage_analytics.clear_filter')
                              : t('usage_analytics.filter_this_key')
                          }
                          onClick={(event) => {
                            event.stopPropagation();
                            if (row.filterValue) onToggleDimension(filterKey, row.filterValue);
                          }}
                        >
                          <IconFilter size={13} />
                        </button>
                        <button
                          type="button"
                          className={styles.workbenchInspectBtn}
                          aria-label={t('usage_analytics.inspect_entity_aria', {
                            name: displayLabel,
                          })}
                          data-testid={`inspect-${dimSingular}-${row.id}`}
                          onClick={(event) => {
                            event.stopPropagation();
                            onInspectCubeEntity(row);
                          }}
                        >
                          <span>{t('usage_analytics.key_action_inspect')}</span>
                          <IconChevronRight size={13} />
                        </button>
                      </div>
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}

      {canExpand ? (
        <div className={styles.workbenchFooter}>
          <Button
            type="button"
            variant="ghost"
            size="sm"
            onClick={() => setExpanded((prev) => !prev)}
          >
            {expanded
              ? t('usage_analytics.show_top_n', { count: WORKBENCH_PREVIEW_LIMIT })
              : t('usage_analytics.show_all_count', { count: totalCurrentRows })}
          </Button>
        </div>
      ) : null}
    </section>
  );
}
