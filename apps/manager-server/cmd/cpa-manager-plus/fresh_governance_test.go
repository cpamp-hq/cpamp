package main

import (
	"bytes"
	"context"
	"encoding/json"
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
	if freshkeys.PolicySnapshotSchemaVersion != 2 {
		t.Fatalf("PolicySnapshotSchemaVersion = %d, want 2", freshkeys.PolicySnapshotSchemaVersion)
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
	})
}
