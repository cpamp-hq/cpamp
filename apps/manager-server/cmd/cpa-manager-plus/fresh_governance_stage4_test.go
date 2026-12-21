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
	"time"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/application/quotaevaluation"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/bootstrap"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/identity"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/httpapi"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/freshstore"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/freshkeys"
	governancesvc "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/governance"
)

func TestFreshStage4GlobalPoolsSoftEffectivePolicyAndSnapshotHTTP(t *testing.T) {
	app := newInstallationTestApplication(t)
	markFreshProductComplete(t, app)
	t.Setenv("CPAMP_POLICY_SNAPSHOT_ENABLED", "true")

	// Inject healthy collector probe via app.governance & app.keys override for deterministic watermark testing.
	healthyProbe := func(context.Context) quotaevaluation.UsageFreshnessSnapshot {
		now := time.Now().UnixMilli()
		return quotaevaluation.UsageFreshnessSnapshot{
			Present:              true,
			Phase:                "running",
			StartedAt:            now,
			LastSuccessfulPollAt: now,
			MaxFreshnessLagMS:    60_000,
		}
	}
	app.governance = governancesvc.New(app.usageDB, governancesvc.WithFreshnessProbe(healthyProbe))
	app.keys = freshkeys.New(
		app.keyRepo,
		app.protector,
		freshkeys.WithSourceRuntime(app.installedRuntimeIdentity),
		freshkeys.WithFreshnessProbe(healthyProbe),
	)

	reqID1, _ := identity.NewAPIKeyID()
	k1, _, err := app.keys.CreateNamed(context.Background(), string(reqID1), "Stage4 Key 1")
	if err != nil {
		t.Fatalf("CreateNamed k1: %v", err)
	}
	reqID2, _ := identity.NewAPIKeyID()
	k2, _, err := app.keys.CreateNamed(context.Background(), string(reqID2), "Stage4 Key 2")
	if err != nil {
		t.Fatalf("CreateNamed k2: %v", err)
	}
	key1ID := string(k1.Key.ID)
	key2ID := string(k2.Key.ID)

	globalURL := currentInstallManagementAPIV2Prefix + "cpamp/governance/global"
	policiesURL := currentInstallManagementAPIV2Prefix + "cpamp/governance/policies"
	poolsURL := currentInstallManagementAPIV2Prefix + "cpamp/governance/pools"

	// 1. GET & PUT /cpamp/governance/global + CAS conflict.
	getG0 := doAdminJSONReq(t, app, http.MethodGet, globalURL, "")
	if getG0.Code != http.StatusOK {
		t.Fatalf("GET global = %d %s", getG0.Code, getG0.Body.String())
	}
	var g0 governancesvc.GlobalConfigView
	if err := json.Unmarshal(getG0.Body.Bytes(), &g0); err != nil || g0.Revision != 1 {
		t.Fatalf("decode global 0: %+v (%v)", g0, err)
	}
	putG := doAdminJSONReq(t, app, http.MethodPut, globalURL, `{
		"expectedRevision": 1,
		"globalAccess": {
			"ipAccess": {"mode": "denylist", "cidrs": ["203.0.113.0/24"]},
			"endpointAccess": {"mode": "denylist", "protocols": ["cpa_special_ungoverned"], "denyUngovernedSpecialPaths": true}
		},
		"globalTraffic": {"globalRps": 50, "globalRpsBurst": 100, "maxWsConnections": 20}
	}`)
	if putG.Code != http.StatusOK {
		t.Fatalf("PUT global = %d %s", putG.Code, putG.Body.String())
	}
	putGStale := doAdminJSONReq(t, app, http.MethodPut, globalURL, `{"expectedRevision": 1, "globalTraffic": {"globalRps": 10, "globalRpsBurst": 10}}`)
	if putGStale.Code != http.StatusConflict {
		t.Fatalf("stale PUT global = %d %s, want 409", putGStale.Code, putGStale.Body.String())
	}
	for _, badBody := range []string{
		`null`,
		`[]`,
		`   `,
		`{"expectedRevision": 2} {}`,
		`{"expectedRevision": null, "globalTraffic": {"globalRps": 10, "globalRpsBurst": 10}}`,
		`{"globalAccess": null}`,
		`{"globalTraffic": null}`,
		`{"expectedRevision": 2, "expectedRevision": 3}`,
		`{"ExpectedRevision": 2, "globalTraffic": {"globalRps": 10, "globalRpsBurst": 10}}`,
		`{"expectedRevision": 2, "ExpectedRevision": 2, "globalTraffic": {"globalRps": 10, "globalRpsBurst": 10}}`,
		`{"globalAccess": {"IPAccess": {"mode": "denylist", "cidrs": ["10.0.0.0/8"]}}}`,
		`{"globalAccess": {"ipAccess": {"mode": "denylist", "cidrs": ["10.0.0.0/8"]}, "IPAccess": {"mode": "denylist", "cidrs": ["10.0.0.0/8"]}}}`,
	} {
		badResp := doAdminJSONReq(t, app, http.MethodPut, globalURL, badBody)
		if badResp.Code != http.StatusBadRequest {
			t.Fatalf("PUT global %q = %d %s, want 400", badBody, badResp.Code, badResp.Body.String())
		}
	}
	oversizedGlobal := `{"globalTraffic":{"globalRps":1,"globalRpsBurst":1},"padding":"` + strings.Repeat("a", int(governancePolicyBodyLimitBytes)+64) + `"}`
	if overResp := doAdminJSONReq(t, app, http.MethodPut, globalURL, oversizedGlobal); overResp.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized PUT global = %d %s, want 413", overResp.Code, overResp.Body.String())
	}
	getGCheck := doAdminJSONReq(t, app, http.MethodGet, globalURL, "")
	if getGCheck.Code != http.StatusOK {
		t.Fatalf("GET global after rejected payloads = %d %s", getGCheck.Code, getGCheck.Body.String())
	}
	var gCheck governancesvc.GlobalConfigView
	if err := json.Unmarshal(getGCheck.Body.Bytes(), &gCheck); err != nil || gCheck.Revision != 2 || gCheck.GlobalAccess == nil || gCheck.GlobalTraffic == nil {
		t.Fatalf("global config unexpectedly mutated after bad payloads: %+v (%v)", gCheck, err)
	}
	// 2. Stage 4 policy with IPAccess, EndpointAccess, Traffic.ModelLimits, soft token rule + first_use hard rule.
	createPol := doAdminJSONReq(t, app, http.MethodPost, policiesURL, `{
		"name": "Stage4 Policy",
		"rules": [
			{"metric": "token", "enforcement": "soft", "action": "reject", "durability": "none", "limitValue": 1000, "modelSelector": "models/GPT-4O", "window": {"kind": "lifetime"}},
			{"metric": "request", "enforcement": "hard", "action": "reject", "durability": "crash_durable", "limitValue": 50, "modelSelector": "gpt-4o", "window": {"kind": "first_use", "durationMs": 86400000}}
		],
		"traffic": {"rps": 5, "rpsBurst": 10, "maxWsConnections": 3, "modelLimits": [{"model": "gpt-4o", "rpm": 20, "burst": 20}]},
		"ipAccess": {"mode": "allowlist", "cidrs": ["10.0.0.0/8"]},
		"endpointAccess": {"mode": "allowlist", "protocols": ["openai_chat"], "denyUngovernedSpecialPaths": true}
	}`)
	if createPol.Code != http.StatusCreated {
		t.Fatalf("POST stage4 policy = %d %s", createPol.Code, createPol.Body.String())
	}
	var polResp governancePolicyMutationResponse
	if err := json.Unmarshal(createPol.Body.Bytes(), &polResp); err != nil {
		t.Fatalf("decode policy: %v", err)
	}
	bindRec := doAdminJSONReq(t, app, http.MethodPut, currentInstallManagementAPIV2Prefix+"cpamp/api-keys/"+key1ID+"/policy", `{"policyId":"`+string(polResp.Policy.ID)+`"}`)
	if bindRec.Code != http.StatusOK {
		t.Fatalf("PUT bind = %d %s", bindRec.Code, bindRec.Body.String())
	}

	// 3. Shared Quota Pool CRUD + member add/remove + delete-in-use 409.
	createPool := doAdminJSONReq(t, app, http.MethodPost, poolsURL, `{
		"name": "Shared Team Pool",
		"rules": [
			{"metric": "request", "enforcement": "soft", "action": "reject", "durability": "none", "limitValue": 2, "window": {"kind": "lifetime"}},
			{"metric": "request", "enforcement": "hard", "action": "reject", "durability": "runtime_local", "limitValue": 100, "window": {"kind": "lifetime"}}
		]
	}`)
	// Shared pools must reject observed and cost rules.
	for _, badPool := range []string{
		`{"name":"Observed Pool","rules":[{"metric":"request","enforcement":"observed","action":"notify","durability":"none","limitValue":10,"window":{"kind":"lifetime"}}]}`,
		`{"name":"Omitted Enf Pool","rules":[{"metric":"request","limitValue":10,"window":{"kind":"lifetime"}}]}`,
		`{"name":"Cost Pool","rules":[{"metric":"cost","enforcement":"soft","action":"reject","durability":"none","limitValue":10,"window":{"kind":"lifetime"}}]}`,
		`{"name":"Null Rules","rules":null}`,
	} {
		if badResp := doAdminJSONReq(t, app, http.MethodPost, poolsURL, badPool); badResp.Code != http.StatusBadRequest {
			t.Fatalf("POST invalid pool %q = %d %s, want 400", badPool, badResp.Code, badResp.Body.String())
		}
	}
	if createPool.Code != http.StatusCreated {
		t.Fatalf("POST pools = %d %s", createPool.Code, createPool.Body.String())
	}
	var poolResp governancePoolMutationResponse
	if err := json.Unmarshal(createPool.Body.Bytes(), &poolResp); err != nil {
		t.Fatalf("decode pool: %v", err)
	}
	poolID := string(poolResp.Pool.ID)

	if addM1 := doAdminJSONReq(t, app, http.MethodPut, poolsURL+"/"+poolID+"/members/"+key1ID, ""); addM1.Code != http.StatusOK {
		t.Fatalf("PUT member 1 = %d %s", addM1.Code, addM1.Body.String())
	}
	if addM2 := doAdminJSONReq(t, app, http.MethodPut, poolsURL+"/"+poolID+"/members/"+key2ID, `{}`); addM2.Code != http.StatusOK {
		t.Fatalf("PUT member 2 = %d %s", addM2.Code, addM2.Body.String())
	}
	// Oversized member body (>1 KiB) must return 413.
	oversizedMember := `{"pad":"` + strings.Repeat("x", 1100) + `"}`
	if overM := doAdminJSONReq(t, app, http.MethodPut, poolsURL+"/"+poolID+"/members/"+key2ID, oversizedMember); overM.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized PUT pool member = %d %s, want 413", overM.Code, overM.Body.String())
	}
	// Pool PUT / POST state If-Match conflict & malformed header checks.
	for _, tc := range []struct {
		method  string
		path    string
		ifMatch string
		body    string
	}{
		{http.MethodPut, poolsURL + "/" + poolID, `not-a-rev`, `{"expectedRevision":1,"name":"X","rules":[{"metric":"request","enforcement":"soft","action":"reject","durability":"none","limitValue":2,"window":{"kind":"lifetime"}}]}`},
		{http.MethodPut, poolsURL + "/" + poolID, `"99"`, `{"expectedRevision":1,"name":"X","rules":[{"metric":"request","enforcement":"soft","action":"reject","durability":"none","limitValue":2,"window":{"kind":"lifetime"}}]}`},
		{http.MethodPost, poolsURL + "/" + poolID + "/state", `not-a-rev`, `{"expectedRevision":1,"state":"disabled"}`},
		{http.MethodPost, poolsURL + "/" + poolID + "/state", `"99"`, `{"expectedRevision":1,"state":"disabled"}`},
		{http.MethodPut, poolsURL + "/" + poolID, `"1"`, `{"expectedRevision":0,"name":"X","rules":[{"metric":"request","enforcement":"soft","action":"reject","durability":"none","limitValue":2,"window":{"kind":"lifetime"}}]}`},
		{http.MethodPut, poolsURL + "/" + poolID, `"1"`, `{"expectedRevision":-1,"name":"X","rules":[{"metric":"request","enforcement":"soft","action":"reject","durability":"none","limitValue":2,"window":{"kind":"lifetime"}}]}`},
		{http.MethodPut, poolsURL + "/" + poolID, ``, `{"name":"X","rules":[{"metric":"request","enforcement":"soft","action":"reject","durability":"none","limitValue":2,"window":{"kind":"lifetime"}}]}`},
		{http.MethodPost, poolsURL + "/" + poolID + "/state", `"1"`, `{"expectedRevision":0,"state":"disabled"}`},
		{http.MethodPost, poolsURL + "/" + poolID + "/state", `"1"`, `{"expectedRevision":-1,"state":"disabled"}`},
		{http.MethodPost, poolsURL + "/" + poolID + "/state", ``, `{"state":"disabled"}`},
		{http.MethodPut, poolsURL + "/" + poolID, `"1"`, `{"Name":"X","rules":[{"metric":"request","enforcement":"soft","action":"reject","durability":"none","limitValue":2,"window":{"kind":"lifetime"}}]}`},
		{http.MethodPut, poolsURL + "/" + poolID, `"1"`, `{"name":"X","rules":[{"metric":"request","Metric":"token","enforcement":"soft","action":"reject","durability":"none","limitValue":2,"window":{"kind":"lifetime"}}]}`},
	} {
		req := httptest.NewRequest(tc.method, tc.path, bytes.NewBufferString(tc.body))
		req.Header.Set("Authorization", "Bearer "+strategyTestAdmin)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("If-Match", tc.ifMatch)
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s %s If-Match=%q = %d %s, want 400", tc.method, tc.path, tc.ifMatch, rec.Code, rec.Body.String())
		}
	}
	// Omitted expectedRevision in body defers cleanly to If-Match on both PUT /pools/{id} and POST /pools/{id}/state.
	reqPutPoolIfMatch := httptest.NewRequest(http.MethodPut, poolsURL+"/"+poolID, bytes.NewBufferString(`{"name":"Shared Team Pool v2","rules":[{"metric":"request","enforcement":"soft","action":"reject","durability":"none","limitValue":2,"window":{"kind":"lifetime"}},{"metric":"request","enforcement":"hard","action":"reject","durability":"runtime_local","limitValue":100,"window":{"kind":"lifetime"}}]}`))
	reqPutPoolIfMatch.Header.Set("Authorization", "Bearer "+strategyTestAdmin)
	reqPutPoolIfMatch.Header.Set("Content-Type", "application/json")
	reqPutPoolIfMatch.Header.Set("If-Match", `"1"`)
	recPutPoolIfMatch := httptest.NewRecorder()
	app.ServeHTTP(recPutPoolIfMatch, reqPutPoolIfMatch)
	if recPutPoolIfMatch.Code != http.StatusOK {
		t.Fatalf("PUT pool omitted expectedRevision + If-Match=1 = %d %s", recPutPoolIfMatch.Code, recPutPoolIfMatch.Body.String())
	}
	reqStateIfMatch := httptest.NewRequest(http.MethodPost, poolsURL+"/"+poolID+"/state", bytes.NewBufferString(`{"state":"disabled"}`))
	reqStateIfMatch.Header.Set("Authorization", "Bearer "+strategyTestAdmin)
	reqStateIfMatch.Header.Set("Content-Type", "application/json")
	reqStateIfMatch.Header.Set("If-Match", `"2"`)
	recStateIfMatch := httptest.NewRecorder()
	app.ServeHTTP(recStateIfMatch, reqStateIfMatch)
	if recStateIfMatch.Code != http.StatusOK {
		t.Fatalf("POST pool/state omitted expectedRevision + If-Match=2 = %d %s", recStateIfMatch.Code, recStateIfMatch.Body.String())
	}
	// Re-enable pool (rev 3 -> 4) so Section 5/6 snapshot checks keep active pool!
	if reEnable := doAdminJSONReq(t, app, http.MethodPost, poolsURL+"/"+poolID+"/state", `{"expectedRevision":3,"state":"active"}`); reEnable.Code != http.StatusOK {
		t.Fatalf("POST pool/state re-enable = %d %s", reEnable.Code, reEnable.Body.String())
	}
	// Delete pool while members exist -> 409 governance_pool_in_use.
	if delBusy := doAdminJSONReq(t, app, http.MethodDelete, poolsURL+"/"+poolID, ""); delBusy.Code != http.StatusConflict || !strings.Contains(delBusy.Body.String(), "governance_pool_in_use") {
		t.Fatalf("DELETE busy pool = %d %s, want 409 governance_pool_in_use", delBusy.Code, delBusy.Body.String())
	}

	// 4. Seed usage events exceeding both key1 personal soft limit (1100>=1000) and pool limit (2>=2).
	tsMS := int64(1_760_000_000_000)
	if _, err := app.usageDB.Exec(`insert into usage_events(id,event_hash,timestamp_ms,timestamp,model,requested_model,total_tokens,failed,created_at_ms)
		values (1,'http-s4-h1',?,'2026-01-01T00:00:00Z','gpt-4o','gpt-4o',1100,0,1),
		       (2,'http-s4-h2',?,'2026-01-01T00:00:01Z','gpt-4o','gpt-4o',200,0,1)`, tsMS, tsMS+1000); err != nil {
		t.Fatalf("insert usage_events: %v", err)
	}
	if _, err := app.usageDB.Exec(`insert into gateway_usage_identity_projection_v1
		(usage_event_id,event_hash,evidence_timestamp_ms,api_key_state,api_key_id,credential_state,schema_version,projected_at_ms)
		values (1,'http-s4-h1',?,'mapped',?,'unknown',1,1),
		       (2,'http-s4-h2',?,'mapped',?,'unknown',1,1)`, tsMS, key1ID, tsMS+1000, key2ID); err != nil {
		t.Fatalf("insert projection: %v", err)
	}
	if _, err := app.usageDB.Exec(`update gateway_usage_identity_projection_state set status='ready', last_processed_event_id=2 where state_name='canonical_identity_v1'`); err != nil {
		t.Fatalf("update projection state: %v", err)
	}
	if _, err := app.usageDB.Exec(`insert or replace into settings (key, value, updated_at_ms) values ('fresh_usage_collection_started_at_ms', ?, ?)`,
		tsMS-10_000, tsMS); err != nil {
		t.Fatalf("seed fresh_usage_collection_started_at_ms: %v", err)
	}

	// 5. Verify GET /effective-policy returns usageWatermark, ipAccess, endpointAccess, softHolds, sharedPools.
	effRec := doAdminJSONReq(t, app, http.MethodGet, currentInstallManagementAPIV2Prefix+"cpamp/api-keys/"+key1ID+"/effective-policy", "")
	if effRec.Code != http.StatusOK {
		t.Fatalf("GET effective-policy = %d %s", effRec.Code, effRec.Body.String())
	}
	var eff governancesvc.EffectivePolicyView
	if err := json.Unmarshal(effRec.Body.Bytes(), &eff); err != nil {
		t.Fatalf("decode effective-policy: %v", err)
	}
	if eff.UsageWatermark == nil || eff.UsageWatermark.State != "current" {
		t.Fatalf("UsageWatermark = %+v, want current", eff.UsageWatermark)
	}
	if eff.IPAccess == nil || eff.EndpointAccess == nil {
		t.Fatalf("missing ipAccess/endpointAccess on effective policy: %+v", eff)
	}
	if len(eff.SoftHolds) != 1 || !eff.SoftHolds[0].SoftOvershootRisk || eff.SoftHolds[0].State != "blocked" {
		t.Fatalf("SoftHolds unexpected: %+v", eff.SoftHolds)
	}
	if len(eff.SharedPools) != 1 || len(eff.SharedPools[0].SoftHolds) != 1 || eff.SharedPools[0].SoftHolds[0].Used != 2 {
		t.Fatalf("SharedPools unexpected: %+v", eff.SharedPools)
	}

	// 6. Verify /internal/governance/policy-snapshot v3 strict JSON with pools, globalAccess, globalTraffic, softQuota, firstUseAnchorMs.
	snapRec := httptest.NewRecorder()
	app.ServeHTTP(snapRec, newLoopbackSnapshotReq(http.MethodGet, freshkeys.PolicySnapshotPath))
	if snapRec.Code != http.StatusOK {
		t.Fatalf("policy-snapshot = %d %s", snapRec.Code, snapRec.Body.String())
	}
	var snap freshkeys.PolicySnapshot
	dec := json.NewDecoder(bytes.NewReader(snapRec.Body.Bytes()))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&snap); err != nil {
		t.Fatalf("strict decode PolicySnapshot v3: %v", err)
	}
	if snap.SchemaVersion != freshkeys.PolicySnapshotSchemaVersion || snap.GlobalAccess == nil || snap.GlobalTraffic == nil || len(snap.Pools) != 1 || len(snap.Pools[0].SoftQuota) != 1 {
		t.Fatalf("unexpected snapshot header/pools: %+v", snap)
	}
	var foundK1 *freshkeys.PolicySnapshotKey
	for i := range snap.Keys {
		if snap.Keys[i].KeyID == key1ID {
			foundK1 = &snap.Keys[i]
			break
		}
	}
	if foundK1 == nil || len(foundK1.PoolIDs) != 1 || foundK1.IPAccess == nil || foundK1.EndpointAccess == nil ||
		foundK1.Traffic == nil || len(foundK1.Traffic.ModelLimits) != 1 ||
		foundK1.SoftQuota == nil || len(foundK1.SoftQuota.Holds) != 1 ||
		foundK1.RequestQuota == nil || foundK1.RequestQuota.Rules[0].FirstUseAnchorMS != tsMS {
		t.Fatalf("unexpected snapshot v3 key1: %+v", foundK1)
	}

	// Remove members and delete pool cleanly.
	if rem1 := doAdminJSONReq(t, app, http.MethodDelete, poolsURL+"/"+poolID+"/members/"+key1ID, ""); rem1.Code != http.StatusOK {
		t.Fatalf("DELETE member 1 = %d %s", rem1.Code, rem1.Body.String())
	}
	if rem2 := doAdminJSONReq(t, app, http.MethodDelete, poolsURL+"/"+poolID+"/members/"+key2ID, ""); rem2.Code != http.StatusOK {
		t.Fatalf("DELETE member 2 = %d %s", rem2.Code, rem2.Body.String())
	}
	if delOK := doAdminJSONReq(t, app, http.MethodDelete, poolsURL+"/"+poolID+"?expectedRevision=4", ""); delOK.Code != http.StatusOK {
		t.Fatalf("DELETE pool = %d %s", delOK.Code, delOK.Body.String())
	}
}

func TestStage4GovernanceGlobalAndPoolsGatesOnFreshAndUpgradeRouters(t *testing.T) {
	t.Setenv("CPAMP_POLICY_SNAPSHOT_ENABLED", "true")
	t.Setenv("CPAMP_INGRESS_CONTROL_URL", "")
	prevDist := testUpgradeFullWebDist
	testUpgradeFullWebDist = fstest.MapFS{
		"index.html": {Data: []byte("<!doctype html><html><body>upgrade</body></html>")},
	}
	t.Cleanup(func() { testUpgradeFullWebDist = prevDist })

	// 1. Fresh incomplete -> 428; Fresh external -> 501; Disabled env -> 501 on writes.
	t.Run("fresh_gates", func(t *testing.T) {
		app := newInstallationTestApplication(t)
		installManagedCheckpoint(t, app, "staged")
		for _, path := range []string{"cpamp/governance/global", "cpamp/governance/pools"} {
			rec := doAdminJSONReq(t, app, http.MethodGet, currentInstallManagementAPIV2Prefix+path, "")
			if rec.Code != http.StatusPreconditionRequired {
				t.Fatalf("incomplete Fresh GET %s = %d, want 428", path, rec.Code)
			}
		}

		extApp := newInstallationTestApplication(t)
		rec, err := extApp.store.Load(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := extApp.store.Update(t.Context(), rec.Operation.Identity, rec.Operation.Revision, func(record *freshstore.Record) error {
			record.Operation.Strategy = bootstrap.FreshStrategyCheckpoint{
				Strategy:         bootstrap.ConnectExternal,
				TargetIdentity:   "external:sha256:" + strings.Repeat("d", 64),
				TargetGeneration: 1,
				Stage:            "validated",
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		for _, ep := range []string{"cpamp/governance/global", "cpamp/governance/pools"} {
			resp := doAdminJSONReq(t, extApp, http.MethodGet, currentInstallManagementAPIV2Prefix+ep, "")
			if resp.Code != http.StatusNotImplemented || !strings.Contains(resp.Body.String(), governanceUnsupportedExternalCode) {
				t.Fatalf("fresh external GET %s = %d %s, want 501", ep, resp.Code, resp.Body.String())
			}
		}
		// Enforcement disabled gate returns 501 on global/pool writes once installation is complete.
		markFreshProductComplete(t, app)
		t.Setenv("CPAMP_POLICY_SNAPSHOT_ENABLED", "false")
		if disG := doAdminJSONReq(t, app, http.MethodPut, currentInstallManagementAPIV2Prefix+"cpamp/governance/global", `{"globalTraffic":{"globalRps":10,"globalRpsBurst":10}}`); disG.Code != http.StatusNotImplemented {
			t.Fatalf("disabled PUT global = %d %s, want 501", disG.Code, disG.Body.String())
		}
		if disP := doAdminJSONReq(t, app, http.MethodPost, currentInstallManagementAPIV2Prefix+"cpamp/governance/pools", `{"name":"Disabled Pool","rules":[{"metric":"request","enforcement":"soft","action":"reject","durability":"none","limitValue":10,"window":{"kind":"lifetime"}}]}`); disP.Code != http.StatusNotImplemented {
			t.Fatalf("disabled POST pools = %d %s, want 501", disP.Code, disP.Body.String())
		}
		t.Setenv("CPAMP_POLICY_SNAPSHOT_ENABLED", "true")
	})

	// 2. Upgrade canonical router: External -> 501; Managed -> 401 unauth, 200 GET/PUT/POST.
	t.Run("upgrade_canonical_router", func(t *testing.T) {
		extStore, extCfg, extAdmin := seedCompletedExternalUpgradeStore(t, "/ext-console", "http://127.0.0.1:18317")
		extServer := httpapi.New(extCfg, extStore, nil)
		if err := attachCompletedUpgradeRouting(context.Background(), extCfg, extStore, extServer, nil); err != nil {
			t.Fatalf("attachCompletedUpgradeRouting external: %v", err)
		}
		for _, path := range []string{"/ext-console/api/v2/cpamp/governance/global", "/ext-console/api/v2/cpamp/governance/pools"} {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.Header.Set("Authorization", "Bearer "+extAdmin)
			rec := httptest.NewRecorder()
			extServer.Handler().ServeHTTP(rec, req)
			if rec.Code != http.StatusNotImplemented {
				t.Fatalf("upgrade external GET %s = %d %s, want 501", path, rec.Code, rec.Body.String())
			}
		}

		manStore, manCfg, manAdmin := seedCompletedManagedUpgradeStore(t, "/upg-console", "/upg-inference")
		manServer := httpapi.New(manCfg, manStore, nil)
		if err := attachCompletedUpgradeRouting(context.Background(), manCfg, manStore, manServer, nil); err != nil {
			t.Fatalf("attachCompletedUpgradeRouting managed: %v", err)
		}
		unauthRec := httptest.NewRecorder()
		manServer.Handler().ServeHTTP(unauthRec, httptest.NewRequest(http.MethodGet, "/upg-console/api/v2/cpamp/governance/global", nil))
		if unauthRec.Code != http.StatusUnauthorized {
			t.Fatalf("unauth GET global = %d, want 401", unauthRec.Code)
		}

		putReq := httptest.NewRequest(http.MethodPut, "/upg-console/api/v2/cpamp/governance/global", bytes.NewBufferString(`{"globalTraffic":{"globalRps":25,"globalRpsBurst":50}}`))
		putReq.Header.Set("Authorization", "Bearer "+manAdmin)
		putReq.Header.Set("Content-Type", "application/json")
		putRec := httptest.NewRecorder()
		manServer.Handler().ServeHTTP(putRec, putReq)
		if putRec.Code != http.StatusOK {
			t.Fatalf("upgrade managed PUT global = %d %s, want 200", putRec.Code, putRec.Body.String())
		}

		poolReq := httptest.NewRequest(http.MethodPost, "/upg-console/api/v2/cpamp/governance/pools", bytes.NewBufferString(`{"name":"Upgrade Pool","rules":[{"metric":"request","enforcement":"soft","action":"reject","durability":"none","limitValue":10,"window":{"kind":"lifetime"}}]}`))
		poolReq.Header.Set("Authorization", "Bearer "+manAdmin)
		poolReq.Header.Set("Content-Type", "application/json")
		poolRec := httptest.NewRecorder()
		manServer.Handler().ServeHTTP(poolRec, poolReq)
		if poolRec.Code != http.StatusCreated {
			t.Fatalf("upgrade managed POST pools = %d %s, want 201", poolRec.Code, poolRec.Body.String())
		}
	})
}

func TestStage4FreshPolicySnapshotHTTPCollectorStalenessAndRecovery(t *testing.T) {
	app := newInstallationTestApplication(t)
	markFreshProductComplete(t, app)
	t.Setenv("CPAMP_POLICY_SNAPSHOT_ENABLED", "true")

	var snapMu struct {
		probe quotaevaluation.UsageFreshnessSnapshot
	}
	now := time.Now().UnixMilli()
	snapMu.probe = quotaevaluation.UsageFreshnessSnapshot{
		Present:              true,
		Phase:                "running",
		StartedAt:            now - 10_000,
		LastSuccessfulPollAt: now - 5_000,
		MaxFreshnessLagMS:    60_000,
	}
	app.keys = freshkeys.New(
		app.keyRepo,
		app.protector,
		freshkeys.WithSourceRuntime(app.installedRuntimeIdentity),
		freshkeys.WithFreshnessProbe(func(context.Context) quotaevaluation.UsageFreshnessSnapshot {
			return snapMu.probe
		}),
	)
	app.governance = governancesvc.New(
		app.usageDB,
		governancesvc.WithFreshnessProbe(func(context.Context) quotaevaluation.UsageFreshnessSnapshot {
			return snapMu.probe
		}),
	)

	if _, err := app.usageDB.Exec(`insert or replace into settings (key, value, updated_at_ms) values ('fresh_usage_collection_started_at_ms', ?, ?)`,
		now-10_000, now); err != nil {
		t.Fatal(err)
	}

	reqID, _ := identity.NewAPIKeyID()
	created, _, err := app.keys.CreateNamed(context.Background(), string(reqID), "Collector Proof Key")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.usageDB.Exec(`update gateway_usage_identity_projection_state set status='ready', last_processed_event_id=0 where state_name='canonical_identity_v1'`); err != nil {
		t.Fatal(err)
	}
	polResp := doAdminJSONReq(t, app, http.MethodPost, currentInstallManagementAPIV2Prefix+"cpamp/governance/policies", `{
		"name": "Soft Policy",
		"rules": [{"metric": "request", "enforcement": "soft", "action": "reject", "durability": "none", "limitValue": 100, "window": {"kind": "lifetime"}}]
	}`)
	if polResp.Code != http.StatusCreated {
		t.Fatalf("POST policy = %d %s", polResp.Code, polResp.Body.String())
	}
	var polRespBody governancePolicyMutationResponse
	if err := json.Unmarshal(polResp.Body.Bytes(), &polRespBody); err != nil {
		t.Fatal(err)
	}
	bindResp := doAdminJSONReq(t, app, http.MethodPut, currentInstallManagementAPIV2Prefix+"cpamp/api-keys/"+string(created.Key.ID)+"/policy", `{"policyId":"`+string(polRespBody.Policy.ID)+`"}`)
	if bindResp.Code != http.StatusOK {
		t.Fatalf("PUT bind = %d %s", bindResp.Code, bindResp.Body.String())
	}
	fetchSnap := func() freshkeys.PolicySnapshot {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, freshkeys.PolicySnapshotPath, nil)
		req.RemoteAddr = "127.0.0.1:12345"
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET snapshot = %d %s", rec.Code, rec.Body.String())
		}
		var snap freshkeys.PolicySnapshot
		dec := json.NewDecoder(bytes.NewReader(rec.Body.Bytes()))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&snap); err != nil {
			t.Fatalf("decode snapshot: %v", err)
		}
		return snap
	}

	findKey := func(snap freshkeys.PolicySnapshot) freshkeys.PolicySnapshotKey {
		t.Helper()
		for _, k := range snap.Keys {
			if k.KeyID == string(created.Key.ID) {
				return k
			}
		}
		t.Fatalf("key %s not found in snapshot", created.Key.ID)
		return freshkeys.PolicySnapshotKey{}
	}

	// 1. Healthy idle poll -> current watermark, no soft holds.
	s1 := fetchSnap()
	k1Snap := findKey(s1)
	if s1.UsageWatermark == nil || s1.UsageWatermark.State != "current" || (k1Snap.SoftQuota != nil && len(k1Snap.SoftQuota.Holds) != 0) {
		t.Fatalf("healthy snap = wm:%+v key:%+v", s1.UsageWatermark, k1Snap.SoftQuota)
	}

	// 2. Stalled collector with 0 pending items -> lagging (collector_poll_stale) & coverage_blocked, PublicationVersion advances!
	// Keep StartedAt strictly before LastSuccessfulPollAt so the collector
	// counts as genuinely stalled (not "awaiting first poll since start").
	snapMu.probe.StartedAt = time.Now().UnixMilli() - 180_000
	snapMu.probe.LastSuccessfulPollAt = time.Now().UnixMilli() - 120_000
	snapMu.probe.PendingItems = 0
	s2 := fetchSnap()
	k2Snap := findKey(s2)
	if s2.UsageWatermark == nil || s2.UsageWatermark.State != "lagging" || s2.UsageWatermark.Reason != "collector_poll_stale" ||
		k2Snap.SoftQuota == nil || len(k2Snap.SoftQuota.Holds) != 1 || k2Snap.SoftQuota.Holds[0].State != "coverage_blocked" ||
		s2.PublicationVersion <= s1.PublicationVersion {
		t.Fatalf("stalled snap = pub:%d->%d wm:%+v holds:%+v", s1.PublicationVersion, s2.PublicationVersion, s2.UsageWatermark, k2Snap.SoftQuota)
	}

	// 3. Disconnected -> disconnected; Recovery -> current!
	snapMu.probe.Phase = "stopped"
	s3 := fetchSnap()
	if s3.UsageWatermark == nil || s3.UsageWatermark.State != "disconnected" || s3.PublicationVersion <= s2.PublicationVersion {
		t.Fatalf("disconnected snap = pub:%d->%d wm:%+v", s2.PublicationVersion, s3.PublicationVersion, s3.UsageWatermark)
	}
	snapMu.probe.Phase = "running"
	snapMu.probe.StartedAt = time.Now().UnixMilli() - 5_000
	snapMu.probe.LastSuccessfulPollAt = time.Now().UnixMilli()
	s4 := fetchSnap()
	k4Snap := findKey(s4)
	if s4.UsageWatermark == nil || s4.UsageWatermark.State != "current" || (k4Snap.SoftQuota != nil && len(k4Snap.SoftQuota.Holds) != 0) || s4.PublicationVersion <= s3.PublicationVersion {
		t.Fatalf("recovered snap = pub:%d->%d wm:%+v holds:%+v", s3.PublicationVersion, s4.PublicationVersion, s4.UsageWatermark, k4Snap.SoftQuota)
	}
}
