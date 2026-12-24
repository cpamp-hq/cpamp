import type enLocale from './locales/en.json';
import { translateWithInstance } from './coordinator';
import { fullWebI18n, fullWebLanguage } from './fullweb';

export type UpgradeWizardKey = keyof typeof enLocale.upgrade_wizard.main;
export type UpgradeExecutionKey = keyof typeof enLocale.upgrade_wizard.execution;

export function upgradeWizardText(key: UpgradeWizardKey, language = fullWebLanguage()): string {
  return translateWithInstance(fullWebI18n, `upgrade_wizard.main.${key}`, language);
}

// A check name this build does not know is shown verbatim: the report's own
// vocabulary is evidence, and hiding an unrecognised row would hide a failure.
export function checkNameText(name: string, language = fullWebLanguage()): string {
  switch (name) {
    case 'source_ownership':
      return upgradeWizardText('checkSourceOwnership', language);
    case 'source_version':
      return upgradeWizardText('checkSourceVersion', language);
    case 'fingerprint':
      return upgradeWizardText('checkFingerprint', language);
    case 'disk':
      return upgradeWizardText('checkDisk', language);
    case 'cpa_classification':
      return upgradeWizardText('checkCpaClassification', language);
    case 'parity':
      return upgradeWizardText('checkParity', language);
    default:
      return name;
  }
}

export function checkOutcomeText(status: string, language = fullWebLanguage()): string {
  switch (status) {
    case 'pass':
      return upgradeWizardText('checkPass', language);
    case 'blocked':
      return upgradeWizardText('checkBlocked', language);
    case 'skipped':
      return upgradeWizardText('checkSkipped', language);
    case 'gap':
      return upgradeWizardText('checkGap', language);
    case 'pending':
      return upgradeWizardText('checkPending', language);
    default:
      return upgradeWizardText('checkUnknown', language);
  }
}

// Every blocking code the read routes can return, named in the operator's
// language. A code this build cannot name still reaches the operator as text;
// `codeUnknown` asks for the exact value instead of inventing a meaning.
export function blockedCodeText(code: string, language = fullWebLanguage()): string {
  switch (code) {
    case 'upgrade_source_missing':
      return upgradeWizardText('codeUpgradeSourceMissing', language);
    case 'upgrade_source_busy':
      return upgradeWizardText('codeUpgradeSourceBusy', language);
    case 'upgrade_source_lock_unavailable':
      return upgradeWizardText('codeUpgradeSourceLockUnavailable', language);
    case 'upgrade_source_symlinked':
      return upgradeWizardText('codeUpgradeSourceSymlinked', language);
    case 'upgrade_source_unreadable':
      return upgradeWizardText('codeUpgradeSourceUnreadable', language);
    case 'upgrade_source_version_unsupported':
      return upgradeWizardText('codeUpgradeSourceVersionUnsupported', language);
    case 'upgrade_disk_insufficient':
      return upgradeWizardText('codeUpgradeDiskInsufficient', language);
    case 'upgrade_disk_probe_failed':
      return upgradeWizardText('codeUpgradeDiskProbeFailed', language);
    case 'upgrade_credential_timeout':
      return upgradeWizardText('codeUpgradeCredentialTimeout', language);
    case 'upgrade_mount_timeout':
      return upgradeWizardText('codeUpgradeMountTimeout', language);
    case 'upgrade_legacy_root_missing':
      return upgradeWizardText('codeUpgradeLegacyRootMissing', language);
    case 'upgrade_legacy_root_unusable':
      return upgradeWizardText('codeUpgradeLegacyRootUnusable', language);
    case 'upgrade_preflight_timeout':
      return upgradeWizardText('codeUpgradePreflightTimeout', language);
    case 'upgrade_preflight_failed':
      return upgradeWizardText('codeUpgradePreflightFailed', language);
    case 'upgrade_operation_unreadable':
      return upgradeWizardText('codeUpgradeOperationUnreadable', language);
    case 'upgrade_operation_invalid':
      return upgradeWizardText('codeUpgradeOperationInvalid', language);
    case 'upgrade_authority_unavailable':
      return upgradeWizardText('codeUpgradeAuthorityUnavailable', language);
    case 'upgrade_verify_not_applicable':
      return upgradeWizardText('codeUpgradeVerifyNotApplicable', language);
    case 'upgrade_verify_v2_running':
      return upgradeWizardText('codeUpgradeVerifyV2Running', language);
    case 'upgrade_verify_source_unavailable':
      return upgradeWizardText('codeUpgradeVerifySourceUnavailable', language);
    case 'upgrade_verify_source_mismatch':
      return upgradeWizardText('codeUpgradeVerifySourceMismatch', language);
    case 'upgrade_verify_reconciliation_invalid':
      return upgradeWizardText('codeUpgradeVerifyReconciliationInvalid', language);
    case 'upgrade_verify_reconciliation_unacknowledged':
      return upgradeWizardText('codeUpgradeVerifyReconciliationUnacknowledged', language);
    case 'upgrade_verify_domains_incomplete':
      return upgradeWizardText('codeUpgradeVerifyDomainsIncomplete', language);
    case 'upgrade_verify_binding_missing':
      return upgradeWizardText('codeUpgradeVerifyBindingMissing', language);
    case 'upgrade_verify_binding_drifted':
      return upgradeWizardText('codeUpgradeVerifyBindingDrifted', language);
    case 'upgrade_verify_connection_unproven':
      return upgradeWizardText('codeUpgradeVerifyConnectionUnproven', language);
    case 'upgrade_verify_conflict':
      return upgradeWizardText('codeUpgradeVerifyConflict', language);
    case 'upgrade_verify_failed':
      return upgradeWizardText('codeUpgradeVerifyFailed', language);
    case 'upgrade_request_invalid':
      return upgradeWizardText('codeUpgradeRequestInvalid', language);
    case 'invalid_access_prefix':
      return upgradeWizardText('codeInvalidAccessPrefix', language);
    case 'inference_prefix_required':
      return upgradeWizardText('codeInferencePrefixRequired', language);
    case 'external_inference_prefix_forbidden':
      return upgradeWizardText('codeExternalInferencePrefixForbidden', language);
    case 'shared_prefix_mismatch':
      return upgradeWizardText('codeSharedPrefixMismatch', language);
    case 'shared_prefix_confirmation_required':
      return upgradeWizardText('codeSharedPrefixConfirmationRequired', language);
    case 'prefix_overlap_forbidden':
      return upgradeWizardText('codePrefixOverlapForbidden', language);
    case 'reserved_prefix_collision':
      return upgradeWizardText('codeReservedPrefixCollision', language);
    case 'upgrade_access_prefix_required':
      return upgradeWizardText('codeUpgradeAccessPrefixRequired', language);
    case 'upgrade_prefixes_already_committed':
      return upgradeWizardText('codeUpgradePrefixesAlreadyCommitted', language);
    case 'upgrade_restart_required':
      return upgradeWizardText('codeUpgradeRestartRequired', language);
    case 'routing_conflict':
      return upgradeWizardText('codeRoutingConflict', language);
    case 'routing_verification_failed':
      return upgradeWizardText('codeRoutingVerificationFailed', language);
    case 'upgrade_insufficient_disk_space':
      return upgradeWizardText('codeUpgradeDiskInsufficient', language);
    case 'upgrade_execution_busy':
      return upgradeWizardText('codeUpgradeExecutionBusy', language);
    case 'upgrade_execution_conflict':
      return upgradeWizardText('codeUpgradeExecutionConflict', language);
    case 'upgrade_execution_required':
      return upgradeWizardText('codeUpgradeExecutionRequired', language);
    case 'upgrade_execution_failed':
      return upgradeWizardText('codeUpgradeExecutionFailed', language);
    case 'upgrade_worker_unavailable':
      return upgradeWizardText('codeUpgradeWorkerUnavailable', language);
    case 'upgrade_activation_not_ready':
      return upgradeWizardText('codeUpgradeActivationNotReady', language);
    case 'upgrade_activation_timeout':
      return upgradeWizardText('codeUpgradeActivationTimeout', language);
    case 'upgrade_restart_disabled':
      return upgradeWizardText('codeUpgradeRestartDisabled', language);
    case 'upgrade_restart_failed':
      return upgradeWizardText('codeUpgradeRestartFailed', language);
    case 'upgrade_bootstrap_retired':
      return upgradeWizardText('codeUpgradeBootstrapRetired', language);
    case 'upgrade_target_ownership_failed':
      return upgradeWizardText('codeUpgradeTargetOwnershipFailed', language);
    case 'upgrade_preflight_blocked':
      return upgradeWizardText('codeUpgradePreflightBlocked', language);
    case 'upgrade_store_locked':
      return upgradeWizardText('codeUpgradeStoreLocked', language);
    case 'upgrade_store_permission_denied':
      return upgradeWizardText('codeUpgradeStorePermissionDenied', language);
    case 'upgrade_store_lock_invalid':
      return upgradeWizardText('codeUpgradeStoreLockInvalid', language);
    case 'upgrade_store_lock_failed':
      return upgradeWizardText('codeUpgradeStoreLockFailed', language);
    case 'upgrade_target_locked':
      return upgradeWizardText('codeUpgradeTargetLocked', language);
    case 'upgrade_target_modified':
      return upgradeWizardText('codeUpgradeTargetModified', language);
    case 'upgrade_source_changed':
      return upgradeWizardText('codeUpgradeSourceChanged', language);
    case 'upgrade_target_conflict':
      return upgradeWizardText('codeUpgradeTargetConflict', language);
    case 'upgrade_copy_in_v2_running':
      return upgradeWizardText('codeUpgradeCopyInV2Running', language);
    case 'upgrade_snapshot_failed':
      return upgradeWizardText('codeUpgradeSnapshotFailed', language);
    case 'upgrade_store_schema_outdated':
      return upgradeWizardText('codeUpgradeStoreSchemaOutdated', language);
    case 'upgrade_reconcile_mismatch':
      return upgradeWizardText('codeUpgradeReconcileMismatch', language);
    case 'upgrade_reconcile_target_incomplete':
      return upgradeWizardText('codeUpgradeReconcileTargetIncomplete', language);
    case 'upgrade_reconcile_not_copied_in':
      return upgradeWizardText('codeUpgradeReconcileNotCopiedIn', language);
    case 'upgrade_reconcile_stage_closed':
      return upgradeWizardText('codeUpgradeReconcileStageClosed', language);
    case 'upgrade_reconcile_record_incomplete':
      return upgradeWizardText('codeUpgradeReconcileRecordIncomplete', language);
    case 'upgrade_reconcile_nothing_compared':
      return upgradeWizardText('codeUpgradeReconcileNothingCompared', language);
    case 'upgrade_cpa_source_unavailable':
      return upgradeWizardText('codeUpgradeCpaSourceUnavailable', language);
    case 'upgrade_cpa_source_missing':
      return upgradeWizardText('codeUpgradeCpaSourceMissing', language);
    case 'upgrade_cpa_config_invalid':
      return upgradeWizardText('codeUpgradeCpaConfigInvalid', language);
    case 'upgrade_cpa_version_required':
      return upgradeWizardText('codeUpgradeCpaVersionRequired', language);
    case 'upgrade_cpa_version_unsupported':
      return upgradeWizardText('codeUpgradeCpaVersionUnsupported', language);
    case 'upgrade_cpa_client_keys_missing':
      return upgradeWizardText('codeUpgradeCpaClientKeysMissing', language);
    case 'upgrade_cpa_plugin_choice_required':
      return upgradeWizardText('codeUpgradeCpaPluginChoiceRequired', language);
    case 'upgrade_cpa_stage_conflict':
      return upgradeWizardText('codeUpgradeCpaStageConflict', language);
    case 'upgrade_cpa_destination_unready':
      return upgradeWizardText('codeUpgradeCpaDestinationUnready', language);
    case 'upgrade_cpa_import_unproven':
      return upgradeWizardText('codeUpgradeCpaImportUnproven', language);
    case 'upgrade_cpa_import_credential_conflict':
      return upgradeWizardText('codeUpgradeCpaImportCredentialConflict', language);
    case 'upgrade_cpa_import_verify_failed':
      return upgradeWizardText('codeUpgradeCpaImportVerifyFailed', language);
    case 'upgrade_cpa_import_upload_failed':
      return upgradeWizardText('codeUpgradeCpaImportUploadFailed', language);
    case 'upgrade_cpa_import_readback_failed':
      return upgradeWizardText('codeUpgradeCpaImportReadbackFailed', language);
    case 'upgrade_cpa_import_unavailable':
      return upgradeWizardText('codeUpgradeCpaImportUnavailable', language);
    case 'upgrade_cpa_source_locked':
      return upgradeWizardText('codeUpgradeCpaSourceLocked', language);
    case 'upgrade_cpa_source_root_mismatch':
      return upgradeWizardText('codeUpgradeCpaSourceRootMismatch', language);
    case 'upgrade_cpa_destination_request_changed':
      return upgradeWizardText('codeUpgradeCpaDestinationRequestChanged', language);
    case 'upgrade_cpa_import_target_foreign':
      return upgradeWizardText('codeUpgradeCpaImportTargetForeign', language);
    case 'upgrade_cpa_import_target_unreachable':
      return upgradeWizardText('codeUpgradeCpaImportTargetUnreachable', language);
    case 'upgrade_cpa_connection_conflict':
      return upgradeWizardText('codeUpgradeCpaConnectionConflict', language);
    case 'upgrade_cpa_destination_key_required':
      return upgradeWizardText('codeUpgradeCpaDestinationKeyRequired', language);
    case 'upgrade_external_connection_required':
      return upgradeWizardText('codeUpgradeExternalConnectionRequired', language);
    case 'external_cpa_version_unsupported':
      return upgradeWizardText('codeExternalCpaVersionUnsupported', language);
    case 'external_cpa_config_document_invalid':
      return upgradeWizardText('codeExternalCpaConfigDocumentInvalid', language);
    case 'external_management_key_rejected':
    case 'external_management_rejected':
      return upgradeWizardText('codeExternalManagementKeyRejected', language);
    case 'external_target_moved':
      return upgradeWizardText('codeExternalTargetMoved', language);
    case 'external_cpa_authority_unavailable':
      return upgradeWizardText('codeExternalCpaAuthorityUnavailable', language);
    case 'upgrade_external_connect_not_applicable':
      return upgradeWizardText('codeUpgradeExternalConnectNotApplicable', language);
    case 'upgrade_external_connect_v2_running':
      return upgradeWizardText('codeUpgradeExternalConnectV2Running', language);
    case 'external_target_unavailable':
      return upgradeWizardText('codeExternalTargetUnavailable', language);
    case 'upgrade_external_connect_conflict':
      return upgradeWizardText('codeUpgradeExternalConnectConflict', language);
    case 'upgrade_source_already_v2':
      return upgradeWizardText('codeUpgradeSourceAlreadyV2', language);
    case 'upgrade_target_layout_mismatch':
      return upgradeWizardText('codeUpgradeTargetLayoutMismatch', language);
    case 'upgrade_source_version_undeclared':
      return upgradeWizardText('codeUpgradeSourceVersionUndeclared', language);
    case 'upgrade_execution_canceled':
      return upgradeWizardText('codeUpgradeExecutionCanceled', language);
    case 'upgrade_v2_running':
      return upgradeWizardText('codeUpgradeV2Running', language);
    case 'upgrade_store_unavailable':
      return upgradeWizardText('codeUpgradeStoreUnavailable', language);
    case 'upgrade_verification_failed':
    case 'upgrade_verify_incomplete':
      return upgradeWizardText('codeUpgradeVerificationFailed', language);
    case 'database_unavailable':
      return upgradeWizardText('codeDatabaseUnavailable', language);
    case 'upgrade_migrate_not_copied_in':
      return upgradeWizardText('codeUpgradeMigrateNotCopiedIn', language);
    default:
      return upgradeWizardText('codeUnknown', language);
  }
}

// An unknown stage is shown verbatim by the caller; this returns '' so the
// caller never renders a guessed label.
export function stageText(stage: string, language = fullWebLanguage()): string {
  switch (stage) {
    case 'preflight':
      return upgradeWizardText('stagePreflight', language);
    case 'copy_in':
      return upgradeWizardText('stageCopyIn', language);
    case 'reconcile':
      return upgradeWizardText('stageReconcile', language);
    case 'cpa_import':
      return upgradeWizardText('stageCpaImport', language);
    case 'external_connect':
      return upgradeWizardText('stageExternalConnect', language);
    case 'verify':
      return upgradeWizardText('stageVerify', language);
    case 'complete':
      return upgradeWizardText('stageComplete', language);
    case 'failed':
      return upgradeWizardText('stageFailed', language);
    case 'rolled_back':
      return upgradeWizardText('stageRolledBack', language);
    default:
      return '';
  }
}

export function domainText(domain: string, language = fullWebLanguage()): string {
  switch (domain) {
    case 'source_copy':
      return upgradeWizardText('domainSourceCopy', language);
    case 'usage_events':
      return upgradeWizardText('domainUsageEvents', language);
    case 'retained_projection':
      return upgradeWizardText('domainRetainedProjection', language);
    case 'pricing':
      return upgradeWizardText('domainPricing', language);
    case 'coverage':
      return upgradeWizardText('domainCoverage', language);
    case 'identity':
      return upgradeWizardText('domainIdentity', language);
    case 'cpa_config':
      return upgradeWizardText('domainCpaConfig', language);
    default:
      return domain;
  }
}

export function nextActionText(action: string, language = fullWebLanguage()): string {
  return action ? stageText(action, language) : '';
}

// The reconciliation list travels as a bounded window with its own total. These
// two sentences keep the recorded total and the shown length separate, so a cut
// list can never read as the whole history.
export function reconciliationTotalText(total: number, language = fullWebLanguage()): string {
  return upgradeWizardText('resultReconciliationTotal', language).replace('{count}', String(total));
}

export function reconciliationBoundText(shown: number, language = fullWebLanguage()): string {
  return upgradeWizardText('resultReconciliationBound', language).replace('{shown}', String(shown));
}

export function upgradeExecutionText(
  key: UpgradeExecutionKey,
  language = fullWebLanguage()
): string {
  return translateWithInstance(fullWebI18n, `upgrade_wizard.execution.${key}`, language);
}
