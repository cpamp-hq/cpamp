package main

import (
	"errors"
	"fmt"
	"os"
	"path"
	"runtime"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	DefaultRuntimeIdentity     = "embedded-default"
	DefaultRuntimeAddr         = "127.0.0.1:9081"
	DefaultManagerAddr         = "127.0.0.1:18319"
	DefaultIngressPublicAddr   = "0.0.0.0:18317"
	DefaultIngressAdminAddr    = "127.0.0.1:9082"
	DefaultRuntimeCPAAddr      = "127.0.0.1:8317"
	DefaultLauncherControlAddr = "127.0.0.1:9083"

	InitialRestartBackoff                 = 1 * time.Second
	MaxRestartBackoff                     = 30 * time.Second
	HealthyUptimeResetThreshold           = 60 * time.Second
	SupervisorShortRunWindow              = 10 * time.Second
	SupervisorMaxConsecutiveShortFailures = 5

	DefaultDrainTimeout              = 90 * time.Second
	IngressDrainGraceExtra           = 5 * time.Second
	ManagerShutdownTimeout           = 15 * time.Second
	SupervisorShutdownTimeout        = 15 * time.Second
	ProcessGroupKillGrace            = 5 * time.Second
	SIGKILLReapWait                  = 500 * time.Millisecond
	ChildIODrainTimeout              = 1 * time.Second
	DefaultReadinessPollInterval     = 100 * time.Millisecond
	ReadinessLogInterval             = 15 * time.Second
	UpgradeWorkerReadyTimeout        = 30 * time.Second
	UpgradeWorkerMaxInitialFailures  = 3
	BackfillReaderReadyTimeout       = 30 * time.Second
	CPAQuiescenceTimeout             = 5 * time.Second
	CPAQuiescencePollInterval        = 10 * time.Millisecond
	DefaultTrialWatchdogTimeout      = 60 * time.Second
	DefaultTrialStabilizationWindow  = 5 * time.Second
	DefaultTrialEmbeddedReadyTimeout = 30 * time.Second
	DefaultTrialEmbeddedReadyPoll    = 250 * time.Millisecond

	DefaultTrialProbeTimeout                = 1500 * time.Millisecond
	DefaultTrialPreCommitRecheckBudget      = 5 * time.Second
	DefaultTrialProbeMaxConsecutiveTimeouts = 2
)

// TimingConfig holds tunable supervision durations. Zero values fall back to
// the production package constants.
type TimingConfig struct {
	InitialBackoff                        time.Duration
	MaxBackoff                            time.Duration
	HealthyUptimeReset                    time.Duration
	SupervisorShortRunWindow              time.Duration
	SupervisorMaxConsecutiveShortFailures int
	DrainTimeout                          time.Duration
	IngressDrainGraceExtra                time.Duration
	ManagerShutdownTimeout                time.Duration
	SupervisorShutdownTimeout             time.Duration
	ProcessGroupKillGrace                 time.Duration
	SIGKILLReapWait                       time.Duration
	ChildIODrainTimeout                   time.Duration
	ReadinessPollInterval                 time.Duration
	UpgradeWorkerReadyTimeout             time.Duration
	UpgradeWorkerMaxInitialFailures       int
	BackfillReaderReadyTimeout            time.Duration
	TrialWatchdogTimeout                  time.Duration
	TrialStabilizationWindow              time.Duration
	TrialEmbeddedReadyTimeout             time.Duration
	TrialEmbeddedReadyPollInterval        time.Duration
	TrialProbeTimeout                     time.Duration
	TrialProbeMaxConsecutiveTimeouts      int
}

func (t TimingConfig) withDefaults(getenv func(string) string) TimingConfig {
	if t.InitialBackoff <= 0 {
		t.InitialBackoff = InitialRestartBackoff
	}
	if t.MaxBackoff <= 0 {
		t.MaxBackoff = MaxRestartBackoff
	}
	if t.HealthyUptimeReset <= 0 {
		t.HealthyUptimeReset = HealthyUptimeResetThreshold
	}
	if t.SupervisorShortRunWindow <= 0 {
		t.SupervisorShortRunWindow = SupervisorShortRunWindow
	}
	if t.SupervisorMaxConsecutiveShortFailures <= 0 {
		t.SupervisorMaxConsecutiveShortFailures = SupervisorMaxConsecutiveShortFailures
	}
	if t.DrainTimeout <= 0 {
		t.DrainTimeout = parseDrainTimeoutEnv(getenv)
	}
	if t.IngressDrainGraceExtra <= 0 {
		t.IngressDrainGraceExtra = IngressDrainGraceExtra
	}
	if t.ManagerShutdownTimeout <= 0 {
		t.ManagerShutdownTimeout = ManagerShutdownTimeout
	}
	if t.SupervisorShutdownTimeout <= 0 {
		t.SupervisorShutdownTimeout = SupervisorShutdownTimeout
	}
	if t.ProcessGroupKillGrace <= 0 {
		t.ProcessGroupKillGrace = ProcessGroupKillGrace
	}
	if t.SIGKILLReapWait <= 0 {
		t.SIGKILLReapWait = SIGKILLReapWait
	}
	if t.ChildIODrainTimeout <= 0 {
		t.ChildIODrainTimeout = ChildIODrainTimeout
	}
	if t.ReadinessPollInterval <= 0 {
		t.ReadinessPollInterval = DefaultReadinessPollInterval
	}
	if t.UpgradeWorkerReadyTimeout <= 0 {
		t.UpgradeWorkerReadyTimeout = UpgradeWorkerReadyTimeout
	}
	if t.UpgradeWorkerMaxInitialFailures <= 0 {
		t.UpgradeWorkerMaxInitialFailures = UpgradeWorkerMaxInitialFailures
	}
	if t.BackfillReaderReadyTimeout <= 0 {
		t.BackfillReaderReadyTimeout = BackfillReaderReadyTimeout
	}
	if t.TrialWatchdogTimeout <= 0 {
		t.TrialWatchdogTimeout = DefaultTrialWatchdogTimeout
	}
	if t.TrialProbeTimeout <= 0 {
		t.TrialProbeTimeout = DefaultTrialProbeTimeout
	}
	if t.TrialProbeMaxConsecutiveTimeouts <= 0 {
		t.TrialProbeMaxConsecutiveTimeouts = DefaultTrialProbeMaxConsecutiveTimeouts
	}
	if t.TrialStabilizationWindow <= 0 {
		t.TrialStabilizationWindow = parseTrialStabilizationWindowEnv(getenv)
	}
	if t.TrialWatchdogTimeout > 0 && t.TrialWatchdogTimeout < 15*time.Second {
		maxSoak := min(DefaultTrialStabilizationWindow, t.TrialWatchdogTimeout/3)
		if maxSoak > 0 && t.TrialStabilizationWindow > maxSoak {
			t.TrialStabilizationWindow = maxSoak
		}
	}
	return t
}

func parseTrialStabilizationWindowEnv(getenv func(string) string) time.Duration {
	if getenv == nil {
		return DefaultTrialStabilizationWindow
	}
	raw := strings.TrimSpace(getenv("CPAMP_TRIAL_STABILIZATION_WINDOW"))
	if raw == "" {
		return DefaultTrialStabilizationWindow
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		return DefaultTrialStabilizationWindow
	}
	return d
}

func parseDrainTimeoutEnv(getenv func(string) string) time.Duration {
	if getenv == nil {
		return DefaultDrainTimeout
	}
	raw := strings.TrimSpace(getenv("CPAMP_DRAIN_TIMEOUT"))
	if raw == "" {
		return DefaultDrainTimeout
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		return DefaultDrainTimeout
	}
	return d
}

// nextRestartBackoff computes the wait duration before the next restart and the
// subsequent exponential backoff state. If the exited process ran for at least
// timings.HealthyUptimeReset, the backoff resets to timings.InitialBackoff first.
func nextRestartBackoff(currentBackoff, uptime time.Duration, timings TimingConfig) (waitDur, nextBackoff time.Duration) {
	if uptime >= timings.HealthyUptimeReset || currentBackoff <= 0 {
		currentBackoff = timings.InitialBackoff
	}
	waitDur = currentBackoff
	nextBackoff = currentBackoff * 2
	if nextBackoff > timings.MaxBackoff {
		nextBackoff = timings.MaxBackoff
	}
	return waitDur, nextBackoff
}

func envOrDefault(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func envOrDefaultFromMap(env map[string]string, key, def string) string {
	if v := strings.TrimSpace(env[key]); v != "" {
		return v
	}
	return def
}

func firstNonEmptyString(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func environSliceToMap(environ []string) map[string]string {
	out := make(map[string]string, len(environ))
	for _, entry := range environ {
		k, v, ok := strings.Cut(entry, "=")
		if ok && k != "" {
			out[k] = v
		}
	}
	return out
}

func parseEnvironMap(environ []string) map[string]string {
	out := make(map[string]string, len(environ))
	for _, entry := range environ {
		k, v, ok := strings.Cut(entry, "=")
		if ok {
			out[k] = v
		}
	}
	return out
}

func baseScratchEnv(containerEnv map[string]string) map[string]string {
	pathVal := containerEnv["PATH"]
	if pathVal == "" {
		pathVal = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
	}
	env := map[string]string{
		"PATH": pathVal,
		"HOME": "/",
	}
	if tz := containerEnv["TZ"]; tz != "" {
		env["TZ"] = tz
	}
	return env
}

func formatEnvMap(env map[string]string) []string {
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+env[k])
	}
	return out
}

var supervisorForwardedProxyEnvKeys = [...]string{
	"HTTP_PROXY",
	"HTTPS_PROXY",
	"NO_PROXY",
	"http_proxy",
	"https_proxy",
	"no_proxy",
}

var ingressForwardedGovernanceEnvKeys = [...]string{
	"CPAMP_POLICY_SNAPSHOT_ENABLED",
	"CPAMP_POLICY_SNAPSHOT_POLL_INTERVAL",
	"CPAMP_TRUSTED_PROXIES",
	"CPAMP_GLOBAL_MAX_CONCURRENT",
	"CPAMP_GLOBAL_MAX_BODY_BYTES",
	"CPAMP_INVALID_KEY_RPM",
	"CPAMP_INVALID_KEY_BURST",
	"CPAMP_GLOBAL_RPM",
	"CPAMP_GLOBAL_BURST",
	"CPAMP_GLOBAL_RPS",
	"CPAMP_GLOBAL_RPS_BURST",
	"CPAMP_GLOBAL_MAX_WS_CONNECTIONS",
	"CPAMP_GLOBAL_IP_ALLOWLIST",
	"CPAMP_GLOBAL_IP_DENYLIST",
	"CPAMP_GLOBAL_IP_RPM",
	"CPAMP_GLOBAL_IP_BURST",
	"CPAMP_GLOBAL_IP_RPS",
	"CPAMP_GLOBAL_IP_RPS_BURST",
	"CPAMP_GLOBAL_IP_MAX_CONCURRENT",
	"CPAMP_INGRESS_STATE_DIR",
	"CPAMP_RESERVED_MODEL_PREFIXES",
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z')
}

// validateIngressStateDirOverride validates an explicit CPAMP_INGRESS_STATE_DIR
// override path, requiring a clean absolute non-root UTF-8 path without control
// characters or parent-directory traversal segments.
func validateIngressStateDirOverride(raw string) (string, error) {
	return validateIngressStateDirOverrideForOS(raw, os.PathSeparator == '\\')
}

func validateIngressStateDirOverrideForOS(raw string, isWindows bool) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if !utf8.ValidString(trimmed) {
		return "", errors.New("CPAMP_INGRESS_STATE_DIR must be valid UTF-8")
	}
	for _, r := range trimmed {
		if r < 0x20 || r == 0x7f || unicode.IsControl(r) {
			return "", errors.New("CPAMP_INGRESS_STATE_DIR must not contain control characters")
		}
	}
	if isWindows {
		if strings.HasPrefix(trimmed, `\\`) ||
			strings.HasPrefix(trimmed, `//`) ||
			strings.HasPrefix(trimmed, `\??`) ||
			strings.HasPrefix(trimmed, `\\?`) ||
			strings.HasPrefix(trimmed, `\\.`) {
			return "", fmt.Errorf("CPAMP_INGRESS_STATE_DIR must not use UNC or Win32 device namespaces: %q", trimmed)
		}
		if len(trimmed) < 3 || !isASCIIAlpha(trimmed[0]) || trimmed[1] != ':' || (trimmed[2] != '\\' && trimmed[2] != '/') {
			return "", fmt.Errorf("CPAMP_INGRESS_STATE_DIR must be an absolute drive-letter path: %q", trimmed)
		}
		if strings.ContainsRune(trimmed[2:], ':') {
			return "", fmt.Errorf("CPAMP_INGRESS_STATE_DIR must not contain alternate data streams or extra colons: %q", trimmed)
		}
		for _, seg := range strings.FieldsFunc(trimmed[3:], func(r rune) bool {
			return r == '/' || r == '\\'
		}) {
			if seg == ".." {
				return "", fmt.Errorf("CPAMP_INGRESS_STATE_DIR must not contain parent traversal: %q", trimmed)
			}
		}
		cleanedRest := path.Clean(strings.ReplaceAll(trimmed[2:], `\`, `/`))
		clean := trimmed[:2] + strings.ReplaceAll(cleanedRest, `/`, `\`)
		if len(clean) <= 3 {
			return "", fmt.Errorf("CPAMP_INGRESS_STATE_DIR must not be a drive root: %q", trimmed)
		}
		if isBlockedWindowsOSDir(clean) {
			return "", fmt.Errorf("CPAMP_INGRESS_STATE_DIR must not target Windows system or shared root directory: %q", clean)
		}
		return clean, nil
	}

	if !strings.HasPrefix(trimmed, "/") {
		return "", fmt.Errorf("CPAMP_INGRESS_STATE_DIR must be an absolute path: %q", trimmed)
	}
	for _, seg := range strings.Split(trimmed, "/") {
		if seg == ".." {
			return "", fmt.Errorf("CPAMP_INGRESS_STATE_DIR must not contain parent traversal: %q", trimmed)
		}
	}
	clean := path.Clean(trimmed)
	if clean == "" || clean == "." || clean == "/" || path.Dir(clean) == clean {
		return "", fmt.Errorf("CPAMP_INGRESS_STATE_DIR must not be a filesystem root: %q", trimmed)
	}
	if isBlockedUnixTopLevelOSDir(clean) {
		return "", fmt.Errorf("CPAMP_INGRESS_STATE_DIR must not target top-level OS directory: %q", clean)
	}
	return clean, nil
}

func isBlockedUnixTopLevelOSDir(clean string) bool {
	return isBlockedUnixTopLevelOSDirForCase(clean, runtime.GOOS == "darwin")
}

func isBlockedUnixTopLevelOSDirForCase(clean string, caseInsensitive bool) bool {
	candidate := clean
	if caseInsensitive {
		candidate = strings.ToLower(candidate)
	}
	switch candidate {
	case "/bin", "/boot", "/dev", "/etc", "/home",
		"/lib", "/lib32", "/lib64", "/libx32", "/lost+found",
		"/media", "/mnt", "/opt", "/proc", "/root", "/run",
		"/sbin", "/srv", "/sys", "/tmp", "/usr",
		"/var", "/var/tmp", "/var/run", "/var/lock",
		"/private", "/private/tmp", "/private/var", "/private/etc",
		"/System", "/Library", "/Applications", "/Users", "/Volumes",
		"/cores", "/nix":
		return true
	}
	if caseInsensitive {
		switch candidate {
		case "/system", "/library", "/applications", "/users", "/volumes":
			return true
		}
	}
	return false
}

func isBlockedWindowsOSDir(clean string) bool {
	if len(clean) < 3 || !isASCIIAlpha(clean[0]) || clean[1] != ':' || clean[2] != '\\' {
		return false
	}
	lowerRest := strings.ToLower(clean[2:])
	for _, blocked := range []string{
		`\windows`,
		`\program files`,
		`\program files (x86)`,
		`\system volume information`,
		`\$recycle.bin`,
		`\recovery`,
		`\perflogs`,
	} {
		if lowerRest == blocked || strings.HasPrefix(lowerRest, blocked+`\`) {
			return true
		}
	}
	switch lowerRest {
	case `\programdata`, `\users`, `\users\public`:
		return true
	}
	return false
}

func normalizeDisjointPath(raw string, isWindows, caseInsensitive bool) (cleaned string, sep string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", ""
	}
	if isWindows {
		sep = `\`
		if len(trimmed) >= 2 && isASCIIAlpha(trimmed[0]) && trimmed[1] == ':' {
			rest := trimmed[2:]
			if rest == "" {
				rest = "/"
			}
			cleanedRest := path.Clean(strings.ReplaceAll(rest, `\`, `/`))
			if !strings.HasPrefix(cleanedRest, "/") {
				cleanedRest = "/" + cleanedRest
			}
			cleaned = trimmed[:2] + strings.ReplaceAll(cleanedRest, `/`, `\`)
		} else {
			cleaned = strings.ReplaceAll(path.Clean(strings.ReplaceAll(trimmed, `\`, `/`)), `/`, `\`)
		}
	} else {
		sep = "/"
		cleaned = path.Clean(trimmed)
	}
	if caseInsensitive {
		cleaned = strings.ToLower(cleaned)
	}
	return cleaned, sep
}

func strictPathAncestors(raw string, isWindows bool) []string {
	cleaned, _ := normalizeDisjointPath(raw, isWindows, false)
	if cleaned == "" {
		return nil
	}
	var ancestors []string
	cur := cleaned
	for {
		var parent string
		if isWindows {
			if len(cur) <= 3 && len(cur) >= 2 && cur[1] == ':' {
				break
			}
			idx := strings.LastIndexByte(cur, '\\')
			if idx < 0 {
				break
			}
			if idx == 2 && len(cur) >= 3 && cur[1] == ':' {
				parent = cur[:3]
			} else if idx == 0 {
				break
			} else {
				parent = cur[:idx]
			}
		} else {
			if cur == "/" || cur == "." {
				break
			}
			parent = path.Dir(cur)
		}
		if parent == "" || parent == "." || parent == cur {
			break
		}
		ancestors = append(ancestors, parent)
		if parent == "/" || (isWindows && len(parent) == 3 && parent[1] == ':' && parent[2] == '\\') {
			break
		}
		cur = parent
	}
	return ancestors
}

func osSameFile(a, b string) bool {
	if strings.TrimSpace(a) == "" || strings.TrimSpace(b) == "" {
		return false
	}
	fiA, errA := os.Stat(a)
	if errA != nil {
		return false
	}
	fiB, errB := os.Stat(b)
	if errB != nil {
		return false
	}
	return os.SameFile(fiA, fiB)
}

func isStrictPathAncestor(candidateParent, child, sep string) bool {
	if candidateParent == "" || child == "" || sep == "" || candidateParent == child {
		return false
	}
	prefix := candidateParent
	if !strings.HasSuffix(prefix, sep) {
		prefix += sep
	}
	return strings.HasPrefix(child, prefix)
}

// validateIngressStateDirDisjoint rejects an override directory that collides
// with reserved exact or subtree layout paths, lies inside a blocked subtree,
// or is a strict ancestor of any reserved directory.
func validateIngressStateDirDisjoint(
	overrideDir string,
	exactBlocked []string,
	subtreeBlocked []string,
	isWindows bool,
	caseInsensitive bool,
	sameFile func(a, b string) bool,
) error {
	cand, sep := normalizeDisjointPath(overrideDir, isWindows, caseInsensitive)
	if cand == "" {
		return nil
	}
	var overrideAncestors []string
	if sameFile != nil {
		overrideAncestors = strictPathAncestors(overrideDir, isWindows)
	}
	for _, rawBlocked := range exactBlocked {
		blocked, blockedSep := normalizeDisjointPath(rawBlocked, isWindows, caseInsensitive)
		if blocked == "" {
			continue
		}
		if cand == blocked || (sameFile != nil && sameFile(overrideDir, rawBlocked)) {
			return fmt.Errorf("CPAMP_INGRESS_STATE_DIR %q collides with reserved directory %q", overrideDir, rawBlocked)
		}
		if sep == blockedSep && isStrictPathAncestor(cand, blocked, blockedSep) {
			return fmt.Errorf("CPAMP_INGRESS_STATE_DIR %q must not be an ancestor of reserved directory %q", overrideDir, rawBlocked)
		}
		if sameFile != nil {
			for _, bAnc := range strictPathAncestors(rawBlocked, isWindows) {
				if sameFile(overrideDir, bAnc) {
					return fmt.Errorf("CPAMP_INGRESS_STATE_DIR %q must not be an ancestor of reserved directory %q", overrideDir, rawBlocked)
				}
			}
		}
	}
	for _, rawSubtree := range subtreeBlocked {
		blocked, blockedSep := normalizeDisjointPath(rawSubtree, isWindows, caseInsensitive)
		if blocked == "" {
			continue
		}
		if cand == blocked || (sameFile != nil && sameFile(overrideDir, rawSubtree)) {
			return fmt.Errorf("CPAMP_INGRESS_STATE_DIR %q collides with reserved directory %q", overrideDir, rawSubtree)
		}
		if sep == blockedSep && isStrictPathAncestor(blocked, cand, blockedSep) {
			return fmt.Errorf("CPAMP_INGRESS_STATE_DIR %q must not be inside reserved directory %q", overrideDir, rawSubtree)
		}
		if sameFile != nil {
			for _, oAnc := range overrideAncestors {
				if sameFile(oAnc, rawSubtree) {
					return fmt.Errorf("CPAMP_INGRESS_STATE_DIR %q must not be inside reserved directory %q", overrideDir, rawSubtree)
				}
			}
		}
		if sep == blockedSep && isStrictPathAncestor(cand, blocked, blockedSep) {
			return fmt.Errorf("CPAMP_INGRESS_STATE_DIR %q must not be an ancestor of reserved directory %q", overrideDir, rawSubtree)
		}
		if sameFile != nil {
			for _, bAnc := range strictPathAncestors(rawSubtree, isWindows) {
				if sameFile(overrideDir, bAnc) {
					return fmt.Errorf("CPAMP_INGRESS_STATE_DIR %q must not be an ancestor of reserved directory %q", overrideDir, rawSubtree)
				}
			}
		}
	}
	return nil
}

const runtimeListenFDEnv = "CPAMP_RUNTIME_LISTEN_FD"

var launcherOnlyExactEnvKeys = [...]string{
	runtimeListenFDEnv,
	"CPAMP_TRIAL_HOLD",
	"CPAMP_ACTIVE_SLOT",
	"CPAMP_BASE_INSTALL_ROOT",
	"CPAMP_BASE_VERSION",
	"CPAMP_RUNNING_SLOT",
	"CPAMP_STORAGE_ID",
	"CPAMP_INGRESS_PUBLIC_URL",
}

func deleteEnvCaseInsensitive(env map[string]string, names ...string) {
	for k := range env {
		for _, name := range names {
			if strings.EqualFold(k, name) {
				delete(env, k)
				break
			}
		}
	}
}

func deleteEnvPrefixesCaseInsensitive(env map[string]string, prefixes ...string) {
	for k := range env {
		upper := strings.ToUpper(k)
		for _, prefix := range prefixes {
			if strings.HasPrefix(upper, prefix) {
				delete(env, k)
				break
			}
		}
	}
}

func lookupEnvCaseInsensitive(env map[string]string, name string) (string, string, bool) {
	if v, ok := env[name]; ok {
		return name, v, true
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		if strings.EqualFold(k, name) {
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return "", "", false
	}
	sort.Strings(keys)
	return keys[0], env[keys[0]], true
}

func stripLauncherOnlyEnvVars(env map[string]string) {
	deleteEnvPrefixesCaseInsensitive(env, "CPAMP_LAUNCHER_", "CPAMP_BACKFILL_")
	deleteEnvCaseInsensitive(env, launcherOnlyExactEnvKeys[:]...)
}

func stripBackfillEnvMap(env map[string]string) {
	deleteEnvPrefixesCaseInsensitive(env, "CPAMP_BACKFILL_")
}
