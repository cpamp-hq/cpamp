import type { LabKind, LabLifecycle, LabRuntimeState } from './types';

export const LABS_GITHUB_ISSUES_NEW_URL = 'https://github.com/cpamp-hq/cpamp/issues/new';

const MAX_REASON_LENGTH = 160;
const MAX_URL_BODY_LENGTH = 1800;

export interface LabFeedbackTemplateInput {
  readonly featureId: string;
  readonly featureName: string;
  readonly lifecycle: LabLifecycle;
  readonly kind: LabKind;
  readonly supported: boolean;
  readonly enabled: boolean;
  readonly configured: boolean;
  readonly effective: boolean;
  readonly reason?: string;
  readonly runtimeState?: LabRuntimeState;
  readonly appVersion?: string;
  readonly language?: string;
}

export interface LabFeedbackTemplate {
  readonly title: string;
  readonly body: string;
  readonly issueUrl: string;
}

/**
 * Redacts credentials, URLs with embedded auth/hosts, and secret-like tokens
 * so manually copied feedback templates never carry sensitive material.
 */
export function sanitizeFeedbackText(raw: string | undefined): string {
  if (!raw) return '';
  let text = raw
    .replace(/[\r\n\t]+/g, ' ')
    .replace(/https?:\/\/\S+/gi, '[redacted-url]')
    .replace(/\b(?:Bearer|Basic|Fresh)\s+[A-Za-z0-9._~+/=-]+/gi, '[redacted-auth]')
    .replace(/\b(?:cmp_admin|sk|pk|ghp|gho|glpat|xox[baprs])_[A-Za-z0-9_-]{8,}\b/gi, '[redacted-token]')
    .replace(/\b[A-Za-z0-9_-]{32,}\b/g, '[redacted-token]')
    .trim();

  if (text.length > MAX_REASON_LENGTH) {
    text = `${text.slice(0, MAX_REASON_LENGTH - 1)}…`;
  }
  return text;
}

/**
 * Generates a manually triggered, sanitized GitHub Issue template for a Lab feature.
 * Never includes feature config payloads, credentials, host URLs, or logs.
 */
export function buildLabFeedbackTemplate(input: LabFeedbackTemplateInput): LabFeedbackTemplate {
  const safeFeatureId = input.featureId.replace(/[^a-z0-9_-]/gi, '');
  const safeName = sanitizeFeedbackText(input.featureName) || safeFeatureId;
  const safeReason = sanitizeFeedbackText(input.reason);
  const safeVersion = sanitizeFeedbackText(input.appVersion) || 'unknown';
  const safeLanguage = sanitizeFeedbackText(input.language) || 'unknown';

  const title = `[Labs] ${safeFeatureId}: <brief summary>`;

  const metadataLines = [
    `- Feature ID: \`${safeFeatureId}\``,
    `- Feature Name: ${safeName}`,
    `- Lifecycle: \`${input.lifecycle}\``,
    `- Kind: \`${input.kind}\``,
    `- Status: supported=\`${input.supported}\`, enabled=\`${input.enabled}\`, configured=\`${input.configured}\`, effective=\`${input.effective}\``,
    ...(input.runtimeState ? [`- Runtime State: \`${input.runtimeState}\``] : []),
    ...(safeReason ? [`- Reason: ${safeReason}`] : []),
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
    '<!-- Describe what you observed. Do not paste API keys, admin keys, proxy passwords, or raw logs. -->',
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
