package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/testutil"
)

func TestUpdateEndpointsRequirePanelAuthentication(t *testing.T) {
	handler := newTestHandler(t, "", false)
	for _, tc := range []struct{ method, path, body string }{
		{"GET", "/usage-service/updates", ""},
		{"POST", "/usage-service/updates/check", ""},
		{"POST", "/usage-service/updates/notification", ""},
		{"POST", "/usage-service/updates/dismiss", `{"version":"v2.0.0"}`},
		{"PUT", "/usage-service/updates/channel", `{"channel_preference":"beta"}`},
		{"POST", "/usage-service/updates/v2/notification", `{"version":"v2.0.0"}`},
		{"POST", "/usage-service/updates/v2/dismiss", `{"version":"v2.0.0"}`},
		{"PUT", "/usage-service/updates/v2/mute", `{"muted":true}`},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != http.StatusUnauthorized {
			t.Fatalf("%s: %d", tc.path, res.Code)
		}
		req = httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Authorization", "Bearer "+testutil.AdminKey)
		res = httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != http.StatusOK || res.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: %d %s", tc.path, res.Code, res.Body.String())
		}
	}

	// Reject malformed v2 feed requests with 400.
	for _, tc := range []struct{ method, path, body string }{
		{"POST", "/usage-service/updates/v2/dismiss", `{"version":"v1.14.15"}`},
		{"PUT", "/usage-service/updates/v2/mute", `{}`},
		{"PUT", "/usage-service/updates/v2/mute", `{"muted":true} {}`},
		{"PUT", "/usage-service/updates/v2/mute", `{"muted":false,"muted":true}`},
		{"POST", "/usage-service/updates/v2/notification", `{"version":"v2.0.0-rc.1"}`},
		{"POST", "/usage-service/updates/v2/notification", `{"version":"v2.0.0","version":"v2.0.1"}`},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Authorization", "Bearer "+testutil.AdminKey)
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != http.StatusBadRequest {
			t.Fatalf("%s (%s): got %d want 400", tc.path, tc.body, res.Code)
		}
	}
}
