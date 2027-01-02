import { describe, expect, it } from 'vitest';
import type { AuthFileItem, CodexQuotaState } from '@/types';
import type { UsageHeaderSnapshot } from '@/services/api/usageService';
import {
  buildCodexQuotaWindowInfos,
  classifyCodexActiveLimit,
  CODEX_IMAGE_QUOTA_SCOPE_KEY,
  CODEX_MAIN_QUOTA_SCOPE_KEY,
  CODEX_SPARK_MODEL_ID,
  CODEX_UNKNOWN_REQUEST_SCOPE_KEY,
  inferCodexQuotaScopeFromProviderWindowId,
  isCodexImageQuotaModelScope,
  isCodexImageQuotaWindow,
  isCodexMainQuotaModelScope,
  resolveCodexUsageQuotaScope,
} from './quota/codexQuota';
import {
  buildObservedCodexQuotaFromHeaderSnapshot,
  buildUsageHeaderSnapshotLookup,
  getHighConfidenceCodexImageHeaderSnapshotForAuthFile,
  getHighConfidenceUsageHeaderSnapshotForAuthFile,
} from './usageHeaderSnapshots';
import { buildObservedCodexQuotaState } from '@/components/quota/quotaConfigs';
import {
  getAuthFileCodexStatus,
  getAuthFileSelectionKey,
  getFreshAuthFileCodexStatusSources,
} from '@/features/authFiles/model/credentialStatus';
import {
  classifyAccountRequestEvidence,
  hasAccountQuotaLimitEvidence,
  resolveAccountRequestQuotaEvidence,
} from '@/features/accounts/model/accountHealthEvidence';
import { resolveAccountQuota } from '@/features/accounts/model/accountQuotaSummary';
import {
  isKnownHealthyCodexQuota,
  reconcileCodexQuotaEvidence,
} from '@/features/accounts/model/accountCredentialEvidence';
import {
  getQuotaWindowReadableLabel,
  selectAccountQuotaMainListWindows,
} from '@/features/accounts/model/accountsPagePresentation';
import { getQuotaWindowHeading } from '@/features/accounts/model/quotaWindowHeading';
import type { AccountQuotaDisplayWindow } from '@/features/accounts/model/accountQuotaDisplayWindows';
import type { AccountRow } from '@/features/accounts/model/accountRows';
import type { AccountDetailQuotaWindow } from '@/features/accounts/model/accountDetailViewModel';
import enLocale from '@/i18n/locales/en.json';
import ruLocale from '@/i18n/locales/ru.json';
import zhCNLocale from '@/i18n/locales/zh-CN.json';
import zhTWLocale from '@/i18n/locales/zh-TW.json';

const mockT = ((key: string, params?: Record<string, unknown>) => {
  if (key === 'codex_quota.image_daily_window') return '绘图额度（24 小时）';
  if (key === 'codex_quota.primary_window') return '5 小时限额';
  if (key === 'codex_quota.secondary_window') return '周限额';
  if (key === 'codex_quota.additional_generic_window') {
    return `${String(params?.name ?? '')} ${String(params?.duration ?? '')} 限额`;
  }
  if (key === 'accounts.detail_snapshot_window_daily') return '每日额度';
  if (key === 'accounts.quota_window_five_hour_limit') return '5 小时额度';
  if (key === 'accounts.quota_window_weekly_limit') return '7 天额度';
  if (key === 'accounts.quota_window_daily_limit') return '每日额度';
  return key;
}) as unknown as Parameters<typeof getQuotaWindowHeading>[1];

const makeCodexRow = (): AccountRow =>
  ({
    key: 'codex-1',
    provider: 'codex',
  }) as unknown as AccountRow;

const makeDisplayWindow = (
  overrides: Partial<AccountQuotaDisplayWindow>
): AccountQuotaDisplayWindow => ({
  key: 'five-hour',
  label: '5 小时限额',
  remainingPercent: 80,
  usedPercent: 20,
  resetLabel: 'in 2h',
  resetAtMs: 1_800_000_000_000,
  resetAccuracy: 'exact',
  fromMs: null,
  toMs: null,
  kind: 'five_hour',
  source: 'codex',
  limitWindowSeconds: 18_000,
  modelScope: { kind: 'family', key: CODEX_MAIN_QUOTA_SCOPE_KEY, complete: true },
  ...overrides,
});

describe('Codex image generation quota isolation (Web)', () => {
  it('classifies ActiveLimit across all six states and never downgrades conflict', () => {
    expect(classifyCodexActiveLimit(undefined, false)).toBe('missing');
    expect(classifyCodexActiveLimit('   ', false)).toBe('missing');
    expect(classifyCodexActiveLimit('premium', false)).toBe('premium');
    expect(classifyCodexActiveLimit('IMAGEGEN_PREMIUM', false)).toBe('imagegen_premium');
    expect(classifyCodexActiveLimit('imagegen_premium', true)).toBe('conflict');
    expect(classifyCodexActiveLimit('', true)).toBe('conflict');
    expect(classifyCodexActiveLimit('imagegen_premium\n', false)).toBe('malformed');
    expect(classifyCodexActiveLimit('premium, imagegen_premium', false)).toBe('malformed');
    expect(classifyCodexActiveLimit('imagegen-premium', false)).toBe('unknown');
    expect(classifyCodexActiveLimit('codex_bengalfox', false)).toBe('unknown');
    expect(classifyCodexActiveLimit('future_pool', false)).toBe('unknown');

    const conflictScope = resolveCodexUsageQuotaScope({
      model: 'gpt-5.4',
      activeLimit: 'imagegen_premium',
      activeLimitConflict: true,
    });
    expect(conflictScope.modelScope).toEqual({
      kind: 'feature',
      key: CODEX_UNKNOWN_REQUEST_SCOPE_KEY,
      complete: false,
    });

    const imageScope = resolveCodexUsageQuotaScope({
      model: 'gpt-5.4',
      activeLimit: 'imagegen_premium',
    });
    expect(isCodexImageQuotaModelScope(imageScope.modelScope)).toBe(true);
    expect(imageScope.providerWindowIdPrefix).toBe('imagegen-premium');

    const premiumHistoricalImage = resolveCodexUsageQuotaScope({
      model: 'gpt-image-2',
      activeLimit: 'premium',
    });
    expect(isCodexMainQuotaModelScope(premiumHistoricalImage.modelScope)).toBe(true);

    const sparkScope = resolveCodexUsageQuotaScope({
      model: CODEX_SPARK_MODEL_ID,
      activeLimit: 'codex_bengalfox',
    });
    expect(sparkScope.modelScope.kind).toBe('models');

    const unknownPool = resolveCodexUsageQuotaScope({
      model: 'gpt-5.4',
      activeLimit: 'future_pool',
    });
    expect(isCodexMainQuotaModelScope(unknownPool.modelScope)).toBe(false);
    expect(isCodexImageQuotaModelScope(unknownPool.modelScope)).toBe(false);
    expect(unknownPool.modelScope.complete).toBe(false);

    expect(
      isCodexImageQuotaModelScope(
        inferCodexQuotaScopeFromProviderWindowId('imagegen-premium-0-window-1d-0')
      )
    ).toBe(true);
  });

  it('labels only exact 24h imagegen_premium windows as image_daily_window and keeps real duration otherwise', () => {
    const nowMs = 1_750_000_000_000;
    const img24hSnap: UsageHeaderSnapshot = {
      event_hash: 'evt-img-24h',
      timestamp_ms: nowMs,
      model: 'gpt-5.4',
      response_metadata: {
        quota: {
          plan_type: 'team',
          active_limit: 'imagegen_premium',
          primary: {
            used_percent: 80,
            reset_at_ms: nowMs + 12 * 3600 * 1000,
            window_minutes: 1440,
          },
        },
      },
    };
    const observed24h = buildObservedCodexQuotaFromHeaderSnapshot(img24hSnap);
    expect(observed24h?.activeLimitConflict).toBe(false);
    expect(isCodexImageQuotaModelScope(observed24h?.quotaScope.modelScope)).toBe(true);
    const windows24h = buildCodexQuotaWindowInfos(observed24h!.payload!, {
      observedAtMs: nowMs,
      source: 'response_header',
      rateLimitScope: observed24h!.quotaScope,
    });
    expect(windows24h).toHaveLength(1);
    expect(windows24h[0].id).toBe('imagegen-premium-0-window-1d-0');
    expect(windows24h[0].labelKey).toBe('codex_quota.image_daily_window');

    // Non-24h (12h) imagegen window must NOT use image_daily_window.
    const img12hSnap: UsageHeaderSnapshot = {
      ...img24hSnap,
      event_hash: 'evt-img-12h',
      response_metadata: {
        quota: {
          plan_type: 'team',
          active_limit: 'imagegen_premium',
          primary: {
            used_percent: 40,
            reset_at_ms: nowMs + 6 * 3600 * 1000,
            window_minutes: 720,
          },
        },
      },
    };
    const observed12h = buildObservedCodexQuotaFromHeaderSnapshot(img12hSnap);
    const windows12h = buildCodexQuotaWindowInfos(observed12h!.payload!, {
      observedAtMs: nowMs,
      source: 'response_header',
      rateLimitScope: observed12h!.quotaScope,
    });
    expect(windows12h).toHaveLength(1);
    expect(windows12h[0].id).toBe('imagegen-premium-0-window-12h-0');
    expect(windows12h[0].labelKey).not.toBe('codex_quota.image_daily_window');

    // Non-image 24h daily window must NOT use image_daily_window.
    const main24hSnap: UsageHeaderSnapshot = {
      event_hash: 'evt-main-24h',
      timestamp_ms: nowMs,
      model: 'gpt-5.4',
      response_metadata: {
        quota: {
          plan_type: 'team',
          active_limit: 'premium',
          primary: {
            used_percent: 30,
            reset_at_ms: nowMs + 12 * 3600 * 1000,
            window_minutes: 1440,
          },
        },
      },
    };
    const observedMain24h = buildObservedCodexQuotaFromHeaderSnapshot(main24hSnap);
    const windowsMain24h = buildCodexQuotaWindowInfos(observedMain24h!.payload!, {
      observedAtMs: nowMs,
      source: 'response_header',
      rateLimitScope: observedMain24h!.quotaScope,
    });
    expect(windowsMain24h[0].labelKey).not.toBe('codex_quota.image_daily_window');

    // Conflicting header produces no live CodexQuotaState.
    const conflictSnap: UsageHeaderSnapshot = {
      event_hash: 'evt-conflict',
      timestamp_ms: nowMs,
      model: 'gpt-5.4',
      response_metadata: {
        quota: {
          plan_type: 'team',
          active_limit_conflict: true,
          primary: { used_percent: 100, reset_at_ms: nowMs + 3600 * 1000, window_minutes: 300 },
        },
      },
    };
    expect(
      buildObservedCodexQuotaState(
        { name: 'codex.json', provider: 'codex' } as AuthFileItem,
        conflictSnap,
        mockT,
        nowMs
      )
    ).toBeUndefined();

    // Non-string active_limit and non-boolean active_limit_conflict fail closed as conflict.
    const nonStringObserved = buildObservedCodexQuotaFromHeaderSnapshot({
      event_hash: 'evt-nonstring',
      timestamp_ms: nowMs,
      model: 'gpt-5.4',
      response_metadata: {
        quota: {
          active_limit: 123 as unknown as string,
          primary: { used_percent: 50, reset_at_ms: nowMs + 3600_000, window_minutes: 300 },
        },
      },
    });
    expect(nonStringObserved?.activeLimitConflict).toBe(true);
    expect(nonStringObserved?.quotaScope.modelScope.key).toBe('request_scope_unknown');

    const nullConflictObserved = buildObservedCodexQuotaFromHeaderSnapshot({
      event_hash: 'evt-null-conflict',
      timestamp_ms: nowMs,
      model: 'gpt-5.4',
      response_metadata: {
        quota: {
          active_limit: 'imagegen_premium',
          active_limit_conflict: null as unknown as boolean,
          primary: { used_percent: 50, reset_at_ms: nowMs + 3600_000, window_minutes: 1440 },
        },
      },
    });
    expect(nullConflictObserved?.activeLimitConflict).toBe(true);
    expect(nullConflictObserved?.quotaScope.modelScope.key).toBe('request_scope_unknown');

    // Explicit null active_limit fails closed even with ONLY flat legacy quota fields (no nested payload).
    const flatConflictSnapshot: UsageHeaderSnapshot = {
      event_hash: 'evt-flat-conflict',
      timestamp_ms: nowMs,
      model: 'gpt-5.4',
      header_quota_used_percent: 50,
      header_quota_recover_at_ms: nowMs + 3600_000,
      response_metadata: {
        quota: {
          active_limit: null as unknown as string,
        },
      },
    };
    // Semantic malformed ActiveLimit string (e.g. "premium,imagegen_premium") fails closed as conflict.
    const malformedStringObserved = buildObservedCodexQuotaFromHeaderSnapshot({
      event_hash: 'evt-malformed-str',
      timestamp_ms: nowMs,
      model: 'gpt-5.4',
      response_metadata: {
        quota: {
          active_limit: 'premium,imagegen_premium',
          primary: { used_percent: 45, reset_at_ms: nowMs + 3600_000, window_minutes: 300 },
        },
      },
    });
    expect(malformedStringObserved?.activeLimitConflict).toBe(true);
    expect(malformedStringObserved?.quotaScope.modelScope.key).toBe('request_scope_unknown');

    const flatConflictObserved = buildObservedCodexQuotaFromHeaderSnapshot(flatConflictSnapshot);
    expect(flatConflictObserved?.activeLimitConflict).toBe(true);
    expect(flatConflictObserved?.quotaScope.modelScope.key).toBe('request_scope_unknown');
    expect(
      buildObservedCodexQuotaState(
        { name: 'codex-flat.json', provider: 'codex' } as AuthFileItem,
        flatConflictSnapshot,
        mockT,
        nowMs
      )
    ).toBeUndefined();

    // Secondary-only 24h imagegen window preserves slot index 1 (matches Go backend).
    const secondaryOnlyState = buildObservedCodexQuotaState(
      { name: 'codex-sec.json', provider: 'codex' } as AuthFileItem,
      {
        event_hash: 'evt-sec-only-img',
        timestamp_ms: nowMs,
        model: 'gpt-5.4',
        response_metadata: {
          quota: {
            plan_type: 'team',
            active_limit: 'imagegen_premium',
            secondary: { used_percent: 35, reset_at_ms: nowMs + 24 * 3600_000, window_minutes: 1440 },
          },
        },
      },
      mockT,
      nowMs
    );
    expect(secondaryOnlyState?.windows.map((w) => w.id)).toEqual([
      'imagegen-premium-0-window-1d-1',
    ]);
  });

  it('prevents imagegen_premium 429 from marking credential rate-limited and preserves image window across text refresh', () => {
    const nowMs = 1_750_000_000_000;
    const file = {
      name: 'codex-team.json',
      provider: 'codex',
      status: 'active',
    } as AuthFileItem;

    const image429Snapshot: UsageHeaderSnapshot = {
      event_hash: 'evt-img-429',
      timestamp_ms: nowMs - 5_000,
      model: 'gpt-5.4',
      header_error_kind: 'usage_limit_reached',
      header_quota_used_percent: 100,
      header_quota_recover_at_ms: nowMs + 20 * 3600 * 1000,
      response_metadata: {
        quota: {
          plan_type: 'team',
          active_limit: 'imagegen_premium',
          rate_limit_reached_type: 'primary',
          primary: {
            used_percent: 100,
            reset_at_ms: nowMs + 20 * 3600 * 1000,
            window_minutes: 1440,
          },
        },
      },
    };

    const imgStatus = getAuthFileCodexStatus(file, undefined, undefined, image429Snapshot, nowMs);
    expect(imgStatus.isQuotaLimited).toBe(false);
    expect(imgStatus.isFiveHourLimited).toBe(false);
    expect(imgStatus.isWeeklyLimited).toBe(false);

    const text429Snapshot: UsageHeaderSnapshot = {
      ...image429Snapshot,
      event_hash: 'evt-text-429',
      response_metadata: {
        quota: {
          plan_type: 'team',
          active_limit: 'premium',
          rate_limit_reached_type: 'primary',
          primary: {
            used_percent: 100,
            reset_at_ms: nowMs + 3 * 3600 * 1000,
            window_minutes: 300,
          },
        },
      },
    };
    const textStatus = getAuthFileCodexStatus(file, undefined, undefined, text429Snapshot, nowMs);
    expect(textStatus.isQuotaLimited).toBe(true);
    expect(textStatus.isFiveHourLimited).toBe(true);

    // Reconcile: text api_query (t1) + newer image 100% header (t2) + even newer complete text api_query (t3).
    const textQuotaT1: CodexQuotaState = {
      status: 'success',
      fetchedAtMs: nowMs - 20_000,
      quotaInventoryObserved: true,
      planType: 'team',
      windows: [
        {
          id: 'five-hour',
          label: '5h',
          usedPercent: 20,
          resetLabel: 'in 3h',
          resetAtMs: nowMs + 3 * 3600 * 1000,
          limitWindowSeconds: 18_000,
          modelScope: { kind: 'family', key: CODEX_MAIN_QUOTA_SCOPE_KEY, complete: true },
        },
        {
          id: 'weekly',
          label: '7d',
          usedPercent: 35,
          resetLabel: 'in 5d',
          resetAtMs: nowMs + 5 * 86_400 * 1000,
          limitWindowSeconds: 604_800,
          modelScope: { kind: 'family', key: CODEX_MAIN_QUOTA_SCOPE_KEY, complete: true },
        },
      ],
    };
    const imgHeaderT2: CodexQuotaState = {
      status: 'success',
      observedAtMs: nowMs - 10_000,
      fetchedAtMs: nowMs - 10_000,
      quotaInventoryObserved: false,
      activeLimit: CODEX_IMAGE_QUOTA_SCOPE_KEY,
      observedModelScope: { kind: 'family', key: CODEX_IMAGE_QUOTA_SCOPE_KEY, complete: true },
      rateLimitReachedType: 'primary',
      windows: [
        {
          id: 'imagegen-premium-0-window-1d-0',
          label: '绘图额度（24 小时）',
          usedPercent: 100,
          resetLabel: 'in 20h',
          resetAtMs: nowMs + 20 * 3600 * 1000,
          limitWindowSeconds: 86_400,
          modelScope: { kind: 'family', key: CODEX_IMAGE_QUOTA_SCOPE_KEY, complete: true },
        },
      ],
    };

    const mergedAfterImg = reconcileCodexQuotaEvidence({
      providerQuota: textQuotaT1,
      headerQuota: imgHeaderT2,
    });
    expect(mergedAfterImg?.windows.map((w) => w.id)).toEqual([
      'five-hour',
      'weekly',
      'imagegen-premium-0-window-1d-0',
    ]);
    // Image pool at 100% must NOT make whole text credential unhealthy.
    expect(isKnownHealthyCodexQuota(mergedAfterImg)).toBe(true);

    // Complete text api_query refresh at t3 > t2 must preserve still-fresh image window!
    const textQuotaT3: CodexQuotaState = {
      ...textQuotaT1,
      fetchedAtMs: nowMs,
      observedAtMs: nowMs,
      windows: [
        { ...textQuotaT1.windows[0], usedPercent: 25 },
        { ...textQuotaT1.windows[1], usedPercent: 38 },
      ],
    };
    const mergedAfterTextRefresh = reconcileCodexQuotaEvidence({
      providerQuota: textQuotaT3,
      headerQuota: imgHeaderT2,
    });
    expect(mergedAfterTextRefresh?.windows.map((w) => w.id)).toEqual([
      'five-hour',
      'weekly',
      'imagegen-premium-0-window-1d-0',
    ]);
    expect(mergedAfterTextRefresh?.windows.find((w) => w.id === 'five-hour')?.usedPercent).toBe(25);

    // Per-pool header lookup retains BOTH newer text snapshot AND unexpired older image snapshot.
    const newerTextSnapshot: UsageHeaderSnapshot = {
      ...text429Snapshot,
      event_hash: 'evt-text-ok-t3',
      timestamp_ms: nowMs - 1_000,
      auth_file_snapshot: 'codex-team.json',
      auth_index: 'idx-1',
      header_error_kind: '',
      response_metadata: {
        quota: {
          plan_type: 'team',
          active_limit: 'premium',
          primary: { used_percent: 25, reset_at_ms: nowMs + 3 * 3600 * 1000, window_minutes: 300 },
        },
      },
    };
    const imgWithFile: UsageHeaderSnapshot = {
      ...image429Snapshot,
      auth_file_snapshot: 'codex-team.json',
      auth_index: 'idx-1',
    };
    const lookup = buildUsageHeaderSnapshotLookup([imgWithFile, newerTextSnapshot]);
    expect(getHighConfidenceUsageHeaderSnapshotForAuthFile(lookup, file)?.event_hash).toBe(
      'evt-text-ok-t3'
    );
    expect(
      getHighConfidenceCodexImageHeaderSnapshotForAuthFile(lookup, file)?.event_hash
    ).toBe('evt-img-429');

    // Freshness gate preserves unexpired image header even when complete text refresh is newer.
    const freshSources = getFreshAuthFileCodexStatusSources(
      file,
      textQuotaT3,
      undefined,
      imgWithFile,
      undefined,
      nowMs
    );
    expect(freshSources.headerSnapshot?.event_hash).toBe('evt-img-429');

    // End-to-end Accounts health evidence: image-only 429 must NOT trigger global quota limit,
    // and image-only 200 success must NOT clear an active text-pool 429.
    const selectionKey = getAuthFileSelectionKey(file);
    const imgOnlyQuotaSummary = resolveAccountQuota(
      file,
      {
        codexQuota: {},
        antigravityQuota: {},
        claudeQuota: {},
        kimiQuota: {},
        xaiQuota: {},
      },
      {
        codexQuotaBySelectionKey: new Map([[selectionKey, imgHeaderT2!]]),
        codexHeaderSnapshotBySelectionKey: new Map([[selectionKey, imgWithFile]]),
      }
    );
    expect(imgOnlyQuotaSummary.observedErrorKind).toBeUndefined();
    const imgOnlyRow = {
      key: file.name,
      provider: 'codex',
      raw: file,
      quota: imgOnlyQuotaSummary,
      authenticationAtMs: 0,
      quotaRefreshAtMs: 0,
      statusMessage: '',
      statusCode: null,
      disabled: false,
      unavailable: false,
      quotaWindows: [],
      standardQuotaWindows: [],
    } as unknown as AccountRow;
    expect(
      hasAccountQuotaLimitEvidence(imgOnlyRow, {
        latestRequest: {
          timestamp_ms: nowMs - 5_000,
          failed: true,
          fail_status_code: 429,
          header_error_kind: 'usage_limit_reached',
          quota_pool: 'imagegen_premium',
        },
      })
    ).toBe(false);
    expect(
      classifyAccountRequestEvidence({
        timestamp_ms: nowMs - 5_000,
        failed: true,
        fail_status_code: 429,
        quota_pool: 'imagegen_premium',
      })
    ).toBe('neutral');
    const textQuotaEvidenceStillActive = resolveAccountRequestQuotaEvidence({
      recentRequests: [
        {
          timestamp_ms: nowMs - 1_000,
          failed: false,
          quota_pool: 'imagegen_premium',
        },
        {
          timestamp_ms: nowMs - 4_000,
          failed: true,
          fail_status_code: 429,
          quota_pool: 'premium',
        },
      ],
    });
    expect(textQuotaEvidenceStillActive?.request.timestamp_ms).toBe(nowMs - 4_000);

    // 4) Text 429 (t1) -> Text 200 (t2) -> Image 200 (t3) MUST recover via t2,
    //    whereas Text 429 (t1) -> Image 200 (t3) alone MUST remain limited!
    const persistedText429Row = {
      ...imgOnlyRow,
      raw: {
        ...file,
        status_message: 'usage_limit_reached',
        updated_at: new Date(nowMs - 6_000).toISOString(),
      },
      statusMessage: 'usage_limit_reached',
      updatedAtMs: nowMs - 6_000,
      quota: { ...imgOnlyQuotaSummary, observedAtMs: nowMs - 6_000 },
    } as unknown as AccountRow;
    expect(
      hasAccountQuotaLimitEvidence(persistedText429Row, {
        recentRequests: [
          { timestamp_ms: nowMs - 1_000, failed: false, quota_pool: 'imagegen_premium' },
        ],
      })
    ).toBe(true);
    expect(
      hasAccountQuotaLimitEvidence(persistedText429Row, {
        recentRequests: [
          { timestamp_ms: nowMs - 1_000, failed: false, quota_pool: 'imagegen_premium' },
          { timestamp_ms: nowMs - 3_000, failed: false, quota_pool: 'premium' },
          {
            timestamp_ms: nowMs - 5_000,
            failed: true,
            fail_status_code: 429,
            quota_pool: 'premium',
          },
        ],
      })
    ).toBe(false);

    // 5) Provider-query 429 on text pool followed by a healthy image header MUST keep errorStatus=429
    //    while still merging the image window!
    const textProvider429: CodexQuotaState = {
      status: 'error',
      error: 'usage_limit_reached',
      errorStatus: 429,
      failedAtMs: nowMs - 5_000,
      windows: [],
    };
    const healthyImageHeader = buildObservedCodexQuotaState(
      file,
      {
        event_hash: 'evt-img-healthy-t2',
        timestamp_ms: nowMs - 1_000,
        model: 'gpt-5.4',
        response_metadata: {
          quota: {
            plan_type: 'team',
            active_limit: 'imagegen_premium',
            primary: { used_percent: 40, reset_at_ms: nowMs + 20 * 3600_000, window_minutes: 1440 },
          },
        },
      },
      mockT,
      nowMs
    );
    const reconciledAfterProvider429 = reconcileCodexQuotaEvidence({
      providerQuota: textProvider429,
      headerQuota: healthyImageHeader,
    });
    expect(reconciledAfterProvider429?.status).toBe('error');
    expect(reconciledAfterProvider429?.errorStatus).toBe(429);
    expect(reconciledAfterProvider429?.windows.map((w) => w.id)).toEqual([
      'imagegen-premium-0-window-1d-0',
    ]);
    // End-to-end AccountRow health check: retained provider 429 MUST stay limited when only a newer
    // image 200 exists, and MUST recover once a newer non-image (premium) 200 arrives.
    const provider429Summary = resolveAccountQuota(
      file,
      {
        codexQuota: {},
        antigravityQuota: {},
        claudeQuota: {},
        kimiQuota: {},
        xaiQuota: {},
      },
      {
        codexQuotaBySelectionKey: reconciledAfterProvider429
          ? new Map([[getAuthFileSelectionKey(file), reconciledAfterProvider429]])
          : undefined,
      }
    );
    const provider429Row = {
      ...imgOnlyRow,
      quota: provider429Summary,
      quotaRefreshAtMs: nowMs - 5_000,
    } as unknown as AccountRow;
    expect(
      hasAccountQuotaLimitEvidence(provider429Row, {
        latestRequest: {
          timestamp_ms: nowMs - 1_000,
          failed: false,
          quota_pool: 'imagegen_premium',
        },
      })
    ).toBe(true);
    expect(
      hasAccountQuotaLimitEvidence(provider429Row, {
        recentRequests: [
          { timestamp_ms: nowMs - 1_000, failed: false, quota_pool: 'imagegen_premium' },
          { timestamp_ms: nowMs - 2_000, failed: false, quota_pool: 'premium' },
        ],
      })
    ).toBe(false);
  });

  it('orders Codex main text windows ahead of image quota on cards/table and renders accurate headings', () => {
    const main5h = makeDisplayWindow({
      key: 'five-hour',
      kind: 'five_hour',
      limitWindowSeconds: 18_000,
    });
    const main7d = makeDisplayWindow({
      key: 'weekly',
      kind: 'weekly',
      limitWindowSeconds: 604_800,
      label: '周限额',
    });
    const image24h = makeDisplayWindow({
      key: 'imagegen-premium-0-window-1d-0',
      kind: 'daily',
      limitWindowSeconds: 86_400,
      label: '绘图额度（24 小时）',
      modelScope: { kind: 'family', key: CODEX_IMAGE_QUOTA_SCOPE_KEY, complete: true },
    });
    const spark5h = makeDisplayWindow({
      key: 'spark-five-hour-0',
      kind: 'five_hour',
      limitWindowSeconds: 18_000,
      label: 'Spark 5h',
      modelScope: { kind: 'models', models: [CODEX_SPARK_MODEL_ID], complete: true },
    });
    const genericDaily = makeDisplayWindow({
      key: 'window-1d-0',
      kind: 'daily',
      limitWindowSeconds: 86_400,
      label: '每日额度',
      modelScope: { kind: 'family', key: CODEX_MAIN_QUOTA_SCOPE_KEY, complete: true },
    });

    expect(isCodexImageQuotaWindow(image24h)).toBe(true);
    expect(isCodexImageQuotaWindow(genericDaily)).toBe(false);

    // Combined text + image + spark: 5h and 7d ALWAYS stay ahead of 24h image; Spark stays out of main list.
    const combinedWindows = [image24h, main7d, spark5h, main5h, genericDaily];
    const codexRow = makeCodexRow();
    expect(
      selectAccountQuotaMainListWindows(codexRow, combinedWindows, 3).map((w) => w.key)
    ).toEqual(['five-hour', 'weekly', 'imagegen-premium-0-window-1d-0']);
    // Even with a 2-slot cap, image quota NEVER crowds out weekly!
    expect(
      selectAccountQuotaMainListWindows(codexRow, combinedWindows, 2).map((w) => w.key)
    ).toEqual(['five-hour', 'weekly']);

    // Pure image account displays image quota directly on cards and table.
    expect(
      selectAccountQuotaMainListWindows(codexRow, [image24h], 2).map((w) => w.key)
    ).toEqual(['imagegen-premium-0-window-1d-0']);

    // Readable labels & detail headings distinguish 24h image quota from non-image daily and future 12h image quota.
    expect(getQuotaWindowReadableLabel(image24h, mockT)).toBe('绘图额度（24 小时）');
    expect(getQuotaWindowReadableLabel(genericDaily, mockT)).toBe('24h');
    const image12h = makeDisplayWindow({
      key: 'imagegen-premium-0-window-12h-0',
      kind: 'unknown',
      limitWindowSeconds: 43_200,
      label: 'imagegen_premium 12h 限额',
      modelScope: { kind: 'family', key: CODEX_IMAGE_QUOTA_SCOPE_KEY, complete: true },
    });
    expect(getQuotaWindowReadableLabel(image12h, mockT)).toBe('imagegen_premium 12h 限额');
    const image23h59mEmptyLabel = makeDisplayWindow({
      key: 'imagegen-premium-0-window-23h59m-0',
      kind: 'daily',
      limitWindowSeconds: 86_340,
      label: '',
      modelScope: { kind: 'family', key: CODEX_IMAGE_QUOTA_SCOPE_KEY, complete: true },
    });
    expect(getQuotaWindowReadableLabel(image23h59mEmptyLabel, mockT)).toBe('23h 59m');
    const image24h1sEmptyLabel = makeDisplayWindow({
      key: 'imagegen-premium-0-window-24h1s-0',
      kind: 'daily',
      limitWindowSeconds: 86_401,
      label: '',
      modelScope: { kind: 'family', key: CODEX_IMAGE_QUOTA_SCOPE_KEY, complete: true },
    });
    expect(getQuotaWindowReadableLabel(image24h1sEmptyLabel, mockT)).toBe('24h 1s');
    const imageUnknownDuration = makeDisplayWindow({
      key: 'imagegen-premium-0-window-1d-0',
      kind: 'daily',
      limitWindowSeconds: null,
      label: 'imagegen_premium',
      modelScope: { kind: 'family', key: CODEX_IMAGE_QUOTA_SCOPE_KEY, complete: true },
    });
    expect(getQuotaWindowReadableLabel(imageUnknownDuration, mockT)).not.toBe(
      '绘图额度（24 小时）'
    );
    expect(
      getQuotaWindowHeading(imageUnknownDuration as unknown as AccountDetailQuotaWindow, mockT)
        .title
    ).not.toBe('绘图额度（24 小时）');

    expect(
      getQuotaWindowHeading(image24h as unknown as AccountDetailQuotaWindow, mockT)
    ).toEqual({ title: '绘图额度（24 小时）', group: '' });
    expect(
      getQuotaWindowHeading(genericDaily as unknown as AccountDetailQuotaWindow, mockT).title
    ).not.toBe('绘图额度（24 小时）');
  });

  it('provides localized codex_quota.image_daily_window across all four supported locales', () => {
    expect(enLocale.codex_quota.image_daily_window).toBe('Image generation quota (24h)');
    expect(ruLocale.codex_quota.image_daily_window).toBe('Лимит генерации изображений (24 ч)');
    expect(zhCNLocale.codex_quota.image_daily_window).toBe('绘图额度（24 小时）');
    expect(zhTWLocale.codex_quota.image_daily_window).toBe('繪圖額度（24 小時）');
  });
});
