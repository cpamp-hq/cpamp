package monitoring

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/app"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/config"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/security"
	adminauthsvc "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/adminauth"
	monitoringsvc "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/monitoring"
)

func TestHandleAnalyticsRhythmValidationAndRoundTrip(t *testing.T) {
	st := newHandlerTestStore(t)
	const adminKey = "cpamp_rhythm_test_key"
	credential, err := security.NewAdminCredential(adminKey, "test")
	if err != nil {
		t.Fatalf("create admin credential: %v", err)
	}
	if err := st.SaveAdminCredential(context.Background(), credential); err != nil {
		t.Fatalf("save admin credential: %v", err)
	}
	handler := &Handler{App: &app.Context{
		AdminAuthService:  adminauthsvc.New(config.Config{}, st),
		MonitoringService: monitoringsvc.New(st),
	}}

	// Unauthenticated request fails 401.
	{
		req := httptest.NewRequest(http.MethodPost, analyticsRhythmPath, bytes.NewBufferString(`{}`))
		rec := httptest.NewRecorder()
		handler.HandleAnalyticsRhythm(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("unauthenticated status = %d, want 401", rec.Code)
		}
	}

	// GET is rejected with 405.
	{
		req := httptest.NewRequest(http.MethodGet, analyticsRhythmPath, nil)
		req.Header.Set("Authorization", "Bearer "+adminKey)
		rec := httptest.NewRecorder()
		handler.HandleAnalyticsRhythm(rec, req)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("GET status = %d, want 405", rec.Code)
		}
	}

	// Validation guards: invalid window (>367d), invalid timezone, unknown field.
	nowMS := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC).UnixMilli()
	for _, body := range []string{
		`{"mode":"year_grid","from_ms":100,"to_ms":50}`,
		`{"mode":"year_grid","from_ms":1000,"to_ms":35000000000}`,
		`{"mode":"year_grid","from_ms":1767225600000,"to_ms":1767312000000,"timezone":"Mars/Olympus"}`,
		`{"mode":"year_grid","from_ms":1767225600000,"to_ms":1767312000000,"unknown_field":1}`,
	} {
		req := httptest.NewRequest(http.MethodPost, analyticsRhythmPath, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+adminKey)
		rec := httptest.NewRecorder()
		handler.HandleAnalyticsRhythm(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("body %s status = %d, want 400 (body=%s)", body, rec.Code, rec.Body.String())
		}
	}

	// Valid year_grid round-trip returns 200 JSON (cube_not_ready on fresh empty DB).
	{
		payload, _ := json.Marshal(monitoringsvc.AnalyticsRhythmRequest{
			Mode:     "year_grid",
			FromMS:   nowMS - 364*86_400_000,
			ToMS:     nowMS + 86_400_000,
			Timezone: "UTC",
		})
		req := httptest.NewRequest(http.MethodPost, analyticsRhythmPath, bytes.NewReader(payload))
		req.Header.Set("Authorization", "Bearer "+adminKey)
		rec := httptest.NewRecorder()
		handler.HandleAnalyticsRhythm(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("year_grid status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
		}
		var out monitoringsvc.AnalyticsRhythmResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode year_grid response: %v", err)
		}
		if out.Mode != "year_grid" {
			t.Fatalf("mode = %q, want year_grid", out.Mode)
		}
	}

	// Valid active_sessions round-trip over 24h succeeds; 365d returns 400 session_query_budget_exceeded.
	{
		payload, _ := json.Marshal(monitoringsvc.AnalyticsRhythmRequest{
			Mode:        "active_sessions",
			FromMS:      nowMS - 86_400_000,
			ToMS:        nowMS,
			Granularity: "hour",
			Timezone:    "UTC",
		})
		req := httptest.NewRequest(http.MethodPost, analyticsRhythmPath, bytes.NewReader(payload))
		req.Header.Set("Authorization", "Bearer "+adminKey)
		rec := httptest.NewRecorder()
		handler.HandleAnalyticsRhythm(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("active_sessions 24h status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
		}
	}
	{
		payload, _ := json.Marshal(monitoringsvc.AnalyticsRhythmRequest{
			Mode:        "active_sessions",
			FromMS:      nowMS - 364*86_400_000,
			ToMS:        nowMS + 86_400_000,
			Granularity: "day",
			Timezone:    "UTC",
		})
		req := httptest.NewRequest(http.MethodPost, analyticsRhythmPath, bytes.NewReader(payload))
		req.Header.Set("Authorization", "Bearer "+adminKey)
		rec := httptest.NewRecorder()
		handler.HandleAnalyticsRhythm(rec, req)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"code":"session_query_budget_exceeded"`) {
			t.Fatalf("active_sessions 365d = %d %s, want 400 session_query_budget_exceeded", rec.Code, rec.Body.String())
		}
	}
}
