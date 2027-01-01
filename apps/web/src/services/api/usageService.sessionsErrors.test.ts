import axios, { AxiosError, AxiosHeaders } from 'axios';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { monitoringAnalyticsApi, type UsageServiceApiError } from './usageService';

const axiosHttpError = (status: number, data: unknown) =>
  new AxiosError(
    `Request failed with status code ${status}`,
    status >= 500 ? 'ERR_BAD_RESPONSE' : 'ERR_BAD_REQUEST',
    undefined,
    undefined,
    {
      data,
      status,
      statusText: 'Error',
      headers: {},
      config: { headers: new AxiosHeaders() },
    }
  );

describe('monitoringAnalyticsApi session & rhythm error code mapping', () => {
  afterEach(() => {
    vi.restoreAllMocks();
  });

  it.each([
    [400, 'invalid_session_request'],
    [400, 'session_query_budget_exceeded'],
    [503, 'session_index_preparing'],
    [409, 'session_snapshot_expired'],
  ] as const)(
    'preserves backend session/rhythm error code %s (%i) through toUsageServiceApiError',
    async (status, code) => {
      vi.spyOn(axios, 'post').mockRejectedValueOnce(
        axiosHttpError(status, { error: code, code, message: 'backend detail' })
      );

      let caught: UsageServiceApiError | undefined;
      try {
        await monitoringAnalyticsApi.getAnalyticsSessionDetail('https://manager.test', 'admin-key', {
          session_ref: 'ref-expired',
          section: 'requests',
          scope_mode: 'window',
        });
      } catch (err) {
        caught = err as UsageServiceApiError;
      }

      expect(caught).toBeDefined();
      expect(caught?.status).toBe(status);
      expect(caught?.code).toBe(code);
    }
  );

  it('preserves session_query_budget_exceeded on rhythm active_sessions requests', async () => {
    vi.spyOn(axios, 'post').mockRejectedValueOnce(
      axiosHttpError(400, { code: 'session_query_budget_exceeded', error: 'window too wide' })
    );

    let caught: UsageServiceApiError | undefined;
    try {
      await monitoringAnalyticsApi.getAnalyticsRhythm('https://manager.test', 'admin-key', {
        mode: 'active_sessions',
        from_ms: 1,
        to_ms: 2,
        granularity: 'hour',
        timezone: 'UTC',
      });
    } catch (err) {
      caught = err as UsageServiceApiError;
    }

    expect(caught?.status).toBe(400);
    expect(caught?.code).toBe('session_query_budget_exceeded');
  });
});
