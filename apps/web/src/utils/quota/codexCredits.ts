import { AxiosHeaders, type AxiosRequestConfig } from 'axios';
import type {
  AuthFileItem,
  CodexCreditsBalanceScope,
  CodexCreditsBalanceSource,
  CodexQuotaState,
} from '@/types';
import { apiCallApi, getApiCallErrorMessage } from '@/services/api/apiCall';
import {
  createScopedApiRequestConfig,
  type ApiClientRequestScope,
} from '@/services/api/client';
import { normalizeAuthIndex } from '@/utils/authIndex';
import { resolveCodexPlanDescriptor } from '@/utils/plans/providers/codex';
import { buildCodexRemainingBalanceUrl } from './constants';
import { buildCodexUsageRequestHeaders } from './codexRequestHeaders';
import { parseCodexUsagePayload } from './parsers';
import { createKeyedSerialTaskQueue } from './providerRefreshScheduler';
import { resolveCodexChatgptAccountIdEvidence, resolveCodexPlanType } from './resolvers';

export const CODEX_WORKSPACE_BALANCE_REQUEST_TIMEOUT_MS = 8000;
const WORKSPACE_BALANCE_CACHE_TTL_MS = 30_000;
const WORKSPACE_BALANCE_CACHE_MAX_ENTRIES = 128;

const CODEX_WORKSPACE_PLAN_TYPES: Record<string, true> = {
  team: true,
  business: true,
  business_premium_5x: true,
  business_usage_based: true,
  enterprise: true,
  enterprise_automation: true,
  enterprise_usage_based: true,
};

const CODEX_PERSONAL_PLAN_TYPES: Record<string, true> = {
  plus: true,
  pro_100: true,
  pro_200: true,
  pro_500: true,
  go: true,
};

export type CodexCreditsBalanceKind = 'amount' | 'zero' | 'unlimited' | 'missing' | 'invalid';

export interface ParsedCodexCreditsBalance {
  kind: CodexCreditsBalanceKind;
  normalizedRaw: string | null;
}

export interface CodexWorkspaceBalanceData {
  balance: string | null;
  observedAtMs: number | null;
  accountId: string | null;
  error: string | null;
  statusCode?: number;
  aborted?: boolean;
}

const STRICT_NON_NEGATIVE_DECIMAL_RE = /^\+?(?:(\d+)(?:\.(\d*))?|\.(\d+))$/;
const SCIENTIFIC_NON_NEGATIVE_RE = /^\+?(?:\d+(?:\.\d*)?|\.\d+)[eE][+-]?\d+$/;

const expandScientificDecimal = (trimmed: string): string | null => {
  const match = trimmed.match(/^\+?(\d+)?(?:\.(\d*))?[eE]([+-]?\d+)$/);
  if (!match) return null;
  const intPart = match[1] ?? '';
  const fracPart = match[2] ?? '';
  const exponent = Number(match[3]);
  if (!Number.isInteger(exponent)) return null;
  const rawDigits = `${intPart}${fracPart}`;
  const digits = rawDigits.replace(/^0+/, '');
  if (!digits) return '0';
  const leadingZeros = rawDigits.length - digits.length;
  const decimalPos = intPart.length + exponent - leadingZeros;
  if (Math.abs(decimalPos) > 1000) return null;
  if (decimalPos <= 0) {
    return `0.${'0'.repeat(-decimalPos)}${digits}`;
  }
  if (decimalPos >= digits.length) {
    return `${digits}${'0'.repeat(decimalPos - digits.length)}`;
  }
  return `${digits.slice(0, decimalPos)}.${digits.slice(decimalPos)}`;
};

const normalizeDecimalParts = (
  intPartRaw: string,
  fracPartRaw: string
): { intPart: string; fracPart: string; isZero: boolean } => {
  const intPart = intPartRaw.replace(/^0+/, '') || '0';
  const fracPart = fracPartRaw.replace(/0+$/, '');
  const isZero = intPart === '0' && fracPart.length === 0;
  return { intPart, fracPart, isZero };
};

export const parseCodexCreditsBalance = (
  balance: unknown,
  unlimited?: boolean | null
): ParsedCodexCreditsBalance => {
  if (unlimited === true) {
    return { kind: 'unlimited', normalizedRaw: null };
  }

  if (balance === undefined || balance === null) {
    return { kind: 'missing', normalizedRaw: null };
  }

  let trimmed: string;
  if (typeof balance === 'number') {
    if (!Number.isFinite(balance) || balance < 0) {
      return { kind: 'invalid', normalizedRaw: null };
    }
    trimmed = String(balance);
  } else if (typeof balance === 'string') {
    trimmed = balance.trim();
    if (!trimmed) {
      return { kind: 'missing', normalizedRaw: null };
    }
  } else {
    return { kind: 'invalid', normalizedRaw: null };
  }

  let candidate = trimmed;
  if (SCIENTIFIC_NON_NEGATIVE_RE.test(candidate)) {
    const expanded = expandScientificDecimal(candidate);
    if (!expanded) {
      return { kind: 'invalid', normalizedRaw: null };
    }
    candidate = expanded;
  }

  const match = candidate.match(STRICT_NON_NEGATIVE_DECIMAL_RE);
  if (!match) {
    return { kind: 'invalid', normalizedRaw: null };
  }

  const intRaw = match[1] ?? '0';
  const fracRaw = match[2] ?? match[3] ?? '';
  const { intPart, fracPart, isZero } = normalizeDecimalParts(intRaw, fracRaw);
  if (isZero) {
    return { kind: 'zero', normalizedRaw: '0' };
  }

  return {
    kind: 'amount',
    normalizedRaw: fracPart ? `${intPart}.${fracPart}` : intPart,
  };
};

const roundDecimalString = (
  intPart: string,
  fracPart: string,
  maxFractionDigits: number
): { intPart: string; fracPart: string } => {
  if (fracPart.length <= maxFractionDigits) {
    return { intPart, fracPart: fracPart.replace(/0+$/, '') };
  }

  const kept = fracPart.slice(0, maxFractionDigits);
  const nextDigit = fracPart.charCodeAt(maxFractionDigits) - 48;
  if (nextDigit < 5) {
    return { intPart, fracPart: kept.replace(/0+$/, '') };
  }

  const digits = `${intPart}${kept}`.split('').map((ch) => ch.charCodeAt(0) - 48);
  let carry = 1;
  for (let i = digits.length - 1; i >= 0 && carry > 0; i -= 1) {
    const sum = digits[i] + carry;
    if (sum >= 10) {
      digits[i] = sum - 10;
      carry = 1;
    } else {
      digits[i] = sum;
      carry = 0;
    }
  }
  if (carry > 0) {
    digits.unshift(1);
  }

  const splitIndex = digits.length - maxFractionDigits;
  const roundedInt = digits.slice(0, splitIndex).join('') || '0';
  const roundedFrac = digits
    .slice(splitIndex)
    .join('')
    .replace(/0+$/, '');
  return { intPart: roundedInt, fracPart: roundedFrac };
};

const formatBigIntWithLocale = (intPart: string, locale?: string): string => {
  try {
    return new Intl.NumberFormat(locale, {
      useGrouping: true,
      maximumFractionDigits: 0,
    }).format(BigInt(intPart));
  } catch {
    return intPart.replace(/\B(?=(\d{3})+(?!\d))/g, ',');
  }
};

const getLocaleDecimalSeparator = (locale?: string): string => {
  try {
    const parts = new Intl.NumberFormat(locale).formatToParts(1.5);
    return parts.find((part) => part.type === 'decimal')?.value ?? '.';
  } catch {
    return '.';
  }
};

export const formatCodexCreditsBalance = (
  balance: unknown,
  options: {
    unlimited?: boolean | null;
    unlimitedLabel?: string;
    locale?: string;
  } = {}
): string | null => {
  const parsed = parseCodexCreditsBalance(balance, options.unlimited);
  if (parsed.kind === 'unlimited') {
    return options.unlimitedLabel ?? 'Unlimited';
  }
  if (parsed.kind === 'missing' || parsed.kind === 'invalid') {
    return null;
  }
  if (parsed.kind === 'zero') {
    try {
      return new Intl.NumberFormat(options.locale, {
        minimumFractionDigits: 0,
        maximumFractionDigits: 2,
      }).format(0);
    } catch {
      return '0';
    }
  }

  const raw = parsed.normalizedRaw!;
  const [intRaw, fracRaw = ''] = raw.split('.');
  // Preserve visibility of tiny positive balances (< 0.01) up to 4 fraction digits
  // while keeping normal amounts concise (up to 2 fraction digits, matching Intl).
  let maxFractionDigits = 2;
  if (intRaw === '0' && fracRaw.length > 2 && /^00+[1-9]/.test(fracRaw)) {
    const firstNonZeroIndex = fracRaw.search(/[1-9]/);
    maxFractionDigits = Math.min(4, firstNonZeroIndex + 1);
  }
  const rounded = roundDecimalString(intRaw, fracRaw, maxFractionDigits);
  const decimalSep = getLocaleDecimalSeparator(options.locale);
  if (rounded.intPart === '0' && !rounded.fracPart) {
    // Positive non-zero balance smaller than 0.00005: never masquerade as exact zero.
    return `<0${decimalSep}0001`;
  }
  const formattedInt = formatBigIntWithLocale(rounded.intPart, options.locale);
  if (!rounded.fracPart) {
    return formattedInt;
  }
  return `${formattedInt}${decimalSep}${rounded.fracPart}`;
};

export const resolveCodexCreditsPlanScope = (
  planType: string | null | undefined
): CodexCreditsBalanceScope => {
  const descriptor = resolveCodexPlanDescriptor(planType);
  if (!descriptor) return 'unknown';
  if (CODEX_WORKSPACE_PLAN_TYPES[descriptor.canonicalPlanType]) {
    return 'workspace';
  }
  if (CODEX_PERSONAL_PLAN_TYPES[descriptor.canonicalPlanType]) {
    return 'personal';
  }
  return 'unknown';
};

export const isCodexWorkspaceCreditsPlan = (planType: string | null | undefined): boolean =>
  resolveCodexCreditsPlanScope(planType) === 'workspace';

export const isCodexCreditsAccountConsistent = (
  file: AuthFileItem,
  creditsBalanceAccountId: string | null | undefined,
  scope?: CodexCreditsBalanceScope | null
): boolean => {
  const evidence = resolveCodexChatgptAccountIdEvidence(file);
  if (evidence.invalid) return false;
  const recordedAccountId =
    typeof creditsBalanceAccountId === 'string' && creditsBalanceAccountId.trim().length > 0
      ? creditsBalanceAccountId.trim()
      : null;

  if (scope === 'workspace') {
    if (!evidence.accountId) return false;
    if (recordedAccountId && recordedAccountId !== evidence.accountId) return false;
    return true;
  }

  if (recordedAccountId && evidence.accountId && recordedAccountId !== evidence.accountId) {
    return false;
  }
  return true;
};

export const hasDisplayableCodexCredits = (input: {
  creditsBalance?: string | null;
  creditsHasCredits?: boolean | null;
  creditsUnlimited?: boolean | null;
}): boolean => {
  const parsed = parseCodexCreditsBalance(input.creditsBalance, input.creditsUnlimited);
  if (parsed.kind === 'unlimited' || parsed.kind === 'amount') {
    return true;
  }
  if (parsed.kind === 'zero') {
    return input.creditsHasCredits === true;
  }
  return false;
};

export const resolveCodexCreditsDisplayScope = (input: {
  creditsBalanceScope?: CodexCreditsBalanceScope | null;
  creditsBalanceSource?: CodexCreditsBalanceSource | null;
  planType?: string | null;
}): CodexCreditsBalanceScope => {
  if (input.creditsBalanceSource === 'workspace_balance_api') {
    return 'workspace';
  }
  if (input.creditsBalanceScope === 'workspace' || input.creditsBalanceScope === 'personal') {
    return input.creditsBalanceScope;
  }
  return resolveCodexCreditsPlanScope(input.planType);
};

export const shouldFetchCodexWorkspaceBalance = (
  file: AuthFileItem,
  state: Pick<
    CodexQuotaState,
    | 'status'
    | 'planType'
    | 'creditsHasCredits'
    | 'creditsUnlimited'
    | 'creditsBalance'
    | 'creditsBalanceSource'
    | 'creditsBalanceObservedAtMs'
    | 'creditsBalanceAccountId'
    | 'creditsBalanceNeedsWorkspaceLookup'
    | 'fetchedAtMs'
  >
): boolean => {
  if (state.status !== 'success') return false;
  const authIndex = normalizeAuthIndex(file['auth_index'] ?? file.authIndex);
  if (!authIndex) return false;

  const idEvidence = resolveCodexChatgptAccountIdEvidence(file);
  if (idEvidence.invalid || !idEvidence.accountId) return false;

  const effectivePlanType = state.planType ?? resolveCodexPlanType(file);
  if (!isCodexWorkspaceCreditsPlan(effectivePlanType)) return false;

  if (state.creditsHasCredits !== true || state.creditsUnlimited === true) return false;

  // Explicit signal from buildSuccessState when the latest wham/usage response
  // omitted or returned an invalid balance (even if a prior balance was carried
  // forward for flicker-free display).
  if (state.creditsBalanceNeedsWorkspaceLookup === true) {
    return true;
  }
  if (state.creditsBalanceNeedsWorkspaceLookup === false) {
    return false;
  }

  const parsed = parseCodexCreditsBalance(state.creditsBalance, state.creditsUnlimited);
  if (parsed.kind === 'amount' || parsed.kind === 'zero') {
    const observedAtMs =
      typeof state.creditsBalanceObservedAtMs === 'number' &&
      Number.isFinite(state.creditsBalanceObservedAtMs)
        ? state.creditsBalanceObservedAtMs
        : 0;
    const fetchedAtMs =
      typeof state.fetchedAtMs === 'number' && Number.isFinite(state.fetchedAtMs)
        ? state.fetchedAtMs
        : 0;
    if (
      state.creditsBalanceSource !== 'workspace_balance_api' &&
      (fetchedAtMs === 0 || observedAtMs === 0 || observedAtMs >= fetchedAtMs)
    ) {
      return false;
    }
    if (
      state.creditsBalanceAccountId === idEvidence.accountId &&
      fetchedAtMs > 0 &&
      observedAtMs >= fetchedAtMs
    ) {
      return false;
    }
  }

  return true;
};

interface WorkspaceBalanceCacheEntry {
  balance: string;
  observedAtMs: number;
  accountId: string;
  expiresAtMs: number;
}

interface PendingWorkspaceBalance {
  authIndex: string;
  consumers: Set<() => boolean>;
  controller: AbortController;
  promise: Promise<CodexWorkspaceBalanceData>;
}

const workspaceBalanceQueue = createKeyedSerialTaskQueue();
let nextWorkspaceBalanceTaskId = 0;
let workspaceBalanceCacheGeneration = 0;
const workspaceBalanceCache = new Map<string, WorkspaceBalanceCacheEntry>();
const deniedWorkspaceCredentials = new Map<string, number>();
const pendingWorkspaceBalances = new Map<string, PendingWorkspaceBalance>();
const pendingFallbackBalances = new Map<string, PendingWorkspaceBalance>();
const activeWorkspaceControllers = new Set<AbortController>();

export const clearCodexWorkspaceBalanceCache = (): void => {
  workspaceBalanceCacheGeneration += 1;
  workspaceBalanceCache.clear();
  deniedWorkspaceCredentials.clear();
  for (const controller of activeWorkspaceControllers) {
    controller.abort();
  }
  activeWorkspaceControllers.clear();
  pendingWorkspaceBalances.clear();
  pendingFallbackBalances.clear();
};

const isCredentialDenied = (key: string, nowMs: number): boolean => {
  const expiresAtMs = deniedWorkspaceCredentials.get(key);
  if (expiresAtMs === undefined) return false;
  if (expiresAtMs <= nowMs) {
    deniedWorkspaceCredentials.delete(key);
    return false;
  }
  return true;
};

const markCredentialDenied = (key: string, nowMs: number, generation: number): void => {
  if (generation !== workspaceBalanceCacheGeneration) return;
  if (deniedWorkspaceCredentials.has(key)) {
    deniedWorkspaceCredentials.delete(key);
  }
  deniedWorkspaceCredentials.set(key, nowMs + WORKSPACE_BALANCE_CACHE_TTL_MS);
  while (deniedWorkspaceCredentials.size > WORKSPACE_BALANCE_CACHE_MAX_ENTRIES) {
    const oldestKey = deniedWorkspaceCredentials.keys().next().value;
    if (oldestKey === undefined) break;
    deniedWorkspaceCredentials.delete(oldestKey);
  }
};

const readProxyUrl = (file: AuthFileItem): string => {
  const candidates = [file['proxy_url'], file.proxyUrl];
  for (const value of candidates) {
    if (typeof value === 'string' && value.trim()) {
      return value.trim();
    }
  }
  return '';
};

const buildWorkspaceBalanceDedupeKey = (
  accountId: string,
  file: AuthFileItem,
  requestConfig?: AxiosRequestConfig
): string | null => {
  if (
    !requestConfig?.baseURL ||
    !('cpampScopedRequest' in requestConfig) ||
    !requestConfig.cpampScopedRequest ||
    requestConfig.cancelToken
  ) {
    return null;
  }
  const headers = AxiosHeaders.from(requestConfig.headers as AxiosHeaders | undefined).toJSON();
  // Kept strictly in memory; never logged or serialized externally.
  // Isolates by connection endpoint, auth header, credential proxy, and workspace accountId.
  return JSON.stringify([
    requestConfig.baseURL,
    Object.keys(headers)
      .sort()
      .map((key) => [key, headers[key]]),
    readProxyUrl(file),
    accountId,
  ]);
};

const readCachedWorkspaceBalance = (
  key: string,
  nowMs: number
): WorkspaceBalanceCacheEntry | null => {
  const entry = workspaceBalanceCache.get(key);
  if (!entry) return null;
  if (entry.expiresAtMs <= nowMs) {
    workspaceBalanceCache.delete(key);
    return null;
  }
  return entry;
};

const writeCachedWorkspaceBalance = (
  key: string,
  accountId: string,
  balance: string,
  observedAtMs: number,
  generation: number
): void => {
  if (generation !== workspaceBalanceCacheGeneration) return;
  if (workspaceBalanceCache.has(key)) {
    workspaceBalanceCache.delete(key);
  }
  workspaceBalanceCache.set(key, {
    balance,
    observedAtMs,
    accountId,
    expiresAtMs: observedAtMs + WORKSPACE_BALANCE_CACHE_TTL_MS,
  });
  while (workspaceBalanceCache.size > WORKSPACE_BALANCE_CACHE_MAX_ENTRIES) {
    const oldestKey = workspaceBalanceCache.keys().next().value;
    if (oldestKey === undefined) break;
    workspaceBalanceCache.delete(oldestKey);
  }
};

const isAbortLikeError = (err: unknown, signal?: AbortSignal): boolean => {
  if (signal?.aborted) return true;
  if (!err || typeof err !== 'object') return false;
  const candidate = err as { name?: unknown; code?: unknown };
  return (
    candidate.name === 'CanceledError' ||
    candidate.name === 'AbortError' ||
    candidate.code === 'ERR_CANCELED'
  );
};

const requestWorkspaceBalanceOnce = async (
  authIndex: string,
  accountId: string,
  requestConfig: AxiosRequestConfig | undefined,
  isCurrent: () => boolean
): Promise<CodexWorkspaceBalanceData> => {
  const signal = requestConfig?.signal as AbortSignal | undefined;
  if (signal?.aborted || !isCurrent()) {
    return { balance: null, observedAtMs: null, accountId, error: null, aborted: true };
  }

  const configuredTimeout = requestConfig?.timeout;
  const timeout =
    configuredTimeout && configuredTimeout > 0
      ? Math.min(configuredTimeout, CODEX_WORKSPACE_BALANCE_REQUEST_TIMEOUT_MS)
      : CODEX_WORKSPACE_BALANCE_REQUEST_TIMEOUT_MS;

  try {
    const result = await apiCallApi.request(
      {
        authIndex,
        method: 'GET',
        url: buildCodexRemainingBalanceUrl(accountId),
        header: buildCodexUsageRequestHeaders(accountId),
      },
      { ...requestConfig, timeout }
    );

    if (signal?.aborted || !isCurrent()) {
      return { balance: null, observedAtMs: null, accountId, error: null, aborted: true };
    }

    if (!result.hasStatusCode || result.statusCode < 200 || result.statusCode >= 300) {
      return {
        balance: null,
        observedAtMs: null,
        accountId,
        error: getApiCallErrorMessage(result),
        statusCode: result.hasStatusCode ? result.statusCode : undefined,
      };
    }

    const payload = parseCodexUsagePayload(result.body ?? result.bodyText) as
      | { balance?: unknown }
      | null;
    const parsed = parseCodexCreditsBalance(payload?.balance, false);
    if (parsed.kind !== 'amount' && parsed.kind !== 'zero') {
      return {
        balance: null,
        observedAtMs: null,
        accountId,
        error: null,
        statusCode: result.statusCode,
      };
    }

    return {
      balance: parsed.normalizedRaw,
      observedAtMs: Date.now(),
      accountId,
      error: null,
      statusCode: result.statusCode,
    };
  } catch (err: unknown) {
    if (isAbortLikeError(err, signal)) {
      return { balance: null, observedAtMs: null, accountId, error: null, aborted: true };
    }
    return {
      balance: null,
      observedAtMs: null,
      accountId,
      error: err instanceof Error ? err.message : 'Failed to fetch Codex workspace balance',
    };
  }
};

/**
 * Reads a Team / Business / Enterprise workspace's paid credit balance via CPA api-call.
 *
 * Bounded in-flight coalescing + short TTL success cache (scoped by connection, proxy,
 * and workspace accountId) keeps batch refreshes for multi-credential workspaces to a
 * single upstream request while preventing cross-credential permission/failure pollution.
 */
export const fetchCodexWorkspaceBalance = async (
  file: AuthFileItem,
  requestScope?: ApiClientRequestScope,
  options: {
    isCurrent?: () => boolean;
    signal?: AbortSignal;
    timeout?: number;
  } = {}
): Promise<CodexWorkspaceBalanceData> => {
  const authIndex = normalizeAuthIndex(file['auth_index'] ?? file.authIndex);
  const idEvidence = resolveCodexChatgptAccountIdEvidence(file);
  if (!authIndex || idEvidence.invalid || !idEvidence.accountId) {
    return { balance: null, observedAtMs: null, accountId: null, error: null };
  }

  const accountId = idEvidence.accountId;
  const isCurrent = options.isCurrent ?? (() => true);
  const consumerIsCurrent = () => !options.signal?.aborted && isCurrent();
  if (!consumerIsCurrent()) {
    return { balance: null, observedAtMs: null, accountId, error: null, aborted: true };
  }

  const scopedConfig = requestScope ? createScopedApiRequestConfig(requestScope) : undefined;
  const baseConfig: AxiosRequestConfig | undefined =
    scopedConfig || options.signal || options.timeout !== undefined
      ? {
          ...scopedConfig,
          ...(options.signal ? { signal: options.signal } : {}),
          ...(options.timeout !== undefined ? { timeout: options.timeout } : {}),
        }
      : undefined;

  const dedupeKey = buildWorkspaceBalanceDedupeKey(accountId, file, baseConfig);
  if (!dedupeKey) {
    return requestWorkspaceBalanceOnce(authIndex, accountId, baseConfig, consumerIsCurrent);
  }

  const generation = workspaceBalanceCacheGeneration;
  const credentialKey = `${dedupeKey}::auth::${authIndex}`;
  const runScopedEntry = async (
    registry: Map<string, PendingWorkspaceBalance>,
    registryKey: string
  ): Promise<{ entry: PendingWorkspaceBalance; outcome: CodexWorkspaceBalanceData }> => {
    let pending = registry.get(registryKey);
    if (pending?.controller.signal.aborted) {
      pending = undefined;
    }

    if (!pending) {
      const consumers = new Set<() => boolean>([consumerIsCurrent]);
      const controller = new AbortController();
      activeWorkspaceControllers.add(controller);
      const anyCurrent = () => [...consumers].some((fn) => fn());
      const created: PendingWorkspaceBalance = {
        authIndex,
        consumers,
        controller,
        promise: Promise.resolve({
          balance: null,
          observedAtMs: null,
          accountId,
          error: null,
        }),
      };
      let outcome: CodexWorkspaceBalanceData = {
        balance: null,
        observedAtMs: null,
        accountId,
        error: null,
      };
      created.promise = workspaceBalanceQueue
        .run(`codex-workspace-balance-${nextWorkspaceBalanceTaskId++}`, async () => {
          try {
            if (!anyCurrent() || generation !== workspaceBalanceCacheGeneration) {
              outcome = { balance: null, observedAtMs: null, accountId, error: null, aborted: true };
              return;
            }
            outcome = await requestWorkspaceBalanceOnce(
              authIndex,
              accountId,
              { ...baseConfig, signal: controller.signal },
              anyCurrent
            );
            if (outcome.statusCode === 401 || outcome.statusCode === 403) {
              markCredentialDenied(`${dedupeKey}::auth::${authIndex}`, Date.now(), generation);
            } else if (
              outcome.balance !== null &&
              outcome.observedAtMs !== null &&
              !outcome.error &&
              !outcome.aborted
            ) {
              deniedWorkspaceCredentials.delete(`${dedupeKey}::auth::${authIndex}`);
              writeCachedWorkspaceBalance(
                dedupeKey,
                accountId,
                outcome.balance,
                outcome.observedAtMs,
                generation
              );
            }
          } finally {
            activeWorkspaceControllers.delete(controller);
            if (registry.get(registryKey) === created) {
              registry.delete(registryKey);
            }
          }
        })
        .then(() => outcome);
      pending = created;
      registry.set(registryKey, created);
    }

    const entry = pending;
    entry.consumers.add(consumerIsCurrent);
    let resolveAbort!: (value: CodexWorkspaceBalanceData) => void;
    const abortRace = new Promise<CodexWorkspaceBalanceData>((resolve) => {
      resolveAbort = resolve;
    });
    const onAbort = () => {
      resolveAbort({ balance: null, observedAtMs: null, accountId, error: null, aborted: true });
      if (![...entry.consumers].some((fn) => fn())) {
        entry.controller.abort();
      }
    };
    options.signal?.addEventListener?.('abort', onAbort, { once: true });

    try {
      const outcome = options.signal
        ? await Promise.race([entry.promise, abortRace])
        : await entry.promise;
      return { entry, outcome };
    } finally {
      entry.consumers.delete(consumerIsCurrent);
      options.signal?.removeEventListener?.('abort', onAbort);
    }
  };

  // Credentials that recently received 401/403 must not borrow another
  // credential's cached workspace balance; re-verify under their own authIndex.
  if (isCredentialDenied(credentialKey, Date.now())) {
    const { outcome } = await runScopedEntry(pendingFallbackBalances, credentialKey);
    if (!consumerIsCurrent()) {
      return { balance: null, observedAtMs: null, accountId, error: null, aborted: true };
    }
    return outcome;
  }

  const cached = readCachedWorkspaceBalance(dedupeKey, Date.now());
  if (cached) {
    return {
      balance: cached.balance,
      observedAtMs: cached.observedAtMs,
      accountId: cached.accountId,
      error: null,
    };
  }

  const { entry, outcome: sharedOutcome } = await runScopedEntry(
    pendingWorkspaceBalances,
    dedupeKey
  );

  if (!consumerIsCurrent()) {
    return { balance: null, observedAtMs: null, accountId, error: null, aborted: true };
  }

  // Permission isolation: if another credential in the same workspace received
  // 401/403 (credential-scoped auth/permission failure), do not let that failure
  // poison this credential — allow one bounded, queued, abortable fallback keyed
  // by this credential's own authIndex.
  if (
    entry.authIndex !== authIndex &&
    (sharedOutcome.statusCode === 401 || sharedOutcome.statusCode === 403)
  ) {
    const { outcome: fallbackOutcome } = await runScopedEntry(
      pendingFallbackBalances,
      credentialKey
    );
    if (!consumerIsCurrent()) {
      return { balance: null, observedAtMs: null, accountId, error: null, aborted: true };
    }
    return fallbackOutcome;
  }

  return sharedOutcome;
};
