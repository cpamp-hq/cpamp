import type { DrawerStatusTone } from '@/components/common/WorkspaceDrawer';
import { governanceText as g } from '../../i18n/governanceWorkspace';
import type {
  CreatePolicyRequest,
  EffectivePolicyView,
  EndpointAccessView,
  GovernanceAction,
  GovernanceCapabilityState,
  GovernanceDurability,
  GovernanceEnforcement,
  GovernanceMetric,
  IPAccessView,
  ModelAccessView,
  PolicyView,
  QuotaRuleView,
  ScheduleAccessView,
  TrafficView,
} from '../governanceApi';
import {
  formatDurationMs,
  formatLocalDateTimeInput,
  formatQuotaLimit,
} from './governanceFormat';
import {
  isValidScheduleTimezone,
  MAX_ANOMALY_WINDOW_SECONDS,
  MAX_TRAFFIC_REQUEST_BODY_BYTES,
  parseStrictSafeInt,
} from './governanceNumeric';

export type QuotaIntentMode = 'observe' | 'soft_block' | 'hard_runtime' | 'hard_durable';
export type DurationUnit = 'minute' | 'hour' | 'day' | 'second' | 'ms';
export type ByteUnit = 'MB' | 'KB' | 'B';
export type AnomalyDurationUnit = 'second' | 'minute' | 'hour';

export const MAX_HARD_ROLLING_REQUEST_LIMIT = 10_000;
export const MAX_WINDOW_DURATION_MS = 366 * 24 * 60 * 60 * 1000;
export const MAX_CALENDAR_MONTHS = 12;
export const MAX_RULES_PER_CONTAINER = 16;
export const MAX_MODEL_TRAFFIC_LIMITS = 32;
export const MAX_ACCESS_ENTRIES = 256;
export const MAX_ENDPOINT_PATHS = 64;
export const MAX_ENDPOINT_PATH_LENGTH = 256;
export const MAX_ENDPOINT_PROTOCOLS = 32;

const MS_PER_SECOND = 1_000;
const MS_PER_MINUTE = 60_000;
const MS_PER_HOUR = 3_600_000;
const MS_PER_DAY = 86_400_000;
const BYTES_PER_KB = 1_024;
const BYTES_PER_MB = 1_024 * 1_024;
const MICRO_USD_FACTOR = 1_000_000;
const MAX_VISIBLE_POLICY_TAGS = 3;

const DURATION_UNIT_MS: Record<DurationUnit, number> = {
  ms: 1,
  second: MS_PER_SECOND,
  minute: MS_PER_MINUTE,
  hour: MS_PER_HOUR,
  day: MS_PER_DAY,
};

const BYTE_UNIT_FACTOR: Record<ByteUnit, number> = {
  B: 1,
  KB: BYTES_PER_KB,
  MB: BYTES_PER_MB,
};

const ANOMALY_UNIT_SECONDS: Record<AnomalyDurationUnit, number> = {
  second: 1,
  minute: 60,
  hour: 3_600,
};

export const GOVERNANCE_PROTOCOL_OPTIONS: ReadonlyArray<{ value: string; label: string }> = [
  { value: 'anthropic_messages', label: 'Anthropic Messages' },
  { value: 'cpa_special_ungoverned', label: 'Ungoverned Special Paths' },
  { value: 'gemini_generate', label: 'Gemini Generate' },
  { value: 'gemini_models', label: 'Gemini Models' },
  { value: 'openai_audio', label: 'OpenAI Audio' },
  { value: 'openai_chat', label: 'OpenAI Chat Completions' },
  { value: 'openai_completions', label: 'OpenAI Legacy Completions' },
  { value: 'openai_embeddings', label: 'OpenAI Embeddings' },
  { value: 'openai_images', label: 'OpenAI Images' },
  { value: 'openai_models', label: 'OpenAI Models' },
  { value: 'openai_responses', label: 'OpenAI Responses' },
  { value: 'openai_responses_ws', label: 'OpenAI Responses (WebSocket)' },
  { value: 'websocket', label: 'WebSocket' },
];

export const COMMON_TIMEZONES: ReadonlyArray<string> = [
  'UTC',
  'Asia/Shanghai',
  'Asia/Tokyo',
  'Asia/Singapore',
  'Europe/London',
  'Europe/Berlin',
  'America/New_York',
  'America/Chicago',
  'America/Denver',
  'America/Los_Angeles',
];

export function getBrowserValidTimezone(): string {
  try {
    const resolved = Intl.DateTimeFormat().resolvedOptions().timeZone;
    if (resolved && isValidScheduleTimezone(resolved)) {
      return resolved;
    }
  } catch {
    // Fall back to UTC when runtime timezone lookup is unavailable.
  }
  return 'UTC';
}

export function intentModeToRuleFields(mode: QuotaIntentMode): {
  enforcement: GovernanceEnforcement;
  action: GovernanceAction;
  durability: GovernanceDurability;
} {
  switch (mode) {
    case 'observe':
      return { enforcement: 'observed', action: 'notify', durability: 'none' };
    case 'soft_block':
      return { enforcement: 'soft', action: 'reject', durability: 'none' };
    case 'hard_runtime':
      return { enforcement: 'hard', action: 'reject', durability: 'runtime_local' };
    case 'hard_durable':
      return { enforcement: 'hard', action: 'reject', durability: 'crash_durable' };
  }
}

export function ruleFieldsToIntentMode(
  rule: Pick<QuotaRuleView, 'enforcement' | 'action' | 'durability'>
): QuotaIntentMode {
  if (rule.enforcement === 'hard') {
    return rule.durability === 'runtime_local' ? 'hard_runtime' : 'hard_durable';
  }
  if (rule.enforcement === 'soft') {
    return 'soft_block';
  }
  return 'observe';
}

export function allowedIntentModes(
  metric: GovernanceMetric,
  scope: 'policy' | 'pool'
): QuotaIntentMode[] {
  if (scope === 'pool') {
    if (metric === 'token') return ['soft_block'];
    if (metric === 'request') return ['soft_block', 'hard_runtime', 'hard_durable'];
    return [];
  }
  if (metric === 'cost') return ['observe'];
  if (metric === 'token') return ['observe', 'soft_block'];
  return ['observe', 'soft_block', 'hard_runtime', 'hard_durable'];
}

/**
 * Parse a decimal USD string into exact integer micro-USD (1 USD = 1,000,000).
 * Uses string splitting and BigInt arithmetic to avoid IEEE-754 rounding drift.
 * Returns undefined for blank input and NaN for malformed, non-positive,
 * >6-decimal, scientific-notation, or overflowing input.
 */
export function parseUsdToMicroUsd(raw: string): number | undefined {
  const trimmed = raw.trim();
  if (!trimmed) return undefined;
  if (!/^\d+(?:\.\d{1,6})?$/.test(trimmed)) return Number.NaN;
  const [wholeRaw, fracRaw = ''] = trimmed.split('.');
  const wholeDigits = wholeRaw.replace(/^0+(?=\d)/, '');
  const fracDigits = fracRaw.padEnd(6, '0');
  const micros = BigInt(wholeDigits) * BigInt(MICRO_USD_FACTOR) + BigInt(fracDigits);
  if (micros <= 0n || micros > BigInt(Number.MAX_SAFE_INTEGER)) {
    return Number.NaN;
  }
  return Number(micros);
}

export function microUsdToInputString(microUsd: number): string {
  if (!Number.isSafeInteger(microUsd) || microUsd <= 0) return '';
  const whole = Math.floor(microUsd / MICRO_USD_FACTOR);
  const frac = microUsd % MICRO_USD_FACTOR;
  if (frac === 0) return String(whole);
  const trimmedFrac = String(frac).padStart(6, '0').replace(/0+$/, '');
  return `${whole}.${trimmedFrac}`;
}

export function durationMsToHuman(ms: number): { amount: string; unit: DurationUnit } {
  if (!Number.isFinite(ms) || ms <= 0) {
    return { amount: '', unit: 'day' };
  }
  const intMs = Math.trunc(ms);
  if (intMs % MS_PER_DAY === 0) return { amount: String(intMs / MS_PER_DAY), unit: 'day' };
  if (intMs % MS_PER_HOUR === 0) return { amount: String(intMs / MS_PER_HOUR), unit: 'hour' };
  if (intMs % MS_PER_MINUTE === 0) return { amount: String(intMs / MS_PER_MINUTE), unit: 'minute' };
  if (intMs % MS_PER_SECOND === 0) return { amount: String(intMs / MS_PER_SECOND), unit: 'second' };
  return { amount: String(intMs), unit: 'ms' };
}

export function humanDurationToMs(amountRaw: string, unit: DurationUnit): number | undefined {
  const trimmed = amountRaw.trim();
  if (!trimmed) return undefined;
  const multiplier = DURATION_UNIT_MS[unit];
  const maxUnits = Math.floor(MAX_WINDOW_DURATION_MS / multiplier);
  const parsed = parseStrictSafeInt(trimmed, { min: 1, max: maxUnits });
  if (parsed === undefined || Number.isNaN(parsed)) return Number.NaN;
  return parsed * multiplier;
}

export function bytesToHuman(bytes: number): { amount: string; unit: ByteUnit } {
  if (!Number.isFinite(bytes) || bytes <= 0) {
    return { amount: '', unit: 'MB' };
  }
  const intBytes = Math.trunc(bytes);
  if (intBytes % BYTES_PER_MB === 0) return { amount: String(intBytes / BYTES_PER_MB), unit: 'MB' };
  if (intBytes % BYTES_PER_KB === 0) return { amount: String(intBytes / BYTES_PER_KB), unit: 'KB' };
  return { amount: String(intBytes), unit: 'B' };
}

export function humanBytesToBytes(amountRaw: string, unit: ByteUnit): number | undefined {
  const trimmed = amountRaw.trim();
  if (!trimmed) return undefined;
  const multiplier = BYTE_UNIT_FACTOR[unit];
  const maxUnits = Math.floor(MAX_TRAFFIC_REQUEST_BODY_BYTES / multiplier);
  const parsed = parseStrictSafeInt(trimmed, { min: 1, max: maxUnits });
  if (parsed === undefined || Number.isNaN(parsed)) return Number.NaN;
  const total = parsed * multiplier;
  if (total < 1 || total > MAX_TRAFFIC_REQUEST_BODY_BYTES) return Number.NaN;
  return total;
}

export function msToSecondsInput(ms: number): string {
  if (!Number.isSafeInteger(ms) || ms <= 0) return '';
  const seconds = Math.floor(ms / MS_PER_SECOND);
  const remainder = ms % MS_PER_SECOND;
  if (remainder === 0) return String(seconds);
  const trimmed = String(remainder).padStart(3, '0').replace(/0+$/, '');
  return `${seconds}.${trimmed}`;
}

export function parseSecondsToMs(
  raw: string,
  opts?: { minMs?: number; maxMs?: number }
): number | undefined {
  const trimmed = raw.trim();
  if (!trimmed) return undefined;
  if (!/^\d+(?:\.\d{1,3})?$/.test(trimmed)) return Number.NaN;
  const [wholeRaw, fracRaw = ''] = trimmed.split('.');
  const wholeDigits = wholeRaw.replace(/^0+(?=\d)/, '');
  const msBig = BigInt(wholeDigits) * BigInt(MS_PER_SECOND) + BigInt(fracRaw.padEnd(3, '0'));
  const minMs = opts?.minMs ?? 1;
  const maxMs = opts?.maxMs ?? Number.MAX_SAFE_INTEGER;
  if (msBig < BigInt(minMs) || msBig > BigInt(maxMs) || msBig > BigInt(Number.MAX_SAFE_INTEGER)) {
    return Number.NaN;
  }
  return Number(msBig);
}

export function secondsToAnomalyHuman(seconds: number): {
  amount: string;
  unit: AnomalyDurationUnit;
} {
  if (!Number.isFinite(seconds) || seconds <= 0) {
    return { amount: '', unit: 'second' };
  }
  const intSeconds = Math.trunc(seconds);
  if (intSeconds % 3_600 === 0) return { amount: String(intSeconds / 3_600), unit: 'hour' };
  if (intSeconds % 60 === 0) return { amount: String(intSeconds / 60), unit: 'minute' };
  return { amount: String(intSeconds), unit: 'second' };
}

export function anomalyHumanToSeconds(
  amountRaw: string,
  unit: AnomalyDurationUnit
): number | undefined {
  const trimmed = amountRaw.trim();
  if (!trimmed) return undefined;
  const multiplier = ANOMALY_UNIT_SECONDS[unit];
  const maxUnits = Math.floor(MAX_ANOMALY_WINDOW_SECONDS / multiplier);
  const parsed = parseStrictSafeInt(trimmed, { min: 1, max: maxUnits });
  if (parsed === undefined || Number.isNaN(parsed)) return Number.NaN;
  return parsed * multiplier;
}

function isValidIpv4(address: string): boolean {
  if (!/^\d{1,3}(?:\.\d{1,3}){3}$/.test(address)) return false;
  return address
    .split('.')
    .every((octet) => !(octet.length > 1 && octet.startsWith('0')) && Number(octet) <= 255);
}

function parseIpv6Words(address: string): number[] | null {
  if (!address.includes(':')) return null;
  const halves = address.split('::');
  if (halves.length > 2) return null;
  const hasCompression = halves.length === 2;

  const parseSide = (side: string, allowIpv4Tail: boolean): number[] | null => {
    if (!side) return [];
    const tokens = side.split(':');
    const words: number[] = [];
    for (let i = 0; i < tokens.length; i += 1) {
      const token = tokens[i];
      if (!token) return null;
      if (allowIpv4Tail && i === tokens.length - 1 && token.includes('.')) {
        if (!isValidIpv4(token)) return null;
        const octets = token.split('.').map(Number);
        words.push((octets[0] << 8) | octets[1], (octets[2] << 8) | octets[3]);
      } else if (/^[0-9a-fA-F]{1,4}$/.test(token)) {
        words.push(parseInt(token, 16));
      } else {
        return null;
      }
    }
    return words;
  };

  if (hasCompression) {
    const left = parseSide(halves[0], false);
    const right = parseSide(halves[1], true);
    if (!left || !right || left.length + right.length >= 8) return null;
    const zeros = new Array<number>(8 - left.length - right.length).fill(0);
    return [...left, ...zeros, ...right];
  }
  const full = parseSide(address, true);
  return full && full.length === 8 ? full : null;
}

export function isValidCidrOrIp(raw: string): boolean {
  if (!raw || raw.trim() !== raw) return false;
  const slash = raw.indexOf('/');
  const address = slash === -1 ? raw : raw.slice(0, slash);
  let prefixBits: number | undefined;
  if (slash !== -1) {
    const prefix = raw.slice(slash + 1);
    if (!/^\d{1,3}$/.test(prefix)) return false;
    if (prefix.length > 1 && prefix.startsWith('0')) return false;
    prefixBits = Number(prefix);
    if (prefixBits > 128) return false;
  }
  if (isValidIpv4(address)) {
    return prefixBits === undefined || prefixBits <= 32;
  }
  const ipv6Words = parseIpv6Words(address);
  if (!ipv6Words) return false;
  const isIpv4Mapped =
    ipv6Words[0] === 0 &&
    ipv6Words[1] === 0 &&
    ipv6Words[2] === 0 &&
    ipv6Words[3] === 0 &&
    ipv6Words[4] === 0 &&
    ipv6Words[5] === 0xffff;
  if (isIpv4Mapped && prefixBits !== undefined && prefixBits < 96) {
    return false;
  }
  return true;
}

function intentBadgeLabel(mode: QuotaIntentMode, lang: string): string {
  switch (mode) {
    case 'observe':
      return g(lang, 'uxIntentBadgeObserve');
    case 'soft_block':
      return g(lang, 'uxIntentBadgeSoft');
    case 'hard_runtime':
      return g(lang, 'uxIntentBadgeHardRuntime');
    case 'hard_durable':
      return g(lang, 'uxIntentBadgeHardDurable');
  }
}

function windowLengthText(window: QuotaRuleView['window'], lang: string): string {
  if (window.calendarMonths !== undefined && window.calendarMonths > 0) {
    const label = g(
      lang,
      window.calendarMonths === 1 ? 'windowCalendarMonthOne' : 'windowCalendarMonthsValue',
      { value: window.calendarMonths, months: window.calendarMonths }
    );
    return window.timezone ? `${label} (${window.timezone})` : label;
  }
  if (window.durationMs !== undefined && window.durationMs > 0) {
    return formatDurationMs(window.durationMs, lang);
  }
  return g(lang, 'unknown');
}

export function formatQuotaRuleSentence(rule: QuotaRuleView, lang: string): string {
  const mode = ruleFieldsToIntentMode(rule);
  const limit = formatQuotaLimit(rule.metric, rule.limitValue);
  const metric =
    rule.metric === 'cost'
      ? ''
      : rule.metric === 'token'
        ? g(lang, 'uxRuleUnitToken')
        : g(lang, 'uxRuleUnitRequest');
  const intent = intentBadgeLabel(mode, lang);
  const windowLabel = windowLengthText(rule.window, lang);

  let sentence: string;
  switch (rule.window.kind) {
    case 'rolling':
      sentence = g(lang, 'uxRuleSentenceRolling', { limit, metric, window: windowLabel, intent });
      break;
    case 'fixed':
      sentence = g(lang, 'uxRuleSentenceFixed', { limit, metric, window: windowLabel, intent });
      break;
    case 'first_use':
      sentence = g(lang, 'uxRuleSentenceFirstUse', { limit, metric, window: windowLabel, intent });
      break;
    case 'lifetime':
      sentence = g(lang, 'uxRuleSentenceLifetime', { limit, metric, intent });
      break;
  }
  const normalized = sentence.replace(/\s{2,}/g, ' ').trim();
  if (rule.modelSelector) {
    return `${normalized} · ${g(lang, 'uxRuleModelScoped', { model: rule.modelSelector })}`;
  }
  return normalized;
}

export function formatTrafficSummaryParts(traffic: TrafficView | undefined, lang: string): string[] {
  if (!traffic) return [];
  const parts: string[] = [];
  if (traffic.rpm && traffic.rpm > 0) {
    parts.push(
      traffic.burst && traffic.burst > 0
        ? `${traffic.rpm} ${g(lang, 'unitRpm')} (${traffic.burst} ${g(lang, 'unitBurst')})`
        : `${traffic.rpm} ${g(lang, 'unitRpm')}`
    );
  }
  if (traffic.rps && traffic.rps > 0) {
    parts.push(
      traffic.rpsBurst && traffic.rpsBurst > 0
        ? `${traffic.rps} ${g(lang, 'unitRps')} (${traffic.rpsBurst} ${g(lang, 'unitBurst')})`
        : `${traffic.rps} ${g(lang, 'unitRps')}`
    );
  }
  if (traffic.maxConcurrent && traffic.maxConcurrent > 0) {
    parts.push(`${traffic.maxConcurrent} ${g(lang, 'unitConcurrency')}`);
  }
  if (traffic.maxWsConnections && traffic.maxWsConnections > 0) {
    parts.push(`${traffic.maxWsConnections} WS`);
  }
  if (traffic.maxRequestBodyBytes && traffic.maxRequestBodyBytes > 0) {
    const { amount, unit } = bytesToHuman(traffic.maxRequestBodyBytes);
    const unitLabel =
      unit === 'MB' ? g(lang, 'uxUnitMB') : unit === 'KB' ? g(lang, 'uxUnitKB') : g(lang, 'uxUnitBytes');
    parts.push(`${amount} ${unitLabel}`);
  }
  if (
    traffic.queueMaxDepth &&
    traffic.queueMaxDepth > 0 &&
    traffic.queueTimeoutMs &&
    traffic.queueTimeoutMs > 0
  ) {
    parts.push(`${g(lang, 'trafficQueueMaxDepth')}: ${traffic.queueMaxDepth} / ${msToSecondsInput(traffic.queueTimeoutMs)}s`);
  }
  if (traffic.modelLimits && traffic.modelLimits.length > 0) {
    parts.push(`${g(lang, 'trafficModelLimits')}: ${traffic.modelLimits.length}`);
  }
  return parts;
}

function accessModeLabel(mode: 'allowlist' | 'denylist', lang: string): string {
  return mode === 'allowlist' ? g(lang, 'uxAccessModeAllow') : g(lang, 'uxAccessModeDeny');
}

export function formatAccessSummaryParts(
  target: {
    modelAccess?: ModelAccessView;
    ipAccess?: IPAccessView;
    endpointAccess?: EndpointAccessView;
    scheduleAccess?: ScheduleAccessView;
  },
  lang: string
): string[] {
  const parts: string[] = [];
  if (target.modelAccess) {
    parts.push(
      `${g(lang, 'policyDetailModelAccess')} (${accessModeLabel(target.modelAccess.mode, lang)}: ${target.modelAccess.models.length})`
    );
  }
  if (target.ipAccess) {
    parts.push(
      `${g(lang, 'policyDetailIpAccess')} (${accessModeLabel(target.ipAccess.mode, lang)}: ${target.ipAccess.cidrs.length})`
    );
  }
  if (target.endpointAccess) {
    const count =
      (target.endpointAccess.protocols?.length ?? 0) +
      (target.endpointAccess.endpoints?.length ?? 0) +
      (target.endpointAccess.denyUngovernedSpecialPaths ? 1 : 0);
    parts.push(
      `${g(lang, 'policyDetailEndpointAccess')} (${accessModeLabel(target.endpointAccess.mode, lang)}: ${count})`
    );
  }
  if (target.scheduleAccess) {
    parts.push(
      `${g(lang, 'policyDetailScheduleAccess')} (${accessModeLabel(target.scheduleAccess.mode, lang)}: ${target.scheduleAccess.windows.length})`
    );
  }
  return parts;
}

export function formatPolicyTags(
  policy: PolicyView,
  lang: string
): { tags: string[]; overflow: number } {
  const all: string[] = [];
  for (const rule of policy.rules) {
    const limit = formatQuotaLimit(rule.metric, rule.limitValue);
    const metric =
      rule.metric === 'cost'
        ? ''
        : rule.metric === 'token'
          ? ` ${g(lang, 'uxRuleUnitToken')}`
          : ` ${g(lang, 'uxRuleUnitRequest')}`;
    const windowShort =
      rule.window.kind === 'lifetime'
        ? g(lang, 'windowLifetime')
        : windowLengthText(rule.window, lang);
    const tag = `${limit}${metric} / ${windowShort}`.replace(/\s{2,}/g, ' ').trim();
    all.push(tag);
  }
  all.push(...formatTrafficSummaryParts(policy.traffic, lang));
  all.push(...formatAccessSummaryParts(policy, lang));
  return {
    tags: all.slice(0, MAX_VISIBLE_POLICY_TAGS),
    overflow: Math.max(0, all.length - MAX_VISIBLE_POLICY_TAGS),
  };
}

export function formatPolicyHeadlineSummary(policy: PolicyView, lang: string): string {
  const trafficParts = formatTrafficSummaryParts(policy.traffic, lang);
  const accessParts = formatAccessSummaryParts(policy, lang);
  if (policy.rules.length > 0) {
    const first = formatQuotaRuleSentence(policy.rules[0], lang);
    const extraCount = policy.rules.length - 1 + trafficParts.length + accessParts.length;
    if (extraCount > 0) {
      return `${first} · ${g(lang, 'uxOverflowMore', { count: extraCount })}`;
    }
    return first;
  }
  const rest = [...trafficParts, ...accessParts];
  if (rest.length > 0) return rest.join(' · ');
  return g(lang, 'uxNoRulesSummary');
}

function normalizeRulesForDiff(rules: QuotaRuleView[] | undefined): string {
  if (!rules || rules.length === 0) return '';
  return JSON.stringify(
    rules.map((r) => ({
      id: r.id ?? '',
      metric: r.metric,
      enforcement: r.enforcement ?? 'observed',
      action: r.action ?? 'notify',
      durability: r.durability ?? 'none',
      limitValue: r.limitValue,
      modelSelector: r.modelSelector ?? '',
      window: {
        kind: r.window.kind,
        durationMs: r.window.durationMs ?? null,
        calendarMonths: r.window.calendarMonths ?? null,
        anchorAtMs: r.window.anchorAtMs ?? null,
        timezone: r.window.timezone ?? null,
      },
    }))
  );
}

function formatRulesDiffText(rules: QuotaRuleView[] | undefined, lang: string): string {
  if (!rules || rules.length === 0) return g(lang, 'uxPolicyNotConfigured');
  return rules.map((rule) => formatQuotaRuleSentence(rule, lang)).join('; ');
}

function normalizeTrafficForDiff(traffic: TrafficView | undefined): string {
  if (!traffic) return '';
  return JSON.stringify({
    rpm: traffic.rpm ?? 0,
    burst: traffic.burst ?? 0,
    rps: traffic.rps ?? 0,
    rpsBurst: traffic.rpsBurst ?? 0,
    maxConcurrent: traffic.maxConcurrent ?? 0,
    maxWsConnections: traffic.maxWsConnections ?? 0,
    maxRequestBodyBytes: traffic.maxRequestBodyBytes ?? 0,
    queueMaxDepth: traffic.queueMaxDepth ?? 0,
    queueTimeoutMs: traffic.queueTimeoutMs ?? 0,
    modelLimits: (traffic.modelLimits ?? []).map((m) => ({
      model: m.model,
      rpm: m.rpm ?? 0,
      burst: m.burst ?? 0,
      rps: m.rps ?? 0,
      rpsBurst: m.rpsBurst ?? 0,
      maxConcurrent: m.maxConcurrent ?? 0,
    })),
  });
}

function formatTrafficDiffText(traffic: TrafficView | undefined, lang: string): string {
  const parts = formatTrafficSummaryParts(traffic, lang);
  return parts.length > 0 ? parts.join(' · ') : g(lang, 'uxPolicyNotConfigured');
}

function formatModelAccessDiffText(access: ModelAccessView | undefined, lang: string): string {
  if (!access) return g(lang, 'uxPolicyNotConfigured');
  const reserved = access.denyReservedPrefixes ? ` · ${g(lang, 'modelAccessDenyReserved')}` : '';
  return `${accessModeLabel(access.mode, lang)} (${access.models.length})${reserved}`;
}

function formatIpAccessDiffText(access: IPAccessView | undefined, lang: string): string {
  if (!access) return g(lang, 'uxPolicyNotConfigured');
  return `${accessModeLabel(access.mode, lang)} (${access.cidrs.length})`;
}

function formatEndpointAccessDiffText(
  access: EndpointAccessView | undefined,
  lang: string
): string {
  if (!access) return g(lang, 'uxPolicyNotConfigured');
  const protocols = access.protocols?.length ?? 0;
  const endpoints = access.endpoints?.length ?? 0;
  const special = access.denyUngovernedSpecialPaths
    ? ` · ${g(lang, 'endpointAccessDenyUngoverned')}`
    : '';
  return `${accessModeLabel(access.mode, lang)} (${protocols} / ${endpoints})${special}`;
}

function formatScheduleAccessDiffText(
  access: ScheduleAccessView | undefined,
  lang: string
): string {
  if (!access) return g(lang, 'uxPolicyNotConfigured');
  return `${accessModeLabel(access.mode, lang)} · ${access.timezone} (${access.windows.length})`;
}

export function buildPolicyDiffSummary(
  before: PolicyView,
  after: CreatePolicyRequest,
  lang: string
): Array<{ section: string; before: string; after: string }> {
  const rows: Array<{ section: string; before: string; after: string }> = [];

  if (before.name.trim() !== after.name.trim()) {
    rows.push({
      section: g(lang, 'policyName'),
      before: before.name,
      after: after.name,
    });
  }
  if (normalizeRulesForDiff(before.rules) !== normalizeRulesForDiff(after.rules)) {
    rows.push({
      section: g(lang, 'policyDetailRules'),
      before: formatRulesDiffText(before.rules, lang),
      after: formatRulesDiffText(after.rules, lang),
    });
  }
  if (normalizeTrafficForDiff(before.traffic) !== normalizeTrafficForDiff(after.traffic)) {
    rows.push({
      section: g(lang, 'policyDetailTraffic'),
      before: formatTrafficDiffText(before.traffic, lang),
      after: formatTrafficDiffText(after.traffic, lang),
    });
  }
  const normalizeModelAccess = (access: ModelAccessView | undefined): string =>
    access
      ? JSON.stringify({
          mode: access.mode,
          models: access.models,
          denyReservedPrefixes: Boolean(access.denyReservedPrefixes),
        })
      : '';
  const normalizeIpAccess = (access: IPAccessView | undefined): string =>
    access ? JSON.stringify({ mode: access.mode, cidrs: access.cidrs }) : '';
  const normalizeEndpointAccess = (access: EndpointAccessView | undefined): string =>
    access
      ? JSON.stringify({
          mode: access.mode,
          protocols: access.protocols ?? [],
          endpoints: access.endpoints ?? [],
          denyUngovernedSpecialPaths: Boolean(access.denyUngovernedSpecialPaths),
        })
      : '';
  const normalizeScheduleAccess = (access: ScheduleAccessView | undefined): string =>
    access
      ? JSON.stringify({
          mode: access.mode,
          timezone: access.timezone.trim(),
          windows: access.windows.map((w) => ({
            days: w.days,
            startMinute: w.startMinute,
            endMinute: w.endMinute,
          })),
        })
      : '';
  if (normalizeModelAccess(before.modelAccess) !== normalizeModelAccess(after.modelAccess)) {
    rows.push({
      section: g(lang, 'policyDetailModelAccess'),
      before: formatModelAccessDiffText(before.modelAccess, lang),
      after: formatModelAccessDiffText(after.modelAccess, lang),
    });
  }
  if (normalizeIpAccess(before.ipAccess) !== normalizeIpAccess(after.ipAccess)) {
    rows.push({
      section: g(lang, 'policyDetailIpAccess'),
      before: formatIpAccessDiffText(before.ipAccess, lang),
      after: formatIpAccessDiffText(after.ipAccess, lang),
    });
  }
  if (
    normalizeEndpointAccess(before.endpointAccess) !==
    normalizeEndpointAccess(after.endpointAccess)
  ) {
    rows.push({
      section: g(lang, 'policyDetailEndpointAccess'),
      before: formatEndpointAccessDiffText(before.endpointAccess, lang),
      after: formatEndpointAccessDiffText(after.endpointAccess, lang),
    });
  }
  if (
    normalizeScheduleAccess(before.scheduleAccess) !==
    normalizeScheduleAccess(after.scheduleAccess)
  ) {
    rows.push({
      section: g(lang, 'policyDetailScheduleAccess'),
      before: formatScheduleAccessDiffText(before.scheduleAccess, lang),
      after: formatScheduleAccessDiffText(after.scheduleAccess, lang),
    });
  }

  return rows;
}

export function localizeDecisionOutcome(
  outcome: string,
  lang: string
): { label: string; tone: DrawerStatusTone } {
  switch (outcome.trim().toLowerCase()) {
    case 'within_limit':
    case 'allowed':
    case 'allow':
      return { label: g(lang, 'uxDecisionOutcomeAllowed'), tone: 'success' };
    case 'notify_required':
    case 'notify':
      return { label: g(lang, 'uxDecisionOutcomeNotify'), tone: 'warning' };
    case 'rejected':
    case 'reject':
    case 'blocked':
    case 'denied':
      return { label: g(lang, 'uxDecisionOutcomeRejected'), tone: 'danger' };
    case 'indeterminate':
      return { label: g(lang, 'uxDecisionOutcomeIndeterminate'), tone: 'warning' };
    default:
      return { label: outcome.replace(/_/g, ' ') || g(lang, 'unknown'), tone: 'neutral' };
  }
}

export function localizeDecisionReason(reasonCode: string, lang: string): string {
  switch (reasonCode.trim().toLowerCase()) {
    case 'within_limit':
      return g(lang, 'uxDecisionReasonWithinLimit');
    case 'limit_reached':
    case 'threshold_reached':
    case 'quota_exceeded':
    case 'soft_quota_exceeded':
      return g(lang, 'uxDecisionReasonQuotaExceeded');
    case 'rate_limit':
    case 'rate_limited':
    case 'rpm_exceeded':
    case 'rps_exceeded':
      return g(lang, 'uxDecisionReasonRateLimit');
    case 'concurrency_limit':
    case 'concurrency_exceeded':
    case 'max_concurrent':
      return g(lang, 'uxDecisionReasonConcurrency');
    case 'model_denied':
    case 'model_not_allowed':
    case 'model_restricted':
      return g(lang, 'uxDecisionReasonModelDenied');
    case 'ip_denied':
    case 'ip_not_allowed':
    case 'ip_blocked':
    case 'ip_banned':
      return g(lang, 'uxDecisionReasonIpDenied');
    case 'endpoint_denied':
    case 'protocol_denied':
    case 'endpoint_not_allowed':
      return g(lang, 'uxDecisionReasonEndpointDenied');
    case 'schedule_denied':
    case 'outside_schedule':
    case 'schedule_blocked':
      return g(lang, 'uxDecisionReasonScheduleDenied');
    case 'key_paused':
    case 'paused':
      return g(lang, 'uxDecisionReasonKeyPaused');
    case 'key_expired':
    case 'expired':
      return g(lang, 'uxDecisionReasonKeyExpired');
    case 'soft_hold':
    case 'soft_hold_active':
      return g(lang, 'uxDecisionReasonSoftHold');
    case 'body_too_large':
    case 'request_body_too_large':
      return g(lang, 'uxDecisionReasonBodyTooLarge');
    case 'queue_timeout':
      return g(lang, 'uxDecisionReasonQueueTimeout');
    case 'queue_full':
      return g(lang, 'uxDecisionReasonQueueFull');
    case 'usage_source_incomplete':
    case 'usage_coverage_incomplete_day':
    case 'coverage_gap':
    case 'incomplete_coverage':
      return g(lang, 'uxDecisionReasonCoverageGap');
    default:
      return reasonCode.replace(/_/g, ' ') || g(lang, 'unknown');
  }
}

export function resolveEffectiveKeyStatus(
  effective: EffectivePolicyView | null,
  keyPaused: boolean,
  capabilityKind: GovernanceCapabilityState['kind'],
  lang: string
): { label: string; detail: string; tone: DrawerStatusTone } {
  if (
    capabilityKind === 'external_unsupported' ||
    capabilityKind === 'embedded_disabled' ||
    effective?.enforcementStatus === 'disabled' ||
    effective?.enforcementStatus === 'unsupported'
  ) {
    return {
      label: g(lang, 'uxKeyEffectiveReadOnly'),
      detail: g(lang, 'uxKeyEffectiveReadOnlyDetail'),
      tone: 'warning',
    };
  }
  if (effective?.lifecycle === 'revoked') {
    return {
      label: g(lang, 'uxKeyEffectiveRevoked'),
      detail: g(lang, 'uxKeyEffectiveRevokedDetail'),
      tone: 'danger',
    };
  }
  if (keyPaused || effective?.paused || effective?.lifecycle === 'paused') {
    return {
      label: g(lang, 'uxKeyEffectivePaused'),
      detail: g(lang, 'uxKeyEffectivePausedDetail'),
      tone: 'warning',
    };
  }
  if (effective?.lifecycle === 'expired') {
    return {
      label: g(lang, 'uxKeyEffectiveExpired'),
      detail: g(lang, 'uxKeyEffectiveExpiredDetail'),
      tone: 'danger',
    };
  }
  if (!effective?.binding || !effective.policy) {
    return {
      label: g(lang, 'uxKeyEffectiveUnbound'),
      detail: g(lang, 'uxKeyEffectiveUnboundDetail'),
      tone: 'neutral',
    };
  }
  if (effective.policy.state === 'disabled') {
    return {
      label: g(lang, 'uxKeyEffectivePolicyDisabled'),
      detail: g(lang, 'uxKeyEffectivePolicyDisabledDetail', { policy: effective.policy.name }),
      tone: 'warning',
    };
  }
  if (!effective.binding.enabled) {
    return {
      label: g(lang, 'uxKeyEffectiveBindingDisabled'),
      detail: g(lang, 'uxKeyEffectiveBindingDisabledDetail', { policy: effective.policy.name }),
      tone: 'warning',
    };
  }
  if (effective.enforcementStatus === 'pending') {
    return {
      label: g(lang, 'uxKeyEffectivePending'),
      detail: g(lang, 'uxKeyEffectivePendingDetail'),
      tone: 'info',
    };
  }
  return {
    label: g(lang, 'uxKeyEffectiveActive', { policy: effective.policy.name }),
    detail: g(lang, 'uxKeyEffectiveActiveDetail'),
    tone: 'success',
  };
}

function resolveIntlLocale(lang: string): string {
  const normalized = lang.trim().toLowerCase();
  if (normalized === 'zh-tw' || normalized === 'zh-hant') return 'zh-TW';
  if (normalized.startsWith('zh')) return 'zh-CN';
  if (normalized.startsWith('ru')) return 'ru-RU';
  return 'en-US';
}

export function formatTimestampCompact(epochMs: number | undefined, lang: string): string {
  if (epochMs === undefined || !Number.isFinite(epochMs) || epochMs <= 0) {
    return g(lang, 'unknown');
  }
  try {
    return new Intl.DateTimeFormat(resolveIntlLocale(lang), {
      dateStyle: 'medium',
      timeStyle: 'short',
    }).format(new Date(epochMs));
  } catch {
    return formatLocalDateTimeInput(epochMs).replace('T', ' ') || g(lang, 'unknown');
  }
}
