import { useState } from 'react';
import { useTranslation } from 'react-i18next';
import { IconExternalLink, IconInfo, IconX } from '@/components/ui/icons';
import { isDemoMode } from '@/features/demo/demoMode';
import {
  getV2MigrationDocsLinks,
  STORAGE_KEY_V2_MIGRATION_NOTICE_DISMISSED,
} from './v2MigrationNotice';
import styles from './V2MigrationNoticeBanner.module.scss';

const isNoticeDismissed = (): boolean => {
  try {
    if (typeof window === 'undefined' || !window.localStorage) {
      return false;
    }
    return window.localStorage.getItem(STORAGE_KEY_V2_MIGRATION_NOTICE_DISMISSED) === '1';
  } catch {
    return false;
  }
};

const persistNoticeDismissed = (): void => {
  try {
    if (typeof window === 'undefined' || !window.localStorage) {
      return;
    }
    window.localStorage.setItem(STORAGE_KEY_V2_MIGRATION_NOTICE_DISMISSED, '1');
  } catch {
    // Ignore storage access errors in restricted browser environments.
  }
};

export function V2MigrationNoticeBanner() {
  const { t, i18n } = useTranslation();
  const [dismissed, setDismissed] = useState<boolean>(() => isNoticeDismissed());

  if ((__DEMO_SITE__ && isDemoMode()) || dismissed) {
    return null;
  }

  const links = getV2MigrationDocsLinks(i18n.language);

  const handleDismiss = () => {
    persistNoticeDismissed();
    setDismissed(true);
  };

  return (
    <aside
      className={styles.banner}
      role="region"
      aria-labelledby="v2-migration-notice-title"
    >
      <span className={styles.icon} aria-hidden="true">
        <IconInfo size={18} />
      </span>
      <div className={styles.content}>
        <div className={styles.headingRow}>
          <div className={styles.headingGroup}>
            <span className={styles.badge}>{t('v2_migration_notice.badge')}</span>
            <h2 id="v2-migration-notice-title" className={styles.title}>
              {t('v2_migration_notice.banner_title')}
            </h2>
          </div>
          <button
            type="button"
            className={styles.dismissButton}
            onClick={handleDismiss}
            aria-label={t('v2_migration_notice.dismiss_label')}
          >
            <IconX size={16} aria-hidden="true" />
          </button>
        </div>
        <p className={styles.body}>{t('v2_migration_notice.banner_body')}</p>
        <div className={styles.links}>
          <a
            className={styles.primaryLink}
            href={links.upgradeGuide}
            target="_blank"
            rel="noopener noreferrer"
          >
            {t('v2_migration_notice.upgrade_guide_link')}
            <IconExternalLink size={14} aria-hidden="true" />
          </a>
          <a
            className={styles.secondaryLink}
            href={links.v2Docs}
            target="_blank"
            rel="noopener noreferrer"
          >
            {t('v2_migration_notice.v2_docs_link')}
            <IconExternalLink size={14} aria-hidden="true" />
          </a>
        </div>
      </div>
    </aside>
  );
}
