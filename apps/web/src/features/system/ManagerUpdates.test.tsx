import { act, create, type ReactTestRenderer } from 'react-test-renderer';
import { useLayoutEffect } from 'react';
import { MemoryRouter, useNavigate, type NavigateFunction } from 'react-router-dom';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { ManagerUpdates, useManagerUpdates } from './ManagerUpdates';
import type { ReleaseInfo, UpdateStatus, V2ReleaseBrief } from './managerUpdateApi';

const mocks = vi.hoisted(() => ({ request: vi.fn(), available: true }));
vi.mock('@/stores', () => ({
  useAuthStore: (select: (s: unknown) => unknown) =>
    select({ isAuthenticated: true, managementKey: 'test' }),
}));
vi.mock('@/hooks/usePanelFeatureAvailability', () => ({
  usePanelFeatureAvailability: () => ({
    managerServiceAvailable: mocks.available,
    managerServiceBase: 'http://manager.test',
  }),
}));
vi.mock('@/features/demo/demoMode', () => ({ isDemoMode: () => false }));
vi.mock('./managerUpdateApi', () => ({ managerUpdateRequest: mocks.request }));
vi.mock('react-i18next', () => ({
  useTranslation: () => ({ t: (key: string) => key, i18n: { language: 'en' } }),
}));
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
let renderer: ReactTestRenderer | undefined;
let controls: ReturnType<typeof useManagerUpdates>;
let navigate: NavigateFunction;
function Consumer() {
  const value = useManagerUpdates();
  const go = useNavigate();
  useLayoutEffect(() => {
    controls = value;
    navigate = go;
  }, [value, go]);
  return null;
}
const info = (tag: string) =>
  ({
    schema_version: 1,
    release: { version: tag, stage: 'stable', source_commit: 'a'.repeat(40) },
    content: { summary: { en: tag, zh: tag }, notes: {} },
    update: {
      breaking: false,
      migration_required: false,
      minimum_direct_upgrade_version: null,
      upgrade_guide_url: 'https://github.com/seakee/CPA-Manager-Plus/releases/tag/' + tag,
    },
    distribution: {
      docker: { image: 'seakee/cpa-manager-plus', version_tag: tag },
      native: { assets: [] },
    },
    compatibility: { minimum_cpa_version: null },
  }) as ReleaseInfo;
let target: ReleaseInfo;
let claimed: Set<string>;
beforeEach(() => {
  mocks.available = true;
  target = info('v2.0.0');
  claimed = new Set();
  vi.stubGlobal('window', { setInterval: vi.fn(() => 1), clearInterval: vi.fn() });
  vi.stubGlobal('document', {
    visibilityState: 'visible',
    addEventListener: vi.fn(),
    removeEventListener: vi.fn(),
  });
  mocks.request.mockImplementation(async (_base, _key, suffix = '') => {
    if (suffix === '/notification') {
      if (claimed.has(target.release.version)) return null;
      claimed.add(target.release.version);
      return target;
    }
    if (suffix === '/dismiss') return { ok: true };
    return {
      state: 'update_available',
      target,
      stale: false,
      channel_preference: 'stable',
    } as UpdateStatus;
  });
});
afterEach(async () => {
  if (renderer) await act(async () => renderer?.unmount());
  renderer = undefined;
  vi.unstubAllGlobals();
  vi.clearAllMocks();
});
async function mount(initialPath = '/') {
  await act(async () => {
    renderer = create(
      <MemoryRouter initialEntries={[initialPath]}>
        <ManagerUpdates>
          <Consumer />
        </ManagerUpdates>
      </MemoryRouter>
    );
  });
}
function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (error: Error) => void;
  const promise = new Promise<T>((yes, no) => {
    resolve = yes;
    reject = no;
  });
  return { promise, resolve, reject };
}
describe('one-time update notification', () => {
  it('opens the internal update page from the notice and does not repeat on return', async () => {
    await mount();
    const link = renderer!.root.findByType('a');
    expect(link.props.href).toBe('/system/updates');
    expect(link.props.target).toBeUndefined();
    await act(async () => {
      link.props.onClick({ button: 0, defaultPrevented: false, preventDefault: vi.fn() });
    });
    expect(renderer!.root.findAllByType('aside')).toHaveLength(0);
    await act(async () => {
      await navigate('/');
    });
    expect(renderer!.root.findAllByType('aside')).toHaveLength(0);
    expect(window.setInterval).toHaveBeenCalledTimes(1);
  });

  it('records a version viewed on the update page without displaying a notice', async () => {
    await mount('/system/updates');
    expect(claimed.has(target.release.version)).toBe(true);
    expect(renderer!.root.findAllByType('aside')).toHaveLength(0);
    await act(async () => {
      await navigate('/');
      await controls.check();
    });
    expect(renderer!.root.findAllByType('aside')).toHaveLength(0);
  });

  it.each(['/', '/system/updates'])(
    'does not surface a delayed claim after viewing details from %s',
    async (initialPath) => {
      const pending = deferred<ReleaseInfo>();
      mocks.request.mockImplementation(async (_base, _key, suffix = '') =>
        suffix === '/notification'
          ? pending.promise
          : ({ state: 'update_available', target, stale: false } as UpdateStatus)
      );
      await mount(initialPath);
      if (initialPath === '/') {
        await act(async () => {
          await navigate('/system/updates');
        });
      }
      await act(async () => {
        await navigate('/');
      });
      await act(async () => {
        pending.resolve(target);
      });
      expect(renderer!.root.findAllByType('aside')).toHaveLength(0);
    }
  );

  it('dismisses immediately and does not repeat after manual check or remount; a new tag may notify', async () => {
    await mount();
    expect(renderer!.root.findAllByType('aside')).toHaveLength(1);
    await act(async () => {
      renderer!.root.findByType('button').props.onClick();
    });
    expect(renderer!.root.findAllByType('aside')).toHaveLength(0);
    await act(async () => {
      await controls.check();
    });
    expect(renderer!.root.findAllByType('aside')).toHaveLength(0);
    await act(async () => {
      renderer!.unmount();
    });
    await mount();
    expect(renderer!.root.findAllByType('aside')).toHaveLength(0);
    target = info('v2.0.1');
    await act(async () => {
      await controls.check();
    });
    expect(renderer!.root.findAllByType('aside')).toHaveLength(1);
  });
  it('does not consume a notification while hidden or without a Manager', async () => {
    Object.defineProperty(document, 'visibilityState', { value: 'hidden', configurable: true });
    await mount();
    expect(claimed.size).toBe(0);
    expect(renderer!.root.findAllByType('aside')).toHaveLength(0);
    await act(async () => {
      renderer!.unmount();
    });
    mocks.available = false;
    mocks.request.mockClear();
    await mount();
    expect(mocks.request).not.toHaveBeenCalled();
  });
  it('discards a claim from the previous channel and can notify the new target', async () => {
    const pending = deferred<ReleaseInfo>();
    const previous = info('v2.1.0-beta.1');
    target = previous;
    let claims = 0;
    mocks.request.mockImplementation(async (_base, _key, suffix = '') => {
      if (suffix === '/notification') return ++claims === 1 ? pending.promise : target;
      return { state: 'update_available', target, stale: false } as UpdateStatus;
    });
    await mount();
    target = info('v2.0.0');
    await act(async () => {
      await controls.setChannel('stable');
    });
    await act(async () => {
      pending.resolve(previous);
    });
    expect(renderer!.root.findAllByType('aside')).toHaveLength(0);
    await act(async () => {
      await controls.check();
    });
    expect(renderer!.root.findAllByType('aside')).toHaveLength(1);
    expect(renderer!.root.findByType('p').children).toEqual(['v2.0.0']);
  });
  it('retains a valid claim across polling of the same target', async () => {
    const pending = deferred<ReleaseInfo>();
    mocks.request.mockImplementation(async (_base, _key, suffix = '') =>
      suffix === '/notification'
        ? pending.promise
        : ({ state: 'update_available', target, stale: false } as UpdateStatus)
    );
    await mount();
    await act(async () => {
      (vi.mocked(window.setInterval).mock.calls[0][0] as () => void)();
    });
    await act(async () => {
      pending.resolve(target);
    });
    expect(renderer!.root.findAllByType('aside')).toHaveLength(1);
  });
  it('ignores an earlier failed read after a successful channel change', async () => {
    const pending = deferred<UpdateStatus>();
    mocks.request.mockImplementation(async (_base, _key, suffix = '') => {
      if (!suffix) return pending.promise;
      if (suffix === '/notification') return null;
      return { state: 'update_available', target, stale: false } as UpdateStatus;
    });
    await mount();
    await act(async () => {
      await controls.setChannel('beta');
    });
    await act(async () => {
      pending.reject(new Error('old request failed'));
    });
    expect(controls.error).toBe(false);
  });
  it('pauses polling while a channel mutation is pending', async () => {
    await mount();
    const pending = deferred<UpdateStatus>();
    mocks.request.mockImplementation((_base, _key, suffix = '') =>
      suffix === '/channel' ? pending.promise : Promise.resolve(null)
    );
    let changed!: Promise<void>;
    await act(async () => {
      changed = controls.setChannel('beta');
    });
    mocks.request.mockClear();
    await act(async () => {
      (vi.mocked(window.setInterval).mock.calls[0][0] as () => void)();
    });
    expect(mocks.request).not.toHaveBeenCalled();
    await act(async () => {
      pending.resolve({ state: 'update_available', target, stale: false } as UpdateStatus);
      await changed;
    });
    expect(controls.busy).toBe(false);
  });
  it('removes an open notice when cached information becomes stale', async () => {
    await mount();
    mocks.request.mockResolvedValue({
      state: 'update_available',
      target,
      stale: true,
    } as UpdateStatus);
    await act(async () => {
      await controls.check();
    });
    expect(renderer!.root.findAllByType('aside')).toHaveLength(0);
  });

  it('removes an open notice on a failed check and does not repeat it after recovery', async () => {
    await mount();
    mocks.request.mockRejectedValueOnce(new Error('offline'));
    await act(async () => {
      await controls.check();
    });
    expect(controls.error).toBe(true);
    expect(renderer!.root.findAllByType('aside')).toHaveLength(0);
    await act(async () => {
      await controls.check();
    });
    expect(controls.error).toBe(false);
    expect(renderer!.root.findAllByType('aside')).toHaveLength(0);
  });

  it('does not restore an in-flight notice after a newer check fails', async () => {
    const pending = deferred<ReleaseInfo>();
    mocks.request.mockImplementation(async (_base, _key, suffix = '') => {
      if (suffix === '/notification') return pending.promise;
      if (suffix === '/check') throw new Error('offline');
      return { state: 'update_available', target, stale: false } as UpdateStatus;
    });
    await mount();
    await act(async () => {
      await controls.check();
    });
    await act(async () => {
      pending.resolve(target);
    });
    expect(controls.error).toBe(true);
    expect(renderer!.root.findAllByType('aside')).toHaveLength(0);
  });

  it('notifies once for a new v2 stable release and dismisses via /v2/dismiss', async () => {
    const v2Release: V2ReleaseBrief = {
      version: 'v2.1.0',
      stage: 'stable',
      summary: { en: 'v2.1.0 changelog summary', zh: 'v2.1.0 更新摘要' },
      notes: {
        en: 'https://github.com/cpamp-hq/cpamp/blob/v2.1.0/docs/release-notes/v2.1.0-en.md',
        zh: 'https://github.com/cpamp-hq/cpamp/blob/v2.1.0/docs/release-notes/v2.1.0-zh.md',
      },
      upgrade_guide_url: 'https://cpamp-docs.seakee.dev/operations/update.html',
    };
    const v2Claimed = new Set<string>();
    const v2Dismissed: string[] = [];
    mocks.request.mockImplementation(async (_base, _key, suffix = '', _method, body) => {
      if (suffix === '/v2/notification') {
        if (v2Claimed.has(v2Release.version)) return null;
        v2Claimed.add(v2Release.version);
        return v2Release;
      }
      if (suffix === '/v2/dismiss') {
        if (body && typeof body === 'object' && 'version' in body && typeof body.version === 'string') {
          v2Dismissed.push(body.version);
        }
        return { ok: true };
      }
      return {
        state: 'up_to_date',
        stale: false,
        channel_preference: 'stable',
        v2_feed: {
          muted: false,
          state: 'available',
          stale: false,
          last_success_at: '2026-12-30T10:00:00Z',
          release: v2Release,
        },
      } as UpdateStatus;
    });

    await mount('/');
    const notices = renderer!.root.findAllByType('aside');
    expect(notices).toHaveLength(1);
    const title = renderer!.root.findByType('strong');
    expect(title.children.join('')).toBe('v2_migration_notice.feed_new_version');
    const summary = renderer!.root.findByType('p');
    expect(summary.children.join('')).toBe('v2.1.0 changelog summary');

    const closeBtn = renderer!.root.findByType('button');
    await act(async () => {
      closeBtn.props.onClick();
    });
    expect(v2Dismissed).toEqual(['v2.1.0']);
    expect(renderer!.root.findAllByType('aside')).toHaveLength(0);
  });

  it('clears an open v2 notice when muted via setV2Muted', async () => {
    const v2Release: V2ReleaseBrief = {
      version: 'v2.0.1',
      stage: 'stable',
      summary: { en: 'v2.0.1 fixes', zh: 'v2.0.1 修复' },
      notes: {
        en: 'https://github.com/cpamp-hq/cpamp/blob/v2.0.1/docs/release-notes/v2.0.1-en.md',
        zh: 'https://github.com/cpamp-hq/cpamp/blob/v2.0.1/docs/release-notes/v2.0.1-zh.md',
      },
      upgrade_guide_url: 'https://cpamp-docs.seakee.dev/operations/update.html',
    };
    let muted = false;
    mocks.request.mockImplementation(async (_base, _key, suffix = '', _method, body) => {
      if (suffix === '/v2/mute' && body && typeof body === 'object' && 'muted' in body) {
        muted = body.muted === true;
      }
      if (suffix === '/v2/notification') return muted ? null : v2Release;
      const feed = {
        muted,
        state: 'available' as const,
        stale: false,
        last_success_at: '2026-12-30T10:00:00Z',
        release: v2Release,
      };
      if (suffix === '/v2/mute') return feed;
      return { state: 'up_to_date', stale: false, v2_feed: feed };
    });

    await mount('/');
    expect(renderer!.root.findAllByType('aside')).toHaveLength(1);
    await act(async () => {
      await controls.setV2Muted(true);
    });
    expect(controls.status?.v2_feed?.muted).toBe(true);
    expect(renderer!.root.findAllByType('aside')).toHaveLength(0);
  });

  it('keeps the active 1.x notice across polls and v2 mute errors, then claims v2 after dismissal', async () => {
    target = info('v1.14.16');
    const v2 = { version: 'v2.0.1', summary: { en: 'V2 patch' } };
    const feed = { state: 'available', muted: false, stale: false, release: v2 };
    let v1Claimed = false;
    mocks.request.mockImplementation(async (_base, _key, suffix = '') => {
      if (suffix === '/notification') {
        if (v1Claimed) return null;
        v1Claimed = true;
        return target;
      }
      if (suffix === '/v2/notification') return v2;
      if (suffix === '/v2/mute') throw new Error('v2 preferences unavailable');
      return { state: 'update_available', stale: false, target, v2_feed: feed };
    });
    await mount();
    await act(async () => { await controls.check(); });
    await act(async () => { await controls.setV2Muted(true); });
    expect(controls.error).toBe(false);
    expect(controls.v2MuteError).toBe(true);
    expect(renderer!.root.findByType('p').children.join('')).toBe('v1.14.16');
    expect(mocks.request).not.toHaveBeenCalledWith(expect.anything(), expect.anything(), '/v2/notification', expect.anything(), expect.anything());
    await act(async () => { renderer!.root.findByType('button').props.onClick(); });
    await act(async () => { await controls.check(); });
    expect(renderer!.root.findByType('p').children.join('')).toBe('V2 patch');
    expect(mocks.request).toHaveBeenCalledWith(expect.anything(), expect.anything(), '/v2/notification', 'POST', { version: v2.version });
  });

  it.each(['mute', 'navigate'] as const)('does not consume v2 during a delayed 1.x claim after %s', async (change) => {
    const pending = deferred<ReleaseInfo | null>();
    const feed = { state: 'available', muted: false, stale: false, release: { version: 'v2.0.1' } };
    mocks.request.mockImplementation(async (_base, _key, suffix = '') => {
      if (suffix === '/notification') return pending.promise;
      if (suffix === '/v2/mute') return { ...feed, muted: true };
      return { state: 'update_available', stale: false, target, v2_feed: feed };
    });
    await mount();
    await act(async () => {
      if (change === 'mute') await controls.setV2Muted(true);
      else await navigate('/system/updates');
    });
    await act(async () => { pending.resolve(null); });
    expect(mocks.request).not.toHaveBeenCalledWith(expect.anything(), expect.anything(), '/v2/notification', expect.anything(), expect.anything());
  });

  it('retains durably claimed 1.x and v2 notices when the tab becomes hidden mid-flight', async () => {
    const v1Pending = deferred<ReleaseInfo | null>();
    const v2Pending = deferred<V2ReleaseBrief | null>();
    const v2Release: V2ReleaseBrief = {
      version: 'v2.2.0',
      stage: 'stable',
      summary: { en: 'v2.2.0 summary', zh: 'v2.2.0 摘要' },
      notes: {
        en: 'https://github.com/cpamp-hq/cpamp/blob/v2.2.0/docs/release-notes/v2.2.0-en.md',
        zh: 'https://github.com/cpamp-hq/cpamp/blob/v2.2.0/docs/release-notes/v2.2.0-zh.md',
      },
      upgrade_guide_url: 'https://cpamp-docs.seakee.dev/operations/update.html',
    };
    let mode: 'v1' | 'v2' = 'v1';
    mocks.request.mockImplementation(async (_base, _key, suffix = '') => {
      if (suffix === '/notification') return v1Pending.promise;
      if (suffix === '/v2/notification') return v2Pending.promise;
      if (mode === 'v1') return { state: 'update_available', stale: false, target };
      return {
        state: 'up_to_date',
        stale: false,
        v2_feed: {
          muted: false,
          state: 'available',
          stale: false,
          last_success_at: '2026-12-30T10:00:00Z',
          release: v2Release,
        },
      };
    });

    target = info('v1.14.16');
    await mount('/');
    (document as unknown as { visibilityState: string }).visibilityState = 'hidden';
    await act(async () => {
      v1Pending.resolve(target);
    });
    expect(renderer!.root.findByType('p').children.join('')).toBe('v1.14.16');

    // Now verify the same durability across hide for a v2 claim.
    (document as unknown as { visibilityState: string }).visibilityState = 'visible';
    mode = 'v2';
    await act(async () => {
      renderer!.root.findByType('button').props.onClick();
    });
    await act(async () => {
      await controls.check();
    });
    (document as unknown as { visibilityState: string }).visibilityState = 'hidden';
    await act(async () => {
      v2Pending.resolve(v2Release);
    });
    expect(renderer!.root.findByType('p').children.join('')).toBe('v2.2.0 summary');
  });

  it('keeps 1.x controls responsive and lets a newer 1.x notice preempt a stalled v2 claim', async () => {
    const stalledV2 = deferred<V2ReleaseBrief | null>();
    const v2Release: V2ReleaseBrief = {
      version: 'v2.1.0',
      stage: 'stable',
      summary: { en: 'v2.1.0 stalled', zh: 'v2.1.0' },
      notes: {
        en: 'https://github.com/cpamp-hq/cpamp/blob/v2.1.0/docs/release-notes/v2.1.0-en.md',
        zh: 'https://github.com/cpamp-hq/cpamp/blob/v2.1.0/docs/release-notes/v2.1.0-zh.md',
      },
      upgrade_guide_url: 'https://cpamp-docs.seakee.dev/operations/update.html',
    };
    const v1New = info('v1.14.16');
    let hasV1 = false;
    mocks.request.mockImplementation(async (_base, _key, suffix = '') => {
      if (suffix === '/v2/notification') return stalledV2.promise;
      if (suffix === '/notification') return hasV1 ? v1New : null;
      return {
        state: hasV1 ? 'update_available' : 'up_to_date',
        stale: false,
        target: hasV1 ? v1New : undefined,
        v2_feed: {
          muted: false,
          state: 'available',
          stale: false,
          last_success_at: '2026-12-30T10:00:00Z',
          release: v2Release,
        },
      };
    });

    await mount('/');
    // Legacy busy is immediately false even while /v2/notification is still pending.
    expect(controls.busy).toBe(false);
    hasV1 = true;
    await act(async () => {
      await controls.check();
    });
    expect(controls.busy).toBe(false);
    expect(renderer!.root.findByType('p').children.join('')).toBe('v1.14.16');

    // When the stalled v2 claim finally resolves, it must not replace the active 1.x notice.
    await act(async () => {
      stalledV2.resolve(v2Release);
    });
    expect(renderer!.root.findByType('p').children.join('')).toBe('v1.14.16');
  });

  it('reconciles v2 mute state even after a failed 1.x refresh cleared latestStatus', async () => {
    const v2Release: V2ReleaseBrief = {
      version: 'v2.1.0',
      stage: 'stable',
      summary: { en: 'v2.1.0', zh: 'v2.1.0' },
      notes: {
        en: 'https://github.com/cpamp-hq/cpamp/blob/v2.1.0/docs/release-notes/v2.1.0-en.md',
        zh: 'https://github.com/cpamp-hq/cpamp/blob/v2.1.0/docs/release-notes/v2.1.0-zh.md',
      },
      upgrade_guide_url: 'https://cpamp-docs.seakee.dev/operations/update.html',
    };
    let failLegacy = false;
    mocks.request.mockImplementation(async (_base, _key, suffix = '', _method, body) => {
      if (suffix === '/v2/notification') return null;
      if (suffix === '/v2/mute') {
        const nextMuted = Boolean(
          body && typeof body === 'object' && 'muted' in body && body.muted === true
        );
        return {
          muted: nextMuted,
          state: 'available',
          stale: false,
          last_success_at: '2026-12-30T10:00:00Z',
          release: v2Release,
        };
      }
      if (failLegacy) throw new Error('legacy check failed');
      return {
        state: 'up_to_date',
        stale: false,
        v2_feed: {
          muted: false,
          state: 'available',
          stale: false,
          last_success_at: '2026-12-30T10:00:00Z',
          release: v2Release,
        },
      };
    });

    await mount('/');
    expect(controls.status?.v2_feed?.muted).toBe(false);
    failLegacy = true;
    await act(async () => {
      await controls.check();
    });
    expect(controls.error).toBe(true);
    await act(async () => {
      await controls.setV2Muted(true);
    });
    expect(controls.status?.v2_feed?.muted).toBe(true);
    expect(controls.v2MuteError).toBe(false);
  });

  it('fences v2 mute preference against an older status poll returning late', async () => {
    const stalePoll = deferred<UpdateStatus>();
    const v2Release: V2ReleaseBrief = {
      version: 'v2.1.0',
      stage: 'stable',
      summary: { en: 'v2.1.0', zh: 'v2.1.0' },
      notes: {
        en: 'https://github.com/cpamp-hq/cpamp/blob/v2.1.0/docs/release-notes/v2.1.0-en.md',
        zh: 'https://github.com/cpamp-hq/cpamp/blob/v2.1.0/docs/release-notes/v2.1.0-zh.md',
      },
      upgrade_guide_url: 'https://cpamp-docs.seakee.dev/operations/update.html',
    };
    let pollCount = 0;
    mocks.request.mockImplementation(async (_base, _key, suffix = '') => {
      if (suffix === '/v2/notification') return null;
      if (suffix === '/v2/mute') {
        return {
          muted: true,
          state: 'available',
          stale: false,
          last_success_at: '2026-12-30T10:00:00Z',
          release: v2Release,
        };
      }
      pollCount += 1;
      if (pollCount === 2) return stalePoll.promise;
      return {
        state: 'up_to_date',
        stale: false,
        v2_feed: {
          muted: false,
          state: 'available',
          stale: false,
          last_success_at: '2026-12-30T10:00:00Z',
          release: v2Release,
        },
      };
    });

    await mount('/');
    // Start a check/poll before muting, then confirm mute while the poll is still in-flight.
    const pendingCheck = controls.check();
    await act(async () => {
      await controls.setV2Muted(true);
    });
    expect(controls.status?.v2_feed?.muted).toBe(true);

    // Late poll with older muted:false must NOT roll back the confirmed mute preference.
    await act(async () => {
      stalePoll.resolve({
        state: 'up_to_date',
        stale: false,
        v2_feed: {
          muted: false,
          state: 'available',
          stale: false,
          last_success_at: '2026-12-30T10:00:00Z',
          release: v2Release,
        },
      } as UpdateStatus);
      await pendingCheck;
    });
    expect(controls.status?.v2_feed?.muted).toBe(true);
  });

  it('preserves fresher polled v2 release metadata when a delayed mute response arrives', async () => {
    const delayedMute = deferred<Record<string, unknown>>();
    const olderV2: V2ReleaseBrief = {
      version: 'v2.1.0',
      stage: 'stable',
      summary: { en: 'v2.1.0', zh: 'v2.1.0' },
      notes: {
        en: 'https://github.com/cpamp-hq/cpamp/blob/v2.1.0/docs/release-notes/v2.1.0-en.md',
        zh: 'https://github.com/cpamp-hq/cpamp/blob/v2.1.0/docs/release-notes/v2.1.0-zh.md',
      },
      upgrade_guide_url: 'https://cpamp-docs.seakee.dev/operations/update.html',
    };
    const newerV2: V2ReleaseBrief = {
      ...olderV2,
      version: 'v2.2.0',
      summary: { en: 'v2.2.0', zh: 'v2.2.0' },
    };
    let release = olderV2;
    mocks.request.mockImplementation(async (_base, _key, suffix = '') => {
      if (suffix === '/v2/notification') return null;
      if (suffix === '/v2/mute') return delayedMute.promise;
      return {
        state: 'up_to_date',
        stale: false,
        v2_feed: {
          muted: false,
          state: 'available',
          stale: false,
          last_success_at: '2026-12-30T10:00:00Z',
          release,
        },
      };
    });

    await mount('/');
    expect(controls.status?.v2_feed?.release?.version).toBe('v2.1.0');

    // Start mute while v2.1.0 is current, then poll advances to v2.2.0 before mute resolves.
    let mutePromise!: Promise<void>;
    await act(async () => {
      mutePromise = controls.setV2Muted(true);
    });
    release = newerV2;
    await act(async () => {
      await controls.check();
    });
    expect(controls.status?.v2_feed?.release?.version).toBe('v2.2.0');

    // Delayed mute response carrying v2.1.0 must apply muted:true without downgrading v2.2.0.
    await act(async () => {
      delayedMute.resolve({
        muted: true,
        state: 'available',
        stale: false,
        last_success_at: '2026-12-30T10:00:00Z',
        release: olderV2,
      });
      await mutePromise;
    });
    expect(controls.status?.v2_feed?.muted).toBe(true);
    expect(controls.status?.v2_feed?.release?.version).toBe('v2.2.0');
  });

  it('fences v2 mute preference against a read started while mute is in-flight', async () => {
    const inFlightMute = deferred<Record<string, unknown>>();
    const overlappingRead = deferred<UpdateStatus>();
    const v2Release: V2ReleaseBrief = {
      version: 'v2.1.0',
      stage: 'stable',
      summary: { en: 'v2.1.0', zh: 'v2.1.0' },
      notes: {
        en: 'https://github.com/cpamp-hq/cpamp/blob/v2.1.0/docs/release-notes/v2.1.0-en.md',
        zh: 'https://github.com/cpamp-hq/cpamp/blob/v2.1.0/docs/release-notes/v2.1.0-zh.md',
      },
      upgrade_guide_url: 'https://cpamp-docs.seakee.dev/operations/update.html',
    };
    let readCount = 0;
    mocks.request.mockImplementation(async (_base, _key, suffix = '') => {
      if (suffix === '/v2/notification') return null;
      if (suffix === '/v2/mute') return inFlightMute.promise;
      readCount += 1;
      if (readCount === 2) return overlappingRead.promise;
      return {
        state: 'up_to_date',
        stale: false,
        v2_feed: {
          muted: false,
          state: 'available',
          stale: false,
          last_success_at: '2026-12-30T10:00:00Z',
          release: v2Release,
        },
      };
    });

    await mount('/');
    // 1. Start mute (bumps v2Generation, not yet committed).
    let mutePromise!: Promise<void>;
    await act(async () => {
      mutePromise = controls.setV2Muted(true);
    });
    // 2. Start a status read WHILE mute is still in-flight (server snapshots muted:false).
    const readPromise = controls.check();
    // 3. Mute commits first with muted:true.
    await act(async () => {
      inFlightMute.resolve({
        muted: true,
        state: 'available',
        stale: false,
        last_success_at: '2026-12-30T10:00:00Z',
        release: v2Release,
      });
      await mutePromise;
    });
    expect(controls.status?.v2_feed?.muted).toBe(true);
    // 4. Overlapping read resolves afterwards with stale muted:false; preference must remain true.
    await act(async () => {
      overlappingRead.resolve({
        state: 'up_to_date',
        stale: false,
        v2_feed: {
          muted: false,
          state: 'available',
          stale: false,
          last_success_at: '2026-12-30T10:00:00Z',
          release: v2Release,
        },
      } as UpdateStatus);
      await readPromise;
    });
    expect(controls.status?.v2_feed?.muted).toBe(true);
  });
});
