package usage

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/http/middleware"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/http/response"
	usagesvc "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/usage"
)

const maxStorageDiagnosticsRequestBytes int64 = 4 << 10

type storageDiagnosticsCancelRequest struct {
	ScanID string `json:"scan_id,omitempty"`
}

func writeStorageDiagnosticsJSONError(w http.ResponseWriter, status int, message, code string) {
	payload := map[string]string{"error": message}
	if code != "" {
		payload["code"] = code
	}
	response.JSON(w, status, payload)
}

func isMaxBytesError(err error) bool {
	var maxErr *http.MaxBytesError
	return errors.As(err, &maxErr)
}

func (h *Handler) handleStorageDiagnosticsSnapshot(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		response.MethodNotAllowed(w)
		return
	}
	if !middleware.AuthorizeAdmin(w, r, h.App.AdminAuthService) {
		return
	}
	if h.App.UsageService == nil {
		writeStorageDiagnosticsJSONError(w, http.StatusServiceUnavailable, "usage storage diagnostics unavailable", "usage_storage_diagnostics_unavailable")
		return
	}
	if strings.TrimSpace(r.URL.RawQuery) != "" {
		writeStorageDiagnosticsJSONError(w, http.StatusBadRequest, "storage diagnostics does not accept query parameters", "usage_storage_diagnostics_invalid_request")
		return
	}

	envelope := h.App.UsageService.StorageDiagnosticsSnapshot(r.Context())
	response.JSON(w, http.StatusOK, envelope)
}

func (h *Handler) handleStorageDiagnosticsScan(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		response.MethodNotAllowed(w)
		return
	}
	if !middleware.AuthorizeAdmin(w, r, h.App.AdminAuthService) {
		return
	}
	if h.App.UsageService == nil {
		writeStorageDiagnosticsJSONError(w, http.StatusServiceUnavailable, "usage storage diagnostics unavailable", "usage_storage_diagnostics_unavailable")
		return
	}
	if strings.TrimSpace(r.URL.RawQuery) != "" {
		writeStorageDiagnosticsJSONError(w, http.StatusBadRequest, "storage diagnostics does not accept query parameters", "usage_storage_diagnostics_invalid_request")
		return
	}
	if err := validateEmptyStorageDiagnosticsBody(w, r); err != nil {
		if isMaxBytesError(err) {
			writeStorageDiagnosticsJSONError(w, http.StatusRequestEntityTooLarge, "request body too large", "usage_storage_diagnostics_request_too_large")
			return
		}
		writeStorageDiagnosticsJSONError(w, http.StatusBadRequest, "storage diagnostics does not accept query parameters or payload fields", "usage_storage_diagnostics_invalid_request")
		return
	}

	// Wire lock-free derived maintenance active check when available on App context.
	if h.App.DerivedMaintenance != nil {
		dm := h.App.DerivedMaintenance
		h.App.UsageService.SetStorageDiagnosticsMaintenanceCheck(func(_ context.Context) (bool, string, error) {
			if dm.Active() {
				return true, "derived_maintenance_active", nil
			}
			return false, "", nil
		})
	}

	report, err := h.App.UsageService.RunStorageDiagnostics(r.Context())
	if err != nil {
		h.writeStorageDiagnosticsError(w, err)
		return
	}
	response.JSON(w, http.StatusOK, report)
}

func (h *Handler) handleStorageDiagnosticsCancel(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		response.MethodNotAllowed(w)
		return
	}
	if !middleware.AuthorizeAdmin(w, r, h.App.AdminAuthService) {
		return
	}
	if h.App.UsageService == nil {
		writeStorageDiagnosticsJSONError(w, http.StatusServiceUnavailable, "usage storage diagnostics unavailable", "usage_storage_diagnostics_unavailable")
		return
	}
	if strings.TrimSpace(r.URL.RawQuery) != "" {
		writeStorageDiagnosticsJSONError(w, http.StatusBadRequest, "storage diagnostics does not accept query parameters", "usage_storage_diagnostics_invalid_request")
		return
	}
	req, err := decodeStorageDiagnosticsCancelBody(w, r)
	if err != nil {
		if isMaxBytesError(err) {
			writeStorageDiagnosticsJSONError(w, http.StatusRequestEntityTooLarge, "request body too large", "usage_storage_diagnostics_request_too_large")
			return
		}
		writeStorageDiagnosticsJSONError(w, http.StatusBadRequest, "invalid storage diagnostics cancel payload", "usage_storage_diagnostics_invalid_request")
		return
	}

	res := h.App.UsageService.CancelStorageDiagnostics(req.ScanID)
	response.JSON(w, http.StatusOK, res)
}

func validateEmptyStorageDiagnosticsBody(w http.ResponseWriter, r *http.Request) error {
	if r.Body == nil {
		return nil
	}
	limited := http.MaxBytesReader(w, r.Body, maxStorageDiagnosticsRequestBytes)
	raw, err := io.ReadAll(limited)
	if err != nil {
		return err
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "{}" {
		return nil
	}
	// Reject any non-empty JSON object or arbitrary keys (no SQL/table/path inputs allowed).
	var empty struct{}
	dec := json.NewDecoder(strings.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&empty); err != nil {
		return err
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("unexpected trailing json content")
	}
	return nil
}

func decodeStorageDiagnosticsCancelBody(w http.ResponseWriter, r *http.Request) (storageDiagnosticsCancelRequest, error) {
	var payload storageDiagnosticsCancelRequest
	if r.Body == nil {
		return payload, nil
	}
	limited := http.MaxBytesReader(w, r.Body, maxStorageDiagnosticsRequestBytes)
	raw, err := io.ReadAll(limited)
	if err != nil {
		return payload, err
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "{}" {
		return payload, nil
	}
	dec := json.NewDecoder(strings.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&payload); err != nil {
		return payload, err
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return payload, errors.New("unexpected trailing json content")
	}
	payload.ScanID = strings.TrimSpace(payload.ScanID)
	if len(payload.ScanID) > 64 {
		return payload, errors.New("scan_id too long")
	}
	return payload, nil
}

func (h *Handler) writeStorageDiagnosticsError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, usagesvc.ErrStorageDiagnosticsScanInProgress):
		writeStorageDiagnosticsJSONError(w, http.StatusConflict, "storage diagnostics scan already in progress", "usage_storage_diagnostics_scan_in_progress")
	case errors.Is(err, usagesvc.ErrStorageDiagnosticsMaintenanceActive):
		writeStorageDiagnosticsJSONError(w, http.StatusConflict, "heavy database or archive maintenance is currently active", "usage_storage_diagnostics_maintenance_active")
	case errors.Is(err, usagesvc.ErrStorageDiagnosticsTrialHoldActive):
		writeStorageDiagnosticsJSONError(w, http.StatusServiceUnavailable, middleware.TrialHoldErrorMessage, middleware.TrialHoldErrorCode)
	case errors.Is(err, usagesvc.ErrStorageDiagnosticsUnavailable):
		writeStorageDiagnosticsJSONError(w, http.StatusServiceUnavailable, "usage storage diagnostics unavailable", "usage_storage_diagnostics_unavailable")
	default:
		writeStorageDiagnosticsJSONError(w, http.StatusInternalServerError, "usage storage diagnostics failed", "usage_storage_diagnostics_failed")
	}
}
