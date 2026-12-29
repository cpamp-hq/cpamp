package updatecheck

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/app"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/http/middleware"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/http/response"
	updatechecksvc "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/updatecheck"
)

type Handler struct{ App *app.Context }

func (h *Handler) Handle(w http.ResponseWriter, r *http.Request) {
	if !middleware.AuthorizePanel(w, r, h.App.AdminAuthService) {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	svc := h.App.UpdateCheckService
	if svc == nil {
		http.Error(w, "update check unavailable", http.StatusServiceUnavailable)
		return
	}
	suffix := strings.TrimPrefix(r.URL.Path, "/usage-service/updates")
	var payload any
	var err error
	switch {
	case suffix == "" && r.Method == http.MethodGet:
		payload, err = svc.Status(r.Context())
	case suffix == "/check" && r.Method == http.MethodPost:
		payload, err = svc.Check(r.Context())
	case suffix == "/notification" && r.Method == http.MethodPost:
		payload, err = svc.Claim(r.Context())
	case suffix == "/channel" && r.Method == http.MethodPut:
		var input struct {
			Preference string `json:"channel_preference"`
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&input) != nil {
			http.Error(w, "invalid request", 400)
			return
		}
		if input.Preference != "auto" && input.Preference != "stable" && input.Preference != "rc" && input.Preference != "beta" {
			http.Error(w, "invalid channel", 400)
			return
		}
		payload, err = svc.SetChannel(r.Context(), input.Preference)
	case suffix == "/dismiss" && r.Method == http.MethodPost:
		var input struct {
			Version string `json:"version"`
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&input) != nil {
			http.Error(w, "invalid request", 400)
			return
		}
		err = svc.Dismiss(r.Context(), input.Version)
		payload = map[string]bool{"ok": err == nil}
	case suffix == "/v2/notification" && r.Method == http.MethodPost:
		var input struct {
			Version string `json:"version"`
		}
		if !decodeStrictV2Body(w, r.Body, &input) {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		payload, err = svc.ClaimV2Notification(r.Context(), input.Version)
		if errors.Is(err, updatechecksvc.ErrInvalidV2Version) {
			http.Error(w, "invalid version", http.StatusBadRequest)
			return
		}
	case suffix == "/v2/dismiss" && r.Method == http.MethodPost:
		var input struct {
			Version string `json:"version"`
		}
		if !decodeStrictV2Body(w, r.Body, &input) {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		err = svc.DismissV2Notification(r.Context(), input.Version)
		if errors.Is(err, updatechecksvc.ErrInvalidV2Version) {
			http.Error(w, "invalid version", http.StatusBadRequest)
			return
		}
		payload = map[string]bool{"ok": err == nil}
	case suffix == "/v2/mute" && r.Method == http.MethodPut:
		var input struct {
			Muted *bool `json:"muted"`
		}
		if !decodeStrictV2Body(w, r.Body, &input) || input.Muted == nil {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		payload, err = svc.SetV2FeedMuted(r.Context(), *input.Muted)
	default:
		response.MethodNotAllowed(w)
		return
	}
	if err != nil {
		http.Error(w, "update state unavailable", http.StatusServiceUnavailable)
		return
	}
	response.JSON(w, http.StatusOK, payload)
}

func decodeStrictV2Body(w http.ResponseWriter, body io.ReadCloser, dst any) bool {
	raw, err := io.ReadAll(http.MaxBytesReader(w, body, 1024))
	if err != nil || len(bytes.TrimSpace(raw)) == 0 {
		return false
	}
	if updatechecksvc.CheckNoDuplicateObjectKeys(raw) != nil {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(dst) != nil {
		return false
	}
	return dec.Decode(new(any)) == io.EOF
}
