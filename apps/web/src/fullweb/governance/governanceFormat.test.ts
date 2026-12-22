import { describe, expect, it } from 'vitest';
import {
  formatDurationMs,
  formatLocalDateTimeInput,
  formatMicroUsd,
  formatQuotaLimit,
  localizeCoverageReason,
  localizeModelScope,
  localizeWatermarkReason,
  parseAnchorAtMs,
} from './governanceFormat';

describe('governanceFormat', () => {
  it('formats micro-USD values accurately without float drift', () => {
    expect(formatMicroUsd(25_000_000)).toBe('$25.00');
    expect(formatMicroUsd(500_000)).toBe('$0.50');
    expect(formatMicroUsd(1_500)).toBe('$0.0015');
    expect(formatMicroUsd(0)).toBe('$0.00');
    expect(formatQuotaLimit('cost', 12_340_000)).toBe('$12.34');
    expect(formatQuotaLimit('request', 100)).toBe('100');
  });

  it('formats exact durations into readable localized units', () => {
    expect(formatDurationMs(60_000, 'en')).toBe('1 min');
    expect(formatDurationMs(3_600_000, 'zh-CN')).toBe('1 小时');
    expect(formatDurationMs(86_400_000, 'zh-CN')).toBe('1 天');
    expect(formatDurationMs(1_500, 'en')).toBe('1,500 ms');
  });

  it('parses epoch-ms integers, RFC3339 timestamps, and datetime-local inputs strictly', () => {
    expect(parseAnchorAtMs('1796083200000')).toBe(1796083200000);
    expect(parseAnchorAtMs('2026-12-01T00:00:00Z')).toBe(Date.parse('2026-12-01T00:00:00Z'));
    const localStr = formatLocalDateTimeInput(1796083200000);
    expect(localStr).toMatch(/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}$/);
    expect(parseAnchorAtMs(localStr)).toBeGreaterThan(0);
    expect(parseAnchorAtMs('')).toBeUndefined();
    expect(parseAnchorAtMs('0')).toBeUndefined();
    expect(parseAnchorAtMs('-1')).toBeUndefined();
    expect(parseAnchorAtMs('-5')).toBeUndefined();
    expect(parseAnchorAtMs('foo 1')).toBeUndefined();
    expect(parseAnchorAtMs('2026-02-30T12:00')).toBeUndefined();
    expect(parseAnchorAtMs('not-a-date')).toBeUndefined();
  });
  it('localizes governance scope, coverage reason, and suppresses redundant watermark echoes', () => {
    expect(localizeModelScope('entry_requested_model', 'zh-CN')).toBe('入口请求模型');
    expect(localizeCoverageReason('ingress_crash_durable_enforced', 'zh-CN')).toBe(
      '由网关崩溃持久化账本直接执行'
    );
    expect(localizeCoverageReason('cost_observation_unavailable', 'en')).toBe(
      'Cost usage observation unavailable'
    );
    expect(localizeWatermarkReason('current', 'current', 'zh-CN')).toBe('');
    expect(localizeWatermarkReason('lagging', 'delayed', 'en')).toContain('trails');
  });
});
