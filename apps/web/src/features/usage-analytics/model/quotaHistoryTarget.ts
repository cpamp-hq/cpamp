import type { MonitoringQuotaHistoryAccountTarget } from '@/services/api/usageService';
import {
  hasQuotaHistoryCredentialIdentity,
  type QuotaHistoryTargetContext,
} from '@/features/quota-history';
import { resolveCredentialDrillFilters } from './drilldown';
import type { CubeEntityRow } from './cubePivot';
import type { UsageCredentialDisplayContext } from './types';

/**
 * Unified resolver for usage-analytics credential entries (Efficiency table & EntityDetailDrawer).
 * Returns null whenever the credential cannot satisfy backend identity requirements so all
 * analytics entry points share the exact same eligibility and payload construction.
 */
export function resolveQuotaHistoryTargetForCubeRow(
  row: CubeEntityRow | null | undefined,
  credentialDisplayContext?: UsageCredentialDisplayContext
): QuotaHistoryTargetContext | null {
  if (!row || row.dimension !== 'credential' || row.id === 'credential:unknown') {
    return null;
  }
  const resolved = resolveCredentialDrillFilters(row.rawKey, credentialDisplayContext);
  const authFile = (row.authFile || resolved.authFile || '').trim() || undefined;
  const authIndex = (row.authIndex || resolved.authIndex || '').trim() || undefined;
  const provider = (row.provider || resolved.provider || '').trim() || undefined;
  const accountSnapshot = (row.account || resolved.account || '').trim() || undefined;
  const account: MonitoringQuotaHistoryAccountTarget = {
    auth_file_snapshot: authFile,
    auth_index: authIndex,
    auth_provider_snapshot: provider,
    account_snapshot: accountSnapshot,
    source: authFile,
  };
  if (!hasQuotaHistoryCredentialIdentity(account, provider)) {
    return null;
  }
  return {
    title: row.label,
    subtitle: [provider, authFile].filter(Boolean).join(' · ') || undefined,
    provider,
    account,
  };
}
