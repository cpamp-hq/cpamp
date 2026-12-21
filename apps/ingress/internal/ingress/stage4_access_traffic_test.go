package ingress

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"
)

type decodedStage4PolicyError struct {
	Error struct {
		Code           string `json:"code"`
		Message        string `json:"message"`
		PoolID         string `json:"poolId"`
		RuleID         string `json:"ruleId"`
		PolicyRevision int64  `json:"policyRevision"`
		Durability     string `json:"durability"`
		Limit          *int64 `json:"limit"`
		Used           *int64 `json:"used"`
		WindowStartMs  int64  `json:"windowStartMs"`
		WindowEndMs    int64  `json:"windowEndMs"`
		RequestedModel string `json:"requestedModel"`
	} `json:"error"`
}

func decodeStage4PolicyError(t *testing.T, body io.Reader) decodedStage4PolicyError {
	t.Helper()
	var out decodedStage4PolicyError
	if err := json.NewDecoder(body).Decode(&out); err != nil {
		t.Fatalf("decode stage4 policy error: %v", err)
	}
	return out
}

const (
	testPoolID1 = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	testPoolID2 = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	testRuleID5 = "55555555555555555555555555555555"
	testRuleID6 = "66666666666666666666666666666666"
)

func TestStage4SchemaValidationAndDefensiveCopy(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_700_100_000_000)
	store := NewPolicyStore(nil, WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
	secret := "sk-s4-schema"

	// Dangling poolIds fail closed.
	err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-s4",
		Revision:       1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{{
			KeyID:     "key-dangling",
			KeyDigest: HashAPIKey(secret),
			Lifecycle: KeyLifecycleActive,
			PoolIDs:   []string{testPoolID1},
		}},
	})
	if err == nil || !strings.Contains(err.Error(), "unknown poolId") {
		t.Fatalf("expected unknown poolId error, got %v", err)
	}

	// Duplicate poolId on key fails closed.
	err = store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-s4",
		Revision:       1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		Pools: []PolicySnapshotSharedPool{{
			PoolID:       testPoolID1,
			PoolRevision: 1,
		}},
		Keys: []PolicyKeyEntry{{
			KeyID:     "key-dup-pool",
			KeyDigest: HashAPIKey(secret),
			Lifecycle: KeyLifecycleActive,
			PoolIDs:   []string{testPoolID1, testPoolID1},
		}},
	})
	if err == nil || !strings.Contains(err.Error(), "duplicate poolId") {
		t.Fatalf("expected duplicate poolId error, got %v", err)
	}

	// > MaxPoolsPerKey (8) rejected.
	pools := make([]PolicySnapshotSharedPool, MaxPoolsPerKey+1)
	poolIDs := make([]string, MaxPoolsPerKey+1)
	for i := range pools {
		id := fmt.Sprintf("%032x", i+1)
		pools[i] = PolicySnapshotSharedPool{PoolID: id, PoolRevision: 1}
		poolIDs[i] = id
	}
	err = store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-s4",
		Revision:       1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		Pools:          pools,
		Keys: []PolicyKeyEntry{{
			KeyID:     "key-too-many-pools",
			KeyDigest: HashAPIKey(secret),
			Lifecycle: KeyLifecycleActive,
			PoolIDs:   poolIDs,
		}},
	})
	if err == nil || !strings.Contains(err.Error(), "exceeds maximum") {
		t.Fatalf("expected >MaxPoolsPerKey error, got %v", err)
	}

	// Invalid usageWatermark state rejected.
	err = store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-s4",
		Revision:       1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		UsageWatermark: &PolicySnapshotUsageWatermark{State: "bogus"},
	})
	if err == nil || !strings.Contains(err.Error(), "usageWatermark.state") {
		t.Fatalf("expected invalid usageWatermark.state error, got %v", err)
	}

	// Valid v3 snapshot with UsageWatermark, GlobalAccess, Pools, and Key ModelLimits -> deep copy in Snapshot().
	valid := PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-s4",
		Revision:       2,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		UsageWatermark: &PolicySnapshotUsageWatermark{
			State:                "current",
			EvaluatedAtMs:        now.UnixMilli(),
			LastProcessedEventID: 100,
			MaxEventID:           100,
			MaxFreshnessLagMs:    250,
		},
		GlobalAccess: &GlobalAccessLimits{
			IPAccess: &IPAccessSpec{
				RuleID: testRuleID1,
				Mode:   IPAccessModeAllowlist,
				CIDRs:  []string{"::ffff:192.0.2.1/128"},
			},
			EndpointAccess: &EndpointAccessSpec{
				RuleID:                     testRuleID2,
				Mode:                       EndpointAccessModeAllowlist,
				Protocols:                  []string{ProtocolOpenAIChat},
				DenyUngovernedSpecialPaths: true,
			},
		},
		Pools: []PolicySnapshotSharedPool{{
			PoolID:       testPoolID1,
			PoolRevision: 3,
			RequestQuota: []KeyRequestQuotaRule{{
				RuleID:      testRuleID3,
				Enforcement: QuotaEnforcementHard,
				Durability:  QuotaDurabilityRuntimeLocal,
				Limit:       5,
				Window:      QuotaWindowSpec{Kind: QuotaWindowKindLifetime},
			}},
		}},
		Keys: []PolicyKeyEntry{{
			KeyID:     "key-valid",
			KeyDigest: HashAPIKey(secret),
			Lifecycle: KeyLifecycleActive,
			PoolIDs:   []string{testPoolID1},
			Traffic: &KeyTrafficLimits{
				PolicyID:       testPolicyID1,
				PolicyRevision: 1,
				ModelLimits: []ModelTrafficSpec{{
					RuleID: testRuleID4,
					Model:  "GPT-4O (high)",
					RPM:    10,
					Burst:  10,
				}},
			},
		}},
	}
	if err := store.Apply(valid); err != nil {
		t.Fatalf("Apply valid v3 snapshot failed: %v", err)
	}
	copySnap, ok := store.Snapshot()
	if !ok {
		t.Fatal("expected Snapshot() ok=true")
	}
	if copySnap.GlobalAccess.IPAccess.CIDRs[0] != "192.0.2.1/32" {
		t.Fatalf("normalized CIDR = %q, want 192.0.2.1/32", copySnap.GlobalAccess.IPAccess.CIDRs[0])
	}
	if copySnap.Keys[0].Traffic.ModelLimits[0].Model != "gpt-4o" {
		t.Fatalf("canonicalized ModelLimits[0].Model = %q, want gpt-4o", copySnap.Keys[0].Traffic.ModelLimits[0].Model)
	}
	// Mutate copySnap aggressively and ensure store snapshot remains untouched.
	copySnap.UsageWatermark.State = "gap"
	copySnap.GlobalAccess.IPAccess.CIDRs[0] = "0.0.0.0/0"
	copySnap.Pools[0].RequestQuota[0].Limit = 999
	copySnap.Keys[0].PoolIDs[0] = testPoolID2
	copySnap.Keys[0].Traffic.ModelLimits[0].RPM = 9999

	again, _ := store.Snapshot()
	if again.UsageWatermark.State != "current" ||
		again.GlobalAccess.IPAccess.CIDRs[0] != "192.0.2.1/32" ||
		again.Pools[0].RequestQuota[0].Limit != 5 ||
		again.Keys[0].PoolIDs[0] != testPoolID1 ||
		again.Keys[0].Traffic.ModelLimits[0].RPM != 10 {
		t.Fatalf("Snapshot() deep copy mutated internal state: %+v", again)
	}
	if diag := store.Diagnostics(); diag.UsageWatermarkState != "current" {
		t.Fatalf("UsageWatermarkState = %q, want current", diag.UsageWatermarkState)
	}
}

func TestStage4GlobalAndKeyIPAccessACL(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_700_100_000_000)
	envAllow, _, err := ParseIPAccessCIDRs([]string{"10.0.0.0/8", "203.0.113.0/24"})
	if err != nil {
		t.Fatalf("ParseIPAccessCIDRs allow: %v", err)
	}
	envDeny, _, err := ParseIPAccessCIDRs([]string{"10.0.0.99"})
	if err != nil {
		t.Fatalf("ParseIPAccessCIDRs deny: %v", err)
	}

	// Env default IP ACL works even before any snapshot is applied (!failClosedOnEmpty).
	preStore := NewPolicyStore(
		nil,
		WithPolicyClock(func() time.Time { return now }),
		WithTrustedProxies([]string{"127.0.0.1"}),
		WithDefaultGlobalIPAccess(envAllow, envDeny),
	)
	mkReq := func(remoteAddr, xff, bearer string) *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o"}`))
		r.RemoteAddr = remoteAddr
		if xff != "" {
			r.Header.Set("X-Forwarded-For", xff)
		}
		if bearer != "" {
			r.Header.Set("Authorization", "Bearer "+bearer)
		}
		return r
	}
	if dec := preStore.EvaluateRequest(mkReq("127.0.0.1:4444", "10.0.0.99", "")); dec.Allowed || dec.StatusCode != http.StatusForbidden || dec.ErrorCode != "global_ip_denied" {
		t.Fatalf("env denylist before snapshot = %+v, want 403 global_ip_denied", dec)
	}
	if dec := preStore.EvaluateRequest(mkReq("127.0.0.1:4444", "198.51.100.5", "")); dec.Allowed || dec.StatusCode != http.StatusForbidden || dec.ErrorCode != "global_ip_denied" {
		t.Fatalf("env allowlist miss before snapshot = %+v, want 403 global_ip_denied", dec)
	}
	// Spoofed XFF from untrusted proxy uses RemoteAddr (198.51.100.5 -> denied by env allowlist).
	if dec := preStore.EvaluateRequest(mkReq("198.51.100.5:4444", "10.0.0.5", "")); dec.Allowed || dec.ErrorCode != "global_ip_denied" {
		t.Fatalf("untrusted proxy XFF spoof = %+v, want global_ip_denied", dec)
	}
	if dec := preStore.EvaluateRequest(mkReq("127.0.0.1:4444", "10.0.0.5", "")); !dec.Allowed {
		t.Fatalf("trusted proxy allowed IP before snapshot = %+v, want allowed", dec)
	}

	// Snapshot GlobalAccess + Per-Key IP ACL + IPv4-mapped IPv6 normalization.
	keyA := "sk-ip-acl-a"
	keyB := "sk-ip-acl-b"
	store := NewPolicyStore(
		nil,
		WithPolicyClock(func() time.Time { return now }),
		WithPolicyFailClosedOnUnknown(true),
		WithTrustedProxies([]string{"127.0.0.1"}),
		WithDefaultGlobalIPAccess(envAllow, envDeny),
	)
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-ip",
		Revision:       1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		GlobalAccess: &GlobalAccessLimits{
			IPAccess: &IPAccessSpec{
				RuleID: testRuleID1,
				Mode:   IPAccessModeDenylist,
				CIDRs:  []string{"203.0.113.50"},
			},
		},
		Keys: []PolicyKeyEntry{
			{
				KeyID:     "key-ip-a",
				KeyDigest: HashAPIKey(keyA),
				Lifecycle: KeyLifecycleActive,
				IPAccess: &KeyIPAccessSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: 7,
					RuleID:         testRuleID2,
					Mode:           IPAccessModeAllowlist,
					CIDRs:          []string{"10.1.0.0/16"},
				},
			},
			{
				KeyID:     "key-ip-b",
				KeyDigest: HashAPIKey(keyB),
				Lifecycle: KeyLifecycleActive,
				IPAccess: &KeyIPAccessSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: 8,
					RuleID:         testRuleID3,
					Mode:           IPAccessModeDenylist,
					CIDRs:          []string{"10.0.0.2"},
				},
			},
		},
	}); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	// Blocked by snapshot global IP denylist (203.0.113.50 even though in envAllow 203.0.113.0/24).
	if dec := store.EvaluateRequest(mkReq("127.0.0.1:4444", "203.0.113.50", keyA)); dec.Allowed || dec.StatusCode != http.StatusForbidden || dec.ErrorCode != "global_ip_denied" || dec.RuleID != testRuleID1 {
		t.Fatalf("snapshot global denylist = %+v, want 403 global_ip_denied rule=%s", dec, testRuleID1)
	}
	// Blocked by key A allowlist (10.2.0.1 allowed by env & global, rejected by key A 10.1.0.0/16).
	if dec := store.EvaluateRequest(mkReq("127.0.0.1:4444", "10.2.0.1", keyA)); dec.Allowed || dec.StatusCode != http.StatusForbidden || dec.ErrorCode != "ip_access_denied" || dec.RuleID != testRuleID2 || dec.PolicyRevision != 7 {
		t.Fatalf("key A allowlist miss = %+v, want 403 ip_access_denied", dec)
	}
	// IPv4-mapped IPv6 matching key A 10.1.0.0/16 succeeds!
	if dec := store.EvaluateRequest(mkReq("127.0.0.1:4444", "::ffff:10.1.2.3", keyA)); !dec.Allowed {
		t.Fatalf("IPv4-mapped IPv6 matching key A = %+v, want allowed", dec)
	}
	// Unparseable IP fails closed.
	if dec := store.EvaluateRequest(mkReq("invalid-addr", "", keyB)); dec.Allowed || dec.ErrorCode != "global_ip_denied" {
		t.Fatalf("unparseable IP = %+v, want fail-closed global_ip_denied", dec)
	}
	// Key B denylist blocks 10.0.0.2 and allows 10.0.0.3.
	if dec := store.EvaluateRequest(mkReq("127.0.0.1:4444", "10.0.0.2", keyB)); dec.Allowed || dec.ErrorCode != "ip_access_denied" || dec.RuleID != testRuleID3 {
		t.Fatalf("key B denylist = %+v, want ip_access_denied", dec)
	}
	if dec := store.EvaluateRequest(mkReq("127.0.0.1:4444", "10.0.0.3", keyB)); !dec.Allowed {
		t.Fatalf("key B other IP = %+v, want allowed", dec)
	}
	if diag := store.Diagnostics(); diag.RejectedIPACL < 4 {
		t.Fatalf("RejectedIPACL = %d, want >= 4", diag.RejectedIPACL)
	}
}

func TestStage4EndpointAndProtocolACL(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_700_100_000_000)
	keyAllow := "sk-ep-allow"
	keyDenySpecial := "sk-ep-deny-special"
	store := NewPolicyStore(nil, WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-ep",
		Revision:       1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		GlobalAccess: &GlobalAccessLimits{
			EndpointAccess: &EndpointAccessSpec{
				RuleID:                     testRuleID1,
				Mode:                       EndpointAccessModeDenylist,
				Endpoints:                  []string{"/v1/audio/translations"},
				DenyUngovernedSpecialPaths: false,
			},
		},
		Keys: []PolicyKeyEntry{
			{
				KeyID:     "key-ep-allow",
				KeyDigest: HashAPIKey(keyAllow),
				Lifecycle: KeyLifecycleActive,
				EndpointAccess: &KeyEndpointAccessSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: 2,
					RuleID:         testRuleID2,
					Mode:           EndpointAccessModeAllowlist,
					Protocols:      []string{ProtocolOpenAIChat, ProtocolOpenAIResponsesWS, ProtocolGeminiGenerate},
					Endpoints:      []string{"/v1/models"},
				},
			},
			{
				KeyID:     "key-ep-deny-special",
				KeyDigest: HashAPIKey(keyDenySpecial),
				Lifecycle: KeyLifecycleActive,
				EndpointAccess: &KeyEndpointAccessSpec{
					PolicyID:                   testPolicyID2,
					PolicyRevision:             3,
					RuleID:                     testRuleID3,
					Mode:                       EndpointAccessModeDenylist,
					Endpoints:                  []string{"/v1/embeddings"},
					DenyUngovernedSpecialPaths: true,
				},
			},
		},
	}); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	req := func(method, target, key string, ws bool) *http.Request {
		r := httptest.NewRequest(method, target, nil)
		r.Header.Set("Authorization", "Bearer "+key)
		if ws {
			r.Header.Set("Connection", "Upgrade")
			r.Header.Set("Upgrade", "websocket")
		}
		return r
	}

	// Global denylist blocks /v1/audio/translations.
	if dec := store.EvaluateRequest(req(http.MethodPost, "/v1/audio/translations", keyDenySpecial, false)); dec.Allowed || dec.StatusCode != http.StatusForbidden || dec.ErrorCode != "global_endpoint_denied" {
		t.Fatalf("global endpoint denylist = %+v, want 403 global_endpoint_denied", dec)
	}
	// Key allowlist allows openai_chat, openai_responses_ws, gemini_generate, and exact /v1/models.
	for _, tc := range []struct {
		method, path string
		ws           bool
		want         bool
	}{
		{http.MethodPost, "/v1/chat/completions", false, true},
		{http.MethodGet, "/v1/responses", true, true},
		{http.MethodGet, "/backend-api/codex/responses", true, true},
		{http.MethodPost, "/v1beta/models/gemini-2.5-pro:generateContent", false, true},
		{http.MethodGet, "/v1/models", false, true},
		{http.MethodGet, "/v1/other-ws", true, false}, // websocket != openai_responses_ws
		{http.MethodPost, "/v1/messages", false, false},
		{http.MethodPost, "/v1/live", false, false},
	} {
		dec := store.EvaluateRequest(req(tc.method, tc.path, keyAllow, tc.ws))
		if dec.Allowed != tc.want {
			t.Fatalf("%s %s (ws=%v) allowed=%v, want %v (dec=%+v)", tc.method, tc.path, tc.ws, dec.Allowed, tc.want, dec)
		}
		if !tc.want && (dec.StatusCode != http.StatusForbidden || dec.ErrorCode != "endpoint_access_denied") {
			t.Fatalf("%s %s error = %+v, want 403 endpoint_access_denied", tc.method, tc.path, dec)
		}
	}

	// Path traversal evasion fails closed on global endpoint ACL (Step 1) and per-key endpoint ACL.
	rTrav := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	rTrav.RequestURI = "/v1/../v1/chat/completions"
	rTrav.Header.Set("Authorization", "Bearer "+keyAllow)
	if dec := store.EvaluateRequest(rTrav); dec.Allowed || dec.ErrorCode != "global_endpoint_denied" {
		t.Fatalf("traversal request = %+v, want global_endpoint_denied", dec)
	}

	// denyUngovernedSpecialPaths blocks all 7 special paths on keyDenySpecial, even with WS upgrade.
	for _, tc := range []struct {
		path string
		ws   bool
	}{
		{"/v1/live", false},
		{"/v1/realtime", true},
		{"/v1/realtime/sessions", false},
		{"/v1/alpha/search", false},
		{"/backend-api/codex/alpha/search", false},
		{"/muse-code/chat", false},
		{"/v1/tunnel", false},
		{"/v1/decisions", false},
	} {
		if dec := store.EvaluateRequest(req(http.MethodPost, tc.path, keyDenySpecial, tc.ws)); dec.Allowed || dec.ErrorCode != "endpoint_access_denied" {
			t.Fatalf("special path %s (ws=%v) = %+v, want endpoint_access_denied", tc.path, tc.ws, dec)
		}
	}
	if diag := store.Diagnostics(); diag.RejectedEndpointACL == 0 {
		t.Fatalf("expected RejectedEndpointACL > 0, got %+v", diag)
	}
}

func TestStage4GlobalPerIPLimiterLRUAndCapacity503(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_700_100_000_000)
	var mu sync.Mutex
	curNow := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}

	key := "sk-ip-lim"
	store := NewPolicyStore(
		nil,
		WithPolicyClock(curNow),
		WithPolicyFailClosedOnUnknown(true),
		WithTrustedProxies([]string{"127.0.0.1"}),
	)
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-ip-lim",
		Revision:       1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		GlobalTraffic: &GlobalTrafficLimits{
			IPRPM:           2,
			IPBurst:         2,
			IPMaxConcurrent: 1,
		},
		Keys: []PolicyKeyEntry{{
			KeyID:     "key-ip-lim",
			KeyDigest: HashAPIKey(key),
			Lifecycle: KeyLifecycleActive,
		}},
	}); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	mkReq := func(ip string) *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o"}`))
		r.RemoteAddr = "127.0.0.1:1000"
		r.Header.Set("X-Forwarded-For", ip)
		r.Header.Set("Authorization", "Bearer "+key)
		return r
	}

	// Per-IP concurrency 1 + clean release.
	d1 := store.EvaluateRequest(mkReq("198.51.100.1"))
	if !d1.Allowed {
		t.Fatalf("first req from IP1 failed: %+v", d1)
	}
	d1Dup := store.EvaluateRequest(mkReq("198.51.100.1"))
	if d1Dup.Allowed || d1Dup.StatusCode != http.StatusTooManyRequests || d1Dup.ErrorCode != "global_ip_concurrency_exceeded" {
		t.Fatalf("concurrent req from IP1 = %+v, want 429 global_ip_concurrency_exceeded", d1Dup)
	}
	d1.Release()

	// Second token succeeds, third hits global_ip_rate_limited with Retry-After.
	d2 := store.EvaluateRequest(mkReq("198.51.100.1"))
	if !d2.Allowed {
		t.Fatalf("second req from IP1 failed: %+v", d2)
	}
	d2.Release()
	d3 := store.EvaluateRequest(mkReq("198.51.100.1"))
	if d3.Allowed || d3.StatusCode != http.StatusTooManyRequests || d3.ErrorCode != "global_ip_rate_limited" || d3.RetryAfterSeconds <= 0 {
		t.Fatalf("third req from IP1 = %+v, want 429 global_ip_rate_limited with Retry-After", d3)
	}

	// Separate IP is unaffected.
	dOther := store.EvaluateRequest(mkReq("198.51.100.2"))
	if !dOther.Allowed {
		t.Fatalf("IP2 unaffected req = %+v, want allowed", dOther)
	}
	dOther.Release()

	// Step 3 denial (unknown key) releases ipInFlight immediately without leaking concurrency.
	rUnknown := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	rUnknown.RemoteAddr = "127.0.0.1:1000"
	rUnknown.Header.Set("X-Forwarded-For", "198.51.100.3")
	rUnknown.Header.Set("Authorization", "Bearer sk-unknown-ip-test")
	if dec := store.EvaluateRequest(rUnknown); dec.Allowed || dec.ErrorCode != "client_key_unknown" {
		t.Fatalf("unknown key = %+v, want client_key_unknown", dec)
	}
	dOther2 := store.EvaluateRequest(mkReq("198.51.100.3"))
	if !dOther2.Allowed {
		t.Fatalf("IP3 after unknown-key denial leaked concurrency: %+v", dOther2)
	}
	dOther2.Release()

	// Fill 4096-entry LRU with unrecovered/active IPs -> 4097th gets 503 ip_limiter_capacity_exceeded!
	advance(2 * time.Minute)
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-ip-lim",
		Revision:       2,
		GeneratedAtMs:  curNow().UnixMilli(),
		ExpiresAtMs:    curNow().Add(5 * time.Minute).UnixMilli(),
		GlobalTraffic: &GlobalTrafficLimits{
			IPRPM:           60,
			IPBurst:         1,
			IPMaxConcurrent: 1,
		},
		Keys: []PolicyKeyEntry{{
			KeyID:     "key-ip-lim",
			KeyDigest: HashAPIKey(key),
			Lifecycle: KeyLifecycleActive,
		}},
	}); err != nil {
		t.Fatalf("Apply rev 2 failed: %v", err)
	}
	for i := range maxGlobalIPLimiterBuckets {
		ip := fmt.Sprintf("10.%d.%d.%d", (i>>16)&0xff, (i>>8)&0xff, i&0xff)
		d := store.EvaluateRequest(mkReq(ip))
		if !d.Allowed {
			t.Fatalf("fill IP %d (%s) failed: %+v", i, ip, d)
		}
		d.Release()
	}
	if diag := store.Diagnostics(); diag.TrackedClientIPs != maxGlobalIPLimiterBuckets {
		t.Fatalf("TrackedClientIPs = %d, want %d", diag.TrackedClientIPs, maxGlobalIPLimiterBuckets)
	}
	// All 4096 entries have unrecovered buckets (0/1 tokens) -> 4097th gets 503!
	dOverflow := store.EvaluateRequest(mkReq("172.16.0.1"))
	if dOverflow.Allowed || dOverflow.StatusCode != http.StatusServiceUnavailable || dOverflow.ErrorCode != "ip_limiter_capacity_exceeded" {
		t.Fatalf("overflow while all 4096 unrecovered = %+v, want 503 ip_limiter_capacity_exceeded", dOverflow)
	}

	// Advance clock by 2s so buckets refill to full (1/1) -> idle LRU can be evicted cleanly!
	advance(2 * time.Second)
	dAfterRecovery := store.EvaluateRequest(mkReq("172.16.0.1"))
	if !dAfterRecovery.Allowed {
		t.Fatalf("4097th IP after recovery = %+v, want allowed via LRU eviction", dAfterRecovery)
	}
	dAfterRecovery.Release()
	if diag := store.Diagnostics(); diag.TrackedClientIPs != maxGlobalIPLimiterBuckets {
		t.Fatalf("TrackedClientIPs after LRU eviction = %d, want %d", diag.TrackedClientIPs, maxGlobalIPLimiterBuckets)
	}
}

func TestStage4JointTrafficRPMRPSModelLimitsAndZeroLeak(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_700_100_000_000)
	var mu sync.Mutex
	curNow := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}

	keyA := "sk-joint-a"
	keyB := "sk-joint-b"
	holdUpstream := make(chan struct{})
	inUpstream := make(chan struct{})

	store := NewPolicyStore(nil, WithPolicyClock(curNow), WithPolicyFailClosedOnUnknown(true))
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-joint",
		Revision:       1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		GlobalTraffic: &GlobalTrafficLimits{
			GlobalRPM:      100,
			GlobalBurst:    100,
			GlobalRPS:      2,
			GlobalRPSBurst: 2,
		},
		Keys: []PolicyKeyEntry{
			{
				KeyID:     "key-joint-a",
				KeyDigest: HashAPIKey(keyA),
				Lifecycle: KeyLifecycleActive,
				Traffic: &KeyTrafficLimits{
					PolicyID:          testPolicyID1,
					PolicyRevision:    1,
					RPM:               60,
					Burst:             2,
					RPS:               10,
					RPSBurst:          10,
					RPSRuleID:         testRuleID1,
					MaxConcurrent:     2,
					ConcurrencyRuleID: testRuleID2,
					ModelLimits: []ModelTrafficSpec{
						{
							RuleID:        testRuleID3,
							Model:         "GPT-4O (high)",
							RPM:           1,
							Burst:         1,
							MaxConcurrent: 1,
						},
					},
				},
			},
			{
				KeyID:     "key-joint-b",
				KeyDigest: HashAPIKey(keyB),
				Lifecycle: KeyLifecycleActive,
			},
		},
	}); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	h, _ := newTestGatewayHandler(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Hold") == "1" {
			close(inUpstream)
			<-holdUpstream
		}
		w.WriteHeader(http.StatusOK)
	}), store)

	doPost := func(key, model, hold string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(fmt.Sprintf(`{"model":%q}`, model)))
		r.Header.Set("Authorization", "Bearer "+key)
		if hold != "" {
			r.Header.Set("X-Hold", hold)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec
	}

	// Hold 1 slot in model gpt-4o (MaxConcurrent=1, RPM=1, Burst=1), consuming 1 of keyA's 2 burst tokens and 1 of globalRPS 2 burst.
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		rec := doPost(keyA, "models/GPT-4O", "1")
		if rec.Code != http.StatusOK {
			t.Errorf("held request status = %d", rec.Code)
		}
	}()
	<-inUpstream

	// While held, another request on canonical alias "gpt-4o (high)" hits model_concurrency_exceeded.
	// Crucially, this MUST NOT consume keyA's remaining RPM burst token OR globalRPS burst token!
	recConc := doPost(keyA, "gpt-4o (high)", "")
	if recConc.Code != http.StatusTooManyRequests {
		t.Fatalf("model conc status = %d, want 429 (%s)", recConc.Code, recConc.Body.String())
	}
	ebConc := decodeStage4PolicyError(t, recConc.Body)
	if ebConc.Error.Code != "model_concurrency_exceeded" || ebConc.Error.RequestedModel != "gpt-4o" || ebConc.Error.RuleID != testRuleID3 {
		t.Fatalf("model conc error = %+v, want model_concurrency_exceeded for gpt-4o", ebConc.Error)
	}

	// Verify zero token leak: keyA STILL has its remaining 1 RPM burst token & globalRPS burst token for unconstrained model claude-sonnet!
	recClaude := doPost(keyA, "claude-sonnet", "")
	if recClaude.Code != http.StatusOK {
		t.Fatalf("unconstrained model after model denial = %d (%s), want 200 (zero leak)", recClaude.Code, recClaude.Body.String())
	}

	// Now both GlobalRPSBurst (2) and keyA Burst (2) are empty; next request from keyB hits global_rate_limit_exceeded!
	recGlobal := doPost(keyB, "gpt-4o", "")
	if recGlobal.Code != http.StatusTooManyRequests {
		t.Fatalf("global RPS status = %d, want 429", recGlobal.Code)
	}
	if ebGlob := decodeStage4PolicyError(t, recGlobal.Body); ebGlob.Error.Code != "global_rate_limit_exceeded" {
		t.Fatalf("global RPS error = %+v, want global_rate_limit_exceeded", ebGlob.Error)
	}

	close(holdUpstream)
	wg.Wait()

	// Advance 2s (GlobalRPS refills, keyA RPM has 0/2 tokens wait 1s -> 1 token), test gpt-4o model RPM limit!
	advance(2 * time.Second)
	recModelRPM := doPost(keyA, "gpt-4o", "")
	if recModelRPM.Code != http.StatusTooManyRequests {
		t.Fatalf("model RPM status = %d, want 429 (%s)", recModelRPM.Code, recModelRPM.Body.String())
	}
	if ebModelRPM := decodeStage4PolicyError(t, recModelRPM.Body); ebModelRPM.Error.Code != "model_rate_limit_exceeded" || ebModelRPM.Error.RequestedModel != "gpt-4o" {
		t.Fatalf("model RPM error = %+v, want model_rate_limit_exceeded", ebModelRPM.Error)
	}
}

func TestStage4WebSocketMaxConnectionsAndPolicyEviction(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_700_100_000_000)
	keyA := "sk-ws-max-a"
	keyB := "sk-ws-max-b"

	store := NewPolicyStore(
		nil,
		WithPolicyClock(func() time.Time { return now }),
		WithPolicyFailClosedOnUnknown(true),
		WithTrustedProxies([]string{"127.0.0.1"}),
	)
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-ws",
		Revision:       1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		GlobalTraffic: &GlobalTrafficLimits{
			MaxWSConnections: 2,
		},
		Keys: []PolicyKeyEntry{
			{
				KeyID:     "key-ws-a",
				KeyDigest: HashAPIKey(keyA),
				Lifecycle: KeyLifecycleActive,
				Traffic: &KeyTrafficLimits{
					PolicyID:            testPolicyID1,
					PolicyRevision:      1,
					MaxWSConnections:    1,
					WSConnectionsRuleID: testRuleID1,
				},
			},
			{
				KeyID:     "key-ws-b",
				KeyDigest: HashAPIKey(keyB),
				Lifecycle: KeyLifecycleActive,
				Traffic: &KeyTrafficLimits{
					PolicyID:            testPolicyID2,
					PolicyRevision:      1,
					MaxWSConnections:    2,
					WSConnectionsRuleID: testRuleID2,
				},
			},
		},
	}); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	h, _ := newTestGatewayHandler(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	}), store)
	gwSrv := httptest.NewServer(h)
	defer gwSrv.Close()

	dialWS := func(key, xff string) (net.Conn, int, string) {
		addr := strings.TrimPrefix(gwSrv.URL, "http://")
		c, err := net.DialTimeout("tcp", addr, 2*time.Second)
		if err != nil {
			t.Fatalf("dial %s: %v", addr, err)
		}
		reqStr := fmt.Sprintf(
			"GET /v1/responses HTTP/1.1\r\nHost: %s\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nAuthorization: Bearer %s\r\nX-Forwarded-For: %s\r\n\r\n",
			addr, key, xff,
		)
		if _, err := io.WriteString(c, reqStr); err != nil {
			_ = c.Close()
			t.Fatalf("write ws upgrade: %v", err)
		}
		br := bufio.NewReader(c)
		resp, err := http.ReadResponse(br, nil)
		if err != nil {
			_ = c.Close()
			t.Fatalf("read ws response: %v", err)
		}
		if resp.StatusCode == http.StatusSwitchingProtocols {
			return c, resp.StatusCode, ""
		}
		bodyBytes, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		_ = c.Close()
		return nil, resp.StatusCode, string(bodyBytes)
	}

	// Open WS #1 on keyA (1/1 keyA, 1/2 global).
	cA, statusA, bodyA := dialWS(keyA, "10.0.0.10")
	if statusA != http.StatusSwitchingProtocols {
		t.Fatalf("WS keyA #1 status = %d (%s), want 101", statusA, bodyA)
	}
	defer cA.Close()

	// Second WS on keyA hits per-key MaxWSConnections=1.
	_, statusA2, bodyA2 := dialWS(keyA, "10.0.0.10")
	if statusA2 != http.StatusTooManyRequests || !strings.Contains(bodyA2, "ws_connection_limit_exceeded") {
		t.Fatalf("WS keyA #2 status = %d (%s), want 429 ws_connection_limit_exceeded", statusA2, bodyA2)
	}

	// Open WS #1 on keyB (1/2 keyB, 2/2 global).
	cB, statusB, bodyB := dialWS(keyB, "10.0.0.11")
	if statusB != http.StatusSwitchingProtocols {
		t.Fatalf("WS keyB #1 status = %d (%s), want 101", statusB, bodyB)
	}
	defer cB.Close()

	// Second WS on keyB hits Global MaxWSConnections=2!
	_, statusB2, bodyB2 := dialWS(keyB, "10.0.0.11")
	if statusB2 != http.StatusTooManyRequests || !strings.Contains(bodyB2, "ws_connection_limit_exceeded") {
		t.Fatalf("WS keyB #2 status = %d (%s), want 429 ws_connection_limit_exceeded", statusB2, bodyB2)
	}

	if diag := store.Diagnostics(); diag.ActiveWSConnections != 2 || diag.RejectedWSConnections < 2 {
		t.Fatalf("WS diagnostics = %+v, want ActiveWSConnections=2 RejectedWSConnections>=2", diag)
	}

	// Apply rev 2 adding IP denylist for keyA's IP 10.0.0.10 and soft quota hold for keyB ->
	// BOTH active WS connections must be closed immediately and ActiveWSConnections drops to 0!
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-ws",
		Revision:       2,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		GlobalTraffic: &GlobalTrafficLimits{
			MaxWSConnections: 2,
		},
		Keys: []PolicyKeyEntry{
			{
				KeyID:     "key-ws-a",
				KeyDigest: HashAPIKey(keyA),
				Lifecycle: KeyLifecycleActive,
				IPAccess: &KeyIPAccessSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: 2,
					RuleID:         testRuleID3,
					Mode:           IPAccessModeDenylist,
					CIDRs:          []string{"10.0.0.10"},
				},
				Traffic: &KeyTrafficLimits{
					PolicyID:            testPolicyID1,
					PolicyRevision:      2,
					MaxWSConnections:    1,
					WSConnectionsRuleID: testRuleID1,
				},
			},
			{
				KeyID:     "key-ws-b",
				KeyDigest: HashAPIKey(keyB),
				Lifecycle: KeyLifecycleActive,
				SoftQuota: &KeySoftQuotaSpec{
					PolicyID:       testPolicyID2,
					PolicyRevision: 2,
					Holds: []SoftQuotaHoldSpec{{
						RuleID:         testRuleID4,
						Metric:         QuotaMetricToken,
						State:          SoftQuotaStateBlocked,
						CoverageStatus: CoverageStatusComplete,
						WindowStartMs:  now.UnixMilli(),
						WindowEndMs:    now.Add(time.Minute).UnixMilli(),
						Limit:          10,
						Used:           10,
					}},
				},
				Traffic: &KeyTrafficLimits{
					PolicyID:            testPolicyID2,
					PolicyRevision:      2,
					MaxWSConnections:    2,
					WSConnectionsRuleID: testRuleID2,
				},
			},
		},
	}); err != nil {
		t.Fatalf("Apply rev 2 failed: %v", err)
	}

	buf := make([]byte, 1)
	_ = cA.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := cA.Read(buf); err == nil {
		t.Fatal("expected keyA WS connection to be closed on IP denylist update")
	}
	_ = cB.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := cB.Read(buf); err == nil {
		t.Fatal("expected keyB WS connection to be closed on soft quota hold")
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if store.Diagnostics().ActiveWSConnections == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if diag := store.Diagnostics(); diag.ActiveWSConnections != 0 {
		t.Fatalf("ActiveWSConnections after eviction = %d, want 0", diag.ActiveWSConnections)
	}
}

func TestStage4IPAccessCIDRParsingHelpers(t *testing.T) {
	t.Parallel()

	prefixes, normalized, err := ParseIPAccessCIDRs([]string{
		"::ffff:192.0.2.5",
		"192.0.2.5/32",
		"2001:db8::1/64",
	})
	if err != nil {
		t.Fatalf("ParseIPAccessCIDRs failed: %v", err)
	}
	if len(prefixes) != 2 || len(normalized) != 2 {
		t.Fatalf("got %d prefixes, %v, want 2 deduplicated", len(prefixes), normalized)
	}
	if normalized[0] != "192.0.2.5/32" || normalized[1] != "2001:db8::/64" {
		t.Fatalf("unexpected normalized CIDRs: %v", normalized)
	}
	if _, _, err := ParseIPAccessCIDRs([]string{"fe80::1%eth0"}); err == nil {
		t.Fatal("expected IPv6 zone to be rejected")
	}
	if _, _, err := ParseIPAccessCIDRs([]string{"::ffff:10.0.0.0/80"}); err == nil {
		t.Fatal("expected IPv4-mapped IPv6 CIDR with prefix < 96 to be rejected")
	}
	now := time.UnixMilli(1_700_100_000_000)
	store := NewPolicyStore(nil, WithPolicyClock(func() time.Time { return now }))
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-ip-prefix",
		Revision:       1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		GlobalAccess: &GlobalAccessLimits{
			IPAccess: &IPAccessSpec{
				RuleID: testRuleID1,
				Mode:   IPAccessModeAllowlist,
				CIDRs:  []string{"::ffff:10.0.0.0/80"},
			},
		},
	}); err == nil {
		t.Fatal("expected Apply to reject IPv4-mapped IPv6 CIDR with prefix < 96")
	}
	_ = netip.Prefix{}
}

func TestStage4CanonicalizeRequestedModelParity(t *testing.T) {
	t.Parallel()

	valid121 := strings.Repeat("a", 121)
	got121, err := CanonicalizeRequestedModel("models/" + valid121) // 7 + 121 = 128
	if err != nil || got121 != valid121 {
		t.Fatalf("CanonicalizeRequestedModel(models/+121) = (%q, %v), want (%q, nil)", got121, err, valid121)
	}

	for _, tc := range []struct {
		raw  string
		want string
	}{
		{"tts-1", "grok-tts"},
		{"xai/tts-1", "grok-tts"},
		{"openai/gpt-image-2", "gpt-image-2"},
		{" gpt-4o ", "gpt-4o"},
	} {
		got, err := CanonicalizeRequestedModel(tc.raw)
		if err != nil || got != tc.want {
			t.Fatalf("CanonicalizeRequestedModel(%q) = (%q, %v), want (%q, nil)", tc.raw, got, err, tc.want)
		}
	}

	tooLongAfterModels := "models/" + strings.Repeat("a", 124) // 7 + 124 = 131 > 128 BEFORE stripping
	cloakedDoubleSlash := claudeCloakedModelPrefix + reverseRunes("a//b")
	for _, tc := range []struct {
		name string
		raw  string
	}{
		{"double slash", "a//b"},
		{"backslash", `a\b`},
		{"double slash with suffix", "a//b (high)"},
		{"cloaked double slash", cloakedDoubleSlash},
		{"cloaked double slash with parens", "claude-fable-5-dd-)//( o4-tpg"},
		{"cloaked backslash with parens", `claude-fable-5-dd-)\\( o4-tpg`},
		{"models/ + 124 chars (>128 raw)", tooLongAfterModels},
		{"raw 129 chars", strings.Repeat("b", 129)},
		{"leading newline control", "\ngpt-4o"},
		{"leading tab control", "\tgpt-4o"},
		{"trailing cr control", "gpt-4o\r"},
		{"internal space", "gpt 4o"},
		{"internal space with suffix", "gpt 4o(high)"},
		{"cloaked internal space with suffix", claudeCloakedModelPrefix + reverseRunes("gpt 4o(high)")},
		{"nested suffix before cloaked", "claude-fable-5-dd-o4-tpg(low)(high)"},
		{"qualified auto", "openai/auto"},
	} {
		if got, err := CanonicalizeRequestedModel(tc.raw); err == nil {
			t.Fatalf("%s: CanonicalizeRequestedModel(%q) = %q, want error", tc.name, tc.raw, got)
		}
	}

	// Verify ALL 6 Stage 4 runtime canonicalization call sites (with & without ModelAccess)
	// normalize endpoint aliases identically to Manager and reject the exact invalid/auto vectors.
	now := time.UnixMilli(1_700_100_000_000)
	keyNoACL := "sk-model-canon-parity"
	keyWithACL := "sk-model-canon-parity-acl"
	store := NewPolicyStore(nil, WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-canon-parity",
		Revision:       1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{
			{
				KeyID:     "key-canon-parity",
				KeyDigest: HashAPIKey(keyNoACL),
				Lifecycle: KeyLifecycleActive,
				Traffic: &KeyTrafficLimits{
					PolicyID:       testPolicyID1,
					PolicyRevision: 1,
					ModelLimits: []ModelTrafficSpec{
						{RuleID: testRuleID1, Model: "grok-tts", RPM: 10, Burst: 1},
						{RuleID: testRuleID2, Model: "gpt-image-2", RPM: 10, Burst: 1},
						{RuleID: testRuleID3, Model: "gpt-4o", RPM: 10, Burst: 10},
					},
				},
			},
			{
				KeyID:     "key-canon-parity-acl",
				KeyDigest: HashAPIKey(keyWithACL),
				Lifecycle: KeyLifecycleActive,
				ModelAccess: &KeyModelAccessSpec{
					PolicyID:       testPolicyID2,
					PolicyRevision: 1,
					RuleID:         testRuleID4,
					Mode:           ModelAccessModeDenylist,
					Models:         []string{"blocked-model"},
				},
				Traffic: &KeyTrafficLimits{
					PolicyID:       testPolicyID2,
					PolicyRevision: 1,
					ModelLimits: []ModelTrafficSpec{
						{RuleID: testRuleID1, Model: "grok-tts", RPM: 10, Burst: 1},
						{RuleID: testRuleID2, Model: "gpt-image-2", RPM: 10, Burst: 1},
					},
				},
			},
		},
	}); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	for _, rawModel := range []string{
		"a//b",
		`a\b`,
		tooLongAfterModels,
		"\ngpt-4o",
		"\tgpt-4o",
		"gpt-4o\r",
		"gpt 4o",
		"gpt 4o(high)",
		claudeCloakedModelPrefix + reverseRunes("gpt 4o(high)"),
		"claude-fable-5-dd-o4-tpg(low)(high)",
		"claude-fable-5-dd-)//( o4-tpg",
	} {
		body, _ := json.Marshal(map[string]string{"model": rawModel})
		for _, k := range []string{keyNoACL, keyWithACL} {
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(string(body)))
			req.Header.Set("Authorization", "Bearer "+k)
			dec := store.EvaluateRequest(req)
			if dec.Allowed || (dec.StatusCode != http.StatusBadRequest && dec.StatusCode != http.StatusForbidden) {
				t.Fatalf("EvaluateRequest(key=%s model=%q) = %+v, want 400/403", k, rawModel, dec)
			}
		}
	}
	// "openai/auto" must fail with 403 model_not_allowed on BOTH keyNoACL and keyWithACL across GET, Gemini POST, and JSON POST.
	for _, k := range []string{keyNoACL, keyWithACL} {
		for _, req := range []*http.Request{
			httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"openai/auto"}`)),
			httptest.NewRequest(http.MethodGet, "/v1/models/openai/auto", nil),
			httptest.NewRequest(http.MethodPost, "/v1beta/models/openai/auto:generateContent", strings.NewReader(`{"contents":[]}`)),
		} {
			req.Header.Set("Authorization", "Bearer "+k)
			dec := store.EvaluateRequest(req)
			if dec.Allowed || dec.StatusCode != http.StatusForbidden || dec.ErrorCode != "model_not_allowed" {
				t.Fatalf("openai/auto %s %s (key=%s) = %+v, want 403 model_not_allowed", req.Method, req.URL.Path, k, dec)
			}
		}
	}

	// Verify "tts-1" -> "grok-tts" and "openai/gpt-image-2" -> "gpt-image-2" share the canonical ModelLimits bucket
	// across GET /v1/models/<m>, POST /v1beta/models/<m>:generateContent, and POST /v1/chat/completions (Burst=1).
	for idx, k := range []string{keyNoACL, keyWithACL} {
		req1 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"xai/tts-1"}`))
		req1.Header.Set("Authorization", "Bearer "+k)
		if dec := store.EvaluateRequest(req1); !dec.Allowed {
			t.Fatalf("key[%d] xai/tts-1 = %+v, want allowed", idx, dec)
		} else if dec.Release != nil {
			dec.Release()
		}
		// Second request using bare "tts-1" on Gemini POST must hit the SAME canonical "grok-tts" Burst=1 bucket!
		req2 := httptest.NewRequest(http.MethodPost, "/v1beta/models/tts-1:generateContent", strings.NewReader(`{"contents":[]}`))
		req2.Header.Set("Authorization", "Bearer "+k)
		if dec := store.EvaluateRequest(req2); dec.Allowed || dec.ErrorCode != "model_rate_limit_exceeded" || dec.RequestedModel != "grok-tts" {
			t.Fatalf("key[%d] tts-1 after xai/tts-1 = %+v, want 429 model_rate_limit_exceeded requestedModel=grok-tts", idx, dec)
		}

		// Same for "openai/gpt-image-2" on GET /v1/models/<m> vs POST /v1/chat/completions -> canonical "gpt-image-2".
		img1 := httptest.NewRequest(http.MethodGet, "/v1/models/openai/gpt-image-2", nil)
		img1.Header.Set("Authorization", "Bearer "+k)
		if dec := store.EvaluateRequest(img1); !dec.Allowed {
			t.Fatalf("key[%d] GET openai/gpt-image-2 = %+v, want allowed", idx, dec)
		} else if dec.Release != nil {
			dec.Release()
		}
		img2 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-image-2"}`))
		img2.Header.Set("Authorization", "Bearer "+k)
		if dec := store.EvaluateRequest(img2); dec.Allowed || dec.ErrorCode != "model_rate_limit_exceeded" || dec.RequestedModel != "gpt-image-2" {
			t.Fatalf("key[%d] gpt-image-2 after openai/gpt-image-2 = %+v, want 429 model_rate_limit_exceeded requestedModel=gpt-image-2", idx, dec)
		}
	}
}

func TestStage4EndpointPatternMaxLength(t *testing.T) {
	t.Parallel()

	ok256 := "/" + strings.Repeat("a", MaxEndpointPatternLength-1)
	tooLong257 := "/" + strings.Repeat("a", MaxEndpointPatternLength)

	if norm, isPrefix, err := normalizeEndpointPattern(ok256); err != nil || isPrefix || norm != ok256 {
		t.Fatalf("normalizeEndpointPattern(256) = (%q, %v, %v), want (%q, false, nil)", norm, isPrefix, err, ok256)
	}
	if _, _, err := normalizeEndpointPattern(tooLong257); err == nil {
		t.Fatalf("normalizeEndpointPattern(257) succeeded, want error")
	}

	now := time.UnixMilli(1_700_100_000_000)
	store := NewPolicyStore(nil, WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))

	makeSnap := func(ep string, perKey bool) PolicySnapshot {
		snap := PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-ep-len",
			Revision:       1,
			GeneratedAtMs:  now.UnixMilli(),
			ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
			Keys: []PolicyKeyEntry{{
				KeyID:     "key-ep-len",
				KeyDigest: HashAPIKey("sk-ep-len"),
				Lifecycle: KeyLifecycleActive,
			}},
		}
		if perKey {
			snap.Keys[0].EndpointAccess = &KeyEndpointAccessSpec{
				PolicyID:       testPolicyID1,
				PolicyRevision: 1,
				RuleID:         testRuleID1,
				Mode:           EndpointAccessModeAllowlist,
				Endpoints:      []string{ep},
			}
		} else {
			snap.GlobalAccess = &GlobalAccessLimits{
				EndpointAccess: &EndpointAccessSpec{
					RuleID:    testRuleID1,
					Mode:      EndpointAccessModeAllowlist,
					Endpoints: []string{ep},
				},
			}
		}
		return snap
	}

	if err := store.Apply(makeSnap(ok256, false)); err != nil {
		t.Fatalf("global 256-byte endpoint failed: %v", err)
	}
	if err := store.Apply(makeSnap(ok256, true)); err != nil {
		t.Fatalf("per-key 256-byte endpoint failed: %v", err)
	}
	if err := store.Apply(makeSnap(tooLong257, false)); err == nil {
		t.Fatal("global 257-byte endpoint succeeded, want error")
	}
	if err := store.Apply(makeSnap(tooLong257, true)); err == nil {
		t.Fatal("per-key 257-byte endpoint succeeded, want error")
	}
}

func TestStage4PolicySnapshotV3JSONTagAlignment(t *testing.T) {
	t.Parallel()

	checkRaw := func(name string, v any, want string) {
		t.Helper()
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("%s marshal: %v", name, err)
		}
		if string(b) != want {
			t.Fatalf("%s JSON = %s, want %s", name, string(b), want)
		}
	}

	checkRaw("PolicySnapshotUsageWatermark", PolicySnapshotUsageWatermark{
		State: "fresh",
	}, `{"state":"fresh","evaluatedAtMs":0}`)

	checkRaw("KeyIPAccessSpec", KeyIPAccessSpec{
		RuleID: testRuleID1,
		Mode:   IPAccessModeAllowlist,
		CIDRs:  []string{"10.0.0.0/8"},
	}, `{"policyId":"","policyRevision":0,"ruleId":"11111111111111111111111111111111","mode":"allowlist","cidrs":["10.0.0.0/8"]}`)

	checkRaw("KeyEndpointAccessSpec", KeyEndpointAccessSpec{
		RuleID: testRuleID1,
		Mode:   EndpointAccessModeAllowlist,
	}, `{"policyId":"","policyRevision":0,"ruleId":"11111111111111111111111111111111","mode":"allowlist"}`)

	checkRaw("KeyRequestQuotaSpec", KeyRequestQuotaSpec{}, `{"policyId":"","policyRevision":0,"rules":null}`)

	checkRaw("KeySoftQuotaSpec", KeySoftQuotaSpec{}, `{"policyId":"","policyRevision":0}`)

	checkRaw("SoftQuotaHoldSpec", SoftQuotaHoldSpec{
		RuleID:         testRuleID1,
		Metric:         QuotaMetricToken,
		State:          SoftQuotaStateCoverageBlocked,
		Reason:         "",
		CoverageStatus: CoverageStatusUnavailable,
		Limit:          100,
	}, `{"ruleId":"11111111111111111111111111111111","metric":"token","state":"coverage_blocked","reason":"","coverageStatus":"unavailable","limit":100}`)

	checkRaw("KeyModelAccessSpec", KeyModelAccessSpec{
		RuleID: testRuleID1,
		Mode:   ModelAccessModeAllowlist,
		Models: []string{"gpt-4o"},
	}, `{"policyId":"","policyRevision":0,"ruleId":"11111111111111111111111111111111","mode":"allowlist","models":["gpt-4o"],"denyReservedPrefixes":false}`)
}

func TestStage4SpecialUngovernedSubPathEnforcement(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_700_100_000_000)
	keyDeny := "sk-special-subpath-deny"
	store := NewPolicyStore(nil, WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-special-subpaths",
		Revision:       1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		GlobalAccess: &GlobalAccessLimits{
			EndpointAccess: &EndpointAccessSpec{
				RuleID:                     testRuleID1,
				Mode:                       EndpointAccessModeDenylist,
				DenyUngovernedSpecialPaths: true,
			},
		},
		Keys: []PolicyKeyEntry{{
			KeyID:     "key-special-subpaths",
			KeyDigest: HashAPIKey(keyDeny),
			Lifecycle: KeyLifecycleActive,
		}},
	}); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	deniedPaths := []string{
		"/v1/alpha/search",
		"/v1/alpha/search/sub",
		"/backend-api/codex/alpha/search",
		"/backend-api/codex/alpha/search/foo",
		"/v1/live",
		"/v1/live/123",
		"/v1/tunnel",
		"/v1/tunnel/x",
		"/v1/decisions",
		"/v1/decisions/y",
		"/v1/realtime",
		"/v1/realtime/session",
		"/muse-code",
		"/muse-code/chat",
		"/v1beta/interactions",
		"/v1/videos",
		"/v1/videos/generations",
		"/openai/v1/videos",
		"/openai/v1/videos/vid_1",
		"/v1/files",
		"/v1/files/file_1",
		// Unclassified unknown routes also fail closed when denyUngovernedSpecialPaths=true.
		"/v1/live-other",
		"/v1/decisions-archive",
	}
	for _, path := range deniedPaths {
		req := httptest.NewRequest(http.MethodPost, path, nil)
		req.Header.Set("Authorization", "Bearer "+keyDeny)
		dec := store.EvaluateRequest(req)
		if dec.Allowed || dec.StatusCode != http.StatusForbidden || dec.ErrorCode != "global_endpoint_denied" {
			t.Fatalf("path %q decision = %+v, want 403 global_endpoint_denied", path, dec)
		}
	}

	// Non-matching sibling paths are not misclassified as special ungoverned paths.
	if isSpecialUngovernedPath("/v1/live-other") || isSpecialUngovernedPath("/v1/decisions-archive") {
		t.Fatalf("sibling paths must not match isSpecialUngovernedPath prefix checks")
	}

	allowedPaths := []string{
		"/v1/chat/completions",
		"/v1/messages",
		"/v1/embeddings",
	}
	for _, path := range allowedPaths {
		req := httptest.NewRequest(http.MethodPost, path, nil)
		req.Header.Set("Authorization", "Bearer "+keyDeny)
		dec := store.EvaluateRequest(req)
		if !dec.Allowed {
			t.Fatalf("path %q decision = %+v, want allowed", path, dec)
		}
		if dec.Release != nil {
			dec.Release()
		}
	}
}

func TestStage4RejectionPathsConsumeZeroTrafficTokens(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_700_100_000_000)
	keyActive := "sk-zero-tok-active"
	keyPaused := "sk-zero-tok-paused"
	keySoft := "sk-zero-tok-soft"
	keyHard := "sk-zero-tok-hard"
	clientIP := "198.51.100.44"

	store := NewPolicyStore(nil, WithPolicyClock(func() time.Time { return now }), WithPolicyFailClosedOnUnknown(true))
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-zero-tok",
		Revision:       1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		GlobalTraffic: &GlobalTrafficLimits{
			GlobalRPM:   10,
			GlobalBurst: 2,
			GlobalRPS:   10,
			IPRPM:       10,
			IPBurst:     2,
			IPRPS:       10,
		},
		Keys: []PolicyKeyEntry{
			{
				KeyID:     "key-zero-active",
				KeyDigest: HashAPIKey(keyActive),
				Lifecycle: KeyLifecycleActive,
				ModelAccess: &KeyModelAccessSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: 1,
					RuleID:         testRuleID1,
					Mode:           ModelAccessModeAllowlist,
					Models:         []string{"gpt-4o"},
				},
				Traffic: &KeyTrafficLimits{
					PolicyID:            testPolicyID1,
					PolicyRevision:      1,
					RPM:                 10,
					Burst:               2,
					RPS:                 10,
					RPSBurst:            2,
					MaxRequestBodyBytes: 128,
					ModelLimits: []ModelTrafficSpec{{
						RuleID:   testRuleID2,
						Model:    "gpt-4o",
						RPM:      10,
						Burst:    1,
						RPS:      10,
						RPSBurst: 1,
					}},
				},
			},
			{
				KeyID:     "key-zero-paused",
				KeyDigest: HashAPIKey(keyPaused),
				Lifecycle: KeyLifecyclePaused,
			},
			{
				KeyID:     "key-zero-soft",
				KeyDigest: HashAPIKey(keySoft),
				Lifecycle: KeyLifecycleActive,
				SoftQuota: &KeySoftQuotaSpec{
					PolicyID:       testPolicyID1,
					PolicyRevision: 1,
					Holds: []SoftQuotaHoldSpec{{
						RuleID:         testRuleID3,
						Metric:         QuotaMetricToken,
						ModelSelector:  "gpt-4o",
						State:          SoftQuotaStateBlocked,
						CoverageStatus: CoverageStatusComplete,
						Limit:          100,
						Used:           120,
						Reason:         "soft_quota_exceeded",
					}},
				},
			},
			{
				KeyID:     "key-zero-hard",
				KeyDigest: HashAPIKey(keyHard),
				Lifecycle: KeyLifecycleActive,
				RequestQuota: &KeyRequestQuotaSpec{
					PolicyID:       testPolicyID2,
					PolicyRevision: 1,
					Rules: []KeyRequestQuotaRule{{
						RuleID:        testRuleID4,
						Enforcement:   QuotaEnforcementHard,
						Durability:    QuotaDurabilityRuntimeLocal,
						ModelSelector: "gpt-4o",
						Limit:         1,
						Window:        QuotaWindowSpec{Kind: QuotaWindowKindRolling, DurationMs: 60_000},
					}},
				},
			},
		},
	}); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	mkReq := func(key, model string) *http.Request {
		body, _ := json.Marshal(map[string]string{"model": model})
		r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(string(body)))
		r.RemoteAddr = clientIP + ":50000"
		if key != "" {
			r.Header.Set("Authorization", "Bearer "+key)
		}
		return r
	}

	// 1. Consume 1 of 2 Global/IP tokens via keyHard on gpt-4o (leaving Global=1, IP=1, keyHard quota=0).
	if dec := store.EvaluateRequest(mkReq(keyHard, "gpt-4o")); !dec.Allowed {
		t.Fatalf("keyHard req1 = %+v, want allowed", dec)
	} else if dec.Release != nil {
		dec.Release()
	}

	// 2. Repeatedly fire ALL rejection paths from the exact same clientIP:
	//    - 401 client_key_unknown
	//    - 403 client_key_paused
	//    - 403 model_not_allowed
	//    - 429 soft_quota_exceeded
	//    - 429 quota_exceeded (hard quota on keyHard)
	for range 5 {
		if d := store.EvaluateRequest(mkReq("sk-unknown-probe", "gpt-4o")); d.Allowed || d.ErrorCode != "client_key_unknown" {
			t.Fatalf("unknown key = %+v, want client_key_unknown", d)
		}
		if d := store.EvaluateRequest(mkReq(keyPaused, "gpt-4o")); d.Allowed || d.ErrorCode != "client_key_paused" {
			t.Fatalf("paused key = %+v, want client_key_paused", d)
		}
		if d := store.EvaluateRequest(mkReq(keyActive, "claude-sonnet-4")); d.Allowed || d.ErrorCode != "model_not_allowed" {
			t.Fatalf("disallowed model = %+v, want model_not_allowed", d)
		}
		if d := store.EvaluateRequest(mkReq(keySoft, "gpt-4o")); d.Allowed || d.ErrorCode != "soft_quota_exceeded" {
			t.Fatalf("soft quota hold = %+v, want soft_quota_exceeded", d)
		}
		if d := store.EvaluateRequest(mkReq(keyHard, "gpt-4o")); d.Allowed || d.ErrorCode != "quota_exceeded" {
			t.Fatalf("hard quota exceeded = %+v, want quota_exceeded", d)
		}
		bigBody := `{"model":"` + strings.Repeat("a", 200) + `"}`
		bigReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(bigBody))
		bigReq.RemoteAddr = clientIP + ":50000"
		bigReq.Header.Set("Authorization", "Bearer "+keyActive)
		if d := store.EvaluateRequest(bigReq); d.Allowed || d.ErrorCode != "request_body_too_large" {
			t.Fatalf("oversized body = %+v, want request_body_too_large", d)
		}
	}

	// 3. keyActive must STILL have its remaining Global=1, IP=1, KeyBurst=2, ModelBurst=1 intact!
	if dec := store.EvaluateRequest(mkReq(keyActive, "gpt-4o")); !dec.Allowed {
		t.Fatalf("keyActive gpt-4o after rejections = %+v, want allowed (0 tokens consumed by rejections)", dec)
	} else if dec.Release != nil {
		dec.Release()
	}
}
