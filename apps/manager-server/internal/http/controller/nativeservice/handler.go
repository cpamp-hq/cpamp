package nativeservice

import (
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/app"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/http/middleware"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/http/response"
)

// Handler serves the strictly read-only native background service status and
// JNL-09 capability discovery endpoint under the panel/admin auth boundary.
type Handler struct {
	App *app.Context
}

// Handle serves GET /usage-service/background-service.
// It accepts no user-supplied query parameters, paths, service names, or body.
func (h *Handler) Handle(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if h == nil || h.App == nil || h.App.AdminAuthService == nil {
		response.Error(w, http.StatusServiceUnavailable, errors.New("background service status unavailable"))
		return
	}
	if !middleware.AuthorizePanel(w, r, h.App.AdminAuthService) {
		return
	}
	if r.Method != http.MethodGet {
		response.MethodNotAllowed(w)
		return
	}
	if strings.TrimSpace(r.URL.RawQuery) != "" {
		response.Error(w, http.StatusBadRequest, errors.New("query parameters are not accepted"))
		return
	}
	if !isBodyEmpty(w, r) {
		response.Error(w, http.StatusBadRequest, errors.New("request body must be empty"))
		return
	}
	svc := h.App.NativeService
	if svc == nil {
		response.Error(w, http.StatusServiceUnavailable, errors.New("background service status unavailable"))
		return
	}
	status := svc.Status(r.Context())
	response.JSON(w, http.StatusOK, status)
}

func isBodyEmpty(w http.ResponseWriter, r *http.Request) bool {
	if r == nil || r.Body == nil || r.Body == http.NoBody {
		return true
	}
	if r.ContentLength > 0 {
		return false
	}
	var probe [1]byte
	n, err := http.MaxBytesReader(w, r.Body, 1).Read(probe[:])
	return n == 0 && errors.Is(err, io.EOF)
}
