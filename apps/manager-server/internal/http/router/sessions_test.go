package router

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/app"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/config"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/security"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/adminauth"
	monitoringsvc "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/monitoring"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/store"
)

func TestRouterSessionAnalyticsAccessAndWireContract(t *testing.T) {
	const (
		listPath   = "/v0/management/monitoring/analytics/sessions"
		detailPath = "/v0/management/monitoring/analytics/session-detail"
		adminKey   = "cpamp_router_sessions_admin_key"
		from       = int64(1_772_510_400_000)
		to         = from + 60_000
	)
	ctx := t.Context()
	st, err := store.Open(filepath.Join(t.TempDir(), "router-sessions.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	admin, err := security.NewAdminCredential(adminKey, "test")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SaveAdminCredential(ctx, admin); err != nil {
		t.Fatal(err)
	}
	keyDigest := strings.Repeat("a5", 32)
	if _, err := st.SQLDB().ExecContext(ctx, `insert into usage_events
		(event_hash,timestamp_ms,timestamp,model,api_key_hash,session_id,created_at_ms)
		values ('first',?,'fixture','test-unpriced',?,'private-session-a',?),
		('second',?,'fixture','test-unpriced',?,'private-session-b',?)`,
		from+10, keyDigest, from+10, from+20, keyDigest, from+20); err != nil {
		t.Fatal(err)
	}
	server := New(&app.Context{
		AdminAuthService:  adminauth.New(config.Config{}, st),
		MonitoringService: monitoringsvc.New(st),
	})
	request := func(method, path, key, body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "http://example.test"+path, strings.NewReader(body))
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		w := httptest.NewRecorder()
		server.ServeHTTP(w, req)
		if w.Code != status || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Location") != "" {
			t.Fatalf("%s %s: got status %d (want %d), headers %v and body %s", method, path, w.Code, status, w.Header(), w.Body.String())
		}
		return w
	}
	for _, path := range []string{listPath, detailPath} {
		request(http.MethodPost, path, "", `{}`, http.StatusUnauthorized)
		request(http.MethodGet, path, adminKey, ``, http.StatusMethodNotAllowed)
		request(http.MethodPost, path, adminKey, `{} {}`, http.StatusBadRequest)
	}
	begin := fmt.Sprintf(`{"from_ms":%d,"to_ms":%d,"limit":1}`, from, to)
	w := request(http.MethodPost, listPath, adminKey, begin, http.StatusOK)
	var first monitoringsvc.AnalyticsSessionsResponse
	if err := json.Unmarshal(w.Body.Bytes(), &first); err != nil || first.Total != 2 || len(first.Rows) != 1 || first.NextCursor == nil {
		t.Fatalf("invalid first page: %s (%v)", w.Body.String(), err)
	}
	page := fmt.Sprintf(`{"cursor":%q}`, *first.NextCursor)
	request(http.MethodPost, listPath, "wrong-key", page, http.StatusUnauthorized)
	second := request(http.MethodPost, listPath, adminKey, page, http.StatusOK)
	if !strings.Contains(second.Body.String(), `"next_cursor":null`) {
		t.Fatalf("expected final page: %s", second.Body.String())
	}
	for _, invalid := range []string{
		fmt.Sprintf(`{"cursor":%q,"from_ms":null}`, *first.NextCursor),
		fmt.Sprintf(`{"cursor":%q,"sort":"recent"}`, *first.NextCursor),
		fmt.Sprintf(`{"cursor":%q,"limit":101}`, *first.NextCursor),
		fmt.Sprintf(`{"cursor":%q,"filters":{}}`, *first.NextCursor),
		`{"cursor":null}`, `{"cursor":""}`, `{"from_ms":1,"to_ms":2,"unknown":true}`,
	} {
		request(http.MethodPost, listPath, adminKey, invalid, http.StatusBadRequest)
	}

	detailRequest := fmt.Sprintf(`{"session_ref":%q,"section":"requests"}`, first.Rows[0].Ref)
	request(http.MethodPost, detailPath, "wrong-key", detailRequest, http.StatusUnauthorized)
	w = request(http.MethodPost, detailPath, adminKey, detailRequest, http.StatusOK)
	var detail monitoringsvc.AnalyticsSessionDetailResponse
	if err := json.Unmarshal(w.Body.Bytes(), &detail); err != nil || len(detail.Requests) != 1 || detail.Requests[0].CostUSD != nil ||
		detail.Nodes == nil || len(detail.Nodes) != 0 || detail.Composition == nil || len(detail.Composition) != 0 || detail.Timeline == nil || len(detail.Timeline) != 0 {
		t.Fatalf("invalid scoped request page: %s (%v)", w.Body.String(), err)
	}
	if strings.Contains(w.Body.String(), "private-session") || strings.Contains(w.Body.String(), keyDigest) {
		t.Fatalf("detail exposes private values: %s", w.Body.String())
	}
	for _, body := range []string{`{"session_ref":"unknown","section":"tree"}`, fmt.Sprintf(`{"session_ref":%q,"section":"tree","cursor":%q}`, first.Rows[0].Ref, *first.NextCursor)} {
		w := request(http.MethodPost, detailPath, adminKey, body, http.StatusConflict)
		if !strings.Contains(w.Body.String(), `"code":"session_snapshot_expired"`) {
			t.Fatalf("stale snapshot error: %s", w.Body.String())
		}
	}
}
