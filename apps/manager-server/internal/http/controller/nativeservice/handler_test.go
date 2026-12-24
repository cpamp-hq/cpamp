package nativeservice_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/app"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/http/router"
	nativeservicesvc "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/nativeservice"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/updatecheck"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/testutil"
)

func newTestRouterWithNativeService(t *testing.T, svc *nativeservicesvc.Service) (http.Handler, string) {
	t.Helper()
	cfg := testutil.NewConfig(t)
	st := testutil.NewStore(t, cfg)
	appCtx := app.FromExisting(cfg, st, nil, 1, nil, nil, nil, "cpamp")
	if svc != nil {
		appCtx.NativeService = svc
	}
	return router.New(appCtx), testutil.AdminKey
}

func TestBackgroundServiceEndpointAuthAndReadOnlyGuards(t *testing.T) {
	svc := nativeservicesvc.New(nativeservicesvc.Options{
		GOOS:             "linux",
		GOARCH:           "arm64",
		DetectDeployment: func() string { return updatecheck.DeploymentVariantDockerFull },
		CPACapability: func(context.Context) nativeservicesvc.CPACapabilitySnapshot {
			return nativeservicesvc.CPACapabilitySnapshot{RuntimeMode: "embedded", Supported: true, Reason: "available"}
		},
	})
	handler, adminKey := newTestRouterWithNativeService(t, svc)

	t.Run("unauthenticated request returns 401", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/usage-service/background-service", nil)
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401; body=%s", rec.Code, rec.Body.String())
		}
		if rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("Cache-Control = %q, want no-store", rec.Header().Get("Cache-Control"))
		}
	})

	t.Run("invalid admin key returns 401", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/usage-service/background-service", nil)
		req.Header.Set("Authorization", "Bearer wrong-key")
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", rec.Code)
		}
	})

	t.Run("cross-site browser fetch rejected with 403", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/usage-service/background-service", nil)
		req.Header.Set("Authorization", "Bearer "+adminKey)
		req.Header.Set("Sec-Fetch-Site", "cross-site")
		req.Header.Set("Sec-Fetch-Mode", "cors")
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", rec.Code)
		}
	})

	t.Run("non-GET methods rejected with 405", func(t *testing.T) {
		for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(method, "/usage-service/background-service", nil)
			req.Header.Set("Authorization", "Bearer "+adminKey)
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusMethodNotAllowed {
				t.Fatalf("%s status = %d, want 405", method, rec.Code)
			}
		}
	})

	t.Run("query parameters rejected with 400 (no user-supplied service name)", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/usage-service/background-service?service=sshd.service", nil)
		req.Header.Set("Authorization", "Bearer "+adminKey)
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", rec.Code)
		}
	})

	t.Run("non-empty body rejected with 400", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/usage-service/background-service", strings.NewReader(`{"unit":"sshd"}`))
		req.Header.Set("Authorization", "Bearer "+adminKey)
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", rec.Code)
		}
	})

	t.Run("authorized GET returns 200 read-only payload with zero secret leakage", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/usage-service/background-service", nil)
		req.Header.Set("Authorization", "Bearer "+adminKey)
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
		}
		if rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("Cache-Control = %q, want no-store", rec.Header().Get("Cache-Control"))
		}
		if strings.Contains(rec.Body.String(), adminKey) {
			t.Fatalf("response leaked admin key")
		}
		var payload nativeservicesvc.Status
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatalf("json.Unmarshal: %v", err)
		}
		if !payload.ReadOnly || payload.AuthoritativeState != nativeservicesvc.StateExternallyManaged {
			t.Fatalf("unexpected payload: %+v", payload)
		}
		if payload.Capabilities.AutostartWrite.Supported || payload.Capabilities.ServiceRegister.Supported || payload.Capabilities.ServiceTakeover.Supported {
			t.Fatalf("write capabilities must be false: %+v", payload.Capabilities)
		}
	})
}
