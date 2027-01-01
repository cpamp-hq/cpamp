import { describe, expect, it } from 'vitest';
import { resolveQuotaHistoryTargetForCubeRow } from './quotaHistoryTarget';

describe('resolveQuotaHistoryTargetForCubeRow', () => {
  it('requires concrete credential identity and provider', () => {
    const unknownRow = {
      id: 'credential:unknown',
      dimension: 'credential' as const,
      rawKey: 'unknown',
      label: 'Unknown',
      provider: 'codex',
      authFile: 'a.json',
    } as Parameters<typeof resolveQuotaHistoryTargetForCubeRow>[0];
    expect(resolveQuotaHistoryTargetForCubeRow(unknownRow)).toBeNull();

    const missingProviderRow = {
      id: 'credential:a',
      dimension: 'credential' as const,
      rawKey: 'a.json',
      label: 'a@example.com',
      authFile: 'a.json',
    } as Parameters<typeof resolveQuotaHistoryTargetForCubeRow>[0];
    expect(resolveQuotaHistoryTargetForCubeRow(missingProviderRow)).toBeNull();

    const validRow = {
      id: 'credential:a',
      dimension: 'credential' as const,
      rawKey: 'a.json',
      label: 'a@example.com',
      provider: 'codex',
      authFile: 'a.json',
      authIndex: 'idx-1',
      account: 'a@example.com',
    } as Parameters<typeof resolveQuotaHistoryTargetForCubeRow>[0];
    const resolved = resolveQuotaHistoryTargetForCubeRow(validRow);
    expect(resolved?.provider).toBe('codex');
    expect(resolved?.account.auth_file_snapshot).toBe('a.json');
    expect(resolved?.account.auth_provider_snapshot).toBe('codex');
  });
});
