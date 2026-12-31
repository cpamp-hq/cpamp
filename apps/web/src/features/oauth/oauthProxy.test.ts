import { describe, expect, it } from 'vitest';
import {
  areOAuthProxyUrlsEquivalent,
  extractCredentialProxyUrl,
  extractSafeOAuthErrorDetail,
  hasOAuthProxyCredentials,
  maskOAuthProxyUrl,
  sanitizeOAuthErrorMessage,
  validateOAuthProxyUrl,
} from './oauthProxy';

describe('oauthProxy helpers', () => {
  it('validates supported proxy URLs and rejects direct, unsupported schemes, missing socks5 ports, and paths/queries', () => {
    expect(validateOAuthProxyUrl('')).toEqual({ ok: true, normalized: '' });
    expect(validateOAuthProxyUrl('   ')).toEqual({ ok: true, normalized: '' });
    expect(validateOAuthProxyUrl('  http://127.0.0.1:7890  ')).toEqual({
      ok: true,
      normalized: 'http://127.0.0.1:7890',
    });
    expect(validateOAuthProxyUrl('https://proxy.example')).toEqual({
      ok: true,
      normalized: 'https://proxy.example',
    });
    expect(validateOAuthProxyUrl('socks5://alice:s3cr3t@hk.proxy.example:1080')).toEqual({
      ok: true,
      normalized: 'socks5://alice:s3cr3t@hk.proxy.example:1080',
    });
    expect(validateOAuthProxyUrl('socks5h://[::1]:1080')).toEqual({
      ok: true,
      normalized: 'socks5h://[::1]:1080',
    });

    expect(validateOAuthProxyUrl('direct')).toEqual({
      ok: false,
      errorKey: 'auth_login.proxy_error_direct_unsupported',
    });
    expect(validateOAuthProxyUrl('DIRECT')).toEqual({
      ok: false,
      errorKey: 'auth_login.proxy_error_direct_unsupported',
    });
    expect(validateOAuthProxyUrl('ftp://proxy.example:21')).toEqual({
      ok: false,
      errorKey: 'auth_login.proxy_error_scheme',
    });
    expect(validateOAuthProxyUrl('socks5://hk.proxy.example')).toEqual({
      ok: false,
      errorKey: 'auth_login.proxy_error_socks_port_required',
    });
    expect(validateOAuthProxyUrl('http://proxy.example:70000')).toEqual({
      ok: false,
      errorKey: 'auth_login.proxy_error_port',
    });
    expect(validateOAuthProxyUrl('http://proxy.example:')).toEqual({
      ok: false,
      errorKey: 'auth_login.proxy_error_invalid',
    });
    expect(validateOAuthProxyUrl('http://proxy.example:8080/subpath')).toEqual({
      ok: false,
      errorKey: 'auth_login.proxy_error_invalid',
    });
    expect(validateOAuthProxyUrl('http://proxy.example:8080?x=1')).toEqual({
      ok: false,
      errorKey: 'auth_login.proxy_error_invalid',
    });
    expect(validateOAuthProxyUrl('http://proxy.example:8080#frag')).toEqual({
      ok: false,
      errorKey: 'auth_login.proxy_error_invalid',
    });
  });

  it('detects inline credentials and masks them completely for display', () => {
    expect(hasOAuthProxyCredentials('http://127.0.0.1:7890')).toBe(false);
    expect(hasOAuthProxyCredentials('socks5://alice:top-secret@hk.proxy.example:1080')).toBe(true);
    expect(maskOAuthProxyUrl('socks5://alice:top-secret@hk.proxy.example:1080')).toBe(
      'socks5://hk.proxy.example:1080'
    );
    expect(maskOAuthProxyUrl('http://user@jp.proxy.example:8080/')).toBe(
      'http://jp.proxy.example:8080'
    );
    expect(maskOAuthProxyUrl('')).toBe('');
  });

  it('compares proxy URLs canonically while preserving credential differences', () => {
    expect(
      areOAuthProxyUrlsEquivalent('HTTP://HK.Proxy.Example:8080/', 'http://hk.proxy.example:8080')
    ).toBe(true);
    expect(areOAuthProxyUrlsEquivalent('', '   ')).toBe(true);
    expect(
      areOAuthProxyUrlsEquivalent(
        'socks5://alice:pass1@hk.proxy.example:1080',
        'socks5://alice:pass2@hk.proxy.example:1080'
      )
    ).toBe(false);
  });

  it('extracts proxy_url deterministically from credential JSON objects and indexed arrays', () => {
    expect(extractCredentialProxyUrl('{"proxy_url":"socks5://hk:1080"}')).toEqual({
      found: true,
      proxyUrl: 'socks5://hk:1080',
    });
    expect(extractCredentialProxyUrl('{"email":"a@example.com"}')).toEqual({
      found: true,
      proxyUrl: '',
    });
    expect(
      extractCredentialProxyUrl(
        '[{"auth_index":"0","proxy_url":"http://p0:8080"},{"auth_index":"1","proxy_url":"http://p1:8080"}]',
        '1'
      )
    ).toEqual({
      found: true,
      proxyUrl: 'http://p1:8080',
    });
    expect(
      extractCredentialProxyUrl('[{"proxy_url":"http://p0:8080"}]', '0')
    ).toEqual({ found: false });
    expect(
      extractCredentialProxyUrl('[{"proxy_url":"http://p0:8080"}]', undefined)
    ).toEqual({ found: false });
    expect(extractCredentialProxyUrl('not-json')).toEqual({ found: false });
  });

  it('sanitizes raw proxy credentials including separately echoed secrets and extracts safe error details', () => {
    expect(
      sanitizeOAuthErrorMessage(
        'dial proxy socks5://alice:s3cr3t@hk.proxy.example:1080 failed',
        'socks5://alice:s3cr3t@hk.proxy.example:1080'
      )
    ).toBe('dial proxy socks5://hk.proxy.example:1080 failed');
    expect(
      sanitizeOAuthErrorMessage(
        'proxy auth failed for password p@ss!word',
        'socks5://alice:p%40ss!word@hk.proxy.example:1080'
      )
    ).toBe('proxy auth failed for password ***');
    expect(
      sanitizeOAuthErrorMessage('upstream error via http://bob:pw99@eu.proxy.example:8080')
    ).toBe('upstream error via http://eu.proxy.example:8080');
    expect(extractSafeOAuthErrorDetail({ status: 405, message: 'secret' })).toBe('HTTP 405');
    expect(extractSafeOAuthErrorDetail({ code: 'ECONNREFUSED', message: 'secret' })).toBe(
      'ECONNREFUSED'
    );
    expect(extractSafeOAuthErrorDetail(new Error('arbitrary prose'))).toBe('');
  });
});
