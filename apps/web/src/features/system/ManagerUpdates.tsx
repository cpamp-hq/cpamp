import {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
  type ReactNode,
} from 'react';
import { Link, useLocation } from 'react-router-dom';
import { useTranslation } from 'react-i18next';
import { useAuthStore } from '@/stores';
import { usePanelFeatureAvailability } from '@/hooks/usePanelFeatureAvailability';
import { isDemoMode } from '@/features/demo/demoMode';
import { Button } from '@/components/ui/Button';
import { IconArrowUpFromLine, IconChevronRight, IconX } from '@/components/ui/icons';
import {
  managerUpdateRequest,
  type ReleaseInfo,
  type UpdateChannel,
  type UpdateStatus,
  type V2FeedStatus,
  type V2ReleaseBrief,
} from './managerUpdateApi';
import styles from './ManagerUpdates.module.scss';

interface ActiveNotification {
  kind: 'v1' | 'v2';
  version: string;
  summary: Record<string, string>;
}

interface Updates {
  status: UpdateStatus | null;
  available: boolean;
  busy: boolean;
  v2Busy: boolean;
  error: boolean;
  v2MuteError: boolean;
  check: () => Promise<void>;
  setChannel: (channel: UpdateChannel) => Promise<void>;
  setV2Muted: (muted: boolean) => Promise<void>;
}
const Context = createContext<Updates>({
  status: null,
  available: false,
  busy: false,
  v2Busy: false,
  error: false,
  v2MuteError: false,
  check: async () => {},
  setChannel: async () => {},
  setV2Muted: async () => {},
});
// 与概览和更新页共享同一个生命周期。
// eslint-disable-next-line react-refresh/only-export-components
export const useManagerUpdates = () => useContext(Context);

function v1Candidate(status: UpdateStatus | null) {
  return status?.state === 'update_available' && !status.stale && !status.last_error
    ? status.target?.release.version
    : undefined;
}

function v2Candidate(status: UpdateStatus | null) {
  const feed = status?.v2_feed;
  return feed?.state === 'available' && !feed.muted && !feed.stale && !feed.last_error
    ? feed.release?.version
    : undefined;
}

export function ManagerUpdates({ children }: { children: ReactNode }) {
  const { t, i18n } = useTranslation();
  const { pathname } = useLocation();
  const onUpdatesPage = pathname.replace(/\/+$/, '') === '/system/updates';
  const viewingUpdates = useRef(onUpdatesPage);
  const updatePageVisits = useRef(0);
  const auth = useAuthStore((s) => s.isAuthenticated);
  const key = useAuthStore((s) => s.managementKey);
  const availability = usePanelFeatureAvailability();
  const base = availability.managerServiceBase;
  const available =
    auth && availability.managerServiceAvailable && !!base && !(__DEMO_SITE__ && isDemoMode());
  const [status, setStatus] = useState<UpdateStatus | null>(null);
  const [notification, setNotification] = useState<ActiveNotification | null>(null);
  const activeNotice = useRef<ActiveNotification | null>(null);
  const [busy, setBusy] = useState(false);
  const [v2Busy, setV2Busy] = useState(false);
  const [error, setError] = useState(false);
  const [v2MuteError, setV2MuteError] = useState(false);
  const generation = useRef(0);
  const requestSequence = useRef(0);
  const channelGeneration = useRef(0);
  const v2Generation = useRef(0);
  const v2MuteCommit = useRef(0);
  const confirmedV2Muted = useRef<{ commit: number; muted: boolean } | null>(null);
  const latestStatus = useRef<UpdateStatus | null>(null);
  const claiming = useRef<object | null>(null);
  const v2Claiming = useRef<object | null>(null);
  const mutation = useRef<object | null>(null);
  const v2Mutation = useRef<object | null>(null);

  const publishNotice = useCallback((notice: ActiveNotification | null) => {
    activeNotice.current = notice;
    setNotification(notice);
  }, []);

  useLayoutEffect(() => {
    viewingUpdates.current = onUpdatesPage;
    if (onUpdatesPage) {
      updatePageVisits.current += 1;
      publishNotice(null);
    }
  }, [onUpdatesPage, publishNotice]);

  const scheduleV2Claim = useCallback(
    (
      current: number,
      channel: number,
      visit: number,
      claimedOnUpdatesPage: boolean,
      v2Epoch: number
    ) => {
      if (v2Claiming.current || v2Mutation.current || document.visibilityState !== 'visible') return;
      if (
        current !== generation.current ||
        channel !== channelGeneration.current ||
        v2Epoch !== v2Generation.current ||
        visit !== updatePageVisits.current ||
        claimedOnUpdatesPage !== viewingUpdates.current ||
        activeNotice.current ||
        claiming.current
      ) {
        return;
      }
      const targetVersion = v2Candidate(latestStatus.current);
      if (!targetVersion) return;

      const claim = {};
      v2Claiming.current = claim;
      // Detached from 1.x refresh/mutation locks so slow or failed v2 claims never block 1.x controls.
      void managerUpdateRequest<V2ReleaseBrief | null>(
        base,
        key,
        '/v2/notification',
        'POST',
        { version: targetVersion }
      )
        .then((info) => {
          // Do not require visibilityState === 'visible' on response: once durably claimed,
          // retain the notice so switching back to the tab still displays it.
          if (
            info?.version === targetVersion &&
            current === generation.current &&
            channel === channelGeneration.current &&
            v2Epoch === v2Generation.current &&
            visit === updatePageVisits.current &&
            !claimedOnUpdatesPage &&
            !viewingUpdates.current &&
            !activeNotice.current &&
            v2Candidate(latestStatus.current) === targetVersion
          ) {
            publishNotice({ kind: 'v2', version: info.version, summary: info.summary });
          }
        })
        .catch(() => {})
        .finally(() => {
          if (v2Claiming.current === claim) v2Claiming.current = null;
        });
    },
    [base, key, publishNotice]
  );

  const refresh = useCallback(
    async (suffix = '', method = 'GET', body?: unknown) => {
      if (!available || (method === 'GET' && mutation.current)) return;
      const current = generation.current;
      const request = ++requestSequence.current;
      const channel = channelGeneration.current;
      const readV2Epoch = v2Generation.current;
      const readMuteCommit = v2MuteCommit.current;
      try {
        const rawNext = await managerUpdateRequest<UpdateStatus>(base, key, suffix, method, body);
        if (current !== generation.current || request !== requestSequence.current) return;
        // Fence v2_feed.muted against any read started before (or during) a mute mutation
        // that committed before this read resolved.
        const next: UpdateStatus =
          readMuteCommit !== v2MuteCommit.current &&
          rawNext.v2_feed &&
          confirmedV2Muted.current?.commit === v2MuteCommit.current
            ? {
                ...rawNext,
                v2_feed: { ...rawNext.v2_feed, muted: confirmedV2Muted.current.muted },
              }
            : rawNext;
        latestStatus.current = next;
        setStatus(next);
        setError(false);
        const v1 = v1Candidate(next);
        const v2 = v2Candidate(next);
        const old = activeNotice.current;
        if (old && (viewingUpdates.current || old.version !== (old.kind === 'v1' ? v1 : v2))) {
          publishNotice(null);
        }
        if ((!v1 && !v2) || document.visibilityState !== 'visible') return;
        const visit = updatePageVisits.current;
        const claimedOnUpdatesPage = viewingUpdates.current;
        const v2Epoch = v2Generation.current;
        if (v1 && activeNotice.current?.kind !== 'v1' && !claiming.current) {
          const claim = {};
          claiming.current = claim;
          try {
            // Opening the updates page records the version as viewed without showing a popup.
            const info = await managerUpdateRequest<ReleaseInfo | null>(
              base,
              key,
              '/notification',
              'POST'
            );
            // Retain a durably claimed 1.x notice even if the user switched tabs while pending.
            if (
              info &&
              current === generation.current &&
              channel === channelGeneration.current &&
              visit === updatePageVisits.current &&
              !claimedOnUpdatesPage &&
              !viewingUpdates.current &&
              v1Candidate(latestStatus.current) === info.release.version
            ) {
              publishNotice({
                kind: 'v1',
                version: info.release.version,
                summary: info.content.summary,
              });
            }
          } finally {
            if (claiming.current === claim) claiming.current = null;
          }
        }
        if (v2 && readV2Epoch === v2Generation.current && readMuteCommit === v2MuteCommit.current) {
          scheduleV2Claim(current, channel, visit, claimedOnUpdatesPage, v2Epoch);
        }
      } catch {
        if (current === generation.current && request === requestSequence.current) {
          latestStatus.current = null;
          publishNotice(null);
          setError(true);
        }
      }
    },
    [available, base, key, publishNotice, scheduleV2Claim]
  );

  useEffect(() => {
    generation.current += 1;
    v2Generation.current += 1;
    v2MuteCommit.current += 1;
    confirmedV2Muted.current = null;
    latestStatus.current = null;
    claiming.current = null;
    v2Claiming.current = null;
    mutation.current = null;
    v2Mutation.current = null;
    setStatus(null);
    publishNotice(null);
    setError(false);
    setV2MuteError(false);
    setBusy(false);
    setV2Busy(false);
    void refresh();
    const interval = window.setInterval(() => {
      if (document.visibilityState === 'visible') void refresh();
    }, 60_000);
    const visible = () => {
      if (document.visibilityState === 'visible') void refresh();
    };
    document.addEventListener('visibilitychange', visible);
    return () => {
      generation.current += 1;
      v2Generation.current += 1;
      window.clearInterval(interval);
      document.removeEventListener('visibilitychange', visible);
    };
  }, [refresh, publishNotice]);

  const mutate = async (suffix: string, method: string, data?: unknown) => {
    if (!available || mutation.current) return;
    const pending = {};
    mutation.current = pending;
    if (suffix === '/channel') {
      channelGeneration.current += 1;
      latestStatus.current = null;
      publishNotice(null);
    }
    setBusy(true);
    try {
      await refresh(suffix, method, data);
    } finally {
      if (mutation.current === pending) {
        mutation.current = null;
        setBusy(false);
      }
    }
  };

  const setV2Muted = async (muted: boolean) => {
    if (!available || v2Mutation.current) return;
    const pending = {};
    const current = generation.current;
    const muteEpoch = ++v2Generation.current;
    v2Mutation.current = pending;
    setV2MuteError(false);
    setV2Busy(true);
    try {
      const feed = await managerUpdateRequest<V2FeedStatus>(base, key, '/v2/mute', 'PUT', {
        muted,
      });
      if (
        v2Mutation.current !== pending ||
        current !== generation.current ||
        muteEpoch !== v2Generation.current
      ) {
        return;
      }
      // Single source of truth: /v2/mute owns only the confirmed `muted` preference;
      // refresh() remains the sole writer of v2 release metadata (ordered by requestSequence).
      const commit = ++v2MuteCommit.current;
      confirmedV2Muted.current = { commit, muted: feed.muted };
      const patchMuted = (existing?: V2FeedStatus): V2FeedStatus =>
        existing ? { ...existing, muted: feed.muted } : feed;
      if (latestStatus.current) {
        latestStatus.current = {
          ...latestStatus.current,
          v2_feed: patchMuted(latestStatus.current.v2_feed),
        };
      }
      setStatus((prev) => (prev ? { ...prev, v2_feed: patchMuted(prev.v2_feed) } : prev));
      if (feed.muted && activeNotice.current?.kind === 'v2') publishNotice(null);
    } catch {
      if (v2Mutation.current === pending && current === generation.current) {
        setV2MuteError(true);
      }
    } finally {
      if (v2Mutation.current === pending) {
        v2Mutation.current = null;
        setV2Busy(false);
      }
    }
  };

  const dismiss = () => {
    const currentNotice = activeNotice.current;
    publishNotice(null);
    if (!currentNotice) return;
    const endpoint = currentNotice.kind === 'v2' ? '/v2/dismiss' : '/dismiss';
    void managerUpdateRequest(base, key, endpoint, 'POST', {
      version: currentNotice.version,
    }).catch(() => {});
  };
  const language = i18n.language.startsWith('zh') ? 'zh' : 'en';
  return (
    <Context.Provider
      value={{
        status,
        available,
        busy,
        v2Busy,
        error,
        v2MuteError,
        check: () => mutate('/check', 'POST'),
        setChannel: (channel) => mutate('/channel', 'PUT', { channel_preference: channel }),
        setV2Muted,
      }}
    >
      {children}
      {available && !error && !onUpdatesPage && notification && (
        <aside className={styles.notice} role="status" aria-live="polite">
          <Link
            to="/system/updates"
            className={styles.noticeLink}
            aria-label={t('manager_updates.view_version', { version: notification.version })}
            onClick={dismiss}
          >
            <span className={styles.noticeIcon} aria-hidden="true">
              <IconArrowUpFromLine size={18} />
            </span>
            <div className={styles.noticeBody}>
              <strong className={styles.noticeTitle}>
                {t(
                  notification.kind === 'v2'
                    ? 'v2_migration_notice.feed_new_version'
                    : 'manager_updates.new_version',
                  { version: notification.version }
                )}
              </strong>
              <p className={styles.noticeSummary}>
                {notification.summary[language] || notification.summary.en}
              </p>
              <span className={styles.noticeAction}>
                {t(
                  notification.kind === 'v2'
                    ? 'v2_migration_notice.feed_view_changelog'
                    : 'manager_updates.view_update'
                )}
                <IconChevronRight size={14} aria-hidden="true" />
              </span>
            </div>
          </Link>
          <Button
            type="button"
            variant="ghost"
            size="sm"
            iconOnly
            className={styles.close}
            onClick={dismiss}
            aria-label={t('manager_updates.dismiss')}
            title={t('manager_updates.dismiss')}
          >
            <IconX size={14} aria-hidden="true" />
          </Button>
        </aside>
      )}
    </Context.Provider>
  );
}
