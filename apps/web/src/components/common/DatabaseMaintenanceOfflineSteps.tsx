import { useTranslation } from 'react-i18next';
import styles from './DatabaseMaintenanceBanner.module.scss';

const CLEANUP_COMMAND = 'cleanup-derived';

interface DatabaseMaintenanceOfflineStepsProps {
  compact?: boolean;
}

export function DatabaseMaintenanceOfflineSteps({
  compact = false,
}: DatabaseMaintenanceOfflineStepsProps) {
  const { t } = useTranslation();

  return (
    <div className={compact ? styles.offlineStepsCompact : styles.offlineSteps}>
      <p className={styles.stepsIntro}>{t('database_maintenance.steps_intro')}</p>
      <div className={styles.commandGrid}>
        <section className={styles.commandBlock}>
          <h3>{t('database_maintenance.docker_title')}</h3>
          <code>
            <span>docker compose stop cpamp</span>
            <span>docker compose run --rm --no-deps \</span>
            <span>
              &nbsp;&nbsp;cpamp cleanup-derived --db-path /data/usage.sqlite
            </span>
            <span>docker compose start cpamp</span>
          </code>
        </section>
        <section className={styles.commandBlock}>
          <h3>{t('database_maintenance.native_title')}</h3>
          <code>
            <span>cpamp {CLEANUP_COMMAND}</span>
            <span>cpamp {CLEANUP_COMMAND} --db-path /path/to/usage.sqlite</span>
          </code>
        </section>
      </div>
      <p className={styles.stepsNote}>{t('database_maintenance.steps_note')}</p>
    </div>
  );
}
