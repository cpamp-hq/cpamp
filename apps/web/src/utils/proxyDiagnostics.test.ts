import { describe, expect, it } from 'vitest';
import {
  SafeProxyFailureError,
  createSafeProxyError,
  formatSafeProxyError,
  formatSafeProxyFailure,
  hasProxyUrlCredentials,
  isCredentialBearingProxyContext,
  isSafeProxyFailureError,
  isTimeoutErrorCode,
  readSafeErrorCode,
  readSafeErrorStatus,
  readSafeHttpStatus,
} from './proxyDiagnostics';

const SENTINEL = 'STUB_SENTINEL_CRED_VALUE';

describe('proxyDiagnostics', () => {
  it.each([
    [`http://user:${SENTINEL}@proxy.example:8080`, true],
    [`https://user:${SENTINEL}@proxy.example:8443`, true],
    [`socks5://user:${SENTINEL}@proxy.example:1080`, true],
    [`socks5h://:${SENTINEL}@proxy.example:1080`, true],
    ['http://user@proxy.example:8080', true],
    [`user:${SENTINEL}@proxy.example:8080`, true],
    [`//user:${SENTINEL}@proxy.example:8080`, true],
    [`socks5://user:p@ss@${SENTINEL}.example:1080`, true],
    [`http://user:${SENTINEL}\\@proxy.example:8080`, true],
    ['http://proxy.example:8080/path?email=a@b.example', false],
    ['http://proxy.example:8080', false],
    ['socks5h://[::1]:1080', false],
    ['direct', false],
    ['DIRECT', false],
    ['', false],
    ['   ', false],
    [undefined, false],
    [null, false],
  ])('classifies proxy URL credentials for %s as %s', (input, expected) => {
    expect(hasProxyUrlCredentials(input)).toBe(expected);
  });

  it('tracks passed and inherited credential-bearing proxy contexts', () => {
    const credProxy = `http://user:${SENTINEL}@proxy.example:8080`;
    expect(isCredentialBearingProxyContext(credProxy, '')).toBe(true);
    expect(isCredentialBearingProxyContext('', credProxy)).toBe(true);
    expect(isCredentialBearingProxyContext(undefined, undefined, credProxy)).toBe(true);
    expect(isCredentialBearingProxyContext('direct', credProxy)).toBe(false);
    expect(isCredentialBearingProxyContext('http://clean.example:8080', credProxy)).toBe(false);
    expect(isCredentialBearingProxyContext('', 'http://clean.example:8080')).toBe(false);
  });

  it('keeps only safe integer HTTP statuses and allowlisted transport codes', () => {
    expect(readSafeHttpStatus(407)).toBe(407);
    expect(readSafeHttpStatus(0)).toBeUndefined();
    expect(readSafeHttpStatus(999)).toBeUndefined();
    expect(readSafeHttpStatus('407')).toBeUndefined();

    const unsafe = {
      status: '407',
      statusCode: 502,
      code: `ERR_${SENTINEL}`,
      message: `dial failed via http://user:${SENTINEL}@proxy.example:8080`,
      details: { secret: SENTINEL },
      cause: new Error(SENTINEL),
    };
    expect(readSafeErrorStatus(unsafe)).toBe(502);
    expect(readSafeErrorCode(unsafe)).toBeUndefined();
    expect(readSafeErrorCode({ code: 'econnaborted' })).toBe('ECONNABORTED');
    expect(readSafeErrorCode({ code: 'constructor' })).toBeUndefined();
    expect(isTimeoutErrorCode({ code: 'ECONNABORTED' })).toBe(true);
    expect(isTimeoutErrorCode({ code: 'ETIMEDOUT' })).toBe(true);
    expect(isTimeoutErrorCode(new Error(`timeout via ${SENTINEL}`))).toBe(false);
  });

  it('formats and constructs bounded safe failures without downstream text or cause', () => {
    expect(
      formatSafeProxyFailure({ statusCode: 407, code: `CODE_${SENTINEL}`, fallback: 'Fallback' })
    ).toBe('HTTP 407');
    expect(
      formatSafeProxyFailure({ statusCode: 0, code: 'ECONNREFUSED', fallback: 'Fallback' })
    ).toBe('Fallback (ECONNREFUSED)');
    expect(
      formatSafeProxyFailure({ statusCode: 0, code: SENTINEL, fallback: 'Fallback' })
    ).toBe('Fallback');

    const rawError = Object.assign(new Error(`proxyconnect ${SENTINEL}`), {
      code: 'ECONNREFUSED',
      details: SENTINEL,
      cause: new Error(SENTINEL),
    });
    expect(formatSafeProxyError(rawError, 'Fallback')).toBe('Fallback (ECONNREFUSED)');

    const safeError = createSafeProxyError({
      status: 407,
      code: SENTINEL,
      fallback: 'Fallback',
    });
    expect(safeError).toBeInstanceOf(SafeProxyFailureError);
    expect(isSafeProxyFailureError(safeError)).toBe(true);
    expect(safeError.message).toBe('HTTP 407');
    expect(safeError.status).toBe(407);
    expect(safeError.code).toBeUndefined();
    expect('cause' in safeError).toBe(false);
    expect(safeError.message).not.toContain(SENTINEL);
  });
});
