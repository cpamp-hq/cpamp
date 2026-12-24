package main

import (
	"errors"
	"fmt"
	"strings"
)

const posixRootUID = 0

// IdentityProfile identifies the process-identity deployment profile without
// inferring slot, trust, service scope, or privilege-separation behavior from
// a single boolean.
type IdentityProfile string

const (
	IdentityProfileDockerEmbedded    IdentityProfile = "docker_embedded"
	IdentityProfileLinuxRootNative   IdentityProfile = "linux_root_native"
	IdentityProfileSameAccountNative IdentityProfile = "same_account_native"
)

// ServiceScope describes the OS service registration scope independently of
// slot capability and privilege separation. Agent (user) scope never implies
// daemon (system/root) authority.
type ServiceScope string

const (
	ServiceScopeNone   ServiceScope = "none"
	ServiceScopeUser   ServiceScope = "user"
	ServiceScopeSystem ServiceScope = "system"
)

// SlotCapabilityPolicy controls CPAMP slot cold-start arbitration, slot
// control IPC, and upgrade-worker admission independently of identity, trust,
// service scope, and privilege separation.
type SlotCapabilityPolicy struct {
	Arbitration   bool
	ControlIPC    bool
	UpgradeWorker bool
}

// AnyEnabled reports whether any slot store-backed capability is enabled.
func (s SlotCapabilityPolicy) AnyEnabled() bool {
	return s.Arbitration || s.ControlIPC
}

// TrustPolicy controls filesystem ownership and trust verification policy for
// base installations, slot stores, and secret token files.
type TrustPolicy struct {
	RequireRootOwnership  bool
	CheckRootGID          bool
	ExpectedOwnerUID      int
	EnforcePOSIXOwnership bool
}

// PrivilegeSeparationPolicy controls root launcher enforcement, dedicated CPA
// UID/GID identity resolution/propagation, and root-owned corridor/gateway
// directory ownership setup.
type PrivilegeSeparationPolicy struct {
	RequireRootLauncher         bool
	ResolveDedicatedCPAIdentity bool
	ChownCorridorAndGateway     bool
}

// LauncherRuntimePolicy explicitly models the five independent launcher
// dimensions decoupled under JNL-13:
//  1. Slot capability
//  2. Identity profile
//  3. Trust policy
//  4. Service scope
//  5. Privilege separation
type LauncherRuntimePolicy struct {
	Mode                string
	Slot                SlotCapabilityPolicy
	Identity            IdentityProfile
	Trust               TrustPolicy
	ServiceScope        ServiceScope
	PrivilegeSeparation PrivilegeSeparationPolicy
}

// LauncherPolicyInput provides runtime context used to derive default
// LauncherRuntimePolicy values for a deployment profile.
type LauncherPolicyInput struct {
	GOOS           string
	Mode           string
	EffectiveUID   int
	EnvMap         map[string]string
	AllowNonLinux  bool
	AllowNonRoot   bool
	PolicyOverride *LauncherRuntimePolicy
}

// ResolveLauncherRuntimePolicy constructs and validates the 5-dimension
// LauncherRuntimePolicy for the given platform, mode, and identity context.
func ResolveLauncherRuntimePolicy(input LauncherPolicyInput) (LauncherRuntimePolicy, error) {
	if input.PolicyOverride != nil {
		p := *input.PolicyOverride
		if p.Mode == "" {
			p.Mode = input.Mode
		}
		if err := p.Validate(); err != nil {
			return LauncherRuntimePolicy{}, err
		}
		return p, nil
	}

	mode := strings.TrimSpace(input.Mode)
	if mode == "" {
		mode = LauncherModeDocker
	}
	goos := strings.TrimSpace(input.GOOS)

	switch mode {
	case LauncherModeDocker:
		return resolveDockerRuntimePolicy(goos, input.EffectiveUID, input.EnvMap, input.AllowNonRoot)
	case LauncherModeNative:
		return resolveNativeRuntimePolicy(goos, input.EffectiveUID, input.EnvMap, input.AllowNonLinux, input.AllowNonRoot)
	default:
		return LauncherRuntimePolicy{}, fmt.Errorf("invalid launcher mode %q", mode)
	}
}

func resolveDockerRuntimePolicy(goos string, effectiveUID int, envMap map[string]string, allowNonRoot bool) (LauncherRuntimePolicy, error) {
	requireRootOwner := true
	checkRootGID := true
	expectedUID := posixRootUID
	if allowNonRoot && effectiveUID != posixRootUID {
		requireRootOwner = false
		checkRootGID = false
		expectedUID = effectiveUID
	}

	serviceScope, err := resolveServiceScope(envMap, ServiceScopeNone)
	if err != nil {
		return LauncherRuntimePolicy{}, err
	}

	policy := LauncherRuntimePolicy{
		Mode: LauncherModeDocker,
		Slot: SlotCapabilityPolicy{
			Arbitration:   true,
			ControlIPC:    true,
			UpgradeWorker: true,
		},
		Identity: IdentityProfileDockerEmbedded,
		Trust: TrustPolicy{
			RequireRootOwnership:  requireRootOwner,
			CheckRootGID:          checkRootGID,
			ExpectedOwnerUID:      expectedUID,
			EnforcePOSIXOwnership: goos != "windows",
		},
		ServiceScope: serviceScope,
		PrivilegeSeparation: PrivilegeSeparationPolicy{
			RequireRootLauncher:         !allowNonRoot,
			ResolveDedicatedCPAIdentity: true,
			ChownCorridorAndGateway:     effectiveUID == posixRootUID,
		},
	}
	if err := policy.Validate(); err != nil {
		return LauncherRuntimePolicy{}, err
	}
	return policy, nil
}

func resolveNativeRuntimePolicy(goos string, effectiveUID int, envMap map[string]string, allowNonLinux, allowNonRoot bool) (LauncherRuntimePolicy, error) {
	if goos == "windows" {
		serviceScope, err := resolveServiceScope(envMap, ServiceScopeNone)
		if err != nil {
			return LauncherRuntimePolicy{}, err
		}
		policy := LauncherRuntimePolicy{
			Mode:     LauncherModeNative,
			Slot:     SlotCapabilityPolicy{},
			Identity: IdentityProfileSameAccountNative,
			Trust: TrustPolicy{
				RequireRootOwnership:  false,
				CheckRootGID:          false,
				ExpectedOwnerUID:      -1,
				EnforcePOSIXOwnership: false,
			},
			ServiceScope:        serviceScope,
			PrivilegeSeparation: PrivilegeSeparationPolicy{},
		}
		if err := policy.Validate(); err != nil {
			return LauncherRuntimePolicy{}, err
		}
		return policy, nil
	}

	isLinuxNative := goos == "linux" || allowNonLinux
	if !isLinuxNative {
		defaultScope := ServiceScopeNone
		if goos == "darwin" && isDarwinLaunchAgentEnv(envMap) {
			defaultScope = ServiceScopeUser
		}
		serviceScope, err := resolveServiceScope(envMap, defaultScope)
		if err != nil {
			return LauncherRuntimePolicy{}, err
		}
		policy := LauncherRuntimePolicy{
			Mode:     LauncherModeNative,
			Slot:     SlotCapabilityPolicy{},
			Identity: IdentityProfileSameAccountNative,
			Trust: TrustPolicy{
				RequireRootOwnership:  false,
				CheckRootGID:          false,
				ExpectedOwnerUID:      effectiveUID,
				EnforcePOSIXOwnership: true,
			},
			ServiceScope:        serviceScope,
			PrivilegeSeparation: PrivilegeSeparationPolicy{},
		}
		if err := policy.Validate(); err != nil {
			return LauncherRuntimePolicy{}, err
		}
		return policy, nil
	}

	// Linux native (or explicit allowNonLinux test harness).
	if allowNonRoot && effectiveUID != posixRootUID {
		serviceScope, err := resolveServiceScope(envMap, ServiceScopeNone)
		if err != nil {
			return LauncherRuntimePolicy{}, err
		}
		policy := LauncherRuntimePolicy{
			Mode: LauncherModeNative,
			Slot: SlotCapabilityPolicy{
				Arbitration:   true,
				ControlIPC:    true,
				UpgradeWorker: true,
			},
			Identity: IdentityProfileSameAccountNative,
			Trust: TrustPolicy{
				RequireRootOwnership:  false,
				CheckRootGID:          false,
				ExpectedOwnerUID:      effectiveUID,
				EnforcePOSIXOwnership: true,
			},
			ServiceScope: serviceScope,
			PrivilegeSeparation: PrivilegeSeparationPolicy{
				RequireRootLauncher:         false,
				ResolveDedicatedCPAIdentity: false,
				ChownCorridorAndGateway:     false,
			},
		}
		if err := policy.Validate(); err != nil {
			return LauncherRuntimePolicy{}, err
		}
		return policy, nil
	}

	defaultScope := ServiceScopeNone
	if isLinuxSystemdEnv(envMap) {
		defaultScope = ServiceScopeSystem
	}
	serviceScope, err := resolveServiceScope(envMap, defaultScope)
	if err != nil {
		return LauncherRuntimePolicy{}, err
	}
	policy := LauncherRuntimePolicy{
		Mode: LauncherModeNative,
		Slot: SlotCapabilityPolicy{
			Arbitration:   true,
			ControlIPC:    true,
			UpgradeWorker: true,
		},
		Identity: IdentityProfileLinuxRootNative,
		Trust: TrustPolicy{
			RequireRootOwnership:  true,
			CheckRootGID:          true,
			ExpectedOwnerUID:      posixRootUID,
			EnforcePOSIXOwnership: true,
		},
		ServiceScope: serviceScope,
		PrivilegeSeparation: PrivilegeSeparationPolicy{
			RequireRootLauncher:         !allowNonRoot,
			ResolveDedicatedCPAIdentity: true,
			ChownCorridorAndGateway:     effectiveUID == posixRootUID,
		},
	}
	if err := policy.Validate(); err != nil {
		return LauncherRuntimePolicy{}, err
	}
	return policy, nil
}

func resolveServiceScope(envMap map[string]string, fallback ServiceScope) (ServiceScope, error) {
	if envMap == nil {
		return fallback, nil
	}
	raw := strings.ToLower(strings.TrimSpace(envMap["CPAMP_SERVICE_SCOPE"]))
	if raw == "" {
		return fallback, nil
	}
	switch ServiceScope(raw) {
	case ServiceScopeNone, ServiceScopeUser, ServiceScopeSystem:
		return ServiceScope(raw), nil
	default:
		return "", fmt.Errorf("invalid CPAMP_SERVICE_SCOPE %q (want none, user, or system)", raw)
	}
}

func isLinuxSystemdEnv(envMap map[string]string) bool {
	if envMap == nil {
		return false
	}
	return strings.TrimSpace(envMap["INVOCATION_ID"]) != "" || strings.TrimSpace(envMap["SYSTEMD_EXEC_PID"]) != ""
}

func isDarwinLaunchAgentEnv(envMap map[string]string) bool {
	if envMap == nil {
		return false
	}
	svc := strings.TrimSpace(envMap["XPC_SERVICE_NAME"])
	return svc != "" && svc != "0"
}

// Validate checks internal safety invariants across the five dimensions without
// coupling unrelated capabilities.
func (p LauncherRuntimePolicy) Validate() error {
	switch p.Mode {
	case LauncherModeDocker, LauncherModeNative:
	default:
		return fmt.Errorf("unsupported launcher mode %q", p.Mode)
	}
	switch p.Identity {
	case IdentityProfileDockerEmbedded, IdentityProfileLinuxRootNative, IdentityProfileSameAccountNative:
	default:
		return fmt.Errorf("unsupported identity profile %q", p.Identity)
	}
	switch p.ServiceScope {
	case ServiceScopeNone, ServiceScopeUser, ServiceScopeSystem:
	default:
		return fmt.Errorf("unsupported service scope %q", p.ServiceScope)
	}

	// Same-account native profiles must never promote an ordinary user to root
	// ownership or root privilege separation.
	if p.Identity == IdentityProfileSameAccountNative {
		if p.PrivilegeSeparation.RequireRootLauncher || p.PrivilegeSeparation.ChownCorridorAndGateway {
			return errors.New("same_account_native identity profile cannot enable root privilege separation")
		}
		if p.Trust.RequireRootOwnership || p.Trust.CheckRootGID {
			return errors.New("same_account_native identity profile cannot require root ownership")
		}
		if p.ServiceScope == ServiceScopeSystem {
			return errors.New("same_account_native identity profile cannot claim system service scope")
		}
	}

	// User-scope (e.g. LaunchAgent / systemd --user) evidence must never be
	// extrapolated to root/system daemon privilege requirements.
	if p.ServiceScope == ServiceScopeUser {
		if p.PrivilegeSeparation.RequireRootLauncher || p.Trust.RequireRootOwnership {
			return errors.New("user service scope cannot require root ownership or root launcher privilege")
		}
	}

	if p.Trust.RequireRootOwnership && p.Trust.EnforcePOSIXOwnership && p.Trust.ExpectedOwnerUID != posixRootUID {
		return fmt.Errorf("trust policy requires root ownership but expected owner UID is %d", p.Trust.ExpectedOwnerUID)
	}
	return nil
}

// CheckExecutionPrivilege verifies that the current platform and effective UID
// satisfy the policy's privilege-separation and platform constraints.
func (p LauncherRuntimePolicy) CheckExecutionPrivilege(goos string, effectiveUID int, allowNonLinux bool) error {
	if p.Mode == LauncherModeDocker && goos != "linux" && !allowNonLinux {
		if goos == "windows" {
			return errors.New("docker mode is only supported on linux")
		}
		return errors.New("cpamp-launcher is only supported on linux")
	}
	if p.Mode == LauncherModeNative && goos != "linux" && goos != "darwin" && goos != "windows" && !allowNonLinux {
		return errors.New("cpamp-launcher is only supported on linux")
	}
	if p.PrivilegeSeparation.RequireRootLauncher && effectiveUID != posixRootUID {
		return fmt.Errorf("cpamp-launcher must run as root (euid 0, got %d)", effectiveUID)
	}
	return nil
}

// ShouldEmitCPACredentials reports whether runtime-supervisor should receive
// explicit CPAMP_RUNTIME_CPA_UID and CPAMP_RUNTIME_CPA_GID variables.
func (p LauncherRuntimePolicy) ShouldEmitCPACredentials() bool {
	return p.PrivilegeSeparation.ResolveDedicatedCPAIdentity
}

// ShouldChownSlotDirectories reports whether slot directories should be chowned
// to root:root when running as root.
func (p LauncherRuntimePolicy) ShouldChownSlotDirectories(effectiveUID int) bool {
	return p.Trust.EnforcePOSIXOwnership && p.Trust.RequireRootOwnership && effectiveUID == posixRootUID
}

// ShouldChownSecretTokens reports whether secret token files should be chowned
// to root:root when running as root.
func (p LauncherRuntimePolicy) ShouldChownSecretTokens(effectiveUID int) bool {
	return p.Trust.EnforcePOSIXOwnership && p.Trust.RequireRootOwnership && effectiveUID == posixRootUID
}

// ShouldEnablePrivilegeSeparation reports whether root corridor 0710 setup,
// top-level DataDir root tightening, and gateway tree chown should execute.
func (p LauncherRuntimePolicy) ShouldEnablePrivilegeSeparation(effectiveUID, cpaUID, cpaGID int) bool {
	return p.PrivilegeSeparation.ChownCorridorAndGateway && effectiveUID == posixRootUID && cpaUID > 0 && cpaGID > 0
}
