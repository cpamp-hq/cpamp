import { describe, expect, it } from 'vitest';
import {
  MICRO_USD,
  POLICY_STARTER_TEMPLATES,
  POOL_STARTER_TEMPLATES,
  buildGlobalConfigPayload,
  buildPolicyPayload,
  buildPoolPayload,
  createEmptyPolicyDraft,
  defaultMonthlyAnchorMs,
  defaultWeeklyAnchorMs,
  formatMicroUsd,
  globalConfigToDraft,
  hhmmToMinutes,
  minutesToHHMM,
  normalizeRuleLegalDefaults,
  parseUsdToMicroUsd,
  policyToEditorDraft,
  summarizePolicyCardRows,
  summarizePolicyEnforcementMode,
  summarizePolicyHighlights,
  validateEndpointPath,
} from './governanceModel';
import type { GlobalConfigView, PolicyView } from '../governanceApi';

describe('governanceModel conversions & legal matrix', () => {
  it('converts USD to micro-USD and formats small amounts without rounding to zero', () => {
    expect(parseUsdToMicroUsd('50')).toBe(50 * MICRO_USD);
    expect(parseUsdToMicroUsd('$0.0025')).toBe(2500);
    expect(parseUsdToMicroUsd('0')).toBeNull();
    expect(parseUsdToMicroUsd('-5')).toBeNull();
    expect(formatMicroUsd(2500)).toBe('$0.0025');
    expect(formatMicroUsd(50 * MICRO_USD)).toBe('$50');
  });

  it('converts schedule HH:MM and minutes including midnight boundary', () => {
    expect(hhmmToMinutes('09:00')).toBe(540);
    expect(hhmmToMinutes('24:00', true)).toBe(1440);
    expect(hhmmToMinutes('24:00', false)).toBeNull();
    expect(minutesToHHMM(540)).toBe('09:00');
    expect(minutesToHHMM(1440)).toBe('24:00');
  });

  it('enforces backend legal enforcement x metric x durability matrix', () => {
    expect(normalizeRuleLegalDefaults('cost', 'hard', 'crash_durable', false)).toEqual({
      enforcement: 'observed',
      action: 'notify',
      durability: 'none',
    });
    expect(normalizeRuleLegalDefaults('token', 'hard', 'crash_durable', false)).toEqual({
      enforcement: 'soft',
      action: 'reject',
      durability: 'none',
    });
    expect(normalizeRuleLegalDefaults('request', 'observed', 'none', true)).toEqual({
      enforcement: 'soft',
      action: 'reject',
      durability: 'none',
    });
    expect(normalizeRuleLegalDefaults('request', 'hard', 'none', false)).toEqual({
      enforcement: 'hard',
      action: 'reject',
      durability: 'runtime_local',
    });
  });

  it('validates endpoint path patterns accurately', () => {
    expect(validateEndpointPath('/v1/chat/completions')).toBe(true);
    expect(validateEndpointPath('/v1/responses/*')).toBe(true);
    expect(validateEndpointPath('v1/chat')).toBe(false);
    expect(validateEndpointPath('/v1/*/chat')).toBe(false);
    expect(validateEndpointPath('/v1/../admin')).toBe(false);
  });

  it('all policy and pool starter templates compile to backend-valid payloads (observed/notify policy defaults + positive fixed anchors)', () => {
    for (const tpl of POLICY_STARTER_TEMPLATES) {
      const draft = tpl.build('zh-CN');
      if (!draft.name) draft.name = 'Custom';
      const built = buildPolicyPayload(draft, 'zh-CN');
      expect(built.errors).toEqual({});
      expect(built.createRequest).toBeDefined();
      // resourcepolicy/policy.go:799-802 requires top-level observed/notify
      expect(built.createRequest!.enforcement).toBe('observed');
      expect(built.createRequest!.action).toBe('notify');
      for (const r of built.createRequest!.rules ?? []) {
        if (r.window.kind === 'fixed') {
          expect(r.window.anchorAtMs).toBeGreaterThan(0);
        }
      }
    }

    for (const tpl of POOL_STARTER_TEMPLATES) {
      const draft = tpl.build('en');
      const built = buildPoolPayload(draft, 'en');
      expect(built.errors).toEqual({});
      expect(built.createRequest).toBeDefined();
      expect(built.createRequest!.rules.length).toBeGreaterThanOrEqual(1);
      for (const r of built.createRequest!.rules) {
        if (r.window.kind === 'fixed') {
          expect(r.window.anchorAtMs).toBeGreaterThan(0);
        }
      }
    }
  });

  it('preserves exact byte limits, sub-hour first_use windows, case-sensitive endpoint paths, and persisted disabled anomaly rules without drift', () => {
    const policy: PolicyView = {
      id: 'a'.repeat(32),
      name: 'Precision Policy',
      revision: 2,
      state: 'active',
      enforcement: 'observed',
      action: 'notify',
      rules: [
        {
          id: 'b'.repeat(32),
          metric: 'request',
          enforcement: 'soft',
          action: 'reject',
          durability: 'none',
          limitValue: 50,
          window: { kind: 'first_use', durationMs: 30 * 60_000 },
        },
      ],
      traffic: { maxRequestBodyBytes: 1_000_000 },
      endpointAccess: {
        mode: 'allowlist',
        endpoints: ['/v1/Chat', '/v1/chat'],
      },
      boundKeyCount: 0,
      createdAtMs: 1_000,
      updatedAtMs: 2_000,
    };

    const draft = policyToEditorDraft(policy, false);
    draft.name = 'Precision Policy Renamed';
    const built = buildPolicyPayload(draft, 'en', policy.revision);
    expect(built.errors).toEqual({});
    expect(built.updateRequest?.traffic?.maxRequestBodyBytes).toBe(1_000_000);
    expect(built.updateRequest?.rules?.[0]?.window).toEqual({
      kind: 'first_use',
      durationMs: 30 * 60_000,
    });
    expect(built.updateRequest?.endpointAccess?.endpoints).toEqual(['/v1/Chat', '/v1/chat']);

    // Comma-bearing endpoint paths remain single entries on round-trip
    const commaPolicy: PolicyView = {
      ...policy,
      endpointAccess: {
        mode: 'allowlist',
        endpoints: ['/v1/a,/v1/b', '/v1/chat'],
      },
    };
    const commaDraft = policyToEditorDraft(commaPolicy, false);
    const commaBuilt = buildPolicyPayload(commaDraft, 'en', commaPolicy.revision);
    expect(commaBuilt.errors).toEqual({});
    expect(commaBuilt.updateRequest?.endpointAccess?.endpoints).toEqual([
      '/v1/a,/v1/b',
      '/v1/chat',
    ]);

    // Calendar month anchor aligns to the 1st 00:00:00 in target timezone (e.g. Asia/Tokyo)
    const sampleMidMonth = Date.UTC(2027, 0, 12, 15, 30, 0);
    const tokyoAnchor = defaultMonthlyAnchorMs('Asia/Tokyo', sampleMidMonth);
    const tokyoParts = Object.fromEntries(
      new Intl.DateTimeFormat('en-US', {
        timeZone: 'Asia/Tokyo',
        year: 'numeric',
        month: '2-digit',
        day: '2-digit',
        hour: '2-digit',
        minute: '2-digit',
        hourCycle: 'h23',
      })
        .formatToParts(new Date(tokyoAnchor))
        .filter((p) => p.type !== 'literal')
        .map((p) => [p.type, p.value])
    );
    expect(tokyoParts).toEqual({
      year: '2027',
      month: '01',
      day: '01',
      hour: '00',
      minute: '00',
    });

    // Calendar week anchor aligns to ISO Monday 00:00:00 UTC
    const weeklyAnchor = defaultWeeklyAnchorMs(sampleMidMonth);
    const weeklyDate = new Date(weeklyAnchor);
    expect(weeklyDate.getUTCDay()).toBe(1);
    expect(weeklyDate.getUTCHours()).toBe(0);
    expect(weeklyDate.getUTCMinutes()).toBe(0);

    // Editing an existing monthly rule timezone recomputes the 1st-of-month anchor in the NEW timezone
    const tokyoMonthlyPolicy: PolicyView = {
      ...policy,
      rules: [
        {
          id: 'd'.repeat(32),
          metric: 'cost',
          enforcement: 'observed',
          action: 'notify',
          durability: 'none',
          limitValue: 10_000_000,
          window: {
            kind: 'fixed',
            calendarMonths: 1,
            timezone: 'Asia/Tokyo',
            anchorAtMs: tokyoAnchor,
          },
        },
      ],
    };
    const editedTzDraft = policyToEditorDraft(tokyoMonthlyPolicy, false);
    editedTzDraft.rules[0].timezone = 'America/Los_Angeles';
    const editedTzBuilt = buildPolicyPayload(editedTzDraft, 'en', tokyoMonthlyPolicy.revision);
    expect(editedTzBuilt.errors).toEqual({});
    const newLaAnchor = editedTzBuilt.updateRequest?.rules?.[0]?.window.anchorAtMs;
    expect(newLaAnchor).toBeDefined();
    expect(newLaAnchor).not.toBe(tokyoAnchor);
    const laParts = Object.fromEntries(
      new Intl.DateTimeFormat('en-US', {
        timeZone: 'America/Los_Angeles',
        day: '2-digit',
        hour: '2-digit',
        minute: '2-digit',
        hourCycle: 'h23',
      })
        .formatToParts(new Date(newLaAnchor!))
        .filter((p) => p.type !== 'literal')
        .map((p) => [p.type, p.value])
    );
    expect(laParts).toEqual({ day: '01', hour: '00', minute: '00' });

    // Persisted disabled anomaly rule + small byte limit preserved on unrelated global save
    const globalCfg: GlobalConfigView = {
      revision: 3,
      globalTraffic: { maxRequestBodyBytes: 4096 },
      globalAccess: {
        anomalyIpBan: {
          ruleId: 'c'.repeat(32),
          enabled: false,
          failureThreshold: 15,
          windowSeconds: 120,
          banDurationSeconds: 900,
          exemptCidrs: ['10.0.0.0/8'],
        },
      },
      updatedAtMs: 3_000,
    };
    const gDraft = globalConfigToDraft(globalCfg);
    gDraft.globalRpm = '500';
    const gBuilt = buildGlobalConfigPayload(gDraft, globalCfg.revision, 'en');
    expect(gBuilt.errors).toEqual({});
    expect(gBuilt.request?.globalTraffic?.maxRequestBodyBytes).toBe(4096);
    expect(gBuilt.request?.globalAccess?.anomalyIpBan).toMatchObject({
      ruleId: 'c'.repeat(32),
      enabled: false,
      failureThreshold: 15,
      windowSeconds: 120,
      banDurationSeconds: 900,
      exemptCidrs: ['10.0.0.0/8'],
    });
  });

  it('rejects empty allowlists to prevent accidental deny-all outages and summarizes them truthfully', () => {
    const draft = createEmptyPolicyDraft();
    draft.name = 'Endpoint Test';
    draft.endpointAccess.enabled = true;
    draft.endpointAccess.mode = 'allowlist';
    const built = buildPolicyPayload(draft, 'en');
    expect(built.errors.endpointAccess).toBeTruthy();

    const summary = summarizePolicyHighlights(
      {
        rules: [],
        enforcement: 'observed',
        endpointAccess: { mode: 'allowlist' },
      },
      'en'
    );
    expect(summary).toEqual(['Blocks all requests (empty allowlist)']);
  });

  it('rejects invalid traffic queue/burst combinations and hard rolling caps', () => {
    const draft = createEmptyPolicyDraft();
    draft.name = 'Strict test';
    draft.rules = [
      {
        clientKey: 'r1',
        metric: 'request',
        enforcement: 'hard',
        durability: 'runtime_local',
        limitInput: '20000',
        windowPreset: 'hourly',
        customAmount: '1',
        customUnit: 'hours',
        timezone: 'UTC',
        modelSelector: '',
      },
    ];
    draft.traffic.enabled = true;
    draft.traffic.burst = '10';
    const built = buildPolicyPayload(draft, 'en');
    expect(built.errors.r1).toContain('10,000');
    expect(built.errors.traffic).toContain('RPM');
  });

  it('round-trips policy and global config drafts and produces plain-language summaries', () => {
    const policy: PolicyView = {
      id: 'a'.repeat(32),
      name: 'Team Standard',
      revision: 3,
      state: 'active',
      enforcement: 'soft',
      action: 'reject',
      rules: [
        {
          id: 'b'.repeat(32),
          metric: 'request',
          enforcement: 'soft',
          action: 'reject',
          durability: 'none',
          limitValue: 1000,
          window: { kind: 'fixed', durationMs: 86_400_000 },
        },
      ],
      traffic: { rpm: 60, maxConcurrent: 8 },
      modelAccess: { mode: 'allowlist', models: ['gpt-4o'], denyReservedPrefixes: true },
      boundKeyCount: 2,
      createdAtMs: 1_000,
      updatedAtMs: 2_000,
    };

    const draft = policyToEditorDraft(policy, false);
    const built = buildPolicyPayload(draft, 'zh-CN', policy.revision);
    expect(built.errors).toEqual({});
    expect(built.updateRequest?.expectedRevision).toBe(3);
    expect(built.updateRequest?.rules?.[0]?.id).toBe('b'.repeat(32));

    const zhSummary = summarizePolicyHighlights(policy, 'zh-CN');
    expect(zhSummary.some((s) => s.includes('每天'))).toBe(true);
    expect(zhSummary.some((s) => s.includes('60'))).toBe(true);
    expect(zhSummary.some((s) => s.includes('仅允许 1 个模型'))).toBe(true);

    const primaryMode = summarizePolicyEnforcementMode(policy, 'zh-CN');
    const cardRows = summarizePolicyCardRows(policy, 'zh-CN', primaryMode.label);
    expect(cardRows[0]).toMatchObject({ label: '每天请求', value: '1,000 次', sub: undefined });
    expect(cardRows[1]).toMatchObject({ label: '速率与并发', value: '60 次/分 · 并发 ≤ 8' });
    expect(cardRows[2]).toMatchObject({ label: '模型访问', value: '仅允许 1 个模型' });

    const globalCfg: GlobalConfigView = {
      revision: 4,
      globalTraffic: { globalRpm: 600, ipRpm: 120 },
      globalAccess: {
        anomalyIpBan: {
          enabled: true,
          failureThreshold: 25,
          windowSeconds: 60,
          banDurationSeconds: 600,
        },
      },
      updatedAtMs: 5_000,
    };
    const gDraft = globalConfigToDraft(globalCfg);
    const gBuilt = buildGlobalConfigPayload(gDraft, globalCfg.revision, 'en');
    expect(gBuilt.errors).toEqual({});
    expect(gBuilt.request?.globalTraffic?.globalRpm).toBe(600);
    expect(gBuilt.request?.globalAccess?.anomalyIpBan?.failureThreshold).toBe(25);
  });
});
