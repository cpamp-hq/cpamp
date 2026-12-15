//go:build windows

package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestWindowsPrivateDirAndACL(t *testing.T) {
	base := t.TempDir()
	privDir := filepath.Join(base, "private")
	if err := ensureWindowsPrivateDir(privDir); err != nil {
		t.Fatalf("ensureWindowsPrivateDir: %v", err)
	}

	sd, err := windows.GetNamedSecurityInfo(
		privDir,
		windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION,
	)
	if err != nil {
		t.Fatalf("GetNamedSecurityInfo: %v", err)
	}
	ctrl, _, err := sd.Control()
	if err != nil {
		t.Fatalf("sd.Control: %v", err)
	}
	if ctrl&windows.SE_DACL_PROTECTED == 0 {
		t.Fatalf("expected protected DACL on %s, got control=0x%x", privDir, ctrl)
	}

	// Verify reparse point (junction) is rejected.
	target := filepath.Join(base, "target")
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatalf("mkdir target: %v", err)
	}
	junction := filepath.Join(base, "junction")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", junction, target).CombinedOutput(); err != nil {
		t.Skipf("mklink /J unavailable in test environment: %v (%s)", err, string(out))
	}
	if err := ensureWindowsPrivateDir(junction); err == nil {
		t.Fatalf("expected ensureWindowsPrivateDir to reject junction %s", junction)
	}
	if err := ensureWindowsPrivateDir(filepath.Join(junction, "nested", "data")); err == nil {
		t.Fatalf("expected ensureWindowsPrivateDir to reject descendant of junction %s", junction)
	}
}

func TestWindowsExclusiveLockContention(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), "run", "launcher.lock")
	first, err := acquireWindowsExclusiveLock(lockPath)
	if err != nil {
		t.Fatalf("first acquireWindowsExclusiveLock: %v", err)
	}
	defer func() { _ = first.Close() }()

	if second, err := acquireWindowsExclusiveLock(lockPath); err == nil {
		_ = second.Close()
		t.Fatalf("expected second acquireWindowsExclusiveLock to fail while first holds lock")
	}

	if err := first.Close(); err != nil {
		t.Fatalf("close first lock: %v", err)
	}

	third, err := acquireWindowsExclusiveLock(lockPath)
	if err != nil {
		t.Fatalf("re-acquire after release: %v", err)
	}
	_ = third.Close()
}

func TestWindowsJobObjectSuspendedAssignAndCloseKillsChild(t *testing.T) {
	job, err := newWindowsKillOnCloseJob()
	if err != nil {
		t.Fatalf("newWindowsKillOnCloseJob: %v", err)
	}
	defer func() { _ = job.Close() }()

	cmd := exec.Command("cmd.exe", "/c", "ping -n 30 127.0.0.1 >nul")
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.CREATE_SUSPENDED | windows.CREATE_NEW_PROCESS_GROUP,
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start suspended child: %v", err)
	}
	pid := cmd.Process.Pid
	if err := job.AssignPID(pid); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatalf("AssignPID(%d): %v", pid, err)
	}
	if err := resumeWindowsProcessThreads(pid); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatalf("resumeWindowsProcessThreads(%d): %v", pid, err)
	}

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	// Closing the job must terminate the assigned child cleanly.
	if err := job.Close(); err != nil {
		t.Fatalf("job.Close: %v", err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatalf("child pid %d survived job.Close()", pid)
	}
}

func TestBuildWindowsEnvContracts(t *testing.T) {
	cfg := windowsSupervisorConfig{
		Paths: nativePathsAndAddrs{
			HomeDir:            `C:\cpamp`,
			DataDir:            `C:\cpamp\data`,
			TokenFile:          `C:\cpamp\run\runtime-token`,
			RuntimeAddr:        "127.0.0.1:18318",
			ManagerAddr:        "127.0.0.1:18319",
			IngressControlAddr: "127.0.0.1:18320",
			IngressPublicAddr:  "0.0.0.0:18317",
			RuntimeCPAAddr:     "127.0.0.1:8317",
		},
		RuntimeToken:        "secret-runtime-token-value",
		IngressControlToken: "secret-ingress-control-token",
		EnvMap: map[string]string{
			"CPAMP_RUNTIME_TOKEN":  "secret-runtime-token-value",
			"CPAMP_LAUNCHER_TOKEN": "secret-launcher-token-value",
		},
		Timings: TimingConfig{
			DrainTimeout: 15 * time.Second,
		},
	}

	mgrEnv := envSliceToMapForTest(buildWindowsManagerEnv(cfg))
	if mgrEnv["CPAMP_DEPLOYMENT_VARIANT"] != "native" {
		t.Fatalf("expected CPAMP_DEPLOYMENT_VARIANT=native, got %q", mgrEnv["CPAMP_DEPLOYMENT_VARIANT"])
	}
	if mgrEnv["CPAMP_RUNTIME_TOKEN_FILE"] != cfg.Paths.TokenFile {
		t.Fatalf("expected CPAMP_RUNTIME_TOKEN_FILE=%q, got %q", cfg.Paths.TokenFile, mgrEnv["CPAMP_RUNTIME_TOKEN_FILE"])
	}
	if _, leaked := mgrEnv["CPAMP_RUNTIME_TOKEN"]; leaked {
		t.Fatalf("CPAMP_RUNTIME_TOKEN must not be exposed to manager")
	}
	if _, leaked := mgrEnv["CPAMP_LAUNCHER_TOKEN"]; leaked {
		t.Fatalf("CPAMP_LAUNCHER_TOKEN must not be exposed to manager")
	}

	ingEnv := envSliceToMapForTest(buildWindowsIngressEnv(cfg))
	if ingEnv["CPAMP_INGRESS_ADDR"] != cfg.Paths.IngressPublicAddr {
		t.Fatalf("expected CPAMP_INGRESS_ADDR=%q, got %q", cfg.Paths.IngressPublicAddr, ingEnv["CPAMP_INGRESS_ADDR"])
	}
	if ingEnv["CPAMP_INGRESS_SHUTDOWN_TIMEOUT"] != "8s" {
		t.Fatalf("expected bounded CPAMP_INGRESS_SHUTDOWN_TIMEOUT=8s, got %q", ingEnv["CPAMP_INGRESS_SHUTDOWN_TIMEOUT"])
	}
	if ingEnv["CPAMP_INGRESS_CONTROL_TOKEN"] != cfg.IngressControlToken {
		t.Fatalf("expected CPAMP_INGRESS_CONTROL_TOKEN=%q, got %q", cfg.IngressControlToken, ingEnv["CPAMP_INGRESS_CONTROL_TOKEN"])
	}
	if _, leaked := ingEnv["CPAMP_RUNTIME_TOKEN"]; leaked {
		t.Fatalf("CPAMP_RUNTIME_TOKEN must not be exposed to ingress")
	}
	if ingEnv["CPAMP_INGRESS_STATE_DIR"] != `C:\cpamp\data\ingress-state` {
		t.Fatalf("expected default CPAMP_INGRESS_STATE_DIR=%q, got %q", `C:\cpamp\data\ingress-state`, ingEnv["CPAMP_INGRESS_STATE_DIR"])
	}

	cfg.EnvMap["CPAMP_INGRESS_STATE_DIR"] = ` C:\custom\ingress-state `
	ingOverrideEnv := envSliceToMapForTest(buildWindowsIngressEnv(cfg))
	if ingOverrideEnv["CPAMP_INGRESS_STATE_DIR"] != `C:\custom\ingress-state` {
		t.Fatalf("expected override CPAMP_INGRESS_STATE_DIR=%q, got %q", `C:\custom\ingress-state`, ingOverrideEnv["CPAMP_INGRESS_STATE_DIR"])
	}
}

func TestWindowsReadinessTrackerGenerationBound(t *testing.T) {
	lastReady := false
	tracker := newWindowsReadinessTracker(func(allReady bool) {
		lastReady = allReady
	})

	supGen1 := tracker.nextGeneration("supervisor")
	mgrGen1 := tracker.nextGeneration("manager")
	ingGen1 := tracker.nextGeneration("ingress")

	tracker.setReady("supervisor", supGen1, true)
	tracker.setReady("manager", mgrGen1, true)
	tracker.setReady("ingress", ingGen1, true)
	tracker.markInitialReady()
	if !lastReady {
		t.Fatalf("expected initial readiness to be true")
	}

	// Restart manager into generation 2 and mark it healthy.
	mgrGen2 := tracker.nextGeneration("manager")
	if lastReady {
		t.Fatalf("expected readiness to drop while manager generation 2 is starting")
	}
	if !tracker.setReady("manager", mgrGen2, true) {
		t.Fatalf("expected generation 2 readiness update to succeed")
	}
	if !lastReady {
		t.Fatalf("expected readiness to recover once manager generation 2 is ready")
	}

	// Stale exit callback from generation 1 must NOT revoke generation 2 readiness.
	if tracker.setReady("manager", mgrGen1, false) {
		t.Fatalf("expected stale generation 1 callback to be ignored")
	}
	if !lastReady {
		t.Fatalf("stale generation 1 callback must not revoke readiness of generation 2")
	}
}

func TestBoundedWindowsShutdownBudget(t *testing.T) {
	ing := boundedWindowsShutdownBudget(20*time.Second, windowsMaxIngressShutdownBudget)
	mgr := boundedWindowsShutdownBudget(15*time.Second, windowsMaxManagerShutdownBudget)
	sup := boundedWindowsShutdownBudget(15*time.Second, windowsMaxSupervisorShutdownBudget)
	if ing != 8*time.Second || mgr != 8*time.Second || sup != 8*time.Second {
		t.Fatalf("unexpected budgets: ing=%s mgr=%s sup=%s", ing, mgr, sup)
	}
	if ing+mgr+sup > 24*time.Second {
		t.Fatalf("total shutdown budget %s exceeds 24s", ing+mgr+sup)
	}
}

func TestRequestWindowsIngressDrainSendsBearerToken(t *testing.T) {
	const wantToken = "test-drain-token-1234"
	var gotAuth string
	var gotPath string
	var gotMethod string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotPath = r.URL.Path
		gotMethod = r.Method
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	addr := strings.TrimPrefix(srv.URL, "http://")
	drainFn := requestWindowsIngressDrain(addr, wantToken)
	if !drainFn(context.Background()) {
		t.Fatalf("expected drainFn to succeed")
	}
	if gotMethod != http.MethodPost || gotPath != "/internal/drain" {
		t.Fatalf("got %s %s, want POST /internal/drain", gotMethod, gotPath)
	}
	if gotAuth != "Bearer "+wantToken {
		t.Fatalf("got Authorization=%q, want %q", gotAuth, "Bearer "+wantToken)
	}
}

func envSliceToMapForTest(env []string) map[string]string {
	out := make(map[string]string, len(env))
	for _, entry := range env {
		if k, v, ok := strings.Cut(entry, "="); ok {
			out[k] = v
		}
	}
	return out
}
