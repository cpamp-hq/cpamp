import { describe, expect, it } from 'vitest';
import type { ApiKeyDisplayInfo, MonitoringAuthMeta } from '@/entities/monitoring';
import {
  ANALYTICS_CUBE_COLUMNS,
  type AnalyticsCubeComparison,
  type AnalyticsCubePricing,
  type AnalyticsCubeResponse,
} from '@/services/api/usageService';
import { buildSourceInfoMap } from '@/utils/sourceResolver';
import type { UsageCredentialDisplayContext } from './types';
import {
  CUBE_COL,
  INVALID_API_KEY_SENTINEL,
  computeEntityRankings,
  computeHeadlineMetrics,
  computeKeyModelComposition,
  computeSankeyFlow,
  computeTokenAnatomy,
  computeTrendSeries,
  extractFacetOptions,
  filterCubeRows,
  formatPartialPricingPercent,
  formatUsageUsd,
  hasActiveCubeDimensionFilters,
} from './cubePivot';

const HOUR_MS = 60 * 60 * 1000;
const BASE_HOUR_MS = Date.UTC(2026, 6, 1, 10, 0, 0);

interface RowInput {
  bucketMs?: number;
  modelIdx?: number;
  providerIdx?: number;
  apiKeyIdx?: number;
  credentialIdx?: number;
  failed?: 0 | 1;
  calls?: number;
  inputTokens?: number;
  outputTokens?: number;
  reasoningTokens?: number;
  uncachedInputTokens?: number;
  cacheReadTokens?: number;
  cacheCreationTokens?: number;
  regularOutputTokens?: number;
  totalTokens?: number;
  costUsd?: number;
  pricedCalls?: number;
  latencySumMs?: number;
  latencySamples?: number;
  ttftSumMs?: number;
  ttftSamples?: number;
  streamCalls?: number;
  streamOutputTokens?: number;
  streamDecodeMsSum?: number;
  pricedTotalTokens?: number;
  cacheSimCalls?: number;
  cacheSimActualCostUsd?: number;
  cacheSimNoCacheCostUsd?: number;
}

const makeRow = (input: RowInput = {}): number[] => {
  const row = new Array<number>(ANALYTICS_CUBE_COLUMNS.length).fill(0);
  row[CUBE_COL.BUCKET_MS] = input.bucketMs ?? BASE_HOUR_MS;
  row[CUBE_COL.MODEL_IDX] = input.modelIdx ?? 0;
  row[CUBE_COL.PROVIDER_IDX] = input.providerIdx ?? 0;
  row[CUBE_COL.API_KEY_IDX] = input.apiKeyIdx ?? 0;
  row[CUBE_COL.CREDENTIAL_IDX] = input.credentialIdx ?? 0;
  row[CUBE_COL.FAILED] = input.failed ?? 0;
  row[CUBE_COL.CALLS] = input.calls ?? 1;
  row[CUBE_COL.INPUT_TOKENS] = input.inputTokens ?? 100;
  row[CUBE_COL.OUTPUT_TOKENS] = input.outputTokens ?? 50;
  row[CUBE_COL.REASONING_TOKENS] = input.reasoningTokens ?? 10;
  row[CUBE_COL.UNCACHED_INPUT_TOKENS] = input.uncachedInputTokens ?? 40;
  row[CUBE_COL.CACHE_READ_TOKENS] = input.cacheReadTokens ?? 50;
  row[CUBE_COL.CACHE_CREATION_TOKENS] = input.cacheCreationTokens ?? 10;
  row[CUBE_COL.REGULAR_OUTPUT_TOKENS] = input.regularOutputTokens ?? 40;
  row[CUBE_COL.TOTAL_TOKENS] = input.totalTokens ?? 150;
  row[CUBE_COL.COST_USD] = input.costUsd ?? 0.25;
  row[CUBE_COL.PRICED_CALLS] = input.pricedCalls ?? 1;
  row[CUBE_COL.LATENCY_SUM_MS] = input.latencySumMs ?? 400;
  row[CUBE_COL.LATENCY_SAMPLES] = input.latencySamples ?? 1;
  row[CUBE_COL.TTFT_SUM_MS] = input.ttftSumMs ?? 120;
  row[CUBE_COL.TTFT_SAMPLES] = input.ttftSamples ?? 1;
  row[CUBE_COL.STREAM_CALLS] = input.streamCalls ?? 1;
  row[CUBE_COL.STREAM_OUTPUT_TOKENS] = input.streamOutputTokens ?? 50;
  row[CUBE_COL.STREAM_DECODE_MS_SUM] = input.streamDecodeMsSum ?? 500;
  row[CUBE_COL.PRICED_TOTAL_TOKENS] =
    input.pricedTotalTokens ??
    (row[CUBE_COL.PRICED_CALLS] >= row[CUBE_COL.CALLS] && row[CUBE_COL.PRICED_CALLS] > 0
      ? row[CUBE_COL.TOTAL_TOKENS]
      : 0);
  row[CUBE_COL.CACHE_SIM_CALLS] = input.cacheSimCalls ?? 0;
  row[CUBE_COL.CACHE_SIM_ACTUAL_COST_USD] = input.cacheSimActualCostUsd ?? 0;
  row[CUBE_COL.CACHE_SIM_NO_CACHE_COST_USD] = input.cacheSimNoCacheCostUsd ?? 0;
  return row;
};

const sampleCube = (): AnalyticsCubeResponse => ({
  generated_at_ms: BASE_HOUR_MS + 3 * HOUR_MS,
  source: 'cube',
  window: {
    from_ms: BASE_HOUR_MS,
    to_ms: BASE_HOUR_MS + 3 * HOUR_MS,
    timezone: 'UTC',
    requested_granularity: 'auto',
    granularity: 'hour',
    coarsened: false,
    first_stored_ms: BASE_HOUR_MS - HOUR_MS,
  },
  coverage: {
    scope: 'time_range',
    mode: 'core_aggregate',
    raw_complete: true,
    core_aggregate_used: true,
    raw_event_count: 10,
    raw_deleted_event_count: 0,
    min_deleted_timestamp_ms: 0,
    max_deleted_timestamp_ms: 0,
    fidelity_limitations: [],
  },
  pricing: {
    pricing_unavailable: false,
    priced_requests: 10,
    total_requests: 10,
    priced_ratio: 1,
    historical_banding_partial: false,
  },
  dims: {
    models: ['gpt-5', 'claude-sonnet'],
    providers: ['Codex', 'Anthropic'],
    api_keys: ['hash_prod_001', 'hash_dev_002', 'unknown-client-api-key:anonymous'],
    credentials: ['auth-idx-1', 'cred-backup.json'],
  },
  columns: ANALYTICS_CUBE_COLUMNS,
  rows: [
    makeRow({
      bucketMs: BASE_HOUR_MS,
      modelIdx: 0,
      providerIdx: 0,
      apiKeyIdx: 0,
      credentialIdx: 0,
      failed: 0,
      calls: 4,
      uncachedInputTokens: 200,
      cacheReadTokens: 600,
      cacheCreationTokens: 200,
      regularOutputTokens: 300,
      reasoningTokens: 100,
      totalTokens: 1400,
      costUsd: 1.6,
      pricedCalls: 4,
      latencySumMs: 1200,
      latencySamples: 4,
      ttftSumMs: 400,
      ttftSamples: 4,
      streamCalls: 4,
      streamOutputTokens: 400,
      streamDecodeMsSum: 2000,
    }),
    makeRow({
      bucketMs: BASE_HOUR_MS + 2 * HOUR_MS,
      modelIdx: 1,
      providerIdx: 1,
      apiKeyIdx: 1,
      credentialIdx: 1,
      failed: 1,
      calls: 2,
      uncachedInputTokens: 100,
      cacheReadTokens: 0,
      cacheCreationTokens: 0,
      regularOutputTokens: 80,
      reasoningTokens: 20,
      totalTokens: 200,
      costUsd: 0.4,
      pricedCalls: 2,
      latencySumMs: 1000,
      latencySamples: 2,
      ttftSumMs: 300,
      ttftSamples: 2,
      streamCalls: 2,
      streamOutputTokens: 100,
      streamDecodeMsSum: 1000,
    }),
    makeRow({
      bucketMs: BASE_HOUR_MS + 2 * HOUR_MS,
      modelIdx: 0,
      providerIdx: 0,
      apiKeyIdx: 2,
      credentialIdx: 0,
      failed: 0,
      calls: 4,
      uncachedInputTokens: 100,
      cacheReadTokens: 200,
      cacheCreationTokens: 0,
      regularOutputTokens: 100,
      reasoningTokens: 0,
      totalTokens: 400,
      costUsd: 0,
      pricedCalls: 0,
      latencySumMs: 800,
      latencySamples: 4,
      ttftSumMs: 200,
      ttftSamples: 4,
      streamCalls: 0,
      streamOutputTokens: 0,
      streamDecodeMsSum: 0,
    }),
  ],
});

const apiKeyMap = (): ReadonlyMap<string, ApiKeyDisplayInfo> =>
  new Map<string, ApiKeyDisplayInfo>([
    [
      'hash_prod_001',
      {
        label: 'Prod Gateway',
        masked: 'sk-****only',
        displayName: 'Prod Gateway',
        copyValue: 'sk-prod-copy-only',
        apiKeyId: 'key_prod',
      },
    ],
    [
      'hash_dev_002',
      {
        label: 'Dev Sandbox',
        masked: 'sk-****0002',
        displayName: 'Dev Sandbox',
      },
    ],
  ]);

const credentialContext = (): UsageCredentialDisplayContext => {
  const authMetaMap = new Map<string, MonitoringAuthMeta>([
    [
      'auth-idx-1',
      {
        authIndex: 'auth-idx-1',
        label: 'Primary Codex Account',
        account: 'ops@example.com',
        provider: 'codex',
        status: 'active',
        disabled: false,
        unavailable: false,
        runtimeOnly: false,
        planType: 'pro',
        updatedAt: '2026-07-01T00:00:00Z',
      },
    ],
  ]);
  return {
    authMetaMap,
    authFileMap: new Map([['auth-idx-1', { name: 'codex-primary.json', type: 'codex' }]]),
    sourceInfoMap: buildSourceInfoMap({}),
    channelByAuthIndex: new Map(),
  };
};

describe('cubePivot', () => {
  it('detects active dimension filters and returns empty rows on sentinel api key', () => {
    expect(hasActiveCubeDimensionFilters({})).toBe(false);
    expect(hasActiveCubeDimensionFilters({ model: 'all', provider: 'all', status: 'all' })).toBe(
      false
    );
    expect(hasActiveCubeDimensionFilters({ model: 'gpt-5' })).toBe(true);
    expect(hasActiveCubeDimensionFilters({ credential: 'auth-idx-1' })).toBe(true);
    expect(hasActiveCubeDimensionFilters({ apiKeyHash: INVALID_API_KEY_SENTINEL })).toBe(true);

    const cube = sampleCube();
    expect(
      filterCubeRows(cube, { apiKeyHash: INVALID_API_KEY_SENTINEL }, apiKeyMap(), credentialContext())
    ).toEqual([]);
    expect(
      filterCubeRows(
        cube,
        { apiKeyHashes: ['hash_prod_001', INVALID_API_KEY_SENTINEL] },
        apiKeyMap(),
        credentialContext()
      )
    ).toEqual([]);
  });

  it('filters cube rows client-side by model, provider, multi-hash apiKeyHashes, credential, status, and searchQuery', () => {
    const cube = sampleCube();
    const keys = apiKeyMap();
    const creds = credentialContext();

    expect(filterCubeRows(cube, { model: 'claude-sonnet' }, keys, creds)).toHaveLength(1);
    expect(filterCubeRows(cube, { provider: 'CODEX' }, keys, creds)).toHaveLength(2);
    expect(
      filterCubeRows(cube, { apiKeyHashes: ['hash_prod_001', 'hash_dev_002'] }, keys, creds)
    ).toHaveLength(2);
    expect(filterCubeRows(cube, { credential: 'Primary Codex Account' }, keys, creds)).toHaveLength(
      2
    );
    expect(filterCubeRows(cube, { status: 'failed' }, keys, creds)).toHaveLength(1);
    expect(filterCubeRows(cube, { searchQuery: 'prod gateway' }, keys, creds)).toHaveLength(1);
    expect(filterCubeRows(cube, { searchQuery: 'cred-backup' }, keys, creds)).toHaveLength(1);
  });

  it('computes headline metrics, three-state pricing, partial pricing, and masks comparison when filtered', () => {
    const cube = sampleCube();
    const pricingPartial: AnalyticsCubePricing = {
      pricing_unavailable: false,
      priced_requests: 6,
      total_requests: 10,
      priced_ratio: 0.6,
      historical_banding_partial: true,
    };
    const comparison: AnalyticsCubeComparison = {
      window: cube.window,
      coverage: cube.coverage,
      pricing: {
        pricing_unavailable: false,
        priced_requests: 8,
        total_requests: 8,
        priced_ratio: 1,
        historical_banding_partial: false,
      },
      baseline_mode: 'robust',
      active_buckets: 3,
      metrics: {
        cost_usd: {
          current: 2,
          previous: 1.5,
          baseline: 1.5,
          delta: 0.5,
          delta_pct: 33.3,
          kind: 'normal',
        },
        total_tokens: {
          current: 2000,
          previous: 1000,
          baseline: 1000,
          delta: 1000,
          delta_pct: 100,
          kind: 'normal',
        },
        calls: {
          current: 10,
          previous: 0,
          baseline: 0,
          delta: 10,
          delta_pct: null,
          kind: 'new',
        },
        avg_latency_ms: {
          current: 300,
          previous: 290,
          baseline: 295,
          delta: 5,
          delta_pct: 1.7,
          kind: 'noise',
        },
      },
      series: [],
    };

    const unfiltered = computeHeadlineMetrics(cube.rows, pricingPartial, comparison, false);
    expect(unfiltered.calls).toBe(10);
    expect(unfiltered.failedCalls).toBe(2);
    expect(unfiltered.successRate).toBeCloseTo(0.8);
    expect(unfiltered.totalTokens).toBe(2000);
    expect(unfiltered.costUsd).toBeCloseTo(2);
    expect(unfiltered.isPartialPricing).toBe(true);
    expect(unfiltered.pricedRatio).toBeCloseTo(0.6);
    expect(unfiltered.historicalBandingPartial).toBe(true);
    expect(unfiltered.avgLatencyMs).toBeCloseTo(300);
    expect(unfiltered.avgTtftMs).toBeCloseTo(90);
    expect(unfiltered.avgStreamTps).toBeCloseTo((500 * 1000) / 3000);
    expect(unfiltered.comparisonAvailable).toBe(true);
    expect(unfiltered.comparisons.calls.kind).toBe('new');
    expect(unfiltered.comparisons.avgLatencyMs.kind).toBe('noise');

    const filtered = computeHeadlineMetrics(cube.rows, pricingPartial, comparison, true);
    expect(filtered.comparisonAvailable).toBe(false);
    expect(filtered.baselineMode).toBe('unavailable');

    const unavailable = computeHeadlineMetrics(
      cube.rows,
      { ...pricingPartial, pricing_unavailable: true },
      comparison,
      false
    );
    expect(unavailable.pricingUnavailable).toBe(true);
    expect(unavailable.costUsd).toBeNull();
    expect(unavailable.comparisons.costUsd.kind).toBe('unavailable');

    const unpricedComparison = computeHeadlineMetrics(
      cube.rows,
      pricingPartial,
      {
        ...comparison,
        pricing: {
          pricing_unavailable: false,
          priced_requests: 0,
          total_requests: 5,
          priced_ratio: 0,
          historical_banding_partial: false,
        },
      },
      false
    );
    expect(unpricedComparison.comparisons.costUsd.kind).toBe('unavailable');

    const zeroPriced = computeHeadlineMetrics([cube.rows[2]], cube.pricing, null, false);
    expect(zeroPriced.pricedCalls).toBe(0);
    expect(zeroPriced.costUsd).toBeNull();
  });

  it('computes 5-segment non-overlapping token anatomy with all and net shares', () => {
    const cube = sampleCube();
    const anatomy = computeTokenAnatomy(cube.rows);

    expect(anatomy.uncachedInput).toBe(400);
    expect(anatomy.cacheRead).toBe(800);
    expect(anatomy.cacheWrite).toBe(200);
    expect(anatomy.regularOutput).toBe(480);
    expect(anatomy.reasoningOutput).toBe(120);
    expect(anatomy.totalWithCache).toBe(2000);
    expect(anatomy.netTokens).toBe(1200);
    expect(anatomy.cacheHitRate).toBeCloseTo(800 / 1400);
    expect(anatomy.reasoningShare).toBeCloseTo(120 / 600);

    const shareAllSum = anatomy.segments.reduce((sum, seg) => sum + seg.shareAll, 0);
    const shareNetSum = anatomy.segments.reduce((sum, seg) => sum + seg.shareNet, 0);
    expect(shareAllSum).toBeCloseTo(1);
    expect(shareNetSum).toBeCloseTo(1);
    expect(anatomy.segments.find((s) => s.key === 'cacheRead')?.shareNet).toBe(0);
  });

  it('zero-fills hourly trend buckets, groups series with tail collapse, and preserves comparison overlay only when unfiltered', () => {
    const cube = sampleCube();
    const trend = computeTrendSeries(
      cube.rows,
      cube.dims,
      'calls',
      'model',
      1,
      [
        { offset_index: 0, bucket_ms: BASE_HOUR_MS - 3 * HOUR_MS, calls: 2, total_tokens: 100, cost_usd: 0.2, avg_latency_ms: 150 },
        { offset_index: 1, bucket_ms: BASE_HOUR_MS - 2 * HOUR_MS, calls: 3, total_tokens: 200, cost_usd: 0.3, avg_latency_ms: 200 },
        { offset_index: 2, bucket_ms: BASE_HOUR_MS - HOUR_MS, calls: 5, total_tokens: 300, cost_usd: 0.5, avg_latency_ms: 250 },
      ],
      {
        granularity: 'hour',
        windowFromMs: BASE_HOUR_MS,
        windowToMs: BASE_HOUR_MS + 3 * HOUR_MS,
        isFiltered: false,
        otherLabel: 'Other Bucket',
      }
    );

    expect(trend.buckets).toEqual([
      BASE_HOUR_MS,
      BASE_HOUR_MS + HOUR_MS,
      BASE_HOUR_MS + 2 * HOUR_MS,
    ]);
    expect(trend.series).toHaveLength(2);
    expect(trend.series[0]).toMatchObject({
      label: 'gpt-5',
      isOther: false,
      values: [4, 0, 4],
    });
    expect(trend.series[1]).toMatchObject({
      label: 'Other Bucket',
      isOther: true,
      values: [0, 0, 2],
    });
    expect(trend.comparisonValues).toEqual([2, 3, 5]);

    const filteredTrend = computeTrendSeries(
      cube.rows,
      cube.dims,
      'latency',
      'total',
      6,
      [{ offset_index: 0, bucket_ms: BASE_HOUR_MS - 3 * HOUR_MS, calls: 2, total_tokens: 100, cost_usd: 0.2, avg_latency_ms: 150 }],
      {
        granularity: 'hour',
        windowFromMs: BASE_HOUR_MS,
        windowToMs: BASE_HOUR_MS + 3 * HOUR_MS,
        isFiltered: true,
      }
    );
    expect(filteredTrend.comparisonValues).toBeNull();
    expect(filteredTrend.series[0].values).toEqual([300, null, 300]);
  });

  it('builds entity rankings, sparklines, key-model composition matrix, sankey flow, and facet options', () => {
    const cube = sampleCube();
    const keys = apiKeyMap();
    const creds = credentialContext();

    const rankings = computeEntityRankings(cube.rows, cube.dims, keys, creds);
    expect(rankings.hasPricedCalls).toBe(true);
    expect(rankings.models.map((m) => m.label)).toEqual(['gpt-5', 'claude-sonnet']);
    expect(rankings.models[0].sparkline).toEqual([4, 4]);
    expect(rankings.providers.map((p) => p.filterValue)).toEqual(['codex', 'anthropic']);
    expect(rankings.apiKeys.find((k) => k.id === 'hash_prod_001')).toMatchObject({
      label: 'Prod Gateway',
      apiKeyCopyValue: 'sk-prod-copy-only',
      canDrill: true,
    });
    expect(rankings.apiKeys.find((k) => k.id === 'unknown-client-api-key')).toMatchObject({
      filterValue: '',
      canDrill: false,
      costUsd: null,
    });
    expect(rankings.credentials.find((c) => c.rawKey === 'auth-idx-1')).toMatchObject({
      account: 'ops@example.com',
      authIndex: 'auth-idx-1',
      authFile: 'codex-primary.json',
    });

    const composition = computeKeyModelComposition(cube.rows, cube.dims, 8, 1, keys, 'Rest');
    expect(composition.models.map((m) => m.modelId)).toEqual(['gpt-5', '__other__']);
    expect(composition.models[1]).toMatchObject({ label: 'Rest', isOther: true, filterValue: '' });
    expect(composition.cells.hash_dev_002.__other__.calls).toBe(2);

    const sankey = computeSankeyFlow(cube.rows, cube.dims, 'calls', 2, keys, 'Rest');
    const col0 = sankey.nodes.filter((n) => n.column === 0);
    expect(col0).toHaveLength(2);
    expect(col0.some((n) => n.isOther && n.label === 'Rest')).toBe(true);
    expect(sankey.links.length).toBeGreaterThan(0);

    const facets = extractFacetOptions(cube, keys, creds);
    expect(facets.models.map((o) => o.value)).toEqual(['claude-sonnet', 'gpt-5']);
    expect(facets.providers.map((o) => o.value)).toEqual(['anthropic', 'codex']);
    expect(facets.apiKeys.map((o) => o.value)).toEqual(['hash_dev_002', 'hash_prod_001']);
    expect(facets.credentials).toHaveLength(2);
  });

  it('keeps a single physical unit for key-model bars under partial pricing and preserves pricedCalls', () => {
    const dims = {
      models: ['gpt-5'],
      providers: ['Codex'],
      api_keys: ['hash_priced', 'hash_unpriced'],
      credentials: ['cred-a'],
    };
    const rows = [
      makeRow({
        bucketMs: BASE_HOUR_MS,
        modelIdx: 0,
        providerIdx: 0,
        apiKeyIdx: 0,
        credentialIdx: 0,
        calls: 2,
        totalTokens: 500,
        costUsd: 1.5,
        pricedCalls: 2,
      }),
      makeRow({
        bucketMs: BASE_HOUR_MS,
        modelIdx: 0,
        providerIdx: 0,
        apiKeyIdx: 1,
        credentialIdx: 0,
        calls: 3,
        totalTokens: 12000,
        costUsd: 0,
        pricedCalls: 0,
      }),
    ];

    const composition = computeKeyModelComposition(rows, dims, 8, 6);
    const gptSeries = composition.series.find((s) => s.modelId === 'gpt-5');
    expect(gptSeries).toBeDefined();
    // Priced key: USD. Unpriced key: 0 (never its 12000 tokens in the USD axis).
    expect(gptSeries!.values).toEqual([1.5, 0]);
    expect(gptSeries!.values).not.toContain(12000);

    const unpricedKey = composition.keys.find((k) => k.keyId === 'hash_unpriced');
    expect(unpricedKey).toMatchObject({ pricedCalls: 0, totalCostUsd: null });
    expect(composition.cells.hash_unpriced['gpt-5']).toMatchObject({
      pricedCalls: 0,
      costUsdRaw: 0,
      totalTokens: 12000,
    });
    const pricedKey = composition.keys.find((k) => k.keyId === 'hash_priced');
    expect(pricedKey).toMatchObject({ pricedCalls: 2, totalCostUsd: 1.5 });

    // With no priced calls anywhere, the bars fall back to tokens.
    const tokenOnly = computeKeyModelComposition([rows[1]], dims, 8, 6);
    expect(tokenOnly.series[0].values).toEqual([12000]);
  });

  it('marks per-bucket cost null when pricedCalls is 0 and keeps comparison only for priced cost trends', () => {
    const dims = {
      models: ['gpt-5'],
      providers: ['Codex'],
      api_keys: ['hash_a'],
      credentials: ['cred-a'],
    };
    const rows = [
      makeRow({
        bucketMs: BASE_HOUR_MS,
        modelIdx: 0,
        providerIdx: 0,
        apiKeyIdx: 0,
        credentialIdx: 0,
        calls: 2,
        totalTokens: 500,
        costUsd: 2,
        pricedCalls: 2,
      }),
      makeRow({
        bucketMs: BASE_HOUR_MS + HOUR_MS,
        modelIdx: 0,
        providerIdx: 0,
        apiKeyIdx: 0,
        credentialIdx: 0,
        calls: 3,
        totalTokens: 12000,
        costUsd: 0,
        pricedCalls: 0,
      }),
    ];

    const trend = computeTrendSeries(rows, dims, 'cost', 'total', 6, null, {
      granularity: 'hour',
      windowFromMs: BASE_HOUR_MS,
      windowToMs: BASE_HOUR_MS + 2 * HOUR_MS,
      isFiltered: false,
    });

    expect(trend.series[0].values).toEqual([2, null]);
    expect(trend.series[0].costByBucket).toEqual([2, null]);
    expect(trend.series[0].pricedCallsByBucket).toEqual([2, 0]);
  });

  it('uses token values in computeKeyModelComposition when pricingUnavailable is true', () => {
    const dims = {
      models: ['gpt-5'],
      providers: ['Codex'],
      api_keys: ['hash_a'],
      credentials: ['cred-a'],
    };
    const rows = [
      makeRow({
        bucketMs: BASE_HOUR_MS,
        modelIdx: 0,
        providerIdx: 0,
        apiKeyIdx: 0,
        credentialIdx: 0,
        calls: 2,
        totalTokens: 750,
        costUsd: 2,
        pricedCalls: 2,
      }),
    ];

    const comp = computeKeyModelComposition(rows, dims, 8, 6, undefined, 'Other', true);
    expect(comp.keys[0].totalCostUsd).toBeNull();

    expect(comp.series[0].values).toEqual([750]);
  });

  it('computes costPerCall over priced calls only and returns null when unpriced', () => {
    const dims = {
      models: ['gpt-5'],
      providers: ['Codex'],
      api_keys: ['hash_partial', 'hash_unpriced'],
      credentials: ['cred-a'],
    };
    const rows = [
      makeRow({
        bucketMs: BASE_HOUR_MS,
        modelIdx: 0,
        providerIdx: 0,
        apiKeyIdx: 0,
        credentialIdx: 0,
        calls: 4,
        costUsd: 2,
        pricedCalls: 4,
      }),
      makeRow({
        bucketMs: BASE_HOUR_MS + HOUR_MS,
        modelIdx: 0,
        providerIdx: 0,
        apiKeyIdx: 0,
        credentialIdx: 0,
        calls: 6,
        costUsd: 0,
        pricedCalls: 0,
      }),
      makeRow({
        bucketMs: BASE_HOUR_MS,
        modelIdx: 0,
        providerIdx: 0,
        apiKeyIdx: 1,
        credentialIdx: 0,
        calls: 5,
        costUsd: 0,
        pricedCalls: 0,
      }),
    ];

    const rankings = computeEntityRankings(rows, dims);
    const partialKey = rankings.apiKeys.find((k) => k.id === 'hash_partial');
    const unpricedKey = rankings.apiKeys.find((k) => k.id === 'hash_unpriced');
    expect(partialKey?.costPerCall).toBeCloseTo(0.5);
    expect(unpricedKey?.costPerCall).toBeNull();
  });

  it('zero-fills unmatched comparison offsets for additive metrics while keeping latency gaps null', () => {
    const cube = sampleCube();
    const sparseComparison = [
      {
        offset_index: 0,
        bucket_ms: BASE_HOUR_MS - 3 * HOUR_MS,
        calls: 2,
        total_tokens: 100,
        cost_usd: 0.2,
        avg_latency_ms: 150,
      },
      {
        offset_index: 2,
        bucket_ms: BASE_HOUR_MS - HOUR_MS,
        calls: 0,
        total_tokens: 0,
        cost_usd: 0,
        avg_latency_ms: 999,
      },
    ];
    const opts = {
      granularity: 'hour' as const,
      windowFromMs: BASE_HOUR_MS,
      windowToMs: BASE_HOUR_MS + 3 * HOUR_MS,
      isFiltered: false,
    };

    expect(
      computeTrendSeries(cube.rows, cube.dims, 'calls', 'total', 6, sparseComparison, opts)
        .comparisonValues
    ).toEqual([2, 0, 0]);
    expect(
      computeTrendSeries(cube.rows, cube.dims, 'tokens', 'total', 6, sparseComparison, opts)
        .comparisonValues
    ).toEqual([100, 0, 0]);
    expect(
      computeTrendSeries(cube.rows, cube.dims, 'cost', 'total', 6, sparseComparison, opts)
        .comparisonValues
    ).toEqual([0.2, 0, 0]);
    expect(
      computeTrendSeries(cube.rows, cube.dims, 'latency', 'total', 6, sparseComparison, opts)
        .comparisonValues
    ).toEqual([150, null, null]);
  });

  it('floors partial pricing percentages below 100% and formats small USD values accurately', () => {
    expect(formatPartialPricingPercent(0, 10)).toBe('0%');
    expect(formatPartialPricingPercent(5, 0)).toBe('0%');
    expect(formatPartialPricingPercent(10, 10)).toBe('100%');
    expect(formatPartialPricingPercent(9997, 10000)).toBe('99.9%');
    expect(formatPartialPricingPercent(99999, 100000)).toBe('99.9%');
    expect(formatPartialPricingPercent(60, 100)).toBe('60%');
    expect(formatPartialPricingPercent(1, 3)).toBe('33.3%');

    expect(formatUsageUsd(null)).toBe('—');
    expect(formatUsageUsd(undefined)).toBe('—');
    expect(formatUsageUsd(Number.NaN)).toBe('—');
    expect(formatUsageUsd(0)).toBe('$0.00');
    expect(formatUsageUsd(0.004)).toBe('<$0.01');
    expect(formatUsageUsd(0.01)).toBe('$0.01');
    expect(formatUsageUsd(1234.56)).toBe('$1,234.56');
    expect(formatUsageUsd(0.0004, { unitPrice: true })).toBe('$0.0004');
    expect(formatUsageUsd(0.00005, { unitPrice: true })).toBe('<$0.0001');
    expect(formatUsageUsd(0.02, { unitPrice: true })).toBe('$0.02');
  });

  it('computes aligned share percentages and single-unit heatIntensity in key-model composition matrix', () => {
    const dims = {
      models: ['m1', 'm2'],
      providers: ['Codex'],
      api_keys: ['hash_priced', 'hash_unpriced'],
      credentials: ['cred-a'],
    };
    const rows = [
      makeRow({
        modelIdx: 0,
        apiKeyIdx: 0,
        calls: 2,
        totalTokens: 100,
        costUsd: 76,
        pricedCalls: 2,
      }),
      makeRow({
        modelIdx: 1,
        apiKeyIdx: 0,
        calls: 8,
        totalTokens: 900,
        costUsd: 24,
        pricedCalls: 8,
      }),
      makeRow({
        modelIdx: 0,
        apiKeyIdx: 1,
        calls: 36,
        totalTokens: 100,
        costUsd: 0,
        pricedCalls: 0,
      }),
      makeRow({
        modelIdx: 1,
        apiKeyIdx: 1,
        calls: 64,
        totalTokens: 9900,
        costUsd: 0,
        pricedCalls: 0,
      }),
    ];

    const pricedComp = computeKeyModelComposition(rows, dims, 8, 6);
    expect(pricedComp.cells.hash_priced.m1).toMatchObject({
      costSharePct: 76,
      callsSharePct: 20,
      displaySharePct: 76,
      shareOfKey: 0.76,
      heatIntensity: 1,
    });
    expect(pricedComp.matrixBasis).toBe('cost');
    expect(pricedComp.cells.hash_priced.m2.heatIntensity).toBeCloseTo(24 / 76);
    // In a cost-based matrix, unpriced cells report null displaySharePct ('—') instead of mixing request '%'.
    expect(pricedComp.cells.hash_unpriced.m1).toMatchObject({
      costSharePct: 0,
      callsSharePct: 36,
      displaySharePct: null,
      shareOfKey: 0,
      heatIntensity: 0,
    });

    // When pricing is unavailable, heatIntensity switches uniformly to calls across the entire matrix.
    const callsOnly = computeKeyModelComposition(rows, dims, 8, 6, undefined, 'Other', true);
    expect(callsOnly.cells.hash_priced.m1.displaySharePct).toBeCloseTo(20);
    expect(callsOnly.cells.hash_priced.m1.shareOfKey).toBeCloseTo(0.2);
    expect(callsOnly.cells.hash_unpriced.m2.heatIntensity).toBe(1);
    expect(callsOnly.cells.hash_unpriced.m1.heatIntensity).toBeCloseTo(36 / 64);
    expect(callsOnly.cells.hash_priced.m2.heatIntensity).toBeCloseTo(8 / 64);
  });

  it('aligns weekly buckets to exact local ISO Monday across America/New_York 169h DST fall-back week with zero phantom Sunday 23:00 bucket', () => {
    // 2026 US DST fall-back is Sunday 2026-11-01 02:00 EDT -> 01:00 EST.
    // Mon 2026-10-26 00:00 EDT (UTC-4) -> Mon 2026-11-02 00:00 EST (UTC-5) is 169 hours!
    // Mon 2026-11-09 00:00 EST (UTC-5) is 168 hours after 2026-11-02.
    const monOct26Ny = Date.UTC(2026, 9, 26, 4, 0, 0);
    const monNov02Ny = Date.UTC(2026, 10, 2, 5, 0, 0);
    const monNov09Ny = Date.UTC(2026, 10, 9, 5, 0, 0);
    const rangeEndNy = Date.UTC(2026, 10, 15, 5, 0, 0);

    const dims = sampleCube().dims;
    const rows = [
      makeRow({ bucketMs: monOct26Ny, calls: 10, costUsd: 1.5, pricedCalls: 10 }),
      makeRow({ bucketMs: monNov02Ny, calls: 20, costUsd: 3.0, pricedCalls: 20 }),
      makeRow({ bucketMs: monNov09Ny, calls: 15, costUsd: 2.25, pricedCalls: 15 }),
    ];
    const comparison = [
      { offset_index: 0, bucket_ms: 0, calls: 8, total_tokens: 800, cost_usd: 1.0, priced_calls: 8, avg_latency_ms: 100 },
      { offset_index: 1, bucket_ms: 0, calls: 12, total_tokens: 1200, cost_usd: 2.0, priced_calls: 12, avg_latency_ms: 120 },
      { offset_index: 2, bucket_ms: 0, calls: 5, total_tokens: 500, cost_usd: 0.75, priced_calls: 5, avg_latency_ms: 90 },
    ];

    const result = computeTrendSeries(rows, dims, 'cost', 'total', 6, comparison, {
      granularity: 'week',
      windowFromMs: monOct26Ny,
      windowToMs: rangeEndNy,
      timezone: 'America/New_York',
    });

    expect(result.buckets).toEqual([monOct26Ny, monNov02Ny, monNov09Ny]);
    expect(result.bucketLabels).toEqual(['10/26', '11/02', '11/09']);
    expect(result.series[0]?.values).toEqual([1.5, 3.0, 2.25]);
    expect(result.comparisonValues).toEqual([1.0, 2.0, 0.75]);
  });

  it('anchors weekly buckets to local ISO Monday when current rows are empty and comparison rows exist', () => {
    // Mid-week start: Wednesday 2026-10-28 12:00 EDT in America/New_York -> ISO Monday is 2026-10-26 00:00 EDT.
    const wedOct28Ny = Date.UTC(2026, 9, 28, 16, 0, 0);
    const sunNov08Ny = Date.UTC(2026, 10, 8, 17, 0, 0);
    const monOct26Ny = Date.UTC(2026, 9, 26, 4, 0, 0);
    const monNov02Ny = Date.UTC(2026, 10, 2, 5, 0, 0);

    const comparison = [
      { offset_index: 0, bucket_ms: 0, calls: 4, total_tokens: 400, cost_usd: 0.5, priced_calls: 4, avg_latency_ms: 110 },
      { offset_index: 1, bucket_ms: 0, calls: 6, total_tokens: 600, cost_usd: 0.9, priced_calls: 6, avg_latency_ms: 130 },
    ];

    const result = computeTrendSeries([], sampleCube().dims, 'cost', 'total', 6, comparison, {
      granularity: 'week',
      windowFromMs: wedOct28Ny,
      windowToMs: sunNov08Ny,
      timezone: 'America/New_York',
    });

    expect(result.buckets).toEqual([monOct26Ny, monNov02Ny]);
    expect(result.bucketLabels).toEqual(['10/26', '11/02']);
    expect(result.comparisonValues).toEqual([0.5, 0.9]);
  });

  it('preserves null cost for unpriced comparison buckets while zero-filling absent additive buckets', () => {
    const b0 = Date.UTC(2026, 5, 1, 0, 0, 0);
    const b3 = b0 + 10_800_000;
    const comparison = [
      // Unpriced traffic: calls > 0, priced_calls === 0 -> MUST be null (never $0)
      { offset_index: 0, bucket_ms: 0, calls: 4, total_tokens: 400, cost_usd: 0, priced_calls: 0, avg_latency_ms: 100 },
      // offset_index 1 absent -> zero-filled 0 for additive cost series
      // Priced zero-cost traffic: calls > 0, priced_calls > 0 -> preserves 0
      { offset_index: 2, bucket_ms: 0, calls: 2, total_tokens: 200, cost_usd: 0, priced_calls: 2, avg_latency_ms: 90 },
      // Priced positive cost -> preserves 1.25
      { offset_index: 3, bucket_ms: 0, calls: 3, total_tokens: 300, cost_usd: 1.25, priced_calls: 3, avg_latency_ms: 80 },
    ];

    const result = computeTrendSeries([], sampleCube().dims, 'cost', 'total', 6, comparison, {
      granularity: 'hour',
      windowFromMs: b0,
      windowToMs: b3 + 3_600_000,
      timezone: 'UTC',
    });

    expect(result.comparisonValues).toEqual([null, 0, 0, 1.25]);
  });

  it('applies net token scope consistently across headline metrics, trend, rankings, and sankey while suppressing mismatched token deltas', () => {
    const cube = sampleCube();
    const headlineAll = computeHeadlineMetrics(cube.rows, cube.pricing, cube.comparison, false, 'all');
    const headlineNet = computeHeadlineMetrics(cube.rows, cube.pricing, cube.comparison, false, 'net');

    expect(headlineNet.totalTokens).toBeLessThan(headlineAll.totalTokens);
    expect(headlineNet.comparisons.totalTokens.kind).toBe('unavailable');

    const trendNet = computeTrendSeries(cube.rows, cube.dims, 'tokens', 'total', 6, null, {
      granularity: 'hour',
      tokenScope: 'net',
    });
    const trendSum = trendNet.series[0].values.reduce<number>(
      (acc, v) => acc + (typeof v === 'number' ? v : 0),
      0
    );
    expect(trendSum).toBe(headlineNet.totalTokens);

    const rankingsNet = computeEntityRankings(cube.rows, cube.dims, undefined, undefined, 'net');
    const rankingTokenSum = rankingsNet.models.reduce((acc, r) => acc + r.totalTokens, 0);
    expect(rankingTokenSum).toBe(headlineNet.totalTokens);
    expect(rankingsNet.apiKeys[0].lastActiveBucketMs).toBeGreaterThan(0);

    const sankeyNet = computeSankeyFlow(cube.rows, cube.dims, 'tokens', 8, undefined, 'Other', 'net');
    expect(sankeyNet.totalValue).toBe(headlineNet.totalTokens);
  });

  it('AC-01: conserves Top 5 + Other totals and supports pinning up to 5 specific series', () => {
    const b0 = Date.UTC(2026, 11, 25, 10, 0, 0);
    const dims = {
      models: ['m1', 'm2', 'm3', 'm4', 'm5', 'm6'],
      providers: ['p1'],
      api_keys: ['sha256:k1'],
      credentials: ['cred1'],
    };
    // 6 models summing to exactly 100 calls, 6th has 8 calls
    const counts = [28, 22, 18, 14, 10, 8];
    const rows = counts.map((calls, mIdx) => {
      const r = new Array<number>(24).fill(0);
      r[0] = b0;
      r[1] = mIdx;
      r[6] = calls;
      return r;
    });

    const defaultTrend = computeTrendSeries(rows, dims, 'calls', 'model', 5, null, {
      granularity: 'hour',
      otherLabel: 'Other',
    });
    expect(defaultTrend.availableGroups).toHaveLength(6);
    expect(defaultTrend.series).toHaveLength(6); // 5 + Other
    const otherSeries = defaultTrend.series.find((s) => s.isOther);
    expect(otherSeries?.totalValue).toBe(8);
    const totalSum = defaultTrend.series.reduce((sum, s) => sum + s.totalValue, 0);
    expect(totalSum).toBe(100);

    // Pin m6 and m2 explicitly; remaining 4 models must fold into Other = 100 - (8 + 22) = 70
    const pinnedTrend = computeTrendSeries(rows, dims, 'calls', 'model', 5, null, {
      granularity: 'hour',
      otherLabel: 'Other',
      pinnedIds: ['model:m6', 'model:m2'],
    });
    expect(pinnedTrend.series.map((s) => s.id)).toEqual(['model:m6', 'model:m2', 'model:__other__']);
    expect(pinnedTrend.series[0].totalValue).toBe(8);
    expect(pinnedTrend.series[1].totalValue).toBe(22);
    expect(pinnedTrend.series[2].totalValue).toBe(70);
  });

  it('computes extended Key x Model matrix metrics and recomputes row/column totals from raw sums', () => {
    const b0 = Date.UTC(2026, 11, 25, 10, 0, 0);
    const dims = {
      models: ['claude-sonnet-4', 'gpt-5.2'],
      providers: ['anthropic', 'openai'],
      api_keys: ['sha256:k1', 'sha256:k2'],
      credentials: ['cred1'],
    };
    const mk = (
      keyIdx: number,
      modelIdx: number,
      vals: {
        calls: number;
        priced: number;
        cost: number;
        tokens: number;
        input: number;
        cacheRead: number;
        ttftSum: number;
        ttftSamples: number;
        streamOut: number;
        streamDecodeMs: number;
      }
    ) => {
      const r = new Array<number>(24).fill(0);
      r[0] = b0;
      r[1] = modelIdx;
      r[3] = keyIdx;
      r[6] = vals.calls;
      r[7] = vals.input;
      r[11] = vals.cacheRead;
      r[14] = vals.tokens;
      r[15] = vals.cost;
      r[16] = vals.priced;
      r[19] = vals.ttftSum;
      r[20] = vals.ttftSamples;
      r[21] = vals.streamDecodeMs > 0 ? vals.calls : 0;
      r[22] = vals.streamOut;
      r[23] = vals.streamDecodeMs;
      return r;
    };

    const rows = [
      // Fully priced cell: $6 for 2M tokens => $3/1M, cache hit 50%, TTFT 200ms, TPS 50
      mk(0, 0, {
        calls: 2,
        priced: 2,
        cost: 6,
        tokens: 2_000_000,
        input: 1_000_000,
        cacheRead: 500_000,
        ttftSum: 400,
        ttftSamples: 2,
        streamOut: 500,
        streamDecodeMs: 10_000,
      }),
      // Partially priced cell (1 of 2 priced): $/1M MUST be null (strict denominator guard!)
      mk(0, 1, {
        calls: 2,
        priced: 1,
        cost: 2,
        tokens: 1_000_000,
        input: 1_000_000,
        cacheRead: 100_000,
        ttftSum: 800,
        ttftSamples: 2,
        streamOut: 0,
        streamDecodeMs: 0,
      }),
    ];

    const comp = computeKeyModelComposition(rows, dims, 8, 6);
    const cell0 = comp.cells['sha256:k1']['claude-sonnet-4'];
    const cell1 = comp.cells['sha256:k1']['gpt-5.2'];
    expect(cell0.costPerMillionTokens).toBeCloseTo(3, 6);
    expect(cell0.costPerCall).toBeCloseTo(3, 6);
    expect(cell0.cacheHitRate).toBeCloseTo(0.5, 6);
    expect(cell0.avgTtftMs).toBeCloseTo(200, 6);
    expect(cell0.avgTps).toBeCloseTo(50, 6);

    expect(cell1.costPerMillionTokens).toBeNull();
    expect(cell1.costPerCall).toBeCloseTo(2, 6);
    expect(cell1.avgTps).toBeNull();

    // Row total recomputed from raw sums: (500k + 100k) / 2M = 30%, TTFT = (400+800)/4 = 300ms
    const rowTotal = comp.rowTotals?.['sha256:k1'];
    expect(rowTotal?.cacheHitRate).toBeCloseTo(0.3, 6);
    expect(rowTotal?.avgTtftMs).toBeCloseTo(300, 6);
    expect(rowTotal?.costPerMillionTokens).toBeNull(); // partial pricing at row level too
    expect(comp.grandTotal?.calls).toBe(4);
  });

  it('computes matched pricedTotalTokens, blendedCostPer1M, explicit $0 cost, and cache economics from 28-col rows', () => {
    const dims = {
      models: ['mixed-model', 'free-model', 'cache-loss-model', 'unpriced-model'],
      providers: ['p1'],
      api_keys: ['sha256:k1'],
      credentials: ['cred1'],
    };
    const make28 = (input: RowInput & {
      pricedTotalTokens?: number;
      cacheSimCalls?: number;
      cacheSimActualCostUsd?: number;
      cacheSimNoCacheCostUsd?: number;
    }): number[] => {
      const row = new Array<number>(28).fill(0);
      const base = makeRow(input);
      for (let i = 0; i < base.length; i += 1) {
        row[i] = base[i];
      }
      row[CUBE_COL.PRICED_TOTAL_TOKENS] = input.pricedTotalTokens ?? 0;
      row[CUBE_COL.CACHE_SIM_CALLS] = input.cacheSimCalls ?? 0;
      row[CUBE_COL.CACHE_SIM_ACTUAL_COST_USD] = input.cacheSimActualCostUsd ?? 0;
      row[CUBE_COL.CACHE_SIM_NO_CACHE_COST_USD] = input.cacheSimNoCacheCostUsd ?? 0;
      return row;
    };

    const rows = [
      // Mixed model: row A fully priced (2 calls, 1M tokens, $3, cache savings +$1)
      make28({
        modelIdx: 0,
        calls: 2,
        pricedCalls: 2,
        totalTokens: 1_000_000,
        cacheReadTokens: 600_000,
        cacheCreationTokens: 100_000,
        costUsd: 3,
        pricedTotalTokens: 1_000_000,
        cacheSimCalls: 2,
        cacheSimActualCostUsd: 3,
        cacheSimNoCacheCostUsd: 4,
      }),
      // Mixed model: row B partially priced (4 calls, 5M total, only 1 priced call with 1M tokens and $2)
      make28({
        modelIdx: 0,
        calls: 4,
        pricedCalls: 1,
        totalTokens: 5_000_000,
        cacheReadTokens: 200_000,
        cacheCreationTokens: 50_000,
        costUsd: 2,
        pricedTotalTokens: 1_000_000,
        cacheSimCalls: 1,
        cacheSimActualCostUsd: 2,
        cacheSimNoCacheCostUsd: 2.5,
      }),
      // Explicit $0 cost model: pricedCalls > 0 and pricedTotalTokens > 0 => blendedCostPer1M === 0 (not null)
      make28({
        modelIdx: 1,
        calls: 3,
        pricedCalls: 3,
        totalTokens: 2_000_000,
        cacheReadTokens: 0,
        cacheCreationTokens: 0,
        costUsd: 0,
        pricedTotalTokens: 2_000_000,
        cacheSimCalls: 3,
        cacheSimActualCostUsd: 0,
        cacheSimNoCacheCostUsd: 0,
      }),
      // Negative cache savings (cache write surcharge > cache read savings)
      make28({
        modelIdx: 2,
        calls: 2,
        pricedCalls: 2,
        totalTokens: 1_000_000,
        cacheReadTokens: 10_000,
        cacheCreationTokens: 400_000,
        costUsd: 1.2,
        pricedTotalTokens: 1_000_000,
        cacheSimCalls: 2,
        cacheSimActualCostUsd: 1.2,
        cacheSimNoCacheCostUsd: 1.0,
      }),
      // Completely unpriced model
      make28({
        modelIdx: 3,
        calls: 2,
        pricedCalls: 0,
        totalTokens: 3_000_000,
        cacheReadTokens: 50_000,
        cacheCreationTokens: 0,
        costUsd: 0,
        pricedTotalTokens: 0,
        cacheSimCalls: 0,
        cacheSimActualCostUsd: 0,
        cacheSimNoCacheCostUsd: 0,
      }),
    ];

    const pricing: AnalyticsCubePricing = {
      pricing_unavailable: false,
      priced_requests: 8,
      total_requests: 13,
      priced_ratio: 8 / 13,
      historical_banding_partial: false,
    };
    const headline = computeHeadlineMetrics(rows, pricing, null, false);
    expect(headline.pricedTotalTokens).toBe(5_000_000);
    expect(headline.costUsdRaw).toBeCloseTo(6.2, 6);
    expect(headline.blendedCostPer1M).toBeCloseTo((6.2 * 1_000_000) / 5_000_000, 6);
    expect(headline.isCompletePricing).toBe(false);
    expect(headline.cacheEconomics).toEqual({
      simCalls: 8,
      totalCalls: 13,
      coverageRatio: 8 / 13,
      actualCostUsd: 6.2,
      noCacheCostUsd: 7.5,
      savingsUsd: expect.closeTo(1.3, 6),
      savingsRate: expect.closeTo(1.3 / 7.5, 6),
      cacheReadTokens: 860_000,
      cacheCreationTokens: 550_000,
      isComplete: false,
    });

    const rankings = computeEntityRankings(rows, dims, undefined, undefined, 'all', pricing);
    const mixed = rankings.models.find((m) => m.rawKey === 'mixed-model')!;
    expect(mixed.pricedTotalTokens).toBe(2_000_000);
    expect(mixed.blendedCostPer1M).toBeCloseTo(2.5, 6);
    expect(mixed.isCompletePricing).toBe(false);
    expect(mixed.cacheEconomics.simCalls).toBe(3);
    expect(mixed.cacheEconomics.coverageRatio).toBeCloseTo(0.5, 6);
    expect(mixed.cacheEconomics.savingsUsd).toBeCloseTo(1.5, 6);
    expect(mixed.cacheEconomics.savingsRate).toBeCloseTo(1.5 / 6.5, 6);
    expect(mixed.cacheEconomics.isComplete).toBe(false);

    const free = rankings.models.find((m) => m.rawKey === 'free-model')!;
    expect(free.costUsd).toBe(0);
    expect(free.pricedTotalTokens).toBe(2_000_000);
    expect(free.blendedCostPer1M).toBe(0);
    expect(free.isCompletePricing).toBe(true);
    expect(free.cacheEconomics.savingsUsd).toBe(0);
    expect(free.cacheEconomics.savingsRate).toBeNull();
    expect(free.cacheEconomics.isComplete).toBe(true);

    const loss = rankings.models.find((m) => m.rawKey === 'cache-loss-model')!;
    expect(loss.cacheEconomics.savingsUsd).toBeCloseTo(-0.2, 6);
    expect(loss.cacheEconomics.savingsRate).toBeCloseTo(-0.2, 6);
    expect(loss.cacheEconomics.cacheCreationTokens).toBe(400_000);
    expect(loss.cacheEconomics.isComplete).toBe(true);

    const unpriced = rankings.models.find((m) => m.rawKey === 'unpriced-model')!;
    expect(unpriced.blendedCostPer1M).toBeNull();
    expect(unpriced.isCompletePricing).toBe(false);
    expect(unpriced.cacheEconomics.savingsUsd).toBeNull();
    expect(unpriced.cacheEconomics.savingsRate).toBeNull();
    expect(unpriced.cacheEconomics.coverageRatio).toBe(0);
    expect(unpriced.cacheEconomics.isComplete).toBe(false);

    // historical_banding_partial and pricing_unavailable guards
    const bandingPartial = computeHeadlineMetrics(
      [rows[2]],
      { ...pricing, historical_banding_partial: true },
      null,
      false
    );
    expect(bandingPartial.isCompletePricing).toBe(false);

    const unavailableHeadline = computeHeadlineMetrics(
      rows,
      { ...pricing, pricing_unavailable: true },
      null,
      false
    );
    expect(unavailableHeadline.blendedCostPer1M).toBeNull();
    expect(unavailableHeadline.isCompletePricing).toBe(false);
    expect(unavailableHeadline.cacheEconomics.simCalls).toBe(0);
    expect(unavailableHeadline.cacheEconomics.savingsUsd).toBeNull();
    expect(unavailableHeadline.cacheEconomics.savingsRate).toBeNull();

    const unavailableRankings = computeEntityRankings(
      rows,
      dims,
      undefined,
      undefined,
      'all',
      { ...pricing, pricing_unavailable: true }
    );
    const unavailableMixed = unavailableRankings.models.find((m) => m.rawKey === 'mixed-model')!;
    expect(unavailableMixed.blendedCostPer1M).toBeNull();
    expect(unavailableMixed.isCompletePricing).toBe(false);
    expect(unavailableMixed.cacheEconomics.simCalls).toBe(0);
    expect(unavailableMixed.cacheEconomics.savingsUsd).toBeNull();
  });

  it('falls back safely on legacy 24-col rows and truncated 27-col rows, and uses exact pricedTotalTokens in Key x Model composition', () => {
    const dims = {
      models: ['m-full', 'm-partial', 'm-unpriced'],
      providers: ['p1'],
      api_keys: ['sha256:k1'],
      credentials: ['cred1'],
    };
    const legacyFull = makeRow({
      modelIdx: 0,
      calls: 2,
      pricedCalls: 2,
      totalTokens: 2_000_000,
      costUsd: 6,
    }).slice(0, 24);
    const legacyUnpriced = makeRow({
      modelIdx: 2,
      calls: 2,
      pricedCalls: 0,
      totalTokens: 1_000_000,
      costUsd: 0,
    }).slice(0, 24);
    const legacyPartial = makeRow({
      modelIdx: 1,
      calls: 2,
      pricedCalls: 1,
      totalTokens: 1_000_000,
      costUsd: 2,
    }).slice(0, 24);
    // Truncated 27-col row has priced_total_tokens (col 24) but lacks col 27 (no-cache cost)
    const truncated27 = new Array<number>(27).fill(0);
    legacyFull.forEach((v, i) => {
      truncated27[i] = v;
    });
    truncated27[CUBE_COL.PRICED_TOTAL_TOKENS] = 2_000_000;
    truncated27[CUBE_COL.CACHE_SIM_CALLS] = 2;
    truncated27[CUBE_COL.CACHE_SIM_ACTUAL_COST_USD] = 6;

    const pricing: AnalyticsCubePricing = {
      pricing_unavailable: false,
      priced_requests: 2,
      total_requests: 4,
      priced_ratio: 0.5,
      historical_banding_partial: false,
    };

    // Legacy 24-col full + completely unpriced rows match cleanly
    const headlineMatched = computeHeadlineMetrics(
      [legacyFull, legacyUnpriced],
      pricing,
      null,
      false
    );
    expect(headlineMatched.pricedTotalTokens).toBe(2_000_000);
    expect(headlineMatched.blendedCostPer1M).toBeCloseTo(3, 6);
    expect(headlineMatched.cacheEconomics.simCalls).toBe(0);
    expect(headlineMatched.cacheEconomics.savingsUsd).toBeNull();

    // Legacy 24-col partial row has unknown priced tokens => blendedCostPer1M is null
    const headlinePartialLegacy = computeHeadlineMetrics([legacyPartial], pricing, null, false);
    expect(headlinePartialLegacy.pricedTotalTokens).toBe(0);
    expect(headlinePartialLegacy.blendedCostPer1M).toBeNull();

    // Truncated 27-col row ignores incomplete cache sim tuple while preserving col 24
    const headlineTruncated = computeHeadlineMetrics([truncated27], pricing, null, false);
    expect(headlineTruncated.pricedTotalTokens).toBe(2_000_000);
    expect(headlineTruncated.blendedCostPer1M).toBeCloseTo(3, 6);
    expect(headlineTruncated.cacheEconomics.simCalls).toBe(0);
    expect(headlineTruncated.cacheEconomics.savingsUsd).toBeNull();

    // Key x Model composition uses exact col 24 denominator for partially priced 28-col rows
    const partial28 = new Array<number>(28).fill(0);
    legacyPartial.forEach((v, i) => {
      partial28[i] = v;
    });
    partial28[CUBE_COL.PRICED_TOTAL_TOKENS] = 500_000;
    const full28 = new Array<number>(28).fill(0);
    legacyFull.forEach((v, i) => {
      full28[i] = v;
    });
    full28[CUBE_COL.PRICED_TOTAL_TOKENS] = 2_000_000;

    const comp = computeKeyModelComposition([full28, partial28], dims, 8, 6);
    expect(comp.cells['sha256:k1']['m-full'].costPerMillionTokens).toBeCloseTo(3, 6);
    expect(comp.cells['sha256:k1']['m-partial'].costPerMillionTokens).toBeCloseTo(4, 6);
    // Row total: ($6 + $2) / (2M + 0.5M) = $3.20 / 1M
    expect(comp.rowTotals?.['sha256:k1'].costPerMillionTokens).toBeCloseTo(3.2, 6);
  });
});
