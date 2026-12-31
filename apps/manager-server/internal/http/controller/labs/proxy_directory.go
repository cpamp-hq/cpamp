package labs

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	labsrepo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/labs"
	labssvc "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/labs"
)

const proxyDirectorySlug = "proxy-directory"

// RegisterProxyDirectory exposes the one canonical business slug behind the
// shared Labs effective gate. Flag/config routes still use proxy_directory.
func (h *Handler) RegisterProxyDirectory(directory *labssvc.ProxyDirectory) error {
	if directory == nil {
		return errors.New("proxy directory service is unavailable")
	}
	return h.registerSubRoute(proxyDirectorySlug, labssvc.ProxyDirectoryFeatureID, (&proxyDirectoryHandler{directory}).serve, true)
}

type proxyDirectoryHandler struct {
	service *labssvc.ProxyDirectory
}

func (h *proxyDirectoryHandler) serve(w http.ResponseWriter, r *http.Request, subpath string) {
	segments := strings.Split(subpath, "/")
	if segments[0] != "items" || len(segments) > 3 || (len(segments) > 1 && !labsrepo.ValidProxyItemID(segments[1])) {
		closeUnreadBody(w, r)
		writeError(w, http.StatusNotFound, "not_found", "not found")
		return
	}
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		closeUnreadBody(w, r)
		writeInvalidProxyRequest(w)
		return
	}
	ctx := r.Context()
	switch len(segments) {
	case 1:
		switch r.Method {
		case http.MethodGet:
			if proxyBodyAllowed(w, r, false) {
				view, err := h.service.List(ctx)
				writeProxyResult(w, http.StatusOK, view, err)
			}
		case http.MethodPost:
			in, revision, ok := readProxyInput(w, r)
			if ok {
				view, err := h.service.Create(ctx, revision, in)
				writeProxyResult(w, http.StatusCreated, view, err)
			}
		default:
			closeUnreadBody(w, r)
			writeMethodNotAllowed(w, "GET, POST")
		}
	case 2:
		id := segments[1]
		switch r.Method {
		case http.MethodPut:
			in, revision, ok := readProxyInput(w, r)
			if ok {
				view, err := h.service.Replace(ctx, id, revision, in)
				writeProxyResult(w, http.StatusOK, view, err)
			}
		case http.MethodDelete:
			body, ok := readJSONBody(w, r)
			if !ok {
				return
			}
			fields, exact := decodeExactJSONObject(body, "expected_revision")
			revision, valid := parseStrictUint64(fields["expected_revision"])
			if !exact || !valid {
				writeInvalidProxyRequest(w)
				return
			}
			view, err := h.service.Delete(ctx, id, revision)
			writeProxyResult(w, http.StatusOK, view, err)
		default:
			closeUnreadBody(w, r)
			writeMethodNotAllowed(w, "PUT, DELETE")
		}
	case 3:
		id, action := segments[1], segments[2]
		if action != "resolve" && action != "test" {
			closeUnreadBody(w, r)
			writeError(w, http.StatusNotFound, "not_found", "not found")
			return
		}
		if r.Method != http.MethodPost {
			closeUnreadBody(w, r)
			writeMethodNotAllowed(w, http.MethodPost)
			return
		}
		if !proxyBodyAllowed(w, r, true) {
			return
		}
		if action == "resolve" {
			value, err := h.service.Resolve(ctx, id)
			writeProxyResult(w, http.StatusOK, struct {
				ProxyURL string `json:"proxy_url"`
			}{value}, err)
		} else {
			result, err := h.service.Test(ctx, id)
			writeProxyResult(w, http.StatusOK, result, err)
		}
	}
}

func readProxyInput(w http.ResponseWriter, r *http.Request) (labssvc.ProxyItemInput, uint64, bool) {
	var in labssvc.ProxyItemInput
	body, ok := readJSONBody(w, r)
	if !ok {
		return in, 0, false
	}
	required := []string{"name", "proxy_url", "enabled", "tags", "note", "fallback_group", "expected_revision"}
	fields, ok := decodeJSONObject(body, required, "clear_credentials")
	revision, valid := parseStrictUint64(fields["expected_revision"])
	if !ok || !valid {
		writeInvalidProxyRequest(w)
		return in, 0, false
	}
	for _, field := range fields {
		if bytes.Equal(bytes.TrimSpace(field), []byte("null")) {
			writeInvalidProxyRequest(w)
			return in, 0, false
		}
	}
	if err := json.Unmarshal(body, &in); err != nil {
		writeInvalidProxyRequest(w)
		return in, 0, false
	}
	return in, revision, true
}

func proxyBodyAllowed(w http.ResponseWriter, r *http.Request, allowEmptyObject bool) bool {
	if hasUnsupportedContentEncoding(r.Header) {
		closeUnreadBody(w, r)
		writeError(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "unsupported content encoding")
		return false
	}
	// HTTP/2 and body middleware may supply a reader for a framed empty body.
	if r.Body == nil || r.Body == http.NoBody || (r.ContentLength == 0 && len(r.TransferEncoding) == 0) {
		return true
	}
	if !allowEmptyObject {
		closeUnreadBody(w, r)
		writeInvalidProxyRequest(w)
		return false
	}
	body, ok := readJSONBody(w, r)
	if !ok {
		return false
	}
	if _, ok := decodeExactJSONObject(body); ok {
		return true
	}
	writeInvalidProxyRequest(w)
	return false
}

func writeInvalidProxyRequest(w http.ResponseWriter) {
	writeError(w, http.StatusBadRequest, "invalid_lab_request", "invalid proxy directory request")
}

func writeProxyResult(w http.ResponseWriter, status int, value any, err error) {
	switch {
	case err == nil:
		writeJSON(w, status, value)
	case errors.Is(err, labssvc.ErrInvalidProxyItem):
		writeError(w, http.StatusBadRequest, "invalid_proxy_directory_item", "invalid proxy item or credential change")
	case errors.Is(err, labssvc.ErrProxyDirectoryFull):
		writeError(w, http.StatusConflict, "proxy_directory_full", "proxy directory is full")
	case errors.Is(err, labssvc.ErrProxyItemNotFound):
		writeError(w, http.StatusNotFound, "proxy_directory_item_not_found", "proxy directory item not found")
	case errors.Is(err, labssvc.ErrProxyItemDisabled):
		writeError(w, http.StatusConflict, "proxy_directory_item_disabled", "proxy directory item is disabled")
	case errors.Is(err, labssvc.ErrProxyCredentialsUnavailable):
		writeError(w, http.StatusServiceUnavailable, "proxy_directory_credentials_unavailable", "proxy directory credentials unavailable")
	case errors.Is(err, labssvc.ErrProxyTestBusy):
		writeError(w, http.StatusTooManyRequests, "proxy_directory_test_busy", "proxy directory tests are busy")
	default:
		writeServiceError(w, err)
	}
}
