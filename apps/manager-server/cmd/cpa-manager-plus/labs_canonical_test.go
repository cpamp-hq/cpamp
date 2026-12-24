package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/config"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/bootstrap"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/http/middleware"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/httpapi"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/freshstore"
	sqliterepo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/sqlite"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/upgradeoperation"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/bootstrapdiscovery"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/fresh"
	labssvc "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/labs"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/freshkeyapply"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/legacypreflight"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/store"
)

func newLabsTestFixtureRegistry(t *testing.T) *labssvc.Registry {
	t.Helper()
	reg, err := labssvc.NewRegistry(labssvc.FeatureDefinition{
		ID:            "fixture_lab",
		Lifecycle:     labssvc.LifecycleExperimental,
		Kind:          labssvc.KindPage,
		DefaultConfig: json.RawMessage(`{"mode":"safe"}`),
		ValidateConfig: func(_ context.Context, raw json.RawMessage) error {
			var cfg struct {
				Mode string `json:"mode"`
			}
			_ = json.Unmarshal(raw, &cfg)
			if cfg.Mode == "invalid" {
				return errors.New("mode invalid is not permitted")
			}
			return nil
		},
	})
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	return reg
}

func seedFreshLabsApp(
	t *testing.T,
	controlPrefix string,
	strategy bootstrap.CPAStrategy,
	routingCommitted bool,
	productComplete bool,
	adminKey string,
) (*freshApplication, *fresh.Opened, sqliterepo.InspectionPaths) {
	t.Helper()
	prevDist := testUpgradeFullWebDist
	testUpgradeFullWebDist = fstest.MapFS{
		"index.html": {Data: []byte("<!doctype html><html><body>__CPAMP_ROUTING_CONTEXT__</body></html>")},
	}
	t.Cleanup(func() { testUpgradeFullWebDist = prevDist })

	paths := legacypreflight.DefaultPaths(filepath.Join(t.TempDir(), "manager.sqlite"))
	paths.Config = filepath.Join(filepath.Dir(paths.Database), "config.json")
	opened, err := fresh.Open(t.Context(), paths, fresh.OpenOptions{Initialize: true, AdminKey: adminKey})
	if err != nil {
		t.Fatalf("fresh.Open: %v", err)
	}
	t.Cleanup(func() { _ = opened.Close() })

	app := newFreshApplication(opened, config.Config{}, nil)
	protected, err := app.protector.ProtectString("cpa-mgmt-test-key")
	if err != nil {
		t.Fatalf("protect key: %v", err)
	}
	const (
		testArtifactDigest = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		testExternalURL    = "http://127.0.0.1:18318"
		testAdoptSourceURL = "http://127.0.0.1:18319"
	)
	op := opened.Record.Operation
	if _, err := app.store.Update(t.Context(), op.Identity, op.Revision, func(r *freshstore.Record) error {
		r.Operation.Routing.OperationID = op.Identity.OperationID
		r.Operation.Routing.Revision = 1
		r.Operation.Routing.Target = controlPrefix
		if routingCommitted {
			r.Operation.Routing.Stage = bootstrap.PrefixCommitted
			r.Operation.Routing.Committed = true
		} else {
			r.Operation.Routing.Stage = bootstrap.PrefixRouteActivated
			r.Operation.Routing.Committed = false
		}
		switch strategy {
		case bootstrap.NewManaged:
			r.Operation.Strategy = bootstrap.FreshStrategyCheckpoint{
				Strategy:         bootstrap.NewManaged,
				Stage:            "committed",
				TargetIdentity:   "managed-labs-test",
				TargetArtifactID: testArtifactDigest,
				TargetGeneration: 1,
			}
			r.Operation.Routing.InferenceTarget = "/inf-labs-test"
			r.Operation.Routing.InferenceCommitted = routingCommitted
		case bootstrap.AdoptExisting:
			rule, ok := bootstrap.FreshAdoptionRule(bootstrap.AdoptionRefClientAPIKeys)
			if !ok {
				return errors.New("failed to resolve adoption rule")
			}
			keyDecision, ok := bootstrap.FreshAdoptionDecision(bootstrap.AdoptionRefClientAPIKeys, bootstrap.AdoptionResourceDecision{
				ResourceRef:       bootstrap.AdoptionRefClientAPIKeys,
				Kind:              rule.Kind,
				Scope:             rule.Scope,
				ReadEvidenceRef:   "preflight:read",
				ReplayEvidenceRef: "preflight:replay",
				VerifyEvidenceRef: "preflight:verify",
				Qualification:     bootstrap.CapabilityQualified,
				Disposition:       bootstrap.Migrate,
			})
			if !ok {
				return errors.New("failed to construct adoption decision")
			}
			r.Operation.Strategy = bootstrap.FreshStrategyCheckpoint{
				Strategy:                      bootstrap.AdoptExisting,
				Stage:                         "committed",
				TargetIdentity:                "adopt-labs-test",
				TargetArtifactID:              testArtifactDigest,
				TargetGeneration:              1,
				SourceClass:                   bootstrap.AdoptNetworkExisting,
				SourceIdentity:                freshkeyapply.ExternalIdentity(testAdoptSourceURL),
				DestinationConnectionIdentity: freshkeyapply.ExternalIdentity(testExternalURL),
				AdoptionResources:             []bootstrap.ResourceRef{bootstrap.AdoptionRefClientAPIKeys},
				AdoptionDecisions:             []bootstrap.AdoptionResourceDecision{keyDecision},
			}
			r.AdoptionCiphertext = protected
			r.Connection = &model.ManagerCPAConnectionConfig{CPABaseURL: testExternalURL, ManagementKey: protected}
			r.Operation.Routing.InferenceTarget = "/inf-labs-test"
			r.Operation.Routing.InferenceCommitted = routingCommitted
		case bootstrap.ConnectExternal:
			r.Operation.Strategy = bootstrap.FreshStrategyCheckpoint{
				Strategy:         bootstrap.ConnectExternal,
				Stage:            "committed",
				TargetIdentity:   freshkeyapply.ExternalIdentity(testExternalURL),
				TargetGeneration: 1,
			}
			r.Connection = &model.ManagerCPAConnectionConfig{CPABaseURL: testExternalURL, ManagementKey: protected}
		}
		r.Operation.ProductComplete = productComplete
		return nil
	}); err != nil {
		t.Fatalf("seed fresh state: %v", err)
	}
	if routingCommitted {
		app.routingCommitted.Store(true)
	}
	return app, opened, paths
}

func newCompletedUpgradeLabsHandler(
	t *testing.T,
	controlPrefix string,
	external bool,
) (*upgradeCanonicalServer, http.Handler, string) {
	t.Helper()
	prevDist := testUpgradeFullWebDist
	testUpgradeFullWebDist = fstest.MapFS{
		"index.html": {Data: []byte("<!doctype html><html><body>__CPAMP_ROUTING_CONTEXT__</body></html>")},
	}
	t.Cleanup(func() { testUpgradeFullWebDist = prevDist })

	var (
		st       *store.Store
		cfg      config.Config
		adminKey string
	)
	if external {
		st, cfg, adminKey = seedCompletedExternalUpgradeStore(t, controlPrefix, "http://127.0.0.1:18318")
	} else {
		st, cfg, adminKey = seedCompletedManagedUpgradeStore(t, controlPrefix, "/upg-inf-labs")
	}

	serverApp := httpapi.New(cfg, st, nil)
	var canonical *upgradeCanonicalServer
	if err := attachCompletedUpgradeRouting(
		t.Context(),
		cfg,
		st,
		serverApp,
		func(context.Context) bool { return true },
		upgradeCanonicalDependencies{CanonicalOut: &canonical},
	); err != nil {
		t.Fatalf("attachCompletedUpgradeRouting: %v", err)
	}
	if canonical == nil {
		t.Fatal("expected non-nil upgradeCanonicalServer")
	}
	return canonical, serverApp.Handler(), adminKey
}

func doCanonicalRequest(
	handler http.Handler,
	method string,
	target string,
	authHeader string,
	body string,
	extraHeaders map[string]string,
) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	if authHeader != "" {
		req.Header.Set("Authorization", authHeader)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func exerciseLabsAdminFlow(t *testing.T, handler http.Handler, prefix, adminBearer string) {
	t.Helper()

	// 1. GET /api/v2/labs
	rec := doCanonicalRequest(handler, http.MethodGet, prefix+"/api/v2/labs", adminBearer, "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /labs status=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("GET /labs Cache-Control=%q, want no-store", got)
	}
	if got := rec.Header().Get("X-Robots-Tag"); !strings.Contains(got, "noindex") {
		t.Fatalf("GET /labs X-Robots-Tag=%q, want noindex", got)
	}
	var listResp struct {
		Features []labssvc.FeatureState `json:"features"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil || len(listResp.Features) != 1 {
		t.Fatalf("unexpected list response: err=%v body=%s", err, rec.Body.String())
	}
	if listResp.Features[0].ID != "fixture_lab" || listResp.Features[0].Enabled || listResp.Features[0].Revision != 0 {
		t.Fatalf("unexpected initial feature: %+v", listResp.Features[0])
	}

	// 2. PUT /api/v2/labs/fixture_lab/enabled (0 -> 1)
	rec = doCanonicalRequest(handler, http.MethodPut, prefix+"/api/v2/labs/fixture_lab/enabled", adminBearer, `{"enabled":true,"expected_revision":0}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT enabled status=%d body=%s", rec.Code, rec.Body.String())
	}
	var st labssvc.FeatureState
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil || !st.Enabled || !st.Effective || st.Revision != 1 {
		t.Fatalf("unexpected enabled state: err=%v st=%+v", err, st)
	}

	// 3. Stale CAS PUT -> 409
	rec = doCanonicalRequest(handler, http.MethodPut, prefix+"/api/v2/labs/fixture_lab/enabled", adminBearer, `{"enabled":false,"expected_revision":0}`, nil)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"lab_revision_conflict"`) {
		t.Fatalf("stale CAS status=%d body=%s want 409 lab_revision_conflict", rec.Code, rec.Body.String())
	}

	// 4. PUT /api/v2/labs/fixture_lab/config (1 -> 2)
	rec = doCanonicalRequest(handler, http.MethodPut, prefix+"/api/v2/labs/fixture_lab/config", adminBearer, `{"config":{"mode":"fast","extra_keep":123},"expected_revision":1}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT config status=%d body=%s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil || !st.Enabled || st.Revision != 2 || string(st.Config) != `{"mode":"fast","extra_keep":123}` {
		t.Fatalf("unexpected config state: err=%v st=%+v config=%s", err, st, string(st.Config))
	}

	// 5. GET /api/v2/labs/fixture_lab
	rec = doCanonicalRequest(handler, http.MethodGet, prefix+"/api/v2/labs/fixture_lab", adminBearer, "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET single status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 6. Unknown feature ID -> 404
	rec = doCanonicalRequest(handler, http.MethodGet, prefix+"/api/v2/labs/unknown_id", adminBearer, "", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("GET unknown status=%d want 404", rec.Code)
	}
}

func assertLabsSecurityNegatives(t *testing.T, handler http.Handler, prefix, adminBearer string) {
	t.Helper()

	// Unauthenticated -> 401
	for _, tc := range []struct {
		method, path, body string
	}{
		{http.MethodGet, prefix + "/api/v2/labs", ""},
		{http.MethodPut, prefix + "/api/v2/labs/fixture_lab/enabled", `{"enabled":true,"expected_revision":0}`},
	} {
		rec := doCanonicalRequest(handler, tc.method, tc.path, "", tc.body, nil)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("unauth %s %s status=%d want 401", tc.method, tc.path, rec.Code)
		}
		recBad := doCanonicalRequest(handler, tc.method, tc.path, "Bearer wrong-admin-key", tc.body, nil)
		if recBad.Code != http.StatusUnauthorized {
			t.Fatalf("wrong bearer %s %s status=%d want 401", tc.method, tc.path, recBad.Code)
		}
	}

	// Cross-site admin requests -> 403
	recNullOrigin := doCanonicalRequest(handler, http.MethodGet, prefix+"/api/v2/labs", adminBearer, "", map[string]string{
		"Origin": "null",
	})
	if recNullOrigin.Code != http.StatusForbidden {
		t.Fatalf("Origin: null status=%d want 403", recNullOrigin.Code)
	}
	recCrossSite := doCanonicalRequest(handler, http.MethodPut, prefix+"/api/v2/labs/fixture_lab/enabled", adminBearer, `{"enabled":true,"expected_revision":0}`, map[string]string{
		"Sec-Fetch-Site": "cross-site",
		"Sec-Fetch-Dest": "empty",
	})
	if recCrossSite.Code != http.StatusForbidden {
		t.Fatalf("Sec-Fetch-Site: cross-site status=%d want 403", recCrossSite.Code)
	}

	assertMalformedLabsTargetsReturn404NoStore(t, handler, prefix, adminBearer)

	// Wrong/missing control prefixes -> 404.
	for _, badPrefixTarget := range []string{
		"/api/v2/labs",
		"/wrong-prefix/api/v2/labs",
	} {
		rec := doCanonicalRequest(handler, http.MethodGet, badPrefixTarget, adminBearer, "", nil)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("bad prefix target %q status=%d want 404 body=%s", badPrefixTarget, rec.Code, rec.Body.String())
		}
	}

	// Legacy / proxy bridge routes must NEVER expose Labs (non-bypass) or mutate state.
	beforeRec := doCanonicalRequest(handler, http.MethodGet, prefix+"/api/v2/labs/fixture_lab", adminBearer, "", nil)
	if beforeRec.Code != http.StatusOK {
		t.Fatalf("snapshot before bridge checks status=%d", beforeRec.Code)
	}
	beforeBody := beforeRec.Body.String()
	for _, legacyTarget := range []string{
		prefix + "/api/v2/cpamp/labs",
		prefix + "/api/v2/cpamp/usage-service/labs",
		"/usage-service/labs",
		"/v0/management/labs",
	} {
		rec := doCanonicalRequest(handler, http.MethodGet, legacyTarget, adminBearer, "", nil)
		if rec.Code != http.StatusNotFound && rec.Code != http.StatusUnauthorized && rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("legacy/proxy route %q status=%d want 404/401/503 body=%s", legacyTarget, rec.Code, rec.Body.String())
		}
		recPut := doCanonicalRequest(handler, http.MethodPut, legacyTarget+"/fixture_lab/enabled", adminBearer, `{"enabled":false,"expected_revision":2}`, nil)
		if recPut.Code != http.StatusNotFound && recPut.Code != http.StatusUnauthorized && recPut.Code != http.StatusServiceUnavailable {
			t.Fatalf("legacy/proxy write %q status=%d want 404/401/503 body=%s", legacyTarget, recPut.Code, recPut.Body.String())
		}
	}
	afterRec := doCanonicalRequest(handler, http.MethodGet, prefix+"/api/v2/labs/fixture_lab", adminBearer, "", nil)
	if afterRec.Code != http.StatusOK || afterRec.Body.String() != beforeBody {
		t.Fatalf("legacy/proxy routes mutated Labs state:\nbefore: %s\nafter:  %s", beforeBody, afterRec.Body.String())
	}
}

func assertTrialHoldBlocksLabsWrites(t *testing.T, inner http.Handler, prefix, adminBearer string) {
	t.Helper()
	// Exercise production startupHTTPHandler + newTrialHoldServerHandler wiring.
	startup := newStartupHTTPHandler(bootstrapdiscovery.Unavailable())
	startup.SetCompleted()
	startup.SetReady(inner)
	t.Setenv("CPAMP_TRIAL_HOLD", "1")
	trialHandler, cleanup := newTrialHoldServerHandler(startup)
	t.Cleanup(cleanup)

	// GET remains readable under TrialHoldGate.
	recGet := doCanonicalRequest(trialHandler, http.MethodGet, prefix+"/api/v2/labs", adminBearer, "", nil)
	if recGet.Code != http.StatusOK {
		t.Fatalf("TrialHold GET /labs status=%d want 200 body=%s", recGet.Code, recGet.Body.String())
	}
	beforeBody := recGet.Body.String()

	// PUT enabled & config are blocked with 503 upgrade_trial_verifying and cause zero mutations.
	for _, tc := range []struct {
		path, body string
	}{
		{prefix + "/api/v2/labs/fixture_lab/enabled", `{"enabled":false,"expected_revision":2}`},
		{prefix + "/api/v2/labs/fixture_lab/config", `{"config":{"mode":"safe"},"expected_revision":2}`},
	} {
		rec := doCanonicalRequest(trialHandler, http.MethodPut, tc.path, adminBearer, tc.body, nil)
		if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), middleware.TrialHoldErrorCode) {
			t.Fatalf("TrialHold PUT %s status=%d body=%s want 503 %s", tc.path, rec.Code, rec.Body.String(), middleware.TrialHoldErrorCode)
		}
	}
	afterGet := doCanonicalRequest(trialHandler, http.MethodGet, prefix+"/api/v2/labs", adminBearer, "", nil)
	if afterGet.Code != http.StatusOK || afterGet.Body.String() != beforeBody {
		t.Fatalf("TrialHold allowed mutation:\nbefore: %s\nafter:  %s", beforeBody, afterGet.Body.String())
	}
}

func TestFreshCanonicalLabsAllCompletedProfilesAndRestartPersistence(t *testing.T) {
	const adminKey = "cpamp_FreshLabsAdmin0123456789!"
	const adminBearer = "Bearer " + adminKey

	profiles := []struct {
		name     string
		strategy bootstrap.CPAStrategy
		prefix   string
	}{
		{name: "NewManaged", strategy: bootstrap.NewManaged, prefix: "/fresh-new-labs"},
		{name: "AdoptExisting", strategy: bootstrap.AdoptExisting, prefix: "/fresh-adopt-labs"},
		{name: "ConnectExternal", strategy: bootstrap.ConnectExternal, prefix: "/AZaz09-._~$&+,/:;=@"},
	}

	for _, prof := range profiles {
		t.Run(prof.name, func(t *testing.T) {
			app, opened, paths := seedFreshLabsApp(t, prof.prefix, prof.strategy, true, true, adminKey)

			// Default production registry exposes zero features.
			defRec := doCanonicalRequest(app, http.MethodGet, prof.prefix+"/api/v2/labs", adminBearer, "", nil)
			if defRec.Code != http.StatusOK || strings.TrimSpace(defRec.Body.String()) != `{"features":[]}` {
				t.Fatalf("default production registry: status=%d body=%s", defRec.Code, defRec.Body.String())
			}

			// Swap in side-effect-free test fixture registry sharing the real SQLite store.
			app.setLabsRegistry(newLabsTestFixtureRegistry(t))
			exerciseLabsAdminFlow(t, app, prof.prefix, adminBearer)
			assertLabsSecurityNegatives(t, app, prof.prefix, adminBearer)
			assertTrialHoldBlocksLabsWrites(t, app, prof.prefix, adminBearer)

			// Reopen Fresh store to verify persistence across process restart.
			if err := opened.Close(); err != nil {
				t.Fatalf("close first fresh opened: %v", err)
			}
			reopened, err := fresh.Open(t.Context(), paths, fresh.OpenOptions{})
			if err != nil {
				t.Fatalf("reopen fresh: %v", err)
			}
			t.Cleanup(func() { _ = reopened.Close() })
			app2 := newFreshApplication(reopened, config.Config{}, nil)
			app2.setLabsRegistry(newLabsTestFixtureRegistry(t))

			recAfter := doCanonicalRequest(app2, http.MethodGet, prof.prefix+"/api/v2/labs/fixture_lab", adminBearer, "", nil)
			if recAfter.Code != http.StatusOK {
				t.Fatalf("after restart GET status=%d body=%s", recAfter.Code, recAfter.Body.String())
			}
			var st labssvc.FeatureState
			if err := json.Unmarshal(recAfter.Body.Bytes(), &st); err != nil {
				t.Fatalf("decode after restart: %v", err)
			}
			if !st.Enabled || !st.Effective || st.Revision != 2 || string(st.Config) != `{"mode":"fast","extra_keep":123}` {
				t.Fatalf("state lost across restart: %+v config=%s", st, string(st.Config))
			}
		})
	}
}

func TestFreshCanonicalLabsPreCompleteReturns428AndRejectsFreshSession(t *testing.T) {
	const adminKey = "cpamp_FreshLabsPreAdmin0123456789!"
	const adminBearer = "Bearer " + adminKey
	const prefix = "/fresh-precomplete"

	// Case 1: Routing committed, ProductComplete=false -> Admin Bearer gets 428, zero writes.
	app, _, _ := seedFreshLabsApp(t, prefix, bootstrap.NewManaged, true, false, adminKey)
	app.setLabsRegistry(newLabsTestFixtureRegistry(t))

	for _, tc := range []struct {
		method, path, body string
	}{
		{http.MethodGet, prefix + "/api/v2/labs", ""},
		{http.MethodGet, prefix + "/api/v2/labs/fixture_lab", ""},
		{http.MethodPut, prefix + "/api/v2/labs/fixture_lab/enabled", `{"enabled":true,"expected_revision":0}`},
		{http.MethodPut, prefix + "/api/v2/labs/fixture_lab/config", `{"config":{"mode":"fast"},"expected_revision":0}`},
	} {
		rec := doCanonicalRequest(app, tc.method, tc.path, adminBearer, tc.body, nil)
		if rec.Code != http.StatusPreconditionRequired {
			t.Fatalf("pre-complete %s %s status=%d want 428 body=%s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Fatalf("pre-complete %s %s Cache-Control=%q want no-store", tc.method, tc.path, got)
		}
	}

	// Verify zero DB writes happened while pre-complete.
	st, err := app.labs.Get(t.Context(), "fixture_lab")
	if err != nil || st.Enabled || st.Revision != 0 {
		t.Fatalf("pre-complete request mutated state: st=%+v err=%v", st, err)
	}

	// Case 2: Fresh continuation session token (not Admin Bearer) -> 401.
	recFreshTok := doCanonicalRequest(app, http.MethodGet, prefix+"/api/v2/labs", "Fresh dummy-continuation-token", "", nil)
	if recFreshTok.Code != http.StatusUnauthorized {
		t.Fatalf("Fresh session token status=%d want 401", recFreshTok.Code)
	}

	// Case 3: Pre-commit (Routing.Committed=false) -> Admin Bearer gets 401,
	// and malformed Labs targets under the pending target prefix return 404 + no-store.
	preCommitApp, _, _ := seedFreshLabsApp(t, prefix, bootstrap.NewManaged, false, false, adminKey)
	preCommitApp.setLabsRegistry(newLabsTestFixtureRegistry(t))
	recPreCommit := doCanonicalRequest(preCommitApp, http.MethodGet, prefix+"/api/v2/labs", adminBearer, "", nil)
	if recPreCommit.Code != http.StatusUnauthorized {
		t.Fatalf("pre-commit Admin Bearer status=%d want 401", recPreCommit.Code)
	}
	assertMalformedLabsTargetsReturn404NoStore(t, preCommitApp, prefix, adminBearer)
}

func malformedLabsTargets(prefix string) []string {
	return []string{
		prefix + "/api/v2/labs/",
		prefix + "/api/v2/labs/fixture_lab/",
		prefix + "/api/v2/labs/%2e%2e/operation",
		prefix + "/api/v2/labs/fixture_lab%2fenabled",
		prefix + "/api/v2/labs/fixture_lab;x=1",
		prefix + "/api/v2/labs;x=1",
		prefix + "/api/v2/%6cabs",
		prefix + "/api/v2/foo/../labs",
		prefix + "/api//v2/labs",
		prefix + "//api/v2/labs",
		prefix + "/api/./v2/labs",
		prefix + "/api/.;x=1/v2/labs",
		prefix + "/api;x=1/v2/labs",
		prefix + "/%61pi/v2/labs",
		prefix + "/api/%762/labs",
		prefix + "/api/v2//labs",
		prefix + "/foo/../api/v2/labs",
		prefix + "/api/v2/..;x=1/../labs",
		prefix + "/api/v2/foo/..;x=1/labs",
		prefix + "/api/../api/v2/labs/../operation",
	}
}

func assertMalformedLabsTargetsReturn404NoStore(t *testing.T, handler http.Handler, prefix, adminBearer string) {
	t.Helper()
	for _, badLabsTarget := range malformedLabsTargets(prefix) {
		rec := doCanonicalRequest(handler, http.MethodGet, badLabsTarget, adminBearer, "", nil)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("bad labs target %q status=%d want 404 body=%s", badLabsTarget, rec.Code, rec.Body.String())
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Fatalf("bad labs target %q Cache-Control=%q want no-store", badLabsTarget, got)
		}
	}
}

func TestUpgradeCanonicalLabsCompletedManagedAndExternalProfiles(t *testing.T) {
	profiles := []struct {
		name     string
		external bool
		prefix   string
	}{
		{name: "Managed", external: false, prefix: "/upg-managed-labs"},
		{name: "External", external: true, prefix: "/upg-ext-labs"},
		{name: "SemicolonPrefix", external: false, prefix: "/upg;labs_ctrl"},
	}

	for _, prof := range profiles {
		t.Run(prof.name, func(t *testing.T) {
			canonical, handler, adminKey := newCompletedUpgradeLabsHandler(t, prof.prefix, prof.external)
			adminBearer := "Bearer " + adminKey

			// Default production registry exposes zero features.
			defRec := doCanonicalRequest(handler, http.MethodGet, prof.prefix+"/api/v2/labs", adminBearer, "", nil)
			if defRec.Code != http.StatusOK || strings.TrimSpace(defRec.Body.String()) != `{"features":[]}` {
				t.Fatalf("default production registry: status=%d body=%s", defRec.Code, defRec.Body.String())
			}

			canonical.setLabsRegistry(newLabsTestFixtureRegistry(t))
			exerciseLabsAdminFlow(t, handler, prof.prefix, adminBearer)
			assertLabsSecurityNegatives(t, handler, prof.prefix, adminBearer)
			assertTrialHoldBlocksLabsWrites(t, handler, prof.prefix, adminBearer)
		})
	}
}

func TestUpgradeCanonicalLabsPreCompleteFailsClosed(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "usage.sqlite")
	sqlDB, err := sqliterepo.Open(dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })

	st := store.New(sqlDB)
	repo := upgradeoperation.New(sqlDB)
	if err := repo.Put(t.Context(), model.UpgradeOperation{
		Stage:            model.UpgradeStageCPAImport,
		LastForwardStage: model.UpgradeStageCPAImport,
		ControlBasePath:  "/upg-incomplete",
		RoutingCommitted: true,
		CreatedAtMS:      1000,
		UpdatedAtMS:      1000,
	}); err != nil {
		t.Fatalf("seed incomplete upgrade row: %v", err)
	}

	cfg := config.Config{DBPath: dbPath}
	serverApp := httpapi.New(cfg, st, nil)
	attachErr := attachCompletedUpgradeRouting(t.Context(), cfg, st, serverApp, nil)
	if attachErr == nil {
		t.Fatal("expected attachCompletedUpgradeRouting to fail closed for incomplete upgrade")
	}

	rec := doCanonicalRequest(serverApp.Handler(), http.MethodGet, "/upg-incomplete/api/v2/labs", "Bearer any", "", nil)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("incomplete upgrade /labs status=%d want 503 body=%s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("incomplete upgrade Cache-Control=%q want no-store", got)
	}
}

func TestUpgradeCanonicalLabsFailsClosedWhenAuthorityDriftsAfterAttach(t *testing.T) {
	const prefix = "/upg-drift-labs"
	canonical, handler, adminKey := newCompletedUpgradeLabsHandler(t, prefix, false)
	adminBearer := "Bearer " + adminKey
	canonical.setLabsRegistry(newLabsTestFixtureRegistry(t))

	// Sanity check: works while authority is valid.
	recOK := doCanonicalRequest(handler, http.MethodGet, prefix+"/api/v2/labs", adminBearer, "", nil)
	if recOK.Code != http.StatusOK {
		t.Fatalf("initial GET /labs status=%d want 200", recOK.Code)
	}

	// Corrupt/regress upgrade_operations stage in SQLite after attachment.
	if _, err := canonical.db.SQLDB().ExecContext(
		t.Context(),
		`update upgrade_operations set stage = ?`,
		string(model.UpgradeStageCPAImport),
	); err != nil {
		t.Fatalf("regress upgrade_operations stage: %v", err)
	}

	recAfter := doCanonicalRequest(handler, http.MethodGet, prefix+"/api/v2/labs", adminBearer, "", nil)
	if recAfter.Code != http.StatusServiceUnavailable || !strings.Contains(recAfter.Body.String(), `"upgrade_authority_unavailable"`) {
		t.Fatalf("drifted authority GET /labs status=%d body=%s want 503 upgrade_authority_unavailable", recAfter.Code, recAfter.Body.String())
	}
	if got := recAfter.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("drifted authority Cache-Control=%q want no-store", got)
	}
}
