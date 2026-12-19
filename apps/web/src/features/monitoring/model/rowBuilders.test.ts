import { describe, expect, it } from 'vitest';
import { buildAccountRows } from './rowBuilders';
import type { MonitoringEventRow } from './types';

const eventRow = (overrides: Partial<MonitoringEventRow> = {}): MonitoringEventRow =>
  ({
    id: 'event-1',
    timestamp: '2026-08-24T00:00:00.000Z',
    timestampMs: Date.parse('2026-08-24T00:00:00.000Z'),
    dayKey: '2026-08-24',
    hourLabel: '00:00',
    model: 'gpt-5.4',
    endpoint: 'POST /v1/responses',
    endpointMethod: 'POST',
    endpointPath: '/v1/responses',
    sourceKey: 'source:key',
    source: 'source.json',
    sourceIdentity: 'source.json',
    sourceMasked: 'source.json',
    account: 'same@example.com',
    accountIdentity: 'same@example.com',
    accountMasked: 'sam***@example.com',
    authIndex: '-',
    authIndexIdentity: '',
    authIndexMasked: '-',
    authLabel: '-',
    authLabelIdentity: '',
    projectId: '-',
    apiKeyHash: '',
    apiKeyLabel: '-',
    apiKeyMasked: '-',
    provider: 'codex',
    providerIdentity: 'codex',
    planType: '-',
    channel: 'codex',
    channelHost: '-',
    channelDisabled: false,
    failed: false,
    statsIncluded: true,
    latencyMs: 100,
    ttftMs: null,
    tokensPerSecond: null,
    inputTokens: 1,
    outputTokens: 1,
    reasoningTokens: 0,
    cachedTokens: 0,
    cacheReadTokens: 0,
    cacheCreationTokens: 0,
    totalTokens: 2,
    totalCost: 0,
    taskKey: 'task-1',
    searchText: 'same@example.com',
    ...overrides,
  }) as MonitoringEventRow;

describe('buildAccountRows opaque source display fallback', () => {
  const validLowerHash = '0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef';
  const validMixedHash = '0123456789ABCDEF0123456789abcdef0123456789ABCDEF0123456789abcdef';

  it.each([
    `h:${validLowerHash}`,
    `h:${validMixedHash}`,
    'k:0123456789abcdef',
    'k:0123456789ABCDEF',
    'm:sk-1...cdef',
  ])('prefers single effective channel label over opaque usage source %s', (opaqueAccount) => {
    const [row] = buildAccountRows([
      eventRow({
        account: opaqueAccount,
        accountIdentity: opaqueAccount,
        accountMasked: opaqueAccount,
        source: opaqueAccount,
        sourceIdentity: opaqueAccount,
        sourceMasked: opaqueAccount,
        channel: 'OpenRouter Team',
      }),
    ]);

    expect(row.displayAccount).toBe('OpenRouter Team');
  });

  it('keeps the h:<sha256> account label when multiple distinct channels or no effective channel exist', () => {
    const hashedAccount = `h:${validLowerHash}`;

    const [multiChannelRow] = buildAccountRows([
      eventRow({
        id: 'event-1',
        account: hashedAccount,
        accountIdentity: hashedAccount,
        accountMasked: hashedAccount,
        source: hashedAccount,
        sourceIdentity: hashedAccount,
        sourceMasked: hashedAccount,
        channel: 'Relay Alpha',
      }),
      eventRow({
        id: 'event-2',
        account: hashedAccount,
        accountIdentity: hashedAccount,
        accountMasked: hashedAccount,
        source: hashedAccount,
        sourceIdentity: hashedAccount,
        sourceMasked: hashedAccount,
        channel: 'Relay Beta',
      }),
    ]);
    expect(multiChannelRow.displayAccount).toBe(hashedAccount);

    const [noChannelRow] = buildAccountRows([
      eventRow({
        account: hashedAccount,
        accountIdentity: hashedAccount,
        accountMasked: hashedAccount,
        source: hashedAccount,
        sourceIdentity: hashedAccount,
        sourceMasked: hashedAccount,
        channel: '-',
      }),
    ]);
    expect(noChannelRow.displayAccount).toBe(hashedAccount);
  });

  it('keeps non-opaque, malformed h:, and non-standard historical k: account labels even when a single channel exists', () => {
    const [emailRow] = buildAccountRows([
      eventRow({
        account: 'alice@example.com',
        accountIdentity: 'alice@example.com',
        channel: 'OpenRouter Team',
      }),
    ]);
    expect(emailRow.displayAccount).toBe('alice@example.com');

    const [malformedHashRow] = buildAccountRows([
      eventRow({
        account: 'h:not-a-64-char-hex',
        accountIdentity: 'h:not-a-64-char-hex',
        channel: 'OpenRouter Team',
      }),
    ]);
    expect(malformedHashRow.displayAccount).toBe('h:not-a-64-char-hex');

    const [nonStandardKeyRow] = buildAccountRows([
      eventRow({
        account: 'k:legacy-short',
        accountIdentity: 'k:legacy-short',
        channel: 'OpenRouter Team',
      }),
    ]);
    expect(nonStandardKeyRow.displayAccount).toBe('k:legacy-short');
  });
});
