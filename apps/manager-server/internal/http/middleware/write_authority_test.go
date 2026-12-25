package middleware_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/http/middleware"
)

func TestMaintenanceControlAdmissionAndIndependentRelease(t *testing.T) {
	path := filepath.Join(t.TempDir(), "launcher-token")
	if err := os.WriteFile(path, []byte("launcher-test-token\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gate := middleware.NewTrialHoldGate(false, path)
	middleware.SetProcessTrialHoldGate(gate)
	t.Cleanup(func() { middleware.SetProcessTrialHoldGate(nil) })
	lease, ok := middleware.TryAcquireDatabaseMaintenance(nil)
	if !ok || !lease.SetMaintenanceHold(true) {
		t.Fatal("could not engage maintenance hold")
	}
	defer lease.Release()
	hook := make(chan struct{}, 1)
	middleware.SetProcessTrialHoldReleaseHook(func() { hook <- struct{}{} })
	handler := gate.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Use a fresh context, so passing this check proves the request was not counted.
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		defer cancel()
		if err := middleware.WaitOtherInflightMutations(ctx); err != nil {
			t.Errorf("request counted in write drain: %v", err)
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	call := func(method, path string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, nil)
		r.RemoteAddr = "127.0.0.1:2222"
		r.Header.Set("Authorization", "Bearer launcher-test-token")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	for _, path := range []string{middleware.DatabaseMaintenanceRunPath, middleware.DatabaseMaintenanceCancelPath,
		"/control/api/v2/cpamp" + middleware.DatabaseMaintenanceRunPath, "/two/parts/api/v2/cpamp" + middleware.DatabaseMaintenanceCancelPath} {
		if w := call(http.MethodPost, path); w.Code != http.StatusAccepted {
			t.Fatalf("%s = %d", path, w.Code)
		}
	}
	for _, path := range []string{
		"/usage-service/config",
		"/control/../other/api/v2/cpamp" + middleware.DatabaseMaintenanceCancelPath,
		"/control/%2e%2e/other/api/v2/cpamp" + middleware.DatabaseMaintenanceCancelPath,
		"/control//api/v2/cpamp" + middleware.DatabaseMaintenanceRunPath,
		"/v0/management/proxy/api/v2/cpamp" + middleware.DatabaseMaintenanceRunPath,
		"/v8/management/plugin-routes/demo/api/v2/cpamp" + middleware.DatabaseMaintenanceCancelPath,
		"/control/api/v2/nested/api/v2/cpamp" + middleware.DatabaseMaintenanceRunPath,
		middleware.DatabaseMaintenanceCancelPath + "/",
		"/usage-service/database-maintenance/%72un",
	} {
		w := call(http.MethodPost, path)
		if w.Code != 503 || w.Header().Get("Retry-After") != "5" || !strings.Contains(w.Body.String(), `"code":"database_maintenance_active"`) {
			t.Fatalf("%s = %d %s", path, w.Code, w.Body.String())
		}
	}
	gate.Engage()
	if w := call(http.MethodPost, middleware.DatabaseMaintenanceCancelPath); !strings.Contains(w.Body.String(), middleware.TrialHoldErrorCode) {
		t.Fatalf("combined hold = %s", w.Body.String())
	}
	middleware.EngageProcessStartupWriteFreeze()
	if w := call(http.MethodPost, middleware.TrialReleasePath); w.Code != http.StatusOK {
		t.Fatalf("release = %d %s", w.Code, w.Body.String())
	}
	select {
	case <-hook:
	case <-time.After(time.Second):
		t.Fatal("release did not call update hook")
	}
	if !middleware.IsProcessStartupWriteFreezeActive() {
		t.Fatal("release cleared startup freeze")
	}
	middleware.ReleaseProcessStartupWriteFreeze()
	if middleware.IsProcessSelfUpdateHoldActive() || !middleware.IsProcessWriteHoldActive() {
		t.Fatal("release altered the other holder")
	}
	lease.Release()
	newLease, ok := middleware.TryAcquireDatabaseMaintenance(nil)
	if !ok {
		t.Fatal("could not reserve new operation")
	}
	defer newLease.Release()
	newLease.SetMaintenanceHold(true)
	lease.Release()
	if lease.SetMaintenanceHold(false) || !gate.Active() {
		t.Fatal("stale lease changed new holder")
	}
}
