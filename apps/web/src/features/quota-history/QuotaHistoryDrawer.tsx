import { useMemo } from 'react';
import { useTranslation } from 'react-i18next';
import {
  DRAWER_WIDTH,
  DrawerBodyShell,
  DrawerIdentityHeader,
  DrawerStatusPill,
  DrawerViewport,
} from '@/components/common/WorkspaceDrawer';
import { Drawer } from '@/components/ui/Drawer';
import { IconActivity } from '@/components/ui/icons';
import { useThemeStore } from '@/stores';
import { resolveAnalyticsEntityIcon } from '@/entities/monitoring/model/entityIcons';
import type { QuotaHistoryTargetContext } from './quotaHistoryModel';
import { QuotaHistoryPanel } from './QuotaHistoryPanel';
import styles from './QuotaHistoryDrawer.module.scss';

export interface QuotaHistoryDrawerProps {
  target: QuotaHistoryTargetContext | null;
  onClose: () => void;
  /** Optional Manager API base override when different from auth store apiBase. */
  apiBaseOverride?: string;
  /** Gates request dispatch until the active connection and Manager endpoint have resolved. */
  connectionReady?: boolean;
}

export function QuotaHistoryDrawer({
  target,
  onClose,
  apiBaseOverride,
  connectionReady = true,
}: QuotaHistoryDrawerProps) {
  const { t } = useTranslation();
  const resolvedTheme = useThemeStore((state) => state.resolvedTheme);

  const identityIcon = useMemo(() => {
    if (!target) return null;
    const iconSrc = resolveAnalyticsEntityIcon(
      [target.provider, target.account.auth_provider_snapshot, target.title],
      resolvedTheme,
      'credential'
    );
    if (iconSrc) {
      return <img src={iconSrc} alt="" aria-hidden="true" className={styles.headerBrandIcon} />;
    }
    return <IconActivity size={18} />;
  }, [resolvedTheme, target]);

  return (
    <Drawer
      open={Boolean(target)}
      onClose={onClose}
      width={DRAWER_WIDTH.LG}
      title={
        target ? (
          <DrawerIdentityHeader
            icon={identityIcon}
            iconBoxed
            title={target.title}
            titleTrailing={
              <DrawerStatusPill tone="neutral" data-testid="quota-history-scope-disclaimer">
                {t('quota_history.scope_disclaimer')}
              </DrawerStatusPill>
            }
            metaItems={[
              t('quota_history.drawer_subtitle'),
              ...(target.subtitle ? [target.subtitle] : []),
            ]}
            testId="quota-history-drawer-header"
          />
        ) : undefined
      }
    >
      {target ? (
        <DrawerBodyShell testId="quota-history-drawer">
          <DrawerViewport>
            <QuotaHistoryPanel
              target={target}
              apiBaseOverride={apiBaseOverride}
              connectionReady={connectionReady}
              onBeforeNavigate={onClose}
            />
          </DrawerViewport>
        </DrawerBodyShell>
      ) : null}
    </Drawer>
  );
}
