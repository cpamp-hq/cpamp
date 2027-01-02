// Pure domain helpers for the redesigned Governance UI:
// unit conversions, window presets, legal enforcement matrix, client validation,
// starter templates, and plain-language summarizers.

import {
  governanceText,
  resolveGovernanceLang,
  type GovernanceTextKey,
} from '../../i18n/governanceWorkspace';
import type {
  AnomalyIPBanView,
  CreatePolicyRequest,
  CreatePoolRequest,
  EndpointAccessView,
  GlobalAccessInput,
  GlobalConfigView,
  GlobalTrafficSpec,
  GovernanceAction,
  GovernanceDurability,
  GovernanceEnforcement,
  GovernanceMetric,
  IPAccessView,
  ModelAccessView,
  ModelTrafficSpec,
  PolicyView,
  PoolView,
  QuotaRuleView,
  QuotaWindowSpec,
  ScheduleAccessView,
  ScheduleWindowSpec,
  TrafficView,
  UpdateGlobalConfigRequest,
  UpdatePolicyRequest,
  UpdatePoolRequest,
} from '../governanceApi';

export const MICRO_USD = 1_000_000;
export const BYTES_PER_MB = 1_048_576;
export const MAX_BODY_MB = 512;
export const MAX_HARD_ROLLING_REQUESTS = 10_000;
export const MAX_RULES = 16;
export const MAX_QUEUE_DEPTH_POLICY = 1024;
export const MAX_QUEUE_DEPTH_GLOBAL = 4096;
export const MAX_QUEUE_TIMEOUT_MS = 60_000;

export const HOUR_MS = 3_600_000;
export const DAY_MS = 86_400_000;
export const WEEK_MS = 7 * DAY_MS;
export const MAX_WINDOW_DAYS = 366;

export const VALID_ENDPOINT_PROTOCOLS = [
  'openai_chat',
  'openai_responses',
  'openai_responses_ws',
  'openai_completions',
  'openai_embeddings',
  'openai_images',
  'openai_audio',
  'openai_models',
  'anthropic_messages',
  'gemini_generate',
  'gemini_models',
  'websocket',
  'cpa_special_ungoverned',
] as const;

export const COMMON_TIMEZONES = [
  'Asia/Shanghai',
  'UTC',
  'America/New_York',
  'America/Los_Angeles',
  'Europe/London',
  'Europe/Berlin',
  'Asia/Tokyo',
  'Asia/Singapore',
] as const;

export function detectLocalTimezone(): string {
  try {
    const tz = Intl.DateTimeFormat().resolvedOptions().timeZone;
    if (tz && tz !== 'Local') return tz;
  } catch {
    // Fallback below
  }
  return 'UTC';
}

// --- Window Preset Mapping ---

export type WindowPreset =
  | 'hourly'
  | 'daily_fixed'
  | 'daily_rolling'
  | 'weekly_fixed'
  | 'monthly_fixed'
  | 'lifetime'
  | 'first_use'
  | 'custom_rolling'
  | 'custom_fixed';

export type DurationUnit = 'minutes' | 'hours' | 'days' | 'months';

export interface QuotaRuleDraft {
  clientKey: string;
  id?: string;
  metric: GovernanceMetric;
  enforcement: GovernanceEnforcement;
  durability: GovernanceDurability;
  /** Raw numeric string for user input (requests, tokens, or USD for cost). */
  limitInput: string;
  windowPreset: WindowPreset;
  customAmount: string;
  customUnit: DurationUnit;
  timezone: string;
  anchorAtMs?: number;
  /** Original server window preserved when user does not change window settings. */
  rawWindow?: QuotaWindowSpec;
  rawWindowSignature?: string;
  modelSelector: string;
}

export function windowDraftSignature(
  d: Pick<QuotaRuleDraft, 'windowPreset' | 'customAmount' | 'customUnit' | 'timezone'>
): string {
  return `${d.windowPreset}|${d.customAmount}|${d.customUnit}|${d.timezone}`;
}

export function defaultDailyAnchorMs(nowMs = Date.now()): number {
  const d = new Date(nowMs);
  const utcDayStart = Date.UTC(d.getUTCFullYear(), d.getUTCMonth(), d.getUTCDate());
  return utcDayStart > 0 ? utcDayStart : DAY_MS;
}

/** ISO week boundary: Monday 00:00:00 UTC of the week containing nowMs. */
export function defaultWeeklyAnchorMs(nowMs = Date.now()): number {
  const d = new Date(nowMs);
  const daysSinceMonday = (d.getUTCDay() + 6) % 7;
  const monday = Date.UTC(
    d.getUTCFullYear(),
    d.getUTCMonth(),
    d.getUTCDate() - daysSinceMonday
  );
  return monday > 0 ? monday : DAY_MS;
}

/** Exact 1st of the month 00:00:00 in the target IANA timezone. */
export function defaultMonthlyAnchorMs(tz: string, nowMs = Date.now()): number {
  try {
    const fmt = new Intl.DateTimeFormat('en-US', {
      timeZone: tz,
      year: 'numeric',
      month: '2-digit',
      day: '2-digit',
      hour: '2-digit',
      minute: '2-digit',
      second: '2-digit',
      hourCycle: 'h23',
    });
    const readParts = (ms: number) => {
      const map: Record<string, number> = {};
      for (const p of fmt.formatToParts(new Date(ms))) {
        if (p.type !== 'literal') map[p.type] = Number(p.value);
      }
      return map;
    };
    const nowParts = readParts(nowMs);
    const targetUtc = Date.UTC(nowParts.year, nowParts.month - 1, 1, 0, 0, 0);
    let candidate = targetUtc;
    // Two fixed-point steps resolve timezone offset & DST transitions accurately.
    for (let i = 0; i < 2; i += 1) {
      const p = readParts(candidate);
      const renderedAsUtc = Date.UTC(p.year, p.month - 1, p.day, p.hour, p.minute, p.second);
      const delta = renderedAsUtc - targetUtc;
      if (delta === 0) break;
      candidate -= delta;
    }
    return candidate > 0 ? candidate : defaultDailyAnchorMs(nowMs);
  } catch {
    return defaultDailyAnchorMs(nowMs);
  }
}

let draftCounter = 0;
export function nextClientKey(prefix = 'item'): string {
  draftCounter += 1;
  return `${prefix}-${draftCounter}`;
}

export function normalizeRuleLegalDefaults(
  metric: GovernanceMetric,
  desiredEnforcement: GovernanceEnforcement,
  desiredDurability: GovernanceDurability,
  poolMode: boolean
): {
  enforcement: GovernanceEnforcement;
  action: GovernanceAction;
  durability: GovernanceDurability;
} {
  let enforcement = desiredEnforcement;
  if (poolMode && enforcement === 'observed') {
    enforcement = 'soft';
  }
  if (metric === 'cost') {
    enforcement = 'observed';
  } else if (metric === 'token' && enforcement === 'hard') {
    enforcement = 'soft';
  }

  if (enforcement === 'observed') {
    return { enforcement: 'observed', action: 'notify', durability: 'none' };
  }
  if (enforcement === 'soft') {
    return { enforcement: 'soft', action: 'reject', durability: 'none' };
  }
  const durability: GovernanceDurability =
    desiredDurability === 'crash_durable' ? 'crash_durable' : 'runtime_local';
  return { enforcement: 'hard', action: 'reject', durability };
}

export function formatMicroUsd(microUsd: number): string {
  const usd = microUsd / MICRO_USD;
  if (usd === 0) return '$0';
  if (Math.abs(usd) < 0.01) {
    return `$${usd.toFixed(4).replace(/0+$/, '').replace(/\.$/, '')}`;
  }
  return `$${usd.toLocaleString('en-US', {
    minimumFractionDigits: usd % 1 === 0 ? 0 : 2,
    maximumFractionDigits: 4,
  })}`;
}

export function microUsdToInput(microUsd: number): string {
  const usd = microUsd / MICRO_USD;
  return String(Number(usd.toFixed(6)));
}

export function parseUsdToMicroUsd(raw: string): number | null {
  const trimmed = raw.trim().replace(/^\$/, '');
  if (!trimmed) return null;
  const num = Number(trimmed);
  if (!Number.isFinite(num) || num <= 0) return null;
  const micro = Math.round(num * MICRO_USD);
  if (!Number.isSafeInteger(micro) || micro <= 0) return null;
  return micro;
}

export function formatCompactNumber(value: number, lang: string): string {
  const isZh = resolveGovernanceLang(lang) === 'zh-CN';
  if (isZh) {
    if (value >= 100_000_000) {
      return `${Number((value / 100_000_000).toFixed(2))} 亿`;
    }
    if (value >= 10_000 && value % 1_000 === 0) {
      return `${Number((value / 10_000).toFixed(2))} 万`;
    }
  } else {
    if (value >= 1_000_000_000 && value % 100_000_000 === 0) {
      return `${Number((value / 1_000_000_000).toFixed(2))}B`;
    }
    if (value >= 1_000_000 && value % 100_000 === 0) {
      return `${Number((value / 1_000_000).toFixed(2))}M`;
    }
  }
  return value.toLocaleString('en-US');
}

export function formatMetricValue(metric: GovernanceMetric, value: number, lang: string): string {
  if (metric === 'cost') return formatMicroUsd(value);
  if (metric === 'token') {
    return `${formatCompactNumber(value, lang)} ${governanceText(lang, 'unitTokens')}`;
  }
  return `${formatCompactNumber(value, lang)} ${governanceText(lang, 'unitRequests')}`;
}

export function bytesToMbInput(bytes?: number): string {
  if (!bytes || bytes <= 0) return '';
  const mb = bytes / BYTES_PER_MB;
  if (mb < 0.01) return String(Number(mb.toFixed(6)));
  return String(Number(mb.toFixed(4)));
}

export function parseMbToBytes(raw: string): number | undefined {
  const trimmed = raw.trim();
  if (!trimmed) return undefined;
  const num = Number(trimmed);
  if (!Number.isFinite(num) || num <= 0) return NaN;
  return Math.round(num * BYTES_PER_MB);
}

export function parseOptionalPositiveInt(raw: string): number | undefined {
  const trimmed = raw.trim();
  if (!trimmed) return undefined;
  if (!/^\d+$/.test(trimmed)) return NaN;
  const num = Number(trimmed);
  if (!Number.isSafeInteger(num) || num <= 0) return NaN;
  return num;
}

export function minutesToHHMM(minutes: number): string {
  const clamped = Math.max(0, Math.min(1440, Math.round(minutes)));
  const h = Math.floor(clamped / 60);
  const m = clamped % 60;
  return `${String(h).padStart(2, '0')}:${String(m).padStart(2, '0')}`;
}

export function hhmmToMinutes(value: string, allow2400 = false): number | null {
  const m = /^(\d{2}):(\d{2})$/.exec(value.trim());
  if (!m) return null;
  const hh = Number(m[1]);
  const mm = Number(m[2]);
  if (allow2400 && hh === 24 && mm === 0) return 1440;
  if (hh < 0 || hh > 23 || mm < 0 || mm > 59) return null;
  return hh * 60 + mm;
}

export function formatDurationSeconds(seconds: number, lang: string): string {
  const isZh = resolveGovernanceLang(lang) === 'zh-CN';
  if (seconds >= 3600 && seconds % 3600 === 0) {
    const h = seconds / 3600;
    return isZh ? `${h} 小时` : `${h}h`;
  }
  if (seconds >= 60 && seconds % 60 === 0) {
    const m = seconds / 60;
    return isZh ? `${m} 分钟` : `${m}m`;
  }
  return isZh ? `${seconds} 秒` : `${seconds}s`;
}

export function formatTimestamp(ms: number | undefined, lang: string): string {
  if (!ms || !Number.isFinite(ms)) return '—';
  try {
    return new Intl.DateTimeFormat(resolveGovernanceLang(lang), {
      year: 'numeric',
      month: '2-digit',
      day: '2-digit',
      hour: '2-digit',
      minute: '2-digit',
    }).format(new Date(ms));
  } catch {
    return new Date(ms).toISOString();
  }
}

export function formatWindowShort(window: QuotaWindowSpec, lang: string): string {
  if (window.kind === 'lifetime') return governanceText(lang, 'shortLifetime');
  if (window.kind === 'first_use') {
    if (window.calendarMonths) {
      return governanceText(lang, 'shortFirstUseMonths', { months: window.calendarMonths });
    }
    const days = Math.max(1, Math.round((window.durationMs || DAY_MS) / DAY_MS));
    return governanceText(lang, 'shortFirstUseDays', { days });
  }
  if (window.calendarMonths) {
    if (window.calendarMonths === 1) return governanceText(lang, 'shortMonthly');
    return governanceText(lang, 'shortEveryMonths', { months: window.calendarMonths });
  }
  const ms = window.durationMs || 0;
  if (window.kind === 'fixed') {
    if (ms === DAY_MS) return governanceText(lang, 'shortDaily');
    if (ms === WEEK_MS) return governanceText(lang, 'shortWeekly');
  }
  if (window.kind === 'rolling') {
    if (ms === HOUR_MS) return governanceText(lang, 'shortPerHour');
    if (ms === DAY_MS) return governanceText(lang, 'shortPer24h');
  }
  if (ms >= DAY_MS && ms % DAY_MS === 0) {
    return governanceText(lang, 'shortEveryDays', { days: ms / DAY_MS });
  }
  if (ms >= HOUR_MS && ms % HOUR_MS === 0) {
    return governanceText(lang, 'shortEveryHours', { hours: ms / HOUR_MS });
  }
  return governanceText(lang, 'shortEveryMinutes', {
    minutes: Math.max(1, Math.round(ms / 60_000)),
  });
}

export function quotaRuleToDraft(
  rule: QuotaRuleView,
  fallbackEnforcement: GovernanceEnforcement
): QuotaRuleDraft {
  const enforcement = rule.enforcement ?? fallbackEnforcement;
  const durability = rule.durability ?? (enforcement === 'hard' ? 'runtime_local' : 'none');
  const limitInput =
    rule.metric === 'cost' ? microUsdToInput(rule.limitValue) : String(rule.limitValue);

  let windowPreset: WindowPreset = 'daily_fixed';
  let customAmount = '24';
  let customUnit: DurationUnit = 'hours';
  const timezone = rule.window.timezone || detectLocalTimezone();

  if (rule.window.kind === 'lifetime') {
    windowPreset = 'lifetime';
  } else if (rule.window.kind === 'first_use') {
    windowPreset = 'first_use';
    if (rule.window.calendarMonths) {
      customAmount = String(rule.window.calendarMonths);
      customUnit = 'months';
    } else {
      const ms = rule.window.durationMs || DAY_MS;
      if (ms % DAY_MS === 0) {
        customAmount = String(ms / DAY_MS);
        customUnit = 'days';
      } else if (ms % HOUR_MS === 0) {
        customAmount = String(ms / HOUR_MS);
        customUnit = 'hours';
      } else {
        customAmount = String(Math.max(1, Math.round(ms / 60_000)));
        customUnit = 'minutes';
      }
    }
  } else if (rule.window.kind === 'fixed' && rule.window.calendarMonths === 1) {
    windowPreset = 'monthly_fixed';
  } else if (rule.window.kind === 'fixed' && rule.window.calendarMonths) {
    windowPreset = 'custom_fixed';
    customAmount = String(rule.window.calendarMonths);
    customUnit = 'months';
  } else if (rule.window.kind === 'fixed' && rule.window.durationMs === DAY_MS) {
    windowPreset = 'daily_fixed';
  } else if (rule.window.kind === 'fixed' && rule.window.durationMs === WEEK_MS) {
    windowPreset = 'weekly_fixed';
  } else if (rule.window.kind === 'rolling' && rule.window.durationMs === HOUR_MS) {
    windowPreset = 'hourly';
  } else if (rule.window.kind === 'rolling' && rule.window.durationMs === DAY_MS) {
    windowPreset = 'daily_rolling';
  } else {
    windowPreset = rule.window.kind === 'fixed' ? 'custom_fixed' : 'custom_rolling';
    const ms = rule.window.durationMs || HOUR_MS;
    if (ms % DAY_MS === 0) {
      customAmount = String(ms / DAY_MS);
      customUnit = 'days';
    } else if (ms % HOUR_MS === 0) {
      customAmount = String(ms / HOUR_MS);
      customUnit = 'hours';
    } else {
      customAmount = String(Math.max(1, Math.round(ms / 60_000)));
      customUnit = 'minutes';
    }
  }

  const sig = windowDraftSignature({ windowPreset, customAmount, customUnit, timezone });
  return {
    clientKey: nextClientKey('rule'),
    id: rule.id,
    metric: rule.metric,
    enforcement,
    durability,
    limitInput,
    windowPreset,
    customAmount,
    customUnit,
    timezone,
    anchorAtMs: rule.window.anchorAtMs,
    rawWindow: { ...rule.window },
    rawWindowSignature: sig,
    modelSelector: rule.modelSelector ?? '',
  };
}

export function buildWindowFromDraft(
  draft: QuotaRuleDraft,
  lang: string
): { window?: QuotaWindowSpec; error?: string } {
  // Preserve exact untouched server window (including sub-minute durations and anchorAtMs).
  if (
    draft.rawWindow &&
    draft.rawWindowSignature &&
    windowDraftSignature(draft) === draft.rawWindowSignature
  ) {
    return { window: { ...draft.rawWindow } };
  }

  // Reaching here means either this is a new rule OR the user changed preset/duration/timezone,
  // so always compute a fresh aligned boundary anchor instead of inheriting an unrelated prior one.
  const tz = draft.timezone.trim() || detectLocalTimezone();

  switch (draft.windowPreset) {
    case 'hourly':
      return { window: { kind: 'rolling', durationMs: HOUR_MS } };
    case 'daily_rolling':
      return { window: { kind: 'rolling', durationMs: DAY_MS } };
    case 'daily_fixed':
      return {
        window: {
          kind: 'fixed',
          durationMs: DAY_MS,
          anchorAtMs: defaultDailyAnchorMs(),
        },
      };
    case 'weekly_fixed':
      return {
        window: {
          kind: 'fixed',
          durationMs: WEEK_MS,
          anchorAtMs: defaultWeeklyAnchorMs(),
        },
      };
    case 'monthly_fixed':
      if (!tz || tz === 'Local') {
        return { error: governanceText(lang, 'valTimezoneRequired') };
      }
      return {
        window: {
          kind: 'fixed',
          calendarMonths: 1,
          timezone: tz,
          anchorAtMs: defaultMonthlyAnchorMs(tz),
        },
      };
    case 'lifetime':
      return { window: { kind: 'lifetime' } };
    case 'first_use':
    case 'custom_fixed':
    case 'custom_rolling': {
      const amount = parseOptionalPositiveInt(draft.customAmount);
      if (amount === undefined || Number.isNaN(amount)) {
        return { error: governanceText(lang, 'valDurationPositive') };
      }
      const kind =
        draft.windowPreset === 'first_use'
          ? 'first_use'
          : draft.windowPreset === 'custom_fixed'
            ? 'fixed'
            : 'rolling';
      if (draft.customUnit === 'months' && kind !== 'rolling') {
        if (amount < 1 || amount > 12) {
          return { error: governanceText(lang, 'valMonthsRange') };
        }
        if (!tz || tz === 'Local') {
          return { error: governanceText(lang, 'valTimezoneRequired') };
        }
        return {
          window: {
            kind,
            calendarMonths: amount,
            timezone: tz,
            ...(kind === 'fixed' ? { anchorAtMs: defaultMonthlyAnchorMs(tz) } : {}),
          },
        };
      }
      const multiplier =
        draft.customUnit === 'days'
          ? DAY_MS
          : draft.customUnit === 'hours'
            ? HOUR_MS
            : draft.customUnit === 'months'
              ? 30 * DAY_MS
              : 60_000;
      const durationMs = amount * multiplier;
      if (durationMs > MAX_WINDOW_DAYS * DAY_MS) {
        return { error: governanceText(lang, 'valDurationMax') };
      }
      return {
        window: {
          kind,
          durationMs,
          ...(kind === 'fixed' ? { anchorAtMs: defaultDailyAnchorMs() } : {}),
        },
      };
    }
  }
}

export function buildQuotaRulesFromDrafts(
  drafts: QuotaRuleDraft[],
  lang: string,
  poolMode: boolean
): { rules?: QuotaRuleView[]; errors: Record<string, string> } {
  const errors: Record<string, string> = {};
  const rules: QuotaRuleView[] = [];

  for (const draft of drafts) {
    const legal = normalizeRuleLegalDefaults(
      draft.metric,
      draft.enforcement,
      draft.durability,
      poolMode
    );
    const limitValue =
      draft.metric === 'cost'
        ? parseUsdToMicroUsd(draft.limitInput)
        : parseOptionalPositiveInt(draft.limitInput);

    if (limitValue === null || limitValue === undefined || Number.isNaN(limitValue) || limitValue <= 0) {
      errors[draft.clientKey] = governanceText(lang, 'valLimitPositive');
      continue;
    }

    const builtWindow = buildWindowFromDraft(draft, lang);
    if (!builtWindow.window) {
      errors[draft.clientKey] = builtWindow.error ?? governanceText(lang, 'valDurationPositive');
      continue;
    }

    if (
      legal.enforcement === 'hard' &&
      builtWindow.window.kind === 'rolling' &&
      limitValue > MAX_HARD_ROLLING_REQUESTS
    ) {
      errors[draft.clientKey] = governanceText(lang, 'valHardRollingCap');
      continue;
    }

    const modelSelector = draft.modelSelector.trim();
    rules.push({
      ...(draft.id ? { id: draft.id } : {}),
      metric: draft.metric,
      enforcement: legal.enforcement,
      action: legal.action,
      durability: legal.durability,
      limitValue,
      ...(modelSelector ? { modelSelector } : {}),
      window: builtWindow.window,
    });
  }

  return { rules: Object.keys(errors).length === 0 ? rules : undefined, errors };
}

// --- Plain-Language Summarizers ---

export function summarizeQuotaRule(
  rule: QuotaRuleView,
  lang: string,
  fallbackEnforcement: GovernanceEnforcement = 'observed'
): string {
  const win = formatWindowShort(rule.window, lang);
  const val = formatMetricValue(rule.metric, rule.limitValue, lang);
  const enf = rule.enforcement ?? fallbackEnforcement;
  const enfLabel =
    enf === 'hard'
      ? governanceText(lang, 'enforcementHard')
      : enf === 'soft'
        ? governanceText(lang, 'enforcementSoft')
        : governanceText(lang, 'enforcementObserved');
  const modelPart = rule.modelSelector ? ` (${rule.modelSelector})` : '';
  return `${win} ${val}${modelPart} · ${enfLabel}`;
}

export function summarizeTraffic(traffic: TrafficView | undefined, lang: string): string[] {
  if (!traffic) return [];
  const parts: string[] = [];
  const isZh = resolveGovernanceLang(lang) === 'zh-CN';
  if (traffic.rpm) parts.push(isZh ? `限速 ${traffic.rpm} 次/分` : `${traffic.rpm} RPM`);
  if (traffic.rps) parts.push(isZh ? `${traffic.rps} 次/秒` : `${traffic.rps} RPS`);
  if (traffic.maxConcurrent) {
    parts.push(isZh ? `并发 ≤ ${traffic.maxConcurrent}` : `≤ ${traffic.maxConcurrent} concurrent`);
  }
  if (traffic.maxRequestBodyBytes) {
    const mb = bytesToMbInput(traffic.maxRequestBodyBytes);
    parts.push(isZh ? `请求体 ≤ ${mb} MB` : `Body ≤ ${mb} MB`);
  }
  if (traffic.maxWsConnections) {
    parts.push(`WS ≤ ${traffic.maxWsConnections}`);
  }
  if (traffic.queueMaxDepth && traffic.queueTimeoutMs) {
    parts.push(
      isZh
        ? `排队 ≤ ${traffic.queueMaxDepth} (${traffic.queueTimeoutMs}ms)`
        : `Queue ≤ ${traffic.queueMaxDepth} (${traffic.queueTimeoutMs}ms)`
    );
  }
  if (traffic.modelLimits?.length) {
    parts.push(
      isZh
        ? `${traffic.modelLimits.length} 个模型独立限速`
        : `${traffic.modelLimits.length} model rate limit(s)`
    );
  }
  return parts;
}

export function summarizeModelAccess(access: ModelAccessView | undefined, lang: string): string | null {
  if (!access) return null;
  const isZh = resolveGovernanceLang(lang) === 'zh-CN' || resolveGovernanceLang(lang) === 'zh-TW';
  const count = access.models.length;
  if (access.mode === 'allowlist') {
    if (count === 0) return governanceText(lang, 'summaryEmptyAllowlist');
    return isZh ? `仅允许 ${count} 个模型` : `Allow ${count} model(s)`;
  }
  return isZh ? `禁止 ${count} 个模型` : `Block ${count} model(s)`;
}

export function summarizeIpAccess(access: IPAccessView | undefined, lang: string): string | null {
  if (!access) return null;
  const isZh = resolveGovernanceLang(lang) === 'zh-CN' || resolveGovernanceLang(lang) === 'zh-TW';
  const count = access.cidrs.length;
  if (access.mode === 'allowlist') {
    if (count === 0) return governanceText(lang, 'summaryEmptyAllowlist');
    return isZh ? `仅允许 ${count} 个 IP/网段` : `Allow ${count} IP/CIDR`;
  }
  return isZh ? `禁止 ${count} 个 IP/网段` : `Block ${count} IP/CIDR`;
}

export function summarizeEndpointAccess(
  access: EndpointAccessView | undefined,
  lang: string
): string | null {
  if (!access) return null;
  const isZh = resolveGovernanceLang(lang) === 'zh-CN' || resolveGovernanceLang(lang) === 'zh-TW';
  const count = (access.protocols?.length ?? 0) + (access.endpoints?.length ?? 0);
  const parts: string[] = [];
  if (access.mode === 'allowlist' && count === 0) {
    parts.push(governanceText(lang, 'summaryEmptyAllowlist'));
  } else if (count > 0) {
    parts.push(
      access.mode === 'allowlist'
        ? isZh
          ? `仅允许 ${count} 项接口`
          : `Allow ${count} endpoint rule(s)`
        : isZh
          ? `禁止 ${count} 项接口`
          : `Block ${count} endpoint rule(s)`
    );
  }
  if (access.denyUngovernedSpecialPaths) {
    parts.push(isZh ? '拦截特殊路径' : 'Block special paths');
  }
  return parts.join(' · ') || null;
}

export function summarizeScheduleAccess(
  access: ScheduleAccessView | undefined,
  lang: string
): string | null {
  if (!access || access.windows.length === 0) return null;
  const isZh = resolveGovernanceLang(lang) === 'zh-CN';
  const first = access.windows[0];
  const range = `${minutesToHHMM(first.startMinute)}–${minutesToHHMM(first.endMinute)}`;
  const extra = access.windows.length > 1 ? ` +${access.windows.length - 1}` : '';
  return access.mode === 'allowlist'
    ? isZh
      ? `仅 ${range}${extra} 可用`
      : `Active ${range}${extra}`
    : isZh
      ? `${range}${extra} 禁止`
      : `Blocked ${range}${extra}`;
}

export type PolicyHighlightTone = 'info' | 'success' | 'warning' | 'danger' | 'neutral';

export interface PolicyHighlightItem {
  text: string;
  tone: PolicyHighlightTone;
}

export function summarizePolicyHighlightItems(
  policy: Pick<
    PolicyView,
    'rules' | 'enforcement' | 'traffic' | 'modelAccess' | 'ipAccess' | 'endpointAccess' | 'scheduleAccess'
  >,
  lang: string
): PolicyHighlightItem[] {
  const items: PolicyHighlightItem[] = [];
  for (const rule of policy.rules) {
    const enf = rule.enforcement ?? policy.enforcement;
    const tone: PolicyHighlightTone =
      enf === 'hard' ? 'danger' : enf === 'soft' ? 'info' : 'neutral';
    items.push({ text: summarizeQuotaRule(rule, lang, policy.enforcement), tone });
  }
  for (const part of summarizeTraffic(policy.traffic, lang)) {
    items.push({ text: part, tone: 'success' });
  }
  const model = summarizeModelAccess(policy.modelAccess, lang);
  if (model) {
    items.push({
      text: model,
      tone:
        policy.modelAccess?.mode === 'allowlist' && policy.modelAccess.models.length === 0
          ? 'danger'
          : 'warning',
    });
  }
  const ip = summarizeIpAccess(policy.ipAccess, lang);
  if (ip) {
    items.push({
      text: ip,
      tone:
        policy.ipAccess?.mode === 'allowlist' && policy.ipAccess.cidrs.length === 0
          ? 'danger'
          : 'warning',
    });
  }
  const endpoint = summarizeEndpointAccess(policy.endpointAccess, lang);
  if (endpoint) {
    const isEmptyAllow =
      policy.endpointAccess?.mode === 'allowlist' &&
      (policy.endpointAccess.protocols?.length ?? 0) === 0 &&
      (policy.endpointAccess.endpoints?.length ?? 0) === 0;
    items.push({ text: endpoint, tone: isEmptyAllow ? 'danger' : 'warning' });
  }
  const schedule = summarizeScheduleAccess(policy.scheduleAccess, lang);
  if (schedule) {
    items.push({ text: schedule, tone: 'warning' });
  }
  return items;
}

export function summarizePolicyHighlights(
  policy: Pick<
    PolicyView,
    'rules' | 'enforcement' | 'traffic' | 'modelAccess' | 'ipAccess' | 'endpointAccess' | 'scheduleAccess'
  >,
  lang: string
): string[] {
  return summarizePolicyHighlightItems(policy, lang).map((item) => item.text);
}

export interface PolicyCardRuleRow {
  label: string;
  value: string;
  sub?: string;
  tone: PolicyHighlightTone;
}

function formatQuotaCardLabel(rule: QuotaRuleView, lang: string): string {
  const isZh = resolveGovernanceLang(lang) === 'zh-CN' || resolveGovernanceLang(lang) === 'zh-TW';
  const win = formatWindowShort(rule.window, lang);
  const metricNoun =
    rule.metric === 'cost'
      ? isZh
        ? '费用'
        : 'Cost'
      : rule.metric === 'token'
        ? 'Tokens'
        : isZh
          ? '请求'
          : 'Requests';
  const base = isZh
    ? rule.metric === 'token'
      ? `${win} Tokens`
      : `${win}${metricNoun}`
    : `${win} ${metricNoun}`;
  return rule.modelSelector ? `${base} · ${rule.modelSelector}` : base;
}

function formatEnforcementLabel(enforcement: GovernanceEnforcement, lang: string): string {
  if (enforcement === 'hard') return governanceText(lang, 'enforcementHard');
  if (enforcement === 'soft') return governanceText(lang, 'enforcementSoft');
  return governanceText(lang, 'enforcementObserved');
}

export function summarizePolicyCardRows(
  policy: PolicyView,
  lang: string,
  primaryEnforcementLabel?: string
): PolicyCardRuleRow[] {
  const rows: PolicyCardRuleRow[] = [];
  const isZh = resolveGovernanceLang(lang) === 'zh-CN' || resolveGovernanceLang(lang) === 'zh-TW';

  for (const rule of policy.rules) {
    const enf = rule.enforcement ?? policy.enforcement;
    const enfLabel = formatEnforcementLabel(enf, lang);
    const tone: PolicyHighlightTone =
      enf === 'hard' ? 'danger' : enf === 'soft' ? 'info' : 'neutral';
    rows.push({
      label: formatQuotaCardLabel(rule, lang),
      value: formatMetricValue(rule.metric, rule.limitValue, lang),
      sub: primaryEnforcementLabel && enfLabel === primaryEnforcementLabel ? undefined : enfLabel,
      tone,
    });
  }

  if (policy.traffic) {
    const rateParts: string[] = [];
    if (policy.traffic.rpm) {
      rateParts.push(isZh ? `${policy.traffic.rpm} 次/分` : `${policy.traffic.rpm} RPM`);
    }
    if (policy.traffic.rps) {
      rateParts.push(isZh ? `${policy.traffic.rps} 次/秒` : `${policy.traffic.rps} RPS`);
    }
    if (policy.traffic.maxConcurrent) {
      rateParts.push(
        isZh
          ? `并发 ≤ ${policy.traffic.maxConcurrent}`
          : `≤ ${policy.traffic.maxConcurrent} concurrent`
      );
    }
    if (rateParts.length > 0) {
      rows.push({
        label: governanceText(lang, 'cardRuleTraffic'),
        value: rateParts.join(' · '),
        tone: 'success',
      });
    }
    if (policy.traffic.maxRequestBodyBytes) {
      rows.push({
        label: governanceText(lang, 'cardRuleRequestBody'),
        value: `≤ ${bytesToMbInput(policy.traffic.maxRequestBodyBytes)} MB`,
        tone: 'success',
      });
    }
    if (policy.traffic.maxWsConnections) {
      rows.push({
        label: governanceText(lang, 'cardRuleWsConnections'),
        value: `≤ ${policy.traffic.maxWsConnections}`,
        tone: 'success',
      });
    }
    if (policy.traffic.queueMaxDepth && policy.traffic.queueTimeoutMs) {
      rows.push({
        label: governanceText(lang, 'cardRuleQueue'),
        value: `≤ ${policy.traffic.queueMaxDepth} (${policy.traffic.queueTimeoutMs}ms)`,
        tone: 'success',
      });
    }
    if (policy.traffic.modelLimits?.length) {
      rows.push({
        label: governanceText(lang, 'cardRuleModelLimits'),
        value: isZh
          ? `${policy.traffic.modelLimits.length} 个模型`
          : `${policy.traffic.modelLimits.length} model(s)`,
        tone: 'success',
      });
    }
  }

  const model = summarizeModelAccess(policy.modelAccess, lang);
  if (model) {
    rows.push({
      label: governanceText(lang, 'cardRuleModelAccess'),
      value: model,
      tone:
        policy.modelAccess?.mode === 'allowlist' && policy.modelAccess.models.length === 0
          ? 'danger'
          : 'warning',
    });
  }

  const ip = summarizeIpAccess(policy.ipAccess, lang);
  if (ip) {
    rows.push({
      label: governanceText(lang, 'cardRuleIpAccess'),
      value: ip,
      tone:
        policy.ipAccess?.mode === 'allowlist' && policy.ipAccess.cidrs.length === 0
          ? 'danger'
          : 'warning',
    });
  }

  const endpoint = summarizeEndpointAccess(policy.endpointAccess, lang);
  if (endpoint) {
    const isEmptyAllow =
      policy.endpointAccess?.mode === 'allowlist' &&
      (policy.endpointAccess.protocols?.length ?? 0) === 0 &&
      (policy.endpointAccess.endpoints?.length ?? 0) === 0;
    rows.push({
      label: governanceText(lang, 'cardRuleEndpointAccess'),
      value: endpoint,
      tone: isEmptyAllow ? 'danger' : 'warning',
    });
  }

  const schedule = summarizeScheduleAccess(policy.scheduleAccess, lang);
  if (schedule) {
    rows.push({
      label: governanceText(lang, 'cardRuleScheduleAccess'),
      value: schedule,
      tone: 'warning',
    });
  }

  return rows;
}

export function summarizePoolCardRows(pool: PoolView, lang: string): PolicyCardRuleRow[] {
  return pool.rules.map((rule) => {
    const enf = rule.enforcement ?? 'soft';
    const tone: PolicyHighlightTone =
      enf === 'hard' ? 'danger' : enf === 'observed' ? 'neutral' : 'info';
    return {
      label: formatQuotaCardLabel(rule, lang),
      value: formatMetricValue(rule.metric, rule.limitValue, lang),
      sub: formatEnforcementLabel(enf, lang),
      tone,
    };
  });
}


export function summarizePolicyEnforcementMode(policy: PolicyView, lang: string): {
  label: string;
  tone: 'info' | 'warning' | 'danger' | 'neutral';
} {
  const enforcements = new Set<GovernanceEnforcement>(
    policy.rules.map((r) => r.enforcement ?? policy.enforcement)
  );
  const hasBoundaryBlock = Boolean(
    policy.traffic || policy.modelAccess || policy.ipAccess || policy.endpointAccess || policy.scheduleAccess
  );
  if (enforcements.has('hard')) {
    return { label: governanceText(lang, 'enforcementHard'), tone: 'danger' };
  }
  if (enforcements.has('soft') || hasBoundaryBlock) {
    return { label: governanceText(lang, 'enforcementSoft'), tone: 'warning' };
  }
  if (enforcements.has('observed') || policy.enforcement === 'observed') {
    return { label: governanceText(lang, 'enforcementObserved'), tone: 'info' };
  }
  return { label: governanceText(lang, 'enforcementObserved'), tone: 'neutral' };
}

export function summarizeAnomalyBan(ban: AnomalyIPBanView | undefined, lang: string): string {
  if (!ban || !ban.enabled) return governanceText(lang, 'anomalyBanDisabledNote');
  return governanceText(lang, 'anomalyBanPreview', {
    window: formatDurationSeconds(ban.windowSeconds, lang),
    threshold: ban.failureThreshold,
    duration: formatDurationSeconds(ban.banDurationSeconds, lang),
  });
}

// --- Policy Draft State & Serialization ---

export interface ModelTrafficDraft {
  clientKey: string;
  ruleId?: string;
  model: string;
  rpm: string;
  burst: string;
  rps: string;
  rpsBurst: string;
  maxConcurrent: string;
}

export interface TrafficDraft {
  enabled: boolean;
  rpm: string;
  burst: string;
  rps: string;
  rpsBurst: string;
  maxConcurrent: string;
  maxWsConnections: string;
  maxBodyMb: string;
  /** Exact server byte limit preserved when maxBodyMb input is untouched. */
  rawMaxBodyBytes?: number;
  maxBodyMbBaseline?: string;
  queueMaxDepth: string;
  queueTimeoutMs: string;
  rpmRuleId?: string;
  rpsRuleId?: string;
  concurrencyRuleId?: string;
  wsConnectionsRuleId?: string;
  bodySizeRuleId?: string;
  modelLimits: ModelTrafficDraft[];
}

export interface ModelAccessDraft {
  enabled: boolean;
  ruleId?: string;
  mode: 'allowlist' | 'denylist';
  models: string[];
  denyReservedPrefixes: boolean;
}

export interface IpAccessDraft {
  enabled: boolean;
  ruleId?: string;
  mode: 'allowlist' | 'denylist';
  rawText: string;
}

export interface EndpointAccessDraft {
  enabled: boolean;
  ruleId?: string;
  mode: 'allowlist' | 'denylist';
  protocols: string[];
  rawPaths: string;
  denyUngovernedSpecialPaths: boolean;
}

export interface ScheduleWindowDraft {
  clientKey: string;
  days: number[];
  startTime: string;
  endTime: string;
}

export interface ScheduleAccessDraft {
  enabled: boolean;
  ruleId?: string;
  mode: 'allowlist' | 'denylist';
  timezone: string;
  windows: ScheduleWindowDraft[];
}

export interface PolicyEditorDraft {
  name: string;
  rules: QuotaRuleDraft[];
  traffic: TrafficDraft;
  modelAccess: ModelAccessDraft;
  ipAccess: IpAccessDraft;
  endpointAccess: EndpointAccessDraft;
  scheduleAccess: ScheduleAccessDraft;
}

export function createEmptyTrafficDraft(): TrafficDraft {
  return {
    enabled: false,
    rpm: '',
    burst: '',
    rps: '',
    rpsBurst: '',
    maxConcurrent: '',
    maxWsConnections: '',
    maxBodyMb: '',
    queueMaxDepth: '',
    queueTimeoutMs: '',
    modelLimits: [],
  };
}

export function createEmptyModelAccessDraft(): ModelAccessDraft {
  return {
    enabled: false,
    mode: 'allowlist',
    models: [],
    denyReservedPrefixes: false,
  };
}

export function createEmptyIpAccessDraft(): IpAccessDraft {
  return {
    enabled: false,
    mode: 'allowlist',
    rawText: '',
  };
}

export function createEmptyEndpointAccessDraft(): EndpointAccessDraft {
  return {
    enabled: false,
    mode: 'allowlist',
    protocols: [],
    rawPaths: '',
    denyUngovernedSpecialPaths: false,
  };
}

export function createEmptyScheduleAccessDraft(): ScheduleAccessDraft {
  return {
    enabled: false,
    mode: 'allowlist',
    timezone: detectLocalTimezone(),
    windows: [
      {
        clientKey: nextClientKey('win'),
        days: [1, 2, 3, 4, 5],
        startTime: '09:00',
        endTime: '18:00',
      },
    ],
  };
}

export function createEmptyPolicyDraft(): PolicyEditorDraft {
  return {
    name: '',
    rules: [],
    traffic: createEmptyTrafficDraft(),
    modelAccess: createEmptyModelAccessDraft(),
    ipAccess: createEmptyIpAccessDraft(),
    endpointAccess: createEmptyEndpointAccessDraft(),
    scheduleAccess: createEmptyScheduleAccessDraft(),
  };
}

export function policyToEditorDraft(policy: PolicyView, stripIds = false): PolicyEditorDraft {
  const traffic = policy.traffic;
  const hasTraffic = Boolean(
    traffic &&
      (traffic.rpm ||
        traffic.burst ||
        traffic.rps ||
        traffic.rpsBurst ||
        traffic.maxConcurrent ||
        traffic.maxWsConnections ||
        traffic.maxRequestBodyBytes ||
        traffic.queueMaxDepth ||
        traffic.queueTimeoutMs ||
        traffic.modelLimits?.length)
  );

  return {
    name: policy.name,
    rules: policy.rules.map((r) => {
      const d = quotaRuleToDraft(r, policy.enforcement);
      if (stripIds) delete d.id;
      return d;
    }),
    traffic: hasTraffic && traffic
      ? {
          enabled: true,
          rpm: traffic.rpm ? String(traffic.rpm) : '',
          burst: traffic.burst ? String(traffic.burst) : '',
          rps: traffic.rps ? String(traffic.rps) : '',
          rpsBurst: traffic.rpsBurst ? String(traffic.rpsBurst) : '',
          maxConcurrent: traffic.maxConcurrent ? String(traffic.maxConcurrent) : '',
          maxWsConnections: traffic.maxWsConnections ? String(traffic.maxWsConnections) : '',
          maxBodyMb: bytesToMbInput(traffic.maxRequestBodyBytes),
          rawMaxBodyBytes: traffic.maxRequestBodyBytes,
          maxBodyMbBaseline: bytesToMbInput(traffic.maxRequestBodyBytes),
          queueMaxDepth: traffic.queueMaxDepth ? String(traffic.queueMaxDepth) : '',
          queueTimeoutMs: traffic.queueTimeoutMs ? String(traffic.queueTimeoutMs) : '',
          rpmRuleId: stripIds ? undefined : traffic.rpmRuleId,
          rpsRuleId: stripIds ? undefined : traffic.rpsRuleId,
          concurrencyRuleId: stripIds ? undefined : traffic.concurrencyRuleId,
          wsConnectionsRuleId: stripIds ? undefined : traffic.wsConnectionsRuleId,
          bodySizeRuleId: stripIds ? undefined : traffic.bodySizeRuleId,
          modelLimits: (traffic.modelLimits ?? []).map((ml) => ({
            clientKey: nextClientKey('ml'),
            ruleId: stripIds ? undefined : ml.ruleId,
            model: ml.model,
            rpm: ml.rpm ? String(ml.rpm) : '',
            burst: ml.burst ? String(ml.burst) : '',
            rps: ml.rps ? String(ml.rps) : '',
            rpsBurst: ml.rpsBurst ? String(ml.rpsBurst) : '',
            maxConcurrent: ml.maxConcurrent ? String(ml.maxConcurrent) : '',
          })),
        }
      : createEmptyTrafficDraft(),
    modelAccess: policy.modelAccess
      ? {
          enabled: true,
          ruleId: stripIds ? undefined : policy.modelAccess.ruleId,
          mode: policy.modelAccess.mode,
          models: [...policy.modelAccess.models],
          denyReservedPrefixes: policy.modelAccess.denyReservedPrefixes,
        }
      : createEmptyModelAccessDraft(),
    ipAccess: policy.ipAccess
      ? {
          enabled: true,
          ruleId: stripIds ? undefined : policy.ipAccess.ruleId,
          mode: policy.ipAccess.mode,
          rawText: policy.ipAccess.cidrs.join('\n'),
        }
      : createEmptyIpAccessDraft(),
    endpointAccess: policy.endpointAccess
      ? {
          enabled: true,
          ruleId: stripIds ? undefined : policy.endpointAccess.ruleId,
          mode: policy.endpointAccess.mode,
          protocols: [...(policy.endpointAccess.protocols ?? [])],
          rawPaths: (policy.endpointAccess.endpoints ?? []).join('\n'),
          denyUngovernedSpecialPaths: Boolean(policy.endpointAccess.denyUngovernedSpecialPaths),
        }
      : createEmptyEndpointAccessDraft(),
    scheduleAccess: policy.scheduleAccess
      ? {
          enabled: true,
          ruleId: stripIds ? undefined : policy.scheduleAccess.ruleId,
          mode: policy.scheduleAccess.mode,
          timezone: policy.scheduleAccess.timezone,
          windows: policy.scheduleAccess.windows.map((w) => ({
            clientKey: nextClientKey('win'),
            days: [...w.days],
            startTime: minutesToHHMM(w.startMinute),
            endTime: minutesToHHMM(w.endMinute),
          })),
        }
      : createEmptyScheduleAccessDraft(),
  };
}

export function splitListInput(raw: string, caseSensitive = false): string[] {
  const seen = new Set<string>();
  const out: string[] = [];
  for (const token of raw.split(/[\n,]+/)) {
    const trimmed = token.trim();
    if (!trimmed) continue;
    const key = caseSensitive ? trimmed : trimmed.toLowerCase();
    if (seen.has(key)) continue;
    seen.add(key);
    out.push(trimmed);
  }
  return out;
}

/** Newline-only case-sensitive list parser (preserves commas in endpoint paths per policy.go:620-661). */
export function splitLinesCaseSensitive(raw: string): string[] {
  const seen = new Set<string>();
  const out: string[] = [];
  for (const line of raw.split(/\r?\n/)) {
    const trimmed = line.trim();
    if (!trimmed || seen.has(trimmed)) continue;
    seen.add(trimmed);
    out.push(trimmed);
  }
  return out;
}

export function validateEndpointPath(ep: string): boolean {
  if (!ep.startsWith('/') || ep.includes('?') || ep.includes('#') || ep.includes('\\') || ep.includes('//')) {
    return false;
  }
  if (ep.length > 256) return false;
  if (ep.length > 1 && ep.endsWith('/')) return false;
  if (ep.includes('*')) {
    if (!ep.endsWith('/*') || ep.indexOf('*') !== ep.length - 1) return false;
    const base = ep.slice(0, -2);
    if (!base) return false;
  }
  const segments = ep.slice(1).split('/');
  return !segments.some((s) => s === '.' || s === '..');
}

export function buildAccessFromDrafts(
  drafts: {
    modelAccess?: ModelAccessDraft;
    ipAccess: IpAccessDraft;
    endpointAccess: EndpointAccessDraft;
    scheduleAccess: ScheduleAccessDraft;
  },
  lang: string
): {
  modelAccess?: ModelAccessView;
  ipAccess?: IPAccessView;
  endpointAccess?: EndpointAccessView;
  scheduleAccess?: ScheduleAccessView;
  errors: Record<string, string>;
} {
  const errors: Record<string, string> = {};
  let modelAccess: ModelAccessView | undefined;
  let ipAccess: IPAccessView | undefined;
  let endpointAccess: EndpointAccessView | undefined;
  let scheduleAccess: ScheduleAccessView | undefined;

  if (drafts.modelAccess?.enabled) {
    const models = drafts.modelAccess.models.map((m) => m.trim()).filter(Boolean);
    if (drafts.modelAccess.mode === 'allowlist' && models.length === 0) {
      errors.modelAccess = governanceText(lang, 'valAllowlistNeedEntry');
    } else if (
      drafts.modelAccess.mode === 'denylist' &&
      models.length === 0 &&
      !drafts.modelAccess.denyReservedPrefixes
    ) {
      errors.modelAccess = governanceText(lang, 'valDenylistNeedEntry');
    } else {
      modelAccess = {
        ...(drafts.modelAccess.ruleId ? { ruleId: drafts.modelAccess.ruleId } : {}),
        mode: drafts.modelAccess.mode,
        models,
        denyReservedPrefixes: drafts.modelAccess.denyReservedPrefixes,
      };
    }
  }

  if (drafts.ipAccess.enabled) {
    const cidrs = splitListInput(drafts.ipAccess.rawText);
    if (drafts.ipAccess.mode === 'allowlist' && cidrs.length === 0) {
      errors.ipAccess = governanceText(lang, 'valAllowlistNeedEntry');
    } else if (drafts.ipAccess.mode === 'denylist' && cidrs.length === 0) {
      errors.ipAccess = governanceText(lang, 'valDenylistNeedEntry');
    } else {
      ipAccess = {
        ...(drafts.ipAccess.ruleId ? { ruleId: drafts.ipAccess.ruleId } : {}),
        mode: drafts.ipAccess.mode,
        cidrs,
      };
    }
  }

  if (drafts.endpointAccess.enabled) {
    // Endpoint paths are case-sensitive and may contain commas in resourcepolicy/policy.go:620-700.
    const endpoints = splitLinesCaseSensitive(drafts.endpointAccess.rawPaths);
    const badPath = endpoints.find((ep) => !validateEndpointPath(ep));
    if (badPath) {
      errors.endpointAccess = governanceText(lang, 'valInvalidEndpointPath', { path: badPath });
    } else if (
      drafts.endpointAccess.mode === 'allowlist' &&
      drafts.endpointAccess.protocols.length === 0 &&
      endpoints.length === 0
    ) {
      errors.endpointAccess = governanceText(lang, 'valAllowlistNeedEntry');
    } else if (
      drafts.endpointAccess.mode === 'denylist' &&
      drafts.endpointAccess.protocols.length === 0 &&
      endpoints.length === 0 &&
      !drafts.endpointAccess.denyUngovernedSpecialPaths
    ) {
      errors.endpointAccess = governanceText(lang, 'valDenylistNeedEntry');
    } else {
      endpointAccess = {
        ...(drafts.endpointAccess.ruleId ? { ruleId: drafts.endpointAccess.ruleId } : {}),
        mode: drafts.endpointAccess.mode,
        ...(drafts.endpointAccess.protocols.length > 0
          ? { protocols: drafts.endpointAccess.protocols }
          : {}),
        ...(endpoints.length > 0 ? { endpoints } : {}),
        ...(drafts.endpointAccess.denyUngovernedSpecialPaths
          ? { denyUngovernedSpecialPaths: true }
          : {}),
      };
    }
  }

  if (drafts.scheduleAccess.enabled) {
    const tz = drafts.scheduleAccess.timezone.trim();
    if (!tz || tz === 'Local') {
      errors.scheduleAccess = governanceText(lang, 'valTimezoneRequired');
    } else {
      const windows: ScheduleWindowSpec[] = [];
      let valid = drafts.scheduleAccess.windows.length > 0;
      for (const w of drafts.scheduleAccess.windows) {
        const days = [...new Set(w.days)].sort((a, b) => a - b);
        const start = hhmmToMinutes(w.startTime, false);
        const end = hhmmToMinutes(w.endTime, true);
        if (days.length === 0 || start === null || end === null || end < 1 || start === end) {
          valid = false;
          break;
        }
        windows.push({ days, startMinute: start, endMinute: end });
      }
      if (!valid) {
        errors.scheduleAccess = governanceText(lang, 'valScheduleNeedWindow');
      } else {
        scheduleAccess = {
          ...(drafts.scheduleAccess.ruleId ? { ruleId: drafts.scheduleAccess.ruleId } : {}),
          mode: drafts.scheduleAccess.mode,
          timezone: tz,
          windows,
        };
      }
    }
  }

  return { modelAccess, ipAccess, endpointAccess, scheduleAccess, errors };
}

export function buildTrafficFromDraft(
  draft: TrafficDraft,
  lang: string
): { traffic?: TrafficView; error?: string } {
  if (!draft.enabled) return {};

  const rpm = parseOptionalPositiveInt(draft.rpm);
  const burst = parseOptionalPositiveInt(draft.burst);
  const rps = parseOptionalPositiveInt(draft.rps);
  const rpsBurst = parseOptionalPositiveInt(draft.rpsBurst);
  const maxConcurrent = parseOptionalPositiveInt(draft.maxConcurrent);
  const maxWsConnections = parseOptionalPositiveInt(draft.maxWsConnections);
  const maxRequestBodyBytes =
    draft.rawMaxBodyBytes &&
    draft.maxBodyMbBaseline !== undefined &&
    draft.maxBodyMb === draft.maxBodyMbBaseline
      ? draft.rawMaxBodyBytes
      : parseMbToBytes(draft.maxBodyMb);
  const queueMaxDepth = parseOptionalPositiveInt(draft.queueMaxDepth);
  const queueTimeoutMs = parseOptionalPositiveInt(draft.queueTimeoutMs);

  const numericChecks = [
    rpm,
    burst,
    rps,
    rpsBurst,
    maxConcurrent,
    maxWsConnections,
    maxRequestBodyBytes,
    queueMaxDepth,
    queueTimeoutMs,
  ];
  if (numericChecks.some((v) => typeof v === 'number' && Number.isNaN(v))) {
    return { error: governanceText(lang, 'valLimitPositive') };
  }
  if (burst && !rpm) return { error: governanceText(lang, 'valBurstNeedsRpm') };
  if (rpsBurst && !rps) return { error: governanceText(lang, 'valRpsBurstNeedsRps') };
  if (maxRequestBodyBytes && maxRequestBodyBytes > MAX_BODY_MB * BYTES_PER_MB) {
    return { error: governanceText(lang, 'valBodyMaxMb') };
  }
  if (Boolean(queueMaxDepth) !== Boolean(queueTimeoutMs)) {
    return { error: governanceText(lang, 'valQueuePair') };
  }
  if (queueMaxDepth && queueMaxDepth > MAX_QUEUE_DEPTH_POLICY) {
    return { error: governanceText(lang, 'valQueueDepthMax', { max: MAX_QUEUE_DEPTH_POLICY }) };
  }
  if (queueTimeoutMs && queueTimeoutMs > MAX_QUEUE_TIMEOUT_MS) {
    return { error: governanceText(lang, 'valQueueTimeoutMax') };
  }

  const modelLimits: ModelTrafficSpec[] = [];
  for (const ml of draft.modelLimits) {
    const model = ml.model.trim();
    const mRpm = parseOptionalPositiveInt(ml.rpm);
    const mBurst = parseOptionalPositiveInt(ml.burst);
    const mRps = parseOptionalPositiveInt(ml.rps);
    const mRpsBurst = parseOptionalPositiveInt(ml.rpsBurst);
    const mConc = parseOptionalPositiveInt(ml.maxConcurrent);
    if (
      !model ||
      [mRpm, mBurst, mRps, mRpsBurst, mConc].some((v) => typeof v === 'number' && Number.isNaN(v)) ||
      (!mRpm && !mRps && !mConc)
    ) {
      return { error: governanceText(lang, 'valModelTrafficNeedOne') };
    }
    if (mBurst && !mRpm) return { error: governanceText(lang, 'valBurstNeedsRpm') };
    if (mRpsBurst && !mRps) return { error: governanceText(lang, 'valRpsBurstNeedsRps') };
    modelLimits.push({
      ...(ml.ruleId ? { ruleId: ml.ruleId } : {}),
      model,
      ...(mRpm ? { rpm: mRpm } : {}),
      ...(mBurst ? { burst: mBurst } : {}),
      ...(mRps ? { rps: mRps } : {}),
      ...(mRpsBurst ? { rpsBurst: mRpsBurst } : {}),
      ...(mConc ? { maxConcurrent: mConc } : {}),
    });
  }

  if (queueMaxDepth && !maxConcurrent && !modelLimits.some((m) => m.maxConcurrent)) {
    return { error: governanceText(lang, 'valQueueNeedsConcurrency') };
  }

  const hasAny = Boolean(
    rpm ||
      rps ||
      maxConcurrent ||
      maxWsConnections ||
      maxRequestBodyBytes ||
      queueMaxDepth ||
      modelLimits.length > 0
  );
  if (!hasAny) return {};

  return {
    traffic: {
      ...(rpm ? { rpm, ...(draft.rpmRuleId ? { rpmRuleId: draft.rpmRuleId } : {}) } : {}),
      ...(burst ? { burst } : {}),
      ...(rps ? { rps, ...(draft.rpsRuleId ? { rpsRuleId: draft.rpsRuleId } : {}) } : {}),
      ...(rpsBurst ? { rpsBurst } : {}),
      ...(maxConcurrent
        ? {
            maxConcurrent,
            ...(draft.concurrencyRuleId ? { concurrencyRuleId: draft.concurrencyRuleId } : {}),
          }
        : {}),
      ...(maxWsConnections
        ? {
            maxWsConnections,
            ...(draft.wsConnectionsRuleId ? { wsConnectionsRuleId: draft.wsConnectionsRuleId } : {}),
          }
        : {}),
      ...(maxRequestBodyBytes
        ? {
            maxRequestBodyBytes,
            ...(draft.bodySizeRuleId ? { bodySizeRuleId: draft.bodySizeRuleId } : {}),
          }
        : {}),
      ...(queueMaxDepth ? { queueMaxDepth } : {}),
      ...(queueTimeoutMs ? { queueTimeoutMs } : {}),
      ...(modelLimits.length > 0 ? { modelLimits } : {}),
    },
  };
}

export function buildPolicyPayload(
  draft: PolicyEditorDraft,
  lang: string,
  expectedRevision?: number
): {
  createRequest?: CreatePolicyRequest;
  updateRequest?: UpdatePolicyRequest;
  errors: Record<string, string>;
} {
  const errors: Record<string, string> = {};
  const name = draft.name.trim();
  if (!name) {
    errors.name = governanceText(lang, 'valNameRequired');
  } else if (name.length > 128) {
    errors.name = governanceText(lang, 'valNameTooLong');
  }

  const { rules, errors: ruleErrors } = buildQuotaRulesFromDrafts(draft.rules, lang, false);
  Object.assign(errors, ruleErrors);

  const builtTraffic = buildTrafficFromDraft(draft.traffic, lang);
  if (builtTraffic.error) errors.traffic = builtTraffic.error;

  const builtAccess = buildAccessFromDrafts(
    {
      modelAccess: draft.modelAccess,
      ipAccess: draft.ipAccess,
      endpointAccess: draft.endpointAccess,
      scheduleAccess: draft.scheduleAccess,
    },
    lang
  );
  Object.assign(errors, builtAccess.errors);

  if (Object.keys(errors).length > 0 || !rules) {
    return { errors };
  }

  // Backend resourcepolicy/policy.go:799-802 requires top-level policy defaults
  // to stay observed/notify while each individual rule carries its own mode.
  const base: CreatePolicyRequest = {
    name,
    enforcement: 'observed',
    action: 'notify',
    rules,
    ...(builtTraffic.traffic ? { traffic: builtTraffic.traffic } : {}),
    ...(builtAccess.modelAccess ? { modelAccess: builtAccess.modelAccess } : {}),
    ...(builtAccess.ipAccess ? { ipAccess: builtAccess.ipAccess } : {}),
    ...(builtAccess.endpointAccess ? { endpointAccess: builtAccess.endpointAccess } : {}),
    ...(builtAccess.scheduleAccess ? { scheduleAccess: builtAccess.scheduleAccess } : {}),
  };

  if (expectedRevision !== undefined) {
    return {
      updateRequest: { ...base, expectedRevision },
      errors,
    };
  }
  return { createRequest: base, errors };
}

// --- Pool Draft State & Serialization ---

export interface PoolEditorDraft {
  name: string;
  rules: QuotaRuleDraft[];
}

export function createEmptyPoolDraft(): PoolEditorDraft {
  return {
    name: '',
    rules: [
      {
        clientKey: nextClientKey('rule'),
        metric: 'token',
        enforcement: 'soft',
        durability: 'none',
        limitInput: '20000000',
        windowPreset: 'monthly_fixed',
        customAmount: '1',
        customUnit: 'months',
        timezone: detectLocalTimezone(),
        modelSelector: '',
      },
    ],
  };
}

export function poolToEditorDraft(pool: PoolView): PoolEditorDraft {
  return {
    name: pool.name,
    rules: pool.rules.map((r) => quotaRuleToDraft(r, 'soft')),
  };
}

export function buildPoolPayload(
  draft: PoolEditorDraft,
  lang: string,
  expectedRevision?: number
): {
  createRequest?: CreatePoolRequest;
  updateRequest?: UpdatePoolRequest;
  errors: Record<string, string>;
} {
  const errors: Record<string, string> = {};
  const name = draft.name.trim();
  if (!name) {
    errors.name = governanceText(lang, 'valNameRequired');
  } else if (name.length > 128) {
    errors.name = governanceText(lang, 'valNameTooLong');
  }
  if (draft.rules.length === 0) {
    errors.rules = governanceText(lang, 'valPoolRuleRequired');
  }
  const { rules, errors: ruleErrors } = buildQuotaRulesFromDrafts(draft.rules, lang, true);
  Object.assign(errors, ruleErrors);

  if (Object.keys(errors).length > 0 || !rules || rules.length === 0) {
    return { errors };
  }

  if (expectedRevision !== undefined) {
    return {
      updateRequest: { expectedRevision, name, rules },
      errors,
    };
  }
  return { createRequest: { name, rules }, errors };
}

// --- Global Config Draft & Serialization ---

export interface GlobalConfigDraft {
  globalRpm: string;
  globalBurst: string;
  globalRps: string;
  globalRpsBurst: string;
  maxConcurrentRequests: string;
  maxRequestBodyMb: string;
  rawMaxBodyBytes?: number;
  maxBodyMbBaseline?: string;
  maxWsConnections: string;
  ipRpm: string;
  ipBurst: string;
  ipRps: string;
  ipRpsBurst: string;
  ipMaxConcurrent: string;
  invalidKeyRpm: string;
  invalidKeyBurst: string;
  queueMaxDepth: string;
  queueTimeoutMs: string;
  anomalyEnabled: boolean;
  /** Retain persisted anomaly ban config even when disabled so unrelated saves never retire its ruleId. */
  hadPersistedAnomalyBan: boolean;
  anomalyRuleId?: string;
  anomalyThreshold: string;
  anomalyWindowSeconds: string;
  anomalyBanDurationSeconds: string;
  anomalyMaxTrackedIps: string;
  anomalyExemptCidrsRaw: string;
  ipAccess: IpAccessDraft;
  endpointAccess: EndpointAccessDraft;
  scheduleAccess: ScheduleAccessDraft;
}

export function globalConfigToDraft(cfg: GlobalConfigView): GlobalConfigDraft {
  const gt = cfg.globalTraffic;
  const ga = cfg.globalAccess;
  const ban = ga?.anomalyIpBan;
  const bodyMb = bytesToMbInput(gt?.maxRequestBodyBytes);
  return {
    globalRpm: gt?.globalRpm ? String(gt.globalRpm) : '',
    globalBurst: gt?.globalBurst ? String(gt.globalBurst) : '',
    globalRps: gt?.globalRps ? String(gt.globalRps) : '',
    globalRpsBurst: gt?.globalRpsBurst ? String(gt.globalRpsBurst) : '',
    maxConcurrentRequests: gt?.maxConcurrentRequests ? String(gt.maxConcurrentRequests) : '',
    maxRequestBodyMb: bodyMb,
    rawMaxBodyBytes: gt?.maxRequestBodyBytes,
    maxBodyMbBaseline: bodyMb,
    maxWsConnections: gt?.maxWsConnections ? String(gt.maxWsConnections) : '',
    ipRpm: gt?.ipRpm ? String(gt.ipRpm) : '',
    ipBurst: gt?.ipBurst ? String(gt.ipBurst) : '',
    ipRps: gt?.ipRps ? String(gt.ipRps) : '',
    ipRpsBurst: gt?.ipRpsBurst ? String(gt.ipRpsBurst) : '',
    ipMaxConcurrent: gt?.ipMaxConcurrent ? String(gt.ipMaxConcurrent) : '',
    invalidKeyRpm: gt?.invalidKeyRpm ? String(gt.invalidKeyRpm) : '',
    invalidKeyBurst: gt?.invalidKeyBurst ? String(gt.invalidKeyBurst) : '',
    queueMaxDepth: gt?.queueMaxDepth ? String(gt.queueMaxDepth) : '',
    queueTimeoutMs: gt?.queueTimeoutMs ? String(gt.queueTimeoutMs) : '',
    anomalyEnabled: Boolean(ban?.enabled),
    hadPersistedAnomalyBan: Boolean(ban),
    anomalyRuleId: ban?.ruleId,
    anomalyThreshold: ban?.failureThreshold ? String(ban.failureThreshold) : '20',
    anomalyWindowSeconds: ban?.windowSeconds ? String(ban.windowSeconds) : '60',
    anomalyBanDurationSeconds: ban?.banDurationSeconds ? String(ban.banDurationSeconds) : '600',
    anomalyMaxTrackedIps: ban?.maxTrackedIps ? String(ban.maxTrackedIps) : '',
    anomalyExemptCidrsRaw: (ban?.exemptCidrs ?? []).join('\n'),
    ipAccess: ga?.ipAccess
      ? {
          enabled: true,
          ruleId: ga.ipAccess.ruleId,
          mode: ga.ipAccess.mode,
          rawText: ga.ipAccess.cidrs.join('\n'),
        }
      : createEmptyIpAccessDraft(),
    endpointAccess: ga?.endpointAccess
      ? {
          enabled: true,
          ruleId: ga.endpointAccess.ruleId,
          mode: ga.endpointAccess.mode,
          protocols: [...(ga.endpointAccess.protocols ?? [])],
          rawPaths: (ga.endpointAccess.endpoints ?? []).join('\n'),
          denyUngovernedSpecialPaths: Boolean(ga.endpointAccess.denyUngovernedSpecialPaths),
        }
      : createEmptyEndpointAccessDraft(),
    scheduleAccess: ga?.scheduleAccess
      ? {
          enabled: true,
          ruleId: ga.scheduleAccess.ruleId,
          mode: ga.scheduleAccess.mode,
          timezone: ga.scheduleAccess.timezone,
          windows: ga.scheduleAccess.windows.map((w) => ({
            clientKey: nextClientKey('gwin'),
            days: [...w.days],
            startTime: minutesToHHMM(w.startMinute),
            endTime: minutesToHHMM(w.endMinute),
          })),
        }
      : createEmptyScheduleAccessDraft(),
  };
}

export function buildGlobalConfigPayload(
  draft: GlobalConfigDraft,
  expectedRevision: number,
  lang: string
): { request?: UpdateGlobalConfigRequest; errors: Record<string, string> } {
  const errors: Record<string, string> = {};

  const globalRpm = parseOptionalPositiveInt(draft.globalRpm);
  const globalBurst = parseOptionalPositiveInt(draft.globalBurst);
  const globalRps = parseOptionalPositiveInt(draft.globalRps);
  const globalRpsBurst = parseOptionalPositiveInt(draft.globalRpsBurst);
  const maxConcurrentRequests = parseOptionalPositiveInt(draft.maxConcurrentRequests);
  const maxRequestBodyBytes =
    draft.rawMaxBodyBytes &&
    draft.maxBodyMbBaseline !== undefined &&
    draft.maxRequestBodyMb === draft.maxBodyMbBaseline
      ? draft.rawMaxBodyBytes
      : parseMbToBytes(draft.maxRequestBodyMb);
  const maxWsConnections = parseOptionalPositiveInt(draft.maxWsConnections);
  const ipRpm = parseOptionalPositiveInt(draft.ipRpm);
  const ipBurst = parseOptionalPositiveInt(draft.ipBurst);
  const ipRps = parseOptionalPositiveInt(draft.ipRps);
  const ipRpsBurst = parseOptionalPositiveInt(draft.ipRpsBurst);
  const ipMaxConcurrent = parseOptionalPositiveInt(draft.ipMaxConcurrent);
  const invalidKeyRpm = parseOptionalPositiveInt(draft.invalidKeyRpm);
  const invalidKeyBurst = parseOptionalPositiveInt(draft.invalidKeyBurst);
  const queueMaxDepth = parseOptionalPositiveInt(draft.queueMaxDepth);
  const queueTimeoutMs = parseOptionalPositiveInt(draft.queueTimeoutMs);

  const allNums = [
    globalRpm,
    globalBurst,
    globalRps,
    globalRpsBurst,
    maxConcurrentRequests,
    maxRequestBodyBytes,
    maxWsConnections,
    ipRpm,
    ipBurst,
    ipRps,
    ipRpsBurst,
    ipMaxConcurrent,
    invalidKeyRpm,
    invalidKeyBurst,
    queueMaxDepth,
    queueTimeoutMs,
  ];
  if (allNums.some((v) => typeof v === 'number' && Number.isNaN(v))) {
    errors.traffic = governanceText(lang, 'valLimitPositive');
  } else if (
    (globalBurst && !globalRpm) ||
    (ipBurst && !ipRpm) ||
    (invalidKeyBurst && !invalidKeyRpm)
  ) {
    errors.traffic = governanceText(lang, 'valBurstNeedsRpm');
  } else if ((globalRpsBurst && !globalRps) || (ipRpsBurst && !ipRps)) {
    errors.traffic = governanceText(lang, 'valRpsBurstNeedsRps');
  } else if (maxRequestBodyBytes && maxRequestBodyBytes > MAX_BODY_MB * BYTES_PER_MB) {
    errors.traffic = governanceText(lang, 'valBodyMaxMb');
  } else if (Boolean(queueMaxDepth) !== Boolean(queueTimeoutMs)) {
    errors.traffic = governanceText(lang, 'valQueuePair');
  } else if (queueMaxDepth && queueMaxDepth > MAX_QUEUE_DEPTH_GLOBAL) {
    errors.traffic = governanceText(lang, 'valQueueDepthMax', { max: MAX_QUEUE_DEPTH_GLOBAL });
  } else if (queueTimeoutMs && queueTimeoutMs > MAX_QUEUE_TIMEOUT_MS) {
    errors.traffic = governanceText(lang, 'valQueueTimeoutMax');
  } else if (queueMaxDepth && !maxConcurrentRequests && !ipMaxConcurrent) {
    errors.traffic = governanceText(lang, 'valQueueNeedsConcurrency');
  }

  let anomalyIpBan: AnomalyIPBanView | undefined;
  if (draft.anomalyEnabled || draft.hadPersistedAnomalyBan) {
    const threshold = parseOptionalPositiveInt(draft.anomalyThreshold);
    const windowSec = parseOptionalPositiveInt(draft.anomalyWindowSeconds);
    const banSec = parseOptionalPositiveInt(draft.anomalyBanDurationSeconds);
    const maxTracked = parseOptionalPositiveInt(draft.anomalyMaxTrackedIps);
    if (
      !threshold ||
      !windowSec ||
      !banSec ||
      Number.isNaN(threshold) ||
      Number.isNaN(windowSec) ||
      Number.isNaN(banSec) ||
      threshold > 10_000 ||
      windowSec > 86_400 ||
      banSec > 86_400
    ) {
      errors.anomaly = governanceText(lang, 'valAnomalyBounds');
    } else if (
      maxTracked !== undefined &&
      (Number.isNaN(maxTracked) || maxTracked < 64 || maxTracked > 4096)
    ) {
      errors.anomaly = governanceText(lang, 'valTrackedIpsBounds');
    } else {
      const exemptCidrs = splitListInput(draft.anomalyExemptCidrsRaw);
      anomalyIpBan = {
        ...(draft.anomalyRuleId ? { ruleId: draft.anomalyRuleId } : {}),
        enabled: draft.anomalyEnabled,
        failureThreshold: threshold,
        windowSeconds: windowSec,
        banDurationSeconds: banSec,
        ...(maxTracked ? { maxTrackedIps: maxTracked } : {}),
        ...(exemptCidrs.length > 0 ? { exemptCidrs } : {}),
      };
    }
  }

  const builtAccess = buildAccessFromDrafts(
    {
      ipAccess: draft.ipAccess,
      endpointAccess: draft.endpointAccess,
      scheduleAccess: draft.scheduleAccess,
    },
    lang
  );
  Object.assign(errors, builtAccess.errors);

  if (Object.keys(errors).length > 0) {
    return { errors };
  }

  const globalTraffic: GlobalTrafficSpec = {
    ...(globalRpm ? { globalRpm } : {}),
    ...(globalBurst ? { globalBurst } : {}),
    ...(globalRps ? { globalRps } : {}),
    ...(globalRpsBurst ? { globalRpsBurst } : {}),
    ...(maxConcurrentRequests ? { maxConcurrentRequests } : {}),
    ...(maxRequestBodyBytes ? { maxRequestBodyBytes } : {}),
    ...(maxWsConnections ? { maxWsConnections } : {}),
    ...(ipRpm ? { ipRpm } : {}),
    ...(ipBurst ? { ipBurst } : {}),
    ...(ipRps ? { ipRps } : {}),
    ...(ipRpsBurst ? { ipRpsBurst } : {}),
    ...(ipMaxConcurrent ? { ipMaxConcurrent } : {}),
    ...(invalidKeyRpm ? { invalidKeyRpm } : {}),
    ...(invalidKeyBurst ? { invalidKeyBurst } : {}),
    ...(queueMaxDepth ? { queueMaxDepth } : {}),
    ...(queueTimeoutMs ? { queueTimeoutMs } : {}),
  };

  const globalAccess: GlobalAccessInput = {
    ...(builtAccess.ipAccess ? { ipAccess: builtAccess.ipAccess } : {}),
    ...(builtAccess.endpointAccess ? { endpointAccess: builtAccess.endpointAccess } : {}),
    ...(builtAccess.scheduleAccess ? { scheduleAccess: builtAccess.scheduleAccess } : {}),
    ...(anomalyIpBan ? { anomalyIpBan } : {}),
  };

  return {
    request: {
      expectedRevision,
      ...(Object.keys(globalTraffic).length > 0 ? { globalTraffic } : {}),
      ...(Object.keys(globalAccess).length > 0 ? { globalAccess } : {}),
    },
    errors,
  };
}

// --- Quick-start Starter Templates ---

export interface PolicyStarterTemplate {
  id: string;
  nameKey: GovernanceTextKey;
  descKey: GovernanceTextKey;
  build: (lang: string) => PolicyEditorDraft;
}

export const POLICY_STARTER_TEMPLATES: readonly PolicyStarterTemplate[] = [
  {
    id: 'blank',
    nameKey: 'tplBlankName',
    descKey: 'tplBlankDesc',
    build: () => createEmptyPolicyDraft(),
  },
  {
    id: 'standard',
    nameKey: 'tplStandardName',
    descKey: 'tplStandardDesc',
    build: (lang) => ({
      ...createEmptyPolicyDraft(),
      name: governanceText(lang, 'tplStandardName'),
      rules: [
        {
          clientKey: nextClientKey('rule'),
          metric: 'request',
          enforcement: 'soft',
          durability: 'none',
          limitInput: '1000',
          windowPreset: 'daily_fixed',
          customAmount: '1',
          customUnit: 'days',
          timezone: detectLocalTimezone(),
          modelSelector: '',
        },
      ],
      traffic: {
        ...createEmptyTrafficDraft(),
        enabled: true,
        rpm: '60',
        maxConcurrent: '10',
      },
    }),
  },
  {
    id: 'budget',
    nameKey: 'tplBudgetName',
    descKey: 'tplBudgetDesc',
    build: (lang) => ({
      ...createEmptyPolicyDraft(),
      name: governanceText(lang, 'tplBudgetName'),
      rules: [
        {
          clientKey: nextClientKey('rule'),
          metric: 'token',
          enforcement: 'soft',
          durability: 'none',
          limitInput: '5000000',
          windowPreset: 'monthly_fixed',
          customAmount: '1',
          customUnit: 'months',
          timezone: detectLocalTimezone(),
          modelSelector: '',
        },
        {
          clientKey: nextClientKey('rule'),
          metric: 'cost',
          enforcement: 'observed',
          durability: 'none',
          limitInput: '50',
          windowPreset: 'monthly_fixed',
          customAmount: '1',
          customUnit: 'months',
          timezone: detectLocalTimezone(),
          modelSelector: '',
        },
      ],
    }),
  },
  {
    id: 'model_scope',
    nameKey: 'tplModelScopeName',
    descKey: 'tplModelScopeDesc',
    build: (lang) => ({
      ...createEmptyPolicyDraft(),
      name: governanceText(lang, 'tplModelScopeName'),
      modelAccess: {
        enabled: true,
        mode: 'allowlist',
        models: ['gpt-4o-mini', 'claude-sonnet-4-5'],
        denyReservedPrefixes: true,
      },
    }),
  },
  {
    id: 'work_hours',
    nameKey: 'tplWorkHoursName',
    descKey: 'tplWorkHoursDesc',
    build: (lang) => ({
      ...createEmptyPolicyDraft(),
      name: governanceText(lang, 'tplWorkHoursName'),
      scheduleAccess: {
        enabled: true,
        mode: 'allowlist',
        timezone: detectLocalTimezone(),
        windows: [
          {
            clientKey: nextClientKey('win'),
            days: [1, 2, 3, 4, 5],
            startTime: '09:00',
            endTime: '18:00',
          },
        ],
      },
      endpointAccess: {
        enabled: true,
        mode: 'denylist',
        protocols: [],
        rawPaths: '',
        denyUngovernedSpecialPaths: true,
      },
    }),
  },
];

export interface PoolStarterTemplate {
  id: string;
  nameKey: GovernanceTextKey;
  descKey: GovernanceTextKey;
  build: (lang: string) => PoolEditorDraft;
}

export const POOL_STARTER_TEMPLATES: readonly PoolStarterTemplate[] = [
  {
    id: 'team_tokens',
    nameKey: 'tplPoolTeamTokenName',
    descKey: 'tplPoolTeamTokenDesc',
    build: (lang) => ({
      name: governanceText(lang, 'tplPoolTeamTokenName'),
      rules: [
        {
          clientKey: nextClientKey('rule'),
          metric: 'token',
          enforcement: 'soft',
          durability: 'none',
          limitInput: '20000000',
          windowPreset: 'monthly_fixed',
          customAmount: '1',
          customUnit: 'months',
          timezone: detectLocalTimezone(),
          modelSelector: '',
        },
      ],
    }),
  },
  {
    id: 'daily_requests',
    nameKey: 'tplPoolDailyReqName',
    descKey: 'tplPoolDailyReqDesc',
    build: (lang) => ({
      name: governanceText(lang, 'tplPoolDailyReqName'),
      rules: [
        {
          clientKey: nextClientKey('rule'),
          metric: 'request',
          enforcement: 'soft',
          durability: 'none',
          limitInput: '5000',
          windowPreset: 'daily_fixed',
          customAmount: '1',
          customUnit: 'days',
          timezone: detectLocalTimezone(),
          modelSelector: '',
        },
      ],
    }),
  },
];

/** Canonical JSON snapshot for clean dirty-state comparison (ignores ephemeral clientKey). */
export function serializePolicyDraft(draft: PolicyEditorDraft): string {
  return JSON.stringify({
    name: draft.name,
    rules: draft.rules.map(({ clientKey: _ck, ...rest }) => rest),
    traffic: {
      ...draft.traffic,
      modelLimits: draft.traffic.modelLimits.map(({ clientKey: _ck, ...rest }) => rest),
    },
    modelAccess: draft.modelAccess,
    ipAccess: draft.ipAccess,
    endpointAccess: draft.endpointAccess,
    scheduleAccess: {
      ...draft.scheduleAccess,
      windows: draft.scheduleAccess.windows.map(({ clientKey: _ck, ...rest }) => rest),
    },
  });
}

export function serializePoolDraft(draft: PoolEditorDraft): string {
  return JSON.stringify({
    name: draft.name,
    rules: draft.rules.map(({ clientKey: _ck, ...rest }) => rest),
  });
}

export function serializeGlobalDraft(draft: GlobalConfigDraft): string {
  return JSON.stringify({
    ...draft,
    scheduleAccess: {
      ...draft.scheduleAccess,
      windows: draft.scheduleAccess.windows.map(({ clientKey: _ck, ...rest }) => rest),
    },
  });
}
