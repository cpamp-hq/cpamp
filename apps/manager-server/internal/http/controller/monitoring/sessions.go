package monitoring

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/http/response"
	monitoringsvc "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/monitoring"
)

const (
	analyticsSessionsPath      = "/v0/management/monitoring/analytics/sessions"
	analyticsSessionDetailPath = "/v0/management/monitoring/analytics/session-detail"
)

func (h *Handler) handleAnalyticsSessions(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		response.MethodNotAllowed(w)
		return
	}
	var req monitoringsvc.AnalyticsSessionsRequest
	fields, ok := decodeSessionRequest(w, r, &req)
	if !ok {
		return
	}
	// Only the cursor and its optional limit are allowed on continuations;
	// page and selected_key describe a new snapshot, never an existing one.
	if _, continuation := fields["cursor"]; continuation {
		for field := range fields {
			if field != "cursor" && field != "limit" {
				writeSessionError(w, monitoringsvc.ErrSessionRequest)
				return
			}
		}
	} else {
		if req.FromMS == nil || req.ToMS == nil {
			writeSessionError(w, monitoringsvc.ErrSessionRequest)
			return
		}
		if err := validateAnalyticsWindow(*req.FromMS, *req.ToMS); err != nil {
			response.Error(w, http.StatusBadRequest, err)
			return
		}
		if req.Filters != nil {
			if err := validateAnalyticsFilters(*req.Filters); err != nil {
				response.Error(w, http.StatusBadRequest, err)
				return
			}
		}
		if req.Timezone != nil {
			if err := validateAnalyticsTimezone(*req.Timezone); err != nil {
				response.Error(w, http.StatusBadRequest, err)
				return
			}
		}
	}
	result, err := h.App.MonitoringService.AnalyticsSessions(r.Context(), req)
	if err != nil {
		writeSessionError(w, err)
		return
	}
	response.JSON(w, http.StatusOK, result)
}

func (h *Handler) handleAnalyticsSessionDetail(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		response.MethodNotAllowed(w)
		return
	}
	var req monitoringsvc.AnalyticsSessionDetailRequest
	if _, ok := decodeSessionRequest(w, r, &req); !ok {
		return
	}
	result, err := h.App.MonitoringService.AnalyticsSessionDetail(r.Context(), req)
	if err != nil {
		writeSessionError(w, err)
		return
	}
	response.JSON(w, http.StatusOK, result)
}

// Read once through the shared size/lexical guard. Check presence separately
// because explicit null values and a first-page field on a continuation must
// not silently collapse to an omitted value in Go.
func decodeSessionRequest(w http.ResponseWriter, r *http.Request, dst any) (map[string]json.RawMessage, bool) {
	var body json.RawMessage
	if !decodeStrictAnalyticsJSON(w, r, &body) {
		return nil, false
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil || fields == nil {
		writeSessionError(w, monitoringsvc.ErrSessionRequest)
		return nil, false
	}
	for _, value := range fields {
		if bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			writeSessionError(w, monitoringsvc.ErrSessionRequest)
			return nil, false
		}
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		writeSessionError(w, monitoringsvc.ErrSessionRequest)
		return nil, false
	}
	return fields, true
}

func writeSessionError(w http.ResponseWriter, err error) {
	var status int
	var code, message string
	switch {
	case errors.Is(err, monitoringsvc.ErrSessionRequest):
		status, code, message = http.StatusBadRequest, "invalid_session_request", monitoringsvc.ErrSessionRequest.Error()
	case errors.Is(err, monitoringsvc.ErrSessionQueryBudget):
		status, code, message = http.StatusBadRequest, "session_query_budget_exceeded", monitoringsvc.ErrSessionQueryBudget.Error()
	case errors.Is(err, monitoringsvc.ErrSessionPreparing):
		status, code, message = http.StatusServiceUnavailable, "session_index_preparing", monitoringsvc.ErrSessionPreparing.Error()
	case errors.Is(err, monitoringsvc.ErrSessionExpired):
		status, code, message = http.StatusConflict, "session_snapshot_expired", monitoringsvc.ErrSessionExpired.Error()
	case errors.Is(err, context.DeadlineExceeded):
		status, code, message = http.StatusGatewayTimeout, "request_failed", "session analytics query timed out"
	default:
		status, code, message = http.StatusInternalServerError, "request_failed", "session analytics query failed"
	}
	response.JSON(w, status, map[string]string{"code": code, "error": message})
}
