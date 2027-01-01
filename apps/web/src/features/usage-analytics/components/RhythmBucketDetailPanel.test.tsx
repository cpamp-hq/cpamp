import { act, create, type ReactTestRenderer } from 'react-test-renderer';
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom';
import { describe, expect, it, vi } from 'vitest';
import type { RhythmCoaxialBucket } from '../model/rhythmModel';
import { RhythmBucketDetailPanel } from './RhythmBucketDetailPanel';

vi.mock('react-i18next', () => ({
  initReactI18next: { type: '3rdParty', init: () => undefined },
  useTranslation: () => ({
    t: (key: string) => key,
    i18n: { language: 'zh-CN' },
  }),
}));
function LocationSpy({ onChange }: { onChange: (search: string) => void }) {
  const loc = useLocation();
  onChange(`${loc.pathname}${loc.search}`);
  return null;
}

describe('RhythmBucketDetailPanel drill-down integrity', () => {
  it('clips partial edge buckets to Cube window bounds and preserves rotated-key + advanced filters', () => {
    const bucketStart = Date.UTC(2026, 11, 25, 10, 0, 0);
    const bucketEnd = Date.UTC(2026, 11, 25, 11, 0, 0);
    const windowFrom = Date.UTC(2026, 11, 25, 10, 20, 0);
    const windowTo = Date.UTC(2026, 11, 25, 10, 50, 0);

    const bucket: RhythmCoaxialBucket = {
      bucketMs: bucketStart,
      bucketEndMs: bucketEnd,
      label: '12-25 10:00',
      dateKey: '2026-12-25',
      shortDate: '12-25',
      weekday: 4,
      hour: 10,
      tzOffset: 'UTC',
      isDstDuplicate: false,
      status: 'active',
      healthBand: 'healthy',
      calls: 12,
      successCalls: 12,
      failedCalls: 0,
      failureRate: 0,
      totalTokens: 1200,
      inputTokens: 800,
      outputTokens: 400,
      cacheReadTokens: 0,
      costUsd: 0.24,
      costUsdRaw: 0.24,
      pricedCalls: 12,
      costPerCall: 0.02,
      cacheHitRate: 0,
      avgLatencyMs: 320,
      latencySamples: 12,
      avgTtftMs: 110,
      ttftSamples: 12,
      avgTps: 42,
      streamCalls: 12,
    };

    let navigatedTo = '';
    let renderer!: ReactTestRenderer;
    act(() => {
      renderer = create(
        <MemoryRouter initialEntries={['/usage-analytics?tab=rhythm']}>
          <Routes>
            <Route
              path="/usage-analytics"
              element={
                <RhythmBucketDetailPanel
                  bucket={bucket}
                  cubeRows={[]}
                  cubeDims={{ models: [], providers: [] }}
                  windowBounds={{ fromMs: windowFrom, toMs: windowTo }}
                  activeFilters={{
                    timeRange: 'custom',
                    customRange: null,
                    granularity: 'hour',
                    model: 'claude-sonnet-4',
                    provider: 'anthropic',
                    apiKeyHash: 'hash_new',
                    apiKeyHashes: ['hash_old', 'hash_new'],
                    apiKeyId: 'key_rotated_1',
                    apiKeyKeyword: '',
                    credential: '',
                    authFile: 'auth-a.json',
                    clientCategory: 'ide',
                    status: 'failed',
                    searchQuery: '',
                    minLatencyMs: '10000',
                    cacheStatus: 'hit',
                  }}
                  credentialDisplayContext={{
                    authMetaMap: new Map(),
                    authFileMap: new Map(),
                    sourceInfoMap: {
                      byAuthIndex: new Map(),
                      bySource: new Map(),
                      byIdentityKey: new Map(),
                    },
                    channelByAuthIndex: new Map(),
                  }}
                  pricingUnavailable={false}
                  tokenScope="all"
                  onClear={() => undefined}
                />
              }
            />
            <Route
              path="/monitoring"
              element={<LocationSpy onChange={(val) => { navigatedTo = val; }} />}
            />
          </Routes>
        </MemoryRouter>
      );
    });

    const drillBtn = renderer.root.findByProps({
      'data-testid': 'rhythm-bucket-view-monitoring-btn',
    });
    act(() => {
      drillBtn.props.onClick();
    });

    expect(navigatedTo).toContain('/monitoring?');
    const params = new URLSearchParams(navigatedTo.split('?')[1]);
    expect(params.get('from_ms')).toBe(String(windowFrom));
    expect(params.get('to_ms')).toBe(String(windowTo));
    expect(params.get('apiKeyId')).toBe('key_rotated_1');
    expect(params.get('api_key_hash')).toBeNull();
    expect(params.get('auth_file')).toBe('auth-a.json');
    expect(params.get('min_latency_ms')).toBe('10000');
    expect(params.get('cache_status')).toBe('hit');
    expect(params.get('model')).toBe('claude-sonnet-4');
    expect(params.get('provider')).toBe('anthropic');
  });
});
