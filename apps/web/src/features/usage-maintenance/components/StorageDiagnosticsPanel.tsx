import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { Button } from '@/components/ui/Button';
import { EmptyState } from '@/components/ui/EmptyState';
import { SegmentedTabs, type SegmentedTabItem } from '@/components/ui/SegmentedTabs';
import {
  getUsageServiceErrorCode,
  usageServiceApi,
  type UsageServiceApiError,
  type UsageStorageDiagnosticsReport,
} from '@/services/api/usageService';
import { formatFileSize } from '@/utils/format';
import {
  formatKnownBytes,
  resolveKnownNonNegativeNumber,
  sortAndFilterStorageObjects,
  type StorageObjectKindFilter,
  type StorageObjectSortDirection,
  type StorageObjectSortField,
} from '../usageMaintenanceModel';
import styles from '../UsageMaintenancePage.module.scss';

export interface StorageDiagnosticsPanelProps {
  managerBase: string;
  managementKey?: string;
  formatTimestamp: (timestampMs?: number | null) => string;
}

const MAX_VISIBLE_OBJECTS_DEFAULT = 25;

const isAbortError = (err: unknown): boolean => {
  if (!err || typeof err !== 'object') return false;
  const record = err as { name?: string; code?: string };
  return record.name === 'AbortError' || record.name === 'CanceledError' || record.code === 'ERR_CANCELED';
};

const getErrorStatus = (err: unknown): number | undefined => {
  if (!err || typeof err !== 'object') return undefined;
  const status = (err as UsageServiceApiError).status;
  return typeof status === 'number' ? status : undefined;
};

const statusToneClass = (status: string): string => {
  switch (status) {
    case 'complete':
      return styles.statusSuccess;
    case 'partial':
    case 'timeout':
    case 'cancelled':
      return styles.statusWarning;
    case 'unavailable':
      return styles.statusNeutral;
    case 'failed':
      return styles.statusDanger;
    default:
      return styles.statusInfo;
  }
};

export function StorageDiagnosticsPanel({
  managerBase,
  managementKey,
  formatTimestamp,
}: StorageDiagnosticsPanelProps) {
  const { t } = useTranslation();

  const normalizedManagerBase = useMemo(
    () => managerBase.trim().replace(/\/+$/, ''),
    [managerBase]
  );

  const [snapshotLoading, setSnapshotLoading] = useState(false);
  const [scanning, setScanning] = useState(false);
  const [serverInProgress, setServerInProgress] = useState(false);
  const [observedScanId, setObservedScanId] = useState('');
  const [cancelling, setCancelling] = useState(false);
  const [unsupported, setUnsupported] = useState(false);
  const [unauthorized, setUnauthorized] = useState(false);
  const [report, setReport] = useState<UsageStorageDiagnosticsReport | null>(null);
  const [transientNotice, setTransientNotice] = useState<{
    tone: 'warning' | 'danger' | 'info';
    text: string;
  } | null>(null);

  const [kindFilter, setKindFilter] = useState<StorageObjectKindFilter>('all');
  const [categoryFilter, setCategoryFilter] = useState<string | null>(null);
  const [sortField, setSortField] = useState<StorageObjectSortField>('total_bytes');
  const [sortDir, setSortDir] = useState<StorageObjectSortDirection>('desc');
  const [showAllObjects, setShowAllObjects] = useState(false);

  const generationRef = useRef(0);
  const scanAbortRef = useRef<AbortController | null>(null);
  const tRef = useRef(t);
  tRef.current = t;

  const unknownText = t('usage_maintenance.storage_diag.unknown_value');

  const formatBytesOrUnknown = useCallback(
    (bytes: number | null | undefined): string =>
      formatKnownBytes(bytes, formatFileSize, unknownText),
    [unknownText]
  );

  const formatCountOrUnknown = useCallback(
    (count: number | null | undefined): string => {
      const known = resolveKnownNonNegativeNumber(count);
      return known === null ? unknownText : known.toLocaleString();
    },
    [unknownText]
  );

  const translateCategory = useCallback(
    (category: string): string =>
      t(`usage_maintenance.storage_diag.categories.${category}`, {
        defaultValue: category,
      }),
    [t]
  );

  const translateKind = useCallback(
    (kind: string): string =>
      t(`usage_maintenance.storage_diag.kinds.${kind}`, {
        defaultValue: kind,
      }),
    [t]
  );

  const translateStatus = useCallback(
    (status: string): string =>
      t(`usage_maintenance.storage_diag.statuses.${status}`, {
        defaultValue: status,
      }),
    [t]
  );

  const translateReason = useCallback(
    (code?: string): string => {
      if (!code) return '';
      return t(`usage_maintenance.storage_diag.reasons.${code}`, {
        defaultValue: code,
      });
    },
    [t]
  );

  // Lightweight GET snapshot on mount or connection scope change.
  // Never triggers a dbstat scan automatically.
  useEffect(() => {
    generationRef.current += 1;
    const gen = generationRef.current;

    scanAbortRef.current?.abort();
    scanAbortRef.current = null;
    setScanning(false);
    setServerInProgress(false);
    setObservedScanId('');
    setCancelling(false);
    setUnsupported(false);
    setUnauthorized(false);
    setReport(null);
    setTransientNotice(null);
    setKindFilter('all');
    setCategoryFilter(null);
    setShowAllObjects(false);

    if (!normalizedManagerBase) return undefined;

    const controller = new AbortController();
    setSnapshotLoading(true);
    void usageServiceApi
      .getStorageDiagnostics(normalizedManagerBase, managementKey, controller.signal)
      .then((envelope) => {
        if (generationRef.current !== gen) return;
        if (!envelope.supported) {
          setUnsupported(true);
          return;
        }
        setServerInProgress(Boolean(envelope.in_progress));
        setObservedScanId(envelope.in_progress ? (envelope.running_scan_id ?? '') : '');
        setReport(envelope.last_report ?? null);
        if (envelope.in_progress) {
          setTransientNotice({
            tone: 'info',
            text: tRef.current('usage_maintenance.storage_diag.server_scan_in_progress'),
          });
        }
      })
      .catch((err) => {
        if (generationRef.current !== gen || isAbortError(err)) return;
        const status = getErrorStatus(err);
        if (status === 404) {
          setUnsupported(true);
          return;
        }
        if (status === 401 || status === 403) {
          setUnauthorized(true);
          return;
        }
        setTransientNotice({
          tone: 'warning',
          text:
            err instanceof Error
              ? err.message
              : tRef.current('usage_maintenance.storage_diag.load_snapshot_failed'),
        });
      })
      .finally(() => {
        if (generationRef.current === gen) {
          setSnapshotLoading(false);
        }
      });

    return () => {
      controller.abort();
      scanAbortRef.current?.abort();
      scanAbortRef.current = null;
    };
  }, [normalizedManagerBase, managementKey]);

  const handleRunScan = useCallback(async () => {
    if (!normalizedManagerBase || scanning || serverInProgress || unsupported || unauthorized) return;

    generationRef.current += 1;
    const gen = generationRef.current;

    scanAbortRef.current?.abort();
    const controller = new AbortController();
    scanAbortRef.current = controller;

    setScanning(true);
    setServerInProgress(false);
    setCancelling(false);
    setTransientNotice(null);

    try {
      const nextReport = await usageServiceApi.runStorageDiagnosticsScan(
        normalizedManagerBase,
        managementKey,
        controller.signal
      );
      if (generationRef.current !== gen) return;

      if (nextReport.status === 'complete' || nextReport.status === 'partial') {
        setReport(nextReport);
        setCategoryFilter(null);
        setKindFilter('all');
        setShowAllObjects(false);
      } else if (nextReport.status === 'cancelled') {
        setTransientNotice({
          tone: 'warning',
          text: t('usage_maintenance.storage_diag.scan_cancelled_notice'),
        });
      } else if (nextReport.status === 'timeout') {
        setTransientNotice({
          tone: 'warning',
          text: t('usage_maintenance.storage_diag.scan_timeout_notice', {
            scanned: nextReport.scope.scanned_objects,
            total: nextReport.scope.total_objects,
          }),
        });
      } else if (nextReport.status === 'unavailable') {
        setReport(nextReport);
      } else {
        setTransientNotice({
          tone: 'danger',
          text: t('usage_maintenance.storage_diag.scan_failed_notice'),
        });
      }
    } catch (err) {
      if (generationRef.current !== gen) return;
      if (isAbortError(err)) {
        setTransientNotice({
          tone: 'warning',
          text: t('usage_maintenance.storage_diag.scan_cancelled_notice'),
        });
        return;
      }
      const status = getErrorStatus(err);
      const errorCode = getUsageServiceErrorCode(err);
      if (status === 404) {
        setUnsupported(true);
        return;
      }
      if (status === 401 || status === 403) {
        setUnauthorized(true);
        return;
      }
      if (errorCode === 'usage_storage_diagnostics_scan_in_progress') {
        setTransientNotice({
          tone: 'warning',
          text: t('usage_maintenance.storage_diag.conflict_scan_in_progress'),
        });
        return;
      }
      if (errorCode === 'usage_storage_diagnostics_maintenance_active') {
        setTransientNotice({
          tone: 'warning',
          text: t('usage_maintenance.storage_diag.conflict_maintenance_active'),
        });
        return;
      }
      if (errorCode === 'upgrade_trial_verifying' || errorCode === 'trial_hold_active') {
        setTransientNotice({
          tone: 'warning',
          text: t('usage_maintenance.storage_diag.trial_hold_active'),
        });
        return;
      }
      setTransientNotice({
        tone: 'danger',
        text:
          err instanceof Error
            ? err.message
            : t('usage_maintenance.storage_diag.scan_failed_notice'),
      });
    } finally {
      if (generationRef.current === gen) {
        scanAbortRef.current = null;
        setScanning(false);
        setCancelling(false);
      }
    }
  }, [normalizedManagerBase, managementKey, scanning, serverInProgress, unsupported, unauthorized, t]);

  const fetchSnapshotForGeneration = useCallback(
    async (gen: number) => {
      if (!normalizedManagerBase) return;
      setSnapshotLoading(true);
      try {
        const envelope = await usageServiceApi.getStorageDiagnostics(
          normalizedManagerBase,
          managementKey
        );
        if (generationRef.current !== gen) return;
        if (!envelope.supported) {
          setUnsupported(true);
          return;
        }
        const inProgress = Boolean(envelope.in_progress);
        setServerInProgress(inProgress);
        setObservedScanId(inProgress ? (envelope.running_scan_id ?? '') : '');
        setReport(envelope.last_report ?? null);
        if (!inProgress) {
          setTransientNotice(null);
        }
      } catch {
        // Keep current view unchanged if snapshot refresh fails.
      } finally {
        if (generationRef.current === gen) {
          setSnapshotLoading(false);
        }
      }
    },
    [normalizedManagerBase, managementKey]
  );

  const handleRefreshSnapshot = useCallback(async () => {
    if (!normalizedManagerBase || snapshotLoading || scanning || cancelling) return;
    const gen = generationRef.current + 1;
    generationRef.current = gen;
    await fetchSnapshotForGeneration(gen);
  }, [normalizedManagerBase, snapshotLoading, scanning, cancelling, fetchSnapshotForGeneration]);

  const handleCancelScan = useCallback(async () => {
    if ((!scanning && !serverInProgress) || cancelling) return;
    if (scanning) {
      // Aborting the scan HTTP request cancels its bound server-side r.Context()
      // directly without bumping generationRef so handleRunScan's catch/finally
      // transitions scanning -> idle and displays the cancelled notice cleanly.
      setCancelling(true);
      scanAbortRef.current?.abort();
      return;
    }
    if (serverInProgress && normalizedManagerBase && observedScanId) {
      const gen = generationRef.current + 1;
      generationRef.current = gen;
      setSnapshotLoading(false);
      setCancelling(true);
      try {
        const res = await usageServiceApi.cancelStorageDiagnosticsScan(
          normalizedManagerBase,
          managementKey,
          observedScanId
        );
        if (generationRef.current !== gen) return;
        if (res.cancelled) {
          setServerInProgress(false);
          setObservedScanId('');
          setTransientNotice({
            tone: 'warning',
            text: t('usage_maintenance.storage_diag.scan_cancelled_notice'),
          });
        } else if (res.in_progress) {
          // A different scan is now active on the server; preserve Refresh & bind to its ID.
          setServerInProgress(true);
          setObservedScanId(res.scan_id ?? '');
          setTransientNotice({
            tone: 'info',
            text: t('usage_maintenance.storage_diag.server_scan_in_progress'),
          });
        } else {
          // Scan A already finished before cancel arrived; reconcile directly without
          // depending on stale manual-refresh snapshotLoading/cancelling closures.
          setServerInProgress(false);
          setObservedScanId('');
          setCancelling(false);
          const reconcileGen = generationRef.current + 1;
          generationRef.current = reconcileGen;
          await fetchSnapshotForGeneration(reconcileGen);
          return;
        }
      } catch {
        // Keep current status visible; user can click Refresh status.
      } finally {
        if (generationRef.current === gen) {
          setCancelling(false);
        }
      }
    } else {
      setCancelling(false);
    }
  }, [
    scanning,
    serverInProgress,
    cancelling,
    normalizedManagerBase,
    managementKey,
    observedScanId,
    fetchSnapshotForGeneration,
    t,
  ]);

  const handleSortColumn = useCallback(
    (field: StorageObjectSortField) => {
      if (sortField === field) {
        setSortDir((prev) => (prev === 'desc' ? 'asc' : 'desc'));
      } else {
        setSortField(field);
        setSortDir(field === 'name' ? 'asc' : 'desc');
      }
    },
    [sortField]
  );

  const filteredObjects = useMemo(() => {
    if (!report?.dbstat?.objects?.length) return [];
    return sortAndFilterStorageObjects(
      report.dbstat.objects,
      kindFilter,
      categoryFilter,
      sortField,
      sortDir
    );
  }, [report, kindFilter, categoryFilter, sortField, sortDir]);

  const visibleObjects = useMemo(
    () =>
      showAllObjects
        ? filteredObjects
        : filteredObjects.slice(0, MAX_VISIBLE_OBJECTS_DEFAULT),
    [filteredObjects, showAllObjects]
  );

  const kindTabItems = useMemo(() => {
    const kindTotals = new Map<string, number>();
    for (const item of report?.dbstat.by_kind ?? []) {
      kindTotals.set(item.kind, item.total_bytes);
    }
    const dbstatComplete = report?.dbstat.status === 'complete';
    const formatKindBytes = (kind: string): string => {
      const value = kindTotals.get(kind);
      if (value !== undefined) return formatBytesOrUnknown(value);
      return dbstatComplete ? formatBytesOrUnknown(0) : '—';
    };
    const items: Array<SegmentedTabItem<StorageObjectKindFilter>> = [
      {
        id: 'all',
        label: t('usage_maintenance.storage_diag.filter_all', {
          count: report?.dbstat.objects.length ?? 0,
        }),
      },
      {
        id: 'table',
        label: `${translateKind('table')} (${formatKindBytes('table')})`,
      },
      {
        id: 'index',
        label: `${translateKind('index')} (${formatKindBytes('index')})`,
      },
      {
        id: 'auto_index',
        label: `${translateKind('auto_index')} (${formatKindBytes('auto_index')})`,
      },
      {
        id: 'fts_shadow',
        label: `${translateKind('fts_shadow')} (${formatKindBytes('fts_shadow')})`,
      },
    ];
    if ((kindTotals.get('system_table') ?? 0) > 0) {
      items.push({
        id: 'system_table',
        label: `${translateKind('system_table')} (${formatKindBytes('system_table')})`,
      });
    }
    return items;
  }, [report, t, translateKind, formatBytesOrUnknown]);

  const headerStatusLabel = scanning
    ? t('usage_maintenance.storage_diag.status_scanning')
    : unsupported
      ? t('usage_maintenance.storage_diag.status_unsupported')
      : unauthorized
        ? t('usage_maintenance.storage_diag.status_unauthorized')
        : report
          ? translateStatus(report.status)
          : t('usage_maintenance.storage_diag.status_not_analyzed');

  const headerStatusClass = scanning
    ? styles.statusInfo
    : unsupported || unauthorized
      ? styles.statusNeutral
      : report
        ? statusToneClass(report.status)
        : styles.statusNeutral;

  const dataSplit = report?.dbstat.data_split ?? null;
  const splitTotal = dataSplit?.attributed_total_bytes ?? 0;
  const rawPct = splitTotal > 0 && dataSplit ? (dataSplit.raw_events_bytes / splitTotal) * 100 : 0;
  const derivedPct =
    splitTotal > 0 && dataSplit ? (dataSplit.derived_data_bytes / splitTotal) * 100 : 0;
  const operationalPct =
    splitTotal > 0 && dataSplit ? (dataSplit.other_operational_bytes / splitTotal) * 100 : 0;

  return (
    <section
      className={styles.panel}
      data-testid="storage-diagnostics-panel"
    >
      <div className={styles.panelHeader}>
        <div>
          <h2 className={styles.panelTitle}>
            {t('usage_maintenance.storage_diag.title')}
          </h2>
          <p className={styles.panelSubtitle}>
            {t('usage_maintenance.storage_diag.subtitle')}
          </p>
        </div>
        <div className={styles.storageDiagActions}>
          <span
            className={`${styles.statusPill} ${headerStatusClass}`}
            data-testid="storage-diag-status-pill"
          >
            {headerStatusLabel}
          </span>
          {report && (
            <span
              className={`${styles.statusPill} ${styles.statusNeutral}`}
              data-testid="storage-diag-source-pill"
            >
              {report.source === 'cached'
                ? t('usage_maintenance.storage_diag.source_cached')
                : t('usage_maintenance.storage_diag.source_live')}
            </span>
          )}
          {scanning || serverInProgress ? (
            <>
              {serverInProgress && !scanning && (
                <Button
                  variant="secondary"
                  size="sm"
                  onClick={() => void handleRefreshSnapshot()}
                  disabled={snapshotLoading || cancelling}
                  data-testid="storage-diag-refresh-btn"
                >
                  {t('usage_maintenance.storage_diag.refresh_status')}
                </Button>
              )}
              <Button
                variant="secondary"
                size="sm"
                onClick={() => void handleCancelScan()}
                disabled={cancelling || (!scanning && serverInProgress && !observedScanId)}
                data-testid="storage-diag-cancel-btn"
              >
                {cancelling
                  ? t('usage_maintenance.storage_diag.cancelling')
                  : t('usage_maintenance.storage_diag.cancel_scan')}
              </Button>
            </>
          ) : (
            <Button
              variant={report ? 'secondary' : 'primary'}
              size="sm"
              onClick={() => void handleRunScan()}
              disabled={unsupported || unauthorized || snapshotLoading || !normalizedManagerBase}
              data-testid="storage-diag-run-btn"
            >
              {report
                ? t('usage_maintenance.storage_diag.rerun_scan')
                : t('usage_maintenance.storage_diag.run_scan')}
            </Button>
          )}
        </div>
      </div>

      <div className={styles.panelBody}>
        {unsupported && (
          <div
            className={`${styles.alertBanner} ${styles.alertInfo}`}
            data-testid="storage-diag-unsupported"
          >
            <div className={styles.alertContent}>
              <strong>{t('usage_maintenance.storage_diag.unsupported_title')}</strong>
              <p className={styles.alertBody}>
                {t('usage_maintenance.storage_diag.unsupported_desc')}
              </p>
            </div>
          </div>
        )}

        {unauthorized && (
          <div
            className={`${styles.alertBanner} ${styles.alertWarn}`}
            data-testid="storage-diag-unauthorized"
          >
            <div className={styles.alertContent}>
              <strong>{t('usage_maintenance.storage_diag.unauthorized_title')}</strong>
              <p className={styles.alertBody}>
                {t('usage_maintenance.storage_diag.unauthorized_desc')}
              </p>
            </div>
          </div>
        )}

        {(scanning || serverInProgress) && (
          <div
            className={`${styles.alertBanner} ${styles.alertInfo}`}
            data-testid="storage-diag-scanning-banner"
          >
            <div className={styles.alertContent}>
              <strong>{t('usage_maintenance.storage_diag.scanning_title')}</strong>
              <p className={styles.alertBody}>
                {report
                  ? t('usage_maintenance.storage_diag.scanning_keeping_previous')
                  : t('usage_maintenance.storage_diag.scanning_desc')}
              </p>
            </div>
          </div>
        )}

        {transientNotice && !scanning && (
          <div
            className={`${styles.alertBanner} ${
              transientNotice.tone === 'danger'
                ? styles.alertDanger
                : transientNotice.tone === 'warning'
                  ? styles.alertWarn
                  : styles.alertInfo
            }`}
            data-testid="storage-diag-notice-banner"
          >
            <div className={styles.alertContent}>
              <p className={styles.alertBody}>{transientNotice.text}</p>
            </div>
          </div>
        )}

        {!unsupported && !unauthorized && !report && !scanning && (
          <div className={styles.storageDiagEmptyWrap} data-testid="storage-diag-empty">
            <EmptyState
              variant="inline"
              title={
                snapshotLoading
                  ? t('usage_maintenance.storage_diag.loading_snapshot')
                  : t('usage_maintenance.storage_diag.empty_title')
              }
              description={
                snapshotLoading
                  ? t('usage_maintenance.storage_diag.loading_snapshot_desc')
                  : t('usage_maintenance.storage_diag.empty_desc')
              }
            />
          </div>
        )}

        {report && (
          <div className={styles.storageDiagContent} data-testid="storage-diag-report">
            {/* Provenance & Scope Strip */}
            <div className={styles.storageDiagMetaRow} data-testid="storage-diag-meta">
              <span>
                {t('usage_maintenance.storage_diag.meta_completed_at')}:{' '}
                <strong>{formatTimestamp(report.completed_at_ms)}</strong>
              </span>
              <span>
                {t('usage_maintenance.storage_diag.meta_duration')}:{' '}
                <strong>{report.duration_ms} ms</strong>
              </span>
              <span>
                {t('usage_maintenance.storage_diag.meta_scope')}:{' '}
                <strong>
                  {t(`usage_maintenance.storage_diag.coverage_scopes.${report.totals.coverage_scope}`, {
                    defaultValue: report.totals.coverage_scope,
                  })}
                </strong>
              </span>
              <span>
                {t('usage_maintenance.storage_diag.meta_objects')}:{' '}
                <strong>
                  {report.dbstat.available &&
                  report.scope.scanned_objects != null &&
                  report.scope.total_objects != null
                    ? `${report.scope.scanned_objects} / ${report.scope.total_objects}`
                    : '—'}
                </strong>
              </span>
            </div>

            {/* Warnings (if partial or degraded) */}
            {report.warnings && report.warnings.length > 0 && (
              <div
                className={`${styles.alertBanner} ${styles.alertWarn}`}
                data-testid="storage-diag-warnings"
              >
                <div className={styles.alertContent}>
                  <strong>{t('usage_maintenance.storage_diag.warnings_title')}</strong>
                  <ul className={styles.storageDiagWarningList}>
                    {report.warnings.map((w, idx) => (
                      <li key={`${w.section}-${w.code}-${idx}`}>
                        {translateReason(w.code)}
                      </li>
                    ))}
                  </ul>
                </div>
              </div>
            )}

            {/* Non-Overlapping Top-Level Totals */}
            <div className={styles.storageDiagKpiGrid} data-testid="storage-diag-totals">
              <div className={styles.storageDiagKpi}>
                <span className={styles.storageDiagKpiLabel}>
                  {t('usage_maintenance.storage_diag.kpi_combined_total')}
                </span>
                <strong className={styles.storageDiagKpiValue}>
                  {formatBytesOrUnknown(report.totals.combined_logical_bytes)}
                </strong>
                <span className={styles.storageDiagKpiSub}>
                  {report.totals.combined_scope_complete
                    ? report.totals.combined_allocated_bytes != null
                      ? t('usage_maintenance.storage_diag.kpi_allocated_sub', {
                          size: formatBytesOrUnknown(report.totals.combined_allocated_bytes),
                        })
                      : t('usage_maintenance.storage_diag.kpi_logical_only_sub')
                    : t('usage_maintenance.storage_diag.kpi_partial_scope_sub')}
                </span>
              </div>

              <div className={styles.storageDiagKpi}>
                <span className={styles.storageDiagKpiLabel}>
                  {t('usage_maintenance.storage_diag.kpi_sqlite_total')}
                </span>
                <strong className={styles.storageDiagKpiValue}>
                  {formatBytesOrUnknown(report.totals.sqlite_files_logical_bytes)}
                </strong>
                <span className={styles.storageDiagKpiSub}>
                  {report.sqlite_files.allocation_supported &&
                  report.totals.sqlite_files_allocated_bytes != null
                    ? t('usage_maintenance.storage_diag.kpi_allocated_sub', {
                        size: formatBytesOrUnknown(report.totals.sqlite_files_allocated_bytes),
                      })
                    : t('usage_maintenance.storage_diag.kpi_logical_only_sub')}
                </span>
              </div>

              <div className={styles.storageDiagKpi}>
                <span className={styles.storageDiagKpiLabel}>
                  {t('usage_maintenance.storage_diag.kpi_archives_total')}
                </span>
                <strong className={styles.storageDiagKpiValue}>
                  {formatBytesOrUnknown(report.totals.archive_files_logical_bytes)}
                </strong>
                <span className={styles.storageDiagKpiSub}>
                  {report.archives.managed_file_count != null
                    ? t('usage_maintenance.storage_diag.kpi_archives_files_sub', {
                        count: formatCountOrUnknown(report.archives.managed_file_count),
                      })
                    : translateReason(report.archives.reason_code) ||
                      t('usage_maintenance.storage_diag.archives_separate_note')}
                </span>
              </div>

              <div className={styles.storageDiagKpi}>
                <span className={styles.storageDiagKpiLabel}>
                  {t('usage_maintenance.storage_diag.kpi_reusable_free')}
                </span>
                <strong className={styles.storageDiagKpiValue}>
                  {formatBytesOrUnknown(report.sqlite_pages.reusable_free_bytes)}
                </strong>
                <span className={styles.storageDiagKpiSub}>
                  {t('usage_maintenance.storage_diag.kpi_reusable_free_sub', {
                    pages: formatCountOrUnknown(report.sqlite_pages.freelist_count),
                  })}
                </span>
              </div>
            </div>

            {/* A1 & A2: SQLite Files & Internal Pages */}
            <div className={styles.storageDiagSubGrid}>
              <div className={styles.storageDiagSubSection}>
                <h3 className={styles.storageDiagSectionTitle}>
                  {t('usage_maintenance.storage_diag.section_sqlite_files')}
                </h3>
                <p className={styles.storageDiagSectionNote}>
                  {report.sqlite_files.allocation_supported
                    ? t('usage_maintenance.storage_diag.allocation_supported_note')
                    : t('usage_maintenance.storage_diag.allocation_fallback_note')}
                </p>
                <div className={styles.flatRows}>
                  <div className={styles.flatRow}>
                    <span className={styles.flatLabel}>
                      {t('usage_maintenance.storage_diag.file_main_db')}
                    </span>
                    <span className={styles.flatValue}>
                      {formatBytesOrUnknown(report.sqlite_files.main_db.logical_bytes)}
                      {report.sqlite_files.main_db.allocated_bytes != null && (
                        <span className={styles.storageDiagInlineSub}>
                          {' '}
                          ({t('usage_maintenance.storage_diag.disk_alloc_short')}:{' '}
                          {formatBytesOrUnknown(report.sqlite_files.main_db.allocated_bytes)})
                        </span>
                      )}
                    </span>
                  </div>
                  <div className={styles.flatRow}>
                    <span className={styles.flatLabel}>
                      {t('usage_maintenance.storage_diag.file_wal')}
                    </span>
                    <span className={styles.flatValue}>
                      {formatBytesOrUnknown(report.sqlite_files.wal.logical_bytes)}
                      {report.sqlite_files.wal.allocated_bytes != null && (
                        <span className={styles.storageDiagInlineSub}>
                          {' '}
                          ({t('usage_maintenance.storage_diag.disk_alloc_short')}:{' '}
                          {formatBytesOrUnknown(report.sqlite_files.wal.allocated_bytes)})
                        </span>
                      )}
                    </span>
                  </div>
                  <div className={styles.flatRow}>
                    <span className={styles.flatLabel}>
                      {t('usage_maintenance.storage_diag.file_shm')}
                    </span>
                    <span className={styles.flatValue}>
                      {formatBytesOrUnknown(report.sqlite_files.shm.logical_bytes)}
                      {report.sqlite_files.shm.allocated_bytes != null && (
                        <span className={styles.storageDiagInlineSub}>
                          {' '}
                          ({t('usage_maintenance.storage_diag.disk_alloc_short')}:{' '}
                          {formatBytesOrUnknown(report.sqlite_files.shm.allocated_bytes)})
                        </span>
                      )}
                    </span>
                  </div>
                </div>
              </div>

              <div className={styles.storageDiagSubSection}>
                <h3 className={styles.storageDiagSectionTitle}>
                  {t('usage_maintenance.storage_diag.section_sqlite_pages')}
                </h3>
                <p className={styles.storageDiagSectionNote}>
                  {t('usage_maintenance.storage_diag.pages_contained_note')}
                </p>
                <div className={styles.flatRows}>
                  <div className={styles.flatRow}>
                    <span className={styles.flatLabel}>
                      {t('usage_maintenance.storage_diag.page_logical_space')}
                    </span>
                    <span className={styles.flatValue}>
                      {formatBytesOrUnknown(report.sqlite_pages.logical_page_bytes)}
                      {report.sqlite_pages.page_size != null &&
                        report.sqlite_pages.page_count != null && (
                          <span className={styles.storageDiagInlineSub}>
                            {' '}
                            ({report.sqlite_pages.page_count.toLocaleString()} ×{' '}
                            {formatFileSize(report.sqlite_pages.page_size)})
                          </span>
                        )}
                    </span>
                  </div>
                  <div className={styles.flatRow}>
                    <span className={styles.flatLabel}>
                      {t('usage_maintenance.storage_diag.page_used_space')}
                    </span>
                    <span className={styles.flatValue}>
                      {formatBytesOrUnknown(report.sqlite_pages.used_page_bytes)}
                    </span>
                  </div>
                  <div className={styles.flatRow}>
                    <span className={styles.flatLabel}>
                      {t('usage_maintenance.storage_diag.page_reusable_free')}
                    </span>
                    <span className={styles.flatValue}>
                      {formatBytesOrUnknown(report.sqlite_pages.reusable_free_bytes)}
                    </span>
                  </div>
                  <div className={styles.flatRow}>
                    <span className={styles.flatLabel}>
                      {t('usage_maintenance.storage_diag.page_unattributed')}
                    </span>
                    <span className={styles.flatValue}>
                      {formatBytesOrUnknown(report.sqlite_pages.unattributed_page_bytes)}
                    </span>
                  </div>
                </div>
              </div>
            </div>

            {/* Q8: Why file size does not shrink immediately */}
            <div className={`${styles.alertBanner} ${styles.alertInfo}`}>
              <div className={styles.alertContent}>
                <strong>{t('usage_maintenance.storage_diag.why_not_shrunk_title')}</strong>
                <p className={styles.alertBody}>
                  {t('usage_maintenance.storage_diag.why_not_shrunk_body')}
                </p>
              </div>
            </div>

            {/* A3 & A4: DBStat Business Categories + Raw vs Derived Split */}
            <div className={styles.storageDiagSubSection} data-testid="storage-diag-dbstat-section">
              <div className={styles.storageDiagSectionHead}>
                <div>
                  <h3 className={styles.storageDiagSectionTitle}>
                    {t('usage_maintenance.storage_diag.section_categories')}
                  </h3>
                  <p className={styles.storageDiagSectionNote}>
                    {t('usage_maintenance.storage_diag.categories_dimension_note')}
                  </p>
                </div>
                {report.dbstat.available && (
                  <span className={styles.storageDiagInlineSub}>
                    {t('usage_maintenance.storage_diag.attributed_total_label')}:{' '}
                    <strong>{formatBytesOrUnknown(report.dbstat.attributed_bytes)}</strong>
                  </span>
                )}
              </div>

              {!report.dbstat.available ? (
                <div
                  className={`${styles.alertBanner} ${styles.alertWarn}`}
                  data-testid="storage-diag-dbstat-unavailable"
                >
                  <div className={styles.alertContent}>
                    <strong>
                      {t('usage_maintenance.storage_diag.dbstat_unavailable_title')}
                    </strong>
                    <p className={styles.alertBody}>
                      {translateReason(report.dbstat.reason_code) ||
                        t('usage_maintenance.storage_diag.dbstat_unavailable_desc')}
                    </p>
                  </div>
                </div>
              ) : (
                <>
                  {/* Raw vs Derived vs Operational Split Bar */}
                  {dataSplit && splitTotal > 0 && (
                    <div className={styles.storageDiagSplitBlock}>
                      <div className={styles.storageBar} aria-hidden="true">
                        <div
                          className={styles.barDb}
                          style={{ width: `${rawPct}%` }}
                        />
                        <div
                          className={styles.barWal}
                          style={{ width: `${derivedPct}%` }}
                        />
                        <div
                          className={styles.barShm}
                          style={{ width: `${operationalPct}%` }}
                        />
                      </div>
                      <div className={styles.legendRow}>
                        <span className={styles.legendItem}>
                          <span className={`${styles.legendSwatch} ${styles.swatchDb}`} />
                          {t('usage_maintenance.storage_diag.split_raw')}:{' '}
                          <strong>{formatBytesOrUnknown(dataSplit.raw_events_bytes)}</strong> (
                          {rawPct.toFixed(1)}%)
                        </span>
                        <span className={styles.legendItem}>
                          <span className={`${styles.legendSwatch} ${styles.swatchWal}`} />
                          {t('usage_maintenance.storage_diag.split_derived')}:{' '}
                          <strong>{formatBytesOrUnknown(dataSplit.derived_data_bytes)}</strong> (
                          {derivedPct.toFixed(1)}%)
                        </span>
                        <span className={styles.legendItem}>
                          <span className={`${styles.legendSwatch} ${styles.swatchShm}`} />
                          {t('usage_maintenance.storage_diag.split_operational')}:{' '}
                          <strong>
                            {formatBytesOrUnknown(dataSplit.other_operational_bytes)}
                          </strong>{' '}
                          ({operationalPct.toFixed(1)}%)
                        </span>
                      </div>
                    </div>
                  )}

                  {/* Ranked Business Categories Table */}
                  <div className={styles.storageDiagTableWrap}>
                    <table className={styles.table} data-testid="storage-diag-categories-table">
                      <thead>
                        <tr>
                          <th>{t('usage_maintenance.storage_diag.col_category')}</th>
                          <th>{t('usage_maintenance.storage_diag.col_total')}</th>
                          <th>{t('usage_maintenance.storage_diag.col_share')}</th>
                          <th>{t('usage_maintenance.storage_diag.col_tables')}</th>
                          <th>{t('usage_maintenance.storage_diag.col_indexes')}</th>
                          <th>{t('usage_maintenance.storage_diag.col_fts')}</th>
                          <th>{t('usage_maintenance.storage_diag.col_payload_unused')}</th>
                        </tr>
                      </thead>
                      <tbody>
                        {report.dbstat.categories.map((cat) => {
                          const isSelected = categoryFilter === cat.category;
                          const indexTotal = cat.index_bytes + cat.auto_index_bytes;
                          return (
                            <tr
                              key={cat.category}
                              className={isSelected ? styles.storageDiagSelectedRow : undefined}
                            >
                              <td>
                                <button
                                  type="button"
                                  className={styles.storageDiagCategoryBtn}
                                  onClick={() =>
                                    setCategoryFilter((prev) =>
                                      prev === cat.category ? null : cat.category
                                    )
                                  }
                                >
                                  <span>{translateCategory(cat.category)}</span>
                                  <span className={styles.storageDiagInlineSub}>
                                    ({cat.object_count})
                                  </span>
                                </button>
                              </td>
                              <td className={styles.mono}>
                                <strong>{formatBytesOrUnknown(cat.total_bytes)}</strong>
                              </td>
                              <td className={styles.mono}>
                                {cat.share_of_attributed_percent != null
                                  ? `${cat.share_of_attributed_percent.toFixed(1)}%`
                                  : unknownText}
                              </td>
                              <td className={styles.mono}>
                                {formatBytesOrUnknown(cat.table_bytes)}
                              </td>
                              <td className={styles.mono}>
                                {formatBytesOrUnknown(indexTotal)}
                              </td>
                              <td className={styles.mono}>
                                {formatBytesOrUnknown(cat.fts_bytes)}
                              </td>
                              <td className={styles.mono}>
                                {formatBytesOrUnknown(cat.payload_bytes)} /{' '}
                                {formatBytesOrUnknown(cat.unused_bytes)}
                              </td>
                            </tr>
                          );
                        })}
                      </tbody>
                    </table>
                  </div>
                </>
              )}
            </div>

            {/* A3: Object Details (Tables, Indexes, Auto-indexes, FTS Shadow) */}
            {report.dbstat.available && report.dbstat.objects.length > 0 && (
              <div className={styles.storageDiagSubSection} data-testid="storage-diag-objects-section">
                <div className={styles.storageDiagSectionHead}>
                  <div>
                    <h3 className={styles.storageDiagSectionTitle}>
                      {t('usage_maintenance.storage_diag.section_objects')}
                    </h3>
                    <p className={styles.storageDiagSectionNote}>
                      {t('usage_maintenance.storage_diag.objects_dimension_note')}
                    </p>
                  </div>
                  {categoryFilter && (
                    <Button
                      variant="ghost"
                      size="xs"
                      onClick={() => setCategoryFilter(null)}
                      data-testid="storage-diag-clear-category-btn"
                    >
                      {t('usage_maintenance.storage_diag.clear_category_filter', {
                        category: translateCategory(categoryFilter),
                      })}
                    </Button>
                  )}
                </div>

                <SegmentedTabs
                  items={kindTabItems}
                  activeTab={kindFilter}
                  onChange={(value) => {
                    setKindFilter(value);
                    setShowAllObjects(false);
                  }}
                  variant="joined"
                  size="sm"
                  ariaLabel={t('usage_maintenance.storage_diag.section_objects')}
                />

                <div className={styles.storageDiagTableWrap}>
                  <table className={styles.table} data-testid="storage-diag-objects-table">
                    <thead>
                      <tr>
                        <th>
                          <button
                            type="button"
                            className={styles.storageDiagSortBtn}
                            onClick={() => handleSortColumn('name')}
                          >
                            {t('usage_maintenance.storage_diag.col_object_name')}
                            {sortField === 'name' ? (sortDir === 'asc' ? ' ↑' : ' ↓') : ''}
                          </button>
                        </th>
                        <th>{t('usage_maintenance.storage_diag.col_kind')}</th>
                        <th>{t('usage_maintenance.storage_diag.col_owner_table')}</th>
                        <th>{t('usage_maintenance.storage_diag.col_category')}</th>
                        <th>
                          <button
                            type="button"
                            className={styles.storageDiagSortBtn}
                            onClick={() => handleSortColumn('page_count')}
                          >
                            {t('usage_maintenance.storage_diag.col_pages')}
                            {sortField === 'page_count' ? (sortDir === 'asc' ? ' ↑' : ' ↓') : ''}
                          </button>
                        </th>
                        <th>
                          <button
                            type="button"
                            className={styles.storageDiagSortBtn}
                            onClick={() => handleSortColumn('total_bytes')}
                          >
                            {t('usage_maintenance.storage_diag.col_total')}
                            {sortField === 'total_bytes' ? (sortDir === 'asc' ? ' ↑' : ' ↓') : ''}
                          </button>
                        </th>
                        <th>
                          <button
                            type="button"
                            className={styles.storageDiagSortBtn}
                            onClick={() => handleSortColumn('payload_bytes')}
                          >
                            {t('usage_maintenance.storage_diag.col_payload')}
                            {sortField === 'payload_bytes' ? (sortDir === 'asc' ? ' ↑' : ' ↓') : ''}
                          </button>
                        </th>
                        <th>
                          <button
                            type="button"
                            className={styles.storageDiagSortBtn}
                            onClick={() => handleSortColumn('unused_bytes')}
                          >
                            {t('usage_maintenance.storage_diag.col_unused')}
                            {sortField === 'unused_bytes' ? (sortDir === 'asc' ? ' ↑' : ' ↓') : ''}
                          </button>
                        </th>
                      </tr>
                    </thead>
                    <tbody>
                      {visibleObjects.map((obj) => (
                        <tr key={`${obj.kind}-${obj.name}`}>
                          <td className={`${styles.mono} ${styles.storageDiagNameCell}`}>{obj.name}</td>
                          <td>
                            <span className={`${styles.statusPill} ${styles.statusNeutral}`}>
                              {translateKind(obj.kind)}
                            </span>
                          </td>
                          <td className={`${styles.mono} ${styles.storageDiagNameCell}`}>{obj.owner_table}</td>
                          <td>{translateCategory(obj.category)}</td>
                          <td className={styles.mono}>{obj.page_count.toLocaleString()}</td>
                          <td className={styles.mono}>
                            <strong>{formatBytesOrUnknown(obj.total_bytes)}</strong>
                          </td>
                          <td className={styles.mono}>
                            {formatBytesOrUnknown(obj.payload_bytes)}
                          </td>
                          <td className={styles.mono}>
                            {formatBytesOrUnknown(obj.unused_bytes)}
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>

                {filteredObjects.length > MAX_VISIBLE_OBJECTS_DEFAULT && (
                  <div className={styles.storageDiagMoreRow}>
                    <Button
                      variant="ghost"
                      size="xs"
                      onClick={() => setShowAllObjects((prev) => !prev)}
                      data-testid="storage-diag-toggle-all-objects"
                    >
                      {showAllObjects
                        ? t('usage_maintenance.storage_diag.show_fewer_objects', {
                            count: MAX_VISIBLE_OBJECTS_DEFAULT,
                          })
                        : t('usage_maintenance.storage_diag.show_all_objects', {
                            count: filteredObjects.length,
                          })}
                    </Button>
                  </div>
                )}
              </div>
            )}

            {/* A5: Managed Archive Files (Separate from SQLite) */}
            <div className={styles.storageDiagSubSection} data-testid="storage-diag-archives-section">
              <div className={styles.storageDiagSectionHead}>
                <div>
                  <h3 className={styles.storageDiagSectionTitle}>
                    {t('usage_maintenance.storage_diag.section_archives')}
                  </h3>
                  <p className={styles.storageDiagSectionNote}>
                    {t('usage_maintenance.storage_diag.archives_separate_note')}
                  </p>
                </div>
                <span
                  className={`${styles.statusPill} ${statusToneClass(report.archives.status)}`}
                >
                  {translateStatus(report.archives.status)}
                </span>
              </div>

              <div className={styles.flatRows}>
                <div className={styles.flatRow}>
                  <span className={styles.flatLabel}>
                    {t('usage_maintenance.storage_diag.archive_disk_total')}
                  </span>
                  <span className={styles.flatValue}>
                    {formatBytesOrUnknown(report.archives.total_logical_bytes)}
                    {report.archives.total_allocated_bytes != null && (
                      <span className={styles.storageDiagInlineSub}>
                        {' '}
                        ({t('usage_maintenance.storage_diag.disk_alloc_short')}:{' '}
                        {formatBytesOrUnknown(report.archives.total_allocated_bytes)})
                      </span>
                    )}
                  </span>
                </div>
                <div className={styles.flatRow}>
                  <span className={styles.flatLabel}>
                    {t('usage_maintenance.storage_diag.archive_file_counts')}
                  </span>
                  <span className={styles.flatValue}>
                    {formatCountOrUnknown(report.archives.managed_file_count)}
                    {report.archives.managed_file_count != null && (
                      <span className={styles.storageDiagInlineSub}>
                        {' '}
                        (
                        {t('usage_maintenance.storage_diag.archive_file_counts_detail', {
                          segments: formatCountOrUnknown(report.archives.segment_file_count),
                          manifests: formatCountOrUnknown(report.archives.manifest_file_count),
                          temp: formatCountOrUnknown(report.archives.temp_file_count),
                        })}
                        )
                      </span>
                    )}
                  </span>
                </div>
                <div className={styles.flatRow}>
                  <span className={styles.flatLabel}>
                    {t('usage_maintenance.storage_diag.archive_recorded_meta')}
                  </span>
                  <span className={styles.flatValue}>
                    {t('usage_maintenance.storage_diag.archive_recorded_meta_detail', {
                      runs: formatCountOrUnknown(report.archives.recorded_run_count),
                      deleted: formatCountOrUnknown(report.archives.recorded_deleted_event_count),
                      compressed: formatBytesOrUnknown(report.archives.recorded_compressed_bytes),
                    })}
                  </span>
                </div>
                {report.archives.skipped_entry_count > 0 && (
                  <div className={styles.flatRow}>
                    <span className={styles.flatLabel}>
                      {t('usage_maintenance.storage_diag.archive_skipped_entries')}
                    </span>
                    <span className={styles.flatValue}>
                      {report.archives.skipped_entry_count.toLocaleString()}
                    </span>
                  </div>
                )}
              </div>

              {report.archives.by_status.length > 0 && (
                <div className={styles.storageDiagTableWrap}>
                  <table className={styles.table} data-testid="storage-diag-archives-table">
                    <thead>
                      <tr>
                        <th>{t('usage_maintenance.storage_diag.col_archive_status')}</th>
                        <th>{t('usage_maintenance.storage_diag.col_runs')}</th>
                        <th>{t('usage_maintenance.storage_diag.col_files')}</th>
                        <th>{t('usage_maintenance.storage_diag.col_logical_size')}</th>
                        {report.archives.allocation_supported && (
                          <th>{t('usage_maintenance.storage_diag.col_allocated_size')}</th>
                        )}
                      </tr>
                    </thead>
                    <tbody>
                      {report.archives.by_status.map((bucket) => (
                        <tr key={bucket.status}>
                          <td>
                            <span className={`${styles.statusPill} ${styles.statusNeutral}`}>
                              {t(`usage_maintenance.status.${bucket.status}`, {
                                defaultValue: t(
                                  `usage_maintenance.storage_diag.archive_bucket.${bucket.status}`,
                                  { defaultValue: bucket.status }
                                ),
                              })}
                            </span>
                          </td>
                          <td className={styles.mono}>{bucket.run_count.toLocaleString()}</td>
                          <td className={styles.mono}>{bucket.file_count.toLocaleString()}</td>
                          <td className={styles.mono}>
                            {formatBytesOrUnknown(bucket.logical_bytes)}
                          </td>
                          {report.archives.allocation_supported && (
                            <td className={styles.mono}>
                              {formatBytesOrUnknown(bucket.allocated_bytes)}
                            </td>
                          )}
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              )}
            </div>
          </div>
        )}
      </div>
    </section>
  );
}
