package nativeservice

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/updatecheck"
)

// SlotCapabilitySnapshot describes whether slot self-update is genuinely wired
// and supported at runtime rather than inferred from OS/build metadata.
type SlotCapabilitySnapshot struct {
	Supported bool
	Reason    string
}

// CPACapabilitySnapshot describes live managed-CPA update capability and mode.
type CPACapabilitySnapshot struct {
	RuntimeMode string
	Supported   bool
	Reason      string
}

// Options allows injecting platform/environment probes for deterministic tests.
type Options struct {
	GOOS             string
	GOARCH           string
	Getenv           func(string) string
	Executable       func() (string, error)
	EffectiveUID     func() int
	TrustedSystemDir func() string
	DetectDeployment func() string
	SlotCapability   func(ctx context.Context) SlotCapabilitySnapshot
	CPACapability    func(ctx context.Context) CPACapabilitySnapshot
	Runner           CommandRunner
	FS               FSReader
	Now              func() time.Time
}

// Service performs strictly read-only native background service status,
// autostart policy, scope, and JNL-09 capability discovery.
type Service struct {
	goos             string
	goarch           string
	getenv           func(string) string
	executable       func() (string, error)
	effectiveUID     func() int
	trustedSystemDir func() string
	detectDeployment func() string
	slotCapability   func(ctx context.Context) SlotCapabilitySnapshot
	cpaCapability    func(ctx context.Context) CPACapabilitySnapshot
	runner           CommandRunner
	fs               FSReader
	now              func() time.Time
	sem              chan struct{}
	capSem           chan struct{}
}

// New constructs a read-only native service discovery service.
func New(opts Options) *Service {
	goos := strings.TrimSpace(opts.GOOS)
	if goos == "" {
		goos = runtime.GOOS
	}
	goarch := strings.TrimSpace(opts.GOARCH)
	if goarch == "" {
		goarch = runtime.GOARCH
	}
	getenv := opts.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	executable := opts.Executable
	if executable == nil {
		executable = os.Executable
	}
	effectiveUID := opts.EffectiveUID
	if effectiveUID == nil {
		effectiveUID = currentEffectiveUID
	}
	trustedSystemDir := opts.TrustedSystemDir
	if trustedSystemDir == nil {
		trustedSystemDir = defaultTrustedWindowsSystemDir
	}
	detectDeployment := opts.DetectDeployment
	if detectDeployment == nil {
		detectDeployment = updatecheck.DetectDeploymentVariant
	}
	fsReader := opts.FS
	if fsReader == nil {
		fsReader = osFSReader{}
	}
	runner := opts.Runner
	if runner == nil {
		pinnedXDG := ""
		if goos == "linux" {
			pinnedXDG = pinnedLocalXDGRuntimeDir(fsReader, effectiveUID())
		}
		runner = osCommandRunner{pinnedXDGRuntimeDir: pinnedXDG}
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}

	return &Service{
		goos:             goos,
		goarch:           goarch,
		getenv:           getenv,
		executable:       executable,
		effectiveUID:     effectiveUID,
		trustedSystemDir: trustedSystemDir,
		detectDeployment: detectDeployment,
		slotCapability:   opts.SlotCapability,
		cpaCapability:    opts.CPACapability,
		runner:           runner,
		fs:               fsReader,
		now:              now,
		sem:              make(chan struct{}, maxConcurrentProbes),
		capSem:           make(chan struct{}, maxConcurrentProbes*2),
	}
}

// Status observes the current instance's read-only OS service registration,
// persistent autostart policy, runtime state, scope, and JNL-09 capability
// matrix without performing any OS write or privilege escalation.
func (s *Service) Status(ctx context.Context) Status {
	if ctx == nil {
		ctx = context.Background()
	}
	probeCtx, cancel := context.WithTimeout(ctx, defaultEndpointTimeout)
	defer cancel()

	select {
	case s.sem <- struct{}{}:
		defer func() { <-s.sem }()
	case <-probeCtx.Done():
		return Status{
			SchemaVersion:      SchemaVersion,
			ObservedAt:         s.now().UTC(),
			AuthoritativeState: StateUnknown,
			RegistrationState:  RegistrationUnknown,
			AutostartPolicy:    PolicyUnknown,
			RuntimeState:       RuntimeUnknown,
			Scope:              ScopeUnknown,
			ServiceManager:     ManagerUnknown,
			DeploymentProfile:  ProfileUnknown,
			DeploymentVariant:  normalizeDeploymentVariant(s.detectDeployment()),
			RuntimeMode:        "unknown",
			HostPlatform:       s.goos + "/" + s.goarch,
			ReadOnly:           true,
			ProbeErrorCode:     "probe_timeout",
			OSDetails:          OSDetails{Notes: []string{"probe_timeout"}},
			Capabilities: CapabilityMatrix{
				SlotUpdate:        CapabilityDeclaration{Supported: false, Reason: "probe_timeout"},
				CPAUpdate:         CapabilityDeclaration{Supported: false, Reason: "probe_timeout"},
				ServiceStatusRead: CapabilityDeclaration{Supported: false, ReadOnly: true, Scope: ScopeUnknown, Reason: "probe_timeout"},
				AutostartWrite:    CapabilityDeclaration{Supported: false, ReadOnly: true, Scope: ScopeUnknown, Reason: "read_only_phase"},
				ServiceRegister:   CapabilityDeclaration{Supported: false, ReadOnly: true, Scope: ScopeUnknown, Reason: "not_implemented"},
				ServiceTakeover:   CapabilityDeclaration{Supported: false, ReadOnly: true, Scope: ScopeUnknown, Reason: "not_implemented"},
			},
		}
	}

	observedAt := s.now().UTC()
	hostPlatform := s.goos + "/" + s.goarch
	deploymentVariant := normalizeDeploymentVariant(s.detectDeployment())

	cpaSnap := s.observeCPACapabilityBounded(probeCtx)

	isDocker := deploymentVariant == updatecheck.DeploymentVariantDockerFull ||
		deploymentVariant == updatecheck.DeploymentVariantDockerSlim ||
		(deploymentVariant != updatecheck.DeploymentVariantNative && s.detectContainerSentinel())

	var status Status
	if isDocker {
		profile := ProfileDockerFull
		if deploymentVariant == updatecheck.DeploymentVariantDockerSlim {
			profile = ProfileDockerSlim
		}
		status = Status{
			AuthoritativeState: StateExternallyManaged,
			RegistrationState:  RegistrationExternallyManaged,
			AutostartPolicy:    PolicyExternal,
			RuntimeState:       RuntimeRunning,
			Scope:              ScopeNone,
			ServiceManager:     ManagerDocker,
			DeploymentProfile:  profile,
			ReadOnly:           true,
			OSDetails: OSDetails{
				Notes: []string{"container_managed_lifecycle"},
			},
			ManualGuidance: []string{"docker_manage_via_compose"},
		}
	} else {
		baseInstallRoot := s.resolveBaseInstallRoot()
		uid := s.effectiveUID()
		switch s.goos {
		case "linux":
			status = probeLinux(probeCtx, linuxProbeInput{
				ExplicitUnitName: strings.TrimSpace(s.getenv("CPAMP_SERVICE_NAME")),
				BaseInstallRoot:  baseInstallRoot,
				HomeDir:          strings.TrimSpace(s.getenv("HOME")),
				EffectiveUID:     uid,
			}, s.runner, s.fs)
		case "darwin":
			rawLabel := strings.TrimSpace(s.getenv("CPAMP_LAUNCHAGENT_LABEL"))
			if rawLabel == "" {
				rawLabel = strings.TrimSpace(s.getenv("CPAMP_LAUNCHD_LABEL"))
			}
			label, valid := validateLaunchdLabel(rawLabel)
			status = probeDarwin(probeCtx, darwinProbeInput{
				Label:           label,
				LabelValid:      valid,
				BaseInstallRoot: baseInstallRoot,
				HomeDir:         strings.TrimSpace(s.getenv("HOME")),
				LaunchAgentDir:  strings.TrimSpace(s.getenv("CPAMP_LAUNCHAGENT_DIR")),
				EffectiveUID:    uid,
			}, s.runner, s.fs)
		case "windows":
			rawSvc := strings.TrimSpace(s.getenv("CPAMP_WINDOWS_SERVICE_NAME"))
			if rawSvc == "" {
				rawSvc = strings.TrimSpace(s.getenv("CPAMP_SERVICE_NAME"))
			}
			svcName, valid := validateWindowsServiceName(rawSvc)
			status = probeWindows(probeCtx, windowsProbeInput{
				ServiceName:      svcName,
				NameValid:        valid,
				BaseInstallRoot:  baseInstallRoot,
				TrustedSystemDir: s.trustedSystemDir(),
			}, s.runner, s.fs)
		default:
			status = Status{
				AuthoritativeState: StateUnknown,
				RegistrationState:  RegistrationUnknown,
				AutostartPolicy:    PolicyUnknown,
				RuntimeState:       RuntimeUnknown,
				Scope:              ScopeUnknown,
				ServiceManager:     ManagerUnknown,
				ReadOnly:           true,
				ProbeErrorCode:     "unsupported_platform",
				OSDetails: OSDetails{
					Notes: []string{"unsupported_os_platform"},
				},
			}
		}

		status.DeploymentProfile = s.resolveNonDockerProfile(deploymentVariant, cpaSnap.RuntimeMode, uid)
		if cpaSnap.RuntimeMode == string(model.RuntimeModeExternal) {
			status.OSDetails.Notes = appendUnique(status.OSDetails.Notes, "external_cpa_not_managed")
		}
	}

	status.SchemaVersion = SchemaVersion
	status.ObservedAt = observedAt
	status.DeploymentVariant = deploymentVariant
	status.RuntimeMode = cpaSnap.RuntimeMode
	status.HostPlatform = hostPlatform
	status.ReadOnly = true
	status.Capabilities = s.buildCapabilityMatrix(probeCtx, status, isDocker, deploymentVariant, cpaSnap)
	return status
}

func (s *Service) buildCapabilityMatrix(
	ctx context.Context,
	status Status,
	isDocker bool,
	deploymentVariant string,
	cpaSnap CPACapabilitySnapshot,
) CapabilityMatrix {
	// 1. Slot update capability: single live observation-only authority.
	slotCap := s.observeSlotCapabilityBounded(ctx, isDocker)

	// 2. Managed CPA update capability: delegate directly to the single cpaupdate
	// authority without secondary variant overrides.
	cpaCap := CapabilityDeclaration{
		Supported: false,
		Reason:    "cpa_update_unconfigured",
	}
	if s.cpaCapability != nil {
		reason := strings.TrimSpace(cpaSnap.Reason)
		if reason == "" {
			if cpaSnap.Supported {
				reason = "available"
			} else {
				reason = "unavailable"
			}
		}
		cpaCap = CapabilityDeclaration{
			Supported: cpaSnap.Supported,
			Reason:    reason,
		}
	}

	// 3. Service status read capability: reflect explicit observation completeness.
	readReason := "available"
	readSupported := true
	switch {
	case isDocker:
		readReason = "externally_managed"
	case status.ProbeErrorCode == "unsupported_platform":
		readSupported = false
		readReason = "platform_not_supported"
	case status.ProbeErrorCode != "":
		readSupported = false
		readReason = status.ProbeErrorCode
	}
	statusReadCap := CapabilityDeclaration{
		Supported: readSupported,
		ReadOnly:  true,
		Scope:     status.Scope,
		Reason:    readReason,
	}

	// 4-6. Write capabilities are explicitly false/read-only in NL-03 (JNL-09).
	writeReason := "read_only_phase"
	registerReason := "not_implemented"
	takeoverReason := "not_implemented"
	if isDocker {
		writeReason = "docker_managed"
		registerReason = "docker_managed"
		takeoverReason = "docker_managed"
	} else if deploymentVariant != updatecheck.DeploymentVariantNative && status.ServiceManager == ManagerUnknown {
		writeReason = "not_native_deployment"
		registerReason = "not_native_deployment"
		takeoverReason = "not_native_deployment"
	}

	return CapabilityMatrix{
		SlotUpdate:        slotCap,
		CPAUpdate:         cpaCap,
		ServiceStatusRead: statusReadCap,
		AutostartWrite: CapabilityDeclaration{
			Supported: false,
			ReadOnly:  true,
			Scope:     status.Scope,
			Reason:    writeReason,
		},
		ServiceRegister: CapabilityDeclaration{
			Supported: false,
			ReadOnly:  true,
			Scope:     status.Scope,
			Reason:    registerReason,
		},
		ServiceTakeover: CapabilityDeclaration{
			Supported: false,
			ReadOnly:  true,
			Scope:     status.Scope,
			Reason:    takeoverReason,
		},
	}
}

func (s *Service) resolveNonDockerProfile(deploymentVariant, runtimeMode string, uid int) DeploymentProfile {
	if deploymentVariant == updatecheck.DeploymentVariantNative {
		switch s.goos {
		case "linux":
			if uid == 0 {
				return ProfileNativeLinuxRoot
			}
			return ProfileNativeLinux
		case "darwin":
			return ProfileNativeDarwin
		case "windows":
			return ProfileNativeWindows
		}
	}
	if runtimeMode == string(model.RuntimeModeExternal) {
		return ProfileExternal
	}
	switch s.goos {
	case "linux":
		if uid == 0 {
			return ProfileNativeLinuxRoot
		}
		return ProfileNativeLinux
	case "darwin":
		return ProfileNativeDarwin
	case "windows":
		return ProfileNativeWindows
	default:
		return ProfileUnknown
	}
}

func (s *Service) detectContainerSentinel() bool {
	if s.fs == nil || s.goos != "linux" {
		return false
	}
	for _, marker := range []string{"/.dockerenv", "/run/.containerenv"} {
		if _, err := s.fs.Stat(marker); err == nil {
			return true
		}
	}
	return false
}

func (s *Service) resolveBaseInstallRoot() string {
	if root := normalizeInstallRoot(s.getenv(updatecheck.BaseInstallRootEnv)); root != "" {
		return root
	}
	if root := normalizeInstallRoot(s.getenv("CPAMP_HOME")); root != "" {
		return root
	}
	if s.executable != nil {
		if exe, err := s.executable(); err == nil && strings.TrimSpace(exe) != "" {
			dir := filepath.Dir(filepath.Clean(exe))
			if strings.EqualFold(filepath.Base(dir), "bin") {
				parent := filepath.Dir(dir)
				if root := normalizeInstallRoot(parent); root != "" {
					return root
				}
			}
		}
	}
	return ""
}

func normalizeDeploymentVariant(raw string) string {
	switch strings.TrimSpace(raw) {
	case updatecheck.DeploymentVariantDockerFull:
		return updatecheck.DeploymentVariantDockerFull
	case updatecheck.DeploymentVariantDockerSlim:
		return updatecheck.DeploymentVariantDockerSlim
	case updatecheck.DeploymentVariantNative:
		return updatecheck.DeploymentVariantNative
	default:
		return updatecheck.DeploymentVariantUnknown
	}
}

// observeCPACapabilityBounded enforces a strict 2s ceiling independently of
// any synchronous filesystem/network stall inside the callback, while capping
// outstanding background goroutines via capSem.
func (s *Service) observeCPACapabilityBounded(parent context.Context) CPACapabilitySnapshot {
	if s.cpaCapability == nil {
		return CPACapabilitySnapshot{RuntimeMode: "unknown", Reason: "cpa_update_unconfigured"}
	}
	cpaCtx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()

	select {
	case s.capSem <- struct{}{}:
	case <-cpaCtx.Done():
		return CPACapabilitySnapshot{RuntimeMode: "unknown", Supported: false, Reason: "runtime_unavailable"}
	}

	ch := make(chan CPACapabilitySnapshot, 1)
	go func() {
		defer func() { <-s.capSem }()
		ch <- s.cpaCapability(cpaCtx)
	}()

	select {
	case snap := <-ch:
		if strings.TrimSpace(snap.RuntimeMode) == "" {
			snap.RuntimeMode = "unknown"
		}
		return snap
	case <-cpaCtx.Done():
		return CPACapabilitySnapshot{RuntimeMode: "unknown", Supported: false, Reason: "runtime_unavailable"}
	}
}

// observeSlotCapabilityBounded enforces a strict 2s ceiling independently of
// any synchronous stall inside the slot capability callback, with bounded work.
func (s *Service) observeSlotCapabilityBounded(parent context.Context, isDocker bool) CapabilityDeclaration {
	if s.slotCapability == nil {
		if isDocker {
			return CapabilityDeclaration{Supported: false, Reason: "docker_managed"}
		}
		return CapabilityDeclaration{Supported: false, Reason: "slot_update_unconfigured"}
	}
	slotCtx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()

	select {
	case s.capSem <- struct{}{}:
	case <-slotCtx.Done():
		return CapabilityDeclaration{Supported: false, Reason: "launcher_unavailable"}
	}

	ch := make(chan SlotCapabilitySnapshot, 1)
	go func() {
		defer func() { <-s.capSem }()
		ch <- s.slotCapability(slotCtx)
	}()

	select {
	case snap := <-ch:
		reason := strings.TrimSpace(snap.Reason)
		if reason == "" {
			if snap.Supported {
				reason = "available"
			} else {
				reason = "unavailable"
			}
		}
		return CapabilityDeclaration{Supported: snap.Supported, Reason: reason}
	case <-slotCtx.Done():
		return CapabilityDeclaration{Supported: false, Reason: "launcher_unavailable"}
	}
}
