import axios, { type AxiosResponse } from 'axios';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import {
  activateManagerSlot,
  deleteManagerStagedSlot,
  fetchManagerUpdateStatus,
  prepareManagerSlot,
  rollbackManagerSlot,
  uploadManagerSlot,
} from './managerUpdateApi';
import { EDGE_AUTH_SAME_ORIGIN_COOKIES_META_NAME } from '@/utils/edgeAuthCookies';

const response = (data: unknown, status = 200) => ({ data, status }) as AxiosResponse;

const statusDoc = {
  schema_version: 2,
  current_version: '2.0.0',
  deployment_variant: 'docker-full',
  can_apply_update: true,
  can_stage: true,
  can_activate: true,
  can_rollback: false,
  slots: [],
};

function stubBrowser(origin: string, metaContent: string | null) {
  vi.stubGlobal('window', { location: new URL(origin) });
  vi.stubGlobal('document', {
    querySelector: (selector: string) =>
      selector === `meta[name="${EDGE_AUTH_SAME_ORIGIN_COOKIES_META_NAME}"]` &&
      metaContent !== null
        ? { getAttribute: (name: string) => (name === 'content' ? metaContent : null) }
        : null,
  });
}

describe('managerUpdateApi edge-auth cookie opt-in', () => {
  const requestSpy = vi.spyOn(axios, 'request');

  beforeEach(() => {
    requestSpy.mockReset();
    stubBrowser('https://manager.test', null);
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    vi.unstubAllEnvs();
  });

  it('keeps withCredentials omitted when opt-in is off and preserves Bearer headers', async () => {
    requestSpy.mockResolvedValue(response(statusDoc));
    await fetchManagerUpdateStatus('https://manager.test/console/api/v2/cpamp', 'admin-secret');

    expect(requestSpy).toHaveBeenCalledOnce();
    expect(requestSpy.mock.calls[0]?.[0]).toMatchObject({
      url: 'https://manager.test/console/api/v2/cpamp/usage-service/updates',
      headers: { Authorization: 'Bearer admin-secret' },
    });
    expect(requestSpy.mock.calls[0]?.[0]).not.toHaveProperty('withCredentials');
  });

  it('attaches withCredentials only for exact same-origin targets when opt-in is enabled across all slot endpoints', async () => {
    stubBrowser('https://manager.test', 'true');

    requestSpy.mockResolvedValueOnce(response(statusDoc));
    await fetchManagerUpdateStatus('/console/api/v2/cpamp', 'admin-secret');
    expect(requestSpy.mock.calls[0]?.[0]).toMatchObject({
      withCredentials: true,
      headers: { Authorization: 'Bearer admin-secret' },
    });

    requestSpy.mockResolvedValueOnce(response(statusDoc));
    await prepareManagerSlot('/console/api/v2/cpamp', 'admin-secret', {
      version: '2.1.0',
      source: 'github',
    });
    expect(requestSpy.mock.calls[1]?.[0]).toMatchObject({ withCredentials: true });

    requestSpy.mockResolvedValueOnce(response(statusDoc));
    await uploadManagerSlot(
      '/console/api/v2/cpamp',
      'admin-secret',
      '2.1.0',
      new Blob(['tar.gz'])
    );
    expect(requestSpy.mock.calls[2]?.[0]).toMatchObject({ withCredentials: true });

    requestSpy.mockResolvedValueOnce(
      response({ accepted: true, target_version: '2.1.0', attempt_id: 'attempt-1' }, 202)
    );
    await activateManagerSlot('/console/api/v2/cpamp', 'admin-secret', '2.1.0', 'attempt-1');
    expect(requestSpy.mock.calls[3]?.[0]).toMatchObject({ withCredentials: true });

    requestSpy.mockResolvedValueOnce(
      response({ accepted: true, target_version: '2.0.0', attempt_id: 'attempt-2' }, 202)
    );
    await rollbackManagerSlot('/console/api/v2/cpamp', 'admin-secret', 'slot-a', 'attempt-2');
    expect(requestSpy.mock.calls[4]?.[0]).toMatchObject({ withCredentials: true });

    requestSpy.mockResolvedValueOnce(response(statusDoc));
    await deleteManagerStagedSlot('/console/api/v2/cpamp', 'admin-secret', '2.1.0');
    expect(requestSpy.mock.calls[5]?.[0]).toMatchObject({ withCredentials: true });

    requestSpy.mockResolvedValueOnce(response(statusDoc));
    await fetchManagerUpdateStatus('https://other-host.test/console/api/v2/cpamp', 'admin-secret');
    expect(requestSpy.mock.calls[6]?.[0]).not.toHaveProperty('withCredentials');
  });
});
