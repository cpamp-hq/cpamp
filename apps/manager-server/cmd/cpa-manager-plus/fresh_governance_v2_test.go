package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/bootstrap"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/identity"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/resourcepolicy"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
	keyrepo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/freshkeys"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/freshstore"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/sqlite"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/security"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/freshkeys"
	governancesvc "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/governance"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/store"
)

func newLoopbackSnapshotReq(method, target string) *http.Request {
	req := httptest.NewRequest(method, target, nil)
	req.RemoteAddr = "127.0.0.1:12345"
	return req
}

func doAdminJSONReq(t *testing.T, handler http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	var reader *bytes.Buffer
	if body != "" {
		reader = bytes.NewBufferString(body)
	} else {
		reader = bytes.NewBuffer(nil)
	}
	req := httptest.NewRequest(method, path, reader)
	req.Header.Set("Authorization", "Bearer "+strategyTestAdmin)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestFreshGovernancePolicyEndpointsSnapshotAndBoundaries(t *testing.T) {
	app := newInstallationTestApplication(t)
	markFreshProductComplete(t, app)
	reqID, _ := identity.NewAPIKeyID()
	createdKey, _, err := app.keys.CreateNamed(context.Background(), string(reqID), "HTTP Gov Key")
	if err != nil {
		t.Fatalf("CreateNamed: %v", err)
	}
	keyID := string(createdKey.Key.ID)

	// Read baseline policy snapshot revision.
	snapRec1 := httptest.NewRecorder()
	app.ServeHTTP(snapRec1, newLoopbackSnapshotReq(http.MethodGet, freshkeys.PolicySnapshotPath))
	if snapRec1.Code != http.StatusOK {
		t.Fatalf("GET snapshot 1 = %d %s", snapRec1.Code, snapRec1.Body.String())
	}
	var snap1 freshkeys.PolicySnapshot
	if err := json.Unmarshal(snapRec1.Body.Bytes(), &snap1); err != nil {
		t.Fatalf("decode snapshot 1: %v", err)
	}

	// 1. POST /api/v2/cpamp/governance/policies -> 201 Created with auto-assigned RuleIDs.
	createBody := `{
		"name": "Pro Multi-Window",
		"rules": [
			{"metric": "request", "limitValue": 100, "window": {"kind": "rolling", "durationMs": 18000000}},
			{"metric": "request", "limitValue": 500, "window": {"kind": "rolling", "durationMs": 86400000}},
			{"metric": "token", "limitValue": 200000, "window": {"kind": "rolling", "durationMs": 604800000}}
		],
		"traffic": {"rpm": 60, "burst": 10, "maxConcurrent": 4, "maxRequestBodyBytes": 1048576}
	}`
	createRec := doAdminJSONReq(t, app, http.MethodPost, currentInstallManagementAPIV2Prefix+"cpamp/governance/policies", createBody)
	if createRec.Code != http.StatusCreated {
		t.Fatalf("POST policies = %d %s, want 201", createRec.Code, createRec.Body.String())
	}
	var createResp governancePolicyMutationResponse
	if err := json.Unmarshal(createRec.Body.Bytes(), &createResp); err != nil {
		t.Fatalf("decode create response: %v", err)
	}
	if createResp.EnforcementStatus != "pending" || len(createResp.Policy.Rules) != 3 || createResp.Policy.Traffic == nil {
		t.Fatalf("unexpected create response: %+v", createResp)
	}
	policyID := string(createResp.Policy.ID)
	rule0ID := string(createResp.Policy.Rules[0].ID)
	rule1ID := string(createResp.Policy.Rules[1].ID)

	// 2. GET /api/v2/cpamp/governance/policies & GET /api/v2/cpamp/governance/policies/{id}
	listRec := doAdminJSONReq(t, app, http.MethodGet, currentInstallManagementAPIV2Prefix+"cpamp/governance/policies", "")
	if listRec.Code != http.StatusOK {
		t.Fatalf("GET policies = %d %s", listRec.Code, listRec.Body.String())
	}
	var listResp governancePolicyListResponse
	if err := json.Unmarshal(listRec.Body.Bytes(), &listResp); err != nil || len(listResp.Policies) != 1 {
		t.Fatalf("listResp = %+v (%v), want 1 policy", listResp, err)
	}
	getRec := doAdminJSONReq(t, app, http.MethodGet, currentInstallManagementAPIV2Prefix+"cpamp/governance/policies/"+policyID, "")
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET policy = %d %s", getRec.Code, getRec.Body.String())
	}

	// 3. PUT /api/v2/cpamp/api-keys/{keyId}/policy -> bind key and check PolicySnapshot carries traffic & higher revision.
	bindRec := doAdminJSONReq(t, app, http.MethodPut, currentInstallManagementAPIV2Prefix+"cpamp/api-keys/"+keyID+"/policy", `{"policyId":"`+policyID+`"}`)
	if bindRec.Code != http.StatusOK {
		t.Fatalf("PUT key policy = %d %s", bindRec.Code, bindRec.Body.String())
	}
	snapRec2 := httptest.NewRecorder()
	app.ServeHTTP(snapRec2, newLoopbackSnapshotReq(http.MethodGet, freshkeys.PolicySnapshotPath))
	if snapRec2.Code != http.StatusOK {
		t.Fatalf("GET snapshot 2 = %d %s", snapRec2.Code, snapRec2.Body.String())
	}
	var snap2 freshkeys.PolicySnapshot
	dec2 := json.NewDecoder(bytes.NewReader(snapRec2.Body.Bytes()))
	dec2.DisallowUnknownFields()
	if err := dec2.Decode(&snap2); err != nil {
		t.Fatalf("strict decode snapshot 2: %v", err)
	}
	if snap2.Revision <= snap1.Revision {
		t.Fatalf("snapshot revision did not advance after create+bind: %d <= %d", snap2.Revision, snap1.Revision)
	}
	if len(snap2.Keys) != 1 || snap2.Keys[0].Traffic == nil || snap2.Keys[0].Traffic.RPM != 60 || snap2.Keys[0].Traffic.PolicyID != policyID {
		t.Fatalf("snapshot 2 key traffic mismatch: %+v", snap2.Keys)
	}

	// 4. GET /api/v2/cpamp/api-keys/{keyId}/effective-policy -> returns honest diagnostics (unknown coverage while projection pending).
	effRec := doAdminJSONReq(t, app, http.MethodGet, currentInstallManagementAPIV2Prefix+"cpamp/api-keys/"+keyID+"/effective-policy", "")
	if effRec.Code != http.StatusOK {
		t.Fatalf("GET effective-policy = %d %s", effRec.Code, effRec.Body.String())
	}
	var effView governancesvc.EffectivePolicyView
	if err := json.Unmarshal(effRec.Body.Bytes(), &effView); err != nil {
		t.Fatalf("decode effective-policy: %v", err)
	}
	if effView.EnforcementStatus != "pending" || effView.Traffic == nil || effView.Traffic.RPM != 60 || len(effView.QuotaRules) != 3 {
		t.Fatalf("unexpected effective-policy view: %+v", effView)
	}
	if effView.QuotaRules[0].CoverageStatus != "unknown" || effView.QuotaRules[0].Used != nil {
		t.Fatalf("pending projection must not fake used=0: %+v", effView.QuotaRules[0])
	}

	// 5. PUT /api/v2/cpamp/governance/policies/{id}: keep rule0, drop rule1 (retires rule1).
	updateBody := `{
		"expectedRevision": 1,
		"name": "Pro Multi-Window Revised",
		"rules": [
			{"id": "` + rule0ID + `", "metric": "request", "limitValue": 120, "window": {"kind": "rolling", "durationMs": 18000000}}
		],
		"traffic": {"rpm": 90, "burst": 15}
	}`
	putRec := doAdminJSONReq(t, app, http.MethodPut, currentInstallManagementAPIV2Prefix+"cpamp/governance/policies/"+policyID, updateBody)
	if putRec.Code != http.StatusOK {
		t.Fatalf("PUT policy = %d %s", putRec.Code, putRec.Body.String())
	}
	// Attempting to reuse retired rule1ID returns 409 governance_rule_id_retired.
	reuseBody := `{
		"expectedRevision": 2,
		"name": "Reuse",
		"rules": [
			{"id": "` + rule1ID + `", "metric": "request", "limitValue": 100, "window": {"kind": "rolling", "durationMs": 18000000}}
		]
	}`
	reuseRec := doAdminJSONReq(t, app, http.MethodPut, currentInstallManagementAPIV2Prefix+"cpamp/governance/policies/"+policyID, reuseBody)
	if reuseRec.Code != http.StatusConflict {
		t.Fatalf("reuse retired RuleID status = %d %s, want 409", reuseRec.Code, reuseRec.Body.String())
	}

	// 6. POST /api/v2/cpamp/governance/policies/{id}/state -> disable policy.
	stateRec := doAdminJSONReq(t, app, http.MethodPost, currentInstallManagementAPIV2Prefix+"cpamp/governance/policies/"+policyID+"/state", `{"expectedRevision":2,"state":"disabled"}`)
	if stateRec.Code != http.StatusOK {
		t.Fatalf("POST policy state = %d %s", stateRec.Code, stateRec.Body.String())
	}

	// 7. DELETE bound policy -> 409 governance_policy_in_use; unbind then delete -> 200 OK.
	delBound := doAdminJSONReq(t, app, http.MethodDelete, currentInstallManagementAPIV2Prefix+"cpamp/governance/policies/"+policyID, "")
	if delBound.Code != http.StatusConflict {
		t.Fatalf("DELETE bound policy = %d %s, want 409", delBound.Code, delBound.Body.String())
	}
	unbindRec := doAdminJSONReq(t, app, http.MethodDelete, currentInstallManagementAPIV2Prefix+"cpamp/api-keys/"+keyID+"/policy", "")
	if unbindRec.Code != http.StatusOK {
		t.Fatalf("DELETE key policy = %d %s", unbindRec.Code, unbindRec.Body.String())
	}
	delRec := doAdminJSONReq(t, app, http.MethodDelete, currentInstallManagementAPIV2Prefix+"cpamp/governance/policies/"+policyID, "")
	if delRec.Code != http.StatusOK {
		t.Fatalf("DELETE unbound policy = %d %s", delRec.Code, delRec.Body.String())
	}
}

func TestGovernancePolicyEndpointsDisabledByEnv(t *testing.T) {
	app := newInstallationTestApplication(t)
	markFreshProductComplete(t, app)
	reqID, _ := identity.NewAPIKeyID()
	createdKey, _, err := app.keys.CreateNamed(context.Background(), string(reqID), "Disabled Env Key")
	if err != nil {
		t.Fatalf("CreateNamed: %v", err)
	}
	policy, err := app.governanceService().CreatePolicy(context.Background(), governancesvc.CreatePolicyRequest{
		Name:    "Pre-existing",
		Traffic: &governancesvc.TrafficInput{RPM: 60},
	})
	if err != nil {
		t.Fatalf("CreatePolicy: %v", err)
	}

	for _, envVal := range []string{"false", "0", "off", "no"} {
		t.Run("env="+envVal, func(t *testing.T) {
			t.Setenv("CPAMP_POLICY_SNAPSHOT_ENABLED", envVal)

			writeChecks := []struct {
				name, method, path, body string
			}{
				{"create policy", http.MethodPost, currentInstallManagementAPIV2Prefix + "cpamp/governance/policies", `{"name":"x","traffic":{"rpm":10}}`},
				{"update policy", http.MethodPut, currentInstallManagementAPIV2Prefix + "cpamp/governance/policies/" + string(policy.ID), `{"expectedRevision":1,"name":"y","traffic":{"rpm":20}}`},
				{"state policy", http.MethodPost, currentInstallManagementAPIV2Prefix + "cpamp/governance/policies/" + string(policy.ID) + "/state", `{"expectedRevision":1,"state":"disabled"}`},
				{"delete policy", http.MethodDelete, currentInstallManagementAPIV2Prefix + "cpamp/governance/policies/" + string(policy.ID), ""},
				{"bind key policy", http.MethodPut, currentInstallManagementAPIV2Prefix + "cpamp/api-keys/" + string(createdKey.Key.ID) + "/policy", `{"policyId":"` + string(policy.ID) + `"}`},
				{"unbind key policy", http.MethodDelete, currentInstallManagementAPIV2Prefix + "cpamp/api-keys/" + string(createdKey.Key.ID) + "/policy", ""},
			}
			for _, tc := range writeChecks {
				rec := doAdminJSONReq(t, app, tc.method, tc.path, tc.body)
				if rec.Code != http.StatusNotImplemented {
					t.Fatalf("%s status = %d (%s), want 501", tc.name, rec.Code, rec.Body.String())
				}
				var errResp governanceErrorResponse
				if err := json.Unmarshal(rec.Body.Bytes(), &errResp); err != nil || errResp.Code != governanceEnforcementDisabledCode {
					t.Fatalf("%s error code = %q (%v), want %q", tc.name, errResp.Code, err, governanceEnforcementDisabledCode)
				}
			}

			// Effective policy diagnostic stays readable and honestly reports enforcementStatus="disabled".
			effRec := doAdminJSONReq(t, app, http.MethodGet, currentInstallManagementAPIV2Prefix+"cpamp/api-keys/"+string(createdKey.Key.ID)+"/effective-policy", "")
			if effRec.Code != http.StatusOK {
				t.Fatalf("GET effective-policy when disabled = %d %s, want 200", effRec.Code, effRec.Body.String())
			}
			var effView governancesvc.EffectivePolicyView
			if err := json.Unmarshal(effRec.Body.Bytes(), &effView); err != nil || effView.EnforcementStatus != governancesvc.EnforcementStatusDisabled {
				t.Fatalf("effective-policy when disabled = %+v (%v), want enforcementStatus=disabled", effView, err)
			}
		})
	}
}

func TestGovernancePolicyEndpointsExternalModeUnsupportedFreshAndUpgrade(t *testing.T) {
	// Fresh external mode check.
	app := newInstallationTestApplication(t)
	protectedMgmtKey, err := app.protector.ProtectString("external-mgmt-key")
	if err != nil {
		t.Fatalf("ProtectString: %v", err)
	}
	rec, err := app.store.Load(t.Context())
	if err != nil {
		t.Fatalf("store.Load: %v", err)
	}
	if _, err := app.store.Update(t.Context(), rec.Operation.Identity, rec.Operation.Revision, func(record *freshstore.Record) error {
		record.Operation.Strategy = bootstrap.FreshStrategyCheckpoint{
			Strategy:         bootstrap.ConnectExternal,
			TargetIdentity:   "external:sha256:" + strings.Repeat("a", 64),
			TargetGeneration: 1,
			Stage:            "committed",
		}
		record.Connection = &model.ManagerCPAConnectionConfig{
			CPABaseURL:    "http://127.0.0.1:8317",
			ManagementKey: protectedMgmtKey,
		}
		record.Operation.ProductComplete = true
		record.Operation.GatewayPending = true
		return nil
	}); err != nil {
		t.Fatalf("store.Update: %v", err)
	}
	reqID, _ := identity.NewAPIKeyID()
	keyRes, _, err := app.keys.CreateNamed(context.Background(), string(reqID), "Ext Key")
	if err != nil {
		t.Fatalf("CreateNamed: %v", err)
	}
	policyID, _ := resourcepolicy.NewPolicyID()

	checks := []struct {
		name, method, path, body string
	}{
		{"list policies", http.MethodGet, currentInstallManagementAPIV2Prefix + "cpamp/governance/policies", ""},
		{"create policy", http.MethodPost, currentInstallManagementAPIV2Prefix + "cpamp/governance/policies", `{"name":"x","traffic":{"rpm":10}}`},
		{"get policy", http.MethodGet, currentInstallManagementAPIV2Prefix + "cpamp/governance/policies/" + string(policyID), ""},
		{"update policy", http.MethodPut, currentInstallManagementAPIV2Prefix + "cpamp/governance/policies/" + string(policyID), `{"expectedRevision":1,"name":"x","traffic":{"rpm":10}}`},
		{"delete policy", http.MethodDelete, currentInstallManagementAPIV2Prefix + "cpamp/governance/policies/" + string(policyID), ""},
		{"policy state", http.MethodPost, currentInstallManagementAPIV2Prefix + "cpamp/governance/policies/" + string(policyID) + "/state", `{"expectedRevision":1,"state":"disabled"}`},
		{"bind key policy", http.MethodPut, currentInstallManagementAPIV2Prefix + "cpamp/api-keys/" + string(keyRes.Key.ID) + "/policy", `{"policyId":"` + string(policyID) + `"}`},
		{"unbind key policy", http.MethodDelete, currentInstallManagementAPIV2Prefix + "cpamp/api-keys/" + string(keyRes.Key.ID) + "/policy", ""},
		{"effective policy", http.MethodGet, currentInstallManagementAPIV2Prefix + "cpamp/api-keys/" + string(keyRes.Key.ID) + "/effective-policy", ""},
	}
	for _, tc := range checks {
		t.Run("fresh-external/"+tc.name, func(t *testing.T) {
			resp := doAdminJSONReq(t, app, tc.method, tc.path, tc.body)
			if resp.Code != http.StatusNotImplemented {
				t.Fatalf("status = %d (%s), want 501", resp.Code, resp.Body.String())
			}
			var errResp governanceErrorResponse
			if err := json.Unmarshal(resp.Body.Bytes(), &errResp); err != nil || errResp.Code != governanceUnsupportedExternalCode {
				t.Fatalf("code = %q (%v), want %q", errResp.Code, err, governanceUnsupportedExternalCode)
			}
		})
	}

	// Upgrade server direct handler verification for both managed and external modes.
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "upgrade_gov.sqlite"))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := sqlite.Migrate(db); err != nil {
		t.Fatalf("sqlite.Migrate: %v", err)
	}
	protector, err := security.NewProtector([]byte("upgrade-governance-test-key-32!!"))
	if err != nil {
		t.Fatalf("security.NewProtector: %v", err)
	}
	upStore := store.New(db, protector)
	upKeys := freshkeys.New(keyrepo.New(db), protector)
	upKeyReq, _ := identity.NewAPIKeyID()
	upKey, _, err := upKeys.CreateNamed(context.Background(), string(upKeyReq), "Upgrade Key")
	if err != nil {
		t.Fatalf("upgrade CreateNamed: %v", err)
	}
	upExternal := &upgradeCanonicalServer{db: upStore, targetMode: model.UpgradeTargetExternal}
	upManaged := &upgradeCanonicalServer{db: upStore, targetMode: model.UpgradeTargetManaged}

	// External upgrade rejects policies, binding, and effective policy with 501.
	extPolicyRec := httptest.NewRecorder()
	serveGovernancePolicies(extPolicyRec, httptest.NewRequest(http.MethodPost, "/governance/policies", bytes.NewBufferString(`{"name":"x","traffic":{"rpm":10}}`)), upExternal.governanceService(), true, "")
	if extPolicyRec.Code != http.StatusNotImplemented {
		t.Fatalf("upgrade external create policy = %d, want 501", extPolicyRec.Code)
	}
	extEffRec := httptest.NewRecorder()
	serveClientKeyEffectivePolicy(extEffRec, httptest.NewRequest(http.MethodGet, "/effective-policy", nil), upExternal.governanceService(), true, string(upKey.Key.ID))
	if extEffRec.Code != http.StatusNotImplemented {
		t.Fatalf("upgrade external effective policy = %d, want 501", extEffRec.Code)
	}

	// Managed upgrade succeeds for policy CRUD, binding, and effective policy diagnostics.
	mCreateReq := httptest.NewRequest(http.MethodPost, "/governance/policies", bytes.NewBufferString(`{"name":"Upgrade Plan","traffic":{"rpm":45}}`))
	mCreateReq.Header.Set("Content-Type", "application/json")
	mCreateRec := httptest.NewRecorder()
	serveGovernancePolicies(mCreateRec, mCreateReq, upManaged.governanceService(), false, "")
	if mCreateRec.Code != http.StatusCreated {
		t.Fatalf("upgrade managed create policy = %d %s, want 201", mCreateRec.Code, mCreateRec.Body.String())
	}
	var mCreateResp governancePolicyMutationResponse
	if err := json.Unmarshal(mCreateRec.Body.Bytes(), &mCreateResp); err != nil {
		t.Fatalf("decode upgrade create: %v", err)
	}
	mBindReq := httptest.NewRequest(http.MethodPut, "/policy", bytes.NewBufferString(`{"policyId":"`+string(mCreateResp.Policy.ID)+`"}`))
	mBindReq.Header.Set("Content-Type", "application/json")
	mBindRec := httptest.NewRecorder()
	serveClientKeyPolicyBinding(mBindRec, mBindReq, upManaged.governanceService(), false, string(upKey.Key.ID))
	if mBindRec.Code != http.StatusOK {
		t.Fatalf("upgrade managed bind = %d %s, want 200", mBindRec.Code, mBindRec.Body.String())
	}
	mEffRec := httptest.NewRecorder()
	serveClientKeyEffectivePolicy(mEffRec, httptest.NewRequest(http.MethodGet, "/effective-policy", nil), upManaged.governanceService(), false, string(upKey.Key.ID))
	if mEffRec.Code != http.StatusOK {
		t.Fatalf("upgrade managed effective policy = %d %s, want 200", mEffRec.Code, mEffRec.Body.String())
	}
}

func TestFreshGovernanceGatesRejectUnselectedAndExternalStagedOrCommitted(t *testing.T) {
	policyID, _ := resourcepolicy.NewPolicyID()

	type stateCase struct {
		name          string
		configure     func(t *testing.T, app *freshApplication)
		wantStatus    int
		wantErrorCode string
	}
	cases := []stateCase{
		{
			name:       "unselected-strategy",
			configure:  func(t *testing.T, app *freshApplication) {},
			wantStatus: http.StatusPreconditionRequired,
		},
		{
			name: "new-managed-staged-incomplete",
			configure: func(t *testing.T, app *freshApplication) {
				installManagedCheckpoint(t, app, "staged")
			},
			wantStatus: http.StatusPreconditionRequired,
		},
		{
			name: "connect-external-validated-precommit",
			configure: func(t *testing.T, app *freshApplication) {
				rec, err := app.store.Load(t.Context())
				if err != nil {
					t.Fatalf("store.Load: %v", err)
				}
				if _, err := app.store.Update(t.Context(), rec.Operation.Identity, rec.Operation.Revision, func(record *freshstore.Record) error {
					record.Operation.Strategy = bootstrap.FreshStrategyCheckpoint{
						Strategy:         bootstrap.ConnectExternal,
						TargetIdentity:   "external:sha256:" + strings.Repeat("b", 64),
						TargetGeneration: 1,
						Stage:            "validated",
					}
					record.Operation.ProductComplete = false
					record.Operation.GatewayPending = true
					return nil
				}); err != nil {
					t.Fatalf("store.Update validated external: %v", err)
				}
			},
			wantStatus:    http.StatusNotImplemented,
			wantErrorCode: governanceUnsupportedExternalCode,
		},
		{
			name: "connect-external-committed",
			configure: func(t *testing.T, app *freshApplication) {
				protectedMgmtKey, err := app.protector.ProtectString("external-mgmt-key")
				if err != nil {
					t.Fatalf("ProtectString: %v", err)
				}
				rec, err := app.store.Load(t.Context())
				if err != nil {
					t.Fatalf("store.Load: %v", err)
				}
				if _, err := app.store.Update(t.Context(), rec.Operation.Identity, rec.Operation.Revision, func(record *freshstore.Record) error {
					record.Operation.Strategy = bootstrap.FreshStrategyCheckpoint{
						Strategy:         bootstrap.ConnectExternal,
						TargetIdentity:   "external:sha256:" + strings.Repeat("c", 64),
						TargetGeneration: 1,
						Stage:            "committed",
					}
					record.Connection = &model.ManagerCPAConnectionConfig{
						CPABaseURL:    "http://127.0.0.1:8317",
						ManagementKey: protectedMgmtKey,
					}
					record.Operation.ProductComplete = true
					record.Operation.GatewayPending = true
					return nil
				}); err != nil {
					t.Fatalf("store.Update committed external: %v", err)
				}
			},
			wantStatus:    http.StatusNotImplemented,
			wantErrorCode: governanceUnsupportedExternalCode,
		},
		{
			name: "non-manager-owned-complete-strategy",
			configure: func(t *testing.T, app *freshApplication) {
				baseURL := "http://127.0.0.1:18317"
				digest := sha256.Sum256([]byte(baseURL))
				protectedMgmtKey, err := app.protector.ProtectString("adopt-mgmt-key")
				if err != nil {
					t.Fatalf("ProtectString mgmt: %v", err)
				}
				protectedAdopt, err := app.protector.ProtectString(`{"source":"legacy"}`)
				if err != nil {
					t.Fatalf("ProtectString adopt: %v", err)
				}
				rec, err := app.store.Load(t.Context())
				if err != nil {
					t.Fatalf("store.Load: %v", err)
				}
				if _, err := app.store.Update(t.Context(), rec.Operation.Identity, rec.Operation.Revision, func(record *freshstore.Record) error {
					record.Operation.Strategy = bootstrap.FreshStrategyCheckpoint{
						Strategy:                      bootstrap.AdoptExisting,
						SourceClass:                   bootstrap.AdoptLegacyManaged,
						TargetIdentity:                "runtime-adopt-legacy",
						TargetGeneration:              1,
						TargetArtifactID:              "sha256:" + strings.Repeat("d", 64),
						SourceIdentity:                "external:sha256:" + strings.Repeat("e", 64),
						DestinationConnectionIdentity: "external:sha256:" + hex.EncodeToString(digest[:]),
						Stage:                         "committed",
						AdoptionResources:             []bootstrap.ResourceRef{"client-api-keys", "cpa-auth-files", "cpa-config-server"},
						AdoptionDecisions: []bootstrap.AdoptionResourceDecision{
							{ResourceRef: "client-api-keys", Kind: bootstrap.APIKeys, Scope: bootstrap.ClientAPIKeys, ReadEvidenceRef: "preflight:keys-read", ReplayEvidenceRef: "preflight:keys-replay", VerifyEvidenceRef: "preflight:keys-verify", Qualification: bootstrap.CapabilityQualified, Disposition: bootstrap.Migrate},
							{ResourceRef: "cpa-auth-files", Kind: bootstrap.Credentials, Scope: bootstrap.CPAAuthFiles, ReadEvidenceRef: "preflight:keys-read", ReplayEvidenceRef: "preflight:keys-replay", VerifyEvidenceRef: "preflight:keys-verify", Qualification: bootstrap.CapabilityQualified, Disposition: bootstrap.Migrate},
							{ResourceRef: "cpa-config-server", Kind: bootstrap.CPAConfiguration, Scope: bootstrap.ManagementAPIFields, Qualification: bootstrap.CapabilityPending, ManualAction: bootstrap.ReconfigureAfterAdoption, Disposition: bootstrap.ManualAction},
						},
					}
					record.AdoptionCiphertext = protectedAdopt
					record.Connection = &model.ManagerCPAConnectionConfig{
						CPABaseURL:    baseURL,
						ManagementKey: protectedMgmtKey,
					}
					record.Operation.ProductComplete = true
					record.Operation.GatewayPending = true
					return nil
				}); err != nil {
					t.Fatalf("store.Update legacy adopt: %v", err)
				}
			},
			wantStatus: http.StatusConflict,
		},
	}

	for _, sc := range cases {
		t.Run(sc.name, func(t *testing.T) {
			app := newInstallationTestApplication(t)
			sc.configure(t, app)
			reqID, _ := identity.NewAPIKeyID()
			keyRes, _, err := app.keys.CreateNamed(context.Background(), string(reqID), "Gate Test Key")
			if err != nil {
				t.Fatalf("CreateNamed: %v", err)
			}
			keyID := string(keyRes.Key.ID)

			endpoints := []struct {
				name, method, path, body string
			}{
				{"cpamp create policy", http.MethodPost, currentInstallManagementAPIV2Prefix + "cpamp/governance/policies", `{"name":"orphan","traffic":{"rpm":10}}`},
				{"canonical create policy", http.MethodPost, currentInstallManagementAPIV2Prefix + "governance/policies", `{"name":"orphan","traffic":{"rpm":10}}`},
				{"cpamp list policies", http.MethodGet, currentInstallManagementAPIV2Prefix + "cpamp/governance/policies", ""},
				{"canonical list policies", http.MethodGet, currentInstallManagementAPIV2Prefix + "governance/policies", ""},
				{"cpamp bind policy", http.MethodPut, currentInstallManagementAPIV2Prefix + "cpamp/api-keys/" + keyID + "/policy", `{"policyId":"` + string(policyID) + `"}`},
				{"canonical bind policy", http.MethodPut, currentInstallManagementAPIV2Prefix + "api-keys/" + keyID + "/policy", `{"policyId":"` + string(policyID) + `"}`},
				{"cpamp effective policy", http.MethodGet, currentInstallManagementAPIV2Prefix + "cpamp/api-keys/" + keyID + "/effective-policy", ""},
				{"canonical effective policy", http.MethodGet, currentInstallManagementAPIV2Prefix + "api-keys/" + keyID + "/effective-policy", ""},
			}
			for _, ep := range endpoints {
				resp := doAdminJSONReq(t, app, ep.method, ep.path, ep.body)
				if resp.Code != sc.wantStatus {
					t.Fatalf("%s status = %d (%s), want %d", ep.name, resp.Code, resp.Body.String(), sc.wantStatus)
				}
				if sc.wantErrorCode != "" {
					var errResp governanceErrorResponse
					if err := json.Unmarshal(resp.Body.Bytes(), &errResp); err != nil || errResp.Code != sc.wantErrorCode {
						t.Fatalf("%s error code = %q (%v), want %q", ep.name, errResp.Code, err, sc.wantErrorCode)
					}
				}
			}

			// Verify zero orphan policies or bindings were persisted.
			var policyCount, bindingCount int
			if err := app.usageDB.QueryRowContext(t.Context(), `select count(*) from gateway_quota_policies`).Scan(&policyCount); err != nil {
				t.Fatalf("count policies: %v", err)
			}
			if err := app.usageDB.QueryRowContext(t.Context(), `select count(*) from gateway_api_key_policy_bindings`).Scan(&bindingCount); err != nil {
				t.Fatalf("count bindings: %v", err)
			}
			if policyCount != 0 || bindingCount != 0 {
				t.Fatalf("orphan persistence detected: policies=%d bindings=%d, want 0/0", policyCount, bindingCount)
			}
		})
	}

	// Direct defense-in-depth check: even if a synthetic ConnectExternal operation
	// carries Stage="staged", clientKeys rejects policy & effective-policy with 501.
	t.Run("connect-external-staged-direct-clientKeys", func(t *testing.T) {
		app := newInstallationTestApplication(t)
		reqID, _ := identity.NewAPIKeyID()
		keyRes, _, err := app.keys.CreateNamed(context.Background(), string(reqID), "Staged Direct Key")
		if err != nil {
			t.Fatalf("CreateNamed: %v", err)
		}
		keyID := string(keyRes.Key.ID)
		op := bootstrap.FreshOperation{
			GatewayPending:  true,
			ProductComplete: false,
			Strategy: bootstrap.FreshStrategyCheckpoint{
				Strategy: bootstrap.ConnectExternal,
				Stage:    "staged",
			},
		}
		for _, tc := range []struct{ method, res, body string }{
			{http.MethodPut, "api-keys/" + keyID + "/policy", `{"policyId":"` + string(policyID) + `"}`},
			{http.MethodGet, "api-keys/" + keyID + "/effective-policy", ""},
		} {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(tc.method, "/"+tc.res, bytes.NewBufferString(tc.body))
			if tc.body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
			app.clientKeys(rec, req, op, tc.res)
			if rec.Code != http.StatusNotImplemented {
				t.Fatalf("%s status = %d (%s), want 501", tc.res, rec.Code, rec.Body.String())
			}
			var errResp governanceErrorResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &errResp); err != nil || errResp.Code != governanceUnsupportedExternalCode {
				t.Fatalf("%s code = %q (%v), want %q", tc.res, errResp.Code, err, governanceUnsupportedExternalCode)
			}
		}
	})
}

func TestFreshGovernanceOptionalCASDeleteBindAndUnbindHTTP(t *testing.T) {
	app := newInstallationTestApplication(t)
	markFreshProductComplete(t, app)
	reqID, _ := identity.NewAPIKeyID()
	createdKey, _, err := app.keys.CreateNamed(context.Background(), string(reqID), "CAS HTTP Key")
	if err != nil {
		t.Fatalf("CreateNamed: %v", err)
	}
	keyID := string(createdKey.Key.ID)

	doAdminReqWithHeaders := func(method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
		t.Helper()
		var reader *bytes.Buffer
		if body != "" {
			reader = bytes.NewBufferString(body)
		} else {
			reader = bytes.NewBuffer(nil)
		}
		req := httptest.NewRequest(method, path, reader)
		req.Header.Set("Authorization", "Bearer "+strategyTestAdmin)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		return rec
	}

	createPolicy := func(name string, rpm int) governancesvc.PolicyView {
		t.Helper()
		rec := doAdminJSONReq(t, app, http.MethodPost,
			currentInstallManagementAPIV2Prefix+"cpamp/governance/policies",
			`{"name":"`+name+`","traffic":{"rpm":60}}`)
		if rec.Code != http.StatusCreated {
			t.Fatalf("create policy %s = %d %s", name, rec.Code, rec.Body.String())
		}
		var resp governancePolicyMutationResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode created policy: %v", err)
		}
		return resp.Policy
	}
	polA := createPolicy("CAS Pol A", 60)
	polB := createPolicy("CAS Pol B", 60)

	// 1. Bind with expectedBindingRevision=1 when unbound -> 409 conflict.
	bindConflict := doAdminJSONReq(t, app, http.MethodPut,
		currentInstallManagementAPIV2Prefix+"cpamp/api-keys/"+keyID+"/policy",
		`{"policyId":"`+string(polA.ID)+`","expectedBindingRevision":1}`)
	if bindConflict.Code != http.StatusConflict {
		t.Fatalf("bind expectedBindingRevision=1 on unbound = %d (%s), want 409", bindConflict.Code, bindConflict.Body.String())
	}

	// 2. Conflicting If-Match vs JSON expectedBindingRevision -> 400 Bad Request.
	bindBad := doAdminReqWithHeaders(http.MethodPut,
		currentInstallManagementAPIV2Prefix+"cpamp/api-keys/"+keyID+"/policy",
		`{"policyId":"`+string(polA.ID)+`","expectedBindingRevision":0}`,
		map[string]string{"If-Match": `"2"`})
	if bindBad.Code != http.StatusBadRequest {
		t.Fatalf("conflicting If-Match vs JSON = %d (%s), want 400", bindBad.Code, bindBad.Body.String())
	}

	// 3. Insert-only CAS via expectedBindingRevision=0 succeeds (rev=1).
	bindOK := doAdminJSONReq(t, app, http.MethodPut,
		currentInstallManagementAPIV2Prefix+"cpamp/api-keys/"+keyID+"/policy",
		`{"policyId":"`+string(polA.ID)+`","expectedBindingRevision":0}`)
	if bindOK.Code != http.StatusOK {
		t.Fatalf("bind expectedBindingRevision=0 = %d (%s), want 200", bindOK.Code, bindOK.Body.String())
	}

	// 4. Rebind with wrong expectedPolicyId -> 409; rebind with matching If-Match="1" + expectedPolicyId -> 200 (rev=2).
	rebindWrong := doAdminJSONReq(t, app, http.MethodPut,
		currentInstallManagementAPIV2Prefix+"cpamp/api-keys/"+keyID+"/policy",
		`{"policyId":"`+string(polB.ID)+`","expectedPolicyId":"`+string(polB.ID)+`"}`)
	if rebindWrong.Code != http.StatusConflict {
		t.Fatalf("rebind wrong expectedPolicyId = %d (%s), want 409", rebindWrong.Code, rebindWrong.Body.String())
	}
	rebindOK := doAdminReqWithHeaders(http.MethodPut,
		currentInstallManagementAPIV2Prefix+"cpamp/api-keys/"+keyID+"/policy",
		`{"policyId":"`+string(polB.ID)+`","expectedPolicyId":"`+string(polA.ID)+`"}`,
		map[string]string{"If-Match": `"1"`})
	if rebindOK.Code != http.StatusOK {
		t.Fatalf("rebind matching If-Match+expectedPolicyId = %d (%s), want 200", rebindOK.Code, rebindOK.Body.String())
	}

	// 5. Unbind with stale query ?expectedBindingRevision=1 -> 409; wrong expectedPolicyId -> 409; matching -> 200.
	unbindStale := doAdminJSONReq(t, app, http.MethodDelete,
		currentInstallManagementAPIV2Prefix+"cpamp/api-keys/"+keyID+"/policy?expectedBindingRevision=1", "")
	if unbindStale.Code != http.StatusConflict {
		t.Fatalf("unbind stale rev = %d (%s), want 409", unbindStale.Code, unbindStale.Body.String())
	}
	unbindWrongPol := doAdminJSONReq(t, app, http.MethodDelete,
		currentInstallManagementAPIV2Prefix+"cpamp/api-keys/"+keyID+"/policy?expectedPolicyId="+string(polA.ID), "")
	if unbindWrongPol.Code != http.StatusConflict {
		t.Fatalf("unbind wrong policy = %d (%s), want 409", unbindWrongPol.Code, unbindWrongPol.Body.String())
	}
	unbindOK := doAdminReqWithHeaders(http.MethodDelete,
		currentInstallManagementAPIV2Prefix+"cpamp/api-keys/"+keyID+"/policy?expectedPolicyId="+string(polB.ID), "",
		map[string]string{"If-Match": `W/"2"`})
	if unbindOK.Code != http.StatusOK {
		t.Fatalf("unbind matching CAS = %d (%s), want 200", unbindOK.Code, unbindOK.Body.String())
	}

	// 6. DeletePolicy CAS: bump polA to rev=2, verify stale ?expectedRevision=1 -> 409,
	// conflicting query vs If-Match -> 400, matching ?expectedRevision=2 -> 200, and LWW delete polB -> 200.
	stateResp := doAdminJSONReq(t, app, http.MethodPost,
		currentInstallManagementAPIV2Prefix+"cpamp/governance/policies/"+string(polA.ID)+"/state",
		`{"expectedRevision":1,"state":"disabled"}`)
	if stateResp.Code != http.StatusOK {
		t.Fatalf("disable polA = %d (%s), want 200", stateResp.Code, stateResp.Body.String())
	}
	delStale := doAdminJSONReq(t, app, http.MethodDelete,
		currentInstallManagementAPIV2Prefix+"cpamp/governance/policies/"+string(polA.ID)+"?expectedRevision=1", "")
	if delStale.Code != http.StatusConflict {
		t.Fatalf("delete stale expectedRevision=1 = %d (%s), want 409", delStale.Code, delStale.Body.String())
	}
	delBad := doAdminReqWithHeaders(http.MethodDelete,
		currentInstallManagementAPIV2Prefix+"cpamp/governance/policies/"+string(polA.ID)+"?expectedRevision=2", "",
		map[string]string{"If-Match": `"1"`})
	if delBad.Code != http.StatusBadRequest {
		t.Fatalf("delete conflicting query vs If-Match = %d (%s), want 400", delBad.Code, delBad.Body.String())
	}
	// Malformed/empty/repeated CAS query params or If-Match headers MUST return 400
	// (never silently downgrade to LWW).
	for _, tc := range []struct {
		name    string
		method  string
		path    string
		body    string
		headers map[string][]string
	}{
		{
			name:   "delete policy empty expectedRevision",
			method: http.MethodDelete,
			path:   currentInstallManagementAPIV2Prefix + "cpamp/governance/policies/" + string(polA.ID) + "?expectedRevision=",
		},
		{
			name:   "delete policy repeated expectedRevision",
			method: http.MethodDelete,
			path:   currentInstallManagementAPIV2Prefix + "cpamp/governance/policies/" + string(polA.ID) + "?expectedRevision=2&expectedRevision=1",
		},
		{
			name:    "delete policy empty If-Match",
			method:  http.MethodDelete,
			path:    currentInstallManagementAPIV2Prefix + "cpamp/governance/policies/" + string(polA.ID),
			headers: map[string][]string{"If-Match": {""}},
		},
		{
			name:    "delete policy wildcard If-Match",
			method:  http.MethodDelete,
			path:    currentInstallManagementAPIV2Prefix + "cpamp/governance/policies/" + string(polA.ID),
			headers: map[string][]string{"If-Match": {"*"}},
		},
		{
			name:    "delete policy multiple If-Match headers",
			method:  http.MethodDelete,
			path:    currentInstallManagementAPIV2Prefix + "cpamp/governance/policies/" + string(polA.ID),
			headers: map[string][]string{"If-Match": {`"2"`, `"1"`}},
		},
		{
			name:    "bind comma-separated If-Match",
			method:  http.MethodPut,
			path:    currentInstallManagementAPIV2Prefix + "cpamp/api-keys/" + keyID + "/policy",
			body:    `{"policyId":"` + string(polB.ID) + `"}`,
			headers: map[string][]string{"If-Match": {`"0", "1"`}},
		},
		{
			name:   "unbind empty expectedBindingRevision",
			method: http.MethodDelete,
			path:   currentInstallManagementAPIV2Prefix + "cpamp/api-keys/" + keyID + "/policy?expectedBindingRevision=",
		},
		{
			name:   "unbind empty expectedPolicyId",
			method: http.MethodDelete,
			path:   currentInstallManagementAPIV2Prefix + "cpamp/api-keys/" + keyID + "/policy?expectedPolicyId=",
		},
		{
			name:   "unbind repeated expectedPolicyId",
			method: http.MethodDelete,
			path:   currentInstallManagementAPIV2Prefix + "cpamp/api-keys/" + keyID + "/policy?expectedPolicyId=" + string(polA.ID) + "&expectedPolicyId=" + string(polB.ID),
		},
	} {
		req := httptest.NewRequest(tc.method, tc.path, bytes.NewBufferString(tc.body))
		req.Header.Set("Authorization", "Bearer "+strategyTestAdmin)
		if tc.body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		for hk, hvals := range tc.headers {
			for _, hv := range hvals {
				req.Header.Add(hk, hv)
			}
		}
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: status = %d (%s), want 400", tc.name, rec.Code, rec.Body.String())
		}
	}
	// Malformed percent-escapes in RawQuery MUST return 400 rather than falling back to LWW.
	for _, rawTC := range []struct {
		name, path, rawQuery string
	}{
		{"delete policy malformed RawQuery", currentInstallManagementAPIV2Prefix + "cpamp/governance/policies/" + string(polA.ID), "expectedRevision=%ZZ"},
		{"unbind malformed RawQuery", currentInstallManagementAPIV2Prefix + "cpamp/api-keys/" + keyID + "/policy", "expectedBindingRevision=%ZZ"},
	} {
		req := httptest.NewRequest(http.MethodDelete, rawTC.path, nil)
		req.URL.RawQuery = rawTC.rawQuery
		req.Header.Set("Authorization", "Bearer "+strategyTestAdmin)
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: status = %d (%s), want 400", rawTC.name, rec.Code, rec.Body.String())
		}
	}

	// Rebinding after unbind advances revision monotonically (rev 3, never reuses rev 1).
	rebindAfterUnbind := doAdminJSONReq(t, app, http.MethodPut,
		currentInstallManagementAPIV2Prefix+"cpamp/api-keys/"+keyID+"/policy",
		`{"policyId":"`+string(polB.ID)+`","expectedBindingRevision":0}`)
	if rebindAfterUnbind.Code != http.StatusOK {
		t.Fatalf("rebind after unbind = %d (%s), want 200", rebindAfterUnbind.Code, rebindAfterUnbind.Body.String())
	}
	var rebindResp governanceBindingMutationResponse
	if err := json.Unmarshal(rebindAfterUnbind.Body.Bytes(), &rebindResp); err != nil {
		t.Fatalf("decode rebind response: %v", err)
	}
	if rebindResp.Binding.Revision != 3 {
		t.Fatalf("rebind after unbind revision = %d, want monotonic 3", rebindResp.Binding.Revision)
	}
	staleUnbindRev1 := doAdminJSONReq(t, app, http.MethodDelete,
		currentInstallManagementAPIV2Prefix+"cpamp/api-keys/"+keyID+"/policy?expectedBindingRevision=1", "")
	if staleUnbindRev1.Code != http.StatusConflict {
		t.Fatalf("stale rev=1 unbind after unbind/rebind = %d (%s), want 409", staleUnbindRev1.Code, staleUnbindRev1.Body.String())
	}
	cleanupUnbind := doAdminJSONReq(t, app, http.MethodDelete,
		currentInstallManagementAPIV2Prefix+"cpamp/api-keys/"+keyID+"/policy?expectedBindingRevision=3", "")
	if cleanupUnbind.Code != http.StatusOK {
		t.Fatalf("cleanup rev=3 unbind = %d (%s), want 200", cleanupUnbind.Code, cleanupUnbind.Body.String())
	}

	delOK := doAdminReqWithHeaders(http.MethodDelete,
		currentInstallManagementAPIV2Prefix+"cpamp/governance/policies/"+string(polA.ID), "",
		map[string]string{"If-Match": `"2"`})
	if delOK.Code != http.StatusOK {
		t.Fatalf("delete matching If-Match=2 = %d (%s), want 200", delOK.Code, delOK.Body.String())
	}
	// LWW unconditional delete (omitting expectedRevision and If-Match) continues to work.
	delLWW := doAdminJSONReq(t, app, http.MethodDelete,
		currentInstallManagementAPIV2Prefix+"cpamp/governance/policies/"+string(polB.ID), "")
	if delLWW.Code != http.StatusOK {
		t.Fatalf("unconditional LWW delete polB = %d (%s), want 200", delLWW.Code, delLWW.Body.String())
	}
}
