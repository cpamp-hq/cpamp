//go:build windows

package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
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
	"unsafe"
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
	explicitManifest, _ := lookupWindowsEnv(envMap, "CPAMP_CPA_ARTIFACT_MANIFEST")
	bins := windowsNativeBinaries{
		Supervisor:  filepath.Join(binDir, "cpamp-runtime-supervisor.exe"),
		Manager:     filepath.Join(binDir, "cpamp.exe"),
		Ingress:     filepath.Join(binDir, "cpamp-ingress.exe"),
		CPA:         filepath.Join(binDir, "cli-proxy-api.exe"),
		SeedConfig:  filepath.Join(shareRuntimeDir, "config.seed.yaml"),
		CPAManifest: firstNonEmptyString(strings.TrimSpace(explicitManifest), filepath.Join(shareRuntimeDir, "cpa-artifact.json")),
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

func bootstrapWindowsLockDir(runDir string) error {
	clean := filepath.Clean(runDir)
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
	return nil
}

func buildWindowsPrivateSecurityDescriptor(isDir bool) (*windows.SECURITY_DESCRIPTOR, *windows.ACL, *windows.SID, error) {
	tok := windows.GetCurrentProcessToken()
	user, err := tok.GetTokenUser()
	if err != nil {
		return nil, nil, nil, fmt.Errorf("query process token user: %w", err)
	}
	if user == nil || user.User.Sid == nil {
		return nil, nil, nil, errors.New("missing process token user SID")
	}
	userSID := user.User.Sid
	sddl := fmt.Sprintf("D:P(A;;FA;;;%s)(A;;FA;;;SY)", userSID.String())
	if isDir {
		sddl = fmt.Sprintf("D:P(A;OICI;FA;;;%s)(A;OICI;FA;;;SY)", userSID.String())
	}
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("build private NTFS security descriptor: %w", err)
	}
	if sd == nil {
		return nil, nil, nil, errors.New("private NTFS security descriptor is nil")
	}
	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil {
		return nil, nil, nil, fmt.Errorf("extract private NTFS DACL: %w", err)
	}
	return sd, dacl, userSID, nil
}

func verifyWindowsOwnerSID(sd *windows.SECURITY_DESCRIPTOR, target string) error {
	if sd == nil {
		return fmt.Errorf("missing security descriptor for %s", target)
	}
	ownerSID, _, err := sd.Owner()
	if err != nil {
		return fmt.Errorf("extract owner SID for %s: %w", target, err)
	}
	if ownerSID == nil || !ownerSID.IsValid() {
		return fmt.Errorf("invalid owner SID for %s", target)
	}
	tok := windows.GetCurrentProcessToken()
	user, err := tok.GetTokenUser()
	if err != nil {
		return fmt.Errorf("query process token user for %s: %w", target, err)
	}
	if user == nil || user.User.Sid == nil {
		return fmt.Errorf("missing process token user SID for %s", target)
	}
	systemSID, err := windows.StringToSid("S-1-5-18")
	if err != nil {
		return fmt.Errorf("parse SYSTEM SID: %w", err)
	}
	adminsSID, err := windows.StringToSid("S-1-5-32-544")
	if err != nil {
		return fmt.Errorf("parse Administrators SID: %w", err)
	}
	if !ownerSID.Equals(user.User.Sid) && !ownerSID.Equals(systemSID) && !ownerSID.Equals(adminsSID) {
		return fmt.Errorf("refusing path %s owned by disallowed SID %s", target, ownerSID.String())
	}
	return nil
}

func splitWindowsDrivePathSegments(clean string) (string, []string, error) {
	vol := filepath.VolumeName(clean)
	if vol == "" {
		abs, err := filepath.Abs(clean)
		if err != nil {
			return "", nil, err
		}
		clean = filepath.Clean(abs)
		vol = filepath.VolumeName(clean)
	}
	if vol == "" {
		return "", nil, fmt.Errorf("path lacks Windows volume prefix: %s", clean)
	}
	rest := strings.TrimPrefix(clean, vol)
	rest = strings.Trim(rest, `\`)
	if rest == "" {
		return "", nil, fmt.Errorf("refusing Windows drive root path: %s", clean)
	}
	rawParts := strings.Split(rest, `\`)
	parts := make([]string, 0, len(rawParts))
	for _, part := range rawParts {
		if part != "" {
			parts = append(parts, part)
		}
	}
	if len(parts) == 0 {
		return "", nil, fmt.Errorf("refusing Windows drive root path: %s", clean)
	}
	return vol, parts, nil
}

func ensureWindowsPrivateDir(dir string) error {
	clean := filepath.Clean(dir)
	vol, parts, err := splitWindowsDrivePathSegments(clean)
	if err != nil {
		return err
	}
	sd, dacl, _, err := buildWindowsPrivateSecurityDescriptor(true)
	if err != nil {
		return fmt.Errorf("prepare private NTFS ACL for %s: %w", clean, err)
	}
	sa := windows.SecurityAttributes{
		Length:             uint32(unsafe.Sizeof(windows.SecurityAttributes{})),
		SecurityDescriptor: sd,
	}

	cur := vol
	for _, part := range parts[:len(parts)-1] {
		cur = cur + `\` + part
		curPtr, err := windows.UTF16PtrFromString(cur)
		if err != nil {
			return err
		}
		attrs, err := windows.GetFileAttributes(curPtr)
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
			if mkErr := windows.CreateDirectory(curPtr, nil); mkErr != nil && !errors.Is(mkErr, windows.ERROR_ALREADY_EXISTS) {
				return fmt.Errorf("create ancestor directory %s: %w", cur, mkErr)
			}
			attrs, err = windows.GetFileAttributes(curPtr)
		}
		if err != nil {
			return fmt.Errorf("inspect ancestor directory %s: %w", cur, err)
		}
		if attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
			return fmt.Errorf("refusing reparse point %s", cur)
		}
		if attrs&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
			return fmt.Errorf("expected directory at %s", cur)
		}
	}

	leafPath := cur + `\` + parts[len(parts)-1]
	leafPtr, err := windows.UTF16PtrFromString(leafPath)
	if err != nil {
		return err
	}
	if mkErr := windows.CreateDirectory(leafPtr, &sa); mkErr != nil && !errors.Is(mkErr, windows.ERROR_ALREADY_EXISTS) {
		return fmt.Errorf("create private directory %s: %w", leafPath, mkErr)
	}

	h, err := windows.CreateFile(
		leafPtr,
		windows.FILE_READ_ATTRIBUTES|windows.READ_CONTROL|windows.WRITE_DAC,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT,
		0,
	)
	if err != nil {
		return fmt.Errorf("open private directory handle %s: %w", leafPath, err)
	}
	defer func() { _ = windows.CloseHandle(h) }()

	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return fmt.Errorf("query directory handle info %s: %w", leafPath, err)
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return fmt.Errorf("refusing reparse point %s", leafPath)
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		return fmt.Errorf("expected directory at %s", leafPath)
	}
	ownerSD, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("query owner SID for %s: %w", leafPath, err)
	}
	if err := verifyWindowsOwnerSID(ownerSD, leafPath); err != nil {
		return err
	}
	if err := windows.SetSecurityInfo(
		h,
		windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		nil,
		nil,
		dacl,
		nil,
	); err != nil {
		return fmt.Errorf("apply private NTFS ACL to %s: %w", leafPath, err)
	}
	return nil
}

func applyPrivatePathACL(path string, isDir bool) error {
	clean := filepath.Clean(path)
	if err := rejectReparsePointAncestors(filepath.Dir(clean)); err != nil {
		return err
	}
	_, dacl, _, err := buildWindowsPrivateSecurityDescriptor(isDir)
	if err != nil {
		return fmt.Errorf("prepare private NTFS ACL for %s: %w", clean, err)
	}
	pathp, err := windows.UTF16PtrFromString(clean)
	if err != nil {
		return err
	}
	flags := uint32(windows.FILE_FLAG_OPEN_REPARSE_POINT)
	if isDir {
		flags |= windows.FILE_FLAG_BACKUP_SEMANTICS
	}
	h, err := windows.CreateFile(
		pathp,
		windows.WRITE_DAC|windows.READ_CONTROL|windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		flags,
		0,
	)
	if err != nil {
		return fmt.Errorf("open private NTFS ACL handle for %s: %w", clean, err)
	}
	defer func() { _ = windows.CloseHandle(h) }()

	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return fmt.Errorf("query handle attributes for %s: %w", clean, err)
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return fmt.Errorf("refusing reparse point %s", clean)
	}
	if isDir && info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		return fmt.Errorf("expected directory at %s", clean)
	}
	if !isDir && info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0 {
		return fmt.Errorf("expected regular file at %s", clean)
	}
	if err := windows.SetSecurityInfo(
		h,
		windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		nil,
		nil,
		dacl,
		nil,
	); err != nil {
		return fmt.Errorf("apply private NTFS ACL to %s: %w", clean, err)
	}
	return nil
}

func writeWindowsPrivateFile(target string, data []byte) error {
	clean := filepath.Clean(target)
	if err := rejectReparsePointAncestors(filepath.Dir(clean)); err != nil {
		return err
	}
	targetPtr, err := windows.UTF16PtrFromString(clean)
	if err != nil {
		return err
	}
	if existH, openErr := windows.CreateFile(
		targetPtr,
		windows.FILE_READ_ATTRIBUTES|windows.READ_CONTROL,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_OPEN_REPARSE_POINT,
		0,
	); openErr == nil {
		var existInfo windows.ByHandleFileInformation
		infoErr := windows.GetFileInformationByHandle(existH, &existInfo)
		ownerSD, sdErr := windows.GetSecurityInfo(existH, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
		_ = windows.CloseHandle(existH)
		if infoErr != nil {
			return fmt.Errorf("query existing private file %s: %w", clean, infoErr)
		}
		if existInfo.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
			return fmt.Errorf("refusing reparse point %s", clean)
		}
		if existInfo.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0 {
			return fmt.Errorf("expected regular file at %s", clean)
		}
		if sdErr != nil {
			return fmt.Errorf("query owner SID for %s: %w", clean, sdErr)
		}
		if err := verifyWindowsOwnerSID(ownerSD, clean); err != nil {
			return err
		}
	} else if !errors.Is(openErr, windows.ERROR_FILE_NOT_FOUND) && !errors.Is(openErr, windows.ERROR_PATH_NOT_FOUND) {
		return fmt.Errorf("inspect existing private file %s: %w", clean, openErr)
	}

	sd, dacl, _, err := buildWindowsPrivateSecurityDescriptor(false)
	if err != nil {
		return fmt.Errorf("prepare private file NTFS ACL for %s: %w", clean, err)
	}
	sa := windows.SecurityAttributes{
		Length:             uint32(unsafe.Sizeof(windows.SecurityAttributes{})),
		SecurityDescriptor: sd,
	}
	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return fmt.Errorf("generate staging suffix for %s: %w", clean, err)
	}
	tmpPath := fmt.Sprintf("%s.tmp.%d.%s", clean, os.Getpid(), hex.EncodeToString(suffix[:]))
	tmpPtr, err := windows.UTF16PtrFromString(tmpPath)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(
		tmpPtr,
		windows.GENERIC_WRITE|windows.WRITE_DAC|windows.READ_CONTROL|windows.FILE_READ_ATTRIBUTES,
		0,
		&sa,
		windows.CREATE_NEW,
		windows.FILE_ATTRIBUTE_NORMAL|windows.FILE_FLAG_OPEN_REPARSE_POINT,
		0,
	)
	if err != nil {
		return fmt.Errorf("create staged private file %s: %w", clean, err)
	}
	remaining := data
	for len(remaining) > 0 {
		var written uint32
		if err := windows.WriteFile(h, remaining, &written, nil); err != nil {
			_ = windows.CloseHandle(h)
			_ = os.Remove(tmpPath)
			return fmt.Errorf("write staged private file %s: %w", clean, err)
		}
		if written == 0 {
			_ = windows.CloseHandle(h)
			_ = os.Remove(tmpPath)
			return fmt.Errorf("write staged private file %s: %w", clean, io.ErrShortWrite)
		}
		remaining = remaining[written:]
	}
	if err := windows.SetSecurityInfo(
		h,
		windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		nil,
		nil,
		dacl,
		nil,
	); err != nil {
		_ = windows.CloseHandle(h)
		_ = os.Remove(tmpPath)
		return fmt.Errorf("apply private NTFS ACL to staged file %s: %w", clean, err)
	}
	if err := windows.FlushFileBuffers(h); err != nil {
		_ = windows.CloseHandle(h)
		_ = os.Remove(tmpPath)
		return fmt.Errorf("flush staged private file %s: %w", clean, err)
	}
	if err := windows.CloseHandle(h); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("close staged private file %s: %w", clean, err)
	}
	if err := windows.MoveFileEx(tmpPtr, targetPtr, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("install private file %s: %w", clean, err)
	}
	return nil
}

func persistWindowsIngressControlToken(paths nativePathsAndAddrs, token string) error {
	if strings.TrimSpace(token) == "" {
		return errors.New("ingress control token value must not be empty")
	}
	tokenFile := strings.TrimSpace(paths.IngressControlTokenFile)
	if tokenFile == "" && strings.TrimSpace(paths.TokenFile) != "" {
		tokenFile = filepath.Join(filepath.Dir(paths.TokenFile), "ingress-control-token")
	}
	if tokenFile == "" {
		return nil
	}
	return writeWindowsPrivateFile(tokenFile, []byte(token))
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

func windowsNativePrivateDirs(paths nativePathsAndAddrs, envMap map[string]string) ([]string, string, error) {
	supervisorDir := filepath.Dir(paths.JournalPath)
	artifactsDir := filepath.Join(supervisorDir, "artifacts")
	artifactsCPADir := filepath.Join(artifactsDir, "cpa")
	gatewayDir := filepath.Join(paths.RuntimeRoot, "gateway")
	gatewayAuthDir := filepath.Join(gatewayDir, "auth")
	gatewayLogsDir := filepath.Join(gatewayDir, "logs")
	gatewayPluginsDir := filepath.Join(gatewayDir, "plugins")
	cpampRoot := filepath.Join(paths.RuntimeRoot, "cpamp")
	slotsDir := filepath.Join(cpampRoot, "slots")
	ingressStateDir := paths.IngressStateDir
	if strings.TrimSpace(ingressStateDir) == "" && strings.TrimSpace(paths.DataDir) != "" {
		ingressStateDir = filepath.Join(filepath.Clean(paths.DataDir), "ingress-state")
	}
	ingressStateDir = filepath.Clean(ingressStateDir)
	privateDirs := []string{
		paths.DataDir,
		paths.RunDir,
		paths.LogDir,
		filepath.Dir(paths.PIDFile),
		filepath.Dir(paths.LogFile),
		paths.RuntimeRoot,
		supervisorDir,
		artifactsDir,
		artifactsCPADir,
		filepath.Join(supervisorDir, "active"),
		filepath.Join(supervisorDir, "active", "cpa"),
		gatewayDir,
		gatewayAuthDir,
		gatewayLogsDir,
		gatewayPluginsDir,
		ingressStateDir,
		filepath.Dir(paths.TokenFile),
	}
	effectiveIngressStateDir := ingressStateDir
	if rawOverride, ok := lookupWindowsEnv(envMap, "CPAMP_INGRESS_STATE_DIR"); ok {
		overrideDir, err := validateIngressStateDirOverride(rawOverride)
		if err != nil {
			return nil, "", err
		}
		if overrideDir != "" {
			exactBlocked := []string{paths.DataDir, paths.HomeDir}
			subtreeBlocked := []string{
				paths.BinDir,
				paths.RunDir,
				paths.LogDir,
				filepath.Dir(paths.PIDFile),
				filepath.Dir(paths.LogFile),
				paths.RuntimeDataDir,
				paths.RuntimeRoot,
				filepath.Dir(paths.TokenFile),
				filepath.Dir(paths.LauncherTokenFile),
				filepath.Dir(paths.BootstrapKeyFile),
				supervisorDir,
				artifactsDir,
				artifactsCPADir,
				gatewayDir,
				gatewayAuthDir,
				gatewayLogsDir,
				gatewayPluginsDir,
				cpampRoot,
				slotsDir,
			}
			if strings.TrimSpace(paths.IngressControlTokenFile) != "" {
				subtreeBlocked = append(subtreeBlocked, filepath.Dir(paths.IngressControlTokenFile))
			}
			lookupWindowsOSEnvDir := func(key string) string {
				if val, ok := lookupWindowsEnv(envMap, key); ok {
					return strings.TrimSpace(val)
				}
				return strings.TrimSpace(os.Getenv(key))
			}
			for _, key := range []string{"SYSTEMROOT", "WINDIR", "PROGRAMFILES", "PROGRAMFILES(X86)"} {
				if v := lookupWindowsOSEnvDir(key); v != "" {
					subtreeBlocked = append(subtreeBlocked, v)
				}
			}
			for _, key := range []string{"PROGRAMDATA", "USERPROFILE", "PUBLIC", "TEMP", "TMP", "APPDATA", "LOCALAPPDATA"} {
				if v := lookupWindowsOSEnvDir(key); v != "" {
					exactBlocked = append(exactBlocked, v)
				}
			}
			if err := validateIngressStateDirDisjoint(overrideDir, exactBlocked, subtreeBlocked, true, true, osSameFile); err != nil {
				return nil, "", err
			}
			effectiveIngressStateDir = overrideDir
			if !strings.EqualFold(overrideDir, ingressStateDir) {
				privateDirs = append(privateDirs, overrideDir)
			}
		}
	}
	return privateDirs, effectiveIngressStateDir, nil
}

func validateWindowsOverrideStateDirPreMutation(overrideDir string) error {
	clean := filepath.Clean(overrideDir)
	vol, parts, err := splitWindowsDrivePathSegments(clean)
	if err != nil {
		return err
	}
	cur := vol
	for _, part := range parts[:len(parts)-1] {
		cur = cur + `\` + part
		curPtr, err := windows.UTF16PtrFromString(cur)
		if err != nil {
			return err
		}
		attrs, err := windows.GetFileAttributes(curPtr)
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
			break
		}
		if err != nil {
			return fmt.Errorf("inspect ancestor directory %s: %w", cur, err)
		}
		if attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
			return fmt.Errorf("refusing reparse point %s", cur)
		}
		if attrs&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
			return fmt.Errorf("expected directory at %s", cur)
		}
	}

	pathp, err := windows.UTF16PtrFromString(clean)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(
		pathp,
		windows.FILE_READ_ATTRIBUTES|windows.READ_CONTROL,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT,
		0,
	)
	if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("open ingress state directory %s: %w", clean, err)
	}
	defer func() { _ = windows.CloseHandle(h) }()

	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return fmt.Errorf("query ingress state directory info %s: %w", clean, err)
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return fmt.Errorf("refusing reparse point %s", clean)
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		return fmt.Errorf("expected directory at %s", clean)
	}
	sd, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("query owner SID for %s: %w", clean, err)
	}
	if sd == nil {
		return fmt.Errorf("missing security descriptor for %s", clean)
	}
	return verifyWindowsOwnerSID(sd, clean)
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

	gatewayDir := filepath.Join(paths.RuntimeRoot, "gateway")
	gatewayConfigPath := filepath.Join(gatewayDir, "config.yaml")
	supervisorDir := filepath.Dir(paths.JournalPath)
	// Validate CPAMP_INGRESS_STATE_DIR override before bootstrapping or locking
	// any runtime directory so invalid/disallowed overrides fail with zero mutations.
	_, effectiveIngressStateDir, err := windowsNativePrivateDirs(paths, envMap)
	if err != nil {
		return err
	}
	hasIngressStateOverride := false
	if rawOverride, ok := lookupWindowsEnv(envMap, "CPAMP_INGRESS_STATE_DIR"); ok && strings.TrimSpace(rawOverride) != "" {
		hasIngressStateOverride = true
		if err := validateWindowsOverrideStateDirPreMutation(effectiveIngressStateDir); err != nil {
			return err
		}
	}
	defaultIngressStateDir := paths.IngressStateDir
	if strings.TrimSpace(defaultIngressStateDir) == "" && strings.TrimSpace(paths.DataDir) != "" {
		defaultIngressStateDir = filepath.Join(filepath.Clean(paths.DataDir), "ingress-state")
	}
	defaultIngressStateDir = filepath.Clean(defaultIngressStateDir)
	paths.IngressStateDir = effectiveIngressStateDir

	privateDirs := []string{
		paths.DataDir,
		paths.RunDir,
		paths.LogDir,
		filepath.Dir(paths.PIDFile),
		filepath.Dir(paths.LogFile),
		paths.RuntimeRoot,
		supervisorDir,
		gatewayDir,
		filepath.Dir(paths.TokenFile),
	}
	extraSharedDirs := []string{
		paths.LogDir,
		filepath.Dir(paths.TokenFile),
		paths.RuntimeRoot,
		supervisorDir,
		gatewayDir,
		filepath.Dir(paths.PIDFile),
		filepath.Dir(paths.LogFile),
	}
	if errLogFile, ok := lookupWindowsEnv(envMap, "CPAMP_ERR_LOG_FILE"); ok && strings.TrimSpace(errLogFile) != "" {
		errLogDir := filepath.Dir(filepath.Clean(strings.TrimSpace(errLogFile)))
		extraSharedDirs = append(extraSharedDirs, errLogDir)
		privateDirs = append(privateDirs, errLogDir)
	}
	if hasIngressStateOverride && !strings.EqualFold(effectiveIngressStateDir, defaultIngressStateDir) {
		extraSharedDirs = append(extraSharedDirs, effectiveIngressStateDir)
		privateDirs = append(privateDirs, effectiveIngressStateDir)
	}
	absRunDir, absDataDir, absExtraDirs, absPrivateDirs, err := normalizeWindowsLockInputsWithAbs(
		paths.RunDir,
		paths.DataDir,
		extraSharedDirs,
		privateDirs,
		filepath.Abs,
	)
	if err != nil {
		return err
	}
	instanceLock, err := prepareWindowsPrivateDirsUnderLock(
		absRunDir,
		absDataDir,
		absExtraDirs,
		absPrivateDirs,
		windowsStartupLockOps{
			BootstrapLockDir: bootstrapWindowsLockDir,
			AcquireLock: func(lockPath string) (io.Closer, error) {
				return acquireWindowsExclusiveLock(lockPath)
			},
			EnsurePrivateDir: ensureWindowsPrivateDir,
		},
	)
	if err != nil {
		return err
	}
	defer func() { _ = instanceLock.Close() }()

	// Internal leaf directories live exclusively under the already-locked
	// DataDir, supervisorDir, and gatewayDir roots; keep lock files out of them
	// so gateway/auth stays empty for Fresh destination staging (gatewayAuthEmpty),
	// CPA plugin/artifact directories stay free of lock artifacts, and default
	// ingress-state is created directly with protected NTFS SDDL under DataDir.
	internalSubdirs := []string{
		filepath.Join(supervisorDir, "artifacts"),
		filepath.Join(supervisorDir, "artifacts", "cpa"),
		filepath.Join(supervisorDir, "active"),
		filepath.Join(supervisorDir, "active", "cpa"),
		filepath.Join(gatewayDir, "auth"),
		filepath.Join(gatewayDir, "logs"),
		filepath.Join(gatewayDir, "plugins"),
		defaultIngressStateDir,
	}
	for _, dir := range internalSubdirs {
		if err := ensureWindowsPrivateDir(dir); err != nil {
			return err
		}
	}
	if err := checkNativePortsAvailable(paths); err != nil {
		return err
	}

	explicitRuntimeToken, _ := lookupWindowsEnv(envMap, "CPAMP_RUNTIME_TOKEN")
	runtimeToken, err := prepareWindowsSecretToken(paths.TokenFile, strings.TrimSpace(explicitRuntimeToken))
	if err != nil {
		return err
	}
	timings := TimingConfig{}.withDefaults(getenv)
	supCfg := windowsSupervisorConfig{
		Paths:        paths,
		Bins:         bins,
		GatewayDir:   gatewayDir,
		RuntimeToken: runtimeToken,
		EnvMap:       envMap,
		Timings:      timings,
		Stdout:       os.Stdout,
		Stderr:       os.Stderr,
	}
	if err := resolveWindowsControlTokens(&supCfg); err != nil {
		return err
	}
	if err := persistWindowsIngressControlToken(paths, supCfg.IngressControlToken); err != nil {
		return err
	}
	if err := seedNativeGatewayConfig(gatewayConfigPath, bins.SeedConfig, gatewayDir, paths.RuntimeCPAAddr, paths.BootstrapKeyFile); err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	return runWindowsSupervisor(ctx, supCfg)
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
	storageLock, err := prepareWindowsPrivateDirsUnderLock(
		"",
		absDir,
		nil,
		[]string{absDir},
		windowsStartupLockOps{
			BootstrapLockDir: bootstrapWindowsLockDir,
			AcquireLock: func(lockPath string) (io.Closer, error) {
				return acquireWindowsExclusiveLock(lockPath)
			},
			EnsurePrivateDir: ensureWindowsPrivateDir,
		},
	)
	if err != nil {
		return fmt.Errorf("data directory is locked by an active cpamp-launcher instance (%s): %w", absDir, err)
	}
	defer func() { _ = storageLock.Close() }()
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
