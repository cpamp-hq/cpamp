package main

import (
	"strings"
	"testing"
)

func TestResolveLauncherRuntimePolicyDefaultsAcrossProfiles(t *testing.T) {
	t.Run("linux root native enables all five dimensions cleanly", func(t *testing.T) {
		p, err := ResolveLauncherRuntimePolicy(LauncherPolicyInput{
			GOOS:         "linux",
			Mode:         LauncherModeNative,
			EffectiveUID: 0,
			EnvMap:       map[string]string{"INVOCATION_ID": "abc123"},
		})
		if err != nil {
			t.Fatalf("ResolveLauncherRuntimePolicy: %v", err)
		}
		if p.Identity != IdentityProfileLinuxRootNative {
			t.Fatalf("Identity = %q, want %q", p.Identity, IdentityProfileLinuxRootNative)
		}
		if p.ServiceScope != ServiceScopeSystem {
			t.Fatalf("ServiceScope = %q, want %q", p.ServiceScope, ServiceScopeSystem)
		}
		if !p.Slot.Arbitration || !p.Slot.ControlIPC || !p.Slot.UpgradeWorker {
			t.Fatalf("Slot = %+v, want all enabled", p.Slot)
		}
		if !p.Trust.RequireRootOwnership || !p.Trust.CheckRootGID || p.Trust.ExpectedOwnerUID != 0 || !p.Trust.EnforcePOSIXOwnership {
			t.Fatalf("Trust = %+v, want root POSIX trust", p.Trust)
		}
		if !p.PrivilegeSeparation.RequireRootLauncher || !p.PrivilegeSeparation.ResolveDedicatedCPAIdentity || !p.PrivilegeSeparation.ChownCorridorAndGateway {
			t.Fatalf("PrivilegeSeparation = %+v, want full root privsep", p.PrivilegeSeparation)
		}
		if err := p.CheckExecutionPrivilege("linux", 0, false); err != nil {
			t.Fatalf("CheckExecutionPrivilege(root) = %v", err)
		}
		if err := p.CheckExecutionPrivilege("linux", 1000, false); err == nil {
			t.Fatalf("expected non-root linux native without allowNonRoot to fail privilege check")
		}
	})

	t.Run("darwin native uses same-account profile without root privilege separation", func(t *testing.T) {
		p, err := ResolveLauncherRuntimePolicy(LauncherPolicyInput{
			GOOS:         "darwin",
			Mode:         LauncherModeNative,
			EffectiveUID: 501,
			EnvMap:       map[string]string{"XPC_SERVICE_NAME": "com.cpamp.agent"},
		})
		if err != nil {
			t.Fatalf("ResolveLauncherRuntimePolicy: %v", err)
		}
		if p.Identity != IdentityProfileSameAccountNative {
			t.Fatalf("Identity = %q, want %q", p.Identity, IdentityProfileSameAccountNative)
		}
		if p.ServiceScope != ServiceScopeUser {
			t.Fatalf("ServiceScope = %q, want %q", p.ServiceScope, ServiceScopeUser)
		}
		if p.Slot.Arbitration || p.Slot.ControlIPC || p.Slot.UpgradeWorker {
			t.Fatalf("Slot = %+v, want all disabled", p.Slot)
		}
		if p.Trust.RequireRootOwnership || p.Trust.CheckRootGID || p.Trust.ExpectedOwnerUID != 501 || !p.Trust.EnforcePOSIXOwnership {
			t.Fatalf("Trust = %+v, want same-account UID 501 POSIX trust", p.Trust)
		}
		if p.PrivilegeSeparation.RequireRootLauncher || p.PrivilegeSeparation.ResolveDedicatedCPAIdentity || p.PrivilegeSeparation.ChownCorridorAndGateway {
			t.Fatalf("PrivilegeSeparation = %+v, want all disabled", p.PrivilegeSeparation)
		}
		if err := p.CheckExecutionPrivilege("darwin", 501, false); err != nil {
			t.Fatalf("CheckExecutionPrivilege(darwin user) = %v", err)
		}
	})

	t.Run("windows native uses same-account profile with non-POSIX trust", func(t *testing.T) {
		p, err := ResolveLauncherRuntimePolicy(LauncherPolicyInput{
			GOOS:         "windows",
			Mode:         LauncherModeNative,
			EffectiveUID: -1,
		})
		if err != nil {
			t.Fatalf("ResolveLauncherRuntimePolicy: %v", err)
		}
		if p.Identity != IdentityProfileSameAccountNative {
			t.Fatalf("Identity = %q, want %q", p.Identity, IdentityProfileSameAccountNative)
		}
		if p.ServiceScope != ServiceScopeNone {
			t.Fatalf("ServiceScope = %q, want %q", p.ServiceScope, ServiceScopeNone)
		}
		if p.Slot.AnyEnabled() || p.Trust.EnforcePOSIXOwnership || p.PrivilegeSeparation.RequireRootLauncher {
			t.Fatalf("unexpected windows native policy: %+v", p)
		}
		if err := p.CheckExecutionPrivilege("windows", -1, false); err != nil {
			t.Fatalf("CheckExecutionPrivilege(windows native) = %v", err)
		}
	})

	t.Run("docker embedded preserves root ownership and slot capability", func(t *testing.T) {
		p, err := ResolveLauncherRuntimePolicy(LauncherPolicyInput{
			GOOS:         "linux",
			Mode:         LauncherModeDocker,
			EffectiveUID: 0,
		})
		if err != nil {
			t.Fatalf("ResolveLauncherRuntimePolicy: %v", err)
		}
		if p.Identity != IdentityProfileDockerEmbedded || p.ServiceScope != ServiceScopeNone {
			t.Fatalf("unexpected docker identity/scope: %+v", p)
		}
		if !p.Slot.Arbitration || !p.Slot.ControlIPC || !p.Slot.UpgradeWorker {
			t.Fatalf("docker slot capabilities must stay enabled: %+v", p.Slot)
		}
		if !p.Trust.RequireRootOwnership || !p.Trust.CheckRootGID || p.Trust.ExpectedOwnerUID != 0 {
			t.Fatalf("docker trust policy must enforce root ownership: %+v", p.Trust)
		}
		if err := p.CheckExecutionPrivilege("darwin", 501, false); err == nil {
			t.Fatalf("docker mode on darwin must fail closed")
		}
		if err := p.CheckExecutionPrivilege("windows", -1, false); err == nil || !strings.Contains(err.Error(), "docker mode is only supported on linux") {
			t.Fatalf("docker mode on windows err = %v", err)
		}
	})
}

func TestLauncherRuntimePolicyIndependentDimensionsAndSafetyInvariants(t *testing.T) {
	t.Run("disabling slot capability preserves linux root identity, trust, service scope, and privilege separation", func(t *testing.T) {
		custom := LauncherRuntimePolicy{
			Mode: LauncherModeNative,
			Slot: SlotCapabilityPolicy{
				Arbitration:   false,
				ControlIPC:    false,
				UpgradeWorker: false,
			},
			Identity: IdentityProfileLinuxRootNative,
			Trust: TrustPolicy{
				RequireRootOwnership:  true,
				CheckRootGID:          true,
				ExpectedOwnerUID:      0,
				EnforcePOSIXOwnership: true,
			},
			ServiceScope: ServiceScopeSystem,
			PrivilegeSeparation: PrivilegeSeparationPolicy{
				RequireRootLauncher:         true,
				ResolveDedicatedCPAIdentity: true,
				ChownCorridorAndGateway:     true,
			},
		}
		resolved, err := ResolveLauncherRuntimePolicy(LauncherPolicyInput{
			GOOS:           "linux",
			Mode:           LauncherModeNative,
			EffectiveUID:   0,
			PolicyOverride: &custom,
		})
		if err != nil {
			t.Fatalf("expected slot-disabled linux root native policy to validate: %v", err)
		}
		if resolved.Slot.AnyEnabled() {
			t.Fatalf("expected slot capability disabled, got %+v", resolved.Slot)
		}
		if !resolved.ShouldEmitCPACredentials() {
			t.Fatalf("disabling Slot must NOT disable CPA credential resolution")
		}
		if !resolved.ShouldEnablePrivilegeSeparation(0, 10001, 10001) {
			t.Fatalf("disabling Slot must NOT disable privilege separation")
		}
		if !resolved.ShouldChownSlotDirectories(0) || !resolved.ShouldChownSecretTokens(0) {
			t.Fatalf("disabling Slot must NOT disable root ownership trust policy")
		}
		if resolved.ServiceScope != ServiceScopeSystem {
			t.Fatalf("ServiceScope = %q, want %q", resolved.ServiceScope, ServiceScopeSystem)
		}
	})

	t.Run("enabling slot capability on same-account native does not require root privilege separation", func(t *testing.T) {
		custom := LauncherRuntimePolicy{
			Mode: LauncherModeNative,
			Slot: SlotCapabilityPolicy{
				Arbitration:   true,
				ControlIPC:    true,
				UpgradeWorker: false,
			},
			Identity: IdentityProfileSameAccountNative,
			Trust: TrustPolicy{
				RequireRootOwnership:  false,
				CheckRootGID:          false,
				ExpectedOwnerUID:      501,
				EnforcePOSIXOwnership: true,
			},
			ServiceScope: ServiceScopeUser,
			PrivilegeSeparation: PrivilegeSeparationPolicy{
				RequireRootLauncher:         false,
				ResolveDedicatedCPAIdentity: false,
				ChownCorridorAndGateway:     false,
			},
		}
		resolved, err := ResolveLauncherRuntimePolicy(LauncherPolicyInput{
			GOOS:           "darwin",
			Mode:           LauncherModeNative,
			EffectiveUID:   501,
			PolicyOverride: &custom,
		})
		if err != nil {
			t.Fatalf("same-account profile with slot capability should validate cleanly: %v", err)
		}
		if !resolved.Slot.Arbitration || !resolved.Slot.ControlIPC {
			t.Fatalf("expected slot arbitration and control IPC enabled")
		}
		if resolved.ShouldEmitCPACredentials() || resolved.ShouldEnablePrivilegeSeparation(501, 10001, 10001) {
			t.Fatalf("same-account profile must not enable privilege separation")
		}
		if err := resolved.CheckExecutionPrivilege("darwin", 501, false); err != nil {
			t.Fatalf("same-account profile must not require root: %v", err)
		}
	})

	t.Run("rejects escalating same-account profile or extrapolating user scope to root daemon", func(t *testing.T) {
		invalidPolicies := []struct {
			name   string
			policy LauncherRuntimePolicy
		}{
			{
				name: "same-account requesting root launcher",
				policy: LauncherRuntimePolicy{
					Mode:                LauncherModeNative,
					Identity:            IdentityProfileSameAccountNative,
					ServiceScope:        ServiceScopeUser,
					Trust:               TrustPolicy{ExpectedOwnerUID: 501, EnforcePOSIXOwnership: true},
					PrivilegeSeparation: PrivilegeSeparationPolicy{RequireRootLauncher: true},
				},
			},
			{
				name: "same-account requesting root ownership",
				policy: LauncherRuntimePolicy{
					Mode:         LauncherModeNative,
					Identity:     IdentityProfileSameAccountNative,
					ServiceScope: ServiceScopeNone,
					Trust:        TrustPolicy{RequireRootOwnership: true, ExpectedOwnerUID: 0, EnforcePOSIXOwnership: true},
				},
			},
			{
				name: "same-account requesting corridor chown",
				policy: LauncherRuntimePolicy{
					Mode:                LauncherModeNative,
					Identity:            IdentityProfileSameAccountNative,
					ServiceScope:        ServiceScopeNone,
					Trust:               TrustPolicy{ExpectedOwnerUID: 501, EnforcePOSIXOwnership: true},
					PrivilegeSeparation: PrivilegeSeparationPolicy{ChownCorridorAndGateway: true},
				},
			},
			{
				name: "same-account claiming system daemon scope",
				policy: LauncherRuntimePolicy{
					Mode:         LauncherModeNative,
					Identity:     IdentityProfileSameAccountNative,
					ServiceScope: ServiceScopeSystem,
					Trust:        TrustPolicy{ExpectedOwnerUID: 501, EnforcePOSIXOwnership: true},
				},
			},
			{
				name: "user agent scope requiring root ownership",
				policy: LauncherRuntimePolicy{
					Mode:         LauncherModeNative,
					Identity:     IdentityProfileLinuxRootNative,
					ServiceScope: ServiceScopeUser,
					Trust:        TrustPolicy{RequireRootOwnership: true, ExpectedOwnerUID: 0, EnforcePOSIXOwnership: true},
				},
			},
		}
		for _, tc := range invalidPolicies {
			if err := tc.policy.Validate(); err == nil {
				t.Fatalf("case %q: expected Validate() to reject unsafe dimension combination", tc.name)
			}
		}
	})

	t.Run("rejects invalid CPAMP_SERVICE_SCOPE env", func(t *testing.T) {
		if _, err := ResolveLauncherRuntimePolicy(LauncherPolicyInput{
			GOOS:         "linux",
			Mode:         LauncherModeNative,
			EffectiveUID: 0,
			EnvMap:       map[string]string{"CPAMP_SERVICE_SCOPE": "root-daemon"},
		}); err == nil {
			t.Fatalf("expected invalid CPAMP_SERVICE_SCOPE to fail")
		}
	})
}
