package ingress

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestSecBatch1CredentialSmugglingAndOutboundCanonicalization(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_760_000_000_000)
	activeKey := "sk-active-allowed-key"
	pausedKey := "sk-paused-denied-key"

	var upstreamHits atomic.Int64
	var lastAuth atomic.Value
	var lastXAPIKey atomic.Value
	var lastXGoogKey atomic.Value
	var lastRawQuery atomic.Value

	upstreamFn := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		lastAuth.Store(r.Header.Get("Authorization"))
		lastXAPIKey.Store(r.Header.Get("X-Api-Key"))
		lastXGoogKey.Store(r.Header.Get("X-Goog-Api-Key"))
		lastRawQuery.Store(r.URL.RawQuery)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	})

	store := NewPolicyStore(nil, WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-sec-b1-cred",
		Revision:       1,
		RestoreEpoch:   1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{
			{KeyID: "key-active", KeyDigest: HashAPIKey(activeKey), Lifecycle: KeyLifecycleActive},
			{KeyID: "key-paused", KeyDigest: HashAPIKey(pausedKey), Lifecycle: KeyLifecyclePaused},
		},
	}); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	h, _ := newTestGatewayHandler(t, upstreamFn, store)

	// 1. All credential-smuggling / parser-differential payloads MUST fail closed with 0 upstream hits.
	smugglingCases := []struct {
		name       string
		makeReq    func() *http.Request
		wantStatus int
		wantCode   string
	}{
		{
			name: "raw_authorization_paused_plus_x_api_key_active",
			makeReq: func() *http.Request {
				req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5"}`))
				req.Header.Set("Authorization", pausedKey) // no "Bearer " prefix -> CPA priority #1
				req.Header.Set("X-Api-Key", activeKey)
				return req
			},
			wantStatus: http.StatusUnauthorized,
			wantCode:   "client_key_ambiguous",
		},
		{
			name: "raw_authorization_paused_alone_evaluates_paused_key",
			makeReq: func() *http.Request {
				req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5"}`))
				req.Header.Set("Authorization", pausedKey)
				return req
			},
			wantStatus: http.StatusForbidden,
			wantCode:   "client_key_paused",
		},
		{
			name: "x_api_key_active_plus_query_auth_token_paused",
			makeReq: func() *http.Request {
				req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions?auth_token="+pausedKey, strings.NewReader(`{"model":"gpt-5"}`))
				req.Header.Set("X-Api-Key", activeKey)
				return req
			},
			wantStatus: http.StatusUnauthorized,
			wantCode:   "client_key_ambiguous",
		},
		{
			name: "empty_first_x_api_key_plus_second_active_and_auth_token_paused",
			makeReq: func() *http.Request {
				req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions?auth_token="+pausedKey, strings.NewReader(`{"model":"gpt-5"}`))
				req.Header.Add("X-Api-Key", "")
				req.Header.Add("X-Api-Key", activeKey)
				return req
			},
			wantStatus: http.StatusUnauthorized,
			wantCode:   "client_key_ambiguous",
		},
		{
			name: "empty_first_x_api_key_plus_second_active_alone_is_ambiguous",
			makeReq: func() *http.Request {
				req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5"}`))
				req.Header.Add("X-Api-Key", "")
				req.Header.Add("X-Api-Key", activeKey)
				return req
			},
			wantStatus: http.StatusUnauthorized,
			wantCode:   "client_key_ambiguous",
		},
		{
			name: "empty_bearer_authorization_plus_x_api_key_active",
			makeReq: func() *http.Request {
				req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5"}`))
				req.Header.Set("Authorization", "Bearer ")
				req.Header.Set("X-Api-Key", activeKey)
				return req
			},
			wantStatus: http.StatusUnauthorized,
			wantCode:   "client_key_ambiguous",
		},
		{
			name: "padded_query_key_plus_auth_token_paused",
			makeReq: func() *http.Request {
				req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions?key=%20"+activeKey+"%20&auth_token="+pausedKey, strings.NewReader(`{"model":"gpt-5"}`))
				return req
			},
			wantStatus: http.StatusUnauthorized,
			wantCode:   "client_key_ambiguous",
		},
		{
			name: "semicolon_query_smuggling_with_auth_token",
			makeReq: func() *http.Request {
				req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions?foo=1;auth_token="+pausedKey+"&key="+activeKey, strings.NewReader(`{"model":"gpt-5"}`))
				return req
			},
			wantStatus: http.StatusUnauthorized,
			wantCode:   "client_key_ambiguous",
		},
		{
			name: "query_auth_token_paused_alone_evaluates_paused_key",
			makeReq: func() *http.Request {
				return httptest.NewRequest(http.MethodPost, "/v1/chat/completions?auth_token="+pausedKey, strings.NewReader(`{"model":"gpt-5"}`))
			},
			wantStatus: http.StatusForbidden,
			wantCode:   "client_key_paused",
		},
	}

	for _, tc := range smugglingCases {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, tc.makeReq())
		if rec.Code != tc.wantStatus {
			t.Fatalf("%s: status = %d, want %d (body=%s)", tc.name, rec.Code, tc.wantStatus, rec.Body.String())
		}
		eb := decodeStage3PolicyError(t, rec.Body)
		if eb.Error.Code != tc.wantCode {
			t.Fatalf("%s: code = %q, want %q", tc.name, eb.Error.Code, tc.wantCode)
		}
	}
	if upstreamHits.Load() != 0 {
		t.Fatalf("smuggling cases reached upstream: hits=%d, want 0", upstreamHits.Load())
	}

	// 2. Valid single-key requests across all 5 carriers succeed and are canonicalized outbound
	// to Authorization: Bearer <validatedKey> with X-Api-Key, X-Goog-Api-Key, ?key, ?auth_token stripped.
	validCases := []struct {
		name      string
		makeReq   func() *http.Request
		wantQuery string
	}{
		{
			name: "raw_authorization_active",
			makeReq: func() *http.Request {
				req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5"}`))
				req.Header.Set("Authorization", activeKey)
				return req
			},
			wantQuery: "",
		},
		{
			name: "query_auth_token_active_preserves_alt_sse",
			makeReq: func() *http.Request {
				return httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-pro:streamGenerateContent?alt=sse&auth_token="+activeKey, strings.NewReader(`{}`))
			},
			wantQuery: "alt=sse",
		},
		{
			name: "matching_all_carriers_canonicalized_outbound",
			makeReq: func() *http.Request {
				req := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-pro:streamGenerateContent?alt=sse&key="+activeKey+"&auth_token="+activeKey, strings.NewReader(`{}`))
				req.Header.Set("Authorization", "Bearer "+activeKey)
				req.Header.Set("X-Api-Key", activeKey)
				req.Header.Set("X-Goog-Api-Key", activeKey)
				return req
			},
			wantQuery: "alt=sse",
		},
	}
	for _, tc := range validCases {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, tc.makeReq())
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status = %d, want 200 (body=%s)", tc.name, rec.Code, rec.Body.String())
		}
		if got, _ := lastAuth.Load().(string); got != "Bearer "+activeKey {
			t.Fatalf("%s: upstream Authorization = %q, want %q", tc.name, got, "Bearer "+activeKey)
		}
		if got, _ := lastXAPIKey.Load().(string); got != "" {
			t.Fatalf("%s: upstream X-Api-Key = %q, want stripped", tc.name, got)
		}
		if got, _ := lastXGoogKey.Load().(string); got != "" {
			t.Fatalf("%s: upstream X-Goog-Api-Key = %q, want stripped", tc.name, got)
		}
		if got, _ := lastRawQuery.Load().(string); got != tc.wantQuery {
			t.Fatalf("%s: upstream RawQuery = %q, want %q", tc.name, got, tc.wantQuery)
		}
	}
}

func TestSecBatch1UnclassifiedPaidRoutesAndSpoofedUpgradeACL(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_760_000_000_000)
	keyDenyGemini := "sk-deny-gemini-b1"
	keyDenySpecial := "sk-deny-special-b1"
	keyDenyChat := "sk-deny-chat-b1"
	keyAllowWSOnly := "sk-allow-ws-only-b1"

	var upstreamHits atomic.Int64
	upstreamFn := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	})

	store := NewPolicyStore(nil, WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-sec-b1-routes",
		Revision:       1,
		RestoreEpoch:   1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{
			{
				KeyID:     "key-deny-gemini",
				KeyDigest: HashAPIKey(keyDenyGemini),
				Lifecycle: KeyLifecycleActive,
				EndpointAccess: &KeyEndpointAccessSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: 1,
					RuleID:         testRuleID1,
					Mode:           EndpointAccessModeDenylist,
					Protocols:      []string{ProtocolGeminiGenerate},
				},
			},
			{
				KeyID:     "key-deny-special",
				KeyDigest: HashAPIKey(keyDenySpecial),
				Lifecycle: KeyLifecycleActive,
				EndpointAccess: &KeyEndpointAccessSpec{
					PolicyID:                   testPolicyID1,
					PolicyRevision:             1,
					RuleID:                     testRuleID2,
					Mode:                       EndpointAccessModeDenylist,
					DenyUngovernedSpecialPaths: true,
				},
			},
			{
				KeyID:     "key-deny-chat",
				KeyDigest: HashAPIKey(keyDenyChat),
				Lifecycle: KeyLifecycleActive,
				EndpointAccess: &KeyEndpointAccessSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: 1,
					RuleID:         testRuleID3,
					Mode:           EndpointAccessModeDenylist,
					Protocols:      []string{ProtocolOpenAIChat, ProtocolAnthropicMessages, ProtocolOpenAIResponses, ProtocolGeminiGenerate},
				},
			},
			{
				KeyID:     "key-allow-ws-only",
				KeyDigest: HashAPIKey(keyAllowWSOnly),
				Lifecycle: KeyLifecycleActive,
				EndpointAccess: &KeyEndpointAccessSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: 1,
					RuleID:         testRuleID4,
					Mode:           EndpointAccessModeAllowlist,
					Protocols:      []string{ProtocolWebSocket, ProtocolOpenAIResponsesWS},
				},
			},
		},
	}); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	h, _ := newTestGatewayHandler(t, upstreamFn, store)

	// P0-2: /v1beta/interactions denied by gemini_generate denylist AND by denyUngovernedSpecialPaths.
	for _, tc := range []struct {
		name   string
		key    string
		method string
		path   string
	}{
		{"interactions_denied_by_gemini_denylist", keyDenyGemini, http.MethodPost, "/v1beta/interactions"},
		{"interactions_denied_by_special_flag", keyDenySpecial, http.MethodPost, "/v1beta/interactions"},
		{"videos_root_denied", keyDenySpecial, http.MethodPost, "/v1/videos"},
		{"videos_generations_denied", keyDenySpecial, http.MethodPost, "/v1/videos/generations"},
		{"videos_edits_denied", keyDenySpecial, http.MethodPost, "/v1/videos/edits"},
		{"openai_videos_denied", keyDenySpecial, http.MethodPost, "/openai/v1/videos"},
		{"openai_videos_id_denied", keyDenySpecial, http.MethodGet, "/openai/v1/videos/vid_123"},
		{"files_upload_denied", keyDenySpecial, http.MethodPost, "/v1/files"},
		{"files_delete_denied", keyDenySpecial, http.MethodDelete, "/v1/files/file_123"},
		{"unknown_future_paid_route_denied_fail_closed", keyDenySpecial, http.MethodPost, "/v1/future-paid-endpoint"},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(`{"model":"gemini-2.5-pro"}`))
		req.Header.Set("Authorization", "Bearer "+tc.key)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s: status = %d, want 403 (body=%s)", tc.name, rec.Code, rec.Body.String())
		}
	}

	// P1-1: Spoofed "Connection: upgrade" (with or without Upgrade: websocket) on POST inference
	// MUST classify as HTTP protocol (never WebSocket) and fail closed.
	for _, tc := range []struct {
		name    string
		key     string
		path    string
		headers map[string]string
	}{
		{"post_chat_spoofed_conn_upgrade_denylist", keyDenyChat, "/v1/chat/completions", map[string]string{"Connection": "upgrade"}},
		{"post_chat_spoofed_ws_headers_denylist", keyDenyChat, "/v1/chat/completions", map[string]string{"Connection": "Upgrade", "Upgrade": "websocket"}},
		{"post_messages_spoofed_conn_upgrade_denylist", keyDenyChat, "/v1/messages", map[string]string{"Connection": "keep-alive, upgrade"}},
		{"post_responses_spoofed_conn_upgrade_denylist", keyDenyChat, "/v1/responses", map[string]string{"Connection": "upgrade"}},
		{"post_gemini_spoofed_conn_upgrade_denylist", keyDenyChat, "/v1beta/models/gemini-2.5-pro:generateContent", map[string]string{"Connection": "upgrade"}},
		{"post_chat_spoofed_conn_upgrade_ws_allowlist", keyAllowWSOnly, "/v1/chat/completions", map[string]string{"Connection": "upgrade"}},
		{"post_responses_spoofed_ws_headers_ws_allowlist", keyAllowWSOnly, "/v1/responses", map[string]string{"Connection": "Upgrade", "Upgrade": "websocket"}},
	} {
		req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(`{"model":"gpt-5"}`))
		req.Header.Set("Authorization", "Bearer "+tc.key)
		for k, v := range tc.headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s: status = %d, want 403 (body=%s)", tc.name, rec.Code, rec.Body.String())
		}
	}

	if upstreamHits.Load() != 0 {
		t.Fatalf("denied routes reached upstream: hits=%d, want 0", upstreamHits.Load())
	}

	// Genuine GET WebSocket handshake on /v1/responses still classifies as openai_responses_ws.
	wsReq := httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
	wsReq.Header.Set("Connection", "Upgrade")
	wsReq.Header.Set("Upgrade", "websocket")
	if got := ClassifyRequestProtocol(wsReq); got != ProtocolOpenAIResponsesWS {
		t.Fatalf("genuine GET WS /v1/responses protocol = %q, want %q", got, ProtocolOpenAIResponsesWS)
	}
}

func TestSecBatch1ModelAccessDenylistAliasCanonicalization(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_760_000_000_000)
	denyAliasKey := "sk-deny-aliases-b1"
	var upstreamHits atomic.Int64
	upstreamFn := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	})

	store := NewPolicyStore(nil, WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-sec-b1-model-alias",
		Revision:       1,
		RestoreEpoch:   1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{{
			KeyID:     "key-deny-aliases",
			KeyDigest: HashAPIKey(denyAliasKey),
			Lifecycle: KeyLifecycleActive,
			ModelAccess: &KeyModelAccessSpec{
				PolicyID:             testPolicyID1,
				PolicyRevision:       1,
				RuleID:               testRuleID1,
				Mode:                 ModelAccessModeDenylist,
				Models:               []string{"tts-1", "models/gemini-2.5-pro", "xai/grok-imagine-image", "gpt-5(high)"},
				DenyReservedPrefixes: true,
			},
		}},
	}); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	h, _ := newTestGatewayHandler(t, upstreamFn, store)

	// P0-3: Every equivalent CPA alias of the denylisted models MUST be rejected with 403 model_not_allowed.
	for _, tc := range []struct {
		name string
		path string
		body string
	}{
		{"speech_grok_tts_evasion", "/v1/audio/speech", `{"model":"grok-tts"}`},
		{"speech_tts_1_hd_evasion", "/v1/audio/speech", `{"model":"tts-1-hd"}`},
		{"speech_gpt_4o_mini_tts_evasion", "/v1/tts", `{"model":"gpt-4o-mini-tts"}`},
		{"speech_xai_grok_tts_evasion", "/v1/audio/speech", `{"model":"xai/grok-tts"}`},
		{"gemini_bare_evasion", "/v1beta/models/gemini-2.5-pro:generateContent", `{"contents":[]}`},
		{"gemini_chat_evasion", "/v1/chat/completions", `{"model":"gemini-2.5-pro"}`},
		{"image_bare_evasion", "/v1/images/generations", `{"model":"grok-imagine-image"}`},
		{"image_prefixed_evasion", "/v1/images/generations", `{"model":"vip/grok-imagine-image"}`},
		{"thinking_bare_gpt5_evasion", "/v1/chat/completions", `{"model":"gpt-5"}`},
		{"thinking_low_gpt5_evasion", "/v1/chat/completions", `{"model":"gpt-5(low)"}`},
	} {
		req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Authorization", "Bearer "+denyAliasKey)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s: status = %d, want 403 (body=%s)", tc.name, rec.Code, rec.Body.String())
		}
		eb := decodeStage3PolicyError(t, rec.Body)
		if eb.Error.Code != "model_not_allowed" {
			t.Fatalf("%s: code = %q, want model_not_allowed", tc.name, eb.Error.Code)
		}
	}
	if upstreamHits.Load() != 0 {
		t.Fatalf("denylisted alias evasions reached upstream: hits=%d, want 0", upstreamHits.Load())
	}

	// Unrelated model still passes.
	okReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"claude-4-sonnet"}`))
	okReq.Header.Set("Authorization", "Bearer "+denyAliasKey)
	okRec := httptest.NewRecorder()
	h.ServeHTTP(okRec, okReq)
	if okRec.Code != http.StatusOK {
		t.Fatalf("unrelated model status = %d, want 200 (%s)", okRec.Code, okRec.Body.String())
	}
}

func TestSecBatch1SpecialUngovernedEnforcesIPBanAndSchedules(t *testing.T) {
	t.Parallel()

	// Tuesday 10:00 UTC -> outside Monday-only schedule window.
	now := time.Date(2026, 6, 9, 10, 0, 0, 0, time.UTC)
	validKey := "sk-special-sched-b1"
	ip := "198.51.100.77"

	store := NewPolicyStore(nil, WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-sec-b1-special",
		Revision:       1,
		RestoreEpoch:   1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		GlobalAccess: &GlobalAccessLimits{
			AnomalyIPBan: &AnomalyIPBanSpec{
				RuleID:             testRuleID1,
				Enabled:            true,
				FailureThreshold:   2,
				WindowSeconds:      60,
				BanDurationSeconds: 300,
			},
			ScheduleAccess: &ScheduleAccessSpec{
				RuleID:   testRuleID2,
				Mode:     ScheduleAccessModeAllowlist,
				Timezone: "UTC",
				Windows:  []ScheduleWindowSpec{{Days: []int{1}, StartMinute: 0, EndMinute: 60}},
			},
		},
		Keys: []PolicyKeyEntry{{
			KeyID:     "key-special",
			KeyDigest: HashAPIKey(validKey),
			Lifecycle: KeyLifecycleActive,
		}},
	}); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	// 1. Special ungoverned routes cannot bypass Global Schedule ACL.
	for _, p := range []string{"/v1/decisions", "/v1/alpha/search", "/v1/realtime", "/v1/live/session"} {
		req := httptest.NewRequest(http.MethodPost, p, nil)
		req.RemoteAddr = ip + ":44321"
		req.Header.Set("Authorization", "Bearer "+validKey)
		if dec := store.EvaluateRequest(req); dec.Allowed || dec.ErrorCode != "global_schedule_denied" {
			t.Fatalf("%s: decision = %+v, want global_schedule_denied", p, dec)
		}
	}

	// 2. Existing tracked /v1/realtime WS connection MUST be invalidated when outside schedule.
	if store.IsTrackedWSConnActive(ip, ProtocolCPASpecialUngoverned, "/v1/realtime", true, HashAPIKey(validKey), true) {
		t.Fatalf("tracked /v1/realtime WS must be disconnected when schedule denies")
	}

	// 3. Remove schedule to verify auth failures on /v1/decisions accumulate toward SE-04 Temp IP Ban
	// and subsequently block valid keys on /v1/decisions AND /v1/chat/completions.
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-sec-b1-special",
		Revision:       2,
		RestoreEpoch:   1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		GlobalAccess: &GlobalAccessLimits{
			AnomalyIPBan: &AnomalyIPBanSpec{
				RuleID:             testRuleID1,
				Enabled:            true,
				FailureThreshold:   2,
				WindowSeconds:      60,
				BanDurationSeconds: 300,
			},
		},
		Keys: []PolicyKeyEntry{{
			KeyID:     "key-special",
			KeyDigest: HashAPIKey(validKey),
			Lifecycle: KeyLifecycleActive,
		}},
	}); err != nil {
		t.Fatalf("Apply rev 2 failed: %v", err)
	}

	bad1 := httptest.NewRequest(http.MethodPost, "/v1/decisions", nil)
	bad1.RemoteAddr = ip + ":44321"
	bad1.Header.Set("Authorization", "Bearer sk-wrong-1")
	if dec := store.EvaluateRequest(bad1); dec.Allowed || dec.ErrorCode != "client_key_unknown" {
		t.Fatalf("first bad /v1/decisions = %+v, want client_key_unknown", dec)
	}

	bad2 := httptest.NewRequest(http.MethodPost, "/v1/decisions", nil)
	bad2.RemoteAddr = ip + ":44322"
	bad2.Header.Set("Authorization", "Bearer sk-wrong-2")
	if dec := store.EvaluateRequest(bad2); dec.Allowed || dec.ErrorCode != "ip_temporarily_banned" {
		t.Fatalf("second bad /v1/decisions = %+v, want ip_temporarily_banned", dec)
	}

	// Valid key from banned IP MUST be blocked on /v1/decisions too.
	goodReq := httptest.NewRequest(http.MethodPost, "/v1/decisions", nil)
	goodReq.RemoteAddr = ip + ":44323"
	goodReq.Header.Set("Authorization", "Bearer "+validKey)
	if dec := store.EvaluateRequest(goodReq); dec.Allowed || dec.ErrorCode != "ip_temporarily_banned" {
		t.Fatalf("valid key from banned IP on /v1/decisions = %+v, want ip_temporarily_banned", dec)
	}
}

func TestSecBatch1PreReadCapBudgetCompressedBodyAndCustomReservedPrefix(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_760_000_000_000)
	keyCap := "sk-preread-cap-b1"
	keyBudget := "sk-preread-budget-b1"
	keySoftBlocked := "sk-soft-blocked-b1"
	keyBodyOnly := "sk-body-limit-only-b1"
	keyCustomReserved := "sk-custom-reserved-b1"

	var upstreamHits atomic.Int64
	holdCh := make(chan struct{})
	inUpstream := make(chan struct{})
	var notifyOnce sync.Once
	upstreamFn := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		if r.Header.Get("X-Hold-Budget") == "1" {
			notifyOnce.Do(func() { close(inUpstream) })
			<-holdCh
		}
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	})

	store := NewPolicyStore(
		nil,
		WithPolicyClock(func() time.Time { return now }),
		WithPolicyFailClosedOnUnknown(true),
		WithPreReadMemoryBudget(64*1024, 32*1024),
		WithReservedModelPrefixes([]string{"internal/"}),
	)
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-sec-b1-mem",
		Revision:       1,
		RestoreEpoch:   1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{
			{
				KeyID:     "key-cap",
				KeyDigest: HashAPIKey(keyCap),
				Lifecycle: KeyLifecycleActive,
				Traffic: &KeyTrafficLimits{
					PolicyID:            testPolicyID1,
					PolicyRevision:      1,
					MaxRequestBodyBytes: 64 << 20, // 64 MiB > 32 MiB pre-read hard cap
					BodySizeRuleID:      testRuleID1,
				},
				ModelAccess: &KeyModelAccessSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: 1,
					RuleID:         testRuleID2,
					Mode:           ModelAccessModeAllowlist,
					Models:         []string{"gpt-5"},
				},
			},
			{
				KeyID:     "key-budget",
				KeyDigest: HashAPIKey(keyBudget),
				Lifecycle: KeyLifecycleActive,
				ModelAccess: &KeyModelAccessSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: 1,
					RuleID:         testRuleID3,
					Mode:           ModelAccessModeAllowlist,
					Models:         []string{"gpt-5"},
				},
			},
			{
				KeyID:     "key-soft-blocked",
				KeyDigest: HashAPIKey(keySoftBlocked),
				Lifecycle: KeyLifecycleActive,
				Traffic: &KeyTrafficLimits{
					PolicyID:       testPolicyID1,
					PolicyRevision: 1,
					ModelLimits: []ModelTrafficSpec{{
						Model:  "gpt-5",
						RPM:    10,
						Burst:  10,
						RuleID: testRuleID4,
					}},
				},
				SoftQuota: &KeySoftQuotaSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: 1,
					Holds: []SoftQuotaHoldSpec{{
						RuleID:         testRuleID1,
						Metric:         "token",
						State:          SoftQuotaStateBlocked,
						CoverageStatus: "complete",
						Limit:          100,
						Used:           100,
						WindowStartMs:  now.Add(-time.Minute).UnixMilli(),
						WindowEndMs:    now.Add(time.Minute).UnixMilli(),
						ResumesAtMs:    now.Add(time.Minute).UnixMilli(),
					}},
				},
			},
			{
				KeyID:     "key-body-only",
				KeyDigest: HashAPIKey(keyBodyOnly),
				Lifecycle: KeyLifecycleActive,
				Traffic: &KeyTrafficLimits{
					PolicyID:            testPolicyID1,
					PolicyRevision:      1,
					MaxRequestBodyBytes: 4096,
					BodySizeRuleID:      testRuleID2,
				},
			},
			{
				KeyID:     "key-custom-reserved",
				KeyDigest: HashAPIKey(keyCustomReserved),
				Lifecycle: KeyLifecycleActive,
				Traffic: &KeyTrafficLimits{
					PolicyID:       testPolicyID1,
					PolicyRevision: 1,
					ModelLimits: []ModelTrafficSpec{{
						Model:  "gpt-5",
						RPM:    10,
						Burst:  10,
						RuleID: testRuleID3,
					}},
				},
			},
		},
	}); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	h, _ := newTestGatewayHandler(t, upstreamFn, store)

	// 1. P1-3a: Even when MaxRequestBodyBytes=64 MiB, pre-read rejects ContentLength=33 MiB (> 32 MiB cap) immediately.
	reqOverCap := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader("short"))
	reqOverCap.ContentLength = (33 << 20)
	reqOverCap.Header.Set("Authorization", "Bearer "+keyCap)
	recOverCap := httptest.NewRecorder()
	h.ServeHTTP(recOverCap, reqOverCap)
	if recOverCap.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("33 MiB under 64 MiB bodyLimit status = %d, want 413 (body=%s)", recOverCap.Code, recOverCap.Body.String())
	}

	// 2. P1-3b: Per-key pre-read memory budget (32 KiB) blocks concurrent second 24 KiB request while first is in-flight,
	// then releases cleanly when first finishes.
	payload24K := `{"model":"gpt-5","pad":"` + strings.Repeat("x", 24*1024) + `"}`
	firstDone := make(chan int, 1)
	go func() {
		r1 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader([]byte(payload24K)))
		r1.Header.Set("Authorization", "Bearer "+keyBudget)
		r1.Header.Set("X-Hold-Budget", "1")
		w1 := httptest.NewRecorder()
		h.ServeHTTP(w1, r1)
		firstDone <- w1.Code
	}()
	<-inUpstream

	// Chunked second 24 KiB request exceeds 32 KiB per-key budget -> 429 pre_read_memory_budget_exceeded.
	r2 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", io.NopCloser(strings.NewReader(payload24K)))
	r2.ContentLength = -1
	r2.Header.Set("Authorization", "Bearer "+keyBudget)
	w2 := httptest.NewRecorder()
	h.ServeHTTP(w2, r2)
	if w2.Code != http.StatusTooManyRequests {
		close(holdCh)
		<-firstDone
		t.Fatalf("second concurrent pre-read status = %d, want 429 (body=%s)", w2.Code, w2.Body.String())
	}
	if eb := decodeStage3PolicyError(t, w2.Body); eb.Error.Code != "pre_read_memory_budget_exceeded" {
		close(holdCh)
		<-firstDone
		t.Fatalf("second concurrent pre-read code = %q, want pre_read_memory_budget_exceeded", eb.Error.Code)
	}

	close(holdCh)
	if code := <-firstDone; code != http.StatusOK {
		t.Fatalf("first in-flight pre-read status = %d, want 200", code)
	}

	// After release, budget is back to 0 so another 24 KiB request succeeds.
	r3 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(payload24K))
	r3.Header.Set("Authorization", "Bearer "+keyBudget)
	w3 := httptest.NewRecorder()
	h.ServeHTTP(w3, r3)
	if w3.Code != http.StatusOK {
		t.Fatalf("post-release pre-read status = %d, want 200 (%s)", w3.Code, w3.Body.String())
	}

	// 3. P1-3c: Key with active key-wide soft hold and no ModelAccess is rejected BEFORE reading r.Body.
	var bodyReads atomic.Int64
	countingBody := &countingReadCloser{r: strings.NewReader(`{"model":"gpt-5"}`), reads: &bodyReads}
	rSoft := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", countingBody)
	rSoft.Header.Set("Authorization", "Bearer "+keySoftBlocked)
	wSoft := httptest.NewRecorder()
	h.ServeHTTP(wSoft, rSoft)
	if wSoft.Code != http.StatusTooManyRequests {
		t.Fatalf("soft-blocked key status = %d, want 429", wSoft.Code)
	}
	if bodyReads.Load() != 0 {
		t.Fatalf("soft-blocked key read %d chunks from body, want 0", bodyReads.Load())
	}

	// 4. P2-1: Compressed body under bodyLimit without ModelAccess MUST return 415 request_content_encoding_unsupported.
	for _, tc := range []struct {
		name string
		hdrs map[string]string
	}{
		{"gzip", map[string]string{"Content-Encoding": "gzip"}},
		{"zstd", map[string]string{"Content-Encoding": "zstd"}},
		{"connection_nominated", map[string]string{"Connection": "Content-Encoding"}},
	} {
		rComp := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5"}`))
		rComp.Header.Set("Authorization", "Bearer "+keyBodyOnly)
		for k, v := range tc.hdrs {
			rComp.Header.Set(k, v)
		}
		wComp := httptest.NewRecorder()
		h.ServeHTTP(wComp, rComp)
		if wComp.Code != http.StatusUnsupportedMediaType {
			t.Fatalf("compressed (%s) status = %d, want 415 (%s)", tc.name, wComp.Code, wComp.Body.String())
		}
		if eb := decodeStage3PolicyError(t, wComp.Body); eb.Error.Code != "request_content_encoding_unsupported" {
			t.Fatalf("compressed (%s) code = %q, want request_content_encoding_unsupported", tc.name, eb.Error.Code)
		}
	}
	// Identity encoding remains allowed.
	rIdent := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5"}`))
	rIdent.Header.Set("Authorization", "Bearer "+keyBodyOnly)
	rIdent.Header.Set("Content-Encoding", "identity")
	wIdent := httptest.NewRecorder()
	h.ServeHTTP(wIdent, rIdent)
	if wIdent.Code != http.StatusOK {
		t.Fatalf("identity encoding status = %d, want 200 (%s)", wIdent.Code, wIdent.Body.String())
	}

	// 5. P2-2: Custom CPAMP_RESERVED_MODEL_PREFIXES enforced even when ModelAccess is nil.
	rRes := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"internal/gpt-5"}`))
	rRes.Header.Set("Authorization", "Bearer "+keyCustomReserved)
	wRes := httptest.NewRecorder()
	h.ServeHTTP(wRes, rRes)
	if wRes.Code != http.StatusForbidden {
		t.Fatalf("custom reserved prefix status = %d, want 403 (%s)", wRes.Code, wRes.Body.String())
	}
	if eb := decodeStage3PolicyError(t, wRes.Body); eb.Error.Code != "model_prefix_reserved" {
		t.Fatalf("custom reserved prefix code = %q, want model_prefix_reserved", eb.Error.Code)
	}

	// Ensure context is referenced cleanly for future cancellation cases.
	_ = context.Background()
}

type countingReadCloser struct {
	r     io.Reader
	reads *atomic.Int64
}

func (c *countingReadCloser) Read(p []byte) (int, error) {
	c.reads.Add(1)
	return c.r.Read(p)
}

func (c *countingReadCloser) Close() error { return nil }

func TestSecBatch1GETModelRoutesSpoofedWSUpgradeAndSlowlorisBudget(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_760_000_000_000)
	keyDenyModels := "sk-deny-models-get-b1"
	keyAllowWS := "sk-allow-ws-get-b1"
	keyDenySpecial := "sk-deny-special-get-b1"
	keySlowloris := "sk-slowloris-b1"
	keyHardQuota := "sk-hard-quota-chunked-b1"

	var upstreamHits atomic.Int64
	holdTier1 := make(chan struct{})
	inTier1Upstream := make(chan struct{})
	var notifyTier1Once sync.Once
	upstreamFn := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		if r.Header.Get("X-Hold-Tier1") == "1" {
			notifyTier1Once.Do(func() { close(inTier1Upstream) })
			<-holdTier1
		}
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	})

	store := NewPolicyStore(
		nil,
		WithPolicyClock(func() time.Time { return now }),
		WithPolicyFailClosedOnUnknown(true),
		WithPreReadMemoryBudget(64*1024, 32*1024),
	)
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-sec-b1-r1fix",
		Revision:       1,
		RestoreEpoch:   1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{
			{
				KeyID:     "key-deny-models",
				KeyDigest: HashAPIKey(keyDenyModels),
				Lifecycle: KeyLifecycleActive,
				EndpointAccess: &KeyEndpointAccessSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: 1,
					RuleID:         testRuleID1,
					Mode:           EndpointAccessModeDenylist,
					Protocols:      []string{ProtocolOpenAIModels, ProtocolGeminiModels},
				},
			},
			{
				KeyID:     "key-allow-ws",
				KeyDigest: HashAPIKey(keyAllowWS),
				Lifecycle: KeyLifecycleActive,
				EndpointAccess: &KeyEndpointAccessSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: 1,
					RuleID:         testRuleID2,
					Mode:           EndpointAccessModeAllowlist,
					Protocols:      []string{ProtocolWebSocket, ProtocolOpenAIResponsesWS},
				},
			},
			{
				KeyID:     "key-deny-special",
				KeyDigest: HashAPIKey(keyDenySpecial),
				Lifecycle: KeyLifecycleActive,
				EndpointAccess: &KeyEndpointAccessSpec{
					PolicyID:                   testPolicyID1,
					PolicyRevision:             1,
					RuleID:                     testRuleID3,
					Mode:                       EndpointAccessModeDenylist,
					DenyUngovernedSpecialPaths: true,
				},
			},
			{
				KeyID:     "key-slowloris",
				KeyDigest: HashAPIKey(keySlowloris),
				Lifecycle: KeyLifecycleActive,
				ModelAccess: &KeyModelAccessSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: 1,
					RuleID:         testRuleID4,
					Mode:           ModelAccessModeAllowlist,
					Models:         []string{"gpt-5"},
				},
			},
			{
				KeyID:     "key-hard-quota",
				KeyDigest: HashAPIKey(keyHardQuota),
				Lifecycle: KeyLifecycleActive,
				Traffic: &KeyTrafficLimits{
					PolicyID:            testPolicyID1,
					PolicyRevision:      1,
					MaxRequestBodyBytes: 64 * 1024,
					BodySizeRuleID:      testRuleID1,
				},
				RequestQuota: &KeyRequestQuotaSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: 1,
					Rules: []KeyRequestQuotaRule{{
						RuleID:      testRuleID2,
						Enforcement: QuotaEnforcementHard,
						Durability:  QuotaDurabilityRuntimeLocal,
						Limit:       10,
						Window: QuotaWindowSpec{
							Kind:       QuotaWindowKindFixed,
							DurationMs: int64(time.Hour / time.Millisecond),
							AnchorMs:   now.Add(-time.Minute).UnixMilli(),
						},
					}},
				},
			},
		},
	}); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	h, _ := newTestGatewayHandler(t, upstreamFn, store)

	// 1. GET /v1/models* and GET /v1beta/models* with Connection: Upgrade + Upgrade: websocket
	// MUST classify as openai_models / gemini_models, NEVER ProtocolWebSocket.
	for _, tc := range []struct {
		name     string
		key      string
		path     string
		wantCode int
	}{
		{"get_v1_models_denylist", keyDenyModels, "/v1/models", http.StatusForbidden},
		{"get_v1_models_detail_denylist", keyDenyModels, "/v1/models/gpt-5", http.StatusForbidden},
		{"get_v1beta_models_denylist", keyDenyModels, "/v1beta/models", http.StatusForbidden},
		{"get_v1beta_models_detail_denylist", keyDenyModels, "/v1beta/models/gemini-2.5-pro", http.StatusForbidden},
		{"get_v1_models_ws_allowlist", keyAllowWS, "/v1/models", http.StatusForbidden},
		{"get_v1beta_models_ws_allowlist", keyAllowWS, "/v1beta/models/gemini-2.5-pro", http.StatusForbidden},
		{"get_unknown_path_ws_deny_special", keyDenySpecial, "/v1/future-get-route", http.StatusForbidden},
	} {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		req.Header.Set("Authorization", "Bearer "+tc.key)
		req.Header.Set("Connection", "Upgrade")
		req.Header.Set("Upgrade", "websocket")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != tc.wantCode {
			t.Fatalf("%s: status = %d, want %d (body=%s)", tc.name, rec.Code, tc.wantCode, rec.Body.String())
		}
	}
	if upstreamHits.Load() != 0 {
		t.Fatalf("spoofed GET WS requests reached upstream: hits=%d, want 0", upstreamHits.Load())
	}

	// 2. Slowloris header-only Content-Length: 16 MiB with 0 body bytes MUST NOT reserve
	// preReadMemoryBudget upfront; wait deterministically until r.Read blocks before sending
	// a concurrent valid request on the same key.
	pr, pw := io.Pipe()
	readStarted := make(chan struct{})
	slowBody := &signalingReadCloser{rc: pr, onFirstRead: func() { close(readStarted) }}
	slowDone := make(chan int, 1)
	go func() {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", slowBody)
		req.ContentLength = 16 << 20
		req.Header.Set("Authorization", "Bearer "+keySlowloris)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		slowDone <- rec.Code
	}()

	<-readStarted
	legitReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5"}`))
	legitReq.Header.Set("Authorization", "Bearer "+keySlowloris)
	legitRec := httptest.NewRecorder()
	h.ServeHTTP(legitRec, legitReq)
	if legitRec.Code != http.StatusOK {
		_ = pw.Close()
		<-slowDone
		t.Fatalf("legit request during header-only slowloris status = %d, want 200 (%s)", legitRec.Code, legitRec.Body.String())
	}
	_ = pw.Close()
	if slowCode := <-slowDone; slowCode != http.StatusBadRequest {
		t.Fatalf("closed empty slowloris status = %d, want 400 (must not have failed upfront with 429)", slowCode)
	}

	// 3. Direct request with ContentLength == 0 but actual body <= limit MUST NOT false-413.
	hintZeroReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", io.NopCloser(strings.NewReader(`{"model":"gpt-5"}`)))
	hintZeroReq.ContentLength = 0
	hintZeroReq.Header.Set("Authorization", "Bearer "+keySlowloris)
	hintZeroRec := httptest.NewRecorder()
	h.ServeHTTP(hintZeroRec, hintZeroReq)
	if hintZeroRec.Code != http.StatusOK {
		t.Fatalf("ContentLength=0 with valid body status = %d, want 200 (%s)", hintZeroRec.Code, hintZeroRec.Body.String())
	}

	// 4. Tier-1 chunked hard-quota pre-read shares preReadMemoryBudget, releases cleanly to 0,
	// and allows subsequent requests after release.
	payload24K := `{"prompt":"` + strings.Repeat("a", 24*1024) + `"}`
	tier1Done := make(chan int, 1)
	go func() {
		r1 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", io.NopCloser(strings.NewReader(payload24K)))
		r1.ContentLength = -1
		r1.Header.Set("Authorization", "Bearer "+keyHardQuota)
		r1.Header.Set("X-Hold-Tier1", "1")
		w1 := httptest.NewRecorder()
		h.ServeHTTP(w1, r1)
		tier1Done <- w1.Code
	}()
	<-inTier1Upstream

	r2 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", io.NopCloser(strings.NewReader(payload24K)))
	r2.ContentLength = -1
	r2.Header.Set("Authorization", "Bearer "+keyHardQuota)
	w2 := httptest.NewRecorder()
	h.ServeHTTP(w2, r2)
	if w2.Code != http.StatusTooManyRequests {
		close(holdTier1)
		<-tier1Done
		t.Fatalf("second chunked Tier-1 pre-read status = %d, want 429 (%s)", w2.Code, w2.Body.String())
	}
	if eb := decodeStage3PolicyError(t, w2.Body); eb.Error.Code != "pre_read_memory_budget_exceeded" {
		close(holdTier1)
		<-tier1Done
		t.Fatalf("second chunked Tier-1 pre-read code = %q, want pre_read_memory_budget_exceeded", eb.Error.Code)
	}
	close(holdTier1)
	if code := <-tier1Done; code != http.StatusOK {
		t.Fatalf("first chunked Tier-1 pre-read status = %d, want 200", code)
	}

	// Budget must return to 0 and re-admit another 24 KiB chunked request.
	store.preReadBudget.mu.Lock()
	usedAfterTier1 := store.preReadBudget.globalUsed
	store.preReadBudget.mu.Unlock()
	if usedAfterTier1 != 0 {
		t.Fatalf("preReadBudget.globalUsed after Tier-1 release = %d, want 0", usedAfterTier1)
	}
	r3 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", io.NopCloser(strings.NewReader(payload24K)))
	r3.ContentLength = -1
	r3.Header.Set("Authorization", "Bearer "+keyHardQuota)
	w3 := httptest.NewRecorder()
	h.ServeHTTP(w3, r3)
	if w3.Code != http.StatusOK {
		t.Fatalf("post-release chunked Tier-1 request status = %d, want 200 (%s)", w3.Code, w3.Body.String())
	}
}

type signalingReadCloser struct {
	rc          io.ReadCloser
	once        sync.Once
	onFirstRead func()
}

func (s *signalingReadCloser) Read(p []byte) (int, error) {
	s.once.Do(func() {
		if s.onFirstRead != nil {
			s.onFirstRead()
		}
	})
	return s.rc.Read(p)
}

func (s *signalingReadCloser) Close() error { return s.rc.Close() }

func TestSecBatch1R2ClosureProxyTier1BudgetReservedDenylistAndCustomPrefix(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_760_000_000_000)
	keyProxyBodyOnly := "sk-proxy-tier1-budget-b1"
	keyDenyReservedAlias := "sk-deny-reserved-alias-b1"
	keyGrokPrefix := "sk-grok-prefix-b1"
	keyGrokPrefixACLOnly := "sk-grok-prefix-acl-only-b1"
	keyHardQuotaWS := "sk-hard-quota-ws-b1"
	holdProxy := make(chan struct{})
	inProxyUpstream := make(chan struct{})
	var notifyProxyOnce sync.Once
	upstreamFn := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Hold-Proxy-Tier1") == "1" {
			notifyProxyOnce.Do(func() { close(inProxyUpstream) })
			<-holdProxy
		}
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	})

	store := NewPolicyStore(
		nil,
		WithPolicyClock(func() time.Time { return now }),
		WithPolicyFailClosedOnUnknown(true),
		WithPreReadMemoryBudget(64*1024, 32*1024),
		WithReservedModelPrefixes([]string{"grok-"}),
	)
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-sec-b1-r2",
		Revision:       1,
		RestoreEpoch:   1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{
			{
				KeyID:     "key-proxy-body-only",
				KeyDigest: HashAPIKey(keyProxyBodyOnly),
				Lifecycle: KeyLifecycleActive,
				Traffic: &KeyTrafficLimits{
					PolicyID:            testPolicyID1,
					PolicyRevision:      1,
					MaxRequestBodyBytes: 64 * 1024,
					BodySizeRuleID:      testRuleID1,
				},
			},
			{
				KeyID:     "key-deny-reserved-alias",
				KeyDigest: HashAPIKey(keyDenyReservedAlias),
				Lifecycle: KeyLifecycleActive,
				ModelAccess: &KeyModelAccessSpec{
					PolicyID:             testPolicyID1,
					PolicyRevision:       1,
					RuleID:               testRuleID2,
					Mode:                 ModelAccessModeDenylist,
					Models:               []string{"cpamp/foo(high)"},
					DenyReservedPrefixes: false,
				},
			},
			{
				KeyID:     "key-grok-prefix",
				KeyDigest: HashAPIKey(keyGrokPrefix),
				Lifecycle: KeyLifecycleActive,
				Traffic: &KeyTrafficLimits{
					PolicyID:       testPolicyID1,
					PolicyRevision: 1,
					ModelLimits: []ModelTrafficSpec{{
						Model:  "gpt-5",
						RPM:    10,
						Burst:  10,
						RuleID: testRuleID3,
					}},
				},
			},
			{
				KeyID:     "key-grok-prefix-acl-only",
				KeyDigest: HashAPIKey(keyGrokPrefixACLOnly),
				Lifecycle: KeyLifecycleActive,
				ModelAccess: &KeyModelAccessSpec{
					PolicyID:             testPolicyID1,
					PolicyRevision:       1,
					RuleID:               testRuleID3,
					Mode:                 ModelAccessModeDenylist,
					Models:               []string{"other-model"},
					DenyReservedPrefixes: true,
				},
			},
			{
				KeyID:     "key-hard-quota-ws",
				KeyDigest: HashAPIKey(keyHardQuotaWS),
				Lifecycle: KeyLifecycleActive,
				RequestQuota: &KeyRequestQuotaSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: 1,
					Rules: []KeyRequestQuotaRule{{
						RuleID:      testRuleID4,
						Enforcement: QuotaEnforcementHard,
						Durability:  QuotaDurabilityRuntimeLocal,
						Limit:       1,
						Window: QuotaWindowSpec{
							Kind:       QuotaWindowKindFixed,
							DurationMs: int64(time.Hour / time.Millisecond),
							AnchorMs:   now.Add(-time.Minute).UnixMilli(),
						},
					}},
				},
			},
		},
	}); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	h, _ := newTestGatewayHandler(t, upstreamFn, store)

	// 1. Proxy-layer applyRequestBodyLimit chunked Tier-1 pre-read (no HardQuota, no ModelACL)
	// shares preReadMemoryBudget and releases cleanly to 0 after completion.
	payload24K := `{"prompt":"` + strings.Repeat("b", 24*1024) + `"}`
	proxyDone := make(chan int, 1)
	go func() {
		r1 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", io.NopCloser(strings.NewReader(payload24K)))
		r1.ContentLength = -1
		r1.Header.Set("Authorization", "Bearer "+keyProxyBodyOnly)
		r1.Header.Set("X-Hold-Proxy-Tier1", "1")
		w1 := httptest.NewRecorder()
		h.ServeHTTP(w1, r1)
		proxyDone <- w1.Code
	}()
	<-inProxyUpstream

	r2 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", io.NopCloser(strings.NewReader(payload24K)))
	r2.ContentLength = -1
	r2.Header.Set("Authorization", "Bearer "+keyProxyBodyOnly)
	w2 := httptest.NewRecorder()
	h.ServeHTTP(w2, r2)
	if w2.Code != http.StatusTooManyRequests {
		close(holdProxy)
		<-proxyDone
		t.Fatalf("second proxy Tier-1 chunked pre-read status = %d, want 429 (%s)", w2.Code, w2.Body.String())
	}
	if eb := decodeStage3PolicyError(t, w2.Body); eb.Error.Code != "pre_read_memory_budget_exceeded" {
		close(holdProxy)
		<-proxyDone
		t.Fatalf("second proxy Tier-1 chunked pre-read code = %q, want pre_read_memory_budget_exceeded", eb.Error.Code)
	}
	close(holdProxy)
	if code := <-proxyDone; code != http.StatusOK {
		t.Fatalf("first proxy Tier-1 chunked pre-read status = %d, want 200", code)
	}
	store.preReadBudget.mu.Lock()
	usedAfterProxy := store.preReadBudget.globalUsed
	store.preReadBudget.mu.Unlock()
	if usedAfterProxy != 0 {
		t.Fatalf("preReadBudget.globalUsed after proxy Tier-1 release = %d, want 0", usedAfterProxy)
	}
	r3 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", io.NopCloser(strings.NewReader(payload24K)))
	r3.ContentLength = -1
	r3.Header.Set("Authorization", "Bearer "+keyProxyBodyOnly)
	w3 := httptest.NewRecorder()
	h.ServeHTTP(w3, r3)
	if w3.Code != http.StatusOK {
		t.Fatalf("post-release proxy Tier-1 chunked request status = %d, want 200 (%s)", w3.Code, w3.Body.String())
	}

	// 2. Denylist with reserved prefix ("cpamp/foo(high)") and DenyReservedPrefixes=false
	// MUST still canonicalize and deny "cpamp/foo".
	rDenyRes := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"cpamp/foo"}`))
	rDenyRes.Header.Set("Authorization", "Bearer "+keyDenyReservedAlias)
	wDenyRes := httptest.NewRecorder()
	h.ServeHTTP(wDenyRes, rDenyRes)
	if wDenyRes.Code != http.StatusForbidden {
		t.Fatalf("denylisted cpamp/foo(high) vs cpamp/foo status = %d, want 403 (%s)", wDenyRes.Code, wDenyRes.Body.String())
	}
	if eb := decodeStage3PolicyError(t, wDenyRes.Body); eb.Error.Code != "model_not_allowed" {
		t.Fatalf("denylisted cpamp/foo code = %q, want model_not_allowed", eb.Error.Code)
	}

	// 3. Non-slash custom reserved prefix "grok-" MUST catch speech alias expansion "tts-1" -> "grok-tts".
	rSpeech := httptest.NewRequest(http.MethodPost, "/v1/audio/speech", strings.NewReader(`{"model":"tts-1"}`))
	rSpeech.Header.Set("Authorization", "Bearer "+keyGrokPrefix)
	wSpeech := httptest.NewRecorder()
	h.ServeHTTP(wSpeech, rSpeech)
	if wSpeech.Code != http.StatusForbidden {
		t.Fatalf("custom prefix grok- vs tts-1 status = %d, want 403 (%s)", wSpeech.Code, wSpeech.Body.String())
	}
	if eb := decodeStage3PolicyError(t, wSpeech.Body); eb.Error.Code != "model_prefix_reserved" {
		t.Fatalf("custom prefix grok- vs tts-1 code = %q, want model_prefix_reserved", eb.Error.Code)
	}
	// Pure ModelAccess path (needCanonical == false, no ModelLimits / HardQuota) with DenyReservedPrefixes=true
	// MUST also catch speech alias expansion "tts-1" -> "grok-tts" and return 403 model_prefix_reserved.
	rSpeechACL := httptest.NewRequest(http.MethodPost, "/v1/audio/speech", strings.NewReader(`{"model":"tts-1"}`))
	rSpeechACL.Header.Set("Authorization", "Bearer "+keyGrokPrefixACLOnly)
	wSpeechACL := httptest.NewRecorder()
	h.ServeHTTP(wSpeechACL, rSpeechACL)
	if wSpeechACL.Code != http.StatusForbidden {
		t.Fatalf("pure ModelAccess custom prefix grok- vs tts-1 status = %d, want 403 (%s)", wSpeechACL.Code, wSpeechACL.Body.String())
	}
	if eb := decodeStage3PolicyError(t, wSpeechACL.Body); eb.Error.Code != "model_prefix_reserved" {
		t.Fatalf("pure ModelAccess custom prefix grok- vs tts-1 code = %q, want model_prefix_reserved", eb.Error.Code)
	}

	// 4. Hard Request Quota: genuine GET WS upgrade fails closed with 403 governance_ws_unsupported_for_request_quota,
	// while ordinary POST carrying spoofed Connection: upgrade is processed as HTTP POST and charged against quota.
	wsReq := httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
	wsReq.Header.Set("Authorization", "Bearer "+keyHardQuotaWS)
	wsReq.Header.Set("Connection", "Upgrade")
	wsReq.Header.Set("Upgrade", "websocket")
	wWS := httptest.NewRecorder()
	h.ServeHTTP(wWS, wsReq)
	if wWS.Code != http.StatusForbidden {
		t.Fatalf("hard quota genuine WS status = %d, want 403 (%s)", wWS.Code, wWS.Body.String())
	}
	if eb := decodeStage3PolicyError(t, wWS.Body); eb.Error.Code != "governance_ws_unsupported_for_request_quota" {
		t.Fatalf("hard quota genuine WS code = %q, want governance_ws_unsupported_for_request_quota", eb.Error.Code)
	}

	postSpoof1 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5"}`))
	postSpoof1.Header.Set("Authorization", "Bearer "+keyHardQuotaWS)
	postSpoof1.Header.Set("Connection", "upgrade")
	wPost1 := httptest.NewRecorder()
	h.ServeHTTP(wPost1, postSpoof1)
	if wPost1.Code != http.StatusOK {
		t.Fatalf("hard quota first POST with spoofed Connection: upgrade status = %d, want 200 (%s)", wPost1.Code, wPost1.Body.String())
	}
	// Quota limit=1 is now exhausted, so second POST MUST return 429 request_quota_exceeded.
	postSpoof2 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5"}`))
	postSpoof2.Header.Set("Authorization", "Bearer "+keyHardQuotaWS)
	postSpoof2.Header.Set("Connection", "upgrade")
	wPost2 := httptest.NewRecorder()
	h.ServeHTTP(wPost2, postSpoof2)
	if wPost2.Code != http.StatusTooManyRequests {
		t.Fatalf("hard quota second POST status = %d, want 429 (%s)", wPost2.Code, wPost2.Body.String())
	}
}
