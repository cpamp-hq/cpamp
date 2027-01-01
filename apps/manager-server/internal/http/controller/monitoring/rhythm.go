package monitoring

import (
	"fmt"
	"net/http"
	"time"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/http/middleware"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/http/response"
	monitoringsvc "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/monitoring"
)

const (
	analyticsRhythmPath     = "/v0/management/monitoring/analytics/rhythm"
	maxRhythmWindowSpanMS   = int64(367 * 24 * time.Hour / time.Millisecond)
)

func (h *Handler) HandleAnalyticsRhythm(w http.ResponseWriter, r *http.Request) {
	if !middleware.AuthorizePanel(w, r, h.App.AdminAuthService) {
		return
	}
	h.handleAnalyticsRhythm(w, r)
}

func (h *Handler) handleAnalyticsRhythm(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		response.MethodNotAllowed(w)
		return
	}
	var req monitoringsvc.AnalyticsRhythmRequest
	if _, ok := decodeSessionRequest(w, r, &req); !ok {
		return
	}
	if req.FromMS <= 0 || req.ToMS <= req.FromMS || req.ToMS-req.FromMS > maxRhythmWindowSpanMS {
		response.Error(w, http.StatusBadRequest, fmt.Errorf("invalid rhythm analytics window"))
		return
	}
	if req.Filters != nil {
		if err := validateAnalyticsFilters(*req.Filters); err != nil {
			response.Error(w, http.StatusBadRequest, err)
			return
		}
	}
	if err := validateAnalyticsTimezone(req.Timezone); err != nil {
		response.Error(w, http.StatusBadRequest, err)
		return
	}
	result, err := h.App.MonitoringService.AnalyticsRhythm(r.Context(), req)
	if err != nil {
		writeSessionError(w, err)
		return
	}
	response.JSON(w, http.StatusOK, result)
}
