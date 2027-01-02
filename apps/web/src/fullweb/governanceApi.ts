// Stage 5A Governance console API. Every call travels through the verified Full
// Web Public API transport and its in-memory credential; this module never
// speaks to CPA or carries a Management Key.
import {
  PublicApiError,
  type FullWebCredential,
  type PublicApiClient,
  type PublicApiErrorKind,
} from './publicApi';
import { governanceText } from '../i18n/governanceWorkspace';
import { normalizeModelList, type ModelInfo } from '../utils/models';

export type GovernanceState = 'active' | 'disabled';
export type GovernanceEnforcement = 'observed' | 'soft' | 'hard';
export type GovernanceAction = 'notify' | 'reject';
export type GovernanceDurability = 'none' | 'runtime_local' | 'crash_durable';
export type GovernanceMetric = 'request' | 'token' | 'cost';
export type GovernanceWindowKind = 'rolling' | 'fixed' | 'lifetime' | 'first_use';
export type GovernanceAccessMode = 'allowlist' | 'denylist';
export type GovernanceKeyLifecycle = 'active' | 'paused' | 'expired' | 'revoked';
export type GovernanceWatermarkState =
  | 'current'
  | 'warming'
  | 'lagging'
  | 'disconnected'
  | 'gap'
  | 'unknown';
export type GovernanceCoverageStatus = 'complete' | 'incomplete' | 'unknown' | 'unavailable';
export type GovernanceEnforcementStatus = 'unset' | 'pending' | 'disabled' | 'unsupported';

export interface UsageWatermarkView {
  state: GovernanceWatermarkState;
  reason?: string;
  evaluatedAtMs: number;
  lastProcessedEventId?: number;
  maxEventId?: number;
  maxFreshnessLagMs?: number;
}

export interface GovernanceStatusView {
  supported: boolean;
  enforcementEnabled: boolean;
  mode: string;
  reason: string;
  revision: number;
  restoreEpoch: number;
  evaluatedAtMs: number;
  usageWatermark?: UsageWatermarkView;
}

export interface QuotaWindowSpec {
  kind: GovernanceWindowKind;
  durationMs?: number;
  calendarMonths?: number;
  anchorAtMs?: number;
  timezone?: string;
}

export interface QuotaRuleView {
  id?: string;
  metric: GovernanceMetric;
  enforcement?: GovernanceEnforcement;
  action?: GovernanceAction;
  durability?: GovernanceDurability;
  limitValue: number;
  modelSelector?: string;
  window: QuotaWindowSpec;
}

export interface ModelTrafficSpec {
  ruleId?: string;
  model: string;
  rpm?: number;
  burst?: number;
  rps?: number;
  rpsBurst?: number;
  maxConcurrent?: number;
}

export interface TrafficView {
  rpm?: number;
  burst?: number;
  rps?: number;
  rpsBurst?: number;
  maxConcurrent?: number;
  maxWsConnections?: number;
  maxRequestBodyBytes?: number;
  queueMaxDepth?: number;
  queueTimeoutMs?: number;
  rpmRuleId?: string;
  rpsRuleId?: string;
  concurrencyRuleId?: string;
  wsConnectionsRuleId?: string;
  bodySizeRuleId?: string;
  modelLimits?: ModelTrafficSpec[];
}

export interface ModelAccessView {
  ruleId?: string;
  mode: GovernanceAccessMode;
  models: string[];
  denyReservedPrefixes: boolean;
}

export interface IPAccessView {
  ruleId?: string;
  mode: GovernanceAccessMode;
  cidrs: string[];
}

export interface EndpointAccessView {
  ruleId?: string;
  mode: GovernanceAccessMode;
  protocols?: string[];
  endpoints?: string[];
  denyUngovernedSpecialPaths?: boolean;
}

export interface ScheduleWindowSpec {
  days: number[];
  startMinute: number;
  endMinute: number;
}

export interface ScheduleAccessView {
  ruleId?: string;
  mode: GovernanceAccessMode;
  timezone: string;
  windows: ScheduleWindowSpec[];
}

export interface AnomalyIPBanView {
  ruleId?: string;
  enabled: boolean;
  failureThreshold: number;
  windowSeconds: number;
  banDurationSeconds: number;
  maxTrackedIps?: number;
  exemptCidrs?: string[];
}

export interface PolicyView {
  id: string;
  name: string;
  revision: number;
  state: GovernanceState;
  enforcement: GovernanceEnforcement;
  action: GovernanceAction;
  rules: QuotaRuleView[];
  traffic?: TrafficView;
  modelAccess?: ModelAccessView;
  ipAccess?: IPAccessView;
  endpointAccess?: EndpointAccessView;
  scheduleAccess?: ScheduleAccessView;
  boundKeyCount: number;
  createdAtMs: number;
  updatedAtMs: number;
}

export interface CreatePolicyRequest {
  name: string;
  enforcement?: GovernanceEnforcement;
  action?: GovernanceAction;
  rules?: QuotaRuleView[];
  traffic?: TrafficView;
  modelAccess?: ModelAccessView;
  ipAccess?: IPAccessView;
  endpointAccess?: EndpointAccessView;
  scheduleAccess?: ScheduleAccessView;
}

export interface UpdatePolicyRequest extends CreatePolicyRequest {
  expectedRevision: number;
}

export interface SetPolicyStateRequest {
  expectedRevision: number;
  state: GovernanceState;
}

export interface PolicyBindingSummaryItem {
  apiKeyId: string;
  keyName?: string;
  maskedPreview?: string;
  lifecycle: GovernanceKeyLifecycle;
  paused: boolean;
  expiresAtMs?: number;
  bindingRevision: number;
  enabled: boolean;
  createdAtMs: number;
  updatedAtMs: number;
}

export interface PolicyBindingsResponse {
  policyId: string;
  bindings: PolicyBindingSummaryItem[];
}

export interface KeyBindingView {
  apiKeyId: string;
  policyId: string;
  revision: number;
  enabled: boolean;
  createdAtMs: number;
  updatedAtMs: number;
}

export interface BindKeyPolicyRequest {
  policyId: string;
  enabled?: boolean;
  expectedBindingRevision?: number;
  expectedPolicyId?: string;
}

export interface EffectiveModelAccessView extends ModelAccessView {
  ruleId?: string;
  scope?: string;
}

export interface EffectiveQuotaRule {
  ruleId?: string;
  metric: GovernanceMetric;
  enforcement: GovernanceEnforcement;
  action: GovernanceAction;
  durability: GovernanceDurability;
  limitValue: number;
  modelSelector?: string;
  firstUseAnchorMs?: number;
  observedFirstUseAnchorMs?: number;
  firstUseAnchorAuthority?: 'observed_usage' | 'execution_anchor_unavailable' | (string & {});
  window: QuotaWindowSpec;
  windowStartMs?: number;
  windowEndMs?: number;
  nextResetAtMs?: number;
  used?: number;
  remaining?: number;
  coverageStatus: GovernanceCoverageStatus;
  coverageReason?: string;
  thresholdReached: boolean;
  softOvershootRisk?: boolean;
}

export interface EffectiveSoftHold {
  ruleId?: string;
  metric: GovernanceMetric;
  modelSelector?: string;
  state: string;
  reason?: string;
  coverageStatus: GovernanceCoverageStatus;
  limit: number;
  used: number;
  windowStartMs: number;
  windowEndMs: number;
  resumesAtMs: number;
  softOvershootRisk: boolean;
}

export interface EffectivePoolView {
  poolId: string;
  name: string;
  revision: number;
  state: GovernanceState;
  quotaRules: EffectiveQuotaRule[];
  softHolds?: EffectiveSoftHold[];
}

export interface DecisionSummaryView {
  decisionId: string;
  schemaVersion: number;
  policyId: string;
  ruleId?: string;
  policyRevision: number;
  bindingRevision: number;
  metric: GovernanceMetric;
  outcome: string;
  reasonCode: string;
  limitValue: number;
  observedValue?: number;
  windowStartMs?: number;
  windowEndMs?: number;
  sourceUsageEventId: number;
  evidenceTimestampMs: number;
  evaluatedAtMs: number;
}

export interface PolicySummaryView {
  id: string;
  name: string;
  revision: number;
  state: GovernanceState;
  enforcement: GovernanceEnforcement;
  action: GovernanceAction;
}

export interface EffectivePolicyView {
  apiKeyId: string;
  keyName?: string;
  lifecycle: GovernanceKeyLifecycle;
  paused: boolean;
  expiresAtMs?: number;
  governanceRevision: number;
  restoreEpoch: number;
  evaluatedAtMs: number;
  enforcementStatus: GovernanceEnforcementStatus;
  usageWatermark?: UsageWatermarkView;
  binding?: KeyBindingView;
  policy?: PolicySummaryView;
  traffic?: TrafficView;
  modelAccess?: EffectiveModelAccessView;
  ipAccess?: IPAccessView;
  endpointAccess?: EndpointAccessView;
  scheduleAccess?: ScheduleAccessView;
  quotaRules: EffectiveQuotaRule[];
  softHolds?: EffectiveSoftHold[];
  sharedPools?: EffectivePoolView[];
  recentDecisions: DecisionSummaryView[];
}

export interface PoolView {
  id: string;
  name: string;
  revision: number;
  state: GovernanceState;
  rules: QuotaRuleView[];
  memberCount: number;
  memberIds?: string[];
  createdAtMs: number;
  updatedAtMs: number;
}

export interface CreatePoolRequest {
  name: string;
  rules: QuotaRuleView[];
}

export interface UpdatePoolRequest {
  expectedRevision?: number;
  name: string;
  rules: QuotaRuleView[];
}

export interface SetPoolStateRequest {
  expectedRevision?: number;
  state: GovernanceState;
}

export interface PoolMembershipView {
  poolId: string;
  apiKeyId: string;
  created: boolean;
  createdAtMs: number;
}

export interface GlobalAccessView {
  ipAccess?: IPAccessView;
  endpointAccess?: EndpointAccessView;
  scheduleAccess?: ScheduleAccessView;
  anomalyIpBan?: AnomalyIPBanView;
}

export interface GlobalAccessInput {
  ipAccess?: IPAccessView;
  endpointAccess?: EndpointAccessView;
  scheduleAccess?: ScheduleAccessView;
  anomalyIpBan?: AnomalyIPBanView;
}

export interface GlobalTrafficSpec {
  maxConcurrentRequests?: number;
  maxRequestBodyBytes?: number;
  invalidKeyRpm?: number;
  invalidKeyBurst?: number;
  globalRpm?: number;
  globalBurst?: number;
  globalRps?: number;
  globalRpsBurst?: number;
  maxWsConnections?: number;
  ipRpm?: number;
  ipBurst?: number;
  ipRps?: number;
  ipRpsBurst?: number;
  ipMaxConcurrent?: number;
  queueMaxDepth?: number;
  queueTimeoutMs?: number;
}

export interface GlobalConfigView {
  revision: number;
  globalAccess?: GlobalAccessView;
  globalTraffic?: GlobalTrafficSpec;
  updatedAtMs: number;
}

export interface UpdateGlobalConfigRequest {
  expectedRevision?: number;
  globalAccess?: GlobalAccessInput;
  globalTraffic?: GlobalTrafficSpec;
}

export interface RestoreEpochView {
  restoreEpoch: number;
  governanceRevision: number;
  updatedAtMs: number;
  enforcementStatus: string;
}

export interface GovernanceApi {
  readonly credential: FullWebCredential;
  getStatus(): Promise<GovernanceStatusView>;
  listPolicies(): Promise<PolicyView[]>;
  getPolicy(id: string): Promise<PolicyView>;
  listPolicyBindings(id: string): Promise<PolicyBindingsResponse>;
  createPolicy(req: CreatePolicyRequest): Promise<PolicyView>;
  updatePolicy(id: string, req: UpdatePolicyRequest): Promise<PolicyView>;
  setPolicyState(id: string, req: SetPolicyStateRequest): Promise<PolicyView>;
  deletePolicy(id: string, expectedRevision?: number): Promise<void>;
  pauseKey(keyId: string): Promise<unknown>;
  resumeKey(keyId: string): Promise<unknown>;
  setKeyExpiry(keyId: string, expiresAtMs: number): Promise<unknown>;
  bindKeyPolicy(keyId: string, req: BindKeyPolicyRequest): Promise<KeyBindingView>;
  unbindKeyPolicy(
    keyId: string,
    opts?: { expectedBindingRevision?: number; expectedPolicyId?: string }
  ): Promise<void>;
  getKeyEffectivePolicy(keyId: string): Promise<EffectivePolicyView>;
  getGlobalConfig(): Promise<GlobalConfigView>;
  updateGlobalConfig(req: UpdateGlobalConfigRequest): Promise<GlobalConfigView>;
  listPools(): Promise<PoolView[]>;
  getPool(poolId: string): Promise<PoolView>;
  createPool(req: CreatePoolRequest): Promise<PoolView>;
  updatePool(poolId: string, req: UpdatePoolRequest): Promise<PoolView>;
  setPoolState(poolId: string, req: SetPoolStateRequest): Promise<PoolView>;
  deletePool(poolId: string, expectedRevision?: number): Promise<void>;
  addPoolMember(poolId: string, keyId: string): Promise<PoolMembershipView>;
  removePoolMember(poolId: string, keyId: string): Promise<void>;
  bumpRestoreEpoch(minRestoreEpoch?: number): Promise<RestoreEpochView>;
  listGatewayModels?: () => Promise<ModelInfo[]>;
}

const ID_PATTERN = /^[a-zA-Z0-9_-]+$/;

function safeId(value: string): string {
  if (!ID_PATTERN.test(value)) throw new PublicApiError('routing_unavailable');
  return value;
}

function revisionQuery(expectedRevision?: number): string {
  if (expectedRevision === undefined) return '';
  if (!Number.isSafeInteger(expectedRevision) || expectedRevision < 1) {
    throw new PublicApiError('routing_unavailable');
  }
  return `?expectedRevision=${expectedRevision}`;
}

function isObject(value: unknown): value is Record<string, unknown> {
  return !!value && typeof value === 'object' && !Array.isArray(value);
}

// Validators reject a malformed 2xx body as a malformed upstream response
// (HTTP 502) rather than letting a partial cast reach the console.
function parseScheduleWindow(value: unknown): ScheduleWindowSpec {
  if (
    !isObject(value) ||
    !Array.isArray(value.days) ||
    value.days.length === 0 ||
    value.days.length > 7 ||
    value.days.some((d) => typeof d !== 'number' || !Number.isInteger(d) || d < 0 || d > 6) ||
    typeof value.startMinute !== 'number' ||
    !Number.isInteger(value.startMinute) ||
    value.startMinute < 0 ||
    value.startMinute > 1439 ||
    typeof value.endMinute !== 'number' ||
    !Number.isInteger(value.endMinute) ||
    value.endMinute < 1 ||
    value.endMinute > 1440 ||
    value.startMinute === value.endMinute
  ) {
    throw new PublicApiError('http', 502);
  }
  return {
    days: [...new Set(value.days as number[])].sort((a, b) => a - b),
    startMinute: value.startMinute,
    endMinute: value.endMinute,
  };
}

function parseOptionalScheduleAccess(value: unknown): ScheduleAccessView | undefined {
  if (value === undefined || value === null) return undefined;
  if (
    !isObject(value) ||
    !['allowlist', 'denylist'].includes(String(value.mode)) ||
    typeof value.timezone !== 'string' ||
    value.timezone.trim() === '' ||
    !Array.isArray(value.windows) ||
    value.windows.length === 0 ||
    value.windows.length > 16 ||
    (value.ruleId !== undefined && typeof value.ruleId !== 'string')
  ) {
    throw new PublicApiError('http', 502);
  }
  return {
    ...(value.ruleId ? { ruleId: value.ruleId } : {}),
    mode: value.mode as GovernanceAccessMode,
    timezone: value.timezone,
    windows: value.windows.map(parseScheduleWindow),
  };
}

function parseOptionalAnomalyIpBan(value: unknown): AnomalyIPBanView | undefined {
  if (value === undefined || value === null) return undefined;
  if (
    !isObject(value) ||
    typeof value.enabled !== 'boolean' ||
    typeof value.failureThreshold !== 'number' ||
    !Number.isInteger(value.failureThreshold) ||
    value.failureThreshold < 1 ||
    value.failureThreshold > 10000 ||
    typeof value.windowSeconds !== 'number' ||
    !Number.isInteger(value.windowSeconds) ||
    value.windowSeconds < 1 ||
    value.windowSeconds > 86400 ||
    typeof value.banDurationSeconds !== 'number' ||
    !Number.isInteger(value.banDurationSeconds) ||
    value.banDurationSeconds < 1 ||
    value.banDurationSeconds > 86400 ||
    (value.ruleId !== undefined && typeof value.ruleId !== 'string') ||
    (value.maxTrackedIps !== undefined &&
      (typeof value.maxTrackedIps !== 'number' ||
        !Number.isInteger(value.maxTrackedIps) ||
        value.maxTrackedIps < 0 ||
        (value.maxTrackedIps > 0 && (value.maxTrackedIps < 64 || value.maxTrackedIps > 4096)))) ||
    (value.exemptCidrs !== undefined &&
      (!Array.isArray(value.exemptCidrs) ||
        value.exemptCidrs.length > 256 ||
        value.exemptCidrs.some((entry) => typeof entry !== 'string')))
  ) {
    throw new PublicApiError('http', 502);
  }
  return {
    ...(value.ruleId ? { ruleId: value.ruleId } : {}),
    enabled: value.enabled,
    failureThreshold: value.failureThreshold,
    windowSeconds: value.windowSeconds,
    banDurationSeconds: value.banDurationSeconds,
    ...(value.maxTrackedIps && value.maxTrackedIps > 0
      ? { maxTrackedIps: value.maxTrackedIps }
      : {}),
    ...(value.exemptCidrs && value.exemptCidrs.length > 0
      ? { exemptCidrs: [...(value.exemptCidrs as string[])] }
      : {}),
  };
}

function validateOptionalQueueFields(value: unknown): void {
  if (value === undefined || value === null) return;
  if (!isObject(value)) throw new PublicApiError('http', 502);
  if (
    value.queueMaxDepth !== undefined &&
    (typeof value.queueMaxDepth !== 'number' ||
      !Number.isInteger(value.queueMaxDepth) ||
      value.queueMaxDepth < 0)
  ) {
    throw new PublicApiError('http', 502);
  }
  if (
    value.queueTimeoutMs !== undefined &&
    (typeof value.queueTimeoutMs !== 'number' ||
      !Number.isInteger(value.queueTimeoutMs) ||
      value.queueTimeoutMs < 0)
  ) {
    throw new PublicApiError('http', 502);
  }
}

function parsePolicyView(value: unknown): PolicyView {
  if (
    !isObject(value) ||
    typeof value.id !== 'string' ||
    typeof value.name !== 'string' ||
    typeof value.revision !== 'number' ||
    !Array.isArray(value.rules) ||
    !['active', 'disabled'].includes(String(value.state)) ||
    !['observed', 'soft', 'hard'].includes(String(value.enforcement)) ||
    !['notify', 'reject'].includes(String(value.action)) ||
    typeof value.boundKeyCount !== 'number'
  ) {
    throw new PublicApiError('http', 502);
  }
  validateOptionalQueueFields(value.traffic);
  const scheduleAccess = parseOptionalScheduleAccess(value.scheduleAccess);
  const result = { ...(value as unknown as PolicyView) };
  if (scheduleAccess) {
    result.scheduleAccess = scheduleAccess;
  } else {
    delete result.scheduleAccess;
  }
  return result;
}

// The Go server wraps mutations in a named envelope: `{ policy, enforcementStatus }`
// and `{ pool, enforcementStatus }`. The wrapper is required (never cast through),
// while `enforcementStatus` is optional for compatibility with minimal fixtures.
function parsePolicyMutation(value: unknown): PolicyView {
  if (!isObject(value) || !('policy' in value)) throw new PublicApiError('http', 502);
  if ('enforcementStatus' in value && typeof value.enforcementStatus !== 'string') {
    throw new PublicApiError('http', 502);
  }
  return parsePolicyView(value.policy);
}

function parsePoolMutation(value: unknown): PoolView {
  if (!isObject(value) || !('pool' in value)) throw new PublicApiError('http', 502);
  if ('enforcementStatus' in value && typeof value.enforcementStatus !== 'string') {
    throw new PublicApiError('http', 502);
  }
  return parsePool(value.pool);
}

function parseGlobalConfigMutation(value: unknown): GlobalConfigView {
  if (!isObject(value) || !('globalConfig' in value)) throw new PublicApiError('http', 502);
  if ('enforcementStatus' in value && typeof value.enforcementStatus !== 'string') {
    throw new PublicApiError('http', 502);
  }
  return parseGlobalConfig(value.globalConfig);
}

function parseBindingMutation(value: unknown): KeyBindingView {
  if (
    !isObject(value) ||
    !('binding' in value) ||
    !isObject(value.binding) ||
    typeof value.binding.apiKeyId !== 'string' ||
    typeof value.binding.policyId !== 'string' ||
    typeof value.binding.revision !== 'number' ||
    typeof value.binding.enabled !== 'boolean'
  ) {
    throw new PublicApiError('http', 502);
  }
  if ('enforcementStatus' in value && typeof value.enforcementStatus !== 'string') {
    throw new PublicApiError('http', 502);
  }
  return value.binding as unknown as KeyBindingView;
}

function parsePoolMembershipMutation(value: unknown): PoolMembershipView {
  if (
    !isObject(value) ||
    !('membership' in value) ||
    !isObject(value.membership) ||
    typeof value.membership.poolId !== 'string' ||
    typeof value.membership.apiKeyId !== 'string' ||
    typeof value.membership.created !== 'boolean'
  ) {
    throw new PublicApiError('http', 502);
  }
  if ('enforcementStatus' in value && typeof value.enforcementStatus !== 'string') {
    throw new PublicApiError('http', 502);
  }
  return value.membership as unknown as PoolMembershipView;
}

function parseBinding(value: unknown): PolicyBindingSummaryItem {
  if (
    !isObject(value) ||
    typeof value.apiKeyId !== 'string' ||
    typeof value.bindingRevision !== 'number' ||
    typeof value.enabled !== 'boolean' ||
    typeof value.paused !== 'boolean' ||
    !['active', 'paused', 'expired', 'revoked'].includes(String(value.lifecycle))
  ) {
    throw new PublicApiError('http', 502);
  }
  return value as unknown as PolicyBindingSummaryItem;
}

function parsePool(value: unknown): PoolView {
  if (
    !isObject(value) ||
    typeof value.id !== 'string' ||
    typeof value.name !== 'string' ||
    typeof value.revision !== 'number' ||
    !['active', 'disabled'].includes(String(value.state)) ||
    !Array.isArray(value.rules) ||
    typeof value.memberCount !== 'number'
  ) {
    throw new PublicApiError('http', 502);
  }
  return value as unknown as PoolView;
}

function parseGlobalConfig(value: unknown): GlobalConfigView {
  if (!isObject(value) || typeof value.revision !== 'number') {
    throw new PublicApiError('http', 502);
  }
  validateOptionalQueueFields(value.globalTraffic);
  const result = { ...(value as unknown as GlobalConfigView) };
  if (value.globalAccess !== undefined && value.globalAccess !== null) {
    if (!isObject(value.globalAccess)) {
      throw new PublicApiError('http', 502);
    }
    const scheduleAccess = parseOptionalScheduleAccess(value.globalAccess.scheduleAccess);
    const anomalyIpBan = parseOptionalAnomalyIpBan(value.globalAccess.anomalyIpBan);
    const normalizedAccess: GlobalAccessView = {
      ...(value.globalAccess as unknown as GlobalAccessView),
    };
    if (scheduleAccess) {
      normalizedAccess.scheduleAccess = scheduleAccess;
    } else {
      delete normalizedAccess.scheduleAccess;
    }
    if (anomalyIpBan) {
      normalizedAccess.anomalyIpBan = anomalyIpBan;
    } else {
      delete normalizedAccess.anomalyIpBan;
    }
    result.globalAccess = normalizedAccess;
  }
  return result;
}

function parseEffectivePolicy(value: unknown): EffectivePolicyView {
  if (
    !isObject(value) ||
    typeof value.apiKeyId !== 'string' ||
    !['active', 'paused', 'expired', 'revoked'].includes(String(value.lifecycle)) ||
    typeof value.paused !== 'boolean' ||
    !Array.isArray(value.quotaRules) ||
    !Array.isArray(value.recentDecisions)
  ) {
    throw new PublicApiError('http', 502);
  }
  validateOptionalQueueFields(value.traffic);
  const scheduleAccess = parseOptionalScheduleAccess(value.scheduleAccess);
  const result = { ...(value as unknown as EffectivePolicyView) };
  if (scheduleAccess) {
    result.scheduleAccess = scheduleAccess;
  } else {
    delete result.scheduleAccess;
  }
  return result;
}

export function createGovernanceApi(
  client: PublicApiClient,
  credential: FullWebCredential
): GovernanceApi {
  const auth = credential;
  return {
    credential: auth,
    getStatus: () => client.get<GovernanceStatusView>('cpamp/governance/status', auth),
    listPolicies: async () =>
      asPolicyList(await client.get<unknown>('cpamp/governance/policies', auth)),
    getPolicy: async (id) =>
      parsePolicyView(await client.get<unknown>(`cpamp/governance/policies/${safeId(id)}`, auth)),
    listPolicyBindings: async (id) =>
      asBindings(
        await client.get<unknown>(`cpamp/governance/policies/${safeId(id)}/bindings`, auth)
      ),
    createPolicy: async (req) =>
      parsePolicyMutation(await client.post<unknown>('cpamp/governance/policies', req, auth)),
    updatePolicy: async (id, req) =>
      parsePolicyMutation(
        await client.put<unknown>(`cpamp/governance/policies/${safeId(id)}`, req, auth)
      ),
    setPolicyState: async (id, req) =>
      parsePolicyMutation(
        await client.post<unknown>(`cpamp/governance/policies/${safeId(id)}/state`, req, auth)
      ),
    deletePolicy: async (id, expectedRevision) => {
      const resource = `cpamp/governance/policies/${safeId(id)}${revisionQuery(expectedRevision)}`;
      await deleteResource(client, resource, auth);
    },
    pauseKey: async (keyId) => client.post<unknown>(`api-keys/${safeId(keyId)}/pause`, {}, auth),
    resumeKey: async (keyId) => client.post<unknown>(`api-keys/${safeId(keyId)}/resume`, {}, auth),
    setKeyExpiry: async (keyId, expiresAtMs) =>
      client.put<unknown>(`api-keys/${safeId(keyId)}/expiry`, { expiresAtMs }, auth),
    bindKeyPolicy: async (keyId, req) =>
      parseBindingMutation(await client.put<unknown>(`api-keys/${safeId(keyId)}/policy`, req, auth)),
    unbindKeyPolicy: async (keyId, opts) => {
      const params: string[] = [];
      if (opts?.expectedBindingRevision !== undefined) {
        if (
          !Number.isSafeInteger(opts.expectedBindingRevision) ||
          opts.expectedBindingRevision < 1
        ) {
          throw new PublicApiError('routing_unavailable');
        }
        params.push(`expectedBindingRevision=${opts.expectedBindingRevision}`);
      }
      if (opts?.expectedPolicyId !== undefined) {
        if (!/^[a-f0-9]{32}$/.test(opts.expectedPolicyId)) {
          throw new PublicApiError('routing_unavailable');
        }
        params.push(`expectedPolicyId=${opts.expectedPolicyId}`);
      }
      const query = params.length ? `?${params.join('&')}` : '';
      await deleteResource(client, `api-keys/${safeId(keyId)}/policy${query}`, auth);
    },
    getKeyEffectivePolicy: async (keyId) =>
      parseEffectivePolicy(
        await client.get<unknown>(`api-keys/${safeId(keyId)}/effective-policy`, auth)
      ),
    getGlobalConfig: async () =>
      parseGlobalConfig(await client.get<unknown>('cpamp/governance/global', auth)),
    updateGlobalConfig: async (req) =>
      parseGlobalConfigMutation(await client.put<unknown>('cpamp/governance/global', req, auth)),
    listPools: async () => asPoolList(await client.get<unknown>('cpamp/governance/pools', auth)),
    getPool: async (poolId) =>
      parsePool(await client.get<unknown>(`cpamp/governance/pools/${safeId(poolId)}`, auth)),
    createPool: async (req) =>
      parsePoolMutation(await client.post<unknown>('cpamp/governance/pools', req, auth)),
    updatePool: async (poolId, req) =>
      parsePoolMutation(
        await client.put<unknown>(`cpamp/governance/pools/${safeId(poolId)}`, req, auth)
      ),
    setPoolState: async (poolId, req) =>
      parsePoolMutation(
        await client.post<unknown>(`cpamp/governance/pools/${safeId(poolId)}/state`, req, auth)
      ),
    deletePool: async (poolId, expectedRevision) => {
      const resource = `cpamp/governance/pools/${safeId(poolId)}${revisionQuery(expectedRevision)}`;
      await deleteResource(client, resource, auth);
    },
    addPoolMember: async (poolId, keyId) =>
      parsePoolMembershipMutation(
        await client.put<unknown>(
          `cpamp/governance/pools/${safeId(poolId)}/members/${safeId(keyId)}`,
          {},
          auth
        )
      ),
    removePoolMember: async (poolId, keyId) => {
      await deleteResource(
        client,
        `cpamp/governance/pools/${safeId(poolId)}/members/${safeId(keyId)}`,
        auth
      );
    },
    bumpRestoreEpoch: async (minRestoreEpoch) => {
      if (
        minRestoreEpoch !== undefined &&
        (!Number.isSafeInteger(minRestoreEpoch) || minRestoreEpoch < 2)
      ) {
        throw new PublicApiError('routing_unavailable');
      }
      const body = minRestoreEpoch === undefined ? {} : { minRestoreEpoch };
      const value = await client.post<unknown>('cpamp/governance/restore-epoch', body, auth);
      if (!isObject(value) || typeof value.restoreEpoch !== 'number') {
        throw new PublicApiError('http', 502);
      }
      return value as unknown as RestoreEpochView;
    },
    listGatewayModels: async () => {
      const payload = await client.get<unknown>('cpamp/v1/models', auth);
      return normalizeModelList(payload, { dedupe: true });
    },
  };
}

async function deleteResource(
  client: PublicApiClient,
  resource: string,
  credential: FullWebCredential
): Promise<void> {
  if (!client.delete) throw new PublicApiError('routing_unavailable');
  await client.delete(resource, { credential });
}

function asPolicyList(value: unknown): PolicyView[] {
  if (!isObject(value) || !Array.isArray(value.policies)) {
    throw new PublicApiError('http', 502);
  }
  return value.policies.map(parsePolicyView);
}

function asBindings(value: unknown): PolicyBindingsResponse {
  if (!isObject(value) || typeof value.policyId !== 'string' || !Array.isArray(value.bindings)) {
    throw new PublicApiError('http', 502);
  }
  return {
    policyId: value.policyId,
    bindings: value.bindings.map(parseBinding),
  };
}

function asPoolList(value: unknown): PoolView[] {
  if (!isObject(value) || !Array.isArray(value.pools)) {
    throw new PublicApiError('http', 502);
  }
  return value.pools.map(parsePool);
}

/**
 * clonePolicyDraft turns a saved policy into a create request with every
 * server-issued identity removed. Rule IDs are non-reusable once retired, so a
 * clone that carried them would be refused with `governance_rule_id_retired`.
 */
export function clonePolicyDraft(policy: PolicyView, copySuffix: string): CreatePolicyRequest {
  const draft: CreatePolicyRequest = {
    name: `${policy.name}${copySuffix}`.slice(0, 128),
    enforcement: policy.enforcement,
    action: policy.action,
    rules: policy.rules.map((rule) => ({
      metric: rule.metric,
      enforcement: rule.enforcement,
      action: rule.action,
      durability: rule.durability,
      limitValue: rule.limitValue,
      ...(rule.modelSelector ? { modelSelector: rule.modelSelector } : {}),
      window: { ...rule.window },
    })),
    ...(policy.traffic ? { traffic: stripTrafficIds(policy.traffic) } : {}),
    ...(policy.modelAccess ? { modelAccess: stripModelAccessIds(policy.modelAccess) } : {}),
    ...(policy.ipAccess ? { ipAccess: stripIpAccessIds(policy.ipAccess) } : {}),
    ...(policy.endpointAccess
      ? { endpointAccess: stripEndpointAccessIds(policy.endpointAccess) }
      : {}),
    ...(policy.scheduleAccess
      ? { scheduleAccess: stripScheduleAccessIds(policy.scheduleAccess) }
      : {}),
  };
  return draft;
}

function stripTrafficIds(traffic: TrafficView): TrafficView {
  return {
    ...(traffic.rpm ? { rpm: traffic.rpm } : {}),
    ...(traffic.burst ? { burst: traffic.burst } : {}),
    ...(traffic.rps ? { rps: traffic.rps } : {}),
    ...(traffic.rpsBurst ? { rpsBurst: traffic.rpsBurst } : {}),
    ...(traffic.maxConcurrent ? { maxConcurrent: traffic.maxConcurrent } : {}),
    ...(traffic.maxWsConnections ? { maxWsConnections: traffic.maxWsConnections } : {}),
    ...(traffic.maxRequestBodyBytes ? { maxRequestBodyBytes: traffic.maxRequestBodyBytes } : {}),
    ...(traffic.queueMaxDepth ? { queueMaxDepth: traffic.queueMaxDepth } : {}),
    ...(traffic.queueTimeoutMs ? { queueTimeoutMs: traffic.queueTimeoutMs } : {}),
    ...(traffic.modelLimits?.length
      ? {
          modelLimits: traffic.modelLimits.map((limit) => ({
            model: limit.model,
            ...(limit.rpm ? { rpm: limit.rpm } : {}),
            ...(limit.burst ? { burst: limit.burst } : {}),
            ...(limit.rps ? { rps: limit.rps } : {}),
            ...(limit.rpsBurst ? { rpsBurst: limit.rpsBurst } : {}),
            ...(limit.maxConcurrent ? { maxConcurrent: limit.maxConcurrent } : {}),
          })),
        }
      : {}),
  };
}

function stripModelAccessIds(access: ModelAccessView): ModelAccessView {
  return {
    mode: access.mode,
    models: [...access.models],
    denyReservedPrefixes: access.denyReservedPrefixes,
  };
}

function stripIpAccessIds(access: IPAccessView): IPAccessView {
  return { mode: access.mode, cidrs: [...access.cidrs] };
}

function stripEndpointAccessIds(access: EndpointAccessView): EndpointAccessView {
  return {
    mode: access.mode,
    ...(access.protocols?.length ? { protocols: [...access.protocols] } : {}),
    ...(access.endpoints?.length ? { endpoints: [...access.endpoints] } : {}),
    ...(access.denyUngovernedSpecialPaths ? { denyUngovernedSpecialPaths: true } : {}),
  };
}

function stripScheduleAccessIds(access: ScheduleAccessView): ScheduleAccessView {
  return {
    mode: access.mode,
    timezone: access.timezone,
    windows: access.windows.map((window) => ({
      days: [...window.days],
      startMinute: window.startMinute,
      endMinute: window.endMinute,
    })),
  };
}

/**
 * Governance capability state derived from `getStatus()`. An External install
 * answers `supported: false`, and older External servers answer 501 with
 * `governance_unsupported_in_external_mode`; both land on the same state.
 */
export type GovernanceCapabilityState =
  | { kind: 'loading' }
  | { kind: 'embedded_enabled'; status: GovernanceStatusView }
  | { kind: 'embedded_disabled'; status: GovernanceStatusView }
  | { kind: 'external_unsupported'; status?: GovernanceStatusView }
  | { kind: 'incomplete'; status: GovernanceStatusView }
  | { kind: 'error'; error: unknown };

export function deriveGovernanceCapability(
  status: GovernanceStatusView | null,
  error?: unknown
): GovernanceCapabilityState {
  // A pre-Stage-5A External Manager answers the status probe with 501
  // `governance_unsupported_in_external_mode`; both shapes mean the same state.
  if (
    error instanceof PublicApiError &&
    error.status === 501 &&
    (error.code === 'governance_unsupported_in_external_mode' || !error.code)
  ) {
    return { kind: 'external_unsupported' };
  }
  if (error) return { kind: 'error', error };
  if (!status) return { kind: 'loading' };
  if (!status.supported) {
    if (status.reason === 'governance_unsupported_in_external_mode') {
      return { kind: 'external_unsupported', status };
    }
    return { kind: 'incomplete', status };
  }
  if (!status.enforcementEnabled) {
    return { kind: 'embedded_disabled', status };
  }
  return { kind: 'embedded_enabled', status };
}

/** The localized message for a governance error, with a bounded fallback. */
export function formatGovernanceError(err: unknown, lang: string): string {
  if (err instanceof PublicApiError) {
    switch (err.code) {
      case 'governance_revision_conflict':
        return governanceText(lang, 'errorRevisionConflict');
      case 'governance_policy_in_use':
        return governanceText(lang, 'errorPolicyInUse');
      case 'governance_pool_in_use':
        return governanceText(lang, 'errorPoolInUse');
      case 'governance_pool_limit_exceeded':
        return governanceText(lang, 'errorPoolLimitExceeded');
      case 'governance_unsupported_in_external_mode':
        return governanceText(lang, 'errorUnsupportedExternal');
      case 'governance_enforcement_disabled':
        return governanceText(lang, 'errorEnforcementDisabled');
      case 'governance_invalid_request':
        return err.detail
          ? governanceText(lang, 'errorInvalidRequest', { detail: err.detail })
          : governanceText(lang, 'errorInvalidRequestGeneric');
      case 'governance_not_found':
        return governanceText(lang, 'errorNotFound');
      case 'governance_rule_id_retired':
        return governanceText(lang, 'errorRuleIdRetired');
      case 'governance_superseded_key':
      case 'governance_key_retired':
        return governanceText(lang, 'errorSupersededKey');
      default:
        break;
    }
    if (err.kind === 'authentication') return governanceText(lang, 'errorAuthentication');
    if (err.kind === 'routing_unavailable') return governanceText(lang, 'errorUnavailable');
    if (err.kind === 'network') return governanceText(lang, 'errorNetwork');
    if (err.status === 502) return governanceText(lang, 'errorMalformed');
    return governanceText(lang, 'errorGeneric');
  }
  return governanceText(lang, 'errorGeneric');
}

export type GovernanceErrorKind = PublicApiErrorKind;
