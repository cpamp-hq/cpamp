package ingress

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type testSSEStream struct {
	resp            *http.Response
	upstreamDoneCh  chan struct{}
	clientDoneCh    chan error
	releaseUpstream chan struct{}
	closeOnce       sync.Once
}

func (s *testSSEStream) close() {
	s.closeOnce.Do(func() {
		close(s.releaseUpstream)
		if s.resp != nil && s.resp.Body != nil {
			_ = s.resp.Body.Close()
		}
	})
}

func newTestSSEUpstream(t *testing.T) (http.Handler, func() (chan struct{}, chan struct{})) {
	t.Helper()
	type streamEntry struct {
		doneCh    chan struct{}
		releaseCh chan struct{}
	}
	startedCh := make(chan streamEntry, 32)
	var mu sync.Mutex
	var allRelease []chan struct{}

	t.Cleanup(func() {
		mu.Lock()
		for _, ch := range allRelease {
			select {
			case <-ch:
			default:
				close(ch)
			}
		}
		mu.Unlock()
	})

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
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
			_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
			_ = rw.Flush()
			_, _ = io.Copy(io.Discard, rw)
			return
		}
		_, _ = io.Copy(io.Discard, r.Body)
		doneCh := make(chan struct{})
		releaseCh := make(chan struct{})
		mu.Lock()
		allRelease = append(allRelease, releaseCh)
		mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "data: open\n\n")
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		startedCh <- streamEntry{doneCh: doneCh, releaseCh: releaseCh}
		select {
		case <-r.Context().Done():
		case <-releaseCh:
		}
		close(doneCh)
	})

	nextStarted := func() (chan struct{}, chan struct{}) {
		t.Helper()
		select {
		case entry := <-startedCh:
			return entry.doneCh, entry.releaseCh
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for upstream SSE stream to start")
			return nil, nil
		}
	}
	return handler, nextStarted
}

func openTestSSEStream(
	t *testing.T,
	client *http.Client,
	targetURL string,
	apiKey string,
	body string,
	headers map[string]string,
	nextStarted func() (chan struct{}, chan struct{}),
) *testSSEStream {
	t.Helper()
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req, err := http.NewRequest(http.MethodPost, targetURL, rdr)
	if err != nil {
		t.Fatalf("new SSE request: %v", err)
	}
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("open SSE stream: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		t.Fatalf("open SSE status = %d, want 200 (%s)", resp.StatusCode, string(raw))
	}
	upstreamDoneCh, releaseCh := nextStarted()

	reader := bufio.NewReader(resp.Body)
	firstLine, err := reader.ReadString('\n')
	if err != nil || !strings.Contains(firstLine, "data: open") {
		_ = resp.Body.Close()
		t.Fatalf("read initial SSE event: line=%q err=%v", firstLine, err)
	}
	clientDoneCh := make(chan error, 1)
	go func() {
		_, err := io.Copy(io.Discard, reader)
		clientDoneCh <- err
	}()
	return &testSSEStream{
		resp:            resp,
		upstreamDoneCh:  upstreamDoneCh,
		clientDoneCh:    clientDoneCh,
		releaseUpstream: releaseCh,
	}
}

func assertSSETerminated(t *testing.T, s *testSSEStream, label string) {
	t.Helper()
	select {
	case <-s.upstreamDoneCh:
	case <-time.After(3 * time.Second):
		t.Fatalf("%s: upstream SSE context was not canceled promptly", label)
	}
	select {
	case <-s.clientDoneCh:
	case <-time.After(3 * time.Second):
		t.Fatalf("%s: client SSE read did not terminate promptly", label)
	}
	_ = s.resp.Body.Close()
}

func assertSSEStillOpen(t *testing.T, s *testSSEStream, label string) {
	t.Helper()
	select {
	case <-s.upstreamDoneCh:
		t.Fatalf("%s: upstream SSE stream terminated unexpectedly", label)
	case <-s.clientDoneCh:
		t.Fatalf("%s: client SSE stream terminated unexpectedly", label)
	case <-time.After(60 * time.Millisecond):
	}
}

func dialTestWSConn(t *testing.T, srvURL, path, apiKey string) net.Conn {
	t.Helper()
	addr := strings.TrimPrefix(srvURL, "http://")
	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial WS %s: %v", addr, err)
	}
	var authLine string
	if apiKey != "" {
		authLine = "Authorization: Bearer " + apiKey + "\r\n"
	}
	reqStr := fmt.Sprintf(
		"GET %s HTTP/1.1\r\nHost: %s\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n%s\r\n",
		path, addr, authLine,
	)
	if _, err := io.WriteString(conn, reqStr); err != nil {
		_ = conn.Close()
		t.Fatalf("write WS upgrade: %v", err)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		_ = conn.Close()
		t.Fatalf("read WS upgrade response: %v", err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		_ = conn.Close()
		t.Fatalf("WS upgrade status = %d, want 101", resp.StatusCode)
	}
	return conn
}

func assertWSClosed(t *testing.T, conn net.Conn, label string) {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	buf := make([]byte, 16)
	_, err := conn.Read(buf)
	if err == nil {
		t.Fatalf("%s: expected WebSocket connection to be closed, read succeeded", label)
	}
	if ne, ok := err.(net.Error); ok && ne.Timeout() {
		t.Fatalf("%s: timed out waiting for WebSocket connection closure", label)
	}
	_ = conn.Close()
}

func TestInFlightSSERevocationAcrossPolicyTransitions(t *testing.T) {
	t.Parallel()

	t.Run("revocation_pause_acl_soft_hold_model_narrowing_and_expiry_sweeps", func(t *testing.T) {
		t.Parallel()

		baseNow := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
		var clockMu sync.Mutex
		curNow := baseNow
		getNow := func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return curNow
		}
		advance := func(d time.Duration) {
			clockMu.Lock()
			curNow = curNow.Add(d)
			clockMu.Unlock()
		}

		store := NewPolicyStore(
			nil,
			WithPolicyClock(getNow),
			WithPolicyExpirySweepInterval(20*time.Millisecond),
			WithPolicyFailClosedOnEmpty(true),
			WithPolicyFailClosedOnUnknown(true),
		)
		defer func() { _ = store.Close() }()

		upstreamHandler, nextStarted := newTestSSEUpstream(t)
		h, _ := newTestGatewayHandler(t, upstreamHandler, store)
		srv := httptest.NewServer(h)
		defer srv.Close()

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		store.Start(ctx)

		const (
			keyRevoke  = "sk-sse-revoke"
			keyPause   = "sk-sse-pause"
			keyExp     = "sk-sse-exp"
			keyIP      = "sk-sse-ip"
			keySched   = "sk-sse-sched"
			keySoft    = "sk-sse-soft"
			keySoftMod = "sk-sse-soft-mod"
			keySoftRaw = "sk-sse-soft-raw"
			keyModACL  = "sk-sse-mod-acl"
			keyModRaw  = "sk-sse-mod-raw"
			keySnapExp = "sk-sse-snap-exp"
		)

		makeBaseKeys := func(now time.Time) []PolicyKeyEntry {
			return []PolicyKeyEntry{
				{KeyID: "k-revoke", KeyDigest: HashAPIKey(keyRevoke), Lifecycle: KeyLifecycleActive},
				{KeyID: "k-pause", KeyDigest: HashAPIKey(keyPause), Lifecycle: KeyLifecycleActive},
				{KeyID: "k-exp", KeyDigest: HashAPIKey(keyExp), Lifecycle: KeyLifecycleActive, ExpiresAtMs: now.Add(20 * time.Second).UnixMilli()},
				{KeyID: "k-ip", KeyDigest: HashAPIKey(keyIP), Lifecycle: KeyLifecycleActive},
				{KeyID: "k-sched", KeyDigest: HashAPIKey(keySched), Lifecycle: KeyLifecycleActive},
				{KeyID: "k-soft", KeyDigest: HashAPIKey(keySoft), Lifecycle: KeyLifecycleActive},
				{
					KeyID:     "k-soft-mod",
					KeyDigest: HashAPIKey(keySoftMod),
					Lifecycle: KeyLifecycleActive,
					ModelAccess: &KeyModelAccessSpec{
						PolicyID:       testPolicyID1,
						PolicyRevision: 1,
						RuleID:         testRuleID1,
						Mode:           ModelAccessModeAllowlist,
						Models:         []string{"gpt-4o", "claude-sonnet"},
					},
				},
				{KeyID: "k-soft-raw", KeyDigest: HashAPIKey(keySoftRaw), Lifecycle: KeyLifecycleActive},
				{
					KeyID:     "k-mod-acl",
					KeyDigest: HashAPIKey(keyModACL),
					Lifecycle: KeyLifecycleActive,
					ModelAccess: &KeyModelAccessSpec{
						PolicyID:       testPolicyID1,
						PolicyRevision: 1,
						RuleID:         testRuleID2,
						Mode:           ModelAccessModeAllowlist,
						Models:         []string{"gpt-4o", "claude-sonnet"},
					},
				},
				{KeyID: "k-mod-raw", KeyDigest: HashAPIKey(keyModRaw), Lifecycle: KeyLifecycleActive},
				{KeyID: "k-snap-exp", KeyDigest: HashAPIKey(keySnapExp), Lifecycle: KeyLifecycleActive},
			}
		}

		applyRev := func(rev int64, expiresAt time.Time, keys []PolicyKeyEntry) {
			t.Helper()
			now := getNow()
			if err := store.Apply(PolicySnapshot{
				SchemaVersion:  PolicySnapshotSchemaVersion,
				InstallationID: "inst-sse-p14",
				Generation:     "gen-1",
				RestoreEpoch:   1,
				Revision:       rev,
				GeneratedAtMs:  now.UnixMilli(),
				ExpiresAtMs:    expiresAt.UnixMilli(),
				Keys:           keys,
			}); err != nil {
				t.Fatalf("Apply rev %d: %v", rev, err)
			}
		}

		applyRev(1, baseNow.Add(4*time.Minute), makeBaseKeys(baseNow))
		client := &http.Client{}

		// (a) Key revocation
		sRevoke := openTestSSEStream(t, client, srv.URL+"/v1/chat/completions", keyRevoke, `{"model":"gpt-4o","stream":true}`, nil, nextStarted)
		keys := makeBaseKeys(baseNow)
		keys[0].Lifecycle = KeyLifecycleRevoked
		applyRev(2, baseNow.Add(4*time.Minute), keys)
		assertSSETerminated(t, sRevoke, "key_revocation")
		waitUntil(t, 3*time.Second, func() bool { return store.Diagnostics().ActiveInFlight == 0 }, "ActiveInFlight after key revocation")

		// (b) Key pause
		sPause := openTestSSEStream(t, client, srv.URL+"/v1/chat/completions", keyPause, `{"model":"gpt-4o","stream":true}`, nil, nextStarted)
		keys = makeBaseKeys(baseNow)
		keys[1].Lifecycle = KeyLifecyclePaused
		applyRev(3, baseNow.Add(4*time.Minute), keys)
		assertSSETerminated(t, sPause, "key_pause")
		waitUntil(t, 3*time.Second, func() bool { return store.Diagnostics().ActiveInFlight == 0 }, "ActiveInFlight after key pause")

		// (d1) Key IP ACL narrowing
		sIP := openTestSSEStream(t, client, srv.URL+"/v1/chat/completions", keyIP, `{"model":"gpt-4o","stream":true}`, nil, nextStarted)
		keys = makeBaseKeys(baseNow)
		keys[3].IPAccess = &KeyIPAccessSpec{
			PolicyID:       testPolicyID1,
			PolicyRevision: 4,
			RuleID:         testRuleID3,
			Mode:           IPAccessModeDenylist,
			CIDRs:          []string{"127.0.0.1/32", "::1/128"},
		}
		applyRev(4, baseNow.Add(4*time.Minute), keys)
		assertSSETerminated(t, sIP, "key_ip_acl_narrowing")
		waitUntil(t, 3*time.Second, func() bool { return store.Diagnostics().ActiveInFlight == 0 }, "ActiveInFlight after IP ACL narrowing")

		// (d2) Key schedule ACL narrowing (baseNow is 10:00 UTC -> restrict to 12:00-13:00 UTC)
		sSched := openTestSSEStream(t, client, srv.URL+"/v1/chat/completions", keySched, `{"model":"gpt-4o","stream":true}`, nil, nextStarted)
		keys = makeBaseKeys(baseNow)
		keys[4].ScheduleAccess = &KeyScheduleAccessSpec{
			PolicyID:       testPolicyID1,
			PolicyRevision: 5,
			RuleID:         testRuleID4,
			Mode:           ScheduleAccessModeAllowlist,
			Timezone:       "UTC",
			Windows: []ScheduleWindowSpec{{
				Days:        []int{0, 1, 2, 3, 4, 5, 6},
				StartMinute: 12 * 60,
				EndMinute:   13 * 60,
			}},
		}
		applyRev(5, baseNow.Add(4*time.Minute), keys)
		assertSSETerminated(t, sSched, "key_schedule_acl_narrowing")
		waitUntil(t, 3*time.Second, func() bool { return store.Diagnostics().ActiveInFlight == 0 }, "ActiveInFlight after schedule ACL narrowing")

		// (e1) Non-model soft quota hold activation
		sSoft := openTestSSEStream(t, client, srv.URL+"/v1/chat/completions", keySoft, `{"model":"gpt-4o","stream":true}`, nil, nextStarted)
		keys = makeBaseKeys(baseNow)
		keys[5].SoftQuota = &KeySoftQuotaSpec{
			PolicyID:       testPolicyID1,
			PolicyRevision: 6,
			Holds: []SoftQuotaHoldSpec{{
				RuleID:         testRuleID1,
				Metric:         QuotaMetricToken,
				State:          SoftQuotaStateBlocked,
				Reason:         "token budget reached",
				CoverageStatus: CoverageStatusComplete,
				Limit:          100,
				Used:           120,
				ResumesAtMs:    baseNow.Add(time.Minute).UnixMilli(),
			}},
		}
		applyRev(6, baseNow.Add(4*time.Minute), keys)
		assertSSETerminated(t, sSoft, "soft_quota_hold_activation")
		waitUntil(t, 3*time.Second, func() bool { return store.Diagnostics().ActiveInFlight == 0 }, "ActiveInFlight after soft hold")

		// (e2) Model-scoped soft quota hold: cancels matching model AND unextracted stream, preserves unrelated model stream
		sSoftGPT := openTestSSEStream(t, client, srv.URL+"/v1/chat/completions", keySoftMod, `{"model":"gpt-4o","stream":true}`, nil, nextStarted)
		sSoftClaude := openTestSSEStream(t, client, srv.URL+"/v1/chat/completions", keySoftMod, `{"model":"claude-sonnet","stream":true}`, nil, nextStarted)
		sSoftUnextracted := openTestSSEStream(t, client, srv.URL+"/v1/chat/completions", keySoftRaw, `{"model":"claude-sonnet","stream":true}`, nil, nextStarted)
		keys = makeBaseKeys(baseNow)
		modelHold := &KeySoftQuotaSpec{
			PolicyID:       testPolicyID1,
			PolicyRevision: 7,
			Holds: []SoftQuotaHoldSpec{{
				RuleID:         testRuleID2,
				Metric:         QuotaMetricToken,
				ModelSelector:  "gpt-4o",
				State:          SoftQuotaStateBlocked,
				Reason:         "gpt-4o budget reached",
				CoverageStatus: CoverageStatusComplete,
				Limit:          50,
				Used:           60,
				ResumesAtMs:    baseNow.Add(time.Minute).UnixMilli(),
			}},
		}
		keys[6].SoftQuota = modelHold
		keys[7].SoftQuota = modelHold
		applyRev(7, baseNow.Add(4*time.Minute), keys)
		assertSSETerminated(t, sSoftGPT, "model_soft_hold_matching_model")
		assertSSETerminated(t, sSoftUnextracted, "model_soft_hold_unextracted_model_fail_closed")
		assertSSEStillOpen(t, sSoftClaude, "model_soft_hold_non_matching_model")
		sSoftClaude.close()
		waitUntil(t, 3*time.Second, func() bool { return store.Diagnostics().ActiveInFlight == 0 }, "ActiveInFlight after model soft hold")

		// (f) Model access narrowing: cancels denied model AND unextracted stream, preserves still-allowed model stream
		sModGPT := openTestSSEStream(t, client, srv.URL+"/v1/chat/completions", keyModACL, `{"model":"gpt-4o","stream":true}`, nil, nextStarted)
		sModClaude := openTestSSEStream(t, client, srv.URL+"/v1/chat/completions", keyModACL, `{"model":"claude-sonnet","stream":true}`, nil, nextStarted)
		sModUnextracted := openTestSSEStream(t, client, srv.URL+"/v1/chat/completions", keyModRaw, `{"model":"claude-sonnet","stream":true}`, nil, nextStarted)
		keys = makeBaseKeys(baseNow)
		narrowedACL := &KeyModelAccessSpec{
			PolicyID:       testPolicyID1,
			PolicyRevision: 8,
			RuleID:         testRuleID2,
			Mode:           ModelAccessModeAllowlist,
			Models:         []string{"claude-sonnet"},
		}
		keys[8].ModelAccess = narrowedACL
		keys[9].ModelAccess = narrowedACL
		applyRev(8, baseNow.Add(4*time.Minute), keys)
		assertSSETerminated(t, sModGPT, "model_access_narrowing_denied_model")
		assertSSETerminated(t, sModUnextracted, "model_access_attached_unextracted_fail_closed")
		assertSSEStillOpen(t, sModClaude, "model_access_narrowing_allowed_model")
		sModClaude.close()
		waitUntil(t, 3*time.Second, func() bool { return store.Diagnostics().ActiveInFlight == 0 }, "ActiveInFlight after model ACL narrowing")

		// (c) Key expiry sweep without Apply
		sKeyExp := openTestSSEStream(t, client, srv.URL+"/v1/chat/completions", keyExp, `{"model":"gpt-4o","stream":true}`, nil, nextStarted)
		sKeepAlive := openTestSSEStream(t, client, srv.URL+"/v1/chat/completions", keySnapExp, `{"model":"gpt-4o","stream":true}`, nil, nextStarted)
		advance(25 * time.Second) // past keyExp (20s), before snapshot expiry (4m)
		assertSSETerminated(t, sKeyExp, "key_expiry_sweep")
		assertSSEStillOpen(t, sKeepAlive, "non_expiring_key_before_snapshot_expiry")
		waitUntil(t, 3*time.Second, func() bool { return store.Diagnostics().ActiveInFlight == 1 }, "ActiveInFlight == 1 after key expiry sweep")

		// (g) Snapshot expiry sweep without Apply
		advance(4 * time.Minute) // past snapshot ExpiresAtMs
		assertSSETerminated(t, sKeepAlive, "snapshot_expiry_sweep")
		waitUntil(t, 3*time.Second, func() bool { return store.Diagnostics().ActiveInFlight == 0 }, "ActiveInFlight == 0 after snapshot expiry sweep")
	})
}

func TestGlobalRollbackLatchBlocksAllGovernedTrafficAndRevokesActiveStreams(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_765_000_000_000)
	dir := filepath.Join(t.TempDir(), "durable-p23")
	const (
		plainKey   = "sk-p23-plain"
		localKey   = "sk-p23-local"
		durableKey = "sk-p23-durable"
	)

	store := NewPolicyStore(
		nil,
		WithDurableStateDir(dir),
		WithPolicyClock(func() time.Time { return now }),
		WithPolicyFailClosedOnEmpty(false),
		WithPolicyFailClosedOnUnknown(false),
	)
	defer func() { _ = store.Close() }()

	makeSnap := func(rev int64, epoch uint64) PolicySnapshot {
		return PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-p23-global",
			Generation:     "gen-p23",
			RestoreEpoch:   epoch,
			Revision:       rev,
			GeneratedAtMs:  now.UnixMilli(),
			ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
			Keys: []PolicyKeyEntry{
				{KeyID: "k-plain", KeyDigest: HashAPIKey(plainKey), Lifecycle: KeyLifecycleActive},
				{
					KeyID:     "k-local",
					KeyDigest: HashAPIKey(localKey),
					Lifecycle: KeyLifecycleActive,
					RequestQuota: &KeyRequestQuotaSpec{
						PolicyID:       testPolicyID1,
						PolicyRevision: rev,
						Rules: []KeyRequestQuotaRule{{
							RuleID:      testRuleID1,
							Enforcement: QuotaEnforcementHard,
							Durability:  QuotaDurabilityRuntimeLocal,
							Limit:       10,
							Window:      QuotaWindowSpec{Kind: QuotaWindowKindLifetime},
						}},
					},
				},
				{
					KeyID:     "k-durable",
					KeyDigest: HashAPIKey(durableKey),
					Lifecycle: KeyLifecycleActive,
					RequestQuota: &KeyRequestQuotaSpec{
						PolicyID:       testPolicyID2,
						PolicyRevision: rev,
						Rules: []KeyRequestQuotaRule{{
							RuleID:      testRuleID2,
							Enforcement: QuotaEnforcementHard,
							Durability:  QuotaDurabilityCrashDurable,
							Limit:       10,
							Window:      QuotaWindowSpec{Kind: QuotaWindowKindLifetime},
						}},
					},
				},
			},
		}
	}

	if err := store.Apply(makeSnap(2, 1)); err != nil {
		t.Fatalf("Apply rev=2 epoch=1: %v", err)
	}

	upstreamHandler, nextStarted := newTestSSEUpstream(t)
	h, _ := newTestGatewayHandler(t, upstreamHandler, store)
	srv := httptest.NewServer(h)
	defer srv.Close()

	// Open active SSE stream AND active WS connection using plain key (no quota rules at all).
	sse := openTestSSEStream(t, &http.Client{}, srv.URL+"/v1/chat/completions", plainKey, `{"model":"gpt-4o"}`, nil, nextStarted)
	wsConn := dialTestWSConn(t, srv.URL, "/v1/realtime", plainKey)
	waitUntil(t, 3*time.Second, func() bool {
		d := store.Diagnostics()
		return d.ActiveInFlight >= 2 && d.ActiveWSConnections == 1
	}, "expected active SSE and WS before rollback")

	// Trigger revision rollback (rev=1 < rev=2): must reject, latch globally, and kill BOTH active SSE and WS immediately!
	if err := store.Apply(makeSnap(1, 1)); err == nil {
		t.Fatal("expected Apply(rev=1, epoch=1) rollback to fail")
	}

	assertSSETerminated(t, sse, "p23_rollback_sse")
	assertWSClosed(t, wsConn, "p23_rollback_ws")
	waitUntil(t, 3*time.Second, func() bool {
		d := store.Diagnostics()
		return d.ActiveInFlight == 0 && d.ActiveWSConnections == 0
	}, "expected ActiveInFlight=0 and ActiveWSConnections=0 after rollback latch")

	// All governed paths must fail closed with 503 durable_quota_state_unavailable.
	for _, tc := range []struct {
		name string
		key  string
	}{
		{"plain_key_no_quota", plainKey},
		{"runtime_local_key", localKey},
		{"crash_durable_key", durableKey},
		{"keyless_path", ""},
	} {
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		if tc.key != "" {
			req.Header.Set("Authorization", "Bearer "+tc.key)
		}
		dec := store.EvaluateRequest(req)
		if dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable || dec.ErrorCode != "durable_quota_state_unavailable" {
			t.Fatalf("%s under rollback latch = %+v, want 503 durable_quota_state_unavailable", tc.name, dec)
		}
	}
	if store.IsDigestActive(HashAPIKey(plainKey), true) {
		t.Fatal("IsDigestActive must return false under rollback latch")
	}
	if store.IsTrackedWSConnActive("127.0.0.1", ProtocolOpenAIResponsesWS, "/v1/realtime", false, HashAPIKey(plainKey), true) {
		t.Fatal("IsTrackedWSConnActive must return false under rollback latch")
	}
	if store.IsTrackedHTTPRequestActive("127.0.0.1", ProtocolOpenAIChat, "/v1/chat/completions", "gpt-4o", false, HashAPIKey(plainKey), true) {
		t.Fatal("IsTrackedHTTPRequestActive must return false under rollback latch")
	}

	// Explicit restoreEpoch advance (epoch=2) clears rollback latch and restores all paths.
	if err := store.Apply(makeSnap(1, 2)); err != nil {
		t.Fatalf("Apply recovery rev=1 epoch=2: %v", err)
	}
	for _, key := range []string{plainKey, localKey, durableKey, ""} {
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		dec := store.EvaluateRequest(req)
		if !dec.Allowed {
			t.Fatalf("key=%q after epoch=2 recovery denied: %+v", key, dec)
		}
		if dec.Release != nil {
			dec.Release()
		}
	}
}

func TestImmediateRevocationOnTempIPBanAdmissionWithdrawalAndBindScope(t *testing.T) {
	t.Parallel()

	t.Run("se04_temp_ip_ban_kills_active_sse_and_ws_for_banned_ip_only", func(t *testing.T) {
		t.Parallel()

		now := time.UnixMilli(1_766_000_000_000)
		const validKey = "sk-p24-ipban-valid"
		store := NewPolicyStore(
			nil,
			WithPolicyClock(func() time.Time { return now }),
			WithTrustedProxies([]string{"127.0.0.1/32", "::1/128"}),
			WithPolicyFailClosedOnEmpty(true),
			WithPolicyFailClosedOnUnknown(true),
		)
		defer func() { _ = store.Close() }()

		if err := store.Apply(PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-p24-ipban",
			Generation:     "gen-1",
			RestoreEpoch:   1,
			Revision:       1,
			GeneratedAtMs:  now.UnixMilli(),
			ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
			GlobalAccess: &GlobalAccessLimits{
				AnomalyIPBan: &AnomalyIPBanSpec{
					RuleID:             testRuleID1,
					Enabled:            true,
					FailureThreshold:   2,
					WindowSeconds:      60,
					BanDurationSeconds: 120,
				},
			},
			Keys: []PolicyKeyEntry{{
				KeyID:     "k-ipban",
				KeyDigest: HashAPIKey(validKey),
				Lifecycle: KeyLifecycleActive,
			}},
		}); err != nil {
			t.Fatalf("Apply failed: %v", err)
		}

		upstreamHandler, nextStarted := newTestSSEUpstream(t)
		h, _ := newTestGatewayHandler(t, upstreamHandler, store)
		srv := httptest.NewServer(h)
		defer srv.Close()

		// Open SSE stream from target IP (203.0.113.10), WS conn from target IP, and SSE stream from innocent IP (203.0.113.20).
		sseTarget := openTestSSEStream(t, &http.Client{}, srv.URL+"/v1/chat/completions", validKey, `{"model":"gpt-4o"}`, map[string]string{"X-Forwarded-For": "203.0.113.10"}, nextStarted)
		sseOther := openTestSSEStream(t, &http.Client{}, srv.URL+"/v1/chat/completions", validKey, `{"model":"gpt-4o"}`, map[string]string{"X-Forwarded-For": "203.0.113.20"}, nextStarted)
		defer sseOther.close()

		addr := strings.TrimPrefix(srv.URL, "http://")
		wsTarget, err := net.DialTimeout("tcp", addr, 2*time.Second)
		if err != nil {
			t.Fatalf("dial WS: %v", err)
		}
		reqStr := fmt.Sprintf(
			"GET /v1/realtime HTTP/1.1\r\nHost: %s\r\nX-Forwarded-For: 203.0.113.10\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nAuthorization: Bearer %s\r\n\r\n",
			addr, validKey,
		)
		if _, err := io.WriteString(wsTarget, reqStr); err != nil {
			_ = wsTarget.Close()
			t.Fatalf("write WS upgrade: %v", err)
		}
		wsResp, err := http.ReadResponse(bufio.NewReader(wsTarget), nil)
		if err != nil || wsResp.StatusCode != http.StatusSwitchingProtocols {
			_ = wsTarget.Close()
			t.Fatalf("WS upgrade failed: resp=%v err=%v", wsResp, err)
		}

		// Cross SE-04 failure threshold (2 unknown-key attempts) from 203.0.113.10.
		for attempt := 1; attempt <= 2; attempt++ {
			req, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/chat/completions", strings.NewReader(`{}`))
			req.Header.Set("Authorization", "Bearer sk-unknown-bad")
			req.Header.Set("X-Forwarded-For", "203.0.113.10")
			res, err := srv.Client().Do(req)
			if err != nil {
				t.Fatalf("bad key attempt %d: %v", attempt, err)
			}
			_ = res.Body.Close()
			wantStatus := http.StatusUnauthorized
			if attempt == 2 {
				wantStatus = http.StatusTooManyRequests
			}
			if res.StatusCode != wantStatus {
				t.Fatalf("attempt %d status = %d, want %d", attempt, res.StatusCode, wantStatus)
			}
		}

		assertSSETerminated(t, sseTarget, "se04_banned_ip_sse")
		assertWSClosed(t, wsTarget, "se04_banned_ip_ws")
		assertSSEStillOpen(t, sseOther, "se04_unbanned_ip_sse")
		sseOther.close()
		waitUntil(t, 3*time.Second, func() bool {
			d := store.Diagnostics()
			return d.ActiveInFlight == 0 && d.ActiveWSConnections == 0
		}, "ActiveInFlight and ActiveWSConnections after IP ban cleanup")
	})

	t.Run("gateway_admitter_withdrawal_revokes_active_sse_and_ws", func(t *testing.T) {
		t.Parallel()

		now := time.UnixMilli(1_766_100_000_000)
		const validKey = "sk-p24-admitter"

		state := FreshRouteState{
			InstallationID:     "inst-p24-admit",
			Generation:         "gen-p24-admit",
			OperationID:        "op-1",
			Revision:           1,
			Target:             "/control",
			Committed:          true,
			InferenceTarget:    "/gw",
			InferenceCommitted: true,
		}
		fresh := &FreshRoutes{state: state}

		var admitted atomic.Bool
		admitted.Store(true)
		admitter := NewGatewayAdmitter(fresh, func(context.Context) (FreshAuthority, error) {
			return FreshAuthority{
				FreshRouteState: state,
				GatewayAdmission: &GatewayAdmission{
					InstallationID: state.InstallationID,
					Generation:     state.Generation,
					Admitted:       admitted.Load(),
				},
			}, nil
		}, DefaultGatewayAdmissionTTL)

		store := NewPolicyStore(
			nil,
			WithPolicyClock(func() time.Time { return now }),
			WithPolicyFailClosedOnEmpty(true),
			WithPolicyFailClosedOnUnknown(true),
		)
		defer func() { _ = store.Close() }()
		if err := store.Apply(PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: state.InstallationID,
			Generation:     state.Generation,
			RestoreEpoch:   1,
			Revision:       1,
			GeneratedAtMs:  now.UnixMilli(),
			ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
			Keys: []PolicyKeyEntry{{
				KeyID:     "k-admit",
				KeyDigest: HashAPIKey(validKey),
				Lifecycle: KeyLifecycleActive,
			}},
		}); err != nil {
			t.Fatalf("store.Apply: %v", err)
		}

		upstreamHandler, nextStarted := newTestSSEUpstream(t)
		upstreamSrv := httptest.NewServer(upstreamHandler)
		defer upstreamSrv.Close()
		managerSrv := httptest.NewServer(http.NotFoundHandler())
		defer managerSrv.Close()

		managerURL, _ := url.Parse(managerSrv.URL)
		gatewayURL, _ := url.Parse(upstreamSrv.URL)
		h := NewFreshHandler(fresh, managerURL, gatewayURL, log.New(io.Discard, "", 0), nil)
		h.BindGatewayAdmitter(admitter)
		h.EnablePolicyStore(store)

		srv := httptest.NewServer(h)
		defer srv.Close()

		sse := openTestSSEStream(t, &http.Client{}, srv.URL+"/gw/v1/chat/completions", validKey, `{"model":"gpt-4o"}`, nil, nextStarted)
		wsConn := dialTestWSConn(t, srv.URL, "/gw/v1/realtime", validKey)
		if !admitter.IsCurrentlyAdmitted() {
			t.Fatal("expected admitter.IsCurrentlyAdmitted() == true while admitted")
		}

		// Withdraw Gateway admission and refresh admitter.
		admitted.Store(false)
		if admitter.Refresh(context.Background()) {
			t.Fatal("expected admitter.Refresh to return false after withdrawal")
		}
		if admitter.IsCurrentlyAdmitted() {
			t.Fatal("expected admitter.IsCurrentlyAdmitted() == false after withdrawal")
		}

		assertSSETerminated(t, sse, "admitter_withdrawal_sse")
		assertWSClosed(t, wsConn, "admitter_withdrawal_ws")
		waitUntil(t, 3*time.Second, func() bool {
			d := store.Diagnostics()
			return d.ActiveInFlight == 0 && d.ActiveWSConnections == 0
		}, "ActiveInFlight and ActiveWSConnections after admitter withdrawal")

		// Subsequent request must be denied with 503.
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/gw/v1/chat/completions", strings.NewReader(`{}`))
		req.Header.Set("Authorization", "Bearer "+validKey)
		res, err := srv.Client().Do(req)
		if err != nil {
			t.Fatalf("post-withdrawal request failed: %v", err)
		}
		_ = res.Body.Close()
		if res.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("post-withdrawal status = %d, want 503", res.StatusCode)
		}
	})

	t.Run("bind_scope_generation_change_revokes_active_sse_and_ws", func(t *testing.T) {
		t.Parallel()

		now := time.UnixMilli(1_766_200_000_000)
		const validKey = "sk-p24-bindscope"
		store := NewPolicyStore(
			nil,
			WithPolicyClock(func() time.Time { return now }),
			WithPolicyFailClosedOnEmpty(true),
			WithPolicyFailClosedOnUnknown(true),
		)
		defer func() { _ = store.Close() }()
		store.BindScope("inst-p24-scope", "gen-1")
		if err := store.Apply(PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-p24-scope",
			Generation:     "gen-1",
			RestoreEpoch:   1,
			Revision:       1,
			GeneratedAtMs:  now.UnixMilli(),
			ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
			Keys: []PolicyKeyEntry{{
				KeyID:     "k-scope",
				KeyDigest: HashAPIKey(validKey),
				Lifecycle: KeyLifecycleActive,
			}},
		}); err != nil {
			t.Fatalf("Apply failed: %v", err)
		}

		upstreamHandler, nextStarted := newTestSSEUpstream(t)
		h, _ := newTestGatewayHandler(t, upstreamHandler, store)
		srv := httptest.NewServer(h)
		defer srv.Close()

		sse := openTestSSEStream(t, &http.Client{}, srv.URL+"/v1/chat/completions", validKey, `{"model":"gpt-4o"}`, nil, nextStarted)
		wsConn := dialTestWSConn(t, srv.URL, "/v1/realtime", validKey)

		// Transition runtime scope to gen-2: must immediately revoke active SSE & WS.
		store.BindScope("inst-p24-scope", "gen-2")

		assertSSETerminated(t, sse, "bind_scope_sse")
		assertWSClosed(t, wsConn, "bind_scope_ws")
		waitUntil(t, 3*time.Second, func() bool {
			d := store.Diagnostics()
			return d.ActiveInFlight == 0 && d.ActiveWSConnections == 0
		}, "ActiveInFlight and ActiveWSConnections after BindScope")
	})
}

func TestMonotonicClockEnforcesKeyAndSnapshotExpiryAcrossWallClockStepBack(t *testing.T) {
	t.Parallel()

	t0 := time.Unix(1_767_000_000, 0).UTC()
	var mu sync.Mutex
	wall := t0
	mono := t0
	getWall := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return wall
	}
	getMono := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return mono
	}
	setClocks := func(nextWall, nextMono time.Time) {
		mu.Lock()
		wall = nextWall
		mono = nextMono
		mu.Unlock()
	}

	const (
		expKey  = "sk-p25-expiring"
		keepKey = "sk-p25-non-expiring"
	)

	store := NewPolicyStore(
		nil,
		WithPolicyClock(getWall),
		WithPolicyMonotonicClock(getMono),
		WithPolicyFailClosedOnEmpty(true),
		WithPolicyFailClosedOnUnknown(true),
	)
	defer func() { _ = store.Close() }()

	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-p25-mono",
		Generation:     "gen-1",
		RestoreEpoch:   1,
		Revision:       1,
		GeneratedAtMs:  t0.UnixMilli(),
		ExpiresAtMs:    t0.Add(60 * time.Second).UnixMilli(),
		Keys: []PolicyKeyEntry{
			{KeyID: "k-exp", KeyDigest: HashAPIKey(expKey), Lifecycle: KeyLifecycleActive, ExpiresAtMs: t0.Add(30 * time.Second).UnixMilli()},
			{KeyID: "k-keep", KeyDigest: HashAPIKey(keepKey), Lifecycle: KeyLifecycleActive},
		},
	}); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	eval := func(key string) PolicyDecision {
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		req.Header.Set("Authorization", "Bearer "+key)
		dec := store.EvaluateRequest(req)
		if dec.Release != nil {
			dec.Release()
		}
		return dec
	}

	// Initially both keys are allowed.
	if dec := eval(expKey); !dec.Allowed {
		t.Fatalf("expKey at t0 denied: %+v", dec)
	}
	if dec := eval(keepKey); !dec.Allowed {
		t.Fatalf("keepKey at t0 denied: %+v", dec)
	}

	// Step wall clock BACKWARD by 1 hour while monotonic clock advances +31s past expKey's 30s expiry.
	setClocks(t0.Add(-1*time.Hour), t0.Add(31*time.Second))
	if dec := eval(expKey); dec.Allowed || dec.StatusCode != http.StatusForbidden || dec.ErrorCode != "client_key_expired" {
		t.Fatalf("expKey with wall=-1h mono=+31s = %+v, want 403 client_key_expired", dec)
	}
	if store.IsDigestActive(HashAPIKey(expKey), true) {
		t.Fatal("IsDigestActive(expKey) must be false when monotonic clock passed key ExpiresAtMs")
	}
	if store.IsTrackedHTTPRequestActive("127.0.0.1", ProtocolOpenAIChat, "/v1/chat/completions", "", false, HashAPIKey(expKey), true) {
		t.Fatal("IsTrackedHTTPRequestActive(expKey) must be false when monotonic clock passed key ExpiresAtMs")
	}
	// Snapshot TTL (60s) has not elapsed yet, so keepKey remains allowed and SnapshotExpired == false.
	if store.Diagnostics().SnapshotExpired {
		t.Fatal("SnapshotExpired should still be false at mono=+31s (< 60s)")
	}
	if dec := eval(keepKey); !dec.Allowed {
		t.Fatalf("keepKey at wall=-1h mono=+31s denied: %+v", dec)
	}

	// Advance monotonic clock to +61s while wall clock stays rolled back at -1h -> snapshot expires!
	setClocks(t0.Add(-1*time.Hour), t0.Add(61*time.Second))
	if dec := eval(keepKey); dec.Allowed || dec.StatusCode != http.StatusServiceUnavailable || dec.ErrorCode != "policy_snapshot_expired" {
		t.Fatalf("keepKey at wall=-1h mono=+61s = %+v, want 503 policy_snapshot_expired", dec)
	}
	if !store.Diagnostics().SnapshotExpired {
		t.Fatal("Diagnostics().SnapshotExpired must be true when monotonic clock passed snapshot ExpiresAtMs")
	}
	if store.IsDigestActive(HashAPIKey(keepKey), true) {
		t.Fatal("IsDigestActive(keepKey) must be false when monotonic clock passed snapshot ExpiresAtMs")
	}
}

func TestSoftQuotaHoldRemainsBlockedPastResumesAtAndRateLimitsAutoRefresh(t *testing.T) {
	t.Parallel()

	t0 := time.Unix(1_768_000_000, 0).UTC()
	var mu sync.Mutex
	wall := t0
	mono := t0
	holdActive := true
	getWall := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return wall
	}
	getMono := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return mono
	}
	setClocks := func(nextWall, nextMono time.Time) {
		mu.Lock()
		wall = nextWall
		mono = nextMono
		mu.Unlock()
	}

	const keySecret = "sk-p27-soft-hold"
	var fetchCalls atomic.Int64
	fetcher := func(context.Context) (PolicySnapshot, error) {
		fetchCalls.Add(1)
		mu.Lock()
		curWall := wall
		isHeld := holdActive
		mu.Unlock()

		var soft *KeySoftQuotaSpec
		rev := int64(1)
		if isHeld {
			soft = &KeySoftQuotaSpec{
				PolicyID:       testPolicyID1,
				PolicyRevision: 1,
				Holds: []SoftQuotaHoldSpec{{
					RuleID:         testRuleID1,
					Metric:         QuotaMetricToken,
					State:          SoftQuotaStateBlocked,
					Reason:         "token ceiling reached",
					CoverageStatus: CoverageStatusComplete,
					Limit:          100,
					Used:           110,
					ResumesAtMs:    t0.Add(30 * time.Second).UnixMilli(),
				}},
			}
		} else {
			rev = 2
		}
		return PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-p27",
			Generation:     "gen-1",
			RestoreEpoch:   1,
			Revision:       rev,
			GeneratedAtMs:  curWall.UnixMilli(),
			ExpiresAtMs:    curWall.Add(4 * time.Minute).UnixMilli(),
			Keys: []PolicyKeyEntry{{
				KeyID:     "k-p27",
				KeyDigest: HashAPIKey(keySecret),
				Lifecycle: KeyLifecycleActive,
				SoftQuota: soft,
			}},
		}, nil
	}

	store := NewPolicyStore(
		fetcher,
		WithPolicyClock(getWall),
		WithPolicyMonotonicClock(getMono),
		WithPolicyPollInterval(10*time.Minute),
		WithPolicyExpirySweepInterval(25*time.Millisecond),
		WithPolicyFailClosedOnEmpty(true),
		WithPolicyFailClosedOnUnknown(true),
	)
	defer func() { _ = store.Close() }()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store.Start(ctx)
	waitUntil(t, 3*time.Second, func() bool { return store.Diagnostics().AppliedRevision == 1 }, "initial rev 1 apply")

	eval := func() PolicyDecision {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o"}`))
		req.Header.Set("Authorization", "Bearer "+keySecret)
		dec := store.EvaluateRequest(req)
		if dec.Release != nil {
			dec.Release()
		}
		return dec
	}

	// Advance wall clock past ResumesAtMs (30s -> 35s) while Manager still holds rev 1.
	setClocks(t0.Add(35*time.Second), t0.Add(10*time.Millisecond))
	callsBeforeBurst := fetchCalls.Load()
	for i := range 10 {
		dec := eval()
		if dec.Allowed || dec.StatusCode != http.StatusTooManyRequests || dec.ErrorCode != "soft_quota_exceeded" || dec.RetryAfterSeconds != 1 {
			t.Fatalf("burst req %d past ResumesAtMs on stale snapshot = %+v, want 429 soft_quota_exceeded RetryAfter=1", i+1, dec)
		}
	}
	// Rate limiter (250ms monotonic cooldown) must bound refreshes triggered during a high-QPS burst.
	time.Sleep(60 * time.Millisecond)
	if delta := fetchCalls.Load() - callsBeforeBurst; delta > 2 {
		t.Fatalf("burst within 250ms triggered %d fetches, want <= 2 (rate-limited)", delta)
	}

	// Now Manager clears the hold and monotonic clock advances past the 250ms cooldown.
	mu.Lock()
	holdActive = false
	mono = mono.Add(300 * time.Millisecond)
	mu.Unlock()

	// Expiry sweep triggers auto-refresh promptly (well below 10m poll interval) and applies rev 2!
	waitUntil(t, 3*time.Second, func() bool { return store.Diagnostics().AppliedRevision == 2 }, "refreshed rev 2 with cleared soft hold")
	if dec := eval(); !dec.Allowed {
		t.Fatalf("after cleared rev 2 expected 200 OK, got %+v", dec)
	}
}

func TestPolicyStoreTriggerRefreshWakesPollLoopAndCoalescesBursts(t *testing.T) {
	t.Parallel()

	now := time.Unix(1_769_000_000, 0).UTC()
	var rev atomic.Int64
	rev.Store(1)
	var fetchCalls atomic.Int64
	blockSecondFetch := make(chan struct{})
	inSecondFetch := make(chan struct{})
	var secondOnce sync.Once

	fetcher := func(context.Context) (PolicySnapshot, error) {
		n := fetchCalls.Add(1)
		if n == 2 {
			secondOnce.Do(func() { close(inSecondFetch) })
			<-blockSecondFetch
		}
		r := rev.Load()
		return PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-p28",
			Generation:     "gen-1",
			RestoreEpoch:   1,
			Revision:       r,
			GeneratedAtMs:  now.UnixMilli(),
			ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
			Keys: []PolicyKeyEntry{{
				KeyID:     "k-p28",
				KeyDigest: HashAPIKey("sk-p28"),
				Lifecycle: KeyLifecycleActive,
			}},
		}, nil
	}

	store := NewPolicyStore(
		fetcher,
		WithPolicyClock(func() time.Time { return now }),
		WithPolicyPollInterval(10*time.Minute),
		WithPolicyFailClosedOnEmpty(true),
	)
	defer func() { _ = store.Close() }()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store.Start(ctx)
	waitUntil(t, 3*time.Second, func() bool { return store.Diagnostics().AppliedRevision == 1 }, "initial rev 1")

	rev.Store(2)
	store.TriggerRefresh()
	select {
	case <-inSecondFetch:
	case <-time.After(2 * time.Second):
		t.Fatal("TriggerRefresh did not wake poll loop promptly")
	}

	// Burst 20 concurrent triggers while fetch #2 is in flight -> must coalesce into at most 1 follow-up fetch (#3).
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			store.TriggerRefresh()
		}()
	}
	wg.Wait()
	close(blockSecondFetch)

	waitUntil(t, 3*time.Second, func() bool { return store.Diagnostics().AppliedRevision == 2 }, "rev 2 applied")
	time.Sleep(50 * time.Millisecond)
	if got := fetchCalls.Load(); got > 3 {
		t.Fatalf("coalesced fetchCalls = %d, want <= 3", got)
	}

	// Sanity check JSON encoding of PolicyDiagnostics remains valid.
	if raw, err := json.Marshal(store.Diagnostics()); err != nil || len(raw) == 0 {
		t.Fatalf("marshal diagnostics failed: %v", err)
	}
}

func TestSpecialUngovernedSSEStreamsCanceledOnModelACLOrModelSoftHold(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_770_000_000_000)
	const (
		keyInteractions = "sk-ungov-interactions"
		keyLive         = "sk-ungov-live"
	)
	store := NewPolicyStore(
		nil,
		WithPolicyClock(func() time.Time { return now }),
		WithPolicyFailClosedOnEmpty(true),
		WithPolicyFailClosedOnUnknown(true),
	)
	defer func() { _ = store.Close() }()

	makeKeys := func() []PolicyKeyEntry {
		return []PolicyKeyEntry{
			{KeyID: "k-inter", KeyDigest: HashAPIKey(keyInteractions), Lifecycle: KeyLifecycleActive},
			{KeyID: "k-live", KeyDigest: HashAPIKey(keyLive), Lifecycle: KeyLifecycleActive},
		}
	}
	applyKeys := func(rev int64, keys []PolicyKeyEntry) {
		t.Helper()
		if err := store.Apply(PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-ungov-sse",
			Generation:     "gen-1",
			RestoreEpoch:   1,
			Revision:       rev,
			GeneratedAtMs:  now.UnixMilli(),
			ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
			Keys:           keys,
		}); err != nil {
			t.Fatalf("Apply rev %d: %v", rev, err)
		}
	}
	applyKeys(1, makeKeys())

	upstreamHandler, nextStarted := newTestSSEUpstream(t)
	h, _ := newTestGatewayHandler(t, upstreamHandler, store)
	srv := httptest.NewServer(h)
	defer srv.Close()

	client := &http.Client{}
	sInteractions := openTestSSEStream(t, client, srv.URL+"/v1beta/interactions", keyInteractions, `{"input":"hi"}`, nil, nextStarted)
	sLive := openTestSSEStream(t, client, srv.URL+"/v1/live", keyLive, `{"setup":{}}`, nil, nextStarted)

	// Attaching ModelAccess to keyInteractions must immediately cancel /v1beta/interactions SSE
	// (matching admission's 403 model_acl_protocol_unsupported), while keeping /v1/live open.
	keys := makeKeys()
	keys[0].ModelAccess = &KeyModelAccessSpec{
		PolicyID:       testPolicyID1,
		PolicyRevision: 2,
		RuleID:         testRuleID1,
		Mode:           ModelAccessModeAllowlist,
		Models:         []string{"gpt-4o"},
	}
	applyKeys(2, keys)
	assertSSETerminated(t, sInteractions, "interactions_canceled_on_model_acl")
	assertSSEStillOpen(t, sLive, "live_still_open_when_only_other_key_has_acl")

	// Attaching a model-scoped soft quota hold to keyLive must immediately cancel /v1/live SSE.
	keys[1].SoftQuota = &KeySoftQuotaSpec{
		PolicyID:       testPolicyID1,
		PolicyRevision: 3,
		Holds: []SoftQuotaHoldSpec{{
			RuleID:         testRuleID2,
			Metric:         QuotaMetricToken,
			ModelSelector:  "gpt-4o",
			State:          SoftQuotaStateBlocked,
			Reason:         "model hold",
			CoverageStatus: CoverageStatusComplete,
			Limit:          10,
			Used:           20,
			ResumesAtMs:    now.Add(time.Minute).UnixMilli(),
		}},
	}
	applyKeys(3, keys)
	assertSSETerminated(t, sLive, "live_canceled_on_model_soft_hold")
	waitUntil(t, 3*time.Second, func() bool { return store.Diagnostics().ActiveInFlight == 0 }, "ActiveInFlight == 0 after special ungoverned revocation")

	// Confirm admission parity: both paths are now denied with 403 model_acl_protocol_unsupported.
	for _, tc := range []struct {
		path string
		key  string
	}{
		{"/v1beta/interactions", keyInteractions},
		{"/v1/live", keyLive},
	} {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+tc.path, strings.NewReader(`{}`))
		req.Header.Set("Authorization", "Bearer "+tc.key)
		req.Header.Set("Content-Type", "application/json")
		res, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s post-revocation request: %v", tc.path, err)
		}
		bodyBytes, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if res.StatusCode != http.StatusForbidden || !strings.Contains(string(bodyBytes), "model_acl_protocol_unsupported") {
			t.Fatalf("%s post-revocation = %d %s, want 403 model_acl_protocol_unsupported", tc.path, res.StatusCode, string(bodyBytes))
		}
	}
}

func TestGatewayAdmitterExpirySweepRevokesActiveStreamsDuringManagerOutage(t *testing.T) {
	t.Parallel()

	t.Run("admitter_start_expiry_sweep_revokes_without_policy_store", func(t *testing.T) {
		t.Parallel()

		var clockMu sync.Mutex
		curNow := time.Date(2026, 12, 21, 11, 0, 0, 0, time.UTC)
		getNow := func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return curNow
		}
		advance := func(d time.Duration) {
			clockMu.Lock()
			curNow = curNow.Add(d)
			clockMu.Unlock()
		}

		state := FreshRouteState{
			InstallationID:     "inst-sweep-no-ps",
			Generation:         "gen-1",
			OperationID:        "op-1",
			Revision:           1,
			Target:             "/control",
			Committed:          true,
			InferenceTarget:    "/gw",
			InferenceCommitted: true,
		}
		fresh := &FreshRoutes{state: state}
		var managerOutage atomic.Bool
		admitter := NewGatewayAdmitter(fresh, func(context.Context) (FreshAuthority, error) {
			if managerOutage.Load() {
				return FreshAuthority{}, MarkTransientAdmissionError(errors.New("transient manager outage"))
			}
			return FreshAuthority{
				FreshRouteState: state,
				GatewayAdmission: &GatewayAdmission{
					InstallationID: state.InstallationID,
					Generation:     state.Generation,
					Admitted:       true,
				},
			}, nil
		}, 120*time.Millisecond)
		admitter.now = getNow

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		admitter.Start(ctx)

		upstreamHandler, nextStarted := newTestSSEUpstream(t)
		upstreamSrv := httptest.NewServer(upstreamHandler)
		defer upstreamSrv.Close()
		managerSrv := httptest.NewServer(http.NotFoundHandler())
		defer managerSrv.Close()

		managerURL, _ := url.Parse(managerSrv.URL)
		gatewayURL, _ := url.Parse(upstreamSrv.URL)
		h := NewFreshHandler(fresh, managerURL, gatewayURL, log.New(io.Discard, "", 0), nil)
		h.BindGatewayAdmitter(admitter)
		srv := httptest.NewServer(h)
		defer srv.Close()

		sse := openTestSSEStream(t, &http.Client{}, srv.URL+"/gw/v1/chat/completions", "", `{"model":"gpt-4o"}`, nil, nextStarted)
		wsConn := dialTestWSConn(t, srv.URL, "/gw/v1/realtime", "")
		if !admitter.IsCurrentlyAdmitted() {
			t.Fatal("expected initial admission")
		}

		// Enter transient Manager outage and advance clock past TTL without new traffic or PolicyStore.
		managerOutage.Store(true)
		advance(200 * time.Millisecond)
		assertSSETerminated(t, sse, "admitter_start_expiry_sweep_sse")
		assertWSClosed(t, wsConn, "admitter_start_expiry_sweep_ws")
	})

	t.Run("policy_store_expiry_sweep_revokes_when_admitter_ttl_expires", func(t *testing.T) {
		t.Parallel()

		var clockMu sync.Mutex
		curNow := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
		getNow := func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return curNow
		}
		advance := func(d time.Duration) {
			clockMu.Lock()
			curNow = curNow.Add(d)
			clockMu.Unlock()
		}

		const validKey = "sk-admitter-ps-sweep"
		state := FreshRouteState{
			InstallationID:     "inst-sweep-ps",
			Generation:         "gen-1",
			OperationID:        "op-1",
			Revision:           1,
			Target:             "/control",
			Committed:          true,
			InferenceTarget:    "/gw",
			InferenceCommitted: true,
		}
		fresh := &FreshRoutes{state: state}
		var managerOutage atomic.Bool
		// Large admitter TTL (15s) and NO admitter.Start; PolicyStore's sweep loop must check admitter.
		admitter := NewGatewayAdmitter(fresh, func(context.Context) (FreshAuthority, error) {
			if managerOutage.Load() {
				return FreshAuthority{}, MarkTransientAdmissionError(errors.New("transient manager outage"))
			}
			return FreshAuthority{
				FreshRouteState: state,
				GatewayAdmission: &GatewayAdmission{
					InstallationID: state.InstallationID,
					Generation:     state.Generation,
					Admitted:       true,
				},
			}, nil
		}, 15*time.Second)
		admitter.now = getNow

		store := NewPolicyStore(
			nil,
			WithPolicyClock(getNow),
			WithPolicyExpirySweepInterval(20*time.Millisecond),
			WithPolicyFailClosedOnEmpty(true),
			WithPolicyFailClosedOnUnknown(true),
		)
		defer func() { _ = store.Close() }()
		if err := store.Apply(PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: state.InstallationID,
			Generation:     state.Generation,
			RestoreEpoch:   1,
			Revision:       1,
			GeneratedAtMs:  curNow.UnixMilli(),
			ExpiresAtMs:    curNow.Add(5 * time.Minute).UnixMilli(),
			Keys: []PolicyKeyEntry{{
				KeyID:     "k-sweep",
				KeyDigest: HashAPIKey(validKey),
				Lifecycle: KeyLifecycleActive,
			}},
		}); err != nil {
			t.Fatalf("Apply: %v", err)
		}

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		store.Start(ctx)

		upstreamHandler, nextStarted := newTestSSEUpstream(t)
		upstreamSrv := httptest.NewServer(upstreamHandler)
		defer upstreamSrv.Close()
		managerSrv := httptest.NewServer(http.NotFoundHandler())
		defer managerSrv.Close()

		managerURL, _ := url.Parse(managerSrv.URL)
		gatewayURL, _ := url.Parse(upstreamSrv.URL)
		h := NewFreshHandler(fresh, managerURL, gatewayURL, log.New(io.Discard, "", 0), nil)
		h.BindGatewayAdmitter(admitter)
		h.EnablePolicyStore(store)
		srv := httptest.NewServer(h)
		defer srv.Close()

		sse := openTestSSEStream(t, &http.Client{}, srv.URL+"/gw/v1/chat/completions", validKey, `{"model":"gpt-4o"}`, nil, nextStarted)
		wsConn := dialTestWSConn(t, srv.URL, "/gw/v1/realtime", validKey)

		// Advance clock past admitter's 15s TTL while PolicyStore snapshot (5m) is still valid.
		managerOutage.Store(true)
		advance(20 * time.Second)
		assertSSETerminated(t, sse, "policy_store_sweep_admitter_expired_sse")
		assertWSClosed(t, wsConn, "policy_store_sweep_admitter_expired_ws")
	})
}

func TestCatalogListInFlightRevocationAndEquivalence(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_770_100_000_000)
	const (
		keyNoACL   = "sk-catalog-no-acl"
		keyWithACL = "sk-catalog-with-acl"
		keySoft    = "sk-catalog-soft"
	)

	store := NewPolicyStore(
		nil,
		WithPolicyClock(func() time.Time { return now }),
		WithPolicyFailClosedOnEmpty(true),
		WithPolicyFailClosedOnUnknown(true),
	)
	defer func() { _ = store.Close() }()

	baseACL := func(rev int64, models ...string) *KeyModelAccessSpec {
		return &KeyModelAccessSpec{
			PolicyID:       testPolicyID1,
			PolicyRevision: rev,
			RuleID:         testRuleID1,
			Mode:           ModelAccessModeAllowlist,
			Models:         models,
		}
	}

	makeKeys := func() []PolicyKeyEntry {
		return []PolicyKeyEntry{
			{KeyID: "k-noacl", KeyDigest: HashAPIKey(keyNoACL), Lifecycle: KeyLifecycleActive},
			{KeyID: "k-acl", KeyDigest: HashAPIKey(keyWithACL), Lifecycle: KeyLifecycleActive, ModelAccess: baseACL(1, "gpt-4o", "claude-sonnet")},
			{KeyID: "k-soft", KeyDigest: HashAPIKey(keySoft), Lifecycle: KeyLifecycleActive},
		}
	}
	applyKeys := func(rev int64, keys []PolicyKeyEntry) {
		t.Helper()
		if err := store.Apply(PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-catalog-sse",
			Generation:     "gen-1",
			RestoreEpoch:   1,
			Revision:       rev,
			GeneratedAtMs:  now.UnixMilli(),
			ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
			Keys:           keys,
		}); err != nil {
			t.Fatalf("Apply rev %d: %v", rev, err)
		}
	}
	applyKeys(1, makeKeys())

	type pendingGet struct {
		method    string
		path      string
		ctxDone   <-chan struct{}
		releaseCh chan struct{}
	}
	pendingGets := make(chan pendingGet, 16)
	sseUpstream, nextStarted := newTestSSEUpstream(t)
	mixedUpstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && isModelCatalogListPath(r.URL.Path) {
			releaseCh := make(chan struct{})
			pendingGets <- pendingGet{
				method:    r.Method,
				path:      r.URL.Path,
				ctxDone:   r.Context().Done(),
				releaseCh: releaseCh,
			}
			select {
			case <-r.Context().Done():
				return
			case <-releaseCh:
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"object":"list","data":[{"id":"gpt-4o"},{"id":"claude-sonnet"}]}`)
				return
			}
		}
		sseUpstream.ServeHTTP(w, r)
	})

	h, _ := newTestGatewayHandler(t, mixedUpstream, store)
	srv := httptest.NewServer(h)
	defer srv.Close()
	client := &http.Client{}

	startInFlightGet := func(apiKey, path string) (pendingGet, chan *http.Response, chan error) {
		t.Helper()
		respCh := make(chan *http.Response, 1)
		errCh := make(chan error, 1)
		go func() {
			req, _ := http.NewRequest(http.MethodGet, srv.URL+path, nil)
			req.Header.Set("Authorization", "Bearer "+apiKey)
			res, err := client.Do(req)
			if err != nil {
				errCh <- err
				return
			}
			respCh <- res
		}()
		select {
		case pg := <-pendingGets:
			return pg, respCh, errCh
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for upstream GET %s", path)
			return pendingGet{}, nil, nil
		}
	}

	// 1. POST /v1/models (not catalog GET) is canceled when ModelAccess attaches.
	postModels := openTestSSEStream(t, client, srv.URL+"/v1/models", keyNoACL, `{}`, nil, nextStarted)
	// Also start GET /v1/models without ModelAccess -> must also be canceled when ModelAccess attaches.
	getNoACL, getNoACLResp, getNoACLErr := startInFlightGet(keyNoACL, "/v1/models")
	// Also start GET /v1/models with ModelAccess (["gpt-4o", "claude-sonnet"]).
	getWithACL, getWithACLResp, getWithACLErr := startInFlightGet(keyWithACL, "/v1/models")

	// Rev 2: attach ModelAccess to keyNoACL, while keeping keyWithACL's ACL structurally identical
	// (only policyRevision and slice order changed).
	keys := makeKeys()
	keys[0].ModelAccess = baseACL(2, "gpt-4o")
	keys[1].ModelAccess = baseACL(2, "claude-sonnet", "gpt-4o")
	applyKeys(2, keys)

	assertSSETerminated(t, postModels, "post_v1_models_canceled_on_model_acl")
	select {
	case <-getNoACL.ctxDone:
	case <-time.After(3 * time.Second):
		t.Fatal("GET /v1/models started without ModelAccess was not canceled when ModelAccess attached")
	}
	select {
	case res := <-getNoACLResp:
		_ = res.Body.Close()
		if res.StatusCode == http.StatusOK {
			t.Fatal("expected canceled GET /v1/models not to return 200")
		}
	case <-getNoACLErr:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for canceled GET /v1/models response")
	}

	// getWithACL must stay open across unrelated refresh with structurally equivalent ACL.
	select {
	case <-getWithACL.ctxDone:
		t.Fatal("GET /v1/models was spuriously canceled on identical ModelAccess")
	case <-time.After(60 * time.Millisecond):
	}
	close(getWithACL.releaseCh)
	select {
	case err := <-getWithACLErr:
		t.Fatalf("GET /v1/models with identical ACL failed: %v", err)
	case res := <-getWithACLResp:
		raw, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if res.StatusCode != http.StatusOK || !strings.Contains(string(raw), "gpt-4o") || !strings.Contains(string(raw), "claude-sonnet") {
			t.Fatalf("GET /v1/models with identical ACL = %d %s", res.StatusCode, string(raw))
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for allowed GET /v1/models response")
	}

	// 2. GET /v1/models started with broader ModelAccess IS canceled when ModelAccess narrows.
	getNarrow, getNarrowResp, getNarrowErr := startInFlightGet(keyWithACL, "/v1/models")
	keys = makeKeys()
	keys[0].ModelAccess = baseACL(3, "gpt-4o")
	keys[1].ModelAccess = baseACL(3, "claude-sonnet")
	applyKeys(3, keys)
	select {
	case <-getNarrow.ctxDone:
	case <-time.After(3 * time.Second):
		t.Fatal("GET /v1/models was not canceled when ModelAccess narrowed")
	}
	select {
	case res := <-getNarrowResp:
		_ = res.Body.Close()
		if res.StatusCode == http.StatusOK {
			t.Fatal("expected narrowed GET /v1/models not to return 200")
		}
	case <-getNarrowErr:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for narrowed GET /v1/models response")
	}

	// 3. POST /v1/models is canceled on model-scoped SoftQuota hold, while GET /v1/models stays open
	// for model-scoped SoftQuota hold and cancels on non-model SoftQuota hold.
	postSoftModels := openTestSSEStream(t, client, srv.URL+"/v1/models", keySoft, `{}`, nil, nextStarted)
	getSoftModels, getSoftResp, getSoftErr := startInFlightGet(keySoft, "/v1/models")
	keys[2].SoftQuota = &KeySoftQuotaSpec{
		PolicyID:       testPolicyID1,
		PolicyRevision: 4,
		Holds: []SoftQuotaHoldSpec{{
			RuleID:         testRuleID2,
			Metric:         QuotaMetricToken,
			ModelSelector:  "gpt-4o",
			State:          SoftQuotaStateBlocked,
			CoverageStatus: CoverageStatusComplete,
			Limit:          10,
			Used:           20,
			ResumesAtMs:    now.Add(time.Minute).UnixMilli(),
		}},
	}
	applyKeys(4, keys)
	assertSSETerminated(t, postSoftModels, "post_v1_models_canceled_on_model_soft_hold")
	select {
	case <-getSoftModels.ctxDone:
		t.Fatal("GET /v1/models was unexpectedly canceled by model-scoped soft quota hold")
	case <-time.After(60 * time.Millisecond):
	}

	// Now attach a non-model SoftQuota hold -> GET /v1/models must be canceled.
	keys[2].SoftQuota = &KeySoftQuotaSpec{
		PolicyID:       testPolicyID1,
		PolicyRevision: 5,
		Holds: []SoftQuotaHoldSpec{{
			RuleID:         testRuleID3,
			Metric:         QuotaMetricToken,
			State:          SoftQuotaStateBlocked,
			CoverageStatus: CoverageStatusComplete,
			Limit:          10,
			Used:           20,
			ResumesAtMs:    now.Add(time.Minute).UnixMilli(),
		}},
	}
	applyKeys(5, keys)
	select {
	case <-getSoftModels.ctxDone:
	case <-time.After(3 * time.Second):
		t.Fatal("GET /v1/models was not canceled by non-model soft quota hold")
	}
	select {
	case res := <-getSoftResp:
		_ = res.Body.Close()
	case <-getSoftErr:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for non-model-soft-hold GET /v1/models error")
	}

	// 4. Direct exported IsTrackedHTTPRequestActive fails closed for /v1/models (since isCatalogList=false, boundACL=nil).
	if store.IsTrackedHTTPRequestActive("127.0.0.1", ProtocolOpenAIChat, "/v1/models", "", false, HashAPIKey(keyWithACL), true) {
		t.Fatal("direct IsTrackedHTTPRequestActive(/v1/models) must fail closed when ModelAccess is active")
	}
	if store.IsTrackedHTTPRequestActive("127.0.0.1", ProtocolOpenAIChat, "/v1/models", "", false, HashAPIKey(keySoft), true) {
		t.Fatal("direct IsTrackedHTTPRequestActive(/v1/models) must fail closed when SoftQuota is active")
	}
}

func TestConcurrencyQueueWaitersWakeImmediatelyOnRollbackLatch(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_770_200_000_000)
	const keySecret = "sk-queue-rollback-wake"
	store := NewPolicyStore(
		nil,
		WithPolicyClock(func() time.Time { return now }),
		WithPolicyFailClosedOnEmpty(true),
		WithPolicyFailClosedOnUnknown(true),
	)
	defer func() { _ = store.Close() }()

	makeSnap := func(rev int64, epoch uint64) PolicySnapshot {
		return PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-q-rollback",
			Generation:     "gen-1",
			RestoreEpoch:   epoch,
			Revision:       rev,
			GeneratedAtMs:  now.UnixMilli(),
			ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
			Keys: []PolicyKeyEntry{{
				KeyID:     "k-q",
				KeyDigest: HashAPIKey(keySecret),
				Lifecycle: KeyLifecycleActive,
				Traffic: &KeyTrafficLimits{
					MaxConcurrent:  1,
					QueueMaxDepth:  4,
					QueueTimeoutMs: 10000,
				},
			}},
		}
	}
	if err := store.Apply(makeSnap(2, 1)); err != nil {
		t.Fatalf("Apply rev=2: %v", err)
	}

	// Request 1 takes the sole concurrency slot.
	req1 := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	req1.Header.Set("Authorization", "Bearer "+keySecret)
	dec1 := store.EvaluateRequest(req1)
	if !dec1.Allowed || dec1.Release == nil {
		t.Fatalf("req1 denied: %+v", dec1)
	}
	defer dec1.Release()

	// Request 2 parks in the concurrency queue with a 10s queue timeout.
	dec2Ch := make(chan PolicyDecision, 1)
	go func() {
		req2 := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		req2.Header.Set("Authorization", "Bearer "+keySecret)
		dec2Ch <- store.EvaluateRequest(req2)
	}()
	waitUntil(t, 3*time.Second, func() bool { return store.Diagnostics().QueuedNow == 1 }, "req2 parked in concurrency queue")

	// Trigger revision rollback in Apply -> must latch rollback AND wake req2 immediately with 503.
	started := time.Now()
	if err := store.Apply(makeSnap(1, 1)); err == nil {
		t.Fatal("expected Apply(rev=1) rollback to fail")
	}
	select {
	case dec2 := <-dec2Ch:
		if dec2.Allowed || dec2.StatusCode != http.StatusServiceUnavailable || dec2.ErrorCode != "durable_quota_state_unavailable" {
			t.Fatalf("woken req2 = %+v, want 503 durable_quota_state_unavailable", dec2)
		}
		if elapsed := time.Since(started); elapsed > 2*time.Second {
			t.Fatalf("req2 wakeup took %v, expected immediate wakeup", elapsed)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("queued waiter was not woken promptly on rollback latch")
	}
}

func TestPolicyStoreStartDoesNotLaunchDetachedRefreshAfterCancel(t *testing.T) {
	t.Parallel()

	now := time.Unix(1_770_300_000, 0).UTC()
	var fetchCalls atomic.Int64
	var sawCancelled atomic.Bool
	inFetch := make(chan struct{})
	var once sync.Once

	fetcher := func(ctx context.Context) (PolicySnapshot, error) {
		n := fetchCalls.Add(1)
		if n == 1 {
			once.Do(func() { close(inFetch) })
			<-ctx.Done()
			sawCancelled.Store(true)
			return PolicySnapshot{}, ctx.Err()
		}
		return PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-cancel-start",
			Generation:     "gen-1",
			RestoreEpoch:   1,
			Revision:       n,
			GeneratedAtMs:  now.UnixMilli(),
			ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		}, nil
	}

	// Already-canceled context passed to Start must not issue any fetch at all.
	canceledCtx, cancel0 := context.WithCancel(context.Background())
	cancel0()
	store0 := NewPolicyStore(fetcher, WithPolicyClock(func() time.Time { return now }), WithPolicyPollInterval(10*time.Millisecond))
	defer func() { _ = store0.Close() }()
	store0.Start(canceledCtx)
	time.Sleep(30 * time.Millisecond)
	if got := fetchCalls.Load(); got != 0 {
		t.Fatalf("Start with canceled ctx invoked %d fetches, want 0", got)
	}

	// Canceling lifecycle ctx while initial fetch is in flight cancels the fetch ctx
	// and prevents subsequent ticker/trigger refreshes from launching.
	store1 := NewPolicyStore(fetcher, WithPolicyClock(func() time.Time { return now }), WithPolicyPollInterval(10*time.Millisecond))
	defer func() { _ = store1.Close() }()
	ctx1, cancel1 := context.WithCancel(context.Background())
	store1.Start(ctx1)
	select {
	case <-inFetch:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for initial Start fetch")
	}
	cancel1()
	waitUntil(t, 2*time.Second, sawCancelled.Load, "in-flight Start fetch canceled with lifecycle ctx")
	store1.TriggerRefresh()
	time.Sleep(40 * time.Millisecond)
	if got := fetchCalls.Load(); got != 1 {
		t.Fatalf("fetchCalls after cancel = %d, want 1", got)
	}
}

func TestIPBanCanonicalizationEpochAndMonotonicClockInInFlightChecks(t *testing.T) {
	t.Parallel()

	base := time.Now()
	const validKey = "sk-ipban-canon"
	store := NewPolicyStore(
		nil,
		WithPolicyClock(time.Now),
		WithTrustedProxies([]string{"127.0.0.1/32", "::1/128"}),
		WithPolicyFailClosedOnEmpty(true),
		WithPolicyFailClosedOnUnknown(true),
	)
	defer func() { _ = store.Close() }()

	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-ipban-canon",
		Generation:     "gen-1",
		RestoreEpoch:   1,
		Revision:       1,
		GeneratedAtMs:  base.UnixMilli(),
		ExpiresAtMs:    base.Add(5 * time.Minute).UnixMilli(),
		GlobalAccess: &GlobalAccessLimits{
			AnomalyIPBan: &AnomalyIPBanSpec{
				RuleID:             testRuleID1,
				Enabled:            true,
				FailureThreshold:   2,
				WindowSeconds:      60,
				BanDurationSeconds: 120,
			},
		},
		Keys: []PolicyKeyEntry{{
			KeyID:     "k-canon",
			KeyDigest: HashAPIKey(validKey),
			Lifecycle: KeyLifecycleActive,
		}},
	}); err != nil {
		t.Fatalf("Apply: %v", err)
	}

	// Record 2 failures using IPv4-mapped IPv6 form via X-Forwarded-For or direct EvaluateRequest.
	for i := range 2 {
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		req.RemoteAddr = "127.0.0.1:12345"
		req.Header.Set("X-Forwarded-For", "::ffff:203.0.113.50")
		req.Header.Set("Authorization", "Bearer sk-unknown-key")
		dec := store.EvaluateRequest(req)
		if i == 0 && dec.StatusCode != http.StatusUnauthorized {
			t.Fatalf("attempt 1 = %+v, want 401", dec)
		}
		if i == 1 && dec.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("attempt 2 = %+v, want 429", dec)
		}
	}

	digest := HashAPIKey(validKey)
	for _, variant := range []string{"203.0.113.50", "::ffff:203.0.113.50", "203.0.113.50:9999", "[::ffff:203.0.113.50]:9999"} {
		if store.IsTrackedHTTPRequestActive(variant, ProtocolOpenAIChat, "/v1/chat/completions", "gpt-4o", false, digest, true) {
			t.Fatalf("IsTrackedHTTPRequestActive(%q) = true, want false for banned IP variant", variant)
		}
		if store.IsTrackedWSConnActive(variant, ProtocolOpenAIResponsesWS, "/v1/realtime", false, digest, true) {
			t.Fatalf("IsTrackedWSConnActive(%q) = true, want false for banned IP variant", variant)
		}
	}

	// Direct tracker epoch verification: mismatched scopeEpoch must not treat prior epoch ban as active.
	tracker := newIPBanTracker()
	_, cfg, err := validateAndCompileGlobalAnomalyIPBan(&AnomalyIPBanSpec{
		RuleID:             testRuleID1,
		Enabled:            true,
		FailureThreshold:   1,
		WindowSeconds:      60,
		BanDurationSeconds: 120,
	})
	if err != nil {
		t.Fatalf("compileAnomalyIPBan: %v", err)
	}
	tracker.reconcile(cfg, 2, 1, base)
	if banned, _, _ := tracker.recordFailure("[::ffff:203.0.113.60]:4321", 2, base); !banned {
		t.Fatal("expected failure to ban normalized IP")
	}
	if !tracker.isBanned("203.0.113.60", 2, base) {
		t.Fatal("expected isBanned to match canonicalized IP for matching epoch")
	}
	if tracker.isBanned("203.0.113.60", 1, base) {
		t.Fatal("expected isBanned to return false on mismatched scopeEpoch")
	}
}

func TestNilCompiledSnapshotRejectsAuthenticatedPostTrackFenceEvenWhenFailClosedOnEmptyFalse(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_770_400_000_000)
	const keySecret = "sk-nil-compiled-fence"
	store := NewPolicyStore(
		nil,
		WithPolicyClock(func() time.Time { return now }),
		WithPolicyFailClosedOnEmpty(false),
		WithPolicyFailClosedOnUnknown(false),
	)
	defer func() { _ = store.Close() }()

	store.BindScope("inst-a", "gen-a")
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-a",
		Generation:     "gen-a",
		RestoreEpoch:   1,
		Revision:       1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{{
			KeyID:     "k-old",
			KeyDigest: HashAPIKey(keySecret),
			Lifecycle: KeyLifecycleActive,
		}},
	}); err != nil {
		t.Fatalf("Apply: %v", err)
	}

	// BindScope clears s.current (compiled == nil) while failClosedOnEmpty == false.
	store.BindScope("inst-b", "gen-b")
	digest := HashAPIKey(keySecret)

	// Authenticated requests (requireKnown == true) must be rejected when compiled == nil.
	if store.IsTrackedHTTPRequestActive("127.0.0.1", ProtocolOpenAIChat, "/v1/chat/completions", "gpt-4o", false, digest, true) {
		t.Fatal("IsTrackedHTTPRequestActive must reject requireKnown=true when compiled==nil")
	}
	if store.IsTrackedWSConnActive("127.0.0.1", ProtocolOpenAIResponsesWS, "/v1/realtime", false, digest, true) {
		t.Fatal("IsTrackedWSConnActive must reject requireKnown=true when compiled==nil")
	}
	// Unauthenticated keyless request (requireKnown == false) still follows !failClosedOnEmpty.
	if !store.IsTrackedHTTPRequestActive("127.0.0.1", ProtocolOpenAIChat, "/v1/chat/completions", "", false, "", false) {
		t.Fatal("IsTrackedHTTPRequestActive should allow requireKnown=false when failClosedOnEmpty=false")
	}
}

func TestSoftHoldRetryAfterAndSweepUseMonotonicClockAcrossWallRollback(t *testing.T) {
	t.Parallel()

	t0 := time.Unix(1_770_500_000, 0).UTC()
	var mu sync.Mutex
	wall := t0
	mono := t0
	holdActive := true
	getWall := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return wall
	}
	getMono := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return mono
	}
	setClocks := func(nextWall, nextMono time.Time) {
		mu.Lock()
		wall = nextWall
		mono = nextMono
		mu.Unlock()
	}

	const (
		keyNoACL = "sk-soft-mono-noacl"
		keyACL   = "sk-soft-mono-acl"
	)
	fetcher := func(context.Context) (PolicySnapshot, error) {
		mu.Lock()
		isHeld := holdActive
		mu.Unlock()
		rev := int64(1)
		var soft *KeySoftQuotaSpec
		if isHeld {
			soft = &KeySoftQuotaSpec{
				PolicyID:       testPolicyID1,
				PolicyRevision: 1,
				Holds: []SoftQuotaHoldSpec{{
					RuleID:         testRuleID1,
					Metric:         QuotaMetricToken,
					State:          SoftQuotaStateBlocked,
					Reason:         "budget reached",
					CoverageStatus: CoverageStatusComplete,
					Limit:          100,
					Used:           120,
					ResumesAtMs:    t0.Add(30 * time.Second).UnixMilli(),
				}},
			}
		} else {
			rev = 2
		}
		return PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-soft-mono",
			Generation:     "gen-1",
			RestoreEpoch:   1,
			Revision:       rev,
			GeneratedAtMs:  t0.UnixMilli(),
			ExpiresAtMs:    t0.Add(3 * time.Minute).UnixMilli(),
			Keys: []PolicyKeyEntry{
				{KeyID: "k-noacl", KeyDigest: HashAPIKey(keyNoACL), Lifecycle: KeyLifecycleActive, SoftQuota: soft},
				{
					KeyID:     "k-acl",
					KeyDigest: HashAPIKey(keyACL),
					Lifecycle: KeyLifecycleActive,
					ModelAccess: &KeyModelAccessSpec{
						PolicyID:       testPolicyID2,
						PolicyRevision: 1,
						RuleID:         testRuleID2,
						Mode:           ModelAccessModeAllowlist,
						Models:         []string{"gpt-4o"},
					},
					SoftQuota: soft,
				},
			},
		}, nil
	}

	store := NewPolicyStore(
		fetcher,
		WithPolicyClock(getWall),
		WithPolicyMonotonicClock(getMono),
		WithPolicyPollInterval(10*time.Minute),
		WithPolicyExpirySweepInterval(20*time.Millisecond),
		WithPolicyFailClosedOnEmpty(true),
		WithPolicyFailClosedOnUnknown(true),
	)
	defer func() { _ = store.Close() }()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store.Start(ctx)
	waitUntil(t, 3*time.Second, func() bool { return store.Diagnostics().AppliedRevision == 1 }, "initial rev 1")

	// Roll wall clock BACK 45s while monotonic clock advances +10s (20s remaining until ResumesAtMs).
	setClocks(t0.Add(-45*time.Second), t0.Add(10*time.Second))
	for _, tc := range []struct {
		name string
		key  string
	}{
		{"non_model_path", keyNoACL},
		{"model_acl_path", keyACL},
	} {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o"}`))
		req.Header.Set("Authorization", "Bearer "+tc.key)
		dec := store.EvaluateRequest(req)
		if dec.Allowed || dec.StatusCode != http.StatusTooManyRequests || dec.RetryAfterSeconds != 20 {
			t.Fatalf("%s RetryAfterSeconds = %d (dec=%+v), want 20 (uninflated by wall rollback)", tc.name, dec.RetryAfterSeconds, dec)
		}
	}

	// Advance monotonic clock past ResumesAtMs (t0+31s) while wall clock remains rolled back (-45s).
	// Start's sweep loop must see the elapsed soft hold via effectiveExpiryNowMs and auto-refresh rev 2.
	mu.Lock()
	holdActive = false
	wall = t0.Add(-45 * time.Second)
	mono = t0.Add(31 * time.Second)
	mu.Unlock()

	waitUntil(t, 3*time.Second, func() bool { return store.Diagnostics().AppliedRevision == 2 }, "sweep auto-refresh across wall rollback")
}

func TestIPBanTrackerReclaimsExpiredEntriesAtCapacityWithThresholdAboveOne(t *testing.T) {
	t.Parallel()

	tracker := newIPBanTracker()
	t0 := time.Unix(1_700_000_000, 0).UTC()
	tracker.reconcile(&compiledAnomalyIPBan{
		enabled:          true,
		ruleID:           "ipban-reclaim",
		failureThreshold: 2,
		window:           10 * time.Second,
		banDuration:      5 * time.Second,
		maxTrackedIPs:    2,
	}, 1, 1, t0)

	// Fill both slots with temporary bans.
	for _, ip := range []string{"198.51.100.1", "198.51.100.2"} {
		if banned, _, _ := tracker.recordFailure(ip, 1, t0); banned {
			t.Fatalf("%s first failure unexpectedly banned", ip)
		}
		if banned, _, _ := tracker.recordFailure(ip, 1, t0.Add(time.Second)); !banned {
			t.Fatalf("%s second failure should ban", ip)
		}
	}

	// Advance past banDuration without calling sweepExpired; a new failing IP
	// must opportunistically reclaim expired bans and trigger its own ban at threshold 2.
	tAfter := t0.Add(10 * time.Second)
	if banned, _, _ := tracker.recordFailure("198.51.100.3", 1, tAfter); banned {
		t.Fatal("first failure for 198.51.100.3 should not immediately ban")
	}
	if banned, _, ruleID := tracker.recordFailure("198.51.100.3", 1, tAfter.Add(time.Second)); !banned || ruleID != "ipban-reclaim" {
		t.Fatalf("second failure for 198.51.100.3 = (banned=%v, ruleID=%q), want (true, ipban-reclaim)", banned, ruleID)
	}
}

func TestUncanonicalizableModelFailsClosedUnderNewlyAttachedModelSoftHold(t *testing.T) {
	t.Parallel()

	t0 := time.Unix(1_700_000_000, 0).UTC()
	secret := "sk-uncanon-model-soft-hold"
	store := NewPolicyStore(
		nil,
		WithPolicyClock(func() time.Time { return t0 }),
		WithPolicyFailClosedOnEmpty(true),
		WithPolicyFailClosedOnUnknown(true),
	)
	defer func() { _ = store.Close() }()

	// Rev 1: denylist ModelAccess (no soft holds). "vendor/auto" passes denylist on
	// general endpoint but fails canonicalizeRequestModelWithOptions(..., normalizeAll=true).
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-uncanon",
		Generation:     "gen-uncanon",
		RestoreEpoch:   1,
		Revision:       1,
		GeneratedAtMs:  t0.UnixMilli(),
		ExpiresAtMs:    t0.Add(2 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{{
			KeyID:     "k-uncanon",
			KeyDigest: HashAPIKey(secret),
			Lifecycle: KeyLifecycleActive,
			ModelAccess: &KeyModelAccessSpec{
				PolicyID:       testPolicyID1,
				PolicyRevision: 1,
				RuleID:         testRuleID1,
				Mode:           ModelAccessModeDenylist,
				Models:         []string{"blocked-model"},
			},
		}},
	}); err != nil {
		t.Fatalf("Apply rev 1: %v", err)
	}

	if !store.IsTrackedHTTPRequestActive("203.0.113.10", ProtocolOpenAIChat, "/v1/chat/completions", "vendor/auto", false, HashAPIKey(secret), true) {
		t.Fatal("expected stream with vendor/auto active before model soft hold attaches")
	}

	// Rev 2: attach model-scoped soft hold on gpt-4o -> uncanonicalizable "vendor/auto"
	// must fail closed and be canceled.
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-uncanon",
		Generation:     "gen-uncanon",
		RestoreEpoch:   1,
		Revision:       2,
		GeneratedAtMs:  t0.UnixMilli(),
		ExpiresAtMs:    t0.Add(2 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{{
			KeyID:     "k-uncanon",
			KeyDigest: HashAPIKey(secret),
			Lifecycle: KeyLifecycleActive,
			ModelAccess: &KeyModelAccessSpec{
				PolicyID:       testPolicyID1,
				PolicyRevision: 2,
				RuleID:         testRuleID1,
				Mode:           ModelAccessModeDenylist,
				Models:         []string{"blocked-model"},
			},
			SoftQuota: &KeySoftQuotaSpec{
				PolicyID:       testPolicyID1,
				PolicyRevision: 2,
				Holds: []SoftQuotaHoldSpec{{
					RuleID:         testRuleID2,
					Metric:         QuotaMetricToken,
					ModelSelector:  "gpt-4o",
					State:          SoftQuotaStateBlocked,
					CoverageStatus: CoverageStatusComplete,
					Limit:          100,
					Used:           100,
					ResumesAtMs:    t0.Add(time.Minute).UnixMilli(),
					Reason:         "soft_quota_exceeded",
				}},
			},
		}},
	}); err != nil {
		t.Fatalf("Apply rev 2: %v", err)
	}

	if store.IsTrackedHTTPRequestActive("203.0.113.10", ProtocolOpenAIChat, "/v1/chat/completions", "vendor/auto", false, HashAPIKey(secret), true) {
		t.Fatal("expected uncanonicalizable vendor/auto to fail closed under active model-scoped soft hold")
	}
}
