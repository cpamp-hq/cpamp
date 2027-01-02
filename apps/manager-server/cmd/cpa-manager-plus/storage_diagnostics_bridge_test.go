package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/freshrouting"
	usagesvc "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/usage"
)

func TestLegacyBridgePathAllowedStorageDiagnostics(t *testing.T) {
	cases := []struct {
		name   string
		method string
		path   string
		want   bool
	}{
		{
			name:   "get snapshot allowed",
			method: http.MethodGet,
			path:   "v0/management/usage/maintenance/storage-diagnostics",
			want:   true,
		},
		{
			name:   "post snapshot rejected",
			method: http.MethodPost,
			path:   "v0/management/usage/maintenance/storage-diagnostics",
			want:   false,
		},
		{
			name:   "post scan allowed",
			method: http.MethodPost,
			path:   "v0/management/usage/maintenance/storage-diagnostics/scan",
			want:   true,
		},
		{
			name:   "get scan rejected",
			method: http.MethodGet,
			path:   "v0/management/usage/maintenance/storage-diagnostics/scan",
			want:   false,
		},
		{
			name:   "post cancel allowed",
			method: http.MethodPost,
			path:   "v0/management/usage/maintenance/storage-diagnostics/cancel",
			want:   true,
		},
		{
			name:   "delete cancel rejected",
			method: http.MethodDelete,
			path:   "v0/management/usage/maintenance/storage-diagnostics/cancel",
			want:   false,
		},
		{
			name:   "unknown storage diagnostics subpath rejected",
			method: http.MethodPost,
			path:   "v0/management/usage/maintenance/storage-diagnostics/arbitrary",
			want:   false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := legacyBridgePathAllowed(tc.path, tc.method); got != tc.want {
				t.Fatalf("legacyBridgePathAllowed(%q, %q) = %v, want %v", tc.path, tc.method, got, tc.want)
			}
		})
	}
}

func TestFreshCanonicalBridgeStorageDiagnosticsEndToEnd(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.NotFound(w, nil)
	}))
	t.Cleanup(upstream.Close)

	app := newExternalApp(t, upstream.URL, externalAuthorityManagement)
	app.routing = freshrouting.New(app.store, activeAdoptRoutingDriver{store: app.store})

	base := currentInstallManagementAPIV2Prefix + "cpamp/v0/management/usage/maintenance/storage-diagnostics"

	// 1. Unauthenticated request rejected
	unauthReq := httptest.NewRequest(http.MethodGet, base, nil)
	unauthRec := httptest.NewRecorder()
	app.ServeHTTP(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated GET %s = %d, want 401", base, unauthRec.Code)
	}

	// 2. Authorized GET snapshot through canonical /api/v2/cpamp bridge
	snapReq := httptest.NewRequest(http.MethodGet, base, nil)
	snapReq.Header.Set("Authorization", "Bearer "+strategyTestAdmin)
	snapRec := httptest.NewRecorder()
	app.ServeHTTP(snapRec, snapReq)
	if snapRec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d %s, want 200", base, snapRec.Code, snapRec.Body.String())
	}
	var env usagesvc.StorageDiagnosticsEnvelope
	if err := json.Unmarshal(snapRec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode snapshot envelope: %v", err)
	}
	if !env.Supported || env.LastReport != nil {
		t.Fatalf("expected supported empty snapshot, got %#v", env)
	}

	// 3. Authorized POST /scan through canonical /api/v2/cpamp bridge
	scanReq := httptest.NewRequest(http.MethodPost, base+"/scan", bytes.NewReader([]byte(`{}`)))
	scanReq.Header.Set("Authorization", "Bearer "+strategyTestAdmin)
	scanReq.Header.Set("Content-Type", "application/json")
	scanRec := httptest.NewRecorder()
	app.ServeHTTP(scanRec, scanReq)
	if scanRec.Code != http.StatusOK {
		t.Fatalf("POST %s/scan = %d %s, want 200", base, scanRec.Code, scanRec.Body.String())
	}
	var report usagesvc.StorageDiagnosticsReport
	if err := json.Unmarshal(scanRec.Body.Bytes(), &report); err != nil {
		t.Fatalf("decode scan report: %v", err)
	}
	if report.Status != "complete" || report.DBStat.AttributedBytes <= 0 {
		t.Fatalf("unexpected bridge scan report: status=%q attributed=%d", report.Status, report.DBStat.AttributedBytes)
	}

	// 4. Authorized POST /cancel with scan_id through canonical /api/v2/cpamp bridge
	cancelReq := httptest.NewRequest(http.MethodPost, base+"/cancel", bytes.NewReader([]byte(`{"scan_id":"scan-none"}`)))
	cancelReq.Header.Set("Authorization", "Bearer "+strategyTestAdmin)
	cancelReq.Header.Set("Content-Type", "application/json")
	cancelRec := httptest.NewRecorder()
	app.ServeHTTP(cancelRec, cancelReq)
	if cancelRec.Code != http.StatusOK {
		t.Fatalf("POST %s/cancel = %d %s, want 200", base, cancelRec.Code, cancelRec.Body.String())
	}
	var cancelRes usagesvc.StorageDiagnosticsCancelResult
	if err := json.Unmarshal(cancelRec.Body.Bytes(), &cancelRes); err != nil {
		t.Fatalf("decode cancel result: %v", err)
	}
	if cancelRes.Cancelled || cancelRes.InProgress {
		t.Fatalf("expected idle cancel result, got %#v", cancelRes)
	}
}
