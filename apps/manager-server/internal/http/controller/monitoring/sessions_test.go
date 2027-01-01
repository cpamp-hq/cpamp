package monitoring

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	monitoringsvc "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/monitoring"
)

func TestSessionQueryBudgetReturnsTypedErrorWithoutRanking(t *testing.T) {
	w := httptest.NewRecorder()
	writeSessionError(w, monitoringsvc.ErrSessionQueryBudget)
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if w.Code != http.StatusBadRequest || body["code"] != "session_query_budget_exceeded" ||
		body["error"] != monitoringsvc.ErrSessionQueryBudget.Error() || len(body) != 2 {
		t.Fatalf("query budget did not fail as one typed error: %d %s", w.Code, w.Body.String())
	}
}

func TestSessionRefreshFieldsDecodeOnlyOnNewSnapshot(t *testing.T) {
	const first = `{"from_ms":1,"to_ms":2,"page":3,"selected_key":"opaque"}`
	w := httptest.NewRecorder()
	var req monitoringsvc.AnalyticsSessionsRequest
	if _, ok := decodeSessionRequest(w, httptest.NewRequest(http.MethodPost, analyticsSessionsPath, strings.NewReader(first)), &req); !ok ||
		req.Page == nil || *req.Page != 3 || req.SelectedKey == nil || *req.SelectedKey != "opaque" {
		t.Fatalf("refresh fields did not decode: %+v; %s", req, w.Body.String())
	}
	for _, body := range []string{
		`{"cursor":"cursor","page":1}`,
		`{"cursor":"cursor","selected_key":"opaque"}`,
		`{"from_ms":1,"to_ms":2,"page":null}`,
		`{"from_ms":1,"to_ms":2,"selected_key":null}`,
		`{"from_ms":1,"to_ms":2,"page":1.5}`,
	} {
		w := httptest.NewRecorder()
		(&Handler{}).handleAnalyticsSessions(w, httptest.NewRequest(http.MethodPost, analyticsSessionsPath, strings.NewReader(body)))
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"code":"invalid_session_request"`) {
			t.Fatalf("expected a typed 400 for %s: %d %s", body, w.Code, w.Body.String())
		}
	}
}
