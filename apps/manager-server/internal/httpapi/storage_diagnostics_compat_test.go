package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	usagesvc "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/usage"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/testutil"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/usage"
)

func TestServerCompatStorageDiagnosticsRoutesAuthAndSanitization(t *testing.T) {
	cfg := testutil.NewConfig(t)
	handler, st := newCompatHandler(t, cfg, nil)
	ctx := context.Background()

	ev := compatEvent("storage-diag-compat", 1)
	if _, err := st.InsertEvents(ctx, []usage.Event{ev}); err != nil {
		t.Fatalf("InsertEvents: %v", err)
	}

	// Non-admin / missing auth rejected with 401 before hitting CPA proxy catch-all.
	unauth := testutil.Request(t, handler, http.MethodGet, "/v0/management/usage/maintenance/storage-diagnostics", "", "")
	testutil.RequireStatus(t, unauth, http.StatusUnauthorized)

	wrongKey := testutil.Request(t, handler, http.MethodPost, "/v0/management/usage/maintenance/storage-diagnostics/scan", "{}", "not-an-admin-key")
	testutil.RequireStatus(t, wrongKey, http.StatusUnauthorized)

	// Cross-site request with admin header rejected by RejectCrossSiteAdmin.
	crossSiteReq := httptest.NewRequest(http.MethodPost, "/v0/management/usage/maintenance/storage-diagnostics/scan", strings.NewReader("{}"))
	crossSiteReq.Header.Set("Authorization", "Bearer "+testutil.AdminKey)
	crossSiteReq.Header.Set("Sec-Fetch-Site", "cross-site")
	crossSiteRR := httptest.NewRecorder()
	handler.ServeHTTP(crossSiteRR, crossSiteReq)
	testutil.RequireStatus(t, crossSiteRR, http.StatusForbidden)

	// GET snapshot before any scan returns supported=true and no last_report.
	snapRR := testutil.Request(t, handler, http.MethodGet, "/v0/management/usage/maintenance/storage-diagnostics", "", testutil.AdminKey)
	testutil.RequireStatus(t, snapRR, http.StatusOK)
	var env usagesvc.StorageDiagnosticsEnvelope
	testutil.DecodeJSON(t, snapRR, &env)
	if !env.Supported || env.InProgress || env.LastReport != nil {
		t.Fatalf("initial storage diagnostics snapshot = %#v", env)
	}

	// POST scan runs read-only diagnostics and never leaks local paths or keys.
	scanRR := testutil.Request(t, handler, http.MethodPost, "/v0/management/usage/maintenance/storage-diagnostics/scan", "{}", testutil.AdminKey)
	testutil.RequireStatus(t, scanRR, http.StatusOK)
	body := scanRR.Body.String()
	for _, secret := range []string{cfg.DBPath, cfg.UsageArchiveDir, cfg.DataDir, testutil.AdminKey} {
		if secret != "" && strings.Contains(body, secret) {
			t.Fatalf("storage diagnostics scan leaked %q", secret)
		}
	}
	var report usagesvc.StorageDiagnosticsReport
	testutil.DecodeJSON(t, scanRR, &report)
	if report.Status != "complete" || report.Source != usagesvc.StorageReportSourceLive || !report.DBStat.Available {
		t.Fatalf("scan report = %#v", report)
	}

	// Verify database event count was not altered by diagnostics.
	events, _, err := st.Counts(ctx)
	if err != nil {
		t.Fatalf("Counts: %v", err)
	}
	if events != 1 {
		t.Fatalf("event count after diagnostics = %d, want 1", events)
	}
}
