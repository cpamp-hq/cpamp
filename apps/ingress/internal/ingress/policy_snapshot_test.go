package ingress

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
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestGatewayAdmitterConcurrentReadsAndBackgroundRefresh(t *testing.T) {
	routes := &FreshRoutes{}
	routes.state = committedProjection()

	var queries atomic.Int32
	admitter := NewGatewayAdmitter(routes, func(context.Context) (FreshAuthority, error) {
		queries.Add(1)
		return admittedReply(routes.State()), nil
	}, 400*time.Millisecond)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	admitter.Start(ctx)

	if !admitter.Admitted(ctx) {
		t.Fatal("initial cold-start admission failed")
	}

	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 200 {
				if !admitter.Admitted(ctx) {
					t.Error("concurrent hot-path read unexpectedly denied")
					return
				}
			}
		}()
	}
	wg.Wait()

	deadline := time.Now().Add(2 * time.Second)
	for queries.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(25 * time.Millisecond)
	}
	if queries.Load() < 2 {
		t.Fatalf("expected background refresh to run, queries=%d", queries.Load())
	}
}

func TestDecodePolicySnapshotRejectsUnknownFields(t *testing.T) {
	raw := `{
		"schemaVersion": 1,
		"installationId": "inst-1",
		"revision": 1,
		"generatedAtMs": 1700000000000,
		"expiresAtMs": 1700000060000,
		"keys": [],
		"unexpectedField": true
	}`
	if _, err := DecodePolicySnapshot(strings.NewReader(raw)); err == nil {
		t.Fatal("expected unknown field to be rejected")
	}
}

func TestPolicyStoreValidationAndMonotonicRevision(t *testing.T) {
	now := time.UnixMilli(1_700_000_010_000)
	store := NewPolicyStore(nil, WithExpectedInstallationID(func() string { return "inst-1" }))
	store.now = func() time.Time { return now }

	base := PolicySnapshot{
		SchemaVersion:  1,
		InstallationID: "inst-1",
		Revision:       5,
		GeneratedAtMs:  1_700_000_000_000,
		ExpiresAtMs:    1_700_000_060_000,
		Keys: []PolicyKeyEntry{
			{KeyID: "key-1", KeyDigest: HashAPIKey("sk-active"), Lifecycle: KeyLifecycleActive},
		},
	}

	// Wrong schema version
	badSchema := base
	badSchema.SchemaVersion = 5
	if err := store.Apply(badSchema); err == nil {
		t.Fatal("expected unsupported schemaVersion to fail")
	}

	// Wrong installation ID
	badInstall := base
	badInstall.InstallationID = "inst-other"
	if err := store.Apply(badInstall); err == nil {
		t.Fatal("expected installationId mismatch to fail")
	}

	// Valid revision 5
	if err := store.Apply(base); err != nil {
		t.Fatalf("Apply valid snapshot failed: %v", err)
	}

	// Older revision 4 must be rejected
	older := base
	older.Revision = 4
	if err := store.Apply(older); err == nil {
		t.Fatal("expected older revision to be rejected")
	}

	// Equal revision 5 is allowed (monotonic non-decreasing)
	if err := store.Apply(base); err != nil {
		t.Fatalf("expected equal revision to be accepted: %v", err)
	}

	// Newer revision 6 is accepted
	newer := base
	newer.Revision = 6
	if err := store.Apply(newer); err != nil {
		t.Fatalf("expected newer revision to be accepted: %v", err)
	}
	got, ok := store.Snapshot()
	if !ok || got.Revision != 6 {
		t.Fatalf("Snapshot() = (%+v, %v), want revision 6", got, ok)
	}
}

func TestPolicyStoreExpiryAndKeyLifecycles(t *testing.T) {
	now := time.UnixMilli(1_700_000_010_000)
	store := NewPolicyStore(nil)
	store.now = func() time.Time { return now }

	snap := PolicySnapshot{
		SchemaVersion:  1,
		InstallationID: "inst-1",
		Revision:       3,
		GeneratedAtMs:  1_700_000_000_000,
		ExpiresAtMs:    1_700_000_060_000,
		Keys: []PolicyKeyEntry{
			{KeyID: "k-active", KeyDigest: HashAPIKey("sk-active"), Lifecycle: KeyLifecycleActive, ExpiresAtMs: 0},
			{KeyID: "k-expiring", KeyDigest: HashAPIKey("sk-expiring"), Lifecycle: KeyLifecycleActive, ExpiresAtMs: 1_700_000_020_000},
			{KeyID: "k-paused", KeyDigest: HashAPIKey("sk-paused"), Lifecycle: KeyLifecyclePaused},
			{KeyID: "k-revoked", KeyDigest: HashAPIKey("sk-revoked"), Lifecycle: KeyLifecycleRevoked},
			{KeyID: "k-expired", KeyDigest: HashAPIKey("sk-expired"), Lifecycle: KeyLifecycleExpired},
		},
	}
	if err := store.Apply(snap); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	// Active via Authorization: Bearer
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req.Header.Set("Authorization", "Bearer sk-active")
	dec := store.EvaluateRequest(req)
	if !dec.Allowed || dec.KeyID != "k-active" || dec.Revision != 3 {
		t.Fatalf("active bearer decision = %+v, want allowed k-active rev 3", dec)
	}

	// Active via x-api-key
	req = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	req.Header.Set("x-api-key", "sk-active")
	dec = store.EvaluateRequest(req)
	if !dec.Allowed || dec.KeyID != "k-active" || dec.Revision != 3 {
		t.Fatalf("active x-api-key decision = %+v, want allowed k-active rev 3", dec)
	}

	// Paused -> 403 client_key_paused
	req = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req.Header.Set("Authorization", "Bearer sk-paused")
	dec = store.EvaluateRequest(req)
	if dec.Allowed || dec.StatusCode != http.StatusForbidden || dec.ErrorCode != "client_key_paused" {
		t.Fatalf("paused decision = %+v, want 403 client_key_paused", dec)
	}

	// Revoked -> 403 client_key_revoked
	req = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req.Header.Set("Authorization", "Bearer sk-revoked")
	dec = store.EvaluateRequest(req)
	if dec.Allowed || dec.StatusCode != http.StatusForbidden || dec.ErrorCode != "client_key_revoked" {
		t.Fatalf("revoked decision = %+v, want 403 client_key_revoked", dec)
	}

	// Expired lifecycle -> 403 client_key_expired
	req = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req.Header.Set("Authorization", "Bearer sk-expired")
	dec = store.EvaluateRequest(req)
	if dec.Allowed || dec.StatusCode != http.StatusForbidden || dec.ErrorCode != "client_key_expired" {
		t.Fatalf("expired decision = %+v, want 403 client_key_expired", dec)
	}

	// Active key whose ExpiresAtMs has elapsed -> 403 client_key_expired
	now = time.UnixMilli(1_700_000_020_000)
	req = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req.Header.Set("Authorization", "Bearer sk-expiring")
	dec = store.EvaluateRequest(req)
	if dec.Allowed || dec.StatusCode != http.StatusForbidden || dec.ErrorCode != "client_key_expired" {
		t.Fatalf("time-expired key decision = %+v, want 403 client_key_expired", dec)
	}

	// Snapshot itself expired -> fail-closed 503 policy_snapshot_expired
	now = time.UnixMilli(1_700_000_060_000)
	req = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req.Header.Set("Authorization", "Bearer sk-active")
	dec = store.EvaluateRequest(req)
	if dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable || dec.ErrorCode != "policy_snapshot_expired" {
		t.Fatalf("expired snapshot decision = %+v, want 503 policy_snapshot_expired", dec)
	}
}

func TestHandlerStripsUntrustedIdentityHeadersAndInjectsTrustedHeaders(t *testing.T) {
	var seenKeyID atomic.Value
	var seenRevision atomic.Value
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenKeyID.Store(r.Header.Get(HeaderClientKeyID))
		seenRevision.Store(r.Header.Get(HeaderPolicyRevision))
		w.WriteHeader(http.StatusOK)
	}))
	defer gateway.Close()

	manager := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenKeyID.Store(r.Header.Get(HeaderClientKeyID))
		seenRevision.Store(r.Header.Get(HeaderPolicyRevision))
		w.WriteHeader(http.StatusOK)
	}))
	defer manager.Close()

	managerURL, _ := url.Parse(manager.URL)
	gatewayURL, _ := url.Parse(gateway.URL)
	logger := log.New(io.Discard, "", 0)

	h := NewHandler(NewTransitionalClassifier(), managerURL, gatewayURL, logger)

	// 1. Without PolicyStore: client-supplied internal headers must be stripped on gateway route.
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req.Header.Set(HeaderClientKeyID, "forged-key-id")
	req.Header.Set(HeaderPolicyRevision, "999")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if got := seenKeyID.Load().(string); got != "" {
		t.Fatalf("untrusted %s was not stripped: %q", HeaderClientKeyID, got)
	}
	if got := seenRevision.Load().(string); got != "" {
		t.Fatalf("untrusted %s was not stripped: %q", HeaderPolicyRevision, got)
	}

	// 2. With PolicyStore: active key gets trusted headers injected; paused key gets 403.
	store := NewPolicyStore(nil)
	store.now = func() time.Time { return time.UnixMilli(1_700_000_010_000) }
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  1,
		InstallationID: "inst-1",
		Revision:       7,
		GeneratedAtMs:  1_700_000_000_000,
		ExpiresAtMs:    1_700_000_060_000,
		Keys: []PolicyKeyEntry{
			{KeyID: "canonical-key-1", KeyDigest: HashAPIKey("sk-good"), Lifecycle: KeyLifecycleActive},
			{KeyID: "canonical-key-2", KeyDigest: HashAPIKey("sk-paused"), Lifecycle: KeyLifecyclePaused},
		},
	}); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}
	h.EnablePolicyStore(store)

	req = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req.Header.Set("Authorization", "Bearer sk-good")
	req.Header.Set(HeaderClientKeyID, "forged-key-id")
	req.Header.Set(HeaderPolicyRevision, "999")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("active key status = %d, want 200", rec.Code)
	}
	if got := seenKeyID.Load().(string); got != "canonical-key-1" {
		t.Fatalf("%s = %q, want canonical-key-1", HeaderClientKeyID, got)
	}
	if got := seenRevision.Load().(string); got != "7" {
		t.Fatalf("%s = %q, want 7", HeaderPolicyRevision, got)
	}

	req = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req.Header.Set("Authorization", "Bearer sk-paused")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("paused key status = %d, want 403", rec.Code)
	}
	var errBody struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &errBody); err != nil {
		t.Fatalf("decode error body: %v", err)
	}
	if errBody.Error.Code != "client_key_paused" {
		t.Fatalf("error code = %q, want client_key_paused", errBody.Error.Code)
	}
}

func TestWebSocketConnectionRevocationFenceClosesRevokedKey(t *testing.T) {
	// Upstream server that accepts HTTP Upgrade (websocket) and keeps the connection open.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			http.Error(w, "no hijack", http.StatusInternalServerError)
			return
		}
		conn, rw, err := hj.Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
		_ = rw.Flush()
		_, _ = io.Copy(io.Discard, conn)
	}))
	defer upstream.Close()

	manager := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer manager.Close()

	managerURL, _ := url.Parse(manager.URL)
	gatewayURL, _ := url.Parse(upstream.URL)
	logger := log.New(io.Discard, "", 0)

	store := NewPolicyStore(nil)
	store.now = func() time.Time { return time.UnixMilli(1_700_000_010_000) }
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  1,
		InstallationID: "inst-1",
		Revision:       1,
		GeneratedAtMs:  1_700_000_000_000,
		ExpiresAtMs:    1_700_000_060_000,
		Keys: []PolicyKeyEntry{
			{KeyID: "key-a", KeyDigest: HashAPIKey("sk-ws-a"), Lifecycle: KeyLifecycleActive},
			{KeyID: "key-b", KeyDigest: HashAPIKey("sk-ws-b"), Lifecycle: KeyLifecycleActive},
		},
	}); err != nil {
		t.Fatalf("Apply rev 1 failed: %v", err)
	}

	h := NewHandler(NewTransitionalClassifier(), managerURL, gatewayURL, logger)
	h.EnablePolicyStore(store)

	ingressServer := httptest.NewServer(h)
	defer ingressServer.Close()

	dialWS := func(apiKey string) net.Conn {
		t.Helper()
		u, _ := url.Parse(ingressServer.URL)
		conn, err := net.DialTimeout("tcp", u.Host, 2*time.Second)
		if err != nil {
			t.Fatalf("dial ingress: %v", err)
		}
		reqStr := "GET /v1/realtime HTTP/1.1\r\n" +
			"Host: " + u.Host + "\r\n" +
			"Connection: Upgrade\r\n" +
			"Upgrade: websocket\r\n" +
			"Authorization: Bearer " + apiKey + "\r\n\r\n"
		if _, err := conn.Write([]byte(reqStr)); err != nil {
			conn.Close()
			t.Fatalf("write upgrade request: %v", err)
		}
		br := bufio.NewReader(conn)
		line, err := br.ReadString('\n')
		if err != nil || !strings.Contains(line, "101") {
			conn.Close()
			t.Fatalf("upgrade response = %q, err = %v", line, err)
		}
		for {
			hdr, err := br.ReadString('\n')
			if err != nil {
				conn.Close()
				t.Fatalf("read upgrade header: %v", err)
			}
			if hdr == "\r\n" {
				break
			}
		}
		return conn
	}

	connA := dialWS("sk-ws-a")
	defer connA.Close()
	connB := dialWS("sk-ws-b")
	defer connB.Close()

	// Apply rev 2: revoke key-a, keep key-b active.
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  1,
		InstallationID: "inst-1",
		Revision:       2,
		GeneratedAtMs:  1_700_000_011_000,
		ExpiresAtMs:    1_700_000_071_000,
		Keys: []PolicyKeyEntry{
			{KeyID: "key-a", KeyDigest: HashAPIKey("sk-ws-a"), Lifecycle: KeyLifecycleRevoked},
			{KeyID: "key-b", KeyDigest: HashAPIKey("sk-ws-b"), Lifecycle: KeyLifecycleActive},
		},
	}); err != nil {
		t.Fatalf("Apply rev 2 failed: %v", err)
	}

	// connA must be closed promptly with EOF or net.ErrClosed (never timeout).
	_ = connA.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 16)
	_, readErr := connA.Read(buf)
	if readErr == nil {
		t.Fatal("expected revoked key-a WebSocket connection to be closed")
	}
	if errors.Is(readErr, os.ErrDeadlineExceeded) {
		t.Fatalf("expected revoked key-a WebSocket connection to close with EOF/ErrClosed, got timeout: %v", readErr)
	}
	if netErr, ok := readErr.(net.Error); ok && netErr.Timeout() {
		t.Fatalf("expected revoked key-a WebSocket connection to close with EOF/ErrClosed, got net timeout: %v", readErr)
	}
	if !errors.Is(readErr, io.EOF) && !errors.Is(readErr, net.ErrClosed) {
		t.Fatalf("expected io.EOF or net.ErrClosed for revoked key-a, got: %v", readErr)
	}
	// connB must still be open (Read times out rather than EOF).
	_ = connB.SetReadDeadline(time.Now().Add(150 * time.Millisecond))
	_, err := connB.Read(buf)
	if netErr, ok := err.(net.Error); !ok || !netErr.Timeout() {
		t.Fatalf("expected active key-b WebSocket connection to stay open, got err=%v", err)
	}
}

func TestPolicyStoreBackgroundPollingAndConcurrentEvaluation(t *testing.T) {
	var rev atomic.Int64
	rev.Store(1)
	manager := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != PolicySnapshotPath {
			http.NotFound(w, r)
			return
		}
		currentRev := rev.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(PolicySnapshot{
			SchemaVersion:  1,
			InstallationID: "inst-bg",
			Revision:       currentRev,
			GeneratedAtMs:  time.Now().UnixMilli(),
			ExpiresAtMs:    time.Now().Add(time.Minute).UnixMilli(),
			Keys: []PolicyKeyEntry{
				{KeyID: "key-bg", KeyDigest: HashAPIKey("sk-bg"), Lifecycle: KeyLifecycleActive},
			},
		})
	}))
	defer manager.Close()

	managerURL, _ := url.Parse(manager.URL)
	store := NewPolicyStore(
		NewManagerPolicyFetcher(managerURL, nil),
		WithPolicyPollInterval(25*time.Millisecond),
	)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	store.Start(ctx)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if snap, ok := store.Snapshot(); ok && snap.Revision >= 3 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
			req.Header.Set("Authorization", "Bearer sk-bg")
			for range 100 {
				dec := store.EvaluateRequest(req)
				if !dec.Allowed || dec.KeyID != "key-bg" {
					t.Errorf("unexpected decision: %+v", dec)
					return
				}
			}
		}()
	}
	wg.Wait()
}

func TestPolicyStoreColdStartFailClosedAndRecovery(t *testing.T) {
	var shouldFail atomic.Bool
	shouldFail.Store(true)

	store := NewPolicyStore(
		func(ctx context.Context) (PolicySnapshot, error) {
			if shouldFail.Load() {
				return PolicySnapshot{}, errors.New("manager unavailable")
			}
			now := time.Now()
			return PolicySnapshot{
				SchemaVersion:  1,
				InstallationID: "inst-cold",
				Revision:       1,
				GeneratedAtMs:  now.UnixMilli(),
				ExpiresAtMs:    now.Add(time.Minute).UnixMilli(),
				Keys: []PolicyKeyEntry{
					{KeyID: "key-cold", KeyDigest: HashAPIKey("sk-cold"), Lifecycle: KeyLifecycleActive},
				},
			}, nil
		},
		WithPolicyFailClosedOnEmpty(true),
		WithPolicyPollInterval(20*time.Millisecond),
	)

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req.Header.Set("Authorization", "Bearer sk-cold")

	// Before Start: cold-start missing snapshot must return 503 policy_snapshot_unavailable.
	dec := store.EvaluateRequest(req)
	if dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable || dec.ErrorCode != "policy_snapshot_unavailable" {
		t.Fatalf("cold-start decision = %+v, want 503 policy_snapshot_unavailable", dec)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	store.Start(ctx)

	// While initial refreshes continuously fail, requests stay 503 policy_snapshot_unavailable.
	time.Sleep(60 * time.Millisecond)
	dec = store.EvaluateRequest(req)
	if dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable || dec.ErrorCode != "policy_snapshot_unavailable" {
		t.Fatalf("during failing refresh decision = %+v, want 503 policy_snapshot_unavailable", dec)
	}

	// Once Manager recovers, snapshot loads and request is allowed.
	shouldFail.Store(false)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		dec = store.EvaluateRequest(req)
		if dec.Allowed && dec.KeyID == "key-cold" {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("expected request to succeed after snapshot recovery, last decision = %+v", dec)
}

func TestClientAPIKeyExtractionConflictAndUnknownPolicies(t *testing.T) {
	now := time.UnixMilli(1_700_000_010_000)
	store := NewPolicyStore(
		nil,
		WithPolicyFailClosedOnEmpty(true),
		WithPolicyFailClosedOnUnknown(true),
	)
	store.now = func() time.Time { return now }
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  1,
		InstallationID: "inst-1",
		Revision:       1,
		GeneratedAtMs:  1_700_000_000_000,
		ExpiresAtMs:    1_700_000_060_000,
		Keys: []PolicyKeyEntry{
			{KeyID: "key-1", KeyDigest: HashAPIKey("sk-one"), Lifecycle: KeyLifecycleActive},
		},
	}); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	// Supported credential locations: Authorization Bearer, X-Api-Key, x-goog-api-key, query key.
	cases := []struct {
		name string
		req  func() *http.Request
	}{
		{
			name: "bearer",
			req: func() *http.Request {
				r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
				r.Header.Set("Authorization", "Bearer sk-one")
				return r
			},
		},
		{
			name: "x-api-key",
			req: func() *http.Request {
				r := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
				r.Header.Set("X-Api-Key", "sk-one")
				return r
			},
		},
		{
			name: "x-goog-api-key",
			req: func() *http.Request {
				r := httptest.NewRequest(http.MethodPost, "/v1beta/models", nil)
				r.Header.Set("x-goog-api-key", "sk-one")
				return r
			},
		},
		{
			name: "query-key",
			req: func() *http.Request {
				return httptest.NewRequest(http.MethodPost, "/v1beta/models?key=sk-one", nil)
			},
		},
		{
			name: "matching-multiple-locations",
			req: func() *http.Request {
				r := httptest.NewRequest(http.MethodPost, "/v1beta/models?key=sk-one", nil)
				r.Header.Set("Authorization", "Bearer sk-one")
				r.Header.Set("X-Api-Key", "sk-one")
				r.Header.Set("x-goog-api-key", "sk-one")
				return r
			},
		},
	}
	for _, tc := range cases {
		dec := store.EvaluateRequest(tc.req())
		if !dec.Allowed || dec.KeyID != "key-1" {
			t.Fatalf("%s: decision = %+v, want allowed key-1", tc.name, dec)
		}
	}

	// Conflicting credentials across locations -> 401 client_key_ambiguous.
	conflictReq := httptest.NewRequest(http.MethodPost, "/v1beta/models?key=sk-two", nil)
	conflictReq.Header.Set("Authorization", "Bearer sk-one")
	dec := store.EvaluateRequest(conflictReq)
	if dec.Allowed || dec.StatusCode != http.StatusUnauthorized || dec.ErrorCode != "client_key_ambiguous" {
		t.Fatalf("conflict decision = %+v, want 401 client_key_ambiguous", dec)
	}

	// Missing credential -> 401 client_key_missing.
	missingReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	dec = store.EvaluateRequest(missingReq)
	if dec.Allowed || dec.StatusCode != http.StatusUnauthorized || dec.ErrorCode != "client_key_missing" {
		t.Fatalf("missing decision = %+v, want 401 client_key_missing", dec)
	}

	// Unknown credential -> 401 client_key_unknown.
	unknownReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	unknownReq.Header.Set("X-Api-Key", "sk-unknown")
	dec = store.EvaluateRequest(unknownReq)
	if dec.Allowed || dec.StatusCode != http.StatusUnauthorized || dec.ErrorCode != "client_key_unknown" {
		t.Fatalf("unknown decision = %+v, want 401 client_key_unknown", dec)
	}
}

func TestPolicyStoreSnapshotIntegrityValidation(t *testing.T) {
	store := NewPolicyStore(nil, WithExpectedInstallationID(func() string { return "inst-1" }))
	validDigest := HashAPIKey("sk-valid")
	base := PolicySnapshot{
		SchemaVersion:  1,
		InstallationID: "inst-1",
		Revision:       1,
		GeneratedAtMs:  1_700_000_000_000,
		ExpiresAtMs:    1_700_000_060_000,
		Keys: []PolicyKeyEntry{
			{KeyID: "key-1", KeyDigest: validDigest, Lifecycle: KeyLifecycleActive, ExpiresAtMs: 0},
		},
	}

	cases := []struct {
		name   string
		mutate func(*PolicySnapshot)
	}{
		{
			name: "empty installationId",
			mutate: func(s *PolicySnapshot) {
				s.InstallationID = "  "
			},
		},
		{
			name: "non-positive generatedAtMs",
			mutate: func(s *PolicySnapshot) {
				s.GeneratedAtMs = 0
			},
		},
		{
			name: "expiresAtMs <= generatedAtMs",
			mutate: func(s *PolicySnapshot) {
				s.ExpiresAtMs = s.GeneratedAtMs
			},
		},
		{
			name: "validity window exceeds 24h",
			mutate: func(s *PolicySnapshot) {
				s.ExpiresAtMs = s.GeneratedAtMs + int64(24*time.Hour/time.Millisecond) + 1
			},
		},
		{
			name: "duplicate keyDigest",
			mutate: func(s *PolicySnapshot) {
				s.Keys = append(s.Keys, PolicyKeyEntry{
					KeyID:     "key-dup",
					KeyDigest: validDigest,
					Lifecycle: KeyLifecycleActive,
				})
			},
		},
		{
			name: "uppercase hex keyDigest",
			mutate: func(s *PolicySnapshot) {
				s.Keys[0].KeyDigest = strings.ToUpper(validDigest)
			},
		},
		{
			name: "short keyDigest",
			mutate: func(s *PolicySnapshot) {
				s.Keys[0].KeyDigest = validDigest[:63]
			},
		},
		{
			name: "non-hex keyDigest",
			mutate: func(s *PolicySnapshot) {
				s.Keys[0].KeyDigest = strings.Repeat("g", 64)
			},
		},
		{
			name: "negative key expiresAtMs",
			mutate: func(s *PolicySnapshot) {
				s.Keys[0].ExpiresAtMs = -1
			},
		},
	}

	for _, tc := range cases {
		snap := base
		snap.Keys = append([]PolicyKeyEntry(nil), base.Keys...)
		tc.mutate(&snap)
		if err := store.Apply(snap); err == nil {
			t.Fatalf("%s: expected Apply to fail, got nil", tc.name)
		}
	}
}

func TestHandlerStripsAllXCPAMPPrefixHeadersAcrossPaths(t *testing.T) {
	var gatewayHeaders, managerHeaders atomic.Value
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gatewayHeaders.Store(r.Header.Clone())
		w.WriteHeader(http.StatusOK)
	}))
	defer gateway.Close()
	manager := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		managerHeaders.Store(r.Header.Clone())
		w.WriteHeader(http.StatusOK)
	}))
	defer manager.Close()

	managerURL, _ := url.Parse(manager.URL)
	gatewayURL, _ := url.Parse(gateway.URL)
	h := NewHandler(NewTransitionalClassifier(), managerURL, gatewayURL, log.New(io.Discard, "", 0))

	// Gateway path: all X-CPAMP-* headers stripped regardless of case.
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req.Header.Set("X-CPAMP-Client-Key-ID", "forged")
	req.Header.Set("x-cpamp-custom-claim", "forged-claim")
	req.Header.Set("X-Cpamp-Tenant", "forged-tenant")
	req.Header.Set("X-Normal-Header", "keep-me")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("gateway status = %d, want 200", rec.Code)
	}
	gh := gatewayHeaders.Load().(http.Header)
	for k := range gh {
		if strings.HasPrefix(strings.ToLower(k), "x-cpamp-") {
			t.Fatalf("gateway received untrusted header %q", k)
		}
	}
	if gh.Get("X-Normal-Header") != "keep-me" {
		t.Fatalf("gateway lost X-Normal-Header: %q", gh.Get("X-Normal-Header"))
	}

	// Manager path: all X-CPAMP-* headers stripped as well.
	req = httptest.NewRequest(http.MethodGet, "/v0/management/config", nil)
	req.Header.Set("X-CPAMP-Admin-Override", "true")
	req.Header.Set("x-cpamp-policy-revision", "999")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("manager status = %d, want 200", rec.Code)
	}
	mh := managerHeaders.Load().(http.Header)
	for k := range mh {
		if strings.HasPrefix(strings.ToLower(k), "x-cpamp-") {
			t.Fatalf("manager received untrusted header %q", k)
		}
	}
}

func TestClassifierDeniesInternalGovernanceAndInternalPrefixPaths(t *testing.T) {
	c := NewTransitionalClassifier()
	denied := []string{
		PolicySnapshotPath,
		PolicySnapshotPath + "/",
		PolicySnapshotPath + "?foo=bar",
		"/internal",
		"/internal/",
		"/internal/governance/policy-snapshot",
		"/internal%2fgovernance%2fpolicy-snapshot",
		"/v1/../internal/governance/policy-snapshot",
		"/internal\\governance\\policy-snapshot",
		"/internal/other-private-endpoint",
	}
	for _, raw := range denied {
		req := httptest.NewRequest(http.MethodGet, "http://example.com/", nil)
		req.RequestURI = raw
		req.URL = &url.URL{Path: raw}
		if got := c.ClassifyRequest(req); got != RouteDeny {
			t.Fatalf("ClassifyRequest(%q) = %v, want RouteDeny", raw, got)
		}
	}
}

func TestWebSocketHijackFenceAndExpirySweeper(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			http.Error(w, "no hijack", http.StatusInternalServerError)
			return
		}
		conn, rw, err := hj.Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
		_ = rw.Flush()
		_, _ = io.Copy(io.Discard, conn)
	}))
	defer upstream.Close()

	manager := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer manager.Close()

	managerURL, _ := url.Parse(manager.URL)
	gatewayURL, _ := url.Parse(upstream.URL)

	var clockMs atomic.Int64
	clockMs.Store(1_700_000_010_000)

	store := NewPolicyStore(nil, WithPolicyExpirySweepInterval(20*time.Millisecond))
	store.now = func() time.Time { return time.UnixMilli(clockMs.Load()) }
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  1,
		InstallationID: "inst-1",
		Revision:       1,
		GeneratedAtMs:  1_700_000_000_000,
		ExpiresAtMs:    1_700_000_060_000,
		Keys: []PolicyKeyEntry{
			{KeyID: "key-exp", KeyDigest: HashAPIKey("sk-ws-exp"), Lifecycle: KeyLifecycleActive, ExpiresAtMs: 1_700_000_020_000},
			{KeyID: "key-snap", KeyDigest: HashAPIKey("sk-ws-snap"), Lifecycle: KeyLifecycleActive, ExpiresAtMs: 0},
		},
	}); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	h := NewHandler(NewTransitionalClassifier(), managerURL, gatewayURL, log.New(io.Discard, "", 0))
	h.EnablePolicyStore(store)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	store.Start(ctx)

	ingressServer := httptest.NewServer(h)
	defer ingressServer.Close()

	dialWS := func(apiKey string) net.Conn {
		t.Helper()
		u, _ := url.Parse(ingressServer.URL)
		conn, err := net.DialTimeout("tcp", u.Host, 2*time.Second)
		if err != nil {
			t.Fatalf("dial ingress: %v", err)
		}
		reqStr := "GET /v1/realtime HTTP/1.1\r\n" +
			"Host: " + u.Host + "\r\n" +
			"Connection: Upgrade\r\n" +
			"Upgrade: websocket\r\n" +
			"Authorization: Bearer " + apiKey + "\r\n\r\n"
		if _, err := conn.Write([]byte(reqStr)); err != nil {
			conn.Close()
			t.Fatalf("write upgrade request: %v", err)
		}
		br := bufio.NewReader(conn)
		line, err := br.ReadString('\n')
		if err != nil || !strings.Contains(line, "101") {
			conn.Close()
			t.Fatalf("upgrade response = %q, err = %v", line, err)
		}
		for {
			hdr, err := br.ReadString('\n')
			if err != nil {
				conn.Close()
				t.Fatalf("read upgrade header: %v", err)
			}
			if hdr == "\r\n" {
				break
			}
		}
		return conn
	}

	connExp := dialWS("sk-ws-exp")
	defer connExp.Close()
	connSnap := dialWS("sk-ws-snap")
	defer connSnap.Close()

	// Advance clock past key-exp's expiresAtMs without calling Apply().
	clockMs.Store(1_700_000_025_000)

	_ = connExp.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 16)
	_, err := connExp.Read(buf)
	if !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) {
		t.Fatalf("expected key-exp WS to close with EOF/ErrClosed on key expiry, got: %v", err)
	}

	// connSnap should still be open.
	_ = connSnap.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	_, err = connSnap.Read(buf)
	if netErr, ok := err.(net.Error); !ok || !netErr.Timeout() {
		t.Fatalf("expected key-snap WS to stay open before snapshot expiry, got: %v", err)
	}

	// Advance clock past snapshot expiresAtMs without calling Apply().
	clockMs.Store(1_700_000_065_000)
	_ = connSnap.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, err = connSnap.Read(buf)
	if !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) {
		t.Fatalf("expected key-snap WS to close with EOF/ErrClosed on snapshot expiry, got: %v", err)
	}

	// Direct Hijack fence check: if key is no longer active at Hijack time, Hijack closes conn and fails.
	serverConn, clientConn := net.Pipe()
	defer clientConn.Close()
	fakeRW := &fakeHijackResponseWriter{conn: serverConn}
	wrapped := &wsTrackingResponseWriter{
		ResponseWriter: fakeRW,
		tracker:        h.wsTracker,
		policyStore:    store,
		keyDigest:      HashAPIKey("sk-ws-snap"),
		requireKnown:   true,
	}
	if _, _, err := wrapped.Hijack(); err == nil {
		t.Fatal("expected Hijack to fail when snapshot/key is no longer active")
	}
	_ = clientConn.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := clientConn.Read(buf); !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) {
		t.Fatalf("expected hijacked conn to be closed on fence failure, got: %v", err)
	}
}

type fakeHijackResponseWriter struct {
	http.ResponseWriter
	conn net.Conn
}

func (f *fakeHijackResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return f.conn, bufio.NewReadWriter(bufio.NewReader(f.conn), bufio.NewWriter(f.conn)), nil
}

func TestLegacyPassthroughBypassesPolicyStoreWhenEmpty(t *testing.T) {
	var gatewayHits atomic.Int32
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gatewayHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer gateway.Close()
	manager := httptest.NewServer(http.NotFoundHandler())
	defer manager.Close()

	managerURL, _ := url.Parse(manager.URL)
	gatewayURL, _ := url.Parse(gateway.URL)

	// FreshRoutes is inactive (Legacy 204 passthrough mode).
	routes := &FreshRoutes{}
	h := NewFreshHandler(routes, managerURL, gatewayURL, log.New(io.Discard, "", 0), func(context.Context) bool {
		return true
	})
	store := NewPolicyStore(nil, WithPolicyFailClosedOnEmpty(true), WithPolicyFailClosedOnUnknown(true))
	h.EnablePolicyStore(store)

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req.Header.Set("Authorization", "Bearer legacy-key")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK || gatewayHits.Load() != 1 {
		t.Fatalf("legacy passthrough with empty PolicyStore: status=%d hits=%d, want 200 and 1", w.Code, gatewayHits.Load())
	}
}

func TestPolicyStoreUnknownKeyVsRevokedDigest(t *testing.T) {
	store := NewPolicyStore(nil, WithPolicyFailClosedOnEmpty(true), WithPolicyFailClosedOnUnknown(true))
	now := time.UnixMilli(1_700_000_000_000)
	store.now = func() time.Time { return now }

	revokedDigest := HashAPIKey("sk-rotated-old")
	activeDigest := HashAPIKey("sk-rotated-new")
	err := store.Apply(PolicySnapshot{
		SchemaVersion:  1,
		InstallationID: "inst-1",
		Generation:     "gen-1",
		Revision:       1,
		GeneratedAtMs:  1_700_000_000_000,
		ExpiresAtMs:    1_700_000_060_000,
		Keys: []PolicyKeyEntry{
			{KeyID: "key-1", KeyDigest: revokedDigest, Lifecycle: KeyLifecycleRevoked},
			{KeyID: "key-1", KeyDigest: activeDigest, Lifecycle: KeyLifecycleActive},
		},
	})
	if err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	// Unknown key -> 401 client_key_unknown
	reqUnknown := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	reqUnknown.Header.Set("Authorization", "Bearer sk-never-existed")
	decUnknown := store.EvaluateRequest(reqUnknown)
	if decUnknown.Allowed || decUnknown.StatusCode != http.StatusUnauthorized || decUnknown.ErrorCode != "client_key_unknown" {
		t.Fatalf("unknown key decision = %+v, want 401 client_key_unknown", decUnknown)
	}

	// Rotated/revoked digest -> 403 client_key_revoked (never degraded to unknown)
	reqRevoked := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	reqRevoked.Header.Set("Authorization", "Bearer sk-rotated-old")
	decRevoked := store.EvaluateRequest(reqRevoked)
	if decRevoked.Allowed || decRevoked.StatusCode != http.StatusForbidden || decRevoked.ErrorCode != "client_key_revoked" {
		t.Fatalf("revoked key decision = %+v, want 403 client_key_revoked", decRevoked)
	}

	// Active new digest -> allowed
	reqActive := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	reqActive.Header.Set("Authorization", "Bearer sk-rotated-new")
	decActive := store.EvaluateRequest(reqActive)
	if !decActive.Allowed || decActive.KeyID != "key-1" {
		t.Fatalf("active key decision = %+v, want allowed key-1", decActive)
	}
}

func TestPolicyStoreGenerationBindingAndBindScope(t *testing.T) {
	store := NewPolicyStore(nil, WithPolicyFailClosedOnEmpty(true))
	now := time.UnixMilli(1_700_000_000_000)
	store.now = func() time.Time { return now }
	store.BindScope("inst-1", "gen-1")

	base := PolicySnapshot{
		SchemaVersion:  1,
		InstallationID: "inst-1",
		Generation:     "gen-1",
		Revision:       5,
		GeneratedAtMs:  1_700_000_000_000,
		ExpiresAtMs:    1_700_000_060_000,
		Keys:           []PolicyKeyEntry{{KeyID: "k1", KeyDigest: HashAPIKey("sk-k1"), Lifecycle: KeyLifecycleActive}},
	}
	if err := store.Apply(base); err != nil {
		t.Fatalf("Apply gen-1 rev 5 failed: %v", err)
	}

	// Revision rollback within same (inst-1, gen-1) must be strictly rejected.
	rollback := base
	rollback.Revision = 4
	if err := store.Apply(rollback); err == nil {
		t.Fatal("expected revision rollback within same (installationId, generation) to fail")
	}

	// Mismatched generation without BindScope must be rejected.
	wrongGen := base
	wrongGen.Generation = "gen-2"
	wrongGen.Revision = 1
	if err := store.Apply(wrongGen); err == nil {
		t.Fatal("expected mismatched generation without BindScope to fail")
	}

	// Controlled rebinding to (inst-1, gen-2) clears old snapshot and allows a fresh revision baseline.
	store.BindScope("inst-1", "gen-2")
	if _, ok := store.Snapshot(); ok {
		t.Fatal("expected BindScope to clear previous snapshot on generation change")
	}
	if err := store.Apply(wrongGen); err != nil {
		t.Fatalf("Apply gen-2 rev 1 after BindScope failed: %v", err)
	}
	got, ok := store.Snapshot()
	if !ok || got.Generation != "gen-2" || got.Revision != 1 {
		t.Fatalf("Snapshot after rebind = %+v (ok=%v), want gen-2 rev 1", got, ok)
	}
}

func TestPolicyStoreTimestampGuardsAndDefensiveSnapshotCopy(t *testing.T) {
	store := NewPolicyStore(nil)
	now := time.UnixMilli(1_700_000_000_000)
	store.now = func() time.Time { return now }

	valid := PolicySnapshot{
		SchemaVersion:  1,
		InstallationID: "inst-1",
		Generation:     "gen-1",
		Revision:       2,
		GeneratedAtMs:  1_700_000_000_000,
		ExpiresAtMs:    1_700_000_060_000,
		Keys:           []PolicyKeyEntry{{KeyID: "k1", KeyDigest: HashAPIKey("sk-k1"), Lifecycle: KeyLifecycleActive}},
	}

	// Future generatedAtMs (> nowMs + 60_000) rejected.
	future := valid
	future.GeneratedAtMs = now.UnixMilli() + 61_000
	future.ExpiresAtMs = future.GeneratedAtMs + 60_000
	if err := store.Apply(future); err == nil {
		t.Fatal("expected future generatedAtMs > now+60s to be rejected")
	}

	// Remaining validity > 24h relative to now rejected.
	tooLong := valid
	tooLong.GeneratedAtMs = now.UnixMilli() + 30_000
	tooLong.ExpiresAtMs = now.UnixMilli() + int64(24*time.Hour/time.Millisecond) + 1_000
	if err := store.Apply(tooLong); err == nil {
		t.Fatal("expected expiresAtMs - nowMs > 24h to be rejected")
	}

	// Apply valid snapshot, then verify same-revision generatedAtMs regression is rejected.
	if err := store.Apply(valid); err != nil {
		t.Fatalf("Apply valid failed: %v", err)
	}
	regressed := valid
	regressed.GeneratedAtMs = valid.GeneratedAtMs - 1_000
	if err := store.Apply(regressed); err == nil {
		t.Fatal("expected same-revision generatedAtMs regression to be rejected")
	}

	// Defensive copy: mutating Keys returned by Snapshot() must not affect store state.
	snapCopy, ok := store.Snapshot()
	if !ok || len(snapCopy.Keys) != 1 {
		t.Fatalf("Snapshot() = %+v, ok=%v", snapCopy, ok)
	}
	snapCopy.Keys[0].Lifecycle = KeyLifecycleRevoked
	snapAgain, _ := store.Snapshot()
	if snapAgain.Keys[0].Lifecycle != KeyLifecycleActive {
		t.Fatalf("Snapshot() Keys were mutated: got %q, want %q", snapAgain.Keys[0].Lifecycle, KeyLifecycleActive)
	}
}

func TestDecodePolicySnapshotRejectsOversizedPayload(t *testing.T) {
	oversized := strings.Repeat(" ", maxPolicySnapshotBytes+1)
	_, err := DecodePolicySnapshot(strings.NewReader(oversized))
	if err == nil {
		t.Fatal("expected oversized payload to fail")
	}
	if !errors.Is(err, ErrPolicySnapshotTooLarge) || !strings.Contains(err.Error(), "payload_too_large") {
		t.Fatalf("expected ErrPolicySnapshotTooLarge/payload_too_large, got: %v", err)
	}
}

func TestWSConnTrackerCloseInactivePreservesRequireKnown(t *testing.T) {
	tracker := newWSConnTracker()
	s1, c1 := net.Pipe()
	defer c1.Close()
	s2, c2 := net.Pipe()
	defer c2.Close()

	tracker.track("digest-known", true, s1)
	tracker.track("digest-unknown", false, s2)

	// Simulate a store where neither digest is in the snapshot, failClosedOnUnknown=false:
	// requireKnown=true must be closed, requireKnown=false stays open.
	tracker.CloseInactive(func(digest string, requireKnown bool) bool {
		return !requireKnown
	})

	buf := make([]byte, 1)
	_ = c1.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := c1.Read(buf); !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) {
		t.Fatalf("expected requireKnown=true conn to be closed, got: %v", err)
	}
	_ = c2.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
	if _, err := c2.Read(buf); err == nil {
		t.Fatal("expected requireKnown=false conn to stay open")
	}
}

func TestPolicyStoreAutoRebindsScopeOnRefreshWithoutManualBindScope(t *testing.T) {
	var currentInst atomic.Value
	var currentGen atomic.Value
	currentInst.Store("inst-A")
	currentGen.Store("gen-A")

	now := time.Date(2026, 4, 21, 12, 0, 0, 0, time.UTC)
	digestA := HashAPIKey("cpamp_sk_scope_a")
	digestB := HashAPIKey("cpamp_sk_scope_b")

	store := NewPolicyStore(
		func(context.Context) (PolicySnapshot, error) {
			inst := currentInst.Load().(string)
			gen := currentGen.Load().(string)
			if inst == "inst-A" {
				return PolicySnapshot{
					SchemaVersion:  PolicySnapshotSchemaVersion,
					InstallationID: "inst-A",
					Generation:     "gen-A",
					Revision:       10,
					GeneratedAtMs:  now.UnixMilli(),
					ExpiresAtMs:    now.Add(2 * time.Minute).UnixMilli(),
					Keys: []PolicyKeyEntry{{
						KeyID:     "key-a",
						KeyDigest: digestA,
						Lifecycle: KeyLifecycleActive,
					}},
				}, nil
			}
			return PolicySnapshot{
				SchemaVersion:  PolicySnapshotSchemaVersion,
				InstallationID: inst,
				Generation:     gen,
				Revision:       1, // lower revision than inst-A's 10, must succeed after auto-rebind
				GeneratedAtMs:  now.UnixMilli(),
				ExpiresAtMs:    now.Add(2 * time.Minute).UnixMilli(),
				Keys: []PolicyKeyEntry{{
					KeyID:     "key-b",
					KeyDigest: digestB,
					Lifecycle: KeyLifecycleActive,
				}},
			}, nil
		},
		WithExpectedInstallationID(func() string { return currentInst.Load().(string) }),
		WithExpectedGeneration(func() string { return currentGen.Load().(string) }),
		WithPolicyFailClosedOnEmpty(true),
		WithPolicyFailClosedOnUnknown(true),
	)
	store.now = func() time.Time { return now }

	if err := store.Refresh(context.Background()); err != nil {
		t.Fatalf("Refresh scope A failed: %v", err)
	}
	if !store.IsDigestActive(digestA, true) {
		t.Fatal("expected key-a active under scope A")
	}

	// Switch live FreshRouteState scope from A to B without manually calling BindScope.
	currentInst.Store("inst-B")
	currentGen.Store("gen-B")
	if err := store.Refresh(context.Background()); err != nil {
		t.Fatalf("Refresh scope B failed: %v", err)
	}
	if store.IsDigestActive(digestA, true) {
		t.Fatal("expected key-a inactive after switching to scope B")
	}
	if !store.IsDigestActive(digestB, true) {
		t.Fatal("expected key-b active under scope B")
	}
}

func TestPolicyStoreConcurrentBindScopeRejectsLateApplyFromOldScope(t *testing.T) {
	now := time.Date(2026, 4, 21, 12, 0, 0, 0, time.UTC)
	store := NewPolicyStore(nil)
	store.now = func() time.Time { return now }
	store.BindScope("inst-A", "gen-A")

	snapA := PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-A",
		Generation:     "gen-A",
		Revision:       1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(2 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{{
			KeyID:     "key-a",
			KeyDigest: HashAPIKey("cpamp_sk_late_a"),
			Lifecycle: KeyLifecycleActive,
		}},
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		store.BindScope("inst-B", "gen-B")
	}()
	go func() {
		defer wg.Done()
		_ = store.Apply(snapA)
	}()
	wg.Wait()

	// After BindScope(B) has completed, a late Apply(A) must always be rejected
	// and the store must never hold a snapshot from inst-A while bound to inst-B.
	if err := store.Apply(snapA); err == nil {
		t.Fatal("expected late Apply(A) after BindScope(B) to be rejected")
	}
	if snap, ok := store.Snapshot(); ok && snap.InstallationID == "inst-A" {
		t.Fatalf("store holds stale snapshot from inst-A after BindScope(B): %+v", snap)
	}
}

func TestPolicyStoreRejectsExpiredAndOver5MinWindowAndTracksRefreshFailures(t *testing.T) {
	now := time.Date(2026, 4, 21, 12, 0, 0, 0, time.UTC)
	store := NewPolicyStore(func(context.Context) (PolicySnapshot, error) {
		return PolicySnapshot{}, errors.New("manager policy endpoint 503")
	})
	store.now = func() time.Time { return now }

	// Already-expired snapshot (ExpiresAtMs <= nowMs) must be rejected.
	expired := PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-1",
		Generation:     "gen-1",
		Revision:       1,
		GeneratedAtMs:  now.Add(-2 * time.Minute).UnixMilli(),
		ExpiresAtMs:    now.UnixMilli(),
	}
	if err := store.Apply(expired); err == nil {
		t.Fatal("expected already-expired snapshot to be rejected")
	}

	// Validity window > 5 minutes must be rejected.
	over5Min := PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-1",
		Generation:     "gen-1",
		Revision:       1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(6 * time.Minute).UnixMilli(),
	}
	if err := store.Apply(over5Min); err == nil {
		t.Fatal("expected snapshot with >5m validity window to be rejected")
	}

	// Refresh failure counters and last error must be recorded.
	if err := store.Refresh(context.Background()); err == nil {
		t.Fatal("expected Refresh to fail")
	}
	if got := store.RefreshFailures(); got != 1 {
		t.Fatalf("RefreshFailures() = %d, want 1", got)
	}
	if got := store.LastRefreshError(); !strings.Contains(got, "manager policy endpoint 503") {
		t.Fatalf("LastRefreshError() = %q, want substring %q", got, "manager policy endpoint 503")
	}
}

func TestServeHTTPGovernedPathNeverSkipsPolicyStoreOnConcurrentFreshStateChange(t *testing.T) {
	gatewayHits := 0
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		gatewayHits++
		w.WriteHeader(http.StatusOK)
	}))
	defer gateway.Close()
	manager := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer manager.Close()

	gatewayURL, _ := url.Parse(gateway.URL)
	managerURL, _ := url.Parse(manager.URL)

	routes := &FreshRoutes{}
	routes.mu.Lock()
	routes.state = FreshRouteState{
		InstallationID:     "inst-1",
		Generation:         "gen-1",
		OperationID:        "op-1",
		Revision:           1,
		Target:             "/control",
		InferenceTarget:    "/inference",
		Committed:          true,
		InferenceCommitted: true,
	}
	routes.mu.Unlock()

	handler := NewFreshHandler(routes, managerURL, gatewayURL, log.New(io.Discard, "", 0), nil)
	// Deterministically mutate FreshRoutes to uncommitted right during admission check.
	// Because ServeHTTP already selected the governed Fresh path, serveGateway must
	// still enforce PolicyStore and never degrade to ungoverned passthrough.
	handler.EnableFreshGatewayAdmission(func(context.Context) bool {
		routes.mu.Lock()
		routes.state = FreshRouteState{
			InstallationID:     "inst-1",
			Generation:         "gen-1",
			OperationID:        "op-2",
			Revision:           2,
			Target:             "/control",
			InferenceTarget:    "/inference",
			Committed:          false,
			InferenceCommitted: false,
		}
		routes.mu.Unlock()
		return true
	})
	store := NewPolicyStore(nil, WithPolicyFailClosedOnEmpty(true), WithPolicyFailClosedOnUnknown(true))
	handler.EnablePolicyStore(store)

	req := httptest.NewRequest(http.MethodPost, "/inference/v1/responses", nil)
	req.Header.Set("Authorization", "Bearer cpamp_sk_test")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code == http.StatusOK || gatewayHits != 0 {
		t.Fatalf("governed request bypassed PolicyStore after concurrent FreshRoutes change: status=%d hits=%d", rec.Code, gatewayHits)
	}
}

func TestPolicyStoreRealTimeScopeSwitchRejectsOldSnapshotBeforeRefresh(t *testing.T) {
	const (
		keyA = "cpamp_sk_scope_a_key"
		keyB = "cpamp_sk_scope_b_key"
	)
	digestA := HashAPIKey(keyA)
	digestB := HashAPIKey(keyB)
	now := time.UnixMilli(1_750_000_000_000)

	var mu sync.RWMutex
	currentInst := "inst-A"
	currentGen := "gen-A"
	nextSnap := PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-A",
		Generation:     "gen-A",
		Revision:       10,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(60 * time.Second).UnixMilli(),
		Keys: []PolicyKeyEntry{
			{KeyID: "key-a", KeyDigest: digestA, Lifecycle: KeyLifecycleActive},
		},
	}

	store := NewPolicyStore(
		func(context.Context) (PolicySnapshot, error) {
			mu.RLock()
			defer mu.RUnlock()
			return nextSnap, nil
		},
		WithExpectedInstallationID(func() string {
			mu.RLock()
			defer mu.RUnlock()
			return currentInst
		}),
		WithExpectedGeneration(func() string {
			mu.RLock()
			defer mu.RUnlock()
			return currentGen
		}),
		WithPolicyFailClosedOnEmpty(true),
		WithPolicyFailClosedOnUnknown(true),
	)
	store.now = func() time.Time { return now }

	// 1. Load scope A snapshot and verify request is allowed and digest is active.
	if err := store.Refresh(context.Background()); err != nil {
		t.Fatalf("initial refresh for scope A failed: %v", err)
	}
	reqA := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	reqA.Header.Set("Authorization", "Bearer "+keyA)
	if dec := store.EvaluateRequest(reqA); !dec.Allowed || dec.KeyID != "key-a" || dec.Revision != 10 {
		t.Fatalf("expected scope A request allowed, got %+v", dec)
	}
	if !store.IsDigestActive(digestA, true) {
		t.Fatal("expected digestA active under scope A")
	}

	// 2. Switch live routing callbacks from A to B WITHOUT calling Refresh or BindScope.
	mu.Lock()
	currentInst = "inst-B"
	currentGen = "gen-B"
	nextSnap = PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-B",
		Generation:     "gen-B",
		Revision:       1, // lower revision than scope A's 10 to verify automatic rebind
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(60 * time.Second).UnixMilli(),
		Keys: []PolicyKeyEntry{
			{KeyID: "key-b", KeyDigest: digestB, Lifecycle: KeyLifecycleActive},
		},
	}
	mu.Unlock()

	// 3. Immediately reject old scope A snapshot with 503 and invalidate WS digest eligibility.
	if dec := store.EvaluateRequest(reqA); dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected immediate 503 after live scope switch, got %+v", dec)
	}
	if store.IsDigestActive(digestA, true) {
		t.Fatal("expected digestA immediately inactive after live scope switch")
	}

	// 4. Refresh fetches scope B snapshot, automatically rebinds baseline, and resumes allowing.
	if err := store.Refresh(context.Background()); err != nil {
		t.Fatalf("refresh for scope B failed: %v", err)
	}
	reqB := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	reqB.Header.Set("Authorization", "Bearer "+keyB)
	if dec := store.EvaluateRequest(reqB); !dec.Allowed || dec.KeyID != "key-b" || dec.Revision != 1 {
		t.Fatalf("expected scope B request allowed after refresh, got %+v", dec)
	}
	if !store.IsDigestActive(digestB, true) {
		t.Fatal("expected digestB active after refresh")
	}
	if store.IsDigestActive(digestA, true) {
		t.Fatal("expected digestA to remain inactive under scope B")
	}
}

func TestPolicyStoreDiagnostics(t *testing.T) {
	var nilStore *PolicyStore
	if diag := nilStore.Diagnostics(); diag.Enabled || diag.HasSnapshot || diag.AppliedRevision != 0 {
		t.Fatalf("nil store diagnostics = %+v, want disabled zero state", diag)
	}

	now := time.UnixMilli(1_750_000_000_000)
	fetchErr := errors.New("manager unreachable")
	shouldFail := true
	store := NewPolicyStore(func(context.Context) (PolicySnapshot, error) {
		if shouldFail {
			return PolicySnapshot{}, fetchErr
		}
		return PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-diag",
			Generation:     "gen-diag",
			Revision:       42,
			GeneratedAtMs:  now.UnixMilli(),
			ExpiresAtMs:    now.Add(30 * time.Second).UnixMilli(),
			Keys:           []PolicyKeyEntry{},
		}, nil
	})
	store.now = func() time.Time { return now }

	if err := store.Refresh(context.Background()); err == nil {
		t.Fatal("expected initial refresh failure")
	}
	diag := store.Diagnostics()
	if !diag.Enabled || diag.HasSnapshot || diag.AppliedRevision != 0 || diag.RefreshFailures != 1 || diag.LastRefreshError != fetchErr.Error() {
		t.Fatalf("unexpected diagnostics after failure: %+v", diag)
	}

	shouldFail = false
	if err := store.Refresh(context.Background()); err != nil {
		t.Fatalf("refresh failed: %v", err)
	}
	diag = store.Diagnostics()
	if !diag.Enabled || !diag.HasSnapshot || diag.AppliedRevision != 42 || diag.InstallationID != "inst-diag" || diag.Generation != "gen-diag" || diag.SnapshotExpired || diag.ScopeMismatch || diag.RefreshFailures != 1 || diag.LastRefreshError != "" {
		t.Fatalf("unexpected diagnostics after apply: %+v", diag)
	}

	now = now.Add(31 * time.Second)
	diag = store.Diagnostics()
	if !diag.SnapshotExpired {
		t.Fatalf("expected snapshotExpired=true after expiry, got %+v", diag)
	}
}

func TestWebSocketRetiredWhenRequestQuotaOrModelAccessAttached(t *testing.T) {
	t.Parallel()

	wsRelease1 := make(chan struct{})
	wsRelease2 := make(chan struct{})
	defer close(wsRelease1)
	defer close(wsRelease2)

	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			hj, ok := w.(http.Hijacker)
			if !ok {
				t.Error("gateway response writer not hijackable")
				return
			}
			conn, brw, err := hj.Hijack()
			if err != nil {
				t.Errorf("gateway hijack: %v", err)
				return
			}
			defer conn.Close()
			_, _ = brw.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
			_ = brw.Flush()
			if r.URL.Query().Get("slot") == "1" {
				<-wsRelease1
			} else {
				<-wsRelease2
			}
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer gateway.Close()

	manager := httptest.NewServer(http.NotFoundHandler())
	defer manager.Close()

	now := time.Now()
	key1 := "sk-ws-attach-quota"
	key2 := "sk-ws-attach-acl"
	store := NewPolicyStore(nil, WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-ws-retire",
		Revision:       1,
		RestoreEpoch:   1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{
			{KeyID: "key-ws-1", KeyDigest: HashAPIKey(key1), Lifecycle: KeyLifecycleActive},
			{KeyID: "key-ws-2", KeyDigest: HashAPIKey(key2), Lifecycle: KeyLifecycleActive},
		},
	}); err != nil {
		t.Fatalf("Apply rev 1: %v", err)
	}

	managerURL, _ := url.Parse(manager.URL)
	gatewayURL, _ := url.Parse(gateway.URL)
	h := NewHandler(NewTransitionalClassifier(), managerURL, gatewayURL, log.New(io.Discard, "", 0))
	h.EnablePolicyStore(store)
	proxy := httptest.NewServer(h)
	defer proxy.Close()

	openWS := func(secret, slot string) net.Conn {
		t.Helper()
		conn, err := net.DialTimeout("tcp", strings.TrimPrefix(proxy.URL, "http://"), 2*time.Second)
		if err != nil {
			t.Fatalf("dial proxy: %v", err)
		}
		reqRaw := "GET /v1/responses?slot=" + slot + " HTTP/1.1\r\n" +
			"Host: " + strings.TrimPrefix(proxy.URL, "http://") + "\r\n" +
			"Connection: Upgrade\r\n" +
			"Upgrade: websocket\r\n" +
			"Authorization: Bearer " + secret + "\r\n\r\n"
		if _, err := conn.Write([]byte(reqRaw)); err != nil {
			_ = conn.Close()
			t.Fatalf("write ws handshake: %v", err)
		}
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			_ = conn.Close()
			t.Fatalf("read ws handshake: %v", err)
		}
		if resp.StatusCode != http.StatusSwitchingProtocols {
			_ = conn.Close()
			t.Fatalf("ws handshake status = %d, want 101", resp.StatusCode)
		}
		return conn
	}

	conn1 := openWS(key1, "1")
	defer conn1.Close()
	conn2 := openWS(key2, "2")
	defer conn2.Close()

	if !store.IsDigestActive(HashAPIKey(key1), true) || !store.IsDigestActive(HashAPIKey(key2), true) {
		t.Fatal("expected both plain active keys to be WebSocket-eligible in rev 1")
	}

	// Rev 2 attaches RequestQuota to key1: conn1 must be closed immediately while conn2 stays open.
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-ws-retire",
		Revision:       2,
		RestoreEpoch:   1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{
			{
				KeyID:     "key-ws-1",
				KeyDigest: HashAPIKey(key1),
				Lifecycle: KeyLifecycleActive,
				RequestQuota: &KeyRequestQuotaSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: 1,
					Rules: []KeyRequestQuotaRule{{
						RuleID:      testRuleID1,
						Enforcement: QuotaEnforcementHard,
						Durability:  QuotaDurabilityRuntimeLocal,
						Limit:       10,
						Window:      QuotaWindowSpec{Kind: QuotaWindowKindRolling, DurationMs: 60_000},
					}},
				},
			},
			{KeyID: "key-ws-2", KeyDigest: HashAPIKey(key2), Lifecycle: KeyLifecycleActive},
		},
	}); err != nil {
		t.Fatalf("Apply rev 2: %v", err)
	}
	if store.IsDigestActive(HashAPIKey(key1), true) {
		t.Fatal("expected IsDigestActive=false once RequestQuota is attached")
	}
	if !store.IsDigestActive(HashAPIKey(key2), true) {
		t.Fatal("expected IsDigestActive=true for key2 before ModelAccess attachment")
	}

	_ = conn1.SetReadDeadline(time.Now().Add(2 * time.Second))
	var one [1]byte
	if _, err := conn1.Read(one[:]); err == nil {
		t.Fatal("expected conn1 closed when RequestQuota was attached")
	}

	// Verify conn2 is still open (short read deadline times out rather than EOF).
	_ = conn2.SetReadDeadline(time.Now().Add(80 * time.Millisecond))
	if _, err := conn2.Read(one[:]); err == nil {
		t.Fatal("unexpected data on conn2")
	} else if ne, ok := err.(net.Error); !ok || !ne.Timeout() {
		t.Fatalf("expected conn2 to remain open before rev 3, got read err: %v", err)
	}

	// Rev 3 attaches ModelAccess to key2: conn2 must now be closed immediately.
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-ws-retire",
		Revision:       3,
		RestoreEpoch:   1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{
			{
				KeyID:     "key-ws-1",
				KeyDigest: HashAPIKey(key1),
				Lifecycle: KeyLifecycleActive,
				RequestQuota: &KeyRequestQuotaSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: 1,
					Rules: []KeyRequestQuotaRule{{
						RuleID:      testRuleID1,
						Enforcement: QuotaEnforcementHard,
						Durability:  QuotaDurabilityRuntimeLocal,
						Limit:       10,
						Window:      QuotaWindowSpec{Kind: QuotaWindowKindRolling, DurationMs: 60_000},
					}},
				},
			},
			{
				KeyID:     "key-ws-2",
				KeyDigest: HashAPIKey(key2),
				Lifecycle: KeyLifecycleActive,
				ModelAccess: &KeyModelAccessSpec{
					PolicyID:       testPolicyID2,
					PolicyRevision: 1,
					RuleID:         testRuleID2,
					Mode:           ModelAccessModeAllowlist,
					Models:         []string{"gpt-6-astra"},
				},
			},
		},
	}); err != nil {
		t.Fatalf("Apply rev 3: %v", err)
	}
	if store.IsDigestActive(HashAPIKey(key2), true) {
		t.Fatal("expected IsDigestActive=false once ModelAccess is attached")
	}
	_ = conn2.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := conn2.Read(one[:]); err == nil {
		t.Fatal("expected conn2 closed when ModelAccess was attached")
	}
}

func TestPolicySnapshotSchemaVersionV1V2AndV3Compatibility(t *testing.T) {
	t.Parallel()

	if PolicySnapshotSchemaVersion != 4 {
		t.Fatalf("PolicySnapshotSchemaVersion = %d, want 4", PolicySnapshotSchemaVersion)
	}

	now := time.UnixMilli(1_700_000_400_000)
	secret := "sk-schema-v1-v2"
	store := NewPolicyStore(nil, WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))

	// 1. Unknown schema versions (-1, 0, 5, 99) are rejected.
	for _, badVer := range []int{-1, 0, 5, 99} {
		err := store.Apply(PolicySnapshot{
			SchemaVersion:  badVer,
			InstallationID: "inst-schema",
			Revision:       1,
			GeneratedAtMs:  now.UnixMilli(),
			ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		})
		if err == nil || !strings.Contains(err.Error(), "unsupported policy snapshot schemaVersion") {
			t.Fatalf("schemaVersion=%d err=%v, want unsupported policy snapshot schemaVersion", badVer, err)
		}
	}
	// 2. Stage 2 v1 snapshot with omitted RestoreEpoch (0) is accepted and normalized to RestoreEpoch=1.
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  1,
		InstallationID: "inst-schema",
		Generation:     "gen-schema",
		Revision:       1,
		RestoreEpoch:   0,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{{
			KeyID:     "key-schema",
			KeyDigest: HashAPIKey(secret),
			Lifecycle: KeyLifecycleActive,
		}},
	}); err != nil {
		t.Fatalf("Apply v1 snapshot failed: %v", err)
	}
	if diag := store.Diagnostics(); diag.AppliedRevision != 1 || diag.RestoreEpoch != 1 {
		t.Fatalf("v1 snapshot diagnostics = %+v, want AppliedRevision=1 RestoreEpoch=1", diag)
	}

	// 3. Rolling transition from v1 (normalized RestoreEpoch=1) to Stage 3 v2 (RestoreEpoch=1) succeeds seamlessly.
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  2,
		InstallationID: "inst-schema",
		Generation:     "gen-schema",
		Revision:       2,
		RestoreEpoch:   1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{{
			KeyID:     "key-schema",
			KeyDigest: HashAPIKey(secret),
			Lifecycle: KeyLifecycleActive,
			RequestQuota: &KeyRequestQuotaSpec{
				PolicyID:       testPolicyID1,
				PolicyRevision: 1,
				Rules: []KeyRequestQuotaRule{{
					RuleID:      testRuleID1,
					Enforcement: QuotaEnforcementHard,
					Durability:  QuotaDurabilityRuntimeLocal,
					Limit:       1,
					Window:      QuotaWindowSpec{Kind: QuotaWindowKindRolling, DurationMs: 60_000},
				}},
			},
			ModelAccess: &KeyModelAccessSpec{
				PolicyID:       testPolicyID2,
				PolicyRevision: 1,
				RuleID:         testRuleID2,
				Mode:           ModelAccessModeAllowlist,
				Models:         []string{"gpt-6-astra"},
			},
		}},
	}); err != nil {
		t.Fatalf("Apply v2 snapshot failed: %v", err)
	}
	if snap, ok := store.Snapshot(); !ok || snap.SchemaVersion != 2 || snap.RestoreEpoch != 1 {
		t.Fatalf("Snapshot() after v2 Apply = (%+v, %v), want schemaVersion=2 restoreEpoch=1", snap, ok)
	}

	// 4. Rolling transition from v2 -> v3 -> v4 succeeds seamlessly.
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersionV3,
		InstallationID: "inst-schema",
		Generation:     "gen-schema",
		Revision:       3,
		RestoreEpoch:   1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
	}); err != nil {
		t.Fatalf("Apply v3 snapshot failed: %v", err)
	}
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-schema",
		Generation:     "gen-schema",
		Revision:       4,
		RestoreEpoch:   1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
	}); err != nil {
		t.Fatalf("Apply v4 snapshot failed: %v", err)
	}
	if snap, ok := store.Snapshot(); !ok || snap.SchemaVersion != PolicySnapshotSchemaVersion || snap.Revision != 4 {
		t.Fatalf("Snapshot() after v4 Apply = (%+v, %v), want schemaVersion=4 revision=4", snap, ok)
	}
}

func TestWritePolicyErrorSetsNoIndexHeader(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	writePolicyError(rec, PolicyDecision{
		StatusCode: http.StatusTooManyRequests,
		ErrorCode:  "rate_limit_exceeded",
		Message:    "too many requests",
	})
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429", rec.Code)
	}
	if got := rec.Header().Get(robotsTagHeader); got != noIndexRobotsTag {
		t.Fatalf("X-Robots-Tag = %q, want %q", got, noIndexRobotsTag)
	}
}

func TestNewManagerPolicyFetcherWithTokenAttachesBearerHeader(t *testing.T) {
	t.Parallel()
	var gotAuth atomic.Value
	gotAuth.Store("")
	manager := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != PolicySnapshotPath {
			http.NotFound(w, r)
			return
		}
		gotAuth.Store(r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-token",
			Revision:       7,
			GeneratedAtMs:  time.Now().UnixMilli(),
			ExpiresAtMs:    time.Now().Add(time.Minute).UnixMilli(),
		})
	}))
	defer manager.Close()
	managerURL, err := url.Parse(manager.URL)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("configured internal token sends bearer header", func(t *testing.T) {
		fetcher := NewManagerPolicyFetcherWithToken(managerURL, nil, "  mgr-internal-secret  ")
		snap, err := fetcher(t.Context())
		if err != nil {
			t.Fatalf("fetch failed: %v", err)
		}
		if snap.Revision != 7 {
			t.Fatalf("revision = %d, want 7", snap.Revision)
		}
		if got := gotAuth.Load().(string); got != "Bearer mgr-internal-secret" {
			t.Fatalf("Authorization = %q, want %q", got, "Bearer mgr-internal-secret")
		}
	})

	t.Run("empty internal token omits authorization header", func(t *testing.T) {
		gotAuth.Store("sentinel")
		fetcher := NewManagerPolicyFetcherWithToken(managerURL, nil, "   ")
		if _, err := fetcher(t.Context()); err != nil {
			t.Fatalf("fetch failed: %v", err)
		}
		if got := gotAuth.Load().(string); got != "" {
			t.Fatalf("Authorization = %q, want empty", got)
		}

		gotAuth.Store("sentinel")
		legacyFetcher := NewManagerPolicyFetcher(managerURL, nil)
		if _, err := legacyFetcher(t.Context()); err != nil {
			t.Fatalf("legacy fetch failed: %v", err)
		}
		if got := gotAuth.Load().(string); got != "" {
			t.Fatalf("legacy Authorization = %q, want empty", got)
		}
	})

	t.Run("custom client clamps CheckRedirect and never leaks Bearer header across redirects", func(t *testing.T) {
		var redirectHits atomic.Int32
		var leakedAuth atomic.Value
		leakedAuth.Store("")
		redirectTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			redirectHits.Add(1)
			leakedAuth.Store(r.Header.Get("Authorization"))
			w.WriteHeader(http.StatusOK)
		}))
		defer redirectTarget.Close()

		redirectingManager := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, redirectTarget.URL+"/leak", http.StatusFound)
		}))
		defer redirectingManager.Close()

		redirURL, err := url.Parse(redirectingManager.URL)
		if err != nil {
			t.Fatal(err)
		}

		var callerRedirectCalled atomic.Bool
		customClient := &http.Client{
			Timeout: 5 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				callerRedirectCalled.Store(true)
				return nil
			},
		}
		fetcher := NewManagerPolicyFetcherWithToken(redirURL, customClient, "mgr-secret-no-leak")
		if _, err := fetcher(t.Context()); err == nil || !strings.Contains(err.Error(), "302") {
			t.Fatalf("fetcher err = %v, want non-nil 302 status error", err)
		}
		if redirectHits.Load() != 0 {
			t.Fatalf("redirect target received %d hits, want 0", redirectHits.Load())
		}
		if got := leakedAuth.Load().(string); got != "" {
			t.Fatalf("redirect target received Authorization = %q, want empty", got)
		}
		if callerRedirectCalled.Load() {
			t.Fatal("caller customClient.CheckRedirect was invoked or mutated unexpectedly")
		}
		if err := customClient.CheckRedirect(nil, nil); err != nil || !callerRedirectCalled.Load() {
			t.Fatalf("caller customClient.CheckRedirect was mutated (err=%v called=%v)", err, callerRedirectCalled.Load())
		}
	})
}
