import { describe, expect, it } from 'vitest';
import {
  buildQuotaHistoryDrilldownUrl,
  buildRemainingCurveSeries,
  formatAdjacentTokenDelta,
  formatDropPercent,
  formatDropPP,
  formatQuotaDurationHours,
  formatQuotaWindowOptionLabel,
  formatSegmentInterval,
  formatSourcePercent,
  hasQuotaHistoryCredentialIdentity,
  isBroadDrilldownScope,
  isBroadMultiModelDrilldown,
} from './quotaHistoryModel';
describe('quotaHistoryModel', () => {
  it('inserts explicit null break sentinels before reset/rebound/gap/conflict points', () => {
    const { lineData, breakMarkers } = buildRemainingCurveSeries([
      { snapshot_id: 1, observed_at_ms: 1000, remaining_percent: 100, source: 'response_header' },
      { snapshot_id: 2, observed_at_ms: 2000, remaining_percent: 99, source: 'response_header' },
      {
        snapshot_id: 3,
        observed_at_ms: 5000,
        remaining_percent: 100,
        source: 'response_header',
        break_before: 'reset',
      },
      { snapshot_id: 4, observed_at_ms: 6000, remaining_percent: 98.5, source: 'response_header' },
    ]);

    expect(lineData).toHaveLength(5);
    expect(lineData[2].value[1]).toBeNull();
    expect(lineData[3].value).toEqual([5000, 100]);
    expect(breakMarkers).toHaveLength(1);
    expect(breakMarkers[0].point?.break_before).toBe('reset');
  });

  it('preserves source precision for sub-point and sub-0.01 percentages and drops', () => {
    expect(formatSourcePercent(100)).toBe('100%');
    expect(formatSourcePercent(99.6)).toBe('99.6%');
    expect(formatSourcePercent(99.25)).toBe('99.25%');
    expect(formatSourcePercent(0.004)).toBe('< 0.01%');
    expect(formatSourcePercent(null)).toBe('—');

    expect(formatDropPP(1)).toBe('1 pp');
    expect(formatDropPP(0.4)).toBe('0.4 pp');
    expect(formatDropPP(0.25)).toBe('0.25 pp');
    expect(formatDropPP(0.004)).toBe('< 0.01 pp');
    expect(formatQuotaDurationHours(2 * 3600 * 1000)).toBe('2h');
    expect(formatQuotaDurationHours(48 * 3600 * 1000)).toBe('2d');
    expect(formatDropPercent(54)).toBe('54%');
    expect(formatDropPercent(0.4)).toBe('0.4%');
    expect(formatDropPercent(0.004)).toBe('< 0.01%');
  });

  it('formats adjacent cycle deltas cleanly and uses absolute delta from zero baseline', () => {
    expect(
      formatAdjacentTokenDelta({
        previous_cycle_id: 1,
        previous_actual_start_ms: 100,
        previous_total_tokens: 400_000,
        previous_total_requests: 10,
        tokens_delta: 200_000,
        tokens_delta_ratio: 0.5,
        requests_delta: 5,
      })
    ).toEqual({ label: '+50.0%', direction: 'up' });

    expect(
      formatAdjacentTokenDelta({
        previous_cycle_id: 1,
        previous_actual_start_ms: 100,
        previous_total_tokens: 400_000,
        previous_total_requests: 10,
        tokens_delta: -100_000,
        tokens_delta_ratio: -0.25,
        requests_delta: -2,
      })
    ).toEqual({ label: '-25.0%', direction: 'down' });

    // Zero baseline has no ratio: must show signed absolute delta, never an invented +100%.
    const zeroBase = formatAdjacentTokenDelta({
      previous_cycle_id: 1,
      previous_actual_start_ms: 100,
      previous_total_tokens: 0,
      previous_total_requests: 0,
      tokens_delta: 125_000,
      tokens_delta_ratio: null,
      requests_delta: 3,
    });
    expect(zeroBase?.direction).toBe('up');
    expect(zeroBase?.label).toMatch(/^\+/);
    expect(zeroBase?.label).not.toContain('%');

    // Extreme positive ratios cap cleanly at >+999% instead of distorting layout.
    expect(
      formatAdjacentTokenDelta({
        previous_cycle_id: 1,
        previous_actual_start_ms: 100,
        previous_total_tokens: 174,
        previous_total_requests: 1,
        tokens_delta: 4_000_000_000,
        tokens_delta_ratio: 22_880_981.93,
        requests_delta: 18_000,
      })
    ).toEqual({ label: '>+999%', direction: 'up' });
  });

  it('clips segment drilldown URL to cycle bounds, returns null on empty intersection, and flags broad scopes', () => {
    const targetCtx = {
      title: 'codex-alpha',
      provider: 'codex',
      account: {
        auth_file_snapshot: 'codex-alpha.json',
        auth_index: 'idx-1',
        account_snapshot: 'alpha@example.com',
        auth_provider_snapshot: 'codex',
      },
    };
    const url = buildQuotaHistoryDrilldownUrl(
      targetCtx,
      1_700_000_001,
      1_700_090_001,
      ['gpt-5.4'],
      { startMs: 1_700_005_000, endMs: 1_700_060_000 }
    );

    expect(url).toContain('from_ms=1700005000');
    expect(url).toContain('to_ms=1700060000');
    expect(url).toContain('provider=codex');
    expect(url).toContain('auth_file=codex-alpha.json');
    expect(url).toContain('auth_index=idx-1');
    expect(url).toContain('model=gpt-5.4');

    // P2-2: Empty intersection must return null rather than expanding by +1ms beyond the cycle.
    expect(
      buildQuotaHistoryDrilldownUrl(targetCtx, 1_700_070_000, 1_700_080_000, ['gpt-5.4'], {
        startMs: 1_700_005_000,
        endMs: 1_700_060_000,
      })
    ).toBeNull();
    expect(buildQuotaHistoryDrilldownUrl(targetCtx, 1_700_005_000, 1_700_005_000)).toBeNull();

    expect(isBroadMultiModelDrilldown(['gpt-5.4'])).toBe(false);
    expect(isBroadMultiModelDrilldown(['claude-sonnet-4-5', 'claude-opus-4-5'])).toBe(true);
    expect(isBroadDrilldownScope({ model_scope_kind: 'all' })).toBe(false);
    expect(isBroadDrilldownScope({ model_scope_kind: 'all', is_lineage_ancestor: true })).toBe(true);
    expect(isBroadDrilldownScope({ model_scope_kind: 'all', has_lineage_overlap: true })).toBe(true);
    expect(isBroadDrilldownScope({ model_scope_kind: 'family', model_ids: ['gpt-5.4'] })).toBe(true);
    expect(isBroadDrilldownScope({ model_scope_kind: 'feature' })).toBe(true);
  });

  it('formats natural window labels and resolves cross-day segment intervals without ambiguity', () => {
    const weeklyMain = {
      logical_window_id: 1,
      provider: 'codex',
      provider_window_id: 'weekly',
      window_label: 'weekly',
      window_kind: 'weekly',
      window_mode: 'fixed',
      model_scope_kind: 'family',
      model_scope_key: 'codex_main',
      availability: 'active',
      generation: 1,
      first_seen_at_ms: 1,
      last_seen_at_ms: 2,
      activations: [],
    };
    const weeklySpark = {
      ...weeklyMain,
      logical_window_id: 2,
      model_scope_key: 'codex_spark',
    };
    // Single primary weekly window hides redundant "codex_main" suffix
    expect(formatQuotaWindowOptionLabel(weeklyMain, { allWindows: [weeklyMain] })).toBe('Weekly Quota');
    // When siblings share the same window kind, concise scope suffix disambiguates them
    expect(formatQuotaWindowOptionLabel(weeklyMain, { allWindows: [weeklyMain, weeklySpark] })).toBe(
      'Weekly Quota · Main'
    );
    expect(formatQuotaWindowOptionLabel(weeklySpark, { allWindows: [weeklyMain, weeklySpark] })).toBe(
      'Weekly Quota · Spark'
    );

    // Cross-day segment includes end date; same-day segment omits duplicate date
    const day1 = new Date(2026, 11, 20, 9, 28, 0).getTime();
    const day1Later = new Date(2026, 11, 20, 9, 35, 0).getTime();
    const day2 = new Date(2026, 11, 21, 8, 1, 0).getTime();
    expect(formatSegmentInterval(day1, day1Later, 'en-US')).toContain('12/20');
    expect(formatSegmentInterval(day1, day1Later, 'en-US')).not.toMatch(/12\/20.*12\/20/);
    expect(formatSegmentInterval(day1, day2, 'en-US')).toMatch(/12\/20.*12\/21/);

    // Consecutive sub-minute and cross-minute segments keep consistent HH:mm:ss precision
    const s1 = new Date(2026, 11, 20, 8, 33, 6).getTime();
    const s2 = new Date(2026, 11, 20, 8, 33, 31).getTime();
    const s3 = new Date(2026, 11, 20, 8, 33, 55).getTime();
    const s4 = new Date(2026, 11, 20, 8, 34, 27).getTime();
    const day2Sec = new Date(2026, 11, 21, 8, 1, 41).getTime();
    expect(formatSegmentInterval(s1, s2, 'en-US')).toContain('08:33:06 – 08:33:31');
    expect(formatSegmentInterval(s3, s4, 'en-US')).toContain('08:33:55 – 08:34:27');
    expect(formatSegmentInterval(s1, day2Sec, 'en-US')).toMatch(/12\/20.*08:33:06.*12\/21.*08:01:41/);
  });

  it('enforces backend credential identity eligibility consistently across analytics entry points', () => {
    expect(hasQuotaHistoryCredentialIdentity({ auth_file_snapshot: 'a.json' })).toBe(false);
    expect(hasQuotaHistoryCredentialIdentity({ auth_provider_snapshot: 'codex' })).toBe(false);
    expect(
      hasQuotaHistoryCredentialIdentity({
        auth_provider_snapshot: 'codex',
        auth_file_snapshot: 'a.json',
      })
    ).toBe(true);
  });
});
