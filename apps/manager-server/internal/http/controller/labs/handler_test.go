package labs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	labsrepo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/labs"
	sqliterepo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/sqlite"
	labssvc "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/labs"
)

func newTestHandler(t *testing.T, defs ...labssvc.FeatureDefinition) (*Handler, *labssvc.Service) {
	t.Helper()
	db, err := sqliterepo.Open(filepath.Join(t.TempDir(), "manager.sqlite"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	reg, err := labssvc.NewRegistry(defs...)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	svc := labssvc.New(labsrepo.New(db), reg)
	return New(svc), svc
}

func doLabsReq(h *Handler, method, fullPath, resource, contentType, body string) *httptest.ResponseRecorder {
	var reader *strings.Reader
	if body != "" {
		reader = strings.NewReader(body)
	} else {
		reader = strings.NewReader("")
	}
	req := httptest.NewRequest(method, fullPath, reader)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	rec := httptest.NewRecorder()
	h.ServeResource(rec, req, resource)
	return rec
}

func assertNoStore(t *testing.T, rec *httptest.ResponseRecorder, label string) {
	t.Helper()
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("%s: Cache-Control=%q, want no-store", label, got)
	}
}

func TestControllerEmptyExplicitRegistry(t *testing.T) {
	h, _ := newTestHandler(t)
	rec := doLabsReq(h, http.MethodGet, "/ctrl/api/v2/labs", "labs", "", "")
	assertNoStore(t, rec, "GET /labs empty")
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if strings.TrimSpace(rec.Body.String()) != `{"features":[]}` {
		t.Fatalf("unexpected empty list body: %s", rec.Body.String())
	}
}

func TestControllerCoreEndpointsAndCAS(t *testing.T) {
	supported := true
	h, _ := newTestHandler(t, labssvc.FeatureDefinition{
		ID:            "demo_lab",
		Lifecycle:     labssvc.LifecycleExperimental,
		Kind:          labssvc.KindPage,
		DefaultConfig: json.RawMessage(`{"mode":"safe"}`),
		ValidateConfig: func(_ context.Context, raw json.RawMessage) error {
			var cfg struct {
				Mode string `json:"mode"`
			}
			_ = json.Unmarshal(raw, &cfg)
			if cfg.Mode == "forbidden" {
				return errors.New("mode forbidden is not allowed")
			}
			return nil
		},
		CheckSupport: func(_ context.Context) (labssvc.SupportResult, error) {
			if !supported {
				return labssvc.SupportResult{Supported: false, Reason: "disabled by env"}, nil
			}
			return labssvc.SupportResult{Supported: true}, nil
		},
	})

	// 1. GET /labs
	rec := doLabsReq(h, http.MethodGet, "/ctrl/api/v2/labs", "labs", "", "")
	assertNoStore(t, rec, "GET /labs")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /labs status=%d body=%s", rec.Code, rec.Body.String())
	}
	var listResp struct {
		Features []labssvc.FeatureState `json:"features"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if len(listResp.Features) != 1 || listResp.Features[0].ID != "demo_lab" || listResp.Features[0].Enabled || listResp.Features[0].Revision != 0 {
		t.Fatalf("unexpected list response: %+v", listResp.Features)
	}

	// 2. GET /labs/{id}
	rec = doLabsReq(h, http.MethodGet, "/ctrl/api/v2/labs/demo_lab", "labs/demo_lab", "", "")
	assertNoStore(t, rec, "GET /labs/demo_lab")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /labs/demo_lab status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 3. PUT /labs/{id}/enabled (0 -> 1)
	rec = doLabsReq(h, http.MethodPut, "/ctrl/api/v2/labs/demo_lab/enabled", "labs/demo_lab/enabled", "application/json; charset=utf-8", `{"enabled":true,"expected_revision":0}`)
	assertNoStore(t, rec, "PUT enabled")
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT enabled status=%d body=%s", rec.Code, rec.Body.String())
	}
	var st labssvc.FeatureState
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatalf("decode enabled state: %v", err)
	}
	if !st.Enabled || !st.Effective || st.Revision != 1 || string(st.Config) != `{"mode":"safe"}` {
		t.Fatalf("unexpected state after enable: %+v config=%s", st, string(st.Config))
	}

	// 4. Stale PUT /labs/{id}/enabled -> 409 with current_revision=1
	rec = doLabsReq(h, http.MethodPut, "/ctrl/api/v2/labs/demo_lab/enabled", "labs/demo_lab/enabled", "application/json", `{"enabled":false,"expected_revision":0}`)
	assertNoStore(t, rec, "PUT enabled conflict")
	if rec.Code != http.StatusConflict {
		t.Fatalf("stale PUT enabled status=%d want 409 body=%s", rec.Code, rec.Body.String())
	}
	var conflictResp struct {
		Code            string  `json:"code"`
		CurrentRevision *uint64 `json:"current_revision"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &conflictResp); err != nil || conflictResp.Code != "lab_revision_conflict" || conflictResp.CurrentRevision == nil || *conflictResp.CurrentRevision != 1 {
		t.Fatalf("unexpected 409 payload: %s", rec.Body.String())
	}

	// 5. PUT /labs/{id}/config (1 -> 2)
	rec = doLabsReq(h, http.MethodPut, "/ctrl/api/v2/labs/demo_lab/config", "labs/demo_lab/config", "application/json", `{"config":{"mode":"fast","extra":true},"expected_revision":1}`)
	assertNoStore(t, rec, "PUT config")
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT config status=%d body=%s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatalf("decode config state: %v", err)
	}
	if !st.Enabled || st.Revision != 2 || string(st.Config) != `{"mode":"fast","extra":true}` {
		t.Fatalf("unexpected state after config: %+v config=%s", st, string(st.Config))
	}

	// 6. PUT /labs/{id}/config failing validator -> 400 invalid_lab_config
	rec = doLabsReq(h, http.MethodPut, "/ctrl/api/v2/labs/demo_lab/config", "labs/demo_lab/config", "application/json", `{"config":{"mode":"forbidden"},"expected_revision":2}`)
	assertNoStore(t, rec, "PUT config invalid")
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"invalid_lab_config"`) {
		t.Fatalf("expected 400 invalid_lab_config, got status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 7. Unsupported feature keeps enabled=true and effective=false with reason
	supported = false
	rec = doLabsReq(h, http.MethodGet, "/ctrl/api/v2/labs/demo_lab", "labs/demo_lab", "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET unsupported status=%d", rec.Code)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatalf("decode unsupported: %v", err)
	}
	if !st.Enabled || st.Supported || st.Effective || st.Reason != "disabled by env" {
		t.Fatalf("unexpected unsupported state: %+v", st)
	}
}

func TestControllerRejectsUnknownIDMethodsContentTypesBodiesAndNonCanonicalPaths(t *testing.T) {
	h, _ := newTestHandler(t, labssvc.FeatureDefinition{
		ID:        "demo_lab",
		Lifecycle: labssvc.LifecycleBeta,
		Kind:      labssvc.KindEmbedded,
	})

	// Unknown feature IDs -> 404
	for _, tc := range []struct {
		method, path, resource, ct, body string
	}{
		{http.MethodGet, "/ctrl/api/v2/labs/unknown", "labs/unknown", "", ""},
		{http.MethodPut, "/ctrl/api/v2/labs/unknown/enabled", "labs/unknown/enabled", "application/json", `{"enabled":true,"expected_revision":0}`},
		{http.MethodPut, "/ctrl/api/v2/labs/unknown/config", "labs/unknown/config", "application/json", `{"config":{},"expected_revision":0}`},
	} {
		rec := doLabsReq(h, tc.method, tc.path, tc.resource, tc.ct, tc.body)
		assertNoStore(t, rec, tc.method+" "+tc.resource)
		if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), `"lab_feature_not_found"`) {
			t.Fatalf("%s %s: status=%d body=%s, want 404 lab_feature_not_found", tc.method, tc.resource, rec.Code, rec.Body.String())
		}
	}

	// Illegal HTTP methods -> 405 + Allow header
	for _, tc := range []struct {
		method, path, resource, wantAllow string
	}{
		{http.MethodPost, "/ctrl/api/v2/labs", "labs", http.MethodGet},
		{http.MethodDelete, "/ctrl/api/v2/labs/demo_lab", "labs/demo_lab", http.MethodGet},
		{http.MethodGet, "/ctrl/api/v2/labs/demo_lab/enabled", "labs/demo_lab/enabled", http.MethodPut},
		{http.MethodPost, "/ctrl/api/v2/labs/demo_lab/enabled", "labs/demo_lab/enabled", http.MethodPut},
		{http.MethodPatch, "/ctrl/api/v2/labs/demo_lab/config", "labs/demo_lab/config", http.MethodPut},
	} {
		rec := doLabsReq(h, tc.method, tc.path, tc.resource, "application/json", `{}`)
		assertNoStore(t, rec, "405 "+tc.method+" "+tc.resource)
		if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != tc.wantAllow {
			t.Fatalf("%s %s: status=%d allow=%q want 405 allow=%q", tc.method, tc.resource, rec.Code, rec.Header().Get("Allow"), tc.wantAllow)
		}
	}

	// Unsupported Content-Type / Content-Encoding -> 415
	for _, ct := range []string{"", "text/plain", "application/x-www-form-urlencoded", "application/json; charset=iso-8859-1"} {
		rec := doLabsReq(h, http.MethodPut, "/ctrl/api/v2/labs/demo_lab/enabled", "labs/demo_lab/enabled", ct, `{"enabled":true,"expected_revision":0}`)
		assertNoStore(t, rec, "415 ct="+ct)
		if rec.Code != http.StatusUnsupportedMediaType {
			t.Fatalf("ct=%q status=%d want 415", ct, rec.Code)
		}
	}
	reqCE := httptest.NewRequest(http.MethodPut, "/ctrl/api/v2/labs/demo_lab/enabled", strings.NewReader(`{"enabled":true,"expected_revision":0}`))
	reqCE.Header.Set("Content-Type", "application/json")
	reqCE.Header.Set("Content-Encoding", "gzip")
	recCE := httptest.NewRecorder()
	h.ServeResource(recCE, reqCE, "labs/demo_lab/enabled")
	assertNoStore(t, recCE, "415 content-encoding")
	if recCE.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("Content-Encoding gzip: status=%d want 415", recCE.Code)
	}

	// Malformed JSON / unknown field / duplicate key / missing field / wrong types -> 400
	badEnabledBodies := []string{
		``,
		`null`,
		`[]`,
		`{"enabled":true}`,
		`{"expected_revision":0}`,
		`{"enabled":true,"expected_revision":0,"extra":1}`,
		`{"enabled":true,"enabled":false,"expected_revision":0}`,
		`{"enabled":"true","expected_revision":0}`,
		`{"enabled":true,"expected_revision":-1}`,
		`{"enabled":true,"expected_revision":1.0}`,
		`{"enabled":true,"expected_revision":"0"}`,
		`{"enabled":true,"expected_revision":0}{}`,
	}
	for _, body := range badEnabledBodies {
		rec := doLabsReq(h, http.MethodPut, "/ctrl/api/v2/labs/demo_lab/enabled", "labs/demo_lab/enabled", "application/json", body)
		assertNoStore(t, rec, "400 enabled body="+body)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("bad enabled body %q: status=%d want 400 body=%s", body, rec.Code, rec.Body.String())
		}
	}

	badConfigBodies := []string{
		`{"config":null,"expected_revision":0}`,
		`{"config":[],"expected_revision":0}`,
		`{"config":"str","expected_revision":0}`,
		`{"config":{},"expected_revision":0,"unknown":true}`,
		`{"config":{},"expected_revision":-5}`,
	}
	for _, body := range badConfigBodies {
		rec := doLabsReq(h, http.MethodPut, "/ctrl/api/v2/labs/demo_lab/config", "labs/demo_lab/config", "application/json", body)
		assertNoStore(t, rec, "400 config body="+body)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("bad config body %q: status=%d want 400 body=%s", body, rec.Code, rec.Body.String())
		}
	}

	// Oversized body (> MaxBodyBytes) -> 413
	bigVal := strings.Repeat("x", int(MaxBodyBytes)+128)
	bigBody := `{"config":{"blob":"` + bigVal + `"},"expected_revision":0}`
	recBig := doLabsReq(h, http.MethodPut, "/ctrl/api/v2/labs/demo_lab/config", "labs/demo_lab/config", "application/json", bigBody)
	assertNoStore(t, recBig, "413 big body")
	if recBig.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body: status=%d want 413 body=%s", recBig.Code, recBig.Body.String())
	}

	// Non-canonical paths: encoded %2f / %2e, dot segments, semicolons, trailing slashes, double slashes -> 404
	badPaths := []struct {
		rawURI   string
		path     string
		rawPath  string
		resource string
	}{
		{"/ctrl/api/v2/labs/", "/ctrl/api/v2/labs/", "", "labs/"},
		{"/ctrl/api/v2/labs/demo_lab/", "/ctrl/api/v2/labs/demo_lab/", "", "labs/demo_lab/"},
		{"/ctrl/api/v2/labs/demo_lab/enabled/", "/ctrl/api/v2/labs/demo_lab/enabled/", "", "labs/demo_lab/enabled/"},
		{"/ctrl/api/v2/labs//demo_lab", "/ctrl/api/v2/labs//demo_lab", "", "labs//demo_lab"},
		{"/ctrl/api/v2/labs/./demo_lab", "/ctrl/api/v2/labs/./demo_lab", "", "labs/./demo_lab"},
		{"/ctrl/api/v2/labs/../labs/demo_lab", "/ctrl/api/v2/labs/../labs/demo_lab", "", "labs/../labs/demo_lab"},
		{"/ctrl/api/v2/labs/%2e%2e/demo_lab", "/ctrl/api/v2/labs/../demo_lab", "/ctrl/api/v2/labs/%2e%2e/demo_lab", "labs/../demo_lab"},
		{"/ctrl/api/v2/labs/demo_lab%2fenabled", "/ctrl/api/v2/labs/demo_lab/enabled", "/ctrl/api/v2/labs/demo_lab%2fenabled", "labs/demo_lab/enabled"},
		{"/ctrl/api/v2/labs/demo_lab;v=1", "/ctrl/api/v2/labs/demo_lab;v=1", "", "labs/demo_lab;v=1"},
		{"/ctrl/api/v2/labs;v=1", "/ctrl/api/v2/labs;v=1", "", "labs;v=1"},
		{"/ctrl/api/v2/labs/demo_lab/enabled/extra", "/ctrl/api/v2/labs/demo_lab/enabled/extra", "", "labs/demo_lab/enabled/extra"},
		{"/ctrl/api/v2/labs/demo_lab/config/extra", "/ctrl/api/v2/labs/demo_lab/config/extra", "", "labs/demo_lab/config/extra"},
	}
	for _, tc := range badPaths {
		req := &http.Request{
			Method:     http.MethodGet,
			RequestURI: tc.rawURI,
			URL: &url.URL{
				Path:    tc.path,
				RawPath: tc.rawPath,
			},
			Header: make(http.Header),
		}
		rec := httptest.NewRecorder()
		h.ServeResource(rec, req, tc.resource)
		assertNoStore(t, rec, "non-canonical "+tc.rawURI)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("non-canonical %q: status=%d want 404 body=%s", tc.rawURI, rec.Code, rec.Body.String())
		}
	}

	// Semicolon inside controlBasePath itself MUST be allowed when resource is canonical.
	recSemiPrefix := doLabsReq(h, http.MethodGet, "/ctrl;v2/api/v2/labs/demo_lab", "labs/demo_lab", "", "")
	assertNoStore(t, recSemiPrefix, "semicolon controlBasePath")
	if recSemiPrefix.Code != http.StatusOK {
		t.Fatalf("semicolon controlBasePath status=%d want 200 body=%s", recSemiPrefix.Code, recSemiPrefix.Body.String())
	}
}

func TestControllerSubRouteExtensionPointAndRequireEffectiveGate(t *testing.T) {
	supported := true
	h, svc := newTestHandler(t, labssvc.FeatureDefinition{
		ID:        "proxy_directory",
		Lifecycle: labssvc.LifecycleExperimental,
		Kind:      labssvc.KindPage,
		CheckSupport: func(_ context.Context) (labssvc.SupportResult, error) {
			if !supported {
				return labssvc.SupportResult{Supported: false, Reason: "external mode unsupported"}, nil
			}
			return labssvc.SupportResult{Supported: true}, nil
		},
	})

	var calls atomic.Int32
	var lastSubpath string
	if err := h.RegisterSubRoute("proxy_directory", func(w http.ResponseWriter, _ *http.Request, subpath string) {
		calls.Add(1)
		lastSubpath = subpath
		writeJSON(w, http.StatusOK, map[string]string{"subpath": subpath})
	}, true); err != nil {
		t.Fatalf("RegisterSubRoute: %v", err)
	}

	// Duplicate registration rejected.
	if err := h.RegisterSubRoute("proxy_directory", func(http.ResponseWriter, *http.Request, string) {}, true); err == nil {
		t.Fatal("expected error on duplicate sub-route registration")
	}

	// Disabled feature -> 409 lab_feature_disabled, sub-route handler never called.
	rec := doLabsReq(h, http.MethodGet, "/ctrl/api/v2/labs/proxy_directory/entries", "labs/proxy_directory/entries", "", "")
	assertNoStore(t, rec, "subroute disabled")
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"lab_feature_disabled"`) {
		t.Fatalf("disabled subroute: status=%d body=%s want 409 lab_feature_disabled", rec.Code, rec.Body.String())
	}
	if calls.Load() != 0 {
		t.Fatalf("sub-route called while disabled: %d", calls.Load())
	}

	// Enable feature -> sub-route executes with exact canonical subpath.
	if _, err := svc.SetEnabled(context.Background(), "proxy_directory", true, 0); err != nil {
		t.Fatalf("SetEnabled: %v", err)
	}
	rec = doLabsReq(h, http.MethodGet, "/ctrl/api/v2/labs/proxy_directory/entries/p1", "labs/proxy_directory/entries/p1", "", "")
	assertNoStore(t, rec, "subroute effective")
	if rec.Code != http.StatusOK || lastSubpath != "entries/p1" || calls.Load() != 1 {
		t.Fatalf("effective subroute: status=%d subpath=%q calls=%d body=%s", rec.Code, lastSubpath, calls.Load(), rec.Body.String())
	}

	// Enabled=true but supported=false -> 409 lab_feature_disabled with reason.
	supported = false
	rec = doLabsReq(h, http.MethodGet, "/ctrl/api/v2/labs/proxy_directory/entries", "labs/proxy_directory/entries", "", "")
	assertNoStore(t, rec, "subroute unsupported")
	if rec.Code != http.StatusConflict || !bytes.Contains(rec.Body.Bytes(), []byte(`"lab_feature_disabled"`)) || !bytes.Contains(rec.Body.Bytes(), []byte(`"external mode unsupported"`)) {
		t.Fatalf("unsupported subroute: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if calls.Load() != 1 {
		t.Fatalf("sub-route called while unsupported: %d", calls.Load())
	}
}

func TestControllerAmbiguousContentTypeDeepConfigAndLiveHTTPFraming(t *testing.T) {
	h, _ := newTestHandler(t, labssvc.FeatureDefinition{
		ID:        "demo_lab",
		Lifecycle: labssvc.LifecycleExperimental,
		Kind:      labssvc.KindPage,
	})

	// Repeated / conflicting Content-Type headers -> 415.
	for _, values := range [][]string{
		{"application/json", "application/json"},
		{"application/json", "text/plain"},
	} {
		req := httptest.NewRequest(http.MethodPut, "/ctrl/api/v2/labs/demo_lab/enabled", strings.NewReader(`{"enabled":true,"expected_revision":0}`))
		for _, v := range values {
			req.Header.Add("Content-Type", v)
		}
		rec := httptest.NewRecorder()
		h.ServeResource(rec, req, "labs/demo_lab/enabled")
		assertNoStore(t, rec, "ambiguous content-type")
		if rec.Code != http.StatusUnsupportedMediaType {
			t.Fatalf("Content-Type=%v status=%d want 415 body=%s", values, rec.Code, rec.Body.String())
		}
	}

	// Excessively nested config -> 400 invalid_lab_config.
	var deep strings.Builder
	deep.WriteString(`{"config":`)
	for range labsrepo.MaxConfigDepth + 5 {
		deep.WriteString(`{"a":`)
	}
	deep.WriteString(`1`)
	for range labsrepo.MaxConfigDepth + 5 {
		deep.WriteString(`}`)
	}
	deep.WriteString(`,"expected_revision":0}`)
	recDeep := doLabsReq(h, http.MethodPut, "/ctrl/api/v2/labs/demo_lab/config", "labs/demo_lab/config", "application/json", deep.String())
	assertNoStore(t, recDeep, "deep config")
	if recDeep.Code != http.StatusBadRequest || !strings.Contains(recDeep.Body.String(), `"invalid_lab_config"`) {
		t.Fatalf("deep config: status=%d body=%s want 400 invalid_lab_config", recDeep.Code, recDeep.Body.String())
	}

	// Double-encoded path, wire/decoded disagreement, and valid query string.
	doubleEncReq := &http.Request{
		Method:     http.MethodGet,
		RequestURI: "/ctrl/api/v2/labs/%252e%252e/demo_lab",
		URL: &url.URL{
			Path:    "/ctrl/api/v2/labs/%2e%2e/demo_lab",
			RawPath: "/ctrl/api/v2/labs/%252e%252e/demo_lab",
		},
		Header: make(http.Header),
	}
	recDouble := httptest.NewRecorder()
	h.ServeResource(recDouble, doubleEncReq, "labs/%2e%2e/demo_lab")
	assertNoStore(t, recDouble, "double encoded")
	if recDouble.Code != http.StatusNotFound {
		t.Fatalf("double-encoded status=%d want 404", recDouble.Code)
	}

	mismatchReq := &http.Request{
		Method:     http.MethodGet,
		RequestURI: "/ctrl/api/v2/labs/other_lab",
		URL:        &url.URL{Path: "/ctrl/api/v2/labs/demo_lab"},
		Header:     make(http.Header),
	}
	recMismatch := httptest.NewRecorder()
	h.ServeResource(recMismatch, mismatchReq, "labs/demo_lab")
	assertNoStore(t, recMismatch, "wire/decoded mismatch")
	if recMismatch.Code != http.StatusNotFound {
		t.Fatalf("wire/decoded mismatch status=%d want 404", recMismatch.Code)
	}

	recQuery := doLabsReq(h, http.MethodGet, "/ctrl/api/v2/labs/demo_lab?view=detail", "labs/demo_lab", "", "")
	assertNoStore(t, recQuery, "valid query")
	if recQuery.Code != http.StatusOK {
		t.Fatalf("valid query string status=%d want 200 body=%s", recQuery.Code, recQuery.Body.String())
	}

	// Live HTTP server test for streaming/chunked unknown-length oversized body -> 413.
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		res := strings.TrimPrefix(r.URL.Path, "/ctrl/api/v2/")
		h.ServeResource(w, r, res)
	}))
	t.Cleanup(ts.Close)

	// Unknown ContentLength (-1) forces chunked transfer encoding and exercises MaxBytesReader.
	oversized := `{"config":{"blob":"` + strings.Repeat("a", int(MaxBodyBytes)+4096) + `"},"expected_revision":0}`
	streamBody := struct{ *strings.Reader }{strings.NewReader(oversized)}
	liveReq, err := http.NewRequest(http.MethodPut, ts.URL+"/ctrl/api/v2/labs/demo_lab/config", streamBody)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	liveReq.ContentLength = -1
	liveReq.Header.Set("Content-Type", "application/json")
	resp, err := ts.Client().Do(liveReq)
	if err != nil {
		t.Fatalf("live chunked oversized request: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("live chunked oversized status=%d want 413", resp.StatusCode)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-store" {
		t.Fatalf("live chunked oversized Cache-Control=%q want no-store", got)
	}
}

func TestIsNonCanonicalControlRequestDetectsMatrixDotAndTraversalVariants(t *testing.T) {
	const prefix = "/ctrl"
	malformed := []string{
		prefix + "/api/v2/labs/",
		prefix + "/api/v2/labs/demo/",
		prefix + "/api/v2/labs/%2e%2e/operation",
		prefix + "/api/v2/labs/demo%2fenabled",
		prefix + "/api/v2/labs/demo;x=1",
		prefix + "/api/v2/labs;x=1",
		prefix + "/api/v2/%6cabs",
		prefix + "/api/v2/foo/../labs",
		prefix + "/api//v2/labs",
		prefix + "//api/v2/labs",
		prefix + "/api/./v2/labs",
		prefix + "/api/.;x=1/v2/labs",
		prefix + "/api;x=1/v2/labs",
		prefix + "/%61pi/v2/labs",
		prefix + "/api/%762/labs",
		prefix + "/api/v2//labs",
		prefix + "/foo/../api/v2/labs",
		prefix + "/api/v2/..;x=1/../labs",
		prefix + "/api/v2/foo/..;x=1/labs",
		prefix + "/api/../api/v2/labs/../operation",
	}
	for _, rawTarget := range malformed {
		req := httptest.NewRequest(http.MethodGet, rawTarget, nil)
		if !IsNonCanonicalControlRequest(req, prefix) {
			t.Fatalf("IsNonCanonicalControlRequest(%q) = false, want true", rawTarget)
		}
	}

	allowedOrUnrelated := []string{
		prefix + "/api/v2/labs",
		prefix + "/api/v2/labs/demo",
		prefix + "/api/v2/labs/demo/enabled",
		prefix + "/api/v2/labs/demo/config",
		prefix + "/api/v2/other/labs",
		prefix + "/api/v1/labs",
		prefix + "/assets/labs.js",
	}
	for _, rawTarget := range allowedOrUnrelated {
		req := httptest.NewRequest(http.MethodGet, rawTarget, nil)
		if IsNonCanonicalControlRequest(req, prefix) {
			t.Fatalf("IsNonCanonicalControlRequest(%q) = true, want false", rawTarget)
		}
	}
}
