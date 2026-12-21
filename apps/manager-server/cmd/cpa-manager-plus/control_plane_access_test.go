package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/app"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/bootstrap"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/identity"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/http/router"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/httpapi"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/freshstore"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/freshkeyapply"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/freshkeys"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/freshrouting"
)

func newControlPlaneReq(method, target, remoteAddr string, authHeaders ...string) *http.Request {
	req := httptest.NewRequest(method, target, nil)
	req.RemoteAddr = remoteAddr
	for _, h := range authHeaders {
		req.Header.Add("Authorization", h)
	}
	return req
}

func assertControlPlaneJSONError(t *testing.T, rec *httptest.ResponseRecorder, wantStatus int, wantCode string, wantDetail string) {
	t.Helper()
	if rec.Code != wantStatus {
		t.Fatalf("status = %d (%s), want %d", rec.Code, rec.Body.String(), wantStatus)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
	if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, "application/json") {
		t.Fatalf("Content-Type = %q, want application/json*", got)
	}
	var errResp governanceErrorResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &errResp); err != nil {
		t.Fatalf("decode JSON error: %v (%s)", err, rec.Body.String())
	}
	if errResp.Code != wantCode {
		t.Fatalf("error code = %q, want %q (body=%s)", errResp.Code, wantCode, rec.Body.String())
	}
	if wantDetail != "" && errResp.Detail != wantDetail {
		t.Fatalf("error detail = %q, want %q", errResp.Detail, wantDetail)
	}
	if errResp.Detail == "" {
		t.Fatalf("error detail is empty: %s", rec.Body.String())
	}
}

func newManagedUpgradeControlPlaneHandler(t *testing.T) http.Handler {
	t.Helper()
	t.Setenv("CPAMP_INGRESS_CONTROL_URL", "")
	t.Setenv("CPAMP_PUBLIC_ORIGIN", "")
	prevDist := testUpgradeFullWebDist
	testUpgradeFullWebDist = fstest.MapFS{
		"index.html": {Data: []byte("<!doctype html><html><body>upgrade</body></html>")},
	}
	t.Cleanup(func() { testUpgradeFullWebDist = prevDist })

	st, cfg, _ := seedCompletedManagedUpgradeStore(t, "/upg-console", "/upg-inference")
	serverApp := httpapi.New(cfg, st, nil)
	var canon *upgradeCanonicalServer
	if err := attachCompletedUpgradeRouting(context.Background(), cfg, st, serverApp, func(context.Context) bool { return true }, upgradeCanonicalDependencies{
		CanonicalOut: &canon,
	}); err != nil {
		t.Fatalf("attachCompletedUpgradeRouting(managed): %v", err)
	}
	t.Cleanup(func() { canon.Wait() })
	return serverApp.Handler()
}

func newExternalUpgradeControlPlaneHandler(t *testing.T) http.Handler {
	t.Helper()
	t.Setenv("CPAMP_INGRESS_CONTROL_URL", "")
	t.Setenv("CPAMP_PUBLIC_ORIGIN", "")
	prevDist := testUpgradeFullWebDist
	testUpgradeFullWebDist = fstest.MapFS{
		"index.html": {Data: []byte("<!doctype html><html><body>upgrade</body></html>")},
	}
	t.Cleanup(func() { testUpgradeFullWebDist = prevDist })

	st, cfg, _ := seedCompletedExternalUpgradeStore(t, "/ext-console", "http://127.0.0.1:18317")
	serverApp := httpapi.New(cfg, st, nil)
	var canon *upgradeCanonicalServer
	if err := attachCompletedUpgradeRouting(context.Background(), cfg, st, serverApp, nil, upgradeCanonicalDependencies{
		CanonicalOut: &canon,
	}); err != nil {
		t.Fatalf("attachCompletedUpgradeRouting(external): %v", err)
	}
	t.Cleanup(func() { canon.Wait() })
	return serverApp.Handler()
}

func TestSecBatch3ControlPlaneInternalAuthAllRouteFamilies(t *testing.T) {
	t.Setenv("CPAMP_POLICY_SNAPSHOT_ENABLED", "true")

	freshApp := newInstallationTestApplication(t)
	reqID, _ := identity.NewAPIKeyID()
	if _, _, err := freshApp.keys.CreateNamed(context.Background(), string(reqID), "Batch3 Key"); err != nil {
		t.Fatalf("CreateNamed: %v", err)
	}
	upgradeHandler := newManagedUpgradeControlPlaneHandler(t)
	startupUnready := newStartupHTTPHandler(bootstrap.PublicDiscovery{})
	startupBootstrapUI := newStartupHTTPHandler(bootstrap.PublicDiscovery{})
	startupBootstrapUI.projectionMu.Lock()
	startupBootstrapUI.readOnlyDiscovery = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	startupBootstrapUI.readOnlyShell = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	startupBootstrapUI.projectionMu.Unlock()
	legacyHandler := router.New(&app.Context{})

	type routeFamily struct {
		name               string
		handler            http.Handler
		wantAuthorityOK    int
		wantSnapshotOK     int
		checkBootstrapJSON bool
	}
	families := []routeFamily{
		{name: "fresh", handler: freshApp, wantAuthorityOK: http.StatusOK, wantSnapshotOK: http.StatusOK},
		{name: "upgrade", handler: upgradeHandler, wantAuthorityOK: http.StatusOK, wantSnapshotOK: http.StatusOK},
		{name: "startup_unready", handler: startupUnready, wantAuthorityOK: http.StatusServiceUnavailable, wantSnapshotOK: http.StatusServiceUnavailable},
		{name: "startup_bootstrap_ui", handler: startupBootstrapUI, wantAuthorityOK: http.StatusNotFound, wantSnapshotOK: http.StatusServiceUnavailable, checkBootstrapJSON: true},
		{name: "legacy_router", handler: legacyHandler, wantAuthorityOK: http.StatusNoContent, wantSnapshotOK: http.StatusServiceUnavailable},
	}

	nonLoopbackAddrs := []string{
		"192.0.2.1:1234",
		"10.0.0.5:4321",
		"[2001:db8::1]:443",
		"",
	}
	loopbackAddrs := []string{
		"127.0.0.1:12345",
		"[::1]:12345",
		"[::ffff:127.0.0.1]:12345",
	}

	t.Run("unset_token_enforces_loopback_across_all_4_route_families", func(t *testing.T) {
		t.Setenv(freshrouting.ManagerInternalTokenEnv, "")
		for _, fam := range families {
			t.Run(fam.name, func(t *testing.T) {
				for _, addr := range nonLoopbackAddrs {
					// Authority endpoint rejects non-loopback with 403.
					authRec := httptest.NewRecorder()
					fam.handler.ServeHTTP(authRec, newControlPlaneReq(http.MethodGet, freshrouting.AuthorityPath, addr))
					assertControlPlaneJSONError(t, authRec, http.StatusForbidden, freshrouting.InternalEndpointForbiddenCode, "")

					// Policy-snapshot endpoint rejects non-loopback with 403.
					snapRec := httptest.NewRecorder()
					fam.handler.ServeHTTP(snapRec, newControlPlaneReq(http.MethodGet, freshkeys.PolicySnapshotPath, addr))
					assertControlPlaneJSONError(t, snapRec, http.StatusForbidden, freshrouting.InternalEndpointForbiddenCode, "")
				}

				for _, addr := range loopbackAddrs {
					authRec := httptest.NewRecorder()
					fam.handler.ServeHTTP(authRec, newControlPlaneReq(http.MethodGet, freshrouting.AuthorityPath, addr))
					if authRec.Code != fam.wantAuthorityOK || authRec.Header().Get("Cache-Control") != "no-store" {
						t.Fatalf("%s authority from %q = %d Cache-Control=%q (%s), want %d no-store",
							fam.name, addr, authRec.Code, authRec.Header().Get("Cache-Control"), authRec.Body.String(), fam.wantAuthorityOK)
					}
					if fam.checkBootstrapJSON && !strings.Contains(authRec.Body.String(), `"bootstrapUI":true`) {
						t.Fatalf("%s authority body = %q, want bootstrapUI:true", fam.name, authRec.Body.String())
					}

					snapRec := httptest.NewRecorder()
					fam.handler.ServeHTTP(snapRec, newControlPlaneReq(http.MethodGet, freshkeys.PolicySnapshotPath, addr))
					if snapRec.Code != fam.wantSnapshotOK || snapRec.Header().Get("Cache-Control") != "no-store" {
						t.Fatalf("%s snapshot from %q = %d Cache-Control=%q (%s), want %d no-store",
							fam.name, addr, snapRec.Code, snapRec.Header().Get("Cache-Control"), snapRec.Body.String(), fam.wantSnapshotOK)
					}
				}
			})
		}
	})

	t.Run("configured_token_enforces_bearer_and_snapshot_loopback_across_all_4_route_families", func(t *testing.T) {
		const token = "a1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d7e8f90"
		t.Setenv(freshrouting.ManagerInternalTokenEnv, token)

		badAuthCases := []struct {
			name    string
			headers []string
		}{
			{"missing", nil},
			{"wrong_token", []string{"Bearer deadbeef"}},
			{"lowercase_scheme", []string{"bearer " + token}},
			{"basic_scheme", []string{"Basic " + token}},
			{"leading_space", []string{"Bearer  " + token}},
			{"trailing_space", []string{"Bearer " + token + " "}},
			{"duplicate_headers", []string{"Bearer " + token, "Bearer " + token}},
		}

		for _, fam := range families {
			t.Run(fam.name, func(t *testing.T) {
				// 1. Loopback without/wrong/malformed token -> 401 on BOTH endpoints.
				for _, bad := range badAuthCases {
					authRec := httptest.NewRecorder()
					fam.handler.ServeHTTP(authRec, newControlPlaneReq(http.MethodGet, freshrouting.AuthorityPath, "127.0.0.1:12345", bad.headers...))
					assertControlPlaneJSONError(t, authRec, http.StatusUnauthorized, freshrouting.InternalEndpointUnauthorizedCode, "")

					snapRec := httptest.NewRecorder()
					fam.handler.ServeHTTP(snapRec, newControlPlaneReq(http.MethodGet, freshkeys.PolicySnapshotPath, "127.0.0.1:12345", bad.headers...))
					assertControlPlaneJSONError(t, snapRec, http.StatusUnauthorized, freshrouting.InternalEndpointUnauthorizedCode, "")
				}

				// 2. Loopback with valid Bearer -> succeeds on BOTH endpoints.
				authOK := httptest.NewRecorder()
				fam.handler.ServeHTTP(authOK, newControlPlaneReq(http.MethodGet, freshrouting.AuthorityPath, "127.0.0.1:12345", "Bearer "+token))
				if authOK.Code != fam.wantAuthorityOK || authOK.Header().Get("Cache-Control") != "no-store" {
					t.Fatalf("%s loopback valid authority = %d Cache-Control=%q (%s), want %d no-store",
						fam.name, authOK.Code, authOK.Header().Get("Cache-Control"), authOK.Body.String(), fam.wantAuthorityOK)
				}
				snapOK := httptest.NewRecorder()
				fam.handler.ServeHTTP(snapOK, newControlPlaneReq(http.MethodGet, freshkeys.PolicySnapshotPath, "127.0.0.1:12345", "Bearer "+token))
				if snapOK.Code != fam.wantSnapshotOK || snapOK.Header().Get("Cache-Control") != "no-store" {
					t.Fatalf("%s loopback valid snapshot = %d Cache-Control=%q (%s), want %d no-store",
						fam.name, snapOK.Code, snapOK.Header().Get("Cache-Control"), snapOK.Body.String(), fam.wantSnapshotOK)
				}

				// 3. Non-loopback on /internal/governance/policy-snapshot STILL 403 EVEN WITH valid Bearer.
				for _, addr := range nonLoopbackAddrs {
					snapRemoteNoAuth := httptest.NewRecorder()
					fam.handler.ServeHTTP(snapRemoteNoAuth, newControlPlaneReq(http.MethodGet, freshkeys.PolicySnapshotPath, addr))
					assertControlPlaneJSONError(t, snapRemoteNoAuth, http.StatusForbidden, freshrouting.InternalEndpointForbiddenCode, "")

					snapRemoteValid := httptest.NewRecorder()
					fam.handler.ServeHTTP(snapRemoteValid, newControlPlaneReq(http.MethodGet, freshkeys.PolicySnapshotPath, addr, "Bearer "+token))
					assertControlPlaneJSONError(t, snapRemoteValid, http.StatusForbidden, freshrouting.InternalEndpointForbiddenCode, "")
				}

				// 4. Non-loopback on /internal/routing/fresh-authority: 401 without/wrong token, allowed with valid Bearer.
				authRemoteNoTok := httptest.NewRecorder()
				fam.handler.ServeHTTP(authRemoteNoTok, newControlPlaneReq(http.MethodGet, freshrouting.AuthorityPath, "192.0.2.1:1234"))
				assertControlPlaneJSONError(t, authRemoteNoTok, http.StatusUnauthorized, freshrouting.InternalEndpointUnauthorizedCode, "")

				authRemoteWrong := httptest.NewRecorder()
				fam.handler.ServeHTTP(authRemoteWrong, newControlPlaneReq(http.MethodGet, freshrouting.AuthorityPath, "192.0.2.1:1234", "Bearer wrong"))
				assertControlPlaneJSONError(t, authRemoteWrong, http.StatusUnauthorized, freshrouting.InternalEndpointUnauthorizedCode, "")

				authRemoteValid := httptest.NewRecorder()
				fam.handler.ServeHTTP(authRemoteValid, newControlPlaneReq(http.MethodGet, freshrouting.AuthorityPath, "192.0.2.1:1234", "Bearer "+token))
				if authRemoteValid.Code != fam.wantAuthorityOK || authRemoteValid.Header().Get("Cache-Control") != "no-store" {
					t.Fatalf("%s remote valid authority = %d Cache-Control=%q (%s), want %d no-store",
						fam.name, authRemoteValid.Code, authRemoteValid.Header().Get("Cache-Control"), authRemoteValid.Body.String(), fam.wantAuthorityOK)
				}

				// 5. Dirty escaped path / query string stay 404 (not auth-leaking).
				for _, dirty := range []string{
					freshrouting.AuthorityPath + "?legacy=true",
					freshkeys.PolicySnapshotPath + "?foo=bar",
					"/internal/routing/fresh%2dauthority",
					"/internal/governance/policy%2dsnapshot",
				} {
					dirtyRec := httptest.NewRecorder()
					fam.handler.ServeHTTP(dirtyRec, newControlPlaneReq(http.MethodGet, dirty, "127.0.0.1:12345", "Bearer "+token))
					if dirtyRec.Code != http.StatusNotFound {
						t.Fatalf("%s dirty %s = %d, want 404", fam.name, dirty, dirtyRec.Code)
					}
				}

				// 6. Authorized non-GET method -> 405; unauthorized non-GET fails auth ahead of 405.
				for _, endpoint := range []string{freshrouting.AuthorityPath, freshkeys.PolicySnapshotPath} {
					postAuth := httptest.NewRecorder()
					fam.handler.ServeHTTP(postAuth, newControlPlaneReq(http.MethodPost, endpoint, "127.0.0.1:12345", "Bearer "+token))
					if postAuth.Code != http.StatusMethodNotAllowed {
						t.Fatalf("%s authorized POST %s = %d, want 405", fam.name, endpoint, postAuth.Code)
					}

					postUnauth := httptest.NewRecorder()
					fam.handler.ServeHTTP(postUnauth, newControlPlaneReq(http.MethodPost, endpoint, "127.0.0.1:12345"))
					assertControlPlaneJSONError(t, postUnauth, http.StatusUnauthorized, freshrouting.InternalEndpointUnauthorizedCode, "")
				}
			})
		}
	})
}

func TestSecBatch3PolicySnapshotUnavailableWhenDisabledOrExternal(t *testing.T) {
	t.Run("disabled_env_returns_503_on_fresh_and_upgrade_with_auth_precedence", func(t *testing.T) {
		freshApp := newInstallationTestApplication(t)
		upgradeHandler := newManagedUpgradeControlPlaneHandler(t)

		disabledValues := []string{"false", "0", "off", "no", "FALSE", "OFF", "No"}
		for _, envVal := range disabledValues {
			t.Run("env="+envVal, func(t *testing.T) {
				t.Setenv("CPAMP_POLICY_SNAPSHOT_ENABLED", envVal)
				t.Setenv(freshrouting.ManagerInternalTokenEnv, "")

				for _, target := range []struct {
					name    string
					handler http.Handler
				}{
					{"fresh", freshApp},
					{"upgrade", upgradeHandler},
				} {
					// Loopback GET -> 503 governance_enforcement_disabled.
					rec := httptest.NewRecorder()
					target.handler.ServeHTTP(rec, newControlPlaneReq(http.MethodGet, freshkeys.PolicySnapshotPath, "127.0.0.1:12345"))
					assertControlPlaneJSONError(t, rec, http.StatusServiceUnavailable, governanceEnforcementDisabledCode, governanceSnapshotDisabledDetail)

					// Non-loopback STILL returns 403 ahead of 503.
					remoteRec := httptest.NewRecorder()
					target.handler.ServeHTTP(remoteRec, newControlPlaneReq(http.MethodGet, freshkeys.PolicySnapshotPath, "192.0.2.1:1234"))
					assertControlPlaneJSONError(t, remoteRec, http.StatusForbidden, freshrouting.InternalEndpointForbiddenCode, "")

					// Loopback non-GET returns 405 ahead of 503.
					postRec := httptest.NewRecorder()
					target.handler.ServeHTTP(postRec, newControlPlaneReq(http.MethodPost, freshkeys.PolicySnapshotPath, "127.0.0.1:12345"))
					if postRec.Code != http.StatusMethodNotAllowed {
						t.Fatalf("%s POST when disabled = %d, want 405", target.name, postRec.Code)
					}
				}
			})
		}

		// With token configured while disabled: loopback missing token -> 401 ahead of 503;
		// non-loopback even with valid Bearer -> 403 ahead of 503; loopback valid Bearer -> 503.
		const tok = "disabled-precedence-token"
		t.Setenv("CPAMP_POLICY_SNAPSHOT_ENABLED", "false")
		t.Setenv(freshrouting.ManagerInternalTokenEnv, tok)
		for _, target := range []struct {
			name    string
			handler http.Handler
		}{
			{"fresh", freshApp},
			{"upgrade", upgradeHandler},
		} {
			unauthRec := httptest.NewRecorder()
			target.handler.ServeHTTP(unauthRec, newControlPlaneReq(http.MethodGet, freshkeys.PolicySnapshotPath, "127.0.0.1:12345"))
			assertControlPlaneJSONError(t, unauthRec, http.StatusUnauthorized, freshrouting.InternalEndpointUnauthorizedCode, "")

			remoteValidRec := httptest.NewRecorder()
			target.handler.ServeHTTP(remoteValidRec, newControlPlaneReq(http.MethodGet, freshkeys.PolicySnapshotPath, "192.0.2.1:1234", "Bearer "+tok))
			assertControlPlaneJSONError(t, remoteValidRec, http.StatusForbidden, freshrouting.InternalEndpointForbiddenCode, "")

			authDisabledRec := httptest.NewRecorder()
			target.handler.ServeHTTP(authDisabledRec, newControlPlaneReq(http.MethodGet, freshkeys.PolicySnapshotPath, "127.0.0.1:12345", "Bearer "+tok))
			assertControlPlaneJSONError(t, authDisabledRec, http.StatusServiceUnavailable, governanceEnforcementDisabledCode, governanceSnapshotDisabledDetail)
		}
	})

	t.Run("fresh_external_connect_strategy_returns_503_and_403_for_remote", func(t *testing.T) {
		t.Setenv("CPAMP_POLICY_SNAPSHOT_ENABLED", "true")
		t.Setenv(freshrouting.ManagerInternalTokenEnv, "")

		app := newInstallationTestApplication(t)
		protectedMgmtKey, err := app.protector.ProtectString("external-mgmt-key")
		if err != nil {
			t.Fatalf("ProtectString: %v", err)
		}
		cur, err := app.store.Load(context.Background())
		if err != nil {
			t.Fatalf("store.Load: %v", err)
		}
		if _, err := app.store.Update(context.Background(), cur.Operation.Identity, cur.Operation.Revision, func(r *freshstore.Record) error {
			r.Operation.Strategy = bootstrap.FreshStrategyCheckpoint{
				Strategy:         bootstrap.ConnectExternal,
				TargetIdentity:   "external:sha256:" + strings.Repeat("c", 64),
				TargetGeneration: 1,
				Stage:            "committed",
			}
			r.Connection = &model.ManagerCPAConnectionConfig{
				CPABaseURL:    "http://127.0.0.1:8317",
				ManagementKey: protectedMgmtKey,
			}
			r.Operation.ProductComplete = true
			r.Operation.GatewayPending = true
			return nil
		}); err != nil {
			t.Fatalf("store.Update ConnectExternal: %v", err)
		}

		// Loopback GET -> 503 governance_unsupported_external.
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, newControlPlaneReq(http.MethodGet, freshkeys.PolicySnapshotPath, "127.0.0.1:12345"))
		assertControlPlaneJSONError(t, rec, http.StatusServiceUnavailable, governanceSnapshotUnsupportedExternalCode, governanceSnapshotUnsupportedExternalDetail)

		// Non-loopback STILL returns 403 ahead of 503.
		remoteRec := httptest.NewRecorder()
		app.ServeHTTP(remoteRec, newControlPlaneReq(http.MethodGet, freshkeys.PolicySnapshotPath, "192.0.2.1:1234"))
		assertControlPlaneJSONError(t, remoteRec, http.StatusForbidden, freshrouting.InternalEndpointForbiddenCode, "")
	})

	t.Run("fresh_external_profile_authority_returns_503", func(t *testing.T) {
		t.Setenv("CPAMP_POLICY_SNAPSHOT_ENABLED", "true")
		t.Setenv(freshrouting.ManagerInternalTokenEnv, "")

		app := newInstallationTestApplication(t)
		app.keyApply = freshkeyapply.NewExternal(app.keyRepo, app.keys, app.externalSource)

		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, newControlPlaneReq(http.MethodGet, freshkeys.PolicySnapshotPath, "127.0.0.1:12345"))
		assertControlPlaneJSONError(t, rec, http.StatusServiceUnavailable, governanceSnapshotUnsupportedExternalCode, governanceSnapshotUnsupportedExternalDetail)

		remoteRec := httptest.NewRecorder()
		app.ServeHTTP(remoteRec, newControlPlaneReq(http.MethodGet, freshkeys.PolicySnapshotPath, "192.0.2.1:1234"))
		assertControlPlaneJSONError(t, remoteRec, http.StatusForbidden, freshrouting.InternalEndpointForbiddenCode, "")
	})

	t.Run("fresh_external_selector_uses_ForOperation_without_second_load", func(t *testing.T) {
		t.Setenv("CPAMP_POLICY_SNAPSHOT_ENABLED", "true")
		t.Setenv(freshrouting.ManagerInternalTokenEnv, "")

		app := newInstallationTestApplication(t)
		extAuthority := freshkeyapply.NewExternal(app.keyRepo, app.keys, app.externalSource)
		app.keyApply = freshkeyapply.NewStrategySelector(
			func(op bootstrap.FreshOperation) *freshkeyapply.Service {
				if op.Identity.InstallationID == "" {
					t.Fatal("ForOperation received empty InstallationID")
				}
				return extAuthority
			},
			func() (bootstrap.FreshOperation, bool) {
				t.Fatal("unexpected second uncontexted store load via Profile()")
				return bootstrap.FreshOperation{}, false
			},
		)

		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, newControlPlaneReq(http.MethodGet, freshkeys.PolicySnapshotPath, "127.0.0.1:12345"))
		assertControlPlaneJSONError(t, rec, http.StatusServiceUnavailable, governanceSnapshotUnsupportedExternalCode, governanceSnapshotUnsupportedExternalDetail)
	})

	t.Run("upgrade_external_returns_503_and_respects_auth_precedence", func(t *testing.T) {
		t.Setenv("CPAMP_POLICY_SNAPSHOT_ENABLED", "true")
		t.Setenv(freshrouting.ManagerInternalTokenEnv, "")

		extHandler := newExternalUpgradeControlPlaneHandler(t)

		rec := httptest.NewRecorder()
		extHandler.ServeHTTP(rec, newControlPlaneReq(http.MethodGet, freshkeys.PolicySnapshotPath, "127.0.0.1:12345"))
		assertControlPlaneJSONError(t, rec, http.StatusServiceUnavailable, governanceSnapshotUnsupportedExternalCode, governanceSnapshotUnsupportedExternalDetail)

		remoteRec := httptest.NewRecorder()
		extHandler.ServeHTTP(remoteRec, newControlPlaneReq(http.MethodGet, freshkeys.PolicySnapshotPath, "192.0.2.1:1234"))
		assertControlPlaneJSONError(t, remoteRec, http.StatusForbidden, freshrouting.InternalEndpointForbiddenCode, "")

		const tok = "upgrade-ext-token"
		t.Setenv(freshrouting.ManagerInternalTokenEnv, tok)

		unauthRec := httptest.NewRecorder()
		extHandler.ServeHTTP(unauthRec, newControlPlaneReq(http.MethodGet, freshkeys.PolicySnapshotPath, "127.0.0.1:12345"))
		assertControlPlaneJSONError(t, unauthRec, http.StatusUnauthorized, freshrouting.InternalEndpointUnauthorizedCode, "")

		remoteValidRec := httptest.NewRecorder()
		extHandler.ServeHTTP(remoteValidRec, newControlPlaneReq(http.MethodGet, freshkeys.PolicySnapshotPath, "192.0.2.1:1234", "Bearer "+tok))
		assertControlPlaneJSONError(t, remoteValidRec, http.StatusForbidden, freshrouting.InternalEndpointForbiddenCode, "")

		authExtRec := httptest.NewRecorder()
		extHandler.ServeHTTP(authExtRec, newControlPlaneReq(http.MethodGet, freshkeys.PolicySnapshotPath, "127.0.0.1:12345", "Bearer "+tok))
		assertControlPlaneJSONError(t, authExtRec, http.StatusServiceUnavailable, governanceSnapshotUnsupportedExternalCode, governanceSnapshotUnsupportedExternalDetail)
	})

	t.Run("managed_enabled_remains_200_with_strict_snapshot_payload", func(t *testing.T) {
		t.Setenv("CPAMP_POLICY_SNAPSHOT_ENABLED", "")
		t.Setenv(freshrouting.ManagerInternalTokenEnv, "")

		freshApp := newInstallationTestApplication(t)
		upgradeHandler := newManagedUpgradeControlPlaneHandler(t)

		for _, target := range []struct {
			name    string
			handler http.Handler
		}{
			{"fresh_managed", freshApp},
			{"upgrade_managed", upgradeHandler},
		} {
			rec := httptest.NewRecorder()
			target.handler.ServeHTTP(rec, newControlPlaneReq(http.MethodGet, freshkeys.PolicySnapshotPath, "127.0.0.1:12345"))
			if rec.Code != http.StatusOK {
				t.Fatalf("%s GET snapshot = %d %s, want 200", target.name, rec.Code, rec.Body.String())
			}
			if got := rec.Header().Get("Cache-Control"); got != "no-store" {
				t.Fatalf("%s Cache-Control = %q, want no-store", target.name, got)
			}
			var snap freshkeys.PolicySnapshot
			dec := json.NewDecoder(bytes.NewReader(rec.Body.Bytes()))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&snap); err != nil {
				t.Fatalf("%s strict decode PolicySnapshot: %v (%s)", target.name, err, rec.Body.String())
			}
			if snap.SchemaVersion != freshkeys.PolicySnapshotSchemaVersion || snap.InstallationID == "" || snap.Generation == "" {
				t.Fatalf("%s unexpected snapshot header: %+v", target.name, snap)
			}
		}
	})
}
