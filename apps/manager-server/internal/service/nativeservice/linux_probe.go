package nativeservice

import (
	"context"
	"path/filepath"
	"strings"
)

type linuxProbeInput struct {
	ExplicitUnitName string
	BaseInstallRoot  string
	HomeDir          string
	EffectiveUID     int
}

type systemdUnitObservation struct {
	Scope            ServiceScope
	UnitName         string
	Exists           bool
	ConfirmedAbsent  bool
	QueryFailed      bool
	PermissionDenied bool
	BusUnavailable   bool
	LoadState        string
	ActiveState      string
	SubState         string
	UnitFileState    string
	FragmentPath     string
	DropInPaths      []string
	Aliases          []string
	AlsoUnits        []string
	WorkingDirectory string
	ExecStartPath    string
	ExecStartHomeArg string
	Result           string
	ReadNotes        []string
}

var trustedLinuxSystemUnitRoots = []string{
	"/etc/systemd/system",
	"/run/systemd/system",
	"/usr/lib/systemd/system",
	"/lib/systemd/system",
	"/run/systemd/generator",
	"/run/systemd/generator.early",
	"/run/systemd/generator.late",
}

func allowedLinuxUnitRoots(homeDir string) []string {
	roots := append([]string(nil), trustedLinuxSystemUnitRoots...)
	if home := normalizeInstallRoot(homeDir); home != "" {
		roots = append(roots, filepath.Join(home, ".config", "systemd", "user"))
	}
	return roots
}

func probeLinux(ctx context.Context, input linuxProbeInput, runner CommandRunner, fs FSReader) Status {
	status := Status{
		AuthoritativeState: StateUnknown,
		RegistrationState:  RegistrationUnknown,
		AutostartPolicy:    PolicyUnknown,
		RuntimeState:       RuntimeUnknown,
		Scope:              ScopeUnknown,
		ServiceManager:     ManagerSystemd,
		ReadOnly:           true,
	}

	unitName, unitValid, cgroupScope := resolveLinuxUnitIdentity(input.ExplicitUnitName, fs)
	if !unitValid {
		status.ProbeErrorCode = "invalid_service_identifier"
		status.OSDetails.Notes = appendUnique(status.OSDetails.Notes, "invalid_configured_service_name")
		status.ManualGuidance = appendUnique(status.ManualGuidance, "linux_verify_service_name_env")
		return status
	}

	status.ServiceIdentifier = unitName
	status.OSDetails.Identifier = unitName

	allowedRoots := allowedLinuxUnitRoots(input.HomeDir)

	systemctlBin, hasSystemctl := resolveTrustedBinary(fs, []string{"/usr/bin/systemctl", "/bin/systemctl"})
	systemdBooted := false
	if fs != nil {
		if info, err := fs.Stat("/run/systemd/system"); err == nil && info.IsDir() {
			systemdBooted = true
		}
	}

	if !hasSystemctl {
		status.ServiceManager = ManagerNone
		status.Scope = ScopeNone
		status.ProbeErrorCode = "systemctl_unavailable"
		status.OSDetails.Notes = appendUnique(status.OSDetails.Notes, "systemctl_not_found")
		if path, present := findSystemdUnitOnDisk(fs, unitName, trustedLinuxSystemUnitRoots); present {
			status.OSDetails.FragmentPath = sanitizeDisplayPath(path)
			status.OSDetails.Notes = appendUnique(status.OSDetails.Notes, "systemd_unit_file_present_without_systemctl")
		}
		status.ManualGuidance = appendUnique(status.ManualGuidance, "linux_systemd_unavailable")
		return status
	}

	if !systemdBooted {
		status.Scope = ScopeNone
		status.ProbeErrorCode = "systemd_unavailable"
		status.OSDetails.Notes = appendUnique(status.OSDetails.Notes, "systemd_not_running")
		if path, present := findSystemdUnitOnDisk(fs, unitName, trustedLinuxSystemUnitRoots); present {
			status.OSDetails.FragmentPath = sanitizeDisplayPath(path)
			status.OSDetails.Notes = appendUnique(status.OSDetails.Notes, "systemd_unit_file_present_without_runtime")
		}
		status.ManualGuidance = appendUnique(status.ManualGuidance, "linux_systemd_unavailable")
		return status
	}

	sysObs := querySystemdUnit(ctx, runner, fs, systemctlBin, ScopeSystem, unitName, allowedRoots)
	var userObs systemdUnitObservation
	userQueryAttempted := pinnedLocalXDGRuntimeDir(fs, input.EffectiveUID) != "" || cgroupScope == ScopeUser
	if userQueryAttempted {
		userObs = querySystemdUnit(ctx, runner, fs, systemctlBin, ScopeUser, unitName, allowedRoots)
	}

	if sysObs.PermissionDenied && !userObs.Exists {
		status.Scope = ScopeSystem
		status.ProbeErrorCode = "permission_denied"
		status.OSDetails.Notes = appendUnique(status.OSDetails.Notes, "systemctl_permission_denied")
		status.ManualGuidance = appendUnique(status.ManualGuidance, "linux_check_systemd_permissions")
		return status
	}

	if sysObs.BusUnavailable && !userObs.Exists {
		status.Scope = ScopeUnknown
		status.ProbeErrorCode = "systemd_bus_unavailable"
		status.OSDetails.Notes = appendUnique(status.OSDetails.Notes, "systemctl_bus_unavailable")
		status.ManualGuidance = appendUnique(status.ManualGuidance, "linux_systemd_unavailable")
		return status
	}

	if sysObs.QueryFailed && !userObs.Exists {
		status.Scope = ScopeSystem
		status.ProbeErrorCode = "systemctl_query_failed"
		status.OSDetails.Notes = appendUnique(status.OSDetails.Notes, "systemctl_query_failed")
		status.ManualGuidance = appendUnique(status.ManualGuidance, "linux_inspect_systemd_unit")
		return status
	}

	if sysObs.Exists && userObs.Exists {
		status.AuthoritativeState = StateConflict
		status.RegistrationState = RegistrationConflict
		status.AutostartPolicy = PolicyConflict
		status.RuntimeState = mapSystemdRuntimeState(sysObs.ActiveState, sysObs.SubState)
		status.Scope = ScopeSystem
		status.OSDetails.LoadState = sysObs.LoadState
		status.OSDetails.ActiveState = sysObs.ActiveState
		status.OSDetails.SubState = sysObs.SubState
		status.OSDetails.UnitFileState = sysObs.UnitFileState
		status.OSDetails.FragmentPath = sanitizeDisplayPath(sysObs.FragmentPath)
		status.OSDetails.ConflictIdentifiers = appendUnique(nil, "system:"+unitName, "user:"+unitName)
		status.OSDetails.Notes = appendUnique(status.OSDetails.Notes, "systemd_dual_scope_conflict")
		status.ManualGuidance = appendUnique(status.ManualGuidance, "linux_resolve_dual_scope_conflict")
		return status
	}

	var obs systemdUnitObservation
	switch {
	case sysObs.Exists:
		obs = sysObs
	case userObs.Exists:
		obs = userObs
	default:
		// Reserve "unregistered" strictly for confirmed absence across EVERY
		// applicable scope. If an attempted user-bus query failed or was denied
		// (for any reason other than bus absent when cgroup is not user), return
		// unknown instead of falsely claiming unregistered.
		if !sysObs.ConfirmedAbsent {
			status.ProbeErrorCode = "systemctl_query_failed"
			status.OSDetails.Notes = appendUnique(status.OSDetails.Notes, "systemctl_query_failed")
			status.ManualGuidance = appendUnique(status.ManualGuidance, "linux_inspect_systemd_unit")
			return status
		}
		if userQueryAttempted && !userObs.ConfirmedAbsent {
			switch {
			case userObs.PermissionDenied:
				status.Scope = ScopeUser
				status.ProbeErrorCode = "permission_denied"
				status.OSDetails.Notes = appendUnique(status.OSDetails.Notes, "systemctl_permission_denied")
				status.ManualGuidance = appendUnique(status.ManualGuidance, "linux_check_systemd_permissions")
				return status
			case userObs.QueryFailed || (cgroupScope == ScopeUser && userObs.BusUnavailable):
				status.Scope = ScopeUser
				status.ProbeErrorCode = "systemctl_query_failed"
				status.OSDetails.Notes = appendUnique(status.OSDetails.Notes, "systemctl_query_failed")
				status.ManualGuidance = appendUnique(status.ManualGuidance, "linux_inspect_systemd_unit")
				return status
			case userObs.BusUnavailable:
				status.Scope = ScopeUser
				status.ProbeErrorCode = "systemd_bus_unavailable"
				status.OSDetails.Notes = appendUnique(status.OSDetails.Notes, "systemctl_bus_unavailable")
				status.ManualGuidance = appendUnique(status.ManualGuidance, "linux_inspect_systemd_unit")
				return status
			}
		}
		// Double-check vetted unit directories on disk so broken/unloaded units
		// are not falsely reported as unregistered.
		if path, present := findSystemdUnitOnDisk(fs, unitName, allowedRoots); present {
			status.AuthoritativeState = StateDegraded
			status.RegistrationState = RegistrationRegistered
			status.AutostartPolicy = PolicyUnknown
			status.RuntimeState = RuntimeStopped
			status.Scope = ScopeSystem
			status.OSDetails.FragmentPath = sanitizeDisplayPath(path)
			status.OSDetails.Notes = appendUnique(status.OSDetails.Notes, "systemd_unit_load_error")
			status.ManualGuidance = appendUnique(status.ManualGuidance, "linux_inspect_systemd_unit")
			return status
		}
		status.AuthoritativeState = StateUnregistered
		status.RegistrationState = RegistrationUnregistered
		status.AutostartPolicy = PolicyUnregistered
		status.RuntimeState = RuntimeStopped
		status.Scope = ScopeNone
		status.OSDetails.LoadState = "not-found"
		status.ManualGuidance = appendUnique(status.ManualGuidance, "linux_use_cpampctl_install")
		return status
	}

	applySystemdObservation(&status, obs, input.BaseInstallRoot)
	return status
}

// resolveLinuxUnitIdentity binds the queried systemd unit to explicit
// CPAMP_SERVICE_NAME when provided, else inspects /proc/self/cgroup to capture
// custom `--service-name` installations while ignoring OS/session infrastructure
// units such as user@<uid>.service or sshd.service.
func resolveLinuxUnitIdentity(explicitName string, fs FSReader) (string, bool, ServiceScope) {
	if strings.TrimSpace(explicitName) != "" {
		unit, ok := validateSystemdUnitName(explicitName)
		return unit, ok, ScopeUnknown
	}
	if fs != nil {
		if data, err := fs.ReadFile("/proc/self/cgroup"); err == nil {
			if unit, scope, ok := parseSystemdUnitFromCgroup(string(data)); ok {
				return unit, true, scope
			}
		}
	}
	return "cpamp.service", true, ScopeUnknown
}

func isSystemdInfrastructureUnit(unit string) bool {
	lower := strings.ToLower(strings.TrimSpace(unit))
	switch {
	case strings.HasPrefix(lower, "user@"),
		strings.HasPrefix(lower, "systemd-"),
		strings.HasPrefix(lower, "getty@"),
		strings.HasPrefix(lower, "serial-getty@"),
		lower == "dbus.service",
		lower == "dbus-broker.service",
		lower == "dbus-daemon.service",
		lower == "ssh.service",
		lower == "sshd.service",
		strings.HasPrefix(lower, "sshd@"),
		lower == "cron.service",
		lower == "crond.service",
		lower == "polkit.service",
		lower == "docker.service",
		lower == "containerd.service",
		lower == "podman.service",
		lower == "tmux.service":
		return true
	default:
		return false
	}
}

func parseSystemdUnitFromCgroup(content string) (string, ServiceScope, bool) {
	for _, rawLine := range strings.Split(content, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, ":", 3)
		if len(parts) != 3 {
			continue
		}
		cgPath := parts[2]
		segments := strings.Split(cgPath, "/")
		scope := ScopeUnknown
		for _, seg := range segments {
			switch {
			case seg == "system.slice":
				scope = ScopeSystem
			case seg == "user.slice" || strings.HasPrefix(seg, "user@"):
				scope = ScopeUser
			}
		}
		for i := len(segments) - 1; i >= 0; i-- {
			seg := strings.TrimSpace(segments[i])
			if !strings.HasSuffix(seg, ".service") {
				continue
			}
			if isSystemdInfrastructureUnit(seg) {
				continue
			}
			if unit, ok := validateSystemdUnitName(seg); ok {
				return unit, scope, true
			}
		}
	}
	return "", ScopeUnknown, false
}

func findSystemdUnitOnDisk(fs FSReader, unitName string, roots []string) (string, bool) {
	if fs == nil {
		return "", false
	}
	for _, dir := range roots {
		candidate := filepath.Join(dir, unitName)
		if _, err := fs.Lstat(candidate); err == nil {
			return candidate, true
		}
	}
	return "", false
}

func querySystemdUnit(
	ctx context.Context,
	runner CommandRunner,
	fs FSReader,
	systemctlBin string,
	scope ServiceScope,
	unitName string,
	allowedRoots []string,
) systemdUnitObservation {
	obs := systemdUnitObservation{
		Scope:    scope,
		UnitName: unitName,
	}

	showArgs := make([]string, 0, 8)
	if scope == ScopeUser {
		showArgs = append(showArgs, "--user")
	}
	showArgs = append(showArgs,
		"show",
		"--no-pager",
		"--property=Id,LoadState,ActiveState,SubState,UnitFileState,FragmentPath,DropInPaths,Names,ExecStart,WorkingDirectory,Result",
		"--",
		unitName,
	)

	res, err := runner.Run(ctx, systemctlBin, showArgs...)
	if err != nil {
		combined := strings.ToLower(res.Stderr + "\n" + res.Stdout)
		if isSystemdPermissionError(combined) {
			obs.PermissionDenied = true
			return obs
		}
		if isSystemdBusError(combined) {
			obs.BusUnavailable = true
			return obs
		}
		if strings.TrimSpace(res.Stdout) == "" {
			obs.QueryFailed = true
			return obs
		}
	}
	if res.StdoutTruncated {
		obs.QueryFailed = true
		return obs
	}

	props := parseSystemdKeyValues(res.Stdout)
	obs.LoadState = strings.TrimSpace(props["LoadState"])
	obs.ActiveState = strings.TrimSpace(props["ActiveState"])
	obs.SubState = strings.TrimSpace(props["SubState"])
	obs.UnitFileState = strings.TrimSpace(props["UnitFileState"])
	obs.FragmentPath = sanitizeDisplayPath(props["FragmentPath"])
	obs.WorkingDirectory = strings.TrimSpace(props["WorkingDirectory"])
	obs.Result = strings.TrimSpace(props["Result"])
	obs.ExecStartPath, obs.ExecStartHomeArg = extractSystemdExecStartInfo(props["ExecStart"])

	for _, p := range strings.Fields(props["DropInPaths"]) {
		if _, _, ok := splitUnderAllowedRoot(p, allowedRoots); ok {
			obs.DropInPaths = appendUniqueCapped(obs.DropInPaths, maxExportedDiagnosticLen, sanitizeDisplayPath(p))
		}
	}
	for _, n := range strings.Fields(props["Names"]) {
		if n != unitName {
			if validAlias, ok := validateSystemdAnyUnitName(n); ok {
				obs.Aliases = appendUniqueCapped(obs.Aliases, maxExportedDiagnosticLen, validAlias)
			}
		}
	}

	if obs.LoadState == "" {
		obs.QueryFailed = true
		return obs
	}

	// Always run read-only `is-enabled` when UnitFileState is empty to capture
	// non-boolean states (masked-runtime, linked, alias) and avoid mistaking an
	// unclassified is-enabled failure for confirmed absence.
	if obs.UnitFileState == "" {
		enabledArgs := make([]string, 0, 4)
		if scope == ScopeUser {
			enabledArgs = append(enabledArgs, "--user")
		}
		enabledArgs = append(enabledArgs, "is-enabled", "--", unitName)
		enRes, enErr := runner.Run(ctx, systemctlBin, enabledArgs...)
		if enRes.StdoutTruncated {
			obs.QueryFailed = true
			return obs
		}
		enCombined := strings.ToLower(enRes.Stderr + "\n" + enRes.Stdout)
		line := firstNonEmptyLine(enRes.Stdout)
		lowerLine := strings.ToLower(line)
		switch {
		case line != "" && lowerLine != "not-found":
			obs.UnitFileState = line
		case lowerLine == "not-found":
			// confirmed not-found
		case enErr != nil:
			if isSystemdPermissionError(enCombined) {
				obs.PermissionDenied = true
				return obs
			}
			if isSystemdBusError(enCombined) {
				obs.BusUnavailable = true
				return obs
			}
			if !strings.Contains(enCombined, "not-found") &&
				!strings.Contains(enCombined, "no such file or directory") &&
				!strings.Contains(enCombined, "does not exist") {
				obs.QueryFailed = true
				return obs
			}
		}
	}

	if obs.LoadState == "not-found" && obs.FragmentPath == "" && obs.UnitFileState == "" {
		obs.ConfirmedAbsent = true
		return obs
	}

	obs.Exists = true

	// Strictly root-confined read-only fragment inspection (os.OpenRoot + O_NONBLOCK).
	if obs.FragmentPath != "" && fs != nil {
		rootDir, relPath, allowed := splitUnderAllowedRoot(obs.FragmentPath, allowedRoots)
		if !allowed {
			obs.ReadNotes = appendUnique(obs.ReadNotes, "untrusted_fragment_path")
			obs.FragmentPath = ""
		} else if data, readErr := fs.ReadFileUnderRoot(rootDir, relPath); readErr == nil {
			alsoUnits, aliases := parseSystemdInstallMetadata(string(data))
			for _, u := range alsoUnits {
				if validUnit, ok := validateSystemdAnyUnitName(u); ok {
					obs.AlsoUnits = appendUniqueCapped(obs.AlsoUnits, maxExportedDiagnosticLen, validUnit)
				}
			}
			for _, a := range aliases {
				if a != unitName {
					if validAlias, ok := validateSystemdAnyUnitName(a); ok {
						obs.Aliases = appendUniqueCapped(obs.Aliases, maxExportedDiagnosticLen, validAlias)
					}
				}
			}
		} else {
			obs.ReadNotes = appendUnique(obs.ReadNotes, "non_regular_service_file")
		}
	}

	return obs
}

func applySystemdObservation(status *Status, obs systemdUnitObservation, baseInstallRoot string) {
	status.Scope = obs.Scope
	status.RegistrationState = RegistrationRegistered
	status.RuntimeState = mapSystemdRuntimeState(obs.ActiveState, obs.SubState)

	details := &status.OSDetails
	details.LoadState = obs.LoadState
	details.ActiveState = obs.ActiveState
	details.SubState = obs.SubState
	details.UnitFileState = obs.UnitFileState
	details.FragmentPath = obs.FragmentPath
	details.DropInPaths = obs.DropInPaths
	details.Aliases = obs.Aliases
	details.AlsoUnits = obs.AlsoUnits
	details.Notes = appendUnique(details.Notes, obs.ReadNotes...)

	if len(obs.DropInPaths) > 0 {
		details.Notes = appendUnique(details.Notes, "systemd_drop_ins_present")
	}
	if len(obs.Aliases) > 0 {
		details.Notes = appendUnique(details.Notes, "systemd_aliases_present")
	}
	if len(obs.AlsoUnits) > 0 {
		details.Notes = appendUnique(details.Notes, "systemd_also_units_present")
	}

	// Verify ALL present ownership signals (WorkingDirectory, ExecStart path, and
	// effective last --home argument) with normalized path comparison.
	if baseInstallRoot != "" && systemdUnitTargetsDifferentInstance(obs, baseInstallRoot) {
		status.AuthoritativeState = StateConflict
		status.RegistrationState = RegistrationConflict
		status.AutostartPolicy = PolicyConflict
		details.ConflictIdentifiers = appendUnique(details.ConflictIdentifiers, obs.UnitName)
		details.Notes = appendUnique(details.Notes, "unit_targets_different_instance")
		status.ManualGuidance = appendUnique(status.ManualGuidance, "linux_verify_unit_install_root")
		return
	}

	unitFileState := strings.ToLower(strings.TrimSpace(obs.UnitFileState))
	loadState := strings.ToLower(strings.TrimSpace(obs.LoadState))

	switch {
	case loadState == "masked" || unitFileState == "masked" || unitFileState == "masked-runtime":
		details.Masked = true
		details.RuntimeOnly = unitFileState == "masked-runtime"
		status.AutostartPolicy = PolicyMasked
		if details.RuntimeOnly {
			details.Notes = appendUnique(details.Notes, "systemd_masked_runtime")
		} else {
			details.Notes = appendUnique(details.Notes, "systemd_masked")
		}
	case loadState == "error" || loadState == "bad-setting":
		status.AutostartPolicy = PolicyUnknown
		details.Notes = appendUnique(details.Notes, "systemd_unit_load_error")
	case unitFileState == "enabled":
		status.AutostartPolicy = PolicyEnabled
	case unitFileState == "enabled-runtime":
		details.RuntimeOnly = true
		status.AutostartPolicy = PolicyRuntimeOnly
		details.Notes = appendUnique(details.Notes, "systemd_runtime_only_enablement")
	case unitFileState == "disabled":
		status.AutostartPolicy = PolicyDisabled
	case unitFileState == "static":
		details.Static = true
		status.AutostartPolicy = PolicyStatic
		details.Notes = appendUnique(details.Notes, "systemd_static_unit")
	case unitFileState == "indirect":
		details.Indirect = true
		status.AutostartPolicy = PolicyIndirect
		details.Notes = appendUnique(details.Notes, "systemd_indirect_unit")
	case unitFileState == "generated":
		details.Generated = true
		status.AutostartPolicy = PolicyGenerated
		details.Notes = appendUnique(details.Notes, "systemd_generated_unit")
	case unitFileState == "alias":
		status.AutostartPolicy = PolicyExternal
		details.Notes = appendUnique(details.Notes, "systemd_alias_unit")
	case unitFileState == "linked" || unitFileState == "linked-runtime":
		details.RuntimeOnly = unitFileState == "linked-runtime"
		status.AutostartPolicy = PolicyDisabled
		details.Notes = appendUnique(details.Notes, "systemd_linked_unit")
	default:
		status.AutostartPolicy = PolicyUnknown
	}

	switch {
	case details.Masked || loadState == "error" || loadState == "bad-setting":
		status.AuthoritativeState = StateDegraded
		if details.Masked {
			status.ManualGuidance = appendUnique(status.ManualGuidance, "linux_unmask_unit_first")
		} else {
			status.ManualGuidance = appendUnique(status.ManualGuidance, "linux_inspect_systemd_unit")
		}
	case status.RuntimeState == RuntimeStarting || status.RuntimeState == RuntimeStopping || status.RuntimeState == RuntimeReloading:
		status.AuthoritativeState = StateTransitioning
		status.ManualGuidance = appendUnique(status.ManualGuidance, "service_wait_transition")
	case status.RuntimeState == RuntimeFailed || status.RuntimeState == RuntimeDegraded:
		status.AuthoritativeState = StateDegraded
		status.ManualGuidance = appendUnique(status.ManualGuidance, "linux_inspect_systemd_unit")
	case status.AutostartPolicy == PolicyRuntimeOnly:
		status.AuthoritativeState = StateDegraded
		status.ManualGuidance = appendUnique(status.ManualGuidance, "linux_use_systemctl_enable")
	case status.AutostartPolicy == PolicyStatic || status.AutostartPolicy == PolicyIndirect || status.AutostartPolicy == PolicyGenerated || status.AutostartPolicy == PolicyExternal:
		status.AuthoritativeState = StateExternallyManaged
		status.RegistrationState = RegistrationExternallyManaged
		status.ManualGuidance = appendUnique(status.ManualGuidance, "linux_inspect_systemd_unit")
	case status.AutostartPolicy == PolicyEnabled:
		status.AuthoritativeState = StateRegisteredEnabled
		status.ManualGuidance = appendUnique(status.ManualGuidance, "linux_use_systemctl_disable")
	case status.AutostartPolicy == PolicyDisabled:
		status.AuthoritativeState = StateRegisteredDisabled
		status.ManualGuidance = appendUnique(status.ManualGuidance, "linux_use_systemctl_enable")
	default:
		status.AuthoritativeState = StateUnknown
		status.ManualGuidance = appendUnique(status.ManualGuidance, "linux_inspect_systemd_unit")
	}
}

func systemdUnitTargetsDifferentInstance(obs systemdUnitObservation, baseInstallRoot string) bool {
	if obs.WorkingDirectory != "" && !pathWithinRoot(obs.WorkingDirectory, baseInstallRoot, false) {
		return true
	}
	if obs.ExecStartHomeArg != "" && !pathWithinRoot(obs.ExecStartHomeArg, baseInstallRoot, false) {
		return true
	}
	if obs.ExecStartPath != "" && !pathWithinRoot(obs.ExecStartPath, baseInstallRoot, false) {
		return true
	}
	return false
}

func mapSystemdRuntimeState(activeState, subState string) RuntimeState {
	active := strings.ToLower(strings.TrimSpace(activeState))
	sub := strings.ToLower(strings.TrimSpace(subState))
	switch active {
	case "active":
		if sub == "failed" {
			return RuntimeFailed
		}
		return RuntimeRunning
	case "inactive":
		return RuntimeStopped
	case "activating":
		return RuntimeStarting
	case "deactivating":
		return RuntimeStopping
	case "reloading":
		return RuntimeReloading
	case "failed":
		return RuntimeFailed
	default:
		return RuntimeUnknown
	}
}

func parseSystemdKeyValues(raw string) map[string]string {
	out := make(map[string]string)
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimRight(line, "\r")
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		if k != "" {
			out[k] = strings.TrimSpace(v)
		}
	}
	return out
}

// extractSystemdExecStartInfo parses ExecStart path and the LAST effective
// `--home` / `--home=` value (matching cpamp-launcher CLI flag precedence).
func extractSystemdExecStartInfo(raw string) (execPath string, homeArg string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", ""
	}
	if idx := strings.Index(trimmed, "path="); idx >= 0 {
		rest := trimmed[idx+len("path="):]
		if semi := strings.Index(rest, ";"); semi >= 0 {
			rest = rest[:semi]
		}
		execPath = strings.TrimSpace(rest)
	}
	if idx := strings.Index(trimmed, "argv[]="); idx >= 0 {
		rest := trimmed[idx+len("argv[]="):]
		if semi := strings.Index(rest, ";"); semi >= 0 {
			rest = rest[:semi]
		}
		fields := tokenizeSimpleArgs(rest)
		for i := 0; i < len(fields); i++ {
			field := fields[i]
			if strings.HasPrefix(field, "--home=") {
				homeArg = strings.TrimSpace(strings.TrimPrefix(field, "--home="))
			} else if field == "--home" && i+1 < len(fields) {
				homeArg = strings.TrimSpace(fields[i+1])
				i++
			}
		}
	}
	if execPath == "" {
		fields := tokenizeSimpleArgs(trimmed)
		if len(fields) > 0 && strings.HasPrefix(fields[0], "/") {
			execPath = fields[0]
		}
	}
	return execPath, homeArg
}

func tokenizeSimpleArgs(raw string) []string {
	var tokens []string
	var cur strings.Builder
	var quote rune
	inToken := false
	for _, r := range raw {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '"' || r == '\'':
			quote = r
			inToken = true
		case r == ' ' || r == '\t':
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

func parseSystemdInstallMetadata(content string) (alsoUnits []string, aliases []string) {
	inInstall := false
	for _, rawLine := range strings.Split(content, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			inInstall = strings.EqualFold(line, "[Install]")
			continue
		}
		if !inInstall {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		switch strings.TrimSpace(k) {
		case "Also":
			alsoUnits = appendUnique(alsoUnits, strings.Fields(v)...)
		case "Alias":
			aliases = appendUnique(aliases, strings.Fields(v)...)
		}
	}
	return alsoUnits, aliases
}

func isSystemdPermissionError(text string) bool {
	return strings.Contains(text, "access denied") ||
		strings.Contains(text, "permission denied") ||
		strings.Contains(text, "interactive authentication required")
}

func isSystemdBusError(text string) bool {
	return strings.Contains(text, "system has not been booted with systemd") ||
		strings.Contains(text, "failed to connect to bus") ||
		strings.Contains(text, "failed to connect to system scope bus") ||
		strings.Contains(text, "could not connect to bus")
}

func firstNonEmptyLine(raw string) string {
	for _, line := range strings.Split(raw, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed != "" {
			return trimmed
		}
	}
	return ""
}
