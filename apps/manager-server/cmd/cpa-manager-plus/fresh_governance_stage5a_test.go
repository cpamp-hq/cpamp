package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/application/quotaevaluation"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/bootstrap"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/identity"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/resourcepolicy"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
	keyrepo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/freshkeys"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/freshstore"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/security"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/cpa"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/freshkeyapply"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/freshkeys"
	governancesvc "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/governance"
)

func TestStage5AGovernanceStatusFreshModes(t *testing.T) {
	t.Setenv("CPAMP_POLICY_SNAPSHOT_ENABLED", "true")
	statusPath := currentInstallManagementAPIV2Prefix + "cpamp/governance/status"

	t.Run("fresh_embedded_enabled", func(t *testing.T) {
		app := newInstallationTestApplication(t)
		markFreshProductComplete(t, app)
		healthyProbe := func(context.Context) quotaevaluation.UsageFreshnessSnapshot {
			return quotaevaluation.UsageFreshnessSnapshot{Present: true, Phase: "running", MaxFreshnessLagMS: 60_000}
		}
		app.governance = governancesvc.New(app.usageDB, governancesvc.WithFreshnessProbe(healthyProbe))

		rec := doAdminJSONReq(t, app, http.MethodGet, statusPath, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET status = %d %s", rec.Code, rec.Body.String())
		}
		var view governancesvc.GovernanceStatusView
		if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
			t.Fatalf("decode status: %v", err)
		}
		if !view.Supported || !view.EnforcementEnabled || view.Mode != "new_managed" || view.Reason != "" {
			t.Fatalf("unexpected status projection: %+v", view)
		}
		if view.Revision < 1 || view.RestoreEpoch < 1 || view.EvaluatedAtMS <= 0 {
			t.Fatalf("live revision/restoreEpoch/evaluatedAtMs missing: %+v", view)
		}
		if view.UsageWatermark == nil || view.UsageWatermark.State == "" {
			t.Fatalf("usageWatermark missing: %+v", view)
		}

		// Non-GET is rejected with 405 Allow: GET.
		if m := doAdminJSONReq(t, app, http.MethodPost, statusPath, "{}"); m.Code != http.StatusMethodNotAllowed || m.Header().Get("Allow") != http.MethodGet {
			t.Fatalf("POST status = %d Allow=%q, want 405 GET", m.Code, m.Header().Get("Allow"))
		}
		// Unauthenticated request is rejected.
		unauth := httptest.NewRecorder()
		app.ServeHTTP(unauth, httptest.NewRequest(http.MethodGet, statusPath, nil))
		if unauth.Code != http.StatusUnauthorized {
			t.Fatalf("unauth GET status = %d, want 401", unauth.Code)
		}

		// Live revision advances monotonically with governance mutations.
		before := view.Revision
		pol, err := app.governanceService().CreatePolicy(context.Background(), governancesvc.CreatePolicyRequest{
			Name:    "Stage5A Revision",
			Traffic: &governancesvc.TrafficInput{RPM: 30},
		})
		if err != nil {
			t.Fatalf("CreatePolicy: %v", err)
		}
		rec2 := doAdminJSONReq(t, app, http.MethodGet, statusPath, "")
		var view2 governancesvc.GovernanceStatusView
		if err := json.Unmarshal(rec2.Body.Bytes(), &view2); err != nil {
			t.Fatalf("decode status 2: %v", err)
		}
		if view2.Revision <= before {
			t.Fatalf("revision did not advance after policy create (%s): %d <= %d", pol.ID, view2.Revision, before)
		}
	})

	t.Run("fresh_embedded_enforcement_disabled", func(t *testing.T) {
		for _, envVal := range []string{"false", "0", "off", "no"} {
			t.Run("env="+envVal, func(t *testing.T) {
				app := newInstallationTestApplication(t)
				markFreshProductComplete(t, app)
				t.Setenv("CPAMP_POLICY_SNAPSHOT_ENABLED", envVal)
				rec := doAdminJSONReq(t, app, http.MethodGet, statusPath, "")
				if rec.Code != http.StatusOK {
					t.Fatalf("GET status = %d %s", rec.Code, rec.Body.String())
				}
				var view governancesvc.GovernanceStatusView
				if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
					t.Fatalf("decode status: %v", err)
				}
				if !view.Supported || view.EnforcementEnabled || view.Reason != governancesvc.GovernanceStatusReasonEnforcementDisabled {
					t.Fatalf("disabled env status = %+v, want supported=true enforcementEnabled=false reason=%q", view, governancesvc.GovernanceStatusReasonEnforcementDisabled)
				}
				if view.Mode != "new_managed" {
					t.Fatalf("disabled env mode = %q, want new_managed", view.Mode)
				}
			})
		}
	})

	t.Run("fresh_pre_completion", func(t *testing.T) {
		app := newInstallationTestApplication(t)
		installManagedCheckpoint(t, app, "staged")
		rec := doAdminJSONReq(t, app, http.MethodGet, statusPath, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET status = %d %s", rec.Code, rec.Body.String())
		}
		var view governancesvc.GovernanceStatusView
		if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
			t.Fatalf("decode status: %v", err)
		}
		if view.Supported || view.EnforcementEnabled || view.Reason != governancesvc.GovernanceStatusReasonInstallIncomplete {
			t.Fatalf("pre-completion status = %+v, want supported=false enforcementEnabled=false reason=%q", view, governancesvc.GovernanceStatusReasonInstallIncomplete)
		}
		if view.Mode != "new_managed" {
			t.Fatalf("pre-completion mode = %q, want new_managed", view.Mode)
		}
		if view.Revision != 0 || view.RestoreEpoch != 0 {
			t.Fatalf("pre-completion revision/restoreEpoch = (%d, %d), want (0, 0)", view.Revision, view.RestoreEpoch)
		}
	})

	t.Run("fresh_connect_external_completed", func(t *testing.T) {
		app := newInstallationTestApplication(t)
		protectedMgmtKey, err := app.protector.ProtectString("external-mgmt-key")
		if err != nil {
			t.Fatalf("ProtectString: %v", err)
		}
		record, err := app.store.Load(t.Context())
		if err != nil {
			t.Fatalf("store.Load: %v", err)
		}
		if _, err := app.store.Update(t.Context(), record.Operation.Identity, record.Operation.Revision, func(r *freshstore.Record) error {
			r.Operation.Strategy = bootstrap.FreshStrategyCheckpoint{
				Strategy:         bootstrap.ConnectExternal,
				TargetIdentity:   "external:sha256:" + strings.Repeat("a", 64),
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
			t.Fatalf("store.Update: %v", err)
		}
		rec := doAdminJSONReq(t, app, http.MethodGet, statusPath, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET status = %d %s, want 200", rec.Code, rec.Body.String())
		}
		var view governancesvc.GovernanceStatusView
		if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
			t.Fatalf("decode status: %v", err)
		}
		if view.Supported || view.EnforcementEnabled || view.Mode != "connect_external" ||
			view.Reason != governancesvc.GovernanceStatusReasonExternalUnsupported {
			t.Fatalf("external status = %+v", view)
		}
		if view.Revision != 0 || view.RestoreEpoch != 0 || view.EvaluatedAtMS <= 0 || view.UsageWatermark != nil {
			t.Fatalf("external status must report zero revision/epoch, live evaluatedAtMs, and no watermark: %+v", view)
		}
		// Other governance endpoints keep returning 501 in external mode.
		pol := doAdminJSONReq(t, app, http.MethodGet, currentInstallManagementAPIV2Prefix+"cpamp/governance/policies", "")
		if pol.Code != http.StatusNotImplemented {
			t.Fatalf("external GET policies = %d %s, want 501", pol.Code, pol.Body.String())
		}
	})

	t.Run("fresh_connect_external_pre_completion", func(t *testing.T) {
		app := newInstallationTestApplication(t)
		record, err := app.store.Load(t.Context())
		if err != nil {
			t.Fatalf("store.Load: %v", err)
		}
		if _, err := app.store.Update(t.Context(), record.Operation.Identity, record.Operation.Revision, func(r *freshstore.Record) error {
			r.Operation.Strategy = bootstrap.FreshStrategyCheckpoint{
				Strategy:         bootstrap.ConnectExternal,
				TargetIdentity:   "external:sha256:" + strings.Repeat("b", 64),
				TargetGeneration: 1,
				Stage:            "validated",
			}
			r.Operation.ProductComplete = false
			r.Operation.GatewayPending = true
			return nil
		}); err != nil {
			t.Fatalf("store.Update: %v", err)
		}
		rec := doAdminJSONReq(t, app, http.MethodGet, statusPath, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET status = %d %s, want 200", rec.Code, rec.Body.String())
		}
		var view governancesvc.GovernanceStatusView
		if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
			t.Fatalf("decode status: %v", err)
		}
		if view.Supported || view.EnforcementEnabled || view.Mode != "connect_external" ||
			view.Reason != governancesvc.GovernanceStatusReasonExternalUnsupported {
			t.Fatalf("external pre-completion status = %+v", view)
		}
	})
}

func TestStage5AGovernanceStatusUpgradeModes(t *testing.T) {
	t.Setenv("CPAMP_POLICY_SNAPSHOT_ENABLED", "true")
	t.Setenv("CPAMP_INGRESS_CONTROL_URL", "")

	upStore, _, _ := seedCompletedManagedUpgradeStore(t, "/upg-console", "/upg-inference")
	upExternal := &upgradeCanonicalServer{db: upStore, targetMode: model.UpgradeTargetExternal}
	upManaged := &upgradeCanonicalServer{db: upStore, targetMode: model.UpgradeTargetManaged}

	t.Run("upgrade_external", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/governance/status", nil)
		upExternal.serveGovernanceStatus(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("upgrade external GET status = %d %s, want 200", rec.Code, rec.Body.String())
		}
		var view governancesvc.GovernanceStatusView
		if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
			t.Fatalf("decode upgrade external status: %v", err)
		}
		if view.Supported || view.EnforcementEnabled || view.Mode != "connect_external" ||
			view.Reason != governancesvc.GovernanceStatusReasonExternalUnsupported {
			t.Fatalf("upgrade external status = %+v", view)
		}
		if view.Revision != 0 || view.RestoreEpoch != 0 || view.EvaluatedAtMS <= 0 || view.UsageWatermark != nil {
			t.Fatalf("upgrade external status zero fields wrong: %+v", view)
		}
		// Wrong method still 405.
		mRec := httptest.NewRecorder()
		upExternal.serveGovernanceStatus(mRec, httptest.NewRequest(http.MethodPost, "/governance/status", nil))
		if mRec.Code != http.StatusMethodNotAllowed || mRec.Header().Get("Allow") != http.MethodGet {
			t.Fatalf("upgrade external POST status = %d Allow=%q, want 405 GET", mRec.Code, mRec.Header().Get("Allow"))
		}
	})

	t.Run("upgrade_embedded", func(t *testing.T) {
		rec := httptest.NewRecorder()
		upManaged.serveGovernanceStatus(rec, httptest.NewRequest(http.MethodGet, "/governance/status", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("upgrade managed GET status = %d %s, want 200", rec.Code, rec.Body.String())
		}
		var view governancesvc.GovernanceStatusView
		if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
			t.Fatalf("decode upgrade managed status: %v", err)
		}
		if !view.Supported || !view.EnforcementEnabled || view.Mode != "new_managed" || view.Reason != "" {
			t.Fatalf("upgrade managed status = %+v", view)
		}
		if view.Revision < 1 || view.RestoreEpoch < 1 || view.EvaluatedAtMS <= 0 {
			t.Fatalf("upgrade managed status live fields missing: %+v", view)
		}
		if view.UsageWatermark == nil || view.UsageWatermark.State == "" {
			t.Fatalf("upgrade managed status usageWatermark missing: %+v", view)
		}
	})
}

func TestStage5AGovernancePolicyBindings(t *testing.T) {
	t.Setenv("CPAMP_POLICY_SNAPSHOT_ENABLED", "true")
	app := newInstallationTestApplication(t)
	markFreshProductComplete(t, app)

	policiesURL := currentInstallManagementAPIV2Prefix + "cpamp/governance/policies"

	// Create a policy with no bindings.
	createPol := doAdminJSONReq(t, app, http.MethodPost, policiesURL, `{"name":"Stage5A Bindings","traffic":{"rpm":60}}`)
	if createPol.Code != http.StatusCreated {
		t.Fatalf("POST policy = %d %s", createPol.Code, createPol.Body.String())
	}
	var createResp governancePolicyMutationResponse
	if err := json.Unmarshal(createPol.Body.Bytes(), &createResp); err != nil {
		t.Fatalf("decode policy: %v", err)
	}
	policyID := string(createResp.Policy.ID)
	bindingsURL := policiesURL + "/" + policyID + "/bindings"

	// Empty bindings must be a non-null JSON array [].
	emptyRec := doAdminJSONReq(t, app, http.MethodGet, bindingsURL, "")
	if emptyRec.Code != http.StatusOK {
		t.Fatalf("GET empty bindings = %d %s", emptyRec.Code, emptyRec.Body.String())
	}
	if !strings.Contains(emptyRec.Body.String(), `"bindings":[]`) {
		t.Fatalf("empty bindings must serialize as []: %s", emptyRec.Body.String())
	}
	var emptyView governancesvc.PolicyBindingsView
	if err := json.Unmarshal(emptyRec.Body.Bytes(), &emptyView); err != nil {
		t.Fatalf("decode empty bindings: %v", err)
	}
	if emptyView.PolicyID != policyID || emptyView.Bindings == nil || len(emptyView.Bindings) != 0 {
		t.Fatalf("empty bindings view = %+v", emptyView)
	}

	// Create three keys and bind them with distinct lifecycles.
	reqID1, _ := identity.NewAPIKeyID()
	k1, _, err := app.keys.CreateNamed(context.Background(), string(reqID1), "Active Key")
	if err != nil {
		t.Fatalf("CreateNamed k1: %v", err)
	}
	reqID2, _ := identity.NewAPIKeyID()
	k2, _, err := app.keys.CreateNamed(context.Background(), string(reqID2), "Paused Key")
	if err != nil {
		t.Fatalf("CreateNamed k2: %v", err)
	}
	reqID3, _ := identity.NewAPIKeyID()
	k3, _, err := app.keys.CreateNamed(context.Background(), string(reqID3), "Expired Key")
	if err != nil {
		t.Fatalf("CreateNamed k3: %v", err)
	}
	key1ID, key2ID, key3ID := string(k1.Key.ID), string(k2.Key.ID), string(k3.Key.ID)
	for _, keyID := range []string{key1ID, key2ID, key3ID} {
		bindRec := doAdminJSONReq(t, app, http.MethodPut, currentInstallManagementAPIV2Prefix+"cpamp/api-keys/"+keyID+"/policy", `{"policyId":"`+policyID+`"}`)
		if bindRec.Code != http.StatusOK {
			t.Fatalf("bind %s = %d %s", keyID, bindRec.Code, bindRec.Body.String())
		}
	}
	// Pause key 2 so its effective lifecycle is paused.
	pauseRec := doAdminJSONReq(t, app, http.MethodPost, currentInstallManagementAPIV2Prefix+"api-keys/"+key2ID+"/pause", "")
	if pauseRec.Code != http.StatusOK {
		t.Fatalf("pause key2 = %d %s", pauseRec.Code, pauseRec.Body.String())
	}
	futureExpiry := time.Now().Add(time.Hour).UnixMilli()
	expRec := doAdminJSONReq(t, app, http.MethodPut, currentInstallManagementAPIV2Prefix+"api-keys/"+key2ID+"/expiry", `{"expiresAtMs":`+jsonInt64(futureExpiry)+`}`)
	if expRec.Code != http.StatusOK {
		t.Fatalf("set expiry key2 = %d %s", expRec.Code, expRec.Body.String())
	}
	// Expire key 3 via the service clock-backed expiry (past timestamp) and
	// verify the bindings projection reports lifecycle "expired".
	pastExpiry := time.Now().Add(-time.Minute).UnixMilli()
	exp3Rec := doAdminJSONReq(t, app, http.MethodPut, currentInstallManagementAPIV2Prefix+"api-keys/"+key3ID+"/expiry", `{"expiresAtMs":`+jsonInt64(pastExpiry)+`}`)
	if exp3Rec.Code != http.StatusOK {
		t.Fatalf("set expiry key3 = %d %s", exp3Rec.Code, exp3Rec.Body.String())
	}

	popRec := doAdminJSONReq(t, app, http.MethodGet, bindingsURL, "")
	if popRec.Code != http.StatusOK {
		t.Fatalf("GET populated bindings = %d %s", popRec.Code, popRec.Body.String())
	}
	var popView governancesvc.PolicyBindingsView
	if err := json.Unmarshal(popRec.Body.Bytes(), &popView); err != nil {
		t.Fatalf("decode populated bindings: %v", err)
	}
	if len(popView.Bindings) != 3 {
		t.Fatalf("populated bindings count = %d, want 3: %+v", len(popView.Bindings), popView.Bindings)
	}
	byID := map[string]governancesvc.PolicyBindingSummaryItem{}
	for _, b := range popView.Bindings {
		byID[string(b.APIKeyID)] = b
	}
	activeItem, ok := byID[key1ID]
	if !ok {
		t.Fatalf("active key missing from bindings: %+v", popView.Bindings)
	}
	if activeItem.KeyName != "Active Key" || activeItem.Lifecycle != "active" || activeItem.Paused || !activeItem.Enabled ||
		activeItem.BindingRevision != 1 || activeItem.CreatedAtMS <= 0 || activeItem.UpdatedAtMS <= 0 || activeItem.MaskedPreview == "" {
		t.Fatalf("active binding item = %+v", activeItem)
	}
	pausedItem, ok := byID[key2ID]
	if !ok {
		t.Fatalf("paused key missing from bindings: %+v", popView.Bindings)
	}
	if pausedItem.KeyName != "Paused Key" || pausedItem.Lifecycle != "paused" || !pausedItem.Paused || !pausedItem.Enabled ||
		pausedItem.ExpiresAtMS != futureExpiry {
		t.Fatalf("paused binding item = %+v", pausedItem)
	}
	expiredItem, ok := byID[key3ID]
	if !ok {
		t.Fatalf("expired key missing from bindings: %+v", popView.Bindings)
	}
	if expiredItem.KeyName != "Expired Key" || expiredItem.Lifecycle != "expired" || expiredItem.Paused || !expiredItem.Enabled ||
		expiredItem.ExpiresAtMS != pastExpiry {
		t.Fatalf("expired binding item = %+v", expiredItem)
	}

	// Unknown policy -> 404 governance_not_found.
	unknownID, _ := resourcepolicy.NewPolicyID()
	unknownRec := doAdminJSONReq(t, app, http.MethodGet, policiesURL+"/"+string(unknownID)+"/bindings", "")
	if unknownRec.Code != http.StatusNotFound {
		t.Fatalf("GET unknown policy bindings = %d %s, want 404", unknownRec.Code, unknownRec.Body.String())
	}
	var unknownErr governanceErrorResponse
	if err := json.Unmarshal(unknownRec.Body.Bytes(), &unknownErr); err != nil || unknownErr.Code != "governance_not_found" {
		t.Fatalf("unknown policy error = %q (%v), want governance_not_found", unknownErr.Code, err)
	}

	// Invalid policyId -> 400 governance_invalid_request.
	invalidRec := doAdminJSONReq(t, app, http.MethodGet, policiesURL+"/not-a-policy-id/bindings", "")
	if invalidRec.Code != http.StatusBadRequest {
		t.Fatalf("GET invalid policyId bindings = %d %s, want 400", invalidRec.Code, invalidRec.Body.String())
	}
	var invalidErr governanceErrorResponse
	if err := json.Unmarshal(invalidRec.Body.Bytes(), &invalidErr); err != nil || invalidErr.Code != "governance_invalid_request" {
		t.Fatalf("invalid policy error = %q (%v), want governance_invalid_request", invalidErr.Code, err)
	}

	// Wrong method -> 405 Allow: GET.
	postRec := doAdminJSONReq(t, app, http.MethodPost, bindingsURL, "{}")
	if postRec.Code != http.StatusMethodNotAllowed || postRec.Header().Get("Allow") != http.MethodGet {
		t.Fatalf("POST bindings = %d Allow=%q, want 405 GET", postRec.Code, postRec.Header().Get("Allow"))
	}
}

func TestStage5AGovernancePolicyBindingsExternal(t *testing.T) {
	t.Setenv("CPAMP_POLICY_SNAPSHOT_ENABLED", "true")
	app := newInstallationTestApplication(t)
	protectedMgmtKey, err := app.protector.ProtectString("external-mgmt-key")
	if err != nil {
		t.Fatalf("ProtectString: %v", err)
	}
	record, err := app.store.Load(t.Context())
	if err != nil {
		t.Fatalf("store.Load: %v", err)
	}
	if _, err := app.store.Update(t.Context(), record.Operation.Identity, record.Operation.Revision, func(r *freshstore.Record) error {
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
		t.Fatalf("store.Update: %v", err)
	}
	polID, _ := resourcepolicy.NewPolicyID()
	rec := doAdminJSONReq(t, app, http.MethodGet, currentInstallManagementAPIV2Prefix+"cpamp/governance/policies/"+string(polID)+"/bindings", "")
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("external GET policy bindings = %d %s, want 501", rec.Code, rec.Body.String())
	}
	var errResp governanceErrorResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &errResp); err != nil || errResp.Code != governanceUnsupportedExternalCode {
		t.Fatalf("external bindings error = %q (%v), want %q", errResp.Code, err, governanceUnsupportedExternalCode)
	}
}

func jsonInt64(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestStage5AApiKeyReadOnlyGovernanceSummary(t *testing.T) {
	t.Setenv("CPAMP_POLICY_SNAPSHOT_ENABLED", "true")
	app := newInstallationTestApplication(t)
	markFreshProductComplete(t, app)

	// Create two keys; one stays unbound, one is bound to a policy and added to a pool.
	reqID1, _ := identity.NewAPIKeyID()
	boundKey, _, err := app.keys.CreateNamed(context.Background(), string(reqID1), "Bound Key")
	if err != nil {
		t.Fatalf("CreateNamed bound: %v", err)
	}
	reqID2, _ := identity.NewAPIKeyID()
	unboundKey, _, err := app.keys.CreateNamed(context.Background(), string(reqID2), "Unbound Key")
	if err != nil {
		t.Fatalf("CreateNamed unbound: %v", err)
	}
	boundID, unboundID := string(boundKey.Key.ID), string(unboundKey.Key.ID)

	// Create policy + pool via HTTP.
	polRec := doAdminJSONReq(t, app, http.MethodPost, currentInstallManagementAPIV2Prefix+"cpamp/governance/policies", `{"name":"Summary Policy","traffic":{"rpm":60}}`)
	if polRec.Code != http.StatusCreated {
		t.Fatalf("POST policy = %d %s", polRec.Code, polRec.Body.String())
	}
	var polResp governancePolicyMutationResponse
	if err := json.Unmarshal(polRec.Body.Bytes(), &polResp); err != nil {
		t.Fatalf("decode policy: %v", err)
	}
	policyID := string(polResp.Policy.ID)
	poolRec := doAdminJSONReq(t, app, http.MethodPost, currentInstallManagementAPIV2Prefix+"cpamp/governance/pools", `{"name":"Summary Pool","rules":[{"metric":"request","enforcement":"soft","action":"reject","durability":"none","limitValue":10,"window":{"kind":"lifetime"}}]}`)
	if poolRec.Code != http.StatusCreated {
		t.Fatalf("POST pool = %d %s", poolRec.Code, poolRec.Body.String())
	}
	var poolResp governancePoolMutationResponse
	if err := json.Unmarshal(poolRec.Body.Bytes(), &poolResp); err != nil {
		t.Fatalf("decode pool: %v", err)
	}
	poolID := string(poolResp.Pool.ID)
	if bindRec := doAdminJSONReq(t, app, http.MethodPut, currentInstallManagementAPIV2Prefix+"cpamp/api-keys/"+boundID+"/policy", `{"policyId":"`+policyID+`"}`); bindRec.Code != http.StatusOK {
		t.Fatalf("bind key = %d %s", bindRec.Code, bindRec.Body.String())
	}
	if memberRec := doAdminJSONReq(t, app, http.MethodPut, currentInstallManagementAPIV2Prefix+"cpamp/governance/pools/"+poolID+"/members/"+boundID, ""); memberRec.Code != http.StatusOK {
		t.Fatalf("add pool member = %d %s", memberRec.Code, memberRec.Body.String())
	}

	// GET /api/v2/api-keys returns enriched summary fields.
	listRec := doAdminJSONReq(t, app, http.MethodGet, currentInstallManagementAPIV2Prefix+"api-keys", "")
	if listRec.Code != http.StatusOK {
		t.Fatalf("GET api-keys = %d %s", listRec.Code, listRec.Body.String())
	}
	var listResp struct {
		Keys []struct {
			ID         string `json:"id"`
			PolicyID   string `json:"policyId"`
			PolicyName string `json:"policyName"`
			PoolCount  int    `json:"poolCount"`
		} `json:"keys"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode api-keys: %v", err)
	}
	found := map[string]struct {
		PolicyID   string
		PolicyName string
		PoolCount  int
	}{}
	for _, k := range listResp.Keys {
		found[k.ID] = struct {
			PolicyID   string
			PolicyName string
			PoolCount  int
		}{k.PolicyID, k.PolicyName, k.PoolCount}
	}
	boundSummary, ok := found[boundID]
	if !ok || boundSummary.PolicyID != policyID || boundSummary.PolicyName != "Summary Policy" || boundSummary.PoolCount != 1 {
		t.Fatalf("bound key summary = %+v (found=%v)", boundSummary, ok)
	}
	unboundSummary, ok := found[unboundID]
	if !ok || unboundSummary.PolicyID != "" || unboundSummary.PolicyName != "" || unboundSummary.PoolCount != 0 {
		t.Fatalf("unbound key summary = %+v (found=%v)", unboundSummary, ok)
	}
	// Unbound key must omit the optional fields entirely.
	if strings.Contains(listRec.Body.String(), `"name":"Unbound Key"`) && strings.Contains(listRec.Body.String(), `"policyId":""`) {
		t.Fatalf("unbound key must omit empty policy fields: %s", listRec.Body.String())
	}

	// GET /api/v2/api-keys/{id} returns the same enriched summary for the bound key.
	detailRec := doAdminJSONReq(t, app, http.MethodGet, currentInstallManagementAPIV2Prefix+"api-keys/"+boundID, "")
	if detailRec.Code != http.StatusOK {
		t.Fatalf("GET api-key detail = %d %s", detailRec.Code, detailRec.Body.String())
	}
	var detail struct {
		ID         string `json:"id"`
		PolicyID   string `json:"policyId"`
		PolicyName string `json:"policyName"`
		PoolCount  int    `json:"poolCount"`
	}
	if err := json.Unmarshal(detailRec.Body.Bytes(), &detail); err != nil {
		t.Fatalf("decode api-key detail: %v", err)
	}
	if detail.PolicyID != policyID || detail.PolicyName != "Summary Policy" || detail.PoolCount != 1 {
		t.Fatalf("bound key detail summary = %+v", detail)
	}
	// Unbound key detail omits policy fields.
	unboundDetail := doAdminJSONReq(t, app, http.MethodGet, currentInstallManagementAPIV2Prefix+"api-keys/"+unboundID, "")
	if unboundDetail.Code != http.StatusOK {
		t.Fatalf("GET unbound api-key detail = %d %s", unboundDetail.Code, unboundDetail.Body.String())
	}
	if strings.Contains(unboundDetail.Body.String(), `"policyId"`) || strings.Contains(unboundDetail.Body.String(), `"poolCount"`) {
		t.Fatalf("unbound key detail must omit governance summary fields: %s", unboundDetail.Body.String())
	}
}

// freshGovernanceSummaryHarness is one completed Fresh installation (New
// Managed, Adopt or Connect External) whose key authority answers the canonical
// SurfaceKeyOperation requests, seeded with a bound policy and shared pool
// membership for one managed key.
type freshGovernanceSummaryHarness struct {
	app      *freshApplication
	boundID  string
	policyID string
}

func (h *freshGovernanceSummaryHarness) callList(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	return doAdminJSONReq(t, h.app, http.MethodGet, currentInstallManagementAPIV2Prefix+"api-keys", "")
}

// newFreshManagedGovernanceSummaryHarness builds a completed New Managed
// installation whose destination CPA already carries the installed key, then
// binds that key to a policy and adds it to a shared pool.
func newFreshManagedGovernanceSummaryHarness(t *testing.T) *freshGovernanceSummaryHarness {
	t.Helper()
	harness := newManagedInstallHarness(t)
	app := harness.app
	keyID := string(harness.installKey.ID)

	polRec := doAdminJSONReq(t, app, http.MethodPost, currentInstallManagementAPIV2Prefix+"cpamp/governance/policies", `{"name":"Fresh Managed Policy","traffic":{"rpm":60}}`)
	if polRec.Code != http.StatusCreated {
		t.Fatalf("POST policy = %d %s", polRec.Code, polRec.Body.String())
	}
	var polResp governancePolicyMutationResponse
	if err := json.Unmarshal(polRec.Body.Bytes(), &polResp); err != nil {
		t.Fatalf("decode policy: %v", err)
	}
	policyID := string(polResp.Policy.ID)
	poolRec := doAdminJSONReq(t, app, http.MethodPost, currentInstallManagementAPIV2Prefix+"cpamp/governance/pools", `{"name":"Fresh Pool","rules":[{"metric":"request","enforcement":"soft","action":"reject","durability":"none","limitValue":10,"window":{"kind":"lifetime"}}]}`)
	if poolRec.Code != http.StatusCreated {
		t.Fatalf("POST pool = %d %s", poolRec.Code, poolRec.Body.String())
	}
	var poolResp governancePoolMutationResponse
	if err := json.Unmarshal(poolRec.Body.Bytes(), &poolResp); err != nil {
		t.Fatalf("decode pool: %v", err)
	}
	if bindRec := doAdminJSONReq(t, app, http.MethodPut, currentInstallManagementAPIV2Prefix+"cpamp/api-keys/"+keyID+"/policy", `{"policyId":"`+policyID+`"}`); bindRec.Code != http.StatusOK {
		t.Fatalf("bind key = %d %s", bindRec.Code, bindRec.Body.String())
	}
	if memberRec := doAdminJSONReq(t, app, http.MethodPut, currentInstallManagementAPIV2Prefix+"cpamp/governance/pools/"+string(poolResp.Pool.ID)+"/members/"+keyID, ""); memberRec.Code != http.StatusOK {
		t.Fatalf("add pool member = %d %s", memberRec.Code, memberRec.Body.String())
	}
	return &freshGovernanceSummaryHarness{app: app, boundID: keyID, policyID: policyID}
}

type governanceSummaryRow struct {
	ID                     string `json:"id"`
	PolicyID               string `json:"policyId"`
	PolicyName             string `json:"policyName"`
	PoolCount              int    `json:"poolCount"`
	GovernanceSummaryState string `json:"governanceSummaryState"`
}

func decodeGovernanceSummaryRows(t *testing.T, body []byte) (map[string]governanceSummaryRow, string, []governanceSummaryRow) {
	t.Helper()
	var resp struct {
		Keys []governanceSummaryRow `json:"keys"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("decode api-keys: %v (%s)", err, string(body))
	}
	byID := make(map[string]governanceSummaryRow, len(resp.Keys))
	for _, k := range resp.Keys {
		byID[k.ID] = k
	}
	return byID, string(body), resp.Keys
}

func assertGovernanceSummaryRow(t *testing.T, label string, rows map[string]governanceSummaryRow, raw string, id, policyID, policyName string, poolCount int) {
	t.Helper()
	row, ok := rows[id]
	if !ok {
		t.Fatalf("%s: key %s missing from list: %s", label, id, raw)
	}
	if row.PolicyID != policyID || row.PolicyName != policyName || row.PoolCount != poolCount || row.GovernanceSummaryState != "" {
		t.Fatalf("%s: key %s governance summary = %+v, want policyId=%q policyName=%q poolCount=%d governanceSummaryState=\"\"", label, id, row, policyID, policyName, poolCount)
	}
}

// TestStage5AKeyListGovernanceSummaryFreshManaged proves a committed authority
// targeting SurfaceKeyOperation (ObservedKeyListStamped -> ActiveSecretMap)
// carries the read-only policy/pool summary on Fresh Managed and Fresh External
// (where governance is unsupported and the summary must be omitted).
func TestStage5AKeyListGovernanceSummaryFreshManaged(t *testing.T) {
	t.Setenv("CPAMP_INGRESS_CONTROL_URL", "")
	t.Setenv("CPAMP_POLICY_SNAPSHOT_ENABLED", "true")

	t.Run("fresh_managed_observed_key_list", func(t *testing.T) {
		h := newFreshManagedGovernanceSummaryHarness(t)
		op, err := h.app.current(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		authority := h.app.keyApply.ForOperation(op)
		if authority == nil || authority.Profile() != freshkeyapply.ProfileManaged ||
			!authority.Targets(op, freshkeyapply.SurfaceKeyOperation) {
			t.Fatalf("managed authority/product did not reach SurfaceKeyOperation: %+v", op.Strategy)
		}
		rec := h.callList(t)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET api-keys = %d %s", rec.Code, rec.Body.String())
		}
		rows, raw, _ := decodeGovernanceSummaryRows(t, rec.Body.Bytes())
		assertGovernanceSummaryRow(t, "fresh managed list", rows, raw, h.boundID, h.policyID, "Fresh Managed Policy", 1)

		// Key mutations return the same read-only summary as the read path.
		pauseRec := doAdminJSONReq(t, h.app, http.MethodPost, currentInstallManagementAPIV2Prefix+"api-keys/"+h.boundID+"/pause", "")
		if pauseRec.Code != http.StatusOK {
			t.Fatalf("pause = %d %s", pauseRec.Code, pauseRec.Body.String())
		}
		var paused governanceSummaryRow
		if err := json.Unmarshal(pauseRec.Body.Bytes(), &paused); err != nil {
			t.Fatalf("decode pause: %v", err)
		}
		if paused.PolicyID != h.policyID || paused.PolicyName != "Fresh Managed Policy" || paused.PoolCount != 1 {
			t.Fatalf("pause summary = %+v, want policyId=%q poolCount=1", paused, h.policyID)
		}
		expRec := doAdminJSONReq(t, h.app, http.MethodPut, currentInstallManagementAPIV2Prefix+"api-keys/"+h.boundID+"/expiry", `{"expiresAtMs":`+jsonInt64(time.Now().Add(time.Hour).UnixMilli())+`}`)
		if expRec.Code != http.StatusOK {
			t.Fatalf("expiry = %d %s", expRec.Code, expRec.Body.String())
		}
		var expired governanceSummaryRow
		if err := json.Unmarshal(expRec.Body.Bytes(), &expired); err != nil {
			t.Fatalf("decode expiry: %v", err)
		}
		if expired.PolicyID != h.policyID || expired.PolicyName != "Fresh Managed Policy" || expired.PoolCount != 1 {
			t.Fatalf("expiry summary = %+v, want policyId=%q poolCount=1", expired, h.policyID)
		}
	})

}

// TestStage5AKeyListGovernanceSummaryFreshExternal proves External mode never
// reports a Manager-side governance summary even when a binding/pool row exists
// for the workspace key: ObservedKeyList strips it and the API answers 200 with
// policyId/policyName/poolCount omitted.
func TestStage5AKeyListGovernanceSummaryFreshExternal(t *testing.T) {
	t.Setenv("CPAMP_INGRESS_CONTROL_URL", "")
	t.Setenv("CPAMP_POLICY_SNAPSHOT_ENABLED", "true")

	var (
		cpaKeys    []string
		cpaKeysMu  sync.Mutex
		mgmtSecret = strings.Repeat("a", 64)
	)
	cpaServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+mgmtSecret {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v8/management/config/access/api-keys":
			cpaKeysMu.Lock()
			keys := append([]string(nil), cpaKeys...)
			cpaKeysMu.Unlock()
			_ = json.NewEncoder(w).Encode(keys)
		case r.Method == http.MethodGet && r.URL.Path == "/v8/management/config.yaml":
			cpaKeysMu.Lock()
			keys := append([]string(nil), cpaKeys...)
			cpaKeysMu.Unlock()
			data, _ := json.Marshal(map[string]any{"config-version": 8, "access": map[string]any{"api-keys": keys}})
			_, _ = w.Write(data)
		case r.Method == http.MethodGet && r.URL.Path == "/v8/management/config":
			_, _ = w.Write([]byte(`{"config-version":8}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v0/management/config":
			w.Header().Set("X-CPA-Version", "v8.0.13")
			_, _ = w.Write([]byte(`{}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(cpaServer.Close)

	app, closeApp := newA3TestApp(t)
	t.Cleanup(closeApp)
	baseURL, err := cpa.NormalizeV8BaseURL(cpaServer.URL)
	if err != nil {
		t.Fatal(err)
	}
	protected, err := app.protector.ProtectString(mgmtSecret)
	if err != nil {
		t.Fatal(err)
	}
	record, err := app.store.Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.store.Update(t.Context(), record.Operation.Identity, record.Operation.Revision, func(r *freshstore.Record) error {
		r.Operation.Strategy = bootstrap.FreshStrategyCheckpoint{
			Strategy: bootstrap.ConnectExternal, Stage: "committed",
			TargetIdentity: freshkeyapply.ExternalIdentity(baseURL), TargetGeneration: 1,
		}
		r.Connection = &model.ManagerCPAConnectionConfig{CPABaseURL: baseURL, ManagementKey: protected}
		r.Operation.ProductComplete = true
		return nil
	}); err != nil {
		t.Fatalf("store.Update: %v", err)
	}
	app.externalSource = externalInstallSource(app.store, app.protector)
	app.keyApply = freshkeyapply.NewExternal(app.keyRepo, app.keys, app.externalSource)

	// Stage one workspace key and make the user's CPA carry it so the observed
	// list reports it as effective_observed.
	created := app.keyApplyKeys(t, strings.Repeat("a", 32))
	keyID := string(created.Key.ID)
	cpaKeysMu.Lock()
	cpaKeys = append(cpaKeys, created.CreatedSecret)
	cpaKeysMu.Unlock()

	op, err := app.current(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	authority := app.keyApply.ForOperation(op)
	if authority == nil || authority.Profile() != freshkeyapply.ProfileExternal ||
		!authority.Targets(op, freshkeyapply.SurfaceKeyOperation) {
		t.Fatalf("external authority/product did not reach SurfaceKeyOperation: %+v", op.Strategy)
	}

	// Seed a Manager-side policy binding and shared-pool membership for the same
	// key directly: External governance routes are closed, so these rows only
	// exist to prove the External projection strips a summary it would otherwise
	// find.
	seedGovernanceBindingAndPool(t, app.usageDB, keyID, "External Policy")
	if summary, err := app.keyRepo.KeyGovernanceSummaries(t.Context(), []identity.APIKeyID{created.Key.ID}); err != nil || summary[created.Key.ID].PolicyID == "" {
		t.Fatalf("seed binding/pool not visible to repository: %+v (%v)", summary, err)
	}

	listRec := doAdminJSONReq(t, app, http.MethodGet, currentInstallManagementAPIV2Prefix+"api-keys", "")
	if listRec.Code != http.StatusOK {
		t.Fatalf("GET api-keys = %d %s", listRec.Code, listRec.Body.String())
	}
	rows, raw, all := decodeGovernanceSummaryRows(t, listRec.Body.Bytes())
	if _, ok := rows[keyID]; !ok {
		t.Fatalf("external key %s missing from list: %s", keyID, raw)
	}
	for _, k := range all {
		if k.PolicyID != "" || k.PolicyName != "" || k.PoolCount != 0 {
			t.Fatalf("external list leaked a governance summary: %+v (%s)", k, raw)
		}
	}
	if strings.Contains(raw, `"policyId"`) || strings.Contains(raw, `"policyName"`) || strings.Contains(raw, `"poolCount"`) {
		t.Fatalf("external list must omit governance summary fields: %s", raw)
	}
}

// seedGovernanceBindingAndPool writes one active policy, its binding and a
// shared-pool membership for the key directly through the Manager database.
func seedGovernanceBindingAndPool(t *testing.T, db *sql.DB, keyID, policyName string) {
	t.Helper()
	nowMS := time.Now().UnixMilli()
	if db == nil {
		t.Fatal("seed governance rows: nil database")
	}
	policyID, err := resourcepolicy.NewPolicyID()
	if err != nil {
		t.Fatalf("NewPolicyID: %v", err)
	}
	poolID, err := resourcepolicy.NewPoolID()
	if err != nil {
		t.Fatalf("NewPoolID: %v", err)
	}
	for _, stmt := range []struct {
		query string
		args  []any
	}{
		{`insert into gateway_quota_policies (id, revision, state, enforcement, action, name, created_at_ms, updated_at_ms) values (?, 1, 'active', 'observed', 'notify', ?, ?, ?)`,
			[]any{string(policyID), policyName, nowMS, nowMS}},
		{`insert into gateway_api_key_policy_bindings (api_key_id, policy_id, revision, enabled, created_at_ms, updated_at_ms) values (?, ?, 1, 1, ?, ?)`,
			[]any{keyID, string(policyID), nowMS, nowMS}},
		{`insert into gateway_shared_quota_pools (id, name, revision, state, created_at_ms, updated_at_ms) values (?, 'External Pool', 1, 'active', ?, ?)`,
			[]any{string(poolID), nowMS, nowMS}},
		{`insert into gateway_shared_quota_pool_memberships (pool_id, api_key_id, created_at_ms) values (?, ?, ?)`,
			[]any{string(poolID), keyID, nowMS}},
	} {
		if _, err := db.ExecContext(t.Context(), stmt.query, stmt.args...); err != nil {
			t.Fatalf("seed governance row (%s): %v", stmt.query, err)
		}
	}
}

// TestStage5AKeyListGovernanceSummaryUpgradeManaged proves the completed
// Managed Upgrade list route (ObservedKeyList -> ActiveSecretMap) enriches the
// bound key with policyId/policyName/poolCount.
//
// The route is exercised through the real upgradeKeyWorkspace.serveHTTP ->
// serveList -> authority.ObservedKeyList contract, with the managed authority
// injected so the recorded key's governance summary is read through
// ActiveSecretMap exactly as in production.
func TestStage5AKeyListGovernanceSummaryUpgradeManaged(t *testing.T) {
	t.Setenv("CPAMP_POLICY_SNAPSHOT_ENABLED", "true")

	st, cfg, _ := seedCompletedManagedUpgradeStore(t, "/upg-console", "/upg-api")
	keyBytes, _, err := security.LoadOrCreateDataKey("", cfg.DataKeyPath)
	if err != nil {
		t.Fatal(err)
	}
	protector, err := security.NewProtector(keyBytes)
	if err != nil {
		t.Fatal(err)
	}
	ws, closeWS, err := newUpgradeAPIKeysHandler(upgradeAPIKeysConfig{
		DB:        st.SQLDB(),
		Protector: protector,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closeWS)

	// Stage one canonical key so the workspace has a row to enrich.
	created, _, err := ws.keys.CreateNamed(t.Context(), strings.Repeat("a", 32), "Upgrade Managed Key")
	if err != nil {
		t.Fatalf("CreateNamed: %v", err)
	}
	keyID := string(created.Key.ID)
	seedGovernanceBindingAndPool(t, st.SQLDB(), keyID, "Upgrade Managed Policy")
	var policyID string
	if err := st.SQLDB().QueryRowContext(t.Context(),
		`select policy_id from gateway_api_key_policy_bindings where api_key_id = ?`, keyID).Scan(&policyID); err != nil {
		t.Fatalf("read seeded policy binding: %v", err)
	}

	// Build a managed authority over the same key repository and inject it into
	// the workspace so the list route resolves it without re-running the
	// qualification-gated destination loader.
	rt := &upgradeCanonicalTestRuntime{
		status: model.RuntimeObservedStatus{
			Identity:        "embedded-default",
			Generation:      21,
			ProtocolVersion: "v1",
			State:           model.RuntimeStateReady,
			ActiveGatewayArtifact: &model.ActiveGatewayArtifact{
				Engine:     "cpa",
				ArtifactID: model.RuntimeArtifactID("sha256:" + strings.Repeat("a", 64)),
				Version:    "8.0.64",
			},
		},
	}
	ws.runtime = rt
	ws.managedEndpoint = "http://127.0.0.1:18318"
	ws.managedAuthority = freshkeyapply.NewManaged(ws.keyRepo, ws.keys, rt, ws.managedEndpoint, func(context.Context) (freshkeyapply.ManagedInstall, error) {
		return freshkeyapply.ManagedInstall{
			RunID:           "upgrade_managed:test:test",
			Generation:      "21",
			Identity:        "embedded-default",
			ArtifactID:      "sha256:" + strings.Repeat("a", 64),
			BaseURL:         "http://127.0.0.1:18318",
			ManagementKey:   strings.Repeat("e", 64),
			Strategy:        freshkeyapply.StrategyUpgradedManaged,
			ProductComplete: true,
		}, nil
	})
	// Drive the real list route (serveList -> authority.ObservedKeyList) with
	// the injected authority: this is the exact call the canonical route makes
	// once resolveManagedAuthority has produced the authority.
	listRec := httptest.NewRecorder()
	ws.serveList(listRec, httptest.NewRequest(http.MethodGet, currentInstallManagementAPIV2Prefix+"api-keys", nil), ws.managedAuthority, false, 21)
	if listRec.Code != http.StatusOK {
		t.Fatalf("GET api-keys = %d %s", listRec.Code, listRec.Body.String())
	}
	rows, raw, _ := decodeGovernanceSummaryRows(t, listRec.Body.Bytes())
	assertGovernanceSummaryRow(t, "upgrade managed list", rows, raw, keyID, policyID, "Upgrade Managed Policy", 1)
}

// TestStage5AKeyListGovernanceSummaryUpgradeExternal proves the External key
// list (ObservedKeyList for an External authority) strips the read-only
// governance summary even when a policy binding and shared-pool membership
// exist for the same workspace key.
func TestStage5AKeyListGovernanceSummaryUpgradeExternal(t *testing.T) {
	t.Setenv("CPAMP_POLICY_SNAPSHOT_ENABLED", "true")

	extKey := strings.Repeat("a", 64)
	clientKey := "sk-upgrade-external-key-01"
	extCPA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+extKey {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("X-CPA-Version", "v8.0.64")
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v8/management/config":
			_ = json.NewEncoder(w).Encode(map[string]any{"config-version": 8, "access": map[string]any{"api-keys": []string{clientKey}}})
		case r.Method == http.MethodGet && r.URL.Path == "/v8/management/config/access/api-keys":
			_ = json.NewEncoder(w).Encode([]string{clientKey})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/models":
			_, _ = w.Write([]byte(`{"data":[]}`))
		default:
			_, _ = w.Write([]byte(`{"ok":true}`))
		}
	}))
	defer extCPA.Close()

	st, cfg, _ := seedCompletedExternalUpgradeStore(t, "/ext-console", extCPA.URL)
	keyBytes, _, err := security.LoadOrCreateDataKey("", cfg.DataKeyPath)
	if err != nil {
		t.Fatal(err)
	}
	protector, err := security.NewProtector(keyBytes)
	if err != nil {
		t.Fatal(err)
	}
	ws, closeWS, err := newUpgradeAPIKeysHandler(upgradeAPIKeysConfig{
		DB:        st.SQLDB(),
		Protector: protector,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closeWS)

	created, _, err := ws.keys.CreateNamed(t.Context(), strings.Repeat("b", 32), "External Upgrade Key")
	if err != nil {
		t.Fatalf("CreateNamed: %v", err)
	}
	keyID := string(created.Key.ID)
	seedGovernanceBindingAndPool(t, st.SQLDB(), keyID, "Upgrade External Policy")
	if summary, err := ws.keyRepo.KeyGovernanceSummaries(t.Context(), []identity.APIKeyID{created.Key.ID}); err != nil || summary[created.Key.ID].PolicyID == "" {
		t.Fatalf("seed binding/pool not visible to repository: %+v (%v)", summary, err)
	}

	baseURL := strings.TrimRight(extCPA.URL, "/")
	ws.runtime = &upgradeCanonicalTestRuntime{}
	extAuthority := freshkeyapply.NewExternal(ws.keyRepo, ws.keys, func(context.Context) (freshkeyapply.ExternalInstall, error) {
		return freshkeyapply.ExternalInstall{
			BaseURL:       baseURL,
			ManagementKey: extKey,
			Identity:      freshkeyapply.ExternalIdentity(baseURL),
			Checkpoint:    1,
		}, nil
	})

	// ObservedKeyList is exactly what serveList invokes for an External
	// authority; it must strip the Manager-side governance summary.
	keys, _, err := extAuthority.ObservedKeyList(t.Context(), 1)
	if err != nil {
		t.Fatalf("ObservedKeyList: %v", err)
	}
	var found bool
	for _, k := range keys {
		if string(k.ID) == keyID {
			found = true
		}
		if k.PolicyID != "" || k.PolicyName != "" || k.PoolCount != 0 || k.GovernanceSummaryState != "" {
			t.Fatalf("external observed key leaked a governance summary: %+v", k)
		}
	}
	if !found {
		t.Fatalf("external observed list missing key %s: %+v", keyID, keys)
	}
}

func assertRawKeyOmitsGovernanceSummary(t *testing.T, label, raw string) {
	t.Helper()
	for _, field := range []string{`"policyId"`, `"policyName"`, `"poolCount"`, `"governanceSummaryState"`} {
		if strings.Contains(raw, field) {
			t.Fatalf("%s: External response exposed %s: %s", label, field, raw)
		}
	}
}

func assertKeySummaryEmpty(t *testing.T, label string, row governanceSummaryRow) {
	t.Helper()
	if row.PolicyID != "" || row.PolicyName != "" || row.PoolCount != 0 || row.GovernanceSummaryState != "" {
		t.Fatalf("%s: External response leaked governance summary: %+v", label, row)
	}
}

func assertKeySummaryPopulated(t *testing.T, label string, row governanceSummaryRow, policyID, policyName string, poolCount int) {
	t.Helper()
	if row.PolicyID != policyID || row.PolicyName != policyName || row.PoolCount != poolCount || row.GovernanceSummaryState != "" {
		t.Fatalf("%s: governance summary = %+v, want policyId=%q policyName=%q poolCount=%d governanceSummaryState=\"\"", label, row, policyID, policyName, poolCount)
	}
}

// TestStage5AManagedKeyEndpointsPopulateGovernanceSummary proves Managed mode
// keeps populating the read-only governance summary on single-key read, rename,
// create replay and regenerate responses.
func TestStage5AManagedKeyEndpointsPopulateGovernanceSummary(t *testing.T) {
	t.Setenv("CPAMP_INGRESS_CONTROL_URL", "")
	t.Setenv("CPAMP_POLICY_SNAPSHOT_ENABLED", "true")
	h := newFreshManagedGovernanceSummaryHarness(t)

	detailRec := doAdminJSONReq(t, h.app, http.MethodGet, currentInstallManagementAPIV2Prefix+"api-keys/"+h.boundID, "")
	if detailRec.Code != http.StatusOK {
		t.Fatalf("GET detail = %d %s", detailRec.Code, detailRec.Body.String())
	}
	var detail governanceSummaryRow
	if err := json.Unmarshal(detailRec.Body.Bytes(), &detail); err != nil {
		t.Fatalf("decode detail: %v", err)
	}
	assertKeySummaryPopulated(t, "managed detail", detail, h.policyID, "Fresh Managed Policy", 1)

	renameRec := doAdminJSONReq(t, h.app, http.MethodPut, currentInstallManagementAPIV2Prefix+"api-keys/"+h.boundID,
		`{"name":"Renamed Managed Key","nameRevision":1}`)
	if renameRec.Code != http.StatusOK {
		t.Fatalf("PUT rename = %d %s", renameRec.Code, renameRec.Body.String())
	}
	var renamed governanceSummaryRow
	if err := json.Unmarshal(renameRec.Body.Bytes(), &renamed); err != nil {
		t.Fatalf("decode rename: %v", err)
	}
	assertKeySummaryPopulated(t, "managed rename", renamed, h.policyID, "Fresh Managed Policy", 1)

	regenRec := doAdminJSONReq(t, h.app, http.MethodPost,
		currentInstallManagementAPIV2Prefix+"api-keys/"+h.boundID+"/regenerate",
		`{"requestId":"`+strings.Repeat("7", 32)+`"}`)
	if regenRec.Code != http.StatusOK {
		t.Fatalf("POST regenerate = %d %s", regenRec.Code, regenRec.Body.String())
	}
	var regenerated struct {
		Key governanceSummaryRow `json:"key"`
	}
	if err := json.Unmarshal(regenRec.Body.Bytes(), &regenerated); err != nil {
		t.Fatalf("decode regenerate: %v", err)
	}
	assertKeySummaryPopulated(t, "managed regenerate", regenerated.Key, h.policyID, "Fresh Managed Policy", 1)

	createReq := strings.Repeat("8", 32)
	createRec := doAdminJSONReq(t, h.app, http.MethodPost, currentInstallManagementAPIV2Prefix+"api-keys",
		`{"requestId":"`+createReq+`","name":"Managed Create Target"}`)
	if createRec.Code != http.StatusCreated {
		t.Fatalf("POST create = %d %s", createRec.Code, createRec.Body.String())
	}
	var created clientKeyCreateResponse
	if err := json.Unmarshal(createRec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode create: %v", err)
	}
	newID := string(created.Key.ID)
	seedGovernanceBindingAndPool(t, h.app.usageDB, newID, "Managed Created Policy")
	summary, err := h.app.keyRepo.KeyGovernanceSummaries(t.Context(), []identity.APIKeyID{created.Key.ID})
	if err != nil || summary[created.Key.ID].PolicyID == "" {
		t.Fatalf("seeded summary not visible: %+v (%v)", summary, err)
	}
	replayRec := doAdminJSONReq(t, h.app, http.MethodPost, currentInstallManagementAPIV2Prefix+"api-keys",
		`{"requestId":"`+createReq+`"}`)
	if replayRec.Code != http.StatusOK && replayRec.Code != http.StatusCreated {
		t.Fatalf("POST create replay = %d %s", replayRec.Code, replayRec.Body.String())
	}
	var replayed struct {
		Key governanceSummaryRow `json:"key"`
	}
	if err := json.Unmarshal(replayRec.Body.Bytes(), &replayed); err != nil {
		t.Fatalf("decode create replay: %v", err)
	}
	assertKeySummaryPopulated(t, "managed create replay", replayed.Key,
		summary[created.Key.ID].PolicyID, summary[created.Key.ID].PolicyName, summary[created.Key.ID].PoolCount)
}

// TestStage5AExternalKeyEndpointsOmitGovernanceSummary proves External mode
// keeps policyId/policyName/poolCount out of every single-key response even when
// a Manager-side binding and pool membership exist for the same workspace key.
func TestStage5AExternalKeyEndpointsOmitGovernanceSummary(t *testing.T) {
	t.Setenv("CPAMP_INGRESS_CONTROL_URL", "")
	t.Setenv("CPAMP_POLICY_SNAPSHOT_ENABLED", "true")
	extCPA := newStatefulExternalCPA(t, externalAuthorityManagement)
	app := newExternalApp(t, extCPA.server.URL, externalAuthorityManagement)

	createReq := strings.Repeat("1", 32)
	createRec := doAdminJSONReq(t, app, http.MethodPost, currentInstallManagementAPIV2Prefix+"api-keys",
		`{"requestId":"`+createReq+`","name":"External Create Target"}`)
	if createRec.Code != http.StatusCreated {
		t.Fatalf("POST api-keys = %d %s", createRec.Code, createRec.Body.String())
	}
	assertRawKeyOmitsGovernanceSummary(t, "create", createRec.Body.String())
	var created clientKeyCreateResponse
	if err := json.Unmarshal(createRec.Body.Bytes(), &created); err != nil || created.Key.ID == "" {
		t.Fatalf("decode created key: %v %s", err, createRec.Body.String())
	}
	keyID := string(created.Key.ID)
	seedGovernanceBindingAndPool(t, app.usageDB, keyID, "External Endpoint Policy")
	summary, err := app.keyRepo.KeyGovernanceSummaries(t.Context(), []identity.APIKeyID{created.Key.ID})
	if err != nil || summary[created.Key.ID].PolicyID == "" {
		t.Fatalf("seeded summary not visible: %+v (%v)", summary, err)
	}

	replayRec := doAdminJSONReq(t, app, http.MethodPost, currentInstallManagementAPIV2Prefix+"api-keys",
		`{"requestId":"`+createReq+`"}`)
	if replayRec.Code != http.StatusOK && replayRec.Code != http.StatusCreated {
		t.Fatalf("POST api-keys replay = %d %s", replayRec.Code, replayRec.Body.String())
	}
	assertRawKeyOmitsGovernanceSummary(t, "create replay", replayRec.Body.String())
	var replayed struct {
		Key governanceSummaryRow `json:"key"`
	}
	if err := json.Unmarshal(replayRec.Body.Bytes(), &replayed); err != nil {
		t.Fatalf("decode create replay: %v", err)
	}
	assertKeySummaryEmpty(t, "external create replay", replayed.Key)

	detailRec := doAdminJSONReq(t, app, http.MethodGet, currentInstallManagementAPIV2Prefix+"api-keys/"+keyID, "")
	if detailRec.Code != http.StatusOK {
		t.Fatalf("GET detail = %d %s", detailRec.Code, detailRec.Body.String())
	}
	assertRawKeyOmitsGovernanceSummary(t, "detail", detailRec.Body.String())
	var detail governanceSummaryRow
	if err := json.Unmarshal(detailRec.Body.Bytes(), &detail); err != nil {
		t.Fatalf("decode detail: %v", err)
	}
	assertKeySummaryEmpty(t, "external detail", detail)

	requestRec := doAdminJSONReq(t, app, http.MethodGet, currentInstallManagementAPIV2Prefix+"api-keys/requests/"+createReq, "")
	if requestRec.Code != http.StatusOK {
		t.Fatalf("GET request = %d %s", requestRec.Code, requestRec.Body.String())
	}
	assertRawKeyOmitsGovernanceSummary(t, "request detail", requestRec.Body.String())

	renameRec := doAdminJSONReq(t, app, http.MethodPut, currentInstallManagementAPIV2Prefix+"api-keys/"+keyID,
		`{"name":"External Renamed Key","nameRevision":1}`)
	if renameRec.Code != http.StatusOK {
		t.Fatalf("PUT rename = %d %s", renameRec.Code, renameRec.Body.String())
	}
	assertRawKeyOmitsGovernanceSummary(t, "rename", renameRec.Body.String())
	var renamed governanceSummaryRow
	if err := json.Unmarshal(renameRec.Body.Bytes(), &renamed); err != nil {
		t.Fatalf("decode rename: %v", err)
	}
	assertKeySummaryEmpty(t, "external rename", renamed)

	regenRec := doAdminJSONReq(t, app, http.MethodPost,
		currentInstallManagementAPIV2Prefix+"api-keys/"+keyID+"/regenerate",
		`{"requestId":"`+strings.Repeat("2", 32)+`"}`)
	if regenRec.Code != http.StatusOK {
		t.Fatalf("POST regenerate = %d %s", regenRec.Code, regenRec.Body.String())
	}
	assertRawKeyOmitsGovernanceSummary(t, "regenerate", regenRec.Body.String())
	var regenerated struct {
		Key governanceSummaryRow `json:"key"`
	}
	if err := json.Unmarshal(regenRec.Body.Bytes(), &regenerated); err != nil {
		t.Fatalf("decode regenerate: %v", err)
	}
	assertKeySummaryEmpty(t, "external regenerate", regenerated.Key)

	listRec := doAdminJSONReq(t, app, http.MethodGet, currentInstallManagementAPIV2Prefix+"api-keys", "")
	if listRec.Code != http.StatusOK {
		t.Fatalf("GET list = %d %s", listRec.Code, listRec.Body.String())
	}
	assertRawKeyOmitsGovernanceSummary(t, "list", listRec.Body.String())
}

// TestStage5AExternalDegradedKeyListOmitGovernanceSummary proves degraded and
// unverified External list/detail projections still strip the governance
// summary, including when upstream readback and reconciliation fail.
func TestStage5AExternalDegradedKeyListOmitGovernanceSummary(t *testing.T) {
	t.Setenv("CPAMP_INGRESS_CONTROL_URL", "")
	t.Setenv("CPAMP_POLICY_SNAPSHOT_ENABLED", "true")
	extCPA := newStatefulExternalCPA(t, externalAuthorityManagement)
	app := newExternalApp(t, extCPA.server.URL, externalAuthorityManagement)
	created := app.keyApplyKeys(t, strings.Repeat("a", 32))
	keyID := string(created.Key.ID)
	seedGovernanceBindingAndPool(t, app.usageDB, keyID, "External Degraded Policy")

	// Empty snapshot response makes the CPA readback return ErrSourceConflict,
	// which is the degraded/unverified External observation branch.
	extCPA.mu.Lock()
	extCPA.onRequest = func(r *http.Request) bool {
		return r.Method == http.MethodGet &&
			(r.URL.Path == "/v8/management/config/access/api-keys" || r.URL.Path == "/v8/management/config.yaml")
	}
	extCPA.mu.Unlock()

	listRec := doAdminJSONReq(t, app, http.MethodGet, currentInstallManagementAPIV2Prefix+"api-keys", "")
	if listRec.Code != http.StatusOK {
		t.Fatalf("degraded GET list = %d %s", listRec.Code, listRec.Body.String())
	}
	var listBody struct {
		Keys               []governanceSummaryRow `json:"keys"`
		PresenceUnverified bool                   `json:"presenceUnverified"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &listBody); err != nil {
		t.Fatalf("decode degraded list: %v", err)
	}
	if !listBody.PresenceUnverified {
		t.Fatalf("degraded list did not report presenceUnverified: %s", listRec.Body.String())
	}
	if len(listBody.Keys) != 1 || listBody.Keys[0].ID != keyID {
		t.Fatalf("degraded list keys = %+v", listBody.Keys)
	}
	assertRawKeyOmitsGovernanceSummary(t, "degraded list", listRec.Body.String())
	assertKeySummaryEmpty(t, "degraded list", listBody.Keys[0])

	detailRec := doAdminJSONReq(t, app, http.MethodGet, currentInstallManagementAPIV2Prefix+"api-keys/"+keyID, "")
	if detailRec.Code != http.StatusOK {
		t.Fatalf("degraded GET detail = %d %s", detailRec.Code, detailRec.Body.String())
	}
	assertRawKeyOmitsGovernanceSummary(t, "degraded detail", detailRec.Body.String())
	var detail governanceSummaryRow
	if err := json.Unmarshal(detailRec.Body.Bytes(), &detail); err != nil {
		t.Fatalf("decode degraded detail: %v", err)
	}
	assertKeySummaryEmpty(t, "degraded detail", detail)

	if err := app.keyRepo.BeginOperation(t.Context(), keyrepo.Operation{
		ID:          strings.Repeat("f", 32),
		TargetID:    keyID,
		Mode:        "add",
		RunID:       "external:degraded",
		Generation:  "1",
		Revision:    1,
		Outcome:     keyrepo.OutcomePending,
		Steps:       []keyrepo.KeyStep{{Name: "add", State: "unattempted"}},
		CreatedAtMS: time.Now().UnixMilli(),
	}); err != nil {
		t.Fatalf("BeginOperation: %v", err)
	}
	reconcileRec := doAdminJSONReq(t, app, http.MethodGet, currentInstallManagementAPIV2Prefix+"api-keys", "")
	if reconcileRec.Code != http.StatusOK {
		t.Fatalf("reconciliation-degraded GET list = %d %s", reconcileRec.Code, reconcileRec.Body.String())
	}
	var reconcileBody struct {
		Keys               []governanceSummaryRow `json:"keys"`
		PresenceUnverified bool                   `json:"presenceUnverified"`
	}
	if err := json.Unmarshal(reconcileRec.Body.Bytes(), &reconcileBody); err != nil {
		t.Fatalf("decode reconciliation list: %v", err)
	}
	if !reconcileBody.PresenceUnverified {
		t.Fatalf("reconciliation list did not report presenceUnverified: %s", reconcileRec.Body.String())
	}
	if len(reconcileBody.Keys) != 1 || reconcileBody.Keys[0].ID != keyID {
		t.Fatalf("reconciliation list keys = %+v", reconcileBody.Keys)
	}
	assertRawKeyOmitsGovernanceSummary(t, "reconciliation list", reconcileRec.Body.String())
	assertKeySummaryEmpty(t, "reconciliation list", reconcileBody.Keys[0])
}

// TestStage5AUpgradeExternalKeyEndpointsOmitGovernanceSummary proves the
// Upgrade External key routes (list, detail, request detail, rename, create,
// regenerate) never expose Manager-side governance summary fields.
func TestStage5AUpgradeExternalKeyEndpointsOmitGovernanceSummary(t *testing.T) {
	t.Setenv("CPAMP_POLICY_SNAPSHOT_ENABLED", "true")
	extMgmt := strings.Repeat("a", 64)
	extCPA := newStatefulExternalCPA(t, extMgmt)
	st, cfg, _ := seedCompletedExternalUpgradeStore(t, "/ext-console", extCPA.server.URL)
	keyBytes, _, err := security.LoadOrCreateDataKey("", cfg.DataKeyPath)
	if err != nil {
		t.Fatal(err)
	}
	protector, err := security.NewProtector(keyBytes)
	if err != nil {
		t.Fatal(err)
	}
	ws, closeWS, err := newUpgradeAPIKeysHandler(upgradeAPIKeysConfig{
		DB:        st.SQLDB(),
		Protector: protector,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closeWS)

	call := func(method, resource, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, currentInstallManagementAPIV2Prefix+resource, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		ws.serveHTTP(rec, req, resource)
		return rec
	}

	createReq := strings.Repeat("b", 32)
	createRec := call(http.MethodPost, "api-keys", `{"requestId":"`+createReq+`","name":"Upgrade External Create"}`)
	if createRec.Code != http.StatusCreated {
		t.Fatalf("Upgrade External POST api-keys = %d %s", createRec.Code, createRec.Body.String())
	}
	assertRawKeyOmitsGovernanceSummary(t, "upgrade external create", createRec.Body.String())
	var created clientKeyCreateResponse
	if err := json.Unmarshal(createRec.Body.Bytes(), &created); err != nil || created.Key.ID == "" {
		t.Fatalf("decode Upgrade External create: %v %s", err, createRec.Body.String())
	}
	keyID := string(created.Key.ID)
	seedGovernanceBindingAndPool(t, st.SQLDB(), keyID, "Upgrade External Endpoint Policy")
	summary, err := ws.keyRepo.KeyGovernanceSummaries(t.Context(), []identity.APIKeyID{created.Key.ID})
	if err != nil || summary[created.Key.ID].PolicyID == "" {
		t.Fatalf("seeded summary not visible: %+v (%v)", summary, err)
	}

	replayRec := call(http.MethodPost, "api-keys", `{"requestId":"`+createReq+`"}`)
	if replayRec.Code != http.StatusOK && replayRec.Code != http.StatusCreated {
		t.Fatalf("Upgrade External POST api-keys replay = %d %s", replayRec.Code, replayRec.Body.String())
	}
	assertRawKeyOmitsGovernanceSummary(t, "upgrade external create replay", replayRec.Body.String())

	detailRec := call(http.MethodGet, "api-keys/"+keyID, "")
	if detailRec.Code != http.StatusOK {
		t.Fatalf("Upgrade External GET detail = %d %s", detailRec.Code, detailRec.Body.String())
	}
	assertRawKeyOmitsGovernanceSummary(t, "upgrade external detail", detailRec.Body.String())

	requestRec := call(http.MethodGet, "api-keys/requests/"+createReq, "")
	if requestRec.Code != http.StatusOK {
		t.Fatalf("Upgrade External GET request = %d %s", requestRec.Code, requestRec.Body.String())
	}
	assertRawKeyOmitsGovernanceSummary(t, "upgrade external request detail", requestRec.Body.String())

	renameRec := call(http.MethodPut, "api-keys/"+keyID, `{"name":"Upgrade External Renamed","nameRevision":1}`)
	if renameRec.Code != http.StatusOK {
		t.Fatalf("Upgrade External PUT rename = %d %s", renameRec.Code, renameRec.Body.String())
	}
	assertRawKeyOmitsGovernanceSummary(t, "upgrade external rename", renameRec.Body.String())
	var renamed governanceSummaryRow
	if err := json.Unmarshal(renameRec.Body.Bytes(), &renamed); err != nil {
		t.Fatalf("decode Upgrade External rename: %v", err)
	}
	assertKeySummaryEmpty(t, "upgrade external rename", renamed)

	regenRec := call(http.MethodPost, "api-keys/"+keyID+"/regenerate", `{"requestId":"`+strings.Repeat("c", 32)+`"}`)
	if regenRec.Code != http.StatusOK {
		t.Fatalf("Upgrade External regenerate = %d %s", regenRec.Code, regenRec.Body.String())
	}
	assertRawKeyOmitsGovernanceSummary(t, "upgrade external regenerate", regenRec.Body.String())
	var regenerated struct {
		Key governanceSummaryRow `json:"key"`
	}
	if err := json.Unmarshal(regenRec.Body.Bytes(), &regenerated); err != nil {
		t.Fatalf("decode Upgrade External regenerate: %v", err)
	}
	assertKeySummaryEmpty(t, "upgrade external regenerate", regenerated.Key)

	listRec := call(http.MethodGet, "api-keys", "")
	if listRec.Code != http.StatusOK {
		t.Fatalf("Upgrade External GET list = %d %s", listRec.Code, listRec.Body.String())
	}
	assertRawKeyOmitsGovernanceSummary(t, "upgrade external list", listRec.Body.String())

	if err := ws.keyRepo.BeginOperation(t.Context(), keyrepo.Operation{
		ID:          strings.Repeat("d", 32),
		TargetID:    keyID,
		Mode:        "add",
		RunID:       "external:upgrade-degraded",
		Generation:  "1",
		Revision:    1,
		Outcome:     keyrepo.OutcomePending,
		Steps:       []keyrepo.KeyStep{{Name: "add", State: "unattempted"}},
		CreatedAtMS: time.Now().UnixMilli(),
	}); err != nil {
		t.Fatalf("BeginOperation: %v", err)
	}
	reconcileRec := call(http.MethodGet, "api-keys", "")
	if reconcileRec.Code != http.StatusOK {
		t.Fatalf("Upgrade External reconciliation-degraded GET list = %d %s", reconcileRec.Code, reconcileRec.Body.String())
	}
	var reconcileBody struct {
		Keys               []governanceSummaryRow `json:"keys"`
		PresenceUnverified bool                   `json:"presenceUnverified"`
	}
	if err := json.Unmarshal(reconcileRec.Body.Bytes(), &reconcileBody); err != nil {
		t.Fatalf("decode Upgrade External reconciliation list: %v", err)
	}
	if !reconcileBody.PresenceUnverified {
		t.Fatalf("Upgrade External reconciliation list did not report presenceUnverified: %s", reconcileRec.Body.String())
	}
	assertRawKeyOmitsGovernanceSummary(t, "upgrade external reconciliation list", reconcileRec.Body.String())
	for _, row := range reconcileBody.Keys {
		assertKeySummaryEmpty(t, "upgrade external reconciliation list", row)
	}

	extCPA.mu.Lock()
	extCPA.onRequest = func(r *http.Request) bool {
		return r.Method == http.MethodGet &&
			(r.URL.Path == "/v8/management/config/access/api-keys" || r.URL.Path == "/v8/management/config.yaml")
	}
	extCPA.mu.Unlock()
	degradedRec := call(http.MethodGet, "api-keys", "")
	if degradedRec.Code != http.StatusOK {
		t.Fatalf("Upgrade External degraded GET list = %d %s", degradedRec.Code, degradedRec.Body.String())
	}
	var degradedBody struct {
		Keys               []governanceSummaryRow `json:"keys"`
		PresenceUnverified bool                   `json:"presenceUnverified"`
	}
	if err := json.Unmarshal(degradedRec.Body.Bytes(), &degradedBody); err != nil {
		t.Fatalf("decode Upgrade External degraded list: %v", err)
	}
	if !degradedBody.PresenceUnverified {
		t.Fatalf("Upgrade External degraded list did not report presenceUnverified: %s", degradedRec.Body.String())
	}
	assertRawKeyOmitsGovernanceSummary(t, "upgrade external degraded list", degradedRec.Body.String())
	for _, row := range degradedBody.Keys {
		assertKeySummaryEmpty(t, "upgrade external degraded list", row)
	}
}

func TestR139801HTTPFirstTimeBindCASRejectsConcurrentBind(t *testing.T) {
	t.Setenv("CPAMP_POLICY_SNAPSHOT_ENABLED", "true")
	app := newInstallationTestApplication(t)
	markFreshProductComplete(t, app)

	pol1Rec := doAdminJSONReq(t, app, http.MethodPost, currentInstallManagementAPIV2Prefix+"cpamp/governance/policies",
		`{"name":"CAS Policy One","traffic":{"rpm":60}}`)
	if pol1Rec.Code != http.StatusCreated {
		t.Fatalf("POST pol1 = %d %s", pol1Rec.Code, pol1Rec.Body.String())
	}
	var pol1Resp governancePolicyMutationResponse
	if err := json.Unmarshal(pol1Rec.Body.Bytes(), &pol1Resp); err != nil {
		t.Fatalf("decode pol1: %v", err)
	}
	pol1ID := string(pol1Resp.Policy.ID)

	pol2Rec := doAdminJSONReq(t, app, http.MethodPost, currentInstallManagementAPIV2Prefix+"cpamp/governance/policies",
		`{"name":"CAS Policy Two","traffic":{"rpm":120}}`)
	if pol2Rec.Code != http.StatusCreated {
		t.Fatalf("POST pol2 = %d %s", pol2Rec.Code, pol2Rec.Body.String())
	}
	var pol2Resp governancePolicyMutationResponse
	if err := json.Unmarshal(pol2Rec.Body.Bytes(), &pol2Resp); err != nil {
		t.Fatalf("decode pol2: %v", err)
	}
	pol2ID := string(pol2Resp.Policy.ID)

	reqID1, _ := identity.NewAPIKeyID()
	k1, _, err := app.keys.CreateNamed(context.Background(), string(reqID1), "CAS Race Key")
	if err != nil {
		t.Fatalf("CreateNamed k1: %v", err)
	}
	reqID2, _ := identity.NewAPIKeyID()
	k2, _, err := app.keys.CreateNamed(context.Background(), string(reqID2), "CAS Stale Key")
	if err != nil {
		t.Fatalf("CreateNamed k2: %v", err)
	}

	// Submitting expectedBindingRevision=1 on a genuinely unbound key must return 409.
	staleRec := doAdminJSONReq(t, app, http.MethodPut,
		currentInstallManagementAPIV2Prefix+"cpamp/api-keys/"+string(k2.Key.ID)+"/policy",
		`{"policyId":"`+pol1ID+`","expectedBindingRevision":1}`)
	if staleRec.Code != http.StatusConflict {
		t.Fatalf("stale unbound PUT policy = %d %s, want 409", staleRec.Code, staleRec.Body.String())
	}
	var staleErr governanceErrorResponse
	if err := json.Unmarshal(staleRec.Body.Bytes(), &staleErr); err != nil || staleErr.Code != "governance_revision_conflict" {
		t.Fatalf("stale unbound error = %+v (%v), want governance_revision_conflict", staleErr, err)
	}

	// Admin B submits expectedBindingRevision=0 on unbound k1 -> 200 (revision=1).
	winRec := doAdminJSONReq(t, app, http.MethodPut,
		currentInstallManagementAPIV2Prefix+"cpamp/api-keys/"+string(k1.Key.ID)+"/policy",
		`{"policyId":"`+pol1ID+`","expectedBindingRevision":0}`)
	if winRec.Code != http.StatusOK {
		t.Fatalf("Admin B first-time bind = %d %s, want 200", winRec.Code, winRec.Body.String())
	}
	var winResp struct {
		Binding governancesvc.KeyBindingView `json:"binding"`
	}
	if err := json.Unmarshal(winRec.Body.Bytes(), &winResp); err != nil {
		t.Fatalf("decode Admin B bind: %v", err)
	}
	if winResp.Binding.PolicyID != pol1Resp.Policy.ID || winResp.Binding.Revision != 1 {
		t.Fatalf("Admin B binding = %+v, want policyId=%s revision=1", winResp.Binding, pol1ID)
	}

	// Admin A submits expectedBindingRevision=0 for Policy 2 -> 409 conflict.
	loseRec := doAdminJSONReq(t, app, http.MethodPut,
		currentInstallManagementAPIV2Prefix+"cpamp/api-keys/"+string(k1.Key.ID)+"/policy",
		`{"policyId":"`+pol2ID+`","expectedBindingRevision":0}`)
	if loseRec.Code != http.StatusConflict {
		t.Fatalf("Admin A concurrent bind = %d %s, want 409", loseRec.Code, loseRec.Body.String())
	}
	var loseErr governanceErrorResponse
	if err := json.Unmarshal(loseRec.Body.Bytes(), &loseErr); err != nil || loseErr.Code != "governance_revision_conflict" {
		t.Fatalf("Admin A concurrent error = %+v (%v), want governance_revision_conflict", loseErr, err)
	}

	// Effective policy confirms Policy 1 at revision 1 was preserved.
	effRec := doAdminJSONReq(t, app, http.MethodGet,
		currentInstallManagementAPIV2Prefix+"cpamp/api-keys/"+string(k1.Key.ID)+"/effective-policy", "")
	if effRec.Code != http.StatusOK {
		t.Fatalf("GET effective-policy = %d %s", effRec.Code, effRec.Body.String())
	}
	var eff governancesvc.EffectivePolicyView
	if err := json.Unmarshal(effRec.Body.Bytes(), &eff); err != nil {
		t.Fatalf("decode effective-policy: %v", err)
	}
	if eff.Binding == nil || eff.Binding.PolicyID != pol1Resp.Policy.ID || eff.Binding.Revision != 1 {
		t.Fatalf("effective-policy after concurrent bind = %+v, want policyId=%s revision=1", eff.Binding, pol1ID)
	}
}

func TestR139804GovernanceSummaryStatesAndChunking(t *testing.T) {
	t.Setenv("CPAMP_INGRESS_CONTROL_URL", "")
	t.Setenv("CPAMP_POLICY_SNAPSHOT_ENABLED", "true")

	t.Run("confirmed_unbound_and_bound_with_pools", func(t *testing.T) {
		h := newFreshManagedGovernanceSummaryHarness(t)
		reqID, _ := identity.NewAPIKeyID()
		unboundRes, _, err := h.app.keys.CreateNamed(t.Context(), string(reqID), "Confirmed Unbound Key")
		if err != nil {
			t.Fatalf("CreateNamed unbound: %v", err)
		}
		unboundID := string(unboundRes.Key.ID)

		listRec := h.callList(t)
		if listRec.Code != http.StatusOK {
			t.Fatalf("GET api-keys = %d %s", listRec.Code, listRec.Body.String())
		}
		rows, raw, _ := decodeGovernanceSummaryRows(t, listRec.Body.Bytes())
		assertGovernanceSummaryRow(t, "bound with pool", rows, raw, h.boundID, h.policyID, "Fresh Managed Policy", 1)
		assertGovernanceSummaryRow(t, "confirmed unbound", rows, raw, unboundID, "", "", 0)
		if strings.Contains(raw, `"governanceSummaryState"`) {
			t.Fatalf("healthy managed list must omit governanceSummaryState: %s", raw)
		}
	})

	t.Run("schema_unavailable_minimal_db", func(t *testing.T) {
		for _, dropSQL := range []struct {
			name string
			sql  string
		}{
			{
				name: "missing_pool_membership_table",
				sql:  `drop table gateway_shared_quota_pool_memberships`,
			},
			{
				name: "missing_all_governance_tables",
				sql: `drop table gateway_shared_quota_pool_memberships;
					drop table gateway_api_key_policy_bindings;
					drop table gateway_quota_policies;`,
			},
		} {
			t.Run(dropSQL.name, func(t *testing.T) {
				h := newFreshManagedGovernanceSummaryHarness(t)
				if _, err := h.app.usageDB.ExecContext(t.Context(), dropSQL.sql); err != nil {
					t.Fatalf("drop governance tables (%s): %v", dropSQL.name, err)
				}
				listRec := h.callList(t)
				if listRec.Code != http.StatusOK {
					t.Fatalf("GET api-keys with missing schema = %d %s", listRec.Code, listRec.Body.String())
				}
				rows, raw, _ := decodeGovernanceSummaryRows(t, listRec.Body.Bytes())
				row, ok := rows[h.boundID]
				if !ok || row.PolicyID != "" || row.PolicyName != "" || row.PoolCount != 0 ||
					row.GovernanceSummaryState != freshkeys.GovernanceSummaryStateSchemaUnavailable {
					t.Fatalf("schema_unavailable list row = %+v (ok=%v raw=%s)", row, ok, raw)
				}

				detailRec := doAdminJSONReq(t, h.app, http.MethodGet, currentInstallManagementAPIV2Prefix+"api-keys/"+h.boundID, "")
				if detailRec.Code != http.StatusOK {
					t.Fatalf("GET api-key detail with missing schema = %d %s", detailRec.Code, detailRec.Body.String())
				}
				var detail governanceSummaryRow
				if err := json.Unmarshal(detailRec.Body.Bytes(), &detail); err != nil {
					t.Fatalf("decode detail: %v", err)
				}
				if detail.PolicyID != "" || detail.PolicyName != "" || detail.PoolCount != 0 ||
					detail.GovernanceSummaryState != freshkeys.GovernanceSummaryStateSchemaUnavailable {
					t.Fatalf("schema_unavailable detail = %+v", detail)
				}
			})
		}

		// External mode must still strip governanceSummaryState when governance schema is missing.
		extCPA := newStatefulExternalCPA(t, externalAuthorityManagement)
		extApp := newExternalApp(t, extCPA.server.URL, externalAuthorityManagement)
		created := extApp.keyApplyKeys(t, strings.Repeat("5", 32))
		if _, err := extApp.usageDB.ExecContext(t.Context(), `drop table gateway_shared_quota_pool_memberships`); err != nil {
			t.Fatalf("drop external governance table: %v", err)
		}
		extList := doAdminJSONReq(t, extApp, http.MethodGet, currentInstallManagementAPIV2Prefix+"api-keys", "")
		if extList.Code != http.StatusOK {
			t.Fatalf("external list with missing schema = %d %s", extList.Code, extList.Body.String())
		}
		assertRawKeyOmitsGovernanceSummary(t, "external missing schema list", extList.Body.String())
		extDetail := doAdminJSONReq(t, extApp, http.MethodGet, currentInstallManagementAPIV2Prefix+"api-keys/"+string(created.Key.ID), "")
		if extDetail.Code != http.StatusOK {
			t.Fatalf("external detail with missing schema = %d %s", extDetail.Code, extDetail.Body.String())
		}
		assertRawKeyOmitsGovernanceSummary(t, "external missing schema detail", extDetail.Body.String())
	})

	t.Run("database_query_failure_unavailable", func(t *testing.T) {
		h := newFreshManagedGovernanceSummaryHarness(t)
		if _, err := h.app.usageDB.ExecContext(t.Context(), `alter table gateway_quota_policies rename column name to broken_name`); err != nil {
			t.Fatalf("break governance query column: %v", err)
		}
		listRec := h.callList(t)
		if listRec.Code != http.StatusOK {
			t.Fatalf("GET api-keys on governance query failure = %d %s", listRec.Code, listRec.Body.String())
		}
		rows, raw, _ := decodeGovernanceSummaryRows(t, listRec.Body.Bytes())
		row, ok := rows[h.boundID]
		if !ok || row.PolicyID != "" || row.PolicyName != "" || row.PoolCount != 0 ||
			row.GovernanceSummaryState != freshkeys.GovernanceSummaryStateUnavailable {
			t.Fatalf("unavailable list row = %+v (ok=%v raw=%s)", row, ok, raw)
		}

		detailRec := doAdminJSONReq(t, h.app, http.MethodGet, currentInstallManagementAPIV2Prefix+"api-keys/"+h.boundID, "")
		if detailRec.Code != http.StatusOK {
			t.Fatalf("GET api-key detail on governance query failure = %d %s", detailRec.Code, detailRec.Body.String())
		}
		var detail governanceSummaryRow
		if err := json.Unmarshal(detailRec.Body.Bytes(), &detail); err != nil {
			t.Fatalf("decode detail: %v", err)
		}
		if detail.PolicyID != "" || detail.PolicyName != "" || detail.PoolCount != 0 ||
			detail.GovernanceSummaryState != freshkeys.GovernanceSummaryStateUnavailable {
			t.Fatalf("unavailable detail = %+v", detail)
		}

		// External mode must also strip governanceSummaryState on DB query failure.
		extCPA := newStatefulExternalCPA(t, externalAuthorityManagement)
		extApp := newExternalApp(t, extCPA.server.URL, externalAuthorityManagement)
		created := extApp.keyApplyKeys(t, strings.Repeat("6", 32))
		if _, err := extApp.usageDB.ExecContext(t.Context(), `alter table gateway_quota_policies rename column name to broken_name`); err != nil {
			t.Fatalf("break external governance query column: %v", err)
		}
		extList := doAdminJSONReq(t, extApp, http.MethodGet, currentInstallManagementAPIV2Prefix+"api-keys", "")
		if extList.Code != http.StatusOK {
			t.Fatalf("external list on query failure = %d %s", extList.Code, extList.Body.String())
		}
		assertRawKeyOmitsGovernanceSummary(t, "external query failure list", extList.Body.String())
		extDetail := doAdminJSONReq(t, extApp, http.MethodGet, currentInstallManagementAPIV2Prefix+"api-keys/"+string(created.Key.ID), "")
		if extDetail.Code != http.StatusOK {
			t.Fatalf("external detail on query failure = %d %s", extDetail.Code, extDetail.Body.String())
		}
		assertRawKeyOmitsGovernanceSummary(t, "external query failure detail", extDetail.Body.String())
	})

	t.Run("large_batch_1200_keys_across_chunks", func(t *testing.T) {
		harness := newManagedInstallHarness(t)
		app := harness.app
		ctx := t.Context()
		nowMS := time.Now().UnixMilli()

		polA, err := app.governanceService().CreatePolicy(ctx, governancesvc.CreatePolicyRequest{
			Name:    "Chunk Policy A",
			Traffic: &governancesvc.TrafficInput{RPM: 60},
		})
		if err != nil {
			t.Fatalf("CreatePolicy A: %v", err)
		}
		polB, err := app.governanceService().CreatePolicy(ctx, governancesvc.CreatePolicyRequest{
			Name:    "Chunk Policy B",
			Traffic: &governancesvc.TrafficInput{RPM: 120},
		})
		if err != nil {
			t.Fatalf("CreatePolicy B: %v", err)
		}
		var poolIDs [3]string
		for pIdx := range poolIDs {
			poolRec := doAdminJSONReq(t, app, http.MethodPost, currentInstallManagementAPIV2Prefix+"cpamp/governance/pools",
				fmt.Sprintf(`{"name":"Chunk Pool %d","rules":[{"metric":"request","enforcement":"soft","action":"reject","durability":"none","limitValue":100,"window":{"kind":"lifetime"}}]}`, pIdx+1))
			if poolRec.Code != http.StatusCreated {
				t.Fatalf("POST pool %d = %d %s", pIdx, poolRec.Code, poolRec.Body.String())
			}
			var poolResp governancePoolMutationResponse
			if err := json.Unmarshal(poolRec.Body.Bytes(), &poolResp); err != nil {
				t.Fatalf("decode pool %d: %v", pIdx, err)
			}
			poolIDs[pIdx] = string(poolResp.Pool.ID)
		}

		const totalKeys = 1200
		type expectedSummary struct {
			policyID   string
			policyName string
			poolCount  int
		}
		expected := make(map[string]expectedSummary, totalKeys)
		allIDs := make([]identity.APIKeyID, 0, totalKeys*2)

		tx, err := app.usageDB.BeginTx(ctx, nil)
		if err != nil {
			t.Fatalf("BeginTx: %v", err)
		}
		defer func() { _ = tx.Rollback() }()

		for i := range totalKeys {
			id, err := identity.NewAPIKeyID()
			if err != nil {
				t.Fatalf("NewAPIKeyID: %v", err)
			}
			reqID, err := identity.NewAPIKeyID()
			if err != nil {
				t.Fatalf("NewAPIKeyID req: %v", err)
			}
			secret := fmt.Sprintf("%s%064x", model.WorkspaceClientKeyPrefix, i+1)
			ciphertext, err := app.protector.ProtectString(secret)
			if err != nil {
				t.Fatalf("ProtectString %d: %v", i, err)
			}
			sum := sha256.Sum256([]byte(secret))
			hashHex := hex.EncodeToString(sum[:])
			preview := model.MaskedClientKey(secret)

			if _, err := tx.ExecContext(ctx,
				`insert into gateway_api_key_identities(id, revision, lifecycle, created_at_ms, updated_at_ms) values (?, 1, 'active', ?, ?)`,
				string(id), nowMS, nowMS); err != nil {
				t.Fatalf("insert identity %d: %v", i, err)
			}
			if _, err := tx.ExecContext(ctx,
				`insert into fresh_client_api_keys(request_id, api_key_id, secret_ciphertext, secret_hash, masked_preview, name, name_revision, origin) values (?, ?, ?, ?, ?, ?, 1, 'workspace')`,
				string(reqID), string(id), ciphertext, hashHex, preview, fmt.Sprintf("Batch Key %04d", i)); err != nil {
				t.Fatalf("insert fresh key %d: %v", i, err)
			}

			var exp expectedSummary
			switch {
			case i%3 == 0:
				exp.policyID = string(polA.ID)
				exp.policyName = "Chunk Policy A"
				if _, err := tx.ExecContext(ctx,
					`insert into gateway_api_key_policy_bindings(api_key_id, policy_id, revision, enabled, created_at_ms, updated_at_ms) values (?, ?, 1, 1, ?, ?)`,
					string(id), exp.policyID, nowMS, nowMS); err != nil {
					t.Fatalf("insert binding A %d: %v", i, err)
				}
			case i%5 == 0 || i == 399 || i == 400 || i == 799 || i == 800 || i == 1199:
				exp.policyID = string(polB.ID)
				exp.policyName = "Chunk Policy B"
				if _, err := tx.ExecContext(ctx,
					`insert into gateway_api_key_policy_bindings(api_key_id, policy_id, revision, enabled, created_at_ms, updated_at_ms) values (?, ?, 1, 1, ?, ?)`,
					string(id), exp.policyID, nowMS, nowMS); err != nil {
					t.Fatalf("insert binding B %d: %v", i, err)
				}
			}

			switch {
			case i%7 == 0:
				exp.poolCount = 3
			case i%4 == 0 || i == 399 || i == 400 || i == 800 || i == 1199:
				exp.poolCount = 2
			case i%2 == 1:
				exp.poolCount = 1
			}
			for p := range exp.poolCount {
				if _, err := tx.ExecContext(ctx,
					`insert into gateway_shared_quota_pool_memberships(pool_id, api_key_id, created_at_ms) values (?, ?, ?)`,
					poolIDs[p], string(id), nowMS); err != nil {
					t.Fatalf("insert pool membership %d/%d: %v", i, p, err)
				}
			}
			expected[string(id)] = exp
			allIDs = append(allIDs, id)
			if i%250 == 0 {
				// Include duplicates and empty IDs to verify deduplication before chunking.
				allIDs = append(allIDs, id, "")
			}
		}
		if err := tx.Commit(); err != nil {
			t.Fatalf("Commit 1200 keys: %v", err)
		}

		// Direct repository batch lookup across multiple 400-key chunks (> 999 SQLite variable limit).
		repoSummaries, err := app.keyRepo.KeyGovernanceSummaries(ctx, allIDs)
		if err != nil {
			t.Fatalf("KeyGovernanceSummaries(1200): %v", err)
		}
		for id, exp := range expected {
			got := repoSummaries[identity.APIKeyID(id)]
			if got.PolicyID != exp.policyID || got.PolicyName != exp.policyName || got.PoolCount != exp.poolCount {
				t.Fatalf("repo summary[%s] = %+v, want %+v", id, got, exp)
			}
		}

		// End-to-end HTTP GET /api/v2/api-keys across all 1,200+ keys.
		listRec := doAdminJSONReq(t, app, http.MethodGet, currentInstallManagementAPIV2Prefix+"api-keys", "")
		if listRec.Code != http.StatusOK {
			t.Fatalf("GET api-keys (1200) = %d %s", listRec.Code, listRec.Body.String())
		}
		rows, raw, _ := decodeGovernanceSummaryRows(t, listRec.Body.Bytes())
		if strings.Contains(raw, `"governanceSummaryState"`) {
			t.Fatalf("1200-key batch list must omit governanceSummaryState: %s", raw)
		}
		for id, exp := range expected {
			assertGovernanceSummaryRow(t, "chunked 1200 list", rows, "", id, exp.policyID, exp.policyName, exp.poolCount)
		}
	})
}
