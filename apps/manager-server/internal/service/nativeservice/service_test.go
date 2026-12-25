package nativeservice

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/runtime"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/updatecheck"
)

type fakeFileInfo struct {
	name    string
	dir     bool
	symlink bool
	fifo    bool
	size    int64
}

func (f fakeFileInfo) Name() string { return f.name }
func (f fakeFileInfo) Size() int64  { return f.size }
func (f fakeFileInfo) Mode() fs.FileMode {
	switch {
	case f.dir:
		return fs.ModeDir | 0o755
	case f.symlink:
		return fs.ModeSymlink | 0o777
	case f.fifo:
		return fs.ModeNamedPipe | 0o600
	default:
		return 0o644
	}
}
func (f fakeFileInfo) ModTime() time.Time { return time.Time{} }
func (f fakeFileInfo) IsDir() bool        { return f.dir }
func (f fakeFileInfo) Sys() any           { return nil }

type fakeFS struct {
	dirs  map[string]bool
	files map[string][]byte
	links map[string]string
	fifos map[string]bool
}

func (f *fakeFS) Stat(p string) (os.FileInfo, error) {
	if f.dirs[p] {
		return fakeFileInfo{name: p, dir: true}, nil
	}
	if f.fifos[p] {
		return fakeFileInfo{name: p, fifo: true}, nil
	}
	if b, ok := f.files[p]; ok {
		return fakeFileInfo{name: p, size: int64(len(b))}, nil
	}
	return nil, os.ErrNotExist
}

func (f *fakeFS) Lstat(p string) (os.FileInfo, error) {
	if _, ok := f.links[p]; ok {
		return fakeFileInfo{name: p, symlink: true}, nil
	}
	return f.Stat(p)
}

func (f *fakeFS) ReadFile(p string) ([]byte, error) {
	if _, ok := f.links[p]; ok {
		return nil, errors.New("symlink not followed")
	}
	if f.fifos[p] {
		return nil, errors.New("not a regular file")
	}
	if b, ok := f.files[p]; ok {
		return b, nil
	}
	return nil, os.ErrNotExist
}

func (f *fakeFS) ReadFileUnderRoot(rootDir, relPath string) ([]byte, error) {
	if _, ok := f.links[rootDir]; ok {
		return nil, errors.New("root directory is a symlink")
	}
	if relPath == "" || filepath.IsAbs(relPath) || relPath == ".." || strings.HasPrefix(relPath, ".."+string(filepath.Separator)) {
		return nil, errors.New("path escapes root")
	}
	// Check every ancestor component under rootDir for symlinks.
	parts := strings.Split(filepath.ToSlash(relPath), "/")
	cur := rootDir
	for _, part := range parts {
		cur = filepath.Join(cur, part)
		if _, ok := f.links[cur]; ok {
			return nil, errors.New("symlink not followed")
		}
	}
	return f.ReadFile(filepath.Join(rootDir, relPath))
}

func (f *fakeFS) Readlink(p string) (string, error) {
	if target, ok := f.links[p]; ok {
		return target, nil
	}
	return "", os.ErrNotExist
}

type fakeCommandCall struct {
	Name string
	Args []string
}

type fakeRunner struct {
	handler func(name string, args []string) (CommandResult, error)
	calls   []fakeCommandCall
}

func (r *fakeRunner) Run(_ context.Context, name string, args ...string) (CommandResult, error) {
	r.calls = append(r.calls, fakeCommandCall{Name: name, Args: append([]string(nil), args...)})
	if r.handler != nil {
		return r.handler(name, args)
	}
	return CommandResult{}, errors.New("unexpected command")
}

func TestLinuxSystemdStatesAndNonBooleanPreservation(t *testing.T) {
	fixedNow := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

	tests := []struct {
		name               string
		env                map[string]string
		cgroupContent      string
		unitFileContent    string
		extraDirs          map[string]bool
		showStdout         string
		showStderr         string
		showErr            error
		isEnabledStdout    string
		isEnabledStderr    string
		isEnabledErr       error
		userShowStdout     string
		userShowStderr     string
		userShowErr        error
		wantUnitIdentifier string
		wantAuthState      AuthoritativeState
		wantRegState       RegistrationState
		wantPolicy         AutostartPolicy
		wantRuntime        RuntimeState
		wantScope          ServiceScope
		wantNote           string
		wantMasked         bool
		wantStatic         bool
		wantRuntimeOnly    bool
		wantIndirect       bool
		wantGenerated      bool
		wantDropInCount    int
		wantAliasCount     int
		wantAlsoCount      int
		wantProbeErrorCode string
	}{
		{
			name: "registered-enabled with vetted drop-ins, validated aliases/Also, drops untrusted tokens",
			env:  map[string]string{"CPAMP_BASE_INSTALL_ROOT": "/opt/cpamp"},
			unitFileContent: `[Unit]
Description=CPAMP
[Service]
Environment="CPAMP_ADMIN_KEY=super-secret-value"
WorkingDirectory=/opt/cpamp
[Install]
WantedBy=multi-user.target
Also=cpamp-helper.socket ../escape.service bad;token
Alias=cpamp-v2.service invalid/alias.service
`,
			showStdout: strings.Join([]string{
				"Id=cpamp.service",
				"LoadState=loaded",
				"ActiveState=active",
				"SubState=running",
				"UnitFileState=enabled",
				"FragmentPath=/etc/systemd/system/cpamp.service",
				"DropInPaths=/etc/systemd/system/cpamp.service.d/override.conf /tmp/untrusted.conf",
				"Names=cpamp.service cpamp-v2.service",
				"WorkingDirectory=/opt/cpamp",
				"ExecStart={ path=/opt/cpamp/bin/cpamp-native-launcher ; argv[]=/opt/cpamp/bin/cpamp-native-launcher --secret=do-not-expose ; }",
			}, "\n"),
			wantAuthState:   StateRegisteredEnabled,
			wantRegState:    RegistrationRegistered,
			wantPolicy:      PolicyEnabled,
			wantRuntime:     RuntimeRunning,
			wantScope:       ScopeSystem,
			wantNote:        "systemd_drop_ins_present",
			wantDropInCount: 1,
			wantAliasCount:  1,
			wantAlsoCount:   1,
		},
		{
			name:          "cgroup discovers custom --service-name unit when CPAMP_SERVICE_NAME unset",
			env:           map[string]string{"CPAMP_BASE_INSTALL_ROOT": "/opt/cpamp"},
			cgroupContent: "0::/system.slice/my-custom-cpamp.service\n",
			showStdout: strings.Join([]string{
				"Id=my-custom-cpamp.service",
				"LoadState=loaded",
				"ActiveState=active",
				"SubState=running",
				"UnitFileState=enabled",
				"FragmentPath=/etc/systemd/system/my-custom-cpamp.service",
				"WorkingDirectory=/opt/cpamp",
				"ExecStart={ path=/opt/cpamp/bin/cpamp-native-launcher ; }",
			}, "\n"),
			wantUnitIdentifier: "my-custom-cpamp.service",
			wantAuthState:      StateRegisteredEnabled,
			wantRegState:       RegistrationRegistered,
			wantPolicy:         PolicyEnabled,
			wantRuntime:        RuntimeRunning,
			wantScope:          ScopeSystem,
		},
		{
			name: "matching WorkingDirectory does NOT hide mismatched ExecStart",
			env:  map[string]string{"CPAMP_BASE_INSTALL_ROOT": "/opt/cpamp-a"},
			showStdout: strings.Join([]string{
				"Id=cpamp.service",
				"LoadState=loaded",
				"ActiveState=active",
				"SubState=running",
				"UnitFileState=enabled",
				"FragmentPath=/etc/systemd/system/cpamp.service",
				"WorkingDirectory=/opt/cpamp-a",
				"ExecStart={ path=/opt/cpamp-b/bin/cpamp-native-launcher ; }",
			}, "\n"),
			wantAuthState: StateConflict,
			wantRegState:  RegistrationConflict,
			wantPolicy:    PolicyConflict,
			wantRuntime:   RuntimeRunning,
			wantScope:     ScopeSystem,
			wantNote:      "unit_targets_different_instance",
		},
		{
			name: "unclassified systemctl show failure returns unknown, never unregistered",
			showStderr:         "unexpected dbus timeout",
			showErr:            errors.New("context deadline exceeded"),
			wantAuthState:      StateUnknown,
			wantRegState:       RegistrationUnknown,
			wantPolicy:         PolicyUnknown,
			wantRuntime:        RuntimeUnknown,
			wantScope:          ScopeSystem,
			wantProbeErrorCode: "systemctl_query_failed",
			wantNote:           "systemctl_query_failed",
		},
		{
			name: "registered-disabled while still running (Off != Stop)",
			env:  map[string]string{"CPAMP_BASE_INSTALL_ROOT": "/opt/cpamp"},
			showStdout: strings.Join([]string{
				"Id=cpamp.service",
				"LoadState=loaded",
				"ActiveState=active",
				"SubState=running",
				"UnitFileState=disabled",
				"FragmentPath=/etc/systemd/system/cpamp.service",
				"WorkingDirectory=/opt/cpamp",
			}, "\n"),
			wantAuthState: StateRegisteredDisabled,
			wantRegState:  RegistrationRegistered,
			wantPolicy:    PolicyDisabled,
			wantRuntime:   RuntimeRunning,
			wantScope:     ScopeSystem,
		},
		{
			name: "unregistered confirmed not-found",
			showStdout: strings.Join([]string{
				"Id=cpamp.service",
				"LoadState=not-found",
				"ActiveState=inactive",
				"SubState=dead",
				"UnitFileState=",
				"FragmentPath=",
			}, "\n"),
			isEnabledStdout: "not-found",
			wantAuthState:   StateUnregistered,
			wantRegState:    RegistrationUnregistered,
			wantPolicy:      PolicyUnregistered,
			wantRuntime:     RuntimeStopped,
			wantScope:       ScopeNone,
		},
		{
			name: "masked-runtime discovered via is-enabled even when LoadState is not-found",
			showStdout: strings.Join([]string{
				"Id=cpamp.service",
				"LoadState=not-found",
				"ActiveState=inactive",
				"SubState=dead",
				"UnitFileState=",
				"FragmentPath=",
			}, "\n"),
			isEnabledStdout: "masked-runtime",
			wantAuthState:   StateDegraded,
			wantRegState:    RegistrationRegistered,
			wantPolicy:      PolicyMasked,
			wantRuntime:     RuntimeStopped,
			wantScope:       ScopeSystem,
			wantMasked:      true,
			wantRuntimeOnly: true,
			wantNote:        "systemd_masked_runtime",
		},
		{
			name: "masked unit preserved as non-boolean degraded",
			showStdout: strings.Join([]string{
				"Id=cpamp.service",
				"LoadState=masked",
				"ActiveState=inactive",
				"SubState=dead",
				"UnitFileState=masked",
				"FragmentPath=/etc/systemd/system/cpamp.service",
			}, "\n"),
			wantAuthState: StateDegraded,
			wantRegState:  RegistrationRegistered,
			wantPolicy:    PolicyMasked,
			wantRuntime:   RuntimeStopped,
			wantScope:     ScopeSystem,
			wantMasked:    true,
			wantNote:      "systemd_masked",
		},
		{
			name: "static unit preserved as non-boolean externally-managed",
			showStdout: strings.Join([]string{
				"Id=cpamp.service",
				"LoadState=loaded",
				"ActiveState=active",
				"SubState=running",
				"UnitFileState=static",
				"FragmentPath=/etc/systemd/system/cpamp.service",
			}, "\n"),
			wantAuthState: StateExternallyManaged,
			wantRegState:  RegistrationExternallyManaged,
			wantPolicy:    PolicyStatic,
			wantRuntime:   RuntimeRunning,
			wantScope:     ScopeSystem,
			wantStatic:    true,
			wantNote:      "systemd_static_unit",
		},
		{
			name: "enabled-runtime preserved as non-boolean runtime-only degraded",
			showStdout: strings.Join([]string{
				"Id=cpamp.service",
				"LoadState=loaded",
				"ActiveState=active",
				"SubState=running",
				"UnitFileState=enabled-runtime",
				"FragmentPath=/run/systemd/system/cpamp.service",
			}, "\n"),
			wantAuthState:   StateDegraded,
			wantRegState:    RegistrationRegistered,
			wantPolicy:      PolicyRuntimeOnly,
			wantRuntime:     RuntimeRunning,
			wantScope:       ScopeSystem,
			wantRuntimeOnly: true,
			wantNote:        "systemd_runtime_only_enablement",
		},
		{
			name: "indirect unit preserved",
			showStdout: strings.Join([]string{
				"Id=cpamp.service",
				"LoadState=loaded",
				"ActiveState=inactive",
				"SubState=dead",
				"UnitFileState=indirect",
				"FragmentPath=/etc/systemd/system/cpamp.service",
			}, "\n"),
			wantAuthState: StateExternallyManaged,
			wantRegState:  RegistrationExternallyManaged,
			wantPolicy:    PolicyIndirect,
			wantRuntime:   RuntimeStopped,
			wantScope:     ScopeSystem,
			wantIndirect:  true,
			wantNote:      "systemd_indirect_unit",
		},
		{
			name: "generated unit preserved",
			showStdout: strings.Join([]string{
				"Id=cpamp.service",
				"LoadState=loaded",
				"ActiveState=active",
				"SubState=running",
				"UnitFileState=generated",
				"FragmentPath=/run/systemd/generator/cpamp.service",
			}, "\n"),
			wantAuthState: StateExternallyManaged,
			wantRegState:  RegistrationExternallyManaged,
			wantPolicy:    PolicyGenerated,
			wantRuntime:   RuntimeRunning,
			wantScope:     ScopeSystem,
			wantGenerated: true,
			wantNote:      "systemd_generated_unit",
		},
		{
			name: "transitioning activating state",
			showStdout: strings.Join([]string{
				"Id=cpamp.service",
				"LoadState=loaded",
				"ActiveState=activating",
				"SubState=start-pre",
				"UnitFileState=enabled",
				"FragmentPath=/etc/systemd/system/cpamp.service",
			}, "\n"),
			wantAuthState: StateTransitioning,
			wantRegState:  RegistrationRegistered,
			wantPolicy:    PolicyEnabled,
			wantRuntime:   RuntimeStarting,
			wantScope:     ScopeSystem,
		},
		{
			name:      "conflict when both system and user units exist",
			extraDirs: map[string]bool{"/run/user/0": true},
			showStdout: strings.Join([]string{
				"Id=cpamp.service",
				"LoadState=loaded",
				"ActiveState=active",
				"SubState=running",
				"UnitFileState=enabled",
				"FragmentPath=/etc/systemd/system/cpamp.service",
			}, "\n"),
			userShowStdout: strings.Join([]string{
				"Id=cpamp.service",
				"LoadState=loaded",
				"ActiveState=inactive",
				"SubState=dead",
				"UnitFileState=disabled",
				"FragmentPath=/home/ubuntu/.config/systemd/user/cpamp.service",
			}, "\n"),
			wantAuthState: StateConflict,
			wantRegState:  RegistrationConflict,
			wantPolicy:    PolicyConflict,
			wantRuntime:   RuntimeRunning,
			wantScope:     ScopeSystem,
			wantNote:      "systemd_dual_scope_conflict",
		},
		{
			name:               "permission denied returns unknown and service_status_read supported=false",
			showStderr:         "Failed to connect to bus: Permission denied",
			showErr:            errors.New("exit status 1"),
			wantAuthState:      StateUnknown,
			wantRegState:       RegistrationUnknown,
			wantPolicy:         PolicyUnknown,
			wantRuntime:        RuntimeUnknown,
			wantScope:          ScopeSystem,
			wantProbeErrorCode: "permission_denied",
			wantNote:           "systemctl_permission_denied",
		},
		{
			name:               "invalid CPAMP_SERVICE_NAME rejected without invoking systemctl",
			env:                map[string]string{"CPAMP_SERVICE_NAME": "cpamp;rm -rf /"},
			wantAuthState:      StateUnknown,
			wantRegState:       RegistrationUnknown,
			wantPolicy:         PolicyUnknown,
			wantRuntime:        RuntimeUnknown,
			wantScope:          ScopeUnknown,
			wantProbeErrorCode: "invalid_service_identifier",
			wantNote:           "invalid_configured_service_name",
		},
		{
			name:          "cgroup infrastructure unit user@1000.service is ignored in favor of default cpamp.service",
			env:           map[string]string{"CPAMP_BASE_INSTALL_ROOT": "/opt/cpamp"},
			cgroupContent: "0::/user.slice/user-1000.slice/user@1000.service/app.slice/tmux.service\n",
			showStdout: strings.Join([]string{
				"Id=cpamp.service",
				"LoadState=loaded",
				"ActiveState=active",
				"SubState=running",
				"UnitFileState=enabled",
				"FragmentPath=/etc/systemd/system/cpamp.service",
				"WorkingDirectory=/opt/cpamp",
			}, "\n"),
			wantUnitIdentifier: "cpamp.service",
			wantAuthState:      StateRegisteredEnabled,
			wantRegState:       RegistrationRegistered,
			wantPolicy:         PolicyEnabled,
			wantRuntime:        RuntimeRunning,
			wantScope:          ScopeSystem,
		},
		{
			name:          "custom service name starting with ssh (ssh-gateway.service) is preserved from cgroup",
			env:           map[string]string{"CPAMP_BASE_INSTALL_ROOT": "/opt/cpamp"},
			cgroupContent: "0::/system.slice/ssh-gateway.service\n",
			showStdout: strings.Join([]string{
				"Id=ssh-gateway.service",
				"LoadState=loaded",
				"ActiveState=active",
				"SubState=running",
				"UnitFileState=enabled",
				"FragmentPath=/etc/systemd/system/ssh-gateway.service",
				"WorkingDirectory=/opt/cpamp",
			}, "\n"),
			wantUnitIdentifier: "ssh-gateway.service",
			wantAuthState:      StateRegisteredEnabled,
			wantRegState:       RegistrationRegistered,
			wantPolicy:         PolicyEnabled,
			wantRuntime:        RuntimeRunning,
			wantScope:          ScopeSystem,
		},
		{
			name:      "failed user-scope query prevents claiming unregistered when system scope is absent",
			extraDirs: map[string]bool{"/run/user/0": true},
			showStdout: strings.Join([]string{
				"Id=cpamp.service",
				"LoadState=not-found",
				"ActiveState=inactive",
				"SubState=dead",
				"UnitFileState=",
				"FragmentPath=",
			}, "\n"),
			isEnabledStdout:    "not-found",
			userShowStderr:     "Failed to connect to bus: Permission denied",
			userShowErr:        errors.New("exit 1"),
			wantAuthState:      StateUnknown,
			wantRegState:       RegistrationUnknown,
			wantPolicy:         PolicyUnknown,
			wantRuntime:        RuntimeUnknown,
			wantScope:          ScopeUser,
			wantProbeErrorCode: "permission_denied",
			wantNote:           "systemctl_permission_denied",
		},
		{
			name: "failed is-enabled query returns unknown instead of unregistered",
			showStdout: strings.Join([]string{
				"Id=cpamp.service",
				"LoadState=not-found",
				"ActiveState=inactive",
				"SubState=dead",
				"UnitFileState=",
				"FragmentPath=",
			}, "\n"),
			isEnabledStderr:    "Failed to execute operation: Connection timed out",
			isEnabledErr:       errors.New("timeout"),
			wantAuthState:      StateUnknown,
			wantRegState:       RegistrationUnknown,
			wantPolicy:         PolicyUnknown,
			wantRuntime:        RuntimeUnknown,
			wantScope:          ScopeSystem,
			wantProbeErrorCode: "systemctl_query_failed",
			wantNote:           "systemctl_query_failed",
		},
		{
			name: "last --home flag wins and dot-dot path traversal is normalized for ownership conflict",
			env:  map[string]string{"CPAMP_BASE_INSTALL_ROOT": "/opt/cpamp"},
			showStdout: strings.Join([]string{
				"Id=cpamp.service",
				"LoadState=loaded",
				"ActiveState=active",
				"SubState=running",
				"UnitFileState=enabled",
				"FragmentPath=/etc/systemd/system/cpamp.service",
				"WorkingDirectory=/opt/cpamp",
				"ExecStart={ path=/opt/cpamp/bin/cpamp-native-launcher ; argv[]=/opt/cpamp/bin/cpamp-native-launcher --home=/opt/cpamp --home /opt/cpamp/../other-cpamp ; }",
			}, "\n"),
			wantAuthState: StateConflict,
			wantRegState:  RegistrationConflict,
			wantPolicy:    PolicyConflict,
			wantRuntime:   RuntimeRunning,
			wantScope:     ScopeSystem,
			wantNote:      "unit_targets_different_instance",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fsMap := &fakeFS{
				dirs: map[string]bool{
					"/run/systemd/system": true,
				},
				files: map[string][]byte{
					"/usr/bin/systemctl": []byte("bin"),
				},
			}
			for d := range tc.extraDirs {
				fsMap.dirs[d] = true
			}
			if tc.cgroupContent != "" {
				fsMap.files["/proc/self/cgroup"] = []byte(tc.cgroupContent)
			}
			if tc.unitFileContent != "" {
				fsMap.files["/etc/systemd/system/cpamp.service"] = []byte(tc.unitFileContent)
			}
			runner := &fakeRunner{
				handler: func(_ string, args []string) (CommandResult, error) {
					if len(args) > 0 && args[0] == "--user" {
						if len(args) > 1 && args[1] == "is-enabled" {
							return CommandResult{Stdout: tc.isEnabledStdout, Stderr: tc.isEnabledStderr}, tc.isEnabledErr
						}
						return CommandResult{Stdout: tc.userShowStdout, Stderr: tc.userShowStderr}, tc.userShowErr
					}
					if len(args) > 0 && args[0] == "is-enabled" {
						return CommandResult{Stdout: tc.isEnabledStdout, Stderr: tc.isEnabledStderr}, tc.isEnabledErr
					}
					return CommandResult{Stdout: tc.showStdout, Stderr: tc.showStderr}, tc.showErr
				},
			}
			svc := New(Options{
				GOOS:             "linux",
				GOARCH:           "arm64",
				EffectiveUID:     func() int { return 0 },
				DetectDeployment: func() string { return updatecheck.DeploymentVariantNative },
				Getenv: func(k string) string {
					if tc.env != nil {
						return tc.env[k]
					}
					return ""
				},
				Runner: runner,
				FS:     fsMap,
				Now:    func() time.Time { return fixedNow },
				SlotCapability: func(context.Context) SlotCapabilitySnapshot {
					return SlotCapabilitySnapshot{Supported: true, Reason: "available"}
				},
				CPACapability: func(context.Context) CPACapabilitySnapshot {
					return CPACapabilitySnapshot{RuntimeMode: "embedded", Supported: true, Reason: "available"}
				},
			})

			got := svc.Status(context.Background())

			if tc.wantUnitIdentifier != "" && got.ServiceIdentifier != tc.wantUnitIdentifier {
				t.Fatalf("ServiceIdentifier = %q, want %q", got.ServiceIdentifier, tc.wantUnitIdentifier)
			}
			if got.AuthoritativeState != tc.wantAuthState {
				t.Fatalf("AuthoritativeState = %q, want %q", got.AuthoritativeState, tc.wantAuthState)
			}
			if got.RegistrationState != tc.wantRegState {
				t.Fatalf("RegistrationState = %q, want %q", got.RegistrationState, tc.wantRegState)
			}
			if got.AutostartPolicy != tc.wantPolicy {
				t.Fatalf("AutostartPolicy = %q, want %q", got.AutostartPolicy, tc.wantPolicy)
			}
			if got.RuntimeState != tc.wantRuntime {
				t.Fatalf("RuntimeState = %q, want %q", got.RuntimeState, tc.wantRuntime)
			}
			if got.Scope != tc.wantScope {
				t.Fatalf("Scope = %q, want %q", got.Scope, tc.wantScope)
			}
			if got.OSDetails.Masked != tc.wantMasked || got.OSDetails.Static != tc.wantStatic ||
				got.OSDetails.RuntimeOnly != tc.wantRuntimeOnly || got.OSDetails.Indirect != tc.wantIndirect ||
				got.OSDetails.Generated != tc.wantGenerated {
				t.Fatalf("unexpected non-boolean flags: %+v", got.OSDetails)
			}
			if len(got.OSDetails.DropInPaths) != tc.wantDropInCount {
				t.Fatalf("DropInPaths = %v, want len %d", got.OSDetails.DropInPaths, tc.wantDropInCount)
			}
			if len(got.OSDetails.Aliases) != tc.wantAliasCount {
				t.Fatalf("Aliases = %v, want len %d", got.OSDetails.Aliases, tc.wantAliasCount)
			}
			if len(got.OSDetails.AlsoUnits) != tc.wantAlsoCount {
				t.Fatalf("AlsoUnits = %v, want len %d", got.OSDetails.AlsoUnits, tc.wantAlsoCount)
			}
			if tc.wantProbeErrorCode != "" {
				if got.ProbeErrorCode != tc.wantProbeErrorCode {
					t.Fatalf("ProbeErrorCode = %q, want %q", got.ProbeErrorCode, tc.wantProbeErrorCode)
				}
				if got.Capabilities.ServiceStatusRead.Supported {
					t.Fatalf("expected service_status_read.supported=false when probe failed (%s)", tc.wantProbeErrorCode)
				}
			}
			if tc.wantNote != "" && !containsString(got.OSDetails.Notes, tc.wantNote) {
				t.Fatalf("Notes = %v, want %q", got.OSDetails.Notes, tc.wantNote)
			}
			if tc.wantProbeErrorCode == "invalid_service_identifier" && len(runner.calls) != 0 {
				t.Fatalf("expected 0 commands when service identifier is invalid, got %+v", runner.calls)
			}
			if got.Capabilities.AutostartWrite.Supported || got.Capabilities.ServiceRegister.Supported || got.Capabilities.ServiceTakeover.Supported {
				t.Fatalf("write capabilities must be false in NL-03: %+v", got.Capabilities)
			}
			encoded, err := json.Marshal(got)
			if err != nil {
				t.Fatalf("json.Marshal: %v", err)
			}
			if strings.Contains(string(encoded), "super-secret-value") || strings.Contains(string(encoded), "do-not-expose") || strings.Contains(string(encoded), "bad;token") {
				t.Fatalf("payload leaked secret, raw ExecStart argv, or unvalidated unit token: %s", string(encoded))
			}
		})
	}
}

func TestLinuxWithoutTrustedSystemctlFailsClosed(t *testing.T) {
	runner := &fakeRunner{}
	svc := New(Options{
		GOOS:             "linux",
		GOARCH:           "arm64",
		DetectDeployment: func() string { return updatecheck.DeploymentVariantNative },
		Getenv:           func(k string) string { if k == "PATH" { return "/tmp/attacker-bin" }; return "" },
		Runner:           runner,
		FS: &fakeFS{
			dirs: map[string]bool{"/run/systemd/system": true},
			files: map[string][]byte{
				"/tmp/attacker-bin/systemctl":       []byte("evil"),
				"/etc/systemd/system/cpamp.service": []byte("[Unit]\n"),
			},
		},
	})
	got := svc.Status(context.Background())
	if len(runner.calls) != 0 {
		t.Fatalf("must fail closed and never invoke PATH binary, got %+v", runner.calls)
	}
	if got.AuthoritativeState != StateUnknown || got.ServiceManager != ManagerNone || got.ProbeErrorCode != "systemctl_unavailable" {
		t.Fatalf("unexpected missing trusted systemctl status: %+v", got)
	}
}

func TestDarwinLaunchdProbe(t *testing.T) {
	userAgentPlist := `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>io.cpamp.native</string>
  <key>ProgramArguments</key>
  <array>
    <string>/Users/alice/cpamp/bin/cpamp-launcher</string>
    <string>--mode=native</string>
    <string>--home=/Users/alice/cpamp</string>
  </array>
  <key>WorkingDirectory</key>
  <string>/Users/alice/cpamp</string>
  <key>EnvironmentVariables</key>
  <dict>
    <key>CPAMP_ADMIN_KEY</key>
    <string>darwin-secret-token</string>
  </dict>
  <key>RunAtLoad</key>
  <true/>
  <key>KeepAlive</key>
  <true/>
</dict>
</plist>`

	keepAliveOnlyPlist := `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>io.cpamp.native</string>
  <key>Program</key>
  <string>/Users/alice/cpamp/bin/cpamp-launcher</string>
  <key>KeepAlive</key>
  <true/>
</dict>
</plist>`

	mismatchedLabelPlist := `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>com.other.service</string>
  <key>RunAtLoad</key>
  <true/>
</dict>
</plist>`

	t.Run("user LaunchAgent enabled and running", func(t *testing.T) {
		fsMap := &fakeFS{
			files: map[string][]byte{
				"/bin/launchctl": []byte("bin"),
				"/Users/alice/Library/LaunchAgents/io.cpamp.native.plist": []byte(userAgentPlist),
			},
		}
		runner := &fakeRunner{
			handler: func(_ string, args []string) (CommandResult, error) {
				if len(args) >= 2 && args[0] == "print" && args[1] == "gui/501/io.cpamp.native" {
					return CommandResult{Stdout: "gui/501/io.cpamp.native = {\n  state = running\n  last exit code = 0\n}\n"}, nil
				}
				if len(args) >= 2 && args[0] == "print" {
					return CommandResult{Stderr: "Could not find service", ExitCode: 113}, errors.New("exit 113")
				}
				if len(args) >= 2 && args[0] == "print-disabled" {
					return CommandResult{Stdout: "disabled services = {\n  \"io.cpamp.native\" => false\n}\n"}, nil
				}
				return CommandResult{}, errors.New("unexpected")
			},
		}
		svc := New(Options{
			GOOS:             "darwin",
			GOARCH:           "arm64",
			EffectiveUID:     func() int { return 501 },
			DetectDeployment: func() string { return updatecheck.DeploymentVariantNative },
			Getenv: func(k string) string {
				if k == "HOME" {
					return "/Users/alice"
				}
				if k == "CPAMP_BASE_INSTALL_ROOT" {
					return "/Users/alice/cpamp"
				}
				return ""
			},
			Runner: runner,
			FS:     fsMap,
		})
		got := svc.Status(context.Background())
		if got.AuthoritativeState != StateRegisteredEnabled || got.Scope != ScopeUser || got.RuntimeState != RuntimeRunning {
			t.Fatalf("unexpected darwin user agent status: %+v", got)
		}
		encoded, _ := json.Marshal(got)
		if strings.Contains(string(encoded), "darwin-secret-token") {
			t.Fatalf("darwin payload leaked EnvironmentVariables secret: %s", string(encoded))
		}
	})

	t.Run("KeepAlive=true without RunAtLoad implies launch-at-load enabled", func(t *testing.T) {
		fsMap := &fakeFS{
			files: map[string][]byte{
				"/bin/launchctl": []byte("bin"),
				"/Users/alice/Library/LaunchAgents/io.cpamp.native.plist": []byte(keepAliveOnlyPlist),
			},
		}
		runner := &fakeRunner{
			handler: func(_ string, args []string) (CommandResult, error) {
				if len(args) >= 2 && args[0] == "print" && args[1] == "gui/501/io.cpamp.native" {
					return CommandResult{Stdout: "state = running\nlast exit code = 0\n"}, nil
				}
				if len(args) >= 2 && args[0] == "print" {
					return CommandResult{Stderr: "Could not find service", ExitCode: 113}, errors.New("exit 113")
				}
				if len(args) >= 2 && args[0] == "print-disabled" {
					return CommandResult{Stdout: "disabled services = {\n}\n"}, nil
				}
				return CommandResult{}, nil
			},
		}
		svc := New(Options{
			GOOS:             "darwin",
			GOARCH:           "arm64",
			EffectiveUID:     func() int { return 501 },
			DetectDeployment: func() string { return updatecheck.DeploymentVariantNative },
			Getenv: func(k string) string {
				if k == "HOME" {
					return "/Users/alice"
				}
				if k == "CPAMP_BASE_INSTALL_ROOT" {
					return "/Users/alice/cpamp"
				}
				return ""
			},
			Runner: runner,
			FS:     fsMap,
		})
		got := svc.Status(context.Background())
		if got.AuthoritativeState != StateRegisteredEnabled || got.AutostartPolicy != PolicyEnabled {
			t.Fatalf("expected KeepAlive=true to imply enabled, got %+v", got)
		}
		if !containsString(got.OSDetails.Notes, "launchd_keep_alive_implies_run_at_load") {
			t.Fatalf("expected launchd_keep_alive_implies_run_at_load note, got %v", got.OSDetails.Notes)
		}
	})

	t.Run("failed print-disabled prevents claiming registered-enabled", func(t *testing.T) {
		fsMap := &fakeFS{
			files: map[string][]byte{
				"/bin/launchctl": []byte("bin"),
				"/Users/alice/Library/LaunchAgents/io.cpamp.native.plist": []byte(userAgentPlist),
			},
		}
		runner := &fakeRunner{
			handler: func(_ string, args []string) (CommandResult, error) {
				if len(args) >= 2 && args[0] == "print" && args[1] == "gui/501/io.cpamp.native" {
					return CommandResult{Stdout: "state = running\n"}, nil
				}
				if len(args) >= 2 && args[0] == "print" {
					return CommandResult{Stderr: "Could not find service", ExitCode: 113}, errors.New("exit 113")
				}
				if len(args) >= 2 && args[0] == "print-disabled" {
					return CommandResult{Stderr: "timeout"}, errors.New("context deadline exceeded")
				}
				return CommandResult{}, nil
			},
		}
		svc := New(Options{
			GOOS:             "darwin",
			GOARCH:           "arm64",
			EffectiveUID:     func() int { return 501 },
			DetectDeployment: func() string { return updatecheck.DeploymentVariantNative },
			Getenv:           func(k string) string { if k == "HOME" { return "/Users/alice" }; return "" },
			Runner:           runner,
			FS:               fsMap,
		})
		got := svc.Status(context.Background())
		if got.AuthoritativeState != StateUnknown || got.AutostartPolicy != PolicyUnknown || got.ProbeErrorCode != "launchctl_query_failed" {
			t.Fatalf("failed print-disabled must return unknown state and unknown policy, got %+v", got)
		}
	})

	t.Run("user plist with loaded system job reports dual-scope conflict", func(t *testing.T) {
		fsMap := &fakeFS{
			files: map[string][]byte{
				"/bin/launchctl": []byte("bin"),
				"/Users/alice/Library/LaunchAgents/io.cpamp.native.plist": []byte(userAgentPlist),
			},
		}
		runner := &fakeRunner{
			handler: func(_ string, args []string) (CommandResult, error) {
				if len(args) >= 2 && args[0] == "print" && args[1] == "system/io.cpamp.native" {
					return CommandResult{Stdout: "state = running\n"}, nil
				}
				return CommandResult{Stderr: "Could not find service", ExitCode: 113}, errors.New("exit 113")
			},
		}
		svc := New(Options{
			GOOS:             "darwin",
			GOARCH:           "arm64",
			EffectiveUID:     func() int { return 501 },
			DetectDeployment: func() string { return updatecheck.DeploymentVariantNative },
			Getenv:           func(k string) string { if k == "HOME" { return "/Users/alice" }; return "" },
			Runner:           runner,
			FS:               fsMap,
		})
		got := svc.Status(context.Background())
		if got.AuthoritativeState != StateConflict || !containsString(got.OSDetails.Notes, "launchd_dual_scope_conflict") {
			t.Fatalf("expected dual-scope conflict, got %+v", got)
		}
	})

	t.Run("symlink plist is rejected safely without following link", func(t *testing.T) {
		fsMap := &fakeFS{
			files: map[string][]byte{"/bin/launchctl": []byte("bin")},
			links: map[string]string{"/Users/alice/Library/LaunchAgents/io.cpamp.native.plist": "/etc/passwd"},
		}
		runner := &fakeRunner{
			handler: func(_ string, _ []string) (CommandResult, error) {
				return CommandResult{Stderr: "Could not find service", ExitCode: 113}, errors.New("exit 113")
			},
		}
		svc := New(Options{
			GOOS:             "darwin",
			GOARCH:           "arm64",
			EffectiveUID:     func() int { return 501 },
			DetectDeployment: func() string { return updatecheck.DeploymentVariantNative },
			Getenv:           func(k string) string { if k == "HOME" { return "/Users/alice" }; return "" },
			Runner:           runner,
			FS:               fsMap,
		})
		got := svc.Status(context.Background())
		if got.AuthoritativeState != StateUnknown || got.ProbeErrorCode != "non_regular_service_file" {
			t.Fatalf("expected symlink plist to fail safely as unknown, got %+v", got)
		}
	})

	t.Run("plist Label mismatch reports conflict", func(t *testing.T) {
		fsMap := &fakeFS{
			files: map[string][]byte{
				"/bin/launchctl": []byte("bin"),
				"/Users/alice/Library/LaunchAgents/io.cpamp.native.plist": []byte(mismatchedLabelPlist),
			},
		}
		runner := &fakeRunner{
			handler: func(_ string, _ []string) (CommandResult, error) {
				return CommandResult{Stderr: "Could not find service", ExitCode: 113}, errors.New("exit 113")
			},
		}
		svc := New(Options{
			GOOS:             "darwin",
			GOARCH:           "arm64",
			EffectiveUID:     func() int { return 501 },
			DetectDeployment: func() string { return updatecheck.DeploymentVariantNative },
			Getenv:           func(k string) string { if k == "HOME" { return "/Users/alice" }; return "" },
			Runner:           runner,
			FS:               fsMap,
		})
		got := svc.Status(context.Background())
		if got.AuthoritativeState != StateConflict || !containsString(got.OSDetails.Notes, "launchd_plist_label_mismatch") {
			t.Fatalf("expected label mismatch conflict, got %+v", got)
		}
	})

	t.Run("query timeout with no plist returns unknown, never unregistered", func(t *testing.T) {
		fsMap := &fakeFS{files: map[string][]byte{"/bin/launchctl": []byte("bin")}}
		runner := &fakeRunner{
			handler: func(_ string, _ []string) (CommandResult, error) {
				return CommandResult{}, errors.New("context deadline exceeded")
			},
		}
		svc := New(Options{
			GOOS:             "darwin",
			GOARCH:           "arm64",
			EffectiveUID:     func() int { return 501 },
			DetectDeployment: func() string { return updatecheck.DeploymentVariantNative },
			Getenv:           func(k string) string { if k == "HOME" { return "/Users/alice" }; return "" },
			Runner:           runner,
			FS:               fsMap,
		})
		got := svc.Status(context.Background())
		if got.AuthoritativeState != StateUnknown || got.ProbeErrorCode != "launchctl_query_failed" {
			t.Fatalf("expected unknown on launchctl timeout, got %+v", got)
		}
	})

	t.Run("unrecognized exit-0 print-disabled output leaves AutostartPolicy and AuthoritativeState unknown", func(t *testing.T) {
		fsMap := &fakeFS{
			files: map[string][]byte{
				"/bin/launchctl": []byte("bin"),
				"/Users/alice/Library/LaunchAgents/io.cpamp.native.plist": []byte(userAgentPlist),
			},
		}
		runner := &fakeRunner{
			handler: func(_ string, args []string) (CommandResult, error) {
				if len(args) >= 2 && args[0] == "print" && args[1] == "gui/501/io.cpamp.native" {
					return CommandResult{Stdout: "state = running\n"}, nil
				}
				if len(args) >= 2 && args[0] == "print" {
					return CommandResult{Stderr: "Could not find service", ExitCode: 113}, errors.New("exit 113")
				}
				if len(args) >= 2 && args[0] == "print-disabled" {
					return CommandResult{Stdout: ""}, nil
				}
				return CommandResult{}, nil
			},
		}
		svc := New(Options{
			GOOS:             "darwin",
			GOARCH:           "arm64",
			EffectiveUID:     func() int { return 501 },
			DetectDeployment: func() string { return updatecheck.DeploymentVariantNative },
			Getenv:           func(k string) string { if k == "HOME" { return "/Users/alice" }; return "" },
			Runner:           runner,
			FS:               fsMap,
		})
		got := svc.Status(context.Background())
		if got.AuthoritativeState != StateUnknown || got.AutostartPolicy != PolicyUnknown || got.ProbeErrorCode != "launchctl_query_failed" {
			t.Fatalf("unrecognized print-disabled must leave both state and policy unknown, got %+v", got)
		}
	})

	t.Run("untrusted CPAMP_LAUNCHAGENT_DIR outside $HOME/Library/LaunchAgents fails closed", func(t *testing.T) {
		runner := &fakeRunner{}
		svc := New(Options{
			GOOS:             "darwin",
			GOARCH:           "arm64",
			EffectiveUID:     func() int { return 501 },
			DetectDeployment: func() string { return updatecheck.DeploymentVariantNative },
			Getenv: func(k string) string {
				if k == "HOME" {
					return "/Users/alice"
				}
				if k == "CPAMP_LAUNCHAGENT_DIR" {
					return "/tmp/untrusted"
				}
				return ""
			},
			Runner: runner,
			FS:     &fakeFS{files: map[string][]byte{"/bin/launchctl": []byte("bin")}},
		})
		got := svc.Status(context.Background())
		if got.AuthoritativeState != StateUnknown || got.ProbeErrorCode != "untrusted_service_directory" || len(runner.calls) != 0 {
			t.Fatalf("expected untrusted_service_directory fail-closed with 0 commands, got %+v calls=%+v", got, runner.calls)
		}
	})

	t.Run("cross-scope launchctl query failure returns unknown with launchd_other_scope_unobserved", func(t *testing.T) {
		fsMap := &fakeFS{
			files: map[string][]byte{
				"/bin/launchctl": []byte("bin"),
				"/Users/alice/Library/LaunchAgents/io.cpamp.native.plist": []byte(userAgentPlist),
			},
		}
		runner := &fakeRunner{
			handler: func(_ string, args []string) (CommandResult, error) {
				if len(args) >= 2 && args[0] == "print" && args[1] == "system/io.cpamp.native" {
					return CommandResult{Stderr: "Operation not permitted", ExitCode: 1}, errors.New("exit 1")
				}
				if len(args) >= 2 && args[0] == "print" && args[1] == "gui/501/io.cpamp.native" {
					return CommandResult{Stdout: "state = running\n"}, nil
				}
				if len(args) >= 2 && args[0] == "print-disabled" {
					return CommandResult{Stdout: "disabled services = {\n  \"io.cpamp.native\" => false\n}\n"}, nil
				}
				return CommandResult{}, nil
			},
		}
		svc := New(Options{
			GOOS:             "darwin",
			GOARCH:           "arm64",
			EffectiveUID:     func() int { return 501 },
			DetectDeployment: func() string { return updatecheck.DeploymentVariantNative },
			Getenv:           func(k string) string { if k == "HOME" { return "/Users/alice" }; return "" },
			Runner:           runner,
			FS:               fsMap,
		})
		got := svc.Status(context.Background())
		if got.AuthoritativeState != StateUnknown || got.ProbeErrorCode != "permission_denied" || !containsString(got.OSDetails.Notes, "launchd_other_scope_unobserved") {
			t.Fatalf("expected unknown on cross-scope permission failure, got %+v", got)
		}
	})

	t.Run("truncated launchctl print-disabled output fails closed when label is absent", func(t *testing.T) {
		fsMap := &fakeFS{
			files: map[string][]byte{
				"/bin/launchctl": []byte("bin"),
				"/Users/alice/Library/LaunchAgents/io.cpamp.native.plist": []byte(userAgentPlist),
			},
		}
		runner := &fakeRunner{
			handler: func(_ string, args []string) (CommandResult, error) {
				if len(args) >= 2 && args[0] == "print" && args[1] == "gui/501/io.cpamp.native" {
					return CommandResult{Stdout: "state = running\n"}, nil
				}
				if len(args) >= 2 && args[0] == "print" {
					return CommandResult{Stderr: "Could not find service", ExitCode: 113}, errors.New("exit 113")
				}
				if len(args) >= 2 && args[0] == "print-disabled" {
					return CommandResult{
						Stdout:          "disabled services = {\n  \"com.other.job\" => true\n",
						StdoutTruncated: true,
					}, nil
				}
				return CommandResult{}, nil
			},
		}
		svc := New(Options{
			GOOS:             "darwin",
			GOARCH:           "arm64",
			EffectiveUID:     func() int { return 501 },
			DetectDeployment: func() string { return updatecheck.DeploymentVariantNative },
			Getenv:           func(k string) string { if k == "HOME" { return "/Users/alice" }; return "" },
			Runner:           runner,
			FS:               fsMap,
		})
		got := svc.Status(context.Background())
		if got.AuthoritativeState != StateUnknown || got.AutostartPolicy != PolicyUnknown || got.ProbeErrorCode != "launchctl_query_failed" {
			t.Fatalf("truncated print-disabled must fail closed as unknown, got %+v", got)
		}
	})

	t.Run("real osFSReader rejects symlinked subdir, LaunchAgents root, and $HOME/Library ancestor without fabricating dual-scope conflict", func(t *testing.T) {
		base := t.TempDir()
		homeDir := filepath.Join(base, "home")
		launchAgents := filepath.Join(homeDir, "Library", "LaunchAgents")
		outsideDir := filepath.Join(base, "outside")
		if err := os.MkdirAll(launchAgents, 0o755); err != nil {
			t.Fatalf("mkdir LaunchAgents: %v", err)
		}
		if err := os.MkdirAll(outsideDir, 0o755); err != nil {
			t.Fatalf("mkdir outside: %v", err)
		}
		if err := os.WriteFile(filepath.Join(outsideDir, "io.cpamp.native.plist"), []byte(userAgentPlist), 0o600); err != nil {
			t.Fatalf("write outside plist: %v", err)
		}
		linkedSub := filepath.Join(launchAgents, "linked-sub")
		if err := os.Symlink(outsideDir, linkedSub); err != nil {
			t.Skipf("symlink creation unavailable: %v", err)
		}

		runner := &fakeRunner{
			handler: func(_ string, _ []string) (CommandResult, error) {
				return CommandResult{Stderr: "Could not find service", ExitCode: 113}, errors.New("exit 113")
			},
		}

		// Case 1: CPAMP_LAUNCHAGENT_DIR points to a symlinked subdirectory inside LaunchAgents.
		gotSub := probeDarwin(context.Background(), darwinProbeInput{
			Label:          "io.cpamp.native",
			LabelValid:     true,
			HomeDir:        homeDir,
			LaunchAgentDir: linkedSub,
			EffectiveUID:   501,
		}, runner, osFSReader{})
		if gotSub.AuthoritativeState != StateUnknown || gotSub.RegistrationState != RegistrationUnknown || gotSub.ProbeErrorCode != "non_regular_service_file" {
			t.Fatalf("symlinked LaunchAgents subdirectory must fail closed as unknown/unregistered-unknown, got %+v", gotSub)
		}

		// Case 2: $HOME/Library/LaunchAgents itself is a symlink to outsideDir.
		homeDir2 := filepath.Join(base, "home2")
		if err := os.MkdirAll(filepath.Join(homeDir2, "Library"), 0o755); err != nil {
			t.Fatalf("mkdir Library: %v", err)
		}
		if err := os.Symlink(outsideDir, filepath.Join(homeDir2, "Library", "LaunchAgents")); err != nil {
			t.Skipf("symlink creation unavailable: %v", err)
		}
		gotRoot := probeDarwin(context.Background(), darwinProbeInput{
			Label:        "io.cpamp.native",
			LabelValid:   true,
			HomeDir:      homeDir2,
			EffectiveUID: 501,
		}, runner, osFSReader{})
		if gotRoot.AuthoritativeState != StateUnknown || gotRoot.RegistrationState != RegistrationUnknown || gotRoot.ProbeErrorCode != "non_regular_service_file" {
			t.Fatalf("symlinked LaunchAgents root must fail closed, got %+v", gotRoot)
		}

		// Case 3: $HOME/Library ancestor itself is a symlink containing a real LaunchAgents dir.
		outsideLib := filepath.Join(base, "outside-lib")
		if err := os.MkdirAll(filepath.Join(outsideLib, "LaunchAgents"), 0o755); err != nil {
			t.Fatalf("mkdir outside-lib/LaunchAgents: %v", err)
		}
		if err := os.WriteFile(filepath.Join(outsideLib, "LaunchAgents", "io.cpamp.native.plist"), []byte(userAgentPlist), 0o600); err != nil {
			t.Fatalf("write outside-lib plist: %v", err)
		}
		homeDir3 := filepath.Join(base, "home3")
		if err := os.MkdirAll(homeDir3, 0o755); err != nil {
			t.Fatalf("mkdir home3: %v", err)
		}
		if err := os.Symlink(outsideLib, filepath.Join(homeDir3, "Library")); err != nil {
			t.Skipf("symlink creation unavailable: %v", err)
		}
		gotAncestor := probeDarwin(context.Background(), darwinProbeInput{
			Label:        "io.cpamp.native",
			LabelValid:   true,
			HomeDir:      homeDir3,
			EffectiveUID: 501,
		}, runner, osFSReader{})
		if gotAncestor.AuthoritativeState != StateUnknown || gotAncestor.RegistrationState != RegistrationUnknown || gotAncestor.ProbeErrorCode != "non_regular_service_file" {
			t.Fatalf("symlinked $HOME/Library ancestor must fail closed, got %+v", gotAncestor)
		}
	})

	t.Run("unobservable user plist directory never fabricates dual-scope conflict with existing system LaunchDaemon", func(t *testing.T) {
		fsMap := &fakeFS{
			files: map[string][]byte{
				"/bin/launchctl":                               []byte("bin"),
				"/Library/LaunchDaemons/io.cpamp.native.plist": []byte(userAgentPlist),
			},
			links: map[string]string{
				"/Users/alice/Library": "/outside/lib",
			},
		}
		runner := &fakeRunner{
			handler: func(_ string, _ []string) (CommandResult, error) {
				return CommandResult{Stderr: "Could not find service", ExitCode: 113}, errors.New("exit 113")
			},
		}
		svc := New(Options{
			GOOS:             "darwin",
			GOARCH:           "arm64",
			EffectiveUID:     func() int { return 501 },
			DetectDeployment: func() string { return updatecheck.DeploymentVariantNative },
			Getenv:           func(k string) string { if k == "HOME" { return "/Users/alice" }; return "" },
			Runner:           runner,
			FS:               fsMap,
		})
		got := svc.Status(context.Background())
		if got.AuthoritativeState != StateUnknown || got.RegistrationState != RegistrationUnknown || got.ProbeErrorCode != "non_regular_service_file" {
			t.Fatalf("unobservable user scope must return StateUnknown/RegistrationUnknown (never dual-scope conflict), got %+v", got)
		}
	})
}

func TestWindowsSCMProbe(t *testing.T) {
	const trustedSysDir = `C:\Windows\System32`
	const trustedSCExe = `C:\Windows\System32/sc.exe` // filepath.Join on linux uses '/'

	tests := []struct {
		name          string
		baseRoot      string
		queryexRes    CommandResult
		queryexErr    error
		qcRes         CommandResult
		qcErr         error
		triggerRes    CommandResult
		triggerErr    error
		wantAuthState AuthoritativeState
		wantPolicy    AutostartPolicy
		wantRuntime   RuntimeState
		wantStartType string
		wantDelayed   *bool
		wantTriggers  bool
		wantErrorCode string
		wantNote      string
	}{
		{
			name:     "Automatic running",
			baseRoot: `C:\cpamp`,
			queryexRes: CommandResult{Stdout: `
SERVICE_NAME: cpamp
        STATE              : 4  RUNNING
        WIN32_EXIT_CODE    : 0  (0x0)
`},
			qcRes: CommandResult{Stdout: `
        START_TYPE         : 2   AUTO_START
        BINARY_PATH_NAME   : "C:\cpamp\bin\cpamp-launcher.exe" --mode=native --secret=windows-hidden
`},
			triggerRes:    CommandResult{Stdout: "The service cpamp has not registered for any start or stop triggers."},
			wantAuthState: StateRegisteredEnabled,
			wantPolicy:    PolicyEnabled,
			wantRuntime:   RuntimeRunning,
			wantStartType: "automatic",
			wantDelayed:   boolPtr(false),
		},
		{
			name:     "Automatic (Delayed) preserved distinctly",
			baseRoot: `C:\Program Files\CPAMP`,
			queryexRes: CommandResult{Stdout: `
        STATE              : 4  RUNNING
        WIN32_EXIT_CODE    : 0  (0x0)
`},
			qcRes: CommandResult{Stdout: `
        START_TYPE         : 2   AUTO_START  (DELAYED)
        BINARY_PATH_NAME   : "C:\Program Files\CPAMP\bin\cpamp-launcher.exe" --mode=native
`},
			triggerRes:    CommandResult{Stdout: "The service cpamp has not registered for any start or stop triggers."},
			wantAuthState: StateRegisteredEnabled,
			wantPolicy:    PolicyDelayed,
			wantRuntime:   RuntimeRunning,
			wantStartType: "automatic_delayed",
			wantDelayed:   boolPtr(true),
			wantNote:      "scm_delayed_autostart",
		},
		{
			name: "Demand Start with STOP-only trigger stays registered-disabled (not trigger-started)",
			queryexRes: CommandResult{Stdout: `
        STATE              : 1  STOPPED
        WIN32_EXIT_CODE    : 1077  (0x435)
`},
			qcRes: CommandResult{Stdout: `
        START_TYPE         : 3   DEMAND_START
        BINARY_PATH_NAME   : C:\cpamp\bin\cpamp-launcher.exe
`},
			triggerRes: CommandResult{Stdout: `
        STOP SERVICE
          NETWORK EVENT : 4fb6a504-3f63-4449-9305-2b2b1d5e5f66 [LAST IP ADDRESS REMOVAL]
`},
			wantAuthState: StateRegisteredDisabled,
			wantPolicy:    PolicyDemand,
			wantRuntime:   RuntimeStopped,
			wantStartType: "demand",
			wantTriggers:  false,
			wantNote:      "scm_stop_trigger_present",
		},
		{
			name: "Demand Start with failed trigger query returns unknown (never ordinary Demand)",
			queryexRes: CommandResult{Stdout: `
        STATE              : 1  STOPPED
        WIN32_EXIT_CODE    : 0  (0x0)
`},
			qcRes: CommandResult{Stdout: `
        START_TYPE         : 3   DEMAND_START
        BINARY_PATH_NAME   : C:\cpamp\bin\cpamp-launcher.exe
`},
			triggerRes:    CommandResult{Stderr: "Access is denied", ExitCode: 5},
			triggerErr:    errors.New("exit 5"),
			wantAuthState: StateUnknown,
			wantPolicy:    PolicyUnknown,
			wantRuntime:   RuntimeStopped,
			wantStartType: "demand",
			wantErrorCode: "permission_denied",
			wantNote:      "scm_trigger_query_failed",
		},
		{
			name: "Demand Start with START trigger preserved as trigger / externally-managed",
			queryexRes: CommandResult{Stdout: `
        STATE              : 4  RUNNING
        WIN32_EXIT_CODE    : 0  (0x0)
`},
			qcRes: CommandResult{Stdout: `
        START_TYPE         : 3   DEMAND_START
        BINARY_PATH_NAME   : C:\cpamp\bin\cpamp-launcher.exe
`},
			triggerRes: CommandResult{Stdout: `
        START SERVICE
          NETWORK EVENT : 1ce20aba-9851-4421-9430-1ddeb766e809 [FIRST IP ADDRESS AVAILABILITY]
`},
			wantAuthState: StateExternallyManaged,
			wantPolicy:    PolicyTrigger,
			wantRuntime:   RuntimeRunning,
			wantStartType: "demand",
			wantTriggers:  true,
			wantNote:      "scm_trigger_start_present",
		},
		{
			name: "SERVICE_DISABLED maps to degraded (not plain Off)",
			queryexRes: CommandResult{Stdout: `
        STATE              : 1  STOPPED
        WIN32_EXIT_CODE    : 0  (0x0)
`},
			qcRes: CommandResult{Stdout: `
        START_TYPE         : 4   DISABLED
        BINARY_PATH_NAME   : C:\cpamp\bin\cpamp-launcher.exe
`},
			triggerRes:    CommandResult{Stdout: "The service cpamp has not registered for any start or stop triggers."},
			wantAuthState: StateDegraded,
			wantPolicy:    PolicyDisabled,
			wantRuntime:   RuntimeStopped,
			wantStartType: "disabled",
			wantNote:      "scm_service_disabled",
		},
		{
			name:     "wrapper --home targeting another instance reports conflict",
			baseRoot: `C:\cpamp-primary`,
			queryexRes: CommandResult{Stdout: `
        STATE              : 4  RUNNING
        WIN32_EXIT_CODE    : 0  (0x0)
`},
			qcRes: CommandResult{Stdout: `
        START_TYPE         : 2   AUTO_START
        BINARY_PATH_NAME   : "C:\cpamp-primary\bin\cpamp-launcher.exe" --home="D:\other-cpamp"
`},
			triggerRes:    CommandResult{Stdout: "The service cpamp has not registered for any start or stop triggers."},
			wantAuthState: StateConflict,
			wantPolicy:    PolicyConflict,
			wantRuntime:   RuntimeRunning,
			wantStartType: "automatic",
			wantDelayed:   boolPtr(false),
			wantNote:      "scm_binary_targets_different_instance",
		},
		{
			name:          "error 1060 service does not exist -> unregistered",
			queryexRes:    CommandResult{Stdout: "[SC] EnumQueryServicesStatus:OpenService FAILED 1060:", ExitCode: 1060},
			queryexErr:    errors.New("exit 1060"),
			wantAuthState: StateUnregistered,
			wantPolicy:    PolicyUnregistered,
			wantRuntime:   RuntimeStopped,
		},
		{
			name:          "timed-out queryex with empty stdout -> unknown (never unregistered)",
			queryexRes:    CommandResult{ExitCode: -1},
			queryexErr:    errors.New("context deadline exceeded"),
			wantAuthState: StateUnknown,
			wantPolicy:    PolicyUnknown,
			wantRuntime:   RuntimeUnknown,
			wantErrorCode: "scm_query_failed",
			wantNote:      "scm_query_failed",
		},
		{
			name:          "access denied -> unknown with permission_denied",
			queryexRes:    CommandResult{Stdout: "[SC] OpenService FAILED 5: Access is denied.", ExitCode: 5},
			queryexErr:    errors.New("exit 5"),
			wantAuthState: StateUnknown,
			wantPolicy:    PolicyUnknown,
			wantRuntime:   RuntimeUnknown,
			wantErrorCode: "permission_denied",
			wantNote:      "scm_access_denied",
		},
		{
			name:     "unquoted BINARY_PATH_NAME with spaces is flagged as ambiguous conflict",
			baseRoot: `C:\Program Files\CPAMP`,
			queryexRes: CommandResult{Stdout: `
        STATE              : 4  RUNNING
        WIN32_EXIT_CODE    : 0  (0x0)
`},
			qcRes: CommandResult{Stdout: `
        START_TYPE         : 2   AUTO_START
        BINARY_PATH_NAME   : C:\Program Files\CPAMP\bin\cpamp-launcher.exe --mode=native
`},
			triggerRes:    CommandResult{Stdout: "The service cpamp has not registered for any start or stop triggers."},
			wantAuthState: StateConflict,
			wantPolicy:    PolicyConflict,
			wantRuntime:   RuntimeRunning,
			wantStartType: "automatic",
			wantDelayed:   boolPtr(false),
			wantNote:      "scm_binary_targets_different_instance",
		},
		{
			name:     "space-separated --home VALUE and last-flag-wins detects conflict",
			baseRoot: `C:\cpamp-primary`,
			queryexRes: CommandResult{Stdout: `
        STATE              : 4  RUNNING
        WIN32_EXIT_CODE    : 0  (0x0)
`},
			qcRes: CommandResult{Stdout: `
        START_TYPE         : 2   AUTO_START
        BINARY_PATH_NAME   : "C:\cpamp-primary\bin\cpamp-launcher.exe" --home C:\cpamp-primary --home "D:\other-cpamp"
`},
			triggerRes:    CommandResult{Stdout: "The service cpamp has not registered for any start or stop triggers."},
			wantAuthState: StateConflict,
			wantPolicy:    PolicyConflict,
			wantRuntime:   RuntimeRunning,
			wantStartType: "automatic",
			wantDelayed:   boolPtr(false),
			wantNote:      "scm_binary_targets_different_instance",
		},
		{
			name:     "directory segment containing .exe does not truncate executable path",
			baseRoot: `C:\my.exe.dir\cpamp`,
			queryexRes: CommandResult{Stdout: `
        STATE              : 4  RUNNING
        WIN32_EXIT_CODE    : 0  (0x0)
`},
			qcRes: CommandResult{Stdout: `
        START_TYPE         : 2   AUTO_START
        BINARY_PATH_NAME   : C:\my.exe.dir\cpamp\bin\cpamp-launcher.exe --home C:\my.exe.dir\cpamp
`},
			triggerRes:    CommandResult{Stdout: "The service cpamp has not registered for any start or stop triggers."},
			wantAuthState: StateRegisteredEnabled,
			wantPolicy:    PolicyEnabled,
			wantRuntime:   RuntimeRunning,
			wantStartType: "automatic",
			wantDelayed:   boolPtr(false),
		},
		{
			name: "exit-0 unrecognized qtriggerinfo output on Demand returns unknown",
			queryexRes: CommandResult{Stdout: `
        STATE              : 1  STOPPED
        WIN32_EXIT_CODE    : 0  (0x0)
`},
			qcRes: CommandResult{Stdout: `
        START_TYPE         : 3   DEMAND_START
        BINARY_PATH_NAME   : C:\cpamp\bin\cpamp-launcher.exe
`},
			triggerRes:    CommandResult{Stdout: "unexpected localized banner with no recognized marker"},
			wantAuthState: StateUnknown,
			wantPolicy:    PolicyUnknown,
			wantRuntime:   RuntimeStopped,
			wantStartType: "demand",
			wantErrorCode: "scm_trigger_query_failed",
			wantNote:      "scm_trigger_query_failed",
		},
		{
			name:     "unquoted BINARY_PATH_NAME with .exe followed by space and non-flag path is flagged as ambiguous conflict",
			baseRoot: `C:\cpamp`,
			queryexRes: CommandResult{Stdout: `
        STATE              : 4  RUNNING
        WIN32_EXIT_CODE    : 0  (0x0)
`},
			qcRes: CommandResult{Stdout: `
        START_TYPE         : 2   AUTO_START
        BINARY_PATH_NAME   : C:\cpamp\dir.exe sub\bin\other.exe
`},
			triggerRes:    CommandResult{Stdout: "The service cpamp has not registered for any start or stop triggers."},
			wantAuthState: StateConflict,
			wantPolicy:    PolicyConflict,
			wantRuntime:   RuntimeRunning,
			wantStartType: "automatic",
			wantDelayed:   boolPtr(false),
			wantNote:      "scm_binary_targets_different_instance",
		},
		{
			name: "transitioning Demand service with failed trigger query preserves transitioning while flagging incomplete observation",
			queryexRes: CommandResult{Stdout: `
        STATE              : 2  START_PENDING
        WIN32_EXIT_CODE    : 0  (0x0)
`},
			qcRes: CommandResult{Stdout: `
        START_TYPE         : 3   DEMAND_START
        BINARY_PATH_NAME   : C:\cpamp\bin\cpamp-launcher.exe
`},
			triggerRes:    CommandResult{Stderr: "query failed", ExitCode: 1},
			triggerErr:    errors.New("exit 1"),
			wantAuthState: StateTransitioning,
			wantPolicy:    PolicyUnknown,
			wantRuntime:   RuntimeStarting,
			wantStartType: "demand",
			wantErrorCode: "scm_trigger_query_failed",
			wantNote:      "scm_trigger_query_failed",
		},
		{
			name:     "unquoted BINARY_PATH_NAME with .exe followed by bare dash path continuation is flagged as ambiguous conflict",
			baseRoot: `C:\cpamp`,
			queryexRes: CommandResult{Stdout: `
        STATE              : 4  RUNNING
        WIN32_EXIT_CODE    : 0  (0x0)
`},
			qcRes: CommandResult{Stdout: `
        START_TYPE         : 2   AUTO_START
        BINARY_PATH_NAME   : C:\cpamp\dir.exe - backup\bin\other.exe
`},
			triggerRes:    CommandResult{Stdout: "The service cpamp has not registered for any start or stop triggers."},
			wantAuthState: StateConflict,
			wantPolicy:    PolicyConflict,
			wantRuntime:   RuntimeRunning,
			wantStartType: "automatic",
			wantDelayed:   boolPtr(false),
			wantNote:      "scm_binary_targets_different_instance",
		},
		{
			name:     "unquoted BINARY_PATH_NAME with launcher compatibility verb run and flags is accepted unambiguously",
			baseRoot: `C:\cpamp`,
			queryexRes: CommandResult{Stdout: `
        STATE              : 4  RUNNING
        WIN32_EXIT_CODE    : 0  (0x0)
`},
			qcRes: CommandResult{Stdout: `
        START_TYPE         : 2   AUTO_START
        BINARY_PATH_NAME   : C:\cpamp\bin\cpamp-launcher.exe run --mode=native --home=C:\cpamp
`},
			triggerRes:    CommandResult{Stdout: "The service cpamp has not registered for any start or stop triggers."},
			wantAuthState: StateRegisteredEnabled,
			wantPolicy:    PolicyEnabled,
			wantRuntime:   RuntimeRunning,
			wantStartType: "automatic",
			wantDelayed:   boolPtr(false),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fsMap := &fakeFS{
				files: map[string][]byte{
					trustedSCExe:                       []byte("bin"),
					`C:\Windows\System32\sc.exe`:       []byte("bin"),
				},
			}
			runner := &fakeRunner{
				handler: func(_ string, args []string) (CommandResult, error) {
					if len(args) == 0 {
						return CommandResult{}, errors.New("missing args")
					}
					switch args[0] {
					case "queryex":
						return tc.queryexRes, tc.queryexErr
					case "qc":
						return tc.qcRes, tc.qcErr
					case "qtriggerinfo":
						return tc.triggerRes, tc.triggerErr
					default:
						return CommandResult{}, errors.New("unexpected sc verb")
					}
				},
			}
			svc := New(Options{
				GOOS:             "windows",
				GOARCH:           "amd64",
				EffectiveUID:     func() int { return -1 },
				TrustedSystemDir: func() string { return trustedSysDir },
				DetectDeployment: func() string { return updatecheck.DeploymentVariantNative },
				Getenv: func(k string) string {
					if k == "CPAMP_BASE_INSTALL_ROOT" {
						return tc.baseRoot
					}
					return ""
				},
				Runner: runner,
				FS:     fsMap,
			})

			got := svc.Status(context.Background())
			if got.AuthoritativeState != tc.wantAuthState {
				t.Fatalf("AuthoritativeState = %q, want %q", got.AuthoritativeState, tc.wantAuthState)
			}
			if got.AutostartPolicy != tc.wantPolicy {
				t.Fatalf("AutostartPolicy = %q, want %q", got.AutostartPolicy, tc.wantPolicy)
			}
			if got.RuntimeState != tc.wantRuntime {
				t.Fatalf("RuntimeState = %q, want %q", got.RuntimeState, tc.wantRuntime)
			}
			if got.OSDetails.WindowsStartType != tc.wantStartType {
				t.Fatalf("WindowsStartType = %q, want %q", got.OSDetails.WindowsStartType, tc.wantStartType)
			}
			if tc.wantDelayed != nil {
				if got.OSDetails.WindowsDelayedAuto == nil || *got.OSDetails.WindowsDelayedAuto != *tc.wantDelayed {
					t.Fatalf("WindowsDelayedAuto = %v, want %v", got.OSDetails.WindowsDelayedAuto, *tc.wantDelayed)
				}
			}
			if got.OSDetails.WindowsTriggers != tc.wantTriggers {
				t.Fatalf("WindowsTriggers = %v, want %v", got.OSDetails.WindowsTriggers, tc.wantTriggers)
			}
			if tc.wantErrorCode != "" {
				if got.ProbeErrorCode != tc.wantErrorCode {
					t.Fatalf("ProbeErrorCode = %q, want %q", got.ProbeErrorCode, tc.wantErrorCode)
				}
				if got.Capabilities.ServiceStatusRead.Supported {
					t.Fatalf("expected service_status_read.supported=false when ProbeErrorCode=%q", tc.wantErrorCode)
				}
			}
			if tc.wantNote != "" && !containsString(got.OSDetails.Notes, tc.wantNote) {
				t.Fatalf("Notes = %v, want %q", got.OSDetails.Notes, tc.wantNote)
			}
			encoded, _ := json.Marshal(got)
			if strings.Contains(string(encoded), "windows-hidden") {
				t.Fatalf("windows payload leaked BINARY_PATH_NAME args: %s", string(encoded))
			}
		})
	}
}

func TestDockerSlotControlAndLiveLauncherCapabilityAuthority(t *testing.T) {
	t.Run("docker-full with live Slot Control reports slot_update supported=true", func(t *testing.T) {
		launcherSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer good-token" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"supported":true,"base_version":"v2.0.0","active_slot":"","staged_slots":[],"state":"none","min_schema_gen":1,"max_schema_gen":1}`))
		}))
		defer launcherSrv.Close()

		tokenFile := filepath.Join(t.TempDir(), "launcher.token")
		if err := os.WriteFile(tokenFile, []byte("good-token\n"), 0o600); err != nil {
			t.Fatalf("WriteFile token: %v", err)
		}
		client, err := updatecheck.NewLauncherClient(launcherSrv.URL, tokenFile)
		if err != nil {
			t.Fatalf("NewLauncherClient: %v", err)
		}
		uc := updatecheck.New(nil, "v2.0.0", "", false)
		uc.SetLauncherClient(client)
		uc.SetHostPlatform("linux", "arm64")

		runner := &fakeRunner{}
		svc := New(Options{
			GOOS:             "linux",
			GOARCH:           "arm64",
			DetectDeployment: func() string { return updatecheck.DeploymentVariantDockerFull },
			SlotCapability: func(ctx context.Context) SlotCapabilitySnapshot {
				supported, reason := uc.SlotUpdateCapability(ctx)
				return SlotCapabilitySnapshot{Supported: supported, Reason: reason}
			},
			CPACapability: func(context.Context) CPACapabilitySnapshot {
				return CPACapabilitySnapshot{RuntimeMode: "embedded", Supported: true, Reason: "available"}
			},
			Runner: runner,
			FS:     &fakeFS{},
		})
		got := svc.Status(context.Background())
		if len(runner.calls) != 0 {
			t.Fatalf("expected 0 OS commands in docker-full, got %+v", runner.calls)
		}
		if !got.Capabilities.SlotUpdate.Supported || got.Capabilities.SlotUpdate.Reason != "available" {
			t.Fatalf("expected docker-full with live Slot Control to report slot_update supported=true, got %+v", got.Capabilities.SlotUpdate)
		}
		if got.Capabilities.AutostartWrite.Supported {
			t.Fatalf("autostart_write must remain false on Docker")
		}
	})

	t.Run("Linux with unauthorized or unreachable launcher reports slot_update supported=false", func(t *testing.T) {
		unauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		}))
		defer unauthSrv.Close()

		tokenFile := filepath.Join(t.TempDir(), "launcher.token")
		if err := os.WriteFile(tokenFile, []byte("wrong-token\n"), 0o600); err != nil {
			t.Fatalf("WriteFile token: %v", err)
		}
		client, err := updatecheck.NewLauncherClient(unauthSrv.URL, tokenFile)
		if err != nil {
			t.Fatalf("NewLauncherClient: %v", err)
		}
		uc := updatecheck.New(nil, "v2.0.0", "", false)
		uc.SetLauncherClient(client)
		uc.SetHostPlatform("linux", "arm64")

		supported, reason := uc.SlotUpdateCapability(context.Background())
		if supported || reason != "launcher_unavailable" {
			t.Fatalf("expected (false, launcher_unavailable) on unauthorized launcher, got (%v, %q)", supported, reason)
		}
	})

	t.Run("docker-slim external CPA disables CPA update", func(t *testing.T) {
		svc := New(Options{
			GOOS:             "linux",
			GOARCH:           "amd64",
			DetectDeployment: func() string { return updatecheck.DeploymentVariantDockerSlim },
			CPACapability: func(context.Context) CPACapabilitySnapshot {
				return CPACapabilitySnapshot{RuntimeMode: "external", Supported: false, Reason: "external_cpa"}
			},
			Runner: &fakeRunner{},
			FS:     &fakeFS{},
		})
		got := svc.Status(context.Background())
		if got.DeploymentProfile != ProfileDockerSlim || got.Capabilities.CPAUpdate.Supported || got.Capabilities.CPAUpdate.Reason != "external_cpa" {
			t.Fatalf("unexpected docker-slim status: %+v", got)
		}
	})
}

func TestSanitizeProbeEnvDropsSecretsAndUntrustedBusAndPath(t *testing.T) {
	filtered := sanitizeProbeEnv([]string{
		"PATH=/tmp/evil:/usr/bin",
		"HOME=/root",
		"XDG_RUNTIME_DIR=/tmp/spoofed-runtime",
		"DBUS_SESSION_BUS_ADDRESS=unix:path=/tmp/spoofed-bus",
		"SYSTEMROOT=C:\\Evil",
		"CPAMP_ADMIN_KEY=cmp_admin_secret",
		"CPA_MANAGEMENT_KEY=cpa_secret",
	}, "/run/user/1000")
	joined := strings.Join(filtered, "\n")
	for _, forbidden := range []string{"cmp_admin_secret", "cpa_secret", "/tmp/evil", "/tmp/spoofed-runtime", "DBUS_SESSION_BUS_ADDRESS", "SYSTEMROOT"} {
		if strings.Contains(joined, forbidden) {
			t.Fatalf("sanitizeProbeEnv leaked or forwarded %q in %q", forbidden, joined)
		}
	}
	if !strings.Contains(joined, "XDG_RUNTIME_DIR=/run/user/1000") || !strings.Contains(joined, "LC_ALL=C") {
		t.Fatalf("sanitizeProbeEnv missing pinned runtime dir or locale: %q", joined)
	}
}

func TestOSFSReaderConfinesReadsAndRejectsAncestorSymlinks(t *testing.T) {
	base := t.TempDir()
	rootDir := filepath.Join(base, "root")
	outsideDir := filepath.Join(base, "outside")
	if err := os.MkdirAll(rootDir, 0o755); err != nil {
		t.Fatalf("mkdir root: %v", err)
	}
	if err := os.MkdirAll(outsideDir, 0o755); err != nil {
		t.Fatalf("mkdir outside: %v", err)
	}
	outsideFile := filepath.Join(outsideDir, "secret.service")
	if err := os.WriteFile(outsideFile, []byte("secret"), 0o600); err != nil {
		t.Fatalf("write outside: %v", err)
	}
	validFile := filepath.Join(rootDir, "cpamp.service")
	if err := os.WriteFile(validFile, []byte("[Unit]\n"), 0o600); err != nil {
		t.Fatalf("write valid: %v", err)
	}
	if err := os.Symlink(outsideDir, filepath.Join(rootDir, "sub")); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(rootDir, "leaf.service")); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}

	reader := osFSReader{}
	if data, err := reader.ReadFileUnderRoot(rootDir, "cpamp.service"); err != nil || string(data) != "[Unit]\n" {
		t.Fatalf("valid file under root failed: data=%q err=%v", string(data), err)
	}
	if _, err := reader.ReadFileUnderRoot(rootDir, filepath.Join("sub", "secret.service")); err == nil {
		t.Fatalf("expected ancestor symlink escape to be rejected")
	}
	if _, err := reader.ReadFileUnderRoot(rootDir, "leaf.service"); err == nil {
		t.Fatalf("expected leaf symlink escape to be rejected")
	}
}

func TestLauncherTokenFileRejectsSymlinkAndOversizedFiles(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(dir, "real.token")
	if err := os.WriteFile(outside, []byte("real-secret"), 0o600); err != nil {
		t.Fatalf("write real token: %v", err)
	}
	linkPath := filepath.Join(dir, "link.token")
	if err := os.Symlink(outside, linkPath); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	bigPath := filepath.Join(dir, "big.token")
	if err := os.WriteFile(bigPath, []byte(strings.Repeat("a", 5000)), 0o600); err != nil {
		t.Fatalf("write big token: %v", err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"supported":true}`))
	}))
	defer srv.Close()

	linkClient, err := updatecheck.NewLauncherClient(srv.URL, linkPath)
	if err != nil {
		t.Fatalf("NewLauncherClient symlink: %v", err)
	}
	if _, err := linkClient.Status(context.Background()); err == nil {
		t.Fatalf("expected symlink token file to be rejected")
	}

	bigClient, err := updatecheck.NewLauncherClient(srv.URL, bigPath)
	if err != nil {
		t.Fatalf("NewLauncherClient big: %v", err)
	}
	if _, err := bigClient.Status(context.Background()); err == nil {
		t.Fatalf("expected oversized token file to be rejected")
	}
}

func TestRuntimeTokenFileRejectsSymlinkAndOversizedFiles(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(dir, "real.token")
	if err := os.WriteFile(outside, []byte("runtime-secret"), 0o600); err != nil {
		t.Fatalf("write real token: %v", err)
	}
	linkPath := filepath.Join(dir, "link.token")
	if err := os.Symlink(outside, linkPath); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	bigPath := filepath.Join(dir, "big.token")
	if err := os.WriteFile(bigPath, []byte(strings.Repeat("x", 5000)), 0o600); err != nil {
		t.Fatalf("write big token: %v", err)
	}

	var reqCount atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reqCount.Add(1)
		_, _ = w.Write([]byte(`{"protocolVersion":"v1","runtimeIdentity":"rt-1","runtimeGeneration":1,"state":"ready","capabilities":["prepare_update","activate_update"]}`))
	}))
	defer srv.Close()

	linkClient := runtime.NewEmbeddedClientWithTokenSource(srv.URL, runtime.NewBoundedFileRuntimeTokenSource(linkPath))
	if _, err := linkClient.Status(context.Background()); err == nil {
		t.Fatalf("expected symlink Runtime token file to be rejected")
	}

	bigClient := runtime.NewEmbeddedClientWithTokenSource(srv.URL, runtime.NewBoundedFileRuntimeTokenSource(bigPath))
	if _, err := bigClient.Status(context.Background()); err == nil {
		t.Fatalf("expected oversized Runtime token file to be rejected")
	}

	if reqCount.Load() != 0 {
		t.Fatalf("rejected token files must fail before issuing any HTTP request, got %d requests", reqCount.Load())
	}
}

type stallingSCMImageFS struct {
	*fakeFS
	statCalls []string
}

func (f *stallingSCMImageFS) Stat(p string) (os.FileInfo, error) {
	f.statCalls = append(f.statCalls, p)
	if strings.Contains(strings.ToLower(p), "offline-share") {
		time.Sleep(10 * time.Second)
	}
	return f.fakeFS.Stat(p)
}

func TestWindowsProbeNeverStatsArbitrarySCMImagePaths(t *testing.T) {
	const trustedSysDir = `C:\Windows\System32`
	const trustedSCExe = `C:\Windows\System32/sc.exe`
	fsMap := &stallingSCMImageFS{
		fakeFS: &fakeFS{
			files: map[string][]byte{
				trustedSCExe:                 []byte("bin"),
				`C:\Windows\System32\sc.exe`: []byte("bin"),
			},
		},
	}
	runner := &fakeRunner{
		handler: func(_ string, args []string) (CommandResult, error) {
			switch args[0] {
			case "queryex":
				return CommandResult{Stdout: "STATE : 4 RUNNING\nWIN32_EXIT_CODE : 0 (0x0)\n"}, nil
			case "qc":
				return CommandResult{Stdout: "START_TYPE : 2 AUTO_START\nBINARY_PATH_NAME : \\\\offline-share\\cpamp\\cpamp-launcher.exe run --mode=native\n"}, nil
			case "qtriggerinfo":
				return CommandResult{Stdout: "The service cpamp has not registered for any start or stop triggers."}, nil
			default:
				return CommandResult{}, errors.New("unexpected sc verb")
			}
		},
	}
	svc := New(Options{
		GOOS:             "windows",
		GOARCH:           "amd64",
		EffectiveUID:     func() int { return -1 },
		TrustedSystemDir: func() string { return trustedSysDir },
		DetectDeployment: func() string { return updatecheck.DeploymentVariantNative },
		Getenv:           func(k string) string { if k == "CPAMP_BASE_INSTALL_ROOT" { return `C:\cpamp` }; return "" },
		Runner:           runner,
		FS:               fsMap,
	})
	start := time.Now()
	got := svc.Status(context.Background())
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("Windows probe stalled on UNC SCM image path (%v)", elapsed)
	}
	if got.AuthoritativeState != StateConflict {
		t.Fatalf("expected conflict for UNC image outside install root, got %+v", got)
	}
	for _, p := range fsMap.statCalls {
		if strings.Contains(strings.ToLower(p), "offline-share") {
			t.Fatalf("Windows probe must never call fs.Stat on arbitrary SCM BINARY_PATH_NAME: %v", fsMap.statCalls)
		}
	}
}

func containsString(items []string, target string) bool {
	for _, item := range items {
		if item == target {
			return true
		}
	}
	return false
}
