// Stage 5A Policy create / edit / duplicate modal (P02 + P05).
// The editor keeps the enforcement x action x durability x metric matrix
// visible in the UI: every combination offered here mirrors the backend's
// validation rules, so a saved draft never carries an illegal combination.
import { useEffect, useMemo, useRef, useState, type FormEvent } from 'react';
import { Button } from '@/components/ui/Button';
import { Modal } from '@/components/ui/Modal';
import {
  governanceText,
  governanceWeekdayKey,
  type GovernanceTextKey,
} from '../../i18n/governanceWorkspace';
import {
  formatGovernanceError,
  type CreatePolicyRequest,
  type GovernanceAccessMode,
  type GovernanceAction,
  type GovernanceApi,
  type GovernanceDurability,
  type GovernanceEnforcement,
  type GovernanceMetric,
  type GovernanceWindowKind,
  type ModelAccessView,
  type ModelTrafficSpec,
  type PolicyView,
  type QuotaRuleView,
  type QuotaWindowSpec,
  type ScheduleAccessView,
  type ScheduleWindowSpec,
  type TrafficView,
} from '../governanceApi';
import styles from './governance.module.scss';
import {
  formatScheduleMinute,
  isValidScheduleTimezone,
  MAX_POLICY_QUEUE_DEPTH,
  MAX_QUEUE_TIMEOUT_MS,
  MAX_SAFE_INT32,
  MAX_SCHEDULE_END_MINUTE,
  MAX_SCHEDULE_START_MINUTE,
  MAX_SCHEDULE_WINDOWS,
  MAX_TRAFFIC_REQUEST_BODY_BYTES,
  MIN_SCHEDULE_END_MINUTE,
  normalizeScheduleDays,
  parseScheduleTime,
  parseStrictSafeInt,
} from './governanceNumeric';
import {
  formatDurationMs,
  formatLocalDateTimeInput,
  formatMicroUsd,
  formatProtocolDisplay,
  parseAnchorAtMs,
} from './governanceFormat';

const MAX_RULES = 16;
const MAX_NAME_LENGTH = 128;
const MAX_MODEL_LIMITS = 32;
const MAX_HARD_ROLLING_REQUEST_LIMIT = 10000;
const MAX_WINDOW_DURATION_MS = 366 * 24 * 60 * 60 * 1000;
const MAX_CALENDAR_MONTHS = 12;
const MAX_MODEL_ACCESS_ENTRIES = 256;
const MAX_IP_ACCESS_ENTRIES = 256;
const MAX_ENDPOINT_PROTOCOLS = 32;
const MAX_ENDPOINT_PATHS = 64;
const MAX_REQUEST_BODY_BYTES = MAX_TRAFFIC_REQUEST_BODY_BYTES;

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

export type PolicyEditorMode = 'create' | 'edit' | 'clone';

export interface PolicyEditorModalProps {
  api: GovernanceApi;
  lang: string;
  mode: PolicyEditorMode;
  /** Existing policy for edit/clone; null for create. */
  policy?: PolicyView | null;
  /** Initial draft (clone mode supplies the stripped clone draft). */
  initialDraft?: CreatePolicyRequest | null;
  readOnly: boolean;
  onClose: () => void;
  onSaved: (policy: PolicyView, mode: PolicyEditorMode) => void;
}

type RuleDraft = {
  key: string;
  id?: string;
  metric: GovernanceMetric;
  enforcement: GovernanceEnforcement;
  action: GovernanceAction;
  durability: GovernanceDurability;
  limitValue: string;
  modelSelector: string;
  windowKind: GovernanceWindowKind;
  windowMode: 'duration' | 'calendar';
  durationMs: string;
  calendarMonths: string;
  anchorAtMs: string;
  originalAnchorAtMs?: number;
  originalAnchorText?: string;
  timezone: string;
};

type ModelLimitDraft = {
  key: string;
  ruleId?: string;
  model: string;
  rpm: string;
  burst: string;
  rps: string;
  rpsBurst: string;
  maxConcurrent: string;
};

type ModelAccessDraft = {
  enabled: boolean;
  mode: GovernanceAccessMode;
  modelsText: string;
  denyReservedPrefixes: boolean;
};

type IpAccessDraft = {
  enabled: boolean;
  mode: GovernanceAccessMode;
  cidrsText: string;
};

type EndpointAccessDraft = {
  enabled: boolean;
  mode: GovernanceAccessMode;
  protocols: string[];
  endpointsText: string;
  denyUngovernedSpecialPaths: boolean;
};

type ScheduleWindowDraft = {
  key: string;
  days: number[];
  startTime: string;
  endTime: string;
};

type ScheduleAccessDraft = {
  enabled: boolean;
  ruleId?: string;
  mode: GovernanceAccessMode;
  timezone: string;
  windows: ScheduleWindowDraft[];
};

type TrafficDraft = {
  rpm: string;
  burst: string;
  rps: string;
  rpsBurst: string;
  maxConcurrent: string;
  maxWsConnections: string;
  maxRequestBodyBytes: string;
  queueMaxDepth: string;
  queueTimeoutMs: string;
  modelLimits: ModelLimitDraft[];
};

interface DraftState {
  name: string;
  enforcement: GovernanceEnforcement;
  action: GovernanceAction;
  rules: RuleDraft[];
  modelAccess: ModelAccessDraft;
  ipAccess: IpAccessDraft;
  endpointAccess: EndpointAccessDraft;
  scheduleAccess: ScheduleAccessDraft;
  traffic: TrafficDraft;
}

/**
 * Extra panel-local copy for strings that are not (yet) part of the shared
 * governanceWorkspace dictionary. Kept local to the policies editors so the
 * shared i18n file stays untouched by this slice.
 */
type LocalCopyKey =
  | 'policyFormAccess'
  | 'policyFormNotes'
  | 'policyNameHelp'
  | 'policyDefaultEnforcement'
  | 'policyDefaultEnforcementHelp'
  | 'policyWindowDurationHelp'
  | 'modelSelectorEntryHelp'
  | 'policyEditNameRequired'
  | 'policyEditNameTooLong'
  | 'policyEditLimitInvalid'
  | 'policyEditIllegalCombination'
  | 'policyEditIllegalCostCombination'
  | 'policyEditIllegalTokenHard'
  | 'policyEditHardRollingLimit'
  | 'policyEditWindowInvalid'
  | 'policyEditFixedAnchorRequired'
  | 'policyEditTrafficInvalid'
  | 'policyEditModelLimitsTooMany'
  | 'policyEditModelLimitInvalid'
  | 'policyEditModelLimitDuplicate'
  | 'policyEditModelLimitBurst'
  | 'policyEditModelLimitEmpty'
  | 'policyEditModelAccessTooMany'
  | 'policyEditModelAccessDuplicate'
  | 'policyEditIpAccessTooMany'
  | 'policyEditIpDenylistRequiresCidr'
  | 'policyEditEndpointTooManyProtocols'
  | 'policyEditEndpointTooManyPaths'
  | 'policyEditEndpointPathInvalid'
  | 'policyEditEndpointDenylistRequiresEntry'
  | 'policyEditCostCaveat'
  | 'policyEditCostHoldNote'
  | 'policyEditTokenHardHold'
  | 'policyEditValidationSummary'
  | 'policyModelAccessEntryScopeLabel'
  | 'policyModelAccessEmptyAllowlistWarning'
  | 'policyEditPendingNote'
  | 'policyEditNoUsageResetNote'
  | 'policyEditChannelScopeNote'
  | 'policyCloneTitle'
  | 'policyCloneNoticeTitle'
  | 'policyCloneNotice'
  | 'policyEditImpactTitle'
  | 'policyEditImpactHelp'
  | 'policyEditImpactBindings'
  | 'policyEditImpactPendingNote'
  | 'policyEditConfirmSave'
  | 'policyMixedEnforcement'
  | 'policyRuleIndependentScopeNote'
  | 'policyListCount'
  | 'policyFilterBinding'
  | 'policyFilterBindingAll'
  | 'policyFilterBindingBound'
  | 'policyFilterBindingUnbound'
  | 'policyFilterEnforcement'
  | 'policyFilterEnforcementAll'
  | 'policyFilterEmpty'
  | 'policyViewMode'
  | 'policyViewTable'
  | 'policyViewCard'
  | 'policyDeleteGuardOpenBindings'
  | 'policyDeleteAuditNote';

const LOCAL_COPY: Record<'en' | 'zh' | 'tw' | 'ru', Record<LocalCopyKey, string>> = {
  en: {
    policyFormAccess: 'Access scope',
    policyFormNotes: 'Enforcement & saving notes',
    policyNameHelp: 'Required. 1–128 characters. Used to identify the policy in lists and bindings.',
    policyDefaultEnforcement: 'Default enforcement',
    policyDefaultEnforcementHelp:
      'New quota rules inherit this enforcement level. Each rule can still override it within the supported combinations.',
    policyWindowDurationHelp:
      'Window length in milliseconds (rolling, fixed, or from first use). Use calendar months plus a timezone instead of ambiguous short values.',
    modelSelectorEntryHelp:
      'Optional canonical model name. Applies to the entry requested model, not to a final channel or provider.',
    policyEditNameRequired: 'Policy name is required.',
    policyEditNameTooLong: 'Policy name must be at most {max} characters.',
    policyEditLimitInvalid: '{rule}: limit must be a positive integer.',
    policyEditIllegalCombination: '{rule}: this enforcement, action, and durability combination is not allowed.',
    policyEditIllegalCostCombination:
      '{rule}: cost quotas currently support observed-only mode. Soft and hard blocking are not available for cost rules.',
    policyEditIllegalTokenHard:
      '{rule}: token quotas support observed-only and soft enforcement. Hard blocking is not available for token rules.',
    policyEditHardRollingLimit:
      '{rule}: hard rolling request limit cannot exceed {max}.',
    policyEditWindowInvalid: '{rule}: enter a valid window duration or calendar months with IANA timezone.',
    policyEditFixedAnchorRequired: '{rule}: fixed window requires an anchor time.',
    policyEditTrafficInvalid: 'Traffic limit "{field}" must be a non-negative integer.',
    policyEditModelLimitsTooMany: 'At most {max} per-model traffic limits are supported.',
    policyEditModelLimitInvalid: 'Each per-model traffic limit needs a model name and non-negative integers.',
    policyEditModelLimitDuplicate: 'Duplicate per-model traffic limit for "{model}".',
    policyEditModelLimitBurst: '{model}: burst requires a positive base rate.',
    policyEditModelLimitEmpty: '{model}: set at least one of rpm, rps, or max concurrent.',
    policyEditModelAccessTooMany: 'At most {max} model access entries are supported.',
    policyEditModelAccessDuplicate: 'Duplicate model access entry "{model}".',
    policyEditIpAccessTooMany: 'At most {max} IP access entries are supported.',
    policyEditIpDenylistRequiresCidr: 'An IP denylist requires at least one CIDR entry.',
    policyEditEndpointTooManyProtocols: 'At most {max} endpoint protocols are supported.',
    policyEditEndpointTooManyPaths: 'At most {max} endpoint paths are supported.',
    policyEditEndpointPathInvalid: 'Endpoint path "{path}" must start with / and contain no query or fragment.',
    policyEditEndpointDenylistRequiresEntry:
      'An endpoint denylist requires a protocol, an endpoint path, or deny ungoverned special paths.',
    policyEditCostCaveat:
      'Cost quotas currently support observed-only mode. Soft and hard blocking are not available for cost rules.',
    policyEditCostHoldNote:
      'Soft and hard blocking are not available for cost quotas; only observed-only rules can be submitted.',
    policyEditTokenHardHold:
      'Token quotas support observed-only and soft enforcement. Hard blocking is not available for token rules.',
    policyEditValidationSummary: 'Fix the highlighted fields before saving.',
    policyModelAccessEntryScopeLabel:
      'Scope: entry requested model (matches the model requested at the gateway entry, not final channel/provider/credential routing).',
    policyModelAccessEmptyAllowlistWarning:
      'Empty allowlist denies all models while this rule is active.',
    policyEditPendingNote:
      'After saving, policy updates remain pending until the gateway refreshes its policy snapshot. Saved does not mean immediately active everywhere.',
    policyEditNoUsageResetNote:
      'Saving a policy change never clears existing usage. Existing counters stay as they are.',
    policyEditChannelScopeNote:
      'Channel/model/provider/credential strict isolation is not configured here.',
    policyCloneTitle: 'Duplicate access policy',
    policyCloneNoticeTitle: 'Duplicated policy draft',
    policyCloneNotice:
      'Rules are copied with new IDs. Bound API keys are NOT copied; the new policy starts unbound.',
    policyEditImpactTitle: 'Confirm impact before saving',
    policyEditImpactHelp: 'Review what changes for bound API keys before saving.',
    policyEditImpactBindings: '{count} bound API key(s) are affected by this change.',
    policyEditImpactPendingNote:
      'Existing usage is not cleared. Changes apply to new requests after the gateway refreshes its policy snapshot.',
    policyEditConfirmSave: 'Confirm and save',
    policyMixedEnforcement: 'Mixed enforcement',
    policyRuleIndependentScopeNote:
      'Rules use independent per-key accounting; each rule carries its own enforcement mode and guarantee scope.',
    policyListCount: 'Showing {shown} of {total} policies',
    policyFilterBinding: 'Bound keys',
    policyFilterBindingAll: 'All',
    policyFilterBindingBound: 'Bound',
    policyFilterBindingUnbound: 'Unbound',
    policyFilterEnforcement: 'Enforcement mode',
    policyFilterEnforcementAll: 'All modes',
    policyFilterEmpty: 'No policies match the current search and filters.',
    policyViewMode: 'View mode',
    policyViewTable: 'Table',
    policyViewCard: 'Cards',
    policyDeleteGuardOpenBindings: 'Open bound keys',
    policyDeleteAuditNote: 'Deletion is permanent, while the audit history is retained.',
  },
  zh: {
    policyFormAccess: '访问范围',
    policyFormNotes: '执行与保存说明',
    policyNameHelp: '必填，1–128 个字符，用于在列表和绑定中标识该策略。',
    policyDefaultEnforcement: '默认执行方式',
    policyDefaultEnforcementHelp:
      '新建配额规则会继承该执行方式，每条规则仍可在支持的组合范围内单独覆盖。',
    policyWindowDurationHelp:
      '滚动、固定或首次使用窗口的时长（毫秒）。避免歧义短值，改用自然月 + IANA 时区。',
    modelSelectorEntryHelp:
      '可选的规范模型名，作用于入口请求模型，而非最终渠道或提供方。',
    policyEditNameRequired: '策略名称为必填项。',
    policyEditNameTooLong: '策略名称最多 {max} 个字符。',
    policyEditLimitInvalid: '{rule}：阈值必须为正整数。',
    policyEditIllegalCombination: '{rule}：该执行方式、动作与持久化组合不合法。',
    policyEditIllegalCostCombination:
      '{rule}：费用配额当前仅支持仅观测模式，暂不开放软/硬限制。',
    policyEditIllegalTokenHard:
      '{rule}：token 配额支持仅观测和软限制模式，暂不开放硬限制。',
    policyEditHardRollingLimit: '{rule}：滚动窗口的硬限制请求上限不得超过 {max}。',
    policyEditWindowInvalid: '{rule}：请填写有效的窗口时长，或自然月数并附带 IANA 时区。',
    policyEditFixedAnchorRequired: '{rule}：固定窗口需要起算锚点时间。',
    policyEditTrafficInvalid: '流量限制“{field}”必须是非负整数。',
    policyEditModelLimitsTooMany: '按模型流量限制最多 {max} 条。',
    policyEditModelLimitInvalid: '按模型流量限制需要模型名和非负整数。',
    policyEditModelLimitDuplicate: '按模型流量限制“{model}”重复。',
    policyEditModelLimitBurst: '{model}：突发值需要正的基础速率。',
    policyEditModelLimitEmpty: '{model}：rpm、rps 或 max concurrent 至少填写一项。',
    policyEditModelAccessTooMany: '模型访问条目最多 {max} 条。',
    policyEditModelAccessDuplicate: '模型访问条目“{model}”重复。',
    policyEditIpAccessTooMany: 'IP 访问条目最多 {max} 条。',
    policyEditIpDenylistRequiresCidr: 'IP 黑名单至少需要一条 CIDR。',
    policyEditEndpointTooManyProtocols: '端点协议最多 {max} 个。',
    policyEditEndpointTooManyPaths: '端点路径最多 {max} 条。',
    policyEditEndpointPathInvalid: '端点路径“{path}”必须以 / 开头且不含查询或片段。',
    policyEditEndpointDenylistRequiresEntry:
      '端点黑名单需要至少一个协议、端点路径或勾选拒绝未治理特殊路径。',
    policyEditCostCaveat:
      '费用配额当前仅支持仅观测模式，暂不开放软/硬限制。',
    policyEditCostHoldNote:
      '费用配额暂不开放软/硬限制，仅可提交仅观测规则。',
    policyEditTokenHardHold:
      'token 配额支持仅观测和软限制模式，暂不开放硬限制。',
    policyEditValidationSummary: '请先修正标出的字段再保存。',
    policyModelAccessEntryScopeLabel:
      '作用域：入口请求模型（匹配网关入口处请求的模型名称，而非最终渠道/提供方/凭证路由隔离）。',
    policyModelAccessEmptyAllowlistWarning: '空白名单在该规则生效时将拒绝所有模型。',
    policyEditPendingNote:
      '保存后，策略更新处于待生效状态，直到网关刷新策略快照。保存成功不等于立即在所有节点生效。',
    policyEditNoUsageResetNote: '保存策略变更不会清空已有用量，现有计数保持不变。',
    policyEditChannelScopeNote: '此处不配置渠道、模型、提供方或凭证的严格隔离。',
    policyCloneTitle: '复制访问策略',
    policyCloneNoticeTitle: '已复制策略草稿',
    policyCloneNotice:
      '规则会被复制并生成新 ID；绑定的 API 密钥不会复制，新策略默认未绑定。',
    policyEditImpactTitle: '保存前确认影响',
    policyEditImpactHelp: '保存前请确认受影响绑定密钥的变化。',
    policyEditImpactBindings: '本次改动影响 {count} 个已绑定 API 密钥。',
    policyEditImpactPendingNote:
      '已有用量不会清空。改动将在网关下一次刷新策略快照后应用于新请求（待生效）。',
    policyEditConfirmSave: '确认并保存',
    policyMixedEnforcement: '混合执行方式',
    policyRuleIndependentScopeNote:
      '各规则按密钥独立计量，每条规则带有各自的执行方式与保障范围。',
    policyListCount: '显示 {shown} / {total} 个策略',
    policyFilterBinding: '绑定情况',
    policyFilterBindingAll: '全部',
    policyFilterBindingBound: '已绑定',
    policyFilterBindingUnbound: '未绑定',
    policyFilterEnforcement: '执行方式',
    policyFilterEnforcementAll: '全部方式',
    policyFilterEmpty: '没有符合当前搜索与筛选条件的策略。',
    policyViewMode: '视图模式',
    policyViewTable: '表格',
    policyViewCard: '卡片',
    policyDeleteGuardOpenBindings: '打开绑定密钥',
    policyDeleteAuditNote: '删除是永久性的，但审计历史会保留。',
  },
  tw: {
    policyFormAccess: '存取範圍',
    policyFormNotes: '執行與儲存說明',
    policyNameHelp: '必填，1–128 個字元，用於在清單與繫結中識別此原則。',
    policyDefaultEnforcement: '預設執行方式',
    policyDefaultEnforcementHelp:
      '新建配額規則會繼承此執行方式，每條規則仍可在支援的組合範圍內覆寫。',
    policyWindowDurationHelp:
      '滾動、固定或首次使用視窗的時長（毫秒）。避免歧義短值，改用自然月 + IANA 時區。',
    modelSelectorEntryHelp:
      '可選的規範模型名稱，作用於入口請求模型，而非最終通道或提供者。',
    policyEditNameRequired: '原則名稱為必填。',
    policyEditNameTooLong: '原則名稱最多 {max} 個字元。',
    policyEditLimitInvalid: '{rule}：上限必須為正整數。',
    policyEditIllegalCombination: '{rule}：此執行方式、動作與持久化組合不合法。',
    policyEditIllegalCostCombination:
      '{rule}：費用配額目前僅支援僅觀測模式，暫不開放軟/硬限制。',
    policyEditIllegalTokenHard:
      '{rule}：token 配額支援僅觀測與軟限制模式，暫不開放硬限制。',
    policyEditHardRollingLimit: '{rule}：滾動視窗的硬限制請求上限不得超過 {max}。',
    policyEditWindowInvalid: '{rule}：請填寫有效的視窗時長，或自然月數並附 IANA 時區。',
    policyEditFixedAnchorRequired: '{rule}：固定視窗需要起算錨點時間。',
    policyEditTrafficInvalid: '流量限制「{field}」必須是非負整數。',
    policyEditModelLimitsTooMany: '按模型流量限制最多 {max} 條。',
    policyEditModelLimitInvalid: '按模型流量限制需要模型名稱與非負整數。',
    policyEditModelLimitDuplicate: '按模型流量限制「{model}」重複。',
    policyEditModelLimitBurst: '{model}：突發值需要正的基礎速率。',
    policyEditModelLimitEmpty: '{model}：rpm、rps 或 max concurrent 至少填寫一項。',
    policyEditModelAccessTooMany: '模型存取項目最多 {max} 條。',
    policyEditModelAccessDuplicate: '模型存取項目「{model}」重複。',
    policyEditIpAccessTooMany: 'IP 存取項目最多 {max} 條。',
    policyEditIpDenylistRequiresCidr: 'IP 黑名單至少需要一條 CIDR。',
    policyEditEndpointTooManyProtocols: '端點協定最多 {max} 個。',
    policyEditEndpointTooManyPaths: '端點路徑最多 {max} 條。',
    policyEditEndpointPathInvalid: '端點路徑「{path}」必須以 / 開頭且不含查詢或片段。',
    policyEditEndpointDenylistRequiresEntry:
      '端點黑名單需要至少一個協定、端點路徑或勾選拒絕未治理特殊路徑。',
    policyEditCostCaveat:
      '費用配額目前僅支援僅觀測模式，暫不開放軟/硬限制。',
    policyEditCostHoldNote:
      '費用配額暫不開放軟/硬限制，僅可提交僅觀測規則。',
    policyEditTokenHardHold:
      'token 配額支援僅觀測與軟限制模式，暫不開放硬限制。',
    policyEditValidationSummary: '請先修正標示的欄位再儲存。',
    policyModelAccessEntryScopeLabel:
      '作用域：入口請求模型（匹配閘道入口處請求的模型名稱，而非最終通道/提供者/憑證路由隔離）。',
    policyModelAccessEmptyAllowlistWarning: '空白名單在該規則生效時將拒絕所有模型。',
    policyEditPendingNote:
      '儲存後，原則更新處於待生效狀態，直到閘道刷新原則快照。儲存成功不等於立即在所有節點生效。',
    policyEditNoUsageResetNote: '儲存原則變更不會清除已有用量，現有計數保持不變。',
    policyEditChannelScopeNote: '此處不設通道、模型、提供者或憑證的嚴格隔離。',
    policyCloneTitle: '複製存取原則',
    policyCloneNoticeTitle: '已複製原則草稿',
    policyCloneNotice:
      '規則會被複製並產生新 ID；繫結的 API 金鑰不會複製，新原則預設未繫結。',
    policyEditImpactTitle: '儲存前確認影響',
    policyEditImpactHelp: '儲存前請確認受影響繫結金鑰的變化。',
    policyEditImpactBindings: '本次變更影響 {count} 個已繫結 API 金鑰。',
    policyEditImpactPendingNote:
      '已有用量不會清除。變更將在閘道下一次刷新原則快照後套用於新請求（待生效）。',
    policyEditConfirmSave: '確認並儲存',
    policyMixedEnforcement: '混合執行方式',
    policyRuleIndependentScopeNote:
      '各規則按金鑰獨立計量，每條規則帶有各自的執行方式與保障範圍。',
    policyListCount: '顯示 {shown} / {total} 個原則',
    policyFilterBinding: '繫結情況',
    policyFilterBindingAll: '全部',
    policyFilterBindingBound: '已繫結',
    policyFilterBindingUnbound: '未繫結',
    policyFilterEnforcement: '執行方式',
    policyFilterEnforcementAll: '全部方式',
    policyFilterEmpty: '沒有符合目前搜尋與篩選條件的原則。',
    policyViewMode: '檢視模式',
    policyViewTable: '表格',
    policyViewCard: '卡片',
    policyDeleteGuardOpenBindings: '開啟繫結金鑰',
    policyDeleteAuditNote: '刪除是永久性的，但稽核歷史會保留。',
  },
  ru: {
    policyFormAccess: 'Область доступа',
    policyFormNotes: 'Применение и примечания к сохранению',
    policyNameHelp: 'Обязательно. 1–128 символов. Используется для идентификации политики в списках и привязках.',
    policyDefaultEnforcement: 'Режим по умолчанию',
    policyDefaultEnforcementHelp:
      'Новые правила квот наследуют этот режим. Каждое правило может переопределить его в пределах поддерживаемых комбинаций.',
    policyWindowDurationHelp:
      'Длительность окна в миллисекундах (скользящего, фиксированного или с первого использования). Для месячных окон используйте календарные месяцы и часовой пояс IANA.',
    modelSelectorEntryHelp:
      'Необязательное каноническое имя модели. Относится к запрошенной модели на входе, а не к итоговому каналу или провайдеру.',
    policyEditNameRequired: 'Имя политики обязательно.',
    policyEditNameTooLong: 'Имя политики должно быть не длиннее {max} символов.',
    policyEditLimitInvalid: '{rule}: лимит должен быть положительным целым числом.',
    policyEditIllegalCombination: '{rule}: недопустимая комбинация режима, действия и долговечности.',
    policyEditIllegalCostCombination:
      '{rule}: для квот по стоимости сейчас поддерживается только режим наблюдения. Мягкая и жёсткая блокировка недоступны.',
    policyEditIllegalTokenHard:
      '{rule}: для квот по токенам поддерживаются только режимы наблюдения и мягкого ограничения. Жёсткая блокировка недоступна.',
    policyEditHardRollingLimit: '{rule}: жёсткий лимит запросов в скользящем окне не может превышать {max}.',
    policyEditWindowInvalid: '{rule}: укажите корректную длительность окна или календарные месяцы с IANA-часовым поясом.',
    policyEditFixedAnchorRequired: '{rule}: для фиксированного окна требуется якорь времени.',
    policyEditTrafficInvalid: 'Ограничение трафика «{field}» должно быть неотрицательным целым числом.',
    policyEditModelLimitsTooMany: 'Не более {max} лимитов трафика на модели.',
    policyEditModelLimitInvalid: 'Для лимита модели нужны имя модели и неотрицательные целые числа.',
    policyEditModelLimitDuplicate: 'Дублирующийся лимит для модели «{model}».',
    policyEditModelLimitBurst: '{model}: burst требует положительной базовой скорости.',
    policyEditModelLimitEmpty: '{model}: задайте хотя бы одно из rpm, rps или max concurrent.',
    policyEditModelAccessTooMany: 'Не более {max} записей доступа к моделям.',
    policyEditModelAccessDuplicate: 'Дублирующаяся запись доступа к модели «{model}».',
    policyEditIpAccessTooMany: 'Не более {max} записей IP-доступа.',
    policyEditIpDenylistRequiresCidr: 'IP-денлист требует хотя бы одну запись CIDR.',
    policyEditEndpointTooManyProtocols: 'Не более {max} протоколов конечных точек.',
    policyEditEndpointTooManyPaths: 'Не более {max} путей конечных точек.',
    policyEditEndpointPathInvalid: 'Путь «{path}» должен начинаться с / и не содержать query или fragment.',
    policyEditEndpointDenylistRequiresEntry:
      'Денлист конечных точек требует протокол, путь или флаг deny ungoverned special paths.',
    policyEditCostCaveat:
      'Квоты по стоимости сейчас поддерживают только режим наблюдения. Мягкая и жёсткая блокировка недоступны.',
    policyEditCostHoldNote:
      'Мягкая и жёсткая блокировка для квот по стоимости недоступны; можно сохранить только правила наблюдения.',
    policyEditTokenHardHold:
      'Квоты по токенам поддерживают режимы наблюдения и мягкого ограничения. Жёсткая блокировка недоступна.',
    policyEditValidationSummary: 'Исправьте отмеченные поля перед сохранением.',
    policyModelAccessEntryScopeLabel:
      'Область: запрошенная модель на входе (проверяет модель запроса на входе шлюза, а не изоляцию итогового канала/провайдера/учётных данных).',
    policyModelAccessEmptyAllowlistWarning:
      'Пустой allowlist запрещает все модели, пока правило активно.',
    policyEditPendingNote:
      'После сохранения изменения политики ожидают применения, пока шлюз не обновит снимок политик. Сохранение не означает мгновенного вступления в силу везде.',
    policyEditNoUsageResetNote:
      'Сохранение изменений политики не сбрасывает существующее использование.',
    policyEditChannelScopeNote:
      'Строгая изоляция канала/модели/провайдера/учётных данных здесь не настраивается.',
    policyCloneTitle: 'Дублировать политику доступа',
    policyCloneNoticeTitle: 'Черновик дубликата политики',
    policyCloneNotice:
      'Правила копируются с новыми ID. Привязанные API-ключи НЕ копируются; новая политика начинается без привязок.',
    policyEditImpactTitle: 'Подтвердите влияние перед сохранением',
    policyEditImpactHelp: 'Проверьте изменения для привязанных API-ключей перед сохранением.',
    policyEditImpactBindings: 'Изменение затрагивает {count} привязанных API-ключ(ей).',
    policyEditImpactPendingNote:
      'Существующее использование не сбрасывается. Изменения применятся к новым запросам после следующего обновления снимка политик на шлюзе (ожидают применения).',
    policyEditConfirmSave: 'Подтвердить и сохранить',
    policyMixedEnforcement: 'Смешанный режим',
    policyRuleIndependentScopeNote:
      'Правила учитываются независимо для каждого ключа; каждое правило имеет свой режим и область гарантий.',
    policyListCount: 'Показано {shown} из {total} политик',
    policyFilterBinding: 'Привязка ключей',
    policyFilterBindingAll: 'Все',
    policyFilterBindingBound: 'Привязано',
    policyFilterBindingUnbound: 'Не привязано',
    policyFilterEnforcement: 'Режим применения',
    policyFilterEnforcementAll: 'Все режимы',
    policyFilterEmpty: 'Ни одна политика не соответствует поиску и фильтрам.',
    policyViewMode: 'Вид',
    policyViewTable: 'Таблица',
    policyViewCard: 'Карточки',
    policyDeleteGuardOpenBindings: 'Открыть привязанные ключи',
    policyDeleteAuditNote: 'Удаление безвозвратно, но история аудита сохраняется.',
  },
};

function localLang(lang: string | undefined): 'en' | 'zh' | 'tw' | 'ru' {
  if (lang === 'zh-TW') return 'tw';
  if (lang && lang.startsWith('zh')) return 'zh';
  if (lang && lang.startsWith('ru')) return 'ru';
  return 'en';
}

/** Localized panel string: shared key when present, else local copy table. */
export function policyText(
  lang: string | undefined,
  key: GovernanceTextKey | LocalCopyKey,
  params?: Record<string, string | number>
): string {
  if (key in LOCAL_COPY.en) {
    const raw = LOCAL_COPY[localLang(lang)][key as LocalCopyKey];
    if (!params) return raw;
    return raw.replace(/\{(\w+)\}/g, (match, name: string) =>
      params[name] === undefined ? match : String(params[name])
    );
  }
  return governanceText(lang, key as GovernanceTextKey, params);
}

let keySeq = 0;
function nextKey(): string {
  keySeq += 1;
  return `draft-${keySeq}`;
}

function numToText(value: number | undefined): string {
  return value === undefined || Number.isNaN(value) ? '' : String(value);
}

function parseOptionalInt(text: string, max: number): number | undefined {
  return parseStrictSafeInt(text, { min: 0, max });
}

function emptyRule(defaultEnforcement: GovernanceEnforcement = 'observed'): RuleDraft {
  const combo = coercedCombination('request', defaultEnforcement);
  return {
    key: nextKey(),
    metric: 'request',
    enforcement: combo.enforcement,
    action: combo.action,
    durability: combo.durability,
    limitValue: '',
    modelSelector: '',
    windowKind: 'rolling',
    windowMode: 'duration',
    durationMs: '60000',
    calendarMonths: '',
    anchorAtMs: '',
    timezone: '',
  };
}

function ruleFromView(rule: QuotaRuleView): RuleDraft {
  const window = rule.window ?? { kind: 'rolling' as GovernanceWindowKind };
  const windowMode: 'duration' | 'calendar' =
    window.calendarMonths !== undefined && window.calendarMonths > 0 ? 'calendar' : 'duration';
  return {
    key: nextKey(),
    ...(rule.id ? { id: rule.id } : {}),
    metric: rule.metric,
    enforcement: rule.enforcement ?? 'observed',
    action: rule.action ?? 'notify',
    durability: rule.durability ?? 'none',
    limitValue: numToText(rule.limitValue),
    modelSelector: rule.modelSelector ?? '',
    windowKind: window.kind,
    windowMode,
    durationMs: numToText(window.durationMs),
    calendarMonths: numToText(window.calendarMonths),
    anchorAtMs: formatLocalDateTimeInput(window.anchorAtMs),
    ...(window.anchorAtMs !== undefined
      ? {
          originalAnchorAtMs: window.anchorAtMs,
          originalAnchorText: formatLocalDateTimeInput(window.anchorAtMs),
        }
      : {}),
    timezone: window.timezone ?? '',
  };
}

function modelLimitFromView(limit: ModelTrafficSpec): ModelLimitDraft {
  return {
    key: nextKey(),
    ...(limit.ruleId ? { ruleId: limit.ruleId } : {}),
    model: limit.model,
    rpm: numToText(limit.rpm),
    burst: numToText(limit.burst),
    rps: numToText(limit.rps),
    rpsBurst: numToText(limit.rpsBurst),
    maxConcurrent: numToText(limit.maxConcurrent),
  };
}

function trafficFromView(traffic: TrafficView | undefined): TrafficDraft {
  return {
    rpm: numToText(traffic?.rpm),
    burst: numToText(traffic?.burst),
    rps: numToText(traffic?.rps),
    rpsBurst: numToText(traffic?.rpsBurst),
    maxConcurrent: numToText(traffic?.maxConcurrent),
    maxWsConnections: numToText(traffic?.maxWsConnections),
    maxRequestBodyBytes: numToText(traffic?.maxRequestBodyBytes),
    queueMaxDepth: numToText(traffic?.queueMaxDepth),
    queueTimeoutMs: numToText(traffic?.queueTimeoutMs),
    modelLimits: (traffic?.modelLimits ?? []).map(modelLimitFromView),
  };
}

function modelAccessFromView(access: ModelAccessView | undefined): ModelAccessDraft {
  return {
    enabled: Boolean(access),
    mode: access?.mode ?? 'allowlist',
    modelsText: (access?.models ?? []).join('\n'),
    denyReservedPrefixes: access?.denyReservedPrefixes ?? false,
  };
}

function ipAccessFromView(access: PolicyView['ipAccess']): IpAccessDraft {
  return {
    enabled: Boolean(access),
    mode: access?.mode ?? 'allowlist',
    cidrsText: (access?.cidrs ?? []).join('\n'),
  };
}

function endpointAccessFromView(access: PolicyView['endpointAccess']): EndpointAccessDraft {
  return {
    enabled: Boolean(access),
    mode: access?.mode ?? 'allowlist',
    protocols: [...(access?.protocols ?? [])],
    endpointsText: (access?.endpoints ?? []).join('\n'),
    denyUngovernedSpecialPaths: access?.denyUngovernedSpecialPaths ?? false,
  };
}

function emptyScheduleWindow(): ScheduleWindowDraft {
  return {
    key: nextKey(),
    days: [1, 2, 3, 4, 5],
    startTime: '09:00',
    endTime: '18:00',
  };
}

function scheduleAccessFromView(access: ScheduleAccessView | undefined): ScheduleAccessDraft {
  if (!access) {
    return {
      enabled: false,
      mode: 'allowlist',
      timezone: 'UTC',
      windows: [emptyScheduleWindow()],
    };
  }
  return {
    enabled: true,
    ...(access.ruleId ? { ruleId: access.ruleId } : {}),
    mode: access.mode,
    timezone: access.timezone,
    windows:
      access.windows.length > 0
        ? access.windows.map((window) => ({
            key: nextKey(),
            days: normalizeScheduleDays(window.days),
            startTime: formatScheduleMinute(window.startMinute),
            endTime: formatScheduleMinute(window.endMinute),
          }))
        : [emptyScheduleWindow()],
  };
}

function draftFromRequest(req: CreatePolicyRequest): DraftState {
  return {
    name: req.name,
    enforcement: req.enforcement ?? 'observed',
    action: req.action ?? 'notify',
    rules: (req.rules ?? []).map(ruleFromView),
    modelAccess: modelAccessFromView(req.modelAccess),
    ipAccess: ipAccessFromView(req.ipAccess),
    endpointAccess: endpointAccessFromView(req.endpointAccess),
    scheduleAccess: scheduleAccessFromView(req.scheduleAccess),
    traffic: trafficFromView(req.traffic),
  };
}

function stripCloneTraffic(traffic: TrafficView): TrafficView {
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

function stripCloneRequest(policy: PolicyView): CreatePolicyRequest {
  return {
    name: policy.name,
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
    ...(policy.traffic ? { traffic: stripCloneTraffic(policy.traffic) } : {}),
    ...(policy.modelAccess
      ? {
          modelAccess: {
            mode: policy.modelAccess.mode,
            models: [...policy.modelAccess.models],
            denyReservedPrefixes: policy.modelAccess.denyReservedPrefixes,
          },
        }
      : {}),
    ...(policy.ipAccess
      ? { ipAccess: { mode: policy.ipAccess.mode, cidrs: [...policy.ipAccess.cidrs] } }
      : {}),
    ...(policy.endpointAccess
      ? {
          endpointAccess: {
            mode: policy.endpointAccess.mode,
            ...(policy.endpointAccess.protocols?.length
              ? { protocols: [...policy.endpointAccess.protocols] }
              : {}),
            ...(policy.endpointAccess.endpoints?.length
              ? { endpoints: [...policy.endpointAccess.endpoints] }
              : {}),
            ...(policy.endpointAccess.denyUngovernedSpecialPaths
              ? { denyUngovernedSpecialPaths: true }
              : {}),
          },
        }
      : {}),
    ...(policy.scheduleAccess
      ? {
          scheduleAccess: {
            mode: policy.scheduleAccess.mode,
            timezone: policy.scheduleAccess.timezone,
            windows: policy.scheduleAccess.windows.map((window) => ({
              days: [...window.days],
              startMinute: window.startMinute,
              endMinute: window.endMinute,
            })),
          },
        }
      : {}),
  };
}

function initialDraftFor(
  mode: PolicyEditorMode,
  policy: PolicyView | null | undefined,
  initialDraft: CreatePolicyRequest | null | undefined
): DraftState {
  if (mode === 'clone') {
    if (initialDraft) return draftFromRequest(initialDraft);
    if (policy) return draftFromRequest(stripCloneRequest(policy));
  }
  if (mode === 'edit' && policy) {
    return draftFromRequest({
      name: policy.name,
      enforcement: policy.enforcement,
      action: policy.action,
      rules: [...policy.rules],
      ...(policy.traffic ? { traffic: policy.traffic } : {}),
      ...(policy.modelAccess ? { modelAccess: policy.modelAccess } : {}),
      ...(policy.ipAccess ? { ipAccess: policy.ipAccess } : {}),
      ...(policy.endpointAccess ? { endpointAccess: policy.endpointAccess } : {}),
      ...(policy.scheduleAccess ? { scheduleAccess: policy.scheduleAccess } : {}),
    });
  }
  return {
    name: '',
    enforcement: 'observed',
    action: 'notify',
    rules: [],
    modelAccess: { enabled: false, mode: 'allowlist', modelsText: '', denyReservedPrefixes: false },
    ipAccess: { enabled: false, mode: 'allowlist', cidrsText: '' },
    endpointAccess: {
      enabled: false,
      mode: 'allowlist',
      protocols: [],
      endpointsText: '',
      denyUngovernedSpecialPaths: false,
    },
    scheduleAccess: {
      enabled: false,
      mode: 'allowlist',
      timezone: 'UTC',
      windows: [emptyScheduleWindow()],
    },
    traffic: {
      rpm: '',
      burst: '',
      rps: '',
      rpsBurst: '',
      maxConcurrent: '',
      maxWsConnections: '',
      maxRequestBodyBytes: '',
      queueMaxDepth: '',
      queueTimeoutMs: '',
      modelLimits: [],
    },
  };
}

// Matrix: metric -> allowed enforcement levels.
export function allowedEnforcementsForMetric(metric: GovernanceMetric): GovernanceEnforcement[] {
  if (metric === 'cost') return ['observed'];
  if (metric === 'token') return ['observed', 'soft'];
  return ['observed', 'soft', 'hard'];
}

export interface EnforcementCombination {
  enforcement: GovernanceEnforcement;
  action: GovernanceAction;
  durability: GovernanceDurability;
}

export function allowedCombinationsForMetric(metric: GovernanceMetric): EnforcementCombination[] {
  if (metric === 'cost') return [{ enforcement: 'observed', action: 'notify', durability: 'none' }];
  if (metric === 'token') {
    return [
      { enforcement: 'observed', action: 'notify', durability: 'none' },
      { enforcement: 'soft', action: 'reject', durability: 'none' },
    ];
  }
  return [
    { enforcement: 'observed', action: 'notify', durability: 'none' },
    { enforcement: 'soft', action: 'reject', durability: 'none' },
    { enforcement: 'hard', action: 'reject', durability: 'runtime_local' },
    { enforcement: 'hard', action: 'reject', durability: 'crash_durable' },
  ];
}

function coercedCombination(metric: GovernanceMetric, enforcement: GovernanceEnforcement): EnforcementCombination {
  const combos = allowedCombinationsForMetric(metric);
  return combos.find((item) => item.enforcement === enforcement) ?? combos[0];
}

function buildWindowError(rule: RuleDraft, label: string, lang: string): string | null {
  const parseWindowInt = (text: string, max: number): number | null => {
    const value = parseStrictSafeInt(text, { min: 1, max });
    if (value === undefined || Number.isNaN(value)) return null;
    return value;
  };
  if (rule.windowKind === 'lifetime') return null;
  if (rule.windowKind === 'rolling') {
    const duration = parseWindowInt(rule.durationMs, MAX_WINDOW_DURATION_MS);
    if (duration === null) {
      return policyText(lang, 'policyEditWindowInvalid', { rule: label });
    }
    return null;
  }
  // fixed and first_use: either a duration or calendar months + IANA timezone.
  const durationText = rule.durationMs.trim();
  const calendarText = rule.calendarMonths.trim();
  if (durationText !== '') {
    const duration = parseWindowInt(durationText, MAX_WINDOW_DURATION_MS);
    if (duration === null || calendarText !== '') {
      return policyText(lang, 'policyEditWindowInvalid', { rule: label });
    }
    if (rule.windowKind === 'fixed') {
      const anchor = resolveRuleAnchorAtMs(rule);
      if (anchor === undefined || !Number.isSafeInteger(anchor) || anchor <= 0) {
        return policyText(lang, 'policyEditFixedAnchorRequired', { rule: label });
      }
    }
    if (rule.timezone.trim() !== '') {
      return policyText(lang, 'policyEditWindowInvalid', { rule: label });
    }
    return null;
  }
  const calendar = parseWindowInt(calendarText, MAX_CALENDAR_MONTHS);
  if (calendar === null) {
    return policyText(lang, 'policyEditWindowInvalid', { rule: label });
  }
  const timezone = rule.timezone.trim();
  if (!isValidScheduleTimezone(timezone)) {
    return policyText(lang, 'policyEditWindowInvalid', { rule: label });
  }
  if (rule.windowKind === 'fixed') {
    const anchor = resolveRuleAnchorAtMs(rule);
    if (anchor === undefined || !Number.isSafeInteger(anchor) || anchor <= 0) {
      return policyText(lang, 'policyEditFixedAnchorRequired', { rule: label });
    }
  }
  return null;
}

function buildRuleDraftError(rule: RuleDraft, index: number, lang: string): string | null {
  const label = policyText(lang, 'ruleLabel', { index: index + 1 });
  const allowed = allowedCombinationsForMetric(rule.metric);
  const combo = allowed.find(
    (item) =>
      item.enforcement === rule.enforcement &&
      item.action === rule.action &&
      item.durability === rule.durability
  );
  if (!combo) {
    if (rule.metric === 'cost') {
      return policyText(lang, 'policyEditIllegalCostCombination', { rule: label });
    }
    if (rule.metric === 'token' && rule.enforcement === 'hard') {
      return policyText(lang, 'policyEditIllegalTokenHard', { rule: label });
    }
    return policyText(lang, 'policyEditIllegalCombination', { rule: label });
  }
  const limit = parseStrictSafeInt(rule.limitValue, {
    min: 1,
    max: Number.MAX_SAFE_INTEGER,
  });
  if (limit === undefined || Number.isNaN(limit)) {
    return policyText(lang, 'policyEditLimitInvalid', { rule: label });
  }
  if (
    rule.metric === 'request' &&
    rule.enforcement === 'hard' &&
    rule.windowKind === 'rolling' &&
    limit > MAX_HARD_ROLLING_REQUEST_LIMIT
  ) {
    return policyText(lang, 'policyEditHardRollingLimit', {
      rule: label,
      max: MAX_HARD_ROLLING_REQUEST_LIMIT,
    });
  }
  return buildWindowError(rule, label, lang);
}

function buildTrafficError(traffic: TrafficDraft, lang: string): string | null {
  const fields: Array<keyof Omit<TrafficDraft, 'modelLimits'>> = [
    'rpm',
    'burst',
    'rps',
    'rpsBurst',
    'maxConcurrent',
    'maxWsConnections',
    'maxRequestBodyBytes',
    'queueMaxDepth',
    'queueTimeoutMs',
  ];
  const values: Record<string, number | undefined> = {};
  for (const field of fields) {
    const max =
      field === 'maxRequestBodyBytes'
        ? MAX_REQUEST_BODY_BYTES
        : field === 'queueMaxDepth'
          ? MAX_POLICY_QUEUE_DEPTH
          : field === 'queueTimeoutMs'
            ? MAX_QUEUE_TIMEOUT_MS
            : MAX_SAFE_INT32;
    const parsed = parseOptionalInt(traffic[field], max);
    if (typeof parsed === 'number' && Number.isNaN(parsed)) {
      if (field === 'queueMaxDepth') {
        return policyText(lang, 'trafficQueueDepthRangeError', { max: MAX_POLICY_QUEUE_DEPTH });
      }
      if (field === 'queueTimeoutMs') {
        return policyText(lang, 'trafficQueueTimeoutRangeError', { max: MAX_QUEUE_TIMEOUT_MS });
      }
      return policyText(lang, 'policyEditTrafficInvalid', { field });
    }
    values[field] = parsed;
  }
  if ((values.burst ?? 0) > 0 && (values.rpm ?? 0) <= 0) {
    return policyText(lang, 'trafficBurstRequiresRpm');
  }
  if ((values.rpsBurst ?? 0) > 0 && (values.rps ?? 0) <= 0) {
    return policyText(lang, 'trafficRpsBurstRequiresRps');
  }
  if ((values.maxRequestBodyBytes ?? 0) > MAX_REQUEST_BODY_BYTES) {
    return policyText(lang, 'policyEditTrafficInvalid', { field: 'maxRequestBodyBytes' });
  }
  const queueDepth = values.queueMaxDepth ?? 0;
  const queueTimeout = values.queueTimeoutMs ?? 0;
  if ((queueDepth > 0) !== (queueTimeout > 0)) {
    return policyText(lang, 'trafficQueuePairedError');
  }
  if (traffic.modelLimits.length > MAX_MODEL_LIMITS) {
    return policyText(lang, 'policyEditModelLimitsTooMany', { max: MAX_MODEL_LIMITS });
  }
  const seen = new Set<string>();
  let hasModelConcurrency = false;
  for (const limit of traffic.modelLimits) {
    const model = limit.model.trim();
    if (!model) return policyText(lang, 'policyEditModelLimitInvalid');
    if (seen.has(model)) return policyText(lang, 'policyEditModelLimitDuplicate', { model });
    seen.add(model);
    const parsed: Record<string, number | undefined> = {};
    for (const field of ['rpm', 'burst', 'rps', 'rpsBurst', 'maxConcurrent'] as const) {
      const value = parseOptionalInt(limit[field], MAX_SAFE_INT32);
      if (typeof value === 'number' && (Number.isNaN(value) || value < 0)) {
        return policyText(lang, 'policyEditModelLimitInvalid');
      }
      parsed[field] = value;
    }
    if ((parsed.burst ?? 0) > 0 && (parsed.rpm ?? 0) <= 0) {
      return policyText(lang, 'policyEditModelLimitBurst', { model });
    }
    if ((parsed.rpsBurst ?? 0) > 0 && (parsed.rps ?? 0) <= 0) {
      return policyText(lang, 'policyEditModelLimitBurst', { model });
    }
    if (!(parsed.rpm ?? 0) && !(parsed.rps ?? 0) && !(parsed.maxConcurrent ?? 0)) {
      return policyText(lang, 'policyEditModelLimitEmpty', { model });
    }
    if ((parsed.maxConcurrent ?? 0) > 0) {
      hasModelConcurrency = true;
    }
  }
  if (queueDepth > 0 && (values.maxConcurrent ?? 0) <= 0 && !hasModelConcurrency) {
    return policyText(lang, 'trafficQueueRequiresConcurrencyError');
  }
  return null;
}

function splitLines(text: string): string[] {
  return text
    .split(/\r?\n/)
    .map((line) => line.trim())
    .filter((line) => line.length > 0);
}


function getInvalidTrafficFields(traffic: TrafficDraft): {
  fields: Set<string>;
  modelFields: Set<string>;
} {
  const invalidFields = new Set<string>();
  const invalidModelFields = new Set<string>();
  const fields: Array<keyof Omit<TrafficDraft, 'modelLimits'>> = [
    'rpm',
    'burst',
    'rps',
    'rpsBurst',
    'maxConcurrent',
    'maxWsConnections',
    'queueMaxDepth',
    'queueTimeoutMs',
    'maxRequestBodyBytes',
  ];
  const values: Record<string, number | undefined> = {};
  for (const field of fields) {
    const max =
      field === 'maxRequestBodyBytes'
        ? MAX_REQUEST_BODY_BYTES
        : field === 'queueMaxDepth'
          ? MAX_POLICY_QUEUE_DEPTH
          : field === 'queueTimeoutMs'
            ? MAX_QUEUE_TIMEOUT_MS
            : MAX_SAFE_INT32;
    const parsed = parseOptionalInt(traffic[field], max);
    if (typeof parsed === 'number' && Number.isNaN(parsed)) {
      invalidFields.add(field);
    }
    values[field] = parsed;
  }
  if ((values.burst ?? 0) > 0 && (values.rpm ?? 0) <= 0) {
    invalidFields.add('burst');
  }
  if ((values.rpsBurst ?? 0) > 0 && (values.rps ?? 0) <= 0) {
    invalidFields.add('rpsBurst');
  }
  const queueDepth = values.queueMaxDepth ?? 0;
  const queueTimeout = values.queueTimeoutMs ?? 0;
  if ((queueDepth > 0) !== (queueTimeout > 0)) {
    invalidFields.add('queueMaxDepth');
    invalidFields.add('queueTimeoutMs');
  }
  const seen = new Set<string>();
  let hasModelConcurrency = false;
  for (const limit of traffic.modelLimits) {
    const model = limit.model.trim();
    if (!model || seen.has(model)) {
      invalidModelFields.add(`${limit.key}:model`);
    }
    if (model) seen.add(model);
    const parsed: Record<string, number | undefined> = {};
    for (const field of ['rpm', 'burst', 'rps', 'rpsBurst', 'maxConcurrent'] as const) {
      const value = parseOptionalInt(limit[field], MAX_SAFE_INT32);
      if (typeof value === 'number' && (Number.isNaN(value) || value < 0)) {
        invalidModelFields.add(`${limit.key}:${field}`);
      }
      parsed[field] = value;
    }
    if ((parsed.burst ?? 0) > 0 && (parsed.rpm ?? 0) <= 0) {
      invalidModelFields.add(`${limit.key}:burst`);
    }
    if ((parsed.rpsBurst ?? 0) > 0 && (parsed.rps ?? 0) <= 0) {
      invalidModelFields.add(`${limit.key}:rpsBurst`);
    }
    if (!(parsed.rpm ?? 0) && !(parsed.rps ?? 0) && !(parsed.maxConcurrent ?? 0)) {
      invalidModelFields.add(`${limit.key}:rpm`);
      invalidModelFields.add(`${limit.key}:rps`);
      invalidModelFields.add(`${limit.key}:maxConcurrent`);
    }
    if ((parsed.maxConcurrent ?? 0) > 0) {
      hasModelConcurrency = true;
    }
  }
  if (queueDepth > 0 && (values.maxConcurrent ?? 0) <= 0 && !hasModelConcurrency) {
    invalidFields.add('queueMaxDepth');
    invalidFields.add('maxConcurrent');
  }
  return { fields: invalidFields, modelFields: invalidModelFields };
}
function buildAccessErrors(draft: DraftState, lang: string): string[] {
  const errors: string[] = [];
  if (draft.modelAccess.enabled) {
    const models = splitLines(draft.modelAccess.modelsText);
    if (models.length > MAX_MODEL_ACCESS_ENTRIES) {
      errors.push(policyText(lang, 'policyEditModelAccessTooMany', { max: MAX_MODEL_ACCESS_ENTRIES }));
    }
    const seen = new Set<string>();
    const duplicated = models.find((item) => {
      const folded = item.toLowerCase();
      if (seen.has(folded)) return true;
      seen.add(folded);
      return false;
    });
    if (duplicated) {
      errors.push(policyText(lang, 'policyEditModelAccessDuplicate', { model: duplicated }));
    }
  }
  if (draft.ipAccess.enabled) {
    const cidrs = splitLines(draft.ipAccess.cidrsText);
    if (cidrs.length > MAX_IP_ACCESS_ENTRIES) {
      errors.push(policyText(lang, 'policyEditIpAccessTooMany', { max: MAX_IP_ACCESS_ENTRIES }));
    }
    if (draft.ipAccess.mode === 'denylist' && cidrs.length === 0) {
      errors.push(policyText(lang, 'policyEditIpDenylistRequiresCidr'));
    }
  }
  if (draft.endpointAccess.enabled) {
    if (draft.endpointAccess.protocols.length > MAX_ENDPOINT_PROTOCOLS) {
      errors.push(policyText(lang, 'policyEditEndpointTooManyProtocols', { max: MAX_ENDPOINT_PROTOCOLS }));
    }
    const endpoints = splitLines(draft.endpointAccess.endpointsText);
    if (endpoints.length > MAX_ENDPOINT_PATHS) {
      errors.push(policyText(lang, 'policyEditEndpointTooManyPaths', { max: MAX_ENDPOINT_PATHS }));
    }
    const invalid = endpoints.find(
      (path) => !path.startsWith('/') || path.includes('?') || path.includes('#')
    );
    if (invalid) {
      errors.push(policyText(lang, 'policyEditEndpointPathInvalid', { path: invalid }));
    }
    if (
      draft.endpointAccess.mode === 'denylist' &&
      draft.endpointAccess.protocols.length === 0 &&
      endpoints.length === 0 &&
      !draft.endpointAccess.denyUngovernedSpecialPaths
    ) {
      errors.push(policyText(lang, 'policyEditEndpointDenylistRequiresEntry'));
    }
  }
  if (draft.scheduleAccess.enabled) {
    if (!isValidScheduleTimezone(draft.scheduleAccess.timezone)) {
      errors.push(policyText(lang, 'scheduleAccessTimezoneError'));
    }
    if (
      draft.scheduleAccess.windows.length === 0 ||
      draft.scheduleAccess.windows.length > MAX_SCHEDULE_WINDOWS
    ) {
      errors.push(
        policyText(lang, 'scheduleAccessWindowsCountError', { max: MAX_SCHEDULE_WINDOWS })
      );
    }
    draft.scheduleAccess.windows.forEach((window, index) => {
      const windowLabel = policyText(lang, 'scheduleAccessWindowLabel', { index: index + 1 });
      const days = normalizeScheduleDays(window.days);
      if (days.length === 0) {
        errors.push(policyText(lang, 'scheduleAccessWindowDaysError', { window: windowLabel }));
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
        errors.push(policyText(lang, 'scheduleAccessWindowTimeError', { window: windowLabel }));
      }
    });
  }
  return errors;
}

function resolveRuleAnchorAtMs(rule: RuleDraft): number | undefined {
  if (
    rule.originalAnchorAtMs !== undefined &&
    rule.originalAnchorText !== undefined &&
    rule.anchorAtMs.trim() === rule.originalAnchorText
  ) {
    return rule.originalAnchorAtMs;
  }
  return parseAnchorAtMs(rule.anchorAtMs);
}

function buildWindow(rule: RuleDraft): QuotaWindowSpec {
  if (rule.windowKind === 'lifetime') return { kind: 'lifetime' };
  if (rule.windowKind === 'rolling') {
    return {
      kind: 'rolling',
      durationMs: parseStrictSafeInt(rule.durationMs, {
        min: 1,
        max: MAX_WINDOW_DURATION_MS,
      }) as number,
    };
  }
  const base: QuotaWindowSpec = { kind: rule.windowKind };
  if (rule.durationMs.trim() !== '') {
    base.durationMs = parseStrictSafeInt(rule.durationMs, {
      min: 1,
      max: MAX_WINDOW_DURATION_MS,
    }) as number;
  } else {
    base.calendarMonths = parseStrictSafeInt(rule.calendarMonths, {
      min: 1,
      max: MAX_CALENDAR_MONTHS,
    }) as number;
    base.timezone = rule.timezone.trim();
  }
  if (rule.windowKind === 'fixed') {
    base.anchorAtMs = resolveRuleAnchorAtMs(rule) as number;
  }
  return base;
}

function buildRulePayload(rule: RuleDraft): QuotaRuleView {
  const payload: QuotaRuleView = {
    ...(rule.id ? { id: rule.id } : {}),
    metric: rule.metric,
    enforcement: rule.enforcement,
    action: rule.action,
    durability: rule.durability,
    limitValue: parseStrictSafeInt(rule.limitValue, {
      min: 1,
      max: Number.MAX_SAFE_INTEGER,
    }) as number,
    window: buildWindow(rule),
  };
  const selector = rule.modelSelector.trim();
  if (selector) payload.modelSelector = selector;
  return payload;
}

function buildModelLimitPayload(limit: ModelLimitDraft): ModelTrafficSpec {
  const payload: ModelTrafficSpec = { model: limit.model.trim() };
  if (limit.ruleId) payload.ruleId = limit.ruleId;
  const fields: Array<[keyof Omit<ModelLimitDraft, 'key' | 'ruleId' | 'model'>, keyof ModelTrafficSpec]> = [
    ['rpm', 'rpm'],
    ['burst', 'burst'],
    ['rps', 'rps'],
    ['rpsBurst', 'rpsBurst'],
    ['maxConcurrent', 'maxConcurrent'],
  ];
  for (const [field, target] of fields) {
    const parsed = parseOptionalInt(limit[field], MAX_SAFE_INT32);
    if (parsed !== undefined && parsed > 0) {
      (payload as unknown as Record<string, number>)[target] = parsed;
    }
  }
  return payload;
}

function buildTrafficPayload(draft: TrafficDraft): TrafficView | undefined {
  const traffic: TrafficView = {};
  let hasAny = false;
  const fields: Array<[keyof Omit<TrafficDraft, 'modelLimits'>, keyof TrafficView]> = [
    ['rpm', 'rpm'],
    ['burst', 'burst'],
    ['rps', 'rps'],
    ['rpsBurst', 'rpsBurst'],
    ['maxConcurrent', 'maxConcurrent'],
    ['maxWsConnections', 'maxWsConnections'],
    ['maxRequestBodyBytes', 'maxRequestBodyBytes'],
    ['queueMaxDepth', 'queueMaxDepth'],
    ['queueTimeoutMs', 'queueTimeoutMs'],
  ];
  for (const [field, target] of fields) {
    const max =
      target === 'maxRequestBodyBytes'
        ? MAX_REQUEST_BODY_BYTES
        : target === 'queueMaxDepth'
          ? MAX_POLICY_QUEUE_DEPTH
          : target === 'queueTimeoutMs'
            ? MAX_QUEUE_TIMEOUT_MS
            : MAX_SAFE_INT32;
    const parsed = parseOptionalInt(draft[field], max);
    if (parsed !== undefined && parsed > 0) {
      (traffic as unknown as Record<string, number>)[target] = parsed;
      hasAny = true;
    }
  }
  if (draft.modelLimits.length > 0) {
    traffic.modelLimits = draft.modelLimits.map(buildModelLimitPayload);
    hasAny = true;
  }
  return hasAny ? traffic : undefined;
}

function buildModelAccessPayload(draft: ModelAccessDraft): ModelAccessView | undefined {
  if (!draft.enabled) return undefined;
  return {
    mode: draft.mode,
    models: splitLines(draft.modelsText),
    denyReservedPrefixes: draft.denyReservedPrefixes,
  };
}

function buildIpAccessPayload(draft: IpAccessDraft): PolicyView['ipAccess'] {
  if (!draft.enabled) return undefined;
  return { mode: draft.mode, cidrs: splitLines(draft.cidrsText) };
}

function buildEndpointAccessPayload(draft: EndpointAccessDraft): PolicyView['endpointAccess'] {
  if (!draft.enabled) return undefined;
  const endpoints = splitLines(draft.endpointsText);
  return {
    mode: draft.mode,
    ...(draft.protocols.length ? { protocols: [...draft.protocols] } : {}),
    ...(endpoints.length ? { endpoints } : {}),
    ...(draft.denyUngovernedSpecialPaths ? { denyUngovernedSpecialPaths: true } : {}),
  };
}

function buildScheduleAccessPayload(draft: ScheduleAccessDraft): ScheduleAccessView | undefined {
  if (!draft.enabled) return undefined;
  const windows: ScheduleWindowSpec[] = draft.windows.map((window) => ({
    days: normalizeScheduleDays(window.days),
    startMinute:
      parseScheduleTime(window.startTime, { min: 0, max: MAX_SCHEDULE_START_MINUTE }) ?? 0,
    endMinute:
      parseScheduleTime(window.endTime, {
        min: MIN_SCHEDULE_END_MINUTE,
        max: MAX_SCHEDULE_END_MINUTE,
      }) ?? MAX_SCHEDULE_END_MINUTE,
  }));
  return {
    ...(draft.ruleId ? { ruleId: draft.ruleId } : {}),
    mode: draft.mode,
    timezone: draft.timezone.trim(),
    windows,
  };
}

export function buildPolicyRequest(draft: DraftState): CreatePolicyRequest {
  const request: CreatePolicyRequest = {
    name: draft.name.trim(),
    enforcement: draft.enforcement,
    action: draft.action,
    rules: draft.rules.map(buildRulePayload),
  };
  const traffic = buildTrafficPayload(draft.traffic);
  if (traffic) request.traffic = traffic;
  const modelAccess = buildModelAccessPayload(draft.modelAccess);
  if (modelAccess) request.modelAccess = modelAccess;
  const ipAccess = buildIpAccessPayload(draft.ipAccess);
  if (ipAccess) request.ipAccess = ipAccess;
  const endpointAccess = buildEndpointAccessPayload(draft.endpointAccess);
  if (endpointAccess) request.endpointAccess = endpointAccess;
  const scheduleAccess = buildScheduleAccessPayload(draft.scheduleAccess);
  if (scheduleAccess) request.scheduleAccess = scheduleAccess;
  return request;
}

const RULE_ENFORCEMENT_LABEL: Record<GovernanceEnforcement, GovernanceTextKey> = {
  observed: 'enforcementObserved',
  soft: 'enforcementSoft',
  hard: 'enforcementHard',
};
const RULE_DURABILITY_LABEL: Record<GovernanceDurability, GovernanceTextKey> = {
  none: 'durabilityNone',
  runtime_local: 'durabilityRuntimeLocal',
  crash_durable: 'durabilityCrashDurable',
};
const RULE_METRIC_LABEL: Record<GovernanceMetric, GovernanceTextKey> = {
  request: 'metricRequest',
  token: 'metricToken',
  cost: 'metricCost',
};
const RULE_WINDOW_LABEL: Record<GovernanceWindowKind, GovernanceTextKey> = {
  rolling: 'windowRolling',
  fixed: 'windowFixed',
  lifetime: 'windowLifetime',
  first_use: 'windowFirstUse',
};

export function PolicyEditorModal({
  api,
  lang,
  mode,
  policy = null,
  initialDraft = null,
  readOnly,
  onClose,
  onSaved,
}: PolicyEditorModalProps) {
  const [draft, setDraft] = useState<DraftState>(() => initialDraftFor(mode, policy, initialDraft));
  const [expanded, setExpanded] = useState<Record<string, boolean>>(() => ({
    basics: true,
    rules: true,
    access: false,
    traffic: false,
    notes: false,
  }));
  const [submitted, setSubmitted] = useState(false);
  const [freshRuleKeys, setFreshRuleKeys] = useState<Set<string>>(() => new Set());
  const [saving, setSaving] = useState(false);
  const [serverError, setServerError] = useState<string | null>(null);
  const [step, setStep] = useState<'edit' | 'impact'>('edit');
  const submittingRef = useRef(false);
  const formRef = useRef<HTMLFormElement | null>(null);

  useEffect(() => {
    setDraft(initialDraftFor(mode, policy, initialDraft));
    setStep('edit');
    setServerError(null);
    setSubmitted(false);
    setFreshRuleKeys(new Set());
  }, [mode, policy, initialDraft]);

  const ruleErrors = useMemo(
    () => draft.rules.map((rule, index) => buildRuleDraftError(rule, index, lang)),
    [draft.rules, lang]
  );
  const trafficError = useMemo(() => buildTrafficError(draft.traffic, lang), [draft.traffic, lang]);
  const invalidTraffic = useMemo(() => getInvalidTrafficFields(draft.traffic), [draft.traffic]);
  const accessErrors = useMemo(() => buildAccessErrors(draft, lang), [draft, lang]);
  const modelAccessInvalid = useMemo(() => {
    if (!draft.modelAccess.enabled) return false;
    const models = splitLines(draft.modelAccess.modelsText);
    if (models.length > MAX_MODEL_ACCESS_ENTRIES) return true;
    const seen = new Set<string>();
    return models.some((item) => {
      const folded = item.toLowerCase();
      if (seen.has(folded)) return true;
      seen.add(folded);
      return false;
    });
  }, [draft.modelAccess]);
  const ipAccessInvalid = useMemo(() => {
    if (!draft.ipAccess.enabled) return false;
    const cidrs = splitLines(draft.ipAccess.cidrsText);
    return cidrs.length > MAX_IP_ACCESS_ENTRIES || (draft.ipAccess.mode === 'denylist' && cidrs.length === 0);
  }, [draft.ipAccess]);
  const endpointPathsInvalid = useMemo(() => {
    if (!draft.endpointAccess.enabled) return false;
    const endpoints = splitLines(draft.endpointAccess.endpointsText);
    if (endpoints.length > MAX_ENDPOINT_PATHS) return true;
    if (endpoints.some((path) => !path.startsWith('/') || path.includes('?') || path.includes('#'))) {
      return true;
    }
    return (
      draft.endpointAccess.mode === 'denylist' &&
      draft.endpointAccess.protocols.length === 0 &&
      endpoints.length === 0 &&
      !draft.endpointAccess.denyUngovernedSpecialPaths
    );
  }, [draft.endpointAccess]);
  const scheduleTimezoneInvalid = useMemo(
    () => draft.scheduleAccess.enabled && !isValidScheduleTimezone(draft.scheduleAccess.timezone),
    [draft.scheduleAccess.enabled, draft.scheduleAccess.timezone]
  );
  const emptyError = useMemo(() => {
    const hasRule = draft.rules.length > 0;
    const traffic = buildTrafficPayload(draft.traffic);
    const hasTraffic = Boolean(traffic && Object.keys(traffic).length > 0);
    const hasAccess =
      draft.modelAccess.enabled ||
      draft.ipAccess.enabled ||
      draft.endpointAccess.enabled ||
      draft.scheduleAccess.enabled;
    return !hasRule && !hasTraffic && !hasAccess ? policyText(lang, 'policyEmptyError') : null;
  }, [draft, lang]);
  const nameError =
    draft.name.trim().length === 0
      ? policyText(lang, 'policyEditNameRequired')
      : draft.name.trim().length > MAX_NAME_LENGTH
        ? policyText(lang, 'policyEditNameTooLong', { max: MAX_NAME_LENGTH })
        : null;

  const hasErrors =
    Boolean(nameError) ||
    Boolean(emptyError) ||
    ruleErrors.some((error) => error !== null) ||
    Boolean(trafficError) ||
    accessErrors.length > 0 ||
    draft.rules.length > MAX_RULES;

  const updateDraft = (patch: Partial<DraftState>) => {
    setServerError(null);
    setDraft((prev) => ({ ...prev, ...patch }));
  };

  const updateRule = (key: string, patch: Partial<RuleDraft>) => {
    setServerError(null);
    setDraft((prev) => ({
      ...prev,
      rules: prev.rules.map((rule) => (rule.key === key ? { ...rule, ...patch } : rule)),
    }));
  };

  const handleMetricChange = (rule: RuleDraft, metric: GovernanceMetric) => {
    const coerced = coercedCombination(metric, rule.enforcement);
    updateRule(rule.key, {
      metric,
      enforcement: coerced.enforcement,
      action: coerced.action,
      durability: coerced.durability,
    });
  };

  const handleEnforcementChange = (rule: RuleDraft, enforcement: GovernanceEnforcement) => {
    const coerced = coercedCombination(rule.metric, enforcement);
    updateRule(rule.key, {
      enforcement: coerced.enforcement,
      action: coerced.action,
      durability: coerced.durability,
    });
  };

  const addRule = () => {
    if (draft.rules.length >= MAX_RULES) return;
    const nextRule = emptyRule(draft.enforcement);
    setFreshRuleKeys((prev) => new Set(prev).add(nextRule.key));
    updateDraft({ rules: [...draft.rules, nextRule] });
  };

  const removeRule = (key: string) => {
    setFreshRuleKeys((prev) => {
      if (!prev.has(key)) return prev;
      const next = new Set(prev);
      next.delete(key);
      return next;
    });
    updateDraft({ rules: draft.rules.filter((rule) => rule.key !== key) });
  };

  const toggleSection = (section: string) => {
    setExpanded((prev) => ({ ...prev, [section]: !prev[section] }));
  };

  const request = useMemo(() => buildPolicyRequest(draft), [draft]);

  const performSave = async () => {
    if (submittingRef.current) return;
    submittingRef.current = true;
    setSaving(true);
    setServerError(null);
    try {
      if (mode === 'edit' && policy) {
        const saved = await api.updatePolicy(policy.id, {
          ...request,
          expectedRevision: policy.revision,
        });
        onSaved(saved, mode);
      } else {
        const saved = await api.createPolicy(request);
        onSaved(saved, mode);
      }
    } catch (err) {
      setServerError(formatGovernanceError(err, lang));
      setStep('edit');
      setSubmitted(true);
    } finally {
      submittingRef.current = false;
      setSaving(false);
    }
  };

  const handleSubmit = (event?: FormEvent) => {
    event?.preventDefault();
    if (readOnly || saving) return;
    setSubmitted(true);
    setFreshRuleKeys(new Set());
    if (hasErrors) {
      const hasRuleSectionError =
        draft.rules.length > MAX_RULES || ruleErrors.some((error) => error !== null);
      const hasAccessSectionError = accessErrors.length > 0;
      const hasTrafficSectionError = Boolean(trafficError);
      const firstErrorSection = nameError
        ? 'basics'
        : hasRuleSectionError
          ? 'rules'
          : hasAccessSectionError
            ? 'access'
            : hasTrafficSectionError
              ? 'traffic'
              : null;
      if (firstErrorSection) {
        setExpanded((prev) =>
          prev[firstErrorSection] ? prev : { ...prev, [firstErrorSection]: true }
        );
      }
      if (typeof requestAnimationFrame === 'function') {
        requestAnimationFrame(() => {
          const el = formRef.current?.querySelector(
            '[aria-invalid="true"], [data-testid$="-error"], [data-testid*="-error-"]'
          );
          el?.scrollIntoView?.({ behavior: 'smooth', block: 'center' });
          if (el instanceof HTMLElement) {
            el.focus?.();
          }
        });
      }
      return;
    }
    // P05: editing a policy with bound keys requires an explicit impact step.
    if (mode === 'edit' && policy && policy.boundKeyCount > 0) {
      setStep('impact');
      return;
    }
    void performSave();
  };

  const impactRows = useMemo(() => {
    if (!policy) return [];
    const rows: Array<{ field: string; before: string; after: string }> = [];
    if (policy.name !== request.name) {
      rows.push({
        field: policyText(lang, 'policyName'),
        before: policy.name,
        after: request.name,
      });
    }
    if (policy.enforcement !== (request.enforcement ?? 'observed')) {
      rows.push({
        field: policyText(lang, 'quotaRuleEnforcement'),
        before: policyText(lang, RULE_ENFORCEMENT_LABEL[policy.enforcement]),
        after: policyText(lang, RULE_ENFORCEMENT_LABEL[request.enforcement ?? 'observed']),
      });
    }
    if (policy.action !== (request.action ?? 'notify')) {
      rows.push({
        field: policyText(lang, 'actions'),
        before: policyText(lang, policy.action === 'reject' ? 'actionReject' : 'actionNotify'),
        after: policyText(
          lang,
          (request.action ?? 'notify') === 'reject' ? 'actionReject' : 'actionNotify'
        ),
      });
    }
    const beforeRules = JSON.stringify(normalizeRulesForImpact(policy.rules));
    const afterRules = JSON.stringify(normalizeRulesForImpact(request.rules ?? []));
    if (beforeRules !== afterRules) {
      rows.push({
        field: policyText(lang, 'rules'),
        before: String(policy.rules.length),
        after: String((request.rules ?? []).length),
      });
    }
    const beforeTraffic = JSON.stringify(stripTrafficIdentity(policy.traffic));
    const afterTraffic = JSON.stringify(stripTrafficIdentity(request.traffic));
    if (beforeTraffic !== afterTraffic) {
      rows.push({
        field: policyText(lang, 'policyDetailTraffic'),
        before: policyText(lang, policy.traffic ? 'impactChanged' : 'impactRemoved'),
        after: policyText(lang, request.traffic ? 'impactChanged' : 'impactRemoved'),
      });
    }
    const beforeModel = JSON.stringify(stripModelIdentity(policy.modelAccess));
    const afterModel = JSON.stringify(stripModelIdentity(request.modelAccess));
    if (beforeModel !== afterModel) {
      rows.push({
        field: policyText(lang, 'policyDetailModelAccess'),
        before: policyText(lang, policy.modelAccess ? 'impactChanged' : 'impactRemoved'),
        after: policyText(lang, request.modelAccess ? 'impactChanged' : 'impactRemoved'),
      });
    }
    const beforeIp = JSON.stringify(
      policy.ipAccess ? { mode: policy.ipAccess.mode, cidrs: policy.ipAccess.cidrs } : null
    );
    const afterIp = JSON.stringify(
      request.ipAccess ? { mode: request.ipAccess.mode, cidrs: request.ipAccess.cidrs } : null
    );
    if (beforeIp !== afterIp) {
      rows.push({
        field: policyText(lang, 'policyDetailIpAccess'),
        before: policyText(lang, policy.ipAccess ? 'impactChanged' : 'impactRemoved'),
        after: policyText(lang, request.ipAccess ? 'impactChanged' : 'impactRemoved'),
      });
    }
    const beforeEndpoint = JSON.stringify(stripEndpointIdentity(policy.endpointAccess));
    const afterEndpoint = JSON.stringify(stripEndpointIdentity(request.endpointAccess));
    if (beforeEndpoint !== afterEndpoint) {
      rows.push({
        field: policyText(lang, 'policyDetailEndpointAccess'),
        before: policyText(lang, policy.endpointAccess ? 'impactChanged' : 'impactRemoved'),
        after: policyText(lang, request.endpointAccess ? 'impactChanged' : 'impactRemoved'),
      });
    }
    const beforeSchedule = JSON.stringify(stripScheduleIdentity(policy.scheduleAccess));
    const afterSchedule = JSON.stringify(stripScheduleIdentity(request.scheduleAccess));
    if (beforeSchedule !== afterSchedule) {
      rows.push({
        field: policyText(lang, 'policyDetailScheduleAccess'),
        before: policyText(lang, policy.scheduleAccess ? 'impactChanged' : 'impactRemoved'),
        after: policyText(lang, request.scheduleAccess ? 'impactChanged' : 'impactRemoved'),
      });
    }
    return rows;
  }, [policy, request, lang]);

  const modalTitle =
    mode === 'create'
      ? policyText(lang, 'createPolicyTitle')
      : mode === 'clone'
        ? policyText(lang, 'policyCloneTitle')
        : policyText(lang, 'editPolicyTitle');

  const footer =
    step === 'impact' ? (
      <>
        <Button variant="ghost" onClick={() => setStep('edit')} disabled={saving}>
          {policyText(lang, 'back')}
        </Button>
        <Button
          variant="primary"
          onClick={() => void performSave()}
          loading={saving}
          data-testid="policy-impact-confirm"
        >
          {policyText(lang, 'policyEditConfirmSave')}
        </Button>
      </>
    ) : (
      <>
        <Button variant="ghost" onClick={onClose} disabled={saving}>
          {policyText(lang, 'cancel')}
        </Button>
        <Button
          variant="primary"
          onClick={() => handleSubmit()}
          disabled={readOnly || saving}
          loading={saving}
          data-testid="policy-editor-submit"
        >
          {mode === 'edit' ? policyText(lang, 'save') : policyText(lang, 'create')}
        </Button>
      </>
    );

  if (step === 'impact') {
    return (
      <Modal
        open
        title={policyText(lang, 'policyEditImpactTitle')}
        onClose={saving ? () => undefined : onClose}
        closeDisabled={saving}
        width={640}
        footer={footer}
      >
        <div className={styles.modalBody} data-testid="policy-impact-step">
          <p className={styles.sectionHelp}>{policyText(lang, 'policyEditImpactHelp')}</p>
          <div
            className={styles.banner + ' ' + styles.bannerWarning}
            data-testid="policy-impact-notice"
          >
            <div>
              <p className={styles.bannerTitle}>
                {policyText(lang, 'policyEditImpactBindings', {
                  count: policy?.boundKeyCount ?? 0,
                })}
              </p>
              <p className={styles.bannerText}>{policyText(lang, 'policyEditImpactPendingNote')}</p>
            </div>
          </div>
          <table className={styles.impactTable} data-testid="policy-impact-table">
            <thead>
              <tr>
                <th>{policyText(lang, 'impactField')}</th>
                <th>{policyText(lang, 'impactBefore')}</th>
                <th>{policyText(lang, 'impactAfter')}</th>
              </tr>
            </thead>
            <tbody>
              {impactRows.length === 0 ? (
                <tr>
                  <td colSpan={3}>{policyText(lang, 'impactNoChanges')}</td>
                </tr>
              ) : (
                impactRows.map((row) => (
                  <tr key={row.field}>
                    <td>{row.field}</td>
                    <td>{row.before}</td>
                    <td className={styles.impactChanged}>{row.after}</td>
                  </tr>
                ))
              )}
            </tbody>
          </table>
          {serverError && (
            <p className={styles.fieldError} role="alert">
              {serverError}
            </p>
          )}
        </div>
      </Modal>
    );
  }

  return (
    <Modal
      open
      title={<span>{modalTitle}</span>}
      onClose={saving ? () => undefined : onClose}
      closeDisabled={saving}
      width={760}
      footer={footer}
    >
      <form
        ref={formRef}
        className={styles.modalBody}
        onSubmit={handleSubmit}
        data-testid="policy-editor-form"
      >
        {mode === 'clone' && (
          <div
            className={styles.banner + ' ' + styles.bannerInfo}
            data-testid="policy-clone-notice"
          >
            <div>
              <p className={styles.bannerTitle}>{policyText(lang, 'policyCloneNoticeTitle')}</p>
              <p className={styles.bannerText}>{policyText(lang, 'policyCloneNotice')}</p>
            </div>
          </div>
        )}

        {serverError && (
          <div
            className={styles.banner + ' ' + styles.bannerDanger}
            role="alert"
            data-testid="policy-editor-error"
          >
            <div>
              <p className={styles.bannerText}>{serverError}</p>
            </div>
          </div>
        )}

        {/* 1. Basic info — expanded by default */}
        <section className={styles.collapsible}>
          <button
            type="button"
            className={styles.collapsibleSummary}
            aria-expanded={expanded.basics}
            onClick={() => toggleSection('basics')}
          >
            <span>{policyText(lang, 'policyFormBasics')}</span>
            <span aria-hidden="true">{expanded.basics ? '−' : '+'}</span>
          </button>
          {expanded.basics && (
            <div className={styles.collapsibleBody}>
              <div className={styles.formGrid}>
                <div className={styles.field + ' ' + styles.fieldWide}>
                  <label className={styles.label} htmlFor="policy-name">
                    {policyText(lang, 'policyName')}
                  </label>
                  <input
                    id="policy-name"
                    className={
                      styles.input + (submitted && nameError ? ` ${styles.inputError}` : '')
                    }
                    value={draft.name}
                    maxLength={MAX_NAME_LENGTH + 32}
                    placeholder={policyText(lang, 'policyNamePlaceholder')}
                    disabled={readOnly}
                    aria-invalid={submitted && Boolean(nameError)}
                    data-testid="policy-name-input"
                    onChange={(event) => updateDraft({ name: event.target.value })}
                  />
                  <span className={styles.help}>{policyText(lang, 'policyNameHelp')}</span>
                  {submitted && nameError && (
                    <span className={styles.fieldError} data-testid="policy-name-error">
                      {nameError}
                    </span>
                  )}
                </div>
                <div className={styles.field}>
                  <label className={styles.label} htmlFor="policy-default-enforcement">
                    {policyText(lang, 'policyDefaultEnforcement')}
                  </label>
                  <select
                    id="policy-default-enforcement"
                    className={styles.select}
                    value={draft.enforcement}
                    disabled={readOnly}
                    data-testid="policy-default-enforcement"
                    onChange={(event) => {
                      const enforcement = event.target.value as GovernanceEnforcement;
                      updateDraft({
                        enforcement,
                        action: enforcement === 'observed' ? 'notify' : 'reject',
                      });
                    }}
                  >
                    {(['observed', 'soft', 'hard'] as GovernanceEnforcement[]).map((enforcement) => (
                      <option key={enforcement} value={enforcement}>
                        {policyText(lang, RULE_ENFORCEMENT_LABEL[enforcement])}
                      </option>
                    ))}
                  </select>
                  <span className={styles.help}>
                    {policyText(lang, 'policyDefaultEnforcementHelp')}
                  </span>
                </div>
              </div>
            </div>
          )}
        </section>

        {/* 2. Periodic quota rules — expanded by default */}
        <section className={styles.collapsible}>
          <button
            type="button"
            className={styles.collapsibleSummary}
            aria-expanded={expanded.rules}
            onClick={() => toggleSection('rules')}
          >
            <span>{policyText(lang, 'policyFormRules')}</span>
            <span aria-hidden="true">{expanded.rules ? '−' : '+'}</span>
          </button>
          {expanded.rules && (
            <div className={styles.collapsibleBody}>
              {ruleErrors.map((error, index) => {
                const rule = draft.rules[index];
                if (!error || !submitted || (rule && freshRuleKeys.has(rule.key))) return null;
                return (
                  <p
                    key={rule?.key ?? index}
                    className={styles.fieldError}
                    data-testid={`policy-rule-error-${index}`}
                  >
                    {error}
                  </p>
                );
              })}
              {draft.rules.length === 0 && (
                <p className={styles.sectionHelp}>{policyText(lang, 'noRulesHelp')}</p>
              )}
              {draft.rules.map((rule, index) => {
                const enforcementOptions = allowedEnforcementsForMetric(rule.metric);
                const showRuleError = submitted && !freshRuleKeys.has(rule.key);
                const isDurationMode =
                  rule.windowKind === 'rolling' ||
                  ((rule.windowKind === 'fixed' || rule.windowKind === 'first_use') &&
                    rule.windowMode === 'duration');
                const isCalendarMode =
                  (rule.windowKind === 'fixed' || rule.windowKind === 'first_use') &&
                  rule.windowMode === 'calendar';
                const parsedLimit = parseStrictSafeInt(rule.limitValue, {
                  min: 1,
                  max: Number.MAX_SAFE_INTEGER,
                });
                const parsedDuration = parseStrictSafeInt(rule.durationMs, {
                  min: 1,
                  max: MAX_WINDOW_DURATION_MS,
                });
                const parsedCalendar = parseStrictSafeInt(rule.calendarMonths, {
                  min: 1,
                  max: MAX_CALENDAR_MONTHS,
                });
                const parsedAnchor = resolveRuleAnchorAtMs(rule);
                const limitInvalid =
                  showRuleError &&
                  (parsedLimit === undefined ||
                    Number.isNaN(parsedLimit) ||
                    (rule.metric === 'request' &&
                      rule.enforcement === 'hard' &&
                      rule.windowKind === 'rolling' &&
                      parsedLimit > MAX_HARD_ROLLING_REQUEST_LIMIT));
                const durationInvalid =
                  showRuleError &&
                  isDurationMode &&
                  (parsedDuration === undefined || Number.isNaN(parsedDuration));
                const calendarInvalid =
                  showRuleError &&
                  isCalendarMode &&
                  (parsedCalendar === undefined || Number.isNaN(parsedCalendar));
                const timezoneInvalid =
                  showRuleError && isCalendarMode && !isValidScheduleTimezone(rule.timezone);
                const anchorInvalid =
                  showRuleError &&
                  rule.windowKind === 'fixed' &&
                  (parsedAnchor === undefined ||
                    !Number.isSafeInteger(parsedAnchor) ||
                    parsedAnchor <= 0);
                return (
                  <div
                    className={styles.ruleRow}
                    key={rule.key}
                    data-testid={`policy-rule-row-${index}`}
                  >
                    <div className={styles.ruleRowHeader}>
                      <span className={styles.ruleRowTitle}>
                        {policyText(lang, 'ruleLabel', { index: index + 1 })}
                      </span>
                      <Button
                        variant="ghost"
                        size="xs"
                        type="button"
                        disabled={readOnly}
                        onClick={() => removeRule(rule.key)}
                      >
                        {policyText(lang, 'removeRule')}
                      </Button>
                    </div>
                    <div className={styles.field}>
                      <label className={styles.label} htmlFor={`rule-metric-${index}`}>
                        {policyText(lang, 'quotaRuleMetric')}
                      </label>
                      <select
                        id={`rule-metric-${index}`}
                        className={styles.select}
                        value={rule.metric}
                        disabled={readOnly}
                        data-testid={`policy-rule-metric-${index}`}
                        onChange={(event) =>
                          handleMetricChange(rule, event.target.value as GovernanceMetric)
                        }
                      >
                        {(['request', 'token', 'cost'] as GovernanceMetric[]).map((metric) => (
                          <option key={metric} value={metric}>
                            {policyText(lang, RULE_METRIC_LABEL[metric])}
                          </option>
                        ))}
                      </select>
                    </div>
                    <div className={styles.field}>
                      <label className={styles.label} htmlFor={`rule-enforcement-${index}`}>
                        {policyText(lang, 'quotaRuleEnforcement')}
                      </label>
                      <select
                        id={`rule-enforcement-${index}`}
                        className={styles.select}
                        value={rule.enforcement}
                        disabled={readOnly}
                        data-testid={`policy-rule-enforcement-${index}`}
                        onChange={(event) =>
                          handleEnforcementChange(
                            rule,
                            event.target.value as GovernanceEnforcement
                          )
                        }
                      >
                        {enforcementOptions.map((enforcement) => (
                          <option key={enforcement} value={enforcement}>
                            {policyText(lang, RULE_ENFORCEMENT_LABEL[enforcement])}
                          </option>
                        ))}
                      </select>
                    </div>
                    <div className={styles.field}>
                      <label className={styles.label} htmlFor={`rule-durability-${index}`}>
                        {policyText(lang, 'quotaRuleDurability')}
                      </label>
                      {rule.metric === 'request' && rule.enforcement === 'hard' ? (
                        <select
                          id={`rule-durability-${index}`}
                          className={styles.select}
                          value={rule.durability === 'crash_durable' ? 'crash_durable' : 'runtime_local'}
                          disabled={readOnly}
                          data-testid={`policy-rule-durability-${index}`}
                          onChange={(event) =>
                            updateRule(rule.key, {
                              durability: event.target.value as GovernanceDurability,
                            })
                          }
                        >
                          <option value="runtime_local">
                            {policyText(lang, 'durabilityRuntimeLocal')}
                          </option>
                          <option value="crash_durable">
                            {policyText(lang, 'durabilityCrashDurable')}
                          </option>
                        </select>
                      ) : (
                        <span
                          className={styles.detailValue}
                          data-testid={`policy-rule-durability-${index}`}
                        >
                          {policyText(lang, RULE_DURABILITY_LABEL[rule.durability])}
                        </span>
                      )}
                    </div>
                    <div className={styles.field}>
                      <label className={styles.label} htmlFor={`rule-limit-${index}`}>
                        {policyText(lang, 'quotaRuleLimit')}
                      </label>
                      <input
                        id={`rule-limit-${index}`}
                        className={styles.input + (limitInvalid ? ` ${styles.inputError}` : '')}
                        inputMode="numeric"
                        value={rule.limitValue}
                        disabled={readOnly}
                        aria-invalid={limitInvalid}
                        data-testid={`policy-rule-limit-${index}`}
                        onChange={(event) => updateRule(rule.key, { limitValue: event.target.value })}
                      />
                      {rule.metric === 'cost' &&
                        parsedLimit !== undefined &&
                        !Number.isNaN(parsedLimit) && (
                          <span
                            className={styles.help}
                            data-testid={`policy-rule-cost-preview-${index}`}
                          >
                            {governanceText(lang, 'costPreviewLabel', {
                              amount: formatMicroUsd(parsedLimit),
                            })}
                          </span>
                        )}
                      <span className={styles.help}>{policyText(lang, 'limitValueHelp')}</span>
                    </div>
                    <div className={styles.field}>
                      <label className={styles.label} htmlFor={`rule-window-kind-${index}`}>
                        {policyText(lang, 'windowKind')}
                      </label>
                      <select
                        id={`rule-window-kind-${index}`}
                        className={styles.select}
                        value={rule.windowKind}
                        disabled={readOnly}
                        data-testid={`policy-rule-window-kind-${index}`}
                        onChange={(event) => {
                          const nextKind = event.target.value as GovernanceWindowKind;
                          if (nextKind === 'rolling') {
                            updateRule(rule.key, {
                              windowKind: nextKind,
                              windowMode: 'duration',
                              calendarMonths: '',
                              timezone: '',
                              durationMs: rule.durationMs.trim() || '60000',
                            });
                          } else if (nextKind === 'lifetime') {
                            updateRule(rule.key, {
                              windowKind: nextKind,
                              windowMode: 'duration',
                              durationMs: '',
                              calendarMonths: '',
                              timezone: '',
                              anchorAtMs: '',
                              originalAnchorAtMs: undefined,
                              originalAnchorText: undefined,
                            });
                          } else if (rule.windowMode === 'calendar') {
                            updateRule(rule.key, {
                              windowKind: nextKind,
                              durationMs: '',
                              timezone: rule.timezone.trim() || 'UTC',
                            });
                          } else {
                            updateRule(rule.key, {
                              windowKind: nextKind,
                              calendarMonths: '',
                              timezone: '',
                            });
                          }
                        }}
                      >
                        {(
                          ['rolling', 'fixed', 'lifetime', 'first_use'] as GovernanceWindowKind[]
                        ).map((kind) => (
                          <option key={kind} value={kind}>
                            {policyText(lang, RULE_WINDOW_LABEL[kind])}
                          </option>
                        ))}
                      </select>
                    </div>
                    {(rule.windowKind === 'fixed' || rule.windowKind === 'first_use') && (
                      <div className={styles.field}>
                        <span className={styles.label}>
                          {governanceText(lang, 'windowModeLabel')}
                        </span>
                        <div
                          className={styles.tabList}
                          role="group"
                          aria-label={governanceText(lang, 'windowModeLabel')}
                        >
                          <button
                            type="button"
                            className={
                              styles.tab + (rule.windowMode === 'duration' ? ` ${styles.tabActive}` : '')
                            }
                            aria-pressed={rule.windowMode === 'duration'}
                            disabled={readOnly}
                            data-testid={`policy-rule-window-mode-duration-${index}`}
                            onClick={() =>
                              updateRule(rule.key, {
                                windowMode: 'duration',
                                calendarMonths: '',
                                timezone: '',
                              })
                            }
                          >
                            {governanceText(lang, 'windowModeDuration')}
                          </button>
                          <button
                            type="button"
                            className={
                              styles.tab + (rule.windowMode === 'calendar' ? ` ${styles.tabActive}` : '')
                            }
                            aria-pressed={rule.windowMode === 'calendar'}
                            disabled={readOnly}
                            data-testid={`policy-rule-window-mode-calendar-${index}`}
                            onClick={() =>
                              updateRule(rule.key, {
                                windowMode: 'calendar',
                                durationMs: '',
                                timezone: rule.timezone.trim() || 'UTC',
                              })
                            }
                          >
                            {governanceText(lang, 'windowModeCalendar')}
                          </button>
                        </div>
                      </div>
                    )}
                    {isDurationMode && (
                      <div className={styles.field}>
                        <label className={styles.label} htmlFor={`rule-duration-${index}`}>
                          {policyText(lang, 'windowDurationMs')}
                        </label>
                        <input
                          id={`rule-duration-${index}`}
                          className={styles.input + (durationInvalid ? ` ${styles.inputError}` : '')}
                          inputMode="numeric"
                          value={rule.durationMs}
                          disabled={readOnly}
                          aria-invalid={durationInvalid}
                          data-testid={`policy-rule-duration-${index}`}
                          onChange={(event) =>
                            updateRule(rule.key, { durationMs: event.target.value })
                          }
                        />
                        <div className={styles.presetRow}>
                          {(
                            [
                              ['60000', 'durationPreset1m'],
                              ['3600000', 'durationPreset1h'],
                              ['86400000', 'durationPreset24h'],
                            ] as Array<[string, GovernanceTextKey]>
                          ).map(([value, labelKey]) => (
                            <button
                              key={value}
                              type="button"
                              className={styles.presetChip}
                              disabled={readOnly}
                              data-testid={`policy-rule-duration-preset-${index}-${value}`}
                              onClick={() => updateRule(rule.key, { durationMs: value })}
                            >
                              {governanceText(lang, labelKey)}
                            </button>
                          ))}
                        </div>
                        {parsedDuration !== undefined && !Number.isNaN(parsedDuration) && (
                          <span
                            className={styles.help}
                            data-testid={`policy-rule-duration-preview-${index}`}
                          >
                            {governanceText(lang, 'durationPreviewLabel', {
                              duration: formatDurationMs(parsedDuration, lang),
                            })}
                          </span>
                        )}
                        <span className={styles.help}>
                          {policyText(lang, 'policyWindowDurationHelp')}
                        </span>
                      </div>
                    )}
                    {isCalendarMode && (
                      <>
                        <div className={styles.field}>
                          <label className={styles.label} htmlFor={`rule-calendar-${index}`}>
                            {policyText(lang, 'windowCalendarMonths')}
                          </label>
                          <input
                            id={`rule-calendar-${index}`}
                            className={styles.input + (calendarInvalid ? ` ${styles.inputError}` : '')}
                            inputMode="numeric"
                            value={rule.calendarMonths}
                            disabled={readOnly}
                            aria-invalid={calendarInvalid}
                            data-testid={`policy-rule-calendar-${index}`}
                            onChange={(event) =>
                              updateRule(rule.key, { calendarMonths: event.target.value })
                            }
                          />
                          <span className={styles.help}>
                            {policyText(lang, 'windowCalendarMonthsHelp')}
                          </span>
                        </div>
                        <div className={styles.field}>
                          <label className={styles.label} htmlFor={`rule-timezone-${index}`}>
                            {policyText(lang, 'windowTimezone')}
                          </label>
                          <input
                            id={`rule-timezone-${index}`}
                            className={styles.input + (timezoneInvalid ? ` ${styles.inputError}` : '')}
                            value={rule.timezone}
                            disabled={readOnly}
                            aria-invalid={timezoneInvalid}
                            data-testid={`policy-rule-timezone-${index}`}
                            onChange={(event) =>
                              updateRule(rule.key, { timezone: event.target.value })
                            }
                          />
                          <span className={styles.help}>
                            {policyText(lang, 'windowTimezoneHelp')}
                          </span>
                        </div>
                      </>
                    )}
                    {rule.windowKind === 'fixed' && (
                      <div className={styles.field}>
                        <label className={styles.label} htmlFor={`rule-anchor-${index}`}>
                          {policyText(lang, 'windowAnchorAtMs')}
                        </label>
                        <input
                          id={`rule-anchor-${index}`}
                          type="datetime-local"
                          className={styles.input + (anchorInvalid ? ` ${styles.inputError}` : '')}
                          value={rule.anchorAtMs}
                          disabled={readOnly}
                          aria-invalid={anchorInvalid}
                          data-testid={`policy-rule-anchor-${index}`}
                          onChange={(event) =>
                            updateRule(rule.key, { anchorAtMs: event.target.value })
                          }
                        />
                        <span className={styles.help}>
                          {governanceText(lang, 'windowAnchorHelp')}
                        </span>
                      </div>
                    )}
                    <div className={styles.field}>
                      <label className={styles.label} htmlFor={`rule-model-${index}`}>
                        {policyText(lang, 'quotaRuleModel')}
                      </label>
                      <input
                        id={`rule-model-${index}`}
                        className={styles.input}
                        value={rule.modelSelector}
                        disabled={readOnly}
                        data-testid={`policy-rule-model-${index}`}
                        onChange={(event) =>
                          updateRule(rule.key, { modelSelector: event.target.value })
                        }
                      />
                      <span className={styles.help}>
                        {policyText(lang, 'modelSelectorEntryHelp')}
                      </span>
                    </div>
                    {rule.metric === 'cost' && (
                      <p
                        className={styles.help + ' ' + styles.fieldWide}
                        data-testid={`policy-rule-cost-caveat-${index}`}
                      >
                        {policyText(lang, 'policyEditCostCaveat')}
                      </p>
                    )}
                    {rule.metric === 'token' && rule.enforcement === 'soft' && (
                      <p
                        className={styles.help + ' ' + styles.fieldWide}
                        data-testid={`policy-rule-token-soft-caveat-${index}`}
                      >
                        {policyText(lang, 'enforcementSoftOvershootRiskHelp')}
                      </p>
                    )}
                    {rule.metric === 'token' && (
                      <p
                        className={styles.help + ' ' + styles.fieldWide}
                        data-testid={`policy-rule-token-hard-hold-${index}`}
                      >
                        {policyText(lang, 'policyEditTokenHardHold')}
                      </p>
                    )}
                    {rule.metric === 'request' &&
                      rule.enforcement === 'hard' &&
                      rule.durability === 'runtime_local' && (
                        <p
                          className={styles.help + ' ' + styles.fieldWide}
                          data-testid={`policy-rule-restart-caveat-${index}`}
                        >
                          {policyText(
                            lang,
                            'enforcementHardDurabilityRuntimeLocalRestartCaveat'
                          )}
                        </p>
                      )}
                  </div>
                );
              })}
              <div>
                <Button
                  variant="secondary"
                  size="sm"
                  type="button"
                  disabled={readOnly || draft.rules.length >= MAX_RULES}
                  onClick={addRule}
                  data-testid="policy-add-rule"
                >
                  {policyText(lang, 'addRule')}
                </Button>
              </div>
            </div>
          )}
        </section>

        {/* 3. Access scope — collapsed by default */}
        <section className={styles.collapsible}>
          <button
            type="button"
            className={styles.collapsibleSummary}
            aria-expanded={expanded.access}
            onClick={() => toggleSection('access')}
          >
            <span>{policyText(lang, 'policyFormAccess')}</span>
            <span aria-hidden="true">{expanded.access ? '−' : '+'}</span>
          </button>
          {expanded.access && (
            <div className={styles.collapsibleBody}>
              <div className={styles.subGroupCard}>
              {/* Entry requested model ACL */}
              <div className={styles.field}>
                <label className={styles.checkboxRow}>
                  <input
                    type="checkbox"
                    className={styles.checkbox}
                    checked={draft.modelAccess.enabled}
                    disabled={readOnly}
                    data-testid="policy-model-access-enabled"
                    onChange={(event) =>
                      updateDraft({
                        modelAccess: { ...draft.modelAccess, enabled: event.target.checked },
                      })
                    }
                  />
                  <span>{policyText(lang, 'modelAccessEnable')}</span>
                </label>
                <span className={styles.help} data-testid="policy-model-access-scope-label">
                  {policyText(lang, 'policyModelAccessEntryScopeLabel')}
                </span>
              </div>
              {draft.modelAccess.enabled && (
                  <div className={styles.formGrid}>
                    <div className={styles.field}>
                      <label className={styles.label} htmlFor="model-access-mode">
                        {policyText(lang, 'modelAccessMode')}
                      </label>
                      <select
                        id="model-access-mode"
                        className={styles.select}
                        value={draft.modelAccess.mode}
                        disabled={readOnly}
                        data-testid="policy-model-access-mode"
                        onChange={(event) =>
                          updateDraft({
                            modelAccess: {
                              ...draft.modelAccess,
                              mode: event.target.value as GovernanceAccessMode,
                            },
                          })
                        }
                      >
                        <option value="allowlist">
                          {policyText(lang, 'modelAccessAllowlist')}
                        </option>
                        <option value="denylist">
                          {policyText(lang, 'modelAccessDenylist')}
                        </option>
                      </select>
                    </div>
                    <div className={styles.field + ' ' + styles.fieldWide}>
                      <label className={styles.label} htmlFor="model-access-models">
                        {policyText(lang, 'modelAccessModels')}
                      </label>
                      <textarea
                        id="model-access-models"
                        className={
                          styles.textarea +
                          (submitted && modelAccessInvalid ? ` ${styles.inputError}` : '')
                        }
                        value={draft.modelAccess.modelsText}
                        disabled={readOnly}
                        aria-invalid={submitted && modelAccessInvalid}
                        data-testid="policy-model-access-models"
                        onChange={(event) =>
                          updateDraft({
                            modelAccess: { ...draft.modelAccess, modelsText: event.target.value },
                          })
                        }
                      />
                      <span className={styles.help}>
                        {policyText(lang, 'modelAccessModelsHelp')}
                      </span>
                      {draft.modelAccess.mode === 'allowlist' &&
                        splitLines(draft.modelAccess.modelsText).length === 0 && (
                          <span
                            className={styles.fieldError}
                            data-testid="policy-model-access-empty-warning"
                          >
                            {policyText(lang, 'policyModelAccessEmptyAllowlistWarning')}
                          </span>
                        )}
                    </div>
                    <div className={styles.field}>
                      <label className={styles.checkboxRow}>
                        <input
                          type="checkbox"
                          className={styles.checkbox}
                          checked={draft.modelAccess.denyReservedPrefixes}
                          disabled={readOnly}
                          data-testid="policy-model-access-deny-reserved"
                          onChange={(event) =>
                            updateDraft({
                              modelAccess: {
                                ...draft.modelAccess,
                                denyReservedPrefixes: event.target.checked,
                              },
                            })
                          }
                        />
                        <span>{policyText(lang, 'modelAccessDenyReserved')}</span>
                      </label>
                      <span className={styles.help}>
                        {policyText(lang, 'modelAccessDenyReservedHelp')}
                      </span>
                    </div>
                  </div>
              )}
              </div>

              <div className={styles.subGroupCard}>
              {/* IP CIDR ACL */}
              <div className={styles.field}>
                <label className={styles.checkboxRow}>
                  <input
                    type="checkbox"
                    className={styles.checkbox}
                    checked={draft.ipAccess.enabled}
                    disabled={readOnly}
                    data-testid="policy-ip-access-enabled"
                    onChange={(event) =>
                      updateDraft({
                        ipAccess: { ...draft.ipAccess, enabled: event.target.checked },
                      })
                    }
                  />
                  <span>{policyText(lang, 'ipAccessEnable')}</span>
                </label>
              </div>
              {draft.ipAccess.enabled && (
                <div className={styles.formGrid}>
                  <div className={styles.field}>
                    <label className={styles.label} htmlFor="ip-access-mode">
                      {policyText(lang, 'ipAccessMode')}
                    </label>
                    <select
                      id="ip-access-mode"
                      className={styles.select}
                      value={draft.ipAccess.mode}
                      disabled={readOnly}
                      data-testid="policy-ip-access-mode"
                      onChange={(event) =>
                        updateDraft({
                          ipAccess: {
                            ...draft.ipAccess,
                            mode: event.target.value as GovernanceAccessMode,
                          },
                        })
                      }
                    >
                      <option value="allowlist">{policyText(lang, 'ipAccessAllowlist')}</option>
                      <option value="denylist">{policyText(lang, 'ipAccessDenylist')}</option>
                    </select>
                  </div>
                  <div className={styles.field + ' ' + styles.fieldWide}>
                    <label className={styles.label} htmlFor="ip-access-cidrs">
                      {policyText(lang, 'ipAccessCidrs')}
                    </label>
                    <textarea
                      id="ip-access-cidrs"
                      className={
                        styles.textarea +
                        (submitted && ipAccessInvalid ? ` ${styles.inputError}` : '')
                      }
                      value={draft.ipAccess.cidrsText}
                      disabled={readOnly}
                      aria-invalid={submitted && ipAccessInvalid}
                      data-testid="policy-ip-access-cidrs"
                      onChange={(event) =>
                        updateDraft({
                          ipAccess: { ...draft.ipAccess, cidrsText: event.target.value },
                        })
                      }
                    />
                    <span className={styles.help}>{policyText(lang, 'ipAccessCidrsHelp')}</span>
                  </div>
                </div>
              )}
              </div>

              <div className={styles.subGroupCard}>
              {/* Endpoint / Protocol ACL */}
              <div className={styles.field}>
                <label className={styles.checkboxRow}>
                  <input
                    type="checkbox"
                    className={styles.checkbox}
                    checked={draft.endpointAccess.enabled}
                    disabled={readOnly}
                    data-testid="policy-endpoint-access-enabled"
                    onChange={(event) =>
                      updateDraft({
                        endpointAccess: { ...draft.endpointAccess, enabled: event.target.checked },
                      })
                    }
                  />
                  <span>{policyText(lang, 'endpointAccessEnable')}</span>
                </label>
              </div>
              {draft.endpointAccess.enabled && (
                <div className={styles.formGrid}>
                  <div className={styles.field}>
                    <label className={styles.label} htmlFor="endpoint-access-mode">
                      {policyText(lang, 'endpointAccessMode')}
                    </label>
                    <select
                      id="endpoint-access-mode"
                      className={styles.select}
                      value={draft.endpointAccess.mode}
                      disabled={readOnly}
                      data-testid="policy-endpoint-access-mode"
                      onChange={(event) =>
                        updateDraft({
                          endpointAccess: {
                            ...draft.endpointAccess,
                            mode: event.target.value as GovernanceAccessMode,
                          },
                        })
                      }
                    >
                      <option value="allowlist">
                        {policyText(lang, 'endpointAccessAllowlist')}
                      </option>
                      <option value="denylist">
                        {policyText(lang, 'endpointAccessDenylist')}
                      </option>
                    </select>
                  </div>
                  <div className={styles.field + ' ' + styles.fieldWide}>
                    <span className={styles.label}>
                      {policyText(lang, 'endpointAccessProtocols')}
                    </span>
                    <div className={styles.badgeRow}>
                      {CANONICAL_PROTOCOLS.map((protocol) => {
                        const checked = draft.endpointAccess.protocols.includes(protocol);
                        return (
                          <label key={protocol} className={styles.checkboxRow}>
                            <input
                              type="checkbox"
                              className={styles.checkbox}
                              checked={checked}
                              disabled={readOnly}
                              data-testid={`policy-endpoint-protocol-${protocol}`}
                              onChange={(event) => {
                                const next = event.target.checked
                                  ? [...draft.endpointAccess.protocols, protocol]
                                  : draft.endpointAccess.protocols.filter(
                                      (item) => item !== protocol
                                    );
                                updateDraft({
                                  endpointAccess: { ...draft.endpointAccess, protocols: next },
                                });
                              }}
                            />
                            <span title={protocol}>{formatProtocolDisplay(protocol, lang)}</span>
                          </label>
                        );
                      })}
                    </div>
                    <span className={styles.help}>
                      {policyText(lang, 'endpointAccessProtocolsHelp')}
                    </span>
                  </div>
                  <div className={styles.field + ' ' + styles.fieldWide}>
                    <label className={styles.label} htmlFor="endpoint-access-endpoints">
                      {policyText(lang, 'endpointAccessEndpoints')}
                    </label>
                    <textarea
                      id="endpoint-access-endpoints"
                      className={
                        styles.textarea +
                        (submitted && endpointPathsInvalid ? ` ${styles.inputError}` : '')
                      }
                      value={draft.endpointAccess.endpointsText}
                      disabled={readOnly}
                      aria-invalid={submitted && endpointPathsInvalid}
                      data-testid="policy-endpoint-access-endpoints"
                      onChange={(event) =>
                        updateDraft({
                          endpointAccess: {
                            ...draft.endpointAccess,
                            endpointsText: event.target.value,
                          },
                        })
                      }
                    />
                    <span className={styles.help}>
                      {policyText(lang, 'endpointAccessEndpointsHelp')}
                    </span>
                  </div>
                  <div className={styles.field}>
                    <label className={styles.checkboxRow}>
                      <input
                        type="checkbox"
                        className={styles.checkbox}
                        checked={draft.endpointAccess.denyUngovernedSpecialPaths}
                        disabled={readOnly}
                        data-testid="policy-endpoint-deny-ungoverned"
                        onChange={(event) =>
                          updateDraft({
                            endpointAccess: {
                              ...draft.endpointAccess,
                              denyUngovernedSpecialPaths: event.target.checked,
                            },
                          })
                        }
                      />
                      <span>{policyText(lang, 'endpointAccessDenyUngoverned')}</span>
                    </label>
                    <span className={styles.help}>
                      {policyText(lang, 'endpointAccessDenyUngovernedHelp')}
                    </span>
                  </div>
                </div>
              )}
              </div>

              <div className={styles.subGroupCard}>
              {/* Schedule access */}
              <div className={styles.field}>
                <label className={styles.checkboxRow}>
                  <input
                    type="checkbox"
                    className={styles.checkbox}
                    checked={draft.scheduleAccess.enabled}
                    disabled={readOnly}
                    data-testid="policy-schedule-access-enabled"
                    onChange={(event) =>
                      updateDraft({
                        scheduleAccess: {
                          ...draft.scheduleAccess,
                          enabled: event.target.checked,
                          windows:
                            draft.scheduleAccess.windows.length > 0
                              ? draft.scheduleAccess.windows
                              : [emptyScheduleWindow()],
                        },
                      })
                    }
                  />
                  <span>{policyText(lang, 'scheduleAccessEnable')}</span>
                </label>
              </div>
              {draft.scheduleAccess.enabled && (
                <div className={styles.formGrid} data-testid="policy-schedule-access-editor">
                  <div className={styles.field}>
                    <label className={styles.label} htmlFor="schedule-access-mode">
                      {policyText(lang, 'scheduleAccessMode')}
                    </label>
                    <select
                      id="schedule-access-mode"
                      className={styles.select}
                      value={draft.scheduleAccess.mode}
                      disabled={readOnly}
                      data-testid="policy-schedule-access-mode"
                      onChange={(event) =>
                        updateDraft({
                          scheduleAccess: {
                            ...draft.scheduleAccess,
                            mode: event.target.value as GovernanceAccessMode,
                          },
                        })
                      }
                    >
                      <option value="allowlist">
                        {policyText(lang, 'scheduleAccessAllowlist')}
                      </option>
                      <option value="denylist">
                        {policyText(lang, 'scheduleAccessDenylist')}
                      </option>
                    </select>
                  </div>
                  <div className={styles.field}>
                    <label className={styles.label} htmlFor="schedule-access-timezone">
                      {policyText(lang, 'scheduleAccessTimezone')}
                    </label>
                    <input
                      id="schedule-access-timezone"
                      className={
                        styles.input +
                        (submitted && scheduleTimezoneInvalid ? ` ${styles.inputError}` : '')
                      }
                      value={draft.scheduleAccess.timezone}
                      placeholder={policyText(lang, 'scheduleAccessTimezonePlaceholder')}
                      disabled={readOnly}
                      aria-invalid={submitted && scheduleTimezoneInvalid}
                      data-testid="policy-schedule-access-timezone"
                      onChange={(event) =>
                        updateDraft({
                          scheduleAccess: {
                            ...draft.scheduleAccess,
                            timezone: event.target.value,
                          },
                        })
                      }
                    />
                    <span className={styles.help}>
                      {policyText(lang, 'scheduleAccessTimezoneHelp')}
                    </span>
                  </div>
                  <div className={styles.field + ' ' + styles.fieldWide}>
                    <span className={styles.label}>
                      {policyText(lang, 'scheduleAccessWindows')}
                    </span>
                    <span className={styles.help}>
                      {policyText(lang, 'scheduleAccessCrossMidnightHint')}
                    </span>
                    {draft.scheduleAccess.windows.map((window, index) => {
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
                      const scheduleTimeInvalid =
                        submitted &&
                        draft.scheduleAccess.enabled &&
                        (parsedStart === null || parsedEnd === null || parsedStart === parsedEnd);
                      return (
                        <div
                          className={styles.ruleRow}
                          key={window.key}
                          data-testid={`policy-schedule-window-${index}`}
                        >
                          <div className={styles.ruleRowHeader}>
                            <span className={styles.ruleRowTitle}>
                              {policyText(lang, 'scheduleAccessWindowLabel', { index: index + 1 })}
                              {crossMidnight && (
                                <>
                                  {' '}
                                  <span
                                    className={styles.badge + ' ' + styles.badgeInfo}
                                    data-testid={`policy-schedule-window-cross-midnight-${index}`}
                                  >
                                    {policyText(lang, 'scheduleAccessCrossMidnightBadge')}
                                  </span>
                                </>
                              )}
                            </span>
                            <Button
                              variant="ghost"
                              size="xs"
                              type="button"
                              disabled={readOnly || draft.scheduleAccess.windows.length <= 1}
                              data-testid={`policy-schedule-window-remove-${index}`}
                              onClick={() =>
                                updateDraft({
                                  scheduleAccess: {
                                    ...draft.scheduleAccess,
                                    windows: draft.scheduleAccess.windows.filter(
                                      (item) => item.key !== window.key
                                    ),
                                  },
                                })
                              }
                            >
                              {policyText(lang, 'scheduleAccessRemoveWindow')}
                            </Button>
                          </div>
                          <div className={styles.field + ' ' + styles.fieldWide}>
                            <span className={styles.label}>
                              {policyText(lang, 'scheduleAccessDays')}
                            </span>
                            <div className={styles.badgeRow}>
                              {[0, 1, 2, 3, 4, 5, 6].map((day) => {
                                const checked = window.days.includes(day);
                                return (
                                  <label key={day} className={styles.checkboxRow}>
                                    <input
                                      type="checkbox"
                                      className={styles.checkbox}
                                      checked={checked}
                                      disabled={readOnly}
                                      data-testid={`policy-schedule-window-${index}-day-${day}`}
                                      onChange={(event) => {
                                        const nextDays = event.target.checked
                                          ? normalizeScheduleDays([...window.days, day])
                                          : window.days.filter((item) => item !== day);
                                        updateDraft({
                                          scheduleAccess: {
                                            ...draft.scheduleAccess,
                                            windows: draft.scheduleAccess.windows.map((item) =>
                                              item.key === window.key
                                                ? { ...item, days: nextDays }
                                                : item
                                            ),
                                          },
                                        });
                                      }}
                                    />
                                    <span>{policyText(lang, governanceWeekdayKey(day))}</span>
                                  </label>
                                );
                              })}
                            </div>
                          </div>
                          <div className={styles.field}>
                            <label
                              className={styles.label}
                              htmlFor={`policy-schedule-start-${index}`}
                            >
                              {policyText(lang, 'scheduleAccessStartTime')}
                            </label>
                            <input
                              id={`policy-schedule-start-${index}`}
                              className={
                                styles.input + (scheduleTimeInvalid ? ` ${styles.inputError}` : '')
                              }
                              value={window.startTime}
                              placeholder="09:00"
                              disabled={readOnly}
                              aria-invalid={scheduleTimeInvalid}
                              data-testid={`policy-schedule-window-${index}-start`}
                              onChange={(event) =>
                                updateDraft({
                                  scheduleAccess: {
                                    ...draft.scheduleAccess,
                                    windows: draft.scheduleAccess.windows.map((item) =>
                                      item.key === window.key
                                        ? { ...item, startTime: event.target.value }
                                        : item
                                    ),
                                  },
                                })
                              }
                            />
                          </div>
                          <div className={styles.field}>
                            <label
                              className={styles.label}
                              htmlFor={`policy-schedule-end-${index}`}
                            >
                              {policyText(lang, 'scheduleAccessEndTime')}
                            </label>
                            <input
                              id={`policy-schedule-end-${index}`}
                              className={
                                styles.input + (scheduleTimeInvalid ? ` ${styles.inputError}` : '')
                              }
                              value={window.endTime}
                              placeholder="18:00"
                              disabled={readOnly}
                              aria-invalid={scheduleTimeInvalid}
                              data-testid={`policy-schedule-window-${index}-end`}
                              onChange={(event) =>
                                updateDraft({
                                  scheduleAccess: {
                                    ...draft.scheduleAccess,
                                    windows: draft.scheduleAccess.windows.map((item) =>
                                      item.key === window.key
                                        ? { ...item, endTime: event.target.value }
                                        : item
                                    ),
                                  },
                                })
                              }
                            />
                          </div>
                        </div>
                      );
                    })}
                    <div>
                      <Button
                        variant="secondary"
                        size="sm"
                        type="button"
                        disabled={
                          readOnly || draft.scheduleAccess.windows.length >= MAX_SCHEDULE_WINDOWS
                        }
                        data-testid="policy-schedule-add-window"
                        onClick={() =>
                          updateDraft({
                            scheduleAccess: {
                              ...draft.scheduleAccess,
                              windows: [...draft.scheduleAccess.windows, emptyScheduleWindow()],
                            },
                          })
                        }
                      >
                        {policyText(lang, 'scheduleAccessAddWindow')}
                      </Button>
                    </div>
                  </div>
                </div>
              )}
              </div>

              {submitted && accessErrors.length > 0 && (
                <div data-testid="policy-access-errors">
                  {accessErrors.map((error, index) => (
                    <p key={index} className={styles.fieldError}>
                      {error}
                    </p>
                  ))}
                </div>
              )}
            </div>
          )}
        </section>

        {/* 4. Traffic & concurrency — collapsed by default */}
        <section className={styles.collapsible}>
          <button
            type="button"
            className={styles.collapsibleSummary}
            aria-expanded={expanded.traffic}
            onClick={() => toggleSection('traffic')}
          >
            <span>{policyText(lang, 'policyFormTraffic')}</span>
            <span aria-hidden="true">{expanded.traffic ? '−' : '+'}</span>
          </button>
          {expanded.traffic && (
            <div className={styles.collapsibleBody}>
              <div className={styles.trafficGrid}>
                {(
                  [
                    ['rpm', 'trafficRpm'],
                    ['burst', 'trafficBurst'],
                    ['rps', 'trafficRps'],
                    ['rpsBurst', 'trafficRpsBurst'],
                    ['maxConcurrent', 'trafficMaxConcurrent'],
                    ['maxWsConnections', 'trafficMaxWsConnections'],
                    ['queueMaxDepth', 'trafficQueueMaxDepth'],
                    ['queueTimeoutMs', 'trafficQueueTimeoutMs'],
                    ['maxRequestBodyBytes', 'trafficMaxRequestBodyBytes'],
                  ] as Array<[keyof Omit<TrafficDraft, 'modelLimits'>, GovernanceTextKey]>
                ).map(([field, labelKey]) => {
                  const fieldInvalid = submitted && invalidTraffic.fields.has(field);
                  return (
                    <div
                      className={
                        styles.field +
                        (field === 'maxRequestBodyBytes' ? ` ${styles.fieldWide}` : '')
                      }
                      key={field}
                    >
                      <label className={styles.label} htmlFor={`traffic-${field}`}>
                        {policyText(lang, labelKey)}
                      </label>
                      <input
                        id={`traffic-${field}`}
                        className={styles.input + (fieldInvalid ? ` ${styles.inputError}` : '')}
                        inputMode="numeric"
                        placeholder="0"
                        value={draft.traffic[field]}
                        disabled={readOnly}
                        aria-invalid={fieldInvalid}
                        data-testid={`policy-traffic-${field}`}
                        onChange={(event) =>
                          updateDraft({
                            traffic: { ...draft.traffic, [field]: event.target.value },
                          })
                        }
                      />
                    </div>
                  );
                })}
              </div>
              <span className={styles.help}>{policyText(lang, 'globalTrafficZeroNote')}</span>
              <span className={styles.help}>{policyText(lang, 'trafficQueueHelp')}</span>
              <div className={styles.field}>
                <span className={styles.label}>{policyText(lang, 'trafficModelLimits')}</span>
                {draft.traffic.modelLimits.map((limit, index) => (
                  <div
                    className={styles.ruleRow}
                    key={limit.key}
                    data-testid={`policy-model-limit-row-${index}`}
                  >
                    <div className={styles.ruleRowHeader}>
                      <span className={styles.ruleRowTitle}>
                        {limit.model || policyText(lang, 'trafficModel')}
                      </span>
                      <Button
                        variant="ghost"
                        size="xs"
                        type="button"
                        disabled={readOnly}
                        onClick={() =>
                          updateDraft({
                            traffic: {
                              ...draft.traffic,
                              modelLimits: draft.traffic.modelLimits.filter(
                                (item) => item.key !== limit.key
                              ),
                            },
                          })
                        }
                      >
                        {policyText(lang, 'removeModelLimit')}
                      </Button>
                    </div>
                    {(
                      [
                        ['model', 'trafficModel'],
                        ['rpm', 'trafficRpm'],
                        ['burst', 'trafficBurst'],
                        ['rps', 'trafficRps'],
                        ['rpsBurst', 'trafficRpsBurst'],
                        ['maxConcurrent', 'trafficMaxConcurrent'],
                      ] as Array<[
                        keyof Omit<ModelLimitDraft, 'key' | 'ruleId'>,
                        GovernanceTextKey,
                      ]>
                    ).map(([field, labelKey]) => {
                      const fieldInvalid =
                        submitted && invalidTraffic.modelFields.has(`${limit.key}:${field}`);
                      return (
                        <div className={styles.field} key={field}>
                          <label className={styles.label} htmlFor={`model-limit-${index}-${field}`}>
                            {policyText(lang, labelKey)}
                          </label>
                          <input
                            id={`model-limit-${index}-${field}`}
                            className={styles.input + (fieldInvalid ? ` ${styles.inputError}` : '')}
                            inputMode={field === 'model' ? 'text' : 'numeric'}
                            placeholder={field === 'model' ? undefined : '0'}
                            value={limit[field]}
                            disabled={readOnly}
                            aria-invalid={fieldInvalid}
                            data-testid={`policy-model-limit-${index}-${field}`}
                            onChange={(event) =>
                              updateDraft({
                                traffic: {
                                  ...draft.traffic,
                                  modelLimits: draft.traffic.modelLimits.map((item) =>
                                    item.key === limit.key
                                      ? { ...item, [field]: event.target.value }
                                      : item
                                  ),
                                },
                              })
                            }
                          />
                        </div>
                      );
                    })}
                  </div>
                ))}
                <div>
                  <Button
                    variant="secondary"
                    size="sm"
                    type="button"
                    disabled={readOnly || draft.traffic.modelLimits.length >= MAX_MODEL_LIMITS}
                    data-testid="policy-add-model-limit"
                    onClick={() =>
                      updateDraft({
                        traffic: {
                          ...draft.traffic,
                          modelLimits: [
                            ...draft.traffic.modelLimits,
                            {
                              key: nextKey(),
                              model: '',
                              rpm: '',
                              burst: '',
                              rps: '',
                              rpsBurst: '',
                              maxConcurrent: '',
                            },
                          ],
                        },
                      })
                    }
                  >
                    {policyText(lang, 'addModelLimit')}
                  </Button>
                </div>
              </div>
              {submitted && trafficError && (
                <p className={styles.fieldError} data-testid="policy-traffic-error">
                  {trafficError}
                </p>
              )}
            </div>
          )}
        </section>

        {/* 5. Enforcement & saving notes — collapsed by default */}
        <section className={styles.collapsible}>
          <button
            type="button"
            className={styles.collapsibleSummary}
            aria-expanded={expanded.notes}
            onClick={() => toggleSection('notes')}
          >
            <span>{policyText(lang, 'policyFormNotes')}</span>
            <span aria-hidden="true">{expanded.notes ? '−' : '+'}</span>
          </button>
          {expanded.notes && (
            <div className={styles.collapsibleBody} data-testid="policy-editor-notes">
              <p className={styles.sectionHelp}>{policyText(lang, 'policyEditPendingNote')}</p>
              <p className={styles.sectionHelp}>{policyText(lang, 'policyEditNoUsageResetNote')}</p>
              <p className={styles.sectionHelp}>{policyText(lang, 'policyEditChannelScopeNote')}</p>
            </div>
          )}
        </section>

        {submitted && emptyError && (
          <p className={styles.fieldError} role="alert" data-testid="policy-empty-error">
            {emptyError}
          </p>
        )}
        {submitted && hasErrors && (
          <p className={styles.fieldError} role="alert" data-testid="policy-editor-validation-summary">
            {policyText(lang, 'policyEditValidationSummary')}
          </p>
        )}
        <button type="submit" className={styles.srOnly} tabIndex={-1} aria-hidden="true" />
      </form>
    </Modal>
  );
}

function stripTrafficIdentity(traffic: TrafficView | undefined): unknown {
  if (!traffic) return null;
  const modelLimits = (traffic.modelLimits ?? []).map((limit) => ({
    model: limit.model,
    ...(limit.rpm ? { rpm: limit.rpm } : {}),
    ...(limit.burst ? { burst: limit.burst } : {}),
    ...(limit.rps ? { rps: limit.rps } : {}),
    ...(limit.rpsBurst ? { rpsBurst: limit.rpsBurst } : {}),
    ...(limit.maxConcurrent ? { maxConcurrent: limit.maxConcurrent } : {}),
  }));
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
    ...(modelLimits.length ? { modelLimits } : {}),
  };
}

function stripModelIdentity(access: ModelAccessView | undefined): unknown {
  if (!access) return null;
  return {
    mode: access.mode,
    models: [...access.models],
    denyReservedPrefixes: access.denyReservedPrefixes,
  };
}

function stripEndpointIdentity(
  access: PolicyView['endpointAccess'] | CreatePolicyRequest['endpointAccess']
): unknown {
  if (!access) return null;
  const protocols = access.protocols ? [...access.protocols] : [];
  const endpoints = access.endpoints ? [...access.endpoints] : [];
  return {
    mode: access.mode,
    ...(protocols.length ? { protocols } : {}),
    ...(endpoints.length ? { endpoints } : {}),
    ...(access.denyUngovernedSpecialPaths ? { denyUngovernedSpecialPaths: true } : {}),
  };
}

function stripScheduleIdentity(access: ScheduleAccessView | undefined): unknown {
  if (!access) return null;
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

// Canonical rule shape for the impact summary: rule IDs are stripped from both
// the saved policy and the submitted request, absent fields are omitted, and
// window fields are keyed in a fixed order so ordering never shows a false diff.
function normalizeRulesForImpact(rules: readonly QuotaRuleView[]): unknown[] {
  return rules.map((rule) => ({
    metric: rule.metric,
    enforcement: rule.enforcement ?? 'observed',
    action: rule.action ?? 'notify',
    durability: rule.durability ?? 'none',
    limitValue: rule.limitValue,
    ...(rule.modelSelector ? { modelSelector: rule.modelSelector } : {}),
    window: {
      kind: rule.window.kind,
      ...(rule.window.durationMs !== undefined ? { durationMs: rule.window.durationMs } : {}),
      ...(rule.window.calendarMonths !== undefined
        ? { calendarMonths: rule.window.calendarMonths }
        : {}),
      ...(rule.window.anchorAtMs !== undefined ? { anchorAtMs: rule.window.anchorAtMs } : {}),
      ...(rule.window.timezone ? { timezone: rule.window.timezone } : {}),
    },
  }));
}
