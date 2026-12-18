package freshkeys_test

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"testing"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/adapters/sqlite/policystore"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/identity"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/resourcepolicy"
	repo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/freshkeys"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/sqlite"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/security"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/freshkeys"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/governance"
)

func TestBuildPolicySnapshotStage3RequestQuotaModelAccessAndRestoreEpoch(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "stage3_snap.db"))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	defer db.Close()
	protector, err := security.NewProtector([]byte("stage3-snapshot-protector-32byte"))
	if err != nil {
		t.Fatalf("NewProtector: %v", err)
	}

	now := int64(1700000000000)
	keySvc := freshkeys.New(repo.New(db), protector, freshkeys.WithClock(func() int64 { return now }))
	govSvc := governance.New(db, governance.WithClock(func() int64 { return now }))
	policies := policystore.New(db)

	reqID1, _ := identity.NewAPIKeyID()
	stage3Key, _, err := keySvc.CreateNamed(ctx, string(reqID1), "Stage3 Key")
	if err != nil {
		t.Fatalf("CreateNamed stage3Key: %v", err)
	}
	reqID2, _ := identity.NewAPIKeyID()
	plainKey, _, err := keySvc.CreateNamed(ctx, string(reqID2), "Plain Key")
	if err != nil {
		t.Fatalf("CreateNamed plainKey: %v", err)
	}

	// Stage 1/2 compatibility when no hard request quota or modelAccess is bound.
	snapBefore, err := keySvc.BuildPolicySnapshot(ctx, "inst-s3", "gen-s3")
	if err != nil {
		t.Fatalf("BuildPolicySnapshot before: %v", err)
	}
	if snapBefore.RestoreEpoch != 1 {
		t.Fatalf("initial snapBefore.RestoreEpoch = %d, want 1", snapBefore.RestoreEpoch)
	}
	rawBefore, err := json.Marshal(snapBefore)
	if err != nil {
		t.Fatalf("marshal snapBefore: %v", err)
	}
	var decodedBefore map[string]any
	if err := json.Unmarshal(rawBefore, &decodedBefore); err != nil {
		t.Fatalf("unmarshal snapBefore: %v", err)
	}
	for _, k := range decodedBefore["keys"].([]any) {
		km := k.(map[string]any)
		if _, has := km["requestQuota"]; has {
			t.Fatalf("unbound key must omit requestQuota: %v", km)
		}
		if _, has := km["modelAccess"]; has {
			t.Fatalf("unbound key must omit modelAccess: %v", km)
		}
		if _, has := km["traffic"]; has {
			t.Fatalf("unbound key must omit traffic: %v", km)
		}
	}

	// Create a mixed policy:
	// - observed token rule (MUST NOT be exported in requestQuota)
	// - hard runtime_local rolling 5h request rule (EXPORTED #0)
	// - observed request rule (MUST NOT be exported in requestQuota)
	// - hard crash_durable fixed 1 calendar month UTC request rule (EXPORTED #1)
	// - modelAccess allowlist with denyReservedPrefixes=true (EXPORTED)
	polID, err := resourcepolicy.NewPolicyID()
	if err != nil {
		t.Fatal(err)
	}
	rObsTok, _ := resourcepolicy.NewRuleID()
	rObsReq, _ := resourcepolicy.NewRuleID()
	rHardLocal, _ := resourcepolicy.NewRuleID()
	rHardDurable, _ := resourcepolicy.NewRuleID()
	maRuleID, _ := resourcepolicy.NewRuleID()
	dur5h := int64(18_000_000)
	cal1m := int64(1)
	anchor := int64(1700000000000)

	if err := policies.CreatePolicy(ctx, resourcepolicy.QuotaPolicy{
		ID:       polID,
		Name:     "Stage3 Snapshot Plan",
		Revision: 1,
		State:    resourcepolicy.StateActive,
		PolicySpec: resourcepolicy.PolicySpec{
			Enforcement: resourcepolicy.EnforcementObserved,
			Action:      resourcepolicy.ActionNotify,
			Rules: []resourcepolicy.QuotaRule{
				{
					ID:          rObsTok,
					Metric:      resourcepolicy.MetricToken,
					Enforcement: resourcepolicy.EnforcementObserved,
					Action:      resourcepolicy.ActionNotify,
					Durability:  resourcepolicy.DurabilityNone,
					LimitValue:  100_000,
					Window:      resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowRolling, DurationMS: &dur5h},
				},
				{
					ID:          rHardLocal,
					Metric:      resourcepolicy.MetricRequest,
					Enforcement: resourcepolicy.EnforcementHard,
					Action:      resourcepolicy.ActionReject,
					Durability:  resourcepolicy.DurabilityRuntimeLocal,
					LimitValue:  100,
					Window:      resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowRolling, DurationMS: &dur5h},
				},
				{
					ID:          rObsReq,
					Metric:      resourcepolicy.MetricRequest,
					Enforcement: resourcepolicy.EnforcementObserved,
					Action:      resourcepolicy.ActionNotify,
					Durability:  resourcepolicy.DurabilityNone,
					LimitValue:  50,
					Window:      resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowRolling, DurationMS: &dur5h},
				},
				{
					ID:          rHardDurable,
					Metric:      resourcepolicy.MetricRequest,
					Enforcement: resourcepolicy.EnforcementHard,
					Action:      resourcepolicy.ActionReject,
					Durability:  resourcepolicy.DurabilityCrashDurable,
					LimitValue:  500,
					Window: resourcepolicy.WindowSpec{
						Kind:           resourcepolicy.WindowFixed,
						CalendarMonths: &cal1m,
						AnchorAtMS:     &anchor,
						Timezone:       "UTC",
					},
				},
			},
			ModelAccess: &resourcepolicy.ModelAccessSpec{
				RuleID:               maRuleID,
				Mode:                 resourcepolicy.ModelAccessAllowlist,
				Models:               []string{"gpt-6-astra", "claude-4-sonnet"},
				DenyReservedPrefixes: true,
			},
		},
		CreatedAtMS: now,
		UpdatedAtMS: now,
	}); err != nil {
		t.Fatalf("CreatePolicy: %v", err)
	}
	if _, err := policies.UpsertBinding(ctx, stage3Key.Key.ID, polID, true, now); err != nil {
		t.Fatalf("UpsertBinding: %v", err)
	}

	// Bump restore epoch so snapshot exports restoreEpoch=2.
	now += 1000
	bumped, err := govSvc.BumpRestoreEpoch(ctx)
	if err != nil {
		t.Fatalf("BumpRestoreEpoch: %v", err)
	}

	snap, err := keySvc.BuildPolicySnapshot(ctx, "inst-s3", "gen-s3")
	if err != nil {
		t.Fatalf("BuildPolicySnapshot stage3: %v", err)
	}
	if freshkeys.PolicySnapshotSchemaVersion != 4 {
		t.Fatalf("PolicySnapshotSchemaVersion = %d, want 4", freshkeys.PolicySnapshotSchemaVersion)
	}
	if snapBefore.SchemaVersion != freshkeys.PolicySnapshotSchemaVersion || snapBefore.RestoreEpoch != 1 {
		t.Fatalf("snapBefore header = (schemaVersion=%d, restoreEpoch=%d), want (%d, 1)", snapBefore.SchemaVersion, snapBefore.RestoreEpoch, freshkeys.PolicySnapshotSchemaVersion)
	}
	if snap.SchemaVersion != freshkeys.PolicySnapshotSchemaVersion || snap.RestoreEpoch != 2 || snap.Revision != bumped.GovernanceRevision {
		t.Fatalf("snap header = (schemaVersion=%d, restoreEpoch=%d, revision=%d), want (%d, 2, %d)", snap.SchemaVersion, snap.RestoreEpoch, snap.Revision, freshkeys.PolicySnapshotSchemaVersion, bumped.GovernanceRevision)
	}

	// Verify strict DisallowUnknownFields JSON contract matching shared Ingress schema.
	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatalf("marshal snap: %v", err)
	}
	var strictWire struct {
		SchemaVersion      int    `json:"schemaVersion"`
		InstallationID     string `json:"installationId"`
		Generation         string `json:"generation"`
		Revision           int64  `json:"revision"`
		PublicationVersion int64  `json:"publicationVersion"`
		RestoreEpoch       uint64 `json:"restoreEpoch"`
		GeneratedAtMs      int64  `json:"generatedAtMs"`
		ExpiresAtMs        int64  `json:"expiresAtMs"`
		UsageWatermark     any    `json:"usageWatermark"`
		DurableRetain      any    `json:"durableRetain"`
		Keys               []struct {
			KeyID        string `json:"keyId"`
			KeyDigest    string `json:"keyDigest"`
			Lifecycle    string `json:"lifecycle"`
			ExpiresAtMs  int64  `json:"expiresAtMs"`
			RequestQuota *struct {
				PolicyID       string `json:"policyId"`
				PolicyRevision int64  `json:"policyRevision"`
				Rules          []struct {
					RuleID      string `json:"ruleId"`
					Enforcement string `json:"enforcement"`
					Durability  string `json:"durability"`
					Limit       int64  `json:"limit"`
					Window      struct {
						Kind           string `json:"kind"`
						DurationMs     int64  `json:"durationMs"`
						CalendarMonths int64  `json:"calendarMonths"`
						AnchorMs       int64  `json:"anchorMs"`
						Timezone       string `json:"timezone"`
					} `json:"window"`
				} `json:"rules"`
			} `json:"requestQuota"`
			ModelAccess *struct {
				PolicyID             string   `json:"policyId"`
				PolicyRevision       int64    `json:"policyRevision"`
				RuleID               string   `json:"ruleId"`
				Mode                 string   `json:"mode"`
				Models               []string `json:"models"`
				DenyReservedPrefixes bool     `json:"denyReservedPrefixes"`
			} `json:"modelAccess"`
		} `json:"keys"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&strictWire); err != nil {
		t.Fatalf("strict wire contract decode failed: %v\npayload=%s", err, string(raw))
	}
	if strictWire.SchemaVersion != freshkeys.PolicySnapshotSchemaVersion || strictWire.RestoreEpoch != 2 {
		t.Fatalf("wire header = (schemaVersion=%d, restoreEpoch=%d), want (%d, 2)", strictWire.SchemaVersion, strictWire.RestoreEpoch, freshkeys.PolicySnapshotSchemaVersion)
	}

	foundStage3 := false
	foundPlain := false
	for _, k := range strictWire.Keys {
		switch k.KeyID {
		case string(stage3Key.Key.ID):
			foundStage3 = true
			if k.RequestQuota == nil {
				t.Fatalf("stage3 key missing requestQuota")
			}
			if k.RequestQuota.PolicyID != polID.String() || k.RequestQuota.PolicyRevision != 1 {
				t.Fatalf("requestQuota policy header = %+v", k.RequestQuota)
			}
			if len(k.RequestQuota.Rules) != 2 {
				t.Fatalf("requestQuota rules = %d, want 2 (hard only, observed excluded): %+v", len(k.RequestQuota.Rules), k.RequestQuota.Rules)
			}
			r0 := k.RequestQuota.Rules[0]
			if r0.RuleID != string(rHardLocal) || r0.Enforcement != "hard" || r0.Durability != "runtime_local" || r0.Limit != 100 ||
				r0.Window.Kind != "rolling" || r0.Window.DurationMs != dur5h || r0.Window.CalendarMonths != 0 || r0.Window.AnchorMs != 0 || r0.Window.Timezone != "" {
				t.Fatalf("unexpected rule[0] wire = %+v", r0)
			}
			r1 := k.RequestQuota.Rules[1]
			if r1.RuleID != string(rHardDurable) || r1.Enforcement != "hard" || r1.Durability != "crash_durable" || r1.Limit != 500 ||
				r1.Window.Kind != "fixed" || r1.Window.DurationMs != 0 || r1.Window.CalendarMonths != 1 || r1.Window.AnchorMs != anchor || r1.Window.Timezone != "UTC" {
				t.Fatalf("unexpected rule[1] wire = %+v", r1)
			}
			if k.ModelAccess == nil {
				t.Fatalf("stage3 key missing modelAccess")
			}
			if k.ModelAccess.PolicyID != polID.String() || k.ModelAccess.PolicyRevision != 1 ||
				k.ModelAccess.RuleID != string(maRuleID) || k.ModelAccess.Mode != "allowlist" ||
				!k.ModelAccess.DenyReservedPrefixes || !slices.Equal(k.ModelAccess.Models, []string{"gpt-6-astra", "claude-4-sonnet"}) {
				t.Fatalf("unexpected modelAccess wire = %+v", k.ModelAccess)
			}
		case string(plainKey.Key.ID):
			foundPlain = true
			if k.RequestQuota != nil || k.ModelAccess != nil {
				t.Fatalf("plain key must omit requestQuota and modelAccess: %+v", k)
			}
		}
	}
	if !foundStage3 || !foundPlain {
		t.Fatalf("expected both stage3Key and plainKey in snapshot")
	}

	// Disabling the policy omits requestQuota and modelAccess from snapshot.
	if _, err := policies.SetPolicyState(ctx, polID, 1, resourcepolicy.StateDisabled, now+2000); err != nil {
		t.Fatalf("SetPolicyState disabled: %v", err)
	}
	snapDisabled, err := keySvc.BuildPolicySnapshot(ctx, "inst-s3", "gen-s3")
	if err != nil {
		t.Fatalf("BuildPolicySnapshot disabled: %v", err)
	}
	for _, k := range snapDisabled.Keys {
		if k.RequestQuota != nil || k.ModelAccess != nil {
			t.Fatalf("disabled policy must not emit requestQuota/modelAccess: %+v", k)
		}
	}
}

func TestBuildPolicySnapshotFailsClosedOnCorruptModelAccessJSON(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "stage3_corrupt.db"))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	defer db.Close()
	protector, err := security.NewProtector([]byte("stage3-corrupt-protector-32bytes"))
	if err != nil {
		t.Fatalf("NewProtector: %v", err)
	}

	now := int64(1700000000000)
	keySvc := freshkeys.New(repo.New(db), protector, freshkeys.WithClock(func() int64 { return now }))
	policies := policystore.New(db)

	reqID, _ := identity.NewAPIKeyID()
	key, _, err := keySvc.CreateNamed(ctx, string(reqID), "Corrupt Key")
	if err != nil {
		t.Fatalf("CreateNamed: %v", err)
	}
	polID, _ := resourcepolicy.NewPolicyID()
	maRuleID, _ := resourcepolicy.NewRuleID()
	if err := policies.CreatePolicy(ctx, resourcepolicy.QuotaPolicy{
		ID:       polID,
		Name:     "MA Plan",
		Revision: 1,
		State:    resourcepolicy.StateActive,
		PolicySpec: resourcepolicy.PolicySpec{
			Enforcement: resourcepolicy.EnforcementObserved,
			Action:      resourcepolicy.ActionNotify,
			ModelAccess: &resourcepolicy.ModelAccessSpec{
				RuleID: maRuleID,
				Mode:   resourcepolicy.ModelAccessAllowlist,
				Models: []string{"gpt-6-astra"},
			},
		},
		CreatedAtMS: now,
		UpdatedAtMS: now,
	}); err != nil {
		t.Fatalf("CreatePolicy: %v", err)
	}
	if _, err := policies.UpsertBinding(ctx, key.Key.ID, polID, true, now); err != nil {
		t.Fatalf("UpsertBinding: %v", err)
	}
	if _, err := db.Exec(`update gateway_quota_policies set model_access_json = '{"unknown":true}' where id = ?`, polID); err != nil {
		t.Fatalf("corrupt model_access_json: %v", err)
	}
	if _, err := keySvc.BuildPolicySnapshot(ctx, "inst-c", "gen-c"); err == nil {
		t.Fatal("BuildPolicySnapshot succeeded with corrupt model_access_json, want fail-closed error")
	}
}

func TestBuildPolicySnapshotObservedOnlyRulesOmitRequestQuotaAndCorruptRulesFailClosed(t *testing.T) {
	ctx := context.Background()

	setupCorruptEnv := func(t *testing.T) (*freshkeys.Service, resourcepolicy.PolicyID, func(string, ...any)) {
		t.Helper()
		db, err := sqlite.Open(filepath.Join(t.TempDir(), "stage3_corrupt_rules.db"))
		if err != nil {
			t.Fatalf("sqlite.Open: %v", err)
		}
		t.Cleanup(func() { _ = db.Close() })
		protector, err := security.NewProtector([]byte("stage3-corrupt-rules-key-32bytes"))
		if err != nil {
			t.Fatalf("NewProtector: %v", err)
		}
		now := int64(1700000000000)
		keySvc := freshkeys.New(repo.New(db), protector, freshkeys.WithClock(func() int64 { return now }))
		policies := policystore.New(db)

		reqID, _ := identity.NewAPIKeyID()
		key, _, err := keySvc.CreateNamed(ctx, string(reqID), "Rule Validation Key")
		if err != nil {
			t.Fatalf("CreateNamed: %v", err)
		}
		polID, _ := resourcepolicy.NewPolicyID()
		obsRuleID, _ := resourcepolicy.NewRuleID()
		if err := policies.CreatePolicy(ctx, resourcepolicy.QuotaPolicy{
			ID:       polID,
			Name:     "Observed Only Plan",
			Revision: 1,
			State:    resourcepolicy.StateActive,
			PolicySpec: resourcepolicy.PolicySpec{
				Enforcement: resourcepolicy.EnforcementObserved,
				Action:      resourcepolicy.ActionNotify,
				Rules: []resourcepolicy.QuotaRule{
					{
						ID:          obsRuleID,
						Metric:      resourcepolicy.MetricRequest,
						LimitValue:  500,
						Window:      resourcepolicy.WindowSpec{Kind: resourcepolicy.WindowRolling, DurationMS: new(int64(3600000))},
						Enforcement: resourcepolicy.EnforcementObserved,
						Action:      resourcepolicy.ActionNotify,
						Durability:  resourcepolicy.DurabilityNone,
					},
				},
			},
			CreatedAtMS: now,
			UpdatedAtMS: now,
		}); err != nil {
			t.Fatalf("CreatePolicy: %v", err)
		}
		if _, err := policies.UpsertBinding(ctx, key.Key.ID, polID, true, now); err != nil {
			t.Fatalf("UpsertBinding: %v", err)
		}

		// Valid active bound policy with ONLY observed v2 rules must succeed and omit RequestQuota.
		snap, err := keySvc.BuildPolicySnapshot(ctx, "inst-obs", "gen-obs")
		if err != nil {
			t.Fatalf("BuildPolicySnapshot observed-only policy: %v", err)
		}
		if snap.SchemaVersion != freshkeys.PolicySnapshotSchemaVersion || len(snap.Keys) != 1 || snap.Keys[0].RequestQuota != nil {
			t.Fatalf("observed-only snapshot unexpected: %+v", snap)
		}

		corruptExec := func(query string, args ...any) {
			t.Helper()
			conn, err := db.Conn(ctx)
			if err != nil {
				t.Fatalf("db.Conn: %v", err)
			}
			defer func() {
				_, _ = conn.ExecContext(ctx, `pragma ignore_check_constraints = off`)
				_ = conn.Close()
			}()
			if _, err := conn.ExecContext(ctx, `pragma ignore_check_constraints = on`); err != nil {
				t.Fatalf("enable ignore_check_constraints: %v", err)
			}
			if _, err := conn.ExecContext(ctx, query, args...); err != nil {
				t.Fatalf("corruptExec %q: %v", query, err)
			}
		}
		return keySvc, polID, corruptExec
	}

	cases := []struct {
		name       string
		metric     string
		enf        string
		act        string
		dur        string
		limitValue int64
	}{
		{"hard/notify/request/runtime_local", "request", "hard", "notify", "runtime_local", 100},
		{"hard/reject/token/runtime_local", "token", "hard", "reject", "runtime_local", 100},
		{"hard/reject/cost/crash_durable", "cost", "hard", "reject", "crash_durable", 100},
		{"hard/reject/request/none", "request", "hard", "reject", "none", 100},
		{"observed/reject/request/none", "request", "observed", "reject", "none", 100},
		{"observed/notify/request/runtime_local", "request", "observed", "notify", "runtime_local", 100},
		{"hard rolling over MaxHardRollingRequestLimit", "request", "hard", "reject", "runtime_local", resourcepolicy.MaxHardRollingRequestLimit + 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			keySvc, polID, corruptExec := setupCorruptEnv(t)
			corruptRuleID, _ := resourcepolicy.NewRuleID()
			corruptExec(`insert into gateway_quota_policy_rules_v2
				(policy_id, rule_id, position, metric, limit_value, window_kind, duration_ms, timezone, enforcement, action, durability)
				values (?, ?, 1, ?, ?, 'rolling', 60000, '', ?, ?, ?)`,
				polID, corruptRuleID, tc.metric, tc.limitValue, tc.enf, tc.act, tc.dur)
			if _, err := keySvc.BuildPolicySnapshot(ctx, "inst-corrupt", "gen-corrupt"); err == nil {
				t.Fatalf("BuildPolicySnapshot succeeded with corrupt rule %s, want fail-closed error", tc.name)
			}
		})
	}
}
