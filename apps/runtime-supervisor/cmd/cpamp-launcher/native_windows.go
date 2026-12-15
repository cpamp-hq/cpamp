//go:build windows

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/windows"
)

type windowsNativeBinaries struct {
	Supervisor string
	Manager    string
	Ingress    string
	CPA        string
	SeedConfig string
	CPAManifest string
}

func resolveWindowsNativeBinaries(paths nativePathsAndAddrs, envMap map[string]string) (windowsNativeBinaries, error) {
	binDir := paths.BinDir
	shareRuntimeDir := filepath.Join(paths.HomeDir, "share", "cpamp", "runtime")
	bins := windowsNativeBinaries{
		Supervisor:  filepath.Join(binDir, "cpamp-runtime-supervisor.exe"),
		Manager:     filepath.Join(binDir, "cpamp.exe"),
		Ingress:     filepath.Join(binDir, "cpamp-ingress.exe"),
		CPA:         filepath.Join(binDir, "cli-proxy-api.exe"),
		SeedConfig:  filepath.Join(shareRuntimeDir, "config.seed.yaml"),
		CPAManifest: firstNonEmptyString(strings.TrimSpace(envMap["CPAMP_CPA_ARTIFACT_MANIFEST"]), filepath.Join(shareRuntimeDir, "cpa-artifact.json")),
	}
	for _, exe := range []string{bins.Supervisor, bins.Manager, bins.Ingress, bins.CPA} {
		if err := rejectReparsePoint(exe); err != nil {
			return windowsNativeBinaries{}, err
		}
		st, err := os.Lstat(exe)
		if err != nil {
			return windowsNativeBinaries{}, fmt.Errorf("required native executable %s: %w", exe, err)
		}
		if !st.Mode().IsRegular() {
			return windowsNativeBinaries{}, fmt.Errorf("native executable %s is not a regular file", exe)
		}
	}
	if err := rejectReparsePoint(bins.SeedConfig); err != nil {
		return windowsNativeBinaries{}, err
	}
	return bins, nil
}

func rejectReparsePointAncestors(path string) error {
	cur := filepath.Clean(path)
	for {
		if err := rejectReparsePoint(cur); err != nil {
			return err
		}
		parent := filepath.Dir(cur)
		if parent == cur || parent == "" || parent == "." {
			return nil
		}
		cur = parent
	}
}

func ensureWindowsPrivateDir(dir string) error {
	clean := filepath.Clean(dir)
	if err := rejectReparsePointAncestors(clean); err != nil {
		return err
	}
	if err := os.MkdirAll(clean, 0o700); err != nil {
		return err
	}
	if err := rejectReparsePointAncestors(clean); err != nil {
		return err
	}
	st, err := os.Lstat(clean)
	if err != nil {
		return err
	}
	if !st.IsDir() {
		return fmt.Errorf("expected directory at %s", clean)
	}
	return applyPrivatePathACL(clean, true)
}

func applyPrivatePathACL(path string, isDir bool) error {
	if err := rejectReparsePointAncestors(path); err != nil {
		return err
	}
	tok := windows.GetCurrentProcessToken()
	user, err := tok.GetTokenUser()
	if err != nil {
		return fmt.Errorf("query process token user for %s: %w", path, err)
	}
	if user == nil || user.User.Sid == nil {
		return fmt.Errorf("missing process token user SID for %s", path)
	}
	userSID := user.User.Sid.String()
	var sddl string
	if isDir {
		sddl = fmt.Sprintf("D:P(A;OICI;FA;;;%s)(A;OICI;FA;;;SY)", userSID)
	} else {
		sddl = fmt.Sprintf("D:P(A;;FA;;;%s)(A;;FA;;;SY)", userSID)
	}
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return fmt.Errorf("parse private ACL for %s: %w", path, err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return fmt.Errorf("extract private DACL for %s: %w", path, err)
	}
	if err := windows.SetNamedSecurityInfo(
		path,
		windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		nil,
		nil,
		dacl,
		nil,
	); err != nil {
		return fmt.Errorf("apply private NTFS ACL to %s: %w", path, err)
	}
	return nil
}

func prepareWindowsSecretToken(tokenFile, explicitToken string) (string, error) {
	if err := rejectReparsePointAncestors(tokenFile); err != nil {
		return "", err
	}
	var tok string
	if raw, err := os.ReadFile(tokenFile); err == nil {
		tok = strings.TrimSpace(string(raw))
		if err := validateRuntimeToken(tok); err != nil {
			return "", err
		}
		if explicitToken != "" && tok != explicitToken {
			return "", errors.New("Runtime transport secret mismatch")
		}
		if err := applyPrivatePathACL(tokenFile, false); err != nil {
			return "", err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	if tok == "" {
		candidate := explicitToken
		if candidate == "" {
			var err error
			candidate, err = randomHexToken(32)
			if err != nil {
				return "", err
			}
		} else if err := validateRuntimeToken(candidate); err != nil {
			return "", err
		}
		if err := writeAtomicPrivateFile(tokenFile, []byte(candidate), 0o600); err != nil {
			return "", err
		}
		tok = candidate
	}
	return tok, nil
}

func runNativeLauncherWindows(opts LauncherCLIOptions, args []string, environ []string) error {
	if err := checkNativeUpgradeSwapLockWindows(opts.HomeDir); err != nil {
		return err
	}
	envMap := environSliceToMap(environ)
	getenv := func(k string) string { return envMap[k] }

	paths, err := resolveNativePathsAndAddrs(opts.HomeDir, envMap)
	if err != nil {
		return err
	}
	bins, err := resolveWindowsNativeBinaries(paths, envMap)
	if err != nil {
		return err
	}

	supervisorDir := filepath.Dir(paths.JournalPath)
	gatewayDir := filepath.Join(paths.RuntimeRoot, "gateway")
	gatewayConfigPath := filepath.Join(gatewayDir, "config.yaml")
	ingressStateDir := paths.IngressStateDir
	if strings.TrimSpace(ingressStateDir) == "" && strings.TrimSpace(paths.DataDir) != "" {
		ingressStateDir = filepath.Join(filepath.Clean(paths.DataDir), "ingress-state")
	}
	privateDirs := []string{
		paths.DataDir,
		paths.RunDir,
		paths.LogDir,
		filepath.Dir(paths.PIDFile),
		filepath.Dir(paths.LogFile),
		paths.RuntimeRoot,
		supervisorDir,
		filepath.Join(supervisorDir, "artifacts"),
		filepath.Join(supervisorDir, "artifacts", "cpa"),
		filepath.Join(supervisorDir, "active"),
		filepath.Join(supervisorDir, "active", "cpa"),
		gatewayDir,
		filepath.Join(gatewayDir, "auth"),
		filepath.Join(gatewayDir, "logs"),
		filepath.Join(gatewayDir, "plugins"),
		ingressStateDir,
		filepath.Dir(paths.TokenFile),
	}
	for _, d := range privateDirs {
		if err := ensureWindowsPrivateDir(d); err != nil {
			return err
		}
	}

	instanceLock, err := acquireWindowsExclusiveLock(filepath.Join(paths.RunDir, "launcher.lock"))
	if err != nil {
		return fmt.Errorf("another cpamp-launcher instance is already running: %w", err)
	}
	defer func() { _ = instanceLock.Close() }()

	if err := checkNativePortsAvailable(paths); err != nil {
		return err
	}

	runtimeToken, err := prepareWindowsSecretToken(paths.TokenFile, strings.TrimSpace(envMap["CPAMP_RUNTIME_TOKEN"]))
	if err != nil {
		return err
	}
	if err := seedNativeGatewayConfig(gatewayConfigPath, bins.SeedConfig, gatewayDir, paths.RuntimeCPAAddr, paths.BootstrapKeyFile); err != nil {
		return err
	}

	timings := TimingConfig{}.withDefaults(getenv)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	return runWindowsSupervisor(ctx, windowsSupervisorConfig{
		Paths:        paths,
		Bins:         bins,
		GatewayDir:   gatewayDir,
		RuntimeToken: runtimeToken,
		EnvMap:       envMap,
		Timings:      timings,
		Stdout:       os.Stdout,
		Stderr:       os.Stderr,
	})
}

func runStorageCheckWindows(args []string, stdout, stderr io.Writer) error {
	dataDir := ""
	jsonOut := false
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "-h", "--help", "help":
			fmt.Fprintln(stdout, "Usage: cpamp-launcher storage-check [--data-dir <dir>] [--json]")
			return nil
		case "--data-dir":
			if i+1 >= len(args) {
				return errors.New("--data-dir requires a path")
			}
			i++
			dataDir = strings.TrimSpace(args[i])
		case "--json":
			jsonOut = true
		}
	}
	if dataDir == "" {
		dataDir = envOrDefault("CPAMP_NATIVE_DATA_DIR", filepath.Join(DefaultNativeHome, "data"))
	}
	absDir, err := filepath.Abs(dataDir)
	if err != nil {
		return err
	}
	if err := ensureWindowsPrivateDir(absDir); err != nil {
		return err
	}
	probeLock, err := acquireWindowsExclusiveLock(filepath.Join(absDir, ".cpamp-storage-probe.lock"))
	if err != nil {
		return err
	}
	_ = probeLock.Close()
	_ = os.Remove(filepath.Join(absDir, ".cpamp-storage-probe.lock"))

	report := struct {
		OK      bool   `json:"ok"`
		DataDir string `json:"dataDir"`
	}{
		OK:      true,
		DataDir: absDir,
	}
	if jsonOut {
		enc := json.NewEncoder(stdout)
		enc.SetEscapeHTML(false)
		return enc.Encode(report)
	}
	_, _ = fmt.Fprintf(stdout, "storage-check ok: dataDir=%s\n", absDir)
	_ = stderr
	return nil
}
