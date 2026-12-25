package nativeservice

import "time"

// SchemaVersion is the wire contract version for the read-only native
// background service status and capability discovery payload.
const SchemaVersion = 1

// AuthoritativeState strictly distinguishes the eight NSL-A service states
// without flattening non-boolean OS semantics into a boolean.
type AuthoritativeState string

const (
	StateUnknown            AuthoritativeState = "unknown"
	StateUnregistered       AuthoritativeState = "unregistered"
	StateRegisteredDisabled AuthoritativeState = "registered-disabled"
	StateRegisteredEnabled  AuthoritativeState = "registered-enabled"
	StateTransitioning      AuthoritativeState = "transitioning"
	StateConflict           AuthoritativeState = "conflict"
	StateDegraded           AuthoritativeState = "degraded"
	StateExternallyManaged  AuthoritativeState = "externally-managed"
)

// RegistrationState separates OS service registration from runtime and policy.
type RegistrationState string

const (
	RegistrationRegistered        RegistrationState = "registered"
	RegistrationUnregistered      RegistrationState = "unregistered"
	RegistrationExternallyManaged RegistrationState = "externally-managed"
	RegistrationConflict          RegistrationState = "conflict"
	RegistrationUnknown           RegistrationState = "unknown"
)

// AutostartPolicy preserves non-boolean persistent startup semantics across
// Linux systemd, macOS launchd, Windows SCM, and container deployments.
type AutostartPolicy string

const (
	PolicyEnabled      AutostartPolicy = "enabled"
	PolicyDisabled     AutostartPolicy = "disabled"
	PolicyStatic       AutostartPolicy = "static"
	PolicyMasked       AutostartPolicy = "masked"
	PolicyRuntimeOnly  AutostartPolicy = "runtime-only"
	PolicyIndirect     AutostartPolicy = "indirect"
	PolicyGenerated    AutostartPolicy = "generated"
	PolicyDelayed      AutostartPolicy = "delayed"
	PolicyDemand       AutostartPolicy = "demand"
	PolicyTrigger      AutostartPolicy = "trigger"
	PolicyExternal     AutostartPolicy = "external"
	PolicyUnregistered AutostartPolicy = "unregistered"
	PolicyConflict     AutostartPolicy = "conflict"
	PolicyUnknown      AutostartPolicy = "unknown"
)

// RuntimeState reflects the service manager's observed process runtime state.
type RuntimeState string

const (
	RuntimeRunning   RuntimeState = "running"
	RuntimeStopped   RuntimeState = "stopped"
	RuntimeStarting  RuntimeState = "starting"
	RuntimeStopping  RuntimeState = "stopping"
	RuntimeReloading RuntimeState = "reloading"
	RuntimeFailed    RuntimeState = "failed"
	RuntimeDegraded  RuntimeState = "degraded"
	RuntimeUnknown   RuntimeState = "unknown"
)

// ServiceScope separates boot-level system services from login-level user services.
type ServiceScope string

const (
	ScopeSystem  ServiceScope = "system"
	ScopeUser    ServiceScope = "user"
	ScopeNone    ServiceScope = "none"
	ScopeUnknown ServiceScope = "unknown"
)

// ServiceManager identifies the underlying service manager observed on the host.
type ServiceManager string

const (
	ManagerSystemd    ServiceManager = "systemd"
	ManagerLaunchd    ServiceManager = "launchd"
	ManagerWindowsSCM ServiceManager = "windows-scm"
	ManagerDocker     ServiceManager = "docker"
	ManagerNone       ServiceManager = "none"
	ManagerUnknown    ServiceManager = "unknown"
)

// DeploymentProfile captures the runtime/deployment profile explicitly.
type DeploymentProfile string

const (
	ProfileNativeLinuxRoot DeploymentProfile = "native-linux-root"
	ProfileNativeLinux     DeploymentProfile = "native-linux"
	ProfileNativeDarwin    DeploymentProfile = "native-darwin"
	ProfileNativeWindows   DeploymentProfile = "native-windows"
	ProfileDockerFull      DeploymentProfile = "docker-full"
	ProfileDockerSlim      DeploymentProfile = "docker-slim"
	ProfileExternal        DeploymentProfile = "external"
	ProfileUnknown         DeploymentProfile = "unknown"
)

// CapabilityDeclaration represents an independent JNL-09 capability claim with
// explicit scope and machine-readable reason rather than OS/build inference.
type CapabilityDeclaration struct {
	Supported bool         `json:"supported"`
	ReadOnly  bool         `json:"read_only,omitempty"`
	Scope     ServiceScope `json:"scope,omitempty"`
	Reason    string       `json:"reason"`
}

// CapabilityMatrix declares each native lifecycle and update capability
// independently per JNL-09 / JE-13.
type CapabilityMatrix struct {
	SlotUpdate        CapabilityDeclaration `json:"slot_update"`
	CPAUpdate         CapabilityDeclaration `json:"cpa_update"`
	ServiceStatusRead CapabilityDeclaration `json:"service_status_read"`
	AutostartWrite    CapabilityDeclaration `json:"autostart_write"`
	ServiceRegister   CapabilityDeclaration `json:"service_register"`
	ServiceTakeover   CapabilityDeclaration `json:"service_takeover"`
}

// OSDetails preserves sanitized, non-boolean OS-specific service facts without
// exposing secrets, credentials, or raw environment variables.
type OSDetails struct {
	Identifier          string   `json:"identifier,omitempty"`
	UnitFileState       string   `json:"unit_file_state,omitempty"`
	ActiveState         string   `json:"active_state,omitempty"`
	SubState            string   `json:"sub_state,omitempty"`
	LoadState           string   `json:"load_state,omitempty"`
	FragmentPath        string   `json:"fragment_path,omitempty"`
	DropInPaths         []string `json:"drop_in_paths,omitempty"`
	Aliases             []string `json:"aliases,omitempty"`
	AlsoUnits           []string `json:"also_units,omitempty"`
	Masked              bool     `json:"masked,omitempty"`
	Static              bool     `json:"static,omitempty"`
	RuntimeOnly         bool     `json:"runtime_only,omitempty"`
	Indirect            bool     `json:"indirect,omitempty"`
	Generated           bool     `json:"generated,omitempty"`
	LaunchdDomain       string   `json:"launchd_domain,omitempty"`
	PlistPath           string   `json:"plist_path,omitempty"`
	PlistPresent        *bool    `json:"plist_present,omitempty"`
	RunAtLoad           *bool    `json:"run_at_load,omitempty"`
	KeepAlive           string   `json:"keep_alive,omitempty"`
	LaunchdDisabled     *bool    `json:"launchd_disabled,omitempty"`
	LaunchdLoaded       *bool    `json:"launchd_loaded,omitempty"`
	WindowsStartType    string   `json:"windows_start_type,omitempty"`
	WindowsDelayedAuto  *bool    `json:"windows_delayed_auto,omitempty"`
	WindowsTriggers     bool     `json:"windows_triggers,omitempty"`
	WindowsState        string   `json:"windows_state,omitempty"`
	ConflictIdentifiers []string `json:"conflict_identifiers,omitempty"`
	Notes               []string `json:"notes,omitempty"`
}

// Status is the complete read-only service status, policy, scope, and JNL-09
// capability snapshot returned by GET /usage-service/background-service.
type Status struct {
	SchemaVersion      int                `json:"schema_version"`
	ObservedAt         time.Time          `json:"observed_at"`
	AuthoritativeState AuthoritativeState `json:"authoritative_state"`
	RegistrationState  RegistrationState  `json:"registration_state"`
	AutostartPolicy    AutostartPolicy    `json:"autostart_policy"`
	RuntimeState       RuntimeState       `json:"runtime_state"`
	Scope              ServiceScope       `json:"scope"`
	ServiceManager     ServiceManager     `json:"service_manager"`
	DeploymentProfile  DeploymentProfile  `json:"deployment_profile"`
	DeploymentVariant  string             `json:"deployment_variant"`
	RuntimeMode        string             `json:"runtime_mode"`
	HostPlatform       string             `json:"host_platform"`
	ReadOnly           bool               `json:"read_only"`
	ServiceIdentifier  string             `json:"service_identifier,omitempty"`
	OSDetails          OSDetails          `json:"os_details"`
	Capabilities       CapabilityMatrix   `json:"capabilities"`
	ManualGuidance     []string           `json:"manual_guidance,omitempty"`
	ProbeErrorCode     string             `json:"probe_error_code,omitempty"`
}
