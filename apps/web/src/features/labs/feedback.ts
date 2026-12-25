import type { LabKind, LabLifecycle, LabRuntimeState } from './types';

export const LABS_GITHUB_ISSUES_NEW_URL = 'https://github.com/cpamp-hq/cpamp/issues/new';

const MAX_SAFE_FIELD_LENGTH = 80;
const MAX_URL_BODY_LENGTH = 1800;

export type LabFeedbackStatusSummary =
  | 'effective'
  | 'disabled'
  | 'unsupported'
  | 'unconfigured'
  | 'blocked';

export interface LabFeedbackTemplateInput {
  readonly featureId: string;
  readonly featureName: string;
  readonly lifecycle: LabLifecycle;
  readonly kind: LabKind;
  readonly supported: boolean;
  readonly enabled: boolean;
  readonly configured: boolean;
  readonly effective: boolean;
  readonly runtimeState?: LabRuntimeState;
  readonly appVersion?: string;
  readonly language?: string;
}

export interface LabFeedbackTemplate {
  readonly title: string;
  readonly body: string;
  readonly issueUrl: string;
}

export function deriveFeedbackStatusSummary(input: {
  supported: boolean;
  enabled: boolean;
  configured: boolean;
  effective: boolean;
}): LabFeedbackStatusSummary {
  if (!input.supported) return 'unsupported';
  if (input.effective) return 'effective';
  if (!input.enabled) return 'disabled';
  if (!input.configured) return 'unconfigured';
  return 'blocked';
}

/**
 * Redacts scheme URLs (http/https/socks5/etc.), auth headers, and secret-like
 * tokens so manually copied feedback metadata stays strictly sanitized.
 */
export function sanitizeFeedbackText(raw: string | undefined): string {
  if (!raw) return '';
  let text = raw
    .replace(/[\r\n\t]+/g, ' ')
    .replace(/\b[a-z][a-z0-9+.-]*:\/\/\S+/gi, '[redacted-url]')
    .replace(/\b(?:Bearer|Basic|Fresh)\s+[A-Za-z0-9._~+/=-]+/gi, '[redacted-auth]')
    .replace(/\b(?:cmp_admin|sk|pk|ghp|gho|glpat|xox[baprs])_[A-Za-z0-9_-]{8,}\b/gi, '[redacted-token]')
    .replace(/\b[A-Za-z0-9_-]{32,}\b/g, '[redacted-token]')
    .trim();

  if (text.length > MAX_SAFE_FIELD_LENGTH) {
    text = `${text.slice(0, MAX_SAFE_FIELD_LENGTH - 1)}…`;
  }
  return text;
}

/**
 * Generates a manually triggered, sanitized GitHub Issue template for a Lab feature.
 * Uses only closed-enum status metadata and sanitized app identifiers; never includes
 * free-form backend diagnostics, feature config payloads, credentials, hostnames, or logs.
 */
export function buildLabFeedbackTemplate(input: LabFeedbackTemplateInput): LabFeedbackTemplate {
  const safeFeatureId = input.featureId.replace(/[^a-z0-9_-]/gi, '');
  const safeName = sanitizeFeedbackText(input.featureName) || safeFeatureId;
  const safeVersion = sanitizeFeedbackText(input.appVersion) || 'unknown';
  const safeLanguage = sanitizeFeedbackText(input.language) || 'unknown';
  const statusSummary = deriveFeedbackStatusSummary(input);

  const title = `[Labs] ${safeFeatureId}: <brief summary>`;

  const metadataLines = [
    `- Feature ID: \`${safeFeatureId}\``,
    `- Feature Name: ${safeName}`,
    `- Lifecycle: \`${input.lifecycle}\``,
    `- Kind: \`${input.kind}\``,
    `- Status Summary: \`${statusSummary}\``,
    `- Flags: supported=\`${input.supported}\`, enabled=\`${input.enabled}\`, configured=\`${input.configured}\`, effective=\`${input.effective}\``,
    ...(input.runtimeState ? [`- Runtime State: \`${input.runtimeState}\``] : []),
    `- CPAMP Version: \`${safeVersion}\``,
    `- UI Language: \`${safeLanguage}\``,
  ];

  const body = [
    '## Lab Feature Context (Sanitized)',
    '',
    ...metadataLines,
    '',
    '## What Happened',
    '',
    '<!-- Describe what you observed. Do not paste API keys, admin keys, proxy passwords, internal hostnames, or raw logs. -->',
    '',
    '## Expected Behavior',
    '',
    '<!-- Describe what you expected instead. -->',
    '',
    '## Reproduction Steps',
    '',
    '1. ',
    '2. ',
  ].join('\n');

  const urlBody =
    body.length > MAX_URL_BODY_LENGTH
      ? `${body.slice(0, MAX_URL_BODY_LENGTH - 3)}...`
      : body;

  const params = new URLSearchParams({
    title,
    body: urlBody,
  });

  return {
    title,
    body,
    issueUrl: `${LABS_GITHUB_ISSUES_NEW_URL}?${params.toString()}`,
  };
}
