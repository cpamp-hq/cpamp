// Stage 5A global governance panel. Covers installation-wide IP / endpoint
// access rules, global + per-IP traffic limits, and the restore-epoch danger
// zone that rotates crash-durable ledgers after a backup restore cutover.
import { useCallback, useEffect, useMemo, useRef, useState, type FormEvent } from 'react';
import { Button } from '@/components/ui/Button';
import { Modal } from '@/components/ui/Modal';
import { useNotificationStore } from '@/stores/useNotificationStore';
import {
  governanceText as g,
  governanceWatermarkKey,
  governanceWeekdayKey,
} from '../../i18n/governanceWorkspace';
import {
  formatGovernanceError,
  type AnomalyIPBanView,
  type EndpointAccessView,
  type GlobalAccessInput,
  type GlobalConfigView,
  type GlobalTrafficSpec,
  type GovernanceAccessMode,
  type GovernanceApi,
  type GovernanceStatusView,
  type IPAccessView,
  type RestoreEpochView,
  type ScheduleAccessView,
  type ScheduleWindowSpec,
} from '../governanceApi';
import styles from './governance.module.scss';
import {
  formatScheduleMinute,
  isValidScheduleTimezone,
  MAX_ANOMALY_BAN_DURATION_SECONDS,
  MAX_ANOMALY_EXEMPT_CIDRS,
  MAX_ANOMALY_FAILURE_THRESHOLD,
  MAX_ANOMALY_MAX_TRACKED_IPS,
  MAX_ANOMALY_WINDOW_SECONDS,
  MAX_GLOBAL_QUEUE_DEPTH,
  MAX_QUEUE_TIMEOUT_MS,
  MAX_SAFE_INT32,
  MAX_SCHEDULE_END_MINUTE,
  MAX_SCHEDULE_START_MINUTE,
  MAX_SCHEDULE_WINDOWS,
  MAX_TRAFFIC_REQUEST_BODY_BYTES,
  MIN_ANOMALY_BAN_DURATION_SECONDS,
  MIN_ANOMALY_FAILURE_THRESHOLD,
  MIN_ANOMALY_MAX_TRACKED_IPS,
  MIN_ANOMALY_WINDOW_SECONDS,
  MIN_SCHEDULE_END_MINUTE,
  normalizeScheduleDays,
  parseScheduleTime,
  parseStrictSafeInt,
} from './governanceNumeric';

export interface GlobalGovernancePanelProps {
  api: GovernanceApi;
  lang: string;
  readOnly: boolean;
  status?: GovernanceStatusView | null;
  onDataChanged?: () => void;
  hideRefreshButton?: boolean;
  refreshTrigger?: number;
}

// Canonical endpoint protocol names from the Manager domain contract.
const CANONICAL_PROTOCOLS = [
  'anthropic_messages',
  'cpa_special_ungoverned',
  'gemini_generate',
  'gemini_models',
  'openai_audio',
  'openai_chat',
  'openai_completions',
  'openai_embeddings',
  'openai_images',
  'openai_models',
  'openai_responses',
  'openai_responses_ws',
  'websocket',
] as const;

// CPA special ungoverned paths denied by denyUngovernedSpecialPaths.
const UNGOVERNED_SPECIAL_PATHS = [
  '/v1/live',
  '/v1/realtime',
  '/v1/realtime/*',
  '/v1/alpha/search',
  '/backend-api/codex/alpha/search',
  '/muse-code/*',
  '/v1/tunnel',
  '/v1/decisions',
  '/v1beta/interactions',
  '/v1beta/interactions/*',
  '/v1/videos',
  '/v1/videos/*',
  '/openai/v1/videos',
  '/openai/v1/videos/*',
  '/v1/files',
  '/v1/files/*',
] as const;

// Localized copy for the restore-epoch confirmation warning (resetting counters
// is not a lossless recovery), acknowledgement checkbox, and anomaly rule reset.
type LocalCopyKey = 'restoreEpochContractNote' | 'restoreEpochAckLabel' | 'anomalyIpBanClear';

const LOCAL_COPY: Record<'en' | 'zh' | 'tw' | 'ru', Record<LocalCopyKey, string>> = {
  en: {
    restoreEpochContractNote:
      'Advancing the restore epoch resets crash-durable ledger counters for every key and is not a lossless recovery. Use it only after a backup restore cutover or after inspecting and rebuilding a damaged ledger.',
    restoreEpochAckLabel:
      "I understand this resets every key's crash-durable counters and is not a lossless recovery.",
    anomalyIpBanClear: 'Remove saved rule',
  },
  zh: {
    restoreEpochContractNote:
      '推进恢复纪元会重置所有密钥的崩溃持久化配额计数器，且不是无损恢复。请仅在备份恢复切换或检查并重建损坏账本后执行。',
    restoreEpochAckLabel: '我了解这会重置每个密钥的崩溃持久计数器，且不是无损恢复。',
    anomalyIpBanClear: '移除已保存规则',
  },
  tw: {
    restoreEpochContractNote:
      '推進還原紀元會重設所有金鑰的崩潰持久化配額計數器，且不是無損還原。請僅在備份還原切換或檢查並重建損壞帳本後執行。',
    restoreEpochAckLabel: '我了解這會重設每個金鑰的崩潰持久化計數器，且不是無損還原。',
    anomalyIpBanClear: '移除已儲存規則',
  },
  ru: {
    restoreEpochContractNote:
      'Продвижение эпохи восстановления сбрасывает устойчивые к сбоям счётчики квот для всех ключей и не является восстановлением без потерь. Выполняйте только после переключения на восстановленную резервную копию или после проверки и пересборки повреждённого журнала.',
    restoreEpochAckLabel:
      'Я понимаю, что это сбрасывает устойчивые к сбоям счётчики всех ключей и не является восстановлением без потерь.',
    anomalyIpBanClear: 'Удалить сохранённое правило',
  },
};

function localLang(lang: string | undefined): keyof typeof LOCAL_COPY {
  if (lang === 'zh-TW') return 'tw';
  if (lang && lang.startsWith('zh')) return 'zh';
  if (lang && lang.startsWith('ru')) return 'ru';
  return 'en';
}

function globalCopy(lang: string, key: LocalCopyKey): string {
  return LOCAL_COPY[localLang(lang)][key];
}

const MAX_REQUEST_BODY_BYTES = MAX_TRAFFIC_REQUEST_BODY_BYTES;
const MAX_IP_ACCESS_ENTRIES = 256;
const MAX_ENDPOINT_PROTOCOLS = 32;
const MAX_ENDPOINT_PATHS = 64;
const MAX_ENDPOINT_PATH_LENGTH = 256;

type AccessModeChoice = 'none' | GovernanceAccessMode;

type GlobalTrafficDraft = {
  maxConcurrentRequests: string;
  maxRequestBodyBytes: string;
  invalidKeyRpm: string;
  invalidKeyBurst: string;
  globalRpm: string;
  globalBurst: string;
  globalRps: string;
  globalRpsBurst: string;
  maxWsConnections: string;
  ipRpm: string;
  ipBurst: string;
  ipRps: string;
  ipRpsBurst: string;
  ipMaxConcurrent: string;
  queueMaxDepth: string;
  queueTimeoutMs: string;
};

type GlobalScheduleWindowDraft = {
  key: string;
  days: number[];
  startTime: string;
  endTime: string;
};

type GlobalScheduleDraft = {
  mode: AccessModeChoice;
  ruleId?: string;
  timezone: string;
  windows: GlobalScheduleWindowDraft[];
};

type GlobalAnomalyIpBanDraft = {
  persisted: boolean;
  ruleId?: string;
  enabled: boolean;
  failureThreshold: string;
  windowSeconds: string;
  banDurationSeconds: string;
  maxTrackedIps: string;
  exemptCidrsText: string;
};

type GlobalFormDraft = {
  ipMode: AccessModeChoice;
  ipCidrsText: string;
  endpointMode: AccessModeChoice;
  protocols: string[];
  endpointsText: string;
  denyUngovernedSpecialPaths: boolean;
  schedule: GlobalScheduleDraft;
  anomalyIpBan: GlobalAnomalyIpBanDraft;
  trafficEnabled: boolean;
  traffic: GlobalTrafficDraft;
};

const EMPTY_TRAFFIC: GlobalTrafficDraft = {
  maxConcurrentRequests: '',
  maxRequestBodyBytes: '',
  invalidKeyRpm: '',
  invalidKeyBurst: '',
  globalRpm: '',
  globalBurst: '',
  globalRps: '',
  globalRpsBurst: '',
  maxWsConnections: '',
  ipRpm: '',
  ipBurst: '',
  ipRps: '',
  ipRpsBurst: '',
  ipMaxConcurrent: '',
  queueMaxDepth: '',
  queueTimeoutMs: '',
};

const TRAFFIC_FIELDS: Array<{
  key: keyof GlobalTrafficDraft;
  labelKey: Parameters<typeof g>[1];
}> = [
  { key: 'maxConcurrentRequests', labelKey: 'globalMaxConcurrentRequests' },
  { key: 'maxRequestBodyBytes', labelKey: 'globalMaxRequestBodyBytes' },
  { key: 'invalidKeyRpm', labelKey: 'globalInvalidKeyRpm' },
  { key: 'invalidKeyBurst', labelKey: 'globalInvalidKeyBurst' },
  { key: 'globalRpm', labelKey: 'globalGlobalRpm' },
  { key: 'globalBurst', labelKey: 'globalGlobalBurst' },
  { key: 'globalRps', labelKey: 'globalGlobalRps' },
  { key: 'globalRpsBurst', labelKey: 'globalGlobalRpsBurst' },
  { key: 'maxWsConnections', labelKey: 'globalMaxWsConnections' },
  { key: 'ipRpm', labelKey: 'globalIpRpm' },
  { key: 'ipBurst', labelKey: 'globalIpBurst' },
  { key: 'ipRps', labelKey: 'globalIpRps' },
  { key: 'ipRpsBurst', labelKey: 'globalIpRpsBurst' },
  { key: 'ipMaxConcurrent', labelKey: 'globalIpMaxConcurrent' },
  { key: 'queueMaxDepth', labelKey: 'globalQueueMaxDepth' },
  { key: 'queueTimeoutMs', labelKey: 'globalQueueTimeoutMs' },
];

let scheduleWindowSeq = 0;
function nextScheduleWindowKey(): string {
  scheduleWindowSeq += 1;
  return `gsched-${scheduleWindowSeq}`;
}

function emptyGlobalScheduleWindow(): GlobalScheduleWindowDraft {
  return {
    key: nextScheduleWindowKey(),
    days: [1, 2, 3, 4, 5],
    startTime: '09:00',
    endTime: '18:00',
  };
}

function numToText(value: number | undefined): string {
  if (value === undefined || !Number.isFinite(value) || value <= 0) return '';
  return String(value);
}

function linesOf(text: string): string[] {
  return text
    .split(/\r?\n/)
    .map((line) => line.trim())
    .filter((line) => line.length > 0);
}

/** Parse a non-negative integer field; blank means 0 (unset). */
function parseTrafficValue(text: string, field: keyof GlobalTrafficDraft): number | null {
  const trimmed = text.trim();
  if (trimmed === '') return 0;
  const max =
    field === 'maxRequestBodyBytes'
      ? MAX_REQUEST_BODY_BYTES
      : field === 'queueMaxDepth'
        ? MAX_GLOBAL_QUEUE_DEPTH
        : field === 'queueTimeoutMs'
          ? MAX_QUEUE_TIMEOUT_MS
          : MAX_SAFE_INT32;
  const value = parseStrictSafeInt(trimmed, {
    min: 0,
    max,
  });
  if (value === undefined || Number.isNaN(value)) return null;
  return value;
}

function draftFromConfig(config: GlobalConfigView | null): GlobalFormDraft {
  const ip = config?.globalAccess?.ipAccess;
  const endpoint = config?.globalAccess?.endpointAccess;
  const schedule = config?.globalAccess?.scheduleAccess;
  const anomaly = config?.globalAccess?.anomalyIpBan;
  const traffic = config?.globalTraffic;
  const trafficDraft: GlobalTrafficDraft = { ...EMPTY_TRAFFIC };
  if (traffic) {
    for (const field of TRAFFIC_FIELDS) {
      trafficDraft[field.key] = numToText(traffic[field.key]);
    }
  }
  return {
    ipMode: ip ? ip.mode : 'none',
    ipCidrsText: ip ? ip.cidrs.join('\n') : '',
    endpointMode: endpoint ? endpoint.mode : 'none',
    protocols: endpoint?.protocols ? [...endpoint.protocols] : [],
    endpointsText: endpoint?.endpoints ? endpoint.endpoints.join('\n') : '',
    denyUngovernedSpecialPaths: endpoint?.denyUngovernedSpecialPaths === true,
    schedule: schedule
      ? {
          mode: schedule.mode,
          ...(schedule.ruleId ? { ruleId: schedule.ruleId } : {}),
          timezone: schedule.timezone,
          windows:
            schedule.windows.length > 0
              ? schedule.windows.map((window) => ({
                  key: nextScheduleWindowKey(),
                  days: normalizeScheduleDays(window.days),
                  startTime: formatScheduleMinute(window.startMinute),
                  endTime: formatScheduleMinute(window.endMinute),
                }))
              : [emptyGlobalScheduleWindow()],
        }
      : {
          mode: 'none',
          timezone: 'UTC',
          windows: [emptyGlobalScheduleWindow()],
        },
    anomalyIpBan: anomaly
      ? {
          persisted: true,
          ...(anomaly.ruleId ? { ruleId: anomaly.ruleId } : {}),
          enabled: anomaly.enabled,
          failureThreshold: String(anomaly.failureThreshold),
          windowSeconds: String(anomaly.windowSeconds),
          banDurationSeconds: String(anomaly.banDurationSeconds),
          maxTrackedIps: numToText(anomaly.maxTrackedIps),
          exemptCidrsText: (anomaly.exemptCidrs ?? []).join('\n'),
        }
      : {
          persisted: false,
          enabled: false,
          failureThreshold: '10',
          windowSeconds: '60',
          banDurationSeconds: '300',
          maxTrackedIps: '',
          exemptCidrsText: '',
        },
    trafficEnabled: Boolean(traffic),
    traffic: trafficDraft,
  };
}

function isValidCidrOrIp(raw: string): boolean {
  // Accept IPv4/IPv6 addresses and CIDR ranges; the server re-normalizes and
  // deduplicates them, so this check only rejects obvious syntax errors.
  const slash = raw.indexOf('/');
  const address = slash === -1 ? raw : raw.slice(0, slash);
  if (slash !== -1) {
    const prefix = raw.slice(slash + 1);
    if (!/^\d{1,3}$/.test(prefix)) return false;
    const bits = Number(prefix);
    if (bits > 128) return false;
  }
  if (/^\d{1,3}(?:\.\d{1,3}){3}$/.test(address)) {
    const octets = address.split('.').map(Number);
    if (octets.some((octet) => octet > 255)) return false;
    if (slash !== -1 && Number(raw.slice(slash + 1)) > 32) return false;
    return true;
  }
  // IPv6 form: hex groups optionally with a single `::` compression and optional
  // dotted-quad IPv4-mapped suffix (e.g. ::ffff:192.0.2.1 or ::ffff:192.0.2.0/120).
  if (address.includes(':') && address.split('::').length <= 2) {
    if (/^[0-9a-fA-F:]+$/.test(address)) return true;
    const v4Match = address.match(/^(.*):(\d{1,3}(?:\.\d{1,3}){3})$/);
    if (v4Match && /^[0-9a-fA-F:]*$/.test(v4Match[1])) {
      return v4Match[2].split('.').map(Number).every((octet) => octet <= 255);
    }
  }
  return false;
}

function buildEndpointAccessInput(
  mode: AccessModeChoice,
  protocols: string[],
  endpointsText: string,
  denyUngovernedSpecialPaths: boolean
): EndpointAccessView | undefined {
  if (mode === 'none') return undefined;
  const endpoints = linesOf(endpointsText);
  return {
    mode,
    ...(protocols.length > 0 ? { protocols: [...protocols] } : {}),
    ...(endpoints.length > 0 ? { endpoints } : {}),
    ...(denyUngovernedSpecialPaths ? { denyUngovernedSpecialPaths: true } : {}),
  };
}

function buildTrafficSpec(draft: GlobalTrafficDraft): GlobalTrafficSpec | null {
  const spec: GlobalTrafficSpec = {};
  for (const field of TRAFFIC_FIELDS) {
    const value = parseTrafficValue(draft[field.key], field.key);
    if (value === null) return null;
    if (value > 0) assignTrafficField(spec, field.key, value);
  }
  return spec;
}

function assignTrafficField(
  spec: GlobalTrafficSpec,
  key: keyof GlobalTrafficDraft,
  value: number
): void {
  switch (key) {
    case 'maxConcurrentRequests':
      spec.maxConcurrentRequests = value;
      break;
    case 'maxRequestBodyBytes':
      spec.maxRequestBodyBytes = value;
      break;
    case 'invalidKeyRpm':
      spec.invalidKeyRpm = value;
      break;
    case 'invalidKeyBurst':
      spec.invalidKeyBurst = value;
      break;
    case 'globalRpm':
      spec.globalRpm = value;
      break;
    case 'globalBurst':
      spec.globalBurst = value;
      break;
    case 'globalRps':
      spec.globalRps = value;
      break;
    case 'globalRpsBurst':
      spec.globalRpsBurst = value;
      break;
    case 'maxWsConnections':
      spec.maxWsConnections = value;
      break;
    case 'ipRpm':
      spec.ipRpm = value;
      break;
    case 'ipBurst':
      spec.ipBurst = value;
      break;
    case 'ipRps':
      spec.ipRps = value;
      break;
    case 'ipRpsBurst':
      spec.ipRpsBurst = value;
      break;
    case 'ipMaxConcurrent':
      spec.ipMaxConcurrent = value;
      break;
    case 'queueMaxDepth':
      spec.queueMaxDepth = value;
      break;
    case 'queueTimeoutMs':
      spec.queueTimeoutMs = value;
      break;
    default:
      break;
  }
}

/** Validate the whole form; returns the first localized error or null. */
function validateGlobalForm(
  draft: GlobalFormDraft,
  lang: string
): { error: string } | { globalAccess: GlobalAccessInput | undefined; globalTraffic: GlobalTrafficSpec | undefined } {
  let ipAccess: IPAccessView | undefined;
  if (draft.ipMode !== 'none') {
    const cidrs = linesOf(draft.ipCidrsText);
    if (cidrs.length > MAX_IP_ACCESS_ENTRIES) {
      return { error: g(lang, 'errorInvalidRequestGeneric') };
    }
    if (draft.ipMode === 'denylist' && cidrs.length === 0) {
      return { error: `${g(lang, 'ipAccessCidrs')} — ${g(lang, 'errorInvalidRequestGeneric')}` };
    }
    const invalidCidr = cidrs.find((entry) => !isValidCidrOrIp(entry));
    if (invalidCidr) {
      return { error: g(lang, 'invalidCidrDetail', { value: invalidCidr }) };
    }
    ipAccess = { mode: draft.ipMode, cidrs };
  }

  let endpointAccess: EndpointAccessView | undefined;
  if (draft.endpointMode !== 'none') {
    if (draft.protocols.length > MAX_ENDPOINT_PROTOCOLS) {
      return { error: g(lang, 'errorInvalidRequestGeneric') };
    }
    if (draft.protocols.some((protocol) => !CANONICAL_PROTOCOLS.includes(protocol as (typeof CANONICAL_PROTOCOLS)[number]))) {
      return { error: `${g(lang, 'endpointAccessProtocols')} — ${g(lang, 'errorInvalidRequestGeneric')}` };
    }
    const endpoints = linesOf(draft.endpointsText);
    if (endpoints.length > MAX_ENDPOINT_PATHS) {
      return { error: g(lang, 'errorInvalidRequestGeneric') };
    }
    for (const endpoint of endpoints) {
      if (
        !endpoint.startsWith('/') ||
        endpoint.length > MAX_ENDPOINT_PATH_LENGTH ||
        endpoint.includes('//') ||
        /\s/.test(endpoint)
      ) {
        return { error: `${g(lang, 'endpointAccessEndpoints')} — ${g(lang, 'errorInvalidRequestGeneric')}` };
      }
    }
    if (
      draft.endpointMode === 'denylist' &&
      draft.protocols.length === 0 &&
      endpoints.length === 0 &&
      !draft.denyUngovernedSpecialPaths
    ) {
      return { error: `${g(lang, 'endpointAccessDenyUngoverned')} — ${g(lang, 'errorInvalidRequestGeneric')}` };
    }
    endpointAccess = buildEndpointAccessInput(
      draft.endpointMode,
      draft.protocols,
      draft.endpointsText,
      draft.denyUngovernedSpecialPaths
    );
  }

  let scheduleAccess: ScheduleAccessView | undefined;
  if (draft.schedule.mode !== 'none') {
    if (!isValidScheduleTimezone(draft.schedule.timezone)) {
      return { error: g(lang, 'scheduleAccessTimezoneError') };
    }
    if (
      draft.schedule.windows.length === 0 ||
      draft.schedule.windows.length > MAX_SCHEDULE_WINDOWS
    ) {
      return {
        error: g(lang, 'scheduleAccessWindowsCountError', { max: MAX_SCHEDULE_WINDOWS }),
      };
    }
    const windows: ScheduleWindowSpec[] = [];
    for (let i = 0; i < draft.schedule.windows.length; i += 1) {
      const window = draft.schedule.windows[i];
      const windowLabel = g(lang, 'scheduleAccessWindowLabel', { index: i + 1 });
      const days = normalizeScheduleDays(window.days);
      if (days.length === 0) {
        return { error: g(lang, 'scheduleAccessWindowDaysError', { window: windowLabel }) };
      }
      const start = parseScheduleTime(window.startTime, {
        min: 0,
        max: MAX_SCHEDULE_START_MINUTE,
      });
      const end = parseScheduleTime(window.endTime, {
        min: MIN_SCHEDULE_END_MINUTE,
        max: MAX_SCHEDULE_END_MINUTE,
      });
      if (start === null || end === null || start === end) {
        return { error: g(lang, 'scheduleAccessWindowTimeError', { window: windowLabel }) };
      }
      windows.push({ days, startMinute: start, endMinute: end });
    }
    scheduleAccess = {
      ...(draft.schedule.ruleId ? { ruleId: draft.schedule.ruleId } : {}),
      mode: draft.schedule.mode,
      timezone: draft.schedule.timezone.trim(),
      windows,
    };
  }

  let anomalyIpBan: AnomalyIPBanView | undefined;
  if (draft.anomalyIpBan.enabled || draft.anomalyIpBan.persisted) {
    const failureThreshold = parseStrictSafeInt(draft.anomalyIpBan.failureThreshold, {
      min: MIN_ANOMALY_FAILURE_THRESHOLD,
      max: MAX_ANOMALY_FAILURE_THRESHOLD,
    });
    if (failureThreshold === undefined || Number.isNaN(failureThreshold)) {
      return { error: g(lang, 'anomalyIpBanFailureThresholdError') };
    }
    const windowSeconds = parseStrictSafeInt(draft.anomalyIpBan.windowSeconds, {
      min: MIN_ANOMALY_WINDOW_SECONDS,
      max: MAX_ANOMALY_WINDOW_SECONDS,
    });
    if (windowSeconds === undefined || Number.isNaN(windowSeconds)) {
      return { error: g(lang, 'anomalyIpBanWindowSecondsError') };
    }
    const banDurationSeconds = parseStrictSafeInt(draft.anomalyIpBan.banDurationSeconds, {
      min: MIN_ANOMALY_BAN_DURATION_SECONDS,
      max: MAX_ANOMALY_BAN_DURATION_SECONDS,
    });
    if (banDurationSeconds === undefined || Number.isNaN(banDurationSeconds)) {
      return { error: g(lang, 'anomalyIpBanDurationSecondsError') };
    }
    let maxTrackedIps: number | undefined;
    if (draft.anomalyIpBan.maxTrackedIps.trim() !== '') {
      const parsedTracked = parseStrictSafeInt(draft.anomalyIpBan.maxTrackedIps, {
        min: 0,
        max: MAX_ANOMALY_MAX_TRACKED_IPS,
      });
      if (
        parsedTracked === undefined ||
        Number.isNaN(parsedTracked) ||
        (parsedTracked !== 0 && parsedTracked < MIN_ANOMALY_MAX_TRACKED_IPS)
      ) {
        return { error: g(lang, 'anomalyIpBanMaxTrackedIpsError') };
      }
      if (parsedTracked > 0) maxTrackedIps = parsedTracked;
    }
    const exemptCidrs = linesOf(draft.anomalyIpBan.exemptCidrsText);
    if (exemptCidrs.length > MAX_ANOMALY_EXEMPT_CIDRS) {
      return { error: g(lang, 'anomalyIpBanExemptCidrsError') };
    }
    const invalidExemptCidr = exemptCidrs.find((entry) => !isValidCidrOrIp(entry));
    if (invalidExemptCidr) {
      return { error: g(lang, 'invalidCidrDetail', { value: invalidExemptCidr }) };
    }
    anomalyIpBan = {
      ...(draft.anomalyIpBan.ruleId ? { ruleId: draft.anomalyIpBan.ruleId } : {}),
      enabled: draft.anomalyIpBan.enabled,
      failureThreshold,
      windowSeconds,
      banDurationSeconds,
      ...(maxTrackedIps ? { maxTrackedIps } : {}),
      ...(exemptCidrs.length > 0 ? { exemptCidrs } : {}),
    };
  }

  let globalTraffic: GlobalTrafficSpec | undefined;
  if (draft.trafficEnabled) {
    const queueDepthRaw = parseTrafficValue(draft.traffic.queueMaxDepth, 'queueMaxDepth');
    if (queueDepthRaw === null) {
      return { error: g(lang, 'trafficQueueDepthRangeError', { max: MAX_GLOBAL_QUEUE_DEPTH }) };
    }
    const queueTimeoutRaw = parseTrafficValue(draft.traffic.queueTimeoutMs, 'queueTimeoutMs');
    if (queueTimeoutRaw === null) {
      return { error: g(lang, 'trafficQueueTimeoutRangeError', { max: MAX_QUEUE_TIMEOUT_MS }) };
    }
    const spec = buildTrafficSpec(draft.traffic);
    if (!spec) {
      return { error: g(lang, 'errorInvalidRequestGeneric') };
    }
    const maxBody = spec.maxRequestBodyBytes ?? 0;
    if (maxBody > MAX_REQUEST_BODY_BYTES) {
      return { error: `${g(lang, 'globalMaxRequestBodyBytes')} — ${g(lang, 'errorInvalidRequestGeneric')}` };
    }
    if ((spec.invalidKeyBurst ?? 0) > 0 && (spec.invalidKeyRpm ?? 0) <= 0) {
      return { error: g(lang, 'trafficBurstRequiresRpm') };
    }
    if ((spec.globalBurst ?? 0) > 0 && (spec.globalRpm ?? 0) <= 0) {
      return { error: g(lang, 'trafficBurstRequiresRpm') };
    }
    if ((spec.globalRpsBurst ?? 0) > 0 && (spec.globalRps ?? 0) <= 0) {
      return { error: g(lang, 'trafficRpsBurstRequiresRps') };
    }
    if ((spec.ipBurst ?? 0) > 0 && (spec.ipRpm ?? 0) <= 0) {
      return { error: g(lang, 'trafficBurstRequiresRpm') };
    }
    if ((spec.ipRpsBurst ?? 0) > 0 && (spec.ipRps ?? 0) <= 0) {
      return { error: g(lang, 'trafficRpsBurstRequiresRps') };
    }
    const qDepth = spec.queueMaxDepth ?? 0;
    const qTimeout = spec.queueTimeoutMs ?? 0;
    if ((qDepth > 0) !== (qTimeout > 0)) {
      return { error: g(lang, 'trafficQueuePairedError') };
    }
    if (qDepth > 0 && (spec.maxConcurrentRequests ?? 0) <= 0 && (spec.ipMaxConcurrent ?? 0) <= 0) {
      return { error: g(lang, 'globalQueueRequiresConcurrencyError') };
    }
    if (Object.keys(spec).length > 0) globalTraffic = spec;
  }

  const globalAccess: GlobalAccessInput | undefined =
    ipAccess || endpointAccess || scheduleAccess || anomalyIpBan
      ? {
          ...(ipAccess ? { ipAccess } : {}),
          ...(endpointAccess ? { endpointAccess } : {}),
          ...(scheduleAccess ? { scheduleAccess } : {}),
          ...(anomalyIpBan ? { anomalyIpBan } : {}),
        }
      : undefined;
  return { globalAccess, globalTraffic };
}

function formatTimestamp(lang: string, value: number | undefined): string {
  if (value === undefined || !Number.isFinite(value) || value <= 0) return '—';
  return new Date(value).toLocaleString(lang, {
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
  });
}

function restoreEnforcementStatusMeta(status: string): {
  key: Parameters<typeof g>[1];
  badgeClass: string;
} {
  switch (status) {
    case 'enabled':
    case 'active':
      return { key: 'effectiveEnforcementEnabled', badgeClass: styles.badgeSuccess };
    case 'disabled':
      return { key: 'effectiveEnforcementDisabled', badgeClass: styles.badgeWarning };
    case 'unsupported':
      return { key: 'effectiveEnforcementUnsupported', badgeClass: styles.badgeDanger };
    case 'pending':
      return { key: 'effectiveEnforcementPending', badgeClass: styles.badgeWarning };
    case 'unset':
      return { key: 'effectiveEnforcementUnset', badgeClass: styles.badgeWarning };
    default:
      return { key: 'effectiveEnforcementUnknown', badgeClass: '' };
  }
}

export function GlobalGovernancePanel({
  api,
  lang,
  readOnly,
  status,
  onDataChanged,
  hideRefreshButton = false,
  refreshTrigger,
}: GlobalGovernancePanelProps) {
  const [config, setConfig] = useState<GlobalConfigView | null>(null);
  const [draft, setDraft] = useState<GlobalFormDraft>(() => draftFromConfig(null));
  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState('');
  const [formError, setFormError] = useState('');
  const [saving, setSaving] = useState(false);
  const [notice, setNotice] = useState('');

  const [restoreOpen, setRestoreOpen] = useState(false);
  const [restoreMinEpoch, setRestoreMinEpoch] = useState('');
  const [restoreAck, setRestoreAck] = useState(false);
  const [restoreError, setRestoreError] = useState('');
  const [restoreBusy, setRestoreBusy] = useState(false);
  const [restoreResult, setRestoreResult] = useState<RestoreEpochView | null>(null);

  const mountedRef = useRef(true);
  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  const loadSeqRef = useRef(0);
  const loadConfig = useCallback(async () => {
    const seq = ++loadSeqRef.current;
    setLoading(true);
    setLoadError('');
    try {
      const next = await api.getGlobalConfig();
      if (!mountedRef.current || loadSeqRef.current !== seq) return;
      setConfig(next);
      setDraft(draftFromConfig(next));
      setFormError('');
      setNotice('');
    } catch (err) {
      if (!mountedRef.current || loadSeqRef.current !== seq) return;
      setLoadError(formatGovernanceError(err, lang));
    } finally {
      if (mountedRef.current && loadSeqRef.current === seq) setLoading(false);
    }
  }, [api, lang]);

  useEffect(() => {
    void loadConfig();
  }, [loadConfig]);

  const prevRefreshTriggerRef = useRef(refreshTrigger);
  useEffect(() => {
    if (refreshTrigger === undefined || refreshTrigger <= 0) {
      prevRefreshTriggerRef.current = refreshTrigger;
      return;
    }
    if (prevRefreshTriggerRef.current !== refreshTrigger) {
      prevRefreshTriggerRef.current = refreshTrigger;
      void loadConfig();
    }
  }, [refreshTrigger, loadConfig]);

  const currentEpoch = restoreResult
    ? Math.max(status?.restoreEpoch ?? 0, restoreResult.restoreEpoch)
    : status?.restoreEpoch;
  const governanceRevision = restoreResult
    ? Math.max(status?.revision ?? config?.revision ?? 0, restoreResult.governanceRevision)
    : (status?.revision ?? config?.revision);
  const minimumAllowedEpoch = Math.max(2, (currentEpoch ?? 1) + 1);
  const watermark = status?.usageWatermark;

  const protocolSet = useMemo(() => new Set(draft.protocols), [draft.protocols]);

  function toggleProtocol(protocol: string) {
    setDraft((current) => ({
      ...current,
      protocols: current.protocols.includes(protocol)
        ? current.protocols.filter((entry) => entry !== protocol)
        : [...current.protocols, protocol],
    }));
  }

  function updateTraffic(key: keyof GlobalTrafficDraft, value: string) {
    setDraft((current) => ({
      ...current,
      traffic: { ...current.traffic, [key]: value },
    }));
  }

  async function submitForm(event?: FormEvent) {
    event?.preventDefault();
    if (readOnly || !config || saving) return;
    setFormError('');
    setNotice('');
    const validated = validateGlobalForm(draft, lang);
    if ('error' in validated) {
      setFormError(validated.error);
      return;
    }
    setSaving(true);
    try {
      const saved = await api.updateGlobalConfig({
        expectedRevision: config.revision,
        globalAccess: validated.globalAccess,
        globalTraffic: validated.globalTraffic,
      });
      if (!mountedRef.current) return;
      setConfig(saved);
      setDraft(draftFromConfig(saved));
      const savedMessage = g(lang, 'globalSaved');
      setNotice(savedMessage);
      useNotificationStore.getState().showNotification(savedMessage, 'success');
      onDataChanged?.();
    } catch (err) {
      if (!mountedRef.current) return;
      setFormError(formatGovernanceError(err, lang));
    } finally {
      if (mountedRef.current) setSaving(false);
    }
  }

  function openRestoreModal() {
    if (readOnly) return;
    setRestoreMinEpoch('');
    setRestoreAck(false);
    setRestoreError('');
    setRestoreResult(null);
    setRestoreOpen(true);
  }

  async function confirmRestoreEpoch() {
    if (readOnly || restoreBusy) return;
    setRestoreError('');
    const value = parseStrictSafeInt(restoreMinEpoch, {
      min: minimumAllowedEpoch,
      max: Number.MAX_SAFE_INTEGER,
    });
    if (value !== undefined && Number.isNaN(value)) {
      setRestoreError(g(lang, 'restoreEpochInvalid'));
      return;
    }
    if (!restoreAck) {
      setRestoreError(g(lang, 'restoreEpochAckRequired'));
      return;
    }
    const minRestoreEpoch = value;
    setRestoreBusy(true);
    try {
      const result = await api.bumpRestoreEpoch(minRestoreEpoch);
      if (!mountedRef.current) return;
      setRestoreResult(result);
      setRestoreOpen(false);
      const successMessage = g(lang, 'restoreEpochSuccess');
      setNotice(successMessage);
      useNotificationStore.getState().showNotification(successMessage, 'success');
      onDataChanged?.();
    } catch (err) {
      if (!mountedRef.current) return;
      setRestoreError(formatGovernanceError(err, lang));
    } finally {
      if (mountedRef.current) setRestoreBusy(false);
    }
  }

  const disabled = readOnly || saving;

  return (
    <div className={styles.page} data-testid="global-governance-panel">
      <div className={styles.card}>
        <div className={styles.cardHeader}>
          <div>
            <h2 className={styles.cardTitle}>{g(lang, 'globalTitle')}</h2>
            <p className={styles.cardHelp}>{g(lang, 'globalHelp')}</p>
          </div>
          {!hideRefreshButton && (
            <Button
              variant="secondary"
              size="sm"
              onClick={() => void loadConfig()}
              disabled={loading}
              data-testid="global-refresh"
            >
              {g(lang, 'refresh')}
            </Button>
          )}
        </div>

        <div className={styles.cardBody}>
          {loadError && (
            <div className={`${styles.banner} ${styles.bannerDanger}`} role="alert">
              <div className={styles.bannerBody}>
                <p className={styles.bannerText}>{loadError}</p>
                <div className={styles.bannerActions}>
                  <Button size="sm" variant="secondary" onClick={() => void loadConfig()}>
                    {g(lang, 'retry')}
                  </Button>
                </div>
              </div>
            </div>
          )}
          {notice && (
            <div className={`${styles.banner} ${styles.bannerSuccess}`} role="status" data-testid="global-notice">
              <p className={styles.bannerText}>{notice}</p>
            </div>
          )}
          {formError && (
            <div className={`${styles.banner} ${styles.bannerDanger}`} role="alert" data-testid="global-form-error">
              <p className={styles.bannerText}>{formError}</p>
            </div>
          )}

          {loading && !config ? (
            <div className={styles.loadingRow}>
              <span className={styles.spinner} aria-hidden="true" />
              {g(lang, 'loading')}
            </div>
          ) : config ? (
            <>
              <div className={styles.statusGrid}>
                <div className={styles.statusTile}>
                  <span className={styles.statusTileLabel}>{g(lang, 'globalConfigRevision')}</span>
                  <span className={styles.statusTileValue} data-testid="global-revision">
                    {config.revision}
                  </span>
                </div>
                <div className={styles.statusTile}>
                  <span className={styles.statusTileLabel}>{g(lang, 'updated')}</span>
                  <span className={styles.statusTileValue} data-testid="global-updated-at">
                    {formatTimestamp(lang, config.updatedAtMs)}
                  </span>
                </div>
                <div className={styles.statusTile}>
                  <span className={styles.statusTileLabel}>{g(lang, 'statusRestoreEpoch')}</span>
                  <span className={styles.statusTileValue} data-testid="global-restore-epoch">
                    {currentEpoch !== undefined ? currentEpoch : '—'}
                  </span>
                </div>
                <div className={styles.statusTile}>
                  <span className={styles.statusTileLabel}>{g(lang, 'statusWatermark')}</span>
                  <span className={styles.statusTileValue} data-testid="global-watermark">
                    {watermark ? (
                      <span
                        className={`${styles.badge} ${
                          watermark.state === 'current'
                            ? styles.badgeSuccess
                            : watermark.state === 'lagging' || watermark.state === 'warming'
                              ? styles.badgeWarning
                              : styles.badgeDanger
                        }`}
                        title={g(lang, 'statusWatermarkHelp')}
                      >
                        {g(lang, governanceWatermarkKey(watermark.state))}
                      </span>
                    ) : (
                      g(lang, 'unknown')
                    )}
                  </span>
                </div>
              </div>

              <form onSubmit={(event) => void submitForm(event)} noValidate>
                <section className={styles.section}>
                  <h3 className={styles.sectionTitle}>{g(lang, 'globalAccess')}</h3>

                  <div className={styles.collapsible}>
                    <div className={styles.collapsibleSummary}>{g(lang, 'globalIpAccess')}</div>
                    <div className={styles.collapsibleBody}>
                      <div className={styles.formGrid}>
                        <div className={styles.field}>
                          <label className={styles.label} htmlFor="global-ip-mode">
                            {g(lang, 'ipAccessMode')}
                          </label>
                          <select
                            id="global-ip-mode"
                            className={styles.select}
                            value={draft.ipMode}
                            onChange={(event) =>
                              setDraft((current) => ({
                                ...current,
                                ipMode: event.target.value as AccessModeChoice,
                              }))
                            }
                            disabled={disabled}
                            data-testid="global-ip-mode"
                          >
                            <option value="none">{g(lang, 'none')}</option>
                            <option value="allowlist">{g(lang, 'ipAccessAllowlist')}</option>
                            <option value="denylist">{g(lang, 'ipAccessDenylist')}</option>
                          </select>
                        </div>
                        <div className={`${styles.field} ${styles.fieldWide}`}>
                          <label className={styles.label} htmlFor="global-ip-cidrs">
                            {g(lang, 'ipAccessCidrs')}
                          </label>
                          <textarea
                            id="global-ip-cidrs"
                            className={styles.textarea}
                            value={draft.ipCidrsText}
                            onChange={(event) =>
                              setDraft((current) => ({
                                ...current,
                                ipCidrsText: event.target.value,
                              }))
                            }
                            disabled={disabled || draft.ipMode === 'none'}
                            data-testid="global-ip-cidrs"
                          />
                          <span className={styles.help}>{g(lang, 'ipAccessCidrsHelp')}</span>
                        </div>
                      </div>
                    </div>
                  </div>

                  <div className={styles.collapsible}>
                    <div className={styles.collapsibleSummary}>{g(lang, 'globalEndpointAccess')}</div>
                    <div className={styles.collapsibleBody}>
                      <div className={styles.formGrid}>
                        <div className={styles.field}>
                          <label className={styles.label} htmlFor="global-endpoint-mode">
                            {g(lang, 'endpointAccessMode')}
                          </label>
                          <select
                            id="global-endpoint-mode"
                            className={styles.select}
                            value={draft.endpointMode}
                            onChange={(event) =>
                              setDraft((current) => ({
                                ...current,
                                endpointMode: event.target.value as AccessModeChoice,
                              }))
                            }
                            disabled={disabled}
                            data-testid="global-endpoint-mode"
                          >
                            <option value="none">{g(lang, 'none')}</option>
                            <option value="allowlist">{g(lang, 'endpointAccessAllowlist')}</option>
                            <option value="denylist">{g(lang, 'endpointAccessDenylist')}</option>
                          </select>
                        </div>

                        <div className={`${styles.field} ${styles.fieldWide}`}>
                          <span className={styles.label}>{g(lang, 'endpointAccessProtocols')}</span>
                          <div className={styles.badgeRow} data-testid="global-endpoint-protocols">
                            {CANONICAL_PROTOCOLS.map((protocol) => (
                              <label key={protocol} className={styles.checkboxRow}>
                                <input
                                  type="checkbox"
                                  className={styles.checkbox}
                                  checked={protocolSet.has(protocol)}
                                  onChange={() => toggleProtocol(protocol)}
                                  disabled={disabled || draft.endpointMode === 'none'}
                                />
                                <span className={styles.mono}>{protocol}</span>
                              </label>
                            ))}
                          </div>
                          <span className={styles.help}>{g(lang, 'endpointAccessProtocolsHelp')}</span>
                        </div>

                        <div className={`${styles.field} ${styles.fieldWide}`}>
                          <label className={styles.label} htmlFor="global-endpoint-paths">
                            {g(lang, 'endpointAccessEndpoints')}
                          </label>
                          <textarea
                            id="global-endpoint-paths"
                            className={styles.textarea}
                            value={draft.endpointsText}
                            onChange={(event) =>
                              setDraft((current) => ({
                                ...current,
                                endpointsText: event.target.value,
                              }))
                            }
                            disabled={disabled || draft.endpointMode === 'none'}
                            data-testid="global-endpoint-paths"
                          />
                          <span className={styles.help}>{g(lang, 'endpointAccessEndpointsHelp')}</span>
                        </div>

                        <div className={`${styles.field} ${styles.fieldWide}`}>
                          <label className={styles.checkboxRow}>
                            <input
                              type="checkbox"
                              className={styles.checkbox}
                              checked={draft.denyUngovernedSpecialPaths}
                              onChange={(event) =>
                                setDraft((current) => ({
                                  ...current,
                                  denyUngovernedSpecialPaths: event.target.checked,
                                }))
                              }
                              disabled={disabled || draft.endpointMode === 'none'}
                              data-testid="global-deny-ungoverned"
                            />
                            <span>{g(lang, 'endpointAccessDenyUngoverned')}</span>
                          </label>
                          <span className={styles.help}>{g(lang, 'endpointAccessDenyUngovernedHelp')}</span>
                          <ul className={styles.inlineList} data-testid="global-ungoverned-paths">
                            {UNGOVERNED_SPECIAL_PATHS.map((path) => (
                              <li key={path} className={styles.chip}>
                                {path}
                              </li>
                            ))}
                          </ul>
                        </div>
                      </div>
                    </div>
                  </div>

                  <div className={styles.collapsible} data-testid="global-schedule-section">
                    <div className={styles.collapsibleSummary}>{g(lang, 'globalScheduleAccess')}</div>
                    <div className={styles.collapsibleBody}>
                      <div className={styles.formGrid}>
                        <div className={styles.field}>
                          <label className={styles.label} htmlFor="global-schedule-mode">
                            {g(lang, 'scheduleAccessMode')}
                          </label>
                          <select
                            id="global-schedule-mode"
                            className={styles.select}
                            value={draft.schedule.mode}
                            onChange={(event) =>
                              setDraft((current) => ({
                                ...current,
                                schedule: {
                                  ...current.schedule,
                                  mode: event.target.value as AccessModeChoice,
                                  windows:
                                    current.schedule.windows.length > 0
                                      ? current.schedule.windows
                                      : [emptyGlobalScheduleWindow()],
                                },
                              }))
                            }
                            disabled={disabled}
                            data-testid="global-schedule-mode"
                          >
                            <option value="none">{g(lang, 'none')}</option>
                            <option value="allowlist">{g(lang, 'scheduleAccessAllowlist')}</option>
                            <option value="denylist">{g(lang, 'scheduleAccessDenylist')}</option>
                          </select>
                        </div>

                        <div className={styles.field}>
                          <label className={styles.label} htmlFor="global-schedule-timezone">
                            {g(lang, 'scheduleAccessTimezone')}
                          </label>
                          <input
                            id="global-schedule-timezone"
                            className={styles.input}
                            value={draft.schedule.timezone}
                            placeholder={g(lang, 'scheduleAccessTimezonePlaceholder')}
                            onChange={(event) =>
                              setDraft((current) => ({
                                ...current,
                                schedule: { ...current.schedule, timezone: event.target.value },
                              }))
                            }
                            disabled={disabled || draft.schedule.mode === 'none'}
                            data-testid="global-schedule-timezone"
                          />
                          <span className={styles.help}>{g(lang, 'scheduleAccessTimezoneHelp')}</span>
                        </div>

                        {draft.schedule.mode !== 'none' && (
                          <div className={`${styles.field} ${styles.fieldWide}`}>
                            <span className={styles.label}>{g(lang, 'scheduleAccessWindows')}</span>
                            <span className={styles.help}>
                              {g(lang, 'scheduleAccessCrossMidnightHint')}
                            </span>
                            {draft.schedule.windows.map((window, index) => {
                              const parsedStart = parseScheduleTime(window.startTime, {
                                min: 0,
                                max: MAX_SCHEDULE_START_MINUTE,
                              });
                              const parsedEnd = parseScheduleTime(window.endTime, {
                                min: MIN_SCHEDULE_END_MINUTE,
                                max: MAX_SCHEDULE_END_MINUTE,
                              });
                              const crossMidnight =
                                parsedStart !== null && parsedEnd !== null && parsedStart > parsedEnd;
                              return (
                                <div
                                  key={window.key}
                                  className={styles.ruleRow}
                                  data-testid={`global-schedule-window-${index}`}
                                >
                                  <div className={styles.ruleRowHeader}>
                                    <span className={styles.ruleRowTitle}>
                                      {g(lang, 'scheduleAccessWindowLabel', { index: index + 1 })}
                                      {crossMidnight && (
                                        <>
                                          {' '}
                                          <span
                                            className={`${styles.badge} ${styles.badgeInfo}`}
                                            data-testid={`global-schedule-window-cross-midnight-${index}`}
                                          >
                                            {g(lang, 'scheduleAccessCrossMidnightBadge')}
                                          </span>
                                        </>
                                      )}
                                    </span>
                                    <Button
                                      type="button"
                                      variant="ghost"
                                      size="xs"
                                      disabled={disabled || draft.schedule.windows.length <= 1}
                                      data-testid={`global-schedule-window-remove-${index}`}
                                      onClick={() =>
                                        setDraft((current) => ({
                                          ...current,
                                          schedule: {
                                            ...current.schedule,
                                            windows: current.schedule.windows.filter(
                                              (item) => item.key !== window.key
                                            ),
                                          },
                                        }))
                                      }
                                    >
                                      {g(lang, 'scheduleAccessRemoveWindow')}
                                    </Button>
                                  </div>
                                  <div className={`${styles.field} ${styles.fieldWide}`}>
                                    <span className={styles.label}>
                                      {g(lang, 'scheduleAccessDays')}
                                    </span>
                                    <div className={styles.badgeRow}>
                                      {[0, 1, 2, 3, 4, 5, 6].map((day) => (
                                        <label key={day} className={styles.checkboxRow}>
                                          <input
                                            type="checkbox"
                                            className={styles.checkbox}
                                            checked={window.days.includes(day)}
                                            disabled={disabled}
                                            data-testid={`global-schedule-window-${index}-day-${day}`}
                                            onChange={(event) => {
                                              const nextDays = event.target.checked
                                                ? normalizeScheduleDays([...window.days, day])
                                                : window.days.filter((item) => item !== day);
                                              setDraft((current) => ({
                                                ...current,
                                                schedule: {
                                                  ...current.schedule,
                                                  windows: current.schedule.windows.map((item) =>
                                                    item.key === window.key
                                                      ? { ...item, days: nextDays }
                                                      : item
                                                  ),
                                                },
                                              }));
                                            }}
                                          />
                                          <span>{g(lang, governanceWeekdayKey(day))}</span>
                                        </label>
                                      ))}
                                    </div>
                                  </div>
                                  <div className={styles.field}>
                                    <label
                                      className={styles.label}
                                      htmlFor={`global-schedule-start-${index}`}
                                    >
                                      {g(lang, 'scheduleAccessStartTime')}
                                    </label>
                                    <input
                                      id={`global-schedule-start-${index}`}
                                      className={styles.input}
                                      value={window.startTime}
                                      placeholder="09:00"
                                      disabled={disabled}
                                      data-testid={`global-schedule-window-${index}-start`}
                                      onChange={(event) =>
                                        setDraft((current) => ({
                                          ...current,
                                          schedule: {
                                            ...current.schedule,
                                            windows: current.schedule.windows.map((item) =>
                                              item.key === window.key
                                                ? { ...item, startTime: event.target.value }
                                                : item
                                            ),
                                          },
                                        }))
                                      }
                                    />
                                  </div>
                                  <div className={styles.field}>
                                    <label
                                      className={styles.label}
                                      htmlFor={`global-schedule-end-${index}`}
                                    >
                                      {g(lang, 'scheduleAccessEndTime')}
                                    </label>
                                    <input
                                      id={`global-schedule-end-${index}`}
                                      className={styles.input}
                                      value={window.endTime}
                                      placeholder="18:00"
                                      disabled={disabled}
                                      data-testid={`global-schedule-window-${index}-end`}
                                      onChange={(event) =>
                                        setDraft((current) => ({
                                          ...current,
                                          schedule: {
                                            ...current.schedule,
                                            windows: current.schedule.windows.map((item) =>
                                              item.key === window.key
                                                ? { ...item, endTime: event.target.value }
                                                : item
                                            ),
                                          },
                                        }))
                                      }
                                    />
                                  </div>
                                </div>
                              );
                            })}
                            <div>
                              <Button
                                type="button"
                                variant="secondary"
                                size="sm"
                                disabled={
                                  disabled || draft.schedule.windows.length >= MAX_SCHEDULE_WINDOWS
                                }
                                data-testid="global-schedule-add-window"
                                onClick={() =>
                                  setDraft((current) => ({
                                    ...current,
                                    schedule: {
                                      ...current.schedule,
                                      windows: [
                                        ...current.schedule.windows,
                                        emptyGlobalScheduleWindow(),
                                      ],
                                    },
                                  }))
                                }
                              >
                                {g(lang, 'scheduleAccessAddWindow')}
                              </Button>
                            </div>
                          </div>
                        )}
                      </div>
                    </div>
                  </div>

                  <div className={styles.collapsible} data-testid="global-anomaly-ip-ban-section">
                    <div className={styles.collapsibleSummary}>{g(lang, 'globalAnomalyIpBan')}</div>
                    <div className={styles.collapsibleBody}>
                      <div className={styles.ruleRowHeader}>
                        <label className={styles.checkboxRow}>
                          <input
                            type="checkbox"
                            className={styles.checkbox}
                            checked={draft.anomalyIpBan.enabled}
                            onChange={(event) => {
                              setFormError('');
                              setDraft((current) => ({
                                ...current,
                                anomalyIpBan: {
                                  ...current.anomalyIpBan,
                                  enabled: event.target.checked,
                                },
                              }));
                            }}
                            disabled={disabled}
                            data-testid="global-anomaly-ip-ban-enabled"
                          />
                          <span>{g(lang, 'anomalyIpBanEnable')}</span>
                        </label>
                        {draft.anomalyIpBan.persisted && (
                          <Button
                            type="button"
                            variant="secondary"
                            size="sm"
                            onClick={() => {
                              setFormError('');
                              setDraft((current) => ({
                                ...current,
                                anomalyIpBan: {
                                  persisted: false,
                                  enabled: false,
                                  failureThreshold: '10',
                                  windowSeconds: '60',
                                  banDurationSeconds: '300',
                                  maxTrackedIps: '',
                                  exemptCidrsText: '',
                                },
                              }));
                            }}
                            disabled={disabled}
                            data-testid="global-anomaly-ip-ban-clear"
                          >
                            {globalCopy(lang, 'anomalyIpBanClear')}
                          </Button>
                        )}
                      </div>
                      <p className={styles.sectionHelp} data-testid="global-anomaly-proxy-note">
                        {g(lang, 'anomalyIpBanTrustedProxyNote')}
                      </p>
                      <div
                        className={`${styles.formGrid}${
                          !draft.anomalyIpBan.enabled && !draft.anomalyIpBan.persisted
                            ? ` ${styles.disabledGroup}`
                            : ''
                        }`}
                      >
                        <div className={styles.field}>
                          <label className={styles.label} htmlFor="global-anomaly-threshold">
                            {g(lang, 'anomalyIpBanFailureThreshold')}
                          </label>
                          <input
                            id="global-anomaly-threshold"
                            className={styles.input}
                            type="number"
                            min={MIN_ANOMALY_FAILURE_THRESHOLD}
                            max={MAX_ANOMALY_FAILURE_THRESHOLD}
                            value={draft.anomalyIpBan.failureThreshold}
                            onChange={(event) =>
                              setDraft((current) => ({
                                ...current,
                                anomalyIpBan: {
                                  ...current.anomalyIpBan,
                                  failureThreshold: event.target.value,
                                },
                              }))
                            }
                            disabled={disabled || (!draft.anomalyIpBan.enabled && !draft.anomalyIpBan.persisted)}
                            data-testid="global-anomaly-failure-threshold"
                          />
                        </div>
                        <div className={styles.field}>
                          <label className={styles.label} htmlFor="global-anomaly-window">
                            {g(lang, 'anomalyIpBanWindowSeconds')}
                          </label>
                          <input
                            id="global-anomaly-window"
                            className={styles.input}
                            type="number"
                            min={MIN_ANOMALY_WINDOW_SECONDS}
                            max={MAX_ANOMALY_WINDOW_SECONDS}
                            value={draft.anomalyIpBan.windowSeconds}
                            onChange={(event) =>
                              setDraft((current) => ({
                                ...current,
                                anomalyIpBan: {
                                  ...current.anomalyIpBan,
                                  windowSeconds: event.target.value,
                                },
                              }))
                            }
                            disabled={disabled || (!draft.anomalyIpBan.enabled && !draft.anomalyIpBan.persisted)}
                            data-testid="global-anomaly-window-seconds"
                          />
                        </div>
                        <div className={styles.field}>
                          <label className={styles.label} htmlFor="global-anomaly-duration">
                            {g(lang, 'anomalyIpBanDurationSeconds')}
                          </label>
                          <input
                            id="global-anomaly-duration"
                            className={styles.input}
                            type="number"
                            min={MIN_ANOMALY_BAN_DURATION_SECONDS}
                            max={MAX_ANOMALY_BAN_DURATION_SECONDS}
                            value={draft.anomalyIpBan.banDurationSeconds}
                            onChange={(event) =>
                              setDraft((current) => ({
                                ...current,
                                anomalyIpBan: {
                                  ...current.anomalyIpBan,
                                  banDurationSeconds: event.target.value,
                                },
                              }))
                            }
                            disabled={disabled || (!draft.anomalyIpBan.enabled && !draft.anomalyIpBan.persisted)}
                            data-testid="global-anomaly-ban-duration-seconds"
                          />
                        </div>
                        <div className={styles.field}>
                          <label className={styles.label} htmlFor="global-anomaly-max-ips">
                            {g(lang, 'anomalyIpBanMaxTrackedIps')}
                          </label>
                          <input
                            id="global-anomaly-max-ips"
                            className={styles.input}
                            type="number"
                            min={0}
                            max={MAX_ANOMALY_MAX_TRACKED_IPS}
                            value={draft.anomalyIpBan.maxTrackedIps}
                            onChange={(event) =>
                              setDraft((current) => ({
                                ...current,
                                anomalyIpBan: {
                                  ...current.anomalyIpBan,
                                  maxTrackedIps: event.target.value,
                                },
                              }))
                            }
                            disabled={disabled || (!draft.anomalyIpBan.enabled && !draft.anomalyIpBan.persisted)}
                            data-testid="global-anomaly-max-tracked-ips"
                          />
                          <span className={styles.help}>{g(lang, 'anomalyIpBanMaxTrackedIpsHelp')}</span>
                        </div>
                        <div className={`${styles.field} ${styles.fieldWide}`}>
                          <label className={styles.label} htmlFor="global-anomaly-exempt-cidrs">
                            {g(lang, 'anomalyIpBanExemptCidrs')}
                          </label>
                          <textarea
                            id="global-anomaly-exempt-cidrs"
                            className={styles.textarea}
                            value={draft.anomalyIpBan.exemptCidrsText}
                            onChange={(event) =>
                              setDraft((current) => ({
                                ...current,
                                anomalyIpBan: {
                                  ...current.anomalyIpBan,
                                  exemptCidrsText: event.target.value,
                                },
                              }))
                            }
                            disabled={disabled || (!draft.anomalyIpBan.enabled && !draft.anomalyIpBan.persisted)}
                            data-testid="global-anomaly-exempt-cidrs"
                          />
                          <span className={styles.help}>{g(lang, 'anomalyIpBanExemptCidrsHelp')}</span>
                        </div>
                      </div>
                    </div>
                  </div>
                </section>

                <section className={styles.section}>
                  <label className={styles.checkboxRow}>
                    <input
                      type="checkbox"
                      className={styles.checkbox}
                      checked={draft.trafficEnabled}
                      onChange={(event) =>
                        setDraft((current) => ({
                          ...current,
                          trafficEnabled: event.target.checked,
                        }))
                      }
                      disabled={disabled}
                      data-testid="global-traffic-enable"
                    />
                    <span className={styles.sectionTitle}>{g(lang, 'globalTrafficEnable')}</span>
                  </label>
                  <p className={styles.sectionHelp}>{g(lang, 'globalTrafficZeroNote')}</p>
                  <p className={styles.sectionHelp}>{g(lang, 'trafficQueueHelp')}</p>
                  <div
                    className={`${styles.formGrid}${
                      !draft.trafficEnabled ? ` ${styles.disabledGroup}` : ''
                    }`}
                  >
                    {TRAFFIC_FIELDS.map((field) => (
                      <div key={field.key} className={styles.field}>
                        <label className={styles.label} htmlFor={`global-traffic-${field.key}`}>
                          {g(lang, field.labelKey)}
                        </label>
                        <input
                          id={`global-traffic-${field.key}`}
                          className={styles.input}
                          type="number"
                          min={0}
                          value={draft.traffic[field.key]}
                          onChange={(event) => updateTraffic(field.key, event.target.value)}
                          disabled={disabled || !draft.trafficEnabled}
                          data-testid={`global-traffic-${field.key}`}
                        />
                      </div>
                    ))}
                  </div>
                </section>

                <div className={styles.cardFooter}>
                  <Button
                    type="button"
                    variant="ghost"
                    size="sm"
                    onClick={() => {
                      setFormError('');
                      setNotice('');
                      setDraft(draftFromConfig(config));
                    }}
                    disabled={disabled}
                  >
                    {g(lang, 'cancel')}
                  </Button>
                  <Button
                    type="submit"
                    variant="primary"
                    size="sm"
                    loading={saving}
                    disabled={readOnly}
                    data-testid="global-save"
                  >
                    {g(lang, 'save')}
                  </Button>
                </div>
              </form>

              <section className={styles.section}>
                <h3 className={styles.sectionTitle}>{g(lang, 'restoreEpochTitle')}</h3>
                <p className={styles.sectionHelp}>{g(lang, 'restoreEpochHelp')}</p>
                <div className={styles.dangerZone} data-testid="restore-epoch-zone">
                  <p className={styles.dangerHelp} data-testid="restore-epoch-contract-note">
                    {globalCopy(lang, 'restoreEpochContractNote')}
                  </p>
                  <div className={styles.detailGrid}>
                    <div className={styles.detailItem}>
                      <span className={styles.detailLabel}>{g(lang, 'restoreEpochCurrent')}</span>
                      <span className={styles.detailValue} data-testid="restore-epoch-current">
                        {currentEpoch !== undefined ? currentEpoch : '—'}
                      </span>
                    </div>
                    <div className={styles.detailItem}>
                      <span className={styles.detailLabel}>{g(lang, 'statusRevision')}</span>
                      <span className={styles.detailValue} data-testid="restore-epoch-revision">
                        {governanceRevision !== undefined ? governanceRevision : '—'}
                      </span>
                    </div>
                  </div>
                  {restoreResult && (
                    <div className={styles.detailGrid} data-testid="restore-epoch-result">
                      <div className={styles.detailItem}>
                        <span className={styles.detailLabel}>{g(lang, 'statusEnforcement')}</span>
                        <span className={styles.detailValue} data-testid="restore-epoch-result-status">
                          {(() => {
                            const meta = restoreEnforcementStatusMeta(restoreResult.enforcementStatus);
                            return (
                              <span
                                className={`${styles.badge}${meta.badgeClass ? ` ${meta.badgeClass}` : ''}`}
                              >
                                {g(lang, meta.key)}
                              </span>
                            );
                          })()}
                        </span>
                      </div>
                    </div>
                  )}
                  <div className={styles.dangerActions}>
                    <Button
                      type="button"
                      variant="danger"
                      size="sm"
                      onClick={openRestoreModal}
                      disabled={readOnly}
                      data-testid="restore-epoch-open"
                    >
                      {g(lang, 'restoreEpochConfirm')}
                    </Button>
                  </div>
                </div>
              </section>
            </>
          ) : null}
        </div>
      </div>

      <Modal
        open={restoreOpen}
        title={g(lang, 'restoreEpochWarningTitle')}
        onClose={() => {
          if (!restoreBusy) setRestoreOpen(false);
        }}
        width={540}
        closeDisabled={restoreBusy}
        footer={
          <>
            <Button
              type="button"
              variant="ghost"
              size="sm"
              onClick={() => setRestoreOpen(false)}
              disabled={restoreBusy}
            >
              {g(lang, 'cancel')}
            </Button>
            <Button
              type="button"
              variant="danger"
              size="sm"
              onClick={() => void confirmRestoreEpoch()}
              loading={restoreBusy}
              disabled={restoreBusy}
              data-testid="restore-epoch-confirm"
            >
              {g(lang, 'restoreEpochConfirm')}
            </Button>
          </>
        }
      >
        <div className={styles.modalBody} data-testid="restore-epoch-modal">
          <div className={`${styles.banner} ${styles.bannerWarning}`}>
            <div className={styles.bannerBody}>
              <p className={styles.bannerText}>{globalCopy(lang, 'restoreEpochContractNote')}</p>
            </div>
          </div>
          <p className={styles.help}>
            {g(lang, 'restoreEpochCurrent')}:{' '}
            <strong>{currentEpoch !== undefined ? currentEpoch : '—'}</strong>
          </p>
          <div className={styles.field}>
            <label className={styles.label} htmlFor="restore-min-epoch">
              {g(lang, 'restoreEpochMinLabel')}
            </label>
            <input
              id="restore-min-epoch"
              className={styles.input}
              type="number"
              min={minimumAllowedEpoch}
              value={restoreMinEpoch}
              onChange={(event) => setRestoreMinEpoch(event.target.value)}
              disabled={restoreBusy}
              data-testid="restore-epoch-min-input"
            />
            <span className={styles.help}>{g(lang, 'restoreEpochMinHelp')}</span>
          </div>
          {restoreError && (
            <p className={styles.fieldError} role="alert" data-testid="restore-epoch-error">
              {restoreError}
            </p>
          )}
          <label className={styles.checkboxRow}>
            <input
              type="checkbox"
              className={styles.checkbox}
              checked={restoreAck}
              onChange={(event) => setRestoreAck(event.target.checked)}
              disabled={restoreBusy}
              data-testid="restore-epoch-ack"
            />
            <span>{globalCopy(lang, 'restoreEpochAckLabel')}</span>
          </label>
        </div>
      </Modal>
    </div>
  );
}
