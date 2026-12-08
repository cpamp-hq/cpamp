package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/setting"
	sqliterepo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/sqlite"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/upgradeoperation"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/security"
	upgradeservice "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/upgrade"
)

func TestProbeWorkerUpgradeStoreRetriesAndRejectsOnSnapshotCloseDrift(t *testing.T) {
	buildWALFreeStoreBytes := func(t *testing.T, withPreparedOperation bool) []byte {
		t.Helper()
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "usage.sqlite")
		db, err := sqliterepo.Open(dbPath)
		if err != nil {
			t.Fatalf("open sqlite db: %v", err)
		}
		if withPreparedOperation {
			cred, err := security.NewAdminCredential("cpamp_DriftProbeAdmin0123456789!", "legacy")
			if err != nil {
				_ = db.Close()
				t.Fatalf("create admin credential: %v", err)
			}
			if err := setting.New(db).SaveAdminCredential(context.Background(), cred); err != nil {
				_ = db.Close()
				t.Fatalf("save admin credential: %v", err)
			}
			repo := upgradeoperation.New(db)
			op, err := repo.Advance(context.Background(), model.UpgradeDomainSourceCopy, model.UpgradeStageCopyIn)
			if err != nil {
				_ = db.Close()
				t.Fatalf("advance upgrade operation: %v", err)
			}
			op.SourceKind = "upgraded-legacy"
			op.SourceVersion = "v1.14.10"
			op.SourceFingerprintBefore = strings.Repeat("a", 64)
			op.SourceFingerprintAfter = strings.Repeat("b", 64)
			op.BackupManifestSHA256 = strings.Repeat("c", 64)
			op.Reconciliation = json.RawMessage(`{"mismatchDays":[]}`)
			if err := repo.Put(context.Background(), op); err != nil {
				_ = db.Close()
				t.Fatalf("seed prepared upgrade operation: %v", err)
			}
		}
		if _, err := db.Exec(`PRAGMA wal_checkpoint(TRUNCATE); PRAGMA journal_mode=DELETE`); err != nil {
			_ = db.Close()
			t.Fatalf("checkpoint and switch journal mode: %v", err)
		}
		if err := db.Close(); err != nil {
			t.Fatalf("close db: %v", err)
		}
		raw, err := os.ReadFile(dbPath)
		if err != nil {
			t.Fatalf("read db bytes: %v", err)
		}
		return raw
	}

	replaceAtomically := func(t *testing.T, dstPath string, content []byte, seq int32) {
		t.Helper()
		tmpPath := filepath.Join(filepath.Dir(dstPath), fmt.Sprintf("probe-swap-%d.tmp", seq))
		if err := os.WriteFile(tmpPath, content, 0o600); err != nil {
			t.Fatalf("write replacement db: %v", err)
		}
		if err := os.Rename(tmpPath, dstPath); err != nil {
			t.Fatalf("rename replacement db: %v", err)
		}
	}

	preparedBytes := buildWALFreeStoreBytes(t, true)
	nonUpgradeBytes := buildWALFreeStoreBytes(t, false)

	t.Run("transient_drift_after_open_retries_and_observes_updated_state", func(t *testing.T) {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "usage.sqlite")
		if err := os.WriteFile(dbPath, preparedBytes, 0o600); err != nil {
			t.Fatalf("seed prepared db: %v", err)
		}
		if err := os.WriteFile(dbPath+".manager.lock", nil, 0o600); err != nil {
			t.Fatalf("seed manager lock: %v", err)
		}

		origOpener := workerProbeOpenSnapshot
		var attempts atomic.Int32
		workerProbeOpenSnapshot = func(ctx context.Context, path, scratch string) (*upgradeservice.Snapshot, error) {
			attempt := attempts.Add(1)
			snap, err := origOpener(ctx, path, scratch)
			if err != nil {
				return nil, err
			}
			if !snap.Immutable() {
				_ = snap.Close()
				t.Fatalf("attempt %d: expected immutable direct snapshot", attempt)
			}
			if attempt == 1 {
				// Mutate after OpenSnapshot succeeded and before Close() verifies file
				// identity: attempt 1 reads the stale prepared row from the old inode,
				// Close() returns ErrSourceChanged, and WithSnapshotRetry retries.
				replaceAtomically(t, path, nonUpgradeBytes, attempt)
			}
			return snap, nil
		}
		t.Cleanup(func() { workerProbeOpenSnapshot = origOpener })

		got := probeWorkerUpgradeStore(context.Background(), dbPath, nil, nil)
		if got != workerUpgradeStateNotUpgrade {
			t.Fatalf("probeWorkerUpgradeStore() = %v, want %v after Close()-drift retry", got, workerUpgradeStateNotUpgrade)
		}
		if n := attempts.Load(); n != 2 {
			t.Fatalf("snapshot attempts = %d, want 2", n)
		}
	})

	t.Run("persistent_drift_after_open_fails_closed_without_adopting_stale_state", func(t *testing.T) {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "usage.sqlite")
		if err := os.WriteFile(dbPath, preparedBytes, 0o600); err != nil {
			t.Fatalf("seed prepared db: %v", err)
		}
		if err := os.WriteFile(dbPath+".manager.lock", nil, 0o600); err != nil {
			t.Fatalf("seed manager lock: %v", err)
		}

		origOpener := workerProbeOpenSnapshot
		var attempts atomic.Int32
		workerProbeOpenSnapshot = func(ctx context.Context, path, scratch string) (*upgradeservice.Snapshot, error) {
			attempt := attempts.Add(1)
			snap, err := origOpener(ctx, path, scratch)
			if err != nil {
				return nil, err
			}
			if !snap.Immutable() {
				_ = snap.Close()
				t.Fatalf("attempt %d: expected immutable direct snapshot", attempt)
			}
			replaceAtomically(t, path, preparedBytes, attempt)
			return snap, nil
		}
		t.Cleanup(func() { workerProbeOpenSnapshot = origOpener })

		got := probeWorkerUpgradeStore(context.Background(), dbPath, nil, nil)
		if got != workerUpgradeStateIndeterminate {
			t.Fatalf("probeWorkerUpgradeStore() = %v, want %v on persistent Close() drift", got, workerUpgradeStateIndeterminate)
		}
		if n := attempts.Load(); n != int32(upgradeservice.SnapshotAttempts) {
			t.Fatalf("snapshot attempts = %d, want %d", n, upgradeservice.SnapshotAttempts)
		}
	})
}
