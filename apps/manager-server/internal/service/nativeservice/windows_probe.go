package nativeservice

import (
	"context"
	"path/filepath"
	"strconv"
	"strings"
)

type windowsProbeInput struct {
	ServiceName      string
	NameValid        bool
	BaseInstallRoot  string
	TrustedSystemDir string
}

type windowsSCMQuery struct {
	Exists           bool
	ConfirmedAbsent  bool
	AccessDenied     bool
	QueryFailed      bool
	StateName        string
	Win32ExitCode    int
	ServiceExitCode  int
	HasWin32ExitCode bool
}

type windowsSCMConfig struct {
	StartType      string // automatic, automatic_delayed, demand, disabled, boot, system, unknown
	DelayedAuto    *bool
	BinaryExecPath string
	BinaryHomeArg  string
	RawBinaryAmbig bool
	AccessDenied   bool
	QueryFailed    bool
}

type windowsTriggerInfo struct {
	StartTrigger bool
	StopTrigger  bool
	Unknown      bool
	AccessDenied bool
}

func probeWindows(ctx context.Context, input windowsProbeInput, runner CommandRunner, fs FSReader) Status {
	status := Status{
		AuthoritativeState: StateUnknown,
		RegistrationState:  RegistrationUnknown,
		AutostartPolicy:    PolicyUnknown,
		RuntimeState:       RuntimeUnknown,
		Scope:              ScopeUnknown,
		ServiceManager:     ManagerWindowsSCM,
		ReadOnly:           true,
	}

	if !input.NameValid {
		status.ProbeErrorCode = "invalid_service_identifier"
		status.OSDetails.Notes = appendUnique(status.OSDetails.Notes, "invalid_configured_service_name")
		status.ManualGuidance = appendUnique(status.ManualGuidance, "windows_verify_service_name_env")
		return status
	}

	serviceName := input.ServiceName
	status.ServiceIdentifier = serviceName
	status.OSDetails.Identifier = serviceName

	// Resolve sc.exe ONLY from the trusted Windows System32 directory obtained
	// via Win32 GetSystemDirectoryW (never PATH, SystemRoot, or WINDIR).
	trustedPaths := []string{}
	if sysDir := strings.TrimSpace(input.TrustedSystemDir); sysDir != "" {
		trustedPaths = append(trustedPaths, filepath.Join(sysDir, "sc.exe"))
	}
	scBin, hasSC := resolveTrustedBinary(fs, trustedPaths)
	if !hasSC {
		status.Scope = ScopeNone
		status.ProbeErrorCode = "scm_unavailable"
		status.OSDetails.Notes = appendUnique(status.OSDetails.Notes, "sc_exe_not_found")
		status.ManualGuidance = appendUnique(status.ManualGuidance, "windows_manual_scm_unsupported")
		return status
	}

	q := queryWindowsSCMState(ctx, runner, scBin, serviceName)
	if q.AccessDenied {
		status.Scope = ScopeSystem
		status.ProbeErrorCode = "permission_denied"
		status.OSDetails.Notes = appendUnique(status.OSDetails.Notes, "scm_access_denied")
		status.ManualGuidance = appendUnique(status.ManualGuidance, "windows_check_scm_permissions")
		return status
	}
	if q.QueryFailed {
		status.Scope = ScopeSystem
		status.ProbeErrorCode = "scm_query_failed"
		status.OSDetails.Notes = appendUnique(status.OSDetails.Notes, "scm_query_failed")
		status.ManualGuidance = appendUnique(status.ManualGuidance, "windows_inspect_scm_service")
		return status
	}
	if q.ConfirmedAbsent || !q.Exists {
		status.AuthoritativeState = StateUnregistered
		status.RegistrationState = RegistrationUnregistered
		status.AutostartPolicy = PolicyUnregistered
		status.RuntimeState = RuntimeStopped
		status.Scope = ScopeNone
		status.ManualGuidance = appendUnique(status.ManualGuidance, "windows_manual_scm_unsupported")
		return status
	}

	status.Scope = ScopeSystem
	status.RegistrationState = RegistrationRegistered
	status.OSDetails.WindowsState = q.StateName
	status.RuntimeState = mapWindowsRuntimeState(q)

	cfg := queryWindowsSCMConfig(ctx, runner, scBin, serviceName)
	if cfg.AccessDenied {
		status.ProbeErrorCode = "permission_denied"
		status.OSDetails.Notes = appendUnique(status.OSDetails.Notes, "scm_config_access_denied")
		status.ManualGuidance = appendUnique(status.ManualGuidance, "windows_check_scm_permissions")
		return status
	}
	if cfg.QueryFailed {
		status.ProbeErrorCode = "scm_query_failed"
		status.OSDetails.Notes = appendUnique(status.OSDetails.Notes, "scm_config_query_failed")
		status.ManualGuidance = appendUnique(status.ManualGuidance, "windows_inspect_scm_service")
		return status
	}

	triggers := queryWindowsSCMTriggers(ctx, runner, scBin, serviceName)
	status.OSDetails.WindowsStartType = cfg.StartType
	status.OSDetails.WindowsDelayedAuto = cfg.DelayedAuto
	status.OSDetails.WindowsTriggers = triggers.StartTrigger
	if triggers.StartTrigger {
		status.OSDetails.Notes = appendUnique(status.OSDetails.Notes, "scm_trigger_start_present")
	}
	if triggers.StopTrigger {
		status.OSDetails.Notes = appendUnique(status.OSDetails.Notes, "scm_stop_trigger_present")
	}
	if triggers.Unknown {
		status.OSDetails.Notes = appendUnique(status.OSDetails.Notes, "scm_trigger_query_failed")
	}

	if input.BaseInstallRoot != "" && windowsServiceTargetsDifferentInstance(cfg, input.BaseInstallRoot) {
		status.AuthoritativeState = StateConflict
		status.RegistrationState = RegistrationConflict
		status.AutostartPolicy = PolicyConflict
		status.OSDetails.ConflictIdentifiers = appendUnique(status.OSDetails.ConflictIdentifiers, serviceName)
		status.OSDetails.Notes = appendUnique(status.OSDetails.Notes, "scm_binary_targets_different_instance")
		status.ManualGuidance = appendUnique(status.ManualGuidance, "windows_verify_scm_binary_path")
		return status
	}

	switch cfg.StartType {
	case "automatic":
		status.AutostartPolicy = PolicyEnabled
	case "automatic_delayed":
		status.AutostartPolicy = PolicyDelayed
		status.OSDetails.Notes = appendUnique(status.OSDetails.Notes, "scm_delayed_autostart")
	case "demand":
		switch {
		case triggers.Unknown:
			status.AutostartPolicy = PolicyUnknown
		case triggers.StartTrigger:
			status.AutostartPolicy = PolicyTrigger
		default:
			status.AutostartPolicy = PolicyDemand
		}
	case "disabled":
		status.AutostartPolicy = PolicyDisabled
		status.OSDetails.Notes = appendUnique(status.OSDetails.Notes, "scm_service_disabled")
	case "boot", "system":
		status.AutostartPolicy = PolicyExternal
		status.OSDetails.Notes = appendUnique(status.OSDetails.Notes, "scm_system_managed_start_type")
	default:
		status.AutostartPolicy = PolicyUnknown
	}

	if cfg.StartType == "demand" && triggers.Unknown && status.ProbeErrorCode == "" {
		if triggers.AccessDenied {
			status.ProbeErrorCode = "permission_denied"
		} else {
			status.ProbeErrorCode = "scm_trigger_query_failed"
		}
	}

	switch {
	case status.RuntimeState == RuntimeStarting || status.RuntimeState == RuntimeStopping:
		status.AuthoritativeState = StateTransitioning
		status.ManualGuidance = appendUnique(status.ManualGuidance, "service_wait_transition")
	case status.RuntimeState == RuntimeFailed || status.RuntimeState == RuntimeDegraded:
		status.AuthoritativeState = StateDegraded
		status.ManualGuidance = appendUnique(status.ManualGuidance, "windows_inspect_scm_service")
	case cfg.StartType == "disabled":
		// Windows SERVICE_DISABLED blocks even manual start; do not flatten to ordinary Off (Demand).
		status.AuthoritativeState = StateDegraded
		status.ManualGuidance = appendUnique(status.ManualGuidance, "windows_inspect_scm_service")
	case cfg.StartType == "automatic" || cfg.StartType == "automatic_delayed":
		status.AuthoritativeState = StateRegisteredEnabled
		status.ManualGuidance = appendUnique(status.ManualGuidance, "windows_manage_via_scm")
	case cfg.StartType == "demand":
		if triggers.Unknown {
			status.AuthoritativeState = StateUnknown
			if triggers.AccessDenied {
				status.ProbeErrorCode = "permission_denied"
			} else {
				status.ProbeErrorCode = "scm_trigger_query_failed"
			}
			status.ManualGuidance = appendUnique(status.ManualGuidance, "windows_inspect_scm_service")
		} else if triggers.StartTrigger {
			status.AuthoritativeState = StateExternallyManaged
			status.ManualGuidance = appendUnique(status.ManualGuidance, "windows_inspect_scm_service")
		} else {
			status.AuthoritativeState = StateRegisteredDisabled
			status.ManualGuidance = appendUnique(status.ManualGuidance, "windows_manage_via_scm")
		}
	case cfg.StartType == "boot" || cfg.StartType == "system":
		status.AuthoritativeState = StateExternallyManaged
		status.RegistrationState = RegistrationExternallyManaged
		status.ManualGuidance = appendUnique(status.ManualGuidance, "windows_inspect_scm_service")
	default:
		status.AuthoritativeState = StateUnknown
		status.ManualGuidance = appendUnique(status.ManualGuidance, "windows_inspect_scm_service")
	}

	return status
}

func queryWindowsSCMState(ctx context.Context, runner CommandRunner, scBin, serviceName string) windowsSCMQuery {
	res, err := runner.Run(ctx, scBin, "queryex", serviceName)
	combined := res.Stdout + "\n" + res.Stderr
	lower := strings.ToLower(combined)

	if err != nil {
		if res.ExitCode == 1060 || strings.Contains(lower, "failed 1060:") || strings.Contains(lower, "does not exist as an installed service") {
			return windowsSCMQuery{ConfirmedAbsent: true}
		}
		if res.ExitCode == 5 || strings.Contains(lower, "access is denied") || strings.Contains(lower, "failed 5:") {
			return windowsSCMQuery{AccessDenied: true}
		}
		if strings.TrimSpace(res.Stdout) == "" {
			return windowsSCMQuery{QueryFailed: true}
		}
	}
	if res.StdoutTruncated {
		return windowsSCMQuery{QueryFailed: true}
	}

	q := windowsSCMQuery{Exists: true}
	for _, rawLine := range strings.Split(res.Stdout, "\n") {
		line := strings.TrimSpace(rawLine)
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key := strings.ToUpper(strings.TrimSpace(k))
		val := strings.TrimSpace(v)
		switch key {
		case "STATE":
			q.StateName = parseSCStateName(val)
		case "WIN32_EXIT_CODE":
			if code, ok := parseSCLeadingInt(val); ok {
				q.Win32ExitCode = code
				q.HasWin32ExitCode = true
			}
		case "SERVICE_EXIT_CODE":
			if code, ok := parseSCLeadingInt(val); ok {
				q.ServiceExitCode = code
			}
		}
	}
	if q.StateName == "" {
		if strings.Contains(lower, "failed 1060:") || strings.Contains(lower, "does not exist as an installed service") {
			return windowsSCMQuery{ConfirmedAbsent: true}
		}
		return windowsSCMQuery{QueryFailed: true}
	}
	return q
}

func queryWindowsSCMConfig(ctx context.Context, runner CommandRunner, scBin, serviceName string) windowsSCMConfig {
	res, err := runner.Run(ctx, scBin, "qc", serviceName)
	lower := strings.ToLower(res.Stdout + "\n" + res.Stderr)
	if err != nil {
		if res.ExitCode == 5 || strings.Contains(lower, "access is denied") || strings.Contains(lower, "failed 5:") {
			return windowsSCMConfig{AccessDenied: true, StartType: "unknown"}
		}
		if strings.TrimSpace(res.Stdout) == "" {
			return windowsSCMConfig{QueryFailed: true, StartType: "unknown"}
		}
	}
	if res.StdoutTruncated {
		return windowsSCMConfig{QueryFailed: true, StartType: "unknown"}
	}

	cfg := windowsSCMConfig{StartType: "unknown"}
	for _, rawLine := range strings.Split(res.Stdout, "\n") {
		line := strings.TrimSpace(rawLine)
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key := strings.ToUpper(strings.TrimSpace(k))
		val := strings.TrimSpace(v)
		switch key {
		case "START_TYPE":
			cfg.StartType, cfg.DelayedAuto = parseSCStartType(val)
		case "BINARY_PATH_NAME":
			cfg.BinaryExecPath, cfg.BinaryHomeArg, cfg.RawBinaryAmbig = parseWindowsBinaryPathInfo(val)
		}
	}
	if cfg.StartType == "unknown" && err != nil {
		cfg.QueryFailed = true
	}
	return cfg
}

// queryWindowsSCMTriggers requires a recognized outcome (explicit "no triggers"
// message or explicit START/STOP SERVICE trigger entries with zero exit). Any
// unrecognized or failed output returns Unknown=true so Demand is never guessed.
func queryWindowsSCMTriggers(ctx context.Context, runner CommandRunner, scBin, serviceName string) windowsTriggerInfo {
	res, err := runner.Run(ctx, scBin, "qtriggerinfo", serviceName)
	if res.StdoutTruncated {
		return windowsTriggerInfo{Unknown: true}
	}
	lower := strings.ToLower(res.Stdout + "\n" + res.Stderr)
	if strings.Contains(lower, "has not registered for any start or stop triggers") {
		return windowsTriggerInfo{}
	}
	if err != nil {
		if res.ExitCode == 5 || strings.Contains(lower, "access is denied") || strings.Contains(lower, "failed 5:") {
			return windowsTriggerInfo{Unknown: true, AccessDenied: true}
		}
		return windowsTriggerInfo{Unknown: true}
	}
	info := windowsTriggerInfo{
		StartTrigger: strings.Contains(lower, "start service"),
		StopTrigger:  strings.Contains(lower, "stop service"),
	}
	if !info.StartTrigger && !info.StopTrigger {
		info.Unknown = true
	}
	return info
}

func windowsServiceTargetsDifferentInstance(cfg windowsSCMConfig, baseInstallRoot string) bool {
	if cfg.RawBinaryAmbig {
		return true
	}
	if cfg.BinaryHomeArg != "" && !pathWithinRoot(cfg.BinaryHomeArg, baseInstallRoot, true) {
		return true
	}
	if cfg.BinaryExecPath != "" && !pathWithinRoot(cfg.BinaryExecPath, baseInstallRoot, true) {
		return true
	}
	return false
}

func parseSCStateName(raw string) string {
	upper := strings.ToUpper(raw)
	switch {
	case strings.Contains(upper, "RUNNING"):
		return "running"
	case strings.Contains(upper, "START_PENDING"):
		return "start_pending"
	case strings.Contains(upper, "STOP_PENDING"):
		return "stop_pending"
	case strings.Contains(upper, "CONTINUE_PENDING"):
		return "continue_pending"
	case strings.Contains(upper, "PAUSE_PENDING"):
		return "pause_pending"
	case strings.Contains(upper, "PAUSED"):
		return "paused"
	case strings.Contains(upper, "STOPPED"):
		return "stopped"
	default:
		return "unknown"
	}
}

func parseSCStartType(raw string) (string, *bool) {
	upper := strings.ToUpper(raw)
	switch {
	case strings.Contains(upper, "AUTO_START") && strings.Contains(upper, "DELAYED"):
		return "automatic_delayed", boolPtr(true)
	case strings.Contains(upper, "AUTO_START"):
		return "automatic", boolPtr(false)
	case strings.Contains(upper, "DEMAND_START"):
		return "demand", nil
	case strings.Contains(upper, "DISABLED"):
		return "disabled", nil
	case strings.Contains(upper, "BOOT_START"):
		return "boot", nil
	case strings.Contains(upper, "SYSTEM_START"):
		return "system", nil
	default:
		return "unknown", nil
	}
}

func parseSCLeadingInt(raw string) (int, bool) {
	fields := strings.Fields(raw)
	if len(fields) == 0 {
		return 0, false
	}
	v, err := strconv.Atoi(fields[0])
	if err != nil {
		return 0, false
	}
	return v, true
}

func mapWindowsRuntimeState(q windowsSCMQuery) RuntimeState {
	switch q.StateName {
	case "running":
		return RuntimeRunning
	case "start_pending", "continue_pending":
		return RuntimeStarting
	case "stop_pending", "pause_pending":
		return RuntimeStopping
	case "paused":
		return RuntimeDegraded
	case "stopped":
		if q.HasWin32ExitCode && q.Win32ExitCode != 0 && q.Win32ExitCode != 1077 {
			return RuntimeFailed
		}
		if q.ServiceExitCode != 0 {
			return RuntimeFailed
		}
		return RuntimeStopped
	default:
		return RuntimeUnknown
	}
}

// parseWindowsBinaryPathInfo extracts the executable path and the LAST effective
// --home / --root argument from BINARY_PATH_NAME without relying on loose
// flag-prefix heuristics:
//   - Quoted paths ("C:\...\app.exe" ...) delimit the executable unambiguously.
//   - Unquoted paths without whitespace have no boundary ambiguity.
//   - Unquoted paths with whitespace require POSITIVE grammar evidence:
//     1. The first whitespace-delimited token ends with ".exe";
//     2. Every remaining token parses strictly under the launcher CLI grammar
//        (compatibility verb "run", "--mode=<docker|native>", "--mode <val>",
//        "--home=<dir>", "--home <dir>", "--root=<dir>", "--root <dir>"),
//        with no bare "-" or unconsumed ".exe" path fragments.
//     Any other unquoted whitespace command is flagged as ambiguous.
//     No filesystem stat is performed on arbitrary SCM image paths so offline
//     UNC shares cannot stall the endpoint.
func parseWindowsBinaryPathInfo(raw string) (execPath string, homeArg string, ambiguous bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", "", false
	}
	var remainder string
	if strings.HasPrefix(trimmed, `"`) {
		rest := trimmed[1:]
		end := strings.Index(rest, `"`)
		if end <= 0 {
			return "", "", true
		}
		execPath = strings.TrimSpace(rest[:end])
		remainder = strings.TrimSpace(rest[end+1:])
		return execPath, extractWindowsHomeArg(remainder), false
	}

	splitIdx := strings.IndexAny(trimmed, " \t")
	if splitIdx < 0 {
		return trimmed, "", false
	}
	firstToken := trimmed[:splitIdx]
	remainder = strings.TrimSpace(trimmed[splitIdx:])
	if !strings.HasSuffix(strings.ToLower(firstToken), ".exe") {
		return "", "", true
	}
	homeArg, ok := parseStrictUnquotedLauncherArgs(remainder)
	if !ok {
		return "", "", true
	}
	return firstToken, homeArg, false
}

// parseStrictUnquotedLauncherArgs validates every argument token following an
// unquoted .exe image path against the positive CPAMP launcher CLI grammar so
// ambiguous path continuations like "C:\cpamp\dir.exe - backup\bin\other.exe"
// cannot masquerade as arguments while legitimate commands like
// "C:\cpamp\bin\cpamp-launcher.exe run --mode=native --home=C:\cpamp" succeed.
func parseStrictUnquotedLauncherArgs(args string) (string, bool) {
	tokens := tokenizeWindowsArgs(args)
	effectiveHome := ""
	for i := 0; i < len(tokens); i++ {
		tok := tokens[i]
		lower := strings.ToLower(tok)
		switch {
		case lower == "run":
			// Compatibility verb accepted by cpamp-launcher / cpamp-native-launcher.
		case lower == "--mode":
			if i+1 >= len(tokens) {
				return "", false
			}
			mode := strings.ToLower(strings.TrimSpace(tokens[i+1]))
			if mode != "native" && mode != "docker" {
				return "", false
			}
			i++
		case strings.HasPrefix(lower, "--mode="):
			mode := strings.ToLower(strings.TrimSpace(tok[len("--mode="):]))
			if mode != "native" && mode != "docker" {
				return "", false
			}
		case lower == "--home" || lower == "--root":
			if i+1 >= len(tokens) {
				return "", false
			}
			val := strings.TrimSpace(tokens[i+1])
			if val == "" || strings.HasSuffix(strings.ToLower(val), ".exe") {
				return "", false
			}
			effectiveHome = val
			i++
		case strings.HasPrefix(lower, "--home="):
			val := strings.TrimSpace(tok[len("--home="):])
			if val == "" || strings.HasSuffix(strings.ToLower(val), ".exe") {
				return "", false
			}
			effectiveHome = val
		case strings.HasPrefix(lower, "--root="):
			val := strings.TrimSpace(tok[len("--root="):])
			if val == "" || strings.HasSuffix(strings.ToLower(val), ".exe") {
				return "", false
			}
			effectiveHome = val
		default:
			return "", false
		}
	}
	return effectiveHome, true
}

func extractWindowsHomeArg(args string) string {
	tokens := tokenizeWindowsArgs(args)
	effectiveHome := ""
	for i := 0; i < len(tokens); i++ {
		tok := tokens[i]
		lower := strings.ToLower(tok)
		switch {
		case strings.HasPrefix(lower, "--home="):
			effectiveHome = strings.TrimSpace(tok[len("--home="):])
		case strings.HasPrefix(lower, "--root="):
			effectiveHome = strings.TrimSpace(tok[len("--root="):])
		case (lower == "--home" || lower == "--root") && i+1 < len(tokens):
			effectiveHome = strings.TrimSpace(tokens[i+1])
			i++
		}
	}
	return effectiveHome
}

func tokenizeWindowsArgs(raw string) []string {
	var tokens []string
	var cur strings.Builder
	inQuotes := false
	inToken := false
	for _, r := range raw {
		switch {
		case r == '"':
			inQuotes = !inQuotes
			inToken = true
		case !inQuotes && (r == ' ' || r == '\t'):
			if inToken {
				tokens = append(tokens, cur.String())
				cur.Reset()
				inToken = false
			}
		default:
			cur.WriteRune(r)
			inToken = true
		}
	}
	if inToken {
		tokens = append(tokens, cur.String())
	}
	return tokens
}
