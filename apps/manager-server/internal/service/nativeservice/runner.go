package nativeservice

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	defaultCommandTimeout    = 3 * time.Second
	defaultEndpointTimeout   = 6 * time.Second
	maxConcurrentProbes      = 2
	maxCommandOutputBytes    = 512 * 1024
	maxReadFileBytes         = 256 * 1024
	maxExportedDiagnosticLen = 16
)

var (
	// Strict allowlists for fixed instance service identifiers (no path separators,
	// shell metacharacters, whitespace, leading hyphens, or traversal tokens).
	validSystemdUnitPattern    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9@._-]{0,127}\.service$`)
	validSystemdAnyUnitPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9@._-]{0,127}\.[A-Za-z0-9_-]{1,32}$`)
	validLaunchdLabelPattern   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	validWindowsServicePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
)

// CommandResult captures bounded read-only command execution output.
type CommandResult struct {
	Stdout          string
	Stderr          string
	StdoutTruncated bool
	StderrTruncated bool
	ExitCode        int
}

// CommandRunner executes strictly read-only OS inspection binaries without a shell.
type CommandRunner interface {
	Run(ctx context.Context, name string, args ...string) (CommandResult, error)
}

// FSReader performs strictly read-only, root-confined filesystem checks.
type FSReader interface {
	Stat(path string) (os.FileInfo, error)
	Lstat(path string) (os.FileInfo, error)
	ReadFile(path string) ([]byte, error)
	ReadFileUnderRoot(rootDir, relPath string) ([]byte, error)
	Readlink(path string) (string, error)
}

type osCommandRunner struct {
	pinnedXDGRuntimeDir string
}

func (r osCommandRunner) Run(ctx context.Context, name string, args ...string) (CommandResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	runCtx, cancel := context.WithTimeout(ctx, defaultCommandTimeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, name, args...)
	cmd.Env = sanitizeProbeEnv(os.Environ(), r.pinnedXDGRuntimeDir)
	var stdoutBuf, stderrBuf limitedBuffer
	stdoutBuf.limit = maxCommandOutputBytes
	stderrBuf.limit = maxCommandOutputBytes
	cmd.Stdout = &stdoutBuf
	cmd.Stderr = &stderrBuf

	err := cmd.Run()
	res := CommandResult{
		Stdout:          stdoutBuf.String(),
		Stderr:          stderrBuf.String(),
		StdoutTruncated: stdoutBuf.truncated,
		StderrTruncated: stderrBuf.truncated,
	}
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			res.ExitCode = exitErr.ExitCode()
		} else {
			res.ExitCode = -1
		}
		return res, err
	}
	return res, nil
}

// sanitizeProbeEnv passes only minimal non-secret environment variables required
// for deterministic read-only OS service queries. Never forwards CPAMP secrets,
// arbitrary DBUS_SESSION_BUS_ADDRESS, or untrusted PATH/SystemRoot overrides.
func sanitizeProbeEnv(environ []string, pinnedXDGRuntimeDir string) []string {
	allowedKeys := map[string]bool{
		"HOME": true,
		"USER": true,
	}
	out := make([]string, 0, 6)
	for _, entry := range environ {
		k, v, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		if allowedKeys[strings.ToUpper(k)] {
			out = append(out, k+"="+v)
		}
	}
	if dir := strings.TrimSpace(pinnedXDGRuntimeDir); dir != "" {
		out = append(out, "XDG_RUNTIME_DIR="+dir)
	}
	out = append(out, "LC_ALL=C", "LANG=C")
	return out
}

type limitedBuffer struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	origLen := len(p)
	remaining := l.limit - l.buf.Len()
	if remaining <= 0 {
		if len(p) > 0 {
			l.truncated = true
		}
		return origLen, nil
	}
	if len(p) > remaining {
		l.truncated = true
		p = p[:remaining]
	}
	_, _ = l.buf.Write(p)
	return origLen, nil
}

func (l *limitedBuffer) String() string {
	return l.buf.String()
}

type osFSReader struct{}

func (osFSReader) Stat(path string) (os.FileInfo, error) {
	return os.Stat(path)
}

func (osFSReader) Lstat(path string) (os.FileInfo, error) {
	return os.Lstat(path)
}

func (osFSReader) Readlink(path string) (string, error) {
	return os.Readlink(path)
}

func (osFSReader) ReadFile(path string) ([]byte, error) {
	return readBoundedRegularPath(path, maxReadFileBytes)
}

func (osFSReader) ReadFileUnderRoot(rootDir, relPath string) ([]byte, error) {
	return readRegularFileUnderRoot(rootDir, relPath, maxReadFileBytes)
}

func boolPtr(v bool) *bool {
	b := v
	return &b
}

func appendUnique(items []string, values ...string) []string {
	for _, raw := range values {
		v := strings.TrimSpace(raw)
		if v == "" || slices.Contains(items, v) {
			continue
		}
		items = append(items, v)
	}
	return items
}

func appendUniqueCapped(items []string, capLen int, values ...string) []string {
	for _, raw := range values {
		if len(items) >= capLen {
			break
		}
		v := strings.TrimSpace(raw)
		if v == "" || slices.Contains(items, v) {
			continue
		}
		items = append(items, v)
	}
	return items
}

// sanitizeDisplayPath cleans filesystem paths and strips control characters
// before placing them in read-only diagnostic payloads.
func sanitizeDisplayPath(raw string) string {
	cleaned := strings.TrimSpace(raw)
	if cleaned == "" {
		return ""
	}
	cleaned = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, cleaned)
	if cleaned == "" {
		return ""
	}
	return filepath.Clean(cleaned)
}

func normalizeInstallRoot(raw string) string {
	cleaned := sanitizeDisplayPath(raw)
	if cleaned == "" || !isAbsAnyOS(cleaned) {
		return ""
	}
	return cleaned
}

func isAbsAnyOS(p string) bool {
	if p == "" {
		return false
	}
	if strings.HasPrefix(p, "/") || strings.HasPrefix(p, `\\`) {
		return true
	}
	if len(p) >= 3 && ((p[0] >= 'A' && p[0] <= 'Z') || (p[0] >= 'a' && p[0] <= 'z')) && p[1] == ':' && (p[2] == '\\' || p[2] == '/') {
		return true
	}
	return false
}

// cleanAnyOSPath normalizes both POSIX and Windows paths (resolving `.` and `..`,
// collapsing duplicate separators) consistently with launcher path handling.
func cleanAnyOSPath(raw string, caseInsensitive bool) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	isUNC := strings.HasPrefix(s, `\\`)
	drive := ""
	if len(s) >= 2 && ((s[0] >= 'A' && s[0] <= 'Z') || (s[0] >= 'a' && s[0] <= 'z')) && s[1] == ':' {
		drive = s[:2]
		s = s[2:]
	}
	s = strings.ReplaceAll(s, `\`, `/`)
	cleaned := filepath.ToSlash(filepath.Clean(s))
	if drive != "" {
		if !strings.HasPrefix(cleaned, "/") {
			cleaned = "/" + cleaned
		}
		cleaned = drive + cleaned
	} else if isUNC && !strings.HasPrefix(cleaned, "//") {
		cleaned = "/" + cleaned
	}
	cleaned = strings.TrimRight(cleaned, "/")
	if caseInsensitive {
		cleaned = strings.ToLower(cleaned)
	}
	return cleaned
}

// pathWithinRoot reports whether candidate is equal to or nested under root,
// resolving `..` and separator variants consistently with cpamp-launcher.
func pathWithinRoot(candidate, root string, caseInsensitive bool) bool {
	c := cleanAnyOSPath(candidate, caseInsensitive)
	r := cleanAnyOSPath(root, caseInsensitive)
	if c == "" || r == "" {
		return false
	}
	return c == r || strings.HasPrefix(c, r+"/")
}

// splitUnderAllowedRoot resolves candidate against a vetted root directory and
// returns (matchedRoot, relativePath, true) only when candidate sits lexically
// strictly within one of the allowed roots (no `..` escape).
func splitUnderAllowedRoot(candidate string, roots []string) (string, string, bool) {
	cleaned := sanitizeDisplayPath(candidate)
	if cleaned == "" || !isAbsAnyOS(cleaned) {
		return "", "", false
	}
	for _, root := range roots {
		cleanRoot := sanitizeDisplayPath(root)
		if cleanRoot == "" {
			continue
		}
		rel, err := filepath.Rel(cleanRoot, cleaned)
		if err != nil {
			continue
		}
		if rel == "." || rel == "" || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
			continue
		}
		return cleanRoot, rel, true
	}
	return "", "", false
}

// resolveTrustedBinary resolves ONLY from fixed trusted OS paths (never PATH).
// Fails closed if none of the trusted paths exist as a non-directory entry.
func resolveTrustedBinary(fs FSReader, trustedPaths []string) (string, bool) {
	if fs == nil {
		return "", false
	}
	for _, candidate := range trustedPaths {
		if candidate == "" {
			continue
		}
		info, err := fs.Stat(candidate)
		if err == nil && !info.IsDir() {
			return candidate, true
		}
	}
	return "", false
}

// pinnedLocalXDGRuntimeDir derives the canonical systemd user runtime dir
// (/run/user/<uid>) for the current effective UID instead of trusting an
// arbitrary inherited XDG_RUNTIME_DIR or DBUS_SESSION_BUS_ADDRESS.
func pinnedLocalXDGRuntimeDir(fs FSReader, uid int) string {
	if fs == nil || uid < 0 {
		return ""
	}
	dir := fmt.Sprintf("/run/user/%d", uid)
	info, err := fs.Stat(dir)
	if err != nil || !info.IsDir() {
		return ""
	}
	return dir
}

func validateSystemdUnitName(raw string) (string, bool) {
	name := strings.TrimSpace(raw)
	if name == "" {
		return "cpamp.service", true
	}
	if !strings.HasSuffix(name, ".service") {
		name += ".service"
	}
	if strings.Contains(name, "..") || !validSystemdUnitPattern.MatchString(name) {
		return "", false
	}
	return name, true
}

func validateSystemdAnyUnitName(raw string) (string, bool) {
	name := strings.TrimSpace(raw)
	if name == "" || strings.Contains(name, "..") || !validSystemdAnyUnitPattern.MatchString(name) {
		return "", false
	}
	return name, true
}

func validateLaunchdLabel(raw string) (string, bool) {
	name := strings.TrimSpace(raw)
	if name == "" {
		return "io.cpamp.native", true
	}
	name = strings.TrimSuffix(name, ".plist")
	if strings.Contains(name, "..") || !validLaunchdLabelPattern.MatchString(name) {
		return "", false
	}
	return name, true
}

func validateWindowsServiceName(raw string) (string, bool) {
	name := strings.TrimSpace(raw)
	if name == "" {
		return "cpamp", true
	}
	name = strings.TrimSuffix(name, ".service")
	if strings.Contains(name, "..") || !validWindowsServicePattern.MatchString(name) {
		return "", false
	}
	return name, true
}
