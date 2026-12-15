package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/bootstrap"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/identity"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/resourcepolicy"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/httpapi"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/freshstore"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/freshkeys"
	governancesvc "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/governance"
)

func TestFreshGovernanceStage3EndpointsSnapshotEffectivePolicyAndRestoreEpoch(t *testing.T) {
	app := newInstallationTestApplication(t)
	markFreshProductComplete(t, app)
	t.Setenv("CPAMP_POLICY_SNAPSHOT_ENABLED", "true")

	reqID, _ := identity.NewAPIKeyID()
	createdKey, _, err := app.keys.CreateNamed(context.Background(), string(reqID), "Stage3 HTTP Key")
	if err != nil {
		t.Fatalf("CreateNamed: %v", err)
	}
	keyID := string(createdKey.Key.ID)

	policiesURL := currentInstallManagementAPIV2Prefix + "cpamp/governance/policies"
	restoreEpochURL := currentInstallManagementAPIV2Prefix + "cpamp/governance/restore-epoch"

	// Reject illegal FC-01 hard token rule with 400.
	badTokenRec := doAdminJSONReq(t, app, http.MethodPost, policiesURL, `{
		"name": "Bad Token Hard",
		"rules": [
			{"metric":"token","enforcement":"hard","action":"reject","durability":"runtime_local","limitValue":1000,"window":{"kind":"rolling","durationMs":3600000}}
		]
	}`)
	if badTokenRec.Code != http.StatusBadRequest {
		t.Fatalf("hard token policy status = %d, want 400 body=%s", badTokenRec.Code, badTokenRec.Body.String())
	}

	// Create Stage 3 policy with observed + hard(runtime_local) + hard(crash_durable) + modelAccess.
	createPolRec := doAdminJSONReq(t, app, http.MethodPost, policiesURL, `{
		"name": "Stage3 Full Plan",
		"rules": [
			{"metric":"token","limitValue":100000,"window":{"kind":"fixed","durationMs":86400000,"anchorAtMs":1700000000000}},
			{"metric":"request","enforcement":"hard","action":"reject","durability":"runtime_local","limitValue":50,"window":{"kind":"rolling","durationMs":18000000}},
			{"metric":"request","enforcement":"hard","action":"reject","durability":"crash_durable","limitValue":200,"window":{"kind":"fixed","calendarMonths":1,"anchorAtMs":1700000000000,"timezone":"UTC"}}
		],
		"modelAccess": {
			"mode": "allowlist",
			"models": ["gpt-6-astra", "claude-4-sonnet"],
			"denyReservedPrefixes": true
		}
	}`)
	if createPolRec.Code != http.StatusCreated {
		t.Fatalf("create stage3 policy status = %d body=%s", createPolRec.Code, createPolRec.Body.String())
	}
	var createPolResp struct {
		Policy governancesvc.PolicyView `json:"policy"`
	}
	if err := json.Unmarshal(createPolRec.Body.Bytes(), &createPolResp); err != nil {
		t.Fatalf("decode policy response: %v", err)
	}
	pol := createPolResp.Policy
	if pol.ModelAccess == nil || pol.ModelAccess.RuleID == "" {
		t.Fatalf("expected auto-assigned modelAccess.ruleId, got %+v", pol.ModelAccess)
	}

	// Bind policy to key.
	bindRec := doAdminJSONReq(t, app, http.MethodPut, currentInstallManagementAPIV2Prefix+"cpamp/api-keys/"+keyID+"/policy", `{"policyId":"`+string(pol.ID)+`"}`)
	if bindRec.Code != http.StatusOK {
		t.Fatalf("bind policy status = %d body=%s", bindRec.Code, bindRec.Body.String())
	}

	// Unauthenticated restore-epoch rejected with 401.
	unauthReq := httptest.NewRequest(http.MethodPost, restoreEpochURL, nil)
	unauthRec := httptest.NewRecorder()
	app.ServeHTTP(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth restore-epoch status = %d, want 401", unauthRec.Code)
	}

	// Wrong method rejected with 405 and Allow: POST.
	getRestoreRec := doAdminJSONReq(t, app, http.MethodGet, restoreEpochURL, "")
	if getRestoreRec.Code != http.StatusMethodNotAllowed || getRestoreRec.Header().Get("Allow") != http.MethodPost {
		t.Fatalf("GET restore-epoch status=%d allow=%q, want 405 POST", getRestoreRec.Code, getRestoreRec.Header().Get("Allow"))
	}

	readCurrentEpochAndRev := func() (uint64, int64) {
		t.Helper()
		rec := doAdminJSONReq(t, app, http.MethodGet, currentInstallManagementAPIV2Prefix+"cpamp/api-keys/"+keyID+"/effective-policy", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("effective-policy status=%d body=%s", rec.Code, rec.Body.String())
		}
		var view governancesvc.EffectivePolicyView
		if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
			t.Fatalf("decode effective-policy: %v", err)
		}
		return view.RestoreEpoch, view.GovernanceRevision
	}

	beforeEpoch, beforeRev := readCurrentEpochAndRev()
	if beforeEpoch != 1 {
		t.Fatalf("initial restoreEpoch = %d, want 1", beforeEpoch)
	}

	// Strict restore-epoch request validation: every malformed/wrong-type/oversized request
	// MUST fail closed WITHOUT mutating restoreEpoch or governanceRevision.
	for _, tc := range []struct {
		name        string
		body        string
		contentType string
		wantStatus  int
	}{
		{"json null", `null`, "application/json", http.StatusBadRequest},
		{"json array", `[]`, "application/json", http.StatusBadRequest},
		{"json number", `123`, "application/json", http.StatusBadRequest},
		{"json string", `"bump"`, "application/json", http.StatusBadRequest},
		{"unknown field", `{"unexpected":1}`, "application/json", http.StatusBadRequest},
		{"trailing object", `{}{}`, "application/json", http.StatusBadRequest},
		{"trailing token", `{} extra`, "application/json", http.StatusBadRequest},
		{"duplicate minRestoreEpoch", `{"minRestoreEpoch":5,"minRestoreEpoch":6}`, "application/json", http.StatusBadRequest},
		{"null minRestoreEpoch", `{"minRestoreEpoch":null}`, "application/json", http.StatusBadRequest},
		{"zero minRestoreEpoch", `{"minRestoreEpoch":0}`, "application/json", http.StatusBadRequest},
		{"one minRestoreEpoch", `{"minRestoreEpoch":1}`, "application/json", http.StatusBadRequest},
		{"negative minRestoreEpoch", `{"minRestoreEpoch":-5}`, "application/json", http.StatusBadRequest},
		{"string minRestoreEpoch", `{"minRestoreEpoch":"5"}`, "application/json", http.StatusBadRequest},
		{"overflow minRestoreEpoch", `{"minRestoreEpoch":9223372036854775808}`, "application/json", http.StatusBadRequest},
		{"case-mismatched key", `{"minrestoreepoch":5}`, "application/json", http.StatusBadRequest},
		{"missing content type", `{}`, "", http.StatusUnsupportedMediaType},
		{"text plain content type", `{}`, "text/plain", http.StatusUnsupportedMediaType},
		{"json-patch content type", `{}`, "application/json-patch+json", http.StatusUnsupportedMediaType},
		{"oversized body", `{"minRestoreEpoch":5}` + strings.Repeat(" ", governanceRestoreEpochBodyLimitBytes+64), "application/json", http.StatusRequestEntityTooLarge},
	} {
		t.Run("restore_epoch_reject/"+tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, restoreEpochURL, bytes.NewBufferString(tc.body))
			req.Header.Set("Authorization", "Bearer "+strategyTestAdmin)
			if tc.contentType != "" {
				req.Header.Set("Content-Type", tc.contentType)
			}
			rec := httptest.NewRecorder()
			app.ServeHTTP(rec, req)
			if rec.Code != tc.wantStatus {
				t.Fatalf("%s: status=%d body=%s, want %d", tc.name, rec.Code, rec.Body.String(), tc.wantStatus)
			}
			afterEpoch, afterRev := readCurrentEpochAndRev()
			if afterEpoch != beforeEpoch || afterRev != beforeRev {
				t.Fatalf("%s mutated state: got (epoch=%d, rev=%d), want unchanged (%d, %d)", tc.name, afterEpoch, afterRev, beforeEpoch, beforeRev)
			}
		})
	}

	// Authenticated POST /api/v2/cpamp/governance/restore-epoch with minRestoreEpoch=5 jumps 1 -> 5.
	jumpReq := httptest.NewRequest(http.MethodPost, restoreEpochURL, bytes.NewBufferString(`{"minRestoreEpoch":5}`))
	jumpReq.Header.Set("Authorization", "Bearer "+strategyTestAdmin)
	jumpReq.Header.Set("Content-Type", "application/json; charset=utf-8")
	jumpRec := httptest.NewRecorder()
	app.ServeHTTP(jumpRec, jumpReq)
	if jumpRec.Code != http.StatusOK {
		t.Fatalf("POST restore-epoch minRestoreEpoch=5 status=%d body=%s", jumpRec.Code, jumpRec.Body.String())
	}
	var jumpResp governancesvc.RestoreEpochView
	if err := json.Unmarshal(jumpRec.Body.Bytes(), &jumpResp); err != nil {
		t.Fatalf("decode jumpResp: %v", err)
	}
	if jumpResp.RestoreEpoch != 5 || jumpResp.GovernanceRevision != beforeRev+1 || jumpResp.EnforcementStatus != governancesvc.EnforcementStatusPending {
		t.Fatalf("unexpected jumpResp = %+v (beforeRev=%d)", jumpResp, beforeRev)
	}

	// Subsequent empty-body POST bumps 5 -> 6 monotonically.
	bumpRec := doAdminJSONReq(t, app, http.MethodPost, restoreEpochURL, "")
	if bumpRec.Code != http.StatusOK {
		t.Fatalf("POST restore-epoch status=%d body=%s", bumpRec.Code, bumpRec.Body.String())
	}
	var bumpResp governancesvc.RestoreEpochView
	if err := json.Unmarshal(bumpRec.Body.Bytes(), &bumpResp); err != nil {
		t.Fatalf("decode bumpResp: %v", err)
	}
	if bumpResp.RestoreEpoch != 6 || bumpResp.GovernanceRevision != jumpResp.GovernanceRevision+1 || bumpResp.EnforcementStatus != governancesvc.EnforcementStatusPending {
		t.Fatalf("unexpected bumpResp = %+v", bumpResp)
	}

	// Verify effective-policy reflects restoreEpoch=6, per-rule durability distinction, and modelAccess scope.
	effRec := doAdminJSONReq(t, app, http.MethodGet, currentInstallManagementAPIV2Prefix+"cpamp/api-keys/"+keyID+"/effective-policy", "")
	if effRec.Code != http.StatusOK {
		t.Fatalf("effective-policy status=%d body=%s", effRec.Code, effRec.Body.String())
	}
	var eff governancesvc.EffectivePolicyView
	if err := json.Unmarshal(effRec.Body.Bytes(), &eff); err != nil {
		t.Fatalf("decode effective-policy: %v", err)
	}
	if eff.RestoreEpoch != 6 || eff.GovernanceRevision != bumpResp.GovernanceRevision {
		t.Fatalf("eff restoreEpoch/rev = (%d, %d), want (6, %d)", eff.RestoreEpoch, eff.GovernanceRevision, bumpResp.GovernanceRevision)
	}
	if eff.ModelAccess == nil || eff.ModelAccess.Scope != governancesvc.ModelAccessScopeEntryRequestedModel || !eff.ModelAccess.DenyReservedPrefixes || !slices.Equal(eff.ModelAccess.Models, []string{"gpt-6-astra", "claude-4-sonnet"}) {
		t.Fatalf("eff.ModelAccess = %+v", eff.ModelAccess)
	}
	if len(eff.QuotaRules) != 3 {
		t.Fatalf("eff.QuotaRules = %d, want 3", len(eff.QuotaRules))
	}
	if eff.QuotaRules[0].Enforcement != resourcepolicy.EnforcementObserved || eff.QuotaRules[0].Durability != resourcepolicy.DurabilityNone ||
		eff.QuotaRules[1].Enforcement != resourcepolicy.EnforcementHard || eff.QuotaRules[1].Durability != resourcepolicy.DurabilityRuntimeLocal ||
		eff.QuotaRules[2].Enforcement != resourcepolicy.EnforcementHard || eff.QuotaRules[2].Durability != resourcepolicy.DurabilityCrashDurable {
		t.Fatalf("eff.QuotaRules durabilities not distinguished: %+v", eff.QuotaRules)
	}

	// Verify /internal/governance/policy-snapshot exports schemaVersion=2, restoreEpoch=6, requestQuota (2 hard rules), and modelAccess.
	snapRec := httptest.NewRecorder()
	app.ServeHTTP(snapRec, newLoopbackSnapshotReq(http.MethodGet, freshkeys.PolicySnapshotPath))
	if snapRec.Code != http.StatusOK {
		t.Fatalf("policy-snapshot status=%d body=%s", snapRec.Code, snapRec.Body.String())
	}
	var snap freshkeys.PolicySnapshot
	dec := json.NewDecoder(bytes.NewReader(snapRec.Body.Bytes()))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&snap); err != nil {
		t.Fatalf("strict decode PolicySnapshot: %v", err)
	}
	if freshkeys.PolicySnapshotSchemaVersion != 3 {
		t.Fatalf("PolicySnapshotSchemaVersion = %d, want 3", freshkeys.PolicySnapshotSchemaVersion)
	}
	if snap.SchemaVersion != freshkeys.PolicySnapshotSchemaVersion || snap.RestoreEpoch != 6 || snap.Revision != bumpResp.GovernanceRevision {
		t.Fatalf("snapshot header = (schemaVersion=%d, restoreEpoch=%d, rev=%d), want (%d, 6, %d)", snap.SchemaVersion, snap.RestoreEpoch, snap.Revision, freshkeys.PolicySnapshotSchemaVersion, bumpResp.GovernanceRevision)
	}
	if len(snap.Keys) != 1 || snap.Keys[0].RequestQuota == nil || len(snap.Keys[0].RequestQuota.Rules) != 2 || snap.Keys[0].ModelAccess == nil {
		t.Fatalf("snapshot key missing stage3 requestQuota/modelAccess: %+v", snap.Keys)
	}
}

func TestFreshGovernanceBindingRejectsExplicitNullCASFieldsAndDuplicateKeys(t *testing.T) {
	app := newInstallationTestApplication(t)
	markFreshProductComplete(t, app)
	t.Setenv("CPAMP_POLICY_SNAPSHOT_ENABLED", "true")

	reqID, _ := identity.NewAPIKeyID()
	createdKey, _, err := app.keys.CreateNamed(context.Background(), string(reqID), "Null CAS Key")
	if err != nil {
		t.Fatalf("CreateNamed: %v", err)
	}
	keyID := string(createdKey.Key.ID)
	policiesURL := currentInstallManagementAPIV2Prefix + "cpamp/governance/policies"
	bindingURL := currentInstallManagementAPIV2Prefix + "cpamp/api-keys/" + keyID + "/policy"

	createPol := func(name string) governancesvc.PolicyView {
		t.Helper()
		rec := doAdminJSONReq(t, app, http.MethodPost, policiesURL, `{"name":"`+name+`","traffic":{"rpm":60}}`)
		if rec.Code != http.StatusCreated {
			t.Fatalf("create policy %s = %d %s", name, rec.Code, rec.Body.String())
		}
		var resp governancePolicyMutationResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode policy: %v", err)
		}
		return resp.Policy
	}
	polA := createPol("Pol A")
	polB := createPol("Pol B")

	// Initial bind to polA (rev 1).
	initRec := doAdminJSONReq(t, app, http.MethodPut, bindingURL, `{"policyId":"`+string(polA.ID)+`"}`)
	if initRec.Code != http.StatusOK {
		t.Fatalf("initial bind = %d %s", initRec.Code, initRec.Body.String())
	}

	// Explicit null on optional CAS fields, duplicate keys, non-object bodies, or wrong Content-Type
	// MUST return 400/415 and NEVER silently downgrade to LWW or mutate the binding.
	for _, tc := range []struct {
		name        string
		body        string
		contentType string
		wantStatus  int
	}{
		{"explicit null expectedBindingRevision", `{"policyId":"` + string(polB.ID) + `","expectedBindingRevision":null}`, "application/json", http.StatusBadRequest},
		{"explicit null expectedPolicyId", `{"policyId":"` + string(polB.ID) + `","expectedPolicyId":null}`, "application/json", http.StatusBadRequest},
		{"explicit null enabled", `{"policyId":"` + string(polB.ID) + `","enabled":null}`, "application/json", http.StatusBadRequest},
		{"explicit null policyId", `{"policyId":null}`, "application/json", http.StatusBadRequest},
		{"duplicate expectedBindingRevision", `{"policyId":"` + string(polB.ID) + `","expectedBindingRevision":1,"expectedBindingRevision":2}`, "application/json", http.StatusBadRequest},
		{"duplicate expectedPolicyId", `{"policyId":"` + string(polB.ID) + `","expectedPolicyId":"` + string(polA.ID) + `","expectedPolicyId":"` + string(polB.ID) + `"}`, "application/json", http.StatusBadRequest},
		{"duplicate policyId", `{"policyId":"` + string(polA.ID) + `","policyId":"` + string(polB.ID) + `"}`, "application/json", http.StatusBadRequest},
		{"case-mismatched CAS key", `{"policyId":"` + string(polB.ID) + `","ExpectedBindingRevision":1}`, "application/json", http.StatusBadRequest},
		{"top-level null", `null`, "application/json", http.StatusBadRequest},
		{"json-patch content type", `{"policyId":"` + string(polB.ID) + `"}`, "application/json-patch+json", http.StatusUnsupportedMediaType},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPut, bindingURL, bytes.NewBufferString(tc.body))
			req.Header.Set("Authorization", "Bearer "+strategyTestAdmin)
			req.Header.Set("Content-Type", tc.contentType)
			rec := httptest.NewRecorder()
			app.ServeHTTP(rec, req)
			if rec.Code != tc.wantStatus {
				t.Fatalf("%s: status=%d body=%s, want %d", tc.name, rec.Code, rec.Body.String(), tc.wantStatus)
			}
			// Verify binding was NOT mutated to polB!
			effRec := doAdminJSONReq(t, app, http.MethodGet, currentInstallManagementAPIV2Prefix+"cpamp/api-keys/"+keyID+"/effective-policy", "")
			if effRec.Code != http.StatusOK {
				t.Fatalf("effective-policy status=%d", effRec.Code)
			}
			var eff governancesvc.EffectivePolicyView
			if err := json.Unmarshal(effRec.Body.Bytes(), &eff); err != nil {
				t.Fatalf("decode effective-policy: %v", err)
			}
			if eff.Policy == nil || eff.Policy.ID != polA.ID || eff.Binding == nil || eff.Binding.Revision != 1 {
				t.Fatalf("%s mutated binding: policy=%+v binding=%+v, want polA rev 1", tc.name, eff.Policy, eff.Binding)
			}
		})
	}

	// Omitting optional CAS fields continues to perform unconditional LWW rebind to polB.
	lwwRec := doAdminJSONReq(t, app, http.MethodPut, bindingURL, `{"policyId":"`+string(polB.ID)+`"}`)
	if lwwRec.Code != http.StatusOK {
		t.Fatalf("omitted CAS LWW rebind status=%d body=%s, want 200", lwwRec.Code, lwwRec.Body.String())
	}
}

func TestGovernanceRestoreEpochGatesDisabledExternalAndFreshIncomplete(t *testing.T) {
	cpampURL := currentInstallManagementAPIV2Prefix + "cpamp/governance/restore-epoch"
	canonicalURL := currentInstallManagementAPIV2Prefix + "governance/restore-epoch"

	// 1) Disabled by CPAMP_POLICY_SNAPSHOT_ENABLED=false -> 501 governance_enforcement_disabled.
	t.Run("disabled_by_env", func(t *testing.T) {
		app := newInstallationTestApplication(t)
		markFreshProductComplete(t, app)
		t.Setenv("CPAMP_POLICY_SNAPSHOT_ENABLED", "false")

		rec := doAdminJSONReq(t, app, http.MethodPost, cpampURL, "")
		if rec.Code != http.StatusNotImplemented || !strings.Contains(rec.Body.String(), governanceEnforcementDisabledCode) {
			t.Fatalf("disabled restore-epoch status=%d body=%s, want 501 %s", rec.Code, rec.Body.String(), governanceEnforcementDisabledCode)
		}
	})
	// 2) Fresh incomplete (unselected / staged incomplete) -> 428 Precondition Required.
	t.Run("fresh_incomplete_428", func(t *testing.T) {
		app := newInstallationTestApplication(t)
		t.Setenv("CPAMP_POLICY_SNAPSHOT_ENABLED", "true")
		installManagedCheckpoint(t, app, "staged")
		for _, ep := range []string{cpampURL, canonicalURL} {
			rec := doAdminJSONReq(t, app, http.MethodPost, ep, "")
			if rec.Code != http.StatusPreconditionRequired {
				t.Fatalf("incomplete Fresh POST %s status=%d body=%s, want 428", ep, rec.Code, rec.Body.String())
			}
		}
	})

	// 3) Fresh complete but non-manager-owned strategy (legacy adopt) -> 409 Conflict.
	t.Run("fresh_non_manager_owned_409", func(t *testing.T) {
		app := newInstallationTestApplication(t)
		t.Setenv("CPAMP_POLICY_SNAPSHOT_ENABLED", "true")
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
		resp := doAdminJSONReq(t, app, http.MethodPost, cpampURL, "")
		if resp.Code != http.StatusConflict {
			t.Fatalf("non-manager-owned POST restore-epoch status=%d body=%s, want 409", resp.Code, resp.Body.String())
		}
	})

	// 4) Fresh ConnectExternal -> 501 governance_unsupported_in_external_mode.
	t.Run("fresh_external_501", func(t *testing.T) {
		app := newInstallationTestApplication(t)
		t.Setenv("CPAMP_POLICY_SNAPSHOT_ENABLED", "true")
		rec, err := app.store.Load(t.Context())
		if err != nil {
			t.Fatalf("store.Load: %v", err)
		}
		if _, err := app.store.Update(t.Context(), rec.Operation.Identity, rec.Operation.Revision, func(record *freshstore.Record) error {
			record.Operation.Strategy = bootstrap.FreshStrategyCheckpoint{
				Strategy:         bootstrap.ConnectExternal,
				TargetIdentity:   "external:sha256:" + strings.Repeat("d", 64),
				TargetGeneration: 1,
				Stage:            "validated",
			}
			record.Operation.ProductComplete = false
			record.Operation.GatewayPending = true
			return nil
		}); err != nil {
			t.Fatalf("store.Update: %v", err)
		}
		for _, ep := range []string{cpampURL, canonicalURL} {
			resp := doAdminJSONReq(t, app, http.MethodPost, ep, "")
			if resp.Code != http.StatusNotImplemented || !strings.Contains(resp.Body.String(), governanceUnsupportedExternalCode) {
				t.Fatalf("fresh external POST %s status=%d body=%s, want 501 %s", ep, resp.Code, resp.Body.String(), governanceUnsupportedExternalCode)
			}
		}
	})
	t.Run("upgrade_canonical_router_external_501_and_managed_200", func(t *testing.T) {
		t.Setenv("CPAMP_POLICY_SNAPSHOT_ENABLED", "true")
		t.Setenv("CPAMP_INGRESS_CONTROL_URL", "")
		prevDist := testUpgradeFullWebDist
		testUpgradeFullWebDist = fstest.MapFS{
			"index.html": {Data: []byte("<!doctype html><html><body>upgrade</body></html>")},
		}
		t.Cleanup(func() { testUpgradeFullWebDist = prevDist })

		// External completed upgrade routed through real upgradeCanonicalServer HTTP router -> 501.
		extStore, extCfg, extAdmin := seedCompletedExternalUpgradeStore(t, "/ext-console", "http://127.0.0.1:18317")
		extServer := httpapi.New(extCfg, extStore, nil)
		if err := attachCompletedUpgradeRouting(context.Background(), extCfg, extStore, extServer, nil); err != nil {
			t.Fatalf("attachCompletedUpgradeRouting external: %v", err)
		}
		for _, path := range []string{"/ext-console/api/v2/governance/restore-epoch", "/ext-console/api/v2/cpamp/governance/restore-epoch"} {
			req := httptest.NewRequest(http.MethodPost, path, nil)
			req.Header.Set("Authorization", "Bearer "+extAdmin)
			rec := httptest.NewRecorder()
			extServer.Handler().ServeHTTP(rec, req)
			if rec.Code != http.StatusNotImplemented || !strings.Contains(rec.Body.String(), governanceUnsupportedExternalCode) {
				t.Fatalf("upgrade external router POST %s status=%d body=%s, want 501 %s", path, rec.Code, rec.Body.String(), governanceUnsupportedExternalCode)
			}
		}

		// Managed completed upgrade routed through real upgradeCanonicalServer HTTP router.
		manStore, manCfg, manAdmin := seedCompletedManagedUpgradeStore(t, "/upg-console", "/upg-inference")
		manServer := httpapi.New(manCfg, manStore, nil)
		if err := attachCompletedUpgradeRouting(context.Background(), manCfg, manStore, manServer, nil); err != nil {
			t.Fatalf("attachCompletedUpgradeRouting managed: %v", err)
		}
		canonicalRestorePath := "/upg-console/api/v2/governance/restore-epoch"
		cpampRestorePath := "/upg-console/api/v2/cpamp/governance/restore-epoch"

		// Unauthenticated request rejected by real upgradeCanonicalServer auth gate with 401.
		unauthRec := httptest.NewRecorder()
		manServer.Handler().ServeHTTP(unauthRec, httptest.NewRequest(http.MethodPost, canonicalRestorePath, nil))
		if unauthRec.Code != http.StatusUnauthorized {
			t.Fatalf("upgrade managed unauth status=%d, want 401", unauthRec.Code)
		}

		// Malformed JSON null body rejected with 400 without mutating restore_epoch or revision.
		nullReq := httptest.NewRequest(http.MethodPost, canonicalRestorePath, bytes.NewBufferString(`null`))
		nullReq.Header.Set("Authorization", "Bearer "+manAdmin)
		nullReq.Header.Set("Content-Type", "application/json")
		nullRec := httptest.NewRecorder()
		manServer.Handler().ServeHTTP(nullRec, nullReq)
		if nullRec.Code != http.StatusBadRequest {
			t.Fatalf("upgrade managed null body status=%d body=%s, want 400", nullRec.Code, nullRec.Body.String())
		}

		// Valid multi-epoch jump through real router: 1 -> 5.
		jumpReq := httptest.NewRequest(http.MethodPost, canonicalRestorePath, bytes.NewBufferString(`{"minRestoreEpoch":5}`))
		jumpReq.Header.Set("Authorization", "Bearer "+manAdmin)
		jumpReq.Header.Set("Content-Type", "application/json")
		jumpRec := httptest.NewRecorder()
		manServer.Handler().ServeHTTP(jumpRec, jumpReq)
		if jumpRec.Code != http.StatusOK {
			t.Fatalf("upgrade managed router jump status=%d body=%s, want 200", jumpRec.Code, jumpRec.Body.String())
		}
		var jumpView governancesvc.RestoreEpochView
		if err := json.Unmarshal(jumpRec.Body.Bytes(), &jumpView); err != nil || jumpView.RestoreEpoch != 5 || jumpView.GovernanceRevision != 2 {
			t.Fatalf("upgrade managed jump view = %+v (%v), want restoreEpoch=5 revision=2", jumpView, err)
		}

		// Valid empty JSON object through cpamp alias on real router: 5 -> 6.
		nextReq := httptest.NewRequest(http.MethodPost, cpampRestorePath, bytes.NewBufferString(`{}`))
		nextReq.Header.Set("Authorization", "Bearer "+manAdmin)
		nextReq.Header.Set("Content-Type", "application/json")
		nextRec := httptest.NewRecorder()
		manServer.Handler().ServeHTTP(nextRec, nextReq)
		if nextRec.Code != http.StatusOK {
			t.Fatalf("upgrade managed router next status=%d body=%s, want 200", nextRec.Code, nextRec.Body.String())
		}
		var nextView governancesvc.RestoreEpochView
		if err := json.Unmarshal(nextRec.Body.Bytes(), &nextView); err != nil || nextView.RestoreEpoch != 6 || nextView.GovernanceRevision != 3 {
			t.Fatalf("upgrade managed next view = %+v (%v), want restoreEpoch=6 revision=3", nextView, err)
		}
	})
}
