import type enLocale from './locales/en.json';
import { translateWithInstance } from './coordinator';
import { fullWebI18n, fullWebLanguage } from './fullweb';

export type BootstrapJourneyKey = keyof typeof enLocale.bootstrap_journey;

export function bootstrapJourneyText(
  key: BootstrapJourneyKey,
  language = fullWebLanguage()
): string {
  return translateWithInstance(fullWebI18n, `bootstrap_journey.${key}`, language);
}

export function bootstrapPrefixCodeText(
  code: string | undefined,
  language = fullWebLanguage()
): string | null {
  switch (code) {
    case 'invalid_access_prefix':
      return bootstrapJourneyText('prefixErrorInvalid', language);
    case 'inference_prefix_required':
      return bootstrapJourneyText('prefixErrorInferenceRequired', language);
    case 'external_inference_prefix_forbidden':
      return bootstrapJourneyText('prefixErrorExternalInferenceForbidden', language);
    case 'shared_prefix_mismatch':
      return bootstrapJourneyText('prefixErrorSharedMismatch', language);
    case 'shared_prefix_confirmation_required':
      return bootstrapJourneyText('prefixErrorSharedConfirmRequired', language);
    case 'prefix_overlap_forbidden':
      return bootstrapJourneyText('prefixErrorOverlapForbidden', language);
    case 'reserved_prefix_collision':
      return bootstrapJourneyText('prefixErrorReservedCollision', language);
    case 'routing_conflict':
      return bootstrapJourneyText('prefixErrorRoutingConflict', language);
    case 'routing_verification_failed':
      return bootstrapJourneyText('prefixErrorVerificationFailed', language);
    case 'inference_prefix_already_committed':
      return bootstrapJourneyText('prefixErrorAlreadyCommitted', language);
    default:
      return null;
  }
}
