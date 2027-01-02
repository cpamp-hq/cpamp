import { describe, expect, it } from 'vitest';
import {
  MONITORING_FAILURE_STATUS_CODE_MAX_COUNT,
  formatMonitoringFailureStatusCodes,
  matchesFailureStatusCodeFilter,
  normalizeMonitoringFailureStatusCodeMode,
  normalizeMonitoringFailureStatusCodes,
  parseMonitoringFailureStatusCodesInput,
  toggleQuickExcludeStatusCode,
} from './failureStatusCodeFilter';
import { buildScopeFilteredRows } from './rowBuilders';
import { buildAnalyticsFilters } from './analyticsAdapters';
import {
  buildMonitoringInitialStateFromQuery,
  parseMonitoringFailureStatusFilterFromQuery,
} from './monitoringCenterPageModel';
import { shouldResetAccountOverviewPage } from '../accountOverviewState';
import {
  getDefaultMonitoringCenterUiState,
  normalizeMonitoringCenterUiState,
} from '../monitoringCenterUiState';
import type { MonitoringEventRow } from './types';

const makeRow = (overrides: Partial<MonitoringEventRow>): MonitoringEventRow => ({
  id: 'ev-1',
  timestamp: '2026-12-22T08:00:00.000Z',
  timestampMs: Date.parse('2026-12-22T08:00:00.000Z'),
  dayKey: '2026-12-22',
  hourLabel: '08:00',
  model: 'gpt-4o',
  endpoint: 'POST /v1/responses',
  endpointMethod: 'POST',
  endpointPath: '/v1/responses',
  sourceKey: 'source:s1',
  source: 's1',
  sourceIdentity: 's1',
  sourceMasked: 's1',
  account: 'acc-1',
  accountIdentity: 'acc-1',
  accountMasked: 'acc***',
  authIndex: 'a1',
  authIndexIdentity: 'a1',
  authIndexMasked: 'a1',
  authLabel: 'auth-1.json',
  authLabelIdentity: 'auth-1.json',
  projectId: '-',
  apiKeyHash: 'key-alpha',
  apiKeyLabel: 'Key Alpha',
  apiKeyMasked: 'Key***',
  provider: 'codex',
  providerIdentity: 'codex',
  planType: '-',
  channel: 'default',
  channelHost: '-',
  channelDisabled: false,
  failed: false,
  failStatusCode: null,
  failCode: '',
  headerErrorCode: '',
  statsIncluded: true,
  latencyMs: 100,
  ttftMs: 20,
  tokensPerSecond: null,
  inputTokens: 100,
  outputTokens: 50,
  reasoningTokens: 0,
  cachedTokens: 0,
  cacheReadTokens: 0,
  cacheCreationTokens: 0,
  totalTokens: 150,
  totalCost: 0.001,
  taskKey: 'task-1',
  searchText: 'acc-1',
  ...overrides,
});

// Canonical 7-event matrix mirroring backend TestAnalyticsFailureStatusCodeFilterCanonicalContractAndConsistency
const canonicalRows: MonitoringEventRow[] = [
  makeRow({ id: 'ok-1', failed: false, failStatusCode: null }),
  makeRow({
    id: 'ok-2-biz429',
    failed: false,
    failStatusCode: null,
    failCode: '429',
    headerErrorCode: '429',
  }),
  makeRow({ id: 'fail-400', failed: true, failStatusCode: 400, failCode: 'invalid_request' }),
  makeRow({ id: 'fail-429-a', failed: true, failStatusCode: 429, failCode: 'rate_limit_exceeded' }),
  makeRow({ id: 'fail-429-b', failed: true, failStatusCode: 429, failCode: 'upstream_busy' }),
  makeRow({
    id: 'fail-500-biz429',
    failed: true,
    failStatusCode: 500,
    failCode: '429',
    headerErrorCode: '429',
  }),
  makeRow({ id: 'fail-null', failed: true, failStatusCode: null, failCode: 'network_timeout' }),
];

describe('failureStatusCodeFilter contract & parser', () => {
  it('parses valid inputs, preserves trailing comma edits, deduplicates and sorts', () => {
    expect(parseMonitoringFailureStatusCodesInput('')).toEqual({
      codes: [],
      invalidTokens: [],
      limitExceeded: false,
      valid: true,
    });
    expect(parseMonitoringFailureStatusCodesInput('429,')).toEqual({
      codes: [429],
      invalidTokens: [],
      limitExceeded: false,
      valid: true,
    });
    expect(parseMonitoringFailureStatusCodesInput(' 500 , 429 ， 429 , ')).toEqual({
      codes: [429, 500],
      invalidTokens: [],
      limitExceeded: false,
      valid: true,
    });
    expect(formatMonitoringFailureStatusCodes([500, 429, 429])).toBe('429, 500');
  });

  it('rejects out-of-range, non-integer, and over-limit inputs without silently widening', () => {
    expect(parseMonitoringFailureStatusCodesInput('99, 429, 600, abc, 429.5, -429')).toEqual({
      codes: [429],
      invalidTokens: ['99', '600', 'abc', '429.5', '-429'],
      limitExceeded: false,
      valid: false,
    });
    expect(parseMonitoringFailureStatusCodesInput('429 500')).toEqual({
      codes: [],
      invalidTokens: ['429 500'],
      limitExceeded: false,
      valid: false,
    });
    const overLimit = Array.from(
      { length: MONITORING_FAILURE_STATUS_CODE_MAX_COUNT + 1 },
      (_, index) => String(400 + index)
    ).join(',');
    const parsedOverLimit = parseMonitoringFailureStatusCodesInput(overLimit);
    expect(parsedOverLimit.limitExceeded).toBe(true);
    expect(parsedOverLimit.valid).toBe(false);
  });

  it('toggles Quick Exclude 429 without destroying other custom excluded codes', () => {
    expect(toggleQuickExcludeStatusCode('exclude', [])).toEqual({ mode: 'exclude', codes: [429] });
    expect(toggleQuickExcludeStatusCode('exclude', [429])).toEqual({ mode: 'exclude', codes: [] });
    expect(toggleQuickExcludeStatusCode('exclude', [500])).toEqual({
      mode: 'exclude',
      codes: [429, 500],
    });
    expect(toggleQuickExcludeStatusCode('exclude', [429, 500])).toEqual({
      mode: 'exclude',
      codes: [500],
    });
    expect(toggleQuickExcludeStatusCode('include', [500])).toEqual({
      mode: 'exclude',
      codes: [429],
    });
  });

  it('matches backend canonical 7-event truth table strictly by failed + failStatusCode', () => {
    // all + exclude 429 => 5 total (2 success + 3 failed: 400, 500-with-biz429, null)
    const allExclude429 = buildScopeFilteredRows(canonicalRows, {
      account: 'all',
      provider: 'all',
      model: 'all',
      channel: 'all',
      apiKeyHash: 'all',
      status: 'all',
      failureStatusCodes: [429],
      failureStatusCodeMode: 'exclude',
    });
    expect(allExclude429.map((row) => row.id)).toEqual([
      'ok-1',
      'ok-2-biz429',
      'fail-400',
      'fail-500-biz429',
      'fail-null',
    ]);

    // failed + exclude 429 => 3 failed
    const failedExclude429 = buildScopeFilteredRows(canonicalRows, {
      account: 'all',
      provider: 'all',
      model: 'all',
      channel: 'all',
      apiKeyHash: 'all',
      status: 'failed',
      failureStatusCodes: [429],
      failureStatusCodeMode: 'exclude',
    });
    expect(failedExclude429.map((row) => row.id)).toEqual([
      'fail-400',
      'fail-500-biz429',
      'fail-null',
    ]);

    // success + exclude 429 => preserves all 2 success rows
    const successExclude429 = buildScopeFilteredRows(canonicalRows, {
      account: 'all',
      provider: 'all',
      model: 'all',
      channel: 'all',
      apiKeyHash: 'all',
      status: 'success',
      failureStatusCodes: [429],
      failureStatusCodeMode: 'exclude',
    });
    expect(successExclude429.map((row) => row.id)).toEqual(['ok-1', 'ok-2-biz429']);

    // all + include 429 => only the 2 HTTP 429 failures (null & biz-429 excluded)
    const allInclude429 = buildScopeFilteredRows(canonicalRows, {
      account: 'all',
      provider: 'all',
      model: 'all',
      channel: 'all',
      apiKeyHash: 'all',
      status: 'all',
      failureStatusCodes: [429],
      failureStatusCodeMode: 'include',
    });
    expect(allInclude429.map((row) => row.id)).toEqual(['fail-429-a', 'fail-429-b']);

    // success + include 429 => 0 rows (cannot be both success and HTTP 429 failure)
    const successInclude429 = buildScopeFilteredRows(canonicalRows, {
      account: 'all',
      provider: 'all',
      model: 'all',
      channel: 'all',
      apiKeyHash: 'all',
      status: 'success',
      failureStatusCodes: [429],
      failureStatusCodeMode: 'include',
    });
    expect(successInclude429).toEqual([]);

    // Special case: failed=true with HTTP 200 business failure
    const http200Failure = makeRow({ id: 'fail-200', failed: true, failStatusCode: 200 });
    expect(matchesFailureStatusCodeFilter(http200Failure, [200], 'include')).toBe(true);
    expect(matchesFailureStatusCodeFilter(http200Failure, [200], 'exclude')).toBe(false);
    expect(matchesFailureStatusCodeFilter(canonicalRows[0], [200], 'include')).toBe(false);
    expect(matchesFailureStatusCodeFilter(canonicalRows[0], [200], 'exclude')).toBe(true);
  });

  it('maps failureStatusCodes cleanly into analytics API filters and URL/persisted UI state', () => {
    const baseScope = {
      account: 'all',
      provider: 'all',
      model: 'all',
      channel: 'all',
      apiKeyHash: 'all',
      status: 'all' as const,
    };

    expect(buildAnalyticsFilters(baseScope, new Map(), [])).not.toHaveProperty(
      'failure_status_codes'
    );

    const excludePayload = buildAnalyticsFilters(
      { ...baseScope, failureStatusCodes: [500, 429, 429], failureStatusCodeMode: 'exclude' },
      new Map(),
      []
    );
    expect(excludePayload.failure_status_codes).toEqual([429, 500]);
    expect(excludePayload.failure_status_code_mode).toBe('exclude');

    // Persisted UI state normalization
    const persisted = normalizeMonitoringCenterUiState({
      failureStatusCodes: [500, 429, 99, 600, 429],
      failureStatusCodeMode: 'include',
    });
    expect(persisted.failureStatusCodes).toEqual([429, 500]);
    expect(persisted.failureStatusCodeMode).toBe('include');
    expect(normalizeMonitoringFailureStatusCodes(['429', 999, 503])).toEqual([429, 503]);
    expect(normalizeMonitoringFailureStatusCodeMode('bogus')).toBe('exclude');

    // URL recovery
    const defaultState = getDefaultMonitoringCenterUiState();
    const fromUrl = buildMonitoringInitialStateFromQuery(
      '?failure_status_codes=500,429&failure_status_code_mode=include',
      defaultState
    );
    expect(fromUrl.failureStatusCodes).toEqual([429, 500]);
    expect(fromUrl.failureStatusCodeMode).toBe('include');

    // Analytics drilldown without failure_status_codes resets persisted filter temporarily
    const fromDrilldown = buildMonitoringInitialStateFromQuery(
      '?source=usage-analytics&from_ms=1000&to_ms=2000',
      { ...defaultState, failureStatusCodes: [429], failureStatusCodeMode: 'exclude' }
    );
    expect(fromDrilldown.failureStatusCodes).toEqual([]);
    expect(fromDrilldown.failureStatusCodeMode).toBe('exclude');

    // Malformed deep link codes must fail closed (preserve raw draft + flag invalidFromUrl)
    const malformedCodes = parseMonitoringFailureStatusFilterFromQuery(
      '?failure_status_codes=429,typo&failure_status_code_mode=include'
    );
    expect(malformedCodes.invalidFromUrl).toBe(true);
    expect(malformedCodes.rawCodes).toBe('429,typo');
    expect(malformedCodes.codes).toEqual([]);

    // Malformed deep link mode with valid codes must fail closed and never silently reverse mode
    const malformedMode = parseMonitoringFailureStatusFilterFromQuery(
      '?failure_status_codes=429&failure_status_code_mode=bogus'
    );
    expect(malformedMode.invalidFromUrl).toBe(true);
    expect(malformedMode.invalidModeRaw).toBe('bogus');
    expect(malformedMode.rawCodes).toBe('429');
    expect(malformedMode.codes).toEqual([]);
  });

  it('resets table pagination when failureStatusCodes or failureStatusCodeMode changes', () => {
    const prev = {
      customEndInput: '',
      customStartInput: '',
      deferredSearch: '',
      selectedAccount: 'all',
      selectedApiKeyHash: 'all',
      selectedChannel: 'all',
      selectedHeaderTraceId: 'all',
      selectedModel: 'all',
      selectedProvider: 'all',
      selectedStatus: 'all',
      failureStatusCodesKey: '429',
      failureStatusCodeMode: 'exclude',
      timeRange: 'today' as const,
    };
    expect(shouldResetAccountOverviewPage(prev, { ...prev })).toBe(false);
    expect(
      shouldResetAccountOverviewPage(prev, { ...prev, failureStatusCodesKey: '429,500' })
    ).toBe(true);
    expect(
      shouldResetAccountOverviewPage(prev, { ...prev, failureStatusCodeMode: 'include' })
    ).toBe(true);
  });
});
