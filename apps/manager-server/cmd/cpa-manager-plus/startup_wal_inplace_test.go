package main

import (
	"context"
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/fresh"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/legacypreflight"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/store"
)

const (
	startupWALInPlaceDBEnv      = "CPAMP_STARTUP_WAL_INPLACE_DB"
	startupWALInPlaceSettingKey = "wal_inplace_startup_probe"
	startupWALInPlaceSettingVal = "wal-committed"
	startupWALInPlaceEventHash  = "wal-inplace-startup-event"
)

// TestStartupWALInPlaceFixtureProcess commits control-plane settings and a
// usage event with autocheckpoint disabled and exits without closing SQLite, so
// the only durable copy of those rows is in the -wal sidecar.
func TestStartupWALInPlaceFixtureProcess(t *testing.T) {
	database := os.Getenv(startupWALInPlaceDBEnv)
	if database == "" {
		t.Skip("helper process")
	}
	db, err := sql.Open("sqlite", database)
	if err != nil {
		t.Fatalf("open startup WAL fixture: %v", err)
	}
	db.SetMaxOpenConns(1)
	for _, stmt := range []string{
		`PRAGMA journal_mode = WAL`,
		`PRAGMA wal_autocheckpoint = 0`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("exec %q: %v", stmt, err)
		}
	}
	if _, err := db.Exec(
		`INSERT INTO settings(key, value, updated_at_ms) VALUES(?, ?, ?)
		 ON CONFLICT(key) DO UPDATE SET value=excluded.value, updated_at_ms=excluded.updated_at_ms`,
		startupWALInPlaceSettingKey, startupWALInPlaceSettingVal, int64(1_700_000_000_000),
	); err != nil {
		t.Fatalf("insert WAL-only setting: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO usage_events(
			request_id, event_hash, timestamp_ms, timestamp, model, requested_model,
			input_tokens, output_tokens, total_tokens, created_at_ms
		) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		"wal-inplace-startup-request", startupWALInPlaceEventHash, int64(1_700_000_000_000),
		"2023-11-14T22:13:20Z", "gpt-test", "gpt-test", 11, 7, 18, int64(1_700_000_000_000),
	); err != nil {
		t.Fatalf("insert WAL-only usage event: %v", err)
	}
	os.Exit(0)
}

func writeStartupWALFixture(t *testing.T, database string) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestStartupWALInPlaceFixtureProcess$", "-test.timeout=60s")
	cmd.Env = append(os.Environ(), startupWALInPlaceDBEnv+"="+database)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("startup WAL fixture: %v\n%s", err, output)
	}
	info, err := os.Lstat(database + "-wal")
	if err != nil || info.Size() == 0 {
		t.Fatalf("fixture did not leave a non-empty WAL (size=%v err=%v)", info, err)
	}
	if err := os.Remove(database + "-shm"); err != nil && !os.IsNotExist(err) {
		t.Fatalf("remove fixture -shm: %v", err)
	}
}

func writeStartupWALMarker(t *testing.T, database string) {
	t.Helper()
	if err := os.WriteFile(database+".manager.lock", nil, 0o600); err != nil {
		t.Fatalf("write ownership marker: %v", err)
	}
}

func blockStartupTempStaging(t *testing.T, dir string) {
	t.Helper()
	for _, key := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(key, dir)
	}
}

func TestStartupAdmissionNonEmptyWALMissingSHMWithBlockedTempDir(t *testing.T) {
	t.Run("completed-upgrade-external", func(t *testing.T) {
		dir := t.TempDir()
		databasePath := filepath.Join(dir, "usage.sqlite")
		writeOwnedProvisioningConfig(t, dir)
		seedCopiedStore(t, databasePath)
		recordUpgradeStage(t, databasePath, string(model.UpgradeStageExternalConnect))
		recordUpgradeStage(t, databasePath, string(model.UpgradeStageComplete))
		writeStartupWALMarker(t, databasePath)
		writeStartupWALFixture(t, databasePath)

		blockStartupTempStaging(t, dir)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		paths := legacypreflight.DefaultPaths(databasePath)
		admission, err := legacypreflight.AdmitStartup(ctx, paths, legacypreflight.Options{
			UpgradeAdmission: legacypreflight.DatabaseUpgradeAdmission{DatabasePath: databasePath},
		})
		if err != nil {
			t.Fatalf("AdmitStartup completed Upgrade with non-empty WAL: %v", err)
		}
		defer func() {
			if err := admission.Close(); err != nil {
				t.Errorf("close admission: %v", err)
			}
		}()
		if admission.UpgradeStage != legacypreflight.UpgradeStageComplete {
			t.Fatalf("upgrade stage = %q, want %q", admission.UpgradeStage, legacypreflight.UpgradeStageComplete)
		}
		if admission.Surface() != legacypreflight.SurfaceFull {
			t.Fatalf("completed Upgrade surface = %q, want %q", admission.Surface(), legacypreflight.SurfaceFull)
		}
		if admission.Report.Observed.Consistency != "manager-fenced-wal-inplace" {
			t.Fatalf("completed Upgrade consistency = %q, want manager-fenced-wal-inplace", admission.Report.Observed.Consistency)
		}

		st, err := store.Open(databasePath)
		if err != nil {
			t.Fatalf("store.Open after WAL-in-place admission: %v", err)
		}
		defer func() {
			if err := st.Close(); err != nil {
				t.Errorf("close store: %v", err)
			}
		}()
		var value string
		if err := st.SQLDB().QueryRowContext(t.Context(), `select value from settings where key = ?`, startupWALInPlaceSettingKey).Scan(&value); err != nil {
			t.Fatalf("store.Open read WAL-only setting: %v", err)
		}
		if value != startupWALInPlaceSettingVal {
			t.Fatalf("WAL-only setting = %q, want %q", value, startupWALInPlaceSettingVal)
		}
		var usageCount int
		if err := st.SQLDB().QueryRowContext(t.Context(), `select count(*) from usage_events where event_hash = ?`, startupWALInPlaceEventHash).Scan(&usageCount); err != nil {
			t.Fatalf("store.Open read WAL-only usage event: %v", err)
		}
		if usageCount != 1 {
			t.Fatalf("WAL-only usage event count = %d, want 1", usageCount)
		}
	})

	t.Run("unfinished-upgrade-reconcile", func(t *testing.T) {
		dir := t.TempDir()
		databasePath := filepath.Join(dir, "usage.sqlite")
		writeOwnedProvisioningConfig(t, dir)
		seedCopiedStore(t, databasePath)
		recordUpgradeStage(t, databasePath, string(model.UpgradeStageReconcile))
		admissionFixtureProtector(t, databasePath)
		writeStartupWALMarker(t, databasePath)
		writeStartupWALFixture(t, databasePath)

		blockStartupTempStaging(t, dir)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		paths := legacypreflight.DefaultPaths(databasePath)
		admission, err := legacypreflight.AdmitStartup(ctx, paths, legacypreflight.Options{
			UpgradeAdmission: legacypreflight.DatabaseUpgradeAdmission{DatabasePath: databasePath},
		})
		if err != nil {
			t.Fatalf("AdmitStartup unfinished Upgrade with non-empty WAL: %v", err)
		}
		defer func() {
			if err := admission.Close(); err != nil {
				t.Errorf("close admission: %v", err)
			}
		}()
		if admission.UpgradeStage != legacypreflight.UpgradeStageInProgress {
			t.Fatalf("upgrade stage = %q, want %q", admission.UpgradeStage, legacypreflight.UpgradeStageInProgress)
		}
		if admission.Surface() != legacypreflight.SurfaceUpgradeOnly {
			t.Fatalf("unfinished Upgrade surface = %q, want %q", admission.Surface(), legacypreflight.SurfaceUpgradeOnly)
		}
		if admission.Report.Observed.Consistency != "manager-fenced-wal-inplace" {
			t.Fatalf("unfinished Upgrade consistency = %q, want manager-fenced-wal-inplace", admission.Report.Observed.Consistency)
		}
	})

	t.Run("fresh-store", func(t *testing.T) {
		dir := t.TempDir()
		databasePath := filepath.Join(dir, "usage.sqlite")
		paths := legacypreflight.DefaultPaths(databasePath)
		paths.Config = filepath.Join(dir, "config.json")
		opened, err := fresh.Open(t.Context(), paths, fresh.OpenOptions{Initialize: true, AdminKey: strategyTestAdmin})
		if err != nil {
			t.Fatalf("initialize Fresh store: %v", err)
		}
		if err := opened.Close(); err != nil {
			t.Fatalf("close initialized Fresh store: %v", err)
		}
		if !freshMarkerPresent(databasePath) {
			t.Fatal("initialized Fresh store did not finalize its marker")
		}
		writeStartupWALFixture(t, databasePath)

		blockStartupTempStaging(t, dir)
		reopened, err := fresh.Open(t.Context(), paths, fresh.OpenOptions{})
		if err != nil {
			t.Fatalf("fresh.Open with non-empty WAL and blocked TMPDIR: %v", err)
		}
		defer func() {
			if err := reopened.Close(); err != nil {
				t.Errorf("close reopened Fresh store: %v", err)
			}
		}()
		if reopened.Admission.Report.Observed.Consistency != "manager-fenced-wal-inplace" {
			t.Fatalf("Fresh open consistency = %q, want manager-fenced-wal-inplace", reopened.Admission.Report.Observed.Consistency)
		}
		var value string
		if err := reopened.DB.QueryRowContext(t.Context(), `select value from settings where key = ?`, startupWALInPlaceSettingKey).Scan(&value); err != nil {
			t.Fatalf("fresh.Open read WAL-only setting: %v", err)
		}
		if value != startupWALInPlaceSettingVal {
			t.Fatalf("WAL-only setting = %q, want %q", value, startupWALInPlaceSettingVal)
		}
		var usageCount int
		if err := reopened.DB.QueryRowContext(t.Context(), `select count(*) from usage_events where event_hash = ?`, startupWALInPlaceEventHash).Scan(&usageCount); err != nil {
			t.Fatalf("fresh.Open read WAL-only usage event: %v", err)
		}
		if usageCount != 1 {
			t.Fatalf("WAL-only usage event count = %d, want 1", usageCount)
		}
	})
}
