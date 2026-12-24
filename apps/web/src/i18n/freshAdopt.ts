import type enLocale from './locales/en.json';
import { translateWithInstance } from './coordinator';
import { fullWebI18n } from './fullweb';

export type FreshAdoptCopyKey = keyof typeof enLocale.fresh_adopt.copy;

function lookupDynamicKey(section: 'resources' | 'reasons' | 'blockers', code: string): string {
  if (!code || code.includes('.') || code.includes(':')) {
    return '';
  }
  return translateWithInstance(fullWebI18n, `fresh_adopt.${section}.${code}`, undefined, {
    defaultValue: '',
    nsSeparator: false,
  });
}

/** adoptText reads one label, substituting `{name}` placeholders. */
export const adoptText = (
  key: FreshAdoptCopyKey,
  values?: Record<string, string | number>
): string => {
  let value = translateWithInstance(fullWebI18n, `fresh_adopt.copy.${key}`);
  for (const [name, replacement] of Object.entries(values ?? {}))
    value = value.split(`{${name}}`).join(String(replacement));
  return value;
};

/** adoptReasonText names one per-item reason, or the generic line. */
export const adoptReasonText = (code: string): string =>
  lookupDynamicKey('reasons', code) || adoptText('reasonFallback');

// Kinds and next steps are closed sets, so the page maps the record's word to its
// own sentence instead of rendering text the server wrote: a manual item's next
// step is the operator's work, and it is stated in their language.
const kindKeys: Record<string, FreshAdoptCopyKey> = {
  credential: 'kindCredential',
  config_leaf: 'kindConfigLeaf',
  config_family: 'kindConfigFamily',
  provider_section: 'kindProviderSection',
};
const guidanceKeys: Record<string, FreshAdoptCopyKey> = {
  credential: 'guidanceCredential',
  config_leaf: 'guidanceConfigLeaf',
  config_family: 'guidanceConfigFamily',
  provider_section: 'guidanceProviderSection',
};

/** adoptKindText names one recorded item kind. */
export const adoptKindText = (kind: string): string =>
  (kindKeys[kind] && adoptText(kindKeys[kind])) || kind;

// A reason that changes what the operator can do is part of the next step: a
// credential that exists only in the source process has no file to copy, and an
// item the record could not hold is the operator's to copy by hand.
const reasonGuidanceKeys: Record<string, FreshAdoptCopyKey> = {
  runtime_only_credential: 'guidanceRuntimeOnlyCredential',
  adoption_item_name_too_long: 'guidanceCredentialNameTooLong',
  adoption_inventory_too_large: 'guidanceCredentialInventoryExcess',
  identity_conflict: 'guidanceCredentialIdentityConflict',
  destination_refresh_token_diverged: 'guidanceCredentialRefreshTokenDiverged',
};

const unknownReasonGuidanceKeys: Record<string, FreshAdoptCopyKey> = {
  archive_scan_incomplete: 'guidanceUnknownArchiveIncomplete',
  archived_or_commented_settings: 'guidanceUnknownArchiveCandidates',
};

// A write that did not definitely land changes what the operator may do next, so
// it earns its own next step instead of the generic credential/config line.
const writeGuidanceKeys: Record<string, FreshAdoptCopyKey> = {
  apply_unknown: 'guidanceApplyUnknown',
  write_failed: 'guidanceApplyUnknown',
  destination_unavailable: 'guidanceWriteRetry',
  cpa_rejected: 'guidanceWriteRetry',
  readback_failed: 'guidanceWriteRetry',
  value_not_canonical: 'guidanceNotCanonical',
};

/** adoptGuidanceText is the operator's next step for one recorded item. */
export const adoptGuidanceText = (
  kind: string,
  reason = '',
  count = 0,
  item = ''
): string => {
  if (item === 'family:unknown-config') {
    const unknownKey = unknownReasonGuidanceKeys[reason] ?? 'guidanceUnknownConfig';
    return adoptText(unknownKey, { count });
  }
  const key =
    writeGuidanceKeys[reason] ??
    ((kind === 'credential' && reasonGuidanceKeys[reason]) || guidanceKeys[kind]);
  return key ? adoptText(key, { count }) : adoptText('guidanceFallback');
};

/** adoptBlockerText explains one strategy refusal. */
export const adoptBlockerText = (code: string | undefined): string =>
  (code && lookupDynamicKey('blockers', code)) || adoptText('failure');

/** adoptResourceText names one bounded inventory reference. */
export const adoptResourceText = (ref: string): string =>
  lookupDynamicKey('resources', ref) || ref;
