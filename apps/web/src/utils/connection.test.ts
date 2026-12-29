import { describe, expect, it } from 'vitest';
import {
  computeApiUrl,
  DEFAULT_DOCKER_CPA_BASE_URL,
  normalizeApiBase,
  resolveDefaultCPAConnectionBase,
} from './connection';

describe('resolveDefaultCPAConnectionBase', () => {
  it('uses the explicit environment default first', () => {
    expect(
      resolveDefaultCPAConnectionBase({
        hostedByUsageService: true,
        currentBase: 'http://panel.local:18317',
        envDefault: 'cpa.local:8317',
      })
    ).toBe('http://cpa.local:8317');
  });

  it('uses the Docker host default when the panel is hosted by Usage Service', () => {
    expect(
      resolveDefaultCPAConnectionBase({
        hostedByUsageService: true,
        currentBase: 'http://panel.local:18317',
        envDefault: '',
      })
    ).toBe(DEFAULT_DOCKER_CPA_BASE_URL);
  });

  it('keeps the current base for regular CPA-hosted panels', () => {
    expect(
      resolveDefaultCPAConnectionBase({
        hostedByUsageService: false,
        currentBase: 'http://cpa.local:8317/',
        envDefault: '',
      })
    ).toBe('http://cpa.local:8317');
  });
});

describe('connection base normalization', () => {
  it('accepts loopback, bracketed IPv6, and custom prefix paths', () => {
    expect(normalizeApiBase('http://127.0.0.1:8317')).toBe('http://127.0.0.1:8317');
    expect(computeApiUrl('http://127.0.0.1:8317')).toBe('http://127.0.0.1:8317/v0/management');
    expect(normalizeApiBase('http://[::1]:8317')).toBe('http://[::1]:8317');
    expect(computeApiUrl('http://[::1]:8317')).toBe('http://[::1]:8317/v0/management');
    expect(normalizeApiBase('https://proxy.example.com/prefix/v0/management')).toBe(
      'https://proxy.example.com/prefix'
    );
    expect(computeApiUrl('https://proxy.example.com/prefix/v0/management')).toBe(
      'https://proxy.example.com/prefix/v0/management'
    );
  });

  it('rejects protocol-relative, backslash, query, and hash characters in bases', () => {
    for (const candidate of [
      '//evil.com',
      '/\\evil.com',
      '\\evil.com',
      '\\\\evil.com',
      '\\/evil.com',
      '  /\\evil.com/v0/management  ',
      '/prefix\\evil',
      '/prefix?a=1',
      '/prefix#frag',
      '/v0/management?a=1',
      'http://127.0.0.1:8317\\evil',
      'https://manager.example/control/api/v2/settings?x=/api/v2/cpamp',
      'https://manager.example/control/api/v2/settings#x=/api/v2/cpamp',
      'http://cpa:8317/other?x=',
      'http://cpa:8317/other#frag',
    ]) {
      expect(normalizeApiBase(candidate), candidate).toBe('');
      expect(computeApiUrl(candidate), candidate).toBe('');
    }
  });
});
