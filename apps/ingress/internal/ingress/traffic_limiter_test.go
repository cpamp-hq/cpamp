package ingress

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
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

func TestTrafficLimiterStreamingChunkedBodyLimitEnforces413OnEarlyUpstreamResponse(t *testing.T) {
	t.Parallel()

	now := time.Now()
	const largeCap = 5 << 20 // 5 MiB (> 4 MiB chunked pre-read threshold; uses streaming path)
	if largeCap <= maxChunkedPreReadBytes {
		t.Fatalf("test invariant violated: largeCap %d must exceed maxChunkedPreReadBytes %d", largeCap, maxChunkedPreReadBytes)
	}

	store := NewPolicyStore(nil, WithPolicyFailClosedOnUnknown(true))
	keySecret := "sk-large-early-400"
	if err := store.Apply(PolicySnapshot{
		SchemaVersion:  PolicySnapshotSchemaVersion,
		InstallationID: "inst-stream-early-400",
		Revision:       1,
		GeneratedAtMs:  now.UnixMilli(),
		ExpiresAtMs:    now.Add(2 * time.Minute).UnixMilli(),
		Keys: []PolicyKeyEntry{
			{
				KeyID:     "k-large-early-400",
				KeyDigest: HashAPIKey(keySecret),
				Lifecycle: KeyLifecycleActive,
				Traffic: &KeyTrafficLimits{
					PolicyID:            "pol-stream-early-400",
					PolicyRevision:      7,
					MaxRequestBodyBytes: largeCap,
					BodySizeRuleID:      "rule-body-early-400",
				},
			},
		},
	}); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	const partialUpstreamRead = 32 << 10
	var upstreamPartialBytes atomic.Int64
	var upstreamEarlyResponses atomic.Int32
	handler, _ := newTestGatewayHandler(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Read only a partial prefix and preemptively write 400 Bad Request headers.
		n, _ := io.CopyN(io.Discard, r.Body, partialUpstreamRead)
		upstreamPartialBytes.Add(n)
		upstreamEarlyResponses.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Connection", "close")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":"upstream_early_bad_request"}`)
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
	}), store)

	proxy, ok := handler.gateway.(*httputil.ReverseProxy)
	if !ok {
		t.Fatalf("handler.gateway type = %T, want *httputil.ReverseProxy", handler.gateway)
	}
	baseTransport := proxy.Transport
	var roundTripReturned400 atomic.Bool
	var sawMaxBytesErr atomic.Bool
	var upstreamBodyClosed atomic.Bool
	proxy.Transport = roundTripperFunc(func(outreq *http.Request) (*http.Response, error) {
		const partialForward = 64 << 10
		partial := make([]byte, partialForward)
		if _, err := io.ReadFull(outreq.Body, partial); err != nil {
			return nil, err
		}

		pr, pw := io.Pipe()
		upstreamReq := outreq.Clone(outreq.Context())
		upstreamReq.Body = pr
		upstreamReq.ContentLength = -1

		writerDone := make(chan struct{})
		go func() {
			defer close(writerDone)
			_, _ = pw.Write(partial)
		}()

		res, err := baseTransport.RoundTrip(upstreamReq)
		_ = pw.Close()
		<-writerDone
		if err != nil {
			return nil, err
		}
		if res.StatusCode == http.StatusBadRequest {
			roundTripReturned400.Store(true)
		}

		// Drain the remaining streaming request body through Ingress's real
		// boundedBodyReader/http.MaxBytesReader so state.exceeded flips true
		// while RoundTrip still returns upstream's early 400 response.
		_, readErr := io.Copy(io.Discard, outreq.Body)
		var maxErr *http.MaxBytesError
		if errors.As(readErr, &maxErr) {
			sawMaxBytesErr.Store(true)
		}

		res.Request = outreq
		res.Body = &closeTrackingReadCloser{
			ReadCloser: res.Body,
			closed:     &upstreamBodyClosed,
		}
		return res, nil
	})

	ingressSrv := httptest.NewServer(handler)
	defer ingressSrv.Close()

	// 1) Oversized chunked body (> 5 MiB) with early upstream 400 response must
	// deterministically yield 413 request_body_too_large and count exactly once.
	req, err := http.NewRequest(http.MethodPost, ingressSrv.URL+"/v1/chat/completions", io.NopCloser(&repeatingReader{
		remaining: largeCap + (256 << 10),
		b:         'q',
	}))
	if err != nil {
		t.Fatalf("new oversized request: %v", err)
	}
	req.ContentLength = -1
	req.Header.Set("Authorization", "Bearer "+keySecret)

	res, err := ingressSrv.Client().Do(req)
	if err != nil {
		t.Fatalf("oversized request failed: %v", err)
	}
	rawBody, err := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if err != nil {
		t.Fatalf("read oversized response body: %v", err)
	}
	if res.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized early-400 status = %d body=%q, want 413 request_body_too_large", res.StatusCode, string(rawBody))
	}
	errBody := decodePolicyErrorResponse(t, bytes.NewReader(rawBody))

	if !roundTripReturned400.Load() {
		t.Fatalf("test setup failed: expected RoundTrip to return upstream early 400 response")
	}
	if !sawMaxBytesErr.Load() {
		t.Fatalf("test setup failed: expected boundedBodyReader to observe *http.MaxBytesError")
	}
	if upstreamPartialBytes.Load() != partialUpstreamRead || upstreamEarlyResponses.Load() != 1 {
		t.Fatalf("upstream partial=%d responses=%d, want %d and 1",
			upstreamPartialBytes.Load(), upstreamEarlyResponses.Load(), partialUpstreamRead)
	}
	if !upstreamBodyClosed.Load() {
		t.Fatalf("expected discarded upstream 400 response body to be closed")
	}
	if res.StatusCode != http.StatusRequestEntityTooLarge ||
		errBody.Error.Code != "request_body_too_large" ||
		errBody.Error.RuleID != "rule-body-early-400" ||
		errBody.Error.PolicyRevision != 7 {
		t.Fatalf("oversized early-400 response = %d %+v, want 413 request_body_too_large rule-body-early-400 rev 7",
			res.StatusCode, errBody)
	}

	waitUntil(t, 2*time.Second, func() bool {
		return store.Diagnostics().ActiveInFlight == 0
	}, "ActiveInFlight did not return to 0 after early-400 streaming 413")
	if diag := store.Diagnostics(); diag.RejectedBodyTooLarge != 1 {
		t.Fatalf("RejectedBodyTooLarge = %d, want 1", diag.RejectedBodyTooLarge)
	}

	// 2) Within-limit chunked body with early upstream 400 must still pass through
	// 400 without incrementing RejectedBodyTooLarge.
	okReq, err := http.NewRequest(http.MethodPost, ingressSrv.URL+"/v1/chat/completions", io.NopCloser(&repeatingReader{
		remaining: 128 << 10,
		b:         'k',
	}))
	if err != nil {
		t.Fatalf("new within-limit request: %v", err)
	}
	okReq.ContentLength = -1
	okReq.Header.Set("Authorization", "Bearer "+keySecret)

	okRes, err := ingressSrv.Client().Do(okReq)
	if err != nil {
		t.Fatalf("within-limit request failed: %v", err)
	}
	okBody, _ := io.ReadAll(okRes.Body)
	_ = okRes.Body.Close()
	if okRes.StatusCode != http.StatusBadRequest || !strings.Contains(string(okBody), "upstream_early_bad_request") {
		t.Fatalf("within-limit early-400 response = %d %q, want 400 upstream_early_bad_request", okRes.StatusCode, string(okBody))
	}
	waitUntil(t, 2*time.Second, func() bool {
		return store.Diagnostics().ActiveInFlight == 0
	}, "ActiveInFlight did not return to 0 after within-limit 400")
	if diag := store.Diagnostics(); diag.RejectedBodyTooLarge != 1 {
		t.Fatalf("RejectedBodyTooLarge after within-limit 400 = %d, want 1", diag.RejectedBodyTooLarge)
	}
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
