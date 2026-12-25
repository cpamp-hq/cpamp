package labs

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/http/requestbody"
	labsrepo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/labs"
	labssvc "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/labs"
)

const (
	// MaxBodyBytes bounds Labs configuration and toggle payloads.
	MaxBodyBytes int64 = 64 << 10
)

// SubRouteHandler handles feature-specific endpoints mounted under
// <controlBasePath>/api/v2/labs/<feature_id>/<subpath>.
type SubRouteHandler func(w http.ResponseWriter, r *http.Request, subpath string)

type registeredSubRoute struct {
	featureID        string
	handler          SubRouteHandler
	requireEffective bool
}

// Handler serves the canonical Public API v2 Labs control endpoints shared by
// Fresh and completed Upgrade paths.
type Handler struct {
	service   *labssvc.Service
	subMu     sync.RWMutex
	subRoutes map[string]registeredSubRoute
}

// New constructs a shared Labs HTTP controller backed by service.
func New(service *labssvc.Service) *Handler {
	return &Handler{
		service:   service,
		subRoutes: make(map[string]registeredSubRoute),
	}
}

// RegisterSubRoute attaches a feature-specific sub-route handler under
// /api/v2/labs/<feature_id>/*. When requireEffective is true, requests are gated
// by Service.RequireEffective and fail closed with 409 lab_feature_disabled
// whenever the feature is not effective.
func (h *Handler) RegisterSubRoute(featureID string, handler SubRouteHandler, requireEffective bool) error {
	return h.registerSubRoute(featureID, featureID, handler, requireEffective)
}

func (h *Handler) registerSubRoute(slug, featureID string, handler SubRouteHandler, requireEffective bool) error {
	if h == nil || h.service == nil {
		return errors.New("labs controller service is unavailable")
	}
	if !labsrepo.ValidFeatureID(featureID) || !h.service.HasFeature(featureID) {
		return fmt.Errorf("%w: %q", labssvc.ErrUnknownFeature, featureID)
	}
	if handler == nil {
		return errors.New("labs sub-route handler is required")
	}
	h.subMu.Lock()
	defer h.subMu.Unlock()
	if _, exists := h.subRoutes[slug]; exists {
		return fmt.Errorf("labs sub-route already registered for %q", slug)
	}
	h.subRoutes[slug] = registeredSubRoute{
		featureID:        featureID,
		handler:          handler,
		requireEffective: requireEffective,
	}
	return nil
}

// ServeResource dispatches a Labs canonical API resource ("labs" or "labs/...").
// Callers are responsible for outer authentication, completion gating, and
// cross-site/trial-hold middleware; ServeResource enforces canonical wire and
// resource path checks, HTTP methods, Content-Type, body limits, strict JSON
// decoding, allowlist checks, and Cache-Control: no-store.
func (h *Handler) ServeResource(w http.ResponseWriter, r *http.Request, resource string) {
	w.Header().Set("Cache-Control", "no-store")
	if !IsCanonicalLabsRequest(r, resource) {
		closeUnreadBody(w, r)
		writeError(w, http.StatusNotFound, "not_found", "not found")
		return
	}
	if h == nil || h.service == nil {
		closeUnreadBody(w, r)
		writeError(w, http.StatusServiceUnavailable, "labs_unavailable", "labs service unavailable")
		return
	}

	segments := strings.Split(resource, "/")
	switch len(segments) {
	case 1:
		// GET /api/v2/labs
		if r.Method != http.MethodGet {
			closeUnreadBody(w, r)
			writeMethodNotAllowed(w, http.MethodGet)
			return
		}
		closeUnreadBody(w, r)
		h.handleList(w, r)
	case 2:
		// GET /api/v2/labs/{id}
		if r.Method != http.MethodGet {
			closeUnreadBody(w, r)
			writeMethodNotAllowed(w, http.MethodGet)
			return
		}
		closeUnreadBody(w, r)
		h.handleGet(w, r, segments[1])
	case 3:
		switch segments[2] {
		case "enabled":
			// PUT /api/v2/labs/{id}/enabled
			if r.Method != http.MethodPut {
				closeUnreadBody(w, r)
				writeMethodNotAllowed(w, http.MethodPut)
				return
			}
			h.handleSetEnabled(w, r, segments[1])
		case "config":
			// PUT /api/v2/labs/{id}/config
			if r.Method != http.MethodPut {
				closeUnreadBody(w, r)
				writeMethodNotAllowed(w, http.MethodPut)
				return
			}
			h.handleSetConfig(w, r, segments[1])
		default:
			h.handleSubRoute(w, r, segments[1], segments[2])
		}
	default:
		// Reserved single-segment actions cannot be extended into nested paths.
		if segments[2] == "enabled" || segments[2] == "config" {
			closeUnreadBody(w, r)
			writeError(w, http.StatusNotFound, "not_found", "not found")
			return
		}
		h.handleSubRoute(w, r, segments[1], strings.Join(segments[2:], "/"))
	}
}

func (h *Handler) handleList(w http.ResponseWriter, r *http.Request) {
	features, err := h.service.List(r.Context())
	if err != nil {
		writeServiceError(w, err)
		return
	}
	if features == nil {
		features = []labssvc.FeatureState{}
	}
	writeJSON(w, http.StatusOK, struct {
		Features []labssvc.FeatureState `json:"features"`
	}{
		Features: features,
	})
}

func (h *Handler) handleGet(w http.ResponseWriter, r *http.Request, id string) {
	state, err := h.service.Get(r.Context(), id)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, state)
}

func (h *Handler) handleSetEnabled(w http.ResponseWriter, r *http.Request, id string) {
	if !h.service.HasFeature(id) {
		closeUnreadBody(w, r)
		writeError(w, http.StatusNotFound, "lab_feature_not_found", "unknown lab feature")
		return
	}
	body, ok := readJSONBody(w, r)
	if !ok {
		return
	}
	fields, ok := decodeExactJSONObject(body, "enabled", "expected_revision")
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid_lab_request", "request body must be a JSON object with exact fields enabled and expected_revision")
		return
	}
	enabled, ok := parseStrictBool(fields["enabled"])
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid_lab_request", "enabled must be a boolean")
		return
	}
	expectedRevision, ok := parseStrictUint64(fields["expected_revision"])
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid_lab_request", "expected_revision must be a non-negative integer")
		return
	}
	state, err := h.service.SetEnabled(r.Context(), id, enabled, expectedRevision)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, state)
}

func (h *Handler) handleSetConfig(w http.ResponseWriter, r *http.Request, id string) {
	if !h.service.HasFeature(id) {
		closeUnreadBody(w, r)
		writeError(w, http.StatusNotFound, "lab_feature_not_found", "unknown lab feature")
		return
	}
	body, ok := readJSONBody(w, r)
	if !ok {
		return
	}
	fields, ok := decodeExactJSONObject(body, "config", "expected_revision")
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid_lab_request", "request body must be a JSON object with exact fields config and expected_revision")
		return
	}
	expectedRevision, ok := parseStrictUint64(fields["expected_revision"])
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid_lab_request", "expected_revision must be a non-negative integer")
		return
	}
	cfgRaw, err := labsrepo.NormalizeConfigJSON(fields["config"])
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_lab_config", "config must be a JSON object within allowed nesting depth")
		return
	}
	state, err := h.service.SetConfig(r.Context(), id, cfgRaw, expectedRevision)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, state)
}

func (h *Handler) handleSubRoute(w http.ResponseWriter, r *http.Request, slug, subpath string) {
	h.subMu.RLock()
	route, ok := h.subRoutes[slug]
	h.subMu.RUnlock()
	if !ok || route.handler == nil {
		closeUnreadBody(w, r)
		if !h.service.HasFeature(slug) {
			writeError(w, http.StatusNotFound, "lab_feature_not_found", "unknown lab feature")
			return
		}
		writeError(w, http.StatusNotFound, "not_found", "not found")
		return
	}
	if route.requireEffective {
		if _, err := h.service.RequireEffective(r.Context(), route.featureID); err != nil {
			closeUnreadBody(w, r)
			writeServiceError(w, err)
			return
		}
	}
	route.handler(w, r, subpath)
}

// IsNonCanonicalControlRequest reports whether an outer request under
// controlPrefix addresses or traverses the `<controlPrefix>/api/v2/labs`
// namespace in a non-canonical form (trailing slashes, dot segments,
// percent-encodings, matrix `;` parameters, repeated slashes, etc.).
//
// Fresh and Upgrade canonical dispatchers call this before Full Web's static
// shell (`Cache-Control: no-cache`) so malformed Labs targets fail closed with
// 404 and `Cache-Control: no-store` without affecting static asset caching.
func IsNonCanonicalControlRequest(r *http.Request, controlPrefix string) bool {
	if r == nil || r.URL == nil || controlPrefix == "" {
		return false
	}
	touchesLabs := false
	for _, candidate := range rawControlPathCandidates(r) {
		if candidateTouchesLabsUnderPrefix(candidate, controlPrefix) {
			touchesLabs = true
			break
		}
	}
	if !touchesLabs {
		return false
	}
	apiBase := controlPrefix + "/api/v2/"
	if !strings.HasPrefix(r.URL.Path, apiBase) {
		return true
	}
	resource := strings.TrimPrefix(r.URL.Path, apiBase)
	return !IsCanonicalLabsRequest(r, resource)
}

func rawControlPathCandidates(r *http.Request) []string {
	out := make([]string, 0, 3)
	if r == nil || r.URL == nil {
		return out
	}
	if r.URL.Path != "" {
		out = append(out, r.URL.Path)
	}
	if r.URL.RawPath != "" && r.URL.RawPath != r.URL.Path {
		out = append(out, r.URL.RawPath)
	}
	if r.RequestURI != "" {
		rawTarget, _, _ := strings.Cut(r.RequestURI, "?")
		rawTarget, _, _ = strings.Cut(rawTarget, "#")
		if r.URL.Scheme != "" && r.URL.Host != "" {
			rawTarget = strings.TrimPrefix(rawTarget, r.URL.Scheme+"://"+r.URL.Host)
		}
		if rawTarget != "" {
			out = append(out, rawTarget)
		}
	}
	return out
}

func candidateTouchesLabsUnderPrefix(raw, controlPrefix string) bool {
	if raw == "" || controlPrefix == "" {
		return false
	}
	// Check both the raw candidate and up to two percent-decoded forms so
	// encoded slashes, dot segments, or encoded "api"/"v2"/"labs" segments
	// under controlPrefix are caught before Full Web applies no-cache.
	cur := raw
	for pass := range 3 {
		if pass > 0 {
			unescaped, err := url.PathUnescape(cur)
			if err != nil || unescaped == cur {
				break
			}
			cur = unescaped
		}
		if rel, ok := trimControlPrefixRemainder(cur, controlPrefix); ok {
			if relativePathTouchesLabs(rel) {
				return true
			}
		}
	}
	return false
}

func trimControlPrefixRemainder(candidate, controlPrefix string) (string, bool) {
	if !strings.HasPrefix(candidate, controlPrefix) {
		return "", false
	}
	rest := strings.TrimPrefix(candidate, controlPrefix)
	if rest == "" {
		return "", false
	}
	switch rest[0] {
	case '/', '\\':
		return rest, true
	default:
		return "", false
	}
}

func relativePathTouchesLabs(rel string) bool {
	normalized := strings.ReplaceAll(rel, "\\", "/")
	rawSegs := strings.Split(normalized, "/")
	return pathResolutionTouchesLabs(rawSegs, false) || pathResolutionTouchesLabs(rawSegs, true)
}

func pathResolutionTouchesLabs(rawSegs []string, stripMatrix bool) bool {
	stack := make([]string, 0, len(rawSegs))
	for _, raw := range rawSegs {
		seg := raw
		if stripMatrix {
			seg, _, _ = strings.Cut(seg, ";")
		}
		if seg == "" || seg == "." {
			continue
		}
		if seg == ".." {
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
			continue
		}
		stack = append(stack, seg)
		if stackMatchesLabsPrefix(stack) {
			return true
		}
	}
	return false
}

func stackMatchesLabsPrefix(stack []string) bool {
	if len(stack) < 3 {
		return false
	}
	s0, _, _ := strings.Cut(stack[0], ";")
	s1, _, _ := strings.Cut(stack[1], ";")
	s2, _, _ := strings.Cut(stack[2], ";")
	return s0 == "api" && s1 == "v2" && s2 == "labs"
}

// IsCanonicalLabsRequest enforces wire-level and resource-level path
// canonicality before method dispatch or allowlist checks.
//
// Outer controlBasePath may contain characters permitted by ValidControlBasePath
// (including ';'), whereas the post-prefix Labs resource must never contain
// percent-encodings, dot segments, semicolons, backslashes, repeated slashes,
// trailing slashes, spaces, or non-ASCII/control bytes.
func IsCanonicalLabsRequest(r *http.Request, resource string) bool {
	if r == nil || r.URL == nil || resource == "" {
		return false
	}
	if r.URL.Path == "" || r.URL.RawPath != "" || r.URL.Opaque != "" || r.URL.Fragment != "" {
		return false
	}
	if r.URL.EscapedPath() != r.URL.Path {
		return false
	}
	if r.RequestURI != "" {
		if strings.Contains(r.RequestURI, "#") {
			return false
		}
		rawTarget, _, _ := strings.Cut(r.RequestURI, "?")
		if !matchesCanonicalRequestTarget(rawTarget, r.URL) {
			return false
		}
	}
	p := r.URL.Path
	if !strings.HasPrefix(p, "/") || strings.Contains(p, "//") || strings.ContainsAny(p, "\\%?#") {
		return false
	}
	for i := range len(p) {
		if p[i] <= 0x20 || p[i] >= 0x7f {
			return false
		}
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "." || seg == ".." {
			return false
		}
	}

	if resource != "labs" && !strings.HasPrefix(resource, "labs/") {
		return false
	}
	if !strings.HasSuffix(p, "/api/v2/"+resource) && p != "/"+resource {
		return false
	}
	if strings.HasPrefix(resource, "/") || strings.HasSuffix(resource, "/") || strings.Contains(resource, "//") {
		return false
	}
	if strings.ContainsAny(resource, ";\\%?#") {
		return false
	}
	for i := range len(resource) {
		if resource[i] <= 0x20 || resource[i] >= 0x7f {
			return false
		}
	}
	for _, seg := range strings.Split(resource, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

func matchesCanonicalRequestTarget(rawTarget string, u *url.URL) bool {
	if u == nil || rawTarget == "" {
		return false
	}
	if rawTarget == u.Path {
		return true
	}
	if u.Scheme != "" && u.Host != "" {
		prefix := u.Scheme + "://" + u.Host
		if strings.HasPrefix(rawTarget, prefix) {
			return strings.TrimPrefix(rawTarget, prefix) == u.Path
		}
	}
	return false
}

func readJSONBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	if hasUnsupportedContentEncoding(r.Header) {
		closeUnreadBody(w, r)
		writeError(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "unsupported content encoding")
		return nil, false
	}
	contentTypes := r.Header.Values("Content-Type")
	if len(contentTypes) != 1 || !isJSONContentType(contentTypes[0]) {
		closeUnreadBody(w, r)
		writeError(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "Content-Type must be a single application/json header")
		return nil, false
	}
	if r.ContentLength > MaxBodyBytes {
		closeUnreadBody(w, r)
		writeError(w, http.StatusRequestEntityTooLarge, "request_body_too_large", "request body is too large")
		return nil, false
	}
	bodyReader := r.Body
	if bodyReader == nil {
		bodyReader = http.NoBody
	}
	body, err := io.ReadAll(http.MaxBytesReader(requestbody.UnwrapRootResponseWriter(w), bodyReader, MaxBodyBytes))
	if err != nil {
		closeUnreadBody(w, r)
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			writeError(w, http.StatusRequestEntityTooLarge, "request_body_too_large", "request body is too large")
			return nil, false
		}
		writeError(w, http.StatusBadRequest, "invalid_lab_request", "invalid request body")
		return nil, false
	}
	if !utf8.Valid(body) {
		writeError(w, http.StatusBadRequest, "invalid_lab_request", "request body must be valid UTF-8")
		return nil, false
	}
	return body, true
}

func isJSONContentType(raw string) bool {
	if strings.TrimSpace(raw) == "" {
		return false
	}
	mediaType, params, err := mime.ParseMediaType(raw)
	if err != nil || mediaType != "application/json" {
		return false
	}
	for k, v := range params {
		if k != "charset" || !strings.EqualFold(v, "utf-8") {
			return false
		}
	}
	return true
}

func hasUnsupportedContentEncoding(header http.Header) bool {
	if len(header) == 0 {
		return false
	}
	for key, values := range header {
		if strings.EqualFold(key, "Connection") {
			for _, raw := range values {
				for _, part := range strings.Split(raw, ",") {
					if strings.EqualFold(strings.TrimSpace(part), "Content-Encoding") {
						return true
					}
				}
			}
		}
		if strings.EqualFold(key, "Content-Encoding") {
			for _, raw := range values {
				if strings.TrimSpace(raw) != "" {
					return true
				}
			}
		}
	}
	return false
}

// decodeExactJSONObject enforces an exact set of object keys while rejecting
// duplicate keys, unknown keys, null, non-objects, and trailing tokens.
func decodeExactJSONObject(body []byte, allowedKeys ...string) (map[string]json.RawMessage, bool) {
	return decodeJSONObject(body, allowedKeys)
}

func decodeJSONObject(body []byte, required []string, optional ...string) (map[string]json.RawMessage, bool) {
	dec := json.NewDecoder(bytes.NewReader(body))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return nil, false
	}
	allowed := make(map[string]struct{}, len(required)+len(optional))
	for _, k := range required {
		allowed[k] = struct{}{}
	}
	for _, k := range optional {
		allowed[k] = struct{}{}
	}
	out := make(map[string]json.RawMessage, len(allowed))
	for dec.More() {
		keyTok, err := dec.Token()
		key, ok := keyTok.(string)
		if err != nil || !ok {
			return nil, false
		}
		if _, isAllowed := allowed[key]; !isAllowed {
			return nil, false
		}
		if _, dup := out[key]; dup {
			return nil, false
		}
		var val json.RawMessage
		if err := dec.Decode(&val); err != nil {
			return nil, false
		}
		out[key] = val
	}
	endTok, err := dec.Token()
	if err != nil || endTok != json.Delim('}') {
		return nil, false
	}
	for _, k := range required {
		if _, found := out[k]; !found {
			return nil, false
		}
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		return nil, false
	}
	return out, true
}

func parseStrictBool(raw json.RawMessage) (bool, bool) {
	trimmed := bytes.TrimSpace(raw)
	switch string(trimmed) {
	case "true":
		return true, true
	case "false":
		return false, true
	default:
		return false, false
	}
}

func parseStrictUint64(raw json.RawMessage) (uint64, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return 0, false
	}
	for i := range len(trimmed) {
		if trimmed[i] < '0' || trimmed[i] > '9' {
			return 0, false
		}
	}
	// Reject leading zeros on multi-digit integers (not valid JSON numbers).
	if len(trimmed) > 1 && trimmed[0] == '0' {
		return 0, false
	}
	v, err := strconv.ParseUint(string(trimmed), 10, 64)
	if err != nil {
		return 0, false
	}
	return v, true
}

func writeServiceError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, labssvc.ErrUnknownFeature):
		writeError(w, http.StatusNotFound, "lab_feature_not_found", "unknown lab feature")
	case errors.Is(err, labssvc.ErrInvalidConfig):
		var valErr *labssvc.ConfigValidationError
		msg := "invalid lab feature config"
		if errors.As(err, &valErr) && valErr.Message != "" {
			msg = valErr.Message
		}
		writeError(w, http.StatusBadRequest, "invalid_lab_config", msg)
	case errors.Is(err, labssvc.ErrRevisionConflict):
		var conflict *labssvc.RevisionConflictError
		resp := struct {
			Code            string  `json:"code"`
			Message         string  `json:"message"`
			CurrentRevision *uint64 `json:"current_revision,omitempty"`
		}{
			Code:    "lab_revision_conflict",
			Message: "lab feature revision conflict",
		}
		if errors.As(err, &conflict) {
			actual := conflict.Actual
			resp.CurrentRevision = &actual
		}
		writeJSON(w, http.StatusConflict, resp)
	case errors.Is(err, labssvc.ErrFeatureDisabled):
		var disabled *labssvc.FeatureDisabledError
		resp := struct {
			Code    string `json:"code"`
			Message string `json:"message"`
			Reason  string `json:"reason,omitempty"`
		}{
			Code:    labssvc.CodeFeatureDisabled,
			Message: "lab feature is not effective",
		}
		if errors.As(err, &disabled) {
			resp.Message = disabled.Error()
			resp.Reason = disabled.Reason
		}
		writeJSON(w, http.StatusConflict, resp)
	default:
		writeError(w, http.StatusServiceUnavailable, "labs_unavailable", "labs service unavailable")
	}
}

func writeMethodNotAllowed(w http.ResponseWriter, allow string) {
	w.Header().Set("Allow", allow)
	writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}{
		Code:    code,
		Message: message,
	})
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func closeUnreadBody(w http.ResponseWriter, r *http.Request) {
	if w == nil || r == nil || r.Body == nil || r.Body == http.NoBody || (r.ContentLength == 0 && len(r.TransferEncoding) == 0) {
		return
	}
	if !r.ProtoAtLeast(2, 0) {
		w.Header().Set("Connection", "close")
	}
	if rootW := requestbody.UnwrapRootResponseWriter(w); rootW != nil {
		_ = http.NewResponseController(rootW).SetReadDeadline(time.Unix(1, 0))
	}
}
