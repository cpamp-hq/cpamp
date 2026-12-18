package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/identity"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/freshkeys"
	governancesvc "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/governance"
)

func TestFreshGovernanceStage5BHTTPPoliciesGlobalEffectiveAndSnapshotV4(t *testing.T) {
	app := newInstallationTestApplication(t)
	markFreshProductComplete(t, app)
	t.Setenv("CPAMP_POLICY_SNAPSHOT_ENABLED", "true")

	reqID, _ := identity.NewAPIKeyID()
	k1, _, err := app.keys.CreateNamed(context.Background(), string(reqID), "Stage5B HTTP Key")
	if err != nil {
		t.Fatalf("CreateNamed: %v", err)
	}
	keyID := string(k1.Key.ID)

	globalURL := currentInstallManagementAPIV2Prefix + "cpamp/governance/global"
	policiesURL := currentInstallManagementAPIV2Prefix + "cpamp/governance/policies"

	// 1. PUT global config with scheduleAccess, anomalyIpBan, and global queue + CAS + strict unknown-field rejection.
	putG := doAdminJSONReq(t, app, http.MethodPut, globalURL, `{
		"expectedRevision": 1,
		"globalAccess": {
			"scheduleAccess": {
				"mode": "allowlist",
				"timezone": "Asia/Shanghai",
				"windows": [
					{"days": [5, 1, 3], "startMinute": 540, "endMinute": 1080}
				]
			},
			"anomalyIpBan": {
				"enabled": true,
				"failureThreshold": 20,
				"windowSeconds": 60,
				"banDurationSeconds": 300,
				"maxTrackedIps": 512,
				"exemptCidrs": ["10.0.0.5/8", "::ffff:192.168.1.1"]
			}
		},
		"globalTraffic": {
			"maxConcurrentRequests": 256,
			"queueMaxDepth": 512,
			"queueTimeoutMs": 10000
		}
	}`)
	if putG.Code != http.StatusOK {
		t.Fatalf("PUT global Stage 5B = %d %s", putG.Code, putG.Body.String())
	}
	var gResp governanceGlobalConfigMutationResponse
	if err := json.Unmarshal(putG.Body.Bytes(), &gResp); err != nil {
		t.Fatalf("decode global response: %v", err)
	}
	if gResp.GlobalConfig.Revision != 2 || gResp.GlobalConfig.GlobalAccess == nil ||
		gResp.GlobalConfig.GlobalAccess.ScheduleAccess == nil || gResp.GlobalConfig.GlobalAccess.AnomalyIPBan == nil ||
		gResp.GlobalConfig.GlobalTraffic == nil || gResp.GlobalConfig.GlobalTraffic.QueueMaxDepth != 512 {
		t.Fatalf("unexpected global config response: %+v", gResp.GlobalConfig)
	}

	// CAS conflict on stale revision.
	staleG := doAdminJSONReq(t, app, http.MethodPut, globalURL, `{"expectedRevision": 1, "globalTraffic": {"maxConcurrentRequests": 10, "queueMaxDepth": 5, "queueTimeoutMs": 1000}}`)
	if staleG.Code != http.StatusConflict {
		t.Fatalf("stale PUT global = %d %s, want 409", staleG.Code, staleG.Body.String())
	}

	// Strict rejection for unknown fields, invalid timezone, and unpaired queue fields.
	for _, badGlobal := range []string{
		`{"globalAccess":{"anomalyIpBan":{"enabled":true,"failureThreshold":5,"windowSeconds":60,"banDurationSeconds":60,"unknownField":1}}}`,
		`{"globalAccess":{"scheduleAccess":{"mode":"allowlist","timezone":"Local","windows":[{"days":[1],"startMinute":0,"endMinute":60}]}}}`,
		`{"globalTraffic":{"maxConcurrentRequests":10,"queueMaxDepth":10}}`,
		`{"globalTraffic":{"globalRps":10,"globalRpsBurst":10,"queueMaxDepth":10,"queueTimeoutMs":1000}}`,
	} {
		resp := doAdminJSONReq(t, app, http.MethodPut, globalURL, badGlobal)
		if resp.Code != http.StatusBadRequest {
			t.Fatalf("bad PUT global %s = %d %s, want 400", badGlobal, resp.Code, resp.Body.String())
		}
	}

	// 2. POST & PUT policy with scheduleAccess + traffic queue.
	createPol := doAdminJSONReq(t, app, http.MethodPost, policiesURL, `{
		"name": "Stage 5B HTTP Policy",
		"traffic": {
			"maxConcurrent": 4,
			"queueMaxDepth": 16,
			"queueTimeoutMs": 5000
		},
		"scheduleAccess": {
			"mode": "denylist",
			"timezone": "UTC",
			"windows": [
				{"days": [0, 6], "startMinute": 1320, "endMinute": 360}
			]
		}
	}`)
	if createPol.Code != http.StatusCreated {
		t.Fatalf("POST policy Stage 5B = %d %s", createPol.Code, createPol.Body.String())
	}
	var polResp governancePolicyMutationResponse
	if err := json.Unmarshal(createPol.Body.Bytes(), &polResp); err != nil {
		t.Fatalf("decode policy response: %v", err)
	}
	polID := string(polResp.Policy.ID)
	if polResp.Policy.Traffic == nil || polResp.Policy.Traffic.QueueMaxDepth != 16 || polResp.Policy.ScheduleAccess == nil || polResp.Policy.ScheduleAccess.RuleID == "" {
		t.Fatalf("unexpected created policy: %+v", polResp.Policy)
	}

	// Reject unknown field inside scheduleAccess.
	badPol := doAdminJSONReq(t, app, http.MethodPost, policiesURL, `{
		"name": "Bad Schedule",
		"scheduleAccess": {"mode": "allowlist", "timezone": "UTC", "windows": [{"days": [1], "startMinute": 0, "endMinute": 60}], "extra": true}
	}`)
	if badPol.Code != http.StatusBadRequest {
		t.Fatalf("unknown field policy = %d %s, want 400", badPol.Code, badPol.Body.String())
	}

	// Bind key and verify effective policy view.
	bindURL := currentInstallManagementAPIV2Prefix + "cpamp/api-keys/" + keyID + "/policy"
	if bindResp := doAdminJSONReq(t, app, http.MethodPut, bindURL, `{"policyId":"`+polID+`"}`); bindResp.Code != http.StatusOK {
		t.Fatalf("PUT binding = %d %s", bindResp.Code, bindResp.Body.String())
	}
	effURL := currentInstallManagementAPIV2Prefix + "cpamp/api-keys/" + keyID + "/effective-policy"
	effRec := doAdminJSONReq(t, app, http.MethodGet, effURL, "")
	if effRec.Code != http.StatusOK {
		t.Fatalf("GET effective-policy = %d %s", effRec.Code, effRec.Body.String())
	}
	var eff governancesvc.EffectivePolicyView
	if err := json.Unmarshal(effRec.Body.Bytes(), &eff); err != nil {
		t.Fatalf("decode effective-policy: %v", err)
	}
	if eff.Traffic == nil || eff.Traffic.QueueMaxDepth != 16 || eff.Traffic.QueueTimeoutMs != 5000 {
		t.Fatalf("effective traffic = %+v", eff.Traffic)
	}
	if eff.ScheduleAccess == nil || eff.ScheduleAccess.RuleID != polResp.Policy.ScheduleAccess.RuleID || eff.ScheduleAccess.Mode != "denylist" {
		t.Fatalf("effective scheduleAccess = %+v", eff.ScheduleAccess)
	}

	// 3. Verify GET /internal/governance/policy-snapshot emits strict v4 payload.
	snapRec := httptest.NewRecorder()
	app.ServeHTTP(snapRec, newLoopbackSnapshotReq(http.MethodGet, freshkeys.PolicySnapshotPath))
	if snapRec.Code != http.StatusOK {
		t.Fatalf("GET policy-snapshot = %d %s", snapRec.Code, snapRec.Body.String())
	}
	var snap freshkeys.PolicySnapshot
	dec := json.NewDecoder(bytes.NewReader(snapRec.Body.Bytes()))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&snap); err != nil {
		t.Fatalf("strict decode snapshot v4: %v", err)
	}
	if snap.SchemaVersion != 4 || snap.GlobalAccess == nil || snap.GlobalAccess.ScheduleAccess == nil || snap.GlobalAccess.AnomalyIPBan == nil ||
		snap.GlobalTraffic == nil || snap.GlobalTraffic.QueueMaxDepth != 512 {
		t.Fatalf("unexpected snapshot v4 global fields: %+v", snap)
	}
	var found *freshkeys.PolicySnapshotKey
	for i := range snap.Keys {
		if snap.Keys[i].KeyID == keyID {
			found = &snap.Keys[i]
			break
		}
	}
	if found == nil || found.Traffic == nil || found.Traffic.QueueMaxDepth != 16 || found.ScheduleAccess == nil || found.ScheduleAccess.RuleID != string(polResp.Policy.ScheduleAccess.RuleID) {
		t.Fatalf("unexpected snapshot v4 key entry: %+v", found)
	}
}
