import { useCallback, useEffect, useId, useMemo, useRef, useState, type FormEvent, type ReactNode } from 'react';
import { MetricSummaryGrid, type MetricSummaryCardProps } from '@/components/common/MetricSummaryCard';
import { PageControlBar } from '@/components/common/PageControlBar';
import { SectionActionFooter } from '@/components/common/SectionActionFooter';
import { DrawerNotice } from '@/components/common/WorkspaceDrawer';
import { Button } from '@/components/ui/Button';
import { Card } from '@/components/ui/Card';
import { Input } from '@/components/ui/Input';
import { LoadingSpinner } from '@/components/ui/LoadingSpinner';
import { Modal } from '@/components/ui/Modal';
import { Select, type SelectOption } from '@/components/ui/Select';
import { SelectionCheckbox } from '@/components/ui/SelectionCheckbox';
import { ToggleSwitch } from '@/components/ui/ToggleSwitch';
import { IconInfo, IconRefreshCw, IconTriangleAlert } from '@/components/ui/icons';
import { useNotificationStore } from '@/stores/useNotificationStore';
import {
  governanceText as g,
  governanceWatermarkHelpKey,
  governanceWatermarkKey,
} from '../../i18n/governanceWorkspace';
import {
  formatGovernanceError,
  type AnomalyIPBanView,
  type EndpointAccessView,
  type GlobalAccessInput,
  type GlobalConfigView,
  type GlobalTrafficSpec,
  type GovernanceApi,
  type GovernanceStatusView,
  type IPAccessView,
  type RestoreEpochView,
  type ScheduleAccessView,
} from '../governanceApi';
import { PublicApiError } from '../publicApi';
import {
  AccessRulesEditor,
  accessViewsToDraft,
  validateAndBuildAccessRules,
  type AccessRulesDraft,
} from './components/AccessRulesEditor';
import { CollapsibleSection } from './components/GovernanceStatusPrimitives';
import { formatDurationMs } from './governanceFormat';
import {
  anomalyHumanToSeconds,
  bytesToHuman,
  formatTimestampCompact,
  humanBytesToBytes,
  isValidCidrOrIp,
  msToSecondsInput,
  parseSecondsToMs,
  secondsToAnomalyHuman,
  type AnomalyDurationUnit,
  type ByteUnit,
} from './governanceIntent';
import {
  MAX_ANOMALY_BAN_DURATION_SECONDS,
  MAX_ANOMALY_EXEMPT_CIDRS,
  MAX_ANOMALY_FAILURE_THRESHOLD,
  MAX_ANOMALY_MAX_TRACKED_IPS,
  MAX_ANOMALY_WINDOW_SECONDS,
  MAX_GLOBAL_QUEUE_DEPTH,
  MAX_QUEUE_TIMEOUT_MS,
  MAX_SAFE_INT32,
  MAX_TRAFFIC_REQUEST_BODY_BYTES,
  MIN_ANOMALY_BAN_DURATION_SECONDS,
  MIN_ANOMALY_FAILURE_THRESHOLD,
  MIN_ANOMALY_MAX_TRACKED_IPS,
  MIN_ANOMALY_WINDOW_SECONDS,
  parseStrictSafeInt,
} from './governanceNumeric';
import styles from './governance.module.scss';

export interface GlobalGovernancePanelProps {
  api: GovernanceApi;
  lang: string;
  readOnly: boolean;
  status?: GovernanceStatusView | null;
  onStatusRefreshNeeded?: () => void;
  onDataChanged?: () => void;
  onDirtyChange?: (dirty: boolean) => void;
  refreshTrigger?: number;
  workspaceBarLeading?: ReactNode;
  workspaceBarActions?: ReactNode;
  hideRefreshButton?: boolean;
}

interface GlobalTrafficFormDraft {
  globalRpm: string;
  globalBurst: string;
  globalRps: string;
  globalRpsBurst: string;
  ipRpm: string;
  ipBurst: string;
  ipRps: string;
  ipRpsBurst: string;
  ipMaxConcurrent: string;
  invalidKeyRpm: string;
  invalidKeyBurst: string;
  maxConcurrentRequests: string;
  maxWsConnections: string;
  bodyAmount: string;
  bodyUnit: ByteUnit;
  queueMaxDepth: string;
  queueTimeoutSec: string;
}

interface AnomalyFormDraft {
  persisted: boolean;
  ruleId?: string;
  enabled: boolean;
  failureThreshold: string;
  windowAmount: string;
  windowUnit: AnomalyDurationUnit;
  banAmount: string;
  banUnit: AnomalyDurationUnit;
  maxTrackedIps: string;
  exemptCidrsText: string;
}

interface GlobalFormDraft {
  traffic: GlobalTrafficFormDraft;
  access: AccessRulesDraft;
  anomaly: AnomalyFormDraft;
}

const ACCESS_ERROR_KEYS: Record<string, true> = {
  ipAccess: true,
  endpointProtocols: true,
  endpointPaths: true,
  scheduleTimezone: true,
  scheduleWindows: true,
  modelAccess: true,
};

function numToText(value: number | undefined): string {
  if (value === undefined || !Number.isFinite(value) || value <= 0) return '';
  return String(value);
}

function isPositiveInt(raw: string): boolean {
  const parsed = parseStrictSafeInt(raw, { min: 1, max: MAX_SAFE_INT32 });
  return parsed !== undefined && !Number.isNaN(parsed);
}

function draftFromConfig(config: GlobalConfigView | null): GlobalFormDraft {
  const traffic = config?.globalTraffic;
  const body =
    traffic?.maxRequestBodyBytes && traffic.maxRequestBodyBytes > 0
      ? bytesToHuman(traffic.maxRequestBodyBytes)
      : { amount: '', unit: 'MB' as ByteUnit };

  const anomaly = config?.globalAccess?.anomalyIpBan;
  const windowHuman = anomaly
    ? secondsToAnomalyHuman(anomaly.windowSeconds)
    : { amount: '1', unit: 'minute' as AnomalyDurationUnit };
  const banHuman = anomaly
    ? secondsToAnomalyHuman(anomaly.banDurationSeconds)
    : { amount: '5', unit: 'minute' as AnomalyDurationUnit };

  return {
    traffic: {
      globalRpm: numToText(traffic?.globalRpm),
      globalBurst: numToText(traffic?.globalBurst),
      globalRps: numToText(traffic?.globalRps),
      globalRpsBurst: numToText(traffic?.globalRpsBurst),
      ipRpm: numToText(traffic?.ipRpm),
      ipBurst: numToText(traffic?.ipBurst),
      ipRps: numToText(traffic?.ipRps),
      ipRpsBurst: numToText(traffic?.ipRpsBurst),
      ipMaxConcurrent: numToText(traffic?.ipMaxConcurrent),
      invalidKeyRpm: numToText(traffic?.invalidKeyRpm),
      invalidKeyBurst: numToText(traffic?.invalidKeyBurst),
      maxConcurrentRequests: numToText(traffic?.maxConcurrentRequests),
      maxWsConnections: numToText(traffic?.maxWsConnections),
      bodyAmount: body.amount,
      bodyUnit: body.unit,
      queueMaxDepth: numToText(traffic?.queueMaxDepth),
      queueTimeoutSec:
        traffic?.queueTimeoutMs && traffic.queueTimeoutMs > 0
          ? msToSecondsInput(traffic.queueTimeoutMs)
          : '',
    },
    access: accessViewsToDraft(config?.globalAccess ?? {}),
    anomaly: anomaly
      ? {
          persisted: true,
          ...(anomaly.ruleId ? { ruleId: anomaly.ruleId } : {}),
          enabled: anomaly.enabled,
          failureThreshold: String(anomaly.failureThreshold),
          windowAmount: windowHuman.amount,
          windowUnit: windowHuman.unit,
          banAmount: banHuman.amount,
          banUnit: banHuman.unit,
          maxTrackedIps: numToText(anomaly.maxTrackedIps),
          exemptCidrsText: (anomaly.exemptCidrs ?? []).join('\n'),
        }
      : {
          persisted: false,
          enabled: false,
          failureThreshold: '10',
          windowAmount: '1',
          windowUnit: 'minute',
          banAmount: '5',
          banUnit: 'minute',
          maxTrackedIps: '',
          exemptCidrsText: '',
        },
  };
}

function serializeGlobalDraft(draft: GlobalFormDraft): string {
  return JSON.stringify({
    traffic: {
      globalRpm: draft.traffic.globalRpm.trim(),
      globalBurst: draft.traffic.globalBurst.trim(),
      globalRps: draft.traffic.globalRps.trim(),
      globalRpsBurst: draft.traffic.globalRpsBurst.trim(),
      ipRpm: draft.traffic.ipRpm.trim(),
      ipBurst: draft.traffic.ipBurst.trim(),
      ipRps: draft.traffic.ipRps.trim(),
      ipRpsBurst: draft.traffic.ipRpsBurst.trim(),
      ipMaxConcurrent: draft.traffic.ipMaxConcurrent.trim(),
      invalidKeyRpm: draft.traffic.invalidKeyRpm.trim(),
      invalidKeyBurst: draft.traffic.invalidKeyBurst.trim(),
      maxConcurrentRequests: draft.traffic.maxConcurrentRequests.trim(),
      maxWsConnections: draft.traffic.maxWsConnections.trim(),
      bodyAmount: draft.traffic.bodyAmount.trim(),
      bodyUnit: draft.traffic.bodyAmount.trim() ? draft.traffic.bodyUnit : 'MB',
      queueMaxDepth: draft.traffic.queueMaxDepth.trim(),
      queueTimeoutSec: draft.traffic.queueTimeoutSec.trim(),
    },
    access: {
      ipMode: draft.access.ipMode,
      cidrsText: draft.access.ipMode === 'none' ? '' : draft.access.cidrsText,
      endpointMode: draft.access.endpointMode,
      protocols: draft.access.endpointMode === 'none' ? [] : [...draft.access.protocols].sort(),
      endpointsText: draft.access.endpointMode === 'none' ? '' : draft.access.endpointsText,
      denyUngovernedSpecialPaths:
        draft.access.endpointMode === 'none' ? false : draft.access.denyUngovernedSpecialPaths,
      scheduleMode: draft.access.scheduleMode,
      scheduleTimezone:
        draft.access.scheduleMode === 'none' ? '' : draft.access.scheduleTimezone.trim(),
      scheduleWindows:
        draft.access.scheduleMode === 'none'
          ? []
          : draft.access.scheduleWindows.map((win) => ({
              days: win.days,
              startTime: win.startTime,
              endTime: win.endTime,
            })),
    },
    anomaly:
      !draft.anomaly.enabled && !draft.anomaly.persisted
        ? null
        : {
            enabled: draft.anomaly.enabled,
            failureThreshold: draft.anomaly.failureThreshold.trim(),
            windowAmount: draft.anomaly.windowAmount.trim(),
            windowUnit: draft.anomaly.windowUnit,
            banAmount: draft.anomaly.banAmount.trim(),
            banUnit: draft.anomaly.banUnit,
            maxTrackedIps: draft.anomaly.maxTrackedIps.trim(),
            exemptCidrsText: draft.anomaly.exemptCidrsText,
          },
  });
}

function attachRuleId<T extends { ruleId?: string }>(
  next: T | undefined,
  originalRuleId: string | undefined
): T | undefined {
  if (!next) return undefined;
  return originalRuleId ? { ...next, ruleId: originalRuleId } : next;
}

function validateAndBuildGlobalConfig(
  draft: GlobalFormDraft,
  originalConfig: GlobalConfigView | null,
  lang: string
): {
  globalAccess?: GlobalAccessInput;
  globalTraffic?: GlobalTrafficSpec;
  errors: Record<string, string>;
  firstError?: string;
} {
  const errors: Record<string, string> = {};
  let firstError: string | undefined;

  const setError = (key: string, message: string) => {
    errors[key] = message;
    if (!firstError) firstError = message;
  };

  const parseIntField = (
    raw: string,
    key: string,
    max: number,
    errorMessage?: string
  ): number | undefined => {
    const parsed = parseStrictSafeInt(raw, { min: 0, max });
    if (typeof parsed === 'number' && Number.isNaN(parsed)) {
      setError(key, errorMessage ?? g(lang, 'errorInvalidRequestGeneric'));
      return undefined;
    }
    return parsed !== undefined && parsed > 0 ? parsed : undefined;
  };

  const globalRpm = parseIntField(draft.traffic.globalRpm, 'globalRpm', MAX_SAFE_INT32);
  const globalBurst = parseIntField(draft.traffic.globalBurst, 'globalBurst', MAX_SAFE_INT32);
  const globalRps = parseIntField(draft.traffic.globalRps, 'globalRps', MAX_SAFE_INT32);
  const globalRpsBurst = parseIntField(
    draft.traffic.globalRpsBurst,
    'globalRpsBurst',
    MAX_SAFE_INT32
  );
  const ipRpm = parseIntField(draft.traffic.ipRpm, 'ipRpm', MAX_SAFE_INT32);
  const ipBurst = parseIntField(draft.traffic.ipBurst, 'ipBurst', MAX_SAFE_INT32);
  const ipRps = parseIntField(draft.traffic.ipRps, 'ipRps', MAX_SAFE_INT32);
  const ipRpsBurst = parseIntField(draft.traffic.ipRpsBurst, 'ipRpsBurst', MAX_SAFE_INT32);
  const ipMaxConcurrent = parseIntField(
    draft.traffic.ipMaxConcurrent,
    'ipMaxConcurrent',
    MAX_SAFE_INT32
  );
  const invalidKeyRpm = parseIntField(
    draft.traffic.invalidKeyRpm,
    'invalidKeyRpm',
    MAX_SAFE_INT32
  );
  const invalidKeyBurst = parseIntField(
    draft.traffic.invalidKeyBurst,
    'invalidKeyBurst',
    MAX_SAFE_INT32
  );
  const maxConcurrentRequests = parseIntField(
    draft.traffic.maxConcurrentRequests,
    'maxConcurrentRequests',
    MAX_SAFE_INT32
  );
  const maxWsConnections = parseIntField(
    draft.traffic.maxWsConnections,
    'maxWsConnections',
    MAX_SAFE_INT32
  );

  const trimmedBodyAmount = draft.traffic.bodyAmount.trim();
  const bodyBytes =
    trimmedBodyAmount === '' || trimmedBodyAmount === '0'
      ? undefined
      : humanBytesToBytes(trimmedBodyAmount, draft.traffic.bodyUnit);
  if (typeof bodyBytes === 'number' && Number.isNaN(bodyBytes)) {
    setError('bodyAmount', g(lang, 'uxBodyLimitError'));
  } else if (bodyBytes !== undefined && bodyBytes > MAX_TRAFFIC_REQUEST_BODY_BYTES) {
    setError('bodyAmount', g(lang, 'uxBodyLimitError'));
  }

  const queueMaxDepth = parseIntField(
    draft.traffic.queueMaxDepth,
    'queueMaxDepth',
    MAX_GLOBAL_QUEUE_DEPTH,
    g(lang, 'trafficQueueDepthRangeError', { max: MAX_GLOBAL_QUEUE_DEPTH })
  );
  const trimmedQueueTimeout = draft.traffic.queueTimeoutSec.trim();
  const queueTimeoutMs =
    trimmedQueueTimeout === '' || trimmedQueueTimeout === '0'
      ? undefined
      : parseSecondsToMs(trimmedQueueTimeout, {
          minMs: 1,
          maxMs: MAX_QUEUE_TIMEOUT_MS,
        });
  if (typeof queueTimeoutMs === 'number' && Number.isNaN(queueTimeoutMs)) {
    setError('queueTimeoutSec', g(lang, 'uxQueueTimeoutSecError'));
  }

  if (globalBurst !== undefined && globalRpm === undefined) {
    setError('globalBurst', g(lang, 'trafficBurstRequiresRpm'));
  }
  if (globalRpsBurst !== undefined && globalRps === undefined) {
    setError('globalRpsBurst', g(lang, 'trafficRpsBurstRequiresRps'));
  }
  if (ipBurst !== undefined && ipRpm === undefined) {
    setError('ipBurst', g(lang, 'trafficBurstRequiresRpm'));
  }
  if (ipRpsBurst !== undefined && ipRps === undefined) {
    setError('ipRpsBurst', g(lang, 'trafficRpsBurstRequiresRps'));
  }
  if (invalidKeyBurst !== undefined && invalidKeyRpm === undefined) {
    setError('invalidKeyBurst', g(lang, 'trafficBurstRequiresRpm'));
  }

  const hasQueueDepth = queueMaxDepth !== undefined;
  const hasQueueTimeout = queueTimeoutMs !== undefined && !Number.isNaN(queueTimeoutMs);
  if (hasQueueDepth !== hasQueueTimeout) {
    const pairMessage = g(lang, 'trafficQueuePairedError');
    if (!hasQueueDepth && !errors.queueMaxDepth) setError('queueMaxDepth', pairMessage);
    if (!hasQueueTimeout && !errors.queueTimeoutSec) setError('queueTimeoutSec', pairMessage);
  }
  if (hasQueueDepth && maxConcurrentRequests === undefined && ipMaxConcurrent === undefined) {
    setError('queueMaxDepth', g(lang, 'globalQueueRequiresConcurrencyError'));
  }

  const spec: GlobalTrafficSpec = {};
  if (globalRpm !== undefined) spec.globalRpm = globalRpm;
  if (globalBurst !== undefined) spec.globalBurst = globalBurst;
  if (globalRps !== undefined) spec.globalRps = globalRps;
  if (globalRpsBurst !== undefined) spec.globalRpsBurst = globalRpsBurst;
  if (ipRpm !== undefined) spec.ipRpm = ipRpm;
  if (ipBurst !== undefined) spec.ipBurst = ipBurst;
  if (ipRps !== undefined) spec.ipRps = ipRps;
  if (ipRpsBurst !== undefined) spec.ipRpsBurst = ipRpsBurst;
  if (ipMaxConcurrent !== undefined) spec.ipMaxConcurrent = ipMaxConcurrent;
  if (invalidKeyRpm !== undefined) spec.invalidKeyRpm = invalidKeyRpm;
  if (invalidKeyBurst !== undefined) spec.invalidKeyBurst = invalidKeyBurst;
  if (maxConcurrentRequests !== undefined) spec.maxConcurrentRequests = maxConcurrentRequests;
  if (maxWsConnections !== undefined) spec.maxWsConnections = maxWsConnections;
  if (bodyBytes !== undefined && !Number.isNaN(bodyBytes)) spec.maxRequestBodyBytes = bodyBytes;
  if (queueMaxDepth !== undefined) spec.queueMaxDepth = queueMaxDepth;
  if (queueTimeoutMs !== undefined && !Number.isNaN(queueTimeoutMs)) {
    spec.queueTimeoutMs = queueTimeoutMs;
  }

  const accessResult = validateAndBuildAccessRules(
    draft.access,
    { includeModel: false, scope: 'global' },
    lang
  );
  Object.assign(errors, accessResult.errors);
  if (!firstError && accessResult.firstError) firstError = accessResult.firstError;

  const originalAccess = originalConfig?.globalAccess;
  const ipAccess: IPAccessView | undefined = attachRuleId(
    accessResult.ipAccess,
    originalAccess?.ipAccess?.ruleId
  );
  const endpointAccess: EndpointAccessView | undefined = attachRuleId(
    accessResult.endpointAccess,
    originalAccess?.endpointAccess?.ruleId
  );
  const scheduleAccess: ScheduleAccessView | undefined = attachRuleId(
    accessResult.scheduleAccess,
    originalAccess?.scheduleAccess?.ruleId
  );

  let anomalyIpBan: AnomalyIPBanView | undefined;
  if (draft.anomaly.enabled || draft.anomaly.persisted) {
    const failureThreshold = parseStrictSafeInt(draft.anomaly.failureThreshold, {
      min: MIN_ANOMALY_FAILURE_THRESHOLD,
      max: MAX_ANOMALY_FAILURE_THRESHOLD,
    });
    if (failureThreshold === undefined || Number.isNaN(failureThreshold)) {
      setError('anomalyFailureThreshold', g(lang, 'anomalyIpBanFailureThresholdError'));
    }

    const windowSeconds = anomalyHumanToSeconds(
      draft.anomaly.windowAmount,
      draft.anomaly.windowUnit
    );
    if (
      windowSeconds === undefined ||
      Number.isNaN(windowSeconds) ||
      windowSeconds < MIN_ANOMALY_WINDOW_SECONDS ||
      windowSeconds > MAX_ANOMALY_WINDOW_SECONDS
    ) {
      setError('anomalyWindow', g(lang, 'anomalyIpBanWindowSecondsError'));
    }

    const banDurationSeconds = anomalyHumanToSeconds(draft.anomaly.banAmount, draft.anomaly.banUnit);
    if (
      banDurationSeconds === undefined ||
      Number.isNaN(banDurationSeconds) ||
      banDurationSeconds < MIN_ANOMALY_BAN_DURATION_SECONDS ||
      banDurationSeconds > MAX_ANOMALY_BAN_DURATION_SECONDS
    ) {
      setError('anomalyBanDuration', g(lang, 'anomalyIpBanDurationSecondsError'));
    }

    let maxTrackedIps: number | undefined;
    if (draft.anomaly.maxTrackedIps.trim() !== '') {
      const parsedTracked = parseStrictSafeInt(draft.anomaly.maxTrackedIps, {
        min: 0,
        max: MAX_ANOMALY_MAX_TRACKED_IPS,
      });
      if (
        parsedTracked === undefined ||
        Number.isNaN(parsedTracked) ||
        (parsedTracked !== 0 && parsedTracked < MIN_ANOMALY_MAX_TRACKED_IPS)
      ) {
        setError('anomalyMaxTrackedIps', g(lang, 'anomalyIpBanMaxTrackedIpsError'));
      } else if (parsedTracked > 0) {
        maxTrackedIps = parsedTracked;
      }
    }

    const exemptCidrs = draft.anomaly.exemptCidrsText
      .split(/\r?\n/)
      .map((line) => line.trim())
      .filter((line) => line.length > 0);
    if (exemptCidrs.length > MAX_ANOMALY_EXEMPT_CIDRS) {
      setError('anomalyExemptCidrs', g(lang, 'anomalyIpBanExemptCidrsError'));
    } else {
      const invalidCidr = exemptCidrs.find((entry) => !isValidCidrOrIp(entry));
      if (invalidCidr) {
        setError('anomalyExemptCidrs', g(lang, 'invalidCidrDetail', { value: invalidCidr }));
      }
    }

    if (
      failureThreshold !== undefined &&
      !Number.isNaN(failureThreshold) &&
      windowSeconds !== undefined &&
      !Number.isNaN(windowSeconds) &&
      banDurationSeconds !== undefined &&
      !Number.isNaN(banDurationSeconds) &&
      !errors.anomalyMaxTrackedIps &&
      !errors.anomalyExemptCidrs
    ) {
      anomalyIpBan = {
        ...(draft.anomaly.ruleId ?? originalAccess?.anomalyIpBan?.ruleId
          ? { ruleId: draft.anomaly.ruleId ?? originalAccess?.anomalyIpBan?.ruleId }
          : {}),
        enabled: draft.anomaly.enabled,
        failureThreshold,
        windowSeconds,
        banDurationSeconds,
        ...(maxTrackedIps ? { maxTrackedIps } : {}),
        ...(exemptCidrs.length > 0 ? { exemptCidrs } : {}),
      };
    }
  }

  const globalTraffic = Object.keys(spec).length > 0 ? spec : undefined;
  const globalAccess: GlobalAccessInput | undefined =
    ipAccess || endpointAccess || scheduleAccess || anomalyIpBan
      ? {
          ...(ipAccess ? { ipAccess } : {}),
          ...(endpointAccess ? { endpointAccess } : {}),
          ...(scheduleAccess ? { scheduleAccess } : {}),
          ...(anomalyIpBan ? { anomalyIpBan } : {}),
        }
      : undefined;

  return { globalAccess, globalTraffic, errors, firstError };
}

export function GlobalGovernancePanel({
  api,
  lang,
  readOnly,
  status,
  onStatusRefreshNeeded,
  onDataChanged,
  onDirtyChange,
  refreshTrigger = 0,
  workspaceBarLeading,
  workspaceBarActions,
  hideRefreshButton = false,
}: GlobalGovernancePanelProps) {
  const formId = useId();
  const restoreFormId = `${formId}-restore-epoch`;
  const bodyUnitSelectId = `${formId}-body-unit`;
  const anomalyWindowUnitSelectId = `${formId}-anomaly-window-unit`;
  const anomalyBanUnitSelectId = `${formId}-anomaly-ban-unit`;
  const exemptCidrsHintId = `${formId}-anomaly-exempt-cidrs-hint`;
  const exemptCidrsErrorId = `${formId}-anomaly-exempt-cidrs-error`;
  const langRef = useRef(lang);
  useEffect(() => {
    langRef.current = lang;
  }, [lang]);
  const mountedRef = useRef(true);
  const loadSeqRef = useRef(0);
  const prevRefreshTriggerRef = useRef(refreshTrigger);
  const onDirtyChangeRef = useRef(onDirtyChange);
  onDirtyChangeRef.current = onDirtyChange;

  const [config, setConfig] = useState<GlobalConfigView | null>(null);
  const [draft, setDraft] = useState<GlobalFormDraft>(() => draftFromConfig(null));
  const [baselineSerialized, setBaselineSerialized] = useState<string>(() =>
    serializeGlobalDraft(draftFromConfig(null))
  );
  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [formError, setFormError] = useState<string | null>(null);
  const [fieldErrors, setFieldErrors] = useState<Record<string, string>>({});
  const [conflictReload, setConflictReload] = useState(false);
  const [saving, setSaving] = useState(false);

  const [maintenanceOpen, setMaintenanceOpen] = useState(false);
  const [restoreOpen, setRestoreOpen] = useState(false);
  const [restoreMinEpoch, setRestoreMinEpoch] = useState('');
  const [restoreAck, setRestoreAck] = useState(false);
  const [restoreError, setRestoreError] = useState<string | null>(null);
  const [restoreBusy, setRestoreBusy] = useState(false);
  const [restoreResult, setRestoreResult] = useState<RestoreEpochView | null>(null);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      loadSeqRef.current += 1;
    };
  }, []);

  const notifyStatusChanged = useCallback(() => {
    onStatusRefreshNeeded?.();
    onDataChanged?.();
  }, [onStatusRefreshNeeded, onDataChanged]);

  const loadConfig = useCallback(async () => {
    const seq = ++loadSeqRef.current;
    setLoading(true);
    setLoadError(null);
    try {
      const next = await api.getGlobalConfig();
      if (!mountedRef.current || loadSeqRef.current !== seq) return;
      const nextDraft = draftFromConfig(next);
      setConfig(next);
      setDraft(nextDraft);
      setBaselineSerialized(serializeGlobalDraft(nextDraft));
      setFieldErrors({});
      setFormError(null);
      setConflictReload(false);
    } catch (err) {
      if (!mountedRef.current || loadSeqRef.current !== seq) return;
      setLoadError(formatGovernanceError(err, langRef.current));
    } finally {
      if (mountedRef.current && loadSeqRef.current === seq) {
        setLoading(false);
      }
    }
  }, [api]);

  useEffect(() => {
    void loadConfig();
  }, [loadConfig]);

  useEffect(() => {
    if (refreshTrigger === prevRefreshTriggerRef.current) return;
    prevRefreshTriggerRef.current = refreshTrigger;
    if (refreshTrigger > 0) {
      void loadConfig();
    }
  }, [refreshTrigger, loadConfig]);

  const dirty = useMemo(() => {
    if (!config) return false;
    return serializeGlobalDraft(draft) !== baselineSerialized;
  }, [baselineSerialized, config, draft]);

  useEffect(() => {
    onDirtyChangeRef.current?.(dirty);
  }, [dirty]);

  useEffect(() => {
    return () => {
      onDirtyChangeRef.current?.(false);
    };
  }, []);

  const currentEpoch = restoreResult
    ? Math.max(status?.restoreEpoch ?? 0, restoreResult.restoreEpoch)
    : status?.restoreEpoch;
  const governanceRevision =
    status || restoreResult
      ? Math.max(status?.revision ?? 0, restoreResult?.governanceRevision ?? 0)
      : undefined;
  const minimumAllowedEpoch = Math.max(2, (currentEpoch ?? 1) + 1);
  const epochLabel =
    currentEpoch !== undefined
      ? g(lang, 'uxGlobalKpiEpochMeta', { epoch: currentEpoch })
      : g(lang, 'uxGlobalEpochUnknown');
  const watermark = status?.usageWatermark;

  const kpiCards = useMemo<MetricSummaryCardProps[]>(() => {
    if (!config) return [];
    const enforcementActive = status ? status.supported && status.enforcementEnabled : !readOnly;
    const watermarkState = watermark?.state ?? 'unknown';
    const watermarkTone: MetricSummaryCardProps['tone'] =
      watermarkState === 'current'
        ? 'good'
        : watermarkState === 'warming' || watermarkState === 'lagging'
          ? 'warn'
          : watermarkState === 'disconnected' || watermarkState === 'gap'
            ? 'bad'
            : undefined;
    const watermarkMeta =
      watermark?.maxFreshnessLagMs !== undefined && watermark.maxFreshnessLagMs > 0
        ? formatDurationMs(watermark.maxFreshnessLagMs, lang)
        : g(lang, governanceWatermarkHelpKey(watermarkState));

    return [
      {
        label: g(lang, 'uxGlobalKpiMode'),
        value: enforcementActive
          ? g(lang, 'uxGlobalKpiModeActive')
          : g(lang, 'uxGlobalKpiModeReadOnly'),
        meta: enforcementActive
          ? g(lang, 'statusEmbeddedEnabled')
          : g(lang, 'statusEmbeddedDisabled'),
        tone: enforcementActive ? 'good' : 'warn',
        icon: enforcementActive ? 'available' : 'disabled',
        dataAttributes: { 'data-testid': 'global-kpi-mode' },
      },
      {
        label: g(lang, 'uxGlobalKpiWatermark'),
        value: g(lang, governanceWatermarkKey(watermarkState)),
        meta: watermarkMeta,
        metaTitle: g(lang, 'statusWatermarkHelp'),
        tone: watermarkTone,
        icon: 'latency',
        dataAttributes: { 'data-testid': 'global-kpi-watermark' },
      },
      {
        label: g(lang, 'uxGlobalKpiRevision'),
        value: `v${config.revision}`,
        meta:
          governanceRevision !== undefined
            ? `${g(lang, 'statusRevision')}: v${governanceRevision} · ${epochLabel} · ${formatTimestampCompact(config.updatedAtMs, lang)}`
            : `${epochLabel} · ${formatTimestampCompact(config.updatedAtMs, lang)}`,
        icon: 'credential',
        dataAttributes: { 'data-testid': 'global-kpi-revision' },
      },
    ];
  }, [config, epochLabel, governanceRevision, lang, readOnly, status, watermark]);

  const byteUnitOptions = useMemo<SelectOption[]>(
    () => [
      { value: 'MB', label: g(lang, 'uxUnitMB') },
      { value: 'KB', label: g(lang, 'uxUnitKB') },
      { value: 'B', label: g(lang, 'uxUnitBytes') },
    ],
    [lang]
  );

  const anomalyUnitOptions = useMemo<SelectOption[]>(
    () => [
      { value: 'second', label: g(lang, 'uxUnitSecond') },
      { value: 'minute', label: g(lang, 'uxUnitMinute') },
      { value: 'hour', label: g(lang, 'uxUnitHour') },
    ],
    [lang]
  );

  const updateTrafficField = (key: keyof GlobalTrafficFormDraft, value: string) => {
    setDraft((prev) => ({
      ...prev,
      traffic: { ...prev.traffic, [key]: value },
    }));
    const errorKey = key === 'bodyUnit' ? 'bodyAmount' : key;
    if (fieldErrors[errorKey]) {
      setFieldErrors((prev) => {
        const next = { ...prev };
        delete next[errorKey];
        return next;
      });
    }
  };

  const handleDiscard = () => {
    if (!config || saving || readOnly) return;
    const resetDraft = draftFromConfig(config);
    setDraft(resetDraft);
    setFieldErrors({});
    setFormError(null);
    setConflictReload(false);
  };

  const handleSave = async (event?: FormEvent<HTMLFormElement>) => {
    event?.preventDefault();
    if (readOnly || !config || saving || !dirty || conflictReload) return;

    const validated = validateAndBuildGlobalConfig(draft, config, lang);
    if (Object.keys(validated.errors).length > 0) {
      setFieldErrors(validated.errors);
      setFormError(validated.firstError ?? g(lang, 'errorInvalidRequestGeneric'));
      return;
    }

    setFieldErrors({});
    setFormError(null);
    setSaving(true);
    try {
      const saved = await api.updateGlobalConfig({
        expectedRevision: config.revision,
        globalAccess: validated.globalAccess,
        globalTraffic: validated.globalTraffic,
      });
      if (!mountedRef.current) return;
      const savedDraft = draftFromConfig(saved);
      setConfig(saved);
      setDraft(savedDraft);
      setBaselineSerialized(serializeGlobalDraft(savedDraft));
      setConflictReload(false);
      useNotificationStore.getState().showNotification(g(lang, 'globalSaved'), 'success');
      notifyStatusChanged();
    } catch (err) {
      if (!mountedRef.current) return;
      if (err instanceof PublicApiError && err.code === 'governance_revision_conflict') {
        setConflictReload(true);
        setFormError(g(lang, 'errorRevisionConflict'));
      } else {
        setFormError(formatGovernanceError(err, lang));
      }
    } finally {
      if (mountedRef.current) setSaving(false);
    }
  };

  const openRestoreModal = () => {
    if (readOnly) return;
    setRestoreMinEpoch(String(minimumAllowedEpoch));
    setRestoreAck(false);
    setRestoreError(null);
    setRestoreOpen(true);
  };

  const confirmRestoreEpoch = async () => {
    if (readOnly || restoreBusy) return;
    setRestoreError(null);
    const parsedEpoch = parseStrictSafeInt(restoreMinEpoch, {
      min: minimumAllowedEpoch,
      max: Number.MAX_SAFE_INTEGER,
    });
    if (parsedEpoch === undefined || Number.isNaN(parsedEpoch)) {
      setRestoreError(g(lang, 'restoreEpochInvalid'));
      return;
    }
    if (!restoreAck) {
      setRestoreError(g(lang, 'restoreEpochAckRequired'));
      return;
    }

    setRestoreBusy(true);
    try {
      const result = await api.bumpRestoreEpoch(parsedEpoch);
      if (!mountedRef.current) return;
      setRestoreResult(result);
      setRestoreOpen(false);
      useNotificationStore
        .getState()
        .showNotification(g(langRef.current, 'restoreEpochSuccess'), 'success');
      notifyStatusChanged();
    } catch (err) {
      if (!mountedRef.current) return;
      setRestoreError(formatGovernanceError(err, langRef.current));
    } finally {
      if (mountedRef.current) setRestoreBusy(false);
    }
  };

  const disabled = readOnly || saving;

  const globalRpmActive = isPositiveInt(draft.traffic.globalRpm);
  const globalRpsActive = isPositiveInt(draft.traffic.globalRps);
  const ipRpmActive = isPositiveInt(draft.traffic.ipRpm);
  const ipRpsActive = isPositiveInt(draft.traffic.ipRps);
  const invalidKeyRpmActive = isPositiveInt(draft.traffic.invalidKeyRpm);
  const concurrencyConfigured =
    isPositiveInt(draft.traffic.maxConcurrentRequests) ||
    isPositiveInt(draft.traffic.ipMaxConcurrent);
  const queueLocked =
    !concurrencyConfigured &&
    !draft.traffic.queueMaxDepth.trim() &&
    !draft.traffic.queueTimeoutSec.trim();

  const showAnomalyFields = draft.anomaly.enabled || draft.anomaly.persisted;

  const defaultRefreshButton =
    !workspaceBarActions && !hideRefreshButton ? (
      <Button
        type="button"
        variant="secondary"
        size="sm"
        loading={loading}
        data-testid="global-refresh"
        onClick={() => void loadConfig()}
      >
        <IconRefreshCw size={15} />
        <span>{g(lang, 'refresh')}</span>
      </Button>
    ) : null;

  return (
    <div className={styles.workspace} data-testid="global-governance-panel">
      <PageControlBar
        testId="global-control-bar"
        leading={workspaceBarLeading}
        actions={workspaceBarActions ?? defaultRefreshButton}
      />

      {loadError ? (
        <DrawerNotice
          tone="danger"
          icon={<IconTriangleAlert size={16} />}
          testId="global-load-error"
          action={
            <Button type="button" variant="secondary" size="sm" onClick={() => void loadConfig()}>
              {g(lang, 'retry')}
            </Button>
          }
        >
          {loadError}
        </DrawerNotice>
      ) : null}

      {conflictReload ? (
        <DrawerNotice
          tone="danger"
          icon={<IconTriangleAlert size={16} />}
          testId="global-conflict-notice"
          action={
            <Button
              type="button"
              variant="secondary"
              size="sm"
              data-testid="global-conflict-reload"
              onClick={() => {
                setConflictReload(false);
                void loadConfig();
              }}
            >
              {g(lang, 'refresh')}
            </Button>
          }
        >
          {g(lang, 'errorRevisionConflict')}
        </DrawerNotice>
      ) : formError ? (
        <DrawerNotice
          tone="danger"
          icon={<IconTriangleAlert size={16} />}
          testId="global-form-error"
          action={
            <Button
              type="button"
              variant="ghost"
              size="sm"
              onClick={() => setFormError(null)}
            >
              {g(lang, 'close')}
            </Button>
          }
        >
          {formError}
        </DrawerNotice>
      ) : null}

      {loading && !config ? (
        <div className={styles.loadingState} data-testid="global-loading">
          <LoadingSpinner size={20} />
          <span>{g(lang, 'loading')}</span>
        </div>
      ) : config ? (
        <>
          <MetricSummaryGrid columns={3} density="compact" cards={kpiCards} />

          <form
            id={formId}
            className={styles.subViewStack}
            noValidate
            onSubmit={(event) => void handleSave(event)}
          >
            <Card title={g(lang, 'uxGlobalSectionTrafficTitle')}>
              <p className={styles.fieldHint} style={{ marginBottom: 14 }}>
                {`${g(lang, 'uxGlobalSectionTrafficDesc')} ${g(lang, 'globalTrafficZeroNote')}`}
              </p>

              <div className={styles.settingsList}>
                <div className={styles.settingsRow}>
                  <div className={styles.subViewStack} style={{ width: '100%' }}>
                    <span className={styles.accessSectionTitle}>
                      {g(lang, 'uxGlobalGroupGlobalRate')}
                    </span>
                    <div className={styles.trafficGrid}>
                      <Input
                        type="text"
                        inputMode="numeric"
                        label={g(lang, 'globalGlobalRpm')}
                        value={draft.traffic.globalRpm}
                        disabled={disabled}
                        error={fieldErrors.globalRpm}
                        data-testid="global-traffic-globalRpm"
                        onChange={(event) => updateTrafficField('globalRpm', event.target.value)}
                      />
                      <Input
                        type="text"
                        inputMode="numeric"
                        label={g(lang, 'globalGlobalBurst')}
                        value={draft.traffic.globalBurst}
                        disabled={disabled || (!globalRpmActive && !draft.traffic.globalBurst.trim())}
                        hint={!globalRpmActive ? g(lang, 'uxBurstUnlockHint') : undefined}
                        error={fieldErrors.globalBurst}
                        data-testid="global-traffic-globalBurst"
                        onChange={(event) => updateTrafficField('globalBurst', event.target.value)}
                      />
                      <Input
                        type="text"
                        inputMode="numeric"
                        label={g(lang, 'globalGlobalRps')}
                        value={draft.traffic.globalRps}
                        disabled={disabled}
                        error={fieldErrors.globalRps}
                        data-testid="global-traffic-globalRps"
                        onChange={(event) => updateTrafficField('globalRps', event.target.value)}
                      />
                      <Input
                        type="text"
                        inputMode="numeric"
                        label={g(lang, 'globalGlobalRpsBurst')}
                        value={draft.traffic.globalRpsBurst}
                        disabled={
                          disabled || (!globalRpsActive && !draft.traffic.globalRpsBurst.trim())
                        }
                        hint={!globalRpsActive ? g(lang, 'uxBurstUnlockHint') : undefined}
                        error={fieldErrors.globalRpsBurst}
                        data-testid="global-traffic-globalRpsBurst"
                        onChange={(event) =>
                          updateTrafficField('globalRpsBurst', event.target.value)
                        }
                      />
                    </div>
                  </div>
                </div>

                <div className={styles.settingsRow}>
                  <div className={styles.subViewStack} style={{ width: '100%' }}>
                    <span className={styles.accessSectionTitle}>
                      {g(lang, 'uxGlobalGroupPerIp')}
                    </span>
                    <div className={styles.trafficGrid}>
                      <Input
                        type="text"
                        inputMode="numeric"
                        label={g(lang, 'globalIpRpm')}
                        value={draft.traffic.ipRpm}
                        disabled={disabled}
                        error={fieldErrors.ipRpm}
                        data-testid="global-traffic-ipRpm"
                        onChange={(event) => updateTrafficField('ipRpm', event.target.value)}
                      />
                      <Input
                        type="text"
                        inputMode="numeric"
                        label={g(lang, 'globalIpBurst')}
                        value={draft.traffic.ipBurst}
                        disabled={disabled || (!ipRpmActive && !draft.traffic.ipBurst.trim())}
                        hint={!ipRpmActive ? g(lang, 'uxBurstUnlockHint') : undefined}
                        error={fieldErrors.ipBurst}
                        data-testid="global-traffic-ipBurst"
                        onChange={(event) => updateTrafficField('ipBurst', event.target.value)}
                      />
                      <Input
                        type="text"
                        inputMode="numeric"
                        label={g(lang, 'globalIpRps')}
                        value={draft.traffic.ipRps}
                        disabled={disabled}
                        error={fieldErrors.ipRps}
                        data-testid="global-traffic-ipRps"
                        onChange={(event) => updateTrafficField('ipRps', event.target.value)}
                      />
                      <Input
                        type="text"
                        inputMode="numeric"
                        label={g(lang, 'globalIpRpsBurst')}
                        value={draft.traffic.ipRpsBurst}
                        disabled={disabled || (!ipRpsActive && !draft.traffic.ipRpsBurst.trim())}
                        hint={!ipRpsActive ? g(lang, 'uxBurstUnlockHint') : undefined}
                        error={fieldErrors.ipRpsBurst}
                        data-testid="global-traffic-ipRpsBurst"
                        onChange={(event) => updateTrafficField('ipRpsBurst', event.target.value)}
                      />
                      <Input
                        type="text"
                        inputMode="numeric"
                        label={g(lang, 'globalIpMaxConcurrent')}
                        value={draft.traffic.ipMaxConcurrent}
                        disabled={disabled}
                        error={fieldErrors.ipMaxConcurrent}
                        data-testid="global-traffic-ipMaxConcurrent"
                        onChange={(event) =>
                          updateTrafficField('ipMaxConcurrent', event.target.value)
                        }
                      />
                    </div>
                  </div>
                </div>

                <div className={styles.settingsRow}>
                  <div className={styles.subViewStack} style={{ width: '100%' }}>
                    <span className={styles.accessSectionTitle}>
                      {g(lang, 'uxGlobalGroupInvalidKey')}
                    </span>
                    <div className={styles.trafficGrid}>
                      <Input
                        type="text"
                        inputMode="numeric"
                        label={g(lang, 'globalInvalidKeyRpm')}
                        value={draft.traffic.invalidKeyRpm}
                        disabled={disabled}
                        error={fieldErrors.invalidKeyRpm}
                        data-testid="global-traffic-invalidKeyRpm"
                        onChange={(event) => updateTrafficField('invalidKeyRpm', event.target.value)}
                      />
                      <Input
                        type="text"
                        inputMode="numeric"
                        label={g(lang, 'globalInvalidKeyBurst')}
                        value={draft.traffic.invalidKeyBurst}
                        disabled={
                          disabled ||
                          (!invalidKeyRpmActive && !draft.traffic.invalidKeyBurst.trim())
                        }
                        hint={!invalidKeyRpmActive ? g(lang, 'uxBurstUnlockHint') : undefined}
                        error={fieldErrors.invalidKeyBurst}
                        data-testid="global-traffic-invalidKeyBurst"
                        onChange={(event) =>
                          updateTrafficField('invalidKeyBurst', event.target.value)
                        }
                      />
                    </div>
                  </div>
                </div>

                <div className={styles.settingsRow}>
                  <div className={styles.subViewStack} style={{ width: '100%' }}>
                    <span className={styles.accessSectionTitle}>
                      {g(lang, 'uxGlobalGroupConcurrencyBody')}
                    </span>
                    <div className={styles.trafficGrid}>
                      <Input
                        type="text"
                        inputMode="numeric"
                        label={g(lang, 'globalMaxConcurrentRequests')}
                        value={draft.traffic.maxConcurrentRequests}
                        disabled={disabled}
                        error={fieldErrors.maxConcurrentRequests}
                        data-testid="global-traffic-maxConcurrentRequests"
                        onChange={(event) =>
                          updateTrafficField('maxConcurrentRequests', event.target.value)
                        }
                      />
                      <Input
                        type="text"
                        inputMode="numeric"
                        label={g(lang, 'globalMaxWsConnections')}
                        value={draft.traffic.maxWsConnections}
                        disabled={disabled}
                        error={fieldErrors.maxWsConnections}
                        data-testid="global-traffic-maxWsConnections"
                        onChange={(event) =>
                          updateTrafficField('maxWsConnections', event.target.value)
                        }
                      />
                      <div className={styles.inlineUnitGroup}>
                        <Input
                          type="text"
                          inputMode="numeric"
                          label={g(lang, 'uxBodyLimitLabel')}
                          hint={g(lang, 'uxBodyLimitHint')}
                          value={draft.traffic.bodyAmount}
                          disabled={disabled}
                          error={fieldErrors.bodyAmount}
                          data-testid="global-traffic-bodyAmount"
                          onChange={(event) => updateTrafficField('bodyAmount', event.target.value)}
                        />
                        <div className="form-group">
                          <label htmlFor={bodyUnitSelectId} className={styles.fieldLabelRow}>
                            {g(lang, 'uxWindowUnitLabel')}
                          </label>
                          <Select
                            id={bodyUnitSelectId}
                            size="sm"
                            value={draft.traffic.bodyUnit}
                            options={byteUnitOptions}
                            disabled={disabled}
                            ariaLabel={g(lang, 'uxWindowUnitLabel')}
                            onChange={(value) => updateTrafficField('bodyUnit', value)}
                          />
                        </div>
                      </div>
                    </div>

                    <div className={styles.fieldHint}>
                      {concurrencyConfigured
                        ? g(lang, 'trafficQueueHelp')
                        : g(lang, 'uxQueueUnlockHint')}
                    </div>

                    <div className={styles.trafficGrid}>
                      <Input
                        type="text"
                        inputMode="numeric"
                        label={g(lang, 'globalQueueMaxDepth')}
                        value={draft.traffic.queueMaxDepth}
                        disabled={disabled || queueLocked}
                        error={fieldErrors.queueMaxDepth}
                        data-testid="global-traffic-queueMaxDepth"
                        onChange={(event) =>
                          updateTrafficField('queueMaxDepth', event.target.value)
                        }
                      />
                      <Input
                        type="text"
                        inputMode="decimal"
                        label={g(lang, 'uxQueueTimeoutSecLabel')}
                        placeholder={g(lang, 'uxQueueTimeoutSecPlaceholder')}
                        value={draft.traffic.queueTimeoutSec}
                        disabled={disabled || queueLocked}
                        error={fieldErrors.queueTimeoutSec}
                        data-testid="global-traffic-queueTimeoutSec"
                        onChange={(event) =>
                          updateTrafficField('queueTimeoutSec', event.target.value)
                        }
                      />
                    </div>
                  </div>
                </div>
              </div>
            </Card>

            <Card title={g(lang, 'uxGlobalSectionAccessTitle')}>
              <p className={styles.fieldHint} style={{ marginBottom: 14 }}>
                {g(lang, 'uxGlobalSectionAccessDesc')}
              </p>
              <AccessRulesEditor
                includeModel={false}
                scope="global"
                draft={draft.access}
                onChange={(nextAccess) => {
                  setDraft((prev) => ({ ...prev, access: nextAccess }));
                  setFieldErrors((prev) => {
                    let changed = false;
                    const next: Record<string, string> = {};
                    for (const [key, value] of Object.entries(prev)) {
                      if (ACCESS_ERROR_KEYS[key] === true || key.startsWith('scheduleWindow:')) {
                        changed = true;
                      } else {
                        next[key] = value;
                      }
                    }
                    return changed ? next : prev;
                  });
                }}
                disabled={disabled}
                lang={lang}
                errors={fieldErrors}
                testIdPrefix="global-access"
              />
            </Card>

            <Card title={g(lang, 'uxGlobalSectionAnomalyTitle')}>
              <p className={styles.fieldHint} style={{ marginBottom: 14 }}>
                {g(lang, 'uxGlobalSectionAnomalyDesc')}
              </p>

              <div className={styles.settingsList} data-testid="global-anomaly-section">
                <div className={styles.settingsRow}>
                  <div className={styles.subViewStack} style={{ gap: 4 }}>
                    <span className={styles.accessSectionTitle}>
                      {g(lang, 'anomalyIpBanEnable')}
                    </span>
                    <span className={styles.fieldHint}>
                      {g(lang, 'anomalyIpBanTrustedProxyNote')}
                    </span>
                  </div>
                  <div className={styles.inlineActions} style={{ flexShrink: 0 }}>
                    {draft.anomaly.persisted && !draft.anomaly.enabled ? (
                      <Button
                        type="button"
                        variant="ghost"
                        size="sm"
                        disabled={disabled}
                        data-testid="global-anomaly-clear"
                        onClick={() =>
                          setDraft((prev) => ({
                            ...prev,
                            anomaly: {
                              ...prev.anomaly,
                              persisted: false,
                              enabled: false,
                            },
                          }))
                        }
                      >
                        {g(lang, 'uxAnomalyIpBanClear')}
                      </Button>
                    ) : null}
                    <span data-testid="global-anomaly-toggle">
                      <ToggleSwitch
                        size="sm"
                        checked={draft.anomaly.enabled}
                        ariaLabel={g(lang, 'anomalyIpBanEnable')}
                        disabled={disabled}
                        onChange={(checked) =>
                          setDraft((prev) => ({
                            ...prev,
                            anomaly: {
                              ...prev.anomaly,
                              enabled: checked,
                            },
                          }))
                        }
                      />
                    </span>
                  </div>
                </div>

                {showAnomalyFields ? (
                  <>
                    <div className={styles.settingsRow}>
                      <div className={styles.subViewStack} style={{ width: '100%' }}>
                        <div className={styles.trafficGrid}>
                          <Input
                            type="text"
                            inputMode="numeric"
                            label={g(lang, 'anomalyIpBanFailureThreshold')}
                            hint={g(lang, 'uxThresholdHint')}
                            value={draft.anomaly.failureThreshold}
                            disabled={disabled}
                            error={fieldErrors.anomalyFailureThreshold}
                            data-testid="global-anomaly-failure-threshold"
                            onChange={(event) => {
                              const value = event.target.value;
                              setDraft((prev) => ({
                                ...prev,
                                anomaly: { ...prev.anomaly, failureThreshold: value },
                              }));
                              if (fieldErrors.anomalyFailureThreshold) {
                                setFieldErrors((prev) => {
                                  const next = { ...prev };
                                  delete next.anomalyFailureThreshold;
                                  return next;
                                });
                              }
                            }}
                          />
                          <Input
                            type="text"
                            inputMode="numeric"
                            label={g(lang, 'anomalyIpBanMaxTrackedIps')}
                            hint={g(lang, 'anomalyIpBanMaxTrackedIpsHelp')}
                            value={draft.anomaly.maxTrackedIps}
                            disabled={disabled}
                            error={fieldErrors.anomalyMaxTrackedIps}
                            data-testid="global-anomaly-max-tracked-ips"
                            onChange={(event) => {
                              const value = event.target.value;
                              setDraft((prev) => ({
                                ...prev,
                                anomaly: { ...prev.anomaly, maxTrackedIps: value },
                              }));
                              if (fieldErrors.anomalyMaxTrackedIps) {
                                setFieldErrors((prev) => {
                                  const next = { ...prev };
                                  delete next.anomalyMaxTrackedIps;
                                  return next;
                                });
                              }
                            }}
                          />
                        </div>
                      </div>
                    </div>

                    <div className={styles.settingsRow}>
                      <div className={styles.subViewStack} style={{ width: '100%' }}>
                        <div className={styles.twoColGrid}>
                          <div className={styles.inlineUnitGroup}>
                            <Input
                              type="text"
                              inputMode="numeric"
                              label={g(lang, 'uxAnomalyWindowLabel')}
                              hint={g(lang, 'uxAnomalyRangeHint')}
                              value={draft.anomaly.windowAmount}
                              disabled={disabled}
                              error={fieldErrors.anomalyWindow}
                              data-testid="global-anomaly-window-amount"
                              onChange={(event) => {
                                const value = event.target.value;
                                setDraft((prev) => ({
                                  ...prev,
                                  anomaly: { ...prev.anomaly, windowAmount: value },
                                }));
                                if (fieldErrors.anomalyWindow) {
                                  setFieldErrors((prev) => {
                                    const next = { ...prev };
                                    delete next.anomalyWindow;
                                    return next;
                                  });
                                }
                              }}
                            />
                            <div className="form-group">
                              <label htmlFor={anomalyWindowUnitSelectId} className={styles.fieldLabelRow}>
                                {g(lang, 'uxWindowUnitLabel')}
                              </label>
                              <Select
                                id={anomalyWindowUnitSelectId}
                                size="sm"
                                value={draft.anomaly.windowUnit}
                                options={anomalyUnitOptions}
                                disabled={disabled}
                                ariaLabel={g(lang, 'uxWindowUnitLabel')}
                                onChange={(value) => {
                                  setDraft((prev) => ({
                                    ...prev,
                                    anomaly: {
                                      ...prev.anomaly,
                                      windowUnit: value as AnomalyDurationUnit,
                                    },
                                  }));
                                  if (fieldErrors.anomalyWindow) {
                                    setFieldErrors((prev) => {
                                      const next = { ...prev };
                                      delete next.anomalyWindow;
                                      return next;
                                    });
                                  }
                                }}
                              />
                            </div>
                          </div>

                          <div className={styles.inlineUnitGroup}>
                            <Input
                              type="text"
                              inputMode="numeric"
                              label={g(lang, 'uxAnomalyBanDurationLabel')}
                              hint={g(lang, 'uxAnomalyRangeHint')}
                              value={draft.anomaly.banAmount}
                              disabled={disabled}
                              error={fieldErrors.anomalyBanDuration}
                              data-testid="global-anomaly-ban-amount"
                              onChange={(event) => {
                                const value = event.target.value;
                                setDraft((prev) => ({
                                  ...prev,
                                  anomaly: { ...prev.anomaly, banAmount: value },
                                }));
                                if (fieldErrors.anomalyBanDuration) {
                                  setFieldErrors((prev) => {
                                    const next = { ...prev };
                                    delete next.anomalyBanDuration;
                                    return next;
                                  });
                                }
                              }}
                            />
                            <div className="form-group">
                              <label htmlFor={anomalyBanUnitSelectId} className={styles.fieldLabelRow}>
                                {g(lang, 'uxWindowUnitLabel')}
                              </label>
                              <Select
                                id={anomalyBanUnitSelectId}
                                size="sm"
                                value={draft.anomaly.banUnit}
                                options={anomalyUnitOptions}
                                disabled={disabled}
                                ariaLabel={g(lang, 'uxWindowUnitLabel')}
                                onChange={(value) => {
                                  setDraft((prev) => ({
                                    ...prev,
                                    anomaly: {
                                      ...prev.anomaly,
                                      banUnit: value as AnomalyDurationUnit,
                                    },
                                  }));
                                  if (fieldErrors.anomalyBanDuration) {
                                    setFieldErrors((prev) => {
                                      const next = { ...prev };
                                      delete next.anomalyBanDuration;
                                      return next;
                                    });
                                  }
                                }}
                              />
                            </div>
                          </div>
                        </div>
                      </div>
                    </div>

                    <div className={styles.settingsRow}>
                      <div className="form-group" style={{ width: '100%' }}>
                        <label htmlFor="global-anomaly-exempt-cidrs">
                          {g(lang, 'anomalyIpBanExemptCidrs')}
                        </label>
                        <textarea
                          id="global-anomaly-exempt-cidrs"
                          className={`input ${styles.textarea}`}
                          placeholder="10.0.0.0/8"
                          value={draft.anomaly.exemptCidrsText}
                          disabled={disabled}
                          aria-invalid={Boolean(fieldErrors.anomalyExemptCidrs)}
                          aria-describedby={[
                            fieldErrors.anomalyExemptCidrs ? exemptCidrsErrorId : undefined,
                            exemptCidrsHintId,
                          ]
                            .filter(Boolean)
                            .join(' ')}
                          data-testid="global-anomaly-exempt-cidrs"
                          onChange={(event) => {
                            const value = event.target.value;
                            setDraft((prev) => ({
                              ...prev,
                              anomaly: { ...prev.anomaly, exemptCidrsText: value },
                            }));
                            if (fieldErrors.anomalyExemptCidrs) {
                              setFieldErrors((prev) => {
                                const next = { ...prev };
                                delete next.anomalyExemptCidrs;
                                return next;
                              });
                            }
                          }}
                        />
                        <div id={exemptCidrsHintId} className={styles.fieldHint}>
                          {g(lang, 'anomalyIpBanExemptCidrsHelp')}
                        </div>
                        {fieldErrors.anomalyExemptCidrs ? (
                          <div id={exemptCidrsErrorId} className={styles.fieldError}>
                            {fieldErrors.anomalyExemptCidrs}
                          </div>
                        ) : null}
                      </div>
                    </div>
                  </>
                ) : null}
              </div>
            </Card>

            <div className={styles.globalActionBar}>
              <SectionActionFooter
                testId="global-action-footer"
                status={
                  <span data-testid="global-dirty-status">
                    {readOnly
                      ? g(lang, 'uxGlobalReadOnlyStatus')
                      : dirty
                        ? g(lang, 'uxGlobalDirtySingle')
                        : g(lang, 'uxGlobalCleanStatus')}
                  </span>
                }
              >
                <Button
                  type="button"
                  variant="secondary"
                  size="sm"
                  disabled={!dirty || saving || readOnly}
                  data-testid="global-discard-btn"
                  onClick={handleDiscard}
                >
                  {g(lang, 'uxGlobalDiscardChanges')}
                </Button>
                <Button
                  type="submit"
                  variant="primary"
                  size="sm"
                  disabled={!dirty || saving || readOnly || conflictReload}
                  loading={saving}
                  data-testid="global-save-btn"
                >
                  {g(lang, 'uxGlobalSaveAction')}
                </Button>
              </SectionActionFooter>
            </div>
          </form>

          <CollapsibleSection
            open={maintenanceOpen}
            onToggle={() => setMaintenanceOpen((prev) => !prev)}
            title={g(lang, 'uxGlobalSectionMaintenanceTitle')}
            summary={g(lang, 'uxGlobalSectionMaintenanceDesc')}
            testId="global-maintenance-toggle"
          >
            <div className={styles.subViewStack}>
              <div className={styles.subViewStack} style={{ gap: 6 }}>
                <span className={styles.accessSectionTitle}>
                  {`${g(lang, 'restoreEpochTitle')} · ${epochLabel}`}
                </span>
                <p className={styles.fieldHint}>{g(lang, 'restoreEpochHelp')}</p>
                <DrawerNotice tone="warning" icon={<IconInfo size={16} />}>
                  {g(lang, 'uxRestoreEpochContractNote')}
                </DrawerNotice>
              </div>
              <div className={styles.inlineActions}>
                <Button
                  type="button"
                  variant="danger"
                  size="sm"
                  disabled={readOnly}
                  data-testid="global-restore-epoch-btn"
                  onClick={openRestoreModal}
                >
                  {g(lang, 'restoreEpochConfirm')}
                </Button>
              </div>
            </div>
          </CollapsibleSection>
        </>
      ) : null}

      <Modal
        open={restoreOpen}
        width={520}
        closeDisabled={restoreBusy}
        title={g(lang, 'restoreEpochWarningTitle')}
        onClose={() => {
          if (!restoreBusy) setRestoreOpen(false);
        }}
        footer={
          <div className={styles.inlineActions}>
            <Button
              type="button"
              variant="ghost"
              size="sm"
              disabled={restoreBusy}
              onClick={() => setRestoreOpen(false)}
            >
              {g(lang, 'cancel')}
            </Button>
            <Button
              type="submit"
              form={restoreFormId}
              variant="danger"
              size="sm"
              loading={restoreBusy}
              disabled={readOnly || !restoreAck}
              data-testid="global-restore-epoch-confirm"
              onClick={(event) => {
                event?.preventDefault();
                void confirmRestoreEpoch();
              }}
            >
              {g(lang, 'restoreEpochConfirm')}
            </Button>
          </div>
        }
      >
        <form
          id={restoreFormId}
          className={styles.subViewStack}
          data-testid="global-restore-epoch-modal"
          noValidate
          onSubmit={(event) => {
            event.preventDefault();
            void confirmRestoreEpoch();
          }}
        >
          <DrawerNotice tone="warning" icon={<IconTriangleAlert size={16} />}>
            {g(lang, 'uxRestoreEpochContractNote')}
          </DrawerNotice>

          <Input
            type="text"
            inputMode="numeric"
            label={g(lang, 'restoreEpochMinLabel')}
            hint={g(lang, 'uxMinEpochHint', { min: minimumAllowedEpoch })}
            value={restoreMinEpoch}
            disabled={restoreBusy}
            data-testid="global-restore-min-epoch"
            onChange={(event) => {
              setRestoreMinEpoch(event.target.value);
              if (restoreError) setRestoreError(null);
            }}
          />

          <div data-testid="global-restore-ack">
            <SelectionCheckbox
              checked={restoreAck}
              disabled={restoreBusy}
              label={g(lang, 'uxRestoreEpochAckLabel')}
              onChange={(checked) => {
                setRestoreAck(checked);
                if (restoreError) setRestoreError(null);
              }}
            />
          </div>

          {restoreError ? (
            <DrawerNotice tone="danger" icon={<IconTriangleAlert size={16} />}>
              {restoreError}
            </DrawerNotice>
          ) : null}
        </form>
      </Modal>
    </div>
  );
}
