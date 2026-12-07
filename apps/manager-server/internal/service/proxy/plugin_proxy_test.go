package proxy

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/config"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/bootstrap"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/freshstore"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/sqlite"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/security"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/freshstrategy"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/managerconfig"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/store"
)

// pluginProxyFixture wires a completed managed installation whose saved CPA
// management key is known to the test, so every assertion can prove whether the
// saved key did or did not reach the upstream.
type pluginProxyFixture struct {
	service *Service
	// upstreamAuthorizations records the Authorization header of every upstream
	// request in order.
	upstreamAuthorizations *[]string
	upstreamPaths          *[]string
}

func newPluginProxyFixture(t *testing.T, handler http.HandlerFunc) pluginProxyFixture {
	t.Helper()
	const managementKey = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	authorizations := &[]string{}
	paths := &[]string{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*authorizations = append(*authorizations, r.Header.Get("Authorization"))
		*paths = append(*paths, r.URL.Path)
		handler(w, r)
	}))
	t.Cleanup(upstream.Close)
	baseURL := strings.TrimRight(upstream.URL, "/")

	path := filepath.Join(t.TempDir(), "manager.sqlite")
	db, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	fresh := freshstore.New(db)
	id := bootstrap.FreshIdentity{AdmissionID: "admission", InstallationID: "installation", Generation: "generation", OperationID: "operation", DatabasePath: path}
	admin, err := security.NewAdminCredential("Cpamp_Plugin_Isolation_Admin_518204", "host")
	if err != nil {
		t.Fatal(err)
	}
	record, err := fresh.Create(context.Background(), id, &admin)
	if err != nil {
		t.Fatal(err)
	}
	protector, err := security.NewProtector([]byte("plugin isolation data key"))
	if err != nil {
		t.Fatal(err)
	}
	ciphertext, err := protector.ProtectString(managementKey)
	if err != nil {
		t.Fatal(err)
	}
	checkpoint := bootstrap.FreshStrategyCheckpoint{Strategy: bootstrap.NewManaged, Stage: "committed", TargetIdentity: "runtime", TargetGeneration: 7, TargetArtifactID: "sha256:" + strings.Repeat("b", 64), DestinationConnectionIdentity: freshstrategy.ManagedDestinationIdentity(baseURL)}
	pending, err := fresh.Update(context.Background(), id, record.Operation.Revision, func(r *freshstore.Record) error {
		r.Operation.Strategy = checkpoint
		r.Connection = &model.ManagerCPAConnectionConfig{CPABaseURL: baseURL, ManagementKey: ciphertext}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = fresh.Update(context.Background(), id, pending.Operation.Revision, func(r *freshstore.Record) error {
		r.Operation.Routing.OperationID = id.OperationID
		r.Operation.Routing.Revision = 1
		r.Operation.Routing.Target = "/console"
		r.Operation.Routing.InferenceTarget = "/access-api"
		r.Operation.Routing.Stage = bootstrap.PrefixCommitted
		r.Operation.Routing.Committed = true
		r.Operation.Routing.InferenceCommitted = true
		r.Operation.ProductComplete = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	st := store.New(db, protector)
	return pluginProxyFixture{
		service:                New(managerconfig.New(config.Config{}, st, nil), st),
		upstreamAuthorizations: authorizations,
		upstreamPaths:          paths,
	}
}

func sandboxResourceRequest(method, target string) *http.Request {
	request := httptest.NewRequest(method, target, nil)
	request.Header.Set("Sec-Fetch-Site", "same-origin")
	request.Header.Set("Sec-Fetch-Dest", "iframe")
	return request
}

func writeProxyError(w http.ResponseWriter, status int, err error) {
	http.Error(w, err.Error(), status)
}

// The v1.11.11 invariant: an unauthenticated caller never receives the saved CPA
// management key. The caller-auth branch must forward the caller's own (absent)
// authorization rather than substituting the stored credential.
func TestPluginResourceCallerAuthNeverUsesSavedKey(t *testing.T) {
	const savedKey = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	fixture := newPluginProxyFixture(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	request := sandboxResourceRequest(http.MethodGet, "/v0/resource/plugins/demo/index.html")
	recorder := httptest.NewRecorder()
	fixture.service.ProxyPluginResourceWithCallerAuth(recorder, request, writeProxyError)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d body=%q", recorder.Code, recorder.Body.String())
	}
	if len(*fixture.upstreamAuthorizations) != 1 {
		t.Fatalf("upstream calls = %d, want 1", len(*fixture.upstreamAuthorizations))
	}
	forwarded := (*fixture.upstreamAuthorizations)[0]
	if strings.Contains(forwarded, savedKey) {
		t.Fatal("caller-auth resource forwarded the SAVED CPA management key")
	}
	if forwarded != "" {
		t.Fatalf("caller-auth resource invented an authorization: %q", forwarded)
	}
}

// The authenticated admin branch must still use the saved key: that is the whole
// point of the Manager holding it, and the contrast proves the test above
// distinguishes the two branches rather than observing an absent header twice.
func TestPluginResourceAdminAuthUsesSavedKey(t *testing.T) {
	const savedKey = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	fixture := newPluginProxyFixture(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	request := sandboxResourceRequest(http.MethodGet, "/v0/resource/plugins/demo/index.html")
	recorder := httptest.NewRecorder()
	fixture.service.ProxyPluginResource(recorder, request, writeProxyError)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d body=%q", recorder.Code, recorder.Body.String())
	}
	if got := (*fixture.upstreamAuthorizations)[0]; got != "Bearer "+savedKey {
		t.Fatalf("admin resource authorization = %q, want saved key", got)
	}
}

func TestPluginResourceAdmissionRejects(t *testing.T) {
	fixture := newPluginProxyFixture(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	cases := []struct {
		name   string
		method string
		target string
		header map[string]string
		want   int
	}{
		{"no fetch metadata", http.MethodGet, "/v0/resource/plugins/demo/index.html", nil, http.StatusForbidden},
		{"admin script load", http.MethodGet, "/v0/resource/plugins/demo/index.html", map[string]string{"Sec-Fetch-Site": "same-origin", "Sec-Fetch-Dest": "script"}, http.StatusForbidden},
		{"worker load", http.MethodGet, "/v0/resource/plugins/demo/page.js", map[string]string{"Sec-Fetch-Site": "same-origin", "Sec-Fetch-Dest": "worker"}, http.StatusForbidden},
		{"outside namespace", http.MethodGet, "/v0/management/config", map[string]string{"Sec-Fetch-Site": "same-origin", "Sec-Fetch-Dest": "iframe"}, http.StatusNotFound},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			request := httptest.NewRequest(testCase.method, testCase.target, nil)
			for name, value := range testCase.header {
				request.Header.Set(name, value)
			}
			recorder := httptest.NewRecorder()
			fixture.service.ProxyPluginResourceWithCallerAuth(recorder, request, writeProxyError)
			if recorder.Code != testCase.want {
				t.Fatalf("status = %d, want %d", recorder.Code, testCase.want)
			}
			if len(*fixture.upstreamAuthorizations) != 0 {
				t.Fatalf("rejected request reached upstream %d times", len(*fixture.upstreamAuthorizations))
			}
		})
	}
}

// A query string is part of a plugin's own resource contract and must be
// preserved, while the response still carries the sandbox contract.
func TestPluginResourcePreservesQueryAndSandboxHeaders(t *testing.T) {
	fixture := newPluginProxyFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "v=7" {
			t.Errorf("upstream query = %q", r.URL.RawQuery)
		}
		w.Header().Set("Content-Security-Policy", "sandbox allow-same-origin")
		w.Header().Set("Set-Cookie", "planted=1; Path=/")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("body"))
	})
	request := sandboxResourceRequest(http.MethodGet, "/v0/resource/plugins/demo/index.html?v=7")
	recorder := httptest.NewRecorder()
	fixture.service.ProxyPluginResourceWithCallerAuth(recorder, request, writeProxyError)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d body=%q", recorder.Code, recorder.Body.String())
	}
	header := recorder.Header()
	if got := header.Get("Content-Security-Policy"); got != pluginResourceSandboxCSP {
		t.Fatalf("policy = %q", got)
	}
	if cookies := header.Values("Set-Cookie"); len(cookies) != 0 {
		t.Fatalf("plugin Set-Cookie survived: %v", cookies)
	}
	if got := header.Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("nosniff = %q", got)
	}
	if got := header.Get("Access-Control-Allow-Origin"); got != "*" {
		t.Fatalf("allow-origin = %q", got)
	}
}

// A redirect that leaves the plugin's own prefix must fail the request instead
// of handing the sandbox a Location pointing at the Console or another plugin.
func TestPluginResourceRejectsRedirectOutsidePrefix(t *testing.T) {
	fixture := newPluginProxyFixture(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "/console/")
		w.WriteHeader(http.StatusFound)
	})
	request := sandboxResourceRequest(http.MethodGet, "/v0/resource/plugins/demo/index.html")
	recorder := httptest.NewRecorder()
	fixture.service.ProxyPluginResourceWithCallerAuth(recorder, request, writeProxyError)
	if recorder.Code == http.StatusFound {
		t.Fatalf("redirect escaped the plugin prefix: %d", recorder.Code)
	}
	if got := recorder.Header().Get("Location"); got != "" {
		t.Fatalf("escaped Location leaked: %q", got)
	}
}

func TestPluginResourceAllowsRedirectWithinPlugin(t *testing.T) {
	fixture := newPluginProxyFixture(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "/v0/resource/plugins/demo/next.html")
		w.WriteHeader(http.StatusFound)
	})
	request := sandboxResourceRequest(http.MethodGet, "/v0/resource/plugins/demo/index.html")
	recorder := httptest.NewRecorder()
	fixture.service.ProxyPluginResourceWithCallerAuth(recorder, request, writeProxyError)
	if recorder.Code != http.StatusFound {
		t.Fatalf("status = %d body=%q", recorder.Code, recorder.Body.String())
	}
	if got := recorder.Header().Get("Location"); got != "/v0/resource/plugins/demo/next.html" {
		t.Fatalf("location = %q", got)
	}
}

func TestPluginManagementAndModelListStripUpstreamCORSHeaders(t *testing.T) {
	fixture := newPluginProxyFixture(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "*")
		w.Header().Set("Access-Control-Allow-Credentials", "true")
		w.Header().Set("Access-Control-Max-Age", "600")
		w.Header().Set("Access-Control-Expose-Headers", "ETag")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	})

	for _, tc := range []struct {
		name string
		run  func(*httptest.ResponseRecorder)
	}{
		{
			name: "plugin management admin auth",
			run: func(rr *httptest.ResponseRecorder) {
				req := httptest.NewRequest(http.MethodGet, "/v0/management/codex-invite/status", nil)
				fixture.service.ProxyPluginManagement(rr, req, writeProxyError)
			},
		},
		{
			name: "plugin management caller auth",
			run: func(rr *httptest.ResponseRecorder) {
				req := httptest.NewRequest(http.MethodGet, "/v0/management/codex-invite/status", nil)
				req.Header.Set("Authorization", "Bearer caller-plugin-token")
				fixture.service.ProxyPluginManagementWithCallerAuth(rr, req, writeProxyError)
			},
		},
		{
			name: "model list",
			run: func(rr *httptest.ResponseRecorder) {
				req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
				fixture.service.ProxyModelList(rr, req, writeProxyError, func(w http.ResponseWriter) {
					http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				})
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			tc.run(recorder)
			if recorder.Code != http.StatusOK {
				t.Fatalf("status = %d body=%q", recorder.Code, recorder.Body.String())
			}
			for _, headerName := range []string{
				"Access-Control-Allow-Origin",
				"Access-Control-Allow-Methods",
				"Access-Control-Allow-Headers",
				"Access-Control-Allow-Credentials",
				"Access-Control-Max-Age",
				"Access-Control-Expose-Headers",
			} {
				if got := recorder.Header().Values(headerName); len(got) != 0 {
					t.Fatalf("upstream %s survived: %#v", headerName, got)
				}
			}
		})
	}
}

func TestPluginResourceNonSecureHTTPProxyStripsRefererAndCookies(t *testing.T) {
	type observedUpstream struct {
		referer       string
		cookie        string
		cookie2       string
		authorization string
	}
	var observed []observedUpstream
	fixture := newPluginProxyFixture(t, func(w http.ResponseWriter, r *http.Request) {
		observed = append(observed, observedUpstream{
			referer:       r.Header.Get("Referer"),
			cookie:        r.Header.Get("Cookie"),
			cookie2:       r.Header.Get("Cookie2"),
			authorization: r.Header.Get("Authorization"),
		})
		w.Header().Set("Content-Type", "image/svg+xml")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("<svg/>"))
	})

	// 1. Explicit non-secure HTTP CPAMP_PUBLIC_ORIGIN admits same-origin Console
	// <img> while stripping Referer, Cookie, and Cookie2 before forwarding to CPA.
	fixture.service.SetPublicOrigin("http://nas.local:18317")
	imgReq := httptest.NewRequest(http.MethodGet, "http://nas.local:18317/v0/resource/plugins/demo/logo.svg", nil)
	imgReq.Header.Set("Referer", "http://nas.local:18317/secret-control-prefix/plugins")
	imgReq.Header.Set("Accept", "image/avif,image/webp,image/apng,image/svg+xml,image/*,*/*;q=0.8")
	imgReq.Header.Set("Cookie", "edge_session=secret")
	imgReq.Header.Set("Cookie2", `$Version="1"`)
	imgRec := httptest.NewRecorder()
	fixture.service.ProxyPluginResourceWithCallerAuth(imgRec, imgReq, writeProxyError)
	if imgRec.Code != http.StatusOK {
		t.Fatalf("LAN HTTP image status = %d, body = %q", imgRec.Code, imgRec.Body.String())
	}
	if got := imgRec.Header().Get("Content-Security-Policy"); got != pluginResourceSandboxCSP {
		t.Fatalf("CSP = %q, want %q", got, pluginResourceSandboxCSP)
	}
	if got := imgRec.Header().Get("Referrer-Policy"); got != "no-referrer" {
		t.Fatalf("Referrer-Policy = %q, want no-referrer", got)
	}
	if got := imgRec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q, want nosniff", got)
	}
	if len(observed) != 1 {
		t.Fatalf("upstream calls = %d, want 1", len(observed))
	}
	if observed[0].referer != "" {
		t.Fatalf("upstream received Referer %q, want stripped", observed[0].referer)
	}
	if observed[0].cookie != "" || observed[0].cookie2 != "" {
		t.Fatalf("upstream received cookies: Cookie=%q Cookie2=%q", observed[0].cookie, observed[0].cookie2)
	}
	if observed[0].authorization != "" {
		t.Fatalf("upstream received Authorization %q on caller-auth path", observed[0].authorization)
	}

	// 2. Same-origin Console <script> request on the same LAN HTTP origin is rejected.
	scriptReq := httptest.NewRequest(http.MethodGet, "http://nas.local:18317/v0/resource/plugins/demo/app.js", nil)
	scriptReq.Header.Set("Referer", "http://nas.local:18317/secret-control-prefix/plugins")
	scriptReq.Header.Set("Accept", "*/*")
	scriptRec := httptest.NewRecorder()
	fixture.service.ProxyPluginResourceWithCallerAuth(scriptRec, scriptReq, writeProxyError)
	if scriptRec.Code != http.StatusForbidden {
		t.Fatalf("same-origin script status = %d, want 403", scriptRec.Code)
	}
	if len(observed) != 1 {
		t.Fatalf("rejected script request reached upstream: %d", len(observed))
	}

	// 3. Rebinding Host mismatch is rejected.
	rebindReq := httptest.NewRequest(http.MethodGet, "http://rebind.external.example:18317/v0/resource/plugins/demo/index.html", nil)
	rebindReq.Header.Set("Accept", "text/html,application/xhtml+xml,*/*;q=0.8")
	rebindRec := httptest.NewRecorder()
	fixture.service.ProxyPluginResourceWithCallerAuth(rebindRec, rebindReq, writeProxyError)
	if rebindRec.Code != http.StatusForbidden {
		t.Fatalf("rebinding host status = %d, want 403", rebindRec.Code)
	}

	// 4. Configured HTTPS public origin keeps missing Sec-Fetch-Site fail-closed even over LAN IP Host.
	fixture.service.SetPublicOrigin("https://cpamp.example.com")
	httpsReq := httptest.NewRequest(http.MethodGet, "http://192.168.1.50:18317/v0/resource/plugins/demo/index.html", nil)
	httpsReq.Header.Set("Accept", "text/html,application/xhtml+xml,*/*;q=0.8")
	httpsRec := httptest.NewRecorder()
	fixture.service.ProxyPluginResourceWithCallerAuth(httpsRec, httpsReq, writeProxyError)
	if httpsRec.Code != http.StatusForbidden {
		t.Fatalf("HTTPS-configured missing Sec-Fetch-Site status = %d, want 403", httpsRec.Code)
	}
	if len(observed) != 1 {
		t.Fatalf("rejected requests reached upstream: %d", len(observed))
	}
}
