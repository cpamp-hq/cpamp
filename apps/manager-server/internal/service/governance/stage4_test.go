package governance_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/application/quotaevaluation"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/identity"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/domain/resourcepolicy"
	keyrepo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/freshkeys"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/security"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/freshkeys"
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
		Present:              true,
		Phase:                "running",
		LastSuccessfulPollAt: *nowMS,
		MaxFreshnessLagMS:    60_000,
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

func TestStage4EffectivePolicyDelegatedNotStartedAndObservedParity(t *testing.T) {
	ctx := context.Background()
	db, keys, _, nowMS := openGovernanceTestEnv(t)
	*nowMS = 1_760_000_000_000

	freshnessSnap := quotaevaluation.UsageFreshnessSnapshot{
		Present:              true,
		Phase:                "running",
		LastSuccessfulPollAt: *nowMS,
		MaxFreshnessLagMS:    60_000,
	}
	svc := governance.New(
		db,
		governance.WithClock(func() int64 { return *nowMS }),
		governance.WithFreshnessProbe(func(context.Context) quotaevaluation.UsageFreshnessSnapshot {
			return freshnessSnap
		}),
	)
	if _, err := db.Exec(`insert into settings (key, value, updated_at_ms) values ('fresh_usage_collection_started_at_ms', ?, 1)`, *nowMS-100_000); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`update gateway_usage_identity_projection_state set status='ready', last_processed_event_id=0 where state_name='canonical_identity_v1'`); err != nil {
		t.Fatal(err)
	}

	reqK1, _ := identity.NewAPIKeyID()
	k1, _, err := keys.CreateNamed(ctx, string(reqK1), "Unused Native Key")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`update gateway_api_key_identities set created_at_ms=? where id=?`, *nowMS-90_000, string(k1.Key.ID)); err != nil {
		t.Fatal(err)
	}
	reqK2, _ := identity.NewAPIKeyID()
	k2, _, err := keys.CreateNamed(ctx, string(reqK2), "Unknown Model Key")
	if err != nil {
		t.Fatal(err)
	}
	reqK3, _ := identity.NewAPIKeyID()
	k3, _, err := keys.CreateNamed(ctx, string(reqK3), "Orphan Key")
	if err != nil {
		t.Fatal(err)
	}
	dur1d := int64(86_400_000)
	pol, err := svc.CreatePolicy(ctx, governance.CreatePolicyRequest{
		Name: "Delegated NotStarted Parity",
		Rules: []governance.QuotaRuleInput{
			{
				Metric: resourcepolicy.MetricToken, Enforcement: resourcepolicy.EnforcementSoft,
				Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityNone,
				LimitValue: 1000, ModelSelector: "gpt-4o",
				Window: governance.WindowInput{Kind: resourcepolicy.WindowFirstUse, DurationMS: &dur1d},
			},
			{
				Metric: resourcepolicy.MetricToken, Enforcement: resourcepolicy.EnforcementObserved,
				Action: resourcepolicy.ActionNotify, Durability: resourcepolicy.DurabilityNone,
				LimitValue: 1000, ModelSelector: "gpt-4o",
				Window: governance.WindowInput{Kind: resourcepolicy.WindowFirstUse, DurationMS: &dur1d},
			},
			{
				Metric: resourcepolicy.MetricRequest, Enforcement: resourcepolicy.EnforcementHard,
				Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityRuntimeLocal,
				LimitValue: 50, ModelSelector: "gpt-4o",
				Window: governance.WindowInput{Kind: resourcepolicy.WindowFirstUse, DurationMS: &dur1d},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, kid := range []identity.APIKeyID{k1.Key.ID, k2.Key.ID, k3.Key.ID} {
		if _, err := svc.BindKeyPolicy(ctx, string(kid), governance.BindKeyPolicyRequest{PolicyID: pol.ID}); err != nil {
			t.Fatal(err)
		}
	}

	pool, err := svc.CreatePool(ctx, governance.CreatePoolRequest{
		Name: "NotStarted Pool",
		Rules: []governance.QuotaRuleInput{{
			Metric: resourcepolicy.MetricToken, Enforcement: resourcepolicy.EnforcementSoft,
			Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityNone,
			LimitValue: 1000, ModelSelector: "gpt-4o",
			Window: governance.WindowInput{Kind: resourcepolicy.WindowFirstUse, DurationMS: &dur1d},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AddPoolMember(ctx, string(pool.ID), string(k2.Key.ID)); err != nil {
		t.Fatal(err)
	}

	// k1: genuinely unused native key born after collection start -> Soft & Observed both complete with used=0!
	eff1, err := svc.GetKeyEffectivePolicy(ctx, k1.Key.ID, *nowMS)
	if err != nil {
		t.Fatal(err)
	}
	if len(eff1.SoftHolds) != 0 || eff1.QuotaRules[0].CoverageStatus != "complete" || *eff1.QuotaRules[0].Used != 0 ||
		eff1.QuotaRules[1].CoverageStatus != "complete" || *eff1.QuotaRules[1].Used != 0 ||
		eff1.QuotaRules[2].FirstUseAnchorMS != 0 {
		t.Fatalf("genuinely unused native key unexpected: rules=%+v holds=%+v", eff1.QuotaRules, eff1.SoftHolds)
	}

	// k2: blank requested_model row (even though u.model="gpt-4o") -> Soft & Observed BOTH coverage_blocked(model_evidence_incomplete), Hard anchor=0!
	h2 := sha256.Sum256([]byte("gov-unknown-model-ev-1"))
	ev2Hash := hex.EncodeToString(h2[:])
	if _, err := db.Exec(`insert into usage_events (id,event_hash,timestamp_ms,timestamp,model,requested_model,total_tokens,failed,created_at_ms)
		values (1, ?, ?, '2026-01-01T00:00:00Z', 'gpt-4o', '', 400, 0, ?)`, ev2Hash, *nowMS-5000, *nowMS-5000); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`insert into gateway_usage_identity_projection_v1
		(usage_event_id,event_hash,evidence_timestamp_ms,api_key_state,api_key_id,credential_state,schema_version,projected_at_ms)
		values (1, ?, ?, 'mapped', ?, 'unknown', 1, ?)`, ev2Hash, *nowMS-5000, k2.Key.ID, *nowMS-5000); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`update gateway_usage_identity_projection_state set status='ready', last_processed_event_id=1 where state_name='canonical_identity_v1'`); err != nil {
		t.Fatal(err)
	}

	eff2, err := svc.GetKeyEffectivePolicy(ctx, k2.Key.ID, *nowMS)
	if err != nil {
		t.Fatal(err)
	}
	if len(eff2.SoftHolds) != 1 || eff2.SoftHolds[0].State != "coverage_blocked" || eff2.SoftHolds[0].Reason != "model_evidence_incomplete" ||
		eff2.QuotaRules[0].CoverageStatus != "incomplete" || eff2.QuotaRules[0].CoverageReason != "model_evidence_incomplete" || eff2.QuotaRules[0].Used != nil ||
		eff2.QuotaRules[1].CoverageStatus != "incomplete" || eff2.QuotaRules[1].CoverageReason != "model_evidence_incomplete" || eff2.QuotaRules[1].Used != nil ||
		eff2.QuotaRules[2].FirstUseAnchorMS != 0 {
		t.Fatalf("k2 unknown-model unexpected: rules=%+v holds=%+v", eff2.QuotaRules, eff2.SoftHolds)
	}
	if len(eff2.SharedPools) != 1 || len(eff2.SharedPools[0].SoftHolds) != 1 ||
		eff2.SharedPools[0].SoftHolds[0].Reason != "model_evidence_incomplete" || eff2.SharedPools[0].QuotaRules[0].CoverageReason != "model_evidence_incomplete" {
		t.Fatalf("pool with k2 unknown-model unexpected: %+v", eff2.SharedPools)
	}

	// k3: projection orphan row -> Soft & Observed BOTH coverage_blocked(usage_source_incomplete)!
	h3 := sha256.Sum256([]byte("gov-orphan-ev-2"))
	if _, err := db.Exec(`insert into gateway_usage_identity_projection_v1
		(usage_event_id,event_hash,evidence_timestamp_ms,api_key_state,api_key_id,credential_state,schema_version,projected_at_ms)
		values (2, ?, ?, 'mapped', ?, 'unknown', 1, ?)`, hex.EncodeToString(h3[:]), *nowMS-4000, k3.Key.ID, *nowMS-4000); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`update gateway_usage_identity_projection_state set status='ready', last_processed_event_id=2 where state_name='canonical_identity_v1'`); err != nil {
		t.Fatal(err)
	}
	eff3, err := svc.GetKeyEffectivePolicy(ctx, k3.Key.ID, *nowMS)
	if err != nil {
		t.Fatal(err)
	}
	if len(eff3.SoftHolds) != 1 || eff3.SoftHolds[0].State != "coverage_blocked" || eff3.SoftHolds[0].Reason != "usage_source_incomplete" ||
		eff3.QuotaRules[1].CoverageStatus != "incomplete" || eff3.QuotaRules[1].CoverageReason != "usage_source_incomplete" {
		t.Fatalf("k3 orphan unexpected: rules=%+v holds=%+v", eff3.QuotaRules, eff3.SoftHolds)
	}

	// Candidate anchor on k1 with missing pre-anchor evidence (archive deletion before k1's event) -> Soft & Observed coverage_blocked, Hard anchor MUST stay 0!
	if _, err := db.Exec(`insert into usage_archive_deleted_coverage_daily (utc_day, deleted_event_count, min_timestamp_ms, max_timestamp_ms) values (?, 1, ?, ?)`,
		(*nowMS-20_000)/dur1d, *nowMS-20_000, *nowMS-15_000); err != nil {
		t.Fatal(err)
	}
	h1 := sha256.Sum256([]byte("gov-k1-ev-3"))
	ev1Hash := hex.EncodeToString(h1[:])
	if _, err := db.Exec(`insert into usage_events (id,event_hash,timestamp_ms,timestamp,model,requested_model,total_tokens,failed,created_at_ms)
		values (3, ?, ?, '2026-01-01T00:00:00Z', 'gpt-4o', 'gpt-4o', 200, 0, ?)`, ev1Hash, *nowMS-2000, *nowMS-2000); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`insert into gateway_usage_identity_projection_v1
		(usage_event_id,event_hash,evidence_timestamp_ms,api_key_state,api_key_id,credential_state,schema_version,projected_at_ms)
		values (3, ?, ?, 'mapped', ?, 'unknown', 1, ?)`, ev1Hash, *nowMS-2000, k1.Key.ID, *nowMS-2000); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`update gateway_usage_identity_projection_state set status='ready', last_processed_event_id=3 where state_name='canonical_identity_v1'`); err != nil {
		t.Fatal(err)
	}
	eff1Gap, err := svc.GetKeyEffectivePolicy(ctx, k1.Key.ID, *nowMS)
	if err != nil {
		t.Fatal(err)
	}
	if len(eff1Gap.SoftHolds) != 1 || eff1Gap.SoftHolds[0].State != "coverage_blocked" ||
		eff1Gap.QuotaRules[0].FirstUseAnchorMS != 0 || eff1Gap.QuotaRules[1].FirstUseAnchorMS != 0 || eff1Gap.QuotaRules[2].FirstUseAnchorMS != 0 ||
		eff1Gap.QuotaRules[1].CoverageStatus != "incomplete" {
		t.Fatalf("k1 candidate anchor with pre-anchor gap unexpected: rules=%+v holds=%+v", eff1Gap.QuotaRules, eff1Gap.SoftHolds)
	}
}

func TestStage4SharedPoolEmptyJoinLeaveRejoinAndRevokedExclusion(t *testing.T) {
	ctx := context.Background()
	db, keys, _, nowMS := openGovernanceTestEnv(t)
	*nowMS = 1_760_000_000_000

	svc := governance.New(
		db,
		governance.WithClock(func() int64 { return *nowMS }),
		governance.WithFreshnessProbe(func(context.Context) quotaevaluation.UsageFreshnessSnapshot {
			return quotaevaluation.UsageFreshnessSnapshot{
				Present:              true,
				Phase:                "running",
				LastSuccessfulPollAt: *nowMS,
				MaxFreshnessLagMS:    60_000,
			}
		}),
	)
	if _, err := db.Exec(`insert into settings (key, value, updated_at_ms) values ('fresh_usage_collection_started_at_ms', ?, 1)`, *nowMS-50_000); err != nil {
		t.Fatal(err)
	}

	reqK1, _ := identity.NewAPIKeyID()
	k1, _, err := keys.CreateNamed(ctx, string(reqK1), "Live Member")
	if err != nil {
		t.Fatal(err)
	}
	reqK2, _ := identity.NewAPIKeyID()
	k2, _, err := keys.CreateNamed(ctx, string(reqK2), "Watcher Key")
	if err != nil {
		t.Fatal(err)
	}
	// Stale legacy revoked member row left in pool memberships.
	reqRevoked, _ := identity.NewAPIKeyID()
	revoked, _, err := keys.CreateNamed(ctx, string(reqRevoked), "Revoked Legacy Member")
	if err != nil {
		t.Fatal(err)
	}
	// Seed 2 committed requests for k1 (before joining pool) and 10 for revoked member.
	for id, kid := range []identity.APIKeyID{k1.Key.ID, k1.Key.ID, revoked.Key.ID} {
		evID := int64(id + 1)
		h := sha256.Sum256([]byte{byte(evID)})
		evHash := hex.EncodeToString(h[:])
		if _, err := db.Exec(`insert into usage_events (id,event_hash,timestamp_ms,timestamp,model,requested_model,total_tokens,failed,created_at_ms)
			values (?, ?, ?, '2026-01-01T00:00:00Z', 'gpt-4o', 'gpt-4o', 100, 0, ?)`, evID, evHash, *nowMS-5000+evID, *nowMS-5000); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`insert into gateway_usage_identity_projection_v1
			(usage_event_id,event_hash,evidence_timestamp_ms,api_key_state,api_key_id,credential_state,schema_version,projected_at_ms)
			values (?, ?, ?, 'mapped', ?, 'unknown', 1, ?)`, evID, evHash, *nowMS-5000+evID, kid, *nowMS-5000); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`update gateway_usage_identity_projection_state set status='ready', last_processed_event_id=3 where state_name='canonical_identity_v1'`); err != nil {
		t.Fatal(err)
	}

	dur1d := int64(86_400_000)
	pool, err := svc.CreatePool(ctx, governance.CreatePoolRequest{
		Name: "Join Leave Rejoin Pool",
		Rules: []governance.QuotaRuleInput{{
			Metric: resourcepolicy.MetricRequest, Enforcement: resourcepolicy.EnforcementSoft,
			Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityNone,
			LimitValue: 2,
			Window:     governance.WindowInput{Kind: resourcepolicy.WindowFirstUse, DurationMS: &dur1d},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Attach k2 + stale revoked legacy member row (added while active, then superseded): revoked member MUST be excluded!
	if _, err := svc.AddPoolMember(ctx, string(pool.ID), string(revoked.Key.ID)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`update gateway_api_key_identities set lifecycle='superseded', created_at_ms=?, updated_at_ms=? where id=?`,
		*nowMS-200_000, *nowMS-10_000, string(revoked.Key.ID)); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AddPoolMember(ctx, string(pool.ID), string(k2.Key.ID)); err != nil {
		t.Fatal(err)
	}
	effEmptyOfUsage, err := svc.GetKeyEffectivePolicy(ctx, k2.Key.ID, *nowMS)
	if err != nil {
		t.Fatal(err)
	}
	if len(effEmptyOfUsage.SharedPools) != 1 || len(effEmptyOfUsage.SharedPools[0].SoftHolds) != 0 ||
		effEmptyOfUsage.SharedPools[0].QuotaRules[0].CoverageStatus != "complete" || *effEmptyOfUsage.SharedPools[0].QuotaRules[0].Used != 0 {
		t.Fatalf("revoked member poisoned pool: %+v", effEmptyOfUsage.SharedPools)
	}

	// k1 joins pool -> Pool Soft aggregates current live members' usage (used=2 >= limit=2 -> blocked).
	if _, err := svc.AddPoolMember(ctx, string(pool.ID), string(k1.Key.ID)); err != nil {
		t.Fatal(err)
	}
	effJoined, err := svc.GetKeyEffectivePolicy(ctx, k2.Key.ID, *nowMS)
	if err != nil {
		t.Fatal(err)
	}
	if len(effJoined.SharedPools[0].SoftHolds) != 1 || effJoined.SharedPools[0].SoftHolds[0].State != "blocked" || effJoined.SharedPools[0].SoftHolds[0].Used != 2 {
		t.Fatalf("after k1 join = %+v, want blocked used=2", effJoined.SharedPools[0])
	}

	// k1 leaves pool -> Pool Soft drops k1's usage back to 0 (clear).
	if err := svc.RemovePoolMember(ctx, string(pool.ID), string(k1.Key.ID)); err != nil {
		t.Fatal(err)
	}
	effLeft, err := svc.GetKeyEffectivePolicy(ctx, k2.Key.ID, *nowMS)
	if err != nil {
		t.Fatal(err)
	}
	if len(effLeft.SharedPools[0].SoftHolds) != 0 || *effLeft.SharedPools[0].QuotaRules[0].Used != 0 {
		t.Fatalf("after k1 leave = %+v, want clear used=0", effLeft.SharedPools[0])
	}

	// k1 rejoins pool -> Pool Soft attributes k1's committed usage again (used=2 -> blocked).
	if _, err := svc.AddPoolMember(ctx, string(pool.ID), string(k1.Key.ID)); err != nil {
		t.Fatal(err)
	}
	effRejoined, err := svc.GetKeyEffectivePolicy(ctx, k2.Key.ID, *nowMS)
	if err != nil {
		t.Fatal(err)
	}
	if len(effRejoined.SharedPools[0].SoftHolds) != 1 || effRejoined.SharedPools[0].SoftHolds[0].Used != 2 {
		t.Fatalf("after k1 rejoin = %+v, want blocked used=2", effRejoined.SharedPools[0])
	}
}

func TestStage4CollectionStartedZeroParityBetweenEffectivePolicyAndSnapshot(t *testing.T) {
	ctx := context.Background()
	db, _, _, nowMS := openGovernanceTestEnv(t)
	*nowMS = 1_760_000_000_000

	protector, err := security.NewProtector([]byte("governance-service-test-key-32!!"))
	if err != nil {
		t.Fatalf("security.NewProtector: %v", err)
	}
	probe := func(context.Context) quotaevaluation.UsageFreshnessSnapshot {
		return quotaevaluation.UsageFreshnessSnapshot{
			Present:              true,
			Phase:                "running",
			LastSuccessfulPollAt: *nowMS,
			MaxFreshnessLagMS:    60_000,
		}
	}
	keys := freshkeys.New(
		keyrepo.New(db),
		protector,
		freshkeys.WithClock(func() int64 { return *nowMS }),
		freshkeys.WithFreshnessProbe(probe),
	)
	svc := governance.New(
		db,
		governance.WithClock(func() int64 { return *nowMS }),
		governance.WithFreshnessProbe(probe),
	)

	// Keep fresh_usage_collection_started_at_ms unset (CollectionStartedAtMS == 0)
	// while projection is ready and an incomplete coverage day exists before key creation.
	if _, err := db.Exec(`delete from settings where key = 'fresh_usage_collection_started_at_ms'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`update gateway_usage_identity_projection_state set status='ready', last_processed_event_id=0 where state_name='canonical_identity_v1'`); err != nil {
		t.Fatal(err)
	}

	reqID, _ := identity.NewAPIKeyID()
	created, _, err := keys.CreateNamed(ctx, string(reqID), "Native Key Unstarted Collection")
	if err != nil {
		t.Fatal(err)
	}
	// Seed an incomplete coverage day strictly before created.Key.CreatedAtMS.
	preBirthDay := time.UnixMilli(*nowMS - 2*86_400_000).UTC().Format("2006-01-02")
	if _, err := db.Exec(`insert into usage_coverage_incomplete_days (day, reason, source, recorded_at_ms) values (?, 'test_incomplete', 'test', ?)`, preBirthDay, *nowMS); err != nil {
		t.Fatal(err)
	}

	pol, err := svc.CreatePolicy(ctx, governance.CreatePolicyRequest{
		Name: "CollectionStartedZero Parity Policy",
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
	if _, err := svc.BindKeyPolicy(ctx, string(created.Key.ID), governance.BindKeyPolicyRequest{PolicyID: pol.ID}); err != nil {
		t.Fatal(err)
	}

	eff, err := svc.GetKeyEffectivePolicy(ctx, created.Key.ID, *nowMS)
	if err != nil {
		t.Fatalf("GetKeyEffectivePolicy: %v", err)
	}
	snap, err := keys.BuildPolicySnapshot(ctx, "inst-parity", "gen-parity")
	if err != nil {
		t.Fatalf("BuildPolicySnapshot: %v", err)
	}

	var snapKey *freshkeys.PolicySnapshotKey
	for i := range snap.Keys {
		if snap.Keys[i].KeyID == string(created.Key.ID) {
			snapKey = &snap.Keys[i]
			break
		}
	}
	if snapKey == nil || snapKey.SoftQuota == nil || len(snapKey.SoftQuota.Holds) != 1 {
		t.Fatalf("snapshot missing expected SoftQuota hold: %+v", snapKey)
	}
	if len(eff.SoftHolds) != 1 {
		t.Fatalf("effective policy missing expected SoftHolds: %+v", eff.SoftHolds)
	}
	snapHold := snapKey.SoftQuota.Holds[0]
	effHold := eff.SoftHolds[0]
	if snapHold.State != "coverage_blocked" || effHold.State != "coverage_blocked" ||
		snapHold.CoverageStatus != "incomplete" || effHold.CoverageStatus != "incomplete" ||
		snapHold.Reason != effHold.Reason || snapHold.Reason != "usage_coverage_incomplete_day" {
		t.Fatalf("parity mismatch when CollectionStartedAtMS==0: snapHold=%+v effHold=%+v", snapHold, effHold)
	}
}

// TestR139414HardFirstUseExecutionAnchorUnavailableContract verifies that Hard
// first_use rules never present Manager's observed historical usage as the
// authoritative Ingress execution anchor: the decided execution window and
// reset fields stay unset, and only the non-authoritative observed timestamp
// plus the execution_anchor_unavailable authority are reported. Deterministic
// Hard fixed windows and Manager-observed Soft/Observed first_use rules keep
// their authoritative bounds.
func TestR139414HardFirstUseExecutionAnchorUnavailableContract(t *testing.T) {
	ctx := context.Background()
	db, keys, _, nowMS := openGovernanceTestEnv(t)
	*nowMS = 1_760_000_000_000

	probe := func(context.Context) quotaevaluation.UsageFreshnessSnapshot {
		return quotaevaluation.UsageFreshnessSnapshot{
			Present:              true,
			Phase:                "running",
			LastSuccessfulPollAt: *nowMS,
			MaxFreshnessLagMS:    60_000,
		}
	}
	svc := governance.New(
		db,
		governance.WithClock(func() int64 { return *nowMS }),
		governance.WithFreshnessProbe(probe),
	)
	dur1d := int64(86_400_000)
	if _, err := db.Exec(`insert into settings (key, value, updated_at_ms) values ('fresh_usage_collection_started_at_ms', ?, 1)`, *nowMS-10*dur1d); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`update gateway_usage_identity_projection_state set status='ready', last_processed_event_id=0 where state_name='canonical_identity_v1'`); err != nil {
		t.Fatal(err)
	}

	createKey := func(name string, createdAtMS int64) identity.APIKeyID {
		t.Helper()
		reqID, _ := identity.NewAPIKeyID()
		created, _, err := keys.CreateNamed(ctx, string(reqID), name)
		if err != nil {
			t.Fatalf("CreateNamed(%s): %v", name, err)
		}
		if _, err := db.Exec(`update gateway_api_key_identities set created_at_ms=? where id=?`, createdAtMS, string(created.Key.ID)); err != nil {
			t.Fatal(err)
		}
		return created.Key.ID
	}

	keyCrashed := createKey("Crashed Durable Hard FirstUse", *nowMS-90_000)
	keyLocal := createKey("Runtime Local Hard FirstUse", *nowMS-90_000)
	keyGap := createKey("Unverified History Hard FirstUse", *nowMS-90_000)
	keyPool := createKey("Pool Hard FirstUse Member", *nowMS-90_000)
	keyFixed := createKey("Hard Fixed Window", *nowMS-90_000)
	keySoft := createKey("Soft FirstUse", *nowMS-90_000)

	firstUse := governance.WindowInput{Kind: resourcepolicy.WindowFirstUse, DurationMS: &dur1d}

	hardCrashed, err := svc.CreatePolicy(ctx, governance.CreatePolicyRequest{
		Name: "Hard Crashed Durable FirstUse",
		Rules: []governance.QuotaRuleInput{{
			Metric: resourcepolicy.MetricRequest, Enforcement: resourcepolicy.EnforcementHard,
			Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityCrashDurable,
			LimitValue: 50, ModelSelector: "gpt-4o", Window: firstUse,
		}},
	})
	if err != nil {
		t.Fatalf("CreatePolicy hard crashed: %v", err)
	}
	hardLocal, err := svc.CreatePolicy(ctx, governance.CreatePolicyRequest{
		Name: "Hard Runtime Local FirstUse",
		Rules: []governance.QuotaRuleInput{{
			Metric: resourcepolicy.MetricRequest, Enforcement: resourcepolicy.EnforcementHard,
			Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityRuntimeLocal,
			LimitValue: 50, ModelSelector: "gpt-4o", Window: firstUse,
		}},
	})
	if err != nil {
		t.Fatalf("CreatePolicy hard local: %v", err)
	}
	hardGap, err := svc.CreatePolicy(ctx, governance.CreatePolicyRequest{
		Name: "Hard FirstUse Unverified History",
		Rules: []governance.QuotaRuleInput{{
			Metric: resourcepolicy.MetricRequest, Enforcement: resourcepolicy.EnforcementHard,
			Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityCrashDurable,
			LimitValue: 50, ModelSelector: "gpt-4o", Window: firstUse,
		}},
	})
	if err != nil {
		t.Fatalf("CreatePolicy hard gap: %v", err)
	}
	fixedAnchor := *nowMS - 3600*1000
	hardFixed, err := svc.CreatePolicy(ctx, governance.CreatePolicyRequest{
		Name: "Hard Fixed Window",
		Rules: []governance.QuotaRuleInput{{
			Metric: resourcepolicy.MetricRequest, Enforcement: resourcepolicy.EnforcementHard,
			Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityCrashDurable,
			LimitValue: 10, ModelSelector: "gpt-4o",
			Window: governance.WindowInput{Kind: resourcepolicy.WindowFixed, DurationMS: &dur1d, AnchorAtMS: &fixedAnchor},
		}},
	})
	if err != nil {
		t.Fatalf("CreatePolicy hard fixed: %v", err)
	}
	softFirst, err := svc.CreatePolicy(ctx, governance.CreatePolicyRequest{
		Name: "Soft FirstUse",
		Rules: []governance.QuotaRuleInput{{
			Metric: resourcepolicy.MetricRequest, Enforcement: resourcepolicy.EnforcementSoft,
			Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityNone,
			LimitValue: 10, ModelSelector: "gpt-4o", Window: firstUse,
		}},
	})
	if err != nil {
		t.Fatalf("CreatePolicy soft first_use: %v", err)
	}
	pool, err := svc.CreatePool(ctx, governance.CreatePoolRequest{
		Name: "Hard FirstUse Pool",
		Rules: []governance.QuotaRuleInput{{
			Metric: resourcepolicy.MetricRequest, Enforcement: resourcepolicy.EnforcementHard,
			Action: resourcepolicy.ActionReject, Durability: resourcepolicy.DurabilityCrashDurable,
			LimitValue: 50, ModelSelector: "gpt-4o", Window: firstUse,
		}},
	})
	if err != nil {
		t.Fatalf("CreatePool: %v", err)
	}

	for key, pol := range map[identity.APIKeyID]resourcepolicy.PolicyID{
		keyCrashed: hardCrashed.ID,
		keyLocal:   hardLocal.ID,
		keyGap:     hardGap.ID,
		keyFixed:   hardFixed.ID,
		keySoft:    softFirst.ID,
	} {
		if _, err := svc.BindKeyPolicy(ctx, string(key), governance.BindKeyPolicyRequest{PolicyID: pol}); err != nil {
			t.Fatalf("BindKeyPolicy(%s): %v", key, err)
		}
	}
	if _, err := svc.AddPoolMember(ctx, string(pool.ID), string(keyPool)); err != nil {
		t.Fatal(err)
	}

	// Clean observed usage anchors for the keys that must expose
	// ObservedFirstUseAnchorMS (all committed events strictly after collection
	// start, with consistent created_at_ms <= event_ts ordering).
	cleanAnchorByKey := map[identity.APIKeyID]int64{
		keyCrashed: *nowMS - 10_000,
		keyLocal:   *nowMS - 9_000,
		keyPool:    *nowMS - 8_000,
		keySoft:    *nowMS - 7_000,
	}
	// keyGap is seeded entirely inside the collection window so its birth/event
	// ordering does not trip the `collection_started_after_window` floor check
	// (floorMS becomes created_at_ms and earliestTS >= floorMS). The archive gap
	// day sits strictly inside [created_at_ms, event_ts) so the pre-anchor
	// completeness probe must specifically surface `usage_archive_deleted`
	// from the archive-deleted coverage day table.
	gapArchivedMinMS := *nowMS - 3*dur1d
	gapArchivedMaxMS := *nowMS - 2*dur1d
	gapCreatedAtMS := *nowMS - 4*dur1d
	gapEventTS := *nowMS - dur1d
	if _, err := db.Exec(`update gateway_api_key_identities set created_at_ms=? where id=?`, gapCreatedAtMS, string(keyGap)); err != nil {
		t.Fatal(err)
	}
	seedEvent := func(id int64, evHash string, ts int64, key identity.APIKeyID) {
		t.Helper()
		if _, err := db.Exec(`insert into usage_events (id,event_hash,timestamp_ms,timestamp,model,requested_model,total_tokens,failed,created_at_ms)
			values (?, ?, ?, '2026-01-01T00:00:00Z', 'gpt-4o', 'gpt-4o', 100, 0, ?)`, id, evHash, ts, ts); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`insert into gateway_usage_identity_projection_v1
			(usage_event_id,event_hash,evidence_timestamp_ms,api_key_state,api_key_id,credential_state,schema_version,projected_at_ms)
			values (?, ?, ?, 'mapped', ?, 'unknown', 1, ?)`, id, evHash, ts, key, ts); err != nil {
			t.Fatal(err)
		}
	}
	seedEvent(1, "r139414-crashed", cleanAnchorByKey[keyCrashed], keyCrashed)
	seedEvent(2, "r139414-local", cleanAnchorByKey[keyLocal], keyLocal)
	seedEvent(3, "r139414-pool", cleanAnchorByKey[keyPool], keyPool)
	seedEvent(4, "r139414-soft", cleanAnchorByKey[keySoft], keySoft)
	// keyGap: its earliest committed usage is preceded by an incomplete archive
	// coverage day, so the historical candidate must stay unverified.
	// Created 4 days ago, archive-deleted day 3..2 days ago, event 1 day ago;
	// every timestamp is strictly after collection start (nowMS-10d) and the
	// gap window lies within [created_at_ms, event_ts) so the pre-anchor probe
	// hits usage_archive_deleted specifically instead of collection_started_after_window.
	seedEvent(5, "r139414-gap", gapEventTS, keyGap)
	if _, err := db.Exec(`insert into usage_archive_deleted_coverage_daily (utc_day, deleted_event_count, min_timestamp_ms, max_timestamp_ms) values (?, 1, ?, ?)`,
		gapArchivedMinMS/86_400_000, gapArchivedMinMS, gapArchivedMaxMS); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`update gateway_usage_identity_projection_state set status='ready', last_processed_event_id=5 where state_name='canonical_identity_v1'`); err != nil {
		t.Fatal(err)
	}

	assertExecutionAnchorUnavailable := func(t *testing.T, r governance.EffectiveQuotaRule, wantReason string, wantObserved int64) {
		t.Helper()
		if r.CoverageStatus != governance.CoverageStatusUnavailable || r.CoverageReason != wantReason {
			t.Fatalf("coverage = (%q, %q), want (unavailable, %q): %+v", r.CoverageStatus, r.CoverageReason, wantReason, r)
		}
		if r.FirstUseAnchorAuthority != governance.FirstUseAnchorAuthorityExecutionUnavailable {
			t.Fatalf("firstUseAnchorAuthority = %q, want %q", r.FirstUseAnchorAuthority, governance.FirstUseAnchorAuthorityExecutionUnavailable)
		}
		if r.ObservedFirstUseAnchorMS != wantObserved {
			t.Fatalf("observedFirstUseAnchorMs = %d, want %d", r.ObservedFirstUseAnchorMS, wantObserved)
		}
		if r.FirstUseAnchorMS != 0 {
			t.Fatalf("firstUseAnchorMs = %d, want 0 (Execution anchor unavailable)", r.FirstUseAnchorMS)
		}
		if r.WindowStartMS != nil || r.WindowEndMS != nil || r.NextResetAtMS != nil {
			t.Fatalf("execution window/reset fields must stay nil, got start=%v end=%v nextReset=%v", r.WindowStartMS, r.WindowEndMS, r.NextResetAtMS)
		}
	}

	t.Run("key hard crash_durable first_use with clean observed anchor", func(t *testing.T) {
		eff, err := svc.GetKeyEffectivePolicy(ctx, keyCrashed, *nowMS)
		if err != nil {
			t.Fatalf("GetKeyEffectivePolicy: %v", err)
		}
		if len(eff.QuotaRules) != 1 {
			t.Fatalf("QuotaRules len = %d, want 1", len(eff.QuotaRules))
		}
		assertExecutionAnchorUnavailable(t, eff.QuotaRules[0], "ingress_crash_durable_enforced", cleanAnchorByKey[keyCrashed])
	})

	t.Run("key hard runtime_local first_use with clean observed anchor", func(t *testing.T) {
		eff, err := svc.GetKeyEffectivePolicy(ctx, keyLocal, *nowMS)
		if err != nil {
			t.Fatalf("GetKeyEffectivePolicy: %v", err)
		}
		if len(eff.QuotaRules) != 1 {
			t.Fatalf("QuotaRules len = %d, want 1", len(eff.QuotaRules))
		}
		assertExecutionAnchorUnavailable(t, eff.QuotaRules[0], "ingress_runtime_local_enforced", cleanAnchorByKey[keyLocal])
	})

	t.Run("shared pool hard first_use with clean observed anchor", func(t *testing.T) {
		eff, err := svc.GetKeyEffectivePolicy(ctx, keyPool, *nowMS)
		if err != nil {
			t.Fatalf("GetKeyEffectivePolicy: %v", err)
		}
		if len(eff.SharedPools) != 1 || len(eff.SharedPools[0].QuotaRules) != 1 {
			t.Fatalf("SharedPools unexpected: %+v", eff.SharedPools)
		}
		assertExecutionAnchorUnavailable(t, eff.SharedPools[0].QuotaRules[0], "ingress_crash_durable_enforced", cleanAnchorByKey[keyPool])
	})

	t.Run("hard first_use with unverified pre-anchor history", func(t *testing.T) {
		eff, err := svc.GetKeyEffectivePolicy(ctx, keyGap, *nowMS)
		if err != nil {
			t.Fatalf("GetKeyEffectivePolicy: %v", err)
		}
		if len(eff.QuotaRules) != 1 {
			t.Fatalf("QuotaRules len = %d, want 1", len(eff.QuotaRules))
		}
		assertExecutionAnchorUnavailable(t, eff.QuotaRules[0], "ingress_crash_durable_enforced", 0)
	})

	t.Run("hard fixed window keeps deterministic calendar bounds", func(t *testing.T) {
		eff, err := svc.GetKeyEffectivePolicy(ctx, keyFixed, *nowMS)
		if err != nil {
			t.Fatalf("GetKeyEffectivePolicy: %v", err)
		}
		if len(eff.QuotaRules) != 1 {
			t.Fatalf("QuotaRules len = %d, want 1", len(eff.QuotaRules))
		}
		r := eff.QuotaRules[0]
		if r.CoverageStatus != governance.CoverageStatusUnavailable || r.CoverageReason != "ingress_crash_durable_enforced" {
			t.Fatalf("fixed rule coverage = (%q, %q), want (unavailable, ingress_crash_durable_enforced)", r.CoverageStatus, r.CoverageReason)
		}
		if r.FirstUseAnchorAuthority != "" || r.FirstUseAnchorMS != 0 || r.ObservedFirstUseAnchorMS != 0 {
			t.Fatalf("fixed rule first_use fields must stay empty: %+v", r)
		}
		wantStart := fixedAnchor
		wantEnd := fixedAnchor + dur1d
		if r.WindowStartMS == nil || *r.WindowStartMS != wantStart || r.WindowEndMS == nil || *r.WindowEndMS != wantEnd {
			t.Fatalf("fixed window bounds = (%v, %v), want (%d, %d)", r.WindowStartMS, r.WindowEndMS, wantStart, wantEnd)
		}
		if r.NextResetAtMS == nil || *r.NextResetAtMS != wantEnd {
			t.Fatalf("fixed nextResetAtMs = %v, want %d", r.NextResetAtMS, wantEnd)
		}
	})

	t.Run("soft first_use keeps observed usage authority and bounds", func(t *testing.T) {
		eff, err := svc.GetKeyEffectivePolicy(ctx, keySoft, *nowMS)
		if err != nil {
			t.Fatalf("GetKeyEffectivePolicy: %v", err)
		}
		if len(eff.QuotaRules) != 1 {
			t.Fatalf("QuotaRules len = %d, want 1", len(eff.QuotaRules))
		}
		r := eff.QuotaRules[0]
		anchor := cleanAnchorByKey[keySoft]
		if r.CoverageStatus != governance.CoverageStatusComplete {
			t.Fatalf("soft rule coverage = (%q, %q), want complete", r.CoverageStatus, r.CoverageReason)
		}
		if r.FirstUseAnchorAuthority != governance.FirstUseAnchorAuthorityObservedUsage {
			t.Fatalf("soft firstUseAnchorAuthority = %q, want %q", r.FirstUseAnchorAuthority, governance.FirstUseAnchorAuthorityObservedUsage)
		}
		if r.FirstUseAnchorMS != anchor || r.ObservedFirstUseAnchorMS != anchor {
			t.Fatalf("soft anchors = (firstUse=%d observed=%d), want %d", r.FirstUseAnchorMS, r.ObservedFirstUseAnchorMS, anchor)
		}
		if r.WindowStartMS == nil || *r.WindowStartMS != anchor || r.WindowEndMS == nil || *r.WindowEndMS != anchor+dur1d {
			t.Fatalf("soft window bounds = (%v, %v), want (%d, %d)", r.WindowStartMS, r.WindowEndMS, anchor, anchor+dur1d)
		}
		if r.NextResetAtMS == nil || *r.NextResetAtMS != anchor+dur1d {
			t.Fatalf("soft nextResetAtMs = %v, want %d", r.NextResetAtMS, anchor+dur1d)
		}
		if r.Used == nil || *r.Used != 1 {
			t.Fatalf("soft used = %v, want 1", r.Used)
		}
	})
}
