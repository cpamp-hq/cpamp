package ingress

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type decodedPolicyError struct {
	Error struct {
		Code           string `json:"code"`
		Message        string `json:"message"`
		RuleID         string `json:"ruleId"`
		PolicyRevision int64  `json:"policyRevision"`
	} `json:"error"`
}

func decodePolicyErrorResponse(t *testing.T, body io.Reader) decodedPolicyError {
	t.Helper()
	var out decodedPolicyError
	if err := json.NewDecoder(body).Decode(&out); err != nil {
		t.Fatalf("decode policy error response: %v", err)
	}
	return out
}

func newTestGatewayHandler(t *testing.T, gatewayHandler http.Handler, store *PolicyStore) (*Handler, *httptest.Server) {
	t.Helper()
	gateway := httptest.NewServer(gatewayHandler)
	t.Cleanup(gateway.Close)
	manager := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(manager.Close)

	managerURL, err := url.Parse(manager.URL)
	if err != nil {
		t.Fatalf("parse manager url: %v", err)
	}
	gatewayURL, err := url.Parse(gateway.URL)
	if err != nil {
		t.Fatalf("parse gateway url: %v", err)
	}
	h := NewHandler(NewTransitionalClassifier(), managerURL, gatewayURL, log.New(io.Discard, "", 0))
	h.EnablePolicyStore(store)
	return h, gateway
}

func TestDecodePolicySnapshotWithTrafficLimitsAndStrictUnknownFields(t *testing.T) {
	t.Parallel()

	digest := HashAPIKey("sk-stage2-contract")
	stage2JSON := fmt.Sprintf(`{
		"schemaVersion": 1,
		"installationId": "inst-stage2",
		"generation": "gen-1",
		"revision": 4,
		"generatedAtMs": 1700000000000,
		"expiresAtMs": 1700000060000,
		"globalTraffic": {
			"maxConcurrentRequests": 128,
			"maxRequestBodyBytes": 2097152,
			"invalidKeyRpm": 30,
			"invalidKeyBurst": 5
		},
		"keys": [
			{
				"keyId": "key-canonical-1",
				"keyDigest": %q,
				"lifecycle": "active",
				"expiresAtMs": 0,
				"traffic": {
					"policyId": "0123456789abcdef0123456789abcdef",
					"policyRevision": 7,
					"rpm": 60,
					"burst": 10,
					"maxConcurrent": 4,
					"maxRequestBodyBytes": 1048576,
					"rpmRuleId": "11111111111111111111111111111111",
					"concurrencyRuleId": "22222222222222222222222222222222",
					"bodySizeRuleId": "33333333333333333333333333333333"
				}
			}
		]
	}`, digest)

	snap, err := DecodePolicySnapshot(strings.NewReader(stage2JSON))
	if err != nil {
		t.Fatalf("DecodePolicySnapshot(stage2) failed: %v", err)
	}
	if snap.GlobalTraffic == nil ||
		snap.GlobalTraffic.MaxConcurrentRequests != 128 ||
		snap.GlobalTraffic.MaxRequestBodyBytes != 2097152 ||
		snap.GlobalTraffic.InvalidKeyRPM != 30 ||
		snap.GlobalTraffic.InvalidKeyBurst != 5 {
		t.Fatalf("unexpected GlobalTraffic: %+v", snap.GlobalTraffic)
	}
	if len(snap.Keys) != 1 || snap.Keys[0].Traffic == nil {
		t.Fatalf("expected 1 key with traffic limits, got %+v", snap.Keys)
	}
	kt := snap.Keys[0].Traffic
	if kt.PolicyID != "0123456789abcdef0123456789abcdef" ||
		kt.PolicyRevision != 7 ||
		kt.RPM != 60 ||
		kt.Burst != 10 ||
		kt.MaxConcurrent != 4 ||
		kt.MaxRequestBodyBytes != 1048576 ||
		kt.RPMRuleID != "11111111111111111111111111111111" ||
		kt.ConcurrencyRuleID != "22222222222222222222222222222222" ||
		kt.BodySizeRuleID != "33333333333333333333333333333333" {
		t.Fatalf("unexpected KeyTrafficLimits: %+v", kt)
	}

	// Stage 1 compatibility: omitting globalTraffic and traffic decodes cleanly and omits them on re-encode.
	stage1JSON := fmt.Sprintf(`{
		"schemaVersion": 1,
		"installationId": "inst-stage1",
		"revision": 1,
		"generatedAtMs": 1700000000000,
		"expiresAtMs": 1700000060000,
		"keys": [
			{"keyId": "k1", "keyDigest": %q, "lifecycle": "active", "expiresAtMs": 0}
		]
	}`, digest)
	s1, err := DecodePolicySnapshot(strings.NewReader(stage1JSON))
	if err != nil {
		t.Fatalf("DecodePolicySnapshot(stage1) failed: %v", err)
	}
	if s1.GlobalTraffic != nil || s1.Keys[0].Traffic != nil {
		t.Fatalf("expected nil traffic fields for stage1 snapshot: global=%+v key=%+v", s1.GlobalTraffic, s1.Keys[0].Traffic)
	}
	encoded, err := json.Marshal(s1)
	if err != nil {
		t.Fatalf("marshal stage1 snapshot: %v", err)
	}
	if strings.Contains(string(encoded), "globalTraffic") || strings.Contains(string(encoded), `"traffic"`) {
		t.Fatalf("expected empty traffic fields omitted from JSON, got %s", string(encoded))
	}

	// Unknown fields inside globalTraffic or traffic must be rejected.
	unknownCases := []string{
		`{"schemaVersion":1,"installationId":"i","revision":1,"generatedAtMs":1,"expiresAtMs":2,"globalTraffic":{"unknown":1},"keys":[]}`,
		fmt.Sprintf(`{"schemaVersion":1,"installationId":"i","revision":1,"generatedAtMs":1,"expiresAtMs":2,"keys":[{"keyId":"k1","keyDigest":%q,"lifecycle":"active","expiresAtMs":0,"traffic":{"unknown":1}}]}`, digest),
	}
	for i, raw := range unknownCases {
		if _, err := DecodePolicySnapshot(strings.NewReader(raw)); err == nil {
			t.Fatalf("case %d: expected unknown field to be rejected", i)
		}
	}
}

func TestPolicyStoreApplyTrafficValidationAndImmutability(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_700_000_010_000)
	digest := HashAPIKey("sk-validate")
	makeBase := func() PolicySnapshot {
		return PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-val",
			Revision:       1,
			GeneratedAtMs:  1_700_000_000_000,
			ExpiresAtMs:    1_700_000_060_000,
			Keys: []PolicyKeyEntry{
				{KeyID: "k-val", KeyDigest: digest, Lifecycle: KeyLifecycleActive},
			},
		}
	}

	invalidCases := []struct {
		name   string
		mutate func(*PolicySnapshot)
	}{
		{"negative global maxConcurrent", func(s *PolicySnapshot) { s.GlobalTraffic = &GlobalTrafficLimits{MaxConcurrentRequests: -1} }},
		{"negative global maxBody", func(s *PolicySnapshot) { s.GlobalTraffic = &GlobalTrafficLimits{MaxRequestBodyBytes: -1} }},
		{"global maxBody > 512 MiB", func(s *PolicySnapshot) {
			s.GlobalTraffic = &GlobalTrafficLimits{MaxRequestBodyBytes: MaxRequestBodyBytesLimit + 1}
		}},
		{"negative invalidKeyRpm", func(s *PolicySnapshot) { s.GlobalTraffic = &GlobalTrafficLimits{InvalidKeyRPM: -1} }},
		{"negative invalidKeyBurst", func(s *PolicySnapshot) { s.GlobalTraffic = &GlobalTrafficLimits{InvalidKeyBurst: -1} }},
		{"invalidKeyBurst without invalidKeyRpm", func(s *PolicySnapshot) { s.GlobalTraffic = &GlobalTrafficLimits{InvalidKeyBurst: 5} }},
		{"negative key policyRevision", func(s *PolicySnapshot) { s.Keys[0].Traffic = &KeyTrafficLimits{PolicyRevision: -1} }},
		{"negative key rpm", func(s *PolicySnapshot) { s.Keys[0].Traffic = &KeyTrafficLimits{RPM: -1} }},
		{"negative key burst", func(s *PolicySnapshot) { s.Keys[0].Traffic = &KeyTrafficLimits{Burst: -1} }},
		{"key burst without rpm", func(s *PolicySnapshot) { s.Keys[0].Traffic = &KeyTrafficLimits{Burst: 3} }},
		{"negative key maxConcurrent", func(s *PolicySnapshot) { s.Keys[0].Traffic = &KeyTrafficLimits{MaxConcurrent: -1} }},
		{"negative key maxBody", func(s *PolicySnapshot) { s.Keys[0].Traffic = &KeyTrafficLimits{MaxRequestBodyBytes: -1} }},
		{"key maxBody > 512 MiB", func(s *PolicySnapshot) {
			s.Keys[0].Traffic = &KeyTrafficLimits{MaxRequestBodyBytes: MaxRequestBodyBytesLimit + 1}
		}},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			store := NewPolicyStore(nil)
			store.now = func() time.Time { return now }
			snap := makeBase()
			tc.mutate(&snap)
			if err := store.Apply(snap); err == nil {
				t.Fatalf("Apply(%s) succeeded, want error", tc.name)
			}
		})
	}

	// Boundary: exactly 512 MiB is valid, and deep-copy immutability protects stored snapshot.
	store := NewPolicyStore(nil)
	store.now = func() time.Time { return now }
	snap := makeBase()
	gt := &GlobalTrafficLimits{
		MaxConcurrentRequests: 50,
		MaxRequestBodyBytes:   MaxRequestBodyBytesLimit,
		InvalidKeyRPM:         20,
		InvalidKeyBurst:       5,
	}
	kt := &KeyTrafficLimits{
		PolicyID:            "pol-1",
		PolicyRevision:      2,
		RPM:                 60,
		Burst:               10,
		MaxConcurrent:       4,
		MaxRequestBodyBytes: MaxRequestBodyBytesLimit,
		RPMRuleID:           "rule-rpm",
	}
	snap.GlobalTraffic = gt
	snap.Keys[0].Traffic = kt
	if err := store.Apply(snap); err != nil {
		t.Fatalf("Apply valid boundary snapshot failed: %v", err)
	}

	// Mutating caller pointers after Apply must not affect stored snapshot.
	gt.MaxConcurrentRequests = 999
	kt.RPM = 9999

	got, ok := store.Snapshot()
	if !ok {
		t.Fatal("expected snapshot to be loaded")
	}
	if got.GlobalTraffic == nil || got.GlobalTraffic.MaxConcurrentRequests != 50 {
		t.Fatalf("stored GlobalTraffic mutated after Apply: %+v", got.GlobalTraffic)
	}
	if got.Keys[0].Traffic == nil || got.Keys[0].Traffic.RPM != 60 {
		t.Fatalf("stored KeyTraffic mutated after Apply: %+v", got.Keys[0].Traffic)
	}

	// Mutating Snapshot() return value must not affect subsequent Snapshot() reads.
	got.GlobalTraffic.MaxConcurrentRequests = 1234
	got.Keys[0].Traffic.RPM = 4321
	got2, _ := store.Snapshot()
	if got2.GlobalTraffic.MaxConcurrentRequests != 50 || got2.Keys[0].Traffic.RPM != 60 {
		t.Fatalf("Snapshot() did not deep copy traffic structs: global=%+v key=%+v", got2.GlobalTraffic, got2.Keys[0].Traffic)
	}

	// All-zero traffic structs are normalized to nil so omitempty omits them in JSON.
	zeroSnap := makeBase()
	zeroSnap.Revision = 2
	zeroSnap.GlobalTraffic = &GlobalTrafficLimits{}
	zeroSnap.Keys[0].Traffic = &KeyTrafficLimits{}
	if err := store.Apply(zeroSnap); err != nil {
		t.Fatalf("Apply zero traffic snapshot failed: %v", err)
	}
	gotZero, _ := store.Snapshot()
	if gotZero.GlobalTraffic != nil || gotZero.Keys[0].Traffic != nil {
		t.Fatalf("expected all-zero traffic structs normalized to nil: global=%+v key=%+v", gotZero.GlobalTraffic, gotZero.Keys[0].Traffic)
	}
}

func TestPolicyStoreDefaultGlobalTrafficStrictMerge(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_700_000_010_000)
	store := NewPolicyStore(nil,
		WithPolicyFailClosedOnUnknown(true),
		WithDefaultGlobalTraffic(GlobalTrafficLimits{
			MaxConcurrentRequests: 5,
			MaxRequestBodyBytes:   1000,
			InvalidKeyRPM:         30,
			InvalidKeyBurst:       2,
		}),
	)
	store.now = func() time.Time { return now }

	// Snapshot sets stricter maxConcurrent (2 < 5), looser body (5000 > 1000), stricter invalidKeyRpm (10 < 30, default burst 10 vs default 2 -> burst 2 wins).
	snap := PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-merge",
		Revision:       1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(60 * time.Second).UnixMilli(),
		GlobalTraffic: &GlobalTrafficLimits{
			MaxConcurrentRequests: 2,
			MaxRequestBodyBytes:   5000,
			InvalidKeyRPM:         10,
		},
		Keys: []PolicyKeyEntry{
			{KeyID: "k1", KeyDigest: HashAPIKey("sk-1"), Lifecycle: KeyLifecycleActive},
		},
	}
	if err := store.Apply(snap); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	// Body limit: default 1000 is stricter than snapshot 5000 -> 1001 rejected with 413.
	reqOver := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(make([]byte, 1001)))
	reqOver.Header.Set("Authorization", "Bearer sk-1")
	dec := store.EvaluateRequest(reqOver)
	if dec.Allowed || dec.StatusCode != http.StatusRequestEntityTooLarge || dec.ErrorCode != "request_body_too_large" {
		t.Fatalf("expected merged global body cap 1000 to reject 1001B, got %+v", dec)
	}

	// Concurrency: snapshot 2 is stricter than default 5.
	req1 := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	req1.Header.Set("Authorization", "Bearer sk-1")
	d1 := store.EvaluateRequest(req1)
	d2 := store.EvaluateRequest(req1)
	d3 := store.EvaluateRequest(req1)
	if !d1.Allowed || !d2.Allowed {
		t.Fatalf("expected first 2 requests admitted: d1=%+v d2=%+v", d1, d2)
	}
	if d3.Allowed || d3.StatusCode != http.StatusServiceUnavailable || d3.ErrorCode != "global_concurrency_limit_exceeded" {
		t.Fatalf("expected 3rd concurrent request rejected with 503, got %+v", d3)
	}
	d1.Release()
	d2.Release()

	// Invalid key burst: merged burst = min(default 2, snapshot effective 10) = 2; rpm = 10 -> 3rd attempt gets 429 with Retry-After=6.
	badReq := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	badReq.RemoteAddr = "198.51.100.20:12345"
	badReq.Header.Set("Authorization", "Bearer sk-unknown")
	if d := store.EvaluateRequest(badReq); d.StatusCode != http.StatusUnauthorized {
		t.Fatalf("attempt 1 status = %d, want 401", d.StatusCode)
	}
	if d := store.EvaluateRequest(badReq); d.StatusCode != http.StatusUnauthorized {
		t.Fatalf("attempt 2 status = %d, want 401", d.StatusCode)
	}
	dLimited := store.EvaluateRequest(badReq)
	if dLimited.StatusCode != http.StatusTooManyRequests || dLimited.ErrorCode != "invalid_key_rate_limited" || dLimited.RetryAfterSeconds != 6 {
		t.Fatalf("attempt 3 decision = %+v, want 429 invalid_key_rate_limited Retry-After=6", dLimited)
	}
}

func TestTrafficLimiterPerKeyRPMBurstAndTimeRecovery(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_700_000_010_000)
	store := NewPolicyStore(nil, WithPolicyFailClosedOnUnknown(true))
	store.now = func() time.Time { return now }

	keySecret := "sk-rpm-test"
	snap := PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-rpm",
		Revision:       1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{
			{
				KeyID:     "key-rpm-1",
				KeyDigest: HashAPIKey(keySecret),
				Lifecycle: KeyLifecycleActive,
				Traffic: &KeyTrafficLimits{
					PolicyID:       "pol-rpm",
					PolicyRevision: 9,
					RPM:            60, // 1 token per second
					Burst:          3,
					RPMRuleID:      "rule-rpm-1",
				},
			},
		},
	}
	if err := store.Apply(snap); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	var gatewayHits atomic.Int32
	handler, _ := newTestGatewayHandler(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		gatewayHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}), store)

	send := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		req.Header.Set("Authorization", "Bearer "+keySecret)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	// First 3 requests consume the burst cleanly.
	for i := range 3 {
		rec := send()
		if rec.Code != http.StatusOK {
			t.Fatalf("burst request %d status = %d, want 200", i+1, rec.Code)
		}
	}
	if gatewayHits.Load() != 3 {
		t.Fatalf("gatewayHits = %d, want 3", gatewayHits.Load())
	}

	// 4th request at same instant is denied with 429, Retry-After >= 1, ruleId, policyRevision, and zero upstream call.
	rec4 := send()
	if rec4.Code != http.StatusTooManyRequests {
		t.Fatalf("4th request status = %d, want 429", rec4.Code)
	}
	retryAfter, err := strconv.Atoi(rec4.Header().Get("Retry-After"))
	if err != nil || retryAfter != 1 {
		t.Fatalf("Retry-After = %q, want 1", rec4.Header().Get("Retry-After"))
	}
	errBody := decodePolicyErrorResponse(t, rec4.Body)
	if errBody.Error.Code != "rate_limit_exceeded" || errBody.Error.RuleID != "rule-rpm-1" || errBody.Error.PolicyRevision != 9 {
		t.Fatalf("unexpected 429 body: %+v", errBody)
	}
	if gatewayHits.Load() != 3 {
		t.Fatalf("denied request reached upstream: gatewayHits=%d", gatewayHits.Load())
	}

	// After 500ms only 0.5 tokens refilled -> still denied.
	now = now.Add(500 * time.Millisecond)
	if rec := send(); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("request at +500ms status = %d, want 429", rec.Code)
	}

	// After another 500ms (total +1s) 1 token is available -> allowed, then immediately exhausted again.
	now = now.Add(500 * time.Millisecond)
	if rec := send(); rec.Code != http.StatusOK {
		t.Fatalf("request at +1s status = %d, want 200", rec.Code)
	}
	if rec := send(); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("second request at +1s status = %d, want 429", rec.Code)
	}

	// Dynamic config adjustment: tighten burst from 3 -> 1 and loosen back to 4 without negative balance.
	now = now.Add(10 * time.Second) // bucket refills to 3
	snap.Revision = 2
	snap.Keys[0].Traffic = &KeyTrafficLimits{
		PolicyID:       "pol-rpm",
		PolicyRevision: 10,
		RPM:            60,
		Burst:          1,
		RPMRuleID:      "rule-rpm-1",
	}
	if err := store.Apply(snap); err != nil {
		t.Fatalf("Apply tightened snapshot failed: %v", err)
	}
	if rec := send(); rec.Code != http.StatusOK {
		t.Fatalf("tightened burst=1 first request status = %d, want 200", rec.Code)
	}
	if rec := send(); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("tightened burst=1 second request status = %d, want 429", rec.Code)
	}

	// Loosening burst while tokens == 0 does not grant instant free tokens; refills smoothly over time.
	snap.Revision = 3
	snap.Keys[0].Traffic = &KeyTrafficLimits{
		PolicyID:       "pol-rpm",
		PolicyRevision: 11,
		RPM:            60,
		Burst:          4,
		RPMRuleID:      "rule-rpm-1",
	}
	if err := store.Apply(snap); err != nil {
		t.Fatalf("Apply loosened snapshot failed: %v", err)
	}
	if rec := send(); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("loosened burst while empty should stay 429 immediately, got %d", rec.Code)
	}
	now = now.Add(4 * time.Second)
	for i := range 4 {
		if rec := send(); rec.Code != http.StatusOK {
			t.Fatalf("refilled loosened burst request %d status = %d, want 200", i+1, rec.Code)
		}
	}
	if rec := send(); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("5th request after burst=4 refill status = %d, want 429", rec.Code)
	}

	// Default burst (burst == 0) uses max(1, rpm).
	defaultBurstSecret := "sk-default-burst"
	snap.Revision = 4
	snap.Keys = append(snap.Keys, PolicyKeyEntry{
		KeyID:     "key-default-burst",
		KeyDigest: HashAPIKey(defaultBurstSecret),
		Lifecycle: KeyLifecycleActive,
		Traffic: &KeyTrafficLimits{
			PolicyID:       "pol-default-burst",
			PolicyRevision: 1,
			RPM:            2,
			Burst:          0,
			RPMRuleID:      "rule-default-burst",
		},
	})
	if err := store.Apply(snap); err != nil {
		t.Fatalf("Apply default-burst snapshot failed: %v", err)
	}
	for i := range 2 {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		req.Header.Set("Authorization", "Bearer "+defaultBurstSecret)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("default-burst request %d status = %d, want 200", i+1, rec.Code)
		}
	}
	reqOverDefault := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	reqOverDefault.Header.Set("Authorization", "Bearer "+defaultBurstSecret)
	recOverDefault := httptest.NewRecorder()
	handler.ServeHTTP(recOverDefault, reqOverDefault)
	if recOverDefault.Code != http.StatusTooManyRequests {
		t.Fatalf("default-burst 3rd request status = %d, want 429", recOverDefault.Code)
	}

	// Removing keys from snapshot prunes their tracked buckets cleanly.
	if diag := store.Diagnostics(); diag.TrackedKeys != 2 || diag.RejectedRateLimit != 7 {
		t.Fatalf("unexpected diagnostics before prune: %+v", diag)
	}
	snap.Revision = 5
	snap.Keys = nil
	if err := store.Apply(snap); err != nil {
		t.Fatalf("Apply empty snapshot failed: %v", err)
	}
	if diag := store.Diagnostics(); diag.TrackedKeys != 0 {
		t.Fatalf("expected deleted key buckets pruned, trackedKeys=%d", diag.TrackedKeys)
	}
}

func TestTrafficLimiterInPlaceRotatePreservesRPMBucket(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_700_000_010_000)
	store := NewPolicyStore(nil, WithPolicyFailClosedOnUnknown(true))
	store.now = func() time.Time { return now }

	oldSecret := "sk-rotate-old"
	newSecret := "sk-rotate-new"
	traffic := &KeyTrafficLimits{
		PolicyID:       "pol-rot",
		PolicyRevision: 3,
		RPM:            30, // 0.5 tokens/sec -> Retry-After 2s
		Burst:          2,
		RPMRuleID:      "rule-rot-rpm",
	}

	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-rot",
		Revision:       1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{
			{KeyID: "canonical-key-42", KeyDigest: HashAPIKey(oldSecret), Lifecycle: KeyLifecycleActive, Traffic: traffic},
		},
	}); err != nil {
		t.Fatalf("Apply rev1 failed: %v", err)
	}

	// Exhaust burst using old secret.
	for i := range 2 {
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		req.Header.Set("Authorization", "Bearer "+oldSecret)
		dec := store.EvaluateRequest(req)
		if !dec.Allowed {
			t.Fatalf("old secret request %d denied unexpectedly: %+v", i+1, dec)
		}
		dec.Release()
	}

	// In-place rotate: same canonical KeyID, new KeyDigest, old digest revoked.
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-rot",
		Revision:       2,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{
			{KeyID: "canonical-key-42", KeyDigest: HashAPIKey(newSecret), Lifecycle: KeyLifecycleActive, Traffic: traffic},
			{KeyID: "canonical-key-42", KeyDigest: HashAPIKey(oldSecret), Lifecycle: KeyLifecycleRevoked},
		},
	}); err != nil {
		t.Fatalf("Apply rev2 failed: %v", err)
	}

	// New secret shares the same canonical KeyID bucket and is still rate-limited at the same timestamp.
	reqNew := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	reqNew.Header.Set("Authorization", "Bearer "+newSecret)
	decNew := store.EvaluateRequest(reqNew)
	if decNew.Allowed || decNew.StatusCode != http.StatusTooManyRequests || decNew.ErrorCode != "rate_limit_exceeded" || decNew.RetryAfterSeconds != 2 {
		t.Fatalf("rotated secret did not inherit rate-limit bucket: %+v", decNew)
	}

	// Old secret is rejected as revoked.
	reqOld := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	reqOld.Header.Set("Authorization", "Bearer "+oldSecret)
	if decOld := store.EvaluateRequest(reqOld); decOld.Allowed || decOld.ErrorCode != "client_key_revoked" {
		t.Fatalf("old rotated secret decision = %+v, want client_key_revoked", decOld)
	}

	// After 2 seconds, 1 token refills and the rotated secret succeeds.
	now = now.Add(2 * time.Second)
	decRecovered := store.EvaluateRequest(reqNew)
	if !decRecovered.Allowed || decRecovered.KeyID != "canonical-key-42" {
		t.Fatalf("rotated secret after refill decision = %+v, want allowed", decRecovered)
	}
	decRecovered.Release()
}

func TestTrafficLimiterHTTPAndSSEConcurrencyLimitsAndRelease(t *testing.T) {
	t.Parallel()

	now := time.Now()
	store := NewPolicyStore(nil, WithPolicyFailClosedOnUnknown(true))

	key1 := "sk-conc-key1"
	key2 := "sk-conc-key2"
	key3 := "sk-conc-key3"
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-conc",
		Revision:       1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(2 * time.Minute).UnixMilli(),
		GlobalTraffic: &GlobalTrafficLimits{
			MaxConcurrentRequests: 3,
		},
		Keys: []PolicyKeyEntry{
			{
				KeyID:     "k-conc-1",
				KeyDigest: HashAPIKey(key1),
				Lifecycle: KeyLifecycleActive,
				Traffic: &KeyTrafficLimits{
					PolicyID:          "pol-conc",
					PolicyRevision:    5,
					MaxConcurrent:     2,
					ConcurrencyRuleID: "rule-conc-1",
				},
			},
			{
				KeyID:     "k-conc-2",
				KeyDigest: HashAPIKey(key2),
				Lifecycle: KeyLifecycleActive,
				Traffic: &KeyTrafficLimits{
					PolicyID:          "pol-conc",
					PolicyRevision:    5,
					MaxConcurrent:     2,
					ConcurrencyRuleID: "rule-conc-2",
				},
			},
			{
				KeyID:     "k-conc-3",
				KeyDigest: HashAPIKey(key3),
				Lifecycle: KeyLifecycleActive,
			},
		},
	}); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	var upstreamHits atomic.Int32
	streamStarted := make(chan struct{}, 8)
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "data: open\n\n")
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		streamStarted <- struct{}{}
		<-r.Context().Done()
	})

	handler, _ := newTestGatewayHandler(t, upstream, store)
	ingressSrv := httptest.NewServer(handler)
	defer ingressSrv.Close()

	openSSE := func(secret string) (context.CancelFunc, *http.Response) {
		t.Helper()
		ctx, cancel := context.WithCancel(context.Background())
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, ingressSrv.URL+"/v1/chat/completions", nil)
		if err != nil {
			cancel()
			t.Fatalf("new SSE request: %v", err)
		}
		req.Header.Set("Authorization", "Bearer "+secret)
		res, err := ingressSrv.Client().Do(req)
		if err != nil {
			cancel()
			t.Fatalf("do SSE request: %v", err)
		}
		if res.StatusCode != http.StatusOK {
			cancel()
			_ = res.Body.Close()
			t.Fatalf("openSSE(%s) status = %d, want 200", secret, res.StatusCode)
		}
		// Read first SSE frame to ensure stream is established end-to-end.
		line, err := bufio.NewReader(res.Body).ReadString('\n')
		if err != nil || !strings.Contains(line, "data: open") {
			cancel()
			_ = res.Body.Close()
			t.Fatalf("read first SSE line: %q err=%v", line, err)
		}
		<-streamStarted
		return cancel, res
	}

	// Open 2 long-lived SSE streams for key1 (fills key1's maxConcurrent=2).
	cancel1, res1 := openSSE(key1)
	cancel2, res2 := openSSE(key1)

	if diag := store.Diagnostics(); diag.ActiveInFlight != 2 {
		t.Fatalf("ActiveInFlight = %d, want 2", diag.ActiveInFlight)
	}

	// 3rd request on key1 is rejected with 429 concurrency_limit_exceeded and ZERO upstream calls.
	reqOverKey, _ := http.NewRequest(http.MethodPost, ingressSrv.URL+"/v1/chat/completions", nil)
	reqOverKey.Header.Set("Authorization", "Bearer "+key1)
	resOverKey, err := ingressSrv.Client().Do(reqOverKey)
	if err != nil {
		t.Fatalf("3rd key1 request failed: %v", err)
	}
	errKey := decodePolicyErrorResponse(t, resOverKey.Body)
	_ = resOverKey.Body.Close()
	if resOverKey.StatusCode != http.StatusTooManyRequests ||
		errKey.Error.Code != "concurrency_limit_exceeded" ||
		errKey.Error.RuleID != "rule-conc-1" ||
		errKey.Error.PolicyRevision != 5 {
		t.Fatalf("3rd key1 response = %d %+v, want 429 concurrency_limit_exceeded", resOverKey.StatusCode, errKey)
	}
	if upstreamHits.Load() != 2 {
		t.Fatalf("upstreamHits = %d, want 2 (rejected request must not reach upstream)", upstreamHits.Load())
	}

	// Open 1 SSE stream for key2 -> global in-flight reaches 3/3.
	cancel3, res3 := openSSE(key2)
	if diag := store.Diagnostics(); diag.ActiveInFlight != 3 {
		t.Fatalf("ActiveInFlight = %d, want 3", diag.ActiveInFlight)
	}

	// Request on key3 hits global limit -> 503 global_concurrency_limit_exceeded and ZERO upstream calls.
	reqOverGlobal, _ := http.NewRequest(http.MethodPost, ingressSrv.URL+"/v1/chat/completions", nil)
	reqOverGlobal.Header.Set("Authorization", "Bearer "+key3)
	resOverGlobal, err := ingressSrv.Client().Do(reqOverGlobal)
	if err != nil {
		t.Fatalf("key3 request failed: %v", err)
	}
	errGlobal := decodePolicyErrorResponse(t, resOverGlobal.Body)
	_ = resOverGlobal.Body.Close()
	if resOverGlobal.StatusCode != http.StatusServiceUnavailable || errGlobal.Error.Code != "global_concurrency_limit_exceeded" {
		t.Fatalf("key3 response = %d %+v, want 503 global_concurrency_limit_exceeded", resOverGlobal.StatusCode, errGlobal)
	}
	if upstreamHits.Load() != 3 {
		t.Fatalf("upstreamHits = %d, want 3", upstreamHits.Load())
	}

	// Disconnect one key1 SSE stream; wait for slot release, then verify new key1 SSE stream succeeds.
	cancel1()
	_ = res1.Body.Close()
	waitUntil(t, 2*time.Second, func() bool {
		return store.Diagnostics().ActiveInFlight == 2
	}, "SSE disconnect did not release concurrency slot")

	cancel4, res4 := openSSE(key1)

	// Close all remaining SSE streams and verify ActiveInFlight returns cleanly to 0.
	cancel2()
	_ = res2.Body.Close()
	cancel3()
	_ = res3.Body.Close()
	cancel4()
	_ = res4.Body.Close()

	waitUntil(t, 2*time.Second, func() bool {
		return store.Diagnostics().ActiveInFlight == 0
	}, "closing all SSE streams did not return ActiveInFlight to 0")

	if diag := store.Diagnostics(); diag.RejectedConcurrency != 2 {
		t.Fatalf("RejectedConcurrency = %d, want 2", diag.RejectedConcurrency)
	}
}

func TestTrafficLimiterReleaseIdempotentAndPanicSafe(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_700_000_010_000)
	store := NewPolicyStore(nil, WithPolicyFailClosedOnUnknown(true))
	store.now = func() time.Time { return now }
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-panic",
		Revision:       1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(60 * time.Second).UnixMilli(),
		Keys: []PolicyKeyEntry{
			{
				KeyID:     "k-panic",
				KeyDigest: HashAPIKey("sk-panic"),
				Lifecycle: KeyLifecycleActive,
				Traffic:   &KeyTrafficLimits{MaxConcurrent: 1},
			},
		},
	}); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	// Calling Release multiple times must only decrement once.
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	req.Header.Set("Authorization", "Bearer sk-panic")
	dec := store.EvaluateRequest(req)
	if !dec.Allowed || dec.Release == nil {
		t.Fatalf("expected allowed with release func: %+v", dec)
	}
	dec.Release()
	dec.Release()
	dec.Release()
	if got := store.Diagnostics().ActiveInFlight; got != 0 {
		t.Fatalf("ActiveInFlight after triple Release = %d, want 0", got)
	}

	// Downstream panic inside gateway handler still releases concurrency via defer.
	managerURL, _ := url.Parse("http://127.0.0.1:1")
	gatewayURL, _ := url.Parse("http://127.0.0.1:1")
	h := NewHandler(NewTransitionalClassifier(), managerURL, gatewayURL, log.New(io.Discard, "", 0))
	h.gateway = http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("simulated downstream panic")
	})
	h.EnablePolicyStore(store)

	func() {
		defer func() { _ = recover() }()
		h.ServeHTTP(httptest.NewRecorder(), req)
	}()

	if got := store.Diagnostics().ActiveInFlight; got != 0 {
		t.Fatalf("ActiveInFlight after panic = %d, want 0", got)
	}
	// Slot must be usable again immediately.
	dec2 := store.EvaluateRequest(req)
	if !dec2.Allowed {
		t.Fatalf("expected key slot available after panic recovery, got %+v", dec2)
	}
	dec2.Release()
}

func TestTrafficLimiterExecutionOrderRPMRejectionDoesNotLeakConcurrencySlot(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_700_000_010_000)
	store := NewPolicyStore(nil, WithPolicyFailClosedOnUnknown(true))
	store.now = func() time.Time { return now }

	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-order",
		Revision:       1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(2 * time.Minute).UnixMilli(),
		GlobalTraffic: &GlobalTrafficLimits{
			MaxConcurrentRequests: 1,
		},
		Keys: []PolicyKeyEntry{
			{
				KeyID:     "k-order",
				KeyDigest: HashAPIKey("sk-order"),
				Lifecycle: KeyLifecycleActive,
				Traffic: &KeyTrafficLimits{
					PolicyID:            "pol-order",
					PolicyRevision:      4,
					RPM:                 60,
					Burst:               1,
					MaxConcurrent:       1,
					MaxRequestBodyBytes: 64,
					RPMRuleID:           "rule-rpm",
					ConcurrencyRuleID:   "rule-conc",
					BodySizeRuleID:      "rule-body",
				},
			},
		},
	}); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	// 1. Oversized Content-Length must be rejected BEFORE concurrency and BEFORE RPM (must not consume the 1 RPM burst token).
	oversized := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(make([]byte, 128)))
	oversized.Header.Set("Authorization", "Bearer sk-order")
	decBody := store.EvaluateRequest(oversized)
	if decBody.Allowed || decBody.StatusCode != http.StatusRequestEntityTooLarge || decBody.ErrorCode != "request_body_too_large" || decBody.RuleID != "rule-body" {
		t.Fatalf("oversized pre-check decision = %+v, want 413 rule-body", decBody)
	}
	if store.Diagnostics().ActiveInFlight != 0 {
		t.Fatalf("ActiveInFlight after 413 = %d, want 0", store.Diagnostics().ActiveInFlight)
	}

	// 2. Valid request consumes the 1 RPM burst token and releases concurrency cleanly.
	validReq := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(make([]byte, 16)))
	validReq.Header.Set("Authorization", "Bearer sk-order")
	dec1 := store.EvaluateRequest(validReq)
	if !dec1.Allowed {
		t.Fatalf("first valid request denied (413 may have consumed RPM token): %+v", dec1)
	}
	dec1.Release()

	// 3. Repeated RPM rejections must NOT leak either global or per-key concurrency slots.
	for i := range 5 {
		decRPM := store.EvaluateRequest(validReq)
		if decRPM.Allowed || decRPM.StatusCode != http.StatusTooManyRequests || decRPM.ErrorCode != "rate_limit_exceeded" {
			t.Fatalf("RPM rejection %d = %+v, want 429 rate_limit_exceeded", i+1, decRPM)
		}
		if decRPM.Release != nil {
			t.Fatal("denied RPM decision must not return a Release func")
		}
		if got := store.Diagnostics().ActiveInFlight; got != 0 {
			t.Fatalf("ActiveInFlight leaked after RPM rejection %d: got %d, want 0", i+1, got)
		}
	}

	// 4. Advance clock by 1 second: next request must succeed (proving both global=1 and key=1 concurrency slots are free).
	now = now.Add(time.Second)
	decRecovered := store.EvaluateRequest(validReq)
	if !decRecovered.Allowed {
		t.Fatalf("request after RPM recovery failed (concurrency leaked): %+v", decRecovered)
	}
	decRecovered.Release()
	if got := store.Diagnostics().ActiveInFlight; got != 0 {
		t.Fatalf("final ActiveInFlight = %d, want 0", got)
	}
}

func TestTrafficLimiterRequestBodyLimitContentLengthAndChunked(t *testing.T) {
	t.Parallel()

	now := time.Now()
	store := NewPolicyStore(nil, WithPolicyFailClosedOnUnknown(true))

	keyKeyCap := "sk-body-keycap"
	keyGlobalCap := "sk-body-globalcap"
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-body",
		Revision:       1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(2 * time.Minute).UnixMilli(),
		GlobalTraffic: &GlobalTrafficLimits{
			MaxRequestBodyBytes: 256,
		},
		Keys: []PolicyKeyEntry{
			{
				KeyID:     "k-body-small",
				KeyDigest: HashAPIKey(keyKeyCap),
				Lifecycle: KeyLifecycleActive,
				Traffic: &KeyTrafficLimits{
					PolicyID:            "pol-body",
					PolicyRevision:      8,
					MaxRequestBodyBytes: 128, // tighter than global 256
					BodySizeRuleID:      "rule-body-128",
				},
			},
			{
				KeyID:     "k-body-large",
				KeyDigest: HashAPIKey(keyGlobalCap),
				Lifecycle: KeyLifecycleActive,
				Traffic: &KeyTrafficLimits{
					PolicyID:            "pol-body",
					PolicyRevision:      8,
					MaxRequestBodyBytes: 512, // looser than global 256 -> global 256 wins
					BodySizeRuleID:      "rule-body-512",
				},
			},
		},
	}); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	var upstreamHits atomic.Int32
	var lastReceivedLen atomic.Int64
	handler, _ := newTestGatewayHandler(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		b, _ := io.ReadAll(r.Body)
		lastReceivedLen.Store(int64(len(b)))
		w.WriteHeader(http.StatusOK)
	}), store)
	ingressSrv := httptest.NewServer(handler)
	defer ingressSrv.Close()

	// 1. Known Content-Length > key cap (129 > 128) -> 413 with key ruleId/policyRevision, zero upstream calls.
	reqCLOver, _ := http.NewRequest(http.MethodPost, ingressSrv.URL+"/v1/chat/completions", bytes.NewReader(bytes.Repeat([]byte("a"), 129)))
	reqCLOver.Header.Set("Authorization", "Bearer "+keyKeyCap)
	resCLOver, err := ingressSrv.Client().Do(reqCLOver)
	if err != nil {
		t.Fatalf("known Content-Length over request failed: %v", err)
	}
	errCL := decodePolicyErrorResponse(t, resCLOver.Body)
	_ = resCLOver.Body.Close()
	if resCLOver.StatusCode != http.StatusRequestEntityTooLarge ||
		errCL.Error.Code != "request_body_too_large" ||
		errCL.Error.RuleID != "rule-body-128" ||
		errCL.Error.PolicyRevision != 8 {
		t.Fatalf("known Content-Length over = %d %+v, want 413 rule-body-128 rev 8", resCLOver.StatusCode, errCL)
	}
	if upstreamHits.Load() != 0 {
		t.Fatalf("upstreamHits = %d, want 0", upstreamHits.Load())
	}

	// 2. Known Content-Length > global cap (257 > 256, key cap 512) -> 413 without key ruleId, zero upstream calls.
	reqGlobalOver, _ := http.NewRequest(http.MethodPost, ingressSrv.URL+"/v1/chat/completions", bytes.NewReader(bytes.Repeat([]byte("b"), 257)))
	reqGlobalOver.Header.Set("Authorization", "Bearer "+keyGlobalCap)
	resGlobalOver, err := ingressSrv.Client().Do(reqGlobalOver)
	if err != nil {
		t.Fatalf("global cap over request failed: %v", err)
	}
	errGlob := decodePolicyErrorResponse(t, resGlobalOver.Body)
	_ = resGlobalOver.Body.Close()
	if resGlobalOver.StatusCode != http.StatusRequestEntityTooLarge ||
		errGlob.Error.Code != "request_body_too_large" ||
		errGlob.Error.RuleID != "" ||
		errGlob.Error.PolicyRevision != 0 {
		t.Fatalf("global cap over = %d %+v, want 413 with empty ruleId", resGlobalOver.StatusCode, errGlob)
	}
	if upstreamHits.Load() != 0 {
		t.Fatalf("upstreamHits = %d, want 0", upstreamHits.Load())
	}

	// 3. Exact limit (128 bytes) -> 200 OK.
	reqExact, _ := http.NewRequest(http.MethodPost, ingressSrv.URL+"/v1/chat/completions", bytes.NewReader(bytes.Repeat([]byte("c"), 128)))
	reqExact.Header.Set("Authorization", "Bearer "+keyKeyCap)
	resExact, err := ingressSrv.Client().Do(reqExact)
	if err != nil {
		t.Fatalf("exact Content-Length request failed: %v", err)
	}
	_ = resExact.Body.Close()
	if resExact.StatusCode != http.StatusOK || upstreamHits.Load() != 1 || lastReceivedLen.Load() != 128 {
		t.Fatalf("exact Content-Length = status %d hits=%d len=%d", resExact.StatusCode, upstreamHits.Load(), lastReceivedLen.Load())
	}

	// 4. Chunked (unknown Content-Length) exceeding cap (200 > 128) -> 413 with ZERO upstream calls.
	sendChunked := func(secret string, size int) (*http.Response, error) {
		pr, pw := io.Pipe()
		go func() {
			_, _ = pw.Write(bytes.Repeat([]byte("x"), size))
			_ = pw.Close()
		}()
		req, err := http.NewRequest(http.MethodPost, ingressSrv.URL+"/v1/chat/completions", pr)
		if err != nil {
			return nil, err
		}
		req.ContentLength = -1
		req.Header.Set("Authorization", "Bearer "+secret)
		return ingressSrv.Client().Do(req)
	}

	resChunkedOver, err := sendChunked(keyKeyCap, 200)
	if err != nil {
		t.Fatalf("chunked over request failed: %v", err)
	}
	errChunked := decodePolicyErrorResponse(t, resChunkedOver.Body)
	_ = resChunkedOver.Body.Close()
	if resChunkedOver.StatusCode != http.StatusRequestEntityTooLarge ||
		errChunked.Error.Code != "request_body_too_large" ||
		errChunked.Error.RuleID != "rule-body-128" ||
		errChunked.Error.PolicyRevision != 8 {
		t.Fatalf("chunked over = %d %+v, want 413 rule-body-128", resChunkedOver.StatusCode, errChunked)
	}
	if upstreamHits.Load() != 1 {
		t.Fatalf("chunked oversized request reached upstream: hits=%d, want 1", upstreamHits.Load())
	}

	// 5. Chunked within cap (100 <= 128) -> 200 OK with exact body forwarded.
	resChunkedOK, err := sendChunked(keyKeyCap, 100)
	if err != nil {
		t.Fatalf("chunked ok request failed: %v", err)
	}
	_ = resChunkedOK.Body.Close()
	if resChunkedOK.StatusCode != http.StatusOK || upstreamHits.Load() != 2 || lastReceivedLen.Load() != 100 {
		t.Fatalf("chunked ok = status %d hits=%d len=%d", resChunkedOK.StatusCode, upstreamHits.Load(), lastReceivedLen.Load())
	}

	waitUntil(t, 2*time.Second, func() bool {
		return store.Diagnostics().ActiveInFlight == 0
	}, "ActiveInFlight did not return to 0 after body limit tests")
	if diag := store.Diagnostics(); diag.RejectedBodyTooLarge != 3 {
		t.Fatalf("RejectedBodyTooLarge = %d, want 3", diag.RejectedBodyTooLarge)
	}
}

type repeatingReader struct {
	remaining int64
	b         byte
}

func (r *repeatingReader) Read(p []byte) (int, error) {
	if r.remaining <= 0 {
		return 0, io.EOF
	}
	n := len(p)
	if int64(n) > r.remaining {
		n = int(r.remaining)
	}
	for i := range n {
		p[i] = r.b
	}
	r.remaining -= int64(n)
	return n, nil
}

func TestTrafficLimiterStreamingChunkedBodyLimitAbovePreReadThreshold(t *testing.T) {
	t.Parallel()

	now := time.Now()
	const largeCap = maxChunkedPreReadBytes + (512 << 10) // 4.5 MiB (uses streaming bounded reader path)
	store := NewPolicyStore(nil, WithPolicyFailClosedOnUnknown(true))
	keySecret := "sk-large-stream"
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-stream-body",
		Revision:       1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(2 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{
			{
				KeyID:     "k-large-stream",
				KeyDigest: HashAPIKey(keySecret),
				Lifecycle: KeyLifecycleActive,
				Traffic: &KeyTrafficLimits{
					PolicyID:            "pol-stream",
					PolicyRevision:      3,
					MaxRequestBodyBytes: largeCap,
					BodySizeRuleID:      "rule-body-large",
				},
			},
		},
	}); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	var completedBodyReads atomic.Int32
	handler, _ := newTestGatewayHandler(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.Copy(io.Discard, r.Body); err == nil {
			completedBodyReads.Add(1)
		}
		w.WriteHeader(http.StatusOK)
	}), store)
	ingressSrv := httptest.NewServer(handler)
	defer ingressSrv.Close()

	// Send chunked stream larger than largeCap (5 MiB > 4.5 MiB) via bounded streaming wrapper.
	req, err := http.NewRequest(http.MethodPost, ingressSrv.URL+"/v1/chat/completions", io.NopCloser(&repeatingReader{
		remaining: largeCap + (256 << 10),
		b:         'z',
	}))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.ContentLength = -1
	req.Header.Set("Authorization", "Bearer "+keySecret)

	res, err := ingressSrv.Client().Do(req)
	if err != nil {
		t.Fatalf("streaming oversized request failed: %v", err)
	}
	errBody := decodePolicyErrorResponse(t, res.Body)
	_ = res.Body.Close()

	if res.StatusCode != http.StatusRequestEntityTooLarge ||
		errBody.Error.Code != "request_body_too_large" ||
		errBody.Error.RuleID != "rule-body-large" ||
		errBody.Error.PolicyRevision != 3 {
		t.Fatalf("streaming oversized response = %d %+v, want 413 rule-body-large rev 3", res.StatusCode, errBody)
	}
	if completedBodyReads.Load() != 0 {
		t.Fatalf("upstream completed reading oversized stream unexpectedly: %d", completedBodyReads.Load())
	}
	waitUntil(t, 2*time.Second, func() bool {
		return store.Diagnostics().ActiveInFlight == 0
	}, "ActiveInFlight did not return to 0 after streaming 413")
	if diag := store.Diagnostics(); diag.RejectedBodyTooLarge != 1 {
		t.Fatalf("RejectedBodyTooLarge = %d, want 1", diag.RejectedBodyTooLarge)
	}
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

type closeTrackingReadCloser struct {
	io.ReadCloser
	closed *atomic.Bool
}

func (c *closeTrackingReadCloser) Close() error {
	c.closed.Store(true)
	if c.ReadCloser == nil {
		return nil
	}
	return c.ReadCloser.Close()
}

// TestTrafficLimiterTwoTierBodyLimitRealTransport verifies the documented
// two-tier body size limit contract over real httptest servers and the real
// net/http.Transport (no synthetic RoundTripper overrides):
//   - Tier 1a: known Content-Length > limit (> 4 MiB) -> 413, 0 upstream hits/bytes
//   - Tier 1b: chunked body with limit <= 4 MiB -> 413, 0 upstream hits/bytes
//   - Tier 2a: chunked body with limit > 4 MiB drained by upstream -> streaming 413,
//     upstream receives <= limit bytes, RejectedBodyTooLarge increments once
//   - Tier 2b: slow chunked body with limit > 4 MiB where upstream reads 32 KiB and
//     replies 400 before limit is crossed -> real http.Transport returns upstream 400
//     without falsely claiming 413, and ActiveInFlight returns to 0.
func TestTrafficLimiterTwoTierBodyLimitRealTransport(t *testing.T) {
	t.Parallel()

	now := time.Now()
	const smallCap = 1 << 20 // 1 MiB (Tier 1 chunked pre-read <= 4 MiB)
	const largeCap = 5 << 20 // 5 MiB (Tier 2 streaming guard > 4 MiB)
	if smallCap > maxChunkedPreReadBytes || largeCap <= maxChunkedPreReadBytes {
		t.Fatalf("invalid test caps: small=%d large=%d threshold=%d", smallCap, largeCap, maxChunkedPreReadBytes)
	}

	store := NewPolicyStore(nil, WithPolicyFailClosedOnUnknown(true))
	smallSecret := "sk-body-tier1-small"
	largeSecret := "sk-body-tier2-large"
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-two-tier-body",
		Revision:       1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(2 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{
			{
				KeyID:     "k-body-tier1",
				KeyDigest: HashAPIKey(smallSecret),
				Lifecycle: KeyLifecycleActive,
				Traffic: &KeyTrafficLimits{
					PolicyID:            "pol-tier1",
					PolicyRevision:      3,
					MaxRequestBodyBytes: smallCap,
					BodySizeRuleID:      "rule-tier1",
				},
			},
			{
				KeyID:     "k-body-tier2",
				KeyDigest: HashAPIKey(largeSecret),
				Lifecycle: KeyLifecycleActive,
				Traffic: &KeyTrafficLimits{
					PolicyID:            "pol-tier2",
					PolicyRevision:      7,
					MaxRequestBodyBytes: largeCap,
					BodySizeRuleID:      "rule-tier2",
				},
			},
		},
	}); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	const earlyReadBytes = 32 << 10
	var upstreamHits atomic.Int32
	var upstreamDrainBytes atomic.Int64
	var upstreamEarlyBytes atomic.Int64
	var upstreamDrainCompleted atomic.Int32
	upstreamHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		switch r.URL.Path {
		case "/v1/drain":
			n, err := io.Copy(io.Discard, r.Body)
			upstreamDrainBytes.Add(n)
			if err == nil {
				upstreamDrainCompleted.Add(1)
			}
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"ok":true}`)
		case "/v1/early-400":
			n, _ := io.CopyN(io.Discard, r.Body, earlyReadBytes)
			upstreamEarlyBytes.Add(n)
			const earlyResp = `{"error":"upstream_early_bad_request"}`
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Content-Length", strconv.Itoa(len(earlyResp)))
			w.Header().Set("Connection", "close")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, earlyResp)
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})

	handler, _ := newTestGatewayHandler(t, upstreamHandler, store)
	ingressSrv := httptest.NewServer(handler)
	defer ingressSrv.Close()

	// Tier 1a: Known Content-Length > 5 MiB -> deterministic 413, 0 upstream hits/bytes.
	reqKnown, err := http.NewRequest(http.MethodPost, ingressSrv.URL+"/v1/drain", &repeatingReader{
		remaining: largeCap + 1,
		b:         'a',
	})
	if err != nil {
		t.Fatalf("new Tier 1a request: %v", err)
	}
	reqKnown.ContentLength = largeCap + 1
	reqKnown.Header.Set("Authorization", "Bearer "+largeSecret)
	resKnown, err := ingressSrv.Client().Do(reqKnown)
	if err != nil {
		t.Fatalf("Tier 1a request failed: %v", err)
	}
	bodyKnown := decodePolicyErrorResponse(t, resKnown.Body)
	_ = resKnown.Body.Close()
	if resKnown.StatusCode != http.StatusRequestEntityTooLarge ||
		bodyKnown.Error.Code != "request_body_too_large" ||
		bodyKnown.Error.RuleID != "rule-tier2" ||
		bodyKnown.Error.PolicyRevision != 7 {
		t.Fatalf("Tier 1a response = %d %+v, want 413 request_body_too_large rule-tier2 rev 7", resKnown.StatusCode, bodyKnown)
	}
	if upstreamHits.Load() != 0 {
		t.Fatalf("Tier 1a must not contact upstream, hits=%d", upstreamHits.Load())
	}

	// Tier 1b: Chunked body with limit <= 4 MiB -> deterministic 413, 0 upstream hits/bytes.
	reqChunkSmall, err := http.NewRequest(http.MethodPost, ingressSrv.URL+"/v1/drain", io.NopCloser(&repeatingReader{
		remaining: smallCap + (64 << 10),
		b:         'b',
	}))
	if err != nil {
		t.Fatalf("new Tier 1b request: %v", err)
	}
	reqChunkSmall.ContentLength = -1
	reqChunkSmall.Header.Set("Authorization", "Bearer "+smallSecret)
	resChunkSmall, err := ingressSrv.Client().Do(reqChunkSmall)
	if err != nil {
		t.Fatalf("Tier 1b request failed: %v", err)
	}
	bodyChunkSmall := decodePolicyErrorResponse(t, resChunkSmall.Body)
	_ = resChunkSmall.Body.Close()
	if resChunkSmall.StatusCode != http.StatusRequestEntityTooLarge ||
		bodyChunkSmall.Error.Code != "request_body_too_large" ||
		bodyChunkSmall.Error.RuleID != "rule-tier1" ||
		bodyChunkSmall.Error.PolicyRevision != 3 {
		t.Fatalf("Tier 1b response = %d %+v, want 413 request_body_too_large rule-tier1 rev 3", resChunkSmall.StatusCode, bodyChunkSmall)
	}
	if upstreamHits.Load() != 0 {
		t.Fatalf("Tier 1b must not contact upstream, hits=%d", upstreamHits.Load())
	}

	// Tier 2a: Real slow chunked body > 5 MiB drained by upstream -> streaming 413,
	// upstream never receives > 5 MiB, RejectedBodyTooLarge increments once.
	prDrain, pwDrain := io.Pipe()
	go func() {
		chunk := bytes.Repeat([]byte{'c'}, 64<<10)
		written := int64(0)
		target := int64(largeCap) + (256 << 10)
		for written < target {
			n, werr := pwDrain.Write(chunk)
			if werr != nil {
				_ = pwDrain.CloseWithError(werr)
				return
			}
			written += int64(n)
		}
		_ = pwDrain.Close()
	}()
	reqDrain, err := http.NewRequest(http.MethodPost, ingressSrv.URL+"/v1/drain", prDrain)
	if err != nil {
		t.Fatalf("new Tier 2a request: %v", err)
	}
	reqDrain.ContentLength = -1
	reqDrain.Header.Set("Authorization", "Bearer "+largeSecret)
	resDrain, err := ingressSrv.Client().Do(reqDrain)
	if err != nil {
		t.Fatalf("Tier 2a request failed: %v", err)
	}
	bodyDrain := decodePolicyErrorResponse(t, resDrain.Body)
	_ = resDrain.Body.Close()
	_ = prDrain.Close()
	if resDrain.StatusCode != http.StatusRequestEntityTooLarge ||
		bodyDrain.Error.Code != "request_body_too_large" ||
		bodyDrain.Error.RuleID != "rule-tier2" ||
		bodyDrain.Error.PolicyRevision != 7 {
		t.Fatalf("Tier 2a response = %d %+v, want 413 request_body_too_large rule-tier2 rev 7", resDrain.StatusCode, bodyDrain)
	}
	if upstreamDrainCompleted.Load() != 0 {
		t.Fatalf("Tier 2a upstream unexpectedly completed full oversized body read")
	}
	if got := upstreamDrainBytes.Load(); got > largeCap {
		t.Fatalf("Tier 2a upstream received %d bytes > limit %d", got, largeCap)
	}
	waitUntil(t, 2*time.Second, func() bool {
		return store.Diagnostics().ActiveInFlight == 0
	}, "ActiveInFlight did not return to 0 after Tier 2a streaming 413")
	if diag := store.Diagnostics(); diag.RejectedBodyTooLarge != 3 {
		t.Fatalf("RejectedBodyTooLarge after Tier 1a+1b+2a = %d, want 3", diag.RejectedBodyTooLarge)
	}

	// Tier 2b: Real slow chunked body > 5 MiB where upstream reads 32 KiB and
	// replies 400 early BEFORE limit is crossed. Under real http.Transport, the
	// upstream early 400 is forwarded honestly without claiming deterministic 413.
	prEarly, pwEarly := io.Pipe()
	stopEarlyWriter := make(chan struct{})
	earlyWriterDone := make(chan struct{})
	go func() {
		defer close(earlyWriterDone)
		// Send initial 320 KiB prefix (<< 5 MiB cap, > 32 KiB + net/http's 256 KiB
		// post-handler drain) so upstream replies 400 immediately, then pace the
		// remaining oversized stream (> 5 MiB total) so net/http never stalls on
		// an unclosed read and never floods a closing loopback socket with RST.
		chunk := bytes.Repeat([]byte{'d'}, 64<<10)
		for range 5 {
			if _, werr := pwEarly.Write(chunk); werr != nil {
				_ = pwEarly.Close()
				return
			}
		}
		ticker := time.NewTicker(25 * time.Millisecond)
		defer ticker.Stop()
		for range 90 {
			select {
			case <-stopEarlyWriter:
				_ = pwEarly.Close()
				return
			case <-ticker.C:
				if _, werr := pwEarly.Write(chunk); werr != nil {
					_ = pwEarly.Close()
					return
				}
			}
		}
		_ = pwEarly.Close()
	}()
	reqEarly, err := http.NewRequest(http.MethodPost, ingressSrv.URL+"/v1/early-400", prEarly)
	if err != nil {
		close(stopEarlyWriter)
		_ = prEarly.Close()
		<-earlyWriterDone
		t.Fatalf("new Tier 2b request: %v", err)
	}
	reqEarly.ContentLength = -1
	reqEarly.Header.Set("Authorization", "Bearer "+largeSecret)
	resEarly, err := ingressSrv.Client().Do(reqEarly)
	if err != nil {
		close(stopEarlyWriter)
		_ = prEarly.Close()
		<-earlyWriterDone
		t.Fatalf("Tier 2b request failed: %v", err)
	}
	earlyBody, err := io.ReadAll(resEarly.Body)
	_ = resEarly.Body.Close()
	close(stopEarlyWriter)
	_ = prEarly.Close()
	<-earlyWriterDone
	if err != nil {
		t.Fatalf("read Tier 2b response body: %v", err)
	}
	if resEarly.StatusCode != http.StatusBadRequest || !strings.Contains(string(earlyBody), "upstream_early_bad_request") {
		t.Fatalf("Tier 2b response = %d %q, want honest real-transport early 400", resEarly.StatusCode, string(earlyBody))
	}
	if upstreamEarlyBytes.Load() != earlyReadBytes {
		t.Fatalf("Tier 2b upstream read %d bytes, want %d", upstreamEarlyBytes.Load(), earlyReadBytes)
	}
	waitUntil(t, 2*time.Second, func() bool {
		return store.Diagnostics().ActiveInFlight == 0
	}, "ActiveInFlight did not return to 0 after Tier 2b early 400")
	if diag := store.Diagnostics(); diag.RejectedBodyTooLarge != 3 {
		t.Fatalf("RejectedBodyTooLarge after Tier 2b early 400 = %d, want 3 (unchanged)", diag.RejectedBodyTooLarge)
	}
}

// TestTrafficLimiterStreamingModifyResponseGuardWhenExceededBeforeHeaders unit-tests
// the ReverseProxy.ModifyResponse guard specifically: when boundedBodyReader has
// already tripped state.exceeded before upstream response headers arrive, ModifyResponse
// closes the upstream body and converts the response to 413 request_body_too_large.
func TestTrafficLimiterStreamingModifyResponseGuardWhenExceededBeforeHeaders(t *testing.T) {
	t.Parallel()

	now := time.Now()
	const largeCap = 5 << 20
	store := NewPolicyStore(nil, WithPolicyFailClosedOnUnknown(true))
	keySecret := "sk-modify-resp-guard"
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-modify-resp-guard",
		Revision:       1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(2 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{
			{
				KeyID:     "k-modify-resp-guard",
				KeyDigest: HashAPIKey(keySecret),
				Lifecycle: KeyLifecycleActive,
				Traffic: &KeyTrafficLimits{
					PolicyID:            "pol-guard",
					PolicyRevision:      9,
					MaxRequestBodyBytes: largeCap,
					BodySizeRuleID:      "rule-guard",
				},
			},
		},
	}); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	handler, _ := newTestGatewayHandler(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
	}), store)
	proxy := handler.gateway.(*httputil.ReverseProxy)
	var upstreamBodyClosed atomic.Bool
	proxy.Transport = roundTripperFunc(func(outreq *http.Request) (*http.Response, error) {
		// Simulate transport observing MaxBytesError on the request body while still
		// returning an upstream response (e.g., concurrent header arrival).
		_, _ = io.Copy(io.Discard, outreq.Body)
		return &http.Response{
			StatusCode: http.StatusBadRequest,
			Header:     make(http.Header),
			Body: &closeTrackingReadCloser{
				ReadCloser: io.NopCloser(strings.NewReader(`{"error":"late_400"}`)),
				closed:     &upstreamBodyClosed,
			},
			Request: outreq,
		}, nil
	})

	ingressSrv := httptest.NewServer(handler)
	defer ingressSrv.Close()

	req, err := http.NewRequest(http.MethodPost, ingressSrv.URL+"/v1/chat/completions", io.NopCloser(&repeatingReader{
		remaining: largeCap + (64 << 10),
		b:         'x',
	}))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.ContentLength = -1
	req.Header.Set("Authorization", "Bearer "+keySecret)

	res, err := ingressSrv.Client().Do(req)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	errBody := decodePolicyErrorResponse(t, res.Body)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusRequestEntityTooLarge ||
		errBody.Error.Code != "request_body_too_large" ||
		errBody.Error.RuleID != "rule-guard" ||
		errBody.Error.PolicyRevision != 9 {
		t.Fatalf("response = %d %+v, want 413 request_body_too_large rule-guard rev 9", res.StatusCode, errBody)
	}
	if !upstreamBodyClosed.Load() {
		t.Fatalf("expected ModifyResponse to close discarded upstream body")
	}
	waitUntil(t, 2*time.Second, func() bool {
		return store.Diagnostics().ActiveInFlight == 0
	}, "ActiveInFlight did not return to 0")
	if diag := store.Diagnostics(); diag.RejectedBodyTooLarge != 1 {
		t.Fatalf("RejectedBodyTooLarge = %d, want 1", diag.RejectedBodyTooLarge)
	}
}

// TestTrafficLimiterDynamicConcurrencyAttachTightenDetachRebindAndRotate verifies
// P1-01: per-key in-flight tracking is always active for every authenticated KeyID,
// including before any concurrency policy is attached, across live HTTP/SSE streams,
// dynamic attach/tighten/relax/detach/rebind transitions, and key secret rotation.
func TestTrafficLimiterDynamicConcurrencyAttachTightenDetachRebindAndRotate(t *testing.T) {
	t.Parallel()

	now := time.Now()
	store := NewPolicyStore(nil, WithPolicyFailClosedOnUnknown(true))
	secretV1 := "sk-dyn-conc-v1"
	secretV2 := "sk-dyn-conc-v2"
	const canonicalKeyID = "k-dyn-conc"

	applySnapKeys := func(rev int64, secrets []string, traffic *KeyTrafficLimits) {
		t.Helper()
		keys := make([]PolicyKeyEntry, 0, len(secrets))
		for _, secret := range secrets {
			keys = append(keys, PolicyKeyEntry{
				KeyID:     canonicalKeyID,
				KeyDigest: HashAPIKey(secret),
				Lifecycle: KeyLifecycleActive,
				Traffic:   traffic,
			})
		}
		if err := store.Apply(PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-dyn-conc",
			Revision:       rev,
			GeneratedAtMs:  now.UnixMilli(),
			ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
			Keys:           keys,
		}); err != nil {
			t.Fatalf("Apply rev %d failed: %v", rev, err)
		}
	}
	applySnap := func(rev int64, secret string, traffic *KeyTrafficLimits) {
		t.Helper()
		applySnapKeys(rev, []string{secret}, traffic)
	}

	// Rev 1: key has NO traffic policy at all (Traffic == nil).
	applySnap(1, secretV1, nil)

	releaseChs := make([]chan struct{}, 0, 5)
	var releaseMu sync.Mutex
	var releaseClosed []bool
	var openResponses []*http.Response
	streamStarted := make(chan int, 10)
	upstreamHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		ch := make(chan struct{})
		releaseMu.Lock()
		idx := len(releaseChs)
		releaseChs = append(releaseChs, ch)
		releaseClosed = append(releaseClosed, false)
		releaseMu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "data: open\n\n")
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		streamStarted <- idx
		select {
		case <-ch:
		case <-r.Context().Done():
		}
	})

	handler, _ := newTestGatewayHandler(t, upstreamHandler, store)
	ingressSrv := httptest.NewServer(handler)
	defer ingressSrv.Close()
	defer func() {
		releaseMu.Lock()
		for i, ch := range releaseChs {
			if !releaseClosed[i] {
				releaseClosed[i] = true
				close(ch)
			}
		}
		resps := append([]*http.Response(nil), openResponses...)
		releaseMu.Unlock()
		for _, res := range resps {
			if res != nil && res.Body != nil {
				_ = res.Body.Close()
			}
		}
	}()

	openSSE := func(secret string) (int, *http.Response) {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, ingressSrv.URL+"/v1/chat/completions", strings.NewReader(`{"stream":true}`))
		if err != nil {
			t.Fatalf("new SSE request: %v", err)
		}
		req.Header.Set("Authorization", "Bearer "+secret)
		res, err := ingressSrv.Client().Do(req)
		if err != nil {
			t.Fatalf("SSE request failed: %v", err)
		}
		if res.StatusCode != http.StatusOK {
			t.Fatalf("openSSE status = %d, want 200", res.StatusCode)
		}
		releaseMu.Lock()
		openResponses = append(openResponses, res)
		releaseMu.Unlock()
		idx := <-streamStarted
		return idx, res
	}

	closeSSE := func(idx int, res *http.Response) {
		t.Helper()
		releaseMu.Lock()
		if !releaseClosed[idx] {
			releaseClosed[idx] = true
			close(releaseChs[idx])
		}
		releaseMu.Unlock()
		_, _ = io.Copy(io.Discard, res.Body)
		_ = res.Body.Close()
	}

	expectRejected429 := func(secret, wantRule string, wantRev int64) {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, ingressSrv.URL+"/v1/chat/completions", nil)
		if err != nil {
			t.Fatalf("new rejected request: %v", err)
		}
		req.Header.Set("Authorization", "Bearer "+secret)
		res, err := ingressSrv.Client().Do(req)
		if err != nil {
			t.Fatalf("rejected request failed: %v", err)
		}
		body := decodePolicyErrorResponse(t, res.Body)
		_ = res.Body.Close()
		if res.StatusCode != http.StatusTooManyRequests ||
			body.Error.Code != "concurrency_limit_exceeded" ||
			body.Error.RuleID != wantRule ||
			body.Error.PolicyRevision != wantRev {
			t.Fatalf("got %d %+v, want 429 concurrency_limit_exceeded %s rev %d",
				res.StatusCode, body, wantRule, wantRev)
		}
	}

	// Open 3 live SSE streams BEFORE any policy is bound.
	idx0, res0 := openSSE(secretV1)
	idx1, res1 := openSSE(secretV1)
	_, res2 := openSSE(secretV1)
	if diag := store.Diagnostics(); diag.ActiveInFlight != 3 {
		t.Fatalf("ActiveInFlight = %d, want 3", diag.ActiveInFlight)
	}

	// Rev 2: Dynamically attach MaxConcurrent=2 while 3 streams are already open.
	// Must IMMEDIATELY reject new requests (not admit 2 extra = 5 total).
	applySnap(2, secretV1, &KeyTrafficLimits{
		PolicyID:          "pol-dyn",
		PolicyRevision:    2,
		MaxConcurrent:     2,
		ConcurrencyRuleID: "rule-conc-2",
	})
	expectRejected429(secretV1, "rule-conc-2", 2)

	// Rev 3: Rotate key secret with dual-secret grace (same canonical KeyID) while streams remain open.
	// Active streams stay open while both digests are active and count against the shared canonical KeyID.
	applySnapKeys(3, []string{secretV1, secretV2}, &KeyTrafficLimits{
		PolicyID:          "pol-dyn",
		PolicyRevision:    3,
		MaxConcurrent:     2,
		ConcurrencyRuleID: "rule-conc-rot",
	})
	expectRejected429(secretV2, "rule-conc-rot", 3)

	// Close 1 stream (3 -> 2): still at MaxConcurrent=2 -> still 429.
	closeSSE(idx0, res0)
	waitUntil(t, 5*time.Second, func() bool {
		return store.Diagnostics().ActiveInFlight == 2
	}, "ActiveInFlight did not drop to 2")
	expectRejected429(secretV2, "rule-conc-rot", 3)

	// Close 2nd stream (2 -> 1): below MaxConcurrent=2 -> 1 new stream admitted (1 -> 2), then 429.
	closeSSE(idx1, res1)
	waitUntil(t, 5*time.Second, func() bool {
		return store.Diagnostics().ActiveInFlight == 1
	}, "ActiveInFlight did not drop to 1")
	idx3, res3 := openSSE(secretV2)
	if diag := store.Diagnostics(); diag.ActiveInFlight != 2 {
		t.Fatalf("ActiveInFlight = %d, want 2", diag.ActiveInFlight)
	}
	expectRejected429(secretV2, "rule-conc-rot", 3)

	// Rev 4: Relax MaxConcurrent to 3 (still dual-secret grace) -> admits 1 more stream (2 -> 3), then 429.
	applySnapKeys(4, []string{secretV1, secretV2}, &KeyTrafficLimits{
		PolicyID:          "pol-dyn",
		PolicyRevision:    4,
		MaxConcurrent:     3,
		ConcurrencyRuleID: "rule-conc-3",
	})
	idx4, res4 := openSSE(secretV2)
	if diag := store.Diagnostics(); diag.ActiveInFlight != 3 {
		t.Fatalf("ActiveInFlight = %d, want 3", diag.ActiveInFlight)
	}
	expectRejected429(secretV2, "rule-conc-3", 4)

	// Rev 5: Detach policy completely (Traffic == nil) while 3 streams remain active.
	// reconcileKeys MUST NOT discard active in-flight tracking state.
	applySnapKeys(5, []string{secretV1, secretV2}, nil)

	// Rev 6: Rebind MaxConcurrent=2 while those 3 streams are STILL open -> immediate 429.
	applySnapKeys(6, []string{secretV1, secretV2}, &KeyTrafficLimits{
		PolicyID:          "pol-rebound",
		PolicyRevision:    6,
		MaxConcurrent:     2,
		ConcurrencyRuleID: "rule-conc-rebound",
	})
	expectRejected429(secretV2, "rule-conc-rebound", 6)

	// Rev 7: Hard-retire secretV1 -> P1-4 immediately cancels remaining secretV1 stream (idx2),
	// while secretV2 streams (idx3, idx4) stay open (ActiveInFlight 3 -> 2).
	applySnap(7, secretV2, &KeyTrafficLimits{
		PolicyID:          "pol-rebound",
		PolicyRevision:    7,
		MaxConcurrent:     2,
		ConcurrencyRuleID: "rule-conc-rebound",
	})
	waitUntil(t, 5*time.Second, func() bool {
		return store.Diagnostics().ActiveInFlight == 2
	}, "ActiveInFlight did not drop to 2 after retiring secretV1")
	_ = res2.Body.Close()

	// Close remaining secretV2 streams and verify full cleanup.
	closeSSE(idx3, res3)
	closeSSE(idx4, res4)
	waitUntil(t, 5*time.Second, func() bool {
		return store.Diagnostics().ActiveInFlight == 0
	}, "ActiveInFlight did not return to 0 after closing all streams")
	store.limiter.sweepIdle(now.Add(2 * time.Minute))
	if diag := store.Diagnostics(); diag.TrackedKeys != 0 {
		t.Fatalf("TrackedKeys after sweepIdle = %d, want 0", diag.TrackedKeys)
	}
}

// TestTrafficLimiterDynamicConcurrencyTracksWebSocketUpgrade verifies that a
// hijacked WebSocket connection opened BEFORE attaching MaxConcurrent counts
// against the dynamically attached limit until the WebSocket closes.
func TestTrafficLimiterDynamicConcurrencyTracksWebSocketUpgrade(t *testing.T) {
	t.Parallel()

	now := time.Now()
	store := NewPolicyStore(nil, WithPolicyFailClosedOnUnknown(true))
	secret := "sk-dyn-ws"

	applySnap := func(rev int64, traffic *KeyTrafficLimits) {
		t.Helper()
		if err := store.Apply(PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-dyn-ws",
			Revision:       rev,
			GeneratedAtMs:  now.UnixMilli(),
			ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
			Keys: []PolicyKeyEntry{
				{
					KeyID:     "k-dyn-ws",
					KeyDigest: HashAPIKey(secret),
					Lifecycle: KeyLifecycleActive,
					Traffic:   traffic,
				},
			},
		}); err != nil {
			t.Fatalf("Apply rev %d failed: %v", rev, err)
		}
	}

	// Rev 1: no traffic policy attached.
	applySnap(1, nil)

	wsRelease := make(chan struct{})
	wsEstablished := make(chan struct{})
	upstreamHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
			close(wsEstablished)
			<-wsRelease
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"ok":true}`)
	})

	handler, _ := newTestGatewayHandler(t, upstreamHandler, store)
	ingressSrv := httptest.NewServer(handler)
	defer ingressSrv.Close()

	addr := strings.TrimPrefix(ingressSrv.URL, "http://")
	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial ingress: %v", err)
	}
	defer conn.Close()
	_, err = fmt.Fprintf(conn,
		"GET /v1/realtime HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n",
		addr, secret,
	)
	if err != nil {
		t.Fatalf("write upgrade request: %v", err)
	}
	br := bufio.NewReader(conn)
	statusLine, err := br.ReadString('\n')
	if err != nil || !strings.Contains(statusLine, "101") {
		t.Fatalf("websocket upgrade status = %q err=%v, want 101", statusLine, err)
	}
	<-wsEstablished

	// Rev 2: Dynamically attach MaxConcurrent=1 while the WS connection is open.
	applySnap(2, &KeyTrafficLimits{
		PolicyID:          "pol-ws",
		PolicyRevision:    2,
		MaxConcurrent:     1,
		ConcurrencyRuleID: "rule-ws-1",
	})

	// Another request on the same key must immediately fail with 429.
	req2, err := http.NewRequest(http.MethodPost, ingressSrv.URL+"/v1/chat/completions", nil)
	if err != nil {
		t.Fatalf("new req2: %v", err)
	}
	req2.Header.Set("Authorization", "Bearer "+secret)
	res2, err := ingressSrv.Client().Do(req2)
	if err != nil {
		t.Fatalf("req2 failed: %v", err)
	}
	errBody := decodePolicyErrorResponse(t, res2.Body)
	_ = res2.Body.Close()
	if res2.StatusCode != http.StatusTooManyRequests || errBody.Error.Code != "concurrency_limit_exceeded" {
		t.Fatalf("req2 while WS open = %d %+v, want 429 concurrency_limit_exceeded", res2.StatusCode, errBody)
	}

	// Close WS and verify the next request succeeds.
	close(wsRelease)
	_ = conn.Close()
	waitUntil(t, 2*time.Second, func() bool {
		return store.Diagnostics().ActiveInFlight == 0
	}, "ActiveInFlight did not return to 0 after WS close")

	req3, err := http.NewRequest(http.MethodPost, ingressSrv.URL+"/v1/chat/completions", nil)
	if err != nil {
		t.Fatalf("new req3: %v", err)
	}
	req3.Header.Set("Authorization", "Bearer "+secret)
	res3, err := ingressSrv.Client().Do(req3)
	if err != nil {
		t.Fatalf("req3 failed: %v", err)
	}
	_ = res3.Body.Close()
	if res3.StatusCode != http.StatusOK {
		t.Fatalf("req3 after WS close status = %d, want 200", res3.StatusCode)
	}
}

// TestTrafficLimiterHardShardCapacityAndNoEarlyRPMReset verifies P2-01:
//   - Shard cardinality is a hard invariant (never exceeds maxKeysPerShard).
//   - Active in-flight entries are NEVER evicted; new keys hitting a full shard
//     are rejected fail-closed with 503 traffic_limiter_capacity_exceeded without
//     leaking global activeInFlight.
//   - Idle entries with unrecovered (non-full) RPM buckets are NEVER evicted, so
//     a rate-limited key cannot regain a full burst early.
func TestTrafficLimiterHardShardCapacityAndNoEarlyRPMReset(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_700_000_000_000)
	store := NewPolicyStore(nil, WithPolicyFailClosedOnUnknown(true))
	store.now = func() time.Time { return now }
	store.limiter = newTrafficLimiterWithCap(2)

	// Pick 3 distinct canonical key IDs that deterministically map to the same shard.
	targetShard := store.limiter.shardFor("k-cap-0")
	sameShardKeys := []string{"k-cap-0"}
	for i := 1; len(sameShardKeys) < 3; i++ {
		cand := fmt.Sprintf("k-cap-%d", i)
		if store.limiter.shardFor(cand) == targetShard {
			sameShardKeys = append(sameShardKeys, cand)
		}
	}
	secrets := []string{"sk-cap-0", "sk-cap-1", "sk-cap-2"}

	// Subcase 1: All entries in the shard are actively in-flight (no RPM).
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-cap",
		Revision:       1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(4 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{
			{KeyID: sameShardKeys[0], KeyDigest: HashAPIKey(secrets[0]), Lifecycle: KeyLifecycleActive},
			{KeyID: sameShardKeys[1], KeyDigest: HashAPIKey(secrets[1]), Lifecycle: KeyLifecycleActive},
			{KeyID: sameShardKeys[2], KeyDigest: HashAPIKey(secrets[2]), Lifecycle: KeyLifecycleActive},
		},
	}); err != nil {
		t.Fatalf("Apply rev 1 failed: %v", err)
	}

	makeReq := func(secret string) *http.Request {
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		req.Header.Set("Authorization", "Bearer "+secret)
		return req
	}

	d0 := store.EvaluateRequest(makeReq(secrets[0]))
	d1 := store.EvaluateRequest(makeReq(secrets[1]))
	if !d0.Allowed || !d1.Allowed {
		t.Fatalf("expected k0 and k1 allowed, got d0=%+v d1=%+v", d0, d1)
	}

	// k2 hashes to the full shard (2/2 active) -> MUST reject 503 fail-closed.
	d2 := store.EvaluateRequest(makeReq(secrets[2]))
	if d2.Allowed || d2.StatusCode != http.StatusServiceUnavailable || d2.ErrorCode != "traffic_limiter_capacity_exceeded" {
		t.Fatalf("k2 over full active shard = %+v, want 503 traffic_limiter_capacity_exceeded", d2)
	}
	targetShard.mu.Lock()
	shardLen := len(targetShard.entries)
	targetShard.mu.Unlock()
	if shardLen != 2 {
		t.Fatalf("shard cardinality = %d, want hard cap 2", shardLen)
	}
	if diag := store.Diagnostics(); diag.ActiveInFlight != 2 || diag.RejectedCapacity != 1 || diag.TrackedKeys != 2 {
		t.Fatalf("unexpected diagnostics after active capacity rejection: %+v", diag)
	}

	// Releasing k0 makes k0 idle with no RPM -> k2 can now evict idle k0 and succeed.
	d0.Release()
	d2OK := store.EvaluateRequest(makeReq(secrets[2]))
	if !d2OK.Allowed {
		t.Fatalf("k2 after k0 released = %+v, want allowed", d2OK)
	}
	d1.Release()
	d2OK.Release()
	store.limiter.sweepIdle(now)
	if diag := store.Diagnostics(); diag.TrackedKeys != 0 || diag.ActiveInFlight != 0 {
		t.Fatalf("expected clean state before subcase 2, got %+v", diag)
	}

	// Subcase 2: Idle entries with non-full RPM buckets MUST NOT be evicted early.
	rpmTraffic := func(id string) *KeyTrafficLimits {
		return &KeyTrafficLimits{
			PolicyID:       "pol-rpm-cap",
			PolicyRevision: 2,
			RPM:            60, // 1 token/sec -> takes 1s to refill burst=1
			Burst:          1,
			RPMRuleID:      "rule-rpm-" + id,
		}
	}
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-cap",
		Revision:       2,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(4 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{
			{KeyID: sameShardKeys[0], KeyDigest: HashAPIKey(secrets[0]), Lifecycle: KeyLifecycleActive, Traffic: rpmTraffic("0")},
			{KeyID: sameShardKeys[1], KeyDigest: HashAPIKey(secrets[1]), Lifecycle: KeyLifecycleActive, Traffic: rpmTraffic("1")},
			{KeyID: sameShardKeys[2], KeyDigest: HashAPIKey(secrets[2]), Lifecycle: KeyLifecycleActive, Traffic: rpmTraffic("2")},
		},
	}); err != nil {
		t.Fatalf("Apply rev 2 failed: %v", err)
	}

	// Exhaust burst=1 for k0 and k1, then immediately release their in-flight slots.
	r0 := store.EvaluateRequest(makeReq(secrets[0]))
	r1 := store.EvaluateRequest(makeReq(secrets[1]))
	if !r0.Allowed || !r1.Allowed {
		t.Fatalf("expected initial burst allowed for k0 and k1")
	}
	r0.Release()
	r1.Release()

	// Both k0 and k1 are idle (inFlight==0), but their RPM buckets are empty (not full).
	// Admitting k2 MUST NOT evict k0 or k1; it must reject with 503 capacity exceeded.
	r2 := store.EvaluateRequest(makeReq(secrets[2]))
	if r2.Allowed || r2.StatusCode != http.StatusServiceUnavailable || r2.ErrorCode != "traffic_limiter_capacity_exceeded" {
		t.Fatalf("k2 against full non-full-RPM shard = %+v, want 503 traffic_limiter_capacity_exceeded", r2)
	}

	// Verify k0 did NOT regain a full burst early (still 429 rate_limit_exceeded).
	r0Again := store.EvaluateRequest(makeReq(secrets[0]))
	if r0Again.Allowed || r0Again.StatusCode != http.StatusTooManyRequests || r0Again.ErrorCode != "rate_limit_exceeded" {
		t.Fatalf("k0 immediately after capacity pressure = %+v, want 429 rate_limit_exceeded", r0Again)
	}
	if diag := store.Diagnostics(); diag.ActiveInFlight != 0 || diag.RejectedCapacity != 2 || diag.TrackedKeys != 2 {
		t.Fatalf("unexpected diagnostics under non-full RPM capacity protection: %+v", diag)
	}

	// Advance clock past full refill (2s > 1s refill time) -> idle full buckets are
	// safely reclaimable and k2 is admitted.
	now = now.Add(2 * time.Second)
	r2AfterRefill := store.EvaluateRequest(makeReq(secrets[2]))
	if !r2AfterRefill.Allowed {
		t.Fatalf("k2 after buckets refilled = %+v, want allowed", r2AfterRefill)
	}
	r2AfterRefill.Release()
}

func TestResolveClientIPTrustedProxySemantics(t *testing.T) {
	t.Parallel()

	trusted, err := ParseTrustedProxies([]string{"10.0.0.0/8", "172.16.0.10", "fd00::/8", "::ffff:127.0.0.1"})
	if err != nil {
		t.Fatalf("ParseTrustedProxies failed: %v", err)
	}

	tests := []struct {
		name           string
		remoteAddr     string
		xff            []string
		xRealIP        []string
		trustedProxies bool
		want           string
	}{
		{
			name:           "no trusted proxies ignores XFF and X-Real-IP",
			remoteAddr:     "198.51.100.10:54321",
			xff:            []string{"203.0.113.5"},
			xRealIP:        []string{"203.0.113.6"},
			trustedProxies: false,
			want:           "198.51.100.10",
		},
		{
			name:           "untrusted direct peer ignores XFF even when proxies configured",
			remoteAddr:     "198.51.100.10:54321",
			xff:            []string{"203.0.113.5, 10.0.0.2"},
			xRealIP:        []string{"203.0.113.6"},
			trustedProxies: true,
			want:           "198.51.100.10",
		},
		{
			name:           "trusted proxy skips trusted hops right-to-left and returns first untrusted client IP",
			remoteAddr:     "10.0.0.1:44321",
			xff:            []string{"1.1.1.1, 203.0.113.99, 172.16.0.10, 10.1.2.3"},
			trustedProxies: true,
			want:           "203.0.113.99",
		},
		{
			name:           "multiple XFF headers concatenated in order",
			remoteAddr:     "10.0.0.1:44321",
			xff:            []string{"1.2.3.4, 203.0.113.50", "10.0.0.2, 172.16.0.10"},
			trustedProxies: true,
			want:           "203.0.113.50",
		},
		{
			name:           "IPv4-mapped IPv6 remoteAddr matches unmapped trusted loopback",
			remoteAddr:     "[::ffff:127.0.0.1]:55555",
			xff:            []string{"203.0.113.77"},
			trustedProxies: true,
			want:           "203.0.113.77",
		},
		{
			name:           "IPv6 trusted proxy resolves IPv6 client right-to-left",
			remoteAddr:     "[fd00::1]:54321",
			xff:            []string{"2001:db8::9, fd00::2"},
			trustedProxies: true,
			want:           "2001:db8::9",
		},
		{
			name:           "malformed hop terminates leftward scan without trusting entries further left",
			remoteAddr:     "10.0.0.1:44321",
			xff:            []string{"203.0.113.1, not-an-ip, 10.0.0.5"},
			trustedProxies: true,
			want:           "10.0.0.5",
		},
		{
			name:           "all-malformed XFF falls back to remoteAddr",
			remoteAddr:     "10.0.0.1:44321",
			xff:            []string{"malformed"},
			xRealIP:        []string{"203.0.113.1"},
			trustedProxies: true,
			want:           "10.0.0.1",
		},
		{
			name:           "all-trusted XFF returns leftmost trusted hop",
			remoteAddr:     "10.0.0.1:44321",
			xff:            []string{"10.10.10.10, 10.0.0.2"},
			trustedProxies: true,
			want:           "10.10.10.10",
		},
		{
			name:           "X-Real-IP accepted only when peer trusted and XFF absent",
			remoteAddr:     "10.0.0.1:44321",
			xRealIP:        []string{"203.0.113.88"},
			trustedProxies: true,
			want:           "203.0.113.88",
		},
		{
			name:           "multiple X-Real-IP headers fail closed to remoteAddr",
			remoteAddr:     "10.0.0.1:44321",
			xRealIP:        []string{"203.0.113.88", "203.0.113.89"},
			trustedProxies: true,
			want:           "10.0.0.1",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			req.RemoteAddr = tc.remoteAddr
			for _, v := range tc.xff {
				req.Header.Add("X-Forwarded-For", v)
			}
			for _, v := range tc.xRealIP {
				req.Header.Add("X-Real-IP", v)
			}
			var prefixes []netip.Prefix
			if tc.trustedProxies {
				prefixes = trusted
			}
			got := ResolveClientIP(req, prefixes)
			if got != tc.want {
				t.Fatalf("ResolveClientIP() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestTrafficLimiterInvalidKeyRateLimitAndBoundedCardinality(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_700_000_010_000)

	// 1. Without trusted proxies, untrusted client XFF headers do not change per-IP invalid key throttling.
	storeNoProxy := NewPolicyStore(nil, WithPolicyFailClosedOnUnknown(true))
	storeNoProxy.now = func() time.Time { return now }
	if err := storeNoProxy.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-inv-1",
		Revision:       1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		GlobalTraffic: &GlobalTrafficLimits{
			InvalidKeyRPM:   60,
			InvalidKeyBurst: 3,
		},
		Keys: []PolicyKeyEntry{
			{KeyID: "k-valid", KeyDigest: HashAPIKey("sk-valid"), Lifecycle: KeyLifecycleActive},
			{KeyID: "k-revoked", KeyDigest: HashAPIKey("sk-revoked"), Lifecycle: KeyLifecycleRevoked},
		},
	}); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	// Mix all 3 tracked invalid-key categories (unknown, ambiguous, revoked) with rotating untrusted XFF values.
	reqUnknown := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	reqUnknown.RemoteAddr = "198.51.100.7:1234"
	reqUnknown.Header.Set("X-Forwarded-For", "203.0.113.1")
	reqUnknown.Header.Set("Authorization", "Bearer sk-does-not-exist")
	if dec := storeNoProxy.EvaluateRequest(reqUnknown); dec.StatusCode != http.StatusUnauthorized || dec.ErrorCode != "client_key_unknown" {
		t.Fatalf("attempt 1 (unknown) = %+v, want 401 client_key_unknown", dec)
	}

	reqAmbiguous := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	reqAmbiguous.RemoteAddr = "198.51.100.7:1235"
	reqAmbiguous.Header.Set("X-Forwarded-For", "203.0.113.2")
	reqAmbiguous.Header.Set("Authorization", "Bearer sk-a")
	reqAmbiguous.Header.Set("X-Api-Key", "sk-b")
	if dec := storeNoProxy.EvaluateRequest(reqAmbiguous); dec.StatusCode != http.StatusUnauthorized || dec.ErrorCode != "client_key_ambiguous" {
		t.Fatalf("attempt 2 (ambiguous) = %+v, want 401 client_key_ambiguous", dec)
	}

	reqRevoked := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	reqRevoked.RemoteAddr = "198.51.100.7:1236"
	reqRevoked.Header.Set("X-Forwarded-For", "203.0.113.3")
	reqRevoked.Header.Set("Authorization", "Bearer sk-revoked")
	if dec := storeNoProxy.EvaluateRequest(reqRevoked); dec.StatusCode != http.StatusForbidden || dec.ErrorCode != "client_key_revoked" {
		t.Fatalf("attempt 3 (revoked) = %+v, want 403 client_key_revoked", dec)
	}

	// 4th invalid attempt from the same RemoteAddr hits 429 invalid_key_rate_limited despite a different XFF header.
	reqOver := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	reqOver.RemoteAddr = "198.51.100.7:1237"
	reqOver.Header.Set("X-Forwarded-For", "203.0.113.4")
	reqOver.Header.Set("Authorization", "Bearer sk-still-bad")
	decOver := storeNoProxy.EvaluateRequest(reqOver)
	if decOver.Allowed || decOver.StatusCode != http.StatusTooManyRequests || decOver.ErrorCode != "invalid_key_rate_limited" || decOver.RetryAfterSeconds < 1 {
		t.Fatalf("attempt 4 = %+v, want 429 invalid_key_rate_limited with Retry-After >= 1", decOver)
	}

	// Legitimate active key from the same IP (e.g. shared NAT) must still be admitted.
	reqValid := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	reqValid.RemoteAddr = "198.51.100.7:1238"
	reqValid.Header.Set("Authorization", "Bearer sk-valid")
	decValid := storeNoProxy.EvaluateRequest(reqValid)
	if !decValid.Allowed || decValid.KeyID != "k-valid" {
		t.Fatalf("valid key from throttled IP was unexpectedly denied: %+v", decValid)
	}
	decValid.Release()

	if diag := storeNoProxy.Diagnostics(); diag.TrackedInvalidIPs != 1 || diag.RejectedInvalidKeyRate != 1 {
		t.Fatalf("unexpected diagnostics: %+v", diag)
	}

	// 2. With trusted proxy configured, distinct real client IPs behind proxy get isolated buckets
	// and cardinality is strictly bounded to 4096 entries.
	storeTrusted := NewPolicyStore(nil,
		WithPolicyFailClosedOnUnknown(true),
		WithTrustedProxies([]string{"10.0.0.0/8"}),
	)
	storeTrusted.now = func() time.Time { return now }
	if err := storeTrusted.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-inv-2",
		Revision:       1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		GlobalTraffic: &GlobalTrafficLimits{
			InvalidKeyRPM:   60,
			InvalidKeyBurst: 1,
		},
		Keys: []PolicyKeyEntry{},
	}); err != nil {
		t.Fatalf("Apply trusted store failed: %v", err)
	}

	// Feed 5000 distinct client IPs via trusted proxy; trackedInvalidIPs must stay <= 4096.
	for i := range 5000 {
		ip := fmt.Sprintf("198.51.%d.%d", (i>>8)&0xff, i&0xff)
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		req.RemoteAddr = "10.0.0.1:50000"
		req.Header.Set("X-Forwarded-For", ip+", 10.0.0.2")
		req.Header.Set("Authorization", "Bearer sk-bad")
		if dec := storeTrusted.EvaluateRequest(req); dec.StatusCode != http.StatusUnauthorized {
			t.Fatalf("first attempt for unique IP %s status = %d, want 401", ip, dec.StatusCode)
		}
	}
	if diag := storeTrusted.Diagnostics(); diag.TrackedInvalidIPs != maxInvalidKeyIPBuckets {
		t.Fatalf("TrackedInvalidIPs = %d, want exact cap %d", diag.TrackedInvalidIPs, maxInvalidKeyIPBuckets)
	}

	// Most recently inserted IP (index 4999) is still tracked and immediately throttled on 2nd attempt.
	recentIP := fmt.Sprintf("198.51.%d.%d", (4999>>8)&0xff, 4999&0xff)
	reqRecent := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	reqRecent.RemoteAddr = "10.0.0.1:50001"
	reqRecent.Header.Set("X-Forwarded-For", recentIP)
	reqRecent.Header.Set("Authorization", "Bearer sk-bad")
	if dec := storeTrusted.EvaluateRequest(reqRecent); dec.StatusCode != http.StatusTooManyRequests || dec.ErrorCode != "invalid_key_rate_limited" {
		t.Fatalf("recent IP second attempt = %+v, want 429 invalid_key_rate_limited", dec)
	}

	// Oldest IP (index 0) was evicted by LRU when cardinality exceeded 4096, so it starts fresh (401).
	reqEvicted := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	reqEvicted.RemoteAddr = "10.0.0.1:50002"
	reqEvicted.Header.Set("X-Forwarded-For", "198.51.0.0")
	reqEvicted.Header.Set("Authorization", "Bearer sk-bad")
	if dec := storeTrusted.EvaluateRequest(reqEvicted); dec.StatusCode != http.StatusUnauthorized {
		t.Fatalf("evicted oldest IP decision = %+v, want fresh 401", dec)
	}

	// Advancing clock past full refill and sweeping clears all expired IP buckets.
	now = now.Add(2 * time.Minute)
	storeTrusted.limiter.sweepIdle(now)
	if diag := storeTrusted.Diagnostics(); diag.TrackedInvalidIPs != 0 {
		t.Fatalf("expected all expired IP buckets swept, TrackedInvalidIPs=%d", diag.TrackedInvalidIPs)
	}
}

func TestTrafficLimiterDiagnosticsAndConcurrentStress(t *testing.T) {
	t.Parallel()

	now := time.Now()
	store := NewPolicyStore(nil, WithPolicyFailClosedOnUnknown(true))

	keys := make([]PolicyKeyEntry, 16)
	secrets := make([]string, 16)
	for i := range keys {
		secrets[i] = fmt.Sprintf("sk-stress-%d", i)
		keys[i] = PolicyKeyEntry{
			KeyID:     fmt.Sprintf("k-stress-%d", i),
			KeyDigest: HashAPIKey(secrets[i]),
			Lifecycle: KeyLifecycleActive,
			Traffic: &KeyTrafficLimits{
				PolicyID:            "pol-stress",
				PolicyRevision:      1,
				RPM:                 600,
				Burst:               10,
				MaxConcurrent:       4,
				MaxRequestBodyBytes: 256,
				RPMRuleID:           "r-rpm",
				ConcurrencyRuleID:   "r-conc",
				BodySizeRuleID:      "r-body",
			},
		}
	}
	snap := PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-stress",
		Revision:       1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(2 * time.Minute).UnixMilli(),
		GlobalTraffic: &GlobalTrafficLimits{
			MaxConcurrentRequests: 16,
			MaxRequestBodyBytes:   512,
			InvalidKeyRPM:         60,
			InvalidKeyBurst:       5,
		},
		Keys: keys,
	}
	if err := store.Apply(snap); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	var wg sync.WaitGroup
	// Concurrent workers exercising all code paths + concurrent snapshot applies + diagnostics reads.
	for worker := range 12 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 200 {
				var req *http.Request
				switch (id + i) % 5 {
				case 0:
					req = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(make([]byte, 300)))
					req.Header.Set("Authorization", "Bearer "+secrets[i%len(secrets)])
				case 1:
					req = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
					req.RemoteAddr = fmt.Sprintf("198.51.100.%d:9999", id+1)
					req.Header.Set("Authorization", "Bearer sk-unknown")
				default:
					req = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(make([]byte, 32)))
					req.Header.Set("Authorization", "Bearer "+secrets[(id+i)%len(secrets)])
				}
				dec := store.EvaluateRequest(req)
				if dec.Allowed && dec.Release != nil {
					dec.Release()
				}
				_ = store.Diagnostics()
			}
		}(worker)
	}

	// Concurrent snapshot refresher.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for rev := int64(2); rev <= 25; rev++ {
			next := snap
			next.Revision = rev
			_ = store.Apply(next)
			time.Sleep(time.Millisecond)
		}
	}()

	wg.Wait()

	diag := store.Diagnostics()
	if diag.ActiveInFlight != 0 {
		t.Fatalf("ActiveInFlight after stress = %d, want 0", diag.ActiveInFlight)
	}
	if diag.RejectedBodyTooLarge == 0 || diag.RejectedInvalidKeyRate == 0 || diag.RejectedRateLimit == 0 {
		t.Fatalf("expected non-zero rejection counters under stress, got %+v", diag)
	}
	if diag.TrackedKeys <= 0 || diag.TrackedInvalidIPs <= 0 {
		t.Fatalf("expected positive tracked counters under stress, got %+v", diag)
	}
}

func waitUntil(t *testing.T, timeout time.Duration, cond func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal(msg)
}

// TestTrafficLimiterDetachAndReattachRPMDoesNotResetUnrecoveredBucket verifies
// P2-01 snapshot pruning: detaching RPM from a still-present key does NOT discard
// its unrecovered (non-full) RPM bucket, so immediately reattaching RPM cannot
// grant a fresh full burst early.
func TestTrafficLimiterDetachAndReattachRPMDoesNotResetUnrecoveredBucket(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(1_700_000_000_000)
	store := NewPolicyStore(nil, WithPolicyFailClosedOnUnknown(true))
	store.now = func() time.Time { return now }
	secret := "sk-rpm-detach-reattach"
	const keyID = "k-rpm-detach-reattach"

	applySnap := func(rev int64, traffic *KeyTrafficLimits) {
		t.Helper()
		if err := store.Apply(PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-rpm-detach",
			Revision:       rev,
			GeneratedAtMs:  now.UnixMilli(),
			ExpiresAtMs:    now.Add(4 * time.Minute).UnixMilli(),
			Keys: []PolicyKeyEntry{
				{
					KeyID:     keyID,
					KeyDigest: HashAPIKey(secret),
					Lifecycle: KeyLifecycleActive,
					Traffic:   traffic,
				},
			},
		}); err != nil {
			t.Fatalf("Apply rev %d failed: %v", rev, err)
		}
	}

	rpmLimits := &KeyTrafficLimits{
		PolicyID:       "pol-rpm-detach",
		PolicyRevision: 1,
		RPM:            60, // 1 token/sec -> takes 1s to recover burst=1
		Burst:          1,
		RPMRuleID:      "rule-rpm-detach",
	}
	applySnap(1, rpmLimits)

	makeReq := func() *http.Request {
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		req.Header.Set("Authorization", "Bearer "+secret)
		return req
	}

	// Consume full burst=1 and release immediately.
	d1 := store.EvaluateRequest(makeReq())
	if !d1.Allowed {
		t.Fatalf("initial burst request denied: %+v", d1)
	}
	d1.Release()

	// Confirm bucket is depleted (429).
	d2 := store.EvaluateRequest(makeReq())
	if d2.Allowed || d2.StatusCode != http.StatusTooManyRequests || d2.ErrorCode != "rate_limit_exceeded" {
		t.Fatalf("2nd request before detach = %+v, want 429 rate_limit_exceeded", d2)
	}

	// Detach RPM while bucket is depleted (key remains present in snapshot).
	applySnap(2, nil)
	if diag := store.Diagnostics(); diag.TrackedKeys != 1 {
		t.Fatalf("unrecovered RPM bucket must stay tracked across detach; trackedKeys=%d", diag.TrackedKeys)
	}

	// Immediately reattach RPM before 1s refill: must STILL reject 429 (no premature burst reset).
	now = now.Add(200 * time.Millisecond)
	applySnap(3, rpmLimits)
	d3 := store.EvaluateRequest(makeReq())
	if d3.Allowed || d3.StatusCode != http.StatusTooManyRequests || d3.ErrorCode != "rate_limit_exceeded" {
		t.Fatalf("request after detach+reattach before refill = %+v, want 429 rate_limit_exceeded", d3)
	}

	// Once detached AND fully refilled (+2s), snapshot prune reclaims the idle bucket cleanly.
	now = now.Add(2 * time.Second)
	applySnap(4, nil)
	if diag := store.Diagnostics(); diag.TrackedKeys != 0 {
		t.Fatalf("fully refilled detached bucket should prune to 0; trackedKeys=%d", diag.TrackedKeys)
	}
}

func TestTrafficLimiterDynamicRPMSegmentedSettlement(t *testing.T) {
	t.Parallel()

	const keyID = "key-segmented-rpm"
	const secret = "sk-segmented-rpm"

	makeStore := func(start time.Time) (*PolicyStore, *time.Time) {
		now := start
		store := NewPolicyStore(nil, WithPolicyFailClosedOnUnknown(true))
		store.now = func() time.Time { return now }
		return store, &now
	}

	applyRPM := func(t *testing.T, store *PolicyStore, now time.Time, rev int64, rpm, burst int) {
		t.Helper()
		if err := store.Apply(PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-seg",
			Revision:       rev,
			GeneratedAtMs:  now.UnixMilli(),
			ExpiresAtMs:    now.Add(4 * time.Minute).UnixMilli(),
			Keys: []PolicyKeyEntry{
				{
					KeyID:     keyID,
					KeyDigest: HashAPIKey(secret),
					Lifecycle: KeyLifecycleActive,
					Traffic: &KeyTrafficLimits{
						PolicyID:       "pol-seg",
						PolicyRevision: rev,
						RPM:            rpm,
						Burst:          burst,
						RPMRuleID:      "rule-seg-rpm",
					},
				},
			},
		}); err != nil {
			t.Fatalf("Apply rev %d failed: %v", rev, err)
		}
	}

	send := func(store *PolicyStore) PolicyDecision {
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		req.Header.Set("Authorization", "Bearer "+secret)
		return store.EvaluateRequest(req)
	}

	drainN := func(t *testing.T, store *PolicyStore, n int, ctx string) {
		t.Helper()
		for i := range n {
			dec := send(store)
			if !dec.Allowed {
				t.Fatalf("%s: request %d/%d denied unexpectedly: %+v", ctx, i+1, n, dec)
			}
			dec.Release()
		}
		over := send(store)
		if over.Allowed || over.StatusCode != http.StatusTooManyRequests || over.ErrorCode != "rate_limit_exceeded" {
			t.Fatalf("%s: request %d should be 429 rate_limit_exceeded, got %+v", ctx, n+1, over)
		}
	}

	readBucket := func(store *PolicyStore) (tokenBucketState, bool) {
		shard := store.limiter.shardFor(keyID)
		shard.mu.Lock()
		defer shard.mu.Unlock()
		st, ok := shard.entries[keyID]
		if !ok || !st.hasRPM {
			return tokenBucketState{}, false
		}
		return st.bucket, true
	}

	t.Run("raise_rpm_60_to_600_immediate_request", func(t *testing.T) {
		t.Parallel()
		t0 := time.UnixMilli(1_700_000_000_000)
		store, now := makeStore(t0)

		applyRPM(t, store, *now, 1, 60, 100)
		drainN(t, store, 100, "initial burst=100")

		// 10s later, switch from 60 RPM (1 tok/s) to 600 RPM (10 tok/s).
		*now = now.Add(10 * time.Second)
		applyRPM(t, store, *now, 2, 600, 100)

		// First request at t=10s must see exactly 10 tokens accrued under old 60 RPM (NOT 100!),
		// leaving 9 tokens after consuming 1.
		d1 := send(store)
		if !d1.Allowed {
			t.Fatalf("first request at t=10s denied: %+v", d1)
		}
		d1.Release()
		b, ok := readBucket(store)
		if !ok || math.Abs(b.tokens-9.0) > 1e-9 || b.rpm != 600 || b.capacity != 100 || b.appliedRevision != 2 || !b.lastRefill.Equal(*now) {
			t.Fatalf("unexpected bucket after t=10s request: ok=%v bucket=%+v", ok, b)
		}

		// 2s later at t=12s: 9 + 2*(600/60) = 29 tokens available -> first leaves 28, all 29 pass, 30th fails.
		*now = now.Add(2 * time.Second)
		d2 := send(store)
		if !d2.Allowed {
			t.Fatalf("first request at t=12s denied: %+v", d2)
		}
		d2.Release()
		b, _ = readBucket(store)
		if math.Abs(b.tokens-28.0) > 1e-9 {
			t.Fatalf("tokens at t=12s after 1 request = %v, want 28", b.tokens)
		}
		drainN(t, store, 28, "remaining 28 tokens at t=12s")
	})

	t.Run("raise_rpm_delayed_first_request_after_apply", func(t *testing.T) {
		t.Parallel()
		t0 := time.UnixMilli(1_700_000_000_000)
		store, now := makeStore(t0)

		applyRPM(t, store, *now, 1, 60, 100)
		drainN(t, store, 100, "initial burst=100")

		// Apply 600 RPM at t=10s, with NO request until t=15s.
		*now = now.Add(10 * time.Second)
		applyRPM(t, store, *now, 2, 600, 100)

		*now = now.Add(5 * time.Second) // t=15s
		// [0, 10s] settled at 60 RPM (+10) + [10s, 15s] settled at 600 RPM (+50) = 60 tokens total.
		drainN(t, store, 60, "segmented refill 10+50=60 at t=15s")
	})

	t.Run("lower_rpm_600_to_60_preserves_accrued_tokens", func(t *testing.T) {
		t.Parallel()
		t0 := time.UnixMilli(1_700_000_000_000)
		store, now := makeStore(t0)

		applyRPM(t, store, *now, 1, 600, 100)
		drainN(t, store, 100, "initial burst=100")

		// 5s at 600 RPM accrues 50 tokens; then lower to 60 RPM at t=5s.
		*now = now.Add(5 * time.Second)
		applyRPM(t, store, *now, 2, 60, 100)
		b, ok := readBucket(store)
		if !ok || math.Abs(b.tokens-50.0) > 1e-9 || b.rpm != 60 || b.appliedRevision != 2 {
			t.Fatalf("unexpected bucket right after lowering RPM at t=5s: ok=%v bucket=%+v", ok, b)
		}

		// 10s more at 60 RPM (+10) -> 60 tokens total at t=15s.
		*now = now.Add(10 * time.Second)
		drainN(t, store, 60, "preserved 50 + 10=60 at t=15s")
	})

	t.Run("burst_tighten_and_relax_use_old_capacity", func(t *testing.T) {
		t.Parallel()
		t0 := time.UnixMilli(1_700_000_000_000)
		store, now := makeStore(t0)

		// Tighten 100 -> 10: accrued 50 tokens are clamped to new cap 10.
		applyRPM(t, store, *now, 1, 600, 100)
		drainN(t, store, 100, "initial burst=100")
		*now = now.Add(5 * time.Second)
		applyRPM(t, store, *now, 2, 600, 10)
		drainN(t, store, 10, "tightened cap=10 at t=5s")

		// Relax 10 -> 100 after 3600s idle: old interval settles up to old cap 10 (NOT 100!),
		// and only accrues above 10 for t > 3600s.
		*now = now.Add(3600 * time.Second)
		applyRPM(t, store, *now, 3, 60, 100)
		b, ok := readBucket(store)
		if !ok || math.Abs(b.tokens-10.0) > 1e-9 || b.capacity != 100 {
			t.Fatalf("bucket after relax at t+3600s: ok=%v bucket=%+v, want tokens=10 cap=100", ok, b)
		}

		*now = now.Add(15 * time.Second)
		drainN(t, store, 25, "10 capped old + 15 accrued after relax")
	})
}

func TestTrafficLimiterOutOfOrderTimestampsAndStaleSnapshotGuard(t *testing.T) {
	t.Parallel()

	const keyID = "key-ooo-guard"
	const secret = "sk-ooo-guard"

	t0 := time.UnixMilli(1_700_000_000_000)
	now := t0
	store := NewPolicyStore(nil, WithPolicyFailClosedOnUnknown(true))
	store.now = func() time.Time { return now }

	trafficV1 := &KeyTrafficLimits{
		PolicyID:       "pol-ooo",
		PolicyRevision: 1,
		RPM:            60,
		Burst:          100,
		RPMRuleID:      "rule-v1",
	}
	trafficV2 := &KeyTrafficLimits{
		PolicyID:       "pol-ooo",
		PolicyRevision: 2,
		RPM:            600,
		Burst:          100,
		RPMRuleID:      "rule-v2",
	}

	applyRev := func(rev int64, traffic *KeyTrafficLimits) {
		t.Helper()
		if err := store.Apply(PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-ooo",
			Revision:       rev,
			GeneratedAtMs:  now.UnixMilli(),
			ExpiresAtMs:    now.Add(4 * time.Minute).UnixMilli(),
			Keys: []PolicyKeyEntry{
				{
					KeyID:     keyID,
					KeyDigest: HashAPIKey(secret),
					Lifecycle: KeyLifecycleActive,
					Traffic:   traffic,
				},
			},
		}); err != nil {
			t.Fatalf("Apply rev %d failed: %v", rev, err)
		}
	}

	// 1. Drain rev=1 at t0.
	applyRev(1, trafficV1)
	for i := range 100 {
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		req.Header.Set("Authorization", "Bearer "+secret)
		dec := store.EvaluateRequest(req)
		if !dec.Allowed {
			t.Fatalf("drain rev=1 req %d denied: %+v", i+1, dec)
		}
		dec.Release()
	}

	// 2. Apply rev=2 at t=10s (transitions bucket to 10 tokens, rpm=600, appliedRevision=2).
	t10 := t0.Add(10 * time.Second)
	now = t10
	applyRev(2, trafficV2)

	// 3. Request B under rev=2 at t=12s: 10 + 20 = 30 tokens -> 29 left, lastRefill=t12.
	t12 := t0.Add(12 * time.Second)
	now = t12
	reqB := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	reqB.Header.Set("Authorization", "Bearer "+secret)
	decB := store.EvaluateRequest(reqB)
	if !decB.Allowed {
		t.Fatalf("request B at t=12s denied: %+v", decB)
	}
	decB.Release()

	// 4. Stale in-flight Request A (rev=1 at t=9s) acquires shard lock AFTER Apply(rev=2) and Request B.
	// Shard-level appliedRevision (2 > 1) rejects it fail-closed with staleRevision=true and ZERO mutation.
	t9 := t0.Add(9 * time.Second)
	resStale := store.limiter.acquire(keyID, 0, trafficV1, 0, 1, t0, t9)
	if resStale.allowed || !resStale.staleRevision || resStale.statusCode != http.StatusServiceUnavailable || resStale.errorCode != "policy_snapshot_stale" {
		t.Fatalf("stale rev=1 acquire after rev=2 reconcile = %+v, want 503 policy_snapshot_stale (staleRevision=true)", resStale)
	}

	shard := store.limiter.shardFor(keyID)
	shard.mu.Lock()
	b := shard.entries[keyID].bucket
	shard.mu.Unlock()
	if b.rpm != 600 || b.capacity != 100 || b.appliedRevision != 2 || !b.lastRefill.Equal(t12) || math.Abs(b.tokens-29.0) > 1e-9 {
		t.Fatalf("stale rev=1 mutated rev=2 bucket: %+v", b)
	}

	// Same-revision (rev=2) out-of-order timestamp t9 < t12 is allowed from remaining 29 tokens
	// without rolling lastRefill backwards to t9 (leaves 28 tokens, lastRefill=t12).
	resOOORev2 := store.limiter.acquire(keyID, 0, trafficV2, 0, 2, t10, t9)
	if !resOOORev2.allowed {
		t.Fatalf("same-rev out-of-order request should be allowed from remaining 29 tokens: %+v", resOOORev2)
	}
	resOOORev2.release()
	shard.mu.Lock()
	b = shard.entries[keyID].bucket
	shard.mu.Unlock()
	if b.rpm != 600 || b.capacity != 100 || b.appliedRevision != 2 || !b.lastRefill.Equal(t12) || math.Abs(b.tokens-28.0) > 1e-9 {
		t.Fatalf("out-of-order rev=2 request corrupted bucket: %+v", b)
	}

	// Direct transitionTo monotonic revision & timestamp guard on an existing bucket.
	bDirect := b
	bDirect.transitionTo(trafficV1.RPM, trafficV1.Burst, 1, t9)
	if bDirect.rpm != 600 || bDirect.capacity != 100 || bDirect.appliedRevision != 2 || !bDirect.lastRefill.Equal(t12) {
		t.Fatalf("direct transitionTo with stale rev=1 mutated bucket: %+v", bDirect)
	}

	// 5. Next Request C at t=12s must NOT double-refill [t9, t12] (28 -> 27 tokens).
	reqC := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	reqC.Header.Set("Authorization", "Bearer "+secret)
	decC := store.EvaluateRequest(reqC)
	if !decC.Allowed {
		t.Fatalf("request C at t=12s denied: %+v", decC)
	}
	decC.Release()
	shard.mu.Lock()
	bAfterC := shard.entries[keyID].bucket
	shard.mu.Unlock()
	if math.Abs(bAfterC.tokens-27.0) > 1e-9 || !bAfterC.lastRefill.Equal(t12) {
		t.Fatalf("unexpected double-refill after out-of-order request: %+v", bAfterC)
	}

	// 6. Lazy bucket creation race: rev=2 request creates bucket first; stale rev=1 is rejected
	// with staleRevision=true and zero mutation, while rev=2 out-of-order timestamp preserves lastRefill=t12.
	const lazyKey = "key-lazy-race"
	resLazyV2 := store.limiter.acquire(lazyKey, 0, trafficV2, 0, 2, t10, t12)
	if !resLazyV2.allowed {
		t.Fatalf("lazy rev=2 acquire failed: %+v", resLazyV2)
	}
	resLazyV2.release()
	resLazyStale := store.limiter.acquire(lazyKey, 0, trafficV1, 0, 1, t0, t9)
	if resLazyStale.allowed || !resLazyStale.staleRevision || resLazyStale.errorCode != "policy_snapshot_stale" {
		t.Fatalf("lazy stale rev=1 acquire = %+v, want staleRevision=true policy_snapshot_stale", resLazyStale)
	}
	resLazyRev2OOO := store.limiter.acquire(lazyKey, 0, trafficV2, 0, 2, t10, t9)
	if !resLazyRev2OOO.allowed {
		t.Fatalf("lazy rev=2 out-of-order acquire failed: %+v", resLazyRev2OOO)
	}
	resLazyRev2OOO.release()
	lazyShard := store.limiter.shardFor(lazyKey)
	lazyShard.mu.Lock()
	bLazy := lazyShard.entries[lazyKey].bucket
	lazyShard.mu.Unlock()
	if bLazy.rpm != 600 || bLazy.capacity != 100 || bLazy.appliedRevision != 2 || !bLazy.lastRefill.Equal(t12) || math.Abs(bLazy.tokens-98.0) > 1e-9 {
		t.Fatalf("lazy rev=2 bucket corrupted: %+v", bLazy)
	}

	// 7. Stale rev=1 on exhausted rev=2 bucket returns staleRevision=true without bumping rejectedRateLimit;
	// same-rev rev=2 out-of-order on exhausted bucket uses active bucket rpm=600 for Retry-After=1.
	const exhaustedKey = "key-exhausted-stale"
	resExInit := store.limiter.acquire(exhaustedKey, 0, &KeyTrafficLimits{RPM: 600, Burst: 1}, 0, 2, t10, t12)
	if !resExInit.allowed {
		t.Fatalf("exhausted key init failed: %+v", resExInit)
	}
	resExInit.release()
	rejectedBeforeExStale := store.Diagnostics().RejectedRateLimit
	resExStale := store.limiter.acquire(exhaustedKey, 0, &KeyTrafficLimits{RPM: 6, Burst: 1}, 0, 1, t0, t9)
	if resExStale.allowed || !resExStale.staleRevision || resExStale.errorCode != "policy_snapshot_stale" {
		t.Fatalf("stale rev=1 on exhausted rev=2 bucket = %+v, want staleRevision=true policy_snapshot_stale", resExStale)
	}
	if store.Diagnostics().RejectedRateLimit != rejectedBeforeExStale {
		t.Fatalf("stale rev=1 bumped RejectedRateLimit unexpectedly")
	}
	resExOOO := store.limiter.acquire(exhaustedKey, 0, &KeyTrafficLimits{RPM: 600, Burst: 1}, 0, 2, t10, t9)
	if resExOOO.allowed || resExOOO.staleRevision || resExOOO.retryAfterSeconds != 1 {
		t.Fatalf("rev=2 out-of-order against exhausted rev=2 bucket = %+v, want denied with Retry-After=1", resExOOO)
	}

	// 8. invalidKeyLimiter also settles under old rate and never rolls lastRefill backwards.
	inv := newInvalidKeyLimiter(16, &atomic.Int64{})
	for range 10 {
		ok, _ := inv.AllowInvalid("203.0.113.55", 60, 10, t0)
		if !ok {
			t.Fatalf("initial invalid burst failed")
		}
	}
	// At t=10s, switch invalidKeyRPM 60 -> 600 burst 100: settles [0,10s] at old 60 RPM (10 tokens, NOT 100!).
	ok, _ := inv.AllowInvalid("203.0.113.55", 600, 100, t10)
	if !ok {
		t.Fatalf("expected invalid allowance after 10s")
	}
	// Out-of-order t9 followed by t10 must not roll back or double-refill.
	ok, _ = inv.AllowInvalid("203.0.113.55", 600, 100, t9)
	if !ok {
		t.Fatalf("expected invalid allowance on remaining tokens")
	}
	inv.mu.Lock()
	invBucket := inv.buckets["203.0.113.55"].bucket
	inv.mu.Unlock()
	if !invBucket.lastRefill.Equal(t10) || math.Abs(invBucket.tokens-8.0) > 1e-9 {
		t.Fatalf("invalidKeyLimiter bucket state = %+v, want lastRefill=t10 tokens=8", invBucket)
	}

	// 9. Concurrent EvaluateRequest vs Apply stress across dynamic RPM changes.
	concStore := NewPolicyStore(nil, WithPolicyFailClosedOnUnknown(true))
	concSecret := "sk-conc-race"
	const concKeyID = "key-conc-race"
	buildSnap := func(rev int64, rpm, burst int) PolicySnapshot {
		cur := time.Now()
		var tr *KeyTrafficLimits
		if rpm > 0 {
			tr = &KeyTrafficLimits{
				PolicyID:       "pol-conc-race",
				PolicyRevision: rev,
				RPM:            rpm,
				Burst:          burst,
				RPMRuleID:      "rule-conc-race",
			}
		}
		return PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-conc-race",
			Revision:       rev,
			GeneratedAtMs:  cur.UnixMilli(),
			ExpiresAtMs:    cur.Add(4 * time.Minute).UnixMilli(),
			Keys: []PolicyKeyEntry{
				{KeyID: concKeyID, KeyDigest: HashAPIKey(concSecret), Lifecycle: KeyLifecycleActive, Traffic: tr},
			},
		}
	}
	if err := concStore.Apply(buildSnap(1, 6000, 50)); err != nil {
		t.Fatalf("concStore initial Apply failed: %v", err)
	}

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 150 {
				req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
				req.Header.Set("Authorization", "Bearer "+concSecret)
				dec := concStore.EvaluateRequest(req)
				if dec.Allowed && dec.Release != nil {
					dec.Release()
				}
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		rates := []struct{ rpm, burst int }{
			{600, 20},
			{12000, 100},
			{0, 0},
			{3000, 30},
		}
		for i := range 20 {
			r := rates[i%len(rates)]
			if err := concStore.Apply(buildSnap(int64(i+2), r.rpm, r.burst)); err != nil {
				t.Errorf("concStore Apply rev %d failed: %v", i+2, err)
			}
			time.Sleep(200 * time.Microsecond)
		}
	}()
	wg.Wait()

	if diag := concStore.Diagnostics(); diag.ActiveInFlight != 0 {
		t.Fatalf("concStore ActiveInFlight = %d, want 0", diag.ActiveInFlight)
	}
	concShard := concStore.limiter.shardFor(concKeyID)
	concShard.mu.Lock()
	if st, ok := concShard.entries[concKeyID]; ok && st.hasRPM {
		if st.bucket.tokens < 0 || st.bucket.tokens > st.bucket.capacity {
			concShard.mu.Unlock()
			t.Fatalf("bucket tokens out of bounds: %+v", st.bucket)
		}
	}
	concShard.mu.Unlock()
}

func TestTrafficLimiterDetachAndReattachSettlesPriorRateAndPreservesCap(t *testing.T) {
	t.Parallel()

	t0 := time.UnixMilli(1_700_000_000_000)
	now := t0
	store := NewPolicyStore(nil, WithPolicyFailClosedOnUnknown(true))
	store.now = func() time.Time { return now }

	const keyID = "key-detach-settle"
	const secret = "sk-detach-settle"

	applySnap := func(rev int64, traffic *KeyTrafficLimits) {
		t.Helper()
		if err := store.Apply(PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-detach-settle",
			Revision:       rev,
			GeneratedAtMs:  now.UnixMilli(),
			ExpiresAtMs:    now.Add(4 * time.Minute).UnixMilli(),
			Keys: []PolicyKeyEntry{
				{
					KeyID:     keyID,
					KeyDigest: HashAPIKey(secret),
					Lifecycle: KeyLifecycleActive,
					Traffic:   traffic,
				},
			},
		}); err != nil {
			t.Fatalf("Apply rev %d failed: %v", rev, err)
		}
	}

	send := func() PolicyDecision {
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		req.Header.Set("Authorization", "Bearer "+secret)
		return store.EvaluateRequest(req)
	}

	// 1. Drain burst=10 at RPM=60 (1 token/sec) at t=0.
	applySnap(1, &KeyTrafficLimits{PolicyID: "p", PolicyRevision: 1, RPM: 60, Burst: 10, RPMRuleID: "r1"})
	for i := range 10 {
		dec := send()
		if !dec.Allowed {
			t.Fatalf("initial drain %d denied: %+v", i+1, dec)
		}
		dec.Release()
	}
	if over := send(); over.Allowed {
		t.Fatalf("11th request should be denied")
	}

	// 2. Detach RPM (traffic=nil) at t=2s -> settles [0, 2s] to 2 tokens and retains unrecovered bucket.
	now = t0.Add(2 * time.Second)
	applySnap(2, nil)

	// 3. Reattach RPM=600, burst=100 at t=5s -> settles [2s, 5s] at OLD 60 RPM (2 + 3 = 5 tokens, NOT 100!).
	now = t0.Add(5 * time.Second)
	applySnap(3, &KeyTrafficLimits{PolicyID: "p", PolicyRevision: 3, RPM: 600, Burst: 100, RPMRuleID: "r3"})

	for i := range 5 {
		dec := send()
		if !dec.Allowed {
			t.Fatalf("post-reattach request %d/5 denied: %+v", i+1, dec)
		}
		dec.Release()
	}
	if over := send(); over.Allowed || over.StatusCode != http.StatusTooManyRequests || over.ErrorCode != "rate_limit_exceeded" {
		t.Fatalf("6th request at t=5s = %+v, want 429 rate_limit_exceeded", over)
	}

	// 4. Advance to t=6s -> accrues +10 tokens at new 600 RPM.
	now = t0.Add(6 * time.Second)
	for i := range 10 {
		dec := send()
		if !dec.Allowed {
			t.Fatalf("t=6s request %d/10 denied: %+v", i+1, dec)
		}
		dec.Release()
	}
	if over := send(); over.Allowed {
		t.Fatalf("11th request at t=6s should be denied")
	}
}

func TestTrafficLimiterRotationKeyConfigPrecedenceAndBindScopeClearsRevision(t *testing.T) {
	t.Parallel()

	t0 := time.UnixMilli(1_700_000_000_000)
	now := t0
	store := NewPolicyStore(nil, WithPolicyFailClosedOnUnknown(true))
	store.now = func() time.Time { return now }
	store.BindScope("inst-scope", "gen-1")

	const keyID = "key-rot-scope"
	oldSecret := "sk-rot-old"
	newSecret := "sk-rot-new"

	// Rev 10 in gen-1: exhaust burst=2 at RPM=60.
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-scope",
		Generation:     "gen-1",
		Revision:       10,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{
			{
				KeyID:     keyID,
				KeyDigest: HashAPIKey(oldSecret),
				Lifecycle: KeyLifecycleActive,
				Traffic:   &KeyTrafficLimits{PolicyID: "p", PolicyRevision: 10, RPM: 60, Burst: 2, RPMRuleID: "r1"},
			},
		},
	}); err != nil {
		t.Fatalf("Apply rev 10 failed: %v", err)
	}

	for range 2 {
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		req.Header.Set("Authorization", "Bearer "+oldSecret)
		dec := store.EvaluateRequest(req)
		if !dec.Allowed {
			t.Fatalf("expected burst allowed")
		}
		dec.Release()
	}

	// Rev 11: revoked old entry (Traffic: nil) listed BEFORE active new entry (RPM: 600, Burst: 10).
	// Active entry's RPM config must win so bucket transitions properly (+1 token in 1s, not detached!).
	now = t0.Add(1 * time.Second)
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-scope",
		Generation:     "gen-1",
		Revision:       11,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{
			{KeyID: keyID, KeyDigest: HashAPIKey(oldSecret), Lifecycle: KeyLifecycleRevoked},
			{
				KeyID:     keyID,
				KeyDigest: HashAPIKey(newSecret),
				Lifecycle: KeyLifecycleActive,
				Traffic:   &KeyTrafficLimits{PolicyID: "p", PolicyRevision: 11, RPM: 600, Burst: 10, RPMRuleID: "r2"},
			},
		},
	}); err != nil {
		t.Fatalf("Apply rev 11 failed: %v", err)
	}

	// At t=1s, 1 token settled under old 60 RPM -> 1 allowed, 2nd denied.
	reqNew := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	reqNew.Header.Set("Authorization", "Bearer "+newSecret)
	dec1 := store.EvaluateRequest(reqNew)
	if !dec1.Allowed {
		t.Fatalf("rotated active entry lost RPM transition or failed: %+v", dec1)
	}
	// Keep dec1 in-flight across BindScope to prove appliedRevision is cleared even when entry remains!
	decOver := store.EvaluateRequest(reqNew)
	if decOver.Allowed {
		t.Fatalf("expected only 1 token settled at old 60 RPM before 2nd request")
	}

	// BindScope to gen-2 while dec1 is in-flight, then release dec1 and apply gen-2 at Revision=1.
	store.BindScope("inst-scope", "gen-2")
	dec1.Release()
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-scope",
		Generation:     "gen-2",
		Revision:       1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{
			{
				KeyID:     keyID,
				KeyDigest: HashAPIKey(newSecret),
				Lifecycle: KeyLifecycleActive,
				Traffic:   &KeyTrafficLimits{PolicyID: "p2", PolicyRevision: 1, RPM: 120, Burst: 3, RPMRuleID: "r3"},
			},
		},
	}); err != nil {
		t.Fatalf("Apply gen-2 rev 1 failed: %v", err)
	}

	// Fresh bucket for gen-2 rev=1 allows all 3 burst requests (not blocked by gen-1 appliedRevision=11).
	for i := range 3 {
		dec := store.EvaluateRequest(reqNew)
		if !dec.Allowed {
			t.Fatalf("gen-2 burst %d/3 denied: %+v", i+1, dec)
		}
		dec.Release()
	}
	if over := store.EvaluateRequest(reqNew); over.Allowed {
		t.Fatalf("gen-2 4th request should be denied after burst=3")
	}
}

func TestTrafficLimiterCrossScopeEpochGuardPreventsStaleAcquirePoisoning(t *testing.T) {
	t.Parallel()

	t0 := time.UnixMilli(1_700_000_000_000)
	now := t0
	store := NewPolicyStore(nil, WithPolicyFailClosedOnUnknown(true))
	store.now = func() time.Time { return now }
	store.BindScope("inst", "gen-1")

	const keyID = "key-cross-scope"
	const secret = "sk-cross-scope"
	gen1Traffic := &KeyTrafficLimits{
		PolicyID:       "p1",
		PolicyRevision: 11,
		RPM:            600,
		Burst:          10,
		RPMRuleID:      "r1",
	}
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst",
		Generation:     "gen-1",
		Revision:       11,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{
			{
				KeyID:     keyID,
				KeyDigest: HashAPIKey(secret),
				Lifecycle: KeyLifecycleActive,
				Traffic:   gen1Traffic,
			},
		},
	}); err != nil {
		t.Fatalf("Apply gen-1 rev 11 failed: %v", err)
	}

	// Simulate an in-flight request that loaded gen-1 compiled snapshot before BindScope.
	gen1Compiled := store.current.Load()
	if gen1Compiled == nil || gen1Compiled.scopeEpoch == 0 {
		t.Fatalf("expected non-nil gen-1 compiled snapshot with positive scopeEpoch, got %+v", gen1Compiled)
	}

	// Transition to gen-2 via BindScope before Apply(gen-2).
	store.BindScope("inst", "gen-2")

	resBeforeApply := store.limiter.acquire(keyID, 0, gen1Traffic, gen1Compiled.scopeEpoch, uint64(gen1Compiled.snapshot.Revision), gen1Compiled.appliedAt, now)
	if resBeforeApply.allowed || resBeforeApply.statusCode != http.StatusServiceUnavailable || resBeforeApply.errorCode != "policy_generation_mismatch" {
		t.Fatalf("stale gen-1 acquire before Apply(gen-2) = %+v, want 503 policy_generation_mismatch", resBeforeApply)
	}
	resKeylessBeforeApply := store.limiter.acquire("", 0, nil, gen1Compiled.scopeEpoch, uint64(gen1Compiled.snapshot.Revision), gen1Compiled.appliedAt, now)
	if resKeylessBeforeApply.allowed || resKeylessBeforeApply.statusCode != http.StatusServiceUnavailable || resKeylessBeforeApply.errorCode != "policy_generation_mismatch" {
		t.Fatalf("stale gen-1 keyless acquire before Apply(gen-2) = %+v, want 503 policy_generation_mismatch", resKeylessBeforeApply)
	}
	if diag := store.Diagnostics(); diag.ActiveInFlight != 0 || diag.TrackedKeys != 0 {
		t.Fatalf("stale gen-1 acquire modified limiter state before Apply(gen-2): %+v", diag)
	}

	// Apply gen-2 at lower Revision=1, RPM=120, Burst=3.
	gen2Traffic := &KeyTrafficLimits{
		PolicyID:       "p2",
		PolicyRevision: 1,
		RPM:            120,
		Burst:          3,
		RPMRuleID:      "r2",
	}
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst",
		Generation:     "gen-2",
		Revision:       1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{
			{
				KeyID:     keyID,
				KeyDigest: HashAPIKey(secret),
				Lifecycle: KeyLifecycleActive,
				Traffic:   gen2Traffic,
			},
		},
	}); err != nil {
		t.Fatalf("Apply gen-2 rev 1 failed: %v", err)
	}

	// 1. Stale gen-1 acquire arriving AFTER Apply(gen-2) but BEFORE any gen-2 request creates a bucket
	// must fail closed with 503 policy_generation_mismatch and must NOT seed a gen-1 bucket.
	resStalePreBucket := store.limiter.acquire(keyID, 0, gen1Traffic, gen1Compiled.scopeEpoch, uint64(gen1Compiled.snapshot.Revision), gen1Compiled.appliedAt, now)
	if resStalePreBucket.allowed || resStalePreBucket.statusCode != http.StatusServiceUnavailable || resStalePreBucket.errorCode != "policy_generation_mismatch" {
		t.Fatalf("stale gen-1 acquire pre-bucket = %+v, want 503 policy_generation_mismatch", resStalePreBucket)
	}
	resStaleKeyless := store.limiter.acquire("", 0, nil, gen1Compiled.scopeEpoch, uint64(gen1Compiled.snapshot.Revision), gen1Compiled.appliedAt, now)
	if resStaleKeyless.allowed || resStaleKeyless.statusCode != http.StatusServiceUnavailable || resStaleKeyless.errorCode != "policy_generation_mismatch" {
		t.Fatalf("stale gen-1 keyless acquire = %+v, want 503 policy_generation_mismatch", resStaleKeyless)
	}
	if diag := store.Diagnostics(); diag.ActiveInFlight != 0 || diag.TrackedKeys != 0 {
		t.Fatalf("stale gen-1 acquire pre-bucket polluted diagnostics: %+v", diag)
	}

	// 2. First gen-2 request creates the bucket cleanly (Revision=1, RPM=120, Burst=3, tokens=2).
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	req.Header.Set("Authorization", "Bearer "+secret)
	dec1 := store.EvaluateRequest(req)
	if !dec1.Allowed {
		t.Fatalf("first gen-2 request denied: %+v", dec1)
	}
	dec1.Release()

	shard := store.limiter.shardFor(keyID)
	readGen2State := func() (tokenBucketState, int64) {
		shard.mu.Lock()
		defer shard.mu.Unlock()
		st := shard.entries[keyID]
		if st == nil || !st.hasRPM {
			t.Fatalf("expected gen-2 bucket for %q to exist", keyID)
		}
		return st.bucket, st.inFlight.Load()
	}
	bBefore, inFlightBefore := readGen2State()
	if bBefore.appliedRevision != 1 || bBefore.rpm != 120 || bBefore.capacity != 3 || math.Abs(bBefore.tokens-2.0) > 1e-9 || inFlightBefore != 0 {
		t.Fatalf("unexpected initial gen-2 state: bucket=%+v inFlight=%d", bBefore, inFlightBefore)
	}

	// 3. Stale gen-1 acquire arriving AFTER gen-2 bucket creation must fail closed and leave
	// gen-2's appliedRevision, rpm, burst, tokens, and inFlight completely untouched.
	resStalePostBucket := store.limiter.acquire(keyID, 0, gen1Traffic, gen1Compiled.scopeEpoch, uint64(gen1Compiled.snapshot.Revision), gen1Compiled.appliedAt, now)
	if resStalePostBucket.allowed || resStalePostBucket.statusCode != http.StatusServiceUnavailable || resStalePostBucket.errorCode != "policy_generation_mismatch" {
		t.Fatalf("stale gen-1 acquire post-bucket = %+v, want 503 policy_generation_mismatch", resStalePostBucket)
	}
	bAfter, inFlightAfter := readGen2State()
	if bAfter.appliedRevision != 1 || bAfter.rpm != 120 || bAfter.capacity != 3 || math.Abs(bAfter.tokens-2.0) > 1e-9 || inFlightAfter != 0 || store.Diagnostics().ActiveInFlight != 0 {
		t.Fatalf("stale gen-1 acquire poisoned gen-2 bucket: bucket=%+v inFlight=%d diag=%+v", bAfter, inFlightAfter, store.Diagnostics())
	}

	// 4. Verify remaining 2 requests in gen-2 burst=3 pass and 4th is rejected with 429.
	for i := range 2 {
		dec := store.EvaluateRequest(req)
		if !dec.Allowed {
			t.Fatalf("gen-2 remaining burst %d denied: %+v", i+2, dec)
		}
		dec.Release()
	}
	if over := store.EvaluateRequest(req); over.Allowed || over.StatusCode != http.StatusTooManyRequests || over.ErrorCode != "rate_limit_exceeded" {
		t.Fatalf("gen-2 4th request = %+v, want 429 rate_limit_exceeded", over)
	}

	// 5. Even if runtime generation rebounds back to "gen-1", monotonic scopeEpoch still rejects old epoch 1.
	store.BindScope("inst", "gen-1")
	resRebound := store.limiter.acquire(keyID, 0, gen1Traffic, gen1Compiled.scopeEpoch, uint64(gen1Compiled.snapshot.Revision), gen1Compiled.appliedAt, now)
	if resRebound.allowed || resRebound.statusCode != http.StatusServiceUnavailable || resRebound.errorCode != "policy_generation_mismatch" {
		t.Fatalf("stale epoch 1 after rebound to gen-1 = %+v, want 503 policy_generation_mismatch", resRebound)
	}
}

func TestInvalidKeyLimiterRevisionAndCrossScopeProtection(t *testing.T) {
	t.Parallel()

	t0 := time.UnixMilli(1_700_000_000_000)
	t5 := t0.Add(5 * time.Second)
	t7 := t0.Add(7 * time.Second)
	t9 := t0.Add(9 * time.Second)
	t10 := t0.Add(10 * time.Second)
	t11 := t0.Add(11 * time.Second)

	// 1. Direct invalidKeyLimiter stale revision protection:
	// rev=1 (RPM=60, Burst=10), rev=2 (RPM=600, Burst=100).
	inv := newInvalidKeyLimiter(16, &atomic.Int64{})
	inv.reconcileConfig(1, 600, 100, 2, t10)

	ok, retry, stale := inv.AllowInvalidWithSnapshot("198.51.100.1", 600, 100, 1, 2, t10, t10)
	if !ok || retry != 0 || stale {
		t.Fatalf("rev=2 init AllowInvalidWithSnapshot = (%v, %d, %v), want (true, 0, false)", ok, retry, stale)
	}
	// Stale rev=1 call after reconcileConfig(rev=2) must return staleRevision=true with ZERO mutation.
	ok, retry, stale = inv.AllowInvalidWithSnapshot("198.51.100.1", 60, 10, 1, 1, t0, t9)
	if !ok || retry != 0 || !stale {
		t.Fatalf("stale rev=1 AllowInvalidWithSnapshot = (%v, %d, %v), want (true, 0, true)", ok, retry, stale)
	}
	inv.mu.Lock()
	b0 := inv.buckets["198.51.100.1"].bucket
	inv.mu.Unlock()
	if b0.rpm != 600 || b0.capacity != 100 || b0.appliedRevision != 2 || math.Abs(b0.tokens-99.0) > 1e-9 || !b0.lastRefill.Equal(t10) {
		t.Fatalf("stale rev=1 mutated rev=2 invalidIPBucket: %+v", b0)
	}

	// Same-rev (rev=2) out-of-order call at t9 must NOT roll lastRefill backwards.
	ok, retry, stale = inv.AllowInvalidWithSnapshot("198.51.100.1", 600, 100, 1, 2, t10, t9)
	if !ok || retry != 0 || stale {
		t.Fatalf("rev=2 out-of-order AllowInvalidWithSnapshot = (%v, %d, %v), want (true, 0, false)", ok, retry, stale)
	}
	inv.mu.Lock()
	b1 := inv.buckets["198.51.100.1"].bucket
	inv.mu.Unlock()
	if b1.rpm != 600 || b1.capacity != 100 || b1.appliedRevision != 2 || math.Abs(b1.tokens-98.0) > 1e-9 || !b1.lastRefill.Equal(t10) {
		t.Fatalf("out-of-order rev=2 corrupted invalidIPBucket: %+v", b1)
	}

	// Same-rev (rev=2) call with newer timestamp (t11 > t10) settles at 600 RPM without truncating.
	ok, _, stale = inv.AllowInvalidWithSnapshot("198.51.100.1", 600, 100, 1, 2, t10, t11)
	if !ok || stale {
		t.Fatalf("rev=2 at t11 should succeed cleanly, ok=%v stale=%v", ok, stale)
	}
	inv.mu.Lock()
	b2 := inv.buckets["198.51.100.1"].bucket
	inv.mu.Unlock()
	if b2.rpm != 600 || b2.capacity != 100 || b2.appliedRevision != 2 || math.Abs(b2.tokens-99.0) > 1e-9 || !b2.lastRefill.Equal(t11) {
		t.Fatalf("rev=2 at t11 bucket mismatch: %+v", b2)
	}

	// Exhausted rev=2 bucket (rpm=600, burst=1): stale rev=1 returns stale=true (no 429 mutation),
	// while rev=2 at t9 rejects using active rpm=600 -> Retry-After=1.
	ok, _, stale = inv.AllowInvalidWithSnapshot("198.51.100.2", 600, 1, 1, 2, t10, t10)
	if !ok || stale {
		t.Fatalf("exhausted IP init failed: ok=%v stale=%v", ok, stale)
	}
	ok, retry, stale = inv.AllowInvalidWithSnapshot("198.51.100.2", 6, 1, 1, 1, t0, t9)
	if !ok || retry != 0 || !stale {
		t.Fatalf("stale rev=1 on exhausted rev=2 IP = (%v, %d, %v), want (true, 0, true)", ok, retry, stale)
	}
	ok, retry, stale = inv.AllowInvalidWithSnapshot("198.51.100.2", 600, 1, 1, 2, t10, t9)
	if ok || retry != 1 || stale {
		t.Fatalf("rev=2 on exhausted rev=2 IP = (%v, %d, %v), want (false, 1, false)", ok, retry, stale)
	}
	// 2. PolicyStore.Apply transitioning InvalidKeyRPM settles existing IP buckets at effectiveAt,
	// and BindScope clears old-scope IP buckets while ignoring stale-scope invalid-key calls.
	now := t0
	store := NewPolicyStore(nil, WithPolicyFailClosedOnUnknown(true))
	store.now = func() time.Time { return now }
	store.BindScope("inst-inv-scope", "gen-1")

	const clientIP = "198.51.100.42"
	makeBadReq := func() *http.Request {
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		req.RemoteAddr = clientIP + ":12345"
		req.Header.Set("Authorization", "Bearer sk-invalid")
		return req
	}

	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-inv-scope",
		Generation:     "gen-1",
		Revision:       1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		GlobalTraffic: &GlobalTrafficLimits{
			InvalidKeyRPM:   60,
			InvalidKeyBurst: 10,
		},
	}); err != nil {
		t.Fatalf("Apply gen-1 rev 1 failed: %v", err)
	}

	// Exhaust burst=10 at t0; 11th request hits 429.
	for i := range 10 {
		dec := store.EvaluateRequest(makeBadReq())
		if dec.StatusCode != http.StatusUnauthorized || dec.ErrorCode != "client_key_unknown" {
			t.Fatalf("attempt %d = %+v, want 401 client_key_unknown", i+1, dec)
		}
	}
	if over := store.EvaluateRequest(makeBadReq()); over.StatusCode != http.StatusTooManyRequests || over.ErrorCode != "invalid_key_rate_limited" {
		t.Fatalf("11th attempt = %+v, want 429 invalid_key_rate_limited", over)
	}

	// At t5 (+5s), Apply rev=2 raising InvalidKeyRPM 60 -> 600, burst 10 -> 100.
	// Must settle [t0, t5] at OLD 60 RPM (+5 tokens, NOT 100!) at effectiveAt=t5.
	now = t5
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-inv-scope",
		Generation:     "gen-1",
		Revision:       2,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		GlobalTraffic: &GlobalTrafficLimits{
			InvalidKeyRPM:   600,
			InvalidKeyBurst: 100,
		},
	}); err != nil {
		t.Fatalf("Apply gen-1 rev 2 failed: %v", err)
	}
	store.limiter.invalidIPs.mu.Lock()
	settledBucket := store.limiter.invalidIPs.buckets[clientIP].bucket
	store.limiter.invalidIPs.mu.Unlock()
	if settledBucket.rpm != 600 || settledBucket.capacity != 100 || settledBucket.appliedRevision != 2 || math.Abs(settledBucket.tokens-5.0) > 1e-9 || !settledBucket.lastRefill.Equal(t5) {
		t.Fatalf("Apply rev=2 did not settle invalid-key bucket cleanly at t5: %+v", settledBucket)
	}

	// At t7 (+2s after t5), [t5, t7] refills at NEW 600 RPM (+20 tokens -> 25 total).
	now = t7
	for i := range 25 {
		dec := store.EvaluateRequest(makeBadReq())
		if dec.StatusCode != http.StatusUnauthorized || dec.ErrorCode != "client_key_unknown" {
			t.Fatalf("post-transition attempt %d/25 = %+v, want 401 client_key_unknown", i+1, dec)
		}
	}
	if over := store.EvaluateRequest(makeBadReq()); over.StatusCode != http.StatusTooManyRequests || over.ErrorCode != "invalid_key_rate_limited" {
		t.Fatalf("26th post-transition attempt = %+v, want 429 invalid_key_rate_limited", over)
	}

	gen1Compiled := store.current.Load()
	if gen1Compiled == nil || gen1Compiled.scopeEpoch == 0 {
		t.Fatalf("expected valid gen-1 compiled snapshot")
	}

	// BindScope to gen-2 clears old-scope IP buckets immediately.
	store.BindScope("inst-inv-scope", "gen-2")
	if diag := store.Diagnostics(); diag.TrackedInvalidIPs != 0 {
		t.Fatalf("BindScope did not clear old invalid-key IP buckets: TrackedInvalidIPs=%d", diag.TrackedInvalidIPs)
	}

	base401 := PolicyDecision{
		Allowed:    false,
		StatusCode: http.StatusUnauthorized,
		ErrorCode:  "client_key_unknown",
		Message:    "API key is not recognized",
	}
	// Stale gen-1 rejectInvalidKey before Apply(gen-2) preserves 401 without mutating gen-2 buckets.
	staleBefore, staleBeforeRev := store.rejectInvalidKey(makeBadReq(), GlobalTrafficLimits{InvalidKeyRPM: 600, InvalidKeyBurst: 100}, gen1Compiled.scopeEpoch, gen1Compiled.snapshot.Revision, gen1Compiled.appliedAt, now, base401)
	if staleBeforeRev || staleBefore.StatusCode != http.StatusUnauthorized || staleBefore.ErrorCode != "client_key_unknown" || store.Diagnostics().TrackedInvalidIPs != 0 {
		t.Fatalf("stale gen-1 rejectInvalidKey before Apply(gen-2) = %+v stale=%v, tracked=%d", staleBefore, staleBeforeRev, store.Diagnostics().TrackedInvalidIPs)
	}

	// Apply gen-2 rev=1 with tighter burst=2.
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-inv-scope",
		Generation:     "gen-2",
		Revision:       1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		GlobalTraffic: &GlobalTrafficLimits{
			InvalidKeyRPM:   60,
			InvalidKeyBurst: 2,
		},
	}); err != nil {
		t.Fatalf("Apply gen-2 rev 1 failed: %v", err)
	}

	// First gen-2 invalid-key attempt consumes 1 of 2 tokens (leaving 1).
	if dec := store.EvaluateRequest(makeBadReq()); dec.StatusCode != http.StatusUnauthorized {
		t.Fatalf("gen-2 invalid attempt 1 = %+v, want 401", dec)
	}

	// Stale gen-1 rejectInvalidKey for same IP and a new IP must NOT consume gen-2's token or track the new IP.
	staleSameIP, staleSameRev := store.rejectInvalidKey(makeBadReq(), GlobalTrafficLimits{InvalidKeyRPM: 600, InvalidKeyBurst: 100}, gen1Compiled.scopeEpoch, gen1Compiled.snapshot.Revision, gen1Compiled.appliedAt, now, base401)
	otherIPReq := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	otherIPReq.RemoteAddr = "198.51.100.99:5555"
	staleOtherIP, staleOtherRev := store.rejectInvalidKey(otherIPReq, GlobalTrafficLimits{InvalidKeyRPM: 600, InvalidKeyBurst: 100}, gen1Compiled.scopeEpoch, gen1Compiled.snapshot.Revision, gen1Compiled.appliedAt, now, base401)
	if staleSameRev || staleOtherRev || staleSameIP.StatusCode != http.StatusUnauthorized || staleOtherIP.StatusCode != http.StatusUnauthorized {
		t.Fatalf("stale gen-1 rejectInvalidKey altered base error: same=(%+v,%v) other=(%+v,%v)", staleSameIP, staleSameRev, staleOtherIP, staleOtherRev)
	}
	if diag := store.Diagnostics(); diag.TrackedInvalidIPs != 1 {
		t.Fatalf("stale gen-1 call created/dropped IP buckets in gen-2: TrackedInvalidIPs=%d, want 1", diag.TrackedInvalidIPs)
	}

	// Gen-2's 2nd attempt still succeeds (1 token untouched by stale call), and 3rd hits 429.
	if dec2 := store.EvaluateRequest(makeBadReq()); dec2.StatusCode != http.StatusUnauthorized {
		t.Fatalf("gen-2 invalid attempt 2 = %+v, want 401 (stale gen-1 consumed gen-2 token)", dec2)
	}
	if dec3 := store.EvaluateRequest(makeBadReq()); dec3.StatusCode != http.StatusTooManyRequests || dec3.ErrorCode != "invalid_key_rate_limited" {
		t.Fatalf("gen-2 invalid attempt 3 = %+v, want 429 invalid_key_rate_limited", dec3)
	}
}

func TestTrafficLimiterStaleSnapshotFirstBucketCreationFencesAndUsesNewBurst(t *testing.T) {
	t.Parallel()

	t0 := time.UnixMilli(1_700_000_000_000)
	store := NewPolicyStore(nil, WithPolicyFailClosedOnUnknown(true))

	const keyID = "key-first-bucket"
	const secret = "sk-first-bucket"
	trafficV1 := &KeyTrafficLimits{PolicyID: "p", PolicyRevision: 1, RPM: 60, Burst: 1, RPMRuleID: "r1"}
	trafficV2 := &KeyTrafficLimits{PolicyID: "p", PolicyRevision: 2, RPM: 60, Burst: 100, RPMRuleID: "r2"}

	var pauseNextEval atomic.Bool
	reqLoadedRev1 := make(chan struct{})
	applyRev2Done := make(chan struct{})
	store.now = func() time.Time {
		if pauseNextEval.CompareAndSwap(true, false) {
			close(reqLoadedRev1)
			<-applyRev2Done
		}
		return t0
	}

	applySnap := func(rev int64, keys []PolicyKeyEntry) {
		t.Helper()
		if err := store.Apply(PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-first",
			Generation:     "gen-1",
			Revision:       rev,
			GeneratedAtMs:  t0.UnixMilli(),
			ExpiresAtMs:    t0.Add(5 * time.Minute).UnixMilli(),
			Keys:           keys,
		}); err != nil {
			t.Fatalf("Apply rev %d failed: %v", rev, err)
		}
	}

	// Rev 1: Burst=1, key has NO bucket yet.
	applySnap(1, []PolicyKeyEntry{
		{KeyID: keyID, KeyDigest: HashAPIKey(secret), Lifecycle: KeyLifecycleActive, Traffic: trafficV1},
	})

	// Pause Request A after EvaluateRequest loads Rev 1 (Burst=1) but before shard.mu.Lock().
	pauseNextEval.Store(true)
	reqA := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	reqA.Header.Set("Authorization", "Bearer "+secret)
	decACh := make(chan PolicyDecision, 1)
	go func() {
		decACh <- store.EvaluateRequest(reqA)
	}()

	<-reqLoadedRev1

	// Apply Rev 2 (Burst=100) while key STILL has no bucket in shard.
	applySnap(2, []PolicyKeyEntry{
		{KeyID: keyID, KeyDigest: HashAPIKey(secret), Lifecycle: KeyLifecycleActive, Traffic: trafficV2},
	})

	// Direct stale Rev 1 acquire must fail closed with zero state mutation.
	resStaleDirect := store.limiter.acquire(keyID, 0, trafficV1, 1, 1, t0, t0)
	if resStaleDirect.allowed || !resStaleDirect.staleRevision || resStaleDirect.errorCode != "policy_snapshot_stale" {
		t.Fatalf("direct stale rev=1 pre-bucket acquire = %+v, want staleRevision=true policy_snapshot_stale", resStaleDirect)
	}
	shard := store.limiter.shardFor(keyID)
	shard.mu.Lock()
	_, bucketCreatedBeforeResume := shard.entries[keyID]
	shardRev := shard.appliedRevision
	shard.mu.Unlock()
	if bucketCreatedBeforeResume || shardRev != 2 || store.Diagnostics().TrackedKeys != 0 {
		t.Fatalf("direct stale acquire mutated shard: created=%v shardRev=%d diag=%+v", bucketCreatedBeforeResume, shardRev, store.Diagnostics())
	}

	// Resume Request A: it detects shard.appliedRevision=2 > 1, fences, reloads Rev 2,
	// and initializes the first bucket with Burst=100 (leaving 99 tokens, NOT 0).
	close(applyRev2Done)
	decA := <-decACh
	if !decA.Allowed || decA.Revision != 2 {
		t.Fatalf("paused Request A after fence = %+v, want Allowed under Rev 2", decA)
	}
	decA.Release()

	shard.mu.Lock()
	st := shard.entries[keyID]
	shard.mu.Unlock()
	if st == nil || !st.hasRPM || st.bucket.capacity != 100 || st.bucket.appliedRevision != 2 || math.Abs(st.bucket.tokens-99.0) > 1e-9 {
		t.Fatalf("Request A initialized stale bucket instead of Burst=100: st=%+v", st)
	}

	// Request B under Rev 2 also succeeds cleanly (98 left).
	reqB := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	reqB.Header.Set("Authorization", "Bearer "+secret)
	decB := store.EvaluateRequest(reqB)
	if !decB.Allowed || decB.Revision != 2 {
		t.Fatalf("Request B under Rev 2 = %+v, want Allowed", decB)
	}
	decB.Release()

	// Subcase 2: Keyless unknown->known transition when failClosedOnUnknown=false.
	openStore := NewPolicyStore(nil, WithPolicyFailClosedOnUnknown(false))
	var pauseOpenEval atomic.Bool
	openLoaded := make(chan struct{})
	openApplyDone := make(chan struct{})
	openStore.now = func() time.Time {
		if pauseOpenEval.CompareAndSwap(true, false) {
			close(openLoaded)
			<-openApplyDone
		}
		return t0
	}
	if err := openStore.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-open",
		Generation:     "gen-1",
		Revision:       1,
		GeneratedAtMs:  t0.UnixMilli(),
		ExpiresAtMs:    t0.Add(5 * time.Minute).UnixMilli(),
		Keys:           nil,
	}); err != nil {
		t.Fatalf("openStore Apply rev 1 failed: %v", err)
	}
	const lateSecret = "sk-becomes-known"
	pauseOpenEval.Store(true)
	reqLate := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	reqLate.Header.Set("Authorization", "Bearer "+lateSecret)
	lateDecCh := make(chan PolicyDecision, 1)
	go func() {
		lateDecCh <- openStore.EvaluateRequest(reqLate)
	}()
	<-openLoaded

	if err := openStore.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-open",
		Generation:     "gen-1",
		Revision:       2,
		GeneratedAtMs:  t0.UnixMilli(),
		ExpiresAtMs:    t0.Add(5 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{
			{
				KeyID:     "k-becomes-known",
				KeyDigest: HashAPIKey(lateSecret),
				Lifecycle: KeyLifecycleActive,
				Traffic:   &KeyTrafficLimits{PolicyID: "p", PolicyRevision: 2, RPM: 60, Burst: 1, RPMRuleID: "r-late"},
			},
		},
	}); err != nil {
		t.Fatalf("openStore Apply rev 2 failed: %v", err)
	}
	close(openApplyDone)
	lateDec := <-lateDecCh
	if !lateDec.Allowed || lateDec.KeyID != "k-becomes-known" || lateDec.Revision != 2 {
		t.Fatalf("keyless->keyed reloaded request = %+v, want Allowed k-becomes-known rev 2", lateDec)
	}
	lateDec.Release()
	if over := openStore.EvaluateRequest(reqLate); over.Allowed || over.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("2nd request after Rev 2 Burst=1 = %+v, want 429 rate_limit_exceeded", over)
	}
}

func TestTrafficLimiterConcurrencyOnlyToRPMTransitionRejectsStaleSnapshot(t *testing.T) {
	t.Parallel()

	t0 := time.UnixMilli(1_700_000_000_000)
	store := NewPolicyStore(nil, WithPolicyFailClosedOnUnknown(true))

	const keyID = "key-conc-to-rpm"
	const secret = "sk-conc-to-rpm"

	var pauseNextEval atomic.Bool
	reqLoadedRev1 := make(chan struct{})
	applyRev2Done := make(chan struct{})
	store.now = func() time.Time {
		if pauseNextEval.CompareAndSwap(true, false) {
			close(reqLoadedRev1)
			<-applyRev2Done
		}
		return t0
	}

	applySnap := func(rev int64, traffic *KeyTrafficLimits) {
		t.Helper()
		if err := store.Apply(PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-conc-rpm",
			Generation:     "gen-1",
			Revision:       rev,
			GeneratedAtMs:  t0.UnixMilli(),
			ExpiresAtMs:    t0.Add(5 * time.Minute).UnixMilli(),
			Keys: []PolicyKeyEntry{
				{KeyID: keyID, KeyDigest: HashAPIKey(secret), Lifecycle: KeyLifecycleActive, Traffic: traffic},
			},
		}); err != nil {
			t.Fatalf("Apply rev %d failed: %v", rev, err)
		}
	}

	concOnlyV1 := &KeyTrafficLimits{PolicyID: "p", PolicyRevision: 1, MaxConcurrent: 5, ConcurrencyRuleID: "c1"}
	rpmAndConcV2 := &KeyTrafficLimits{PolicyID: "p", PolicyRevision: 2, RPM: 60, Burst: 2, MaxConcurrent: 5, RPMRuleID: "r2", ConcurrencyRuleID: "c1"}

	// Rev 1: concurrency-only (rpm=0). Open 1 active in-flight slot so st exists with !st.hasRPM.
	applySnap(1, concOnlyV1)
	req0 := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	req0.Header.Set("Authorization", "Bearer "+secret)
	d0 := store.EvaluateRequest(req0)
	if !d0.Allowed {
		t.Fatalf("d0 under Rev 1 failed: %+v", d0)
	}

	// Pause Request A right after reading Rev 1 (rpm=0).
	pauseNextEval.Store(true)
	decACh := make(chan PolicyDecision, 1)
	go func() {
		decACh <- store.EvaluateRequest(req0)
	}()
	<-reqLoadedRev1

	// Rev 2 attaches RPM=60, Burst=2 while d0 holds inFlight=1.
	applySnap(2, rpmAndConcV2)

	// Direct stale Rev 1 (rpm=0) acquire MUST fail closed without skipping RPM or mutating inFlight.
	resStale := store.limiter.acquire(keyID, 0, concOnlyV1, 1, 1, t0, t0)
	if resStale.allowed || !resStale.staleRevision || resStale.errorCode != "policy_snapshot_stale" {
		t.Fatalf("stale Rev 1 concurrency-only acquire after Rev 2 = %+v, want staleRevision=true", resStale)
	}
	if diag := store.Diagnostics(); diag.ActiveInFlight != 1 {
		t.Fatalf("stale Rev 1 mutated ActiveInFlight = %d, want 1", diag.ActiveInFlight)
	}

	// Resume Request A: reloads Rev 2, consumes token 1 of Burst=2.
	close(applyRev2Done)
	dA := <-decACh
	if !dA.Allowed || dA.Revision != 2 {
		t.Fatalf("resumed Request A = %+v, want Allowed under Rev 2", dA)
	}

	// 2nd Rev 2 request consumes token 2 of Burst=2; 3rd hits 429 rate_limit_exceeded.
	d2 := store.EvaluateRequest(req0)
	if !d2.Allowed {
		t.Fatalf("2nd Rev 2 request denied unexpectedly: %+v", d2)
	}
	d3 := store.EvaluateRequest(req0)
	if d3.Allowed || d3.StatusCode != http.StatusTooManyRequests || d3.ErrorCode != "rate_limit_exceeded" {
		t.Fatalf("3rd Rev 2 request = %+v, want 429 rate_limit_exceeded", d3)
	}

	d0.Release()
	dA.Release()
	d2.Release()
	if diag := store.Diagnostics(); diag.ActiveInFlight != 0 {
		t.Fatalf("ActiveInFlight after releases = %d, want 0", diag.ActiveInFlight)
	}
}

func TestTrafficLimiterEvictedAndDetachedBucketsStayProtectedAcrossRevisions(t *testing.T) {
	t.Parallel()

	t0 := time.UnixMilli(1_700_000_000_000)
	now := t0

	// Subcase 1: Capacity-evicted bucket followed by Apply(Rev 2) cannot be recreated by stale Rev 1.
	store := NewPolicyStore(nil, WithPolicyFailClosedOnUnknown(true))
	store.now = func() time.Time { return now }
	store.limiter = newTrafficLimiterWithCap(1)

	const keyA = "k-evict-a"
	targetShard := store.limiter.shardFor(keyA)
	var keyB string
	for i := 1; ; i++ {
		cand := fmt.Sprintf("k-evict-b-%d", i)
		if store.limiter.shardFor(cand) == targetShard {
			keyB = cand
			break
		}
	}
	secretA := "sk-evict-a"
	secretB := "sk-evict-b"
	trV1 := &KeyTrafficLimits{PolicyID: "p", PolicyRevision: 1, RPM: 60, Burst: 1, RPMRuleID: "r1"}
	trV2 := &KeyTrafficLimits{PolicyID: "p", PolicyRevision: 2, RPM: 600, Burst: 50, RPMRuleID: "r2"}

	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-evict",
		Generation:     "gen-1",
		Revision:       1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{
			{KeyID: keyA, KeyDigest: HashAPIKey(secretA), Lifecycle: KeyLifecycleActive, Traffic: trV1},
			{KeyID: keyB, KeyDigest: HashAPIKey(secretB), Lifecycle: KeyLifecycleActive, Traffic: trV1},
		},
	}); err != nil {
		t.Fatalf("Apply rev 1 failed: %v", err)
	}

	reqA := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	reqA.Header.Set("Authorization", "Bearer "+secretA)
	dA := store.EvaluateRequest(reqA)
	if !dA.Allowed {
		t.Fatalf("keyA Rev 1 failed: %+v", dA)
	}
	dA.Release()

	// Advance past full refill and admit keyB on the same shard to evict keyA.
	now = now.Add(2 * time.Second)
	reqB := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	reqB.Header.Set("Authorization", "Bearer "+secretB)
	dB := store.EvaluateRequest(reqB)
	if !dB.Allowed {
		t.Fatalf("keyB Rev 1 failed: %+v", dB)
	}
	dB.Release()
	targetShard.mu.Lock()
	_, keyAPresent := targetShard.entries[keyA]
	targetShard.mu.Unlock()
	if keyAPresent {
		t.Fatalf("expected keyA to be evicted from full shard after full refill")
	}

	// Apply Rev 2 raising keyA Burst to 50.
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-evict",
		Generation:     "gen-1",
		Revision:       2,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{
			{KeyID: keyA, KeyDigest: HashAPIKey(secretA), Lifecycle: KeyLifecycleActive, Traffic: trV2},
			{KeyID: keyB, KeyDigest: HashAPIKey(secretB), Lifecycle: KeyLifecycleActive, Traffic: trV2},
		},
	}); err != nil {
		t.Fatalf("Apply rev 2 failed: %v", err)
	}

	// Stale Rev 1 acquire for evicted keyA MUST be rejected with staleRevision=true and NOT recreate keyA.
	resStale := store.limiter.acquire(keyA, 0, trV1, 1, 1, t0, now)
	if resStale.allowed || !resStale.staleRevision || resStale.errorCode != "policy_snapshot_stale" {
		t.Fatalf("stale rev=1 acquire for evicted keyA = %+v, want staleRevision=true", resStale)
	}
	targetShard.mu.Lock()
	_, keyARecreated := targetShard.entries[keyA]
	targetShard.mu.Unlock()
	if keyARecreated {
		t.Fatalf("stale rev=1 recreated evicted keyA bucket")
	}

	// Reloaded Rev 2 EvaluateRequest reclaims now-full keyB (50 tokens at 600 RPM takes 5s)
	// and initializes keyA cleanly with Burst=50 (49 left).
	now = now.Add(5 * time.Second)
	dARev2 := store.EvaluateRequest(reqA)
	if !dARev2.Allowed || dARev2.Revision != 2 {
		t.Fatalf("keyA Rev 2 EvaluateRequest = %+v, want Allowed", dARev2)
	}
	dARev2.Release()
	targetShard.mu.Lock()
	stA := targetShard.entries[keyA]
	targetShard.mu.Unlock()
	if stA == nil || stA.bucket.capacity != 50 || math.Abs(stA.bucket.tokens-49.0) > 1e-9 {
		t.Fatalf("keyA Rev 2 bucket mismatch after eviction: %+v", stA)
	}

	// Subcase 2: Detach RPM + full prune on Rev 2 -> stale Rev 1 cannot resurrect bucket.
	now = now.Add(2 * time.Second)
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-evict",
		Generation:     "gen-1",
		Revision:       3,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{
			{KeyID: keyA, KeyDigest: HashAPIKey(secretA), Lifecycle: KeyLifecycleActive, Traffic: nil},
		},
	}); err != nil {
		t.Fatalf("Apply rev 3 detach failed: %v", err)
	}
	if diag := store.Diagnostics(); diag.TrackedKeys != 0 {
		t.Fatalf("expected detached full buckets pruned to 0, got %+v", diag)
	}
	resDetachedStale := store.limiter.acquire(keyA, 0, trV1, 1, 1, t0, now)
	if resDetachedStale.allowed || !resDetachedStale.staleRevision {
		t.Fatalf("stale rev=1 after detach prune = %+v, want staleRevision=true", resDetachedStale)
	}
	if diag := store.Diagnostics(); diag.TrackedKeys != 0 {
		t.Fatalf("stale rev=1 resurrected pruned bucket: %+v", diag)
	}
}

func TestInvalidKeyLimiterStaleSnapshotNewIPAndDisableToggle(t *testing.T) {
	t.Parallel()

	t0 := time.UnixMilli(1_700_000_000_000)
	now := t0

	// Subcase 1: Rev 1 (RPM=60, Burst=1) -> Apply Rev 2 (RPM=600, Burst=100) with brand-new IP.
	storeRaise := NewPolicyStore(nil, WithPolicyFailClosedOnUnknown(true))
	var pauseEval atomic.Bool
	evalPaused := make(chan struct{})
	applyDone := make(chan struct{})
	storeRaise.now = func() time.Time {
		if pauseEval.CompareAndSwap(true, false) {
			close(evalPaused)
			<-applyDone
		}
		return now
	}
	applyInvalidSnap := func(store *PolicyStore, rev int64, rpm, burst int) {
		t.Helper()
		var gt *GlobalTrafficLimits
		if rpm > 0 {
			gt = &GlobalTrafficLimits{InvalidKeyRPM: rpm, InvalidKeyBurst: burst}
		}
		if err := store.Apply(PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-inv-toggle",
			Generation:     "gen-1",
			Revision:       rev,
			GeneratedAtMs:  now.UnixMilli(),
			ExpiresAtMs:    now.Add(5 * time.Minute).UnixMilli(),
			GlobalTraffic:  gt,
		}); err != nil {
			t.Fatalf("Apply rev %d failed: %v", rev, err)
		}
	}

	applyInvalidSnap(storeRaise, 1, 60, 1)

	pauseEval.Store(true)
	reqNewIP := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	reqNewIP.RemoteAddr = "203.0.113.77:1234"
	reqNewIP.Header.Set("Authorization", "Bearer sk-unknown")
	decCh := make(chan PolicyDecision, 1)
	go func() {
		decCh <- storeRaise.EvaluateRequest(reqNewIP)
	}()
	<-evalPaused

	applyInvalidSnap(storeRaise, 2, 600, 100)

	// Direct stale Rev 1 call on brand-new IP must return staleRevision=true without creating a bucket.
	allowed, retry, stale := storeRaise.limiter.invalidIPs.AllowInvalidWithSnapshot("203.0.113.88", 60, 1, 1, 1, t0, now)
	if !allowed || retry != 0 || !stale || storeRaise.Diagnostics().TrackedInvalidIPs != 0 {
		t.Fatalf("stale rev=1 new IP = (%v, %d, %v) tracked=%d, want (true, 0, true) tracked=0",
			allowed, retry, stale, storeRaise.Diagnostics().TrackedInvalidIPs)
	}

	// Resume paused Rev 1 EvaluateRequest: fences, reloads Rev 2, initializes 203.0.113.77 with Burst=100 (99 left).
	close(applyDone)
	dec := <-decCh
	if dec.StatusCode != http.StatusUnauthorized || dec.ErrorCode != "client_key_unknown" {
		t.Fatalf("reloaded invalid-key decision = %+v, want 401 client_key_unknown", dec)
	}
	if storeRaise.Diagnostics().RejectedInvalidKeyRate != 0 {
		t.Fatalf("stale path bumped RejectedInvalidKeyRate = %d, want 0", storeRaise.Diagnostics().RejectedInvalidKeyRate)
	}
	storeRaise.limiter.invalidIPs.mu.Lock()
	bNew := storeRaise.limiter.invalidIPs.buckets["203.0.113.77"].bucket
	storeRaise.limiter.invalidIPs.mu.Unlock()
	if bNew.rpm != 600 || bNew.capacity != 100 || bNew.appliedRevision != 2 || math.Abs(bNew.tokens-99.0) > 1e-9 {
		t.Fatalf("brand-new IP initialized with stale burst instead of Rev 2 Burst=100: %+v", bNew)
	}

	// Subcase 2: Rev 1 (InvalidKeyRPM=60, Burst=1) -> Apply Rev 2 (InvalidKeyRPM=0 disabled)
	// -> Apply Rev 3 (InvalidKeyRPM=600, Burst=100).
	now = t0
	storeToggle := NewPolicyStore(nil, WithPolicyFailClosedOnUnknown(true))
	var pauseToggle atomic.Bool
	togglePaused := make(chan struct{})
	toggleApplyDone := make(chan struct{})
	storeToggle.now = func() time.Time {
		if pauseToggle.CompareAndSwap(true, false) {
			close(togglePaused)
			<-toggleApplyDone
		}
		return now
	}
	applyInvalidSnap(storeToggle, 1, 60, 1)

	// IP3 hits at t0 (full by t0+2s); IP1 hits at t0+1800ms (unrecovered at t0+2s: 0.2 tokens).
	reqIP3 := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	reqIP3.RemoteAddr = "203.0.113.12:1234"
	reqIP3.Header.Set("Authorization", "Bearer sk-unknown")
	if d := storeToggle.EvaluateRequest(reqIP3); d.StatusCode != http.StatusUnauthorized {
		t.Fatalf("IP3 initial attempt = %+v, want 401", d)
	}
	now = t0.Add(1800 * time.Millisecond)
	reqIP1 := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	reqIP1.RemoteAddr = "203.0.113.10:1234"
	reqIP1.Header.Set("Authorization", "Bearer sk-unknown")
	if d := storeToggle.EvaluateRequest(reqIP1); d.StatusCode != http.StatusUnauthorized {
		t.Fatalf("IP1 initial attempt = %+v, want 401", d)
	}

	// Pause Rev 1 EvaluateRequest for brand-new IP2 at t0+2s before disabling InvalidKeyRPM in Rev 2.
	now = t0.Add(2 * time.Second)
	pauseToggle.Store(true)
	reqIP2 := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	reqIP2.RemoteAddr = "203.0.113.11:1234"
	reqIP2.Header.Set("Authorization", "Bearer sk-unknown")
	decIP2Ch := make(chan PolicyDecision, 1)
	go func() {
		decIP2Ch <- storeToggle.EvaluateRequest(reqIP2)
	}()
	<-togglePaused

	// Apply Rev 2 disabling InvalidKeyRPM (0): settles existing buckets, prunes full IP3,
	// retains unrecovered IP1 with appliedRevision=2, and advances l.appliedRevision=2.
	applyInvalidSnap(storeToggle, 2, 0, 0)

	// Stale Rev 1 direct call for brand-new IP2 must return staleRevision=true with zero bucket creation.
	allowed2, retry2, stale2 := storeToggle.limiter.invalidIPs.AllowInvalidWithSnapshot("203.0.113.11", 60, 1, 1, 1, t0, now)
	if !allowed2 || retry2 != 0 || !stale2 {
		t.Fatalf("stale rev=1 after disable = (%v, %d, %v), want (true, 0, true)", allowed2, retry2, stale2)
	}
	storeToggle.limiter.invalidIPs.mu.Lock()
	_, hasIP1 := storeToggle.limiter.invalidIPs.buckets["203.0.113.10"]
	_, hasIP2 := storeToggle.limiter.invalidIPs.buckets["203.0.113.11"]
	_, hasIP3 := storeToggle.limiter.invalidIPs.buckets["203.0.113.12"]
	ip1Rev := storeToggle.limiter.invalidIPs.buckets["203.0.113.10"].bucket.appliedRevision
	invRev := storeToggle.limiter.invalidIPs.appliedRevision
	storeToggle.limiter.invalidIPs.mu.Unlock()
	if !hasIP1 || hasIP2 || hasIP3 || ip1Rev != 2 || invRev != 2 {
		t.Fatalf("unexpected disable state: hasIP1=%v hasIP2=%v hasIP3=%v ip1Rev=%d invRev=%d",
			hasIP1, hasIP2, hasIP3, ip1Rev, invRev)
	}

	// Resume paused Rev 1 IP2 EvaluateRequest: fences, reloads Rev 2 (disabled), returns 401 without creating IP2 bucket.
	close(toggleApplyDone)
	decIP2 := <-decIP2Ch
	if decIP2.StatusCode != http.StatusUnauthorized || decIP2.ErrorCode != "client_key_unknown" {
		t.Fatalf("IP2 reloaded under Rev 2 disabled = %+v, want 401 client_key_unknown", decIP2)
	}
	if diag := storeToggle.Diagnostics(); diag.TrackedInvalidIPs != 1 || diag.RejectedInvalidKeyRate != 0 {
		t.Fatalf("unexpected diagnostics after Rev 2 disable reload: %+v", diag)
	}

	// Rapidly re-enable InvalidKeyRPM in Rev 3 at t0+2100ms: IP1 still only has ~0.3 tokens (429),
	// proving disable -> re-enable cannot reset an exhausted IP early.
	now = t0.Add(2100 * time.Millisecond)
	applyInvalidSnap(storeToggle, 3, 600, 100)
	if decIP1 := storeToggle.EvaluateRequest(reqIP1); decIP1.StatusCode != http.StatusTooManyRequests || decIP1.ErrorCode != "invalid_key_rate_limited" {
		t.Fatalf("IP1 after rapid disable->re-enable = %+v, want 429 invalid_key_rate_limited", decIP1)
	}
}

func TestPolicyStoreMidApplyLinearizationFenceAndRetryBound(t *testing.T) {
	t.Parallel()

	t0 := time.UnixMilli(1_700_000_000_000)
	store := NewPolicyStore(nil, WithPolicyFailClosedOnUnknown(true))
	store.now = func() time.Time { return t0 }

	const keyID = "key-mid-apply"
	const secret = "sk-mid-apply"

	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-mid",
		Generation:     "gen-1",
		Revision:       1,
		GeneratedAtMs:  t0.UnixMilli(),
		ExpiresAtMs:    t0.Add(5 * time.Minute).UnixMilli(),
		GlobalTraffic:  &GlobalTrafficLimits{InvalidKeyRPM: 60, InvalidKeyBurst: 1},
		Keys: []PolicyKeyEntry{
			{
				KeyID:     keyID,
				KeyDigest: HashAPIKey(secret),
				Lifecycle: KeyLifecycleActive,
				Traffic:   &KeyTrafficLimits{PolicyID: "p", PolicyRevision: 1, RPM: 60, Burst: 1, RPMRuleID: "r1"},
			},
		},
	}); err != nil {
		t.Fatalf("Apply rev 1 failed: %v", err)
	}

	// Mid-Apply hook between reconcileKeys/reconcileInvalidKeys and s.current.Store(Rev 2).
	reconciledCh := make(chan struct{})
	allowPublishCh := make(chan struct{})
	store.beforeApplyPublish = func() {
		close(reconciledCh)
		<-allowPublishCh
	}

	applyErrCh := make(chan error, 1)
	go func() {
		applyErrCh <- store.Apply(PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-mid",
			Generation:     "gen-1",
			Revision:       2,
			GeneratedAtMs:  t0.UnixMilli(),
			ExpiresAtMs:    t0.Add(5 * time.Minute).UnixMilli(),
			GlobalTraffic:  &GlobalTrafficLimits{InvalidKeyRPM: 600, InvalidKeyBurst: 100},
			Keys: []PolicyKeyEntry{
				{
					KeyID:     keyID,
					KeyDigest: HashAPIKey(secret),
					Lifecycle: KeyLifecycleActive,
					Traffic:   &KeyTrafficLimits{PolicyID: "p", PolicyRevision: 2, RPM: 60, Burst: 100, RPMRuleID: "r2"},
				},
			},
		})
	}()

	<-reconciledCh
	// At this moment, shard.appliedRevision==2 and invalidIPs.appliedRevision==2,
	// applyMu is held by Apply(Rev 2), and s.current STILL points to Rev 1.
	if snap, ok := store.Snapshot(); !ok || snap.Revision != 1 {
		t.Fatalf("expected s.current still at Rev 1 before Store, got %+v (ok=%v)", snap, ok)
	}

	reqValid := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	reqValid.Header.Set("Authorization", "Bearer "+secret)
	reqInvalid := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	reqInvalid.RemoteAddr = "203.0.113.200:1234"
	reqInvalid.Header.Set("Authorization", "Bearer sk-unknown")

	validDecCh := make(chan PolicyDecision, 1)
	invalidDecCh := make(chan PolicyDecision, 1)
	go func() { validDecCh <- store.EvaluateRequest(reqValid) }()
	go func() { invalidDecCh <- store.EvaluateRequest(reqInvalid) }()

	// Neither request can complete until Apply(Rev 2) finishes publishing s.current and unlocks applyMu.
	select {
	case dec := <-validDecCh:
		t.Fatalf("valid EvaluateRequest bypassed applyMu fence before Rev 2 publish: %+v", dec)
	case dec := <-invalidDecCh:
		t.Fatalf("invalid EvaluateRequest bypassed applyMu fence before Rev 2 publish: %+v", dec)
	case <-time.After(30 * time.Millisecond):
	}
	if diag := store.Diagnostics(); diag.TrackedKeys != 0 || diag.TrackedInvalidIPs != 0 {
		t.Fatalf("fenced requests mutated limiter state prematurely: %+v", diag)
	}

	// Release Apply(Rev 2) to publish s.current and unlock applyMu.
	close(allowPublishCh)
	if err := <-applyErrCh; err != nil {
		t.Fatalf("Apply rev 2 failed: %v", err)
	}

	decValid := <-validDecCh
	decInvalid := <-invalidDecCh
	if !decValid.Allowed || decValid.Revision != 2 {
		t.Fatalf("valid decision after mid-Apply fence = %+v, want Allowed under Rev 2", decValid)
	}
	decValid.Release()
	if decInvalid.StatusCode != http.StatusUnauthorized || decInvalid.ErrorCode != "client_key_unknown" {
		t.Fatalf("invalid decision after mid-Apply fence = %+v, want 401 client_key_unknown", decInvalid)
	}

	shard := store.limiter.shardFor(keyID)
	shard.mu.Lock()
	stValid := shard.entries[keyID]
	shard.mu.Unlock()
	if stValid == nil || stValid.bucket.capacity != 100 || math.Abs(stValid.bucket.tokens-99.0) > 1e-9 {
		t.Fatalf("valid bucket after mid-Apply fence mismatch: %+v", stValid)
	}
	store.limiter.invalidIPs.mu.Lock()
	invBucket := store.limiter.invalidIPs.buckets["203.0.113.200"].bucket
	store.limiter.invalidIPs.mu.Unlock()
	if invBucket.capacity != 100 || math.Abs(invBucket.tokens-99.0) > 1e-9 {
		t.Fatalf("invalid bucket after mid-Apply fence mismatch: %+v", invBucket)
	}

	// Bounded retry exhaustion: when shard appliedRevision stays ahead of s.current across all
	// maxEvaluateStaleRetries attempts, EvaluateRequest fails closed with 503 policy_snapshot_stale
	// and zero state mutation.
	stormStore := NewPolicyStore(nil, WithPolicyFailClosedOnUnknown(true))
	stormStore.now = func() time.Time { return t0 }
	const stormKey = "key-storm"
	const stormSecret = "sk-storm"
	if err := stormStore.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-storm",
		Generation:     "gen-1",
		Revision:       1,
		GeneratedAtMs:  t0.UnixMilli(),
		ExpiresAtMs:    t0.Add(5 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{
			{
				KeyID:     stormKey,
				KeyDigest: HashAPIKey(stormSecret),
				Lifecycle: KeyLifecycleActive,
				Traffic:   &KeyTrafficLimits{PolicyID: "p", PolicyRevision: 1, RPM: 60, Burst: 10, RPMRuleID: "r"},
			},
		},
	}); err != nil {
		t.Fatalf("stormStore Apply failed: %v", err)
	}
	var attempts atomic.Int32
	stormStore.now = func() time.Time {
		rev := uint64(attempts.Add(1) + 1)
		stormStore.limiter.reconcileKeys(map[string]keyRPMConfig{
			stormKey: {rpm: 60, burst: 10},
		}, 1, rev, t0)
		return t0
	}
	reqStorm := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	reqStorm.Header.Set("Authorization", "Bearer "+stormSecret)
	decStorm := stormStore.EvaluateRequest(reqStorm)
	if decStorm.Allowed || decStorm.StatusCode != http.StatusServiceUnavailable || decStorm.ErrorCode != "policy_snapshot_stale" {
		t.Fatalf("storm exhaustion decision = %+v, want 503 policy_snapshot_stale", decStorm)
	}
	if attempts.Load() != maxEvaluateStaleRetries {
		t.Fatalf("storm retry attempts = %d, want %d", attempts.Load(), maxEvaluateStaleRetries)
	}
	if diag := stormStore.Diagnostics(); diag.ActiveInFlight != 0 || diag.TrackedKeys != 0 || diag.RejectedRateLimit != 0 || diag.RejectedConcurrency != 0 {
		t.Fatalf("storm exhaustion mutated limiter diagnostics: %+v", diag)
	}

	// Subcase 3: Stale-revision check precedes keyMaxConcurrent so loosening MaxConcurrent (1 -> 2)
	// admits a paused Rev 1 request after Apply(Rev 2) without bumping RejectedConcurrency.
	concStore := NewPolicyStore(nil, WithPolicyFailClosedOnUnknown(true))
	var pauseConcEval atomic.Bool
	concLoaded := make(chan struct{})
	concApplyDone := make(chan struct{})
	concStore.now = func() time.Time {
		if pauseConcEval.CompareAndSwap(true, false) {
			close(concLoaded)
			<-concApplyDone
		}
		return t0
	}
	const concKey = "key-conc-loosen"
	const concSecret = "sk-conc-loosen"
	applyConcSnap := func(rev int64, maxConc int) {
		t.Helper()
		if err := concStore.Apply(PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-conc-loosen",
			Generation:     "gen-1",
			Revision:       rev,
			GeneratedAtMs:  t0.UnixMilli(),
			ExpiresAtMs:    t0.Add(5 * time.Minute).UnixMilli(),
			Keys: []PolicyKeyEntry{
				{
					KeyID:     concKey,
					KeyDigest: HashAPIKey(concSecret),
					Lifecycle: KeyLifecycleActive,
					Traffic:   &KeyTrafficLimits{PolicyID: "p", PolicyRevision: rev, MaxConcurrent: maxConc, ConcurrencyRuleID: "c"},
				},
			},
		}); err != nil {
			t.Fatalf("concStore Apply rev %d failed: %v", rev, err)
		}
	}
	applyConcSnap(1, 1)
	reqConc := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	reqConc.Header.Set("Authorization", "Bearer "+concSecret)
	hold1 := concStore.EvaluateRequest(reqConc)
	if !hold1.Allowed {
		t.Fatalf("hold1 failed: %+v", hold1)
	}
	pauseConcEval.Store(true)
	hold2Ch := make(chan PolicyDecision, 1)
	go func() { hold2Ch <- concStore.EvaluateRequest(reqConc) }()
	<-concLoaded
	applyConcSnap(2, 2)
	close(concApplyDone)
	hold2 := <-hold2Ch
	if !hold2.Allowed || hold2.Revision != 2 {
		t.Fatalf("paused request after MaxConcurrent 1->2 = %+v, want Allowed under Rev 2", hold2)
	}
	if diag := concStore.Diagnostics(); diag.RejectedConcurrency != 0 || diag.ActiveInFlight != 2 {
		t.Fatalf("unexpected concurrency diagnostics after loosen reload: %+v", diag)
	}
	hold1.Release()
	hold2.Release()

	// Subcase 4: BindScope resets owner-level appliedRevision (shards, limiter, invalidIPs) so a lower
	// revision in gen-2 (Rev 1 < gen-1 Rev 10) works cleanly while gen-1 Rev 10 gets generation mismatch.
	scopeStore := NewPolicyStore(nil, WithPolicyFailClosedOnUnknown(true))
	scopeStore.now = func() time.Time { return t0 }
	scopeStore.BindScope("inst-owner-reset", "gen-1")
	if err := scopeStore.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-owner-reset",
		Generation:     "gen-1",
		Revision:       10,
		GeneratedAtMs:  t0.UnixMilli(),
		ExpiresAtMs:    t0.Add(5 * time.Minute).UnixMilli(),
		GlobalTraffic:  &GlobalTrafficLimits{InvalidKeyRPM: 60, InvalidKeyBurst: 1},
		Keys: []PolicyKeyEntry{
			{KeyID: "k-scope", KeyDigest: HashAPIKey("sk-scope"), Lifecycle: KeyLifecycleActive, Traffic: &KeyTrafficLimits{RPM: 60, Burst: 1}},
		},
	}); err != nil {
		t.Fatalf("scopeStore Apply gen-1 rev 10 failed: %v", err)
	}
	scopeStore.BindScope("inst-owner-reset", "gen-2")
	if gotLRev := scopeStore.limiter.appliedRevision.Load(); gotLRev != 0 {
		t.Fatalf("limiter.appliedRevision after BindScope = %d, want 0", gotLRev)
	}
	scopeStore.limiter.invalidIPs.mu.Lock()
	gotInvRev := scopeStore.limiter.invalidIPs.appliedRevision
	scopeStore.limiter.invalidIPs.mu.Unlock()
	if gotInvRev != 0 {
		t.Fatalf("invalidIPs.appliedRevision after BindScope = %d, want 0", gotInvRev)
	}
	if err := scopeStore.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-owner-reset",
		Generation:     "gen-2",
		Revision:       1,
		GeneratedAtMs:  t0.UnixMilli(),
		ExpiresAtMs:    t0.Add(5 * time.Minute).UnixMilli(),
		GlobalTraffic:  &GlobalTrafficLimits{InvalidKeyRPM: 600, InvalidKeyBurst: 5},
		Keys: []PolicyKeyEntry{
			{KeyID: "k-scope", KeyDigest: HashAPIKey("sk-scope"), Lifecycle: KeyLifecycleActive, Traffic: &KeyTrafficLimits{RPM: 600, Burst: 5}},
		},
	}); err != nil {
		t.Fatalf("scopeStore Apply gen-2 rev 1 failed: %v", err)
	}
	reqGen2 := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	reqGen2.Header.Set("Authorization", "Bearer sk-scope")
	if dec := scopeStore.EvaluateRequest(reqGen2); !dec.Allowed || dec.Revision != 1 {
		t.Fatalf("gen-2 rev 1 decision = %+v, want Allowed rev 1", dec)
	} else {
		dec.Release()
	}
	// Old scopeEpoch=1 acquires fail with policy_generation_mismatch even though rev 10 > 1.
	resOldScope := scopeStore.limiter.acquire("k-scope", 0, &KeyTrafficLimits{RPM: 60, Burst: 1}, 1, 10, t0, t0)
	if resOldScope.allowed || resOldScope.staleRevision || resOldScope.errorCode != "policy_generation_mismatch" {
		t.Fatalf("old scope acquire after BindScope = %+v, want policy_generation_mismatch", resOldScope)
	}

	// Subcase 5: Concurrent Apply + EvaluateRequest stress across Burst, RPM toggle, and InvalidKeyRPM toggle.
	stressStore := NewPolicyStore(nil, WithPolicyFailClosedOnUnknown(true))
	const stressKey = "key-stress-r3"
	const stressSecret = "sk-stress-r3"
	makeStressSnap := func(rev int64, rpm, burst, invRPM, invBurst int) PolicySnapshot {
		cur := time.Now()
		var tr *KeyTrafficLimits
		if rpm > 0 {
			tr = &KeyTrafficLimits{PolicyID: "p", PolicyRevision: rev, RPM: rpm, Burst: burst, RPMRuleID: "r"}
		}
		var gt *GlobalTrafficLimits
		if invRPM > 0 {
			gt = &GlobalTrafficLimits{InvalidKeyRPM: invRPM, InvalidKeyBurst: invBurst}
		}
		return PolicySnapshot{
			SchemaVersion:  PolicySnapshotSchemaVersion,
			InstallationID: "inst-stress-r3",
			Generation:     "gen-1",
			Revision:       rev,
			GeneratedAtMs:  cur.UnixMilli(),
			ExpiresAtMs:    cur.Add(5 * time.Minute).UnixMilli(),
			GlobalTraffic:  gt,
			Keys: []PolicyKeyEntry{
				{KeyID: stressKey, KeyDigest: HashAPIKey(stressSecret), Lifecycle: KeyLifecycleActive, Traffic: tr},
			},
		}
	}
	if err := stressStore.Apply(makeStressSnap(1, 600, 10, 600, 5)); err != nil {
		t.Fatalf("stressStore Apply rev 1 failed: %v", err)
	}
	var wg sync.WaitGroup
	for worker := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 200 {
				req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
				if (id+i)%3 == 0 {
					req.RemoteAddr = fmt.Sprintf("203.0.113.%d:1234", (id*7+i)%250+1)
					req.Header.Set("Authorization", "Bearer sk-unknown")
				} else {
					req.Header.Set("Authorization", "Bearer "+stressSecret)
				}
				dec := stressStore.EvaluateRequest(req)
				if dec.Allowed && dec.Release != nil {
					dec.Release()
				}
			}
		}(worker)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		configs := []struct{ rpm, burst, invRPM, invBurst int }{
			{0, 0, 0, 0},
			{6000, 100, 600, 20},
			{60, 1, 0, 0},
			{12000, 50, 1200, 10},
		}
		for i := range 24 {
			c := configs[i%len(configs)]
			if err := stressStore.Apply(makeStressSnap(int64(i+2), c.rpm, c.burst, c.invRPM, c.invBurst)); err != nil {
				t.Errorf("stressStore Apply rev %d failed: %v", i+2, err)
			}
			time.Sleep(100 * time.Microsecond)
		}
	}()
	wg.Wait()
	if diag := stressStore.Diagnostics(); diag.ActiveInFlight != 0 {
		t.Fatalf("stressStore ActiveInFlight = %d, want 0", diag.ActiveInFlight)
	}
}
