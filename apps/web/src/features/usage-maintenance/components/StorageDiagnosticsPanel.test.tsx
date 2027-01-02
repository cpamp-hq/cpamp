(globalThis as typeof globalThis & { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT =
  true;

import { act, create, type ReactTestInstance, type ReactTestRenderer } from 'react-test-renderer';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import {
  usageServiceApi,
  type UsageServiceApiError,
  type UsageStorageDiagnosticsEnvelope,
  type UsageStorageDiagnosticsReport,
} from '@/services/api/usageService';

const makeApiError = (message: string, status: number, code?: string): UsageServiceApiError => {
  const err = new Error(message) as UsageServiceApiError;
  err.status = status;
  if (code) err.code = code;
  return err;
};
import { StorageDiagnosticsPanel } from './StorageDiagnosticsPanel';

vi.mock('react-i18next', () => ({
  useTranslation: () => ({
    t: (key: string, params?: Record<string, unknown>) => {
      if (key === 'usage_maintenance.storage_diag.unknown_value') return '—';
      if (params && typeof params.defaultValue === 'string') return params.defaultValue;
      return params ? `${key}:${JSON.stringify(params)}` : key;
    },
    i18n: { language: 'en' },
  }),
}));

const sampleReport = (
  overrides: Partial<UsageStorageDiagnosticsReport> = {}
): UsageStorageDiagnosticsReport => ({
  scan_id: 'scan-001',
  status: 'complete',
  source: 'live',
  started_at_ms: 1700000000000,
  completed_at_ms: 1700000000250,
  duration_ms: 250,
  scope: {
    sqlite_files_inspected: true,
    sqlite_pages_inspected: true,
    dbstat_inspected: true,
    archives_inspected: true,
    scanned_objects: 3,
    total_objects: 3,
    scanned_archive_files: 2,
  },
  sqlite_files: {
    status: 'complete',
    allocation_supported: true,
    main_db: {
      present: true,
      logical_bytes: 1024 * 1024,
      allocated_bytes: 1024 * 1024,
      status: 'ok',
    },
    wal: {
      present: true,
      logical_bytes: 128 * 1024,
      allocated_bytes: 128 * 1024,
      status: 'ok',
    },
    shm: {
      present: true,
      logical_bytes: 32 * 1024,
      allocated_bytes: 32 * 1024,
      status: 'ok',
    },
    total_logical_bytes: 1184 * 1024,
    total_allocated_bytes: 1184 * 1024,
  },
  sqlite_pages: {
    status: 'complete',
    page_size: 4096,
    page_count: 256,
    freelist_count: 16,
    logical_page_bytes: 1024 * 1024,
    used_pages: 240,
    used_page_bytes: 960 * 1024,
    reusable_free_bytes: 64 * 1024,
    unattributed_page_bytes: 8 * 1024,
  },
  dbstat: {
    status: 'complete',
    available: true,
    total_object_count: 3,
    scanned_object_count: 3,
    skipped_object_count: 0,
    truncated: false,
    attributed_pages: 238,
    attributed_bytes: 952 * 1024,
    payload_bytes: 800 * 1024,
    unused_bytes: 120 * 1024,
    data_split: {
      raw_events_bytes: 600 * 1024,
      derived_data_bytes: 300 * 1024,
      other_operational_bytes: 52 * 1024,
      attributed_total_bytes: 952 * 1024,
    },
    by_kind: [
      {
        kind: 'table',
        object_count: 1,
        page_count: 150,
        total_bytes: 600 * 1024,
        payload_bytes: 520 * 1024,
        unused_bytes: 60 * 1024,
      },
      {
        kind: 'fts_shadow',
        object_count: 1,
        page_count: 75,
        total_bytes: 300 * 1024,
        payload_bytes: 240 * 1024,
        unused_bytes: 50 * 1024,
      },
      {
        kind: 'index',
        object_count: 1,
        page_count: 13,
        total_bytes: 52 * 1024,
        payload_bytes: 40 * 1024,
        unused_bytes: 10 * 1024,
      },
    ],
    categories: [
      {
        category: 'raw_usage_events',
        data_role: 'raw',
        object_count: 1,
        page_count: 150,
        total_bytes: 600 * 1024,
        table_bytes: 600 * 1024,
        index_bytes: 0,
        auto_index_bytes: 0,
        fts_bytes: 0,
        payload_bytes: 520 * 1024,
        unused_bytes: 60 * 1024,
        share_of_attributed_percent: 63.0,
      },
      {
        category: 'fts_search',
        data_role: 'derived',
        object_count: 1,
        page_count: 75,
        total_bytes: 300 * 1024,
        table_bytes: 0,
        index_bytes: 0,
        auto_index_bytes: 0,
        fts_bytes: 300 * 1024,
        payload_bytes: 240 * 1024,
        unused_bytes: 50 * 1024,
        share_of_attributed_percent: 31.5,
      },
      {
        category: 'other_unclassified',
        data_role: 'operational',
        object_count: 1,
        page_count: 13,
        total_bytes: 52 * 1024,
        table_bytes: 0,
        index_bytes: 52 * 1024,
        auto_index_bytes: 0,
        fts_bytes: 0,
        payload_bytes: 40 * 1024,
        unused_bytes: 10 * 1024,
        share_of_attributed_percent: 5.5,
      },
    ],
    objects: [
      {
        name: 'usage_events',
        kind: 'table',
        owner_table: 'usage_events',
        category: 'raw_usage_events',
        data_role: 'raw',
        page_count: 150,
        total_bytes: 600 * 1024,
        payload_bytes: 520 * 1024,
        unused_bytes: 60 * 1024,
      },
      {
        name: 'usage_monitoring_event_search_v1_data',
        kind: 'fts_shadow',
        owner_table: 'usage_monitoring_event_search_v1',
        category: 'fts_search',
        data_role: 'derived',
        page_count: 75,
        total_bytes: 300 * 1024,
        payload_bytes: 240 * 1024,
        unused_bytes: 50 * 1024,
      },
      {
        name: 'idx_custom_notes_body',
        kind: 'index',
        owner_table: 'custom_notes',
        category: 'other_unclassified',
        data_role: 'operational',
        page_count: 13,
        total_bytes: 52 * 1024,
        payload_bytes: 40 * 1024,
        unused_bytes: 10 * 1024,
      },
    ],
  },
  archives: {
    status: 'complete',
    configured: true,
    directory_exists: true,
    allocation_supported: true,
    managed_file_count: 2,
    manifest_file_count: 1,
    segment_file_count: 1,
    temp_file_count: 0,
    other_file_count: 0,
    skipped_entry_count: 0,
    truncated: false,
    total_logical_bytes: 256 * 1024,
    total_allocated_bytes: 256 * 1024,
    temp_logical_bytes: 0,
    recorded_run_count: 1,
    recorded_deleted_event_count: 500,
    recorded_compressed_bytes: 250 * 1024,
    recorded_uncompressed_bytes: 1500 * 1024,
    by_status: [
      {
        status: 'completed',
        run_count: 1,
        file_count: 2,
        logical_bytes: 256 * 1024,
        allocated_bytes: 256 * 1024,
      },
    ],
  },
  totals: {
    sqlite_files_logical_bytes: 1184 * 1024,
    sqlite_files_allocated_bytes: 1184 * 1024,
    archive_files_logical_bytes: 256 * 1024,
    archive_files_allocated_bytes: 256 * 1024,
    combined_logical_bytes: 1440 * 1024,
    combined_allocated_bytes: 1440 * 1024,
    coverage_scope: 'sqlite_and_archives',
    combined_scope_complete: true,
  },
  ...overrides,
});

const collectText = (node: ReactTestInstance | string): string => {
  if (typeof node === 'string') return node;
  return node.children.map((child) => collectText(child as ReactTestInstance | string)).join(' ');
};

const flushMicrotasks = async () => {
  await act(async () => {
    await Promise.resolve();
    await Promise.resolve();
  });
};

describe('StorageDiagnosticsPanel', () => {
  let renderer: ReactTestRenderer | null = null;

  beforeEach(() => {
    vi.restoreAllMocks();
  });

  afterEach(async () => {
    if (renderer) {
      await act(async () => {
        renderer?.unmount();
      });
      renderer = null;
    }
  });

  it('loads only lightweight snapshot on mount and runs deep scan only when triggered', async () => {
    const getSpy = vi
      .spyOn(usageServiceApi, 'getStorageDiagnostics')
      .mockResolvedValue({ supported: true, in_progress: false, last_report: null });
    const scanSpy = vi
      .spyOn(usageServiceApi, 'runStorageDiagnosticsScan')
      .mockResolvedValue(sampleReport());

    await act(async () => {
      renderer = create(
        <StorageDiagnosticsPanel
          managerBase="http://127.0.0.1:18317"
          managementKey="cmp_admin_key"
          formatTimestamp={(ms) => (ms ? `ts:${ms}` : '—')}
        />
      );
    });
    await flushMicrotasks();

    expect(getSpy).toHaveBeenCalledTimes(1);
    expect(scanSpy).not.toHaveBeenCalled();
    expect(renderer!.root.findByProps({ 'data-testid': 'storage-diag-empty' })).toBeTruthy();

    const runBtn = renderer!.root.findByProps({ 'data-testid': 'storage-diag-run-btn' });
    await act(async () => {
      runBtn.props.onClick();
    });
    await flushMicrotasks();

    expect(scanSpy).toHaveBeenCalledTimes(1);
    const reportNode = renderer!.root.findByProps({ 'data-testid': 'storage-diag-report' });
    const text = collectText(reportNode);
    expect(text).toContain('usage_events');
    expect(text).toContain('usage_monitoring_event_search_v1_data');
    expect(text).toContain('idx_custom_notes_body');

    // Filter objects by clicking a category row
    const categoryButtons = renderer!.root.findAll(
      (node) =>
        node.type === 'button' &&
        (collectText(node).includes('fts_search') ||
          collectText(node).includes('usage_maintenance.storage_diag.categories.fts_search'))
    );
    expect(categoryButtons.length).toBeGreaterThan(0);
    await act(async () => {
      categoryButtons[0].props.onClick();
    });
    const objectsTable = renderer!.root.findByProps({ 'data-testid': 'storage-diag-objects-table' });
    const filteredText = collectText(objectsTable);
    expect(filteredText).toContain('usage_monitoring_event_search_v1_data');
    expect(filteredText).not.toContain('usage_events');
  });

  it('preserves previous cached report during in-flight scan and supports cancel', async () => {
    const cached = sampleReport({ scan_id: 'cached-1', source: 'cached' });
    const envelope: UsageStorageDiagnosticsEnvelope = {
      supported: true,
      in_progress: false,
      last_report: cached,
    };
    vi.spyOn(usageServiceApi, 'getStorageDiagnostics').mockResolvedValue(envelope);

    vi.spyOn(usageServiceApi, 'runStorageDiagnosticsScan').mockImplementation(
      (_base, _key, signal) =>
        new Promise<UsageStorageDiagnosticsReport>((_resolve, reject) => {
          signal?.addEventListener('abort', () => {
            const abortErr = new Error('aborted');
            abortErr.name = 'AbortError';
            reject(abortErr);
          });
        })
    );
    const cancelSpy = vi
      .spyOn(usageServiceApi, 'cancelStorageDiagnosticsScan')
      .mockResolvedValue({ cancelled: true, in_progress: false, scan_id: 'live-2' });

    await act(async () => {
      renderer = create(
        <StorageDiagnosticsPanel
          managerBase="http://127.0.0.1:18317"
          managementKey="cmp_admin_key"
          formatTimestamp={(ms) => (ms ? `ts:${ms}` : '—')}
        />
      );
    });
    await flushMicrotasks();

    expect(renderer!.root.findByProps({ 'data-testid': 'storage-diag-report' })).toBeTruthy();

    await act(async () => {
      renderer!.root.findByProps({ 'data-testid': 'storage-diag-run-btn' }).props.onClick();
    });
    expect(
      renderer!.root.findByProps({ 'data-testid': 'storage-diag-scanning-banner' })
    ).toBeTruthy();
    // Previous cached report remains mounted during scan
    expect(renderer!.root.findByProps({ 'data-testid': 'storage-diag-report' })).toBeTruthy();

    await act(async () => {
      renderer!.root.findByProps({ 'data-testid': 'storage-diag-cancel-btn' }).props.onClick();
    });
    await flushMicrotasks();

    // Self-initiated scan cancels via bound HTTP AbortController without issuing an
    // unbound POST /cancel that could race against a newly admitted scan.
    expect(cancelSpy).not.toHaveBeenCalled();
    expect(renderer!.root.findByProps({ 'data-testid': 'storage-diag-notice-banner' })).toBeTruthy();
    expect(renderer!.root.findByProps({ 'data-testid': 'storage-diag-report' })).toBeTruthy();
  });

  it('binds cancel to running_scan_id and offers manual refresh when observing an external scan', async () => {
    const getSpy = vi
      .spyOn(usageServiceApi, 'getStorageDiagnostics')
      .mockResolvedValueOnce({
        supported: true,
        in_progress: true,
        running_scan_id: 'scan-ext-99',
        last_report: null,
      })
      .mockResolvedValueOnce({
        supported: true,
        in_progress: false,
        last_report: sampleReport({ scan_id: 'scan-ext-99', source: 'cached' }),
      });
    const cancelSpy = vi
      .spyOn(usageServiceApi, 'cancelStorageDiagnosticsScan')
      .mockResolvedValueOnce({ cancelled: false, in_progress: true, scan_id: 'scan-ext-100' })
      .mockResolvedValueOnce({ cancelled: true, in_progress: false, scan_id: 'scan-ext-100' });

    await act(async () => {
      renderer = create(
        <StorageDiagnosticsPanel
          managerBase="http://127.0.0.1:18317"
          managementKey="cmp_admin_key"
          formatTimestamp={(ms) => (ms ? `ts:${ms}` : '—')}
        />
      );
    });
    await flushMicrotasks();

    expect(renderer!.root.findByProps({ 'data-testid': 'storage-diag-refresh-btn' })).toBeTruthy();

    // First cancel observes server mismatch (new scan-ext-100 active) -> preserves Refresh & rebinds scan_id
    await act(async () => {
      renderer!.root.findByProps({ 'data-testid': 'storage-diag-cancel-btn' }).props.onClick();
    });
    await flushMicrotasks();
    expect(cancelSpy).toHaveBeenNthCalledWith(1, 'http://127.0.0.1:18317', 'cmp_admin_key', 'scan-ext-99');
    expect(renderer!.root.findByProps({ 'data-testid': 'storage-diag-refresh-btn' })).toBeTruthy();

    // Second cancel sends the rebound scan_id 'scan-ext-100'
    await act(async () => {
      renderer!.root.findByProps({ 'data-testid': 'storage-diag-cancel-btn' }).props.onClick();
    });
    await flushMicrotasks();
    expect(cancelSpy).toHaveBeenNthCalledWith(2, 'http://127.0.0.1:18317', 'cmp_admin_key', 'scan-ext-100');
    expect(getSpy).toHaveBeenCalledTimes(1);
  });

  it('degrades cleanly on old Manager Server (404) and unauthorized (401)', async () => {
    vi.spyOn(usageServiceApi, 'getStorageDiagnostics').mockRejectedValue(
      makeApiError('Not Found', 404)
    );

    await act(async () => {
      renderer = create(
        <StorageDiagnosticsPanel managerBase="http://127.0.0.1:18317" formatTimestamp={() => '—'} />
      );
    });
    await flushMicrotasks();

    expect(renderer!.root.findByProps({ 'data-testid': 'storage-diag-unsupported' })).toBeTruthy();
    expect(
      renderer!.root.findByProps({ 'data-testid': 'storage-diag-run-btn' }).props.disabled
    ).toBe(true);

    await act(async () => {
      renderer?.unmount();
    });
    renderer = null;

    vi.spyOn(usageServiceApi, 'getStorageDiagnostics').mockRejectedValue(
      makeApiError('Unauthorized', 401)
    );
    await act(async () => {
      renderer = create(
        <StorageDiagnosticsPanel managerBase="http://127.0.0.1:18317" formatTimestamp={() => '—'} />
      );
    });
    await flushMicrotasks();
    expect(renderer!.root.findByProps({ 'data-testid': 'storage-diag-unauthorized' })).toBeTruthy();
  });

  it('distinguishes unknown null metrics from genuine zero and handles dbstat unavailable', async () => {
    const degraded = sampleReport({
      status: 'partial',
      warnings: [{ section: 'dbstat', code: 'dbstat_not_compiled' }],
      dbstat: {
        status: 'unavailable',
        available: false,
        reason_code: 'dbstat_not_compiled',
        total_object_count: 0,
        scanned_object_count: 0,
        skipped_object_count: 0,
        truncated: false,
        attributed_pages: 0,
        attributed_bytes: 0,
        payload_bytes: 0,
        unused_bytes: 0,
        by_kind: [],
        categories: [],
        objects: [],
      },
      archives: {
        status: 'unavailable',
        reason_code: 'archive_directory_unreadable',
        configured: true,
        directory_exists: true,
        allocation_supported: false,
        managed_file_count: null,
        manifest_file_count: null,
        segment_file_count: null,
        temp_file_count: null,
        other_file_count: null,
        skipped_entry_count: 0,
        truncated: false,
        total_logical_bytes: null,
        temp_logical_bytes: null,
        recorded_run_count: 0,
        recorded_deleted_event_count: 0,
        recorded_compressed_bytes: 0,
        recorded_uncompressed_bytes: 0,
        by_status: [],
      },
      totals: {
        sqlite_files_logical_bytes: 0,
        archive_files_logical_bytes: null,
        combined_logical_bytes: null,
        coverage_scope: 'sqlite_only',
        combined_scope_complete: false,
      },
    });
    vi.spyOn(usageServiceApi, 'getStorageDiagnostics').mockResolvedValue({
      supported: true,
      in_progress: false,
      last_report: degraded,
    });

    await act(async () => {
      renderer = create(
        <StorageDiagnosticsPanel
          managerBase="http://127.0.0.1:18317"
          managementKey="cmp_admin_key"
          formatTimestamp={() => '—'}
        />
      );
    });
    await flushMicrotasks();

    expect(
      renderer!.root.findByProps({ 'data-testid': 'storage-diag-dbstat-unavailable' })
    ).toBeTruthy();
    const totalsText = collectText(
      renderer!.root.findByProps({ 'data-testid': 'storage-diag-totals' })
    );
    expect(totalsText).toContain('0 B');
    expect(totalsText).toContain('—');
  });

  it('orders delayed refresh and cancel responses so a stale refresh cannot clobber a newer cancel', async () => {
    let resolveDeferredRefresh: ((v: UsageStorageDiagnosticsEnvelope) => void) | undefined;
    vi.spyOn(usageServiceApi, 'getStorageDiagnostics')
      .mockResolvedValueOnce({
        supported: true,
        in_progress: true,
        running_scan_id: 'scan-a',
        last_report: null,
      })
      .mockImplementationOnce(
        () =>
          new Promise<UsageStorageDiagnosticsEnvelope>((resolve) => {
            resolveDeferredRefresh = resolve;
          })
      );
    vi.spyOn(usageServiceApi, 'cancelStorageDiagnosticsScan').mockResolvedValueOnce({
      cancelled: true,
      in_progress: false,
      scan_id: 'scan-a',
    });

    await act(async () => {
      renderer = create(
        <StorageDiagnosticsPanel
          managerBase="http://127.0.0.1:18317"
          managementKey="cmp_admin_key"
          formatTimestamp={(ms) => (ms ? `ts:${ms}` : '—')}
        />
      );
    });
    await flushMicrotasks();

    // Start Refresh (gen N+1), then click Cancel (gen N+2) while Refresh is still pending.
    await act(async () => {
      renderer!.root.findByProps({ 'data-testid': 'storage-diag-refresh-btn' }).props.onClick();
    });
    await act(async () => {
      renderer!.root.findByProps({ 'data-testid': 'storage-diag-cancel-btn' }).props.onClick();
    });
    await flushMicrotasks();

    // Cancel settled (idle, Run button visible). Now stale Refresh resolves with scan-a still in_progress.
    expect(renderer!.root.findByProps({ 'data-testid': 'storage-diag-run-btn' })).toBeTruthy();
    await act(async () => {
      resolveDeferredRefresh?.({
        supported: true,
        in_progress: true,
        running_scan_id: 'scan-a',
        last_report: null,
      });
    });
    await flushMicrotasks();

    // Stale Refresh must be ignored; Run button remains visible and Refresh button stays hidden.
    expect(renderer!.root.findByProps({ 'data-testid': 'storage-diag-run-btn' })).toBeTruthy();
    expect(renderer!.root.findAllByProps({ 'data-testid': 'storage-diag-refresh-btn' })).toHaveLength(0);
  });

  it('clears cancelling before follow-up refresh when external cancel observes idle and refresh finds scan B', async () => {
    vi.spyOn(usageServiceApi, 'getStorageDiagnostics')
      .mockResolvedValueOnce({
        supported: true,
        in_progress: true,
        running_scan_id: 'scan-a',
        last_report: null,
      })
      .mockResolvedValueOnce({
        supported: true,
        in_progress: true,
        running_scan_id: 'scan-b',
        last_report: null,
      });
    vi.spyOn(usageServiceApi, 'cancelStorageDiagnosticsScan').mockResolvedValueOnce({
      cancelled: false,
      in_progress: false,
      scan_id: '',
    });

    await act(async () => {
      renderer = create(
        <StorageDiagnosticsPanel
          managerBase="http://127.0.0.1:18317"
          managementKey="cmp_admin_key"
          formatTimestamp={(ms) => (ms ? `ts:${ms}` : '—')}
        />
      );
    });
    await flushMicrotasks();

    // Cancel A observes idle ({cancelled:false,in_progress:false}) -> follow-up refresh observes scan-b.
    await act(async () => {
      renderer!.root.findByProps({ 'data-testid': 'storage-diag-cancel-btn' }).props.onClick();
    });
    await flushMicrotasks();

    // Both Refresh and Cancel buttons must remain enabled (cancelling cleared) and bound to scan-b.
    const refreshBtn = renderer!.root.findByProps({ 'data-testid': 'storage-diag-refresh-btn' });
    const cancelBtn = renderer!.root.findByProps({ 'data-testid': 'storage-diag-cancel-btn' });
    expect(refreshBtn.props.disabled).toBe(false);
    expect(cancelBtn.props.disabled).toBe(false);
  });

  it('reconciles live scan B when idle cancel interrupts an already-pending manual refresh', async () => {
    let resolveStaleRefresh: ((v: UsageStorageDiagnosticsEnvelope) => void) | undefined;
    const getSpy = vi
      .spyOn(usageServiceApi, 'getStorageDiagnostics')
      .mockResolvedValueOnce({
        supported: true,
        in_progress: true,
        running_scan_id: 'scan-a',
        last_report: null,
      })
      .mockImplementationOnce(
        () =>
          new Promise<UsageStorageDiagnosticsEnvelope>((resolve) => {
            resolveStaleRefresh = resolve;
          })
      )
      .mockResolvedValueOnce({
        supported: true,
        in_progress: true,
        running_scan_id: 'scan-b',
        last_report: null,
      });
    const cancelSpy = vi
      .spyOn(usageServiceApi, 'cancelStorageDiagnosticsScan')
      .mockResolvedValueOnce({
        cancelled: false,
        in_progress: false,
        scan_id: '',
      })
      .mockResolvedValueOnce({
        cancelled: true,
        in_progress: false,
        scan_id: 'scan-b',
      });

    await act(async () => {
      renderer = create(
        <StorageDiagnosticsPanel
          managerBase="http://127.0.0.1:18317"
          managementKey="cmp_admin_key"
          formatTimestamp={(ms) => (ms ? `ts:${ms}` : '—')}
        />
      );
    });
    await flushMicrotasks();

    // 1. User clicks Refresh (snapshotLoading=true, GET #2 stays pending).
    await act(async () => {
      renderer!.root.findByProps({ 'data-testid': 'storage-diag-refresh-btn' }).props.onClick();
    });

    // 2. While Refresh is still pending, user clicks Cancel -> idle response triggers GET #3 observing scan-b.
    await act(async () => {
      renderer!.root.findByProps({ 'data-testid': 'storage-diag-cancel-btn' }).props.onClick();
    });
    await flushMicrotasks();

    // 3. Stale GET #2 resolves late with idle -> must be ignored.
    await act(async () => {
      resolveStaleRefresh?.({
        supported: true,
        in_progress: false,
        last_report: null,
      });
    });
    await flushMicrotasks();

    expect(getSpy).toHaveBeenCalledTimes(3);
    const refreshBtn = renderer!.root.findByProps({ 'data-testid': 'storage-diag-refresh-btn' });
    const cancelBtn = renderer!.root.findByProps({ 'data-testid': 'storage-diag-cancel-btn' });
    expect(refreshBtn.props.disabled).toBe(false);
    expect(cancelBtn.props.disabled).toBe(false);

    // 4. Subsequent Cancel targets scan-b (proving UI bound cleanly to B).
    await act(async () => {
      cancelBtn.props.onClick();
    });
    await flushMicrotasks();
    expect(cancelSpy).toHaveBeenNthCalledWith(2, 'http://127.0.0.1:18317', 'cmp_admin_key', 'scan-b');
  });
});
