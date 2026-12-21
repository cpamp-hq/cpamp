package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/seakee/cpa-manager-plus/apps/ingress/internal/ingress"
)

func TestLoadConfigDefaults(t *testing.T) {
	t.Parallel()
	cfg, err := loadConfig(func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	if cfg.addr != defaultAddr || cfg.managerURL.String() != defaultManagerURL || cfg.gatewayURL.String() != defaultGatewayURL || cfg.shutdownTimeout != defaultShutdownTimeout {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}
}

func TestLoadConfigShutdownTimeout(t *testing.T) {
	t.Parallel()
	cfg, err := loadConfig(func(key string) string {
		if key == "CPAMP_INGRESS_SHUTDOWN_TIMEOUT" {
			return "90s"
		}
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.shutdownTimeout != 90*time.Second {
		t.Fatalf("shutdownTimeout = %v, want 90s", cfg.shutdownTimeout)
	}
	for _, invalid := range []string{"0s", "-5s", "invalid"} {
		_, err := loadConfig(func(key string) string {
			if key == "CPAMP_INGRESS_SHUTDOWN_TIMEOUT" {
				return invalid
			}
			return ""
		})
		if err == nil {
			t.Fatalf("loadConfig(%q) succeeded", invalid)
		}
	}
}

func TestLoadConfigTrafficGovernanceEnvVars(t *testing.T) {
	t.Parallel()

	t.Run("defaults are empty and zero", func(t *testing.T) {
		cfg, err := loadConfig(func(string) string { return "" })
		if err != nil {
			t.Fatalf("loadConfig defaults failed: %v", err)
		}
		if len(cfg.trustedProxies) != 0 || !cfg.defaultGlobalTraffic.IsZero() {
			t.Fatalf("unexpected non-zero defaults: proxies=%v traffic=%+v", cfg.trustedProxies, cfg.defaultGlobalTraffic)
		}
	})

	t.Run("parses valid trusted proxies and global traffic limits", func(t *testing.T) {
		env := map[string]string{
			"CPAMP_TRUSTED_PROXIES":       " 10.0.0.0/8 , 127.0.0.1 , fd00::/8 ",
			"CPAMP_GLOBAL_MAX_CONCURRENT": "256",
			"CPAMP_GLOBAL_MAX_BODY_BYTES": "1048576",
			"CPAMP_INVALID_KEY_RPM":       "60",
			"CPAMP_INVALID_KEY_BURST":     "10",
		}
		cfg, err := loadConfig(func(k string) string { return env[k] })
		if err != nil {
			t.Fatalf("loadConfig valid governance env failed: %v", err)
		}
		if len(cfg.trustedProxies) != 3 || cfg.trustedProxies[0] != "10.0.0.0/8" || cfg.trustedProxies[1] != "127.0.0.1" || cfg.trustedProxies[2] != "fd00::/8" {
			t.Fatalf("unexpected trustedProxies: %#v", cfg.trustedProxies)
		}
		want := ingress.GlobalTrafficLimits{
			MaxConcurrentRequests: 256,
			MaxRequestBodyBytes:   1048576,
			InvalidKeyRPM:         60,
			InvalidKeyBurst:       10,
		}
		if cfg.defaultGlobalTraffic != want {
			t.Fatalf("defaultGlobalTraffic = %+v, want %+v", cfg.defaultGlobalTraffic, want)
		}
	})

	t.Run("rejects invalid env values at startup", func(t *testing.T) {
		invalidEnvs := []struct {
			name string
			env  map[string]string
		}{
			{"invalid CIDR", map[string]string{"CPAMP_TRUSTED_PROXIES": "10.0.0.0/99"}},
			{"invalid hostname in proxies", map[string]string{"CPAMP_TRUSTED_PROXIES": "proxy.local"}},
			{"empty segment in proxies", map[string]string{"CPAMP_TRUSTED_PROXIES": "127.0.0.1, ,10.0.0.1"}},
			{"proxy with port", map[string]string{"CPAMP_TRUSTED_PROXIES": "127.0.0.1:8080"}},
			{"negative global max concurrent", map[string]string{"CPAMP_GLOBAL_MAX_CONCURRENT": "-1"}},
			{"non-int global max concurrent", map[string]string{"CPAMP_GLOBAL_MAX_CONCURRENT": "abc"}},
			{"negative global max body", map[string]string{"CPAMP_GLOBAL_MAX_BODY_BYTES": "-10"}},
			{"global max body > 512 MiB", map[string]string{"CPAMP_GLOBAL_MAX_BODY_BYTES": "536870913"}},
			{"negative invalid key rpm", map[string]string{"CPAMP_INVALID_KEY_RPM": "-5"}},
			{"negative invalid key burst", map[string]string{"CPAMP_INVALID_KEY_BURST": "-2"}},
			{"invalid key burst without rpm", map[string]string{"CPAMP_INVALID_KEY_BURST": "5"}},
		}
		for _, tc := range invalidEnvs {
			t.Run(tc.name, func(t *testing.T) {
				if _, err := loadConfig(func(k string) string { return tc.env[k] }); err == nil {
					t.Fatalf("loadConfig(%s) succeeded, want error", tc.name)
				}
			})
		}
	})
}

func TestParseUpstreamRejectsAuthorityAndPathAmbiguity(t *testing.T) {
	t.Parallel()
	for _, value := range []string{
		"https://manager:18317",
		"http://user:pass@manager:18317",
		"http://manager:18317/control",
		"http://manager:18317?route=control",
	} {
		if _, err := parseUpstream("TEST_URL", value, ""); err == nil {
			t.Fatalf("parseUpstream(%q) succeeded", value)
		}
	}
}

func TestLegacyGatewayRequiresExplicitManagerAuthority(t *testing.T) {
	var status atomic.Int32
	var calls atomic.Int32
	manager := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/internal/routing/fresh-authority" || r.Method != http.MethodGet {
			t.Errorf("unexpected authority request: %s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(int(status.Load()))
		if status.Load() == http.StatusOK {
			_, _ = w.Write([]byte("{}"))
		}
	}))
	defer manager.Close()
	u, _ := url.Parse(manager.URL)
	allowed := managerLegacyGateway(managerFreshAuthority(u))
	for _, code := range []int{http.StatusNotFound, http.StatusServiceUnavailable, http.StatusOK, http.StatusForbidden, http.StatusFound} {
		status.Store(int32(code))
		if allowed(t.Context()) {
			t.Fatal("non-legacy response opened Gateway", code)
		}
	}
	status.Store(http.StatusNoContent)
	if !allowed(t.Context()) {
		t.Fatal("explicit legacy Manager was not accepted")
	}
	before := calls.Load()
	manager.Close()
	if !allowed(context.Background()) || calls.Load() != before {
		t.Fatal("legacy Manager outage broke confirmed mode")
	}
	// A new Ingress process has no legacy acknowledgement to reuse.
	if managerLegacyGateway(managerFreshAuthority(u))(t.Context()) {
		t.Fatal("restart inherited stale legacy mode")
	}
}

func TestPreFreshAuthoritySignalsGateBrowserRedirectAndLegacyPassthrough(t *testing.T) {
	var status atomic.Int32
	var contentType atomic.Value
	var body atomic.Value
	var uiServing atomic.Bool
	var truncateBody atomic.Bool
	contentType.Store("")
	body.Store("")

	manager := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case ingress.FreshRoutingAuthorityPath:
			if r.Method != http.MethodGet {
				t.Errorf("unexpected authority method: %s", r.Method)
			}
			if ct := contentType.Load().(string); ct != "" {
				w.Header().Set("Content-Type", ct)
			}
			code := int(status.Load())
			payload := body.Load().(string)
			if truncateBody.Load() {
				w.Header().Set("Content-Length", "100")
				w.WriteHeader(code)
				_, _ = io.WriteString(w, payload)
				if flusher, ok := w.(http.Flusher); ok {
					flusher.Flush()
				}
				if hijacker, ok := w.(http.Hijacker); ok {
					if conn, _, hErr := hijacker.Hijack(); hErr == nil {
						_ = conn.Close()
					}
				}
				return
			}
			w.WriteHeader(code)
			if payload != "" {
				_, _ = io.WriteString(w, payload)
			}
		case ingress.FixedBootstrapUIPath:
			if !uiServing.Load() {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "<!doctype html><div id=\"root\"></div>")
		default:
			http.NotFound(w, r)
		}
	}))
	defer manager.Close()

	var gatewayHits atomic.Int32
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		gatewayHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer gateway.Close()

	mURL, err := url.Parse(manager.URL)
	if err != nil {
		t.Fatal(err)
	}
	gURL, err := url.Parse(gateway.URL)
	if err != nil {
		t.Fatal(err)
	}

	newHandler := func() http.Handler {
		fresh := &ingress.FreshRoutes{}
		posture := managerPreFreshPosture(managerFreshAuthoritySignal(mURL))
		h := ingress.NewFreshHandler(fresh, mURL, gURL, log.New(io.Discard, "", 0), func(ctx context.Context) bool {
			return posture(ctx) == ingress.PreFreshLegacyGateway
		})
		h.EnablePreFreshPosture(posture)
		return h
	}
	handler := newHandler()
	navigate := func(h http.Handler, target string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, target, nil)
		req.Header.Set("Accept", "text/html,application/xhtml+xml;q=0.9,*/*;q=0.8")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	validSignal := `{"bootstrapUI":true}`
	paddedAtLimit := validSignal + strings.Repeat(" ", maxPreCommitBootstrapSignalBytes-len(validSignal))

	// Generic/bare 404, false flag, unknown field, trailing data, and over-limit bodies stay closed (503, no Location).
	for _, tc := range []struct {
		name string
		ct   string
		body string
	}{
		{name: "bare-404", ct: "text/plain; charset=utf-8", body: "404 page not found\n"},
		{name: "empty-404", ct: "", body: ""},
		{name: "json-false", ct: "application/json", body: `{"bootstrapUI":false}`},
		{name: "json-unknown-field", ct: "application/json", body: `{"bootstrapUI":true,"extra":1}`},
		{name: "json-trailing-data", ct: "application/json", body: `{"bootstrapUI":true}{}`},
		{name: "padded-to-limit-plus-trailing-json", ct: "application/json", body: paddedAtLimit + `{}`},
		{name: "padded-to-limit-plus-trailing-text", ct: "application/json", body: paddedAtLimit + "trailing"},
		{name: "over-limit-valid-json-whitespace", ct: "application/json", body: paddedAtLimit + " "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			uiServing.Store(false)
			status.Store(http.StatusNotFound)
			contentType.Store(tc.ct)
			body.Store(tc.body)
			rec := navigate(handler, "/console")
			if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Location") != "" {
				t.Fatalf("status=%d Location=%q, want 503 without redirect", rec.Code, rec.Header().Get("Location"))
			}
		})
	}

	// Truncated Content-Length stream over real HTTP (Content-Length 100, only valid JSON written before close) -> 503, no Location.
	t.Run("truncated-content-length-body", func(t *testing.T) {
		uiServing.Store(true)
		status.Store(http.StatusNotFound)
		contentType.Store("application/json")
		body.Store(validSignal)
		truncateBody.Store(true)
		defer truncateBody.Store(false)
		rec := navigate(handler, "/console")
		if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Location") != "" {
			t.Fatalf("truncated Content-Length status=%d Location=%q, want 503 without redirect", rec.Code, rec.Header().Get("Location"))
		}
	})

	// Positive pre-commit 404 JSON (canonical and exact-limit valid) with Bootstrap UI serving -> 303 whose Location returns 200.
	uiServing.Store(true)
	status.Store(http.StatusNotFound)
	contentType.Store("application/json; charset=utf-8")
	for _, payload := range []string{validSignal, paddedAtLimit} {
		body.Store(payload)
		rec := navigate(handler, "/console")
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != ingress.FixedBootstrapUIPath {
			t.Fatalf("explicit bootstrap 404 (len=%d) = %d Location=%q", len(payload), rec.Code, rec.Header().Get("Location"))
		}
		if landing := navigate(handler, rec.Header().Get("Location")); landing.Code != http.StatusOK || landing.Header().Get("X-CPAMP-Route-Owner") != "manager" {
			t.Fatalf("landing (len=%d) = %d owner=%q", len(payload), landing.Code, landing.Header().Get("X-CPAMP-Route-Owner"))
		}
	}

	var rec *httptest.ResponseRecorder
	// Uncommitted 200 Fresh projection without positive bootstrapUI confirmation (missing or false) stays closed (503, no Location).
	uncommitted := ingress.FreshRouteState{InstallationID: "install-one", Generation: "gen-one", OperationID: "op-one", Revision: 1, Target: "/console", Committed: false}
	uncommittedNoSignal := freshAuthorityJSON(uncommitted, "")
	uncommittedFalse := strings.TrimSuffix(uncommittedNoSignal, "}") + `,"bootstrapUI":false}`
	uncommittedTrue := strings.TrimSuffix(uncommittedNoSignal, "}") + `,"bootstrapUI":true}`
	status.Store(http.StatusOK)
	contentType.Store("application/json")
	for _, tc := range []struct {
		name string
		body string
	}{
		{name: "uncommitted-200-missing-bootstrap-flag", body: uncommittedNoSignal},
		{name: "uncommitted-200-false-bootstrap-flag", body: uncommittedFalse},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body.Store(tc.body)
			if got := navigate(handler, "/console"); got.Code != http.StatusServiceUnavailable || got.Header().Get("Location") != "" {
				t.Fatalf("status=%d Location=%q, want 503 without redirect", got.Code, got.Header().Get("Location"))
			}
		})
	}

	// Valid uncommitted 200 Fresh projection with explicit bootstrapUI:true -> 303 whose Location returns 200.
	body.Store(uncommittedTrue)
	rec = navigate(handler, "/console")
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != ingress.FixedBootstrapUIPath {
		t.Fatalf("uncommitted 200 = %d Location=%q", rec.Code, rec.Header().Get("Location"))
	}
	if landing := navigate(handler, rec.Header().Get("Location")); landing.Code != http.StatusOK {
		t.Fatalf("uncommitted landing = %d", landing.Code)
	}

	// Committed Fresh projection awaiting Restore (even with stray bootstrapUI:true), empty 200 JSON, and 503 stay closed (503, no Location).
	uiServing.Store(false)
	committed := uncommitted
	committed.Committed = true
	committedStrayFlag := strings.TrimSuffix(freshAuthorityJSON(committed, ""), "}") + `,"bootstrapUI":true}`
	for _, tc := range []struct {
		name string
		code int32
		body string
	}{
		{name: "committed-200", code: http.StatusOK, body: freshAuthorityJSON(committed, "")},
		{name: "committed-200-stray-bootstrap-flag", code: http.StatusOK, body: committedStrayFlag},
		{name: "unavailable-503", code: http.StatusServiceUnavailable, body: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status.Store(tc.code)
			body.Store(tc.body)
			if got := navigate(handler, "/console"); got.Code != http.StatusServiceUnavailable || got.Header().Get("Location") != "" {
				t.Fatalf("status=%d Location=%q, want 503 without redirect", got.Code, got.Header().Get("Location"))
			}
		})
	}

	// Explicit 204 legacy Manager forwards to Gateway and retains confirmation across outage.
	status.Store(http.StatusNoContent)
	body.Store("")
	if got := navigate(handler, "/console"); got.Code != http.StatusOK || gatewayHits.Load() != 1 {
		t.Fatalf("legacy 204 = %d gatewayHits=%d", got.Code, gatewayHits.Load())
	}
	manager.Close()
	if got := navigate(handler, "/console"); got.Code != http.StatusOK || gatewayHits.Load() != 2 {
		t.Fatalf("post-outage legacy = %d gatewayHits=%d", got.Code, gatewayHits.Load())
	}

	// Fresh Ingress instance with Manager unreachable stays closed (503, no Location).
	if got := navigate(newHandler(), "/console"); got.Code != http.StatusServiceUnavailable || got.Header().Get("Location") != "" {
		t.Fatalf("unreachable Manager = %d Location=%q, want 503 without redirect", got.Code, got.Header().Get("Location"))
	}
}

func TestDrainServersWaitsForFlushingSSEStream(t *testing.T) {
	t.Parallel()
	streamStarted := make(chan struct{})
	releaseStream := make(chan struct{})

	tracker := newDrainTracker(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Error("ResponseWriter does not implement http.Flusher")
			return
		}
		_, _ = io.WriteString(w, "data: chunk-1\n\n")
		flusher.Flush()
		close(streamStarted)
		<-releaseStream
		_, _ = io.WriteString(w, "data: chunk-2\n\n")
		flusher.Flush()
	}))

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: tracker}
	go func() { _ = server.Serve(ln) }()

	respCh := make(chan string, 1)
	errCh := make(chan error, 1)
	go func() {
		resp, err := http.Get("http://" + ln.Addr().String() + "/v1/chat/completions")
		if err != nil {
			errCh <- err
			return
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			errCh <- err
			return
		}
		respCh <- string(body)
	}()

	<-streamStarted
	drainDone := make(chan error, 1)
	go func() {
		drainDone <- drainServers(context.Background(), 2*time.Second, server, nil, tracker)
	}()

	deadline := time.Now().Add(time.Second)
	for {
		conn, dialErr := net.DialTimeout("tcp", ln.Addr().String(), 50*time.Millisecond)
		if dialErr != nil {
			break
		}
		_ = conn.Close()
		if time.Now().After(deadline) {
			t.Fatal("listener still accepted new connections during drain")
		}
		time.Sleep(10 * time.Millisecond)
	}

	select {
	case err := <-drainDone:
		t.Fatalf("drainServers returned before SSE stream finished: %v", err)
	default:
	}

	close(releaseStream)
	if err := <-drainDone; err != nil {
		t.Fatalf("drainServers failed: %v", err)
	}
	select {
	case err := <-errCh:
		t.Fatalf("SSE client failed: %v", err)
	case body := <-respCh:
		want := "data: chunk-1\n\ndata: chunk-2\n\n"
		if body != want {
			t.Fatalf("SSE body = %q, want %q", body, want)
		}
	}
}

func TestDrainServersWaitsForHijackedStreamAndEnforcesTimeout(t *testing.T) {
	t.Parallel()
	hijackedStarted := make(chan struct{})
	releaseHijacked := make(chan struct{})

	tracker := newDrainTracker(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hijacker, ok := w.(http.Hijacker)
		if !ok {
			t.Error("ResponseWriter does not implement http.Hijacker")
			return
		}
		conn, rw, err := hijacker.Hijack()
		if err != nil {
			t.Errorf("Hijack: %v", err)
			return
		}
		_, _ = rw.WriteString("HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\n\r\npart-1:")
		_ = rw.Flush()
		close(hijackedStarted)
		go func() {
			defer conn.Close()
			<-releaseHijacked
			_, _ = rw.WriteString("part-2")
			_ = rw.Flush()
		}()
	}))

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: tracker}
	go func() { _ = server.Serve(ln) }()

	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_, err = io.WriteString(conn, "GET /stream HTTP/1.1\r\nHost: localhost\r\n\r\n")
	if err != nil {
		t.Fatal(err)
	}

	<-hijackedStarted
	drainDone := make(chan error, 1)
	go func() {
		drainDone <- drainServers(context.Background(), 2*time.Second, server, nil, tracker)
	}()

	time.Sleep(50 * time.Millisecond)
	select {
	case err := <-drainDone:
		t.Fatalf("drainServers returned before hijacked connection closed: %v", err)
	default:
	}

	close(releaseHijacked)
	if err := <-drainDone; err != nil {
		t.Fatalf("drainServers failed: %v", err)
	}
	raw, err := io.ReadAll(bufio.NewReader(conn))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(string(raw), "part-1:part-2") {
		t.Fatalf("hijacked response = %q, want suffix part-1:part-2", string(raw))
	}

	// Verify timeout closes lingering hijacked connections and returns DeadlineExceeded.
	stuckStarted := make(chan struct{})
	stuckTracker := newDrainTracker(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		_, _ = rw.WriteString("HTTP/1.1 200 OK\r\n\r\n")
		_ = rw.Flush()
		close(stuckStarted)
		// Hold connection until drain timeout force-closes it.
		_, _ = io.Copy(io.Discard, conn)
		_ = conn.Close()
	}))
	ln2, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server2 := &http.Server{Handler: stuckTracker}
	go func() { _ = server2.Serve(ln2) }()
	conn2, err := net.Dial("tcp", ln2.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn2.Close()
	_, _ = io.WriteString(conn2, "GET /stuck HTTP/1.1\r\nHost: localhost\r\n\r\n")
	<-stuckStarted
	err = drainServers(context.Background(), 60*time.Millisecond, server2, nil, stuckTracker)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("drainServers timeout error = %v, want DeadlineExceeded", err)
	}
}

func newLoopbackControlRequest(method, target string) *http.Request {
	req := httptest.NewRequest(method, target, nil)
	req.RemoteAddr = "127.0.0.1:43210"
	return req
}

func TestControlHandlerGovernanceStatus(t *testing.T) {
	t.Parallel()
	fresh := &ingress.FreshRoutes{}

	// Nil policy store reports enabled=false with Cache-Control: no-store.
	disabledHandler := newControlHandler(fresh, nil, nil)
	rec := httptest.NewRecorder()
	disabledHandler.ServeHTTP(rec, newLoopbackControlRequest(http.MethodGet, governanceStatusControlPath))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s (disabled) status = %d, want 200", governanceStatusControlPath, rec.Code)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
	var disabledDiag ingress.PolicyDiagnostics
	if err := json.NewDecoder(rec.Body).Decode(&disabledDiag); err != nil {
		t.Fatalf("decode disabled diagnostics: %v", err)
	}
	if disabledDiag.Enabled || disabledDiag.HasSnapshot || disabledDiag.AppliedRevision != 0 {
		t.Fatalf("unexpected disabled diagnostics: %+v", disabledDiag)
	}

	// Non-GET returns 405 Method Not Allowed.
	recMethod := httptest.NewRecorder()
	disabledHandler.ServeHTTP(recMethod, newLoopbackControlRequest(http.MethodPost, governanceStatusControlPath))
	if recMethod.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST %s status = %d, want 405", governanceStatusControlPath, recMethod.Code)
	}

	// Enabled policy store reports appliedRevision, refreshFailures, and lastRefreshError.
	nowMs := time.Now().UnixMilli()
	failOnce := true
	store := ingress.NewPolicyStore(func(context.Context) (ingress.PolicySnapshot, error) {
		if failOnce {
			failOnce = false
			return ingress.PolicySnapshot{}, errors.New("upstream timeout")
		}
		return ingress.PolicySnapshot{
			SchemaVersion:  ingress.PolicySnapshotSchemaVersion,
			InstallationID: "inst-ctrl",
			Generation:     "gen-ctrl",
			Revision:       7,
			GeneratedAtMs:  nowMs,
			ExpiresAtMs:    nowMs + int64(60*time.Second/time.Millisecond),
			GlobalTraffic: &ingress.GlobalTrafficLimits{
				MaxRequestBodyBytes: 64,
				InvalidKeyRPM:       60,
				InvalidKeyBurst:     1,
			},
			Keys: []ingress.PolicyKeyEntry{
				{
					KeyID:     "k-diag",
					KeyDigest: ingress.HashAPIKey("sk-diag"),
					Lifecycle: ingress.KeyLifecycleActive,
					Traffic: &ingress.KeyTrafficLimits{
						RPM:   60,
						Burst: 1,
					},
				},
			},
		}, nil
	}, ingress.WithPolicyFailClosedOnUnknown(true))
	_ = store.Refresh(context.Background())
	if err := store.Refresh(context.Background()); err != nil {
		t.Fatalf("second refresh failed: %v", err)
	}

	// Trigger traffic diagnostics counters so status endpoint outputs live metrics.
	reqOK := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	reqOK.Header.Set("Authorization", "Bearer sk-diag")
	decOK := store.EvaluateRequest(reqOK)
	if !decOK.Allowed {
		t.Fatalf("expected initial request allowed: %+v", decOK)
	}
	defer decOK.Release()
	_ = store.EvaluateRequest(reqOK) // hits rate limit

	reqBig := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(strings.Repeat("a", 100)))
	reqBig.Header.Set("Authorization", "Bearer sk-diag")
	_ = store.EvaluateRequest(reqBig) // hits body limit

	reqBad := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	reqBad.RemoteAddr = "198.51.100.9:1234"
	reqBad.Header.Set("Authorization", "Bearer sk-unknown")
	_ = store.EvaluateRequest(reqBad) // consumes invalid key burst
	_ = store.EvaluateRequest(reqBad) // hits invalid key rate limit

	enabledHandler := newControlHandler(fresh, nil, store)
	rec2 := httptest.NewRecorder()
	enabledHandler.ServeHTTP(rec2, newLoopbackControlRequest(http.MethodGet, governanceStatusControlPath))
	if rec2.Code != http.StatusOK {
		t.Fatalf("GET %s (enabled) status = %d, want 200", governanceStatusControlPath, rec2.Code)
	}
	if got := rec2.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
	var diag ingress.PolicyDiagnostics
	if err := json.NewDecoder(rec2.Body).Decode(&diag); err != nil {
		t.Fatalf("decode enabled diagnostics: %v", err)
	}
	if !diag.Enabled || !diag.HasSnapshot || diag.AppliedRevision != 7 || diag.InstallationID != "inst-ctrl" || diag.Generation != "gen-ctrl" || diag.SnapshotExpired || diag.ScopeMismatch || diag.RefreshFailures != 1 || diag.LastRefreshError != "" {
		t.Fatalf("unexpected enabled diagnostics: %+v", diag)
	}
	if diag.ActiveInFlight != 1 || diag.RejectedRateLimit != 1 || diag.RejectedBodyTooLarge != 1 || diag.RejectedInvalidKeyRate != 1 || diag.TrackedKeys != 1 || diag.TrackedInvalidIPs != 1 {
		t.Fatalf("unexpected traffic diagnostics in status endpoint: %+v", diag)
	}
}

func TestLoadConfigStage3GovernanceEnv(t *testing.T) {
	t.Parallel()

	cfg, err := loadConfigWithBuild(func(key string) string {
		switch key {
		case "CPAMP_INGRESS_STATE_DIR":
			return " /var/lib/cpamp/ingress-state "
		case "CPAMP_RESERVED_MODEL_PREFIXES":
			return " ch-a/ , ch-b/ "
		default:
			return ""
		}
	})
	if err != nil {
		t.Fatalf("loadConfigWithBuild failed: %v", err)
	}
	if cfg.durableStateDir != "/var/lib/cpamp/ingress-state" {
		t.Fatalf("durableStateDir = %q, want /var/lib/cpamp/ingress-state", cfg.durableStateDir)
	}
	if len(cfg.reservedModelPrefixes) != 2 || cfg.reservedModelPrefixes[0] != "ch-a/" || cfg.reservedModelPrefixes[1] != "ch-b/" {
		t.Fatalf("reservedModelPrefixes = %#v, want [ch-a/ ch-b/]", cfg.reservedModelPrefixes)
	}

	// Empty segment in CPAMP_RESERVED_MODEL_PREFIXES fails closed.
	if _, err := loadConfigWithBuild(func(key string) string {
		if key == "CPAMP_RESERVED_MODEL_PREFIXES" {
			return "ch-a/, ,ch-b/"
		}
		return ""
	}); err == nil {
		t.Fatal("expected error for empty segment in CPAMP_RESERVED_MODEL_PREFIXES")
	}

	// Control character in CPAMP_INGRESS_STATE_DIR fails closed.
	if _, err := loadConfigWithBuild(func(key string) string {
		if key == "CPAMP_INGRESS_STATE_DIR" {
			return "/tmp/bad\x00dir"
		}
		return ""
	}); err == nil {
		t.Fatal("expected error for control char in CPAMP_INGRESS_STATE_DIR")
	}
}

func TestControlHandlerStage3GovernanceStatusFields(t *testing.T) {
	t.Parallel()

	fresh := &ingress.FreshRoutes{}
	stateDir := filepath.Join(t.TempDir(), "ingress-state")
	now := time.Now()
	store := ingress.NewPolicyStore(
		nil,
		ingress.WithDurableStateDir(stateDir),
		ingress.WithReservedModelPrefixes([]string{"ch-a/"}),
		ingress.WithPolicyFailClosedOnUnknown(true),
	)
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Apply(ingress.PolicySnapshot{
		SchemaVersion:  ingress.PolicySnapshotSchemaVersion,
		InstallationID: "inst-s3-ctrl",
		Generation:     "gen-s3-ctrl",
		Revision:       4,
		RestoreEpoch:   2,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		Keys: []ingress.PolicyKeyEntry{{
			KeyID:     "key-s3-ctrl",
			KeyDigest: ingress.HashAPIKey("sk-s3-ctrl"),
			Lifecycle: ingress.KeyLifecycleActive,
			RequestQuota: &ingress.KeyRequestQuotaSpec{
				PolicyID:       "0123456789abcdef0123456789abcdef",
				PolicyRevision: 1,
				Rules: []ingress.KeyRequestQuotaRule{{
					RuleID:      "11111111111111111111111111111111",
					Enforcement: ingress.QuotaEnforcementHard,
					Durability:  ingress.QuotaDurabilityCrashDurable,
					Limit:       1,
					Window: ingress.QuotaWindowSpec{
						Kind:       ingress.QuotaWindowKindRolling,
						DurationMs: 60_000,
					},
				}},
			},
			ModelAccess: &ingress.KeyModelAccessSpec{
				PolicyID:             "0123456789abcdef0123456789abcdef",
				PolicyRevision:       1,
				RuleID:               "22222222222222222222222222222222",
				Mode:                 ingress.ModelAccessModeAllowlist,
				Models:               []string{"gpt-6-astra"},
				DenyReservedPrefixes: true,
			},
		}},
	}); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	// Trigger 1 model ACL rejection, 1 allowed request, and 1 quota rejection.
	reqACL := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"ch-a/secret"}`))
	reqACL.Header.Set("Authorization", "Bearer sk-s3-ctrl")
	_ = store.EvaluateRequest(reqACL)

	reqOK := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-6-astra"}`))
	reqOK.Header.Set("Authorization", "Bearer sk-s3-ctrl")
	if dec := store.EvaluateRequest(reqOK); !dec.Allowed {
		t.Fatalf("expected allowed: %+v", dec)
	}

	reqQuota := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-6-astra"}`))
	reqQuota.Header.Set("Authorization", "Bearer sk-s3-ctrl")
	_ = store.EvaluateRequest(reqQuota)

	handler := newControlHandler(fresh, nil, store)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, newLoopbackControlRequest(http.MethodGet, governanceStatusControlPath))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s status = %d, want 200", governanceStatusControlPath, rec.Code)
	}
	var diag ingress.PolicyDiagnostics
	if err := json.NewDecoder(rec.Body).Decode(&diag); err != nil {
		t.Fatalf("decode diagnostics: %v", err)
	}
	if diag.RestoreEpoch != 2 || !diag.DurableStateConfigured || !diag.DurableStateHealthy || diag.DurableStateError != "" ||
		diag.RejectedQuota != 1 || diag.RejectedModelACL != 1 {
		t.Fatalf("unexpected Stage 3 diagnostics: %+v", diag)
	}
}

func TestLoadConfigStage4GovernanceEnv(t *testing.T) {
	t.Parallel()

	cfg, err := loadConfigWithBuild(func(key string) string {
		switch key {
		case "CPAMP_GLOBAL_RPM":
			return "120"
		case "CPAMP_GLOBAL_BURST":
			return "20"
		case "CPAMP_GLOBAL_RPS":
			return "15"
		case "CPAMP_GLOBAL_RPS_BURST":
			return "30"
		case "CPAMP_GLOBAL_MAX_WS_CONNECTIONS":
			return "50"
		case "CPAMP_GLOBAL_IP_ALLOWLIST":
			return "10.0.0.0/8, ::ffff:192.0.2.1"
		case "CPAMP_GLOBAL_IP_DENYLIST":
			return "10.0.0.5"
		case "CPAMP_GLOBAL_IP_RPM":
			return "60"
		case "CPAMP_GLOBAL_IP_BURST":
			return "10"
		case "CPAMP_GLOBAL_IP_RPS":
			return "8"
		case "CPAMP_GLOBAL_IP_RPS_BURST":
			return "16"
		case "CPAMP_GLOBAL_IP_MAX_CONCURRENT":
			return "12"
		default:
			return ""
		}
	})
	if err != nil {
		t.Fatalf("loadConfigWithBuild Stage 4 failed: %v", err)
	}
	if cfg.defaultGlobalTraffic.GlobalRPM != 120 ||
		cfg.defaultGlobalTraffic.GlobalBurst != 20 ||
		cfg.defaultGlobalTraffic.GlobalRPS != 15 ||
		cfg.defaultGlobalTraffic.GlobalRPSBurst != 30 ||
		cfg.defaultGlobalTraffic.MaxWSConnections != 50 ||
		cfg.defaultGlobalTraffic.IPRPM != 60 ||
		cfg.defaultGlobalTraffic.IPBurst != 10 ||
		cfg.defaultGlobalTraffic.IPRPS != 8 ||
		cfg.defaultGlobalTraffic.IPRPSBurst != 16 ||
		cfg.defaultGlobalTraffic.IPMaxConcurrent != 12 {
		t.Fatalf("unexpected Stage 4 defaultGlobalTraffic: %+v", cfg.defaultGlobalTraffic)
	}
	if len(cfg.defaultGlobalIPAllowlist) != 2 || cfg.defaultGlobalIPAllowlist[1].String() != "192.0.2.1/32" {
		t.Fatalf("unexpected defaultGlobalIPAllowlist: %v", cfg.defaultGlobalIPAllowlist)
	}
	if len(cfg.defaultGlobalIPDenylist) != 1 || cfg.defaultGlobalIPDenylist[0].String() != "10.0.0.5/32" {
		t.Fatalf("unexpected defaultGlobalIPDenylist: %v", cfg.defaultGlobalIPDenylist)
	}

	for _, tc := range []struct {
		name string
		env  map[string]string
	}{
		{"empty segment in allowlist", map[string]string{"CPAMP_GLOBAL_IP_ALLOWLIST": "10.0.0.1, "}},
		{"invalid CIDR in denylist", map[string]string{"CPAMP_GLOBAL_IP_DENYLIST": "not-an-ip"}},
		{"zone in allowlist", map[string]string{"CPAMP_GLOBAL_IP_ALLOWLIST": "fe80::1%eth0"}},
		{"burst without global RPM", map[string]string{"CPAMP_GLOBAL_BURST": "10"}},
		{"negative global RPS", map[string]string{"CPAMP_GLOBAL_RPS": "-1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := loadConfigWithBuild(func(k string) string { return tc.env[k] }); err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
		})
	}
}

func TestControlHandlerGovernanceStatusAuthBoundary(t *testing.T) {
	t.Parallel()
	fresh := &ingress.FreshRoutes{}

	// Without token configured, non-loopback peer is rejected with 403.
	noTokenHandler := newControlHandler(fresh, nil, nil)
	rec403 := httptest.NewRecorder()
	req403 := httptest.NewRequest(http.MethodGet, governanceStatusControlPath, nil)
	req403.RemoteAddr = "192.0.2.20:44444"
	noTokenHandler.ServeHTTP(rec403, req403)
	if rec403.Code != http.StatusForbidden {
		t.Fatalf("non-loopback without token status = %d, want 403", rec403.Code)
	}

	// With token configured, non-loopback peer requires matching Bearer token.
	tokenHandler := newControlHandlerWithOptions(fresh, nil, ingress.ControlHandlerOptions{
		RoutingToken: "gov-ctrl-secret",
	}, nil)
	rec401 := httptest.NewRecorder()
	req401 := httptest.NewRequest(http.MethodGet, governanceStatusControlPath, nil)
	req401.RemoteAddr = "192.0.2.20:44444"
	req401.Header.Set("Authorization", "Bearer wrong-secret")
	tokenHandler.ServeHTTP(rec401, req401)
	if rec401.Code != http.StatusUnauthorized {
		t.Fatalf("non-loopback wrong token status = %d, want 401", rec401.Code)
	}

	rec200 := httptest.NewRecorder()
	req200 := httptest.NewRequest(http.MethodGet, governanceStatusControlPath, nil)
	req200.RemoteAddr = "192.0.2.20:44444"
	req200.Header.Set("Authorization", "Bearer gov-ctrl-secret")
	tokenHandler.ServeHTTP(rec200, req200)
	if rec200.Code != http.StatusOK {
		t.Fatalf("non-loopback valid token status = %d, want 200", rec200.Code)
	}
}

func TestLoadConfigDefaultsControlAddrToLoopback(t *testing.T) {
	t.Parallel()
	cfg, err := loadConfig(func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	if cfg.controlAddr != "127.0.0.1:9082" {
		t.Fatalf("default controlAddr = %q, want 127.0.0.1:9082", cfg.controlAddr)
	}
}

func TestLoadConfigRefusesNonLoopbackControlWithoutToken(t *testing.T) {
	t.Parallel()
	for _, addr := range []string{"0.0.0.0:9082", ":9082", "[::]:9082", "192.168.1.5:9082"} {
		_, err := loadConfig(func(key string) string {
			if key == "CPAMP_INGRESS_CONTROL_ADDR" {
				return addr
			}
			return ""
		})
		if err == nil {
			t.Fatalf("loadConfig accepted non-loopback %q with no token", addr)
		}
	}
	// A loopback bind stays token-optional for the native launcher probes.
	for _, addr := range []string{"127.0.0.1:9082", "localhost:9082", "[::1]:9082"} {
		if _, err := loadConfig(func(key string) string {
			if key == "CPAMP_INGRESS_CONTROL_ADDR" {
				return addr
			}
			return ""
		}); err != nil {
			t.Fatalf("loadConfig rejected loopback %q: %v", addr, err)
		}
	}
	// A non-loopback bind with an explicit token is accepted.
	cfg, err := loadConfig(func(key string) string {
		switch key {
		case "CPAMP_INGRESS_CONTROL_ADDR":
			return "0.0.0.0:9082"
		case "CPAMP_INGRESS_CONTROL_TOKEN":
			return "shared-secret"
		}
		return ""
	})
	if err != nil {
		t.Fatalf("loadConfig with token: %v", err)
	}
	if cfg.controlToken != "shared-secret" {
		t.Fatalf("controlToken = %q", cfg.controlToken)
	}
}

func TestControlHandlerGovernanceRefreshEndpoint(t *testing.T) {
	t.Parallel()
	fresh := &ingress.FreshRoutes{}

	// 1. Auth boundary: non-loopback without token -> 403; wrong token -> 401; non-POST -> 405.
	noTokenHandler := newControlHandler(fresh, nil, nil)
	rec403 := httptest.NewRecorder()
	req403 := httptest.NewRequest(http.MethodPost, governanceRefreshControlPath, nil)
	req403.RemoteAddr = "192.0.2.20:44444"
	noTokenHandler.ServeHTTP(rec403, req403)
	if rec403.Code != http.StatusForbidden {
		t.Fatalf("non-loopback without token status = %d, want 403", rec403.Code)
	}

	tokenNilHandler := newControlHandlerWithOptions(fresh, nil, ingress.ControlHandlerOptions{
		RoutingToken: "gov-refresh-secret",
	}, nil)
	rec401 := httptest.NewRecorder()
	req401 := httptest.NewRequest(http.MethodPost, governanceRefreshControlPath, nil)
	req401.RemoteAddr = "192.0.2.20:44444"
	req401.Header.Set("Authorization", "Bearer wrong-secret")
	tokenNilHandler.ServeHTTP(rec401, req401)
	if rec401.Code != http.StatusUnauthorized {
		t.Fatalf("non-loopback wrong token status = %d, want 401", rec401.Code)
	}

	rec405 := httptest.NewRecorder()
	req405 := newLoopbackControlRequest(http.MethodGet, governanceRefreshControlPath)
	noTokenHandler.ServeHTTP(rec405, req405)
	if rec405.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET %s status = %d, want 405", governanceRefreshControlPath, rec405.Code)
	}

	// 2. When PolicyStore is disabled (nil): returns 200 {"accepted":false,"enabled":false}.
	recDisabled := httptest.NewRecorder()
	reqDisabled := httptest.NewRequest(http.MethodPost, governanceRefreshControlPath, nil)
	reqDisabled.RemoteAddr = "192.0.2.20:44444"
	reqDisabled.Header.Set("Authorization", "Bearer gov-refresh-secret")
	tokenNilHandler.ServeHTTP(recDisabled, reqDisabled)
	if recDisabled.Code != http.StatusOK {
		t.Fatalf("disabled refresh status = %d, want 200", recDisabled.Code)
	}
	if got := recDisabled.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
	var disabledBody map[string]bool
	if err := json.NewDecoder(recDisabled.Body).Decode(&disabledBody); err != nil {
		t.Fatalf("decode disabled refresh body: %v", err)
	}
	if disabledBody["accepted"] || disabledBody["enabled"] {
		t.Fatalf("disabled refresh body = %+v, want accepted=false enabled=false", disabledBody)
	}

	// 3. When PolicyStore is active with a 10m poll interval: POST wakes refresh immediately (202 Accepted) and coalesces bursts.
	now := time.Unix(1_769_500_000, 0).UTC()
	var rev atomic.Int64
	rev.Store(1)
	var fetchCount atomic.Int64
	inSecondFetch := make(chan struct{})
	releaseSecondFetch := make(chan struct{})
	store := ingress.NewPolicyStore(
		func(context.Context) (ingress.PolicySnapshot, error) {
			if fetchCount.Add(1) == 2 {
				close(inSecondFetch)
				<-releaseSecondFetch
			}
			return ingress.PolicySnapshot{
				SchemaVersion:  ingress.PolicySnapshotSchemaVersion,
				InstallationID: "inst-ctrl-refresh",
				Generation:     "gen-1",
				RestoreEpoch:   1,
				Revision:       rev.Load(),
				GeneratedAtMs:  now.UnixMilli(),
				ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
				Keys: []ingress.PolicyKeyEntry{{
					KeyID:     "k-ctrl",
					KeyDigest: ingress.HashAPIKey("sk-ctrl-refresh"),
					Lifecycle: ingress.KeyLifecycleActive,
				}},
			}, nil
		},
		ingress.WithPolicyClock(func() time.Time { return now }),
		ingress.WithPolicyPollInterval(10*time.Minute),
		ingress.WithPolicyFailClosedOnEmpty(true),
	)
	defer func() { _ = store.Close() }()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store.Start(ctx)

	deadline := time.Now().Add(3 * time.Second)
	for store.Diagnostics().AppliedRevision != 1 {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for initial rev 1, diag=%+v", store.Diagnostics())
		}
		time.Sleep(10 * time.Millisecond)
	}

	activeHandler := newControlHandlerWithOptions(fresh, nil, ingress.ControlHandlerOptions{
		RoutingToken: "gov-refresh-secret",
	}, store)

	rev.Store(2)
	sendRefresh := func(idx int) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, governanceRefreshControlPath, nil)
		req.RemoteAddr = "192.0.2.20:44444"
		req.Header.Set("Authorization", "Bearer gov-refresh-secret")
		activeHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("POST %d status = %d, want 202", idx, rec.Code)
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Fatalf("POST %d Cache-Control = %q, want no-store", idx, got)
		}
		var body map[string]bool
		if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
			t.Fatalf("decode active refresh body: %v", err)
		}
		if !body["accepted"] || !body["enabled"] {
			t.Fatalf("active refresh body = %+v, want accepted=true enabled=true", body)
		}
	}

	// Trigger fetch #2 and hold it in flight while sending a burst of 10 POSTs -> coalesces to <= 3 fetches.
	sendRefresh(0)
	select {
	case <-inSecondFetch:
	case <-time.After(2 * time.Second):
		t.Fatalf("POST %s did not wake PolicyStore poll loop promptly", governanceRefreshControlPath)
	}
	for i := 1; i <= 10; i++ {
		sendRefresh(i)
	}
	close(releaseSecondFetch)

	deadline = time.Now().Add(2 * time.Second)
	for store.Diagnostics().AppliedRevision != 2 {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for rev 2 after POST %s, diag=%+v", governanceRefreshControlPath, store.Diagnostics())
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	if got := fetchCount.Load(); got > 3 {
		t.Fatalf("burst POST refresh triggered %d fetches, expected coalescing (<= 3)", got)
	}
}

func TestControlHandlerGovernanceRefreshBodyValidation(t *testing.T) {
	t.Parallel()

	fresh := &ingress.FreshRoutes{}
	store := ingress.NewPolicyStore(nil, ingress.WithPolicyFailClosedOnEmpty(true))
	defer func() { _ = store.Close() }()

	handler := newControlHandlerWithOptions(fresh, nil, ingress.ControlHandlerOptions{
		RoutingToken: "gov-body-secret",
	}, store)
	nilStoreHandler := newControlHandlerWithOptions(fresh, nil, ingress.ControlHandlerOptions{
		RoutingToken: "gov-body-secret",
	}, nil)

	// Empty body (io.Reader("") as well as nil) must succeed.
	for _, tc := range []struct {
		name       string
		h          http.Handler
		body       io.Reader
		wantStatus int
	}{
		{"empty_reader_active", handler, strings.NewReader(""), http.StatusAccepted},
		{"empty_reader_disabled", nilStoreHandler, strings.NewReader(""), http.StatusOK},
		{"non_empty_json_rejected", handler, strings.NewReader(`{"refresh":true}`), http.StatusBadRequest},
		{"non_empty_whitespace_rejected", handler, strings.NewReader(" "), http.StatusBadRequest},
		{"oversized_body_rejected_413", handler, strings.NewReader(strings.Repeat("x", 2048)), http.StatusRequestEntityTooLarge},
		{"oversized_body_disabled_413", nilStoreHandler, strings.NewReader(strings.Repeat("x", 2048)), http.StatusRequestEntityTooLarge},
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, governanceRefreshControlPath, tc.body)
		req.RemoteAddr = "127.0.0.1:44444"
		req.Header.Set("Authorization", "Bearer gov-body-secret")
		tc.h.ServeHTTP(rec, req)
		if rec.Code != tc.wantStatus {
			t.Fatalf("%s: status = %d, want %d (body=%q)", tc.name, rec.Code, tc.wantStatus, rec.Body.String())
		}
	}
}

func TestControlHandlerEnforcesConfiguredTokenOnLoopbackPeers(t *testing.T) {
	t.Parallel()
	fresh := &ingress.FreshRoutes{}
	authority := func(context.Context) (ingress.FreshRouteState, error) {
		return ingress.FreshRouteState{}, nil
	}
	store := ingress.NewPolicyStore(nil, ingress.WithPolicyFailClosedOnEmpty(true))
	defer func() { _ = store.Close() }()

	const token = "loopback-ctrl-token"
	tokenHandler := newControlHandlerWithOptions(fresh, authority, ingress.ControlHandlerOptions{
		RoutingToken: token,
	}, store)

	endpoints := []struct {
		method     string
		path       string
		wantOKCode int
	}{
		{http.MethodGet, ingress.FreshRoutingControlPath, http.StatusOK},
		{http.MethodGet, governanceStatusControlPath, http.StatusOK},
		{http.MethodPost, governanceRefreshControlPath, http.StatusAccepted},
	}

	for _, ep := range endpoints {
		for _, remoteAddr := range []string{"127.0.0.1:45678", "[::1]:45678"} {
			// Missing Bearer on loopback -> 401 when token is configured.
			recMissing := httptest.NewRecorder()
			reqMissing := httptest.NewRequest(ep.method, ep.path, nil)
			reqMissing.RemoteAddr = remoteAddr
			tokenHandler.ServeHTTP(recMissing, reqMissing)
			if recMissing.Code != http.StatusUnauthorized {
				t.Fatalf("%s %s (%s) without Bearer = %d, want 401", ep.method, ep.path, remoteAddr, recMissing.Code)
			}

			// Wrong Bearer on loopback -> 401.
			recWrong := httptest.NewRecorder()
			reqWrong := httptest.NewRequest(ep.method, ep.path, nil)
			reqWrong.RemoteAddr = remoteAddr
			reqWrong.Header.Set("Authorization", "Bearer wrong-token")
			tokenHandler.ServeHTTP(recWrong, reqWrong)
			if recWrong.Code != http.StatusUnauthorized {
				t.Fatalf("%s %s (%s) wrong Bearer = %d, want 401", ep.method, ep.path, remoteAddr, recWrong.Code)
			}

			// Matching Bearer on loopback -> 200/202.
			recOK := httptest.NewRecorder()
			reqOK := httptest.NewRequest(ep.method, ep.path, nil)
			reqOK.RemoteAddr = remoteAddr
			reqOK.Header.Set("Authorization", "Bearer "+token)
			tokenHandler.ServeHTTP(recOK, reqOK)
			if recOK.Code != ep.wantOKCode {
				t.Fatalf("%s %s (%s) valid Bearer = %d, want %d", ep.method, ep.path, remoteAddr, recOK.Code, ep.wantOKCode)
			}
		}
	}

	// Empty token preserves loopback local probe contract.
	unconfiguredHandler := newControlHandler(fresh, authority, store)
	for _, ep := range endpoints {
		rec := httptest.NewRecorder()
		req := newLoopbackControlRequest(ep.method, ep.path)
		unconfiguredHandler.ServeHTTP(rec, req)
		if rec.Code != ep.wantOKCode {
			t.Fatalf("unconfigured %s %s loopback = %d, want %d", ep.method, ep.path, rec.Code, ep.wantOKCode)
		}
	}
}

func TestLoadConfigAndFreshAuthorityForwardManagerInternalToken(t *testing.T) {
	t.Parallel()

	cfg, err := loadConfig(func(key string) string {
		if key == "CPAMP_MANAGER_INTERNAL_TOKEN" {
			return "  internal-mgr-token  "
		}
		return ""
	})
	if err != nil {
		t.Fatalf("loadConfig failed: %v", err)
	}
	if cfg.managerInternalToken != "internal-mgr-token" {
		t.Fatalf("managerInternalToken = %q, want %q", cfg.managerInternalToken, "internal-mgr-token")
	}

	defaultCfg, err := loadConfig(func(string) string { return "" })
	if err != nil {
		t.Fatalf("loadConfig default failed: %v", err)
	}
	if defaultCfg.managerInternalToken != "" {
		t.Fatalf("default managerInternalToken = %q, want empty", defaultCfg.managerInternalToken)
	}

	var gotAuth atomic.Value
	gotAuth.Store("")
	manager := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != ingress.FreshRoutingAuthorityPath {
			http.NotFound(w, r)
			return
		}
		gotAuth.Store(r.Header.Get("Authorization"))
		w.WriteHeader(http.StatusNoContent)
	}))
	defer manager.Close()
	managerURL, err := url.Parse(manager.URL)
	if err != nil {
		t.Fatal(err)
	}

	signalWithToken := managerFreshAuthoritySignalWithToken(managerURL, "  internal-mgr-token  ")
	_, _, err = signalWithToken(t.Context())
	if !errors.Is(err, errLegacyManager) {
		t.Fatalf("signalWithToken err = %v, want errLegacyManager", err)
	}
	if got := gotAuth.Load().(string); got != "Bearer internal-mgr-token" {
		t.Fatalf("Authorization = %q, want %q", got, "Bearer internal-mgr-token")
	}

	gotAuth.Store("sentinel")
	signalEmpty := managerFreshAuthoritySignalWithToken(managerURL, "  ")
	_, _, err = signalEmpty(t.Context())
	if !errors.Is(err, errLegacyManager) {
		t.Fatalf("signalEmpty err = %v, want errLegacyManager", err)
	}
	if got := gotAuth.Load().(string); got != "" {
		t.Fatalf("empty token Authorization = %q, want empty", got)
	}

	gotAuth.Store("sentinel")
	signalLegacy := managerFreshAuthoritySignal(managerURL)
	_, _, err = signalLegacy(t.Context())
	if !errors.Is(err, errLegacyManager) {
		t.Fatalf("signalLegacy err = %v, want errLegacyManager", err)
	}
	if got := gotAuth.Load().(string); got != "" {
		t.Fatalf("legacy signal Authorization = %q, want empty", got)
	}
}

func TestControlHandlerRejectsDuplicateAndWhitespaceBearerHeaders(t *testing.T) {
	t.Parallel()
	fresh := &ingress.FreshRoutes{}
	authority := func(context.Context) (ingress.FreshRouteState, error) {
		return ingress.FreshRouteState{}, nil
	}
	store := ingress.NewPolicyStore(nil, ingress.WithPolicyFailClosedOnEmpty(true))
	defer func() { _ = store.Close() }()

	const token = "strict-control-token"
	handler := newControlHandlerWithOptions(fresh, authority, ingress.ControlHandlerOptions{
		RoutingToken: token,
		DrainToken:   token,
	}, store)

	endpoints := []struct {
		method string
		path   string
	}{
		{http.MethodGet, ingress.FreshRoutingControlPath},
		{http.MethodGet, governanceStatusControlPath},
		{http.MethodPost, governanceRefreshControlPath},
		{http.MethodPost, ingress.IngressDrainControlPath},
	}
	badHeaders := []struct {
		name    string
		headers []string
	}{
		{"duplicate_identical", []string{"Bearer " + token, "Bearer " + token}},
		{"duplicate_mismatch", []string{"Bearer " + token, "Bearer other"}},
		{"leading_space", []string{"Bearer  " + token}},
		{"trailing_space", []string{"Bearer " + token + " "}},
		{"trailing_tab", []string{"Bearer " + token + "\t"}},
	}

	for _, ep := range endpoints {
		for _, tc := range badHeaders {
			t.Run(ep.path+"_"+tc.name, func(t *testing.T) {
				req := httptest.NewRequest(ep.method, ep.path, nil)
				req.RemoteAddr = "127.0.0.1:45678"
				for _, h := range tc.headers {
					req.Header.Add("Authorization", h)
				}
				rec := httptest.NewRecorder()
				handler.ServeHTTP(rec, req)
				if rec.Code != http.StatusUnauthorized {
					t.Fatalf("%s %s (%s) status = %d, want 401", ep.method, ep.path, tc.name, rec.Code)
				}
			})
		}
	}
}
