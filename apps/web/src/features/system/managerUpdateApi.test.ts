import axios, { type AxiosResponse } from 'axios';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import {
  activateManagerSlot,
  buildOfflineSlotDownloadGuidance,
  CPAMP_RELEASES_URL,
  deleteManagerStagedSlot,
  fetchManagerUpdateStatus,
  findMatchedSlotAsset,
  normalizeHostPlatform,
  prepareManagerSlot,
  rollbackManagerSlot,
  uploadManagerSlot,
  type ReleaseInfo,
  type SlotAsset,
} from './managerUpdateApi';
import { EDGE_AUTH_SAME_ORIGIN_COOKIES_META_NAME } from '@/utils/edgeAuthCookies';

const response = (data: unknown, status = 200) => ({ data, status }) as AxiosResponse;

const statusDoc = {
  schema_version: 2,
  current_version: '2.0.0',
  deployment_variant: 'docker-full',
  can_apply_update: true,
  can_stage: true,
  can_activate: true,
  can_rollback: false,
  slots: [],
};

function stubBrowser(origin: string, metaContent: string | null) {
  vi.stubGlobal('window', { location: new URL(origin) });
  vi.stubGlobal('document', {
    querySelector: (selector: string) =>
      selector === `meta[name="${EDGE_AUTH_SAME_ORIGIN_COOKIES_META_NAME}"]` &&
      metaContent !== null
        ? { getAttribute: (name: string) => (name === 'content' ? metaContent : null) }
        : null,
  });
}

describe('managerUpdateApi edge-auth cookie opt-in', () => {
  const requestSpy = vi.spyOn(axios, 'request');

  beforeEach(() => {
    requestSpy.mockReset();
    stubBrowser('https://manager.test', null);
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    vi.unstubAllEnvs();
  });

  it('keeps withCredentials omitted when opt-in is off and preserves Bearer headers', async () => {
    requestSpy.mockResolvedValue(response(statusDoc));
    await fetchManagerUpdateStatus('https://manager.test/console/api/v2/cpamp', 'admin-secret');

    expect(requestSpy).toHaveBeenCalledOnce();
    expect(requestSpy.mock.calls[0]?.[0]).toMatchObject({
      url: 'https://manager.test/console/api/v2/cpamp/usage-service/updates',
      headers: { Authorization: 'Bearer admin-secret' },
    });
    expect(requestSpy.mock.calls[0]?.[0]).not.toHaveProperty('withCredentials');
  });

  it('attaches withCredentials only for exact same-origin targets when opt-in is enabled across all slot endpoints', async () => {
    stubBrowser('https://manager.test', 'true');

    requestSpy.mockResolvedValueOnce(response(statusDoc));
    await fetchManagerUpdateStatus('/console/api/v2/cpamp', 'admin-secret');
    expect(requestSpy.mock.calls[0]?.[0]).toMatchObject({
      withCredentials: true,
      headers: { Authorization: 'Bearer admin-secret' },
    });

    requestSpy.mockResolvedValueOnce(response(statusDoc));
    await prepareManagerSlot('/console/api/v2/cpamp', 'admin-secret', {
      version: '2.1.0',
      source: 'github',
    });
    expect(requestSpy.mock.calls[1]?.[0]).toMatchObject({ withCredentials: true });

    requestSpy.mockResolvedValueOnce(response(statusDoc));
    await uploadManagerSlot(
      '/console/api/v2/cpamp',
      'admin-secret',
      '2.1.0',
      new Blob(['tar.gz'])
    );
    expect(requestSpy.mock.calls[2]?.[0]).toMatchObject({ withCredentials: true });

    requestSpy.mockResolvedValueOnce(
      response({ accepted: true, target_version: '2.1.0', attempt_id: 'attempt-1' }, 202)
    );
    await activateManagerSlot('/console/api/v2/cpamp', 'admin-secret', '2.1.0', 'attempt-1');
    expect(requestSpy.mock.calls[3]?.[0]).toMatchObject({ withCredentials: true });

    requestSpy.mockResolvedValueOnce(
      response({ accepted: true, target_version: '2.0.0', attempt_id: 'attempt-2' }, 202)
    );
    await rollbackManagerSlot('/console/api/v2/cpamp', 'admin-secret', 'slot-a', 'attempt-2');
    expect(requestSpy.mock.calls[4]?.[0]).toMatchObject({ withCredentials: true });

    requestSpy.mockResolvedValueOnce(response(statusDoc));
    await deleteManagerStagedSlot('/console/api/v2/cpamp', 'admin-secret', '2.1.0');
    expect(requestSpy.mock.calls[5]?.[0]).toMatchObject({ withCredentials: true });

    requestSpy.mockResolvedValueOnce(response(statusDoc));
    await fetchManagerUpdateStatus('https://other-host.test/console/api/v2/cpamp', 'admin-secret');
    expect(requestSpy.mock.calls[6]?.[0]).not.toHaveProperty('withCredentials');
  });
});

const makeReleaseInfo = (version: string, slotAssets: SlotAsset[]): ReleaseInfo => ({
  schema_version: 2,
  release: { version, stage: 'beta', source_commit: 'a'.repeat(40) },
  content: { summary: { en: 'Summary' }, notes: {} },
  update: {
    breaking: false,
    migration_required: false,
    minimum_direct_upgrade_version: null,
    upgrade_guide_url: '',
  },
  distribution: {
    docker: { version_tag: version.replace(/^v/, ''), images: [] },
    native: { assets: [] },
    slot: { assets: slotAssets },
  },
  compatibility: { minimum_cpa_version: null },
});

describe('buildOfflineSlotDownloadGuidance', () => {
  const amd64Asset: SlotAsset = {
    name: 'cpamp-slot_v2.0.0-beta.3_linux_amd64.tar.gz',
    platform: 'linux/amd64',
    sha256: 'sha256:' + 'a'.repeat(64),
    size: 12 * 1024 * 1024,
    min_base_epoch: 1,
    schema_generation: 1,
  };
  const arm64Asset: SlotAsset = {
    name: 'cpamp-slot_v2.0.0-beta.3_linux_arm64.tar.gz',
    platform: 'linux/arm64',
    sha256: 'sha256:' + 'b'.repeat(64),
    size: 11 * 1024 * 1024,
    min_base_epoch: 1,
    schema_generation: 1,
  };

  it('builds GitHub direct and default mirror download URLs for matched linux/amd64 asset', () => {
    const info = makeReleaseInfo('v2.0.0-beta.3', [amd64Asset, arm64Asset]);
    const guidance = buildOfflineSlotDownloadGuidance({
      info,
      matchedSlotAsset: amd64Asset,
      hostPlatform: 'linux/amd64',
    });

    expect(guidance).toEqual({
      releasesUrl: CPAMP_RELEASES_URL,
      matchedFilename: 'cpamp-slot_v2.0.0-beta.3_linux_amd64.tar.gz',
      matchedPlatform: 'linux/amd64',
      matchedSize: 12 * 1024 * 1024,
      directDownloadUrl:
        'https://github.com/cpamp-hq/cpamp/releases/download/v2.0.0-beta.3/cpamp-slot_v2.0.0-beta.3_linux_amd64.tar.gz',
      mirrorDownloadUrl:
        'https://ghfast.top/https://github.com/cpamp-hq/cpamp/releases/download/v2.0.0-beta.3/cpamp-slot_v2.0.0-beta.3_linux_amd64.tar.gz',
      mirrorHost: 'ghfast.top',
      activeMirrorPrefix: 'https://ghfast.top/',
      customPrefixInvalid: false,
      expectedPattern: 'cpamp-slot_<version>_linux_amd64.tar.gz',
    });
  });

  it('prefers valid custom selectedCdnPrefix over presets for matched linux/arm64 asset', () => {
    const info = makeReleaseInfo('v2.0.0-beta.3', [amd64Asset, arm64Asset]);
    const guidance = buildOfflineSlotDownloadGuidance({
      info,
      matchedSlotAsset: arm64Asset,
      hostPlatform: 'linux/arm64',
      cdnPresets: ['https://gh-proxy.com/'],
      selectedCdnPrefix: '  https://mirror.example.com/gh///  ',
    });

    expect(guidance.matchedFilename).toBe('cpamp-slot_v2.0.0-beta.3_linux_arm64.tar.gz');
    expect(guidance.matchedPlatform).toBe('linux/arm64');
    expect(guidance.matchedSize).toBe(11 * 1024 * 1024);
    expect(guidance.directDownloadUrl).toBe(
      'https://github.com/cpamp-hq/cpamp/releases/download/v2.0.0-beta.3/cpamp-slot_v2.0.0-beta.3_linux_arm64.tar.gz'
    );
    expect(guidance.mirrorDownloadUrl).toBe(
      'https://mirror.example.com/gh/https://github.com/cpamp-hq/cpamp/releases/download/v2.0.0-beta.3/cpamp-slot_v2.0.0-beta.3_linux_arm64.tar.gz'
    );
    expect(guidance.mirrorHost).toBe('mirror.example.com');
    expect(guidance.activeMirrorPrefix).toBe('https://mirror.example.com/gh/');
    expect(guidance.customPrefixInvalid).toBe(false);
    expect(guidance.expectedPattern).toBe('cpamp-slot_<version>_linux_arm64.tar.gz');
  });

  it('fails closed on invalid non-empty selectedCdnPrefix and falls back to first valid preset only when empty', () => {
    const info = makeReleaseInfo('v2.0.0-beta.3', [amd64Asset]);
    const invalidCustomGuidance = buildOfflineSlotDownloadGuidance({
      info,
      matchedSlotAsset: amd64Asset,
      hostPlatform: 'linux/amd64',
      cdnPresets: ['http://insecure.example/', 'https://cdn.example.org/'],
      selectedCdnPrefix: 'https://127.0.0.1/',
    });
    expect(invalidCustomGuidance.directDownloadUrl).not.toBe('');
    expect(invalidCustomGuidance.mirrorDownloadUrl).toBe('');
    expect(invalidCustomGuidance.mirrorHost).toBe('');
    expect(invalidCustomGuidance.activeMirrorPrefix).toBe('');
    expect(invalidCustomGuidance.customPrefixInvalid).toBe(true);

    const presetFallbackGuidance = buildOfflineSlotDownloadGuidance({
      info,
      matchedSlotAsset: amd64Asset,
      hostPlatform: 'linux/amd64',
      cdnPresets: ['http://insecure.example/', 'https://cdn.example.org/'],
      selectedCdnPrefix: '   ',
    });
    expect(presetFallbackGuidance.mirrorDownloadUrl).toBe(
      'https://cdn.example.org/https://github.com/cpamp-hq/cpamp/releases/download/v2.0.0-beta.3/cpamp-slot_v2.0.0-beta.3_linux_amd64.tar.gz'
    );
    expect(presetFallbackGuidance.mirrorHost).toBe('cdn.example.org');
    expect(presetFallbackGuidance.activeMirrorPrefix).toBe('https://cdn.example.org/');
    expect(presetFallbackGuidance.customPrefixInvalid).toBe(false);

    const noMirrorGuidance = buildOfflineSlotDownloadGuidance({
      info,
      matchedSlotAsset: amd64Asset,
      hostPlatform: 'linux/amd64',
      cdnPresets: ['http://insecure.example/', 'https://192.168.1.10/'],
      selectedCdnPrefix: '',
    });
    expect(noMirrorGuidance.directDownloadUrl).not.toBe('');
    expect(noMirrorGuidance.mirrorDownloadUrl).toBe('');
    expect(noMirrorGuidance.mirrorHost).toBe('');
    expect(noMirrorGuidance.activeMirrorPrefix).toBe('');
    expect(noMirrorGuidance.customPrefixInvalid).toBe(false);
  });

  it('rejects invalid release version or asset name that fails URL safety checks', () => {
    const unsafeAsset: SlotAsset = {
      ...amd64Asset,
      name: '../escape.tar.gz',
    };
    const unsafeInfo = makeReleaseInfo('v2.0.0-beta.3', [unsafeAsset]);
    const fromUnsafeName = buildOfflineSlotDownloadGuidance({
      info: unsafeInfo,
      matchedSlotAsset: unsafeAsset,
      hostPlatform: 'linux/amd64',
    });
    expect(fromUnsafeName.directDownloadUrl).toBe('');
    expect(fromUnsafeName.mirrorDownloadUrl).toBe('');

    const dotDotInfo = makeReleaseInfo('..', [amd64Asset]);
    const fromDotDotVersion = buildOfflineSlotDownloadGuidance({
      info: dotDotInfo,
      matchedSlotAsset: amd64Asset,
      hostPlatform: 'linux/amd64',
    });
    expect(fromDotDotVersion.directDownloadUrl).toBe('');
    expect(fromDotDotVersion.mirrorDownloadUrl).toBe('');
  });

  it('returns air-gapped fallback pattern and releases URL when info is null', () => {
    const arm64Fallback = buildOfflineSlotDownloadGuidance({
      info: null,
      matchedSlotAsset: null,
      hostPlatform: 'linux/arm64',
    });
    expect(arm64Fallback).toEqual({
      releasesUrl: CPAMP_RELEASES_URL,
      matchedFilename: '',
      matchedPlatform: 'linux/arm64',
      matchedSize: 0,
      directDownloadUrl: '',
      mirrorDownloadUrl: '',
      mirrorHost: '',
      activeMirrorPrefix: '',
      customPrefixInvalid: false,
      expectedPattern: 'cpamp-slot_<version>_linux_arm64.tar.gz',
    });

    const unknownHostFallback = buildOfflineSlotDownloadGuidance({
      info: null,
      hostPlatform: undefined,
    });
    expect(unknownHostFallback.matchedPlatform).toBe('');
    expect(unknownHostFallback.expectedPattern).toBe('cpamp-slot_<version>_linux_<arch>.tar.gz');
    expect(unknownHostFallback.releasesUrl).toBe(CPAMP_RELEASES_URL);
  });

  it('normalizes all 6 platforms and never falls back to a Linux slot asset on macOS/Windows', () => {
    expect(normalizeHostPlatform('linux/amd64')).toBe('linux/amd64');
    expect(normalizeHostPlatform('linux/x86_64')).toBe('linux/amd64');
    expect(normalizeHostPlatform('linux/x64')).toBe('linux/amd64');
    expect(normalizeHostPlatform('linux/arm64')).toBe('linux/arm64');
    expect(normalizeHostPlatform('linux/aarch64')).toBe('linux/arm64');
    expect(normalizeHostPlatform('darwin/amd64')).toBe('darwin/amd64');
    expect(normalizeHostPlatform('darwin/x86_64')).toBe('darwin/amd64');
    expect(normalizeHostPlatform('darwin/x64')).toBe('darwin/amd64');
    expect(normalizeHostPlatform('darwin/arm64')).toBe('darwin/arm64');
    expect(normalizeHostPlatform('darwin/aarch64')).toBe('darwin/arm64');
    expect(normalizeHostPlatform('windows/amd64')).toBe('windows/amd64');
    expect(normalizeHostPlatform('windows/x86_64')).toBe('windows/amd64');
    expect(normalizeHostPlatform('windows/x64')).toBe('windows/amd64');
    expect(normalizeHostPlatform('windows/arm64')).toBe('windows/arm64');
    expect(normalizeHostPlatform('windows/aarch64')).toBe('windows/arm64');

    const linuxAssets = [amd64Asset, arm64Asset];
    const releaseInfo = makeReleaseInfo('v2.0.0-beta.3', linuxAssets);
    for (const nonLinuxPlatform of [
      'windows/amd64',
      'windows/arm64',
      'darwin/arm64',
      'darwin/amd64',
    ]) {
      expect(findMatchedSlotAsset(linuxAssets, nonLinuxPlatform)).toBeUndefined();
      const guidance = buildOfflineSlotDownloadGuidance({
        info: releaseInfo,
        hostPlatform: nonLinuxPlatform,
      });
      expect(guidance.matchedPlatform).toBe(nonLinuxPlatform);
      expect(guidance.matchedFilename).toBe('');
      expect(guidance.directDownloadUrl).toBe('');
      expect(guidance.mirrorDownloadUrl).toBe('');
      expect(guidance.expectedPattern).toBe('');
    }
  });
});
