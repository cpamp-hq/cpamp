package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/config"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/identity"
	repo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/freshkeys"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/sqlite"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/security"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/fresh"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/freshkeys"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/legacypreflight"
)

func TestServeClientKeyGovernanceExternalModeUnsupported(t *testing.T) {
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "manager.db"))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := sqlite.Migrate(db); err != nil {
		t.Fatalf("sqlite.Migrate: %v", err)
	}
	protector, err := security.NewProtector([]byte("external-governance-test-key-32!"))
	if err != nil {
		t.Fatalf("security.NewProtector: %v", err)
	}

	svc := freshkeys.New(repo.New(db), protector)
	reqID, _ := identity.NewAPIKeyID()
	created, _, err := svc.CreateNamed(context.Background(), string(reqID), "External Key")
	if err != nil {
		t.Fatalf("CreateNamed: %v", err)
	}

	for _, tc := range []struct {
		name   string
		method string
		action string
		body   string
	}{
		{"pause", http.MethodPost, "pause", ""},
		{"resume", http.MethodPost, "resume", ""},
		{"expiry", http.MethodPut, "expiry", `{"expiresAtMs":1700000060000}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(tc.method, "/api-keys/"+string(created.Key.ID)+"/"+tc.action, bytes.NewBufferString(tc.body))
			if tc.body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
			serveClientKeyGovernance(rec, req, svc, true, string(created.Key.ID), tc.action)
			if rec.Code != http.StatusNotImplemented {
				t.Fatalf("external %s status = %d (%s), want 501", tc.action, rec.Code, rec.Body.String())
			}
			var errResp governanceErrorResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &errResp); err != nil {
				t.Fatalf("decode error response: %v", err)
			}
			if errResp.Code != governanceUnsupportedExternalCode {
				t.Fatalf("error code = %q, want %q", errResp.Code, governanceUnsupportedExternalCode)
			}
		})
	}
}

func TestFreshGovernancePolicySnapshotHTTP(t *testing.T) {
	paths := legacypreflight.DefaultPaths(filepath.Join(t.TempDir(), "manager.sqlite"))
	paths.Config = filepath.Join(filepath.Dir(paths.Database), "config.json")
	opened, err := fresh.Open(t.Context(), paths, fresh.OpenOptions{Initialize: true, AdminKey: strategyTestAdmin})
	if err != nil {
		t.Fatalf("fresh.Open: %v", err)
	}
	t.Cleanup(func() { _ = opened.Close() })
	app := newFreshApplication(opened, config.Config{}, nil)
	reqID, _ := identity.NewAPIKeyID()
	created, _, err := app.keys.CreateNamed(context.Background(), string(reqID), "Managed Key")
	if err != nil {
		t.Fatalf("CreateNamed: %v", err)
	}

	newLoopbackReq := func(method, target string) *http.Request {
		req := httptest.NewRequest(method, target, nil)
		req.RemoteAddr = "127.0.0.1:12345"
		return req
	}

	// Non-GET from loopback rejected with 405.
	postRec := httptest.NewRecorder()
	app.ServeHTTP(postRec, newLoopbackReq(http.MethodPost, freshkeys.PolicySnapshotPath))
	if postRec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST %s = %d, want 405", freshkeys.PolicySnapshotPath, postRec.Code)
	}

	// Query string rejected with 404.
	queryRec := httptest.NewRecorder()
	app.ServeHTTP(queryRec, newLoopbackReq(http.MethodGet, freshkeys.PolicySnapshotPath+"?foo=bar"))
	if queryRec.Code != http.StatusNotFound {
		t.Fatalf("GET %s?foo=bar = %d, want 404", freshkeys.PolicySnapshotPath, queryRec.Code)
	}

	// GET snapshot from IPv4 loopback succeeds with strict schema and revision 2 (bumped by CreateNamed).
	getRec := httptest.NewRecorder()
	app.ServeHTTP(getRec, newLoopbackReq(http.MethodGet, freshkeys.PolicySnapshotPath))
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d %s, want 200", freshkeys.PolicySnapshotPath, getRec.Code, getRec.Body.String())
	}
	var snap1 freshkeys.PolicySnapshot
	dec := json.NewDecoder(bytes.NewReader(getRec.Body.Bytes()))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&snap1); err != nil {
		t.Fatalf("strict decode snapshot 1: %v (%s)", err, getRec.Body.String())
	}
	if freshkeys.PolicySnapshotSchemaVersion != 3 {
		t.Fatalf("PolicySnapshotSchemaVersion = %d, want 3", freshkeys.PolicySnapshotSchemaVersion)
	}
	if snap1.SchemaVersion != freshkeys.PolicySnapshotSchemaVersion || snap1.InstallationID == "" || snap1.Generation == "" || snap1.Revision != 2 || len(snap1.Keys) != 1 || snap1.Keys[0].Lifecycle != "active" {
		t.Fatalf("unexpected snapshot 1: %+v", snap1)
	}

	// GET snapshot from IPv6 loopback also succeeds.
	ipv6Req := httptest.NewRequest(http.MethodGet, freshkeys.PolicySnapshotPath, nil)
	ipv6Req.RemoteAddr = "[::1]:12345"
	ipv6Rec := httptest.NewRecorder()
	app.ServeHTTP(ipv6Rec, ipv6Req)
	if ipv6Rec.Code != http.StatusOK {
		t.Fatalf("GET %s from [::1] = %d %s, want 200", freshkeys.PolicySnapshotPath, ipv6Rec.Code, ipv6Rec.Body.String())
	}

	// Pause via managed governance handler -> revision increments to 2 and lifecycle becomes paused.
	pauseRec := httptest.NewRecorder()
	pauseReq := httptest.NewRequest(http.MethodPost, "/api-keys/"+string(created.Key.ID)+"/pause", nil)
	serveClientKeyGovernance(pauseRec, pauseReq, app.keys, false, string(created.Key.ID), "pause")
	if pauseRec.Code != http.StatusOK {
		t.Fatalf("managed pause = %d %s, want 200", pauseRec.Code, pauseRec.Body.String())
	}
	var pauseResp governanceKeyResponse
	if err := json.Unmarshal(pauseRec.Body.Bytes(), &pauseResp); err != nil {
		t.Fatalf("decode pause response: %v (%s)", err, pauseRec.Body.String())
	}
	if !pauseResp.Paused || pauseResp.EnforcementStatus != "pending" {
		t.Fatalf("pause response = %+v, want paused=true enforcementStatus=pending", pauseResp)
	}

	getRec2 := httptest.NewRecorder()
	app.ServeHTTP(getRec2, newLoopbackReq(http.MethodGet, freshkeys.PolicySnapshotPath))
	if getRec2.Code != http.StatusOK {
		t.Fatalf("GET %s after pause = %d %s, want 200", freshkeys.PolicySnapshotPath, getRec2.Code, getRec2.Body.String())
	}
	var snap2 freshkeys.PolicySnapshot
	dec2 := json.NewDecoder(bytes.NewReader(getRec2.Body.Bytes()))
	dec2.DisallowUnknownFields()
	if err := dec2.Decode(&snap2); err != nil {
		t.Fatalf("strict decode snapshot 2: %v", err)
	}
	if snap2.Revision != snap1.Revision+1 {
		t.Fatalf("snapshot revision = %d, want %d", snap2.Revision, snap1.Revision+1)
	}
	if len(snap2.Keys) != 1 || snap2.Keys[0].Lifecycle != "paused" {
		t.Fatalf("snapshot keys after pause = %+v, want paused", snap2.Keys)
	}
}

func TestGovernancePolicySnapshotLoopbackRestriction(t *testing.T) {
	paths := legacypreflight.DefaultPaths(filepath.Join(t.TempDir(), "manager.sqlite"))
	paths.Config = filepath.Join(filepath.Dir(paths.Database), "config.json")
	opened, err := fresh.Open(t.Context(), paths, fresh.OpenOptions{Initialize: true, AdminKey: strategyTestAdmin})
	if err != nil {
		t.Fatalf("fresh.Open: %v", err)
	}
	t.Cleanup(func() { _ = opened.Close() })

	freshApp := newFreshApplication(opened, config.Config{}, nil)
	upgradeApp := &upgradeCanonicalServer{}

	handlers := []struct {
		name    string
		handler http.Handler
	}{
		{name: "fresh", handler: freshApp},
		{name: "upgrade", handler: upgradeApp},
	}
	nonLoopbackAddrs := []string{
		"192.0.2.1:1234",
		"10.0.0.5:4321",
		"[2001:db8::1]:443",
		"",
	}

	for _, h := range handlers {
		for _, addr := range nonLoopbackAddrs {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, freshkeys.PolicySnapshotPath, nil)
			req.RemoteAddr = addr
			h.handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("%s GET %s from %q = %d %s, want 403", h.name, freshkeys.PolicySnapshotPath, addr, rec.Code, rec.Body.String())
			}
			var errResp governanceErrorResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &errResp); err != nil {
				t.Fatalf("%s decode 403 body for %q: %v (%s)", h.name, addr, err, rec.Body.String())
			}
			if errResp.Code != governanceInternalForbiddenCode {
				t.Fatalf("%s 403 code for %q = %q, want %q", h.name, addr, errResp.Code, governanceInternalForbiddenCode)
			}
		}
	}
}

func TestServeClientKeyGovernanceDisabledByEnv(t *testing.T) {
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "manager.db"))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := sqlite.Migrate(db); err != nil {
		t.Fatalf("sqlite.Migrate: %v", err)
	}
	protector, err := security.NewProtector([]byte("disabled-governance-test-key-32!"))
	if err != nil {
		t.Fatalf("security.NewProtector: %v", err)
	}

	svc := freshkeys.New(repo.New(db), protector)
	reqID, _ := identity.NewAPIKeyID()
	created, _, err := svc.CreateNamed(context.Background(), string(reqID), "Disabled Env Key")
	if err != nil {
		t.Fatalf("CreateNamed: %v", err)
	}

	for _, envVal := range []string{"false", "FALSE", "0", "off", "OFF", "no", "No"} {
		t.Run("env="+envVal, func(t *testing.T) {
			t.Setenv("CPAMP_POLICY_SNAPSHOT_ENABLED", envVal)
			for _, tc := range []struct {
				name   string
				method string
				action string
				body   string
			}{
				{"pause", http.MethodPost, "pause", ""},
				{"resume", http.MethodPost, "resume", ""},
				{"expiry", http.MethodPut, "expiry", `{"expiresAtMs":1700000060000}`},
			} {
				t.Run(tc.name, func(t *testing.T) {
					rec := httptest.NewRecorder()
					req := httptest.NewRequest(tc.method, "/api-keys/"+string(created.Key.ID)+"/"+tc.action, bytes.NewBufferString(tc.body))
					if tc.body != "" {
						req.Header.Set("Content-Type", "application/json")
					}
					serveClientKeyGovernance(rec, req, svc, false, string(created.Key.ID), tc.action)
					if rec.Code != http.StatusNotImplemented {
						t.Fatalf("disabled %s status = %d (%s), want 501", tc.action, rec.Code, rec.Body.String())
					}
					var errResp governanceErrorResponse
					if err := json.Unmarshal(rec.Body.Bytes(), &errResp); err != nil {
						t.Fatalf("decode error response: %v", err)
					}
					if errResp.Code != governanceEnforcementDisabledCode {
						t.Fatalf("error code = %q, want %q", errResp.Code, governanceEnforcementDisabledCode)
					}
				})
			}
		})
	}
}

func TestWritePolicySnapshotJSONCapacityFailClosed(t *testing.T) {
	snap := freshkeys.PolicySnapshot{
		SchemaVersion:  freshkeys.PolicySnapshotSchemaVersion,
		InstallationID: "inst-cap",
		Generation:     "gen-cap",
		Revision:       3,
		GeneratedAtMS:  1700000000000,
		ExpiresAtMS:    1700000060000,
		Keys: []freshkeys.PolicySnapshotKey{
			{
				KeyID:       "key-1",
				KeyDigest:   strings.Repeat("a", 64),
				Lifecycle:   freshkeys.PolicyLifecycleActive,
				ExpiresAtMS: 0,
			},
			{
				KeyID:       "key-2",
				KeyDigest:   strings.Repeat("b", 64),
				Lifecycle:   freshkeys.PolicyLifecyclePaused,
				ExpiresAtMS: 0,
			},
		},
	}

	t.Run("within budget serves complete snapshot", func(t *testing.T) {
		rec := httptest.NewRecorder()
		writePolicySnapshotJSON(rec, snap)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d (%s), want 200", rec.Code, rec.Body.String())
		}
		var decoded freshkeys.PolicySnapshot
		if err := json.Unmarshal(rec.Body.Bytes(), &decoded); err != nil {
			t.Fatalf("decode snapshot: %v", err)
		}
		if len(decoded.Keys) != 2 {
			t.Fatalf("keys = %d, want 2", len(decoded.Keys))
		}
	})

	t.Run("exceeding budget fails closed without silent truncation", func(t *testing.T) {
		rec := httptest.NewRecorder()
		writePolicySnapshotJSONWithLimit(rec, snap, 128)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("oversized status = %d (%s), want 503", rec.Code, rec.Body.String())
		}
		var errResp governanceErrorResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &errResp); err != nil {
			t.Fatalf("decode error response: %v", err)
		}
		if errResp.Code != governanceSnapshotTooLargeCode {
			t.Fatalf("error code = %q, want %q", errResp.Code, governanceSnapshotTooLargeCode)
		}
		if errResp.Capacity == nil {
			t.Fatalf("capacity diagnostics missing on 503 response: %s", rec.Body.String())
		}
		if errResp.Capacity.EncodedBytes <= errResp.Capacity.MaxBytes {
			t.Fatalf("capacity encodedBytes=%d, want > maxBytes=%d", errResp.Capacity.EncodedBytes, errResp.Capacity.MaxBytes)
		}
		if errResp.Capacity.KeyCount != 2 || errResp.Capacity.ActiveKeyCount != 1 ||
			errResp.Capacity.RevokedEntryCount != 0 || errResp.Capacity.RecoveryHint == "" {
			t.Fatalf("unexpected capacity diagnostics: %+v", errResp.Capacity)
		}
	})
}

// TestGovernancePolicySnapshotWireBudgetOverflowAndRecoveryContract exercises
// the full fail-closed 4 MiB wire-budget contract end to end:
//  1. A realistic snapshot over the configured limit is refused with HTTP 503
//     policy_snapshot_too_large plus structured capacity diagnostics (counts of
//     keys, pools, durable-retain entries, retired history, encoded vs max
//     bytes, and an actionable recovery hint), with zero silent key truncation.
//  2. Simulated operator remediation (trimming keys/rules back under budget)
//     makes the next request succeed with HTTP 200 and the complete snapshot.
func TestGovernancePolicySnapshotWireBudgetOverflowAndRecoveryContract(t *testing.T) {
	const (
		activeKeys      = 30
		retiredKeys     = 6
		constrainedKeys = 12 // active keys with per-key ACL/traffic/soft-quota payload
		poolCount       = 4
	)
	// Build a realistic ~several-hundred-KiB snapshot with large but legal ACLs,
	// then enforce a smaller test budget so overflow/recovery is exercised
	// deterministically without allocating multi-megabyte fixtures.
	buildSnapshot := func(active, constrained int) freshkeys.PolicySnapshot {
		snap := freshkeys.PolicySnapshot{
			SchemaVersion:  freshkeys.PolicySnapshotSchemaVersion,
			InstallationID: "inst-wire-budget",
			Generation:     "gen-wire-budget",
			Revision:       7,
			GeneratedAtMS:  1700000000000,
			ExpiresAtMS:    1700000060000,
			DurableRetain:  &freshkeys.PolicySnapshotDurableRetain{},
		}
		// Pools: each carries a couple of quota rules.
		for p := range poolCount {
			poolID := fmt.Sprintf("pool-%02d", p)
			pool := freshkeys.PolicySnapshotPool{
				PoolID:       poolID,
				PoolRevision: 1,
				RequestQuota: []freshkeys.PolicySnapshotQuotaRule{
					{
						RuleID:      fmt.Sprintf("pool-%02d-rule-00", p),
						Enforcement: "hard",
						Durability:  "runtime_local",
						Limit:       1_000_000,
						Window:      freshkeys.PolicySnapshotQuotaWindow{Kind: "lifetime"},
					},
					{
						RuleID:      fmt.Sprintf("pool-%02d-rule-01", p),
						Enforcement: "soft",
						Durability:  "none",
						Limit:       10_000_000,
						Window:      freshkeys.PolicySnapshotQuotaWindow{Kind: "rolling", DurationMS: 3_600_000},
					},
				},
			}
			snap.Pools = append(snap.Pools, pool)
			snap.DurableRetain.LivePoolRuleKeys = append(snap.DurableRetain.LivePoolRuleKeys,
				pool.RequestQuota[0].RuleID,
				pool.RequestQuota[1].RuleID,
			)
		}
		// Active keys. Only |constrained| of them carry heavy per-key payload to
		// keep fixture build fast while still modelling realistic ACL/traffic rule
		// growth.
		for i := range active {
			keyID := fmt.Sprintf("active-key-%04d", i)
			entry := freshkeys.PolicySnapshotKey{
				KeyID:     keyID,
				KeyDigest: strings.Repeat("a", 64),
				Lifecycle: freshkeys.PolicyLifecycleActive,
				PoolIDs:   []string{"pool-00", "pool-01"},
			}
			if i < constrained {
				entryModelLimits := make([]freshkeys.PolicySnapshotModelTraffic, 0, 4)
				for m := range 4 {
					entryModelLimits = append(entryModelLimits, freshkeys.PolicySnapshotModelTraffic{
						RuleID: fmt.Sprintf("key-%04d-model-%02d", i, m),
						Model:  fmt.Sprintf("model-allowlist-entry-%02d", m),
						RPM:    60, Burst: 120, RPS: 10, RPSBurst: 20,
					})
				}
				entry.ModelAccess = &freshkeys.PolicySnapshotKeyModelAccess{
					PolicyID:       fmt.Sprintf("policy-%02d", i%poolCount),
					PolicyRevision: 1,
					RuleID:         fmt.Sprintf("key-%04d-model-access", i),
					Mode:           "allowlist",
					Models:         []string{"gpt-4o", "gpt-4.1", "claude-sonnet-4", "gemini-2.5-pro"},
				}
				entry.Traffic = &freshkeys.PolicySnapshotKeyTraffic{
					PolicyID:         fmt.Sprintf("policy-%02d", i%poolCount),
					PolicyRevision:   1,
					RPM:              60,
					Burst:            120,
					RPS:              10,
					RPSBurst:         20,
					MaxConcurrent:    8,
					MaxWSConnections: 4,
					ModelLimits:      entryModelLimits,
				}
				entry.RequestQuota = &freshkeys.PolicySnapshotKeyRequestQuota{
					PolicyID:       fmt.Sprintf("policy-%02d", i%poolCount),
					PolicyRevision: 1,
					Rules: []freshkeys.PolicySnapshotQuotaRule{{
						RuleID:      fmt.Sprintf("key-%04d-request-rule", i),
						Enforcement: "hard",
						Durability:  "runtime_local",
						Limit:       10_000,
						Window:      freshkeys.PolicySnapshotQuotaWindow{Kind: "rolling", DurationMS: 3_600_000},
					}},
				}
				snap.DurableRetain.LivePolicyRuleKeys = append(snap.DurableRetain.LivePolicyRuleKeys,
					entry.RequestQuota.Rules[0].RuleID)
			}
			snap.Keys = append(snap.Keys, entry)
		}
		// Retired history: revoked tombstones appended after active keys.
		for i := range retiredKeys {
			snap.Keys = append(snap.Keys, freshkeys.PolicySnapshotKey{
				KeyID:     fmt.Sprintf("retired-key-%04d", i),
				KeyDigest: strings.Repeat("b", 64),
				Lifecycle: freshkeys.PolicyLifecycleRevoked,
			})
		}
		snap.DurableRetain.LiveKeyIDs = make([]string, 0, active)
		for i := range active {
			snap.DurableRetain.LiveKeyIDs = append(snap.DurableRetain.LiveKeyIDs, fmt.Sprintf("active-key-%04d", i))
		}
		return snap
	}

	fullSnap := buildSnapshot(activeKeys, constrainedKeys)
	fullRaw, err := json.Marshal(fullSnap)
	if err != nil {
		t.Fatalf("marshal full snapshot: %v", err)
	}
	// Enforce a budget strictly below the full payload but well above the
	// remediated payload.
	maxBytes := len(fullRaw) - 1024
	remediatedSnap := buildSnapshot(constrainedKeys, 0)
	remediRaw, err := json.Marshal(remediatedSnap)
	if err != nil {
		t.Fatalf("marshal remediated snapshot: %v", err)
	}
	if len(remediRaw) >= maxBytes {
		t.Fatalf("test fixture invalid: remediated=%d must be < maxBytes=%d < full=%d", len(remediRaw), maxBytes, len(fullRaw))
	}

	// --- 1. Fail-closed overflow with structured diagnostics -----------------
	overflowRec := httptest.NewRecorder()
	writePolicySnapshotJSONWithLimit(overflowRec, fullSnap, maxBytes)
	if overflowRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("overflow status = %d (%s), want 503", overflowRec.Code, overflowRec.Body.String())
	}
	var errResp governanceErrorResponse
	if err := json.Unmarshal(overflowRec.Body.Bytes(), &errResp); err != nil {
		t.Fatalf("decode overflow response: %v (%s)", err, overflowRec.Body.String())
	}
	if errResp.Code != governanceSnapshotTooLargeCode {
		t.Fatalf("overflow code = %q, want %q", errResp.Code, governanceSnapshotTooLargeCode)
	}
	if errResp.Detail != governanceSnapshotTooLargeDetail {
		t.Fatalf("overflow detail = %q, want %q", errResp.Detail, governanceSnapshotTooLargeDetail)
	}
	if !strings.Contains(errResp.Detail, "never silently truncated") || !strings.Contains(errResp.Detail, "/internal/governance/status") {
		t.Fatalf("overflow detail missing fail-closed/recovery guidance: %q", errResp.Detail)
	}
	cap := errResp.Capacity
	if cap == nil {
		t.Fatalf("overflow capacity diagnostics = nil, want structured capacity block")
	}
	if cap.EncodedBytes != len(fullRaw) || cap.MaxBytes != maxBytes || cap.EncodedBytes <= cap.MaxBytes {
		t.Fatalf("capacity bytes encoded=%d max=%d (fullRaw=%d), want encoded>max and matching", cap.EncodedBytes, cap.MaxBytes, len(fullRaw))
	}
	if cap.KeyCount != activeKeys+retiredKeys {
		t.Fatalf("capacity keyCount = %d, want %d", cap.KeyCount, activeKeys+retiredKeys)
	}
	if cap.ActiveKeyCount != activeKeys {
		t.Fatalf("capacity activeKeyCount = %d, want %d", cap.ActiveKeyCount, activeKeys)
	}
	if cap.RevokedEntryCount != retiredKeys {
		t.Fatalf("capacity revokedEntryCount = %d, want %d", cap.RevokedEntryCount, retiredKeys)
	}
	if cap.PoolCount != poolCount {
		t.Fatalf("capacity poolCount = %d, want %d", cap.PoolCount, poolCount)
	}
	if cap.DurableRetainKeys != activeKeys {
		t.Fatalf("capacity durableRetainKeys = %d, want %d", cap.DurableRetainKeys, activeKeys)
	}
	wantRetainRules := len(fullSnap.DurableRetain.LivePolicyRuleKeys) + len(fullSnap.DurableRetain.LivePoolRuleKeys)
	if cap.DurableRetainRules != wantRetainRules {
		t.Fatalf("capacity durableRetainRules = %d, want %d", cap.DurableRetainRules, wantRetainRules)
	}
	if strings.TrimSpace(cap.RecoveryHint) == "" {
		t.Fatalf("capacity recoveryHint is empty")
	}
	// Zero silent truncation: the oversized snapshot itself still contains every
	// key emitted by the builder; Manager refuses to serve any partial payload.
	if len(fullSnap.Keys) != activeKeys+retiredKeys {
		t.Fatalf("fullSnap keys=%d, want %d", len(fullSnap.Keys), activeKeys+retiredKeys)
	}
	if len(fullSnap.DurableRetain.LiveKeyIDs) != activeKeys {
		t.Fatalf("fullSnap durableRetain keys=%d, want %d", len(fullSnap.DurableRetain.LiveKeyIDs), activeKeys)
	}
	if strings.Contains(overflowRec.Body.String(), "active-key-0000") {
		t.Fatalf("503 response must not leak partial/truncated snapshot payload: %s", overflowRec.Body.String())
	}

	// --- 2. Operator remediation restores HTTP 200 with complete snapshot ----
	recoverRec := httptest.NewRecorder()
	writePolicySnapshotJSONWithLimit(recoverRec, remediatedSnap, maxBytes)
	if recoverRec.Code != http.StatusOK {
		t.Fatalf("remediated status = %d (%s), want 200", recoverRec.Code, recoverRec.Body.String())
	}
	var decoded freshkeys.PolicySnapshot
	dec := json.NewDecoder(bytes.NewReader(recoverRec.Body.Bytes()))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&decoded); err != nil {
		t.Fatalf("strict decode remediated snapshot: %v", err)
	}
	if len(decoded.Keys) != constrainedKeys+retiredKeys {
		t.Fatalf("remediated snapshot keys=%d, want %d", len(decoded.Keys), constrainedKeys+retiredKeys)
	}
	if decoded.DurableRetain == nil || len(decoded.DurableRetain.LiveKeyIDs) != constrainedKeys {
		t.Fatalf("remediated durableRetain keys=%d, want %d", len(decoded.DurableRetain.LiveKeyIDs), constrainedKeys)
	}
	// Every retained key must be present, complete, and unmodified.
	for i := range constrainedKeys {
		wantID := fmt.Sprintf("active-key-%04d", i)
		if decoded.Keys[i].KeyID != wantID || decoded.Keys[i].Lifecycle != freshkeys.PolicyLifecycleActive {
			t.Fatalf("remediated keys[%d] = %+v, want %s active", i, decoded.Keys[i], wantID)
		}
	}
	for i := range retiredKeys {
		if decoded.Keys[constrainedKeys+i].Lifecycle != freshkeys.PolicyLifecycleRevoked {
			t.Fatalf("remediated retired keys[%d] lifecycle = %q, want revoked", i, decoded.Keys[constrainedKeys+i].Lifecycle)
		}
	}
}
