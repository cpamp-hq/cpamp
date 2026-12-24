//go:build !windows

package nativeservice

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/cpaupdate"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/runtime"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/updatecheck"
)

func TestFIFOTokenFilesAndFIFOParentsNeverBlockNativeServiceProbe(t *testing.T) {
	dir := t.TempDir()
	runtimeFIFO := filepath.Join(dir, "runtime.token")
	if err := syscall.Mkfifo(runtimeFIFO, 0o600); err != nil {
		t.Skipf("mkfifo unavailable: %v", err)
	}
	launcherFIFO := filepath.Join(dir, "launcher.token")
	if err := syscall.Mkfifo(launcherFIFO, 0o600); err != nil {
		t.Skipf("mkfifo unavailable: %v", err)
	}
	// Also test a FIFO acting as the immediate parent directory of the token file.
	parentFIFO := filepath.Join(dir, "parent-is-fifo")
	if err := syscall.Mkfifo(parentFIFO, 0o600); err != nil {
		t.Skipf("mkfifo unavailable: %v", err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"supported":true}`))
	}))
	defer srv.Close()

	for _, tc := range []struct {
		name         string
		runtimePath  string
		launcherPath string
	}{
		{name: "FIFO leaf files", runtimePath: runtimeFIFO, launcherPath: launcherFIFO},
		{name: "FIFO parent directories", runtimePath: filepath.Join(parentFIFO, "runtime.token"), launcherPath: filepath.Join(parentFIFO, "launcher.token")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rtClient := runtime.NewEmbeddedClientWithTokenSource(srv.URL, runtime.NewBoundedFileRuntimeTokenSource(tc.runtimePath))
			cpaSvc := cpaupdate.New(nil, rtClient, model.RuntimeModeEmbedded)

			launcherClient, err := updatecheck.NewLauncherClient(srv.URL, tc.launcherPath)
			if err != nil {
				t.Fatalf("NewLauncherClient: %v", err)
			}
			uc := updatecheck.New(nil, "v2.0.0", "", false)
			uc.SetLauncherClient(launcherClient)
			uc.SetHostPlatform("linux", "arm64")

			svc := New(Options{
				GOOS:             "linux",
				GOARCH:           "arm64",
				DetectDeployment: func() string { return updatecheck.DeploymentVariantDockerFull },
				SlotCapability: func(ctx context.Context) SlotCapabilitySnapshot {
					ok, reason := uc.SlotUpdateCapability(ctx)
					return SlotCapabilitySnapshot{Supported: ok, Reason: reason}
				},
				CPACapability: func(ctx context.Context) CPACapabilitySnapshot {
					mode, ok, reason := cpaSvc.CapabilitySummary(ctx)
					return CPACapabilitySnapshot{RuntimeMode: mode, Supported: ok, Reason: reason}
				},
				Runner: &fakeRunner{},
				FS:     &fakeFS{},
			})

			start := time.Now()
			got := svc.Status(context.Background())
			elapsed := time.Since(start)
			if elapsed > time.Second {
				t.Fatalf("FIFO token path must reject immediately without blocking, took %v", elapsed)
			}
			if got.Capabilities.SlotUpdate.Supported {
				t.Fatalf("expected slot_update supported=false, got %+v", got.Capabilities.SlotUpdate)
			}
			if got.Capabilities.CPAUpdate.Supported {
				t.Fatalf("expected cpa_update supported=false, got %+v", got.Capabilities.CPAUpdate)
			}
		})
	}
}

func TestStalledCapabilityCallbacksRespectRequestDeadlineIndependently(t *testing.T) {
	unblock := make(chan struct{})
	defer close(unblock)

	svc := New(Options{
		GOOS:             "linux",
		GOARCH:           "arm64",
		DetectDeployment: func() string { return updatecheck.DeploymentVariantDockerFull },
		CPACapability: func(_ context.Context) CPACapabilitySnapshot {
			<-unblock // simulates an uncancellable synchronous filesystem stall
			return CPACapabilitySnapshot{RuntimeMode: "embedded", Supported: true, Reason: "available"}
		},
		SlotCapability: func(_ context.Context) SlotCapabilitySnapshot {
			<-unblock
			return SlotCapabilitySnapshot{Supported: true, Reason: "available"}
		},
		Runner: &fakeRunner{},
		FS:     &fakeFS{},
	})

	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()

	start := time.Now()
	got := svc.Status(ctx)
	elapsed := time.Since(start)
	if elapsed > time.Second {
		t.Fatalf("Status must enforce deadline independently of synchronous callback stall, took %v", elapsed)
	}
	if got.Capabilities.CPAUpdate.Supported || got.Capabilities.CPAUpdate.Reason != "runtime_unavailable" {
		t.Fatalf("expected cpa_update=(false, runtime_unavailable) on stall, got %+v", got.Capabilities.CPAUpdate)
	}
	if got.Capabilities.SlotUpdate.Supported || got.Capabilities.SlotUpdate.Reason != "launcher_unavailable" {
		t.Fatalf("expected slot_update=(false, launcher_unavailable) on stall, got %+v", got.Capabilities.SlotUpdate)
	}
}
