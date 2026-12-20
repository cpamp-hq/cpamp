package managerconfig

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/app"
	collectorpkg "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/collector"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/http/middleware"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/http/requestbody"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/adminauth"
	collectorservice "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/collector"
	managerconfigservice "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/managerconfig"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/store"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/testutil"
)

type failIfReadBody struct {
	reads atomic.Int32
}

func (b *failIfReadBody) Read([]byte) (int, error) {
	b.reads.Add(1)
	return 0, errors.New("unexpected body read")
}

func (b *failIfReadBody) Close() error { return nil }

func newControllerTestHandler(t *testing.T) (http.Handler, *store.Store) {
	t.Helper()
	cfg := testutil.NewConfig(t)
	st := testutil.NewStore(t, cfg)
	colSvc := collectorservice.New(collectorpkg.NewManager(cfg, st))
	h := &Handler{
		App: &app.Context{
			Config:               cfg,
			Store:                st,
			AdminAuthService:     adminauth.New(cfg, st),
			ManagerConfigService: managerconfigservice.New(cfg, st, colSvc),
		},
	}
	return middleware.NoIndex(middleware.Recovery(middleware.RequestLogger(requestbody.Middleware(requestbody.DefaultReadIdleTimeout, middleware.WithCORS(cfg, h.Handle))))), st
}

func TestHandlerPutAuthenticatesBeforeBodyDecodeAndAbortsStalledOversizedHTTP11(t *testing.T) {
	h, st := newControllerTestHandler(t)
	if err := st.SaveSetup(context.Background(), store.Setup{
		CPAUpstreamURL: "http://127.0.0.1:8317",
		ManagementKey:  "cpa-mgmt-key",
	}); err != nil {
		t.Fatalf("save setup: %v", err)
	}

	spy := &failIfReadBody{}
	req := httptest.NewRequest(http.MethodPut, "/usage-service/config", spy)
	req.ContentLength = 8 << 20
	req.Header.Set("Content-Encoding", "gzip")
	req.Header.Add("Connection", "Content-Encoding")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated oversized PUT status = %d, want 401", rec.Code)
	}
	if got := spy.reads.Load(); got != 0 {
		t.Fatalf("unauthenticated oversized PUT read body %d times, want 0", got)
	}
	if got := rec.Header().Get("Connection"); got != "close" {
		t.Fatalf("Connection = %q, want close", got)
	}

	spyBadBearer := &failIfReadBody{}
	reqBadBearer := httptest.NewRequest(http.MethodPut, "/usage-service/config", spyBadBearer)
	reqBadBearer.Header.Set("Authorization", "Bearer wrong-admin-key")
	reqBadBearer.ContentLength = 8 << 20
	recBadBearer := httptest.NewRecorder()
	h.ServeHTTP(recBadBearer, reqBadBearer)
	if recBadBearer.Code != http.StatusUnauthorized {
		t.Fatalf("invalid-key oversized PUT status = %d, want 401", recBadBearer.Code)
	}
	if got := spyBadBearer.reads.Load(); got != 0 {
		t.Fatalf("invalid-key oversized PUT read body %d times, want 0", got)
	}

	spyPostAuthOverCL := &failIfReadBody{}
	reqPostAuthOverCL := httptest.NewRequest(http.MethodPut, "/usage-service/config", spyPostAuthOverCL)
	reqPostAuthOverCL.Header.Set("Authorization", "Bearer "+testutil.AdminKey)
	reqPostAuthOverCL.ContentLength = MaxPutBodyBytes + 1
	recPostAuthOverCL := httptest.NewRecorder()
	h.ServeHTTP(recPostAuthOverCL, reqPostAuthOverCL)
	if recPostAuthOverCL.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("authenticated Content-Length>64KiB PUT status = %d, want 413", recPostAuthOverCL.Code)
	}
	if got := spyPostAuthOverCL.reads.Load(); got != 0 {
		t.Fatalf("authenticated Content-Length>64KiB PUT read body %d times, want 0", got)
	}
	if got := recPostAuthOverCL.Header().Get("Connection"); got != "close" {
		t.Fatalf("Connection = %q, want close", got)
	}

	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	addr := ts.Listener.Addr().String()

	assertPromptSocketAbort := func(name string, method string, rawRequest string, wantStatus int) {
		t.Helper()
		conn, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatalf("%s: dial TCP: %v", name, err)
		}
		t.Cleanup(func() { _ = conn.Close() })

		started := time.Now()
		if _, err := conn.Write([]byte(rawRequest)); err != nil {
			t.Fatalf("%s: write raw request: %v", name, err)
		}
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		br := bufio.NewReader(conn)
		parseReq, _ := http.NewRequest(method, "http://127.0.0.1/usage-service/config", nil)
		resp, err := http.ReadResponse(br, parseReq)
		if err != nil {
			t.Fatalf("%s: ReadResponse: %v", name, err)
		}
		_, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		var extra [1]byte
		n, closeErr := br.Read(extra[:])
		if elapsed := time.Since(started); elapsed >= 1500*time.Millisecond {
			t.Fatalf("%s: close took %v, want prompt close under 1500ms", name, elapsed)
		}
		if resp.StatusCode != wantStatus || !resp.Close {
			t.Fatalf("%s: got (%d, close=%v), want (%d, true)", name, resp.StatusCode, resp.Close, wantStatus)
		}
		if n != 0 || closeErr == nil || errors.Is(closeErr, os.ErrDeadlineExceeded) {
			t.Fatalf("%s: post-response TCP read = (%d, %v), want immediate socket close", name, n, closeErr)
		}
	}

	unauthPrefix := `{"config":{"enabled":false},"padding":"` + strings.Repeat("a", 4096)
	assertPromptSocketAbort(
		"unauthenticated stalled 8MiB (>256KiB) PUT",
		http.MethodPut,
		fmt.Sprintf(
			"PUT /usage-service/config HTTP/1.1\r\nHost: %s\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s",
			addr,
			8<<20,
			unauthPrefix,
		),
		http.StatusUnauthorized,
	)

	assertPromptSocketAbort(
		"unauthenticated stalled 100KiB (<=256KiB drain regime) PUT",
		http.MethodPut,
		fmt.Sprintf(
			"PUT /usage-service/config HTTP/1.1\r\nHost: %s\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s",
			addr,
			100<<10,
			unauthPrefix,
		),
		http.StatusUnauthorized,
	)

	assertPromptSocketAbort(
		"unauthenticated stalled chunked PUT",
		http.MethodPut,
		fmt.Sprintf(
			"PUT /usage-service/config HTTP/1.1\r\nHost: %s\r\nContent-Type: application/json\r\nTransfer-Encoding: chunked\r\n\r\n%x\r\n%s\r\n",
			addr,
			len(unauthPrefix),
			unauthPrefix,
		),
		http.StatusUnauthorized,
	)

	assertPromptSocketAbort(
		"unauthenticated stalled chunked GET",
		http.MethodGet,
		fmt.Sprintf(
			"GET /usage-service/config HTTP/1.1\r\nHost: %s\r\nTransfer-Encoding: chunked\r\n\r\n4\r\ntest\r\n",
			addr,
		),
		http.StatusUnauthorized,
	)

	assertPromptSocketAbort(
		"authenticated stalled 128KiB PUT with only 100 bytes sent before stall",
		http.MethodPut,
		fmt.Sprintf(
			"PUT /usage-service/config HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s",
			addr,
			testutil.AdminKey,
			128<<10,
			strings.Repeat("x", 100),
		),
		http.StatusRequestEntityTooLarge,
	)

	overCapChunk := `{"config":{"enabled":false},"padding":"` + strings.Repeat("b", int(MaxPutBodyBytes)+128)
	assertPromptSocketAbort(
		"authenticated stalled chunked PUT exceeding 64KiB cap",
		http.MethodPut,
		fmt.Sprintf(
			"PUT /usage-service/config HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\nContent-Type: application/json\r\nTransfer-Encoding: chunked\r\n\r\n%x\r\n%s\r\n",
			addr,
			testutil.AdminKey,
			len(overCapChunk),
			overCapChunk,
		),
		http.StatusRequestEntityTooLarge,
	)

	oversizedPatchPrefix := `{"collector":{"queue":"` + strings.Repeat("p", 5000)
	assertPromptSocketAbort(
		"authenticated stalled oversized PATCH",
		http.MethodPatch,
		fmt.Sprintf(
			"PATCH /usage-service/config HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\nContent-Type: application/json\r\nContent-Length: 32768\r\n\r\n%s",
			addr,
			testutil.AdminKey,
			oversizedPatchPrefix,
		),
		http.StatusBadRequest,
	)
}

func TestHandlerPutBodyCapAndJSONValidation(t *testing.T) {
	h, _ := newControllerTestHandler(t)

	reqNilBody := httptest.NewRequest(http.MethodPut, "/usage-service/config", nil)
	reqNilBody.Body = nil
	reqNilBody.Header.Set("Authorization", "Bearer "+testutil.AdminKey)
	recNilBody := httptest.NewRecorder()
	h.ServeHTTP(recNilBody, reqNilBody)
	if recNilBody.Code != http.StatusBadRequest {
		t.Fatalf("nil-body PUT status = %d, want 400 (body=%s)", recNilBody.Code, recNilBody.Body.String())
	}

	reqNilPatchBody := httptest.NewRequest(http.MethodPatch, "/usage-service/config", nil)
	reqNilPatchBody.Body = nil
	reqNilPatchBody.Header.Set("Authorization", "Bearer "+testutil.AdminKey)
	recNilPatchBody := httptest.NewRecorder()
	h.ServeHTTP(recNilPatchBody, reqNilPatchBody)
	if recNilPatchBody.Code != http.StatusBadRequest {
		t.Fatalf("nil-body PATCH status = %d, want 400 (body=%s)", recNilPatchBody.Code, recNilPatchBody.Body.String())
	}

	oversized := `{"config":{"enabled":false},"pad":"` + strings.Repeat("x", int(MaxPutBodyBytes)) + `"}`
	reqOver := httptest.NewRequest(http.MethodPut, "/usage-service/config", strings.NewReader(oversized))
	reqOver.ContentLength = -1
	reqOver.Header.Set("Authorization", "Bearer "+testutil.AdminKey)
	reqOver.Header.Set("Content-Type", "application/json")
	recOver := httptest.NewRecorder()
	h.ServeHTTP(recOver, reqOver)
	if recOver.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("authenticated oversized PUT via MaxBytesError status = %d, want 413 (body=%s)", recOver.Code, recOver.Body.String())
	}

	reqTrailing := httptest.NewRequest(http.MethodPut, "/usage-service/config", strings.NewReader(`{"config":{"enabled":false}}{"extra":true}`))
	reqTrailing.Header.Set("Authorization", "Bearer "+testutil.AdminKey)
	reqTrailing.Header.Set("Content-Type", "application/json")
	recTrailing := httptest.NewRecorder()
	h.ServeHTTP(recTrailing, reqTrailing)
	if recTrailing.Code != http.StatusBadRequest {
		t.Fatalf("trailing-token PUT status = %d, want 400", recTrailing.Code)
	}

	reqInvalidUTF8 := httptest.NewRequest(http.MethodPut, "/usage-service/config", bytes.NewReader([]byte("{\"config\":\xff}")))
	reqInvalidUTF8.Header.Set("Authorization", "Bearer "+testutil.AdminKey)
	reqInvalidUTF8.Header.Set("Content-Type", "application/json")
	recInvalidUTF8 := httptest.NewRecorder()
	h.ServeHTTP(recInvalidUTF8, reqInvalidUTF8)
	if recInvalidUTF8.Code != http.StatusBadRequest {
		t.Fatalf("invalid-utf8 PUT status = %d, want 400", recInvalidUTF8.Code)
	}

	cpaStub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(cpaStub.Close)
	validBody := `{"config":{"cpaConnection":{"cpaBaseUrl":"` + cpaStub.URL + `","managementKey":"test-key"},"collector":{"enabled":false,"collectorMode":"auto","queue":"usage","popSide":"right","batchSize":100,"pollIntervalMs":500,"queryLimit":50000}}}`
	reqValid := httptest.NewRequest(http.MethodPut, "/usage-service/config", strings.NewReader(validBody))
	reqValid.Header.Set("Authorization", "Bearer "+testutil.AdminKey)
	reqValid.Header.Set("Content-Type", "application/json")
	recValid := httptest.NewRecorder()
	h.ServeHTTP(recValid, reqValid)
	if recValid.Code != http.StatusOK {
		t.Fatalf("valid PUT status = %d, want 200 (body=%s)", recValid.Code, recValid.Body.String())
	}
}

func TestHandlerHTTP2RejectionsReuseSingleMultiplexedConnection(t *testing.T) {
	h, st := newControllerTestHandler(t)
	if err := st.SaveSetup(context.Background(), store.Setup{
		CPAUpstreamURL: "http://127.0.0.1:8317",
		ManagementKey:  "cpa-mgmt-key",
	}); err != nil {
		t.Fatalf("save setup: %v", err)
	}

	// Direct HTTP/2 request check: closeUnreadManagerConfigBody must not emit
	// Connection: close when r.ProtoAtLeast(2, 0) is true.
	h2DirectReq := httptest.NewRequest(http.MethodPut, "/usage-service/config", strings.NewReader(`{"config":{"enabled":false}}`))
	h2DirectReq.Proto = "HTTP/2.0"
	h2DirectReq.ProtoMajor = 2
	h2DirectReq.ProtoMinor = 0
	h2DirectRec := httptest.NewRecorder()
	h.ServeHTTP(h2DirectRec, h2DirectReq)
	if h2DirectRec.Code != http.StatusUnauthorized {
		t.Fatalf("direct HTTP/2 unauthenticated PUT status = %d, want 401", h2DirectRec.Code)
	}
	if got := h2DirectRec.Header().Get("Connection"); got != "" {
		t.Fatalf("HTTP/2 rejection emitted illegal Connection header %q", got)
	}

	var newConns atomic.Int32
	ts := httptest.NewUnstartedServer(h)
	ts.EnableHTTP2 = true
	ts.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			newConns.Add(1)
		}
	}
	ts.StartTLS()
	t.Cleanup(ts.Close)

	client := ts.Client()
	if tr, ok := client.Transport.(*http.Transport); ok {
		tr.ForceAttemptHTTP2 = true
	}

	// 1. Unauthenticated oversized PUT over HTTP/2 -> 401 without Connection: close GOAWAY.
	req1, err := http.NewRequest(http.MethodPut, ts.URL+"/usage-service/config", strings.NewReader(strings.Repeat("a", 8192)))
	if err != nil {
		t.Fatal(err)
	}
	resp1, err := client.Do(req1)
	if err != nil {
		t.Fatalf("HTTP/2 unauthenticated PUT: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp1.Body)
	_ = resp1.Body.Close()
	if resp1.ProtoMajor != 2 || resp1.StatusCode != http.StatusUnauthorized {
		t.Fatalf("resp1 = (HTTP/%d, %d), want (HTTP/2, 401)", resp1.ProtoMajor, resp1.StatusCode)
	}

	// 2. Authenticated oversized PUT over HTTP/2 -> 413 on the exact same TCP/TLS connection.
	req2, err := http.NewRequest(http.MethodPut, ts.URL+"/usage-service/config", strings.NewReader(strings.Repeat("b", int(MaxPutBodyBytes)+64)))
	if err != nil {
		t.Fatal(err)
	}
	req2.Header.Set("Authorization", "Bearer "+testutil.AdminKey)
	resp2, err := client.Do(req2)
	if err != nil {
		t.Fatalf("HTTP/2 authenticated oversized PUT: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp2.Body)
	_ = resp2.Body.Close()
	if resp2.ProtoMajor != 2 || resp2.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("resp2 = (HTTP/%d, %d), want (HTTP/2, 413)", resp2.ProtoMajor, resp2.StatusCode)
	}

	// 3. Authenticated unsupported Content-Encoding PUT over HTTP/2 -> 415 on the same connection.
	req3, err := http.NewRequest(http.MethodPut, ts.URL+"/usage-service/config", strings.NewReader(`{"config":{"enabled":false}}`))
	if err != nil {
		t.Fatal(err)
	}
	req3.Header.Set("Authorization", "Bearer "+testutil.AdminKey)
	req3.Header.Set("Content-Encoding", "gzip")
	resp3, err := client.Do(req3)
	if err != nil {
		t.Fatalf("HTTP/2 unsupported Content-Encoding PUT: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp3.Body)
	_ = resp3.Body.Close()
	if resp3.ProtoMajor != 2 || resp3.StatusCode != http.StatusUnsupportedMediaType {
		t.Fatalf("resp3 = (HTTP/%d, %d), want (HTTP/2, 415)", resp3.ProtoMajor, resp3.StatusCode)
	}

	// 4. Unauthenticated GET with body over HTTP/2 -> 401 on the same connection.
	req4, err := http.NewRequest(http.MethodGet, ts.URL+"/usage-service/config", strings.NewReader("ignored"))
	if err != nil {
		t.Fatal(err)
	}
	resp4, err := client.Do(req4)
	if err != nil {
		t.Fatalf("HTTP/2 unauthenticated GET: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp4.Body)
	_ = resp4.Body.Close()
	if resp4.ProtoMajor != 2 || resp4.StatusCode != http.StatusUnauthorized {
		t.Fatalf("resp4 = (HTTP/%d, %d), want (HTTP/2, 401)", resp4.ProtoMajor, resp4.StatusCode)
	}

	// 5. Authenticated oversized PATCH over HTTP/2 -> 400 on the same connection.
	req5, err := http.NewRequest(http.MethodPatch, ts.URL+"/usage-service/config", strings.NewReader(`{"collector":{"queue":"`+strings.Repeat("p", int(MaxPatchBodyBytes)+64)+`"}}`))
	if err != nil {
		t.Fatal(err)
	}
	req5.Header.Set("Authorization", "Bearer "+testutil.AdminKey)
	resp5, err := client.Do(req5)
	if err != nil {
		t.Fatalf("HTTP/2 authenticated oversized PATCH: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp5.Body)
	_ = resp5.Body.Close()
	if resp5.ProtoMajor != 2 || resp5.StatusCode != http.StatusBadRequest {
		t.Fatalf("resp5 = (HTTP/%d, %d), want (HTTP/2, 400)", resp5.ProtoMajor, resp5.StatusCode)
	}

	// 6. Authenticated unsupported Content-Encoding PATCH over HTTP/2 -> 415 on the same connection.
	req6, err := http.NewRequest(http.MethodPatch, ts.URL+"/usage-service/config", strings.NewReader(`{"enabled":false}`))
	if err != nil {
		t.Fatal(err)
	}
	req6.Header.Set("Authorization", "Bearer "+testutil.AdminKey)
	req6.Header.Set("Content-Encoding", "gzip")
	resp6, err := client.Do(req6)
	if err != nil {
		t.Fatalf("HTTP/2 unsupported Content-Encoding PATCH: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp6.Body)
	_ = resp6.Body.Close()
	if resp6.ProtoMajor != 2 || resp6.StatusCode != http.StatusUnsupportedMediaType {
		t.Fatalf("resp6 = (HTTP/%d, %d), want (HTTP/2, 415)", resp6.ProtoMajor, resp6.StatusCode)
	}

	if got := newConns.Load(); got != 1 {
		t.Fatalf("HTTP/2 rejections opened %d TCP connections, want 1 reused connection", got)
	}
}

func TestHandlerGetAndValidateAbortStalledChunkedBodyWhenReadTimeoutZero(t *testing.T) {
	startRawServer := func(t *testing.T, withSetup bool, withAdmin bool) string {
		t.Helper()
		cfg := testutil.NewConfig(t)
		var st *store.Store
		if withAdmin {
			st = testutil.NewStore(t, cfg)
		} else {
			var err error
			st, err = store.Open(cfg.DBPath)
			if err != nil {
				t.Fatalf("open uninitialized store: %v", err)
			}
			t.Cleanup(func() { _ = st.Close() })
		}
		if withSetup {
			cpaStub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusServiceUnavailable)
			}))
			t.Cleanup(cpaStub.Close)
			if err := st.SaveSetup(context.Background(), store.Setup{
				CPAUpstreamURL: cpaStub.URL,
				ManagementKey:  "cpa-mgmt-key",
			}); err != nil {
				t.Fatalf("save setup: %v", err)
			}
		}
		colSvc := collectorservice.New(collectorpkg.NewManager(cfg, st))
		h := &Handler{
			App: &app.Context{
				Config:               cfg,
				Store:                st,
				AdminAuthService:     adminauth.New(cfg, st),
				ManagerConfigService: managerconfigservice.New(cfg, st, colSvc),
			},
		}
		mux := http.NewServeMux()
		mux.HandleFunc("/usage-service/config", middleware.WithCORS(cfg, h.Handle))
		mux.HandleFunc("/v0/management/cpa-connection/validate", middleware.WithCORS(cfg, h.ValidateCPAConnection))
		wrapped := middleware.NoIndex(middleware.Recovery(middleware.RequestLogger(mux)))

		ts := httptest.NewUnstartedServer(wrapped)
		ts.Config.ReadTimeout = 0
		ts.Start()
		t.Cleanup(ts.Close)
		return ts.Listener.Addr().String()
	}

	cases := []struct {
		name       string
		withSetup  bool
		withAdmin  bool
		rawHeaders func(addr string) string
		wantStatus int
	}{
		{
			name:      "pre_setup_unauthenticated_get_with_stalled_chunked_body",
			withSetup: false,
			withAdmin: true,
			rawHeaders: func(addr string) string {
				return "GET /usage-service/config HTTP/1.1\r\n" +
					"Host: " + addr + "\r\n" +
					"Transfer-Encoding: chunked\r\n\r\n" +
					"10\r\npartial"
			},
			wantStatus: http.StatusOK,
		},
		{
			name:      "post_setup_unauthenticated_get_with_stalled_chunked_body",
			withSetup: true,
			withAdmin: true,
			rawHeaders: func(addr string) string {
				return "GET /usage-service/config HTTP/1.1\r\n" +
					"Host: " + addr + "\r\n" +
					"Transfer-Encoding: chunked\r\n\r\n" +
					"10\r\npartial"
			},
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:      "post_setup_authenticated_get_with_stalled_chunked_body",
			withSetup: true,
			withAdmin: true,
			rawHeaders: func(addr string) string {
				return "GET /usage-service/config HTTP/1.1\r\n" +
					"Host: " + addr + "\r\n" +
					"Authorization: Bearer " + testutil.AdminKey + "\r\n" +
					"Transfer-Encoding: chunked\r\n\r\n" +
					"10\r\npartial"
			},
			wantStatus: http.StatusOK,
		},
		{
			name:      "uninitialized_admin_get_authorize_read_error_with_stalled_chunked_body",
			withSetup: false,
			withAdmin: false,
			rawHeaders: func(addr string) string {
				return "GET /usage-service/config HTTP/1.1\r\n" +
					"Host: " + addr + "\r\n" +
					"Transfer-Encoding: chunked\r\n\r\n" +
					"10\r\npartial"
			},
			wantStatus: http.StatusInternalServerError,
		},
		{
			// Unauthenticated wrong-method requests get the same 401 as unknown
			// subpaths; the caller cannot probe supported methods before auth.
			name:      "unauthenticated_wrong_method_validate_with_stalled_chunked_body",
			withSetup: false,
			withAdmin: true,
			rawHeaders: func(addr string) string {
				return "GET /v0/management/cpa-connection/validate HTTP/1.1\r\n" +
					"Host: " + addr + "\r\n" +
					"Transfer-Encoding: chunked\r\n\r\n" +
					"10\r\npartial"
			},
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:      "authenticated_wrong_method_validate_with_stalled_chunked_body",
			withSetup: false,
			withAdmin: true,
			rawHeaders: func(addr string) string {
				return "GET /v0/management/cpa-connection/validate HTTP/1.1\r\n" +
					"Host: " + addr + "\r\n" +
					"Authorization: Bearer " + testutil.AdminKey + "\r\n" +
					"Transfer-Encoding: chunked\r\n\r\n" +
					"10\r\npartial"
			},
			wantStatus: http.StatusMethodNotAllowed,
		},
		{
			name:      "unauthenticated_validate_with_stalled_chunked_body",
			withSetup: false,
			withAdmin: true,
			rawHeaders: func(addr string) string {
				return "POST /v0/management/cpa-connection/validate HTTP/1.1\r\n" +
					"Host: " + addr + "\r\n" +
					"Transfer-Encoding: chunked\r\n\r\n" +
					"10\r\npartial"
			},
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:      "authenticated_validate_with_stalled_chunked_body",
			withSetup: false,
			withAdmin: true,
			rawHeaders: func(addr string) string {
				return "POST /v0/management/cpa-connection/validate HTTP/1.1\r\n" +
					"Host: " + addr + "\r\n" +
					"Authorization: Bearer " + testutil.AdminKey + "\r\n" +
					"Transfer-Encoding: chunked\r\n\r\n" +
					"10\r\npartial"
			},
			wantStatus: http.StatusConflict,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			addr := startRawServer(t, tc.withSetup, tc.withAdmin)
			conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
			if _, err := io.WriteString(conn, tc.rawHeaders(addr)); err != nil {
				t.Fatal(err)
			}
			resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
			if err != nil {
				t.Fatalf("read response timed out or failed: %v", err)
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != tc.wantStatus {
				t.Fatalf("status = %d, want %d", resp.StatusCode, tc.wantStatus)
			}
			if !resp.Close {
				t.Fatalf("expected Connection: close on HTTP/1.1 stalled-body response")
			}
		})
	}
}

func TestHandlerPutAndPatchRejectUnsupportedContentEncoding(t *testing.T) {
	h, _ := newControllerTestHandler(t)
	cpaStub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(cpaStub.Close)
	validPutBody := `{"config":{"cpaConnection":{"cpaBaseUrl":"` + cpaStub.URL + `","managementKey":"test-key"},"collector":{"enabled":false,"collectorMode":"auto","queue":"usage","popSide":"right","batchSize":100,"pollIntervalMs":500,"queryLimit":50000}}}`
	validPatchBody := `{"enabled":false}`

	for _, tc := range []struct {
		name        string
		method      string
		connections []string
		encodings   []string
		want        int
	}{
		{name: "put_identity_allowed", method: http.MethodPut, encodings: []string{"identity"}, want: http.StatusOK},
		{name: "put_identity_uppercase_allowed", method: http.MethodPut, encodings: []string{"IDENTITY"}, want: http.StatusOK},
		{name: "put_gzip_rejected", method: http.MethodPut, encodings: []string{"gzip"}, want: http.StatusUnsupportedMediaType},
		{name: "put_deflate_rejected", method: http.MethodPut, encodings: []string{"deflate"}, want: http.StatusUnsupportedMediaType},
		{name: "put_br_rejected", method: http.MethodPut, encodings: []string{"br"}, want: http.StatusUnsupportedMediaType},
		{name: "put_zstd_rejected", method: http.MethodPut, encodings: []string{"zstd"}, want: http.StatusUnsupportedMediaType},
		{name: "put_mixed_identity_gzip_rejected", method: http.MethodPut, encodings: []string{"identity, gzip"}, want: http.StatusUnsupportedMediaType},
		{name: "put_multi_header_identity_gzip_rejected", method: http.MethodPut, encodings: []string{"identity", "gzip"}, want: http.StatusUnsupportedMediaType},
		{name: "put_blank_content_encoding_rejected", method: http.MethodPut, encodings: []string{"   "}, want: http.StatusUnsupportedMediaType},
		{name: "put_connection_nominated_token_rejected", method: http.MethodPut, encodings: []string{"connection-nominated"}, want: http.StatusUnsupportedMediaType},
		{name: "put_connection_nominates_content_encoding_rejected", method: http.MethodPut, connections: []string{"Content-Encoding"}, want: http.StatusUnsupportedMediaType},
		{name: "put_connection_nominates_content_encoding_with_identity_rejected", method: http.MethodPut, connections: []string{"keep-alive, content-encoding"}, encodings: []string{"identity"}, want: http.StatusUnsupportedMediaType},
		{name: "patch_identity_allowed", method: http.MethodPatch, encodings: []string{"identity"}, want: http.StatusOK},
		{name: "patch_gzip_rejected", method: http.MethodPatch, encodings: []string{"gzip"}, want: http.StatusUnsupportedMediaType},
		{name: "patch_connection_nominated_rejected", method: http.MethodPatch, connections: []string{"Content-Encoding"}, encodings: []string{"identity"}, want: http.StatusUnsupportedMediaType},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var body io.Reader = strings.NewReader(validPutBody)
			if tc.method == http.MethodPatch {
				body = strings.NewReader(validPatchBody)
			}
			var spy *failIfReadBody
			if tc.want != http.StatusOK {
				spy = &failIfReadBody{}
				body = spy
			}
			req := httptest.NewRequest(tc.method, "/usage-service/config", body)
			req.Header.Set("Authorization", "Bearer "+testutil.AdminKey)
			req.Header.Set("Content-Type", "application/json")
			for _, conn := range tc.connections {
				req.Header.Add("Connection", conn)
			}
			for _, enc := range tc.encodings {
				req.Header.Add("Content-Encoding", enc)
			}
			rr := httptest.NewRecorder()
			h.ServeHTTP(rr, req)
			if rr.Code != tc.want {
				t.Fatalf("status = %d, want %d (body=%q)", rr.Code, tc.want, rr.Body.String())
			}
			if got := rr.Header().Values(middleware.RobotsTagHeader); len(got) != 1 || got[0] != middleware.NoIndexRobotsTag {
				t.Fatalf("X-Robots-Tag = %v, want [%q]", got, middleware.NoIndexRobotsTag)
			}
			if spy != nil && spy.reads.Load() != 0 {
				t.Fatalf("rejected Content-Encoding read body %d times, want 0", spy.reads.Load())
			}
		})
	}
}

func TestHandlerPatchRejectsKnownOversizedContentLengthWithoutReading(t *testing.T) {
	h, _ := newControllerTestHandler(t)

	for _, tc := range []struct {
		name           string
		protoMajor     int
		proto          string
		wantConnection string
	}{
		{
			name:           "http11_sets_connection_close",
			protoMajor:     1,
			proto:          "HTTP/1.1",
			wantConnection: "close",
		},
		{
			name:           "http2_omits_connection_close",
			protoMajor:     2,
			proto:          "HTTP/2.0",
			wantConnection: "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spy := &failIfReadBody{}
			req := httptest.NewRequest(http.MethodPatch, "/usage-service/config", spy)
			req.Proto = tc.proto
			req.ProtoMajor = tc.protoMajor
			req.ProtoMinor = 0
			if tc.protoMajor == 1 {
				req.ProtoMinor = 1
			}
			req.ContentLength = MaxPatchBodyBytes + 1
			req.Header.Set("Authorization", "Bearer "+testutil.AdminKey)
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400 (body=%q)", rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), "exactly one of enabled, collector, or retention is required") {
				t.Fatalf("unexpected error body: %q", rec.Body.String())
			}
			if got := spy.reads.Load(); got != 0 {
				t.Fatalf("read body %d times, want 0", got)
			}
			if got := rec.Header().Get("Connection"); got != tc.wantConnection {
				t.Fatalf("Connection = %q, want %q", got, tc.wantConnection)
			}
		})
	}
}

func TestHandlerEmbeddedRuntimeModeRejectsNonSubscribeAndExposesRuntimeMode(t *testing.T) {
	cfg := testutil.NewConfig(t)
	st := testutil.NewStore(t, cfg)
	colSvc := collectorservice.New(collectorpkg.NewManager(cfg, st))
	t.Cleanup(func() { _ = colSvc.StopAndWait(context.Background()) })
	cpaStub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"usage-statistics-enabled":true,"redis-usage-queue-retention-seconds":60}`))
	}))
	t.Cleanup(cpaStub.Close)

	seed := store.ManagerConfig{
		CPAConnection: store.ManagerCPAConnectionConfig{
			CPABaseURL:    cpaStub.URL,
			ManagementKey: "test-key",
		},
		Collector: store.ManagerCollectorConfig{
			Enabled:        managerconfigservice.BoolPtr(false),
			CollectorMode:  "http",
			Queue:          "usage",
			PopSide:        "right",
			BatchSize:      100,
			PollIntervalMS: 500,
			QueryLimit:     50000,
		},
	}
	if err := st.SaveManagerConfigAndSetup(t.Context(), seed, managerconfigservice.SetupFromManagerConfig(seed)); err != nil {
		t.Fatalf("seed SaveManagerConfigAndSetup: %v", err)
	}

	mgrSvc := managerconfigservice.New(cfg, st, colSvc)
	mgrSvc.UseExternalCollectorLifecycle()
	mgrSvc.SetRuntimeModeResolver(func(context.Context) (model.RuntimeMode, error) {
		return model.RuntimeModeEmbedded, nil
	})
	h := &Handler{
		App: &app.Context{
			Config:               cfg,
			Store:                st,
			AdminAuthService:     adminauth.New(cfg, st),
			ManagerConfigService: mgrSvc,
		},
	}
	handler := middleware.NoIndex(middleware.Recovery(middleware.RequestLogger(requestbody.Middleware(requestbody.DefaultReadIdleTimeout, middleware.WithCORS(cfg, h.Handle)))))

	getReq := httptest.NewRequest(http.MethodGet, "/usage-service/config", nil)
	getReq.Header.Set("Authorization", "Bearer "+testutil.AdminKey)
	getRec := httptest.NewRecorder()
	handler.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET status = %d, want 200 (body=%s)", getRec.Code, getRec.Body.String())
	}
	if !strings.Contains(getRec.Body.String(), `"runtimeMode":"embedded"`) || !strings.Contains(getRec.Body.String(), `"collectorMode":"subscribe"`) {
		t.Fatalf("unexpected GET body: %s", getRec.Body.String())
	}

	badPut := httptest.NewRequest(http.MethodPut, "/usage-service/config", strings.NewReader(`{"config":{"cpaConnection":{"cpaBaseUrl":"`+cpaStub.URL+`","managementKey":"test-key"},"collector":{"enabled":false,"collectorMode":"http","queue":"usage","popSide":"right","batchSize":100,"pollIntervalMs":500,"queryLimit":50000}}}`))
	badPut.Header.Set("Authorization", "Bearer "+testutil.AdminKey)
	badPut.Header.Set("Content-Type", "application/json")
	badPutRec := httptest.NewRecorder()
	handler.ServeHTTP(badPutRec, badPut)
	if badPutRec.Code != http.StatusBadRequest || !strings.Contains(badPutRec.Body.String(), `"embedded_collector_mode_locked"`) {
		t.Fatalf("PUT non-subscribe status=%d body=%s, want 400 embedded_collector_mode_locked", badPutRec.Code, badPutRec.Body.String())
	}

	badPatch := httptest.NewRequest(http.MethodPatch, "/usage-service/config", strings.NewReader(`{"collector":{"collectorMode":"auto"}}`))
	badPatch.Header.Set("Authorization", "Bearer "+testutil.AdminKey)
	badPatch.Header.Set("Content-Type", "application/json")
	badPatchRec := httptest.NewRecorder()
	handler.ServeHTTP(badPatchRec, badPatch)
	if badPatchRec.Code != http.StatusBadRequest || !strings.Contains(badPatchRec.Body.String(), `"embedded_collector_mode_locked"`) {
		t.Fatalf("PATCH non-subscribe status=%d body=%s, want 400 embedded_collector_mode_locked", badPatchRec.Code, badPatchRec.Body.String())
	}

	goodPut := httptest.NewRequest(http.MethodPut, "/usage-service/config", strings.NewReader(`{"config":{"cpaConnection":{"cpaBaseUrl":"`+cpaStub.URL+`","managementKey":"test-key"},"collector":{"enabled":false,"collectorMode":"subscribe","queue":"usage","popSide":"right","batchSize":100,"pollIntervalMs":500,"queryLimit":50000}}}`))
	goodPut.Header.Set("Authorization", "Bearer "+testutil.AdminKey)
	goodPut.Header.Set("Content-Type", "application/json")
	goodPutRec := httptest.NewRecorder()
	handler.ServeHTTP(goodPutRec, goodPut)
	if goodPutRec.Code != http.StatusOK || !strings.Contains(goodPutRec.Body.String(), `"runtimeMode":"embedded"`) {
		t.Fatalf("PUT subscribe status=%d body=%s, want 200", goodPutRec.Code, goodPutRec.Body.String())
	}
}

func TestHandlerRuntimeModeResolverErrorFailsClosed(t *testing.T) {
	cfg := testutil.NewConfig(t)
	st := testutil.NewStore(t, cfg)
	colSvc := collectorservice.New(collectorpkg.NewManager(cfg, st))
	t.Cleanup(func() { _ = colSvc.StopAndWait(context.Background()) })
	mgrSvc := managerconfigservice.New(cfg, st, colSvc)
	mgrSvc.UseExternalCollectorLifecycle()
	mgrSvc.SetRuntimeModeResolver(func(context.Context) (model.RuntimeMode, error) {
		return "", errors.New("authority store unavailable")
	})
	h := &Handler{
		App: &app.Context{
			Config:               cfg,
			Store:                st,
			AdminAuthService:     adminauth.New(cfg, st),
			ManagerConfigService: mgrSvc,
		},
	}
	handler := middleware.NoIndex(middleware.Recovery(middleware.RequestLogger(requestbody.Middleware(requestbody.DefaultReadIdleTimeout, middleware.WithCORS(cfg, h.Handle)))))

	getReq := httptest.NewRequest(http.MethodGet, "/usage-service/config", nil)
	getReq.Header.Set("Authorization", "Bearer "+testutil.AdminKey)
	getRec := httptest.NewRecorder()
	handler.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusInternalServerError {
		t.Fatalf("GET on resolver error status = %d, want 500 (body=%s)", getRec.Code, getRec.Body.String())
	}

	putReq := httptest.NewRequest(http.MethodPut, "/usage-service/config", strings.NewReader(`{"config":{"cpaConnection":{"cpaBaseUrl":"http://127.0.0.1:8317","managementKey":"test-key"},"collector":{"enabled":false,"collectorMode":"http","queue":"usage","popSide":"right","batchSize":100,"pollIntervalMs":500,"queryLimit":50000}}}`))
	putReq.Header.Set("Authorization", "Bearer "+testutil.AdminKey)
	putReq.Header.Set("Content-Type", "application/json")
	putRec := httptest.NewRecorder()
	handler.ServeHTTP(putRec, putReq)
	if putRec.Code != http.StatusInternalServerError {
		t.Fatalf("PUT on resolver error status = %d, want 500 (body=%s)", putRec.Code, putRec.Body.String())
	}

	patchReq := httptest.NewRequest(http.MethodPatch, "/usage-service/config", strings.NewReader(`{"collector":{"collectorMode":"http"}}`))
	patchReq.Header.Set("Authorization", "Bearer "+testutil.AdminKey)
	patchReq.Header.Set("Content-Type", "application/json")
	patchRec := httptest.NewRecorder()
	handler.ServeHTTP(patchRec, patchReq)
	if patchRec.Code != http.StatusInternalServerError {
		t.Fatalf("PATCH on resolver error status = %d, want 500 (body=%s)", patchRec.Code, patchRec.Body.String())
	}
}
