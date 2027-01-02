package usage

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/app"
	adminauthsvc "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/adminauth"
	usagesvc "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/usage"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/testutil"
)

func TestStorageDiagnosticsHTTPAuthValidationAndSanitization(t *testing.T) {
	cfg := testutil.NewConfig(t)
	st := testutil.NewStore(t, cfg)
	adminAuth := adminauthsvc.New(cfg, st)

	usageService := usagesvc.New(st, usagesvc.WithArchive(usagesvc.ArchiveConfig{Directory: cfg.UsageArchiveDir}))
	handler := &Handler{
		App: &app.Context{
			Config:           cfg,
			Store:            st,
			AdminAuthService: adminAuth,
			UsageService:     usageService,
		},
	}

	// Case Q: Unauthenticated and wrong/viewer key must be rejected with 401.
	for _, tc := range []struct {
		method string
		path   string
		auth   string
	}{
		{http.MethodGet, usageMaintenanceStorageDiagnosticsPath, ""},
		{http.MethodGet, usageMaintenanceStorageDiagnosticsPath, "Bearer viewer-key"},
		{http.MethodPost, usageMaintenanceStorageDiagnosticsScanPath, ""},
		{http.MethodPost, usageMaintenanceStorageDiagnosticsScanPath, "Bearer viewer-key"},
		{http.MethodPost, usageMaintenanceStorageDiagnosticsCancelPath, ""},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		if tc.auth != "" {
			req.Header.Set("Authorization", tc.auth)
		}
		rr := httptest.NewRecorder()
		handler.Handle(rr, req)
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s (auth=%q) status = %d, want 401 body=%s", tc.method, tc.path, tc.auth, rr.Code, rr.Body.String())
		}
	}

	adminHeader := "Bearer " + testutil.AdminKey

	// Method checks -> 405
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodPost, usageMaintenanceStorageDiagnosticsPath},
		{http.MethodGet, usageMaintenanceStorageDiagnosticsScanPath},
		{http.MethodGet, usageMaintenanceStorageDiagnosticsCancelPath},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		req.Header.Set("Authorization", adminHeader)
		rr := httptest.NewRecorder()
		handler.Handle(rr, req)
		if rr.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s %s status = %d, want 405", tc.method, tc.path, rr.Code)
		}
	}

	// Reject arbitrary SQL/table/path fields or query parameters -> 400
	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, usageMaintenanceStorageDiagnosticsPath + "?path=/etc/passwd", ""},
		{http.MethodPost, usageMaintenanceStorageDiagnosticsScanPath + "?table=settings", ""},
		{http.MethodPost, usageMaintenanceStorageDiagnosticsScanPath, `{"sql":"select * from settings"}`},
		{http.MethodPost, usageMaintenanceStorageDiagnosticsScanPath, `{"path":"/tmp"}`},
		{http.MethodPost, usageMaintenanceStorageDiagnosticsCancelPath, `{"unknown":true}`},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Authorization", adminHeader)
		rr := httptest.NewRecorder()
		handler.Handle(rr, req)
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("%s %s body=%q status = %d, want 400 resp=%s", tc.method, tc.path, tc.body, rr.Code, rr.Body.String())
		}
	}

	// Initial GET snapshot returns supported=true, last_report=nil
	snapReq := httptest.NewRequest(http.MethodGet, usageMaintenanceStorageDiagnosticsPath, nil)
	snapReq.Header.Set("Authorization", adminHeader)
	snapRR := httptest.NewRecorder()
	handler.Handle(snapRR, snapReq)
	if snapRR.Code != http.StatusOK {
		t.Fatalf("GET snapshot status = %d body=%s", snapRR.Code, snapRR.Body.String())
	}
	var env usagesvc.StorageDiagnosticsEnvelope
	if err := json.Unmarshal(snapRR.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode snapshot: %v", err)
	}
	if !env.Supported || env.InProgress || env.LastReport != nil {
		t.Fatalf("unexpected initial envelope: %#v", env)
	}

	// POST scan executes read-only diagnostics and returns sanitized payload
	scanReq := httptest.NewRequest(http.MethodPost, usageMaintenanceStorageDiagnosticsScanPath, strings.NewReader(`{}`))
	scanReq.Header.Set("Authorization", adminHeader)
	scanRR := httptest.NewRecorder()
	handler.Handle(scanRR, scanReq)
	if scanRR.Code != http.StatusOK {
		t.Fatalf("POST scan status = %d body=%s", scanRR.Code, scanRR.Body.String())
	}
	body := scanRR.Body.String()
	for _, secret := range []string{cfg.DBPath, cfg.UsageArchiveDir, cfg.DataDir, testutil.AdminKey} {
		if secret != "" && strings.Contains(body, secret) {
			t.Fatalf("storage diagnostics response leaked sensitive path/key %q", secret)
		}
	}
	var report usagesvc.StorageDiagnosticsReport
	if err := json.Unmarshal(scanRR.Body.Bytes(), &report); err != nil {
		t.Fatalf("decode report: %v", err)
	}
	if report.Status != "complete" || report.Source != usagesvc.StorageReportSourceLive || !report.DBStat.Available {
		t.Fatalf("unexpected scan report: status=%q source=%q dbstat=%v", report.Status, report.Source, report.DBStat.Available)
	}

	// Subsequent GET snapshot returns cached report
	snapReq2 := httptest.NewRequest(http.MethodGet, usageMaintenanceStorageDiagnosticsPath, nil)
	snapReq2.Header.Set("Authorization", adminHeader)
	snapRR2 := httptest.NewRecorder()
	handler.Handle(snapRR2, snapReq2)
	if snapRR2.Code != http.StatusOK {
		t.Fatalf("GET snapshot 2 status = %d", snapRR2.Code)
	}
	var env2 usagesvc.StorageDiagnosticsEnvelope
	if err := json.Unmarshal(snapRR2.Body.Bytes(), &env2); err != nil {
		t.Fatalf("decode snapshot 2: %v", err)
	}
	if env2.LastReport == nil || env2.LastReport.Source != usagesvc.StorageReportSourceCached || env2.LastReport.ScanID != report.ScanID {
		t.Fatalf("expected cached last_report matching scan %q, got %#v", report.ScanID, env2.LastReport)
	}

	// POST cancel when idle returns 200 cancelled=false
	cancelReq := httptest.NewRequest(http.MethodPost, usageMaintenanceStorageDiagnosticsCancelPath, nil)
	cancelReq.Header.Set("Authorization", adminHeader)
	cancelRR := httptest.NewRecorder()
	handler.Handle(cancelRR, cancelReq)
	if cancelRR.Code != http.StatusOK || !strings.Contains(cancelRR.Body.String(), `"cancelled":false`) {
		t.Fatalf("POST cancel idle status=%d body=%s", cancelRR.Code, cancelRR.Body.String())
	}
}
