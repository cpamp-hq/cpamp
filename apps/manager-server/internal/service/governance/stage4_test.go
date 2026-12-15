package governance_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/application/quotaevaluation"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/identity"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/resourcepolicy"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/governance"
)

func TestStage4PolicyGlobalPoolsAndMembershipServiceFlows(t *testing.T) {
	ctx := context.Background()
	db, keys, svc, nowMS := openGovernanceTestEnv(t)

	// 1. FC-01 rejections at service boundary: soft+cost rejected, invalid modelSelector rejected.
	if _, err := svc.CreatePolicy(ctx, governance.CreatePolicyRequest{
		Name: "Invalid Soft Cost",
		Rules: []governance.QuotaRuleInput{{
			Metric:      resourcepolicy.MetricCost,
			Enforcement: resourcepolicy.EnforcementSoft,
			Action:      resourcepolicy.ActionReject,
			Durability:  resourcepolicy.DurabilityNone,
			LimitValue:  1000,
			Window:      governance.WindowInput{Kind: resourcepolicy.WindowLifetime},
		}},
	}); !errors.Is(err, governance.ErrInvalidInput) {
		t.Fatalf("soft+cost err = %v, want ErrInvalidInput", err)
	}
	if _, err := svc.CreatePolicy(ctx, governance.CreatePolicyRequest{
		Name: "Invalid Reserved Selector",
		Rules: []governance.QuotaRuleInput{{
			Metric:        resourcepolicy.MetricToken,
			Enforcement:   resourcepolicy.EnforcementSoft,
			Action:        resourcepolicy.ActionReject,
			Durability:    resourcepolicy.DurabilityNone,
			LimitValue:    1000,
			ModelSelector: "cpamp/internal",
			Window:        governance.WindowInput{Kind: resourcepolicy.WindowLifetime},
		}},
	}); !errors.Is(err, governance.ErrInvalidInput) {
		t.Fatalf("reserved modelSelector err = %v, want ErrInvalidInput", err)
	}

	// 2. Policy with Stage 4 IP/Endpoint ACLs, modelLimits, WS connections, RPS, and soft+first_use rules.
	dur60s := int64(60_000)
	dur1d := int64(86_400_000)
	created, err := svc.CreatePolicy(ctx, governance.CreatePolicyRequest{
		Name: "Stage4 Full Policy",
		Rules: []governance.QuotaRuleInput{
			{
				Metric:        resourcepolicy.MetricToken,
				Enforcement:   resourcepolicy.EnforcementSoft,
				Action:        resourcepolicy.ActionReject,
				Durability:    resourcepolicy.DurabilityNone,
				LimitValue:    1000,
				ModelSelector: "models/GPT-4O(high)",
				Window:        governance.WindowInput{Kind: resourcepolicy.WindowRolling, DurationMS: &dur60s},
			},
			{
				Metric:        resourcepolicy.MetricRequest,
				Enforcement:   resourcepolicy.EnforcementHard,
				Action:        resourcepolicy.ActionReject,
				Durability:    resourcepolicy.DurabilityCrashDurable,
				LimitValue:    50,
				ModelSelector: "gpt-4o",
				Window:        governance.WindowInput{Kind: resourcepolicy.WindowFirstUse, DurationMS: &dur1d},
			},
		},
		Traffic: &governance.TrafficInput{
			RPS:              5,
			RPSBurst:         10,
			MaxWSConnections: 3,
			ModelLimits: []governance.ModelTrafficInput{
				{Model: "models/GPT-4O", RPM: 20, Burst: 20, RPS: 2, RPSBurst: 4, MaxConcurrent: 2},
			},
		},
		IPAccess: &governance.IPAccessInput{
			Mode:  resourcepolicy.IPAccessAllowlist,
			CIDRs: []string{"10.0.0.1/8", "10.0.0.2/8"},
		},
		EndpointAccess: &governance.EndpointAccessInput{
			Mode:                       resourcepolicy.EndpointAccessAllowlist,
			Protocols:                  []string{"OpenAI_Chat"},
			Endpoints:                  []string{"/v1/chat/completions/"},
			DenyUngovernedSpecialPaths: true,
		},
	})
	if err != nil {
		t.Fatalf("CreatePolicy Stage4: %v", err)
	}
	if created.Rules[0].ModelSelector != "gpt-4o" {
		t.Fatalf("canonicalized modelSelector = %q, want gpt-4o", created.Rules[0].ModelSelector)
	}
	if created.IPAccess == nil || !slices.Equal(created.IPAccess.CIDRs, []string{"10.0.0.0/8"}) {
		t.Fatalf("normalized IPAccess = %+v", created.IPAccess)
	}
	if created.EndpointAccess == nil || !slices.Equal(created.EndpointAccess.Protocols, []string{"openai_chat"}) || !slices.Equal(created.EndpointAccess.Endpoints, []string{"/v1/chat/completions"}) {
		t.Fatalf("normalized EndpointAccess = %+v", created.EndpointAccess)
	}
	if created.Traffic == nil || len(created.Traffic.ModelLimits) != 1 || created.Traffic.ModelLimits[0].Model != "gpt-4o" || created.Traffic.RPSRuleID == "" || created.Traffic.WSConnectionsRuleID == "" {
		t.Fatalf("normalized Traffic = %+v", created.Traffic)
	}
	origIPRuleID := created.IPAccess.RuleID
	origModelLimitRuleID := created.Traffic.ModelLimits[0].RuleID

	// Non-deletion update omitting RuleIDs preserves IPAccess & ModelLimits RuleIDs!
	*nowMS += 1000
	updated, err := svc.UpdatePolicy(ctx, string(created.ID), governance.UpdatePolicyRequest{
		ExpectedRevision: created.Revision,
		Name:             "Stage4 Full Policy",
		Rules: []governance.QuotaRuleInput{
			{ID: created.Rules[0].ID, Metric: resourcepolicy.MetricToken, Enforcement: resourcepolicy.EnforcementSoft, Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityNone, LimitValue: 2000, ModelSelector: "gpt-4o", Window: governance.WindowInput{Kind: resourcepolicy.WindowRolling, DurationMS: &dur60s}},
			{ID: created.Rules[1].ID, Metric: resourcepolicy.MetricRequest, Enforcement: resourcepolicy.EnforcementHard, Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityCrashDurable, LimitValue: 50, ModelSelector: "gpt-4o", Window: governance.WindowInput{Kind: resourcepolicy.WindowFirstUse, DurationMS: &dur1d}},
		},
		Traffic: &governance.TrafficInput{
			RPS:              8,
			RPSBurst:         16,
			MaxWSConnections: 4,
			ModelLimits: []governance.ModelTrafficInput{
				{Model: "gpt-4o", RPM: 30, Burst: 30},
			},
		},
		IPAccess: &governance.IPAccessInput{
			Mode:  resourcepolicy.IPAccessDenylist,
			CIDRs: []string{"203.0.113.0/24"},
		},
		EndpointAccess: nil, // removes EndpointAccess -> retires its RuleID
	})
	if err != nil {
		t.Fatalf("UpdatePolicy: %v", err)
	}
	if updated.IPAccess == nil || updated.IPAccess.RuleID != origIPRuleID {
		t.Fatalf("IPAccess RuleID changed on non-deletion edit: got %+v, want %s", updated.IPAccess, origIPRuleID)
	}
	if updated.Traffic == nil || len(updated.Traffic.ModelLimits) != 1 || updated.Traffic.ModelLimits[0].RuleID != origModelLimitRuleID {
		t.Fatalf("ModelLimits RuleID changed on non-deletion edit: got %+v, want %s", updated.Traffic, origModelLimitRuleID)
	}
	// Reusing retired EndpointAccess RuleID must fail with ErrRuleIDRetired.
	if _, err := svc.UpdatePolicy(ctx, string(created.ID), governance.UpdatePolicyRequest{
		ExpectedRevision: updated.Revision,
		Name:             "Reuse Retired EP",
		Rules:            []governance.QuotaRuleInput{{ID: created.Rules[0].ID, Metric: resourcepolicy.MetricToken, Enforcement: resourcepolicy.EnforcementSoft, Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityNone, LimitValue: 2000, Window: governance.WindowInput{Kind: resourcepolicy.WindowRolling, DurationMS: &dur60s}}},
		EndpointAccess: &governance.EndpointAccessInput{
			RuleID:    created.EndpointAccess.RuleID,
			Mode:      resourcepolicy.EndpointAccessAllowlist,
			Protocols: []string{"openai_chat"},
		},
	}); !errors.Is(err, governance.ErrRuleIDRetired) {
		t.Fatalf("reusing retired EndpointAccess RuleID err = %v, want ErrRuleIDRetired", err)
	}

	// 3. GlobalConfig CRUD + CAS + RuleID preservation.
	g0, err := svc.GetGlobalConfig(ctx)
	if err != nil {
		t.Fatalf("GetGlobalConfig default: %v", err)
	}
	if g0.Revision != 1 || g0.GlobalAccess != nil || g0.GlobalTraffic != nil {
		t.Fatalf("unexpected default GlobalConfig: %+v", g0)
	}
	rev1 := g0.Revision
	g1, err := svc.UpdateGlobalConfig(ctx, governance.UpdateGlobalConfigRequest{
		ExpectedRevision: &rev1,
		GlobalAccess: &governance.GlobalAccessInput{
			IPAccess: &governance.IPAccessInput{
				Mode:  resourcepolicy.IPAccessDenylist,
				CIDRs: []string{"198.51.100.0/24"},
			},
			EndpointAccess: &governance.EndpointAccessInput{
				Mode:                       resourcepolicy.EndpointAccessDenylist,
				DenyUngovernedSpecialPaths: true,
			},
		},
		GlobalTraffic: &resourcepolicy.GlobalTrafficSpec{
			GlobalRPS:        100,
			GlobalRPSBurst:   200,
			MaxWSConnections: 50,
			IPRPS:            10,
			IPRPSBurst:       20,
			IPMaxConcurrent:  5,
		},
	})
	if err != nil {
		t.Fatalf("UpdateGlobalConfig: %v", err)
	}
	if g1.Revision != 2 || g1.GlobalAccess == nil || g1.GlobalAccess.IPAccess == nil || g1.GlobalTraffic == nil || g1.GlobalTraffic.GlobalRPS != 100 {
		t.Fatalf("unexpected g1: %+v", g1)
	}
	if _, err := svc.UpdateGlobalConfig(ctx, governance.UpdateGlobalConfigRequest{
		ExpectedRevision: &rev1,
		GlobalTraffic:    &resourcepolicy.GlobalTrafficSpec{GlobalRPS: 10},
	}); !errors.Is(err, governance.ErrRevisionConflict) {
		t.Fatalf("stale UpdateGlobalConfig err = %v, want ErrRevisionConflict", err)
	}

	// 4. SharedQuotaPool CRUD + membership limits + DeletePool ErrPoolInUse.
	pool, err := svc.CreatePool(ctx, governance.CreatePoolRequest{
		Name: "Org Shared Pool",
		Rules: []governance.QuotaRuleInput{{
			Metric:      resourcepolicy.MetricRequest,
			Enforcement: resourcepolicy.EnforcementSoft,
			Action:      resourcepolicy.ActionReject,
			Durability:  resourcepolicy.DurabilityNone,
			LimitValue:  5,
			Window:      governance.WindowInput{Kind: resourcepolicy.WindowLifetime},
		}},
	})
	if err != nil {
		t.Fatalf("CreatePool: %v", err)
	}
	reqK1, _ := identity.NewAPIKeyID()
	k1, _, err := keys.CreateNamed(ctx, string(reqK1), "Pool Key 1")
	if err != nil {
		t.Fatal(err)
	}
	mem, err := svc.AddPoolMember(ctx, string(pool.ID), string(k1.Key.ID))
	if err != nil || !mem.Created {
		t.Fatalf("AddPoolMember = (%+v, %v)", mem, err)
	}
	// DeletePool while members remain fails with ErrPoolInUse!
	if err := svc.DeletePool(ctx, string(pool.ID)); !errors.Is(err, governance.ErrPoolInUse) {
		t.Fatalf("DeletePool with member err = %v, want ErrPoolInUse", err)
	}
	// Create MaxPoolsPerKey more pools and ensure 9th triggers ErrPoolLimitExceeded.
	for i := range resourcepolicy.MaxPoolsPerKey {
		extraPool, err := svc.CreatePool(ctx, governance.CreatePoolRequest{
			Name: "Extra Pool",
			Rules: []governance.QuotaRuleInput{{
				Metric:      resourcepolicy.MetricRequest,
				Enforcement: resourcepolicy.EnforcementSoft,
				Action:      resourcepolicy.ActionReject,
				Durability:  resourcepolicy.DurabilityNone,
				LimitValue:  10,
				Window:      governance.WindowInput{Kind: resourcepolicy.WindowLifetime},
			}},
		})
		if err != nil {
			t.Fatal(err)
		}
		_, err = svc.AddPoolMember(ctx, string(extraPool.ID), string(k1.Key.ID))
		if i < resourcepolicy.MaxPoolsPerKey-1 && err != nil {
			t.Fatalf("AddPoolMember %d failed unexpectedly: %v", i, err)
		}
		if i == resourcepolicy.MaxPoolsPerKey-1 && !errors.Is(err, governance.ErrPoolLimitExceeded) {
			t.Fatalf("exceeding MaxPoolsPerKey err = %v, want ErrPoolLimitExceeded", err)
		}
	}

	// Remove member and delete original pool cleanly.
	if err := svc.RemovePoolMember(ctx, string(pool.ID), string(k1.Key.ID)); err != nil {
		t.Fatalf("RemovePoolMember: %v", err)
	}
	if err := svc.DeletePool(ctx, string(pool.ID), governance.WithExpectedPoolRevision(pool.Revision)); err != nil {
		t.Fatalf("DeletePool after remove: %v", err)
	}
	_ = db
}

func TestStage4EffectivePolicyWatermarkSoftHoldsAndSharedPools(t *testing.T) {
	ctx := context.Background()
	db, keys, _, nowMS := openGovernanceTestEnv(t)

	var freshnessSnap quotaevaluation.UsageFreshnessSnapshot
	freshnessSnap = quotaevaluation.UsageFreshnessSnapshot{
		Present: true,
		Phase:   "running",
	}
	svc := governance.New(
		db,
		governance.WithClock(func() int64 { return *nowMS }),
		governance.WithFreshnessProbe(func(context.Context) quotaevaluation.UsageFreshnessSnapshot {
			return freshnessSnap
		}),
	)

	reqID1, _ := identity.NewAPIKeyID()
	k1, _, err := keys.CreateNamed(ctx, string(reqID1), "Diag Key 1")
	if err != nil {
		t.Fatal(err)
	}
	reqID2, _ := identity.NewAPIKeyID()
	k2, _, err := keys.CreateNamed(ctx, string(reqID2), "Diag Key 2")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := db.Exec(`insert into settings (key, value, updated_at_ms) values ('fresh_usage_collection_started_at_ms', ?, 1)`, *nowMS-10_000); err != nil {
		t.Fatal(err)
	}

	dur60s := int64(60_000)
	dur1d := int64(86_400_000)
	pol, err := svc.CreatePolicy(ctx, governance.CreatePolicyRequest{
		Name: "Soft + ACL Policy",
		Rules: []governance.QuotaRuleInput{
			{
				Metric:        resourcepolicy.MetricToken,
				Enforcement:   resourcepolicy.EnforcementSoft,
				Action:        resourcepolicy.ActionReject,
				Durability:    resourcepolicy.DurabilityNone,
				LimitValue:    1000,
				ModelSelector: "gpt-4o",
				Window:        governance.WindowInput{Kind: resourcepolicy.WindowRolling, DurationMS: &dur60s},
			},
			{
				Metric:        resourcepolicy.MetricRequest,
				Enforcement:   resourcepolicy.EnforcementObserved,
				Action:        resourcepolicy.ActionNotify,
				Durability:    resourcepolicy.DurabilityNone,
				LimitValue:    10,
				ModelSelector: "gpt-4o",
				Window:        governance.WindowInput{Kind: resourcepolicy.WindowFirstUse, DurationMS: &dur1d},
			},
		},
		IPAccess: &governance.IPAccessInput{
			Mode:  resourcepolicy.IPAccessAllowlist,
			CIDRs: []string{"192.168.1.0/24"},
		},
		EndpointAccess: &governance.EndpointAccessInput{
			Mode:      resourcepolicy.EndpointAccessAllowlist,
			Protocols: []string{"openai_chat"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.BindKeyPolicy(ctx, string(k1.Key.ID), governance.BindKeyPolicyRequest{PolicyID: pol.ID}); err != nil {
		t.Fatal(err)
	}

	activePool, err := svc.CreatePool(ctx, governance.CreatePoolRequest{
		Name: "Active Pool",
		Rules: []governance.QuotaRuleInput{{
			Metric:      resourcepolicy.MetricRequest,
			Enforcement: resourcepolicy.EnforcementSoft,
			Action:      resourcepolicy.ActionReject,
			Durability:  resourcepolicy.DurabilityNone,
			LimitValue:  2,
			Window:      governance.WindowInput{Kind: resourcepolicy.WindowLifetime},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AddPoolMember(ctx, string(activePool.ID), string(k1.Key.ID)); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AddPoolMember(ctx, string(activePool.ID), string(k2.Key.ID)); err != nil {
		t.Fatal(err)
	}

	disabledPool, err := svc.CreatePool(ctx, governance.CreatePoolRequest{
		Name: "Disabled Pool",
		Rules: []governance.QuotaRuleInput{{
			Metric:      resourcepolicy.MetricRequest,
			Enforcement: resourcepolicy.EnforcementSoft,
			Action:      resourcepolicy.ActionReject,
			Durability:  resourcepolicy.DurabilityNone,
			LimitValue:  1,
			Window:      governance.WindowInput{Kind: resourcepolicy.WindowLifetime},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AddPoolMember(ctx, string(disabledPool.ID), string(k1.Key.ID)); err != nil {
		t.Fatal(err)
	}
	disabledRev := disabledPool.Revision
	if _, err := svc.SetPoolState(ctx, string(disabledPool.ID), governance.SetPoolStateRequest{
		ExpectedRevision: &disabledRev,
		State:            resourcepolicy.StateDisabled,
	}); err != nil {
		t.Fatal(err)
	}

	// Insert usage across both pool members triggering personal soft hold AND active pool hold.
	ev1TS := *nowMS - 5000
	if _, err := db.Exec(`insert into usage_events(id,event_hash,timestamp_ms,timestamp,model,requested_model,total_tokens,failed,created_at_ms)
		values (1,'s4-h1',?,'2023-11-14T22:13:15Z','gpt-4o','gpt-4o',700,0,1),
		       (2,'s4-h2',?,'2023-11-14T22:13:16Z','gpt-4o','gpt-4o',500,0,1)`, ev1TS, ev1TS+1000); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`insert into gateway_usage_identity_projection_v1
		(usage_event_id,event_hash,evidence_timestamp_ms,api_key_state,api_key_id,credential_state,schema_version,projected_at_ms)
		values (1,'s4-h1',?,'mapped',?,'unknown',1,1),
		       (2,'s4-h2',?,'mapped',?,'unknown',1,1)`, ev1TS, k1.Key.ID, ev1TS+1000, k2.Key.ID); err != nil {
		t.Fatal(err)
	}
	// k1 has 700 tokens so NOT exceeded personally yet; add event 3 for k1 -> 1100 tokens!
	if _, err := db.Exec(`insert into usage_events(id,event_hash,timestamp_ms,timestamp,model,requested_model,total_tokens,failed,created_at_ms)
		values (3,'s4-h3',?,'2023-11-14T22:13:17Z','gpt-4o','gpt-4o',400,0,1)`, ev1TS+2000); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`insert into gateway_usage_identity_projection_v1
		(usage_event_id,event_hash,evidence_timestamp_ms,api_key_state,api_key_id,credential_state,schema_version,projected_at_ms)
		values (3,'s4-h3',?,'mapped',?,'unknown',1,1)`, ev1TS+2000, k1.Key.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`update gateway_usage_identity_projection_state set status='ready', last_processed_event_id=3 where state_name='canonical_identity_v1'`); err != nil {
		t.Fatal(err)
	}

	eff, err := svc.GetKeyEffectivePolicy(ctx, k1.Key.ID, *nowMS)
	if err != nil {
		t.Fatalf("GetKeyEffectivePolicy: %v", err)
	}
	if eff.UsageWatermark == nil || eff.UsageWatermark.State != "current" {
		t.Fatalf("UsageWatermark = %+v, want current", eff.UsageWatermark)
	}
	if eff.IPAccess == nil || eff.EndpointAccess == nil {
		t.Fatalf("expected IPAccess & EndpointAccess on EffectivePolicyView, got %+v", eff)
	}
	if len(eff.QuotaRules) != 2 {
		t.Fatalf("QuotaRules len = %d, want 2", len(eff.QuotaRules))
	}
	if !eff.QuotaRules[0].SoftOvershootRisk || !eff.QuotaRules[0].ThresholdReached || eff.QuotaRules[0].Used == nil || *eff.QuotaRules[0].Used != 1100 {
		t.Fatalf("soft rule unexpected: %+v", eff.QuotaRules[0])
	}
	if eff.QuotaRules[1].FirstUseAnchorMS != ev1TS || eff.QuotaRules[1].Used == nil || *eff.QuotaRules[1].Used != 2 {
		t.Fatalf("observed first_use rule unexpected: %+v", eff.QuotaRules[1])
	}
	if len(eff.SoftHolds) != 1 || !eff.SoftHolds[0].SoftOvershootRisk || eff.SoftHolds[0].State != "blocked" || eff.SoftHolds[0].ResumesAtMS != ev1TS+dur60s {
		t.Fatalf("SoftHolds unexpected: %+v", eff.SoftHolds)
	}
	if len(eff.SharedPools) != 2 {
		t.Fatalf("SharedPools len = %d, want 2", len(eff.SharedPools))
	}
	var ap, dp governance.EffectivePoolView
	for _, p := range eff.SharedPools {
		switch p.PoolID {
		case activePool.ID:
			ap = p
		case disabledPool.ID:
			dp = p
		}
	}
	if ap.PoolID != activePool.ID || len(ap.SoftHolds) != 1 || ap.SoftHolds[0].Used != 3 || !ap.SoftHolds[0].SoftOvershootRisk {
		t.Fatalf("activePool view unexpected: %+v", ap)
	}
	if dp.PoolID != disabledPool.ID || len(dp.SoftHolds) != 0 || dp.QuotaRules[0].CoverageReason != "pool_disabled" {
		t.Fatalf("disabledPool view unexpected: %+v", dp)
	}
	// Missing/invalid pool ExpectedRevision must return ErrInvalidInput.
	zeroRev := resourcepolicy.Revision(0)
	for _, badRev := range []*resourcepolicy.Revision{nil, &zeroRev} {
		if _, err := svc.UpdatePool(ctx, string(activePool.ID), governance.UpdatePoolRequest{
			ExpectedRevision: badRev,
			Name:             "Bad Rev",
			Rules: []governance.QuotaRuleInput{{
				Metric: resourcepolicy.MetricRequest, Enforcement: resourcepolicy.EnforcementSoft,
				Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityNone,
				LimitValue: 2, Window: governance.WindowInput{Kind: resourcepolicy.WindowLifetime},
			}},
		}); !errors.Is(err, governance.ErrInvalidInput) {
			t.Fatalf("UpdatePool(%v) err = %v, want ErrInvalidInput", badRev, err)
		}
		if _, err := svc.SetPoolState(ctx, string(activePool.ID), governance.SetPoolStateRequest{
			ExpectedRevision: badRev,
			State:            resourcepolicy.StateDisabled,
		}); !errors.Is(err, governance.ErrInvalidInput) {
			t.Fatalf("SetPoolState(%v) err = %v, want ErrInvalidInput", badRev, err)
		}
	}

	// Orphan projection row (ErrSourceIncomplete) preserves proven lower bound for both soft and observed rules!
	if _, err := db.Exec(`insert into gateway_usage_identity_projection_v1
		(usage_event_id,event_hash,evidence_timestamp_ms,api_key_state,api_key_id,credential_state,schema_version,projected_at_ms)
		values (4,'s4-orphan-4',?,'mapped',?,'unknown',1,1)`, ev1TS+3000, k1.Key.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`update gateway_usage_identity_projection_state set status='ready', last_processed_event_id=4 where state_name='canonical_identity_v1'`); err != nil {
		t.Fatal(err)
	}
	effMiss, err := svc.GetKeyEffectivePolicy(ctx, k1.Key.ID, *nowMS)
	if err != nil {
		t.Fatalf("GetKeyEffectivePolicy missing source: %v", err)
	}
	if len(effMiss.SoftHolds) != 1 || effMiss.SoftHolds[0].State != "blocked" || effMiss.SoftHolds[0].CoverageStatus != "incomplete" || effMiss.SoftHolds[0].ResumesAtMS != 0 {
		t.Fatalf("missing source soft hold unexpected: %+v", effMiss.SoftHolds)
	}
	if len(effMiss.QuotaRules) != 2 || effMiss.QuotaRules[1].CoverageStatus != "incomplete" || effMiss.QuotaRules[1].CoverageReason != "usage_source_incomplete" {
		t.Fatalf("missing source under-limit observed rule unexpected: %+v", effMiss.QuotaRules)
	}
}
