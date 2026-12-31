package labs

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	labsrepo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/labs"
	sqliterepo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/sqlite"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/security"
	labssvc "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/labs"
)

func proxyControllerFixture(t *testing.T, withProtector bool) (*Handler, labsrepo.Repository, *labssvc.Service) {
	t.Helper()
	db, err := sqliterepo.Open(filepath.Join(t.TempDir(), "manager.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	var protector *security.Protector
	if withProtector {
		protector, err = security.NewProtector([]byte("proxy-controller-test-fixture"))
		if err != nil {
			t.Fatal(err)
		}
	}
	repo := labsrepo.New(db)
	svc := labssvc.New(repo, nil)
	h := New(svc)
	if err := h.RegisterProxyDirectory(labssvc.NewProxyDirectory(labsrepo.NewProxyDirectory(db), protector)); err != nil {
		t.Fatal(err)
	}
	return h, repo, svc
}

const proxyDirectoryItemsResource = "labs/proxy-directory/items"

func proxyControllerReq(h *Handler, method, resource, body string) *httptest.ResponseRecorder {
	contentType := ""
	if body != "" {
		contentType = "application/json"
	}
	return doLabsReq(h, method, "/ctrl/api/v2/"+resource, resource, contentType, body)
}

func proxyRequestBody(rawURL string, enabled bool, revision uint64) string {
	return fmt.Sprintf(`{"name":"sample","proxy_url":%q,"enabled":%t,"tags":["us"],"note":"","fallback_group":"","expected_revision":%d}`, rawURL, enabled, revision)
}

func assertProxyResponse(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	assertNoStore(t, rec, "proxy directory")
	if rec.Code != status || code != "" && !strings.Contains(rec.Body.String(), `"code":"`+code+`"`) {
		t.Fatalf("expected %d %q, got %d %s", status, code, rec.Code, rec.Body.String())
	}
}

func TestProxyDirectoryControllerGateCRUDAndRevocations(t *testing.T) {
	h, _, _ := proxyControllerFixture(t, true)
	const credentials = "http://fixture-user:fixture-secret@169.254.169.254:8080"
	request := func(method, resource, body string) *httptest.ResponseRecorder {
		return proxyControllerReq(h, method, resource, body)
	}
	for _, tc := range []struct{ method, path, body string }{
		{"GET", "", ""}, {"POST", "", proxyRequestBody(credentials, true, 0)},
		{"PUT", "/00000000000000000000000000000001", proxyRequestBody(credentials, true, 0)},
		{"DELETE", "/00000000000000000000000000000001", `{"expected_revision":0}`},
		{"POST", "/00000000000000000000000000000001/resolve", "{}"},
		{"POST", "/00000000000000000000000000000001/test", "{}"},
	} {
		assertProxyResponse(t, request(tc.method, proxyDirectoryItemsResource+tc.path, tc.body), 409, "lab_feature_disabled")
	}
	assertProxyResponse(t, request("PUT", "labs/proxy_directory/enabled", `{"enabled":true,"expected_revision":0}`), 200, "")
	assertProxyResponse(t, request("GET", "labs/proxy_directory/items", ""), 404, "not_found")
	assertProxyResponse(t, request("PUT", "labs/proxy-directory/enabled", `{"enabled":false,"expected_revision":1}`), 404, "lab_feature_not_found")
	assertProxyResponse(t, request("PUT", "labs/proxy_directory/config", `{"config":{"password":"fixture-secret"},"expected_revision":1}`), 400, "invalid_lab_config")
	empty := request("GET", proxyDirectoryItemsResource, "")
	assertProxyResponse(t, empty, 200, "")
	if strings.TrimSpace(empty.Body.String()) != `{"revision":0,"items":[]}` {
		t.Fatalf("unexpected empty view: %s", empty.Body.String())
	}
	created := request("POST", proxyDirectoryItemsResource, proxyRequestBody(credentials, true, 0))
	assertProxyResponse(t, created, 201, "")
	var view labssvc.ProxyDirectoryView
	if json.Unmarshal(created.Body.Bytes(), &view) != nil || view.Revision != 1 || len(view.Items) != 1 {
		t.Fatal("missing created entry")
	}
	item := view.Items[0]
	path := proxyDirectoryItemsResource + "/" + item.ID
	for _, rec := range []*httptest.ResponseRecorder{created, request("GET", proxyDirectoryItemsResource, "")} {
		if strings.Contains(rec.Body.String(), "fixture-user") || strings.Contains(rec.Body.String(), "fixture-secret") || strings.Contains(rec.Body.String(), "enc:v1:") ||
			!item.HasCredentials || item.GlobalCompatible || item.DisplayURL != "http://169.254.169.254:8080" || item.Port != 8080 {
			t.Fatal("CRUD projection leaked credentials")
		}
	}
	for _, rec := range []*httptest.ResponseRecorder{
		request("POST", proxyDirectoryItemsResource, proxyRequestBody(credentials, true, 0)),
		request("PUT", path, proxyRequestBody(credentials, true, 0)),
		request("DELETE", path, `{"expected_revision":0}`),
	} {
		assertProxyResponse(t, rec, 409, "lab_revision_conflict")
		if !strings.Contains(rec.Body.String(), `"current_revision":1`) || strings.Contains(rec.Body.String(), "fixture-secret") {
			t.Fatal("conflict did not return a sanitized current revision")
		}
	}
	resolved := request("POST", path+"/resolve", "{}")
	assertProxyResponse(t, resolved, 200, "")
	if strings.TrimSpace(resolved.Body.String()) != `{"proxy_url":"`+credentials+`"}` {
		t.Fatal("resolve did not return the expected one-time credentials value")
	}
	probe := request("POST", path+"/test", "")
	assertProxyResponse(t, probe, 200, "")
	if !strings.Contains(probe.Body.String(), `"error_code":"destination_blocked"`) || strings.Contains(probe.Body.String(), "fixture-secret") {
		t.Fatal("local destination did not produce a bounded probe result")
	}
	assertProxyResponse(t, request("PUT", path, proxyRequestBody("http://169.254.169.254:8080", false, 1)), 200, "")
	assertProxyResponse(t, request("POST", path+"/resolve", ""), 409, "proxy_directory_item_disabled")
	assertProxyResponse(t, request("POST", path+"/test", ""), 409, "proxy_directory_item_disabled")
	assertProxyResponse(t, request("PUT", "labs/proxy_directory/enabled", `{"enabled":false,"expected_revision":1}`), 200, "")
	assertProxyResponse(t, request("POST", path+"/resolve", ""), 409, "lab_feature_disabled")
	assertProxyResponse(t, request("PUT", "labs/proxy_directory/enabled", `{"enabled":true,"expected_revision":2}`), 200, "")
	assertProxyResponse(t, request("DELETE", path, `{"expected_revision":2}`), 200, "")
	assertProxyResponse(t, request("POST", path+"/resolve", ""), 404, "proxy_directory_item_not_found")
}

func TestProxyDirectoryAcceptsFramedEmptyBody(t *testing.T) {
	h, _, svc := proxyControllerFixture(t, true)
	if _, err := svc.SetEnabled(t.Context(), labssvc.ProxyDirectoryFeatureID, true, 0); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		method, resource string
		status           int
		code             string
	}{
		{"GET", proxyDirectoryItemsResource, 200, ""},
		{"POST", proxyDirectoryItemsResource + "/00000000000000000000000000000001/resolve", 404, "proxy_directory_item_not_found"},
		{"POST", proxyDirectoryItemsResource + "/00000000000000000000000000000001/test", 404, "proxy_directory_item_not_found"},
	} {
		req := httptest.NewRequest(tc.method, "/ctrl/api/v2/"+tc.resource, nil)
		req.Body = io.NopCloser(strings.NewReader(""))
		rec := httptest.NewRecorder()
		h.ServeResource(rec, req, tc.resource)
		assertProxyResponse(t, rec, tc.status, tc.code)
	}
}

func TestProxyDirectoryControllerStrictRequestsAndNoProtector(t *testing.T) {
	h, repo, svc := proxyControllerFixture(t, false)
	if _, err := svc.SetEnabled(t.Context(), labssvc.ProxyDirectoryFeatureID, true, 0); err != nil {
		t.Fatal(err)
	}
	const secretURL = "http://fixture-user:secret-password@proxy.example:8080"
	valid := proxyRequestBody(secretURL, true, 0)
	assertProxyResponse(t, proxyControllerReq(h, "POST", proxyDirectoryItemsResource, valid), 503, "proxy_directory_credentials_unavailable")
	for _, body := range []string{
		strings.Replace(valid, `"expected_revision":0`, `"expected_revision":null`, 1),
		strings.Replace(valid, `"expected_revision":0`, `"expected_revision":1.0`, 1),
		strings.Replace(valid, `"expected_revision":0`, `"expected_revision":0,"expected_revision":0`, 1),
		strings.Replace(valid, `,"expected_revision":0`, "", 1),
		strings.Replace(valid, `"note":""`, `"note":null`, 1),
		strings.Replace(valid, `"note":""`, `"note":"","clear_credentials":null`, 1),
		strings.Replace(valid, `"name":"sample"`, `"name":"sample","Name":"secret"`, 1),
		valid + " {}",
	} {
		rec := proxyControllerReq(h, "POST", proxyDirectoryItemsResource, body)
		assertProxyResponse(t, rec, 400, "invalid_lab_request")
		if strings.Contains(rec.Body.String(), "secret-password") {
			t.Fatal("invalid payload error echoed untrusted body")
		}
	}
	assertProxyResponse(t, doLabsReq(h, "POST", "/ctrl/api/v2/"+proxyDirectoryItemsResource, proxyDirectoryItemsResource, "text/plain", valid), 415, "unsupported_media_type")
	assertProxyResponse(t, proxyControllerReq(h, "POST", proxyDirectoryItemsResource, strings.Repeat(" ", int(MaxBodyBytes)+1)), 413, "request_body_too_large")
	assertProxyResponse(t, proxyControllerReq(h, "DELETE", proxyDirectoryItemsResource, ""), 405, "method_not_allowed")
	for _, path := range []string{"/not-valid/test", "/00000000000000000000000000000001/unknown", "/00000000000000000000000000000001/resolve/extra"} {
		assertProxyResponse(t, proxyControllerReq(h, "POST", proxyDirectoryItemsResource+path, ""), 404, "not_found")
	}
	for _, path := range []string{"/", "//item/resolve", "/%2e%2e/resolve", "/00000000000000000000000000000001/te%73t", "/00000000000000000000000000000001;param/resolve"} {
		full := "/ctrl/api/v2/" + proxyDirectoryItemsResource + path
		req := httptest.NewRequest("POST", full, nil)
		rec := httptest.NewRecorder()
		h.ServeResource(rec, req, strings.TrimPrefix(req.URL.Path, "/ctrl/api/v2/"))
		assertProxyResponse(t, rec, 404, "not_found")
	}
	badConfig := json.RawMessage(`{"password":"unexpected-config-secret"}`)
	if _, err := repo.SetConfig(t.Context(), labssvc.ProxyDirectoryFeatureID, badConfig, 1); err != nil {
		t.Fatal(err)
	}
	rec := proxyControllerReq(h, "GET", "labs/proxy_directory", "")
	assertProxyResponse(t, rec, 200, "")
	if strings.Contains(rec.Body.String(), "unexpected-config-secret") || !strings.Contains(rec.Body.String(), `"effective":false`) {
		t.Fatal("unexpected config was exposed or kept the directory effective")
	}
	assertProxyResponse(t, proxyControllerReq(h, "GET", proxyDirectoryItemsResource, ""), 409, "lab_feature_disabled")
}
