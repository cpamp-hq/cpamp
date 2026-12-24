//go:build unix

package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSlotControlServerGatedBySlotCapabilityDimension(t *testing.T) {
	base := t.TempDir()
	store := NewSlotStoreWithOwner(
		filepath.Join(base, "cpamp"),
		filepath.Join(base, "cpamp", "slots"),
		filepath.Join(base, "cpamp", "slot-state.json"),
		1,
		os.Geteuid(),
		false,
	)

	disabledCap := SlotCapabilityPolicy{
		Arbitration:   true,
		ControlIPC:    false,
		UpgradeWorker: false,
	}
	srv, err := StartSlotControlServer(SlotControlConfig{
		ListenAddr:     "127.0.0.1:0",
		Mode:           LauncherModeNative,
		LauncherToken:  strings.Repeat("a", 32),
		Store:          store,
		SlotCapability: &disabledCap,
	})
	if err == nil {
		_ = srv.Shutdown(context.Background())
		t.Fatalf("expected StartSlotControlServer to fail when SlotCapability.ControlIPC=false even with non-nil Store")
	}
	if !strings.Contains(err.Error(), "disabled by slot capability policy") {
		t.Fatalf("unexpected error: %v", err)
	}

	enabledCap := SlotCapabilityPolicy{
		Arbitration:   false,
		ControlIPC:    true,
		UpgradeWorker: false,
	}
	srv, err = StartSlotControlServer(SlotControlConfig{
		ListenAddr:     "127.0.0.1:0",
		Mode:           LauncherModeNative,
		LauncherToken:  strings.Repeat("b", 32),
		Store:          store,
		SlotCapability: &enabledCap,
	})
	if err != nil {
		t.Fatalf("expected StartSlotControlServer to succeed when SlotCapability.ControlIPC=true: %v", err)
	}
	_ = srv.Shutdown(context.Background())
}

func TestPreparedRuntimeEnvRespectsIndependentPolicyDimensions(t *testing.T) {
	// 1. Linux root native with Slot disabled STILL emits CPA credentials when
	//    PrivilegeSeparation.ResolveDedicatedCPAIdentity is enabled, while
	//    omitting launcher slot control URL/token for Manager.
	slotOffPrivSepOn := LauncherRuntimePolicy{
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
	p := &PreparedRuntime{
		TokenFile:           "/tmp/runtime-token",
		LauncherTokenFile:   "/tmp/launcher-token",
		LauncherControlAddr: "127.0.0.1:9083",
		RuntimeAddr:         DefaultNativeRuntimeAddr,
		RuntimeIdentity:     DefaultRuntimeIdentity,
		RuntimeToken:        strings.Repeat("x", 32),
		JournalPath:         "/tmp/operations.sqlite",
		CPAExecutablePath:   "/tmp/cli-proxy-api",
		RuntimeCPAAddr:      DefaultNativeCPAAddr,
		RunningSlot:         "v2.0.0",
		CPAUID:              CPAUID,
		CPAGID:              CPAGID,
		Policy:              slotOffPrivSepOn,
	}

	supEnv := environSliceToMap(p.SupervisorEnv())
	if supEnv["CPAMP_RUNTIME_CPA_UID"] != "10001" || supEnv["CPAMP_RUNTIME_CPA_GID"] != "10001" {
		t.Fatalf("expected CPA UID/GID exported when privsep enabled and Slot disabled, got uid=%q gid=%q",
			supEnv["CPAMP_RUNTIME_CPA_UID"], supEnv["CPAMP_RUNTIME_CPA_GID"])
	}
	mgrEnv := environSliceToMap(BuildManagerChildEnvWithPublicAddr(
		p,
		DefaultNativeManagerAddr,
		DefaultNativeRuntimeAddr,
		DefaultNativeIngressControlAddr,
		DefaultNativeIngressPublicAddr,
		map[string]string{
			"CPAMP_LAUNCHER_CONTROL_URL": "http://127.0.0.1:9083",
			"CPAMP_LAUNCHER_TOKEN_FILE":  "/tmp/launcher-token",
		},
	))
	if _, ok := mgrEnv["CPAMP_LAUNCHER_CONTROL_URL"]; ok {
		t.Fatalf("expected CPAMP_LAUNCHER_CONTROL_URL omitted when Policy.Slot.ControlIPC=false")
	}
	if mgrEnv["CPAMP_RUNNING_SLOT"] != "" {
		t.Fatalf("expected CPAMP_RUNNING_SLOT empty when Policy.Slot.ControlIPC=false, got %q", mgrEnv["CPAMP_RUNNING_SLOT"])
	}

	// 2. Same-account profile with Slot ControlIPC enabled omits CPA UID/GID
	//    even if CPAUID/CPAGID were populated, while exposing Slot control IPC.
	slotOnSameAccount := LauncherRuntimePolicy{
		Mode: LauncherModeNative,
		Slot: SlotCapabilityPolicy{
			Arbitration: true,
			ControlIPC:  true,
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
	p.Policy = slotOnSameAccount
	p.SlotControlDisabled = false
	supEnvSame := environSliceToMap(p.SupervisorEnv())
	if _, ok := supEnvSame["CPAMP_RUNTIME_CPA_UID"]; ok {
		t.Fatalf("expected CPAMP_RUNTIME_CPA_UID omitted under same-account policy")
	}
	if _, ok := supEnvSame["CPAMP_RUNTIME_CPA_GID"]; ok {
		t.Fatalf("expected CPAMP_RUNTIME_CPA_GID omitted under same-account policy")
	}
	mgrEnvSame := environSliceToMap(BuildManagerChildEnvWithPublicAddr(
		p,
		DefaultNativeManagerAddr,
		DefaultNativeRuntimeAddr,
		DefaultNativeIngressControlAddr,
		DefaultNativeIngressPublicAddr,
		map[string]string{},
	))
	if mgrEnvSame["CPAMP_LAUNCHER_CONTROL_URL"] != "http://127.0.0.1:9083" {
		t.Fatalf("expected CPAMP_LAUNCHER_CONTROL_URL when Policy.Slot.ControlIPC=true, got %q", mgrEnvSame["CPAMP_LAUNCHER_CONTROL_URL"])
	}
	if mgrEnvSame["CPAMP_RUNNING_SLOT"] != "v2.0.0" {
		t.Fatalf("expected CPAMP_RUNNING_SLOT=v2.0.0, got %q", mgrEnvSame["CPAMP_RUNNING_SLOT"])
	}
}

func TestBuildManagerChildEnvPreservesTrialAuthWhenArbitrationOnAndControlIPCOff(t *testing.T) {
	policy := LauncherRuntimePolicy{
		Mode: LauncherModeNative,
		Slot: SlotCapabilityPolicy{
			Arbitration:   true,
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
	p := &PreparedRuntime{
		TokenFile:           "/tmp/runtime-token",
		LauncherTokenFile:   "/tmp/launcher-token",
		LauncherControlAddr: "127.0.0.1:9083",
		RuntimeAddr:         DefaultNativeRuntimeAddr,
		RuntimeIdentity:     DefaultRuntimeIdentity,
		RuntimeToken:        strings.Repeat("x", 32),
		JournalPath:         "/tmp/operations.sqlite",
		CPAExecutablePath:   "/tmp/cli-proxy-api",
		RuntimeCPAAddr:      DefaultNativeCPAAddr,
		RunningSlot:         "v2.1.0",
		TrialHold:           true,
		SlotControlDisabled: true,
		Policy:              policy,
	}
	mgrEnv := environSliceToMap(BuildManagerChildEnvWithPublicAddr(
		p,
		DefaultNativeManagerAddr,
		DefaultNativeRuntimeAddr,
		DefaultNativeIngressControlAddr,
		DefaultNativeIngressPublicAddr,
		map[string]string{
			"CPAMP_LAUNCHER_CONTROL_URL": "http://127.0.0.1:9083",
		},
	))
	if _, ok := mgrEnv["CPAMP_LAUNCHER_CONTROL_URL"]; ok {
		t.Fatalf("expected CPAMP_LAUNCHER_CONTROL_URL omitted when ControlIPC=false")
	}
	if mgrEnv["CPAMP_LAUNCHER_TOKEN_FILE"] != "/tmp/launcher-token" {
		t.Fatalf("expected CPAMP_LAUNCHER_TOKEN_FILE preserved for active TrialHold, got %q", mgrEnv["CPAMP_LAUNCHER_TOKEN_FILE"])
	}
	if mgrEnv["CPAMP_RUNNING_SLOT"] != "v2.1.0" {
		t.Fatalf("expected CPAMP_RUNNING_SLOT preserved for active TrialHold, got %q", mgrEnv["CPAMP_RUNNING_SLOT"])
	}
	if mgrEnv["CPAMP_TRIAL_HOLD"] != "1" {
		t.Fatalf("expected CPAMP_TRIAL_HOLD=1, got %q", mgrEnv["CPAMP_TRIAL_HOLD"])
	}
}
