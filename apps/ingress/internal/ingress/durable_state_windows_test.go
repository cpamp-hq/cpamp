//go:build windows

package ingress

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	winSubprocessEnvMode   = "CPAMP_INGRESS_WIN_HELPER"
	winSubprocessEnvDir    = "CPAMP_INGRESS_WIN_DIR"
	winSubprocessEnvReady  = "CPAMP_INGRESS_WIN_READY"
	winSubprocessEnvSecret = "CPAMP_INGRESS_WIN_SECRET"
)

func winFixedNow() time.Time {
	return time.UnixMilli(1_700_000_000_000)
}

func makeWindowsDurableSnap(secret string, rev int64, limit int64) PolicySnapshot {
	now := winFixedNow()
	return PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-win",
		Generation:     "gen-win",
		Revision:       rev,
		RestoreEpoch:   1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(4 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{
			{
				KeyID:     "key-win",
				KeyDigest: HashAPIKey(secret),
				Lifecycle: KeyLifecycleActive,
				RequestQuota: &KeyRequestQuotaSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: rev,
					Rules: []KeyRequestQuotaRule{
						{
							RuleID:      testRuleID1,
							Enforcement: QuotaEnforcementHard,
							Durability:  QuotaDurabilityCrashDurable,
							Limit:       limit,
							Window: QuotaWindowSpec{
								Kind:       QuotaWindowKindFixed,
								DurationMs: 60_000,
								AnchorMs:   now.UnixMilli(),
							},
						},
					},
				},
			},
		},
	}
}

func TestDurableStateWindowsSubprocessHelper(t *testing.T) {
	mode := os.Getenv(winSubprocessEnvMode)
	if mode == "" {
		return
	}
	dir := os.Getenv(winSubprocessEnvDir)
	readyPath := os.Getenv(winSubprocessEnvReady)
	secret := os.Getenv(winSubprocessEnvSecret)
	if secret == "" {
		secret = "sk-win-helper"
	}

	store := NewPolicyStore(
		nil,
		WithDurableStateDir(dir),
		WithPolicyClock(winFixedNow),
		WithPolicyFailClosedOnUnknown(true),
	)
	if diag := store.Diagnostics(); !diag.DurableStateHealthy {
		t.Fatalf("helper store unhealthy at startup: %+v", diag)
	}
	if err := store.Apply(makeWindowsDurableSnap(secret, 1, 5)); err != nil {
		t.Fatalf("helper store Apply failed: %v", err)
	}

	switch mode {
	case "hold_lock":
		if err := os.WriteFile(readyPath, []byte("ready"), 0o600); err != nil {
			t.Fatalf("write ready marker: %v", err)
		}
		select {}
	case "commit_then_wait":
		for i := range 3 {
			req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			req.Header.Set("Authorization", "Bearer "+secret)
			if dec := store.EvaluateRequest(req); !dec.Allowed {
				t.Fatalf("helper commit %d denied: %+v", i+1, dec)
			}
		}
		if err := os.WriteFile(readyPath, []byte("committed"), 0o600); err != nil {
			t.Fatalf("write committed marker: %v", err)
		}
		select {}
	default:
		t.Fatalf("unknown helper mode %q", mode)
	}
}

func waitForWindowsMarker(t *testing.T, markerPath string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(markerPath); err == nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for subprocess marker %q", markerPath)
}

func startWindowsHelper(t *testing.T, mode, dir, readyPath, secret string) *exec.Cmd {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	cmd := exec.Command(exe, "-test.run=^TestDurableStateWindowsSubprocessHelper$", "-test.v")
	cmd.Env = append(
		os.Environ(),
		fmt.Sprintf("%s=%s", winSubprocessEnvMode, mode),
		fmt.Sprintf("%s=%s", winSubprocessEnvDir, dir),
		fmt.Sprintf("%s=%s", winSubprocessEnvReady, readyPath),
		fmt.Sprintf("%s=%s", winSubprocessEnvSecret, secret),
	)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Start(); err != nil {
		t.Fatalf("start helper %q: %v", mode, err)
	}
	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
		}
	})
	return cmd
}

func TestWindowsDurableStateCrossProcessLockReplacementKillAndReparse(t *testing.T) {
	t.Run("cross-process LockFileEx exclusive lock contention fails closed 503", func(t *testing.T) {
		base := t.TempDir()
		dir := filepath.Join(base, "ingress-state")
		marker := filepath.Join(base, "lock.ready")
		secret := "sk-win-lock"

		cmd := startWindowsHelper(t, "hold_lock", dir, marker, secret)
		waitForWindowsMarker(t, marker, 15*time.Second)

		store2 := NewPolicyStore(
			nil,
			WithDurableStateDir(dir),
			WithPolicyClock(winFixedNow),
			WithPolicyFailClosedOnUnknown(true),
		)
		diag2 := store2.Diagnostics()
		if diag2.DurableStateHealthy || !diag2.DurableMetaFailed || !diag2.DurableInitFailed {
			_ = store2.Close()
			t.Fatalf("expected second process to fail closed on LockFileEx contention, got %+v", diag2)
		}
		if err := store2.Apply(makeWindowsDurableSnap(secret, 1, 5)); err != nil {
			_ = store2.Close()
			t.Fatalf("store2 Apply: %v", err)
		}
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		req.Header.Set("Authorization", "Bearer "+secret)
		if dec := store2.EvaluateRequest(req); dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable || dec.ErrorCode != "durable_quota_state_unavailable" {
			_ = store2.Close()
			t.Fatalf("expected 503 durable_quota_state_unavailable on lock contention, got %+v", dec)
		}
		_ = store2.Close()

		// Terminate child holder; OS must release LockFileEx so store3 acquires cleanly.
		if err := cmd.Process.Kill(); err != nil {
			t.Fatalf("kill lock holder: %v", err)
		}
		_ = cmd.Wait()

		store3 := NewPolicyStore(
			nil,
			WithDurableStateDir(dir),
			WithPolicyClock(winFixedNow),
			WithPolicyFailClosedOnUnknown(true),
		)
		defer func() { _ = store3.Close() }()
		if diag3 := store3.Diagnostics(); !diag3.DurableStateHealthy || diag3.DurableMetaFailed || diag3.DurableInitFailed {
			t.Fatalf("expected store3 healthy after lock holder termination, got %+v", diag3)
		}
	})

	t.Run("repeated MoveFileExW replacement persists exact count without stray temp files", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "ingress-state")
		secret := "sk-win-replace"
		store := NewPolicyStore(
			nil,
			WithDurableStateDir(dir),
			WithPolicyClock(winFixedNow),
			WithPolicyFailClosedOnUnknown(true),
		)
		for rev := int64(1); rev <= 5; rev++ {
			if err := store.Apply(makeWindowsDurableSnap(secret, rev, 30)); err != nil {
				_ = store.Close()
				t.Fatalf("Apply rev %d: %v", rev, err)
			}
			for j := range 5 {
				req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
				req.Header.Set("Authorization", "Bearer "+secret)
				if dec := store.EvaluateRequest(req); !dec.Allowed {
					_ = store.Close()
					t.Fatalf("rev %d req %d denied: %+v", rev, j+1, dec)
				}
			}
		}
		if err := store.Close(); err != nil {
			t.Fatalf("store.Close: %v", err)
		}

		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("ReadDir: %v", err)
		}
		for _, ent := range entries {
			if strings.Contains(ent.Name(), ".tmp.") {
				t.Fatalf("unexpected stray temp file %q after MoveFileExW replacements", ent.Name())
			}
		}

		store2 := NewPolicyStore(
			nil,
			WithDurableStateDir(dir),
			WithPolicyClock(winFixedNow),
			WithPolicyFailClosedOnUnknown(true),
		)
		defer func() { _ = store2.Close() }()
		if err := store2.Apply(makeWindowsDurableSnap(secret, 5, 30)); err != nil {
			t.Fatalf("store2 Apply: %v", err)
		}
		// 25/30 consumed before restart -> 5 more allowed, 6th denied 429.
		for i := range 5 {
			req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			req.Header.Set("Authorization", "Bearer "+secret)
			if dec := store2.EvaluateRequest(req); !dec.Allowed {
				t.Fatalf("post-restart req %d denied: %+v", i+1, dec)
			}
		}
		reqOver := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		reqOver.Header.Set("Authorization", "Bearer "+secret)
		if dec := store2.EvaluateRequest(reqOver); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("expected 429 at 30/30 after restart, got %+v", dec)
		}
	})

	t.Run("child TerminateProcess kill after durable write preserves quota count and releases lock", func(t *testing.T) {
		base := t.TempDir()
		dir := filepath.Join(base, "ingress-state")
		marker := filepath.Join(base, "commit.ready")
		secret := "sk-win-kill"

		cmd := startWindowsHelper(t, "commit_then_wait", dir, marker, secret)
		waitForWindowsMarker(t, marker, 15*time.Second)

		if err := cmd.Process.Kill(); err != nil {
			t.Fatalf("TerminateProcess Kill: %v", err)
		}
		_ = cmd.Wait()

		store := NewPolicyStore(
			nil,
			WithDurableStateDir(dir),
			WithPolicyClock(winFixedNow),
			WithPolicyFailClosedOnUnknown(true),
		)
		defer func() { _ = store.Close() }()
		if diag := store.Diagnostics(); !diag.DurableStateHealthy {
			t.Fatalf("expected store healthy after child TerminateProcess, got %+v", diag)
		}
		if err := store.Apply(makeWindowsDurableSnap(secret, 1, 5)); err != nil {
			t.Fatalf("store Apply: %v", err)
		}
		// Child committed 3/5 before TerminateProcess -> exactly 2 more succeed, 3rd hits 429.
		for i := range 2 {
			req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			req.Header.Set("Authorization", "Bearer "+secret)
			if dec := store.EvaluateRequest(req); !dec.Allowed {
				t.Fatalf("remaining req %d denied: %+v", i+1, dec)
			}
		}
		reqOver := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		reqOver.Header.Set("Authorization", "Bearer "+secret)
		if dec := store.EvaluateRequest(reqOver); dec.Allowed || dec.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("expected 429 at 5/5 after TerminateProcess recovery, got %+v", dec)
		}
	})

	t.Run("reparse point and write failure fail closed 503 without corrupting intact state", func(t *testing.T) {
		base := t.TempDir()
		dir := filepath.Join(base, "ingress-state")
		secret := "sk-win-reparse"

		store1 := NewPolicyStore(
			nil,
			WithDurableStateDir(dir),
			WithPolicyClock(winFixedNow),
			WithPolicyFailClosedOnUnknown(true),
		)
		if err := store1.Apply(makeWindowsDurableSnap(secret, 1, 5)); err != nil {
			_ = store1.Close()
			t.Fatalf("store1 Apply: %v", err)
		}
		req1 := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		req1.Header.Set("Authorization", "Bearer "+secret)
		if dec := store1.EvaluateRequest(req1); !dec.Allowed {
			_ = store1.Close()
			t.Fatalf("store1 req1 denied: %+v", dec)
		}
		if err := store1.Close(); err != nil {
			t.Fatalf("store1.Close: %v", err)
		}

		statePath := filepath.Join(dir, durableQuotaStateFileName)
		beforeBytes, err := os.ReadFile(statePath)
		if err != nil {
			t.Fatalf("read intact quota-state.json: %v", err)
		}

		// Create an NTFS directory junction (reparse point; works without admin privileges).
		junctionDir := filepath.Join(base, "junction-state")
		mkCmd := exec.Command("cmd", "/c", "mklink", "/J", junctionDir, dir)
		if out, mkErr := mkCmd.CombinedOutput(); mkErr != nil {
			t.Fatalf("create NTFS junction %q -> %q: %v (%s)", junctionDir, dir, mkErr, string(out))
		}
		storeJunction := NewPolicyStore(
			nil,
			WithDurableStateDir(junctionDir),
			WithPolicyClock(winFixedNow),
			WithPolicyFailClosedOnUnknown(true),
		)
		if diag := storeJunction.Diagnostics(); diag.DurableStateHealthy || !diag.DurableMetaFailed || !diag.DurableInitFailed {
			_ = storeJunction.Close()
			t.Fatalf("expected NTFS reparse junction to fail closed, got %+v", diag)
		}
		if err := storeJunction.Apply(makeWindowsDurableSnap(secret, 1, 5)); err != nil {
			_ = storeJunction.Close()
			t.Fatalf("storeJunction Apply: %v", err)
		}
		reqJ := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		reqJ.Header.Set("Authorization", "Bearer "+secret)
		if dec := storeJunction.EvaluateRequest(reqJ); dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable {
			_ = storeJunction.Close()
			t.Fatalf("expected 503 on reparse-point directory, got %+v", dec)
		}
		_ = storeJunction.Close()

		// Also verify write failure leaves intact quota-state.json untouched while returning 503.
		storeReal := NewPolicyStore(
			nil,
			WithDurableStateDir(dir),
			WithPolicyClock(winFixedNow),
			WithPolicyFailClosedOnUnknown(true),
		)
		defer func() { _ = storeReal.Close() }()
		if err := storeReal.Apply(makeWindowsDurableSnap(secret, 1, 5)); err != nil {
			t.Fatalf("storeReal Apply: %v", err)
		}
		storeReal.durableState.setTestHooks(nil, nil, func() error {
			return os.ErrPermission
		}, nil, nil)
		reqFail := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		reqFail.Header.Set("Authorization", "Bearer "+secret)
		if dec := storeReal.EvaluateRequest(reqFail); dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("expected 503 on write failure, got %+v", dec)
		}

		afterBytes, err := os.ReadFile(statePath)
		if err != nil {
			t.Fatalf("read quota-state.json after failures: %v", err)
		}
		if !bytes.Equal(beforeBytes, afterBytes) {
			t.Fatalf("intact quota-state.json modified across reparse/write failures")
		}
	})
}
