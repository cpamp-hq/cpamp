//go:build windows

package ingress

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"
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

func TestWindowsDurableStateAncestorJunctionAndNTFSACLBoundaries(t *testing.T) {
	t.Run("ancestor NTFS junction fails closed 503 and does not create leaf through junction", func(t *testing.T) {
		base := t.TempDir()
		realParent := filepath.Join(base, "real-parent")
		if err := os.MkdirAll(realParent, 0o700); err != nil {
			t.Fatalf("mkdir realParent: %v", err)
		}
		linkParent := filepath.Join(base, "link-parent")
		mkCmd := exec.Command("cmd", "/c", "mklink", "/J", linkParent, realParent)
		if out, mkErr := mkCmd.CombinedOutput(); mkErr != nil {
			t.Fatalf("create NTFS ancestor junction %q -> %q: %v (%s)", linkParent, realParent, mkErr, string(out))
		}

		secret := "sk-win-ancestor-junction"
		leafThroughLink := filepath.Join(linkParent, "ingress-state")
		store := NewPolicyStore(
			nil,
			WithDurableStateDir(leafThroughLink),
			WithPolicyClock(winFixedNow),
			WithPolicyFailClosedOnUnknown(true),
		)
		defer func() { _ = store.Close() }()
		if diag := store.Diagnostics(); diag.DurableStateHealthy || !diag.DurableMetaFailed || !diag.DurableInitFailed {
			t.Fatalf("expected ancestor NTFS junction to fail closed, got %+v", diag)
		}
		if err := store.Apply(makeWindowsDurableSnap(secret, 1, 5)); err != nil {
			t.Fatalf("store Apply: %v", err)
		}
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		req.Header.Set("Authorization", "Bearer "+secret)
		if dec := store.EvaluateRequest(req); dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable || dec.ErrorCode != "durable_quota_state_unavailable" {
			t.Fatalf("expected 503 durable_quota_state_unavailable on ancestor junction, got %+v", dec)
		}
		if _, statErr := os.Lstat(filepath.Join(realParent, "ingress-state")); !os.IsNotExist(statErr) {
			t.Fatalf("leaf directory must not be created through ancestor junction, lstat err=%v", statErr)
		}

		// Pre-existing leaf accessed through ancestor junction must also fail closed.
		existingRealLeaf := filepath.Join(realParent, "existing-leaf")
		if err := createPrivateDirNoFollow(existingRealLeaf); err != nil {
			t.Fatalf("create existingRealLeaf: %v", err)
		}
		storeExisting := NewPolicyStore(
			nil,
			WithDurableStateDir(filepath.Join(linkParent, "existing-leaf")),
			WithPolicyClock(winFixedNow),
			WithPolicyFailClosedOnUnknown(true),
		)
		defer func() { _ = storeExisting.Close() }()
		if diag := storeExisting.Diagnostics(); diag.DurableStateHealthy || !diag.DurableMetaFailed || !diag.DurableInitFailed {
			t.Fatalf("expected pre-existing leaf under ancestor junction to fail closed, got %+v", diag)
		}
		if err := storeExisting.Apply(makeWindowsDurableSnap(secret, 1, 5)); err != nil {
			t.Fatalf("storeExisting Apply: %v", err)
		}
		req2 := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		req2.Header.Set("Authorization", "Bearer "+secret)
		if dec := storeExisting.EvaluateRequest(req2); dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable || dec.ErrorCode != "durable_quota_state_unavailable" {
			t.Fatalf("expected 503 durable_quota_state_unavailable on pre-existing leaf under junction, got %+v", dec)
		}
	})

	t.Run("pre-existing directory with permissive DACL fails closed 503", func(t *testing.T) {
		_, userSIDStr, err := currentProcessUserSID()
		if err != nil {
			t.Fatalf("currentProcessUserSID: %v", err)
		}
		cases := []struct {
			name       string
			extraSID   string
			secret     string
		}{
			{name: "Everyone S-1-1-0", extraSID: "S-1-1-0", secret: "sk-win-everyone"},
			{name: "BUILTIN Users S-1-5-32-545", extraSID: "S-1-5-32-545", secret: "sk-win-users"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				dir := filepath.Join(t.TempDir(), "permissive-state")
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatalf("mkdir %q: %v", dir, err)
				}
				sddl := fmt.Sprintf("D:P(A;OICI;FA;;;%s)(A;OICI;FA;;;SY)(A;OICI;FRFX;;;%s)", userSIDStr, tc.extraSID)
				if strings.EqualFold(userSIDStr, winWellKnownSystemSID) {
					sddl = fmt.Sprintf("D:P(A;OICI;FA;;;SY)(A;OICI;FRFX;;;%s)", tc.extraSID)
				}
				if err := applyProtectedSDDLToDir(dir, sddl); err != nil {
					t.Fatalf("apply permissive SDDL %q: %v", sddl, err)
				}
				store := NewPolicyStore(
					nil,
					WithDurableStateDir(dir),
					WithPolicyClock(winFixedNow),
					WithPolicyFailClosedOnUnknown(true),
				)
				defer func() { _ = store.Close() }()
				if diag := store.Diagnostics(); diag.DurableStateHealthy || !diag.DurableMetaFailed || !diag.DurableInitFailed {
					t.Fatalf("expected permissive DACL (%s) to fail closed, got %+v", tc.name, diag)
				}
				if err := store.Apply(makeWindowsDurableSnap(tc.secret, 1, 5)); err != nil {
					t.Fatalf("store Apply: %v", err)
				}
				req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
				req.Header.Set("Authorization", "Bearer "+tc.secret)
				if dec := store.EvaluateRequest(req); dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable || dec.ErrorCode != "durable_quota_state_unavailable" {
					t.Fatalf("expected 503 durable_quota_state_unavailable for permissive DACL (%s), got %+v", tc.name, dec)
				}
			})
		}
	})

	t.Run("existing directory with unprotected DACL succeeds with allowed trustees only and fails closed 503 with BUILTIN Users", func(t *testing.T) {
		_, userSIDStr, err := currentProcessUserSID()
		if err != nil {
			t.Fatalf("currentProcessUserSID: %v", err)
		}
		parent := filepath.Join(t.TempDir(), "protected-parent")
		if err := os.MkdirAll(parent, 0o700); err != nil {
			t.Fatalf("mkdir parent: %v", err)
		}
		parentSDDL := fmt.Sprintf("D:P(A;OICI;FA;;;%s)(A;OICI;FA;;;SY)", userSIDStr)
		if strings.EqualFold(userSIDStr, winWellKnownSystemSID) {
			parentSDDL = "D:P(A;OICI;FA;;;SY)"
		}
		if err := applyProtectedSDDLToDir(parent, parentSDDL); err != nil {
			t.Fatalf("applyProtectedSDDLToDir(%q): %v", parent, err)
		}

		dirAllowed := filepath.Join(parent, "unprotected-allowed")
		if err := os.Mkdir(dirAllowed, 0o700); err != nil {
			t.Fatalf("mkdir dirAllowed: %v", err)
		}
		allowedSDDL := fmt.Sprintf("D:(A;OICI;FA;;;%s)(A;OICI;FA;;;SY)", userSIDStr)
		if strings.EqualFold(userSIDStr, winWellKnownSystemSID) {
			allowedSDDL = "D:(A;OICI;FA;;;SY)"
		}
		if err := applySDDLToDir(dirAllowed, allowedSDDL, false); err != nil {
			t.Fatalf("applySDDLToDir(%q): %v", dirAllowed, err)
		}

		pathp, err := syscall.UTF16PtrFromString(dirAllowed)
		if err != nil {
			t.Fatalf("UTF16PtrFromString: %v", err)
		}
		h, err := syscall.CreateFile(
			pathp,
			winReadControl,
			syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE,
			nil,
			syscall.OPEN_EXISTING,
			winFileFlagBackupSemantics|winFileFlagOpenReparsePoint,
			0,
		)
		if err != nil {
			t.Fatalf("CreateFile(%q): %v", dirAllowed, err)
		}
		var sd unsafe.Pointer
		r1, _, _ := procGetSecurityInfo.Call(
			uintptr(h),
			winSEFileObject,
			winDACLSecurityInformation,
			0,
			0,
			0,
			0,
			uintptr(unsafe.Pointer(&sd)),
		)
		_ = syscall.CloseHandle(h)
		if r1 != 0 || sd == nil {
			t.Fatalf("GetSecurityInfo failed: errno=%d sd=%v", r1, sd)
		}
		var control uint16
		var revision uint32
		r1, _, e1 := procGetSecurityDescriptorControl.Call(
			uintptr(sd),
			uintptr(unsafe.Pointer(&control)),
			uintptr(unsafe.Pointer(&revision)),
		)
		_, _ = syscall.LocalFree(syscall.Handle(uintptr(sd)))
		if r1 == 0 {
			t.Fatalf("GetSecurityDescriptorControl failed: %v", e1)
		}
		if control&winSEDACLProtected != 0 {
			t.Fatalf("expected unprotected DACL (SE_DACL_PROTECTED cleared), got control=0x%x", control)
		}

		storeOK := NewPolicyStore(
			nil,
			WithDurableStateDir(dirAllowed),
			WithPolicyClock(winFixedNow),
			WithPolicyFailClosedOnUnknown(true),
		)
		if diag := storeOK.Diagnostics(); !diag.DurableStateHealthy || diag.DurableMetaFailed || diag.DurableInitFailed {
			_ = storeOK.Close()
			t.Fatalf("expected unprotected allowed-trustee directory to succeed, got %+v", diag)
		}
		if err := storeOK.Apply(makeWindowsDurableSnap("sk-win-unprotected-ok", 1, 5)); err != nil {
			_ = storeOK.Close()
			t.Fatalf("storeOK.Apply: %v", err)
		}
		reqOK := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		reqOK.Header.Set("Authorization", "Bearer sk-win-unprotected-ok")
		if dec := storeOK.EvaluateRequest(reqOK); !dec.Allowed {
			_ = storeOK.Close()
			t.Fatalf("expected allowed request on unprotected allowed-trustee directory, got %+v", dec)
		}
		_ = storeOK.Close()

		dirBad := filepath.Join(parent, "unprotected-users")
		if err := os.Mkdir(dirBad, 0o700); err != nil {
			t.Fatalf("mkdir dirBad: %v", err)
		}
		badSDDL := fmt.Sprintf("D:(A;OICI;FA;;;%s)(A;OICI;FA;;;SY)(A;OICI;FRFX;;;S-1-5-32-545)", userSIDStr)
		if strings.EqualFold(userSIDStr, winWellKnownSystemSID) {
			badSDDL = "D:(A;OICI;FA;;;SY)(A;OICI;FRFX;;;S-1-5-32-545)"
		}
		if err := applySDDLToDir(dirBad, badSDDL, false); err != nil {
			t.Fatalf("applySDDLToDir(%q): %v", dirBad, err)
		}
		storeBad := NewPolicyStore(
			nil,
			WithDurableStateDir(dirBad),
			WithPolicyClock(winFixedNow),
			WithPolicyFailClosedOnUnknown(true),
		)
		defer func() { _ = storeBad.Close() }()
		if diag := storeBad.Diagnostics(); diag.DurableStateHealthy || !diag.DurableMetaFailed || !diag.DurableInitFailed {
			t.Fatalf("expected unprotected DACL with BUILTIN Users to fail closed, got %+v", diag)
		}
		if err := storeBad.Apply(makeWindowsDurableSnap("sk-win-unprotected-users", 1, 5)); err != nil {
			t.Fatalf("storeBad.Apply: %v", err)
		}
		reqBad := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		reqBad.Header.Set("Authorization", "Bearer sk-win-unprotected-users")
		if dec := storeBad.EvaluateRequest(reqBad); dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable || dec.ErrorCode != "durable_quota_state_unavailable" {
			t.Fatalf("expected 503 durable_quota_state_unavailable on unprotected BUILTIN Users DACL, got %+v", dec)
		}
	})

	t.Run("newly created directory receives protected private DACL with userSID and SY only", func(t *testing.T) {
		_, userSIDStr, err := currentProcessUserSID()
		if err != nil {
			t.Fatalf("currentProcessUserSID: %v", err)
		}
		dir := filepath.Join(t.TempDir(), "fresh-private-state")
		ds := openDurableQuotaState(dir, winFixedNow().UnixMilli())
		defer func() { _ = ds.Close() }()
		if ds.initFailed || ds.metaFailed || ds.initErr != "" {
			t.Fatalf("openDurableQuotaState failed: initFailed=%v metaFailed=%v initErr=%q", ds.initFailed, ds.metaFailed, ds.initErr)
		}

		pathp, err := syscall.UTF16PtrFromString(dir)
		if err != nil {
			t.Fatalf("UTF16PtrFromString: %v", err)
		}
		h, err := syscall.CreateFile(
			pathp,
			winReadControl,
			syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE,
			nil,
			syscall.OPEN_EXISTING,
			winFileFlagBackupSemantics|winFileFlagOpenReparsePoint,
			0,
		)
		if err != nil {
			t.Fatalf("CreateFile(%q): %v", dir, err)
		}
		defer func() { _ = syscall.CloseHandle(h) }()

		var dacl unsafe.Pointer
		var sd unsafe.Pointer
		r1, _, _ := procGetSecurityInfo.Call(
			uintptr(h),
			winSEFileObject,
			winDACLSecurityInformation,
			0,
			0,
			uintptr(unsafe.Pointer(&dacl)),
			0,
			uintptr(unsafe.Pointer(&sd)),
		)
		if r1 != 0 || sd == nil {
			t.Fatalf("GetSecurityInfo failed: errno=%d sd=%v", r1, sd)
		}
		defer func() {
			_, _ = syscall.LocalFree(syscall.Handle(uintptr(sd)))
		}()

		var control uint16
		var revision uint32
		r1, _, e1 := procGetSecurityDescriptorControl.Call(
			uintptr(sd),
			uintptr(unsafe.Pointer(&control)),
			uintptr(unsafe.Pointer(&revision)),
		)
		if r1 == 0 {
			t.Fatalf("GetSecurityDescriptorControl failed: %v", e1)
		}
		if control&winSEDACLProtected == 0 {
			t.Fatalf("expected SE_DACL_PROTECTED (0x%x) in SD control, got 0x%x", winSEDACLProtected, control)
		}
		if dacl == nil {
			t.Fatal("expected non-nil DACL on created directory")
		}

		var aclSizeInfo winACLSizeInformation
		r1, _, e1 = procGetAclInformation.Call(
			uintptr(dacl),
			uintptr(unsafe.Pointer(&aclSizeInfo)),
			unsafe.Sizeof(aclSizeInfo),
			winACLSizeInformationClass,
		)
		if r1 == 0 {
			t.Fatalf("GetAclInformation failed: %v", e1)
		}
		gotTrustees := make(map[string]bool)
		for i := uint32(0); i < aclSizeInfo.AceCount; i++ {
			var acePtr unsafe.Pointer
			r1, _, e1 := procGetAce.Call(
				uintptr(dacl),
				uintptr(i),
				uintptr(unsafe.Pointer(&acePtr)),
			)
			if r1 == 0 || acePtr == nil {
				t.Fatalf("GetAce(%d) failed: %v", i, e1)
			}
			hdr := (*winACEHeader)(acePtr)
			if hdr.AceType != winAceTypeAccessAllowed {
				t.Fatalf("unexpected ACE %d type 0x%02x, want ACCESS_ALLOWED", i, hdr.AceType)
			}
			sidPtr := unsafe.Add(acePtr, 8)
			gotTrustees[winSIDToString(sidPtr)] = true
		}

		wantTrustees := map[string]bool{
			userSIDStr:            true,
			winWellKnownSystemSID: true,
		}
		if len(gotTrustees) != len(wantTrustees) {
			t.Fatalf("DACL trustees = %v, want exactly %v", gotTrustees, wantTrustees)
		}
		for sid := range wantTrustees {
			if !gotTrustees[sid] {
				t.Fatalf("missing expected trustee %s in DACL %v", sid, gotTrustees)
			}
		}
	})

	t.Run("createPrivateDirNoFollow fails closed on pre-existing leaf and applyProtectedSDDLToDir rejects reparse point", func(t *testing.T) {
		base := t.TempDir()
		existing := filepath.Join(base, "existing-leaf")
		if err := os.Mkdir(existing, 0o700); err != nil {
			t.Fatalf("mkdir existing: %v", err)
		}
		if err := createPrivateDirNoFollow(existing); !errors.Is(err, os.ErrExist) {
			t.Fatalf("createPrivateDirNoFollow on existing leaf = %v, want os.ErrExist", err)
		}

		realTarget := filepath.Join(base, "real-target")
		if err := os.Mkdir(realTarget, 0o700); err != nil {
			t.Fatalf("mkdir realTarget: %v", err)
		}
		junction := filepath.Join(base, "junction-target")
		mkCmd := exec.Command("cmd", "/c", "mklink", "/J", junction, realTarget)
		if out, mkErr := mkCmd.CombinedOutput(); mkErr != nil {
			t.Fatalf("create NTFS junction %q -> %q: %v (%s)", junction, realTarget, mkErr, string(out))
		}
		sddl, err := privateDirSDDLForCurrentUser(junction)
		if err != nil {
			t.Fatalf("privateDirSDDLForCurrentUser: %v", err)
		}
		if err := applyProtectedSDDLToDir(junction, sddl); err == nil {
			t.Fatal("expected applyProtectedSDDLToDir to reject reparse-point junction target")
		}
	})

	t.Run("UNC, Win32 device namespace, non-letter drive, and NTFS ADS paths fail closed", func(t *testing.T) {
		for _, bad := range []string{
			`\\server\share\ingress-state`,
			`//server/share/ingress-state`,
			`\\?\C:\custom\ingress-state`,
			`\\.\C:\custom\ingress-state`,
			`\??\C:\custom\ingress-state`,
			`\\?\UNC\server\share\ingress-state`,
			`1:\custom\ingress-state`,
			`C:\custom\ingress-state:stream`,
		} {
			store := NewPolicyStore(
				nil,
				WithDurableStateDir(bad),
				WithPolicyClock(winFixedNow),
				WithPolicyFailClosedOnUnknown(true),
			)
			diag := store.Diagnostics()
			_ = store.Close()
			if diag.DurableStateHealthy || !diag.DurableMetaFailed {
				t.Fatalf("WithDurableStateDir(%q) diag = %+v, want unhealthy fail-closed", bad, diag)
			}
		}
	})
}
