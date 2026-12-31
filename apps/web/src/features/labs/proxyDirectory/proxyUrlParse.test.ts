import { describe, expect, it } from 'vitest';
import type { ProxyDirectoryItem } from './types';
import {
  buildDisplayProxyUrl,
  buildFullProxyUrl,
  extractTags,
  hasEndpointChanged,
  hasInlineCredentials,
  matchesProxyDirectoryQuery,
  normalizeHostInput,
  parsePortInput,
  parseProxyUrlDraft,
  resolveErrorCodeMessageKey,
  resolveProbeErrorMessageKey,
} from './proxyUrlParse';

function makeItem(overrides: Partial<ProxyDirectoryItem> = {}): ProxyDirectoryItem {
  return {
    id: 'p1',
    name: 'US West Residential',
    display_url: 'socks5h://proxy.us.example:1080',
    scheme: 'socks5h',
    host: 'proxy.us.example',
    port: 1080,
    has_credentials: false,
    global_compatible: true,
    enabled: true,
    tags: ['us', 'residential'],
    note: 'primary egress',
    fallback_group: 'na-west',
    updated_at_ms: 1735000000000,
    ...overrides,
  };
}

describe('proxyUrlParse', () => {
  it('parses valid proxy URLs including default ports, IPv6, and encoded credentials', () => {
    expect(parseProxyUrlDraft('http://proxy.example:80')).toEqual({
      ok: true,
      value: {
        scheme: 'http',
        host: 'proxy.example',
        port: '80',
        hasCredentials: false,
        username: '',
        password: '',
      },
    });

    expect(parseProxyUrlDraft('https://PROXY.EXAMPLE:443')).toEqual({
      ok: true,
      value: {
        scheme: 'https',
        host: 'proxy.example',
        port: '443',
        hasCredentials: false,
        username: '',
        password: '',
      },
    });

    expect(parseProxyUrlDraft('socks5h://user%40org:p%3Ass%2F1@[2001:DB8::1]:1080')).toEqual({
      ok: true,
      value: {
        scheme: 'socks5h',
        host: '2001:db8::1',
        port: '1080',
        hasCredentials: true,
        username: 'user@org',
        password: 'p:ss/1',
      },
    });
  });

  it('rejects invalid URLs without echoing pasted secrets or raw input', () => {
    const secret = 'SUPER_SECRET_PASS_999';
    const cases: Array<[string, string]> = [
      ['   ', 'labs.proxy_directory.validation.paste_empty'],
      [`ftp://alice:${secret}@host:21`, 'labs.proxy_directory.validation.invalid_scheme'],
      [`http://alice:${secret}@host:8080/path`, 'labs.proxy_directory.validation.invalid_url'],
      [`http://alice:${secret}@host:8080?q=1`, 'labs.proxy_directory.validation.invalid_url'],
      [`http://alice:${secret}@host:8080#frag`, 'labs.proxy_directory.validation.invalid_url'],
      [`http://alice:${secret}@host:8080\\x`, 'labs.proxy_directory.validation.invalid_url'],
      [`http://alice:${secret}@host\n:8080`, 'labs.proxy_directory.validation.invalid_url'],
      [`http://alice:${secret}@host:0`, 'labs.proxy_directory.validation.invalid_port'],
      [`http://alice:${secret}@host:70000`, 'labs.proxy_directory.validation.invalid_port'],
      [`http://alice:${secret}@host`, 'labs.proxy_directory.validation.invalid_port'],
      [`http://:${secret}@host:8080`, 'labs.proxy_directory.validation.username_required_for_password'],
      ['http://%ZZ:abc@host:8080', 'labs.proxy_directory.validation.invalid_url'],
    ];

    for (const [input, expectedKey] of cases) {
      const result = parseProxyUrlDraft(input);
      expect(result.ok).toBe(false);
      if (!result.ok) {
        expect(result.errorKey).toBe(expectedKey);
        expect(result.errorKey).not.toContain(secret);
      }
    }
  });

  it('normalizes hosts, validates ports, and detects endpoint changes', () => {
    expect(normalizeHostInput('[::1]')).toBe('::1');
    expect(normalizeHostInput('Proxy.Example.Com')).toBe('proxy.example.com');
    expect(normalizeHostInput('user:pass@host')).toBeNull();
    expect(normalizeHostInput('host:8080')).toBeNull();
    expect(parsePortInput('1')).toBe(1);
    expect(parsePortInput('65535')).toBe(65535);
    expect(parsePortInput('0')).toBeNull();
    expect(parsePortInput('65536')).toBeNull();
    expect(parsePortInput('80a')).toBeNull();

    const item = makeItem({ scheme: 'socks5', host: '::1', port: 1080 });
    expect(hasEndpointChanged(item, { scheme: 'socks5', host: '::1', port: 1080 })).toBe(false);
    expect(hasEndpointChanged(item, { scheme: 'socks5h', host: '::1', port: 1080 })).toBe(true);
    expect(hasEndpointChanged(item, { scheme: 'socks5', host: '::2', port: 1080 })).toBe(true);
    expect(hasEndpointChanged(item, { scheme: 'socks5', host: '::1', port: 1081 })).toBe(true);
  });

  it('formats display/full URLs and detects inline credentials for masking', () => {
    expect(buildDisplayProxyUrl('socks5', '::1', 1080)).toBe('socks5://[::1]:1080');
    expect(
      buildFullProxyUrl({
        scheme: 'http',
        host: 'proxy.example',
        port: 8080,
        username: 'a@b',
        password: 'p:w',
      })
    ).toBe('http://a%40b:p%3Aw@proxy.example:8080');

    expect(hasInlineCredentials('http://proxy.example:8080')).toBe(false);
    expect(hasInlineCredentials('direct')).toBe(false);
    expect(hasInlineCredentials('http://user:pass@proxy.example:8080')).toBe(true);
    expect(hasInlineCredentials('socks5://user@')).toBe(true);
  });

  it('deduplicates tags, matches search fields, and maps only known error codes', () => {
    expect(extractTags('us, US,  residential \n backup,')).toEqual(['us', 'residential', 'backup']);

    const item = makeItem();
    expect(matchesProxyDirectoryQuery(item, 'west')).toBe(true);
    expect(matchesProxyDirectoryQuery(item, 'proxy.us.example:1080')).toBe(true);
    expect(matchesProxyDirectoryQuery(item, 'residential')).toBe(true);
    expect(matchesProxyDirectoryQuery(item, 'egress')).toBe(true);
    expect(matchesProxyDirectoryQuery(item, 'na-west')).toBe(true);
    expect(matchesProxyDirectoryQuery(item, 'nonexistent')).toBe(false);

    expect(resolveErrorCodeMessageKey('lab_revision_conflict', 'fallback')).toBe(
      'labs.proxy_directory.errors.lab_revision_conflict'
    );
    expect(resolveErrorCodeMessageKey('proxy_directory_test_busy', 'fallback')).toBe(
      'labs.proxy_directory.errors.proxy_directory_test_busy'
    );
    expect(resolveErrorCodeMessageKey('secret_raw_text', 'fallback')).toBe('fallback');
    expect(resolveErrorCodeMessageKey('__proto__', 'fallback')).toBe('fallback');

    expect(resolveProbeErrorMessageKey('authentication_failed')).toBe(
      'labs.proxy_directory.probe_errors.authentication_failed'
    );
    expect(resolveProbeErrorMessageKey('something_else')).toBe(
      'labs.proxy_directory.probe_errors.unknown'
    );
  });
});
