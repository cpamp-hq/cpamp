package nativeservice

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type darwinProbeInput struct {
	Label           string
	LabelValid      bool
	BaseInstallRoot string
	HomeDir         string
	LaunchAgentDir  string
	EffectiveUID    int
}

type launchdPlistMetadata struct {
	Label            string
	Program          string
	WorkingDirectory string
	ProgramArguments []string
	RunAtLoad        *bool
	KeepAlive        string
	Disabled         *bool
}

type launchdPrintObservation struct {
	Domain           string
	Scope            ServiceScope
	Loaded           bool
	ConfirmedAbsent  bool
	QueryFailed      bool
	PermissionDenied bool
	State            string
	LastExitCode     *int
}

type launchdDisabledResult struct {
	Override         *bool
	Known            bool
	PermissionDenied bool
}

type plistLookupState int

const (
	plistAbsent plistLookupState = iota
	plistPresent
	plistUnobservable
)

type plistLookupResult struct {
	State            plistLookupState
	Data             []byte
	PermissionDenied bool
}

func probeDarwin(ctx context.Context, input darwinProbeInput, runner CommandRunner, fs FSReader) Status {
	status := Status{
		AuthoritativeState: StateUnknown,
		RegistrationState:  RegistrationUnknown,
		AutostartPolicy:    PolicyUnknown,
		RuntimeState:       RuntimeUnknown,
		Scope:              ScopeUnknown,
		ServiceManager:     ManagerLaunchd,
		ReadOnly:           true,
	}

	if !input.LabelValid {
		status.ProbeErrorCode = "invalid_service_identifier"
		status.OSDetails.Notes = appendUnique(status.OSDetails.Notes, "invalid_configured_service_name")
		status.ManualGuidance = appendUnique(status.ManualGuidance, "darwin_verify_label_env")
		return status
	}

	label := input.Label
	status.ServiceIdentifier = label
	status.OSDetails.Identifier = label

	userAnchorRoot, userRelPath, userDisplayPath, userRootValid := resolveVettedDarwinUserPlistPath(input.LaunchAgentDir, input.HomeDir, label)
	if !userRootValid && strings.TrimSpace(input.LaunchAgentDir) != "" {
		status.ProbeErrorCode = "untrusted_service_directory"
		status.OSDetails.Notes = appendUnique(status.OSDetails.Notes, "untrusted_fragment_path")
		status.ManualGuidance = appendUnique(status.ManualGuidance, "darwin_inspect_launchd_job")
		return status
	}

	plistFileName := label + ".plist"
	systemRelPath := filepath.Join("Library", "LaunchDaemons", plistFileName)
	systemDisplayPath := filepath.Join("/Library/LaunchDaemons", plistFileName)

	userLookup := readPlistUnderAnchor(fs, userAnchorRoot, userRelPath)
	systemLookup := readPlistUnderAnchor(fs, "/", systemRelPath)

	// Keep unobservable plist lookups strictly distinct from confirmed presence
	// so an unreadable or symlinked directory never fabricates RegistrationRegistered
	// or a dual-scope conflict.
	if userLookup.State == plistUnobservable || systemLookup.State == plistUnobservable {
		status.AuthoritativeState = StateUnknown
		status.RegistrationState = RegistrationUnknown
		status.AutostartPolicy = PolicyUnknown
		if userLookup.PermissionDenied || systemLookup.PermissionDenied {
			status.ProbeErrorCode = "permission_denied"
			status.OSDetails.Notes = appendUnique(status.OSDetails.Notes, "launchctl_permission_denied")
		} else {
			status.ProbeErrorCode = "non_regular_service_file"
			status.OSDetails.Notes = appendUnique(status.OSDetails.Notes, "non_regular_service_file")
		}
		status.ManualGuidance = appendUnique(status.ManualGuidance, "darwin_inspect_launchd_job")
		return status
	}

	userPlistPresent := userLookup.State == plistPresent
	systemPlistPresent := systemLookup.State == plistPresent
	userPlistPath := userDisplayPath
	systemPlistPath := systemDisplayPath
	userPlistData := userLookup.Data
	systemPlistData := systemLookup.Data

	if userPlistPresent && systemPlistPresent {
		status.AuthoritativeState = StateConflict
		status.RegistrationState = RegistrationConflict
		status.AutostartPolicy = PolicyConflict
		status.Scope = ScopeSystem
		status.OSDetails.PlistPresent = boolPtr(true)
		status.OSDetails.ConflictIdentifiers = appendUnique(nil, sanitizeDisplayPath(userPlistPath), sanitizeDisplayPath(systemPlistPath))
		status.OSDetails.Notes = appendUnique(status.OSDetails.Notes, "launchd_dual_scope_conflict")
		status.ManualGuidance = appendUnique(status.ManualGuidance, "darwin_resolve_dual_scope_conflict")
		return status
	}

	launchctlBin, hasLaunchctl := resolveTrustedBinary(fs, []string{"/bin/launchctl"})

	// Observe system and user domains independently and track per-scope failures
	// so a loaded job in one scope never hides an unobserved failure in the other.
	var loadedSystem *launchdPrintObservation
	var loadedUser *launchdPrintObservation
	systemPermDenied, systemQueryFailed := false, false
	userPermDenied, userQueryFailed := false, false

	if hasLaunchctl {
		sysObs := queryLaunchctlPrint(ctx, runner, launchctlBin, "system", ScopeSystem, label)
		switch {
		case sysObs.Loaded:
			loadedSystem = &sysObs
		case sysObs.PermissionDenied:
			systemPermDenied = true
		case sysObs.QueryFailed:
			systemQueryFailed = true
		}

		if input.EffectiveUID >= 0 {
			for _, dom := range []string{fmt.Sprintf("gui/%d", input.EffectiveUID), fmt.Sprintf("user/%d", input.EffectiveUID)} {
				uObs := queryLaunchctlPrint(ctx, runner, launchctlBin, dom, ScopeUser, label)
				if uObs.Loaded {
					copyObs := uObs
					loadedUser = &copyObs
					break
				}
				if uObs.PermissionDenied {
					userPermDenied = true
				} else if uObs.QueryFailed {
					userQueryFailed = true
				}
			}
		}
	}

	// Detect dual-scope conflicts across loaded jobs and plists.
	if loadedSystem != nil && loadedUser != nil {
		status.AuthoritativeState = StateConflict
		status.RegistrationState = RegistrationConflict
		status.AutostartPolicy = PolicyConflict
		status.Scope = ScopeSystem
		status.OSDetails.LaunchdLoaded = boolPtr(true)
		status.OSDetails.ConflictIdentifiers = appendUnique(nil, loadedSystem.Domain+"/"+label, loadedUser.Domain+"/"+label)
		status.OSDetails.Notes = appendUnique(status.OSDetails.Notes, "launchd_dual_scope_conflict")
		status.ManualGuidance = appendUnique(status.ManualGuidance, "darwin_resolve_dual_scope_conflict")
		return status
	}
	if userPlistPresent && loadedSystem != nil {
		status.AuthoritativeState = StateConflict
		status.RegistrationState = RegistrationConflict
		status.AutostartPolicy = PolicyConflict
		status.Scope = ScopeSystem
		status.OSDetails.PlistPresent = boolPtr(true)
		status.OSDetails.LaunchdLoaded = boolPtr(true)
		status.OSDetails.ConflictIdentifiers = appendUnique(nil, sanitizeDisplayPath(userPlistPath), loadedSystem.Domain+"/"+label)
		status.OSDetails.Notes = appendUnique(status.OSDetails.Notes, "launchd_dual_scope_conflict")
		status.ManualGuidance = appendUnique(status.ManualGuidance, "darwin_resolve_dual_scope_conflict")
		return status
	}
	if systemPlistPresent && loadedUser != nil {
		status.AuthoritativeState = StateConflict
		status.RegistrationState = RegistrationConflict
		status.AutostartPolicy = PolicyConflict
		status.Scope = ScopeSystem
		status.OSDetails.PlistPresent = boolPtr(true)
		status.OSDetails.LaunchdLoaded = boolPtr(true)
		status.OSDetails.ConflictIdentifiers = appendUnique(nil, sanitizeDisplayPath(systemPlistPath), loadedUser.Domain+"/"+label)
		status.OSDetails.Notes = appendUnique(status.OSDetails.Notes, "launchd_dual_scope_conflict")
		status.ManualGuidance = appendUnique(status.ManualGuidance, "darwin_resolve_dual_scope_conflict")
		return status
	}

	hasPlist := userPlistPresent || systemPlistPresent
	if !hasPlist {
		if loadedSystem != nil || loadedUser != nil {
			obs := loadedUser
			otherFailed := systemQueryFailed
			otherDenied := systemPermDenied
			if loadedSystem != nil {
				obs = loadedSystem
				otherFailed = userQueryFailed
				otherDenied = userPermDenied
			}
			status.RuntimeState = mapLaunchdRuntimeState(*obs)
			status.Scope = obs.Scope
			status.OSDetails.LaunchdDomain = obs.Domain
			status.OSDetails.PlistPresent = boolPtr(false)
			status.OSDetails.LaunchdLoaded = boolPtr(true)
			status.OSDetails.Notes = appendUnique(status.OSDetails.Notes, "launchd_loaded_without_plist")
			if otherFailed || otherDenied {
				status.AuthoritativeState = StateUnknown
				status.RegistrationState = RegistrationExternallyManaged
				status.AutostartPolicy = PolicyUnknown
				if otherDenied {
					status.ProbeErrorCode = "permission_denied"
				} else {
					status.ProbeErrorCode = "launchctl_query_failed"
				}
				status.OSDetails.Notes = appendUnique(status.OSDetails.Notes, "launchd_other_scope_unobserved")
				status.ManualGuidance = appendUnique(status.ManualGuidance, "darwin_inspect_launchd_job")
				return status
			}
			status.AuthoritativeState = StateExternallyManaged
			status.RegistrationState = RegistrationExternallyManaged
			status.AutostartPolicy = PolicyExternal
			status.ManualGuidance = appendUnique(status.ManualGuidance, "darwin_inspect_launchd_job")
			return status
		}
		if !hasLaunchctl {
			status.ProbeErrorCode = "launchctl_unavailable"
			status.OSDetails.PlistPresent = boolPtr(false)
			status.OSDetails.Notes = appendUnique(status.OSDetails.Notes, "launchctl_not_found")
			status.ManualGuidance = appendUnique(status.ManualGuidance, "darwin_inspect_launchd_job")
			return status
		}
		if systemPermDenied || userPermDenied {
			status.ProbeErrorCode = "permission_denied"
			status.OSDetails.PlistPresent = boolPtr(false)
			status.OSDetails.Notes = appendUnique(status.OSDetails.Notes, "launchctl_permission_denied")
			status.ManualGuidance = appendUnique(status.ManualGuidance, "darwin_inspect_launchd_job")
			return status
		}
		if systemQueryFailed || userQueryFailed {
			status.ProbeErrorCode = "launchctl_query_failed"
			status.OSDetails.PlistPresent = boolPtr(false)
			status.OSDetails.Notes = appendUnique(status.OSDetails.Notes, "launchctl_query_failed")
			status.ManualGuidance = appendUnique(status.ManualGuidance, "darwin_inspect_launchd_job")
			return status
		}
		status.AuthoritativeState = StateUnregistered
		status.RegistrationState = RegistrationUnregistered
		status.AutostartPolicy = PolicyUnregistered
		status.RuntimeState = RuntimeStopped
		status.Scope = ScopeNone
		status.OSDetails.PlistPresent = boolPtr(false)
		status.OSDetails.LaunchdLoaded = boolPtr(false)
		status.ManualGuidance = appendUnique(status.ManualGuidance, "darwin_use_cpampctl_install")
		return status
	}

	selectedScope := ScopeUser
	selectedPath := userPlistPath
	selectedDomain := darwinUserDomain(input.EffectiveUID)
	selectedData := userPlistData
	var selectedLoaded *launchdPrintObservation = loadedUser
	selectedPermDenied, selectedQueryFailed := userPermDenied, userQueryFailed
	otherPermDenied, otherQueryFailed := systemPermDenied, systemQueryFailed

	if systemPlistPresent {
		selectedScope = ScopeSystem
		selectedPath = systemPlistPath
		selectedDomain = "system"
		selectedData = systemPlistData
		selectedLoaded = loadedSystem
		selectedPermDenied, selectedQueryFailed = systemPermDenied, systemQueryFailed
		otherPermDenied, otherQueryFailed = userPermDenied, userQueryFailed
	} else if loadedUser != nil {
		selectedDomain = loadedUser.Domain
	}

	status.Scope = selectedScope
	status.RegistrationState = RegistrationRegistered
	status.OSDetails.PlistPath = sanitizeDisplayPath(selectedPath)
	status.OSDetails.PlistPresent = boolPtr(true)
	status.OSDetails.LaunchdDomain = selectedDomain

	selectedMeta, parseErr := parseLaunchdPlist(selectedData)
	if parseErr != nil {
		status.AuthoritativeState = StateDegraded
		status.AutostartPolicy = PolicyUnknown
		status.ProbeErrorCode = "plist_parse_failed"
		status.OSDetails.Notes = appendUnique(status.OSDetails.Notes, "launchd_plist_malformed")
		status.ManualGuidance = appendUnique(status.ManualGuidance, "darwin_inspect_launchd_job")
		return status
	}

	status.OSDetails.RunAtLoad = selectedMeta.RunAtLoad
	status.OSDetails.KeepAlive = selectedMeta.KeepAlive
	if selectedMeta.Disabled != nil {
		status.OSDetails.LaunchdDisabled = selectedMeta.Disabled
	}

	if selectedMeta.Label != "" && selectedMeta.Label != label {
		status.AuthoritativeState = StateConflict
		status.RegistrationState = RegistrationConflict
		status.AutostartPolicy = PolicyConflict
		status.OSDetails.ConflictIdentifiers = appendUnique(status.OSDetails.ConflictIdentifiers, selectedMeta.Label)
		status.OSDetails.Notes = appendUnique(status.OSDetails.Notes, "launchd_plist_label_mismatch")
		status.ManualGuidance = appendUnique(status.ManualGuidance, "darwin_inspect_launchd_job")
		return status
	}

	if input.BaseInstallRoot != "" && launchdPlistTargetsDifferentInstance(selectedMeta, input.BaseInstallRoot) {
		status.AuthoritativeState = StateConflict
		status.RegistrationState = RegistrationConflict
		status.AutostartPolicy = PolicyConflict
		status.OSDetails.ConflictIdentifiers = appendUnique(status.OSDetails.ConflictIdentifiers, sanitizeDisplayPath(selectedPath))
		status.OSDetails.Notes = appendUnique(status.OSDetails.Notes, "plist_targets_different_instance")
		status.ManualGuidance = appendUnique(status.ManualGuidance, "darwin_verify_plist_install_root")
		return status
	}

	var disabledRes launchdDisabledResult
	if hasLaunchctl {
		if selectedLoaded != nil {
			status.OSDetails.LaunchdLoaded = boolPtr(true)
			status.RuntimeState = mapLaunchdRuntimeState(*selectedLoaded)
		} else if selectedPermDenied {
			status.ProbeErrorCode = "permission_denied"
			status.OSDetails.Notes = appendUnique(status.OSDetails.Notes, "launchctl_permission_denied")
		} else if selectedQueryFailed {
			status.ProbeErrorCode = "launchctl_query_failed"
			status.OSDetails.Notes = appendUnique(status.OSDetails.Notes, "launchctl_query_failed")
		} else {
			status.OSDetails.LaunchdLoaded = boolPtr(false)
			status.RuntimeState = RuntimeStopped
		}

		if otherPermDenied || otherQueryFailed {
			status.OSDetails.Notes = appendUnique(status.OSDetails.Notes, "launchd_other_scope_unobserved")
			if status.ProbeErrorCode == "" {
				if otherPermDenied {
					status.ProbeErrorCode = "permission_denied"
				} else {
					status.ProbeErrorCode = "launchctl_query_failed"
				}
			}
		}

		disabledRes = queryLaunchctlDisabledOverride(ctx, runner, launchctlBin, selectedDomain, label)
	} else {
		status.ProbeErrorCode = "launchctl_unavailable"
		status.OSDetails.Notes = appendUnique(status.OSDetails.Notes, "launchctl_not_found")
	}

	effectiveDisabled := false
	if selectedMeta.Disabled != nil && *selectedMeta.Disabled {
		effectiveDisabled = true
		status.OSDetails.Notes = appendUnique(status.OSDetails.Notes, "launchd_plist_disabled")
	}
	if disabledRes.Known && disabledRes.Override != nil {
		status.OSDetails.LaunchdDisabled = disabledRes.Override
		effectiveDisabled = *disabledRes.Override
		if *disabledRes.Override {
			status.OSDetails.Notes = appendUnique(status.OSDetails.Notes, "launchd_disabled_override")
		}
	} else if hasLaunchctl && !disabledRes.Known {
		status.OSDetails.Notes = appendUnique(status.OSDetails.Notes, "launchd_disabled_override_unknown")
		if disabledRes.PermissionDenied && status.ProbeErrorCode == "" {
			status.ProbeErrorCode = "permission_denied"
		} else if status.ProbeErrorCode == "" {
			status.ProbeErrorCode = "launchctl_query_failed"
		}
	}

	if selectedMeta.KeepAlive == "true" {
		status.OSDetails.Notes = appendUnique(status.OSDetails.Notes, "launchd_keep_alive_always")
	} else if selectedMeta.KeepAlive == "dictionary" {
		status.OSDetails.Notes = appendUnique(status.OSDetails.Notes, "launchd_keep_alive_conditional")
	}

	// Never project guessed effective AutostartPolicy when launchctl or
	// print-disabled verification was incomplete. Plist intent remains preserved
	// separately in OSDetails.RunAtLoad / KeepAlive / LaunchdDisabled.
	if !hasLaunchctl || !disabledRes.Known {
		status.AutostartPolicy = PolicyUnknown
		status.AuthoritativeState = StateUnknown
		status.ManualGuidance = appendUnique(status.ManualGuidance, "darwin_inspect_launchd_job")
		return status
	}

	runAtLoad := selectedMeta.RunAtLoad != nil && *selectedMeta.RunAtLoad
	keepAliveImpliesLoad := selectedMeta.KeepAlive == "true"
	switch {
	case effectiveDisabled:
		status.AutostartPolicy = PolicyDisabled
	case runAtLoad || keepAliveImpliesLoad:
		status.AutostartPolicy = PolicyEnabled
		if !runAtLoad && keepAliveImpliesLoad {
			status.OSDetails.Notes = appendUnique(status.OSDetails.Notes, "launchd_keep_alive_implies_run_at_load")
		}
	case selectedMeta.KeepAlive == "dictionary":
		status.AutostartPolicy = PolicyTrigger
		status.OSDetails.Notes = appendUnique(status.OSDetails.Notes, "launchd_keep_alive_without_run_at_load")
	default:
		status.AutostartPolicy = PolicyDemand
	}

	switch {
	case status.ProbeErrorCode != "":
		status.AuthoritativeState = StateUnknown
		status.ManualGuidance = appendUnique(status.ManualGuidance, "darwin_inspect_launchd_job")
	case status.RuntimeState == RuntimeStarting || status.RuntimeState == RuntimeStopping:
		status.AuthoritativeState = StateTransitioning
		status.ManualGuidance = appendUnique(status.ManualGuidance, "service_wait_transition")
	case status.RuntimeState == RuntimeFailed || status.RuntimeState == RuntimeDegraded:
		status.AuthoritativeState = StateDegraded
		status.ManualGuidance = appendUnique(status.ManualGuidance, "darwin_inspect_launchd_job")
	case status.AutostartPolicy == PolicyEnabled:
		status.AuthoritativeState = StateRegisteredEnabled
		status.ManualGuidance = appendUnique(status.ManualGuidance, "darwin_manage_via_launchctl")
	case status.AutostartPolicy == PolicyDisabled || status.AutostartPolicy == PolicyDemand:
		status.AuthoritativeState = StateRegisteredDisabled
		status.ManualGuidance = appendUnique(status.ManualGuidance, "darwin_manage_via_launchctl")
	case status.AutostartPolicy == PolicyTrigger:
		status.AuthoritativeState = StateExternallyManaged
		status.ManualGuidance = appendUnique(status.ManualGuidance, "darwin_inspect_launchd_job")
	default:
		status.AuthoritativeState = StateUnknown
		status.ManualGuidance = appendUnique(status.ManualGuidance, "darwin_inspect_launchd_job")
	}

	return status
}

func darwinUserDomain(uid int) string {
	if uid < 0 {
		return "gui/0"
	}
	return fmt.Sprintf("gui/%d", uid)
}

// resolveVettedDarwinUserPlistPath anchors confinement at $HOME itself so
// every component beneath $HOME (Library, LaunchAgents, optional relative
// subdirectory, and <label>.plist) is opened via component-wise O_NOFOLLOW
// traversal — rejecting symlinks on Library, LaunchAgents, subdirs, or leaf.
func resolveVettedDarwinUserPlistPath(explicitDir, homeDir, label string) (anchorRoot, relPath, displayPath string, valid bool) {
	home := normalizeInstallRoot(homeDir)
	if home == "" {
		return "", "", "", strings.TrimSpace(explicitDir) == ""
	}
	standardDir := filepath.Join(home, "Library", "LaunchAgents")
	fileName := label + ".plist"
	if strings.TrimSpace(explicitDir) == "" {
		rel := filepath.Join("Library", "LaunchAgents", fileName)
		return home, rel, filepath.Join(home, rel), true
	}
	cleaned := normalizeInstallRoot(explicitDir)
	if cleaned == "" || !pathWithinRoot(cleaned, standardDir, false) {
		return "", "", "", false
	}
	relFromAgents, err := filepath.Rel(standardDir, cleaned)
	if err != nil || relFromAgents == ".." || strings.HasPrefix(relFromAgents, ".."+string(filepath.Separator)) || filepath.IsAbs(relFromAgents) {
		return "", "", "", false
	}
	rel := filepath.Join("Library", "LaunchAgents", fileName)
	if relFromAgents != "." && relFromAgents != "" {
		rel = filepath.Join("Library", "LaunchAgents", relFromAgents, fileName)
	}
	return home, rel, filepath.Join(home, rel), true
}

// readPlistUnderAnchor reads relPath strictly beneath anchorRoot and reports
// explicit 3-state lookup results (absent vs confirmed-present vs unobservable).
func readPlistUnderAnchor(fs FSReader, anchorRoot, relPath string) plistLookupResult {
	if fs == nil || strings.TrimSpace(anchorRoot) == "" || strings.TrimSpace(relPath) == "" {
		return plistLookupResult{State: plistAbsent}
	}
	content, readErr := fs.ReadFileUnderRoot(anchorRoot, relPath)
	if readErr != nil {
		if errors.Is(readErr, os.ErrNotExist) {
			return plistLookupResult{State: plistAbsent}
		}
		return plistLookupResult{
			State:            plistUnobservable,
			PermissionDenied: errors.Is(readErr, os.ErrPermission),
		}
	}
	return plistLookupResult{State: plistPresent, Data: content}
}

func queryLaunchctlPrint(ctx context.Context, runner CommandRunner, launchctlBin, domain string, scope ServiceScope, label string) launchdPrintObservation {
	obs := launchdPrintObservation{Domain: domain, Scope: scope}
	res, err := runner.Run(ctx, launchctlBin, "print", domain+"/"+label)
	combined := strings.ToLower(res.Stderr + "\n" + res.Stdout)
	if err != nil {
		if strings.Contains(combined, "operation not permitted") || strings.Contains(combined, "permission denied") || strings.Contains(combined, "not privileged") {
			obs.PermissionDenied = true
			return obs
		}
		if res.ExitCode == 113 || strings.Contains(combined, "could not find service") || strings.Contains(combined, "bad request") {
			obs.ConfirmedAbsent = true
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

	obs.Loaded = true
	for _, rawLine := range strings.Split(res.Stdout, "\n") {
		line := strings.TrimSpace(rawLine)
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(k))
		val := strings.TrimSpace(v)
		switch key {
		case "state":
			obs.State = strings.ToLower(val)
		case "last exit code":
			fields := strings.Fields(val)
			if len(fields) > 0 {
				if code, convErr := strconv.Atoi(strings.TrimSuffix(fields[0], ",")); convErr == nil {
					obs.LastExitCode = &code
				}
			}
		}
	}
	return obs
}

// queryLaunchctlDisabledOverride requires a clean zero-exit recognized
// `print-disabled` table before reporting Known=true.
func queryLaunchctlDisabledOverride(ctx context.Context, runner CommandRunner, launchctlBin, domain, label string) launchdDisabledResult {
	res, err := runner.Run(ctx, launchctlBin, "print-disabled", domain)
	combined := strings.ToLower(res.Stderr + "\n" + res.Stdout)
	if err != nil {
		if strings.Contains(combined, "operation not permitted") || strings.Contains(combined, "permission denied") || strings.Contains(combined, "not privileged") {
			return launchdDisabledResult{Known: false, PermissionDenied: true}
		}
		return launchdDisabledResult{Known: false}
	}
	stdoutLower := strings.ToLower(res.Stdout)
	if !strings.Contains(stdoutLower, "disabled services") && !strings.Contains(res.Stdout, "=>") && !strings.Contains(res.Stdout, "{") {
		return launchdDisabledResult{Known: false}
	}
	quoted := `"` + label + `"`
	for _, rawLine := range strings.Split(res.Stdout, "\n") {
		line := strings.TrimSpace(rawLine)
		if !strings.Contains(line, quoted) {
			continue
		}
		_, right, ok := strings.Cut(line, "=>")
		if !ok {
			continue
		}
		val := strings.ToLower(strings.TrimSpace(right))
		switch val {
		case "true", "disabled":
			return launchdDisabledResult{Override: boolPtr(true), Known: true}
		case "false", "enabled":
			return launchdDisabledResult{Override: boolPtr(false), Known: true}
		}
	}
	if res.StdoutTruncated {
		return launchdDisabledResult{Known: false}
	}
	return launchdDisabledResult{Override: nil, Known: true}
}

func mapLaunchdRuntimeState(obs launchdPrintObservation) RuntimeState {
	if !obs.Loaded {
		return RuntimeStopped
	}
	switch obs.State {
	case "running":
		return RuntimeRunning
	case "spawning":
		return RuntimeStarting
	case "stopping", "terminating":
		return RuntimeStopping
	case "waiting", "not running", "inactive":
		if obs.LastExitCode != nil && *obs.LastExitCode != 0 {
			return RuntimeFailed
		}
		return RuntimeStopped
	default:
		if obs.LastExitCode != nil && *obs.LastExitCode != 0 {
			return RuntimeFailed
		}
		return RuntimeUnknown
	}
}

func launchdPlistTargetsDifferentInstance(meta launchdPlistMetadata, baseInstallRoot string) bool {
	if meta.WorkingDirectory != "" && !pathWithinRoot(meta.WorkingDirectory, baseInstallRoot, false) {
		return true
	}
	if meta.Program != "" && isAbsAnyOS(meta.Program) && !pathWithinRoot(meta.Program, baseInstallRoot, false) {
		return true
	}
	effectiveHome := ""
	for i := 0; i < len(meta.ProgramArguments); i++ {
		arg := meta.ProgramArguments[i]
		if strings.HasPrefix(arg, "--home=") {
			effectiveHome = strings.TrimSpace(strings.TrimPrefix(arg, "--home="))
		} else if arg == "--home" && i+1 < len(meta.ProgramArguments) {
			effectiveHome = strings.TrimSpace(meta.ProgramArguments[i+1])
			i++
		}
	}
	if effectiveHome != "" && !pathWithinRoot(effectiveHome, baseInstallRoot, false) {
		return true
	}
	if len(meta.ProgramArguments) > 0 && isAbsAnyOS(meta.ProgramArguments[0]) {
		if !pathWithinRoot(meta.ProgramArguments[0], baseInstallRoot, false) {
			return true
		}
	}
	return false
}

// parseLaunchdPlist parses strictly non-secret top-level keys from an XML
// launchd plist (Label, Program, WorkingDirectory, ProgramArguments, RunAtLoad,
// KeepAlive, Disabled). EnvironmentVariables are deliberately skipped.
func parseLaunchdPlist(data []byte) (launchdPlistMetadata, error) {
	meta := launchdPlistMetadata{KeepAlive: "unset"}
	if len(data) == 0 {
		return meta, fmt.Errorf("empty plist")
	}
	dec := xml.NewDecoder(strings.NewReader(string(data)))

	for {
		tok, err := dec.Token()
		if err != nil {
			return meta, err
		}
		if start, ok := tok.(xml.StartElement); ok && start.Name.Local == "dict" {
			break
		}
	}

	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return meta, err
		}
		switch t := tok.(type) {
		case xml.EndElement:
			if t.Name.Local == "dict" {
				return meta, nil
			}
		case xml.StartElement:
			if t.Name.Local != "key" {
				if skipErr := dec.Skip(); skipErr != nil {
					return meta, skipErr
				}
				continue
			}
			var keyName string
			if err := dec.DecodeElement(&keyName, &t); err != nil {
				return meta, err
			}
			valStart, err := nextStartElement(dec)
			if err != nil {
				return meta, err
			}
			switch keyName {
			case "Label":
				if valStart.Name.Local == "string" {
					var s string
					if err := dec.DecodeElement(&s, &valStart); err != nil {
						return meta, err
					}
					meta.Label = strings.TrimSpace(s)
				} else if err := dec.Skip(); err != nil {
					return meta, err
				}
			case "Program":
				if valStart.Name.Local == "string" {
					var s string
					if err := dec.DecodeElement(&s, &valStart); err != nil {
						return meta, err
					}
					meta.Program = strings.TrimSpace(s)
				} else if err := dec.Skip(); err != nil {
					return meta, err
				}
			case "WorkingDirectory":
				if valStart.Name.Local == "string" {
					var s string
					if err := dec.DecodeElement(&s, &valStart); err != nil {
						return meta, err
					}
					meta.WorkingDirectory = strings.TrimSpace(s)
				} else if err := dec.Skip(); err != nil {
					return meta, err
				}
			case "ProgramArguments":
				if valStart.Name.Local == "array" {
					args, err := decodePlistStringArray(dec)
					if err != nil {
						return meta, err
					}
					meta.ProgramArguments = args
				} else if err := dec.Skip(); err != nil {
					return meta, err
				}
			case "RunAtLoad":
				switch valStart.Name.Local {
				case "true":
					meta.RunAtLoad = boolPtr(true)
				case "false":
					meta.RunAtLoad = boolPtr(false)
				}
				if err := dec.Skip(); err != nil {
					return meta, err
				}
			case "Disabled":
				switch valStart.Name.Local {
				case "true":
					meta.Disabled = boolPtr(true)
				case "false":
					meta.Disabled = boolPtr(false)
				}
				if err := dec.Skip(); err != nil {
					return meta, err
				}
			case "KeepAlive":
				switch valStart.Name.Local {
				case "true":
					meta.KeepAlive = "true"
				case "false":
					meta.KeepAlive = "false"
				case "dict":
					meta.KeepAlive = "dictionary"
				}
				if err := dec.Skip(); err != nil {
					return meta, err
				}
			default:
				if err := dec.Skip(); err != nil {
					return meta, err
				}
			}
		}
	}
	return meta, nil
}

func nextStartElement(dec *xml.Decoder) (xml.StartElement, error) {
	for {
		tok, err := dec.Token()
		if err != nil {
			return xml.StartElement{}, err
		}
		if start, ok := tok.(xml.StartElement); ok {
			return start, nil
		}
	}
}

func decodePlistStringArray(dec *xml.Decoder) ([]string, error) {
	var out []string
	for {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.EndElement:
			if t.Name.Local == "array" {
				return out, nil
			}
		case xml.StartElement:
			if t.Name.Local == "string" {
				var s string
				if err := dec.DecodeElement(&s, &t); err != nil {
					return nil, err
				}
				out = append(out, strings.TrimSpace(s))
			} else if err := dec.Skip(); err != nil {
				return nil, err
			}
		}
	}
}
