package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/bootstrap"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/http/middleware"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
	labsrepo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/labs"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/bootstrapdiscovery"
	labssvc "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/labs"
)

const proxyDirectoryTestItems = "/api/v2/labs/proxy-directory/items"

func assertDefaultProxyDirectoryDisabled(t *testing.T, h http.Handler, prefix, bearer string) {
	t.Helper()
	rec := doCanonicalRequest(h, http.MethodGet, prefix+"/api/v2/labs", bearer, "", nil)
	var features struct{ Features []labssvc.FeatureState }
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &features) != nil || len(features.Features) != 1 {
		t.Fatalf("expected production proxy-directory feature, got %d %s", rec.Code, rec.Body.String())
	}
	feature := features.Features[0]
	if feature.ID != labssvc.ProxyDirectoryFeatureID || feature.Enabled || feature.Effective || !feature.Configured || feature.Revision != 0 {
		t.Fatalf("production proxy directory is not disabled by default: %+v", feature)
	}
	rec = doCanonicalRequest(h, http.MethodGet, prefix+proxyDirectoryTestItems, bearer, "", nil)
	if rec.Code != 409 || !strings.Contains(rec.Body.String(), labssvc.CodeFeatureDisabled) || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("production proxy directory subroute is not gated by default: %d %s", rec.Code, rec.Body.String())
	}
}

func TestCanonicalProxyDirectoryFreshAndUpgradeOuterGates(t *testing.T) {
	const freshKey = "cpamp_FreshProxyDirAdmin0123456789!"
	t.Run("Fresh", func(t *testing.T) {
		const prefix = "/fresh-proxy-directory"
		app, _, _ := seedFreshLabsApp(t, prefix, bootstrap.NewManaged, true, true, freshKey)
		exerciseCanonicalProxyDirectory(t, app, app.usageDB, prefix, "Bearer "+freshKey)
	})
	t.Run("Upgrade", func(t *testing.T) {
		const prefix = "/upg-proxy-directory"
		canonical, handler, key := newCompletedUpgradeLabsHandler(t, prefix, true)
		exerciseCanonicalProxyDirectory(t, handler, canonical.db.SQLDB(), prefix, "Bearer "+key)
		if _, err := canonical.db.SQLDB().ExecContext(t.Context(), `update upgrade_operations set stage=?`, string(model.UpgradeStageCPAImport)); err != nil {
			t.Fatal(err)
		}
		rec := doCanonicalRequest(handler, http.MethodGet, prefix+proxyDirectoryTestItems, "Bearer "+key, "", nil)
		if rec.Code != 503 || !strings.Contains(rec.Body.String(), `"upgrade_authority_unavailable"`) || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("upgrade authority drift did not revoke directory access: %d %s", rec.Code, rec.Body.String())
		}
	})
}

func TestCanonicalProxyDirectoryFreshPreCompleteAndContinuationDenied(t *testing.T) {
	const (
		key    = "cpamp_FreshProxyPreAdmin0123456789!"
		prefix = "/fresh-proxy-dir-precomplete"
	)
	app, _, _ := seedFreshLabsApp(t, prefix, bootstrap.NewManaged, true, false, key)
	// Seed effective=true directly to prove the outer completion check is not
	// masked by the feature's normal default-off behavior.
	if _, err := app.labs.SetEnabled(t.Context(), labssvc.ProxyDirectoryFeatureID, true, 0); err != nil {
		t.Fatal(err)
	}
	items := prefix + proxyDirectoryTestItems
	for _, tc := range []struct {
		method, target, bearer string
		status                 int
	}{
		{"GET", items, "Bearer " + key, 428},
		{"POST", items, "Bearer " + key, 428},
		{"POST", items + "/00000000000000000000000000000001/resolve", "Bearer " + key, 428},
		{"POST", items + "/00000000000000000000000000000001/test", "Bearer " + key, 428},
		{"GET", items, "Fresh dummy-continuation-token", 401},
	} {
		rec := doCanonicalRequest(app, tc.method, tc.target, tc.bearer, "", nil)
		if rec.Code != tc.status || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("outer Fresh gate %s %s: got %d, want %d", tc.method, tc.target, rec.Code, tc.status)
		}
	}
	record, err := labsrepo.NewProxyDirectory(app.usageDB).Get(t.Context())
	if err != nil || record.Revision != 0 {
		t.Fatal("pre-complete directory request mutated storage")
	}
}

func exerciseCanonicalProxyDirectory(t *testing.T, h http.Handler, db *sql.DB, prefix, bearer string) {
	t.Helper()
	const (
		user          = "outer-gate-user-sentinel"
		password      = "outer-gate-password-sentinel"
		credentialURL = "http://" + user + ":" + password + "@169.254.169.254:8080"
		create        = `{"name":"safe test fixture","proxy_url":"` + credentialURL + `","enabled":true,"tags":[],"note":"","fallback_group":"","expected_revision":0}`
	)
	items := prefix + proxyDirectoryTestItems
	flag := prefix + "/api/v2/labs/proxy_directory/enabled"
	assert := func(rec *httptest.ResponseRecorder, status int, code string, allowCredentials bool) {
		t.Helper()
		if rec.Code != status || rec.Header().Get("Cache-Control") != "no-store" || !strings.Contains(rec.Body.String(), code) {
			t.Fatalf("canonical status/cache/code mismatch: status=%d want=%d cache=%q want code=%q", rec.Code, status, rec.Header().Get("Cache-Control"), code)
		}
		if !allowCredentials && (strings.Contains(rec.Body.String(), password) || strings.Contains(rec.Body.String(), user) || strings.Contains(rec.Body.String(), "enc:v1:")) {
			t.Fatal("credential outside resolve response")
		}
	}
	assertDefaultProxyDirectoryDisabled(t, h, prefix, bearer)
	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(previous)
	assert(doCanonicalRequest(h, "PUT", flag, bearer, `{"enabled":true,"expected_revision":0}`, nil), 200, "", false)
	created := doCanonicalRequest(h, "POST", items, bearer, create, nil)
	assert(created, 201, "", false)
	var view labssvc.ProxyDirectoryView
	if json.Unmarshal(created.Body.Bytes(), &view) != nil || view.Revision != 1 || len(view.Items) != 1 || !view.Items[0].HasCredentials || view.Items[0].DisplayURL != "http://169.254.169.254:8080" {
		t.Fatal("missing redacted proxy directory item after create")
	}
	var persisted string
	if err := db.QueryRowContext(t.Context(), `select value from settings where key=?`, labsrepo.ProxyDirectoryKey).Scan(&persisted); err != nil ||
		strings.Contains(persisted, password) || strings.Contains(persisted, user) || !strings.Contains(persisted, "enc:v1:") {
		t.Fatalf("canonical wiring did not persist only ciphertext: %v", err)
	}
	idPath := items + "/" + view.Items[0].ID
	resolve, probe := idPath+"/resolve", idPath+"/test"
	for _, auth := range []string{"", "Bearer invalid", "Fresh dummy-continuation-token"} {
		assert(doCanonicalRequest(h, "GET", items, auth, "", nil), 401, "", false)
		assert(doCanonicalRequest(h, "POST", resolve, auth, "{}", nil), 401, "", false)
		assert(doCanonicalRequest(h, "POST", probe, auth, "{}", nil), 401, "", false)
	}
	for _, headers := range []map[string]string{{"Origin": "null"}, {"Sec-Fetch-Site": "cross-site", "Sec-Fetch-Dest": "empty"}} {
		assert(doCanonicalRequest(h, "POST", resolve, bearer, "{}", headers), 403, "", false)
		assert(doCanonicalRequest(h, "POST", probe, bearer, "{}", headers), 403, "", false)
	}
	for _, target := range []string{items + "/", items + "//" + view.Items[0].ID + "/resolve", idPath + "/res%6flve", idPath + ";parameter/resolve", items + "/%2e%2e/resolve", strings.Replace(resolve, "/proxy-directory/", "/proxy_directory/", 1)} {
		assert(doCanonicalRequest(h, "POST", target, bearer, "{}", nil), 404, "", false)
	}
	assert(doCanonicalRequest(h, "POST", resolve, bearer, "{}", nil), 200, credentialURL, true)
	assert(doCanonicalRequest(h, "POST", probe, bearer, "{}", nil), 200, `"error_code":"destination_blocked"`, false)
	assert(doCanonicalRequest(h, "POST", items, bearer, strings.Replace(create, ":8080", ":65536", 1), nil), 409, "lab_revision_conflict", false)
	invalidURL := strings.Replace(strings.Replace(create, ":8080", ":65536", 1), `"expected_revision":0`, `"expected_revision":1`, 1)
	assert(doCanonicalRequest(h, "POST", items, bearer, invalidURL, nil), 400, "invalid_proxy_directory_item", false)

	t.Run("TrialHold", func(t *testing.T) {
		startup := newStartupHTTPHandler(bootstrapdiscovery.Unavailable())
		startup.SetCompleted()
		startup.SetReady(h)
		t.Setenv("CPAMP_TRIAL_HOLD", "1")
		trial, cleanup := newTrialHoldServerHandler(startup)
		t.Cleanup(cleanup)
		list := doCanonicalRequest(trial, "GET", items, bearer, "", nil)
		assert(list, 200, `"revision":1`, false)
		if !strings.Contains(list.Header().Get("X-Robots-Tag"), "noindex") {
			t.Fatal("canonical trial hold list did not retain NoIndex")
		}
		for _, tc := range []struct{ method, target, body string }{
			{"POST", items, create}, {"PUT", idPath, create}, {"DELETE", idPath, `{"expected_revision":1}`},
			{"POST", resolve, "{}"}, {"POST", probe, "{}"},
		} {
			assert(doCanonicalRequest(trial, tc.method, tc.target, bearer, tc.body, nil), 503, middleware.TrialHoldErrorCode, false)
		}
		if after := doCanonicalRequest(trial, "GET", items, bearer, "", nil); after.Body.String() != list.Body.String() {
			t.Fatal("trial hold mutation changed proxy directory")
		}
	})
	assert(doCanonicalRequest(h, "PUT", flag, bearer, `{"enabled":false,"expected_revision":1}`, nil), 200, "", false)
	assert(doCanonicalRequest(h, "POST", resolve, bearer, "{}", nil), 409, "lab_feature_disabled", false)
	assert(doCanonicalRequest(h, "POST", probe, bearer, "{}", nil), 409, "lab_feature_disabled", false)
	log.SetOutput(previous)
	if strings.Contains(logs.String(), password) || strings.Contains(logs.String(), user) || strings.Contains(logs.String(), "enc:v1:") {
		t.Fatal("canonical request path logged plaintext credentials or ciphertext")
	}
}
