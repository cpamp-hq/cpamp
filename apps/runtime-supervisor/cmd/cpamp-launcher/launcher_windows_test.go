//go:build windows

package main

import (
	"context"
	"io"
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

func TestWindowsContendingInstanceDoesNotModifySharedPrivateDirACL(t *testing.T) {
	base := t.TempDir()
	runDir := filepath.Join(base, "run")
	sharedDataDir := filepath.Join(base, "data")
	if err := os.MkdirAll(sharedDataDir, 0o700); err != nil {
		t.Fatalf("mkdir sharedDataDir: %v", err)
	}

	readDACL := func(p string) (string, windows.SECURITY_DESCRIPTOR_CONTROL) {
		t.Helper()
		sd, err := windows.GetNamedSecurityInfo(p, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
		if err != nil {
			t.Fatalf("GetNamedSecurityInfo(%s): %v", p, err)
		}
		ctrl, _, err := sd.Control()
		if err != nil {
			t.Fatalf("sd.Control(%s): %v", p, err)
		}
		return sd.String(), ctrl
	}

	sddlBefore, ctrlBefore := readDACL(sharedDataDir)

	if err := bootstrapWindowsLockDir(runDir); err != nil {
		t.Fatalf("bootstrapWindowsLockDir: %v", err)
	}
	firstLock, err := acquireWindowsExclusiveLock(filepath.Join(runDir, "launcher.lock"))
	if err != nil {
		t.Fatalf("acquire first launcher.lock: %v", err)
	}
	defer func() { _ = firstLock.Close() }()

	ops := windowsStartupLockOps{
		BootstrapLockDir: bootstrapWindowsLockDir,
		AcquireLock: func(lockPath string) (io.Closer, error) {
			return acquireWindowsExclusiveLock(lockPath)
		},
		EnsurePrivateDir: ensureWindowsPrivateDir,
	}
	privateDirs := []string{sharedDataDir, runDir}

	if contendingLock, err := prepareWindowsPrivateDirsUnderLock(runDir, sharedDataDir, nil, privateDirs, ops); err == nil {
		_ = contendingLock.Close()
		t.Fatalf("expected contending prepareWindowsPrivateDirsUnderLock to fail while launcher.lock is held")
	}

	sddlAfter, ctrlAfter := readDACL(sharedDataDir)
	if sddlAfter != sddlBefore || ctrlAfter != ctrlBefore {
		t.Fatalf("contending instance modified shared directory DACL:\nbefore: ctrl=0x%x sddl=%s\nafter:  ctrl=0x%x sddl=%s", ctrlBefore, sddlBefore, ctrlAfter, sddlAfter)
	}

	if err := firstLock.Close(); err != nil {
		t.Fatalf("close first lock: %v", err)
	}

	acquired, err := prepareWindowsPrivateDirsUnderLock(runDir, sharedDataDir, nil, privateDirs, ops)
	if err != nil {
		t.Fatalf("prepareWindowsPrivateDirsUnderLock after release: %v", err)
	}
	defer func() { _ = acquired.Close() }()

	for _, dir := range privateDirs {
		_, ctrl := readDACL(dir)
		if ctrl&windows.SE_DACL_PROTECTED == 0 {
			t.Fatalf("expected protected DACL on %s after acquiring lock, got control=0x%x", dir, ctrl)
		}
	}
}

func TestWindowsDifferentRunDirSameDataDirDoesNotModifySharedACL(t *testing.T) {
	base := t.TempDir()
	runDirA := filepath.Join(base, "run-a")
	runDirB := filepath.Join(base, "run-b")
	sharedDataDir := filepath.Join(base, "shared-data")
	if err := os.MkdirAll(sharedDataDir, 0o700); err != nil {
		t.Fatalf("mkdir sharedDataDir: %v", err)
	}

	readDACL := func(p string) (string, windows.SECURITY_DESCRIPTOR_CONTROL) {
		t.Helper()
		sd, err := windows.GetNamedSecurityInfo(p, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
		if err != nil {
			t.Fatalf("GetNamedSecurityInfo(%s): %v", p, err)
		}
		ctrl, _, err := sd.Control()
		if err != nil {
			t.Fatalf("sd.Control(%s): %v", p, err)
		}
		return sd.String(), ctrl
	}

	ops := windowsStartupLockOps{
		BootstrapLockDir: bootstrapWindowsLockDir,
		AcquireLock: func(lockPath string) (io.Closer, error) {
			return acquireWindowsExclusiveLock(lockPath)
		},
		EnsurePrivateDir: ensureWindowsPrivateDir,
	}

	// Instance A holds both run-a/launcher.lock and shared-data/.cpamp-data.lock
	// via a raw lock without mutating sharedDataDir's DACL yet, simulating an active
	// owner whose custom DACL must not be rewritten by a contending launcher.
	sddlBefore, ctrlBefore := readDACL(sharedDataDir)
	dataLockA, err := acquireWindowsExclusiveLock(filepath.Join(sharedDataDir, ".cpamp-data.lock"))
	if err != nil {
		t.Fatalf("acquire instance A data lock: %v", err)
	}
	defer func() { _ = dataLockA.Close() }()

	// Instance B uses a different runDirB but the same sharedDataDir.
	if lockB, err := prepareWindowsPrivateDirsUnderLock(runDirB, sharedDataDir, nil, []string{sharedDataDir, runDirB}, ops); err == nil {
		_ = lockB.Close()
		t.Fatalf("expected instance B with different RunDir and same DataDir to fail on .cpamp-data.lock")
	}

	sddlAfter, ctrlAfter := readDACL(sharedDataDir)
	if sddlAfter != sddlBefore || ctrlAfter != ctrlBefore {
		t.Fatalf("contending instance B modified sharedDataDir DACL:\nbefore: ctrl=0x%x sddl=%s\nafter:  ctrl=0x%x sddl=%s", ctrlBefore, sddlBefore, ctrlAfter, sddlAfter)
	}

	// Also verify run-b/launcher.lock was cleanly released by instance B on failure.
	reacquireB, err := acquireWindowsExclusiveLock(filepath.Join(runDirB, "launcher.lock"))
	if err != nil {
		t.Fatalf("expected run-b/launcher.lock to be released after data-lock contention: %v", err)
	}
	_ = reacquireB.Close()

	// Once instance A releases .cpamp-data.lock, instance A/B can acquire cleanly.
	_ = dataLockA.Close()
	lockA, err := prepareWindowsPrivateDirsUnderLock(runDirA, sharedDataDir, nil, []string{sharedDataDir, runDirA}, ops)
	if err != nil {
		t.Fatalf("prepareWindowsPrivateDirsUnderLock for runDirA after release: %v", err)
	}
	defer func() { _ = lockA.Close() }()
}

func TestWindowsSameRunAndDataDirHoldsDataLockAndExternalSharedDirLock(t *testing.T) {
	base := t.TempDir()
	sharedDir := filepath.Join(base, "shared-run-data")
	runDirB := filepath.Join(base, "run-b")
	sharedLogDir := filepath.Join(base, "shared-logs")
	if err := os.MkdirAll(sharedDir, 0o700); err != nil {
		t.Fatalf("mkdir sharedDir: %v", err)
	}
	if err := os.MkdirAll(sharedLogDir, 0o700); err != nil {
		t.Fatalf("mkdir sharedLogDir: %v", err)
	}

	ops := windowsStartupLockOps{
		BootstrapLockDir: bootstrapWindowsLockDir,
		AcquireLock: func(lockPath string) (io.Closer, error) {
			return acquireWindowsExclusiveLock(lockPath)
		},
		EnsurePrivateDir: ensureWindowsPrivateDir,
	}

	// Instance A: RunDir == DataDir == sharedDir, plus external sharedLogDir.
	lockA, err := prepareWindowsPrivateDirsUnderLock(sharedDir, sharedDir, []string{sharedLogDir}, []string{sharedDir, sharedLogDir}, ops)
	if err != nil {
		t.Fatalf("instance A acquire: %v", err)
	}
	defer func() { _ = lockA.Close() }()

	// 1. Instance B with RunDir=runDirB and DataDir=sharedDir must contend on sharedDir/.cpamp-data.lock.
	if lockB, err := prepareWindowsPrivateDirsUnderLock(runDirB, sharedDir, nil, []string{sharedDir, runDirB}, ops); err == nil {
		_ = lockB.Close()
		t.Fatalf("expected instance B to fail on sharedDir/.cpamp-data.lock when instance A has RunDir == DataDir")
	}

	// 2. storage-check lock on sharedDir/.cpamp-data.lock must contend with Instance A.
	if scLock, err := acquireWindowsExclusiveLock(filepath.Join(sharedDir, ".cpamp-data.lock")); err == nil {
		_ = scLock.Close()
		t.Fatalf("expected storage-check to contend on sharedDir/.cpamp-data.lock when instance A has RunDir == DataDir")
	}

	// 3. Instance C with completely separate RunDir and DataDir sharing sharedLogDir must contend on sharedLogDir/.cpamp-dir.lock.
	runDirC := filepath.Join(base, "run-c")
	dataDirC := filepath.Join(base, "data-c")
	if lockC, err := prepareWindowsPrivateDirsUnderLock(runDirC, dataDirC, []string{sharedLogDir}, []string{dataDirC, runDirC, sharedLogDir}, ops); err == nil {
		_ = lockC.Close()
		t.Fatalf("expected instance C to fail on sharedLogDir/.cpamp-dir.lock")
	}
}

func TestWindowsAsymmetricRuntimeNestedAndSharedParentLockContention(t *testing.T) {
	base := t.TempDir()
	ops := windowsStartupLockOps{
		BootstrapLockDir: bootstrapWindowsLockDir,
		AcquireLock: func(lockPath string) (io.Closer, error) {
			return acquireWindowsExclusiveLock(lockPath)
		},
		EnsurePrivateDir: ensureWindowsPrivateDir,
	}

	// 1. Asymmetric default RuntimeRoot (A\data\runtime) vs external RuntimeRoot on B.
	runA := filepath.Join(base, "a", "run")
	dataA := filepath.Join(base, "a", "data")
	rtA := filepath.Join(dataA, "runtime")
	runB := filepath.Join(base, "b", "run")
	dataB := filepath.Join(base, "b", "data")
	lockA, err := prepareWindowsPrivateDirsUnderLock(runA, dataA, []string{rtA}, []string{dataA, runA, rtA}, ops)
	if err != nil {
		t.Fatalf("instance A asymmetric runtime acquire: %v", err)
	}
	if lockB, err := prepareWindowsPrivateDirsUnderLock(runB, dataB, []string{rtA}, []string{dataB, runB, rtA}, ops); err == nil {
		_ = lockB.Close()
		t.Fatalf("expected instance B to contend with instance A on %s/.cpamp-dir.lock", rtA)
	}
	// storage-check on rtA must also contend via dual lock (.cpamp-data.lock + .cpamp-dir.lock).
	if lockSC, err := prepareWindowsPrivateDirsUnderLock("", rtA, nil, []string{rtA}, ops); err == nil {
		_ = lockSC.Close()
		t.Fatalf("expected storage-check on %s to contend with active instance holding .cpamp-dir.lock", rtA)
	}
	_ = lockA.Close()

	// 2. Nested external roots (shared vs shared\sub) intersect on shared\sub\.cpamp-dir.lock.
	sharedExt := filepath.Join(base, "shared-ext")
	sharedSub := filepath.Join(sharedExt, "sub")
	lockExtA, err := prepareWindowsPrivateDirsUnderLock(runA, dataA, []string{sharedExt, sharedSub}, []string{dataA, runA, sharedExt, sharedSub}, ops)
	if err != nil {
		t.Fatalf("instance A nested external acquire: %v", err)
	}
	if lockExtB, err := prepareWindowsPrivateDirsUnderLock(runB, dataB, []string{sharedSub}, []string{dataB, runB, sharedSub}, ops); err == nil {
		_ = lockExtB.Close()
		t.Fatalf("expected nested instance B to contend on %s/.cpamp-dir.lock", sharedSub)
	}
	_ = lockExtA.Close()

	// 3. Shared custom PID/Log/ErrLog/Token parent directories contend on <parent>\.cpamp-dir.lock.
	for _, label := range []string{"pid-parent", "log-parent", "errlog-parent", "token-parent"} {
		sharedParent := filepath.Join(base, label)
		lock1, err := prepareWindowsPrivateDirsUnderLock(runA, dataA, []string{sharedParent}, []string{dataA, runA}, ops)
		if err != nil {
			t.Fatalf("instance 1 acquire (%s): %v", label, err)
		}
		if lock2, err := prepareWindowsPrivateDirsUnderLock(runB, dataB, []string{sharedParent}, []string{dataB, runB}, ops); err == nil {
			_ = lock2.Close()
			t.Fatalf("expected instance 2 to contend on %s/.cpamp-dir.lock", sharedParent)
		}
		_ = lock1.Close()
	}
}

func TestWindowsUpgradeSwapLockRejectsDirectoryAndReparsePoint(t *testing.T) {
	homeDir := t.TempDir()
	lockPath := filepath.Join(homeDir, ".upgrade.lock")
	if err := os.MkdirAll(lockPath, 0o700); err != nil {
		t.Fatalf("mkdir .upgrade.lock: %v", err)
	}
	if err := checkNativeUpgradeSwapLockWindows(homeDir); err == nil {
		t.Fatalf("expected checkNativeUpgradeSwapLockWindows to fail closed when .upgrade.lock is a directory")
	}

	homeDir2 := t.TempDir()
	target := filepath.Join(homeDir2, "real-lock-dir")
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatalf("mkdir target: %v", err)
	}
	junction := filepath.Join(homeDir2, ".upgrade.lock")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", junction, target).CombinedOutput(); err != nil {
		t.Skipf("mklink /J unavailable in test environment: %v (%s)", err, string(out))
	}
	if err := checkNativeUpgradeSwapLockWindows(homeDir2); err == nil {
		t.Fatalf("expected checkNativeUpgradeSwapLockWindows to fail closed on reparse point .upgrade.lock")
	}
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
			JournalPath:        `C:\cpamp\data\runtime\supervisor\operations.sqlite`,
			TokenFile:          `C:\cpamp\run\runtime-token`,
			RuntimeAddr:        "127.0.0.1:18318",
			ManagerAddr:        "127.0.0.1:18319",
			IngressControlAddr: "127.0.0.1:18320",
			IngressPublicAddr:  "0.0.0.0:18317",
			RuntimeCPAAddr:     "127.0.0.1:8317",
		},
		Bins: windowsNativeBinaries{
			CPA:         `C:\cpamp\bin\cli-proxy-api.exe`,
			CPAManifest: `C:\cpamp\share\cpamp\runtime\cpa-artifact.json`,
		},
		RuntimeToken:         "secret-runtime-token-value",
		IngressControlToken:  "secret-ingress-control-token",
		ManagerInternalToken: "secret-manager-internal-token",
		EnvMap: map[string]string{
			"SystemRoot":                      `C:\Windows`,
			"Path":                            `C:\Windows\System32`,
			"ComSpec":                         `C:\Windows\System32\cmd.exe`,
			"Temp":                            `C:\Temp`,
			"UserProfile":                     `C:\Users\cpamp`,
			"ProgramFiles(x86)":               `C:\Program Files (x86)`,
			"Tz":                              "UTC",
			"http_proxy":                      " http://127.0.0.1:7890 ",
			"HTTPS_PROXY":                     " http://127.0.0.1:7891 ",
			"no_proxy":                        " localhost,127.0.0.1 ",
			"ALL_PROXY":                       "socks5://127.0.0.1:1080",
			"gomemlimit":                      " 128MiB ",
			"cpamp_runtime_cpa_gomemlimit":    " 256MiB ",
			"cpamp_policy_snapshot_enabled":   " false ",
			"cpamp_trusted_proxies":           " 127.0.0.1 ",
			"CPAMP_RUNTIME_TOKEN":             "secret-runtime-token-value",
			"cpamp_runtime_token":             "mixed-case-runtime-token",
			"CPAMP_RUNTIME_TOKEN_FILE":        `C:\cpamp\run\wrong-token`,
			"CPAMP_LAUNCHER_TOKEN":            "secret-launcher-token-value",
			"cpamp_launcher_token":            "lowercase-launcher-token",
			"cpamp_launcher_control_url":      "http://127.0.0.1:9083",
			"CpAmP_LaUnChEr_CuStOm":           "custom-launcher-secret",
			"cpamp_trial_hold":                "1",
			"cpamp_storage_id":                "storage-123",
			"cpamp_active_slot":               "v2.0.0",
			"cpamp_ingress_control_token":     "parent-shadow-ingress-token",
			"cpamp_ingress_control_token_file": `C:\cpamp\run\ingress-control-token`,
			"cpamp_manager_internal_token":    "parent-shadow-manager-token",
			"CPAMP_PUBLIC_ORIGIN":             "https://cpamp.example.com",
			"MANAGEMENT_PASSWORD":             "super-secret-password",
			"example_secret":                  "must-not-leak",
			"CPAMP_CUSTOM_SECRET":             "unlisted-cpamp-value",
			"UNLISTED_HOST_SECRET":            "unlisted-host-value",
			"MYSQL_DSN":                       "user:pass@tcp(127.0.0.1:3306)/cpamp",
			"REDIS_PASSWORD":                  "redis-secret-value",
			"CPAMP_RUNTIME_CPA_UID":           "10001",
			"CPAMP_RUNTIME_CPA_GID":           "10001",
		},
		Timings: TimingConfig{
			DrainTimeout: 15 * time.Second,
		},
	}

	assertNoCaseInsensitiveKey := func(t *testing.T, role string, env map[string]string, forbidden ...string) {
		t.Helper()
		for k := range env {
			for _, target := range forbidden {
				if strings.EqualFold(k, target) {
					t.Fatalf("%s env leaked %s (as %s)", role, target, k)
				}
			}
		}
	}
	assertNoDuplicateCaseKeys := func(t *testing.T, role string, raw []string) {
		t.Helper()
		seen := make(map[string]string, len(raw))
		for _, entry := range raw {
			k, _, ok := strings.Cut(entry, "=")
			if !ok {
				continue
			}
			upper := strings.ToUpper(k)
			if prev, dup := seen[upper]; dup {
				t.Fatalf("%s env has duplicate case-insensitive keys: %q and %q", role, prev, k)
			}
			seen[upper] = k
		}
	}

	supRaw := buildWindowsSupervisorEnv(cfg)
	assertNoDuplicateCaseKeys(t, "supervisor", supRaw)
	supEnv := envSliceToMapForTest(supRaw)
	if supEnv["SystemRoot"] != `C:\Windows` || supEnv["Path"] != `C:\Windows\System32` || supEnv["ComSpec"] != `C:\Windows\System32\cmd.exe` ||
		supEnv["Temp"] != `C:\Temp` || supEnv["UserProfile"] != `C:\Users\cpamp` || supEnv["ProgramFiles(x86)"] != `C:\Program Files (x86)` || supEnv["Tz"] != "UTC" {
		t.Fatalf("supervisor missing expected OS env vars: %#v", supEnv)
	}
	if supEnv["HTTP_PROXY"] != "http://127.0.0.1:7890" || supEnv["HTTPS_PROXY"] != "http://127.0.0.1:7891" || supEnv["NO_PROXY"] != "localhost,127.0.0.1" {
		t.Fatalf("supervisor missing canonical proxy env vars: %#v", supEnv)
	}
	if supEnv["GOMEMLIMIT"] != "128MiB" || supEnv["CPAMP_RUNTIME_CPA_GOMEMLIMIT"] != "256MiB" {
		t.Fatalf("supervisor missing GOMEMLIMIT vars: %#v", supEnv)
	}
	if supEnv["CPAMP_RUNTIME_ADDR"] != cfg.Paths.RuntimeAddr ||
		supEnv["CPAMP_RUNTIME_IDENTITY"] != DefaultRuntimeIdentity ||
		supEnv["CPAMP_RUNTIME_TOKEN"] != cfg.RuntimeToken ||
		supEnv["CPAMP_RUNTIME_JOURNAL_PATH"] != cfg.Paths.JournalPath ||
		supEnv["CPAMP_CPA_EXECUTABLE"] != cfg.Bins.CPA ||
		supEnv["CPAMP_CPA_ARTIFACT_MANIFEST"] != cfg.Bins.CPAManifest ||
		supEnv["CPAMP_RUNTIME_CPA_ADDR"] != cfg.Paths.RuntimeCPAAddr ||
		supEnv["CPAMP_RUNTIME_CPA_LISTEN_LOOPBACK"] != "1" {
		t.Fatalf("supervisor missing forced runtime vars: %#v", supEnv)
	}
	assertNoCaseInsensitiveKey(t, "supervisor", supEnv,
		"ALL_PROXY",
		"CPAMP_RUNTIME_TOKEN_FILE",
		"CPAMP_PUBLIC_ORIGIN",
		"CPAMP_INGRESS_CONTROL_TOKEN",
		"CPAMP_INGRESS_CONTROL_TOKEN_FILE",
		"CPAMP_MANAGER_INTERNAL_TOKEN",
		"CPAMP_LAUNCHER_TOKEN",
		"CPAMP_LAUNCHER_CONTROL_URL",
		"CPAMP_LAUNCHER_CUSTOM",
		"CPAMP_RUNTIME_CPA_UID",
		"CPAMP_RUNTIME_CPA_GID",
		"MANAGEMENT_PASSWORD",
		"EXAMPLE_SECRET",
		"CPAMP_POLICY_SNAPSHOT_ENABLED",
	)

	mgrRaw := buildWindowsManagerEnv(cfg)
	assertNoDuplicateCaseKeys(t, "manager", mgrRaw)
	mgrEnv := envSliceToMapForTest(mgrRaw)
	if mgrEnv["CPAMP_DEPLOYMENT_VARIANT"] != "native" {
		t.Fatalf("expected CPAMP_DEPLOYMENT_VARIANT=native, got %q", mgrEnv["CPAMP_DEPLOYMENT_VARIANT"])
	}
	if mgrEnv["CPAMP_RUNTIME_TOKEN_FILE"] != cfg.Paths.TokenFile {
		t.Fatalf("expected CPAMP_RUNTIME_TOKEN_FILE=%q, got %q", cfg.Paths.TokenFile, mgrEnv["CPAMP_RUNTIME_TOKEN_FILE"])
	}
	if mgrEnv["CPAMP_GATEWAY_URL"] != "http://"+cfg.Paths.RuntimeCPAAddr {
		t.Fatalf("expected CPAMP_GATEWAY_URL=%q, got %q", "http://"+cfg.Paths.RuntimeCPAAddr, mgrEnv["CPAMP_GATEWAY_URL"])
	}
	emptyGatewayCfg := cfg
	emptyGatewayCfg.Paths.RuntimeCPAAddr = ""
	emptyGatewayEnv := envSliceToMapForTest(buildWindowsManagerEnv(emptyGatewayCfg))
	if emptyGatewayEnv["CPAMP_GATEWAY_URL"] != "http://"+DefaultRuntimeCPAAddr {
		t.Fatalf("expected empty RuntimeCPAAddr CPAMP_GATEWAY_URL=%q, got %q", "http://"+DefaultRuntimeCPAAddr, emptyGatewayEnv["CPAMP_GATEWAY_URL"])
	}
	if mgrEnv["CPAMP_INGRESS_CONTROL_TOKEN"] != cfg.IngressControlToken {
		t.Fatalf("expected manager CPAMP_INGRESS_CONTROL_TOKEN=%q, got %q", cfg.IngressControlToken, mgrEnv["CPAMP_INGRESS_CONTROL_TOKEN"])
	}
	if mgrEnv["CPAMP_MANAGER_INTERNAL_TOKEN"] != cfg.ManagerInternalToken {
		t.Fatalf("expected manager CPAMP_MANAGER_INTERNAL_TOKEN=%q, got %q", cfg.ManagerInternalToken, mgrEnv["CPAMP_MANAGER_INTERNAL_TOKEN"])
	}
	assertNoCaseInsensitiveKey(t, "supervisor", supEnv,
		"CPAMP_CUSTOM_SECRET",
		"UNLISTED_HOST_SECRET",
		"MYSQL_DSN",
		"REDIS_PASSWORD",
	)
	if mgrEnv["CPAMP_PUBLIC_ORIGIN"] != "https://cpamp.example.com" {
		t.Fatalf("expected manager to keep CPAMP_PUBLIC_ORIGIN, got %q", mgrEnv["CPAMP_PUBLIC_ORIGIN"])
	}
	assertNoCaseInsensitiveKey(t, "manager", mgrEnv,
		"CPAMP_RUNTIME_TOKEN",
		"CPAMP_LAUNCHER_TOKEN",
		"CPAMP_LAUNCHER_CONTROL_URL",
		"CPAMP_LAUNCHER_TOKEN_FILE",
		"CPAMP_LAUNCHER_CONTROL_ADDR",
		"CPAMP_LAUNCHER_CUSTOM",
		"CPAMP_TRIAL_HOLD",
		"CPAMP_STORAGE_ID",
		"CPAMP_ACTIVE_SLOT",
	)

	ingRaw := buildWindowsIngressEnv(cfg)
	assertNoDuplicateCaseKeys(t, "ingress", ingRaw)
	ingEnv := envSliceToMapForTest(ingRaw)
	if ingEnv["SystemRoot"] != `C:\Windows` || ingEnv["Path"] != `C:\Windows\System32` || ingEnv["Temp"] != `C:\Temp` {
		t.Fatalf("ingress missing expected OS env vars: %#v", ingEnv)
	}
	if ingEnv["CPAMP_POLICY_SNAPSHOT_ENABLED"] != "false" || ingEnv["CPAMP_TRUSTED_PROXIES"] != "127.0.0.1" {
		t.Fatalf("ingress missing canonical governance vars: %#v", ingEnv)
	}
	if ingEnv["GOMEMLIMIT"] != "128MiB" {
		t.Fatalf("ingress missing GOMEMLIMIT=128MiB: %#v", ingEnv)
	}
	if ingEnv["CPAMP_INGRESS_ADDR"] != cfg.Paths.IngressPublicAddr {
		t.Fatalf("expected CPAMP_INGRESS_ADDR=%q, got %q", cfg.Paths.IngressPublicAddr, ingEnv["CPAMP_INGRESS_ADDR"])
	}
	if ingEnv["CPAMP_INGRESS_SHUTDOWN_TIMEOUT"] != "8s" {
		t.Fatalf("expected bounded CPAMP_INGRESS_SHUTDOWN_TIMEOUT=8s, got %q", ingEnv["CPAMP_INGRESS_SHUTDOWN_TIMEOUT"])
	}
	if ingEnv["CPAMP_INGRESS_CONTROL_TOKEN"] != cfg.IngressControlToken {
		t.Fatalf("expected CPAMP_INGRESS_CONTROL_TOKEN=%q, got %q", cfg.IngressControlToken, ingEnv["CPAMP_INGRESS_CONTROL_TOKEN"])
	}
	if ingEnv["CPAMP_MANAGER_INTERNAL_TOKEN"] != cfg.ManagerInternalToken {
		t.Fatalf("expected CPAMP_MANAGER_INTERNAL_TOKEN=%q, got %q", cfg.ManagerInternalToken, ingEnv["CPAMP_MANAGER_INTERNAL_TOKEN"])
	}
	assertNoCaseInsensitiveKey(t, "ingress", ingEnv,
		"CPAMP_CUSTOM_SECRET",
		"UNLISTED_HOST_SECRET",
		"MYSQL_DSN",
		"REDIS_PASSWORD",
		"CPAMP_RUNTIME_CPA_GOMEMLIMIT",
	)
	noTokCfg := cfg
	noTokCfg.IngressControlToken = ""
	noTokIngEnv := envSliceToMapForTest(buildWindowsIngressEnv(noTokCfg))
	if _, present := noTokIngEnv["CPAMP_INGRESS_CONTROL_TOKEN"]; present {
		t.Fatalf("CPAMP_INGRESS_CONTROL_TOKEN must not be inherited when config token is empty")
	}
	if mgrEnv["CPAMP_INGRESS_CONTROL_TOKEN"] != ingEnv["CPAMP_INGRESS_CONTROL_TOKEN"] ||
		mgrEnv["CPAMP_MANAGER_INTERNAL_TOKEN"] != ingEnv["CPAMP_MANAGER_INTERNAL_TOKEN"] {
		t.Fatalf("manager and ingress control-plane tokens diverged: mgr=(%q,%q) ing=(%q,%q)",
			mgrEnv["CPAMP_INGRESS_CONTROL_TOKEN"], mgrEnv["CPAMP_MANAGER_INTERNAL_TOKEN"],
			ingEnv["CPAMP_INGRESS_CONTROL_TOKEN"], ingEnv["CPAMP_MANAGER_INTERNAL_TOKEN"])
	}
	assertNoCaseInsensitiveKey(t, "ingress", ingEnv,
		"CPAMP_RUNTIME_TOKEN",
		"CPAMP_RUNTIME_TOKEN_FILE",
		"CPAMP_LAUNCHER_TOKEN",
		"CPAMP_LAUNCHER_CONTROL_URL",
		"CPAMP_LAUNCHER_CUSTOM",
		"CPAMP_PUBLIC_ORIGIN",
		"MANAGEMENT_PASSWORD",
		"EXAMPLE_SECRET",
		"HTTP_PROXY",
		"HTTPS_PROXY",
		"NO_PROXY",
		"CPAMP_RUNTIME_CPA_GOMEMLIMIT",
		"CPAMP_INGRESS_CONTROL_TOKEN_FILE",
	)
	if ingEnv["CPAMP_INGRESS_STATE_DIR"] != `C:\cpamp\data\ingress-state` {
		t.Fatalf("expected default CPAMP_INGRESS_STATE_DIR=%q, got %q", `C:\cpamp\data\ingress-state`, ingEnv["CPAMP_INGRESS_STATE_DIR"])
	}

	cfg.EnvMap["cpamp_ingress_state_dir"] = ` C:/custom/./ingress-state/ `
	ingOverrideEnv := envSliceToMapForTest(buildWindowsIngressEnv(cfg))
	if ingOverrideEnv["CPAMP_INGRESS_STATE_DIR"] != `C:\custom\ingress-state` {
		t.Fatalf("expected cleaned override CPAMP_INGRESS_STATE_DIR=%q, got %q", `C:\custom\ingress-state`, ingOverrideEnv["CPAMP_INGRESS_STATE_DIR"])
	}

	// When config control tokens are empty, mixed-case parent shadows must not survive in Manager or Ingress.
	emptyTokenCfg := cfg
	emptyTokenCfg.IngressControlToken = ""
	emptyTokenCfg.ManagerInternalToken = ""
	assertNoCaseInsensitiveKey(t, "manager-empty-tokens", envSliceToMapForTest(buildWindowsManagerEnv(emptyTokenCfg)),
		"CPAMP_INGRESS_CONTROL_TOKEN", "CPAMP_MANAGER_INTERNAL_TOKEN")
	assertNoCaseInsensitiveKey(t, "ingress-empty-tokens", envSliceToMapForTest(buildWindowsIngressEnv(emptyTokenCfg)),
		"CPAMP_INGRESS_CONTROL_TOKEN", "CPAMP_MANAGER_INTERNAL_TOKEN")
}

func TestWindowsEnvLookupAndManagerCaseDedup(t *testing.T) {
	t.Run("lookupWindowsEnvEntry skips empty exact-case shadows and breaks ties deterministically", func(t *testing.T) {
		env := map[string]string{
			"HTTP_PROXY":              "   ",
			"http_proxy":              "http://127.0.0.1:7890",
			"CPAMP_INGRESS_STATE_DIR": "",
			"cpamp_ingress_state_dir": `C:\custom\state`,
		}
		k, v, ok := lookupWindowsEnvEntry(env, "HTTP_PROXY")
		if !ok || k != "http_proxy" || v != "http://127.0.0.1:7890" {
			t.Fatalf("lookupWindowsEnvEntry(HTTP_PROXY) = (%q, %q, %v), want (http_proxy, http://127.0.0.1:7890, true)", k, v, ok)
		}
		k2, v2, ok2 := lookupWindowsEnvEntry(env, "CPAMP_INGRESS_STATE_DIR")
		if !ok2 || k2 != "cpamp_ingress_state_dir" || v2 != `C:\custom\state` {
			t.Fatalf("lookupWindowsEnvEntry(CPAMP_INGRESS_STATE_DIR) = (%q, %q, %v), want (cpamp_ingress_state_dir, C:\\custom\\state, true)", k2, v2, ok2)
		}

		tieEnv := map[string]string{
			"Http_Proxy": "http://first:1",
			"http_proxy": "http://second:2",
		}
		tk, tv, tok := lookupWindowsEnvEntry(tieEnv, "HTTP_PROXY")
		if !tok || tk != "Http_Proxy" || tv != "http://first:1" {
			t.Fatalf("expected deterministic lexicographical tie-break Http_Proxy, got (%q, %q, %v)", tk, tv, tok)
		}
	})

	t.Run("buildWindowsManagerEnv deduplicates mixed-case passthrough keys deterministically", func(t *testing.T) {
		cfg := windowsSupervisorConfig{
			Paths: nativePathsAndAddrs{
				HomeDir:            `C:\cpamp`,
				DataDir:            `C:\cpamp\data`,
				TokenFile:          `C:\cpamp\run\runtime-token`,
				RuntimeAddr:        "127.0.0.1:18318",
				ManagerAddr:        "127.0.0.1:18319",
				IngressControlAddr: "127.0.0.1:18320",
				IngressPublicAddr:  "0.0.0.0:18317",
			},
			EnvMap: map[string]string{
				"Path":       "",
				"PATH":       `C:\Windows\System32`,
				"CUSTOM_VAR": "alpha",
				"custom_var": "beta",
				"EMPTY_DUP":  "  ",
				"empty_dup":  "kept",
			},
		}
		raw := buildWindowsManagerEnv(cfg)
		seen := make(map[string]string, len(raw))
		for _, entry := range raw {
			k, _, ok := strings.Cut(entry, "=")
			if !ok {
				continue
			}
			upper := strings.ToUpper(k)
			if prev, dup := seen[upper]; dup {
				t.Fatalf("buildWindowsManagerEnv emitted duplicate case keys %q and %q", prev, k)
			}
			seen[upper] = k
		}
		env := envSliceToMapForTest(raw)
		if env["PATH"] != `C:\Windows\System32` {
			t.Fatalf("expected non-empty PATH to survive, got %#v", env)
		}
		if env["CUSTOM_VAR"] != "alpha" {
			t.Fatalf("expected deterministic lexicographical CUSTOM_VAR=alpha, got %#v", env)
		}
		if env["empty_dup"] != "kept" {
			t.Fatalf("expected non-empty empty_dup=kept to survive empty EMPTY_DUP, got %#v", env)
		}
	})
}

func TestResolveWindowsControlTokensAndOverrideStateDirHardening(t *testing.T) {
	t.Run("generates distinct 32-byte hex tokens when unset and honors case-insensitive env overrides", func(t *testing.T) {
		genCfg := windowsSupervisorConfig{EnvMap: map[string]string{}}
		if err := resolveWindowsControlTokens(&genCfg); err != nil {
			t.Fatalf("resolveWindowsControlTokens: %v", err)
		}
		if len(genCfg.IngressControlToken) != 64 || len(genCfg.ManagerInternalToken) != 64 {
			t.Fatalf("expected 64-char hex tokens, got len=(%d,%d)", len(genCfg.IngressControlToken), len(genCfg.ManagerInternalToken))
		}
		if genCfg.IngressControlToken == genCfg.ManagerInternalToken {
			t.Fatal("generated control tokens must be distinct")
		}

		envCfg := windowsSupervisorConfig{
			EnvMap: map[string]string{
				"cpamp_ingress_control_token":  "  win-explicit-ingress  ",
				"cpamp_manager_internal_token": "  win-explicit-manager  ",
			},
		}
		if err := resolveWindowsControlTokens(&envCfg); err != nil {
			t.Fatalf("resolveWindowsControlTokens(env): %v", err)
		}
		if envCfg.IngressControlToken != "win-explicit-ingress" || envCfg.ManagerInternalToken != "win-explicit-manager" {
			t.Fatalf("unexpected resolved tokens: %+v", envCfg)
		}
	})

	t.Run("validates and hardens CPAMP_INGRESS_STATE_DIR override via ensureWindowsPrivateDir", func(t *testing.T) {
		base := t.TempDir()
		paths, err := resolveNativePathsAndAddrs(filepath.Join(base, "home"), map[string]string{})
		if err != nil {
			t.Fatalf("resolveNativePathsAndAddrs: %v", err)
		}
		wantControlTokenFile := filepath.Join(filepath.Dir(paths.TokenFile), "ingress-control-token")
		if !strings.EqualFold(paths.IngressControlTokenFile, wantControlTokenFile) {
			t.Fatalf("IngressControlTokenFile=%q, want %q", paths.IngressControlTokenFile, wantControlTokenFile)
		}
		overrideDir := filepath.Join(base, "custom-ingress-state")
		dirs, effectiveDir, err := windowsNativePrivateDirs(paths, map[string]string{
			"cpamp_ingress_state_dir": " " + overrideDir + "/ ",
		})
		if err != nil {
			t.Fatalf("windowsNativePrivateDirs: %v", err)
		}
		if effectiveDir != overrideDir {
			t.Fatalf("effectiveDir=%q, want %q", effectiveDir, overrideDir)
		}
		if err := validateWindowsOverrideStateDirPreMutation(effectiveDir); err != nil {
			t.Fatalf("validateWindowsOverrideStateDirPreMutation(missing): %v", err)
		}
		foundOverride := false
		foundDefault := false
		for _, d := range dirs {
			if strings.EqualFold(d, overrideDir) {
				foundOverride = true
			}
			if strings.EqualFold(d, paths.IngressStateDir) {
				foundDefault = true
			}
			if err := ensureWindowsPrivateDir(d); err != nil {
				t.Fatalf("ensureWindowsPrivateDir(%s): %v", d, err)
			}
		}
		if !foundOverride || !foundDefault {
			t.Fatalf("expected both override and default ingress state dirs in privateDirs: override=%v default=%v", foundOverride, foundDefault)
		}
		if err := validateWindowsOverrideStateDirPreMutation(overrideDir); err != nil {
			t.Fatalf("validateWindowsOverrideStateDirPreMutation(existing): %v", err)
		}
		sd, err := windows.GetNamedSecurityInfo(overrideDir, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
		if err != nil {
			t.Fatalf("GetNamedSecurityInfo(%s): %v", overrideDir, err)
		}
		ctrl, _, err := sd.Control()
		if err != nil {
			t.Fatalf("sd.Control: %v", err)
		}
		if ctrl&windows.SE_DACL_PROTECTED == 0 {
			t.Fatalf("expected protected DACL on override dir %s, got control=0x%x", overrideDir, ctrl)
		}

		for _, allowed := range []string{
			filepath.Join(paths.DataDir, "custom-ingress-state"),
			paths.IngressStateDir,
		} {
			if _, gotEff, err := windowsNativePrivateDirs(paths, map[string]string{"CPAMP_INGRESS_STATE_DIR": allowed}); err != nil || !strings.EqualFold(gotEff, allowed) {
				t.Fatalf("expected %q to be allowed, got eff=%q err=%v", allowed, gotEff, err)
			}
		}

		for _, invalid := range []string{
			`relative\state`,
			`C:\`,
			base + `\..\escape`,
			filepath.Join(base, "bad\nstate"),
			`\\server\share\dir`,
			`//server/share/dir`,
			`\\?\C:\dir`,
			`\\.\C:\dir`,
			`\??\C:\dir`,
			`C:\dir:stream`,
			`1:\dir`,
			paths.HomeDir,
			paths.DataDir,
			paths.RunDir,
			paths.LogDir,
			paths.RuntimeRoot,
			filepath.Join(paths.RuntimeRoot, "gateway"),
			filepath.Join(paths.RuntimeRoot, "gateway", "sub"),
			filepath.Dir(paths.JournalPath),
			filepath.Join(paths.RuntimeRoot, "cpamp"),
		} {
			if _, _, err := windowsNativePrivateDirs(paths, map[string]string{"CPAMP_INGRESS_STATE_DIR": invalid}); err == nil {
				t.Fatalf("expected windowsNativePrivateDirs to reject %q", invalid)
			}
		}

		juncTarget := filepath.Join(base, "junc-target")
		if err := os.MkdirAll(juncTarget, 0o700); err != nil {
			t.Fatal(err)
		}
		junc := filepath.Join(base, "junc")
		if out, err := exec.Command("cmd", "/c", "mklink", "/J", junc, juncTarget).CombinedOutput(); err == nil {
			if err := validateWindowsOverrideStateDirPreMutation(junc); err == nil {
				t.Fatalf("expected validateWindowsOverrideStateDirPreMutation to reject junction %s", junc)
			}
		} else {
			t.Logf("mklink /J unavailable (%v: %s), skipping junction pre-mutation check", err, string(out))
		}
	})

	t.Run("persists_windows_ingress_control_token_with_protected_dacl_and_rejects_os_dirs", func(t *testing.T) {
		base := t.TempDir()
		paths, err := resolveNativePathsAndAddrs(filepath.Join(base, "home"), map[string]string{})
		if err != nil {
			t.Fatalf("resolveNativePathsAndAddrs: %v", err)
		}
		if err := ensureWindowsPrivateDir(paths.RunDir); err != nil {
			t.Fatalf("ensureWindowsPrivateDir(RunDir): %v", err)
		}
		const tok1 = "windows-ingress-token-11111111111111111111111111111111"
		if err := persistWindowsIngressControlToken(paths, tok1); err != nil {
			t.Fatalf("persistWindowsIngressControlToken(1): %v", err)
		}
		raw1, err := os.ReadFile(paths.IngressControlTokenFile)
		if err != nil || string(raw1) != tok1 {
			t.Fatalf("read token 1 = %q err=%v, want %q", string(raw1), err, tok1)
		}
		sd, err := windows.GetNamedSecurityInfo(
			paths.IngressControlTokenFile,
			windows.SE_FILE_OBJECT,
			windows.DACL_SECURITY_INFORMATION,
		)
		if err != nil {
			t.Fatalf("GetNamedSecurityInfo(%s): %v", paths.IngressControlTokenFile, err)
		}
		ctrl, _, err := sd.Control()
		if err != nil {
			t.Fatalf("sd.Control: %v", err)
		}
		if ctrl&windows.SE_DACL_PROTECTED == 0 {
			t.Fatalf("expected SE_DACL_PROTECTED on %s, got control=%#x", paths.IngressControlTokenFile, ctrl)
		}
		const tok2 = "windows-ingress-token-22222222222222222222222222222222"
		if err := persistWindowsIngressControlToken(paths, tok2); err != nil {
			t.Fatalf("persistWindowsIngressControlToken(2): %v", err)
		}
		raw2, err := os.ReadFile(paths.IngressControlTokenFile)
		if err != nil || string(raw2) != tok2 {
			t.Fatalf("read token 2 = %q err=%v, want %q", string(raw2), err, tok2)
		}

		envWithOSDirs := map[string]string{
			"SYSTEMROOT":        `D:\CustomWindows`,
			"PROGRAMFILES":      `D:\CustomPrograms`,
			"PROGRAMDATA":       `D:\CustomProgramData`,
			"USERPROFILE":       `D:\CustomUsers\alice`,
			"TEMP":              `D:\CustomTemp`,
			"LOCALAPPDATA":      `D:\CustomUsers\alice\AppData\Local`,
			"APPDATA":           `D:\CustomUsers\alice\AppData\Roaming`,
		}
		for _, bad := range []string{
			`D:\CustomWindows`,
			`D:\CustomWindows\System32`,
			`D:\CustomPrograms\Foo`,
			`D:\CustomProgramData`,
			`D:\CustomUsers\alice`,
			`D:\CustomTemp`,
			`D:\CustomUsers\alice\AppData\Local`,
			`D:\CustomUsers\alice\AppData`,
		} {
			env := make(map[string]string, len(envWithOSDirs)+1)
			for k, v := range envWithOSDirs {
				env[k] = v
			}
			env["CPAMP_INGRESS_STATE_DIR"] = bad
			if _, _, err := windowsNativePrivateDirs(paths, env); err == nil {
				t.Fatalf("expected windowsNativePrivateDirs to reject OS dir %q", bad)
			}
		}
		for _, good := range []string{
			`D:\CustomProgramData\cpamp\custom-state`,
			`D:\CustomTemp\cpamp-test\state`,
		} {
			env := make(map[string]string, len(envWithOSDirs)+1)
			for k, v := range envWithOSDirs {
				env[k] = v
			}
			env["CPAMP_INGRESS_STATE_DIR"] = good
			if _, gotDir, err := windowsNativePrivateDirs(paths, env); err != nil || !strings.EqualFold(gotDir, good) {
				t.Fatalf("expected dedicated subdir %q to be allowed, got (%q, %v)", good, gotDir, err)
			}
		}
	})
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

func TestBuildWindowsManagerEnvStripsBackfillVars(t *testing.T) {
	cfg := windowsSupervisorConfig{
		Paths: nativePathsAndAddrs{
			HomeDir:            `C:\cpamp`,
			DataDir:            `C:\cpamp\data`,
			ManagerAddr:        DefaultManagerAddr,
			RuntimeAddr:        DefaultRuntimeAddr,
			RuntimeCPAAddr:     DefaultRuntimeCPAAddr,
			IngressControlAddr: DefaultIngressAdminAddr,
			IngressPublicAddr:  DefaultIngressPublicAddr,
			TokenFile:          `C:\cpamp\run\runtime-token`,
		},
		EnvMap: map[string]string{
			"PATH":                                `C:\Windows\System32`,
			"CPAMP_BACKFILL_READER_SOCKET":        "/run/cpamp-backfill/reader.sock",
			"CPAMP_BACKFILL_SOURCE_PATH":          "/upgrade/source/legacy.db",
			"CPAMP_BACKFILL_ALLOWED_SOURCE_ROOT":  "/upgrade/source",
			"cpamp_backfill_manager_uid":          "10002",
		},
	}
	envMap := envSliceToMapForTest(buildWindowsManagerEnv(cfg))
	for k := range envMap {
		if strings.HasPrefix(strings.ToUpper(k), "CPAMP_BACKFILL_") {
			t.Fatalf("Windows Manager env leaked backfill variable %s=%q", k, envMap[k])
		}
	}
}
