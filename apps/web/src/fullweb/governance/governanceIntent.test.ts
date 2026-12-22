import { describe, expect, it } from 'vitest';
import type {
  CreatePolicyRequest,
  EffectivePolicyView,
  PolicyView,
  QuotaRuleView,
} from '../governanceApi';
import { formatWindowSummary } from './governanceFormat';
import {
  allowedIntentModes,
  anomalyHumanToSeconds,
  buildPolicyDiffSummary,
  bytesToHuman,
  durationMsToHuman,
  formatPolicyHeadlineSummary,
  formatPolicyTags,
  formatQuotaRuleSentence,
  humanBytesToBytes,
  humanDurationToMs,
  intentModeToRuleFields,
  isValidCidrOrIp,
  localizeDecisionOutcome,
  localizeDecisionReason,
  MAX_HARD_ROLLING_REQUEST_LIMIT,
  MAX_WINDOW_DURATION_MS,
  microUsdToInputString,
  msToSecondsInput,
  parseSecondsToMs,
  parseUsdToMicroUsd,
  resolveEffectiveKeyStatus,
  ruleFieldsToIntentMode,
  secondsToAnomalyHuman,
  type QuotaIntentMode,
} from './governanceIntent';
import { getPolicyPresets } from './governancePresets';
import { MAX_ANOMALY_WINDOW_SECONDS, MAX_TRAFFIC_REQUEST_BODY_BYTES } from './governanceNumeric';

const lang = 'en';

function makePolicy(overrides: Partial<PolicyView> = {}): PolicyView {
  return {
    id: 'a'.repeat(32),
    name: 'Team production',
    revision: 3,
    state: 'active',
    enforcement: 'soft',
    action: 'reject',
    rules: [],
    boundKeyCount: 0,
    createdAtMs: 1000,
    updatedAtMs: 2000,
    ...overrides,
  };
}

function toCreate(policy: PolicyView): CreatePolicyRequest {
  return {
    name: policy.name,
    enforcement: policy.enforcement,
    action: policy.action,
    rules: policy.rules,
    ...(policy.traffic ? { traffic: policy.traffic } : {}),
    ...(policy.modelAccess ? { modelAccess: policy.modelAccess } : {}),
    ...(policy.ipAccess ? { ipAccess: policy.ipAccess } : {}),
    ...(policy.endpointAccess ? { endpointAccess: policy.endpointAccess } : {}),
    ...(policy.scheduleAccess ? { scheduleAccess: policy.scheduleAccess } : {}),
  };
}

function makeEffective(overrides: Partial<EffectivePolicyView> = {}): EffectivePolicyView {
  return {
    apiKeyId: 'd'.repeat(32),
    keyName: 'Team key',
    lifecycle: 'active',
    paused: false,
    governanceRevision: 7,
    restoreEpoch: 2,
    evaluatedAtMs: 1_700_000_000_000,
    enforcementStatus: 'pending',
    quotaRules: [],
    recentDecisions: [],
    ...overrides,
  };
}

describe('governanceIntent: USD <-> micro-USD', () => {
  it('parses decimal USD into exact integer micro-USD', () => {
    expect(parseUsdToMicroUsd('25')).toBe(25_000_000);
    expect(parseUsdToMicroUsd('0.5')).toBe(500_000);
    expect(parseUsdToMicroUsd('0.0015')).toBe(1_500);
    expect(parseUsdToMicroUsd(' 12.34 ')).toBe(12_340_000);
    expect(parseUsdToMicroUsd('0.000001')).toBe(1);
    expect(parseUsdToMicroUsd('00025')).toBe(25_000_000);
  });

  it('returns undefined for blank input and NaN for invalid amounts', () => {
    expect(parseUsdToMicroUsd('')).toBeUndefined();
    expect(parseUsdToMicroUsd('   ')).toBeUndefined();
    for (const bad of [
      '0',
      '0.0',
      '-1',
      '-0.5',
      '1.1234567',
      '1e5',
      'abc',
      '25.',
      '.5',
      '1,000',
      '9999999999999',
    ]) {
      expect(Number.isNaN(parseUsdToMicroUsd(bad))).toBe(true);
    }
  });

  it('round-trips micro-USD back to the minimal input string', () => {
    expect(microUsdToInputString(25_000_000)).toBe('25');
    expect(microUsdToInputString(500_000)).toBe('0.5');
    expect(microUsdToInputString(1_500)).toBe('0.0015');
    expect(microUsdToInputString(12_340_000)).toBe('12.34');
    expect(microUsdToInputString(1)).toBe('0.000001');
    expect(microUsdToInputString(0)).toBe('');
    expect(microUsdToInputString(-5)).toBe('');
    expect(microUsdToInputString(1.5)).toBe('');

    for (const value of [25_000_000, 500_000, 1_500, 12_340_000, 1]) {
      expect(parseUsdToMicroUsd(microUsdToInputString(value))).toBe(value);
    }
  });
});

describe('governanceIntent: durations', () => {
  it('converts milliseconds to the largest exact human unit', () => {
    expect(durationMsToHuman(86_400_000)).toEqual({ amount: '1', unit: 'day' });
    expect(durationMsToHuman(3_600_000)).toEqual({ amount: '1', unit: 'hour' });
    expect(durationMsToHuman(60_000)).toEqual({ amount: '1', unit: 'minute' });
    expect(durationMsToHuman(1_500)).toEqual({ amount: '1500', unit: 'ms' });
    expect(durationMsToHuman(2_000)).toEqual({ amount: '2', unit: 'second' });
    expect(durationMsToHuman(0)).toEqual({ amount: '', unit: 'day' });
  });

  it('parses human durations to milliseconds and rejects malformed or out-of-range units', () => {
    expect(humanDurationToMs('24', 'hour')).toBe(86_400_000);
    expect(humanDurationToMs('1', 'day')).toBe(86_400_000);
    expect(humanDurationToMs('30', 'minute')).toBe(1_800_000);
    expect(humanDurationToMs('500', 'ms')).toBe(500);
    expect(humanDurationToMs('', 'hour')).toBeUndefined();
    expect(Number.isNaN(humanDurationToMs('1.5', 'hour') as number)).toBe(true);
    expect(Number.isNaN(humanDurationToMs('1e3', 'second') as number)).toBe(true);

    // Upper bound is 366 days; anything above is rejected.
    expect(humanDurationToMs('366', 'day')).toBe(MAX_WINDOW_DURATION_MS);
    expect(Number.isNaN(humanDurationToMs('367', 'day') as number)).toBe(true);
    expect(Number.isNaN(humanDurationToMs('8791', 'hour') as number)).toBe(true);
  });

  it('converts bytes to the largest exact human unit with a 512 MiB upper bound', () => {
    expect(bytesToHuman(10 * 1024 * 1024)).toEqual({ amount: '10', unit: 'MB' });
    expect(bytesToHuman(1024)).toEqual({ amount: '1', unit: 'KB' });
    expect(bytesToHuman(100)).toEqual({ amount: '100', unit: 'B' });
    expect(bytesToHuman(0)).toEqual({ amount: '', unit: 'MB' });

    expect(humanBytesToBytes('10', 'MB')).toBe(10 * 1024 * 1024);
    expect(humanBytesToBytes('2', 'KB')).toBe(2048);
    expect(humanBytesToBytes('512', 'MB')).toBe(MAX_TRAFFIC_REQUEST_BODY_BYTES);
    expect(Number.isNaN(humanBytesToBytes('513', 'MB') as number)).toBe(true);
    expect(humanBytesToBytes('', 'MB')).toBeUndefined();
    expect(Number.isNaN(humanBytesToBytes('0', 'MB') as number)).toBe(true);
    expect(Number.isNaN(humanBytesToBytes('-1', 'MB') as number)).toBe(true);
    expect(Number.isNaN(humanBytesToBytes('1.5', 'MB') as number)).toBe(true);
  });

  it('converts seconds input with millisecond precision and rejects values over the bound', () => {
    expect(msToSecondsInput(2500)).toBe('2.5');
    expect(msToSecondsInput(3000)).toBe('3');
    expect(msToSecondsInput(1)).toBe('0.001');
    expect(msToSecondsInput(0)).toBe('');

    expect(parseSecondsToMs('2.5')).toBe(2500);
    expect(parseSecondsToMs('60', { maxMs: 60_000 })).toBe(60_000);
    expect(parseSecondsToMs('')).toBeUndefined();
    expect(Number.isNaN(parseSecondsToMs('60.001', { maxMs: 60_000 }) as number)).toBe(true);
    expect(Number.isNaN(parseSecondsToMs('61', { maxMs: 60_000 }) as number)).toBe(true);
    expect(Number.isNaN(parseSecondsToMs('1e2') as number)).toBe(true);
  });

  it('converts anomaly windows in seconds with the 24h bound', () => {
    expect(secondsToAnomalyHuman(3600)).toEqual({ amount: '1', unit: 'hour' });
    expect(secondsToAnomalyHuman(60)).toEqual({ amount: '1', unit: 'minute' });
    expect(secondsToAnomalyHuman(5)).toEqual({ amount: '5', unit: 'second' });

    expect(anomalyHumanToSeconds('60', 'second')).toBe(60);
    expect(anomalyHumanToSeconds('1', 'hour')).toBe(3600);
    expect(anomalyHumanToSeconds('1440', 'minute')).toBe(MAX_ANOMALY_WINDOW_SECONDS);
    expect(Number.isNaN(anomalyHumanToSeconds('1441', 'minute') as number)).toBe(true);
    expect(Number.isNaN(anomalyHumanToSeconds('25', 'hour') as number)).toBe(true);
    expect(anomalyHumanToSeconds('', 'second')).toBeUndefined();
  });
});

describe('governanceIntent: isValidCidrOrIp', () => {
  it('accepts valid IPv4, IPv4 CIDR, IPv6, compressed forms, and IPv4-mapped IPv6', () => {
    expect(isValidCidrOrIp('10.0.0.1')).toBe(true);
    expect(isValidCidrOrIp('10.0.0.0/8')).toBe(true);
    expect(isValidCidrOrIp('255.255.255.255/32')).toBe(true);
    expect(isValidCidrOrIp('2001:db8::1')).toBe(true);
    expect(isValidCidrOrIp('::1')).toBe(true);
    expect(isValidCidrOrIp('::')).toBe(true);
    expect(isValidCidrOrIp('::ffff:192.168.1.1')).toBe(true);
    expect(isValidCidrOrIp('2001:db8:0:0:0:0:0:1')).toBe(true);
    expect(isValidCidrOrIp('2001:db8::/64')).toBe(true);
  });

  it('rejects out-of-range prefixes, invalid octets, double compression, and whitespace', () => {
    expect(isValidCidrOrIp('10.0.0.0/33')).toBe(false);
    expect(isValidCidrOrIp('2001:db8::/129')).toBe(false);
    expect(isValidCidrOrIp('256.1.1.1')).toBe(false);
    expect(isValidCidrOrIp('10.0.0')).toBe(false);
    expect(isValidCidrOrIp('1::2::3')).toBe(false);
    expect(isValidCidrOrIp('2001:db8:::1')).toBe(false);
    expect(isValidCidrOrIp(' 10.0.0.1')).toBe(false);
    expect(isValidCidrOrIp('10.0.0.1 ')).toBe(false);
    expect(isValidCidrOrIp('')).toBe(false);
    expect(isValidCidrOrIp('not-an-ip')).toBe(false);
    expect(isValidCidrOrIp('10.0.0.1/')).toBe(false);
  });

  it('rejects IPv4 leading zeros, CIDR prefix leading zeros, and IPv4-mapped prefixes below 96', () => {
    expect(isValidCidrOrIp('010.0.0.1')).toBe(false);
    expect(isValidCidrOrIp('10.0.0.0/08')).toBe(false);
    expect(isValidCidrOrIp('::1/064')).toBe(false);
    expect(isValidCidrOrIp('::ffff:10.0.0.1/64')).toBe(false);
    expect(isValidCidrOrIp('::ffff:10.0.0.1/96')).toBe(true);
    expect(isValidCidrOrIp('::ffff:10.0.0.1/128')).toBe(true);
  });
});

describe('governanceIntent: quota intent matrix', () => {
  it('exposes per-metric intent modes for policy and pool scopes', () => {
    expect(allowedIntentModes('cost', 'policy')).toEqual(['observe']);
    expect(allowedIntentModes('token', 'policy')).toEqual(['observe', 'soft_block']);
    expect(allowedIntentModes('request', 'policy')).toEqual([
      'observe',
      'soft_block',
      'hard_runtime',
      'hard_durable',
    ]);
    expect(allowedIntentModes('cost', 'pool')).toEqual([]);
    expect(allowedIntentModes('token', 'pool')).toEqual(['soft_block']);
    expect(allowedIntentModes('request', 'pool')).toEqual([
      'soft_block',
      'hard_runtime',
      'hard_durable',
    ]);
  });

  it('maps intent modes to rule fields and back exactly', () => {
    const expected: Record<
      QuotaIntentMode,
      { enforcement: string; action: string; durability: string }
    > = {
      observe: { enforcement: 'observed', action: 'notify', durability: 'none' },
      soft_block: { enforcement: 'soft', action: 'reject', durability: 'none' },
      hard_runtime: { enforcement: 'hard', action: 'reject', durability: 'runtime_local' },
      hard_durable: { enforcement: 'hard', action: 'reject', durability: 'crash_durable' },
    };
    for (const mode of Object.keys(expected) as QuotaIntentMode[]) {
      const fields = intentModeToRuleFields(mode);
      expect(fields).toEqual(expected[mode]);
      expect(ruleFieldsToIntentMode(fields)).toBe(mode);
    }
  });

  it('treats hard enforcement without runtime_local as durable', () => {
    expect(
      ruleFieldsToIntentMode({ enforcement: 'hard', action: 'reject', durability: 'none' })
    ).toBe('hard_durable');
    expect(
      ruleFieldsToIntentMode({ enforcement: 'hard', action: 'reject', durability: undefined })
    ).toBe('hard_durable');
    expect(
      ruleFieldsToIntentMode({ enforcement: 'soft', action: 'notify', durability: 'none' })
    ).toBe('soft_block');
    expect(
      ruleFieldsToIntentMode({ enforcement: 'observed', action: 'reject', durability: 'none' })
    ).toBe('observe');
  });
});

describe('governanceIntent: buildPolicyDiffSummary', () => {
  it('returns no rows when the request matches the policy', () => {
    const policy = makePolicy({
      rules: [
        {
          metric: 'request',
          enforcement: 'soft',
          action: 'reject',
          durability: 'none',
          limitValue: 100,
          window: { kind: 'rolling', durationMs: 60_000 },
        },
      ],
      traffic: { rpm: 60, burst: 10, maxConcurrent: 4 },
    });
    expect(buildPolicyDiffSummary(policy, toCreate(policy), lang)).toEqual([]);
  });

  it('reports changed name, rules, traffic, and access sections', () => {
    const before = makePolicy({
      name: 'Before',
      rules: [
        {
          metric: 'request',
          enforcement: 'soft',
          action: 'reject',
          durability: 'none',
          limitValue: 100,
          window: { kind: 'rolling', durationMs: 60_000 },
        },
      ],
      traffic: { rpm: 60 },
      modelAccess: { mode: 'allowlist', models: ['gpt-5'], denyReservedPrefixes: false },
    });
    const after: CreatePolicyRequest = {
      name: 'After',
      enforcement: 'hard',
      action: 'reject',
      rules: [
        {
          metric: 'token',
          enforcement: 'soft',
          action: 'reject',
          durability: 'none',
          limitValue: 10_000,
          window: { kind: 'rolling', durationMs: 3_600_000 },
        },
      ],
      traffic: { rpm: 120, burst: 20 },
      modelAccess: { mode: 'denylist', models: ['gpt-4'], denyReservedPrefixes: true },
      ipAccess: { mode: 'allowlist', cidrs: ['10.0.0.0/8'] },
      endpointAccess: { mode: 'allowlist', protocols: ['openai_chat'], endpoints: ['/v1/chat'] },
      scheduleAccess: {
        mode: 'allowlist',
        timezone: 'UTC',
        windows: [{ days: [1, 2, 3], startMinute: 540, endMinute: 1080 }],
      },
    };
    const rows = buildPolicyDiffSummary(before, after, lang);
    const sections = rows.map((row) => row.section);
    expect(sections).toContain('Policy name');
    expect(sections).toContain('Quota rules');
    expect(sections).toContain('Traffic');
    expect(sections).toContain('Model access');
    expect(sections).toContain('IP access');
    expect(sections).toContain('Endpoint access');
    expect(sections).toContain('Schedule access');
    expect(rows.some((row) => row.before === 'Before' && row.after === 'After')).toBe(true);
    // The rules row renders human-readable sentences instead of raw JSON.
    const rulesRow = rows.find((row) => row.section === 'Quota rules');
    expect(rulesRow?.before).toContain('Up to 100');
    expect(rulesRow?.after).toContain('Up to 10,000');
  });

  it('treats unconfigured sections as removed or added rather than unchanged', () => {
    const before = makePolicy({ name: 'Same', traffic: { rpm: 60 } });
    const after: CreatePolicyRequest = { name: 'Same', traffic: { rpm: 60 } };
    expect(buildPolicyDiffSummary(before, after, lang)).toEqual([]);

    const removed = buildPolicyDiffSummary(before, { name: 'Same' }, lang);
    const trafficRow = removed.find((row) => row.section === 'Traffic');
    expect(trafficRow?.before).toBe('60 rpm');
    expect(trafficRow?.after).toBe('Not configured');
  });
});

describe('governanceIntent: formatPolicyTags', () => {
  it('caps visible tags at three and reports the overflow count', () => {
    const policy = makePolicy({
      rules: [
        {
          metric: 'request',
          enforcement: 'soft',
          action: 'reject',
          durability: 'none',
          limitValue: 100,
          window: { kind: 'rolling', durationMs: 60_000 },
        },
        {
          metric: 'token',
          enforcement: 'soft',
          action: 'reject',
          durability: 'none',
          limitValue: 10_000,
          window: { kind: 'rolling', durationMs: 3_600_000 },
        },
      ],
      traffic: { rpm: 60 },
      modelAccess: { mode: 'allowlist', models: ['gpt-5'], denyReservedPrefixes: false },
      ipAccess: { mode: 'denylist', cidrs: ['10.0.0.0/8'] },
    });
    const { tags, overflow } = formatPolicyTags(policy, lang);
    expect(tags).toHaveLength(3);
    expect(overflow).toBe(2);
    expect(tags[0]).toBe('100 requests / 1 min');
    expect(tags[1]).toBe('10,000 tokens / 1 hour');
    expect(tags[2]).toBe('60 rpm');
  });

  it('returns no tags and zero overflow for a policy with no configured rules', () => {
    const { tags, overflow } = formatPolicyTags(makePolicy(), lang);
    expect(tags).toEqual([]);
    expect(overflow).toBe(0);
  });

  it('builds a headline summary from the first rule plus overflow count', () => {
    const policy = makePolicy({
      rules: [
        {
          metric: 'request',
          enforcement: 'soft',
          action: 'reject',
          durability: 'none',
          limitValue: 100,
          window: { kind: 'rolling', durationMs: 60_000 },
        },
        {
          metric: 'token',
          enforcement: 'soft',
          action: 'reject',
          durability: 'none',
          limitValue: 10_000,
          window: { kind: 'rolling', durationMs: 3_600_000 },
        },
      ],
      traffic: { rpm: 60 },
    });
    const summary = formatPolicyHeadlineSummary(policy, lang);
    expect(summary).toContain('Up to 100 requests per rolling 1 min');
    expect(summary).toContain('+2 more');
  });
});

describe('governanceIntent: formatQuotaRuleSentence and formatPolicyTags units', () => {
  function ruleFor(
    metric: 'request' | 'token' | 'cost',
    window:
      | { kind: 'rolling'; durationMs: number }
      | { kind: 'fixed'; durationMs: number }
  ): QuotaRuleView {
    return {
      metric,
      enforcement: metric === 'cost' ? 'observed' : 'soft',
      action: metric === 'cost' ? 'notify' : 'reject',
      durability: 'none',
      limitValue: metric === 'cost' ? 20_000_000 : metric === 'token' ? 10_000 : 100,
      window,
    };
  }

  it('renders natural English units, omits the cost noun, and never doubles spaces', () => {
    expect(
      formatQuotaRuleSentence(ruleFor('request', { kind: 'rolling', durationMs: 60_000 }), 'en')
    ).toBe('Up to 100 requests per rolling 1 min · Soft limit');
    expect(
      formatQuotaRuleSentence(ruleFor('token', { kind: 'fixed', durationMs: 3_600_000 }), 'en')
    ).toBe('Up to 10,000 tokens per fixed 1 hour · Soft limit');
    const cost = formatQuotaRuleSentence(
      ruleFor('cost', { kind: 'rolling', durationMs: 86_400_000 }),
      'en'
    );
    expect(cost).toBe('Up to $20.00 per rolling 1 day · Observe only');
    expect(cost).not.toContain('Cost');
    expect(cost).not.toMatch(/\s{2,}/);

    const { tags } = formatPolicyTags(
      makePolicy({
        rules: [ruleFor('cost', { kind: 'rolling', durationMs: 86_400_000 })],
      }),
      'en'
    );
    expect(tags[0]).toBe('$20.00 / 1 day');
    expect(tags[0]).not.toMatch(/\s{2,}/);
  });

  it('uses 次请求 / Token in Simplified Chinese and 次請求 / Token in Traditional Chinese', () => {
    const zhRule = formatQuotaRuleSentence(
      ruleFor('request', { kind: 'rolling', durationMs: 60_000 }),
      'zh-CN'
    );
    expect(zhRule).toContain('100 次请求');
    expect(zhRule).not.toContain('请求数');
    expect(
      formatQuotaRuleSentence(ruleFor('token', { kind: 'fixed', durationMs: 3_600_000 }), 'zh-CN')
    ).toContain('10,000 Token');

    const twRule = formatQuotaRuleSentence(
      ruleFor('request', { kind: 'rolling', durationMs: 60_000 }),
      'zh-TW'
    );
    expect(twRule).toContain('100 次請求');
    expect(
      formatQuotaRuleSentence(ruleFor('token', { kind: 'fixed', durationMs: 3_600_000 }), 'zh-TW')
    ).toContain('10,000 Token');

    const zhTags = formatPolicyTags(
      makePolicy({
        rules: [
          ruleFor('request', { kind: 'rolling', durationMs: 60_000 }),
          ruleFor('token', { kind: 'rolling', durationMs: 3_600_000 }),
        ],
      }),
      'zh-CN'
    );
    expect(zhTags.tags[0]).toContain('次请求');
    expect(zhTags.tags[0]).not.toContain('请求数');
    expect(zhTags.tags[1]).toContain('Token');
  });

  it('uses genitive units and window phrasing in Russian', () => {
    const rolling = formatQuotaRuleSentence(
      ruleFor('request', { kind: 'rolling', durationMs: 60_000 }),
      'ru'
    );
    expect(rolling).toContain('100 запросов');
    expect(rolling).toContain('за скользящее окно 1 мин');

    const fixed = formatQuotaRuleSentence(
      ruleFor('token', { kind: 'fixed', durationMs: 3_600_000 }),
      'ru'
    );
    expect(fixed).toContain('10,000 токенов');
    expect(fixed).toContain('за фиксированное окно 1 час');

    const cost = formatQuotaRuleSentence(
      ruleFor('cost', { kind: 'rolling', durationMs: 86_400_000 }),
      'ru'
    );
    expect(cost).toBe('До $20.00 за скользящее окно 1 день · Только наблюдение');
    expect(cost).not.toMatch(/\s{2,}/);
  });
});

describe('governanceIntent: localizeDecisionResult and effective key status', () => {
  it('localizes decision outcomes with tones and falls back to neutral', () => {
    expect(localizeDecisionOutcome('within_limit', lang)).toEqual({
      label: 'Allowed',
      tone: 'success',
    });
    expect(localizeDecisionOutcome('allowed', lang)).toEqual({
      label: 'Allowed',
      tone: 'success',
    });
    expect(localizeDecisionOutcome('notify_required', lang)).toEqual({
      label: 'Threshold noted',
      tone: 'warning',
    });
    expect(localizeDecisionOutcome('rejected', lang)).toEqual({
      label: 'Blocked',
      tone: 'danger',
    });
    expect(localizeDecisionOutcome('indeterminate', lang)).toEqual({
      label: 'Indeterminate',
      tone: 'warning',
    });
    expect(localizeDecisionOutcome('custom_event', lang)).toEqual({
      label: 'custom event',
      tone: 'neutral',
    });
    expect(localizeDecisionOutcome('', lang)).toEqual({ label: 'Unknown', tone: 'neutral' });
  });

  it('localizes decision reason codes and falls back to spaced text', () => {
    expect(localizeDecisionReason('within_limit', lang)).toBe('Within limit');
    expect(localizeDecisionReason('quota_exceeded', lang)).toBe('Quota threshold reached');
    expect(localizeDecisionReason('soft_quota_exceeded', lang)).toBe('Quota threshold reached');
    expect(localizeDecisionReason('rpm_exceeded', lang)).toBe('Rate limit exceeded');
    expect(localizeDecisionReason('max_concurrent', lang)).toBe('Concurrency limit reached');
    expect(localizeDecisionReason('model_denied', lang)).toBe('Model not permitted');
    expect(localizeDecisionReason('ip_banned', lang)).toBe('IP address not permitted');
    expect(localizeDecisionReason('protocol_denied', lang)).toBe(
      'Endpoint or protocol not permitted'
    );
    expect(localizeDecisionReason('outside_schedule', lang)).toBe('Outside allowed schedule');
    expect(localizeDecisionReason('key_paused', lang)).toBe('API key paused');
    expect(localizeDecisionReason('expired', lang)).toBe('API key expired');
    expect(localizeDecisionReason('soft_hold', lang)).toBe('Temporary soft-limit hold');
    expect(localizeDecisionReason('request_body_too_large', lang)).toBe(
      'Request body exceeds limit'
    );
    expect(localizeDecisionReason('queue_timeout', lang)).toBe('Queue wait timed out');
    expect(localizeDecisionReason('queue_full', lang)).toBe('Request queue full');
    expect(localizeDecisionReason('coverage_gap', lang)).toBe('Usage data incomplete');
    expect(localizeDecisionReason('custom_reason', lang)).toBe('custom reason');
    expect(localizeDecisionReason('', lang)).toBe('Unknown');
  });

  it('derives effective key status across capability, lifecycle, and binding states', () => {
    const activeEffective = makeEffective({
      enforcementStatus: 'pending',
      binding: {
        apiKeyId: 'd'.repeat(32),
        policyId: 'a'.repeat(32),
        revision: 4,
        enabled: true,
        createdAtMs: 1,
        updatedAtMs: 2,
      },
      policy: {
        id: 'a'.repeat(32),
        name: 'Team production',
        revision: 3,
        state: 'active',
        enforcement: 'soft',
        action: 'reject',
      },
    });

    expect(resolveEffectiveKeyStatus(activeEffective, false, 'external_unsupported', lang)).toEqual(
      {
        label: 'Enforcement turned off',
        detail:
          'Gateway policy enforcement is disabled; limits are shown for reference only.',
        tone: 'warning',
      }
    );
    expect(resolveEffectiveKeyStatus(activeEffective, false, 'embedded_disabled', lang).tone).toBe(
      'warning'
    );
    expect(
      resolveEffectiveKeyStatus(
        makeEffective({ lifecycle: 'revoked', enforcementStatus: 'pending' }),
        false,
        'embedded_enabled',
        lang
      ).tone
    ).toBe('danger');
    expect(resolveEffectiveKeyStatus(activeEffective, true, 'embedded_enabled', lang).label).toBe(
      'Key access paused'
    );
    expect(
      resolveEffectiveKeyStatus(
        makeEffective({ lifecycle: 'expired' }),
        false,
        'embedded_enabled',
        lang
      ).label
    ).toBe('Key expired');
    expect(resolveEffectiveKeyStatus(null, false, 'embedded_enabled', lang).label).toBe(
      'No policy bound'
    );

    const disabledPolicy = makeEffective({
      ...activeEffective,
      policy: { ...activeEffective.policy!, state: 'disabled' },
    });
    expect(resolveEffectiveKeyStatus(disabledPolicy, false, 'embedded_enabled', lang).label).toBe(
      'Bound policy is disabled'
    );

    const disabledBinding = makeEffective({
      ...activeEffective,
      binding: { ...activeEffective.binding!, enabled: false },
    });
    expect(
      resolveEffectiveKeyStatus(disabledBinding, false, 'embedded_enabled', lang).label
    ).toBe('Policy binding is inactive');

    expect(resolveEffectiveKeyStatus(activeEffective, false, 'embedded_enabled', lang)).toEqual({
      label: 'Pending gateway refresh',
      detail:
        'Recent policy changes will take effect after the next gateway snapshot sync.',
      tone: 'info',
    });

    const readyEffective = makeEffective({
      ...activeEffective,
      enforcementStatus: 'unset',
    });
    expect(resolveEffectiveKeyStatus(readyEffective, false, 'embedded_enabled', lang)).toEqual({
      label: 'Governed by "Team production"',
      detail: 'Policy limits and global rules apply to incoming requests.',
      tone: 'success',
    });
  });
});

describe('governanceIntent: getPolicyPresets backend-compliant rules', () => {
  it('returns localized preset metadata for every preset id', () => {
    const presets = getPolicyPresets(lang);
    expect(presets.map((preset) => preset.id)).toEqual([
      'trial',
      'team_daily',
      'production_guard',
      'blank',
    ]);
    for (const preset of presets) {
      expect(preset.title.length).toBeGreaterThan(0);
      expect(preset.description.length).toBeGreaterThan(0);
      if (preset.id !== 'blank') {
        expect(preset.defaultName.length).toBeGreaterThan(0);
      } else {
        expect(preset.defaultName).toBe('');
      }
    }
    const zhPresets = getPolicyPresets('zh-CN');
    expect(zhPresets[0].title).not.toBe(presets[0].title);
  });

  it('keeps every preset at top-level observed/notify across presets', () => {
    for (const preset of getPolicyPresets('en')) {
      expect(preset.request.enforcement).toBe('observed');
      expect(preset.request.action).toBe('notify');
    }
  });

  it('produces valid intent, bounds, and traffic pairings for every non-blank preset', () => {
    const presets = getPolicyPresets(lang).filter((preset) => preset.id !== 'blank');
    expect(presets.length).toBe(3);

    for (const preset of presets) {
      const request = preset.request;
      const rules = request.rules ?? [];
      const traffic = request.traffic;
      expect(rules.length > 0 || traffic !== undefined).toBe(true);

      for (const rule of rules) {
        const mode = ruleFieldsToIntentMode(rule);
        expect(allowedIntentModes(rule.metric, 'policy')).toContain(mode);
        expect(rule.limitValue).toBeGreaterThan(0);
        expect(Number.isSafeInteger(rule.limitValue)).toBe(true);

        if (rule.window.kind === 'rolling') {
          expect(rule.window.durationMs ?? 0).toBeGreaterThan(0);
          expect(rule.window.durationMs ?? 0).toBeLessThanOrEqual(MAX_WINDOW_DURATION_MS);
        }
        if (rule.metric === 'request' && mode.startsWith('hard')) {
          expect(rule.limitValue).toBeLessThanOrEqual(MAX_HARD_ROLLING_REQUEST_LIMIT);
        }
      }

      if (traffic) {
        if (traffic.burst !== undefined) {
          expect(traffic.rpm).toBeGreaterThan(0);
        }
        if (traffic.rpsBurst !== undefined) {
          expect(traffic.rps).toBeGreaterThan(0);
        }
        if (traffic.maxRequestBodyBytes !== undefined) {
          expect(traffic.maxRequestBodyBytes).toBeLessThanOrEqual(MAX_TRAFFIC_REQUEST_BODY_BYTES);
        }
        if (traffic.queueMaxDepth !== undefined || traffic.queueTimeoutMs !== undefined) {
          expect(traffic.queueMaxDepth).toBeGreaterThan(0);
          expect(traffic.queueTimeoutMs).toBeGreaterThan(0);
          expect(traffic.maxConcurrent).toBeGreaterThan(0);
        }
      }
    }
  });

  it('keeps the blank preset free of rules and traffic', () => {
    const blank = getPolicyPresets(lang).find((preset) => preset.id === 'blank')!;
    expect(blank.request.rules ?? []).toEqual([]);
    expect(blank.request.traffic).toBeUndefined();
    expect(blank.defaultName).toBe('');
  });

  it('matches the published preset payloads', () => {
    const presets = getPolicyPresets(lang);
    const trial = presets.find((preset) => preset.id === 'trial')!;
    expect(trial.request.rules).toEqual([
      {
        metric: 'request',
        enforcement: 'hard',
        action: 'reject',
        durability: 'crash_durable',
        limitValue: 100,
        window: { kind: 'rolling', durationMs: 86_400_000 },
      },
    ]);
    expect(trial.request.traffic).toEqual({ rpm: 10 });

    const teamDaily = presets.find((preset) => preset.id === 'team_daily')!;
    expect(teamDaily.request.rules).toEqual([
      {
        metric: 'cost',
        enforcement: 'observed',
        action: 'notify',
        durability: 'none',
        limitValue: 20_000_000,
        window: { kind: 'rolling', durationMs: 86_400_000 },
      },
      {
        metric: 'token',
        enforcement: 'soft',
        action: 'reject',
        durability: 'none',
        limitValue: 100_000,
        window: { kind: 'rolling', durationMs: 86_400_000 },
      },
    ]);
    expect(teamDaily.request.traffic).toEqual({ rpm: 60 });

    const productionGuard = presets.find((preset) => preset.id === 'production_guard')!;
    expect(productionGuard.request.traffic).toEqual({
      rpm: 120,
      burst: 20,
      maxConcurrent: 10,
      maxRequestBodyBytes: 10_485_760,
    });
  });
});

describe('governanceFormat: formatWindowSummary', () => {
  it('substitutes calendar month values without leaving raw placeholders', () => {
    const summary = formatWindowSummary(
      { kind: 'fixed', calendarMonths: 3, timezone: 'UTC' },
      'en'
    );
    expect(summary).toContain('3');
    expect(summary).not.toContain('{value}');
    expect(summary).not.toContain('{months}');
  });
});
