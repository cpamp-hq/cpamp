export const STORAGE_KEY_V2_MIGRATION_NOTICE_DISMISSED = 'cpamp_v1_v2_migration_notice_dismissed';

export function getV2MigrationDocsLinks(language?: string) {
  const isZh = typeof language === 'string' && language.trim().toLowerCase().startsWith('zh');
  return {
    upgradeGuide: isZh
      ? 'https://cpamp-docs.seakee.dev/migration/upgrade-v1-to-v2.html'
      : 'https://cpamp-docs.seakee.dev/en/migration/upgrade-v1-to-v2.html',
    v2Docs: isZh ? 'https://cpamp-docs.seakee.dev/' : 'https://cpamp-docs.seakee.dev/en/',
    legacyDocs: isZh
      ? 'https://cpamp-docs.seakee.dev/v1/'
      : 'https://cpamp-docs.seakee.dev/v1/en/',
  };
}
