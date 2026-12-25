import type enLocale from './locales/en.json';
import { translateWithInstance } from './coordinator';
import { fullWebI18n } from './fullweb';

export type FreshExternalKey = keyof typeof enLocale.fresh_external;

export function externalWorkspaceText(key: FreshExternalKey): string {
  return translateWithInstance(fullWebI18n, `fresh_external.${key}`);
}

// blockedReasonText names why the Collector refused to start. The Manager
// reports a stable code, never a sentence for a person: a known code reads as
// its cause, and one this Console does not know still reads as an explanation
// instead of the wire word.
export function blockedReasonText(reason: string | undefined): string {
  switch (reason) {
    case 'usage_collection_authority_unavailable':
      return externalWorkspaceText('usageBlockedAuthority');
    case 'usage_collector_unavailable':
      return externalWorkspaceText('usageBlockedCollector');
    case 'usage_statistics_disabled':
      return externalWorkspaceText('usageBlockedStatistics');
    case 'usage_monitoring_disabled':
      return externalWorkspaceText('usageBlockedMonitoring');
    case 'external_cpa_authority_unavailable':
      return externalWorkspaceText('usageBlockedExternalAuthority');
    default:
      return externalWorkspaceText('usageBlockedUnknown');
  }
}

// collectorStateText names the Collector phase the Manager reports. The raw value
// is a Manager phase name, never something to show a person: an unknown one reads
// as unknown rather than as the wire word.
export function collectorStateText(collector: string | undefined): string {
  switch (collector) {
    case 'running':
      return externalWorkspaceText('usageCollectorRunning');
    case 'starting':
      return externalWorkspaceText('usageCollectorStarting');
    case 'stopped':
      return externalWorkspaceText('usageCollectorStopped');
    case 'error':
      return externalWorkspaceText('usageCollectorError');
    default:
      return externalWorkspaceText('usageCollectorUnknown');
  }
}

// versionSupportText names the class the Manager proved for the observed CPA
// version. The three classes are the whole contract: a version is either proven
// to speak the written surface, proven not to, or not proven at all.
export function versionSupportText(support: string | undefined): string {
  switch (support) {
    case 'supported':
      return externalWorkspaceText('supportSupported');
    case 'unsupported':
      return externalWorkspaceText('supportUnsupported');
    default:
      return externalWorkspaceText('supportUnknown');
  }
}

// The strategy refusals an External setup can receive, each with the cause it
// names. `management_safe_read_unavailable` is the Manager's only "no safe read
// came back" code, so its sentence lists what to check instead of claiming the
// address did not answer; an address that answered without the v8 management
// interface is `owner_upgrade_required` and keeps its own sentence.
const setupBlockers: Record<string, FreshExternalKey> = {
  management_connection_invalid: 'setupBlockerConnectionInvalid',
  management_authentication_rejected: 'setupBlockerKeyRejected',
  management_safe_read_unavailable: 'setupBlockerUnreachable',
  owner_upgrade_required: 'setupBlockerManagementUnavailable',
  management_v8_config_invalid: 'setupBlockerConfigUnreadable',
  required_v8_profile_qualification_required: 'setupBlockerQualification',
  fresh_strategy_owner_conflict: 'setupBlockerOwnerConflict',
  management_secret_storage_unavailable: 'setupBlockerStorage',
  // The Manager's guarded Connect External refusals. Its JSON carries an English
  // `Action` sentence beside each code; the browser keeps the code and names the
  // recovery in the operator's own language instead of rendering that text.
  embedded_supervisor_status_unavailable: 'setupBlockerSupervisorUnavailable',
  embedded_runtime_start_unresolved: 'setupBlockerRuntimeStartUnresolved',
  embedded_runtime_not_stopped: 'setupBlockerRuntimeNotStopped',
  embedded_runtime_recovery_unverified: 'setupBlockerRuntimeRecoveryUnverified',
};

// externalSetupBlockerKey names the sentence for a code this module knows, and
// leaves every other refusal `undefined` so the caller can show its own generic
// message rather than a guess about the cause. The caller renders the key, so a
// language switch still retranslates the message that is on screen.
export function externalSetupBlockerKey(code: string | undefined): FreshExternalKey | undefined {
  return code ? setupBlockers[code] : undefined;
}
